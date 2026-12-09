package goonsesh

import (
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// The same vector as goonsesh's tests/test_homeserver.py (VECTOR_POSTED).
func TestPayloadSignatureMatchesTheSharedVector(t *testing.T) {
	got, err := PayloadSignature(vectorKey, "postedphotos", "srv_test", vectorNow, `{"known":{"s07":3}}`)
	if want := "NK978-WQWM5tVnyn8F1MsDE7d-c_wVBm3pnORvi537U"; err != nil || got != want {
		t.Fatalf("got %q (%v), want %q", got, err, want)
	}
	other, _ := PayloadSignature(vectorKey, "photomatches", "srv_test", vectorNow, `{"known":{"s07":3}}`)
	if other == got {
		t.Fatal("another purpose signs the same")
	}
}

func TestAPostedEntrySaysHashPostAndPhoto(t *testing.T) {
	entry, ok := ParsePostedEntry("deadbeef00112233AbC123xyz3")
	if !ok || entry.Hash != 0xDEADBEEF00112233 || entry.PostID != "AbC123xyz" || entry.Index != 3 {
		t.Fatalf("%+v %v", entry, ok)
	}
	for _, junk := range []string{"", "short", "zzzzzzzzzzzzzzzzpost1", "deadbeef00112233postX"} {
		if _, ok := ParsePostedEntry(junk); ok {
			t.Fatalf("%q read as an entry", junk)
		}
	}
}

func TestACopyIsFoundUpToNearBitsAndNotBeyond(t *testing.T) {
	rng := rand.New(rand.NewSource(4))
	var entries []PostedEntry
	for n := 0; n < 3000; n++ {
		entries = append(entries, PostedEntry{Hash: rng.Uint64(), PostID: "post" + strconv.Itoa(n), Index: n % 4})
	}
	m := NewPostedMatcher(entries, PostedNearBits)
	flip := func(value uint64, count int) uint64 {
		for _, bit := range rng.Perm(64)[:count] {
			value ^= 1 << uint(bit)
		}
		return value
	}
	for n := 0; n < 3000; n += 37 {
		for _, count := range []int{0, 1, 4, PostedNearBits} {
			found, distance, ok := m.Find(flip(entries[n].Hash, count))
			if !ok || found.PostID != entries[n].PostID || distance != count {
				t.Fatalf("entry %d with %d bits off: %+v %d %v", n, count, found, distance, ok)
			}
		}
	}
	for i := 0; i < 500; i++ {
		if _, _, ok := m.Find(rng.Uint64()); ok {
			t.Fatal("a random photo was taken for a posted one")
		}
	}
}

func TestSharesFingerprintsIsThisComputersSwitch(t *testing.T) {
	a := &Agent{}
	a.opts.StatePath = filepath.Join(t.TempDir(), "goonsesh.json")
	if a.SharesFingerprints() {
		t.Error("not paired: off")
	}
	a.state = &State{ServerID: "srv_test"}
	a.fingerprints = true
	if !a.SharesFingerprints() {
		t.Error("never chosen here: goonsesh's record (on)")
	}
	a.fingerprints = false
	if a.SharesFingerprints() {
		t.Error("never chosen here: goonsesh's record (off)")
	}
	if err := os.WriteFile(a.shareTagsPath(), []byte("on\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !a.SharesFingerprints() {
		t.Error("switched on here: on, whatever goonsesh's record or account says")
	}
	if !a.FingerprintsOffered() {
		t.Error("the switch is shown on every paired computer")
	}
	a.fpRefused = true
	if a.SharesFingerprints() {
		t.Error("goonsesh refused a hash: none until the next heartbeat")
	}
	a.fpRefused = false
	if err := os.WriteFile(a.shareTagsPath(), []byte("off\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a.fingerprints = true
	if a.SharesFingerprints() {
		t.Error("switched off here: off")
	}
}
