package api

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"

	"github.com/stashapp/stash/internal/build"
	"github.com/stashapp/stash/internal/goonsesh"
	"github.com/stashapp/stash/internal/manager"
	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/pkg/logger"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

// The goonsesh routes: everything goonsesh.com may ask this server, and nothing else.
//
// They sit IN FRONT of Stash's own router, with their own authentication, because they are the part
// of this server that is reached from outside the house. Stash's GraphQL API can delete files,
// change library paths and run plugins, so it is never forwarded: each route below is a read the
// goonsesh UI needs, named one by one. Anything not listed falls through to Stash, which keeps its
// own rules (password, or local network only).
const goonseshPrefix = "/goonsesh"

const sessionTokenParam = "t"

// goonseshCerts answers https on Stash's port (Server.Start); nil before startGoonsesh.
var goonseshCerts *goonsesh.HomeCerts

// startGoonsesh is the one hook in Initialize: start the pairing agent and the tunnel to the relay,
// and put the goonsesh routes in front of Stash's router.
func (s *Server) startGoonsesh(stash http.Handler, cfg *config.Config) http.Handler {
	// The pairing lives beside the config — before setup there is none yet, so the data folder.
	stateDir := config.GoonseshDataDir()
	if cfg.GetConfigFile() != "" {
		stateDir = cfg.GetConfigPath()
	}
	agent := goonsesh.New(goonsesh.OptionsFromEnv(stateDir, cfg.GetPort(), build.VersionString()))
	go agent.Run(context.Background())
	// https at home: names and a certificate once goonsesh gives them (internal/goonsesh/tlscert.go).
	goonseshCerts = agent.Certs()
	go goonseshCerts.Run(context.Background())
	tellWhereSetupIs(agent)
	go agent.WatchUpdates(context.Background())
	go agent.RunTunnel(context.Background(), goonsesh.TrackWatching(s.getGoonseshTunnelRoutes(agent)))
	// Metadata files beside the videos fill them in after each scan (goonsesh_sidecar.go).
	startGoonseshImport(agent)
	loadGoonseshSettings(agent.DataDir())
	loadGoonseshMetadata(agent.DataDir())
	// The library keeps itself current: scan, generate, clean — at startup once set up, then on a
	// timer, unless the member switched that off (goonsesh_tasks.go).
	startGoonseshScheduler(s.manager)
	// Footage fingerprints for goonsesh, while the member lets it have them (goonsesh_fingerprints.go).
	startGoonseshFingerprints(agent, s.manager)
	// Smaller copies of the videos for the Gooncave, where the member wants them (goonsesh_lowres.go).
	startGoonseshLowRes(s.manager)
	startGoonseshPostedPhotos(agent, s.manager)
	// Photos as this computer's background and in its screen saver (goonsesh_screen.go).
	startGoonseshScreen(agent, s.manager)
	// goonsesh itself, fetched from goonsesh.com and served on a port of its own (webapp.go), on the
	// same interfaces as Stash.
	if port := agent.WebPort(); port > 0 {
		web := goonsesh.NewWebApp(agent, agent.DataDir())
		go web.Run(context.Background())
		go web.Listen(cfg.GetHost(), port)
	}
	// Told apart: a film being watched keeps a newer version waiting (internal/goonsesh/restart.go).
	return goonsesh.TrackWatching(s.goonseshHandler(stash, agent))
}

func (s *Server) goonseshHandler(stash http.Handler, agent *goonsesh.Agent) http.Handler {
	routes := s.getGoonseshRoutes(agent)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == goonseshPrefix || strings.HasPrefix(r.URL.Path, goonseshPrefix+"/") || goonseshTvStreamPath(r.URL.Path) {
			routes.ServeHTTP(w, r)
			return
		}
		if goonseshNewSystemRedirect(w, r, agent.Paired()) {
			return
		}
		// Stash's own pages: this computer only, never another site's page (goonsesh_stashguard.go).
		if !goonseshStashAllowed(r) {
			goonseshRefuseStash(w, r)
			return
		}
		stash.ServeHTTP(w, r)
	})
}

// getGoonseshRoutes answers on this machine's own port: the setup screen (local network only, no
// CORS — goonsesh.com has no business reading it) and the session routes.
func (s *Server) getGoonseshRoutes(agent *goonsesh.Agent) chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.Recoverer)
	r.Use(RequestIPMiddleware)
	r.Use(goonseshCORSExceptSetup(agent))
	s.mountGoonseshSetup(r, agent)
	s.mountGoonseshSessionRoutes(r, agent, true)
	// GoonseshTV streamed in the house (goonsesh_tv_stream.go): here only, never through the relay.
	s.mountGoonseshTvStream(r, agent)
	return r
}

