// Goonsesh Server — the desktop app (2026-10-24).
//
// One program, nothing else to install: double-click it and the server starts inside it, invisibly;
// the first time, a small window walks through setup (sign in with goonsesh, choose the library);
// afterwards it lives in the menu bar / tray and starts with the computer. No terminal, no browser
// tab. The server half is Stash (this repo is a fork of it) plus internal/goonsesh; this file is
// only the shell around it, replacing cmd/stash's console + browser start.
//
// --headless runs the server alone, for machines without a screen (NAS, Docker): setup is then
// done from another device's browser at http://<server>:9977.
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	_ "time/tzdata"

	"github.com/spf13/pflag"

	"github.com/stashapp/stash/internal/api"
	"github.com/stashapp/stash/internal/build"
	"github.com/stashapp/stash/internal/desktop"
	"github.com/stashapp/stash/internal/goonsesh"
	"github.com/stashapp/stash/internal/log"
	"github.com/stashapp/stash/internal/manager"
	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/pkg/logger"

	_ "github.com/golang-migrate/migrate/v4/database/sqlite3"
	_ "github.com/golang-migrate/migrate/v4/source/file"

	// Mozilla's root certificates, used only where the system has none (a minimal Linux, a NAS
	// image): without them the server cannot reach goonsesh over HTTPS at all.
	_ "golang.org/x/crypto/x509roots/fallback"
)

func main() {
	defer recoverPanic()
	goonsesh.RememberStart()
	// Linux: a newer version this server installed for itself runs in place of this one.
	goonsesh.UseInstalledUpdate(config.GoonseshDataDir())
	initLogTemp()

	headless := pflag.Bool("headless", false, "run the server without a window or menu-bar icon (NAS, Docker)")
	versionFlag := pflag.BoolP("version", "v", false, "show version number and exit")
	pflag.Parse()
	if *versionFlag {
		fmt.Println(build.VersionString())
		return
	}

	useBundledTools()

	cfg, err := config.Initialize()
	if err != nil {
		exitError(fmt.Errorf("config initialization error: %w", err))
	}
	l := initLog(cfg)

	// A second start — a double-click on the app that already sits in the tray — shows the first
	// one's window and leaves. Anything else on the port: this run takes the next free one.
	if port := cfg.GetPort(); goonsesh.RunningServer(port) {
		logger.Infof("Goonsesh Server is already running on port %d — showing it", port)
		goonsesh.ShowRunningServer(port)
		return
	} else if free := goonsesh.FreePort(cfg.GetHost(), port, 20); free != 0 && free != port {
		logger.Warnf("port %d is taken by another program — using %d for now", port, free)
		cfg.GoonseshUsePort(free)
	}

	gui := guiBuild && !*headless && hasDisplay()
	desktop.InitIsDesktop()
	if gui {
		desktop.ForceDesktop()
		goonsesh.SetAppMode(true)
	}

	mgr, err := manager.Initialize(cfg, l)
	if err != nil {
		exitError(fmt.Errorf("manager initialization error: %w", err))
	}
	defer mgr.Shutdown()

	server, err := api.Initialize()
	if err != nil {
		exitError(fmt.Errorf("api initialization error: %w", err))
	}
	defer server.Shutdown()

	go func() {
		if err := server.Start(); !errors.Is(err, http.ErrServerClosed) {
			exitError(fmt.Errorf("http server error: %w", err))
		}
	}()

	// Linux: the system's updates replace the program while it runs — the server then starts the
	// new one in its place, when nobody is watching (internal/goonsesh/restart.go).
	if runtime.GOOS == "linux" {
		go goonsesh.WatchProgram(context.Background(), func() { startAgain(server, mgr) })
	}

	// The app installs a newer version itself, when nobody is watching (internal/goonsesh/
	// selfupdate.go). A Mac and Windows end for a helper that puts it in place; Linux becomes it.
	go goonsesh.WatchSelfUpdate(context.Background(), func() {
		if runtime.GOOS == "linux" {
			startAgain(server, mgr)
		}
		stopForUpdate(server, mgr)
	})

	if gui {
		runApp(cfg) // blocks on the main thread until Quit
		return
	}
	waitForSignal()
}

// startAgain stops the server and becomes the newer program that was installed over this one.
func startAgain(server *api.Server, mgr *manager.Manager) {
	logger.Info("starting the newer Goonsesh Server that was installed")
	stopped := make(chan struct{})
	go func() {
		server.Shutdown()
		mgr.Shutdown()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(20 * time.Second): // a request that will not end does not keep the old version
	}
	// Only comes back when the new program could not be started. Nothing serves any more: leave,
	// so a service is started again by systemd and the app by its next opening.
	exitError(fmt.Errorf("could not start the newer Goonsesh Server: %w", goonsesh.StartAgain()))
}

// stopForUpdate ends the server gently and leaves: the installer that was started puts the newer
// version in place and starts it.
func stopForUpdate(server *api.Server, mgr *manager.Manager) {
	stopped := make(chan struct{})
	go func() {
		server.Shutdown()
		mgr.Shutdown()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(20 * time.Second):
	}
	os.Exit(0)
}

// useBundledTools puts the ffmpeg/ffprobe shipped inside the app first on PATH: next to the
// executable, or in the macOS bundle's Resources/bin. Launched from the Finder or the Start menu,
// PATH has nothing else in it — on a Mac, Homebrew's folders come last.
func useBundledTools() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	dir := filepath.Dir(exe)
	candidates := []string{dir, filepath.Join(dir, "bin")}
	if runtime.GOOS == "darwin" {
		candidates = append(candidates, filepath.Join(dir, "..", "Resources", "bin"))
	}
	var found []string
	for _, c := range candidates {
		name := "ffmpeg"
		if runtime.GOOS == "windows" {
			name = "ffmpeg.exe"
		}
		if _, err := os.Stat(filepath.Join(c, name)); err == nil {
			found = append(found, filepath.Clean(c))
		}
	}
	paths := append(found, os.Getenv("PATH"))
	if runtime.GOOS == "darwin" {
		// Homebrew's folders are on a terminal's PATH only: an app started from the Finder would
		// not see an ffmpeg the member installed there.
		paths = append(paths, "/opt/homebrew/bin", "/usr/local/bin")
	}
	_ = os.Setenv("PATH", strings.Join(paths, string(os.PathListSeparator)))
}

// hasDisplay: Linux servers often have none; macOS and Windows always do.
func hasDisplay() bool {
	if runtime.GOOS != "linux" {
		return true
	}
	return os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
}

func waitForSignal() {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	<-signals
	logger.Info("stopping")
}

func initLogTemp() {
	l := log.NewLogger()
	l.Init("", true, "Error", 0)
	logger.Logger = l
}

func initLog(cfg *config.Config) *log.Logger {
	l := log.NewLogger()
	file, megabytes := cfg.GetLogFile(), cfg.GetLogFileMaxSize()
	if file == "" {
		// Its own log file, turned over at 10 MB: the app has no terminal, and "it doesn't work"
		// needs something to look at.
		file, megabytes = config.GoonseshLogFile(), 10
		_ = os.MkdirAll(filepath.Dir(file), 0o755)
	}
	l.Init(file, cfg.GetLogOut(), cfg.GetLogLevel(), megabytes)
	logger.Logger = l
	return l
}

func recoverPanic() {
	if p := recover(); p != nil {
		logger.Errorf("panic: %v\n%s", p, debug.Stack())
		os.Exit(1)
	}
}

func exitError(err error) {
	logger.Error(err.Error())
	os.Exit(1)
}
