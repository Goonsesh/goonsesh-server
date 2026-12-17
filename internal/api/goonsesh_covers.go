package api

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"math/rand/v2"
	"strconv"
	"strings"

	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/pkg/logger"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

// A video's thumbnail from its photos: a video with a photo set gets one of the set's photos as its
// cover, unless its owner has chosen one. The photo is landscape and comes from the last third of the
// set, picked at random once (a set's first pictures are the less interesting ones).
//
// The scene itself remembers, in a custom field:
//
//	"member"     its owner chose the cover: nothing here touches it again
//	"photo:61"   the cover is that photo
//	"none:12"    its 12 photos had none that would do: looked at again when their number changes
//
// No field yet: a cover of another size than the video was not made by the scan (Stash makes them at
// the video's own size), so it counts as the owner's. That is how a picture or a photo set before this
// existed is told apart; a frame picked before it cannot be.
const (
	goonseshCoverField    = "goonsesh_cover"
	goonseshCoverByMember = "member"
	goonseshCoverPhoto    = "photo:"
	goonseshCoverNone     = "none:"

	// Narrower than this a photo looks worse on a card than the frame it would replace.
	goonseshCoverMinWidth = 640
)

// goonseshCoverChoices are the photos of a set (in its order) a cover may be taken from: the landscape
// ones of its last third. When the last third has none: the last third of the landscape ones it has.
// Never a clip: its still is no photo of the owner's.
func goonseshCoverChoices(photos []goonseshGalleryImage) []int {
	var landscape, lastThird []int
	start := len(photos) * 2 / 3
	for i, photo := range photos {
		if photo.Clip || photo.Width <= photo.Height || photo.Width < goonseshCoverMinWidth {
			continue
		}
		landscape = append(landscape, photo.ID)
		if i >= start {
			lastThird = append(lastThird, photo.ID)
		}
	}
	if len(lastThird) > 0 {
		return lastThird
	}
	return landscape[len(landscape)*2/3:]
}

// goonseshCoverIsOwnersSize: a cover the scan cannot have made. Both sides count: a photo picked as a
// cover is scaled to 1920 wide, as wide as a 1080p video. A rotated video can come out either way.
func goonseshCoverIsOwnersSize(coverWidth, coverHeight, videoWidth, videoHeight int) bool {
	near := func(a, b int) bool { return a-b <= 2 && b-a <= 2 }
	same := near(coverWidth, videoWidth) && near(coverHeight, videoHeight)
	turned := near(coverWidth, videoHeight) && near(coverHeight, videoWidth)
	return !same && !turned
}

func goonseshCoverIsOwners(ctx context.Context, repo models.Repository, scene *models.Scene) bool {
	cover, err := repo.Scene.GetCover(ctx, scene.ID)
	if err != nil || len(cover) == 0 {
		return false
	}
	size, _, err := image.DecodeConfig(bytes.NewReader(cover))
	if err != nil {
		return false
	}
	if err := scene.LoadPrimaryFile(ctx, repo.File); err != nil {
		return false
	}
	file := scene.Files.Primary()
	if file == nil {
		return false
	}
	return goonseshCoverIsOwnersSize(size.Width, size.Height, file.Width, file.Height)
}

func goonseshCoverMark(fields map[string]interface{}) string {
	mark, _ := fields[goonseshCoverField].(string)
	return mark
}

// goonseshCoverSettled: a mark that takes no second look.
func goonseshCoverSettled(mark string) bool {
	return mark == goonseshCoverByMember || strings.HasPrefix(mark, goonseshCoverPhoto)
}

// goonseshSceneCoverBy says who gave a scene its cover: "member", "photo", or "" for the scan's own
// frame (a cover from before the mark, at another size than the video, counts as the owner's).
func goonseshSceneCoverBy(ctx context.Context, repo models.Repository, scene *models.Scene) string {
	fields, err := repo.Scene.GetCustomFields(ctx, scene.ID)
	if err != nil {
		return ""
	}
	mark := goonseshCoverMark(fields)
	switch {
	case mark == goonseshCoverByMember:
		return goonseshCoverByMember
	case strings.HasPrefix(mark, goonseshCoverPhoto):
		return "photo"
	case mark == "" && goonseshCoverIsOwners(ctx, repo, scene):
		return goonseshCoverByMember
	}
	return ""
}

// goonseshSceneCoverIsMembers remembers that the owner chose this scene's cover.
func goonseshSceneCoverIsMembers(ctx context.Context, repo models.Repository, sceneID int) error {
	return repo.Scene.SetCustomFields(ctx, sceneID, models.CustomFieldsInput{
		Partial: map[string]interface{}{goonseshCoverField: goonseshCoverByMember},
	})
}

