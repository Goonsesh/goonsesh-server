//go:build windows

package screen

import "unsafe"

const spiGetScreenSaverRunning = 0x0072

// saverShowing asks Windows whether a screen saver runs now. Windows keeps it running after the
// display turned off; the caller stops streaming photos after a while for that reason.
func saverShowing() bool {
	var running uint32
	ok, _, _ := procSystemParametersInfoW.Call(spiGetScreenSaverRunning, 0, uintptr(unsafe.Pointer(&running)), 0)
	return ok != 0 && running != 0
}
