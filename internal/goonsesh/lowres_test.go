package goonsesh

import (
	"slices"
	"testing"
)

// Only a video bigger than the copy gets one; a portrait video counts by its width.
func TestWhichVideosGetASmallerCopy(t *testing.T) {
	for _, test := range []struct {
		width, height int
		want          bool
	}{
		{1920, 1080, true},
		{3840, 2160, true},
		{1080, 1920, true},
		{1280, 720, false},
		{720, 1280, false},
		{854, 480, false},
		{0, 0, false},
	} {
		if got := LowResWanted(test.width, test.height); got != test.want {
			t.Errorf("%dx%d: %v", test.width, test.height, got)
		}
	}
}

// The copy is 720 on its shorter side, whichever way the video stands.
func TestTheCopysSize(t *testing.T) {
	if args := LowResArgs("in.mkv", "out.mp4", 3840, 2160); !slices.Contains(args, "scale=-2:720") || args[len(args)-1] != "out.mp4" {
		t.Errorf("landscape: %v", args)
	}
	if args := LowResArgs("in.mkv", "out.mp4", 1080, 1920); !slices.Contains(args, "scale=720:-2") {
		t.Errorf("portrait: %v", args)
	}
}
