package goonsesh

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/stashapp/stash/pkg/logger"
)

// Where goonsesh is. Variables, not constants, so a test build can point at a local copy:
// scripts/goonsesh/package-macos.sh TARGET=sim sets them with -ldflags -X. The GOONSESH_* environment
// variables still win over them.
var (
	defaultAPIBase       = "https://goonsesh.com/api/fn"
	defaultWebBase       = "https://goonsesh.com"
	defaultAllowedOrigin = "https://goonsesh.com"
	// "1": goonsesh on this computer is passed through live from a dev server here instead of kept
	// (webapp_dev.go). The preview and sim builds set it; GOONSESH_WEB_APP_LIVE=1/0 wins.
	defaultWebAppLive = ""
)

// errOffline marks a failure to reach goonsesh at all — as opposed to goonsesh answering with an
// error — so the setup screen can say which one it is.
var errOffline = errors.New("goonsesh is not reachable")

const (
	stateFileName = "goonsesh.json"

	// goonsesh's own web app on this computer (webapp.go): beside Stash's 9977.
	defaultWebPort = 9978

	heartbeatInterval = 60 * time.Second
	retryInterval     = 15 * time.Second
)

// apiTransport: connections to goonsesh are not kept for the next heartbeat. One that sat idle for
// the minute in between is as likely closed at the other end as not, and the call on it fails.
func apiTransport() http.RoundTripper {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return http.DefaultTransport
	}
	transport := base.Clone()
	transport.IdleConnTimeout = heartbeatInterval / 2
	return transport
}

// Options is where goonsesh.com is and how this server is reached. Read from the environment for
// now (OptionsFromEnv); a settings page can own them later.
type Options struct {
	APIBase        string   // goonsesh.com's callable API, e.g. https://goonsesh.com/api/fn
	WebBase        string   // goonsesh.com itself, for the "connect" link
	PublicURL      string   // an address set by hand (GOONSESH_PUBLIC_URL); the rest is found on the adapters
	Port           int      // the port this server listens on
	AllowedOrigins []string // pages that may call this server (goonsesh.com, a dev server)
	StatePath      string   // the pairing, kept beside Stash's config
	ServerName     string
	Version        string
	WebPort        int    // where goonsesh's own web app is served on this computer (webapp.go); 0: not at all
	WebAppSource   string // where that web app is fetched from: goonsesh.com
	WebAppLive     bool   // pass it through from a dev server on this computer, keep nothing (testing)
}

// OptionsFromEnv builds the options from GOONSESH_* variables, with production defaults.
func OptionsFromEnv(configDir string, port int, version string) Options {
	name := os.Getenv("GOONSESH_SERVER_NAME")
	if name == "" {
		name = computerName()
	}
	publicURL := os.Getenv("GOONSESH_PUBLIC_URL")
	apiBase := os.Getenv("GOONSESH_API_BASE")
	if apiBase == "" {
		apiBase = defaultAPIBase
	}
	webBase := os.Getenv("GOONSESH_WEB_BASE")
	if webBase == "" {
		webBase = defaultWebBase
	}
	webPort := defaultWebPort
	switch v := strings.TrimSpace(os.Getenv("GOONSESH_WEB_PORT")); v {
	case "":
		// Not chosen by hand: the next free one when something else has it.
		if free := FreePort("", defaultWebPort, 20); free != 0 {
			webPort = free
		}
	case "off":
		webPort = 0
	default:
		if n, err := strconv.Atoi(v); err == nil && n >= 0 && n < 65536 {
			webPort = n
		}
	}
	webAppSource := os.Getenv("GOONSESH_WEB_APP_SOURCE")
	if webAppSource == "" {
		webAppSource = webBase
	}
	live := defaultWebAppLive
	if v := strings.TrimSpace(os.Getenv("GOONSESH_WEB_APP_LIVE")); v != "" {
		live = v
	}
	origins := []string{defaultAllowedOrigin}
	if v := os.Getenv("GOONSESH_ALLOWED_ORIGINS"); v != "" {
		origins = nil
		for _, origin := range strings.Split(v, ",") {
			if origin = strings.TrimRight(strings.TrimSpace(origin), "/"); origin != "" {
				origins = append(origins, origin)
			}
		}
	}
	return Options{
		APIBase:        strings.TrimRight(apiBase, "/"),
		WebBase:        strings.TrimRight(webBase, "/"),
		PublicURL:      strings.TrimRight(publicURL, "/"),
		Port:           port,
		AllowedOrigins: origins,
		StatePath:      filepath.Join(configDir, stateFileName),
		ServerName:     name,
		WebPort:        webPort,
		WebAppSource:   strings.TrimRight(webAppSource, "/"),
		WebAppLive:     live == "1",
		Version:        version,
	}
}

