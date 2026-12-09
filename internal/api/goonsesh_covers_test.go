package api

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/sqlite"
	"github.com/stashapp/stash/pkg/txn"
)

func TestGoonseshCoverChoices(t *testing.T) {
	photos := func(sizes ...[2]int) []goonseshGalleryImage {
		out := []goonseshGalleryImage{}
		for i, size := range sizes {
			out = append(out, goonseshGalleryImage{ID: i + 1, Width: size[0], Height: size[1]})
		}
		return out
	}
	wide, tall, small, square := [2]int{1200, 800}, [2]int{800, 1200}, [2]int{320, 200}, [2]int{1000, 1000}
	for name, test := range map[string]struct {
		photos []goonseshGalleryImage
		want   string
	}{
		"the last third":        {photos(wide, wide, wide, wide, wide, wide, wide, wide, wide), "[7 8 9]"},
		"upright ones left out": {photos(wide, wide, wide, wide, wide, wide, tall, wide, tall), "[8]"},
		"none there: the last third of the landscape ones": {photos(wide, wide, wide, wide, wide, wide, tall, tall, tall), "[5 6]"},
		"nothing but upright":                              {photos(tall, tall, tall), "[]"},
		"one photo":                                        {photos(wide), "[1]"},
		"too small":                                        {photos(small, small, small), "[]"},
		"a square is no landscape":                         {photos(square, square, square), "[]"},
		"no photos":                                        {photos(), "[]"},
	} {
		if got := fmt.Sprint(goonseshCoverChoices(test.photos)); got != test.want {
			t.Errorf("%s: got %s, want %s", name, got, test.want)
		}
	}
}

func TestGoonseshCoverIsOwnersSize(t *testing.T) {
	for _, test := range []struct {
		width, height int
		want          bool
	}{
		{1920, 1080, false}, // what the scan makes
		{1920, 1079, false}, // rounded
		{1080, 1920, false}, // a rotated video
		{1600, 900, true},   // a picture of the owner's
		{1920, 1280, true},  // a photo scaled to the video's width
	} {
		if got := goonseshCoverIsOwnersSize(test.width, test.height, 1920, 1080); got != test.want {
			t.Errorf("%+v: got %v", test, got)
		}
	}
}

// coverLibrary is a real database and real picture files.
type coverLibrary struct {
	t       *testing.T
	repo    models.Repository
	dir     string
	folder  *models.Folder
	counter int
}

