package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/stashapp/stash/internal/identify"
	"github.com/stashapp/stash/internal/manager"
	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/pkg/logger"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
	"github.com/stashapp/stash/pkg/utils"
)

// Metadata for a library that has none: most members' videos come with a file name and nothing else.
//
//   - Metadata databases (stash-boxes: StashDB, ThePornDB, …) know a video by its fingerprints and
//     answer its title, date, studio, performers and tags. The member adds one with their own key
//     (GET/POST /goonsesh/api/metadata…); the key stays in this server's config and is never read
//     back out.
//   - File names: the performers, studio and tags the library already knows, found in a video's
//     path (Stash's auto-tag).
//
// After each scan every video not looked up yet is (the "metadata" step's sibling, "lookup"): the
// databases in the member's order, the first that knows it wins; a video none knows gets the names
// from its file name. It fills what is empty and adds names — what the member wrote stays, and a
// video marked organized is left alone. A video no database knows is asked again after a month
// (databases grow), or at once when a database is added.
//
// A member can also look one video up themselves (GET …/scene/{id}/matches, by fingerprint or by
// words) and take a result (POST …/scene/{id}/match): that replaces title, date and description,
// and adds the studio to any already credited.

const (
	goonseshMetadataFile   = "goonsesh-metadata.json"
	goonseshLookupAgain    = 30 * 24 * time.Hour // a video no database knew
	goonseshNamesAgain     = 24 * time.Hour      // file names against a library whose names changed
	goonseshLookupFailures = 5                   // in a row: the database is not answering, stop asking
	goonseshMatchesKept    = 10 * time.Minute
)

// goonseshKnownSources are the public metadata databases, offered by name so nobody types an address.
var goonseshKnownSources = []map[string]string{
	{"id": "stashdb", "name": "StashDB", "endpoint": "https://stashdb.org/graphql", "site": "https://stashdb.org"},
	{"id": "theporndb", "name": "ThePornDB", "endpoint": "https://theporndb.net/graphql", "site": "https://theporndb.net"},
	{"id": "fansdb", "name": "FansDB", "endpoint": "https://fansdb.cc/graphql", "site": "https://fansdb.cc"},
	{"id": "pmvstash", "name": "PMVStash", "endpoint": "https://pmvstash.org/graphql", "site": "https://pmvstash.org"},
}

// goonseshLookup is what is remembered about one video's look-ups.
type goonseshLookup struct {
	At      int64  `json:"at,omitempty"`      // the databases were asked (unix seconds)
	Sources string `json:"sources,omitempty"` // which ones (goonseshSourcesKey)
	Found   string `json:"found,omitempty"`   // the database that knew it
	NamesAt int64  `json:"namesAt,omitempty"` // its file name was read
	Names   string `json:"names,omitempty"`   // against which names (goonseshNamesKey)
}

type goonseshMetadataState struct {
	Automatic *bool                      `json:"automatic,omitempty"` // look videos up after a scan; on unless switched off
	FileNames *bool                      `json:"fileNames,omitempty"` // names from file names; on unless switched off
	Scenes    map[string]*goonseshLookup `json:"scenes,omitempty"`
	LastRunAt int64                      `json:"lastRunAt,omitempty"`
}

type goonseshResult struct {
	key      string
	endpoint string
	source   string
	scene    *models.ScrapedScene
}

type goonseshMetadataStore struct {
	mu      sync.Mutex
	path    string
	state   goonseshMetadataState
	running bool
	matches map[int]goonseshMatches // what a member is choosing from, briefly
}

type goonseshMatches struct {
	at      time.Time
	results []goonseshResult
}

var goonseshMetadata = &goonseshMetadataStore{matches: map[int]goonseshMatches{}}

func loadGoonseshMetadata(dir string) {
	loadGoonseshMetadataFor(dir, !config.GetInstance().IsNewSystem())
}

// existing: the library was set up before this server knew look-ups (an update). Names from file
// names then start switched off: a library somebody built by hand is not changed by an update on
// its own — the member switches it on. A library set up from now on has it on from the start.
func loadGoonseshMetadataFor(dir string, existing bool) {
	m := goonseshMetadata
	m.mu.Lock()
	defer m.mu.Unlock()
	m.path = filepath.Join(dir, goonseshMetadataFile)
	m.state = goonseshMetadataState{}
	raw, err := os.ReadFile(m.path)
	if err == nil {
		_ = json.Unmarshal(raw, &m.state)
	}
	if m.state.Scenes == nil {
		m.state.Scenes = map[string]*goonseshLookup{}
	}
	if err != nil && os.IsNotExist(err) && existing {
		off := false
		m.state.FileNames = &off
		m.save()
	}
}

