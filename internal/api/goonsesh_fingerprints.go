package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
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

// Footage fingerprints for goonsesh (2026-11-07, internal/goonsesh/fingerprint.go): while goonsesh
// wants them (the member's switch on goonsesh.com's computer page, as the heartbeat says), every
// video not sent yet is hashed here — one at a time, ffmpeg at low priority — and only the hashes
// go to goonsesh. It runs after each pipeline run and every few minutes, so a switch turned on is
// noticed without a scan.
//
// With the hashes go a video's source links (the link a metadata database, a metadata file or the
// member gave it): goonsesh sees clips, the library knows whole files, and a link that names a scene
// goonsesh has confirmed tells every clip of that footage where it is from. Only for videos goonsesh
// has the fingerprint of, sent when they change, in batches; nothing else of the library — no names,
// no file names — travels. What was reported is kept in goonsesh-links.json, {scene id: digest}.
//
// What was sent is kept in goonsesh-fingerprints.json beside the settings, {scene id: file key}, so a
// restart sends nothing twice. Switched off, goonsesh deletes what it had: the record is dropped too,
// and switched on again everything goes once more. A new file under a video (its oshash changed) is
// sent again; goonsesh replaces the old hashes.
//
// The hashes themselves are kept too, in goonsesh-fingerprints/ beside the settings, one small file
// per video file (named by its file key, so a renamed or re-imported video finds its own). Hashing a
// library takes days; sending it takes minutes. So a computer that is connected again, or whose
// switch is turned back on, sends what it kept instead of reading every video once more.

const (
	goonseshLinksFile    = "goonsesh-links.json"
	goonseshLinksPerCall = 50 // goonsesh takes up to 200 videos in one report; fewer answer sooner
	// While a library is hashed for the first time — days — what was sent so far is reported in
	// between, not only when the last video is done.
	goonseshLinksEvery    = 10 * time.Minute
	goonseshLinksPerScene = 5
	goonseshLinkMaxLength = 2000
	// What a video says about itself, as goonsesh keeps it (its videotags.clean_meta).
	goonseshMetaTitleLength   = 300
	goonseshMetaShortLength   = 200
	goonseshMetaDetailsLength = 1000
	goonseshMetaPerformers    = 30
	goonseshMetaTags          = 40

	goonseshFingerprintsFile  = "goonsesh-fingerprints.json"
	goonseshFingerprintsKept  = "goonsesh-fingerprints"
	goonseshFingerprintsEvery = 5 * time.Minute
	// A video ffmpeg cannot read is tried again after this, not at every round.
	goonseshFingerprintRetry = 24 * time.Hour
)

type goonseshFingerprinter struct {
	mu      sync.Mutex
	path    string
	sent    map[int]string    // scene id → the file key goonsesh has
	links   map[int]string    // scene id → the digest of the source links goonsesh has
	failed  map[int]time.Time // scene id → when it could not be read
	running bool
	// Ends the round that is running: pausing in the app window stops the ffmpeg reading a video
	// now, not after it (an hour of 4K).
	cancelRound context.CancelFunc
	// The source links: one report at a time, and when the last one was.
	reporting  bool
	reportedAt time.Time
	agent      *goonsesh.Agent
	mgr        *manager.Manager
}

var goonseshFingerprints = &goonseshFingerprinter{sent: map[int]string{}, links: map[int]string{}, failed: map[int]time.Time{}}