func newCoverLibrary(t *testing.T) *coverLibrary {
	t.Helper()
	config.InitializeEmpty() // an old migration reads it
	db := sqlite.NewDatabase()
	db.SetBlobStoreOptions(sqlite.BlobStoreOptions{UseDatabase: true})
	if err := db.Open(filepath.Join(t.TempDir(), "library.sqlite")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	lib := &coverLibrary{t: t, repo: db.Repository(), dir: t.TempDir()}
	lib.write(func(ctx context.Context) error {
		now := time.Now()
		lib.folder = &models.Folder{DirEntry: models.DirEntry{ModTime: now}, Path: lib.dir, CreatedAt: now, UpdatedAt: now}
		return lib.repo.Folder.Create(ctx, lib.folder)
	})
	return lib
}

func (l *coverLibrary) write(run func(ctx context.Context) error) {
	l.t.Helper()
	if err := txn.WithTxn(context.Background(), l.repo.TxnManager, run); err != nil {
		l.t.Fatal(err)
	}
}

func (l *coverLibrary) base(name string) *models.BaseFile {
	now := time.Now()
	return &models.BaseFile{DirEntry: models.DirEntry{ModTime: now}, Basename: name, ParentFolderID: l.folder.ID, CreatedAt: now, UpdatedAt: now}
}

func coverPicture(t *testing.T, width, height int) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := jpeg.Encode(&out, image.NewRGBA(image.Rect(0, 0, width, height)), nil); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// scene is a video of 1920x1080 with a 16:9 cover `coverWidth` wide (0: none).
func (l *coverLibrary) scene(coverWidth int) int {
	l.t.Helper()
	return l.sceneWithCover(coverWidth, coverWidth*9/16)
}

func (l *coverLibrary) sceneWithCover(coverWidth, coverHeight int) int {
	l.t.Helper()
	l.counter++
	var id int
	l.write(func(ctx context.Context) error {
		file := &models.VideoFile{BaseFile: l.base(fmt.Sprintf("video%d.mp4", l.counter)), Width: 1920, Height: 1080, Format: "mp4", VideoCodec: "h264", AudioCodec: "aac", Duration: 60, FrameRate: 30, BitRate: 1000}
		if err := l.repo.File.Create(ctx, file); err != nil {
			return err
		}
		scene := &models.Scene{}
		if err := l.repo.Scene.Create(ctx, scene, []models.FileID{file.ID}); err != nil {
			return err
		}
		id = scene.ID
		if coverWidth > 0 {
			return l.repo.Scene.UpdateCover(ctx, id, coverPicture(l.t, coverWidth, coverHeight))
		}
		return nil
	})
	return id
}

func (l *coverLibrary) gallery(sceneID int) int {
	l.t.Helper()
	var id int
	l.write(func(ctx context.Context) error {
		gallery := &models.Gallery{SceneIDs: models.NewRelatedIDs([]int{sceneID})}
		if err := l.repo.Gallery.Create(ctx, &models.CreateGalleryInput{Gallery: gallery}); err != nil {
			return err
		}
		id = gallery.ID
		return nil
	})
	return id
}

// photos adds pictures of these sizes (width, height) to a gallery, in that order, and returns their ids.
func (l *coverLibrary) photos(galleryID int, sizes ...[2]int) []int {
	l.t.Helper()
	ids := []int{}
	for _, size := range sizes {
		l.counter++
		name := fmt.Sprintf("photo%05d.jpg", l.counter)
		// The file's real size is what a cover from it comes out as; the width says which it was.
		if err := os.WriteFile(filepath.Join(l.dir, name), coverPicture(l.t, size[0], size[1]), 0o644); err != nil {
			l.t.Fatal(err)
		}
		l.write(func(ctx context.Context) error {
			file := &models.ImageFile{BaseFile: l.base(name), Format: "jpeg", Width: size[0], Height: size[1]}
			if err := l.repo.File.Create(ctx, file); err != nil {
				return err
			}
			img := &models.Image{GalleryIDs: models.NewRelatedIDs([]int{galleryID})}
			if err := l.repo.Image.Create(ctx, &models.CreateImageInput{Image: img, FileIDs: []models.FileID{file.ID}}); err != nil {
				return err
			}
			ids = append(ids, img.ID)
			return nil
		})
	}
	return ids
}

func (l *coverLibrary) due() []int {
	l.t.Helper()
	due, err := goonseshCoversDue(context.Background(), l.repo)
	if err != nil {
		l.t.Fatal(err)
	}
	return due
}

func (l *coverLibrary) run() {
	l.t.Helper()
	goonseshAutoCovers(context.Background(), l.repo, l.due(), func(float64) {})
}

func (l *coverLibrary) mark(sceneID int) string {
	l.t.Helper()
	var mark string
	if err := txn.WithReadTxn(context.Background(), l.repo.TxnManager, func(ctx context.Context) error {
		fields, err := l.repo.Scene.GetCustomFields(ctx, sceneID)
		mark = goonseshCoverMark(fields)
		return err
	}); err != nil {
		l.t.Fatal(err)
	}
	return mark
}

func (l *coverLibrary) coverBy(sceneID int) string {
	l.t.Helper()
	by := ""
	if err := txn.WithReadTxn(context.Background(), l.repo.TxnManager, func(ctx context.Context) error {
		scene, err := l.repo.Scene.Find(ctx, sceneID)
		if err != nil {
			return err
		}
		by = goonseshSceneCoverBy(ctx, l.repo, scene)
		return nil
	}); err != nil {
		l.t.Fatal(err)
	}
	return by
}

func (l *coverLibrary) coverWidth(sceneID int) int {
	l.t.Helper()
	width := 0
	if err := txn.WithReadTxn(context.Background(), l.repo.TxnManager, func(ctx context.Context) error {
		cover, err := l.repo.Scene.GetCover(ctx, sceneID)
		if err != nil || len(cover) == 0 {
			return err
		}
		size, _, err := image.DecodeConfig(bytes.NewReader(cover))
		width = size.Width
		return err
	}); err != nil {
		l.t.Fatal(err)
	}
	return width
}

func TestGoonseshAutoCovers(t *testing.T) {
	lib := newCoverLibrary(t)
	wide, tall := [2]int{1200, 800}, [2]int{800, 1200}

	// A cover the scan made, a set whose last third has one landscape photo.
	video := lib.scene(1920)
	ids := lib.photos(lib.gallery(video), wide, wide, wide, wide, tall, [2]int{1400, 700})
	// A picture of the owner's, set before any of this existed: other width than the video.
	owners := lib.scene(1600)
	lib.photos(lib.gallery(owners), wide, wide, wide)
	// A photo picked before any of this: scaled to the video's width, but not its shape.
	ownersPhoto := lib.sceneWithCover(1920, 1280)
	lib.photos(lib.gallery(ownersPhoto), wide, wide, wide)
	// Chosen with the mark.
	chosen := lib.scene(1920)
	lib.photos(lib.gallery(chosen), wide, wide, wide)
	lib.write(func(ctx context.Context) error { return goonseshSceneCoverIsMembers(ctx, lib.repo, chosen) })
	// Only upright photos.
	upright := lib.scene(1920)
	uprightSet := lib.gallery(upright)
	lib.photos(uprightSet, tall, tall, tall)
	// No cover yet.
	bare := lib.scene(0)
	lib.photos(lib.gallery(bare), wide, wide, wide)
	// No photo set.
	alone := lib.scene(1920)

	if got := lib.coverBy(video); got != "" {
		t.Errorf("the scan's frame: coverBy %q, want none", got)
	}

	lib.run()

	// Who set each cover, as a copy into the cloud asks it (goonseshSceneDetail.CoverBy).
	for _, want := range []struct {
		scene int
		by    string
	}{{video, "photo"}, {owners, goonseshCoverByMember}, {chosen, goonseshCoverByMember}, {upright, ""}, {alone, ""}} {
		if got := lib.coverBy(want.scene); got != want.by {
			t.Errorf("scene %d: coverBy %q, want %q", want.scene, got, want.by)
		}
	}

	if got := lib.coverWidth(video); got != 1400 {
		t.Errorf("video: cover %d wide, want the last third's landscape photo (1400)", got)
	}
	if got, want := lib.mark(video), goonseshCoverPhoto+fmt.Sprint(ids[5]); got != want {
		t.Errorf("video: mark %q, want %q", got, want)
	}
	if got := lib.coverWidth(owners); got != 1600 || lib.mark(owners) != goonseshCoverByMember {
		t.Errorf("owner's: cover %d wide, mark %q", got, lib.mark(owners))
	}
	if lib.mark(ownersPhoto) != goonseshCoverByMember {
		t.Errorf("owner's photo: mark %q", lib.mark(ownersPhoto))
	}
	if got := lib.coverWidth(chosen); got != 1920 || lib.mark(chosen) != goonseshCoverByMember {
		t.Errorf("chosen: cover %d wide, mark %q", got, lib.mark(chosen))
	}
	if got := lib.coverWidth(upright); got != 1920 || lib.mark(upright) != goonseshCoverNone+"3" {
		t.Errorf("upright: cover %d wide, mark %q", got, lib.mark(upright))
	}
	if got := lib.coverWidth(bare); got != 1200 {
		t.Errorf("no cover yet: cover %d wide, want a photo (1200)", got)
	}
	if got := lib.mark(alone); got != "" {
		t.Errorf("no photo set: mark %q", got)
	}

	// All settled: nothing to do on the next scan.
	if due := lib.due(); len(due) != 0 {
		t.Errorf("after the pass, due: %v", due)
	}

	// A landscape photo joins the upright ones: looked at again, and it is the one.
	lib.photos(uprightSet, [2]int{1300, 700})
	if due := lib.due(); fmt.Sprint(due) != fmt.Sprint([]int{upright}) {
		t.Errorf("a new photo: due %v, want %v", due, []int{upright})
	}
	lib.run()
	if got := lib.coverWidth(upright); got != 1300 {
		t.Errorf("upright + landscape: cover %d wide, want 1300", got)
	}

	// Once: a later pass does not pick again.
	before := lib.mark(video)
	lib.photos(lib.galleryOf(video), wide, wide, wide)
	lib.run()
	if lib.mark(video) != before || lib.coverWidth(video) != 1400 {
		t.Errorf("picked again: %q, %d wide", lib.mark(video), lib.coverWidth(video))
	}
}

func (l *coverLibrary) galleryOf(sceneID int) int {
	l.t.Helper()
	id := 0
	if err := txn.WithReadTxn(context.Background(), l.repo.TxnManager, func(ctx context.Context) error {
		galleries, err := l.repo.Gallery.FindBySceneID(ctx, sceneID)
		if err == nil && len(galleries) > 0 {
			id = galleries[0].ID
		}
		return err
	}); err != nil {
		l.t.Fatal(err)
	}
	return id
}
