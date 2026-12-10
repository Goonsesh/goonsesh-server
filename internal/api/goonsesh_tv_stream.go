package api

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/stashapp/stash/internal/goonsesh"
	"github.com/stashapp/stash/internal/manager"
	"github.com/stashapp/stash/pkg/ffmpeg"
	"github.com/stashapp/stash/pkg/logger"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

// GoonseshTV on the home network: with the app's switch on (it is off until the
// member turns it on), this computer plays GoonseshTV at one fixed address for every device in the
// house, http://<this computer>:9977/tv. A browser gets a page that plays it full screen, with
// GoonseshTV's logo and what is on now and next; a player (VLC, a TV's own) the live HLS, also at
// /tv.m3u8; a TV app that asks for a channel list (an IPTV app) /tv/playlist.m3u.
//
// Every device plays a stream of its own, on its own channel (two TVs can play
// different channels at once): switched on the page itself (its arrows, a TV remote's channel keys) or
// with goonsesh on a phone or a computer, each device in its own remote (POST
// /goonsesh/api/tv/stream with its address). A device new to it starts on the channel picked last,
// here or in this app's window. Each shows what its channel's plan for the day has on
// (goonsesh_tv.go), the same as the guide on goonsesh.com.
//
// A direct stream: a scene whose picture a TV plays as it is (H.264, 8 bit) leaves
// as it is, copied and not encoded again, in the file's own size and quality, and the computer does
// next to nothing. Any other (HEVC, 10 bit, a turned phone video) is encoded to H.264 at its size, up
// to 4K. The sound is AAC stereo always, which costs nothing. So GoonseshTV's logo is the page's, not
// in the picture: in the picture it would mean encoding every scene again.
//
// The home network only (goonseshLocalOnly) and never through the relay: it costs goonsesh nothing.
// Nothing is open while the switch is off. A device's stream plays while it watches: its first
// request starts ffmpeg at the plan's scene and place now, and it stops a little after the device
// last asked for more. A scene a TV plays as it is is copied, so a second TV costs next to nothing.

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
	// (the page tunes its player in at the new channel's first piece, goonseshTvListFrom, and a
	// player starts three pieces from the end: they are there at once; a player without the page
	// plays on, still well inside the playlist), and from one scene to the next (ffmpeg's own start).
	goonseshTvFirstBurst  = 8
	goonseshTvSwitchBurst = 6
	goonseshTvLaterBurst  = 1
	// How long a device tuning in at a new channel waits for its first pieces.
	goonseshTvSwitchWait = 6 * time.Second
	// The timestamps leave this much between two pieces: a piece's sound and last picture end a
	// little after its length (AAC frames, the last frame's own time), and the next must not start
	// under them.
	goonseshTvPieceGap = 100 * time.Millisecond
	// A copied picture ends later still: ffmpeg cuts it at the length by the order frames are stored
	// in, and the last ones shown can lie up to some frames past it (measured: 0.12 s at 25 frames).
	goonseshTvCopyGap = time.Second
	// Black, where the plan has nothing.
	goonseshTvBlackWidth, goonseshTvBlackHeight = 1920, 1080
	// A copy starts at a keyframe: the last one before the scene's place in the plan, looked for
	// this far back (else the scene is encoded, which starts anywhere).
	goonseshTvKeyframeLookBack = 20 * time.Second
	// What the page shows is known for this many pieces back: what a player plays lies in them.
	goonseshTvOnAirKept = 12
)

var (
	goonseshTvSegmentName   = regexp.MustCompile(`^seg[0-9]{1,9}\.ts$`)
	goonseshTvSegmentNumber = regexp.MustCompile(`seg([0-9]{1,9})\.ts`)
	goonseshTvHostName      = regexp.MustCompile(`^[A-Za-z0-9.:\[\]-]{1,200}$`)
	goonseshTvFireTv        = regexp.MustCompile(`\bAFT[A-Z0-9]{1,8}\b`) // Amazon's Fire TV models: AFTMM, AFTKA, …
)

// A stream nobody asked for more of this long stops.
var goonseshTvIdleAfter = 90 * time.Second

// GoonseshTV's logo, for the page and a TV app's channel list.
//
//go:embed goonsesh_tv_logo.png
var goonseshTvLogo []byte

//go:embed goonsesh_tv_hls.js
var goonseshTvHlsJS []byte

// GoonseshTV's TV, square: the page's tab icon and the channels' logo in a TV app (the whole
// logo looked untidy in a tab).
//
//go:embed goonsesh_tv_icon.png
var goonseshTvIcon []byte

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

func goonseshTvStreamHTTPSURL(agent *goonsesh.Agent) string {
	if agent == nil {
		return ""
	}
	return agent.HTTPSFor(goonseshTvStreamURL(agent))
}

func (s *Server) mountGoonseshTvStream(r chi.Router, _ *goonsesh.Agent) {
	repo := s.manager.Repository
	r.Group(func(r chi.Router) {
		r.Use(goonseshLocalOnly, goonseshTvStreamOnly)
		r.Get(goonseshTvStreamPath0, goonseshTvStreamPage(repo))
		r.Get(goonseshTvStreamPath0+".m3u8", goonseshTvStreamPlaylist(repo))
		r.Options(goonseshTvStreamPath0+".m3u8", goonseshTvStreamPreflight)
		r.Options(goonseshTvStreamPath0+"/{segment}", goonseshTvStreamPreflight)
		r.Get(goonseshTvStreamPath0+"/hls.js", goonseshTvStreamScript)
		r.Get(goonseshTvStreamPath0+"/logo.png", goonseshTvStreamLogo)
		r.Get(goonseshTvStreamPath0+"/icon.png", goonseshTvStreamIcon)
		r.Get(goonseshTvStreamPath0+"/now", goonseshTvStreamNow)
		r.Get(goonseshTvStreamPath0+"/playlist.m3u", goonseshTvStreamChannelList)
		r.Post(goonseshTvStreamPath0+"/channel", goonseshTvStreamPick)
		r.Get(goonseshTvStreamPath0+"/remote", goonseshTvStreamRemote)
		r.Post(goonseshTvStreamPath0+"/report", goonseshTvStreamReport)
		r.Get(goonseshTvStreamPath0+"/{segment}", goonseshTvStreamSegment)
	})
}

// goonseshTvStreamOnly: with the switch off there is no stream, not even its address. On a
// computer that uses another computer's library, the page and the playlist send a device to that
// computer's (the page asks again when its stream is gone here, and lands there).
func goonseshTvStreamOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !goonseshTvStreamOn() {
			if there := goonseshTvElsewhere(); there != "" && r.Method == http.MethodGet &&
				(r.URL.Path == goonseshTvStreamPath0 || r.URL.Path == goonseshTvStreamPath0+".m3u8") {
				target := there + strings.TrimPrefix(r.URL.Path, goonseshTvStreamPath0)
				if r.URL.RawQuery != "" {
					target += "?" + r.URL.RawQuery
				}
				w.Header().Set("Cache-Control", "no-store")
				http.Redirect(w, r, target, http.StatusFound)
				return
			}
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// goonseshTvElsewhere is the stream of the computer whose library this one uses, at its address on
// the home network ("" where this computer keeps its own, or that one has no such address).
var goonseshTvElsewhere = goonseshTvLibraryStream

func goonseshTvLibraryStream() string {
	if goonseshTvLibraryHere() {
		return ""
	}
	s := goonseshScreen
	s.mu.Lock()
	source, agent := s.settings.Source, s.agent
	s.mu.Unlock()
	if source == "" || agent == nil {
		return ""
	}
	peer, ok := agent.Peer(source)
	if !ok {
		return ""
	}
	return goonseshTvHomeAddress(peer.URLs)
}

// goonseshTvHomeAddress is the first of a computer's addresses on the home network, with the
// stream's path: a private address a TV in the house reaches (not the relay, not this computer).
func goonseshTvHomeAddress(urls []string) string {
	for _, raw := range urls {
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			continue
		}
		if ip := net.ParseIP(u.Hostname()); ip != nil && ip.IsPrivate() {
			return strings.TrimRight(u.Scheme+"://"+u.Host+u.Path, "/") + goonseshTvStreamPath0
		}
	}
	return ""
}

func goonseshTvLockedChannels() ([]goonseshTvChannel, error) {
	goonseshTvMu.Lock()
	defer goonseshTvMu.Unlock()
	return goonseshTvChannels()
}

// goonseshTvStreamChannel is the channel a device new to the stream starts on: the one picked last,
// "everything" where none was or the one picked is gone.
func goonseshTvStreamChannel(channels []goonseshTvChannel) goonseshTvChannel {
	return goonseshTvChannelFor(channels, goonseshBoard.tvStreamChannelID())
}

