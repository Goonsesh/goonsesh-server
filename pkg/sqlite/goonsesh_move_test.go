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
