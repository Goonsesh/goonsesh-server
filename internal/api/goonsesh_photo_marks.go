package api

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

// A photo's marks, the videos' on a single picture: liked and bookmarked are the library's marker
// tags on the image, a logged cum is Stash's O-counter of it. The album overview and an album's
// pictures are narrowed by them with the videos' flags (?liked=1, ?saved=1, ?cum=1): the albums
// that hold such a photo, and of an album only those photos.

type goonseshPhotoMarks struct{ liked, saved, cum bool }

func goonseshPhotoMarksAsked(query url.Values) goonseshPhotoMarks {
	return goonseshPhotoMarks{liked: query.Get("liked") == "1", saved: query.Get("saved") == "1", cum: query.Get("cum") == "1"}
}

func (m goonseshPhotoMarks) any() bool { return m.liked || m.saved || m.cum }

// filter is the photos that carry every mark asked for; nil when none is asked.
func (m goonseshPhotoMarks) filter(ctx context.Context, repo models.Repository) (*models.ImageFilterType, error) {
	if !m.any() {
		return nil, nil
	}
	out := &models.ImageFilterType{}
	tags := []string{}
	for _, mark := range []struct {
		asked bool
		name  string
	}{{m.liked, goonseshTagFavorite}, {m.saved, goonseshTagSaved}} {
		if !mark.asked {
			continue
		}
		tag, err := repo.Tag.FindByName(ctx, mark.name, true)
		if err != nil {
			return nil, err
		}
		id := -1 // nothing marked yet: matches nothing
		if tag != nil {
			id = tag.ID
		}
		tags = append(tags, strconv.Itoa(id))
	}
	if len(tags) > 0 {
		out.Tags = &models.HierarchicalMultiCriterionInput{Value: tags, Modifier: models.CriterionModifierIncludesAll}
	}
	if m.cum {
		out.OCounter = &models.IntCriterionInput{Value: 0, Modifier: models.CriterionModifierGreaterThan}
	}
	return out, nil
}

// goonseshPhotoMarkTags are the marker tags' ids, 0 for one nothing was marked with yet.
type goonseshPhotoMarkTags struct{ favorite, saved int }

func goonseshPhotoMarkTagsOf(ctx context.Context, repo models.Repository) goonseshPhotoMarkTags {
	var out goonseshPhotoMarkTags
	if tag, err := repo.Tag.FindByName(ctx, goonseshTagFavorite, true); err == nil && tag != nil {
		out.favorite = tag.ID
	}
	if tag, err := repo.Tag.FindByName(ctx, goonseshTagSaved, true); err == nil && tag != nil {
		out.saved = tag.ID
	}
	return out
}

// mark writes a photo's marks onto its item.
func (t goonseshPhotoMarkTags) mark(ctx context.Context, repo models.Repository, img *models.Image, item *goonseshGalleryImage) {
	item.OCount = img.OCounter
	if t.favorite == 0 && t.saved == 0 {
		return
	}
	if err := img.LoadTagIDs(ctx, repo.Image); err != nil {
		return
	}
	for _, id := range img.TagIDs.List() {
		item.Favorite = item.Favorite || (t.favorite != 0 && id == t.favorite)
		item.Saved = item.Saved || (t.saved != 0 && id == t.saved)
	}
}

// goonseshPhotoOf is the photo a request names, when it is one of the album's.
func goonseshPhotoOf(ctx context.Context, repo models.Repository, r *http.Request) *models.Image {
	galleryID, ok := goonseshGalleryID(r)
	imageID, err := strconv.Atoi(chi.URLParam(r, "imageId"))
	if !ok || err != nil || imageID <= 0 {
		return nil
	}
	img, err := repo.Image.Find(ctx, imageID)
	if err != nil || img == nil || img.LoadGalleryIDs(ctx, repo.Image) != nil {
		return nil
	}
	for _, id := range img.GalleryIDs.List() {
		if id == galleryID {
			return img
		}
	}
	return nil
}

func writeGoonseshPhotoMarks(w http.ResponseWriter, r *http.Request, repo models.Repository, change func(ctx context.Context, img *models.Image) error) {
	var item goonseshGalleryImage
	found := false
	err := txn.WithTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
		img := goonseshPhotoOf(ctx, repo, r)
		if img == nil {
			return nil
		}
		found = true
		if err := change(ctx, img); err != nil {
			return err
		}
		after, err := repo.Image.Find(ctx, img.ID)
		if err != nil || after == nil {
			return err
		}
		item = goonseshGalleryImage{ID: after.ID}
		goonseshPhotoMarkTagsOf(ctx, repo).mark(ctx, repo, after, &item)
		return nil
	})
	switch {
	case err != nil:
		writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
	case !found:
		writeGoonseshJSON(w, http.StatusNotFound, map[string]string{"error": "photo not in this album"})
	default:
		writeGoonseshJSON(w, http.StatusOK, map[string]any{"id": item.ID, "favorite": item.Favorite, "saved": item.Saved, "oCount": item.OCount})
	}
}

// goonseshPhotoMark likes or bookmarks one photo ({"on": true}), or takes the mark off.
func goonseshPhotoMark(repo models.Repository, tagName string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			On bool `json:"on"`
		}
		if err := readGoonseshBody(r, &in); err != nil {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
			return
		}
		writeGoonseshPhotoMarks(w, r, repo, func(ctx context.Context, img *models.Image) error {
			tagID, err := goonseshMarkTag(ctx, repo, tagName)
			if err != nil {
				return err
			}
			mode := models.RelationshipUpdateModeRemove
			if in.On {
				mode = models.RelationshipUpdateModeAdd
			}
			partial := models.NewImagePartial()
			partial.TagIDs = &models.UpdateIDs{IDs: []int{tagID}, Mode: mode}
			_, err = repo.Image.UpdatePartial(ctx, img.ID, partial)
			return err
		})
	}
}

// goonseshPhotoO logs a cum on one photo; {"undo": true} takes one back.
func goonseshPhotoO(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Undo bool `json:"undo"`
		}
		if r.ContentLength != 0 {
			_ = readGoonseshBody(r, &in)
		}
		writeGoonseshPhotoMarks(w, r, repo, func(ctx context.Context, img *models.Image) error {
			var err error
			if in.Undo {
				if img.OCounter > 0 {
					_, err = repo.Image.DecrementOCounter(ctx, img.ID)
				}
			} else {
				_, err = repo.Image.IncrementOCounter(ctx, img.ID)
			}
			return err
		})
	}
}
