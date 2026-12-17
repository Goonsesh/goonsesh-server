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
	"github.com/stashapp/stash/internal/manager/task"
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
	stashLookup.Lock()
	defer stashLookup.Unlock()
	if time.Since(stashLookup.at) > 15*time.Second {
		stashLookup.install, stashLookup.at = goonsesh.FindStashInstall(), time.Now()
	}
	return stashLookup.install
}

func currentSetupJob(mgr *manager.Manager) *setupJob {
	for _, j := range mgr.JobManager.GetQueue() {
		if j.Status == job.StatusReady || j.Status == job.StatusRunning {
			progress := j.Progress
			if progress <= 0 {
				progress = -1
			}
			return &setupJob{Description: j.Description, Progress: progress}
		}
	}
	return nil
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
			"sceneCount":     0,
			"storage":        goonseshStorageState(mgr.Config),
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
		} else {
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
	if !config.GetInstance().IsNewSystem() && !(goonsesh.SetupOnThisComputerOnly() && requestIsLoopback(r)) {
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
// container's config folder).
func goonseshSetupLocateStash(w http.ResponseWriter, r *http.Request) {
	if !config.GetInstance().IsNewSystem() {
		writeGoonseshJSON(w, http.StatusConflict, map[string]string{"error": "This server is already set up."})
		return
	}
	var in struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&in); err != nil {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "Bad request."})
		return
	}
	install := goonsesh.SetStashLocation(in.Path)
	if install == nil {
		writeGoonseshJSON(w, http.StatusNotFound, map[string]string{
			"error": "No library in this folder. Choose the folder that holds Stash's config.yml, or your Goonsesh Server folder.",
		})
		return
	}
	stashLookup.Lock()
	stashLookup.install, stashLookup.at = install, time.Now()
	stashLookup.Unlock()
	writeGoonseshJSON(w, http.StatusOK, map[string]any{"stash": install})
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
}

var setupRunning sync.Mutex

