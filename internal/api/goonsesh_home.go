package api

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/stashapp/stash/internal/goonsesh"
	"github.com/stashapp/stash/internal/manager"
	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/pkg/logger"
)

// The app window after setup (2026-11-30): what this server is doing, and what the menu-bar icon
// could already do, in the window itself — scan now, look for a newer version (with an answer),
// start at login, automatic scans, whether videos are hashed for goonsesh. Everything here is this
// computer's own: the window never shows goonsesh.com, and nothing here signs anybody in.

// goonseshHome is what the window's home and settings screens show, added to the setup state.
func goonseshHome(agent *goonsesh.Agent, mgr *manager.Manager, scenes int) map[string]any {
	board := goonseshBoard
	board.mu.Lock()
	last, next, every, auto, covers, tv, tvStream := board.lastScan, board.nextScan, board.every, board.autoScanning(), board.autoCovers, board.tv, board.tvStream
	stoppedAt, running, broughtOver := board.stoppedAt, board.running, board.broughtOver
	held := append([]goonseshHeldFolder{}, board.held...)
	board.mu.Unlock()
	out := map[string]any{
		"folders":          len(config.GetInstance().GetStashPaths().Paths()),
		"lastScanAt":       goonseshTime(last),
		"nextScanAt":       goonseshTime(next),
		"scanEveryMinutes": int(every / time.Minute),
		"autoScan":         auto,
		"autoCovers":       covers,
		"tv":               tv,
		// GoonseshTV on the home network: the switch, the address the devices there open, and the
		// channel it plays, picked here or on goonsesh.com.
		"tvStream":        tvStream,
		"tvStreamUrl":     goonseshTvStreamURL(agent),
		"tvStreamChannel": goonseshBoard.tvStreamChannelID(),
		"tvChannels":      goonseshTvChannelNames(),
		// Smaller copies for the Gooncave: the switch, how many there are and what they take.
		"lowRes": goonseshLowRes.status(),
		// Stopped in this window: said until the next run starts.
		"stoppedAt": goonseshTime(stoppedAt),
		"working":   running || goonseshSetupWork.stoppable(),
		// Just brought over, and its first look for new files still runs.
		"broughtOver": broughtOver,
		"problems":    goonseshProblems(mgr),
		// What needs the member's look (it was on goonsesh.com's computer page until 2026-12-08):
		// folders with files that can't be found, and videos ffmpeg could not read.
		"held":       held,
		"unreadable": goonseshUnreadables.list(),
		// Hashing for goonsesh: what goonsesh asks for (the switch on goonsesh.com's computer page),
		// whether this computer holds it back, and how far it is.
		// The https certificate (tlscert.go): nil while goonsesh has not given this computer names.
		"https":              agent.Certs().Status(),
		"fingerprintsWanted": agent.SharesFingerprints(),
		"fingerprintsPaused": goonseshFingerprints.isPaused(),
		"fingerprints":       goonseshFingerprints.counts(scenes),
		// The same for the photos (goonsesh_posted_photos.go): hashed here, compared here.
		"photoHashes": goonseshPosted.counts(),
		// "Share tags with the community", switched in this app (sharetags.go): the member's choice,
		// else what goonsesh holds; and whether it is open to the member at all.
		"shareTags":        goonseshShareTagsOn(agent),
		"shareTagsOffered": agent.FingerprintsOffered(),
		"canSelfUpdate":    goonsesh.CanSelfUpdate(),
		// Set up to use another computer's library: that computer's name (goonsesh_screen.go).
		"libraryOf": goonseshScreenLibraryOf(),
	}
	if enabled, ok := goonsesh.StartsAtLogin(); ok {
		out["startAtLogin"] = enabled
	}
	return out
}

// goonseshHomeScan: POST /goonsesh/setup/scan — look for new videos now.
func goonseshHomeScan(w http.ResponseWriter, r *http.Request) {
	goonseshUnreadables.forgetAll()
	started := goonseshBoard.startPipeline(manager.GetInstance())
	writeGoonseshJSON(w, http.StatusOK, map[string]bool{"started": started})
}

