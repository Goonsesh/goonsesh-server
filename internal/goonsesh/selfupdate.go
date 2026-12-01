package goonsesh

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/stashapp/stash/pkg/logger"
)

// A Mac or a Windows computer installs the newer Goonsesh Server itself.
//
// goonsesh.com's small file (update.go) names the package for each system and its SHA-256. Once a
// newer version is named and nobody is watching anything, the app downloads its package into the
// temp folder, checks it against that sum, and hands it to a helper that outlives the app: on a Mac
// a shell script that waits for the app to end, puts the new app where the old one is and opens it;
// on Windows the installer itself, run without a window (it ends the app, installs, starts it). The
// library is not touched by either.
//
// What makes the package trusted is goonsesh.com over HTTPS naming its sum — the package itself may
// lie anywhere. A package whose sum differs is thrown away. A version that could not be installed
// is tried again with the next look at goonsesh.com's file (twice a day), not in a loop.
//
// Linux has no helper and needs no administrator (selfupdate_linux.go): the package is unpacked
// into the server's own folder and this process becomes the program in it.
//
// Not for a development build (no version number).
// GOONSESH_NO_SELF_UPDATE=1 leaves it to the member.

const (
	selfUpdateCheckEvery = time.Minute
	selfUpdateMaxBytes   = 1 << 30
	selfUpdateOffEnv     = "GOONSESH_NO_SELF_UPDATE"
	// Beside the pairing: the sum of the package that was installed last.
	selfUpdateInstalledFile = "goonsesh-update-installed"
)

// LinuxPackage is the Linux package this build came in: the .deb with the window ("linux"), or the
// server alone ("linux-tar", set by that build).
var LinuxPackage = "linux"

// packageKey names this computer's package in goonsesh.com's file; "" where the app does not
// install updates itself.
func packageKey(goos, goarch string) string {
	switch {
	case goos == "darwin" && (goarch == "arm64" || goarch == "amd64"):
		return "macos-" + goarch
	case goos == "windows" && goarch == "amd64":
		return "windows"
	case goos == "linux" && goarch == "amd64":
		return LinuxPackage
	}
	return ""
}

// packageFor is the address and the sum of this computer's package of a release. The address must
// be HTTPS — plain HTTP only where goonsesh itself is (a simulation on this computer).
func packageFor(release *Release, key, webBase string) (address, sum string, ok bool) {
	if release == nil || key == "" {
		return "", "", false
	}
	address, sum = strings.TrimSpace(release.Downloads[key]), strings.ToLower(strings.TrimSpace(release.Sha256[key]))
	secure := strings.HasPrefix(address, "https://") || (strings.HasPrefix(webBase, "http://") && strings.HasPrefix(address, "http://"))
	if _, err := hex.DecodeString(sum); !secure || err != nil || len(sum) != 64 {
		return "", "", false
	}
	return address, sum, true
}

// fetchPackage downloads a package into dir and returns its file once the sum is right.
func fetchPackage(ctx context.Context, address, sum, dir, name string) (string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return "", err
	}
	response, err := (&http.Client{Timeout: 30 * time.Minute}).Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the download answered %d", response.StatusCode)
	}
	path := filepath.Join(dir, name)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o700)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	written, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(response.Body, selfUpdateMaxBytes+1))
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil && written > selfUpdateMaxBytes {
		err = errors.New("the package is larger than a package can be")
	}
	if err == nil && hex.EncodeToString(hash.Sum(nil)) != sum {
		err = errors.New("the package is not the one goonsesh.com names (checksum differs)")
	}
	if err != nil {
		os.Remove(path)
		return "", err
	}
	return path, nil
}

var selfUpdate = struct {
	mu   sync.Mutex
	able bool
	now  chan struct{}
}{now: make(chan struct{}, 1)}

// CanSelfUpdate says whether this app installs a newer version itself.
func CanSelfUpdate() bool {
	selfUpdate.mu.Lock()
	defer selfUpdate.mu.Unlock()
	return selfUpdate.able
}

