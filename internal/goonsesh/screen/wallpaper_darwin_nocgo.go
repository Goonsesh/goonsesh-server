//go:build darwin && !cgo

package screen

// A Mac build without cgo (never the app) cannot reach AppKit.

func wallpaperSupport() string { return "unsupported" }

func setWallpaper(string) error { return ErrUnsupported }

func currentWallpaper() map[string]string { return nil }

func restoreWallpaper(map[string]string) error { return ErrUnsupported }

func wallpaperPath() string { return "" }

func scrubWallpaper(string) (int, error) { return 0, nil }

func clearOverlay() {}

func saverShowing() bool { return false }

func supportsPerScreen() bool     { return false }
func setPerScreen([]string) error { return ErrUnsupported }
