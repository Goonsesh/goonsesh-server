package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stashapp/stash/internal/goonsesh"
	"github.com/stashapp/stash/internal/manager"
	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/internal/manager/task"
	"github.com/stashapp/stash/pkg/ffmpeg"
	"github.com/stashapp/stash/pkg/job"
	"github.com/stashapp/stash/pkg/logger"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

// What keeps the library current by itself, and what goonsesh.com's "Your computer" page shows of it
// (the saved Stash settings take precedence over automatic generation defaults):
//
//   - ONE pipeline: scan the library folders → generate what is missing (covers, the hover's video
//     previews, the scrubber's sprites, phash fingerprints; gallery thumbnails) → clean the files that
//     are gone. At startup once setup is done, then every 30 minutes (GOONSESH_SCAN_EVERY_MINUTES,
//     0 = never), and on the page's "Look for new videos" (POST /goonsesh/api/tasks/scan). The
//     member can switch the automatic runs off (POST /goonsesh/api/settings {"autoScan": false},
//     kept in goonsesh-settings.json): then it scans only when asked.
//   - "Send to Goonsesh Cloud" (POST /goonsesh/api/scene/{id}/push): a scene's file uploaded to the
//     member's private cloud library with the cloud's signed upload (internal/goonsesh/tuspush.go).
//
// The steps run as Stash jobs; this board is what /tasks and /status read: the steps and pushes of
// now, and the last finished ones.

const (
	goonseshScanEveryDefault = 30 * time.Minute
	goonseshFinishedKept     = 20
	goonseshGeneratedMaxAge  = 2 * time.Minute
)

type goonseshTask struct {
	ID          string  `json:"id"`
	Kind        string  `json:"kind"` // scan | metadata | generate | lookup | covers | clean | push
	Status      string  `json:"status"`
	Progress    float64 `json:"progress"`
	Description string  `json:"description"`
	SceneID     int     `json:"sceneId,omitempty"`
	StartedAt   string  `json:"startedAt,omitempty"`
	FinishedAt  string  `json:"finishedAt,omitempty"`
	stashJob    int     // the Stash job behind a pipeline step; 0 for a push
	finishedAt  time.Time
}

type goonseshGenerated struct {
	Covers       goonseshDone `json:"covers"`
	Previews     goonseshDone `json:"previews"`
	Sprites      goonseshDone `json:"sprites"`
	Fingerprints goonseshDone `json:"fingerprints"`
	// What goonsesh has of the videos' footage (goonsesh_fingerprints.go); absent while it wants none.
	GoonseshFingerprints *goonseshDone `json:"goonseshFingerprints,omitempty"`
}

type goonseshDone struct {
	Done  int `json:"done"`
	Total int `json:"total"`
}

type goonseshTaskBoard struct {
	mu       sync.Mutex
	tasks    []*goonseshTask
	seq      int
	running  bool       // the pipeline
	queued   [][]string // folder scans asked for while it ran (nil entry: the whole library)
	lastScan time.Time
	nextScan time.Time
	every    time.Duration
	autoScan bool // the member's switch: off = only when asked
	// Covers from photo sets (goonsesh_covers.go), the member's switch: off, a
	// video keeps the cover it has.
	autoCovers bool
	// The albums under a video got its names once (goonseshAlbumNamesCatchUp), kept with the switches.
	albumNamesShared bool
	// GoonseshTV, the member's switch (goonsesh_tv_release.go): on unless switched off.
	tv bool
	// GoonseshTV streamed to the devices on the home network (goonsesh_tv_stream.go): off unless
	// the member switches it on; and the channel it plays ("" is "everything").
	tvStream        bool
	tvStreamChannel string
	// Smaller copies of the videos for the Gooncave (goonsesh_lowres.go): off unless the member
	// switches them on.
	lowRes   bool
	settings string // where the switches are kept
	pushing  map[int]bool
	// Library folders whose clean-up waits for the member: too many of their files are gone at once.
	held []goonseshHeldFolder

	generated   *goonseshGenerated
	generatedAt time.Time
	counting    bool

	// Stopped by the member (the app window's Stop): the run ends at once, nothing queued runs, and
	// "Scan now" or the next automatic scan starts again.
	stopping  bool
	cancel    context.CancelFunc
	stoppedAt time.Time

	// The library is being set up again (goonsesh_setup_again.go): no run starts meanwhile.
	paused bool
	// A library was just brought over and its first look for new files is not done: the window then
	// says that everything is here already, instead of a bare "scanning".
	broughtOver bool
}