// save writes the state (m.mu held).
func (m *goonseshMetadataStore) save() {
	if m.path == "" {
		return
	}
	raw, err := json.Marshal(m.state)
	if err != nil {
		return
	}
	if err := os.WriteFile(m.path+".tmp", raw, 0o600); err != nil {
		logger.Warnf("[goonsesh] metadata look-ups not saved: %v", err)
		return
	}
	if err := os.Rename(m.path+".tmp", m.path); err != nil {
		logger.Warnf("[goonsesh] metadata look-ups not saved: %v", err)
	}
}

func (m *goonseshMetadataStore) switches() (automatic, fileNames bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state.Automatic == nil || *m.state.Automatic, m.state.FileNames == nil || *m.state.FileNames
}

// goonseshSources are the member's metadata databases, in their order.
func goonseshSources(cfg *config.Config) []*models.StashBox {
	var out []*models.StashBox
	for _, box := range cfg.GetStashBoxes() {
		if box != nil && strings.TrimSpace(box.Endpoint) != "" {
			out = append(out, box)
		}
	}
	return out
}

func goonseshSourcesKey(boxes []*models.StashBox) string {
	endpoints := make([]string, 0, len(boxes))
	for _, box := range boxes {
		endpoints = append(endpoints, strings.ToLower(box.Endpoint))
	}
	sort.Strings(endpoints)
	return strings.Join(endpoints, "|")
}

func goonseshSourceName(box *models.StashBox) string {
	for _, known := range goonseshKnownSources {
		if strings.EqualFold(known["endpoint"], box.Endpoint) {
			return known["name"]
		}
	}
	if name := strings.TrimSpace(box.Name); name != "" {
		return name
	}
	if parsed, err := url.Parse(box.Endpoint); err == nil && parsed.Host != "" {
		return parsed.Host
	}
	return box.Endpoint
}

// goonseshLookupDue says what a video is due for: the databases, its file name, both or neither.
// has: it carries an id of one of the databases already (then it is found, whoever put it there).
func goonseshLookupDue(rec *goonseshLookup, has bool, sourcesKey, namesKey string, fileNames, again bool, now time.Time) (databases, names bool) {
	if rec == nil {
		rec = &goonseshLookup{}
	}
	if has || rec.Found != "" {
		return false, false
	}
	if sourcesKey != "" {
		databases = again || rec.Sources != sourcesKey || now.Sub(time.Unix(rec.At, 0)) > goonseshLookupAgain
	}
	if fileNames {
		names = again || rec.NamesAt == 0 || (rec.Names != namesKey && now.Sub(time.Unix(rec.NamesAt, 0)) > goonseshNamesAgain)
	}
	return databases, names
}

// goonseshWatchedSource notes when a database did not answer: a video it could not be asked about
// was not looked up, and a database that keeps failing is left alone for the rest of the run.
type goonseshWatchedSource struct {
	inner  identify.SceneScraper
	failed *bool
	inARow *int
}

func (s goonseshWatchedSource) ScrapeScenes(ctx context.Context, sceneID int) ([]*models.ScrapedScene, error) {
	if *s.inARow >= goonseshLookupFailures {
		*s.failed = true
		return nil, nil
	}
	results, err := s.inner.ScrapeScenes(ctx, sceneID)
	if err != nil {
		*s.failed = true
		*s.inARow++
		return nil, err
	}
	*s.inARow = 0
	return results, nil
}

func (s goonseshWatchedSource) String() string { return fmt.Sprint(s.inner) }

// goonseshAutomaticOptions: fill what is empty, add names, make the performers, studio and tags a
// database names. Not the cover: the library's covers follow their own rule (goonsesh_covers.go).
func goonseshAutomaticOptions() *identify.MetadataOptions {
	no, yes := false, true
	options := &identify.MetadataOptions{SetCoverImage: &no, SetOrganized: &no, SkipMultipleMatches: &yes, SkipSingleNamePerformers: &yes}
	for _, field := range []string{"studio", "performers", "tags"} {
		create := true
		options.FieldOptions = append(options.FieldOptions, &identify.FieldOptions{Field: field, Strategy: identify.FieldStrategyMerge, CreateMissing: &create})
	}
	return options
}

