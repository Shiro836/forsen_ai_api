package api

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"sync"
	"time"

	"app/db"
	"app/internal/app/conns"
	"app/internal/app/history"
	"app/internal/app/processor"
	"app/internal/emoteservice"
	"app/pkg/ai"
	"app/pkg/ffmpeg"
	"app/pkg/s3client"
	"app/pkg/twitch"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	slogchi "github.com/samber/slog-chi"
)

type Config struct {
	Port    int           `yaml:"port"`
	Timeout time.Duration `yaml:"timeout"`

	// AutoApproveUsers, when true, immediately grants streamer access on request
	// instead of putting it in the mod approval queue.
	AutoApproveUsers bool `yaml:"auto_approve_users"`
}

type API struct {
	logger *slog.Logger

	connManager *conns.Manager

	twitchClient *twitch.Client

	db *db.DB

	s3 *s3client.Client

	cfg *Config

	ttsHandler         processor.InteractionHandler
	aiHandler          processor.InteractionHandler
	universalHandler   processor.InteractionHandler
	universalAIHandler processor.InteractionHandler
	agenticHandler     processor.InteractionHandler

	workersLock sync.Mutex // lock because we don't want to have a situation when both "add permission" and "create user" are called at the same time, and user worker is not started

	ingestRestartURL string

	imageCache   *ImageCache
	ffmpeg       *ffmpeg.Client
	variants     *VariantCache
	voiceSamples *VoiceSampleCache

	streamlabs     ProviderApp
	donationAlerts ProviderApp
	providerHTTP   *http.Client

	bitsDetector *bitsDetector

	// emotes is nil when the emote service is not configured; the 7tv tab then
	// renders an "unavailable" notice instead of failing.
	emotes *emoteClient

	// singer is nil when the singing service is not configured; the voices
	// page then lists no melodies.
	singer     *ai.SingerClient
	melodiesMu sync.Mutex
	melodies   []ai.Melody
	melodiesAt time.Time

	history *history.Reader

	charAssist         CharacterAssistant
	charAssistSessions *charAssistSessionStore
}

func NewAPI(cfg *Config, ingestHost string, ingestPort int, emoteCfg *emoteservice.Config, logger *slog.Logger, connManager *conns.Manager,
	twitchClient *twitch.Client, db *db.DB, s3 *s3client.Client, ffmpegClient *ffmpeg.Client,
	ttsHandler processor.InteractionHandler, aiHandler processor.InteractionHandler, universalHandler processor.InteractionHandler, universalAIHandler processor.InteractionHandler, agenticHandler processor.InteractionHandler,
	voiceSampler VoiceSampler, singer *ai.SingerClient, historyReader *history.Reader, streamlabs, donationAlerts ProviderApp, charAssist CharacterAssistant) *API {
	api := &API{
		cfg: cfg,

		logger: logger,

		connManager: connManager,

		twitchClient: twitchClient,

		db: db,

		s3: s3,

		ttsHandler:         ttsHandler,
		aiHandler:          aiHandler,
		universalHandler:   universalHandler,
		universalAIHandler: universalAIHandler,
		agenticHandler:     agenticHandler,

		voiceSamples: NewVoiceSampleCache(voiceSampler, db),
		singer:       singer,

		streamlabs:     streamlabs,
		donationAlerts: donationAlerts,
		providerHTTP: &http.Client{
			Timeout: 15 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},

		bitsDetector: newBitsDetector(logger),

		emotes: newEmoteClient(emoteCfg),

		history: historyReader,

		charAssist:         charAssist,
		charAssistSessions: newCharAssistSessionStore(),
	}

	api.imageCache = NewImageCache(db)
	api.ffmpeg = ffmpegClient
	api.variants = NewVariantCache(s3, ffmpegClient, logger)

	if ingestPort > 0 {
		host := ingestHost
		if host == "" {
			host = "127.0.0.1"
		}

		api.ingestRestartURL = fmt.Sprintf("http://%s:%d/restart", host, ingestPort)
	}

	return api
}

