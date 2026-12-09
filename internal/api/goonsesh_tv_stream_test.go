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
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/pkg/ffmpeg"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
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

// A browser opening /tv gets a page that plays the stream full screen, with the logo and what is on,
// without a player's controls; the page is the stream's own.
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
	for _, want := range []string{`source = "/tv.m3u8"`, `tuned = source + "?from=" + from`, `video.src = tuned`, `hls.loadSource(tuned)`, `location.reload()`, `<script src="/tv/hls.js"></script>`, `<video id="tv" playsinline></video>`,
		`<img class="logo" src="/tv/logo.png"`, `<link rel="icon" href="/tv/icon.png">`, "body.shown .logo", `"/tv/now"`, "FRAG_CHANGED", "requestFullscreen", "Tap or press OK for sound",
		"remote.prompt", `"/tv/channel"`, "Playing on your TV"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if strings.Contains(body, "controls") || strings.Contains(body, "–") || strings.Contains(body, "—") || strings.Contains(strings.ToLower(body), "airplay") {
		t.Error("a player's controls or a dash on the page")
	}
	if !strings.Contains(rec.Header().Get("Vary"), "Accept") {
		t.Error("no Vary: Accept, a cache could give a player the page")
	}
	if len(goonseshTvHlsJS) < 100000 || len(goonseshTvLogo) < 1000 || len(goonseshTvIcon) < 1000 {
		t.Fatalf("hls.js (%d bytes), the logo (%d bytes) or the icon (%d bytes) is not in the program", len(goonseshTvHlsJS), len(goonseshTvLogo), len(goonseshTvIcon))
	}
}

func TestATvPlaylistNamesItsPiecesByAbsolutePaths(t *testing.T) {
	// The very first piece: no mark of a new scene before it.
	start := "#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:0\n#EXT-X-DISCONTINUITY\n#EXTINF:2.000000,\nseg0.ts\n#EXT-X-DISCONTINUITY\n#EXTINF:2.000000,\nseg1.ts\n"
	if got, want := goonseshTvAbsoluteList(start, "/tv/", 0), "#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:0\n#EXTINF:2.000000,\n/tv/seg0.ts\n#EXT-X-DISCONTINUITY\n#EXTINF:2.000000,\n/tv/seg1.ts\n"; got != want {
		t.Fatalf("the first piece: got\n%s\nwant\n%s", got, want)
	}

	in := "#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:5\n#EXTINF:4.000000,\nseg5.ts\n#EXT-X-DISCONTINUITY\n#EXTINF:4.000000,\nseg6.ts\n"
	got := goonseshTvAbsoluteList(in, "/tv/", 0)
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
	// What comes next: the first scene from then on.
	if next := goonseshTvSlotFrom(today, 2000); next == nil || next.SceneID != 2 {
		t.Errorf("after the first scene: %v", next)
	}
	if next := goonseshTvSlotFrom(today, 3000); next == nil || next.SceneID != 3 {
		t.Errorf("after a gap: %v", next)
	}
	if next := goonseshTvSlotFrom(today, 100001); next != nil {
		t.Errorf("after the day's last: %v", next)
	}
	// The end of the day without a scene: black until midnight, not past it.
	if slot, gapUntil := goonseshTvSlotAt(nil, nil, 10000, 9000); slot != nil || gapUntil != 10000 {
		t.Errorf("before midnight: %v, %d", slot, gapUntil)
	}
}

