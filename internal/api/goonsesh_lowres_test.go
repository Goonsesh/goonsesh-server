package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stashapp/stash/internal/manager"
	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/pkg/models"
)

// lowResForTest: a maker over a folder of its own, with the library and ffmpeg replaced, and the
// switch on. The made copies are small files that say which video they are of.
func lowResForTest(t *testing.T, jobs *[]goonseshLowResJob) (*goonseshLowResMaker, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), goonseshLowResFolder)
	m := newGoonseshLowRes()
	m.mgr = &manager.Manager{}
	m.dir = func() string { return dir }
	m.list = func(context.Context) ([]goonseshLowResJob, error) { return *jobs, nil }
	m.make = func(_ context.Context, job goonseshLowResJob, dst string) error {
		return os.WriteFile(dst, []byte("copy of "+job.path), 0o644)
	}
	m.free = func(string) int64 { return 100 << 30 }
	m.busy = func() bool { return false }
	b := goonseshBoard
	b.mu.Lock()
	savedOn, savedSettings := b.lowRes, b.settings
	b.lowRes, b.settings = true, ""
	b.mu.Unlock()
	savedMaker := goonseshLowRes
	goonseshLowRes = m
	t.Cleanup(func() {
		b.mu.Lock()
		b.lowRes, b.settings = savedOn, savedSettings
		b.mu.Unlock()
		goonseshLowRes = savedMaker
	})
	return m, dir
}

func lowResFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// A round makes the copy of every video that wants one, and nothing a second time.
func TestARoundMakesTheMissingCopies(t *testing.T) {
	jobs := []goonseshLowResJob{{hash: "aaa", path: "/v/a.mp4", width: 1920, height: 1080}, {hash: "bbb", path: "/v/b.mp4", width: 3840, height: 2160}}
	m, dir := lowResForTest(t, &jobs)
	made := 0
	inner := m.make
	m.make = func(ctx context.Context, job goonseshLowResJob, dst string) error {
		made++
		return inner(ctx, job, dst)
	}
	m.round(context.Background())
	if !m.has("aaa") || !m.has("bbb") || made != 2 {
		t.Fatalf("after the first round: %v, %d made", lowResFiles(t, dir), made)
	}
	if m.pathOf("aaa") != filepath.Join(dir, "aaa.mp4") {
		t.Errorf("the copy lies at %q", m.pathOf("aaa"))
	}
	m.round(context.Background())
	if made != 2 {
		t.Errorf("a second round made %d more", made-2)
	}
	status := m.status()
	if status["done"] != 2 || status["total"] != 2 || status["bytes"].(int64) == 0 {
		t.Errorf("status: %v", status)
	}
}

// A video that left the library (removed, its folder taken out, its file changed) loses its copy;
// a half-written one from a stop goes too. A restart finds the finished ones again.
func TestCopiesOfVideosThatAreGoneAreDeleted(t *testing.T) {
	jobs := []goonseshLowResJob{{hash: "aaa", path: "/v/a.mp4"}, {hash: "bbb", path: "/v/b.mp4"}}
	m, dir := lowResForTest(t, &jobs)
	m.round(context.Background())
	if err := os.WriteFile(filepath.Join(dir, "ccc.mp4.part"), []byte("half"), 0o644); err != nil {
		t.Fatal(err)
	}

	jobs = jobs[:1]
	again := newGoonseshLowRes() // a restart: nothing remembered
	again.mgr, again.dir, again.list, again.make, again.free, again.busy = m.mgr, m.dir, m.list, m.make, m.free, m.busy
	again.readDir()
	if !again.has("aaa") || !again.has("bbb") {
		t.Fatalf("a restart finds %v", lowResFiles(t, dir))
	}
	again.round(context.Background())
	if again.has("bbb") || !again.has("aaa") {
		t.Errorf("bbb left the library, aaa did not: %v", lowResFiles(t, dir))
	}
	if names := lowResFiles(t, dir); len(names) != 1 || names[0] != "aaa.mp4" {
		t.Errorf("on the disk: %v", names)
	}
}

