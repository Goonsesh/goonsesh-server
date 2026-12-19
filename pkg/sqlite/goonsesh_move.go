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

	if err := db.goOnWith(ctx, path); err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("opening the moved database: %w", err)
	}
	return nil
}

// SwitchTo goes on with another database, one this version can use as it is (the library set up
// again, internal/api/goonsesh_setup_again.go). Whoever asks meanwhile is answered from the old one
// until the new one is open; there is never a moment without a database, which the server's own
// background work would not survive.
func (db *Database) SwitchTo(ctx context.Context, path string) error {
	if _, err := os.Stat(path); err != nil {
		return err
	}
	// Looked at through a Database of its own, so nothing here changes before it is known to fit.
	next := NewDatabase()
	next.dbPath = path
	version, err := next.getDatabaseSchemaVersion()
	if err != nil {
		return err
	}
	if version != appSchemaVersion {
		return &MismatchedSchemaVersionError{CurrentSchemaVersion: version, RequiredSchemaVersion: appSchemaVersion}
	}
	db.lock()
	defer db.unlock()
	if err := db.goOnWith(ctx, path); err != nil {
		return fmt.Errorf("opening %s: %w", path, err)
	}
	db.schemaVersion = version
	return nil
}

// goOnWith opens the database at path and lets go of the one open now (db locked). When it does not
// open, the old one stays.
func (db *Database) goOnWith(ctx context.Context, path string) error {
	oldPath, oldRead, oldWrite := db.dbPath, db.readDB, db.writeDB
	db.dbPath = path
	// A copy comes out in rollback-journal mode, and a read-only connection cannot switch it to
	// WAL: the writer opens it first (its connection sets WAL), then the readers.
	err := db.openWriteDB()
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
		return err
	}
	// From here every new query goes to the new one. Closing the old pools ends the writes that
	// still waited with an error.
	if oldWrite != nil {
		_ = oldWrite.Close()
	}
	if oldRead != nil {
		_ = oldRead.Close()
	}
	return nil
}
