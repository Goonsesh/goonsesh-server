package goonsesh

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// A heartbeat whose connection is cut is sent once more at once, and counts when that one arrives:
// goonsesh's edge lets go of a connection that sat idle for the minute between two beats.
func TestHeartbeatIsSentAgainWhenTheConnectionIsCut(t *testing.T) {
	var calls atomic.Int32
	cut := int32(1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) <= atomic.LoadInt32(&cut) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"result": {"status": "ok", "fingerprints": true}}`))
	}))
	defer server.Close()
	agent := &Agent{opts: Options{APIBase: server.URL}, client: server.Client(), tunnelWake: make(chan struct{}, 1)}
	agent.state = &State{ServerID: "srv_test", SigningKey: vectorKey, OwnerUID: "u1", PairedAt: time.Now()}

	if err := agent.heartbeat(context.Background()); err != nil {
		t.Fatalf("one cut connection must not fail the beat: %v", err)
	}
	if calls.Load() != 2 || !agent.SharesFingerprints() {
		t.Errorf("calls %d, shares %v", calls.Load(), agent.SharesFingerprints())
	}

	// Goonsesh really away: two tries, then the error the loop waits on.
	calls.Store(0)
	atomic.StoreInt32(&cut, 99)
	if err := agent.heartbeat(context.Background()); err == nil || calls.Load() != 2 {
		t.Errorf("err %v after %d calls, want a failure after 2", err, calls.Load())
	}
}

// The connection to goonsesh is not kept as long as the pause between two heartbeats.
func TestApiConnectionsAreNotKeptForTheNextHeartbeat(t *testing.T) {
	transport, ok := apiTransport().(*http.Transport)
	if !ok || transport.IdleConnTimeout <= 0 || transport.IdleConnTimeout >= heartbeatInterval {
		t.Errorf("idle connections kept for %v, heartbeats every %v", transport.IdleConnTimeout, heartbeatInterval)
	}
}

// Until a heartbeat answers, "no photos on the screen" is not goonsesh's word: the app must not take
// the screen saver away at every start.
func TestScreenIsUndecidedUntilAHeartbeatAnswers(t *testing.T) {
	a := &Agent{}
	if a.ScreenDecided() || a.ScreenAllowed() {
		t.Fatalf("a fresh start: decided %v, allowed %v", a.ScreenDecided(), a.ScreenAllowed())
	}
	a.setPeers(nil, false)
	if !a.ScreenDecided() || a.ScreenAllowed() {
		t.Fatalf("goonsesh said no: decided %v, allowed %v", a.ScreenDecided(), a.ScreenAllowed())
	}
	a.setPeers(nil, true)
	if !a.ScreenDecided() || !a.ScreenAllowed() {
		t.Fatalf("goonsesh said yes: decided %v, allowed %v", a.ScreenDecided(), a.ScreenAllowed())
	}
}
