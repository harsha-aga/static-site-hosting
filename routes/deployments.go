package routes

import (
	"errors"
	"log"
	"net/http"

	"static-site-hosting/models"
	"static-site-hosting/services"
)

// deploymentView is a deployment as the API returns it, with two extra fields:
// whether it is the site's live deployment, and where to preview it.
type deploymentView struct {
	models.Deployment
	Active     bool   `json:"active"`
	PreviewURL string `json:"preview_url,omitempty"`
}

func newDeploymentView(d models.Deployment, activeID *string) deploymentView {
	v := deploymentView{Deployment: d}
	v.Active = activeID != nil && *activeID == d.ID
	if d.Status == models.StatusReady {
		v.PreviewURL = "/p/" + d.SiteName + "/" + d.ID + "/"
	}
	return v
}

// ListDeployments handles GET /sites/{name}/deployments: the site's history, newest first.
func (a *API) ListDeployments(w http.ResponseWriter, r *http.Request) {
	site, ok := a.lookupSite(w, r)
	if !ok {
		return
	}
	list, err := a.Store.ListDeployments(site.Name)
	if err != nil {
		serverError(w, err)
		return
	}
	views := make([]deploymentView, 0, len(list))
	for _, d := range list {
		views = append(views, newDeploymentView(d, site.ActiveDeploymentID))
	}
	writeJSON(w, http.StatusOK, views)
}

// ActivateDeployment handles POST /sites/{name}/deployments/{id}/activate.
// It makes an existing ready deployment live: a rollback to an older version,
// or promoting one that was uploaded with ?activate=false. No files are copied;
// only the site's pointer changes, so it is instant.
func (a *API) ActivateDeployment(w http.ResponseWriter, r *http.Request) {
	site, ok := a.lookupSite(w, r)
	if !ok {
		return
	}
	d, err := a.Store.GetDeployment(site.Name, r.PathValue("id"))
	if errors.Is(err, services.ErrNotFound) {
		writeError(w, http.StatusNotFound, "deployment not found")
		return
	}
	if err != nil {
		serverError(w, err)
		return
	}
	if d.Status != models.StatusReady {
		writeError(w, http.StatusConflict, "only a ready deployment can be activated (this one is "+d.Status+")")
		return
	}
	if err := a.Store.SetActiveDeployment(site.Name, d.ID); err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, newDeploymentView(*d, &d.ID))
}

// DeleteDeployment handles DELETE /sites/{name}/deployments/{id}.
// The live deployment can't be deleted (409): activate another one first.
func (a *API) DeleteDeployment(w http.ResponseWriter, r *http.Request) {
	site, ok := a.lookupSite(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	err := a.Store.DeleteDeployment(site.Name, id)
	switch {
	case errors.Is(err, services.ErrNotFound):
		writeError(w, http.StatusNotFound, "deployment not found")
		return
	case errors.Is(err, services.ErrDeploymentLive):
		writeError(w, http.StatusConflict, "this deployment is live; activate another deployment before deleting it")
		return
	case errors.Is(err, services.ErrDeploymentInProgress):
		writeError(w, http.StatusConflict, "this deployment is still uploading")
		return
	case err != nil:
		serverError(w, err)
		return
	}

	// The row is deleted first, then the files. If removing the files fails,
	// the result is an unused folder on disk, which is harmless; the reverse
	// order could leave a "ready" deployment whose files are gone.
	if err := a.Storage.RemoveDeployment(site.Name, id); err != nil {
		log.Printf("deployment %s deleted, but removing its files failed: %v", id, err)
	}
	w.WriteHeader(http.StatusNoContent)
}

// pruneDeployments deletes a site's deployments beyond the retention limit,
// rows first and then files. A failure is logged, not returned: the upload
// that triggered it has already succeeded.
func (a *API) pruneDeployments(site string) {
	ids, err := a.Store.PruneDeployments(site, a.KeepDeployments)
	if err != nil {
		log.Printf("pruning old deployments of %s: %v", site, err)
	}
	for _, id := range ids {
		if err := a.Storage.RemoveDeployment(site, id); err != nil {
			log.Printf("removing files of pruned deployment %s: %v", id, err)
		}
	}
	if len(ids) > 0 {
		log.Printf("Pruned %d old deployment(s) of %s, keeping the newest %d and the live one", len(ids), site, a.KeepDeployments)
	}
}

// PreviewDeployment handles GET /p/{name}/{id}/{path...}: it serves any ready
// deployment of a site, live or not, so it can be checked before going live.
func (a *API) PreviewDeployment(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !services.ValidSiteName(name) {
		http.NotFound(w, r)
		return
	}
	// The id comes from the URL, so it must match a real deployment in the
	// database before it is used as part of a folder path.
	d, err := a.Store.GetDeployment(name, r.PathValue("id"))
	if errors.Is(err, services.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		serverError(w, err)
		return
	}
	if d.Status != models.StatusReady {
		http.NotFound(w, r)
		return
	}
	// Keep preview URLs out of search engines.
	w.Header().Set("X-Robots-Tag", "noindex")
	serveFromDir(w, r, a.Storage.DeploymentDir(name, d.ID), r.PathValue("path"), d.ID)
}

// lookupSite reads {name} from the URL and loads the site, writing a 404 or
// 500 response itself when it can't. ok is false when a response was written.
func (a *API) lookupSite(w http.ResponseWriter, r *http.Request) (site *models.Site, ok bool) {
	name := r.PathValue("name")
	if !services.ValidSiteName(name) {
		writeError(w, http.StatusNotFound, "site not found")
		return nil, false
	}
	site, err := a.Store.GetSite(name)
	if errors.Is(err, services.ErrNotFound) {
		writeError(w, http.StatusNotFound, "site not found")
		return nil, false
	}
	if err != nil {
		serverError(w, err)
		return nil, false
	}
	return site, true
}