// goonseshChosenOptions: the member picked this result, so its title, date, description,
// code and director replace what is there. Studios, performers, tags and links are added.
func goonseshChosenOptions(cover bool) *identify.MetadataOptions {
	no := false
	options := &identify.MetadataOptions{SetCoverImage: &cover, SetOrganized: &no, SkipMultipleMatches: &no, SkipSingleNamePerformers: &no}
	for _, field := range []string{"title", "date", "production_date", "details", "code", "director"} {
		options.FieldOptions = append(options.FieldOptions, &identify.FieldOptions{Field: field, Strategy: identify.FieldStrategyOverwrite})
	}
	create := true
	options.FieldOptions = append(options.FieldOptions,
		&identify.FieldOptions{Field: "studio", Strategy: identify.FieldStrategyMerge, CreateMissing: &create},
		&identify.FieldOptions{Field: "performers", Strategy: identify.FieldStrategyMerge, CreateMissing: &create},
		&identify.FieldOptions{Field: "tags", Strategy: identify.FieldStrategyMerge, CreateMissing: &create},
	)
	return options
}

func goonseshSceneSource(ctx context.Context, repo models.Repository, scene *models.Scene, boxes []*models.StashBox) (string, error) {
	found := ""
	err := txn.WithReadTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
		if err := scene.LoadStashIDs(ctx, repo.Scene); err != nil {
			return err
		}
		for _, box := range boxes {
			for _, id := range scene.StashIDs.List() {
				if strings.EqualFold(id.Endpoint, box.Endpoint) {
					found = box.Endpoint
					return nil
				}
			}
		}
		return nil
	})
	return found, err
}

func goonseshNamesKey(ctx context.Context, repo models.Repository) string {
	var performers, studios, tags int
	_ = txn.WithReadTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
		performers, _ = repo.Performer.Count(ctx)
		studios, _ = repo.Studio.Count(ctx)
		tags, _ = repo.Tag.Count(ctx)
		return nil
	})
	return fmt.Sprintf("%d/%d/%d", performers, studios, tags)
}

// goonseshLookupParts is what a look-up works with: the library, the member's databases with a
// source for each (in their order), the file names' source (nil: off) and what fills a video in.
type goonseshLookupParts struct {
	repo       models.Repository
	boxes      []*models.StashBox
	databases  []identify.ScraperSource
	names      *identify.ScraperSource
	identifier func(options *identify.MetadataOptions, sources []identify.ScraperSource) *identify.SceneIdentifier
}

// lookUp looks every video up that is due (again: every video nothing knows yet, now). It answers
// how many videos the databases were asked about and how many one knew.
func (m *goonseshMetadataStore) lookUp(ctx context.Context, mgr *manager.Manager, again bool, progress func(float64)) (asked, found int) {
	_, fileNames := m.switches()
	parts := goonseshLookupParts{repo: mgr.Repository, boxes: goonseshSources(mgr.Config), identifier: mgr.GoonseshSceneIdentifier}
	for _, box := range parts.boxes {
		parts.databases = append(parts.databases, mgr.GoonseshStashBoxSource(box))
	}
	if fileNames {
		names := mgr.GoonseshFileNameSource()
		parts.names = &names
	}
	return m.lookUpWith(ctx, parts, again, progress)
}

