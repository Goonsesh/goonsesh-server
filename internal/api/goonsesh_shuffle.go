package api

import (
	"context"
	"github.com/stashapp/stash/pkg/models"
	"math/rand"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

type shuffleImage struct {
	goonseshGalleryImage
	GalleryID int `json:"galleryId"`
}
type photoShuffle struct {
	ShufflePhotos bool            `json:"shufflePhotos"`
	Total         int             `json:"total"`
	AlbumCount    int             `json:"albumCount"`
	Images        []shuffleImage  `json:"images"`
	Galleries     []goonseshAlbum `json:"galleries"`
}

// Shuffle unique image IDs before pagination. Only resolve files and album
// metadata for this page, even when thousands of albums match.
func shuffleGalleryPhotos(ctx context.Context, repo models.Repository, galleries []*models.Gallery, marked *models.ImageFilterType, query url.Values, page, size int) (*photoShuffle, error) {
	out := &photoShuffle{ShufflePhotos: true, Images: []shuffleImage{}, Galleries: []goonseshAlbum{}}
	excluded := map[int]bool{}
	for _, v := range strings.Split(query.Get("exclude"), ",") {
		id, _ := strconv.Atoi(v)
		excluded[id] = true
	}
	albums := map[int]*models.Gallery{}
	var keys []string
	for _, g := range galleries {
		if g != nil && !excluded[g.ID] {
			albums[g.ID] = g
			keys = append(keys, strconv.Itoa(g.ID))
		}
	}
	out.AlbumCount = len(keys)
	if len(keys) == 0 {
		return out, nil
	}
	var ids []int
	if store, ok := repo.Image.(interface {
		GalleryPhotoIDs(context.Context, []int) ([]int, error)
	}); ok && marked == nil {
		galleryIDs := make([]int, 0, len(albums))
		for id := range albums {
			galleryIDs = append(galleryIDs, id)
		}
		var err error
		ids, err = store.GalleryPhotoIDs(ctx, galleryIDs)
		if err != nil {
			return nil, err
		}
	} else {
		if marked == nil {
			marked = &models.ImageFilterType{}
		}
		marked.Galleries = &models.MultiCriterionInput{Value: keys, Modifier: models.CriterionModifierIncludes}
		all, column := -1, "id"
		result, err := repo.Image.Query(ctx, models.ImageQueryOptions{QueryOptions: models.QueryOptions{FindFilter: &models.FindFilterType{PerPage: &all, Sort: &column}}, ImageFilter: marked})
		if err != nil {
			return nil, err
		}
		ids = result.IDs
	}
	out.Total = len(ids)
	if len(ids) == 0 || page-1 > (len(ids)-1)/size {
		return out, nil
	}
	sort.Ints(ids)
	seed, _ := strconv.ParseUint(query.Get("seed"), 10, 32)
	rand.New(rand.NewSource(int64(seed))).Shuffle(len(ids), func(i, j int) { ids[i], ids[j] = ids[j], ids[i] })
	start := (page - 1) * size
	images, err := repo.Image.FindMany(ctx, ids[start:min(start+size, len(ids))])
	if err != nil {
		return nil, err
	}
	seen := map[int]bool{}
	tags := goonseshPhotoMarkTagsOf(ctx, repo)
	for _, img := range images {
		if img == nil {
			continue
		}
		links, err := repo.Image.GetGalleryIDs(ctx, img.ID)
		if err != nil {
			return nil, err
		}
		sort.Ints(links)
		for _, id := range links {
			if albums[id] == nil {
				continue
			}
			if !seen[id] {
				out.Galleries = append(out.Galleries, goonseshAlbumCard(ctx, repo, albums[id]))
				seen[id] = true
			}
			item := goonseshGalleryImage{ID: img.ID, Title: img.Title}
			if img.LoadPrimaryFile(ctx, repo.File) == nil {
				item = goonseshGalleryItem(img)
			}
			tags.mark(ctx, repo, img, &item)
			out.Images = append(out.Images, shuffleImage{item, id})
			break
		}
	}
	return out, nil
}
