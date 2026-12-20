package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stashapp/stash/internal/identify"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

func TestSeveralStudiosOnOneVideo(t *testing.T) {
	lib := newLookupLibrary(t)
	id := lib.video("sample.mp4", models.Scene{})
	var original *models.Scene
	lib.write(func(ctx context.Context) error {
		var err error
		original, err = lib.repo.Scene.Find(ctx, id)
		return err
	})
	// Use a stale request context to verify the transaction reads current credits.
	change := func(body string) goonseshSceneDetail {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/credits", strings.NewReader(body))
		req = req.WithContext(context.WithValue(req.Context(), sceneKey, original))
		rec := httptest.NewRecorder()
		goonseshSceneCredits(lib.repo)(rec, req)
		var result goonseshSceneDetail
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &result) != nil {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body.String())
		}
		return result
	}
	add := func(name string) goonseshSceneDetail {
		return change(fmt.Sprintf(`{"action":"add","type":"studio","name":%q}`, name))
	}
	remove := func(id int) goonseshSceneDetail {
		return change(fmt.Sprintf(`{"action":"remove","type":"studio","id":%d}`, id))
	}
	first := add("First").StudioRef.ID
	second := add("Second")
	if len(second.StudioRefs) != 2 || second.StudioRef.ID != first {
		t.Fatalf("replaced studio: %+v", second.StudioRefs)
	}
	extra := second.StudioRefs[1].ID
	if got := add("second"); len(got.StudioRefs) != 2 {
		t.Fatalf("duplicate: %+v", got.StudioRefs)
	}
	if err := txn.WithReadTxn(context.Background(), lib.repo.TxnManager, func(ctx context.Context) error {
		scene, err := lib.repo.Scene.Find(ctx, id)
		if err != nil {
			return err
		}
		if got := goonseshSceneMeta(ctx, lib.repo, scene).Studios; strings.Join(got, ",") != "First,Second" {
			t.Errorf("meta: %v", got)
		}
		if got := goonseshSceneCount(ctx, lib.repo, goonseshNameCriterion("studio", extra)); got != 1 {
			t.Errorf("filter: %d", got)
		}
		names, _, err := goonseshStudioNames(ctx, lib.repo, nil, 1, 20, false)
		if len(names) != 2 {
			t.Errorf("list: %+v", names)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := remove(extra); len(got.StudioRefs) != 1 || got.StudioRef.ID != first {
		t.Fatalf("remove secondary: %+v", got)
	}
	add("Second")
	if got := remove(first); len(got.StudioRefs) != 1 || got.StudioRef.ID != extra {
		t.Fatalf("promote: %+v", got)
	}
	if got := remove(first); len(got.StudioRefs) != 1 {
		t.Fatalf("repeat: %+v", got)
	}
	if got := remove(extra); got.StudioRef != nil || got.StudioRefs == nil || len(got.StudioRefs) != 0 {
		t.Fatalf("empty: %+v", got)
	}
}

// studioLibrary is a library with studios by name ("Series<Network": a series of a network).
func studioLibrary(t *testing.T, names ...string) (*lookupLibrary, map[string]int) {
	lib := newLookupLibrary(t)
	ids := map[string]int{}
	lib.write(func(ctx context.Context) error {
		for _, name := range names {
			name, parent, ok := strings.Cut(name, "<")
			st := models.Studio{Name: name}
			if ok {
				id := ids[parent]
				st.ParentID = &id
			}
			if err := lib.repo.Studio.Create(ctx, &models.CreateStudioInput{Studio: &st}); err != nil {
				return err
			}
			ids[name] = st.ID
		}
		return nil
	})
	return lib, ids
}

func (l *lookupLibrary) studios(name string, ids ...int) int {
	l.t.Helper()
	id := l.video(name, models.Scene{StudioID: &ids[0]})
	l.write(func(ctx context.Context) error {
		for _, extra := range ids[1:] {
			if err := l.repo.Scene.SetCustomFields(ctx, id, models.CustomFieldsInput{Partial: map[string]interface{}{studioField(extra): true}}); err != nil {
				return err
			}
		}
		return nil
	})
	return id
}

func (l *lookupLibrary) creditsOf(id int) []int {
	l.t.Helper()
	var ids []int
	l.write(func(ctx context.Context) error {
		scene, err := l.repo.Scene.Find(ctx, id)
		if err != nil {
			return err
		}
		ids, err = directStudios(ctx, l.repo, scene)
		if scene.StudioID == nil && len(ids) > 0 {
			l.t.Errorf("video %d names %v but has no studio of its own", id, ids)
		}
		return err
	})
	return ids
}

// Deleting a video's studio leaves it with its next one, not without any.
func TestADeletedStudioHandsOver(t *testing.T) {
	lib, st := studioLibrary(t, "Gone", "Second", "Third")
	several := lib.studios("several.mp4", st["Gone"], st["Third"], st["Second"])
	extra := lib.studios("extra.mp4", st["Third"], st["Gone"])
	alone := lib.studios("alone.mp4", st["Gone"])
	other := lib.studios("other.mp4", st["Second"], st["Third"])
	lib.write(func(ctx context.Context) error { return lib.repo.Studio.Destroy(ctx, st["Gone"]) })
	for id, want := range map[int][]int{
		several: {st["Second"], st["Third"]}, extra: {st["Third"]}, alone: nil, other: {st["Second"], st["Third"]},
	} {
		if got := lib.creditsOf(id); !slices.Equal(got, want) {
			t.Errorf("video %d: %v, want %v", id, got, want)
		}
	}
}

func TestStudioFiltersKnowTheSecondStudio(t *testing.T) {
	lib, st := studioLibrary(t, "Network", "Series<Network", "Other")
	both := lib.studios("both.mp4", st["Other"], st["Series"])
	only := lib.studios("only.mp4", st["Other"])
	none := lib.video("none.mp4", models.Scene{})
	// A second studio whose video lost its own some other way still is a studio.
	orphan := lib.video("orphan.mp4", models.Scene{})
	lib.write(func(ctx context.Context) error {
		return lib.repo.Scene.SetCustomFields(ctx, orphan, models.CustomFieldsInput{Partial: map[string]interface{}{studioField(st["Series"]): true}})
	})
	find := func(filter *models.SceneFilterType) []int {
		t.Helper()
		var ids []int
		lib.write(func(ctx context.Context) error {
			all := -1
			result, err := lib.repo.Scene.Query(ctx, models.SceneQueryOptions{QueryOptions: models.QueryOptions{FindFilter: &models.FindFilterType{PerPage: &all}}, SceneFilter: filter})
			if err == nil {
				ids = result.IDs
			}
			return err
		})
		slices.Sort(ids)
		return ids
	}
	missing := "studio"
	if got := find(&models.SceneFilterType{IsMissing: &missing}); !slices.Equal(got, []int{none}) {
		t.Errorf("without a studio: %v, want %v", got, none)
	}
	all := -1
	without := &models.HierarchicalMultiCriterionInput{Value: []string{strconv.Itoa(st["Network"])}, Modifier: models.CriterionModifierExcludes, Depth: &all}
	if got := find(&models.SceneFilterType{Studios: without}); !slices.Equal(got, []int{only, none}) {
		t.Errorf("not of the network: %v, want %v", got, []int{only, none})
	}
	_ = both
}

// The filter's list counts every studio in one pass, the same as the filter then finds.
func TestStudioCountsAreWhatTheFilterFinds(t *testing.T) {
	lib, st := studioLibrary(t, "Network", "Series<Network", "Second Series<Network", "Deep<Series", "Alone", "Empty")
	lib.studios("a.mp4", st["Series"], st["Second Series"])
	lib.studios("b.mp4", st["Deep"], st["Network"])
	album := lib.gallery(lib.studios("c.mp4", st["Alone"], st["Deep"]))
	lib.photos(album, [2]int{16, 16}, [2]int{16, 16})
	own := lib.gallery(lib.studios("d.mp4", st["Alone"]))
	lib.photos(own, [2]int{16, 16})
	lib.gallery(lib.studios("e.mp4", st["Series"])) // no pictures: no album
	lib.write(func(ctx context.Context) error {
		partial := models.NewGalleryPartial()
		partial.StudioID = models.NewOptionalInt(st["Series"])
		_, err := lib.repo.Gallery.UpdatePartial(ctx, own, partial)
		return err
	})
	lib.write(func(ctx context.Context) error {
		for _, ofAlbums := range []bool{false, true} {
			names, _, err := goonseshStudioNames(ctx, lib.repo, nil, 1, 60, ofAlbums)
			if err != nil {
				return err
			}
			listed := map[int]int{}
			for _, name := range names {
				if ofAlbums {
					listed[name.ID] = *name.Albums
				} else {
					listed[name.ID] = *name.Scenes
				}
			}
			for name, id := range st {
				want := goonseshSceneCount(ctx, lib.repo, goonseshNameCriterion("studio", id))
				if ofAlbums {
					want = goonseshAlbumCount(ctx, lib.repo, "studio", id)
				}
				if listed[id] != want {
					t.Errorf("%s (albums %v): listed %d, the filter finds %d", name, ofAlbums, listed[id], want)
				}
			}
			if listed[st["Network"]] == 0 {
				t.Errorf("albums %v: the network is missing", ofAlbums)
			}
		}
		return nil
	})
}

// A second studio from a look-up is created like the first: known to its database, under its network.
func TestALookedUpStudioComesWhole(t *testing.T) {
	lib, st := studioLibrary(t, "Known Network")
	siteID, networkID := "series-1", "network-1"
	scraped := &models.ScrapedStudio{Name: "New Series", RemoteSiteID: &siteID, Parent: &models.ScrapedStudio{Name: "Known Network", RemoteSiteID: &networkID}}
	const endpoint = "https://example.test/graphql"
	var first, again int
	lib.write(func(ctx context.Context) error {
		var err error
		if first, err = identify.GoonseshStudio(ctx, endpoint, lib.repo.Studio, scraped); err != nil {
			return err
		}
		again, err = identify.GoonseshStudio(ctx, endpoint, lib.repo.Studio, scraped)
		return err
	})
	if first != again || scraped.StoredID != nil || scraped.Parent.StoredID != nil {
		t.Fatalf("created %d, then %d; the result itself %+v", first, again, scraped)
	}
	lib.write(func(ctx context.Context) error {
		studio, err := lib.repo.Studio.Find(ctx, first)
		if err != nil {
			return err
		}
		if err := studio.LoadStashIDs(ctx, lib.repo.Studio); err != nil {
			return err
		}
		if ids := studio.StashIDs.List(); len(ids) != 1 || ids[0].StashID != siteID || ids[0].Endpoint != endpoint {
			t.Errorf("its ID in the database: %+v", ids)
		}
		if studio.ParentID == nil || *studio.ParentID != st["Known Network"] {
			t.Errorf("its network: %v", studio.ParentID)
		}
		return nil
	})
}
