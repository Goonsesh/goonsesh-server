package api

import (
	"testing"
	"time"

	"github.com/stashapp/stash/pkg/models"
)

func TestGoonseshKeyLimit(t *testing.T) {
	for raw, want := range map[string]int{"": 1000, "0": 1000, "-3": 1000, "x": 1000, "40": 40, "99999": 5000} {
		if got := goonseshKeyLimit(raw); got != want {
			t.Errorf("limit %q: got %d, want %d", raw, got, want)
		}
	}
}

func TestGoonseshSortKey(t *testing.T) {
	created := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	rating := 80
	date, _ := models.ParseDate("2024-05-01")
	scene := &models.Scene{ID: 7, CreatedAt: created, Rating: &rating, Date: &date}
	file := &models.VideoFile{Duration: 61.5, BaseFile: &models.BaseFile{Basename: "Pool Day.mp4", Size: 4096}}
	cases := map[string]any{
		"added":    created.UnixMilli(),
		"released": "2024-05-01",
		"longest":  61.5,
		"shortest": 61.5,
		"biggest":  int64(4096),
		"rating":   80,
		"random":   3,
		"title":    "Pool Day", // no title of its own: the file's name
	}
	for sort, want := range cases {
		if got := goonseshSortKey(sort, 3, scene, file); got != want {
			t.Errorf("%s: got %#v, want %#v", sort, got, want)
		}
	}
	// Without the file (an order that does not need it), and an unrated, undated scene.
	bare := &models.Scene{ID: 8, CreatedAt: created}
	if got := goonseshSortKey("released", 0, bare, nil); got != "" {
		t.Errorf("released without a date: %#v", got)
	}
	if got := goonseshSortKey("rating", 0, bare, nil); got != 0 {
		t.Errorf("rating without one: %#v", got)
	}
}
