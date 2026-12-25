package ingest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"app/db"

	"github.com/Its-donkey/kappopher/helix"
)

type EventSubConfig struct {
	// Callback is the public https URL Twitch delivers to; empty turns EventSub off.
	Callback string `yaml:"callback"`
	Secret   string `yaml:"secret"`
}

const (
	eventSubSyncInterval        = 10 * time.Second
	eventSubRelistInterval      = 10 * time.Minute
	eventSubRetryDelay          = 10 * time.Minute
	eventSubForbiddenRetryDelay = 24 * time.Hour

	scopeBitsRead = "bits:read"
)

// Reading a channel's chat through the event feed takes all three, granted by
// the streamer, who is then the one reading their own chat.
var chatScopes = []string{"user:read:chat", "user:bot", "channel:bot"}

type subKey struct {
	eventType     string
	broadcasterID string
}

func (k subKey) condition() map[string]string {
	condition := map[string]string{"broadcaster_user_id": k.broadcasterID}
	switch k.eventType {
	case helix.EventSubTypeChannelFollow:
		condition["moderator_user_id"] = k.broadcasterID
	case helix.EventSubTypeChannelChatMessage, helix.EventSubTypeChannelChatNotification:
		condition["user_id"] = k.broadcasterID
	}
	return condition
}

func subKeyOf(sub helix.EventSubSubscription) subKey {
	return subKey{sub.Type, sub.Condition["broadcaster_user_id"]}
}

type eventSub struct {
	logger         *slog.Logger
	cfg            EventSubConfig
	app            *appClient
	now            func() time.Time
	setNeedsReauth func(ctx context.Context, broadcasterID string, needsReauth bool) error

	conduitID string

	lock         sync.Mutex
	desired      map[subKey]struct{}
	live         map[subKey]string
	retryAt      map[subKey]time.Time
	forbidden    map[subKey]struct{}
	tokenUpdated map[string]time.Time
	needsReauth  map[string]bool

	notifications chan *helix.EventSubWebhookMessage
}

func newEventSub(logger *slog.Logger, cfg EventSubConfig, app *appClient, setNeedsReauth func(ctx context.Context, broadcasterID string, needsReauth bool) error) *eventSub {
	return &eventSub{
		logger:         logger,
		cfg:            cfg,
		app:            app,
		now:            time.Now,
		setNeedsReauth: setNeedsReauth,
		desired:        make(map[subKey]struct{}),
		live:           make(map[subKey]string),
		retryAt:        make(map[subKey]time.Time),
		forbidden:      make(map[subKey]struct{}),
		tokenUpdated:   make(map[string]time.Time),
		needsReauth:    make(map[string]bool),
		notifications:  make(chan *helix.EventSubWebhookMessage, 1024),
	}
}

// desiredSubscriptions asks for a second copy of whatever chat is ingested
// for: the event feed delivers the same messages and notices under the same
// ids, so a line chat loses still arrives. Redemptions add what chat never
// says; follows are in no chat at all.
func desiredSubscriptions(u *db.IngestUser) []subKey {
	lane := u.Settings.LaneEnabled

	var eventTypes []string
	if u.HasRewardButton {
		eventTypes = append(eventTypes, helix.EventSubTypeChannelPointsRedemptionAdd)
		if slices.Contains(u.TokenScopes, scopeBitsRead) {
			eventTypes = append(eventTypes, helix.EventSubTypeChannelCustomPowerUpRedemptionAdd)
		}
	}

	readsChat := !slices.ContainsFunc(chatScopes, func(scope string) bool { return !slices.Contains(u.TokenScopes, scope) })
	if readsChat && (u.HasRewardButton || u.Settings.ChatCommands || lane(db.MsgClassBits) || lane(db.MsgClassChat)) {
		eventTypes = append(eventTypes, helix.EventSubTypeChannelChatMessage)
	}
	if readsChat && (lane(db.MsgClassSub) || lane(db.MsgClassRaid) || lane(db.MsgClassStreak)) {
		eventTypes = append(eventTypes, helix.EventSubTypeChannelChatNotification)
	}

	if lane(db.MsgClassFollow) {
		eventTypes = append(eventTypes, helix.EventSubTypeChannelFollow)
	}

	broadcasterID := strconv.Itoa(u.TwitchUserID)
	keys := make([]subKey, len(eventTypes))
	for i, eventType := range eventTypes {
		keys[i] = subKey{eventType, broadcasterID}
	}
	return keys
}

