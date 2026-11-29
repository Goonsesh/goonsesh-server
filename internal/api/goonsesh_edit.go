package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/stashapp/stash/internal/manager"
	stashExec "github.com/stashapp/stash/pkg/exec"
	"github.com/stashapp/stash/pkg/file"
	"github.com/stashapp/stash/pkg/job"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

// Editing a scene from goonsesh.com's post detail, and the two ways it can leave the house on the
// owner's say-so: downloaded whole, or cut into a clip for a goonsesh post.

// goonseshSceneEdit is the edit tab's form. Only the fields present change; "" clears one.
type goonseshSceneEdit struct {
	Title          *string `json:"title"`
	Details        *string `json:"details"`
	Date           *string `json:"date"`           // released, YYYY-MM-DD
	ProductionDate *string `json:"productionDate"` // filmed, YYYY-MM-DD
	AddedAt        *string `json:"addedAt"`        // joined the library, YYYY-MM-DD
	Code           *string `json:"code"`
	Director       *string `json:"director"`
	Rating         *int    `json:"rating"` // 0 (none) – 100
	Organized      *bool   `json:"organized"`
}

func goonseshOptionalDate(value string) (models.OptionalDate, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return models.NewOptionalDatePtr(nil), nil
	}
	date, err := models.ParseDate(value)
	if err != nil {
		return models.OptionalDate{}, errors.New("dates are YYYY-MM-DD")
	}
	return models.NewOptionalDate(date), nil
}

func goonseshSceneEditHandler(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in goonseshSceneEdit
		if err := readGoonseshBody(r, &in); err != nil {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
			return
		}
		scene := goonseshSceneFromRequest(r)
		partial := models.NewScenePartial()
		text := func(value *string, limit int) (models.OptionalString, error) {
			clean := strings.TrimSpace(*value)
			if len(clean) > limit {
				return models.OptionalString{}, fmt.Errorf("at most %d characters", limit)
			}
			return models.NewOptionalString(clean), nil
		}
		var err error
		if in.Title != nil && err == nil {
			partial.Title, err = text(in.Title, 300)
		}
		if in.Details != nil && err == nil {
			partial.Details, err = text(in.Details, 20000)
		}
		if in.Code != nil && err == nil {
			partial.Code, err = text(in.Code, 100)
		}
		if in.Director != nil && err == nil {
			partial.Director, err = text(in.Director, 200)
		}
		if in.Date != nil && err == nil {
			partial.Date, err = goonseshOptionalDate(*in.Date)
		}
		if in.ProductionDate != nil && err == nil {
			partial.ProductionDate, err = goonseshOptionalDate(*in.ProductionDate)
		}
		if in.AddedAt != nil && err == nil {
			added, parseErr := time.ParseInLocation("2006-01-02", strings.TrimSpace(*in.AddedAt), time.Local)
			if parseErr != nil {
				err = errors.New("dates are YYYY-MM-DD")
			} else {
				// Keep the time of day it was added; only the day is edited.
				at := scene.CreatedAt
				partial.CreatedAt = models.NewOptionalTime(time.Date(added.Year(), added.Month(), added.Day(), at.Hour(), at.Minute(), at.Second(), 0, time.Local))
			}
		}
		if in.Rating != nil && err == nil {
			switch {
			case *in.Rating == 0:
				partial.Rating = models.NewOptionalIntPtr(nil)
			case *in.Rating > 0 && *in.Rating <= 100:
				partial.Rating = models.NewOptionalInt(*in.Rating)
			default:
				err = errors.New("rating is 1–100")
			}
		}
		if in.Organized != nil {
			partial.Organized = models.NewOptionalBool(*in.Organized)
		}
		if err != nil {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if err := txn.WithTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
			_, err := repo.Scene.UpdatePartial(ctx, scene.ID, partial)
			return err
		}); err != nil {
			writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeGoonseshSceneDetail(w, r, repo, scene.ID)
	}
}

