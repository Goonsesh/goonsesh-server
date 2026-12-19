package api

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/stashapp/stash/internal/goonsesh"
	"github.com/stashapp/stash/internal/manager"
	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/pkg/sqlite"
	"github.com/stashapp/stash/pkg/txn"
)

// "Start with my folders" on a server that has a library: a folder that stays keeps its switches,
// and only what is in none of the new ones is taken out.
func TestChangingTheFoldersKeepsWhatStays(t *testing.T) {
	root := t.TempDir()
	a, b, c := filepath.Join(root, "a"), filepath.Join(root, "b"), filepath.Join(root, "c")
	before := config.StashConfigs{{Path: a, ExcludeImage: true}, {Path: filepath.Join(b, "inside")}, {Path: c}}
	next, gone := goonseshFoldersChanged(before, []string{a, b}, true)
	if len(next) != 2 || next[0].Path != a || !next[0].ExcludeImage || next[1].Path != b || next[1].ExcludeImage {
		t.Errorf("next: %+v %+v", next[0], next[len(next)-1])
	}
	if !reflect.DeepEqual(gone, []string{c}) {
		t.Errorf("gone: %v", gone)
	}
}

// The next library numbers its names its own way: a channel goes on under the new numbers, and one
// whose names it does not know ends instead of playing everything.
func TestNamesFindTheirNumbersInTheNextLibrary(t *testing.T) {
	old := goonseshNameBook{"performer": {3: "Ann", 4: "Bea"}, "studio": {7: "Vixen"}, "tag": {}}
	next := goonseshNameBook{"performer": {30: "ann"}, "studio": {}, "tag": {}}
	if filter, ok := old.filterIn(next, "performer=3&performer=4&quality=1080"); !ok || filter != "performer=30&quality=1080" {
		t.Errorf("%q %v", filter, ok)
	}
	if filter, ok := old.filterIn(next, "studio=7"); ok {
		t.Errorf("a studio that is not there: %q", filter)
	}
	if filter, ok := old.filterIn(next, "quality=2160"); !ok || filter != "quality=2160" {
		t.Errorf("no names: %q %v", filter, ok)
	}
}

func TestSetupWorkIsStoppedAndSaysWhatFailed(t *testing.T) {
	work := &goonseshSetupRun{}
	started := make(chan struct{})
	if !work.start("one", func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}) {
		t.Fatal("did not start")
	}
	<-started
	if work.start("two", func(context.Context) error { return nil }) {
		t.Error("two at once")
	}
	if job := work.job(); job == nil || job.Description != "one" {
		t.Errorf("job %+v", job)
	}
	work.holdOn(true)
	if work.stop() || work.stoppable() {
		t.Error("stopped halfway through what has to finish")
	}
	work.holdOn(false)
	if !work.stop() || work.active() || work.failure() != "" {
		t.Errorf("stopped by the member: active %v, %q", work.active(), work.failure())
	}
	work.start("three", func(context.Context) error { return errors.New("no room") })
	for until := time.Now().Add(5 * time.Second); work.active() && time.Now().Before(until); {
		time.Sleep(time.Millisecond)
	}
	if work.failure() != "no room" {
		t.Errorf("failure %q", work.failure())
	}
}

func TestRemoteFilesGiveUpWhenTheComputerIsGone(t *testing.T) {
	files := make([]goonseshRemoteFile, 500)
	var mu sync.Mutex
	asked := 0
	here, err := fetchGoonseshRemoteFiles(context.Background(), func(context.Context, string, string, string) error {
		mu.Lock()
		defer mu.Unlock()
		asked++
		return errors.New("no route to host")
	}, files, func(float64) {})
	if here != 0 || err == nil || asked > goonseshRemoteGiveUp+goonseshRemoteAtOnce {
		t.Errorf("%d here, %d asked: %v", here, asked, err)
	}
	// A preview Stash never made is no sign of that.
	if _, err := fetchGoonseshRemoteFiles(context.Background(), func(context.Context, string, string, string) error {
		return goonsesh.ErrNoRemoteFile
	}, files, func(float64) {}); err != nil {
		t.Errorf("missing previews: %v", err)
	}
}

