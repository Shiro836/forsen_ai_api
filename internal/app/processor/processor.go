package processor

import (
	"app/pkg/tools"
	"context"
	"embed"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"app/db"
	"app/internal/app/conns"
	"app/internal/app/monitoring"
	"app/internal/app/queue"
	"app/pkg/archive"
	"app/pkg/twitch"

	"github.com/google/uuid"
)

//go:embed sfx/*.mp3
var embeddedSFX embed.FS

// GetSFX returns the embedded sound effect audio for the given name (without extension).
func GetSFX(name string) ([]byte, error) {
	return embeddedSFX.ReadFile("sfx/" + name + ".mp3")
}

type Processor struct {
	logger *slog.Logger

	db    *db.DB
	queue *queue.Queue

	connManager  *conns.Manager
	twitchClient *twitch.Client

	// Handlers
	aiHandler          InteractionHandler
	ttsHandler         InteractionHandler
	universalHandler   InteractionHandler
	universalAIHandler InteractionHandler
	agenticHandler     InteractionHandler
	chatTTSHandler     InteractionHandler
}

func NewProcessor(logger *slog.Logger, db *db.DB, queue *queue.Queue, connManager *conns.Manager, twitchClient *twitch.Client, aiHandler InteractionHandler, ttsHandler InteractionHandler, universalHandler InteractionHandler, universalAIHandler InteractionHandler, agenticHandler InteractionHandler, chatTTSHandler InteractionHandler) *Processor {
	return &Processor{
		logger:             logger,
		db:                 db,
		queue:              queue,
		connManager:        connManager,
		twitchClient:       twitchClient,
		aiHandler:          aiHandler,
		ttsHandler:         ttsHandler,
		universalHandler:   universalHandler,
		universalAIHandler: universalAIHandler,
		agenticHandler:     agenticHandler,
		chatTTSHandler:     chatTTSHandler,
	}
}

type ProcessorState struct {
	skippedMsgIDs     map[uuid.UUID]struct{}
	skippedMsgIDsLock sync.Mutex

	currentMsgID     uuid.UUID
	currentMsgIDLock sync.Mutex

	shownImages     map[uuid.UUID]struct{}
	shownImagesLock sync.Mutex
}

func NewProcessorState() *ProcessorState {
	return &ProcessorState{
		skippedMsgIDs: make(map[uuid.UUID]struct{}),
		currentMsgID:  uuid.Nil,
		shownImages:   make(map[uuid.UUID]struct{}),
	}
}

func (s *ProcessorState) AddSkipped(id uuid.UUID) {
	s.skippedMsgIDsLock.Lock()
	defer s.skippedMsgIDsLock.Unlock()
	s.skippedMsgIDs[id] = struct{}{}
}

func (s *ProcessorState) IsSkipped(id uuid.UUID) bool {
	s.skippedMsgIDsLock.Lock()
	defer s.skippedMsgIDsLock.Unlock()
	_, ok := s.skippedMsgIDs[id]
	return ok
}

// SkippedList snapshots the skip set for a freshly connected overlay.
func (s *ProcessorState) SkippedList() []string {
	s.skippedMsgIDsLock.Lock()
	defer s.skippedMsgIDsLock.Unlock()
	ids := make([]string, 0, len(s.skippedMsgIDs))
	for id := range s.skippedMsgIDs {
		ids = append(ids, id.String())
	}
	return ids
}

// SetImageShown records a mod's show/hide-images decision so a reconnecting
// overlay can be resynced; the DB flag alone only reaches the overlay once,
// at handler start.
func (s *ProcessorState) SetImageShown(id uuid.UUID, shown bool) {
	s.shownImagesLock.Lock()
	defer s.shownImagesLock.Unlock()
	if shown {
		s.shownImages[id] = struct{}{}
	} else {
		delete(s.shownImages, id)
	}
}

