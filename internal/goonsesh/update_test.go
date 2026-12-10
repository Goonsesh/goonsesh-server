package goonsesh

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWhichVersionIsNewer(t *testing.T) {
	for _, test := range []struct {
		latest, current string
		want            bool
	}{
		{"0.2.0", "0.1.9", true},
		{"0.2.0", "0.2.0", false},
		{"0.1.10", "0.1.9", true},
		{"v0.2", "0.1.9 - Unofficial Build", true},
		{"0.2.0", "0.2.0-preview.202611221200", false},
		{"0.2.17", "0.2.17-rc10", true}, // a release candidate is told when its release is out
		{"0.2.17", "0.2.17~rc10", true},
		{"0.2.17-rc11", "0.2.17-rc10", false},
		{"0.2.17", "0.2.18-rc1", false},
		{"0.2.0", "0.3.0", false},
		{"1.0", "0.9.9", true},
		{"0.2.0", "unknown - Unofficial Build", false}, // a development build
		{"", "0.1.9", false},
		{"soon", "0.1.9", false},
	} {
		if got := NewerVersion(test.latest, test.current); got != test.want {
			t.Errorf("NewerVersion(%q, %q) = %v", test.latest, test.current, got)
		}
	}
}

func TestANewerVersionIsToldAndItsPageStaysOnGoonsesh(t *testing.T) {
	answer, contentType := `{"version": "v0.2.0", "page": "https://elsewhere.example/get", "notes": "Metadata for everybody."}`, "application/json"
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != updateFile {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write([]byte(answer))
	}))
	defer server.Close()
	t.Cleanup(func() { updates.latest = nil })
	agent := &Agent{opts: Options{WebBase: server.URL, Version: "0.1.9"}}

	agent.checkUpdate(context.Background())
	update := agent.Update()
	if update == nil || update.Version != "0.2.0" || update.Notes == "" {
		t.Fatalf("update = %+v", update)
	}
	if update.Page != server.URL {
		t.Errorf("a page on another site was kept: %q", update.Page)
	}

	answer = `{"version": "0.2.0", "page": "` + server.URL + `/server"}`
	agent.checkUpdate(context.Background())
	if update := agent.Update(); update == nil || update.Page != server.URL+"/server" {
		t.Errorf("goonsesh's own page: %+v", update)
	}

	// This version, an older one, nothing published yet, or the site's app in place of the file: no update.
	for _, body := range []string{`{"version": "0.1.9"}`, `{"version": "0.1.0"}`, `{"version": ""}`, `{}`} {
		answer = body
		agent.checkUpdate(context.Background())
		if update := agent.Update(); update != nil {
			t.Errorf("%s: told to update to %+v", body, update)
		}
	}
	answer, contentType = `{"version": "9.9.9"}`, "text/html"
	agent.checkUpdate(context.Background())
	if agent.Update() != nil {
		t.Error("the site's page was read as the file")
	}
}
