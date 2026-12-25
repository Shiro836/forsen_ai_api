package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"app/db"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestApplyFiltersFormSettings(t *testing.T) {
	s := &db.UserSettings{}
	assert.True(t, s.MemoryEnabled())

	err := applyFiltersForm(s, url.Values{
		"enable_memory":              {"on"},
		"cross_char_memory":          {"on"},
		"cross_streamer_memory":      {"on"},
		"enable_regex_filter":        {"on"},
		"enable_llm_filter":          {"on"},
		"enable_audio_normalization": {"on"},
	})
	require.NoError(t, err)
	assert.False(t, s.DisableMemory)
	assert.True(t, s.MemoryEnabled())
	assert.True(t, s.CrossCharMemory)
	assert.True(t, s.CrossStreamerMemory)
	assert.False(t, s.DisableRegexFilter)
	assert.False(t, s.DisableLLMFilter)
	assert.False(t, s.DisableAudioNormalization)

	err = applyFiltersForm(s, url.Values{})
	require.NoError(t, err)
	assert.True(t, s.DisableMemory)
	assert.False(t, s.MemoryEnabled())
	assert.False(t, s.CrossCharMemory)
	assert.False(t, s.CrossStreamerMemory)
	assert.True(t, s.DisableRegexFilter)
	assert.True(t, s.DisableLLMFilter)
	assert.True(t, s.DisableAudioNormalization)
}

func TestFiltersTemplateRenders(t *testing.T) {
	out := string(getHtml("filters.html", &filters{
		EnableRegexFilter:        true,
		EnableLLMFilter:          false,
		EnableAudioNormalization: true,
		EnableMemory:             true,
		CrossCharMemory:          true,
		CrossStreamerMemory:      false,
		TokenBox:                 apiTokenBox{Token: "tok_123"},
		ControlMods: controlModsPanel{
			Mods: []db.Relation{{TwitchLogin1: "pajlada", TwitchUserID1: 42}},
		},
	}))
	assert.NotContains(t, out, "{{")
	assert.NotContains(t, out, "template:")
	assert.Contains(t, out, `name="enable_regex_filter" class="settings-filter-master peer sr-only" checked`)
	assert.Contains(t, out, `name="enable_llm_filter" class="settings-filter-master peer sr-only">`)
	assert.Contains(t, out, `name="enable_audio_normalization" class="peer sr-only" checked`)
	assert.Contains(t, out, `name="enable_memory" class="settings-memory-master peer sr-only" checked`)
	assert.Contains(t, out, `name="cross_char_memory" class="peer sr-only" checked`)
	assert.Contains(t, out, `name="cross_streamer_memory" class="peer sr-only">`)
	assert.Contains(t, out, "AI memory")
	assert.Contains(t, out, "Cross-character memory")
	assert.Contains(t, out, "Cross-streamer memory")
	assert.Contains(t, out, "for OBS skip hotkey")
	assert.Contains(t, out, "pajlada")
	assert.Contains(t, out, `"twitch_user_id": "42"`)
}

func TestControlPanelTemplateHasMemoryTab(t *testing.T) {
	out := string(getHtml("control_panel.html", &controlPanel{
		User: &controlPanelUser{TwitchLogin: "forsen", TwitchUserID: 42},
	}))
	assert.NotContains(t, out, "{{")
	assert.NotContains(t, out, "template:")
	assert.Contains(t, out, `data-tab="memory"`)
	assert.Contains(t, out, `hx-get="/control/42/memory"`)
	assert.Contains(t, out, `hx-target="#panel_memory"`)
	assert.Contains(t, out, `id="panel_memory"`)
	assert.Contains(t, out, `memory-refresh`)
}

