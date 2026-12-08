package goonsesh

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fakeGoonseshSite serves a build the way goonsesh.com does: its files, and its app page for every path
// it does not have.
type fakeGoonseshSite struct {
	mu    sync.Mutex
	files map[string]string
	asked map[string]int
	down  bool
}

func (f *fakeGoonseshSite) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	f.asked[r.URL.Path]++
	if body, ok := f.files[r.URL.Path]; ok {
		if strings.HasSuffix(r.URL.Path, ".html") {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
		}
		_, _ = io.WriteString(w, body)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, f.files["/app.html"])
}

func (f *fakeGoonseshSite) count(p string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asked[p]
}

const buildOne = `<!doctype html><html><head><title>Goonsesh</title></head><body><script src="/static/js/main.aaaa1111.js"></script></body></html>`

func newWebAppTest(t *testing.T) (*WebApp, *fakeGoonseshSite) {
	t.Helper()
	source := &fakeGoonseshSite{asked: map[string]int{}, files: map[string]string{
		"/app.html":                   "",
		"/asset-manifest.json":        `{"files":{"main.js":"/static/js/main.aaaa1111.js","main.js.map":"/static/js/main.aaaa1111.js.map"}}`,
		"/static/js/main.aaaa1111.js": "console.log(1)",
		"/manifest.json":              `{"name":"Goonsesh"}`,
	}}
	source.files["/app.html"] = buildOne
	server := httptest.NewServer(source)
	t.Cleanup(server.Close)
	agent := &Agent{opts: Options{Port: 9977, WebPort: 9978, WebAppSource: server.URL}, state: &State{ServerID: "srv1", OwnerName: "alice"}}
	return NewWebApp(agent, t.TempDir()), source
}

func get(t *testing.T, handler http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, target, nil))
	return recorder
}

func TestEveryPageOfTheAppIsTheBuildsPageMarkedAsThisComputers(t *testing.T) {
	web, _ := newWebAppTest(t)
	for _, page := range []string{"/", "/post/abc", "/mylibrary", "/user/alice"} {
		answer := get(t, web, page)
		if answer.Code != http.StatusOK {
			t.Fatalf("%s: %d", page, answer.Code)
		}
		body := answer.Body.String()
		want := `<head><meta name="goonsesh-computer" content="{&#34;owner&#34;:&#34;alice&#34;,&#34;port&#34;:9977,&#34;serverId&#34;:&#34;srv1&#34;}"><title>`
		if !strings.Contains(body, want) {
			t.Fatalf("%s: page not marked:\n%s", page, body)
		}
		if got := answer.Header().Get("Cache-Control"); got != "no-cache" {
			t.Fatalf("%s: Cache-Control %q", page, got)
		}
	}
}

func TestANewBuildBringsItsStaticFilesBeforeItIsServed(t *testing.T) {
	web, source := newWebAppTest(t)
	if err := web.refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if source.count("/static/js/main.aaaa1111.js") != 1 {
		t.Fatal("main.js was not fetched with the build")
	}
	if source.count("/static/js/main.aaaa1111.js.map") != 0 {
		t.Fatal("source maps are no use here")
	}
	answer := get(t, web, "/static/js/main.aaaa1111.js")
	if answer.Body.String() != "console.log(1)" || !strings.Contains(answer.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("static file: %q %q", answer.Body.String(), answer.Header().Get("Cache-Control"))
	}
	if !strings.HasPrefix(answer.Header().Get("Content-Type"), "text/javascript") {
		t.Fatalf("Content-Type %q", answer.Header().Get("Content-Type"))
	}
	if source.count("/static/js/main.aaaa1111.js") != 1 {
		t.Fatal("a kept static file was fetched again")
	}
}

func TestOtherFilesComeTheFirstTimeABrowserAsks(t *testing.T) {
	web, source := newWebAppTest(t)
	for i := 0; i < 2; i++ {
		if answer := get(t, web, "/manifest.json"); answer.Body.String() != `{"name":"Goonsesh"}` {
			t.Fatalf("manifest: %d %q", answer.Code, answer.Body.String())
		}
	}
	if source.count("/manifest.json") != 1 {
		t.Fatalf("manifest fetched %d times", source.count("/manifest.json"))
	}
}

func TestAFileGoonseshDoesNotHaveIsNotFoundNotItsAppPage(t *testing.T) {
	web, _ := newWebAppTest(t)
	if answer := get(t, web, "/logo-gone.png"); answer.Code != http.StatusNotFound {
		t.Fatalf("got %d %q", answer.Code, answer.Body.String())
	}
	matches, _ := filepath.Glob(filepath.Join(web.dir, "builds", "*", "files", "logo-gone.png"))
	if len(matches) != 0 {
		t.Fatal("the app page was kept as a picture")
	}
}

