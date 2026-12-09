package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/pkg/models"
)

// The stream on the home network is off until the member switches it on: off,
// not even its address answers. On, the home network gets it and the internet does not. GoonseshTV
// switched off takes the stream with it.
func TestTheTvStreamIsOffUntilSwitchedOn(t *testing.T) {
	b := goonseshBoard
	b.mu.Lock()
	savedTv, savedStream, savedPath := b.tv, b.tvStream, b.settings
	b.tv, b.tvStream = true, false
	b.mu.Unlock()
	t.Cleanup(func() {
		b.mu.Lock()
		b.tv, b.tvStream, b.settings = savedTv, savedStream, savedPath
		b.mu.Unlock()
	})
	dir := t.TempDir()
	loadGoonseshSettings(dir)

	handler := goonseshLocalOnly(goonseshTvStreamOnly(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})))
	ask := func(from string) int {
		req := httptest.NewRequest(http.MethodGet, "/tv", nil)
		req.Host = "192.168.0.2:9977"
		req = req.WithContext(context.WithValue(req.Context(), IPCtxKey, net.ParseIP(from)))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}

	if code := ask("192.168.0.9"); code != http.StatusNotFound {
		t.Fatalf("not switched on, the stream answered %d", code)
	}
	if err := b.setTVStream(true); err != nil {
		t.Fatal(err)
	}
	if code := ask("192.168.0.9"); code != http.StatusNoContent {
		t.Fatalf("switched on, a television in the house got %d", code)
	}
	if code := ask("203.0.113.9"); code != http.StatusForbidden {
		t.Fatalf("switched on, the internet got %d", code)
	}
	if err := b.setTV(false); err != nil {
		t.Fatal(err)
	}
	if code := ask("192.168.0.9"); code != http.StatusNotFound {
		t.Fatalf("GoonseshTV off, the stream answered %d", code)
	}

	raw, err := os.ReadFile(filepath.Join(dir, goonseshSettingsFile))
	if err != nil {
		t.Fatal(err)
	}
	var kept goonseshSettings
	if err := json.Unmarshal(raw, &kept); err != nil || !kept.TVStream {
		t.Fatalf("the choice is not kept: %s", raw)
	}
	b.mu.Lock()
	b.tvStream = false
	b.mu.Unlock()
	loadGoonseshSettings(dir)
	if err := b.setTV(true); err != nil {
		t.Fatal(err)
	}
	if !b.tvStreamEnabled() {
		t.Fatal("a restart forgot the stream was switched on")
	}
}

// A browser opening /tv gets a page that plays the stream; the page is the stream's own.
func TestABrowserGetsAPageThatPlaysTheTv(t *testing.T) {
	page := goonseshTvStreamPage(models.Repository{})
	req := httptest.NewRequest(http.MethodGet, "/tv", nil)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
	rec := httptest.NewRecorder()
	page(rec, req)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("%d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	for _, want := range []string{`source = "/tv.m3u8"`, `<script src="/tv/hls.js"></script>`, "autoplay muted playsinline controls"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if !strings.Contains(rec.Header().Get("Vary"), "Accept") {
		t.Error("no Vary: Accept, a cache could give a player the page")
	}
	if len(goonseshTvHlsJS) < 100000 || len(goonseshTvLogo) < 1000 {
		t.Fatalf("hls.js (%d bytes) or the logo (%d bytes) is not in the program", len(goonseshTvHlsJS), len(goonseshTvLogo))
	}
}