// One piece's ffmpeg: a scene a TV plays leaves as it is (copied), any other is encoded at its size
// at most the encoder's; the sound is AAC always, silence where a scene has none; the pieces after
// the first are marked as a new scene, and the timestamps go on from what the playlist holds.
func TestATvPiecesFfmpeg(t *testing.T) {
	encoder := []string{"-c:v", "libx264"}
	copied := goonseshTvPiece{sceneID: 4, path: "/videos/a.mp4", offset: 90 * time.Second, length: 30 * time.Second, copyVideo: true}
	joined := strings.Join(goonseshTvPieceArgs(copied, "/live", 125*time.Second, 1, true, encoder, 2160), " ")
	for _, want := range []string{
		"-readrate 1 -readrate_initial_burst 1 -ss 90.000 -i /videos/a.mp4 -readrate 1 -readrate_initial_burst 1 -f lavfi -i anullsrc=r=48000:cl=stereo",
		"-t 30.000 -map 0:V:0 -map 1:a:0 -c:v copy -c:a aac",
		"-output_ts_offset 125.000",
		"discont_start",
		"/live/seg%d.ts /live/live.m3u8",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "libx264") || strings.Contains(joined, "-vf") || strings.Contains(joined, "overlay") {
		t.Errorf("a copy encodes: %s", joined)
	}

	encoded := goonseshTvPiece{sceneID: 5, path: "/videos/b.mkv", audio: true, length: time.Minute}
	joined = strings.Join(goonseshTvPieceArgs(encoded, "/live", 0, 8, false, encoder, 1080), " ")
	for _, want := range []string{"-map 0:V:0 -map 0:a:0", `-vf scale=-2:min(ih\,1080),format=yuv420p -c:v libx264`, "-force_key_frames"} {
		if !strings.Contains(joined, want) {
			t.Errorf("encoded: missing %q in\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "anullsrc") || strings.Contains(joined, "discont_start") || strings.Contains(joined, " -ss ") || strings.Contains(joined, "copy") {
		t.Errorf("a scene with sound, from its start, first: %s", joined)
	}

	black := goonseshTvPiece{length: time.Minute}
	joined = strings.Join(goonseshTvPieceArgs(black, "/live", 0, 8, true, encoder, 1080), " ")
	if !strings.Contains(joined, "color=c=black:s=1920x1080") || !strings.Contains(joined, "-map 0:V:0 -map 1:a:0 -vf format=yuv420p") {
		t.Errorf("black: %s", joined)
	}

	// The encoder: the bitrate goes with the height, x264 no higher than 1080p.
	saved := goonseshTvToolbox
	goonseshTvToolboxOnce.Do(func() {})
	t.Cleanup(func() { goonseshTvToolbox = saved })
	goonseshTvToolbox = false
	if args, most := goonseshTvEncoding("", 2160); most != 1080 || !strings.Contains(strings.Join(args, " "), "-maxrate 15M") {
		t.Errorf("x264 at 4K: %v, %d", args, most)
	}
	goonseshTvToolbox = true
	if args, most := goonseshTvEncoding("", 2160); most != 2160 || !strings.Contains(strings.Join(args, " "), "h264_videotoolbox -b:v 24M") {
		t.Errorf("VideoToolbox at 4K: %v, %d", args, most)
	}
}

// Copied: H.264 in 8 bit 4:2:0 up to 4K, not turned. Anything else is encoded.
func TestTheTvCopiesWhatATvPlays(t *testing.T) {
	file := func(codec, pix, profile string, w, h int, turned int64) *ffmpeg.VideoFile {
		return &ffmpeg.VideoFile{VideoCodec: codec, Width: w, Height: h, Rotation: turned,
			VideoStream: &ffmpeg.FFProbeStream{CodecName: codec, PixFmt: pix, Profile: profile}}
	}
	for _, c := range []struct {
		file *ffmpeg.VideoFile
		copy bool
		what string
	}{
		{file("h264", "yuv420p", "High", 3840, 2160, 0), true, "4K H.264"},
		{file("h264", "yuvj420p", "Main", 1280, 720, 0), true, "720p H.264, full range"},
		{file("hevc", "yuv420p", "Main", 1920, 1080, 0), false, "HEVC"},
		{file("h264", "yuv420p10le", "High 10", 1920, 1080, 0), false, "10 bit"},
		{file("h264", "yuv444p", "High 4:4:4 Predictive", 1920, 1080, 0), false, "4:4:4"},
		{file("h264", "yuv420p", "High", 1080, 1920, 90), false, "a turned phone video"},
		{file("h264", "yuv420p", "High", 7680, 3840, 0), false, "8K"},
	} {
		if got := goonseshTvCopyable(c.file); got != c.copy {
			t.Errorf("%s: copied %v, want %v", c.what, got, c.copy)
		}
	}
}

// A copy starts at the last keyframe at or before the scene's place, rounded up to the millisecond.
func TestTheTvFindsTheKeyframeBefore(t *testing.T) {
	packets := "8.000000,K__\n8.041708,___\n9.001000,K__\n9.5,___\nN/A,K__\n10.010000,K__\n"
	if got, ok := goonseshTvLastKeyframe(packets, 0, 9800*time.Millisecond); !ok || got != 9001*time.Millisecond {
		t.Errorf("at 9.8 s: %v %v", got, ok)
	}
	if got, ok := goonseshTvLastKeyframe(packets, 0, 10010*time.Millisecond); !ok || got != 10010*time.Millisecond {
		t.Errorf("on a keyframe: %v %v", got, ok)
	}
	// The file's own start counts from its first timestamp.
	if got, ok := goonseshTvLastKeyframe(packets, 1.0, 8500*time.Millisecond); !ok || got != 8001*time.Millisecond {
		t.Errorf("a file starting at 1 s: %v %v", got, ok)
	}
	if _, ok := goonseshTvLastKeyframe(packets, 0, 7*time.Second); ok {
		t.Error("a keyframe after the place")
	}
}

// The page shows what is on its screen: what each piece shows, from its first segment; the channel
// list a TV app asks for names the stream and the logo at the address the TV used.
func TestTheTvPageKnowsWhatIsOn(t *testing.T) {
	dir := t.TempDir()
	if goonseshTvNextSegment(dir) != 0 {
		t.Fatal("no playlist yet: the first piece starts at 0")
	}
	list := "#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:7\n#EXTINF:2.0,\nseg7.ts\n#EXT-X-DISCONTINUITY\n#EXTINF:1.2,\nseg8.ts\n"
	if err := os.WriteFile(filepath.Join(dir, "live.m3u8"), []byte(list), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := goonseshTvNextSegment(dir); got != 9 {
		t.Fatalf("next segment %d, want 9", got)
	}

	live := &goonseshTvStream{}
	live.onAirFrom(goonseshTvOnAir{Seg: 0, Title: "A"})
	live.onAirFrom(goonseshTvOnAir{Seg: 5, Title: "B"})
	live.onAirFrom(goonseshTvOnAir{Seg: 5, Title: "C"}) // B wrote nothing
	for i := range goonseshTvOnAirKept {
		live.onAirFrom(goonseshTvOnAir{Seg: 10 + i, Title: "D"})
	}
	got := live.onAirNow()
	if len(got) != goonseshTvOnAirKept || got[0].Seg != 10 {
		t.Fatalf("kept %d, from %d", len(got), got[0].Seg)
	}
	other := &goonseshTvStream{}
	other.onAirFrom(goonseshTvOnAir{Seg: 0, Title: "A"})
	other.onAirFrom(goonseshTvOnAir{Seg: 5, Title: "B"})
	other.onAirFrom(goonseshTvOnAir{Seg: 5, Title: "C"})
	if items := other.onAirNow(); len(items) != 2 || items[1].Title != "C" {
		t.Fatalf("a piece that wrote nothing stayed: %+v", items)
	}

	config.InitializeEmpty().SetConfigFile(filepath.Join(dir, "config.yml"))
	// The page's device (httptest's address) has its own stream.
	goonseshTvHouse.mu.Lock()
	saved := goonseshTvHouse.streams
	goonseshTvHouse.streams = map[string]*goonseshTvStream{"192.0.2.1": other}
	goonseshTvHouse.mu.Unlock()
	t.Cleanup(func() {
		goonseshTvHouse.mu.Lock()
		goonseshTvHouse.streams = saved
		goonseshTvHouse.mu.Unlock()
	})
	rec := httptest.NewRecorder()
	goonseshTvStreamNow(rec, httptest.NewRequest(http.MethodGet, "/tv/now", nil))
	var now struct {
		Now     int64             `json:"now"`
		Channel string            `json:"channel"`
		Number  int               `json:"number"`
		OnAir   []goonseshTvOnAir `json:"onAir"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &now); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("%d %s %v", rec.Code, rec.Body, err)
	}
	if now.Channel != "Everything" || now.Number != 1 || len(now.OnAir) != 2 || now.Now < time.Now().Add(-time.Minute).UnixMilli() ||
		!strings.Contains(rec.Body.String(), `"channels":[{"id":"all","name":"Everything"}]`) {
		t.Fatalf("now: %+v", now)
	}
	if other.idleFor(time.Now()) < time.Hour {
		t.Fatal("asking what is on kept the stream playing")
	}

	req := httptest.NewRequest(http.MethodGet, "/tv/playlist.m3u", nil)
	req.Host = "192.168.0.109:9977"
	rec = httptest.NewRecorder()
	goonseshTvStreamChannelList(rec, req)
	want := "#EXTM3U\n#EXTINF:-1 tvg-id=\"goonseshtv\" tvg-name=\"GoonseshTV\" tvg-logo=\"http://192.168.0.109:9977/tv/icon.png\" group-title=\"GoonseshTV\",GoonseshTV\nhttp://192.168.0.109:9977/tv.m3u8\n"
	if rec.Body.String() != want {
		t.Fatalf("the channel list:\n%s", rec.Body)
	}
	req.Host = "evil\"\n#EXTINF"
	rec = httptest.NewRecorder()
	goonseshTvStreamChannelList(rec, req)
	if strings.Contains(rec.Body.String(), "evil") {
		t.Fatalf("a strange host got into the list:\n%s", rec.Body)
	}
}

// A device's stream plays while it asks for it: once, however often it asks, and another device has
// its own; a change of its channel reaches it alone; it stops a while after it last asked, and its
// pieces go with it.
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
	const tv, phone = "192.168.0.50", "192.168.0.60"
	first, err := house.tuneIn(tv, play)
	if err != nil {
		t.Fatal(err)
	}
	again, err := house.tuneIn(tv, play)
	if err != nil || again != first {
		t.Fatalf("the device started it again: %v", err)
	}
	<-started
	if _, err := os.Stat(first.dir); err != nil {
		t.Fatalf("no folder for its pieces: %v", err)
	}
	other, err := house.tuneIn(phone, play)
	if err != nil || other == first || other.dir == first.dir {
		t.Fatalf("another device shares the stream: %v", err)
	}
	<-started
	house.asked(tv)
	if !house.setChannel(tv, "x1") || house.channelOf(tv) != "x1" || house.channelOf(phone) == "x1" || first.channelID() != "x1" {
		t.Fatalf("the TV's channel: %q, the phone's %q", house.channelOf(tv), house.channelOf(phone))
	}
	select {
	case <-switches:
	case <-time.After(2 * time.Second):
		t.Fatal("the change of channel did not reach the stream")
	}
	house.asked(tv)
	if house.setChannel(tv, "x1") {
		t.Fatal("the same channel again counts as a change")
	}
	select {
	case <-switches:
		t.Fatal("a change reached a stream it was not for")
	case <-time.After(100 * time.Millisecond):
	}
	house.asked(tv)
	other.cancel()
	<-other.done

	// Watched: it goes on past the idle time.
	for range 4 {
		time.Sleep(60 * time.Millisecond)
		if house.asked(tv) == nil {
			t.Fatal("stopped while watched")
		}
	}
	select {
	case <-first.done:
	case <-time.After(3 * time.Second):
		t.Fatal("still playing with nobody watching")
	}
	if house.asked(tv) != nil {
		t.Fatal("still on the board")
	}
	if _, err := os.Stat(first.dir); !os.IsNotExist(err) {
		t.Fatalf("its pieces stayed: %v", err)
	}
	house.switchChannel(tv) // nothing playing: nothing to tell
	if house.channelOf(tv) != "x1" {
		t.Fatal("the device's channel went with its stream")
	}

	goonseshTvIdleAfter = time.Hour
	next, err := house.tuneIn(tv, play)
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

// Two scenes back to back through the real ffmpeg (GOONSESH_TV_FFMPEG=<path to ffmpeg>, ffprobe
// beside it; skipped without): one H.264 with sound, copied from the keyframe before its place, and
// one that is encoded (4:4:4, no sound, another size), into one live playlist a player reads through
// without an error, as long as both pieces together, the second starting at the segment the page
// was told.
func TestTwoTvPiecesPlayAsOneStream(t *testing.T) {
	ffmpegPath := os.Getenv("GOONSESH_TV_FFMPEG")
	if ffmpegPath == "" {
		t.Skip("GOONSESH_TV_FFMPEG not set")
	}
	probe := ffmpeg.NewFFProbe(filepath.Join(filepath.Dir(ffmpegPath), "ffprobe"))
	dir := t.TempDir()
	run := func(args ...string) string {
		out, err := exec.Command(ffmpegPath, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("ffmpeg %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	loud, odd := filepath.Join(dir, "loud.mp4"), filepath.Join(dir, "odd.mp4")
	run("-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=s=640x360:r=25", "-f", "lavfi", "-i", "sine=f=440:r=44100",
		"-t", "9", "-c:v", "libx264", "-pix_fmt", "yuv420p", "-g", "50", "-c:a", "aac", loud)
	run("-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc=s=720x1280:r=60", "-t", "6", "-c:v", "libx264", "-pix_fmt", "yuv444p", odd)

	ctx := context.Background()
	first := goonseshTvProbe(ctx, probe, goonseshTvPiece{path: loud, offset: 3 * time.Second, length: 5 * time.Second})
	if !first.copyVideo || !first.audio || first.offset != 2*time.Second || first.length != 6*time.Second {
		t.Fatalf("the H.264 scene: copied %v, sound %v, from %v for %v; want copied from the keyframe at 2 s for 6 s", first.copyVideo, first.audio, first.offset, first.length)
	}
	second := goonseshTvProbe(ctx, probe, goonseshTvPiece{path: odd, length: 6 * time.Second})
	if second.copyVideo || second.audio || second.height != 1280 {
		t.Fatalf("the 4:4:4 scene: copied %v, sound %v, %d high", second.copyVideo, second.audio, second.height)
	}

	live := filepath.Join(dir, "live")
	if err := os.MkdirAll(live, 0o700); err != nil {
		t.Fatal(err)
	}
	encoder, most := goonseshTvEncoding(ffmpegPath, first.height)
	run(goonseshTvPieceArgs(first, live, 0, goonseshTvFirstBurst, false, encoder, most)...)
	goonseshTvCleanPieces(live)
	from := goonseshTvNextSegment(live)
	encoder, most = goonseshTvEncoding(ffmpegPath, second.height)
	run(goonseshTvPieceArgs(second, live, first.length+goonseshTvGapAfter(first), goonseshTvLaterBurst, true, encoder, most)...)
	goonseshTvCleanPieces(live)

	list, err := os.ReadFile(filepath.Join(live, "live.m3u8"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(list), "#EXT-X-DISCONTINUITY") < 1 || strings.Contains(string(list), "#EXT-X-ENDLIST") {
		t.Fatalf("not one live playlist:\n%s", list)
	}
	if !regexp.MustCompile(fmt.Sprintf(`#EXT-X-DISCONTINUITY\n#EXTINF:[0-9.]+,\nseg%d\.ts\n`, from)).Match(list) {
		t.Fatalf("the second piece does not start at seg%d.ts:\n%s", from, list)
	}
	// The copy is the file's own picture.
	if out := run("-hide_banner", "-i", filepath.Join(live, "seg0.ts"), "-f", "null", "-t", "0.1", "-"); !strings.Contains(out, "640x360") {
		t.Fatalf("the copied piece is not the file's size:\n%s", out)
	}
	// Read as a player would, to its end: a live playlist has none, so a copy gets one. Each frame at
	// its own time, as a player shows it (the scenes have their own frame rates).
	ended := filepath.Join(live, "ended.m3u8")
	if err := os.WriteFile(ended, append(list, []byte("#EXT-X-ENDLIST\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	out := run("-hide_banner", "-v", "error", "-i", ended, "-fps_mode", "passthrough", "-enc_time_base:v", "demux", "-f", "null", "-")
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
	if total < 11.5 || total > 12.5 {
		t.Fatalf("%.1f s in the playlist, want 12:\n%s", total, list)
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
		// Two commands: a shell with one would become the sleep itself, without the arguments.
		cmd := exec.Command("/bin/sh", append([]string{"-c", "sleep 30; :"}, args...)...)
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
	goonseshTvKeepPid("192.168.0.50", other.Process.Pid)
	if goonseshTvKillLeftover() || ended(other) {
		t.Fatal("a process that is not the stream's was ended")
	}

	// Two devices' streams, and one from a version with one stream for the house (ffmpeg.pid).
	leftovers := []*exec.Cmd{
		start("x", filepath.Join(goonseshTvDir(), "live", "192-168-0-50", "live.m3u8")),
		start("x", filepath.Join(goonseshTvDir(), "live", "192-168-0-60", "live.m3u8")),
		start("x", filepath.Join(goonseshTvDir(), "live", "live.m3u8")),
	}
	goonseshTvKeepPid("192.168.0.50", leftovers[0].Process.Pid)
	goonseshTvKeepPid("192.168.0.60", leftovers[1].Process.Pid)
	if err := os.WriteFile(filepath.Join(goonseshTvDir(), "ffmpeg.pid"), []byte(strconv.Itoa(leftovers[2].Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	if !goonseshTvKillLeftover() {
		t.Fatal("no leftover ended")
	}
	for i, cmd := range leftovers {
		if !ended(cmd) {
			t.Fatalf("leftover %d plays on", i)
		}
	}
	if notes, _ := filepath.Glob(filepath.Join(goonseshTvDir(), "ffmpeg*.pid")); len(notes) != 0 {
		t.Fatalf("the notes stayed: %v", notes)
	}
}

// The page's own remote changes the house's channel, and takes JSON only: a form another site's page
// sends without asking (no CORS) does nothing.
func TestTheTvPageChangesTheChannel(t *testing.T) {
	b := goonseshBoard
	b.mu.Lock()
	savedChannel, savedPath := b.tvStreamChannel, b.settings
	b.mu.Unlock()
	t.Cleanup(func() {
		b.mu.Lock()
		b.tvStreamChannel, b.settings = savedChannel, savedPath
		b.mu.Unlock()
	})
	dir := t.TempDir()
	b.mu.Lock()
	b.settings, b.tvStreamChannel = filepath.Join(dir, goonseshSettingsFile), "gone"
	b.mu.Unlock()
	config.InitializeEmpty().SetConfigFile(filepath.Join(dir, "config.yml"))

	pick := func(contentType string) int {
		req := httptest.NewRequest(http.MethodPost, "/tv/channel", strings.NewReader(`{"channel":"all"}`))
		req.Header.Set("Content-Type", contentType)
		rec := httptest.NewRecorder()
		goonseshTvStreamPick(rec, req)
		return rec.Code
	}
	if code := pick("text/plain"); code != http.StatusUnsupportedMediaType || b.tvStreamChannelID() != "gone" {
		t.Fatalf("a form changed the channel: %d", code)
	}
	if code := pick("application/json"); code != http.StatusOK || b.tvStreamChannelID() != goonseshTvAllID {
		t.Fatalf("the page's remote: %d, channel %q", code, b.tvStreamChannelID())
	}
}

// A device is named by what its player says it is.
func TestTheTvNamesWhoWatches(t *testing.T) {
	for agent, want := range map[string]string{
		"Mozilla/5.0 (Linux; Android 12.0; Build/STTL.240206.002) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/114.0.0.0 Safari/537.36 CrKey/1.56.500000 DeviceType/AndroidTV": "Chromecast",
		"AppleCoreMedia/1.0.0.21J354 (Apple TV; U; CPU OS 17_0 like Mac OS X; en_us)":                                                                                           "Apple TV",
		"Mozilla/5.0 (SMART-TV; LINUX; Tizen 6.0) AppleWebKit/537.36 (KHTML, like Gecko) 76.0.3809.146/6.0 TV Safari/537.36":                                                    "Samsung TV",
		"Mozilla/5.0 (Web0S; Linux/SmartTV) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/87.0.4280.88 Safari/537.36 WebAppManager":                                             "LG TV",
		"Mozilla/5.0 (Linux; Android 9; AFTMM Build/PS7633) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Mobile Safari/537.36":                                           "Fire TV",
		"VLC/3.0.20 LibVLC/3.0.20":                       "VLC",
		"Kodi/21.0 (Linux; Android 11.0) Android/11.0.0": "Kodi",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36":                          "Chrome on Mac",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15":                          "Safari on Mac",
		"Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1":        "iPhone",
		"Mozilla/5.0 (Linux; Android 14; SAMSUNG SM-S921B) AppleWebKit/537.36 (KHTML, like Gecko) SamsungBrowser/25.0 Chrome/121.0 Mobile Safari/537.36": "Chrome on Android",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:133.0) Gecko/20100101 Firefox/133.0":                                                               "Firefox on Windows",
		"": "A device",
	} {
		if got, _ := goonseshTvDeviceName(agent); got != want {
			t.Errorf("%q: %q, want %q", agent, got, want)
		}
	}
}

// Who is watching: one per address, gone once it stops asking, each with the piece it asked for last.
func TestTheTvKnowsWhoIsWatching(t *testing.T) {
	audience := &goonseshTvAudience{viewers: map[string]*goonseshTvViewer{}}
	ask := func(ip, agent string, seg int, at time.Time) {
		r := httptest.NewRequest(http.MethodGet, "/tv/seg1.ts", nil)
		r.Header.Set("User-Agent", agent)
		r = r.WithContext(context.WithValue(r.Context(), IPCtxKey, net.ParseIP(ip)))
		audience.saw(r, seg, at)
	}
	start := time.Now()
	tv := "Mozilla/5.0 (SMART-TV; LINUX; Tizen 6.0) AppleWebKit/537.36 TV Safari/537.36"
	ask("192.168.0.50", "Mozilla/5.0 (Linux) AppleWebKit/537.36", -1, start)
	ask("192.168.0.50", tv, 3, start.Add(2*time.Second))
	ask("192.168.0.50", "AppleWebKit/537.36", 4, start.Add(4*time.Second)) // the surer name stays
	ask("127.0.0.1", "VLC/3.0.20 LibVLC/3.0.20", 9, start.Add(5*time.Second))
	streams := []goonseshTvOnAir{{Seg: 0, Title: "A"}, {Seg: 4, Title: "B"}, {Seg: 8, Title: "C"}}
	onAir := func(string) []goonseshTvOnAir { return streams }

	got := audience.watching(start.Add(6*time.Second), onAir)
	if len(got) != 2 {
		t.Fatalf("watching: %+v", got)
	}
	tvRow, here := got[0], got[1]
	if tvRow.Name != "Samsung TV" || tvRow.Where != "192.168.0.50" || tvRow.Here || tvRow.Since != start.UnixMilli() ||
		tvRow.OnAir == nil || tvRow.OnAir.Title != "B" {
		t.Fatalf("the TV: %+v %+v", tvRow, tvRow.OnAir)
	}
	if here.Name != "VLC" || !here.Here || here.OnAir == nil || here.OnAir.Title != "C" {
		t.Fatalf("this computer: %+v", here)
	}
	if raw, _ := json.Marshal(tvRow); !strings.Contains(string(raw), `"address":"192.168.0.50"`) || strings.Contains(string(raw), "seen") {
		t.Fatalf("json: %s", raw)
	}

	// The TV stops asking: gone after a while, and back as new.
	got = audience.watching(start.Add(24500*time.Millisecond), onAir)
	if len(got) != 1 || got[0].Name != "VLC" {
		t.Fatalf("after the TV stopped: %+v", got)
	}
	ask("192.168.0.50", tv, 20, start.Add(40*time.Second))
	got = audience.watching(start.Add(41*time.Second), onAir)
	if len(got) != 1 || got[0].Since != start.Add(40*time.Second).UnixMilli() || got[0].OnAir.Title != "C" {
		t.Fatalf("the TV again: %+v", got)
	}
}

// Chrome and a Cast player ask before they read the stream from another origin.
func TestTheTvStreamAnswersAPlayerThatAsksFirst(t *testing.T) {
	rec := httptest.NewRecorder()
	goonseshTvStreamPreflight(rec, httptest.NewRequest(http.MethodOptions, "/tv.m3u8", nil))
	h := rec.Header()
	if rec.Code != http.StatusNoContent || h.Get("Access-Control-Allow-Origin") != "*" || h.Get("Access-Control-Allow-Private-Network") != "true" {
		t.Fatalf("preflight: %d %v", rec.Code, h)
	}
}

// goonsesh's remote and a device's page: a command waits for the page's next ask, a page just opened
// gets none of the old ones, and a device without the page takes none.
func TestTheTvPageTakesTheRemotesCommands(t *testing.T) {
	saved := goonseshTvPages
	goonseshTvPages = &goonseshTvPageBoard{pages: map[string]*goonseshTvPage{}}
	t.Cleanup(func() { goonseshTvPages = saved })
	ask := func(query string) (int, []goonseshTvCommand) {
		r := httptest.NewRequest(http.MethodGet, "/tv/remote?"+query, nil)
		r.Header.Set("User-Agent", "Mozilla/5.0 (SMART-TV; LINUX; Tizen 6.0) TV Safari/537.36")
		r = r.WithContext(context.WithValue(r.Context(), IPCtxKey, net.ParseIP("192.168.0.50")))
		rec := httptest.NewRecorder()
		goonseshTvStreamRemote(rec, r)
		var out struct {
			Seq      int                 `json:"seq"`
			Commands []goonseshTvCommand `json:"commands"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("answer: %s", rec.Body.String())
		}
		return out.Seq, out.Commands
	}
	if goonseshTvPages.send("192.168.0.50", goonseshTvCommand{Reload: true}, time.Now()) {
		t.Fatal("a device that never asked took a command")
	}
	seq, commands := ask("after=-1&vol=40&muted=1&playing=0")
	if len(commands) != 0 {
		t.Fatalf("a new page got old commands: %+v", commands)
	}
	if st := goonseshTvPages.states(time.Now())["192.168.0.50"]; st.Volume != 0.4 || !st.Muted || st.Playing {
		t.Fatalf("state: %+v", st)
	}

	// The next ask waits; a command ends the wait.
	volume := 0.7
	go func() {
		time.Sleep(100 * time.Millisecond)
		goonseshTvPages.send("192.168.0.50", goonseshTvCommand{Volume: &volume}, time.Now())
	}()
	started := time.Now()
	next, commands := ask("after=" + strconv.Itoa(seq) + "&vol=40&muted=1&playing=1")
	if len(commands) != 1 || commands[0].Volume == nil || *commands[0].Volume != 0.7 || next <= seq || time.Since(started) > 5*time.Second {
		t.Fatalf("commands %+v, seq %d after %d, in %v", commands, next, seq, time.Since(started))
	}

	// The API: a volume out of range, a device without the page, then one with it.
	call := func(body string) int {
		rec := httptest.NewRecorder()
		goonseshTvRemoteCommand(rec, httptest.NewRequest(http.MethodPost, "/goonsesh/api/tv/stream/remote", strings.NewReader(body)))
		return rec.Code
	}
	if code := call(`{"address":"192.168.0.50","volume":2}`); code != http.StatusBadRequest {
		t.Fatalf("volume 2: %d", code)
	}
	if code := call(`{"address":"192.168.0.51","muted":true}`); code != http.StatusNotFound {
		t.Fatalf("no page there: %d", code)
	}
	if code := call(`{"address":"192.168.0.50","muted":false}`); code != http.StatusOK {
		t.Fatalf("the TV: %d", code)
	}
}

// What a page's player says goes to the log, JSON only, a limited number a minute, and the last
// trouble shows on goonsesh's remote until the picture moves.
func TestTheTvPageTellsWhatItsPlayerDoes(t *testing.T) {
	saved := goonseshTvPages
	goonseshTvPages = &goonseshTvPageBoard{pages: map[string]*goonseshTvPage{}}
	t.Cleanup(func() { goonseshTvPages = saved })
	tell := func(contentType, body string) int {
		r := httptest.NewRequest(http.MethodPost, "/tv/report", strings.NewReader(body))
		r.Header.Set("Content-Type", contentType)
		r = r.WithContext(context.WithValue(r.Context(), IPCtxKey, net.ParseIP("192.168.0.50")))
		rec := httptest.NewRecorder()
		goonseshTvStreamReport(rec, r)
		return rec.Code
	}
	if code := tell("text/plain", `{"kind":"stuck"}`); code != http.StatusUnsupportedMediaType {
		t.Fatalf("a form: %d", code)
	}
	if code := tell("application/json", `{"kind":"stuck","detail":"hls.js, ready 0\nnetwork 2"}`); code != http.StatusNoContent {
		t.Fatalf("report: %d", code)
	}
	goonseshTvPages.heard("192.168.0.50", 1, false, false, time.Now())
	if st := goonseshTvPages.states(time.Now())["192.168.0.50"]; st.Problem != "stuck: hls.js, ready 0 network 2" {
		t.Fatalf("problem: %q", st.Problem)
	}
	tell("application/json", `{"kind":"playing","detail":"native 3840x2160"}`)
	if st := goonseshTvPages.states(time.Now())["192.168.0.50"]; st.Problem != "" {
		t.Fatalf("still a problem once playing: %q", st.Problem)
	}
	for range goonseshTvReportsMax {
		tell("application/json", `{"kind":"hls.js","detail":"x"}`)
	}
	if goonseshTvPages.told("192.168.0.50", "hls.js", "x", time.Now()) {
		t.Fatal("no limit")
	}
}

// Each device its own channel (two TVs can play different channels): goonsesh
// puts one on a device by its address, and its page shows it at once; the page's own arrows change
// its own device's; a device new to it starts on the channel picked last.
func TestEachTvDeviceHasItsOwnChannel(t *testing.T) {
	b := goonseshBoard
	b.mu.Lock()
	savedChannel, savedPath := b.tvStreamChannel, b.settings
	b.mu.Unlock()
	goonseshTvHouse.mu.Lock()
	savedChannels := goonseshTvHouse.channels
	goonseshTvHouse.channels = nil
	goonseshTvHouse.mu.Unlock()
	savedPages := goonseshTvPages
	goonseshTvPages = &goonseshTvPageBoard{pages: map[string]*goonseshTvPage{}}
	t.Cleanup(func() {
		b.mu.Lock()
		b.tvStreamChannel, b.settings = savedChannel, savedPath
		b.mu.Unlock()
		goonseshTvHouse.mu.Lock()
		goonseshTvHouse.channels = savedChannels
		goonseshTvHouse.mu.Unlock()
		goonseshTvPages = savedPages
	})
	dir := t.TempDir()
	b.mu.Lock()
	b.settings, b.tvStreamChannel = filepath.Join(dir, goonseshSettingsFile), ""
	b.mu.Unlock()
	config.InitializeEmpty().SetConfigFile(filepath.Join(dir, "config.yml"))
	if err := goonseshTvWriteJSON("channels.json", []goonseshTvChannel{{ID: goonseshTvAllID, Name: "Everything"}, {ID: "x1", Name: "Mix"}, {ID: "x2", Name: "Late"}}); err != nil {
		t.Fatal(err)
	}
	from := func(r *http.Request, ip string) *http.Request {
		return r.WithContext(context.WithValue(r.Context(), IPCtxKey, net.ParseIP(ip)))
	}
	const tv, phone = "192.168.0.50", "192.168.0.60"
	goonseshTvPages.heard(tv, 1, false, true, time.Now())

	rec := httptest.NewRecorder()
	goonseshTvPickChannel(rec, httptest.NewRequest(http.MethodPost, "/goonsesh/api/tv/stream", strings.NewReader(`{"channel":"x1","address":"`+tv+`"}`)))
	if rec.Code != http.StatusOK || goonseshTvHouse.channelOf(tv) != "x1" || goonseshTvHouse.channelOf(phone) != "x1" {
		t.Fatalf("goonsesh's remote: %d, the TV on %q, a new device on %q", rec.Code, goonseshTvHouse.channelOf(tv), goonseshTvHouse.channelOf(phone))
	}
	if _, commands := goonseshTvPages.wait(context.Background(), tv, 0, 0); len(commands) != 1 || commands[0].Channel != "x1" {
		t.Fatalf("the TV's page was not told: %+v", commands)
	}

	req := httptest.NewRequest(http.MethodPost, "/tv/channel", strings.NewReader(`{"channel":"x2"}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	goonseshTvStreamPick(rec, from(req, phone))
	if rec.Code != http.StatusOK || goonseshTvHouse.channelOf(phone) != "x2" || goonseshTvHouse.channelOf(tv) != "x1" {
		t.Fatalf("the phone's own arrows: %d, the phone on %q, the TV on %q", rec.Code, goonseshTvHouse.channelOf(phone), goonseshTvHouse.channelOf(tv))
	}
	if goonseshTvHouse.channelOf("192.168.0.70") != "x2" {
		t.Fatalf("a new device starts on %q", goonseshTvHouse.channelOf("192.168.0.70"))
	}

	rec = httptest.NewRecorder()
	goonseshTvStreamNow(rec, from(httptest.NewRequest(http.MethodGet, "/tv/now", nil), tv))
	if !strings.Contains(rec.Body.String(), `"channel":"Mix"`) || !strings.Contains(rec.Body.String(), `"number":2`) {
		t.Fatalf("the TV's page: %s", rec.Body)
	}
}

// A member's first channels: the two studios with the most videos, each with enough of them; none
// where no studio has enough, and asked again later.
func TestTheTvStartsWithTheLibrarysStudios(t *testing.T) {
	lib := newCoverLibrary(t)
	config.InitializeEmpty().SetConfigFile(filepath.Join(t.TempDir(), "config.yml"))
	studio := func(name string, scenes int) int {
		var id int
		lib.write(func(ctx context.Context) error {
			st := models.NewStudio()
			st.Name = name
			if err := lib.repo.Studio.Create(ctx, &models.CreateStudioInput{Studio: &st}); err != nil {
				return err
			}
			id = st.ID
			for range scenes {
				if err := lib.repo.Scene.Create(ctx, &models.Scene{StudioID: &id}, nil); err != nil {
					return err
				}
			}
			return nil
		})
		return id
	}
	seed := func() []goonseshTvChannel {
		t.Helper()
		if err := txn.WithReadTxn(context.Background(), lib.repo.TxnManager, func(ctx context.Context) error {
			goonseshTvSeedChannels(ctx, lib.repo)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		channels, err := goonseshTvChannels()
		if err != nil {
			t.Fatal(err)
		}
		return channels
	}

	studio("Tiny", 3)
	if channels := seed(); len(channels) != 1 {
		t.Fatalf("a studio with few videos made a channel: %+v", channels)
	}
	if _, err := os.Stat(filepath.Join(goonseshTvDir(), "channels.json")); !os.IsNotExist(err) {
		t.Fatal("nothing to make, and still kept: never asked again")
	}

	brazzers := studio("Brazzers", 14)
	vixen := studio("Vixen", 11)
	studio("Tushy", 10)
	channels := seed()
	if len(channels) != 3 || channels[0].ID != goonseshTvAllID ||
		channels[1].Name != "Brazzers TV" || channels[1].Filter != "studio="+strconv.Itoa(brazzers) ||
		channels[2].Name != "Vixen TV" || channels[2].Filter != "studio="+strconv.Itoa(vixen) {
		t.Fatalf("first channels: %+v", channels)
	}

	// Once: a channel deleted stays deleted.
	if err := goonseshTvWriteJSON("channels.json", channels[:2]); err != nil {
		t.Fatal(err)
	}
	if again := seed(); len(again) != 2 {
		t.Fatalf("made again: %+v", again)
	}
}

// A mark between scenes that left the playlist is counted, so the pieces after it keep their place
// in a player ("discontinuity sequence mismatch (1!=0)", hls.js in Chrome, 2026-12-09).
func TestTheTvPlaylistStartsWhereAChannelBegan(t *testing.T) {
	head := "#EXTM3U\n#EXT-X-VERSION:6\n#EXT-X-TARGETDURATION:2\n#EXT-X-MEDIA-SEQUENCE:%d\n#EXT-X-INDEPENDENT-SEGMENTS\n"
	full := fmt.Sprintf(head, 20) + "#EXTINF:2.000000,\nseg20.ts\n#EXT-X-DISCONTINUITY\n#EXTINF:2.000000,\nseg21.ts\n" +
		"#EXTINF:2.000000,\nseg22.ts\n#EXT-X-DISCONTINUITY\n#EXTINF:2.000000,\nseg23.ts\n#EXTINF:2.000000,\nseg24.ts\n"
	got, gone := goonseshTvListFrom(full, 23)
	want := fmt.Sprintf(head, 23) + "#EXT-X-DISCONTINUITY\n#EXTINF:2.000000,\nseg23.ts\n#EXTINF:2.000000,\nseg24.ts\n"
	if got != want || gone != 1 {
		t.Fatalf("from 23: %d marks gone, got\n%s\nwant\n%s", gone, got, want)
	}
	for _, from := range []int{12, 20} {
		if same, n := goonseshTvListFrom(full, from); same != full || n != 0 {
			t.Fatalf("from %d, not past the first piece: changed to\n%s", from, same)
		}
	}
	if first, last := goonseshTvListSpan(full); first != 20 || last != 24 {
		t.Fatalf("the playlist spans %d to %d", first, last)
	}

	// The playlist from a piece waits for it and the two after it; past it, far ahead of it (a stream
	// started afresh) or with no playlist, the list as it is serves.
	live := &goonseshTvStream{dir: t.TempDir(), done: make(chan struct{})}
	write := func(last int) {
		var b strings.Builder
		fmt.Fprintf(&b, head, 20)
		for n := 20; n <= last; n++ {
			fmt.Fprintf(&b, "#EXTINF:2.000000,\nseg%d.ts\n", n)
		}
		if err := os.WriteFile(filepath.Join(live.dir, "live.m3u8"), []byte(b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	if _, ok := live.waitFrom(ctx, 25, time.Second); ok {
		t.Fatal("tuned in with no playlist")
	}
	write(26)
	if list, ok := live.waitFrom(ctx, 24, time.Second); !ok || !strings.Contains(list, "seg26.ts") {
		t.Fatalf("pieces 24 to 26 are there, not tuned in: %v", ok)
	}
	for _, from := range []int{20, 40} {
		if _, ok := live.waitFrom(ctx, from, time.Second); ok {
			t.Fatalf("tuned in at %d", from)
		}
	}
	go func() {
		time.Sleep(300 * time.Millisecond)
		write(29)
	}()
	started := time.Now()
	if list, ok := live.waitFrom(ctx, 27, 5*time.Second); !ok || !strings.Contains(list, "seg29.ts") || time.Since(started) > 3*time.Second {
		t.Fatalf("the new channel's pieces came, not tuned in: %v after %s", ok, time.Since(started))
	}
}

func TestTheTvPlaylistCountsTheScenesThatLeftIt(t *testing.T) {
	list := func(seq int, marks ...int) string {
		var b strings.Builder
		fmt.Fprintf(&b, "#EXTM3U\n#EXT-X-VERSION:6\n#EXT-X-TARGETDURATION:2\n#EXT-X-MEDIA-SEQUENCE:%d\n", seq)
		for n := seq; n < seq+4; n++ {
			if slices.Contains(marks, n) {
				b.WriteString("#EXT-X-DISCONTINUITY\n")
			}
			fmt.Fprintf(&b, "#EXTINF:2.000000,\nseg%d.ts\n", n)
		}
		return b.String()
	}
	var cuts goonseshTvCuts
	steps := []struct {
		list string
		want int
	}{
		{list(0, 0), 0},       // the first scene's mark goes
		{list(1, 2), 0},       // a second scene at 2
		{list(2, 2, 5), 0},    // its mark is the playlist's first: still in it
		{list(3, 5), 1},       // gone: one
		{list(4, 5), 1},       // asked again
		{list(6, 7, 9), 2},    // 5 gone, unseen as the first piece; 7 and 9 new
		{list(10, 10, 11), 4}, // 7 and 9 gone, 10 is the first piece
		{list(12), 6},         // 10 and 11 gone
	}
	for i, step := range steps {
		if got := cuts.sequence(step.list); got != step.want {
			t.Fatalf("step %d: %d marks before the playlist, want %d", i, got, step.want)
		}
	}
	got := goonseshTvAbsoluteList(list(3, 5), "/tv/", 1)
	if !strings.Contains(got, "#EXT-X-MEDIA-SEQUENCE:3\n#EXT-X-DISCONTINUITY-SEQUENCE:1\n") {
		t.Fatalf("the count is not in the playlist:\n%s", got)
	}
}
