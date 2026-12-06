//go:build windows

package goonsesh

import (
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// FreeBytes is the space left for this user on the drive that holds path (-1 when unknown).
func FreeBytes(path string) int64 {
	name, err := windows.UTF16PtrFromString(ExistingParent(path))
	if err != nil {
		return -1
	}
	var free, total, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(name, &free, &total, &totalFree); err != nil {
		return -1
	}
	return int64(free)
}

// SameVolume says whether two paths are on one drive (C:, D:, \\server\share), so a file can be
// linked rather than copied.
func SameVolume(a, b string) bool {
	va, vb := filepath.VolumeName(filepath.Clean(a)), filepath.VolumeName(filepath.Clean(b))
	return va != "" && strings.EqualFold(va, vb)
}
