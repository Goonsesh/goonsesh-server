package screen

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"runtime"
	"testing"
)

func TestWallpaperSpan(t *testing.T) {
	screens := []Display{{Bounds: image.Rect(0, 0, 96, 64)}, {Bounds: image.Rect(-64, -32, 0, 64)}}
	if len(WallpaperLayout(screens, false)) != 1 || len(WallpaperLayout(screens, true)) != 2 {
		t.Fatal("wrong number of photos")
	}
	photo := func(c color.RGBA) []byte {
		im := image.NewRGBA(image.Rect(0, 0, 16, 16))
		for y := range 16 {
			for x := range 16 {
				im.Set(x, y, c)
			}
		}
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, im, nil); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	data, err := spanPhotos(screens, [][]byte{photo(color.RGBA{R: 255, A: 255}), photo(color.RGBA{B: 255, A: 255})})
	if err != nil {
		t.Fatal(err)
	}
	im, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil || im.Bounds() != image.Rect(0, 0, 160, 96) {
		t.Fatal("wrong desktop bounds")
	}
	r, _, _, _ := im.At(100, 50).RGBA()
	_, _, b, _ := im.At(10, 12).RGBA()
	if r < 60000 || b < 60000 {
		t.Fatal("photos on wrong screens")
	}
}

// An 8K screen beside a 4K one is more than one picture can span. Both show the same photo then.
func TestWallpaperOfALargeDesktop(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("every screen has its own picture there")
	}
	screens := []Display{{Bounds: image.Rect(0, 0, 7680, 4320)}, {Bounds: image.Rect(7680, 0, 11520, 4320)}}
	if got := WallpaperLayout(screens, true); len(got) != 1 {
		t.Fatalf("%d photos", len(got))
	}
}

func TestCanvasOf(t *testing.T) {
	if _, ok := canvasOf([]Display{{Bounds: image.Rect(0, 0, 3840, 2160)}, {Bounds: image.Rect(3840, 0, 7680, 2160)}}); !ok {
		t.Fatal("two 4K screens fit")
	}
	if _, ok := canvasOf([]Display{{Bounds: image.Rect(0, 0, 7680, 4320)}, {Bounds: image.Rect(7680, 0, 11520, 4320)}}); ok {
		t.Fatal("8K beside 4K does not")
	}
}
