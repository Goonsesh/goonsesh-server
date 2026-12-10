package goonsesh

import (
	"context"
	"errors"
	"testing"
)

func TestNamedReach(t *testing.T) {
	names := []string{"http://192.168.0.2:9977", "https://192-168-0-2.abc.goonsesh.net:9977", "https://127-0-0-1.abc.goonsesh.net:9977"}
	answers := func(table map[string][]string) func(context.Context, string) ([]string, error) {
		return func(_ context.Context, host string) ([]string, error) {
			if found, ok := table[host]; ok {
				return found, nil
			}
			return nil, errors.New("no such host")
		}
	}
	if got := checkNamedReach(context.Background(), names, answers(map[string][]string{"192-168-0-2.abc.goonsesh.net": {"192.168.0.2"}})); got != "ok" {
		t.Fatalf("a name answered with its address: %q", got)
	}
	// A router refusing answers into the home network: nothing, or an answer that is not the address.
	if got := checkNamedReach(context.Background(), names, answers(map[string][]string{"127-0-0-1.abc.goonsesh.net": {"0.0.0.0"}})); got != "blocked" {
		t.Fatalf("refused: %q", got)
	}
	if got := checkNamedReach(context.Background(), names[:1], answers(nil)); got != "" {
		t.Fatalf("no names, nothing to say: %q", got)
	}
}
