package api

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"testing"
	"time"

	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

// "Show only what still needs something": not organized, never watched, and what a video lacks —
// one at a time and together, also with the member's marks and tags in the same view.
func TestTidyingUpFilters(t *testing.T) {
	lib := newLookupLibrary(t)
	var jane, studio, tag, favorite int
	lib.write(func(ctx context.Context) error {
		performer := &models.Performer{Name: "Jane Doe"}
		if err := lib.repo.Performer.Create(ctx, &models.CreatePerformerInput{Performer: performer}); err != nil {
			return err
		}
		jane = performer.ID
		created := &models.Studio{Name: "Some Studio"}
		if err := lib.repo.Studio.Create(ctx, &models.CreateStudioInput{Studio: created}); err != nil {
			return err
		}
		studio = created.ID
		outdoor := &models.Tag{Name: "Outdoor"}
		if err := lib.repo.Tag.Create(ctx, &models.CreateTagInput{Tag: outdoor}); err != nil {
			return err
		}
		tag = outdoor.ID
		var err error
		favorite, err = goonseshMarkTag(ctx, lib.repo, goonseshTagFavorite)
		return err
	})
	bare := lib.video("bare.mp4", models.Scene{})
	done := lib.video("done.mp4", models.Scene{
		Organized: true, StudioID: &studio, PerformerIDs: models.NewRelatedIDs([]int{jane}),
		TagIDs: models.NewRelatedIDs([]int{tag, favorite}), URLs: models.NewRelatedStrings([]string{"https://some-studio.example/x"}),
	})
	cast := lib.video("cast.mp4", models.Scene{PerformerIDs: models.NewRelatedIDs([]int{jane}), TagIDs: models.NewRelatedIDs([]int{favorite})})
	lib.write(func(ctx context.Context) error {
		_, err := lib.repo.Scene.AddViews(ctx, cast, []time.Time{time.Now()})
		return err
	})

	find := func(raw string) string {
		t.Helper()
		query, err := url.ParseQuery(raw)
		if err != nil {
			t.Fatal(err)
		}
		options, _, _ := goonseshSceneQueryFrom(query)
		var ids []int
		if err := txn.WithReadTxn(context.Background(), lib.repo.TxnManager, func(ctx context.Context) error {
			if err := goonseshApplyMarks(ctx, lib.repo, query, &options); err != nil {
				return err
			}
			result, err := lib.repo.Scene.Query(ctx, options)
			if err != nil {
				return err
			}
			ids = result.IDs
			return nil
		}); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		sort.Ints(ids)
		return fmt.Sprint(ids)
	}
	for raw, want := range map[string][]int{
		"":                                 {bare, done, cast},
		"unorganized=1":                    {bare, cast},
		"unwatched=1":                      {bare, done},
		"noperformer=1":                    {bare},
		"nostudio=1":                       {bare, cast},
		"notag=1":                          {bare},
		"nolink=1":                         {bare, cast},
		"unknown=1":                        {bare, done, cast},
		"nostudio=1&nolink=1":              {bare, cast},
		"nostudio=1&noperformer=1":         {bare},
		"nostudio=1&unwatched=1":           {bare},
		"unorganized=1&unwatched=1":        {bare},
		"liked=1":                          {done, cast},
		"liked=1&nostudio=1&nolink=1":      {cast},
		fmt.Sprintf("liked=1&tag=%d", tag): {done},
		fmt.Sprintf("liked=1&tag=%d&nostudio=1&nolink=1", tag): {},
		fmt.Sprintf("performer=%d&nostudio=1&nodate=1", jane):  {cast},
	} {
		expected := append([]int{}, want...)
		sort.Ints(expected)
		if got := find(raw); got != fmt.Sprint(expected) {
			t.Errorf("%q: %s, want %v", raw, got, expected)
		}
	}
	// The new orders are ones Stash can sort by.
	for _, order := range []string{"played", "plays", "cums", "updated", "path"} {
		if got := find("sort=" + order); got != fmt.Sprint([]int{bare, done, cast}) {
			t.Errorf("sort=%s: %s", order, got)
		}
	}
}

// The same change for many videos at once: names found or made once, added or taken off, the
// rating and the organized mark — and all of the videos or none.
func TestEditingManyVideosAtOnce(t *testing.T) {
	lib := newLookupLibrary(t)
	a, b, c := lib.video("a.mp4", models.Scene{}), lib.video("b.mp4", models.Scene{}), lib.video("c.mp4", models.Scene{})
	edit := func(in goonseshBulkEdit) error {
		return txn.WithTxn(context.Background(), lib.repo.TxnManager, func(ctx context.Context) error {
			partial, err := goonseshBulkPartial(ctx, lib.repo, in)
			if err != nil {
				return err
			}
			for _, id := range in.IDs {
				if _, err := lib.repo.Scene.UpdatePartial(ctx, id, partial); err != nil {
					return err
				}
			}
			return nil
		})
	}
	rating, yes := 80, true
	if err := edit(goonseshBulkEdit{IDs: []int{a, b}, Rating: &rating, Organized: &yes, Changes: []goonseshCreditChange{
		{Action: "add", Type: "performer", Name: "Jane Doe"}, {Action: "add", Type: "performer", Name: "John Roe"},
		{Action: "add", Type: "tag", Name: "Outdoor"}, {Action: "add", Type: "studio", Name: "Some Studio"},
	}}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int{a, b} {
		if got := lib.read(id); len(got.performers) != 2 || fmt.Sprint(got.tags) != "[Outdoor]" || got.studio != "Some Studio" {
			t.Errorf("scene %d: %+v", id, got)
		}
	}
	if got := lib.read(c); len(got.performers) != 0 || got.studio != "" {
		t.Errorf("a video that was not picked changed: %+v", got)
	}
	// The names were made once, not once per video.
	if err := txn.WithReadTxn(context.Background(), lib.repo.TxnManager, func(ctx context.Context) error {
		if n, _ := lib.repo.Performer.Count(ctx); n != 2 {
			t.Errorf("%d performers, want 2", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := edit(goonseshBulkEdit{IDs: []int{a}, Changes: []goonseshCreditChange{
		{Action: "remove", Type: "performer", Name: "John Roe"}, {Action: "remove", Type: "studio"},
	}}); err != nil {
		t.Fatal(err)
	}
	if got := lib.read(a); fmt.Sprint(got.performers) != "[Jane Doe]" || got.studio != "" {
		t.Errorf("taken off: %+v", got)
	}
	for name, in := range map[string]goonseshBulkEdit{
		"adding and taking off in one": {IDs: []int{a}, Changes: []goonseshCreditChange{{Action: "add", Type: "tag", Name: "x"}, {Action: "remove", Type: "tag", Name: "Outdoor"}}},
		"a rating out of range":        {IDs: []int{a}, Rating: func() *int { n := 101; return &n }()},
		"an unknown kind":              {IDs: []int{a}, Changes: []goonseshCreditChange{{Action: "add", Type: "gallery", ID: 1}}},
		"a video that is not there":    {IDs: []int{a, 99999}, Organized: &yes},
	} {
		if err := edit(in); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
}
