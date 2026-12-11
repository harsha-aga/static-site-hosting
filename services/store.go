package services

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"regexp"
	"time"

	"static-site-hosting/models"
)

var (
	ErrNotFound      = errors.New("not found")
	ErrAlreadyExists = errors.New("already exists")
	// ErrDeploymentLive: the live deployment can't be deleted; activate another first.
	ErrDeploymentLive = errors.New("deployment is live")
	// ErrDeploymentInProgress: a deployment still uploading can't be deleted.
	ErrDeploymentInProgress = errors.New("deployment is still uploading")
)

var siteNameRe = regexp.MustCompile(`^[a-z0-9-]{1,63}$`)

// ValidSiteName allows only lowercase letters, digits and hyphens,
// so a site name can never contain "/" or ".." and escape its folder on disk.
func ValidSiteName(name string) bool {
	return siteNameRe.MatchString(name)
}

// NewDeploymentID returns an id like "20261210T150405-a1b2c3d4":
// sortable by time, with a random suffix so two uploads in the same second don't clash.
func NewDeploymentID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return time.Now().UTC().Format("20060102T150405") + "-" + hex.EncodeToString(b)
}

// Store owns all database access. HTTP handlers call its methods and never write SQL.
type Store struct {
	db *sql.DB
}

// NewStore wraps an open database and creates the tables if they don't exist yet.
func NewStore(db *sql.DB) (*Store, error) {
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) migrate() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS sites (
	name TEXT PRIMARY KEY,
	active_deployment_id TEXT,
	created_at DATETIME NOT NULL
);
CREATE TABLE IF NOT EXISTS deployments (
	id TEXT PRIMARY KEY,
	site_name TEXT NOT NULL REFERENCES sites(name),
	status TEXT NOT NULL,
	file_count INTEGER NOT NULL DEFAULT 0,
	size_bytes INTEGER NOT NULL DEFAULT 0,
	created_at DATETIME NOT NULL
);`)
	return err
}

// CreateSite inserts a new site. It returns ErrAlreadyExists if the name is taken.
// ON CONFLICT DO NOTHING makes the duplicate check and the insert one atomic step.
func (s *Store) CreateSite(name string) (*models.Site, error) {
	site := &models.Site{Name: name, CreatedAt: time.Now().UTC()}
	res, err := s.db.Exec(
		`INSERT INTO sites (name, created_at) VALUES (?, ?) ON CONFLICT(name) DO NOTHING`,
		site.Name, site.CreatedAt)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrAlreadyExists
	}
	return site, nil
}

// GetSite returns a site by name, or ErrNotFound.
func (s *Store) GetSite(name string) (*models.Site, error) {
	var site models.Site
	err := s.db.QueryRow(
		`SELECT name, active_deployment_id, created_at FROM sites WHERE name = ?`, name,
	).Scan(&site.Name, &site.ActiveDeploymentID, &site.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &site, nil
}

// CreateDeployment records a new deployment in the "uploading" state.
func (s *Store) CreateDeployment(siteName, id string) (*models.Deployment, error) {
	d := &models.Deployment{
		ID:        id,
		SiteName:  siteName,
		Status:    models.StatusUploading,
		CreatedAt: time.Now().UTC(),
	}
	_, err := s.db.Exec(
		`INSERT INTO deployments (id, site_name, status, created_at) VALUES (?, ?, ?, ?)`,
		d.ID, d.SiteName, d.Status, d.CreatedAt)
	if err != nil {
		return nil, err
	}
	return d, nil
}

// MarkDeploymentReady sets a deployment to "ready" and records its size.
func (s *Store) MarkDeploymentReady(id string, fileCount int, sizeBytes int64) error {
	_, err := s.db.Exec(
		`UPDATE deployments SET status = ?, file_count = ?, size_bytes = ? WHERE id = ?`,
		models.StatusReady, fileCount, sizeBytes, id)
	return err
}

// PublishDeployment finishes an upload: it marks the deployment ready and, if
// activate is true, makes it the site's live deployment, in one transaction.
//
// Doing both at once matters when uploads overlap. A deployment that is
// "uploading" or live is never pruned, but one that is ready and not yet live
// can be. With two separate steps, another upload's prune could delete this
// deployment in the gap between them. In one transaction there is no gap.
// Returns ErrNotFound if the deployment isn't an "uploading" one of this site.
func (s *Store) PublishDeployment(siteName, id string, fileCount int, sizeBytes int64, activate bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() // no effect after a successful Commit

	res, err := tx.Exec(
		`UPDATE deployments SET status = ?, file_count = ?, size_bytes = ?
		 WHERE id = ? AND site_name = ? AND status = ?`,
		models.StatusReady, fileCount, sizeBytes, id, siteName, models.StatusUploading)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrNotFound
	}
	if activate {
		if _, err := tx.Exec(`UPDATE sites SET active_deployment_id = ? WHERE name = ?`, id, siteName); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// MarkDeploymentFailed sets a deployment to "failed".
func (s *Store) MarkDeploymentFailed(id string) error {
	_, err := s.db.Exec(
		`UPDATE deployments SET status = ? WHERE id = ?`,
		models.StatusFailed, id)
	return err
}

// FailInterruptedUploads marks every deployment still "uploading" as "failed"
// and returns how many it changed. Call it only at startup, before the server
// accepts requests: then no upload can really be in progress, so any
// "uploading" row was left behind by a crash or a kill mid-upload.
func (s *Store) FailInterruptedUploads() (int64, error) {
	res, err := s.db.Exec(
		`UPDATE deployments SET status = ? WHERE status = ?`,
		models.StatusFailed, models.StatusUploading)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// DeleteDeployment removes a deployment's row. It refuses the site's live
// deployment (ErrDeploymentLive) and one still uploading
// (ErrDeploymentInProgress), and returns ErrNotFound for an unknown id.
//
// The "not live" check and the delete are one SQL statement, so a concurrent
// rollback can't make the deployment live between the check and the delete.
// The caller removes the files afterwards (see Storage.RemoveDeployment).
func (s *Store) DeleteDeployment(siteName, id string) error {
	res, err := s.db.Exec(`
		DELETE FROM deployments
		WHERE id = ? AND site_name = ? AND status != ?
		AND id NOT IN (
			SELECT active_deployment_id FROM sites
			WHERE name = ? AND active_deployment_id IS NOT NULL
		)`, id, siteName, models.StatusUploading, siteName)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil
	}

	// Nothing was deleted: work out why, for a useful error.
	d, err := s.GetDeployment(siteName, id)
	if err != nil {
		return err // ErrNotFound for an unknown id or another site's id
	}
	if d.Status == models.StatusUploading {
		return ErrDeploymentInProgress
	}
	return ErrDeploymentLive
}

// PruneDeployments deletes a site's old deployments, keeping the newest keep
// deployments plus the live one (which may be older, after a rollback).
// Deployments still uploading are skipped. It returns the ids it deleted so the
// caller can remove their files. keep <= 0 keeps everything.
func (s *Store) PruneDeployments(siteName string, keep int) ([]string, error) {
	if keep <= 0 {
		return nil, nil
	}
	list, err := s.ListDeployments(siteName) // newest first
	if err != nil {
		return nil, err
	}
	var deleted []string
	for i, d := range list {
		if i < keep {
			continue
		}
		err := s.DeleteDeployment(siteName, d.ID)
		switch {
		case err == nil:
			deleted = append(deleted, d.ID)
		case errors.Is(err, ErrDeploymentLive),
			errors.Is(err, ErrDeploymentInProgress),
			errors.Is(err, ErrNotFound): // e.g. a concurrent prune got it first
			continue
		default:
			return deleted, err
		}
	}
	return deleted, nil
}

// GetDeployment returns one deployment of a site, or ErrNotFound.
func (s *Store) GetDeployment(siteName, id string) (*models.Deployment, error) {
	var d models.Deployment
	err := s.db.QueryRow(
		`SELECT id, site_name, status, file_count, size_bytes, created_at
		 FROM deployments WHERE site_name = ? AND id = ?`, siteName, id,
	).Scan(&d.ID, &d.SiteName, &d.Status, &d.FileCount, &d.SizeBytes, &d.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

// ListDeployments returns a site's deployments, newest first.
func (s *Store) ListDeployments(siteName string) ([]models.Deployment, error) {
	rows, err := s.db.Query(
		`SELECT id, site_name, status, file_count, size_bytes, created_at
		 FROM deployments WHERE site_name = ? ORDER BY created_at DESC, id DESC`, siteName)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	list := []models.Deployment{}
	for rows.Next() {
		var d models.Deployment
		if err := rows.Scan(&d.ID, &d.SiteName, &d.Status, &d.FileCount, &d.SizeBytes, &d.CreatedAt); err != nil {
			return nil, err
		}
		list = append(list, d)
	}
	return list, rows.Err()
}

// SetActiveDeployment makes a deployment live (used for deploys and rollbacks).
// It only succeeds if that deployment belongs to the site and is "ready";
// otherwise it returns ErrNotFound and nothing changes.
func (s *Store) SetActiveDeployment(siteName, id string) error {
	res, err := s.db.Exec(`
		UPDATE sites SET active_deployment_id = ?
		WHERE name = ? AND EXISTS (
			SELECT 1 FROM deployments WHERE id = ? AND site_name = ? AND status = ?
		)`, id, siteName, id, siteName, models.StatusReady)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
