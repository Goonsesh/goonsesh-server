package api

import (
	"context"
	"strconv"
	"strings"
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

// The filter lists a network with what its series have, in its place among the other studios,
// and filtering by it finds its series' videos.
func TestANetworkIsListedAndFiltersItsSeries(t *testing.T) {
	lib := newLookupLibrary(t)
	make := func(name string, parent *int) int {
		var id int
		lib.write(func(ctx context.Context) error {
			st := &models.Studio{Name: name, ParentID: parent}
			if err := lib.repo.Studio.Create(ctx, &models.CreateStudioInput{Studio: st}); err != nil {
				return err
			}
			id = st.ID
			return nil
		})
		return id
	}
	network := make("Bangbros", nil)
	clips := make("Bangbros Clips", &network)
	young := make("BangBros 18", &network)
	big := make("Big Alone", nil)
	small := make("Small Alone", nil)
	make("Empty", nil)
	files := 0
	videos := func(studio, n int) {
		for i := 0; i < n; i++ {
			files++
			id := studio
			lib.video(strconv.Itoa(files)+".mp4", models.Scene{StudioID: &id})
		}
	}
	videos(clips, 3)
	videos(young, 2)
	videos(big, 4)
	videos(small, 1)

	list := func(page, limit int) ([]string, bool) {
		t.Helper()
		var names []string
		var more bool
		if err := txn.WithReadTxn(context.Background(), lib.repo.TxnManager, func(ctx context.Context) error {
			items, hasMore, err := goonseshStudioNames(ctx, lib.repo, nil, page, limit, false)
			for _, item := range items {
				names = append(names, item.Name+" "+strconv.Itoa(*item.Scenes))
			}
			more = hasMore
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return names, more
	}
	want := []string{"Bangbros 5", "Big Alone 4", "Bangbros Clips 3", "BangBros 18 2", "Small Alone 1"}
	if got, more := list(1, 24); strings.Join(got, ", ") != strings.Join(want, ", ") || more {
		t.Fatalf("the studios: %v (more %v), want %v", got, more, want)
	}
	// Page by page it is the same list, nothing twice and nothing left out.
	var paged []string
	for page := 1; page <= 4; page++ {
		got, _ := list(page, 2)
		paged = append(paged, got...)
	}
	if strings.Join(paged, ", ") != strings.Join(want, ", ") {
		t.Fatalf("two at a time: %v, want %v", paged, want)
	}

	if err := txn.WithReadTxn(context.Background(), lib.repo.TxnManager, func(ctx context.Context) error {
		if n := goonseshSceneCount(ctx, lib.repo, &models.SceneFilterType{Studios: goonseshStudios([]string{strconv.Itoa(network)})}); n != 5 {
			t.Errorf("filtered by the network: %d videos, want its series' 5", n)
		}
		if n := goonseshSceneCount(ctx, lib.repo, &models.SceneFilterType{Studios: goonseshStudios([]string{strconv.Itoa(clips)})}); n != 3 {
			t.Errorf("filtered by one series: %d videos, want 3", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
