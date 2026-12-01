package api

import (
	"os"
	"path/filepath"
	"sort"
	"testing"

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
	if f.Or == nil || f.Or.GalleriesFilter == nil || f.Or.GalleriesFilter.Performers == nil || f.Or.GalleriesFilter.Studios == nil {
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
