package routes

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"strings"

	"static-site-hosting/models"
	"static-site-hosting/services"
)

// DefaultKeepDeployments is how many recent deployments each site keeps for
// rollback; older ones are deleted after each successful upload.
const DefaultKeepDeployments = 10

// DefaultMaxUploadBytes caps the size of an uploaded zip (compressed).
// The uncompressed size is capped separately by services.Storage.
const DefaultMaxUploadBytes = 50 << 20 // 50 MB

// API holds what the site and deployment handlers need.
type API struct {
	Store          *services.Store
	Storage        *services.Storage
	MaxUploadBytes int64
	// APIKey must be sent as "Authorization: Bearer <key>" on every /sites
	// request. Serving sites to visitors needs no key.
	APIKey string
	// KeepDeployments is how many recent deployments a site keeps, plus the
	// live one; 0 keeps everything.
	KeepDeployments int
}

func NewAPI(store *services.Store, storage *services.Storage, apiKey string) *API {
	return &API{
		Store:           store,
		Storage:         storage,
		MaxUploadBytes:  DefaultMaxUploadBytes,
		APIKey:          apiKey,
		KeepDeployments: DefaultKeepDeployments,
	}
}

// Register adds the API routes to the mux.
// Go 1.22+ patterns match on method and capture {name} for r.PathValue.
func (a *API) Register(mux *http.ServeMux) {
	// Management API: requires the API key.
	auth := a.requireAPIKey
	mux.HandleFunc("POST /sites", auth(a.CreateSite))
	mux.HandleFunc("GET /sites/{name}", auth(a.GetSite))
	mux.HandleFunc("PATCH /sites/{name}", auth(a.UpdateSite))
	mux.HandleFunc("POST /sites/{name}/deployments", auth(a.CreateDeployment))
	mux.HandleFunc("GET /sites/{name}/deployments", auth(a.ListDeployments))
	mux.HandleFunc("POST /sites/{name}/deployments/{id}/activate", auth(a.ActivateDeployment))
	mux.HandleFunc("DELETE /sites/{name}/deployments/{id}", auth(a.DeleteDeployment))

	// Everything below is public: it serves sites to visitors.

	// Serving the live site. GET patterns also answer HEAD requests.
	mux.HandleFunc("GET /s/{name}", RedirectToSlash)
	mux.HandleFunc("GET /s/{name}/{path...}", a.ServeSite)

	// Previewing any ready deployment, live or not.
	mux.HandleFunc("GET /p/{name}/{id}", RedirectToSlash)
	mux.HandleFunc("GET /p/{name}/{id}/{path...}", a.PreviewDeployment)
}

// CreateSite handles POST /sites with a JSON body like
// {"name": "my-site", "title": "My Site", "description": "..."}.
// Only name is required; title and description describe the site and can be
// changed later with PATCH.
func (a *API) CreateSite(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name        string `json:"name"`
		Title       string `json:"title"`
		Description string `json:"description"`
	}
	if !decodeJSON(w, r, &req, `expected a JSON body like {"name": "my-site", "title": "My Site", "description": "..."}`) {
		return
	}
	if !services.ValidSiteName(req.Name) {
		writeError(w, http.StatusBadRequest, "site name must be 1-63 characters: lowercase letters, digits and hyphens")
		return
	}
	title, description := strings.TrimSpace(req.Title), strings.TrimSpace(req.Description)
	if msg := services.CheckSiteDetails(title, description); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}

	site, err := a.Store.CreateSite(req.Name, title, description)
	if errors.Is(err, services.ErrAlreadyExists) {
		writeError(w, http.StatusConflict, "a site with this name already exists")
		return
	}
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, site)
}

// UpdateSite handles PATCH /sites/{name}: it changes the title and/or
// description. Fields left out of the body keep their current values. The
// name can't be changed, because it is part of every URL of the site.
func (a *API) UpdateSite(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !services.ValidSiteName(name) {
		writeError(w, http.StatusNotFound, "site not found")
		return
	}

	// Pointers tell "not sent" (nil) apart from "sent as empty" (""), so
	// {"description": ""} clears the description but leaves the title alone.
	var req struct {
		Name        *string `json:"name"`
		Title       *string `json:"title"`
		Description *string `json:"description"`
	}
	if !decodeJSON(w, r, &req, `expected a JSON body like {"title": "My Site", "description": "..."}`) {
		return
	}
	if req.Name != nil {
		writeError(w, http.StatusBadRequest, "a site's name can't be changed: it is part of every URL of the site")
		return
	}
	if req.Title == nil && req.Description == nil {
		writeError(w, http.StatusBadRequest, "nothing to update: send a title and/or a description")
		return
	}
	var title, description string
	if req.Title != nil {
		title = strings.TrimSpace(*req.Title)
		req.Title = &title
	}
	if req.Description != nil {
		description = strings.TrimSpace(*req.Description)
		req.Description = &description
	}
	if msg := services.CheckSiteDetails(title, description); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}

	site, err := a.Store.UpdateSite(name, req.Title, req.Description)
	if errors.Is(err, services.ErrNotFound) {
		writeError(w, http.StatusNotFound, "site not found")
		return
	}
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, site)
}

