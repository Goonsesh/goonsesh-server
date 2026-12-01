//go:build windows
// +build windows

package exec

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// hideExecShell starts a console program (ffmpeg, ffprobe) without a window. Goonsesh Server is a
// windowed app with no console of its own, so every such program would otherwise open one: a scan
// flashed three to five terminal windows a second (2026-12-01). The flags were ANDed before
// (DETACHED_PROCESS & CREATE_NO_WINDOW is 0), which set none of them.
func hideExecShell(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
}