// startGoonseshFingerprints reads what was sent and keeps an eye out for work.
func startGoonseshFingerprints(agent *goonsesh.Agent, mgr *manager.Manager) {
	f := goonseshFingerprints
	f.mu.Lock()
	f.agent, f.mgr = agent, mgr
	f.path = filepath.Join(agent.DataDir(), goonseshFingerprintsFile)
	if raw, err := os.ReadFile(f.path); err == nil {
		var saved map[string]string
		if json.Unmarshal(raw, &saved) == nil {
			for id, key := range saved {
				if n, err := strconv.Atoi(id); err == nil {
					f.sent[n] = key
				}
			}
		}
	}
	if raw, err := os.ReadFile(filepath.Join(agent.DataDir(), goonseshLinksFile)); err == nil {
		var saved map[string]string
		if json.Unmarshal(raw, &saved) == nil {
			for id, digest := range saved {
				if n, err := strconv.Atoi(id); err == nil {
					f.links[n] = digest
				}
			}
		}
	}
	f.mu.Unlock()
	go func() {
		time.Sleep(time.Minute) // let startup, the first heartbeat and the first scan settle
		for {
			f.kick()
			time.Sleep(goonseshFingerprintsEvery)
		}
	}()
}

// kick starts a round unless one is running.
func (f *goonseshFingerprinter) kick() {
	if f.isPaused() { // held back in the app window (goonsesh_home.go)
		return
	}
	f.mu.Lock()
	if f.running || f.agent == nil || config.GetInstance().IsNewSystem() {
		f.mu.Unlock()
		return
	}
	if !f.agent.SharesFingerprints() {
		f.forgetLocked()
		f.mu.Unlock()
		return
	}
	f.running = true
	ctx, cancel := context.WithCancel(context.Background())
	f.cancelRound = cancel
	f.mu.Unlock()
	go func() {
		defer func() {
			f.mu.Lock()
			f.running = false
			f.cancelRound = nil
			f.mu.Unlock()
			cancel()
		}()
		f.round(ctx)
	}()
}

// counts: how many videos goonsesh has the fingerprint of; nil while it wants none.
func (f *goonseshFingerprinter) counts(total int) *goonseshDone {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.agent == nil || !f.agent.SharesFingerprints() {
		return nil
	}
	return &goonseshDone{Done: min(len(f.sent), total), Total: total}
}

type goonseshFingerprintJob struct {
	sceneID   int
	key       string
	path      string
	duration  float64
	keyframes bool // hash the file's keyframes (what goonsesh asks for), not its half-second ticks
}

// goonseshKeyframesMark ends the record of a video goonsesh has the KEYFRAMES of. A video whose
// record lacks it was sent as half-second ticks, and is hashed again once goonsesh asks for
// keyframes: quickly, this time.
const goonseshKeyframesMark = "#k"

// record: what is kept of a job that was sent.
func (j goonseshFingerprintJob) record() string {
	if j.keyframes {
		return j.key + goonseshKeyframesMark
	}
	return j.key
}

// round sends what is missing, until there is nothing left or goonsesh wants no more, then the
// source links that changed.
func (f *goonseshFingerprinter) round(ctx context.Context) {
	defer f.reportLinks(ctx)
	jobs, err := f.due(ctx)
	if err != nil {
		logger.Warnf("[goonsesh] footage fingerprints: listing videos: %v", err)
		return
	}
	ffmpeg := f.mgr.FFMpeg.Path()
	// Keyframes are the processor's alone: a second video beside it would only share its cores.
	second := func() bool {
		return !(len(jobs) > 0 && jobs[0].keyframes) && goonsesh.SecondFingerprintLane(ctx, ffmpeg)
	}
	if len(jobs) > 0 {
		what, how := "half-second frames", "one at a time"
		if jobs[0].keyframes {
			what = "keyframes"
		}
		if len(jobs) > 1 && second() {
			how = "two at a time — one on the graphics card, one on the processor"
		}
		logger.Infof("[goonsesh] footage fingerprints: %d videos to go, their %s, %s", len(jobs), what, how)
	}
	goonseshInLanes(jobs, second, func(job goonseshFingerprintJob, softwareOnly bool) bool {
		return f.one(ctx, ffmpeg, job, softwareOnly)
	})
}

