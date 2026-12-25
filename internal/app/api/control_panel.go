package api

import (
	"app/db"
	"app/pkg/ctxstore"
	"app/pkg/imagetag"
	immediateticker "app/pkg/immediate_ticker"
	"app/pkg/textfilter"
	"app/pkg/tools"
	"app/pkg/ws"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/nicklaw5/helix/v2"
)

type PanelData struct {
	TwitchLogin  string
	TwitchUserID int
}

type controlPanelMenu struct {
	Panels []PanelData
}

func (api *API) controlPanelMenu(r *http.Request) template.HTML {
	user := ctxstore.GetUser(r.Context())
	if user == nil {
		return getHtml("error.html", &htmlErr{
			ErrorCode:    http.StatusInternalServerError,
			ErrorMessage: "unauthorized",
		})
	}

	relations, err := api.db.GetRelations(r.Context(), user, db.RelationTypeModerating)
	if err != nil {
		return getHtml("error.html", &htmlErr{
			ErrorCode:    http.StatusInternalServerError,
			ErrorMessage: "failed to get relations: " + err.Error(),
		})
	}

	panels := make([]PanelData, 0, len(relations)+1)

	hasPerm, _, err := api.db.HasPermission(r.Context(), user.TwitchUserID, db.PermissionStreamer)
	if err != nil {
		return getHtml("error.html", &htmlErr{
			ErrorCode:    http.StatusInternalServerError,
			ErrorMessage: "failed to check permission: " + err.Error(),
		})
	}

	if hasPerm {
		panels = append(panels, PanelData{
			TwitchLogin:  user.TwitchLogin,
			TwitchUserID: user.TwitchUserID,
		})
	}

	for _, relation := range relations {
		panels = append(panels, PanelData{
			TwitchLogin:  relation.TwitchLogin2,
			TwitchUserID: relation.TwitchUserID2,
		})
	}

	return getHtml("control_panel_menu.html", &controlPanelMenu{
		Panels: panels,
	})
}

func getTwitchUserID(r *http.Request) (int, error) {
	twitchUserIDStr := chi.URLParam(r, "twitch_user_id")
	if len(twitchUserIDStr) == 0 {
		return 0, fmt.Errorf("empty twitch user id")
	}

	twitchUserID, err := strconv.Atoi(twitchUserIDStr)
	if err != nil {
		return 0, fmt.Errorf("twitch user id is not int: %w", err)
	}

	return twitchUserID, nil
}

func (api *API) hasControlPanelPermissions(user *db.User, targetTwitchUserID int, r *http.Request) (bool, error) {
	if targetTwitchUserID != user.TwitchUserID {
		relations, err := api.db.GetRelations(r.Context(), user, db.RelationTypeModerating)
		if err != nil {
			return false, fmt.Errorf("failed to get relations: %w", err)
		}

		for _, relation := range relations {
			if relation.TwitchUserID2 == targetTwitchUserID {
				return true, nil
			}
		}

		return false, nil
	}

	return true, nil
}

type controlPanelUser struct {
	TwitchLogin  string
	TwitchUserID int
}

type controlPanel struct {
	User *controlPanelUser
}

func (api *API) controlPanel(r *http.Request) template.HTML {
	user := ctxstore.GetUser(r.Context())
	if user == nil {
		return getHtml("error.html", &htmlErr{
			ErrorCode:    http.StatusInternalServerError,
			ErrorMessage: "unauthorized",
		})
	}

	targetTwitchUserID, err := getTwitchUserID(r)
	if err != nil {
		return getHtml("error.html", &htmlErr{
			ErrorCode:    http.StatusInternalServerError,
			ErrorMessage: "failed to get twitch user id: " + err.Error(),
		})
	}

	if hasPerm, err := api.hasControlPanelPermissions(user, targetTwitchUserID, r); err != nil {
		return getHtml("error.html", &htmlErr{
			ErrorCode:    http.StatusInternalServerError,
			ErrorMessage: "failed to check permission: " + err.Error(),
		})
	} else if !hasPerm {
		return getHtml("error.html", &htmlErr{
			ErrorCode:    http.StatusInternalServerError,
			ErrorMessage: "you are not moderating this user",
		})
	}

	targetUser, err := api.db.GetUserByTwitchUserID(r.Context(), targetTwitchUserID)
	if err != nil {
		return getHtml("error.html", &htmlErr{
			ErrorCode:    http.StatusInternalServerError,
			ErrorMessage: "failed to get target user: " + err.Error(),
		})
	}

	return getHtml("control_panel.html", &controlPanel{
		User: &controlPanelUser{
			TwitchLogin:  targetUser.TwitchLogin,
			TwitchUserID: targetUser.TwitchUserID,
		},
	})
}

