package goonsesh

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math/bits"
	"strconv"
	"time"
)

// Which of the library's photos are posted on goonsesh (2026-12-09, goonsesh's photoposted.py).
// goonsesh keeps the hashes of its PUBLIC photo posts in a short list — the hash Stash keeps of
// every image (goimagehash's PerceptionHash), which goonsesh makes of what is posted — and this
// computer compares its own photos with it. goonsesh never learns the library's hashes: only the
// photos found are reported, each with its gallery's names, which goonsesh offers on the post.

// PostedNearBits: two hashes this many bits apart or fewer are the same picture (goonsesh's
// photohash.NEAR_BITS; its answer says the number too).
const PostedNearBits = 8

// PayloadSignature signs an ask that carries a JSON payload, for one purpose ("postedphotos",
// "photomatches"), over the SHA-256 of the payload text (goonsesh's homeserver.payload_signature):
// a signature of one purpose does not stand in for another's.
func PayloadSignature(signingKey, purpose, serverID string, ts int64, payload string) (string, error) {
	key, err := decodeKey(signingKey)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256([]byte(payload))
	return sign(key, fmt.Sprintf("%s.%s.%d.%x", purpose, serverID, ts, digest)), nil
}

// PostedShard is one piece of the list: its revision, and entries "<16 hex><post id><photo index>".
type PostedShard struct {
	Rev     int      `json:"rev"`
	Entries []string `json:"entries"`
}

// PostedList is goonsesh's answer: the shards that changed since the revisions asked with, and the
// ids of all there are (one this computer has that is not among them is gone).
type PostedList struct {
	Status string                 `json:"status"`
	Near   int                    `json:"near"`
	Shards map[string]PostedShard `json:"shards"`
	IDs    []string               `json:"ids"`
}

// PostedPhotos asks for the shards of the list whose revision is not the one known.
func (a *Agent) PostedPhotos(ctx context.Context, known map[string]int) (*PostedList, error) {
	var out PostedList
	if err := a.signedCall(ctx, "home_server_posted_photos", "postedphotos", map[string]any{"known": known}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PhotoMatch is one of the library's photos that a public post shows, with its gallery's names.
type PhotoMatch struct {
	Hash   string              `json:"hash"`
	PostID string              `json:"postId"`
	Index  int                 `json:"index"`
	Names  map[string][]string `json:"names,omitempty"` // "performer", "studio"
}

// SendPhotoMatches reports found photos (goonsesh's home_server_put_photo_matches). The status is
// "ok", or "off" / "unpaired".
func (a *Agent) SendPhotoMatches(ctx context.Context, matches []PhotoMatch) (string, error) {
	var out struct {
		Status string `json:"status"`
	}
	if err := a.signedCall(ctx, "home_server_put_photo_matches", "photomatches", map[string]any{"matches": matches}, &out); err != nil {
		return "", err
	}
	return out.Status, nil
}

// signedCall sends `body` as a signed payload for `purpose`. Unpaired: status "unpaired" in `out`.
func (a *Agent) signedCall(ctx context.Context, name, purpose string, body any, out any) error {
	a.mu.RLock()
	state := a.state
	a.mu.RUnlock()
	if state == nil {
		return json.Unmarshal([]byte(`{"status":"unpaired"}`), out)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	payload, ts := string(raw), time.Now().Unix()
	sig, err := PayloadSignature(state.SigningKey, purpose, state.ServerID, ts, payload)
	if err != nil {
		return err
	}
	return a.call(ctx, name, map[string]any{"serverId": state.ServerID, "payload": payload, "ts": ts, "sig": sig}, out)
}

// PostedEntry is one posted photo.
type PostedEntry struct {
	Hash   uint64
	PostID string
	Index  int
}

// ParsePostedEntry reads "<16 hex><post id><photo index>".
func ParsePostedEntry(text string) (PostedEntry, bool) {
	if len(text) < 18 {
		return PostedEntry{}, false
	}
	last := text[len(text)-1]
	if last < '0' || last > '9' {
		return PostedEntry{}, false
	}
	value, err := strconv.ParseUint(text[:16], 16, 64)
	if err != nil {
		return PostedEntry{}, false
	}
	return PostedEntry{Hash: value, PostID: text[16 : len(text)-1], Index: int(last - '0')}, true
}

// PostedMatcher finds which posted photo a hash is, as goonsesh's photoposted.Matcher does: the 64
// bits in near+1 pieces, two hashes near enough agree on one piece at least, so only the entries
// sharing a piece are compared.
type PostedMatcher struct {
	near    int
	entries []PostedEntry
	pieces  []postedPiece
	byPiece map[[2]uint64][]int
}

type postedPiece struct {
	shift uint
	mask  uint64
}

func NewPostedMatcher(entries []PostedEntry, near int) *PostedMatcher {
	if near <= 0 {
		near = PostedNearBits
	}
	count := near + 1
	m := &PostedMatcher{near: near, entries: entries, byPiece: map[[2]uint64][]int{}}
	var sizes []int
	for piece := 0; piece < count; piece++ {
		size := 64 / count
		if piece < 64%count {
			size++
		}
		sizes = append(sizes, size)
	}
	for piece := range sizes {
		shift := 0
		for _, size := range sizes[piece+1:] {
			shift += size
		}
		m.pieces = append(m.pieces, postedPiece{shift: uint(shift), mask: (uint64(1) << uint(sizes[piece])) - 1})
	}
	for position, entry := range entries {
		for piece, p := range m.pieces {
			key := [2]uint64{uint64(piece), (entry.Hash >> p.shift) & p.mask}
			m.byPiece[key] = append(m.byPiece[key], position)
		}
	}
	return m
}

func (m *PostedMatcher) Len() int { return len(m.entries) }

// Find is the closest posted photo to a hash, near enough; ok false when there is none.
func (m *PostedMatcher) Find(value uint64) (PostedEntry, int, bool) {
	best, bestBits, found := PostedEntry{}, 65, false
	seen := map[int]bool{}
	for piece, p := range m.pieces {
		for _, position := range m.byPiece[[2]uint64{uint64(piece), (value >> p.shift) & p.mask}] {
			if seen[position] {
				continue
			}
			seen[position] = true
			entry := m.entries[position]
			distance := bits.OnesCount64(value ^ entry.Hash)
			if distance <= m.near && (distance < bestBits || (distance == bestBits && entry.PostID < best.PostID)) {
				best, bestBits, found = entry, distance, true
			}
		}
	}
	return best, bestBits, found
}
