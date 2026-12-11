package routes

import (
	"bytes"
	"log"
	"net/http"
	"os"
	"strings"
	"testing"
)

// TestInternalErrorsDontLeak closes the database mid-test so every request
// that needs it fails, then checks each one gets a 500 whose body says only
// "internal server error": no SQL, file paths or driver messages reach the
// client. The real cause must still be in the server log.
func TestInternalErrorsDontLeak(t *testing.T) {
	h, _, db := newTestServerWithDB(t)
	createSite(t, h, "demo")
	v := deploy(t, h, "/sites/demo/deployments", simpleZip)

	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	db.Close() // from here on, every database call fails

	zip, err := os.ReadFile(simpleZip)
	if err != nil {
		t.Fatal(err)
	}

	requests := []struct {
		name string
		send func() (int, string)
	}{
		{"create site", func() (int, string) {
			rr := do(h, http.MethodPost, "/sites", `{"name":"another"}`)
			return rr.Code, rr.Body.String()
		}},
		{"get site", func() (int, string) {
			rr := do(h, http.MethodGet, "/sites/demo", "")
			return rr.Code, rr.Body.String()
		}},
		{"update site", func() (int, string) {
			rr := do(h, http.MethodPatch, "/sites/demo", `{"title":"x"}`)
			return rr.Code, rr.Body.String()
		}},
		{"upload", func() (int, string) {
			rr := uploadBytes(t, h, "/sites/demo/deployments", zip)
			return rr.Code, rr.Body.String()
		}},
		{"history", func() (int, string) {
			rr := do(h, http.MethodGet, "/sites/demo/deployments", "")
			return rr.Code, rr.Body.String()
		}},
		{"activate", func() (int, string) {
			rr := do(h, http.MethodPost, "/sites/demo/deployments/"+v.ID+"/activate", "")
			return rr.Code, rr.Body.String()
		}},
		{"delete", func() (int, string) {
			rr := do(h, http.MethodDelete, "/sites/demo/deployments/"+v.ID, "")
			return rr.Code, rr.Body.String()
		}},
		{"view live site", func() (int, string) {
			rr := do(h, http.MethodGet, "/s/demo/", "")
			return rr.Code, rr.Body.String()
		}},
		{"preview", func() (int, string) {
			rr := do(h, http.MethodGet, v.PreviewURL, "")
			return rr.Code, rr.Body.String()
		}},
	}
	for _, req := range requests {
		t.Run(req.name, func(t *testing.T) {
			code, body := req.send()
			if code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want 500; body: %s", code, body)
			}
			if !strings.Contains(body, "internal server error") {
				t.Errorf("body %q does not say internal server error", body)
			}
			lower := strings.ToLower(body)
			for _, leak := range []string{"sql", "database", "closed", "/"} {
				if strings.Contains(lower, leak) {
					t.Errorf("body %q leaks %q", body, leak)
				}
			}
		})
	}

	// The full cause is logged for the operator.
	if !strings.Contains(logs.String(), "database is closed") {
		t.Errorf("server log does not contain the real error:\n%s", logs.String())
	}
}

// TestInvalidSiteNamesAreNotFound sends names that can never exist (capitals,
// underscores) to every route that takes a site name. They are rejected before
// any database lookup, as "not found".
func TestInvalidSiteNamesAreNotFound(t *testing.T) {
	h, _ := newTestServer(t)
	for _, req := range []struct{ method, url, body string }{
		{http.MethodGet, "/sites/Bad_Name", ""},
		{http.MethodPatch, "/sites/Bad_Name", `{"title":"x"}`},
		{http.MethodGet, "/sites/Bad_Name/deployments", ""},
		{http.MethodPost, "/sites/Bad_Name/deployments/some-id/activate", ""},
		{http.MethodDelete, "/sites/Bad_Name/deployments/some-id", ""},
		{http.MethodGet, "/s/Bad_Name/", ""},
		{http.MethodGet, "/p/Bad_Name/some-id/", ""},
	} {
		if rr := do(h, req.method, req.url, req.body); rr.Code != http.StatusNotFound {
			t.Errorf("%s %s: status = %d, want 404", req.method, req.url, rr.Code)
		}
	}
}

func TestRedirectKeepsQueryString(t *testing.T) {
	h, _ := newTestServer(t)
	rr := do(h, http.MethodGet, "/s/demo?utm_source=email", "")
	expectStatus(t, rr, http.StatusMovedPermanently)
	if loc := rr.Header().Get("Location"); loc != "/s/demo/?utm_source=email" {
		t.Errorf("Location = %q, want /s/demo/?utm_source=email", loc)
	}
}
