package goonsesh

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/stashapp/stash/pkg/logger"
)

// The web app: goonsesh itself, served from this computer. This server fetches the build goonsesh.com
// serves — the same files, at runtime — keeps them in its data folder and hands them out on a port of
// its own (9978; Stash's own pages fill this server's port, /scene and /performer included). A browser
// on this computer opens goonsesh at http://localhost:9978, a phone at home at this computer's home
// network address. The library is then on the same machine as the page: no request goes into a more
// private network, so neither the browser nor macOS has anything to ask, and Safari works as well as
// Chrome.
//
// None of goonsesh's site ships inside this program. It is goonsesh's, under goonsesh's terms, and talks
// to this server over the same HTTP routes goonsesh.com does. What is kept on disk:
//   - per build, its app.html: the page every route gets, marked so it knows it came from this computer;
//   - /static/ files, whose names carry their content hash: fetched once, kept for every build;
//   - any other file (manifest.json, icons, ffmpeg's wasm) the first time a browser asks, per build.
//
// A new build is noticed at startup and every half hour; its /static/ files (asset-manifest.json) are
// fetched before it is served, so a page never asks for a chunk goonsesh.com has dropped since.

const (
	webAppRefreshInterval = 30 * time.Minute
	webAppMaxFile         = 256 << 20 // ffmpeg's wasm core is the largest
	webAppKeptBuilds      = 2
	webAppShellName       = "app.html"
	webAppCurrentFile     = "current"
)

// WebApp serves goonsesh's web build on this computer.
type WebApp struct {
	source  string // where the build comes from: goonsesh.com (GOONSESH_WEB_APP_SOURCE)
	dir     string // <data folder>/webapp
	agent   *Agent
	apiPort int // where this server's library answers, for the page's mark
	client  *http.Client

	mu    sync.RWMutex
	build string // the build served now; "" before the first
	shell []byte // its app.html as fetched

	refreshMu sync.Mutex

	live *httputil.ReverseProxy // a dev server on this computer is the source: nothing kept (webapp_dev.go)
}

// NewWebApp keeps its files under dataDir.
func NewWebApp(agent *Agent, dataDir string) *WebApp {
	w := &WebApp{
		source:  agent.opts.WebAppSource,
		dir:     filepath.Join(dataDir, "webapp"),
		agent:   agent,
		apiPort: agent.opts.Port,
		client:  &http.Client{Timeout: 2 * time.Minute},
	}
	if target, ok := liveSource(w.source); ok && agent.opts.WebAppLive {
		w.live = newLiveProxy(target)
		logger.Infof("[goonsesh] web app: live from %s, nothing kept", w.source)
		return w
	}
	w.loadCurrent()
	return w
}

// Run keeps the build current until ctx is done.
func (w *WebApp) Run(ctx context.Context) {
	if w.live != nil {
		return
	}
	for ctx.Err() == nil {
		if err := w.refresh(ctx); err != nil {
			logger.Infof("[goonsesh] web app: %v", err)
		}
		sleep(ctx, webAppRefreshInterval)
	}
}

// Listen serves the web app on host:port; it logs and returns when the port is taken.
func (w *WebApp) Listen(host string, port int) {
	address := net.JoinHostPort(host, fmt.Sprint(port))
	server := &http.Server{Addr: address, Handler: w, ReadHeaderTimeout: 15 * time.Second}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		logger.Warnf("[goonsesh] web app could not listen on %s: %v", address, err)
		return
	}
	// https on the same port, for a browser that tries it first (tlsmux.go).
	if tlsConfig, err := bareAddressTLSConfig(w.agent.DataDir()); err == nil {
		listener = newMuxListener(listener, tlsConfig)
	} else {
		logger.Warnf("[goonsesh] web app: http only: %v", err)
	}
	logger.Infof("[goonsesh] goonsesh on this computer: http://localhost:%d", port)
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		logger.Warnf("[goonsesh] web app stopped on %s: %v", address, err)
	}
}

func (w *WebApp) loadCurrent() {
	id, err := os.ReadFile(filepath.Join(w.dir, webAppCurrentFile))
	if err != nil {
		return
	}
	build := strings.TrimSpace(string(id))
	shell, err := os.ReadFile(filepath.Join(w.dir, "builds", build, webAppShellName))
	if err != nil || !validBuildID(build) {
		return
	}
	w.mu.Lock()
	w.build, w.shell = build, shell
	w.mu.Unlock()
}

var buildIDPattern = regexp.MustCompile(`^[0-9a-f]{16}$`)

func validBuildID(id string) bool { return buildIDPattern.MatchString(id) }

func buildIDOf(shell []byte) string {
	sum := sha256.Sum256(shell)
	return hex.EncodeToString(sum[:8])
}

