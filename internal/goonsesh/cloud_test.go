package goonsesh

import (
	"testing"
	"time"
)

func TestCloudTransferIsBoundToComputerAndPurpose(t *testing.T) {
	a := &Agent{state: &State{SigningKey: vectorKey, ServerID: "pc"}}
	ticket, err := a.CloudSignature("cloudtransfer", "pc", "payload", time.Now().Unix())
	if err != nil || !a.ValidCloudTicket("pc", ticket) || a.ValidCloudTicket("other", ticket) {
		t.Fatal("computer binding")
	}
	ticket.Payload += "changed"
	if a.ValidCloudTicket("pc", ticket) {
		t.Fatal("modified job accepted")
	}
	receipt, _ := a.CloudSignature("cloudsaved", "pc", "payload", time.Now().Unix())
	if a.ValidCloudTicket("pc", receipt) {
		t.Fatal("receipt accepted as job")
	}
	old, _ := a.CloudSignature("cloudtransfer", "pc", "payload", time.Now().Unix()-3600)
	if a.ValidCloudTicket("pc", old) {
		t.Fatal("expired job accepted")
	}
}