var goonseshBoard = &goonseshTaskBoard{
	every: goonseshScanEvery(os.Getenv("GOONSESH_SCAN_EVERY_MINUTES")), autoScan: true, autoCovers: true, tv: true, pushing: map[int]bool{},
}

const goonseshSettingsFile = "goonsesh-settings.json"

type goonseshSettings struct {
	AutoScan         *bool  `json:"autoScan,omitempty"`
	AutoCovers       *bool  `json:"autoCovers,omitempty"`
	AlbumNamesShared bool   `json:"albumNamesShared,omitempty"`
	TV               *bool  `json:"tv,omitempty"`
	TVStream         bool   `json:"tvStream,omitempty"`
	TVStreamChannel  string `json:"tvStreamChannel,omitempty"`
	LowRes           bool   `json:"lowRes,omitempty"`
}

// loadGoonseshSettings reads the member's switches from the data folder (automatic scans on when
// nothing was ever chosen).
func loadGoonseshSettings(dir string) {
	b := goonseshBoard
	b.mu.Lock()
	defer b.mu.Unlock()
	b.settings = filepath.Join(dir, goonseshSettingsFile)
	var saved goonseshSettings
	if raw, err := os.ReadFile(b.settings); err == nil && json.Unmarshal(raw, &saved) == nil {
		if saved.AutoScan != nil {
			b.autoScan = *saved.AutoScan
		}
		if saved.AutoCovers != nil {
			b.autoCovers = *saved.AutoCovers
		}
		b.albumNamesShared = saved.AlbumNamesShared
		if saved.TV != nil {
			b.tv = *saved.TV
		}
		b.tvStream = saved.TVStream
		b.tvStreamChannel = saved.TVStreamChannel
		b.lowRes = saved.LowRes
	}
}

// saveSettings keeps the switches (b.mu held).
func (b *goonseshTaskBoard) saveSettings() error {
	if b.settings == "" {
		return nil
	}
	scan, covers, tv := b.autoScan, b.autoCovers, b.tv
	raw, err := json.Marshal(goonseshSettings{AutoScan: &scan, AutoCovers: &covers, AlbumNamesShared: b.albumNamesShared, TV: &tv, TVStream: b.tvStream, TVStreamChannel: b.tvStreamChannel, LowRes: b.lowRes})
	if err != nil {
		return err
	}
	if err := os.WriteFile(b.settings+".tmp", raw, 0o600); err != nil {
		return err
	}
	return os.Rename(b.settings+".tmp", b.settings)
}

// albumNamesDone: the one-time catch-up of the albums' names ran.
func (b *goonseshTaskBoard) albumNamesDone() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.albumNamesShared
}

func (b *goonseshTaskBoard) setAlbumNamesDone() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.albumNamesShared = true
	if err := b.saveSettings(); err != nil {
		logger.Warnf("goonsesh: keeping the settings: %v", err)
	}
}

// tvEnabled: GoonseshTV is on.
func (b *goonseshTaskBoard) tvEnabled() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.tv
}

// setTV switches GoonseshTV and keeps the choice. Its channels stay either way.
func (b *goonseshTaskBoard) setTV(on bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tv = on
	return b.saveSettings()
}

// tvStreamEnabled: GoonseshTV is streamed to the home network (and GoonseshTV is on).
func (b *goonseshTaskBoard) tvStreamEnabled() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.tv && b.tvStream
}

// setTVStream switches the stream on the home network and keeps the choice.
func (b *goonseshTaskBoard) setTVStream(on bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tvStream = on
	return b.saveSettings()
}

// tvStreamChannelID is the channel the stream on the home network plays.
func (b *goonseshTaskBoard) tvStreamChannelID() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.tvStreamChannel == "" {
		return goonseshTvAllID
	}
	return b.tvStreamChannel
}

func (b *goonseshTaskBoard) setTVStreamChannel(id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tvStreamChannel = id
	return b.saveSettings()
}

// coversFromPhotos: a video with a photo set gets its cover from it.
func (b *goonseshTaskBoard) coversFromPhotos() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.autoCovers
}

// setAutoCovers switches covers from photo sets and keeps the choice. Covers taken already stay.
func (b *goonseshTaskBoard) setAutoCovers(on bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.autoCovers = on
	return b.saveSettings()
}

// autoScanning: the runs come by themselves (b.mu held).
func (b *goonseshTaskBoard) autoScanning() bool {
	return b.autoScan && b.every > 0
}

