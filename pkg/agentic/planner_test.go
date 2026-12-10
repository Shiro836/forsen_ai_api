package agentic

import (
	"context"
	"encoding/json"
	"testing"

	"app/db"
	"app/pkg/llm"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubGuidedClient struct {
	reply      string
	calls      int
	lastSchema map[string]any
}

func (s *stubGuidedClient) AskGuided(_ context.Context, _ []llm.Message, schema json.RawMessage, _ float64) (string, error) {
	s.calls++
	if len(schema) > 0 {
		_ = json.Unmarshal(schema, &s.lastSchema)
	}
	return s.reply, nil
}

func TestPlanScene_SanitizesDuplicatesAndCapsMaxTurns(t *testing.T) {
	stub := &stubGuidedClient{
		reply: `{"beats":[
			{"speaker":"Alice","goal":"pitch idea"},
			{"speaker":"Alice","goal":"duplicate consecutive speaker"},
			{"speaker":"Bob","goal":"counter"},
			{"speaker":"Carol","goal":"interrupt"},
			{"speaker":"Alice","goal":"extra past cap"}
		]}`,
	}
	p := NewPlanner(stub)
	cards := []*db.Card{
		{Name: "Alice", Data: &db.CardData{Name: "Alice"}},
		{Name: "Bob", Data: &db.CardData{Name: "Bob"}},
		{Name: "Carol", Data: &db.CardData{Name: "Carol"}},
	}

	beats, err := p.PlanScene(context.Background(), "scene", cards, 3)
	require.NoError(t, err)
	require.Len(t, beats, 3)
	assert.Equal(t, "Alice", beats[0].Speaker)
	assert.Equal(t, "Bob", beats[1].Speaker)
	assert.Equal(t, "Carol", beats[2].Speaker)
}

func TestPlanScene_ShortCircuitsSingleChar(t *testing.T) {
	stub := &stubGuidedClient{}
	p := NewPlanner(stub)
	beats, err := p.PlanScene(context.Background(), "scene", []*db.Card{{Name: "Solo"}}, 8)
	require.NoError(t, err)
	require.Len(t, beats, 1)
	assert.Equal(t, "Solo", beats[0].Speaker)
	assert.Equal(t, 0, stub.calls)
}

func TestDetectCharacters_RandomCountAddsDistinctChars(t *testing.T) {
	stub := &stubGuidedClient{reply: `{"characters":["Forsen"],"random_count":2}`}
	d := NewDetector(stub)
	chars := []db.CharacterBasicInfo{
		{ID: uuid.New(), Name: "Forsen"},
		{ID: uuid.New(), Name: "Doc"},
		{ID: uuid.New(), Name: "Emiru"},
		{ID: uuid.New(), Name: "Gura"},
	}

	got, err := d.DetectCharacters(context.Background(), "forsen and 2 random characters", chars)
	require.NoError(t, err)
	require.Len(t, got, 3)

	seen := map[uuid.UUID]bool{}
	hasForsen := false
	for _, c := range got {
		assert.False(t, seen[c.ID], "duplicate character picked")
		seen[c.ID] = true
		if c.Name == "Forsen" {
			hasForsen = true
		}
	}
	assert.True(t, hasForsen)
}
