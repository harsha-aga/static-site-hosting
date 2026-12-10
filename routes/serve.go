package routes

import (
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path"
	"strings"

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
	serveFromDir(w, r, dir, r.PathValue("path"))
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

// serveFromDir serves one file of a deployment folder.
//
// os.OpenRoot confines every file access to dir: even a path with ".." or a
// symlink cannot reach a file outside it. This is enforced by the OS-level
// lookup, not just by string checks.
func serveFromDir(w http.ResponseWriter, r *http.Request, dir, rel string) {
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
	// ServeContent sets Content-Type from the file extension and handles
	// HEAD, Range requests and If-Modified-Since (304 Not Modified).
	http.ServeContent(w, r, name, info.ModTime(), f)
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