func (api *API) NewRouter() *chi.Mux {
	router := chi.NewRouter()

	router.Use(middleware.RequestID)
	router.Use(slogchi.New(api.logger))

	router.Use(cors.Handler(cors.Options{
		AllowedOrigins:   []string{"*"},
		AllowedMethods:   []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"*"},
		ExposedHeaders:   []string{"Link"},
		AllowCredentials: true,
		MaxAge:           300,
	}))
	router.Use(middleware.StripSlashes)

	router.Use(middleware.Recoverer)

	router.Handle("/static/*", staticHandler())
	router.Handle("/favicon.ico", http.RedirectHandler("/static/logo.jpg", http.StatusMovedPermanently))

	router.Group(func(router chi.Router) {
		router.Use(responseMiddleware)

		// Grafana reverse proxy
		grafanaURL, _ := url.Parse("http://localhost:2999")
		proxy := httputil.NewSingleHostReverseProxy(grafanaURL)
		router.HandleFunc("/grafana*", func(w http.ResponseWriter, r *http.Request) {
			proxy.ServeHTTP(w, r)
		})

		router.Handle("/metrics", promhttp.Handler())

		// Public unauthenticated media and voice-list endpoints; kept outside
		// AuthMiddleware so thumbnails and samples never query Postgres sessions.
		router.Get("/characters/{character_id}/image", api.charImage)
		router.Get("/voices/list/cards", http.HandlerFunc(api.voicesListPublic))
		router.Get("/voices/list/channel/{twitch_login}", http.HandlerFunc(api.voicesListStreamer))
		router.Get("/voices/list/sounds", http.HandlerFunc(api.voicesListSounds))
		router.Get("/voices/list/filters", http.HandlerFunc(api.voicesListFilters))
		router.Get("/voices/list/melodies", http.HandlerFunc(api.voicesListMelodies))
		router.Get("/voices/list/languages", http.HandlerFunc(api.voicesListLanguages))
		router.Get("/voices/{voice}/sample", http.HandlerFunc(api.voiceSample))
		router.Get("/sounds/{id}", http.HandlerFunc(api.soundGet))
		router.Get("/filters/{id}/sample", http.HandlerFunc(api.filterSample))
		router.Get("/emotions/{name}/sample", http.HandlerFunc(api.emotionSample))
		router.Get("/languages/{code}/sample", http.HandlerFunc(api.languageSample))
		router.Get("/extra/old/sample", http.HandlerFunc(api.oldSample))
		router.Get("/melodies/{id}/sample", http.HandlerFunc(api.melodySample))

		router.Group(func(router chi.Router) {
			router.Use(api.AuthMiddleware)

			router.Get("/settings", http.RedirectHandler("/", http.StatusMovedPermanently).ServeHTTP)

			router.Get("/login", http.HandlerFunc(api.login))
			router.Post("/logout", http.HandlerFunc(api.logout))
			router.Get("/twitch_redirect_handler", http.HandlerFunc(api.twitchRedirectHandler))

			router.Post("/request_permissions/{permission}", http.HandlerFunc(api.requestPermissions))

			router.Post("/form/changes", http.HandlerFunc(api.formChanges))
			router.Post("/form/file-hash", http.HandlerFunc(api.formFileHash))

			// Images embed page (upload + serve routes are public, registered below)
			router.Get("/images", api.navPublic(api.imagesPage))

			// Public voices list (short names with images)
			router.Get("/voices", api.navPublic(api.voicesPublic))
			router.Get("/voices/{twitch_login}", api.navPublic(api.voicesStreamer))

			// START No perms routes

			router.Get("/{twitch_login}", api.elemNoPermissions(api.obsOverlay))
			router.Get("/ws/{twitch_login}", api.wsHandler) // permission is checked based on param cuz there is no auth cookie in obs
			router.Get("/ws-audio/{twitch_login}", api.wsAudioHandler)

			// END

		router.Get("/control", api.nav(api.controlPanelMenu))
		router.Get("/control/ws/{twitch_user_id}", api.controlPanelWSConn)
		router.Get("/control/{twitch_user_id}", api.nav(api.controlPanel))
		router.Get("/control/{twitch_user_id}/history", http.HandlerFunc(api.controlPanelHistory))
		router.Get("/control/{twitch_user_id}/history/feed", http.HandlerFunc(api.controlPanelHistoryFeed))
		router.Get("/control/{twitch_user_id}/memory", http.HandlerFunc(api.memoryPanel))
		router.Delete("/control/{twitch_user_id}/memory/episodes/{episode_id}", http.HandlerFunc(api.deleteMemoryEpisode))
		router.Delete("/control/{twitch_user_id}/memory/viewers/{viewer_twitch_id}", http.HandlerFunc(api.deleteMemoryViewer))
		router.Post("/control/{twitch_user_id}/memory/clear", http.HandlerFunc(api.clearChannelMemory))
		router.Get("/archive-audio/{channel_id}/{msg_id}/{track_id}", http.HandlerFunc(api.archiveAudio))

		// 7TV emote moderation. Authorization is resolved per request rather than
		// by route group: /emotes/{id} needs that channel's own streamer or the
		// platform moderator role, /emotes/global needs the latter alone.
		router.Get("/emotes", api.nav(api.emotesMenu))
		router.Get("/emotes/queue", api.elem(api.emotesQueue))
		router.Get("/emotes/global/set", api.elem(api.emotesGlobalSet))
		router.Get("/emotes/global/search", api.elem(api.emotesGlobalSearch))
		router.Post("/emotes/global/override", http.HandlerFunc(api.emotesGlobalOverride))
		router.Post("/emotes/global/enqueue-set", http.HandlerFunc(api.emotesEnqueueSet))
		router.Post("/emotes/global/platform-settings", http.HandlerFunc(api.emotesPlatformSettings))
		router.Post("/emotes/global/reclassify", http.HandlerFunc(api.emotesReclassify))

		router.Get("/emotes/{twitch_user_id}", api.nav(api.emotesPanel))
		router.Get("/emotes/{twitch_user_id}/channel", api.elem(api.emotesChannel))
		router.Get("/emotes/{twitch_user_id}/search", api.elem(api.emotesSearch))
		router.Get("/emotes/{twitch_user_id}/rules", api.elem(api.emotesRules))
		router.Post("/emotes/{twitch_user_id}/enqueue", http.HandlerFunc(api.emotesEnqueue))
		router.Post("/emotes/{twitch_user_id}/enqueue-set", http.HandlerFunc(api.emotesEnqueueChannelSet))
		router.Post("/emotes/{twitch_user_id}/override", http.HandlerFunc(api.emotesOverride))
		router.Post("/emotes/{twitch_user_id}/settings", http.HandlerFunc(api.emotesSettings))
		router.Post("/emotes/{twitch_user_id}/settings/reset", http.HandlerFunc(api.emotesSettingsReset))
		router.Post("/emotes/{twitch_user_id}/rules", http.HandlerFunc(api.emotesRuleCreate))
		router.Post("/emotes/{twitch_user_id}/rules/{rule_id}/preview", http.HandlerFunc(api.emotesRulePreview))
		router.Post("/emotes/{twitch_user_id}/rules/{rule_id}/confirm", http.HandlerFunc(api.emotesRuleConfirm))
		router.Post("/emotes/{twitch_user_id}/rules/{rule_id}/delete", http.HandlerFunc(api.emotesRuleDelete))

		router.Group(func(router chi.Router) {
			router.Use(api.checkPermissions(db.PermissionStreamer))

			for path := range obsGuideSteps {
				router.Get(path, api.nav(api.obsGuide))
			}
			for path := range audioGuideSteps {
				router.Get(path, api.nav(api.audioGuide))
			}
			for path := range bitsGuideSteps {
				router.Get(path, api.nav(api.bitsGuide))
			}
			router.Get("/guide/bits/detect", http.HandlerFunc(api.bitsGuideDetect))
			router.Get("/guide/legacy", api.nav(api.legacyHome))
			router.Get("/characters", api.nav(api.characters))
			router.Get("/characters/list", http.HandlerFunc(api.charactersList))

			router.Post("/characters/assist/chat", http.HandlerFunc(api.assistCharacterChat))
			router.Post("/characters/assist/tips", http.HandlerFunc(api.assistCharacterTips))
			router.Get("/characters/assist/prompt", http.HandlerFunc(api.assistCharacterPrompt))
			router.Post("/characters/assist/undo", http.HandlerFunc(api.assistCharacterUndo))
			router.Post("/characters/assist/reset", http.HandlerFunc(api.assistCharacterReset))
			router.Post("/characters/assist/examples", http.HandlerFunc(api.assistCharacterExamples))

			router.Get("/characters/{character_id}", api.nav(api.character))
			router.Post("/characters/{character_id}", api.upsertCharacter)

			router.Get("/characters/{character_id}/try", api.nav(api.tryCharacter))
			router.Get("/ws/characters/{character_id}/try", api.tryCharacterWS)
			router.Post("/characters/{character_id}/enabled", http.HandlerFunc(api.setCharacterEnabled))

			router.Get("/characters/{character_id}/reward", api.nav(api.rewardChoose))
			router.Post("/characters/{character_id}/reward_new", http.HandlerFunc(api.rewardNew))
			router.Post("/characters/{character_id}/reward_existing", http.HandlerFunc(api.rewardExisting))

			router.Get("/universal-tts/try", api.nav(api.tryUniversalTTS))
			router.Get("/ws/universal-tts/try", api.tryUniversalTTSWS)

			router.Get("/universal-ai/try", api.nav(api.tryUniversalAI))
			router.Get("/ws/universal-ai/try", api.tryUniversalAIWS)

			router.Get("/agentic/try", api.nav(api.tryAgentic))
			router.Get("/ws/agentic/try", api.tryAgenticWS)

			router.Get("/new_message_example/{id}", api.elem(api.newMessageExample))

			router.Post("/characters/{character_id}/reward_tts", api.reward(db.TwitchRewardTTS))
			router.Post("/characters/{character_id}/reward_ai", api.reward(db.TwitchRewardAI))

			router.Post("/universal-tts/reward", http.HandlerFunc(api.universalTTSReward))
			router.Get("/universal-tts/reward", api.nav(api.universalTTSRewardChoose))
			router.Post("/universal-tts/reward_existing", http.HandlerFunc(api.universalTTSRewardExisting))

			router.Post("/universal-ai/reward", http.HandlerFunc(api.universalAIReward))
			router.Get("/universal-ai/reward", api.nav(api.universalAIRewardChoose))
			router.Post("/universal-ai/reward_existing", http.HandlerFunc(api.universalAIRewardExisting))

			router.Post("/agentic/reward", http.HandlerFunc(api.agenticReward))
			router.Get("/agentic/reward", api.nav(api.agenticRewardChoose))
			router.Post("/agentic/reward_existing", http.HandlerFunc(api.agenticRewardExisting))

			router.Post("/control/grant", http.HandlerFunc(api.controlPanelGrant))
			router.Post("/control/revoke", http.HandlerFunc(api.controlPanelRevoke))

			router.Get("/filters", api.nav(api.filters))
			router.Post("/filters", api.updateFilters)
			router.Post("/token/regenerate", http.HandlerFunc(api.regenerateToken))

			router.Get("/bits-donations", api.nav(api.bitsDonations))
			router.Post("/bits-donations", http.HandlerFunc(api.bitsDonationsSave))
			router.Post("/bits-donations/edit", http.HandlerFunc(api.bitsDonationsEdit))
			router.Get("/bits-donations/{event}/characters", http.HandlerFunc(api.bitsDonationsPicker))

			router.Get("/donation-providers/{provider}", http.HandlerFunc(api.donationProviderBlock))
			router.Get("/donation-providers/{provider}/status", http.HandlerFunc(api.donationProviderStatus))
			router.Post("/donation-providers/{provider}/disconnect", http.HandlerFunc(api.donationProviderDisconnect))

			router.Post("/streamelements", http.HandlerFunc(api.streamElementsConnect))
			router.Get("/streamlabs/connect", http.HandlerFunc(api.streamlabsConnect))
			router.Get("/streamlabs/callback", http.HandlerFunc(api.streamlabsCallback))
			router.Get("/donationalerts/connect", http.HandlerFunc(api.donationAlertsConnect))
			router.Get("/donationalerts/callback", http.HandlerFunc(api.donationAlertsCallback))
		})

		router.Group(func(router chi.Router) {
			router.Use(api.checkPermissions(db.PermissionAdmin))

			router.Get("/admin", api.nav(api.admin))
			router.Get("/admin/history", api.nav(api.adminHistory))
			router.Get("/admin/history/feed", http.HandlerFunc(api.adminHistoryFeed))

			router.Post("/admin/add_mod", http.HandlerFunc(api.managePermission(permissionActionAdd, db.PermissionMod)))
			router.Post("/admin/remove_mod", http.HandlerFunc(api.managePermission(permissionActionRemove, db.PermissionMod)))

			router.Post("/admin/add_admin", http.HandlerFunc(api.managePermission(permissionActionAdd, db.PermissionAdmin)))
			router.Post("/admin/remove_admin", http.HandlerFunc(api.managePermission(permissionActionRemove, db.PermissionAdmin)))

			router.Post("/admin/add_relation", http.HandlerFunc(api.manageRelation(permissionActionAdd, db.RelationTypeModerating)))
			router.Post("/admin/remove_relation", http.HandlerFunc(api.manageRelation(permissionActionRemove, db.RelationTypeModerating)))

			router.Post("/admin/reload_overlays", http.HandlerFunc(api.reloadAllOverlays))

			router.Post("/characters/{character_id}/admin/update_short_char_name", http.HandlerFunc(api.updateShortCharName))
		})

		router.Group(func(router chi.Router) {
			router.Use(api.checkPermissions(db.PermissionMod))

			router.Get("/mod", api.nav(api.mod))

			router.Post("/add_streamer", http.HandlerFunc(api.managePermission(permissionActionAdd, db.PermissionStreamer)))
			router.Post("/remove_streamer", http.HandlerFunc(api.managePermission(permissionActionRemove, db.PermissionStreamer)))

			router.Post("/restart", func(w http.ResponseWriter, r *http.Request) {
				if api.ingestRestartURL != "" {
					ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
					defer cancel()

					req, err := http.NewRequestWithContext(ctx, http.MethodPost, api.ingestRestartURL, nil)
					if err != nil {
						api.logger.Error("failed to build ingest restart request", "error", err)
						http.Error(w, "failed to restart ingest service", http.StatusInternalServerError)

						return
					}

					resp, err := http.DefaultClient.Do(req)
					if err != nil {
						api.logger.Error("failed to call ingest restart", "error", err)
						http.Error(w, "failed to restart ingest service", http.StatusBadGateway)

						return
					}
					defer resp.Body.Close()
					io.Copy(io.Discard, resp.Body)

					if resp.StatusCode >= http.StatusMultipleChoices {
						api.logger.Error("ingest restart returned non-success", "status", resp.StatusCode)
						http.Error(w, "ingest restart failed", http.StatusBadGateway)

						return
					}
				} else {
					api.logger.Warn("ingest restart url not configured; skipping ingest restart call")
				}

				cmds := [][]string{
					// {"sudo", "systemctl", "restart", "lexi"},
					// {"sudo", "systemctl", "restart", "style"},
					// {"docker", "restart", "whisper-api"},
				}
				for _, cmdArgs := range cmds {
					cmd := exec.Command(cmdArgs[0], cmdArgs[1:]...)
					if err := cmd.Run(); err != nil {
						api.logger.Error("Failed to restart service", "error", err, "command", cmdArgs)
						w.Write([]byte("failed to restart service: " + err.Error()))

						return
					}
				}

				time.AfterFunc(300*time.Millisecond, func() {
					os.Exit(0)
				})

				w.WriteHeader(http.StatusOK)
				w.Write([]byte("restart signal sent"))
			})
		})

		router.Get("/empty", api.elem(empty))
	})

	// Public image pages and upload/serve (outside auth so anyone can access)
	router.Get("/i", api.navPublic(api.sharePage))
	router.Get("/i/{id}", http.HandlerFunc(api.imagePreview))
	router.Post("/images", http.HandlerFunc(api.imagesUpload))
	router.Get("/images/{id}", http.HandlerFunc(api.imageGet))

	// Emote images come from our S3, never cdn.7tv.app, which is ECH-blocked in
	// some countries. Public because the overlay browser source has no session.
	router.Get("/emote-image/{provider}/{id}", http.HandlerFunc(api.emoteImage))

		// Multi-image album: paste several images, share them as one link
		router.Get("/album", api.navPublic(api.albumPage))
		router.Post("/album/images", http.HandlerFunc(api.albumImageUpload))
		router.Get("/a/{ids}", http.HandlerFunc(api.albumPreview))
	})

	return router
}
