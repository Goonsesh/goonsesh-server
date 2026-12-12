package api

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/stashapp/stash/internal/goonsesh"
	"github.com/stashapp/stash/internal/manager"
	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/pkg/logger"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

// Smaller copies for the Gooncave (internal/goonsesh/lowres.go has why): with the member's switch
// on (off unless they switch it on: the copies take a good deal of disk space), every video bigger
// than 720p gets one 720p copy, made ahead of time in the background, one video after another.
// Making them while the videos play would cost more than playing the originals does.
//
//   - The copies lie in this server's generated files, named by the video's file hash, never beside
//     the member's own files.
//   - A video that left the library (removed, its folder taken out, its file changed) loses its
//     copy at the next round. Switching off deletes them all, at once.
//   - While the library's own work runs (scan, generate), no new copy is started.
//   - GET /goonsesh/scene/{id}/stream720 plays a copy; a scene's card says "lowRes" when it has one.

const (
	goonseshLowResFolder = "goonsesh-720p"
	goonseshLowResEvery  = 10 * time.Minute
	// A video ffmpeg could not copy is tried again after this, not at every round.
	goonseshLowResRetry = 24 * time.Hour
	// No copy is started with less than this left on the drive.
	goonseshLowResSpare = 5 << 30
)

// goonseshLowResJob is a video that should have a copy.
type goonseshLowResJob struct {
	hash          string
	path          string
	width, height int
}

type goonseshLowResMaker struct {
	mu      sync.Mutex
	mgr     *manager.Manager
	have    map[string]int64     // file hash → the copy's size
	failed  map[string]time.Time // file hash → when it could not be copied
	wanted  int                  // videos that should have one, at the last round
	running bool
	cancel  context.CancelFunc
	full    bool // the drive had no room at the last look

	// What a test replaces: where the copies lie, the videos that want one, how one is made, how
	// much room is left, and whether the library's own work runs.
	dir  func() string
	list func(ctx context.Context) ([]goonseshLowResJob, error)
	make func(ctx context.Context, job goonseshLowResJob, dst string) error
	free func(dir string) int64
	busy func() bool
}

var goonseshLowRes = newGoonseshLowRes()

func newGoonseshLowRes() *goonseshLowResMaker {
	m := &goonseshLowResMaker{have: map[string]int64{}, failed: map[string]time.Time{}}
	m.dir = func() string {
		generated := config.GetInstance().GetGeneratedPath()
		if generated == "" {
			return ""
		}
		return filepath.Join(generated, goonseshLowResFolder)
	}
	m.list = m.listScenes
	m.make = func(ctx context.Context, job goonseshLowResJob, dst string) error {
		return goonsesh.MakeLowRes(ctx, m.mgr.FFMpeg.Path(), job.path, dst, job.width, job.height)
	}
	m.free = goonsesh.FreeBytes
	m.busy = func() bool {
		goonseshBoard.mu.Lock()
		defer goonseshBoard.mu.Unlock()
		return goonseshBoard.running
	}
	return m
}

// startGoonseshLowRes reads the copies that are there and keeps an eye out for work.
func startGoonseshLowRes(mgr *manager.Manager) {
	m := goonseshLowRes
	m.mu.Lock()
	m.mgr = mgr
	m.mu.Unlock()
	if goonseshBoard.lowResOn() {
		m.readDir()
	}
	go func() {
		time.Sleep(2 * time.Minute) // after startup and the first scan's start
		for {
			m.kick()
			time.Sleep(goonseshLowResEvery)
		}
	}()
}

// lowResOn: the member switched the copies on.
func (b *goonseshTaskBoard) lowResOn() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.lowRes
}

// setGoonseshLowRes switches the copies and keeps the choice. Off, the one being made is dropped
// and all of them are deleted; on, the first round starts.
func setGoonseshLowRes(on bool) error {
	b := goonseshBoard
	b.mu.Lock()
	b.lowRes = on
	err := b.saveSettings()
	b.mu.Unlock()
	if err != nil {
		return err
	}
	if on {
		goonseshLowRes.kick()
		return nil
	}
	goonseshLowRes.clear()
	return nil
}

