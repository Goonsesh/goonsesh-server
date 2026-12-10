package api

import (
	"context"
	"testing"

	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

// A video of a series says both studios: the series and the network over it (its parent in
// Stash). goonsesh gives such a video both, so suggestions for either match it.
func TestParentStudioTravelsWithTheVideo(t *testing.T) {
	lib := newLookupLibrary(t)
	var network, series, alone int
	lib.write(func(ctx context.Context) error {
		parent := &models.Studio{Name: "Brazzers"}
		if err := lib.repo.Studio.Create(ctx, &models.CreateStudioInput{Studio: parent}); err != nil {
			return err
		}
		network = parent.ID
		child := &models.Studio{Name: "Brazzers Exxtra", ParentID: &network}
		if err := lib.repo.Studio.Create(ctx, &models.CreateStudioInput{Studio: child}); err != nil {
			return err
		}
		series = child.ID
		single := &models.Studio{Name: "Bang"}
		if err := lib.repo.Studio.Create(ctx, &models.CreateStudioInput{Studio: single}); err != nil {
			return err
		}
		alone = single.ID
		return nil
	})
	inSeries := lib.video("series.mp4", models.Scene{StudioID: &series})
	onItsOwn := lib.video("alone.mp4", models.Scene{StudioID: &alone})

	read := func(id int) (goonseshScene, []string) {
		t.Helper()
		var item goonseshScene
		var studios []string
		if err := txn.WithReadTxn(context.Background(), lib.repo.TxnManager, func(ctx context.Context) error {
			scene, err := lib.repo.Scene.Find(ctx, id)
			if err != nil {
				return err
			}
			item = goonseshSceneFor(ctx, lib.repo, scene)
			studios = goonseshSceneMeta(ctx, lib.repo, scene).Studios
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return item, studios
	}

	item, studios := read(inSeries)
	if item.StudioRef == nil || item.StudioRef.Name != "Brazzers Exxtra" || item.ParentStudioRef == nil || item.ParentStudioRef.Name != "Brazzers" {
		t.Fatalf("a series' video: studio %+v, parent %+v", item.StudioRef, item.ParentStudioRef)
	}
	if len(studios) != 2 || studios[0] != "Brazzers Exxtra" || studios[1] != "Brazzers" {
		t.Fatalf("a series' video reports %v, want the series and its network", studios)
	}
	item, studios = read(onItsOwn)
	if item.ParentStudioRef != nil || len(studios) != 1 || studios[0] != "Bang" {
		t.Fatalf("a studio without a parent: parent %+v, reports %v", item.ParentStudioRef, studios)
	}
}
