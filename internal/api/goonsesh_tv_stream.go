package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/stashapp/stash/internal/goonsesh"
	"github.com/stashapp/stash/internal/manager"
	"github.com/stashapp/stash/pkg/logger"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

// GoonseshTV on the home network: with the app's switch on (it is off until the
// member turns it on), every channel is a live stream at a fixed address on this computer, for any
// player in the house: a television's own player, VLC, an IPTV app.
//
//	/tv                 the channels, an M3U playlist (also /tv.m3u)
//	/tv/<channel>.m3u8  one channel, live HLS
//
// A channel shows what its plan for the day has on (goonsesh_tv.go), the same as the guide on
// goonsesh.com. The home network only (goonseshLocalOnly) and never through the relay: it costs
// goonsesh nothing. Nothing is open while the switch is off. A channel plays while a device
// watches it: the first request starts ffmpeg at the plan's scene and place now, and it stops a
// little after the last device asked for more.
//
// Everything leaves in one shape (1080p H.264 at 30 frames, stereo AAC), whatever the videos are:
// a television's player then never meets a change of size or format between two scenes.

const (
	goonseshTvStreamPath0             = "/tv"
	goonseshTvSegmentSeconds          = 4
	goonseshTvListSegments            = 8
	goonseshTvFirstWait               = 25 * time.Second
	goonseshTvFirstSegments           = 3
	goonseshTvMaxLive                 = 4                // channels playing at once
	goonseshTvGapMax                  = 60 * time.Second // black, at most this long before the plan is asked again
	goonseshTvBehindMax               = 30 * time.Second // further behind the plan than this, the stream jumps to it
	goonseshTvAheadMax                = 20 * time.Second
	goonseshTvFirstBurst              = 16 // seconds read at once when a channel starts, so a player starts soon
	goonseshTvLaterBurst              = 1
	goonseshTvWidth, goonseshTvHeight = 1920, 1080
)

var goonseshTvSegmentName = regexp.MustCompile(`^seg[0-9]{1,9}\.ts$`)

// The timestamps leave this much between two pieces: a piece's sound and last picture end a little
// after its length (AAC frames, the last frame's own time), and the next one must not start under them.
const goonseshTvPieceGap = 100 * time.Millisecond

// A channel nobody asked for more of this long stops.
var goonseshTvIdleAfter = 90 * time.Second

// goonseshTvStreamPath: a path of the stream, which the goonsesh routes answer (not Stash's).
func goonseshTvStreamPath(path string) bool {
	return path == goonseshTvStreamPath0 || path == goonseshTvStreamPath0+".m3u" || strings.HasPrefix(path, goonseshTvStreamPath0+"/")
}

// goonseshTvStreamURL is the address the devices in the house open: this computer's address on the
// home network (the agent's first) and /tv.
func goonseshTvStreamURL(agent *goonsesh.Agent) string {
	if agent == nil {
		return ""
	}
	base := strings.TrimRight(agent.Status().PublicURL, "/")
	if base == "" {
		return ""
	}
	return base + goonseshTvStreamPath0
}

func (s *Server) mountGoonseshTvStream(r chi.Router, _ *goonsesh.Agent) {
	repo := s.manager.Repository
	r.Group(func(r chi.Router) {
		r.Use(goonseshLocalOnly, goonseshTvStreamOnly)
		r.Get(goonseshTvStreamPath0, goonseshTvStreamList)
		r.Get(goonseshTvStreamPath0+".m3u", goonseshTvStreamList)
		r.Get(goonseshTvStreamPath0+"/{name}", goonseshTvStreamPlaylist(repo))
		r.Get(goonseshTvStreamPath0+"/{channel}/{segment}", goonseshTvStreamSegment)
	})
}

