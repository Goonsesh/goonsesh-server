// Goonsesh's Windows screen saver (Goonsesh.scr, 2026-12-01).
//
// Goonsesh Server keeps a folder of ready-made JPEG photos for it and registers this program as the
// member's screen saver; this program only shows them: shuffled, one every everySeconds, each
// monitor covered completely. The folder is the one the .scr runs from
// (%APPDATA%\Goonsesh Server\screensaver):
//
//	photos\*.jpg     sized for the main screen, written as temp file + rename, may change any time
//	settings.json    {"everySeconds": 60, "version": 1, "order": "shuffle" | "sequence"}
//
// This file is the platform-free part (arguments, folder, listing, shuffle, settings, decoding), so
// it is tested on any machine; the Win32 windows live in *_windows.go.
package main

import (
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/disintegration/imaging"
)

const (
	defaultEvery = 8 * time.Second
	minEvery     = 3 * time.Second
	maxEvery     = 3600 * time.Second

	// What a screen shows while the folder has no photos (member facing: no dashes).
	emptyText = "No photos yet. Open Goonsesh Server to choose them."
	// The "Settings" button in Windows' screen saver dialog (member facing: no dashes).
	configText  = "The photos and how often they change are chosen in Goonsesh Server."
	configTitle = "Goonsesh"

	// dirEnv points the saver at another folder (tests, trying it out).
	dirEnv = "GOONSESH_SAVER_DIR"

	// moveSlop is how far (in pixels) the mouse may drift before the saver ends.
	moveSlop = 8
)

// Mode is what Windows asked the screen saver to do.
type Mode int

const (
	// ModeConfig shows the "chosen in Goonsesh Server" message (/c, /c:<hwnd>, no argument).
	ModeConfig Mode = iota
	// ModeSaver runs full screen on every monitor (/s).
	ModeSaver
	// ModePreview draws into the little monitor of the screen saver dialog (/p <hwnd>).
	ModePreview
	// ModeNone does nothing (/a, or /p without a window).
	ModeNone
)

// Args is the parsed command line.
type Args struct {
	Mode Mode
	// HWND is the parent window for /p and the owner for /c (0 when none was given).
	HWND uintptr
}

// ParseArgs reads the standard screen saver arguments (without the program name): /s, /p <hwnd>,
// /p:<hwnd>, /c, /c:<hwnd>, case-insensitive, "-" accepted for "/". Anything else is the dialog.
func ParseArgs(args []string) Args {
	if len(args) == 0 {
		return Args{Mode: ModeConfig}
	}
	a := strings.TrimSpace(args[0])
	if len(a) < 2 || (a[0] != '/' && a[0] != '-') {
		return Args{Mode: ModeConfig}
	}
	flag := strings.ToLower(a[1:2])
	rest := strings.TrimLeft(a[2:], ": =")
	if rest == "" && len(args) > 1 {
		rest = strings.TrimSpace(args[1])
	}
	hwnd := parseHWND(rest)

	switch flag {
	case "s":
		return Args{Mode: ModeSaver}
	case "p", "l":
		if hwnd == 0 {
			return Args{Mode: ModeNone}
		}
		return Args{Mode: ModePreview, HWND: hwnd}
	case "c":
		return Args{Mode: ModeConfig, HWND: hwnd}
	case "a":
		// The Windows 9x password dialog; nothing to do.
		return Args{Mode: ModeNone}
	}
	return Args{Mode: ModeConfig}
}

func parseHWND(s string) uintptr {
	if s == "" {
		return 0
	}
	if u, err := strconv.ParseUint(s, 10, 64); err == nil {
		return uintptr(u)
	}
	if i, err := strconv.ParseInt(s, 10, 64); err == nil {
		return uintptr(i)
	}
	return 0
}

// ResolveDir picks the folder: the override (GOONSESH_SAVER_DIR) if set, else the program's own
// folder when it holds photos\ or settings.json, else <configDir>\Goonsesh Server\screensaver.
func ResolveDir(override, exeDir, configDir string) string {
	if override != "" {
		return override
	}
	if exeDir != "" {
		if isDir(filepath.Join(exeDir, "photos")) || isFile(filepath.Join(exeDir, "settings.json")) {
			return exeDir
		}
	}
	if configDir != "" {
		return filepath.Join(configDir, "Goonsesh Server", "screensaver")
	}
	return exeDir
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

func isFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

// ListPhotos returns the full paths of photos\*.jpg / *.jpeg in dir, skipping hidden names (the
// server's temp files start with ".") and everything else. A missing folder is no photos.
func ListPhotos(dir string) []string {
	entries, err := os.ReadDir(filepath.Join(dir, "photos"))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") || e.IsDir() {
			continue
		}
		switch strings.ToLower(filepath.Ext(name)) {
		case ".jpg", ".jpeg":
			out = append(out, filepath.Join(dir, "photos", name))
		}
	}
	return out
}

// ReadSettings returns how long each photo stays: settings.json's everySeconds, 8 when the file or
// the field is missing or unreadable, clamped to 3 to 3600 seconds.
func ReadSettings(dir string) time.Duration {
	b, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		return defaultEvery
	}
	var s struct {
		EverySeconds *float64 `json:"everySeconds"`
	}
	if err := json.Unmarshal(b, &s); err != nil || s.EverySeconds == nil {
		return defaultEvery
	}
	d := time.Duration(*s.EverySeconds * float64(time.Second))
	return min(max(d, minEvery), maxEvery)
}

