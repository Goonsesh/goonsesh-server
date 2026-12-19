package api

import (
	"context"
	"database/sql"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stashapp/stash/internal/goonsesh"
	"github.com/stashapp/stash/internal/manager/config"
)

func TestTheSetupScreenTakesOnlyNamesOfTheHomeNetwork(t *testing.T) {
	for host, want := range map[string]bool{
		"localhost:9977": true, "127.0.0.1:9977": true, "[::1]:9977": true, "192.168.0.2:9977": true,
		"100.115.87.92:9977": true, "nas:9977": true, "nas.local:9977": true, "NAS.Local.": true,
		"server.home.arpa": true, "box.lan:9977": true,
		"": false, "8.8.8.8:9977": false, "evil.example:9977": false, "local.evil.example": false,
		"nas.local.evil.example:9977": false,
	} {
		if got := localHostHeader(host); got != want {
			t.Errorf("localHostHeader(%q) = %v, want %v", host, got, want)
		}
	}
}

// The app shows its setup on its own computer only: another device on the network could otherwise
// sign a server that is not signed in yet in to its own account. A server without a window has no
// screen of its own, so it lets the local network in.
func TestTheAppsSetupScreenIsForItsOwnComputer(t *testing.T) {
	t.Cleanup(func() { goonsesh.SetAppMode(false) })
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	handler := goonseshLocalOnly(goonseshSetupOnThisComputer(ok))
	// What a television in the house reaches (goonsesh_tv_stream.go): the local network's rule alone.
	device := goonseshLocalOnly(ok)
	askDevice := func(from, host string) int {
		req := httptest.NewRequest(http.MethodGet, "/tv", nil)
		req.Host = host
		req = req.WithContext(context.WithValue(req.Context(), IPCtxKey, net.ParseIP(from)))
		rec := httptest.NewRecorder()
		device.ServeHTTP(rec, req)
		return rec.Code
	}
	ask := func(from, host string) int {
		req := httptest.NewRequest(http.MethodGet, goonseshSetupPath+"/state", nil)
		req.Host = host
		req = req.WithContext(context.WithValue(req.Context(), IPCtxKey, net.ParseIP(from)))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}

	goonsesh.SetAppMode(true)
	// The app keeps its setup to itself, and still lets the television in.
	if code := askDevice("192.168.0.9", "192.168.0.2:9977"); code != http.StatusOK {
		t.Errorf("a television in the house, while the app runs: %d", code)
	}
	if code := askDevice("203.0.113.9", "192.168.0.2:9977"); code != http.StatusForbidden {
		t.Errorf("a device from the internet: %d", code)
	}
	if code := ask("127.0.0.1", "localhost:9977"); code != http.StatusOK {
		t.Errorf("the app, on its own computer: %d", code)
	}
	if code := ask("192.168.0.7", "192.168.0.2:9977"); code != http.StatusForbidden {
		t.Errorf("the app, from another device: %d", code)
	}

	goonsesh.SetAppMode(false)
	if code := ask("192.168.0.7", "192.168.0.2:9977"); code != http.StatusOK {
		t.Errorf("a server without a window, from another device: %d", code)
	}
	if code := ask("203.0.113.9", "192.168.0.2:9977"); code != http.StatusForbidden {
		t.Errorf("from the internet: %d", code)
	}
	if code := ask("192.168.0.7", "rebind.example:9977"); code != http.StatusForbidden {
		t.Errorf("under a public name: %d", code)
	}
}

