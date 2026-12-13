package processor

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"app/db"
	"app/internal/app/conns"
	"app/pkg/agentic"
	"app/pkg/llm"
	"app/pkg/memory"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeAgenticStore struct {
	chars []db.CharacterBasicInfo
	cards map[uuid.UUID]*db.Card
}

func (f *fakeAgenticStore) GetAvailableCharactersBasicInfo(_ context.Context, _ uuid.UUID) ([]db.CharacterBasicInfo, error) {
	return f.chars, nil
}

func (f *fakeAgenticStore) GetCharCardByID(_ context.Context, _ uuid.UUID, cardID uuid.UUID) (*db.Card, error) {
	return f.cards[cardID], nil
}

func (f *fakeAgenticStore) UpdateMessageData(_ context.Context, _ uuid.UUID, _ *db.MessageData) error {
	return nil
}

type fakeGuided struct {
	mu          sync.Mutex
	detectReply string
	planReply   string
	planCalls   int
	detectCalls int
}

func (f *fakeGuided) AskGuided(_ context.Context, _ []llm.Message, schema json.RawMessage, _ float64) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var s map[string]any
	_ = json.Unmarshal(schema, &s)
	props, _ := s["properties"].(map[string]any)
	switch {
	case props["characters"] != nil:
		f.detectCalls++
		return f.detectReply, nil
	default:
		f.planCalls++
		return f.planReply, nil
	}
}

type fakeDialogueLLM struct {
	mu      sync.Mutex
	calls   int32
	onCall  func(callNum int32, card *db.Card, in llm.DialogueInput)
	replies map[string]string
}

func (f *fakeDialogueLLM) CharacterReply(_ context.Context, card *db.Card, _, _ string, _ []llm.Attachment) (string, error) {
	return f.DialogueScene(context.Background(), card, llm.DialogueInput{})
}