// goonseshSceneCover sets the scene's cover: {"at": 754.2} — the frame at that second (Stash's own
// screenshot job) — {"image": "data:image/jpeg;base64,…"}, a picture of the owner's choosing, or
// {"imageId": 61}, a photo of the library (the info tab offers the scene's own albums).
func goonseshSceneCover(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			At      *float64 `json:"at"`
			Image   string   `json:"image"`
			ImageID int      `json:"imageId"`
		}
		// A picture is a few megabytes, not the 16 KB the other forms are held to.
		if err := readGoonseshLargeBody(r, &in, 16<<20); err != nil {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
			return
		}
		scene := goonseshSceneFromRequest(r)
		switch {
		case in.At != nil:
			if *in.At < 0 {
				writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad time"})
				return
			}
			mgr := manager.GetInstance()
			id := mgr.GenerateScreenshot(r.Context(), strconv.Itoa(scene.ID), *in.At)
			if !waitForJobWithin(mgr, id, 90*time.Second) {
				writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": "couldn't take the picture"})
				return
			}
		case in.ImageID > 0:
			data, err := goonseshLibraryPhoto(r.Context(), repo, in.ImageID)
			if err != nil {
				writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			if err := txn.WithTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
				return repo.Scene.UpdateCover(ctx, scene.ID, data)
			}); err != nil {
				writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
		case in.Image != "":
			data, err := decodeGoonseshImage(in.Image)
			if err != nil {
				writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			if err := txn.WithTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
				return repo.Scene.UpdateCover(ctx, scene.ID, data)
			}); err != nil {
				writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
		default:
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "nothing to set"})
			return
		}
		// A new cover is a new updated_at, which is what names the cached grid cover (/thumb). And it
		// is the owner's now: no photo set replaces it (goonsesh_covers.go).
		_ = txn.WithTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
			if _, err := repo.Scene.UpdatePartial(ctx, scene.ID, models.NewScenePartial()); err != nil {
				return err
			}
			return goonseshSceneCoverIsMembers(ctx, repo, scene.ID)
		})
		writeGoonseshSceneDetail(w, r, repo, scene.ID)
	}
}

// The widest a cover taken from a photo is kept: a camera's 6000 pixels would be megabytes for a
// picture shown at a card's size (the grid's covers are goonseshSceneThumb's, smaller still).
const goonseshPhotoCoverWidth = 1920

// goonseshLibraryPhoto is a photo of the library as a cover: its file (in a folder or a zip),
// at most goonseshPhotoCoverWidth wide, as JPEG.
func goonseshLibraryPhoto(ctx context.Context, repo models.Repository, imageID int) ([]byte, error) {
	var f models.File
	if err := txn.WithReadTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
		img, err := repo.Image.Find(ctx, imageID)
		if err != nil || img == nil {
			return errors.New("photo not found")
		}
		if err := img.LoadPrimaryFile(ctx, repo.File); err != nil {
			return err
		}
		if f = img.Files.Primary(); f == nil {
			return errors.New("photo not found")
		}
		return nil
	}); err != nil {
		return nil, err
	}
	rc, err := f.Base().Open(&file.OsFS{})
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, 128<<20))
	if err != nil {
		return nil, err
	}
	cover, err := goonseshResizeCover(data, goonseshPhotoCoverWidth)
	if err != nil {
		return nil, errors.New("not a picture this server can read")
	}
	return cover, nil
}

func readGoonseshLargeBody(r *http.Request, into any, limit int64) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return err
	}
	if int64(len(body)) > limit {
		return errors.New("too large")
	}
	return json.Unmarshal(body, into)
}

// decodeGoonseshImage reads a data URL and checks it is a picture.
func decodeGoonseshImage(dataURL string) ([]byte, error) {
	_, encoded, ok := strings.Cut(dataURL, ";base64,")
	if !ok || !strings.HasPrefix(dataURL, "data:image/") {
		return nil, errors.New("not a picture")
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, errors.New("not a picture")
	}
	if _, _, err := image.DecodeConfig(bytes.NewReader(data)); err != nil {
		return nil, errors.New("not a picture this server can read")
	}
	return data, nil
}

func waitForJobWithin(mgr *manager.Manager, id int, limit time.Duration) bool {
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		j := mgr.JobManager.GetJob(id)
		if j == nil {
			return false
		}
		switch j.Status {
		case job.StatusFinished:
			return j.Error == nil
		case job.StatusCancelled, job.StatusFailed:
			return false
		}
		time.Sleep(250 * time.Millisecond)
	}
	return false
}

func goonseshAttachment(w http.ResponseWriter, name string) {
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename*=UTF-8''%s", url.PathEscape(name)))
}