func TestANewDeployIsTakenAndTheBuildBeforeItKept(t *testing.T) {
	web, source := newWebAppTest(t)
	if err := web.refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	first := web.build
	for i, next := range []string{"bbbb2222", "cccc3333"} {
		source.mu.Lock()
		source.files["/app.html"] = strings.Replace(buildOne, "aaaa1111", next, 1)
		source.files["/asset-manifest.json"] = `{"files":{"main.js":"/static/js/main.` + next + `.js"}}`
		source.files["/static/js/main."+next+".js"] = "console.log(" + next + ")"
		source.mu.Unlock()
		if err := web.refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(web.shell), "aaaa1111") {
			t.Fatalf("deploy %d not taken", i)
		}
	}
	builds, _ := os.ReadDir(filepath.Join(web.dir, "builds"))
	if len(builds) != webAppKeptBuilds {
		t.Fatalf("%d builds kept, want %d", len(builds), webAppKeptBuilds)
	}
	if _, err := os.Stat(filepath.Join(web.dir, "builds", first)); err == nil {
		t.Fatal("the oldest build was kept")
	}
	// After a restart the build served last comes back without asking goonsesh.com.
	again := NewWebApp(web.agent, filepath.Dir(web.dir))
	if again.build != web.build {
		t.Fatalf("restart serves %q, want %q", again.build, web.build)
	}
}

func TestTheFirstStartWithoutGoonseshSaysSo(t *testing.T) {
	web, source := newWebAppTest(t)
	source.mu.Lock()
	source.down = true
	source.mu.Unlock()
	answer := get(t, web, "/")
	if answer.Code != http.StatusServiceUnavailable || !strings.Contains(answer.Body.String(), "can't reach it") {
		t.Fatalf("got %d %q", answer.Code, answer.Body.String())
	}
}

func TestNothingOutsideTheFolder(t *testing.T) {
	web, _ := newWebAppTest(t)
	for _, p := range []string{"/../secret", "/static/..\\x.js", "static/x.js"} {
		if _, ok := web.localPath("0123456789abcdef", p); ok {
			t.Fatalf("%q was given a place", p)
		}
	}
}

func TestThePageThisComputerServesMayAskItsLibrary(t *testing.T) {
	agent := &Agent{opts: Options{Port: 9977, WebPort: 9978, PublicURL: "http://192.168.7.7:9977", AllowedOrigins: []string{"https://goonsesh.com"}}}
	allowed := map[string]bool{
		"https://goonsesh.com":     true,
		"http://localhost:9978":    true,
		"http://192.168.7.7:9978":  true,
		"http://192.168.7.8:9978":  false, // another machine's page
		"http://192.168.7.7:9979":  false, // another port on this one
		"http://evil.example:9978": false,
		"https://192.168.7.7:9978": false,
	}
	for origin, want := range allowed {
		if got := agent.AllowedOrigin(origin); got != want {
			t.Errorf("%s: %v, want %v", origin, got, want)
		}
	}
	off := &Agent{opts: Options{Port: 9977, PublicURL: "http://192.168.7.7:9977"}}
	if off.AllowedOrigin("http://192.168.7.7:9978") {
		t.Error("with the web app off its port is nobody's")
	}
	if u, _ := url.Parse("http://192.168.7.7:9978"); !agent.servesWebAppAt(u) {
		t.Error("servesWebAppAt")
	}
}

func TestALiveDevServerIsPassedThroughAsItIsNowNothingKept(t *testing.T) {
	source := &fakeGoonseshSite{asked: map[string]int{}, files: map[string]string{
		"/app.html":            buildOne,
		"/static/js/bundle.js": "console.log(1)",
	}}
	server := httptest.NewServer(source)
	t.Cleanup(server.Close)
	dir := t.TempDir()
	agent := &Agent{opts: Options{Port: 9977, WebPort: 9978, WebAppSource: server.URL, WebAppLive: true}, state: &State{ServerID: "srv1", OwnerName: "alice"}}
	web := NewWebApp(agent, dir)
	page := get(t, web, "/mylibrary")
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `name="goonsesh-computer"`) {
		t.Fatalf("page not marked: %d %s", page.Code, page.Body.String())
	}
	if body := get(t, web, "/static/js/bundle.js").Body.String(); body != "console.log(1)" {
		t.Fatalf("file: %q", body)
	}
	source.mu.Lock()
	source.files["/static/js/bundle.js"] = "console.log(2)"
	source.files["/app.html"] = strings.Replace(buildOne, "Goonsesh", "Changed", 1)
	source.mu.Unlock()
	if body := get(t, web, "/static/js/bundle.js").Body.String(); body != "console.log(2)" {
		t.Fatalf("a change in the dev server not shown: %q", body)
	}
	if body := get(t, web, "/").Body.String(); !strings.Contains(body, "Changed") {
		t.Fatalf("page change not shown: %s", body)
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, "webapp")); len(entries) != 0 {
		t.Fatalf("live mode kept files: %v", entries)
	}
}

func TestOnlyADevServerOnThisComputerIsEverLive(t *testing.T) {
	for source, want := range map[string]bool{
		"http://localhost:3000": true, "http://127.0.0.1:3001": true, "http://[::1]:3000": true,
		"https://goonsesh.com": false, "http://192.168.0.2:3000": false, "https://localhost:3000": false,
	} {
		if _, got := liveSource(source); got != want {
			t.Errorf("%s: %v", source, got)
		}
	}
}
