package routes

import (
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"log"
	"net/http"
	"os"
	"path"
	"strings"
	"time"

	"static-site-hosting/services"
)

// ServeSite handles GET /s/{name}/{path...}: it serves the site's active deployment.
func (a *API) ServeSite(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !services.ValidSiteName(name) {
		http.NotFound(w, r)
		return
	}
	site, err := a.Store.GetSite(name)
	if errors.Is(err, services.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Printf("internal error: %v", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if site.ActiveDeploymentID == nil {
		http.Error(w, "this site has no live deployment yet", http.StatusNotFound)
		return
	}
	dir := a.Storage.DeploymentDir(name, *site.ActiveDeploymentID)
	serveFromDir(w, r, dir, r.PathValue("path"), *site.ActiveDeploymentID)
}

// RedirectToSlash handles GET /s/{name} (no trailing slash) by redirecting to /s/{name}/.
//
// This matters because the browser resolves relative links against the URL.
// On /s/simple, a link to "style.css" would load /s/style.css (wrong).
// On /s/simple/, it loads /s/simple/style.css (right).
func RedirectToSlash(w http.ResponseWriter, r *http.Request) {
	target := r.URL.EscapedPath() + "/"
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, target, http.StatusMovedPermanently)
}

// serveFromDir serves one file of a deployment folder. version is the
// deployment id; it goes into the ETag so browser caches are per deployment.
//
// os.OpenRoot confines every file access to dir: even a path with ".." or a
// symlink cannot reach a file outside it. This is enforced by the OS-level
// lookup, not just by string checks.
func serveFromDir(w http.ResponseWriter, r *http.Request, dir, rel, version string) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		log.Printf("opening deployment folder %s: %v", dir, err)
		http.NotFound(w, r)
		return
	}
	defer root.Close()

	// Turn the URL path into a clean path relative to the deployment folder.
	// Cleaning against "/" turns "../../x" into "x", so it can't climb out.
	name := strings.TrimPrefix(path.Clean("/"+rel), "/")
	if name == "" {
		name = "."
	}

	info, err := root.Stat(name)
	if err != nil {
		serveNotFound(w, r, root)
		return
	}

	// A folder: serve its index.html, but only once the URL ends in "/",
	// so relative links inside that page resolve to the right folder.
	if info.IsDir() {
		if !strings.HasSuffix(r.URL.Path, "/") {
			RedirectToSlash(w, r)
			return
		}
		name = path.Join(name, "index.html")
		info, err = root.Stat(name)
		if err != nil || info.IsDir() {
			// No index.html: return 404 rather than listing the folder's files.
			serveNotFound(w, r, root)
			return
		}
	}

	f, err := root.Open(name)
	if err != nil {
		serveNotFound(w, r, root)
		return
	}
	defer f.Close()

	setFileHeaders(w, name)

	// Caching is keyed on the deployment, not on file timestamps.
	//
	// A timestamp check ("changed since 07:53?") breaks rollback: the older
	// deployment's files really are older, so the server would answer
	// 304 Not Modified and the browser would keep showing the newer site.
	// An ETag built from the deployment id and the file path changes whenever
	// a different deployment is live, and a deployment's files never change
	// after upload, so it is always correct.
	w.Header().Set("ETag", etag(version, name))

	// ServeContent sets Content-Type from the file extension and handles HEAD,
	// Range requests and If-None-Match (304 when the ETag still matches).
	// A zero time disables Last-Modified and If-Modified-Since on purpose.
	http.ServeContent(w, r, name, time.Time{}, f)
}

// etag identifies one file of one deployment, e.g. "20261210T150405-a1b2c3d4-9f3c...".
// The path is hashed so the tag never contains characters an ETag can't hold.
func etag(version, name string) string {
	h := fnv.New64a()
	h.Write([]byte(name))
	return fmt.Sprintf(`"%s-%x"`, version, h.Sum64())
}

// serveNotFound returns 404, using the site's own 404.html if it shipped one.
func serveNotFound(w http.ResponseWriter, r *http.Request, root *os.Root) {
	f, err := root.Open("404.html")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	setFileHeaders(w, "404.html")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	if r.Method != http.MethodHead {
		io.Copy(w, f)
	}
}

func setFileHeaders(w http.ResponseWriter, name string) {
	// Stop browsers from guessing a file's type (e.g. running an uploaded
	// .txt as a script); trust the Content-Type we send.
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// HTML is revalidated on every visit, so a new deploy or a rollback
	// shows up immediately instead of serving a cached old page.
	if strings.HasSuffix(name, ".html") {
		w.Header().Set("Cache-Control", "no-cache")
	}
}
