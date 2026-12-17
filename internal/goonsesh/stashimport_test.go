package goonsesh

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func writeFakeStash(t *testing.T, scenes int) string {
	t.Helper()
	dir := t.TempDir()
	db, err := sql.Open("sqlite3ex", filepath.Join(dir, "stash-go.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE scenes (id INTEGER PRIMARY KEY, title TEXT)"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < scenes; i++ {
		if _, err := db.Exec("INSERT INTO scenes (title) VALUES ('x')"); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	config := "stash:\n  - path: /videos/a\n  - path: /videos/b\n    excludeimage: true\ngenerated: gen\nblobs_storage: DATABASE\n"
	if err := os.WriteFile(filepath.Join(dir, "config.yml"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "config.yml")
}

func TestFindStashInstallReadsFoldersPathsAndSceneCount(t *testing.T) {
	configFile := writeFakeStash(t, 3)
	t.Setenv("GOONSESH_STASH_CONFIG", configFile)

	install := FindStashInstall()
	if install == nil {
		t.Fatal("existing Stash not found")
	}
	if install.Scenes != 3 || len(install.Folders) != 2 || !install.Folders[1].ExcludeImage {
		t.Fatalf("install = %+v", install)
	}
	dir := filepath.Dir(configFile)
	if install.GeneratedDir != filepath.Join(dir, "gen") || install.DatabaseFile != filepath.Join(dir, "stash-go.sqlite") {
		t.Fatalf("relative paths not resolved against the config: %+v", install)
	}
	if !install.BlobsInDatabase {
		t.Fatal("blobs_storage: DATABASE not read")
	}
}

func TestNoStashMeansNil(t *testing.T) {
	t.Setenv("GOONSESH_STASH_CONFIG", filepath.Join(t.TempDir(), "missing.yml"))
	if FindStashInstall() != nil {
		t.Fatal("found a Stash that is not there")
	}
}

func TestCopyStashDatabaseLeavesTheOriginalAndRefusesToOverwrite(t *testing.T) {
	configFile := writeFakeStash(t, 2)
	src := filepath.Join(filepath.Dir(configFile), "stash-go.sqlite")
	before, _ := os.ReadFile(src)
	dest := filepath.Join(t.TempDir(), "copy", "goonsesh-server.sqlite")

	if err := CopyStashDatabase(src, dest); err != nil {
		t.Fatal(err)
	}
	db, _ := sql.Open("sqlite3ex", "file:"+dest+"?mode=ro")
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM scenes").Scan(&n); err != nil || n != 2 {
		t.Fatalf("copy has %d scenes (%v)", n, err)
	}
	db.Close()
	if after, _ := os.ReadFile(src); string(after) != string(before) {
		t.Fatal("the Stash database was changed")
	}
	if err := CopyStashDatabase(src, dest); err == nil {
		t.Fatal("overwrote an existing database")
	}
}

// Stash in a container writes the container's paths; on the host its folders sit beside the config
// folder. A library folder that is not on this computer is marked, and what the config says beyond
// its folders comes along.
func TestAStashWhoseConfigNamesAnotherComputersPaths(t *testing.T) {
	configFile := writeFakeStash(t, 1)
	root := filepath.Dir(configFile)
	volumes := filepath.Join(root, "volumes")
	here := filepath.Join(volumes, "data")
	for _, dir := range []string{filepath.Join(volumes, "config"), filepath.Join(volumes, "generated"), filepath.Join(volumes, "blobs"), here} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Rename(filepath.Join(root, "stash-go.sqlite"), filepath.Join(volumes, "config", "stash-go.sqlite")); err != nil {
		t.Fatal(err)
	}
	config := "stash:\n  - path: /not-on-this-computer/data\n  - path: " + here + "\n" +
		"database: /root/.stash/stash-go.sqlite\ngenerated: /generated\nblobs_path: /blobs\n" +
		"exclude:\n  - sample\nvideo_file_naming_algorithm: MD5\nport: 9999\napi_key: secret\n" +
		"stash_boxes:\n  - name: A Box\n    endpoint: https://box.example/graphql\n    apikey: k\n"
	if err := os.WriteFile(filepath.Join(volumes, "config", "config.yml"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOONSESH_STASH_CONFIG", "")
	t.Setenv("STASH_CONFIG_FILE", "")
	t.Setenv("HOME", t.TempDir())
	t.Cleanup(func() { stashLocation = "" })

	if SetStashLocation(t.TempDir()) != nil {
		t.Fatal("found a Stash in an empty folder")
	}
	// The member picks the folder that holds the volumes; the config is in its "config".
	install := SetStashLocation(volumes)
	if install == nil {
		t.Fatal("the Stash in the chosen folder was not found")
	}
	if again := FindStashInstall(); again == nil || again.ConfigFile != install.ConfigFile {
		t.Fatalf("the chosen folder is not remembered: %+v", again)
	}
	if install.DatabaseFile != filepath.Join(volumes, "config", "stash-go.sqlite") ||
		install.GeneratedDir != filepath.Join(volumes, "generated") || install.BlobsDir != filepath.Join(volumes, "blobs") {
		t.Fatalf("container paths not found on this computer: %+v", install)
	}
	if install.Scenes != 1 {
		t.Fatalf("scenes = %d", install.Scenes)
	}
	if len(install.Folders) != 2 || !install.Folders[0].Missing || install.Folders[1].Missing {
		t.Fatalf("folders = %+v", install.Folders)
	}
	if install.Settings["video_file_naming_algorithm"] != "MD5" || install.Settings["exclude"] == nil {
		t.Fatalf("settings = %+v", install.Settings)
	}
	boxes, _ := install.Settings["stash_boxes"].([]interface{})
	if box, _ := boxes[0].(map[string]interface{}); len(boxes) != 1 || box["endpoint"] != "https://box.example/graphql" {
		t.Fatalf("metadata sources = %#v", install.Settings["stash_boxes"])
	}
	for _, key := range []string{"port", "api_key", "database", "generated", "stash"} {
		if _, kept := install.Settings[key]; kept {
			t.Errorf("%s is the Stash server's own and must not come along", key)
		}
	}
}

// What Stash made becomes this server's own files: deleting or replacing one here leaves Stash's.
func TestTakingOverFilesLeavesStashItsOwn(t *testing.T) {
	src, dest := filepath.Join(t.TempDir(), "blobs"), filepath.Join(t.TempDir(), "blobs")
	put := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put(filepath.Join(src, "ab", "cd", "abcd"), "cover")
	put(filepath.Join(src, "ef", "efgh"), "portrait")
	put(filepath.Join(dest, "ef", "efgh"), "already here")

	var last, total int
	taken, err := TakeOverFiles(src, dest, func(done, all int) bool { last, total = done, all; return true })
	if err != nil || taken != 1 || last != 2 || total != 2 {
		t.Fatalf("taken %d (%v), progress %d of %d", taken, err, last, total)
	}
	if got, _ := os.ReadFile(filepath.Join(dest, "ef", "efgh")); string(got) != "already here" {
		t.Errorf("a file this server already had was replaced: %q", got)
	}
	// Replace one here the way a new cover is written (a new file moved into place), delete the tree.
	replaced := filepath.Join(dest, "ab", "cd", "abcd")
	put(replaced+".new", "another cover")
	if err := os.Rename(replaced+".new", replaced); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dest); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(src, "ab", "cd", "abcd")); string(got) != "cover" {
		t.Errorf("Stash's file changed: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(src, "ef", "efgh")); string(got) != "portrait" {
		t.Errorf("Stash's file changed: %q", got)
	}

	// Nothing to take is not an error; the same folder is left alone.
	if taken, err := TakeOverFiles(filepath.Join(src, "missing"), dest, nil); taken != 0 || err != nil {
		t.Errorf("a missing folder: %d, %v", taken, err)
	}
	if taken, err := TakeOverFiles(src, src, nil); taken != 0 || err != nil {
		t.Errorf("onto itself: %d, %v", taken, err)
	}
}

func TestCopyingAFileWhereLinksDoNotWork(t *testing.T) {
	dir := t.TempDir()
	src, dest := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	if err := os.WriteFile(src, []byte("frames"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := copyFile(src, dest); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dest); string(got) != "frames" {
		t.Fatalf("copy = %q", got)
	}
	if _, err := os.Stat(dest + ".part"); err == nil {
		t.Error("the half-written file was left behind")
	}
}

func TestStashImportKeepsGenerationChoices(t *testing.T) {
	file := writeFakeStash(t, 1)
	f, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString("write_image_thumbnails: false\nui:\n  taskDefaults:\n    scan:\n      scanGenerateSprites: false\n    generate:\n      covers: false\ndefaults:\n  delete_file: true\n  generate_task:\n    phashes: false\n")
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	install, err := readStashInstall(file)
	if err != nil {
		t.Fatal(err)
	}
	s := install.Settings
	if s["write_image_thumbnails"] != false || s["ui.taskDefaults.scan"].(map[string]any)["scanGenerateSprites"] != false || s["ui.taskDefaults.generate"].(map[string]any)["covers"] != false || s["defaults.generate_task"].(map[string]any)["phashes"] != false || s["defaults"] != nil || s["ui"] != nil {
		t.Fatal(s)
	}
}