func (api *API) controlPanelWSConn(w http.ResponseWriter, r *http.Request) {
	user := ctxstore.GetUser(r.Context())
	if user == nil {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("unauthorized"))

		return
	}

	targetTwitchUserID, err := getTwitchUserID(r)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("failed to get twitch user id: " + err.Error()))

		return
	}

	targetUser, err := api.db.GetUserByTwitchUserID(r.Context(), targetTwitchUserID)
	if err != nil {
		api.logger.Error("failed to get target user", "err", err, "user", user.TwitchLogin, "target_twitch_user_id", targetTwitchUserID)

		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("failed to get target user: " + err.Error()))

		return
	}

	logger := api.logger.With("user", user.TwitchLogin, "target_user", targetUser.TwitchLogin)

	if hasPerm, err := api.hasControlPanelPermissions(user, targetTwitchUserID, r); err != nil {
		logger.Error("failed to check permission", "err", err)

		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("failed to check permission: " + err.Error()))

		return
	} else if !hasPerm {
		logger.Error("you are not moderating this user")

		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("you are not moderating this user"))

		return
	}

	wsConn, err := ws.Upgrader.Upgrade(w, r, nil)
	if err != nil {
		logger.Error("failed to upgrade control panel websocket connection", "err", err)

		return
	}

	wsClient, done := ws.NewWsClient(wsConn)

	defer func() {
		logger.Info("closing control panel websocket connection")
		wsClient.Close()
	}()

	events := api.connManager.SubscribeControlPanel(r.Context(), targetUser.ID)

	ticker := immediateticker.New(5 * time.Second)
	defer ticker.Stop()

	lastUpdated := 0

	lastActive := time.Now()

	go func() {
		defer tools.LogPanic(logger, "control panel ws reader")
		defer wsClient.Close()

	read_loop:
		for {
			msg, err := wsClient.Read()
			if err != nil {
				if !errors.Is(err, ws.ErrClosed) {
					logger.Error("failed to read control panel websocket message", "err", err)
				}
				break read_loop
			}

			var upd actionMessage
			err = json.Unmarshal(msg.Message, &upd)
			if err != nil {
				logger.Error("failed to unmarshal message from ws", "err", err)
				break read_loop
			}

			switch upd.Action {
			case ActionDeleteString:
				api.connManager.SkipMessage(targetUser.ID, upd.ID)
			case ActionImagesShowString:
				api.connManager.ShowImages(targetUser.ID, upd.ID)
			case ActionImagesHideString:
				api.connManager.HideImages(targetUser.ID, upd.ID)
			case ActionCleanOverlayString:
				api.connManager.CleanOverlay(targetUser.ID)
			case ActionReloadOverlayString:
				api.connManager.ReloadOverlay(targetUser.ID)
			default:
				logger.Error("unknown action", "action", upd.Action)
			}
		}
	}()

