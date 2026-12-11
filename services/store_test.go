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
	if _, err := s.CreateSite(name, "", ""); err != nil {
		t.Fatal(err)
	}
}

func TestStoreSites(t *testing.T) {
	s := newStore(t)

	site, err := s.CreateSite("demo", "Demo", "A test site")
	if err != nil {
		t.Fatal(err)
	}
	if site.Name != "demo" || site.Title != "Demo" || site.Description != "A test site" ||
		site.ActiveDeploymentID != nil || site.CreatedAt.IsZero() {
		t.Errorf("CreateSite returned %+v", site)
	}

	if _, err := s.CreateSite("demo", "", ""); !errors.Is(err, ErrAlreadyExists) {
		t.Errorf("duplicate CreateSite: err = %v, want ErrAlreadyExists", err)
	}

	got, err := s.GetSite("demo")
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "demo" || got.Title != "Demo" || got.Description != "A test site" || got.ActiveDeploymentID != nil {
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

func TestStoreDeleteDeployment(t *testing.T) {
	s := newStore(t)
	mustCreateSite(t, s, "demo")
	mustCreateSite(t, s, "other")

	live := readyDeployment(t, s, "demo")
	if err := s.SetActiveDeployment("demo", live); err != nil {
		t.Fatal(err)
	}
	old := readyDeployment(t, s, "demo")
	failed := NewDeploymentID()
	if _, err := s.CreateDeployment("demo", failed); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkDeploymentFailed(failed); err != nil {
		t.Fatal(err)
	}
	uploading := NewDeploymentID()
	if _, err := s.CreateDeployment("demo", uploading); err != nil {
		t.Fatal(err)
	}
	otherSites := readyDeployment(t, s, "other")

	refused := []struct {
		name string
		id   string
		want error
	}{
		{"the live deployment", live, ErrDeploymentLive},
		{"still uploading", uploading, ErrDeploymentInProgress},
		{"another site's deployment", otherSites, ErrNotFound},
		{"unknown id", "no-such-id", ErrNotFound},
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			if err := s.DeleteDeployment("demo", tc.id); !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
		})
	}

	for _, id := range []string{old, failed} {
		if err := s.DeleteDeployment("demo", id); err != nil {
			t.Errorf("deleting %s: %v", id, err)
		}
		if _, err := s.GetDeployment("demo", id); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s still exists after delete", id)
		}
	}
	if err := s.DeleteDeployment("demo", old); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete: err = %v, want ErrNotFound", err)
	}

	// The refused ones are untouched.
	for _, id := range []string{live, uploading} {
		if _, err := s.GetDeployment("demo", id); err != nil {
			t.Errorf("%s was deleted: %v", id, err)
		}
	}
}

func TestStorePruneDeployments(t *testing.T) {
	s := newStore(t)
	mustCreateSite(t, s, "demo")

	// Five deployments, oldest first; the oldest is live (as after a rollback).
	var ids []string
	for i := 0; i < 5; i++ {
		ids = append(ids, readyDeployment(t, s, "demo"))
	}
	if err := s.SetActiveDeployment("demo", ids[0]); err != nil {
		t.Fatal(err)
	}

	// keep <= 0 keeps everything.
	if deleted, err := s.PruneDeployments("demo", 0); err != nil || len(deleted) != 0 {
		t.Fatalf("keep=0: deleted %v, err %v; want nothing deleted", deleted, err)
	}

	// Keep the newest 2 plus the live one: ids[1] and ids[2] go.
	deleted, err := s.PruneDeployments("demo", 2)
	if err != nil {
		t.Fatal(err)
	}
	wantDeleted := map[string]bool{ids[1]: true, ids[2]: true}
	if len(deleted) != len(wantDeleted) {
		t.Fatalf("deleted %v, want %v and %v", deleted, ids[1], ids[2])
	}
	for _, id := range deleted {
		if !wantDeleted[id] {
			t.Errorf("deleted %s, which should have been kept", id)
		}
	}

	list, err := s.ListDeployments("demo")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{ids[4], ids[3], ids[0]} // newest two, then the live one
	if len(list) != len(want) {
		t.Fatalf("%d deployments left, want %d", len(list), len(want))
	}
	for i, d := range list {
		if d.ID != want[i] {
			t.Errorf("remaining[%d] = %s, want %s", i, d.ID, want[i])
		}
	}

	// Pruning again changes nothing.
	if deleted, _ := s.PruneDeployments("demo", 2); len(deleted) != 0 {
		t.Errorf("second prune deleted %v, want nothing", deleted)
	}
}

