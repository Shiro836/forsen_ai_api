package processor

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strings"

	"app/db"
	"app/internal/app/conns"
	"app/internal/app/monitoring"
	"app/pkg/agentic"
	"app/pkg/archive"
	"app/pkg/llm"
	"app/pkg/textfilter"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
)

type agenticStore interface {
	GetAvailableCharactersBasicInfo(ctx context.Context, userID uuid.UUID) ([]db.CharacterBasicInfo, error)
	GetCharCardByID(ctx context.Context, userID uuid.UUID, cardID uuid.UUID) (*db.Card, error)
	UpdateMessageData(ctx context.Context, msgID uuid.UUID, data *db.MessageData) error
}

type AgenticHandler struct {
	logger   *slog.Logger
	db       agenticStore
	detector *agentic.Detector
	planner  *agentic.Planner
	llmModel DialogueLLM
	service  *Service
}

func NewAgenticHandler(logger *slog.Logger, db agenticStore, detector *agentic.Detector, planner *agentic.Planner, llmModel DialogueLLM, service *Service) *AgenticHandler {
	return &AgenticHandler{
		logger:   logger,
		db:       db,
		detector: detector,
		planner:  planner,
		llmModel: llmModel,
		service:  service,
	}
}

func (h *AgenticHandler) Handle(ctx context.Context, input InteractionInput, eventWriter conns.EventWriter) error {
	var broadcasterID uuid.UUID
	var broadcasterLogin string
	if input.Broadcaster != nil {
		broadcasterID = input.Broadcaster.ID
		broadcasterLogin = input.Broadcaster.TwitchLogin
	}
	logger := h.logger.With("handler", "Agentic", "requester", input.Requester, "user", broadcasterLogin)

	timer := prometheus.NewTimer(monitoring.AppMetrics.AgenticQueryTime)
	defer timer.ObserveDuration()

	msgUUID, err := uuid.Parse(input.MsgID)
	if err != nil {
		msgUUID = uuid.Nil
	}

	allChars, err := h.db.GetAvailableCharactersBasicInfo(ctx, broadcasterID)
	if err != nil {
		return fmt.Errorf("failed to get available characters: %w", err)
	}
	allChars = slices.DeleteFunc(allChars, func(c db.CharacterBasicInfo) bool { return input.UserSettings.CardDisabled(c.ID) })
	if len(allChars) == 0 {
		return fmt.Errorf("no characters available")
	}

	detectedChars, err := h.detector.DetectCharacters(archive.WithLLMKind(ctx, "detect"), input.Message, allChars)
	if err != nil {
		logger.Error("failed to detect characters", "err", err)
		return fmt.Errorf("agentic flow failed: %w", err)
	}
	if input.State.IsSkipped(msgUUID) {
		return nil
	}

	if len(detectedChars) == 0 {
		detectedChars = pickRandomCharacters(allChars, 2)
		names := make([]string, len(detectedChars))
		for i, c := range detectedChars {
			names[i] = c.Name
		}
		logger.Info("no characters detected in prompt, picked random cast", "cast", names)
	}

	nameToID := make(map[string]uuid.UUID, len(detectedChars))
	charNames := make([]string, 0, len(detectedChars))
	charCards := make(map[uuid.UUID]*db.Card, len(detectedChars))
	charCardsSlice := make([]*db.Card, 0, len(detectedChars))

	for _, c := range detectedChars {
		card, err := h.db.GetCharCardByID(ctx, broadcasterID, c.ID)
		if err != nil {
			logger.Error("failed to prefetch character card", "id", c.ID, "name", c.Name, "err", err)
			continue
		}
		nameToID[normalizeSpeakerKey(c.Name)] = c.ID
		charNames = append(charNames, c.Name)
		charCards[c.ID] = card
		charCardsSlice = append(charCardsSlice, card)
	}
	if len(charCardsSlice) == 0 {
		return fmt.Errorf("no character cards could be loaded")
	}

	maxTurns := input.UserSettings.MaxAgenticTurns()

	var beats []agentic.SceneBeat
	if len(charCardsSlice) == 1 {
		beats = []agentic.SceneBeat{{Speaker: charCardsSlice[0].Name}}
	} else {
		beats, err = h.planner.PlanScene(archive.WithLLMKind(ctx, "plan"), input.Message, charCardsSlice, maxTurns)
		if err != nil {
			logger.Error("failed to plan agentic scene", "err", err)
			return fmt.Errorf("failed to plan agentic scene: %w", err)
		}
		if input.State.IsSkipped(msgUUID) {
			return nil
		}
	}

	skipLLMFilter := input.SkipLLMFilterFully || input.UserSettings.DisableLLMFilter
	history := make([]llm.DialogueTurn, 0, len(beats))

	firstFiltered, firstCard, err := h.generateBeatTurn(ctx, input, beats[0], len(beats) == 1, len(charCardsSlice) == 1, charNames, charCards, nameToID, &history, skipLLMFilter, broadcasterID, msgUUID)
	if err != nil {
		logger.Error("failed to generate first dialogue turn", "err", err)
		return fmt.Errorf("failed to generate first dialogue turn: %w", err)
	}
	if firstCard == nil || input.State.IsSkipped(msgUUID) {
		return nil
	}

	stageActive := false
	defer func() {
		if stageActive && !input.State.IsSkipped(msgUUID) {
			eventWriter(cleanEvent())
			eventWriter(&conns.DataEvent{
				EventType: conns.EventTypeImage,
				EventData: []byte(" "),
			})
		}
	}()

	stageActive = true
	eventWriter(characterImageEvent(firstCard.ID))

	curDone, err := h.service.playTTSStreaming(ctx, logger, eventWriter, input.AudioWriter, firstFiltered, msgUUID, firstCard.Data.VoiceReference, input.State, input.UserSettings, nil)
	if err != nil {
		logger.Error("failed to play TTS", "err", err)
		return nil
	}

	// Pipeline at most one turn ahead: while curDone plays, generate and start
	// gated synthesis for beats[i], then wait for curDone before moving on.
	for i := 1; i < len(beats); i++ {
		if input.State.IsSkipped(msgUUID) || ctx.Err() != nil {
			break
		}

		nextText, nextCard, err := h.generateBeatTurn(ctx, input, beats[i], i == len(beats)-1, false, charNames, charCards, nameToID, &history, skipLLMFilter, broadcasterID, msgUUID)
		if err != nil {
			logger.Error("failed to prepare next agentic turn", "turn", i, "err", err)
			break
		}
		if nextCard == nil || input.State.IsSkipped(msgUUID) || ctx.Err() != nil {
			break
		}

		gate := make(chan struct{})
		go func(prev <-chan struct{}, cardID uuid.UUID) {
			defer close(gate)
			select {
			case <-prev:
				if !input.State.IsSkipped(msgUUID) && ctx.Err() == nil {
					eventWriter(characterImageEvent(cardID))
				}
			case <-ctx.Done():
			}
		}(curDone, nextCard.ID)

		nextDone, err := h.service.playTTSStreaming(ctx, logger, eventWriter, input.AudioWriter, nextText, msgUUID, nextCard.Data.VoiceReference, input.State, input.UserSettings, gate)
		if err != nil {
			logger.Error("failed to play TTS", "turn", i, "err", err)
			break
		}

		select {
		case <-curDone:
		case <-ctx.Done():
			return nil
		}
		curDone = nextDone
	}

	select {
	case <-curDone:
	case <-ctx.Done():
	}

	return nil
}

