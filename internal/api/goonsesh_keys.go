package api

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/stashapp/stash/pkg/models"
)

// One grid of two libraries: goonsesh.com shows the member's videos here and those it hosts itself
// (Goonsesh Cloud) as ONE list. It merges the two in the page, so each library hands over its order
// cheaply — the first N scenes of a view as ids and the value they are ordered by (?keys=1) — and then
// the cards of just the ones on screen (?ids=…).

const (
	goonseshKeysDefault = 1000
	goonseshKeysMax     = 5000
	goonseshIDsMax      = 100
)

// goonseshKey is one scene's place in a view: its id and what the view is ordered by.
type goonseshKey struct {
	ID int `json:"id"`
	K  any `json:"k"`
}

// goonseshKeyLimit reads ?limit= for ?keys=1: how many of the view's first scenes to answer.
func goonseshKeyLimit(raw string) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < 1 {
		return goonseshKeysDefault
	}
	if n > goonseshKeysMax {
		return goonseshKeysMax
	}
	return n
}

// goonseshSortNeedsFile: the orders whose value lives on the file (its length, its size) — and the
// title, which is the file's name while a scene has none.
func goonseshSortNeedsFile(sort string) bool {
	switch sort {
	case "longest", "shortest", "biggest", "title":
		return true
	}
	return false
}

// goonseshSortKey is the value a view is ordered by, for one scene at `position` in it — what the page
// compares when it merges two libraries' lists. `file` may be nil (an order that does not need it).
func goonseshSortKey(sort string, position int, scene *models.Scene, file *models.VideoFile) any {
	switch sort {
	case "released":
		if scene.Date != nil {
			return scene.Date.String()
		}
		return ""
	case "longest", "shortest":
		if file != nil {
			return file.Duration
		}
		return 0.0
	case "biggest":
		if file != nil {
			return file.Size
		}
		return int64(0)
	case "title":
		title := scene.Title
		if title == "" && file != nil {
			title = strings.TrimSuffix(file.Basename, filepath.Ext(file.Basename))
		}
		return title
	case "rating":
		if scene.Rating != nil {
			return *scene.Rating
		}
		return 0
	case "random":
		return position
	default: // added
		return scene.CreatedAt.UnixMilli()
	}
}

// goonseshKeysFor answers ?keys=1 for scenes already in their view's order.
func goonseshKeysFor(ctx context.Context, repo models.Repository, sort string, scenes []*models.Scene) []goonseshKey {
	out := make([]goonseshKey, 0, len(scenes))
	withFile := goonseshSortNeedsFile(sort)
	for i, scene := range scenes {
		var file *models.VideoFile
		if withFile {
			if err := scene.LoadPrimaryFile(ctx, repo.File); err == nil {
				file = scene.Files.Primary()
			}
		}
		out = append(out, goonseshKey{ID: scene.ID, K: goonseshSortKey(sort, i, scene, file)})
	}
	return out
}

// goonseshScenesByID answers ?ids=3,9,12: the cards of exactly those scenes, in that order, the
// missing ones left out.
func goonseshScenesByID(ctx context.Context, repo models.Repository, raw []string) ([]goonseshScene, error) {
	var ids []int
	for _, value := range goonseshIDs(raw) {
		if id, err := strconv.Atoi(value); err == nil {
			ids = append(ids, id)
		}
		if len(ids) == goonseshIDsMax {
			break
		}
	}
	out := []goonseshScene{}
	if len(ids) == 0 {
		return out, nil
	}
	found, err := repo.Scene.FindByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	byID := make(map[int]*models.Scene, len(found))
	for _, scene := range found {
		if scene != nil {
			byID[scene.ID] = scene
		}
	}
	for _, id := range ids {
		if scene := byID[id]; scene != nil {
			out = append(out, goonseshSceneFor(ctx, repo, scene))
		}
	}
	return out, nil
}
