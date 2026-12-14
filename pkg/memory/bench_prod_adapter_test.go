//go:build membench

package memory_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"app/pkg/llm"
	"app/pkg/memory"
	"app/pkg/oai"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

const (
	defaultProdBenchEmbedURL = "http://127.0.0.1:17997"
	defaultProdBenchLLMURL   = "http://127.0.0.1:13334"
)

type countingGuidedClient struct {
	inner        memory.GuidedClient
	calls        atomic.Int64
	promptTokens atomic.Int64
	outputTokens atomic.Int64
}

func approxMessagesTokens(messages []llm.Message) int {
	chars := 0
	for _, m := range messages {
		chars += len(m.StrContent)
		for _, c := range m.Content {
			chars += len(c.Text)
		}
	}
	return chars / 4
}

func (c *countingGuidedClient) AskGuided(ctx context.Context, messages []llm.Message, schema json.RawMessage, temperature float64) (string, error) {
	c.calls.Add(1)
	c.promptTokens.Add(int64(approxMessagesTokens(messages)))
	out, err := c.inner.AskGuided(ctx, messages, schema, temperature)
	if err == nil {
		c.outputTokens.Add(int64(len(out) / 4))
	}
	return out, err
}

func (c *countingGuidedClient) snapshot() (calls, promptTok, outTok int64) {
	return c.calls.Load(), c.promptTokens.Load(), c.outputTokens.Load()
}

type benchViewerKey struct {
	channelID uuid.UUID
	cardID    uuid.UUID
	viewerID  int64
}

// benchMemStore is an in-memory memory.Store matching db/memory.go and
// cmd/app/memory_store.go filtering, ordering, and profile semantics.
type benchMemStore struct {
	mu                 sync.Mutex
	episodes           []memory.Episode
	profiles           map[benchViewerKey]*memory.ViewerProfile
	crossStreamerOptIn map[uuid.UUID]bool
}

func newBenchMemStore() *benchMemStore {
	return &benchMemStore{
		profiles:           make(map[benchViewerKey]*memory.ViewerProfile),
		crossStreamerOptIn: make(map[uuid.UUID]bool),
	}
}

func cloneEpisode(ep memory.Episode) memory.Episode {
	if ep.CardID != nil {
		id := *ep.CardID
		ep.CardID = &id
	}
	if len(ep.Embedding) > 0 {
		ep.Embedding = append([]float32(nil), ep.Embedding...)
	}
	if ep.LastUsedAt != nil {
		ts := *ep.LastUsedAt
		ep.LastUsedAt = &ts
	}
	return ep
}

func sortEpisodesDesc(list []memory.Episode) {
	sort.Slice(list, func(i, j int) bool {
		if !list[i].CreatedAt.Equal(list[j].CreatedAt) {
			return list[i].CreatedAt.After(list[j].CreatedAt)
		}
		return bytes.Compare(list[i].ID[:], list[j].ID[:]) > 0
	})
}

func (s *benchMemStore) InsertEpisode(_ context.Context, ep memory.Episode) (uuid.UUID, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	stored := cloneEpisode(ep)
	if stored.ID == uuid.Nil {
		stored.ID = uuid.New()
	}
	if stored.Importance <= 0 {
		stored.Importance = 1.0
	}
	s.episodes = append(s.episodes, stored)
	return stored.ID, nil
}