// goonseshInLanes hands `jobs` out in order, each to one of two lanes: the first takes any decoder,
// the second only the processor — and only while `second` says there is a graphics card for the
// first (asked before each of its videos). A `do` that answers false ends the round: no lane takes
// another video, and the one the other lane is in the middle of is finished, not thrown away.
func goonseshInLanes[J any](jobs []J, second func() bool, do func(job J, softwareOnly bool) bool) {
	var mu sync.Mutex
	next, stopped := 0, false
	take := func() (J, bool) {
		mu.Lock()
		defer mu.Unlock()
		var none J
		if stopped || next >= len(jobs) {
			return none, false
		}
		next++
		return jobs[next-1], true
	}
	lane := func(softwareOnly bool) {
		for {
			if softwareOnly && !second() {
				return
			}
			job, ok := take()
			if !ok {
				return
			}
			if !do(job, softwareOnly) {
				mu.Lock()
				stopped = true
				mu.Unlock()
				return
			}
		}
	}
	var lanes sync.WaitGroup
	if len(jobs) > 1 {
		lanes.Add(1)
		go func() {
			defer lanes.Done()
			lane(true)
		}()
	}
	lane(false)
	lanes.Wait()
}

// one hashes a video and sends what came of it. False ends the round: goonsesh wants no
// fingerprints any more, or could not be reached.
func (f *goonseshFingerprinter) one(ctx context.Context, ffmpeg string, job goonseshFingerprintJob, softwareOnly bool) bool {
	if f.isPaused() {
		return false
	}
	if !f.agent.SharesFingerprints() {
		f.mu.Lock()
		f.forgetLocked()
		f.mu.Unlock()
		return false
	}
	started := time.Now()
	upload, kept := f.keptHashes(job), true
	frames := 0
	var err error
	if upload == nil {
		kept = false
		upload, frames, err = goonsesh.FingerprintVideoOn(ctx, ffmpeg, job.path, job.duration, softwareOnly, job.keyframes)
	}
	if err != nil {
		if ctx.Err() != nil {
			return false
		}
		if !errors.Is(err, goonsesh.ErrNoFootage) {
			logger.Warnf("[goonsesh] footage fingerprint of scene %d: %v", job.sceneID, err)
		}
		f.mu.Lock()
		f.failed[job.sceneID] = time.Now()
		f.mu.Unlock()
		return true
	}
	if !kept {
		f.keepHashes(job, upload) // before it is sent: a send that fails costs no second reading
	}
	status, err := f.agent.SendFingerprint(ctx, job.sceneID, job.key, upload)
	if err != nil {
		logger.Warnf("[goonsesh] footage fingerprint of scene %d not sent, next round: %v", job.sceneID, err)
		return false
	}
	switch status {
	case "stored", "known":
		lane := "any decoder"
		if softwareOnly {
			lane = "processor"
		}
		if kept {
			lane = "hashed before, only sent"
		}
		logger.Debugf("[goonsesh] footage fingerprint of scene %d: %s (%d frames, %s, %s)", job.sceneID, status, frames,
			time.Since(started).Round(time.Second), lane)
		f.mu.Lock()
		f.sent[job.sceneID] = job.record()
		f.saveLocked()
		f.mu.Unlock()
		f.reportLinksInBetween(ctx)
		return true
	default: // off, unpaired
		f.mu.Lock()
		f.forgetLocked()
		f.mu.Unlock()
		return false
	}
}

// keptPath: where a job's hashes are kept. The file key is hex (an oshash or MD5); anything else
// has no place and is simply hashed again.
func (f *goonseshFingerprinter) keptPath(job goonseshFingerprintJob) string {
	if f.path == "" || job.key == "" {
		return ""
	}
	for _, c := range job.key {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return ""
		}
	}
	name := job.key + ".ticks"
	if job.keyframes {
		name = job.key + ".keyframes"
	}
	return filepath.Join(filepath.Dir(f.path), goonseshFingerprintsKept, name)
}

// keptHashes: the upload this computer made of the job's file before, nil when it has none.
func (f *goonseshFingerprinter) keptHashes(job goonseshFingerprintJob) []byte {
	path := f.keptPath(job)
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil || !goonsesh.IsFingerprintUpload(raw) {
		return nil
	}
	return raw
}

