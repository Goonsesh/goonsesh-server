// Package screen puts photos on this computer's screen: as the desktop background, and in the
// system's own screen saver where there is one to plug into (macOS, Windows; 2026-11-30).
//
// Which photos, how often and from which library is decided in internal/api (goonsesh_screen.go);
// this package only knows how each system is told. It never imports the GUI toolkit: the desktop
// app hands in the screens' sizes (AttachScreens), so the headless build is the same code and
// simply has no screen.
//
//   - Background: macOS through NSWorkspace for every screen, Windows through SystemParametersInfo,
//     Linux through the desktop's own setting (GNOME/Ubuntu, Cinnamon, MATE, KDE Plasma, Xfce).
//   - Screen saver: the server keeps a folder of ready photos (SaverDir) that the native screen saver
//     shows: Goonsesh.saver on macOS (scripts/goonsesh/macos-saver), Goonsesh.scr on Windows
//     (cmd/goonsesh-saver). Linux has none: GNOME dropped screen savers years ago.
package screen

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Size is a screen's size in real pixels.
type Size struct {
	Width  int `json:"width"`
	Height int `json:"height"`
}

var (
	screensMu sync.RWMutex
	screensFn func() []Display
)

// AttachScreens is called by the desktop app with how the screens' sizes are read (main first).
func AttachScreens(fn func() []Display) {
	screensMu.Lock()
	screensFn = fn
	screensMu.Unlock()
}

// Screens are this computer's screens, the main one first; none where the server runs without a
// window (a NAS, Docker, --headless): there is no screen to put anything on.
func Screens() (out []Display) {
	screensMu.RLock()
	fn := screensFn
	screensMu.RUnlock()
	if fn == nil {
		return nil
	}
	defer func() {
		if recover() != nil {
			out = nil
		}
	}()
	for _, s := range fn() {
		if s.Width > 0 && s.Height > 0 {
			out = append(out, s)
		}
	}
	return out
}

// MainSize is the size photos are made for: the main screen's, within sensible bounds. ok is false
// without a screen.
func MainSize() (Size, bool) {
	screens := Screens()
	if len(screens) == 0 {
		return Size{}, false
	}
	return Clamp(screens[0].Size), true
}

// Clamp keeps a size between a small window and 5K, keeping its shape.
func Clamp(s Size) Size {
	const maxLong, minLong = 5120, 640
	long := max(s.Width, s.Height)
	switch {
	case long > maxLong:
		s.Width, s.Height = s.Width*maxLong/long, s.Height*maxLong/long
	case long < minLong && long > 0:
		s.Width, s.Height = s.Width*minLong/long, s.Height*minLong/long
	}
	return Size{Width: max(s.Width, 1), Height: max(s.Height, 1)}
}

// ErrUnsupported: this system (or this Linux desktop) cannot be told.
var ErrUnsupported = errors.New("not possible on this computer")

// Support says what this computer can do, and in a few words why not.
type Support struct {
	PerScreen    bool   `json:"perScreen"`
	Wallpaper    bool   `json:"wallpaper"`
	WallpaperWhy string `json:"wallpaperWhy,omitempty"`
	Saver        bool   `json:"saver"`
	SaverWhy     string `json:"saverWhy,omitempty"`
	// Where "start after" is decided: "here" (this app sets it, Windows) or "system" (System
	// Settings, macOS).
	SaverIdle string `json:"saverIdle,omitempty"`
}

// Supported is what this computer can do right now.
func Supported() Support {
	var s Support
	displays := Screens()
	if len(displays) == 0 {
		s.WallpaperWhy, s.SaverWhy = "no-screen", "no-screen"
		return s
	}
	if why := wallpaperSupport(); why != "" {
		s.WallpaperWhy = why
	} else {
		s.Wallpaper = true
		s.PerScreen = supportsPerScreen() && len(WallpaperLayout(displays, true)) > 1
	}
	if why := saverSupport(); why != "" {
		s.SaverWhy = why
	} else {
		s.Saver = true
		s.SaverIdle = saverIdlePlace
	}
	return s
}

