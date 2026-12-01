package goonsesh

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	stashExec "github.com/stashapp/stash/pkg/exec"
	"io"
	"math"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

// Footage fingerprints for goonsesh (2026-11-07): this computer hashes each of its videos and sends
// only the hashes (Agent.SendFingerprint), so goonsesh finds the video's clips and the tags other
// members gave them. The member switches it off on goonsesh.com's computer page; the heartbeat says.
//
// The SAME algorithm as goonsesh's functions/videofp.py, ported line by line, so a video hashed here
// matches the clips goonsesh hashed from Bunny: two frames a second, black bars cut off, each frame's
// luminance at 64x64 (Pillow's BOX resize, its fixed-point arithmetic included), its 16x16 lowest DCT
// frequencies, one bit per coefficient above their median — PDQ, 256 bits — for the frame, the frame
// mirrored, and the centred 9:16 cut of a landscape frame.
//
// The frames are the ones PyAV hands videofp.sample_gray: the decoder skips the frames nothing refers
// to (`-skip_frame noref`, PyAV's NONREF), the first frame of each new half second is taken (the
// select filter below is sample_gray's tick rule), scaled bilinear to at most 144 lines — measured
// 2026-11-07: pixel for pixel PyAV's, hash for hash the Python's. Where the two differ on purpose:
//   - a frame's time is its tick (k/2 s), not the decoder's (a frame or two later): the matcher's
//     bins are a second wide;
//   - the black bars are found before the hashing — from sixteen keyframes across the video, sought
//     to (fingerprint_decode.go) — rather than over 40 of its sampled frames, so a two-hour film
//     never has to be held in memory;
//   - where a graphics card decodes (fingerprint_decode.go), it skips no frame, so the frame taken
//     for a half second can be a frame earlier than the software's: far inside what the matcher
//     allows.
// fingerprint_test.go holds the hash to the Python's own numbers.

const (
	fpFPS            = 2
	fpSampleHeight   = 144
	fpDarkLuma       = 24
	fpPortraitAspect = 9.0 / 16.0
	// FingerprintMaxFrames: six hours, what goonsesh takes (videotags.MAX_UPLOAD_FRAMES).
	FingerprintMaxFrames = 6 * 60 * 60 * fpFPS
	// The upload's version says which frames were hashed: the half-second ticks, or the keyframes.
	fpUploadTicks     = 1
	fpUploadKeyframes = 2
)

var fpUploadMagic = []byte("GSFP")

// IsFingerprintUpload says whether `raw` is an upload this package wrote (a kept file that was cut
// short or is something else is hashed again, not sent).
func IsFingerprintUpload(raw []byte) bool {
	return len(raw) > len(fpUploadMagic) && bytes.HasPrefix(raw, fpUploadMagic)
}

// FingerprintFrame is one sampled frame's hashes.
type FingerprintFrame struct {
	Time        float32
	Plain       [4]uint64
	Mirrored    [4]uint64
	Portrait    [4]uint64
	HasPortrait bool
	Quality     uint8
}

// grayFrame is a luminance picture, row by row.
type grayFrame struct {
	w, h int
	pix  []uint8
}

func (g grayFrame) at(x, y int) uint8 { return g.pix[y*g.w+x] }

// crop returns the part from (left, top) to (right, bottom), exclusive.
func (g grayFrame) crop(top, bottom, left, right int) grayFrame {
	out := grayFrame{w: right - left, h: bottom - top}
	out.pix = make([]uint8, out.w*out.h)
	for y := 0; y < out.h; y++ {
		copy(out.pix[y*out.w:(y+1)*out.w], g.pix[(y+top)*g.w+left:(y+top)*g.w+right])
	}
	return out
}

// --- the hash ----------------------------------------------------------------------------------------

// pdqDCT is PDQ's 16x64 DCT: rows are frequencies 1..16 (the DC term is skipped).
var pdqDCT = func() (d [16][64]float64) {
	for i := 0; i < 16; i++ {
		for j := 0; j < 64; j++ {
			d[i][j] = math.Sqrt(2.0/64.0) * math.Cos(math.Pi/2.0/64.0*float64(i+1)*float64(2*j+1))
		}
	}
	return d
}()

