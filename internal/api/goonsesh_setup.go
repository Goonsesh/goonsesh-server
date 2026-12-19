package api

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/http"
	neturl "net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/stashapp/stash/internal/desktop"
	"github.com/stashapp/stash/internal/goonsesh"
	"github.com/stashapp/stash/internal/goonsesh/setupui"
	"github.com/stashapp/stash/internal/manager"
	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/pkg/job"
	"github.com/stashapp/stash/pkg/logger"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

// The setup screen: what a member sees the first time Goonsesh Server starts. Sign in with goonsesh
// (the only way — no codes), then either bring an existing Stash library over or pick folders, and
// the server sets itself up, migrates and scans. It replaces Stash's own setup wizard: while the
// system is new, "/" leads here.
//
// Never through the relay. The app (window and tray) shows it on its own computer only: whoever
// reaches the screen while the server is not signed in can sign it in to their own account, so
// another device on the same network — a shared flat, a hotel — must not get it. A server without a
// window (--headless: NAS, Docker) has no screen of its own, so there the local network is let in.
// Writes also need a same-origin JSON request with the X-Goonsesh-Setup header, so a web page the
// member happens to have open cannot drive it, and the Host must be this machine (no DNS rebinding).

const (
	goonseshSetupPath    = goonseshPrefix + "/setup"
	goonseshDatabaseName = "goonsesh-server.sqlite"
)

func (s *Server) mountGoonseshSetup(r chi.Router, agent *goonsesh.Agent) {
	r.Group(func(r chi.Router) {
		r.Use(goonseshLocalOnly)
		r.Use(goonseshSetupOnThisComputer)
		r.Get(goonseshSetupPath, serveSetupAsset("index.html", "text/html; charset=utf-8"))
		r.Get(goonseshSetupPath+"/setup.css", serveSetupAsset("setup.css", "text/css; charset=utf-8"))
		r.Get(goonseshSetupPath+"/setup.js", serveSetupAsset("setup.js", "text/javascript; charset=utf-8"))
		r.Get(goonseshSetupPath+"/logo.png", serveSetupAsset("logo.png", "image/png"))
		r.Get(goonseshSetupPath+"/icon.png", serveSetupAsset("icon.png", "image/png"))
		r.Get(goonseshSetupPath+"/state", s.goonseshSetupState(agent))
		r.Get(goonseshSetupPath+"/folders", goonseshSetupFolders)
		r.With(goonseshSetupWrite).Post(goonseshSetupPath+"/stash", goonseshSetupLocateStash)
		r.With(goonseshSetupWrite).Post(goonseshSetupPath+"/stash/folder", goonseshSetupCheckFolder)
		r.With(goonseshSetupWrite).Post(goonseshSetupPath+"/pick", goonseshSetupPick)
		r.With(goonseshSetupWrite).Post(goonseshSetupPath+"/finish", s.goonseshSetupFinish(agent))
		r.With(goonseshSetupWrite).Post(goonseshSetupPath+"/open", goonseshSetupOpen(agent))
		r.With(goonseshSetupWrite).Post(goonseshSetupPath+"/scan", goonseshHomeScan)
		r.With(goonseshSetupWrite).Post(goonseshSetupPath+"/stop", goonseshHomeStop)
		// The account and the library from the window, on this computer only (goonsesh_home.go).
		r.With(goonseshAppOnly, goonseshSetupWrite).Post(goonseshSetupPath+"/disconnect", goonseshHomeDisconnect(agent))
		r.With(goonseshAppOnly).Get(goonseshSetupPath+"/libfolders", goonseshFolders)
		r.With(goonseshAppOnly, goonseshSetupWrite).Post(goonseshSetupPath+"/libfolders", goonseshAddFolder)
		r.With(goonseshAppOnly, goonseshSetupWrite).Post(goonseshSetupPath+"/libfolders/delete", goonseshRemoveFolder)
		r.With(goonseshAppOnly, goonseshSetupWrite).Post(goonseshSetupPath+"/library", goonseshHomeUseLibraryOf(agent))
		r.With(goonseshAppOnly, goonseshSetupWrite).Post(goonseshSetupPath+"/libfolders/settings", goonseshFolderSettings)
		r.With(goonseshAppOnly, goonseshSetupWrite).Post(goonseshSetupPath+"/libfolders/scan", goonseshScanNow)
		// "They're gone": forget a folder's missing files (home screen).
		r.With(goonseshAppOnly, goonseshSetupWrite).Post(goonseshSetupPath+"/libfolders/clean", goonseshCleanNow)
		// The window's "Metadata" (the computer's settings are in its app, no longer on
		// goonsesh.com's computer page): the same handlers as /goonsesh/api/metadata.
		r.With(goonseshAppOnly).Get(goonseshSetupPath+"/metadata", goonseshMetadataHandler(s.manager.Repository))
		r.With(goonseshAppOnly, goonseshSetupWrite).Post(goonseshSetupPath+"/metadata/sources", goonseshMetadataAddSource)
		r.With(goonseshAppOnly, goonseshSetupWrite).Post(goonseshSetupPath+"/metadata/sources/delete", goonseshMetadataRemoveSource)
		r.With(goonseshAppOnly, goonseshSetupWrite).Post(goonseshSetupPath+"/metadata/settings", goonseshMetadataSettings)
		r.With(goonseshAppOnly, goonseshSetupWrite).Post(goonseshSetupPath+"/metadata/lookup", goonseshLookupNow)
		r.With(goonseshSetupWrite).Post(goonseshSetupPath+"/update", goonseshHomeUpdate(agent))
		r.With(goonseshSetupWrite).Post(goonseshSetupPath+"/settings", goonseshHomeSettings)
		// Where the files are, chosen at setup and moved later (goonsesh_storage.go).
		r.Get(goonseshSetupPath+"/storage", goonseshStorageGet)
		r.With(goonseshSetupWrite).Post(goonseshSetupPath+"/storage/check", goonseshStorageCheckBeforeSetup)
		r.With(goonseshAppOnly, goonseshSetupWrite).Post(goonseshSetupPath+"/storage", goonseshStorageMove)
		// The window's "Screen" settings: the same as goonsesh.com's computer page (goonsesh_screen.go).
		r.Get(goonseshSetupPath+"/screen", goonseshScreenGet)
		r.Get(goonseshSetupPath+"/screen/names", goonseshScreenNames(s.manager.Repository))
		r.With(goonseshSetupWrite).Post(goonseshSetupPath+"/screen", goonseshScreenPost)
		r.With(goonseshSetupWrite).Post(goonseshSetupPath+"/screen/next", goonseshScreenNext)
		r.With(goonseshSetupWrite).Post(goonseshSetupPath+"/screen/saver/settings", goonseshScreenOpenSaverSettings)
		r.With(goonseshSetupWrite).Post(goonseshSetupPath+"/close", func(w http.ResponseWriter, r *http.Request) {
			writeGoonseshJSON(w, http.StatusOK, map[string]bool{"closed": goonsesh.HideWindow()})
		})
		// A second start of the app asks the first to show itself (cmd/goonsesh/main.go).
		r.With(goonseshSetupWrite).Post(goonseshSetupPath+"/show", func(w http.ResponseWriter, r *http.Request) {
			if !requestIsLoopback(r) {
				writeGoonseshJSON(w, http.StatusForbidden, map[string]string{"error": "not allowed"})
				return
			}
			writeGoonseshJSON(w, http.StatusOK, map[string]bool{"shown": goonsesh.ShowWindow()})
		})
		// The old pairing page.
		r.Get(goonseshPrefix+"/pair", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, goonseshSetupPath, http.StatusFound)
		})
	})
}