// goonseshCORSExceptSetup lets goonsesh.com call the session routes and nobody call the setup screen.
// It sits at the router's root, not on a group: chi runs a group's middleware only once a route has
// matched, and a browser's preflight (OPTIONS) matches none — it got 405, so a page on another origin
// never got the library from this machine's own address (only through the relay, whose router has
// CORS at the root).
func goonseshCORSExceptSetup(agent *goonsesh.Agent) func(http.Handler) http.Handler {
	cors := goonseshCORS(agent)
	return func(next http.Handler) http.Handler {
		withCORS := cors(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == goonseshPrefix+"/setup" || strings.HasPrefix(r.URL.Path, goonseshPrefix+"/setup/") {
				next.ServeHTTP(w, r)
				return
			}
			withCORS.ServeHTTP(w, r)
		})
	}
}

// getGoonseshTunnelRoutes answers what arrives through the relay: the session routes and nothing
// else — no pairing page, and never Stash's own router.
func (s *Server) getGoonseshTunnelRoutes(agent *goonsesh.Agent) chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.Recoverer)
	r.Use(goonseshCORS(agent))
	s.mountGoonseshSessionRoutes(r, agent, false)
	return r
}

// mountGoonseshSessionRoutes: each a read the goonsesh UI needs, and each behind the owner's token.
// own: on this server's own address — what deletes files is not offered through the relay.
func (s *Server) mountGoonseshSessionRoutes(r chi.Router, agent *goonsesh.Agent, own bool) {
	repo := s.manager.Repository
	scenes := sceneRoutes{
		routes:            routes{txnManager: repo.TxnManager},
		sceneFinder:       repo.Scene,
		fileGetter:        repo.File,
		captionFinder:     repo.File,
		sceneMarkerFinder: repo.SceneMarker,
		tagFinder:         repo.Tag,
	}
	r.Get(goonseshPrefix+"/identity", goonseshIdentity(agent))
	r.Group(func(r chi.Router) {
		r.Use(goonseshSession(agent))
		r.Get(goonseshPrefix+"/api/status", goonseshStatus(agent, repo, own))
		r.Get(goonseshPrefix+"/api/scenes", goonseshScenes(repo))
		r.Post(goonseshPrefix+"/api/scenes/edit", goonseshScenesEdit(repo))
		r.Get(goonseshPrefix+"/api/history/o", goonseshOLogHandler(repo))
		r.Route(goonseshPrefix+"/scene/{sceneId}", func(r chi.Router) {
			r.Use(scenes.SceneCtx)
			r.Get("/stream", scenes.StreamDirect)
			r.Get("/stream720", goonseshSceneLowRes)
			r.Get("/stream.m3u8", scenes.StreamHLS)
			r.Get("/stream.m3u8/{segment}.ts", scenes.StreamHLSSegment)
			r.Get("/screenshot", scenes.Screenshot)
			r.Get("/thumb", goonseshSceneThumb(repo))
			r.Get("/download", goonseshSceneDownload(scenes))
			r.Get("/clip.mp4", goonseshSceneClip)
		})
		images := imageRoutes{routes: routes{txnManager: repo.TxnManager}, imageFinder: repo.Image, fileGetter: repo.File}
		r.Route(goonseshPrefix+"/api/image/{imageId}", func(r chi.Router) {
			r.Use(images.ImageCtx)
			r.Get("/thumbnail", images.Thumbnail)
			r.Get("/image", images.Image)
		})
		r.Get(goonseshPrefix+"/api/galleries", goonseshAlbums(repo))
		r.Route(goonseshPrefix+"/api/gallery/{galleryId}", func(r chi.Router) {
			r.Get("/", goonseshGalleryHandler(repo))
			r.Post("/credits", goonseshGalleryCredits(repo))
			r.Post("/edit", goonseshGalleryEdit(repo))
			r.Post("/cover", goonseshGalleryCover(repo))
			r.Post("/image/{imageId}/favorite", goonseshPhotoMark(repo, goonseshTagFavorite))
			r.Post("/image/{imageId}/saved", goonseshPhotoMark(repo, goonseshTagSaved))
			r.Post("/image/{imageId}/o", goonseshPhotoO(repo))
			r.Post("/merge", goonseshGalleryMerge(repo))
		})
		r.Get(goonseshPrefix+"/api/names", goonseshNames(repo))
		// Photos on the computer's screen (goonsesh_screen.go): its settings, and for another of the
		// member's computers, this library's photos made to its screen.
		// Changing them only on this computer's own address, never through the relay: what the screen
		// at home shows is not switched from somewhere else.
		r.Get(goonseshPrefix+"/api/screen", goonseshScreenGet)
		if own {
			r.Post(goonseshPrefix+"/api/window", goonseshShowWindowHere)
			r.Post(goonseshPrefix+"/api/screen", goonseshScreenPost)
			r.Post(goonseshPrefix+"/api/screen/next", goonseshScreenNext)
			r.Post(goonseshPrefix+"/api/screen/saver/settings", goonseshScreenOpenSaverSettings)
		}
		r.Get(goonseshPrefix+"/api/screen/names", goonseshScreenNames(repo))
		r.Get(goonseshPrefix+"/api/screen/photo", goonseshScreenPhoto(repo))
		r.Get(goonseshPrefix+"/api/screen/count", goonseshScreenCount(repo))
		r.Get(goonseshPrefix+"/api/tasks", goonseshTasksHandler)
		r.Post(goonseshPrefix+"/api/tasks/scan", goonseshScanNow)
		r.Post(goonseshPrefix+"/api/tasks/clean", goonseshCleanNow)
		r.Post(goonseshPrefix+"/api/tasks/stop", goonseshHomeStop)
		r.Post(goonseshPrefix+"/api/settings", goonseshSettingsHandler)
		mountGoonseshMetadataRoutes(r, repo)
		r.Get(goonseshPrefix+"/api/folders", goonseshFolders)
		r.Post(goonseshPrefix+"/api/folders", goonseshAddFolder)
		r.Post(goonseshPrefix+"/api/folders/delete", goonseshRemoveFolder)
		r.Post(goonseshPrefix+"/api/folders/settings", goonseshFolderSettings)
		// GoonseshTV: only on a server where it is in use (goonsesh_tv_release.go).
		r.Group(func(r chi.Router) {
			r.Use(goonseshTvOnly)
			r.Get(goonseshPrefix+"/api/tv", goonseshTvHandler(repo))
			r.Post(goonseshPrefix+"/api/tv/channels", goonseshTvSaveChannel(repo))
			r.Post(goonseshPrefix+"/api/tv/channels/{channelId}/delete", goonseshTvDeleteChannel(repo))
			// The remote control of the stream on the home network (goonsesh_tv_stream.go).
			r.Get(goonseshPrefix+"/api/tv/stream", goonseshTvStreamStatus)
			r.Post(goonseshPrefix+"/api/tv/stream", goonseshTvPickChannel)
			r.Post(goonseshPrefix+"/api/tv/stream/remote", goonseshTvRemoteCommand)
		})
		r.Get(goonseshPrefix+"/api/entity/{entityType}/{entityId}", goonseshEntityHandler(repo))
		r.Post(goonseshPrefix+"/api/entity/{entityType}/{entityId}/goonsesh", goonseshEntityLink(repo))
		r.Get(goonseshPrefix+"/api/entity/{entityType}/{entityId}/image", goonseshEntityImage(repo))
		r.Post(goonseshPrefix+"/api/entity/{entityType}/{entityId}/edit", goonseshEntityEditHandler(repo))
		r.Post(goonseshPrefix+"/api/entity/{entityType}/{entityId}/merge", goonseshEntityMergeHandler(repo))
		if own {
			r.Post(goonseshPrefix+"/api/entity/{entityType}/{entityId}/delete", goonseshEntityDeleteHandler(repo))
		}
		r.Route(goonseshPrefix+"/api/scene/{sceneId}", func(r chi.Router) {
			r.Use(scenes.SceneCtx)
			r.Get("/", goonseshSceneDetailHandler(repo))
			r.Post("/favorite", goonseshSceneMark(repo, goonseshTagFavorite))
			r.Post("/saved", goonseshSceneMark(repo, goonseshTagSaved))
			r.Post("/o", goonseshSceneO(repo))
			r.Post("/view", goonseshSceneView(repo))
			r.Post("/credits", goonseshSceneCredits(repo))
			r.Post("/edit", goonseshSceneEditHandler(repo))
			r.Post("/cover", goonseshSceneCover(repo))
			r.Post("/push", goonseshScenePush(repo))
			r.Post("/activity", goonseshSceneActivity(repo))
			if own {
				r.Post("/delete", goonseshSceneDelete(repo))
			}
			r.Get("/matches", goonseshSceneMatches)
			r.Get("/matches/{matchKey}/image", goonseshSceneMatchImage)
			r.Post("/match", goonseshSceneMatchApply(repo))
			r.Get("/preview", scenes.Preview)
		})
	})
}

