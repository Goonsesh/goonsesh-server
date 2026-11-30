package goonsesh

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

const macAppName = "Goonsesh Server.app"

func selfUpdateFileName() string { return "goonsesh-server-update.dmg" }

// macBundle is the .app this process runs from: …/Goonsesh Server.app/Contents/MacOS/goonsesh-server.
func macBundle(executable string) string {
	bundle := filepath.Dir(filepath.Dir(filepath.Dir(executable)))
	if !strings.HasSuffix(bundle, ".app") || filepath.Base(filepath.Dir(executable)) != "MacOS" {
		return ""
	}
	return bundle
}

// selfUpdateImpossible says why this app cannot replace itself, "" when it can. An app opened
// straight from a download macOS runs from a hidden read-only copy (App Translocation): there is
// nothing to replace there.
func selfUpdateImpossible() string {
	bundle := macBundle(started.path)
	switch {
	case bundle == "":
		return "it is not running from an app"
	case strings.Contains(bundle, "/AppTranslocation/"):
		return "move it into Applications first"
	}
	// The helper renames the app within its folder.
	probe, err := os.CreateTemp(filepath.Dir(bundle), ".goonsesh-update-*")
	if err != nil {
		return "the folder it lies in cannot be written to"
	}
	probe.Close()
	os.Remove(probe.Name())
	return ""
}

// The helper: waits for the app to end (a minute at most), copies the new app out of the disk
// image beside the old one, swaps them, and opens what is there — the old app, if anything failed
// before the swap.
const macInstallScript = `#!/bin/sh
PID="$1"; DMG="$2"; APP="$3"; NAME="$4"
n=0; while kill -0 "$PID" 2>/dev/null && [ "$n" -lt 120 ]; do sleep 0.5; n=$((n+1)); done
MNT="$(mktemp -d)"
if hdiutil attach -quiet -nobrowse -readonly -mountpoint "$MNT" "$DMG" && [ -d "$MNT/$NAME" ]; then
  rm -rf "$APP.new" "$APP.old"
  if ditto "$MNT/$NAME" "$APP.new" && mv "$APP" "$APP.old"; then
    if mv "$APP.new" "$APP"; then rm -rf "$APP.old"; else mv "$APP.old" "$APP"; fi
  fi
fi
hdiutil detach -quiet "$MNT" 2>/dev/null
rm -rf "$APP.new" "$MNT" "$DMG" "$0"
open "$APP"
`

func startInstaller(dmg string) error {
	bundle := macBundle(started.path)
	if bundle == "" {
		return errors.New("not running from an app")
	}
	script := filepath.Join(os.TempDir(), "goonsesh-server-update.sh")
	if err := os.WriteFile(script, []byte(macInstallScript), 0o700); err != nil {
		return err
	}
	cmd := exec.Command("/bin/sh", script, strconv.Itoa(os.Getpid()), dmg, bundle, macAppName)
	// Its own session: it goes on when this process ends.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		os.Remove(script)
		return err
	}
	return cmd.Process.Release()
}

// UseInstalledUpdate is Linux's (selfupdate_linux.go): here the helper replaces the app itself.
func UseInstalledUpdate(string) {}

func updateRuns() {}
