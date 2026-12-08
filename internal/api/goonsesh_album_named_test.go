package api

import (
	"context"
	"net/url"
	"strconv"
	"testing"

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
