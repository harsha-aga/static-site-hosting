package routes

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"static-site-hosting/models"
	"static-site-hosting/services"
)

// These tests drive the real HTTP routes end to end: a real SQLite database
// file and real storage folder (both in a temp dir), the real mux, and the
// example bundles from /examples. Only the network is skipped: requests go
// straight to the handler through httptest.

const (
	simpleZip  = "../examples/simple-bundle.zip"
	complexZip = "../examples/complex-bundle.zip"
	testAPIKey = "test-api-key"
)

// newTestServer builds the full API on a fresh database and storage folder.
func newTestServer(t *testing.T) (http.Handler, *API) {
	t.Helper()
	h, api, _ := newTestServerWithDB(t)
	return h, api
}

// newTestServerWithDB is newTestServer that also returns the database, so a
// test can close it to simulate the database failing.
func newTestServerWithDB(t *testing.T) (http.Handler, *API, *sql.DB) {
	t.Helper()
	dir := t.TempDir()

	// Same database settings as the real server.
	db, err := services.OpenDB(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	store, err := services.NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	api := NewAPI(store, services.NewStorage(filepath.Join(dir, "data")), testAPIKey)
	mux := http.NewServeMux()
	api.Register(mux)
	return mux, api, db
}

// do sends a request with the API key, like an authorized client.
// auth_test.go covers requests without it.
func do(h http.Handler, method, url, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, url, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testAPIKey)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

// uploadBytes posts data as the multipart field "file", like `curl -F file=@...`.
func uploadBytes(t *testing.T, h http.Handler, url string, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", "bundle.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, url, &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+testAPIKey)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func uploadFile(t *testing.T, h http.Handler, url, path string) *httptest.ResponseRecorder {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return uploadBytes(t, h, url, data)
}

func expectStatus(t *testing.T, rr *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rr.Code != want {
		t.Fatalf("status = %d, want %d; body: %s", rr.Code, want, rr.Body.String())
	}
}

func decode[T any](t *testing.T, rr *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rr.Body.Bytes(), &v); err != nil {
		t.Fatalf("decoding %s: %v", rr.Body.String(), err)
	}
	return v
}

func createSite(t *testing.T, h http.Handler, name string) {
	t.Helper()
	expectStatus(t, do(h, http.MethodPost, "/sites", `{"name":"`+name+`"}`), http.StatusCreated)
}

// deploy uploads a bundle and returns the new deployment.
func deploy(t *testing.T, h http.Handler, url, zip string) deploymentView {
	t.Helper()
	rr := uploadFile(t, h, url, zip)
	expectStatus(t, rr, http.StatusCreated)
	return decode[deploymentView](t, rr)
}

func expectPage(t *testing.T, h http.Handler, url, contains string) {
	t.Helper()
	rr := do(h, http.MethodGet, url, "")
	expectStatus(t, rr, http.StatusOK)
	if !strings.Contains(rr.Body.String(), contains) {
		t.Fatalf("GET %s: body does not contain %q", url, contains)
	}
}

func TestCreateSite(t *testing.T) {
	h, _ := newTestServer(t)

	rr := do(h, http.MethodPost, "/sites", `{"name":"demo"}`)
	expectStatus(t, rr, http.StatusCreated)
	site := decode[models.Site](t, rr)
	if site.Name != "demo" || site.ActiveDeploymentID != nil {
		t.Errorf("got %+v, want name demo and no active deployment", site)
	}

	expectStatus(t, do(h, http.MethodPost, "/sites", `{"name":"demo"}`), http.StatusConflict)
	expectStatus(t, do(h, http.MethodPost, "/sites", `{"name":"Bad Name!"}`), http.StatusBadRequest)
	expectStatus(t, do(h, http.MethodPost, "/sites", `{"name":"../etc"}`), http.StatusBadRequest)
	expectStatus(t, do(h, http.MethodPost, "/sites", `not json`), http.StatusBadRequest)

	expectStatus(t, do(h, http.MethodGet, "/sites/demo", ""), http.StatusOK)
	expectStatus(t, do(h, http.MethodGet, "/sites/missing", ""), http.StatusNotFound)
}

