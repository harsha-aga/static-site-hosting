package models

import "time"

// Deployment statuses
const (
	StatusUploading = "uploading"
	StatusReady     = "ready"
	StatusFailed    = "failed"
)

// Site is a hosted website. ActiveDeploymentID points at the deployment
// currently served live; it is nil until the site's first successful deploy.
// Title and Description are set by the user (empty if not given); they
// describe the site as a whole, so new uploads and rollbacks don't change them.
type Site struct {
	Name               string    `json:"name"`
	Title              string    `json:"title"`
	Description        string    `json:"description"`
	ActiveDeploymentID *string   `json:"active_deployment_id"`
	CreatedAt          time.Time `json:"created_at"`
}

// Deployment is one uploaded version of a site.
type Deployment struct {
	ID        string    `json:"id"`
	SiteName  string    `json:"site_name"`
	Status    string    `json:"status"`
	FileCount int       `json:"file_count"`
	SizeBytes int64     `json:"size_bytes"`
	CreatedAt time.Time `json:"created_at"`
}
