//go:build darwin

package desktop

import (
	"testing"
)

// A title or a text with quotes is an argument of the script, not a part of it.
func TestANotificationsWordsAreArguments(t *testing.T) {
	cmd := notificationCommand(`Task "Finished"`, `scan of "x" done`)
	args := cmd.Args
	if len(args) < 2 || args[len(args)-2] != `Task "Finished"` || args[len(args)-1] != `scan of "x" done` {
		t.Fatalf("the words are not passed as arguments: %q", args)
	}
	for _, arg := range args[1 : len(args)-2] {
		if arg == `Task "Finished"` || arg == `scan of "x" done` {
			t.Fatalf("the words ended up in the script: %q", args)
		}
	}
}