// Pillow's resampling, for an 8-bit picture: its BOX filter's coefficients, normalised to fixed point
// (Resample.c, PRECISION_BITS = 32 - 8 - 2), one pass across, rounded to 8 bits, one pass down.
const pilPrecisionBits = 32 - 8 - 2

type pilCoeffs struct {
	bounds [][2]int // xmin, count
	k      [][]int64
}

func pilBoxCoeffs(inSize, outSize int) pilCoeffs {
	scale := float64(inSize) / float64(outSize)
	filterScale := math.Max(scale, 1.0)
	support := 0.5 * filterScale
	ss := 1.0 / filterScale
	out := pilCoeffs{bounds: make([][2]int, outSize), k: make([][]int64, outSize)}
	for xx := 0; xx < outSize; xx++ {
		center := (float64(xx) + 0.5) * scale
		xmin := int(center - support + 0.5)
		if xmin < 0 {
			xmin = 0
		}
		xmax := int(center + support + 0.5)
		if xmax > inSize {
			xmax = inSize
		}
		xmax -= xmin
		weights := make([]float64, xmax)
		total := 0.0
		for x := 0; x < xmax; x++ {
			v := (float64(x+xmin) - center + 0.5) * ss
			if v > -0.5 && v <= 0.5 {
				weights[x] = 1.0
			}
			total += weights[x]
		}
		fixed := make([]int64, xmax)
		for x := 0; x < xmax; x++ {
			w := weights[x]
			if total != 0 {
				w /= total
			}
			if w < 0 {
				fixed[x] = int64(-0.5 + w*float64(int64(1)<<pilPrecisionBits))
			} else {
				fixed[x] = int64(0.5 + w*float64(int64(1)<<pilPrecisionBits))
			}
		}
		out.bounds[xx] = [2]int{xmin, xmax}
		out.k[xx] = fixed
	}
	return out
}

func pilClip8(sum int64) uint8 {
	v := sum >> pilPrecisionBits
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}

// luma64 is Image.fromarray(gray).resize((64, 64), Image.BOX), as floats.
func luma64(g grayFrame) (small [64][64]float64) {
	horiz, vert := pilBoxCoeffs(g.w, 64), pilBoxCoeffs(g.h, 64)
	needH, needV := g.w != 64, g.h != 64
	// The rows the vertical pass reads.
	first := vert.bounds[0][0]
	last := vert.bounds[63][0] + vert.bounds[63][1]
	src := g
	if needH {
		tmp := grayFrame{w: 64, h: last - first, pix: make([]uint8, 64*(last-first))}
		for y := 0; y < tmp.h; y++ {
			for xx := 0; xx < 64; xx++ {
				xmin, n := horiz.bounds[xx][0], horiz.bounds[xx][1]
				sum := int64(1) << (pilPrecisionBits - 1)
				for x := 0; x < n; x++ {
					sum += int64(g.at(x+xmin, y+first)) * horiz.k[xx][x]
				}
				tmp.pix[y*64+xx] = pilClip8(sum)
			}
		}
		src = tmp
	} else {
		first = 0
	}
	for yy := 0; yy < 64; yy++ {
		for x := 0; x < 64; x++ {
			if !needV {
				small[yy][x] = float64(src.at(x, yy+first))
				continue
			}
			ymin, n := vert.bounds[yy][0]-first, vert.bounds[yy][1]
			sum := int64(1) << (pilPrecisionBits - 1)
			for y := 0; y < n; y++ {
				sum += int64(src.at(x, y+ymin)) * vert.k[yy][y]
			}
			small[yy][x] = float64(pilClip8(sum))
		}
	}
	return small
}

