package manager

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/pkg/file"
	"github.com/stashapp/stash/pkg/models"
)

// The library's files moved into a library folder, written by another path to the same place
// (on a Mac /Volumes/Macintosh HD/...): the scan takes none of them in, the clean drops what it had.
func TestOwnFoldersInALibraryFolderAreNotScanned(t *testing.T) {
	cfg := config.InitializeEmpty()
	saved := instance
	instance = &Manager{Config: cfg}
	defer func() { instance = saved }()

	library, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(library, "Goonsesh Server")
	for _, dir := range []string{"generated/thumbnails/00", "blobs/0d", "cache"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The same folders by another name: a link to the library's parent, as /Volumes/Macintosh HD is to "/".
	alias := filepath.Join(t.TempDir(), "Macintosh HD")
	if err := os.Symlink(filepath.Dir(library), alias); err != nil {
		t.Fatal(err)
	}
	aliased := filepath.Join(alias, filepath.Base(library), "Goonsesh Server")
	cfg.SetString(config.Generated, filepath.Join(aliased, "generated"))
	cfg.SetString(config.BlobsPath, filepath.Join(aliased, "blobs"))
	cfg.SetString(config.Cache, filepath.Join(aliased, "cache"))

	thumb := filepath.Join(root, "generated", "thumbnails", "00", "a_640.jpg")
	video := filepath.Join(library, "scene.mp4")
	for _, path := range []string{thumb, video} {
		if err := os.WriteFile(path, []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	scan := newScanFilter(cfg, models.Repository{}, time.Time{})
	scan.stashPaths = config.StashConfigs{{Path: library}}
	scan.stashIgnoreFilter = file.NewStashIgnoreFilter()
	clean := newCleanFilter(cfg)
	clean.stashPaths = scan.stashPaths

	ctx := context.Background()
	for _, test := range []struct {
		path string
		want bool
	}{
		{video, true},
		{thumb, false},
		{filepath.Join(root, "generated", "thumbnails", "00"), false},
		{filepath.Join(root, "blobs", "0d"), false},
	} {
		info, err := os.Stat(test.path)
		if err != nil {
			t.Fatal(err)
		}
		if got := scan.Accept(ctx, test.path, info, ""); got != test.want {
			t.Errorf("scan %s: took it in: %v, want %v", test.path, got, test.want)
		}
		if got := clean.Accept(ctx, test.path, info, ""); got != test.want {
			t.Errorf("clean %s: kept it: %v, want %v", test.path, got, test.want)
		}
	}
}
