package api

import (
	"context"
	"fmt"
	"testing"

	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

// A name of the library gets another name and other names it goes by; two that are the same person
// become one, the old name kept as one the other goes by; the library's own marks are left alone.
func TestLookingAfterTheLibrarysNames(t *testing.T) {
	lib := newLookupLibrary(t)
	var jane, janeTwin, tagA, tagB, mark, studio int
	lib.write(func(ctx context.Context) error {
		for name, into := range map[string]*int{"Jane Doe": &jane, "Jane D.": &janeTwin} {
			performer := &models.Performer{Name: name}
			if err := lib.repo.Performer.Create(ctx, &models.CreatePerformerInput{Performer: performer}); err != nil {
				return err
			}
			*into = performer.ID
		}
		for name, into := range map[string]*int{"Outdoor": &tagA, "Outside": &tagB} {
			created := &models.Tag{Name: name}
			if err := lib.repo.Tag.Create(ctx, &models.CreateTagInput{Tag: created}); err != nil {
				return err
			}
			*into = created.ID
		}
		created := &models.Studio{Name: "Some Studio"}
		if err := lib.repo.Studio.Create(ctx, &models.CreateStudioInput{Studio: created}); err != nil {
			return err
		}
		studio = created.ID
		var err error
		mark, err = goonseshMarkTag(ctx, lib.repo, goonseshTagFavorite)
		return err
	})
	one := lib.video("a.mp4", models.Scene{PerformerIDs: models.NewRelatedIDs([]int{jane}), TagIDs: models.NewRelatedIDs([]int{tagA})})
	two := lib.video("b.mp4", models.Scene{PerformerIDs: models.NewRelatedIDs([]int{janeTwin}), TagIDs: models.NewRelatedIDs([]int{tagB})})
	in := func(run func(ctx context.Context) error) error {
		return txn.WithTxn(context.Background(), lib.repo.TxnManager, run)
	}
	text := func(value string) *string { return &value }

	// Rename, with the names it also goes by — its own name and doubles left out.
	if err := in(func(ctx context.Context) error {
		return goonseshEditEntity(ctx, lib.repo, "performer", jane, goonseshEntityEdit{
			Name: text("  Jane  Doe-Smith "), Aliases: &[]string{"JD", "jd", "Jane Doe-Smith", ""}, Details: text(" Hello. "),
		}, nil)
	}); err != nil {
		t.Fatal(err)
	}
	var entity *goonseshEntity
	if err := in(func(ctx context.Context) error {
		var err error
		entity, err = loadGoonseshEntity(ctx, lib.repo, "performer", jane)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if entity.Name != "Jane Doe-Smith" || fmt.Sprint(entity.Aliases) != "[JD]" || entity.Details != "Hello." {
		t.Errorf("after the edit: %+v", entity)
	}
	// A name another one has is refused, in words that say what to do.
	err := in(func(ctx context.Context) error {
		return goonseshEditEntity(ctx, lib.repo, "performer", janeTwin, goonseshEntityEdit{Name: text("Jane Doe-Smith")}, nil)
	})
	if err == nil || goonseshNameProblem(err) != "Another one in your library has that name already. Merge the two instead." {
		t.Errorf("a taken name: %v", err)
	}
	if err := in(func(ctx context.Context) error {
		return goonseshEditEntity(ctx, lib.repo, "studio", studio, goonseshEntityEdit{Name: text("Another Studio"), Aliases: &[]string{"AS"}}, nil)
	}); err != nil {
		t.Errorf("a studio: %v", err)
	}
	for _, id := range []int{mark} {
		if err := in(func(ctx context.Context) error {
			return goonseshEditEntity(ctx, lib.repo, "category", id, goonseshEntityEdit{Name: text("Favourites")}, nil)
		}); err == nil {
			t.Error("one of the library's own marks was renamed")
		}
	}

	// The twin becomes part of Jane: its video is hers, its name one she goes by.
	if err := in(func(ctx context.Context) error {
		return goonseshMergeEntity(ctx, lib.repo, "performer", janeTwin, jane)
	}); err != nil {
		t.Fatal(err)
	}
	if got := lib.read(two); fmt.Sprint(got.performers) != "[Jane Doe-Smith]" {
		t.Errorf("the twin's video: %+v", got)
	}
	if err := in(func(ctx context.Context) error {
		var err error
		entity, err = loadGoonseshEntity(ctx, lib.repo, "performer", jane)
		return err
	}); err != nil || fmt.Sprint(entity.Aliases) != "[JD Jane D.]" || entity.Scenes != 2 {
		t.Errorf("after the merge: %v %+v", err, entity)
	}
	if err := in(func(ctx context.Context) error { return goonseshMergeEntity(ctx, lib.repo, "category", tagB, tagA) }); err != nil {
		t.Fatal(err)
	}
	if got := lib.read(two); fmt.Sprint(got.tags) != "[Outdoor]" {
		t.Errorf("the merged category's video: %+v", got)
	}
	for name, run := range map[string]func(ctx context.Context) error{
		"into itself":             func(ctx context.Context) error { return goonseshMergeEntity(ctx, lib.repo, "performer", jane, jane) },
		"a studio":                func(ctx context.Context) error { return goonseshMergeEntity(ctx, lib.repo, "studio", studio, studio+1) },
		"into the library's mark": func(ctx context.Context) error { return goonseshMergeEntity(ctx, lib.repo, "category", tagA, mark) },
		"one that is gone": func(ctx context.Context) error {
			return goonseshMergeEntity(ctx, lib.repo, "performer", janeTwin, jane)
		},
	} {
		if err := in(run); err == nil {
			t.Errorf("merging %s was taken", name)
		}
	}
	_ = one
}
