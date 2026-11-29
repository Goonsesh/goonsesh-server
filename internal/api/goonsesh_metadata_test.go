package api

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/stashapp/stash/internal/identify"
	"github.com/stashapp/stash/pkg/match"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

func TestWhatAVideoIsDueFor(t *testing.T) {
	now := time.Unix(2_000_000_000, 0)
	ago := func(d time.Duration) int64 { return now.Add(-d).Unix() }
	for name, test := range map[string]struct {
		rec                  *goonseshLookup
		has                  bool
		sources, names       string
		fileNames, again     bool
		wantDatabases, wantN bool
	}{
		"never looked up":                  {nil, false, "a", "1/1/1", true, false, true, true},
		"no database, file names only":     {nil, false, "", "1/1/1", true, false, false, true},
		"file names switched off":          {nil, false, "a", "1/1/1", false, false, true, false},
		"it carries a database's id":       {nil, true, "a", "1/1/1", true, false, false, false},
		"a database knew it":               {&goonseshLookup{At: ago(time.Hour), Sources: "a", Found: "a"}, false, "a|b", "9/9/9", true, true, false, false},
		"nobody knew it yesterday":         {&goonseshLookup{At: ago(24 * time.Hour), Sources: "a", NamesAt: ago(time.Hour), Names: "1/1/1"}, false, "a", "1/1/1", true, false, false, false},
		"nobody knew it five weeks ago":    {&goonseshLookup{At: ago(35 * 24 * time.Hour), Sources: "a", NamesAt: ago(time.Hour), Names: "1/1/1"}, false, "a", "1/1/1", true, false, true, false},
		"a database was added since":       {&goonseshLookup{At: ago(time.Hour), Sources: "a", NamesAt: ago(time.Hour), Names: "1/1/1"}, false, "a|b", "1/1/1", true, false, true, false},
		"asked for again":                  {&goonseshLookup{At: ago(time.Hour), Sources: "a", NamesAt: ago(time.Hour), Names: "1/1/1"}, false, "a", "1/1/1", true, true, true, true},
		"new names, read an hour ago":      {&goonseshLookup{At: ago(time.Hour), Sources: "a", NamesAt: ago(time.Hour), Names: "1/1/1"}, false, "a", "2/1/1", true, false, false, false},
		"new names, read the day before":   {&goonseshLookup{At: ago(time.Hour), Sources: "a", NamesAt: ago(30 * time.Hour), Names: "1/1/1"}, false, "a", "2/1/1", true, false, false, true},
		"same names, read the day before":  {&goonseshLookup{At: ago(time.Hour), Sources: "a", NamesAt: ago(30 * time.Hour), Names: "1/1/1"}, false, "a", "1/1/1", true, false, false, false},
		"the databases were never reached": {&goonseshLookup{NamesAt: ago(time.Hour), Names: "1/1/1"}, false, "a", "1/1/1", true, false, true, false},
	} {
		databases, names := goonseshLookupDue(test.rec, test.has, test.sources, test.names, test.fileNames, test.again, now)
		if databases != test.wantDatabases || names != test.wantN {
			t.Errorf("%s: databases %v, file names %v", name, databases, names)
		}
	}
}

func TestAMetadataDatabasesNameAndKeyOfTheSet(t *testing.T) {
	boxes := []*models.StashBox{{Endpoint: "https://StashDB.org/graphql"}, {Endpoint: "https://box.example/graphql", Name: "Mine"}, {Endpoint: "https://other.example/graphql"}}
	if got := goonseshSourcesKey(boxes); got != "https://box.example/graphql|https://other.example/graphql|https://stashdb.org/graphql" {
		t.Errorf("key = %q", got)
	}
	for i, want := range []string{"StashDB", "Mine", "other.example"} {
		if got := goonseshSourceName(boxes[i]); got != want {
			t.Errorf("name of %s = %q, want %q", boxes[i].Endpoint, got, want)
		}
	}
}

// --- a look-up against a library ----------------------------------------------------------------

