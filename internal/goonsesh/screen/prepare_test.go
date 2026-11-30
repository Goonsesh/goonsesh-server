package screen

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func testPhoto(t *testing.T, w, h int, encode func(*bytes.Buffer, image.Image) error) *bytes.Buffer {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.NRGBA{R: uint8(x * 255 / w), G: uint8(y * 255 / h), B: 120, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return &buf
}

func TestPrepareMakesExactlyTheScreenSize(t *testing.T) {
	cases := []struct {
		name   string
		w, h   int
		encode func(*bytes.Buffer, image.Image) error
		screen Size
	}{
		{"landscape jpeg on a wide screen", 1200, 800, func(b *bytes.Buffer, i image.Image) error { return jpeg.Encode(b, i, nil) }, Size{1920, 1080}},
		{"portrait png on a wide screen", 600, 900, func(b *bytes.Buffer, i image.Image) error { return png.Encode(b, i) }, Size{1920, 1080}},
		{"wide photo on a tall screen", 1600, 900, func(b *bytes.Buffer, i image.Image) error { return png.Encode(b, i) }, Size{1080, 1920}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, err := Prepare(testPhoto(t, c.w, c.h, c.encode), c.screen)
			if err != nil {
				t.Fatal(err)
			}
			cfg, format, err := image.DecodeConfig(bytes.NewReader(out))
			if err != nil {
				t.Fatal(err)
			}
			if format != "jpeg" || cfg.Width != c.screen.Width || cfg.Height != c.screen.Height {
				t.Fatalf("got %s %dx%d, want jpeg %dx%d", format, cfg.Width, cfg.Height, c.screen.Width, c.screen.Height)
			}
		})
	}
}

func TestPrepareRefusesWhatIsNoPicture(t *testing.T) {
	if _, err := Prepare(bytes.NewReader([]byte("not a picture")), Size{100, 100}); err == nil {
		t.Fatal("expected an error")
	}
	if _, err := Prepare(testPhoto(t, 10, 10, func(b *bytes.Buffer, i image.Image) error { return png.Encode(b, i) }), Size{100, 100}); err == nil {
		t.Fatal("a 10x10 icon is no photo for a screen")
	}
}

func TestClampKeepsTheShape(t *testing.T) {
	got := Clamp(Size{7680, 4320})
	if got.Width != 5120 || got.Height != 2880 {
		t.Fatalf("8K: got %v", got)
	}
	if got := Clamp(Size{2560, 1440}); got != (Size{2560, 1440}) {
		t.Fatalf("1440p changed: %v", got)
	}
}

func TestWriteFileAtomicLeavesNoTemporaryFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "photos", "a.jpg")
	if err := WriteFileAtomic(path, []byte("one")); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(path, []byte("two")); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Fatalf("left behind: %v", entries)
	}
	if data, _ := os.ReadFile(path); string(data) != "two" {
		t.Fatalf("got %q", data)
	}
}