// goonseshTvStreamOnly: with the switch off there is no stream, not even its address.
func goonseshTvStreamOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !goonseshBoard.tvStreamEnabled() {
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func goonseshTvLockedChannels() ([]goonseshTvChannel, error) {
	goonseshTvMu.Lock()
	defer goonseshTvMu.Unlock()
	return goonseshTvChannels()
}

func goonseshTvFindChannel(id string) (goonseshTvChannel, bool) {
	channels, err := goonseshTvLockedChannels()
	if err != nil {
		return goonseshTvChannel{}, false
	}
	for _, ch := range channels {
		if ch.ID == id {
			return ch, true
		}
	}
	return goonseshTvChannel{}, false
}

// goonseshTvStreamList is the channels as an M3U playlist, each at this computer's address as the
// device asked for it.
func goonseshTvStreamList(w http.ResponseWriter, r *http.Request) {
	channels, err := goonseshTvLockedChannels()
	if err != nil {
		http.Error(w, "GoonseshTV is not available.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "audio/x-mpegurl; charset=utf-8")
	w.Header().Set("Content-Disposition", `inline; filename="GoonseshTV.m3u"`)
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write([]byte(goonseshTvM3U("http://"+r.Host, channels)))
}

func goonseshTvM3U(base string, channels []goonseshTvChannel) string {
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	for _, ch := range channels {
		name := strings.ReplaceAll(cleanGoonseshName(ch.Name), `"`, "'")
		if name == "" {
			name = "GoonseshTV"
		}
		fmt.Fprintf(&b, "#EXTINF:-1 tvg-id=\"%s\" tvg-name=\"%s\" group-title=\"GoonseshTV\",%s\n%s%s/%s.m3u8\n",
			ch.ID, name, name, base, goonseshTvStreamPath0, ch.ID)
	}
	return b.String()
}

// goonseshTvStreamPlaylist answers /tv/<channel>.m3u8 (and /tv/<channel>): the channel's live
// playlist, its pieces at absolute paths. The first device to ask starts the channel and waits
// for its first pieces.
func goonseshTvStreamPlaylist(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSuffix(chi.URLParam(r, "name"), ".m3u8")
		if _, ok := goonseshTvFindChannel(id); !ok {
			http.NotFound(w, r)
			return
		}
		live, err := goonseshTvLive.tuneIn(id, func(ctx context.Context, live *goonseshTvLiveChannel) {
			goonseshTvPlay(ctx, repo, live)
		})
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		list, err := live.waitForList(r.Context(), goonseshTvFirstSegments, goonseshTvFirstWait)
		if err != nil {
			http.Error(w, "GoonseshTV could not start this channel.", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Header().Set("Cache-Control", "no-cache, no-store")
		_, _ = w.Write([]byte(goonseshTvAbsoluteList(list, goonseshTvStreamPath0+"/"+id+"/")))
	}
}

// goonseshTvAbsoluteList puts the pieces of a playlist at absolute paths, so the playlist reads the
// same at /tv/<channel>.m3u8 and at /tv/<channel>.
func goonseshTvAbsoluteList(list string, prefix string) string {
	lines := strings.Split(list, "\n")
	for i, line := range lines {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") && !strings.Contains(line, "/") {
			lines[i] = prefix + line
		}
	}
	return strings.Join(lines, "\n")
}

func goonseshTvStreamSegment(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "segment")
	if !goonseshTvSegmentName.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	live := goonseshTvLive.asked(chi.URLParam(r, "channel"))
	if live == nil {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(filepath.Join(live.dir, name))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "video/mp2t")
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeContent(w, r, name, info.ModTime(), f)
}

// The channels playing now.

type goonseshTvLiveChannel struct {
	id     string
	dir    string
	cancel context.CancelFunc
	done   chan struct{}

	mu    sync.Mutex
	asked time.Time
}

func (c *goonseshTvLiveChannel) touch() {
	c.mu.Lock()
	c.asked = time.Now()
	c.mu.Unlock()
}

func (c *goonseshTvLiveChannel) idleFor(now time.Time) time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return now.Sub(c.asked)
}

// waitForList waits for the channel's playlist with at least `pieces` pieces.
func (c *goonseshTvLiveChannel) waitForList(ctx context.Context, pieces int, limit time.Duration) (string, error) {
	deadline := time.Now().Add(limit)
	for {
		raw, err := os.ReadFile(filepath.Join(c.dir, "live.m3u8"))
		if err == nil && strings.Count(string(raw), "#EXTINF") >= pieces {
			return string(raw), nil
		}
		select {
		case <-c.done:
			return "", errors.New("the channel stopped")
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			if err == nil && strings.Contains(string(raw), "#EXTINF") {
				return string(raw), nil
			}
			return "", errors.New("no pieces yet")
		}
	}
}

type goonseshTvLiveBoard struct {
	mu       sync.Mutex
	channels map[string]*goonseshTvLiveChannel
	dir      func() string
}

var goonseshTvLive = &goonseshTvLiveBoard{
	channels: map[string]*goonseshTvLiveChannel{},
	dir:      func() string { return filepath.Join(goonseshTvDir(), "live") },
}

// tuneIn is the channel playing, started by `play` if it is not.
func (b *goonseshTvLiveBoard) tuneIn(id string, play func(context.Context, *goonseshTvLiveChannel)) (*goonseshTvLiveChannel, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if live := b.channels[id]; live != nil {
		live.touch()
		return live, nil
	}
	if len(b.channels) >= goonseshTvMaxLive {
		return nil, fmt.Errorf("GoonseshTV plays %d channels at once at most.", goonseshTvMaxLive)
	}
	dir := filepath.Join(b.dir(), id)
	_ = os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	live := &goonseshTvLiveChannel{id: id, dir: dir, cancel: cancel, done: make(chan struct{}), asked: time.Now()}
	b.channels[id] = live
	go func() {
		defer func() {
			cancel()
			b.mu.Lock()
			if b.channels[id] == live {
				delete(b.channels, id)
			}
			b.mu.Unlock()
			_ = os.RemoveAll(dir)
			close(live.done)
		}()
		go b.stopWhenIdle(ctx, live)
		play(ctx, live)
	}()
	return live, nil
}

// asked is the channel playing (nil if it is not), noted as watched.
func (b *goonseshTvLiveBoard) asked(id string) *goonseshTvLiveChannel {
	b.mu.Lock()
	defer b.mu.Unlock()
	live := b.channels[id]
	if live != nil {
		live.touch()
	}
	return live
}

func (b *goonseshTvLiveBoard) stopWhenIdle(ctx context.Context, live *goonseshTvLiveChannel) {
	tick := time.NewTicker(min(5*time.Second, goonseshTvIdleAfter/2))
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			if live.idleFor(now) > goonseshTvIdleAfter {
				live.cancel()
				return
			}
		}
	}
}

