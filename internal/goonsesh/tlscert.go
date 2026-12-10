package goonsesh

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme"
	"golang.org/x/net/http2"

	"github.com/stashapp/stash/pkg/logger"
)

// HTTPS at home with a real certificate. goonsesh gives this server a label (its heartbeat's "tls":
// a hash of the server id) and an A record per home or tailnet address it reports:
// 192-168-0-2.<label>.goonsesh.net points at 192.168.0.2. This server makes its own key, orders the
// certificate for *.<label>.goonsesh.net from Let's Encrypt and answers the CA's DNS-01 check through
// goonsesh (home_server_acme), which writes that one TXT record and nothing else. The key never
// leaves this computer.
//
// With it, both ports speak HTTP/2 to a browser that comes by name: Chrome then streams every
// Gooncave tile over one connection instead of six per server, and Safari reaches the computer from
// https://goonsesh.com. A browser that comes by bare address keeps plain http (tlsmux.go).

var tlsLabelPattern = regexp.MustCompile(`^[a-z0-9]{8,32}$`)

func validTLSLabel(label string) bool { return tlsLabelPattern.MatchString(label) }

// validTLSDomain: a domain goonsesh may hand out. Only its own, so a changed answer cannot make this
// server order certificates for somebody else's names.
func validTLSDomain(domain string) bool { return domain == "goonsesh.net" }

// Renew a month before the end (Let's Encrypt certificates run 90 days, fewer later).
const certRenewBefore = 30 * 24 * time.Hour

// After a failed order: Let's Encrypt allows five failed validations an hour per name.
const certRetryAfterFailure = 2 * time.Hour

// How long the CA's resolvers may take to see the TXT record.
const challengePropagation = 3 * time.Minute

// HomeCerts holds this server's certificates: the real one for its names, once it has one, and its own
// for anything else.
type HomeCerts struct {
	agent *Agent
	dir   string

	mu     sync.RWMutex
	domain string // goonsesh.net, from the heartbeat; "" while goonsesh has not said (or said no)
	label  string
	cert   *tls.Certificate // for *.<label>.<domain>; nil until ordered
	self   *tls.Certificate

	wake chan struct{}

	// The last order that failed, for goonsesh's admin overview (Status): cleared by one that worked.
	failure  string
	failedAt time.Time
	// When the CA said its limit is reached (Let's Encrypt: 50 new certificates a week for all of
	// goonsesh.net): the next try, shown in this app's window and on goonsesh's overview.
	retryAt time.Time

	// The DNS-01 answer and the wait for it: goonsesh and a public resolver; a test CA in tests.
	answer     func(ctx context.Context, action string, values []string) error
	awaitTXT   func(ctx context.Context, name string, values []string)
	httpClient *http.Client // to the CA; nil = the default
}

func newHomeCerts(agent *Agent, dataDir string) *HomeCerts {
	c := &HomeCerts{agent: agent, dir: filepath.Join(dataDir, "tls"), wake: make(chan struct{}, 1)}
	c.answer = agent.acmeAnswer
	c.awaitTXT = c.waitForTXT
	if self, err := selfSignedCertificate(dataDir); err == nil {
		c.self = &self
	} else {
		logger.Warnf("[goonsesh] https: %v", err)
	}
	if data, err := os.ReadFile(c.certPath()); err == nil {
		if cert, err := certificateFromPEM(data); err == nil {
			c.cert = &cert
			if names := cert.Leaf.DNSNames; len(names) > 0 && strings.HasPrefix(names[0], "*.") {
				if label, domain, ok := strings.Cut(strings.TrimPrefix(names[0], "*."), "."); ok {
					c.label, c.domain = label, domain
				}
			}
		}
	}
	return c
}

func (c *HomeCerts) certPath() string { return filepath.Join(c.dir, "home.pem") }
func (c *HomeCerts) keyPath() string  { return filepath.Join(c.dir, "acme-account.pem") }

// setNames takes the heartbeat's word: the label and domain this server's names live under, or
// nothing (not a tester, or goonsesh has HTTPS off): then the names are not handed out.
func (c *HomeCerts) setNames(domain, label string) {
	c.mu.Lock()
	changed := c.domain != domain || c.label != label
	c.domain, c.label = domain, label
	if changed && c.cert != nil && !c.covers(c.cert) {
		c.cert = nil
	}
	c.mu.Unlock()
	if changed && domain != "" {
		select {
		case c.wake <- struct{}{}:
		default:
		}
	}
}

