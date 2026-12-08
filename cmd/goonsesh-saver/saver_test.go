package main

import (
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseArgs(t *testing.T) {
	cases := []struct {
		args []string
		want Args
	}{
		{nil, Args{Mode: ModeConfig}},
		{[]string{"/s"}, Args{Mode: ModeSaver}},
		{[]string{"/S"}, Args{Mode: ModeSaver}},
		{[]string{"-s"}, Args{Mode: ModeSaver}},
		{[]string{"/p", "1234"}, Args{Mode: ModePreview, HWND: 1234}},
		{[]string{"/P:1234"}, Args{Mode: ModePreview, HWND: 1234}},
		{[]string{"/p1234"}, Args{Mode: ModePreview, HWND: 1234}},
		{[]string{"/p"}, Args{Mode: ModeNone}},
		{[]string{"/p", "abc"}, Args{Mode: ModeNone}},
		{[]string{"/c"}, Args{Mode: ModeConfig}},
		{[]string{"/c:5678"}, Args{Mode: ModeConfig, HWND: 5678}},
		{[]string{"/C", "5678"}, Args{Mode: ModeConfig, HWND: 5678}},
		{[]string{"/a"}, Args{Mode: ModeNone}},
		{[]string{"/x"}, Args{Mode: ModeConfig}},
		{[]string{"hello"}, Args{Mode: ModeConfig}},
		{[]string{"/"}, Args{Mode: ModeConfig}},
	}
	for _, c := range cases {
		if got := ParseArgs(c.args); got != c.want {
			t.Errorf("ParseArgs(%q) = %+v, want %+v", c.args, got, c.want)
		}
	}
}

func TestResolveDir(t *testing.T) {
	root := t.TempDir()
	cfg := filepath.Join(root, "cfg")
	fallback := filepath.Join(cfg, "Goonsesh Server", "screensaver")

	empty := filepath.Join(root, "empty")
	withPhotos := filepath.Join(root, "withphotos")
	withSettings := filepath.Join(root, "withsettings")
	must(t, os.MkdirAll(empty, 0o755))
	must(t, os.MkdirAll(filepath.Join(withPhotos, "photos"), 0o755))
	must(t, os.MkdirAll(withSettings, 0o755))
	must(t, os.WriteFile(filepath.Join(withSettings, "settings.json"), []byte("{}"), 0o644))

	if got := ResolveDir("/override", withPhotos, cfg); got != "/override" {
		t.Errorf("override: %q", got)
	}
	if got := ResolveDir("", withPhotos, cfg); got != withPhotos {
		t.Errorf("photos dir: %q", got)
	}
	if got := ResolveDir("", withSettings, cfg); got != withSettings {
		t.Errorf("settings dir: %q", got)
	}
	if got := ResolveDir("", empty, cfg); got != fallback {
		t.Errorf("fallback: %q, want %q", got, fallback)
	}
	if got := ResolveDir("", empty, ""); got != empty {
		t.Errorf("no config dir: %q", got)
	}
}

func TestListPhotos(t *testing.T) {
	dir := t.TempDir()
	if got := ListPhotos(dir); len(got) != 0 {
		t.Fatalf("missing folder: %v", got)
	}
	photos := filepath.Join(dir, "photos")
	must(t, os.MkdirAll(filepath.Join(photos, "sub.jpg"), 0o755))
	for _, n := range []string{"a.jpg", "B.JPEG", "c.Jpg", ".tmp123.jpg", "d.png", "e.jpg.tmp", "f"} {
		must(t, os.WriteFile(filepath.Join(photos, n), []byte("x"), 0o644))
	}
	got := ListPhotos(dir)
	var names []string
	for _, p := range got {
		names = append(names, filepath.Base(p))
		if filepath.Dir(p) != photos {
			t.Errorf("not a full path: %q", p)
		}
	}
	if strings.Join(names, ",") != "B.JPEG,a.jpg,c.Jpg" {
		t.Errorf("ListPhotos = %v", names)
	}
}

func TestReadSettings(t *testing.T) {
	cases := []struct {
		body string // "" = no file
		want time.Duration
	}{
		{"", 8 * time.Second},
		{`{"everySeconds": 10, "version": 1}`, 10 * time.Second},
		{`{"everySeconds": 1}`, 3 * time.Second},
		{`{"everySeconds": 0}`, 3 * time.Second},
		{`{"everySeconds": -3}`, 3 * time.Second},
		{`{"everySeconds": 99999}`, 3600 * time.Second},
		{`{"everySeconds": 7.5}`, 7500 * time.Millisecond},
		{`{"version": 1}`, 8 * time.Second},
		{`{"everySeconds": "ten"}`, 8 * time.Second},
		{`not json`, 8 * time.Second},
	}
	for _, c := range cases {
		dir := t.TempDir()
		if c.body != "" {
			must(t, os.WriteFile(filepath.Join(dir, "settings.json"), []byte(c.body), 0o644))
		}
		if got := ReadSettings(dir); got != c.want {
			t.Errorf("ReadSettings(%q) = %v, want %v", c.body, got, c.want)
		}
	}
}

func TestBagShowsEveryPhotoOncePerRound(t *testing.T) {
	paths := []string{"a", "b", "c", "d", "e"}
	b := NewBag(1)
	for round := 0; round < 20; round++ {
		seen := map[string]bool{}
		for range paths {
			p := b.Next(paths, nil)
			if seen[p] {
				t.Fatalf("round %d: %q twice", round, p)
			}
			seen[p] = true
		}
		if len(seen) != len(paths) {
			t.Fatalf("round %d: %v", round, seen)
		}
	}
}

func TestBagFollowsTheFolder(t *testing.T) {
	b := NewBag(2)
	if got := b.Next(nil, nil); got != "" {
		t.Fatalf("empty: %q", got)
	}
	paths := []string{"a", "b", "c", "d"}
	first := b.Next(paths, nil)

	// One vanishes and one arrives mid-round: the gone one never comes, the new one does.
	gone := "c"
	if first == gone {
		gone = "d"
	}
	now := []string{"new"}
	for _, p := range paths {
		if p != gone {
			now = append(now, p)
		}
	}
	got := map[string]bool{first: true}
	for i := 0; i < 40; i++ {
		p := b.Next(now, nil)
		if p == gone {
			t.Fatalf("vanished photo %q returned", gone)
		}
		got[p] = true
	}
	if !got["new"] {
		t.Fatalf("new photo never shown: %v", got)
	}
}

func TestBagAvoidsWhatIsOnScreen(t *testing.T) {
	b := NewBag(3)
	paths := []string{"a", "b"}
	for i := 0; i < 50; i++ {
		on := b.Next(paths, nil)
		if got := b.Next(paths, map[string]bool{on: true}); got == on {
			t.Fatalf("picked %q, which is on screen", on)
		}
	}
	// One photo, two screens: both show it.
	if got := b.Next([]string{"a"}, map[string]bool{"a": true}); got != "a" {
		t.Fatalf("single photo: %q", got)
	}
}

func TestPickerKeepsScreensApart(t *testing.T) {
	p := NewPicker(4)
	paths := []string{"a", "b", "c"}
	for i := 0; i < 100; i++ {
		screen := i % 2
		got := p.Pick(paths)
		p.mu.Lock()
		other := p.shown[1-screen]
		mine := p.shown[screen]
		p.mu.Unlock()
		if got == other || got == mine {
			t.Fatalf("step %d: screen %d got %q (other %q, own %q)", i, screen, got, other, mine)
		}
		p.Shown(screen, got)
	}
	p.Shown(0, "")
	if _, ok := p.shown[0]; ok {
		t.Fatal("Shown(\"\") kept the entry")
	}
}

func TestLoadFrameFillsAndCrops(t *testing.T) {
	// 64×32: left half red, right half blue. Filled to 16×16 the centre square remains: red left,
	// blue right; nothing is letterboxed.
	img := image.NewRGBA(image.Rect(0, 0, 64, 32))
	for y := 0; y < 32; y++ {
		for x := 0; x < 64; x++ {
			c := color.RGBA{255, 0, 0, 255}
			if x >= 32 {
				c = color.RGBA{0, 0, 255, 255}
			}
			img.Set(x, y, c)
		}
	}
	path := filepath.Join(t.TempDir(), "p.jpg")
	f, err := os.Create(path)
	must(t, err)
	must(t, jpeg.Encode(f, img, &jpeg.Options{Quality: 95}))
	must(t, f.Close())

	fr, err := LoadFrame(path, 16, 16)
	must(t, err)
	if fr.W != 16 || fr.H != 16 || len(fr.Pix) != 16*16*4 || fr.Path != path {
		t.Fatalf("frame %dx%d, %d bytes, %q", fr.W, fr.H, len(fr.Pix), fr.Path)
	}
	px := func(x, y int) []byte { i := 4 * (16*y + x); return fr.Pix[i : i+4] }
	near := func(got []byte, b, g, r byte) bool {
		d := func(a, b byte) int {
			if a > b {
				return int(a - b)
			}
			return int(b - a)
		}
		return d(got[0], b) < 40 && d(got[1], g) < 40 && d(got[2], r) < 40 && got[3] == 255
	}
	if !near(px(2, 8), 0, 0, 255) {
		t.Errorf("left should be red in BGRA, got %v", px(2, 8))
	}
	if !near(px(13, 8), 255, 0, 0) {
		t.Errorf("right should be blue in BGRA, got %v", px(13, 8))
	}
	if !near(px(2, 0), 0, 0, 255) || !near(px(13, 15), 255, 0, 0) {
		t.Errorf("edges not covered: %v %v", px(2, 0), px(13, 15))
	}

	if _, err := LoadFrame(filepath.Join(t.TempDir(), "gone.jpg"), 16, 16); err == nil {
		t.Error("missing file loaded")
	}
	bad := filepath.Join(t.TempDir(), "bad.jpg")
	must(t, os.WriteFile(bad, []byte("not a jpeg"), 0o644))
	if _, err := LoadFrame(bad, 16, 16); err == nil {
		t.Error("broken file loaded")
	}
	if _, err := LoadFrame(path, 0, 16); err == nil {
		t.Error("zero size loaded")
	}
}

func TestToBGRAPacksSubImages(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	for i := range img.Pix {
		img.Pix[i] = byte(i)
	}
	sub := img.SubImage(image.Rect(1, 1, 3, 3)).(*image.NRGBA)
	got := ToBGRA(sub)
	if len(got) != 2*2*4 {
		t.Fatalf("len %d", len(got))
	}
	// Pixel (1,1) of the parent starts at byte 20: R=20 G=21 B=22.
	if got[0] != 22 || got[1] != 21 || got[2] != 20 || got[3] != 255 {
		t.Errorf("first pixel %v", got[:4])
	}
}

func TestMovedFar(t *testing.T) {
	if MovedFar(100, 100, 108, 92) {
		t.Error("8 px is not far")
	}
	if !MovedFar(100, 100, 109, 100) || !MovedFar(100, 100, 100, 91) {
		t.Error("9 px is far")
	}
}

// House rule: member facing text has no dashes of any kind.
func TestCopyHasNoDashes(t *testing.T) {
	for _, s := range []string{emptyText, configText, configTitle} {
		if strings.ContainsAny(s, "-‐‑‒–—―−") {
			t.Errorf("dash in %q", s)
		}
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestSequenceGoesByFileNameAndStartsOverAtTheEnd(t *testing.T) {
	paths := []string{"/p/photo-3-c.jpg", "/p/photo-1-a.jpg", "/p/photo-2-b.jpg"}
	if got := NextInSequence(paths, ""); got != "/p/photo-1-a.jpg" {
		t.Fatalf("first: %s", got)
	}
	if got := NextInSequence(paths, "photo-1-a.jpg"); got != "/p/photo-2-b.jpg" {
		t.Fatalf("next: %s", got)
	}
	// The one shown last is gone already (the server took it away): the next after its name.
	if got := NextInSequence(paths[:1], "photo-2-b.jpg"); got != "/p/photo-3-c.jpg" {
		t.Fatalf("after a gone one: %s", got)
	}
	if got := NextInSequence(paths, "photo-3-c.jpg"); got != "/p/photo-1-a.jpg" {
		t.Fatalf("start over: %s", got)
	}
}
