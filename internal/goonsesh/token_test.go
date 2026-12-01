package goonsesh

import (
	"errors"
	"testing"
	"time"
)

// Copied verbatim from the goonsesh repo's functions/tests/test_homeserver.py. If these fail, the
// two sides disagree on the token format and every paired server would refuse every member.
const (
	vectorKey       = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8" // bytes 0..31
	vectorNow       = 1700000000
	vectorToken     = "eyJleHAiOjE3MDAwMDM2MDAsInNpZCI6InNydl90ZXN0IiwidWlkIjoidWlkX3Rlc3QiLCJ2IjoxfQ.sy9RWsnRG2I4_tphJzh4PDCavLc27fvvxHxel47jO5c"
	vectorHeartbeat = "ZqU2OAZp-P6nxRMXgVx49pZsTq57mVhFWSflknLMmB8"
	// goonsesh's tests/test_homeserver.py VECTOR_DISCONNECT: same key, server and time.
	vectorDisconnect = "a_Brib47uv7FaSgHLHUdG2IuRoRDwityo8mdRhUo6Kw"
	// A video's footage fingerprint, the bytes "GSFP-test" of scene 42.
	vectorFingerprint = "knW5i-Me3seAvszOcAmZiWYnk-fhI3AV3hisAaoX2ZQ"
)

func TestSessionTokenMatchesTheSharedVector(t *testing.T) {
	claims, err := VerifySessionToken(vectorKey, vectorToken, time.Unix(vectorNow+3599, 0))
	if err != nil {
		t.Fatalf("valid token refused: %v", err)
	}
	want := SessionClaims{Expires: vectorNow + 3600, ServerID: "srv_test", UID: "uid_test", Version: 1}
	if *claims != want {
		t.Fatalf("claims = %+v, want %+v", *claims, want)
	}
}

func TestSessionTokenExpires(t *testing.T) {
	_, err := VerifySessionToken(vectorKey, vectorToken, time.Unix(vectorNow+3600, 0))
	if !errors.Is(err, ErrExpiredToken) {
		t.Fatalf("err = %v, want ErrExpiredToken", err)
	}
}

func TestSessionTokenRefusesTamperingAndOtherKeys(t *testing.T) {
	now := time.Unix(vectorNow, 0)
	otherKey := "BwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwc"
	if _, err := VerifySessionToken(otherKey, vectorToken, now); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("other key: err = %v", err)
	}
	// {"exp":9999999999,"sid":"srv_test","uid":"someone_else","v":1} with the real signature
	forged := "eyJleHAiOjk5OTk5OTk5OTksInNpZCI6InNydl90ZXN0IiwidWlkIjoic29tZW9uZV9lbHNlIiwidiI6MX0.sy9RWsnRG2I4_tphJzh4PDCavLc27fvvxHxel47jO5c"
	if _, err := VerifySessionToken(vectorKey, forged, now); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("forged payload: err = %v", err)
	}
	for _, junk := range []string{"", ".", "abc", "abc.", ".abc"} {
		if _, err := VerifySessionToken(vectorKey, junk, now); err == nil {
			t.Fatalf("junk %q accepted", junk)
		}
	}
}

// The same vector as goonsesh's tests/test_homeserver.py (VECTOR_LINKS).
func TestLinksSignatureMatchesTheSharedVector(t *testing.T) {
	payload := `{"links":[{"sceneId":42,"urls":["https://studio.example/scenes/x"]}]}`
	got, err := LinksSignature(vectorKey, "srv_test", vectorNow, payload)
	if want := "awQiZUevtEkpRvgAanu2sk1MpT3Z-GXPQvY51yzjsM4"; err != nil || got != want {
		t.Fatalf("got %q (%v), want %q", got, err, want)
	}
}

func TestFingerprintSignatureMatchesTheSharedVector(t *testing.T) {
	got, err := FingerprintSignature(vectorKey, "srv_test", vectorNow, 42, []byte("GSFP-test"))
	if err != nil || got != vectorFingerprint {
		t.Fatalf("got %q (%v), want %q", got, err, vectorFingerprint)
	}
}

func TestHeartbeatSignatureMatchesTheSharedVector(t *testing.T) {
	got, err := HeartbeatSignature(vectorKey, "srv_test", vectorNow)
	if err != nil || got != vectorHeartbeat {
		t.Fatalf("got %q (%v), want %q", got, err, vectorHeartbeat)
	}
}

func TestDisconnectSignatureMatchesTheSharedVector(t *testing.T) {
	got, err := DisconnectSignature(vectorKey, "srv_test", vectorNow)
	if err != nil || got != vectorDisconnect {
		t.Fatalf("got %q (%v), want %q", got, err, vectorDisconnect)
	}
	if heartbeat, _ := HeartbeatSignature(vectorKey, "srv_test", vectorNow); heartbeat == got {
		t.Fatal("a heartbeat's signature must not be a disconnect's")
	}
}
