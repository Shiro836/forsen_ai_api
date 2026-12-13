package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	defaultSlotsPoll     = 300 * time.Millisecond
	defaultSlotsFallback = 5 * time.Second
	gateWarnEvery        = time.Minute
)

// slotsGate pauses background distillation until llama-server reports every
// slot idle, so async profile updates never contend with live stream replies.
type slotsGate struct {
	logger   *slog.Logger
	client   *http.Client
	url      string
	poll     time.Duration
	fallback time.Duration

	mu         sync.Mutex
	lastWarn   time.Time
	suppressed int
}

func newSlotsGate(logger *slog.Logger, slotsURL string) *slotsGate {
	u := strings.TrimSpace(slotsURL)
	if u == "" {
		return nil
	}
	return &slotsGate{
		logger:   logger,
		client:   &http.Client{Timeout: 2 * time.Second},
		url:      u,
		poll:     defaultSlotsPoll,
		fallback: defaultSlotsFallback,
	}
}

func (g *slotsGate) Wait(ctx context.Context) error {
	if g == nil {
		return nil
	}
	for {
		idle, err := g.idle(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			g.warn(err)
			return sleepCtx(ctx, g.fallback)
		}
		if idle {
			return nil
		}
		if err := sleepCtx(ctx, g.poll); err != nil {
			return err
		}
	}
}

func (g *slotsGate) idle(ctx context.Context) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.url, nil)
	if err != nil {
		return false, fmt.Errorf("build slots request: %w", err)
	}
	resp, err := g.client.Do(req)
	if err != nil {
		return false, fmt.Errorf("fetch slots: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("fetch slots: status %s", resp.Status)
	}

	var slots []struct {
		IsProcessing bool `json:"is_processing"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&slots); err != nil {
		return false, fmt.Errorf("decode slots: %w", err)
	}
	// Empty slot lists are rejected so a misconfigured URL cannot disable gating.
	if len(slots) == 0 {
		return false, fmt.Errorf("decode slots: response listed no slots")
	}
	for _, slot := range slots {
		if slot.IsProcessing {
			return false, nil
		}
	}
	return true, nil
}

func (g *slotsGate) warn(cause error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if !g.lastWarn.IsZero() && time.Since(g.lastWarn) < gateWarnEvery {
		g.suppressed++
		return
	}

	g.logger.Warn("llama-server slots unreadable, pacing memory distillation on fallback interval",
		"err", cause, "url", g.url, "interval", g.fallback, "suppressed", g.suppressed)
	g.lastWarn = time.Now()
	g.suppressed = 0
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
