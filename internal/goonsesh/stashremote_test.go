package goonsesh

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestRemoteStashBases(t *testing.T) {
	for typed, want := range map[string][]string{
		"http://192.168.0.10:9999/scenes?sortby=date": {"http://192.168.0.10:9999", "http://192.168.0.10:9999/scenes"},
		"192.168.0.10:9999":                           {"http://192.168.0.10:9999"},
		"nas":                                         {"http://nas:9999", "http://nas", "https://nas"},
		"https://home.example/stash/":                 {"https://home.example", "https://home.example/stash"},
	} {
		got, err := remoteStashBases(typed)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %v %v, want %v", typed, got, err, want)
		}
	}
	for _, typed := range []string{"", "ftp://nas", "http://"} {
		if got, err := remoteStashBases(typed); err == nil {
			t.Errorf("%q was taken: %v", typed, got)
		}
	}
}

// stashDatabase makes a small database as a Stash keeps it.
func stashDatabase(t *testing.T, path string, statements ...string) {
	t.Helper()
	db, err := sql.Open("sqlite3ex", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, statement := range append([]string{
		"CREATE TABLE schema_migrations (version uint64, dirty bool)",
		"INSERT INTO schema_migrations VALUES (67, 0)",
		"CREATE TABLE scenes (id integer primary key)",
		"INSERT INTO scenes VALUES (1), (2)",
	}, statements...) {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

// fakeStash answers as an older Stash does: it does not know every setting asked for.
func fakeStash(t *testing.T, key, database string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	allowed := func(w http.ResponseWriter, r *http.Request) bool {
		if key != "" && r.Header.Get("ApiKey") != key {
			w.WriteHeader(http.StatusUnauthorized)
			return false
		}
		return true
	}
	mux.HandleFunc("/graphql", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(w, r) {
			return
		}
		var in struct {
			Query string `json:"query"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		answer := func(body string) { _, _ = w.Write([]byte(body)) }
		switch {
		case strings.Contains(in.Query, "version { version }"):
			answer(`{"data":{"version":{"version":"v0.20.0"}}}`)
		case strings.Contains(in.Query, "systemStatus"):
			answer(`{"data":{"systemStatus":{"databaseSchema":45,"status":"OK"},
				"configuration":{"general":{"stashes":[{"path":"/data","excludeVideo":false,"excludeImage":true}]}},
				"stats":{"scene_count":2}}}`)
		case strings.Contains(in.Query, "general { excludes }"):
			answer(`{"data":{"configuration":{"general":{"excludes":["sample"]}}}}`)
		case strings.Contains(in.Query, "stashBoxes"):
			answer(`{"data":{"configuration":{"general":{"stashBoxes":[{"endpoint":"https://stashdb.org/graphql","api_key":"own","name":"StashDB"}]}}}}`)
		case strings.Contains(in.Query, "backupDatabase"):
			// The name Stash gives itself in a container is not where it is reached.
			answer(`{"data":{"backupDatabase":"http://localhost:9999/downloads/abc/stash.sqlite"}}`)
		default:
			answer(`{"errors":[{"message":"Cannot query field"}],"data":null}`)
		}
	})
	mux.HandleFunc("/downloads/abc/stash.sqlite", func(w http.ResponseWriter, r *http.Request) {
		if allowed(w, r) {
			http.ServeFile(w, r, database)
		}
	})
	mux.HandleFunc("/scene/1/screenshot", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("cover"))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func TestRemoteStashIsReadAndCopied(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	database := filepath.Join(dir, "stash.sqlite")
	stashDatabase(t, database)
	server := fakeStash(t, "secret", database)

	for key, want := range map[string]string{"": RemoteNeedsKey, "wrong": RemoteWrongKey} {
		_, err := OpenRemoteStash(ctx, server.URL, key)
		var remote *RemoteStashError
		if !errors.As(err, &remote) || remote.Kind != want {
			t.Errorf("key %q: %v, want %s", key, err, want)
		}
	}

	stash, err := OpenRemoteStash(ctx, server.URL+"/scenes", "secret")
	if err != nil {
		t.Fatal(err)
	}
	install, err := stash.Install(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if install.Kind != KindRemote || install.Scenes != 2 || install.SchemaVersion != 45 {
		t.Errorf("read %+v", install)
	}
	if len(install.Folders) != 1 || install.Folders[0].Path != "/data" || !install.Folders[0].ExcludeImage || !install.Folders[0].Missing {
		t.Errorf("folders %+v", install.Folders)
	}
	if install.Settings["exclude"] == nil || install.Settings["stash_boxes"] == nil {
		t.Errorf("settings %v", install.Settings)
	}
	if _, there := install.Settings["calculate_md5"]; there {
		t.Error("a setting this Stash does not know was made up")
	}

	copied := filepath.Join(dir, "copied", "goonsesh-server.sqlite")
	if err := stash.CopyDatabase(ctx, copied, nil); err != nil {
		t.Fatal(err)
	}
	check := &StashInstall{DatabaseFile: copied}
	readDatabaseFacts(check)
	if check.SchemaVersion != 67 || check.Scenes != 2 {
		t.Errorf("copied %+v", check)
	}
	if err := stash.CopyDatabase(ctx, copied, nil); err == nil {
		t.Error("a library that is there was written over")
	}

	cover := filepath.Join(dir, "blobs", "cover")
	// md5 of "cover"
	if err := stash.Fetch(ctx, "/scene/1/screenshot", cover, "00000000000000000000000000000000"); !errors.Is(err, ErrNoRemoteFile) {
		t.Errorf("another picture than the one named was kept: %v", err)
	}
	if _, err := os.Stat(cover); err == nil {
		t.Error("it was left on the drive")
	}
	if err := stash.Fetch(ctx, "/scene/1/screenshot", cover, ""); err != nil {
		t.Errorf("fetching: %v", err)
	}
	if err := stash.Fetch(ctx, "/scene/9/screenshot", cover+"9", ""); !errors.Is(err, ErrNoRemoteFile) {
		t.Errorf("a video that is not there: %v", err)
	}
}

func TestRemoteStashAnythingElseIsNamed(t *testing.T) {
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<html>a router</html>"))
	}))
	defer page.Close()
	closed := httptest.NewServer(http.NotFoundHandler())
	address := closed.URL
	closed.Close()
	for typed, want := range map[string]string{page.URL: RemoteNotStash, address: RemoteUnreachable, "": RemoteUnreachable} {
		_, err := OpenRemoteStash(context.Background(), typed, "")
		var remote *RemoteStashError
		if !errors.As(err, &remote) || remote.Kind != want {
			t.Errorf("%q: %v, want %s", typed, err, want)
		}
	}
}

// The API key is for the address typed: a redirect to another host must not carry it along.
func TestRemoteStashKeepsTheKeyToItself(t *testing.T) {
	leaked := false
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) { leaked = true }))
	defer other.Close()
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/graphql", http.StatusTemporaryRedirect)
	}))
	defer first.Close()
	if _, err := OpenRemoteStash(context.Background(), first.URL, "secret"); err == nil {
		t.Error("a redirect passed for a Stash")
	}
	if leaked {
		t.Error("the other host was asked")
	}
}
