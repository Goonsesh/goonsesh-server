package goonsesh

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/acme"
)

func TestWithHTTPSNamesPutsNamesFirst(t *testing.T) {
	list := []string{"http://192.168.0.2:9977", "http://100.64.1.2:9977", "http://localhost:9977"}
	hostFor := func(ip string) string {
		if ip == "100.64.1.2" {
			return ""
		}
		return ip + ".label.goonsesh.net"
	}
	got := withHTTPSNames(list, hostFor)
	want := []string{
		"https://192.168.0.2.label.goonsesh.net:9977", "https://127.0.0.1.label.goonsesh.net:9977",
		"http://192.168.0.2:9977", "http://100.64.1.2:9977", "http://localhost:9977",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %v", got)
	}
	if got := withHTTPSNames(list, func(string) string { return "" }); !slices.Equal(got, list) {
		t.Errorf("without a certificate: %v", got)
	}
}

func TestHeartbeatNamesAreChecked(t *testing.T) {
	if !validTLSLabel("abcdefghijklmnop") || validTLSLabel("ABC") || validTLSLabel("a.b") {
		t.Error("label check")
	}
	if !validTLSDomain("goonsesh.net") || validTLSDomain("example.com") {
		t.Error("domain check")
	}
}

// The whole order against Pebble, Let's Encrypt's test CA, with its DNS test server standing in for
// goonsesh's records. Runs when PEBBLE_CERTS names Pebble's test/certs folder and these run:
//
//	pebble-challtestsrv -http01 "" -https01 "" -tlsalpn01 "" -dns01 :8053 -management :8055
//	PEBBLE_VA_NOSLEEP=1 pebble -config test/config/pebble-config.json -dnsserver 127.0.0.1:8053
func TestOrderAgainstPebble(t *testing.T) {
	certsDir := os.Getenv("PEBBLE_CERTS")
	if certsDir == "" {
		t.Skip("PEBBLE_CERTS not set")
	}
	t.Setenv("GOONSESH_ACME_DIRECTORY", "https://localhost:14000/dir")
	minica, err := os.ReadFile(filepath.Join(certsDir, "pebble.minica.pem"))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(minica)
	caClient := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}

	dataDir := t.TempDir()
	agent := &Agent{opts: Options{StatePath: filepath.Join(dataDir, "state.json")}}
	certs := agent.Certs()
	certs.httpClient = caClient
	setTXT := func(action string, values []string) error {
		host := "_acme-challenge.abcdefghijklmnop.goonsesh.net."
		if action == "clear" {
			body, _ := json.Marshal(map[string]string{"host": host})
			_, err := http.Post("http://localhost:8055/clear-txt", "application/json", bytes.NewReader(body))
			return err
		}
		for _, value := range values {
			body, _ := json.Marshal(map[string]string{"host": host, "value": value})
			if _, err := http.Post("http://localhost:8055/set-txt", "application/json", bytes.NewReader(body)); err != nil {
				return err
			}
		}
		return nil
	}
	certs.answer = func(_ context.Context, action string, values []string) error { return setTXT(action, values) }
	certs.awaitTXT = func(context.Context, string, []string) {}

	certs.setNames("goonsesh.net", "abcdefghijklmnop")
	if !certs.needsCert() {
		t.Fatal("no certificate yet, but none wanted")
	}
	if err := certs.order(context.Background()); err != nil {
		t.Fatal(err)
	}
	if certs.needsCert() || certs.Suffix() != ".abcdefghijklmnop.goonsesh.net" {
		t.Fatalf("after the order: suffix %q", certs.Suffix())
	}
	if certs.HostFor("192.168.0.2") != "192-168-0-2.abcdefghijklmnop.goonsesh.net" {
		t.Errorf("host: %q", certs.HostFor("192.168.0.2"))
	}

	// Kept: a restart answers with it at once.
	if again := newHomeCerts(agent, dataDir); again.Suffix() == "" {
		t.Error("the certificate was not kept")
	}

	// A browser by name gets it and HTTP/2; by bare address the computer's own and HTTP/1.1.
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.Proto)
	})}
	ServeHTTP2(server)
	go func() { _ = server.Serve(certs.Listen(inner)) }()
	defer server.Close()

	roots := caRoots(t, caClient)
	conn, err := tls.Dial("tcp", inner.Addr().String(), &tls.Config{
		ServerName: "192-168-0-2.abcdefghijklmnop.goonsesh.net", RootCAs: roots, NextProtos: []string{"h2", "http/1.1"},
	})
	if err != nil {
		t.Fatalf("by name: %v", err)
	}
	if proto := conn.ConnectionState().NegotiatedProtocol; proto != "h2" {
		t.Errorf("by name: %q, not h2", proto)
	}
	_ = conn.Close()
	bare, err := tls.Dial("tcp", inner.Addr().String(), &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h2", "http/1.1"}})
	if err != nil {
		t.Fatalf("by address: %v", err)
	}
	if proto := bare.ConnectionState().NegotiatedProtocol; proto == "h2" {
		t.Error("by address: h2")
	}
	if bare.ConnectionState().PeerCertificates[0].Subject.CommonName != "Goonsesh Server" {
		t.Error("by address: not the computer's own certificate")
	}
	_ = bare.Close()
}

// caRoots is Pebble's issuing root, which changes at every start.
func caRoots(t *testing.T, client *http.Client) *x509.CertPool {
	response, err := client.Get("https://localhost:15000/roots/0")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, _ := io.ReadAll(response.Body)
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		t.Fatal("no root")
	}
	return pool
}