// pdqHash is videofp.pdq: the hash as four words (bit 0 is the top bit of the first), and quality.
func pdqHash(small *[64][64]float64) ([4]uint64, uint8) {
	// D · S, then (D · S) · Dᵀ.
	var ds [16][64]float64
	for i := 0; i < 16; i++ {
		for l := 0; l < 64; l++ {
			s := 0.0
			for k := 0; k < 64; k++ {
				s += pdqDCT[i][k] * small[k][l]
			}
			ds[i][l] = s
		}
	}
	var coeffs [256]float64
	for i := 0; i < 16; i++ {
		for j := 0; j < 16; j++ {
			s := 0.0
			for l := 0; l < 64; l++ {
				s += ds[i][l] * pdqDCT[j][l]
			}
			coeffs[i*16+j] = s
		}
	}
	sorted := coeffs
	sort.Float64s(sorted[:])
	median := (sorted[127] + sorted[128]) / 2
	var words [4]uint64
	for index, c := range coeffs {
		if c > median {
			words[index/64] |= 1 << (63 - uint(index%64))
		}
	}
	gradient := 0.0
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			if y < 63 {
				gradient += math.Abs(small[y+1][x] - small[y][x])
			}
			if x < 63 {
				gradient += math.Abs(small[y][x+1] - small[y][x])
			}
		}
	}
	quality := math.Min(100, gradient*100/255/90)
	return words, uint8(quality)
}

func mirrored(small *[64][64]float64) (out [64][64]float64) {
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			out[y][x] = small[y][63-x]
		}
	}
	return out
}

// portraitCut is the centred 9:16 part of a landscape frame.
func portraitCut(g grayFrame) (grayFrame, bool) {
	if float64(g.w)/float64(g.h) < 1.2 {
		return grayFrame{}, false
	}
	keep := int(math.RoundToEven(float64(g.h) * fpPortraitAspect))
	if keep < 2 {
		keep = 2
	}
	start := (g.w - keep) / 2
	return g.crop(0, g.h, start, start+keep), true
}

func hashFrame(seconds float32, g grayFrame) FingerprintFrame {
	small := luma64(g)
	plain, quality := pdqHash(&small)
	flipped := mirrored(&small)
	mirror, _ := pdqHash(&flipped)
	frame := FingerprintFrame{Time: seconds, Plain: plain, Mirrored: mirror, Quality: quality}
	if cut, ok := portraitCut(g); ok {
		cutSmall := luma64(cut)
		frame.Portrait, _ = pdqHash(&cutSmall)
		frame.HasPortrait = true
	}
	return frame
}

// contentBox grows the extent of a video's picture that is not a black bar.
type contentBox struct {
	top, bottom, left, right int
	seen                     bool
}

func (b *contentBox) add(g grayFrame) {
	top, bottom, left, right := -1, -1, -1, -1
	for y := 0; y < g.h; y++ {
		for x := 0; x < g.w; x++ {
			if g.at(x, y) > fpDarkLuma {
				if top < 0 {
					top = y
				}
				bottom = y + 1
				if left < 0 || x < left {
					left = x
				}
				if x+1 > right {
					right = x + 1
				}
			}
		}
	}
	if top < 0 {
		return
	}
	if !b.seen {
		b.top, b.bottom, b.left, b.right, b.seen = top, bottom, left, right, true
		return
	}
	b.top, b.bottom = min(b.top, top), max(b.bottom, bottom)
	b.left, b.right = min(b.left, left), max(b.right, right)
}

// --- what is sent -------------------------------------------------------------------------------------

// EncodeFingerprint is the upload goonsesh reads (videotags.read_upload, videofp.from_upload): "GSFP",
// the version (1: frames at half-second ticks, 2: the file's keyframes), the frame count, then per
// frame as columns — times float32, plain/mirrored/portrait hashes 32 big-endian bytes each,
// has-portrait and quality a byte each. Little-endian numbers.
func EncodeFingerprint(frames []FingerprintFrame, keyframes bool) []byte {
	var out bytes.Buffer
	out.Write(fpUploadMagic)
	if keyframes {
		out.WriteByte(fpUploadKeyframes)
	} else {
		out.WriteByte(fpUploadTicks)
	}
	_ = binary.Write(&out, binary.LittleEndian, uint32(len(frames)))
	for _, f := range frames {
		_ = binary.Write(&out, binary.LittleEndian, f.Time)
	}
	for _, pick := range []func(FingerprintFrame) [4]uint64{
		func(f FingerprintFrame) [4]uint64 { return f.Plain },
		func(f FingerprintFrame) [4]uint64 { return f.Mirrored },
		func(f FingerprintFrame) [4]uint64 { return f.Portrait },
	} {
		for _, f := range frames {
			for _, word := range pick(f) {
				_ = binary.Write(&out, binary.BigEndian, word)
			}
		}
	}
	for _, f := range frames {
		if f.HasPortrait {
			out.WriteByte(1)
		} else {
			out.WriteByte(0)
		}
	}
	for _, f := range frames {
		out.WriteByte(f.Quality)
	}
	return out.Bytes()
}

