package goonsesh

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// A smaller copy of a video (internal/api/goonsesh_lowres.go): the Gooncave plays up to nine videos
// at once, and nine originals in full resolution are more than many computers decode smoothly.
// goonsesh's own clips come at 720p per screen there; a copy gives the member's videos the same.

// LowResShortSide is the copy's shorter side in pixels: 720p for a landscape video, 720 wide for a
// portrait one.
const LowResShortSide = 720

// LowResWanted: a video bigger than the copy would be. Anything else plays as it is.
func LowResWanted(width, height int) bool {
	return min(width, height) > LowResShortSide
}

// LowResArgs is ffmpeg's command line for the copy: H.264 and AAC in an MP4 every browser plays,
// with its index at the front so playing can start before the file is read to its end.
func LowResArgs(src, dst string, width, height int) []string {
	scale := fmt.Sprintf("scale=-2:%d", LowResShortSide)
	if height > width {
		scale = fmt.Sprintf("scale=%d:-2", LowResShortSide)
	}
	return []string{
		"-hide_banner", "-loglevel", "error", "-y",
		"-i", src,
		"-map", "0:v:0", "-map", "0:a:0?",
		"-vf", scale,
		"-c:v", "libx264", "-preset", "veryfast", "-crf", "23", "-pix_fmt", "yuv420p",
		"-c:a", "aac", "-b:a", "128k", "-ac", "2",
		"-movflags", "+faststart",
		"-f", "mp4", dst,
	}
}

// MakeLowRes writes the copy of src to dst, niced like the hashing's ffmpeg. It is written beside
// dst and moved there once whole: dst is either a finished copy or not there.
func MakeLowRes(ctx context.Context, ffmpeg, src, dst string, width, height int) error {
	part := dst + ".part"
	cmd := exec.CommandContext(ctx, ffmpeg, LowResArgs(src, part, width, height)...)
	var complaint bytes.Buffer
	cmd.Stderr = &complaint
	err := startLowPriority(cmd)
	if err == nil {
		err = cmd.Wait()
	}
	if err == nil {
		err = os.Rename(part, dst)
	}
	if err != nil {
		_ = os.Remove(part)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if said := strings.TrimSpace(complaint.String()); said != "" {
			return fmt.Errorf("%w: %s", err, said)
		}
		return err
	}
	return nil
}
