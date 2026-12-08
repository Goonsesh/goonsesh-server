package api

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/stashapp/stash/internal/goonsesh"
	"github.com/stashapp/stash/internal/manager"
	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/pkg/job"
	"github.com/stashapp/stash/pkg/logger"
)

// Where the server keeps its files, and moving them with one button (internal/goonsesh/storage.go).
//
//   GET  /goonsesh/setup/storage        where they are, and the space left there
//   POST /goonsesh/setup/storage/check  {path} at setup: the folder they would go to, and its space
//   POST /goonsesh/setup/storage        {path} after setup: move them there, as a job
//
// The move runs while the server does. Previews and pictures are linked (same drive) or copied
// first; then the database is copied and the server switches to it (sqlite MoveTo); then the
// settings point at the new place; only then is the old place emptied. Anything that fails before
// the switch leaves everything where it was and removes what was copied.

// Room kept free beyond what the move writes: a full drive breaks more than the move.
const goonseshStorageSpare = 2 << 30

var goonseshStorage struct {
	mu      sync.Mutex
	moving  bool
	lastErr string
	movedTo string
}

func goonseshStoragePaths(cfg *config.Config) goonsesh.StoragePaths {
	paths := goonsesh.StoragePaths{
		Database:  cfg.GetDatabasePath(),
		Generated: cfg.GetGeneratedPath(),
		Cache:     cfg.GetCachePath(),
	}
	if cfg.GetBlobsStorage() == config.BlobStorageTypeFilesystem {
		paths.Blobs = cfg.GetBlobsPath()
	}
	return paths
}

// goonseshStorageHome is the folder the window names: where the database is.
func goonseshStorageHome(cfg *config.Config) string {
	if cfg.IsNewSystem() || cfg.GetDatabasePath() == "" {
		return config.GoonseshDataDir()
	}
	return filepath.Dir(cfg.GetDatabasePath())
}

// goonseshStorageState is the window's "storage" in /state.
func goonseshStorageState(cfg *config.Config) map[string]any {
	home := goonseshStorageHome(cfg)
	goonseshStorage.mu.Lock()
	defer goonseshStorage.mu.Unlock()
	return map[string]any{
		"path":   home,
		"free":   goonsesh.FreeBytes(home),
		"moving": goonseshStorage.moving,
		"error":  goonseshStorage.lastErr,
	}
}

func goonseshStorageGet(w http.ResponseWriter, r *http.Request) {
	writeGoonseshJSON(w, http.StatusOK, goonseshStorageState(config.GetInstance()))
}

// goonseshStorageChosen checks a folder the member picked: on this computer, there, and writable.
func goonseshStorageChosen(path string) (string, error) {
	path = filepath.Clean(strings.TrimSpace(path))
	info, err := os.Stat(path)
	if !filepath.IsAbs(path) || err != nil || !info.IsDir() {
		return "", errors.New("This folder can't be used: " + path)
	}
	// The Mac's own disk is also /Volumes/Macintosh HD, a link to "/": keep the plain path.
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	root := goonsesh.StorageRoot(path)
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", errors.New("Goonsesh Server can't write to " + path + ".")
	}
	probe, err := os.CreateTemp(root, ".goonsesh-write-*")
	if err != nil {
		return "", errors.New("Goonsesh Server can't write to " + path + ".")
	}
	probe.Close()
	_ = os.Remove(probe.Name())
	return root, nil
}

// goonseshStorageCheck: at setup, the folder the files would go to and the space there.
func goonseshStorageCheck(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path string `json:"path"`
	}
	if err := readGoonseshBody(r, &in); err != nil {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "Bad request."})
		return
	}
	root, err := goonseshStorageChosen(in.Path)
	if err != nil {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeGoonseshJSON(w, http.StatusOK, map[string]any{"path": root, "free": goonsesh.FreeBytes(root)})
}

