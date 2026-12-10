package goonsesh

import (
	"context"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stashapp/stash/pkg/logger"
)

// The program was replaced while it runs: become the new one.
//
// On Linux, Goonsesh Server comes from goonsesh's package source, and the system's own automatic
// updates install a newer version by themselves (scripts/goonsesh/package-linux.sh). The package
// manager puts the new program where the old one was; this process goes on running the old one
// until it is started again. So it looks at its own file once a minute. Once that is another file
// than the one it was started from — and still the same one a check later, so the package is all
// there — and nobody is watching anything, it stops the server and starts the program again in
// its place: the same process, the same session, the same service. A program that is gone (the
// package was removed) is not a newer one.

const (
	programCheckEvery = time.Minute
	// A film that was being watched a moment ago is paused, not over.
	watchingQuiet = 5 * time.Minute
	// For trying it out: seconds between two looks at the program.
	programCheckEnv = "GOONSESH_PROGRAM_CHECK_SECONDS"
)

var started struct {
	path string
	info os.FileInfo
	args []string
	env  []string
}

// RememberStart notes the program this process is, with what it was started with. First thing in
// main: before PATH is changed, and before a package manager can have replaced the file.
func RememberStart() {
	path, err := os.Executable()
	if err != nil {
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		return
	}
	started.path, started.info = path, info
	started.args = append([]string(nil), os.Args...)
	started.env = os.Environ()
}

// replacedBy says whether the file now at the program's place is another program than the one
// running. A package manager writes the new file beside the old and renames it: another file, never
// the same one with other contents (a running program's file cannot be written to).
func replacedBy(start, now os.FileInfo) bool {
	if start == nil || now == nil || !now.Mode().IsRegular() || now.Mode()&0o111 == 0 {
		return false
	}
	return !os.SameFile(start, now)
}

// ---- is somebody watching ----

var watching struct {
	mu   sync.Mutex
	open int
	last time.Time
}

// footage says whether a request is somebody watching (or taking) a video: a stream, its HLS
// pieces, a download, a clip.
func footage(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	path := r.URL.Path
	return strings.Contains(path, "/stream") || strings.HasSuffix(path, "/download") || strings.HasSuffix(path, "/clip.mp4") ||
		strings.HasPrefix(path, "/tv/") // GoonseshTV streamed in the house (internal/api/goonsesh_tv_stream.go)
}

// TrackWatching notes when videos are being served, so the server does not start again under
// somebody's film.
func TrackWatching(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !footage(r) {
			next.ServeHTTP(w, r)
			return
		}
		watching.mu.Lock()
		watching.open++
		watching.last = time.Now()
		watching.mu.Unlock()
		defer func() {
			watching.mu.Lock()
			watching.open--
			watching.last = time.Now()
			watching.mu.Unlock()
		}()
		next.ServeHTTP(w, r)
	})
}

func watchedAt(now time.Time) bool {
	watching.mu.Lock()
	defer watching.mu.Unlock()
	return watching.open > 0 || (!watching.last.IsZero() && now.Sub(watching.last) < watchingQuiet)
}

// ---- the watch ----

// programWatch decides, look by look, when to start again.
type programWatch struct {
	start   os.FileInfo
	look    func() os.FileInfo // the file at the program's place now; nil when there is none
	busy    func() bool
	seen    os.FileInfo // the newer program of the look before
	waiting bool        // said once that somebody is watching
}

// due is one look: true once a newer program has been there for two looks and nobody is watching.
func (w *programWatch) due() bool {
	now := w.look()
	if !replacedBy(w.start, now) {
		w.seen = nil
		return false
	}
	if w.seen == nil || !os.SameFile(w.seen, now) {
		w.seen = now // just arrived, or replaced once more: the package may still be unpacking
		logger.Infof("[goonsesh] a newer Goonsesh Server was installed")
		return false
	}
	if w.busy() {
		if !w.waiting {
			w.waiting = true
			logger.Infof("[goonsesh] starting the newer Goonsesh Server once nobody is watching")
		}
		return false
	}
	return true
}

// WatchProgram calls restart, once, when the program was replaced by a newer one and nobody is
// watching. Returns without doing anything when the program's own file is not known.
func WatchProgram(ctx context.Context, restart func()) {
	if started.info == nil {
		return
	}
	every := programCheckEvery
	if seconds, err := strconv.Atoi(os.Getenv(programCheckEnv)); err == nil && seconds > 0 {
		every = time.Duration(seconds) * time.Second
	}
	watch := &programWatch{
		start: started.info,
		look: func() os.FileInfo {
			info, err := os.Stat(started.path)
			if err != nil {
				return nil
			}
			return info
		},
		busy: func() bool { return watchedAt(time.Now()) },
	}
	for ctx.Err() == nil {
		sleep(ctx, every)
		if ctx.Err() == nil && watch.due() {
			restart()
			return
		}
	}
}
