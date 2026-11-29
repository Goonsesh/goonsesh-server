package goonsesh

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// A TUS server the size of the test: one upload, its bytes, and one PATCH that fails on purpose.
type fakeTus struct {
	mu       sync.Mutex
	length   int64
	meta     string
	headers  http.Header
	data     bytes.Buffer
	failNext bool
}

func (f *fakeTus) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.Method {
	case http.MethodPost:
		f.length, _ = strconv.ParseInt(r.Header.Get("Upload-Length"), 10, 64)
		f.meta = r.Header.Get("Upload-Metadata")
		f.headers = r.Header.Clone()
		w.Header().Set("Location", "/tusupload/abc")
		w.WriteHeader(http.StatusCreated)
	case http.MethodHead:
		w.Header().Set("Upload-Offset", strconv.Itoa(f.data.Len()))
		w.WriteHeader(http.StatusOK)
	case http.MethodPatch:
		offset, _ := strconv.Atoi(r.Header.Get("Upload-Offset"))
		if offset != f.data.Len() {
			w.WriteHeader(http.StatusConflict)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if f.failNext {
			// Half of it arrives, then the connection "breaks".
			f.data.Write(body[:len(body)/2])
			f.failNext = false
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		f.data.Write(body)
		w.Header().Set("Upload-Offset", strconv.Itoa(f.data.Len()))
		w.WriteHeader(http.StatusNoContent)
	}
}

func TestPushSendsTheWholeFileAndResumes(t *testing.T) {
	fake := &fakeTus{failNext: true}
	server := httptest.NewServer(fake)
	defer server.Close()

	content := []byte(strings.Repeat("goonsesh-", 50))
	path := filepath.Join(t.TempDir(), "clip.mp4")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	pusher := &Pusher{Client: server.Client(), ChunkSize: 64, Retries: 3, Backoff: func(int) time.Duration { return 0 }}
	up := PushUpload{
		Endpoint: server.URL + "/tusupload",
		Headers:  map[string]string{"AuthorizationSignature": "sig", "VideoId": "vid", "Cookie": "never"},
		Metadata: map[string]string{"title": "s7", "collection": "col"},
	}
	var last int64
	if err := pusher.Push(context.Background(), up, path, "video/mp4", func(sent, total int64) { last = sent }); err != nil {
		t.Fatalf("push: %v", err)
	}
	if !bytes.Equal(fake.data.Bytes(), content) || fake.length != int64(len(content)) || last != int64(len(content)) {
		t.Fatalf("got %d of %d bytes (last progress %d)", fake.data.Len(), len(content), last)
	}
	if fake.headers.Get("AuthorizationSignature") != "sig" || fake.headers.Get("Cookie") != "" {
		t.Errorf("headers passed on: %v", fake.headers)
	}
	want := map[string]string{"collection": "col", "filetype": "video/mp4", "title": "s7"}
	for _, pair := range strings.Split(fake.meta, ",") {
		key, value, _ := strings.Cut(pair, " ")
		decoded, _ := base64.StdEncoding.DecodeString(value)
		if want[key] != string(decoded) {
			t.Errorf("metadata %s = %q", key, decoded)
		}
		delete(want, key)
	}
	if len(want) != 0 {
		t.Errorf("metadata missing: %v", want)
	}
}

func TestPushOnlyToBunny(t *testing.T) {
	for endpoint, ok := range map[string]bool{
		"https://video.bunnycdn.com/tusupload":        true,
		"https://video.bunnycdn.com/tusupload/":       false,
		"http://video.bunnycdn.com/tusupload":         false,
		"https://evil.example/tusupload":              false,
		"https://video.bunnycdn.com.evil.example/x":   false,
		"https://video.bunnycdn.com/tusupload?u=evil": false,
	} {
		if ValidPushEndpoint(endpoint) != ok {
			t.Errorf("%s: want %v", endpoint, ok)
		}
	}
}

func TestPushRefusesAnUploadAddressElsewhere(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "https://evil.example/steal")
		w.WriteHeader(http.StatusCreated)
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "clip.mp4")
	_ = os.WriteFile(path, []byte("x"), 0o600)
	pusher := &Pusher{Client: server.Client(), ChunkSize: 64, Retries: 0}
	if err := pusher.Push(context.Background(), PushUpload{Endpoint: server.URL + "/tusupload"}, path, "video/mp4", nil); err == nil {
		t.Fatal("pushed to an address on another host")
	}
}
