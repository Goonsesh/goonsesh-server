//go:build !windows

package goonsesh

import (
	"os/exec"
	"syscall"
)

// startLowPriority starts the hashing's ffmpeg niced, so the member's computer stays theirs.
func startLowPriority(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	_ = syscall.Setpriority(syscall.PRIO_PROCESS, cmd.Process.Pid, 10)
	return nil
}
