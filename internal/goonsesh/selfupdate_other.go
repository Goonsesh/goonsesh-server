//go:build !darwin && !windows && !linux

package goonsesh

import "errors"

func selfUpdateFileName() string { return "" }

func selfUpdateImpossible() string { return "this system's package manager does it" }

func startInstaller(string) error { return errors.New("not on this system") }

// UseInstalledUpdate is Linux's (selfupdate_linux.go).
func UseInstalledUpdate(string) {}

func updateRuns() {}
