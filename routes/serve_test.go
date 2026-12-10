package routes

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeFiles creates files (slash-separated paths) under dir.
func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// siteServer serves dir at /site/ the same way ServeSite does, without needing a database.
func siteServer(dir string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /site", RedirectToSlash)
	mux.HandleFunc("GET /site/{path...}", func(w http.ResponseWriter, r *http.Request) {
		serveFromDir(w, r, dir, r.PathValue("path"), "v1")
	})
	return mux
}

func get(h http.Handler, url string) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, url, nil))
	return rr
}

func TestServeFromDir(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"index.html":      "<h1>home</h1>",
		"style.css":       "body{}",
		"images/logo.png": "png",
		"docs/index.html": "<h1>docs</h1>",
		"empty/.keep":     "",
	})
	h := siteServer(dir)

	cases := []struct {
		name        string
		url         string
		status      int
		body        string
		contentType string
		location    string
	}{
		{"root serves index.html", "/site/", 200, "<h1>home</h1>", "text/html", ""},
		{"no trailing slash redirects", "/site", 301, "", "", "/site/"},
		{"css file", "/site/style.css", 200, "body{}", "text/css", ""},
		{"file in subfolder", "/site/images/logo.png", 200, "png", "image/png", ""},
		{"subfolder redirects to slash", "/site/docs", 301, "", "", "/site/docs/"},
		{"subfolder serves its index.html", "/site/docs/", 200, "<h1>docs</h1>", "text/html", ""},
		{"missing file is 404", "/site/nope.html", 404, "", "", ""},
		{"folder without index.html is 404, not a listing", "/site/empty/", 404, "", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rr := get(h, tc.url)
			if rr.Code != tc.status {
				t.Fatalf("status = %d, want %d", rr.Code, tc.status)
			}
			if tc.body != "" && rr.Body.String() != tc.body {
				t.Errorf("body = %q, want %q", rr.Body.String(), tc.body)
			}
			if ct := rr.Header().Get("Content-Type"); tc.contentType != "" && !strings.HasPrefix(ct, tc.contentType) {
				t.Errorf("Content-Type = %q, want %q", ct, tc.contentType)
			}
			if loc := rr.Header().Get("Location"); tc.location != "" && loc != tc.location {
				t.Errorf("Location = %q, want %q", loc, tc.location)
			}
			if strings.Contains(rr.Body.String(), ".keep") {
				t.Errorf("response lists folder contents: %q", rr.Body.String())
			}
		})
	}
}

func TestServeFromDirHeaders(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"index.html": "home", "app.js": "x"})
	h := siteServer(dir)

	html := get(h, "/site/")
	if got := html.Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("HTML Cache-Control = %q, want no-cache", got)
	}
	if got := html.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := get(h, "/site/app.js").Header().Get("Cache-Control"); got != "" {
		t.Errorf("JS Cache-Control = %q, want none", got)
	}
}

func TestServeFromDirCustom404(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"index.html": "home", "404.html": "<h1>lost</h1>"})

	rr := get(siteServer(dir), "/site/missing")
	if rr.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rr.Code)
	}
	if rr.Body.String() != "<h1>lost</h1>" {
		t.Errorf("body = %q, want the site's 404.html", rr.Body.String())
	}
}

func TestServeFromDirCannotEscape(t *testing.T) {
	parent := t.TempDir()
	site := filepath.Join(parent, "site")
	writeFiles(t, parent, map[string]string{
		"secret.txt":      "TOP SECRET",
		"site/index.html": "home",
	})

	// A symlink inside the site pointing outside it.
	if err := os.Symlink(filepath.Join(parent, "secret.txt"), filepath.Join(site, "link.txt")); err != nil {
		t.Fatal(err)
	}

	for _, rel := range []string{"../secret.txt", "../../secret.txt", "link.txt"} {
		t.Run(rel, func(t *testing.T) {
			rr := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/site/x", nil)
			serveFromDir(rr, req, site, rel, "v1") // call directly: the mux would clean ".." itself
			if strings.Contains(rr.Body.String(), "TOP SECRET") {
				t.Fatalf("served a file outside the deployment folder via %q", rel)
			}
		})
	}
}

// TestServeRollbackIsNotCached reproduces the rollback caching bug: after a
// browser has cached the newer deployment, switching back to an older one
// (whose files have older timestamps) must still return the older content,
// not 304 Not Modified.
func TestServeRollbackIsNotCached(t *testing.T) {
	oldDir, newDir := t.TempDir(), t.TempDir()
	writeFiles(t, oldDir, map[string]string{"index.html": "old version"})
	writeFiles(t, newDir, map[string]string{"index.html": "new version"})
	// The old deployment's file is genuinely older, as after a real rollback.
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(oldDir, "index.html"), past, past); err != nil {
		t.Fatal(err)
	}

	serve := func(dir, version string, header http.Header) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/site/", nil)
		for k, v := range header {
			req.Header[k] = v
		}
		serveFromDir(rr, req, dir, "", version)
		return rr
	}

	// 1. The browser loads the new deployment and remembers its validators.
	first := serve(newDir, "new", nil)
	if first.Header().Get("Last-Modified") != "" {
		t.Errorf("Last-Modified should not be sent; it breaks rollback")
	}
	tag := first.Header().Get("ETag")
	if tag == "" {
		t.Fatal("expected an ETag")
	}

	// 2. Same deployment, same ETag: 304 is correct.
	if rr := serve(newDir, "new", http.Header{"If-None-Match": {tag}}); rr.Code != http.StatusNotModified {
		t.Errorf("unchanged deployment: status = %d, want 304", rr.Code)
	}

	// 3. Rolled back: the browser sends both validators from step 1.
	rr := serve(oldDir, "old", http.Header{
		"If-None-Match":     {tag},
		"If-Modified-Since": {time.Now().UTC().Format(http.TimeFormat)},
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("after rollback: status = %d, want 200", rr.Code)
	}
	if body, _ := io.ReadAll(rr.Body); string(body) != "old version" {
		t.Errorf("after rollback: body = %q, want old version", body)
	}

	// 4. A browser that cached a response from before this fix sends only
	// If-Modified-Since. It must still get the rolled-back content.
	rr = serve(oldDir, "old", http.Header{
		"If-Modified-Since": {time.Now().UTC().Format(http.TimeFormat)},
	})
	if rr.Code != http.StatusOK {
		t.Errorf("If-Modified-Since only: status = %d, want 200", rr.Code)
	}
}