func (e *eventSub) setDesired(desired map[subKey]struct{}, tokenUpdated map[string]time.Time, needsReauth map[string]bool) {
	e.lock.Lock()
	defer e.lock.Unlock()

	for broadcasterID, ts := range tokenUpdated {
		if prev, ok := e.tokenUpdated[broadcasterID]; ok && ts.After(prev) {
			for key := range e.retryAt {
				if key.broadcasterID == broadcasterID {
					delete(e.retryAt, key)
				}
			}
		}
	}
	for key := range e.retryAt {
		if _, ok := desired[key]; !ok {
			delete(e.retryAt, key)
		}
	}
	for key := range e.forbidden {
		if _, ok := desired[key]; !ok {
			delete(e.forbidden, key)
		}
	}

	e.tokenUpdated = tokenUpdated
	e.needsReauth = needsReauth
	e.desired = desired
}

func (e *eventSub) updateNeedsReauth(ctx context.Context, broadcasterID string, needsReauth bool) {
	if e.setNeedsReauth == nil {
		e.lock.Lock()
		e.needsReauth[broadcasterID] = needsReauth
		e.lock.Unlock()
		return
	}

	e.lock.Lock()
	current := e.needsReauth[broadcasterID]
	e.lock.Unlock()
	if current == needsReauth {
		return
	}

	if err := e.setNeedsReauth(ctx, broadcasterID, needsReauth); err != nil {
		e.logger.Error("eventsub update needs_reauth failed", "broadcaster", broadcasterID, "needs_reauth", needsReauth, "err", err)
		return
	}

	e.lock.Lock()
	e.needsReauth[broadcasterID] = needsReauth
	e.lock.Unlock()
}

func isEventSubForbidden(err error) bool {
	var apiErr *helix.APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden
}

func (e *eventSub) handler() http.Handler {
	return helix.NewEventSubWebhookHandler(
		helix.WithWebhookSecret(e.cfg.Secret),
		// Twitch revokes subscriptions of slow responders, so the work happens off the request.
		helix.WithNotificationHandler(func(msg *helix.EventSubWebhookMessage) {
			select {
			case e.notifications <- msg:
			default:
				e.logger.Error("eventsub notification dropped, worker is behind", "type", msg.SubscriptionType, "message_id", msg.MessageID)
			}
		}),
		helix.WithRevocationHandler(func(msg *helix.EventSubWebhookMessage) {
			key := subKeyOf(msg.Subscription)
			e.logger.Warn("eventsub subscription revoked", "type", key.eventType, "broadcaster", key.broadcasterID, "status", msg.Subscription.Status)

			delay := eventSubRetryDelay
			authRevoked := msg.Subscription.Status == "authorization_revoked" || msg.Subscription.Status == "user_removed"
			if authRevoked {
				delay = eventSubForbiddenRetryDelay
			}

			e.lock.Lock()
			delete(e.live, key)
			e.retryAt[key] = e.now().Add(delay)
			if authRevoked {
				e.forbidden[key] = struct{}{}
			}
			e.lock.Unlock()

			if authRevoked {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				e.updateNeedsReauth(ctx, key.broadcasterID, true)
			}
		}),
	)
}

