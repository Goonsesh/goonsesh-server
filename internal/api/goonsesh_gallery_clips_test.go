package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

// clip adds a short video to a gallery as Stash's image clips are: an image whose primary file is
// a video.
func (l *coverLibrary) clip(galleryID, width, height int, seconds float64) int {
	l.t.Helper()
	l.counter++
	var id int
	l.write(func(ctx context.Context) error {
		file := &models.VideoFile{BaseFile: l.base("clip" + strconv.Itoa(l.counter) + ".mp4"), Width: width, Height: height,
			Format: "mp4", VideoCodec: "h264", Duration: seconds, FrameRate: 30, BitRate: 1000}
		file.Size = 123456
		if err := l.repo.File.Create(ctx, file); err != nil {
			return err
		}
		img := &models.Image{GalleryIDs: models.NewRelatedIDs([]int{galleryID})}
		if err := l.repo.Image.Create(ctx, &models.CreateImageInput{Image: img, FileIDs: []models.FileID{file.ID}}); err != nil {
			return err
		}
		id = img.ID
		return nil
	})
	return id
}

func TestGoonseshGalleryClips(t *testing.T) {
	lib := newCoverLibrary(t)
	scene := lib.scene(0)
	gallery := lib.gallery(scene)
	photos := lib.photos(gallery, [2]int{1600, 1200}, [2]int{1600, 1200})
	clip := lib.clip(gallery, 1920, 1080, 12.5)

	var images []goonseshGalleryImage
	var count, clips int
	if err := txn.WithReadTxn(context.Background(), lib.repo.TxnManager, func(ctx context.Context) error {
		var err error
		images, count, err = goonseshGalleryImages(ctx, lib.repo, gallery, 1, 60)
		clips = goonseshGalleryClipCount(ctx, lib.repo, gallery)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if count != 3 || len(images) != 3 {
		t.Fatalf("a gallery's clips count among its pictures: got %d (%d listed)", count, len(images))
	}
	if clips != 1 {
		t.Errorf("clip count: got %d, want 1", clips)
	}
	byID := map[int]goonseshGalleryImage{}
	for _, img := range images {
		byID[img.ID] = img
	}
	got := byID[clip]
	if !got.Clip || got.Width != 1920 || got.Height != 1080 || got.Duration != 12.5 || got.Format != "mp4" {
		t.Errorf("the clip: %+v", got)
	}
	for _, id := range photos {
		if p := byID[id]; p.Clip || p.Width != 1600 || p.Duration != 0 {
			t.Errorf("a photo: %+v", p)
		}
	}
	// A clip is never a scene's cover, however wide.
	for _, id := range goonseshCoverChoices([]goonseshGalleryImage{got}) {
		t.Errorf("clip %d offered as a cover", id)
	}

	// The overview: the album's card says how many clips it has; the quality floor counts a
	// clip by its video's size (an album of clips alone has no photo size at all).
	clipsOnly := lib.gallery(lib.scene(0))
	lib.clip(clipsOnly, 1920, 1080, 4)
	lib.clip(clipsOnly, 1280, 720, 6)
	for name, query := range map[string]string{"plain": "", "quality floor": "quality=720"} {
		req := httptest.NewRequest("GET", "/goonsesh/api/galleries?"+query, nil)
		w := httptest.NewRecorder()
		goonseshAlbums(lib.repo).ServeHTTP(w, req)
		var body struct {
			Galleries []goonseshAlbum `json:"galleries"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s: %v %s", name, err, w.Body.String())
		}
		clipsByAlbum := map[int]int{}
		for _, album := range body.Galleries {
			clipsByAlbum[album.ID] = album.ClipCount
			if album.ID == gallery && album.Size != 123456 {
				t.Errorf("album size: got %d, want 123456", album.Size)
			}
		}
		if len(body.Galleries) != 2 || clipsByAlbum[gallery] != 1 || clipsByAlbum[clipsOnly] != 2 {
			t.Errorf("%s: %s", name, w.Body.String())
		}
	}

	// The album's own page.
	req := httptest.NewRequest("GET", "/goonsesh/api/gallery/"+strconv.Itoa(gallery)+"/", nil)
	ctx := chi.NewRouteContext()
	ctx.URLParams.Add("galleryId", strconv.Itoa(gallery))
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, ctx))
	w := httptest.NewRecorder()
	goonseshGalleryHandler(lib.repo).ServeHTTP(w, req)
	if !strings.Contains(w.Body.String(), `"clipCount":1`) || !strings.Contains(w.Body.String(), `"clip":true`) {
		t.Errorf("gallery page: %s", w.Body.String())
	}

	// Only the clip has a nonzero file size in this fixture.
	req.URL.RawQuery = "per_page=1&page=2"
	w = httptest.NewRecorder()
	goonseshGalleryHandler(lib.repo).ServeHTTP(w, req)
	var page goonseshGallery
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || len(page.Images) != 1 || page.Size != 123456 {
		t.Errorf("one page should report all 123456 bytes: %s", w.Body.String())
	}
}