// ShownImages snapshots the messages whose images are shown, for a freshly
// connected overlay.
func (s *ProcessorState) ShownImages() []string {
	s.shownImagesLock.Lock()
	defer s.shownImagesLock.Unlock()
	ids := make([]string, 0, len(s.shownImages))
	for id := range s.shownImages {
		ids = append(ids, id.String())
	}
	return ids
}

// CurrentID reports the playing message for a freshly connected overlay;
// empty when idle.
func (s *ProcessorState) CurrentID() string {
	s.currentMsgIDLock.Lock()
	defer s.currentMsgIDLock.Unlock()
	if s.currentMsgID == uuid.Nil {
		return ""
	}
	return s.currentMsgID.String()
}

func (s *ProcessorState) SetCurrent(id uuid.UUID) {
	s.currentMsgIDLock.Lock()
	defer s.currentMsgIDLock.Unlock()
	s.currentMsgID = id
}

func (s *ProcessorState) GetCurrent() uuid.UUID {
	s.currentMsgIDLock.Lock()
	defer s.currentMsgIDLock.Unlock()
	return s.currentMsgID
}

func (p *Processor) Process(ctx context.Context, updates chan *conns.Update, eventWriter conns.EventWriter, broadcaster *db.User) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	logger := p.logger.With("user", broadcaster.TwitchLogin)

	defer func() {
		if r := recover(); r != nil {
			logger.Error("connection panic", "r", r)
		}
	}()

	eventWriter(cleanEvent())

	eventWriter(&conns.DataEvent{
		EventType: conns.EventTypeImage,
		EventData: []byte(" "),
	})

	state := NewProcessorState()
	p.connManager.RegisterOverlayState(broadcaster.ID, state)
	defer p.connManager.UnregisterOverlayState(broadcaster.ID)

	go p.handleControlSignals(ctx, updates, eventWriter, broadcaster, state, cancel)

	return p.processLoop(ctx, eventWriter, broadcaster, state)
}

// recordHandlerError counts a failed handler run, except when the processor's
// context is already cancelled — shutdown or a restart signal aborts handlers
// mid-message, and that noise would drown real failures on the error graph.
func recordHandlerError(ctx context.Context, flow string) {
	if ctx.Err() != nil {
		return
	}
	monitoring.AppMetrics.HandlerErrors.WithLabelValues(flow).Inc()
}

func (p *Processor) processLoop(ctx context.Context, eventWriter conns.EventWriter, broadcaster *db.User, state *ProcessorState) error {
	logger := p.logger.With("user", broadcaster.TwitchLogin, "component", "process_loop")

	recovered, err := p.queue.Recover(ctx, broadcaster.ID)
	if err != nil {
		return fmt.Errorf("error recovering current messages: %w", err)
	}
	if recovered > 0 {
		p.connManager.NotifyControlPanel(broadcaster.ID)
	}

	for {
		userSettings, err := p.db.GetUserSettings(ctx, broadcaster.ID)
		if err != nil {
			logger.Warn("failed to get user settings, using defaults", "err", err)
			userSettings = &db.UserSettings{}
		}
		order := queue.Order{Groups: userSettings.EnabledPlayOrder(), Yielding: userSettings.YieldingLanes()}

		msg, purged, err := p.queue.Claim(ctx, broadcaster.ID, order)
		if err != nil {
			if errors.Is(err, queue.ErrEmpty) {
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(3 * time.Second):
					continue
				}
			}
			if msg == nil {
				return fmt.Errorf("error claiming next message: %w", err)
			}
			logger.Error("error purging yielding messages", "msg_id", msg.ID, "err", err)
		}
		if purged > 0 {
			logger.Info("purged yielding messages", "count", purged)
		}
		p.connManager.NotifyControlPanel(broadcaster.ID)

		procErr := p.processNextMessage(ctx, eventWriter, broadcaster, state, userSettings, order, msg)
		if procErr != nil {
			logger.Error("error processing message", "msg_id", msg.ID, "err", procErr)
		}

		completeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		if err := p.queue.Complete(completeCtx, msg.ID); err != nil {
			logger.Error("error completing message", "msg_id", msg.ID, "err", err)
		}
		cancel()

		// The skip already refunded a skipped one; one cut by a restart stays open.
		if msg.Class == db.MsgClassReward && msg.TwitchMessage.RewardID != "" && !state.IsSkipped(msg.ID) && ctx.Err() == nil {
			status := redemptionFulfilled
			if procErr != nil || !userSettings.LaneEnabled(msg.Class) {
				status = redemptionCanceled
			}
			p.closeRedemption(ctx, logger, broadcaster, msg.ID, status)
		}
		p.connManager.NotifyControlPanel(broadcaster.ID)
	}
}

