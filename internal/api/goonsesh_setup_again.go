package api

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/stashapp/stash/internal/goonsesh"
	"github.com/stashapp/stash/internal/manager"
	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/internal/manager/task"
	"github.com/stashapp/stash/pkg/logger"
	"github.com/stashapp/stash/pkg/sqlite"
	"github.com/stashapp/stash/pkg/txn"
)

// Setting up again: a member who started with the wrong folders, or who finds out later that their
// Stash library can come along, answers the first question a second time, in the running server. The
// account, the settings and the covers and previews already made stay.
//
//   - Folders: the library stays and only its folders change.
//   - A Stash library: it is made ready beside the one in use, which keeps working meanwhile. Only
//     when the new one opens does the server go on with it. The old one is put aside, whole, in
//     "previous" beside it, and can be chosen again like any Goonsesh Server folder.
//   - A Goonsesh Server folder is used where it is; the library in use stays where that is.
//
// Both libraries name their pictures and previews by content, so they share those folders.

const goonseshPreviousFolder = "previous"

// goonseshImportPlan is a library that comes along, with its folders as they are called here.
type goonseshImportPlan struct {
	install *goonsesh.StashInstall
	stashes []*config.StashConfigInput
	moved   map[string]string // a folder as the library names it → where it is on this computer
}

// inPlace: a Goonsesh Server folder is used where it is, nothing is copied.
func (p *goonseshImportPlan) inPlace() bool { return p.install.Kind == goonsesh.KindServer }

// planGoonseshImport checks what the member chose for the library's folders.
func planGoonseshImport(in setupFinishInput, install *goonsesh.StashInstall, appSchema uint) (*goonseshImportPlan, error) {
	plan := &goonseshImportPlan{install: install, moved: map[string]string{}}
	if err := goonseshImportFits(install, appSchema); err != nil {
		return nil, err
	}
	for _, folder := range install.Folders {
		path := folder.Path
		moved, named := in.Moved[folder.Path]
		if folder.Missing || named {
			if !named {
				return nil, errors.New("Say where this folder is on this computer: " + folder.Path)
			}
			if strings.TrimSpace(moved) == "" {
				continue // left out
			}
			var ok bool
			if path, ok = goonseshUsableFolder(moved); !ok {
				return nil, errors.New("This folder can't be used: " + moved)
			}
			plan.moved[folder.Path] = path
		}
		plan.stashes = append(plan.stashes, &config.StashConfigInput{
			Path: path, ExcludeVideo: folder.ExcludeVideo, ExcludeImage: folder.ExcludeImage,
		})
	}
	// A Goonsesh Server folder without any is fine: the member adds folders afterwards.
	if len(plan.stashes) == 0 && !plan.inPlace() {
		return nil, errors.New("Choose at least one folder.")
	}
	return plan, nil
}

// goonseshImportFits: this version can take the library over.
func goonseshImportFits(install *goonsesh.StashInstall, appSchema uint) error {
	switch {
	case install.SchemaVersion > appSchema && install.Kind == goonsesh.KindServer:
		return errors.New("This library is from a newer Goonsesh Server. Update Goonsesh Server, then choose it again.")
	case install.SchemaVersion > appSchema:
		return errors.New("This Stash is newer than this Goonsesh Server. Update Goonsesh Server, then bring the library over.")
	case install.Remote != nil && install.SchemaVersion < goonsesh.RemoteOldestSchema:
		return errors.New("This Stash is too old to be read over the network. Update Stash there, then try again.")
	}
	return nil
}

func goonseshUsableFolder(path string) (string, bool) {
	path = filepath.Clean(strings.TrimSpace(path))
	info, err := os.Stat(path)
	return path, filepath.IsAbs(path) && err == nil && info.IsDir()
}

