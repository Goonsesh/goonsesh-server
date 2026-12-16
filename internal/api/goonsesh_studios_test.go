package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