func (m *goonseshMetadataStore) lookUpWith(ctx context.Context, parts goonseshLookupParts, again bool, progress func(float64)) (asked, found int) {
	if len(parts.boxes) == 0 && parts.names == nil {
		return 0, 0
	}
	m.mu.Lock()
	if m.running {
		m.mu.Unlock()
		return 0, 0
	}
	m.running = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.running = false
		m.state.LastRunAt = time.Now().Unix()
		m.save()
		m.mu.Unlock()
	}()

	repo, boxes := parts.repo, parts.boxes
	sourcesKey, namesKey := goonseshSourcesKey(boxes), goonseshNamesKey(ctx, repo)

	var ids []int
	organized, all := false, models.PerPageAll
	if err := txn.WithReadTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
		result, err := repo.Scene.Query(ctx, models.SceneQueryOptions{
			QueryOptions: models.QueryOptions{FindFilter: &models.FindFilterType{PerPage: &all}},
			SceneFilter:  &models.SceneFilterType{Organized: &organized},
		})
		if err != nil {
			return err
		}
		ids = result.IDs
		return nil
	}); err != nil {
		logger.Warnf("[goonsesh] metadata look-up: %v", err)
		return 0, 0
	}

	var failed bool
	var inARow int
	databases := make([]identify.ScraperSource, 0, len(parts.databases))
	for _, source := range parts.databases {
		source.Scraper = goonseshWatchedSource{inner: source.Scraper, failed: &failed, inARow: &inARow}
		databases = append(databases, source)
	}
	options := goonseshAutomaticOptions()

	_ = repo.WithDB(ctx, func(ctx context.Context) error {
		for i, id := range ids {
			if ctx.Err() != nil {
				return nil
			}
			if progress != nil && i%20 == 0 {
				progress(float64(i) / float64(len(ids)))
			}
			var scene *models.Scene
			if err := txn.WithReadTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
				var err error
				scene, err = repo.Scene.Find(ctx, id)
				return err
			}); err != nil || scene == nil {
				continue
			}
			has, err := goonseshSceneSource(ctx, repo, scene, boxes)
			if err != nil {
				continue
			}
			key := strconv.Itoa(id)
			m.mu.Lock()
			var rec goonseshLookup
			if kept := m.state.Scenes[key]; kept != nil {
				rec = *kept
			}
			m.mu.Unlock()
			askDatabases, askNames := goonseshLookupDue(&rec, has != "", sourcesKey, namesKey, parts.names != nil, again, time.Now())
			if has != "" && rec.Found == "" {
				// Found by somebody else's hand (Stash's own tagger, an imported library): noted, not asked.
				m.note(key, func(r *goonseshLookup) { r.Found = has })
			}
			if !askDatabases && !askNames {
				continue
			}
			var sources []identify.ScraperSource
			if askDatabases {
				sources = append(sources, databases...)
			}
			if askNames {
				sources = append(sources, *parts.names)
			}
			failed = false
			if err := parts.identifier(options, sources).Identify(ctx, scene); err != nil {
				logger.Warnf("[goonsesh] metadata for scene %d: %v", id, err)
			} else if err := txn.WithTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
				// What it found is its albums' too.
				_, err := goonseshVideoNamesOntoAlbums(ctx, repo, id)
				return err
			}); err != nil {
				logger.Warnf("[goonsesh] names of scene %d onto its albums: %v", id, err)
			}
			now := time.Now().Unix()
			var knownBy string
			if askDatabases {
				// Read again: the scene in hand is the one from before it was filled in.
				_ = txn.WithReadTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
					if fresh, err := repo.Scene.Find(ctx, id); err == nil && fresh != nil {
						scene = fresh
					}
					return nil
				})
				knownBy, _ = goonseshSceneSource(ctx, repo, scene, boxes)
			}
			databasesAnswered := askDatabases && !failed
			if databasesAnswered {
				asked++
				if knownBy != "" {
					found++
				}
			}
			m.note(key, func(r *goonseshLookup) {
				if databasesAnswered {
					r.At, r.Sources, r.Found = now, sourcesKey, knownBy
				}
				// The file name was read unless a database took the video first.
				if askNames && knownBy == "" {
					r.NamesAt, r.Names = now, namesKey
				}
			})
			if asked > 0 && asked%50 == 0 {
				m.mu.Lock()
				m.save()
				m.mu.Unlock()
			}
		}
		return nil
	})
	if progress != nil {
		progress(1)
	}
	if inARow >= goonseshLookupFailures {
		logger.Warnf("[goonsesh] a metadata database is not answering — the videos it was not asked about are asked next time")
	}
	return asked, found
}

func (m *goonseshMetadataStore) note(key string, change func(*goonseshLookup)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec := m.state.Scenes[key]
	if rec == nil {
		rec = &goonseshLookup{}
		m.state.Scenes[key] = rec
	}
	change(rec)
}

// goonseshLookupStep is the pipeline's step after a scan (goonsesh_tasks.go), and what "look them
// up now" runs. asked: the member asked for it, so the automatic switch does not matter; again: also
// the videos no database knew a short while ago.
func goonseshLookupStep(ctx context.Context, b *goonseshTaskBoard, mgr *manager.Manager, asked, again bool) {
	automatic, fileNames := goonseshMetadata.switches()
	if !asked && !automatic {
		return
	}
	if len(goonseshSources(mgr.Config)) == 0 && !fileNames {
		return
	}
	b.runOwnStep("lookup", "Looking your videos up", func(progress func(float64)) bool {
		looked, found := goonseshMetadata.lookUp(ctx, mgr, again, progress)
		if looked > 0 {
			logger.Infof("[goonsesh] metadata: %d of %d videos found in a database", found, looked)
		}
		return true
	})
}