// copyGoonseshImport writes the library's database to dest, with its folders named as they are here.
func copyGoonseshImport(ctx context.Context, plan *goonseshImportPlan, dest string, appSchema uint) error {
	if remote := plan.install.Remote; remote != nil {
		goonseshSetupWork.say("Stash is preparing a copy of your library…", -1)
		if err := remote.CopyDatabase(ctx, dest, func(done, total int64) {
			part := -1.0
			if total > 0 {
				part = float64(done) / float64(total)
			}
			goonseshSetupWork.say("Bringing your library over…", part)
		}); err != nil {
			return goonseshCopyError(ctx, err)
		}
		// What came, not what Stash said of itself before: it may have been updated since.
		came := *plan.install
		came.SchemaVersion = goonsesh.DatabaseSchema(dest)
		if err := goonseshImportFits(&came, appSchema); err != nil {
			goonsesh.RemoveDatabase(dest)
			return err
		}
	} else {
		goonseshSetupWork.say("Copying your library…", -1)
		if err := goonsesh.CopyStashDatabase(plan.install.DatabaseFile, dest); err != nil {
			return err
		}
	}
	nameGoonseshFolders(dest, plan)
	return ctx.Err()
}

// nameGoonseshFolders: not fatal, the scan finds the videos again by their content, only slower.
func nameGoonseshFolders(database string, plan *goonseshImportPlan) {
	renamed, err := goonsesh.MoveFolders(database, plan.moved)
	if err != nil {
		logger.Warnf("[goonsesh] naming the library's folders as they are here: %v", err)
	} else if renamed > 0 {
		logger.Infof("[goonsesh] %d folders of the library have their place on this computer", renamed)
	}
}

// setGoonseshUpAgain puts the server on the library of the plan. On an error the server still runs
// on the one it had.
func setGoonseshUpAgain(ctx context.Context, mgr *manager.Manager, plan *goonseshImportPlan) (err error) {
	cfg := mgr.Config
	goonseshSetupWork.say("Stopping what is running…", -1)
	if !stopGoonseshLibraryWork(ctx, mgr) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("The library is still busy. Try again in a minute.")
	}

	current := cfg.GetDatabasePath()
	coming := plan.install.DatabaseFile
	if plan.inPlace() {
		nameGoonseshFolders(coming, plan)
	} else {
		coming = filepath.Join(filepath.Dir(current), "goonsesh-setup.sqlite")
		goonsesh.RemoveDatabase(coming)
		defer goonsesh.RemoveDatabase(coming)
		if err := goonseshRoomFor(plan, current); err != nil {
			return err
		}
		if err := copyGoonseshImport(ctx, plan, coming, mgr.Database.AppSchemaVersion()); err != nil {
			return err
		}
	}

	// The folders first: bringing an older library up to date asks the config for them.
	before := cfg.GetStashPaths()
	places := goonseshStoragePaths(cfg)
	storage := cfg.GetBlobsStorage()
	restore := func() {
		cfg.SetInterface(config.Stash, []*config.StashConfig(before))
		cfg.SetString(config.Database, places.Database)
		cfg.SetString(config.Generated, places.Generated)
		cfg.SetString(config.Cache, places.Cache)
		if places.Blobs != "" {
			cfg.SetString(config.BlobsPath, places.Blobs)
		}
		cfg.SetInterface(config.BlobsStorage, storage)
		if err := cfg.Write(); err != nil {
			logger.Errorf("[goonsesh] putting the settings back: %v", err)
		}
		mgr.RefreshConfig()
		mgr.SetBlobStoreOptions()
	}
	cfg.SetInterface(config.Stash, plan.stashes)
	if err := updateGoonseshLibrary(ctx, mgr, coming); err != nil {
		restore()
		return err
	}
	if err := ctx.Err(); err != nil {
		restore()
		return err
	}

	// From here to the end nothing waits for the member any more: it is the switch itself.
	goonseshSetupWork.holdOn(true)
	defer goonseshSetupWork.holdOn(false)
	goonseshSetupWork.say("Switching to your library…", -1)
	names := rememberGoonseshNames(mgr)
	work := context.Background()
	if plan.inPlace() {
		if err := mgr.Database.SwitchTo(work, coming); err != nil {
			restore()
			return err
		}
		// The one that is left keeps what its database does not say, to be chosen again as it is. The
		// data folder's own would go stale beside its config.yml, so it lasts only while it is left.
		root, dataDir := plan.install.ServerFolderRoot(), config.GoonseshDataDir()
		if filepath.Base(current) == goonsesh.ServerDatabaseName {
			if err := goonsesh.WritePreviousLibrary(filepath.Dir(current), goonseshLibrarySettings(cfg, before)); err != nil {
				logger.Warnf("[goonsesh] noting the previous library's settings: %v", err)
			}
		}
		if filepath.Clean(root) == filepath.Clean(dataDir) {
			_ = os.Remove(filepath.Join(root, goonsesh.LibraryFileName))
		}
		cfg.SetString(config.Database, coming)
		cfg.SetString(config.Generated, plan.install.GeneratedDir)
		cfg.SetString(config.Cache, filepath.Join(root, "cache"))
		if plan.install.BlobsInDatabase {
			cfg.SetInterface(config.BlobsStorage, config.BlobStorageTypeDatabase)
		} else {
			cfg.SetInterface(config.BlobsStorage, config.BlobStorageTypeFilesystem)
			cfg.SetString(config.BlobsPath, plan.install.BlobsDir)
		}
	} else if err := replaceGoonseshDatabase(work, mgr, current, coming, before); err != nil {
		var moved errGoonseshLibraryMoved
		if errors.As(err, &moved) {
			places.Database = moved.to
		}
		restore()
		return err
	}
	for key, value := range plan.install.Settings {
		// Its sign-in is of the Stash server itself; this one keeps its own.
		if key != config.Username && key != config.Password {
			cfg.SetInterface(key, value)
		}
	}
	if err := cfg.Write(); err != nil {
		logger.Errorf("[goonsesh] saving the new library's settings: %v", err)
	}
	mgr.RefreshConfig()
	mgr.SetBlobStoreOptions()
	mgr.RefreshStreamManager()
	forgetGoonseshLibrary(mgr, names)
	if agent := goonsesh.Current(); agent != nil {
		agent.BeatNow() // goonsesh learns at once that this computer keeps a library
	}
	logger.Infof("[goonsesh] set up again (%s): %d folder(s)", plan.install.Kind, len(plan.stashes))
	return nil
}

