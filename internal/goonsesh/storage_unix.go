//go:build !windows

package goonsesh

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// FreeBytes is the space left for this user on the drive that holds path (-1 when unknown).
func FreeBytes(path string) int64 {
	var st unix.Statfs_t
	if err := unix.Statfs(ExistingParent(path), &st); err != nil {
		return -1
	}
	return int64(uint64(st.Bavail) * uint64(st.Bsize))
}

// SameVolume says whether two paths are on one drive, so a file can be linked rather than copied.
func SameVolume(a, b string) bool {
	infoA, errA := os.Stat(ExistingParent(a))
	infoB, errB := os.Stat(ExistingParent(b))
	if errA != nil || errB != nil {
		return false
	}
	statA, okA := infoA.Sys().(*syscall.Stat_t)
	statB, okB := infoB.Sys().(*syscall.Stat_t)
	return okA && okB && statA.Dev == statB.Dev
}