func TestStorePublishDeployment(t *testing.T) {
	s := newStore(t)
	mustCreateSite(t, s, "demo")
	mustCreateSite(t, s, "other")

	uploading := func() string {
		id := NewDeploymentID()
		if _, err := s.CreateDeployment("demo", id); err != nil {
			t.Fatal(err)
		}
		return id
	}

	// activate = true: ready and live in one step.
	live := uploading()
	if err := s.PublishDeployment("demo", live, 4, 400, true); err != nil {
		t.Fatal(err)
	}
	d, _ := s.GetDeployment("demo", live)
	if d.Status != models.StatusReady || d.FileCount != 4 || d.SizeBytes != 400 {
		t.Errorf("after publish: %+v", d)
	}
	site, _ := s.GetSite("demo")
	if site.ActiveDeploymentID == nil || *site.ActiveDeploymentID != live {
		t.Errorf("active = %v, want %s", site.ActiveDeploymentID, live)
	}

	// activate = false: ready, but the live deployment doesn't change.
	staged := uploading()
	if err := s.PublishDeployment("demo", staged, 1, 10, false); err != nil {
		t.Fatal(err)
	}
	if d, _ := s.GetDeployment("demo", staged); d.Status != models.StatusReady {
		t.Errorf("staged status = %q, want ready", d.Status)
	}
	if site, _ := s.GetSite("demo"); *site.ActiveDeploymentID != live {
		t.Errorf("staged publish changed the live deployment to %s", *site.ActiveDeploymentID)
	}

	// Only an "uploading" deployment of this site can be published.
	if err := s.PublishDeployment("demo", live, 4, 400, true); !errors.Is(err, ErrNotFound) {
		t.Errorf("publishing twice: err = %v, want ErrNotFound", err)
	}
	if err := s.PublishDeployment("other", uploading(), 1, 1, true); !errors.Is(err, ErrNotFound) {
		t.Errorf("publishing under another site: err = %v, want ErrNotFound", err)
	}
	if site, _ := s.GetSite("other"); site.ActiveDeploymentID != nil {
		t.Error("a failed publish still changed the other site's live deployment")
	}
}

func TestStoreUpdateSite(t *testing.T) {
	s := newStore(t)
	if _, err := s.CreateSite("demo", "Old title", "Old description"); err != nil {
		t.Fatal(err)
	}
	str := func(v string) *string { return &v }

	// Only the description: the title is kept.
	site, err := s.UpdateSite("demo", nil, str("New description"))
	if err != nil {
		t.Fatal(err)
	}
	if site.Title != "Old title" || site.Description != "New description" {
		t.Errorf("after updating the description: %+v", site)
	}

	// Only the title.
	if site, _ = s.UpdateSite("demo", str("New title"), nil); site.Title != "New title" || site.Description != "New description" {
		t.Errorf("after updating the title: %+v", site)
	}

	// An empty string clears a field; nil leaves it alone.
	if site, _ = s.UpdateSite("demo", nil, str("")); site.Description != "" || site.Title != "New title" {
		t.Errorf("after clearing the description: %+v", site)
	}

	// The change is stored, not just returned.
	if got, _ := s.GetSite("demo"); got.Title != "New title" || got.Description != "" {
		t.Errorf("GetSite after updates: %+v", got)
	}

	if _, err := s.UpdateSite("missing", str("x"), nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown site: err = %v, want ErrNotFound", err)
	}
}
