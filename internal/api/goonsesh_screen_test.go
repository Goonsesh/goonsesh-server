package api

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/stashapp/stash/internal/goonsesh/screen"
	"github.com/stashapp/stash/pkg/models"
)

func TestScreenSettingsDefaults(t *testing.T) {
	s := goonseshScreenSettings{}.normalized()
	if s.WallpaperEveryMinutes != 15 || s.SaverEverySeconds != 8 || s.SaverIdleMinutes != 5 {
		t.Fatalf("defaults: %+v", s)
	}
	if s.Photos.Orientation != "landscape" || s.Photos.Quality != "1080" {
		t.Fatalf("no portrait and at least Full HD unless chosen: %+v", s.Photos)
	}
	s = goonseshScreenSettings{WallpaperEveryMinutes: 99999, SaverEverySeconds: 1, Photos: goonseshScreenPhotos{
		Orientation: "sideways", Quality: "8k",
		Performers: []goonseshRef{{ID: 3, Name: " Ann "}, {ID: 3, Name: "Ann"}, {ID: -1}},
	}}.normalized()
	if s.WallpaperEveryMinutes != 1440 || s.SaverEverySeconds != 3 {
		t.Fatalf("clamped: %+v", s)
	}
	if s.Photos.Orientation != "landscape" || s.Photos.Quality != "1080" {
		t.Fatalf("unknown values fall back: %+v", s.Photos)
	}
	if len(s.Photos.Performers) != 1 || s.Photos.Performers[0].Name != "Ann" {
		t.Fatalf("duplicates and bad ids dropped: %+v", s.Photos.Performers)
	}
}

func TestScreenFilterWithoutNames(t *testing.T) {
	f := goonseshScreenImageFilter(goonseshScreenPhotos{Orientation: "landscape", Quality: "1080"}.query())
	if f.Orientation == nil || len(f.Orientation.Value) != 1 || f.Orientation.Value[0] != models.OrientationLandscape {
		t.Fatalf("landscape: %+v", f.Orientation)
	}
	if f.Resolution == nil || f.Resolution.Value != models.ResolutionEnumStandardHd || f.Resolution.Modifier != models.CriterionModifierGreaterThan {
		t.Fatalf("at least 1080 = more than 720p's band: %+v", f.Resolution)
	}
	if f.Or != nil {
		t.Fatal("no names: no album branch")
	}
	any := goonseshScreenImageFilter(goonseshScreenPhotos{Orientation: "any", Quality: "any"}.query())
	if any.Orientation != nil || any.Resolution != nil {
		t.Fatalf("any and any: no limits: %+v", any)
	}
}

func TestScreenFilterLooksAtTheAlbumToo(t *testing.T) {
	q := goonseshScreenPhotos{
		Performers: []goonseshRef{{ID: 4}, {ID: 9}}, Studios: []goonseshRef{{ID: 2}},
		Orientation: "portrait", Quality: "2160",
	}.query()
	f := goonseshScreenImageFilter(q)
	if f.Performers == nil || len(f.Performers.Value) != 2 || f.Studios == nil {
		t.Fatalf("the photo's own credits: %+v", f)
	}
	// …or its album's, on the album itself or on the album's video (goonseshAlbumNamed).
	album := f.Or.GalleriesFilter
	if f.Or == nil || album == nil || album.And == nil || album.And.Performers == nil || album.And.Studios == nil ||
		album.And.Or == nil || album.And.Or.ScenesFilter == nil || album.And.Or.ScenesFilter.Performers == nil {
		t.Fatalf("or its album's: %+v", f.Or)
	}
	for _, branch := range []*models.ImageFilterType{f, f.Or} {
		if branch.Orientation == nil || branch.Orientation.Value[0] != models.OrientationPortrait || branch.Resolution == nil {
			t.Fatalf("shape and size hold for both: %+v", branch)
		}
	}
}

func TestPhotoBagShowsEachOnceBeforeRepeating(t *testing.T) {
	const n = 25
	seen := map[int]bool{}
	for i := 0; i < n; i++ {
		index := goonseshNextIndex("test-bag", n)
		if index < 0 || index >= n || seen[index] {
			t.Fatalf("index %d at draw %d (seen %v)", index, i, seen)
		}
		seen[index] = true
	}
	// A changed count starts a new round.
	if index := goonseshNextIndex("test-bag", 3); index < 0 || index >= 3 {
		t.Fatalf("after the count changed: %d", index)
	}
}

