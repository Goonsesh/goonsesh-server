package api

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/stashapp/stash/internal/goonsesh"
	"github.com/stashapp/stash/internal/manager"
	"github.com/stashapp/stash/pkg/fsutil"
	"github.com/stashapp/stash/pkg/job"
	"github.com/stashapp/stash/pkg/logger"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

// The files of a Stash on another computer (goonsesh/stashremote.go). Its database names them; they
// lie on that computer, and Stash hands them out one by one under the same addresses its own pages
// use, in every version. Covers and pictures are known by their content (an MD5), so what comes is
// checked, and what is here already is not fetched again.

const (
	goonseshRemoteAtOnce = 6
	// So many in a row that did not come: that computer is gone, the rest is made here instead.
	goonseshRemoteGiveUp = 40
)

type goonseshRemoteFile struct {
	route    string
	dest     string
	checksum string // "" for what is not known by its content (previews)
}

// goonseshBlobPath is where a picture lies, as Stash keeps its blobs.
func goonseshBlobPath(dir, checksum string) string {
	if len(checksum) < 4 || filepath.Base(checksum) != checksum {
		return ""
	}
	return filepath.Join(dir, fsutil.GetIntraDir(checksum, 2, 2), checksum)
}

// goonseshColumn is a column of a plain query as text.
func goonseshColumn(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case []byte:
		return string(v)
	case int64:
		return strconv.FormatInt(v, 10)
	}
	return ""
}

// goonseshRemoteFiles lists what the library's database names: pictures first (My Library shows
// those), then the previews.
func goonseshRemoteFiles(ctx context.Context, mgr *manager.Manager) ([]goonseshRemoteFile, error) {
	var files []goonseshRemoteFile
	blobs := mgr.Config.GetBlobsPath()
	algorithm := mgr.Config.GetVideoFileNamingAlgorithm()
	err := txn.WithReadTxn(ctx, mgr.Repository.TxnManager, func(ctx context.Context) error {
		for _, picture := range []struct{ table, column, route string }{
			{"scenes", "cover_blob", "/scene/%s/screenshot"},
			{"performers", "image_blob", "/performer/%s/image"},
			{"studios", "image_blob", "/studio/%s/image"},
			{"tags", "image_blob", "/tag/%s/image"},
			{"groups", "front_image_blob", "/group/%s/frontimage"},
			{"groups", "back_image_blob", "/group/%s/backimage"},
		} {
			if blobs == "" {
				break
			}
			// Pictures kept in the database itself came along with it.
			_, rows, err := mgr.Database.QuerySQL(ctx, fmt.Sprintf(
				"SELECT t.id, t.`%s` FROM `%s` t JOIN blobs b ON b.checksum = t.`%s` WHERE b.blob IS NULL ORDER BY t.id DESC",
				picture.column, picture.table, picture.column), nil)
			if err != nil {
				return err
			}
			for _, row := range rows {
				id, checksum := goonseshColumn(row[0]), goonseshColumn(row[1])
				if dest := goonseshBlobPath(blobs, checksum); dest != "" {
					files = append(files, goonseshRemoteFile{route: fmt.Sprintf(picture.route, id), dest: dest, checksum: checksum})
				}
			}
		}
		kind := "oshash"
		if algorithm == models.HashAlgorithmMd5 {
			kind = "md5"
		}
		_, rows, err := mgr.Database.QuerySQL(ctx, `SELECT sf.scene_id, fp.fingerprint FROM scenes_files sf
			JOIN files_fingerprints fp ON fp.file_id = sf.file_id AND fp.type = ?
			WHERE sf."primary" = 1 ORDER BY sf.scene_id DESC`, []interface{}{kind})
		if err != nil {
			return err
		}
		scene := mgr.Paths.Scene
		for _, row := range rows {
			id, hash := goonseshColumn(row[0]), goonseshColumn(row[1])
			if id == "" || hash == "" || filepath.Base(hash) != hash {
				continue
			}
			files = append(files,
				goonseshRemoteFile{route: "/scene/" + id + "/preview", dest: scene.GetVideoPreviewPath(hash)},
				goonseshRemoteFile{route: "/scene/" + id + "/webp", dest: scene.GetWebpPreviewPath(hash)},
				goonseshRemoteFile{route: "/scene/" + url.PathEscape(hash) + "_sprite.jpg", dest: scene.GetSpriteImageFilePath(hash)},
				goonseshRemoteFile{route: "/scene/" + url.PathEscape(hash) + "_thumbs.vtt", dest: scene.GetSpriteVttFilePath(hash)})
		}
		return nil
	})
	return files, err
}