func goonseshCORS(agent *goonsesh.Agent) func(http.Handler) http.Handler {
	allow := cors.Handler(cors.Options{
		AllowOriginFunc:  func(_ *http.Request, origin string) bool { return agent.AllowedOrigin(origin) },
		AllowedMethods:   []string{http.MethodGet, http.MethodPost, http.MethodOptions},
		AllowedHeaders:   []string{"Authorization", "Range", "Content-Type"},
		ExposedHeaders:   []string{"Content-Length", "Content-Range", "Accept-Ranges"},
		AllowCredentials: false,
		MaxAge:           600,
	})
	return func(next http.Handler) http.Handler {
		inner := allow(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// goonsesh.com is a public site asking a machine on a private network; Chrome's
			// private-network preflight wants this said out loud.
			if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Private-Network") == "true" &&
				agent.AllowedOrigin(r.Header.Get("Origin")) {
				w.Header().Set("Access-Control-Allow-Private-Network", "true")
			}
			inner.ServeHTTP(w, r)
		})
	}
}

// goonseshIdentity says which server answers on this address, with no token: goonsesh.com asks before
// it hands one over. An address can belong to another device by now (a new DHCP lease), and another
// app can sit on this port. The id opens nothing.
func goonseshIdentity(agent *goonsesh.Agent) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		writeGoonseshJSON(w, http.StatusOK, map[string]string{"serverId": agent.Status().ServerID})
	}
}