func (h *AgenticHandler) generateBeatTurn(
	ctx context.Context,
	input InteractionInput,
	beat agentic.SceneBeat,
	isFinalTurn bool,
	singleChar bool,
	charNames []string,
	charCards map[uuid.UUID]*db.Card,
	nameToID map[string]uuid.UUID,
	history *[]llm.DialogueTurn,
	skipLLMFilter bool,
	broadcasterID uuid.UUID,
	msgUUID uuid.UUID,
) (string, *db.Card, error) {
	speakerID, ok := nameToID[normalizeSpeakerKey(beat.Speaker)]
	if !ok {
		return "", nil, fmt.Errorf("planner returned unknown speaker: %s", beat.Speaker)
	}
	card, ok := charCards[speakerID]
	if !ok {
		return "", nil, fmt.Errorf("character card not found for speaker %s", beat.Speaker)
	}

	var response string
	var err error
	if singleChar {
		response, err = h.llmModel.CharacterReply(ctx, card, input.Requester, input.Message, nil)
	} else {
		response, err = h.llmModel.DialogueScene(ctx, card, llm.DialogueInput{
			Scenario:    input.Message,
			Cast:        charNames,
			BeatGoal:    beat.Goal,
			History:     *history,
			IsFinalTurn: isFinalTurn,
		})
	}
	if err != nil {
		return "", nil, fmt.Errorf("failed to generate response: %w", err)
	}
	if input.State.IsSkipped(msgUUID) {
		return "", nil, nil
	}

	cleanResponse := cleanDialogueResponse(card.Name, response)
	*history = append(*history, llm.DialogueTurn{Speaker: card.Name, Text: cleanResponse})
	archive.RecordTurn(ctx, archive.AgenticTurn{CardID: card.ID.String(), Speaker: card.Name, Text: cleanResponse})
	h.publishTranscript(ctx, broadcasterID, msgUUID, *history)

	filtered, err := h.filterTurn(ctx, input.UserSettings, input.Message, cleanResponse, skipLLMFilter)
	if err != nil {
		return "", nil, fmt.Errorf("failed to filter turn: %w", err)
	}
	return filtered, card, nil
}

