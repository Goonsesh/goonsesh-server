//go:build darwin

package screen

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
)

// macOS: the app carries Goonsesh.saver in its Resources (package-macos.sh); installing it is a
// copy into ~/Library/Screen Savers, where System Settings lists it. Choosing it there is the
// member's one click: since macOS 14 the choice lives in the wallpaper store, which no app should
// write. When it starts is set there too.

const saverIdlePlace = "system"

const saverBundleName = "Goonsesh.saver"

func saverSupport() string {
	if saverSource() == "" {
		return "no-saver-in-this-build"
	}
	return ""
}

// saverSource is the bundle inside this app, "" when this build has none (a bare binary).
func saverSource() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	src := filepath.Join(filepath.Dir(exe), "..", "Resources", saverBundleName)
	if info, err := os.Stat(src); err != nil || !info.IsDir() {
		return ""
	}
	return filepath.Clean(src)
}

func saverTarget() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "Screen Savers", saverBundleName), nil
}

func installSaver(string, int) error {
	src := saverSource()
	dst, err := saverTarget()
	if err != nil {
		return err
	}
	// The same bundle is there already: nothing to do. A newer app brings a newer one.
	if have, want := treeDigest(dst), treeDigest(src); have != "" && have == want {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp := dst + ".new"
	_ = os.RemoveAll(tmp)
	if err := copyTree(src, tmp); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	_ = os.RemoveAll(dst)
	return os.Rename(tmp, dst)
}

func removeSaver(string) error {
	dst, err := saverTarget()
	if err != nil {
		return err
	}
	if err := os.RemoveAll(dst); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func saverChosen(string) (bool, bool) { return false, false }

func openSaverSettings() error {
	return exec.Command("open", "x-apple.systempreferences:com.apple.ScreenSaver-Settings.extension").Run()
}

// treeDigest is one hash over a bundle's paths and contents, "" when it is not there.
func treeDigest(root string) string {
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return ""
	}
	sum := sha256.New()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		sum.Write([]byte(rel + "\x00"))
		if d.Type().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			sum.Write(data)
		}
		return nil
	})
	if err != nil {
		return ""
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// copyTree copies a bundle: folders, files with their modes, symlinks as links.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return os.MkdirAll(target, info.Mode().Perm()|0o700)
		case info.Mode()&fs.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		default:
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			return os.WriteFile(target, data, info.Mode().Perm())
		}
	})
}

// saverRunning: macOS shows a screen saver in ScreenSaverEngine (the .saver itself runs in
// legacyScreenSaver since macOS 14), which runs only while one is on.
func saverRunning() bool {
	for _, name := range []string{"ScreenSaverEngine", "legacyScreenSaver"} {
		if exec.Command("/usr/bin/pgrep", "-x", name).Run() == nil {
			return true
		}
	}
	return false
}
