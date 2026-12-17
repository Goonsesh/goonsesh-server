//go:build windows

package screen

import (
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Windows: the background is one setting for every screen (SystemParametersInfo), drawn as the
// registry's style says. "Fill" (style 10, not tiled) covers each screen without bars.

var (
	user32                    = windows.NewLazySystemDLL("user32.dll")
	procSystemParametersInfoW = user32.NewProc("SystemParametersInfoW")
)

const (
	spiSetDeskWallpaper     = 0x0014
	spiGetDeskWallpaper     = 0x0073
	spiSetScreenSaveActive  = 0x0011
	spiSetScreenSaveTimeout = 0x000F
	spifUpdateIniFile       = 0x01
	spifSendChange          = 0x02

	desktopKey = `Control Panel\Desktop`
)

func wallpaperSupport() string { return "" }

func systemParameters(action, param uint32, pv unsafe.Pointer) error {
	ok, _, err := procSystemParametersInfoW.Call(uintptr(action), uintptr(param), uintptr(pv), spifUpdateIniFile|spifSendChange)
	if ok == 0 {
		if err != nil && err != syscall.Errno(0) {
			return err
		}
		return syscall.EINVAL
	}
	return nil
}

func supportsPerScreen() bool           { return true }
func setPerScreen(paths []string) error { return setStyledWallpaper(paths[0], "22") }
func setWallpaper(path string) error    { return setStyledWallpaper(path, "10") }

// WallpaperStyle 22 spans a single picture across the virtual desktop.
func setStyledWallpaper(path, style string) error {
	if key, err := registry.OpenKey(registry.CURRENT_USER, desktopKey, registry.SET_VALUE); err == nil {
		_ = key.SetStringValue("WallpaperStyle", style)
		_ = key.SetStringValue("TileWallpaper", "0")
		key.Close()
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	return systemParameters(spiSetDeskWallpaper, 0, unsafe.Pointer(p))
}

func currentWallpaper() map[string]string {
	buf := make([]uint16, windows.MAX_PATH*2)
	ok, _, _ := procSystemParametersInfoW.Call(spiGetDeskWallpaper, uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0])), 0)
	values := map[string]string{}
	if ok != 0 {
		values["path"] = windows.UTF16ToString(buf)
	}
	if key, err := registry.OpenKey(registry.CURRENT_USER, desktopKey, registry.QUERY_VALUE); err == nil {
		if style, _, err := key.GetStringValue("WallpaperStyle"); err == nil {
			values["style"] = style
		}
		if tile, _, err := key.GetStringValue("TileWallpaper"); err == nil {
			values["tile"] = tile
		}
		key.Close()
	}
	return values
}

func restoreWallpaper(values map[string]string) error {
	if key, err := registry.OpenKey(registry.CURRENT_USER, desktopKey, registry.SET_VALUE); err == nil {
		if style, ok := values["style"]; ok {
			_ = key.SetStringValue("WallpaperStyle", style)
		}
		if tile, ok := values["tile"]; ok {
			_ = key.SetStringValue("TileWallpaper", tile)
		}
		key.Close()
	}
	// An empty path is "no picture", a plain colour: put that back too.
	p, err := windows.UTF16PtrFromString(values["path"])
	if err != nil {
		return err
	}
	return systemParameters(spiSetDeskWallpaper, 0, unsafe.Pointer(p))
}

func wallpaperPath() string {
	return currentWallpaper()["path"]
}

// One background for every screen and desktop: nothing is left behind elsewhere.
func scrubWallpaper(string) (int, error) { return 0, nil }

func clearOverlay() {}