// covers: cert is for this server's current names. Caller holds mu.
func (c *HomeCerts) covers(cert *tls.Certificate) bool {
	return cert != nil && cert.Leaf != nil && c.label != "" && len(cert.Leaf.DNSNames) > 0 &&
		cert.Leaf.DNSNames[0] == "*."+c.label+"."+c.domain
}

// Suffix is ".<label>.<domain>" while this server has a valid certificate to answer those names
// with, "" otherwise.
func (c *HomeCerts) Suffix() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.domain == "" || !c.covers(c.cert) || time.Now().After(c.cert.Leaf.NotAfter) {
		return ""
	}
	return "." + c.label + "." + c.domain
}

// OwnsName: a browser came by one of this server's names.
func (c *HomeCerts) OwnsName(serverName string) bool {
	suffix := c.Suffix()
	return suffix != "" && strings.HasSuffix(strings.ToLower(serverName), suffix)
}

// HostFor is the name for a home or tailnet address, "" when there is none (yet).
func (c *HomeCerts) HostFor(ip string) string {
	suffix := c.Suffix()
	if suffix == "" || net.ParseIP(ip).To4() == nil {
		return ""
	}
	return strings.ReplaceAll(ip, ".", "-") + suffix
}

// TLSConfig answers a name of this server with the real certificate and HTTP/2, anything else
// (a bare address) with this computer's own certificate and HTTP/1.1.
func (c *HomeCerts) TLSConfig() *tls.Config {
	base := &tls.Config{MinVersion: tls.VersionTLS12, NextProtos: []string{"h2", "http/1.1"}}
	base.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		if c.OwnsName(hello.ServerName) {
			c.mu.RLock()
			cert := c.cert
			c.mu.RUnlock()
			return &tls.Config{MinVersion: tls.VersionTLS12, NextProtos: []string{"h2", "http/1.1"}, Certificates: []tls.Certificate{*cert}}, nil
		}
		if c.self == nil {
			return nil, errors.New("no certificate")
		}
		return &tls.Config{MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}, Certificates: []tls.Certificate{*c.self}}, nil
	}
	return base
}

// ServeHTTP2 makes server answer HTTP/2 on the TLS connections that agreed on it (only names of
// this server offer it). The rest of the server is untouched: Stash keeps HTTP/2 off for the
// connections it opens itself.
func ServeHTTP2(server *http.Server) {
	h2 := &http2.Server{}
	if server.TLSNextProto == nil {
		server.TLSNextProto = map[string]func(*http.Server, *tls.Conn, http.Handler){}
	}
	server.TLSNextProto[http2.NextProtoTLS] = func(hs *http.Server, conn *tls.Conn, handler http.Handler) {
		h2.ServeConn(conn, &http2.ServeConnOpts{Context: context.Background(), BaseConfig: hs, Handler: handler})
	}
}

// Listen wraps a listener so it answers http and https on the same port.
func (c *HomeCerts) Listen(inner net.Listener) net.Listener {
	return newMuxListener(inner, c.TLSConfig())
}

// Run orders the certificate once goonsesh gave the names, and renews it, until ctx is done.
func (c *HomeCerts) Run(ctx context.Context) {
	for ctx.Err() == nil {
		wait := 12 * time.Hour
		if c.needsCert() {
			err := c.order(ctx)
			c.noteOrder(err)
			if err != nil {
				logger.Warnf("[goonsesh] https certificate: %v", err)
				wait = certRetryAfterFailure
				if retry, limited := certRateLimited(err, time.Now()); limited {
					wait = time.Until(retry)
				}
			} else {
				logger.Infof("[goonsesh] https certificate for *%s", c.Suffix())
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-c.wake:
		case <-time.After(wait):
		}
	}
}

func (c *HomeCerts) noteOrder(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		c.failure, c.failedAt, c.retryAt = "", time.Time{}, time.Time{}
		return
	}
	now := time.Now()
	c.failure, c.failedAt, c.retryAt = shortFailure(err), now, time.Time{}
	if retry, limited := certRateLimited(err, now); limited {
		c.retryAt = retry
	}
}