// --- reading a video ----------------------------------------------------------------------------------

// ErrNoFootage: nothing in the video to hash (no picture ffmpeg could read).
var ErrNoFootage = errors.New("no footage to fingerprint")

// readPGM reads one picture of ffmpeg's image2pipe/pgm stream; io.EOF at its end.
func readPGM(r *bufio.Reader) (grayFrame, error) {
	field := func() (int, error) {
		var token []byte
		for {
			c, err := r.ReadByte()
			if err != nil {
				if len(token) == 0 {
					return 0, err
				}
				break
			}
			if c == '#' {
				if _, err := r.ReadBytes('\n'); err != nil {
					return 0, err
				}
				continue
			}
			if c == ' ' || c == '\n' || c == '\r' || c == '\t' {
				if len(token) == 0 {
					continue
				}
				break
			}
			token = append(token, c)
		}
		return strconv.Atoi(string(token))
	}
	magic := make([]byte, 2)
	if _, err := io.ReadFull(r, magic); err != nil {
		return grayFrame{}, err
	}
	if string(magic) != "P5" {
		return grayFrame{}, fmt.Errorf("not a PGM picture: %q", magic)
	}
	w, err := field()
	if err != nil {
		return grayFrame{}, err
	}
	h, err := field()
	if err != nil {
		return grayFrame{}, err
	}
	maxVal, err := field()
	if err != nil {
		return grayFrame{}, err
	}
	if w <= 0 || h <= 0 || w > 8192 || h > 8192 || maxVal != 255 {
		return grayFrame{}, fmt.Errorf("unexpected PGM %dx%d max %d", w, h, maxVal)
	}
	g := grayFrame{w: w, h: h, pix: make([]uint8, w*h)}
	if _, err := io.ReadFull(r, g.pix); err != nil {
		return grayFrame{}, err
	}
	return g, nil
}

// pictures runs ffmpeg with `filters` and hands each picture it writes to `each`. `before`: its
// options ahead of the input (how to decode); `after`: ahead of the output (how many pictures).
func pictures(ctx context.Context, ffmpeg, path string, before []string, filters string, after []string, each func(grayFrame) error) error {
	_, err := picturesTimed(ctx, ffmpeg, path, before, filters, after, false, each)
	return err
}

// fpShownTime finds a picture's time in what ffmpeg's showinfo filter says about it.
var fpShownTime = regexp.MustCompile(`pts_time:\s*(-?[0-9.]+)`)

