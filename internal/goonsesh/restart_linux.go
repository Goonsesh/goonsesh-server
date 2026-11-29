//go:build linux

package goonsesh

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// StartAgain turns this process into the program now at its place, started as this one was. It
// only returns when that failed. The server must be stopped before: nothing is closed gently here.
//
// What this process started (ffmpeg, the window's web processes) is ended first: the new program
// would be their parent without knowing them.
func StartAgain() error {
	if started.path == "" {
		return errors.New("the program's own file is not known")
	}
	endChildren()
	return syscall.Exec(started.path, started.args, started.env)
}

// childrenOf reads /proc for the processes whose parent is pid.
func childrenOf(pid int) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var out []int
	for _, entry := range entries {
		child, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		raw, err := os.ReadFile("/proc/" + entry.Name() + "/stat")
		if err != nil {
			continue
		}
		if parentOf(string(raw)) == pid {
			out = append(out, child)
		}
	}
	return out
}

// parentOf reads the parent out of a /proc/<pid>/stat line: "12 (a name) S 7 …" — the name may
// hold spaces and brackets, so the fields are counted from the last ")".
func parentOf(stat string) int {
	end := strings.LastIndex(stat, ")")
	if end < 0 {
		return -1
	}
	fields := strings.Fields(stat[end+1:])
	if len(fields) < 2 {
		return -1
	}
	parent, err := strconv.Atoi(fields[1])
	if err != nil {
		return -1
	}
	return parent
}

func endChildren() {
	children := childrenOf(os.Getpid())
	if len(children) == 0 {
		return
	}
	for _, child := range children {
		_ = syscall.Kill(child, syscall.SIGKILL)
	}
	// Collected here, or they would stay behind as dead entries for as long as the server runs.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var status syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &status, syscall.WNOHANG, nil)
		if err != nil { // nothing left to wait for
			return
		}
		if pid == 0 {
			time.Sleep(20 * time.Millisecond)
		}
	}
}