// goonseshStorageMove: after setup, move the files to the folder the member picked.
func goonseshStorageMove(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path string `json:"path"`
	}
	if err := readGoonseshBody(r, &in); err != nil {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "Bad request."})
		return
	}
	mgr := manager.GetInstance()
	if job := currentSetupJob(mgr); job != nil {
		writeGoonseshJSON(w, http.StatusConflict, map[string]string{"error": "Wait until this is done, or stop it: " + job.Description})
		return
	}
	cfg := mgr.Config
	// Before goonseshStorageChosen, which makes the folder.
	if folder := goonseshStorageInLibrary(goonsesh.StorageRoot(strings.TrimSpace(in.Path)), cfg); folder != "" {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "That's inside your library folder " + folder + ". Pick a place outside it."})
		return
	}
	root, err := goonseshStorageChosen(in.Path)
	if err != nil {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	move, err := goonsesh.PlanStorageMove(goonseshStoragePaths(cfg), root, goonseshStorageOurs(cfg))
	if err != nil {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	goonseshStorage.mu.Lock()
	if goonseshStorage.moving {
		goonseshStorage.mu.Unlock()
		writeGoonseshJSON(w, http.StatusConflict, map[string]string{"error": "Your files are being moved already."})
		return
	}
	goonseshStorage.moving, goonseshStorage.lastErr = true, ""
	goonseshStorage.mu.Unlock()

	mgr.JobManager.Add(context.Background(), "Moving your files to "+root, job.MakeJobExec(func(ctx context.Context, progress *job.Progress) error {
		err := runGoonseshStorageMove(ctx, mgr, move, progress)
		goonseshStorage.mu.Lock()
		goonseshStorage.moving = false
		if err != nil {
			logger.Errorf("[goonsesh] moving the files to %s: %v", root, err)
			goonseshStorage.lastErr = err.Error()
		} else {
			goonseshStorage.movedTo = root
		}
		goonseshStorage.mu.Unlock()
		return nil
	}))
	writeGoonseshJSON(w, http.StatusOK, map[string]any{"ok": true, "path": root})
}

// goonseshStorageInLibrary: the library folder root would be inside, "" when none. The scan leaves
// the server's folders out anyway (manager.goonseshOwnPaths); this keeps the two apart where the
// member can see it. Both by their real path, as a Mac's own disk is also /Volumes/Macintosh HD.
func goonseshStorageInLibrary(root string, cfg *config.Config) string {
	real := func(path string) string {
		path = filepath.Clean(path)
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			return resolved
		}
		// Not there yet (the folder of ours in the chosen place): its parent's real path.
		if resolved, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
			return filepath.Join(resolved, filepath.Base(path))
		}
		return path
	}
	root = real(root)
	for _, s := range cfg.GetStashPaths() {
		if s != nil && s.Path != "" && goonsesh.Inside(root, real(s.Path)) {
			return s.Path
		}
	}
	return ""
}

// goonseshStorageOurs: the places whose files are the server's own to move — the data folder, and
// the folder an earlier move or the setup put the database in.
func goonseshStorageOurs(cfg *config.Config) []string {
	ours := []string{config.GoonseshDataDir()}
	if db := cfg.GetDatabasePath(); db != "" {
		ours = append(ours, filepath.Dir(db))
	}
	return ours
}