func (e *eventSub) run(ctx context.Context, handle func(context.Context, *helix.EventSubWebhookMessage)) {
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case msg := <-e.notifications:
				metrics.EventSubNotifications.WithLabelValues(msg.SubscriptionType).Inc()
				handle(ctx, msg)
			}
		}
	}()

	syncTicker := time.NewTicker(eventSubSyncInterval)
	defer syncTicker.Stop()

	var relisted time.Time
	for {
		if time.Since(relisted) >= eventSubRelistInterval {
			if err := e.relist(ctx); err != nil {
				e.logger.Error("eventsub relist failed", "err", err)
			} else {
				relisted = time.Now()
			}
		}
		if !relisted.IsZero() {
			e.sync(ctx)
		}

		select {
		case <-ctx.Done():
			return
		case <-syncTicker.C:
		}
	}
}

// The client id is shared between deployments, so a conduit is recognised as
// ours by the callback its shard delivers to.
func (e *eventSub) findConduit(ctx context.Context) (conduitID string, enabled bool, err error) {
	var conduits *helix.Response[helix.Conduit]
	if err := e.app.call(ctx, func() (err error) {
		conduits, err = e.app.GetConduits(ctx)
		return err
	}); err != nil {
		return "", false, fmt.Errorf("get conduits: %w", err)
	}

	for _, conduit := range conduits.Data {
		var shards *helix.GetConduitShardsResponse
		if err := e.app.call(ctx, func() (err error) {
			shards, err = e.app.GetConduitShards(ctx, &helix.GetConduitShardsParams{ConduitID: conduit.ID})
			return err
		}); err != nil {
			return "", false, fmt.Errorf("get shards of conduit %s: %w", conduit.ID, err)
		}

		for _, shard := range shards.Data {
			if shard.Transport.Callback == e.cfg.Callback {
				return conduit.ID, shard.Status == "enabled", nil
			}
		}
	}

	return "", false, nil
}

func (e *eventSub) ensureConduit(ctx context.Context) error {
	conduitID, enabled, err := e.findConduit(ctx)
	if err != nil {
		return err
	}

	if conduitID == "" {
		var conduit *helix.Conduit
		if err := e.app.call(ctx, func() (err error) {
			conduit, err = e.app.CreateConduit(ctx, 1)
			return err
		}); err != nil {
			return fmt.Errorf("create conduit: %w", err)
		}
		conduitID = conduit.ID
		e.logger.Info("eventsub conduit created", "conduit", conduitID)
	}
	e.conduitID = conduitID

	if enabled {
		return nil
	}

	var updated *helix.UpdateConduitShardsResponse
	if err := e.app.call(ctx, func() (err error) {
		updated, err = e.app.UpdateConduitShards(ctx, &helix.UpdateConduitShardsParams{
			ConduitID: conduitID,
			Shards: []helix.UpdateConduitShardParams{{
				ID:        "0",
				Transport: helix.UpdateConduitShardTransport{Method: "webhook", Callback: e.cfg.Callback, Secret: e.cfg.Secret},
			}},
		})
		return err
	}); err != nil {
		return fmt.Errorf("update conduit shard: %w", err)
	}
	if len(updated.Errors) > 0 {
		return fmt.Errorf("update conduit shard: %s (%s)", updated.Errors[0].Message, updated.Errors[0].Code)
	}

	e.logger.Info("eventsub shard pointed at webhook", "conduit", conduitID, "callback", e.cfg.Callback)
	return nil
}

func (e *eventSub) relist(ctx context.Context) error {
	if err := e.ensureConduit(ctx); err != nil {
		return err
	}

	var subs []helix.EventSubSubscription
	if err := e.app.call(ctx, func() (err error) {
		subs, err = e.app.GetAllSubscriptions(ctx, &helix.GetEventSubSubscriptionsParams{ConduitID: e.conduitID})
		return err
	}); err != nil {
		return fmt.Errorf("list subscriptions: %w", err)
	}

	live := make(map[subKey]string, len(subs))
	for _, sub := range subs {
		if sub.Transport.ConduitID != e.conduitID {
			continue
		}

		key := subKeyOf(sub)
		if _, duplicate := live[key]; sub.Status != "enabled" || duplicate {
			e.logger.Warn("eventsub removing subscription", "type", sub.Type, "broadcaster", key.broadcasterID, "status", sub.Status)
			e.unsubscribe(ctx, sub.ID)
			continue
		}
		live[key] = sub.ID
	}

	e.lock.Lock()
	e.live = live
	e.lock.Unlock()

	return nil
}

