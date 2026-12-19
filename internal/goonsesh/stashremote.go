package goonsesh

import (
	"bytes"
	"context"
	"crypto/md5" // the name Stash gives a picture, not a secret
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// Bringing over a Stash that runs on another computer, mostly a NAS: the member types the address
// they open Stash at, and this server reads it there the way Stash's own pages do. Before this the
// setup only said "install Goonsesh Server there", so members picked their folders instead and had
// every video scanned and tagged from zero.
//
// Stash itself is never changed: it is asked for a backup of its database (its own "backup and
// download", there since 2021), which then goes the way of a Stash on this computer (stashimport.go).
// Covers, pictures and previews are fetched one by one afterwards (internal/api/goonsesh_remote.go).

// KindRemote: a Stash on another computer, read over the network.
const KindRemote = "remote"

// RemoteOldestSchema is the oldest Stash read over the network (v0.20, spring 2023): since then a
// Stash names its covers and pictures by their content, which is how they are fetched.
const RemoteOldestSchema = 45

// Why an address did not lead to a Stash.
const (
	RemoteUnreachable = "unreachable" // nothing answers there
	RemoteNotStash    = "notStash"    // something answers, and it is not Stash
	RemoteNeedsKey    = "needsKey"    // Stash asks for a password: its API key is needed
	RemoteWrongKey    = "wrongKey"    // the key was not taken
	RemoteRefused     = "refused"     // Stash lets no one in from this network
	RemoteNoRoom      = "noRoom"      // the library does not fit on this computer's drive
)

// RemoteStashError says which of these it was, for the setup to show.
type RemoteStashError struct {
	Kind string
	Err  error
}

func (e *RemoteStashError) Error() string {
	if e.Err != nil {
		return e.Kind + ": " + e.Err.Error()
	}
	return e.Kind
}

func (e *RemoteStashError) Unwrap() error { return e.Err }

const (
	stashDefaultPort = "9999"
	// A question about the library, not a file: it answers within this or not at all.
	remoteAskTimeout = 25 * time.Second
	// Stash writes the whole backup before it answers; a large library on a slow NAS takes minutes.
	remoteBackupTimeout = 30 * time.Minute
	// No cover or sprite is larger. A preview can be.
	remotePictureLimit = 64 << 20
)

// RemoteStash is a Stash at an address.
type RemoteStash struct {
	base   string // "http://192.168.0.10:9999", no slash at the end
	key    string
	client *http.Client
}

// remoteStashBases: where a typed address may lead, the likeliest first. Members copy it from the
// browser ("http://192.168.0.10:9999/scenes?sortby=date") or type the bare name ("nas").
func remoteStashBases(address string) ([]string, error) {
	address = strings.TrimSpace(address)
	if address == "" {
		return nil, errors.New("no address")
	}
	typedScheme := strings.Contains(address, "://")
	if !typedScheme {
		address = "http://" + address
	}
	u, err := url.Parse(address)
	if err != nil {
		return nil, err
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, errors.New("not a web address")
	}
	origin := func(host string) string { return u.Scheme + "://" + host }
	var hosts []string
	if u.Port() == "" && u.Scheme == "http" {
		// No port: Stash's own first, then the one a proxy in front of it answers on.
		hosts = append(hosts, origin(net.JoinHostPort(u.Hostname(), stashDefaultPort)))
	}
	hosts = append(hosts, origin(u.Host))
	if !typedScheme && u.Port() == "" {
		hosts = append(hosts, "https://"+u.Host)
	}
	out := append([]string{}, hosts...)
	// Behind a proxy Stash may live under a path ("https://home.example/stash/scenes").
	if first := strings.SplitN(strings.Trim(u.Path, "/"), "/", 2)[0]; first != "" {
		for _, host := range hosts {
			out = append(out, host+"/"+first)
		}
	}
	return out, nil
}

// OpenRemoteStash finds the Stash at the address and checks that it lets us in.
func OpenRemoteStash(ctx context.Context, address, apiKey string) (*RemoteStash, error) {
	bases, err := remoteStashBases(address)
	if err != nil {
		return nil, &RemoteStashError{Kind: RemoteUnreachable, Err: err}
	}
	client := &http.Client{
		Transport: &http.Transport{
			Proxy:                 nil, // the home network, never through a proxy
			DialContext:           (&net.Dialer{Timeout: 6 * time.Second}).DialContext,
			TLSHandshakeTimeout:   6 * time.Second,
			MaxIdleConnsPerHost:   8,
			ResponseHeaderTimeout: remoteBackupTimeout,
		},
		// The API key goes to the address the member typed and nowhere else.
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > 3 || req.URL.Host != via[0].URL.Host {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
	// The most telling answer of all the places tried: a Stash that wants a key says more than a
	// place where nothing listens.
	rank := map[string]int{RemoteUnreachable: 0, RemoteNotStash: 1, RemoteRefused: 2, RemoteWrongKey: 3, RemoteNeedsKey: 3}
	var failure *RemoteStashError
	for _, base := range bases {
		s := &RemoteStash{base: base, key: strings.TrimSpace(apiKey), client: client}
		var out struct {
			Version struct {
				Version *string `json:"version"`
			} `json:"version"`
		}
		err := s.ask(ctx, "{ version { version } }", nil, &out)
		if err == nil {
			return s, nil
		}
		var remote *RemoteStashError
		if !errors.As(err, &remote) {
			remote = &RemoteStashError{Kind: RemoteNotStash, Err: err}
		}
		if failure == nil || rank[remote.Kind] > rank[failure.Kind] {
			failure = remote
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, failure
}

// Host is the address without its scheme, for display.
func (s *RemoteStash) Host() string {
	return strings.TrimPrefix(strings.TrimPrefix(s.base, "http://"), "https://")
}

func (s *RemoteStash) request(ctx context.Context, method, route string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, s.base+route, body)
	if err != nil {
		return nil, err
	}
	if s.key != "" {
		req.Header.Set("ApiKey", s.key)
	}
	return req, nil
}

// ask puts a question to Stash's GraphQL.
func (s *RemoteStash) ask(ctx context.Context, query string, variables map[string]any, out any) error {
	if _, limited := ctx.Deadline(); !limited {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, remoteAskTimeout)
		defer cancel()
	}
	raw, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return err
	}
	req, err := s.request(ctx, http.MethodPost, "/graphql", bytes.NewReader(raw))
	if err != nil {
		return &RemoteStashError{Kind: RemoteUnreachable, Err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	res, err := s.client.Do(req)
	if err != nil {
		return &RemoteStashError{Kind: RemoteUnreachable, Err: err}
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusUnauthorized:
		if s.key == "" {
			return &RemoteStashError{Kind: RemoteNeedsKey}
		}
		return &RemoteStashError{Kind: RemoteWrongKey}
	case res.StatusCode == http.StatusForbidden:
		return &RemoteStashError{Kind: RemoteRefused}
	}
	var answer struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 32<<20)).Decode(&answer); err != nil {
		return &RemoteStashError{Kind: RemoteNotStash, Err: fmt.Errorf("HTTP %d, not Stash's answer", res.StatusCode)}
	}
	if len(answer.Errors) > 0 {
		return errors.New(answer.Errors[0].Message)
	}
	if len(answer.Data) == 0 || string(answer.Data) == "null" {
		return &RemoteStashError{Kind: RemoteNotStash, Err: fmt.Errorf("HTTP %d without data", res.StatusCode)}
	}
	return json.Unmarshal(answer.Data, out)
}

// The settings of a Stash that still mean the same here, as its API names them and as config.yml
// does: the same choice as stashSettingsKept makes from a config file.
var remoteSettingsKept = map[string]string{
	"excludes": "exclude", "imageExcludes": "image_exclude",
	"videoExtensions": "video_extensions", "imageExtensions": "image_extensions", "galleryExtensions": "gallery_extensions",
	"createGalleriesFromFolders": "create_galleries_from_folders", "galleryCoverRegex": "gallery_cover_regex",
	"writeImageThumbnails": "write_image_thumbnails", "createImageClipsFromVideos": "create_image_clip_from_videos",
	"calculateMD5": "calculate_md5", "videoFileNamingAlgorithm": "video_file_naming_algorithm",
}

// Install reads what the setup shows and needs: the folders, how many videos, the settings to keep.
func (s *RemoteStash) Install(ctx context.Context) (*StashInstall, error) {
	install := &StashInstall{
		Kind: KindRemote, Location: s.Host(), Folders: []StashFolder{}, Scenes: -1,
		Settings: map[string]any{}, Remote: s,
	}
	var library struct {
		SystemStatus struct {
			DatabaseSchema *uint  `json:"databaseSchema"`
			Status         string `json:"status"`
		} `json:"systemStatus"`
		Configuration struct {
			General struct {
				Stashes []struct {
					Path         string `json:"path"`
					ExcludeVideo bool   `json:"excludeVideo"`
					ExcludeImage bool   `json:"excludeImage"`
				} `json:"stashes"`
			} `json:"general"`
		} `json:"configuration"`
		Stats struct {
			SceneCount int `json:"scene_count"`
		} `json:"stats"`
	}
	if err := s.ask(ctx, `{ systemStatus { databaseSchema status }
		configuration { general { stashes { path excludeVideo excludeImage } } }
		stats { scene_count } }`, nil, &library); err != nil {
		return nil, err
	}
	if library.SystemStatus.DatabaseSchema != nil {
		install.SchemaVersion = *library.SystemStatus.DatabaseSchema
	}
	install.Scenes = library.Stats.SceneCount
	for _, folder := range library.Configuration.General.Stashes {
		if folder.Path == "" {
			continue
		}
		install.Folders = append(install.Folders, StashFolder{
			Path: folder.Path, ExcludeVideo: folder.ExcludeVideo, ExcludeImage: folder.ExcludeImage,
			Missing: true,
		})
	}
	// What an older Stash does not know under this name is left at this server's own default.
	for name, key := range remoteSettingsKept {
		var out struct {
			Configuration struct {
				General map[string]any `json:"general"`
			} `json:"configuration"`
		}
		if s.ask(ctx, "{ configuration { general { "+name+" } } }", nil, &out) == nil {
			if value := out.Configuration.General[name]; value != nil {
				install.Settings[key] = value
			}
		}
	}
	install.BlobsInDatabase = s.blobsInDatabase(ctx)
	if boxes := s.stashBoxes(ctx); len(boxes) > 0 {
		install.Settings["stash_boxes"] = boxes
	}
	for key, value := range s.taskDefaults(ctx) {
		install.Settings[key] = value
	}
	// The same folder under the same name here (both computers mount the NAS alike, or Stash runs in
	// a container on this one): recognised by the videos in it, not by its name alone.
	for i := range install.Folders {
		folder := &install.Folders[i]
		if isDir(folder.Path) {
			if found, _ := SamplesIn(folder.Path, folder.Path, install.Samples(ctx, folder.Path)); found > 0 {
				folder.Missing = false
			}
		}
	}
	return install, nil
}

func (s *RemoteStash) blobsInDatabase(ctx context.Context) bool {
	var out struct {
		Configuration struct {
			General struct {
				BlobsStorage string `json:"blobsStorage"`
			} `json:"general"`
		} `json:"configuration"`
	}
	return s.ask(ctx, "{ configuration { general { blobsStorage } } }", nil, &out) == nil &&
		strings.EqualFold(out.Configuration.General.BlobsStorage, "DATABASE")
}

// stashBoxes: the metadata databases with the member's own keys, as config.yml keeps them.
func (s *RemoteStash) stashBoxes(ctx context.Context) []any {
	var out struct {
		Configuration struct {
			General struct {
				StashBoxes []struct {
					Endpoint string `json:"endpoint"`
					APIKey   string `json:"api_key"`
					Name     string `json:"name"`
				} `json:"stashBoxes"`
			} `json:"general"`
		} `json:"configuration"`
	}
	if s.ask(ctx, "{ configuration { general { stashBoxes { endpoint api_key name } } } }", nil, &out) != nil {
		return nil
	}
	var boxes []any
	for _, box := range out.Configuration.General.StashBoxes {
		if box.Endpoint != "" {
			boxes = append(boxes, map[string]any{"endpoint": box.Endpoint, "apikey": box.APIKey, "name": box.Name})
		}
	}
	return boxes
}

// taskDefaults: what the member told Stash to make on a scan, as readStashInstall keeps it.
func (s *RemoteStash) taskDefaults(ctx context.Context) map[string]any {
	var out struct {
		Configuration struct {
			UI struct {
				TaskDefaults map[string]map[string]any `json:"taskDefaults"`
			} `json:"ui"`
		} `json:"configuration"`
	}
	kept := map[string]any{}
	if s.ask(ctx, "{ configuration { ui } }", nil, &out) != nil {
		return kept
	}
	for _, task := range []string{"scan", "generate"} {
		if choices := out.Configuration.UI.TaskDefaults[task]; len(choices) > 0 {
			kept["ui.taskDefaults."+task] = choices
		}
	}
	return kept
}

// samples: a few videos of a folder, as Stash names their files.
func (s *RemoteStash) samples(ctx context.Context, folder string) []string {
	var out struct {
		FindScenes struct {
			Scenes []struct {
				Files []struct {
					Path string `json:"path"`
				} `json:"files"`
			} `json:"scenes"`
		} `json:"findScenes"`
	}
	if s.ask(ctx, `query($path: String!) { findScenes(filter: { per_page: 20, sort: "random" },
		scene_filter: { path: { value: $path, modifier: INCLUDES } }) { scenes { files { path } } } }`,
		map[string]any{"path": folder}, &out) != nil {
		return nil
	}
	var files []string
	for _, scene := range out.FindScenes.Scenes {
		for _, file := range scene.Files {
			files = append(files, file.Path)
		}
	}
	return files
}

// CopyDatabase asks Stash for a backup of its database and writes it to dest, which must not exist.
// progress gets the bytes written and their total (0 when Stash does not say); before the first
// byte Stash is still writing the backup.
func (s *RemoteStash) CopyDatabase(ctx context.Context, dest string, progress func(done, total int64)) error {
	if _, err := os.Stat(dest); err == nil {
		return errors.New("a database already exists at " + dest)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, remoteBackupTimeout)
	defer cancel()
	var out struct {
		Link *string `json:"backupDatabase"`
	}
	if err := s.ask(ctx, "mutation { backupDatabase(input: { download: true }) }", nil, &out); err != nil {
		return fmt.Errorf("Stash could not back up its database: %w", err)
	}
	if out.Link == nil {
		return errors.New("Stash gave no backup of its database")
	}
	// The link names Stash as Stash knows itself, which behind a proxy or in a container is not how
	// it is reached from here: only the file's own part of it is used.
	link, err := url.Parse(*out.Link)
	if err != nil {
		return err
	}
	at := strings.Index(link.Path, "/downloads/")
	if at < 0 {
		return errors.New("Stash gave no backup of its database")
	}
	req, err := s.request(ctx, http.MethodGet, (&url.URL{Path: path.Clean(link.Path[at:])}).EscapedPath(), nil)
	if err != nil {
		return err
	}
	res, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("Stash did not hand over its backup (HTTP %d)", res.StatusCode)
	}
	total := max(res.ContentLength, 0)
	if free := FreeBytes(filepath.Dir(dest)); free >= 0 && total > 0 && free < total+200<<20 {
		return &RemoteStashError{Kind: RemoteNoRoom, Err: fmt.Errorf("the library needs %s, the drive has %s free", HumanBytes(total+200<<20), HumanBytes(free))}
	}
	part := dest + ".part"
	defer os.Remove(part)
	file, err := os.OpenFile(part, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	written, err := io.Copy(file, &countingReader{from: res.Body, told: func(done int64) {
		if progress != nil {
			progress(done, total)
		}
	}})
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if total > 0 && written != total {
		return errors.New("the copy of the library stopped halfway")
	}
	// Opened before it counts: a page of text with status 200 is no library.
	if DatabaseSchema(part) == 0 {
		return errors.New("what Stash handed over is not its database")
	}
	return os.Rename(part, dest)
}

type countingReader struct {
	from io.Reader
	done int64
	last time.Time
	told func(done int64)
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.from.Read(p)
	c.done += int64(n)
	if now := time.Now(); now.Sub(c.last) > 200*time.Millisecond {
		c.last = now
		c.told(c.done)
	}
	return n, err
}

// ErrNoRemoteFile: Stash has no such picture or preview.
var ErrNoRemoteFile = errors.New("not there")

// Fetch takes one file of Stash's to dest (kept when it is there already). With a checksum the
// content has to be the one Stash calls by that name: for a video without a cover, Stash answers
// with a drawing.
func (s *RemoteStash) Fetch(ctx context.Context, route, dest, checksum string) error {
	if _, err := os.Stat(dest); err == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	req, err := s.request(ctx, http.MethodGet, route, nil)
	if err != nil {
		return err
	}
	res, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusNoContent {
		return ErrNoRemoteFile
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", res.StatusCode)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	part := dest + ".part"
	defer os.Remove(part)
	file, err := os.OpenFile(part, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	sum := md5.New()
	limit := int64(remotePictureLimit)
	if checksum == "" {
		limit *= 8
	}
	written, err := io.Copy(io.MultiWriter(file, sum), io.LimitReader(res.Body, limit))
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	switch {
	case err != nil:
		if isNoSpace(err) {
			return errNoSpace
		}
		return err
	case written == 0 || written == limit || (res.ContentLength > 0 && written != res.ContentLength):
		return errors.New("stopped halfway")
	case checksum != "" && hex.EncodeToString(sum.Sum(nil)) != checksum:
		return ErrNoRemoteFile
	}
	return os.Rename(part, dest)
}

// IsNoSpace says whether a file did not fit on the drive any more.
func IsNoSpace(err error) bool { return errors.Is(err, errNoSpace) }