// lanCandidates are this machine's addresses, read fresh each time: a new DHCP lease, a tailnet that
// came up after the server did, a laptop on another network all change them while it runs.
func lanCandidates() []lanCandidate {
	var candidates []lanCandidate
	if ifaces, err := net.Interfaces(); err == nil {
		for _, iface := range ifaces {
			addrs, err := iface.Addrs()
			if err != nil {
				continue
			}
			for _, addr := range addrs {
				if ipNet, ok := addr.(*net.IPNet); ok {
					candidates = append(candidates, lanCandidate{iface: iface.Name, flags: iface.Flags, ip: ipNet.IP})
				}
			}
		}
	}
	return candidates
}

// addresses is where a browser may reach this server, the likeliest first.
func (a *Agent) addresses() []string {
	return withHTTPSNames(addressesFrom(a.opts.PublicURL, a.opts.Port, lanCandidates()), a.Certs().HostFor)
}

// withHTTPSNames puts this server's https name for each home or tailnet address first (tlscert.go):
// a browser that reaches one gets HTTP/2 and needs no exception for http. The plain addresses stay,
// for a network whose router refuses names that point into it.
// maxNamedAddresses keeps the list within what goonsesh takes (ten).
const maxNamedAddresses = 4

func withHTTPSNames(list []string, hostFor func(ip string) string) []string {
	var named []string
	for _, address := range list {
		u, err := url.Parse(address)
		if err != nil || u.Scheme != "http" {
			continue
		}
		ip := u.Hostname()
		if ip == "localhost" {
			ip = "127.0.0.1" // 127-0-0-1.<label>: a browser on this machine gets HTTP/2 too
		}
		if host := hostFor(ip); host != "" && len(named) < maxNamedAddresses {
			named = append(named, "https://"+net.JoinHostPort(host, u.Port()))
		}
	}
	return append(named, list...)
}

// HTTPSAddresses: this computer's names over https for the other devices at home (the settings show
// them), none while there is no certificate. Not this computer's own 127-0-0-1 name.
func (a *Agent) HTTPSAddresses() []string {
	var named []string
	for _, address := range a.addresses() {
		if strings.HasPrefix(address, "https://") && !strings.HasPrefix(address, "https://127-0-0-1.") {
			named = append(named, address)
		}
	}
	return named
}

// publicURL is the likeliest of them for another device, for what can only name one: a plain
// address, which a member can type and which works behind a router that refuses names pointing
// into the home network (HTTPSFor gives the name for it).
func (a *Agent) publicURL() string {
	addresses := a.addresses()
	for _, address := range addresses {
		if strings.HasPrefix(address, "http://") {
			return address
		}
	}
	return addresses[0]
}

// HTTPSFor is a plain address of this computer (http://192.168.0.2:9977/…) by its name over https
// (https://192-168-0-2.<label>.goonsesh.net:9977/…), "" while there is no certificate for it.
func (a *Agent) HTTPSFor(plain string) string {
	u, err := url.Parse(plain)
	if err != nil || u.Scheme != "http" {
		return ""
	}
	ip := u.Hostname()
	if ip == "localhost" {
		ip = "127.0.0.1"
	}
	host := a.Certs().HostFor(ip)
	if host == "" {
		return ""
	}
	u.Scheme = "https"
	u.Host = net.JoinHostPort(host, u.Port())
	return u.String()
}

// maxAddresses keeps a machine full of adapters from reporting all of them.
const maxAddresses = 6

