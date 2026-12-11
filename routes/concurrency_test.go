package routes

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"static-site-hosting/models"
)

// These tests fire many requests at the same moment, the way real traffic
// arrives. Run them with the race detector to also catch unsafe memory access:
//
//	go test -race -run Concurrent ./routes/

const parallel = 20

// runParallel starts n goroutines at once and waits for all of them.
func runParallel(n int, fn func(i int)) {
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start // release every goroutine together for maximum overlap
			fn(i)
		}(i)
	}
	close(start)
	wg.Wait()
}

// TestConcurrentUploads deploys many bundles to one site at once while other
// requests read the site. Every upload must succeed and be recorded.
func TestConcurrentUploads(t *testing.T) {
	h, api := newTestServer(t)
	api.KeepDeployments = 0 // keep every upload so all of them can be counted
	createSite(t, h, "demo")
	deploy(t, h, "/sites/demo/deployments", simpleZip) // so reads have a live site
	zip, err := os.ReadFile(simpleZip)
	if err != nil {
		t.Fatal(err)
	}

	statuses := make([]int, parallel)
	bodies := make([]string, parallel)
	runParallel(parallel, func(i int) {
		// Half the goroutines upload, half read, all at the same time.
		if i%2 == 0 {
			rr := uploadBytes(t, h, "/sites/demo/deployments", zip)
			statuses[i], bodies[i] = rr.Code, rr.Body.String()
			return
		}
		paths := []string{"/s/demo/", "/sites/demo/deployments", "/sites/demo"}
		rr := do(h, http.MethodGet, paths[i%len(paths)], "")
		statuses[i], bodies[i] = rr.Code, rr.Body.String()
	})

	for i, code := range statuses {
		want := http.StatusOK
		if i%2 == 0 {
			want = http.StatusCreated
		}
		if code != want {
			t.Errorf("request %d: status = %d, want %d; body: %s", i, code, want, bodies[i])
		}
	}

	history := decode[[]deploymentView](t, do(h, http.MethodGet, "/sites/demo/deployments", ""))
	if want := 1 + parallel/2; len(history) != want {
		t.Errorf("history has %d deployments, want %d", len(history), want)
	}
	active := 0
	for _, d := range history {
		if d.Status != models.StatusReady {
			t.Errorf("deployment %s has status %q, want ready", d.ID, d.Status)
		}
		if d.Active {
			active++
		}
	}
	if active != 1 {
		t.Errorf("%d deployments are active, want exactly 1", active)
	}
}

// TestConcurrentSiteCreation sends the same new site name many times at once.
// Exactly one request may win; the rest must get 409, never a 500.
func TestConcurrentSiteCreation(t *testing.T) {
	h, _ := newTestServer(t)

	statuses := make([]int, parallel)
	runParallel(parallel, func(i int) {
		statuses[i] = do(h, http.MethodPost, "/sites", `{"name":"race"}`).Code
	})

	created := 0
	for i, code := range statuses {
		switch code {
		case http.StatusCreated:
			created++
		case http.StatusConflict:
		default:
			t.Errorf("request %d: status = %d, want 201 or 409", i, code)
		}
	}
	if created != 1 {
		t.Errorf("%d requests created the site, want exactly 1", created)
	}
}

// TestConcurrentActivations switches the live deployment back and forth from
// many requests at once. Every switch must succeed, and afterwards exactly
// one deployment is live.
func TestConcurrentActivations(t *testing.T) {
	h, _ := newTestServer(t)
	createSite(t, h, "demo")
	v1 := deploy(t, h, "/sites/demo/deployments", simpleZip)
	v2 := deploy(t, h, "/sites/demo/deployments", complexZip)
	ids := []string{v1.ID, v2.ID}

	statuses := make([]int, parallel)
	runParallel(parallel, func(i int) {
		url := fmt.Sprintf("/sites/demo/deployments/%s/activate", ids[i%2])
		statuses[i] = do(h, http.MethodPost, url, "").Code
	})
	for i, code := range statuses {
		if code != http.StatusOK {
			t.Errorf("activation %d: status = %d, want 200", i, code)
		}
	}

	history := decode[[]deploymentView](t, do(h, http.MethodGet, "/sites/demo/deployments", ""))
	active := 0
	for _, d := range history {
		if d.Active {
			active++
		}
	}
	if active != 1 {
		t.Errorf("%d deployments are active, want exactly 1", active)
	}
}

// TestConcurrentUploadsWithPruning uploads many bundles at once with a small
// retention limit, so several uploads prune at the same moment and may pick
// the same old deployments. Every upload must still succeed, the limit must
// hold, the site must stay up, and every remaining row must have its files.
func TestConcurrentUploadsWithPruning(t *testing.T) {
	h, api := newTestServer(t)
	api.KeepDeployments = 3
	createSite(t, h, "demo")
	zip, err := os.ReadFile(simpleZip)
	if err != nil {
		t.Fatal(err)
	}

	statuses := make([]int, parallel)
	runParallel(parallel, func(i int) {
		statuses[i] = uploadBytes(t, h, "/sites/demo/deployments", zip).Code
	})
	for i, code := range statuses {
		if code != http.StatusCreated {
			t.Errorf("upload %d: status = %d, want 201", i, code)
		}
	}

	history := decode[[]deploymentView](t, do(h, http.MethodGet, "/sites/demo/deployments", ""))
	if max := api.KeepDeployments + 1; len(history) > max {
		t.Errorf("%d deployments kept, want at most %d", len(history), max)
	}
	active := 0
	for _, d := range history {
		if d.Active {
			active++
		}
		if _, err := os.Stat(api.Storage.DeploymentDir("demo", d.ID)); err != nil {
			t.Errorf("deployment %s is in the history but its files are missing", d.ID)
		}
	}
	if active != 1 {
		t.Errorf("%d deployments are active, want exactly 1", active)
	}
	expectPage(t, h, "/s/demo/", "Hello, World!")

	// No pruned deployment left its folder behind.
	entries, err := os.ReadDir(filepath.Join(api.Storage.Root, "demo"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(history) {
		t.Errorf("%d folders on disk, %d deployments in the history", len(entries), len(history))
	}
}
