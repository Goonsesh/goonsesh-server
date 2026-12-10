package api

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/stashapp/stash/internal/goonsesh"
)

func TestTheLibraryAnswersAPageOnAnotherOriginButTheSetupScreenDoesNot(t *testing.T) {
	agent := goonsesh.New(goonsesh.Options{
		AllowedOrigins: []string{"https://goonsesh.com"},
		StatePath:      filepath.Join(t.TempDir(), "goonsesh.json"),
	})
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	r := chi.NewRouter()
	r.Use(goonseshCORSExceptSetup(agent))
	r.Get(goonseshPrefix+"/api/scenes", ok)
	r.Get(goonseshPrefix+"/setup/state", ok)

	ask := func(method, path, origin string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Origin", origin)
		if method == http.MethodOptions {
			req.Header.Set("Access-Control-Request-Method", http.MethodGet)
			req.Header.Set("Access-Control-Request-Headers", "authorization")
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// The browser's preflight before the library request with the token header.
	pre := ask(http.MethodOptions, goonseshPrefix+"/api/scenes?page=1&per_page=20", "http://localhost:3000")
	if pre.Code >= 300 || pre.Header().Get("Access-Control-Allow-Origin") != "http://localhost:3000" {
		t.Fatalf("preflight: %d, allow-origin %q", pre.Code, pre.Header().Get("Access-Control-Allow-Origin"))
	}
	if got := ask(http.MethodGet, goonseshPrefix+"/api/scenes", "https://goonsesh.com").Header().Get("Access-Control-Allow-Origin"); got != "https://goonsesh.com" {
		t.Fatalf("library request allow-origin %q", got)
	}
	if got := ask(http.MethodGet, goonseshPrefix+"/api/scenes", "https://evil.example").Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("a foreign page got allow-origin %q", got)
	}
	if got := ask(http.MethodOptions, goonseshPrefix+"/setup/state", "https://goonsesh.com").Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("the setup screen answered another origin: %q", got)
	}
}

// goonsesh.com reads who answers on an address before it sends a token there, so no token is needed
// and only goonsesh.com's own pages may read the answer.
func TestTheIdentityAnswersWithoutAToken(t *testing.T) {
	agent := goonsesh.New(goonsesh.Options{
		AllowedOrigins: []string{"https://goonsesh.com"},
		StatePath:      filepath.Join(t.TempDir(), "goonsesh.json"),
	})
	r := chi.NewRouter()
	r.Use(goonseshCORSExceptSetup(agent))
	r.Get(goonseshPrefix+"/identity", goonseshIdentity(agent))

	ask := func(origin string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, goonseshPrefix+"/identity", nil)
		req.Header.Set("Origin", origin)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}
	answer := ask("https://goonsesh.com")
	if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), "serverId") {
		t.Fatalf("identity: %d %s", answer.Code, answer.Body.String())
	}
	if got := answer.Header().Get("Access-Control-Allow-Origin"); got != "https://goonsesh.com" {
		t.Fatalf("goonsesh.com may not read it: allow-origin %q", got)
	}
	if got := ask("https://evil.example").Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("a foreign page may read it: allow-origin %q", got)
	}
}

func TestSigningInAndTheLibraryOpenGoonseshOnThisComputerInAnyBrowser(t *testing.T) {
	agent := goonsesh.New(goonsesh.Options{
		WebBase:   "https://goonsesh.com",
		Port:      9977,
		WebPort:   9978,
		PublicURL: "http://192.168.7.7:9977",
		StatePath: filepath.Join(t.TempDir(), "goonsesh.json"),
	})
	cases := []struct {
		name, url, target string
		loopback          bool
		host, want        string
	}{
		// Signing in is on goonsesh.com, where the member is signed in already; the page is told
		// where goonsesh as this computer serves it is, for its fallback.
		{"this computer, signing in", "https://goonsesh.com/mylibrary?connect=abc", "signin", true, "localhost",
			"https://goonsesh.com/mylibrary?computerHere=http%3A%2F%2Flocalhost%3A9978&connect=abc"},
		{"this computer, the library", "https://goonsesh.com/mylibrary", "library", true, "localhost",
			"http://localhost:9978/mylibrary"},
		{"a phone at home, at the address it reached the server by", "https://goonsesh.com/mylibrary?connect=abc", "signin", false, "192.168.7.7",
			"https://goonsesh.com/mylibrary?computerHere=http%3A%2F%2F192.168.7.7%3A9978&connect=abc"},
		// A Host header can say anything: only this computer's own addresses get the link.
		{"a host that is not this computer", "https://goonsesh.com/mylibrary?connect=abc", "signin", false, "evil.example",
			"https://goonsesh.com/mylibrary?connect=abc"},
		// Account pages stay where their mails lead.
		{"reset", "https://goonsesh.com/betaaccess/reset-password", "reset", true, "localhost",
			"https://goonsesh.com/betaaccess/reset-password"},
		{"no link yet", "", "signin", true, "localhost", ""},
	}
	for _, c := range cases {
		if got := onThisComputer(agent, c.url, c.target, c.loopback, c.host); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
	off := goonsesh.New(goonsesh.Options{WebBase: "https://goonsesh.com", StatePath: filepath.Join(t.TempDir(), "goonsesh.json")})
	if got := onThisComputer(off, "https://goonsesh.com/mylibrary", "library", true, "localhost"); got != "https://goonsesh.com/mylibrary" {
		t.Errorf("web app off: %s", got)
	}
}

func TestTheHostAskedForWithoutItsPort(t *testing.T) {
	for host, want := range map[string]string{"192.168.0.2:9977": "192.168.0.2", "localhost": "localhost", "[::1]:9977": "::1"} {
		r := httptest.NewRequest(http.MethodGet, "/goonsesh/setup/state", nil)
		r.Host = host
		if got := requestHostname(r); got != want {
			t.Errorf("%s: %s, want %s", host, got, want)
		}
	}
}
