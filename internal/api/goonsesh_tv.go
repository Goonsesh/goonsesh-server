package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash/fnv"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/stashapp/stash/internal/goonsesh"
	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/pkg/logger"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

// GoonseshTV: television made of the member's own library. A channel is a name
// and a library filter (the scenes' filter, kept as its query string); the first one, "everything",
// is the whole library and stays. Every channel has a plan for the day — whole scenes back to back,
// in a shuffle of its own, from midnight to midnight — made once, the first time the day is asked
// for, and kept on disk, so it holds all day and is the same on every screen. Nothing streams
// while nobody watches: a screen that tunes in plays the scene the plan has on now, from where the
// plan has it now.
//
// The day is this computer's day (its time zone); the times are unix milliseconds, which a browser
// shows in its own. A day goes on from where the day before ended — a film running past midnight
// is not cut — and a channel whose filter changes is planned anew.

const (
	goonseshTvAllID    = "all"
	goonseshTvKeepDays = 3
	goonseshTvNameMax  = 40
	// A day of very short clips stops here, off the air until midnight: a plan stays a file of a
	// few hundred kilobytes (a day of half-hour scenes is some fifty).
	goonseshTvMaxSlots = 4000
	// A member's first channels: a studio with at least this many videos (goonseshTvSeedChannels).
	goonseshTvSeedMin      = 10
	goonseshTvSeedChannelN = 2
)

// The filter keys a channel may keep: the scenes' filter (goonseshSceneQueryFrom, goonseshApplyMarks).
var goonseshTvFilterKeys = []string{"performer", "studio", "tag", "quality", "quality_max", "liked", "saved", "cum", "gallery", "rating"}

type goonseshTvChannel struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Filter string `json:"filter"` // performer=3&studio=5&quality=1080 — "" is everything
}

