package goonsesh

import (
	"strings"
	"sync"
	"time"
)

// The member's other computers (2026-11-30): a Mac need not keep a library of its own when the
// member's PC has one. A server can use another one's library for the photos on its own screen. goonsesh.com knows which
// computers belong to the same member; a server that asks for them in its heartbeat gets each of
// the others with the addresses it reported and a session token signed with THAT server's key, for
// the same owner — exactly what a browser of the member gets (get_home_server_session). The other
// server checks that token like any other; nothing else is trusted between computers.

// Peer is another computer of the same member.
type Peer struct {
	ServerID string `json:"serverId"`
	Name     string `json:"name"`
	// Its addresses, the home network's first; the relay last, where the owner has it.
	URLs           []string `json:"urls"`
	Token          string   `json:"token"`
	TokenExpiresAt int64    `json:"tokenExpiresAt"`
	Online         bool     `json:"online"`
	// Whether it keeps a library of its own (false: it uses another computer's, like this one may).
	Library bool `json:"library"`
}

var heartbeatHooks struct {
	sync.RWMutex
	ownLibrary func() bool
	wantPeers  func() bool
}

// AttachLibraryHooks is called by the server with whether this computer keeps a library of its own,
// and whether it needs the member's other computers (to use one's library). Both go into each
// heartbeat.
func AttachLibraryHooks(ownLibrary, wantPeers func() bool) {
	heartbeatHooks.Lock()
	heartbeatHooks.ownLibrary, heartbeatHooks.wantPeers = ownLibrary, wantPeers
	heartbeatHooks.Unlock()
}

func heartbeatLibraryFields(beat map[string]any) {
	heartbeatHooks.RLock()
	own, want := heartbeatHooks.ownLibrary, heartbeatHooks.wantPeers
	heartbeatHooks.RUnlock()
	if own != nil {
		beat["library"] = own()
	}
	if want != nil && want() {
		beat["wantPeers"] = true
	}
}

// setPeers records what the latest heartbeat said.
func (a *Agent) setPeers(peers []Peer, screen bool) {
	clean := make([]Peer, 0, len(peers))
	for _, p := range peers {
		if p.ServerID == "" || p.Token == "" {
			continue
		}
		urls := make([]string, 0, len(p.URLs))
		for _, u := range p.URLs {
			if u = strings.TrimRight(strings.TrimSpace(u), "/"); strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
				urls = append(urls, u)
			}
		}
		p.URLs = urls
		clean = append(clean, p)
	}
	a.mu.Lock()
	a.peers, a.screenAllowed = clean, screen
	a.mu.Unlock()
}

// Peers are the member's other computers as of the last heartbeat (empty unless asked for).
func (a *Agent) Peers() []Peer {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]Peer, len(a.peers))
	copy(out, a.peers)
	return out
}

// Peer is one of them by server id.
func (a *Agent) Peer(serverID string) (Peer, bool) {
	for _, p := range a.Peers() {
		if p.ServerID == serverID {
			return p, true
		}
	}
	return Peer{}, false
}

// ScreenAllowed says whether goonsesh lets this member put photos on the screen (a beta at first).
func (a *Agent) ScreenAllowed() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.screenAllowed
}

// PeerTokenFresh says whether a peer's token still has a while to go.
func (p Peer) PeerTokenFresh(now time.Time) bool {
	return p.TokenExpiresAt == 0 || now.Add(30*time.Second).Before(time.UnixMilli(p.TokenExpiresAt))
}

// BeatNow sends the next heartbeat at once (the member just chose another computer's library: its
// address and token are wanted now, not in a minute).
func (a *Agent) BeatNow() {
	select {
	case a.beatWake <- struct{}{}:
	default:
	}
}