func runGoonseshStorageMove(ctx context.Context, mgr *manager.Manager, move goonsesh.StorageMove, progress *job.Progress) error {
	cfg := mgr.Config
	var dbSize int64
	if move.From.Database != "" {
		if info, err := os.Stat(move.From.Database); err == nil {
			dbSize = info.Size()
		}
	}
	need := goonsesh.CopiedBytes(move, dbSize)
	if free := goonsesh.FreeBytes(move.Root); free >= 0 && free < need+goonseshStorageSpare {
		return errors.New("Not enough space there: your files need " + goonsesh.HumanBytes(need+goonseshStorageSpare) +
			", the drive has " + goonsesh.HumanBytes(free) + " free.")
	}

	// What this move made, removed again if it does not finish.
	var made []string
	undo := func() {
		for _, path := range made {
			_ = os.RemoveAll(path)
		}
	}
	var done int64
	report := func(bytes int64) bool {
		if need > 0 {
			progress.SetPercent(float64(done+bytes) / float64(need))
		}
		return ctx.Err() == nil
	}
	for _, pair := range [][2]string{{move.From.Generated, move.To.Generated}, {move.From.Blobs, move.To.Blobs}} {
		if pair[0] == "" {
			continue
		}
		if _, err := os.Stat(pair[1]); err != nil {
			made = append(made, pair[1])
		}
		if err := goonsesh.CopyTree(pair[0], pair[1], report); err != nil {
			undo()
			return err
		}
		if !goonsesh.SameVolume(pair[0], pair[1]) {
			done += goonsesh.TreeSize(pair[0])
		}
	}

	// The database: copied, and the server goes on with the copy.
	if move.From.Database != "" {
		progress.SetPercent(-1)
		if err := mgr.Database.MoveTo(ctx, move.To.Database); err != nil {
			undo()
			return err
		}
	}

	if move.To.Cache != "" {
		_ = os.MkdirAll(move.To.Cache, 0o755)
	}
	set := func(key, value string) {
		if value != "" {
			cfg.SetString(key, value)
		}
	}
	set(config.Database, move.To.Database)
	set(config.Generated, move.To.Generated)
	set(config.Cache, move.To.Cache)
	set(config.BlobsPath, move.To.Blobs)
	if err := cfg.Write(); err != nil {
		// The settings would still name the old place at the next start: back to it.
		set(config.Database, move.From.Database)
		set(config.Generated, move.From.Generated)
		set(config.Cache, move.From.Cache)
		set(config.BlobsPath, move.From.Blobs)
		if move.From.Database != "" {
			// The old file is behind by what was written since the switch: the copy goes back.
			for _, suffix := range []string{"", "-wal", "-shm"} {
				_ = os.Remove(move.From.Database + suffix)
			}
			if backErr := mgr.Database.MoveTo(context.Background(), move.From.Database); backErr != nil {
				logger.Errorf("[goonsesh] the database stays at %s: %v", move.To.Database, backErr)
				return errors.New("Couldn't save the new place: " + err.Error())
			}
			removeGoonseshOld(move.To.Database)
		}
		undo()
		return errors.New("Couldn't save the new place: " + err.Error())
	}
	mgr.RefreshConfig()
	mgr.SetBlobStoreOptions()
	if move.From.Cache != "" {
		mgr.RefreshStreamManager()
	}
	logger.Infof("[goonsesh] files moved to %s", move.Root)

	// What was made at the old place while the copy ran comes along; then the old place is emptied.
	for _, pair := range [][2]string{{move.From.Generated, move.To.Generated}, {move.From.Blobs, move.To.Blobs}} {
		if pair[0] != "" {
			if err := goonsesh.CopyTree(pair[0], pair[1], nil); err != nil {
				logger.Warnf("[goonsesh] after the move, %s: %v — left where it was", pair[0], err)
				pair[0] = ""
			}
		}
		if pair[0] != "" {
			removeGoonseshOld(pair[0])
		}
	}
	if move.From.Cache != "" {
		removeGoonseshOld(move.From.Cache)
	}
	if move.From.Database != "" {
		for _, suffix := range []string{"", "-wal", "-shm"} {
			removeGoonseshOld(move.From.Database + suffix)
		}
	}
	progress.SetPercent(1)
	return nil
}

// removeGoonseshOld deletes what the move left at the old place. A file another part of the server
// still has open (Windows refuses to delete those) is tried again for a while.
func removeGoonseshOld(path string) {
	if os.RemoveAll(path) == nil {
		return
	}
	go func() {
		for i := 0; i < 20; i++ {
			time.Sleep(3 * time.Second)
			if os.RemoveAll(path) == nil {
				return
			}
		}
		logger.Warnf("[goonsesh] could not delete %s after the move", path)
	}()
}

// goonseshStorageCheckBeforeSetup: the check makes the folder, so only while nothing is set up
// (afterwards, the move is the window's alone).
func goonseshStorageCheckBeforeSetup(w http.ResponseWriter, r *http.Request) {
	if !config.GetInstance().IsNewSystem() {
		writeGoonseshJSON(w, http.StatusConflict, map[string]string{"error": "This server is already set up."})
		return
	}
	goonseshStorageCheck(w, r)
}

// The library's folder keeps a copy of the library's settings, so it can be set up again as it is
// (goonsesh.WriteLibraryFile).
func init() {
	config.AfterWrite = func(data []byte, dir string) {
		if err := goonsesh.WriteLibraryFile(data, dir); err != nil {
			logger.Warnf("[goonsesh] keeping the library's settings in its folder: %v", err)
		}
	}
}
