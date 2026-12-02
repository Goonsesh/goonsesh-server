// Package goonsesh connects this server to a member's goonsesh.com account.
//
// goonsesh.com is the UI; this server keeps the library. The library — files, names, the database —
// never leaves the machine: goonsesh.com only learns that the server exists and where the member's
// browser can reach it, and the browser then talks to this server directly, carrying a short-lived
// token goonsesh.com signed with the key this server received when it was paired.
package goonsesh

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Session tokens and heartbeat signatures are a contract with goonsesh.com (functions/homeserver.py
// in the goonsesh repo). token_test.go carries the same fixed vectors as that repo's
// tests/test_homeserver.py — change both or neither.

const tokenVersion = 1

var (
	ErrInvalidToken = errors.New("invalid session token")
	ErrExpiredToken = errors.New("expired session token")
	errInvalidKey   = errors.New("invalid signing key")
)

// SessionClaims is what a session token says: which member, for which server, until when — and, for
// one that is not the member's own browser's, what it is for (TokenUsePeer).
type SessionClaims struct {
	Expires  int64  `json:"exp"`
	ServerID string `json:"sid"`
	UID      string `json:"uid"`
	Version  int    `json:"v"`
	Use      string `json:"use,omitempty"`
}

// TokenUsePeer marks the token another of the member's computers holds (goonsesh's
// homeserver.PEER_TOKEN_USE): photos for its screen, nothing that edits, deletes or plays.
const TokenUsePeer = "peer"

func decodeKey(signingKey string) ([]byte, error) {
	key, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(signingKey, "="))
	if err != nil || len(key) < 32 {
		return nil, errInvalidKey
	}
	return key, nil
}

func sign(key []byte, message string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(message))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// VerifySessionToken checks the signature against the base64 TEXT of the payload (so nothing is
// re-serialised) and then the expiry. It does not check WHO — the caller compares the claims with
// the paired server id and owner.
func VerifySessionToken(signingKey, token string, now time.Time) (*SessionClaims, error) {
	body, signature, ok := strings.Cut(token, ".")
	if !ok || body == "" || signature == "" {
		return nil, ErrInvalidToken
	}
	key, err := decodeKey(signingKey)
	if err != nil {
		return nil, err
	}
	if !hmac.Equal([]byte(sign(key, body)), []byte(signature)) {
		return nil, ErrInvalidToken
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return nil, ErrInvalidToken
	}
	var claims SessionClaims
	if err := json.Unmarshal(raw, &claims); err != nil || claims.Version != tokenVersion {
		return nil, ErrInvalidToken
	}
	if claims.Expires <= now.Unix() {
		return nil, ErrExpiredToken
	}
	return &claims, nil
}

// HeartbeatSignature proves to goonsesh.com that a heartbeat comes from the paired server.
func HeartbeatSignature(signingKey, serverID string, ts int64) (string, error) {
	key, err := decodeKey(signingKey)
	if err != nil {
		return "", err
	}
	return sign(key, fmt.Sprintf("heartbeat.%s.%d", serverID, ts)), nil
}

// DisconnectSignature signs a server's request to leave its member's account (Agent.Disconnect;
// goonsesh's homeserver.disconnect_signature), over its own text: no heartbeat's signature can stand in.
func DisconnectSignature(signingKey, serverID string, ts int64) (string, error) {
	key, err := decodeKey(signingKey)
	if err != nil {
		return "", err
	}
	return sign(key, fmt.Sprintf("disconnect.%s.%d", serverID, ts)), nil
}

// LinksSignature signs a report of videos' source links (Agent.SendLinks) over the SHA-256 of the
// payload text as it is sent (goonsesh's homeserver.links_signature): neither a heartbeat's nor a
// fingerprint's signature can stand in for it.
func LinksSignature(signingKey, serverID string, ts int64, payload string) (string, error) {
	key, err := decodeKey(signingKey)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256([]byte(payload))
	return sign(key, fmt.Sprintf("links.%s.%d.%x", serverID, ts, digest)), nil
}

// FingerprintSignature signs one video's footage fingerprint (fingerprint.go) over the SHA-256 of
// what is sent, so a heartbeat's signature cannot stand in for it (goonsesh's
// homeserver.fingerprint_signature).
func FingerprintSignature(signingKey, serverID string, ts int64, sceneID int, upload []byte) (string, error) {
	key, err := decodeKey(signingKey)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(upload)
	return sign(key, fmt.Sprintf("fingerprint.%s.%d.%d.%x", serverID, ts, sceneID, digest)), nil
}