// refresh takes goonsesh.com's build when it is not the one served now.
func (w *WebApp) refresh(ctx context.Context) error {
	w.refreshMu.Lock()
	defer w.refreshMu.Unlock()
	shell, err := w.fetch(ctx, "/"+webAppShellName)
	if err != nil {
		return fmt.Errorf("no build from %s: %w", w.source, err)
	}
	if !bytes.Contains(shell, []byte("<head")) {
		return fmt.Errorf("%s/%s is no page", w.source, webAppShellName)
	}
	build := buildIDOf(shell)
	w.mu.RLock()
	same := build == w.build
	w.mu.RUnlock()
	if same {
		return nil
	}
	missing := w.fetchStaticFiles(ctx)
	buildDir := filepath.Join(w.dir, "builds", build)
	if err := writeFileAtomic(filepath.Join(buildDir, webAppShellName), shell); err != nil {
		return err
	}
	if err := writeFileAtomic(filepath.Join(w.dir, webAppCurrentFile), []byte(build)); err != nil {
		return err
	}
	w.mu.Lock()
	w.build, w.shell = build, shell
	w.mu.Unlock()
	w.pruneBuilds(build)
	logger.Infof("[goonsesh] web app: serving goonsesh build %s (%d files still to come)", build, missing)
	return nil
}