// keepHashes keeps a job's upload for the next time goonsesh asks for it.
func (f *goonseshFingerprinter) keepHashes(job goonseshFingerprintJob, upload []byte) {
	path := f.keptPath(job)
	if path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	if err := os.WriteFile(path+".tmp", upload, 0o600); err != nil {
		return
	}
	_ = os.Rename(path+".tmp", path)
}

// due: the videos with a file whose fingerprint goonsesh does not have, oldest first.
func (f *goonseshFingerprinter) due(ctx context.Context) ([]goonseshFingerprintJob, error) {
	repo := f.mgr.Repository
	algorithm := config.GetInstance().GetVideoFileNamingAlgorithm()
	f.mu.Lock()
	sent := make(map[int]string, len(f.sent))
	for id, key := range f.sent {
		sent[id] = key
	}
	failed := make(map[int]time.Time, len(f.failed))
	for id, at := range f.failed {
		failed[id] = at
	}
	f.mu.Unlock()
	keyframes := f.agent.FingerprintKeyframes()
	var jobs []goonseshFingerprintJob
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
				if at, ok := failed[scene.ID]; ok && time.Since(at) < goonseshFingerprintRetry {
					continue
				}
				if err := scene.LoadPrimaryFile(ctx, repo.File); err != nil {
					continue
				}
				file := scene.Files.Primary()
				key := scene.GetHash(algorithm)
				// Its keyframes are enough whatever goonsesh asks for; its ticks only until it asks
				// for keyframes.
				if file == nil || key == "" || sent[scene.ID] == key+goonseshKeyframesMark || (!keyframes && sent[scene.ID] == key) {
					continue
				}
				jobs = append(jobs, goonseshFingerprintJob{sceneID: scene.ID, key: key, path: file.Path, duration: file.Duration,
					keyframes: keyframes})
			}
		}
		return nil
	})
	return jobs, err
}

// forgetLocked drops the record of what was sent: goonsesh no longer has it (f.mu held). The hashes
// this computer kept stay (keptHashes): they are what makes sending them again quick.
func (f *goonseshFingerprinter) forgetLocked() {
	if len(f.links) > 0 {
		f.links = map[int]string{}
		f.saveLinksLocked()
	}
	if len(f.sent) == 0 {
		return
	}
	f.sent = map[int]string{}
	f.saveLocked()
}

// goonseshSourceLinks is what a video's links are reported as: http(s), the first few, in order.
func goonseshSourceLinks(urls []string) []string {
	out := []string{}
	for _, link := range urls {
		link = strings.TrimSpace(link)
		if len(link) > goonseshLinkMaxLength || !(strings.HasPrefix(link, "https://") || strings.HasPrefix(link, "http://")) {
			continue
		}
		known := false
		for _, kept := range out {
			known = known || kept == link
		}
		if !known {
			out = append(out, link)
		}
		if len(out) == goonseshLinksPerScene {
			break
		}
	}
	return out
}

// goonseshLinksDigest is what was reported of a video, in short: its links and what it says it is.
// A change in either reports it again.
func goonseshLinksDigest(links []string, meta goonsesh.SceneMeta) string {
	said, _ := json.Marshal(meta)
	sum := sha256.Sum256([]byte(strings.Join(links, "\n") + "\n\n" + string(said)))
	return hex.EncodeToString(sum[:8])
}

// goonseshCut keeps a text within `limit` characters, spaces tidied.
func goonseshCut(text string, limit int) string {
	text = strings.TrimSpace(text)
	if runes := []rune(text); len(runes) > limit {
		return strings.TrimSpace(string(runes[:limit]))
	}
	return text
}