type goonseshTvSlot struct {
	SceneID   int    `json:"sceneId"`
	Title     string `json:"title"`
	Start     int64  `json:"start"` // unix ms
	End       int64  `json:"end"`
	UpdatedAt string `json:"updatedAt,omitempty"` // names the cover's version (/goonsesh/scene/<id>/thumb?v=)
	// The file, for a player that decides between it and the transcode.
	Codec  string `json:"codec,omitempty"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
}

// The plan file's format; an older one is made again (the same day's shuffle gives the same plan).
const goonseshTvPlanVersion = 2

type goonseshTvPlan struct {
	Version  int                         `json:"version"`
	Date     string                      `json:"date"`
	Start    int64                       `json:"start"`
	End      int64                       `json:"end"`
	Channels map[string][]goonseshTvSlot `json:"channels"`
	Filters  map[string]string           `json:"filters"` // what each channel's plan was made from
}

// One at a time: the files, and a plan made once.
var goonseshTvMu sync.Mutex

func goonseshTvDir() string {
	return filepath.Join(config.GetInstance().GetConfigPath(), "goonsesh-tv")
}

func goonseshTvReadJSON(name string, into any) (bool, error) {
	data, err := os.ReadFile(filepath.Join(goonseshTvDir(), name))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(data, into)
}

func goonseshTvWriteJSON(name string, value any) error {
	if err := os.MkdirAll(goonseshTvDir(), 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	path := filepath.Join(goonseshTvDir(), name)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// goonseshTvChannels is the channel list, "everything" first.
func goonseshTvChannels() ([]goonseshTvChannel, error) {
	channels := []goonseshTvChannel{}
	if _, err := goonseshTvReadJSON("channels.json", &channels); err != nil {
		return nil, err
	}
	if len(channels) == 0 || channels[0].ID != goonseshTvAllID {
		channels = append([]goonseshTvChannel{{ID: goonseshTvAllID, Name: "Everything"}}, channels...)
	}
	channels[0].Filter = ""
	return channels, nil
}

// goonseshTvSeedChannels makes a member's first channels (a new member gets two example
// channels next to Everything, two studios common in libraries, e.g. Brazzers TV; where the library
// has no such studio, none is made): the two studios with the most videos, each
// with at least goonseshTvSeedMin, as "<Studio> TV". Once: the list is kept from then on like one
// the member made, and a channel deleted stays deleted. A library without such studios gets none,
// and is asked again until it has (one still scanning). With goonseshTvMu held, in a transaction.
func goonseshTvSeedChannels(ctx context.Context, repo models.Repository) {
	if _, err := os.Stat(filepath.Join(goonseshTvDir(), "channels.json")); !errors.Is(err, os.ErrNotExist) {
		return
	}
	sort, direction, perPage := "scenes_count", models.SortDirectionEnumDesc, goonseshTvSeedChannelN
	studios, _, err := repo.Studio.Query(ctx, nil, &models.FindFilterType{Sort: &sort, Direction: &direction, PerPage: &perPage})
	if err != nil {
		return
	}
	channels := []goonseshTvChannel{{ID: goonseshTvAllID, Name: "Everything"}}
	for _, studio := range studios {
		if goonseshSceneCount(ctx, repo, goonseshNameCriterion("studio", studio.ID)) < goonseshTvSeedMin {
			continue
		}
		name := []rune(cleanGoonseshName(studio.Name) + " TV")
		if len(name) > goonseshTvNameMax {
			name = name[:goonseshTvNameMax]
		}
		id := make([]byte, 4)
		_, _ = rand.Read(id)
		channels = append(channels, goonseshTvChannel{ID: hex.EncodeToString(id), Name: string(name), Filter: goonseshTvCleanFilter("studio=" + strconv.Itoa(studio.ID))})
	}
	if len(channels) == 1 {
		return
	}
	if err := goonseshTvWriteJSON("channels.json", channels); err != nil {
		logger.Warnf("[goonsesh] GoonseshTV: first channels: %v", err)
	}
}

// goonseshTvCleanFilter keeps of a filter what a channel may hold, in a fixed order.
func goonseshTvCleanFilter(raw string) string {
	in, err := url.ParseQuery(raw)
	if err != nil {
		return ""
	}
	out := url.Values{}
	for _, key := range goonseshTvFilterKeys {
		for _, value := range in[key] {
			if value = strings.TrimSpace(value); value != "" {
				out.Add(key, value)
			}
		}
	}
	return out.Encode()
}

func goonseshTvPlanName(date string) string {
	return "plan-" + date + ".json"
}

// goonseshTvDayOf is the day `at` falls in, on this computer's clock: its date and its midnights.
func goonseshTvDayOf(at time.Time) (string, time.Time, time.Time) {
	local := at.In(time.Local)
	start := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.Local)
	return start.Format("2006-01-02"), start, start.AddDate(0, 0, 1)
}

// goonseshTvSeed is a channel's shuffle for a day: the same all day, another tomorrow.
func goonseshTvSeed(ch goonseshTvChannel, date string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(ch.ID + "|" + date + "|" + ch.Filter))
	if seed := h.Sum32(); seed != 0 {
		return seed
	}
	return 1
}

// goonseshTvBuild plans a channel from `from` until `until` (unix ms): its scenes in the day's
// shuffle, whole and back to back; a small library plays again, never the same scene twice in a
// row. The last scene may run past `until` — the next day starts where it ends.
func goonseshTvBuild(ctx context.Context, repo models.Repository, ch goonseshTvChannel, date string, from, until int64) ([]goonseshTvSlot, error) {
	query, _ := url.ParseQuery(ch.Filter)
	query.Set("sort", "random")
	query.Set("seed", strconv.FormatUint(uint64(goonseshTvSeed(ch, date)), 10))
	options, _, _ := goonseshSceneQueryFrom(query)
	all := -1
	options.FindFilter.PerPage = &all
	options.Count, options.TotalDuration, options.TotalSize = false, false, false
	if err := goonseshApplyMarks(ctx, repo, query, &options); err != nil {
		return nil, err
	}
	result, err := repo.Scene.Query(ctx, options)
	if err != nil {
		return nil, err
	}
	type known struct {
		ms            int64
		title         string
		updatedAt     string
		codec         string
		width, height int
	}
	cache := map[int]known{}
	slots := []goonseshTvSlot{}
	at := from
	for at < until && len(slots) < goonseshTvMaxSlots {
		added := false
		for _, id := range result.IDs {
			if at >= until || len(slots) >= goonseshTvMaxSlots {
				break
			}
			if len(slots) > 0 && slots[len(slots)-1].SceneID == id && len(result.IDs) > 1 {
				continue
			}
			k, ok := cache[id]
			if !ok {
				scene, err := repo.Scene.Find(ctx, id)
				if err != nil || scene == nil {
					cache[id] = known{}
					continue
				}
				if err := scene.LoadPrimaryFile(ctx, repo.File); err == nil {
					if f := scene.Files.Primary(); f != nil {
						k.ms = int64(f.Duration * 1000)
						k.codec, k.width, k.height = f.VideoCodec, f.Width, f.Height
					}
				}
				k.title = goonseshSceneName(ctx, repo, scene)
				k.updatedAt = scene.UpdatedAt.Format(time.RFC3339)
				cache[id] = k
			}
			if k.ms < 1000 {
				continue
			}
			slots = append(slots, goonseshTvSlot{
				SceneID: id, Title: k.title, Start: at, End: at + k.ms, UpdatedAt: k.updatedAt,
				Codec: k.codec, Width: k.width, Height: k.height,
			})
			at += k.ms
			added = true
		}
		if !added {
			break
		}
	}
	return slots, nil
}

// goonseshTvPlanFor is the day's plan, made where it is missing: a channel without one, or whose
// filter changed, gets its plan now (from where the day before ended for it, else midnight).
func goonseshTvPlanFor(ctx context.Context, repo models.Repository, channels []goonseshTvChannel, at time.Time) (*goonseshTvPlan, error) {
	date, start, end := goonseshTvDayOf(at)
	plan := &goonseshTvPlan{}
	if _, err := goonseshTvReadJSON(goonseshTvPlanName(date), plan); err != nil {
		plan = &goonseshTvPlan{}
	}
	if plan.Channels == nil || plan.Version < goonseshTvPlanVersion {
		plan.Channels = map[string][]goonseshTvSlot{}
	}
	if plan.Filters == nil || plan.Version < goonseshTvPlanVersion {
		plan.Filters = map[string]string{}
	}
	plan.Version = goonseshTvPlanVersion
	plan.Date, plan.Start, plan.End = date, start.UnixMilli(), end.UnixMilli()
	before := &goonseshTvPlan{}
	if found, err := goonseshTvReadJSON(goonseshTvPlanName(start.AddDate(0, 0, -1).Format("2006-01-02")), before); err != nil || !found {
		before = nil
	}
	changed := false
	wanted := map[string]bool{}
	for _, ch := range channels {
		wanted[ch.ID] = true
		if _, ok := plan.Channels[ch.ID]; ok && plan.Filters[ch.ID] == ch.Filter {
			continue
		}
		from := plan.Start
		if before != nil && before.Filters[ch.ID] == ch.Filter {
			if slots := before.Channels[ch.ID]; len(slots) > 0 && slots[len(slots)-1].End > from {
				from = slots[len(slots)-1].End
			}
		}
		slots, err := goonseshTvBuild(ctx, repo, ch, date, from, plan.End)
		if err != nil {
			return nil, err
		}
		plan.Channels[ch.ID], plan.Filters[ch.ID] = slots, ch.Filter
		changed = true
	}
	for id := range plan.Channels {
		if !wanted[id] {
			delete(plan.Channels, id)
			delete(plan.Filters, id)
			changed = true
		}
	}
	if changed {
		if err := goonseshTvWriteJSON(goonseshTvPlanName(date), plan); err != nil {
			return nil, err
		}
		goonseshTvPrune(start)
	}
	return plan, nil
}

// goonseshTvPrune drops the plans of days long gone (yesterday's stays: today goes on from it).
func goonseshTvPrune(today time.Time) {
	entries, err := os.ReadDir(goonseshTvDir())
	if err != nil {
		return
	}
	oldest := today.AddDate(0, 0, -goonseshTvKeepDays).Format("2006-01-02")
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, "plan-") && strings.HasSuffix(name, ".json") && strings.TrimSuffix(strings.TrimPrefix(name, "plan-"), ".json") < oldest {
			_ = os.Remove(filepath.Join(goonseshTvDir(), name))
		}
	}
}

// writeGoonseshTv answers with the channels and the plan of the day asked for (?date=2026-10-26,
// else today) — what GoonseshTV's guide and its player need.
func writeGoonseshTv(w http.ResponseWriter, r *http.Request, repo models.Repository) {
	at := time.Now()
	if raw := r.URL.Query().Get("date"); raw != "" {
		if day, err := time.ParseInLocation("2006-01-02", raw, time.Local); err == nil {
			at = day.Add(12 * time.Hour)
		}
	}
	var channels []goonseshTvChannel
	var plan *goonseshTvPlan
	if err := txn.WithReadTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
		goonseshTvSeedChannels(ctx, repo)
		var err error
		if channels, err = goonseshTvChannels(); err != nil {
			return err
		}
		plan, err = goonseshTvPlanFor(ctx, repo, channels, at)
		return err
	}); err != nil {
		writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeGoonseshJSON(w, http.StatusOK, map[string]any{
		"channels": channels,
		"date":     plan.Date, "start": plan.Start, "end": plan.End, "plan": plan.Channels,
		"now": time.Now().UnixMilli(),
		// The stream on the home network: on or off, its address, the channel it plays.
		"stream": goonseshTvStreamState(goonsesh.Current(), channels),
	})
}

func goonseshTvHandler(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		goonseshTvMu.Lock()
		defer goonseshTvMu.Unlock()
		writeGoonseshTv(w, r, repo)
	}
}

// goonseshTvSaveChannel adds a channel ({"name": "BrazzersTV", "filter": "studio=4"}) or changes
// one ({"id": …}); "everything" takes a new name only. As many as the member likes (no fixed limit).
func goonseshTvSaveChannel(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in goonseshTvChannel
		if err := readGoonseshBody(r, &in); err != nil {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
			return
		}
		name := cleanGoonseshName(in.Name)
		if len([]rune(name)) > goonseshTvNameMax {
			name = string([]rune(name)[:goonseshTvNameMax])
		}
		goonseshTvMu.Lock()
		defer goonseshTvMu.Unlock()
		channels, err := goonseshTvChannels()
		if err != nil {
			writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		at := -1
		for i, ch := range channels {
			if in.ID != "" && ch.ID == in.ID {
				at = i
			}
		}
		switch {
		case in.ID != "" && at < 0:
			writeGoonseshJSON(w, http.StatusNotFound, map[string]string{"error": "no such channel"})
			return
		case at < 0:
			id := make([]byte, 4)
			_, _ = rand.Read(id)
			if name == "" {
				name = "Channel " + strconv.Itoa(len(channels)+1)
			}
			channels = append(channels, goonseshTvChannel{ID: hex.EncodeToString(id), Name: name, Filter: goonseshTvCleanFilter(in.Filter)})
		default:
			if name != "" {
				channels[at].Name = name
			}
			if channels[at].ID != goonseshTvAllID {
				channels[at].Filter = goonseshTvCleanFilter(in.Filter)
			}
		}
		if err := goonseshTvWriteJSON("channels.json", channels); err != nil {
			writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeGoonseshTv(w, r, repo)
	}
}

// goonseshTvDeleteChannel removes a channel ("everything" stays). A POST: the browser may only GET and
// POST here (goonseshCORS).
func goonseshTvDeleteChannel(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := chi.URLParam(r, "channelId")
		if id == "" || id == goonseshTvAllID {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "this channel stays"})
			return
		}
		goonseshTvMu.Lock()
		defer goonseshTvMu.Unlock()
		channels, err := goonseshTvChannels()
		if err != nil {
			writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		kept := channels[:0]
		for _, ch := range channels {
			if ch.ID != id {
				kept = append(kept, ch)
			}
		}
		if err := goonseshTvWriteJSON("channels.json", kept); err != nil {
			writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeGoonseshTv(w, r, repo)
	}
}
