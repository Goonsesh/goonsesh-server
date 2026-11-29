package goonsesh

import (
	"testing"
)

func TestSlug(t *testing.T) {
	for _, pair := range [][2]string{
		{"Lisa  Änn!", "lisa-ann"},
		{"Cassie Lenoir’s", "cassie-lenoirs"},
		{"Big Tits", "big-tits"},
		{"3 way", "3-way"},
		{"  Jules Jordan Video ", "jules-jordan-video"},
		{"Ébène & Ñoño", "ebene-nono"},
		{"---", ""},
	} {
		if got := Slug(pair[0]); got != pair[1] {
			t.Errorf("Slug(%q) = %q, want %q", pair[0], got, pair[1])
		}
	}
}

func TestPackedAndDisplayName(t *testing.T) {
	if PackedName("julesjordan") != PackedName("Jules Jordan") {
		t.Error("a site's name should find its studio")
	}
	for _, pair := range [][2]string{
		{"natural tits", "Natural Tits"},
		{"  big   tits ", "Big Tits"},
		{"POV", "POV"},
		{"McKenzie Lee", "McKenzie Lee"},
		{"4k", "4k"},
	} {
		if got := DisplayName(pair[0]); got != pair[1] {
			t.Errorf("DisplayName(%q) = %q, want %q", pair[0], got, pair[1])
		}
	}
}
