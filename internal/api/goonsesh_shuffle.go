package api

import (
	"cmp"
	"context"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/stashapp/stash/pkg/models"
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

// shuffleIDs puts the photos in the order of a number drawn from the seed and their own ID. A photo
// added or unliked while the member scrolls moves the ones after it by one place; with the whole
// set shuffled at once it gave every one of them another place, so photos came twice or never.
func shuffleIDs(ids []int, seed uint64) {
	type drawn struct {
		rank uint64
		id   int
	}
	order := make([]drawn, len(ids))
	for i, id := range ids {
		// splitmix64
		x := (seed<<32 ^ uint64(id)) + 0x9e3779b97f4a7c15
		x = (x ^ x>>30) * 0xbf58476d1ce4e5b9
		x = (x ^ x>>27) * 0x94d049bb133111eb
		order[i] = drawn{x ^ x>>31, id}
	}
	slices.SortFunc(order, func(a, b drawn) int { return cmp.Or(cmp.Compare(a.rank, b.rank), cmp.Compare(a.id, b.id)) })
	for i, one := range order {
		ids[i] = one.id
	}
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
	for _, g := range galleries {
		if g != nil && !excluded[g.ID] {
			albums[g.ID] = g
		}
	}
	out.AlbumCount = len(albums)
	if len(albums) == 0 {
		return out, nil
	}
	store, ok := repo.Image.(interface {
		GalleryPhotoIDs(context.Context, []int) ([]int, error)
	})
	if !ok {
		return nil, errors.New("the library cannot shuffle its photos")
	}
	galleryIDs := make([]int, 0, len(albums))
	for id := range albums {
		galleryIDs = append(galleryIDs, id)
	}
	ids, err := store.GalleryPhotoIDs(ctx, galleryIDs)
	if err != nil {
		return nil, err
	}
	if marked != nil {
		// The marked photos of the whole library, then those in these albums: asked for together,
		// thousands of albums took the database minutes.
		all, column := -1, "id"
		result, err := repo.Image.Query(ctx, models.ImageQueryOptions{QueryOptions: models.QueryOptions{FindFilter: &models.FindFilterType{PerPage: &all, Sort: &column}}, ImageFilter: marked})
		if err != nil {
			return nil, err
		}
		member := make(map[int]bool, len(ids))
		for _, id := range ids {
			member[id] = true
		}
		ids = slices.DeleteFunc(result.IDs, func(id int) bool { return !member[id] })
	}
	out.Total = len(ids)
	if len(ids) == 0 || page-1 > (len(ids)-1)/size {
		return out, nil
	}
	seed, _ := strconv.ParseUint(query.Get("seed"), 10, 32)
	shuffleIDs(ids, seed)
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
		slices.Sort(links)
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