// decodeJSON reads a small JSON request body into v. Unknown fields are
// rejected, so a typo such as "titel" is reported instead of silently ignored.
// On failure it writes a 400 with usage and returns false.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any, usage string) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // site details never need more than 1 MB
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, usage)
		return false
	}
	return true
}

// GetSite handles GET /sites/{name}.
func (a *API) GetSite(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !services.ValidSiteName(name) {
		writeError(w, http.StatusNotFound, "site not found")
		return
	}
	site, err := a.Store.GetSite(name)
	if errors.Is(err, services.ErrNotFound) {
		writeError(w, http.StatusNotFound, "site not found")
		return
	}
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, site)
}

// CreateDeployment handles POST /sites/{name}/deployments with a multipart
// form field "file" holding the zip. A successful upload goes live right away.
//
// Order of work: check the site exists, save the upload to a temp file,
// record the deployment as "uploading", extract it, then mark it "ready"
// and make it the active deployment. If extraction fails the deployment is
// kept as "failed", so the history shows the attempt.
func (a *API) CreateDeployment(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !services.ValidSiteName(name) {
		writeError(w, http.StatusNotFound, "site not found")
		return
	}
	if _, err := a.Store.GetSite(name); err != nil {
		if errors.Is(err, services.ErrNotFound) {
			writeError(w, http.StatusNotFound, "site not found")
			return
		}
		serverError(w, err)
		return
	}

	// Stop reading once the upload passes the limit, instead of filling the disk.
	r.Body = http.MaxBytesReader(w, r.Body, a.MaxUploadBytes)
	upload, _, err := r.FormFile("file")
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, "upload is larger than the size limit")
			return
		}
		writeError(w, http.StatusBadRequest, `expected a multipart form with the zip in a "file" field`)
		return
	}
	defer upload.Close()
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}

	// The zip reader needs random access, so copy the upload to a temp file.
	tmp, err := os.CreateTemp("", "upload-*.zip")
	if err != nil {
		serverError(w, err)
		return
	}
	defer os.Remove(tmp.Name())
	if _, err := io.Copy(tmp, upload); err != nil {
		tmp.Close()
		serverError(w, err)
		return
	}
	if err := tmp.Close(); err != nil {
		serverError(w, err)
		return
	}

	id := services.NewDeploymentID()
	deployment, err := a.Store.CreateDeployment(name, id)
	if err != nil {
		serverError(w, err)
		return
	}

	result, err := a.Storage.Extract(tmp.Name(), name, id)
	if err != nil {
		if markErr := a.Store.MarkDeploymentFailed(id); markErr != nil {
			log.Printf("marking deployment %s failed: %v", id, markErr)
		}
		if errors.Is(err, services.ErrInvalidBundle) {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error":         err.Error(),
				"deployment_id": id,
			})
			return
		}
		serverError(w, err)
		return
	}

	// ?activate=false uploads without going live, so the deployment can be
	// checked at its preview URL first and activated later.
	activate := r.URL.Query().Get("activate") != "false"

	// Mark ready and (usually) go live in one step, so a concurrent upload's
	// pruning can never delete this deployment in between. See PublishDeployment.
	if err := a.Store.PublishDeployment(name, id, result.FileCount, result.SizeBytes, activate); err != nil {
		serverError(w, err)
		return
	}

	// Build the response from what we already know instead of reading the row
	// back: with ?activate=false and a small retention limit, a concurrent
	// prune may already have removed it, which isn't an error for this upload.
	deployment.Status = models.StatusReady
	deployment.FileCount = result.FileCount
	deployment.SizeBytes = result.SizeBytes
	view := newDeploymentView(*deployment, nil)
	view.Active = activate

	// Keep disk use bounded: drop deployments beyond the retention limit.
	a.pruneDeployments(name)

	writeJSON(w, http.StatusCreated, view)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("writing JSON response: %v", err)
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// serverError logs the real cause but tells the client only that something
// went wrong, so internal details (paths, SQL) never leak in responses.
func serverError(w http.ResponseWriter, err error) {
	log.Printf("internal error: %v", err)
	writeError(w, http.StatusInternalServerError, "internal server error")
}