// ReadSequence: settings.json asks for the photos by file name, oldest first (galleries in order:
// the server names them by the time they came and adds the next ones at the saver's pace).
func ReadSequence(dir string) bool {
	b, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		return false
	}
	var s struct {
		Order string `json:"order"`
	}
	return json.Unmarshal(b, &s) == nil && s.Order == "sequence"
}

// NextInSequence is the first path whose file name comes after last's, the first of all at the end.
func NextInSequence(paths []string, last string) string {
	if len(paths) == 0 {
		return ""
	}
	sorted := append([]string(nil), paths...)
	sort.Slice(sorted, func(i, j int) bool { return filepath.Base(sorted[i]) < filepath.Base(sorted[j]) })
	if last != "" {
		for _, p := range sorted {
			if filepath.Base(p) > last {
				return p
			}
		}
	}
	return sorted[0]
}

// Bag shuffles: every photo once per round in random order, then a new round. Photos that appear
// mid-round join it, photos that vanished are never returned.
type Bag struct {
	rnd  *rand.Rand
	seen map[string]bool
}

// NewBag makes a bag with its own random source.
func NewBag(seed int64) *Bag {
	return &Bag{rnd: rand.New(rand.NewSource(seed)), seen: map[string]bool{}}
}

// Next picks from paths (the folder as listed right now). It prefers photos not shown this round
// and not in avoid (what the screens show at the moment); when the round is over it starts a new
// one. "" only when paths is empty.
func (b *Bag) Next(paths []string, avoid map[string]bool) string {
	if len(paths) == 0 {
		return ""
	}
	pick := func(ok func(string) bool) string {
		var c []string
		for _, p := range paths {
			if ok(p) {
				c = append(c, p)
			}
		}
		if len(c) == 0 {
			return ""
		}
		return c[b.rnd.Intn(len(c))]
	}
	p := pick(func(p string) bool { return !b.seen[p] && !avoid[p] })
	if p == "" {
		// The round is over (or only on-screen photos are left in it): a new round.
		b.seen = map[string]bool{}
		p = pick(func(p string) bool { return !avoid[p] })
	}
	if p == "" {
		// Fewer photos than screens: repeat one.
		p = pick(func(string) bool { return true })
	}
	b.seen[p] = true
	return p
}

// Picker hands photos to the screens: one shared bag (so monitors show different photos) and what
// each screen shows now. Safe to use from the loader goroutines.
type Picker struct {
	mu    sync.Mutex
	bag   *Bag
	shown map[int]string
	// In sequence: the file name handed out last (every screen takes the next one).
	Sequence bool
	last     string
}

// NewPicker makes a picker with a time-seeded bag.
func NewPicker(seed int64) *Picker {
	return &Picker{bag: NewBag(seed), shown: map[int]string{}}
}

// Pick chooses the next photo from paths, avoiding what any screen shows now (the asking screen's
// own photo included, so it changes).
func (p *Picker) Pick(paths []string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.Sequence {
		next := NextInSequence(paths, p.last)
		if next != "" {
			p.last = filepath.Base(next)
		}
		return next
	}
	avoid := make(map[string]bool, len(p.shown))
	for _, s := range p.shown {
		avoid[s] = true
	}
	return p.bag.Next(paths, avoid)
}

// SetSequence switches the picker to file-name order (settings.json, read at every change).
func (p *Picker) SetSequence(on bool) {
	p.mu.Lock()
	p.Sequence = on
	p.mu.Unlock()
}

// Shown records what screen shows now ("" for nothing).
func (p *Picker) Shown(screen int, path string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if path == "" {
		delete(p.shown, screen)
		return
	}
	p.shown[screen] = path
}

// Frame is a photo ready to blit: 32-bit BGRA pixels, top-down rows, no padding.
type Frame struct {
	Pix  []byte
	W, H int
	Path string
}

// LoadFrame decodes the JPEG at path and covers w×h with it (aspect fill, centred crop).
func LoadFrame(path string, w, h int) (*Frame, error) {
	if w <= 0 || h <= 0 {
		return nil, errors.New("no size")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	img, err := jpeg.Decode(f)
	_ = f.Close()
	if err != nil {
		return nil, err
	}
	filled := imaging.Fill(img, w, h, imaging.Center, imaging.Lanczos)
	return &Frame{Pix: ToBGRA(filled), W: w, H: h, Path: path}, nil
}

// ToBGRA turns an NRGBA image into the pixel order of a 32-bit Windows DIB (B, G, R, opaque),
// reusing the image's buffer when its rows are packed.
func ToBGRA(img *image.NRGBA) []byte {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	pix := img.Pix
	if img.Stride != 4*w || len(pix) != 4*w*h {
		packed := make([]byte, 4*w*h)
		for y := 0; y < h; y++ {
			off := img.PixOffset(b.Min.X, b.Min.Y+y)
			copy(packed[4*w*y:4*w*(y+1)], img.Pix[off:off+4*w])
		}
		pix = packed
	}
	for i := 0; i+3 < len(pix); i += 4 {
		pix[i], pix[i+2], pix[i+3] = pix[i+2], pix[i], 255
	}
	return pix
}

// MovedFar reports whether the mouse went more than moveSlop pixels from where it started.
func MovedFar(x0, y0, x, y int32) bool {
	dx, dy := x-x0, y-y0
	return dx > moveSlop || dx < -moveSlop || dy > moveSlop || dy < -moveSlop
}
