package goonsesh

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"

	"github.com/stashapp/stash/pkg/logger"
)

// Live mode, for testing: when the web app's source is a goonsesh dev server on this computer
// (TARGET=preview: http://localhost:3000, `npm run dev:prod` or `release.sh web` in the goonsesh repo;
// TARGET=sim: the simulation's), nothing is kept. Every page and file is passed through to the dev
// server as it is now, its hot reload (a websocket) included, so a change in the goonsesh repo shows in
// this server's goonsesh at once, without a deploy. Pages still get this computer's mark.

// liveSource: the source is a dev server on this computer, never goonsesh.com.
func liveSource(source string) (*url.URL, bool) {
	u, err := url.Parse(source)
	if err != nil || u.Scheme != "http" {
		return nil, false
	}
	host := u.Hostname()
	if host == "localhost" {
		return u, true
	}
	ip := net.ParseIP(host)
	return u, ip != nil && ip.IsLoopback()
}

func newLiveProxy(target *url.URL) *httputil.ReverseProxy {
	proxy := httputil.NewSingleHostReverseProxy(target)
	direct := proxy.Director
	proxy.Director = func(r *http.Request) {
		direct(r)
		r.Host = target.Host // the dev server answers only to its own name
	}
	proxy.ErrorHandler = func(rw http.ResponseWriter, r *http.Request, err error) {
		logger.Infof("[goonsesh] web app (live from %s): %v", target, err)
		serveWebAppWaiting(rw)
	}
	return proxy
}

// serveLive answers from the dev server: pages marked, everything else as it comes.
func (w *WebApp) serveLive(rw http.ResponseWriter, r *http.Request, clean string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead || !isAppRoute(clean) {
		w.live.ServeHTTP(rw, r)
		return
	}
	shell, err := w.fetchLiveShell(r)
	if err != nil {
		logger.Infof("[goonsesh] web app (live from %s): %v", w.source, err)
		serveWebAppWaiting(rw)
		return
	}
	status := w.agent.Status()
	page := markShell(shell, status.ServerID, status.OwnerName, w.apiPort)
	rw.Header().Set("Content-Type", "text/html; charset=utf-8")
	rw.Header().Set("Cache-Control", "no-store")
	http.ServeContent(rw, r, webAppShellName, time.Time{}, bytes.NewReader(page))
}

// fetchLiveShell: the dev server's page for this route (it answers every route with its index).
func (w *WebApp) fetchLiveShell(r *http.Request) ([]byte, error) {
	request, err := http.NewRequestWithContext(r.Context(), http.MethodGet, w.source+"/", nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "text/html")
	response, err := w.client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	return io.ReadAll(io.LimitReader(response.Body, webAppMaxFile))
}