// goonseshNewSystemRedirect sends "/" (and Stash's own /setup) to our setup screen while nothing is
// set up yet, so the first thing a member sees is goonsesh, not Stash's wizard.
//
// Set up but not signed in, "/" goes there too: the screen then asks for the sign-in. A tester on
// Linux (2026-12-04) chose his folders, opened the address and met Stash's own pages with all their
// settings, and only later saw he had skipped signing in. Only "/": Stash's own pages stay where they
// are for whoever goes to them, and only for a request the setup screen would answer.
func goonseshNewSystemRedirect(w http.ResponseWriter, r *http.Request, paired bool) bool {
	if !config.GetInstance().IsNewSystem() {
		if paired || r.URL.Path != "/" || !goonseshMaySeeSetup(r) {
			return false
		}
		http.Redirect(w, r, goonseshSetupPath, http.StatusFound)
		return true
	}
	if r.URL.Path == "/" || r.URL.Path == "/setup" || strings.HasPrefix(r.URL.Path, "/setup/") {
		http.Redirect(w, r, goonseshSetupPath, http.StatusFound)
		return true
	}
	return false
}

// goonseshMaySeeSetup: the setup screen would answer this request rather than refuse it (the rules of
// goonseshLocalOnly and goonseshSetupOnThisComputer). This handler runs before the middleware that
// reads the address, so it looks at the connection itself.
func goonseshMaySeeSetup(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil || !isLocalIP(ip) || !localHostHeader(r.Host) {
		return false
	}
	return ip.IsLoopback() || !goonsesh.SetupOnThisComputerOnly()
}

func serveSetupAsset(name, contentType string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data, err := fs.ReadFile(setupui.Files, name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(data)
	}
}

func goonseshLocalOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip, err := getRequestIPFromCtx(r.Context())
		if err != nil || !isLocalIP(ip) || !localHostHeader(r.Host) {
			http.Error(w, "Goonsesh Server is only available on your own network here.", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// goonseshSetupOnThisComputer is the setup screen's own rule on top of goonseshLocalOnly: the app
// answers it on its own computer only (see the top of this file). Only the setup: GoonseshTV's stream
// in the house (goonsesh_tv_stream.go) is for the other devices there by design.
func goonseshSetupOnThisComputer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip, err := getRequestIPFromCtx(r.Context())
		if err != nil || (!ip.IsLoopback() && goonsesh.SetupOnThisComputerOnly()) {
			http.Error(w, "Open Goonsesh Server on the computer it runs on to set it up.", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// localHostHeader refuses a Host that is a public name — a site that points its own DNS name at
// 127.0.0.1 must not get to drive this page from the member's browser. A name only the home network
// can give is fine: one word ("nas"), or one under a suffix no public name has ("nas.local").
func localHostHeader(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	if host == "" {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return isLocalIP(ip)
	}
	if !strings.Contains(host, ".") {
		return true
	}
	// One of this computer's own names over https (192-168-0-2.<label>.goonsesh.net, tlscert.go):
	// it points into the home network and the certificate is this computer's.
	if goonseshCerts != nil && goonseshCerts.OwnsName(host) {
		return true
	}
	for _, suffix := range []string{".local", ".lan", ".home.arpa", ".internal"} {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

func goonseshSetupWrite(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		sameOrigin := origin == "" || origin == "http://"+r.Host || origin == "https://"+r.Host
		if !sameOrigin || r.Header.Get("X-Goonsesh-Setup") != "1" ||
			!strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			writeGoonseshJSON(w, http.StatusForbidden, map[string]string{"error": "not allowed"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// --- state ----------------------------------------------------------------------------------

type setupJob struct {
	Description string  `json:"description"`
	Progress    float64 `json:"progress"` // 0..1, or -1 when unknown
}

var stashLookup struct {
	sync.Mutex
	at      time.Time
	install *goonsesh.StashInstall
}

// findStashCached keeps the 2-second poll from opening the Stash database every time.
func findStashCached() *goonsesh.StashInstall {
	if install := goonseshSetupRemoteInstall(); install != nil {
		return install
	}
	stashLookup.Lock()
	defer stashLookup.Unlock()
	if time.Since(stashLookup.at) > 15*time.Second {
		stashLookup.install, stashLookup.at = goonsesh.FindStashInstall(), time.Now()
	}
	return stashLookup.install
}

// currentSetupJob is what the server is doing, in words for the member: Stash's job with the name
// this server gave the step it belongs to (Stash's own is a bare "Scanning..."), else a step of the
// server's own, else what the setup does in the background.
func currentSetupJob(mgr *manager.Manager) *setupJob {
	step := goonseshBoard.current(mgr)
	for _, j := range mgr.JobManager.GetQueue() {
		if j.Status == job.StatusReady || j.Status == job.StatusRunning {
			progress := j.Progress
			if progress <= 0 {
				progress = -1
			}
			if step != nil && step.stashJob == j.ID {
				return &setupJob{Description: step.Description, Progress: progress}
			}
			return &setupJob{Description: j.Description, Progress: progress}
		}
	}
	if step != nil {
		progress := step.Progress
		if progress <= 0 {
			progress = -1
		}
		return &setupJob{Description: step.Description, Progress: progress}
	}
	return goonseshSetupWork.job()
}

// goonseshMaySetUp: the library is not set up yet, or this window may set it up again
// (goonseshMayManage).
func goonseshMaySetUp(r *http.Request) bool {
	return config.GetInstance().IsNewSystem() || goonseshMayManage(r)
}

func (s *Server) goonseshSetupState(agent *goonsesh.Agent) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		mgr := manager.GetInstance()
		st := agent.Status()
		setupDone := !mgr.Config.IsNewSystem()
		out := map[string]any{
			"version":    agent.Version(),
			"serverName": agent.ServerName(),
			"webBase":    agent.WebBase(),
			"connected":  st.Paired,
			"ownerName":  st.OwnerName,
			// goonsesh as this computer serves it, at the address this screen was opened by: the member
			// signs in once, in the browser, where they will use goonsesh.
			"connectURL":     onThisComputer(agent, st.ConnectURL, "signin", requestIsLoopback(r), requestHostname(r)),
			"linkExpiresAt":  st.LinkExpiresAt,
			"remoteAccess":   st.RemoteAccess,
			"agentError":     st.LastError,
			"agentErrorKind": st.ErrorKind,
			"setupDone":      setupDone,
			// Shown in the desktop app's own window (not a browser tab): "Done" closes it to the menu bar.
			"inApp": goonsesh.InApp() && requestIsLoopback(r),
			// The system's folder dialog instead of the window's folder list (goonseshSetupPick).
			"canPick": goonsesh.CanPickFolder() && requestIsLoopback(r),
			// Where the app lives once its window is closed.
			"trayPlace": trayPlace(),
			"update":    agent.Update(),
			// The https certificate and this computer's names (settings, "Secure connection").
			"https":          agent.Certs().Status(),
			"httpsAddresses": agent.HTTPSAddresses(),
			// This screen is on the server's own computer: the server opens the browser for signing in.
			"onThisComputer": requestIsLoopback(r),
			"job":            currentSetupJob(mgr),
			// The setup works in the background (goonsesh_setup_work.go), whether it can be stopped
			// now, and why the last one did not work.
			"settingUp": goonseshSetupWork.active(),
			// Set up again: the library that is in use is not the new one yet.
			"preparing":  goonseshBoard.isPaused(),
			"canStop":    goonseshSetupWork.stoppable(),
			"setupError": goonseshSetupWork.failure(),
			// This window may change the library: its folders, and set it up again.
			"canManage":  goonseshMayManage(r),
			"sceneCount": 0,
			"storage":    goonseshStorageState(mgr.Config),
		}
		if setupDone {
			var count int
			_ = txn.WithReadTxn(r.Context(), mgr.Repository.TxnManager, func(ctx context.Context) error {
				var err error
				count, err = mgr.Repository.Scene.Count(ctx)
				return err
			})
			out["sceneCount"] = count
			out["home"] = goonseshHome(agent, mgr, count)
		}
		if !setupDone || r.URL.Query().Get("again") == "1" && goonseshMayManage(r) {
			out["stash"] = findStashCached()
			// The member's other computers with a library: this one can use theirs instead.
			if st.Paired {
				goonseshScreen.lookingAtPeers()
				out["otherLibraries"] = goonseshOtherLibraries(agent)
			}
		}
		writeGoonseshJSON(w, http.StatusOK, out)
	}
}

func requestIsLoopback(r *http.Request) bool {
	ip, err := getRequestIPFromCtx(r.Context())
	return err == nil && ip.IsLoopback()
}

// requestFromThisComputer: a browser on this computer sent it, by its loopback or by one of this
// computer's own network addresses (goonsesh.com may reach it either way).
func requestFromThisComputer(r *http.Request) bool {
	ip, err := getRequestIPFromCtx(r.Context())
	if err != nil {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, addr := range addrs {
		if n, ok := addr.(*net.IPNet); ok && n.IP.Equal(ip) {
			return true
		}
	}
	return false
}

// goonseshShowWindowHere: POST /goonsesh/api/window — goonsesh.com's My Library, in a browser on
// this computer, brings the app's window up (clicking this computer in the cloud
// menu opens Goonsesh Server). Only from this computer, and only on its own address, never through
// the relay: nobody else puts the window on this screen.
func goonseshShowWindowHere(w http.ResponseWriter, r *http.Request) {
	if !requestFromThisComputer(r) {
		writeGoonseshJSON(w, http.StatusForbidden, map[string]string{"error": "Only from a browser on this computer."})
		return
	}
	if !goonsesh.ShowWindow() {
		writeGoonseshJSON(w, http.StatusConflict, map[string]string{"error": "Goonsesh Server runs without a window here."})
		return
	}
	writeGoonseshJSON(w, http.StatusOK, map[string]bool{"shown": true})
}

// --- folder browser ---------------------------------------------------------------------------

type setupFolder struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

func goonseshSetupFolders(w http.ResponseWriter, r *http.Request) {
	// The folder picker belongs to the setup. Once the library is set up, folders are read with the
	// owner's session only (goonsesh_folders.go), not by whoever is on the network.
	// After setup only for the desktop app's window on this computer: it adds folders to the library.
	if !goonseshMaySetUp(r) {
		writeGoonseshJSON(w, http.StatusForbidden, map[string]string{"error": "This server is already set up."})
		return
	}
	path := strings.TrimSpace(r.URL.Query().Get("path"))
	if path == "" {
		writeGoonseshJSON(w, http.StatusOK, map[string]any{"path": "", "parent": "", "folders": folderRoots()})
		return
	}
	path = filepath.Clean(path)
	if !filepath.IsAbs(path) {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "not a full path"})
		return
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "can't open this folder"})
		return
	}
	folders := []setupFolder{}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "$") {
			continue
		}
		full := filepath.Join(path, name)
		if info, err := os.Stat(full); err == nil && info.IsDir() {
			folders = append(folders, setupFolder{Name: name, Path: full})
		}
	}
	sort.Slice(folders, func(i, j int) bool { return strings.ToLower(folders[i].Name) < strings.ToLower(folders[j].Name) })
	parent := filepath.Dir(path)
	if parent == path {
		parent = "" // a drive or "/": up goes back to the list of places
	}
	writeGoonseshJSON(w, http.StatusOK, map[string]any{"path": path, "parent": parent, "folders": folders})
}

// folderRoots: where a video collection usually lives — home, external drives, mounts.
func folderRoots() []setupFolder {
	roots := []setupFolder{}
	if home, err := os.UserHomeDir(); err == nil {
		roots = append(roots, setupFolder{Name: "Home (" + filepath.Base(home) + ")", Path: home})
	}
	switch runtime.GOOS {
	case "windows":
		for c := 'C'; c <= 'Z'; c++ {
			drive := string(c) + `:\`
			if _, err := os.Stat(drive); err == nil {
				roots = append(roots, setupFolder{Name: "Drive " + string(c) + ":", Path: drive})
			}
		}
	case "darwin":
		roots = append(roots, listMounts("/Volumes")...)
	default:
		roots = append(roots, setupFolder{Name: "Whole computer (/)", Path: "/"})
		roots = append(roots, listMounts("/mnt")...)
		roots = append(roots, listMounts("/media")...)
	}
	return roots
}

func listMounts(dir string) []setupFolder {
	var out []setupFolder
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			out = append(out, setupFolder{Name: entry.Name(), Path: filepath.Join(dir, entry.Name())})
		}
	}
	return out
}

// goonseshSetupLocateStash points the setup at a Stash library that is not where Stash usually
// keeps it: the member picks the folder with its config.yml (beside the program on Windows, a
// container's config folder), or types the address of a Stash on another computer. Neither: back to
// what is found on this computer by itself.
func goonseshSetupLocateStash(w http.ResponseWriter, r *http.Request) {
	if !goonseshMaySetUp(r) {
		writeGoonseshJSON(w, http.StatusConflict, map[string]string{"error": "This server is already set up."})
		return
	}
	var in struct {
		Path    string `json:"path"`
		Address string `json:"address"`
		APIKey  string `json:"apiKey"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&in); err != nil {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "Bad request."})
		return
	}
	goonseshSetupWork.forgetFailure()
	var install *goonsesh.StashInstall
	switch {
	case strings.TrimSpace(in.Address) != "":
		ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
		defer cancel()
		stash, err := goonsesh.OpenRemoteStash(ctx, in.Address, in.APIKey)
		if err == nil {
			install, err = stash.Install(ctx)
		}
		if err == nil {
			err = goonseshImportFits(install, manager.GetInstance().Database.AppSchemaVersion())
			if err != nil {
				writeGoonseshJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
				return
			}
		}
		if err != nil {
			logger.Infof("[goonsesh] setup: no Stash at the typed address: %v", err)
			kind, message := goonseshRemoteError(err)
			writeGoonseshJSON(w, http.StatusBadGateway, map[string]string{"error": message, "kind": kind})
			return
		}
		setGoonseshSetupRemote(install)
		writeGoonseshJSON(w, http.StatusOK, map[string]any{"stash": install})
		return
	case strings.TrimSpace(in.Path) != "":
		install = goonsesh.SetStashLocation(in.Path)
		if install == nil {
			writeGoonseshJSON(w, http.StatusNotFound, map[string]string{
				"error": "No library in this folder. Choose the folder that holds Stash's config.yml, or your Goonsesh Server folder.",
			})
			return
		}
	default:
		goonsesh.SetStashLocation("")
		install = goonsesh.FindStashInstall()
	}
	setGoonseshSetupRemote(nil)
	stashLookup.Lock()
	stashLookup.install, stashLookup.at = install, time.Now()
	stashLookup.Unlock()
	writeGoonseshJSON(w, http.StatusOK, map[string]any{"stash": install})
}

// goonseshSetupCheckFolder: POST …/stash/folder {"folder", "path"}: whether the folder the member
// chose for one of the library's holds its videos, by looking for a few of them there. Then the
// other folders are usually beside it: those found there are answered too ("beside").
func goonseshSetupCheckFolder(w http.ResponseWriter, r *http.Request) {
	if !goonseshMaySetUp(r) {
		writeGoonseshJSON(w, http.StatusConflict, map[string]string{"error": "This server is already set up."})
		return
	}
	var in struct {
		Folder string `json:"folder"`
		Path   string `json:"path"`
	}
	if err := readGoonseshBody(r, &in); err != nil {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "Bad request."})
		return
	}
	path, ok := goonseshUsableFolder(in.Path)
	if !ok {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "This folder can't be used: " + in.Path})
		return
	}
	found, of := 0, 0
	beside := map[string]string{}
	if install := chosenStash(); install != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		found, of = goonsesh.SamplesIn(path, in.Folder, install.Samples(ctx, in.Folder))
		for _, other := range install.Folders {
			if found == 0 || !other.Missing || other.Path == in.Folder {
				continue
			}
			place, ok := goonseshUsableFolder(goonsesh.PlaceBeside(in.Folder, path, other.Path))
			if !ok {
				continue
			}
			if there, _ := goonsesh.SamplesIn(place, other.Path, install.Samples(ctx, other.Path)); there > 0 {
				beside[other.Path] = place
			}
		}
	}
	writeGoonseshJSON(w, http.StatusOK, map[string]any{"path": path, "found": found, "of": of, "beside": beside})
}

