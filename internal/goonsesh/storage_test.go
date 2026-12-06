package goonsesh

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStorageRootMakesOneFolderOfItsOwn(t *testing.T) {
	if got := StorageRoot(filepath.FromSlash("/mnt/big")); got != filepath.FromSlash("/mnt/big/Goonsesh Server") {
		t.Fatalf("got %s", got)
	}
	// Choosing the folder a move made before does not nest another one in it.
	if got := StorageRoot(filepath.FromSlash("/mnt/big/Goonsesh Server")); got != filepath.FromSlash("/mnt/big/Goonsesh Server") {
		t.Fatalf("got %s", got)
	}
}

func TestPlanMovesOnlyWhatIsOurs(t *testing.T) {
	data := filepath.FromSlash("/home/m/.config/goonsesh-server")
	current := StoragePaths{
		Database:  filepath.Join(data, "goonsesh-server.sqlite"),
		Generated: filepath.FromSlash("/srv/stash/generated"), // set by the member in Stash's settings
		Cache:     filepath.Join(data, "cache"),
		Blobs:     filepath.Join(data, "blobs"),
	}
	root := filepath.FromSlash("/mnt/big/Goonsesh Server")
	move, err := PlanStorageMove(current, root, []string{data})
	if err != nil {
		t.Fatal(err)
	}
	if move.From.Generated != "" || move.To.Generated != "" {
		t.Fatalf("a place the member set elsewhere moved: %+v", move)
	}
	if move.To.Database != filepath.Join(root, "goonsesh-server.sqlite") || move.To.Blobs != filepath.Join(root, "blobs") ||
		move.To.Cache != filepath.Join(root, "cache") {
		t.Fatalf("wrong targets: %+v", move.To)
	}
}

func TestPlanRefusesNothingToDoAndAMoveIntoItself(t *testing.T) {
	root := filepath.FromSlash("/mnt/big/Goonsesh Server")
	here := StorageLayout(root, "goonsesh-server.sqlite")
	if _, err := PlanStorageMove(here, root, []string{root}); err == nil {
		t.Fatal("moving to where the files are should be refused")
	}
	data := filepath.FromSlash("/data")
	current := StorageLayout(data, "goonsesh-server.sqlite")
	if _, err := PlanStorageMove(current, filepath.Join(current.Generated, "x", "Goonsesh Server"), []string{data}); err == nil {
		t.Fatal("moving into the previews folder should be refused")
	}
	if _, err := PlanStorageMove(current, "relative/Goonsesh Server", []string{data}); err == nil {
		t.Fatal("a relative folder should be refused")
	}
}

func TestInside(t *testing.T) {
	cases := []struct {
		path, dir string
		want      bool
	}{
		{"/a/b", "/a", true},
		{"/a", "/a", true},
		{"/ab", "/a", false},
		{"/a/../c", "/a", false},
	}
	for _, c := range cases {
		if got := Inside(filepath.FromSlash(c.path), filepath.FromSlash(c.dir)); got != c.want {
			t.Errorf("Inside(%s, %s) = %v", c.path, c.dir, got)
		}
	}
}

func TestCopyTreeCopiesEverythingAndAddsWhatCameSince(t *testing.T) {
	src, dest := t.TempDir(), filepath.Join(t.TempDir(), "generated")
	write := func(rel, body string) {
		path := filepath.Join(src, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("screenshots/a.jpg", "aaaa")
	write("vtt/b.vtt", "bb")
	write("tmp/half.mp4.part", "being written")
	if err := CopyTree(src, dest, nil); err != nil {
		t.Fatal(err)
	}
	write("screenshots/c.jpg", "c")
	if err := CopyTree(src, dest, nil); err != nil {
		t.Fatal(err)
	}
	for rel, want := range map[string]string{"screenshots/a.jpg": "aaaa", "vtt/b.vtt": "bb", "screenshots/c.jpg": "c"} {
		got, err := os.ReadFile(filepath.Join(dest, filepath.FromSlash(rel)))
		if err != nil || string(got) != want {
			t.Fatalf("%s: %q, %v", rel, got, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dest, "tmp", "half.mp4.part")); err == nil {
		t.Fatal("a file still being written was taken")
	}
	// Nothing there to copy is not an error.
	if err := CopyTree(filepath.Join(src, "missing"), dest, nil); err != nil {
		t.Fatal(err)
	}
}

func TestExistingParentAndFreeBytes(t *testing.T) {
	dir := t.TempDir()
	if got := ExistingParent(filepath.Join(dir, "not", "yet")); got != dir {
		t.Fatalf("got %s", got)
	}
	if FreeBytes(filepath.Join(dir, "not", "yet")) <= 0 {
		t.Fatal("no free space reported")
	}
	if !SameVolume(dir, filepath.Join(dir, "x")) {
		t.Fatal("a folder and its subfolder are on one drive")
	}
}

func TestHumanBytes(t *testing.T) {
	if got := HumanBytes(12_400_000_000); got != "12.4 GB" {
		t.Fatalf("got %s", got)
	}
}
