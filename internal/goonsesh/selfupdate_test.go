package goonsesh

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestPackageKey(t *testing.T) {
	for in, want := range map[[2]string]string{
		{"darwin", "arm64"}: "macos-arm64", {"darwin", "amd64"}: "macos-amd64", {"windows", "amd64"}: "windows",
		{"windows", "arm64"}: "", {"linux", "amd64"}: "linux", {"linux", "arm64"}: "",
	} {
		if got := packageKey(in[0], in[1]); got != want {
			t.Errorf("packageKey(%v) = %q, want %q", in, got, want)
		}
	}
}

// A package is taken only with an HTTPS address and a whole SHA-256; plain HTTP only where
// goonsesh itself is plain HTTP (a simulation).
func TestPackageFor(t *testing.T) {
	sum := hex.EncodeToString(make([]byte, 32))
	release := func(address, sum string) *Release {
		return &Release{Version: "1.0.0", Downloads: map[string]string{"windows": address}, Sha256: map[string]string{"windows": sum}}
	}
	for name, tc := range map[string]struct {
		release *Release
		web     string
		ok      bool
	}{
		"https":            {release("https://x.test/a.exe", sum), "https://goonsesh.com", true},
		"upper-case sum":   {release("https://x.test/a.exe", "AB"+sum[2:]), "https://goonsesh.com", true},
		"http":             {release("http://x.test/a.exe", sum), "https://goonsesh.com", false},
		"http in a sim":    {release("http://127.0.0.1/a.exe", sum), "http://localhost:3001", true},
		"no sum":           {release("https://x.test/a.exe", ""), "https://goonsesh.com", false},
		"half a sum":       {release("https://x.test/a.exe", sum[:20]), "https://goonsesh.com", false},
		"no such package":  {&Release{Version: "1.0.0"}, "https://goonsesh.com", false},
		"no release":       {nil, "https://goonsesh.com", false},
		"a file, no https": {release("file:///etc/passwd", sum), "https://goonsesh.com", false},
	} {
		if _, _, ok := packageFor(tc.release, "windows", tc.web); ok != tc.ok {
			t.Errorf("%s: ok = %v", name, ok)
		}
	}
}

// A download whose sum differs is thrown away; the right one is kept.
func TestFetchPackage(t *testing.T) {
	body := []byte("the package")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/package" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(body)
	}))
	defer server.Close()
	sum := sha256.Sum256(body)
	right := hex.EncodeToString(sum[:])
	dir := t.TempDir()

	path, err := fetchPackage(context.Background(), server.URL+"/package", right, dir, "p")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != string(body) {
		t.Fatalf("kept %q", got)
	}
	os.Remove(path)
	for name, tc := range map[string][2]string{
		"another sum": {server.URL + "/package", hex.EncodeToString(make([]byte, 32))},
		"not there":   {server.URL + "/gone", right},
	} {
		if _, err := fetchPackage(context.Background(), tc[0], tc[1], dir, "p"); err == nil {
			t.Errorf("%s: taken", name)
		}
		if _, err := os.Stat(filepath.Join(dir, "p")); err == nil {
			t.Errorf("%s: the file was left behind", name)
		}
	}
}