func TestMemoryPanelSafeDisplayAndRendering(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	ep1ID := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	ep2ID := uuid.MustParse("22222222-2222-2222-2222-222222222222")

	card1ID := uuid.MustParse("33333333-3333-3333-3333-333333333333")
	data := buildMemoryPanelData(
		77,
		"forsen",
		[]db.MemoryViewerProfile{
			{
				CardID:         card1ID,
				CardName:       "Forsen",
				ViewerTwitchID: 9001,
				ViewerLogin:    "regular_baj",
				TurnCount:      1,
				Facts:          []string{"plays Dota", "likes <cats>"},
				UpdatedAt:      now.Add(-5 * time.Minute),
			},
		},
		[]db.MemoryEpisode{
			{
				ID:              ep1ID,
				CardName:        "Forsen",
				ViewerLogin:     "regular_baj",
				Handler:         "universal_ai",
				UserMsg:         "raw bad slur prompt",
				AIReply:         "raw bad slur reply",
				FilteredUserMsg: "clean prompt",
				FilteredAIReply: "clean reply",
				FilterHit:       true,
				CreatedAt:       now.Add(-2 * time.Minute),
			},
			{
				ID:          ep2ID,
				CardName:    "Gura",
				ViewerLogin: "chatter",
				Handler:     "ai",
				UserMsg:     "hello <world>",
				AIReply:     "hi there",
				CreatedAt:   now.Add(-30 * time.Second),
			},
		},
		now,
	)

	out := string(getHtml("memory_panel.html", data))
	assert.NotContains(t, out, "{{")
	assert.NotContains(t, out, "template:")

	// Safe filtered text must replace raw unfiltered text when present.
	assert.Contains(t, out, "clean prompt")
	assert.Contains(t, out, "clean reply")
	assert.NotContains(t, out, "raw bad slur prompt")
	assert.NotContains(t, out, "raw bad slur reply")

	// Unfiltered fallback is HTML-escaped.
	assert.Contains(t, out, "hello &lt;world&gt;")
	assert.Contains(t, out, "likes &lt;cats&gt;")

	// Controls, badges, and HTMX delete/clear attributes.
	for _, want := range []string{
		`hx-get="/control/77/memory"`,
		`memory-refresh from:body`,
		`hx-post="/control/77/memory/clear"`,
		`hx-confirm="Clear all saved AI memories and viewer profiles for this channel?"`,
		`hx-delete="/control/77/memory/viewers/9001?card_id=` + card1ID.String() + `"`,
		`hx-delete="/control/77/memory/episodes/` + ep1ID.String() + `"`,
		`hx-target="closest .memory-row"`,
		`hx-swap="outerHTML"`,
		`1 turn`,
		`Universal AI`,
		`>filtered<`,
	} {
		assert.True(t, strings.Contains(out, want), "missing %q in:\n%s", want, out)
	}

	empty := string(getHtml("memory_panel.html", buildMemoryPanelData(77, "", nil, nil, now)))
	assert.Contains(t, empty, "No viewer profiles yet.")
	assert.Contains(t, empty, "No memories saved yet.")

	noMatch := string(getHtml("memory_panel.html", buildMemoryPanelData(77, "nope", nil, nil, now)))
	assert.Contains(t, noMatch, `No viewer profiles match "nope".`)
	assert.Contains(t, noMatch, `No memories match "nope".`)

	errOut := string(getHtml("memory_panel.html", &memoryPanelData{TwitchUserID: 77, Error: "memory unavailable"}))
	assert.Contains(t, errOut, "failed to load: memory unavailable")
}

func TestMemoryEndpointsRequireAuth(t *testing.T) {
	api := &API{}
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		method  string
		path    string
	}{
		{"panel", api.memoryPanel, http.MethodGet, "/control/42/memory"},
		{"delete episode", api.deleteMemoryEpisode, http.MethodDelete, "/control/42/memory/episodes/11111111-1111-1111-1111-111111111111"},
		{"delete viewer", api.deleteMemoryViewer, http.MethodDelete, "/control/42/memory/viewers/9001"},
		{"clear", api.clearChannelMemory, http.MethodPost, "/control/42/memory/clear"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			rec := httptest.NewRecorder()
			tc.handler(rec, req)
			assert.Equal(t, http.StatusUnauthorized, rec.Code)
		})
	}
}