// attachmentWriter keeps a download a download: Stash's file server says "inline" for the same
// file, which a browser plays instead of saving.
type attachmentWriter struct {
	http.ResponseWriter
	name string
}

func (w attachmentWriter) WriteHeader(status int) {
	goonseshAttachment(w.ResponseWriter, w.name)
	w.ResponseWriter.WriteHeader(status)
}

// goonseshSceneDownload is the file itself, as a download (the share sheet's "Download").
func goonseshSceneDownload(scenes sceneRoutes) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scene := goonseshSceneFromRequest(r)
		if f := scene.Files.Primary(); f != nil {
			w = attachmentWriter{ResponseWriter: w, name: f.Basename}
		}
		scenes.StreamDirect(w, r)
	}
}

// The longest clip goonsesh takes (MAX_VIDEO_DURATION_SECONDS in the goonsesh upload) with room.
const goonseshClipMaxSeconds = 185

// goonseshClipStart is where a stream-copy cut of start–end begins: the first keyframe inside the
// window. A copy can only begin on a keyframe, and the one BEFORE start would make the clip longer
// than chosen — past the upload's limit for a full-length pick. `start` when none is found.
func goonseshClipStart(ctx context.Context, path string, start, end float64) float64 {
	mgr := manager.GetInstance()
	if mgr.FFProbe == nil {
		return start
	}
	window := math.Min(end-start, 30)
	args := []string{
		"-v", "error", "-select_streams", "v:0", "-skip_frame", "nokey",
		"-read_intervals", fmt.Sprintf("%.3f%%+%.3f", start, window),
		"-show_entries", "frame=best_effort_timestamp_time", "-of", "csv=p=0", path,
	}
	out, err := stashExec.CommandContext(ctx, mgr.FFProbe.Path(), args...).Output()
	if err != nil {
		return start
	}
	for _, line := range strings.Split(string(out), "\n") {
		at, err := strconv.ParseFloat(strings.Trim(strings.TrimSpace(line), ","), 64)
		if err == nil && at >= start-0.001 && at < end-1 {
			// Rounded up to the millisecond: a hair early would seek to the keyframe before.
			return math.Ceil(at*1000) / 1000
		}
	}
	return start
}

// goonseshSceneClip cuts start–end out of the scene — /goonsesh/scene/<id>/clip.mp4?start=60&end=240
// — for "Share on goonsesh": the cut happens here, where the file is, so the browser only ever holds
// the clip (a 4K library file would not fit in it). Stream copy: seconds, not minutes, and the
// picture as it is; the clip starts on the first keyframe inside the window, so it is never longer
// than chosen and holds nothing from outside it.
func goonseshSceneClip(w http.ResponseWriter, r *http.Request) {
	scene := goonseshSceneFromRequest(r)
	start, err1 := strconv.ParseFloat(r.URL.Query().Get("start"), 64)
	end, err2 := strconv.ParseFloat(r.URL.Query().Get("end"), 64)
	f := scene.Files.Primary()
	if err1 != nil || err2 != nil || start < 0 || end <= start || end-start > goonseshClipMaxSeconds || f == nil {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad range"})
		return
	}
	mgr := manager.GetInstance()
	if mgr.FFMpeg == nil {
		writeGoonseshJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "ffmpeg missing"})
		return
	}
	dir := filepath.Join(goonseshThumbDir(), "..", "goonsesh-clips")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	out := filepath.Join(dir, fmt.Sprintf("scene-%d-%d.mp4", scene.ID, time.Now().UnixNano()))
	defer os.Remove(out)
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	start = goonseshClipStart(ctx, f.Path, start, end)
	args := []string{
		"-hide_banner", "-loglevel", "error",
		"-ss", strconv.FormatFloat(start, 'f', 3, 64),
		"-i", f.Path,
		"-t", strconv.FormatFloat(end-start, 'f', 3, 64),
		"-map", "0:v:0", "-map", "0:a:0?",
		"-c", "copy", "-avoid_negative_ts", "make_zero", "-movflags", "+faststart",
		"-y", out,
	}
	if output, err := mgr.FFMpeg.Command(ctx, args).CombinedOutput(); err != nil {
		writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": strings.TrimSpace(string(output))})
		return
	}
	name := strings.TrimSuffix(f.Basename, filepath.Ext(f.Basename)) + " (clip).mp4"
	goonseshAttachment(w, name)
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "no-store")
	http.ServeFile(w, r, out)
}