// fakeDatabase answers like a stash-box source: what it knows, with the names the library already
// has matched to them (as the real source does), so that a second video of a studio finds the first's.
type fakeDatabase struct {
	repo     models.Repository
	endpoint string
	knows    map[int]*models.ScrapedScene
	down     bool
	calls    int
}

func (d *fakeDatabase) ScrapeScenes(ctx context.Context, sceneID int) ([]*models.ScrapedScene, error) {
	d.calls++
	if d.down {
		return nil, errors.New("request failed")
	}
	scene := d.knows[sceneID]
	if scene == nil {
		return nil, nil
	}
	matcher := match.SceneRelationships{PerformerFinder: d.repo.Performer, TagFinder: d.repo.Tag, StudioFinder: d.repo.Studio}
	if err := txn.WithReadTxn(ctx, d.repo.TxnManager, func(ctx context.Context) error {
		return matcher.MatchRelationships(ctx, scene, d.endpoint)
	}); err != nil {
		return nil, err
	}
	return []*models.ScrapedScene{scene}, nil
}

type noHooks struct{}

func (noHooks) ExecuteSceneUpdatePostHooks(context.Context, models.SceneUpdateInput, []string) {}

type lookupLibrary struct {
	*coverLibrary
	store *goonseshMetadataStore
}

func newLookupLibrary(t *testing.T) *lookupLibrary {
	store := &goonseshMetadataStore{matches: map[int]goonseshMatches{}, path: filepath.Join(t.TempDir(), goonseshMetadataFile)}
	store.state.Scenes = map[string]*goonseshLookup{}
	return &lookupLibrary{coverLibrary: newCoverLibrary(t), store: store}
}

func (l *lookupLibrary) video(name string, scene models.Scene) int {
	l.t.Helper()
	var id int
	l.write(func(ctx context.Context) error {
		file := &models.VideoFile{BaseFile: l.base(name), Width: 1920, Height: 1080, Format: "mp4", VideoCodec: "h264", AudioCodec: "aac", Duration: 60, FrameRate: 30, BitRate: 1000}
		if err := l.repo.File.Create(ctx, file); err != nil {
			return err
		}
		if err := l.repo.Scene.Create(ctx, &scene, []models.FileID{file.ID}); err != nil {
			return err
		}
		id = scene.ID
		return nil
	})
	return id
}

func (l *lookupLibrary) parts(boxes []*models.StashBox, databases []*fakeDatabase, names identify.SceneScraper) goonseshLookupParts {
	parts := goonseshLookupParts{repo: l.repo, boxes: boxes}
	for i, database := range databases {
		database.repo, database.endpoint = l.repo, boxes[i].Endpoint
		parts.databases = append(parts.databases, identify.ScraperSource{Name: boxes[i].Endpoint, Scraper: database, RemoteSite: boxes[i].Endpoint})
	}
	if names != nil {
		parts.names = &identify.ScraperSource{Name: "file names", Scraper: names}
	}
	parts.identifier = func(options *identify.MetadataOptions, sources []identify.ScraperSource) *identify.SceneIdentifier {
		return &identify.SceneIdentifier{
			TxnManager: l.repo.TxnManager, SceneReaderUpdater: l.repo.Scene, StudioReaderWriter: l.repo.Studio,
			PerformerCreator: l.repo.Performer, TagFinderCreator: l.repo.Tag,
			DefaultOptions: options, Sources: sources, SceneUpdatePostHookExecutor: noHooks{},
		}
	}
	return parts
}

type filledScene struct {
	title, date, studio string
	performers, tags    []string
	stashIDs            int
}