// stopAll ends every channel playing (the switch went off).
func (b *goonseshTvLiveBoard) stopAll() {
	b.mu.Lock()
	playing := make([]*goonseshTvLiveChannel, 0, len(b.channels))
	for _, live := range b.channels {
		playing = append(playing, live)
	}
	b.mu.Unlock()
	for _, live := range playing {
		live.cancel()
	}
}

// What a channel plays: its plan's scenes, one ffmpeg each, into one live playlist.

// goonseshTvPiece is what plays next: a scene's file from `offset` for `length`, or black for
// `length` where the plan has nothing.
type goonseshTvPiece struct {
	sceneID  int
	path     string
	audio    bool
	offset   time.Duration
	length   time.Duration
	nextFrom time.Time // where the plan goes on after this piece
}

// goonseshTvSlotAt finds what the plan has on at `at` (unix ms): a slot of today's plan, else the
// last of yesterday's that runs past midnight. Without one: black until the next slot, the end of
// the day, or goonseshTvGapMax.
func goonseshTvSlotAt(today, yesterday []goonseshTvSlot, dayEnd, at int64) (*goonseshTvSlot, int64) {
	for i := range today {
		if today[i].Start <= at && at < today[i].End {
			return &today[i], 0
		}
	}
	if n := len(yesterday); n > 0 && yesterday[n-1].Start <= at && at < yesterday[n-1].End {
		return &yesterday[n-1], 0
	}
	until := at + goonseshTvGapMax.Milliseconds()
	for _, s := range today {
		if s.Start > at && s.Start < until {
			until = s.Start
		}
	}
	if dayEnd > at && dayEnd < until {
		until = dayEnd
	}
	return nil, until
}

