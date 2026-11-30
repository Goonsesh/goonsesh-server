package api

import (
	"os"
	"path/filepath"
	"testing"
)

// A video's hashes are kept by its file key, keyframes and ticks apart, and survive the record of
// what was sent being dropped (the computer was removed on goonsesh.com, or the switch turned off).
func TestGoonseshKeptHashes(t *testing.T) {
	dir := t.TempDir()
	f := &goonseshFingerprinter{sent: map[int]string{}, links: map[int]string{}, path: filepath.Join(dir, goonseshFingerprintsFile)}
	job := goonseshFingerprintJob{sceneID: 7, key: "0123abcd", keyframes: true}
	upload := []byte("GSFP\x02hashes")

	if f.keptHashes(job) != nil {
		t.Fatal("nothing was kept yet")
	}
	f.keepHashes(job, upload)
	if got := f.keptHashes(job); string(got) != string(upload) {
		t.Fatalf("kept %q, want %q", got, upload)
	}
	// Another scene id with the same file finds them; the same file's ticks do not.
	if got := f.keptHashes(goonseshFingerprintJob{sceneID: 99, key: "0123abcd", keyframes: true}); string(got) != string(upload) {
		t.Fatal("the hashes go by the file, not by the scene id")
	}
	if f.keptHashes(goonseshFingerprintJob{sceneID: 7, key: "0123abcd"}) != nil {
		t.Fatal("ticks and keyframes are different uploads")
	}

	f.sent[7] = job.record()
	f.forgetLocked()
	if len(f.sent) != 0 || f.keptHashes(job) == nil {
		t.Fatal("forgetting what was sent must keep the hashes")
	}

	// A file that is not an upload, and a key that is no file name, are hashed again.
	if err := os.WriteFile(f.keptPath(job), []byte("cut sh"), 0o600); err != nil {
		t.Fatal(err)
	}
	if f.keptHashes(job) != nil {
		t.Fatal("a damaged file is not sent")
	}
	if f.keptPath(goonseshFingerprintJob{key: "../escape"}) != "" {
		t.Fatal("only a hex key names a file")
	}
}
