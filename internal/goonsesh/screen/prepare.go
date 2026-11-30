package screen

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"os"
	"path/filepath"

	"github.com/disintegration/imaging"

	// Photos come as WebP too; imaging decodes through image.Decode.
	_ "golang.org/x/image/webp"
)

// A photo for the screen is made to the screen's size here, once: every system then shows a plain
// JPEG of exactly that size. That is also what makes a photo inside a zip usable at all (a
// background has to be a file), and what lets the screen saver stay simple.

// How far a photo's shape may differ from the screen's before it is shown whole on a blurred copy
// of itself instead of cut to fill: a portrait photo on a wide screen would lose most of itself.
const coverTolerance = 1.35

// Prepare decodes a photo (JPEG, PNG, GIF's first frame, WebP, BMP, TIFF), turns it upright and
// makes it a JPEG of exactly size.
func Prepare(r io.Reader, size Size) ([]byte, error) {
	if size.Width <= 0 || size.Height <= 0 {
		return nil, errors.New("no size")
	}
	img, err := imaging.Decode(r, imaging.AutoOrientation(true))
	if err != nil {
		return nil, fmt.Errorf("not a picture: %w", err)
	}
	b := img.Bounds()
	if b.Dx() < 16 || b.Dy() < 16 {
		return nil, errors.New("too small")
	}
	out := Compose(img, size)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: 88}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Compose fills size with the photo: cut to cover when its shape is close to the screen's, whole on
// a darkened, blurred cover of itself when it is not.
func Compose(img image.Image, size Size) *image.NRGBA {
	b := img.Bounds()
	photo := float64(b.Dx()) / float64(b.Dy())
	screen := float64(size.Width) / float64(size.Height)
	ratio := photo / screen
	if ratio < 1 {
		ratio = 1 / ratio
	}
	if ratio <= coverTolerance {
		return imaging.Fill(img, size.Width, size.Height, imaging.Center, imaging.Lanczos)
	}
	// The backdrop: small first, so the blur is cheap, then up to size.
	backdrop := imaging.Fill(img, max(size.Width/8, 1), max(size.Height/8, 1), imaging.Center, imaging.Linear)
	backdrop = imaging.Blur(backdrop, 6)
	backdrop = imaging.AdjustBrightness(backdrop, -35)
	canvas := imaging.Resize(backdrop, size.Width, size.Height, imaging.Linear)
	whole := imaging.Fit(img, size.Width, size.Height, imaging.Lanczos)
	return imaging.PasteCenter(canvas, whole)
}

// Blank is a black picture of size: what a background shows while nothing else is there.
func Blank(size Size) *image.NRGBA {
	return imaging.New(size.Width, size.Height, color.Black)
}

// WriteFileAtomic writes data under a temporary name and renames it into place, so a reader (the
// screen saver, the system) never sees half a photo.
func WriteFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Chmod(name, 0o644); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}
