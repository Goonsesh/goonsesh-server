package api

import (
	"context"
	"fmt"
	"testing"

	"github.com/stashapp/stash/pkg/models"
)

// An album under a video carries the video's source links too (the same footage): after its own,
// each once, and VideoURLs names the video's.
func TestAnAlbumCarriesItsVideosSourceLinks(t *testing.T) {
	lib := newCoverLibrary(t)
	scene := lib.scene(0)
	album := lib.gallery(scene)
	lib.photos(album, [2]int{1600, 900})
	const own, shared, video = "https://studio.test/sets/poolside", "https://studio.test/both", "https://studio.test/scenes/poolside"
	lib.write(func(ctx context.Context) error {
		if _, err := lib.repo.Scene.UpdatePartial(ctx, scene, models.ScenePartial{
			URLs: &models.UpdateStrings{Values: []string{shared, video}, Mode: models.RelationshipUpdateModeSet},
		}); err != nil {
			return err
		}
		_, err := lib.repo.Gallery.UpdatePartial(ctx, album, models.GalleryPartial{
			URLs: &models.UpdateStrings{Values: []string{own, shared}, Mode: models.RelationshipUpdateModeSet},
		})
		return err
	})

	var meta goonseshGallery
	lib.write(func(ctx context.Context) error {
		g, err := lib.repo.Gallery.Find(ctx, album)
		if err != nil {
			return err
		}
		meta = goonseshGalleryMetaFor(ctx, lib.repo, g)
		return nil
	})
	if got := fmt.Sprint(meta.URLs); got != fmt.Sprint([]string{own, shared, video}) {
		t.Errorf("urls %s, want the album's own, then the video's it lacks", got)
	}
	if got := fmt.Sprint(meta.VideoURLs); got != fmt.Sprint([]string{video}) {
		t.Errorf("videoUrls %s, want only the video's link the album lacks", got)
	}
}