// addressesFrom lists the address set by hand, this machine's home network (the likeliest adapter
// first), its tailnet address for a browser away from home, and localhost last. The browser asks
// localhost first and the rest only if nothing answers there: a browser on this machine then needs no
// permission for the home network (macOS blocks it per app until allowed, and loopback is outside that),
// and on any other machine localhost is refused at once, which raises no prompt.
func addressesFrom(publicURL string, port int, candidates []lanCandidate) []string {
	var list []string
	add := func(address string) {
		if address == "" || len(list) >= maxAddresses-1 {
			return
		}
		for _, known := range list {
			if known == address {
				return
			}
		}
		list = append(list, address)
	}
	at := func(ip string) string { return fmt.Sprintf("http://%s:%d", ip, port) }

	add(publicURL)
	if best := pickLANHost(candidates); best != "localhost" {
		add(at(best))
	}
	for _, c := range candidates {
		if lanRank(c) > 0 {
			add(at(c.ip.To4().String()))
		}
	}
	for _, c := range candidates {
		if isTailnetAddress(c) {
			add(at(c.ip.To4().String()))
		}
	}
	return append(list, at("localhost"))
}

// tailnetRange is where Tailscale gives out addresses (carrier-grade NAT space, RFC 6598). A browser
// on the same tailnet reaches this machine there from anywhere.
var tailnetRange = &net.IPNet{IP: net.IPv4(100, 64, 0, 0).To4(), Mask: net.CIDRMask(10, 32)}

func isTailnetAddress(c lanCandidate) bool {
	ip := c.ip.To4()
	return ip != nil && c.flags&net.FlagUp != 0 && c.flags&net.FlagLoopback == 0 && tailnetRange.Contains(ip)
}

type lanCandidate struct {
	iface string
	flags net.Flags
	ip    net.IP
}

// pickLANHost takes the address of a real network adapter (Ethernet, Wi-Fi). Not the route to the
// internet: with a VPN on, that is the tunnel, which no other device at home can reach (a tester's Ubuntu
// PC reported its VPN address 10.14.0.2, 2026-10-24, and goonsesh.com waited on it forever). Nor a
// Docker or VM bridge. Home routers hand out 192.168.x.x far more often than VPNs do, so that wins
// a tie.
func pickLANHost(candidates []lanCandidate) string {
	best, bestRank := "localhost", 0
	for _, c := range candidates {
		if rank := lanRank(c); rank > bestRank {
			best, bestRank = c.ip.To4().String(), rank
		}
	}
	return best
}

// lanRank says how likely an address is the home network's; 0: it is not.
func lanRank(c lanCandidate) int {
	ip := c.ip.To4()
	if ip == nil || !ip.IsPrivate() || c.flags&net.FlagUp == 0 || c.flags&net.FlagLoopback != 0 ||
		c.flags&net.FlagPointToPoint != 0 || virtualInterface(c.iface) {
		return 0
	}
	switch {
	case ip[0] == 192 && ip[1] == 168:
		return 3
	case ip[0] == 10:
		return 2
	}
	return 1 // 172.16.0.0/12: also Docker's and many VMs' range
}

// Tunnels, bridges and virtual adapters, by the names Linux, macOS and Windows give them.
var virtualInterfacePrefixes = []string{
	"docker", "br-", "veth", "virbr", "vmnet", "vboxnet", "lxc", "lxd", "cni", "flannel", "podman",
	"tun", "tap", "wg", "ppp", "ipsec", "tailscale", "zt", "nordlynx", "proton", "mullvad", "wireguard",
	"utun", "bridge", "awdl", "llw", "anpi", "vethernet", "hyper-v", "virtualbox", "vmware",
}