// goonseshTvChannelFor is the channel `want`, the first one where it is gone.
func goonseshTvChannelFor(channels []goonseshTvChannel, want string) goonseshTvChannel {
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

// goonseshTvChannelNumber is a channel's number, as the guide on goonsesh.com counts them.
func goonseshTvChannelNumber(channels []goonseshTvChannel, id string) int {
	for i, ch := range channels {
		if ch.ID == id {
			return i + 1
		}
	}
	return 1
}

// goonseshTvStreamState is the stream as goonsesh.com and this app's window show it: on or off, its
// address, the channel a new device starts on, and the devices watching now, each with its channel
// and what it gets.
func goonseshTvStreamState(agent *goonsesh.Agent, channels []goonseshTvChannel) map[string]any {
	now := time.Now()
	watching := goonseshTvViewers.watching(now, func(where string) []goonseshTvOnAir {
		if live := goonseshTvHouse.playing(where); live != nil {
			return live.onAirNow()
		}
		return nil
	})
	pages := goonseshTvPages.states(now)
	for i := range watching {
		if page, ok := pages[watching[i].Where]; ok {
			watching[i].Remote = &page
		}
		watching[i].ChannelID = goonseshTvChannelFor(channels, goonseshTvHouse.channelOf(watching[i].Where)).ID
	}
	return map[string]any{
		"on":  goonseshTvStreamOn(),
		"url": goonseshTvStreamURL(agent),
		// The same by the computer's name over https, for goonsesh.com/tv (an https page that
		// checks the computer answers before it sends a TV there); "" without a certificate.
		"httpsUrl": goonseshTvStreamHTTPSURL(agent),
		"channel":  goonseshTvStreamChannel(channels).ID,
		"watching": watching,
	}
}

// goonseshTvRemoteCommand: POST /goonsesh/api/tv/stream/remote {"address", "volume"?, "muted"?,
// "reload"?}, goonsesh's remote for one device: what its GoonseshTV page does next. Only a device
// that shows the page (/tv) takes it; a player app or a Cast TV has its own remote.
func goonseshTvRemoteCommand(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Address string   `json:"address"`
		Volume  *float64 `json:"volume"`
		Muted   *bool    `json:"muted"`
		Reload  bool     `json:"reload"`
	}
	if err := readGoonseshBody(r, &in); err != nil || (in.Volume == nil && in.Muted == nil && !in.Reload) ||
		(in.Volume != nil && (*in.Volume < 0 || *in.Volume > 1 || math.IsNaN(*in.Volume))) {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	if !goonseshTvPages.send(in.Address, goonseshTvCommand{Volume: in.Volume, Muted: in.Muted, Reload: in.Reload}, time.Now()) {
		writeGoonseshJSON(w, http.StatusNotFound, map[string]string{"error": "That device isn't showing GoonseshTV's page."})
		return
	}
	goonseshTvStreamStatus(w, r)
}

// goonseshTvStreamStatus: GET /goonsesh/api/tv/stream, the stream's state alone, which goonsesh's
// remote asks again every few seconds while it is open.
func goonseshTvStreamStatus(w http.ResponseWriter, r *http.Request) {
	channels, err := goonseshTvLockedChannels()
	if err != nil {
		writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeGoonseshJSON(w, http.StatusOK, map[string]any{"stream": goonseshTvStreamState(goonsesh.Current(), channels)})
}

// goonseshTvPickChannel: POST /goonsesh/api/tv/stream {"channel": "<id>", "address"?}, the remote
// control: goonsesh on a phone or a computer, through the relay as well. With a device's address it
// changes what that device plays; it is also the channel a device new to the stream starts on (the
// one picked last). Nothing of the stream itself leaves the house.
func goonseshTvPickChannel(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Channel string `json:"channel"`
		Address string `json:"address"`
	}
	if err := readGoonseshBody(r, &in); err != nil {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	goonseshTvPick(w, in.Address, in.Channel, true)
}

// goonseshTvPick puts channel `id` on the device at `address` ("": none, only the channel a new one
// starts on); `tell`: its page shows the change at once (goonsesh's remote; the page's own arrows
// show it already).
func goonseshTvPick(w http.ResponseWriter, address, id string, tell bool) {
	in := struct{ Channel string }{id}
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
	if address != "" && goonseshTvHouse.setChannel(address, in.Channel) && tell {
		goonseshTvPages.send(address, goonseshTvCommand{Channel: in.Channel}, time.Now())
	}
	if err := goonseshTvSetStreamChannel(in.Channel); err != nil {
		writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeGoonseshJSON(w, http.StatusOK, map[string]any{"stream": goonseshTvStreamState(goonsesh.Current(), channels)})
}

// goonseshTvSetStreamChannel keeps the channel a device new to the stream starts on (this app's
// window picks it too). The devices watching keep theirs.
func goonseshTvSetStreamChannel(id string) error {
	return goonseshBoard.setTVStreamChannel(id)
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

// The page a browser gets at /tv: the stream full screen, GoonseshTV's logo faint in the top left (as
// in Sesh mode), and for a while after it starts, after a change and on any key, touch or move of the
// mouse: the channel, what is on from when to when, and what comes next, as GoonseshTV on goonsesh.com
// shows them. No player controls: it is a TV. It starts with sound where the browser lets it, else
// muted, saying so until the first key or touch, which also asks for full screen (a browser gives
// that only for one). hls.js first: a browser that says it plays HLS itself may not (Chromium's own
// failed on the stream, 2026-12-09). A TV's browser can be years old: no newer JavaScript.
//
// The page is a remote too: the channel's arrows, and on a TV the remote's channel
// and up and down keys, change its device's channel (POST /tv/channel). And it sends the stream to a
// TV like YouTube does, where the browser finds one: Cast in a browser with the Remote Playback API.
// The TV then plays the stream itself, one address however often the scene or the channel changes,
// without the logo and the rest: those are this page's, and in the picture they would mean encoding
// it again. No AirPlay: it only ever said "connecting"; a TV opens this page in its own browser.
const goonseshTvPageHTML = `<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="theme-color" content="#000000">
<title>GoonseshTV</title>
<link rel="icon" href="/tv/icon.png">
<link rel="apple-touch-icon" href="/tv/icon.png">
<style>
html{font-size:2.2vh}
@media (max-height:640px){html{font-size:14px}}
html,body{margin:0;height:100%;overflow:hidden;background:#000;color:#fff;font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,Helvetica,Arial,sans-serif}
body.idle{cursor:none}
video{position:fixed;top:0;left:0;width:100%;height:100%;object-fit:contain}
.logo{position:fixed;top:2.2vh;left:1.6vw;height:3.6vh;min-height:22px;opacity:.35;transition:opacity .35s ease;pointer-events:none}
body.shown .logo,body.remote .logo{opacity:1}
.osd{opacity:0;transition:opacity .35s ease;pointer-events:none}
body.shown .osd,body.remote .osd{opacity:1;pointer-events:auto}
.channel{position:fixed;top:7.6vh;left:1.6vw;display:flex;align-items:center;padding:.35rem .5rem .35rem .35rem;border-radius:.7rem;background:rgba(0,0,0,.5);font-weight:800}
.number{display:inline-block;min-width:1.6rem;height:1.6rem;line-height:1.6rem;margin-right:.6rem;padding:0 .35rem;box-sizing:border-box;border-radius:.45rem;background:#ED3EF7;text-align:center}
.name{margin-right:.3rem}
.pending .name{opacity:.6}
.info{position:fixed;left:1.6vw;right:1.6vw;bottom:3vh;padding:.8rem 1rem;border-radius:.8rem;background:rgba(0,0,0,.5)}
.row{display:flex;align-items:baseline}
.title{flex:1;min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;font-size:1.1rem;font-weight:800}
.time{flex:none;margin-left:.8rem;font-size:.82rem;opacity:.75}
.bar{height:.25rem;margin-top:.55rem;overflow:hidden;border-radius:1rem;background:rgba(255,255,255,.25)}
.fill{height:100%;width:0;background:#ED3EF7;transition:width 1s linear}
.next{margin-top:.5rem;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;font-size:.82rem;opacity:.8}
.tools{position:fixed;top:2.2vh;right:1.6vw;display:flex;align-items:center}
.sound{display:none;padding:.45rem .9rem;border-radius:1rem;background:rgba(0,0,0,.6);font-weight:700}
body.muted .sound{display:block}
button{font:inherit;color:inherit}
.tool,.step{display:inline-flex;align-items:center;justify-content:center;border:0;background:rgba(0,0,0,.6);cursor:pointer}
.tool{width:2.4rem;height:2.4rem;margin-left:.6rem;border-radius:50%}
.step{width:1.6rem;height:1.6rem;margin-left:.2rem;border-radius:.45rem;background:rgba(255,255,255,.12)}
.tool svg,.step svg{width:58%;height:58%;fill:none;stroke:#fff;stroke-width:2;stroke-linecap:round;stroke-linejoin:round}
.tool:focus-visible,.step:focus-visible{outline:2px solid #ED3EF7}
.away{position:fixed;top:0;left:0;width:100%;height:100%;display:none;align-items:center;justify-content:center;text-align:center;font-size:1.4rem;font-weight:800}
body.remote .away{display:flex}
body.remote video{visibility:hidden}
.toast{position:fixed;top:2.2vh;left:50%;transform:translateX(-50%);padding:.45rem .9rem;border-radius:1rem;background:rgba(0,0,0,.6);font-weight:700;opacity:0;transition:opacity .25s ease;pointer-events:none}
.toast.on{opacity:1}
.problem{position:fixed;top:50%;left:50%;transform:translate(-50%,-50%);max-width:80vw;text-align:center;display:none}
body.trouble .problem{display:block}
.problem strong{display:block;font-size:1.3rem}
.problem span{display:block;margin-top:.5rem;font-size:.8rem;opacity:.7}
[hidden]{display:none!important}
</style>
</head><body class="shown">
<video id="tv" playsinline></video>
<div class="away">Playing on your TV</div>
<div class="problem"><strong id="problem">No picture yet</strong><span id="problemDetail"></span></div>
<div class="toast" id="toast"></div>
<img class="logo" src="/tv/logo.png" alt="GoonseshTV">
<div class="osd channel" id="channel"><span class="number" id="number"></span><span class="name" id="name"></span><button type="button" class="step" id="down" aria-label="Previous channel" hidden><svg viewBox="0 0 24 24"><polyline points="6 9 12 15 18 9"></polyline></svg></button><button type="button" class="step" id="up" aria-label="Next channel" hidden><svg viewBox="0 0 24 24"><polyline points="18 15 12 9 6 15"></polyline></svg></button></div>
<div class="osd info">
<div class="row"><span class="title" id="title"></span><span class="time" id="time"></span></div>
<div class="bar" id="bar"><div class="fill" id="fill"></div></div>
<div class="next" id="next"><span id="nextLead"></span><strong id="nextTitle"></strong></div>
</div>
<div class="tools"><div class="sound" id="sound">Tap or press OK for sound</div><button type="button" class="osd tool" id="send" hidden aria-label="Play on your TV" title="Play on your TV"><svg viewBox="0 0 24 24" id="cast" hidden><path d="M2 16.1A5 5 0 0 1 5.9 20M2 12.05A9 9 0 0 1 9.95 20M2 8V6a2 2 0 0 1 2-2h16a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2h-6"></path><line x1="2" y1="20" x2="2.01" y2="20"></line></svg></button></div>
<script src="/tv/hls.js"></script>
<script>
(function () {
  var video = document.getElementById("tv"), source = "/tv.m3u8", body = document.body;
  var onAir = [], channel = { name: "", number: "" }, channels = [], channelId = "", pending = null;
  var offset = 0, playing = -1, shownKey = "", hideAt = 0, started = false;
  // The address the player plays: after a change of channel, from the new channel's first piece on.
  var tuned = source, tuning = null, tuneTimer = 0;
  function el(id) { return document.getElementById(id); }
  // What a TV's browser does with the stream, told to the app (its log), which can show it on
  // goonsesh's remote: a TV's own screen is all a member sees of it otherwise.
  var reports = 0, reported = {};
  function report(kind, detail) {
    if (reports++ > 60) return;
    try {
      var xhr = new XMLHttpRequest();
      xhr.open("POST", "/tv/report", true);
      xhr.setRequestHeader("Content-Type", "application/json");
      xhr.send(JSON.stringify({ kind: kind, detail: String(detail || "").slice(0, 600) }));
    } catch (e) {}
  }
  window.onerror = function (message, src, line) { report("script", message + " " + (src || "") + ":" + line); };
  function can(type) {
    try { return window.MediaSource && window.MediaSource.isTypeSupported(type) ? "yes" : "no"; } catch (e) { return "?"; }
  }
  var toastTimer = 0;
  function toast(text) {
    el("toast").textContent = text;
    el("toast").className = "toast on";
    clearTimeout(toastTimer);
    toastTimer = setTimeout(function () { el("toast").className = "toast"; }, 2000);
  }
  function trouble(text, detail) {
    el("problem").textContent = text;
    el("problemDetail").textContent = detail || "";
    body.classList.toggle("trouble", !!text);
  }
  function clock(ms) {
    var d = new Date(ms);
    try { return d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" }); }
    catch (e) { return d.getHours() + ":" + ("0" + d.getMinutes()).slice(-2); }
  }
  function show(ms) {
    hideAt = Math.max(hideAt, Date.now() + ms);
    body.classList.add("shown");
    body.classList.remove("idle");
  }
  // What the screen shows: the piece the segment playing belongs to (the last one without hls.js).
  function current() {
    var item = null;
    for (var i = 0; i < onAir.length; i++) {
      if (playing < 0 || onAir[i].seg <= playing) item = onAir[i];
    }
    return item || onAir[0] || null;
  }
  function render() {
    var item = current(), on = !!(item && item.title), now = Date.now() + offset;
    if (pending && item && (item.channelId ? item.channelId === pending.id : item.channel === pending.name)) pending = null;
    var shown = pending || (item ? { name: item.channel, number: item.number } : channel);
    el("channel").classList.toggle("pending", !!pending);
    el("number").textContent = shown.number;
    el("name").textContent = shown.name;
    el("up").hidden = el("down").hidden = channels.length < 2;
    el("title").textContent = on ? item.title : item ? "Off the air" : "Tuning in";
    el("time").textContent = on ? clock(item.start) + " to " + clock(item.end) : "";
    el("bar").hidden = !on;
    if (on) el("fill").style.width = Math.max(0, Math.min(100, (now - item.start) / (item.end - item.start) * 100)) + "%";
    var next = !!(item && item.nextTitle);
    el("next").hidden = !next;
    el("nextLead").textContent = next ? (on ? "Up next at " + clock(item.nextStart) + ": " : "Back at " + clock(item.nextStart) + " with ") : "";
    el("nextTitle").textContent = next ? item.nextTitle : "";
    var key = item ? item.seg + "/" + item.channel : "";
    if (key !== shownKey) {
      shownKey = key;
      show(6000);
    }
  }
  function load() {
    var asked = Date.now(), xhr = new XMLHttpRequest();
    xhr.open("GET", "/tv/now", true);
    xhr.onload = function () {
      // No stream here any more (switched off, or this computer uses another's library): the page
      // asks again, and lands where GoonseshTV plays now.
      if (xhr.status === 404) {
        location.reload();
        return;
      }
      if (xhr.status !== 200) return;
      try {
        var d = JSON.parse(xhr.responseText);
        offset = d.now - (asked + Date.now()) / 2;
        onAir = d.onAir || [];
        channel = { name: d.channel || "", number: d.number || "" };
        channels = d.channels || [];
        channelId = d.channelId || "";
        render();
      } catch (e) {}
      tuneCheck();
    };
    xhr.send();
  }
  // A change of channel: the stream is asked what it has on until the new channel's first piece is
  // in it, and the player tunes in there, instead of playing first what it still had of the old one.
  function tuneTo(id) {
    var after = -1;
    for (var i = 0; i < onAir.length; i++) after = Math.max(after, onAir[i].seg);
    tuning = { id: id, after: after, until: Date.now() + 20000 };
    clearTimeout(tuneTimer);
    tuneTimer = setTimeout(load, 300);
  }
  function tuneCheck() {
    if (!tuning) return;
    var from = -1;
    for (var i = 0; i < onAir.length; i++) {
      var item = onAir[i];
      if (item.channelId === tuning.id && item.seg > tuning.after && (from < 0 || item.seg < from)) from = item.seg;
    }
    clearTimeout(tuneTimer);
    if (from >= 0) {
      tuning = null;
      tuned = source + "?from=" + from;
      if (method === "native") startNative("");
      else if (method === "hls.js") startHls("");
    } else if (Date.now() < tuning.until) {
      tuneTimer = setTimeout(load, 300);
    } else {
      tuning = null;
    }
  }
  // This device's channel, one up or down: its stream changes to it within seconds.
  function step(by) {
    if (channels.length < 2) return;
    var at = 0;
    for (var i = 0; i < channels.length; i++) if (channels[i].id === (pending ? pending.id : channelId)) at = i;
    var to = (at + by + channels.length) % channels.length, id = channels[to].id;
    pending = { id: id, name: channels[to].name, number: to + 1 };
    channelId = id;
    render();
    show(6000);
    tuneTo(id);
    var xhr = new XMLHttpRequest();
    xhr.open("POST", "/tv/channel", true);
    xhr.setRequestHeader("Content-Type", "application/json");
    xhr.send(JSON.stringify({ channel: id }));
  }
  function play(sound) {
    video.muted = !sound;
    var p = video.play();
    if (p && p.then) {
      p.then(function () { body.classList.toggle("muted", video.muted); }, function () { if (sound) play(false); });
    } else {
      body.classList.toggle("muted", video.muted);
    }
  }
  function full() {
    var root = document.documentElement;
    if (document.fullscreenElement || document.webkitFullscreenElement) return;
    var ask = root.requestFullscreen || root.webkitRequestFullscreen;
    if (!ask) return;
    try {
      var p = ask.call(root);
      if (p && p.catch) p.catch(function () {});
    } catch (e) {}
  }
  function wake(event) {
    show(5000);
    var key = event.type === "keydown" ? event.keyCode || 0 : -1;
    if (key === 27 || key === 8 || key === 10009 || key === 461) return; // Escape, a TV remote's back
    if (key === 38 || key === 33 || key === 427) { step(1); return; }   // up, page up, channel up
    if (key === 40 || key === 34 || key === 428) { step(-1); return; }  // down, page down, channel down
    if (body.classList.contains("remote")) return;
    if (video.muted) play(true);
    if (key === -1 || key === 13) full();
  }
  function tool(id, then) {
    el(id).addEventListener("click", function (event) {
      event.stopPropagation();
      show(5000);
      then();
    });
  }
  tool("up", function () { step(1); });
  tool("down", function () { step(-1); });

  // Safari: its own player. Elsewhere hls.js, and where that shows no picture (a TV's browser, as on
  // a Samsung TV that showed the page and no video) the browser's own player, where it has one. A TV
  // is not asked to Cast (a second video there can take the TV's one video decoder).
  var safari = !!window.WebKitPlaybackTargetAvailabilityEvent && video.canPlayType("application/vnd.apple.mpegurl") !== "";
  var tvBrowser = /Tizen|SMART-TV|SmartTV|Web0S|webOS|NetCast|BRAVIA|HbbTV|CrKey|Android TV|GoogleTV|\bAFT[A-Z0-9]/.test(navigator.userAgent);
  var nativeHls = video.canPlayType("application/vnd.apple.mpegurl") !== "";
  var hlsOk = !!(window.Hls && window.Hls.isSupported());
  var hls = null, method = "", mediaErrors = 0, triedNative = false, triedHls = false;
  var lastTime = -1, stuckSince = Date.now(), seenPlaying = false;
  report("start", "hls.js " + (window.Hls ? window.Hls.version + (hlsOk ? "" : " unsupported") : "missing") +
    ", avc1.640034 " + can('video/mp4; codecs="avc1.640034"') + ", avc1.640033 " + can('video/mp4; codecs="avc1.640033"') +
    ", avc1.640028 " + can('video/mp4; codecs="avc1.640028"') + ", aac " + can('audio/mp4; codecs="mp4a.40.2"') +
    ", native hls " + (nativeHls ? video.canPlayType("application/vnd.apple.mpegurl") : "no") +
    ", screen " + screen.width + "x" + screen.height + "@" + (window.devicePixelRatio || 1));
  function startNative(why) {
    if (hls) {
      try { hls.destroy(); } catch (e) {}
      hls = null;
    }
    method = "native";
    triedNative = true;
    if (why) report("switch", "to the browser's own player: " + why);
    stuckSince = Date.now();
    video.src = tuned;
    try { video.load(); } catch (e) {}
    play(!video.muted);
  }
  function startHls(why) {
    method = "hls.js";
    triedHls = true;
    mediaErrors = 0;
    if (why) report("switch", "to hls.js: " + why);
    stuckSince = Date.now();
    if (hls) {
      try { hls.destroy(); } catch (e) {}
      hls = null;
    }
    if (video.getAttribute("src")) {
      video.removeAttribute("src");
      try { video.load(); } catch (e) {}
    }
    hls = new window.Hls({ liveSyncDurationCount: 3 });
    hls.loadSource(tuned);
    hls.attachMedia(video);
    hls.on(window.Hls.Events.FRAG_CHANGED, function (_, data) {
      var m = /seg(\d+)\.ts/.exec((data && data.frag && (data.frag.relurl || data.frag.url)) || "");
      if (m) {
        playing = parseInt(m[1], 10);
        render();
      }
    });
    hls.on(window.Hls.Events.ERROR, function (_, data) {
      var what = data.type + " " + data.details + (data.fatal ? " (fatal)" : "") + (data.reason ? ": " + data.reason : "") +
        (data.error && data.error.message ? ": " + data.error.message : "");
      if (data.fatal || !reported[data.details]) {
        reported[data.details] = true;
        report("hls.js", what);
      }
      if (!data.fatal) return;
      var codec = /Codec|Incompatible/.test(data.details);
      if (data.type === window.Hls.ErrorTypes.MEDIA_ERROR || codec) {
        mediaErrors += 1;
        if ((codec || mediaErrors > 2) && nativeHls && !triedNative) {
          startNative(what);
        } else if (codec || mediaErrors > 4) {
          trouble("This browser can't play the picture", what);
        } else {
          hls.recoverMediaError();
        }
      } else {
        setTimeout(function () { if (hls) { hls.loadSource(tuned); hls.startLoad(); } }, 3000);
      }
    });
  }
  video.addEventListener("error", function () {
    var e = video.error;
    var what = e ? "code " + e.code + (e.message ? ": " + e.message : "") : "unknown";
    report("video", method + " " + what);
    if (method === "native" && hlsOk && !triedHls) startHls(what);
  });
  // The player that showed a picture here last time goes first (a Samsung's own: its hls.js cannot
  // decode 4K).
  var worked = "";
  try { worked = localStorage.getItem("goonseshTvPlayer") || ""; } catch (e) {}
  if (!safari && hlsOk && !(worked === "native" && nativeHls)) startHls("");
  else if (nativeHls) {
    method = "native";
    if (worked === "native") triedNative = true;
    video.src = tuned;
  } else {
    trouble("This browser can't play the picture", "no hls.js and no HLS of its own");
  }
  if (!safari && !tvBrowser) {
    var caster = document.createElement("video");
    if (caster.remote && caster.remote.watchAvailability) {
      caster.preload = "none";
      caster.src = location.protocol + "//" + location.host + source;
      el("cast").hidden = false;
      try {
        var watching = caster.remote.watchAvailability(function (available) { el("send").hidden = !available; });
        if (watching && watching.catch) watching.catch(function () {});
      } catch (e) {}
      caster.remote.onconnect = function () {
        body.classList.add("remote");
        video.pause();
        var p = caster.play();
        if (p && p.catch) p.catch(function () {});
      };
      caster.remote.ondisconnect = function () {
        body.classList.remove("remote");
        caster.pause();
        play(!video.muted);
      };
      tool("send", function () {
        var p = caster.remote.prompt();
        if (p && p.catch) p.catch(function () {});
      });
    }
  }
  video.addEventListener("loadedmetadata", function () {
    if (started) return;
    started = true;
    play(true);
  });
  // Tuned in again (a change of channel): it plays on as soon as it can.
  video.addEventListener("canplay", function () {
    if (started && video.paused && !body.classList.contains("remote")) play(!video.muted);
  });
  document.addEventListener("click", wake);
  document.addEventListener("touchend", wake);
  document.addEventListener("keydown", wake);
  document.addEventListener("mousemove", function () { show(3000); });
  function ranges() {
    var out = [];
    try { for (var i = 0; i < video.buffered.length; i++) out.push(video.buffered.start(i).toFixed(1) + "-" + video.buffered.end(i).toFixed(1)); } catch (e) {}
    return out.join(",") || "none";
  }
  // The picture, watched: moving, it is told once; stuck for 20 s (nothing to show, or not moving
  // while it plays), the other player is tried, then the screen says so.
  function watchPicture() {
    if (body.classList.contains("remote")) return;
    var t = video.currentTime;
    if (video.readyState > 2 && t !== lastTime && !video.paused) {
      lastTime = t;
      stuckSince = Date.now();
      if (!seenPlaying) {
        seenPlaying = true;
        report("playing", method + " " + video.videoWidth + "x" + video.videoHeight);
        try { localStorage.setItem("goonseshTvPlayer", method); } catch (e) {}
        trouble("");
      }
      return;
    }
    if (video.paused && video.readyState > 2) {
      stuckSince = Date.now();
      return;
    }
    if (Date.now() - stuckSince < 20000) return;
    stuckSince = Date.now();
    var what = method + ", ready " + video.readyState + ", network " + video.networkState + ", " + (video.paused ? "paused" : "playing") +
      ", " + video.videoWidth + "x" + video.videoHeight + ", at " + t.toFixed(1) + ", buffered " + ranges();
    report("stuck", what);
    seenPlaying = false;
    if (method === "hls.js" && nativeHls && !triedNative) startNative("no picture in 20 s");
    else if (method === "native" && hlsOk && !triedHls) startHls("no picture in 20 s");
    else {
      trouble("No picture yet", what);
      // The stream may have started afresh (the app restarted, its pieces counted from 0 again): the
      // player that is left tunes in again.
      tuned = source;
      if (method === "native") startNative("tune in again");
      else if (hlsOk) startHls("tune in again");
    }
  }
  setInterval(function () {
    if (Date.now() > hideAt) {
      body.classList.remove("shown");
      body.classList.add("idle");
    }
    if (started && video.paused && video.readyState > 2 && !body.classList.contains("remote")) play(!video.muted);
    watchPicture();
    render();
  }, 1000);

  // goonsesh's remote: volume, sound and reload, sent through the app. A request
  // that waits for the next command, and says how the page is (volume, sound, picture) each time.
  var after = -1, listening = null;
  function listen() {
    var xhr = new XMLHttpRequest();
    listening = xhr;
    xhr.open("GET", "/tv/remote?after=" + after + "&vol=" + Math.round(video.volume * 100) + "&muted=" + (video.muted ? 1 : 0) +
      "&playing=" + (seenPlaying && !video.paused ? 1 : 0), true);
    xhr.timeout = 40000;
    xhr.onload = function () {
      listening = null;
      var ok = xhr.status === 200;
      if (ok) {
        try {
          var d = JSON.parse(xhr.responseText), commands = d.commands || [];
          if (after >= 0) for (var i = 0; i < commands.length; i++) obey(commands[i]);
          after = d.seq;
        } catch (e) { ok = false; }
      }
      setTimeout(listen, ok ? 0 : 5000);
    };
    xhr.onerror = xhr.ontimeout = function () { listening = null; setTimeout(listen, 5000); };
    xhr.onabort = function () { listening = null; setTimeout(listen, 0); };
    xhr.send();
  }
  function obey(c) {
    if (c.reload) {
      location.reload();
      return;
    }
    if (c.channel) {
      // Switched with goonsesh: the new channel on screen now, what it has on once it plays.
      for (var i = 0; i < channels.length; i++) {
        if (channels[i].id === c.channel) pending = { id: c.channel, name: channels[i].name, number: i + 1 };
      }
      channelId = c.channel;
      render();
      show(6000);
      tuneTo(c.channel);
    }
    if (typeof c.volume === "number") {
      video.volume = Math.max(0, Math.min(1, c.volume));
      toast("Volume " + Math.round(video.volume * 100));
    }
    if (c.muted === true) {
      video.muted = true;
      body.classList.add("muted");
      toast("Sound off");
    } else if (c.muted === false) {
      play(true);
      toast("Sound on");
    }
  }
  // A change on the TV itself is told at once: the waiting request goes again.
  video.addEventListener("volumechange", function () {
    body.classList.toggle("muted", video.muted);
    if (listening) listening.abort();
  });
  listen();
  setInterval(load, 5000);
  show(8000);
  load();
  full();
})();
</script>
</body></html>
`

func goonseshTvStreamScript(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(goonseshTvHlsJS)
}

func goonseshTvStreamLogo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(goonseshTvLogo)
}

func goonseshTvStreamIcon(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(goonseshTvIcon)
}

// goonseshTvStreamChannelList is what a TV app that asks for a channel list gets (an IPTV app:
// TiviMate, OTT Navigator, Kodi's IPTV client): GoonseshTV as its one channel, with its logo. The
// stream's own playlist is no such list: an app reading it as one finds its pieces as channels.
// The addresses are the ones the TV used to ask.
func goonseshTvStreamChannelList(w http.ResponseWriter, r *http.Request) {
	base := "http://" + r.Host
	if !goonseshTvHostName.MatchString(r.Host) {
		base = strings.TrimSuffix(goonseshTvStreamURL(goonsesh.Current()), goonseshTvStreamPath0)
	}
	w.Header().Set("Content-Type", "audio/x-mpegurl; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = fmt.Fprintf(w, "#EXTM3U\n#EXTINF:-1 tvg-id=\"goonseshtv\" tvg-name=\"GoonseshTV\" tvg-logo=\"%[1]s/tv/icon.png\" group-title=\"GoonseshTV\",GoonseshTV\n%[1]s/tv.m3u8\n", base)
}

// goonseshTvOnAir is what one piece of the stream shows, from its first segment on: the page knows
// the segment it plays (hls.js), so it names what is on its screen, not where the computer is (a
// player is some seconds behind it).
type goonseshTvOnAir struct {
	Seg       int    `json:"seg"`
	Channel   string `json:"channel"`
	ChannelID string `json:"channelId"`
	Number    int    `json:"number"`
	SceneID   int    `json:"sceneId,omitempty"`
	Title     string `json:"title,omitempty"` // none: black
	Start     int64  `json:"start,omitempty"` // the plan's, unix ms
	End       int64  `json:"end,omitempty"`
	NextTitle string `json:"nextTitle,omitempty"`
	NextStart int64  `json:"nextStart,omitempty"`
}

// goonseshTvStreamNow is what the page shows: its device's channel, and what the pieces its stream
// played lately have on. Asking does not keep the stream playing.
func goonseshTvStreamNow(w http.ResponseWriter, r *http.Request) {
	channels, err := goonseshTvLockedChannels()
	if err != nil {
		writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	device := goonseshTvRequestAddress(r)
	channel := goonseshTvChannelFor(channels, goonseshTvHouse.channelOf(device))
	onAir := []goonseshTvOnAir{}
	if live := goonseshTvHouse.playing(device); live != nil {
		onAir = live.onAirNow()
	}
	names := make([]map[string]string, 0, len(channels))
	for _, ch := range channels {
		names = append(names, map[string]string{"id": ch.ID, "name": ch.Name})
	}
	w.Header().Set("Cache-Control", "no-store")
	writeGoonseshJSON(w, http.StatusOK, map[string]any{
		"now": time.Now().UnixMilli(), "channel": channel.Name, "channelId": channel.ID,
		"number": goonseshTvChannelNumber(channels, channel.ID), "channels": names, "onAir": onAir,
	})
}

// goonseshTvStreamPick: POST /tv/channel {"channel": "<id>"}, the page's own remote (its arrows, a
// TV remote's channel keys): its own device's channel. The home network only, like the stream. JSON
// only: another site's page in a browser at home cannot send that without asking first (CORS), and
// it is not asked.
func goonseshTvStreamPick(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		writeGoonseshJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "json only"})
		return
	}
	var in struct {
		Channel string `json:"channel"`
	}
	if err := readGoonseshBody(r, &in); err != nil {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	goonseshTvPick(w, goonseshTvRequestAddress(r), in.Channel, false)
}

// goonseshTvStreamPlaylist answers a device's live playlist, its pieces at absolute paths. A
// device's first ask starts its stream and waits for its first pieces.
func goonseshTvStreamPlaylist(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		live, err := goonseshTvHouse.tuneIn(goonseshTvRequestAddress(r), func(ctx context.Context, live *goonseshTvStream) {
			goonseshTvPlay(ctx, repo, live)
		})
		if err != nil {
			http.Error(w, "GoonseshTV could not start.", http.StatusServiceUnavailable)
			return
		}
		// ?from=<piece>: the page's player tunes in at a new channel's first piece.
		from, _ := strconv.Atoi(r.URL.Query().Get("from"))
		list, tuned := "", false
		if from > 0 {
			list, tuned = live.waitFrom(r.Context(), from, goonseshTvSwitchWait)
		}
		if !tuned {
			list, err = live.waitForList(r.Context(), goonseshTvFirstSegments, goonseshTvFirstWait)
			if err != nil {
				http.Error(w, "GoonseshTV could not start.", http.StatusServiceUnavailable)
				return
			}
		}
		goonseshTvViewers.saw(r, -1, time.Now())
		discontinuities := live.cuts.sequence(list) // counted on the whole playlist, every time
		if tuned {
			var gone int
			list, gone = goonseshTvListFrom(list, from)
			discontinuities += gone
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Header().Set("Cache-Control", "no-cache, no-store")
		// A TV's Cast player is a page of its own (Google's): it reads the stream across origins.
		w.Header().Set("Access-Control-Allow-Origin", "*")
		_, _ = w.Write([]byte(goonseshTvAbsoluteList(list, goonseshTvStreamPath0+"/", discontinuities)))
	}
}

// goonseshTvAbsoluteList puts the pieces of a playlist at absolute paths, so the playlist reads the
// same at /tv and at /tv.m3u8. ffmpeg marks the very first piece as a new scene, after nothing:
// that mark goes (a stricter player stumbles on it), the marks between two scenes stay, and
// `discontinuities` is the number of them that already left the playlist (goonseshTvCuts).
func goonseshTvAbsoluteList(list string, prefix string, discontinuities int) string {
	lines := strings.Split(list, "\n")
	first := strings.Contains(list, "#EXT-X-MEDIA-SEQUENCE:0\n")
	out := make([]string, 0, len(lines)+1)
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "#EXT-X-DISCONTINUITY-SEQUENCE:") {
			continue
		}
		if strings.HasPrefix(line, "#EXT-X-MEDIA-SEQUENCE:") && discontinuities > 0 {
			out = append(out, raw, "#EXT-X-DISCONTINUITY-SEQUENCE:"+strconv.Itoa(discontinuities))
			continue
		}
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

// goonseshTvCuts counts the marks between scenes (#EXT-X-DISCONTINUITY) that left a stream's
// playlist. ffmpeg keeps no count of them, and a player needs it (#EXT-X-DISCONTINUITY-SEQUENCE)
// once the first one leaves, or it stops: "discontinuity sequence mismatch", hls.js in Chrome. The
// marks are counted as the playlist is read, every few seconds while a device watches: long before
// one leaves it (goonseshTvListSegments pieces of 2 s).
type goonseshTvCuts struct {
	mu   sync.Mutex
	seen []int // the first pieces of scenes still in the playlist, ascending
	gone int   // marks before the playlist's first piece
}

// sequence is the number of marks before the first piece of `list`, the playlist read now.
func (c *goonseshTvCuts) sequence(list string) int {
	first, cuts := goonseshTvListCuts(list)
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, seg := range cuts {
		at := sort.SearchInts(c.seen, seg)
		if at < len(c.seen) && c.seen[at] == seg {
			continue
		}
		c.seen = append(c.seen, 0)
		copy(c.seen[at+1:], c.seen[at:])
		c.seen[at] = seg
	}
	if first < 0 {
		return c.gone
	}
	n := sort.SearchInts(c.seen, first)
	c.gone += n
	c.seen = c.seen[n:]
	return c.gone
}

// goonseshTvListFrom is `list` from piece `from` on, for a device that tunes in there after a change
// of channel: what the old channel had left to play does not come first in its player. The marks
// between scenes that go with the pieces before it are counted: they add to the playlist's
// #EXT-X-DISCONTINUITY-SEQUENCE, like the ones that left it (goonseshTvCuts). `from` not past the
// list's first piece: the list as it is.
func goonseshTvListFrom(list string, from int) (string, int) {
	first, cuts := goonseshTvListCuts(list)
	if first < 0 || from <= first {
		return list, 0
	}
	gone := 0
	for _, seg := range cuts {
		if seg < from {
			gone++
		}
	}
	lines := strings.Split(list, "\n")
	out := make([]string, 0, len(lines))
	var tags []string // the tags of the piece to come
	seq := first
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		switch {
		case strings.HasPrefix(line, "#EXT-X-MEDIA-SEQUENCE:"):
			out = append(out, "#EXT-X-MEDIA-SEQUENCE:"+strconv.Itoa(from))
		case line == "" || goonseshTvListHeader(line):
			out = append(out, raw)
		case strings.HasPrefix(line, "#"):
			tags = append(tags, raw)
		default:
			if seq >= from {
				out = append(out, tags...)
				out = append(out, raw)
			}
			tags = nil
			seq++
		}
	}
	return strings.Join(out, "\n"), gone
}

// goonseshTvListHeader: a playlist's own tag, not one of a piece.
func goonseshTvListHeader(line string) bool {
	for _, tag := range []string{"#EXTM3U", "#EXT-X-VERSION:", "#EXT-X-TARGETDURATION:", "#EXT-X-DISCONTINUITY-SEQUENCE:",
		"#EXT-X-PLAYLIST-TYPE:", "#EXT-X-INDEPENDENT-SEGMENTS", "#EXT-X-ALLOW-CACHE:", "#EXT-X-ENDLIST"} {
		if strings.HasPrefix(line, tag) {
			return true
		}
	}
	return false
}

// goonseshTvListSpan is a playlist's first and last piece (-1, -1: none).
func goonseshTvListSpan(list string) (int, int) {
	first, _ := goonseshTvListCuts(list)
	if first < 0 {
		return -1, -1
	}
	n := 0
	for _, raw := range strings.Split(list, "\n") {
		if line := strings.TrimSpace(raw); line != "" && !strings.HasPrefix(line, "#") {
			n++
		}
	}
	return first, first + n - 1
}

// goonseshTvListCuts is a playlist's first piece (-1: none) and the pieces a mark stands before,
// the very first piece of the stream left out (its mark goes, goonseshTvAbsoluteList).
func goonseshTvListCuts(list string) (int, []int) {
	seq, first, mark := 0, -1, false
	var cuts []int
	for _, raw := range strings.Split(list, "\n") {
		line := strings.TrimSpace(raw)
		switch {
		case strings.HasPrefix(line, "#EXT-X-MEDIA-SEQUENCE:"):
			seq, _ = strconv.Atoi(strings.TrimPrefix(line, "#EXT-X-MEDIA-SEQUENCE:"))
		case line == "#EXT-X-DISCONTINUITY":
			mark = true
		case line != "" && !strings.HasPrefix(line, "#"):
			if first < 0 {
				first = seq
			} else {
				seq++
			}
			if mark && seq > 0 {
				cuts = append(cuts, seq)
			}
			mark = false
		}
	}
	return first, cuts
}

func goonseshTvStreamSegment(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "segment")
	if !goonseshTvSegmentName.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	live := goonseshTvHouse.asked(goonseshTvRequestAddress(r))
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
	if m := goonseshTvSegmentNumber.FindStringSubmatch(name); m != nil {
		seg, _ := strconv.Atoi(m[1])
		goonseshTvViewers.saw(r, seg, time.Now())
	}
	info, err := f.Stat()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "video/mp2t")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	http.ServeContent(w, r, name, info.ModTime(), f)
}