func (l *lookupLibrary) read(id int) filledScene {
	l.t.Helper()
	var out filledScene
	if err := txn.WithReadTxn(context.Background(), l.repo.TxnManager, func(ctx context.Context) error {
		scene, err := l.repo.Scene.Find(ctx, id)
		if err != nil {
			return err
		}
		out.title = scene.Title
		if scene.Date != nil {
			out.date = scene.Date.String()
		}
		if scene.StudioID != nil {
			studio, err := l.repo.Studio.Find(ctx, *scene.StudioID)
			if err != nil {
				return err
			}
			out.studio = studio.Name
		}
		performers, err := l.repo.Performer.FindBySceneID(ctx, id)
		if err != nil {
			return err
		}
		for _, performer := range performers {
			out.performers = append(out.performers, performer.Name)
		}
		tags, err := l.repo.Tag.FindBySceneID(ctx, id)
		if err != nil {
			return err
		}
		for _, tag := range tags {
			out.tags = append(out.tags, tag.Name)
		}
		if err := scene.LoadStashIDs(ctx, l.repo.Scene); err != nil {
			return err
		}
		out.stashIDs = len(scene.StashIDs.List())
		return nil
	}); err != nil {
		l.t.Fatal(err)
	}
	return out
}

func text(value string) *string { return &value }

func knownScene(remoteID string) *models.ScrapedScene {
	return &models.ScrapedScene{
		Title: text("The Real Title"), Date: text("2024-05-06"), Details: text("What happens."),
		Studio:       &models.ScrapedStudio{Name: "Some Studio"},
		Performers:   []*models.ScrapedPerformer{{Name: text("Jane Doe")}, {Name: text("Mononym")}},
		Tags:         []*models.ScrapedTag{{Name: "Outdoor"}},
		RemoteSiteID: text(remoteID),
	}
}

// A video a database knows is filled in — what is empty, and its names — and a video the member
// titled keeps its title. A video nobody knows is asked about once, not at every scan; a video marked
// organized is never asked about.
func TestLookingALibraryUp(t *testing.T) {
	lib := newLookupLibrary(t)
	box := &models.StashBox{Endpoint: "https://box.example/graphql"}
	empty := lib.video("a.mp4", models.Scene{})
	titled := lib.video("b.mp4", models.Scene{Title: "Mine"})
	unknown := lib.video("c.mp4", models.Scene{})
	organized := lib.video("d.mp4", models.Scene{Organized: true})
	database := &fakeDatabase{knows: map[int]*models.ScrapedScene{
		empty: knownScene("remote-a"), titled: knownScene("remote-b"), organized: knownScene("remote-d"),
	}}
	parts := lib.parts([]*models.StashBox{box}, []*fakeDatabase{database}, nil)

	asked, found := lib.store.lookUpWith(context.Background(), parts, false, nil)
	if asked != 3 || found != 2 {
		t.Fatalf("asked about %d videos, %d found; want 3 and 2", asked, found)
	}
	got := lib.read(empty)
	if got.title != "The Real Title" || got.date != "2024-05-06" || got.studio != "Some Studio" || got.stashIDs != 1 {
		t.Errorf("the empty video: %+v", got)
	}
	// A performer known by one word is not made up by a look-up nobody watched.
	if fmt.Sprint(got.performers) != "[Jane Doe]" || fmt.Sprint(got.tags) != "[Outdoor]" {
		t.Errorf("the empty video's names: %v %v", got.performers, got.tags)
	}
	if got := lib.read(titled); got.title != "Mine" || got.studio != "Some Studio" || len(got.performers) != 1 {
		t.Errorf("the titled video: %+v", got)
	}
	if got := lib.read(organized); got.title != "" || got.stashIDs != 0 {
		t.Errorf("the organized video was touched: %+v", got)
	}
	if rec := lib.store.state.Scenes[fmt.Sprint(unknown)]; rec == nil || rec.At == 0 || rec.Found != "" {
		t.Errorf("the unknown video's record: %+v", rec)
	}

	// The next scan asks nothing again.
	database.calls = 0
	if asked, _ := lib.store.lookUpWith(context.Background(), parts, false, nil); asked != 0 || database.calls != 0 {
		t.Errorf("asked again right away: %d videos, %d calls", asked, database.calls)
	}
	// Asked for by the member: the one nobody knew, and only that one.
	if asked, _ := lib.store.lookUpWith(context.Background(), parts, true, nil); asked != 1 || database.calls != 1 {
		t.Errorf("again: %d videos, %d calls", asked, database.calls)
	}
	// A second database: the unknown one is its to answer.
	second := &fakeDatabase{knows: map[int]*models.ScrapedScene{unknown: knownScene("remote-c")}}
	both := lib.parts([]*models.StashBox{box, {Endpoint: "https://second.example/graphql"}}, []*fakeDatabase{database, second}, nil)
	if asked, found := lib.store.lookUpWith(context.Background(), both, false, nil); asked != 1 || found != 1 || second.calls != 1 {
		t.Errorf("after a database was added: asked %d, found %d, calls %d", asked, found, second.calls)
	}
	if got := lib.read(unknown); got.title != "The Real Title" {
		t.Errorf("the video the second database knew: %+v", got)
	}

	// What was looked up is kept across a restart.
	again := &goonseshMetadataStore{path: lib.store.path}
	goonseshMetadata, again = again, goonseshMetadata
	t.Cleanup(func() { goonseshMetadata = again })
	loadGoonseshMetadataFor(filepath.Dir(lib.store.path), true)
	if rec := goonseshMetadata.state.Scenes[fmt.Sprint(empty)]; rec == nil || rec.Found != box.Endpoint {
		t.Errorf("not kept: %+v", rec)
	}
}