func virtualInterface(name string) bool {
	name = strings.ToLower(name)
	for _, prefix := range virtualInterfacePrefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// computerName is what the member calls this machine — "Sam's MacBook Air", not the network
// hostname, which on a Mac started from the Finder is often just "localhost".
func computerName() string {
	var name string
	switch runtime.GOOS {
	case "darwin":
		if out, err := exec.Command("scutil", "--get", "ComputerName").Output(); err == nil {
			name = strings.TrimSpace(string(out))
		}
	case "windows":
		name = os.Getenv("COMPUTERNAME")
	}
	if name == "" {
		name, _ = os.Hostname()
	}
	if name == "" || strings.EqualFold(name, "localhost") {
		return "Goonsesh Server"
	}
	return name
}

// State is the pairing. The signing key is the one secret on this machine that matters: whoever
// holds it can mint tokens this server accepts. Written 0600.
type State struct {
	ServerID   string    `json:"serverId"`
	SigningKey string    `json:"signingKey"`
	OwnerUID   string    `json:"ownerUid"`
	OwnerName  string    `json:"ownerName,omitempty"`
	PairedAt   time.Time `json:"pairedAt"`
}

// Status is what the local pairing page shows.
type Status struct {
	Paired        bool
	OwnerName     string
	ServerID      string
	LinkExpiresAt time.Time
	LastHeartbeat time.Time
	LastError     string
	ErrorKind     string // "offline" (no connection) | "unavailable" (goonsesh answered with an error) | ""
	PublicURL     string
	ConnectURL    string // "Sign in with goonsesh": opens goonsesh.com, the owner only clicks Connect
	RemoteAccess  bool   // the tunnel to the relay is up (Premium)
}

// Agent keeps this server paired: it holds a connect link until the owner confirms it on goonsesh.com,
// then sends a signed heartbeat every minute. A heartbeat answered "unpaired" (the owner removed
// the server on goonsesh.com) drops the pairing and starts over with a new link.
type Agent struct {
	opts   Options
	client *http.Client
	slow   *http.Client // for the few calls that take long (slowCalls)

	mu           sync.RWMutex
	state        *State
	connectToken string
	linkUntil    time.Time
	lastBeat     time.Time
	lastErr      string
	errKind      string

	tunnel        *tunnelInfo // from the latest heartbeat; nil = no remote access
	fingerprints  bool        // from the latest heartbeat: goonsesh's record of "Share tags" (installs that never chose it here)
	fpRefused     bool        // goonsesh answered "off" to a hash since the latest heartbeat: none until the next
	fpSampling    string      // …and which frames of them it asks for ("keyframes"; "" before it knew the word)
	tunnelSession *yamux.Session
	tunnelUp      bool
	tunnelWake    chan struct{} // a ticket arrived: dial now, not at the next retry tick

	peers         []Peer        // the member's other computers, when this one asked (peers.go)
	screenAllowed bool          // from the latest heartbeat: photos on this screen are open to the member
	screenKnown   bool          // a heartbeat answered since this start (or the pairing ended): screenAllowed is goonsesh's word
	beatWake      chan struct{} // a heartbeat now, not a minute from now (BeatNow)

	certsOnce sync.Once
	reach     namedReach // whether goonsesh.com reaches this server by name (named_reach.go)
	certs     *HomeCerts // https at home (tlscert.go)
}

// Certs is this server's https: its names and certificates (tlscert.go).
func (a *Agent) Certs() *HomeCerts {
	a.certsOnce.Do(func() { a.certs = newHomeCerts(a, a.DataDir()) })
	return a.certs
}

func New(opts Options) *Agent {
	transport := apiTransport()
	a := &Agent{opts: opts, client: &http.Client{Timeout: 20 * time.Second, Transport: transport},
		slow: &http.Client{Timeout: slowCallTimeout, Transport: transport}, tunnelWake: make(chan struct{}, 1),
		beatWake: make(chan struct{}, 1)}
	if state, err := loadState(opts.StatePath); err == nil {
		a.state = state
	} else if !errors.Is(err, os.ErrNotExist) {
		logger.Warnf("[goonsesh] ignoring unreadable pairing %s: %v", opts.StatePath, err)
	}
	setCurrent(a)
	return a
}

// Run blocks until ctx is done.
func (a *Agent) Run(ctx context.Context) {
	logger.Infof("[goonsesh] talking to %s; reachable for the browser at %s", a.opts.APIBase, strings.Join(a.addresses(), ", "))
	for ctx.Err() == nil {
		var err error
		if a.paired() {
			err = a.heartbeat(ctx)
			if err == nil {
				// Answered "unpaired": offer a new link now, not a minute from now.
				if a.paired() {
					select {
					case <-ctx.Done():
					case <-time.After(heartbeatInterval):
					case <-a.beatWake:
					}
				}
				continue
			}
		} else {
			err = a.pair(ctx)
		}
		if err != nil && ctx.Err() == nil {
			a.setError(err)
			logger.Warnf("[goonsesh] %v — retrying in %s", err, retryInterval)
			sleep(ctx, retryInterval)
		}
	}
}

func (a *Agent) paired() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.state != nil
}

// Paired says whether a goonsesh account has connected this server (cheap: no adapters are read).
func (a *Agent) Paired() bool { return a.paired() }

// SetupURL is the setup screen at the address another device most likely reaches this server by,
// for a server without a window to say where its setup is.
func (a *Agent) SetupURL() string { return a.publicURL() + "/goonsesh/setup" }