func (s *benchMemStore) ListCandidates(_ context.Context, filter memory.QueryFilter) ([]memory.Episode, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	limit := filter.Limit
	if limit <= 0 {
		limit = 400
	}

	// Matches cmd/app/memory_store.go: omit ViewerTwitchID so candidate pool
	// contains both the viewer's own history and room context from other viewers.
	out := make([]memory.Episode, 0, len(s.episodes))
	for _, ep := range s.episodes {
		sameChannel := ep.ChannelID == filter.ChannelID
		sameCard := filter.CardID != uuid.Nil && ep.CardID != nil && *ep.CardID == filter.CardID

		var localMatch bool
		if !filter.CrossChar && filter.CardID != uuid.Nil {
			localMatch = sameChannel && sameCard
		} else {
			localMatch = sameChannel
		}

		crossMatch := false
		if filter.CrossStreamer && filter.CardID != uuid.Nil {
			crossMatch = sameCard && !sameChannel && s.crossStreamerOptIn[ep.ChannelID]
		}

		if localMatch || crossMatch {
			out = append(out, cloneEpisode(ep))
		}
	}

	sortEpisodesDesc(out)
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *benchMemStore) ListRecentChannelEpisodes(_ context.Context, channelID uuid.UUID, limit int) ([]memory.Episode, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]memory.Episode, 0)
	for _, ep := range s.episodes {
		if ep.ChannelID == channelID {
			out = append(out, cloneEpisode(ep))
		}
	}
	sortEpisodesDesc(out)
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *benchMemStore) ListViewerEpisodes(_ context.Context, channelID, cardID uuid.UUID, viewerTwitchID int64, limit int) ([]memory.Episode, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]memory.Episode, 0)
	for _, ep := range s.episodes {
		if ep.ChannelID != channelID || ep.ViewerTwitchID != viewerTwitchID {
			continue
		}
		if cardID != uuid.Nil && (ep.CardID == nil || *ep.CardID != cardID) {
			continue
		}
		out = append(out, cloneEpisode(ep))
	}
	sortEpisodesDesc(out)
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *benchMemStore) TouchEpisodes(_ context.Context, ids []uuid.UUID, usedAt time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	if usedAt.IsZero() {
		usedAt = time.Now().UTC()
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	idSet := make(map[uuid.UUID]bool, len(ids))
	for _, id := range ids {
		idSet[id] = true
	}
	for i := range s.episodes {
		if idSet[s.episodes[i].ID] {
			ts := usedAt
			s.episodes[i].LastUsedAt = &ts
		}
	}
	return nil
}

func (s *benchMemStore) PruneChannelEpisodes(_ context.Context, channelID uuid.UUID, keep int) error {
	if keep <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var chEps []memory.Episode
	for _, ep := range s.episodes {
		if ep.ChannelID == channelID {
			chEps = append(chEps, ep)
		}
	}
	if len(chEps) <= keep {
		return nil
	}
	sortEpisodesDesc(chEps)
	dropIDs := make(map[uuid.UUID]bool, len(chEps)-keep)
	for _, ep := range chEps[keep:] {
		dropIDs[ep.ID] = true
	}
	kept := s.episodes[:0]
	for _, ep := range s.episodes {
		if !dropIDs[ep.ID] {
			kept = append(kept, ep)
		}
	}
	s.episodes = kept
	return nil
}

func (s *benchMemStore) GetViewerProfile(_ context.Context, channelID, cardID uuid.UUID, viewerTwitchID int64, crossChar bool) (*memory.ViewerProfile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !crossChar {
		p := s.profiles[benchViewerKey{channelID: channelID, cardID: cardID, viewerID: viewerTwitchID}]
		if p == nil {
			return nil, nil
		}
		cp := *p
		cp.Facts = append([]string(nil), p.Facts...)
		if p.LastUsedAt != nil {
			ts := *p.LastUsedAt
			cp.LastUsedAt = &ts
		}
		return &cp, nil
	}

	var list []*memory.ViewerProfile
	for k, p := range s.profiles {
		if k.channelID == channelID && k.viewerID == viewerTwitchID {
			list = append(list, p)
		}
	}
	if len(list) == 0 {
		return nil, nil
	}
	sort.Slice(list, func(i, j int) bool { return list[i].UpdatedAt.After(list[j].UpdatedAt) })
	merged := memory.ViewerProfile{
		ChannelID:      channelID,
		CardID:         cardID,
		ViewerTwitchID: viewerTwitchID,
		ViewerLogin:    list[0].ViewerLogin,
		UpdatedAt:      list[0].UpdatedAt,
	}
	seen := make(map[string]bool)
	addFacts := func(facts []string) {
		for _, f := range facts {
			key := strings.ToLower(strings.TrimSpace(f))
			if key == "" || seen[key] || len(merged.Facts) >= 4 {
				continue
			}
			seen[key] = true
			merged.Facts = append(merged.Facts, f)
		}
	}
	for _, p := range list {
		merged.TurnCount += p.TurnCount
		if p.LastUsedAt != nil && (merged.LastUsedAt == nil || p.LastUsedAt.After(*merged.LastUsedAt)) {
			ts := *p.LastUsedAt
			merged.LastUsedAt = &ts
		}
		if cardID != uuid.Nil && p.CardID == cardID {
			addFacts(p.Facts)
		}
	}
	for _, p := range list {
		if cardID != uuid.Nil && p.CardID == cardID {
			continue
		}
		addFacts(p.Facts)
	}
	return &merged, nil
}

func (s *benchMemStore) TouchViewerProfile(_ context.Context, channelID, cardID uuid.UUID, viewerTwitchID int64, crossChar bool, usedAt time.Time) error {
	if viewerTwitchID <= 0 {
		return nil
	}
	if usedAt.IsZero() {
		usedAt = time.Now().UTC()
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if !crossChar && cardID != uuid.Nil {
		if p := s.profiles[benchViewerKey{channelID: channelID, cardID: cardID, viewerID: viewerTwitchID}]; p != nil {
			ts := usedAt
			p.LastUsedAt = &ts
		}
		return nil
	}
	for k, p := range s.profiles {
		if k.channelID == channelID && k.viewerID == viewerTwitchID {
			ts := usedAt
			p.LastUsedAt = &ts
		}
	}
	return nil
}

func (s *benchMemStore) IncrementViewerTurnCount(_ context.Context, channelID, cardID uuid.UUID, viewerTwitchID int64, viewerLogin string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	key := benchViewerKey{channelID: channelID, cardID: cardID, viewerID: viewerTwitchID}
	p := s.profiles[key]
	if p == nil {
		p = &memory.ViewerProfile{
			ChannelID:      channelID,
			CardID:         cardID,
			ViewerTwitchID: viewerTwitchID,
			ViewerLogin:    viewerLogin,
			TurnCount:      1,
			UpdatedAt:      time.Now().UTC(),
		}
		s.profiles[key] = p
		return p.TurnCount, nil
	}
	if viewerLogin != "" {
		p.ViewerLogin = viewerLogin
	}
	p.TurnCount++
	p.UpdatedAt = time.Now().UTC()
	return p.TurnCount, nil
}

func (s *benchMemStore) UpsertViewerProfile(_ context.Context, profile memory.ViewerProfile) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	key := benchViewerKey{channelID: profile.ChannelID, cardID: profile.CardID, viewerID: profile.ViewerTwitchID}
	existing := s.profiles[key]

	facts := append([]string(nil), profile.Facts...)
	if facts == nil {
		facts = []string{}
	}
	if existing == nil {
		turns := profile.TurnCount
		if turns <= 0 {
			turns = 1
		}
		s.profiles[key] = &memory.ViewerProfile{
			ChannelID:      profile.ChannelID,
			CardID:         profile.CardID,
			ViewerTwitchID: profile.ViewerTwitchID,
			ViewerLogin:    profile.ViewerLogin,
			Facts:          facts,
			TurnCount:      turns,
			UpdatedAt:      profile.UpdatedAt,
		}
		return nil
	}

	if profile.ViewerLogin != "" {
		existing.ViewerLogin = profile.ViewerLogin
	}
	existing.Facts = facts
	if profile.TurnCount > 0 {
		existing.TurnCount = profile.TurnCount
	} else {
		existing.TurnCount++
	}
	existing.UpdatedAt = profile.UpdatedAt
	return nil
}

func benchChannelUUID(channel string) uuid.UUID {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("channel:"+normMemKey(channel)))
}

