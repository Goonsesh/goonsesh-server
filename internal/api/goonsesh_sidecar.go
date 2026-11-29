package api

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/stashapp/stash/internal/goonsesh"
	"github.com/stashapp/stash/pkg/image"
	"github.com/stashapp/stash/pkg/logger"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

// The metadata import: after a scan, every metadata file in the scanned folders (a JSON or
// .nfo file beside a video, internal/goonsesh/sidecar.go) fills in its video — title, description, date, studio code,
// director, the page it was published on, performers, studio, categories as tags — and puts its photo
// set (a folder or zip beside it) under the video as an album. The names go in as the file writes
// them: the library is the member's own, nothing is matched against goonsesh (names.go).
//
// What a member did by hand stays: a file only fills what is empty and adds names, it never takes
// one away. Each file is read once per content (its hash); a changed file adds what is new.

const sidecarStateFile = "goonsesh-metadata-import.json"

type goonseshSidecarRecord struct {
	Hash       string    `json:"hash"`
	Video      string    `json:"video"`
	SceneID    int       `json:"sceneId"`
	GalleryID  int       `json:"galleryId,omitempty"`
	PhotosWait bool      `json:"photosWait,omitempty"` // a photo set not scanned yet
	AppliedAt  time.Time `json:"appliedAt"`
}

type goonseshSidecarState struct {
	Records   map[string]*goonseshSidecarRecord `json:"records"`   // by metadata file
	PhotoSets []string                          `json:"photoSets"` // folders and zips named by a file
	// Photo sets (by path) that were put with a video by their names once (goonsesh_photosets.go).
	Matched map[string]bool `json:"matched,omitempty"`
}

type goonseshImporter struct {
	path string

	mu     sync.Mutex
	state  goonseshSidecarState
	photos goonsesh.PhotoSets
}

var goonseshImport *goonseshImporter

// startGoonseshImport sets the import up beside the pairing and tells Stash's scan which photo sets
// to take in (pkg/image.PhotoSet).
func startGoonseshImport(agent *goonsesh.Agent) {
	imp := &goonseshImporter{path: filepath.Join(agent.DataDir(), sidecarStateFile)}
	if raw, err := os.ReadFile(imp.path); err == nil {
		_ = json.Unmarshal(raw, &imp.state)
	}
	if imp.state.Records == nil {
		imp.state.Records = map[string]*goonseshSidecarRecord{}
	}
	imp.photos = goonsesh.PhotoSets{}
	for _, path := range imp.state.PhotoSets {
		imp.photos[path] = true
	}
	goonseshImport = imp
	image.PhotoSet = imp.isPhotoSet
	image.Unpacked = goonsesh.UnpackedBeside
}

func (imp *goonseshImporter) isPhotoSet(path string) bool {
	imp.mu.Lock()
	defer imp.mu.Unlock()
	return imp.photos.Contains(path)
}

func (imp *goonseshImporter) save() {
	imp.mu.Lock()
	imp.state.PhotoSets = imp.state.PhotoSets[:0]
	for path := range imp.photos {
		imp.state.PhotoSets = append(imp.state.PhotoSets, path)
	}
	sort.Strings(imp.state.PhotoSets)
	raw, err := json.Marshal(imp.state)
	imp.mu.Unlock()
	if err == nil {
		err = os.WriteFile(imp.path+".tmp", raw, 0o600)
	}
	if err == nil {
		err = os.Rename(imp.path+".tmp", imp.path)
	}
	if err != nil {
		logger.Warnf("[goonsesh] metadata import: could not save %s: %v", imp.path, err)
	}
}

// prepare reads the folders' metadata files before the scan, so the scan takes their photo sets in.
func (imp *goonseshImporter) prepare(roots []string) []goonsesh.Sidecar {
	found := goonsesh.FindSidecars(roots)
	imp.mu.Lock()
	for _, sc := range found {
		if sc.Photos != "" {
			imp.photos[sc.Photos] = true
		}
	}
	imp.mu.Unlock()
	return found
}

// importSummary is what one run did.
type importSummary struct {
	Files   int `json:"files"`   // metadata files read
	Filled  int `json:"filled"`  // videos filled in this time
	Waiting int `json:"waiting"` // their video is not in the library (yet)
}

