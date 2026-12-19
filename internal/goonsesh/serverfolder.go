package goonsesh

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v2"
)

// A Goonsesh Server folder (the "Goonsesh Server" folder the library's files go to, storage.go) is
// a library of its own: the member removes the app and sets it up again, or copies the folder to
// another computer, and the setup takes it as it is. Nothing is copied: the
// database, previews and pictures stay in it and are used there.
//
// What the folder alone does not say (which folders the library is made of, what a scan leaves out)
// lives in config.yml in the data folder. So the folder keeps a copy of it, LibraryFileName, written
// whenever the config is (WriteLibraryFile). A folder from before that has none: its library folders
// are then read from the database.

const (
	KindStash  = "stash"
	KindServer = "goonsesh"

	// ServerDatabaseName is the database's name in a Goonsesh Server folder.
	ServerDatabaseName = "goonsesh-server.sqlite"
	// LibraryFileName is the folder's copy of the library's part of config.yml.
	LibraryFileName = "goonsesh-library.yml"
)

// serverFolderIn: the Goonsesh Server folder at dir, or in it (the member chose the folder that
// holds it), "" when there is none.
func serverFolderIn(dir string) string {
	for _, candidate := range []string{dir, filepath.Join(dir, StorageFolderName)} {
		if info, err := os.Stat(filepath.Join(candidate, ServerDatabaseName)); err == nil && info.Mode().IsRegular() {
			return candidate
		}
	}
	return ""
}

// readServerFolder reads the Goonsesh Server folder at (or in) dir.
func readServerFolder(dir string) (*StashInstall, error) {
	root := serverFolderIn(filepath.Clean(dir))
	if root == "" {
		return nil, errors.New("no Goonsesh Server folder there")
	}
	var install *StashInstall
	if _, err := os.Stat(filepath.Join(root, LibraryFileName)); err == nil {
		read, err := readStashInstall(filepath.Join(root, LibraryFileName))
		if err != nil {
			return nil, err
		}
		install = read
	} else {
		install = &StashInstall{
			ConfigFile:   "",
			Location:     displayPath(root),
			DatabaseFile: filepath.Join(root, ServerDatabaseName),
			GeneratedDir: filepath.Join(root, "generated"),
			BlobsDir:     filepath.Join(root, "blobs"),
			Scenes:       -1,
			Settings:     map[string]interface{}{},
			Folders:      []StashFolder{},
		}
		install.BlobsInDatabase = !isDir(install.BlobsDir)
		readDatabaseFacts(install)
		install.Folders = libraryRootsIn(install.DatabaseFile)
	}
	install.Kind = KindServer
	install.Location = displayPath(root)
	return install, nil
}

// ServerFolderRoot is the Goonsesh Server folder an install of KindServer is.
func (s *StashInstall) ServerFolderRoot() string {
	return filepath.Dir(s.DatabaseFile)
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// readDatabaseFacts: the scenes and the schema version, read only.
func readDatabaseFacts(install *StashInstall) {
	db, err := sql.Open("sqlite3ex", "file:"+install.DatabaseFile+"?mode=ro")
	if err != nil {
		return
	}
	defer db.Close()
	var n int
	if db.QueryRow("SELECT COUNT(*) FROM scenes").Scan(&n) == nil {
		install.Scenes = n
	}
	var version uint
	if db.QueryRow("SELECT version FROM schema_migrations").Scan(&version) == nil {
		install.SchemaVersion = version
	}
}

// DatabaseSchema is the schema version of a library's database, 0 when it is none.
func DatabaseSchema(database string) uint {
	install := &StashInstall{DatabaseFile: database}
	readDatabaseFacts(install)
	return install.SchemaVersion
}

// WritePreviousLibrary notes beside a library that was put aside what its database does not say (its
// folders, where its pictures and previews are), so it can be chosen again like any Goonsesh Server
// folder.
func WritePreviousLibrary(dir string, settings map[string]any) error {
	raw, err := yaml.Marshal(settings)
	if err != nil {
		return err
	}
	header := []byte("# The library this Goonsesh Server had before it was set up again. Choose this folder in the\n# setup to use it again.\n")
	return os.WriteFile(filepath.Join(dir, LibraryFileName), append(header, raw...), 0o644)
}

// libraryRootsIn: the library folders a database knows: its folders without a parent (a scan gives
// every folder under a library folder its parent, the library folder none), zips' insides aside.
func libraryRootsIn(database string) []StashFolder {
	out := []StashFolder{}
	db, err := sql.Open("sqlite3ex", "file:"+database+"?mode=ro")
	if err != nil {
		return out
	}
	defer db.Close()
	rows, err := db.Query("SELECT path FROM folders WHERE parent_folder_id IS NULL AND zip_file_id IS NULL ORDER BY path")
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var path string
		if rows.Scan(&path) != nil || path == "" {
			continue
		}
		out = append(out, StashFolder{Path: path, Missing: !isDir(path)})
	}
	return out
}

// WriteLibraryFile keeps the Goonsesh Server folder's copy of the library's part of the config
// (configYAML, as config.yml holds it; configDir its folder). Only when the database is in a folder
// of its own: in the data folder, config.yml is beside it already.
func WriteLibraryFile(configYAML []byte, configDir string) error {
	var cfg map[string]interface{}
	if err := yaml.Unmarshal(configYAML, &cfg); err != nil {
		return err
	}
	database, _ := cfg["database"].(string)
	if database == "" {
		return nil
	}
	if !filepath.IsAbs(database) {
		database = filepath.Join(configDir, database)
	}
	root := filepath.Dir(database)
	if samePath(root, configDir) || !isDir(root) {
		return nil
	}
	// Paths inside the folder are written relative to it, so a copied folder still finds them.
	inside := func(key string) {
		value, _ := cfg[key].(string)
		if value == "" {
			return
		}
		if rel, err := filepath.Rel(root, value); err == nil && !strings.HasPrefix(rel, "..") {
			cfg[key] = filepath.ToSlash(rel)
		}
	}
	out := map[string]interface{}{}
	for _, key := range append([]string{"stash", "blobs_storage"}, stashSettingsKept...) {
		if value, ok := cfg[key]; ok && value != nil {
			out[key] = value
		}
	}
	for _, key := range []string{"database", "generated", "blobs_path"} {
		inside(key)
		if value, ok := cfg[key]; ok {
			out[key] = value
		}
	}
	raw, err := yaml.Marshal(out)
	if err != nil {
		return err
	}
	header := []byte("# Goonsesh Server keeps this copy of its library settings here, so this folder can be set up\n# again (or on another computer) as it is. Changing it changes nothing.\n")
	tmp := filepath.Join(root, "."+LibraryFileName+".tmp")
	if err := os.WriteFile(tmp, append(header, raw...), 0o644); err != nil {
		return fmt.Errorf("writing %s: %w", LibraryFileName, err)
	}
	return os.Rename(tmp, filepath.Join(root, LibraryFileName))
}
