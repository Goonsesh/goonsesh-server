package api

import (
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/stashapp/stash/internal/manager/config"
)

// Stash's own pages and API (its UI, /graphql, its media routes) answer only this computer, under
// the name localhost, and never a page of another site, unless the member gave Stash a username and
// password (2026-12-01). Stash's own rule only keeps out the public internet: without a password it
// served every device on the same network, and its /graphql allowed every origin. A device in the
// same café Wi-Fi, or any website the member opened, could read the library and install and run a
// plugin from anywhere (installPackages, runPluginTask): code run on the member's computer. A name
// other than localhost is refused too, so a site cannot rebind its own name to 127.0.0.1.
//
// goonsesh's own routes (/goonsesh/...) are not affected: each checks a token goonsesh signed, and
// their cross-origin calls are limited to goonsesh's own pages (goonseshCORS).
//
// GOONSESH_STASH_ON_NETWORK=1 lets other devices of the home network in without a password (a NAS
// whose Stash pages are used from another computer); the origin check and the name check of the setup screen (localHostHeader) still hold.

const goonseshStashRefused = "Goonsesh Server's library pages open only on this computer, at localhost. To open them from another device, set a username and password in Stash's settings first."

// goonseshStashHasPassword: the member gave Stash a username and password (a variable for tests).
var goonseshStashHasPassword = func() bool { return config.GetInstance().HasCredentials() }

// goonseshStashAllowed says whether a request may reach Stash's own routes.
func goonseshStashAllowed(r *http.Request) bool {
	// Never for another site's page: a browser says where a request comes from.
	if origin := r.Header.Get("Origin"); origin != "" && !goonseshLoopbackURL(origin) {
		return false
	}
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		return false
	}
	// With a password, Stash's own sign-in decides (and other devices may come in).
	if goonseshStashHasPassword() {
		return true
	}
	if os.Getenv("GOONSESH_STASH_ON_NETWORK") == "1" {
		return localHostHeader(r.Host)
	}
	return goonseshFromThisComputer(r) && goonseshLoopbackHost(r.Host)
}

// goonseshFromThisComputer: the connection itself comes from this computer (not a header saying so).
func goonseshFromThisComputer(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// goonseshLoopbackHost: the name the request was sent to is this computer's own.
func goonseshLoopbackHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.Trim(strings.ToLower(host), "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// goonseshLoopbackURL: an origin on this computer (Stash's own UI, goonsesh as this computer serves it).
func goonseshLoopbackURL(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	return goonseshLoopbackHost(u.Host)
}

// goonseshRefuseStash answers a request Stash's routes may not see.
func goonseshRefuseStash(w http.ResponseWriter, r *http.Request) {
	httpError(w, r, goonseshStashRefused, http.StatusForbidden)
}
