package api

import (
	"context"
	"net/url"
	"testing"

	"github.com/stashapp/stash/pkg/models"
)

// A liked, a bookmarked and a cum-logged photo: each flag finds the albums that hold such a photo
// and, of an album, only those photos; a photo's item says its marks.
func TestPhotoMarksNarrowAlbumsAndTheirPhotos(t *testing.T) {
	lib := newCoverLibrary(t)
	marked := lib.gallery(lib.scene(0))
	photos := lib.photos(marked, [2]int{1600, 900}, [2]int{1600, 900}, [2]int{1600, 900})
	plain := lib.gallery(lib.scene(0))
	lib.photos(plain, [2]int{1600, 900})

	albums := func(query url.Values) []int {
		t.Helper()
		var ids []int
		lib.write(func(ctx context.Context) error {
			filter := goonseshAlbumFilter(query)
			of, err := goonseshPhotoMarksAsked(query).filter(ctx, lib.repo)
			if err != nil {
				return err
			}
			filter.ImagesFilter = of
			galleries, _, err := lib.repo.Gallery.Query(ctx, filter, nil)
			for _, g := range galleries {
				ids = append(ids, g.ID)
			}
			return err
		})
		return ids
	}
	pictures := func(query url.Values) []goonseshGalleryImage {
		t.Helper()
		var out []goonseshGalleryImage
		lib.write(func(ctx context.Context) error {
			of, err := goonseshPhotoMarksAsked(query).filter(ctx, lib.repo)
			if err != nil {
				return err
			}
			out, _, err = goonseshGalleryImagesPosted(ctx, lib.repo, marked, 1, 60, "", of)
			return err
		})
		return out
	}

	// Nothing marked yet: no album, no photo.
	if got := albums(url.Values{"liked": {"1"}}); len(got) != 0 {
		t.Fatalf("liked before anything was liked: %v", got)
	}

	lib.write(func(ctx context.Context) error {
		for name, photo := range map[string]int{goonseshTagFavorite: photos[0], goonseshTagSaved: photos[1]} {
			tagID, err := goonseshMarkTag(ctx, lib.repo, name)
			if err != nil {
				return err
			}
			partial := models.NewImagePartial()
			partial.TagIDs = &models.UpdateIDs{IDs: []int{tagID}, Mode: models.RelationshipUpdateModeAdd}
			if _, err := lib.repo.Image.UpdatePartial(ctx, photo, partial); err != nil {
				return err
			}
		}
		_, err := lib.repo.Image.IncrementOCounter(ctx, photos[2])
		return err
	})

	for flag, photo := range map[string]int{"liked": photos[0], "saved": photos[1], "cum": photos[2]} {
		if got := albums(url.Values{flag: {"1"}}); len(got) != 1 || got[0] != marked {
			t.Fatalf("%s: albums %v, want only %d", flag, got, marked)
		}
		got := pictures(url.Values{flag: {"1"}})
		if len(got) != 1 || got[0].ID != photo {
			t.Fatalf("%s: photos %v, want only %d", flag, got, photo)
		}
	}
	// Two marks at once are one photo's: none carries both.
	if got := albums(url.Values{"liked": {"1"}, "saved": {"1"}}); len(got) != 0 {
		t.Fatalf("liked and bookmarked at once: %v, want none", got)
	}
	all := pictures(url.Values{})
	if len(all) != 3 || !all[0].Favorite || all[0].Saved || !all[1].Saved || all[2].OCount != 1 || all[2].Favorite {
		t.Fatalf("the photos' marks: %+v", all)
	}
}