// --- routes -----------------------------------------------------------------------------------

func mountGoonseshMetadataRoutes(r chi.Router, repo models.Repository) {
	r.Get(goonseshPrefix+"/api/metadata", goonseshMetadataHandler(repo))
	r.Post(goonseshPrefix+"/api/metadata/sources", goonseshMetadataAddSource)
	r.Post(goonseshPrefix+"/api/metadata/sources/delete", goonseshMetadataRemoveSource)
	r.Post(goonseshPrefix+"/api/metadata/settings", goonseshMetadataSettings)
	r.Post(goonseshPrefix+"/api/tasks/lookup", goonseshLookupNow)
}

type goonseshSourceView struct {
	Name     string `json:"name"`
	Endpoint string `json:"endpoint"`
	HasKey   bool   `json:"hasKey"`
}

func goonseshMetadataView(ctx context.Context, repo models.Repository) map[string]any {
	cfg := config.GetInstance()
	boxes := goonseshSources(cfg)
	sources := make([]goonseshSourceView, 0, len(boxes))
	for _, box := range boxes {
		sources = append(sources, goonseshSourceView{Name: goonseshSourceName(box), Endpoint: box.Endpoint, HasKey: box.APIKey != ""})
	}
	scenes := 0
	_ = txn.WithReadTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
		scenes, _ = repo.Scene.Count(ctx)
		return nil
	})
	m := goonseshMetadata
	automatic, fileNames := m.switches()
	m.mu.Lock()
	defer m.mu.Unlock()
	asked, found := 0, 0
	for _, rec := range m.state.Scenes {
		if rec.Found != "" {
			found++
		}
		if rec.At != 0 || rec.Found != "" {
			asked++
		}
	}
	return map[string]any{
		"sources":   sources,
		"known":     goonseshKnownSources,
		"automatic": automatic,
		"fileNames": fileNames,
		"running":   m.running,
		"lastRunAt": goonseshTime(time.Unix(m.state.LastRunAt, 0)),
		// How the library stands: its videos, those the databases were asked about, those one knew.
		"counts": map[string]int{"scenes": scenes, "asked": asked, "found": found},
	}
}

// goonseshMetadataHandler: GET /goonsesh/api/metadata — the member's metadata databases (never their
// keys), the public ones offered by name, the switches and how many videos are found.
func goonseshMetadataHandler(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		writeGoonseshJSON(w, http.StatusOK, goonseshMetadataView(r.Context(), repo))
	}
}

func goonseshMetadataAnswer(w http.ResponseWriter, r *http.Request) {
	writeGoonseshJSON(w, http.StatusOK, goonseshMetadataView(r.Context(), manager.GetInstance().Repository))
}

func goonseshSaveSources(boxes []*config.StashBoxInput) error {
	cfg := config.GetInstance()
	if err := cfg.ValidateStashBoxes(boxes); err != nil {
		return err
	}
	cfg.SetInterface(config.StashBoxes, boxes)
	return cfg.Write()
}

func goonseshSourceInputs(cfg *config.Config) []*config.StashBoxInput {
	var out []*config.StashBoxInput
	for _, box := range goonseshSources(cfg) {
		out = append(out, &config.StashBoxInput{Endpoint: box.Endpoint, APIKey: box.APIKey, Name: box.Name, MaxRequestsPerMinute: box.MaxRequestsPerMinute})
	}
	return out
}

// goonseshSourceProblem puts a database's refusal in the member's words.
func goonseshSourceProblem(err error) string {
	text := strings.ToLower(err.Error())
	switch {
	case strings.Contains(text, "doctype"):
		return "That address is not a metadata database."
	case strings.Contains(text, "signature is invalid"), strings.Contains(text, "unauthorized"), strings.Contains(text, "not authorized"),
		strings.Contains(text, "invalid character"), strings.Contains(text, "illegal base64"), strings.Contains(text, "segments"),
		strings.Contains(text, "no account"):
		return "That key didn't work. Copy it again from your account page there."
	case strings.Contains(text, "no such host"), strings.Contains(text, "timeout"), strings.Contains(text, "deadline"),
		strings.Contains(text, "connection"), strings.Contains(text, "request failed"):
		return "Couldn't reach it. Check the address and your connection, then try again."
	}
	return "It refused the key: " + err.Error()
}