func goonseshLowResName(hash string) string { return hash + ".mp4" }

// has: this video's copy is there to be played.
func (m *goonseshLowResMaker) has(hash string) bool {
	if hash == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.have[hash]
	return ok
}

// pathOf is the copy's file, "" when there is none.
func (m *goonseshLowResMaker) pathOf(hash string) string {
	dir := m.dir()
	if dir == "" || !m.has(hash) {
		return ""
	}
	return filepath.Join(dir, goonseshLowResName(hash))
}

// status is what the window shows beside the switch.
func (m *goonseshLowResMaker) status() map[string]any {
	on := goonseshBoard.lowResOn()
	m.mu.Lock()
	defer m.mu.Unlock()
	var size int64
	for _, n := range m.have {
		size += n
	}
	return map[string]any{
		"on": on, "done": len(m.have), "total": max(m.wanted, len(m.have)), "bytes": size,
		"size": goonsesh.HumanBytes(size), "working": m.running, "full": m.full,
	}
}

// readDir takes the copies on the disk as what there is (and clears away halves a stop left).
func (m *goonseshLowResMaker) readDir() {
	dir := m.dir()
	have := map[string]int64{}
	if dir != "" {
		entries, _ := os.ReadDir(dir)
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasSuffix(name, ".part") {
				_ = os.Remove(filepath.Join(dir, name))
				continue
			}
			if info, err := entry.Info(); err == nil && !entry.IsDir() && strings.HasSuffix(name, ".mp4") && info.Size() > 0 {
				have[strings.TrimSuffix(name, ".mp4")] = info.Size()
			}
		}
	}
	m.mu.Lock()
	m.have = have
	m.mu.Unlock()
}

// clear stops the round and deletes every copy: the switch is off.
func (m *goonseshLowResMaker) clear() {
	m.mu.Lock()
	if m.cancel != nil {
		m.cancel()
	}
	m.have, m.failed, m.wanted, m.full = map[string]int64{}, map[string]time.Time{}, 0, false
	m.mu.Unlock()
	if dir := m.dir(); dir != "" {
		if err := os.RemoveAll(dir); err != nil {
			logger.Warnf("[goonsesh] smaller copies: deleting them: %v", err)
		}
	}
}

// kick starts a round unless one is running.
func (m *goonseshLowResMaker) kick() {
	if !goonseshBoard.lowResOn() || config.GetInstance().IsNewSystem() {
		return
	}
	m.mu.Lock()
	if m.running || m.mgr == nil {
		m.mu.Unlock()
		return
	}
	m.running = true
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	m.mu.Unlock()
	go func() {
		defer func() {
			m.mu.Lock()
			m.running, m.cancel = false, nil
			m.mu.Unlock()
			cancel()
		}()
		m.round(ctx)
	}()
}

// listScenes: every video of the library that is bigger than its copy would be, largest file last.
func (m *goonseshLowResMaker) listScenes(ctx context.Context) ([]goonseshLowResJob, error) {
	repo := m.mgr.Repository
	algorithm := config.GetInstance().GetVideoFileNamingAlgorithm()
	var jobs []goonseshLowResJob
	err := txn.WithReadTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
		all := models.PerPageAll
		result, err := repo.Scene.Query(ctx, models.SceneQueryOptions{
			QueryOptions: models.QueryOptions{FindFilter: &models.FindFilterType{PerPage: &all}},
		})
		if err != nil {
			return err
		}
		for start := 0; start < len(result.IDs); start += 500 {
			scenes, err := repo.Scene.FindByIDs(ctx, result.IDs[start:min(start+500, len(result.IDs))])
			if err != nil {
				return err
			}
			for _, scene := range scenes {
				if err := scene.LoadPrimaryFile(ctx, repo.File); err != nil {
					return err
				}
				file := scene.Files.Primary()
				hash := scene.GetHash(algorithm)
				if file == nil || hash == "" || !goonsesh.LowResWanted(file.Width, file.Height) {
					continue
				}
				jobs = append(jobs, goonseshLowResJob{hash: hash, path: file.Path, width: file.Width, height: file.Height})
			}
		}
		return nil
	})
	return jobs, err
}