func (h *AgenticHandler) publishTranscript(ctx context.Context, broadcasterID, msgUUID uuid.UUID, history []llm.DialogueTurn) {
	if h.db == nil || msgUUID == uuid.Nil || broadcasterID == uuid.Nil || h.service == nil || h.service.connManager == nil {
		return
	}
	var b strings.Builder
	for i, tr := range history {
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "%s: %s", strings.TrimSpace(tr.Speaker), tr.Text)
	}
	_ = h.db.UpdateMessageData(ctx, msgUUID, &db.MessageData{AIResponse: b.String()})
	h.service.connManager.NotifyControlPanel(broadcasterID)
}

func pickRandomCharacters(chars []db.CharacterBasicInfo, count int) []db.CharacterBasicInfo {
	n := min(count, len(chars))
	if n <= 0 {
		return nil
	}
	perm := rand.Perm(len(chars))
	out := make([]db.CharacterBasicInfo, n)
	for i := 0; i < n; i++ {
		out[i] = chars[perm[i]]
	}
	return out
}

func characterImageEvent(cardID uuid.UUID) *conns.DataEvent {
	return &conns.DataEvent{
		EventType: conns.EventTypeImage,
		EventData: []byte(fmt.Sprintf("/characters/%s/image", cardID)),
	}
}

func normalizeSpeakerKey(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

// filterTurn censors one character line for speech. A turn is model output
// answering the viewer's scenario, so it is judged the way an AI reply is.
func (h *AgenticHandler) filterTurn(ctx context.Context, userSettings *db.UserSettings, scenario, text string, skipLLM bool) (string, error) {
	run, err := h.service.filterReplySpans(ctx, userSettings, scenario, text, skipLLM)
	if err != nil {
		return "", err
	}
	recordFilter(ctx, run, nil)
	return textfilter.Censor(text, run.Spans(), "(filtered)"), nil
}

func stripCI(prefix, msg string) string {
	if prefix == "" || msg == "" {
		return msg
	}

	trimmed := strings.TrimLeft(msg, " \t\r\n")
	if len(trimmed) < len(prefix) {
		return msg
	}

	if !strings.EqualFold(trimmed[:len(prefix)], prefix) {
		return msg
	}

	return strings.TrimLeft(trimmed[len(prefix):], " \t\r\n")
}

func stripLeadingSpeakerPrefix(speaker, msg string) string {
	speaker = strings.TrimSpace(speaker)
	if speaker == "" || msg == "" {
		return msg
	}

	msg = stripCI(speaker+":", msg)
	msg = stripCI(speaker+" :", msg)

	return strings.TrimSpace(msg)
}

func stripOuterQuotes(msg string) string {
	s := strings.TrimSpace(msg)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' && !strings.Contains(s[1:len(s)-1], `"`) {
		return strings.TrimSpace(s[1 : len(s)-1])
	}
	if strings.HasPrefix(s, "“") && strings.HasSuffix(s, "”") {
		inner := strings.TrimSuffix(strings.TrimPrefix(s, "“"), "”")
		if !strings.ContainsAny(inner, "“”") {
			return strings.TrimSpace(inner)
		}
	}
	return s
}

func cleanDialogueResponse(speaker, msg string) string {
	msg = stripLeadingSpeakerPrefix(speaker, msg)
	msg = stripOuterQuotes(msg)
	return stripLeadingSpeakerPrefix(speaker, msg)
}