// goonseshCoverLook decides what a scene's cover should be: the photo to take it from (0: none), and
// the mark to leave ("": as it is).
func goonseshCoverLook(ctx context.Context, repo models.Repository, sceneID int) (int, string, error) {
	scene, err := repo.Scene.Find(ctx, sceneID)
	if err != nil || scene == nil {
		return 0, "", err
	}
	fields, err := repo.Scene.GetCustomFields(ctx, sceneID)
	if err != nil {
		return 0, "", err
	}
	mark := goonseshCoverMark(fields)
	if goonseshCoverSettled(mark) {
		return 0, "", nil
	}
	if mark == "" && goonseshCoverIsOwners(ctx, repo, scene) {
		return 0, goonseshCoverByMember, nil
	}
	galleries, err := repo.Gallery.FindBySceneID(ctx, sceneID)
	if err != nil {
		return 0, "", err
	}
	total, photoID := 0, 0
	for _, gallery := range galleries {
		if gallery == nil {
			continue
		}
		photos, _, err := goonseshGalleryImages(ctx, repo, gallery.ID, 1, -1)
		if err != nil {
			return 0, "", err
		}
		total += len(photos)
		if choices := goonseshCoverChoices(photos); photoID == 0 && len(choices) > 0 {
			photoID = choices[rand.IntN(len(choices))]
		}
	}
	if photoID > 0 {
		return photoID, goonseshCoverPhoto + strconv.Itoa(photoID), nil
	}
	return 0, goonseshCoverNone + strconv.Itoa(total), nil
}

// goonseshAutoCover gives one scene its cover from its photos, if that is what it is due. Its own
// transactions: decoding a photo is too slow to hold the database for.
func goonseshAutoCover(ctx context.Context, repo models.Repository, sceneID int) error {
	_, generate := config.GetInstance().GoonseshScanOptions()
	if !generate.ScanGenerateCovers || !goonseshBoard.coversFromPhotos() {
		return nil
	}
	var photoID int
	var mark string
	if err := txn.WithReadTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
		var err error
		photoID, mark, err = goonseshCoverLook(ctx, repo, sceneID)
		return err
	}); err != nil {
		return err
	}
	if mark == "" {
		return nil
	}
	var cover []byte
	if photoID > 0 {
		var err error
		if cover, err = goonseshLibraryPhoto(ctx, repo, photoID); err != nil {
			return fmt.Errorf("photo %d: %w", photoID, err)
		}
	}
	return txn.WithTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
		if cover != nil {
			if err := repo.Scene.UpdateCover(ctx, sceneID, cover); err != nil {
				return err
			}
			// A new cover is a new updated_at, which is what names the cached grid cover (/thumb).
			if _, err := repo.Scene.UpdatePartial(ctx, sceneID, models.NewScenePartial()); err != nil {
				return err
			}
		}
		return repo.Scene.SetCustomFields(ctx, sceneID, models.CustomFieldsInput{
			Partial: map[string]interface{}{goonseshCoverField: mark},
		})
	})
}

// goonseshCoversDue are the scenes with a photo set whose cover is not settled: never looked at, or
// "none" with another number of photos by now.
func goonseshCoversDue(ctx context.Context, repo models.Repository) ([]int, error) {
	var due []int
	err := txn.WithReadTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
		all := -1
		result, err := repo.Scene.Query(ctx, models.SceneQueryOptions{
			QueryOptions: models.QueryOptions{FindFilter: &models.FindFilterType{PerPage: &all}},
			SceneFilter:  &models.SceneFilterType{Galleries: &models.MultiCriterionInput{Modifier: models.CriterionModifierNotNull}},
		})
		if err != nil {
			return err
		}
		if len(result.IDs) == 0 {
			return nil
		}
		marks, err := repo.Scene.GetCustomFieldsBulk(ctx, result.IDs)
		if err != nil {
			return err
		}
		for i, id := range result.IDs {
			mark := goonseshCoverMark(marks[i])
			if goonseshCoverSettled(mark) {
				continue
			}
			if strings.HasPrefix(mark, goonseshCoverNone) && mark == goonseshCoverNone+strconv.Itoa(goonseshScenePhotoCount(ctx, repo, id)) {
				continue
			}
			due = append(due, id)
		}
		return nil
	})
	return due, err
}

func goonseshScenePhotoCount(ctx context.Context, repo models.Repository, sceneID int) int {
	galleries, err := repo.Gallery.FindBySceneID(ctx, sceneID)
	if err != nil {
		return 0
	}
	total := 0
	for _, gallery := range galleries {
		if gallery != nil {
			_, count, _ := goonseshGalleryImages(ctx, repo, gallery.ID, 1, 0)
			total += count
		}
	}
	return total
}

// goonseshAutoCovers is the pipeline's step: every scene in `due`. One that fails is looked at again
// next time and holds up nothing.
func goonseshAutoCovers(ctx context.Context, repo models.Repository, due []int, progress func(float64)) {
	for i, sceneID := range due {
		if err := goonseshAutoCover(ctx, repo, sceneID); err != nil {
			logger.Warnf("goonsesh: cover of scene %d from its photos: %v", sceneID, err)
		}
		progress(float64(i+1) / float64(len(due)))
	}
}
