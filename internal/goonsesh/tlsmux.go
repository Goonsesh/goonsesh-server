package goonsesh

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"html"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/stashapp/stash/pkg/logger"
)

// One port, http and https. Browsers try https first for an address typed without a scheme (Safari,
// and Chrome or Firefox with "always use secure connections"): 192.168.0.2:9978 became
// https://192.168.0.2:9978, the port answered a TLS handshake with plain HTTP, and the browser showed
// "can't open the page" with no word why. So a connection that opens with a TLS handshake is answered
// in TLS. No public certificate can name a home network address, so for one the browser warns first;
// past that warning the page says where goonsesh works (serveHTTPSExplanation).

// tlsRecordHandshake is the first byte of every TLS connection (a ClientHello record). No HTTP method
// starts with it.
const tlsRecordHandshake = 0x16

// How long a new connection may take to send its first byte before it is dropped.
const firstByteTimeout = 10 * time.Second

// muxListener hands out plain connections as they are and TLS connections already wrapped, so
// http.Server sees *tls.Conn and fills in Request.TLS. Sorting happens off the accept loop: a client
// that connects and says nothing holds up nobody else.
type muxListener struct {
	net.Listener
	tlsConfig *tls.Config
	conns     chan net.Conn
	errs      chan error
	closeOnce sync.Once
	done      chan struct{}
}

func newMuxListener(inner net.Listener, tlsConfig *tls.Config) *muxListener {
	l := &muxListener{
		Listener:  inner,
		tlsConfig: tlsConfig,
		conns:     make(chan net.Conn),
		errs:      make(chan error, 1),
		done:      make(chan struct{}),
	}
	go l.acceptLoop()
	return l
}

func (l *muxListener) acceptLoop() {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			select {
			case l.errs <- err:
			case <-l.done:
			}
			var netErr net.Error
			if errors.As(err, &netErr) && netErr.Timeout() {
				continue
			}
			return
		}
		go l.sort(conn)
	}
}

func (l *muxListener) sort(conn net.Conn) {
	_ = conn.SetReadDeadline(time.Now().Add(firstByteTimeout))
	reader := bufio.NewReader(conn)
	first, err := reader.Peek(1)
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil {
		_ = conn.Close()
		return
	}
	var sorted net.Conn = &peekedConn{Conn: conn, reader: reader}
	if first[0] == tlsRecordHandshake {
		sorted = tls.Server(sorted, l.tlsConfig)
	}
	select {
	case l.conns <- sorted:
	case <-l.done:
		_ = sorted.Close()
	}
}

func (l *muxListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case err := <-l.errs:
		return nil, err
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *muxListener) Close() error {
	l.closeOnce.Do(func() { close(l.done) })
	return l.Listener.Close()
}

// peekedConn reads the byte Peek looked at before the rest.
type peekedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *peekedConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

// ---------------------------------------------------------------------------------- the certificate

// selfSignedCertificate is this computer's own certificate for https on a bare address, kept in the
// data folder so a browser that was told to go on past the warning once is not asked again after
// every start. A new one when the file is missing, unreadable or close to running out.
func selfSignedCertificate(dataDir string) (tls.Certificate, error) {
	if dataDir == "" || dataDir == "." {
		// No data folder (an agent made up in a test): nothing is kept.
		data, err := newSelfSignedPEM(time.Now())
		if err != nil {
			return tls.Certificate{}, err
		}
		return certificateFromPEM(data)
	}
	path := filepath.Join(dataDir, "tls", "self-signed.pem")
	if data, err := os.ReadFile(path); err == nil {
		if cert, err := certificateFromPEM(data); err == nil && cert.Leaf != nil && time.Until(cert.Leaf.NotAfter) > 30*24*time.Hour {
			return cert, nil
		}
	}
	data, err := newSelfSignedPEM(time.Now())
	if err != nil {
		return tls.Certificate{}, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err == nil {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			logger.Warnf("[goonsesh] https: could not keep the certificate: %v", err)
		}
	}
	return certificateFromPEM(data)
}

func newSelfSignedPEM(now time.Time) ([]byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return nil, err
	}
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "Goonsesh Server", Organization: []string{"Goonsesh Server"}},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(825 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}
	out := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return append(out, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})...), nil
}

func certificateFromPEM(data []byte) (tls.Certificate, error) {
	cert, err := tls.X509KeyPair(data, data)
	if err != nil {
		return tls.Certificate{}, err
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return tls.Certificate{}, err
	}
	cert.Leaf = leaf
	return cert, nil
}

// bareAddressTLSConfig answers every TLS connection with this computer's own certificate.
func bareAddressTLSConfig(dataDir string) (*tls.Config, error) {
	cert, err := selfSignedCertificate(dataDir)
	if err != nil {
		return nil, fmt.Errorf("https certificate: %w", err)
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{cert},
		NextProtos:   []string{"http/1.1"},
	}, nil
}

// ---------------------------------------------------------------------------------- the page

// serveHTTPSExplanation is what https on a bare address shows: goonsesh is here at http, and
// goonsesh.com reaches this computer from any browser at home.
func serveHTTPSExplanation(rw http.ResponseWriter, r *http.Request, webBase string) {
	rw.Header().Set("Content-Type", "text/html; charset=utf-8")
	rw.Header().Set("Cache-Control", "no-store")
	rw.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		rw.WriteHeader(http.StatusMisdirectedRequest)
		return
	}
	plain := "http://" + r.Host + r.URL.RequestURI()
	_, _ = io.WriteString(rw, `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">`+
		`<title>Goonsesh Server</title>`+
		`<body style="font-family:system-ui,sans-serif;margin:0;padding:32px 24px;max-width:520px;line-height:1.5">`+
		`<h1 style="font-size:22px;margin:0 0 12px">Open this address with http</h1>`+
		`<p>Goonsesh Server answers at <b>http://</b> on your home network. Your browser switched to https by itself.</p>`+
		`<p><a href="`+html.EscapeString(plain)+`" style="font-weight:600">Open `+html.EscapeString("http://"+r.Host)+`</a></p>`+
		`<p>Or open <a href="`+html.EscapeString(webBase)+`">`+html.EscapeString(displayHost(webBase))+`</a> and go to My Library. On the computer the server runs on, choose Open Goonsesh in the Goonsesh Server menu.</p>`+
		`</body>`)
}

func displayHost(base string) string {
	for _, prefix := range []string{"https://", "http://"} {
		if len(base) > len(prefix) && base[:len(prefix)] == prefix {
			return base[len(prefix):]
		}
	}
	return base
}
