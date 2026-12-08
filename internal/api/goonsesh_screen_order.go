package api

import (
	"context"
	"errors"
	"math/rand/v2"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/stashapp/stash/internal/goonsesh/screen"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

// Galleries in order: instead of single photos at random, a gallery that fits the
// filter is picked at random and its photos come one after the other, in the gallery's own order (by
// file path: the order a set was shot and numbered in). The shape and size the member chose still
// hold: a portrait photo in a gallery is skipped while only landscape ones are wanted. Every gallery
// that fits comes once before any comes again.
//
// The background and the screen saver each keep their own place ("seq" in the query), so they do not
// take turns through one gallery. Another computer showing this library's photos keeps its place here
// too: the query it sends names its filter and its "seq".

const goonseshScreenOrderGalleries = "galleries"

type goonseshGalleryCursor struct {
	galleries []int // the fitting galleries, shuffled
	nextGal   int
	photos    []int // the current gallery's fitting photos, in order
	pos       int
}

var goonseshGalleryCursors = struct {
	sync.Mutex
	byKey map[string]*goonseshGalleryCursor
}{byKey: map[string]*goonseshGalleryCursor{}}

// goonseshScreenGalleryFilter: the galleries the filter's names fit (credited on the gallery, as a
// set is credited once); no names: every gallery.
func goonseshScreenGalleryFilter(q url.Values) *models.GalleryFilterType {
	f := &models.GalleryFilterType{
		ImageCount: &models.IntCriterionInput{Value: 0, Modifier: models.CriterionModifierGreaterThan},
	}
	if ids := goonseshIDs(q["performer"]); len(ids) > 0 {
		f.Performers = &models.MultiCriterionInput{Value: ids, Modifier: models.CriterionModifierIncludes}
	}
	if ids := goonseshIDs(q["studio"]); len(ids) > 0 {
		f.Studios = &models.HierarchicalMultiCriterionInput{Value: ids, Modifier: models.CriterionModifierIncludes}
	}
	if ids := goonseshIDs(q["tag"]); len(ids) > 0 {
		f.Tags = &models.HierarchicalMultiCriterionInput{Value: ids, Modifier: models.CriterionModifierIncludes}
	}
	return f
}

// goonseshScreenShapeOnly is the photo filter without its names: the shape and size only, which
// every photo of a chosen gallery must still meet.
func goonseshScreenShapeOnly(q url.Values) url.Values {
	out := url.Values{}
	out.Set("orientation", q.Get("orientation"))
	out.Set("quality", q.Get("quality"))
	return out
}

func goonseshFittingGalleries(ctx context.Context, repo models.Repository, q url.Values) ([]int, error) {
	var ids []int
	err := txn.WithReadTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
		all := -1
		result, _, err := repo.Gallery.Query(ctx, goonseshScreenGalleryFilter(q), &models.FindFilterType{PerPage: &all})
		if err != nil {
			return err
		}
		for _, g := range result {
			if g != nil {
				ids = append(ids, g.ID)
			}
		}
		return nil
	})
	return ids, err
}

// goonseshGalleryPhotosInOrder: a gallery's photos of the right shape and size, by file path.
func goonseshGalleryPhotosInOrder(ctx context.Context, repo models.Repository, galleryID int, q url.Values) ([]int, error) {
	var ids []int
	err := txn.WithReadTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
		filter := goonseshScreenImageFilter(goonseshScreenShapeOnly(q))
		filter.Galleries = &models.MultiCriterionInput{Value: []string{strconv.Itoa(galleryID)}, Modifier: models.CriterionModifierIncludes}
		all, sortBy, dir := -1, "path", models.SortDirectionEnumAsc
		result, err := repo.Image.Query(ctx, models.ImageQueryOptions{
			QueryOptions: models.QueryOptions{FindFilter: &models.FindFilterType{PerPage: &all, Sort: &sortBy, Direction: &dir}},
			ImageFilter:  filter,
		})
		if err != nil {
			return err
		}
		ids = result.IDs
		return nil
	})
	return ids, err
}

// goonseshNextGalleryPhotoID moves the cursor for this filter and consumer one photo on: the next of
// the current gallery, or the first of the next gallery that has any of the right shape.
func goonseshNextGalleryPhotoID(ctx context.Context, repo models.Repository, q url.Values) (int, error) {
	key := q.Encode()
	goonseshGalleryCursors.Lock()
	defer goonseshGalleryCursors.Unlock()
	c := goonseshGalleryCursors.byKey[key]
	if c == nil {
		if len(goonseshGalleryCursors.byKey) > 16 {
			goonseshGalleryCursors.byKey = map[string]*goonseshGalleryCursor{}
		}
		c = &goonseshGalleryCursor{}
		goonseshGalleryCursors.byKey[key] = c
	}
	if c.pos < len(c.photos) {
		id := c.photos[c.pos]
		c.pos++
		return id, nil
	}
	// The next gallery: up to a round of all of them, skipping those with no photo of the shape.
	for tried := 0; ; tried++ {
		if c.nextGal >= len(c.galleries) {
			galleries, err := goonseshFittingGalleries(ctx, repo, q)
			if err != nil {
				return 0, err
			}
			if len(galleries) == 0 {
				return 0, errGoonseshNoPhotos
			}
			rand.Shuffle(len(galleries), func(i, j int) { galleries[i], galleries[j] = galleries[j], galleries[i] })
			c.galleries, c.nextGal = galleries, 0
		}
		if tried > len(c.galleries) {
			return 0, errGoonseshNoPhotos
		}
		gallery := c.galleries[c.nextGal]
		c.nextGal++
		photos, err := goonseshGalleryPhotosInOrder(ctx, repo, gallery, q)
		if err != nil {
			return 0, err
		}
		if len(photos) == 0 {
			continue
		}
		c.photos, c.pos = photos, 1
		return photos[0], nil
	}
}

// goonseshPickGalleryPhoto is goonseshPickScreenPhoto for galleries in order.
func goonseshPickGalleryPhoto(ctx context.Context, repo models.Repository, q url.Values, size screen.Size) ([]byte, int, error) {
	var lastErr error
	for attempt := 0; attempt < 6; attempt++ {
		id, err := goonseshNextGalleryPhotoID(ctx, repo, q)
		if err != nil {
			return nil, 0, err
		}
		var photo *models.ImageFile
		err = txn.WithReadTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
			img, err := repo.Image.Find(ctx, id)
			if err != nil || img == nil {
				return err
			}
			if err := img.LoadPrimaryFile(ctx, repo.File); err != nil {
				return err
			}
			photo, _ = img.Files.Primary().(*models.ImageFile)
			return nil
		})
		if err != nil {
			lastErr = err
			continue
		}
		if photo == nil {
			continue // gone since, or a clip
		}
		data, err := goonseshReadPhoto(photo)
		if err != nil {
			lastErr = err
			continue
		}
		out, err := screen.Prepare(strings.NewReader(string(data)), size)
		if err != nil {
			lastErr = err
			continue
		}
		return out, id, nil
	}
	if lastErr == nil {
		lastErr = errors.New("no readable photo")
	}
	return nil, 0, lastErr
}