// Bringing a Stash library over: a folder that is not on this computer needs a place or is left
// out, a Stash newer than this server is refused, and a try that did not finish does not block the
// next. The pictures and previews are never used where Stash keeps them.
func TestBringingAStashLibraryOver(t *testing.T) {
	stash, data := t.TempDir(), t.TempDir()
	here, elsewhere := filepath.Join(stash, "videos"), filepath.Join(stash, "moved")
	for _, dir := range []string{here, elsewhere} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	db, err := sql.Open("sqlite3ex", filepath.Join(stash, "stash-go.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"CREATE TABLE scenes (id INTEGER PRIMARY KEY)",
		"CREATE TABLE schema_migrations (version INTEGER, dirty INTEGER)",
		"INSERT INTO schema_migrations VALUES (70, 0)",
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	config := "stash:\n  - path: " + here + "\n  - path: /not-on-this-computer\n    excludeimage: true\n"
	if err := os.WriteFile(filepath.Join(stash, "config.yml"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOONSESH_STASH_CONFIG", filepath.Join(stash, "config.yml"))
	t.Setenv("GOONSESH_DATA_DIR", data)

	if _, _, err := setupInputFor(setupFinishInput{Mode: "stash"}, 69); err == nil {
		t.Fatal("took a Stash newer than this server")
	}
	if _, _, err := setupInputFor(setupFinishInput{Mode: "stash"}, 70); err == nil {
		t.Fatal("took a library with a folder nobody placed")
	}
	if _, err := os.Stat(filepath.Join(data, goonseshDatabaseName)); err == nil {
		t.Fatal("a refused try left a database behind")
	}

	// What an earlier try left is no obstacle.
	if err := os.WriteFile(filepath.Join(data, goonseshDatabaseName), []byte("half"), 0o644); err != nil {
		t.Fatal(err)
	}
	input, plan, err := setupInputFor(setupFinishInput{Mode: "stash", Moved: map[string]string{"/not-on-this-computer": elsewhere}}, 70)
	if err != nil || plan == nil {
		t.Fatalf("placed folder: %v", err)
	}
	if err := bringGoonseshLibrary(context.Background(), &input, plan, 70); err != nil {
		t.Fatalf("bringing the library: %v", err)
	}
	if goonsesh.DatabaseSchema(filepath.Join(data, goonseshDatabaseName)) != 70 {
		t.Fatal("the library's database did not come along")
	}
	if len(input.Stashes) != 2 || input.Stashes[1].Path != elsewhere || !input.Stashes[1].ExcludeImage {
		t.Fatalf("folders = %+v", input.Stashes)
	}
	if input.GeneratedLocation != "" || input.BlobsLocation != "" {
		t.Fatalf("Stash's own folders are used in place: %q %q", input.GeneratedLocation, input.BlobsLocation)
	}

	input, _, err = setupInputFor(setupFinishInput{Mode: "stash", Moved: map[string]string{"/not-on-this-computer": ""}}, 70)
	if err != nil || len(input.Stashes) != 1 || input.Stashes[0].Path != here {
		t.Fatalf("left out: %v, %+v", err, input.Stashes)
	}
}

// A fresh library reads a folder's photos too, unless the member says no at setup.
func TestSetupInputForFreshPhotos(t *testing.T) {
	t.Setenv("GOONSESH_DATA_DIR", t.TempDir())
	folder := t.TempDir()
	no := false
	for name, tc := range map[string]struct {
		photos  *bool
		exclude bool
	}{"left out": {nil, false}, "no": {&no, true}} {
		input, _, err := setupInputFor(setupFinishInput{Mode: "fresh", Folders: []string{folder}, Photos: tc.photos}, 70)
		if err != nil || len(input.Stashes) != 1 {
			t.Fatalf("%s: %v %+v", name, err, input.Stashes)
		}
		if input.Stashes[0].ExcludeImage != tc.exclude || input.Stashes[0].ExcludeVideo {
			t.Fatalf("%s: folder = %+v", name, input.Stashes[0])
		}
	}
}

// Set up but not signed in: "/" leads to the setup screen, which asks for the sign-in, instead of
// Stash's own pages (a tester skipped the sign-in that way, 2026-12-04). Signed in, "/" is Stash's
// again; Stash's other pages are never moved; and nobody is sent to a screen that would refuse them.
func TestAServerNotSignedInOpensOnItsSignIn(t *testing.T) {
	config.InitializeEmpty() // set up: not a new system
	t.Cleanup(func() { goonsesh.SetAppMode(false) })
	redirected := func(path, from, host string, paired bool) bool {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = host
		req.RemoteAddr = net.JoinHostPort(from, "50000")
		rec := httptest.NewRecorder()
		if !goonseshNewSystemRedirect(rec, req, paired) {
			return false
		}
		if got := rec.Header().Get("Location"); got != goonseshSetupPath {
			t.Errorf("%s from %s went to %q", path, from, got)
		}
		return true
	}

	goonsesh.SetAppMode(false) // a server without a window
	if !redirected("/", "192.168.0.7", "192.168.0.2:9977", false) {
		t.Error("not signed in: / from the home network stayed on Stash")
	}
	if !redirected("/", "127.0.0.1", "localhost:9977", false) {
		t.Error("not signed in: / on the computer itself stayed on Stash")
	}
	if redirected("/", "192.168.0.7", "192.168.0.2:9977", true) {
		t.Error("signed in: / was moved")
	}
	if redirected("/scenes", "127.0.0.1", "localhost:9977", false) {
		t.Error("Stash's own pages were moved")
	}
	if redirected("/", "203.0.113.9", "192.168.0.2:9977", false) {
		t.Error("a device from the internet was sent to the setup")
	}
	if redirected("/", "192.168.0.7", "rebind.example:9977", false) {
		t.Error("a public name was sent to the setup")
	}

	goonsesh.SetAppMode(true) // the app: its setup answers its own computer only
	if !redirected("/", "127.0.0.1", "localhost:9977", false) {
		t.Error("the app, not signed in: / on its own computer stayed on Stash")
	}
	if redirected("/", "192.168.0.7", "192.168.0.2:9977", false) {
		t.Error("the app sent another device to a setup screen that refuses it")
	}
}
