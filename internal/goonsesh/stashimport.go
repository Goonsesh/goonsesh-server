package goonsesh

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"gopkg.in/yaml.v2"

	// registers the "sqlite3ex" driver Stash's own database code uses
	_ "github.com/stashapp/stash/pkg/sqlite"
)

// Bringing an existing Stash library over. Many members already run Stash; the setup screen offers
// to reuse what it already knows — folders, scenes, tags, performers, covers — instead of scanning
// from zero. The Stash install is never changed: its database is COPIED (a consistent snapshot, so
// Stash may even keep running), and the copy is what Goonsesh Server then migrates and uses. The
// pictures, covers and previews Stash already made come along as Goonsesh Server's OWN files
// (TakeOverFiles): the same data on disk where that is possible, a copy where it is not — so that
// replacing a cover or cleaning up here never takes a file away from Stash.

// StashInstall is what the setup screen shows about an existing Stash.
type StashInstall struct {
	// KindStash, KindServer: a Goonsesh Server folder (serverfolder.go), used where it is, or
	// KindRemote: a Stash on another computer (stashremote.go).
	Kind            string        `json:"kind"`
	ConfigFile      string        `json:"configFile"`
	Location        string        `json:"location"` // the folder, home shortened to ~, for display
	Folders         []StashFolder `json:"folders"`
	DatabaseFile    string        `json:"-"`
	GeneratedDir    string        `json:"-"`
	BlobsDir        string        `json:"-"`
	ScrapersDir     string        `json:"-"`
	PluginsDir      string        `json:"-"`
	BlobsInDatabase bool          `json:"-"`
	Scenes          int           `json:"scenes"` // -1 when the database could not be read
	// The database's schema version, 0 when unknown: a Stash newer than this server cannot be read.
	SchemaVersion uint `json:"-"`
	// What the Stash config says beyond its folders and is kept (stashSettingsKept).
	Settings map[string]interface{} `json:"-"`
	// KindRemote: where it is asked.
	Remote *RemoteStash `json:"-"`
}

type StashFolder struct {
	Path string `json:"path"`
	// The folder is not on this computer under that name: Stash runs in a container, or the drive
	// has another name here. The setup screen asks where it is.
	Missing      bool `json:"missing"`
	ExcludeVideo bool `json:"-"`
	ExcludeImage bool `json:"-"`
}

var (
	stashLocationMu sync.RWMutex
	stashLocation   string // a folder the member pointed the setup screen at
)

// SetStashLocation points the search at a folder the member chose — where Stash keeps its
// config.yml when that is not ~/.stash: beside stash-win.exe, a folder given to a container. It
// answers the install found there, or nil (and the search stays as it was).
func SetStashLocation(dir string) *StashInstall {
	if strings.TrimSpace(dir) == "" { // forget the chosen folder
		stashLocationMu.Lock()
		stashLocation = ""
		stashLocationMu.Unlock()
		return nil
	}
	dir = filepath.Clean(strings.TrimSpace(dir))
	if !filepath.IsAbs(dir) {
		return nil
	}
	// A Goonsesh Server folder: this server's library from an earlier install or another computer.
	// Before a config.yml beside it, as FindStashInstall reads it: the one in the data folder names
	// the library in use, which may be another one by now.
	install, err := readServerFolder(dir)
	for _, candidate := range stashConfigsIn(dir) {
		if err == nil {
			break
		}
		install, err = readStashInstall(candidate)
	}
	if err != nil {
		return nil
	}
	stashLocationMu.Lock()
	stashLocation = dir
	stashLocationMu.Unlock()
	return install
}

// stashConfigsIn: the config file in a folder, or where a folder usually keeps it — the member may
// pick their home (".stash" is hidden in a folder list) or the folder holding a container's volumes.
func stashConfigsIn(dir string) []string {
	return []string{
		filepath.Join(dir, "config.yml"),
		filepath.Join(dir, ".stash", "config.yml"),
		filepath.Join(dir, "config", "config.yml"),
	}
}

// stashConfigCandidates are where Stash keeps its config: the folder the member chose, Stash's own
// STASH_CONFIG_FILE, then ~/.stash. GOONSESH_STASH_CONFIG points the search of what nobody chose
// somewhere else alone (tests).
func stashConfigCandidates() []string {
	var out []string
	stashLocationMu.RLock()
	if stashLocation != "" {
		out = append(out, stashConfigsIn(stashLocation)...)
	}
	stashLocationMu.RUnlock()
	if v := os.Getenv("GOONSESH_STASH_CONFIG"); v != "" {
		return append(out, v)
	}
	if v := os.Getenv("STASH_CONFIG_FILE"); v != "" {
		out = append(out, v)
	}
	if home, err := os.UserHomeDir(); err == nil {
		out = append(out, filepath.Join(home, ".stash", "config.yml"))
	}
	return out
}