func (s *Server) goonseshSetupFinish(agent *goonsesh.Agent) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !setupRunning.TryLock() {
			writeGoonseshJSON(w, http.StatusConflict, map[string]string{"error": "Setup is already running."})
			return
		}
		defer setupRunning.Unlock()

		mgr := manager.GetInstance()
		if !mgr.Config.IsNewSystem() {
			writeGoonseshJSON(w, http.StatusConflict, map[string]string{"error": "This server is already set up."})
			return
		}
		// The library comes first (2026-12-01): folders or Stash need no account, and the scan runs
		// while the member signs in. Only another computer's library needs it: goonsesh says which.
		var in setupFinishInput
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "Bad request."})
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
		input, install, err := setupInputFor(in, mgr.Database.AppSchemaVersion())
		if err != nil {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if err := mgr.Setup(context.Background(), input); err != nil {
			logger.Errorf("[goonsesh] setup failed: %v", err)
			writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": "Setup failed: " + err.Error()})
			return
		}
		if install != nil {
			keepStashSettings(mgr.Config, install)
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
		logger.Infof("[goonsesh] set up (%s) — library: %d folder(s)", in.Mode, len(input.Stashes))
		go afterGoonseshSetup(mgr, install)
		writeGoonseshJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

func setupInputFor(in setupFinishInput, appSchema uint) (manager.SetupInput, *goonsesh.StashInstall, error) {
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
	usable := func(path string) (string, bool) {
		path = filepath.Clean(strings.TrimSpace(path))
		info, err := os.Stat(path)
		return path, filepath.IsAbs(path) && err == nil && info.IsDir()
	}
	switch in.Mode {
	case "other":
		// No library on this computer: the photos come from another one (checked by the caller).
		return input, nil, nil
	case "fresh":
		for _, path := range in.Folders {
			path, ok := usable(path)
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
		install := goonsesh.FindStashInstall()
		if install == nil {
			return input, nil, errors.New("The Stash library isn't there any more.")
		}
		if install.Kind == goonsesh.KindServer {
			return serverFolderInput(input, in, install, appSchema)
		}
		if install.SchemaVersion > appSchema {
			return input, nil, errors.New("This Stash is newer than this Goonsesh Server. Update Goonsesh Server, then bring the library over.")
		}
		for _, folder := range install.Folders {
			path := folder.Path
			if folder.Missing {
				moved, named := in.Moved[folder.Path]
				if !named {
					return input, nil, errors.New("Say where this folder is on this computer: " + folder.Path)
				}
				if strings.TrimSpace(moved) == "" {
					continue // left out
				}
				var ok bool
				if path, ok = usable(moved); !ok {
					return input, nil, errors.New("This folder can't be used: " + moved)
				}
			}
			input.Stashes = append(input.Stashes, &config.StashConfigInput{
				Path: path, ExcludeVideo: folder.ExcludeVideo, ExcludeImage: folder.ExcludeImage,
			})
		}
		if len(input.Stashes) == 0 {
			return input, nil, errors.New("Choose at least one folder.")
		}
		// Whatever is at the database's place now is what an earlier try left: nothing is set up yet.
		goonsesh.RemoveDatabase(input.DatabaseFile)
		if err := goonsesh.CopyStashDatabase(install.DatabaseFile, input.DatabaseFile); err != nil {
			return input, nil, err
		}
		// Pictures, covers and previews get their place in this server's own folder (the default
		// locations) and are taken over into it after the setup — never used where Stash keeps them.
		input.StoreBlobsInDatabase = install.BlobsInDatabase
		return input, install, nil
	}
	return input, nil, errors.New("Choose how to set up the library.")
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

// afterGoonseshSetup brings an imported database up to this version's schema, then scans so new
// videos are picked up and every scene has a cover.
func afterGoonseshSetup(mgr *manager.Manager, install *goonsesh.StashInstall) {
	ctx := context.Background()
	imported := install != nil
	// A Goonsesh Server folder is used where it is: its files are this server's own already.
	if imported && install.Kind != goonsesh.KindServer {
		takeOverStashFiles(ctx, mgr, install)
		// Scrapers and plugins that came along are there now.
		mgr.RefreshScraperCache()
		mgr.RefreshPluginCache()
	}
	if imported && mgr.Database.Version() != mgr.Database.AppSchemaVersion() {
		migrate := &task.MigrateJob{Config: mgr.Config, Database: mgr.Database}
		if err := migrate.PreExecute(); err != nil {
			logger.Errorf("[goonsesh] migration: %v", err)
			return
		}
		id := mgr.JobManager.Add(ctx, "Updating your Stash library for Goonsesh Server…", migrate)
		if !waitForJob(mgr, id) {
			logger.Errorf("[goonsesh] the library update did not finish — scan skipped")
			return
		}
	}
	// A computer without ffmpeg gets it first: the scan cannot read a video without it.
	goonseshEnsureFFmpeg(mgr)
	for waited := 0; (mgr.FFMpeg == nil || mgr.FFProbe == nil) && waited < 600 && currentSetupJob(mgr) != nil; waited++ {
		time.Sleep(time.Second)
	}
	input := manager.ScanMetadataInput{}
	scan, _ := mgr.Config.GoonseshScanOptions()
	input.ScanGenerateCovers = scan.ScanGenerateCovers
	id, err := mgr.Scan(ctx, input)
	if err != nil {
		logger.Errorf("[goonsesh] scan: %v", err)
		return
	}
	waitForJob(mgr, id)
	// Photo sets with the videos they are named after (goonsesh_photosets.go), as after every scan.
	if goonseshImport != nil {
		goonseshImport.matchPhotoSets(ctx, mgr.Repository)
	}
	generateMissingCovers(ctx, mgr)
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

// serverFolderInput sets up with a Goonsesh Server folder as it is (goonsesh/serverfolder.go): its
// database, previews and pictures stay where they are and are used there; only the settings are made
// anew in the data folder. Its library folders are as Stash's are: one not on this computer under
// its name is asked for. None at all is fine: the member adds folders afterwards.
func serverFolderInput(input manager.SetupInput, in setupFinishInput, install *goonsesh.StashInstall, appSchema uint) (manager.SetupInput, *goonsesh.StashInstall, error) {
	if install.SchemaVersion > appSchema {
		return input, nil, errors.New("This library is from a newer Goonsesh Server. Update Goonsesh Server, then choose it again.")
	}
	root := install.ServerFolderRoot()
	input.DatabaseFile = install.DatabaseFile
	input.GeneratedLocation = install.GeneratedDir
	input.CacheLocation = filepath.Join(root, "cache")
	if !install.BlobsInDatabase {
		input.BlobsLocation = install.BlobsDir
	}
	input.StoreBlobsInDatabase = install.BlobsInDatabase
	for _, folder := range install.Folders {
		path := folder.Path
		if folder.Missing {
			moved, named := in.Moved[folder.Path]
			if !named {
				return input, nil, errors.New("Say where this folder is on this computer: " + folder.Path)
			}
			if strings.TrimSpace(moved) == "" {
				continue // left out
			}
			path = filepath.Clean(strings.TrimSpace(moved))
			if info, err := os.Stat(path); !filepath.IsAbs(path) || err != nil || !info.IsDir() {
				return input, nil, errors.New("This folder can't be used: " + moved)
			}
		}
		input.Stashes = append(input.Stashes, &config.StashConfigInput{
			Path: path, ExcludeVideo: folder.ExcludeVideo, ExcludeImage: folder.ExcludeImage,
		})
	}
	return input, install, nil
}