// setAutoScan switches the automatic runs and keeps the choice. On again, an overdue run comes at
// the scheduler's next look; off, none is due.
func (b *goonseshTaskBoard) setAutoScan(on bool) error {
	b.mu.Lock()
	b.autoScan = on
	switch {
	case !b.autoScanning():
		b.nextScan = time.Time{}
	case b.lastScan.IsZero():
		b.nextScan = time.Now()
	default:
		b.nextScan = b.lastScan.Add(b.every)
	}
	err := b.saveSettings()
	b.mu.Unlock()
	return err
}

// goonseshScanEvery reads GOONSESH_SCAN_EVERY_MINUTES: 30 when unset or unreadable, 0 = never.
func goonseshScanEvery(raw string) time.Duration {
	if raw == "" {
		return goonseshScanEveryDefault
	}
	minutes, err := strconv.Atoi(raw)
	if err != nil || minutes < 0 {
		return goonseshScanEveryDefault
	}
	return time.Duration(minutes) * time.Minute
}

func goonseshTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}

func (b *goonseshTaskBoard) add(kind, description string, sceneID int) *goonseshTask {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seq++
	task := &goonseshTask{
		ID: fmt.Sprintf("%s-%d", kind, b.seq), Kind: kind, Status: "running", Description: description,
		SceneID: sceneID, StartedAt: goonseshTime(time.Now()),
	}
	b.tasks = append(b.tasks, task)
	return task
}

// trim keeps what runs and the last finished ones — by when they finished, so a long push that ends
// after many scans is still there to say "done" (b.mu held).
func (b *goonseshTaskBoard) trim() {
	for {
		finished, oldest := 0, -1
		for i, task := range b.tasks {
			if task.FinishedAt == "" {
				continue
			}
			finished++
			if oldest < 0 || task.finishedAt.Before(b.tasks[oldest].finishedAt) {
				oldest = i
			}
		}
		if finished <= goonseshFinishedKept {
			return
		}
		b.tasks = append(b.tasks[:oldest], b.tasks[oldest+1:]...)
	}
}

func (b *goonseshTaskBoard) attach(task *goonseshTask, stashJob int) {
	b.mu.Lock()
	task.stashJob = stashJob
	b.mu.Unlock()
}

func (b *goonseshTaskBoard) progress(task *goonseshTask, progress float64) {
	b.mu.Lock()
	task.Progress = progress
	b.mu.Unlock()
}

func (b *goonseshTaskBoard) finish(task *goonseshTask, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	task.finishedAt = time.Now()
	task.Status, task.FinishedAt = "failed", goonseshTime(task.finishedAt)
	if ok {
		task.Status, task.Progress = "done", 1
	}
	b.trim()
}

// goonseshJobStatus is a Stash job's state in the board's words.
func goonseshJobStatus(status job.Status) string {
	switch status {
	case job.StatusReady:
		return "queued"
	case job.StatusRunning, job.StatusStopping:
		return "running"
	case job.StatusFinished:
		return "done"
	}
	return "failed"
}

// snapshot is the board as /tasks shows it, each pipeline step's state read off its Stash job.
func (b *goonseshTaskBoard) snapshot(mgr *manager.Manager) []goonseshTask {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]goonseshTask, 0, len(b.tasks))
	for _, task := range b.tasks {
		view := *task
		if view.FinishedAt == "" && view.stashJob != 0 && mgr != nil {
			if j := mgr.JobManager.GetJob(view.stashJob); j != nil {
				view.Status = goonseshJobStatus(j.Status)
				view.Progress = max(0, min(1, j.Progress))
			}
		}
		out = append(out, view)
	}
	return out
}

// current is what the board is doing now, or nil.
func (b *goonseshTaskBoard) current(mgr *manager.Manager) *goonseshTask {
	for _, task := range b.snapshot(mgr) {
		if task.Status == "running" {
			return &task
		}
	}
	return nil
}

// startPipeline runs the pipeline once in the background — for the given folders, or the whole
// library without any. While it runs, the request waits its turn (false: it was queued).
func (b *goonseshTaskBoard) startPipeline(mgr *manager.Manager, paths ...string) bool {
	b.mu.Lock()
	if b.paused {
		b.mu.Unlock()
		return false
	}
	if b.running {
		b.queue(paths)
		b.mu.Unlock()
		return false
	}
	b.running = true
	b.stopping = false
	b.stoppedAt = time.Time{}
	ctx, cancel := context.WithCancel(context.Background())
	b.cancel = cancel
	b.mu.Unlock()
	go b.runPipeline(ctx, mgr, paths)
	return true
}