// InstallUpdateNow has WatchSelfUpdate install the newer version at once, a film or not: the member
// asked for it. False where this app cannot install one itself.
func InstallUpdateNow() bool {
	selfUpdate.mu.Lock()
	able := selfUpdate.able
	selfUpdate.mu.Unlock()
	if !able {
		return false
	}
	select {
	case selfUpdate.now <- struct{}{}:
	default:
	}
	return true
}

// WatchSelfUpdate installs a newer version when there is one and nobody is watching. stop ends
// the server gently and the process with it; the helper started before it puts the new version in
// place and starts it.
func WatchSelfUpdate(ctx context.Context, stop func()) {
	key := packageKey(runtime.GOOS, runtime.GOARCH)
	if key == "" || os.Getenv(selfUpdateOffEnv) != "" {
		return
	}
	if reason := selfUpdateImpossible(); reason != "" {
		logger.Infof("[goonsesh] this app does not update itself: %s", reason)
		return
	}
	selfUpdate.mu.Lock()
	selfUpdate.able = true
	selfUpdate.mu.Unlock()
	tried := ""
	for first := true; ctx.Err() == nil; first = false {
		asked := false
		timer := time.NewTimer(selfUpdateCheckEvery)
		select {
		case <-ctx.Done():
		case <-timer.C:
		case <-selfUpdate.now:
			asked, tried = true, "" // the member asked: a version that failed before is tried again
		}
		timer.Stop()
		if first && ctx.Err() == nil {
			updateRuns() // it has run for a minute: the version it was updated to is a good one
		}
		agent := Current()
		if ctx.Err() != nil || agent == nil {
			continue
		}
		release := agent.Update()
		address, sum, ok := packageFor(release, key, agent.opts.WebBase)
		if !ok || (watchedAt(time.Now()) && !asked) {
			continue
		}
		// A package is installed once. If goonsesh.com's file names a version the package then
		// turns out not to be, the app would otherwise install it again and again.
		installed := filepath.Join(filepath.Dir(agent.opts.StatePath), selfUpdateInstalledFile)
		if last, _ := os.ReadFile(installed); strings.TrimSpace(string(last)) == sum {
			continue
		}
		// One try per look at goonsesh.com's file: the same release value is not tried twice.
		if mark := release.Version + " " + sum + " " + updateSeenAt().String(); mark == tried {
			continue
		} else {
			tried = mark
		}
		logger.Infof("[goonsesh] downloading Goonsesh Server %s", release.Version)
		dir, err := selfUpdateFolder()
		if err != nil {
			logger.Warnf("[goonsesh] the newer version was not installed: %v", err)
			continue
		}
		file, err := fetchPackage(ctx, address, sum, dir, selfUpdateFileName())
		if err != nil {
			os.RemoveAll(dir)
			logger.Warnf("[goonsesh] the newer version was not installed: %v", err)
			continue
		}
		if watchedAt(time.Now()) { // somebody started a film during the download
			os.RemoveAll(dir)
			tried = ""
			continue
		}
		if err := startInstaller(file); err != nil {
			os.RemoveAll(dir)
			logger.Warnf("[goonsesh] the newer version was not installed: %v", err)
			continue
		}
		_ = os.WriteFile(installed, []byte(sum+"\n"), 0o600)
		logger.Infof("[goonsesh] installing Goonsesh Server %s — back in a moment", release.Version)
		stop()
		return
	}
}

// selfUpdateFolder is a new folder only this user can open, for one download. A fixed name in a
// shared temp folder (/tmp on a Linux box with several users) could be made, and swapped after the
// sha256 check, by another user (2026-12-01). The folders of earlier updates go first.
func selfUpdateFolder() (string, error) {
	if old, err := filepath.Glob(filepath.Join(os.TempDir(), selfUpdateFolderPrefix+"*")); err == nil {
		for _, dir := range old {
			_ = os.RemoveAll(dir) // another user's stays: not ours to remove
		}
	}
	return os.MkdirTemp("", selfUpdateFolderPrefix)
}

const selfUpdateFolderPrefix = "goonsesh-server-update-"