// goonseshSourceAddress: a metadata database's address is https — the key travels with every
// request — or, without it, a database on the member's own network (their own stash-box).
func goonseshSourceAddress(endpoint string) bool {
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Host == "" || len(endpoint) > 300 {
		return false
	}
	switch parsed.Scheme {
	case "https":
		return true
	case "http":
		return localHostHeader(parsed.Host)
	}
	return false
}

// goonseshMetadataAddSource: POST /goonsesh/api/metadata/sources {endpoint, apiKey, name?} — adds a
// metadata database, or gives one that is there a new key. The key is tried first.
func goonseshMetadataAddSource(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Endpoint string `json:"endpoint"`
		APIKey   string `json:"apiKey"`
		Name     string `json:"name"`
	}
	if err := readGoonseshBody(r, &in); err != nil {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	in.Endpoint, in.APIKey, in.Name = strings.TrimSpace(in.Endpoint), strings.TrimSpace(in.APIKey), strings.TrimSpace(in.Name)
	if !goonseshSourceAddress(in.Endpoint) {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "That address is not a metadata database."})
		return
	}
	if in.APIKey == "" || len(in.APIKey) > 4000 {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "Paste the key from your account page there."})
		return
	}
	check, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if _, err := manager.GoonseshStashBoxUser(check, models.StashBox{Endpoint: in.Endpoint, APIKey: in.APIKey}); err != nil {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": goonseshSourceProblem(err)})
		return
	}
	cfg := config.GetInstance()
	boxes, replaced := goonseshSourceInputs(cfg), false
	for _, box := range boxes {
		if strings.EqualFold(box.Endpoint, in.Endpoint) {
			box.APIKey, replaced = in.APIKey, true
			if in.Name != "" {
				box.Name = in.Name
			}
		}
	}
	if !replaced {
		name := in.Name
		if name == "" {
			name = goonseshSourceName(&models.StashBox{Endpoint: in.Endpoint})
		}
		boxes = append(boxes, &config.StashBoxInput{Endpoint: in.Endpoint, APIKey: in.APIKey, Name: name})
	}
	if err := goonseshSaveSources(boxes); err != nil {
		writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": "Couldn't save it: " + err.Error()})
		return
	}
	// The videos nothing knew are worth asking about again now.
	goonseshStartLookup(false)
	goonseshMetadataAnswer(w, r)
}

// goonseshMetadataRemoveSource: POST /goonsesh/api/metadata/sources/delete {endpoint}. What it
// filled in stays in the library.
func goonseshMetadataRemoveSource(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Endpoint string `json:"endpoint"`
	}
	if err := readGoonseshBody(r, &in); err != nil || strings.TrimSpace(in.Endpoint) == "" {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	var kept []*config.StashBoxInput
	for _, box := range goonseshSourceInputs(config.GetInstance()) {
		if !strings.EqualFold(box.Endpoint, strings.TrimSpace(in.Endpoint)) {
			kept = append(kept, box)
		}
	}
	if kept == nil {
		kept = []*config.StashBoxInput{}
	}
	if err := goonseshSaveSources(kept); err != nil {
		writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": "Couldn't save it: " + err.Error()})
		return
	}
	goonseshMetadataAnswer(w, r)
}

// goonseshMetadataSettings: POST /goonsesh/api/metadata/settings {automatic?, fileNames?}.
func goonseshMetadataSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Automatic *bool `json:"automatic"`
		FileNames *bool `json:"fileNames"`
	}
	if err := readGoonseshBody(r, &in); err != nil || (in.Automatic == nil && in.FileNames == nil) {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	m := goonseshMetadata
	m.mu.Lock()
	if in.Automatic != nil {
		m.state.Automatic = in.Automatic
	}
	if in.FileNames != nil {
		m.state.FileNames = in.FileNames
	}
	m.save()
	m.mu.Unlock()
	goonseshMetadataAnswer(w, r)
}

// goonseshStartLookup runs the look-up by itself, outside a scan. False while one is running.
func goonseshStartLookup(again bool) bool {
	m := goonseshMetadata
	m.mu.Lock()
	running := m.running
	m.mu.Unlock()
	if running || config.GetInstance().IsNewSystem() {
		return false
	}
	go goonseshLookupStep(context.Background(), goonseshBoard, manager.GetInstance(), true, again)
	return true
}

// goonseshLookupNow: POST /goonsesh/api/tasks/lookup {"again": bool} — look the library up now.
// again: also the videos no database knew within the last month.
func goonseshLookupNow(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Again bool `json:"again"`
	}
	if r.ContentLength != 0 {
		if err := readGoonseshBody(r, &in); err != nil {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
			return
		}
	}
	started := goonseshStartLookup(in.Again)
	writeGoonseshJSON(w, http.StatusOK, map[string]bool{"started": started, "running": !started})
}