loop:
	for {
		select {
		case <-done:
			break loop
		case _, ok := <-events:
			if !ok {
				break loop
			}
		case <-ticker.C:
		}

		dbMessages, err := api.db.GetMessageUpdates(r.Context(), targetUser.ID, lastUpdated)
		if err != nil {
			logger.Error("failed to get message updates", "err", err)
			break loop
		}

		if len(dbMessages) == 0 {
			if time.Since(lastActive) > 20*time.Second {
				err = wsClient.Send(&ws.Message{
					MsgType: websocket.BinaryMessage,
					Message: []byte("ping"),
				})
				if err != nil {
					logger.Error("failed to ping", "err", err)
					break loop
				}
				lastActive = time.Now()
			}

			continue
		}

		var settings *db.UserSettings

		updates := make([]Update, 0, len(dbMessages))
		for _, dbMessage := range dbMessages {
			lastUpdated = max(lastUpdated, dbMessage.Updated)
			var data []byte

			var action Action

			switch dbMessage.Status {
			case db.MsgStatusProcessed, db.MsgStatusDeleted:
				action = ActionDelete
				data, err = json.Marshal(&msgDelete{
					ID: dbMessage.ID.String(),
				})
				if err != nil {
					logger.Error("failed to marshal message", "err", err)
					break loop
				}
			case db.MsgStatusCurrent, db.MsgStatusWait:
				action = ActionUpsert

				var (
					charName      string
					rewardTypeStr string = "unknown"
					request              = dbMessage.TwitchMessage.Message
				)

				if rt, ok := dbMessage.TwitchMessage.CommandRewardType(); ok {
					rewardTypeStr = rt.String()
					charName = "-"
				} else if lane, ok := dbMessage.TwitchMessage.EventLane(); ok {
					if settings == nil {
						settings, err = api.db.GetUserSettings(r.Context(), targetUser.ID)
						if err != nil {
							logger.Error("failed to get user settings", "err", err)
							break loop
						}
					}

					rewardTypeStr = laneNames[lane]
					charName = "-"
					if cardID := settings.EventAction(lane).CardID; cardID != nil {
						if charCard, err := api.db.GetCharCardByID(r.Context(), targetUser.ID, *cardID); err == nil {
							charName = charCard.Name
						}
					}
					request = settings.SpokenText(&dbMessage.TwitchMessage)
				} else if len(dbMessage.TwitchMessage.RewardID) == 0 {
					rewardTypeStr = "Chat TTS"
					charName = "-"
				} else if charCard, rewardType, err := api.db.GetCharCardByTwitchRewardNoPerms(r.Context(), dbMessage.TwitchMessage.RewardID); err == nil {
					charName = charCard.Name
					switch rewardType {
					case db.TwitchRewardTTS:
						rewardTypeStr = "TTS"
					case db.TwitchRewardAI:
						rewardTypeStr = "AI"
					}
				} else {
					cardID, rewardType, err2 := api.db.GetRewardByTwitchReward(r.Context(), dbMessage.TwitchMessage.RewardID)
					if err2 != nil {
						continue
					}

					switch rewardType {
					case db.TwitchRewardUniversalTTS:
						rewardTypeStr = rewardType.String()
						charName = "-"
					case db.TwitchRewardAgentic:
						rewardTypeStr = rewardType.String()
						charName = "-"
					case db.TwitchRewardUniversalAI:
						rewardTypeStr = rewardType.String()
						charName = "-"
					case db.TwitchRewardTTS:
						if cardID == nil {
							logger.Error("tts reward has no card mapping; skipping")
							continue
						}
						rewardTypeStr = "TTS"
						charName = "-"
					case db.TwitchRewardAI:
						logger.Error("ai reward without resolvable character; skipping")
						continue
					default:
						continue
					}
				}

				msgData, err := db.ParseMessageData(dbMessage.Data)
				if err != nil {
					logger.Error("failed to parse message data", "err", err)
					break loop
				}

				// Fall back to the message text when ingest stored no IDs (e.g.
				// a message queued before image-link support). Mirrors the
				// processor's own fallback so the panel and overlay agree.
				imageIDs := msgData.ImageIDs
				if len(imageIDs) == 0 {
					imageIDs = imagetag.ExtractIDs(dbMessage.TwitchMessage.Message, 2)
				}

				imageURLs := make([]string, 0, len(imageIDs))
				for _, iid := range imageIDs {
					imageURLs = append(imageURLs, fmt.Sprintf("/images/%s?w=512", iid))
				}

				logger.Info("image urls", "image_urls", imageURLs)

				var paidBits int
				if ev := dbMessage.TwitchMessage.Event; ev != nil && (ev.Kind == db.EventKindCustomPowerUp || ev.Kind == db.EventKindCheer) {
					paidBits = ev.Bits
				}

				data, err = json.Marshal(&msgUpsert{
					ID: dbMessage.ID.String(),

					RequestedBy: dbMessage.TwitchMessage.TwitchLogin,

					Type:     rewardTypeStr,
					CharName: charName,
					Bits:     paidBits,

					Request:  request,
					Response: msgData.AIResponse,

					FilteredText:      msgData.FilteredText,
					RequestFiltered:   msgData.RequestFiltered,
					RequesterFiltered: msgData.RequesterFiltered,

					Status: dbMessage.Status.String(),

					ShowImages: msgData.ShowImages != nil && *msgData.ShowImages,
					ImageURLs:  imageURLs,
				})
				if err != nil {
					logger.Error("failed to marshal message", "err", err)
					break loop
				}
			}

			updates = append(updates, Update{
				Action: action,
				Data:   data,
			})
		}

		messages, err := json.Marshal(&Updates{
			Updates: updates,
		})
		if err != nil {
			logger.Error("failed to marshal messages", "err", err)

			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("failed to marshal messages: " + err.Error()))

			return
		}

		err = wsClient.Send(&ws.Message{
			MsgType: websocket.BinaryMessage,
			Message: messages,
		})
		if err != nil {
			logger.Error("failed to send message", "err", err)

			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("failed to send message: " + err.Error()))

			return
		}
		lastActive = time.Now()
	}
}