func goonseshTestLibrary(t *testing.T, path, tag string) {
	t.Helper()
	db := sqlite.NewDatabase()
	if err := db.Open(path); err != nil {
		t.Fatal(err)
	}
	if err := txn.WithTxn(context.Background(), db, func(ctx context.Context) error {
		_, _, err := db.ExecSQL(ctx, "INSERT INTO tags (name, created_at, updated_at) VALUES (?, datetime(), datetime())", []interface{}{tag})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := goonsesh.SettleDatabase(path); err != nil {
		t.Fatal(err)
	}
}

// The library in use goes aside whole, the coming one takes its place, and the one put aside can be
// chosen again like any Goonsesh Server folder.
func TestTheLibraryIsReplacedAndThePreviousOneKept(t *testing.T) {
	ctx := context.Background()
	dir, videos := t.TempDir(), t.TempDir()
	current, coming := filepath.Join(dir, goonsesh.ServerDatabaseName), filepath.Join(dir, "goonsesh-setup.sqlite")
	goonseshTestLibrary(t, current, "until now")
	goonseshTestLibrary(t, coming, "from Stash")
	cfg := config.InitializeEmpty()
	cfg.SetString(config.Database, current)
	cfg.SetString(config.Generated, filepath.Join(dir, "generated"))
	cfg.SetString(config.BlobsPath, filepath.Join(dir, "blobs"))
	cfg.SetInterface(config.BlobsStorage, config.BlobStorageTypeFilesystem)
	mgr := &manager.Manager{Config: cfg, Database: sqlite.NewDatabase()}
	if err := mgr.Database.Open(current); err != nil {
		t.Fatal(err)
	}
	defer mgr.Database.Close()
	tags := func() string {
		t.Helper()
		var out string
		if err := txn.WithReadTxn(ctx, mgr.Database, func(ctx context.Context) error {
			_, rows, err := mgr.Database.QuerySQL(ctx, "SELECT name FROM tags", nil)
			for _, row := range rows {
				out += goonseshColumn(row[0])
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}

	// What does not open leaves everything as it was.
	broken := filepath.Join(dir, "broken.sqlite")
	if err := os.WriteFile(broken, []byte("no library"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := replaceGoonseshDatabase(ctx, mgr, current, broken, nil); err == nil {
		t.Fatal("a broken library was taken")
	}
	if got := tags(); got != "until now" || mgr.Database.DatabasePath() != current {
		t.Fatalf("after a broken one: %q at %s", got, mgr.Database.DatabasePath())
	}

	if err := replaceGoonseshDatabase(ctx, mgr, current, coming, config.StashConfigs{{Path: videos, ExcludeImage: true}}); err != nil {
		t.Fatal(err)
	}
	if got := tags(); got != "from Stash" || mgr.Database.DatabasePath() != current {
		t.Fatalf("now: %q at %s", got, mgr.Database.DatabasePath())
	}
	aside, _ := filepath.Glob(filepath.Join(dir, goonseshPreviousFolder, "*"))
	if len(aside) != 1 {
		t.Fatalf("put aside: %v", aside)
	}
	previous := goonsesh.SetStashLocation(aside[0])
	defer goonsesh.SetStashLocation("")
	if previous == nil || previous.Kind != goonsesh.KindServer || previous.BlobsInDatabase ||
		previous.GeneratedDir != filepath.Join(dir, "generated") || previous.BlobsDir != filepath.Join(dir, "blobs") {
		t.Fatalf("the previous library: %+v", previous)
	}
	if len(previous.Folders) != 1 || previous.Folders[0].Path != videos || previous.Folders[0].Missing || !previous.Folders[0].ExcludeImage {
		t.Errorf("its folders: %+v", previous.Folders)
	}
}

// Who may change the library from the setup screen: the app's own window; on a server without one
// nobody, unless whoever runs it says so.
func TestOnlyTheOwnWindowManages(t *testing.T) {
	t.Cleanup(func() { goonsesh.SetAppMode(false) })
	from := func(ip string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, goonseshSetupPath+"/finish", nil)
		return req.WithContext(context.WithValue(req.Context(), IPCtxKey, net.ParseIP(ip)))
	}
	goonsesh.SetAppMode(true)
	if !goonseshMayManage(from("127.0.0.1")) || goonseshMayManage(from("192.168.0.7")) {
		t.Error("the app's window")
	}
	goonsesh.SetAppMode(false)
	if goonseshMayManage(from("127.0.0.1")) || goonseshMayManage(from("192.168.0.7")) {
		t.Error("a server without a window")
	}
	t.Setenv("GOONSESH_LAN_SETTINGS", "1")
	if !goonseshMayManage(from("192.168.0.7")) {
		t.Error("opened to the home network by its owner")
	}
}
