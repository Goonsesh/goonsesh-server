package api

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/stashapp/stash/internal/goonsesh"
	"github.com/stashapp/stash/internal/manager"
	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/pkg/file"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

type cloudFile struct {
	URL, Ext, SHA256 string
	Size             int64
}
type cloudPlan struct {
	Plays    []int64     `json:"plays,omitempty"`
	ODates   []int64     `json:"oDates,omitempty"`
	Kind     string      `json:"kind"`
	ID       int         `json:"id"`
	LocalID  int         `json:"localId"`
	Revision string      `json:"revision"`
	Files    []cloudFile `json:"files,omitempty"`
}
type cloudResult struct {
	Job     string                `json:"job"`
	Stage   string                `json:"stage"`
	Error   string                `json:"error,omitempty"`
	LocalID int                   `json:"localId,omitempty"`
	Receipt *goonsesh.CloudTicket `json:"receipt,omitempty"`
}

// Only one active disk transfer per computer. Polling remains quick even
// through the relay. The browser never has to proxy a video.
var cloudTransfers struct {
	sync.Mutex
	server  string
	current cloudResult
}

func cloudTransferHandler(agent *goonsesh.Agent, repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sid := agent.Status().ServerID
		if r.Method == http.MethodGet {
			cloudTransfers.Lock()
			result, owner := cloudTransfers.current, cloudTransfers.server
			cloudTransfers.Unlock()
			if result.Job == "" || owner != sid || result.Job != r.URL.Query().Get("job") {
				http.NotFound(w, r)
				return
			}
			writeGoonseshJSON(w, 200, result)
			return
		}
		var t goonsesh.CloudTicket
		var plan cloudPlan
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 6<<20)).Decode(&t) != nil || !agent.ValidCloudTicket(sid, t) ||
			json.Unmarshal([]byte(t.Payload), &plan) != nil || !plan.valid() {
			writeGoonseshJSON(w, 400, map[string]string{"error": "Invalid or expired cloud transfer. Try again."})
			return
		}
		cloudTransfers.Lock()
		if cloudTransfers.current.Stage == "working" {
			cloudTransfers.Unlock()
			writeGoonseshJSON(w, 409, map[string]string{"error": "Another cloud transfer is in progress."})
			return
		}
		job := cloudResult{Job: rand.Text(), Stage: "working"}
		cloudTransfers.server, cloudTransfers.current = sid, job
		cloudTransfers.Unlock()
		go func(result cloudResult) {
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Hour)
			defer cancel()
			var err error
			if plan.LocalID == 0 {
				plan.LocalID, err = plan.save(ctx, repo, sid)
			} else {
				err = plan.check(ctx, repo)
			}
			if agent.Status().ServerID != sid {
				err = errors.New("The computer was disconnected.")
			}
			if err == nil {
				if plan.mergeHistory(ctx, repo) != nil {
					err = errors.New("Could not save your history. Your cloud copy was kept.")
				}
			}
			if err == nil {
				plan.Files, plan.Plays, plan.ODates = nil, nil, nil
				payload, _ := json.Marshal(plan)
				var ticket goonsesh.CloudTicket
				ticket, err = agent.CloudSignature("cloudsaved", sid, string(payload), time.Now().Unix())
				result.Receipt = &ticket
			}
			result.Stage = "done"
			if err != nil {
				result.Error = err.Error()
			} else {
				result.LocalID = plan.LocalID
			}
			cloudTransfers.Lock()
			cloudTransfers.current = result
			cloudTransfers.Unlock()
		}(job)
		writeGoonseshJSON(w, 202, job)
	}
}

func (p cloudPlan) valid() bool {
	if p.ID <= 0 || p.LocalID < 0 || p.Revision == "" || len(p.Files) > 3000 {
		return false
	}
	types := " jpg jpeg png webp gif avif "
	switch p.Kind {
	case "scene":
		if len(p.Files) != 1 {
			return false
		}
		types = " mp4 m4v mkv mov avi wmv webm flv mpeg mpg ts "
	case "gallery":
		if len(p.Files) == 0 && p.LocalID == 0 {
			return false
		}
	default:
		return false
	}
	for _, f := range p.Files {
		u, err := url.Parse(f.URL)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || f.Size <= 0 || f.Size > 1<<40 ||
			f.Ext == "" || strings.Contains(f.Ext, " ") || !strings.Contains(types, " "+f.Ext+" ") {
			return false
		}
	}
	return true
}

var cloudHTTP = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (f cloudFile) copyTo(ctx context.Context, to io.Writer) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.URL, nil)
	unavailable := errors.New("The original file is unavailable or incomplete. Your cloud copy is unchanged.")
	if err != nil {
		return "", unavailable
	}
	// Match the Referer required by the private CDN for server-side requests.
	req.Header.Set("Referer", "https://goonsesh.com")
	res, err := cloudHTTP.Do(req)
	if err != nil {
		return "", unavailable
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || (res.ContentLength >= 0 && res.ContentLength != f.Size) {
		return "", unavailable
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(to, h), io.LimitReader(res.Body, f.Size+1))
	digest := hex.EncodeToString(h.Sum(nil))
	if err != nil || n != f.Size || (f.SHA256 != "" && digest != f.SHA256) {
		return "", unavailable
	}
	return digest, nil
}