// The page on a device (/tv) and goonsesh's remote (volume and the
// rest set from goonsesh). The page asks /tv/remote and the answer waits for the next command, up to
// goonseshTvRemoteWait; each ask says how the page is. It tells /tv/report what its player does,
// which the app logs: a TV's own screen is all a member sees of it otherwise (a Samsung TV showed
// the page and no picture).

const (
	goonseshTvRemoteWait  = 15 * time.Second
	goonseshTvPageGone    = 45 * time.Second
	goonseshTvCommandKept = 20
	goonseshTvReportsMax  = 30 // a minute, a device
)

type goonseshTvCommand struct {
	Seq     int      `json:"seq"`
	Channel string   `json:"channel,omitempty"` // switched with goonsesh: the page shows it at once
	Volume  *float64 `json:"volume,omitempty"`
	Muted   *bool    `json:"muted,omitempty"`
	Reload  bool     `json:"reload,omitempty"`
}

// goonseshTvPageState is how a device's page is, as goonsesh's remote shows it.
type goonseshTvPageState struct {
	Volume  float64 `json:"volume"` // 0 to 1
	Muted   bool    `json:"muted"`
	Playing bool    `json:"playing"`
	Problem string  `json:"problem,omitempty"` // what its player said last, while it shows no picture
}

