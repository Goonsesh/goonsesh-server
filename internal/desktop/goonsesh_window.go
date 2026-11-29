package desktop

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"

	"github.com/pkg/browser"

	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/pkg/logger"
)

// The setup wizard is a small window of its own, not a tab in the member's browser
// (2026-10-24). A Chromium-based browser in app mode gives exactly that — no toolbar, a set size —
// and nearly every machine has one (Edge ships with Windows). It runs on its own throwaway profile
// so the size is honoured even while the browser is open; signing in to goonsesh does NOT happen in
// it — the wizard asks the server to open goonsesh.com in the member's normal browser, where they
// are already signed in. Without such a browser the wizard simply opens as a normal tab.

const (
	setupWindowWidth  = 440
	setupWindowHeight = 660
)

// OpenSetupWindow shows the setup / status screen.
func OpenSetupWindow() {
	url := getServerURL("goonsesh/setup")
	if exe := appModeBrowser(); exe != "" {
		profile := filepath.Join(config.GoonseshDataDir(), "setup-window")
		cmd := exec.Command(exe,
			"--app="+url,
			"--window-size="+strconv.Itoa(setupWindowWidth)+","+strconv.Itoa(setupWindowHeight),
			"--user-data-dir="+profile,
			"--no-first-run",
			"--no-default-browser-check",
		)
		if err := cmd.Start(); err == nil {
			go func() { _ = cmd.Wait() }()
			return
		}
		logger.Debugf("[goonsesh] app window via %s failed, using the browser", exe)
	}
	OpenInBrowser(url)
}

// ForceDesktop is for the desktop app (cmd/goonsesh), which is a desktop app by definition however
// it was launched.
func ForceDesktop() {
	isDesktop = true
}

// OpenInBrowser opens a page in the member's normal browser.
func OpenInBrowser(url string) {
	if err := browser.OpenURL(url); err != nil {
		logger.Errorf("Could not open browser: %v", err)
	}
}

func appModeBrowser() string {
	var candidates []string
	switch runtime.GOOS {
	case "darwin":
		for _, app := range []string{
			"Google Chrome.app/Contents/MacOS/Google Chrome",
			"Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
			"Brave Browser.app/Contents/MacOS/Brave Browser",
			"Chromium.app/Contents/MacOS/Chromium",
		} {
			candidates = append(candidates, filepath.Join("/Applications", app))
			if home, err := os.UserHomeDir(); err == nil {
				candidates = append(candidates, filepath.Join(home, "Applications", app))
			}
		}
	case "windows":
		for _, base := range []string{os.Getenv("ProgramFiles(x86)"), os.Getenv("ProgramFiles"), os.Getenv("LocalAppData")} {
			if base == "" {
				continue
			}
			candidates = append(candidates,
				filepath.Join(base, `Microsoft\Edge\Application\msedge.exe`),
				filepath.Join(base, `Google\Chrome\Application\chrome.exe`),
				filepath.Join(base, `BraveSoftware\Brave-Browser\Application\brave.exe`),
			)
		}
	default:
		for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "microsoft-edge", "brave-browser"} {
			if path, err := exec.LookPath(name); err == nil {
				candidates = append(candidates, path)
			}
		}
	}
	for _, path := range candidates {
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			return path
		}
	}
	return ""
}
