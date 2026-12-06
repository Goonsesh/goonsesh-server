package sqlite

import (
	"context"
	"fmt"
	"os"
	"strings"
)

// MoveTo makes a copy of the database at path and goes on with the copy, while the server runs
// (Goonsesh Server's "move my files", internal/api/goonsesh_storage.go). The old file is left for
// the caller to delete.
//
// The copy is SQLite's own (VACUUM INTO): consistent, and compacted on the way. Meanwhile the one
// writer connection is held, so every write waits for the copy instead of going into the old file
// after it was taken. The new file is opened before the old one is let go; a write that was still
// waiting for the old one gets "database is closed" — an error, never a change that is lost.
func (db *Database) MoveTo(ctx context.Context, path string) error {
	db.lock()
	defer db.unlock()
	if db.writeDB == nil || db.readDB == nil {
		return ErrDatabaseNotInitialized
	}
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("there is already a database at %s", path)
	}

	writer, err := db.writeDB.Conn(ctx)
	if err != nil {
		return fmt.Errorf("waiting for the database: %w", err)
	}
	defer writer.Close()
	if _, err := writer.ExecContext(ctx, "VACUUM INTO '"+strings.ReplaceAll(path, "'", "''")+"'"); err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("copying the database: %w", err)
	}

	oldPath, oldRead, oldWrite := db.dbPath, db.readDB, db.writeDB
	db.dbPath = path
	// The copy comes out in rollback-journal mode, and a read-only connection cannot switch it to
	// WAL: the writer opens it first (its connection sets WAL), then the readers.
	err = db.openWriteDB()
	if err == nil {
		err = db.writeDB.PingContext(ctx)
	}
	if err == nil {
		err = db.openReadDB()
	}
	if err == nil {
		err = db.readDB.PingContext(ctx)
	}
	if err != nil {
		if db.readDB != nil && db.readDB != oldRead {
			_ = db.readDB.Close()
		}
		if db.writeDB != nil && db.writeDB != oldWrite {
			_ = db.writeDB.Close()
		}
		db.dbPath, db.readDB, db.writeDB = oldPath, oldRead, oldWrite
		_ = os.Remove(path)
		return fmt.Errorf("opening the moved database: %w", err)
	}
	// From here every new query goes to the copy. Closing the old pools ends the writes that waited
	// for the held connection with an error, before that connection is handed back.
	_ = oldWrite.Close()
	_ = oldRead.Close()
	return nil
}