type msgDelete struct {
	ID string `json:"id"`
}

type msgUpsert struct {
	ID string `json:"id"`

	RequestedBy string `json:"requested_by"`

	Type     string `json:"type"`
	CharName string `json:"char_name"`

	// Bits is what a power-up or cheer cost; zero for redemptions paid with
	// channel points.
	Bits int `json:"bits,omitempty"`

	Request  string `json:"request"`
	Response string `json:"response"`

	// FilteredText marks the ranges of Response the panel should highlight;
	// RequestFiltered and RequesterFiltered do the same for Request and
	// RequestedBy.
	FilteredText      []textfilter.Span `json:"filtered_text,omitempty"`
	RequestFiltered   []textfilter.Span `json:"request_filtered,omitempty"`
	RequesterFiltered []textfilter.Span `json:"requester_filtered,omitempty"`

	Status string `json:"status"`

	ShowImages bool     `json:"show_images"`
	ImageURLs  []string `json:"image_urls,omitempty"`
}

type Action int

const (
	ActionDelete Action = iota
	ActionUpsert
	ActionImagesShow
	ActionImagesHide
)

type ActionString string

const (
	ActionDeleteString        ActionString = "delete"
	ActionUpsertString        ActionString = "upsert"
	ActionImagesShowString    ActionString = "show_images"
	ActionImagesHideString    ActionString = "hide_images"
	ActionCleanOverlayString  ActionString = "clean_overlay"
	ActionReloadOverlayString ActionString = "reload_overlay"
)

func (a ActionString) Action() Action {
	switch a {
	case ActionDeleteString:
		return ActionDelete
	case ActionUpsertString:
		return ActionUpsert
	case ActionImagesShowString:
		return ActionImagesShow
	case ActionImagesHideString:
		return ActionImagesHide
	default:
		return ActionDelete
	}
}

type Update struct {
	Action Action `json:"action"`
	Data   []byte `json:"data"`
}

type Updates struct {
	ClearAll bool     `json:"clear_all"`
	Updates  []Update `json:"updates"`
}

type actionMessage struct {
	ID     string       `json:"id"`
	Action ActionString `json:"action"`
}

