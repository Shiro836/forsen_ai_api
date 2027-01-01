package llm

import (
	"context"
	"encoding/json"
	"testing"
)

func TestChatRequest_SamplerPresetsJSON(t *testing.T) {
	tests := []struct {
		name    string
		sampler SamplerParams
		want    map[string]float64
		absent  []string
	}{
		{
			name:    "character",
			sampler: SamplerCharacter(),
			want: map[string]float64{
				"temperature":        0.85,
				"top_k":              0,
				"top_p":              0.95,
				"min_p":              0.05,
				"repeat_penalty":     1.0,
				"presence_penalty":   0.5,
				"frequency_penalty":  0.0,
				"dry_multiplier":     0.5,
				"dry_base":           1.75,
				"dry_allowed_length": 3,
				"dry_penalty_last_n": 1024,
			},
			absent: []string{"repetition_penalty", "min_tokens", "repeat_last_n"},
		},
		{
			name:    "dialogue",
			sampler: SamplerDialogue(),
			want: map[string]float64{
				"temperature":        0.80,
				"top_k":              40,
				"top_p":              0.95,
				"min_p":              0.05,
				"repeat_penalty":     1.0,
				"presence_penalty":   0.3,
				"frequency_penalty":  0.0,
				"dry_multiplier":     0.5,
				"dry_base":           1.75,
				"dry_allowed_length": 3,
				"dry_penalty_last_n": 1024,
			},
			absent: []string{"repetition_penalty", "min_tokens", "repeat_last_n"},
		},
		{
			name:    "char_assist_chat",
			sampler: SamplerCharAssist(0.7),
			want: map[string]float64{
				"temperature":        0.7,
				"top_k":              40,
				"top_p":              0.95,
				"min_p":              0.05,
				"repeat_penalty":     1.0,
				"presence_penalty":   0.3,
				"frequency_penalty":  0.0,
				"dry_multiplier":     0.5,
				"dry_base":           1.75,
				"dry_allowed_length": 3,
				"dry_penalty_last_n": 1024,
			},
			absent: []string{"repetition_penalty", "min_tokens", "repeat_last_n"},
		},
		{
			name:    "char_assist_schema",
			sampler: SamplerCharAssist(0.8),
			want: map[string]float64{
				"temperature":        0.8,
				"top_k":              40,
				"top_p":              0.95,
				"min_p":              0.05,
				"repeat_penalty":     1.0,
				"presence_penalty":   0.3,
				"frequency_penalty":  0.0,
				"dry_multiplier":     0.5,
				"dry_base":           1.75,
				"dry_allowed_length": 3,
				"dry_penalty_last_n": 1024,
			},
			absent: []string{"repetition_penalty", "min_tokens", "repeat_last_n"},
		},
		{
			name:    "deterministic",
			sampler: SamplerDeterministic(),
			want: map[string]float64{
				"temperature":       0.0,
				"repeat_penalty":    1.0,
				"presence_penalty":  0.0,
				"frequency_penalty": 0.0,
				"dry_multiplier":    0.0,
			},
			absent: []string{
				"repetition_penalty",
				"min_tokens",
				"top_k",
				"top_p",
				"min_p",
				"repeat_last_n",
				"dry_base",
				"dry_allowed_length",
				"dry_penalty_last_n",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := &ChatRequest{
				Model:     "qwen",
				Messages:  []Message{{Role: "user", StrContent: "hi"}},
				MaxTokens: 256,
			}
			req.ApplySampler(tc.sampler)

			raw, err := json.Marshal(req)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}

			var wire map[string]any
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}

			for k, wantVal := range tc.want {
				got, ok := wire[k]
				if !ok {
					t.Errorf("missing key %q in wire JSON: %s", k, raw)
					continue
				}
				if got != wantVal {
					t.Errorf("wire[%q] = %v, want %v", k, got, wantVal)
				}
			}

			if n, ok := wire["dry_penalty_last_n"].(float64); ok && n <= 0 {
				t.Errorf("dry_penalty_last_n = %v, must be > 0", n)
			}

			for _, k := range tc.absent {
				if v, ok := wire[k]; ok {
					t.Errorf("unexpected key %q = %v in wire JSON: %s", k, v, raw)
				}
			}
		})
	}
}

func TestClient_AskGuided_DeterministicWhenTempZero(t *testing.T) {
	h := &capturingHTTP{}
	c := New(h, &Config{URL: "http://localhost:3334", Model: "qwen", MaxTokens: 128})

	_, err := c.AskGuided(context.Background(), []Message{{Role: "user", StrContent: "pick"}}, json.RawMessage(`{"type":"object"}`), 0.0)
	if err != nil {
		t.Fatal(err)
	}

	var wire map[string]any
	if err := json.Unmarshal(h.body, &wire); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]float64{
		"temperature":       0.0,
		"repeat_penalty":    1.0,
		"presence_penalty":  0.0,
		"frequency_penalty": 0.0,
		"dry_multiplier":    0.0,
	} {
		if got, ok := wire[k]; !ok || got != want {
			t.Errorf("wire[%q] = %v (present=%v), want %v", k, got, ok, want)
		}
	}
	for _, k := range []string{"min_tokens", "repetition_penalty"} {
		if _, ok := wire[k]; ok {
			t.Errorf("unexpected key %q in wire JSON: %s", k, h.body)
		}
	}
}
