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
	"slices"
	"strings"
	"testing"
	"time"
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

// The channel list names every channel at the address the device used.
func TestTheTvChannelListPointsAtThisComputer(t *testing.T) {
	list := goonseshTvM3U("http://192.168.0.2:9977", []goonseshTvChannel{
		{ID: "all", Name: "Everything"}, {ID: "ab12cd34", Name: `Late "night"  mix`},
	})
	for _, want := range []string{
		"#EXTM3U\n",
		`tvg-name="Everything" group-title="GoonseshTV",Everything` + "\nhttp://192.168.0.2:9977/tv/all.m3u8\n",
		`tvg-name="Late 'night' mix" group-title="GoonseshTV",Late 'night' mix` + "\nhttp://192.168.0.2:9977/tv/ab12cd34.m3u8\n",
	} {
		if !strings.Contains(list, want) {
			t.Errorf("the list lacks %q:\n%s", want, list)
		}
	}
}

func TestATvPlaylistNamesItsPiecesByAbsolutePaths(t *testing.T) {
	in := "#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:5\n#EXTINF:4.000000,\nseg5.ts\n#EXT-X-DISCONTINUITY\n#EXTINF:4.000000,\nseg6.ts\n"
	got := goonseshTvAbsoluteList(in, "/tv/all/")
	want := "#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:5\n#EXTINF:4.000000,\n/tv/all/seg5.ts\n#EXT-X-DISCONTINUITY\n#EXTINF:4.000000,\n/tv/all/seg6.ts\n"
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

// One piece's ffmpeg: a scene without sound gets silence, the pieces after the first are marked as a
// new scene, and the timestamps go on from what the playlist already holds.
func TestATvPiecesFfmpeg(t *testing.T) {
	encoder := []string{"-c:v", "libx264"}
	quiet := goonseshTvPiece{sceneID: 4, path: "/videos/a.mp4", offset: 90 * time.Second, length: 30 * time.Second}
	args := goonseshTvPieceArgs(quiet, "/live/all", 125*time.Second, 1, true, encoder)
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"-readrate 1 -readrate_initial_burst 1 -ss 90.000 -i /videos/a.mp4",
		"-f lavfi -i anullsrc=r=48000:cl=stereo",
		"-t 30.000 -map 0:v:0 -map 1:a:0",
		"-c:v libx264",
		"-output_ts_offset 125.000",
		"discont_start",
		"/live/all/seg%d.ts /live/all/live.m3u8",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in\n%s", want, joined)
		}
	}

	loud := goonseshTvPiece{sceneID: 5, path: "/videos/b.mp4", audio: true, length: time.Minute}
	joined = strings.Join(goonseshTvPieceArgs(loud, "/live/all", 0, 16, false, encoder), " ")
	if strings.Contains(joined, "anullsrc") || !strings.Contains(joined, "-map 0:a:0") || strings.Contains(joined, "discont_start") || strings.Contains(joined, " -ss ") {
		t.Errorf("a scene with sound, from its start, first: %s", joined)
	}

	black := goonseshTvPiece{length: time.Minute}
	joined = strings.Join(goonseshTvPieceArgs(black, "/live/all", 0, 16, true, encoder), " ")
	if !strings.Contains(joined, "color=c=black:s=1920x1080") || !strings.Contains(joined, "-map 1:a:0") {
		t.Errorf("black: %s", joined)
	}
}

// A channel plays while devices ask for it: once, however many ask; it stops a while after the last
// asked, and its pieces go with it. At most goonseshTvMaxLive channels play.
func TestATvChannelPlaysWhileWatched(t *testing.T) {
	saved := goonseshTvIdleAfter
	goonseshTvIdleAfter = 150 * time.Millisecond
	t.Cleanup(func() { goonseshTvIdleAfter = saved })
	root := t.TempDir()
	board := &goonseshTvLiveBoard{channels: map[string]*goonseshTvLiveChannel{}, dir: func() string { return root }}

	started := make(chan string, 10)
	play := func(ctx context.Context, live *goonseshTvLiveChannel) {
		started <- live.id
		<-ctx.Done()
	}
	first, err := board.tuneIn("all", play)
	if err != nil {
		t.Fatal(err)
	}
	again, err := board.tuneIn("all", play)
	if err != nil || again != first {
		t.Fatalf("a second device started the channel again: %v", err)
	}
	if id := <-started; id != "all" {
		t.Fatalf("started %q", id)
	}
	if _, err := os.Stat(first.dir); err != nil {
		t.Fatalf("no folder for its pieces: %v", err)
	}

	// Watched: it goes on past the idle time.
	for range 4 {
		time.Sleep(60 * time.Millisecond)
		if board.asked("all") == nil {
			t.Fatal("stopped while watched")
		}
	}
	select {
	case <-first.done:
	case <-time.After(3 * time.Second):
		t.Fatal("still playing with nobody watching")
	}
	if board.asked("all") != nil {
		t.Fatal("still on the board")
	}
	if _, err := os.Stat(first.dir); !os.IsNotExist(err) {
		t.Fatalf("its pieces stayed: %v", err)
	}

	goonseshTvIdleAfter = time.Hour
	var playing []*goonseshTvLiveChannel
	for _, id := range []string{"a", "b", "c", "d"} {
		live, err := board.tuneIn(id, play)
		if err != nil {
			t.Fatal(err)
		}
		playing = append(playing, live)
	}
	if _, err := board.tuneIn("e", play); err == nil {
		t.Fatal("a fifth channel started")
	}
	board.stopAll()
	for _, live := range playing {
		select {
		case <-live.done:
		case <-time.After(3 * time.Second):
			t.Fatalf("%s still plays after stopAll", live.id)
		}
	}
	var left []string
	for id := range board.channels {
		left = append(left, id)
	}
	if len(left) > 0 {
		slices.Sort(left)
		t.Fatalf("still on the board: %v", left)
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
	encoder := goonseshTvEncoder(ffmpeg)
	first := goonseshTvPiece{path: loud, audio: true, offset: 3 * time.Second, length: 5 * time.Second}
	second := goonseshTvPiece{path: quiet, length: 6 * time.Second}
	run(goonseshTvPieceArgs(first, live, 0, goonseshTvFirstBurst, false, encoder)...)
	goonseshTvCleanPieces(live)
	run(goonseshTvPieceArgs(second, live, first.length+goonseshTvPieceGap, goonseshTvLaterBurst, true, encoder)...)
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