// A library that could not be listed deletes nothing.
func TestNothingIsDeletedWhenTheLibraryCantBeRead(t *testing.T) {
	jobs := []goonseshLowResJob{{hash: "aaa", path: "/v/a.mp4"}}
	m, dir := lowResForTest(t, &jobs)
	m.round(context.Background())
	m.list = func(context.Context) ([]goonseshLowResJob, error) { return nil, errors.New("database is locked") }
	m.round(context.Background())
	if !m.has("aaa") || len(lowResFiles(t, dir)) != 1 {
		t.Errorf("after a failed listing: %v", lowResFiles(t, dir))
	}
}

// Switched off, every copy is deleted and none is made; with the drive nearly full none is started;
// a video ffmpeg can't copy is left for a day, the others are still made.
func TestWhenNoCopyIsMade(t *testing.T) {
	jobs := []goonseshLowResJob{{hash: "aaa", path: "/v/a.mp4"}, {hash: "bbb", path: "/v/b.mp4"}}
	m, dir := lowResForTest(t, &jobs)

	m.free = func(string) int64 { return 1 << 30 }
	m.round(context.Background())
	if len(lowResFiles(t, dir)) != 0 || m.status()["full"] != true {
		t.Fatalf("with 1 GB left: %v, %v", lowResFiles(t, dir), m.status())
	}

	m.free = func(string) int64 { return 100 << 30 }
	tried := 0
	inner := m.make
	m.make = func(ctx context.Context, job goonseshLowResJob, dst string) error {
		tried++
		if job.hash == "aaa" {
			return errors.New("invalid data")
		}
		return inner(ctx, job, dst)
	}
	m.round(context.Background())
	m.round(context.Background())
	if m.has("aaa") || !m.has("bbb") || tried != 2 {
		t.Fatalf("one unreadable video: %v, %d tries", lowResFiles(t, dir), tried)
	}

	if err := setGoonseshLowRes(false); err != nil {
		t.Fatal(err)
	}
	if m.has("bbb") {
		t.Error("switched off, a copy is still offered")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("switched off, the copies are still on the disk: %v", lowResFiles(t, dir))
	}
	m.kick()
	m.mu.Lock()
	running := m.running
	m.mu.Unlock()
	if running {
		t.Error("switched off, a round started")
	}
}

// The copy is played with ranges; a video without one is not found, so the page plays the video
// itself.
func TestTheCopyIsServedWithRanges(t *testing.T) {
	jobs := []goonseshLowResJob{{hash: "aaa", path: "/v/a.mp4"}}
	m, _ := lowResForTest(t, &jobs)
	m.round(context.Background())

	ask := func(hash, byteRange string) *httptest.ResponseRecorder {
		scene := &models.Scene{ID: 7}
		if config.GetInstance().GetVideoFileNamingAlgorithm() == models.HashAlgorithmMd5 {
			scene.Checksum = hash
		} else {
			scene.OSHash = hash
		}
		request := httptest.NewRequest(http.MethodGet, "/goonsesh/scene/7/stream720", nil)
		if byteRange != "" {
			request.Header.Set("Range", byteRange)
		}
		request = request.WithContext(context.WithValue(request.Context(), sceneKey, scene))
		answer := httptest.NewRecorder()
		goonseshSceneLowRes(answer, request)
		return answer
	}
	if got := ask("aaa", ""); got.Code != http.StatusOK || got.Body.String() != "copy of /v/a.mp4" || got.Header().Get("Content-Type") != "video/mp4" {
		t.Errorf("the whole copy: %d %q %q", got.Code, got.Body.String(), got.Header().Get("Content-Type"))
	}
	if got := ask("aaa", "bytes=0-3"); got.Code != http.StatusPartialContent || got.Body.String() != "copy" {
		t.Errorf("a range: %d %q", got.Code, got.Body.String())
	}
	if got := ask("zzz", ""); got.Code != http.StatusNotFound {
		t.Errorf("a video without a copy: %d", got.Code)
	}
}