// --- open -------------------------------------------------------------------------------------

// goonseshSetupOpen opens goonsesh.com (sign in, the library) or the local UI in the member's
// NORMAL browser — the wizard is a small app window on its own profile, and signing in belongs where
// the member is already signed in. Only when the wizard is on this very machine; viewed from another
// device it answers opened=false and the page opens the link itself.
func goonseshSetupOpen(agent *goonsesh.Agent) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Target string `json:"target"`
			Copy   bool   `json:"copy"` // only the address, to open in another browser by hand
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in); err != nil {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "Bad request."})
			return
		}
		var url string
		switch in.Target {
		case "signin":
			url = agent.Status().ConnectURL
		case "library":
			url = agent.WebBase() + "/mylibrary"
		case "update": // how to install a newer version by hand, where the app cannot do it itself
			url = agent.WebBase() + "/mylibrary/connect?update=1"
		case "manage":
			url = "http://localhost:" + strconv.Itoa(config.GetInstance().GetPort()) + "/"
		case "reset":
			url = agent.WebBase() + "/betaaccess/reset-password"
		case "signup":
			url = agent.WebBase() + "/betaaccess/signup"
		}
		if url == "" {
			writeGoonseshJSON(w, http.StatusConflict, map[string]string{"error": "Not ready yet — try again in a moment."})
			return
		}
		// Signing in and the library go to goonsesh as this computer serves it (webapp.go): the member
		// signs in where they will use it, in whichever browser is theirs.
		url = onThisComputer(agent, url, in.Target, requestIsLoopback(r), requestHostname(r))
		if !in.Copy && requestIsLoopback(r) && desktop.IsDesktop() {
			desktop.OpenInBrowser(url)
			writeGoonseshJSON(w, http.StatusOK, map[string]any{"opened": true, "url": url})
			return
		}
		writeGoonseshJSON(w, http.StatusOK, map[string]any{"opened": false, "url": url})
	}
}

