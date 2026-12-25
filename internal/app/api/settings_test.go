package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"app/db"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCustomSVGIconsEmbedded(t *testing.T) {
	icons := []string{
		"/static/icons/settings-filters.svg",
		"/static/icons/settings-audio.svg",
		"/static/icons/settings-twitch.svg",
		"/static/icons/settings-memory.svg",
		"/static/icons/settings-mods.svg",
		"/static/icons/settings-token.svg",
		"/static/icons/lane-bits.svg",
		"/static/icons/lane-donation.svg",
		"/static/icons/lane-reward.svg",
		"/static/icons/lane-sub.svg",
		"/static/icons/lane-raid.svg",
		"/static/icons/lane-follow.svg",
		"/static/icons/lane-streak.svg",
		"/static/icons/lane-chat.svg",
	}

	h := staticHandler()
	for _, p := range icons {
		u := assetURL(p)
		require.Contains(t, u, "?v=", "expected content hash for %s", p)

		req := httptest.NewRequest(http.MethodGet, u, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, "asset %s", p)
		assert.Contains(t, rec.Header().Get("Content-Type"), "image/svg+xml", "asset %s", p)
		body := rec.Body.String()
		assert.Contains(t, body, "<svg", "asset %s", p)
		assert.NotContains(t, body, "<image", "asset %s must be pure vector", p)
	}
}

func TestBDLaneIconsUseCustomSVGs(t *testing.T) {
	for _, lane := range []string{"bits", "donation", "reward", "sub", "raid", "follow", "streak", "chat"} {
		out := getString("bd-lane-icon", lane)
		assert.Contains(t, out, "/static/icons/lane-"+lane+".svg?v=")
	}
}

func TestSettingsSidePanelsRender(t *testing.T) {
	emptyMods := getString("control-mods-panel", &controlModsPanel{})
	assert.Contains(t, emptyMods, "no moderators yet")
	assert.Contains(t, emptyMods, `hx-post="/control/grant"`)

	withMods := getString("control-mods-panel", &controlModsPanel{
		Mods:   []db.Relation{{TwitchLogin1: "pajlada", TwitchUserID1: 11148817}},
		Status: "granted pajlada",
	})
	assert.Contains(t, withMods, "pajlada")
	assert.Contains(t, withMods, `"twitch_user_id": "11148817"`)
	assert.Contains(t, withMods, "granted pajlada")

	tok := getString("api-token-box", &apiTokenBox{Token: "secret_tok", Status: "new token generated"})
	assert.Contains(t, tok, "for OBS skip hotkey")
	assert.Contains(t, tok, `data-copied-label="Copied"`)
	assert.Contains(t, tok, `hx-post="/token/regenerate"`)
	assert.Contains(t, tok, "new token generated")
}

func TestRenderSettingsAndBDPreview(t *testing.T) {
	dir := os.Getenv("SETTINGS_PREVIEW_DIR")
	if dir == "" {
		t.Skip("set SETTINGS_PREVIEW_DIR to render visual previews")
	}
	require.NoError(t, os.MkdirAll(dir, 0o755))

	settingsContent := getHtml("filters.html", &filters{
		Filters:                  "kurwa,matka,pierdole",
		TtsLimit:                 80,
		MaxSfxCount:              10,
		SfxTotalLimit:            20,
		MaxSingCount:             2,
		AgenticMaxTurns:          8,
		CloseRedemptions:         false,
		ChatCommands:             true,
		EnableAudioNormalization: true,
		EnableLLMFilter:          true,
		EnableRegexFilter:        true,
		EnableMemory:             true,
		CrossCharMemory:          false,
		CrossStreamerMemory:      false,
		TokenBox:                 apiTokenBox{Token: "baj_live_9f8e7d6c5b4a3210"},
		ControlMods: controlModsPanel{
			Mods: []db.Relation{
				{TwitchLogin1: "pajlada", TwitchUserID1: 11148817},
				{TwitchLogin1: "vadikus007", TwitchUserID1: 22222222},
				{TwitchLogin1: "samme1g", TwitchUserID1: 33333333},
			},
		},
	})

	wrap := func(dark bool, showBD bool) string {
		inner := settingsContent
		if showBD {
			inner = getHtml("bits_donations.html", sampleBDPage())
		}
		p := &page{
			Title:        "BAJ AI",
			DarkTheme:    dark,
			LogoutButton: true,
			Content: getHtml("navbar.html", &navPage{
				IsAuthenticated: true,
				IsStreamer:      true,
				IsMod:           true,
				IsAdmin:         true,
				Content:         inner,
			}),
		}
		return strings.ReplaceAll(getString("page.html", p), `"/static/`, `"./static/`)
	}

	require.NoError(t, os.WriteFile(filepath.Join(dir, "settings_dark.html"), []byte(wrap(true, false)), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "settings_light.html"), []byte(wrap(false, false)), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "bd_dark.html"), []byte(wrap(true, true)), 0o644))
}

func sampleBDPage() *bdPage {
	state := bdStateFromSettings(&db.UserSettings{})
	return &bdPage{
		Order: newBDOrder(state),
		Events: []*bdEvent{
			{Class: db.MsgClassDonation, Name: "Donations", Enabled: true},
			{Class: db.MsgClassBits, Name: "Bits", Enabled: true},
			{Class: db.MsgClassSub, Name: "Subs", Enabled: true},
			{Class: db.MsgClassRaid, Name: "Raids", Enabled: true},
			{Class: db.MsgClassStreak, Name: "Watch streaks", Enabled: true},
			{Class: db.MsgClassFollow, Name: "Follows", Enabled: true, CanYield: true, Yields: true},
		},
		Save: newSaveStatus("bd_save_result"),
	}
}