// Status for the local pairing page.
func (a *Agent) Status() Status {
	a.mu.RLock()
	defer a.mu.RUnlock()
	s := Status{LastError: a.lastErr, ErrorKind: a.errKind, LastHeartbeat: a.lastBeat, PublicURL: a.publicURL(), RemoteAccess: a.tunnelUp}
	if a.state != nil {
		s.Paired, s.OwnerName, s.ServerID = true, a.state.OwnerName, a.state.ServerID
	} else if time.Now().Before(a.linkUntil) {
		s.LinkExpiresAt = a.linkUntil
		s.ConnectURL = a.opts.WebBase + "/mylibrary?connect=" + url.QueryEscape(a.connectToken)
	}
	return s
}

// ServerName is how this server introduces itself.
func (a *Agent) ServerName() string { return a.opts.ServerName }

// Version of this build.
func (a *Agent) Version() string { return a.opts.Version }

// WebBase is goonsesh.com (or a development copy) — where "Open My Library" leads.
func (a *Agent) WebBase() string { return a.opts.WebBase }

// WebPort is where goonsesh's own web app answers on this computer; 0 when it is off.
func (a *Agent) WebPort() int { return a.opts.WebPort }

// WebAppURL is goonsesh on this computer, for a browser on it: http://localhost:9978. "" when the web
// app is off.
func (a *Agent) WebAppURL() string {
	if a.opts.WebPort <= 0 {
		return ""
	}
	return fmt.Sprintf("http://localhost:%d", a.opts.WebPort)
}

// WebAppURLAt is goonsesh as this computer serves it at the address a browser reached this computer by:
// http://192.168.0.2:9978 for a phone at home. "" when the web app is off or host is not one of this
// computer's own addresses (a Host header can say anything).
func (a *Agent) WebAppURLAt(host string) string {
	switch host {
	case "localhost", "127.0.0.1", "::1":
		return a.WebAppURL()
	}
	u := &url.URL{Scheme: "http", Host: net.JoinHostPort(host, strconv.Itoa(a.opts.WebPort))}
	if !a.servesWebAppAt(u) {
		return ""
	}
	return u.String()
}

// servesWebAppAt: an origin of the web app this server hands out itself, opened at one of this
// computer's own addresses (http://192.168.0.2:9978 on a phone at home).
func (a *Agent) servesWebAppAt(u *url.URL) bool {
	if a.opts.WebPort <= 0 || u.Port() != strconv.Itoa(a.opts.WebPort) {
		return false
	}
	for _, address := range a.addresses() {
		if known, err := url.Parse(address); err == nil && known.Hostname() == u.Hostname() {
			return true
		}
	}
	return false
}

// AllowedOrigin says whether a page may call this server from the browser: goonsesh.com, a
// development copy of it on the same computer as the browser (http://localhost:<port>), or goonsesh as
// this computer serves it (webapp.go) at one of its own addresses. Every call it lets through still
// needs a session token from goonsesh.
func (a *Agent) AllowedOrigin(origin string) bool {
	origin = strings.TrimRight(origin, "/")
	for _, allowed := range a.opts.AllowedOrigins {
		if origin == allowed {
			return true
		}
	}
	if u, err := url.Parse(origin); err == nil && u.Scheme == "http" && u.Path == "" {
		switch u.Hostname() {
		case "localhost", "127.0.0.1", "::1":
			return true
		}
		if a.servesWebAppAt(u) {
			return true
		}
	}
	return false
}

// Authorize checks a session token: signed with this server's key, unexpired, for this server and
// for the member it was paired to.
func (a *Agent) Authorize(token string) (*SessionClaims, error) {
	a.mu.RLock()
	state := a.state
	a.mu.RUnlock()
	if state == nil {
		return nil, errors.New("not paired")
	}
	claims, err := VerifySessionToken(state.SigningKey, token, time.Now())
	if err != nil {
		return nil, err
	}
	if claims.ServerID != state.ServerID || claims.UID != state.OwnerUID {
		return nil, ErrInvalidToken
	}
	return claims, nil
}

type startPairingResult struct {
	PairingID           string `json:"pairingId"`
	ConnectToken        string `json:"connectToken"`
	PollSecret          string `json:"pollSecret"`
	ExpiresAt           int64  `json:"expiresAt"`
	PollIntervalSeconds int    `json:"pollIntervalSeconds"`
}