func goonseshTvPieceAt(ctx context.Context, repo models.Repository, channelID string, at time.Time, broken map[int]bool) (goonseshTvPiece, error) {
	var piece goonseshTvPiece
	err := txn.WithReadTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
		goonseshTvMu.Lock()
		// The day's plan is asked with every channel: one asked alone would drop the others from it.
		channels, err := goonseshTvChannels()
		var ch goonseshTvChannel
		if err == nil {
			found := false
			for _, c := range channels {
				if c.ID == channelID {
					ch, found = c, true
				}
			}
			if !found {
				err = errors.New("the channel is gone")
			}
		}
		var plan *goonseshTvPlan
		if err == nil {
			plan, err = goonseshTvPlanFor(ctx, repo, channels, at)
		}
		var yesterday goonseshTvPlan
		if err == nil {
			_, start, _ := goonseshTvDayOf(at)
			_, _ = goonseshTvReadJSON(goonseshTvPlanName(start.AddDate(0, 0, -1).Format("2006-01-02")), &yesterday)
		}
		goonseshTvMu.Unlock()
		if err != nil {
			return err
		}
		ms := at.UnixMilli()
		slot, gapUntil := goonseshTvSlotAt(plan.Channels[ch.ID], yesterday.Channels[ch.ID], plan.End, ms)
		if slot == nil || broken[slot.SceneID] {
			end := gapUntil
			if slot != nil {
				end = min(slot.End, ms+goonseshTvGapMax.Milliseconds())
			}
			piece = goonseshTvPiece{length: time.Duration(end-ms) * time.Millisecond, nextFrom: time.UnixMilli(end)}
			return nil
		}
		piece = goonseshTvPiece{
			sceneID: slot.SceneID, offset: time.Duration(ms-slot.Start) * time.Millisecond,
			length: time.Duration(slot.End-ms) * time.Millisecond, nextFrom: time.UnixMilli(slot.End),
		}
		scene, err := repo.Scene.Find(ctx, slot.SceneID)
		if err != nil || scene == nil {
			return nil // played as black: piece.path stays ""
		}
		if err := scene.LoadPrimaryFile(ctx, repo.File); err != nil {
			return nil
		}
		if f := scene.Files.Primary(); f != nil {
			piece.path, piece.audio = f.Path, f.AudioCodec != ""
		}
		return nil
	})
	if piece.length > goonseshTvGapMax && piece.path == "" {
		piece.length = goonseshTvGapMax
		piece.nextFrom = at.Add(goonseshTvGapMax)
	}
	return piece, err
}

// goonseshTvPlay runs a channel until it is stopped: piece after piece, along the plan.
func goonseshTvPlay(ctx context.Context, repo models.Repository, live *goonseshTvLiveChannel) {
	// A Mac does not fall asleep under a television (macOS's own caffeinate, ended with the channel).
	if runtime.GOOS == "darwin" {
		awake := exec.CommandContext(ctx, "/usr/bin/caffeinate", "-i")
		if awake.Start() == nil {
			go func() { _ = awake.Wait() }()
		}
	}
	broken := map[int]bool{}
	streamAt := time.Now()
	var emitted time.Duration // what the playlist holds so far: the next piece's timestamps go on from it
	first := true
	for ctx.Err() == nil {
		now := time.Now()
		if now.Sub(streamAt) > goonseshTvBehindMax {
			streamAt = now
		}
		if ahead := streamAt.Sub(now); ahead > goonseshTvAheadMax {
			select {
			case <-ctx.Done():
				return
			case <-time.After(ahead - goonseshTvAheadMax/2):
			}
		}
		piece, err := goonseshTvPieceAt(ctx, repo, live.id, streamAt, broken)
		if err != nil {
			if ctx.Err() == nil {
				logger.Warnf("[goonsesh] GoonseshTV %s: %v", live.id, err)
			}
			return
		}
		if piece.length < 500*time.Millisecond {
			streamAt = piece.nextFrom
			continue
		}
		ff := manager.GetInstance().FFMpeg
		if ff == nil {
			logger.Warnf("[goonsesh] GoonseshTV: no ffmpeg")
			return
		}
		burst := goonseshTvLaterBurst
		if first {
			burst = goonseshTvFirstBurst
		}
		args := goonseshTvPieceArgs(piece, live.dir, emitted, burst, !first, goonseshTvEncoder(ff.Path()))
		cmd := ff.Command(ctx, args)
		out, err := cmd.CombinedOutput()
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			logger.Warnf("[goonsesh] GoonseshTV %s, scene %d: %v %s", live.id, piece.sceneID, err, strings.TrimSpace(string(out)))
			if piece.path == "" {
				// Not even black plays: ffmpeg itself fails. Stop rather than try again and again.
				return
			}
			broken[piece.sceneID] = true
			continue
		}
		streamAt = piece.nextFrom
		emitted += piece.length + goonseshTvPieceGap
		first = false
		goonseshTvCleanPieces(live.dir)
	}
}