// round: the copies of videos that are gone are deleted, then the missing ones are made, one after
// another, until none is left, the switch goes off or the drive is full.
func (m *goonseshLowResMaker) round(ctx context.Context) {
	dir := m.dir()
	if dir == "" {
		return
	}
	jobs, err := m.list(ctx)
	if err != nil {
		// Nothing is deleted on a list that could not be read.
		logger.Warnf("[goonsesh] smaller copies: listing videos: %v", err)
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		logger.Warnf("[goonsesh] smaller copies: %v", err)
		return
	}
	m.readDir()
	wanted := make(map[string]bool, len(jobs))
	for _, job := range jobs {
		wanted[job.hash] = true
	}
	m.mu.Lock()
	var gone []string
	for hash := range m.have {
		if !wanted[hash] {
			gone = append(gone, hash)
			delete(m.have, hash)
		}
	}
	m.wanted = len(wanted)
	var due []goonseshLowResJob
	seen := map[string]bool{}
	for _, job := range jobs {
		_, there := m.have[job.hash]
		at, failed := m.failed[job.hash]
		if there || seen[job.hash] || (failed && time.Since(at) < goonseshLowResRetry) {
			continue
		}
		seen[job.hash] = true
		due = append(due, job)
	}
	m.mu.Unlock()
	for _, hash := range gone {
		_ = os.Remove(filepath.Join(dir, goonseshLowResName(hash)))
	}
	if len(gone) > 0 {
		logger.Infof("[goonsesh] smaller copies: %d deleted, their videos left the library", len(gone))
	}
	if len(due) == 0 {
		return
	}
	sort.SliceStable(due, func(a, b int) bool { return due[a].path < due[b].path })
	logger.Infof("[goonsesh] smaller copies: %d videos to go", len(due))
	for _, job := range due {
		// The library's own work first: it is what the member waits for.
		for m.busy() {
			select {
			case <-ctx.Done():
				return
			case <-time.After(15 * time.Second):
			}
		}
		if ctx.Err() != nil || !goonseshBoard.lowResOn() {
			return
		}
		if free := m.free(dir); free >= 0 && free < goonseshLowResSpare {
			m.mu.Lock()
			m.full = true
			m.mu.Unlock()
			logger.Warnf("[goonsesh] smaller copies: only %s left on the drive, waiting", goonsesh.HumanBytes(free))
			return
		}
		m.mu.Lock()
		m.full = false
		m.mu.Unlock()
		dst := filepath.Join(dir, goonseshLowResName(job.hash))
		err := m.make(ctx, job, dst)
		if ctx.Err() != nil {
			_ = os.Remove(dst)
			return
		}
		if err != nil {
			logger.Warnf("[goonsesh] smaller copies: %s: %v", filepath.Base(job.path), err)
			m.mu.Lock()
			m.failed[job.hash] = time.Now()
			m.mu.Unlock()
			continue
		}
		info, err := os.Stat(dst)
		if err != nil || info.Size() == 0 {
			continue
		}
		m.mu.Lock()
		// Switched off while this one was written: clear() ran before the file was there.
		if !goonseshBoard.lowResOn() {
			m.mu.Unlock()
			_ = os.Remove(dst)
			return
		}
		m.have[job.hash] = info.Size()
		m.mu.Unlock()
	}
}

// goonseshSceneLowRes: GET /goonsesh/scene/{id}/stream720 — the video's smaller copy, with ranges.
// Not found while it has none: the page plays the video itself then.
func goonseshSceneLowRes(w http.ResponseWriter, r *http.Request) {
	scene := goonseshSceneFromRequest(r)
	if scene == nil {
		http.NotFound(w, r)
		return
	}
	path := goonseshLowRes.pathOf(scene.GetHash(config.GetInstance().GetVideoFileNamingAlgorithm()))
	if path == "" || !goonseshFileExists(path) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	http.ServeFile(w, r, path)
}