// goonseshSession admits a request carrying a session token for this server and its owner — in the
// Authorization header (fetch, hls.js) or as ?t= (an <img>, which cannot send headers).
func goonseshSession(agent *goonsesh.Agent) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if token == "" || token == r.Header.Get("Authorization") {
				token = r.URL.Query().Get(sessionTokenParam)
			}
			claims, err := agent.Authorize(token)
			if err != nil {
				writeGoonseshJSON(w, http.StatusUnauthorized, map[string]string{"error": err.Error()})
				return
			}
			if !goonseshTokenMay(claims, r) {
				writeGoonseshJSON(w, http.StatusForbidden, map[string]string{"error": "not allowed"})
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// goonseshPeerRoutes: what another of the member's computers asks of this one (goonsesh_screen.go).
var goonseshPeerRoutes = map[string]bool{
	goonseshPrefix + "/api/screen/photo": true,
	goonseshPrefix + "/api/screen/count": true,
	goonseshPrefix + "/api/names":        true,
}

// goonseshTokenMay says whether a valid token is for this request: the member's own (no use) for all
// of them, another computer's only for reading photos for its screen, any other for none.
func goonseshTokenMay(claims *goonsesh.SessionClaims, r *http.Request) bool {
	switch claims.Use {
	case "":
		return true
	case goonsesh.TokenUsePeer:
		return r.Method == http.MethodGet && goonseshPeerRoutes[r.URL.Path]
	}
	return false
}

func writeGoonseshJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	// Encoded before the status goes out: an answer that cannot be written as JSON (an infinite
	// number, Stash #1572) is a 500 that says so, never a 200 with an empty body, which the page
	// can only call "couldn't load".
	encoded, err := json.Marshal(body)
	if err != nil {
		logger.Warnf("[goonsesh] writing response: %v", err)
		w.WriteHeader(http.StatusInternalServerError)
		encoded, _ = json.Marshal(map[string]string{"error": "This answer could not be written: " + err.Error()})
	} else {
		w.WriteHeader(status)
	}
	_, _ = w.Write(append(encoded, '\n'))
}

// goonseshFinite is a number JSON can carry: Stash stores a frame rate or a length it could not
// measure as infinity or NaN (a frame count over a time ffmpeg did not report), and Go's encoder
// refuses both. Unknown is 0, as Stash's own API answers (VideoFile.FrameRateFinite).
func goonseshFinite(value float64) float64 {
	if math.IsInf(value, 0) || math.IsNaN(value) {
		return 0
	}
	return value
}

// goonseshStatus: the server at a glance — for goonsesh.com's "Your computer" page: what the library
// holds, its folders (by name only), when it last looked for new videos and what it is doing now, and
// how much of what it generates by itself is there (goonsesh_tasks.go).
func goonseshStatus(agent *goonsesh.Agent, repo models.Repository, own bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var count int
		var totalDuration, totalSize float64
		if err := txn.WithReadTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
			zero := 0
			result, err := repo.Scene.Query(ctx, models.SceneQueryOptions{
				QueryOptions:  models.QueryOptions{FindFilter: &models.FindFilterType{PerPage: &zero}, Count: true},
				TotalDuration: true,
				TotalSize:     true,
			})
			if err != nil {
				return err
			}
			count, totalDuration, totalSize = result.Count, goonseshFinite(result.TotalDuration), goonseshFinite(result.TotalSize)
			return nil
		}); err != nil {
			writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		st := agent.Status()
		board := goonseshBoard
		mgr := manager.GetInstance()
		var job any
		if current := board.current(mgr); current != nil {
			job = map[string]any{"kind": current.Kind, "description": current.Description, "progress": current.Progress}
		}
		board.mu.Lock()
		last, next, every, auto := board.lastScan, board.nextScan, board.every, board.autoScanning()
		held := append([]goonseshHeldFolder{}, board.held...)
		board.mu.Unlock()
		writeGoonseshJSON(w, http.StatusOK, map[string]any{
			"name":             agent.ServerName(),
			"version":          agent.Version(),
			"serverId":         st.ServerID,
			"sceneCount":       count,
			"scenes":           count,
			"totalSize":        totalSize,
			"totalDuration":    totalDuration,
			"folders":          goonseshFolderNames(config.GetInstance().GetStashPaths().Paths()),
			"lastScanAt":       goonseshTime(last),
			"nextScanAt":       goonseshTime(next),
			"scanEveryMinutes": int(every / time.Minute),
			"autoScan":         auto,
			// GoonseshTV is on here (the app's switch): goonsesh.com shows the way in only then.
			"tv": goonseshTvOn(),
			// GoonseshTV streamed on the home network, and where (goonsesh_tv_stream.go): the guide
			// shows the address to put into a television.
			"tvStream":        goonseshTvStreamOn(),
			"tvStreamUrl":     goonseshTvStreamURL(agent),
			"tvStreamChannel": goonseshBoard.tvStreamChannelID(),
			"job":             job,
			"generated":       goonseshGeneratedCounts(r.Context(), repo),
			// Folders whose missing files wait for the member's word, and what keeps the library from
			// working at all (goonsesh_tasks.go).
			"held":     held,
			"problems": goonseshProblems(manager.GetInstance()),
			// Videos ffmpeg could not read: left alone for a while, named for the member (goonsesh_unreadable.go).
			"unreadable": goonseshUnreadables.list(),
			// A newer Goonsesh Server, when goonsesh.com names one (internal/goonsesh/update.go).
			"update": agent.Update(),
			// The browser asking runs on this computer, which has the app's window: My Library's
			// cloud menu opens it from here (POST /goonsesh/api/window).
			"windowHere": own && goonsesh.CanShowWindow() && requestFromThisComputer(r),
			// What goonsesh.com's computer overview shows of the window's "Right now" and settings:
			// recognising videos and photos for goonsesh (and whether this computer holds it back),
			// and the https certificate (tlscert.go).
			"recognising": map[string]any{
				"shareTags": goonseshShareTagsOn(agent),
				"offered":   agent.FingerprintsOffered(),
				"paused":    goonseshFingerprints.isPaused(),
				"videos":    goonseshFingerprints.counts(count),
				"photos":    goonseshPosted.counts(),
			},
			"https": agent.Certs().Status(),
		})
	}
}

