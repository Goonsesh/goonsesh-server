package api

import (
	"bytes"
	"context"
	_ "embed"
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
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/stashapp/stash/internal/goonsesh"
	"github.com/stashapp/stash/internal/manager"
	"github.com/stashapp/stash/pkg/logger"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

// GoonseshTV on the home network: with the app's switch on (it is off until the
// member turns it on), this computer plays GoonseshTV at one fixed address for every device in the
// house, http://<this computer>:9977/tv: a TV's browser or its own player, VLC, an IPTV app. A
// browser gets a page that plays it; a player gets the live HLS (also at /tv.m3u8).
//
// What plays there is one channel, the house's: picked in this app's window or with goonsesh on a
// phone or a computer (POST /goonsesh/api/tv/stream), since a TV's remote cannot. It shows what that
// channel's plan for the day has on (goonsesh_tv.go), the same as the guide on goonsesh.com, with
// GoonseshTV's logo in the top left corner.
//
// The home network only (goonseshLocalOnly) and never through the relay: it costs goonsesh nothing.
// Nothing is open while the switch is off. It plays while a device watches: the first request starts
// ffmpeg at the plan's scene and place now, and it stops a little after the last device asked for
// more. Everything leaves in one shape (1080p H.264 at 30 frames, stereo AAC) whatever the videos
// are: a TV's player never meets a change of size or format between two scenes.

const (
	goonseshTvStreamPath0    = "/tv"
	goonseshTvSegmentSeconds = 2
	goonseshTvListSegments   = 15
	goonseshTvFirstWait      = 25 * time.Second
	goonseshTvFirstSegments  = 3
	goonseshTvGapMax         = 60 * time.Second // black, at most this long before the plan is asked again
	goonseshTvBehindMax      = 30 * time.Second // further behind the plan than this, the stream jumps to it
	goonseshTvAheadMax       = 20 * time.Second
	// Seconds read at once: when the stream starts (a player starts soon), after a change of channel
	// (the new one comes soon, but not so far ahead that a player loses its place in the playlist),
	// and from one scene to the next (ffmpeg's own start).
	goonseshTvFirstBurst  = 8
	goonseshTvSwitchBurst = 2
	goonseshTvLaterBurst  = 1
	// The timestamps leave this much between two pieces: a piece's sound and last picture end a
	// little after its length (AAC frames, the last frame's own time), and the next must not start
	// under them.
	goonseshTvPieceGap                = 100 * time.Millisecond
	goonseshTvWidth, goonseshTvHeight = 1920, 1080
	// The logo, top left: its picture is goonsesh_tv_logo.png (72 px high), at this opacity.
	goonseshTvLogoX, goonseshTvLogoY = 48, 40
	goonseshTvLogoOpacity            = "0.6"
)

var goonseshTvSegmentName = regexp.MustCompile(`^seg[0-9]{1,9}\.ts$`)

// A stream nobody asked for more of this long stops.
var goonseshTvIdleAfter = 90 * time.Second

//go:embed goonsesh_tv_logo.png
var goonseshTvLogo []byte

//go:embed goonsesh_tv_hls.js
var goonseshTvHlsJS []byte

// goonseshTvStreamPath: a path of the stream, which the goonsesh routes answer (not Stash's).
func goonseshTvStreamPath(path string) bool {
	return path == goonseshTvStreamPath0 || path == goonseshTvStreamPath0+".m3u8" || strings.HasPrefix(path, goonseshTvStreamPath0+"/")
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
		r.Get(goonseshTvStreamPath0, goonseshTvStreamPage(repo))
		r.Get(goonseshTvStreamPath0+".m3u8", goonseshTvStreamPlaylist(repo))
		r.Get(goonseshTvStreamPath0+"/hls.js", goonseshTvStreamScript)
		r.Get(goonseshTvStreamPath0+"/{segment}", goonseshTvStreamSegment)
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

// goonseshTvStreamChannel is the house's channel: the one picked, "everything" where none was or
// the one picked is gone.
func goonseshTvStreamChannel(channels []goonseshTvChannel) goonseshTvChannel {
	want := goonseshBoard.tvStreamChannelID()
	for _, ch := range channels {
		if ch.ID == want {
			return ch
		}
	}
	if len(channels) > 0 {
		return channels[0]
	}
	return goonseshTvChannel{ID: goonseshTvAllID, Name: "Everything"}
}

// goonseshTvStreamState is the stream as goonsesh.com and this app's window show it.
func goonseshTvStreamState(agent *goonsesh.Agent, channels []goonseshTvChannel) map[string]any {
	return map[string]any{
		"on":      goonseshBoard.tvStreamEnabled(),
		"url":     goonseshTvStreamURL(agent),
		"channel": goonseshTvStreamChannel(channels).ID,
	}
}

// goonseshTvPickChannel: POST /goonsesh/api/tv/stream {"channel": "<id>"}, the remote control:
// goonsesh on a phone or a computer, through the relay as well. It changes what the house's stream
// plays; nothing of the stream itself leaves the house.
func goonseshTvPickChannel(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Channel string `json:"channel"`
	}
	if err := readGoonseshBody(r, &in); err != nil {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	channels, err := goonseshTvLockedChannels()
	if err != nil {
		writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	known := false
	for _, ch := range channels {
		known = known || ch.ID == in.Channel
	}
	if !known {
		writeGoonseshJSON(w, http.StatusNotFound, map[string]string{"error": "no such channel"})
		return
	}
	if err := goonseshTvSetStreamChannel(in.Channel); err != nil {
		writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeGoonseshJSON(w, http.StatusOK, map[string]any{"stream": goonseshTvStreamState(goonsesh.Current(), channels)})
}

// goonseshTvSetStreamChannel keeps the house's channel, and a stream playing switches to it.
func goonseshTvSetStreamChannel(id string) error {
	changed := goonseshBoard.tvStreamChannelID() != id
	if err := goonseshBoard.setTVStreamChannel(id); err != nil {
		return err
	}
	if changed {
		goonseshTvHouse.switchChannel()
	}
	return nil
}

// goonseshTvStreamPage answers /tv: a browser gets a page that plays the stream, anything else (a
// player) the playlist itself.
func goonseshTvStreamPage(repo models.Repository) http.HandlerFunc {
	playlist := goonseshTvStreamPlaylist(repo)
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Accept")
		if !strings.Contains(r.Header.Get("Accept"), "text/html") {
			playlist(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write([]byte(goonseshTvPageHTML))
	}
}

// A browser starts a video muted only: its controls give the sound. hls.js first: a browser that
// says it plays HLS itself may not (Chromium's own HLS failed on the stream, 2026-12-09); the
// browser's own where hls.js cannot run.
const goonseshTvPageHTML = `<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>GoonseshTV</title>
<style>html,body{margin:0;height:100%;background:#000}video{display:block;width:100%;height:100%;object-fit:contain;background:#000}</style>
</head><body>
<video id="tv" autoplay muted playsinline controls></video>
<script src="/tv/hls.js"></script>
<script>
(function () {
  var video = document.getElementById("tv"), source = "/tv.m3u8";
  if (window.Hls && window.Hls.isSupported()) {
    var hls = new window.Hls({ liveSyncDurationCount: 3 });
    hls.loadSource(source);
    hls.attachMedia(video);
    hls.on(window.Hls.Events.ERROR, function (_, data) {
      if (!data.fatal) return;
      if (data.type === window.Hls.ErrorTypes.MEDIA_ERROR) hls.recoverMediaError();
      else setTimeout(function () { hls.loadSource(source); hls.startLoad(); }, 3000);
    });
  } else {
    video.src = source;
  }
  var play = function () { video.play().catch(function () {}); };
  video.addEventListener("loadedmetadata", play);
  play();
})();
</script>
</body></html>
`

func goonseshTvStreamScript(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(goonseshTvHlsJS)
}

// goonseshTvStreamPlaylist answers the live playlist, its pieces at absolute paths. The first
// device to ask starts the stream and waits for its first pieces.
func goonseshTvStreamPlaylist(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		live, err := goonseshTvHouse.tuneIn(func(ctx context.Context, live *goonseshTvStream) {
			goonseshTvPlay(ctx, repo, live)
		})
		if err != nil {
			http.Error(w, "GoonseshTV could not start.", http.StatusServiceUnavailable)
			return
		}
		list, err := live.waitForList(r.Context(), goonseshTvFirstSegments, goonseshTvFirstWait)
		if err != nil {
			http.Error(w, "GoonseshTV could not start.", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Header().Set("Cache-Control", "no-cache, no-store")
		_, _ = w.Write([]byte(goonseshTvAbsoluteList(list, goonseshTvStreamPath0+"/")))
	}
}

// goonseshTvAbsoluteList puts the pieces of a playlist at absolute paths, so the playlist reads the
// same at /tv and at /tv.m3u8. ffmpeg marks the very first piece as a new scene, after nothing:
// that mark goes (a stricter player stumbles on it), the marks between two scenes stay.
func goonseshTvAbsoluteList(list string, prefix string) string {
	lines := strings.Split(list, "\n")
	first := strings.Contains(list, "#EXT-X-MEDIA-SEQUENCE:0\n")
	out := make([]string, 0, len(lines))
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if first && line == "#EXT-X-DISCONTINUITY" {
			continue
		}
		if line != "" && !strings.HasPrefix(line, "#") {
			first = false
			if !strings.Contains(line, "/") {
				raw = prefix + line
			}
		}
		out = append(out, raw)
	}
	return strings.Join(out, "\n")
}

func goonseshTvStreamSegment(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "segment")
	if !goonseshTvSegmentName.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	live := goonseshTvHouse.asked()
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

// The stream playing now.

type goonseshTvStream struct {
	dir      string
	cancel   context.CancelFunc
	done     chan struct{}
	switched chan struct{} // the house's channel changed

	mu    sync.Mutex
	asked time.Time
}

func (c *goonseshTvStream) touch() {
	c.mu.Lock()
	c.asked = time.Now()
	c.mu.Unlock()
}

func (c *goonseshTvStream) idleFor(now time.Time) time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return now.Sub(c.asked)
}

// waitForList waits for the playlist with at least `pieces` pieces.
func (c *goonseshTvStream) waitForList(ctx context.Context, pieces int, limit time.Duration) (string, error) {
	deadline := time.Now().Add(limit)
	for {
		raw, err := os.ReadFile(filepath.Join(c.dir, "live.m3u8"))
		if err == nil && strings.Count(string(raw), "#EXTINF") >= pieces {
			return string(raw), nil
		}
		select {
		case <-c.done:
			return "", errors.New("the stream stopped")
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

type goonseshTvHouseBoard struct {
	mu   sync.Mutex
	live *goonseshTvStream
	dir  func() string
}

var goonseshTvHouse = &goonseshTvHouseBoard{dir: func() string { return filepath.Join(goonseshTvDir(), "live") }}

// tuneIn is the stream playing, started by `play` if it is not.
func (b *goonseshTvHouseBoard) tuneIn(play func(context.Context, *goonseshTvStream)) (*goonseshTvStream, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.live != nil {
		b.live.touch()
		return b.live, nil
	}
	dir := b.dir()
	_ = os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	live := &goonseshTvStream{dir: dir, cancel: cancel, done: make(chan struct{}), switched: make(chan struct{}, 1), asked: time.Now()}
	b.live = live
	go func() {
		defer func() {
			cancel()
			b.mu.Lock()
			if b.live == live {
				b.live = nil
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

// asked is the stream playing (nil if it is not), noted as watched.
func (b *goonseshTvHouseBoard) asked() *goonseshTvStream {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.live != nil {
		b.live.touch()
	}
	return b.live
}

func (b *goonseshTvHouseBoard) stopWhenIdle(ctx context.Context, live *goonseshTvStream) {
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

// stop ends the stream (the switch went off).
func (b *goonseshTvHouseBoard) stop() {
	b.mu.Lock()
	live := b.live
	b.mu.Unlock()
	if live != nil {
		live.cancel()
	}
}

// switchChannel tells the stream playing that the house's channel changed.
func (b *goonseshTvHouseBoard) switchChannel() {
	b.mu.Lock()
	live := b.live
	b.mu.Unlock()
	if live == nil {
		return
	}
	select {
	case live.switched <- struct{}{}:
	default:
	}
}

// What the stream plays: the plan's scenes, one ffmpeg each, into one live playlist.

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

// goonseshTvPieceAt is what the house's channel has on at `at`, and that channel.
func goonseshTvPieceAt(ctx context.Context, repo models.Repository, at time.Time, broken map[int]bool) (goonseshTvPiece, string, error) {
	var piece goonseshTvPiece
	var channelID string
	err := txn.WithReadTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
		goonseshTvMu.Lock()
		// The day's plan is asked with every channel: one asked alone would drop the others from it.
		channels, err := goonseshTvChannels()
		var plan *goonseshTvPlan
		if err == nil {
			channelID = goonseshTvStreamChannel(channels).ID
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
		slot, gapUntil := goonseshTvSlotAt(plan.Channels[channelID], yesterday.Channels[channelID], plan.End, ms)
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
	return piece, channelID, err
}

// goonseshTvLogoFile is the logo where ffmpeg reads it ("" if it cannot be written: no logo then).
func goonseshTvLogoFile() string {
	path := filepath.Join(goonseshTvDir(), "logo.png")
	if raw, err := os.ReadFile(path); err == nil && string(raw) == string(goonseshTvLogo) {
		return path
	}
	if err := os.MkdirAll(goonseshTvDir(), 0o700); err != nil {
		return ""
	}
	if err := os.WriteFile(path, goonseshTvLogo, 0o600); err != nil {
		return ""
	}
	return path
}

// goonseshTvPlay runs the stream until it is stopped: piece after piece, along the plan of the
// house's channel. A change of channel ends the piece playing, and the new channel starts where its
// plan is now.
func goonseshTvPlay(ctx context.Context, repo models.Repository, live *goonseshTvStream) {
	// A Mac does not fall asleep under a TV (macOS's own caffeinate, ended with the stream).
	if runtime.GOOS == "darwin" {
		awake := exec.CommandContext(ctx, "/usr/bin/caffeinate", "-i")
		if awake.Start() == nil {
			go func() { _ = awake.Wait() }()
		}
	}
	// An ffmpeg of an app that ended without stopping it (a crash, a forced quit) would still write
	// here: it goes, and what it wrote with it.
	if goonseshTvKillLeftover() {
		_ = os.RemoveAll(live.dir)
		_ = os.MkdirAll(live.dir, 0o700)
	}
	logo := goonseshTvLogoFile()
	broken := map[int]bool{}
	streamAt := time.Now()
	var emitted time.Duration // what the playlist holds so far: the next piece's timestamps go on from it
	burst, after := goonseshTvFirstBurst, false
	for ctx.Err() == nil {
		// A change of channel from before this piece is in it already.
		select {
		case <-live.switched:
		default:
		}
		now := time.Now()
		if now.Sub(streamAt) > goonseshTvBehindMax {
			streamAt = now
		}
		if ahead := streamAt.Sub(now); ahead > goonseshTvAheadMax {
			select {
			case <-ctx.Done():
				return
			case <-live.switched:
				streamAt = time.Now()
				continue
			case <-time.After(ahead - goonseshTvAheadMax/2):
			}
		}
		piece, channelID, err := goonseshTvPieceAt(ctx, repo, streamAt, broken)
		if err != nil {
			if ctx.Err() == nil {
				logger.Warnf("[goonsesh] GoonseshTV: %v", err)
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
		args := goonseshTvPieceArgs(piece, live.dir, logo, emitted, burst, after, goonseshTvEncoder(ff.Path()))
		pieceCtx, endPiece := context.WithCancel(ctx)
		cmd := ff.Command(pieceCtx, args)
		// Ended, ffmpeg finishes the piece it is writing: the playlist keeps it whole.
		cmd.Cancel = func() error {
			if runtime.GOOS == "windows" {
				return cmd.Process.Kill()
			}
			return cmd.Process.Signal(os.Interrupt)
		}
		cmd.WaitDelay = 5 * time.Second
		var switched atomic.Bool
		finished := make(chan struct{})
		go func() {
			select {
			case <-live.switched:
				switched.Store(true)
				endPiece()
			case <-finished:
			}
		}()
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		started := time.Now()
		err = cmd.Start()
		if err == nil {
			goonseshTvKeepPid(cmd.Process.Pid)
			err = cmd.Wait()
			goonseshTvKeepPid(0)
		}
		close(finished)
		endPiece()
		if ctx.Err() != nil {
			return
		}
		if switched.Load() {
			// At most what ffmpeg could have read: the burst and the time since. The next channel's
			// timestamps start after it, a little later at worst.
			emitted += min(piece.length, time.Duration(burst)*time.Second+time.Since(started)) + goonseshTvPieceGap
			streamAt = time.Now()
			burst, after = goonseshTvSwitchBurst, true
			continue
		}
		if err != nil {
			logger.Warnf("[goonsesh] GoonseshTV %s, scene %d: %v %s", channelID, piece.sceneID, err, strings.TrimSpace(out.String()))
			if piece.path == "" {
				// Not even black plays: ffmpeg itself fails. Stop rather than try again and again.
				return
			}
			broken[piece.sceneID] = true
			continue
		}
		streamAt = piece.nextFrom
		emitted += piece.length + goonseshTvPieceGap
		burst, after = goonseshTvLaterBurst, true
		goonseshTvCleanPieces(live.dir)
	}
}

// BeforeQuit ends what must not outlive the app, where the app ends without returning to main
// (a Mac: the app framework ends the process itself, main's deferred Shutdown never runs).
func BeforeQuit() {
	goonseshTvShutdown()
}

// goonseshTvShutdown stops the stream before the app goes: its ffmpeg would play on without it.
func goonseshTvShutdown() {
	goonseshTvHouse.mu.Lock()
	live := goonseshTvHouse.live
	goonseshTvHouse.mu.Unlock()
	if live == nil {
		return
	}
	live.cancel()
	select {
	case <-live.done:
	case <-time.After(5 * time.Second):
	}
}

func goonseshTvPidFile() string {
	return filepath.Join(goonseshTvDir(), "ffmpeg.pid")
}

// goonseshTvKeepPid notes the ffmpeg writing the stream (0: none), for goonseshTvKillLeftover.
func goonseshTvKeepPid(pid int) {
	if pid == 0 {
		_ = os.Remove(goonseshTvPidFile())
		return
	}
	_ = os.WriteFile(goonseshTvPidFile(), []byte(strconv.Itoa(pid)), 0o600)
}

// goonseshTvKillLeftover ends an ffmpeg a previous run of the app left writing the stream, and says
// whether there was one. Only if the process with that number is still that ffmpeg: its command
// names this stream's folder.
func goonseshTvKillLeftover() bool {
	raw, err := os.ReadFile(goonseshTvPidFile())
	if err != nil {
		return false
	}
	_ = os.Remove(goonseshTvPidFile())
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 1 || pid == os.Getpid() || runtime.GOOS == "windows" {
		return false
	}
	ps := "ps"
	if runtime.GOOS == "darwin" {
		ps = "/bin/ps"
	}
	command, err := exec.Command(ps, "-o", "command=", "-p", strconv.Itoa(pid)).Output()
	if err != nil || !strings.Contains(string(command), filepath.Join(goonseshTvDir(), "live")) {
		return false
	}
	process, err := os.FindProcess(pid)
	if err != nil || process.Kill() != nil {
		return false
	}
	logger.Infof("[goonsesh] GoonseshTV: ended an ffmpeg left from before (%d)", pid)
	return true
}

// goonseshTvPieceArgs is the ffmpeg of one piece, added to the live playlist: the scene (or black)
// in the stream's one shape, the logo on it, silence where the scene has no sound.
func goonseshTvPieceArgs(p goonseshTvPiece, dir, logo string, emitted time.Duration, burst int, after bool, encoder []string) []string {
	secs := func(d time.Duration) string { return strconv.FormatFloat(d.Seconds(), 'f', 3, 64) }
	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y"}
	rate := []string{"-readrate", "1", "-readrate_initial_burst", strconv.Itoa(burst)}
	args = append(args, rate...)
	if p.path != "" {
		if p.offset > 0 {
			args = append(args, "-ss", secs(p.offset))
		}
		args = append(args, "-i", p.path)
	} else {
		args = append(args, "-f", "lavfi", "-i", fmt.Sprintf("color=c=black:s=%dx%d:r=30", goonseshTvWidth, goonseshTvHeight))
	}
	inputs := 1
	logoInput := -1
	if logo != "" {
		args = append(args, "-i", logo)
		logoInput, inputs = inputs, inputs+1
	}
	audio := "0:a:0"
	if p.path == "" || !p.audio {
		args = append(args, rate...)
		args = append(args, "-f", "lavfi", "-i", "anullsrc=r=48000:cl=stereo")
		audio = fmt.Sprintf("%d:a:0", inputs)
	}
	frame := fmt.Sprintf("[0:v:0]scale=%d:%d:force_original_aspect_ratio=decrease,pad=%d:%d:(ow-iw)/2:(oh-ih)/2,setsar=1,fps=30",
		goonseshTvWidth, goonseshTvHeight, goonseshTvWidth, goonseshTvHeight)
	if logoInput >= 0 {
		frame += fmt.Sprintf("[frame];[%d:v]format=rgba,colorchannelmixer=aa=%s[logo];[frame][logo]overlay=x=%d:y=%d,format=yuv420p[v]",
			logoInput, goonseshTvLogoOpacity, goonseshTvLogoX, goonseshTvLogoY)
	} else {
		frame += ",format=yuv420p[v]"
	}
	args = append(args, "-t", secs(p.length), "-filter_complex", frame, "-map", "[v]", "-map", audio)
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

// goonseshTvChannelNames is the channels for this app's window, to pick the stream's from.
func goonseshTvChannelNames() []map[string]string {
	channels, err := goonseshTvLockedChannels()
	if err != nil {
		return []map[string]string{}
	}
	out := make([]map[string]string, 0, len(channels))
	for _, ch := range channels {
		out = append(out, map[string]string{"id": ch.ID, "name": ch.Name})
	}
	return out
}
