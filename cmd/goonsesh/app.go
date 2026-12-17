//go:build !goonsesh_headless

package main

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"github.com/stashapp/stash/internal/api"
	"github.com/stashapp/stash/internal/goonsesh"
	"github.com/stashapp/stash/internal/goonsesh/screen"
	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/pkg/logger"
)

// The macOS menu bar: the white cloud alone (2026-10-24). Windows' and Linux's trays can be
// light or dark, so they get the app icon, which reads on both.
//
//go:embed tray.png
var trayIcon []byte

//go:embed tray-color.png
var trayIconColor []byte

//go:embed appicon.png
var appIcon []byte

// This build has the window and the tray (see app_headless.go for the one without).
const guiBuild = true

const (
	windowWidth  = 440
	windowHeight = 640
	// Written once the app has turned "start at login" on by itself, so a member who turned it off
	// keeps it off.
	autostartMarker = "autostart-set"
)

// runApp is the menu-bar / tray app around the server: one small window for setup and status,
// hidden — not quit — when closed.
func runApp(cfg *config.Config) {
	local := fmt.Sprintf("http://localhost:%d", cfg.GetPort())

	var window *application.WebviewWindow
	showWindow := func() {
		if window == nil {
			return
		}
		window.SetURL(local + "/goonsesh/setup")
		showInDock(true)
		window.Show()
		window.Focus()
	}

	app := application.New(application.Options{
		Name:        "Goonsesh Server",
		Description: "Your own library, on goonsesh.com",
		Icon:        appIcon,
		Mac: application.MacOptions{
			// A menu-bar app: no Dock icon, keeps running with its window closed.
			ActivationPolicy: application.ActivationPolicyAccessory,
			ApplicationShouldTerminateAfterLastWindowClosed: false,
		},
		Windows: application.WindowsOptions{
			DisableQuitOnLastWindowClosed: true,
			// Not beside the exe: the install folder is not the place for a browser profile.
			WebviewUserDataPath: filepath.Join(config.GoonseshDataDir(), "webview"),
		},
		Linux: application.LinuxOptions{
			DisableQuitOnLastWindowClosed: true,
			// Matches StartupWMClass in the .desktop file, so the window gets the app's icon.
			ProgramName: "goonsesh-server",
		},
		// The stream on the home network ends with the app: on a Mac app.Run never returns, so main's
		// deferred server.Shutdown does not run (internal/api/goonsesh_tv_stream.go).
		OnShutdown: api.BeforeQuit,
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID: instanceID(),
			// Opening the app again while it runs brings the window up.
			OnSecondInstanceLaunch: func(application.SecondInstanceData) { showWindow() },
		},
	})

	window = app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:             "setup",
		Title:            "Goonsesh Server",
		Width:            windowWidth,
		Height:           windowHeight,
		DisableResize:    true,
		URL:              local + "/goonsesh/setup",
		BackgroundColour: application.NewRGB(255, 255, 255),
		// Only on first run (or after being disconnected): once set up, the app starts quietly.
		Hidden: !needsSetup(),
	})
	hideWindow := func() {
		window.Hide()
		showInDock(false)
	}
	window.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		hideWindow()
		e.Cancel()
	})
	goonsesh.AttachWindow(hideWindow)
	// First run: the window opens at once, so the app is in the Dock from the start.
	if needsSetup() {
		app.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
			showInDock(true)
		})
	}
	goonsesh.AttachShowWindow(showWindow)
	goonsesh.AttachFolderPicker(func(title, start string, hidden bool) (string, error) {
		dialog := app.Dialog.OpenFile().
			CanChooseDirectories(true).
			CanChooseFiles(false).
			CanCreateDirectories(true).
			ShowHiddenFiles(hidden).
			SetTitle(title).
			SetMessage(title).
			SetButtonText("Choose").
			AttachToWindow(window)
		if start != "" {
			dialog.SetDirectory(start)
		}
		return dialog.PromptForSingleSelection()
	})
	// Double-clicking the app again (Finder, Launchpad, Spotlight) brings the window back.
	app.Event.OnApplicationEvent(events.Mac.ApplicationShouldHandleReopen, func(*application.ApplicationEvent) {
		showWindow()
	})

	tray := app.SystemTray.New()
	if runtime.GOOS == "darwin" {
		tray.SetIcon(trayIcon)
	} else {
		tray.SetIcon(trayIconColor)
	}
	tray.SetTooltip("Goonsesh Server")

	menu := app.NewMenu()
	menu.Add("Open Goonsesh Server").OnClick(func(*application.Context) { showWindow() })
	// goonsesh as this computer serves it (webapp.go), in the member's own browser, whichever it is.
	openGoonsesh := func(page string) {
		if agent := goonsesh.Current(); agent != nil {
			base := agent.WebAppURL()
			if base == "" {
				base = agent.WebBase()
			}
			_ = app.Browser.OpenURL(base + page)
		}
	}
	menu.Add("Open Goonsesh").OnClick(func(*application.Context) { openGoonsesh("/") })
	menu.Add("Open My Library in goonsesh").OnClick(func(*application.Context) { openGoonsesh("/mylibrary") })
	menu.Add("Open Stash").OnClick(func(*application.Context) {
		_ = app.Browser.OpenURL(local + "/")
	})
	// Looks now, says what it found in the menu itself, and installs a newer version at once. No
	// browser: where this app cannot install it (Linux without its tools), goonsesh as this
	// computer serves it says how.
	const checkLabel = "Check for a newer version"
	check := menu.Add(checkLabel)
	check.OnClick(func(*application.Context) {
		agent := goonsesh.Current()
		if agent == nil {
			return
		}
		check.SetLabel("Checking…")
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			update, reached := agent.CheckUpdateNow(ctx)
			cancel()
			switch {
			case update == nil && !reached:
				check.SetLabel("goonsesh.com did not answer")
			case update == nil:
				check.SetLabel("This is the newest version")
			case goonsesh.InstallUpdateNow():
				check.SetLabel("Installing " + update.Version + "…")
			default:
				check.SetLabel("Version " + update.Version + " is out")
				openGoonsesh("/mylibrary/connect")
			}
			time.Sleep(15 * time.Second)
			check.SetLabel(checkLabel)
		}()
	})
	// Library photos on this screen (internal/api/goonsesh_screen.go): a quick way to the member's
	// own background (before sharing the screen) and to the next photo. Shown once the member has
	// the feature and this computer can do it.
	menu.AddSeparator()
	background := menu.AddCheckbox("Library photos as background", false).SetHidden(true)
	nextBackground := menu.Add("Next background").SetHidden(true)
	background.OnClick(func(*application.Context) {
		if err := api.GoonseshScreenSetWallpaper(background.Checked()); err != nil {
			logger.Warnf("[goonsesh] background: %v", err)
		}
	})
	nextBackground.OnClick(func(*application.Context) { api.GoonseshScreenNextWallpaper() })
	api.AttachGoonseshScreenMenu(func(shown, on bool) {
		background.SetHidden(!shown).SetChecked(on)
		nextBackground.SetHidden(!shown || !on)
		menu.Update()
	})
	// The screens' real pixels, for photos made to their size.
	screen.AttachScreens(func() []screen.Display { return screenSizes(app) })

	menu.AddSeparator()
	startAtLogin := menu.AddCheckbox("Start at login", autostartEnabled(app))
	startAtLogin.OnClick(func(*application.Context) {
		var err error
		if startAtLogin.Checked() {
			err = app.Autostart.Enable()
		} else {
			err = app.Autostart.Disable()
		}
		if err != nil {
			logger.Warnf("[goonsesh] start at login: %v", err)
			startAtLogin.SetChecked(autostartEnabled(app))
		}
	})
	// The window's settings switch the same thing: the two stay in step.
	goonsesh.AttachAutostart(
		func() bool { return autostartEnabled(app) },
		func(on bool) error {
			var err error
			if on {
				err = app.Autostart.Enable()
			} else {
				err = app.Autostart.Disable()
			}
			startAtLogin.SetChecked(autostartEnabled(app))
			return err
		})
	menu.AddSeparator()
	menu.Add("Quit Goonsesh Server").OnClick(func(*application.Context) { app.Quit() })
	tray.SetMenu(menu)

	// Start with the computer by default — a library you can only reach while you remember to open
	// an app is not much of a library. Done once; the menu turns it off for good.
	marker := filepath.Join(config.GoonseshDataDir(), autostartMarker)
	if _, err := os.Stat(marker); os.IsNotExist(err) {
		if err := app.Autostart.Enable(); err == nil {
			_ = os.MkdirAll(filepath.Dir(marker), 0o755)
			_ = os.WriteFile(marker, []byte("1\n"), 0o644)
			startAtLogin.SetChecked(true)
		} else {
			logger.Warnf("[goonsesh] could not turn on start at login: %v", err)
		}
	}

	if err := app.Run(); err != nil {
		logger.Errorf("[goonsesh] app: %v", err)
	}
}