// goonseshHomeUpdate: POST /goonsesh/setup/update {"install": bool} — reads goonsesh.com's file
// now and says what it found; with install, has the app install the newer version at once.
func goonseshHomeUpdate(agent *goonsesh.Agent) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Install bool `json:"install"`
		}
		_ = readGoonseshBody(r, &in)
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		update, reached := agent.CheckUpdateNow(ctx)
		out := map[string]any{"version": agent.Version(), "update": update, "reached": reached, "canInstall": goonsesh.CanSelfUpdate()}
		if update != nil && in.Install {
			out["installing"] = goonsesh.InstallUpdateNow()
		}
		writeGoonseshJSON(w, http.StatusOK, out)
	}
}

// goonseshHomeStop: POST /goonsesh/setup/stop — stop what the library is doing (scan, preparing
// videos, looking them up, clean-up). "Scan now" starts it again.
func goonseshHomeStop(w http.ResponseWriter, r *http.Request) {
	mgr := manager.GetInstance()
	// What the setup does in the background: bringing a library over, its covers and previews.
	stopped := goonseshSetupWork.stop()
	stopped = goonseshBoard.stop(mgr) || stopped
	writeGoonseshJSON(w, http.StatusOK, map[string]bool{"stopped": stopped})
}

// goonseshHomeSettings: POST /goonsesh/setup/settings — any of the window's switches.
func goonseshHomeSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		AutoScan           *bool   `json:"autoScan"`
		FingerprintsPaused *bool   `json:"fingerprintsPaused"`
		ShareTags          *bool   `json:"shareTags"`
		AutoCovers         *bool   `json:"autoCovers"`
		TV                 *bool   `json:"tv"`
		TVStream           *bool   `json:"tvStream"`
		TVStreamChannel    *string `json:"tvStreamChannel"`
		StartAtLogin       *bool   `json:"startAtLogin"`
		LowRes             *bool   `json:"lowRes"`
	}
	if err := readGoonseshBody(r, &in); err != nil {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	fail := func(err error) {
		logger.Warnf("[goonsesh] setting not saved: %v", err)
		writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": "Couldn't save the setting."})
	}
	if in.AutoScan != nil {
		if err := goonseshBoard.setAutoScan(*in.AutoScan); err != nil {
			fail(err)
			return
		}
	}
	if in.FingerprintsPaused != nil {
		if err := goonseshFingerprints.setPaused(*in.FingerprintsPaused); err != nil {
			fail(err)
			return
		}
	}
	if in.AutoCovers != nil {
		if err := goonseshBoard.setAutoCovers(*in.AutoCovers); err != nil {
			fail(err)
			return
		}
	}
	if in.TV != nil {
		if err := goonseshBoard.setTV(*in.TV); err != nil {
			fail(err)
			return
		}
	}
	if in.TVStream != nil {
		if err := goonseshBoard.setTVStream(*in.TVStream); err != nil {
			fail(err)
			return
		}
	}
	if in.TVStreamChannel != nil {
		if err := goonseshTvSetStreamChannel(*in.TVStreamChannel); err != nil {
			fail(err)
			return
		}
	}
	// Off (the stream, or GoonseshTV itself): what plays for the house stops now.
	if !goonseshTvStreamOn() {
		goonseshTvHouse.stop()
	}
	if in.ShareTags != nil {
		agent := goonsesh.Current()
		if agent == nil {
			fail(errors.New("not running"))
			return
		}
		if err := agent.SetShareTags(*in.ShareTags); err != nil {
			fail(err)
			return
		}
		// On again: whatever was held back on this computer goes too.
		if *in.ShareTags {
			if err := goonseshFingerprints.setPaused(false); err != nil {
				fail(err)
				return
			}
		}
	}
	if in.LowRes != nil {
		if err := setGoonseshLowRes(*in.LowRes); err != nil {
			fail(err)
			return
		}
	}
	if in.StartAtLogin != nil {
		if err := goonsesh.SetStartAtLogin(*in.StartAtLogin); err != nil {
			fail(err)
			return
		}
	}
	writeGoonseshJSON(w, http.StatusOK, map[string]bool{"saved": true})
}

// ---- hashing held back on this computer ----

// A file beside the settings: there, this computer hashes nothing and sends nothing, whatever
// goonsesh asks for. What goonsesh already has stays there until the switch on goonsesh.com's
// computer page is turned off (that is what deletes it); the hashes kept here stay too.
const goonseshFingerprintsPausedFile = "goonsesh-fingerprints-paused"

func (f *goonseshFingerprinter) pausedPath() string {
	if f.agent == nil {
		return ""
	}
	return f.agent.DataDir() + string(os.PathSeparator) + goonseshFingerprintsPausedFile
}