func TestKeepNewestKeepsTheCurrentPicture(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"wallpaper-1.jpg", "wallpaper-2.jpg", "wallpaper-3.jpg", "wallpaper-4.jpg", "other.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	goonseshKeepNewest(dir, "wallpaper-", 2, filepath.Join(dir, "wallpaper-1.jpg"))
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	want := []string{"other.txt", "wallpaper-1.jpg", "wallpaper-3.jpg", "wallpaper-4.jpg"}
	if len(names) != len(want) {
		t.Fatalf("got %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("got %v, want %v", names, want)
		}
	}
}

func TestScreenSaverOldMinuteBecomesTheFastSlideshowOnce(t *testing.T) {
	old := goonseshScreenSettings{SaverEverySeconds: 60}.normalized()
	if old.SaverEverySeconds != 8 || old.Version != 2 {
		t.Fatalf("settings from before: %+v", old)
	}
	chosen := goonseshScreenSettings{SaverEverySeconds: 60, Version: 2}.normalized()
	if chosen.SaverEverySeconds != 60 {
		t.Fatalf("a minute chosen since stays a minute: %+v", chosen)
	}
}

func TestScreenSaverStreamsOnlyWhileOnTheScreen(t *testing.T) {
	now := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	cases := []struct {
		name    string
		onSince time.Time
		every   int
		allIn   bool
		want    time.Duration
	}{
		{"not on the screen", time.Time{}, 12, false, 0},
		{"on: as often as it shows one", now.Add(-time.Minute), 12, false, 12 * time.Second},
		{"never faster than every 5 seconds", now.Add(-time.Minute), 3, false, 5 * time.Second},
		{"every match in the folder already", now.Add(-time.Minute), 12, true, 0},
		{"on for an hour: slow again", now.Add(-time.Hour), 12, false, 0},
	}
	for _, c := range cases {
		if got := goonseshSaverStreamEvery(c.onSince, now, c.every, c.allIn); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

func TestScreenSaverDueKeepsItsClock(t *testing.T) {
	now := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	check := func(name string, have int, allIn bool, swapAt time.Time, interval time.Duration, wantAdd int, wantAt time.Time) {
		t.Helper()
		add, at := goonseshSaverDue(have, allIn, swapAt, now, interval)
		if add != wantAdd || !at.Equal(wantAt) {
			t.Errorf("%s: got %d at %s, want %d at %s", name, add, at.Format(time.TimeOnly), wantAdd, wantAt.Format(time.TimeOnly))
		}
	}
	slow, fast := goonseshSaverSwapEvery, 12*time.Second
	check("not full: a batch, the clock stays", 10, false, now.Add(-time.Second), slow, goonseshScreenFillBatch, now.Add(-time.Second))
	check("every match in, not full: nothing to fill", 10, true, now.Add(-time.Second), slow, 0, now.Add(-time.Second))
	check("full, slow, not due", 40, false, now.Add(-2*time.Minute), slow, 0, now.Add(-2*time.Minute))
	check("full, slow, due", 40, false, now.Add(-slow-time.Second), slow, 1, now.Add(-time.Second))
	check("streaming, one late step catches up", 40, false, now.Add(-25*time.Second), fast, 2, now.Add(-time.Second))
	check("far behind (first step): a batch, clock from now", 40, false, time.Time{}, fast, goonseshScreenFillBatch, now)
}

// saverDeckModel is GoonseshSaverDeck (scripts/goonsesh/macos-saver/GoonseshSaverView.m) in Go: a
// shuffled round through the folder, re-listed at every change; new files join the round at a
// random place, gone ones leave it; an empty round starts a new shuffled one.
type saverDeckModel struct {
	rng   *rand.Rand
	queue []string
	shown map[string]bool
}

func (d *saverDeckModel) next(paths []string, current string) string {
	present := map[string]bool{}
	for _, p := range paths {
		present[p] = true
	}
	queue := d.queue[:0]
	queued := map[string]bool{}
	for _, p := range d.queue {
		if present[p] {
			queue = append(queue, p)
			queued[p] = true
		}
	}
	for p := range d.shown {
		if !present[p] {
			delete(d.shown, p)
		}
	}
	for _, p := range paths {
		if queued[p] || d.shown[p] {
			continue
		}
		at := d.rng.IntN(len(queue) + 1)
		queue = append(queue[:at], append([]string{p}, queue[at:]...)...)
	}
	if len(queue) == 0 {
		if len(paths) == 0 {
			return ""
		}
		d.shown = map[string]bool{}
		queue = append(queue, paths...)
		d.rng.Shuffle(len(queue), func(i, j int) { queue[i], queue[j] = queue[j], queue[i] })
		if len(queue) > 1 && queue[0] == current {
			j := 1 + d.rng.IntN(len(queue)-1)
			queue[0], queue[j] = queue[j], queue[0]
		}
	}
	next := queue[0]
	d.queue = queue[1:]
	d.shown[next] = true
	return next
}

// simulateSaverRun plays a screen saver run against the server's folder keeping: the folder full of
// last run's photos, the server noticing the run at its next step, fetching a photo in a second.
// It returns how many photos were shown and how many of them were different.
func simulateSaverRun(t *testing.T, every int, run time.Duration, stream bool, seed uint64) (shows, distinct int) {
	t.Helper()
	rng := rand.New(rand.NewPCG(seed, 1))
	start := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	var folder []string
	made := 0
	newPhoto := func() {
		made++
		folder = append(folder, fmt.Sprintf("photo-%06d", made))
		if len(folder) > goonseshSaverPhotos {
			folder = folder[len(folder)-goonseshSaverPhotos:]
		}
	}
	for range goonseshSaverPhotos {
		newPhoto()
	}
	swapAt := start.Add(-time.Duration(rng.IntN(180)) * time.Second)
	nextStep := start.Add(time.Duration(rng.IntN(15)) * time.Second)
	onSince := time.Time{}
	deck := &saverDeckModel{rng: rng, shown: map[string]bool{}}
	seen := map[string]bool{}
	current := ""
	showEvery := time.Duration(every) * time.Second
	for now, nextShow := start, start; now.Before(start.Add(run)); now = now.Add(100 * time.Millisecond) {
		if !now.Before(nextStep) {
			if stream && onSince.IsZero() {
				onSince = now
			}
			streamEvery := goonseshSaverStreamEvery(onSince, now, every, false)
			interval := goonseshSaverSwapEvery
			if streamEvery > 0 {
				interval = streamEvery
			}
			add, at := goonseshSaverDue(len(folder), false, swapAt, now, interval)
			swapAt = at
			for range add {
				newPhoto()
			}
			wait := goonseshScreenTick
			if streamEvery > 0 {
				wait = min(wait, streamEvery/2)
			}
			nextStep = now.Add(wait + time.Duration(add)*time.Second)
		}
		if !now.Before(nextShow) {
			current = deck.next(append([]string(nil), folder...), current)
			shows++
			if !seen[current] {
				seen[current] = true
				distinct++
			}
			nextShow = now.Add(showEvery)
		}
	}
	return shows, distinct
}

func TestScreenSaverRunShowsNoPhotoTwice(t *testing.T) {
	// Before (2026-12-03): 40 photos, one swapped every 3 minutes. Half an hour at 12 seconds went
	// round the same few photos three times.
	shows, distinct := simulateSaverRun(t, 12, 30*time.Minute, false, 1)
	if distinct > 55 || shows-distinct < 90 {
		t.Fatalf("the model no longer shows the old repeats: %d shows, %d different", shows, distinct)
	}
	// Now: a new photo for every one shown, for the hour a run streams.
	for _, every := range []int{5, 8, 12, 60} {
		for seed := uint64(1); seed <= 20; seed++ {
			shows, distinct := simulateSaverRun(t, every, time.Hour, true, seed)
			if shows != distinct {
				t.Fatalf("every %ds, seed %d: %d shows, only %d different", every, seed, shows, distinct)
			}
		}
	}
}

func TestWallpaperSeparatePreference(t *testing.T) {
	runner := &goonseshScreenRunner{dataDir: t.TempDir(), settings: goonseshScreenSettings{Wallpaper: true}.normalized()}
	if runner.settings.PerScreen {
		t.Fatal("must opt in")
	}
	enabled := true
	if err := runner.apply(goonseshScreenInput{PerScreen: &enabled}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(runner.settingsPath())
	if err != nil {
		t.Fatal(err)
	}
	var saved goonseshScreenSettings
	if err := json.Unmarshal(raw, &saved); err != nil || !saved.PerScreen || !saved.Wallpaper || !runner.wallpaperDue {
		t.Fatalf("saved %s", raw)
	}
}

func TestWallpaperDifferentPhotos(t *testing.T) {
	displays := []screen.Display{{Size: screen.Size{Width: 1920, Height: 1080}}, {Size: screen.Size{Width: 1080, Height: 1920}}}
	calls := 0
	photos, err := wallpaperPhotos(displays, func(size screen.Size) ([]byte, string, error) {
		calls++
		if calls > 1 && size != displays[1].Size {
			t.Fatal("portrait size not used")
		}
		id := []string{"a", "a", "b"}[calls-1]
		return []byte(id), id, nil
	})
	if err != nil || len(photos) != 2 || string(photos[0]) == string(photos[1]) {
		t.Fatalf("photos %v, %v", photos, err)
	}
	calls = 0
	photos, err = wallpaperPhotos(displays, func(screen.Size) ([]byte, string, error) { calls++; return []byte("only"), "1", nil })
	if err != nil || len(photos) != 2 || calls > 3 {
		t.Fatal("single-photo fallback")
	}
}