// A database that does not answer: the videos count as not asked, and after a few failures in a row
// it is left alone for the run. The next run asks them all.
func TestADatabaseThatDoesNotAnswer(t *testing.T) {
	lib := newLookupLibrary(t)
	box := &models.StashBox{Endpoint: "https://box.example/graphql"}
	var ids []int
	for i := 0; i < 8; i++ {
		ids = append(ids, lib.video(fmt.Sprintf("v%d.mp4", i), models.Scene{}))
	}
	database := &fakeDatabase{knows: map[int]*models.ScrapedScene{}, down: true}
	parts := lib.parts([]*models.StashBox{box}, []*fakeDatabase{database}, nil)

	if asked, _ := lib.store.lookUpWith(context.Background(), parts, false, nil); asked != 0 {
		t.Errorf("%d videos count as asked", asked)
	}
	if database.calls != goonseshLookupFailures {
		t.Errorf("kept calling a database that is down: %d calls", database.calls)
	}
	database.down, database.calls = false, 0
	database.knows[ids[7]] = knownScene("remote")
	if asked, found := lib.store.lookUpWith(context.Background(), parts, false, nil); asked != 8 || found != 1 {
		t.Errorf("once it answers: asked %d, found %d", asked, found)
	}
}

type fakeNames struct {
	performer map[int]int // scene → a performer of the library
	calls     int
}

func (n *fakeNames) ScrapeScenes(_ context.Context, sceneID int) ([]*models.ScrapedScene, error) {
	n.calls++
	id, ok := n.performer[sceneID]
	if !ok {
		return nil, nil
	}
	stored := fmt.Sprint(id)
	return []*models.ScrapedScene{{Performers: []*models.ScrapedPerformer{{Name: text("Jane Doe"), StoredID: &stored}}}}, nil
}

// A video no database knows gets the names its file name carries; one a database knows does not
// need them.
func TestNamesFromFileNamesWhereNoDatabaseKnowsTheVideo(t *testing.T) {
	lib := newLookupLibrary(t)
	box := &models.StashBox{Endpoint: "https://box.example/graphql"}
	var jane int
	lib.write(func(ctx context.Context) error {
		performer := &models.Performer{Name: "Jane Doe"}
		if err := lib.repo.Performer.Create(ctx, &models.CreatePerformerInput{Performer: performer}); err != nil {
			return err
		}
		jane = performer.ID
		return nil
	})
	known := lib.video("known.mp4", models.Scene{})
	named := lib.video("Jane Doe at the pool.mp4", models.Scene{})
	plain := lib.video("VID_0001.mp4", models.Scene{})
	database := &fakeDatabase{knows: map[int]*models.ScrapedScene{known: knownScene("remote")}}
	names := &fakeNames{performer: map[int]int{named: jane, known: jane}}

	lib.store.lookUpWith(context.Background(), lib.parts([]*models.StashBox{box}, []*fakeDatabase{database}, names), false, nil)
	if got := lib.read(named); fmt.Sprint(got.performers) != "[Jane Doe]" || got.stashIDs != 0 {
		t.Errorf("the video named after her: %+v", got)
	}
	if got := lib.read(plain); len(got.performers) != 0 {
		t.Errorf("the video with a camera's name: %+v", got)
	}
	if names.calls != 2 {
		t.Errorf("file names read for %d videos, want the 2 no database knew", names.calls)
	}
	// With no database at all the file names still do their part.
	lib2 := newLookupLibrary(t)
	onlyNamed := lib2.video("x.mp4", models.Scene{})
	names2 := &fakeNames{performer: map[int]int{}}
	if asked, _ := lib2.store.lookUpWith(context.Background(), lib2.parts(nil, nil, names2), false, nil); asked != 0 || names2.calls != 1 {
		t.Errorf("file names only: asked %d, read %d (scene %d)", asked, names2.calls, onlyNamed)
	}
}

