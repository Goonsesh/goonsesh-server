package goonsesh

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// testdata/pdq_vectors.json is written by goonsesh's own functions/videofp.py (Pillow's resize and
// numpy's DCT): what a frame must hash to here so a video on this computer matches goonsesh's clips.

type pdqCase struct {
	W, H     int
	Gray     string
	Small    string
	Plain    []string
	Mirrored []string
	Portrait []string
	Quality  uint8
}

type pdqVectors struct {
	Cases []pdqCase
	Video struct {
		Frames []string
		W, H   int
		Upload string
	}
}

func loadVectors(t *testing.T) pdqVectors {
	t.Helper()
	raw, err := os.ReadFile("testdata/pdq_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v pdqVectors
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func gray(t *testing.T, w, h int, b64 string) grayFrame {
	t.Helper()
	pix, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(pix) != w*h {
		t.Fatalf("bad picture: %v (%d bytes for %dx%d)", err, len(pix), w, h)
	}
	return grayFrame{w: w, h: h, pix: pix}
}

func words(hexes []string) (out [4]uint64) {
	for i, h := range hexes {
		fmt.Sscanf(h, "%x", &out[i])
	}
	return out
}

func distance(a, b [4]uint64) int {
	n := 0
	for i := range a {
		n += bits.OnesCount64(a[i] ^ b[i])
	}
	return n
}

func TestTheResizeIsPillowsToTheByte(t *testing.T) {
	for _, c := range loadVectors(t).Cases {
		small := luma64(gray(t, c.W, c.H, c.Gray))
		want, _ := base64.StdEncoding.DecodeString(c.Small)
		for y := 0; y < 64; y++ {
			for x := 0; x < 64; x++ {
				if uint8(small[y][x]) != want[y*64+x] {
					t.Fatalf("%dx%d: pixel (%d,%d) is %v, Pillow says %d", c.W, c.H, x, y, small[y][x], want[y*64+x])
				}
			}
		}
	}
}

func TestAFrameHashesAsGoonseshHashesIt(t *testing.T) {
	for _, c := range loadVectors(t).Cases {
		frame := hashFrame(0, gray(t, c.W, c.H, c.Gray))
		// numpy sums in another order than these loops: a coefficient a hair from the median may
		// land on the other side. The matcher allows 40 bits; the port must stay far inside that.
		if d := distance(frame.Plain, words(c.Plain)); d > 2 {
			t.Errorf("%dx%d plain: %d bits off", c.W, c.H, d)
		}
		if d := distance(frame.Mirrored, words(c.Mirrored)); d > 2 {
			t.Errorf("%dx%d mirrored: %d bits off", c.W, c.H, d)
		}
		if frame.Quality != c.Quality {
			t.Errorf("%dx%d quality %d, goonsesh says %d", c.W, c.H, frame.Quality, c.Quality)
		}
		if (c.Portrait != nil) != frame.HasPortrait {
			t.Errorf("%dx%d: portrait cut %v, goonsesh says %v", c.W, c.H, frame.HasPortrait, c.Portrait != nil)
		} else if c.Portrait != nil {
			if d := distance(frame.Portrait, words(c.Portrait)); d > 2 {
				t.Errorf("%dx%d portrait: %d bits off", c.W, c.H, d)
			}
		}
	}
}

func TestTheUploadIsWhatGoonseshReads(t *testing.T) {
	v := loadVectors(t)
	var frames []FingerprintFrame
	for i, b64 := range v.Video.Frames {
		frames = append(frames, hashFrame(float32(i)/fpFPS, gray(t, v.Video.W, v.Video.H, b64)))
	}
	want, _ := base64.StdEncoding.DecodeString(v.Video.Upload)
	got := EncodeFingerprint(frames, false)
	if len(got) != len(want) || !bytes.Equal(got[:9], want[:9]) {
		t.Fatalf("header or size differs: %d vs %d bytes", len(got), len(want))
	}
	// Times, has-portrait and quality exactly; the hashes within the DCT's rounding.
	n := len(frames)
	if !bytes.Equal(got[9:9+4*n], want[9:9+4*n]) || !bytes.Equal(got[len(got)-2*n:], want[len(want)-2*n:]) {
		t.Fatal("times, has-portrait or quality differ")
	}
}

// GOONSESH_FP_VIDEO=<file> GOONSESH_FP_OUT=<file>: hashes a real video with the ffmpeg on PATH, for
// comparing with goonsesh's Python on the same file. Skipped otherwise.
func TestFingerprintARealVideo(t *testing.T) {
	path, out := os.Getenv("GOONSESH_FP_VIDEO"), os.Getenv("GOONSESH_FP_OUT")
	if path == "" || out == "" {
		t.Skip("GOONSESH_FP_VIDEO not set")
	}
	// GOONSESH_FP_SECONDS: the video's length, as the server knows it from its library (the black
	// bars are then found from a few pictures); GOONSESH_FP_FFMPEG: another ffmpeg than PATH's.
	duration, _ := strconv.ParseFloat(os.Getenv("GOONSESH_FP_SECONDS"), 64)
	ffmpeg := os.Getenv("GOONSESH_FP_FFMPEG")
	if ffmpeg == "" {
		ffmpeg = "ffmpeg"
	}
	started := time.Now()
	// GOONSESH_FP_KEYFRAMES=1: the file's keyframes, as goonsesh asks for them.
	upload, frames, err := FingerprintVideoOn(t.Context(), ffmpeg, path, duration, false, os.Getenv("GOONSESH_FP_KEYFRAMES") == "1")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, upload, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d frames, %d bytes, %s, decoded by %s", frames, len(upload), time.Since(started).Round(time.Second), FingerprintDecoder())
}

// Keyframes at least a second apart, each at its own moment; a file with too few is not told by them.
func TestKeyframesAreKeptASecondApart(t *testing.T) {
	frame := func(n uint64) FingerprintFrame { return FingerprintFrame{Plain: [4]uint64{n}} }
	all := []FingerprintFrame{frame(0), frame(1), frame(2), frame(3), frame(4), frame(5)}
	kept, err := keyframesApart(all, []float64{-0.03, 0.4, 0.97, 1.0, 2.5, 3.5}, 4)
	if err != nil || len(kept) != 4 {
		t.Fatalf("kept %d (%v)", len(kept), err)
	}
	for i, want := range []struct {
		n    uint64
		time float32
	}{{0, 0}, {3, 1.0}, {4, 2.5}, {5, 3.5}} {
		if kept[i].Plain[0] != want.n || kept[i].Time != want.time {
			t.Errorf("keyframe %d: frame %d at %v, want frame %d at %v", i, kept[i].Plain[0], kept[i].Time, want.n, want.time)
		}
	}
	// One keyframe a minute (a screen recording), or a single one: half-second ticks it is.
	if _, err := keyframesApart(all[:3], []float64{0, 60, 120}, 180); !errors.Is(err, errFewKeyframes) {
		t.Errorf("a keyframe a minute: %v", err)
	}
	if _, err := keyframesApart(all[:1], []float64{0}, 5); !errors.Is(err, errFewKeyframes) {
		t.Errorf("one keyframe: %v", err)
	}
	// A length nobody knows is the keyframes' own.
	if kept, err := keyframesApart(all[:3], []float64{0, 4, 8}, 0); err != nil || len(kept) != 3 {
		t.Errorf("no length known: %d (%v)", len(kept), err)
	}
}

// Through a real ffmpeg (skipped without one): a file with a keyframe a second is sent as its
// keyframes, each at its second; a file with a single keyframe as half-second ticks.
func TestAVideosKeyframesAreHashedWithTheirTimes(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("no ffmpeg on PATH")
	}
	make := func(name, gop string) string {
		path := filepath.Join(t.TempDir(), name)
		out, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=30:duration=12",
			"-c:v", "libx264", "-preset", "ultrafast", "-g", gop, "-keyint_min", gop, "-sc_threshold", "0", "-pix_fmt", "yuv420p", path).CombinedOutput()
		if err != nil {
			t.Skipf("this ffmpeg makes no test video: %v: %s", err, out)
		}
		return path
	}
	read := func(upload []byte) (version byte, times []float32) {
		count := binary.LittleEndian.Uint32(upload[5:9])
		for i := uint32(0); i < count; i++ {
			times = append(times, math.Float32frombits(binary.LittleEndian.Uint32(upload[9+4*i:])))
		}
		return upload[4], times
	}

	upload, frames, err := FingerprintVideoOn(t.Context(), ffmpeg, make("a-second.mp4", "30"), 12, true, true)
	if err != nil {
		t.Fatal(err)
	}
	version, times := read(upload)
	if version != fpUploadKeyframes || frames != 12 || len(times) != 12 {
		t.Fatalf("version %d, %d frames, times %v", version, frames, times)
	}
	for i, at := range times {
		if math.Abs(float64(at)-float64(i)) > 0.05 {
			t.Errorf("keyframe %d at %v s, want %d s", i, at, i)
		}
	}

	upload, frames, err = FingerprintVideoOn(t.Context(), ffmpeg, make("one.mp4", "600"), 12, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if version, times := read(upload); version != fpUploadTicks || frames != 24 || times[1] != 0.5 {
		t.Errorf("a single keyframe: version %d, %d frames, times %v", version, frames, times[:2])
	}

	// …and asked for ticks, the first file is ticks too.
	upload, _, err = FingerprintVideoOn(t.Context(), ffmpeg, make("ticks.mp4", "30"), 12, true, false)
	if err != nil || upload[4] != fpUploadTicks {
		t.Errorf("ticks asked for: version %d (%v)", upload[4], err)
	}
}
