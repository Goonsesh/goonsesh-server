package goonsesh

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestStashPathInside(t *testing.T) {
	for _, c := range []struct {
		file, folder, rest string
		ok                 bool
	}{
		{"/data/a/b.mp4", "/data", "a/b.mp4", true},
		{"/data", "/data/", "", true},
		{"/database/a.mp4", "/data", "", false},
		{"/a.mp4", "/", "a.mp4", true},
		{`C:\Videos\New\a.mp4`, `c:\videos`, "New/a.mp4", true},
		{`\\nas\v\a.mp4`, `\\nas\v`, "a.mp4", true},
		{"/Data/a.mp4", "/data", "", false},
	} {
		if rest, ok := stashPathInside(c.file, c.folder); rest != c.rest || ok != c.ok {
			t.Errorf("%s in %s: %q %v", c.file, c.folder, rest, ok)
		}
	}
}

func TestPlaceBeside(t *testing.T) {
	for _, c := range [][4]string{
		{"/data/movies", "/Volumes/Media/Movies", "/data/clips/new", "/Volumes/Media/clips/new"},
		{"/movies", "/Volumes/movies", "/clips", "/Volumes/clips"},
		{"/data/movies", "/Volumes/films", "/data/clips", ""},
		{"/data/movies", "/Volumes/films", "/data/movies/old", "/Volumes/films/old"},
		{`D:\Media\A`, "/Volumes/Media/a", `D:\Media\B`, "/Volumes/Media/B"},
		{"/data/movies", "/Volumes/Media/movies", "/elsewhere", ""},
	} {
		if got := PlaceBeside(c[0], c[1], c[2]); got != c[3] {
			t.Errorf("%s is at %s: %s at %q, not %q", c[0], c[1], c[2], got, c[3])
		}
	}
}

func foldersOf(t *testing.T, database string) map[int]string {
	t.Helper()
	db, err := sql.Open("sqlite3ex", "file:"+database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query("SELECT id, path FROM folders")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[int]string{}
	for rows.Next() {
		var id int
		var path string
		if err := rows.Scan(&id, &path); err != nil {
			t.Fatal(err)
		}
		out[id] = path
	}
	return out
}

func TestMoveFoldersRenamesWhatLiesBelow(t *testing.T) {
	dir := t.TempDir()
	database := filepath.Join(dir, "stash.sqlite")
	stashDatabase(t, database,
		"CREATE TABLE folders (id integer primary key, basename varchar(255) NOT NULL, path varchar(255) NOT NULL, parent_folder_id integer)",
		"CREATE UNIQUE INDEX folders_path ON folders (path)",
		"CREATE UNIQUE INDEX folders_name ON folders (parent_folder_id, basename)",
		"INSERT INTO folders VALUES (1, '/', '/', NULL), (2, 'data', '/data', 1), (3, 'new', '/data/new', 2), (4, 'photos', '/data/photos', 2), (5, 'other', '/other', 1)")
	videos, photos := filepath.Join(dir, "Videos"), filepath.Join(dir, "Pictures")
	renamed, err := MoveFolders(database, map[string]string{"/data": videos, "/data/photos": photos})
	if err != nil || renamed != 3 {
		t.Fatalf("renamed %d: %v", renamed, err)
	}
	got := foldersOf(t, database)
	for id, want := range map[int]string{1: "/", 2: videos, 3: filepath.Join(videos, "new"), 4: photos, 5: "/other"} {
		if got[id] != want {
			t.Errorf("folder %d is %q, want %q", id, got[id], want)
		}
	}
	// A second time there is nothing left to do.
	if renamed, err := MoveFolders(database, map[string]string{"/data": videos}); err != nil || renamed != 0 {
		t.Errorf("again: %d %v", renamed, err)
	}
}

// Two folders that take each other's place, and a path another row already holds.
func TestMoveFoldersKeepsPathsApart(t *testing.T) {
	dir := t.TempDir()
	database := filepath.Join(dir, "stash.sqlite")
	a, b, c := filepath.Join(dir, "a"), filepath.Join(dir, "b"), filepath.Join(dir, "c")
	stashDatabase(t, database,
		"CREATE TABLE folders (id integer primary key, path varchar(255) NOT NULL, parent_folder_id integer)",
		"CREATE UNIQUE INDEX folders_path ON folders (path)",
		"INSERT INTO folders VALUES (1, '"+a+"', NULL), (2, '"+b+"', NULL), (3, '"+c+"', NULL), (4, '/nas', NULL)")
	if _, err := MoveFolders(database, map[string]string{a: b, b: a, "/nas": c}); err != nil {
		t.Fatal(err)
	}
	got := foldersOf(t, database)
	if got[1] != b || got[2] != a || got[3] != c || got[4] != "/nas" {
		t.Errorf("folders %v", got)
	}
}

func TestMoveFoldersLeavesAnOldDatabaseAlone(t *testing.T) {
	database := filepath.Join(t.TempDir(), "stash.sqlite")
	stashDatabase(t, database)
	if renamed, err := MoveFolders(database, map[string]string{"/data": "/here"}); err != nil || renamed != 0 {
		t.Errorf("%d %v", renamed, err)
	}
}

func TestSamplesSayWhetherAFolderIsTheOne(t *testing.T) {
	dir := t.TempDir()
	database := filepath.Join(dir, "stash.sqlite")
	stashDatabase(t, database,
		"CREATE TABLE folders (id integer primary key, path varchar(255) NOT NULL)",
		"CREATE TABLE files (id integer primary key, basename varchar(255), parent_folder_id integer, zip_file_id integer)",
		"CREATE TABLE video_files (file_id integer)",
		"INSERT INTO folders VALUES (1, '/data/new')",
		"INSERT INTO files VALUES (1, 'a.mp4', 1, NULL), (2, 'b.mp4', 1, NULL)",
		"INSERT INTO video_files VALUES (1), (2)")
	here := filepath.Join(dir, "Videos")
	if err := os.MkdirAll(filepath.Join(here, "new"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(here, "new", "a.mp4"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	samples := (&StashInstall{DatabaseFile: database}).Samples(context.Background(), "/data")
	if found, of := SamplesIn(here, "/data", samples); found != 1 || of != 2 {
		t.Errorf("found %d of %d (%v)", found, of, samples)
	}
	if found, of := SamplesIn(dir, "/data", samples); found != 0 || of != 2 {
		t.Errorf("the wrong folder: %d of %d", found, of)
	}
}

// The data folder's config.yml names the library in use. When that is another one by now, the folder
// still stands for the library that is in it.
func TestAServerFolderIsTheLibraryInIt(t *testing.T) {
	dir, elsewhere := t.TempDir(), t.TempDir()
	stashDatabase(t, filepath.Join(dir, ServerDatabaseName))
	stashDatabase(t, filepath.Join(elsewhere, ServerDatabaseName))
	if err := os.WriteFile(filepath.Join(dir, "config.yml"), []byte("database: "+filepath.Join(elsewhere, ServerDatabaseName)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { SetStashLocation("") })
	install := SetStashLocation(dir)
	if install == nil || install.Kind != KindServer || install.DatabaseFile != filepath.Join(dir, ServerDatabaseName) {
		t.Fatalf("%+v", install)
	}
	if found := FindStashInstall(); found == nil || found.DatabaseFile != install.DatabaseFile {
		t.Errorf("found %+v", found)
	}
}
