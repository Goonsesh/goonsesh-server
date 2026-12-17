//go:build !darwin && !windows && !linux

package screen

// Other systems (BSD): nothing to tell.

const saverIdlePlace = ""

func wallpaperSupport() string                 { return "unsupported" }
func setWallpaper(string) error                { return ErrUnsupported }
func currentWallpaper() map[string]string      { return nil }
func restoreWallpaper(map[string]string) error { return ErrUnsupported }
func saverSupport() string                     { return "unsupported" }
func installSaver(string, int) error           { return ErrUnsupported }
func removeSaver(string) error                 { return nil }
func saverChosen(string) (bool, bool)          { return false, false }
func openSaverSettings() error                 { return ErrUnsupported }
func saverShowing() bool                       { return false }

func wallpaperPath() string { return "" }

func scrubWallpaper(string) (int, error) { return 0, nil }

func clearOverlay() {}

func supportsPerScreen() bool     { return false }
func setPerScreen([]string) error { return ErrUnsupported }
