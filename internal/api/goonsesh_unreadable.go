package api

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stashapp/stash/internal/manager"
	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/pkg/logger"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

// A video ffmpeg cannot read — a download that stopped halfway, a file that got damaged — has no
// fingerprint after the generate step, and Stash tries it again at every run: on a large file on an
// external drive that is minutes of seeking, every half hour, for nothing. So a video that came out
// of a finished generate run without its fingerprint is remembered with the file it was (its hash)
// and left out of the next runs: tried again a day later, then once a week — and at once when the
// file is another (downloaded again), or when the member scans its folder by hand. The computer's
// page lists these videos, so the member knows which file to look at.

const (
	goonseshUnreadableFile  = "goonsesh-unreadable.json"
	goonseshUnreadableFirst = 24 * time.Hour
	goonseshUnreadableLater = 7 * 24 * time.Hour
	goonseshUnreadableShown = 20
)

type goonseshUnreadable struct {
	Key   string `json:"key"`   // the file's hash when it failed
	At    int64  `json:"at"`    // when it last failed (unix seconds)
	Tries int    `json:"tries"` // how often
	Name  string `json:"name"`  // the file's name, for the page
}

type goonseshUnreadableStore struct {
	mu    sync.Mutex
	path  string
	byID  map[int]*goonseshUnreadable
	ready bool
}

var goonseshUnreadables = &goonseshUnreadableStore{byID: map[int]*goonseshUnreadable{}}

// load reads what is remembered, once (m.mu held).
func (s *goonseshUnreadableStore) load() {
	if s.ready {
		return
	}
	s.ready = true
	if s.path == "" {
		s.path = filepath.Join(config.GoonseshDataDir(), goonseshUnreadableFile)
		if dir := config.GetInstance().GetConfigPath(); config.GetInstance().GetConfigFile() != "" && dir != "" {
			s.path = filepath.Join(dir, goonseshUnreadableFile)
		}
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var saved map[string]*goonseshUnreadable
	if json.Unmarshal(raw, &saved) != nil {
		return
	}
	for id, entry := range saved {
		if n, err := strconv.Atoi(id); err == nil && entry != nil {
			s.byID[n] = entry
		}
	}
}

func (s *goonseshUnreadableStore) save() {
	saved := make(map[string]*goonseshUnreadable, len(s.byID))
	for id, entry := range s.byID {
		saved[strconv.Itoa(id)] = entry
	}
	raw, err := json.Marshal(saved)
	if err != nil {
		return
	}
	if err := os.WriteFile(s.path+".tmp", raw, 0o600); err != nil {
		logger.Warnf("[goonsesh] unreadable videos not saved: %v", err)
		return
	}
	_ = os.Rename(s.path+".tmp", s.path)
}

// goonseshUnreadableWait is how long a video is left alone after it failed that many times.
func goonseshUnreadableWait(tries int) time.Duration {
	if tries <= 1 {
		return goonseshUnreadableFirst
	}
	return goonseshUnreadableLater
}

// skip says whether a video is left out of this run: it failed as this very file, not long ago.
func (s *goonseshUnreadableStore) skip(sceneID int, key string, now time.Time) bool {
	entry := s.byID[sceneID]
	if entry == nil || entry.Key != key || key == "" {
		return false
	}
	return now.Sub(time.Unix(entry.At, 0)) < goonseshUnreadableWait(entry.Tries)
}

// note records what a finished run left: failed is every video still without its fingerprint (id →
// file hash and name); tried is what the run was given. A video that was tried and is fine now is
// forgotten.
func (s *goonseshUnreadableStore) note(tried map[int]bool, failed map[int][2]string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	for id := range tried {
		if _, still := failed[id]; !still {
			delete(s.byID, id)
		}
	}
	for id, file := range failed {
		if !tried[id] {
			continue
		}
		entry := s.byID[id]
		if entry == nil || entry.Key != file[0] {
			entry = &goonseshUnreadable{Key: file[0]}
			s.byID[id] = entry
		}
		entry.Tries++
		entry.At, entry.Name = now.Unix(), file[1]
	}
	s.save()
}

// forget drops what is remembered under a folder (the member scans it by hand: try again), or all.
func (s *goonseshUnreadableStore) forgetAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	if len(s.byID) == 0 {
		return
	}
	s.byID = map[int]*goonseshUnreadable{}
	s.save()
}