// Bounds of the wait after the CA's "limit reached": its Retry-After, else a day (the weekly limit
// refills a certificate every few hours, so one of the next tries gets through).
const (
	certLimitWaitDefault = 24 * time.Hour
	certLimitWaitMin     = 15 * time.Minute
	certLimitWaitMax     = 7 * 24 * time.Hour
)

// goonsesh's own "not yet" (home_server_acme: limited:<epoch ms>): the week's certificates are
// spoken for, and a member's further computers wait while newcomers get theirs.
var goonseshLimited = regexp.MustCompile(`limited:(\d{12,14})`)

// certRateLimited: whether the order failed on the CA's rate limit or goonsesh's share of it, and
// when to try again.
func certRateLimited(err error, now time.Time) (time.Time, bool) {
	if match := goonseshLimited.FindStringSubmatch(err.Error()); match != nil {
		if ms, parseErr := strconv.ParseInt(match[1], 10, 64); parseErr == nil {
			wait := min(max(time.UnixMilli(ms).Sub(now), certLimitWaitMin), certLimitWaitMax)
			return now.Add(wait), true
		}
	}
	var problem *acme.Error
	if !errors.As(err, &problem) {
		return time.Time{}, false
	}
	wait, limited := acme.RateLimit(problem)
	if !limited {
		return time.Time{}, false
	}
	if wait <= 0 {
		wait = certLimitWaitDefault
	}
	wait = min(max(wait, certLimitWaitMin), certLimitWaitMax)
	return now.Add(wait), true
}

// What goonsesh's overview shows of an error: its first line, short, never a key or a token (the
// errors here carry names and CA answers, which are not secret).
func shortFailure(err error) string {
	text := strings.TrimSpace(strings.SplitN(err.Error(), "\n", 2)[0])
	if len(text) > 160 {
		text = text[:160]
	}
	return text
}

// Status is the certificate's state for the heartbeat, nil while goonsesh has not given this server
// names (not enabled for its member): "ok" with a certificate that covers them, "failing" when the
// last order failed and none does, "pending" before the first order ended. A certificate that still
// covers the names stays "ok" while a renewal fails, with the failure beside it.
func (c *HomeCerts) Status() map[string]any {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.domain == "" {
		return nil
	}
	status := map[string]any{"state": "pending"}
	if c.covers(c.cert) {
		status["state"] = "ok"
		status["notBefore"] = c.cert.Leaf.NotBefore.UnixMilli()
		status["notAfter"] = c.cert.Leaf.NotAfter.UnixMilli()
	} else if c.failure != "" {
		status["state"] = "failing"
	}
	if c.failure != "" {
		status["error"] = c.failure
		status["failedAt"] = c.failedAt.UnixMilli()
	}
	if !c.retryAt.IsZero() {
		status["retryAt"] = c.retryAt.UnixMilli()
	}
	return status
}

func (c *HomeCerts) needsCert() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.domain == "" {
		return false
	}
	return !c.covers(c.cert) || time.Until(c.cert.Leaf.NotAfter) < certRenewBefore
}