func (p cloudPlan) write(ctx context.Context, to io.Writer) error {
	if p.Kind == "scene" {
		_, err := p.Files[0].copyTo(ctx, to)
		return err
	}
	archive := zip.NewWriter(to)
	for i, f := range p.Files {
		entry, err := archive.CreateHeader(&zip.FileHeader{Name: fmt.Sprintf("%05d.%s", i+1, f.Ext), Method: zip.Store})
		if err != nil {
			return errors.New("Cannot create the photo archive.")
		}
		if p.Files[i].SHA256, err = f.copyTo(ctx, entry); err != nil {
			return err
		}
	}
	return archive.Close()
}

// putInPlace gives a finished temporary file its name in the library, never over a file that is there
// already. A hard link refuses that by itself, but exFAT and many network drives have no hard links:
// there it is looked up first and renamed.
func putInPlace(tmp, path string) error {
	// Readable like the files beside it: a temporary file is its owner's alone.
	_ = os.Chmod(tmp, 0o644)
	if os.Link(tmp, path) == nil {
		return nil
	}
	if _, err := os.Lstat(path); err == nil {
		return os.ErrExist
	} else if !os.IsNotExist(err) {
		return err
	}
	return os.Rename(tmp, path)
}

// photos is how many different photos a gallery has: the same one twice is one image with two files
// in the library.
func (p cloudPlan) photos() int {
	seen := map[string]bool{}
	for _, f := range p.Files {
		seen[f.SHA256] = true
	}
	if seen[""] {
		return len(p.Files)
	}
	return len(seen)
}

func (p cloudPlan) save(ctx context.Context, repo models.Repository, sid string) (int, error) {
	album := p.Kind == "gallery"
	var needed int64
	for _, f := range p.Files {
		needed += f.Size
	}
	root := ""
	for _, folder := range config.GetInstance().GetStashPaths() {
		if folder == nil || (album && folder.ExcludeImage) || (!album && folder.ExcludeVideo) {
			continue
		}
		if filepath.IsAbs(folder.Path) && goonsesh.FreeBytes(folder.Path) > needed+goonseshStorageSpare {
			root = folder.Path
			break
		}
	}
	if root == "" {
		return 0, errors.New("No compatible library folder with enough space. Check your computer’s settings.")
	}
	// Only a generated name inside an existing library root. Never replace a
	// file. The temporary file is not a media extension and cannot be scanned.
	ext := "zip"
	if !album {
		ext = p.Files[0].Ext
	}
	key := sha256.Sum256([]byte(sid))
	name := fmt.Sprintf("Goonsesh-%x-%s-%d.%s", key[:6], p.Kind, p.ID, ext)
	if !filepath.IsLocal(name) || filepath.Base(name) != name {
		return 0, errors.New("Invalid transfer name.")
	}
	path := filepath.Join(root, name)
	diskError := errors.New("Could not write to the library folder. Check free space and permissions.")
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		tmp, err := os.CreateTemp(root, ".goonsesh-*.part")
		if err != nil {
			return 0, diskError
		}
		defer os.Remove(tmp.Name())
		err = p.write(ctx, tmp)
		// On the disk itself before anybody is told that the copy is there.
		syncErr := tmp.Sync()
		closeErr := tmp.Close()
		if err != nil {
			return 0, err
		}
		if syncErr != nil || closeErr != nil || putInPlace(tmp.Name(), path) != nil {
			return 0, diskError
		}
	} else if err != nil {
		return 0, diskError
	}
	// Recover after a lost response without writing a second copy.
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return 0, diskError
	}
	goonseshBoard.startPipeline(manager.GetInstance(), path)
	deadline := time.Now().Add(10 * time.Minute)
	for time.Now().Before(deadline) {
		id := 0
		err := txn.WithReadTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
			if album {
				id = goonseshPhotoSetGallery(ctx, repo, path)
				// Stash creates the gallery before it has indexed every member of the ZIP.
				if id > 0 {
					_, count, err := goonseshGalleryImages(ctx, repo, id, 1, 1)
					if err != nil {
						return err
					}
					if count < p.photos() {
						id = 0
					}
				}
				return nil
			}
			scene, err := goonseshSceneByFile(ctx, repo, path)
			if scene != nil {
				id = scene.ID
			}
			return err
		})
		if err == nil && id > 0 {
			p.LocalID = id
			return id, p.check(ctx, repo)
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return 0, errors.New("The file was saved but has not been indexed. Check your scan settings, then retry.")
}