type goonseshRef struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
	// The goonsesh page this name was found to be (goonsesh_entity.go), if any.
	GoonseshID string `json:"goonseshId,omitempty"`
}

type goonseshScene struct {
	ID         int      `json:"id"`
	Title      string   `json:"title"`
	Date       string   `json:"date,omitempty"`
	Duration   float64  `json:"duration"`
	Width      int      `json:"width"`
	Height     int      `json:"height"`
	Size       int64    `json:"size"`
	Format     string   `json:"format"`           // container, e.g. mp4 — the page plays it directly when it can
	VideoCodec string   `json:"videoCodec"`       // and transcodes (HLS) when it cannot
	Rating     int      `json:"rating,omitempty"` // 1–100, 0 = not rated
	Studio     string   `json:"studio,omitempty"`
	Performers []string `json:"performers"`
	URLs       []string `json:"urls"`
	UpdatedAt  string   `json:"updatedAt"` // names the cover's version (a new cover is an update)
	// With ids, so the page can filter by them.
	StudioRef *goonseshRef `json:"studioRef,omitempty"`
	// The studio's parent in Stash (a network over its series): on goonsesh a video of a series
	// has both as its studios.
	ParentStudioRef *goonseshRef  `json:"parentStudioRef,omitempty"`
	Cast            []goonseshRef `json:"cast"`
	Tags            []goonseshRef `json:"tags"`
	// The member's own marks (like, save, cum) — what Sesh Mode's and the Gooncave's buttons show.
	Favorite bool `json:"favorite"`
	Saved    bool `json:"saved"`
	OCount   int  `json:"oCount"`
	// A smaller copy of it is there to be played (goonsesh_lowres.go): /scene/{id}/stream720.
	LowRes bool `json:"lowRes,omitempty"`
}

// The orders the library offers, by the names the page uses.
var goonseshSceneSorts = map[string]struct {
	column    string
	direction models.SortDirectionEnum
}{
	"added":    {"created_at", models.SortDirectionEnumDesc},
	"released": {"date", models.SortDirectionEnumDesc},
	"longest":  {"duration", models.SortDirectionEnumDesc},
	"shortest": {"duration", models.SortDirectionEnumAsc},
	"title":    {"title", models.SortDirectionEnumAsc},
	"rating":   {"rating", models.SortDirectionEnumDesc},
	"biggest":  {"filesize", models.SortDirectionEnumDesc},
	// What a library on a computer knows beyond the cloud's: its history and where its files are.
	"played":  {"last_played_at", models.SortDirectionEnumDesc},
	"plays":   {"play_count", models.SortDirectionEnumDesc},
	"cums":    {"o_counter", models.SortDirectionEnumDesc},
	"updated": {"updated_at", models.SortDirectionEnumDesc},
	"path":    {"path", models.SortDirectionEnumAsc},
}

// goonseshSceneGaps: "show only what still needs something" — the filter's flags and the field
// Stash calls missing.
var goonseshSceneGaps = []struct{ flag, missing string }{
	{"noperformer", "performers"},
	{"nostudio", "studio"},
	{"notag", "tags"},
	{"nolink", "url"},
	{"unknown", "stash_id"}, // no metadata database knows it
	{"nodate", "date"},
}

// goonseshQualityFloor: the minimum qualities the filter offers, in Stash's resolution criterion —
// "above the top of the rung below", on the picture's short side, like goonsesh's own rungs.
var goonseshQualityFloor = map[int]models.ResolutionEnum{
	360:  models.ResolutionEnumLow,
	480:  models.ResolutionEnumR360p,
	720:  models.ResolutionEnumWebHd,
	1080: models.ResolutionEnumStandardHd,
	1440: models.ResolutionEnumFullHd,
	2160: models.ResolutionEnumVrHd,
}

