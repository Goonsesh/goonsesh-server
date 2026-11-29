package goonsesh

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"
)

func writeZip(t *testing.T, path string, names ...string) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(file)
	for _, name := range names {
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = entry.Write([]byte("x"))
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	file.Close()
}

func touch(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// A zip beside a folder that holds all its pictures is that photo set a second time.
func TestUnpackedBeside(t *testing.T) {
	dir := t.TempDir()
	touch(t, filepath.Join(dir, "105061", "01.jpg"), filepath.Join(dir, "105061", "02.JPG"), filepath.Join(dir, "105061", "extra.txt"))
	writeZip(t, filepath.Join(dir, "105061.zip"), "01.jpg", "02.jpg", "__MACOSX/._01.jpg")
	if !UnpackedBeside(filepath.Join(dir, "105061.zip")) {
		t.Error("the unpacked zip was not seen as one")
	}

	// A zip that packs its folder, and one whose pictures lie deeper.
	touch(t, filepath.Join(dir, "deep", "inner", "a.png"))
	writeZip(t, filepath.Join(dir, "deep.zip"), "deep/a.png")
	if !UnpackedBeside(filepath.Join(dir, "deep.zip")) {
		t.Error("pictures in a folder inside were not found")
	}

	// The folder lacks a picture: the zip has more, it stays.
	touch(t, filepath.Join(dir, "half", "01.jpg"))
	writeZip(t, filepath.Join(dir, "half.zip"), "01.jpg", "02.jpg")
	// No folder, and no pictures in the zip.
	writeZip(t, filepath.Join(dir, "alone.zip"), "01.jpg")
	touch(t, filepath.Join(dir, "docs", "a.txt"))
	writeZip(t, filepath.Join(dir, "docs.zip"), "a.txt")
	for _, name := range []string{"half.zip", "alone.zip", "docs.zip", "none.zip"} {
		if UnpackedBeside(filepath.Join(dir, name)) {
			t.Errorf("%s was taken for an unpacked zip", name)
		}
	}

	// The picture arrives later: the answer follows.
	touch(t, filepath.Join(dir, "half", "02.jpg"))
	if !UnpackedBeside(filepath.Join(dir, "half.zip")) {
		t.Error("the folder was completed, the zip still counted")
	}
}

func TestSameNames(t *testing.T) {
	for _, tc := range []struct {
		set, video string
		same       bool
	}{
		{"105976", "BLACKED_105976_2160P", true},
		{"Pool Party photos", "Pool Party", true},
		{"pool.party", "Studio - Pool Party - 1080p", true},
		{"Studio - Pool Party (pics)", "Pool Party", true},
		{"Pool Party 2160p", "Pool Party 720p", true},
		{"105976", "BLACKED_1059760_2160P", false}, // a longer number is another number
		{"Party", "Pool Party", true},
		{"Pool", "Pool Party", false}, // four letters name nothing
		{"2160p", "BLACKED_105976_2160P", false},
		{"1080", "Scene 1080", false},
		{"photos", "Pool Party", false},
		{"Party Pool", "Pool Party", false}, // the same words in another order
		{"Beach Day", "Pool Party", false},
	} {
		if got := SameNames(tc.set, tc.video); got != tc.same {
			t.Errorf("SameNames(%q, %q) = %v", tc.set, tc.video, got)
		}
	}
}

func TestVideoForPhotoSet(t *testing.T) {
	root := t.TempDir()
	p := func(parts ...string) string { return filepath.Join(append([]string{root}, parts...)...) }
	videos := []string{
		p("BLACKED_105976_2160P.mp4"),
		p("scenes", "Pool Party.mp4"),
		p("scenes", "Pool Party 2.mp4"),
		p("one", "the only video.mp4"),
		p("elsewhere", "Beach Day 1080p.mp4"),
		p("two", "a.mp4"), p("two", "b.mp4"),
	}
	touch(t, videos...)
	for _, dir := range []string{p("105976"), p("one", "photos"), p("two", "pics"), p("sets", "Beach Day"), p("scenes", "Pool Party")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for set, want := range map[string]string{
		p("105976"):                 p("BLACKED_105976_2160P.mp4"),  // a folder beside its video
		p("105976.zip"):             p("BLACKED_105976_2160P.mp4"),  // a zip that is not there is named like a file
		p("one", "photos"):          p("one", "the only video.mp4"), // "photos" beside the only video
		p("two", "pics"):            "",                             // … beside two videos
		p("sets", "Beach Day"):      p("elsewhere", "Beach Day 1080p.mp4"),
		p("scenes", "Pool Party"):   p("scenes", "Pool Party.mp4"), // fits two beside it, one exactly
		p("scenes", "Party photos"): "",                            // fits two, neither exactly
		p("sets", "Nothing Here"):   "",
	} {
		if got := VideoForPhotoSet(set, videos); got != want {
			t.Errorf("VideoForPhotoSet(%s) = %q, want %q", set, got, want)
		}
	}
}
