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