func TestATvPlaylistNamesItsPiecesByAbsolutePaths(t *testing.T) {
	// The very first piece: no mark of a new scene before it.
	start := "#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:0\n#EXT-X-DISCONTINUITY\n#EXTINF:2.000000,\nseg0.ts\n#EXT-X-DISCONTINUITY\n#EXTINF:2.000000,\nseg1.ts\n"
	if got, want := goonseshTvAbsoluteList(start, "/tv/"), "#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:0\n#EXTINF:2.000000,\n/tv/seg0.ts\n#EXT-X-DISCONTINUITY\n#EXTINF:2.000000,\n/tv/seg1.ts\n"; got != want {
		t.Fatalf("the first piece: got\n%s\nwant\n%s", got, want)
	}

	in := "#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:5\n#EXTINF:4.000000,\nseg5.ts\n#EXT-X-DISCONTINUITY\n#EXTINF:4.000000,\nseg6.ts\n"
	got := goonseshTvAbsoluteList(in, "/tv/")
	want := "#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:5\n#EXTINF:4.000000,\n/tv/seg5.ts\n#EXT-X-DISCONTINUITY\n#EXTINF:4.000000,\n/tv/seg6.ts\n"
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

// What is on: today's plan, else yesterday's last scene running past midnight, else black until the
// next scene, the day's end, or a minute.
func TestWhatTheTvStreamPlaysNow(t *testing.T) {
	yesterday := []goonseshTvSlot{{SceneID: 8, Start: -5000, End: -800}, {SceneID: 9, Start: -800, End: 1200}}
	today := []goonseshTvSlot{{SceneID: 1, Start: 1200, End: 2000}, {SceneID: 2, Start: 2000, End: 3000}, {SceneID: 3, Start: 100000, End: 200000}}
	dayEnd := int64(150000)
	for _, c := range []struct {
		at        int64
		scene     int
		gapUntil  int64
		situation string
	}{
		{500, 9, 0, "yesterday's last scene, past midnight"},
		{1200, 1, 0, "the day's first scene"},
		{2500, 2, 0, "in a scene"},
		{3000, 0, 63000, "nothing on: a minute of black"},
		{90000, 0, 100000, "black until the next scene"},
		{140000, 3, 0, "a scene"},
		{149000, 3, 0, "the last scene, running past the day's end"},
	} {
		slot, gapUntil := goonseshTvSlotAt(today, yesterday, dayEnd, c.at)
		got := 0
		if slot != nil {
			got = slot.SceneID
		}
		if got != c.scene || gapUntil != c.gapUntil {
			t.Errorf("%s (%d): scene %d, black until %d; want %d, %d", c.situation, c.at, got, gapUntil, c.scene, c.gapUntil)
		}
	}
	// The end of the day without a scene: black until midnight, not past it.
	if slot, gapUntil := goonseshTvSlotAt(nil, nil, 10000, 9000); slot != nil || gapUntil != 10000 {
		t.Errorf("before midnight: %v, %d", slot, gapUntil)
	}
}

// One piece's ffmpeg: the logo on the picture, a scene without sound gets silence, the pieces after
// the first are marked as a new scene, and the timestamps go on from what the playlist holds.
func TestATvPiecesFfmpeg(t *testing.T) {
	encoder := []string{"-c:v", "libx264"}
	quiet := goonseshTvPiece{sceneID: 4, path: "/videos/a.mp4", offset: 90 * time.Second, length: 30 * time.Second}
	joined := strings.Join(goonseshTvPieceArgs(quiet, "/live", "/tv/logo.png", 125*time.Second, 1, true, encoder), " ")
	for _, want := range []string{
		"-readrate 1 -readrate_initial_burst 1 -ss 90.000 -i /videos/a.mp4 -i /tv/logo.png",
		"-f lavfi -i anullsrc=r=48000:cl=stereo",
		"[1:v]format=rgba,colorchannelmixer=aa=0.6[logo];[frame][logo]overlay=x=48:y=40",
		"-t 30.000",
		"-map [v] -map 2:a:0",
		"-c:v libx264",
		"-output_ts_offset 125.000",
		"discont_start",
		"/live/seg%d.ts /live/live.m3u8",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in\n%s", want, joined)
		}
	}

	loud := goonseshTvPiece{sceneID: 5, path: "/videos/b.mp4", audio: true, length: time.Minute}
	joined = strings.Join(goonseshTvPieceArgs(loud, "/live", "/tv/logo.png", 0, 8, false, encoder), " ")
	if strings.Contains(joined, "anullsrc") || !strings.Contains(joined, "-map [v] -map 0:a:0") || strings.Contains(joined, "discont_start") || strings.Contains(joined, " -ss ") {
		t.Errorf("a scene with sound, from its start, first: %s", joined)
	}

	// Black, and no logo where it could not be written.
	black := goonseshTvPiece{length: time.Minute}
	joined = strings.Join(goonseshTvPieceArgs(black, "/live", "", 0, 8, true, encoder), " ")
	if !strings.Contains(joined, "color=c=black:s=1920x1080") || !strings.Contains(joined, "-map [v] -map 1:a:0") || strings.Contains(joined, "overlay") {
		t.Errorf("black: %s", joined)
	}
}