func TestAResultInTheMembersWords(t *testing.T) {
	scene := knownScene("remote")
	scene.URLs = []string{"https://some-studio.example/the-real-title"}
	duration := 1800
	scene.Duration = &duration
	view := goonseshMatchViewOf(goonseshResult{key: "0-0", source: "StashDB", endpoint: "https://stashdb.org/graphql", scene: scene})
	if view.Key != "0-0" || view.Source != "StashDB" || view.Title != "The Real Title" || view.Studio != "Some Studio" ||
		len(view.Performers) != 2 || len(view.Tags) != 1 || view.URL == "" || view.Duration != 1800 || view.HasImage {
		t.Errorf("view = %+v", view)
	}
	for problem, want := range map[string]string{
		"<!doctype html>":                         "That address is not a metadata database.",
		"token signature is invalid":              "That key didn't work. Copy it again from your account page there.",
		"dial tcp: lookup x: no such host":        "Couldn't reach it. Check the address and your connection, then try again.",
		"context deadline exceeded":               "Couldn't reach it. Check the address and your connection, then try again.",
		"something nobody has seen before":        "It refused the key: something nobody has seen before",
		"invalid character '<' looking for value": "That key didn't work. Copy it again from your account page there.",
	} {
		if got := goonseshSourceProblem(errors.New(problem)); got != want {
			t.Errorf("%q → %q, want %q", problem, got, want)
		}
	}
}

func TestWhereAMetadataDatabaseMayBe(t *testing.T) {
	for address, want := range map[string]bool{
		"https://stashdb.org/graphql": true, "http://192.168.0.5:9998/graphql": true, "http://localhost:9998/graphql": true,
		"http://stashdb.org/graphql": false, "ftp://stashdb.org": false, "stashdb.org/graphql": false, "": false,
	} {
		if got := goonseshSourceAddress(address); got != want {
			t.Errorf("%q: %v, want %v", address, got, want)
		}
	}
}

// An update must not start changing a library somebody built by hand: names from file names are
// off for a library that was there before, on for one set up from now on, and a choice once made
// is kept either way.
func TestNamesFromFileNamesStartOffForALibraryThatWasThereBefore(t *testing.T) {
	kept := goonseshMetadata
	t.Cleanup(func() { goonseshMetadata = kept })
	switches := func(dir string, existing bool) (bool, bool) {
		goonseshMetadata = &goonseshMetadataStore{matches: map[int]goonseshMatches{}}
		loadGoonseshMetadataFor(dir, existing)
		return goonseshMetadata.switches()
	}
	updated := t.TempDir()
	if automatic, fileNames := switches(updated, true); !automatic || fileNames {
		t.Errorf("an updated library: automatic %v, file names %v", automatic, fileNames)
	}
	// Switched on by the member, and still on after a restart.
	on := true
	goonseshMetadata.state.FileNames = &on
	goonseshMetadata.save()
	if _, fileNames := switches(updated, true); !fileNames {
		t.Error("the member's choice was not kept")
	}
	if automatic, fileNames := switches(t.TempDir(), false); !automatic || !fileNames {
		t.Errorf("a new library: automatic %v, file names %v", automatic, fileNames)
	}
}