func TestStatusForTheHeartbeat(t *testing.T) {
	dataDir := t.TempDir()
	agent := &Agent{opts: Options{StatePath: filepath.Join(dataDir, "state.json")}}
	certs := agent.Certs()
	if certs.Status() != nil {
		t.Fatal("a status before goonsesh gave names")
	}
	certs.setNames("goonsesh.net", "abcdefghijklmnop")
	if got := certs.Status(); got["state"] != "pending" || got["error"] != nil {
		t.Fatalf("before the first order: %v", got)
	}
	certs.noteOrder(errors.New("dns answer: home_server_acme: not-enabled (PERMISSION_DENIED)\nmore"))
	got := certs.Status()
	if got["state"] != "failing" || got["error"] != "dns answer: home_server_acme: not-enabled (PERMISSION_DENIED)" || got["failedAt"] == nil {
		t.Fatalf("after a failed order: %v", got)
	}
	certs.noteOrder(nil)
	if got := certs.Status(); got["state"] != "pending" || got["error"] != nil {
		t.Fatalf("after one that worked, still without a certificate here: %v", got)
	}
	if long := shortFailure(errors.New(strings.Repeat("x", 400))); len(long) != 160 {
		t.Errorf("error not cut: %d", len(long))
	}
}

func TestRateLimitIsShownWithItsRetry(t *testing.T) {
	now := time.Now()
	limited := func(retryAfter string) error {
		header := http.Header{}
		if retryAfter != "" {
			header.Set("Retry-After", retryAfter)
		}
		return fmt.Errorf("order: %w", &acme.Error{StatusCode: 429, ProblemType: "urn:ietf:params:acme:error:rateLimited",
			Detail: "too many certificates (50) already issued for \"goonsesh.net\"", Header: header})
	}
	if retry, ok := certRateLimited(limited("7200"), now); !ok || retry.Sub(now) != 2*time.Hour {
		t.Fatalf("Retry-After of two hours: %v %v", retry, ok)
	}
	if retry, ok := certRateLimited(limited(""), now); !ok || retry.Sub(now) != certLimitWaitDefault {
		t.Fatalf("no Retry-After: %v", retry.Sub(now))
	}
	if retry, _ := certRateLimited(limited("2592000"), now); retry.Sub(now) != certLimitWaitMax {
		t.Fatalf("a month is capped: %v", retry.Sub(now))
	}
	goonsesh := fmt.Errorf("dns answer: %w", fmt.Errorf("home_server_acme: limited:%d (RESOURCE_EXHAUSTED)", now.Add(3*time.Hour).UnixMilli()))
	if retry, ok := certRateLimited(goonsesh, now); !ok || retry.Sub(now).Round(time.Second) != 3*time.Hour {
		t.Fatalf("goonsesh's own limit: %v %v", retry.Sub(now), ok)
	}
	if _, ok := certRateLimited(errors.New("dns answer: timeout"), now); ok {
		t.Fatal("another failure taken for the limit")
	}

	agent := &Agent{opts: Options{StatePath: filepath.Join(t.TempDir(), "state.json")}}
	certs := agent.Certs()
	certs.setNames("goonsesh.net", "abcdefghijklmnop")
	certs.noteOrder(limited("3600"))
	if got := certs.Status(); got["state"] != "failing" || got["retryAt"] == nil {
		t.Fatalf("limited: %v", got)
	}
	certs.noteOrder(errors.New("validation: timeout"))
	if got := certs.Status(); got["retryAt"] != nil {
		t.Fatalf("another failure keeps the retry: %v", got)
	}
}

func TestPublicURLStaysPlainAndHTTPSForNamesIt(t *testing.T) {
	dataDir := t.TempDir()
	agent := &Agent{opts: Options{StatePath: filepath.Join(dataDir, "state.json"), PublicURL: "http://192.168.0.2:9977", Port: 9977}}
	certs := agent.Certs()
	if got := agent.HTTPSFor("http://192.168.0.2:9977/tv"); got != "" {
		t.Fatalf("a name without a certificate: %q", got)
	}
	certs.setNames("goonsesh.net", "abcdefghijklmnop")
	certs.mu.Lock()
	certs.cert = &tls.Certificate{Leaf: &x509.Certificate{
		DNSNames: []string{"*.abcdefghijklmnop.goonsesh.net"}, NotAfter: time.Now().Add(60 * 24 * time.Hour),
	}}
	certs.mu.Unlock()
	if got := agent.addresses()[0]; got != "https://192-168-0-2.abcdefghijklmnop.goonsesh.net:9977" {
		t.Fatalf("named first in the list: %q", got)
	}
	if got := agent.publicURL(); got != "http://192.168.0.2:9977" {
		t.Errorf("public address: %q, want the plain one", got)
	}
	if got := agent.HTTPSFor("http://192.168.0.2:9977/tv"); got != "https://192-168-0-2.abcdefghijklmnop.goonsesh.net:9977/tv" {
		t.Errorf("https for the stream: %q", got)
	}
	if got := agent.HTTPSFor("http://localhost:9977"); got != "https://127-0-0-1.abcdefghijklmnop.goonsesh.net:9977" {
		t.Errorf("https for localhost: %q", got)
	}
	if agent.HTTPSFor("https://example.com") != "" || agent.HTTPSFor("http://example.com:9977") != "" {
		t.Error("a name for something that is no address of this computer")
	}
}
