package services

import (
	"database/sql"
	"os"
	"path/filepath"

	_ "github.com/mattn/go-sqlite3"
)

// BusyTimeoutMillis is how long a write waits for another write to finish
// before failing with "database is locked". SQLite allows one writer at a
// time, so concurrent uploads and rollbacks queue up behind each other.
const BusyTimeoutMillis = 5000

// OpenDB opens the SQLite database at path, creating its folder if needed.
// The server and the tests both use it, so tests run with production settings.
//
//   - _foreign_keys=on: SQLite ignores REFERENCES constraints unless enabled.
//   - _busy_timeout: concurrent writes wait their turn instead of failing.
//     The driver happens to default to 5 s; stating it makes the dependency explicit.
//   - _journal_mode=WAL: readers (page views) don't wait for a writer (an upload),
//     and a writer doesn't wait for readers.
func OpenDB(path string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	dsn := path + "?_foreign_keys=on&_busy_timeout=5000&_journal_mode=WAL"
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, err
	}
	// sql.Open doesn't connect; Ping does, so a bad path fails here at startup.
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}