// fetchStaticFiles gets every /static/ file the build names (asset-manifest.json) that is not kept
// yet, and says how many could not be fetched; those still come when a page asks.
func (w *WebApp) fetchStaticFiles(ctx context.Context) int {
	body, err := w.fetch(ctx, "/asset-manifest.json")
	if err != nil {
		return 0
	}
	var manifest struct {
		Files map[string]string `json:"files"`
	}
	if json.Unmarshal(body, &manifest) != nil {
		return 0
	}
	var paths []string
	for _, p := range manifest.Files {
		if strings.HasPrefix(p, "/static/") && !strings.HasSuffix(p, ".map") {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	missing := 0
	for _, p := range paths {
		local, ok := w.localPath("", p)
		if !ok {
			continue
		}
		if _, err := os.Stat(local); err == nil {
			continue
		}
		if err := w.fetchTo(ctx, p, local); err != nil {
			missing++
		}
	}
	return missing
}

func (w *WebApp) pruneBuilds(current string) {
	entries, err := os.ReadDir(filepath.Join(w.dir, "builds"))
	if err != nil {
		return
	}
	sort.Slice(entries, func(i, j int) bool {
		a, _ := entries[i].Info()
		b, _ := entries[j].Info()
		return a != nil && b != nil && a.ModTime().After(b.ModTime())
	})
	// The one served now and the newest before it: a page still open on that one keeps its files.
	kept := 1
	for _, entry := range entries {
		name := entry.Name()
		if name == current {
			continue
		}
		if validBuildID(name) && kept < webAppKeptBuilds {
			kept++
			continue
		}
		_ = os.RemoveAll(filepath.Join(w.dir, "builds", name))
	}
}

// ServeHTTP hands out the build: its files as they are, and app.html for every route of the app.
func (w *WebApp) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	if r.TLS != nil {
		serveHTTPSExplanation(rw, r, w.agent.WebBase())
		return
	}
	if w.live != nil {
		rw.Header().Set("X-Content-Type-Options", "nosniff")
		w.serveLive(rw, r, path.Clean("/"+r.URL.Path))
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(rw, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	rw.Header().Set("X-Content-Type-Options", "nosniff")
	clean := path.Clean("/" + r.URL.Path)
	w.mu.RLock()
	build := w.build
	w.mu.RUnlock()
	if build == "" {
		// The first start, before goonsesh.com answered once.
		if err := w.refresh(r.Context()); err != nil {
			serveWebAppWaiting(rw)
			return
		}
		w.mu.RLock()
		build = w.build
		w.mu.RUnlock()
	}
	if isAppRoute(clean) {
		w.serveShell(rw, r)
		return
	}
	local, ok := w.localPath(build, clean)
	if !ok {
		http.NotFound(rw, r)
		return
	}
	if _, err := os.Stat(local); err != nil {
		if err := w.fetchTo(r.Context(), clean, local); err != nil {
			if errors.Is(err, errNotThere) {
				http.NotFound(rw, r)
			} else {
				http.Error(rw, "goonsesh.com did not answer", http.StatusBadGateway)
			}
			return
		}
	}
	if strings.HasPrefix(clean, "/static/") {
		rw.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		rw.Header().Set("Cache-Control", "no-cache")
	}
	file, err := os.Open(local)
	if err != nil {
		http.NotFound(rw, r)
		return
	}
	defer file.Close()
	info, _ := file.Stat()
	if kind := mime.TypeByExtension(path.Ext(clean)); kind != "" {
		rw.Header().Set("Content-Type", kind)
	}
	http.ServeContent(rw, r, path.Base(clean), info.ModTime(), file)
}

// isAppRoute: a page of the app (/, /post/abc, /mylibrary) rather than a file (/static/js/main.js,
// /manifest.json). The prerendered pages goonsesh.com keeps for crawlers are no use here.
func isAppRoute(clean string) bool {
	if clean == "/" || clean == "/index.html" || clean == "/"+webAppShellName {
		return true
	}
	return path.Ext(clean) == ""
}

func (w *WebApp) serveShell(rw http.ResponseWriter, r *http.Request) {
	w.mu.RLock()
	shell := w.shell
	w.mu.RUnlock()
	status := w.agent.Status()
	page := markShell(shell, status.ServerID, status.OwnerName, w.apiPort)
	rw.Header().Set("Content-Type", "text/html; charset=utf-8")
	rw.Header().Set("Cache-Control", "no-cache")
	http.ServeContent(rw, r, webAppShellName, time.Time{}, bytes.NewReader(page))
}

var headTag = regexp.MustCompile(`(?i)<head[^>]*>`)

// markShell tells the page it came from this computer, where the library answers on its host, and whose
// it is: a page signed in to another account says so (src/utils/computerRuntime.js in goonsesh's web
// app reads it). The owner's handle is no secret on the home network: the setup screen shows it too.
func markShell(shell []byte, serverID, owner string, apiPort int) []byte {
	mark, _ := json.Marshal(map[string]any{"serverId": serverID, "owner": owner, "port": apiPort})
	meta := []byte(`<meta name="goonsesh-computer" content="` + html.EscapeString(string(mark)) + `">`)
	at := headTag.FindIndex(shell)
	if at == nil {
		return append(meta, shell...)
	}
	page := make([]byte, 0, len(shell)+len(meta))
	page = append(page, shell[:at[1]]...)
	page = append(page, meta...)
	return append(page, shell[at[1]:]...)
}

// localPath is where a file of the build is kept: /static/ files once for every build, the rest per
// build. False for anything that could leave the folder.
func (w *WebApp) localPath(build, clean string) (string, bool) {
	if !strings.HasPrefix(clean, "/") || strings.Contains(clean, "..") || strings.ContainsRune(clean, '\\') {
		return "", false
	}
	if strings.HasPrefix(clean, "/static/") {
		return filepath.Join(w.dir, filepath.FromSlash(clean)), true
	}
	if !validBuildID(build) {
		return "", false
	}
	return filepath.Join(w.dir, "builds", build, "files", filepath.FromSlash(clean)), true
}

var errNotThere = errors.New("not on goonsesh.com")

func (w *WebApp) fetchTo(ctx context.Context, clean, local string) error {
	body, err := w.fetch(ctx, clean)
	if err != nil {
		return err
	}
	return writeFileAtomic(local, body)
}

// fetch gets one file of the build from goonsesh.com. A file goonsesh.com does not have comes back as
// its app page (every unknown path does there), which is no file: errNotThere.
func (w *WebApp) fetch(ctx context.Context, clean string) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, w.source+clean, nil)
	if err != nil {
		return nil, err
	}
	response, err := w.client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		return nil, errNotThere
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered %s", clean, response.Status)
	}
	isPage := strings.HasPrefix(response.Header.Get("Content-Type"), "text/html")
	if isPage && path.Ext(clean) != ".html" {
		return nil, errNotThere
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, webAppMaxFile+1))
	if err != nil {
		return nil, err
	}
	if len(body) > webAppMaxFile {
		return nil, fmt.Errorf("%s is too large", clean)
	}
	return body, nil
}

func writeFileAtomic(name string, body []byte) error {
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(name), ".part-*")
	if err != nil {
		return err
	}
	if _, err := temp.Write(body); err != nil {
		temp.Close()
		os.Remove(temp.Name())
		return err
	}
	if err := temp.Close(); err != nil {
		os.Remove(temp.Name())
		return err
	}
	return os.Rename(temp.Name(), name)
}

func serveWebAppWaiting(rw http.ResponseWriter) {
	rw.Header().Set("Content-Type", "text/html; charset=utf-8")
	rw.Header().Set("Cache-Control", "no-store")
	rw.Header().Set("Retry-After", "10")
	rw.WriteHeader(http.StatusServiceUnavailable)
	_, _ = io.WriteString(rw, `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width">`+
		`<title>Goonsesh</title><body style="font-family:system-ui,sans-serif;margin:24px">`+
		`<p>Goonsesh loads from goonsesh.com the first time. This computer can't reach it right now.</p>`+
		`<p><a href="">Try again</a></p></body>`)
}