// SetWallpapers applies a prepared set, or one shared picture.
func SetWallpapers(paths []string, separate bool) error {
	if len(paths) == 0 || wallpaperSupport() != "" {
		return ErrUnsupported
	}
	for i, path := range paths {
		abs, err := filepath.Abs(path)
		if err != nil {
			return err
		}
		paths[i] = abs
	}
	if separate {
		return setPerScreen(paths)
	}
	return setWallpaper(paths[0])
}

// Saved is the background as it was before this app changed it, to put back.
type Saved struct {
	Values map[string]string `json:"values"`
}

// CurrentWallpaper reads the background as it is now (nil where it cannot be read back).
func CurrentWallpaper() *Saved {
	if wallpaperSupport() != "" {
		return nil
	}
	values := currentWallpaper()
	if len(values) == 0 {
		return nil
	}
	return &Saved{Values: values}
}

// ShowsOneFrom says whether the background now is a picture from dir: this app's. Where it cannot be
// read, it says yes (put back as before).
func ShowsOneFrom(dir string) bool {
	if wallpaperSupport() != "" {
		return false
	}
	current := wallpaperPath()
	if current == "" {
		return true
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return true
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	if resolved, err := filepath.EvalSymlinks(filepath.Dir(current)); err == nil {
		current = filepath.Join(resolved, filepath.Base(current))
	}
	rel, err := filepath.Rel(abs, current)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// ScrubWallpaper takes every picture from dir out of wherever the system still keeps one after
// the background was given back: macOS remembers a picture per Space and display, and its lock
// screen shows them. Returns how many places held one.
func ScrubWallpaper(dir string) (int, error) {
	if wallpaperSupport() != "" {
		return 0, nil
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return 0, err
	}
	return scrubWallpaper(abs)
}

// ClearOverlay takes away what this app draws itself as the background (macOS: its windows on
// every screen); the system's own background shows again.
func ClearOverlay() { clearOverlay() }

// RestoreWallpaper puts a saved background back.
func RestoreWallpaper(saved *Saved) error {
	if saved == nil || len(saved.Values) == 0 {
		return nil
	}
	if wallpaperSupport() != "" {
		return ErrUnsupported
	}
	return restoreWallpaper(saved.Values)
}

// SaverDir is the folder the native screen saver reads: photos/*.jpg and settings.json. The macOS
// saver looks for it under the real home's Application Support, the Windows one beside itself.
func SaverDir(dataDir string) string {
	return filepath.Join(dataDir, "screensaver")
}

// SaverPhotosDir holds the photos themselves.
func SaverPhotosDir(dataDir string) string {
	return filepath.Join(SaverDir(dataDir), "photos")
}

// InstallSaver puts the screen saver where the system finds it and, where this app can (Windows),
// makes it the one in use, starting after idleMinutes. Done again at every start: a newer app brings
// a newer saver.
func InstallSaver(dataDir string, idleMinutes int) error {
	if why := saverSupport(); why != "" {
		return ErrUnsupported
	}
	if err := os.MkdirAll(SaverPhotosDir(dataDir), 0o755); err != nil {
		return err
	}
	return installSaver(dataDir, idleMinutes)
}

// RemoveSaver takes it away again and gives the system back the screen saver it had.
func RemoveSaver(dataDir string) error {
	if why := saverSupport(); why != "" {
		return nil
	}
	return removeSaver(dataDir)
}

// SaverChosen says whether the system uses this screen saver; ok is false where that cannot be read
// (macOS: the member picks it in System Settings).
func SaverChosen(dataDir string) (chosen, ok bool) {
	if saverSupport() != "" {
		return false, false
	}
	return saverChosen(dataDir)
}

// SaverShowing says whether a screen saver is on the screen right now, as the system says (macOS:
// its start and stop broadcasts; Windows: asked directly). Whether it is this app's, the caller
// checks with SaverChosen where that can be read.
func SaverShowing() bool {
	if saverSupport() != "" {
		return false
	}
	return saverShowing()
}

// OpenSaverSettings opens the system's screen saver settings on this computer.
func OpenSaverSettings() error {
	if saverSupport() != "" {
		return ErrUnsupported
	}
	return openSaverSettings()
}
