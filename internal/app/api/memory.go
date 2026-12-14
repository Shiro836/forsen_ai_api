package api

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"app/db"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

const memoryPanelLimit = 100

type memoryPanelData struct {
	TwitchUserID int
	Query        string
	Viewers      []memoryViewerItem
	Episodes     []memoryEpisodeItem
	Error        string
}

type memoryViewerItem struct {
	ViewerTwitchID int64
	CardID         string
	CardName       string
	ViewerLogin    string
	TurnCount      int
	TurnsLabel     string
	Facts          []string
	Updated        string
	UpdatedTitle   string
}

type memoryEpisodeItem struct {
	ID          string
	When        string
	WhenTitle   string
	CardName    string
	Handler     string
	ViewerLogin string
	UserMsg     string
	AIReply     string
	FilterHit   bool
}

func (api *API) memoryPanel(w http.ResponseWriter, r *http.Request) {
	target := api.controlPanelHistoryTarget(w, r)
	if target == nil {
		return
	}
	api.renderMemoryPanel(w, r, target, strings.TrimSpace(r.URL.Query().Get("q")))
}

func (api *API) deleteMemoryEpisode(w http.ResponseWriter, r *http.Request) {
	target := api.controlPanelHistoryTarget(w, r)
	if target == nil {
		return
	}
	episodeID, err := uuid.Parse(chi.URLParam(r, "episode_id"))
	if err != nil {
		http.Error(w, "invalid episode id", http.StatusBadRequest)
		return
	}
	if err := api.db.DeleteMemoryEpisode(r.Context(), target.ID, episodeID); err != nil {
		api.logger.Error("delete memory episode failed", "err", err, "channel_id", target.ID, "episode_id", episodeID)
		http.Error(w, "failed to delete memory", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (api *API) deleteMemoryViewer(w http.ResponseWriter, r *http.Request) {
	target := api.controlPanelHistoryTarget(w, r)
	if target == nil {
		return
	}
	viewerID, err := strconv.ParseInt(chi.URLParam(r, "viewer_twitch_id"), 10, 64)
	if err != nil {
		http.Error(w, "invalid viewer id", http.StatusBadRequest)
		return
	}
	var cardID uuid.UUID
	if rawCardID := strings.TrimSpace(r.URL.Query().Get("card_id")); rawCardID != "" {
		cardID, err = uuid.Parse(rawCardID)
		if err != nil {
			http.Error(w, "invalid card id", http.StatusBadRequest)
			return
		}
	}
	if err := api.db.DeleteMemoryViewerProfile(r.Context(), target.ID, cardID, viewerID); err != nil {
		api.logger.Error("delete memory viewer profile failed", "err", err, "channel_id", target.ID, "viewer_twitch_id", viewerID)
		http.Error(w, "failed to delete viewer profile", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (api *API) clearChannelMemory(w http.ResponseWriter, r *http.Request) {
	target := api.controlPanelHistoryTarget(w, r)
	if target == nil {
		return
	}
	if err := api.db.ClearChannelMemory(r.Context(), target.ID); err != nil {
		api.logger.Error("clear channel memory failed", "err", err, "channel_id", target.ID)
		http.Error(w, "failed to clear memory", http.StatusInternalServerError)
		return
	}
	api.renderMemoryPanel(w, r, target, "")
}

func (api *API) renderMemoryPanel(w http.ResponseWriter, r *http.Request, target *db.User, query string) {
	w.Header().Set("Cache-Control", "no-store")
	viewers, err := api.db.ListMemoryViewerProfiles(r.Context(), target.ID, query, memoryPanelLimit)
	if err != nil {
		api.logger.Error("list memory viewer profiles failed", "err", err, "channel_id", target.ID)
		_ = html.ExecuteTemplate(w, "memory_panel.html", &memoryPanelData{
			TwitchUserID: target.TwitchUserID,
			Query:        query,
			Error:        "memory unavailable",
		})
		return
	}
	episodes, err := api.db.ListMemoryEpisodesForPanel(r.Context(), target.ID, query, memoryPanelLimit)
	if err != nil {
		api.logger.Error("list memory episodes failed", "err", err, "channel_id", target.ID)
		_ = html.ExecuteTemplate(w, "memory_panel.html", &memoryPanelData{
			TwitchUserID: target.TwitchUserID,
			Query:        query,
			Error:        "memory unavailable",
		})
		return
	}

	_ = html.ExecuteTemplate(w, "memory_panel.html", buildMemoryPanelData(target.TwitchUserID, query, viewers, episodes, time.Now()))
}

func buildMemoryPanelData(twitchUserID int, query string, viewers []db.MemoryViewerProfile, episodes []db.MemoryEpisode, now time.Time) *memoryPanelData {
	data := &memoryPanelData{
		TwitchUserID: twitchUserID,
		Query:        query,
		Viewers:      make([]memoryViewerItem, 0, len(viewers)),
		Episodes:     make([]memoryEpisodeItem, 0, len(episodes)),
	}

	for _, v := range viewers {
		login := v.ViewerLogin
		if login == "" {
			login = strconv.FormatInt(v.ViewerTwitchID, 10)
		}
		var cardIDStr string
		if v.CardID != uuid.Nil {
			cardIDStr = v.CardID.String()
		}
		item := memoryViewerItem{
			ViewerTwitchID: v.ViewerTwitchID,
			CardID:         cardIDStr,
			CardName:       v.CardName,
			ViewerLogin:    login,
			TurnCount:      v.TurnCount,
			TurnsLabel:     strconv.Itoa(v.TurnCount) + plural(v.TurnCount, " turn", " turns"),
			Facts:          v.Facts,
		}
		if !v.UpdatedAt.IsZero() {
			item.Updated = relTime(max(0, now.Sub(v.UpdatedAt)))
			item.UpdatedTitle = v.UpdatedAt.UTC().Format("2006-01-02 15:04:05 UTC")
		}
		data.Viewers = append(data.Viewers, item)
	}

	for _, ep := range episodes {
		userMsg := ep.FilteredUserMsg
		if userMsg == "" {
			userMsg = ep.UserMsg
		}
		aiReply := ep.FilteredAIReply
		if aiReply == "" {
			aiReply = ep.AIReply
		}
		item := memoryEpisodeItem{
			ID:          ep.ID.String(),
			CardName:    ep.CardName,
			Handler:     memoryHandlerLabel(ep.Handler),
			ViewerLogin: ep.ViewerLogin,
			UserMsg:     userMsg,
			AIReply:     aiReply,
			FilterHit:   ep.FilterHit,
		}
		if !ep.CreatedAt.IsZero() {
			item.When = relTime(max(0, now.Sub(ep.CreatedAt)))
			item.WhenTitle = ep.CreatedAt.UTC().Format("2006-01-02 15:04:05 UTC")
		}
		data.Episodes = append(data.Episodes, item)
	}

	return data
}

func memoryHandlerLabel(handler string) string {
	switch strings.ToLower(strings.TrimSpace(handler)) {
	case "ai":
		return "AI"
	case "universal_ai":
		return "Universal AI"
	case "agentic":
		return "Agent Baj"
	default:
		return handler
	}
}
