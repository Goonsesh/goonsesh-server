package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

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