// stop ends the run that is going on: the Stash job of the step it is in is cancelled, the steps
// after it are not started, and what was queued is dropped. False when nothing ran.
func (b *goonseshTaskBoard) stop(mgr *manager.Manager) bool {
	b.mu.Lock()
	running := b.running
	if running {
		b.stopping = true
		b.queued = nil
		b.stoppedAt = time.Now()
		if b.cancel != nil {
			b.cancel()
		}
	}
	b.mu.Unlock()
	if running {
		// Every job of Stash's queue: the step running now and any it queued (a scan queues its
		// generate tasks as jobs of their own).
		mgr.JobManager.CancelAll()
		logger.Infof("[goonsesh] the library's work was stopped in the app window")
	}
	return running
}

func (b *goonseshTaskBoard) isStopping() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.stopping
}

// pauseForSetup holds every run back while the library is set up again.
func (b *goonseshTaskBoard) pauseForSetup(paused bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.paused = paused
}

func (b *goonseshTaskBoard) isPaused() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.paused
}

// setBroughtOver: see broughtOver.
func (b *goonseshTaskBoard) setBroughtOver(on bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.broughtOver = on
}

// queue keeps a request for after the current run, once (b.mu held).
func (b *goonseshTaskBoard) queue(paths []string) {
	key := strings.Join(paths, "\x00")
	for _, queued := range b.queued {
		if strings.Join(queued, "\x00") == key {
			return
		}
	}
	b.queued = append(b.queued, paths)
}

// runOwnStep is a step of the server's own (not a Stash job), with its progress on the board.
func (b *goonseshTaskBoard) runOwnStep(kind, description string, run func(progress func(float64)) bool) bool {
	if b.isStopping() {
		return false
	}
	task := b.add(kind, description, 0)
	ok := run(func(p float64) { b.progress(task, p) })
	b.finish(task, ok)
	return ok
}

func (b *goonseshTaskBoard) runStep(mgr *manager.Manager, kind, description string, start func() (int, error)) bool {
	if b.isStopping() {
		return false
	}
	task := b.add(kind, description, 0)
	id, err := start()
	if err != nil {
		logger.Warnf("[goonsesh] %s: %v", kind, err)
		b.finish(task, false)
		return false
	}
	b.attach(task, id)
	ok := waitForJob(mgr, id)
	b.finish(task, ok)
	return ok
}

func (b *goonseshTaskBoard) runPipeline(ctx context.Context, mgr *manager.Manager, paths []string) {
	for {
		b.runPipelineOnce(ctx, mgr, paths)
		b.mu.Lock()
		if len(b.queued) == 0 || b.stopping {
			b.running, b.stopping, b.queued = false, false, nil
			if b.cancel != nil {
				b.cancel()
				b.cancel = nil
			}
			b.mu.Unlock()
			return
		}
		paths, b.queued = b.queued[0], b.queued[1:]
		b.mu.Unlock()
	}
}

