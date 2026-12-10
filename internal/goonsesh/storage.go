package goonsesh

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Where the server keeps its files: the library's database, previews and covers (generated),
// pictures (blobs) and the transcode cache. They start in the data folder (AppData on Windows),
// which is on the system drive and often small, while a library's previews run to hundreds of GB.
// So the member chooses the place at setup, and can move it later from the window's settings with
// one button (member feedback 2026-12-06: moving them by hand meant four paths in Stash's settings,
// and the one we forgot kept the server running from AppData).
//
// What stays in the data folder whatever is chosen: config.yml, the sign-in and the window's own
// files. They are small, and the server has to find them before it knows anything else.

// StorageFolderName is the folder made in the place the member chooses.
const StorageFolderName = "Goonsesh Server"

// StorageRoot is the folder the files go to when the member chooses `chosen`: a folder of our own
// in it, so a drive's top level is not strewn with ours. A folder already named so is used as is.
func StorageRoot(chosen string) string {
	chosen = filepath.Clean(chosen)
	if strings.EqualFold(filepath.Base(chosen), StorageFolderName) {
		return chosen
	}
	return filepath.Join(chosen, StorageFolderName)
}

// StoragePaths are the places of the server's files. Blobs is "" while pictures are kept in the
// database.
type StoragePaths struct {
	Database  string
	Generated string
	Cache     string
	Blobs     string
}

// StorageLayout is where the files go in root. The database keeps its file name.
func StorageLayout(root, databaseName string) StoragePaths {
	if databaseName == "" {
		databaseName = "goonsesh-server.sqlite"
	}
	return StoragePaths{
		Database:  filepath.Join(root, databaseName),
		Generated: filepath.Join(root, "generated"),
		Cache:     filepath.Join(root, "cache"),
		Blobs:     filepath.Join(root, "blobs"),
	}
}

// StorageMove is the plan for one move: what goes where. A place that is "" stays where it is.
type StorageMove struct {
	Root string
	From StoragePaths
	To   StoragePaths
}

// PlanStorageMove says what moves to root. Only what the server keeps in a place of its own moves
// (the data folder, or where an earlier move put it): a path the member set somewhere else in
// Stash's settings stays theirs.
func PlanStorageMove(current StoragePaths, root string, ours []string) (StorageMove, error) {
	root = filepath.Clean(root)
	if !filepath.IsAbs(root) {
		return StorageMove{}, errors.New("Choose a folder on this computer.")
	}
	owned := func(path string) bool {
		if path == "" {
			return false
		}
		for _, place := range ours {
			if place != "" && Inside(path, place) {
				return true
			}
		}
		return false
	}
	to := StorageLayout(root, filepath.Base(current.Database))
	move := StorageMove{Root: root}
	pick := func(from, dest string) (string, string) {
		if !owned(from) || samePath(from, dest) {
			return "", ""
		}
		return filepath.Clean(from), dest
	}
	move.From.Database, move.To.Database = pick(current.Database, to.Database)
	move.From.Generated, move.To.Generated = pick(current.Generated, to.Generated)
	move.From.Cache, move.To.Cache = pick(current.Cache, to.Cache)
	move.From.Blobs, move.To.Blobs = pick(current.Blobs, to.Blobs)
	if move.Empty() {
		return move, errors.New("Your files are already there.")
	}
	// Into one of the folders that moves: it would be copied into itself.
	for _, from := range []string{move.From.Generated, move.From.Cache, move.From.Blobs} {
		if from != "" && Inside(root, from) {
			return move, errors.New("Choose a folder outside the one your files are in now.")
		}
	}
	return move, nil
}

// Empty says nothing would move.
func (m StorageMove) Empty() bool {
	return m.From.Database == "" && m.From.Generated == "" && m.From.Cache == "" && m.From.Blobs == ""
}

// Inside says whether path is dir or somewhere below it.
func Inside(path, dir string) bool {
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(path))
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func samePath(a, b string) bool {
	return filepath.Clean(a) == filepath.Clean(b)
}

// TreeSize is the bytes of the files under path (0 when it is not there).
func TreeSize(path string) int64 {
	var total int64
	_ = filepath.WalkDir(path, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.Type().IsRegular() {
			if info, err := entry.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

// ExistingParent is path, or the nearest folder above it that is there: what a drive's free space
// is asked of before the folder is made.
func ExistingParent(path string) string {
	path = filepath.Clean(path)
	for {
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			return path
		}
		parent := filepath.Dir(path)
		if parent == path {
			return path
		}
		path = parent
	}
}

// CopyTree gives dest every file under src: a hard link where both are on one drive (no time, no
// space), a copy where they are not. A file dest already has is kept, so a second run only adds
// what came since. Unlike TakeOverFiles a file that cannot be copied stops it: the source is
// deleted after a move, so nothing may be left behind on the way. progress gets the bytes done.
func CopyTree(src, dest string, progress func(bytes int64) bool) error {
	if info, err := os.Stat(src); err != nil || !info.IsDir() {
		return nil // nothing there yet
	}
	linking := true
	var done int64
	return filepath.WalkDir(src, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dest, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if have, err := os.Stat(target); err == nil && have.Size() == info.Size() {
			return nil
		}
		if strings.HasSuffix(path, ".part") {
			return nil // a file being written right now; the next run takes it
		}
		if linking {
			_ = os.Remove(target)
			if os.Link(path, target) == nil {
				return nil
			}
			linking = false
		}
		if err := copyFile(path, target); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil // gone meanwhile (a cache file, a preview made again)
			}
			if errors.Is(err, errNoSpace) {
				return err
			}
			return fmt.Errorf("copying %s: %w", path, err)
		}
		done += info.Size()
		if progress != nil && !progress(done) {
			return errors.New("stopped")
		}
		return nil
	})
}

// CopiedBytes is how much a move has to write: everything when the place is on another drive,
// only the database (always written anew) when it is on the same one.
func CopiedBytes(move StorageMove, databaseSize int64) int64 {
	total := databaseSize
	for _, pair := range [][2]string{{move.From.Generated, move.To.Generated}, {move.From.Blobs, move.To.Blobs}} {
		if pair[0] == "" || SameVolume(pair[0], ExistingParent(pair[1])) {
			continue
		}
		total += TreeSize(pair[0])
	}
	return total
}

// HumanBytes: "12.4 GB", for the window.
func HumanBytes(n int64) string {
	const unit = 1000
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "kMGTPE"[exp])
}