// Check the actual disk, not just Stash's index. An equal number of photos
// is not proof: a user may have added or replaced one in the cloud.
func (p cloudPlan) check(ctx context.Context, repo models.Repository) error {
	missing := errors.New("The original is missing or different. Your cloud copy was kept.")
	if p.Kind == "scene" {
		var video *models.VideoFile
		err := txn.WithReadTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
			scene, err := repo.Scene.Find(ctx, p.LocalID)
			if err != nil || scene == nil {
				return missing
			}
			if scene.LoadPrimaryFile(ctx, repo.File) != nil {
				return missing
			}
			video = scene.Files.Primary()
			return nil
		})
		if err != nil || video == nil {
			return missing
		}
		f, err := os.Open(video.Path)
		if err != nil {
			return missing
		}
		defer f.Close()
		stat, err := f.Stat()
		if err != nil || !stat.Mode().IsRegular() || stat.Size() != p.Files[0].Size || !p.Files[0].matchesVideo(ctx, f) {
			return missing
		}
		return nil
	}
	var files []*models.BaseFile
	err := txn.WithReadTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
		g, err := repo.Gallery.Find(ctx, p.LocalID)
		if err != nil || g == nil {
			return missing
		}
		for page := 1; ; page++ {
			rows, total, err := goonseshGalleryImages(ctx, repo, p.LocalID, page, 100)
			if err != nil {
				return err
			}
			for _, row := range rows {
				if row.Clip {
					continue
				}
				img, err := repo.Image.Find(ctx, row.ID)
				if err != nil || img == nil || img.LoadPrimaryFile(ctx, repo.File) != nil || img.Files.Primary() == nil {
					return missing
				}
				files = append(files, img.Files.Primary().Base())
			}
			if len(rows) == 0 || page*100 >= total {
				break
			}
		}
		return nil
	})
	if err != nil {
		return missing
	}
	hashes := map[string]bool{}
	for _, local := range files {
		f, err := local.Open(&file.OsFS{})
		if err != nil {
			continue
		}
		h := sha256.New()
		_, err = io.Copy(h, f)
		f.Close()
		if err == nil {
			hashes[hex.EncodeToString(h.Sum(nil))] = true
		}
	}
	for _, remote := range p.Files {
		digest := remote.SHA256
		if digest == "" {
			digest, err = remote.copyTo(ctx, io.Discard)
			if err != nil {
				return err
			}
		}
		if !hashes[digest] {
			return errors.New("Some photos are missing from the original gallery. Add them to that gallery and rescan before removing the cloud copy.")
		}
	}
	return nil
}

// A scene ID can outlive a file replacement. Compare the original's first
// and last blocks without pulling gigabytes down to remove one cloud copy.
func (f cloudFile) matchesVideo(ctx context.Context, local *os.File) bool {
	const block int64 = 64 << 10
	offsets := []int64{0}
	if f.Size > block {
		offsets = append(offsets, f.Size-block)
	}
	for _, start := range offsets {
		length := min(block, f.Size-start)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.URL, nil)
		if err != nil {
			return false
		}
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, start+length-1))
		// Match the Referer required by the private CDN for server-side requests.
		req.Header.Set("Referer", "https://goonsesh.com")
		res, err := cloudHTTP.Do(req)
		if err != nil {
			return false
		}
		data, err := io.ReadAll(io.LimitReader(res.Body, length+1))
		res.Body.Close()
		if err != nil || int64(len(data)) != length {
			return false
		}
		if res.StatusCode == 206 {
			if res.Header.Get("Content-Range") != fmt.Sprintf("bytes %d-%d/%d", start, start+length-1, f.Size) {
				return false
			}
		} else if res.StatusCode != 200 || f.Size != length {
			return false
		}
		buf := make([]byte, length)
		if _, err = local.ReadAt(buf, start); err != nil || !bytes.Equal(data, buf) {
			return false
		}
	}
	return true
}

func missingCloudDates(existing []time.Time, incoming []int64) []time.Time {
	seen := map[int64]bool{}
	for _, d := range existing {
		seen[d.Unix()] = true
	}
	var add []time.Time
	for _, ms := range incoming {
		d := time.UnixMilli(ms)
		if ms > 0 && !seen[d.Unix()] {
			add = append(add, d)
			seen[d.Unix()] = true
		}
	}
	return add
}

func (p cloudPlan) mergeHistory(ctx context.Context, repo models.Repository) error {
	if p.Kind != "scene" || len(p.Plays)+len(p.ODates) == 0 {
		return nil
	}
	return txn.WithTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
		views, err := repo.Scene.GetViewDates(ctx, p.LocalID)
		if err != nil {
			return err
		}
		if dates := missingCloudDates(views, p.Plays); len(dates) > 0 {
			if _, err = repo.Scene.AddViews(ctx, p.LocalID, dates); err != nil {
				return err
			}
		}
		logged, err := repo.Scene.GetODates(ctx, p.LocalID)
		if err != nil {
			return err
		}
		if dates := missingCloudDates(logged, p.ODates); len(dates) > 0 {
			_, err = repo.Scene.AddO(ctx, p.LocalID, dates)
		}
		return err
	})
}
