package sqlite

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stashapp/stash/pkg/txn"
)

func goonseshExec(t *testing.T, db *Database, query string) {
	t.Helper()
	if err := txn.WithTxn(context.Background(), db, func(ctx context.Context) error {
		_, _, err := db.ExecSQL(ctx, query, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestMoveToGoesOnWithTheCopy(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	old := filepath.Join(dir, "old", "goonsesh-server.sqlite")
	if err := os.MkdirAll(filepath.Dir(old), 0o755); err != nil {
		t.Fatal(err)
	}
	db := NewDatabase()
	if err := db.Open(old); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	goonseshExec(t, db, "INSERT INTO tags (name, created_at, updated_at) VALUES ('before', datetime(), datetime())")

	moved := filepath.Join(dir, "new", "goonsesh-server.sqlite")
	if err := os.MkdirAll(filepath.Dir(moved), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := db.MoveTo(ctx, moved); err != nil {
		t.Fatal(err)
	}
	if db.DatabasePath() != moved {
		t.Fatalf("still at %s", db.DatabasePath())
	}
	read := func() [][]interface{} {
		t.Helper()
		var rows [][]interface{}
		if err := txn.WithReadTxn(ctx, db, func(ctx context.Context) error {
			var err error
			_, rows, err = db.QuerySQL(ctx, "SELECT name FROM tags ORDER BY name", nil)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	// Read straight after the move, before anything is written to the copy.
	if rows := read(); len(rows) != 1 || rows[0][0] != "before" {
		t.Fatalf("tags right after the move: %v", rows)
	}
	goonseshExec(t, db, "INSERT INTO tags (name, created_at, updated_at) VALUES ('after', datetime(), datetime())")
	rows := read()
	if len(rows) != 2 || rows[0][0] != "after" || rows[1][0] != "before" {
		t.Fatalf("tags at the new place: %v", rows)
	}
	// A database already there is never overwritten.
	if err := db.MoveTo(ctx, moved); err == nil {
		t.Fatal("moved onto an existing database")
	}
}

// The library set up again: the server goes on with the new database, the old file is let go (it
// can be put aside, on Windows too), and a database this version cannot use changes nothing.
func TestSwitchToGoesOnWithAnother(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	first, second := filepath.Join(dir, "first.sqlite"), filepath.Join(dir, "second.sqlite")
	other := NewDatabase()
	if err := other.Open(second); err != nil {
		t.Fatal(err)
	}
	goonseshExec(t, other, "INSERT INTO tags (name, created_at, updated_at) VALUES ('second', datetime(), datetime())")
	if err := other.Close(); err != nil {
		t.Fatal(err)
	}
	db := NewDatabase()
	if err := db.Open(first); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	goonseshExec(t, db, "INSERT INTO tags (name, created_at, updated_at) VALUES ('first', datetime(), datetime())")
	tags := func() string {
		t.Helper()
		var out string
		if err := txn.WithReadTxn(ctx, db, func(ctx context.Context) error {
			_, rows, err := db.QuerySQL(ctx, "SELECT name FROM tags ORDER BY name", nil)
			for _, row := range rows {
				out += row[0].(string) + " "
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}

	notOurs := filepath.Join(dir, "broken.sqlite")
	if err := os.WriteFile(notOurs, []byte("no database"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := db.SwitchTo(ctx, notOurs); err == nil {
		t.Error("a file that is no database was taken")
	}
	if err := db.SwitchTo(ctx, filepath.Join(dir, "nothing.sqlite")); err == nil {
		t.Error("a file that is not there was taken")
	}
	if got := tags(); got != "first " {
		t.Fatalf("after two that did not fit: %q", got)
	}

	if err := db.SwitchTo(ctx, second); err != nil {
		t.Fatal(err)
	}
	if got := tags(); got != "second " {
		t.Errorf("after the switch: %q", got)
	}
	goonseshExec(t, db, "INSERT INTO tags (name, created_at, updated_at) VALUES ('third', datetime(), datetime())")
	if got := tags(); got != "second third " {
		t.Errorf("written after the switch: %q", got)
	}
	if err := os.Rename(first, filepath.Join(dir, "aside.sqlite")); err != nil {
		t.Errorf("the old file is still held: %v", err)
	}
}
