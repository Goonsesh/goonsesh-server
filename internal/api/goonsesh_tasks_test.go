package api

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stashapp/stash/pkg/models"
	"strings"

	"github.com/stashapp/stash/internal/goonsesh"
)

func TestGoonseshScanEvery(t *testing.T) {
	for raw, want := range map[string]time.Duration{"": 30 * time.Minute, "x": 30 * time.Minute, "-1": 30 * time.Minute, "0": 0, "5": 5 * time.Minute} {
		if got := goonseshScanEvery(raw); got != want {
			t.Errorf("%q: got %v, want %v", raw, got, want)
		}
	}
}

// A drive that is not plugged in must never be cleaned: its every file would look gone.
func TestGoonseshCleanRootsSkipMissingAndEmptyFolders(t *testing.T) {
	dir := t.TempDir()
	full := filepath.Join(dir, "full")
	empty := filepath.Join(dir, "empty")
	_ = os.MkdirAll(full, 0o755)
	_ = os.MkdirAll(empty, 0o755)
	_ = os.WriteFile(filepath.Join(full, "a.mp4"), []byte("x"), 0o600)
	got := goonseshCleanRoots([]string{full, empty, filepath.Join(dir, "unplugged")})
	if len(got) != 1 || got[0] != full {
		t.Fatalf("got %v", got)
	}
}

func TestGoonseshFolderNamesNeverFullPaths(t *testing.T) {
	got := goonseshFolderNames([]string{"/Users/someone/Videos/Library", "/mnt/disk2/", "/"})
	if len(got) != 2 || got[0] != "Library" || got[1] != "disk2" {
		t.Fatalf("got %v", got)
	}
}

func TestGoonseshBoardKeepsTheLastFinished(t *testing.T) {
	b := &goonseshTaskBoard{pushing: map[int]bool{}}
	running := b.add("push", "running", 7)
	for i := 0; i < goonseshFinishedKept+5; i++ {
		b.finish(b.add("scan", "done", 0), i%2 == 0)
	}
	jobs := b.snapshot(nil)
	if len(jobs) != goonseshFinishedKept+1 {
		t.Fatalf("kept %d", len(jobs))
	}
	if jobs[0].ID != running.ID || jobs[0].Status != "running" || jobs[0].SceneID != 7 {
		t.Fatalf("the running push went: %+v", jobs[0])
	}
	b.progress(running, 0.5)
	b.finish(running, true)
	if got := b.snapshot(nil)[0]; got.Status != "done" || got.Progress != 1 || got.FinishedAt == "" {
		t.Fatalf("finished push: %+v", got)
	}
}

// A clean-up forgets the few files a member deleted, and waits when a large part of a folder is
// gone at once.
func TestWhenACleanUpWaitsForTheMember(t *testing.T) {
	for _, test := range []struct {
		missing, total int
		want           bool
	}{
		{0, 1000, false},
		{4, 4, false},     // a handful, even if it is everything
		{4, 1000, false},  // a few deleted videos
		{5, 40, true},     // an eighth of a small folder
		{49, 1400, false}, // a clear-out
		{50, 1400, true},  // a subfolder that was moved
		{140, 1400, true},
		{5, 51, false},
	} {
		if got := goonseshHoldsClean(test.missing, test.total); got != test.want {
			t.Errorf("%d of %d missing: %v, want %v", test.missing, test.total, got, test.want)
		}
	}
}

func TestCountingAFoldersMissingFiles(t *testing.T) {
	lib := newLookupLibrary(t)
	for i := 0; i < 6; i++ {
		name := fmt.Sprintf("v%d.mp4", i)
		lib.video(name, models.Scene{})
		if i < 2 {
			if err := os.WriteFile(filepath.Join(lib.dir, name), []byte("v"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	missing, total := goonseshMissingFiles(context.Background(), lib.repo, lib.dir)
	if missing != 4 || total != 6 {
		t.Errorf("%d of %d missing, want 4 of 6", missing, total)
	}
}

func TestWhichSourceLinksAreReported(t *testing.T) {
	long := "https://studio.example/" + string(make([]byte, 2100))
	got := goonseshSourceLinks([]string{
		" https://studio.example/a ", "ftp://studio.example/b", "https://studio.example/a", long, "http://studio.example/c",
		"https://1.example", "https://2.example", "https://3.example", "https://4.example",
	})
	if fmt.Sprint(got) != "[https://studio.example/a http://studio.example/c https://1.example https://2.example https://3.example]" {
		t.Errorf("links = %v", got)
	}
	if goonseshSourceLinks(nil) == nil {
		t.Error("no links must be an empty list, not null")
	}
	none := goonsesh.SceneMeta{}
	a, b := goonseshLinksDigest([]string{"https://x.example/1"}, none), goonseshLinksDigest([]string{"https://x.example/2"}, none)
	if a == b || a != goonseshLinksDigest([]string{"https://x.example/1"}, none) || goonseshLinksDigest(nil, none) == a {
		t.Error("the digest does not tell link lists apart")
	}
	// What a video says it is is part of what was reported: a new title reports it again.
	titled := goonsesh.SceneMeta{Title: "Poolside", Performers: []string{"Ann"}}
	if goonseshLinksDigest(nil, titled) == goonseshLinksDigest(nil, none) ||
		goonseshLinksDigest(nil, titled) != goonseshLinksDigest(nil, goonsesh.SceneMeta{Title: "Poolside", Performers: []string{"Ann"}}) ||
		!none.Empty() || titled.Empty() {
		t.Error("the digest does not tell what a video says apart")
	}
	if got := goonseshMetaNames([]string{" Ann  Lee ", "ann lee", "", "Bea"}, 2); fmt.Sprint(got) != "[Ann Lee Bea]" {
		t.Errorf("names = %v", got)
	}
	if got := goonseshCut("  ä"+strings.Repeat("b", 10), 4); got != "äbbb" {
		t.Errorf("cut = %q", got)
	}
}
