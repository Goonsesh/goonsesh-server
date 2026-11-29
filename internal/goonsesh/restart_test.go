package goonsesh

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// install puts a program at path the way a package manager does: written beside it, then renamed.
func install(t *testing.T, path, contents string, mode os.FileMode) os.FileInfo {
	t.Helper()
	if err := os.WriteFile(path+".new", []byte(contents), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func TestAProgramInstalledOverThisOneIsANewerOne(t *testing.T) {
	path := filepath.Join(t.TempDir(), "goonsesh-server")
	start := install(t, path, "one", 0o755)

	if again, _ := os.Stat(path); replacedBy(start, again) {
		t.Error("the program it was started from is not a newer one")
	}
	if !replacedBy(start, install(t, path, "two", 0o755)) {
		t.Error("a program installed over it was not seen")
	}
	if replacedBy(start, install(t, path, "not a program", 0o644)) {
		t.Error("a file that cannot be run is not a program")
	}
	if replacedBy(start, nil) {
		t.Error("a program that is gone (the package was removed) is not a newer one")
	}
	if replacedBy(nil, start) {
		t.Error("without knowing its own file, nothing is newer")
	}
}

func TestTheNewerProgramIsStartedWhenItIsAllThereAndNobodyWatches(t *testing.T) {
	path := filepath.Join(t.TempDir(), "goonsesh-server")
	start := install(t, path, "one", 0o755)
	busy := false
	watch := &programWatch{
		start: start,
		look: func() os.FileInfo {
			info, err := os.Stat(path)
			if err != nil {
				return nil
			}
			return info
		},
		busy: func() bool { return busy },
	}

	if watch.due() {
		t.Fatal("nothing was installed")
	}
	install(t, path, "two", 0o755)
	if watch.due() {
		t.Fatal("started at the first sight of it: the package may still be unpacking")
	}
	install(t, path, "three", 0o755)
	if watch.due() {
		t.Fatal("replaced once more between two looks: that one has only just arrived too")
	}
	busy = true
	if watch.due() || watch.due() {
		t.Fatal("started under somebody's film")
	}
	busy = false
	if !watch.due() {
		t.Fatal("all there and nobody watching: start it")
	}

	// Removed after it was seen: nothing to start, and a later install begins from the beginning.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if watch.due() {
		t.Fatal("the program is gone")
	}
	install(t, path, "four", 0o755)
	if watch.due() {
		t.Fatal("first sight again after it was gone")
	}
}

func TestAFilmBeingWatchedIsNoticed(t *testing.T) {
	watching.mu.Lock()
	watching.open, watching.last = 0, time.Time{}
	watching.mu.Unlock()

	playing, stop := make(chan struct{}), make(chan struct{})
	handler := TrackWatching(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/goonsesh/scene/7/stream" {
			close(playing)
			<-stop
		}
	}))
	get := func(method, path string) {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(method, path, nil))
	}

	for _, quiet := range [][2]string{
		{http.MethodGet, "/goonsesh/api/scenes"},
		{http.MethodGet, "/goonsesh/scene/7/thumb"},
		{http.MethodPost, "/goonsesh/api/scene/7/view"},
	} {
		get(quiet[0], quiet[1])
	}
	if watchedAt(time.Now()) {
		t.Fatal("browsing the library is not watching a film")
	}

	done := make(chan struct{})
	go func() { get(http.MethodGet, "/goonsesh/scene/7/stream"); close(done) }()
	<-playing
	if !watchedAt(time.Now().Add(time.Hour)) {
		t.Error("a stream that is open is being watched, however long")
	}
	close(stop)
	<-done
	if !watchedAt(time.Now().Add(watchingQuiet / 2)) {
		t.Error("a film that stopped a moment ago is paused, not over")
	}
	if watchedAt(time.Now().Add(2 * watchingQuiet)) {
		t.Error("nobody has watched for a while")
	}

	for _, path := range []string{"/goonsesh/scene/7/stream.m3u8/3.ts", "/scene/7/stream.mp4", "/goonsesh/scene/7/download", "/goonsesh/scene/7/clip.mp4"} {
		watching.mu.Lock()
		watching.last = time.Time{}
		watching.mu.Unlock()
		get(http.MethodGet, path)
		if !watchedAt(time.Now()) {
			t.Errorf("%s is somebody watching", path)
		}
	}
}