// list is what the computer's page shows: the videos that cannot be read, newest failure first.
func (s *goonseshUnreadableStore) list() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	type row struct {
		id    int
		entry *goonseshUnreadable
	}
	rows := make([]row, 0, len(s.byID))
	for id, entry := range s.byID {
		rows = append(rows, row{id, entry})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].entry.At > rows[j].entry.At })
	out := []map[string]any{}
	for _, r := range rows {
		if len(out) == goonseshUnreadableShown {
			break
		}
		out = append(out, map[string]any{"sceneId": r.id, "name": r.entry.Name, "at": goonseshTime(time.Unix(r.entry.At, 0)), "tries": r.entry.Tries})
	}
	return out
}

// goonseshSceneFiles answers, for the videos named (nil: all), each one's file hash and name.
func goonseshSceneFiles(ctx context.Context, repo models.Repository, filter *models.SceneFilterType) (map[int][2]string, error) {
	algorithm := config.GetInstance().GetVideoFileNamingAlgorithm()
	out := map[int][2]string{}
	err := txn.WithReadTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
		all := models.PerPageAll
		result, err := repo.Scene.Query(ctx, models.SceneQueryOptions{
			QueryOptions: models.QueryOptions{FindFilter: &models.FindFilterType{PerPage: &all}},
			SceneFilter:  filter,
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
				if scene == nil || scene.LoadPrimaryFile(ctx, repo.File) != nil {
					continue
				}
				file := scene.Files.Primary()
				if file == nil {
					continue
				}
				out[scene.ID] = [2]string{scene.GetHash(algorithm), file.Basename}
			}
		}
		return nil
	})
	return out, err
}

// goonseshGenerate is the pipeline's generate step: covers, previews, the scrubber's sprites and
// fingerprints for every video — except the ones that could not be read lately — and thumbnails
// for the photos.
func goonseshGenerate(ctx context.Context, b *goonseshTaskBoard, mgr *manager.Manager, opts config.ScanMetadataOptions) {
	repo := mgr.Repository
	store := goonseshUnreadables
	videos := manager.GenerateMetadataInput{Covers: opts.ScanGenerateCovers, Previews: opts.ScanGeneratePreviews, Sprites: opts.ScanGenerateSprites, Phashes: opts.ScanGeneratePhashes, ImagePreviews: opts.ScanGenerateImagePreviews}
	photos := manager.GenerateMetadataInput{ImageThumbnails: opts.ScanGenerateThumbnails, ClipPreviews: opts.ScanGenerateClipPreviews, ImagePhashes: opts.ScanGenerateImagePhashes}
	hasVideos := videos.Covers || videos.Previews || videos.Sprites || videos.Phashes || videos.ImagePreviews
	hasPhotos := photos.ImageThumbnails || photos.ImagePhashes || photos.ClipPreviews
	if !hasVideos {
		if hasPhotos {
			b.runStep(mgr, "generate", "Preparing photos", func() (int, error) { return mgr.Generate(ctx, photos) })
		}
		return
	}

	files, err := goonseshSceneFiles(ctx, repo, nil)
	if err != nil {
		logger.Warnf("[goonsesh] generate: listing videos: %v", err)
		files = nil
	}
	now := time.Now()
	tried, ids, skipped := map[int]bool{}, []string{}, []string{}
	store.mu.Lock()
	store.load()
	for id, file := range files {
		if store.skip(id, file[0], now) {
			skipped = append(skipped, file[1])
			continue
		}
		tried[id] = true
		ids = append(ids, strconv.Itoa(id))
	}
	store.mu.Unlock()

	var ok bool
	if len(skipped) == 0 {
		// Nothing to leave out: one run over everything, as Stash does it.
		ok = b.runStep(mgr, "generate", "Preparing videos and photos", func() (int, error) {
			videos.ImageThumbnails, videos.ClipPreviews, videos.ImagePhashes = photos.ImageThumbnails, photos.ClipPreviews, photos.ImagePhashes
			return mgr.Generate(ctx, videos)
		})
	} else {
		sort.Strings(skipped)
		logger.Infof("[goonsesh] generate: leaving out %d video(s) that could not be read lately: %s", len(skipped), strings.Join(skipped[:min(len(skipped), 5)], ", "))
		// Empty IDs mean *every* video to Stash.
		if len(ids) > 0 {
			videos.SceneIDs = ids
			ok = b.runStep(mgr, "generate", "Preparing videos", func() (int, error) { return mgr.Generate(ctx, videos) })
		}
		if hasPhotos {
			b.runStep(mgr, "generate", "Preparing photos", func() (int, error) { return mgr.Generate(ctx, photos) })
		}
	}
	// Only a run that went through says anything: one that was stopped left videos undone, not unreadable.
	if !videos.Phashes || !ok || files == nil {
		return
	}
	missing := "phash"
	failed, err := goonseshSceneFiles(ctx, repo, &models.SceneFilterType{IsMissing: &missing})
	if err != nil {
		return
	}
	store.note(tried, failed, time.Now())
}
