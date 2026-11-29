package goonsesh

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// How a plan asks ffmpeg: software skips what nothing refers to; a card decodes, picks the two
// pictures a second itself, and only those are fetched before they are scaled.
func TestDecodePlanArguments(t *testing.T) {
	software := decodePlan{ffmpeg: "/opt/x/ffmpeg"}
	if got := strings.Join(software.before(), " "); !strings.Contains(got, "-skip_frame noref") || !strings.HasPrefix(got, "-threads ") {
		t.Errorf("software: %q", got)
	}
	if got := software.filters(256, 144); strings.Contains(got, "hwdownload") || !strings.HasSuffix(got, "scale=w=256:h=144:flags=bilinear,format=gray") {
		t.Errorf("software filters: %q", got)
	}
	card := decodePlan{ffmpeg: "/usr/bin/ffmpeg", hardware: "cuda"}
	if got := strings.Join(card.before(), " "); got != "-hwaccel cuda -hwaccel_output_format cuda" {
		t.Errorf("cuda: %q", got)
	}
	filters := card.filters(256, 144)
	pick, fetch, scale := strings.Index(filters, "select="), strings.Index(filters, "hwdownload"), strings.Index(filters, "scale=")
	if pick != 0 || fetch < pick || scale < fetch {
		t.Errorf("a card must pick before it fetches, and fetch before the scaling: %q", filters)
	}
	if software.String() != "software" || card.String() != "cuda (bin/ffmpeg)" {
		t.Errorf("names: %q, %q", software.String(), card.String())
	}
}

// A card that never works is given up after a few videos; one that worked once is kept through a
// video it cannot decode; software is always there, last.
func TestDecodeChooserRemembers(t *testing.T) {
	card, software := decodePlan{ffmpeg: "ffmpeg", hardware: "cuda"}, decodePlan{ffmpeg: "ffmpeg"}
	chooser := &decodeChooser{listed: "ffmpeg", plans: []decodePlan{card, software},
		worked: map[decodePlan]bool{}, failed: map[decodePlan]int{}}
	order := func() []decodePlan { return chooser.order(t.Context(), "ffmpeg", false) }
	if got := order(); len(got) != 2 || got[0] != card || got[1] != software {
		t.Fatalf("order = %v", got)
	}
	for i := 0; i < fpPlanGivenUp; i++ {
		chooser.note(card, false)
	}
	if got := order(); len(got) != 1 || got[0] != software {
		t.Fatalf("a card that never worked is still tried: %v", got)
	}
	if chooser.Using() != "" {
		t.Errorf("nothing worked yet, using %q", chooser.Using())
	}

	chooser = &decodeChooser{listed: "ffmpeg", plans: []decodePlan{card, software},
		worked: map[decodePlan]bool{}, failed: map[decodePlan]int{}}
	chooser.note(card, true)
	for i := 0; i < fpPlanGivenUp+2; i++ {
		chooser.note(card, false)
	}
	if got := order(); len(got) != 2 || got[0] != card {
		t.Fatalf("a card that worked was dropped over videos it cannot decode: %v", got)
	}
	if chooser.Using() != "cuda (./ffmpeg)" {
		t.Errorf("using %q", chooser.Using())
	}
}

// The app puts its own folder first on PATH, so the first ffmpeg there is the one it shipped. The
// computer's — the one that knows the graphics card — is the next one that is not the server's own,
// also when the first entry is only a link to it.
func TestSystemFfmpegIsNotTheServersOwn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("executable bits and links")
	}
	root := t.TempDir()
	put := func(dir string) string {
		full := filepath.Join(root, dir)
		if err := os.MkdirAll(full, 0o755); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(full, "ffmpeg")
		if err := os.WriteFile(file, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return file
	}
	own := put("app")
	system := put("usr-bin")
	linked := filepath.Join(root, "linked")
	if err := os.MkdirAll(linked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(own, filepath.Join(linked, "ffmpeg")); err != nil {
		t.Fatal(err)
	}
	notRunnable := filepath.Join(root, "notes")
	if err := os.MkdirAll(notRunnable, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(notRunnable, "ffmpeg"), []byte("a text file"), 0o644); err != nil {
		t.Fatal(err)
	}
	join := func(dirs ...string) string { return strings.Join(dirs, string(os.PathListSeparator)) }

	path := join(filepath.Dir(own), linked, notRunnable, filepath.Join(root, "missing"), "", "relative", filepath.Dir(system))
	if got := systemFfmpeg(own, path); got != system {
		t.Errorf("as the app starts it: got %q, want %q", got, system)
	}
	if got := systemFfmpeg(own, join(filepath.Dir(own), linked)); got != "" {
		t.Errorf("only the server's own on PATH: got %q", got)
	}
	if got := systemFfmpeg(system, join(filepath.Dir(system))); got != "" {
		t.Errorf("the server uses the computer's ffmpeg already: got %q", got)
	}
}

// The processor's lane never asks the card, whatever the card has done so far: the card is busy
// with the other lane's video.
func TestTheProcessorsLaneLeavesTheCardAlone(t *testing.T) {
	card, software := decodePlan{ffmpeg: "ffmpeg", hardware: "cuda"}, decodePlan{ffmpeg: "ffmpeg"}
	chooser := &decodeChooser{listed: "ffmpeg", plans: []decodePlan{card, software},
		worked: map[decodePlan]bool{card: true}, failed: map[decodePlan]int{}}
	if got := chooser.order(t.Context(), "ffmpeg", true); len(got) != 1 || got[0] != software {
		t.Errorf("the processor's lane: %v", got)
	}
	if got := chooser.order(t.Context(), "ffmpeg", false); len(got) != 2 || got[0] != card {
		t.Errorf("the card's lane: %v", got)
	}
}
