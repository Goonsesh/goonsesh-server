package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stashapp/stash/internal/goonsesh"
	"github.com/stashapp/stash/internal/manager"
	"github.com/stashapp/stash/pkg/hash/imagephash"
	"github.com/stashapp/stash/pkg/logger"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

// Which photos of the library are posted on goonsesh (2026-12-09, goonsesh's photoposted.py).
//
// goonsesh keeps the hashes of its public photo posts in a list of small shards. While the member
// shares fingerprints with goonsesh, this computer fetches the shards that changed (a few hundred KB
// the first time, little after), compares every photo's hash with them HERE, and so:
//
//   - each photo of a gallery says which post shows it ("posted" on the gallery's pictures), and the
//     gallery's pictures can leave the posted ones out (posted=no);
//   - a photo found for the first time is reported with its gallery's performers and studio, which
//     goonsesh offers on the post (never sets). Nothing else of the library travels, and goonsesh
//     keeps none of its hashes.
//
// The hash is the one Stash keeps of an image (its phash fingerprint, goimagehash); a photo that has
// none yet is hashed here first, a batch a round, as Stash's own "generate image phashes" task does.
// What is known is kept in goonsesh-posted-photos.json beside the settings.

const (
	goonseshPostedFile  = "goonsesh-posted-photos.json"
	goonseshPostedEvery = 10 * time.Minute
	// Photos hashed in one round (a few milliseconds each, the file read from disk).
	goonseshPostedHashBatch = 2000
	goonseshPostedPerReport = 50
	goonseshPostedNames     = 12
	// A photo that could not be hashed is tried again after this.
	goonseshPostedRetry = 24 * time.Hour
)

// goonseshPostedRef is the post a photo is in, as the pages read it.
type goonseshPostedRef struct {
	PostID string `json:"postId"`
	Index  int    `json:"index"`
}

type goonseshPostedState struct {
	Shards   map[string]goonsesh.PostedShard `json:"shards"`
	Near     int                             `json:"near"`
	Found    map[string]goonseshPostedFound  `json:"found"`    // image id → the post
	Reported map[string]string               `json:"reported"` // image id → what was reported of it
}

type goonseshPostedFound struct {
	PostID string `json:"postId"`
	Index  int    `json:"index"`
	Hash   string `json:"hash"` // the photo's own hash, as reported
}

type goonseshPostedPhotos struct {
	mu      sync.Mutex
	path    string
	state   goonseshPostedState
	failed  map[int]time.Time // file id → when it could not be hashed
	running bool
	// How far the photos' hashes are, for this app's window: counted once a round (a count over
	// every picture), the round's own hashes added as they are made. Nil while goonsesh sends no
	// list (the feature is off for the member, or it cannot be reached).
	progress *goonseshDone
	agent    *goonsesh.Agent
	mgr      *manager.Manager
}

var goonseshPosted = &goonseshPostedPhotos{failed: map[int]time.Time{}}

func startGoonseshPostedPhotos(agent *goonsesh.Agent, mgr *manager.Manager) {
	p := goonseshPosted
	p.mu.Lock()
	p.agent, p.mgr = agent, mgr
	p.path = filepath.Join(agent.DataDir(), goonseshPostedFile)
	if raw, err := os.ReadFile(p.path); err == nil {
		_ = json.Unmarshal(raw, &p.state)
	}
	p.mu.Unlock()
	go func() {
		time.Sleep(2 * time.Minute) // after startup, the first heartbeat and the fingerprints' first look
		for {
			p.kick()
			time.Sleep(goonseshPostedEvery)
		}
	}()
}

// of is the post a picture is in, or nil.
func (p *goonseshPostedPhotos) of(imageID int) *goonseshPostedRef {
	p.mu.Lock()
	defer p.mu.Unlock()
	found, ok := p.state.Found[strconv.Itoa(imageID)]
	if !ok {
		return nil
	}
	return &goonseshPostedRef{PostID: found.PostID, Index: found.Index}
}