// onThisComputer picks where Sign in, My Library and Update open: goonsesh.com for signing in, and for
// the rest where goonsesh.com reaches this computer by name (NamedReach), with the address of the web
// app this server hands out itself attached for the page's fallback; else that web app, at the address
// the setup screen was opened by (localhost here, the home network address from another device).
// goonsesh.com as it is when the web app is off or that host is not one of this computer's. Account pages (reset, sign up) stay on goonsesh.com, where their mails
// lead.
func onThisComputer(agent *goonsesh.Agent, url, target string, loopback bool, host string) string {
	if url == "" || target != "signin" && target != "library" && target != "update" && target != "screen" || !strings.HasPrefix(url, agent.WebBase()) {
		return url
	}
	local := agent.WebAppURL()
	if !loopback {
		local = agent.WebAppURLAt(host)
	}
	if local == "" {
		return url
	}
	// goonsesh.com itself where it reaches this computer by name over https: the member uses goonsesh
	// at its one address. The page is told where goonsesh as this computer serves it is, for when this
	// browser refuses to reach the computer after all (a permission said no): then it offers that.
	// Signing in always: connecting is goonsesh's business alone (its callables, no request to this
	// computer), and the member is usually signed in on goonsesh.com already, never on this copy.
	if target == "signin" || agent.NamedReach() == "ok" {
		return withComputerHere(url, local, agent.Status().ServerID)
	}
	return local + strings.TrimPrefix(url, agent.WebBase())
}

// withComputerHere adds goonsesh as this computer serves it to a goonsesh.com address (computerHere,
// and the server's id where it has one), for the page's fallback.
func withComputerHere(address, local, serverID string) string {
	u, err := neturl.Parse(address)
	if err != nil {
		return address
	}
	query := u.Query()
	query.Set("computerHere", local)
	if serverID != "" {
		query.Set("computerHereId", serverID)
	}
	u.RawQuery = query.Encode()
	return u.String()
}

// requestHostname is the host the browser asked for, without the port.
func requestHostname(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.Host); err == nil {
		return host
	}
	return strings.Trim(r.Host, "[]")
}

// --- finish -----------------------------------------------------------------------------------

type setupFinishInput struct {
	Mode    string   `json:"mode"` // "fresh" | "stash" | "other"
	Folders []string `json:"folders"`
	// Fresh mode: whether the folders' photos belong to the library too (picture folders and zips
	// become galleries). Left out means yes; a folder's own switch in My Library changes it later.
	Photos *bool `json:"photos"`
	// Stash mode: where a folder of the Stash library is on this computer, by the name Stash has
	// for it; "" leaves the folder out. Only folders that are not here under their name need one.
	Moved map[string]string `json:"moved"`
	// Other mode: no library here; this computer shows the photos of the member's computer with this
	// server id (goonsesh_screen.go).
	LibraryOf string `json:"libraryOf"`
	// Where the library's database, previews and pictures go (goonsesh_storage.go): a folder the
	// member chose, a "Goonsesh Server" folder is made in it. Left out: the data folder.
	Storage string `json:"storage"`
	// "Share tags with the community", this computer's own choice (asked here, not
	// on goonsesh.com's connect page). False holds this computer's hashing back from the start
	// (goonsesh_home.go, the settings' switch of the same name). Left out: on.
	ShareTags *bool `json:"shareTags"`
	// The library is set up already and the member sets it up again (goonsesh_setup_again.go).
	Again bool `json:"again"`
}

var setupRunning sync.Mutex