// goonseshQualityCeiling: the maximum qualities (?quality_max=, member feedback 2026-12-08: nothing
// above 4K in the Gooncave) — "below the bottom of the next one up", the floor's rungs mirrored.
var goonseshQualityCeiling = map[int]models.ResolutionEnum{
	360:  models.ResolutionEnumStandard, // < 480
	480:  models.ResolutionEnumWebHd,    // < 540
	720:  models.ResolutionEnumFullHd,   // < 1080
	1080: models.ResolutionEnumQuadHd,   // < 1440
	1440: models.ResolutionEnumVrHd,     // < 1920
	2160: models.ResolutionEnumFiveK,    // < 2560
}

// goonseshIDs reads a repeated id parameter (?performer=3&performer=9, or 3,9): positive ids only.
func goonseshIDs(values []string) []string {
	out := []string{}
	for _, value := range values {
		for _, part := range strings.Split(value, ",") {
			if id, err := strconv.Atoi(strings.TrimSpace(part)); err == nil && id > 0 {
				out = append(out, strconv.Itoa(id))
			}
		}
	}
	return out
}

// goonseshSceneQuery reads page, per_page, q (or match: goonseshScenes), sort (+ seed for "random") and the filter: performer,
// studio and tag (each repeatable — any of them; across them, all), quality (a minimum rung),
// cum=1 (O-counter above zero), gallery=1, rating (a minimum, 1–100). liked=1 / saved=1 need the
// library's marker tags and are added by goonseshScenes. For tidying up: unorganized=1, unwatched=1
// and what a video still lacks (goonseshSceneGaps: noperformer, nostudio, notag, nolink, unknown,
// nodate — each =1, all of them together).
func goonseshSceneQuery(r *http.Request) (models.SceneQueryOptions, int, int) {
	return goonseshSceneQueryFrom(r.URL.Query())
}

// goonseshSceneQueryFrom is goonseshSceneQuery for a filter that is not a request's: a GoonseshTV
// channel's, kept as the same query string (goonsesh_tv.go).
func goonseshSceneQueryFrom(query url.Values) (models.SceneQueryOptions, int, int) {
	page, _ := strconv.Atoi(query.Get("page"))
	if page < 1 {
		page = 1
	}
	perPage, _ := strconv.Atoi(query.Get("per_page"))
	if perPage < 1 || perPage > 100 {
		perPage = 20
	}
	order, ok := goonseshSceneSorts[query.Get("sort")]
	if !ok {
		order = goonseshSceneSorts["added"]
	}
	column, direction := order.column, order.direction
	if query.Get("sort") == "random" {
		// The same seed on every page, so paging through a shuffle shows each scene once.
		seed, err := strconv.ParseUint(query.Get("seed"), 10, 32)
		if err != nil {
			seed = 1
		}
		column = "random_" + strconv.FormatUint(seed, 10)
	}
	filter := &models.FindFilterType{Page: &page, PerPage: &perPage, Sort: &column, Direction: &direction}
	if q := strings.TrimSpace(query.Get("q")); q != "" {
		filter.Q = &q
	}
	// Only scenes with a video. A Stash scene can be metadata alone (member feedback 2026-12-08: kept
	// for a gallery's sake, and the players stalled on it); My Library has nothing to show of one.
	sceneFilter := &models.SceneFilterType{
		FileCount: &models.IntCriterionInput{Value: 0, Modifier: models.CriterionModifierGreaterThan},
	}
	if ids := goonseshIDs(query["performer"]); len(ids) > 0 {
		sceneFilter.Performers = &models.MultiCriterionInput{Value: ids, Modifier: models.CriterionModifierIncludes}
	}
	if ids := goonseshIDs(query["studio"]); len(ids) > 0 {
		sceneFilter.Studios = goonseshStudios(ids)
	}
	if ids := goonseshIDs(query["tag"]); len(ids) > 0 {
		sceneFilter.Tags = &models.HierarchicalMultiCriterionInput{Value: ids, Modifier: models.CriterionModifierIncludes}
	}
	if rung, _ := strconv.Atoi(query.Get("quality")); goonseshQualityFloor[rung] != "" {
		sceneFilter.Resolution = &models.ResolutionCriterionInput{Value: goonseshQualityFloor[rung], Modifier: models.CriterionModifierGreaterThan}
	}
	if query.Get("cum") == "1" {
		sceneFilter.OCounter = &models.IntCriterionInput{Value: 0, Modifier: models.CriterionModifierGreaterThan}
	}
	if query.Get("gallery") == "1" {
		sceneFilter.Galleries = &models.MultiCriterionInput{Modifier: models.CriterionModifierNotNull}
	}
	if rating, _ := strconv.Atoi(query.Get("rating")); rating > 0 && rating <= 100 {
		sceneFilter.Rating100 = &models.IntCriterionInput{Value: rating - 1, Modifier: models.CriterionModifierGreaterThan}
	}
	if query.Get("unorganized") == "1" {
		no := false
		sceneFilter.Organized = &no
	}
	if query.Get("unwatched") == "1" {
		sceneFilter.PlayCount = &models.IntCriterionInput{Value: 0, Modifier: models.CriterionModifierEquals}
	}
	// A filter names one missing field; several are several filters, each inside the one before.
	inner := sceneFilter
	for _, gap := range goonseshSceneGaps {
		if query.Get(gap.flag) != "1" {
			continue
		}
		missing := gap.missing
		if inner.IsMissing != nil {
			inner.And = &models.SceneFilterType{}
			inner = inner.And
		}
		inner.IsMissing = &missing
	}
	// The ceiling: a level of its own (the floor already has the Resolution field).
	if rung, _ := strconv.Atoi(query.Get("quality_max")); goonseshQualityCeiling[rung] != "" {
		inner.And = &models.SceneFilterType{
			Resolution: &models.ResolutionCriterionInput{Value: goonseshQualityCeiling[rung], Modifier: models.CriterionModifierLessThan},
		}
	}
	return models.SceneQueryOptions{
		QueryOptions:  models.QueryOptions{FindFilter: filter, Count: true},
		SceneFilter:   sceneFilter,
		TotalDuration: true,
		TotalSize:     true,
	}, page, perPage
}