type pollResult struct {
	Status     string `json:"status"`
	ServerID   string `json:"serverId"`
	SigningKey string `json:"signingKey"`
	OwnerUID   string `json:"ownerUid"`
	OwnerName  string `json:"ownerName"`
}

func (a *Agent) pair(ctx context.Context) error {
	var started startPairingResult
	addresses := a.addresses()
	err := a.call(ctx, "home_server_start_pairing", map[string]any{
		"name": a.opts.ServerName, "version": a.opts.Version, "url": addresses[0], "urls": addresses,
	}, &started)
	if err != nil {
		return fmt.Errorf("could not open a pairing: %w", err)
	}
	until := time.UnixMilli(started.ExpiresAt)
	a.mu.Lock()
	a.connectToken, a.linkUntil, a.lastErr, a.errKind = started.ConnectToken, until, "", ""
	a.mu.Unlock()
	logger.Infof("[goonsesh] not connected yet — open %s/goonsesh/setup and sign in with goonsesh", addresses[0])

	interval := time.Duration(started.PollIntervalSeconds) * time.Second
	if interval <= 0 {
		interval = 3 * time.Second
	}
	for ctx.Err() == nil {
		sleep(ctx, interval)
		var polled pollResult
		if err := a.call(ctx, "home_server_poll_pairing", map[string]any{
			"pairingId": started.PairingID, "pollSecret": started.PollSecret,
		}, &polled); err != nil {
			return fmt.Errorf("pairing poll failed: %w", err)
		}
		switch polled.Status {
		case "pending":
			continue
		case "paired":
			state := &State{ServerID: polled.ServerID, SigningKey: polled.SigningKey,
				OwnerUID: polled.OwnerUID, OwnerName: polled.OwnerName, PairedAt: time.Now().UTC()}
			if _, err := decodeKey(state.SigningKey); err != nil || state.ServerID == "" || state.OwnerUID == "" {
				return errors.New("goonsesh.com answered the pairing with an unusable key")
			}
			if err := saveState(a.opts.StatePath, state); err != nil {
				return fmt.Errorf("could not save the pairing: %w", err)
			}
			a.mu.Lock()
			a.state, a.connectToken, a.linkUntil, a.lastErr, a.errKind = state, "", time.Time{}, "", ""
			a.mu.Unlock()
			logger.Infof("[goonsesh] paired with @%s (server %s)", state.OwnerName, state.ServerID)
			return nil
		default: // expired or consumed: open a fresh one
			logger.Debugf("[goonsesh] connect link %s — opening a new one", polled.Status)
			return nil
		}
	}
	return ctx.Err()
}

func (a *Agent) heartbeat(ctx context.Context) error {
	a.mu.RLock()
	state := a.state
	a.mu.RUnlock()
	ts := time.Now().Unix()
	sig, err := HeartbeatSignature(state.SigningKey, state.ServerID, ts)
	if err != nil {
		return err
	}
	var result struct {
		Status string `json:"status"`
		TLS    *struct {
			Domain string `json:"domain"`
			Label  string `json:"label"`
		} `json:"tls"`
		Tunnel       *tunnelInfo `json:"tunnel"`
		Fingerprints bool        `json:"fingerprints"`
		Sampling     string      `json:"fingerprintSampling"`
		Peers        []Peer      `json:"peers"`
		Screen       bool        `json:"screen"`
	}
	addresses := a.addresses()
	beat := map[string]any{
		"serverId": state.ServerID, "ts": ts, "sig": sig, "url": addresses[0], "urls": addresses, "version": a.opts.Version,
	}
	// Whether this computer keeps its own library, and whether it wants the member's others (peers.go).
	heartbeatLibraryFields(beat)
	if on, chosen := a.ShareTagsChoice(); chosen {
		beat["shareTags"] = on
	}
	// How its https certificate stands (tlscert.go), for goonsesh's admin overview.
	if status := a.Certs().Status(); status != nil {
		// Whether this computer's router answers the names: where it refuses them, the member's
		// browser reaches this server only by plain address or as goonsesh served from here.
		if reach := a.NamedReach(); reach != "" {
			status["names"] = reach
		}
		beat["tls"] = status
	}
	err = a.call(ctx, "home_server_heartbeat", beat, &result)
	if errors.Is(err, errOffline) && ctx.Err() == nil {
		// Once more, at once: the connection kept from a minute ago is often one goonsesh's edge has
		// let go of (measured 2026-11-24: one beat in six ended "unexpected EOF", forty on fresh
		// connections never did). A beat says the same thing twice without harm.
		err = a.call(ctx, "home_server_heartbeat", beat, &result)
	}
	if err != nil {
		return fmt.Errorf("heartbeat failed: %w", err)
	}
	if result.Status == "unpaired" {
		logger.Infof("[goonsesh] this server was removed on goonsesh.com — pairing again")
		if err := os.Remove(a.opts.StatePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			logger.Warnf("[goonsesh] could not delete %s: %v", a.opts.StatePath, err)
		}
		a.mu.Lock()
		a.state, a.fingerprints, a.peers, a.screenAllowed, a.screenKnown = nil, false, nil, false, true
		a.mu.Unlock()
		a.setTunnel(nil)
		return nil
	}
	a.setTunnel(result.Tunnel)
	a.setPeers(result.Peers, result.Screen)
	if result.TLS != nil && validTLSLabel(result.TLS.Label) && validTLSDomain(result.TLS.Domain) {
		a.Certs().setNames(result.TLS.Domain, result.TLS.Label)
	} else {
		a.Certs().setNames("", "")
	}
	a.mu.Lock()
	a.lastBeat, a.lastErr, a.errKind = time.Now(), "", ""
	a.fingerprints = result.Fingerprints
	a.fpRefused = false
	a.fpSampling = result.Sampling
	a.mu.Unlock()
	return nil
}

