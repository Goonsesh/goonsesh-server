//go:build windows

package screen

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Windows: a screen saver is a program called *.scr; the user's choice is SCRNSAVE.EXE in
// HKCU\Control Panel\Desktop. The installer puts goonsesh-saver.exe beside the app
// (package-windows.sh); installing copies it into the screen saver folder as Goonsesh.scr (it finds
// its photos beside itself) and makes it the one in use, starting after the member's minutes. What
// was set before is kept in a file and put back when the member turns it off.

const saverIdlePlace = "here"

const (
	saverProgram  = "goonsesh-saver.exe"
	saverFileName = "Goonsesh.scr"
	saverBefore   = "before.json"
)

type saverSettingsBefore struct {
	Program string `json:"program"`
	Active  string `json:"active"`
	Timeout string `json:"timeout"`
	Had     bool   `json:"had"`
}

func saverSupport() string {
	if saverSource() == "" {
		return "no-saver-in-this-build"
	}
	return ""
}

func saverSource() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	src := filepath.Join(filepath.Dir(exe), saverProgram)
	if info, err := os.Stat(src); err != nil || info.IsDir() {
		return ""
	}
	return src
}

func saverTarget(dataDir string) string {
	return filepath.Join(SaverDir(dataDir), saverFileName)
}

func installSaver(dataDir string, idleMinutes int) error {
	data, err := os.ReadFile(saverSource())
	if err != nil {
		return err
	}
	target := saverTarget(dataDir)
	if have, err := os.ReadFile(target); err != nil || string(have) != string(data) {
		tmp := target + ".new"
		if err := os.WriteFile(tmp, data, 0o755); err != nil {
			return err
		}
		if err := os.Rename(tmp, target); err != nil {
			_ = os.Remove(tmp)
			return err
		}
	}

	key, err := registry.OpenKey(registry.CURRENT_USER, desktopKey, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	program := saverPath(target)
	beforeFile := filepath.Join(SaverDir(dataDir), saverBefore)
	if _, err := os.Stat(beforeFile); errors.Is(err, fs.ErrNotExist) {
		var before saverSettingsBefore
		before.Program, _, _ = key.GetStringValue("SCRNSAVE.EXE")
		before.Active, _, _ = key.GetStringValue("ScreenSaveActive")
		before.Timeout, _, _ = key.GetStringValue("ScreenSaveTimeOut")
		before.Had = true
		// Ours already (a reinstall): nothing to give back but "none".
		if strings.EqualFold(before.Program, program) {
			before.Program = ""
		}
		if raw, err := json.Marshal(before); err == nil {
			_ = os.WriteFile(beforeFile, raw, 0o600)
		}
	}
	if idleMinutes < 1 {
		idleMinutes = 5
	}
	if err := key.SetStringValue("SCRNSAVE.EXE", program); err != nil {
		return err
	}
	_ = key.SetStringValue("ScreenSaveActive", "1")
	_ = key.SetStringValue("ScreenSaveTimeOut", strconv.Itoa(idleMinutes*60))
	// Tell the running session, not only the registry.
	_ = systemParameters(spiSetScreenSaveActive, 1, nil)
	_ = systemParameters(spiSetScreenSaveTimeout, uint32(idleMinutes*60), nil)
	return nil
}

func removeSaver(dataDir string) error {
	beforeFile := filepath.Join(SaverDir(dataDir), saverBefore)
	var before saverSettingsBefore
	if raw, err := os.ReadFile(beforeFile); err == nil {
		_ = json.Unmarshal(raw, &before)
	}
	key, err := registry.OpenKey(registry.CURRENT_USER, desktopKey, registry.QUERY_VALUE|registry.SET_VALUE)
	if err == nil {
		current, _, _ := key.GetStringValue("SCRNSAVE.EXE")
		// Only when it is still ours: a member who picked another one since keeps theirs.
		if strings.EqualFold(current, saverPath(saverTarget(dataDir))) {
			if before.Program != "" {
				_ = key.SetStringValue("SCRNSAVE.EXE", before.Program)
			} else {
				_ = key.DeleteValue("SCRNSAVE.EXE")
			}
			if before.Had {
				if before.Active != "" {
					_ = key.SetStringValue("ScreenSaveActive", before.Active)
				}
				if before.Timeout != "" {
					_ = key.SetStringValue("ScreenSaveTimeOut", before.Timeout)
				}
			}
			active := uint32(0)
			if before.Program != "" && before.Active == "1" {
				active = 1
			}
			_ = systemParameters(spiSetScreenSaveActive, active, nil)
		}
		key.Close()
	}
	_ = os.Remove(beforeFile)
	_ = os.Remove(saverTarget(dataDir))
	return nil
}

func saverChosen(dataDir string) (bool, bool) {
	key, err := registry.OpenKey(registry.CURRENT_USER, desktopKey, registry.QUERY_VALUE)
	if err != nil {
		return false, false
	}
	defer key.Close()
	current, _, _ := key.GetStringValue("SCRNSAVE.EXE")
	active, _, _ := key.GetStringValue("ScreenSaveActive")
	return strings.EqualFold(current, saverPath(saverTarget(dataDir))) && active != "0", true
}

func openSaverSettings() error {
	return exec.Command("control.exe", "desk.cpl,,@screensaver").Start()
}

// saverPath is the path as written into SCRNSAVE.EXE: the short 8.3 form where the folder has spaces
// ("Goonsesh Server"), which older parts of Windows split on.
func saverPath(path string) string {
	if !strings.Contains(path, " ") {
		return path
	}
	long, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return path
	}
	buf := make([]uint16, windows.MAX_PATH)
	n, err := windows.GetShortPathName(long, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 || int(n) > len(buf) {
		return path
	}
	return windows.UTF16ToString(buf[:n])
}