// goonseshApplyMarks narrows a scene query to the member's marks: favourites and saved scenes are
// the library's marker tags (?liked=1, ?saved=1; ?only= is the older spelling of one of them).
// Stash joins every tag criterion under ONE alias, so a second "includes" (nested under And or not)
// is silently dropped. The marks are therefore one criterion — all of them — and the member's own
// tag picks, when there are any too, are written as "not none of them" (Not + Excludes), which
// Stash joins under an alias of its own.
func goonseshApplyMarks(ctx context.Context, repo models.Repository, query url.Values, options *models.SceneQueryOptions) error {
	marks := []string{query.Get("only")}
	if query.Get("liked") == "1" {
		marks = append(marks, "favorite")
	}
	if query.Get("saved") == "1" {
		marks = append(marks, "saved")
	}
	markIDs := []string{}
	for _, mark := range marks {
		marked, err := goonseshMarkFilter(ctx, repo, mark)
		if err != nil {
			return err
		}
		if marked != nil {
			markIDs = append(markIDs, marked.Value...)
		}
	}
	if len(markIDs) > 0 {
		picked := options.SceneFilter.Tags
		options.SceneFilter.Tags = &models.HierarchicalMultiCriterionInput{Value: markIDs, Modifier: models.CriterionModifierIncludesAll}
		if picked != nil {
			// At the end of the filters the gaps nested (goonseshSceneQueryFrom): a filter takes
			// one of And and Not, not both.
			last := options.SceneFilter
			for last.And != nil {
				last = last.And
			}
			last.Not = &models.SceneFilterType{Tags: &models.HierarchicalMultiCriterionInput{
				Value: picked.Value, Modifier: models.CriterionModifierExcludes,
			}}
		}
	}
	return nil
}

// goonseshScenes is one page of the library: what a grid of cards needs and no file paths — the
// browser addresses a scene by id only. The totals describe everything the filter matches.
//
// Two more answers for the page that shows this library and the cloud as one grid (goonsesh_keys.go):
// ?keys=1&limit=N — the view's first N scenes as {id, k} only; ?ids=3,9 — the cards of just those.
func goonseshScenes(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if ids := r.URL.Query()["ids"]; len(ids) > 0 {
			var out []goonseshScene
			err := txn.WithReadTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
				var err error
				out, err = goonseshScenesByID(ctx, repo, ids)
				return err
			})
			if err != nil {
				writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
			writeGoonseshJSON(w, http.StatusOK, map[string]any{"scenes": out})
			return
		}
		options, page, perPage := goonseshSceneQuery(r)
		keysOnly := r.URL.Query().Get("keys") == "1"
		sort := r.URL.Query().Get("sort")
		if _, known := goonseshSceneSorts[sort]; !known && sort != "random" {
			sort = "added"
		}
		if keysOnly {
			first, limit := 1, goonseshKeyLimit(r.URL.Query().Get("limit"))
			options.FindFilter.Page, options.FindFilter.PerPage = &first, &limit
		}
		var out []goonseshScene
		var keys []goonseshKey
		var total int
		var totalDuration, totalSize float64
		err := txn.WithReadTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
			query := r.URL.Query()
			// A picker's free text (goonsesh_match.go): the names in it as filters, the rest in the
			// titles — or, when that finds nothing, the whole text in the titles.
			if text := strings.TrimSpace(query.Get("match")); text != "" {
				options.FindFilter.Q = &text
				if m := goonseshMatchText(ctx, repo, text); m.named() {
					if goonseshSceneCount(ctx, repo, m.sceneFilter(), m.restQ()) > 0 {
						options.SceneFilter = m.sceneFilter()
						options.FindFilter.Q = m.restQ()
					}
				}
			}
			if err := goonseshApplyMarks(ctx, repo, query, &options); err != nil {
				return err
			}
			result, err := repo.Scene.Query(ctx, options)
			if err != nil {
				return err
			}
			total, totalDuration, totalSize = result.Count, goonseshFinite(result.TotalDuration), goonseshFinite(result.TotalSize)
			found, err := result.Resolve(ctx)
			if err != nil {
				return err
			}
			if keysOnly {
				keys = goonseshKeysFor(ctx, repo, sort, found)
				return nil
			}
			for _, scene := range found {
				out = append(out, goonseshSceneFor(ctx, repo, scene))
			}
			return nil
		})
		if err != nil {
			writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if keysOnly {
			if keys == nil {
				keys = []goonseshKey{}
			}
			writeGoonseshJSON(w, http.StatusOK, map[string]any{
				"keys": keys, "total": total, "totalDuration": totalDuration, "totalSize": totalSize,
			})
			return
		}
		if out == nil {
			out = []goonseshScene{}
		}
		writeGoonseshJSON(w, http.StatusOK, map[string]any{
			"scenes": out, "total": total, "page": page, "perPage": perPage,
			"totalDuration": totalDuration, "totalSize": totalSize,
		})
	}
}

