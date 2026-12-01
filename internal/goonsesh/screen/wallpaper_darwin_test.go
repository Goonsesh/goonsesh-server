//go:build darwin && cgo

package screen

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// testdata/wallpaper-store-leftover.plist is a real macOS 27 wallpaper store as Goonsesh Server 0.2.7
// left it (2026-12-01): the member's own picture on every Space but one, whose Space default and
// display still showed a deleted library photo. The lock screen showed that photo.
const leftoverDir = "/Users/anonymous/Library/Application Support/Goonsesh Server/wallpaper"

func storeText(t *testing.T, path string) string {
	t.Helper()
	out, err := exec.Command("/usr/bin/plutil", "-p", path).Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestScrubTakesOutEveryLeftoverAndKeepsTheRest(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("testdata", "wallpaper-store-leftover.plist"))
	if err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(t.TempDir(), "Index.plist")
	if err := os.WriteFile(store, src, 0o644); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(src, []byte("13AF0D90-8B1F-4F34-96A5-E39612330AEB")) {
		t.Fatal("the fixture lost its leftover Space")
	}

	removed, err := scrubStore(store, leftoverDir)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 2 {
		t.Fatalf("took out %d entries, want the leftover Space's default and its display (2)", removed)
	}
	text := storeText(t, store)
	if strings.Contains(text, "13AF0D90-8B1F-4F34-96A5-E39612330AEB") {
		t.Fatal("the leftover Space is still there")
	}
	for _, kept := range []string{"0662169D-A3DC-4C11-9841-80E04D9508DF", "45B18A1C-D903-4931-9C8E-9DE0ADD9E0E5", "AllSpacesAndDisplays", "SystemDefault"} {
		if !strings.Contains(text, kept) {
			t.Fatalf("%s went too", kept)
		}
	}

	// A second look finds nothing more and leaves the file as it is.
	before, _ := os.ReadFile(store)
	if removed, err := scrubStore(store, leftoverDir); err != nil || removed != 0 {
		t.Fatalf("second scrub: %d, %v", removed, err)
	}
	after, _ := os.ReadFile(store)
	if !bytes.Equal(before, after) {
		t.Fatal("a scrub with nothing to take out rewrote the store")
	}
}

func TestScrubLeavesAnotherFoldersPicturesAlone(t *testing.T) {
	src, _ := os.ReadFile(filepath.Join("testdata", "wallpaper-store-leftover.plist"))
	store := filepath.Join(t.TempDir(), "Index.plist")
	_ = os.WriteFile(store, src, 0o644)
	if removed, err := scrubStore(store, "/Users/someone/Pictures"); err != nil || removed != 0 {
		t.Fatalf("took out %d (%v) for a folder nothing points at", removed, err)
	}
}

func TestScrubWithoutAStoreIsNoError(t *testing.T) {
	if _, err := scrubStore(filepath.Join(t.TempDir(), "missing.plist"), leftoverDir); err == nil {
		t.Fatal("a missing store should say so to the caller (scrubWallpaper checks it exists first)")
	}
}

func TestSetStoreShowsThePictureOnEverySpaceAndDisplay(t *testing.T) {
	src, _ := os.ReadFile(filepath.Join("testdata", "wallpaper-store-leftover.plist"))
	store := filepath.Join(t.TempDir(), "Index.plist")
	_ = os.WriteFile(store, src, 0o644)
	picture := "/Users/anonymous/Library/Application Support/Goonsesh Server/wallpaper/wallpaper-2.jpg"
	n, err := setStore(store, picture)
	if err != nil {
		t.Fatal(err)
	}
	// AllSpacesAndDisplays, SystemDefault, 2 displays, 3 Spaces' defaults, 4 displays of Spaces.
	if n != 11 {
		t.Fatalf("set %d entries, want 11", n)
	}
	text := storeText(t, store)
	if strings.Contains(text, "Monterey_Goonsesh.heic") {
		t.Fatal("a Space or display still shows the member's picture")
	}
	if !strings.Contains(text, "com.apple.wallpaper.choice.screen-saver") {
		t.Fatal("the screen saver entries went")
	}
	// The scrub then takes every one of them out again.
	removed, err := scrubStore(store, filepath.Dir(picture))
	if err != nil || removed == 0 {
		t.Fatalf("scrub after set: %d, %v", removed, err)
	}
	if strings.Contains(storeText(t, store), "wallpaper-2.jpg") {
		t.Fatal("the scrub left the picture somewhere")
	}
}
