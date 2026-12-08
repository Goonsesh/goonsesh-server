//go:build !goonsesh_headless && !darwin

package main

// showInDock: Windows' taskbar and Linux's panels show a window while it is open and drop it when it
// is hidden by themselves.
func showInDock(bool) {}