// picturesTimed is pictures that can also say WHEN each picture is in the video (`timed`): the
// pictures themselves carry no time, so ffmpeg's showinfo filter names it on the side, one line a
// picture, in the order they are written. The times, as many as there were pictures.
func picturesTimed(ctx context.Context, ffmpeg, path string, before []string, filters string, after []string, timed bool,
	each func(grayFrame) error) ([]float64, error) {
	level := "error"
	if timed {
		level, filters = "info", filters+",showinfo"
	}
	args := append([]string{"-nostdin", "-hide_banner", "-nostats", "-loglevel", level}, before...)
	args = append(args, "-i", path, "-map", "0:v:0", "-an", "-sn", "-dn", "-vf", filters)
	args = append(args, after...)
	args = append(args, "-fps_mode", "passthrough", "-f", "image2pipe", "-c:v", "pgm", "-")
	cmd := stashExec.CommandContext(ctx, ffmpeg, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	said, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	// What ffmpeg says: the pictures' times, and the last of the rest for an error's sake.
	var times []float64
	var stderr bytes.Buffer
	listened := make(chan struct{})
	go func() {
		defer close(listened)
		lines := bufio.NewScanner(said)
		lines.Buffer(make([]byte, 64<<10), 1<<20)
		for lines.Scan() {
			line := lines.Text()
			if timed && strings.Contains(line, "showinfo") {
				if found := fpShownTime.FindStringSubmatch(line); found != nil {
					if seconds, err := strconv.ParseFloat(found[1], 64); err == nil {
						times = append(times, seconds)
					}
				}
				continue
			}
			if stderr.Len() > 8<<10 {
				stderr.Reset()
			}
			stderr.WriteString(line + "\n")
		}
		_, _ = io.Copy(io.Discard, said)
	}()
	if err := startLowPriority(cmd); err != nil {
		return nil, err
	}
	reader := bufio.NewReaderSize(stdout, 1<<20)
	var failed error
	for failed == nil {
		g, err := readPGM(reader)
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			break
		}
		if err != nil {
			failed = err
			break
		}
		failed = each(g)
	}
	if failed != nil {
		_ = cmd.Process.Kill()
		<-listened
		_ = cmd.Wait()
		return nil, failed
	}
	<-listened
	if err := cmd.Wait(); err != nil {
		return nil, fmt.Errorf("ffmpeg: %w: %s", err, stderrTail(&stderr))
	}
	return times, nil
}

// FingerprintVideo hashes one video file the way before the keyframes: frames at half-second ticks.
func FingerprintVideo(ctx context.Context, ffmpeg, path string, duration float64) ([]byte, int, error) {
	return FingerprintVideoOn(ctx, ffmpeg, path, duration, false, false)
}

// Keyframes: which of a file's are hashed, and when a file has too few of them to go by.
const (
	// fpKeyframeApart: a file with a keyframe every half second sends one a second; closer ones say
	// nothing more about where a clip is from.
	fpKeyframeApart = 1.0
	// fpKeyframeGap: with fewer keyframes than one in this many seconds (a screen recording has one
	// a minute, some files a single one), a short clip holds none of them: such a file is hashed at
	// half-second ticks as before.
	fpKeyframeGap      = 10.0
	fpKeyframesAtLeast = 2
	// fpKeyframeThreads: whole pictures decode side by side; more than this gains nothing.
	fpKeyframeThreads = 8
)

// errFewKeyframes: this file is not to be told by its keyframes.
var errFewKeyframes = errors.New("too few keyframes")

// FingerprintVideoOn hashes one video file: the upload goonsesh takes, and how many frames it holds.
// `duration` in seconds, 0 when not known. `softwareOnly` is one of two lanes: it leaves the
// graphics card to the other lane's video.
//
// `keyframes` (what goonsesh asks for since 2026-11-25): only the file's keyframes are decoded and
// hashed, each with the moment it has in the video. Every other frame is stored as changes to the
// one before it, so two frames a second meant decoding all thirty — about five times playback speed
// for 4K on a graphics card, where keyframes run at thirty. A file with too few keyframes, and
// every file while goonsesh does not ask for them, gets the first frame of every half second.
//
// First the black bars and the picture's size, from a few pictures across the video; then the
// frames are hashed as they arrive, decoded by whatever is quickest here (fingerprint_decode.go).
func FingerprintVideoOn(ctx context.Context, ffmpeg, path string, duration float64, softwareOnly, keyframes bool) ([]byte, int, error) {
	box, width, height, sampled := boxFromSamples(ctx, ffmpeg, path, duration)
	if !sampled {
		// Every keyframe: a short video, or one that cannot be sought in.
		box, width, height = contentBox{}, 0, 0
		err := pictures(ctx, ffmpeg, path, []string{"-threads", "2", "-skip_frame", "nokey"},
			fmt.Sprintf("scale=w=-2:h='min(%d,ih)':flags=bilinear,format=gray", fpSampleHeight), nil,
			func(g grayFrame) error {
				width, height = g.w, g.h
				box.add(g)
				return nil
			})
		if err != nil {
			return nil, 0, err
		}
	}
	if width == 0 {
		return nil, 0, ErrNoFootage
	}
	crop := func(g grayFrame) grayFrame {
		if box.seen && g.w == width && g.h == height {
			return g.crop(box.top, box.bottom, box.left, box.right)
		}
		return g
	}
	if keyframes {
		frames, err := keyframesOf(ctx, ffmpeg, path, duration, width, height, crop)
		if ctx.Err() != nil {
			return nil, 0, ctx.Err()
		}
		if err == nil {
			return EncodeFingerprint(frames, true), len(frames), nil
		}
		// Too few keyframes, or none read: the file is hashed at its ticks.
	}
	var frames []FingerprintFrame
	var err error
	for _, plan := range fpDecoders.order(ctx, ffmpeg, softwareOnly) {
		frames = frames[:0]
		index := 0
		err = pictures(ctx, plan.ffmpeg, path, plan.before(), plan.filters(width, height), nil,
			func(g grayFrame) error {
				if len(frames) >= FingerprintMaxFrames {
					return nil
				}
				frames = append(frames, hashFrame(float32(index)/fpFPS, crop(g)))
				index++
				return ctx.Err()
			})
		if ctx.Err() != nil {
			return nil, 0, ctx.Err()
		}
		fpDecoders.note(plan, err == nil && len(frames) > 0)
		if err == nil && len(frames) > 0 {
			break
		}
		// A card that does not decode this video leaves it to the next plan.
	}
	if err != nil {
		return nil, 0, err
	}
	if len(frames) == 0 {
		return nil, 0, ErrNoFootage
	}
	return EncodeFingerprint(frames, false), len(frames), nil
}

