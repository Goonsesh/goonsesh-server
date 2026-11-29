package api

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"testing"
)

func TestA4KCoverBecomesASmallGridThumbnail(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 3840, 2160))
	for y := 0; y < 2160; y += 7 {
		for x := 0; x < 3840; x++ {
			src.Set(x, y, color.RGBA{uint8(x), uint8(y), 200, 255})
		}
	}
	var cover bytes.Buffer
	if err := jpeg.Encode(&cover, src, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	thumb, err := goonseshResizeCover(cover.Bytes(), goonseshThumbWidth)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := jpeg.Decode(bytes.NewReader(thumb))
	if err != nil {
		t.Fatal(err)
	}
	if got := decoded.Bounds(); got.Dx() != 640 || got.Dy() != 360 {
		t.Fatalf("thumbnail is %dx%d, want 640x360", got.Dx(), got.Dy())
	}
	if len(thumb)*10 > cover.Len() {
		t.Fatalf("thumbnail %d bytes is not much smaller than the %d-byte cover", len(thumb), cover.Len())
	}
}

func TestASmallCoverIsNotBlownUp(t *testing.T) {
	var cover bytes.Buffer
	_ = jpeg.Encode(&cover, image.NewRGBA(image.Rect(0, 0, 320, 180)), nil)
	thumb, err := goonseshResizeCover(cover.Bytes(), goonseshThumbWidth)
	if err != nil {
		t.Fatal(err)
	}
	decoded, _ := jpeg.Decode(bytes.NewReader(thumb))
	if decoded.Bounds().Dx() != 320 {
		t.Fatalf("width %d, want 320", decoded.Bounds().Dx())
	}
}