// goonseshTvPieceArgs is the ffmpeg of one piece, added to the channel's live playlist.
func goonseshTvPieceArgs(p goonseshTvPiece, dir string, emitted time.Duration, burst int, after bool, encoder []string) []string {
	secs := func(d time.Duration) string { return strconv.FormatFloat(d.Seconds(), 'f', 3, 64) }
	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y"}
	rate := []string{"-readrate", "1", "-readrate_initial_burst", strconv.Itoa(burst)}
	if p.path != "" {
		args = append(args, rate...)
		if p.offset > 0 {
			args = append(args, "-ss", secs(p.offset))
		}
		args = append(args, "-i", p.path)
	} else {
		args = append(args, rate...)
		args = append(args, "-f", "lavfi", "-i", fmt.Sprintf("color=c=black:s=%dx%d:r=30", goonseshTvWidth, goonseshTvHeight))
	}
	silent := p.path == "" || !p.audio
	if silent {
		args = append(args, rate...)
		args = append(args, "-f", "lavfi", "-i", "anullsrc=r=48000:cl=stereo")
	}
	args = append(args, "-t", secs(p.length), "-map", "0:v:0")
	if silent {
		args = append(args, "-map", "1:a:0")
	} else {
		args = append(args, "-map", "0:a:0")
	}
	args = append(args,
		"-vf", fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease,pad=%d:%d:(ow-iw)/2:(oh-ih)/2,setsar=1,fps=30,format=yuv420p",
			goonseshTvWidth, goonseshTvHeight, goonseshTvWidth, goonseshTvHeight),
	)
	args = append(args, encoder...)
	args = append(args,
		"-g", strconv.Itoa(30*goonseshTvSegmentSeconds),
		"-force_key_frames", fmt.Sprintf("expr:gte(t,n_forced*%d)", goonseshTvSegmentSeconds),
		"-c:a", "aac", "-b:a", "160k", "-ac", "2", "-ar", "48000",
		"-output_ts_offset", secs(emitted),
		"-sn", "-dn",
	)
	flags := "delete_segments+append_list+omit_endlist+independent_segments"
	if after {
		flags += "+discont_start"
	}
	args = append(args,
		"-f", "hls",
		"-hls_time", strconv.Itoa(goonseshTvSegmentSeconds),
		"-hls_list_size", strconv.Itoa(goonseshTvListSegments),
		"-hls_flags", flags,
		"-hls_segment_filename", filepath.Join(dir, "seg%d.ts"),
		filepath.Join(dir, "live.m3u8"),
	)
	return args
}

var (
	goonseshTvEncoderOnce sync.Once
	goonseshTvEncoderArgs []string
)

// goonseshTvEncoder is the H.264 encoder: the Mac's own (VideoToolbox) where it works, which
// leaves the processor nearly idle, else x264.
func goonseshTvEncoder(ffmpegPath string) []string {
	goonseshTvEncoderOnce.Do(func() {
		goonseshTvEncoderArgs = []string{"-c:v", "libx264", "-preset", "veryfast", "-crf", "21", "-maxrate", "8M", "-bufsize", "16M",
			"-profile:v", "high", "-level", "4.1", "-sc_threshold", "0"}
		if runtime.GOOS != "darwin" {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		probe := exec.CommandContext(ctx, ffmpegPath, "-hide_banner", "-loglevel", "error", "-nostdin",
			"-f", "lavfi", "-i", "color=c=black:s=1280x720:r=30", "-t", "0.5", "-c:v", "h264_videotoolbox", "-f", "null", "-")
		if probe.Run() == nil {
			goonseshTvEncoderArgs = []string{"-c:v", "h264_videotoolbox", "-b:v", "6M", "-maxrate", "8M", "-bufsize", "12M",
				"-profile:v", "high", "-allow_sw", "1"}
		}
	})
	return goonseshTvEncoderArgs
}

// goonseshTvCleanPieces removes the pieces the playlist no longer names (ffmpeg leaves some behind
// when it adds to a playlist another ffmpeg began). Between two pieces only: nothing is writing.
func goonseshTvCleanPieces(dir string) {
	raw, err := os.ReadFile(filepath.Join(dir, "live.m3u8"))
	if err != nil {
		return
	}
	named := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		named[strings.TrimSpace(line)] = true
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if goonseshTvSegmentName.MatchString(e.Name()) && !named[e.Name()] {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}
