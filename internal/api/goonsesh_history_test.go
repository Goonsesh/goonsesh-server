package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

func TestWhichHistoryEntryGoes(t *testing.T) {
	if remove, _ := (goonseshHistoryChange{}).removal(); remove {
		t.Error("an empty change takes something away")
	}
	if remove, which := (goonseshHistoryChange{Undo: true}).removal(); !remove || which != nil {
		t.Errorf("undo: %v %v", remove, which)
	}
	remove, which := goonseshHistoryChange{Remove: "2026-11-22T10:00:00Z"}.removal()
	if !remove || len(which) != 1 || which[0].Hour() != 10 {
		t.Errorf("one entry: %v %v", remove, which)
	}
	if remove, _ := (goonseshHistoryChange{Remove: "yesterday"}).removal(); remove {
		t.Error("an unreadable time takes something away")
	}
}

// A slip of the finger on the O button or a watch that was none can be taken back, and where the
// member stopped is kept for going on.
func TestAVideosHistoryAndWhereItStopped(t *testing.T) {
	lib := newLookupLibrary(t)
	id := lib.video("a.mp4", models.Scene{})
	ask := func(handler http.HandlerFunc, body string) int {
		t.Helper()
		var scene *models.Scene
		if err := txn.WithReadTxn(context.Background(), lib.repo.TxnManager, func(ctx context.Context) error {
			var err error
			scene, err = lib.repo.Scene.Find(ctx, id)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		request = request.WithContext(context.WithValue(request.Context(), sceneKey, scene))
		recorder := httptest.NewRecorder()
		handler(recorder, request)
		return recorder.Code
	}
	history := func() goonseshSceneHistory {
		t.Helper()
		var out goonseshSceneHistory
		if err := txn.WithReadTxn(context.Background(), lib.repo.TxnManager, func(ctx context.Context) error {
			scene, err := lib.repo.Scene.Find(ctx, id)
			if err != nil {
				return err
			}
			out = goonseshHistoryFor(ctx, lib.repo, scene)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}

	for _, body := range []string{"", "", `{"seconds": 30}`} {
		handler := goonseshSceneO(lib.repo)
		if body != "" {
			handler = goonseshSceneView(lib.repo)
		}
		if code := ask(handler, body); code != http.StatusOK {
			t.Fatalf("counting: %d", code)
		}
		time.Sleep(1100 * time.Millisecond) // the history keeps seconds
	}
	if got := history(); len(got.ODates) != 2 || len(got.Plays) != 1 || got.ODates[0] < got.ODates[1] {
		t.Fatalf("history = %+v", got)
	}
	if code := ask(goonseshSceneO(lib.repo), `{"undo": true}`); code != http.StatusOK {
		t.Fatalf("undo: %d", code)
	}
	first := history().ODates
	if len(first) != 1 {
		t.Fatalf("after undo: %v", first)
	}
	if code := ask(goonseshSceneO(lib.repo), `{"remove": "`+first[0]+`"}`); code != http.StatusOK || len(history().ODates) != 0 {
		t.Errorf("removing one by its time: %d, %v", code, history().ODates)
	}
	if code := ask(goonseshSceneView(lib.repo), `{"undo": true}`); code != http.StatusOK || len(history().Plays) != 0 {
		t.Errorf("a watch taken back: %d, %v", code, history().Plays)
	}

	if code := ask(goonseshSceneActivity(lib.repo), `{"resume": 754.5}`); code != http.StatusOK || history().ResumeTime != 754.5 {
		t.Errorf("where it stopped: %d, %v", code, history().ResumeTime)
	}
	if code := ask(goonseshSceneActivity(lib.repo), `{"resume": 0}`); code != http.StatusOK || history().ResumeTime != 0 {
		t.Errorf("forgotten again: %d, %v", code, history().ResumeTime)
	}
	for _, body := range []string{`{}`, `{"resume": -1}`, `{"resume": 999999}`} {
		if code := ask(goonseshSceneActivity(lib.repo), body); code != http.StatusBadRequest {
			t.Errorf("%s: %d", body, code)
		}
	}
}

// The library's cum log across its videos: newest first, a page at a time, each entry with its video.
func TestTheLibrarysCumLog(t *testing.T) {
	lib := newLookupLibrary(t)
	one, two := lib.video("one.mp4", models.Scene{Title: "One"}), lib.video("two.mp4", models.Scene{})
	lib.video("none.mp4", models.Scene{})
	base := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	lib.write(func(ctx context.Context) error {
		if _, err := lib.repo.Scene.AddO(ctx, one, []time.Time{base, base.Add(48 * time.Hour)}); err != nil {
			return err
		}
		_, err := lib.repo.Scene.AddO(ctx, two, []time.Time{base.Add(24 * time.Hour)})
		return err
	})
	page := func(before time.Time, limit int) ([]goonseshHistoryEntry, string) {
		t.Helper()
		var items []goonseshHistoryEntry
		var next string
		if err := txn.WithReadTxn(context.Background(), lib.repo.TxnManager, func(ctx context.Context) error {
			var err error
			items, next, err = goonseshOLog(ctx, lib.repo, before, limit)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return items, next
	}
	first, next := page(time.Time{}, 2)
	if len(first) != 2 || first[0].SceneID != one || first[0].Title != "One" || first[1].SceneID != two || first[1].Title != "two" || next == "" {
		t.Fatalf("first page: %+v, next %q", first, next)
	}
	from, err := time.Parse(time.RFC3339Nano, next)
	if err != nil {
		t.Fatal(err)
	}
	rest, end := page(from, 2)
	if len(rest) != 1 || rest[0].SceneID != one || end != "" {
		t.Errorf("second page: %+v, next %q", rest, end)
	}
	if all, _ := page(time.Time{}, 50); len(all) != 3 {
		t.Errorf("all of it: %+v", all)
	}
}
