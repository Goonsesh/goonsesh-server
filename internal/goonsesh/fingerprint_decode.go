package goonsesh

import (
	"bytes"
	"context"
	"fmt"
	stashExec "github.com/stashapp/stash/pkg/exec"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/stashapp/stash/pkg/logger"
)

// How a video's pictures are decoded for hashing.
//
// Measured 2026-11-24 on a four-core PC with a GTX 970: a library of 4K files got through 100
// videos in a night. Such a file has no frame "nothing refers to", so `-skip_frame noref` skips
// nothing and all 57,000 pictures of half an hour are decoded in 4K by two threads — and a first
// pass over the keyframes read the whole 6 GB from an external disk before that. The same minute
// of video: 32 s as it was, 12 s decoded by the graphics card, pixel for pixel the same pictures.
//
// So a video is decoded by the first plan that works on this computer:
//
//   - a graphics card, where an ffmpeg here can use one (this server's own, or the computer's
//     `ffmpeg` when it knows more ways). The card decodes and picks the two pictures a second;
//     only those are fetched into memory and scaled as before.
//   - else this server's ffmpeg in software, on up to four threads.
//
// A plan that fails on a video (a codec the card does not decode) leaves that video to the next
// one; a plan that never worked is not tried again.
//
// All of this is for frames at half-second ticks. A file's KEYFRAMES — what goonsesh asks for since
// 2026-11-25 — are read by the processor alone (fingerprint.go, keyframesOf): one video at a time.
//
// Two videos at a time where there is a card (SecondFingerprintLane): one decoded by the card, one by
// the processor. Measured 2026-11-25 on the same PC, a minute of 4K each: the card 12.4 s, two on
// the card 24 s each (it is one decoder), the processor 12.5 s — and 12.5 s and 10.4 s side by side.
// The card's lane needs little of the processor, the processor's none of the card. The black bars are found from sixteen
// pictures across the video, sought to, instead of from every keyframe.

// fpSoftwareThreads: enough to keep a 4K decode moving, niced (startLowPriority), on any machine.
const fpSoftwareThreads = 4

// fpBoxSamples: how many pictures across a video find its black bars and its size.
const fpBoxSamples = 16

// A hardware decoder as ffmpeg calls it, and the format its pictures stay in on the card.
var fpHardware = map[string]string{
	"cuda":         "cuda",
	"vaapi":        "vaapi",
	"qsv":          "qsv",
	"d3d11va":      "d3d11",
	"videotoolbox": "videotoolbox_vld",
}

// fpHardwareOrder: which decoders are worth trying on which system, best first. vdpau is left out:
// it needs a display, and where it works cuda does too.
func fpHardwareOrder() []string {
	switch runtime.GOOS {
	case "darwin":
		return []string{"videotoolbox"}
	case "windows":
		return []string{"d3d11va", "cuda", "qsv"}
	default:
		return []string{"cuda", "vaapi", "qsv"}
	}
}

// decodePlan is one way to get a video's pictures: which ffmpeg, and through which decoder.
type decodePlan struct {
	ffmpeg   string
	hardware string // "" for software
}

func (p decodePlan) String() string {
	if p.hardware == "" {
		return "software"
	}
	return p.hardware + " (" + filepath.Base(filepath.Dir(p.ffmpeg)) + "/" + filepath.Base(p.ffmpeg) + ")"
}

// before: ffmpeg's options ahead of the input.
func (p decodePlan) before() []string {
	if p.hardware == "" {
		threads := min(fpSoftwareThreads, max(1, runtime.NumCPU()))
		return []string{"-threads", fmt.Sprint(threads), "-skip_frame", "noref"}
	}
	return []string{"-hwaccel", p.hardware, "-hwaccel_output_format", fpHardware[p.hardware]}
}

// filters: the two pictures a second (sample_gray's tick rule), at `width`x`height`, gray. On a
// card the choosing happens there, and only what was chosen is fetched.
func (p decodePlan) filters(width, height int) string {
	pick := fmt.Sprintf(`select='isnan(prev_selected_t)+gt(floor(t*%d)\,floor(prev_selected_t*%d))'`, fpFPS, fpFPS)
	if p.hardware != "" {
		pick += ",hwdownload,format=nv12|p010le"
	}
	return fmt.Sprintf("%s,scale=w=%d:h=%d:flags=bilinear,format=gray", pick, width, height)
}

// decodeChooser remembers which plans there are on this computer and how they did.
type decodeChooser struct {
	mu     sync.Mutex
	listed string // the server's ffmpeg the plans were listed for
	plans  []decodePlan
	worked map[decodePlan]bool
	failed map[decodePlan]int
}

var fpDecoders = &decodeChooser{}

// GOONSESH_FP_DECODER=software keeps the graphics card out of it (a driver that hangs, a comparison).
const fpDecoderEnv = "GOONSESH_FP_DECODER"

// fpPlanGivenUp: a card's plan that failed this often without ever working is not tried again.
const fpPlanGivenUp = 3

// hardwareOf asks an ffmpeg which hardware decoders it was built with.
func hardwareOf(ctx context.Context, ffmpeg string) map[string]bool {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := stashExec.CommandContext(ctx, ffmpeg, "-hide_banner", "-hwaccels").Output()
	known := map[string]bool{}
	if err != nil {
		return known
	}
	for _, line := range strings.Split(string(out), "\n") {
		known[strings.TrimSpace(line)] = true
	}
	return known
}