// goonseshRoomFor: the copy, and the library in use put aside, both beside the one in use.
func goonseshRoomFor(plan *goonseshImportPlan, current string) error {
	size := func(path string) int64 {
		if info, err := os.Stat(path); err == nil {
			return info.Size()
		}
		return 0
	}
	need := size(current) + goonseshStorageSpare
	if plan.install.Remote == nil {
		need += size(plan.install.DatabaseFile)
	}
	dir := filepath.Dir(current)
	if free := goonsesh.FreeBytes(dir); free >= 0 && free < need {
		return errors.New("Not enough space: setting up again needs " + goonsesh.HumanBytes(need) + " in " + dir +
			", the drive has " + goonsesh.HumanBytes(free) + " free.")
	}
	return nil
}

// updateGoonseshLibrary brings a library file up to this version, before anything uses it.
func updateGoonseshLibrary(ctx context.Context, mgr *manager.Manager, path string) error {
	next := sqlite.NewDatabase()
	next.SetBlobStoreOptions(sqlite.BlobStoreOptions{
		UseFilesystem: mgr.Config.GetBlobsStorage() == config.BlobStorageTypeFilesystem,
		UseDatabase:   mgr.Config.GetBlobsStorage() == config.BlobStorageTypeDatabase,
		Path:          mgr.Config.GetBlobsPath(),
	})
	err := next.Open(path)
	var older *sqlite.MigrationNeededError
	if errors.As(err, &older) {
		err = runGoonseshMigration(ctx, mgr, next)
	}
	_ = next.Close()
	if err != nil {
		return err
	}
	return goonsesh.SettleDatabase(path)
}

// runGoonseshMigration runs to its end once it started: half of it is no library.
func runGoonseshMigration(ctx context.Context, mgr *manager.Manager, db *sqlite.Database) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	goonseshSetupWork.holdOn(true)
	defer goonseshSetupWork.holdOn(false)
	migrate := &task.MigrateJob{Config: mgr.Config, Database: db}
	if err := migrate.PreExecute(); err != nil {
		return err
	}
	id := mgr.JobManager.Add(context.WithoutCancel(ctx), "Updating your Stash library for Goonsesh Server…", migrate)
	if !waitForJob(mgr, id) {
		return errors.New("This library could not be updated for Goonsesh Server. Nothing was changed in your Stash.")
	}
	return nil
}