type goonseshTvPage struct {
	state    goonseshTvPageState
	seen     time.Time
	commands []goonseshTvCommand
	wake     chan struct{}
	reports  []time.Time
}

type goonseshTvPageBoard struct {
	mu    sync.Mutex
	seq   int
	pages map[string]*goonseshTvPage
}

var goonseshTvPages = &goonseshTvPageBoard{pages: map[string]*goonseshTvPage{}}

func (b *goonseshTvPageBoard) page(where string) *goonseshTvPage {
	p := b.pages[where]
	if p == nil {
		p = &goonseshTvPage{wake: make(chan struct{})}
		b.pages[where] = p
	}
	return p
}

// heard notes a device's page asking, and how it is.
func (b *goonseshTvPageBoard) heard(where string, volume float64, muted, playing bool, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p := b.page(where)
	p.state.Volume, p.state.Muted, p.state.Playing = volume, muted, playing
	if playing {
		p.state.Problem = ""
	}
	p.seen = now
}

// send hands a command to the page on `where`; false if no page there asks.
func (b *goonseshTvPageBoard) send(where string, c goonseshTvCommand, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	p := b.pages[where]
	if p == nil || now.Sub(p.seen) > goonseshTvPageGone {
		return false
	}
	b.seq++
	c.Seq = b.seq
	p.commands = append(p.commands, c)
	if len(p.commands) > goonseshTvCommandKept {
		p.commands = p.commands[len(p.commands)-goonseshTvCommandKept:]
	}
	close(p.wake)
	p.wake = make(chan struct{})
	return true
}