// goonseshMetaNames keeps the first `limit` names, none twice.
// goonseshParentStudio is a studio's parent in Stash (the network over a series), nil without one.
// goonsesh gives a video of a series both studios, so the video says both.
func goonseshParentStudio(ctx context.Context, repo models.Repository, studio *models.Studio) *models.Studio {
	if studio == nil || studio.ParentID == nil || *studio.ParentID == studio.ID {
		return nil
	}
	parent, err := repo.Studio.Find(ctx, *studio.ParentID)
	if err != nil {
		return nil
	}
	return parent
}

func goonseshMetaNames(names []string, limit int) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, name := range names {
		name = goonseshCut(strings.Join(strings.Fields(name), " "), goonseshMetaShortLength)
		if name == "" || seen[strings.ToLower(name)] {
			continue
		}
		seen[strings.ToLower(name)] = true
		out = append(out, name)
		if len(out) == limit {
			break
		}
	}
	return out
}

// goonseshSceneMeta is what a video says it is: what its owner filled in, and nothing of the file,
// of ratings, of what was watched or of what the member favourited or saved.
func goonseshSceneMeta(ctx context.Context, repo models.Repository, scene *models.Scene) goonsesh.SceneMeta {
	meta := goonsesh.SceneMeta{
		Title:    goonseshCut(strings.Join(strings.Fields(scene.Title), " "), goonseshMetaTitleLength),
		Code:     goonseshCut(strings.Join(strings.Fields(scene.Code), " "), goonseshMetaShortLength),
		Director: goonseshCut(strings.Join(strings.Fields(scene.Director), " "), goonseshMetaShortLength),
		Details:  goonseshCut(scene.Details, goonseshMetaDetailsLength),
	}
	if scene.Date != nil {
		meta.Date = scene.Date.String()
	}
	if scene.StudioID != nil {
		if studio, err := repo.Studio.Find(ctx, *scene.StudioID); err == nil && studio != nil {
			names := []string{studio.Name}
			if parent := goonseshParentStudio(ctx, repo, studio); parent != nil {
				names = append(names, parent.Name)
			}
			meta.Studios = goonseshMetaNames(names, 2)
		}
	}
	if err := scene.LoadPerformerIDs(ctx, repo.Scene); err == nil && len(scene.PerformerIDs.List()) > 0 {
		if performers, err := repo.Performer.FindMany(ctx, scene.PerformerIDs.List()); err == nil {
			names := make([]string, 0, len(performers))
			for _, performer := range performers {
				names = append(names, performer.Name)
			}
			meta.Performers = goonseshMetaNames(names, goonseshMetaPerformers)
		}
	}
	if err := scene.LoadTagIDs(ctx, repo.Scene); err == nil && len(scene.TagIDs.List()) > 0 {
		if tags, err := repo.Tag.FindMany(ctx, scene.TagIDs.List()); err == nil {
			names := make([]string, 0, len(tags))
			for _, tag := range tags {
				// The library's own marks (Favorite, Saved) say what the member likes, not what
				// the footage is: they never leave this computer.
				if strings.HasPrefix(tag.Name, goonseshTagPrefix) {
					continue
				}
				names = append(names, tag.Name)
			}
			meta.Tags = goonseshMetaNames(names, goonseshMetaTags)
		}
	}
	if len(meta.Studios) == 0 {
		meta.Studios = nil
	}
	if len(meta.Performers) == 0 {
		meta.Performers = nil
	}
	if len(meta.Tags) == 0 {
		meta.Tags = nil
	}
	return meta
}

