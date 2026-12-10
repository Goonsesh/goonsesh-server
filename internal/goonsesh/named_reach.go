package goonsesh

import (
	"context"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Whether goonsesh.com, in a browser here, can reach this server by its https names: the certificate
// covers them and this computer's resolver (the router's, as the browser's) answers them with the
// address they name. Many routers refuse an answer that points into the home network (a FritzBox's
// "DNS rebind protection" does by default); then a page on goonsesh.com finds nothing and goonsesh as
// this computer serves it (webapp.go) is the way in, as before the names. The answer is kept a while:
// a router's setting does not change by the minute, and asking costs the member a wait.

const (
	namedReachKeep    = 10 * time.Minute
	namedReachTimeout = 3 * time.Second
)

// NamedReach: "ok" when a name answered with its address, "blocked" when names exist but none did,
// "" while there are no names (no certificate yet, or none for this computer).
type namedReach struct {
	mu     sync.Mutex
	answer string
	at     time.Time
}

// namedIP is the address a name like https://192-168-0-2.<label>.goonsesh.net:9977 stands for.
func namedIP(address string) (host, ip string) {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" {
		return "", ""
	}
	host = u.Hostname()
	first, _, ok := strings.Cut(host, ".")
	if !ok {
		return "", ""
	}
	parsed := net.ParseIP(strings.ReplaceAll(first, "-", "."))
	if parsed == nil || parsed.To4() == nil {
		return "", ""
	}
	return host, parsed.String()
}

// checkNamedReach asks `lookup` for each named address; "ok" at the first that answers with its own.
func checkNamedReach(ctx context.Context, addresses []string, lookup func(context.Context, string) ([]string, error)) string {
	asked := false
	for _, address := range addresses {
		host, ip := namedIP(address)
		if host == "" {
			continue
		}
		asked = true
		found, err := lookup(ctx, host)
		if err != nil {
			continue
		}
		for _, got := range found {
			if net.ParseIP(got).Equal(net.ParseIP(ip)) {
				return "ok"
			}
		}
	}
	if !asked {
		return ""
	}
	return "blocked"
}

// NamedReach says whether goonsesh.com reaches this server by name from here ("ok", "blocked", "").
func (a *Agent) NamedReach() string {
	r := &a.reach
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.answer != "" && time.Since(r.at) < namedReachKeep {
		return r.answer
	}
	ctx, cancel := context.WithTimeout(context.Background(), namedReachTimeout)
	defer cancel()
	r.answer = checkNamedReach(ctx, a.addresses(), net.DefaultResolver.LookupHost)
	r.at = time.Now()
	return r.answer
}

// knownNamedReach is the last answer without asking again, for the heartbeat.
func (a *Agent) knownNamedReach() string {
	a.reach.mu.Lock()
	defer a.reach.mu.Unlock()
	return a.reach.answer
}
