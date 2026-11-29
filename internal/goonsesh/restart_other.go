//go:build !linux

package goonsesh

import "errors"

// StartAgain is Linux's (restart_linux.go): there a package manager replaces the program while it
// runs. macOS and Windows are updated another way.
func StartAgain() error {
	return errors.New("starting again in place is not done on this system")
}
