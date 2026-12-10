package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// The tests have no library folders (no config): GoonseshTV's tests stand on a computer that keeps a
// library of its own, unless one says otherwise.
func init() {
	goonseshTvLibraryHere = func() bool { return true }
}

// A computer that uses another computer's library has no GoonseshTV of its own, whatever its
// switches say: its stream's page and playlist send a TV to that computer's, and its other
// addresses are not found.
func TestTheTvIsOffWhereTheLibraryIsAnotherComputers(t *testing.T) {
	b := goonseshBoard
	b.mu.Lock()
	savedTv, savedStream := b.tv, b.tvStream
	b.tv, b.tvStream = true, true
	b.mu.Unlock()
	savedHere, savedThere := goonseshTvLibraryHere, goonseshTvElsewhere
	t.Cleanup(func() {
		b.mu.Lock()
		b.tv, b.tvStream = savedTv, savedStream
		b.mu.Unlock()
		goonseshTvLibraryHere, goonseshTvElsewhere = savedHere, savedThere
	})
	if !goonseshTvOn() || !goonseshTvStreamOn() {
		t.Fatal("with a library here and both switches on, GoonseshTV is off")
	}

	goonseshTvLibraryHere = func() bool { return false }
	goonseshTvElsewhere = func() string { return "http://192.168.0.2:9977/tv" }
	if goonseshTvOn() || goonseshTvStreamOn() {
		t.Fatal("using another computer's library, GoonseshTV is still on here")
	}
	handler := goonseshTvStreamOnly(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	ask := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}
	for path, want := range map[string]string{
		"/tv":             "http://192.168.0.2:9977/tv",
		"/tv.m3u8?from=7": "http://192.168.0.2:9977/tv.m3u8?from=7",
	} {
		if rec := ask(path); rec.Code != http.StatusFound || rec.Header().Get("Location") != want {
			t.Fatalf("%s answered %d at %q, want %s", path, rec.Code, rec.Header().Get("Location"), want)
		}
	}
	if rec := ask("/tv/now"); rec.Code != http.StatusNotFound {
		t.Fatalf("/tv/now answered %d", rec.Code)
	}
	goonseshTvElsewhere = func() string { return "" }
	if rec := ask("/tv"); rec.Code != http.StatusNotFound {
		t.Fatalf("with no computer to send it to, /tv answered %d", rec.Code)
	}

	// That computer's address on the home network: not the relay, not this computer.
	urls := []string{"https://relay.goonsesh.com/s/abc", "http://127.0.0.1:9977", "http://192.168.0.2:9977/"}
	if got := goonseshTvHomeAddress(urls); got != "http://192.168.0.2:9977/tv" {
		t.Fatalf("the home address is %q", got)
	}
	if got := goonseshTvHomeAddress(urls[:2]); got != "" {
		t.Fatalf("without one on the home network: %q", got)
	}
}

// GoonseshTV is on until the member switches it off, the choice is kept, and the
// status says so for goonsesh.com.
func TestGoonseshTvIsOnUntilSwitchedOff(t *testing.T) {
	b := goonseshBoard
	b.mu.Lock()
	savedTv, savedPath := b.tv, b.settings
	b.mu.Unlock()
	t.Cleanup(func() {
		b.mu.Lock()
		b.tv, b.settings = savedTv, savedPath
		b.mu.Unlock()
	})

	dir := t.TempDir()
	b.mu.Lock()
	b.tv = true
	b.mu.Unlock()
	loadGoonseshSettings(dir) // nothing chosen yet: on
	reached := false
	handler := goonseshTvOnly(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		w.WriteHeader(http.StatusNoContent)
	}))
	ask := func() int {
		reached = false
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/goonsesh/api/tv", nil))
		return recorder.Code
	}
	if code := ask(); code != http.StatusNoContent || !reached {
		t.Fatalf("GoonseshTV is on by default, answered %d", code)
	}

	if err := b.setTV(false); err != nil {
		t.Fatal(err)
	}
	if code := ask(); code != http.StatusNotFound || reached {
		t.Fatalf("switched off, GoonseshTV answered %d (reached: %v)", code, reached)
	}
	raw, err := os.ReadFile(filepath.Join(dir, goonseshSettingsFile))
	if err != nil {
		t.Fatal(err)
	}
	var kept goonseshSettings
	if err := json.Unmarshal(raw, &kept); err != nil || kept.TV == nil || *kept.TV {
		t.Fatalf("the choice is not kept: %s", raw)
	}

	// A restart reads it back.
	b.mu.Lock()
	b.tv = true
	b.mu.Unlock()
	loadGoonseshSettings(dir)
	if goonseshTvOn() {
		t.Fatal("GoonseshTV came back on after a restart")
	}
}
