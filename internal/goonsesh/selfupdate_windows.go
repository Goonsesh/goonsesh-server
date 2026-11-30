package goonsesh

import (
	"os/exec"
	"syscall"
)

func selfUpdateFileName() string { return "Goonsesh-Server-Update.exe" }

func selfUpdateImpossible() string { return "" }

// startInstaller runs the installer without a window. It ends this app, installs for this user
// (no administrator prompt) and starts the new one.
func startInstaller(setup string) error {
	cmd := exec.Command(setup, "/S")
	// DETACHED_PROCESS | CREATE_NEW_PROCESS_GROUP: it goes on when this process ends.
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x00000008 | 0x00000200}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// UseInstalledUpdate is Linux's (selfupdate_linux.go): here the helper replaces the app itself.
func UseInstalledUpdate(string) {}

func updateRuns() {}