// --- one video ----------------------------------------------------------------------------------

type goonseshMatchView struct {
	Key        string   `json:"key"`
	Source     string   `json:"source"`
	Title      string   `json:"title"`
	Date       string   `json:"date,omitempty"`
	Studio     string   `json:"studio,omitempty"`
	Performers []string `json:"performers"`
	Tags       []string `json:"tags"`
	Details    string   `json:"details,omitempty"`
	Code       string   `json:"code,omitempty"`
	Director   string   `json:"director,omitempty"`
	URL        string   `json:"url,omitempty"`
	Duration   int      `json:"duration,omitempty"`
	HasImage   bool     `json:"hasImage"`
}

func goonseshText(value *string) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(*value)
}

func goonseshMatchViewOf(match goonseshResult) goonseshMatchView {
	scene := match.scene
	view := goonseshMatchView{
		Key: match.key, Source: match.source, Title: goonseshText(scene.Title), Date: goonseshText(scene.Date),
		Details: goonseshText(scene.Details), Code: goonseshText(scene.Code), Director: goonseshText(scene.Director),
		Performers: []string{}, Tags: []string{}, HasImage: goonseshText(scene.Image) != "",
	}
	if scene.Studio != nil {
		view.Studio = strings.TrimSpace(scene.Studio.Name)
	}
	for _, performer := range scene.Performers {
		if name := goonseshText(performer.Name); name != "" {
			view.Performers = append(view.Performers, name)
		}
	}
	for _, tag := range scene.Tags {
		if name := strings.TrimSpace(tag.Name); name != "" {
			view.Tags = append(view.Tags, name)
		}
	}
	if len(scene.URLs) > 0 {
		view.URL = scene.URLs[0]
	} else {
		view.URL = goonseshText(scene.URL)
	}
	if scene.Duration != nil {
		view.Duration = *scene.Duration
	}
	return view
}

func (m *goonseshMetadataStore) keepMatches(sceneID int, results []goonseshResult) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, kept := range m.matches {
		if time.Since(kept.at) > goonseshMatchesKept {
			delete(m.matches, id)
		}
	}
	m.matches[sceneID] = goonseshMatches{at: time.Now(), results: results}
}

func (m *goonseshMetadataStore) match(sceneID int, key string) *goonseshResult {
	m.mu.Lock()
	defer m.mu.Unlock()
	kept, ok := m.matches[sceneID]
	if !ok || time.Since(kept.at) > goonseshMatchesKept {
		return nil
	}
	for i := range kept.results {
		if kept.results[i].key == key {
			return &kept.results[i]
		}
	}
	return nil
}