// stashSettingsKept is what a Stash config says that still means the same here: what to leave out
// of a scan, which files count, how generated files are named (or the previews Stash made would not
// be found), where metadata is looked up, and the plugins' settings. Paths, ports and keys of the
// Stash server itself are not among them; its sign-in is (a library that asked for a password keeps
// asking).
var stashSettingsKept = []string{
	"exclude", "image_exclude", "video_extensions", "image_extensions", "gallery_extensions",
	"create_galleries_from_folders", "gallery_cover_regex", "write_image_thumbnails",
	"create_image_clip_from_videos", "calculate_md5", "video_file_naming_algorithm",
	"parallel_tasks", "sequential_scanning", "preview_audio", "preview_preset",
	"preview_segment_duration", "preview_segments", "preview_exclude_start", "preview_exclude_end",
	"use_custom_sprite_interval", "sprite_interval", "minimum_sprites", "maximum_sprites", "sprite_screenshot_width",
	"stash_boxes", "scraper_user_agent", "scraper_cert_check", "scraper_cdp_path",
	"scraper_exclude_tag_patterns", "scrapers", "plugins", "username", "password",
}

// plainYAML turns what yaml.v2 reads (maps keyed by interface{}) into what a config can hold.
func plainYAML(value interface{}) interface{} {
	switch v := value.(type) {
	case map[interface{}]interface{}:
		out := make(map[string]interface{}, len(v))
		for key, item := range v {
			out[fmt.Sprint(key)] = plainYAML(item)
		}
		return out
	case []interface{}:
		out := make([]interface{}, len(v))
		for i, item := range v {
			out[i] = plainYAML(item)
		}
		return out
	}
	return value
}

// FindStashInstall returns the first Stash install with a readable config and database, or nil.
func FindStashInstall() *StashInstall {
	stashLocationMu.RLock()
	chosen := stashLocation
	stashLocationMu.RUnlock()
	if chosen != "" {
		if install, err := readServerFolder(chosen); err == nil {
			return install
		}
	}
	for _, candidate := range stashConfigCandidates() {
		if install, err := readStashInstall(candidate); err == nil && !install.Empty() {
			return install
		}
	}
	return nil
}

// Empty: a Stash that was installed and never given a folder or a scene. Offering to bring it over
// would bring nothing; the member chooses their folders instead. (One they point at by hand is still
// taken: they asked for it.)
func (s *StashInstall) Empty() bool {
	return len(s.Folders) == 0 && s.Scenes <= 0
}

func readStashInstall(configFile string) (*StashInstall, error) {
	raw, err := os.ReadFile(configFile)
	if err != nil {
		return nil, err
	}
	var cfg map[string]interface{}
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return nil, err
	}
	dir := filepath.Dir(configFile)
	// A path as the config writes it. Stash in a container writes the container's paths
	// ("/generated", "/root/.stash/stash-go.sqlite"): what is not there under that name is looked for
	// by its last part beside the config file, then beside the config file's folder — where the
	// usual volume layout keeps it.
	resolve := func(key, fallback string) string {
		value, _ := cfg[key].(string)
		if value == "" {
			value = fallback
		}
		if !filepath.IsAbs(value) {
			return filepath.Join(dir, value)
		}
		if _, err := os.Stat(value); err == nil {
			return value
		}
		for _, elsewhere := range []string{filepath.Join(dir, filepath.Base(value)), filepath.Join(filepath.Dir(dir), filepath.Base(value))} {
			if _, err := os.Stat(elsewhere); err == nil {
				return elsewhere
			}
		}
		return value
	}
	install := &StashInstall{
		Kind:            KindStash,
		ConfigFile:      configFile,
		Location:        displayPath(dir),
		DatabaseFile:    resolve("database", "stash-go.sqlite"),
		GeneratedDir:    resolve("generated", "generated"),
		BlobsDir:        resolve("blobs_path", "blobs"),
		ScrapersDir:     resolve("scrapers_path", "scrapers"),
		PluginsDir:      resolve("plugins_path", "plugins"),
		BlobsInDatabase: strings.EqualFold(fmt.Sprint(cfg["blobs_storage"]), "DATABASE"),
		Scenes:          -1,
		Settings:        map[string]interface{}{},
		// A list, also when the config names no folder: the setup window read null as one and
		// stopped (Windows, 2026-12-01: an empty Stash in ~/.stash left it on its loading circle).
		Folders: []StashFolder{},
	}
	for _, key := range stashSettingsKept {
		if value, ok := cfg[key]; ok && value != nil {
			install.Settings[key] = plainYAML(value)
		}
	}
	// Only task defaults, never unrelated UI state or destructive task defaults.
	for _, path := range []string{"ui.taskDefaults.scan", "ui.taskDefaults.generate", "defaults.scan_task", "defaults.generate_task"} {
		var value any = cfg
		for _, key := range strings.Split(path, ".") {
			switch m := value.(type) {
			case map[string]any:
				value = m[key]
			case map[any]any:
				value = m[key]
			default:
				value = nil
			}
		}
		if task, ok := value.(map[any]any); ok {
			install.Settings[path] = plainYAML(task)
		}
	}
	if list, ok := cfg["stash"].([]interface{}); ok {
		for _, entry := range list {
			m, ok := entry.(map[interface{}]interface{})
			if !ok {
				continue
			}
			path, _ := m["path"].(string)
			if path == "" {
				continue
			}
			excludeVideo, _ := m["excludevideo"].(bool)
			excludeImage, _ := m["excludeimage"].(bool)
			info, err := os.Stat(path)
			install.Folders = append(install.Folders, StashFolder{
				Path: path, Missing: err != nil || !info.IsDir(), ExcludeVideo: excludeVideo, ExcludeImage: excludeImage,
			})
		}
	}
	if _, err := os.Stat(install.DatabaseFile); err != nil {
		return nil, fmt.Errorf("no Stash database at %s", install.DatabaseFile)
	}
	if db, err := sql.Open("sqlite3ex", "file:"+install.DatabaseFile+"?mode=ro"); err == nil {
		var n int
		if db.QueryRow("SELECT COUNT(*) FROM scenes").Scan(&n) == nil {
			install.Scenes = n
		}
		var version uint
		if db.QueryRow("SELECT version FROM schema_migrations").Scan(&version) == nil {
			install.SchemaVersion = version
		}
		db.Close()
	}
	return install, nil
}

