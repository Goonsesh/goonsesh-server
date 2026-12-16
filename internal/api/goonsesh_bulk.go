package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

// Many videos at once — what makes tidying a real library possible: the videos picked on a page get
// the same performer, category or studio (added or taken off), the same rating, or are marked
// organized, in one go.

const goonseshBulkMax = 500

// goonseshBulkEdit is POST /goonsesh/api/scenes/edit's body.
type goonseshBulkEdit struct {
	IDs []int `json:"ids"`
	// Like the tag panel's changes, each for every video: {"action": "add"|"remove",
	// "type": "performer"|"tag"|"studio", "id" or "name"}.
	Changes   []goonseshCreditChange `json:"changes"`
	Rating    *int                   `json:"rating"` // 0 takes it off, 1–100 sets it
	Organized *bool                  `json:"organized"`
}

// goonseshBulkPartial turns the changes into one update for every video: names are looked up (or
// made) once.
func goonseshBulkPartial(ctx context.Context, repo models.Repository, in goonseshBulkEdit) (models.ScenePartial, error) {
	partial := models.NewScenePartial()
	var addPerformers, removePerformers, addTags, removeTags []int
	for _, change := range in.Changes {
		if change.Action != "add" && change.Action != "remove" {
			return partial, errors.New("unknown action")
		}
		switch change.Type {
		case "performer", "tag":
			id, err := goonseshCreditID(ctx, repo, change.Type, change.ID, change.Name)
			if err != nil {
				return partial, err
			}
			switch {
			case change.Type == "performer" && change.Action == "add":
				addPerformers = append(addPerformers, id)
			case change.Type == "performer":
				removePerformers = append(removePerformers, id)
			case change.Action == "add":
				addTags = append(addTags, id)
			default:
				removeTags = append(removeTags, id)
			}
		case "studio":
			// Applied for each video in applyBulkCredits.
			continue
		default:
			return partial, errors.New("unknown type")
		}
	}
	// One update adds or takes off, not both: a request that does both of a kind is two requests.
	if (len(addPerformers) > 0 && len(removePerformers) > 0) || (len(addTags) > 0 && len(removeTags) > 0) {
		return partial, errors.New("add and remove in one request")
	}
	if len(addPerformers) > 0 {
		partial.PerformerIDs = &models.UpdateIDs{IDs: addPerformers, Mode: models.RelationshipUpdateModeAdd}
	} else if len(removePerformers) > 0 {
		partial.PerformerIDs = &models.UpdateIDs{IDs: removePerformers, Mode: models.RelationshipUpdateModeRemove}
	}
	if len(addTags) > 0 {
		partial.TagIDs = &models.UpdateIDs{IDs: addTags, Mode: models.RelationshipUpdateModeAdd}
	} else if len(removeTags) > 0 {
		partial.TagIDs = &models.UpdateIDs{IDs: removeTags, Mode: models.RelationshipUpdateModeRemove}
	}
	if in.Rating != nil {
		switch {
		case *in.Rating == 0:
			partial.Rating = models.NewOptionalIntPtr(nil)
		case *in.Rating >= 1 && *in.Rating <= 100:
			partial.Rating = models.NewOptionalInt(*in.Rating)
		default:
			return partial, errors.New("rating out of range")
		}
	}
	if in.Organized != nil {
		partial.Organized = models.NewOptionalBool(*in.Organized)
	}
	return partial, nil
}

// Studios are per-video, unlike the common changes. Apply each before
// reading the next so even a batch of several studio credits is additive.
func applyBulkCredits(ctx context.Context, repo models.Repository, id int, partial models.ScenePartial, changes []goonseshCreditChange) error {
	apply := func() error {
		if err := goonseshShareWithAlbums(ctx, repo, id, partial); err != nil {
			return err
		}
		_, err := repo.Scene.UpdatePartial(ctx, id, partial)
		return err
	}
	for _, change := range changes {
		if change.Type != "studio" {
			continue
		}
		if partial.StudioID.Set {
			if err := apply(); err != nil {
				return err
			}
			partial = models.NewScenePartial()
		}
		if err := changeSceneStudio(ctx, repo, id, change, &partial); err != nil {
			return err
		}
	}
	return apply()
}

// goonseshScenesEdit: POST /goonsesh/api/scenes/edit — the same change for every video named. All
// of them or none: a video that is not there fails the lot, so the page never shows half a change.
func goonseshScenesEdit(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in goonseshBulkEdit
		if err := readGoonseshBulk(r, &in); err != nil || len(in.IDs) == 0 || len(in.IDs) > goonseshBulkMax ||
			(len(in.Changes) == 0 && in.Rating == nil && in.Organized == nil) || len(in.Changes) > 20 {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
			return
		}
		changed := 0
		err := txn.WithTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
			partial, err := goonseshBulkPartial(ctx, repo, in)
			if err != nil {
				return err
			}
			seen := map[int]bool{}
			for _, id := range in.IDs {
				if id <= 0 || seen[id] {
					continue
				}
				seen[id] = true
				if err := applyBulkCredits(ctx, repo, id, partial, in.Changes); err != nil {
					return err
				}
				changed++
			}
			return nil
		})
		if err != nil {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "Couldn't change these videos: " + err.Error()})
			return
		}
		writeGoonseshJSON(w, http.StatusOK, map[string]int{"changed": changed})
	}
}
