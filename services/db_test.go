package services

import (
	"path/filepath"
	"testing"
)

// TestOpenDBSettings asks SQLite itself whether each setting OpenDB relies on
// is really on, rather than trusting the connection string.
func TestOpenDBSettings(t *testing.T) {
	db, err := OpenDB(filepath.Join(t.TempDir(), "nested", "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var foreignKeys, busyTimeout int
	var journalMode string
	if err := db.QueryRow("PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("PRAGMA journal_mode").Scan(&journalMode); err != nil {
		t.Fatal(err)
	}

	if foreignKeys != 1 {
		t.Errorf("foreign_keys = %d, want 1", foreignKeys)
	}
	if busyTimeout != BusyTimeoutMillis {
		t.Errorf("busy_timeout = %d, want %d", busyTimeout, BusyTimeoutMillis)
	}
	if journalMode != "wal" {
		t.Errorf("journal_mode = %q, want wal", journalMode)
	}
}

// TestForeignKeysEnforced checks a deployment can't point at a missing site.
func TestForeignKeysEnforced(t *testing.T) {
	db, err := OpenDB(filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateDeployment("no-such-site", NewDeploymentID()); err == nil {
		t.Fatal("created a deployment for a site that doesn't exist")
	}
}

// TestDataSurvivesReopen closes the database and opens it again, as a server
// restart does, and checks sites and the live deployment are still there.
func TestDataSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.db")

	db, err := OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateSite("demo"); err != nil {
		t.Fatal(err)
	}
	id := NewDeploymentID()
	if _, err := store.CreateDeployment("demo", id); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkDeploymentReady(id, 4, 100); err != nil {
		t.Fatal(err)
	}
	if err := store.SetActiveDeployment("demo", id); err != nil {
		t.Fatal(err)
	}
	db.Close()

	// "Restart": open the same file again.
	db, err = OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err = NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	site, err := store.GetSite("demo")
	if err != nil {
		t.Fatalf("site lost after reopening: %v", err)
	}
	if site.ActiveDeploymentID == nil || *site.ActiveDeploymentID != id {
		t.Errorf("active deployment = %v, want %s", site.ActiveDeploymentID, id)
	}
}