func (s *Server) goonseshSetupFinish(agent *goonsesh.Agent) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !setupRunning.TryLock() {
			writeGoonseshJSON(w, http.StatusConflict, map[string]string{"error": "Setup is already running."})
			return
		}
		defer setupRunning.Unlock()

		// The library comes first (2026-12-01): folders or Stash need no account, and the scan runs
		// while the member signs in. Only another computer's library needs it: goonsesh says which.
		var in setupFinishInput
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "Bad request."})
			return
		}
		mgr := manager.GetInstance()
		if !mgr.Config.IsNewSystem() {
			if in.Again && goonseshMayManage(r) {
				finishGoonseshAgain(w, mgr, in)
				return
			}
			writeGoonseshJSON(w, http.StatusConflict, map[string]string{"error": "This server is already set up."})
			return
		}
		if goonseshSetupWork.active() {
			writeGoonseshJSON(w, http.StatusConflict, map[string]string{"error": "Setup is already running."})
			return
		}

		if in.Mode == "other" {
			if !agent.Status().Paired {
				writeGoonseshJSON(w, http.StatusPreconditionFailed, map[string]string{"error": "Sign in with goonsesh first."})
				return
			}
			if peer, ok := agent.Peer(in.LibraryOf); !ok || !peer.Library {
				writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "That computer isn't connected to your account any more."})
				return
			}
		}
		input, plan, err := setupInputFor(in, mgr.Database.AppSchemaVersion())
		if err != nil {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		setUp := func(ctx context.Context) error {
			if err := bringGoonseshLibrary(ctx, &input, plan, mgr.Database.AppSchemaVersion()); err != nil {
				return err
			}
			if err := mgr.Setup(context.Background(), input); err != nil {
				return errors.New("Setup failed: " + err.Error())
			}
			s.goonseshChosenAtSetup(agent, mgr, in, plan)
			logger.Infof("[goonsesh] set up (%s) — library: %d folder(s)", in.Mode, len(input.Stashes))
			return nil
		}
		if plan != nil && plan.install.Remote != nil {
			// Over the network this takes as long as it takes: the window looks on.
			goonseshSetupWork.start("Asking Stash for your library…", func(ctx context.Context) error {
				if err := setUp(ctx); err != nil {
					return err
				}
				return afterGoonseshSetup(ctx, mgr, plan)
			})
			writeGoonseshJSON(w, http.StatusOK, map[string]any{"ok": true, "started": true})
			return
		}
		if err := setUp(context.Background()); err != nil {
			logger.Errorf("[goonsesh] setup failed: %v", err)
			writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		goonseshSetupWork.start("", func(ctx context.Context) error { return afterGoonseshSetup(ctx, mgr, plan) })
		writeGoonseshJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

// goonseshChosenAtSetup keeps what the member chose beside the library itself.
func (s *Server) goonseshChosenAtSetup(agent *goonsesh.Agent, mgr *manager.Manager, in setupFinishInput, plan *goonseshImportPlan) {
	if plan != nil {
		keepStashSettings(mgr.Config, plan.install)
	} else {
		// A fresh library: a folder of pictures is a gallery (Stash's default leaves such
		// pictures loose, and My Library shows galleries). An imported one keeps Stash's choice.
		mgr.Config.SetInterface(config.CreateGalleriesFromFolders, true)
		if err := mgr.Config.Write(); err != nil {
			logger.Warnf("[goonsesh] could not save the gallery setting: %v", err)
		}
	}
	if in.Mode == "other" {
		source := in.LibraryOf
		if err := goonseshScreen.apply(goonseshScreenInput{Source: &source}); err != nil {
			logger.Warnf("[goonsesh] could not keep the other computer's library: %v", err)
		}
	}
	if in.ShareTags != nil && in.Mode != "other" {
		if err := agent.SetShareTags(*in.ShareTags); err != nil {
			logger.Warnf("[goonsesh] could not keep 'share tags': %v", err)
		}
	}
}

// finishGoonseshAgain: the same answers on a server that has a library (goonsesh_setup_again.go).
// Everything runs in the background; what went wrong is in the window's state.
func finishGoonseshAgain(w http.ResponseWriter, mgr *manager.Manager, in setupFinishInput) {
	refuse := func(status int, message string) {
		writeGoonseshJSON(w, status, map[string]string{"error": message})
	}
	var prepare, after func(ctx context.Context) error
	switch in.Mode {
	case "fresh":
		if len(in.Folders) == 0 {
			refuse(http.StatusBadRequest, "Choose at least one folder.")
			return
		}
		for i, path := range in.Folders {
			// A drive that is unplugged right now keeps its place in the library.
			if known, _ := goonseshLibraryRoot(path); known != nil {
				in.Folders[i] = filepath.Clean(known.Path)
				continue
			}
			usable, ok := goonseshUsableFolder(path)
			if !ok {
				refuse(http.StatusBadRequest, "This folder can't be used: "+path)
				return
			}
			in.Folders[i] = usable
		}
		prepare = func(ctx context.Context) error {
			return changeGoonseshFolders(ctx, mgr, in.Folders, in.Photos == nil || *in.Photos)
		}
		after = func(context.Context) error {
			goonseshBoard.startPipeline(mgr)
			return nil
		}
	case "stash":
		install := chosenStash()
		if install == nil {
			refuse(http.StatusBadRequest, "The Stash library isn't there any more.")
			return
		}
		if install.Kind == goonsesh.KindServer && goonsesh.SameFile(install.DatabaseFile, mgr.Config.GetDatabasePath()) {
			refuse(http.StatusBadRequest, "That's the library you are using already.")
			return
		}
		plan, err := planGoonseshImport(in, install, mgr.Database.AppSchemaVersion())
		if err != nil {
			refuse(http.StatusBadRequest, err.Error())
			return
		}
		prepare = func(ctx context.Context) error { return setGoonseshUpAgain(ctx, mgr, plan) }
		after = func(ctx context.Context) error { return afterGoonseshSetup(ctx, mgr, plan) }
	default:
		refuse(http.StatusBadRequest, "Choose how to set up the library.")
		return
	}
	// The first setup may still be busy with the library it made.
	if goonseshSetupWork.active() && !goonseshSetupWork.stop() && goonseshSetupWork.active() {
		refuse(http.StatusConflict, "Your library is being updated. Try again in a moment.")
		return
	}
	// No scan starts by itself until the library is the one the member chose.
	goonseshBoard.pauseForSetup(true)
	if !goonseshSetupWork.start("Getting things ready…", func(ctx context.Context) error {
		err := prepare(ctx)
		goonseshBoard.pauseForSetup(false)
		if err != nil {
			return err
		}
		return after(ctx)
	}) {
		goonseshBoard.pauseForSetup(false)
		refuse(http.StatusConflict, "Setup is already running.")
		return
	}
	writeGoonseshJSON(w, http.StatusOK, map[string]any{"ok": true, "started": true})
}

// setupInputFor checks what the member chose and says how to set up with it. Nothing is written yet
// (bringGoonseshLibrary does that). The plan is nil when no library comes along.
func setupInputFor(in setupFinishInput, appSchema uint) (manager.SetupInput, *goonseshImportPlan, error) {
	dataDir := config.GoonseshDataDir()
	input := manager.SetupInput{
		ConfigLocation: filepath.Join(dataDir, "config.yml"),
		DatabaseFile:   filepath.Join(dataDir, goonseshDatabaseName),
	}
	// The settings stay in the data folder; what grows with the library goes where the member said.
	if strings.TrimSpace(in.Storage) != "" && in.Mode != "other" {
		root, err := goonseshStorageChosen(in.Storage)
		if err != nil {
			return input, nil, err
		}
		place := goonsesh.StorageLayout(root, goonseshDatabaseName)
		input.DatabaseFile = place.Database
		input.GeneratedLocation = place.Generated
		input.CacheLocation = place.Cache
		input.BlobsLocation = place.Blobs
	}
	switch in.Mode {
	case "other":
		// No library on this computer: the photos come from another one (checked by the caller).
		return input, nil, nil
	case "fresh":
		for _, path := range in.Folders {
			path, ok := goonseshUsableFolder(path)
			if !ok {
				return input, nil, errors.New("This folder can't be used: " + path)
			}
			// Photos come along unless the member says no: whoever points at a folder expects
			// what is in it to show up.
			input.Stashes = append(input.Stashes, &config.StashConfigInput{Path: path, ExcludeImage: in.Photos != nil && !*in.Photos})
		}
		if len(input.Stashes) == 0 {
			return input, nil, errors.New("Choose at least one folder.")
		}
		return input, nil, nil
	case "stash":
		install := chosenStash()
		if install == nil {
			return input, nil, errors.New("The Stash library isn't there any more.")
		}
		plan, err := planGoonseshImport(in, install, appSchema)
		if err != nil {
			return input, nil, err
		}
		input.Stashes = plan.stashes
		// Pictures, covers and previews get their place in this server's own folder (the default
		// locations) and are taken over into it after the setup — never used where Stash keeps them.
		input.StoreBlobsInDatabase = install.BlobsInDatabase
		if plan.inPlace() {
			// Its database, previews and pictures stay where they are and are used there; only the
			// settings are made anew in the data folder.
			input.DatabaseFile = install.DatabaseFile
			input.GeneratedLocation = install.GeneratedDir
			input.CacheLocation = filepath.Join(install.ServerFolderRoot(), "cache")
			if !install.BlobsInDatabase {
				input.BlobsLocation = install.BlobsDir
			}
		}
		return input, plan, nil
	}
	return input, nil, errors.New("Choose how to set up the library.")
}

// bringGoonseshLibrary puts the library's database where the setup will open it.
func bringGoonseshLibrary(ctx context.Context, input *manager.SetupInput, plan *goonseshImportPlan, appSchema uint) error {
	if plan == nil {
		return nil
	}
	if plan.inPlace() {
		nameGoonseshFolders(input.DatabaseFile, plan)
		return nil
	}
	// Whatever is at the database's place now is what an earlier try left: nothing is set up yet.
	goonsesh.RemoveDatabase(input.DatabaseFile)
	if err := copyGoonseshImport(ctx, plan, input.DatabaseFile, appSchema); err != nil {
		goonsesh.RemoveDatabase(input.DatabaseFile)
		return err
	}
	return nil
}

// keepStashSettings carries over what the Stash config says beyond its folders (stashimport.go):
// what a scan leaves out, how generated files are named, where metadata is looked up, plugins'
// settings, its sign-in.
func keepStashSettings(cfg *config.Config, install *goonsesh.StashInstall) {
	if len(install.Settings) == 0 {
		return
	}
	for key, value := range install.Settings {
		cfg.SetInterface(key, value)
	}
	if err := cfg.Write(); err != nil {
		logger.Warnf("[goonsesh] keeping Stash's settings: %v", err)
	}
}

// takeOverStashFiles gives this server its own files for what Stash already made — pictures and
// covers (blobs), previews and sprites (generated), installed scrapers and plugins — as a job the
// setup screen shows. Before the first scan, so nothing Stash has is made a second time.
func takeOverStashFiles(ctx context.Context, mgr *manager.Manager, install *goonsesh.StashInstall) {
	type tree struct{ from, to string }
	trees := []tree{
		{install.ScrapersDir, mgr.Config.GetScrapersPath()},
		{install.PluginsDir, mgr.Config.GetPluginsPath()},
		{install.GeneratedDir, mgr.Config.GetGeneratedPath()},
	}
	if !install.BlobsInDatabase {
		trees = append([]tree{{install.BlobsDir, mgr.Config.GetBlobsPath()}}, trees...)
	}
	id := mgr.JobManager.Add(ctx, "Bringing over what Stash already prepared…", job.MakeJobExec(func(ctx context.Context, progress *job.Progress) error {
		for i, t := range trees {
			if t.from == "" || t.to == "" {
				continue
			}
			taken, err := goonsesh.TakeOverFiles(t.from, t.to, func(done, total int) bool {
				if total > 0 {
					progress.SetPercent((float64(i) + float64(done)/float64(total)) / float64(len(trees)))
				}
				return ctx.Err() == nil
			})
			logger.Infof("[goonsesh] took over %d files from %s", taken, t.from)
			if err != nil {
				// Not fatal: what did not come along is made again where it can be.
				logger.Warnf("[goonsesh] taking over %s: %v", t.from, err)
			}
		}
		return nil
	}))
	waitForJob(mgr, id)
}

// afterGoonseshSetup gives a library that came along its files, brings its database up to this
// version's schema, and then starts the first run over the library (goonsesh_tasks.go), which the
// window shows and can stop like any other.
func afterGoonseshSetup(ctx context.Context, mgr *manager.Manager, plan *goonseshImportPlan) error {
	// A Goonsesh Server folder is used where it is: its files are this server's own already.
	if plan != nil && !plan.inPlace() && plan.install.Remote == nil {
		takeOverStashFiles(ctx, mgr, plan.install)
		// Scrapers and plugins that came along are there now.
		mgr.RefreshScraperCache()
		mgr.RefreshPluginCache()
	}
	if plan != nil && mgr.Database.Version() != mgr.Database.AppSchemaVersion() {
		// To its end, whatever is stopped: without it there is no library at all.
		if err := runGoonseshMigration(context.WithoutCancel(ctx), mgr, mgr.Database); err != nil {
			return err
		}
	}
	if plan != nil {
		goonseshBoard.setBroughtOver(true)
		if plan.install.Remote != nil {
			fetchRemoteStashFiles(ctx, mgr, plan.install.Remote)
			// Its API key is not needed any more.
			setGoonseshSetupRemote(nil)
		}
	}
	// A computer without ffmpeg gets it first: the scan cannot read a video without it.
	goonseshEnsureFFmpeg(mgr)
	for waited := 0; (mgr.FFMpeg == nil || mgr.FFProbe == nil) && waited < 600 && len(mgr.JobManager.GetQueue()) > 0 && ctx.Err() == nil; waited++ {
		time.Sleep(time.Second)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	goonseshBoard.startPipeline(mgr)
	return nil
}

// generateMissingCovers gives every scene without a cover one. A scan only covers the scenes it
// creates, so a Stash library brought along keeps the gaps Stash left (a test library: 163 of 1,319, all the
// newest — the first page on goonsesh.com was grey cards, 2026-10-24). One frame per scene, and only
// for the scenes missing one, so it is quick and cheap to run at every start.
func generateMissingCovers(ctx context.Context, mgr *manager.Manager) {
	_, generate := mgr.Config.GoonseshScanOptions()
	if !generate.ScanGenerateCovers {
		return
	}
	missing, all := "cover", models.PerPageAll
	var ids []string
	if err := txn.WithReadTxn(ctx, mgr.Repository.TxnManager, func(ctx context.Context) error {
		result, err := mgr.Repository.Scene.Query(ctx, models.SceneQueryOptions{
			QueryOptions: models.QueryOptions{FindFilter: &models.FindFilterType{PerPage: &all}},
			SceneFilter:  &models.SceneFilterType{IsMissing: &missing},
		})
		if err != nil {
			return err
		}
		for _, id := range result.IDs {
			ids = append(ids, strconv.Itoa(id))
		}
		return nil
	}); err != nil {
		logger.Warnf("[goonsesh] looking for scenes without a cover: %v", err)
		return
	}
	if len(ids) == 0 {
		return
	}
	logger.Infof("[goonsesh] %d scenes have no cover — making them", len(ids))
	if _, err := mgr.Generate(ctx, manager.GenerateMetadataInput{Covers: true, SceneIDs: ids}); err != nil {
		logger.Warnf("[goonsesh] covers: %v", err)
	}
}

func waitForJob(mgr *manager.Manager, id int) bool {
	for {
		j := mgr.JobManager.GetJob(id)
		if j == nil {
			return false
		}
		switch j.Status {
		case job.StatusFinished:
			return j.Error == nil
		case job.StatusCancelled, job.StatusFailed:
			return false
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func trayPlace() string {
	if runtime.GOOS == "darwin" {
		return "menu bar"
	}
	return "system tray"
}

// goonseshOtherLibraries are the member's other computers that keep a library.
func goonseshOtherLibraries(agent *goonsesh.Agent) []goonseshScreenSource {
	out := []goonseshScreenSource{}
	for _, p := range agent.Peers() {
		if p.Library {
			out = append(out, goonseshScreenSource{ID: p.ServerID, Name: p.Name, Online: p.Online, Library: true})
		}
	}
	return out
}

// goonseshSetupPick opens the system's folder dialog (Finder, Explorer, the Linux file chooser) on
// this computer and answers the folder chosen, "" when the member cancelled. The window then goes on
// as if that folder had been chosen in its own list. Only the desktop app has a dialog, and only a
// page on this computer may open it: elsewhere the window keeps its folder list.
func goonseshSetupPick(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Title  string `json:"title"`
		Start  string `json:"start"`
		Hidden bool   `json:"hidden"`
	}
	if err := readGoonseshBody(r, &in); err != nil {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "Bad request."})
		return
	}
	if !goonsesh.CanPickFolder() || !requestIsLoopback(r) {
		writeGoonseshJSON(w, http.StatusNotImplemented, map[string]string{"error": "No folder dialog here."})
		return
	}
	title := strings.TrimSpace(in.Title)
	if title == "" || len(title) > 200 {
		title = "Choose a folder"
	}
	start := strings.TrimSpace(in.Start)
	if start != "" {
		if info, err := os.Stat(start); err != nil || !info.IsDir() {
			start = ""
		}
	}
	path, err := goonsesh.PickFolder(title, start, in.Hidden)
	if err != nil {
		writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": "The folder dialog didn't open: " + err.Error()})
		return
	}
	writeGoonseshJSON(w, http.StatusOK, map[string]string{"path": path})
}
