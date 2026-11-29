package manager

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/pkg/file"
)

func TestAppleDoubleIsNeitherScannedNorKept(t *testing.T) {
	cfg := config.InitializeEmpty()
	saved := instance
	instance = &Manager{Config: cfg}
	defer func() { instance = saved }()

	dir := t.TempDir()
	write := func(name string) os.FileInfo {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte{0x00, 0x05, 0x16, 0x07}, 0o644); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	if err := os.Mkdir(filepath.Join(dir, "._a folder"), 0o755); err != nil {
		t.Fatal(err)
	}
	folderInfo, err := os.Stat(filepath.Join(dir, "._a folder"))
	if err != nil {
		t.Fatal(err)
	}

	scan := &scanFilter{
		extensionConfig:   newExtensionConfig(cfg),
		stashPaths:        config.StashConfigs{{Path: dir}},
		generatedPath:     t.TempDir(),
		stashIgnoreFilter: file.NewStashIgnoreFilter(),
	}
	clean := newCleanFilter(cfg)
	clean.stashPaths = scan.stashPaths
	clean.generatedPath = scan.generatedPath

	ctx := context.Background()
	for _, test := range []struct {
		name string
		info os.FileInfo
		want bool
	}{
		{"photo_001.jpg", write("photo_001.jpg"), true},
		{"._photo_001.jpg", write("._photo_001.jpg"), false},
		{"._scene.mp4", write("._scene.mp4"), false},
		{"._set.zip", write("._set.zip"), false},
		{"._a folder", folderInfo, true},
	} {
		path := filepath.Join(dir, test.name)
		if got := scan.Accept(ctx, path, test.info, ""); got != test.want {
			t.Errorf("scan %s: took it in: %v, want %v", test.name, got, test.want)
		}
		if got := clean.Accept(ctx, path, test.info, ""); got != test.want {
			t.Errorf("clean %s: kept it: %v, want %v", test.name, got, test.want)
		}
	}

	// In a zip's __MACOSX folder, as in a folder.
	inZip := filepath.Join(dir, "set.zip", "__MACOSX", "._photo_001.jpg")
	info := write("._inzip.jpg")
	if scan.Accept(ctx, inZip, info, filepath.Join(dir, "set.zip")) {
		t.Errorf("a zip's macOS metadata was taken in")
	}
}