// errGoonseshLibraryMoved: the switch failed and so did the way back; the library runs from where it
// was put aside.
type errGoonseshLibraryMoved struct{ to string }

func (e errGoonseshLibraryMoved) Error() string { return "Your library is now in " + e.to + "." }

// replaceGoonseshDatabase puts the library in use aside and the coming one in its place.
func replaceGoonseshDatabase(ctx context.Context, mgr *manager.Manager, current, coming string, folders config.StashConfigs) error {
	base := filepath.Dir(current)
	if parent := filepath.Dir(base); filepath.Base(parent) == goonseshPreviousFolder {
		base = filepath.Dir(parent) // the one in use was put aside once itself
	}
	aside := filepath.Join(base, goonseshPreviousFolder, time.Now().Format("2006-01-02 15.04.05"))
	if err := os.MkdirAll(aside, 0o755); err != nil {
		return err
	}
	old := filepath.Join(aside, goonsesh.ServerDatabaseName)
	// The server runs on from the copy, so the file in its place is free.
	if err := mgr.Database.MoveTo(ctx, old); err != nil {
		_ = os.RemoveAll(aside)
		return err
	}
	err := placeGoonseshDatabase(coming, current)
	if err == nil {
		err = mgr.Database.SwitchTo(ctx, current)
	}
	if err != nil {
		goonsesh.RemoveDatabase(current)
		if backErr := mgr.Database.MoveTo(ctx, current); backErr != nil {
			// It runs on where it is; the settings say so, or the next start would find nothing.
			logger.Errorf("[goonsesh] the library stays in %s: %v", aside, backErr)
			return errors.Join(err, errGoonseshLibraryMoved{old})
		}
		_ = os.RemoveAll(aside)
		return err
	}
	// Beside it what its database does not say, so it can be chosen again as it is.
	if err := goonsesh.WritePreviousLibrary(aside, goonseshLibrarySettings(mgr.Config, folders)); err != nil {
		logger.Warnf("[goonsesh] noting the previous library's settings: %v", err)
	}
	logger.Infof("[goonsesh] the library until now is in %s", aside)
	return nil
}

