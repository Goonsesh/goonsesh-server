package api

import (
	"context"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/stashapp/stash/internal/manager"
	"github.com/stashapp/stash/pkg/file"
	"github.com/stashapp/stash/pkg/logger"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/scene"
	"github.com/stashapp/stash/pkg/txn"
)

// What Stash keeps about a video beyond its credits, for goonsesh's pages: where the member
// stopped watching (to go on from there), when it was watched and when it got an O (to look at and
// to take a slip of the finger back), and taking a video out of the library — with or without its
// file.

const goonseshHistoryKept = 200

// goonseshSceneHistory is added to a scene's detail.
type goonseshSceneHistory struct {
	ResumeTime float64  `json:"resumeTime"`
	Plays      []string `json:"plays"`  // newest first
	ODates     []string `json:"oDates"` // newest first
}

func goonseshTimes(dates []time.Time) []string {
	out := make([]string, 0, len(dates))
	for i := len(dates) - 1; i >= 0 && len(out) < goonseshHistoryKept; i-- {
		out = append(out, dates[i].Format(time.RFC3339))
	}
	return out
}

func goonseshHistoryFor(ctx context.Context, repo models.Repository, scene *models.Scene) goonseshSceneHistory {
	history := goonseshSceneHistory{ResumeTime: goonseshFinite(scene.ResumeTime), Plays: []string{}, ODates: []string{}}
	if dates, err := repo.Scene.GetViewDates(ctx, scene.ID); err == nil {
		history.Plays = goonseshTimes(goonseshOldestFirst(dates))
	}
	if dates, err := repo.Scene.GetODates(ctx, scene.ID); err == nil {
		history.ODates = goonseshTimes(goonseshOldestFirst(dates))
	}
	return history
}

// goonseshOldestFirst puts dates in order whichever way the store hands them out.
func goonseshOldestFirst(dates []time.Time) []time.Time {
	out := append([]time.Time{}, dates...)
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].Before(out[j-1]); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// goonseshHistoryChange reads {"undo": true} (the latest entry goes) or {"remove": "<time>"} (that
// one goes) from a body that may be empty: then nothing is taken away.
type goonseshHistoryChange struct {
	Undo    bool    `json:"undo"`
	Remove  string  `json:"remove"`
	Seconds float64 `json:"seconds"`
}

// removal answers whether the change takes an entry away, and which (nil: the latest).
func (c goonseshHistoryChange) removal() (bool, []time.Time) {
	if c.Remove != "" {
		if at, err := time.Parse(time.RFC3339, c.Remove); err == nil {
			return true, []time.Time{at}
		}
	}
	return c.Undo, nil
}

// goonseshSceneActivity: POST /goonsesh/api/scene/{id}/activity {"resume": seconds} — where the
// member stopped watching. 0 forgets it (watched to the end, or started over).
func goonseshSceneActivity(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Resume *float64 `json:"resume"`
		}
		if err := readGoonseshBody(r, &in); err != nil || in.Resume == nil || *in.Resume < 0 || *in.Resume > 48*3600 {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
			return
		}
		scene := goonseshSceneFromRequest(r)
		err := txn.WithTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
			_, err := repo.Scene.SaveActivity(ctx, scene.ID, in.Resume, nil)
			return err
		})
		if err != nil {
			writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeGoonseshJSON(w, http.StatusOK, map[string]float64{"resumeTime": *in.Resume})
	}
}