// apply fills the videos in after the scan. progress gets 0…1.
func (imp *goonseshImporter) apply(ctx context.Context, repo models.Repository, found []goonsesh.Sidecar, progress func(float64)) importSummary {
	summary := importSummary{Files: len(found)}
	for i, sc := range found {
		if progress != nil && len(found) > 0 {
			progress(float64(i) / float64(len(found)))
		}
		if ctx.Err() != nil {
			break
		}
		if sc.Video == "" {
			summary.Waiting++
			continue
		}
		imp.mu.Lock()
		rec := imp.state.Records[sc.Path]
		imp.mu.Unlock()
		if rec != nil && rec.Hash == sc.Hash && rec.Video == sc.Video && rec.SceneID > 0 && !rec.PhotosWait {
			continue
		}
		var next *goonseshSidecarRecord
		err := txn.WithTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
			var err error
			next, err = imp.fill(ctx, repo, sc, rec)
			return err
		})
		switch {
		case err != nil:
			logger.Warnf("[goonsesh] metadata import: %s: %v", sc.Path, err)
		case next == nil:
			summary.Waiting++
		default:
			summary.Filled++
			imp.mu.Lock()
			imp.state.Records[sc.Path] = next
			imp.mu.Unlock()
		}
	}
	imp.save()
	logger.Infof("[goonsesh] metadata import: %d files, %d videos filled in, %d waiting for their video", summary.Files, summary.Filled, summary.Waiting)
	return summary
}

func goonseshSceneByFile(ctx context.Context, repo models.Repository, path string) (*models.Scene, error) {
	f, err := repo.File.FindByPath(ctx, path, true)
	if err != nil || f == nil {
		return nil, err
	}
	scenes, err := repo.Scene.FindByFileID(ctx, f.Base().ID)
	if err != nil || len(scenes) == 0 {
		return nil, err
	}
	return scenes[0], nil
}

// goonseshPhotoSetGallery is the album Stash made of a photo folder or zip, 0 while there is none.
func goonseshPhotoSetGallery(ctx context.Context, repo models.Repository, path string) int {
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		folder, err := repo.Folder.FindByPath(ctx, path, true)
		if err != nil || folder == nil {
			return 0
		}
		galleries, err := repo.Gallery.FindByFolderID(ctx, folder.ID)
		if err != nil || len(galleries) == 0 {
			return 0
		}
		return galleries[0].ID
	}
	f, err := repo.File.FindByPath(ctx, path, true)
	if err != nil || f == nil {
		return 0
	}
	galleries, err := repo.Gallery.FindByFileID(ctx, f.Base().ID)
	if err != nil || len(galleries) == 0 {
		return 0
	}
	return galleries[0].ID
}

func containsInt(list []int, id int) bool {
	for _, item := range list {
		if item == id {
			return true
		}
	}
	return false
}