// foundImageIDs are the pictures a public post on goonsesh shows, for the albums' "Found on goonsesh".
func (p *goonseshPostedPhotos) foundImageIDs() []int {
	p.mu.Lock()
	defer p.mu.Unlock()
	ids := make([]int, 0, len(p.state.Found))
	for key := range p.state.Found {
		if id, err := strconv.Atoi(key); err == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

// isPosted says, for the gallery filter, whether a picture is posted.
func (p *goonseshPostedPhotos) isPosted(imageID int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.state.Found[strconv.Itoa(imageID)]
	return ok
}

func (p *goonseshPostedPhotos) kick() {
	p.mu.Lock()
	if p.running || p.agent == nil || p.mgr == nil {
		p.mu.Unlock()
		return
	}
	p.running = true
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.running = false
		p.mu.Unlock()
	}()
	// The computer's own "Share tags" switch decides, not the account: no picture is hashed or
	// compared on a computer where it is off.
	if !p.agent.SharesFingerprints() || goonseshFingerprints.isPaused() {
		return
	}
	ctx := context.Background()
	// The list first: without it (offline, or a goonsesh that has no list yet) nothing is hashed.
	if err := p.refresh(ctx); err != nil {
		logger.Warnf("[goonsesh] posted photos: %v", err)
		p.mu.Lock()
		p.progress = nil
		p.mu.Unlock()
		return
	}
	p.countHashed(ctx)
	p.hashMissing(ctx)
	if err := p.match(ctx); err != nil {
		logger.Warnf("[goonsesh] posted photos: %v", err)
		return
	}
	p.report(ctx)
}

// refresh fetches the shards that changed. False when goonsesh says the feature is off here.
func (p *goonseshPostedPhotos) refresh(ctx context.Context) error {
	p.mu.Lock()
	known := map[string]int{}
	for id, shard := range p.state.Shards {
		known[id] = shard.Rev
	}
	p.mu.Unlock()
	list, err := p.agent.PostedPhotos(ctx, known)
	if err != nil {
		return err
	}
	if list.Status != "ok" {
		return fmt.Errorf("goonsesh says %q", list.Status)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state.Shards == nil {
		p.state.Shards = map[string]goonsesh.PostedShard{}
	}
	for id, shard := range list.Shards {
		p.state.Shards[id] = shard
	}
	still := map[string]bool{}
	for _, id := range list.IDs {
		still[id] = true
	}
	for id := range p.state.Shards {
		if !still[id] {
			delete(p.state.Shards, id)
		}
	}
	p.state.Near = list.Near
	return nil
}

// goonseshImagePhashes is every picture's hash Stash keeps: image id → hash.
func goonseshImagePhashes(ctx context.Context, repo models.Repository) (map[int]uint64, error) {
	out := map[int]uint64{}
	db := manager.GetInstance().Database
	err := txn.WithReadTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
		_, rows, err := db.QuerySQL(ctx, "SELECT images_files.image_id, files_fingerprints.fingerprint FROM images_files "+
			"JOIN files_fingerprints ON files_fingerprints.file_id = images_files.file_id AND files_fingerprints.type = 'phash' "+
			"WHERE images_files.`primary` = 1", nil)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if len(row) != 2 {
				continue
			}
			id, ok1 := row[0].(int64)
			value, ok2 := row[1].(int64)
			if ok1 && ok2 {
				out[int(id)] = uint64(value)
			}
		}
		return nil
	})
	return out, err
}

// hashMissing gives the pictures that have no hash yet theirs, a batch a round.
// countHashed counts the pictures and those with a hash (progress).
func (p *goonseshPostedPhotos) countHashed(ctx context.Context) {
	db := manager.GetInstance().Database
	var total, done int64
	err := txn.WithReadTxn(ctx, p.mgr.Repository.TxnManager, func(ctx context.Context) error {
		_, rows, err := db.QuerySQL(ctx, "SELECT COUNT(*), COUNT(files_fingerprints.file_id) FROM images_files "+
			"LEFT JOIN files_fingerprints ON files_fingerprints.file_id = images_files.file_id AND files_fingerprints.type = 'phash' "+
			"WHERE images_files.`primary` = 1", nil)
		if err != nil || len(rows) == 0 || len(rows[0]) < 2 {
			return err
		}
		total, _ = rows[0][0].(int64)
		done, _ = rows[0][1].(int64)
		return nil
	})
	if err != nil {
		logger.Debugf("[goonsesh] posted photos: count: %v", err)
		return
	}
	p.mu.Lock()
	p.progress = &goonseshDone{Done: int(min(done, total)), Total: int(total)}
	p.mu.Unlock()
}