func TestUploadAndServe(t *testing.T) {
	h, _ := newTestServer(t)
	createSite(t, h, "demo")

	d := deploy(t, h, "/sites/demo/deployments", simpleZip)
	if d.Status != models.StatusReady || d.FileCount != 4 || !d.Active {
		t.Fatalf("got %+v, want ready, 4 files, active", d)
	}

	// The site record now points at the new deployment.
	site := decode[models.Site](t, do(h, http.MethodGet, "/sites/demo", ""))
	if site.ActiveDeploymentID == nil || *site.ActiveDeploymentID != d.ID {
		t.Errorf("active deployment = %v, want %s", site.ActiveDeploymentID, d.ID)
	}

	expectPage(t, h, "/s/demo/", "Hello, World!")
	expectPage(t, h, "/s/demo/style.css", "box-sizing")

	rr := do(h, http.MethodGet, "/s/demo", "")
	expectStatus(t, rr, http.StatusMovedPermanently)
	if loc := rr.Header().Get("Location"); loc != "/s/demo/" {
		t.Errorf("redirect Location = %q, want /s/demo/", loc)
	}

	expectStatus(t, do(h, http.MethodGet, "/s/demo/missing.html", ""), http.StatusNotFound)
	expectStatus(t, do(h, http.MethodGet, "/s/nope/", ""), http.StatusNotFound)
}

func TestUploadErrors(t *testing.T) {
	h, api := newTestServer(t)
	createSite(t, h, "demo")

	// Unknown site.
	expectStatus(t, uploadFile(t, h, "/sites/nope/deployments", simpleZip), http.StatusNotFound)

	// No "file" field.
	expectStatus(t, do(h, http.MethodPost, "/sites/demo/deployments", ""), http.StatusBadRequest)

	// Not a zip: rejected, but recorded as a failed deployment.
	rr := uploadBytes(t, h, "/sites/demo/deployments", []byte("hello, not a zip"))
	expectStatus(t, rr, http.StatusBadRequest)
	history := decode[[]deploymentView](t, do(h, http.MethodGet, "/sites/demo/deployments", ""))
	if len(history) != 1 || history[0].Status != models.StatusFailed || history[0].PreviewURL != "" {
		t.Errorf("history = %+v, want one failed deployment without a preview", history)
	}

	// A failed upload never goes live.
	expectStatus(t, do(h, http.MethodGet, "/s/demo/", ""), http.StatusNotFound)

	// Over the upload size limit.
	api.MaxUploadBytes = 1000
	expectStatus(t, uploadFile(t, h, "/sites/demo/deployments", simpleZip), http.StatusRequestEntityTooLarge)
}

// TestRollbackAndPreview walks the full release flow from the manual test:
// deploy v1, upload v2 without going live, preview it, promote it, roll back,
// and refuse to activate a failed deployment.
func TestRollbackAndPreview(t *testing.T) {
	h, _ := newTestServer(t)
	createSite(t, h, "demo")

	v1 := deploy(t, h, "/sites/demo/deployments", simpleZip)
	bad := uploadBytes(t, h, "/sites/demo/deployments", []byte("not a zip"))
	expectStatus(t, bad, http.StatusBadRequest)
	badID := decode[map[string]string](t, bad)["deployment_id"]
	v2 := deploy(t, h, "/sites/demo/deployments?activate=false", complexZip)

	if v2.Active {
		t.Fatal("v2 uploaded with ?activate=false should not be active")
	}

	// v1 stays live while v2 can be previewed.
	expectPage(t, h, "/s/demo/", "Hello, World!")
	expectPage(t, h, v2.PreviewURL, "Acme Creative")
	expectPage(t, h, v2.PreviewURL+"images/sample1.jpg", "")

	// History: newest first, only v1 active, the failed one has no preview.
	history := decode[[]deploymentView](t, do(h, http.MethodGet, "/sites/demo/deployments", ""))
	if len(history) != 3 {
		t.Fatalf("history has %d entries, want 3", len(history))
	}
	wantIDs := []string{v2.ID, badID, v1.ID}
	wantActive := []bool{false, false, true}
	for i, d := range history {
		if d.ID != wantIDs[i] || d.Active != wantActive[i] {
			t.Errorf("history[%d] = %s active=%v, want %s active=%v", i, d.ID, d.Active, wantIDs[i], wantActive[i])
		}
	}

	// Promote v2.
	expectStatus(t, do(h, http.MethodPost, "/sites/demo/deployments/"+v2.ID+"/activate", ""), http.StatusOK)
	expectPage(t, h, "/s/demo/", "Acme Creative")

	// Roll back to v1.
	expectStatus(t, do(h, http.MethodPost, "/sites/demo/deployments/"+v1.ID+"/activate", ""), http.StatusOK)
	expectPage(t, h, "/s/demo/", "Hello, World!")

	// A failed deployment can't be activated or previewed; unknown ids are 404.
	expectStatus(t, do(h, http.MethodPost, "/sites/demo/deployments/"+badID+"/activate", ""), http.StatusConflict)
	expectStatus(t, do(h, http.MethodGet, "/p/demo/"+badID+"/", ""), http.StatusNotFound)
	expectStatus(t, do(h, http.MethodPost, "/sites/demo/deployments/nope/activate", ""), http.StatusNotFound)
	expectStatus(t, do(h, http.MethodGet, "/p/demo/nope/", ""), http.StatusNotFound)

	// v1 is still live after the refused activation.
	expectPage(t, h, "/s/demo/", "Hello, World!")
}