// keyframesOf hashes a file's keyframes, at least fpKeyframeApart seconds apart, each with its own
// time in the video. errFewKeyframes when the file has too few to tell a clip by.
//
// Always by this server's own ffmpeg, on the processor — never a graphics card. Measured 2026-11-25
// (GTX 970 against four cores, 4K): the card's pictures hash a few bits off the processor's (median
// 2 to 4 of 256) and its times five milliseconds off, enough for two computers holding the same
// file to keep different keyframes of it; and whole pictures decode at 27 to 190 times playback
// speed on the processor anyway, where the card made 37 to 68.
func keyframesOf(ctx context.Context, ffmpeg, path string, duration float64, width, height int,
	crop func(grayFrame) grayFrame) ([]FingerprintFrame, error) {
	// The demuxer hands out nothing but keyframes (`-discard nokey`), so a file on a slow disk is
	// not read through, and the decoder skips what slips past it.
	before := []string{"-threads", fmt.Sprint(min(fpKeyframeThreads, max(1, runtime.NumCPU()))), "-discard", "nokey", "-skip_frame", "nokey"}
	filters := fmt.Sprintf("scale=w=%d:h=%d:flags=bilinear,format=gray", width, height)
	var all []FingerprintFrame
	times, err := picturesTimed(ctx, ffmpeg, path, before, filters, nil, true, func(g grayFrame) error {
		all = append(all, hashFrame(0, crop(g)))
		return ctx.Err()
	})
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	if len(times) != len(all) {
		return nil, fmt.Errorf("%d keyframes, %d times", len(all), len(times))
	}
	return keyframesApart(all, times, duration)
}

// keyframesApart keeps the keyframes at least fpKeyframeApart seconds after the one kept before.
func keyframesApart(all []FingerprintFrame, times []float64, duration float64) ([]FingerprintFrame, error) {
	var kept []FingerprintFrame
	lastKept := math.Inf(-1)
	first, final := math.Inf(1), math.Inf(-1)
	for i, frame := range all {
		seconds := math.Max(0, times[i])
		first, final = math.Min(first, seconds), math.Max(final, seconds)
		if seconds-lastKept < fpKeyframeApart-1e-6 || len(kept) >= FingerprintMaxFrames {
			continue
		}
		frame.Time = float32(seconds)
		kept = append(kept, frame)
		lastKept = seconds
	}
	if duration <= 0 {
		duration = final - first
	}
	if len(kept) < fpKeyframesAtLeast || duration/float64(len(kept)) > fpKeyframeGap {
		return nil, errFewKeyframes
	}
	return kept, nil
}