// systemFfmpeg finds the computer's ffmpeg: the first one on `path` that is not `own`, this
// server's. Not exec.LookPath: the app puts its own folder first on PATH (useBundledTools), so the
// first ffmpeg there is the one it shipped — and the computer's, further down, was never asked.
func systemFfmpeg(own, path string) string {
	name := "ffmpeg"
	if runtime.GOOS == "windows" {
		name = "ffmpeg.exe"
	}
	ownReal, _ := filepath.EvalSymlinks(own)
	for _, dir := range filepath.SplitList(path) {
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		candidate := filepath.Join(dir, name)
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() {
			continue
		}
		if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
			continue
		}
		real, err := filepath.EvalSymlinks(candidate)
		if err != nil || real == ownReal || candidate == own {
			continue
		}
		return candidate
	}
	return ""
}

// order: the plans to try for the next video, the ones that may work first, software last. Only
// software for the processor's lane.
func (c *decodeChooser) order(ctx context.Context, ffmpeg string, softwareOnly bool) []decodePlan {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.listed != ffmpeg || c.plans == nil {
		c.listed, c.plans = ffmpeg, nil
		c.worked, c.failed = map[decodePlan]bool{}, map[decodePlan]int{}
		binaries := []string{ffmpeg}
		// The computer's own ffmpeg often knows its graphics card when a portable build does not.
		if system := systemFfmpeg(ffmpeg, os.Getenv("PATH")); system != "" {
			binaries = append(binaries, system)
		}
		order := fpHardwareOrder()
		if os.Getenv(fpDecoderEnv) == "software" {
			order = nil
		}
		for _, hardware := range order {
			for _, binary := range binaries {
				if hardwareOf(ctx, binary)[hardware] {
					c.plans = append(c.plans, decodePlan{ffmpeg: binary, hardware: hardware})
					break
				}
			}
		}
		c.plans = append(c.plans, decodePlan{ffmpeg: ffmpeg})
	}
	var out []decodePlan
	for _, plan := range c.plans {
		if plan.hardware == "" || (!softwareOnly && (c.worked[plan] || c.failed[plan] < fpPlanGivenUp)) {
			out = append(out, plan)
		}
	}
	return out
}

// fpSecondLaneCores: below this the processor has nothing to spare beside the card's lane.
const fpSecondLaneCores = 4

// SecondFingerprintLane: whether a second video can be hashed beside the first — there is a card
// that decodes (or may still turn out to), so the processor is free for another video. Asked before
// every video of the second lane: a card that never worked ends it.
func SecondFingerprintLane(ctx context.Context, ffmpeg string) bool {
	if runtime.NumCPU() < fpSecondLaneCores {
		return false
	}
	for _, plan := range fpDecoders.order(ctx, ffmpeg, false) {
		if plan.hardware != "" {
			return true
		}
	}
	return false
}

func (c *decodeChooser) note(plan decodePlan, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ok {
		if !c.worked[plan] {
			// Once per start, where someone looking for a slow night finds it.
			logger.Infof("[goonsesh] footage fingerprints: videos are decoded by %s", plan)
		}
		c.worked[plan] = true
		c.failed[plan] = 0
		return
	}
	c.failed[plan]++
}

// Using says how videos are decoded on this computer, once one was: "cuda (bin/ffmpeg)", "software".
func (c *decodeChooser) Using() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, plan := range c.plans {
		if c.worked[plan] {
			return plan.String()
		}
	}
	return ""
}

// FingerprintDecoder: how this computer decodes videos for hashing ("" before the first one).
func FingerprintDecoder() string { return fpDecoders.Using() }

// boxFromSamples finds a video's black bars and picture size from a few pictures across it: one
// keyframe near each of fpBoxSamples moments, sought to. False when that gave nothing (no length
// known, a container that cannot seek): the caller then reads every keyframe, as before.
func boxFromSamples(ctx context.Context, ffmpeg, path string, duration float64) (contentBox, int, int, bool) {
	var box contentBox
	width, height := 0, 0
	if duration < 30 {
		return box, 0, 0, false
	}
	scale := fmt.Sprintf("scale=w=-2:h='min(%d,ih)':flags=bilinear,format=gray", fpSampleHeight)
	found := 0
	for i := 0; i < fpBoxSamples; i++ {
		at := duration * (float64(i) + 0.5) / fpBoxSamples
		before := []string{"-threads", "2", "-noaccurate_seek", "-ss", fmt.Sprintf("%.2f", at), "-skip_frame", "nokey"}
		err := pictures(ctx, ffmpeg, path, before, scale, []string{"-frames:v", "1"}, func(g grayFrame) error {
			if width == 0 {
				width, height = g.w, g.h
			}
			if g.w == width && g.h == height {
				box.add(g)
				found++
			}
			return nil
		})
		if err != nil && ctx.Err() != nil {
			return box, 0, 0, false
		}
	}
	// Most of them have to be there: a box from two dark pictures would cut into the film.
	return box, width, height, found >= fpBoxSamples*3/4
}

// stderrTail keeps what an ffmpeg said short enough for a log line.
func stderrTail(stderr *bytes.Buffer) string {
	text := strings.TrimSpace(stderr.String())
	if len(text) > 300 {
		text = text[len(text)-300:]
	}
	return text
}