// SharesFingerprints: this computer hashes its videos and photos for goonsesh — paired, and its
// "Share tags" switch on. The switch in this app decides, not the account. An install that never
// chose it (from before 0.2.17) follows goonsesh's record of it, as of the latest heartbeat.
func (a *Agent) SharesFingerprints() bool {
	a.mu.RLock()
	paired, record, refused := a.state != nil, a.fingerprints, a.fpRefused
	a.mu.RUnlock()
	if !paired || refused {
		return false
	}
	if on, chosen := a.ShareTagsChoice(); chosen {
		return on
	}
	return record
}

// FingerprintKeyframes: goonsesh asks for the videos' keyframes (its latest heartbeat said so). A
// goonsesh that does not know them yet gets the half-second ticks it does know.
func (a *Agent) FingerprintKeyframes() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.fpSampling == "keyframes"
}

// SendFingerprint hands goonsesh one video's footage fingerprint (FingerprintVideo), signed over
// what is sent. `fileKey` names the file it was made of (its oshash): goonsesh keeps one per video
// and answers "known" for the same file again. Returns goonsesh's word: stored, known, off or
// unpaired.
func (a *Agent) SendFingerprint(ctx context.Context, sceneID int, fileKey string, upload []byte) (string, error) {
	a.mu.RLock()
	state := a.state
	a.mu.RUnlock()
	if state == nil {
		return "unpaired", nil
	}
	ts := time.Now().Unix()
	sig, err := FingerprintSignature(state.SigningKey, state.ServerID, ts, sceneID, upload)
	if err != nil {
		return "", err
	}
	var result struct {
		Status string `json:"status"`
	}
	if err := a.call(ctx, "home_server_put_fingerprint", map[string]any{
		"serverId": state.ServerID, "sceneId": sceneID, "fileKey": fileKey, "ts": ts, "sig": sig,
		"hashes": base64.StdEncoding.EncodeToString(upload),
	}, &result); err != nil {
		return "", err
	}
	if result.Status == "off" {
		a.mu.Lock()
		a.fingerprints, a.fpRefused = false, true
		a.mu.Unlock()
	}
	return result.Status, nil
}

// SceneLinks is one video's source links, for SendLinks.
type SceneLinks struct {
	SceneID int       `json:"sceneId"`
	URLs    []string  `json:"urls"`
	Meta    SceneMeta `json:"meta"`
}

// SceneMeta is what a video is, as its owner filled it in. It goes with the video's links, so that
// somebody else's copy of the same footage can be offered it — each fact by itself, as a suggestion.
// Always sent, also empty: goonsesh then knows the video says nothing (any more). Never in here: a
// file's name or path, a rating, what was watched or when.
type SceneMeta struct {
	Title      string   `json:"title,omitempty"`
	Date       string   `json:"date,omitempty"`
	Code       string   `json:"code,omitempty"`
	Director   string   `json:"director,omitempty"`
	Details    string   `json:"details,omitempty"`
	Performers []string `json:"performers,omitempty"`
	Studios    []string `json:"studios,omitempty"`
	Tags       []string `json:"tags,omitempty"`
}