// counts is how far the photos' hashes are; nil while they are not wanted here.
func (p *goonseshPostedPhotos) counts() *goonseshDone {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.progress == nil || p.agent == nil || !p.agent.SharesFingerprints() {
		return nil
	}
	copied := *p.progress
	return &copied
}

func (p *goonseshPostedPhotos) hashMissing(ctx context.Context) {
	repo := p.mgr.Repository
	db := manager.GetInstance().Database
	var fileIDs []int
	_ = txn.WithReadTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
		_, rows, err := db.QuerySQL(ctx, "SELECT images_files.file_id FROM images_files "+
			"JOIN image_files ON image_files.file_id = images_files.file_id "+
			"WHERE images_files.`primary` = 1 AND NOT EXISTS (SELECT 1 FROM files_fingerprints "+
			"WHERE files_fingerprints.file_id = images_files.file_id AND files_fingerprints.type = 'phash') "+
			"LIMIT "+strconv.Itoa(goonseshPostedHashBatch*2), nil)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if id, ok := row[0].(int64); ok {
				fileIDs = append(fileIDs, int(id))
			}
		}
		return nil
	})
	done := 0
	for _, fileID := range fileIDs {
		if done >= goonseshPostedHashBatch || !p.agent.SharesFingerprints() || goonseshFingerprints.isPaused() {
			return
		}
		p.mu.Lock()
		when, failed := p.failed[fileID]
		p.mu.Unlock()
		if failed && time.Since(when) < goonseshPostedRetry {
			continue
		}
		done++
		err := goonseshHashImageFile(ctx, repo, fileID)
		if err == nil {
			p.mu.Lock()
			if p.progress != nil {
				p.progress.Done = min(p.progress.Done+1, p.progress.Total)
			}
			p.mu.Unlock()
		}
		if err != nil {
			logger.Debugf("[goonsesh] posted photos: file %d: %v", fileID, err)
			p.mu.Lock()
			p.failed[fileID] = time.Now()
			p.mu.Unlock()
		}
	}
}

// goonseshHashImageFile is Stash's GenerateImagePhashTask for one file.
func goonseshHashImageFile(ctx context.Context, repo models.Repository, fileID int) error {
	var file *models.ImageFile
	if err := txn.WithReadTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
		files, err := repo.File.Find(ctx, models.FileID(fileID))
		if err != nil {
			return err
		}
		if len(files) == 1 {
			file, _ = files[0].(*models.ImageFile)
		}
		return nil
	}); err != nil {
		return err
	}
	if file == nil {
		return fmt.Errorf("not an image")
	}
	value, err := imagephash.Generate(manager.GetInstance().FFMpeg, file)
	if err != nil {
		return err
	}
	return txn.WithTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
		file.Fingerprints = file.Fingerprints.AppendUnique(models.Fingerprint{Type: models.FingerprintTypePhash, Fingerprint: int64(*value)})
		return repo.File.Update(ctx, file)
	})
}

// match compares every picture with the list.
func (p *goonseshPostedPhotos) match(ctx context.Context) error {
	hashes, err := goonseshImagePhashes(ctx, p.mgr.Repository)
	if err != nil {
		return err
	}
	p.mu.Lock()
	var entries []goonsesh.PostedEntry
	for _, shard := range p.state.Shards {
		for _, text := range shard.Entries {
			if entry, ok := goonsesh.ParsePostedEntry(text); ok {
				entries = append(entries, entry)
			}
		}
	}
	near := p.state.Near
	p.mu.Unlock()
	matcher := goonsesh.NewPostedMatcher(entries, near)
	found := map[string]goonseshPostedFound{}
	if matcher.Len() > 0 {
		for imageID, value := range hashes {
			if entry, _, ok := matcher.Find(value); ok {
				found[strconv.Itoa(imageID)] = goonseshPostedFound{PostID: entry.PostID, Index: entry.Index,
					Hash: fmt.Sprintf("%016x", value)}
			}
		}
	}
	p.mu.Lock()
	p.state.Found = found
	p.saveLocked()
	p.mu.Unlock()
	return nil
}