// wait is the commands for `where` after `after`, waiting up to `limit` for one; after < 0 (a page
// just opened) is none, at once: what was sent before it is not for it.
func (b *goonseshTvPageBoard) wait(ctx context.Context, where string, after int, limit time.Duration) (int, []goonseshTvCommand) {
	since := func() (int, []goonseshTvCommand, chan struct{}) {
		b.mu.Lock()
		defer b.mu.Unlock()
		p := b.page(where)
		out := []goonseshTvCommand{}
		if after >= 0 {
			for _, c := range p.commands {
				if c.Seq > after {
					out = append(out, c)
				}
			}
		}
		return b.seq, out, p.wake
	}
	seq, out, wake := since()
	if after < 0 || len(out) > 0 {
		return seq, out
	}
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-wake:
	case <-ctx.Done():
	case <-timer.C:
	}
	seq, out, _ = since()
	return seq, out
}

// told keeps what a page's player said; false past goonseshTvReportsMax a minute (a page that
// reloads again and again).
func (b *goonseshTvPageBoard) told(where, kind, detail string, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	p := b.page(where)
	kept := p.reports[:0]
	for _, at := range p.reports {
		if now.Sub(at) < time.Minute {
			kept = append(kept, at)
		}
	}
	p.reports = kept
	if len(p.reports) >= goonseshTvReportsMax {
		return false
	}
	p.reports = append(p.reports, now)
	switch kind {
	case "playing":
		p.state.Problem, p.state.Playing = "", true
	case "stuck", "hls.js", "video", "script", "switch":
		if !p.state.Playing || kind == "stuck" {
			p.state.Problem = goonseshTvClip(kind+": "+detail, 200)
		}
	}
	return true
}

