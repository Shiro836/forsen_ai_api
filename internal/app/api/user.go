package api

import (
	"app/db"
	"app/pkg/ctxstore"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type controlModsPanel struct {
	Mods   []db.Relation
	Status string
	Error  string
}

type apiTokenBox struct {
	Token  string
	Status string
}

type filters struct {
	Filters                  string
	CustomFilterPrompt       string
	TtsLimit                 int
	MaxSfxCount              int
	SfxTotalLimit            int
	MaxSingCount             int
	AgenticMaxTurns          int
	TokenBox                 apiTokenBox
	CloseRedemptions         bool
	ChatCommands             bool
	EnableAudioNormalization bool
	EnableLLMFilter          bool
	EnableRegexFilter        bool
	EnableMemory             bool
	CrossCharMemory          bool
	CrossStreamerMemory      bool
	ControlMods              controlModsPanel
}

func (api *API) filters(r *http.Request) template.HTML {
	user := ctxstore.GetUser(r.Context())
	if user == nil {
		return getHtml("error.html", &htmlErr{
			ErrorCode:    http.StatusInternalServerError,
			ErrorMessage: "no user found, very unlucky",
		})
	}

	settings, err := api.db.GetUserSettings(r.Context(), user.ID)
	if err != nil {
		return getHtml("error.html", &htmlErr{
			ErrorCode:    http.StatusInternalServerError,
			ErrorMessage: "failed to get user settings: " + err.Error(),
		})
	}

	mods, modsErr := api.db.GetRelationsForTarget(r.Context(), user.TwitchUserID, db.RelationTypeModerating)
	modsPanel := controlModsPanel{Mods: mods}
	if modsErr != nil {
		api.logger.Warn("failed to load control panel moderators", "user", user.TwitchLogin, "err", modsErr)
		modsPanel.Error = "failed to load moderators"
	}

	ttsLimit := db.DefaultTtsLimitSeconds
	if settings.TtsLimit != nil && *settings.TtsLimit > 0 {
		ttsLimit = *settings.TtsLimit
	}

	maxSfxCount := db.DefaultMaxSfxCount
	if settings.MaxSfxCount != nil {
		maxSfxCount = *settings.MaxSfxCount
	}

	sfxTotalLimit := db.DefaultSfxTotalLimit
	if settings.SfxTotalLimit != nil {
		sfxTotalLimit = *settings.SfxTotalLimit
	}

	maxSingCount := db.DefaultMaxSingCount
	if settings.MaxSingCount != nil {
		maxSingCount = *settings.MaxSingCount
	}

	return getHtml("filters.html", &filters{
		Filters:                  settings.Filters,
		CustomFilterPrompt:       settings.CustomFilterPrompt,
		TtsLimit:                 ttsLimit,
		MaxSfxCount:              maxSfxCount,
		SfxTotalLimit:            sfxTotalLimit,
		MaxSingCount:             maxSingCount,
		AgenticMaxTurns:          settings.MaxAgenticTurns(),
		TokenBox:                 apiTokenBox{Token: settings.Token},
		CloseRedemptions:         settings.CloseRedemptions,
		ChatCommands:             settings.ChatCommands,
		EnableAudioNormalization: !settings.DisableAudioNormalization,
		EnableLLMFilter:          !settings.DisableLLMFilter,
		EnableRegexFilter:        !settings.DisableRegexFilter,
		EnableMemory:             settings.MemoryEnabled(),
		CrossCharMemory:          settings.CrossCharMemory,
		CrossStreamerMemory:      settings.CrossStreamerMemory,
		ControlMods:              modsPanel,
	})
}

func (api *API) regenerateToken(w http.ResponseWriter, r *http.Request) {
	user := ctxstore.GetUser(r.Context())
	if user == nil {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("unauthorized"))
		return
	}

	token, err := api.db.GenerateUserToken(r.Context(), user.ID)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("failed to generate token"))
		return
	}

	if r.Header.Get("HX-Target") == "api_token_box" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = html.ExecuteTemplate(w, "api-token-box", &apiTokenBox{
			Token:  token,
			Status: "new token generated",
		})
		return
	}

	// Return full token only in response body; UI will mask display
	w.Header().Set("Content-Type", "text/plain")
	_, _ = w.Write([]byte(token))
}

const settingsSaveStatusID = "settings_save_result"

func (api *API) updateFilters(w http.ResponseWriter, r *http.Request) {
	fail := func(code int, message string) {
		writeSaveError(w, r, settingsSaveStatusID, "", code, message)
	}

	user := ctxstore.GetUser(r.Context())
	if user == nil {
		fail(http.StatusUnauthorized, "unauthorized")
		return
	}

	err := r.ParseForm()
	if err != nil {
		fail(http.StatusBadRequest, "failed to parse form: "+err.Error())
		return
	}

	settings, err := api.db.GetUserSettings(r.Context(), user.ID)
	if err != nil {
		fail(http.StatusInternalServerError, "failed to get user settings: "+err.Error())
		return
	}

	if err := applyFiltersForm(settings, r.Form); err != nil {
		fail(http.StatusBadRequest, err.Error())
		return
	}

	err = api.db.UpdateUserData(r.Context(), user.ID, settings)
	if err != nil {
		fail(http.StatusInternalServerError, "failed to update user settings: "+err.Error())
		return
	}

	writeSaved(w, r, settingsSaveStatusID, "")
}

func applyFiltersForm(settings *db.UserSettings, form url.Values) error {
	settings.Filters = normalizeFilters(form.Get("filters"))
	settings.CustomFilterPrompt = strings.TrimSpace(form.Get("custom_filter_prompt"))
	settings.CloseRedemptions = form.Get("close_redemptions") == "on"
	settings.ChatCommands = form.Get("chat_commands") == "on"
	settings.DisableAudioNormalization = form.Get("enable_audio_normalization") != "on"
	settings.DisableLLMFilter = form.Get("enable_llm_filter") != "on"
	settings.DisableRegexFilter = form.Get("enable_regex_filter") != "on"
	settings.DisableMemory = form.Get("enable_memory") != "on"
	settings.CrossCharMemory = form.Get("cross_char_memory") == "on"
	settings.CrossStreamerMemory = form.Get("cross_streamer_memory") == "on"

	for _, limit := range []struct {
		field, label string
		dst          **int
	}{
		{"tts_limit", "TTS limit", &settings.TtsLimit},
		{"max_sfx_count", "max SFX count", &settings.MaxSfxCount},
		{"sfx_total_limit", "total SFX length", &settings.SfxTotalLimit},
		{"max_sing_count", "max sing count", &settings.MaxSingCount},
		{"agentic_max_turns", "Agent Baj max turns", &settings.AgenticMaxTurns},
	} {
		raw := form.Get(limit.field)
		if raw == "" {
			continue
		}
		value, err := strconv.Atoi(raw)
		if err != nil {
			return fmt.Errorf("%s must be a number", limit.label)
		}
		if limit.field == "agentic_max_turns" && (value < 1 || value > db.MaxAllowedAgenticTurns) {
			return fmt.Errorf("Agent Baj max turns must be between 1 and 20")
		}
		*limit.dst = &value
	}

	return nil
}

func normalizeFilters(raw string) string {
	parts := strings.Split(raw, ",")
	clean := parts[:0]
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			clean = append(clean, p)
		}
	}
	return strings.Join(clean, ",")
}