// runPipelineOnce: scan (the folders, or everything), fill videos in from metadata files, generate,
// and — on a whole-library run — clean.
func (b *goonseshTaskBoard) runPipelineOnce(ctx context.Context, mgr *manager.Manager, paths []string) {
	whole := len(paths) == 0
	defer func() {
		b.mu.Lock()
		if whole {
			b.lastScan = time.Now()
			if b.autoScanning() {
				b.nextScan = b.lastScan.Add(b.every)
			}
		}
		b.generatedAt = time.Time{} // count again
		b.mu.Unlock()
	}()
	roots := paths
	if whole {
		roots = goonseshCleanRoots(config.GetInstance().GetStashPaths().Paths())
	}
	// The folders' metadata files first: the scan has to know their photo sets.
	var found []goonsesh.Sidecar
	if goonseshImport != nil {
		found = goonseshImport.prepare(roots)
	}
	description := "Looking for new videos"
	if !whole {
		description = "Looking for new videos in " + strings.Join(goonseshFolderNames(paths), ", ")
	}
	scan, generate := mgr.Config.GoonseshScanOptions()
	scanned := b.runStep(mgr, "scan", description, func() (int, error) {
		return mgr.Scan(ctx, manager.ScanMetadataInput{Paths: paths, ScanMetadataOptions: scan})
	})
	b.setBroughtOver(false)
	if !scanned {
		return
	}
	if len(found) > 0 {
		b.runOwnStep("metadata", "Filling in videos from metadata files", func(progress func(float64)) bool {
			goonseshImport.apply(ctx, mgr.Repository, found, progress)
			return true
		})
	}
	// Photo sets no metadata file names: with the video they are named after (goonsesh_photosets.go).
	if goonseshImport != nil {
		b.runOwnStep("photosets", "Putting photo sets with their videos", func(func(float64)) bool {
			goonseshImport.matchPhotoSets(ctx, mgr.Repository)
			return true
		})
	}
	goonseshGenerate(ctx, b, mgr, generate)
	// What the metadata files left open: the member's metadata databases, then the names in the
	// file names (goonsesh_metadata.go). After generate, which makes the fingerprints they are asked by.
	goonseshLookupStep(ctx, b, mgr, false, false)
	// Once: the albums already under a video get its names (after the lookups, which bring names).
	if !b.albumNamesDone() {
		b.runOwnStep("albums", "Giving photo sets their videos' names", func(func(float64)) bool {
			n, err := goonseshAlbumNamesCatchUp(ctx, mgr.Repository)
			if err != nil {
				logger.Warnf("goonsesh: video names onto albums: %v", err)
				return false
			}
			logger.Infof("goonsesh: %d albums got their video's names", n)
			b.setAlbumNamesDone()
			return true
		})
	}
	// Covers from the videos' photo sets, once the scan's own covers are there to tell them from.
	if !generate.ScanGenerateCovers || !b.coversFromPhotos() {
		// Switched off by the member: no video gets a cover from its photos.
	} else if due, err := goonseshCoversDue(ctx, mgr.Repository); err != nil {
		logger.Warnf("goonsesh: covers from photos: %v", err)
	} else if len(due) > 0 {
		b.runOwnStep("covers", "Taking thumbnails from photo sets", func(progress func(float64)) bool {
			goonseshAutoCovers(ctx, mgr.Repository, due, progress)
			return true
		})
	}
	if b.isStopping() {
		return
	}
	// New videos' footage fingerprints for goonsesh, in the background (goonsesh_fingerprints.go).
	defer goonseshFingerprints.kick()
	// And their smaller copies, where the member wants them (goonsesh_lowres.go).
	defer goonseshLowRes.kick()
	if !whole || len(roots) == 0 {
		return
	}
	// A folder that lost a large part of its files at once is not cleaned by itself (see
	// goonseshHoldsClean): the member says whether they are gone for good.
	var clean []string
	var held []goonseshHeldFolder
	for _, root := range roots {
		missing, total := goonseshMissingFiles(ctx, mgr.Repository, root)
		if goonseshHoldsClean(missing, total) {
			held = append(held, goonseshHeldFolder{Path: root, Name: goonseshFolderName(root), Missing: missing, Total: total})
			logger.Warnf("[goonsesh] %d of %d files in %s can't be found — nothing removed, waiting for the member", missing, total, root)
			continue
		}
		clean = append(clean, root)
	}
	b.mu.Lock()
	b.held = held
	b.mu.Unlock()
	if len(clean) == 0 {
		return
	}
	b.runStep(mgr, "clean", "Removing videos whose files are gone", func() (int, error) {
		return mgr.Clean(ctx, manager.CleanMetadataInput{Paths: clean}), nil
	})
}

// goonseshHeldFolder is a library folder with files that can't be found, more than a clean-up
// removes by itself.
type goonseshHeldFolder struct {
	Path    string `json:"path"`
	Name    string `json:"name"`
	Missing int    `json:"missing"`
	Total   int    `json:"total"`
}

// goonseshHoldsClean: a clean-up forgets a video with its tags, ratings and history — right for the
// few files a member deleted, wrong for a subfolder that was moved for an afternoon or a drive that
// came up half. Five or more missing that are a tenth of the folder, or fifty and more, wait.
func goonseshHoldsClean(missing, total int) bool {
	return missing >= 5 && (missing*10 >= total || missing >= 50)
}

// goonseshMissingFiles counts a library folder's files as the library knows them, and how many of
// them are not on the disk.
func goonseshMissingFiles(ctx context.Context, repo models.Repository, root string) (missing, total int) {
	const batch = 1000
	_ = txn.WithReadTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
		for offset := 0; ; offset += batch {
			files, err := repo.File.FindAllInPaths(ctx, []string{root}, false, batch, offset)
			if err != nil || len(files) == 0 {
				return err
			}
			for _, file := range files {
				total++
				if _, err := os.Lstat(file.Base().Path); err != nil && os.IsNotExist(err) {
					missing++
				}
			}
		}
	})
	return missing, total
}

