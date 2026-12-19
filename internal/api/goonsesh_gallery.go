package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

// A scene's photo galleries (Stash links scenes and galleries): named on the scene, previewed under
// it, and opened as a page of their own on goonsesh.com. The pictures themselves go through Stash's
// image routes — the thumbnail it keeps, or the file.

type goonseshGalleryImage struct {
	ID     int    `json:"id"`
	Title  string `json:"title,omitempty"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	// A clip: a short video Stash keeps among a gallery's pictures (an "image clip", with
	// create_image_clip_from_videos on a folder that leaves videos out). It plays from the image's
	// own file route; its thumbnail is a still of it. Seconds long and its container ("mp4").
	Clip     bool    `json:"clip,omitempty"`
	Duration float64 `json:"duration,omitempty"`
	Format   string  `json:"format,omitempty"`
	// The public post on goonsesh that shows this photo (goonsesh_posted_photos.go).
	Posted *goonseshPostedRef `json:"posted,omitempty"`
	// The member's marks on this one photo (goonsesh_photo_marks.go).
	Favorite bool `json:"favorite,omitempty"`
	Saved    bool `json:"saved,omitempty"`
	OCount   int  `json:"oCount,omitempty"`
}

// goonseshGalleryItem is one picture of a gallery as the pages see it: a photo, or a clip.
func goonseshGalleryItem(img *models.Image) goonseshGalleryImage {
	item := goonseshGalleryImage{ID: img.ID, Title: img.Title, Posted: goonseshPosted.of(img.ID)}
	switch f := img.Files.Primary().(type) {
	case *models.ImageFile:
		if f != nil {
			item.Width, item.Height = f.Width, f.Height
		}
	case *models.VideoFile:
		if f != nil {
			item.Width, item.Height, item.Clip, item.Format = f.Width, f.Height, true, f.Format
			item.Duration = goonseshFinite(f.Duration)
		}
	}
	return item
}

type goonseshGallery struct {
	ID         int                    `json:"id"`
	Title      string                 `json:"title"`
	Details    string                 `json:"details,omitempty"`
	Date       string                 `json:"date,omitempty"`
	Studio     *goonseshRef           `json:"studio,omitempty"`
	Cast       []goonseshRef          `json:"cast"`
	ImageCount int                    `json:"imageCount"`
	Size       int64                  `json:"size,omitempty"`
	ClipCount  int                    `json:"clipCount,omitempty"` // of ImageCount, how many are clips
	Images     []goonseshGalleryImage `json:"images"`
	Page       int                    `json:"page,omitempty"`
	PerPage    int                    `json:"perPage,omitempty"`
	// The pictures were narrowed to the marks asked for (goonsesh_photo_marks.go).
	Marks bool `json:"marks,omitempty"`
	// The album's own page and its tag panel (goonseshGalleryMetaFor); a preview under a scene
	// leaves them out.
	OwnTitle     string             `json:"ownTitle,omitempty"` // its own title; Title may be its video's
	StudioRef    *goonseshRef       `json:"studioRef,omitempty"`
	Tags         []goonseshRef      `json:"tags,omitempty"`
	URLs         []string           `json:"urls,omitempty"`      // its own source links, then its videos'
	VideoURLs    []string           `json:"videoUrls,omitempty"` // of URLs, the ones from its videos
	Videos       []goonseshAlbumVid `json:"videos,omitempty"`    // the scenes it belongs to
	Code         string             `json:"code,omitempty"`
	Photographer string             `json:"photographer,omitempty"`
	Rating       int                `json:"rating,omitempty"`
	Organized    bool               `json:"organized,omitempty"`
}

// goonseshAlbumVid is a scene an album belongs to, as its panel names it.
type goonseshAlbumVid struct {
	ID    int    `json:"id"`
	Title string `json:"title"`
}

// goonseshGalleryImages is one page of a gallery's pictures, in their order, and how many it holds.
func goonseshGalleryImages(ctx context.Context, repo models.Repository, galleryID, page, perPage int) ([]goonseshGalleryImage, int, error) {
	return goonseshGalleryImagesPosted(ctx, repo, galleryID, page, perPage, "", nil)
}

// goonseshGalleryImagesPosted is goonseshGalleryImages with posted "no" (only the pictures no
// public post on goonsesh shows) or "yes" (only those).
func goonseshGalleryImagesPosted(ctx context.Context, repo models.Repository, galleryID, page, perPage int, posted string, marked *models.ImageFilterType) ([]goonseshGalleryImage, int, error) {
	if marked == nil {
		marked = &models.ImageFilterType{}
	}
	marked.Galleries = &models.MultiCriterionInput{
		Value: []string{strconv.Itoa(galleryID)}, Modifier: models.CriterionModifierIncludes,
	}
	markTags := goonseshPhotoMarkTagsOf(ctx, repo)
	if posted == "no" || posted == "yes" {
		return goonseshGalleryImagesByPosted(ctx, repo, marked, markTags, page, perPage, posted == "yes")
	}
	sort, direction := "path", models.SortDirectionEnumAsc
	result, err := repo.Image.Query(ctx, models.ImageQueryOptions{
		QueryOptions: models.QueryOptions{
			FindFilter: &models.FindFilterType{Page: &page, PerPage: &perPage, Sort: &sort, Direction: &direction},
			Count:      true,
		},
		ImageFilter: marked,
	})
	if err != nil {
		return nil, 0, err
	}
	images, err := result.Resolve(ctx)
	if err != nil {
		return nil, 0, err
	}
	out := []goonseshGalleryImage{}
	for _, img := range images {
		if err := img.LoadPrimaryFile(ctx, repo.File); err != nil {
			out = append(out, goonseshGalleryImage{ID: img.ID, Title: img.Title})
			continue
		}
		item := goonseshGalleryItem(img)
		markTags.mark(ctx, repo, img, &item)
		out = append(out, item)
	}
	return out, result.Count, nil
}

// goonseshGalleryImagesByPosted: the gallery's pictures in their order, only the posted or the
// not posted ones, one page of them. The ids first (all of them), then the page's pictures.
func goonseshGalleryImagesByPosted(ctx context.Context, repo models.Repository, of *models.ImageFilterType, markTags goonseshPhotoMarkTags, page, perPage int, posted bool) ([]goonseshGalleryImage, int, error) {
	sort, direction, all := "path", models.SortDirectionEnumAsc, -1
	result, err := repo.Image.Query(ctx, models.ImageQueryOptions{
		QueryOptions: models.QueryOptions{
			FindFilter: &models.FindFilterType{PerPage: &all, Sort: &sort, Direction: &direction},
		},
		ImageFilter: of,
	})
	if err != nil {
		return nil, 0, err
	}
	var kept []int
	for _, id := range result.IDs {
		if goonseshPosted.isPosted(id) == posted {
			kept = append(kept, id)
		}
	}
	start := (page - 1) * perPage
	if start > len(kept) {
		start = len(kept)
	}
	ids := kept[start:min(start+perPage, len(kept))]
	images, err := repo.Image.FindMany(ctx, ids)
	if err != nil {
		return nil, 0, err
	}
	out := []goonseshGalleryImage{}
	for _, img := range images {
		if img == nil {
			continue
		}
		if err := img.LoadPrimaryFile(ctx, repo.File); err != nil {
			out = append(out, goonseshGalleryImage{ID: img.ID, Title: img.Title, Posted: goonseshPosted.of(img.ID)})
			continue
		}
		item := goonseshGalleryItem(img)
		markTags.mark(ctx, repo, img, &item)
		out = append(out, item)
	}
	return out, len(kept), nil
}

// goonseshGalleryClipCount is how many of a gallery's pictures are clips (a video as primary file).
func goonseshGalleryClipCount(ctx context.Context, repo models.Repository, galleryID int) int {
	zero := 0
	result, err := repo.Image.Query(ctx, models.ImageQueryOptions{
		QueryOptions: models.QueryOptions{FindFilter: &models.FindFilterType{PerPage: &zero}, Count: true},
		ImageFilter: &models.ImageFilterType{
			Galleries: &models.MultiCriterionInput{Value: []string{strconv.Itoa(galleryID)}, Modifier: models.CriterionModifierIncludes},
			FilesFilter: &models.FileFilterType{VideoFileFilter: &models.VideoFileFilterInput{
				Format: &models.StringCriterionInput{Modifier: models.CriterionModifierNotNull},
			}},
		},
	})
	if err != nil {
		return 0
	}
	return result.Count
}

// goonseshGalleryTitle is what an album is called: its own title when it has one, otherwise the
// name of a scene it belongs to, as the scene is shown (its title, or its file's name) — a folder
// of pictures saved with a scene is often named by the site it came from, "Z2r4Jh7aml52AmTq" — and
// only then the folder or zip name. `scene` is the scene it is shown under, when there is one.
func goonseshGalleryTitle(ctx context.Context, repo models.Repository, g *models.Gallery, scene *models.Scene) string {
	if g.Title != "" {
		return g.Title
	}
	if scene == nil {
		if scenes, err := repo.Scene.FindByGalleryID(ctx, g.ID); err == nil && len(scenes) > 0 {
			scene = scenes[0]
		}
	}
	if scene != nil {
		if name := goonseshSceneName(ctx, repo, scene); name != "" {
			return name
		}
	}
	return g.GetTitle()
}

// goonseshSceneGalleries names a scene's galleries with a few pictures each, for the post detail.
func goonseshSceneGalleries(ctx context.Context, repo models.Repository, scene *models.Scene) []goonseshGallery {
	out := []goonseshGallery{}
	galleries, err := repo.Gallery.FindBySceneID(ctx, scene.ID)
	if err != nil {
		return out
	}
	for _, g := range galleries {
		if g == nil {
			continue
		}
		images, count, err := goonseshGalleryImages(ctx, repo, g.ID, 1, 6)
		if err != nil {
			continue
		}
		out = append(out, goonseshGallery{ID: g.ID, Title: goonseshGalleryTitle(ctx, repo, g, scene), ImageCount: count, Images: images, Cast: []goonseshRef{}})
	}
	return out
}

// goonseshAlbum is one photo album in the overview: what its card shows.
type goonseshAlbum struct {
	AddedAtMs    int64         `json:"addedAtMs"`
	Cast         []goonseshRef `json:"cast"`
	ParentStudio *goonseshRef  `json:"parentStudio,omitempty"`
	ID           int           `json:"id"`
	Title        string        `json:"title"`
	Date         string        `json:"date,omitempty"`
	Studio       *goonseshRef  `json:"studio,omitempty"`
	ImageCount   int           `json:"imageCount"`
	Size         int64         `json:"size,omitempty"`
	ClipCount    int           `json:"clipCount,omitempty"`  // of ImageCount, how many are clips
	CoverImage   int           `json:"coverImage,omitempty"` // the first picture, for the card
	// Up to goonseshAlbumPreviewSize pictures from across the album, the cover first: the card's
	// slideshow.
	PreviewImages []int `json:"previewImages,omitempty"`
}

// The same linked scene that supplies an untitled album's name may also
// be the only source of its credits (goonseshAlbumNamed matches both).
func goonseshAlbumCard(ctx context.Context, repo models.Repository, g *models.Gallery) goonseshAlbum {
	album := goonseshAlbum{ID: g.ID, Cast: []goonseshRef{}}
	if !g.CreatedAt.IsZero() {
		album.AddedAtMs = g.CreatedAt.UnixMilli()
	}
	if g.Date != nil {
		album.Date = g.Date.String()
	}
	studioID := g.StudioID
	performers, _ := repo.Performer.FindByGalleryID(ctx, g.ID)
	var scene *models.Scene
	if g.Title == "" || studioID == nil || len(performers) == 0 {
		if scenes, err := repo.Scene.FindByGalleryID(ctx, g.ID); err == nil && len(scenes) > 0 {
			scene = scenes[0]
			if studioID == nil {
				studioID = scene.StudioID
			}
			if len(performers) == 0 {
				performers, _ = repo.Performer.FindBySceneID(ctx, scene.ID)
			}
		}
	}
	album.Title = goonseshGalleryTitle(ctx, repo, g, scene)
	for _, person := range performers {
		if person != nil {
			album.Cast = append(album.Cast, goonseshRef{ID: person.ID, Name: person.Name})
		}
	}
	if studioID != nil {
		if st, err := repo.Studio.Find(ctx, *studioID); err == nil && st != nil {
			album.Studio = &goonseshRef{ID: st.ID, Name: st.Name}
			if parent := goonseshParentStudio(ctx, repo, st); parent != nil {
				album.ParentStudio = &goonseshRef{ID: parent.ID, Name: parent.Name}
			}
		}
	}
	return album
}

const goonseshAlbumPreviewSize = 5

// goonseshAlbumPreview is an album's card slideshow: its pictures in order, as ids only, and of
// them the first and others evenly spread to the end — the whole album, not its first page.
func goonseshAlbumPreview(ctx context.Context, repo models.Repository, galleryID int) ([]int, int, int64) {
	sort, direction := "path", models.SortDirectionEnumAsc
	all := -1
	result, err := repo.Image.Query(ctx, models.ImageQueryOptions{
		QueryOptions: models.QueryOptions{
			FindFilter: &models.FindFilterType{PerPage: &all, Sort: &sort, Direction: &direction},
			Count:      true,
		},
		TotalSize: true,
		ImageFilter: &models.ImageFilterType{Galleries: &models.MultiCriterionInput{
			Value: []string{strconv.Itoa(galleryID)}, Modifier: models.CriterionModifierIncludes,
		}},
	})
	if err != nil || len(result.IDs) == 0 {
		return nil, 0, 0
	}
	n := len(result.IDs)
	out := []int{}
	// The picture the member chose for the card comes first (goonseshGalleryCover).
	chosen := 0
	if cover, err := repo.Image.CoverByGalleryID(ctx, galleryID); err == nil && cover != nil {
		chosen = cover.ID
		out = append(out, chosen)
	}
	last := -1
	for i := 0; i < goonseshAlbumPreviewSize && i < n && len(out) < goonseshAlbumPreviewSize; i++ {
		at := i * n / goonseshAlbumPreviewSize
		if at != last && result.IDs[at] != chosen {
			out = append(out, result.IDs[at])
		}
		last = at
	}
	return out, result.Count, int64(result.TotalSize)
}

// goonseshGalleryCover makes one of the album's pictures the one its card shows ({"imageId": 12};
// 0 gives the card its first picture back).
func goonseshGalleryCover(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			ImageID int `json:"imageId"`
		}
		galleryID, ok := goonseshGalleryID(r)
		if err := readGoonseshBody(r, &in); err != nil || !ok || in.ImageID < 0 {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
			return
		}
		found := true
		if err := txn.WithTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
			if in.ImageID == 0 {
				return repo.Gallery.ResetCover(ctx, galleryID)
			}
			image, err := repo.Image.Find(ctx, in.ImageID)
			if err != nil || image == nil {
				found = false
				return nil
			}
			if err := image.LoadGalleryIDs(ctx, repo.Image); err != nil {
				return err
			}
			found = false
			for _, id := range image.GalleryIDs.List() {
				found = found || id == galleryID
			}
			if !found {
				return nil
			}
			return repo.Gallery.SetCover(ctx, galleryID, in.ImageID)
		}); err != nil {
			writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if !found {
			writeGoonseshJSON(w, http.StatusNotFound, map[string]string{"error": "photo not in this album"})
			return
		}
		writeGoonseshJSON(w, http.StatusOK, map[string]int{"coverImage": in.ImageID})
	}
}

// The orders the album overview offers, by the names the page uses.
var goonseshAlbumSorts = map[string]struct {
	column    string
	direction models.SortDirectionEnum
}{
	"added":    {"created_at", models.SortDirectionEnumDesc},
	"released": {"date", models.SortDirectionEnumDesc},
	"title":    {"title", models.SortDirectionEnumAsc},
	"biggest":  {"images_count", models.SortDirectionEnumDesc},
	"random":   {"random", models.SortDirectionEnumAsc},
}

// goonseshAlbums is the overview of the member's photo albums (Stash's galleries with at least one
// picture), a page at a time: /goonsesh/api/galleries?page=1&per_page=24&sort=added&q=beach — with
// the scenes' filter (performer, studio and tag: any of a kind, all kinds together; a minimum
// rating and quality), ?found=1 for "Found on goonsesh" (only the albums with a picture a public
// post shows; the answer then says "found": true, which tells goonsesh this computer knows it), and
// ?match= for a picker's free text (goonsesh_match.go).
func goonseshAlbums(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		page, _ := strconv.Atoi(query.Get("page"))
		if page < 1 {
			page = 1
		}
		perPage, _ := strconv.Atoi(query.Get("per_page"))
		if perPage < 1 || perPage > 100 {
			perPage = 24
		}
		order, ok := goonseshAlbumSorts[query.Get("sort")]
		if !ok {
			order = goonseshAlbumSorts["added"]
		}
		column, direction := order.column, order.direction
		if query.Get("sort") == "random" {
			// The same seed on every page, so paging through a shuffle shows each album once.
			seed, err := strconv.ParseUint(query.Get("seed"), 10, 32)
			if err != nil {
				seed = 1
			}
			column = "random_" + strconv.FormatUint(seed, 10)
		}
		find := &models.FindFilterType{Page: &page, PerPage: &perPage, Sort: &column, Direction: &direction}
		shuffle := query.Get("shuffle_photos") == "1"
		var photos *photoShuffle
		if shuffle {
			first, all := 1, -1
			column = "id"
			find.Page, find.PerPage = &first, &all
		}
		if q := strings.TrimSpace(query.Get("q")); q != "" {
			find.Q = &q
		}
		filter := goonseshAlbumFilter(query)
		found := query.Get("found") == "1"
		out := []goonseshAlbum{}
		total := 0
		err := txn.WithReadTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
			if text := strings.TrimSpace(query.Get("match")); text != "" {
				find.Q = &text
				if m := goonseshMatchText(ctx, repo, text); m.named() {
					named := goonseshAlbumFilter(query)
					m.addToAlbums(named)
					zero := 0
					if _, n, err := repo.Gallery.Query(ctx, named, &models.FindFilterType{PerPage: &zero, Q: m.restQ()}); err == nil && n > 0 {
						filter, find.Q = named, m.restQ()
					}
				}
			}
			// The albums that hold a photo with the marks asked for.
			marked, err := goonseshPhotoMarksAsked(query).filter(ctx, repo)
			if err != nil {
				return err
			}
			filter.ImagesFilter = marked
			filter.SearchSceneTitle = true
			var galleries []*models.Gallery
			var count int
			if found {
				galleries, count, err = goonseshFoundAlbums(ctx, repo, filter, find)
			} else {
				galleries, count, err = repo.Gallery.Query(ctx, filter, find)
			}
			if err != nil {
				return err
			}
			if shuffle {
				photos, err = shuffleGalleryPhotos(ctx, repo, galleries, marked, query, page, perPage)
				return err
			}
			total = count
			for _, g := range galleries {
				if g == nil {
					continue
				}
				album := goonseshAlbumCard(ctx, repo, g)
				if preview, n, size := goonseshAlbumPreview(ctx, repo, g.ID); len(preview) > 0 {
					album.Size = size
					album.ImageCount, album.CoverImage, album.PreviewImages = n, preview[0], preview
					album.ClipCount = goonseshGalleryClipCount(ctx, repo, g.ID)
				}
				out = append(out, album)
			}
			return nil
		})
		if err != nil {
			writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if photos != nil {
			writeGoonseshJSON(w, http.StatusOK, photos)
			return
		}
		body := map[string]any{"galleries": out, "total": total, "page": page, "perPage": perPage}
		if found {
			body["found"] = true
		}
		if goonseshPhotoMarksAsked(query).any() {
			body["marks"] = true
		}
		writeGoonseshJSON(w, http.StatusOK, body)
	}
}

// goonseshFoundAlbums is one page of the albums overview with "Found on goonsesh": the albums with
// a picture a public post on goonsesh shows (goonsesh_posted_photos.go), with the overview's filter
// and sort. Those albums are looked up once from the found pictures; the filtered albums are then
// read in their order (only the id range the found ones span) and paged here, as the gallery's
// posted pictures are (goonseshGalleryImagesByPosted).
func goonseshFoundAlbums(ctx context.Context, repo models.Repository, filter *models.GalleryFilterType, find *models.FindFilterType) ([]*models.Gallery, int, error) {
	wanted := map[int]bool{}
	low, high := 0, 0
	for _, imageID := range goonseshPosted.foundImageIDs() {
		galleryIDs, err := repo.Image.GetGalleryIDs(ctx, imageID)
		if err != nil {
			return nil, 0, err
		}
		for _, id := range galleryIDs {
			wanted[id] = true
			if low == 0 || id < low {
				low = id
			}
			if id > high {
				high = id
			}
		}
	}
	if len(wanted) == 0 {
		return nil, 0, nil
	}
	narrowed := *filter
	narrowed.ID = &models.IntCriterionInput{Value: low, Value2: &high, Modifier: models.CriterionModifierBetween}
	first, all := 1, -1
	every := *find
	every.Page, every.PerPage = &first, &all
	galleries, _, err := repo.Gallery.Query(ctx, &narrowed, &every)
	if err != nil {
		return nil, 0, err
	}
	var kept []*models.Gallery
	for _, g := range galleries {
		if g != nil && wanted[g.ID] {
			kept = append(kept, g)
		}
	}
	page, perPage := 1, len(kept)
	if find.Page != nil {
		page = *find.Page
	}
	if find.PerPage != nil && *find.PerPage > 0 {
		perPage = *find.PerPage
	}
	start := min((page-1)*perPage, len(kept))
	return kept[start:min(start+perPage, len(kept))], len(kept), nil
}

func goonseshGalleryHandler(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.Atoi(chi.URLParam(r, "galleryId"))
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page < 1 {
			page = 1
		}
		perPage, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		if perPage < 1 || perPage > 120 {
			perPage = 60
		}
		if err != nil || id <= 0 {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad id"})
			return
		}
		var out goonseshGallery
		err = txn.WithReadTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
			g, err := repo.Gallery.Find(ctx, id)
			if err != nil || g == nil {
				return errors.New("not found")
			}
			out = goonseshGalleryMetaFor(ctx, repo, g)
			out.Page, out.PerPage = page, perPage
			// ?liked=1 / ?saved=1 / ?cum=1: only the photos so marked, and their number ("marks" says
			// this computer knows them).
			asked := goonseshPhotoMarksAsked(r.URL.Query())
			marked, err := asked.filter(ctx, repo)
			if err != nil {
				return err
			}
			out.Marks = asked.any()
			out.Images, out.ImageCount, err = goonseshGalleryImagesPosted(ctx, repo, g.ID, page, perPage, r.URL.Query().Get("posted"), marked)
			return err
		})
		if err != nil {
			writeGoonseshJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
			return
		}
		writeGoonseshJSON(w, http.StatusOK, out)
	}
}

// goonseshAlbumFilter is the overview's filter: albums with pictures, and the scenes' filter
// parameters where they apply to an album (performer, studio, tag, rating) — quality too, as the
// album's photos on average (their short side, as for a scene's picture).
func goonseshAlbumFilter(query url.Values) *models.GalleryFilterType {
	filter := &models.GalleryFilterType{ImageCount: &models.IntCriterionInput{Value: 0, Modifier: models.CriterionModifierGreaterThan}}
	if rating, _ := strconv.Atoi(query.Get("rating")); rating > 0 && rating <= 100 {
		filter.Rating100 = &models.IntCriterionInput{Value: rating - 1, Modifier: models.CriterionModifierGreaterThan}
	}
	if rung, _ := strconv.Atoi(query.Get("quality")); goonseshQualityFloor[rung] != "" {
		filter.AverageResolution = &models.ResolutionCriterionInput{Value: goonseshQualityFloor[rung], Modifier: models.CriterionModifierGreaterThan}
	}
	if query.Get("unorganized") == "1" {
		no := false
		filter.Organized = &no
	}
	// A filter names one missing field; several are several filters, each inside the one before
	// (the names' filter goes inside the last, goonseshAlbumNamed).
	gaps := &models.GalleryFilterType{}
	inner, any := gaps, false
	for _, gap := range goonseshAlbumGaps {
		if query.Get(gap.flag) != "1" {
			continue
		}
		missing := gap.missing
		if inner.IsMissing != nil {
			inner.And = &models.GalleryFilterType{}
			inner = inner.And
		}
		inner.IsMissing = &missing
		any = true
	}
	if any {
		goonseshAlbumAnd(filter, gaps)
	}
	// Last: it carries an "or" (the album's names or its video's), which takes no condition after it.
	goonseshAlbumNamed(filter, goonseshIDs(query["performer"]), goonseshIDs(query["studio"]), goonseshIDs(query["tag"]))
	return filter
}

// goonseshAlbumGaps: "show only what still needs something" for the albums — the videos' flags
// (goonseshSceneGaps) an album has a field for.
var goonseshAlbumGaps = []struct{ flag, missing string }{
	{"noperformer", "performers"},
	{"nostudio", "studio"},
	{"notag", "tags"},
	{"nolink", "url"},
}

// goonseshAlbumAnd adds a condition to an album filter, inside the ones it has.
func goonseshAlbumAnd(f *models.GalleryFilterType, more *models.GalleryFilterType) {
	tail := f
	for tail.And != nil {
		tail = tail.And
	}
	tail.And = more
}

// goonseshAlbumNamed narrows an album filter to the albums credited with these names, every kind
// given: on the album itself, or on the video it belongs to (the names of a photo
// set linked to its video, as "Thumbnails from photo sets" links them, are usually on the video
// only, and the album filter offered nothing). One rule for the album overview, its name lists and
// the photos on the screen, so what a list offers is what the photos match.
func goonseshAlbumNamed(f *models.GalleryFilterType, performers, studios, tags []string) {
	if len(performers)+len(studios)+len(tags) == 0 {
		return
	}
	own := &models.GalleryFilterType{}
	video := &models.SceneFilterType{}
	if len(performers) > 0 {
		own.Performers = &models.MultiCriterionInput{Value: performers, Modifier: models.CriterionModifierIncludes}
		video.Performers = &models.MultiCriterionInput{Value: performers, Modifier: models.CriterionModifierIncludes}
	}
	if len(studios) > 0 {
		own.Studios = goonseshStudios(studios)
		video.Studios = goonseshStudios(studios)
	}
	if len(tags) > 0 {
		own.Tags = &models.HierarchicalMultiCriterionInput{Value: tags, Modifier: models.CriterionModifierIncludes}
		video.Tags = &models.HierarchicalMultiCriterionInput{Value: tags, Modifier: models.CriterionModifierIncludes}
	}
	own.Or = &models.GalleryFilterType{ScenesFilter: video}
	goonseshAlbumAnd(f, own)
}

// goonseshAlbumCount is how many albums with pictures have a performer, studio or tag (the album
// filter's lists).
func goonseshAlbumCount(ctx context.Context, repo models.Repository, kind string, id int) int {
	ids := []string{strconv.Itoa(id)}
	filter := &models.GalleryFilterType{ImageCount: &models.IntCriterionInput{Value: 0, Modifier: models.CriterionModifierGreaterThan}}
	switch kind {
	case "performer":
		goonseshAlbumNamed(filter, ids, nil, nil)
	case "studio":
		goonseshAlbumNamed(filter, nil, ids, nil)
	default:
		goonseshAlbumNamed(filter, nil, nil, ids)
	}
	zero := 0
	_, n, err := repo.Gallery.Query(ctx, filter, &models.FindFilterType{PerPage: &zero})
	if err != nil {
		return 0
	}
	return n
}
