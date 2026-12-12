package routes

import (
	"errors"
	"log"
	"net/http"

	"static-site-hosting/models"
	"static-site-hosting/services"
)

// deploymentView is a deployment plus whether it's live and its preview URL.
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

// ActivateDeployment makes a ready deployment live (rollback or promote) by moving the site's pointer; no files are copied.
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

// DeleteDeployment removes a deployment; the live one can't be deleted (409).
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

	// Row first, then files: a failed removal only leaves an unused folder, never a "ready" row with no files.
	if err := a.Storage.RemoveDeployment(site.Name, id); err != nil {
		log.Printf("deployment %s deleted, but removing its files failed: %v", id, err)
	}
	w.WriteHeader(http.StatusNoContent)
}

// pruneDeployments deletes deployments beyond the retention limit; failures are logged, since the upload already succeeded.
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

// PreviewDeployment serves any ready deployment, live or not, at /p/{name}/{id}/.
func (a *API) PreviewDeployment(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !services.ValidSiteName(name) {
		http.NotFound(w, r)
		return
	}
	// Check the id exists in the database before using it in a folder path.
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

// lookupSite loads the site named in the URL, writing a 404 or 500 itself if it can't (then ok is false).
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
