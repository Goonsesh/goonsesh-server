package goonsesh

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeFakeServerFolder: a "Goonsesh Server" folder in a fresh folder, with a database that knows
// two library folders (one of them on this computer) and three scenes.
func writeFakeServerFolder(t *testing.T) (parent, root, here string) {
	t.Helper()
	parent = t.TempDir()
	root = filepath.Join(parent, StorageFolderName)
	here = t.TempDir()
	for _, dir := range []string{"generated", "blobs", "cache"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	db, err := sql.Open("sqlite3ex", filepath.Join(root, ServerDatabaseName))
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		"CREATE TABLE scenes (id INTEGER PRIMARY KEY)",
		"INSERT INTO scenes VALUES (1),(2),(3)",
		"CREATE TABLE schema_migrations (version INTEGER)",
		"INSERT INTO schema_migrations VALUES (70)",
		"CREATE TABLE folders (id INTEGER PRIMARY KEY, path TEXT, parent_folder_id INTEGER, zip_file_id INTEGER)",
		"INSERT INTO folders VALUES (1, '" + here + "', NULL, NULL), (2, '" + here + "/sub', 1, NULL), (3, '/gone/videos', NULL, NULL), (4, '/in/a.zip', NULL, 9)",
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	return parent, root, here
}

// Set up again, or on another computer: the member chooses the folder (or the one holding it).
// Without a library file its library folders come from the database.
func TestServerFolderIsFoundAndReadFromItsDatabase(t *testing.T) {
	parent, root, here := writeFakeServerFolder(t)
	t.Cleanup(func() { SetStashLocation("") })

	for _, chosen := range []string{root, parent} {
		install := SetStashLocation(chosen)
		if install == nil {
			t.Fatalf("no library found choosing %s", chosen)
		}
		if install.Kind != KindServer || install.ServerFolderRoot() != root {
			t.Fatalf("install = %+v", install)
		}
		if install.Scenes != 3 || install.SchemaVersion != 70 || install.BlobsInDatabase {
			t.Fatalf("facts = %+v", install)
		}
		if len(install.Folders) != 2 || install.Folders[0].Path != "/gone/videos" || !install.Folders[0].Missing ||
			install.Folders[1].Path != here || install.Folders[1].Missing {
			t.Fatalf("folders = %+v", install.Folders)
		}
	}
	if found := FindStashInstall(); found == nil || found.Kind != KindServer {
		t.Fatalf("the chosen folder isn't what the setup finds: %+v", found)
	}
}

// The folder keeps its own copy of the library settings, paths inside it relative: copied to
// another place, it is read from there.
func TestLibraryFileTravelsWithTheFolder(t *testing.T) {
	_, root, here := writeFakeServerFolder(t)
	configDir := t.TempDir()
	cfg := "database: " + filepath.Join(root, ServerDatabaseName) + "\n" +
		"generated: " + filepath.Join(root, "generated") + "\n" +
		"blobs_path: " + filepath.Join(root, "blobs") + "\n" +
		"blobs_storage: FILESYSTEM\n" +
		"stash:\n  - path: " + here + "\n    excludeimage: true\n" +
		"exclude:\n  - sample\n" +
		"api_key: secret\n"
	if err := WriteLibraryFile([]byte(cfg), configDir); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, LibraryFileName))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "secret") || strings.Contains(string(raw), root) {
		t.Fatalf("library file keeps what it shouldn't:\n%s", raw)
	}

	moved := filepath.Join(t.TempDir(), StorageFolderName)
	if err := os.Rename(root, moved); err != nil {
		t.Fatal(err)
	}
	install, err := readServerFolder(moved)
	if err != nil {
		t.Fatal(err)
	}
	if install.DatabaseFile != filepath.Join(moved, ServerDatabaseName) || install.GeneratedDir != filepath.Join(moved, "generated") {
		t.Fatalf("paths not inside the copied folder: %+v", install)
	}
	if len(install.Folders) != 1 || install.Folders[0].Path != here || !install.Folders[0].ExcludeImage {
		t.Fatalf("folders = %+v", install.Folders)
	}
	if install.Settings["exclude"] == nil {
		t.Fatalf("settings not kept: %+v", install.Settings)
	}

	// In the data folder (no folder of its own), nothing is written.
	plain := t.TempDir()
	if err := WriteLibraryFile([]byte("database: "+filepath.Join(plain, "x.sqlite")+"\n"), plain); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(plain, LibraryFileName)); err == nil {
		t.Fatal("library file written beside config.yml")
	}
}
