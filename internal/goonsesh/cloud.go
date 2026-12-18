package goonsesh

import (
	"crypto/hmac"
	"errors"
	"time"
)

// CloudTicket binds an export to this pairing. Session holders cannot choose
// arbitrary URLs for the computer to fetch, or forge a completed import.
type CloudTicket struct {
	TS      int64  `json:"ts"`
	Payload string `json:"payload"`
	Sig     string `json:"sig"`
}

func (a *Agent) CloudSignature(purpose, serverID, payload string, ts int64) (CloudTicket, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.state == nil || a.state.ServerID != serverID {
		return CloudTicket{}, errors.New("pairing changed")
	}
	sig, err := PayloadSignature(a.state.SigningKey, purpose, serverID, ts, payload)
	return CloudTicket{TS: ts, Payload: payload, Sig: sig}, err
}

func (a *Agent) ValidCloudTicket(serverID string, ticket CloudTicket) bool {
	now := time.Now().Unix()
	if ticket.TS < now-300 || ticket.TS > now+60 {
		return false
	}
	expected, err := a.CloudSignature("cloudtransfer", serverID, ticket.Payload, ticket.TS)
	return err == nil && hmac.Equal([]byte(expected.Sig), []byte(ticket.Sig))
}
