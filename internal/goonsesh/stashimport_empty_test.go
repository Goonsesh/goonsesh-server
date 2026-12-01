package goonsesh

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A Stash that was installed and never given a folder or a scene (Windows, 2026-12-01): it is not
// offered, and read by hand its folders are an empty list, never null (the setup window stopped on it).
func TestEmptyStashIsNotOfferedAndHasAList(t *testing.T) {
	configFile := writeFakeStash(t, 0)
	if err := os.WriteFile(configFile, []byte("generated: gen\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOONSESH_STASH_CONFIG", configFile)
	if FindStashInstall() != nil {
		t.Fatal("an empty Stash was offered")
	}
	install, err := readStashInstall(configFile)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(install)
	if !strings.Contains(string(raw), `"folders":[]`) {
		t.Fatalf("folders not an empty list: %s", raw)
	}
	if !install.Empty() {
		t.Fatal("not seen as empty")
	}
	_ = filepath.Base(configFile)
}