// The stream plays while devices ask for it: once, however many ask; a change of channel reaches it;
// it stops a while after the last asked, and its pieces go with it.
func TestTheTvStreamPlaysWhileWatched(t *testing.T) {
	saved := goonseshTvIdleAfter
	goonseshTvIdleAfter = 150 * time.Millisecond
	t.Cleanup(func() { goonseshTvIdleAfter = saved })
	root := t.TempDir()
	house := &goonseshTvHouseBoard{dir: func() string { return filepath.Join(root, "live") }}

	started := make(chan struct{}, 10)
	switches := make(chan struct{}, 10)
	play := func(ctx context.Context, live *goonseshTvStream) {
		started <- struct{}{}
		for {
			select {
			case <-ctx.Done():
				return
			case <-live.switched:
				switches <- struct{}{}
			}
		}
	}
	first, err := house.tuneIn(play)
	if err != nil {
		t.Fatal(err)
	}
	again, err := house.tuneIn(play)
	if err != nil || again != first {
		t.Fatalf("a second device started it again: %v", err)
	}
	<-started
	if _, err := os.Stat(first.dir); err != nil {
		t.Fatalf("no folder for its pieces: %v", err)
	}
	house.switchChannel()
	select {
	case <-switches:
	case <-time.After(2 * time.Second):
		t.Fatal("the change of channel did not reach the stream")
	}

	// Watched: it goes on past the idle time.
	for range 4 {
		time.Sleep(60 * time.Millisecond)
		if house.asked() == nil {
			t.Fatal("stopped while watched")
		}
	}
	select {
	case <-first.done:
	case <-time.After(3 * time.Second):
		t.Fatal("still playing with nobody watching")
	}
	if house.asked() != nil {
		t.Fatal("still on the board")
	}
	if _, err := os.Stat(first.dir); !os.IsNotExist(err) {
		t.Fatalf("its pieces stayed: %v", err)
	}
	house.switchChannel() // nothing playing: nothing to tell

	goonseshTvIdleAfter = time.Hour
	next, err := house.tuneIn(play)
	if err != nil {
		t.Fatal(err)
	}
	house.stop()
	select {
	case <-next.done:
	case <-time.After(3 * time.Second):
		t.Fatal("still playing after stop")
	}
}