func (p *Processor) processNextMessage(ctx context.Context, eventWriter conns.EventWriter, broadcaster *db.User, state *ProcessorState, userSettings *db.UserSettings, order queue.Order, msg *queue.Claimed) (err error) {
	logger := p.logger.With("user", broadcaster.TwitchLogin, "msg_id", msg.ID)

	state.SetCurrent(msg.ID)
	defer state.SetCurrent(uuid.Nil)

	// foreign-reward redeems (not bound in reward_buttons) are not ours to
	// archive; everything that reaches a handler is
	col := archive.NewCollector(broadcaster.ID, msg.ID)
	ctx = archive.WithCollector(ctx, col)
	outcome := ""
	defer func() {
		if outcome == "" {
			return
		}
		p.storeArchive(ctx, logger, state, msg.ID, col, outcome, err)
	}()

	if msg.Class == db.MsgClassUnrouted {
		return nil
	}

	cmdRewardType, isCmd := msg.TwitchMessage.CommandRewardType()
	if isCmd {
		if !userSettings.ChatCommands {
			outcome = archive.OutcomeBulkSkipped
			return nil
		}
	} else if !userSettings.LaneEnabled(msg.Class) {
		// Paid-for rows are dropped one by one instead, so each gets its refund.
		if msg.Class == db.MsgClassChat {
			if _, err := p.queue.Purge(ctx, broadcaster.ID, db.MsgClassChat); err != nil {
				logger.Error("error purging chat messages", "err", err)
			}
		}
		outcome = archive.OutcomeBulkSkipped
		return nil
	}

	watchCtx, stopWatch := context.WithCancel(ctx)
	defer stopWatch()
	preempt := p.queue.WatchPreempt(watchCtx, msg, order)
	go func() {
		select {
		case <-preempt:
			state.AddSkipped(msg.ID)
			eventWriter(skipEvent(msg.ID, true))
		case <-watchCtx.Done():
		}
	}()

	if msg.Class == db.MsgClassChat {
		col.SetHandler("chat_tts", nil, nil)
		outcome = archive.OutcomePlayed
		input := InteractionInput{
			Requester:    msg.TwitchMessage.TwitchLogin,
			TwitchUserID: msg.TwitchMessage.TwitchUserID,
			Broadcaster:  broadcaster,
			Message:      msg.TwitchMessage.Message,
			UserSettings: userSettings,
			MsgID:        msg.ID.String(),
			State:        state,
			AudioWriter:  p.overlayAudioWriter(broadcaster.ID),
		}
		if err := p.chatTTSHandler.Handle(ctx, input, eventWriter); err != nil {
			recordHandlerError(ctx, "chat_tts")
			return fmt.Errorf("chat tts handler error: %w", err)
		}
		return nil
	}

	var (
		cardID     *uuid.UUID
		rewardType db.TwitchRewardType
	)
	if isCmd {
		rewardType = cmdRewardType
		if msg.TwitchMessage.TwitchUserID != 0 {
			if err := p.db.IncrementChatUserRewardCount(ctx, msg.TwitchMessage.TwitchUserID, msg.TwitchMessage.TwitchLogin); err != nil {
				logger.Warn("failed to increment reward count", "err", err)
			}
		}
		monitoring.AppMetrics.RewardRedeems.WithLabelValues(broadcaster.TwitchLogin, rewardType.String()).Inc()
	} else if _, ok := msg.TwitchMessage.EventLane(); ok {
		action := userSettings.EventAction(msg.Class)
		if msg.TwitchMessage.Event.Kind == db.EventKindResub {
			action = userSettings.ResubEventAction()
		}
		cardID, rewardType = action.CardID, action.RewardType
	} else {
		cardID, rewardType, err = p.db.GetRewardByTwitchReward(ctx, msg.TwitchMessage.RewardID)
		if err != nil {
			return fmt.Errorf("error getting reward by twitch reward: %w", err)
		}

		// Track reward usage per chatter
		if msg.TwitchMessage.TwitchUserID != 0 {
			if err := p.db.IncrementChatUserRewardCount(ctx, msg.TwitchMessage.TwitchUserID, msg.TwitchMessage.TwitchLogin); err != nil {
				logger.Warn("failed to increment reward count", "err", err)
			}
		}

		monitoring.AppMetrics.RewardRedeems.WithLabelValues(broadcaster.TwitchLogin, rewardType.String()).Inc()
	}

	var charCard *db.Card
	if cardID != nil {
		charCard, err = p.db.GetCharCardByID(ctx, broadcaster.ID, *cardID)
		if err != nil {
			logger.Error("error getting character card", "err", err)
			return nil
		}
	}

	rt := int(rewardType)
	col.SetHandler(rewardType.String(), &rt, cardID)
	outcome = archive.OutcomePlayed

	input := InteractionInput{
		Requester:    msg.TwitchMessage.TwitchLogin,
		TwitchUserID: msg.TwitchMessage.TwitchUserID,
		Broadcaster:  broadcaster,
		Message:      userSettings.SpokenText(&msg.TwitchMessage),
		Character:    charCard,
		UserSettings: userSettings,
		MsgID:        msg.ID.String(),
		State:        state,
		AudioWriter:  p.overlayAudioWriter(broadcaster.ID),
	}

	switch rewardType {
	case db.TwitchRewardTTS:
		if err := p.ttsHandler.Handle(ctx, input, eventWriter); err != nil {
			recordHandlerError(ctx, "tts")
			return fmt.Errorf("tts handler error: %w", err)
		}
	case db.TwitchRewardUniversalTTS:
		input.Character = nil
		if err := p.universalHandler.Handle(ctx, input, eventWriter); err != nil {
			recordHandlerError(ctx, "universal")
			return fmt.Errorf("universal handler error: %w", err)
		}
	case db.TwitchRewardAI:
		if err := p.aiHandler.Handle(ctx, input, eventWriter); err != nil {
			recordHandlerError(ctx, "ai")
			return fmt.Errorf("ai handler error: %w", err)
		}
	case db.TwitchRewardUniversalAI:
		if err := p.universalAIHandler.Handle(ctx, input, eventWriter); err != nil {
			recordHandlerError(ctx, "universal_ai")
			return fmt.Errorf("universal ai handler error: %w", err)
		}
	case db.TwitchRewardAgentic:
		if err := p.agenticHandler.Handle(ctx, input, eventWriter); err != nil {
			recordHandlerError(ctx, "agentic")
			return fmt.Errorf("agentic handler error: %w", err)
		}
	default:
		logger.Error("unexpected reward type", "reward_type", rewardType)
	}

	return nil
}

