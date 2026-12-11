package services

import (
	"os"
	"path/filepath"
	"testing"

	"static-site-hosting/models"
)

func TestFailInterruptedUploads(t *testing.T) {
	db, err := OpenDB(filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateSite("demo", "", ""); err != nil {
		t.Fatal(err)
	}

	stuck := NewDeploymentID() // left at "uploading", as after a crash
	if _, err := store.CreateDeployment("demo", stuck); err != nil {
		t.Fatal(err)
	}
	ready := NewDeploymentID() // finished normally
	if _, err := store.CreateDeployment("demo", ready); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkDeploymentReady(ready, 1, 10); err != nil {
		t.Fatal(err)
	}

	n, err := store.FailInterruptedUploads()
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("marked %d deployments failed, want 1", n)
	}

	want := map[string]string{stuck: models.StatusFailed, ready: models.StatusReady}
	for id, status := range want {
		d, err := store.GetDeployment("demo", id)
		if err != nil {
			t.Fatal(err)
		}
		if d.Status != status {
			t.Errorf("deployment %s: status = %q, want %q", id, d.Status, status)
		}
	}
}

func TestRemoveTempDirs(t *testing.T) {
	root := t.TempDir()
	mk := func(rel string) {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(rel)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mk("alpha/.tmp-1")
	mk("alpha/.tmp-2/images")
	mk("alpha/20261210T000000-aaaaaaaa") // a real deployment: must stay
	mk("beta/.tmp-3")
	if err := os.WriteFile(filepath.Join(root, "alpha", ".tmp-1", "index.html"), []byte("half"), 0o644); err != nil {
		t.Fatal(err)
	}

	n, err := NewStorage(root).RemoveTempDirs()
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Errorf("removed %d temp folders, want 3", n)
	}
	for _, gone := range []string{"alpha/.tmp-1", "alpha/.tmp-2", "beta/.tmp-3"} {
		assertMissing(t, filepath.Join(root, filepath.FromSlash(gone)))
	}
	assertExists(t, filepath.Join(root, "alpha", "20261210T000000-aaaaaaaa"))
}

func TestRemoveTempDirsWithoutDataFolder(t *testing.T) {
	s := NewStorage(filepath.Join(t.TempDir(), "does-not-exist"))
	n, err := s.RemoveTempDirs()
	if err != nil || n != 0 {
		t.Fatalf("got %d, %v; want 0, nil", n, err)
	}
}