func displayPath(path string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if rel, err := filepath.Rel(home, path); err == nil && !strings.HasPrefix(rel, "..") {
			return filepath.Join("~", rel)
		}
	}
	return path
}

// CopyStashDatabase writes a consistent copy of the Stash database to dest (VACUUM INTO: a snapshot
// even while Stash is running, compacted on the way). dest must not exist yet.
func CopyStashDatabase(src, dest string) error {
	if same, _ := sameFile(src, dest); same {
		return errors.New("that is this server's own database")
	}
	if _, err := os.Stat(dest); err == nil {
		return errors.New("a database already exists at " + dest)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	db, err := sql.Open("sqlite3ex", "file:"+src+"?mode=ro")
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.Exec("VACUUM INTO ?", dest); err != nil {
		return fmt.Errorf("copying the Stash database: %w", err)
	}
	return nil
}

// RemoveDatabase deletes a database file and what SQLite keeps beside it: what an import that did
// not finish left behind, so that the next try starts clean.
func RemoveDatabase(path string) {
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(path + suffix)
	}
}

// SettleDatabase writes what a closed database still has in its log into the file itself, so the one
// file can be moved.
func SettleDatabase(path string) error {
	db, err := sql.Open("sqlite3ex", "file:"+path+"?_busy_timeout=5000")
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		return err
	}
	_, err = db.Exec("PRAGMA journal_mode = DELETE")
	return err
}

// SameFile: both paths lead to one file.
func SameFile(a, b string) bool {
	same, err := sameFile(a, b)
	return err == nil && same
}

func sameFile(a, b string) (bool, error) {
	infoA, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	infoB, err := os.Stat(b)
	if err != nil {
		return false, err
	}
	return os.SameFile(infoA, infoB), nil
}

// TakeOverFiles gives dest everything under src as files of its own: a hard link where the two are
// on one drive (no time, no space — and deleting or replacing the file here leaves Stash's untouched,
// since both only ever replace such a file, never write into it), a copy where they are not. src is
// only read. What is already in dest stays. progress is called with the files done and their total;
// it answers false to stop. A file that cannot be taken is skipped — a missing preview is made again.
func TakeOverFiles(src, dest string, progress func(done, total int) bool) (taken int, err error) {
	if info, statErr := os.Stat(src); statErr != nil || !info.IsDir() {
		return 0, nil // nothing to take
	}
	if same, _ := sameFile(src, dest); same {
		return 0, nil
	}
	var files []string
	_ = filepath.WalkDir(src, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if entry != nil && entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type().IsRegular() {
			files = append(files, path)
		}
		return nil
	})
	linking := true
	for i, path := range files {
		if progress != nil && i%200 == 0 && !progress(i, len(files)) {
			return taken, errors.New("stopped")
		}
		rel, relErr := filepath.Rel(src, path)
		if relErr != nil {
			continue
		}
		target := filepath.Join(dest, rel)
		if _, statErr := os.Lstat(target); statErr == nil {
			continue
		}
		if mkErr := os.MkdirAll(filepath.Dir(target), 0o755); mkErr != nil {
			return taken, mkErr
		}
		if linking {
			if linkErr := os.Link(path, target); linkErr == nil {
				taken++
				continue
			}
			linking = false // another drive, or a file system without links: copy from here on
		}
		if copyErr := copyFile(path, target); copyErr != nil {
			if errors.Is(copyErr, errNoSpace) {
				return taken, copyErr
			}
			continue
		}
		taken++
	}
	if progress != nil {
		progress(len(files), len(files))
	}
	return taken, nil
}

var errNoSpace = errors.New("the drive is full")

func copyFile(src, dest string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dest + ".part"
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(tmp)
		if isNoSpace(err) {
			return errNoSpace
		}
		return err
	}
	return os.Rename(tmp, dest)
}