// TestDeploymentsAreScopedToTheirSite checks one site can't activate or
// preview another site's deployment by putting its id in the URL.
func TestDeploymentsAreScopedToTheirSite(t *testing.T) {
	h, _ := newTestServer(t)
	createSite(t, h, "alpha")
	createSite(t, h, "beta")
	a := deploy(t, h, "/sites/alpha/deployments", simpleZip)
	deploy(t, h, "/sites/beta/deployments", complexZip)

	expectStatus(t, do(h, http.MethodPost, "/sites/beta/deployments/"+a.ID+"/activate", ""), http.StatusNotFound)
	expectStatus(t, do(h, http.MethodGet, "/p/beta/"+a.ID+"/", ""), http.StatusNotFound)
	expectPage(t, h, "/s/beta/", "Acme Creative")
}

func TestDeleteDeployment(t *testing.T) {
	h, api := newTestServer(t)
	createSite(t, h, "demo")
	v1 := deploy(t, h, "/sites/demo/deployments", simpleZip)
	v2 := deploy(t, h, "/sites/demo/deployments?activate=false", complexZip)
	v2Dir := api.Storage.DeploymentDir("demo", v2.ID)
	if _, err := os.Stat(v2Dir); err != nil {
		t.Fatalf("v2 files missing before delete: %v", err)
	}

	// The live deployment can't be deleted.
	expectStatus(t, do(h, http.MethodDelete, "/sites/demo/deployments/"+v1.ID, ""), http.StatusConflict)
	expectPage(t, h, "/s/demo/", "Hello, World!")

	// A non-live one can: row and files both go.
	expectStatus(t, do(h, http.MethodDelete, "/sites/demo/deployments/"+v2.ID, ""), http.StatusNoContent)
	if _, err := os.Stat(v2Dir); !os.IsNotExist(err) {
		t.Error("v2 files still on disk after delete")
	}
	expectStatus(t, do(h, http.MethodGet, v2.PreviewURL, ""), http.StatusNotFound)
	expectStatus(t, do(h, http.MethodPost, "/sites/demo/deployments/"+v2.ID+"/activate", ""), http.StatusNotFound)
	history := decode[[]deploymentView](t, do(h, http.MethodGet, "/sites/demo/deployments", ""))
	if len(history) != 1 || history[0].ID != v1.ID {
		t.Errorf("history = %+v, want only v1", history)
	}

	// Deleting again, or an unknown id, is 404.
	expectStatus(t, do(h, http.MethodDelete, "/sites/demo/deployments/"+v2.ID, ""), http.StatusNotFound)
	expectStatus(t, do(h, http.MethodDelete, "/sites/nope/deployments/"+v1.ID, ""), http.StatusNotFound)

	// Once another deployment is live, the old live one can be deleted.
	deploy(t, h, "/sites/demo/deployments", complexZip) // v3, now live
	expectStatus(t, do(h, http.MethodDelete, "/sites/demo/deployments/"+v1.ID, ""), http.StatusNoContent)
	expectPage(t, h, "/s/demo/", "Acme Creative")
}

func TestUploadsPruneOldDeployments(t *testing.T) {
	h, api := newTestServer(t)
	api.KeepDeployments = 2
	createSite(t, h, "demo")

	var ids []string
	for i := 0; i < 4; i++ {
		ids = append(ids, deploy(t, h, "/sites/demo/deployments", simpleZip).ID)
	}

	history := decode[[]deploymentView](t, do(h, http.MethodGet, "/sites/demo/deployments", ""))
	if len(history) != 2 || history[0].ID != ids[3] || history[1].ID != ids[2] {
		t.Fatalf("history = %+v, want the newest two", history)
	}
	for _, old := range ids[:2] {
		if _, err := os.Stat(api.Storage.DeploymentDir("demo", old)); !os.IsNotExist(err) {
			t.Errorf("files of pruned deployment %s are still on disk", old)
		}
	}
	expectPage(t, h, "/s/demo/", "Hello, World!")

	// Rollback still works within the kept window.
	expectStatus(t, do(h, http.MethodPost, "/sites/demo/deployments/"+ids[2]+"/activate", ""), http.StatusOK)
}