// goonseshSceneMatches: GET /goonsesh/api/scene/{id}/matches?q= — what the member's metadata
// databases know about this video: by its fingerprints, or with q by words (a title, a performer).
func goonseshSceneMatches(w http.ResponseWriter, r *http.Request) {
	scene := goonseshSceneFromRequest(r)
	mgr := manager.GetInstance()
	boxes := goonseshSources(mgr.Config)
	if len(boxes) == 0 {
		writeGoonseshJSON(w, http.StatusOK, map[string]any{"sources": 0, "results": []goonseshMatchView{}})
		return
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if len(query) > 200 {
		query = query[:200]
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	var results []goonseshResult
	failures := 0
	var lastErr error
	_ = mgr.Repository.WithDB(ctx, func(ctx context.Context) error {
		for b, box := range boxes {
			scenes, err := mgr.GoonseshStashBoxScenes(ctx, box, scene.ID, query)
			if err != nil {
				failures++
				lastErr = err
				logger.Warnf("[goonsesh] asking %s about scene %d: %v", box.Endpoint, scene.ID, err)
				continue
			}
			for i, found := range scenes {
				if found == nil || len(results) >= 40 {
					continue
				}
				results = append(results, goonseshResult{
					key: fmt.Sprintf("%d-%d", b, i), endpoint: box.Endpoint, source: goonseshSourceName(box), scene: found,
				})
			}
		}
		return nil
	})
	if failures == len(boxes) && lastErr != nil {
		writeGoonseshJSON(w, http.StatusFailedDependency, map[string]string{"error": goonseshSourceProblem(lastErr)})
		return
	}
	goonseshMetadata.keepMatches(scene.ID, results)
	views := make([]goonseshMatchView, 0, len(results))
	for _, match := range results {
		views = append(views, goonseshMatchViewOf(match))
	}
	writeGoonseshJSON(w, http.StatusOK, map[string]any{"sources": len(boxes), "results": views})
}

// goonseshSceneMatchImage: GET /goonsesh/api/scene/{id}/matches/{key}/image — a result's picture.
func goonseshSceneMatchImage(w http.ResponseWriter, r *http.Request) {
	match := goonseshMetadata.match(goonseshSceneFromRequest(r).ID, chi.URLParam(r, "matchKey"))
	if match == nil || goonseshText(match.scene.Image) == "" {
		http.NotFound(w, r)
		return
	}
	data, err := utils.ProcessImageInput(r.Context(), *match.scene.Image)
	if err != nil || len(data) == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", http.DetectContentType(data))
	w.Header().Set("Cache-Control", "private, max-age=600")
	_, _ = w.Write(data)
}

// goonseshSceneMatchApply: POST /goonsesh/api/scene/{id}/match {key, cover} — the member takes a
// result: its title, date, description, code and director replace the video's, its
// studio, performers, tags and link are added; cover: its picture becomes the thumbnail.
func goonseshSceneMatchApply(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Key   string `json:"key"`
			Cover bool   `json:"cover"`
		}
		if err := readGoonseshBody(r, &in); err != nil || in.Key == "" {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
			return
		}
		scene := goonseshSceneFromRequest(r)
		match := goonseshMetadata.match(scene.ID, in.Key)
		if match == nil {
			writeGoonseshJSON(w, http.StatusConflict, map[string]string{"error": "Search again — these results are too old."})
			return
		}
		mgr := manager.GetInstance()
		cover := in.Cover && goonseshText(match.scene.Image) != ""
		source := manager.GoonseshOneScene(match.source, match.endpoint, match.scene)
		ctx := r.Context()
		err := repo.WithDB(ctx, func(ctx context.Context) error {
			return mgr.GoonseshSceneIdentifier(goonseshChosenOptions(cover), []identify.ScraperSource{source}).Identify(ctx, scene)
		})
		if err != nil {
			logger.Warnf("[goonsesh] taking a result for scene %d: %v", scene.ID, err)
			writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": "Couldn't fill this video in."})
			return
		}
		// The native metadata merge fills an empty studio. Add an extra
		// credit explicitly when a studio was already set.
		if picked := match.scene.Studio; scene.StudioID != nil && picked != nil && strings.TrimSpace(picked.Name) != "" {
			add := func(whole bool) error {
				return txn.WithTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
					change := goonseshCreditChange{Action: "add", Type: "studio", Name: picked.Name}
					if whole {
						id, err := identify.GoonseshStudio(ctx, match.endpoint, repo.Studio, picked)
						if err != nil {
							return err
						}
						change.ID = id
					}
					partial := models.NewScenePartial()
					if err := changeSceneStudio(ctx, repo, scene.ID, change, &partial); err != nil {
						return err
					}
					_, err := repo.Scene.UpdatePartial(ctx, scene.ID, partial)
					return err
				})
			}
			err := add(true)
			if err != nil {
				// Its picture could not be fetched, say: the name alone then.
				logger.Warnf("[goonsesh] studio %q of scene %d: %v", picked.Name, scene.ID, err)
				err = add(false)
			}
			if err != nil {
				writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": "Couldn't add the studio."})
				return
			}
		}
		// The names taken are its albums' too.
		if err := txn.WithTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
			_, err := goonseshVideoNamesOntoAlbums(ctx, repo, scene.ID)
			return err
		}); err != nil {
			logger.Warnf("[goonsesh] names of scene %d onto its albums: %v", scene.ID, err)
		}
		if cover {
			// The member chose this picture: no photo set replaces it (goonsesh_covers.go).
			if err := goonseshSceneCoverIsMembers(ctx, repo, scene.ID); err != nil {
				logger.Warnf("[goonsesh] cover of scene %d: %v", scene.ID, err)
			}
		}
		now := time.Now().Unix()
		goonseshMetadata.note(strconv.Itoa(scene.ID), func(rec *goonseshLookup) {
			rec.At, rec.Found = now, match.endpoint
		})
		goonseshMetadata.mu.Lock()
		goonseshMetadata.save()
		goonseshMetadata.mu.Unlock()
		writeGoonseshSceneDetail(w, r, repo, scene.ID)
	}
}
