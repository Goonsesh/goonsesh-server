package goonsesh

import (
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// How a metadata file's names land in the library: as the file writes them. Nothing is matched
// against goonsesh's names: the library is the member's own and may hold any name; what goonsesh
// makes of one is decided when a clip of it is posted, like any upload.

var slugRest = regexp.MustCompile(`[^a-z0-9]+`)

// Slug is a name's key: accents stripped, lower case, every run of anything else one hyphen.
// "Lisa  Änn!" → "lisa-ann".
func Slug(name string) string {
	var ascii strings.Builder
	for _, r := range norm.NFKD.String(name) {
		if r < unicode.MaxASCII {
			ascii.WriteRune(r)
		}
	}
	return strings.Trim(slugRest.ReplaceAllString(strings.ToLower(ascii.String()), "-"), "-")
}

// PackedName lets "julesjordan" (a site's name for itself) find the library's "Jules Jordan".
func PackedName(name string) string {
	return strings.ReplaceAll(Slug(name), "-", "")
}

// DisplayName: a name written all in lower case ("natural tits") gets capitals, any other is kept.
func DisplayName(name string) string {
	name = strings.Join(strings.Fields(name), " ")
	if name != strings.ToLower(name) {
		return name
	}
	words := strings.Fields(name)
	for i, word := range words {
		runes := []rune(word)
		runes[0] = unicode.ToUpper(runes[0])
		words[i] = string(runes)
	}
	return strings.Join(words, " ")
}

// DataDir is where the server keeps its own files (beside the pairing).
func (a *Agent) DataDir() string {
	return filepath.Dir(a.opts.StatePath)
}
