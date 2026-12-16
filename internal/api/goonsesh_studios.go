package api

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/stashapp/stash/pkg/models"
)

// Keep Stash's native studio as the primary credit. Additional credits use
// scene custom fields keyed by studio ID so a rename never changes the link.
// The field index also lets SQLite find the videos of a secondary studio.
const studioFieldPrefix = "goonsesh_studio_"

func studioField(id int) string { return studioFieldPrefix + strconv.Itoa(id) }

func directStudios(ctx context.Context, repo models.Repository, scene *models.Scene) ([]int, error) {
	fields, err := repo.Scene.GetCustomFields(ctx, scene.ID)
	if err != nil {
		return nil, err
	}
	var ids []int
	for field := range fields {
		suffix, ok := strings.CutPrefix(field, studioFieldPrefix)
		if !ok {
			continue
		}
		id, err := strconv.Atoi(suffix)
		if err == nil && id > 0 && studioField(id) == field && (scene.StudioID == nil || id != *scene.StudioID) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	if scene.StudioID != nil {
		ids = append([]int{*scene.StudioID}, ids...)
	}
	return ids, nil
}

// Read within the write transaction, even if a different tab changed the
// primary studio since the scene was loaded. Only promote an existing studio.
func changeSceneStudio(ctx context.Context, repo models.Repository, sceneID int, change goonseshCreditChange, partial *models.ScenePartial) error {
	scene, err := repo.Scene.Find(ctx, sceneID)
	if err != nil {
		return err
	}
	if scene == nil {
		return errors.New("video not found")
	}
	ids, err := directStudios(ctx, repo, scene)
	if err != nil {
		return err
	}
	if change.Action == "add" {
		id, err := goonseshCreditID(ctx, repo, "studio", change.ID, change.Name)
		if err != nil {
			return err
		}
		if slices.Contains(ids, id) {
			return nil
		}
		studio, err := repo.Studio.Find(ctx, id)
		if err != nil {
			return err
		}
		if studio == nil {
			return errors.New("studio not found")
		}
		if scene.StudioID == nil {
			partial.StudioID = models.NewOptionalInt(id)
			return nil
		}
		for _, other := range ids {
			existing, err := repo.Studio.Find(ctx, other)
			if err != nil {
				return err
			}
			if existing != nil && existing.ParentID != nil && *existing.ParentID == id {
				return nil
			}
		}
		return repo.Scene.SetCustomFields(ctx, sceneID, models.CustomFieldsInput{Partial: map[string]interface{}{studioField(id): true}})
	}
	id := change.ID
	if id == 0 && strings.TrimSpace(change.Name) != "" {
		studio, err := repo.Studio.FindByName(ctx, cleanGoonseshName(change.Name), true)
		if err != nil || studio == nil {
			return err
		}
		id = studio.ID
	}
	if id == 0 && scene.StudioID != nil {
		id = *scene.StudioID
	}
	if !slices.Contains(ids, id) {
		return nil
	}
	remove := []string{studioField(id)}
	if scene.StudioID != nil && id == *scene.StudioID {
		partial.StudioID = models.NewOptionalIntPtr(nil)
		for _, next := range ids[1:] {
			studio, err := repo.Studio.Find(ctx, next)
			if err != nil {
				return err
			}
			remove = append(remove, studioField(next))
			if studio != nil {
				partial.StudioID = models.NewOptionalInt(next)
				break
			}
		}
	}
	return repo.Scene.SetCustomFields(ctx, sceneID, models.CustomFieldsInput{Remove: remove})
}

func sceneStudioRefs(ctx context.Context, repo models.Repository, scene *models.Scene, links bool) ([]goonseshRef, *goonseshRef) {
	ids, err := directStudios(ctx, repo, scene)
	if err != nil && scene.StudioID != nil {
		ids = []int{*scene.StudioID}
	}
	refs := []goonseshRef{}
	seen := map[int]bool{}
	var parents []*models.Studio
	var firstParent *goonseshRef
	add := func(studio *models.Studio, inherited bool) goonseshRef {
		ref := goonseshRef{ID: studio.ID, Name: studio.Name, Inherited: inherited}
		if links {
			_ = studio.LoadStashIDs(ctx, repo.Studio)
			ref.GoonseshID = goonseshIDOf(studio.StashIDs.List())
		}
		if !seen[studio.ID] {
			refs = append(refs, ref)
			seen[studio.ID] = true
		}
		return ref
	}
	for _, id := range ids {
		studio, err := repo.Studio.Find(ctx, id)
		if err != nil || studio == nil {
			continue
		}
		add(studio, false)
		parents = append(parents, goonseshParentStudio(ctx, repo, studio))
	}
	for i, parent := range parents {
		if parent == nil {
			continue
		}
		ref := add(parent, true)
		if i == 0 {
			firstParent = &ref
		}
	}
	return refs, firstParent
}
