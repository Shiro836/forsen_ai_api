package ingest

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Its-donkey/kappopher/helix"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type reauthUpdate struct {
	broadcasterID string
	needsReauth   bool
}

func newTestEventSub(t *testing.T, handler http.HandlerFunc, now *time.Time, setNeedsReauth func(context.Context, string, bool) error) *eventSub {
	t.Helper()

	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	auth := helix.NewAuthClient(helix.AuthConfig{ClientID: "test-client", ClientSecret: "test-secret"})
	auth.SetToken(&helix.Token{AccessToken: "app-token", ExpiresAt: time.Now().Add(time.Hour)})
	app := &appClient{
		Client: helix.NewClient("test-client", auth, helix.WithBaseURL(srv.URL)),
		auth:   auth,
	}

	es := newEventSub(slog.New(slog.NewTextHandler(io.Discard, nil)), EventSubConfig{}, app, setNeedsReauth)
	es.conduitID = "conduit-1"
	es.now = func() time.Time { return *now }
	return es
}

func TestEventSubForbiddenBackoffAndReauthFlag(t *testing.T) {
	var calls atomic.Int32
	status := http.StatusForbidden

	var mu sync.Mutex
	var updates []reauthUpdate
	record := func(_ context.Context, broadcasterID string, needsReauth bool) error {
		mu.Lock()
		defer mu.Unlock()
		updates = append(updates, reauthUpdate{broadcasterID, needsReauth})
		return nil
	}

	clock := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	es := newTestEventSub(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if status != http.StatusAccepted {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error":   http.StatusText(status),
				"status":  status,
				"message": "subscription missing proper authorization",
			})
			return
		}
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{"id": "sub-1", "status": "enabled"}},
		})
	}, &clock, record)

	key := subKey{eventType: helix.EventSubTypeChannelPointsRedemptionAdd, broadcasterID: "42"}
	desired := map[subKey]struct{}{key: {}}
	t0 := clock.Add(-time.Hour)
	es.setDesired(desired, map[string]time.Time{"42": t0}, map[string]bool{})

	es.sync(context.Background())
	require.Equal(t, int32(1), calls.Load())
	assert.Equal(t, []reauthUpdate{{"42", true}}, updates)

	clock = clock.Add(eventSubRetryDelay + time.Minute)
	es.sync(context.Background())
	assert.Equal(t, int32(1), calls.Load(), "403 must not retry on the 10-minute transient timer")

	clock = clock.Add(eventSubForbiddenRetryDelay)
	es.sync(context.Background())
	assert.Equal(t, int32(2), calls.Load(), "403 retries once the 24-hour cooldown expires")
	assert.Equal(t, []reauthUpdate{{"42", true}}, updates, "already-flagged user is not re-written")

	status = http.StatusAccepted
	es.setDesired(desired, map[string]time.Time{"42": clock.Add(time.Second)}, map[string]bool{"42": true})
	es.sync(context.Background())
	assert.Equal(t, int32(3), calls.Load(), "re-authorization clears the 403 cooldown immediately")
	assert.Equal(t, "sub-1", es.live[key])
	assert.Equal(t, []reauthUpdate{{"42", true}, {"42", false}}, updates)
}

func TestEventSubReauthFlagStaysUntilAllDesiredLive(t *testing.T) {
	var allowRedeem atomic.Bool

	var mu sync.Mutex
	var updates []reauthUpdate
	record := func(_ context.Context, broadcasterID string, needsReauth bool) error {
		mu.Lock()
		defer mu.Unlock()
		updates = append(updates, reauthUpdate{broadcasterID, needsReauth})
		return nil
	}

	clock := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	es := newTestEventSub(t, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Type string `json:"type"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		if body.Type == helix.EventSubTypeChannelPointsRedemptionAdd && !allowRedeem.Load() {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error":   "Forbidden",
				"status":  403,
				"message": "subscription missing proper authorization",
			})
			return
		}
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{"id": "sub-" + body.Type, "status": "enabled"}},
		})
	}, &clock, record)

	kChat := subKey{eventType: helix.EventSubTypeChannelChatMessage, broadcasterID: "77"}
	kRedeem := subKey{eventType: helix.EventSubTypeChannelPointsRedemptionAdd, broadcasterID: "77"}
	desired := map[subKey]struct{}{kChat: {}, kRedeem: {}}
	es.setDesired(desired, map[string]time.Time{"77": clock}, map[string]bool{})

	es.sync(context.Background())
	assert.Equal(t, []reauthUpdate{{"77", true}}, updates, "one live sub must not clear reauth while another is 403")

	allowRedeem.Store(true)
	es.setDesired(desired, map[string]time.Time{"77": clock.Add(time.Second)}, map[string]bool{"77": true})
	es.sync(context.Background())
	assert.Equal(t, []reauthUpdate{{"77", true}, {"77", false}}, updates)
}

func TestEventSubTransientErrorUsesShortRetry(t *testing.T) {
	var calls atomic.Int32
	clock := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	es := newTestEventSub(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error":   "Internal Server Error",
			"status":  500,
			"message": "boom",
		})
	}, &clock, nil)

	key := subKey{eventType: helix.EventSubTypeChannelChatMessage, broadcasterID: "99"}
	es.setDesired(map[subKey]struct{}{key: {}}, map[string]time.Time{"99": clock}, map[string]bool{})

	es.sync(context.Background())
	require.Equal(t, int32(1), calls.Load())
	assert.False(t, es.needsReauth["99"], "transient 500 must not flag reauth")

	clock = clock.Add(eventSubRetryDelay - time.Second)
	es.sync(context.Background())
	assert.Equal(t, int32(1), calls.Load())

	clock = clock.Add(time.Second)
	es.sync(context.Background())
	assert.Equal(t, int32(2), calls.Load())

	es.setDesired(map[subKey]struct{}{}, map[string]time.Time{}, map[string]bool{})
	assert.Empty(t, es.retryAt, "removed subscriptions drop their retry state")
}
