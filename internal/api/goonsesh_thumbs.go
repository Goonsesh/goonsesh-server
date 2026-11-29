package api

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	_ "image/png" // covers can be PNG
	"net/http"
	"os"
	"path/filepath"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // or WebP

	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/pkg/logger"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

// Covers for the library grid. Stash keeps a scene's cover at the video's own size — a 4K library's
// are a megabyte or more each, so a page of twenty was twenty megabytes before anything showed (and
// far worse through the relay). A grid card needs ~640 pixels: made once per cover, kept on disk
// beside the server's config, ~50 KB each.
const (
	goonseshThumbWidth   = 640
	goonseshThumbQuality = 80
)

// Decoding a 4K JPEG takes a moment of CPU; a page of new covers must not take all of it at once.
var goonseshThumbSlots = make(chan struct{}, 4)

func goonseshThumbDir() string {
	return filepath.Join(config.GetInstance().GetConfigPath(), "goonsesh-thumbs")
}

// goonseshSceneThumb serves /goonsesh/scene/{id}/thumb. No cover yet: 404, and the card shows its
// plain frame until the server has made one.
func goonseshSceneThumb(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scene := r.Context().Value(sceneKey).(*models.Scene)
		// A new cover is a scene update, so the update time names this version of it.
		path := filepath.Join(goonseshThumbDir(), fmt.Sprintf("%d-%d.jpg", scene.ID, scene.UpdatedAt.Unix()))
		if data, err := os.ReadFile(path); err == nil {
			serveGoonseshThumb(w, data)
			return
		}

		goonseshThumbSlots <- struct{}{}
		defer func() { <-goonseshThumbSlots }()
		var cover []byte
		if err := txn.WithReadTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
			var err error
			cover, err = repo.Scene.GetCover(ctx, scene.ID)
			return err
		}); err != nil || len(cover) == 0 {
			http.NotFound(w, r)
			return
		}
		data, err := goonseshResizeCover(cover, goonseshThumbWidth)
		if err != nil {
			// Something image/* cannot read: the original is still better than nothing.
			serveGoonseshThumb(w, cover)
			return
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err == nil {
			if err := os.WriteFile(path, data, 0o644); err != nil {
				logger.Warnf("[goonsesh] keeping a cover thumbnail: %v", err)
			}
		}
		serveGoonseshThumb(w, data)
	}
}

func serveGoonseshThumb(w http.ResponseWriter, data []byte) {
	w.Header().Set("Content-Type", http.DetectContentType(data))
	w.Header().Set("Cache-Control", "private, max-age=86400")
	_, _ = w.Write(data)
}

// goonseshResizeCover scales a cover down to `width` pixels wide (never up) as a JPEG.
func goonseshResizeCover(cover []byte, width int) ([]byte, error) {
	src, _, err := image.Decode(bytes.NewReader(cover))
	if err != nil {
		return nil, err
	}
	bounds := src.Bounds()
	if bounds.Dx() > width {
		height := bounds.Dy() * width / bounds.Dx()
		dst := image.NewRGBA(image.Rect(0, 0, width, max(1, height)))
		draw.CatmullRom.Scale(dst, dst.Bounds(), src, bounds, draw.Src, nil)
		src = dst
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, src, &jpeg.Options{Quality: goonseshThumbQuality}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