func (e *eventSub) unsubscribe(ctx context.Context, subscriptionID string) {
	if err := e.app.call(ctx, func() error {
		return e.app.DeleteEventSubSubscription(ctx, subscriptionID)
	}); err != nil {
		e.logger.Error("eventsub unsubscribe failed", "subscription", subscriptionID, "err", err)
	}
}

func (e *eventSub) sync(ctx context.Context) {
	now := e.now()

	e.lock.Lock()
	var missing []subKey
	for key := range e.desired {
		if _, ok := e.live[key]; !ok && !now.Before(e.retryAt[key]) {
			missing = append(missing, key)
		}
	}
	orphaned := make(map[subKey]string)
	for key, id := range e.live {
		if _, ok := e.desired[key]; !ok {
			orphaned[key] = id
		}
	}
	e.lock.Unlock()

	for _, key := range missing {
		var sub *helix.EventSubSubscription
		err := e.app.call(ctx, func() (err error) {
			sub, err = e.app.CreateEventSubSubscription(ctx, &helix.CreateEventSubSubscriptionParams{
				Type:      key.eventType,
				Version:   helix.GetEventSubVersion(key.eventType),
				Condition: key.condition(),
				Transport: helix.CreateEventSubTransport{Method: "conduit", ConduitID: e.conduitID},
			})
			return err
		})

		var markForbidden bool
		e.lock.Lock()
		if err != nil {
			metrics.EventSubSubscribeFailures.WithLabelValues(key.eventType).Inc()
			if isEventSubForbidden(err) {
				e.logger.Warn("eventsub subscribe forbidden", "type", key.eventType, "broadcaster", key.broadcasterID, "err", err)
				e.retryAt[key] = now.Add(eventSubForbiddenRetryDelay)
				e.forbidden[key] = struct{}{}
				markForbidden = true
			} else {
				e.logger.Error("eventsub subscribe failed", "type", key.eventType, "broadcaster", key.broadcasterID, "err", err)
				e.retryAt[key] = now.Add(eventSubRetryDelay)
			}
		} else {
			e.logger.Info("eventsub subscribed", "type", key.eventType, "broadcaster", key.broadcasterID, "status", sub.Status)
			delete(e.retryAt, key)
			delete(e.forbidden, key)
			e.live[key] = sub.ID
		}
		e.lock.Unlock()

		if markForbidden {
			e.updateNeedsReauth(ctx, key.broadcasterID, true)
		}
	}

	for key, id := range orphaned {
		e.logger.Info("eventsub unsubscribing", "type", key.eventType, "broadcaster", key.broadcasterID)
		e.unsubscribe(ctx, id)

		e.lock.Lock()
		delete(e.live, key)
		e.lock.Unlock()
	}

	var clearReauth []string
	e.lock.Lock()
	for broadcasterID, flagged := range e.needsReauth {
		if !flagged {
			continue
		}
		hasDesired := false
		allLive := true
		for key := range e.desired {
			if key.broadcasterID != broadcasterID {
				continue
			}
			hasDesired = true
			if _, ok := e.live[key]; !ok {
				allLive = false
				break
			}
			if _, bad := e.forbidden[key]; bad {
				allLive = false
				break
			}
		}
		if hasDesired && allLive {
			clearReauth = append(clearReauth, broadcasterID)
		}
	}
	metrics.EventSubSubscriptions.Set(float64(len(e.live)))
	e.lock.Unlock()

	for _, broadcasterID := range clearReauth {
		e.updateNeedsReauth(ctx, broadcasterID, false)
	}
}
