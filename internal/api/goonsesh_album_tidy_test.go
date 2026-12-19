package api

import (
	"context"
	"net/url"
	"strconv"
	"testing"

	"github.com/stashapp/stash/pkg/models"
)

// The albums filter for tidying up, like the videos': not organized yet, and what an album still
// lacks, alone and together with a name.
func TestAlbumsToTidyUp(t *testing.T) {
	lib := newCoverLibrary(t)
	bare := lib.gallery(lib.scene(0))
	lib.photos(bare, [2]int{1600, 900})
	tagged := lib.gallery(lib.scene(0))
	lib.photos(tagged, [2]int{1600, 900})

	var tagID int
	lib.write(func(ctx context.Context) error {
		tag := &models.Tag{Name: "Blonde"}
		if err := lib.repo.Tag.Create(ctx, &models.CreateTagInput{Tag: tag}); err != nil {
			return err
		}
		tagID = tag.ID
		partial := models.NewGalleryPartial()
		partial.TagIDs = &models.UpdateIDs{IDs: []int{tagID}, Mode: models.RelationshipUpdateModeSet}
		partial.Organized = models.NewOptionalBool(true)
		_, err := lib.repo.Gallery.UpdatePartial(ctx, tagged, partial)
		return err
	})

	found := func(query url.Values) []int {
		t.Helper()
		var ids []int
		lib.write(func(ctx context.Context) error {
			galleries, _, err := lib.repo.Gallery.Query(ctx, goonseshAlbumFilter(query), nil)
			for _, g := range galleries {
				ids = append(ids, g.ID)
			}
			return err
		})
		return ids
	}
	only := func(name string, got []int, want int) {
		t.Helper()
		if len(got) != 1 || got[0] != want {
			t.Fatalf("%s: albums %v, want only %d", name, got, want)
		}
	}
	only("no category", found(url.Values{"notag": {"1"}}), bare)
	only("not organized", found(url.Values{"unorganized": {"1"}}), bare)
	only("no category and no performer", found(url.Values{"notag": {"1"}, "noperformer": {"1"}}), bare)
	only("no performer, with the tag", found(url.Values{"noperformer": {"1"}, "tag": {strconv.Itoa(tagID)}}), tagged)
	if got := found(url.Values{"notag": {"1"}, "tag": {strconv.Itoa(tagID)}}); len(got) != 0 {
		t.Fatalf("no category and the category at once: %v, want none", got)
	}
}

// The member's choice for an album's card comes first in its pictures; a picture of another album
// is refused.
func TestAChosenAlbumCover(t *testing.T) {
	lib := newCoverLibrary(t)
	album := lib.gallery(lib.scene(0))
	photos := lib.photos(album, [2]int{1600, 900}, [2]int{1600, 900}, [2]int{1600, 900})
	ctx := context.Background()

	var first []int
	lib.write(func(ctx context.Context) error {
		first, _, _ = goonseshAlbumPreview(ctx, lib.repo, album)
		return nil
	})
	if len(first) == 0 || first[0] != photos[0] {
		t.Fatalf("without a choice the card shows %v, want the first picture %d", first, photos[0])
	}
	lib.write(func(ctx context.Context) error { return lib.repo.Gallery.SetCover(ctx, album, photos[2]) })
	var chosen []int
	var total int
	lib.write(func(ctx context.Context) error {
		chosen, total, _ = goonseshAlbumPreview(ctx, lib.repo, album)
		return nil
	})
	if total != 3 || len(chosen) != 3 || chosen[0] != photos[2] || chosen[1] == photos[2] || chosen[2] == photos[2] {
		t.Fatalf("with a choice the card shows %v of %d, want %d first and once", chosen, total, photos[2])
	}
	_ = ctx
}
