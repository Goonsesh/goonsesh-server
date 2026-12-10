package api

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

// A video whose phash is not made yet opens (Stash's Fingerprints.GetInt64 panicked for it: every
// new video of a member's library until the generate step reached it), and one with a phash says it.
func TestAVideoOpensBeforeAndAfterItsPHash(t *testing.T) {
	lib := newLookupLibrary(t)
	without := lib.video("zZZcpyXtyDFSbXXO.mp4", models.Scene{})
	var with int
	lib.write(func(ctx context.Context) error {
		base := lib.base("zaoP7kR0cxlewljX.mp4")
		base.Fingerprints = models.Fingerprints{{Type: models.FingerprintTypePhash, Fingerprint: int64(0x1f2e3d4c5b6a7980)}}
		file := &models.VideoFile{BaseFile: base, Width: 1920, Height: 1080, Format: "mp4", VideoCodec: "h264", Duration: 71, FrameRate: 30}
		if err := lib.repo.File.Create(ctx, file); err != nil {
			return err
		}
		scene := models.Scene{}
		if err := lib.repo.Scene.Create(ctx, &scene, []models.FileID{file.ID}); err != nil {
			return err
		}
		with = scene.ID
		return nil
	})
	if detail := askDetail(t, lib, without); len(detail.Files) != 1 || detail.Files[0].PHash != "" {
		t.Errorf("without = %+v", detail.Files)
	}
	if detail := askDetail(t, lib, with); len(detail.Files) != 1 || detail.Files[0].PHash != "1f2e3d4c5b6a7980" {
		t.Errorf("with = %+v", detail.Files)
	}
}

func askDetail(t *testing.T, lib *lookupLibrary, id int) goonseshSceneDetail {
	t.Helper()
	var scene *models.Scene
	if err := txn.WithReadTxn(context.Background(), lib.repo.TxnManager, func(ctx context.Context) error {
		var err error
		scene, err = lib.repo.Scene.Find(ctx, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request = request.WithContext(context.WithValue(request.Context(), sceneKey, scene))
	recorder := httptest.NewRecorder()
	goonseshSceneDetailHandler(lib.repo)(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d: %s", recorder.Code, recorder.Body.String())
	}
	var detail goonseshSceneDetail
	if err := json.Unmarshal(recorder.Body.Bytes(), &detail); err != nil {
		t.Fatalf("not JSON (%v): %q", err, recorder.Body.String())
	}
	return detail
}

// A video whose frame rate Stash could not measure is stored as infinity (a frame count over a time
// ffmpeg did not report). Its page still opens: the number is 0, as in Stash's own API (#1572).
// Before, the detail answered 200 with an empty body, and goonsesh.com said "Couldn't load this
// scene" for it while the grid, which carries no frame rate, showed it.
func TestAVideoWithAnUnmeasuredFrameRateOpens(t *testing.T) {
	lib := newLookupLibrary(t)
	var id int
	lib.write(func(ctx context.Context) error {
		file := &models.VideoFile{BaseFile: lib.base("zuCXn7myWn7-McmR.mp4"), Width: 1280, Height: 720, Format: "mp4",
			VideoCodec: "h264", AudioCodec: "aac", Duration: 73, FrameRate: math.Inf(1), BitRate: 1000}
		if err := lib.repo.File.Create(ctx, file); err != nil {
			return err
		}
		scene := models.Scene{}
		if err := lib.repo.Scene.Create(ctx, &scene, []models.FileID{file.ID}); err != nil {
			return err
		}
		id = scene.ID
		return nil
	})
	detail := askDetail(t, lib, id)
	if detail.Title != "zuCXn7myWn7-McmR" || len(detail.Files) != 1 || detail.Files[0].FrameRate != 0 {
		t.Errorf("detail = %+v", detail)
	}
}

// An answer JSON cannot carry is a 500 with words, never a 200 with nothing in it.
func TestAnAnswerThatCannotBeWrittenSaysSo(t *testing.T) {
	recorder := httptest.NewRecorder()
	writeGoonseshJSON(recorder, http.StatusOK, map[string]float64{"frameRate": math.Inf(1)})
	var answer map[string]string
	if recorder.Code != http.StatusInternalServerError || json.Unmarshal(recorder.Body.Bytes(), &answer) != nil || answer["error"] == "" {
		t.Errorf("%d %q", recorder.Code, recorder.Body.String())
	}
	recorder = httptest.NewRecorder()
	writeGoonseshJSON(recorder, http.StatusCreated, map[string]int{"id": 7})
	if recorder.Code != http.StatusCreated || recorder.Body.String() != "{\"id\":7}\n" {
		t.Errorf("%d %q", recorder.Code, recorder.Body.String())
	}
}
