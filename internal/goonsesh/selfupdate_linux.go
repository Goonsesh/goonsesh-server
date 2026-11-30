//go:build linux

package goonsesh

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

// Linux installs a newer Goonsesh Server without the package manager and without an administrator.
//
// The installed program (/opt/goonsesh-server from the .deb, or wherever the server package was
// unpacked) belongs to root or is simply left alone. A newer package — the same file a member would
// download, checked against the sum goonsesh.com names — is unpacked into the server's own folder,
// <data>/program/<n>/, and this process becomes the program in it (StartAgain: the same process,
// the same session, the same service). At every later start the installed program looks there
// first and becomes the newer one (UseInstalledUpdate).
//
// The installed program stays the way back. A package installed by hand after that (the file at
// the installed program's place is another one than when the update was made) is what the member
// wants: the update is dropped. So is one that does not get through its first minute three times
// in a row.

const (
	linuxProgramDir   = "program"
	linuxProgramNote  = "current.json"
	linuxProgramName  = "goonsesh-server"
	linuxLauncherEnv  = "GOONSESH_INSTALLED_PROGRAM" // set in the updated program: where the installed one is
	linuxProgramTries = 3
)

// linuxUpdate is the note beside the unpacked program.
type linuxUpdate struct {
	Program      string `json:"program"`      // the updated program
	Launcher     string `json:"launcher"`     // the installed program it was made from
	LauncherSize int64  `json:"launcherSize"` // …as it was then
	LauncherTime int64  `json:"launcherTime"`
	Tries        int    `json:"tries"` // starts that have not reached their first minute yet
}

var linuxData string // the server's folder, as main said it

func selfUpdateFileName() string { return "goonsesh-server-update.pkg" }

func selfUpdateImpossible() string {
	if linuxData == "" {
		return "its own folder is not known"
	}
	tool := "tar"
	if LinuxPackage == "linux" {
		tool = "dpkg-deb"
	}
	if _, err := exec.LookPath(tool); err != nil {
		return "this system has no " + tool
	}
	return ""
}

func linuxNotePath() string { return filepath.Join(linuxData, linuxProgramDir, linuxProgramNote) }

func readLinuxUpdate() *linuxUpdate {
	raw, err := os.ReadFile(linuxNotePath())
	if err != nil {
		return nil
	}
	var note linuxUpdate
	if json.Unmarshal(raw, &note) != nil || note.Program == "" || note.Launcher == "" {
		return nil
	}
	return &note
}

func writeLinuxUpdate(note *linuxUpdate) error {
	raw, err := json.Marshal(note)
	if err != nil {
		return err
	}
	path := linuxNotePath()
	if err := os.WriteFile(path+".tmp", raw, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// dropLinuxUpdate forgets the update: the installed program runs again, and may update itself anew.
func dropLinuxUpdate() {
	_ = os.RemoveAll(filepath.Join(linuxData, linuxProgramDir))
	_ = os.Remove(filepath.Join(linuxData, selfUpdateInstalledFile))
}

// launcherUnchanged says whether the installed program is still the one the update was made from.
func launcherUnchanged(note *linuxUpdate) bool {
	info, err := os.Stat(note.Launcher)
	return err == nil && info.Size() == note.LauncherSize && info.ModTime().UnixNano() == note.LauncherTime
}

// UseInstalledUpdate becomes the newer program this server installed for itself, if there is one.
// Called first thing in main, after RememberStart. It returns in every other case: no update, the
// update is this very process, or it was dropped.
func UseInstalledUpdate(dataDir string) {
	linuxData = dataDir
	if dataDir == "" || started.path == "" {
		return
	}
	if os.Getenv(linuxLauncherEnv) != "" {
		return // this is the updated program
	}
	note := readLinuxUpdate()
	if note == nil {
		return
	}
	program, err := os.Stat(note.Program)
	usable := err == nil && program.Mode().IsRegular() && program.Mode()&0o111 != 0
	if !usable || note.Launcher != started.path || !launcherUnchanged(note) || note.Tries >= linuxProgramTries ||
		os.Getenv(selfUpdateOffEnv) != "" {
		dropLinuxUpdate()
		return
	}
	note.Tries++
	if writeLinuxUpdate(note) != nil {
		return
	}
	env := append(append([]string(nil), started.env...), linuxLauncherEnv+"="+started.path)
	// Only comes back when it could not be started: this program runs, as before.
	_ = syscall.Exec(note.Program, started.args, env)
}

// updateRuns notes that the updated program got through its first minute.
func updateRuns() {
	if linuxData == "" || os.Getenv(linuxLauncherEnv) == "" {
		return
	}
	if note := readLinuxUpdate(); note != nil && note.Tries != 0 {
		note.Tries = 0
		_ = writeLinuxUpdate(note)
	}
}

// unpackLinuxPackage unpacks a package into dir and returns the program in it.
func unpackLinuxPackage(file, dir string) (string, error) {
	var cmd *exec.Cmd
	inside := filepath.Join(dir, "goonsesh-server", linuxProgramName) // the server package
	if LinuxPackage == "linux" {
		cmd = exec.Command("dpkg-deb", "-x", file, dir)
		inside = filepath.Join(dir, "opt", "goonsesh-server", linuxProgramName)
	} else {
		cmd = exec.Command("tar", "-xzf", file, "-C", dir)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("the package could not be unpacked: %v %s", err, out)
	}
	info, err := os.Stat(inside)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		return "", errors.New("the package has no program in it")
	}
	return inside, nil
}

// startInstaller unpacks the package beside the server's data and makes StartAgain start the
// program in it. The process goes on until the caller stops the server and starts again.
func startInstaller(file string) error {
	defer os.Remove(file)
	launcher := os.Getenv(linuxLauncherEnv)
	if launcher == "" {
		launcher = started.path
	}
	installed, err := os.Stat(launcher)
	if err != nil {
		return err
	}
	root := filepath.Join(linuxData, linuxProgramDir)
	dir := filepath.Join(root, strconv.FormatInt(time.Now().Unix(), 10))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	program, err := unpackLinuxPackage(file, dir)
	if err != nil {
		os.RemoveAll(dir)
		return err
	}
	note := &linuxUpdate{Program: program, Launcher: launcher, LauncherSize: installed.Size(),
		LauncherTime: installed.ModTime().UnixNano(), Tries: 1}
	if err := writeLinuxUpdate(note); err != nil {
		os.RemoveAll(dir)
		return err
	}
	// The versions before it: gone, but for the one this process still runs from.
	if entries, err := os.ReadDir(root); err == nil {
		for _, entry := range entries {
			old := filepath.Join(root, entry.Name())
			if entry.IsDir() && old != dir && !goonseshWithin(started.path, old) {
				os.RemoveAll(old)
			}
		}
	}
	started.path = program
	if os.Getenv(linuxLauncherEnv) == "" {
		started.env = append(started.env, linuxLauncherEnv+"="+launcher)
	}
	return nil
}

func goonseshWithin(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !filepath.IsAbs(rel) && (len(rel) < 3 || rel[:3] != "../")
}