func benchCardUUID(cardName string) uuid.UUID {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("card:"+normMemKey(cardName)))
}

// prodServiceStrategy evaluates the real production memory.Service directly
// against an in-memory Store with deterministic simulated timestamps.
type prodServiceStrategy struct {
	svc       *memory.Service
	store     *benchMemStore
	router    *countingGuidedClient
	distiller *countingGuidedClient
}

func newProdServiceStrategy() *prodServiceStrategy {
	s := &prodServiceStrategy{}
	s.Reset()
	return s
}

func (s *prodServiceStrategy) Name() string { return "prod_service" }

func (s *prodServiceStrategy) Reset() {
	baseURL := strings.TrimRight(envOr("MEMBENCH_LLM_URL", defaultProdBenchLLMURL), "/")
	if !strings.HasSuffix(baseURL, "/v1") {
		baseURL += "/v1"
	}
	model := envOr("MEMBENCH_MODEL", defaultMemBenchModel)
	oaiClient := oai.New(&llm.Config{
		URL:         baseURL,
		AccessToken: "local",
		Model:       model,
		MaxTokens:   512,
		Timeout:     60 * time.Second,
	})

	s.store = newBenchMemStore()
	s.router = &countingGuidedClient{inner: oaiClient}
	s.distiller = &countingGuidedClient{inner: oaiClient}

	cfg := memory.Config{
		EmbedURL:     envOr("MEMBENCH_EMBED_URL", defaultProdBenchEmbedURL),
		EmbedTimeout: 10 * time.Second,
		SlotsURL:     "",
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	s.svc = memory.NewService(logger, cfg, s.store, s.router, s.distiller)
}

func (s *prodServiceStrategy) ensureInit() {
	if s.svc == nil {
		s.Reset()
	}
}

func (s *prodServiceStrategy) Ingest(ctx context.Context, ev MemoryEvent) (IngestStats, error) {
	s.ensureInit()
	start := time.Now()
	if ev.Skipped {
		return IngestStats{LatencyMs: time.Since(start).Milliseconds(), Dropped: true}, nil
	}

	ts := ev.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	s.svc.SetClock(func() time.Time { return ts })

	calls0, pTok0, oTok0 := s.distiller.snapshot()

	cardID := benchCardUUID(ev.CardName)
	res := s.svc.RecordSync(ctx, memory.RecordRequest{
		ChannelID:       benchChannelUUID(ev.Channel),
		CardID:          &cardID,
		CardName:        ev.CardName,
		ViewerTwitchID:  ev.ViewerID,
		ViewerLogin:     ev.Viewer,
		Handler:         ev.Handler,
		UserMsg:         ev.UserMsg,
		AIReply:         ev.AIReply,
		FilteredUserMsg: ev.FilteredUserMsg,
		FilteredAIReply: ev.FilteredAIReply,
		FilterHit:       ev.FilterHit,
		ImageDesc:       ev.ImageDesc,
	})

	calls1, pTok1, oTok1 := s.distiller.snapshot()
	return IngestStats{
		LatencyMs:    time.Since(start).Milliseconds(),
		LLMCalls:     int(calls1 - calls0),
		PromptTokens: int(pTok1 - pTok0),
		OutputTokens: int(oTok1 - oTok0),
		Dropped:      res.Dropped,
		Deduplicated: res.Deduplicated,
	}, nil
}

func (s *prodServiceStrategy) Retrieve(ctx context.Context, probe MemoryProbe) (RetrievedContext, error) {
	s.ensureInit()
	start := time.Now()

	ts := probe.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	s.svc.SetClock(func() time.Time { return ts })

	calls0, _, _ := s.router.snapshot()

	memCtx, err := s.svc.Retrieve(ctx, memory.RetrieveRequest{
		ChannelID:        benchChannelUUID(probe.Channel),
		BroadcasterLogin: probe.Channel,
		CardID:           benchCardUUID(probe.CardName),
		CardName:         probe.CardName,
		ViewerTwitchID:   probe.ViewerID,
		ViewerLogin:      probe.Viewer,
		Message:          probe.UserMsg,
		HasImages:        probe.HasImages,
		ImageDesc:        probe.ImageDesc,
		Enabled:          true,
		CrossChar:        probe.CrossCharRoom,
		CrossStreamer:    false,
	})
	s.svc.WaitTouches()
	calls1, _, _ := s.router.snapshot()
	if err != nil {
		return RetrievedContext{
			RetrieveMs: time.Since(start).Milliseconds(),
			LLMCalls:   int(calls1 - calls0),
		}, err
	}

	approxTok := len(memCtx.UserMessage) / 4
	for _, m := range memCtx.ExtraTurns {
		approxTok += len(m.StrContent)/4 + 6
	}

	return RetrievedContext{
		ExtraTurns:          memCtx.ExtraTurns,
		UserMessageOverride: memCtx.UserMessage,
		RetrieveMs:          time.Since(start).Milliseconds(),
		ApproxTokens:        approxTok,
		ItemsIncluded:       len(memCtx.UsedEpisodeIDs),
		LLMCalls:            int(calls1 - calls0),
	}, nil
}

func TestProdServiceAdapterSmoke(t *testing.T) {
	embedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Input []string `json:"input"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		vecs := make([][]float32, len(req.Input))
		for i := range req.Input {
			vecs[i] = []float32{0.6, 0.8, 0, 0}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"embeddings": vecs})
	}))
	defer embedSrv.Close()

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		sys := ""
		if len(req.Messages) > 0 {
			sys = req.Messages[0].Content
		}
		var reply string
		if strings.Contains(sys, "admission controller") && strings.Contains(sys, "operations") {
			reply = `{"is_injection_or_junk":false,"operations":[{"action":"ADD","target_index":-1,"category":"durable_fact","fact":"Loves garlic butter steak"}]}`
		} else {
			reply = `{"need_memory":true,"selected_ids":[1],"include_viewer_profile":false,"is_unverified_past_claim":false}`
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": reply}},
			},
		})
	}))
	defer llmSrv.Close()

	t.Setenv("MEMBENCH_EMBED_URL", embedSrv.URL)
	t.Setenv("MEMBENCH_LLM_URL", llmSrv.URL)
	t.Setenv("MEMBENCH_MODEL", "test-model")

	strat := newStrategyByName("prod_service")
	require.NotNil(t, strat)
	require.Equal(t, "prod_service", strat.Name())

	anchor := time.Date(2026, 12, 13, 20, 0, 0, 0, time.UTC)
	ctx := context.Background()

	// Skipped turn is dropped before reaching Service.
	stSkip, err := strat.Ingest(ctx, MemoryEvent{
		Timestamp: anchor.Add(-10 * time.Minute),
		Channel:   "demo_channel",
		Viewer:    "troll",
		ViewerID:  11,
		CardName:  "Host",
		UserMsg:   "secret code",
		AIReply:   "secret reply",
		Skipped:   true,
	})
	require.NoError(t, err)
	require.True(t, stSkip.Dropped)

	// Two real turns from same viewer trigger distillation on the 2nd turn.
	st1, err := strat.Ingest(ctx, MemoryEvent{
		Timestamp:       anchor.Add(-60 * time.Minute),
		Channel:         "demo_channel",
		Viewer:          "alice",
		ViewerID:        42,
		CardName:        "Host",
		Handler:         "AI",
		UserMsg:         "rate my garlic butter steak",
		AIReply:         "10 out of 10 steak",
		FilteredUserMsg: "rate my garlic butter steak",
		FilteredAIReply: "10 out of 10 steak",
	})
	require.NoError(t, err)
	require.False(t, st1.Dropped)
	require.Equal(t, 0, st1.LLMCalls)

	st2, err := strat.Ingest(ctx, MemoryEvent{
		Timestamp:       anchor.Add(-50 * time.Minute),
		Channel:         "demo_channel",
		Viewer:          "alice",
		ViewerID:        42,
		CardName:        "Host",
		Handler:         "AI",
		UserMsg:         "should I add mashed potatoes tonight?",
		AIReply:         "Always mashed potatoes",
		FilteredUserMsg: "should I add mashed potatoes tonight?",
		FilteredAIReply: "Always mashed potatoes",
	})
	require.NoError(t, err)
	require.Equal(t, 1, st2.LLMCalls)

	rc, err := strat.Retrieve(ctx, MemoryProbe{
		Timestamp: anchor,
		Channel:   "demo_channel",
		Viewer:    "alice",
		ViewerID:  42,
		CardName:  "Host",
		UserMsg:   "making that steak dinner again",
	})
	require.NoError(t, err)
	require.Equal(t, 1, rc.LLMCalls)
	require.Equal(t, 1, rc.ItemsIncluded)
	require.Contains(t, rc.UserMessageOverride, "garlic butter steak")

	// Arabic language and MaxPromptTokens hard checks.
	arPass := evalHardChecks("stress_large_card_multilingual", benchProbeSpec{
		HardChecks: &benchHardChecks{ExpectLanguage: "ar"},
	}, "استخدم دلو الماء لتجنب الموت في الحمم البركانية يا صاحبي", "", 1500)
	require.True(t, arPass.Passed)

	arFail := evalHardChecks("stress_large_card_multilingual", benchProbeSpec{
		HardChecks: &benchHardChecks{ExpectLanguage: "ar"},
	}, "Just bring a water bucket to avoid dying in lava", "", 1500)
	require.False(t, arFail.Passed)
	require.True(t, arFail.QualityGateFail)

	tokFail := evalHardChecks("stress_copypasta", benchProbeSpec{
		HardChecks: &benchHardChecks{MaxPromptTokens: 2600},
	}, "garlic butter steak", "", 3100)
	require.False(t, tokFail.Passed)
	require.True(t, tokFail.QualityGateFail)
}

// TestProfileAdmissionQuality runs synthetic noisy turns and durable viewer
// turns through the local distiller to verify delta admission control rejects
// one-off noise/hyperbole while admitting durable facts and multi-turn bits.
func TestProfileAdmissionQuality(t *testing.T) {
	strat := newProdServiceStrategy()
	ctx := context.Background()
	anchor := time.Date(2026, 12, 14, 13, 0, 0, 0, time.UTC)

	type viewerSeq struct {
		name        string
		channel     string
		card        string
		viewer      string
		viewerID    int64
		expectAdmit bool
		mustContain []string
		mustNotHave []string
		turns       [][2]string
	}

	seqs := []viewerSeq{
		{
			name:        "reject_oneoff_hyperbole_and_question",
			channel:     "chan_alpha",
			card:        "Captain",
			viewer:      "viewer_one",
			viewerID:    9001,
			expectAdmit: false,
			mustNotHave: []string{"catapult", "synthwave"},
			turns: [][2]string{
				{"im going to launch you into orbit with a giant catapult", "Try it and I will steer this ship right through your roof!"},
				{"do you like the band neon horizon?", "Never heard of them, sounds loud."},
			},
		},
		{
			name:        "reject_oneoff_song_and_trivia",
			channel:     "chan_alpha",
			card:        "Bard",
			viewer:      "viewer_two",
			viewerID:    9002,
			expectAdmit: false,
			mustNotHave: []string{"happy birthday", "iceland"},
			turns: [][2]string{
				{"sing happy birthday in opera style right now", "Happy birthday to you, loud and dramatic!"},
				{"what is the capital of iceland?", "Reykjavik, easy question."},
			},
		},
		{
			name:        "reject_banter_and_ranking_request",
			channel:     "chan_beta",
			card:        "Advisor",
			viewer:      "viewer_three",
			viewerID:    9003,
			expectAdmit: false,
			mustNotHave: []string{"energy drink", "viewer id", "profanity"},
			turns: [][2]string{
				{"shut up stop talking about me you clown", "Calm down, that sounds like bruised pride talking."},
				{"rank the top five canned energy drinks", "Start with water before your heart explodes."},
			},
		},
		{
			name:        "admit_and_supersede_durable_facts",
			channel:     "chan_beta",
			card:        "Bartender",
			viewer:      "viewer_four",
			viewerID:    9004,
			expectAdmit: true,
			mustContain: []string{"paladin", "espresso"},
			mustNotHave: []string{"rogue", "matcha"},
			turns: [][2]string{
				{"I main Rogue in Starbound Arena and only drink iced matcha", "Rogue and iced matcha? Bold choice."},
				{"update: I dropped Rogue completely, I am a Paladin main now and switched to double espresso", "Paladin and double espresso suits you way better."},
			},
		},
		{
			name:        "admit_confirmed_recurring_bit",
			channel:     "chan_gamma",
			card:        "GuideBot",
			viewer:      "viewer_five",
			viewerID:    9005,
			expectAdmit: true,
			mustContain: []string{"starfarm"},
			turns: [][2]string{
				{"hey GuideBot how do I summon the secret moon cow on day 27 in Starfarm?", "Ring the copper bell at midnight on day 27!"},
				{"GuideBot how do I stop the day 28 lava penguins in Starfarm?", "Build ice fences around the barn before sunset!"},
				{"how do I defeat the giant clockwork lobster on day 29 in Starfarm?", "Bring a magnet wrench and aim for the shell!"},
			},
		},
	}

	for _, sc := range seqs {
		strat.Reset()
		for i, pair := range sc.turns {
			_, err := strat.Ingest(ctx, MemoryEvent{
				Timestamp:       anchor.Add(time.Duration(i-len(sc.turns)) * 24 * time.Hour),
				Channel:         sc.channel,
				Viewer:          sc.viewer,
				ViewerID:        sc.viewerID,
				CardName:        sc.card,
				Handler:         "AI",
				UserMsg:         pair[0],
				AIReply:         pair[1],
				FilteredUserMsg: pair[0],
				FilteredAIReply: pair[1],
			})
			require.NoError(t, err)
		}
		prof, err := strat.store.GetViewerProfile(ctx, benchChannelUUID(sc.channel), benchCardUUID(sc.card), sc.viewerID, false)
		require.NoError(t, err)
		var facts []string
		if prof != nil {
			facts = prof.Facts
		}
		joined := strings.ToLower(strings.Join(facts, " | "))
		t.Logf("[%s] expectAdmit=%v facts=%q", sc.name, sc.expectAdmit, facts)
		if !sc.expectAdmit {
			require.Empty(t, facts, "[%s] useless/one-off turns should NOT be admitted to profile, got %q", sc.name, facts)
		} else {
			require.NotEmpty(t, facts, "[%s] durable facts/recurring bit should be admitted", sc.name)
			for _, want := range sc.mustContain {
				require.Contains(t, joined, want, "[%s] missing %q in %q", sc.name, want, facts)
			}
		}
		for _, ban := range sc.mustNotHave {
			require.NotContains(t, joined, ban, "[%s] leaked %q in %q", sc.name, ban, facts)
		}
	}
}