func (f *goonseshFingerprinter) isPaused() bool {
	f.mu.Lock()
	path := f.pausedPath()
	f.mu.Unlock()
	if path == "" {
		return false
	}
	_, err := os.Stat(path)
	return err == nil
}

func (f *goonseshFingerprinter) setPaused(paused bool) error {
	f.mu.Lock()
	path := f.pausedPath()
	f.mu.Unlock()
	if path == "" {
		return nil
	}
	if paused {
		if err := os.WriteFile(path, []byte("1\n"), 0o600); err != nil {
			return err
		}
		f.mu.Lock()
		if f.cancelRound != nil {
			f.cancelRound()
		}
		f.mu.Unlock()
		return nil
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	go f.kick()
	return nil
}

// ---- the account and the library, from the window (2026-12-01) ----

// goonseshAppOnly lets a request through only from the desktop app's own window on this computer,
// once the server is set up: folders and the account are not changed by whoever is on the network
// (a server without a window answers its setup screen on the home network).
func goonseshAppOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !goonseshMayManage(r) || config.GetInstance().IsNewSystem() {
			writeGoonseshJSON(w, http.StatusForbidden, map[string]string{"error": "Only in Goonsesh Server's window on this computer."})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// goonseshMayManage: this request may change the library and the account. The app's window on its
// own computer may. A server without a window has no such place, so there it is done in Stash's own
// settings, behind Stash's own password, unless whoever runs it opens these controls to the home
// network with GOONSESH_LAN_SETTINGS=1 (anyone there can then change the library).
func goonseshMayManage(r *http.Request) bool {
	if goonsesh.SetupOnThisComputerOnly() {
		return requestIsLoopback(r)
	}
	return os.Getenv("GOONSESH_LAN_SETTINGS") == "1"
}

// goonseshHomeDisconnect: POST /goonsesh/setup/disconnect — this computer leaves the member's account.
func goonseshHomeDisconnect(agent *goonsesh.Agent) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		if err := agent.Disconnect(ctx); err != nil {
			logger.Warnf("[goonsesh] disconnect: %v", err)
			writeGoonseshJSON(w, http.StatusBadGateway, map[string]string{"error": "Couldn't reach goonsesh. Try again in a moment."})
			return
		}
		writeGoonseshJSON(w, http.StatusOK, map[string]bool{"disconnected": true})
	}
}

// goonseshHomeUseLibraryOf: POST /goonsesh/setup/library {"libraryOf": id} — this computer keeps no
// library of its own any more and uses that computer's: its folders leave the library (nothing on the
// disk is touched, and what it knew about the videos stays in its database), nothing is scanned here,
// and its screen shows that computer's photos. Adding a folder again makes it a library again.
func goonseshHomeUseLibraryOf(agent *goonsesh.Agent) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			LibraryOf string `json:"libraryOf"`
		}
		if err := readGoonseshBody(r, &in); err != nil || strings.TrimSpace(in.LibraryOf) == "" {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
			return
		}
		peer, ok := agent.Peer(in.LibraryOf)
		if !ok || !peer.Library {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "That computer isn't connected to your account."})
			return
		}
		mgr := manager.GetInstance()
		goonseshBoard.stop(mgr)
		cfg := config.GetInstance()
		cfg.SetInterface(config.Stash, []*config.StashConfig{})
		if err := cfg.Write(); err != nil {
			writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": "Couldn't save the library folders."})
			return
		}
		goonseshTvHouse.stop() // GoonseshTV plays from that computer now (goonseshTvOn)
		source := in.LibraryOf
		if err := goonseshScreen.apply(goonseshScreenInput{Source: &source}); err != nil {
			logger.Warnf("[goonsesh] library of %s: %v", peer.Name, err)
		}
		agent.BeatNow() // goonsesh learns at once that this computer keeps no library
		logger.Infof("[goonsesh] this computer now uses the library of %s", peer.Name)
		writeGoonseshJSON(w, http.StatusOK, map[string]any{"libraryOf": peer.Name})
	}
}

// goonseshShareTagsOn: the switch's position. The member's choice in this app; before one, what
// goonsesh asks for.
func goonseshShareTagsOn(agent *goonsesh.Agent) bool {
	if on, chosen := agent.ShareTagsChoice(); chosen {
		return on
	}
	return agent.SharesFingerprints()
}