func needsSetup() bool {
	if config.GetInstance().IsNewSystem() {
		return true
	}
	agent := goonsesh.Current()
	return agent == nil || !agent.Status().Paired
}

func autostartEnabled(app *application.App) bool {
	enabled, err := app.Autostart.IsEnabled()
	return err == nil && enabled
}

// screenSizes are the screens in real pixels, the main one first.
func screenSizes(app *application.App) []screen.Display {
	var out []screen.Display
	for _, sc := range app.Screen.GetAll() {
		if sc == nil {
			continue
		}
		scale := sc.ScaleFactor
		if scale <= 0 {
			scale = 1
		}
		size := screen.Size{Width: int(float32(sc.Size.Width)*scale + 0.5), Height: int(float32(sc.Size.Height)*scale + 0.5)}
		if sc.PhysicalBounds.Width > size.Width {
			size = screen.Size{Width: sc.PhysicalBounds.Width, Height: sc.PhysicalBounds.Height}
		}
		bounds := sc.Bounds
		if runtime.GOOS == "windows" {
			bounds = sc.PhysicalBounds
		}
		display := screen.Display{Size: size, Bounds: image.Rect(bounds.X, bounds.Y, bounds.X+bounds.Width, bounds.Y+bounds.Height)}
		if sc.IsPrimary {
			out = append([]screen.Display{display}, out...)
		} else {
			out = append(out, display)
		}
	}
	return out
}

// instanceID is what makes a second start show the first one: one app per data folder. A run with a
// data folder of its own (GOONSESH_DATA_DIR: a second library, a test) is an app of its own beside the
// member's.
func instanceID() string {
	const id = "com.goonsesh.server"
	dir := os.Getenv("GOONSESH_DATA_DIR")
	if dir == "" {
		return id
	}
	sum := sha256.Sum256([]byte(filepath.Clean(dir)))
	return id + "." + hex.EncodeToString(sum[:6])
}