// goonseshCleanNow: POST /goonsesh/api/tasks/clean {"path"} — the member says the files missing
// from this library folder are gone for good: forget them now.
func goonseshCleanNow(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path string `json:"path"`
	}
	if err := readGoonseshBody(r, &in); err != nil {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	root, _ := goonseshLibraryRoot(in.Path)
	if root == nil {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "not a folder of your library"})
		return
	}
	path := filepath.Clean(root.Path)
	if len(goonseshCleanRoots([]string{path})) == 0 {
		writeGoonseshJSON(w, http.StatusConflict, map[string]string{
			"error": "That folder isn't connected right now. Take it out of your library if it is gone for good.",
		})
		return
	}
	b, mgr := goonseshBoard, manager.GetInstance()
	b.mu.Lock()
	kept := b.held[:0:0]
	for _, held := range b.held {
		if held.Path != path {
			kept = append(kept, held)
		}
	}
	b.held = kept
	b.mu.Unlock()
	go b.runStep(mgr, "clean", "Removing videos whose files are gone", func() (int, error) {
		return mgr.Clean(context.Background(), manager.CleanMetadataInput{Paths: []string{path}}), nil
	})
	writeGoonseshJSON(w, http.StatusOK, map[string]bool{"started": true})
}

// goonseshEnsureFFmpeg fetches ffmpeg when this computer has none (Stash's own download, into the
// data folder): without it no video can be read, covered or played, and a scan fails for a reason
// nobody sees. One download at a time; one that failed is tried again, not sooner than
// goonseshFFmpegRetry later.
//
// Before setup there is no config file and so no data folder to put it in — Stash then means the
// folder the program was started in, which for an app opened from the Finder is "/". Nothing is
// fetched until setup has made the folder (afterGoonseshSetup asks again).
const goonseshFFmpegRetry = 10 * time.Minute

var goonseshFFmpegAsked struct {
	sync.Mutex
	running bool
	last    time.Time
}

func goonseshEnsureFFmpeg(mgr *manager.Manager) {
	if mgr.FFMpeg != nil && mgr.FFProbe != nil {
		return
	}
	if mgr.Config.GetConfigFile() == "" {
		return
	}
	goonseshFFmpegAsked.Lock()
	if goonseshFFmpegAsked.running || time.Since(goonseshFFmpegAsked.last) < goonseshFFmpegRetry {
		goonseshFFmpegAsked.Unlock()
		return
	}
	goonseshFFmpegAsked.running, goonseshFFmpegAsked.last = true, time.Now()
	goonseshFFmpegAsked.Unlock()
	done := func() {
		goonseshFFmpegAsked.Lock()
		goonseshFFmpegAsked.running = false
		goonseshFFmpegAsked.Unlock()
	}

	configDir := mgr.Config.GetConfigPathAbs()
	if ffmpeg.FindFFMpeg(configDir) != "" && ffmpeg.FindFFProbe(configDir) != "" {
		mgr.RefreshFFMpeg(context.Background())
		done()
		return
	}
	logger.Warnf("[goonsesh] no ffmpeg on this computer — downloading it into %s", configDir)
	job := &task.DownloadFFmpegJob{
		ConfigDirectory: configDir,
		OnComplete: func(ctx context.Context) {
			mgr.Config.SetString(config.FFMpegPath, "")
			mgr.Config.SetString(config.FFProbePath, "")
			mgr.RefreshFFMpeg(ctx)
			mgr.RefreshStreamManager()
		},
	}
	id := mgr.JobManager.Add(context.Background(), "Getting ffmpeg, which reads your videos…", job)
	go func() {
		waitForJob(mgr, id)
		done()
	}()
}

// goonseshProblems: what keeps the library from working, for the computer's page to say.
func goonseshProblems(mgr *manager.Manager) []string {
	problems := []string{}
	if mgr.FFMpeg == nil || mgr.FFProbe == nil {
		problems = append(problems, "ffmpeg")
	}
	return problems
}

// goonseshCleanRoots are the library folders that may be cleaned: those that exist and hold anything.
// An external drive that is not plugged in looks like a folder whose every file is gone — cleaning it
// would forget the whole collection (Stash's clean does not check), so a folder that is not there, or
// is empty, is left alone.
func goonseshCleanRoots(paths []string) []string {
	var out []string
	for _, path := range paths {
		entries, err := os.ReadDir(path)
		if err != nil || len(entries) == 0 {
			continue
		}
		out = append(out, path)
	}
	return out
}

