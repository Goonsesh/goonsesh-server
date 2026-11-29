package goonsesh

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A report of source links is the text that was signed: goonsesh checks the signature over exactly
// what arrives, and answers per video.
func TestSourceLinksAreSentSignedAsText(t *testing.T) {
	var got struct {
		Data struct {
			ServerID string `json:"serverId"`
			Payload  string `json:"payload"`
			TS       int64  `json:"ts"`
			Sig      string `json:"sig"`
		} `json:"data"`
	}
	answer := `{"result": {"status": "ok", "results": {"9": "stored", "12": "no-row"}}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/home_server_put_links" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(answer))
	}))
	defer server.Close()
	agent := &Agent{opts: Options{APIBase: server.URL}, client: server.Client()}
	agent.state = &State{ServerID: "srv_test", SigningKey: vectorKey, OwnerUID: "u1", PairedAt: time.Now()}
	agent.fingerprints = true

	status, results, err := agent.SendLinks(context.Background(), []SceneLinks{
		{SceneID: 9, URLs: []string{"https://studio.example/scenes/x?a=1&b=2"}, Meta: SceneMeta{Title: "Poolside", Date: "2024-05-06", Performers: []string{"Ann"}}},
		{SceneID: 12, URLs: []string{}},
	})
	if err != nil || status != "ok" || results["9"] != "stored" || results["12"] != "no-row" {
		t.Fatalf("status %q, results %v, err %v", status, results, err)
	}
	want, _ := LinksSignature(vectorKey, "srv_test", got.Data.TS, got.Data.Payload)
	if got.Data.ServerID != "srv_test" || got.Data.Sig != want || got.Data.Sig == "" {
		t.Errorf("signature %q over the payload sent, want %q", got.Data.Sig, want)
	}
	var sent struct {
		Links []SceneLinks `json:"links"`
	}
	if err := json.Unmarshal([]byte(got.Data.Payload), &sent); err != nil || len(sent.Links) != 2 ||
		sent.Links[0].URLs[0] != "https://studio.example/scenes/x?a=1&b=2" || sent.Links[1].URLs == nil {
		t.Errorf("payload %q (%v)", got.Data.Payload, err)
	}
	// What the video is goes along; a video that says nothing still says so ("meta":{}), so that
	// goonsesh can tell it from a server that never reported any of it.
	if sent.Links[0].Meta.Title != "Poolside" || sent.Links[0].Meta.Date != "2024-05-06" || sent.Links[0].Meta.Performers[0] != "Ann" ||
		!strings.Contains(got.Data.Payload, `{"sceneId":12,"urls":[],"meta":{}}`) {
		t.Errorf("payload %q", got.Data.Payload)
	}

	// Switched off on goonsesh: the server stops sending.
	answer = `{"result": {"status": "off"}}`
	if status, _, err := agent.SendLinks(context.Background(), []SceneLinks{{SceneID: 9}}); err != nil || status != "off" || agent.SharesFingerprints() {
		t.Errorf("off: %q, %v, still sharing %v", status, err, agent.SharesFingerprints())
	}
	agent.state = nil
	if status, _, _ := agent.SendLinks(context.Background(), nil); status != "unpaired" {
		t.Errorf("unpaired: %q", status)
	}
}