func goonseshSceneFor(ctx context.Context, repo models.Repository, scene *models.Scene) goonseshScene {
	item := goonseshScene{ID: scene.ID, Title: scene.Title, Performers: []string{}, URLs: []string{}, Cast: []goonseshRef{}, Tags: []goonseshRef{}, UpdatedAt: scene.UpdatedAt.Format(time.RFC3339)}
	if scene.Date != nil {
		item.Date = scene.Date.String()
	}
	if scene.Rating != nil {
		item.Rating = *scene.Rating
	}
	if err := scene.LoadPrimaryFile(ctx, repo.File); err == nil {
		if f := scene.Files.Primary(); f != nil {
			item.LowRes = goonseshLowRes.has(scene.GetHash(config.GetInstance().GetVideoFileNamingAlgorithm()))
			item.Duration, item.Width, item.Height = goonseshFinite(f.Duration), f.Width, f.Height
			item.Format, item.VideoCodec, item.Size = f.Format, f.VideoCodec, f.Size
			if item.Title == "" {
				// No title yet: the file's name, without the ".mp4".
				item.Title = strings.TrimSuffix(f.Basename, filepath.Ext(f.Basename))
			}
		}
	}
	if item.Title == "" {
		item.Title = scene.GetTitle()
	}
	if scene.StudioID != nil {
		if studio, err := repo.Studio.Find(ctx, *scene.StudioID); err == nil && studio != nil {
			item.Studio = studio.Name
			_ = studio.LoadStashIDs(ctx, repo.Studio)
			item.StudioRef = &goonseshRef{ID: studio.ID, Name: studio.Name, GoonseshID: goonseshIDOf(studio.StashIDs.List())}
			if parent := goonseshParentStudio(ctx, repo, studio); parent != nil {
				_ = parent.LoadStashIDs(ctx, repo.Studio)
				item.ParentStudioRef = &goonseshRef{ID: parent.ID, Name: parent.Name, GoonseshID: goonseshIDOf(parent.StashIDs.List())}
			}
		}
	}
	if err := scene.LoadPerformerIDs(ctx, repo.Scene); err == nil && len(scene.PerformerIDs.List()) > 0 {
		if performers, err := repo.Performer.FindMany(ctx, scene.PerformerIDs.List()); err == nil {
			for _, p := range performers {
				if p != nil {
					item.Performers = append(item.Performers, p.Name)
					_ = p.LoadStashIDs(ctx, repo.Performer)
					item.Cast = append(item.Cast, goonseshRef{ID: p.ID, Name: p.Name, GoonseshID: goonseshIDOf(p.StashIDs.List())})
				}
			}
		}
	}
	if err := scene.LoadTagIDs(ctx, repo.Scene); err == nil && len(scene.TagIDs.List()) > 0 {
		if tags, err := repo.Tag.FindMany(ctx, scene.TagIDs.List()); err == nil {
			for _, t := range tags {
				if t == nil {
					continue
				}
				switch {
				case t.Name == goonseshTagFavorite:
					item.Favorite = true
				case t.Name == goonseshTagSaved:
					item.Saved = true
				case !isGoonseshMarkTag(t.Name):
					_ = t.LoadStashIDs(ctx, repo.Tag)
					item.Tags = append(item.Tags, goonseshRef{ID: t.ID, Name: t.Name, GoonseshID: goonseshIDOf(t.StashIDs.List())})
				}
			}
		}
	}
	if err := scene.LoadURLs(ctx, repo.Scene); err == nil {
		item.URLs = append(item.URLs, scene.URLs.List()...)
	}
	if n, err := repo.Scene.GetOCount(ctx, scene.ID); err == nil {
		item.OCount = n
	}
	return item
}

// tellWhereSetupIs: a server without a window (the Linux server package, a NAS, a service) has no
// screen to show its setup on, so its log says where it is while it is not signed in. A tester on
// Linux (2026-12-04) needed several tries to find it.
func tellWhereSetupIs(agent *goonsesh.Agent) {
	if goonsesh.SetupOnThisComputerOnly() {
		return
	}
	go func() {
		time.Sleep(3 * time.Second) // the server listens by then
		if agent.Paired() && !config.GetInstance().IsNewSystem() {
			return
		}
		logger.Infof("Set up Goonsesh Server and sign in with goonsesh: open %s in a browser on this network", agent.SetupURL())
	}()
}