// startGoonseshScheduler runs the pipeline at startup once setup is done, then every `every`. A
// library that has just been set up was scanned by the setup itself: its first run is a period later.
func startGoonseshScheduler(mgr *manager.Manager) {
	b := goonseshBoard
	if b.every <= 0 {
		// Off: the old start-up chore only — covers for scenes that have none.
		go func() {
			time.Sleep(30 * time.Second)
			if !config.GetInstance().IsNewSystem() {
				generateMissingCovers(context.Background(), mgr)
			}
		}()
		return
	}
	go func() {
		time.Sleep(30 * time.Second) // let startup settle
		wasNew := false
		for {
			goonseshEnsureFFmpeg(mgr)
			if config.GetInstance().IsNewSystem() {
				wasNew = true
				time.Sleep(time.Minute)
				continue
			}
			b.mu.Lock()
			if wasNew {
				wasNew = false
				b.nextScan = time.Now().Add(b.every)
			}
			due := b.autoScanning() && !b.running && !time.Now().Before(b.nextScan)
			if b.autoScanning() && !b.running && b.nextScan.IsZero() {
				due = true
			}
			b.mu.Unlock()
			if due {
				b.startPipeline(mgr)
			}
			time.Sleep(time.Minute)
		}
	}()
}

// goonseshGeneratedCounts: how many scenes have each generated file, at most a couple of minutes old.
// Counting looks at every scene's files on disk, so a stale count is refreshed in the background and
// the last one answered meanwhile (only the very first is counted while the page waits).
func goonseshGeneratedCounts(ctx context.Context, repo models.Repository) *goonseshGenerated {
	b := goonseshBoard
	b.mu.Lock()
	cached, fresh, counting := b.generated, time.Since(b.generatedAt) < goonseshGeneratedMaxAge, b.counting
	if !fresh && !counting {
		b.counting = true
	}
	b.mu.Unlock()
	if fresh || counting {
		return cached
	}
	count := func(ctx context.Context) {
		result := countGoonseshGenerated(ctx, repo)
		b.mu.Lock()
		b.generated, b.generatedAt, b.counting = result, time.Now(), false
		b.mu.Unlock()
	}
	if cached == nil {
		count(ctx)
		b.mu.Lock()
		defer b.mu.Unlock()
		return b.generated
	}
	go count(context.Background())
	return cached
}

func countGoonseshGenerated(ctx context.Context, repo models.Repository) *goonseshGenerated {
	out := &goonseshGenerated{}
	paths := manager.GetInstance().Paths
	algorithm := config.GetInstance().GetVideoFileNamingAlgorithm()
	err := txn.WithReadTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
		missing := func(what string) int {
			n := goonseshSceneCount(ctx, repo, &models.SceneFilterType{IsMissing: &what})
			return n
		}
		total, err := repo.Scene.Count(ctx)
		if err != nil {
			return err
		}
		out.Covers = goonseshDone{Done: total - missing("cover"), Total: total}
		out.GoonseshFingerprints = goonseshFingerprints.counts(total)
		out.Fingerprints = goonseshDone{Done: total - missing("phash"), Total: total}
		out.Previews.Total, out.Sprites.Total = total, total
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
				hash := scene.GetHash(algorithm)
				if hash == "" {
					continue
				}
				if goonseshFileExists(paths.Scene.GetVideoPreviewPath(hash)) {
					out.Previews.Done++
				}
				if goonseshFileExists(paths.Scene.GetSpriteImageFilePath(hash)) {
					out.Sprites.Done++
				}
			}
		}
		return nil
	})
	if err != nil {
		logger.Warnf("[goonsesh] counting generated files: %v", err)
	}
	return out
}

func goonseshFileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// goonseshFolderNames: each library folder's last path component — never a full path.
func goonseshFolderNames(paths []string) []string {
	out := []string{}
	for _, path := range paths {
		if name := filepath.Base(filepath.Clean(path)); name != "" && name != "." && name != string(filepath.Separator) {
			out = append(out, name)
		}
	}
	return out
}

// goonseshTasksHandler: GET /goonsesh/api/tasks.
func goonseshTasksHandler(w http.ResponseWriter, r *http.Request) {
	b := goonseshBoard
	jobs := b.snapshot(manager.GetInstance())
	b.mu.Lock()
	last, next := b.lastScan, b.nextScan
	b.mu.Unlock()
	writeGoonseshJSON(w, http.StatusOK, map[string]any{
		"jobs": jobs, "lastScanAt": goonseshTime(last), "nextScanAt": goonseshTime(next),
	})
}