// linksDue: the videos goonsesh has the fingerprint of that it does not know as they are now — their
// source links and what they say they are. A video that never said anything is not reported for
// saying nothing.
func (f *goonseshFingerprinter) linksDue(ctx context.Context) ([]goonsesh.SceneLinks, map[int]string, error) {
	f.mu.Lock()
	sent := make([]int, 0, len(f.sent))
	for id := range f.sent {
		sent = append(sent, id)
	}
	reported := make(map[int]string, len(f.links))
	for id, digest := range f.links {
		reported[id] = digest
	}
	f.mu.Unlock()
	sort.Ints(sent)
	repo := f.mgr.Repository
	var due []goonsesh.SceneLinks
	digests := map[int]string{}
	err := txn.WithReadTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
		for start := 0; start < len(sent); start += 500 {
			scenes, err := repo.Scene.FindByIDs(ctx, sent[start:min(start+500, len(sent))])
			if err != nil {
				return err
			}
			for _, scene := range scenes {
				if scene == nil || scene.LoadURLs(ctx, repo.Scene) != nil {
					continue
				}
				links := goonseshSourceLinks(scene.URLs.List())
				meta := goonseshSceneMeta(ctx, repo, scene)
				digest := goonseshLinksDigest(links, meta)
				if before, known := reported[scene.ID]; (known && before == digest) || (!known && len(links) == 0 && meta.Empty()) {
					continue
				}
				due = append(due, goonsesh.SceneLinks{SceneID: scene.ID, URLs: links, Meta: meta})
				digests[scene.ID] = digest
			}
		}
		return nil
	})
	return due, digests, err
}

// reportLinksInBetween reports during a long round, when the last report is a while ago.
func (f *goonseshFingerprinter) reportLinksInBetween(ctx context.Context) {
	f.mu.Lock()
	due := !f.reporting && time.Since(f.reportedAt) > goonseshLinksEvery
	f.mu.Unlock()
	if due {
		go f.reportLinks(ctx)
	}
}

// reportLinks tells goonsesh the source links that changed, a batch at a time.
func (f *goonseshFingerprinter) reportLinks(ctx context.Context) {
	if f.agent == nil || !f.agent.SharesFingerprints() || f.isPaused() {
		return
	}
	f.mu.Lock()
	if f.reporting {
		f.mu.Unlock()
		return
	}
	f.reporting = true
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.reporting, f.reportedAt = false, time.Now()
		f.mu.Unlock()
	}()
	due, digests, err := f.linksDue(ctx)
	if err != nil {
		logger.Warnf("[goonsesh] source links: %v", err)
		return
	}
	for start := 0; start < len(due); start += goonseshLinksPerCall {
		batch := due[start:min(start+goonseshLinksPerCall, len(due))]
		status, results, err := f.agent.SendLinks(ctx, batch)
		if err != nil {
			logger.Warnf("[goonsesh] source links not sent, next round: %v", err)
			return
		}
		if status != "ok" { // off, unpaired
			return
		}
		f.mu.Lock()
		for _, links := range batch {
			// no-row: goonsesh has no fingerprint of it (yet) — reported again next round.
			if word := results[strconv.Itoa(links.SceneID)]; word == "stored" || word == "same" {
				f.links[links.SceneID] = digests[links.SceneID]
			}
		}
		f.saveLinksLocked()
		f.mu.Unlock()
	}
}

func (f *goonseshFingerprinter) saveLinksLocked() {
	if f.path == "" {
		return
	}
	saved := make(map[string]string, len(f.links))
	for id, digest := range f.links {
		saved[strconv.Itoa(id)] = digest
	}
	raw, err := json.Marshal(saved)
	if err != nil {
		return
	}
	path := filepath.Join(filepath.Dir(f.path), goonseshLinksFile)
	if err := os.WriteFile(path+".tmp", raw, 0o600); err != nil {
		logger.Warnf("[goonsesh] source links: %v", err)
		return
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		logger.Warnf("[goonsesh] source links: %v", err)
	}
}

func (f *goonseshFingerprinter) saveLocked() {
	if f.path == "" {
		return
	}
	saved := make(map[string]string, len(f.sent))
	for id, key := range f.sent {
		saved[strconv.Itoa(id)] = key
	}
	raw, err := json.Marshal(saved)
	if err != nil {
		return
	}
	if err := os.WriteFile(f.path+".tmp", raw, 0o600); err != nil {
		logger.Warnf("[goonsesh] footage fingerprints: %v", err)
		return
	}
	if err := os.Rename(f.path+".tmp", f.path); err != nil {
		logger.Warnf("[goonsesh] footage fingerprints: %v", err)
	}
}
