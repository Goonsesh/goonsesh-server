package goonsesh

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stashapp/stash/pkg/logger"
)

// Is there a newer Goonsesh Server? goonsesh.com says so in one small file
// (<web base>/goonsesh-server.json: {"version": "0.2.0", "page": "https://goonsesh.com/…",
// "notes": "…", "downloads": {"macos-arm64": "https://…dmg", "windows": "https://…exe"},
// "sha256": {"macos-arm64": "…"}}), read at start and twice a day. The server tells — in its status,
// for goonsesh's page for this computer, and in the tray menu. On a Mac and on Windows the app then
// installs the newer version itself, when nobody is watching (selfupdate.go); the Linux package
// brings goonsesh's package source along, so there the system's own updates install it, and
// restart.go starts it. Stash's own check against Stash's releases is off
// (internal/api/check_version.go): its packages are not this program.

const (
	updateFile     = "/goonsesh-server.json"
	updateInterval = time.Hour
)

// Release is a version of Goonsesh Server that can be had.
type Release struct {
	Version string `json:"version"`
	Page    string `json:"page"`            // where to get it
	Notes   string `json:"notes,omitempty"` // one line on what is new
	// The package per system ("macos-arm64", "macos-amd64", "windows") and each one's SHA-256.
	Downloads map[string]string `json:"downloads,omitempty"`
	Sha256    map[string]string `json:"sha256,omitempty"`
}

type updateWatch struct {
	mu     sync.RWMutex
	latest *Release
	seenAt time.Time // when goonsesh.com's file was last read
}

var updates updateWatch

// versionNumbers reads "0.2.0", "v0.2.0" or "0.2.0-preview.202611221200 - Unofficial Build" as
// [0 2 0]; nil when it does not start with a number (a development build: "unknown").
func versionNumbers(version string) []int {
	version = strings.TrimPrefix(strings.TrimSpace(version), "v")
	end := strings.IndexFunc(version, func(r rune) bool { return r != '.' && (r < '0' || r > '9') })
	if end >= 0 {
		version = version[:end]
	}
	var out []int
	for _, part := range strings.Split(strings.Trim(version, "."), ".") {
		n, err := strconv.Atoi(part)
		if err != nil {
			return nil
		}
		out = append(out, n)
	}
	return out
}

// NewerVersion says whether latest is a later version than current. A build without a version
// number (a development build) is never told to update.
func NewerVersion(latest, current string) bool {
	a, b := versionNumbers(latest), versionNumbers(current)
	if a == nil || b == nil {
		return false
	}
	for i := 0; i < len(a) || i < len(b); i++ {
		var x, y int
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			return x > y
		}
	}
	// The same numbers: a release candidate (0.2.17-rc10, the .deb's 0.2.17~rc10) is older than the
	// release itself. A preview build stays as it is.
	return releaseCandidate(current) && !releaseCandidate(latest) && versionSuffix(latest) == ""
}

// versionSuffix is what follows a version's numbers: "-rc10" in "0.2.17-rc10".
func versionSuffix(version string) string {
	version = strings.TrimPrefix(strings.TrimSpace(version), "v")
	end := strings.IndexFunc(version, func(r rune) bool { return r != '.' && (r < '0' || r > '9') })
	if end < 0 {
		return ""
	}
	return strings.TrimSpace(version[end:])
}

func releaseCandidate(version string) bool {
	suffix := strings.ToLower(versionSuffix(version))
	return strings.HasPrefix(suffix, "-rc") || strings.HasPrefix(suffix, "~rc")
}

// readRelease takes what goonsesh.com answers: a version and a page on goonsesh.com itself — a
// file that names another site is not followed.
func readRelease(raw []byte, webBase string) *Release {
	var release Release
	if json.Unmarshal(raw, &release) != nil || versionNumbers(release.Version) == nil {
		return nil
	}
	release.Version = strings.TrimPrefix(strings.TrimSpace(release.Version), "v")
	if release.Page != webBase && !strings.HasPrefix(release.Page, webBase+"/") {
		release.Page = webBase
	}
	if len(release.Notes) > 300 {
		release.Notes = release.Notes[:300]
	}
	return &release
}

// Update is the newer version there is, or nil.
func (a *Agent) Update() *Release {
	updates.mu.RLock()
	defer updates.mu.RUnlock()
	if updates.latest == nil || !NewerVersion(updates.latest.Version, a.opts.Version) {
		return nil
	}
	release := *updates.latest
	return &release
}

func (a *Agent) checkUpdate(ctx context.Context) bool {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, a.opts.WebBase+updateFile, nil)
	if err != nil {
		return false
	}
	client := &http.Client{Timeout: 15 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	// goonsesh.com answers a path it does not have with its app (text/html): no such file yet.
	if response.StatusCode != http.StatusOK || !strings.Contains(response.Header.Get("Content-Type"), "json") {
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	if err != nil {
		return false
	}
	release := readRelease(raw, a.opts.WebBase)
	updates.mu.Lock()
	updates.latest = release
	updates.seenAt = time.Now()
	updates.mu.Unlock()
	if release != nil && NewerVersion(release.Version, a.opts.Version) {
		logger.Infof("[goonsesh] Goonsesh Server %s is out (this is %s): %s", release.Version, a.opts.Version, release.Page)
	}
	return true
}

// CheckUpdateNow reads goonsesh.com's file now (the menu's "Check for a newer version") and returns
// the newer version, nil when this is the newest. reached is false when goonsesh.com did not answer:
// "the newest" is then not known.
func (a *Agent) CheckUpdateNow(ctx context.Context) (update *Release, reached bool) {
	reached = a.checkUpdate(ctx)
	return a.Update(), reached
}

// WatchUpdates looks for a newer version now and every hour.
func (a *Agent) WatchUpdates(ctx context.Context) {
	for ctx.Err() == nil {
		a.checkUpdate(ctx)
		sleep(ctx, updateInterval)
	}
}

// updateSeenAt is when goonsesh.com's file was last read.
func updateSeenAt() time.Time {
	updates.mu.RLock()
	defer updates.mu.RUnlock()
	return updates.seenAt
}