// fetchRemoteStashFiles brings them over as a job the window shows. Not fatal in any part: a cover
// or preview that did not come is made from the video, like for any other.
func fetchRemoteStashFiles(ctx context.Context, mgr *manager.Manager, stash *goonsesh.RemoteStash) {
	files, err := goonseshRemoteFiles(ctx, mgr)
	if err != nil {
		logger.Warnf("[goonsesh] listing the covers and previews of the other Stash: %v", err)
		return
	}
	if len(files) == 0 {
		return
	}
	id := mgr.JobManager.Add(ctx, "Bringing over covers and previews…", job.MakeJobExec(func(ctx context.Context, progress *job.Progress) error {
		fetched, gave := fetchGoonseshRemoteFiles(ctx, stash.Fetch, files, progress.SetPercent)
		logger.Infof("[goonsesh] fetched %d of %d covers, pictures and previews", fetched, len(files))
		if gave != nil {
			logger.Warnf("[goonsesh] the rest did not come: %v", gave)
		}
		return nil
	}))
	waitForJob(mgr, id)
}

// fetchGoonseshRemoteFiles fetches a few at once. It answers how many are here now, and why it gave
// up before the end.
func fetchGoonseshRemoteFiles(ctx context.Context, fetch func(ctx context.Context, route, dest, checksum string) error,
	files []goonseshRemoteFile, progress func(float64)) (int, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var next, done, here, failing atomic.Int64
	next.Store(-1)
	var workers sync.WaitGroup
	for range goonseshRemoteAtOnce {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for ctx.Err() == nil {
				at := int(next.Add(1))
				if at >= len(files) {
					return
				}
				file := files[at]
				err := fetch(ctx, file.route, file.dest, file.checksum)
				switch {
				case err == nil:
					here.Add(1)
					failing.Store(0)
				case errors.Is(err, goonsesh.ErrNoRemoteFile):
					failing.Store(0)
				case goonsesh.IsNoSpace(err):
					cancel(err)
				case failing.Add(1) >= goonseshRemoteGiveUp:
					cancel(err)
				}
				progress(float64(done.Add(1)) / float64(len(files)))
			}
		}()
	}
	workers.Wait()
	if ctx.Err() != nil {
		return int(here.Load()), context.Cause(ctx)
	}
	return int(here.Load()), nil
}

// ---- which library the setup brings over ----

// goonseshSetupRemote is the Stash at an address, while the member sets up with it. Only in memory:
// its API key is needed once.
var goonseshSetupRemote struct {
	sync.Mutex
	install *goonsesh.StashInstall
}

func setGoonseshSetupRemote(install *goonsesh.StashInstall) {
	goonseshSetupRemote.Lock()
	defer goonseshSetupRemote.Unlock()
	goonseshSetupRemote.install = install
}

func goonseshSetupRemoteInstall() *goonsesh.StashInstall {
	goonseshSetupRemote.Lock()
	defer goonseshSetupRemote.Unlock()
	return goonseshSetupRemote.install
}

// chosenStash is the library the member is setting up with: the one at the address they typed, else
// the one on this computer.
func chosenStash() *goonsesh.StashInstall {
	if install := goonseshSetupRemoteInstall(); install != nil {
		return install
	}
	return goonsesh.FindStashInstall()
}

// goonseshRemoteError is what the window says when an address did not lead to a Stash.
func goonseshRemoteError(err error) (kind, message string) {
	var remote *goonsesh.RemoteStashError
	if !errors.As(err, &remote) {
		// What exactly is in the log; a raw answer of a server says nothing to the member.
		return "", "Something answers at this address, but its library can't be read. Open Stash there, then try again."
	}
	switch remote.Kind {
	case goonsesh.RemoteNotStash:
		return remote.Kind, "Something answers at this address, but it isn't Stash. Copy the address from the browser you use Stash in."
	case goonsesh.RemoteNeedsKey:
		return remote.Kind, "This Stash has a password. Enter its API key: in Stash, open Settings, then Security."
	case goonsesh.RemoteWrongKey:
		return remote.Kind, "Stash didn't take this API key. Copy it again from Stash: Settings, then Security."
	case goonsesh.RemoteNoRoom:
		return remote.Kind, "Not enough space: " + remote.Err.Error() + "."
	case goonsesh.RemoteRefused:
		return remote.Kind, "Stash doesn't let this computer in. Set a username and password in Stash (Settings, then Security) and use its API key here."
	}
	return goonsesh.RemoteUnreachable, "Nothing answers at this address. Is Stash running, and is this computer on the same network?"
}

// goonseshCopyError is why the library did not come over, for the member; the details are logged.
func goonseshCopyError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	logger.Warnf("[goonsesh] bringing the library over: %v", err)
	var remote *goonsesh.RemoteStashError
	switch {
	case errors.As(err, &remote):
		_, message := goonseshRemoteError(err)
		return errors.New(message)
	case goonsesh.IsNoSpace(err):
		return errors.New("The drive is full. Make some room, then try again.")
	}
	return errors.New("Your library didn't come over from Stash. Is it still running there? Then try again.")
}
