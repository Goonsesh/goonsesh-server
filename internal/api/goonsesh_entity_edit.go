package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/performer"
	"github.com/stashapp/stash/pkg/studio"
	"github.com/stashapp/stash/pkg/tag"
	"github.com/stashapp/stash/pkg/txn"
)

// Looking after the library's names from goonsesh's pages: a performer, studio or category gets
// another name, other names it goes by, a description and a picture; two that are the same person
// (or category) become one; and one that is not needed leaves the library — its videos stay and lose
// only that credit. The library's own marks ("Goonsesh: Favorite", …) are not names to edit.

type goonseshEntityEdit struct {
	Name    *string   `json:"name"`
	Aliases *[]string `json:"aliases"`
	Details *string   `json:"details"`
	// A picture as a data URL; "" takes the picture off.
	Image *string `json:"image"`
}

func goonseshCleanAliases(aliases []string, name string) []string {
	seen := map[string]bool{strings.ToLower(name): true}
	out := []string{}
	for _, alias := range aliases {
		alias = cleanGoonseshName(alias)
		if key := strings.ToLower(alias); alias != "" && len(alias) <= 200 && !seen[key] && len(out) < 50 {
			seen[key] = true
			out = append(out, alias)
		}
	}
	return out
}

// goonseshEditEntity applies an edit inside a transaction.
func goonseshEditEntity(ctx context.Context, repo models.Repository, kind string, id int, in goonseshEntityEdit, image []byte) error {
	name := ""
	if in.Name != nil {
		if name = cleanGoonseshName(*in.Name); name == "" || len(name) > 200 {
			return errors.New("A name is needed.")
		}
	}
	switch kind {
	case "performer":
		existing, err := repo.Performer.Find(ctx, id)
		if err != nil || existing == nil {
			return errors.New("not found")
		}
		partial := models.NewPerformerPartial()
		current := existing.Name
		if in.Name != nil {
			partial.Name, current = models.NewOptionalString(name), name
		}
		if in.Aliases != nil {
			partial.Aliases = &models.UpdateStrings{Values: goonseshCleanAliases(*in.Aliases, current), Mode: models.RelationshipUpdateModeSet}
		}
		if in.Details != nil {
			partial.Details = models.NewOptionalString(strings.TrimSpace(*in.Details))
		}
		if err := performer.ValidateUpdate(ctx, id, partial, repo.Performer); err != nil {
			return err
		}
		if _, err := repo.Performer.UpdatePartial(ctx, id, partial); err != nil {
			return err
		}
		if in.Image != nil {
			return repo.Performer.UpdateImage(ctx, id, image)
		}
	case "studio":
		existing, err := repo.Studio.Find(ctx, id)
		if err != nil || existing == nil {
			return errors.New("not found")
		}
		partial := models.NewStudioPartial()
		partial.ID = id
		current := existing.Name
		if in.Name != nil {
			partial.Name, current = models.NewOptionalString(name), name
		}
		if in.Aliases != nil {
			partial.Aliases = &models.UpdateStrings{Values: goonseshCleanAliases(*in.Aliases, current), Mode: models.RelationshipUpdateModeSet}
		}
		if in.Details != nil {
			partial.Details = models.NewOptionalString(strings.TrimSpace(*in.Details))
		}
		if err := studio.ValidateModify(ctx, partial, repo.Studio); err != nil {
			return err
		}
		if _, err := repo.Studio.UpdatePartial(ctx, partial); err != nil {
			return err
		}
		if in.Image != nil {
			return repo.Studio.UpdateImage(ctx, id, image)
		}
	default: // category
		existing, err := repo.Tag.Find(ctx, id)
		if err != nil || existing == nil {
			return errors.New("not found")
		}
		if isGoonseshMarkTag(existing.Name) || (in.Name != nil && isGoonseshMarkTag(name)) {
			return errors.New("That is one of the library's own marks.")
		}
		partial := models.NewTagPartial()
		current := existing.Name
		if in.Name != nil {
			partial.Name, current = models.NewOptionalString(name), name
		}
		if in.Aliases != nil {
			partial.Aliases = &models.UpdateStrings{Values: goonseshCleanAliases(*in.Aliases, current), Mode: models.RelationshipUpdateModeSet}
		}
		if in.Details != nil {
			partial.Description = models.NewOptionalString(strings.TrimSpace(*in.Details))
		}
		if err := tag.ValidateUpdate(ctx, id, partial, repo.Tag); err != nil {
			return err
		}
		if _, err := repo.Tag.UpdatePartial(ctx, id, partial); err != nil {
			return err
		}
		if in.Image != nil {
			return repo.Tag.UpdateImage(ctx, id, image)
		}
	}
	return nil
}

