package api

import (
	"context"

	"github.com/stashapp/stash/internal/goonsesh"
	"github.com/stashapp/stash/pkg/logger"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

// Photo sets find their video by name. After a scan, every album that is under no video yet — a
// picture folder or a zip — is put under the video it is named after (goonsesh.VideoForPhotoSet:
// "105976" and "BLACKED_105976_2160P.mp4", or a folder "photos" beside the only video of its
// folder), the same way a metadata file or the member does it (goonseshLinkAlbum).
//
// Once per photo set: a set that was put with a video by its name is remembered, so a member who
// takes it away again does not find it back after the next scan. A set that fits no video, or two,
// is looked at again with every scan — its video may come later.

func (imp *goonseshImporter) matchPhotoSets(ctx context.Context, repo models.Repository) int {
	type pair struct {
		gallery, scene int
		path           string
	}
	var pairs []pair
	err := txn.WithReadTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
		galleries, err := repo.Gallery.All(ctx)
		if err != nil {
			return err
		}
		var open []*models.Gallery
		for _, g := range galleries {
			if g == nil || g.Path == "" {
				continue
			}
			imp.mu.Lock()
			done := imp.state.Matched[g.Path]
			imp.mu.Unlock()
			if done {
				continue
			}
			if err := g.LoadSceneIDs(ctx, repo.Gallery); err != nil {
				return err
			}
			if len(g.SceneIDs.List()) == 0 {
				open = append(open, g)
			}
		}
		if len(open) == 0 {
			return nil
		}
		scenes, err := repo.Scene.All(ctx)
		if err != nil {
			return err
		}
		byPath := map[string]int{}
		videos := make([]string, 0, len(scenes))
		for _, scene := range scenes {
			if scene != nil && scene.Path != "" {
				byPath[scene.Path] = scene.ID
				videos = append(videos, scene.Path)
			}
		}
		for _, g := range open {
			if video := goonsesh.VideoForPhotoSet(g.Path, videos); video != "" {
				pairs = append(pairs, pair{gallery: g.ID, scene: byPath[video], path: g.Path})
			}
		}
		return nil
	})
	if err != nil {
		logger.Warnf("[goonsesh] photo sets: %v", err)
		return 0
	}
	linked := 0
	for _, p := range pairs {
		if ctx.Err() != nil {
			break
		}
		err := txn.WithTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
			return goonseshLinkAlbum(ctx, repo, p.gallery, p.scene, true)
		})
		if err != nil {
			logger.Warnf("[goonsesh] photo sets: %s: %v", p.path, err)
			continue
		}
		linked++
		imp.mu.Lock()
		if imp.state.Matched == nil {
			imp.state.Matched = map[string]bool{}
		}
		imp.state.Matched[p.path] = true
		imp.mu.Unlock()
	}
	if linked > 0 {
		imp.save()
		logger.Infof("[goonsesh] photo sets: %d put with the video they are named after", linked)
	}
	return linked
}
