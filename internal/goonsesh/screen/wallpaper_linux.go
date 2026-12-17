//go:build linux

package screen

import (
	"net/url"
	"os"
	"os/exec"
	"strings"
)

// Linux has no one background: each desktop keeps its own setting. The app runs inside the
// member's session, so the desktop's own tools reach it. Supported: GNOME and what builds on it
// (Ubuntu, Budgie, Pantheon), Cinnamon, MATE, KDE Plasma (5.24+), Xfce.

type linuxDesktop string

const (
	desktopGNOME    linuxDesktop = "gnome"
	desktopCinnamon linuxDesktop = "cinnamon"
	desktopMATE     linuxDesktop = "mate"
	desktopKDE      linuxDesktop = "kde"
	desktopXfce     linuxDesktop = "xfce"
)

func detectDesktop() linuxDesktop {
	names := strings.ToLower(os.Getenv("XDG_CURRENT_DESKTOP") + ":" + os.Getenv("DESKTOP_SESSION"))
	has := func(tool string) bool { _, err := exec.LookPath(tool); return err == nil }
	switch {
	case strings.Contains(names, "cinnamon"):
		if has("gsettings") {
			return desktopCinnamon
		}
	case strings.Contains(names, "mate"):
		if has("gsettings") {
			return desktopMATE
		}
	case strings.Contains(names, "kde") || strings.Contains(names, "plasma"):
		if has("plasma-apply-wallpaperimage") {
			return desktopKDE
		}
	case strings.Contains(names, "xfce"):
		if has("xfconf-query") {
			return desktopXfce
		}
	case strings.Contains(names, "gnome") || strings.Contains(names, "ubuntu") || strings.Contains(names, "unity") ||
		strings.Contains(names, "budgie") || strings.Contains(names, "pantheon"):
		if has("gsettings") {
			return desktopGNOME
		}
	}
	return ""
}

func wallpaperSupport() string {
	if detectDesktop() == "" {
		return "desktop-not-supported"
	}
	return ""
}

// The Linux app has no screen saver (GNOME has none to plug into).
const saverIdlePlace = ""

func saverSupport() string { return "not-on-linux" }

func installSaver(string, int) error  { return ErrUnsupported }
func removeSaver(string) error        { return nil }
func saverChosen(string) (bool, bool) { return false, false }
func openSaverSettings() error        { return ErrUnsupported }
func saverShowing() bool              { return false }

func run(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).Output()
	return strings.TrimSpace(string(out)), err
}

func fileURI(path string) string {
	return (&url.URL{Scheme: "file", Path: path}).String()
}

// gsettingsString reads a string key: gsettings prints it quoted ('…').
func gsettingsString(schema, key string) (string, bool) {
	out, err := run("gsettings", "get", schema, key)
	if err != nil {
		return "", false
	}
	return strings.Trim(out, "'"), true
}

func supportsPerScreen() bool { return detectDesktop() == desktopGNOME }
func setPerScreen(paths []string) error {
	if !supportsPerScreen() {
		return ErrUnsupported
	}
	return setGNOMEWallpaper(paths[0], "spanned")
}
func setWallpaper(path string) error {
	switch detectDesktop() {
	case desktopGNOME:
		return setGNOMEWallpaper(path, "zoom")
	case desktopCinnamon:
		_, _ = run("gsettings", "set", "org.cinnamon.desktop.background", "picture-options", "zoom")
		_, err := run("gsettings", "set", "org.cinnamon.desktop.background", "picture-uri", fileURI(path))
		return err
	case desktopMATE:
		_, _ = run("gsettings", "set", "org.mate.background", "picture-options", "zoom")
		_, err := run("gsettings", "set", "org.mate.background", "picture-filename", path)
		return err
	case desktopKDE:
		_, err := run("plasma-apply-wallpaperimage", path)
		return err
	case desktopXfce:
		props, err := xfceImageProps()
		if err != nil {
			return err
		}
		for _, prop := range props {
			if _, err := run("xfconf-query", "-c", "xfce4-desktop", "-p", prop, "-s", path); err != nil {
				return err
			}
		}
		return nil
	}
	return ErrUnsupported
}

// xfceImageProps are Xfce's per-monitor, per-workspace "last-image" settings.
func xfceImageProps() ([]string, error) {
	out, err := run("xfconf-query", "-c", "xfce4-desktop", "-l")
	if err != nil {
		return nil, err
	}
	var props []string
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); strings.HasSuffix(line, "/last-image") {
			props = append(props, line)
		}
	}
	if len(props) == 0 {
		props = []string{"/backdrop/screen0/monitor0/workspace0/last-image"}
	}
	return props, nil
}

func currentWallpaper() map[string]string {
	values := map[string]string{}
	switch detectDesktop() {
	case desktopGNOME:
		for _, key := range []string{"picture-uri", "picture-uri-dark", "picture-options"} {
			if v, ok := gsettingsString("org.gnome.desktop.background", key); ok {
				values[key] = v
			}
		}
	case desktopCinnamon:
		for _, key := range []string{"picture-uri", "picture-options"} {
			if v, ok := gsettingsString("org.cinnamon.desktop.background", key); ok {
				values[key] = v
			}
		}
	case desktopMATE:
		for _, key := range []string{"picture-filename", "picture-options"} {
			if v, ok := gsettingsString("org.mate.background", key); ok {
				values[key] = v
			}
		}
	case desktopXfce:
		if props, err := xfceImageProps(); err == nil {
			for _, prop := range props {
				if v, err := run("xfconf-query", "-c", "xfce4-desktop", "-p", prop); err == nil {
					values[prop] = v
				}
			}
		}
	}
	// KDE Plasma keeps it in its own script store, which cannot be read back simply: not restored.
	return values
}

func restoreWallpaper(values map[string]string) error {
	desktop := detectDesktop()
	schema := map[linuxDesktop]string{
		desktopGNOME: "org.gnome.desktop.background", desktopCinnamon: "org.cinnamon.desktop.background",
		desktopMATE: "org.mate.background",
	}[desktop]
	if schema != "" {
		for key, value := range values {
			if _, err := run("gsettings", "set", schema, key, value); err != nil {
				return err
			}
		}
		return nil
	}
	if desktop == desktopXfce {
		for prop, value := range values {
			if strings.HasPrefix(prop, "/backdrop/") {
				_, _ = run("xfconf-query", "-c", "xfce4-desktop", "-p", prop, "-s", value)
			}
		}
	}
	return nil
}

// wallpaperPath is the picture the desktop shows now, as a path ("" when it cannot be read).
func wallpaperPath() string {
	values := currentWallpaper()
	for _, key := range []string{"picture-uri", "picture-filename"} {
		if v := values[key]; v != "" {
			if u, err := url.Parse(v); err == nil && u.Scheme == "file" {
				return u.Path
			}
			return v
		}
	}
	for key, v := range values {
		if strings.HasPrefix(key, "/backdrop/") {
			return v
		}
	}
	return ""
}

// One background setting per desktop session: nothing is left behind elsewhere.
func scrubWallpaper(string) (int, error) { return 0, nil }

func clearOverlay() {}

func setGNOMEWallpaper(path, style string) error {
	const schema = "org.gnome.desktop.background"
	if _, err := run("gsettings", "set", schema, "picture-options", style); err != nil {
		return err
	}
	if _, err := run("gsettings", "set", schema, "picture-uri", fileURI(path)); err != nil {
		return err
	}
	// Since GNOME 42 the dark style has its own picture; without it nothing changes in dark mode.
	_, _ = run("gsettings", "set", schema, "picture-uri-dark", fileURI(path))
	return nil
}
