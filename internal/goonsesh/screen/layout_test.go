package screen

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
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