// goonseshSceneDelete: POST /goonsesh/api/scene/{id}/delete {"file": bool} — the video leaves the
// library with what was made for it (cover, previews). With file it is also deleted from the disk
// (to Stash's trash folder when one is set); without, the file stays and the next scan would bring
// the video back, so the member is told to move it first. Only on this server's own address, never
// through the relay.
func goonseshSceneDelete(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			File bool `json:"file"`
		}
		if r.ContentLength != 0 {
			if err := readGoonseshBody(r, &in); err != nil {
				writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
				return
			}
		}
		mgr := manager.GetInstance()
		algorithm := mgr.Config.GetVideoFileNamingAlgorithm()
		deleter := &scene.FileDeleter{
			Deleter:        file.NewDeleterWithTrash(mgr.Config.GetDeleteTrashPath()),
			FileNamingAlgo: algorithm,
			Paths:          mgr.Paths,
		}
		id := goonseshSceneFromRequest(r).ID
		err := txn.WithTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
			found, err := repo.Scene.Find(ctx, id)
			if err != nil || found == nil {
				return err
			}
			manager.KillRunningStreams(found, algorithm)
			// The file's record goes with the file; a file that stays keeps its record.
			return mgr.SceneService.Destroy(ctx, found, deleter, true, in.File, in.File)
		})
		if err != nil {
			deleter.Rollback()
			logger.Warnf("[goonsesh] deleting scene %d: %v", id, err)
			writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": "Couldn't delete this video."})
			return
		}
		deleter.Commit()
		writeGoonseshJSON(w, http.StatusOK, map[string]any{"deleted": true, "file": in.File})
	}
}

// goonseshHistoryEntry is one O of the library's log: which video, when.
type goonseshHistoryEntry struct {
	SceneID int    `json:"sceneId"`
	Title   string `json:"title"`
	At      string `json:"at"`
}

// goonseshOLog lists the library's Os, newest first: every time of every video that has one,
// before `before` (zero: from now), at most `limit`. next is the time to ask on from, "" at the end.
func goonseshOLog(ctx context.Context, repo models.Repository, before time.Time, limit int) (items []goonseshHistoryEntry, next string, err error) {
	all := models.PerPageAll
	result, err := repo.Scene.Query(ctx, models.SceneQueryOptions{
		QueryOptions: models.QueryOptions{FindFilter: &models.FindFilterType{PerPage: &all}},
		SceneFilter:  &models.SceneFilterType{OCounter: &models.IntCriterionInput{Value: 0, Modifier: models.CriterionModifierGreaterThan}},
	})
	if err != nil {
		return nil, "", err
	}
	dates, err := repo.Scene.GetManyODates(ctx, result.IDs)
	if err != nil {
		return nil, "", err
	}
	type entry struct {
		scene int
		at    time.Time
	}
	var entries []entry
	for i, list := range dates {
		for _, at := range list {
			if before.IsZero() || at.Before(before) {
				entries = append(entries, entry{result.IDs[i], at})
			}
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].at.Equal(entries[j].at) {
			return entries[i].scene > entries[j].scene
		}
		return entries[i].at.After(entries[j].at)
	})
	if len(entries) > limit {
		entries = entries[:limit]
		next = entries[limit-1].at.Format(time.RFC3339Nano)
	}
	titles := map[int]string{}
	items = make([]goonseshHistoryEntry, 0, len(entries))
	for _, e := range entries {
		title, known := titles[e.scene]
		if !known {
			if scene, err := repo.Scene.Find(ctx, e.scene); err == nil && scene != nil {
				title = goonseshSceneFor(ctx, repo, scene).Title
			}
			titles[e.scene] = title
		}
		items = append(items, goonseshHistoryEntry{SceneID: e.scene, Title: title, At: e.at.Format(time.RFC3339)})
	}
	return items, next, nil
}

// goonseshOLogHandler: GET /goonsesh/api/history/o?before=<time>&limit=50 — the library's cum log
// across all its videos, newest first: {"items": [{sceneId, title, at}], "next": "<time>"|""}.
// An entry is taken back on its video (POST …/scene/{id}/o {"remove": at}).
func goonseshOLogHandler(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit < 1 || limit > 200 {
			limit = 50
		}
		var before time.Time
		if raw := r.URL.Query().Get("before"); raw != "" {
			parsed, err := time.Parse(time.RFC3339Nano, raw)
			if err != nil {
				writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
				return
			}
			before = parsed
		}
		var items []goonseshHistoryEntry
		var next string
		err := txn.WithReadTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
			var err error
			items, next, err = goonseshOLog(ctx, repo, before, limit)
			return err
		})
		if err != nil {
			writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeGoonseshJSON(w, http.StatusOK, map[string]any{"items": items, "next": next})
	}
}