func (c *HomeCerts) accountKey() (crypto.Signer, error) {
	if data, err := os.ReadFile(c.keyPath()); err == nil {
		if block, _ := pem.Decode(data); block != nil {
			if key, err := x509.ParseECPrivateKey(block.Bytes); err == nil {
				return key, nil
			}
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(c.keyPath(), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		return nil, err
	}
	return key, nil
}

// acmeDirectory is Let's Encrypt, or a test CA (GOONSESH_ACME_DIRECTORY: its staging, or Pebble).
func acmeDirectory() string {
	if dir := strings.TrimSpace(os.Getenv("GOONSESH_ACME_DIRECTORY")); dir != "" {
		return dir
	}
	return acme.LetsEncryptURL
}

func (c *HomeCerts) order(ctx context.Context) error {
	c.mu.RLock()
	name := "*." + c.label + "." + c.domain
	c.mu.RUnlock()

	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	key, err := c.accountKey()
	if err != nil {
		return fmt.Errorf("account key: %w", err)
	}
	client := &acme.Client{Key: key, DirectoryURL: acmeDirectory(), UserAgent: "goonsesh-server", HTTPClient: c.httpClient}
	if _, err := client.Register(ctx, &acme.Account{}, acme.AcceptTOS); err != nil && !errors.Is(err, acme.ErrAccountAlreadyExists) {
		return fmt.Errorf("account: %w", err)
	}
	order, err := client.AuthorizeOrder(ctx, acme.DomainIDs(name))
	if err != nil {
		return fmt.Errorf("order: %w", err)
	}
	var pending []*acme.Challenge
	var values []string
	for _, authzURL := range order.AuthzURLs {
		authz, err := client.GetAuthorization(ctx, authzURL)
		if err != nil {
			return fmt.Errorf("authorization: %w", err)
		}
		if authz.Status == acme.StatusValid {
			continue
		}
		var challenge *acme.Challenge
		for _, candidate := range authz.Challenges {
			if candidate.Type == "dns-01" {
				challenge = candidate
			}
		}
		if challenge == nil {
			return errors.New("the CA offers no dns-01 check")
		}
		value, err := client.DNS01ChallengeRecord(challenge.Token)
		if err != nil {
			return err
		}
		pending = append(pending, challenge)
		values = append(values, value)
	}
	if len(pending) > 0 {
		if err := c.answer(ctx, "set", values); err != nil {
			return fmt.Errorf("dns answer: %w", err)
		}
		defer func() { _ = c.answer(context.Background(), "clear", nil) }()
		c.awaitTXT(ctx, "_acme-challenge."+strings.TrimPrefix(name, "*."), values)
		for _, challenge := range pending {
			if _, err := client.Accept(ctx, challenge); err != nil {
				return fmt.Errorf("accept: %w", err)
			}
		}
		for _, authzURL := range order.AuthzURLs {
			if _, err := client.WaitAuthorization(ctx, authzURL); err != nil {
				return fmt.Errorf("validation: %w", err)
			}
		}
	}
	finalizeURL := order.FinalizeURL
	ready, err := client.WaitOrder(ctx, order.URI)
	if err != nil {
		return fmt.Errorf("order: %w", err)
	}
	if ready.FinalizeURL != "" {
		finalizeURL = ready.FinalizeURL
	}
	certKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{DNSNames: []string{name}}, certKey)
	if err != nil {
		return err
	}
	chain, _, err := client.CreateOrderCert(ctx, finalizeURL, csr, true)
	if err != nil {
		// A CA whose finalize answer names no order (no Location) leaves the client nothing to
		// wait on: wait on the order we know and fetch its certificate.
		done, waitErr := client.WaitOrder(ctx, order.URI)
		if waitErr != nil || done.CertURL == "" {
			return fmt.Errorf("certificate: %w", err)
		}
		if chain, err = client.FetchCert(ctx, done.CertURL, true); err != nil {
			return fmt.Errorf("certificate: %w", err)
		}
	}
	var out []byte
	for _, der := range chain {
		out = append(out, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	}
	keyDER, err := x509.MarshalECPrivateKey(certKey)
	if err != nil {
		return err
	}
	out = append(out, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})...)
	cert, err := certificateFromPEM(out)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(c.certPath(), out, 0o600); err != nil {
		return err
	}
	c.mu.Lock()
	c.cert = &cert
	c.mu.Unlock()
	return nil
}

// waitForTXT waits until a public resolver sees every value, or the propagation time is up (the CA
// then simply tries; a miss costs one failed validation).
func (c *HomeCerts) waitForTXT(ctx context.Context, name string, values []string) {
	resolver := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, "8.8.8.8:53")
	}}
	deadline := time.Now().Add(challengePropagation)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		found, err := resolver.LookupTXT(ctx, name)
		if err == nil && containsAll(found, values) {
			time.Sleep(10 * time.Second) // the CA asks other resolvers too
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Second):
		}
	}
}

func containsAll(have, want []string) bool {
	for _, value := range want {
		found := false
		for _, candidate := range have {
			if candidate == value {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// acmeAnswer asks goonsesh to set (or clear) this server's DNS-01 answers, signed like a heartbeat.
func (a *Agent) acmeAnswer(ctx context.Context, action string, values []string) error {
	a.mu.RLock()
	state := a.state
	a.mu.RUnlock()
	if state == nil {
		return errors.New("not paired")
	}
	ts := time.Now().Unix()
	sig, err := HeartbeatSignature(state.SigningKey, state.ServerID, ts)
	if err != nil {
		return err
	}
	body := map[string]any{"serverId": state.ServerID, "ts": ts, "sig": sig, "action": action}
	if values != nil {
		body["values"] = values
	}
	var result struct {
		OK bool `json:"ok"`
	}
	return a.call(ctx, "home_server_acme", body, &result)
}