// states is how each page that asked lately is, by address.
func (b *goonseshTvPageBoard) states(now time.Time) map[string]goonseshTvPageState {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := map[string]goonseshTvPageState{}
	for where, p := range b.pages {
		if now.Sub(p.seen) <= goonseshTvPageGone {
			out[where] = p.state
		}
	}
	return out
}

// goonseshTvClip keeps a device's words printable and short.
func goonseshTvClip(text string, max int) string {
	text = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, text)
	if runes := []rune(text); len(runes) > max {
		text = string(runes[:max])
	}
	return strings.TrimSpace(text)
}

func goonseshTvRequestAddress(r *http.Request) string {
	if ip, err := getRequestIPFromCtx(r.Context()); err == nil && ip != nil {
		return ip.String()
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

// goonseshTvStreamRemote: GET /tv/remote?after=<seq>&vol=<0..100>&muted=0|1&playing=0|1, the page
// asking for goonsesh's next command. A page that asks is a device to control: it counts as watching.
func goonseshTvStreamRemote(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	after, err := strconv.Atoi(q.Get("after"))
	if err != nil {
		after = -1
	}
	volume := 1.0
	if v, err := strconv.Atoi(q.Get("vol")); err == nil && v >= 0 && v <= 100 {
		volume = float64(v) / 100
	}
	now := time.Now()
	where := goonseshTvRequestAddress(r)
	goonseshTvPages.heard(where, volume, q.Get("muted") == "1", q.Get("playing") == "1", now)
	goonseshTvViewers.saw(r, -1, now)
	seq, commands := goonseshTvPages.wait(r.Context(), where, after, goonseshTvRemoteWait)
	w.Header().Set("Cache-Control", "no-store")
	writeGoonseshJSON(w, http.StatusOK, map[string]any{"seq": seq, "commands": commands})
}

// goonseshTvStreamReport: POST /tv/report {"kind", "detail"}, what a page's player does, into the
// app's log. JSON only, like /tv/channel: another site's page cannot send it unasked.
func goonseshTvStreamReport(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		writeGoonseshJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "json only"})
		return
	}
	var in struct {
		Kind   string `json:"kind"`
		Detail string `json:"detail"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in); err != nil {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	where := goonseshTvRequestAddress(r)
	kind, detail := goonseshTvClip(in.Kind, 20), goonseshTvClip(in.Detail, 600)
	if goonseshTvPages.told(where, kind, detail, time.Now()) {
		name, _ := goonseshTvDeviceName(r.UserAgent())
		logger.Infof("[goonsesh] GoonseshTV on %s (%s): %s %s", name, where, kind, detail)
		if kind == "start" {
			logger.Infof("[goonsesh] GoonseshTV on %s (%s): browser %s", name, where, goonseshTvClip(r.UserAgent(), 300))
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// goonseshTvStreamPreflight answers a player on another origin that asks first (a Cast player is a
// page of Google's; Chrome asks before it reads from the home network).
func goonseshTvStreamPreflight(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
	h.Set("Access-Control-Allow-Headers", "*")
	h.Set("Access-Control-Allow-Private-Network", "true")
	h.Set("Access-Control-Max-Age", "600")
	w.WriteHeader(http.StatusNoContent)
}

// Who is watching (the streaming sessions running right now, and what each TV is receiving): a
// device that asked for the playlist or a piece of it lately. A
// player asks every few seconds while it plays, so one that stopped asking is gone. One per address:
// a TV's player and its browser are one device. What it gets is what the piece it asked for last
// shows: a device a few seconds behind the others still has the scene before.

const goonseshTvWatchingFor = 20 * time.Second

type goonseshTvViewer struct {
	Name  string           `json:"name"`
	Where string           `json:"address"`
	Here  bool             `json:"here,omitempty"` // this computer itself
	Since int64            `json:"since"`          // unix ms
	OnAir *goonseshTvOnAir `json:"onAir,omitempty"`
	// Its channel (each device has its own).
	ChannelID string `json:"channelId,omitempty"`
	// The page on it (/tv): what goonsesh's remote can change there. None: a player of its own.
	Remote *goonseshTvPageState `json:"remote,omitempty"`

	rank int
	seg  int
	seen time.Time
}

type goonseshTvAudience struct {
	mu      sync.Mutex
	viewers map[string]*goonseshTvViewer
}

var goonseshTvViewers = &goonseshTvAudience{viewers: map[string]*goonseshTvViewer{}}

// saw notes a request of the stream; seg is the piece asked for, -1 for the playlist.
func (a *goonseshTvAudience) saw(r *http.Request, seg int, now time.Time) {
	where := goonseshTvRequestAddress(r)
	name, rank := goonseshTvDeviceName(r.UserAgent())
	a.mu.Lock()
	defer a.mu.Unlock()
	v := a.viewers[where]
	if v == nil || now.Sub(v.seen) > goonseshTvWatchingFor {
		v = &goonseshTvViewer{Where: where, Since: now.UnixMilli(), seg: -1, rank: -1}
		a.viewers[where] = v
	}
	if rank > v.rank {
		v.Name, v.rank = name, rank
	}
	if seg > v.seg {
		v.seg = seg
	}
	v.seen = now
}

// watching is who watches now, the longest first, each with what it gets of its stream's `onAirOf`.
func (a *goonseshTvAudience) watching(now time.Time, onAirOf func(where string) []goonseshTvOnAir) []goonseshTvViewer {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := []goonseshTvViewer{}
	for key, v := range a.viewers {
		if now.Sub(v.seen) > goonseshTvWatchingFor {
			delete(a.viewers, key)
			continue
		}
		seen := *v
		ip := net.ParseIP(v.Where)
		seen.Here = ip != nil && ip.IsLoopback()
		var onAir []goonseshTvOnAir
		if onAirOf != nil {
			onAir = onAirOf(v.Where)
		}
		for i := range onAir {
			if onAir[i].Seg <= v.seg || (v.seg < 0 && i == len(onAir)-1) {
				item := onAir[i]
				seen.OnAir = &item
			}
		}
		out = append(out, seen)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Since != out[j].Since {
			return out[i].Since < out[j].Since
		}
		return out[i].Where < out[j].Where
	})
	return out
}

// goonseshTvDeviceName names a device by what its player says it is, and how sure that is: a TV or a
// box (3), a player app (2), a browser or an Apple device's own player (1), nothing to go by (0).
func goonseshTvDeviceName(agent string) (string, int) {
	has := func(words ...string) bool {
		for _, word := range words {
			if strings.Contains(agent, word) {
				return true
			}
		}
		return false
	}
	switch {
	case has("CrKey"):
		return "Chromecast", 3
	case has("AppleTV", "Apple TV", "tvOS"):
		return "Apple TV", 3
	case has("Tizen"):
		return "Samsung TV", 3
	case has("Web0S", "webOS", "WebOS", "NetCast"):
		return "LG TV", 3
	case has("BRAVIA"):
		return "Sony TV", 3
	case has("Roku"):
		return "Roku", 3
	case has("Fire TV") || goonseshTvFireTv.MatchString(agent):
		return "Fire TV", 3
	case has("Android TV", "GoogleTV", "Google TV"):
		return "Android TV", 3
	case has("SMART-TV", "SmartTV", "HbbTV", "Smart TV"):
		return "TV", 3
	case has("TiviMate"):
		return "TiviMate", 2
	case has("Kodi"):
		return "Kodi", 2
	case has("VLC", "LibVLC"):
		return "VLC", 2
	case has("Lavf", "ffmpeg", "mpv"):
		return "A player", 2
	}
	device := ""
	switch {
	case has("iPhone"):
		device = "iPhone"
	case has("iPad"):
		device = "iPad"
	case has("Android"):
		device = "Android"
	case has("Macintosh", "Mac OS X", "macOS"):
		device = "Mac"
	case has("Windows"):
		device = "Windows"
	case has("CrOS"):
		device = "Chromebook"
	case has("Linux"):
		device = "Linux"
	}
	browser := ""
	switch {
	case has("Edg/"):
		browser = "Edge"
	case has("Firefox/"):
		browser = "Firefox"
	case has("OPR/"):
		browser = "Opera"
	case has("Chrome/"):
		browser = "Chrome"
	case has("Safari/"):
		browser = "Safari"
	}
	switch {
	case device == "":
		return "A device", 0
	case browser == "" || device == "iPhone" || device == "iPad":
		return device, 1
	}
	return browser + " on " + device, 1
}

// The streams playing now: one per device, each on its device's channel.

type goonseshTvStream struct {
	device   string // the address of the device it plays for
	house    *goonseshTvHouseBoard
	dir      string
	cancel   context.CancelFunc
	done     chan struct{}
	switched chan struct{} // its device's channel changed
	onAir    []goonseshTvOnAir
	cuts     goonseshTvCuts

	mu    sync.Mutex
	asked time.Time
}

// channelID is the channel the stream plays: its device's.
func (c *goonseshTvStream) channelID() string {
	if c.house == nil {
		return goonseshBoard.tvStreamChannelID()
	}
	return c.house.channelOf(c.device)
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

// onAirFrom notes what the stream shows from segment item.Seg on. A piece that wrote nothing (a
// scene that would not play) gives its place to the next.
func (c *goonseshTvStream) onAirFrom(item goonseshTvOnAir) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for n := len(c.onAir); n > 0 && c.onAir[n-1].Seg >= item.Seg; n = len(c.onAir) {
		c.onAir = c.onAir[:n-1]
	}
	c.onAir = append(c.onAir, item)
	if len(c.onAir) > goonseshTvOnAirKept {
		c.onAir = c.onAir[len(c.onAir)-goonseshTvOnAirKept:]
	}
}

func (c *goonseshTvStream) onAirNow() []goonseshTvOnAir {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]goonseshTvOnAir{}, c.onAir...)
}

// waitFrom waits for the playlist to hold piece `from` and the two after it, where a device tunes in
// after a change of channel. False where the playlist is past `from` (the list as it is serves),
// `from` is not about to come (a stream started afresh counts from 0 again), or it does not come in
// time.
func (c *goonseshTvStream) waitFrom(ctx context.Context, from int, limit time.Duration) (string, bool) {
	deadline := time.Now().Add(limit)
	for {
		raw, err := os.ReadFile(filepath.Join(c.dir, "live.m3u8"))
		if err != nil {
			return "", false
		}
		list := string(raw)
		first, last := goonseshTvListSpan(list)
		if first < 0 || from <= first || from > last+goonseshTvFirstSegments {
			return "", false
		}
		if last >= from+goonseshTvFirstSegments-1 {
			return list, true
		}
		select {
		case <-c.done:
			return "", false
		case <-ctx.Done():
			return "", false
		case <-time.After(250 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			return list, last >= from
		}
	}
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
	mu      sync.Mutex
	streams map[string]*goonseshTvStream // by device
	// Each device's channel while the app runs; one not in it starts on the one picked last.
	channels map[string]string
	dir      func() string // the folder the devices' streams are in, each in its own
}

var goonseshTvHouse = &goonseshTvHouseBoard{dir: func() string { return filepath.Join(goonseshTvDir(), "live") }}

// goonseshTvDeviceFolder is a device's address as a folder's name.
func goonseshTvDeviceFolder(device string) string {
	name := strings.Map(func(r rune) rune {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			return r
		}
		return '-'
	}, device)
	if strings.Trim(name, "-") == "" {
		return "device"
	}
	return name
}

// tuneIn is the device's stream playing, started by `play` if it is not.
func (b *goonseshTvHouseBoard) tuneIn(device string, play func(context.Context, *goonseshTvStream)) (*goonseshTvStream, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.streams == nil {
		b.streams = map[string]*goonseshTvStream{}
	}
	if live := b.streams[device]; live != nil {
		live.touch()
		return live, nil
	}
	dir := filepath.Join(b.dir(), goonseshTvDeviceFolder(device))
	_ = os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	live := &goonseshTvStream{device: device, house: b, dir: dir, cancel: cancel, done: make(chan struct{}), switched: make(chan struct{}, 1), asked: time.Now()}
	b.streams[device] = live
	go func() {
		defer func() {
			cancel()
			b.mu.Lock()
			if b.streams[device] == live {
				delete(b.streams, device)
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

// asked is the device's stream playing (nil if it is not), noted as watched.
func (b *goonseshTvHouseBoard) asked(device string) *goonseshTvStream {
	b.mu.Lock()
	defer b.mu.Unlock()
	live := b.streams[device]
	if live != nil {
		live.touch()
	}
	return live
}

// playing is the device's stream playing (nil if it is not), not noted as watched.
func (b *goonseshTvHouseBoard) playing(device string) *goonseshTvStream {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.streams[device]
}

func (b *goonseshTvHouseBoard) all() []*goonseshTvStream {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]*goonseshTvStream, 0, len(b.streams))
	for _, live := range b.streams {
		out = append(out, live)
	}
	return out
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

// stop ends every stream (the switch went off).
func (b *goonseshTvHouseBoard) stop() {
	for _, live := range b.all() {
		live.cancel()
	}
}

// channelOf is the device's channel: its own, else the one picked last.
func (b *goonseshTvHouseBoard) channelOf(device string) string {
	b.mu.Lock()
	id, ok := b.channels[device]
	b.mu.Unlock()
	if ok {
		return id
	}
	return goonseshBoard.tvStreamChannelID()
}

// setChannel puts channel `id` on the device; its stream, playing, switches to it. False: it was on.
func (b *goonseshTvHouseBoard) setChannel(device, id string) bool {
	changed := b.channelOf(device) != id
	b.mu.Lock()
	if b.channels == nil {
		b.channels = map[string]string{}
	}
	b.channels[device] = id
	b.mu.Unlock()
	if changed {
		b.switchChannel(device)
	}
	return changed
}

// switchChannel tells the device's stream playing that its channel changed.
func (b *goonseshTvHouseBoard) switchChannel(device string) {
	live := b.playing(device)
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
	// What the page shows while it plays: the channel, the plan's scene (from start to end, unix ms)
	// and what comes after it.
	channel    string
	channelID  string
	number     int
	title      string
	start, end int64
	nextTitle  string
	nextStart  int64
	// How its picture leaves (goonseshTvProbe): copied as it is, or encoded; its height.
	copyVideo bool
	height    int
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

// goonseshTvGapAfter is the time the timestamps leave after a piece, before the next one's.
func goonseshTvGapAfter(p goonseshTvPiece) time.Duration {
	if p.copyVideo {
		return goonseshTvCopyGap
	}
	return goonseshTvPieceGap
}

// goonseshTvSlotFrom is the plan's first scene from `at` on (nil: none until the day's end).
func goonseshTvSlotFrom(slots []goonseshTvSlot, at int64) *goonseshTvSlot {
	for i := range slots {
		if slots[i].Start >= at {
			return &slots[i]
		}
	}
	return nil
}

// goonseshTvPieceAt is what channel `want` has on at `at`, and that channel (the first where it is
// gone).
func goonseshTvPieceAt(ctx context.Context, repo models.Repository, at time.Time, broken map[int]bool, want string) (goonseshTvPiece, string, error) {
	var piece goonseshTvPiece
	var channel goonseshTvChannel
	err := txn.WithReadTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
		goonseshTvMu.Lock()
		goonseshTvSeedChannels(ctx, repo)
		// The day's plan is asked with every channel: one asked alone would drop the others from it.
		channels, err := goonseshTvChannels()
		var plan *goonseshTvPlan
		number := 1
		if err == nil {
			channel = goonseshTvChannelFor(channels, want)
			number = goonseshTvChannelNumber(channels, channel.ID)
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
		today := plan.Channels[channel.ID]
		slot, gapUntil := goonseshTvSlotAt(today, yesterday.Channels[channel.ID], plan.End, ms)
		if slot == nil || broken[slot.SceneID] {
			end := gapUntil
			if slot != nil {
				end = min(slot.End, ms+goonseshTvGapMax.Milliseconds())
			}
			piece = goonseshTvPiece{length: time.Duration(end-ms) * time.Millisecond, nextFrom: time.UnixMilli(end)}
			if next := goonseshTvSlotFrom(today, ms); next != nil {
				piece.nextTitle, piece.nextStart = next.Title, next.Start
			}
			piece.channel, piece.channelID, piece.number = channel.Name, channel.ID, number
			return nil
		}
		piece = goonseshTvPiece{
			sceneID: slot.SceneID, offset: time.Duration(ms-slot.Start) * time.Millisecond,
			length: time.Duration(slot.End-ms) * time.Millisecond, nextFrom: time.UnixMilli(slot.End),
			channel: channel.Name, channelID: channel.ID, number: number, title: slot.Title, start: slot.Start, end: slot.End,
		}
		if next := goonseshTvSlotFrom(today, slot.End); next != nil {
			piece.nextTitle, piece.nextStart = next.Title, next.Start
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
	return piece, channel.ID, err
}

// goonseshTvProbe decides how a scene's picture leaves: copied where a TV plays it as it is, else
// encoded. A copy can only start at a keyframe: the last one before the scene's place in the plan,
// so it starts a little earlier and is that much longer. A file that cannot be read stays as it was
// asked: ffmpeg fails on it, and it is marked as one that does not play.
func goonseshTvProbe(ctx context.Context, probe *ffmpeg.FFProbe, p goonseshTvPiece) goonseshTvPiece {
	p.height = goonseshTvBlackHeight
	if p.path == "" || probe == nil {
		return p
	}
	file, err := probe.NewVideoFile(p.path)
	if err != nil || file.VideoStream == nil {
		return p
	}
	p.audio = file.AudioCodec != ""
	if file.Height > 0 {
		p.height = file.Height
	}
	if !goonseshTvCopyable(file) {
		return p
	}
	if p.offset > 0 {
		keyframe, ok := goonseshTvKeyframeBefore(ctx, probe.Path(), p.path, file.StartTime, p.offset)
		if !ok {
			return p
		}
		p.length += p.offset - keyframe
		p.offset = keyframe
	}
	p.copyVideo = true
	return p
}

// goonseshTvCopyable: a picture a TV and a browser play as it is. H.264 in 8 bit 4:2:0, up to 4K,
// and not turned (a phone video's turn is a mark in its file the stream would lose).
func goonseshTvCopyable(file *ffmpeg.VideoFile) bool {
	s := file.VideoStream
	if file.VideoCodec != "h264" || file.Rotation != 0 || file.Width > 4096 || file.Height > 2304 {
		return false
	}
	if s.PixFmt != "yuv420p" && s.PixFmt != "yuvj420p" {
		return false
	}
	for _, unusual := range []string{"10", "4:2:2", "4:4:4"} {
		if strings.Contains(s.Profile, unusual) {
			return false
		}
	}
	return true
}

// goonseshTvKeyframeBefore is the picture's last keyframe at or before `at` (from the file's start),
// within goonseshTvKeyframeLookBack.
func goonseshTvKeyframeBefore(ctx context.Context, ffprobePath, path string, startTime float64, at time.Duration) (time.Duration, bool) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	from := max(0, (at-goonseshTvKeyframeLookBack).Seconds()) + startTime
	to := at.Seconds() + startTime + 0.5
	out, err := exec.CommandContext(ctx, ffprobePath, "-v", "error", "-select_streams", "V:0",
		"-show_entries", "packet=pts_time,flags", "-of", "csv=p=0",
		"-read_intervals", fmt.Sprintf("%.3f%%%.3f", from, to), path).Output()
	if err != nil {
		return 0, false
	}
	return goonseshTvLastKeyframe(string(out), startTime, at)
}

// goonseshTvLastKeyframe reads ffprobe's packets ("<pts_time>,<flags>", K for a keyframe) for the last
// keyframe at or before `at`. Rounded up to the millisecond: a seek to a hair before a keyframe would
// land on the one before it.
func goonseshTvLastKeyframe(packets string, startTime float64, at time.Duration) (time.Duration, bool) {
	limit := at.Seconds() + startTime + 0.0005
	best, found := 0.0, false
	for _, line := range strings.Split(packets, "\n") {
		pts, flags, ok := strings.Cut(strings.TrimSpace(line), ",")
		if !ok || !strings.HasPrefix(flags, "K") {
			continue
		}
		t, err := strconv.ParseFloat(pts, 64)
		if err != nil || t > limit || (found && t <= best) {
			continue
		}
		best, found = t, true
	}
	if !found {
		return 0, false
	}
	ms := max(0, math.Ceil((best-startTime)*1000))
	return time.Duration(ms) * time.Millisecond, true
}

// goonseshTvNextSegment is the number ffmpeg gives the next piece's first segment: one after the
// playlist's last (append_list goes on from it), 0 for the first.
func goonseshTvNextSegment(dir string) int {
	raw, err := os.ReadFile(filepath.Join(dir, "live.m3u8"))
	if err != nil {
		return 0
	}
	next := 0
	for _, m := range goonseshTvSegmentNumber.FindAllStringSubmatch(string(raw), -1) {
		if n, err := strconv.Atoi(m[1]); err == nil && n+1 > next {
			next = n + 1
		}
	}
	return next
}

// goonseshTvPlay runs a device's stream until it is stopped: piece after piece, along the plan of
// its channel. A change of channel ends the piece playing, and the new channel starts where its plan
// is now.
func goonseshTvPlay(ctx context.Context, repo models.Repository, live *goonseshTvStream) {
	// A Mac does not fall asleep under a TV (macOS's own caffeinate, ended with the stream).
	if runtime.GOOS == "darwin" {
		awake := exec.CommandContext(ctx, "/usr/bin/caffeinate", "-i")
		if awake.Start() == nil {
			go func() { _ = awake.Wait() }()
		}
	}
	// An ffmpeg of an app that ended without stopping it (a crash, a forced quit) would still write
	// here: it goes, once a run, and what it wrote with it.
	goonseshTvLeftovers.Do(func() {
		if goonseshTvKillLeftover() {
			_ = os.RemoveAll(live.dir)
			_ = os.MkdirAll(live.dir, 0o700)
		}
	})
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
		piece, channelID, err := goonseshTvPieceAt(ctx, repo, streamAt, broken, live.channelID())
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
		mgr := manager.GetInstance()
		ff := mgr.FFMpeg
		if ff == nil {
			logger.Warnf("[goonsesh] GoonseshTV: no ffmpeg")
			return
		}
		piece = goonseshTvProbe(ctx, mgr.FFProbe, piece)
		encoder, maxHeight := goonseshTvEncoding(ff.Path(), piece.height)
		args := goonseshTvPieceArgs(piece, live.dir, emitted, burst, after, encoder, maxHeight)
		onAir := goonseshTvOnAir{Seg: goonseshTvNextSegment(live.dir), Channel: piece.channel, ChannelID: piece.channelID,
			Number: piece.number, NextTitle: piece.nextTitle, NextStart: piece.nextStart}
		if piece.path != "" {
			onAir.SceneID, onAir.Title, onAir.Start, onAir.End = piece.sceneID, piece.title, piece.start, piece.end
		}
		live.onAirFrom(onAir)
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
			goonseshTvKeepPid(live.device, cmd.Process.Pid)
			err = cmd.Wait()
			goonseshTvKeepPid(live.device, 0)
		}
		close(finished)
		endPiece()
		if ctx.Err() != nil {
			return
		}
		if switched.Load() {
			// At most what ffmpeg could have read: the burst and the time since. The next channel's
			// timestamps start after it, a little later at worst.
			emitted += min(piece.length, time.Duration(burst)*time.Second+time.Since(started)) + goonseshTvGapAfter(piece)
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
		emitted += piece.length + goonseshTvGapAfter(piece)
		burst, after = goonseshTvLaterBurst, true
		goonseshTvCleanPieces(live.dir)
	}
}

// BeforeQuit ends what must not outlive the app, where the app ends without returning to main
// (a Mac: the app framework ends the process itself, main's deferred Shutdown never runs).
func BeforeQuit() {
	goonseshTvShutdown()
}

// goonseshTvShutdown stops the streams before the app goes: their ffmpeg would play on without it.
func goonseshTvShutdown() {
	streams := goonseshTvHouse.all()
	for _, live := range streams {
		live.cancel()
	}
	deadline := time.After(5 * time.Second)
	for _, live := range streams {
		select {
		case <-live.done:
		case <-deadline:
			return
		}
	}
}

// goonseshTvPidFile notes the ffmpeg writing a device's stream.
func goonseshTvPidFile(device string) string {
	return filepath.Join(goonseshTvDir(), "ffmpeg-"+goonseshTvDeviceFolder(device)+".pid")
}

// goonseshTvKeepPid notes the ffmpeg writing a device's stream (0: none), for goonseshTvKillLeftover.
func goonseshTvKeepPid(device string, pid int) {
	if pid == 0 {
		_ = os.Remove(goonseshTvPidFile(device))
		return
	}
	_ = os.WriteFile(goonseshTvPidFile(device), []byte(strconv.Itoa(pid)), 0o600)
}

var goonseshTvLeftovers sync.Once

// goonseshTvKillLeftover ends the ffmpegs a previous run of the app left writing streams, and says
// whether there was one. Only a process with a noted number that is still such an ffmpeg: its
// command names the streams' folder.
func goonseshTvKillLeftover() bool {
	notes, _ := filepath.Glob(filepath.Join(goonseshTvDir(), "ffmpeg*.pid"))
	killed := false
	for _, note := range notes {
		if goonseshTvKillNoted(note) {
			killed = true
		}
	}
	return killed
}

func goonseshTvKillNoted(note string) bool {
	raw, err := os.ReadFile(note)
	if err != nil {
		return false
	}
	_ = os.Remove(note)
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

// goonseshTvPieceArgs is the ffmpeg of one piece, added to the live playlist: the scene's picture
// copied or encoded (black where the plan has nothing), its sound as AAC stereo, silence where it
// has none.
func goonseshTvPieceArgs(p goonseshTvPiece, dir string, emitted time.Duration, burst int, after bool, encoder []string, maxHeight int) []string {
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
		args = append(args, "-f", "lavfi", "-i", fmt.Sprintf("color=c=black:s=%dx%d:r=30", goonseshTvBlackWidth, goonseshTvBlackHeight))
	}
	audio := "0:a:0"
	if p.path == "" || !p.audio {
		args = append(args, rate...)
		args = append(args, "-f", "lavfi", "-i", "anullsrc=r=48000:cl=stereo")
		audio = "1:a:0"
	}
	// V: the picture, not a cover a file carries as a second one.
	args = append(args, "-t", secs(p.length), "-map", "0:V:0", "-map", audio)
	if p.copyVideo {
		args = append(args, "-c:v", "copy")
	} else {
		filter := "format=yuv420p"
		if p.path != "" {
			filter = fmt.Sprintf("scale=-2:min(ih\\,%d),format=yuv420p", maxHeight)
		}
		args = append(args, "-vf", filter)
		args = append(args, encoder...)
		args = append(args, "-g", "60", "-force_key_frames", fmt.Sprintf("expr:gte(t,n_forced*%d)", goonseshTvSegmentSeconds))
	}
	args = append(args,
		"-c:a", "aac", "-b:a", "192k", "-ac", "2", "-ar", "48000",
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
	goonseshTvToolboxOnce sync.Once
	goonseshTvToolbox     bool
)

// goonseshTvEncoding is how a picture that cannot be copied is encoded, and the height it is made
// at most: the Mac's own H.264 encoder (VideoToolbox) where it works, which leaves the processor
// nearly idle, up to 4K; else x264 up to 1080p, which any computer encodes as fast as it plays. The
// bitrate goes with the height.
func goonseshTvEncoding(ffmpegPath string, height int) ([]string, int) {
	goonseshTvToolboxOnce.Do(func() {
		if runtime.GOOS != "darwin" {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		probe := exec.CommandContext(ctx, ffmpegPath, "-hide_banner", "-loglevel", "error", "-nostdin",
			"-f", "lavfi", "-i", "color=c=black:s=1280x720:r=30", "-t", "0.5", "-c:v", "h264_videotoolbox", "-f", "null", "-")
		goonseshTvToolbox = probe.Run() == nil
	})
	maxHeight := 1080
	if goonseshTvToolbox {
		maxHeight = 2160
	}
	if height <= 0 {
		height = goonseshTvBlackHeight
	}
	height = min(height, maxHeight)
	mbps := 6
	switch {
	case height > 1440:
		mbps = 24
	case height > 1080:
		mbps = 16
	case height > 720:
		mbps = 10
	}
	limits := []string{"-maxrate", fmt.Sprintf("%dM", mbps*3/2), "-bufsize", fmt.Sprintf("%dM", mbps*2), "-profile:v", "high"}
	if goonseshTvToolbox {
		return append([]string{"-c:v", "h264_videotoolbox", "-b:v", fmt.Sprintf("%dM", mbps), "-allow_sw", "1"}, limits...), maxHeight
	}
	return append(append([]string{"-c:v", "libx264", "-preset", "veryfast", "-crf", "20"}, limits...), "-sc_threshold", "0"), maxHeight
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
