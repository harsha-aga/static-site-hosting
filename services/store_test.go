package services

import (
	"errors"
	"path/filepath"
	"testing"

	"static-site-hosting/models"
)

// Unit tests for Store: each method on its own, against a fresh SQLite file.
// The HTTP tests in routes/ exercise the same rules end to end; these pin
// them down at the layer that enforces them.

func newStore(t *testing.T) *Store {
	t.Helper()
	db, err := OpenDB(filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	store, err := NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

// readyDeployment creates a deployment and marks it ready, returning its id.
func readyDeployment(t *testing.T, s *Store, site string) string {
	t.Helper()
	id := NewDeploymentID()
	if _, err := s.CreateDeployment(site, id); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkDeploymentReady(id, 3, 300); err != nil {
		t.Fatal(err)
	}
	return id
}

func mustCreateSite(t *testing.T, s *Store, name string) {
	t.Helper()
	if _, err := s.CreateSite(name); err != nil {
		t.Fatal(err)
	}
}

func TestStoreSites(t *testing.T) {
	s := newStore(t)

	site, err := s.CreateSite("demo")
	if err != nil {
		t.Fatal(err)
	}
	if site.Name != "demo" || site.ActiveDeploymentID != nil || site.CreatedAt.IsZero() {
		t.Errorf("CreateSite returned %+v", site)
	}

	if _, err := s.CreateSite("demo"); !errors.Is(err, ErrAlreadyExists) {
		t.Errorf("duplicate CreateSite: err = %v, want ErrAlreadyExists", err)
	}

	got, err := s.GetSite("demo")
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "demo" || got.ActiveDeploymentID != nil {
		t.Errorf("GetSite returned %+v", got)
	}

	if _, err := s.GetSite("missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetSite(missing): err = %v, want ErrNotFound", err)
	}
}

func TestStoreDeploymentLifecycle(t *testing.T) {
	s := newStore(t)
	mustCreateSite(t, s, "demo")

	id := NewDeploymentID()
	d, err := s.CreateDeployment("demo", id)
	if err != nil {
		t.Fatal(err)
	}
	if d.Status != models.StatusUploading {
		t.Errorf("new deployment status = %q, want uploading", d.Status)
	}

	if err := s.MarkDeploymentReady(id, 4, 1234); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetDeployment("demo", id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != models.StatusReady || got.FileCount != 4 || got.SizeBytes != 1234 {
		t.Errorf("after MarkDeploymentReady: %+v", got)
	}

	failedID := NewDeploymentID()
	if _, err := s.CreateDeployment("demo", failedID); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkDeploymentFailed(failedID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetDeployment("demo", failedID); got.Status != models.StatusFailed {
		t.Errorf("after MarkDeploymentFailed: status = %q, want failed", got.Status)
	}

	// A deployment is only found under its own site.
	mustCreateSite(t, s, "other")
	if _, err := s.GetDeployment("other", id); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetDeployment under another site: err = %v, want ErrNotFound", err)
	}
	if _, err := s.GetDeployment("demo", "no-such-id"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetDeployment(unknown id): err = %v, want ErrNotFound", err)
	}
}

func TestStoreListDeployments(t *testing.T) {
	s := newStore(t)
	mustCreateSite(t, s, "demo")
	mustCreateSite(t, s, "other")

	// A site with no deployments gives an empty list, not nil, so the API
	// returns [] rather than null.
	list, err := s.ListDeployments("demo")
	if err != nil {
		t.Fatal(err)
	}
	if list == nil || len(list) != 0 {
		t.Errorf("empty site: got %#v, want an empty non-nil slice", list)
	}

	first := readyDeployment(t, s, "demo")
	second := readyDeployment(t, s, "demo")
	third := readyDeployment(t, s, "demo")
	readyDeployment(t, s, "other") // must not appear in demo's list

	list, err = s.ListDeployments("demo")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{third, second, first} // newest first
	if len(list) != len(want) {
		t.Fatalf("got %d deployments, want %d", len(list), len(want))
	}
	for i, d := range list {
		if d.ID != want[i] {
			t.Errorf("list[%d] = %s, want %s", i, d.ID, want[i])
		}
	}
}

func TestStoreSetActiveDeployment(t *testing.T) {
	s := newStore(t)
	mustCreateSite(t, s, "demo")
	mustCreateSite(t, s, "other")

	live := readyDeployment(t, s, "demo")
	if err := s.SetActiveDeployment("demo", live); err != nil {
		t.Fatalf("activating a ready deployment: %v", err)
	}

	uploading := NewDeploymentID()
	if _, err := s.CreateDeployment("demo", uploading); err != nil {
		t.Fatal(err)
	}
	failed := NewDeploymentID()
	if _, err := s.CreateDeployment("demo", failed); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkDeploymentFailed(failed); err != nil {
		t.Fatal(err)
	}
	otherSites := readyDeployment(t, s, "other")

	refused := []struct{ name, site, id string }{
		{"still uploading", "demo", uploading},
		{"failed", "demo", failed},
		{"belongs to another site", "demo", otherSites},
		{"unknown id", "demo", "no-such-id"},
		{"unknown site", "missing", live},
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			if err := s.SetActiveDeployment(tc.site, tc.id); !errors.Is(err, ErrNotFound) {
				t.Errorf("err = %v, want ErrNotFound", err)
			}
		})
	}

	// None of the refused calls changed which deployment is live.
	site, err := s.GetSite("demo")
	if err != nil {
		t.Fatal(err)
	}
	if site.ActiveDeploymentID == nil || *site.ActiveDeploymentID != live {
		t.Errorf("active deployment = %v, want %s", site.ActiveDeploymentID, live)
	}
}