// goonseshEntityEditHandler: POST /goonsesh/api/entity/{type}/{id}/edit {name?, aliases?, details?, image?}.
func goonseshEntityEditHandler(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		kind, id, err := goonseshEntityType(r)
		var in goonseshEntityEdit
		if err == nil {
			// A picture travels in the body.
			err = readGoonseshLargeBody(r, &in, 16<<20)
		}
		if err != nil || (in.Name == nil && in.Aliases == nil && in.Details == nil && in.Image == nil) {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
			return
		}
		var image []byte
		if in.Image != nil && *in.Image != "" {
			if image, err = decodeGoonseshImage(*in.Image); err != nil || len(image) == 0 {
				writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "That picture can't be read."})
				return
			}
		}
		var entity *goonseshEntity
		err = txn.WithTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
			if err := goonseshEditEntity(ctx, repo, kind, id, in, image); err != nil {
				return err
			}
			entity, err = loadGoonseshEntity(ctx, repo, kind, id)
			return err
		})
		if err != nil {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": goonseshNameProblem(err)})
			return
		}
		writeGoonseshJSON(w, http.StatusOK, entity)
	}
}

// goonseshNameProblem puts Stash's refusal of a name in the member's words.
func goonseshNameProblem(err error) string {
	text := err.Error()
	lower := strings.ToLower(text)
	switch {
	case strings.Contains(lower, "already exists"), strings.Contains(lower, "is used as alias"), strings.Contains(lower, "duplicate"), strings.Contains(lower, "unique"):
		return "Another one in your library has that name already. Merge the two instead."
	case text == "not found":
		return "It isn't in your library any more."
	}
	return text
}

// goonseshMergeEntity makes this name part of another: its videos, albums and other names go to
// `into`, and it is gone. Performers and categories; Stash has no merge for studios.
func goonseshMergeEntity(ctx context.Context, repo models.Repository, kind string, id, into int) error {
	if into <= 0 || into == id {
		return errors.New("Pick the one to merge it into.")
	}
	switch kind {
	case "performer":
		source, err := repo.Performer.Find(ctx, id)
		if err != nil || source == nil {
			return errors.New("not found")
		}
		target, err := repo.Performer.Find(ctx, into)
		if err != nil || target == nil {
			return errors.New("not found")
		}
		// What it was called stays findable: its name becomes one of the other's.
		if err := target.LoadAliases(ctx, repo.Performer); err != nil {
			return err
		}
		if err := repo.Performer.Merge(ctx, []int{id}, into); err != nil {
			return err
		}
		aliases := goonseshCleanAliases(append(target.Aliases.List(), source.Name), target.Name)
		partial := models.NewPerformerPartial()
		partial.Aliases = &models.UpdateStrings{Values: aliases, Mode: models.RelationshipUpdateModeSet}
		_, err = repo.Performer.UpdatePartial(ctx, into, partial)
		return err
	case "category":
		source, err := repo.Tag.Find(ctx, id)
		if err != nil || source == nil {
			return errors.New("not found")
		}
		target, err := repo.Tag.Find(ctx, into)
		if err != nil || target == nil {
			return errors.New("not found")
		}
		if isGoonseshMarkTag(source.Name) || isGoonseshMarkTag(target.Name) {
			return errors.New("That is one of the library's own marks.")
		}
		return repo.Tag.Merge(ctx, []int{id}, into)
	}
	return errors.New("Studios can't be merged yet. Rename one, or move its videos with Select.")
}

// goonseshEntityMergeHandler: POST /goonsesh/api/entity/{type}/{id}/merge {"into": id}.
func goonseshEntityMergeHandler(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		kind, id, err := goonseshEntityType(r)
		var in struct {
			Into int `json:"into"`
		}
		if err == nil {
			err = readGoonseshBody(r, &in)
		}
		if err != nil {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
			return
		}
		var entity *goonseshEntity
		err = txn.WithTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
			if err := goonseshMergeEntity(ctx, repo, kind, id, in.Into); err != nil {
				return err
			}
			entity, err = loadGoonseshEntity(ctx, repo, kind, in.Into)
			return err
		})
		if err != nil {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": goonseshNameProblem(err)})
			return
		}
		writeGoonseshJSON(w, http.StatusOK, entity)
	}
}

// goonseshEntityDeleteHandler: POST /goonsesh/api/entity/{type}/{id}/delete — the name leaves the
// library; its videos stay and lose that credit. On this server's own address only.
func goonseshEntityDeleteHandler(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		kind, id, err := goonseshEntityType(r)
		if err != nil {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
			return
		}
		err = txn.WithTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
			switch kind {
			case "performer":
				return repo.Performer.Destroy(ctx, id)
			case "studio":
				return repo.Studio.Destroy(ctx, id)
			}
			existing, err := repo.Tag.Find(ctx, id)
			if err != nil || existing == nil {
				return errors.New("not found")
			}
			if isGoonseshMarkTag(existing.Name) {
				return errors.New("That is one of the library's own marks.")
			}
			return repo.Tag.Destroy(ctx, id)
		})
		if err != nil {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": goonseshNameProblem(err)})
			return
		}
		writeGoonseshJSON(w, http.StatusOK, map[string]bool{"deleted": true})
	}
}