// Empty: the video says nothing about itself.
func (m SceneMeta) Empty() bool {
	return m.Title == "" && m.Date == "" && m.Code == "" && m.Director == "" && m.Details == "" &&
		len(m.Performers) == 0 && len(m.Studios) == 0 && len(m.Tags) == 0
}

// SendLinks tells goonsesh what the videos it has the fingerprint of are — their source links and
// what their owner filled in (SceneMeta) — signed over the text that is sent: a link that names a
// scene goonsesh has confirmed then says where that footage is from, for every clip of it, and
// another library's copy of the footage is offered the rest. Returns goonsesh's word — ok, off or unpaired — and per video
// (by its id as text) stored, same or no-row (goonsesh has no fingerprint of it: sent again later).
func (a *Agent) SendLinks(ctx context.Context, links []SceneLinks) (string, map[string]string, error) {
	a.mu.RLock()
	state := a.state
	a.mu.RUnlock()
	if state == nil {
		return "unpaired", nil, nil
	}
	raw, err := json.Marshal(map[string]any{"links": links})
	if err != nil {
		return "", nil, err
	}
	payload, ts := string(raw), time.Now().Unix()
	sig, err := LinksSignature(state.SigningKey, state.ServerID, ts, payload)
	if err != nil {
		return "", nil, err
	}
	var result struct {
		Status  string            `json:"status"`
		Results map[string]string `json:"results"`
	}
	if err := a.call(ctx, "home_server_put_links", map[string]any{
		"serverId": state.ServerID, "payload": payload, "ts": ts, "sig": sig,
	}, &result); err != nil {
		return "", nil, err
	}
	if result.Status == "off" {
		a.mu.Lock()
		a.fingerprints, a.fpRefused = false, true
		a.mu.Unlock()
	}
	return result.Status, result.Results, nil
}

func (a *Agent) setError(err error) {
	kind := "unavailable"
	if errors.Is(err, errOffline) {
		kind = "offline"
	}
	a.mu.Lock()
	a.lastErr, a.errKind = err.Error(), kind
	a.mu.Unlock()
}

// callError is goonsesh answering a call with an error (as opposed to not answering at all).
type callError struct {
	Name    string
	Status  string
	Message string
}

func (e *callError) Error() string { return fmt.Sprintf("%s: %s (%s)", e.Name, e.Message, e.Status) }

// call speaks the Firebase callable protocol: POST {"data": …}, answer {"result": …} or {"error": …}.
// A report of two hundred videos' links is stored one by one on goonsesh, and their clips are
// offered what it says: that took longer than the 20 seconds every other call gets, the answer never
// arrived, and the same videos were reported again and again (2026-11-30).
const slowCallTimeout = 3 * time.Minute

var slowCalls = map[string]bool{"home_server_put_links": true, "home_server_posted_photos": true, "home_server_put_photo_matches": true}

func (a *Agent) call(ctx context.Context, name string, data any, out any) error {
	return a.callAs(ctx, "", name, data, out)
}

// callAs is call on behalf of a signed-in member (their ID token), for confirming the pairing.
func (a *Agent) callAs(ctx context.Context, idToken, name string, data any, out any) error {
	body, err := json.Marshal(map[string]any{"data": data})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.opts.APIBase+"/"+name, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if idToken != "" {
		req.Header.Set("Authorization", "Bearer "+idToken)
	}
	client := a.client
	if slowCalls[name] && a.slow != nil {
		client = a.slow
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", errOffline, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	var envelope struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Status  string `json:"status"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return fmt.Errorf("%s: HTTP %d, unreadable answer", name, resp.StatusCode)
	}
	if envelope.Error != nil {
		return &callError{Name: name, Status: envelope.Error.Status, Message: envelope.Error.Message}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(envelope.Result, out)
}

func loadState(path string) (*State, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var state State
	if err := json.Unmarshal(raw, &state); err != nil {
		return nil, err
	}
	if state.ServerID == "" || state.OwnerUID == "" {
		return nil, errors.New("incomplete pairing")
	}
	if _, err := decodeKey(state.SigningKey); err != nil {
		return nil, err
	}
	return &state, nil
}

func saveState(path string, state *State) error {
	raw, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
