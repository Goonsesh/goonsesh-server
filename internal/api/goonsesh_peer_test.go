package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stashapp/stash/internal/goonsesh"
)

// A peer's token goes only to an address that says it is that computer: a hotel's 192.168.0.2 is
// somebody else, who must not collect a token to use through the relay.
func TestPeerTokenGoesOnlyToThatComputer(t *testing.T) {
	stranger, tokensToStranger := fakePeer(t, "someone-else")
	home, tokensHome := fakePeer(t, "srv-home")
	peer := goonsesh.Peer{ServerID: "srv-home", Token: "secret-token", URLs: []string{stranger.URL, home.URL}}

	data, status, err := goonseshPeerGet(context.Background(), peer, "/goonsesh/api/screen/photos")
	if err != nil || status != http.StatusOK || string(data) != "photos" {
		t.Fatalf("got %q %d %v", data, status, err)
	}
	if tokensToStranger.Load() != 0 {
		t.Fatalf("the token went to another computer %d times", tokensToStranger.Load())
	}
	if tokensHome.Load() != 1 {
		t.Fatalf("the home computer got the token %d times", tokensHome.Load())
	}

	// Only a stranger answers: no token, an error.
	alone := goonsesh.Peer{ServerID: "srv-home", Token: "secret-token", URLs: []string{stranger.URL}}
	if _, _, err := goonseshPeerGet(context.Background(), alone, "/goonsesh/api/screen/photos"); err == nil {
		t.Fatal("a stranger's address was taken for the computer")
	}
	if tokensToStranger.Load() != 0 {
		t.Fatal("the token went to a stranger")
	}
}

func fakePeer(t *testing.T, serverID string) (*httptest.Server, *atomic.Int32) {
	var tokens atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			tokens.Add(1)
		}
		if r.URL.Path == "/goonsesh/identity" {
			_ = json.NewEncoder(w).Encode(map[string]string{"serverId": serverID})
			return
		}
		_, _ = w.Write([]byte("photos"))
	}))
	t.Cleanup(server.Close)
	return server, &tokens
}

// Another computer's token reads photos for its screen and nothing else of this one.
func TestPeerTokenReadsOnlyScreenPhotos(t *testing.T) {
	member, peer, odd := &goonsesh.SessionClaims{}, &goonsesh.SessionClaims{Use: goonsesh.TokenUsePeer}, &goonsesh.SessionClaims{Use: "tunnel"}
	cases := []struct {
		method, path string
		peer         bool
	}{
		{"GET", "/goonsesh/api/screen/photo", true},
		{"GET", "/goonsesh/api/screen/count", true},
		{"GET", "/goonsesh/api/names", true},
		{"POST", "/goonsesh/api/screen", false},
		{"GET", "/goonsesh/api/scenes", false},
		{"POST", "/goonsesh/api/scenes/edit", false},
		{"GET", "/goonsesh/api/folders", false},
		{"GET", "/goonsesh/api/screen/photo/../../folders", false},
	}
	for _, c := range cases {
		r := httptest.NewRequest(c.method, c.path, nil)
		if !goonseshTokenMay(member, r) {
			t.Errorf("the member's own token was refused for %s %s", c.method, c.path)
		}
		if got := goonseshTokenMay(peer, r); got != c.peer {
			t.Errorf("peer token for %s %s: %v, want %v", c.method, c.path, got, c.peer)
		}
		if goonseshTokenMay(odd, r) {
			t.Errorf("a token for something else was let through for %s %s", c.method, c.path)
		}
	}
}