// fill applies one file to its video (in a transaction). nil without an error: the video is not in
// the library yet.
func (imp *goonseshImporter) fill(ctx context.Context, repo models.Repository, sc goonsesh.Sidecar, prev *goonseshSidecarRecord) (*goonseshSidecarRecord, error) {
	scene, err := goonseshSceneByFile(ctx, repo, sc.Video)
	if err != nil || scene == nil {
		return nil, err
	}
	if err := scene.LoadURLs(ctx, repo.Scene); err != nil {
		return nil, err
	}
	if err := scene.LoadPerformerIDs(ctx, repo.Scene); err != nil {
		return nil, err
	}
	if err := scene.LoadTagIDs(ctx, repo.Scene); err != nil {
		return nil, err
	}
	rec := &goonseshSidecarRecord{Hash: sc.Hash, Video: sc.Video, SceneID: scene.ID, AppliedAt: time.Now()}
	if prev != nil && prev.SceneID == scene.ID {
		rec.GalleryID = prev.GalleryID
	}

	partial := models.NewScenePartial()
	if strings.TrimSpace(scene.Title) == "" && sc.Title != "" {
		partial.Title = models.NewOptionalString(sc.Title)
	}
	if strings.TrimSpace(scene.Details) == "" && sc.Details != "" {
		partial.Details = models.NewOptionalString(sc.Details)
	}
	if scene.Date == nil && sc.Date != "" {
		if d, err := goonseshOptionalDate(sc.Date); err == nil {
			partial.Date = d
		}
	}
	if strings.TrimSpace(scene.Code) == "" && sc.Code != "" {
		partial.Code = models.NewOptionalString(sc.Code)
	}
	if strings.TrimSpace(scene.Director) == "" && len(sc.Directors) > 0 {
		partial.Director = models.NewOptionalString(strings.Join(sc.Directors, ", "))
	}
	if sc.URL != "" && !containsString(scene.URLs.List(), sc.URL) {
		partial.URLs = &models.UpdateStrings{Values: []string{sc.URL}, Mode: models.RelationshipUpdateModeAdd}
	}
	if scene.StudioID == nil && goonsesh.Slug(sc.Studio) != "" {
		id, err := goonseshImportName(ctx, repo, "studio", sc.Studio)
		if err != nil {
			return nil, err
		}
		partial.StudioID = models.NewOptionalInt(id)
	}
	add := map[string][]int{}
	for _, list := range []struct {
		kind  string
		have  []int
		names []string
	}{
		{"performer", scene.PerformerIDs.List(), sc.Performers},
		{"tag", scene.TagIDs.List(), sc.Categories},
	} {
		for _, name := range list.names {
			if goonsesh.Slug(name) == "" {
				continue
			}
			id, err := goonseshImportName(ctx, repo, list.kind, name)
			if err != nil {
				return nil, err
			}
			if !containsInt(list.have, id) && !containsInt(add[list.kind], id) {
				add[list.kind] = append(add[list.kind], id)
			}
		}
	}
	if len(add["performer"]) > 0 {
		partial.PerformerIDs = &models.UpdateIDs{IDs: add["performer"], Mode: models.RelationshipUpdateModeAdd}
	}
	if len(add["tag"]) > 0 {
		partial.TagIDs = &models.UpdateIDs{IDs: add["tag"], Mode: models.RelationshipUpdateModeAdd}
	}
	if _, err := repo.Scene.UpdatePartial(ctx, scene.ID, partial); err != nil {
		return nil, err
	}

	// The photo set: under the video once Stash has made an album of it (the album takes over the
	// video's names — goonseshLinkAlbum).
	if sc.Photos != "" {
		gallery := goonseshPhotoSetGallery(ctx, repo, sc.Photos)
		rec.PhotosWait = gallery == 0
		if gallery != 0 {
			if err := goonseshLinkAlbum(ctx, repo, gallery, scene.ID, true); err != nil {
				return nil, err
			}
			rec.GalleryID = gallery
		}
	}
	return rec, nil
}

func containsString(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

// goonseshImportName is the library's performer, studio or tag of that name, made when there is
// none: found in any case ("big tits" is the library's "Big Tits"), a studio also by its site's
// name ("julesjordan" is the library's "Jules Jordan").
func goonseshImportName(ctx context.Context, repo models.Repository, kind, name string) (int, error) {
	name = goonsesh.DisplayName(name)
	if name == "" || len(name) > 200 {
		return 0, errors.New("name missing")
	}
	switch kind {
	case "performer":
		found, err := repo.Performer.FindByNames(ctx, []string{name}, true)
		if err != nil {
			return 0, err
		}
		if len(found) > 0 && found[0] != nil {
			return found[0].ID, nil
		}
		p := models.NewPerformer()
		p.Name = name
		if err := repo.Performer.Create(ctx, &models.CreatePerformerInput{Performer: &p}); err != nil {
			return 0, err
		}
		return p.ID, nil
	case "studio":
		found, err := repo.Studio.FindByName(ctx, name, true)
		if err != nil {
			return 0, err
		}
		if found != nil {
			return found.ID, nil
		}
		all, err := repo.Studio.All(ctx)
		if err != nil {
			return 0, err
		}
		packed := goonsesh.PackedName(name)
		for _, studio := range all {
			if goonsesh.PackedName(studio.Name) == packed {
				return studio.ID, nil
			}
		}
		s := models.NewStudio()
		s.Name = name
		if err := repo.Studio.Create(ctx, &models.CreateStudioInput{Studio: &s}); err != nil {
			return 0, err
		}
		return s.ID, nil
	default:
		if isGoonseshMarkTag(name) {
			return 0, errors.New("reserved name")
		}
		found, err := repo.Tag.FindByName(ctx, name, true)
		if err != nil {
			return 0, err
		}
		if found != nil {
			return found.ID, nil
		}
		t := models.NewTag()
		t.Name = name
		if err := repo.Tag.Create(ctx, &models.CreateTagInput{Tag: &t}); err != nil {
			return 0, err
		}
		return t.ID, nil
	}
}