// goonseshScanNow: POST /goonsesh/api/tasks/scan — the whole library, or {"path": …} one of its
// folders (goonsesh_folders.go). "queued": it runs once the current run is through.
func goonseshScanNow(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path string `json:"path"`
	}
	if r.ContentLength != 0 {
		if err := readGoonseshBody(r, &in); err != nil {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
			return
		}
	}
	var paths []string
	if in.Path != "" {
		path, ok := goonseshLibraryFolder(in.Path)
		if !ok {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "not a folder of your library"})
			return
		}
		paths = []string{path}
	}
	// Asked for by hand: what could not be read lately is tried again with it.
	goonseshUnreadables.forgetAll()
	if goonseshBoard.startPipeline(manager.GetInstance(), paths...) {
		writeGoonseshJSON(w, http.StatusOK, map[string]bool{"started": true})
		return
	}
	writeGoonseshJSON(w, http.StatusOK, map[string]bool{"started": false, "running": true, "queued": true})
}

// goonseshSettingsHandler: POST /goonsesh/api/settings {"autoScan": bool} — the automatic scans on
// or off. Answers the switches as they are now.
// The few switches goonsesh.com's computer overview offers (the rest stay in the window):
// automatic scans, holding back the recognising, and "Share tags with the community".
func goonseshSettingsHandler(w http.ResponseWriter, r *http.Request) {
	var in struct {
		AutoScan           *bool `json:"autoScan"`
		FingerprintsPaused *bool `json:"fingerprintsPaused"`
		ShareTags          *bool `json:"shareTags"`
	}
	if err := readGoonseshBody(r, &in); err != nil || (in.AutoScan == nil && in.FingerprintsPaused == nil && in.ShareTags == nil) {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	fail := func(err error) {
		logger.Warnf("[goonsesh] settings not saved: %v", err)
		writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": "couldn't save the setting"})
	}
	if in.AutoScan != nil {
		if err := goonseshBoard.setAutoScan(*in.AutoScan); err != nil {
			fail(err)
			return
		}
	}
	if in.FingerprintsPaused != nil {
		if err := goonseshFingerprints.setPaused(*in.FingerprintsPaused); err != nil {
			fail(err)
			return
		}
	}
	if in.ShareTags != nil {
		agent := goonsesh.Current()
		if agent == nil {
			fail(errors.New("not running"))
			return
		}
		if err := agent.SetShareTags(*in.ShareTags); err != nil {
			fail(err)
			return
		}
		if *in.ShareTags {
			if err := goonseshFingerprints.setPaused(false); err != nil {
				fail(err)
				return
			}
		}
	}
	b := goonseshBoard
	b.mu.Lock()
	defer b.mu.Unlock()
	writeGoonseshJSON(w, http.StatusOK, map[string]any{"autoScan": b.autoScan, "nextScanAt": goonseshTime(b.nextScan),
		"fingerprintsPaused": goonseshFingerprints.isPaused()})
}

// goonseshScenePush: POST /goonsesh/api/scene/{id}/push {"upload": {endpoint, headers, metadata}}.
func goonseshScenePush(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Upload goonsesh.PushUpload `json:"upload"`
		}
		if err := readGoonseshBody(r, &in); err != nil {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
			return
		}
		if !goonsesh.ValidPushEndpoint(in.Upload.Endpoint) {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "uploads go to Goonsesh Cloud only"})
			return
		}
		scene := goonseshSceneFromRequest(r)
		var file *models.VideoFile
		if err := txn.WithReadTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
			if err := scene.LoadPrimaryFile(ctx, repo.File); err != nil {
				return err
			}
			file = scene.Files.Primary()
			return nil
		}); err != nil || file == nil {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "this scene has no file"})
			return
		}
		b := goonseshBoard
		b.mu.Lock()
		if b.pushing[scene.ID] {
			b.mu.Unlock()
			writeGoonseshJSON(w, http.StatusOK, map[string]bool{"started": false, "running": true})
			return
		}
		b.pushing[scene.ID] = true
		b.mu.Unlock()

		title := scene.Title
		if title == "" {
			title = strings.TrimSuffix(file.Basename, filepath.Ext(file.Basename))
		}
		task := b.add("push", fmt.Sprintf("Sending “%s” to Goonsesh Cloud", title), scene.ID)
		path, filetype := file.Path, goonsesh.VideoMimeType(file.Format)
		go func() {
			err := goonsesh.NewPusher().Push(context.Background(), in.Upload, path, filetype, func(sent, total int64) {
				if total > 0 {
					b.progress(task, float64(sent)/float64(total))
				}
			})
			if err != nil {
				logger.Warnf("[goonsesh] sending scene %d to Goonsesh Cloud: %v", scene.ID, err)
			}
			b.finish(task, err == nil)
			b.mu.Lock()
			delete(b.pushing, scene.ID)
			b.mu.Unlock()
		}()
		writeGoonseshJSON(w, http.StatusOK, map[string]any{"started": true, "jobId": task.ID})
	}
}
