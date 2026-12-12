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

// RedirectToSlash sends /s/{name} to /s/{name}/, so relative links like "style.css" resolve inside the site.
func RedirectToSlash(w http.ResponseWriter, r *http.Request) {
	target := r.URL.EscapedPath() + "/"
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, target, http.StatusMovedPermanently)
}

// serveFromDir serves one file of a deployment; os.OpenRoot stops any path from escaping dir.
func serveFromDir(w http.ResponseWriter, r *http.Request, dir, rel, version string) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		log.Printf("opening deployment folder %s: %v", dir, err)
		http.NotFound(w, r)
		return
	}
	defer root.Close()

	// Clean the path against "/" so "../../x" becomes "x" and can't climb out.
	name := strings.TrimPrefix(path.Clean("/"+rel), "/")
	if name == "" {
		name = "."
	}

	info, err := root.Stat(name)
	if err != nil {
		serveNotFound(w, r, root)
		return
	}

	// A folder serves its index.html, once the URL ends in "/" so relative links work.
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

	// The ETag is per deployment, not per timestamp, so a rollback to older files never gets a stale 304.
	w.Header().Set("ETag", etag(version, name))

	// ServeContent handles Content-Type, HEAD, Range and 304s; a zero time turns off Last-Modified on purpose.
	http.ServeContent(w, r, name, time.Time{}, f)
}

// etag identifies one file of one deployment; the path is hashed to keep the tag valid.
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
	// Don't let browsers guess file types (e.g. run a .txt as a script).
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// Revalidate HTML on every visit, so deploys and rollbacks show up at once.
	if strings.HasSuffix(name, ".html") {
		w.Header().Set("Cache-Control", "no-cache")
	}
}