// The remote control: a channel there is picked and kept, one that is not is refused.
func TestTheTvRemotePicksTheHousesChannel(t *testing.T) {
	b := goonseshBoard
	b.mu.Lock()
	savedChannel, savedPath := b.tvStreamChannel, b.settings
	b.tvStreamChannel = ""
	b.mu.Unlock()
	t.Cleanup(func() {
		b.mu.Lock()
		b.tvStreamChannel, b.settings = savedChannel, savedPath
		b.mu.Unlock()
	})
	dir := t.TempDir()
	b.mu.Lock()
	b.settings = filepath.Join(dir, goonseshSettingsFile)
	b.mu.Unlock()
	// The channels are read from the data folder: an empty one has "everything" alone.
	config.InitializeEmpty().SetConfigFile(filepath.Join(dir, "config.yml"))

	pick := func(channel string) int {
		req := httptest.NewRequest(http.MethodPost, "/goonsesh/api/tv/stream", strings.NewReader(`{"channel":"`+channel+`"}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		goonseshTvPickChannel(rec, req)
		return rec.Code
	}
	if got := b.tvStreamChannelID(); got != goonseshTvAllID {
		t.Fatalf("nothing picked yet: %q", got)
	}
	if code := pick("nope"); code != http.StatusNotFound {
		t.Fatalf("a channel that is not there: %d", code)
	}
	if code := pick(goonseshTvAllID); code != http.StatusOK {
		t.Fatalf("everything: %d", code)
	}
	raw, err := os.ReadFile(b.settings)
	if err != nil || !strings.Contains(string(raw), `"tvStreamChannel":"all"`) {
		t.Fatalf("the pick is not kept: %s %v", raw, err)
	}
	// A channel picked and deleted since: the stream plays everything.
	if err := b.setTVStreamChannel("gone"); err != nil {
		t.Fatal(err)
	}
	if ch := goonseshTvStreamChannel([]goonseshTvChannel{{ID: goonseshTvAllID, Name: "Everything"}, {ID: "x1", Name: "Mix"}}); ch.ID != goonseshTvAllID {
		t.Fatalf("a channel gone: plays %q", ch.ID)
	}
}

// Two scenes back to back through the real ffmpeg (GOONSESH_TV_FFMPEG=<path to ffmpeg>; skipped
// without): one with sound and one without, of two sizes, into one live playlist a player reads
// through without an error, as long as both pieces together.
func TestTwoTvPiecesPlayAsOneStream(t *testing.T) {
	ffmpeg := os.Getenv("GOONSESH_TV_FFMPEG")
	if ffmpeg == "" {
		t.Skip("GOONSESH_TV_FFMPEG not set")
	}
	dir := t.TempDir()
	run := func(args ...string) string {
		out, err := exec.Command(ffmpeg, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("ffmpeg %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	loud, quiet := filepath.Join(dir, "loud.mp4"), filepath.Join(dir, "quiet.mp4")
	run("-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=s=640x360:r=25", "-f", "lavfi", "-i", "sine=f=440:r=44100",
		"-t", "8", "-c:v", "libx264", "-c:a", "aac", loud)
	run("-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc=s=720x1280:r=60", "-t", "6", "-c:v", "libx264", quiet)

	live := filepath.Join(dir, "live")
	if err := os.MkdirAll(live, 0o700); err != nil {
		t.Fatal(err)
	}
	logo := filepath.Join(dir, "logo.png")
	if err := os.WriteFile(logo, goonseshTvLogo, 0o600); err != nil {
		t.Fatal(err)
	}
	encoder := goonseshTvEncoder(ffmpeg)
	first := goonseshTvPiece{path: loud, audio: true, offset: 3 * time.Second, length: 5 * time.Second}
	second := goonseshTvPiece{path: quiet, length: 6 * time.Second}
	run(goonseshTvPieceArgs(first, live, logo, 0, goonseshTvFirstBurst, false, encoder)...)
	goonseshTvCleanPieces(live)
	run(goonseshTvPieceArgs(second, live, logo, first.length+goonseshTvPieceGap, goonseshTvLaterBurst, true, encoder)...)
	goonseshTvCleanPieces(live)

	list, err := os.ReadFile(filepath.Join(live, "live.m3u8"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(list), "#EXT-X-DISCONTINUITY") < 1 || strings.Contains(string(list), "#EXT-X-ENDLIST") {
		t.Fatalf("not one live playlist:\n%s", list)
	}
	// Read as a player would, to its end: a live playlist has none, so a copy gets one.
	ended := filepath.Join(live, "ended.m3u8")
	if err := os.WriteFile(ended, append(list, []byte("#EXT-X-ENDLIST\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	out := run("-hide_banner", "-v", "error", "-i", ended, "-f", "null", "-")
	if strings.TrimSpace(out) != "" {
		t.Fatalf("the playlist does not read cleanly:\n%s", out)
	}
	var total float64
	for _, line := range strings.Split(string(list), "\n") {
		if rest, ok := strings.CutPrefix(line, "#EXTINF:"); ok {
			var d float64
			_, _ = fmt.Sscanf(rest, "%f", &d)
			total += d
		}
	}
	if total < 10.5 || total > 11.5 {
		t.Fatalf("%.1f s in the playlist, want 11:\n%s", total, list)
	}
}

// An ffmpeg a previous run of the app left writing the stream is ended at the next start; a process
// that now has its number and is something else is left alone.
func TestALeftoverTvFfmpegIsEnded(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("not on Windows")
	}
	dir := t.TempDir()
	config.InitializeEmpty().SetConfigFile(filepath.Join(dir, "config.yml"))
	if err := os.MkdirAll(goonseshTvDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	start := func(args ...string) *exec.Cmd {
		cmd := exec.Command("/bin/sh", append([]string{"-c", "sleep 30"}, args...)...)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill() })
		return cmd
	}
	ended := func(cmd *exec.Cmd) bool {
		done := make(chan struct{})
		go func() { _ = cmd.Wait(); close(done) }()
		select {
		case <-done:
			return true
		case <-time.After(2 * time.Second):
			return false
		}
	}

	other := start("something-else")
	goonseshTvKeepPid(other.Process.Pid)
	if goonseshTvKillLeftover() || ended(other) {
		t.Fatal("a process that is not the stream's was ended")
	}

	leftover := start("x", filepath.Join(goonseshTvDir(), "live", "live.m3u8"))
	goonseshTvKeepPid(leftover.Process.Pid)
	if !goonseshTvKillLeftover() || !ended(leftover) {
		t.Fatal("the leftover ffmpeg plays on")
	}
	if _, err := os.Stat(goonseshTvPidFile()); !os.IsNotExist(err) {
		t.Fatalf("the note of it stayed: %v", err)
	}
}
