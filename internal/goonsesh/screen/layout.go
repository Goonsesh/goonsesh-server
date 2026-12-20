package screen

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"os"
	"runtime"

	"golang.org/x/image/draw"
)

// Display keeps the desktop coordinates separate from the photo resolution.
// The latter can be higher on a scaled display.
type Display struct {
	Size
	Bounds image.Rectangle
}

// WallpaperLayout also handles mirroring: two panels covering the same desktop
// area cannot show independent parts of a spanned picture.
func WallpaperLayout(displays []Display, separate bool) []Display {
	if len(displays) == 0 {
		return nil
	}
	if !separate {
		return displays[:1]
	}
	if runtime.GOOS != "darwin" {
		// More than one picture can span (an 8K screen beside a 4K one): the same photo on each.
		if _, ok := canvasOf(displays); !ok {
			return displays[:1]
		}
		for i, d := range displays {
			if d.Bounds.Empty() {
				return displays[:1]
			}
			for _, previous := range displays[:i] {
				if previous.Bounds.Overlaps(d.Bounds) {
					return displays[:1]
				}
			}
		}
	}
	return displays
}

// PrepareWallpapers prepares every picture before changing the desktop. On
// macOS each background window reads its own file. Windows and GNOME display
// one canvas across the virtual desktop, including offsets and gaps.
func PrepareWallpapers(path string, displays []Display, photos [][]byte) ([]string, error) {
	if len(photos) == 0 || len(photos) != len(displays) {
		return nil, ErrUnsupported
	}
	if len(photos) > 1 && runtime.GOOS != "darwin" {
		data, err := spanPhotos(displays, photos)
		if err != nil {
			return nil, err
		}
		photos = [][]byte{data}
	}
	paths := make([]string, len(photos))
	for i, data := range photos {
		paths[i] = path + ".jpg"
		if i > 0 {
			paths[i] = fmt.Sprintf("%s-%d.jpg", path, i)
		}
		if err := WriteFileAtomic(paths[i], data); err != nil {
			for _, written := range paths[:i] {
				_ = os.Remove(written)
			}
			return nil, err
		}
	}
	return paths, nil
}

// canvasOf is the desktop the displays cover, and whether one picture can span it. It bounds the
// memory, even with distant displays or a malformed layout.
func canvasOf(displays []Display) (image.Rectangle, bool) {
	var bounds image.Rectangle
	for _, d := range displays {
		bounds = bounds.Union(d.Bounds)
	}
	return bounds, !bounds.Empty() && bounds.Dx() <= 32768 && bounds.Dy() <= 32768 && bounds.Dx()*bounds.Dy() <= 48_000_000
}

func spanPhotos(displays []Display, photos [][]byte) ([]byte, error) {
	bounds, ok := canvasOf(displays)
	if !ok {
		return nil, errors.New("desktop layout is too large")
	}
	canvas := image.NewRGBA(bounds)
	for i, d := range displays {
		img, err := jpeg.Decode(bytes.NewReader(photos[i]))
		if err != nil {
			return nil, err
		}
		draw.BiLinear.Scale(canvas, d.Bounds, img, img.Bounds(), draw.Src, nil)
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, canvas, &jpeg.Options{Quality: 92}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