// placeGoonseshDatabase puts the file in the place of the one nothing new opens any more. A request
// that still reads the old one (Windows keeps it then) is done in a moment.
func placeGoonseshDatabase(coming, current string) error {
	var err error
	for range 40 {
		goonsesh.RemoveDatabase(current)
		if err = os.Rename(coming, current); err == nil {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	return err
}

// goonseshLibrarySettings is what a library folder's own file holds (goonsesh/serverfolder.go).
func goonseshLibrarySettings(cfg *config.Config, folders config.StashConfigs) map[string]any {
	stash := []map[string]any{}
	for _, folder := range folders {
		if folder != nil {
			stash = append(stash, map[string]any{"path": folder.Path, "excludevideo": folder.ExcludeVideo, "excludeimage": folder.ExcludeImage})
		}
	}
	return map[string]any{
		"stash": stash, "blobs_storage": cfg.GetBlobsStorage().String(),
		"database": goonsesh.ServerDatabaseName, "generated": cfg.GetGeneratedPath(), "blobs_path": cfg.GetBlobsPath(),
		"video_file_naming_algorithm": cfg.GetVideoFileNamingAlgorithm().String(), "calculate_md5": cfg.IsCalculateMD5(),
	}
}

// changeGoonseshFolders is "start with my folders" on a server that has a library: its folders
// become these, what was in others is forgotten, and the rest keeps its tags and history.
func changeGoonseshFolders(ctx context.Context, mgr *manager.Manager, paths []string, photos bool) error {
	goonseshSetupWork.say("Stopping what is running…", -1)
	if !stopGoonseshLibraryWork(ctx, mgr) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("The library is still busy. Try again in a minute.")
	}
	cfg := mgr.Config
	before := cfg.GetStashPaths()
	next, gone := goonseshFoldersChanged(before, paths, photos)
	cfg.SetInterface(config.Stash, next)
	if err := cfg.Write(); err != nil {
		cfg.SetInterface(config.Stash, []*config.StashConfig(before))
		return errors.New("Couldn't save the library folders: " + err.Error())
	}
	if len(gone) > 0 {
		goonseshSetupWork.say("Taking the old folders out of your library…", -1)
		waitForJob(mgr, mgr.Clean(ctx, manager.CleanMetadataInput{Paths: gone}))
	}
	if agent := goonsesh.Current(); agent != nil {
		agent.BeatNow()
	}
	return nil
}

// goonseshFoldersChanged: the folders as they will be (one that stays keeps its own switches), and
// the ones that leave. A folder inside another chosen one is the other's already.
func goonseshFoldersChanged(before config.StashConfigs, paths []string, photos bool) (next []*config.StashConfig, gone []string) {
	next = []*config.StashConfig{}
	var kept []string
	for i, path := range paths {
		path = filepath.Clean(path)
		inside := false
		for j, other := range paths {
			other = filepath.Clean(other)
			inside = inside || (path != other && goonseshInside(path, other)) || (path == other && j < i)
		}
		if !inside {
			kept = append(kept, path)
		}
	}
	for _, path := range kept {
		folder := &config.StashConfig{Path: path, ExcludeImage: !photos}
		for _, old := range before {
			if old != nil && filepath.Clean(old.Path) == path {
				folder = &config.StashConfig{Path: path, ExcludeVideo: old.ExcludeVideo, ExcludeImage: old.ExcludeImage}
			}
		}
		next = append(next, folder)
	}
	for _, old := range before {
		if old == nil {
			continue
		}
		inside := false
		for _, path := range kept {
			inside = inside || goonseshInside(filepath.Clean(old.Path), path)
		}
		if !inside {
			gone = append(gone, filepath.Clean(old.Path))
		}
	}
	return next, gone
}

// ---- what the server remembers of a library by its numbers ----

// goonseshNameBook: the performers, studios and tags that the channels and the screen's filter name
// by number, with their names. The next library numbers them its own way.
type goonseshNameBook map[string]map[int]string // "performer", "studio", "tag" → number → name

var goonseshNameTables = map[string]string{"performer": "performers", "studio": "studios", "tag": "tags"}

// rememberGoonseshNames reads the whole of them: a few thousand short rows.
func rememberGoonseshNames(mgr *manager.Manager) goonseshNameBook {
	book := goonseshNameBook{}
	_ = txn.WithReadTxn(context.Background(), mgr.Repository.TxnManager, func(ctx context.Context) error {
		for kind, table := range goonseshNameTables {
			book[kind] = map[int]string{}
			_, rows, err := mgr.Database.QuerySQL(ctx, "SELECT id, name FROM `"+table+"`", nil)
			if err != nil {
				return err
			}
			for _, row := range rows {
				if id, err := strconv.Atoi(goonseshColumn(row[0])); err == nil {
					book[kind][id] = goonseshColumn(row[1])
				}
			}
		}
		return nil
	})
	return book
}

// in translates a number of the old library into the new one's, false when that has no such name.
func (old goonseshNameBook) in(next goonseshNameBook, kind string, id int) (int, bool) {
	name := strings.ToLower(strings.TrimSpace(old[kind][id]))
	if name == "" {
		return 0, false
	}
	for other, now := range next[kind] {
		if strings.ToLower(strings.TrimSpace(now)) == name {
			return other, true
		}
	}
	return 0, false
}

// goonseshFilterIn: a channel's filter for the new library, false when nothing of what it named is
// there (the channel would otherwise play everything).
func (old goonseshNameBook) filterIn(next goonseshNameBook, filter string) (string, bool) {
	query, err := url.ParseQuery(filter)
	if err != nil {
		return "", false
	}
	for kind := range goonseshNameTables {
		values, named := query[kind]
		if !named {
			continue
		}
		var now []string
		for _, value := range values {
			for _, part := range strings.Split(value, ",") {
				if id, err := strconv.Atoi(strings.TrimSpace(part)); err == nil {
					if other, ok := old.in(next, kind, id); ok {
						now = append(now, strconv.Itoa(other))
					}
				}
			}
		}
		if len(now) == 0 {
			return "", false
		}
		query[kind] = now
	}
	return goonseshTvCleanFilter(query.Encode()), true
}

// forgetGoonseshLibrary lets go of everything that names videos, photos or names by the old
// library's numbers. What goonsesh has of the videos corrects itself (it is compared by content).
func forgetGoonseshLibrary(mgr *manager.Manager, old goonseshNameBook) {
	next := rememberGoonseshNames(mgr)

	goonseshTvHouse.stop()
	goonseshTvMu.Lock()
	plans, _ := filepath.Glob(filepath.Join(goonseshTvDir(), "plan-*.json"))
	for _, plan := range plans {
		_ = os.Remove(plan)
	}
	if channels, err := goonseshTvChannels(); err == nil && len(channels) > 1 {
		kept := channels[:1]
		for _, channel := range channels[1:] {
			if filter, ok := old.filterIn(next, channel.Filter); ok {
				channel.Filter = filter
				kept = append(kept, channel)
			}
		}
		if err := goonseshTvWriteJSON("channels.json", kept); err != nil {
			logger.Warnf("[goonsesh] GoonseshTV's channels for the new library: %v", err)
		}
	}
	goonseshTvMu.Unlock()

	goonseshScreen.libraryChanged(func(kind string, ref goonseshRef) (goonseshRef, bool) {
		id, ok := old.in(next, kind, ref.ID)
		ref.ID = id
		return ref, ok
	})
	goonseshUnreadables.forgetAll()
	if goonseshImport != nil {
		goonseshImport.forget()
	}
	goonseshPosted.forget()
	goonseshMetadata.forget()
	_ = os.RemoveAll(goonseshThumbDir())

	b := goonseshBoard
	b.mu.Lock()
	b.held, b.lastScan = nil, time.Time{}
	b.albumNamesShared = false
	b.generated, b.generatedAt = nil, time.Time{}
	err := b.saveSettings()
	b.mu.Unlock()
	if err != nil {
		logger.Warnf("[goonsesh] settings: %v", err)
	}
	mgr.RefreshScraperCache()
	mgr.RefreshPluginCache()
}

// forget: which metadata files were read, and which photo sets were put with a video. They are read
// again into the new library.
func (imp *goonseshImporter) forget() {
	imp.mu.Lock()
	imp.state = goonseshSidecarState{Records: map[string]*goonseshSidecarRecord{}}
	imp.photos = goonsesh.PhotoSets{}
	imp.mu.Unlock()
	imp.save()
}

// forget: which of the library's photos are posted. The list goonsesh sent stays.
func (p *goonseshPostedPhotos) forget() {
	p.mu.Lock()
	p.state.Found, p.state.Reported = nil, nil
	p.failed = map[int]time.Time{}
	p.progress = nil
	p.saveLocked()
	p.mu.Unlock()
}

// forget: which videos the metadata databases were asked about.
func (m *goonseshMetadataStore) forget() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state.Scenes = map[string]*goonseshLookup{}
	m.matches = map[int]goonseshMatches{}
	m.save()
}

