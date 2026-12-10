package goonsesh

import (
	"errors"
	"sync"
)

// The desktop app (cmd/goonsesh) shows the setup screen in a window of its own and lives in the
// menu bar / tray afterwards. The server half reaches that window through these few hooks — the
// server never imports the GUI toolkit, so the headless build (NAS, Docker) is the same code.

var (
	currentMu sync.RWMutex
	current   *Agent

	windowMu   sync.RWMutex
	hideWindow func()
	showWindow func()
	appMode    bool
)

// SetAppMode is called by the desktop app before the server starts: this process has a window on
// its own computer, so its setup screen is not handed to other devices.
func SetAppMode(on bool) {
	windowMu.Lock()
	appMode = on
	windowMu.Unlock()
}

// SetupOnThisComputerOnly says whether the setup screen answers this computer alone (the app), or
// the local network as well (a server without a window).
func SetupOnThisComputerOnly() bool {
	windowMu.RLock()
	defer windowMu.RUnlock()
	return appMode
}

// Current is the agent this process runs (set by New), for the desktop app's menu.
func Current() *Agent {
	currentMu.RLock()
	defer currentMu.RUnlock()
	return current
}

func setCurrent(a *Agent) {
	currentMu.Lock()
	current = a
	currentMu.Unlock()
}

// AttachWindow is called by the desktop app with what "close the setup window" means.
func AttachWindow(hide func()) {
	windowMu.Lock()
	hideWindow = hide
	windowMu.Unlock()
}

// AttachShowWindow is called by the desktop app with what "bring the window up" means.
func AttachShowWindow(show func()) {
	windowMu.Lock()
	showWindow = show
	windowMu.Unlock()
}

// CanShowWindow: there is a window to bring up (the desktop app; not a server running on its own).
func CanShowWindow() bool {
	windowMu.RLock()
	defer windowMu.RUnlock()
	return showWindow != nil
}

// ShowWindow brings the app's window up (a second start asked for it). False when there is none.
func ShowWindow() bool {
	windowMu.RLock()
	show := showWindow
	windowMu.RUnlock()
	if show == nil {
		return false
	}
	show()
	return true
}

// InApp says whether the setup screen is shown in the desktop app's own window.
func InApp() bool {
	windowMu.RLock()
	defer windowMu.RUnlock()
	return hideWindow != nil
}

// HideWindow closes the setup window (the app keeps running in the menu bar). False when there is
// no app window — a browser tab closes itself.
func HideWindow() bool {
	windowMu.RLock()
	hide := hideWindow
	windowMu.RUnlock()
	if hide == nil {
		return false
	}
	hide()
	return true
}

// ---- start at login: the desktop app's, switched from the window too ----

var autostart struct {
	sync.RWMutex
	get func() bool
	set func(bool) error
}

// AttachAutostart is called by the desktop app with how "start at login" is read and switched.
func AttachAutostart(get func() bool, set func(bool) error) {
	autostart.Lock()
	autostart.get, autostart.set = get, set
	autostart.Unlock()
}

// StartsAtLogin: whether the app starts at login; ok is false where there is no app (the server alone).
func StartsAtLogin() (enabled, ok bool) {
	autostart.RLock()
	get := autostart.get
	autostart.RUnlock()
	if get == nil {
		return false, false
	}
	return get(), true
}

// SetStartAtLogin switches it.
func SetStartAtLogin(on bool) error {
	autostart.RLock()
	set := autostart.set
	autostart.RUnlock()
	if set == nil {
		return errors.New("this is not the desktop app")
	}
	return set(on)
}

// The system's own folder dialog (Finder, Explorer, the Linux file chooser) in place of the setup
// window's folder list (picking a folder in the dialog members already know is simpler than a
// list). Only the desktop app has one; a browser tab keeps the list, as the folders it shows are on
// the server's computer.
var (
	folderPickerMu sync.RWMutex
	folderPicker   func(title, start string, hidden bool) (string, error)
)

// AttachFolderPicker is called by the desktop app with its dialog. pick answers "" when the member
// cancelled; hidden shows hidden folders (Stash keeps its own in ~/.stash).
func AttachFolderPicker(pick func(title, start string, hidden bool) (string, error)) {
	folderPickerMu.Lock()
	folderPicker = pick
	folderPickerMu.Unlock()
}

// CanPickFolder: whether there is a system folder dialog to open.
func CanPickFolder() bool {
	folderPickerMu.RLock()
	defer folderPickerMu.RUnlock()
	return folderPicker != nil
}

// PickFolder opens the system folder dialog and waits for the member. "" when cancelled.
func PickFolder(title, start string, hidden bool) (string, error) {
	folderPickerMu.RLock()
	pick := folderPicker
	folderPickerMu.RUnlock()
	if pick == nil {
		return "", errors.New("no folder dialog here")
	}
	return pick(title, start, hidden)
}