// storeArchive writes the message's telemetry once. It refines the outcome
// from what actually happened (a skip or an abort trumps "played") and
// outlives ctx: the archive of a message cut by a restart is still worth
// having.
func (p *Processor) storeArchive(ctx context.Context, logger *slog.Logger, state *ProcessorState, msgID uuid.UUID, col *archive.Collector, outcome string, handlerErr error) {
	if state.IsSkipped(msgID) {
		outcome = archive.OutcomeSkipped
	} else if handlerErr != nil {
		outcome = archive.OutcomeError
	} else if ctx.Err() != nil {
		outcome = archive.OutcomeAborted
	}

	if !col.Wait(10 * time.Second) {
		logger.Warn("archive uploads still pending, storing without them")
	}

	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := p.db.UpdateMessageArchive(writeCtx, msgID, col.Finish(outcome, handlerErr)); err != nil {
		logger.Error("failed to store message archive", "err", err)
	}
}

// overlayAudioWriter routes a message's audio frames to the broadcaster's
// overlay audio topic.
func (p *Processor) overlayAudioWriter(userID uuid.UUID) conns.AudioWriter {
	return func(frame []byte) bool {
		return p.connManager.TryWriteAudio(userID, frame)
	}
}

func (p *Processor) handleControlSignals(ctx context.Context, updates chan *conns.Update, eventWriter conns.EventWriter, broadcaster *db.User, state *ProcessorState, cancel context.CancelFunc) {
	defer cancel()
	logger := p.logger.With("user", broadcaster.TwitchLogin, "component", "control_signals")
	defer tools.LogPanic(logger, "control signals")

	// Helpers for control actions
	skipMessage := func(msgID uuid.UUID) {
		state.AddSkipped(msgID)
		eventWriter(skipEvent(msgID, state.GetCurrent() == msgID))
		if err := p.queue.Skip(ctx, msgID); err != nil {
			logger.Error("error skipping message", "err", err)
		}
		p.closeRedemption(ctx, logger, broadcaster, msgID, redemptionCanceled)
		p.connManager.NotifyControlPanel(broadcaster.ID)
	}

	updateImageState := func(msgID uuid.UUID, show bool) {
		state.SetImageShown(msgID, show)
		eventType := conns.EventTypeShowImages
		if !show {
			eventType = conns.EventTypeHideImages
		}
		eventWriter(&conns.DataEvent{
			EventType: eventType,
			EventData: []byte(msgID.String()),
		})
		if err := p.db.UpdateMessageData(ctx, msgID, &db.MessageData{ShowImages: &show}); err != nil {
			logger.Error("error updating message image state", "err", err)
		}
		p.connManager.NotifyControlPanel(broadcaster.ID)
	}

	for {
		select {
		case upd, ok := <-updates:
			if !ok {
				return
			}

			logger.Info("processor signal recieved", "upd_signal", upd)

			switch upd.UpdateType {
			case conns.RestartProcessor:
				return

			case conns.SkipMessage:
				msgID, err := uuid.Parse(upd.Data)
				if err != nil {
					logger.Error("msg id is not valid uuid", "err", err)
					continue
				}
				skipMessage(msgID)

			case conns.ShowImages:
				msgID, err := uuid.Parse(upd.Data)
				if err != nil {
					logger.Error("msg id is not valid uuid", "err", err)
					continue
				}
				updateImageState(msgID, true)

			case conns.HideImages:
				msgID, err := uuid.Parse(upd.Data)
				if err != nil {
					logger.Error("msg id is not valid uuid", "err", err)
					continue
				}
				updateImageState(msgID, false)

			case conns.CleanOverlay:
				eventWriter(cleanEvent())
				eventWriter(&conns.DataEvent{
					EventType: conns.EventTypeImage,
					EventData: []byte(" "),
				})

			case conns.SkipCurrent, conns.ShowImagesCurrent:
				// Shared token check
				token := upd.Data
				if len(token) == 0 {
					continue
				}
				settings, err := p.db.GetUserSettings(ctx, broadcaster.ID)
				if err != nil {
					logger.Warn("failed to get user settings for token check", "err", err)
					continue
				}
				if token != settings.Token || len(settings.Token) == 0 {
					logger.Warn("invalid token for current action")
					continue
				}

				// the overlay reports what it is audibly playing; playback can
				// lag the processor's current message, so that report wins
				targetUUID := uuid.Nil
				if id, err := uuid.Parse(upd.MsgID); err == nil {
					targetUUID = id
				}
				if targetUUID == uuid.Nil {
					targetUUID = state.GetCurrent()
				}
				if targetUUID == uuid.Nil {
					continue
				}

				if upd.UpdateType == conns.SkipCurrent {
					skipMessage(targetUUID)
				} else {
					updateImageState(targetUUID, true)
				}
			}
		case <-ctx.Done():
			return
		}
	}
}