func (api *API) renderControlModsPanel(w http.ResponseWriter, r *http.Request, user *db.User, status, errMsg string) {
	mods, err := api.db.GetRelationsForTarget(r.Context(), user.TwitchUserID, db.RelationTypeModerating)
	if err != nil && errMsg == "" {
		errMsg = "failed to load moderators"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = html.ExecuteTemplate(w, "control-mods-panel", &controlModsPanel{
		Mods:   mods,
		Status: status,
		Error:  errMsg,
	})
}

func (api *API) controlPanelGrant(w http.ResponseWriter, r *http.Request) {
	user := ctxstore.GetUser(r.Context())
	if user == nil {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("unauthorized"))
		return
	}

	panelMode := r.Header.Get("HX-Target") == "control_mods"
	respondErr := func(code int, msg string) {
		if panelMode {
			api.renderControlModsPanel(w, r, user, "", msg)
			return
		}
		_ = html.ExecuteTemplate(w, "error.html", &htmlErr{
			ErrorCode:    code,
			ErrorMessage: msg,
		})
	}

	targetLogin := strings.TrimPrefix(strings.TrimSpace(r.FormValue("twitch_login")), "@")
	if len(targetLogin) == 0 {
		targetLogin = strings.TrimPrefix(strings.TrimSpace(r.FormValue("twitch_login_2")), "@")
	}
	if len(targetLogin) == 0 {
		respondErr(http.StatusBadRequest, "enter a Twitch username")
		return
	}

	twitchAPI, err := api.helixForUser(r.Context(), user)
	if err != nil {
		respondErr(http.StatusInternalServerError, "twitch client err: "+err.Error())
		return
	}

	resp, err := twitchAPI.GetUsers(&helix.UsersParams{
		Logins: []string{targetLogin},
	})
	if err != nil {
		respondErr(http.StatusInternalServerError, fmt.Sprintf("twitch get users err: %v", err))
		return
	}
	if resp == nil || len(resp.Data.Users) == 0 {
		if panelMode {
			api.renderControlModsPanel(w, r, user, "", "user not found")
			return
		}
		_, _ = w.Write([]byte("user not found"))
		return
	}

	targetUserID, err := strconv.Atoi(resp.Data.Users[0].ID)
	if err != nil {
		respondErr(http.StatusInternalServerError, fmt.Sprintf("twitch get users err: %v", err))
		return
	}

	canonicalLogin := resp.Data.Users[0].Login
	_, err = api.db.AddRelation(r.Context(), &db.Relation{
		TwitchLogin1:  canonicalLogin,
		TwitchUserID1: targetUserID,

		TwitchLogin2:  user.TwitchLogin,
		TwitchUserID2: user.TwitchUserID,

		RelationType: db.RelationTypeModerating,
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		respondErr(http.StatusInternalServerError, fmt.Sprintf("failed to add relation: %v", err))
		return
	}

	if panelMode {
		msg := "granted " + canonicalLogin
		if errors.Is(err, pgx.ErrNoRows) {
			msg = canonicalLogin + " already has access"
		}
		api.renderControlModsPanel(w, r, user, msg, "")
		return
	}

	_, _ = w.Write([]byte("success"))
}

func (api *API) controlPanelRevoke(w http.ResponseWriter, r *http.Request) {
	user := ctxstore.GetUser(r.Context())
	if user == nil {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("unauthorized"))
		return
	}

	panelMode := r.Header.Get("HX-Target") == "control_mods"
	respondErr := func(code int, msg string) {
		if panelMode {
			api.renderControlModsPanel(w, r, user, "", msg)
			return
		}
		_ = html.ExecuteTemplate(w, "error.html", &htmlErr{
			ErrorCode:    code,
			ErrorMessage: msg,
		})
	}

	targetLogin := strings.TrimPrefix(strings.TrimSpace(r.FormValue("twitch_login")), "@")
	if len(targetLogin) == 0 {
		targetLogin = strings.TrimPrefix(strings.TrimSpace(r.FormValue("twitch_login_2")), "@")
	}

	var targetUserID int
	if rawID := strings.TrimSpace(r.FormValue("twitch_user_id")); rawID != "" {
		id, err := strconv.Atoi(rawID)
		if err != nil {
			respondErr(http.StatusBadRequest, "invalid user id")
			return
		}
		targetUserID = id
	} else {
		if len(targetLogin) == 0 {
			respondErr(http.StatusBadRequest, "No user provided")
			return
		}

		twitchAPI, err := api.helixForUser(r.Context(), user)
		if err != nil {
			respondErr(http.StatusInternalServerError, "twitch client err: "+err.Error())
			return
		}

		resp, err := twitchAPI.GetUsers(&helix.UsersParams{
			Logins: []string{targetLogin},
		})
		if err != nil {
			respondErr(http.StatusInternalServerError, fmt.Sprintf("twitch get users err: %v", err))
			return
		}
		if resp == nil || len(resp.Data.Users) == 0 {
			if panelMode {
				api.renderControlModsPanel(w, r, user, "", "user not found")
				return
			}
			_, _ = w.Write([]byte("user not found"))
			return
		}

		id, err := strconv.Atoi(resp.Data.Users[0].ID)
		if err != nil {
			respondErr(http.StatusInternalServerError, fmt.Sprintf("twitch get users err: %v", err))
			return
		}
		targetUserID = id
		targetLogin = resp.Data.Users[0].Login
	}

	err := api.db.RemoveRelation(r.Context(), &db.Relation{
		TwitchLogin1:  targetLogin,
		TwitchUserID1: targetUserID,

		TwitchLogin2:  user.TwitchLogin,
		TwitchUserID2: user.TwitchUserID,

		RelationType: db.RelationTypeModerating,
	})
	if err != nil {
		respondErr(http.StatusInternalServerError, fmt.Sprintf("failed to remove relation: %v", err))
		return
	}

	if panelMode {
		msg := "revoked"
		if targetLogin != "" {
			msg = "revoked " + targetLogin
		}
		api.renderControlModsPanel(w, r, user, msg, "")
		return
	}

	_, _ = w.Write([]byte("success"))
}
