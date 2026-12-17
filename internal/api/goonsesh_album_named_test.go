package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/stashapp/stash/pkg/models"
)

// A photo set linked to its video carries no names of its own; the video does (on a Mac the
// screen's filter offered nothing). It is found by the video's names everywhere:
// the name lists' counts, the album overview, the photos on the screen, galleries in order.
func TestAnAlbumIsFoundByItsVideosNames(t *testing.T) {
	lib := newCoverLibrary(t)
	scene := lib.scene(0)
	linked := lib.gallery(scene)
	photos := lib.photos(linked, [2]int{1600, 900}, [2]int{1600, 900})
	other := lib.gallery(lib.scene(0)) // another video, without the name
	lib.photos(other, [2]int{1600, 900})

	var tagID int
	lib.write(func(ctx context.Context) error {
		tag := &models.Tag{Name: "Blonde"}
		if err := lib.repo.Tag.Create(ctx, &models.CreateTagInput{Tag: tag}); err != nil {
			return err
		}
		tagID = tag.ID
		_, err := lib.repo.Scene.UpdatePartial(ctx, scene, models.ScenePartial{
			TagIDs: &models.UpdateIDs{IDs: []int{tagID}, Mode: models.RelationshipUpdateModeSet},
		})
		return err
	})
	ctx := context.Background()
	tag := strconv.Itoa(tagID)

	var count int
	lib.write(func(ctx context.Context) error {
		count = goonseshAlbumCount(ctx, lib.repo, "tag", tagID)
		return nil
	})
	if count != 1 {
		t.Fatalf("the name list counts %d albums for the video's tag, want 1", count)
	}

	var overview []*models.Gallery
	lib.write(func(ctx context.Context) error {
		var err error
		overview, _, err = lib.repo.Gallery.Query(ctx, goonseshAlbumFilter(url.Values{"tag": {tag}}), nil)
		return err
	})
	if len(overview) != 1 || overview[0].ID != linked {
		t.Fatalf("the album overview's filter found %v, want only album %d", overview, linked)
	}

	q := url.Values{"tag": {tag}, "orientation": {"landscape"}, "quality": {"any"}}
	if n, err := goonseshCountScreenPhotos(ctx, lib.repo, q); err != nil || n != len(photos) {
		t.Fatalf("screen photos for the tag: %d %v, want %d", n, err, len(photos))
	}

	q.Set("order", "galleries")
	q.Set("seq", "test")
	for i := 0; i < 2; i++ {
		id, err := goonseshNextGalleryPhotoID(ctx, lib.repo, q)
		if err != nil || id != photos[i] {
			t.Fatalf("galleries in order, photo %d: %d %v, want %d", i, id, err, photos[i])
		}
	}

	// Without names nothing changes: every album.
	if n, err := goonseshCountScreenPhotos(ctx, lib.repo, url.Values{"orientation": {"landscape"}, "quality": {"any"}}); err != nil || n != 3 {
		t.Fatalf("all screen photos: %d %v, want 3", n, err)
	}
}

func TestGallerySearchUsesDisplayedTitle(t *testing.T) {
	lib := newCoverLibrary(t)
	scene := lib.scene(0)
	inherited := lib.gallery(scene)
	own := lib.gallery(scene)
	file := lib.gallery(lib.scene(0))
	for _, id := range []int{inherited, own, file} {
		lib.photos(id, [2]int{1600, 900})
	}
	lib.write(func(ctx context.Context) error {
		if _, err := lib.repo.Scene.UpdatePartial(ctx, scene, models.ScenePartial{Title: models.NewOptionalString("Car Wash")}); err != nil {
			return err
		}
		_, err := lib.repo.Gallery.UpdatePartial(ctx, own, models.GalleryPartial{Title: models.NewOptionalString("Holiday")})
		return err
	})
	for q, want := range map[string]int{"car wash": inherited, "holiday": own, "video2": file} {
		req := httptest.NewRequest("GET", "/goonsesh/api/galleries?per_page=1&q="+url.QueryEscape(q), nil)
		w := httptest.NewRecorder()
		goonseshAlbums(lib.repo).ServeHTTP(w, req)
		var body struct {
			Galleries []goonseshAlbum
			Total     int
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Total != 1 || len(body.Galleries) != 1 || body.Galleries[0].ID != want {
			t.Errorf("search %q, want album %d: %s", q, want, w.Body.String())
		}
	}
}

func TestGalleryCardCreditsAndOrder(t *testing.T) {
	lib := newCoverLibrary(t)
	scene := lib.scene(0)
	first := lib.gallery(scene)
	second := lib.gallery(scene)
	for _, id := range []int{first, second} {
		lib.photos(id, [2]int{1600, 900})
	}
	lib.write(func(ctx context.Context) error {
		for _, id := range []int{first, second} {
			_, err := lib.repo.Gallery.UpdatePartial(ctx, id, models.GalleryPartial{
				CreatedAt: models.NewOptionalTime(time.Unix(1700000000, 0)),
			})
			if err != nil {
				return err
			}
		}
		performer := &models.Performer{Name: "Jane"}
		if err := lib.repo.Performer.Create(ctx, &models.CreatePerformerInput{Performer: performer}); err != nil {
			return err
		}
		studio := &models.Studio{Name: "Studio One"}
		if err := lib.repo.Studio.Create(ctx, &models.CreateStudioInput{Studio: studio}); err != nil {
			return err
		}
		if _, err := lib.repo.Scene.UpdatePartial(ctx, scene, models.ScenePartial{
			Title:        models.NewOptionalString("Zulu"),
			StudioID:     models.NewOptionalInt(studio.ID),
			PerformerIDs: &models.UpdateIDs{IDs: []int{performer.ID}, Mode: models.RelationshipUpdateModeSet},
		}); err != nil {
			return err
		}
		other := &models.Performer{Name: "Sam"}
		if err := lib.repo.Performer.Create(ctx, &models.CreatePerformerInput{Performer: other}); err != nil {
			return err
		}
		_, err := lib.repo.Gallery.UpdatePartial(ctx, second, models.GalleryPartial{
			Title:        models.NewOptionalString("Alpha"),
			PerformerIDs: &models.UpdateIDs{IDs: []int{other.ID}, Mode: models.RelationshipUpdateModeSet},
		})
		return err
	})
	w := httptest.NewRecorder()
	goonseshAlbums(lib.repo).ServeHTTP(w, httptest.NewRequest("GET", "/goonsesh/api/galleries?sort=title", nil))
	var body struct{ Galleries []goonseshAlbum }
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || len(body.Galleries) != 2 {
		t.Fatalf("albums: %s", w.Body.String())
	}
	for i, name := range []string{"Sam", "Jane"} {
		card := body.Galleries[i]
		if len(card.Cast) != 1 || card.Cast[0].Name != name || card.Cast[0].ID == 0 || card.Studio == nil || card.Studio.Name != "Studio One" || card.AddedAtMs != 1700000000000 {
			t.Errorf("card %d: %+v", i, card)
		}
	}
}