// goonseshPhotoNames is who is in a picture and whose it is: its own and its galleries' performers
// and studio, as the library has them.
func goonseshPhotoNames(ctx context.Context, repo models.Repository, imageID int) map[string][]string {
	names := map[string][]string{}
	add := func(kind, name string) {
		name = strings.TrimSpace(name)
		if name == "" || len(names[kind]) >= goonseshPostedNames {
			return
		}
		for _, have := range names[kind] {
			if strings.EqualFold(have, name) {
				return
			}
		}
		names[kind] = append(names[kind], name)
	}
	_ = txn.WithReadTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
		if performers, err := repo.Performer.FindByImageID(ctx, imageID); err == nil {
			for _, performer := range performers {
				add("performer", performer.Name)
			}
		}
		img, err := repo.Image.Find(ctx, imageID)
		if err == nil && img != nil && img.StudioID != nil {
			if studio, err := repo.Studio.Find(ctx, *img.StudioID); err == nil && studio != nil {
				add("studio", studio.Name)
			}
		}
		galleries, err := repo.Gallery.FindByImageID(ctx, imageID)
		if err != nil {
			return nil
		}
		for _, gallery := range galleries {
			if performers, err := repo.Performer.FindByGalleryID(ctx, gallery.ID); err == nil {
				for _, performer := range performers {
					add("performer", performer.Name)
				}
			}
			if gallery.StudioID != nil {
				if studio, err := repo.Studio.Find(ctx, *gallery.StudioID); err == nil && studio != nil {
					add("studio", studio.Name)
					// A series' photos are its network's too (goonseshParentStudio).
					if parent := goonseshParentStudio(ctx, repo, studio); parent != nil {
						add("studio", parent.Name)
					}
				}
			}
		}
		return nil
	})
	return names
}

// report tells goonsesh the photos found that it was not told of as they are now.
func (p *goonseshPostedPhotos) report(ctx context.Context) {
	p.mu.Lock()
	ids := make([]string, 0, len(p.state.Found))
	for id := range p.state.Found {
		ids = append(ids, id)
	}
	p.mu.Unlock()
	sort.Strings(ids)
	var batch []goonsesh.PhotoMatch
	digests := map[string]string{}
	flush := func() bool {
		if len(batch) == 0 {
			return true
		}
		status, err := p.agent.SendPhotoMatches(ctx, batch)
		if err != nil || status != "ok" {
			if err != nil {
				logger.Warnf("[goonsesh] posted photos not reported, next round: %v", err)
			}
			return false
		}
		p.mu.Lock()
		if p.state.Reported == nil {
			p.state.Reported = map[string]string{}
		}
		for id, digest := range digests {
			p.state.Reported[id] = digest
		}
		p.saveLocked()
		p.mu.Unlock()
		batch, digests = nil, map[string]string{}
		return true
	}
	for _, id := range ids {
		p.mu.Lock()
		found, ok := p.state.Found[id]
		before := p.state.Reported[id]
		p.mu.Unlock()
		imageID, err := strconv.Atoi(id)
		if !ok || err != nil {
			continue
		}
		names := goonseshPhotoNames(ctx, p.mgr.Repository, imageID)
		raw, _ := json.Marshal([]any{found.PostID, found.Index, names})
		sum := sha256.Sum256(raw)
		digest := hex.EncodeToString(sum[:8])
		if digest == before || (len(names) == 0 && before == "") {
			continue
		}
		batch = append(batch, goonsesh.PhotoMatch{Hash: found.Hash, PostID: found.PostID, Index: found.Index, Names: names})
		digests[id] = digest
		if len(batch) >= goonseshPostedPerReport && !flush() {
			return
		}
	}
	flush()
}

func (p *goonseshPostedPhotos) saveLocked() {
	if p.path == "" {
		return
	}
	raw, err := json.Marshal(p.state)
	if err != nil {
		return
	}
	if err := os.WriteFile(p.path+".tmp", raw, 0o600); err != nil {
		logger.Warnf("[goonsesh] posted photos: %v", err)
		return
	}
	if err := os.Rename(p.path+".tmp", p.path); err != nil {
		logger.Warnf("[goonsesh] posted photos: %v", err)
	}
}
