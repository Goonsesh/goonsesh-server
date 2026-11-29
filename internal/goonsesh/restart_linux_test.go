//go:build linux

package goonsesh

import "testing"

func TestAProcessesParentIsReadPastItsName(t *testing.T) {
	for stat, want := range map[string]int{
		"4242 (ffmpeg) S 4000 4242 4000 0 -1": 4000,
		"77 (Web Content) S 12 77":            12,
		"78 (odd) name (x)) R 9 78":           9,
		"nothing":                             -1,
		"5 (cut)":                             -1,
	} {
		if got := parentOf(stat); got != want {
			t.Errorf("parentOf(%q) = %d, want %d", stat, got, want)
		}
	}
}
