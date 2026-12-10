package goonsesh

import (
	"bytes"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// One port answers plain http as before and a TLS handshake in TLS, with Request.TLS set.
func TestMuxListenerServesHTTPAndHTTPSOnOnePort(t *testing.T) {
	tlsConfig, err := bareAddressTLSConfig(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listener := newMuxListener(inner, tlsConfig)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil {
			_, _ = io.WriteString(w, "tls")
			return
		}
		_, _ = io.WriteString(w, "plain")
	})}
	go func() { _ = server.Serve(listener) }()
	defer server.Close()

	// A client that connects and says nothing holds up nobody.
	silent, err := net.Dial("tcp", inner.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()

	address := inner.Addr().String()
	get := func(client *http.Client, url string) string {
		t.Helper()
		response, err := client.Get(url)
		if err != nil {
			t.Fatalf("%s: %v", url, err)
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return string(body)
	}
	plain := &http.Client{Timeout: 3 * time.Second}
	secure := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	if got := get(plain, "http://"+address+"/"); got != "plain" {
		t.Errorf("http: got %q", got)
	}
	if got := get(secure, "https://"+address+"/"); got != "tls" {
		t.Errorf("https: got %q", got)
	}
	if got := get(plain, "http://"+address+"/again"); got != "plain" {
		t.Errorf("http after https: got %q", got)
	}
}

// The certificate is kept: a browser told once to go on is not asked again after a restart.
func TestSelfSignedCertificateIsKept(t *testing.T) {
	dir := t.TempDir()
	first, err := selfSignedCertificate(dir)
	if err != nil {
		t.Fatal(err)
	}
	second, err := selfSignedCertificate(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first.Certificate[0], second.Certificate[0]) {
		t.Error("a second start made a new certificate")
	}
}

// https on the web app's port says where goonsesh works instead of a broken page.
func TestWebAppAnswersHTTPSWithTheExplanation(t *testing.T) {
	w := &WebApp{agent: &Agent{opts: Options{WebBase: "https://goonsesh.com", StatePath: filepath.Join(t.TempDir(), "state.json")}}}
	request := httptest.NewRequest(http.MethodGet, "https://192.168.0.2:9978/library?x=1", nil)
	request.TLS = &tls.ConnectionState{}
	recorder := httptest.NewRecorder()
	w.ServeHTTP(recorder, request)
	body := recorder.Body.String()
	for _, want := range []string{`href="http://192.168.0.2:9978/library?x=1"`, "goonsesh.com", "Open Goonsesh"} {
		if !strings.Contains(body, want) {
			t.Errorf("page misses %q:\n%s", want, body)
		}
	}
	if strings.ContainsAny(body, "\u2013\u2014") {
		t.Error("page has a dash")
	}
}
