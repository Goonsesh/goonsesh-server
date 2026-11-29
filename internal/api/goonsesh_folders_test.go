package api

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stashapp/stash/internal/manager/config"
)

func TestAFolderInsideAnother(t *testing.T) {
	sep := string(filepath.Separator)
	root := sep + "media" + sep + "drive"
	for _, test := range []struct {
		path string
		want bool
	}{
		{root, true},
		{root + sep + "videos", true},
		{root + "2", false}, // a name that only starts the same
		{sep + "media", false},
	} {
		if got := goonseshInside(test.path, root); got != test.want {
			t.Errorf("%q in %q: %v", test.path, root, got)
		}
	}
	// A whole drive ends in its separator already.
	if !goonseshInside(sep+"videos", sep) || !goonseshInside(sep, sep) {
		t.Error("a folder on the root is inside it")
	}
	insensitive := runtime.GOOS == "windows" || runtime.GOOS == "darwin"
	if got := goonseshInside(sep+"Media"+sep+"Drive"+sep+"x", root); got != insensitive {
		t.Errorf("another case: %v, want %v on %s", got, insensitive, runtime.GOOS)
	}
}

// A folder typed by its path: any folder of videos, but not everything the member has (the home
// folder, a folder above it, the disk) and not this server's own data.
func TestAFolderTypedByItsPath(t *testing.T) {
	home, data := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("GOONSESH_DATA_DIR", data)
	videos := filepath.Join(home, "Videos", "collection")
	elsewhere := t.TempDir()
	for _, dir := range []string{videos, filepath.Join(data, "generated")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(elsewhere, "a.mp4")
	if err := os.WriteFile(file, []byte("v"), 0o644); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{
		videos:                           true,
		" " + videos + " ":               true,
		elsewhere:                        true,
		home:                             false,
		filepath.Dir(home):               false,
		data:                             false,
		filepath.Join(data, "generated"): false,
		filepath.Join(home, "missing"):   false,
		file:                             false,
		"videos":                         false,
		"":                               false,
	} {
		if _, got := goonseshAddable(path); got != want {
			t.Errorf("%q: %v, want %v", path, got, want)
		}
	}
	if runtime.GOOS != "windows" {
		if _, ok := goonseshAddable("/"); ok {
			t.Error("the whole disk was taken")
		}
	}
	// The places offered without typing are the home folder's own video folders, where they exist.
	if err := os.MkdirAll(filepath.Join(home, "Downloads"), 0o755); err != nil {
		t.Fatal(err)
	}
	places := goonseshPlaces()
	if len(places) != 2 || places[0] != filepath.Join(home, "Videos") || places[1] != filepath.Join(home, "Downloads") {
		t.Errorf("places = %v", places)
	}
	if _, _, ok := goonseshBrowsable(videos); !ok {
		t.Error("a folder in Videos cannot be looked into")
	}
	if _, _, ok := goonseshBrowsable(home); ok {
		t.Error("the home folder can be looked into")
	}
}

func TestAFoldersNameInAList(t *testing.T) {
	sep := string(filepath.Separator)
	if got := goonseshFolderName(sep + "media" + sep + "drive"); got != "drive" {
		t.Errorf("a folder: %q", got)
	}
	if runtime.GOOS == "windows" {
		if got := goonseshFolderName(`D:\`); got != "D:" {
			t.Errorf("a drive: %q", got)
		}
	}
}

// The photos switch changes the one folder it is flipped on, found by its path — the folders are
// new values on every read — and leaves the others and their order alone.
func TestAFoldersPhotosSwitch(t *testing.T) {
	read := func() []*config.StashConfig {
		return []*config.StashConfig{
			{Path: "/media/a", ExcludeImage: true},
			nil,
			{Path: "/media/b/", ExcludeImage: true, ExcludeVideo: true},
		}
	}
	on := goonseshWithPhotos(read(), "/media/b", true)
	if len(on) != 2 || on[0].Path != "/media/a" || !on[0].ExcludeImage {
		t.Fatalf("the other folder changed: %+v", on[0])
	}
	if on[1].ExcludeImage || !on[1].ExcludeVideo {
		t.Fatalf("switched on: %+v", on[1])
	}
	if off := goonseshWithPhotos(on, "/media/b", false); !off[1].ExcludeImage {
		t.Fatalf("switched off: %+v", off[1])
	}
}