func TestPruningKeepsTheLiveDeployment(t *testing.T) {
	h, api := newTestServer(t)
	api.KeepDeployments = 1
	createSite(t, h, "demo")

	live := deploy(t, h, "/sites/demo/deployments", simpleZip)
	// Two staged uploads that don't go live: pruning must not remove the live one.
	deploy(t, h, "/sites/demo/deployments?activate=false", complexZip)
	newest := deploy(t, h, "/sites/demo/deployments?activate=false", complexZip)

	history := decode[[]deploymentView](t, do(h, http.MethodGet, "/sites/demo/deployments", ""))
	if len(history) != 2 || history[0].ID != newest.ID || history[1].ID != live.ID {
		t.Fatalf("history = %+v, want the newest one plus the live one", history)
	}
	expectPage(t, h, "/s/demo/", "Hello, World!")
}

func TestSiteDetails(t *testing.T) {
	h, _ := newTestServer(t)

	// Created with a title and description (surrounding spaces are trimmed).
	rr := do(h, http.MethodPost, "/sites", `{"name":"demo","title":"  Acme Site ","description":"Spring campaign"}`)
	expectStatus(t, rr, http.StatusCreated)
	site := decode[models.Site](t, rr)
	if site.Title != "Acme Site" || site.Description != "Spring campaign" {
		t.Fatalf("created %+v", site)
	}

	// Name only still works; the details are empty.
	rr = do(h, http.MethodPost, "/sites", `{"name":"plain"}`)
	expectStatus(t, rr, http.StatusCreated)
	if s := decode[models.Site](t, rr); s.Title != "" || s.Description != "" {
		t.Errorf("site without details: %+v", s)
	}

	// PATCH changes only what is sent.
	rr = do(h, http.MethodPatch, "/sites/demo", `{"description":"Summer campaign"}`)
	expectStatus(t, rr, http.StatusOK)
	if s := decode[models.Site](t, rr); s.Title != "Acme Site" || s.Description != "Summer campaign" {
		t.Errorf("after PATCH: %+v", s)
	}

	// Uploads and rollbacks describe versions, not the site: details stay.
	v1 := deploy(t, h, "/sites/demo/deployments", simpleZip)
	deploy(t, h, "/sites/demo/deployments", complexZip)
	expectStatus(t, do(h, http.MethodPost, "/sites/demo/deployments/"+v1.ID+"/activate", ""), http.StatusOK)
	if s := decode[models.Site](t, do(h, http.MethodGet, "/sites/demo", "")); s.Title != "Acme Site" || s.Description != "Summer campaign" {
		t.Errorf("after upload and rollback: %+v", s)
	}

	rejected := []struct {
		name, method, url, body string
		want                    int
	}{
		{"rename", http.MethodPatch, "/sites/demo", `{"name":"other"}`, http.StatusBadRequest},
		{"nothing to update", http.MethodPatch, "/sites/demo", `{}`, http.StatusBadRequest},
		{"unknown field", http.MethodPatch, "/sites/demo", `{"titel":"typo"}`, http.StatusBadRequest},
		{"not JSON", http.MethodPatch, "/sites/demo", `title=x`, http.StatusBadRequest},
		{"title too long", http.MethodPatch, "/sites/demo", `{"title":"` + strings.Repeat("a", 101) + `"}`, http.StatusBadRequest},
		{"title over two lines", http.MethodPatch, "/sites/demo", `{"title":"a\nb"}`, http.StatusBadRequest},
		{"unknown site", http.MethodPatch, "/sites/missing", `{"title":"x"}`, http.StatusNotFound},
		{"create with too long title", http.MethodPost, "/sites", `{"name":"long","title":"` + strings.Repeat("a", 101) + `"}`, http.StatusBadRequest},
		{"create with unknown field", http.MethodPost, "/sites", `{"name":"typo","titel":"x"}`, http.StatusBadRequest},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			expectStatus(t, do(h, tc.method, tc.url, tc.body), tc.want)
		})
	}

	// None of the rejected requests changed anything.
	if s := decode[models.Site](t, do(h, http.MethodGet, "/sites/demo", "")); s.Title != "Acme Site" || s.Description != "Summer campaign" {
		t.Errorf("after rejected requests: %+v", s)
	}
	expectStatus(t, do(h, http.MethodGet, "/sites/long", ""), http.StatusNotFound)
}
