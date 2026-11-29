package api

import (
	"path/filepath"
	"testing"
	"time"
)

// A video that could not be read is left out of the next runs — a day, then a week — and tried at
// once when its file is another one or the member asks; one that is fine again is forgotten.
func TestAVideoThatCannotBeReadIsNotTriedAtEveryRun(t *testing.T) {
	path := filepath.Join(t.TempDir(), goonseshUnreadableFile)
	store := &goonseshUnreadableStore{byID: map[int]*goonseshUnreadable{}, path: path, ready: true}
	start := time.Unix(2_000_000_000, 0)
	skip := func(id int, key string, after time.Duration) bool {
		store.mu.Lock()
		defer store.mu.Unlock()
		return store.skip(id, key, start.Add(after))
	}

	if skip(7, "hash-a", 0) {
		t.Fatal("a video nobody has tried is left out")
	}
	// The run tried 7 and 8; 7 came out without its fingerprint.
	store.note(map[int]bool{7: true, 8: true}, map[int][2]string{7: {"hash-a", "broken.mp4"}}, start)
	if !skip(7, "hash-a", 30*time.Minute) || !skip(7, "hash-a", 23*time.Hour) {
		t.Error("tried again within a day")
	}
	if skip(7, "hash-a", 25*time.Hour) {
		t.Error("not tried again after a day")
	}
	if skip(7, "hash-b", time.Minute) {
		t.Error("another file under the same video is left out")
	}
	if skip(8, "hash-x", time.Minute) {
		t.Error("a video that was fine is left out")
	}

	// It fails again a day later: now it waits a week.
	store.note(map[int]bool{7: true}, map[int][2]string{7: {"hash-a", "broken.mp4"}}, start.Add(25*time.Hour))
	if !skip(7, "hash-a", 25*time.Hour+6*24*time.Hour) || skip(7, "hash-a", 25*time.Hour+8*24*time.Hour) {
		t.Error("the second failure does not wait a week")
	}
	// A run that did not try it (it was left out) says nothing about it.
	store.note(map[int]bool{8: true}, map[int][2]string{7: {"hash-a", "broken.mp4"}}, start.Add(26*time.Hour))
	if got := store.byID[7]; got == nil || got.Tries != 2 {
		t.Errorf("a run that left it out counted as a try: %+v", got)
	}
	if list := store.list(); len(list) != 1 || list[0]["name"] != "broken.mp4" || list[0]["sceneId"] != 7 {
		t.Errorf("what the page shows: %v", list)
	}

	// Kept across a restart.
	again := &goonseshUnreadableStore{byID: map[int]*goonseshUnreadable{}, path: path}
	again.mu.Lock()
	again.load()
	kept := again.byID[7]
	again.mu.Unlock()
	if kept == nil || kept.Key != "hash-a" || kept.Tries != 2 {
		t.Errorf("not kept: %+v", kept)
	}

	// Downloaded again and readable: forgotten. Asked for by hand: everything is tried again.
	store.note(map[int]bool{7: true}, map[int][2]string{}, start.Add(27*time.Hour))
	if len(store.list()) != 0 {
		t.Error("a video that is fine again is still listed")
	}
	store.note(map[int]bool{9: true}, map[int][2]string{9: {"hash-c", "other.mp4"}}, start)
	store.forgetAll()
	if skip(9, "hash-c", time.Minute) {
		t.Error("asked for by hand, and still left out")
	}
}