func (f *fakeDialogueLLM) DialogueScene(_ context.Context, card *db.Card, in llm.DialogueInput) (string, error) {
	n := atomic.AddInt32(&f.calls, 1)
	if f.onCall != nil {
		f.onCall(n, card, in)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if r, ok := f.replies[card.Name]; ok {
		return r, nil
	}
	return "line from " + strings.TrimSpace(card.Name), nil
}

func TestCleanDialogueResponse(t *testing.T) {
	assert.Equal(t, "hello there", cleanDialogueResponse("Forsen", `Forsen: "hello there"`))
	assert.Equal(t, "hello there", cleanDialogueResponse("Snake ", `"Snake : hello there"`))
	assert.Equal(t, "hello there", cleanDialogueResponse("Emiru", `“hello there”`))
	assert.Equal(t, `he said "hi" and "bye"`, cleanDialogueResponse("Forsen", `he said "hi" and "bye"`))
}

func TestAgenticHandler_NormalFlowClearsOverlayAndTrimsNames(t *testing.T) {
	engine := &fakeStreamEngine{chunks: streamChunks(1, 60*time.Millisecond)}
	svc := newGateTestService(t, engine)

	idA, idB := uuid.New(), uuid.New()
	store := &fakeAgenticStore{
		chars: []db.CharacterBasicInfo{
			{ID: idA, Name: "Snake "}, // trailing space in DB
			{ID: idB, Name: "Forsen"},
		},
		cards: map[uuid.UUID]*db.Card{
			idA: {ID: idA, Name: "Snake ", Data: &db.CardData{Name: "Snake "}},
			idB: {ID: idB, Name: "Forsen", Data: &db.CardData{Name: "Forsen"}},
		},
	}
	guided := &fakeGuided{
		detectReply: `{"characters":["Snake ","Forsen"],"random_count":0}`,
		planReply:   `{"beats":[{"speaker":"Snake","goal":"open"},{"speaker":"Forsen","goal":"reply"}]}`,
	}
	dlg := &fakeDialogueLLM{}
	h := NewAgenticHandler(slog.New(slog.NewTextHandler(io.Discard, nil)), store, agentic.NewDetector(guided), agentic.NewPlanner(guided), dlg, svc)

	var mu sync.Mutex
	var events []*conns.DataEvent
	ew := func(ev *conns.DataEvent) bool {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
		return true
	}

	err := h.Handle(context.Background(), InteractionInput{
		Requester:          "viewer",
		Broadcaster:        &db.User{ID: uuid.New(), TwitchLogin: "streamer"},
		Message:            "snake and forsen talk",
		UserSettings:       &db.UserSettings{DisableLLMFilter: true, DisableRegexFilter: true},
		MsgID:              uuid.New().String(),
		State:              NewProcessorState(),
		AudioWriter:        func([]byte) bool { return true },
		SkipLLMFilterFully: true,
	}, ew)
	require.NoError(t, err)

	mu.Lock()
	defer mu.Unlock()
	require.GreaterOrEqual(t, len(events), 4)
	// Final two events must clear caption and portrait on OBS.
	last := events[len(events)-1]
	prev := events[len(events)-2]
	assert.Equal(t, conns.EventTypeClean, prev.EventType)
	assert.Equal(t, conns.EventTypeImage, last.EventType)
	assert.Equal(t, " ", string(last.EventData))
}

func TestAgenticHandler_SkipDoesNotFlashQueuedPortraitOrGenerateTurn2(t *testing.T) {
	// Turn 0 lasts 600ms so we can skip mid-playback while Turn 1 is gated.
	engine := &fakeStreamEngine{chunks: streamChunks(1, 600*time.Millisecond)}
	svc := newGateTestService(t, engine)

	idA, idB := uuid.New(), uuid.New()
	store := &fakeAgenticStore{
		chars: []db.CharacterBasicInfo{
			{ID: idA, Name: "Alice"},
			{ID: idB, Name: "Bob"},
		},
		cards: map[uuid.UUID]*db.Card{
			idA: {ID: idA, Name: "Alice", Data: &db.CardData{Name: "Alice"}},
			idB: {ID: idB, Name: "Bob", Data: &db.CardData{Name: "Bob"}},
		},
	}
	guided := &fakeGuided{
		detectReply: `{"characters":["Alice","Bob"],"random_count":0}`,
		planReply:   `{"beats":[{"speaker":"Alice","goal":"open"},{"speaker":"Bob","goal":"reply"},{"speaker":"Alice","goal":"turn2"}]}`,
	}

	state := NewProcessorState()
	msgID := uuid.New()

	dlg := &fakeDialogueLLM{
		onCall: func(callNum int32, _ *db.Card, _ llm.DialogueInput) {
			if callNum == 2 {
				// Skip while Turn 0 is playing and Turn 1 is being prepared/gated.
				go func() {
					time.Sleep(80 * time.Millisecond)
					state.AddSkipped(msgID)
				}()
			}
		},
	}

	h := NewAgenticHandler(slog.New(slog.NewTextHandler(io.Discard, nil)), store, agentic.NewDetector(guided), agentic.NewPlanner(guided), dlg, svc)

	var mu sync.Mutex
	var imageEvents []string
	ew := func(ev *conns.DataEvent) bool {
		if ev.EventType == conns.EventTypeImage {
			mu.Lock()
			imageEvents = append(imageEvents, string(ev.EventData))
			mu.Unlock()
		}
		return true
	}

	err := h.Handle(context.Background(), InteractionInput{
		Requester:          "viewer",
		Broadcaster:        &db.User{ID: uuid.New(), TwitchLogin: "streamer"},
		Message:            "alice and bob talk",
		UserSettings:       &db.UserSettings{DisableLLMFilter: true, DisableRegexFilter: true},
		MsgID:              msgID.String(),
		State:              state,
		AudioWriter:        func([]byte) bool { return true },
		SkipLLMFilterFully: true,
	}, ew)
	require.NoError(t, err)

	// Give any stray gate goroutine a moment to settle.
	time.Sleep(50 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	// Turn 1's portrait (Bob) must never have been emitted after skip.
	for _, img := range imageEvents {
		assert.NotContains(t, img, idB.String(), "skipped Turn 1 portrait leaked onto overlay")
	}
	// Turn 2 must never have been generated (bounded 1-turn lookahead).
	assert.LessOrEqual(t, atomic.LoadInt32(&dlg.calls), int32(2))
}

func TestAgenticHandler_FallbackRandomCastOnZeroDetected(t *testing.T) {
	engine := &fakeStreamEngine{chunks: streamChunks(1, 40*time.Millisecond)}
	svc := newGateTestService(t, engine)

	idA, idB := uuid.New(), uuid.New()
	store := &fakeAgenticStore{
		chars: []db.CharacterBasicInfo{
			{ID: idA, Name: "Alice"},
			{ID: idB, Name: "Bob"},
		},
		cards: map[uuid.UUID]*db.Card{
			idA: {ID: idA, Name: "Alice", Data: &db.CardData{Name: "Alice"}},
			idB: {ID: idB, Name: "Bob", Data: &db.CardData{Name: "Bob"}},
		},
	}
	guided := &fakeGuided{
		detectReply: `{"characters":[],"random_count":0}`,
		planReply:   `{"beats":[{"speaker":"Alice","goal":"open"},{"speaker":"Bob","goal":"reply"}]}`,
	}
	dlg := &fakeDialogueLLM{}
	h := NewAgenticHandler(slog.New(slog.NewTextHandler(io.Discard, nil)), store, agentic.NewDetector(guided), agentic.NewPlanner(guided), dlg, svc)

	err := h.Handle(context.Background(), InteractionInput{
		Requester:          "viewer",
		Broadcaster:        &db.User{ID: uuid.New(), TwitchLogin: "streamer"},
		Message:            "why are mondays bad",
		UserSettings:       &db.UserSettings{DisableLLMFilter: true, DisableRegexFilter: true},
		MsgID:              uuid.New().String(),
		State:              NewProcessorState(),
		AudioWriter:        func([]byte) bool { return true },
		SkipLLMFilterFully: true,
	}, func(*conns.DataEvent) bool { return true })
	require.NoError(t, err)
	assert.Equal(t, int32(2), atomic.LoadInt32(&dlg.calls))
}

func TestAgenticHandler_RespectsMaxTurnsAndSingleCharShortCircuit(t *testing.T) {
	engine := &fakeStreamEngine{chunks: streamChunks(1, 40*time.Millisecond)}
	svc := newGateTestService(t, engine)

	idA := uuid.New()
	store := &fakeAgenticStore{
		chars: []db.CharacterBasicInfo{{ID: idA, Name: "Solo"}},
		cards: map[uuid.UUID]*db.Card{
			idA: {ID: idA, Name: "Solo", Data: &db.CardData{Name: "Solo"}},
		},
	}
	guided := &fakeGuided{
		detectReply: `{"characters":["Solo"],"random_count":0}`,
	}
	dlg := &fakeDialogueLLM{}
	h := NewAgenticHandler(slog.New(slog.NewTextHandler(io.Discard, nil)), store, agentic.NewDetector(guided), agentic.NewPlanner(guided), dlg, svc)

	err := h.Handle(context.Background(), InteractionInput{
		Requester:          "viewer",
		Broadcaster:        &db.User{ID: uuid.New(), TwitchLogin: "streamer"},
		Message:            "solo question",
		UserSettings:       &db.UserSettings{DisableLLMFilter: true, DisableRegexFilter: true},
		MsgID:              uuid.New().String(),
		State:              NewProcessorState(),
		AudioWriter:        func([]byte) bool { return true },
		SkipLLMFilterFully: true,
	}, func(*conns.DataEvent) bool { return true })
	require.NoError(t, err)
	assert.Equal(t, 0, guided.planCalls, "single-character scene must not call planner")
	assert.Equal(t, int32(1), atomic.LoadInt32(&dlg.calls))
}

type fakeMemory struct {
	mu            sync.Mutex
	retrieveCtx   memory.Context
	retrieveCalls []memory.RetrieveRequest
	recordCalls   []memory.RecordRequest
}

func (f *fakeMemory) Retrieve(_ context.Context, req memory.RetrieveRequest) (memory.Context, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.retrieveCalls = append(f.retrieveCalls, req)
	return f.retrieveCtx, nil
}

func (f *fakeMemory) EnqueueRecord(req memory.RecordRequest) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recordCalls = append(f.recordCalls, req)
}

func TestExtractDialogueMemoryBlock(t *testing.T) {
	raw := "snake and forsen talk"
	assert.Empty(t, extractDialogueMemoryBlock(memory.Context{
		UserMessage: "[Spoken TTS only — no markdown or *asterisks*.]\n[Viewer: bob]\n" + raw,
	}, raw))
	assert.Empty(t, extractDialogueMemoryBlock(memory.Context{
		UserMessage: "[Viewer: bob]\n" + raw,
	}, raw))
	assert.Equal(t, "[Relevant stream memory]\n- (5m ago, Forsen) bob: hi -> Forsen: yo", extractDialogueMemoryBlock(memory.Context{
		UserMessage: "[Relevant stream memory]\n- (5m ago, Forsen) bob: hi -> Forsen: yo\n\n[Spoken TTS only — no markdown or *asterisks*.]\n[Viewer: bob]\n" + raw,
	}, raw))
	assert.Equal(t, "[bob, 2m ago]\nhi\n-> yo", extractDialogueMemoryBlock(memory.Context{
		ExtraTurns: []llm.Message{
			{Role: "user", StrContent: "[bob, 2m ago]\nhi"},
			{Role: "assistant", StrContent: "yo"},
		},
		UserMessage: "[Spoken TTS only — no markdown or *asterisks*.]\n[Viewer: bob]\n" + raw,
	}, raw))
}

func TestAgenticHandler_MemoryRetrieveAndRecord(t *testing.T) {
	engine := &fakeStreamEngine{chunks: streamChunks(1, 40*time.Millisecond)}
	svc := newGateTestService(t, engine)

	idA, idB := uuid.New(), uuid.New()
	store := &fakeAgenticStore{
		chars: []db.CharacterBasicInfo{
			{ID: idA, Name: "Alice"},
			{ID: idB, Name: "Bob"},
		},
		cards: map[uuid.UUID]*db.Card{
			idA: {ID: idA, Name: "Alice", Data: &db.CardData{Name: "Alice"}},
			idB: {ID: idB, Name: "Bob", Data: &db.CardData{Name: "Bob"}},
		},
	}
	guided := &fakeGuided{
		detectReply: `{"characters":["Alice","Bob"],"random_count":0}`,
		planReply:   `{"beats":[{"speaker":"Alice","goal":"open"},{"speaker":"Bob","goal":"reply"}]}`,
	}

	var gotMem []*llm.MemoryContext
	dlg := &fakeDialogueLLM{
		onCall: func(_ int32, _ *db.Card, in llm.DialogueInput) {
			gotMem = append(gotMem, in.Memory)
		},
	}
	mem := &fakeMemory{
		retrieveCtx: memory.Context{
			UserMessage: "[Relevant stream memory]\n- bob likes pasta\n\n[Spoken TTS only]\n[Viewer: viewer]\nalice and bob talk",
		},
	}
	h := NewAgenticHandler(slog.New(slog.NewTextHandler(io.Discard, nil)), store, agentic.NewDetector(guided), agentic.NewPlanner(guided), dlg, svc)
	h.SetMemory(mem)

	err := h.Handle(context.Background(), InteractionInput{
		Requester:          "viewer",
		TwitchUserID:       42,
		Broadcaster:        &db.User{ID: uuid.New(), TwitchLogin: "streamer"},
		Message:            "alice and bob talk",
		UserSettings:       &db.UserSettings{DisableLLMFilter: true, DisableRegexFilter: true},
		MsgID:              uuid.New().String(),
		State:              NewProcessorState(),
		AudioWriter:        func([]byte) bool { return true },
		SkipLLMFilterFully: true,
	}, func(*conns.DataEvent) bool { return true })
	require.NoError(t, err)

	require.Len(t, mem.retrieveCalls, 1)
	assert.Equal(t, []string{"Alice", "Bob"}, mem.retrieveCalls[0].CastNames)
	require.Len(t, gotMem, 2)
	require.NotNil(t, gotMem[0])
	assert.Equal(t, "[Relevant stream memory]\n- bob likes pasta", gotMem[0].UserMessage)

	require.Len(t, mem.recordCalls, 1)
	assert.Equal(t, "Agent BAJ", mem.recordCalls[0].Handler)
	assert.Equal(t, "Alice, Bob", mem.recordCalls[0].CardName)
	assert.Contains(t, mem.recordCalls[0].AIReply, "Alice: line from Alice")
	assert.Contains(t, mem.recordCalls[0].AIReply, "Bob: line from Bob")

	// SkipMemory must bypass both retrieve and record.
	err = h.Handle(context.Background(), InteractionInput{
		Requester:          "viewer",
		TwitchUserID:       42,
		Broadcaster:        &db.User{ID: uuid.New(), TwitchLogin: "streamer"},
		Message:            "alice and bob talk",
		UserSettings:       &db.UserSettings{DisableLLMFilter: true, DisableRegexFilter: true},
		MsgID:              uuid.New().String(),
		State:              NewProcessorState(),
		AudioWriter:        func([]byte) bool { return true },
		SkipLLMFilterFully: true,
		SkipMemory:         true,
	}, func(*conns.DataEvent) bool { return true })
	require.NoError(t, err)
	assert.Len(t, mem.retrieveCalls, 1)
	assert.Len(t, mem.recordCalls, 1)
}
