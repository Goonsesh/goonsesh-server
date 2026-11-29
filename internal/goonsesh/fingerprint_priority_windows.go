//go:build windows

package goonsesh

import (
	"os/exec"
	"syscall"
)

// belowNormalPriorityClass is Windows' BELOW_NORMAL_PRIORITY_CLASS.
const belowNormalPriorityClass = 0x00004000

// startLowPriority starts the hashing's ffmpeg below normal priority, so the member's computer
// stays theirs.
func startLowPriority(cmd *exec.Cmd) error {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= belowNormalPriorityClass
	return cmd.Start()
}