// libraryChanged translates the names the screen's photos are filtered by; what the new library
// does not know is left out. Another computer's library is not touched.
func (s *goonseshScreenRunner) libraryChanged(translate func(kind string, ref goonseshRef) (goonseshRef, bool)) {
	goonseshPhotoBags.Lock()
	goonseshPhotoBags.bags = map[string]*goonseshPhotoBag{}
	goonseshPhotoBags.Unlock()
	goonseshGalleryCursors.Lock()
	goonseshGalleryCursors.byKey = map[string]*goonseshGalleryCursor{}
	goonseshGalleryCursors.Unlock()
	s.mu.Lock()
	photos := s.settings.Photos
	elsewhere := s.settings.Source != "" || s.agent == nil
	s.mu.Unlock()
	if elsewhere || len(photos.Performers)+len(photos.Studios)+len(photos.Tags) == 0 {
		return
	}
	in := func(kind string, refs []goonseshRef) []goonseshRef {
		out := []goonseshRef{}
		for _, ref := range refs {
			if now, ok := translate(kind, ref); ok {
				out = append(out, now)
			}
		}
		return out
	}
	photos.Performers, photos.Studios, photos.Tags = in("performer", photos.Performers), in("studio", photos.Studios), in("tag", photos.Tags)
	if err := s.apply(goonseshScreenInput{Photos: &photos}); err != nil {
		logger.Warnf("[goonsesh] the screen's photos for the new library: %v", err)
	}
}
