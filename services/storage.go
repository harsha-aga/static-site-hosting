package services

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// ErrInvalidBundle means the uploaded zip was rejected (unsafe, too big, or not a site).
// Handlers turn it into HTTP 400; any other error is a server problem (500).
var ErrInvalidBundle = errors.New("invalid bundle")

const (
	DefaultMaxFiles = 1000
	DefaultMaxBytes = 100 << 20 // 100 MB uncompressed
)

// Storage keeps each deployment's files on disk at {Root}/{site}/{deploymentID}/.
type Storage struct {
	Root     string
	MaxFiles int   // most files one bundle may contain
	MaxBytes int64 // most uncompressed bytes one bundle may contain
}

func NewStorage(root string) *Storage {
	return &Storage{Root: root, MaxFiles: DefaultMaxFiles, MaxBytes: DefaultMaxBytes}
}

// DeploymentDir is the folder a deployment's files are served from.
func (s *Storage) DeploymentDir(site, id string) string {
	return filepath.Join(s.Root, site, id)
}

// RemoveDeployment deletes a deployment's files. Removing a folder that
// doesn't exist (e.g. a failed upload never had one) is not an error.
func (s *Storage) RemoveDeployment(site, id string) error {
	return os.RemoveAll(s.DeploymentDir(site, id))
}

// RemoveTempDirs deletes leftover ".tmp-" folders from uploads that were
// interrupted mid-extraction, and returns how many it removed. Like
// Store.FailInterruptedUploads, call it only at startup.
func (s *Storage) RemoveTempDirs() (int, error) {
	sites, err := os.ReadDir(s.Root)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil // nothing uploaded yet
	}
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, site := range sites {
		if !site.IsDir() {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(s.Root, site.Name()))
		if err != nil {
			return removed, err
		}
		for _, e := range entries {
			if e.IsDir() && strings.HasPrefix(e.Name(), ".tmp-") {
				if err := os.RemoveAll(filepath.Join(s.Root, site.Name(), e.Name())); err != nil {
					return removed, err
				}
				removed++
			}
		}
	}
	return removed, nil
}

// ExtractResult describes what was written for a deployment.
type ExtractResult struct {
	FileCount int
	SizeBytes int64
}

// bundleFile pairs a zip entry with the relative path it will be written to.
type bundleFile struct {
	entry *zip.File
	rel   string // slash-separated, relative to the site root
}

// Extract unpacks the zip at zipPath into the deployment's folder.
//
// It is atomic: files are written to a hidden temp folder and only renamed
// into place once everything succeeded, so a half-extracted site never exists
// at the final path. On any error the temp folder is removed.
func (s *Storage) Extract(zipPath, site, id string) (ExtractResult, error) {
	var result ExtractResult

	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return result, fmt.Errorf("%w: not a valid zip file", ErrInvalidBundle)
	}
	defer zr.Close()

	files, err := s.plan(zr.File)
	if err != nil {
		return result, err
	}

	siteDir := filepath.Join(s.Root, site)
	finalDir := s.DeploymentDir(site, id)
	tmpDir := filepath.Join(siteDir, ".tmp-"+id)

	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return result, err
	}
	ok := false
	defer func() {
		if !ok {
			os.RemoveAll(tmpDir)
		}
	}()

	remaining := s.MaxBytes
	for _, f := range files {
		n, err := writeEntry(f, tmpDir, remaining)
		if err != nil {
			return result, err
		}
		remaining -= n
		result.SizeBytes += n
		result.FileCount++
	}

	// The switch: one rename makes the whole deployment appear at once.
	if err := os.Rename(tmpDir, finalDir); err != nil {
		return result, err
	}
	ok = true
	return result, nil
}

// plan validates every entry and decides where each file goes, before anything
// is written to disk. Rejecting up front means a bad zip writes nothing.
func (s *Storage) plan(entries []*zip.File) ([]bundleFile, error) {
	var files []bundleFile

	for _, e := range entries {
		// Zips made on Windows may use backslashes.
		name := strings.ReplaceAll(e.Name, `\`, "/")

		if e.FileInfo().IsDir() || strings.HasSuffix(name, "/") {
			continue // folders are created as needed when writing files
		}
		if isJunk(name) {
			continue
		}
		if e.Mode()&os.ModeSymlink != 0 {
			// A symlink could point anywhere on the server, e.g. /etc/passwd.
			return nil, fmt.Errorf("%w: symlinks are not allowed (%s)", ErrInvalidBundle, e.Name)
		}

		clean := path.Clean(name)
		// filepath.IsLocal rejects absolute paths, "..", and empty names:
		// the "zip slip" attack, where "../../x" escapes the target folder.
		if !filepath.IsLocal(filepath.FromSlash(clean)) {
			return nil, fmt.Errorf("%w: unsafe path %q", ErrInvalidBundle, e.Name)
		}

		files = append(files, bundleFile{entry: e, rel: clean})
		if len(files) > s.MaxFiles {
			return nil, fmt.Errorf("%w: more than %d files", ErrInvalidBundle, s.MaxFiles)
		}
	}

	files = stripWrapperDir(files)

	hasIndex := false
	for _, f := range files {
		if f.rel == "index.html" {
			hasIndex = true
			break
		}
	}
	if !hasIndex {
		return nil, fmt.Errorf("%w: no index.html at the site root", ErrInvalidBundle)
	}
	return files, nil
}

// isJunk reports files that macOS and Windows add to zips and no site needs.
func isJunk(name string) bool {
	if name == "__MACOSX" || strings.HasPrefix(name, "__MACOSX/") {
		return true
	}
	base := path.Base(name)
	return strings.HasPrefix(base, "._") || base == ".DS_Store" || base == "Thumbs.db"
}

// stripWrapperDir handles zips made by compressing a folder: every file sits
// under one top-level folder (e.g. "simple-bundle/index.html"). If all files
// share that first folder, it is removed so index.html lands at the root.
func stripWrapperDir(files []bundleFile) []bundleFile {
	if len(files) == 0 {
		return files
	}
	prefix := ""
	for _, f := range files {
		first, _, found := strings.Cut(f.rel, "/")
		if !found {
			return files // a file already sits at the root: nothing to strip
		}
		if prefix == "" {
			prefix = first
		} else if first != prefix {
			return files // more than one top-level folder: leave as is
		}
	}
	for i := range files {
		files[i].rel = strings.TrimPrefix(files[i].rel, prefix+"/")
	}
	return files
}

// writeEntry copies one zip entry to disk and returns the bytes written.
// It never writes more than budget bytes, so a "zip bomb" (a tiny zip that
// expands to gigabytes) is stopped while copying. The size the zip header
// claims is not trusted, because it can lie.
func writeEntry(f bundleFile, dir string, budget int64) (int64, error) {
	dest := filepath.Join(dir, filepath.FromSlash(f.rel))

	// Belt and braces: even after the IsLocal check, confirm the final path
	// is still inside the deployment folder.
	if !strings.HasPrefix(dest, dir+string(os.PathSeparator)) {
		return 0, fmt.Errorf("%w: unsafe path %q", ErrInvalidBundle, f.entry.Name)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return 0, err
	}

	src, err := f.entry.Open()
	if err != nil {
		return 0, fmt.Errorf("%w: cannot read %q", ErrInvalidBundle, f.entry.Name)
	}
	defer src.Close()

	// O_EXCL: two entries with the same path is a malformed zip; refuse it
	// rather than letting the second silently overwrite the first.
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return 0, fmt.Errorf("%w: duplicate file %q", ErrInvalidBundle, f.rel)
		}
		return 0, err
	}
	defer out.Close()

	// Read at most budget+1 bytes: getting the extra byte means the limit was exceeded.
	n, err := io.Copy(out, io.LimitReader(src, budget+1))
	if err != nil {
		return n, fmt.Errorf("%w: cannot extract %q", ErrInvalidBundle, f.entry.Name)
	}
	if n > budget {
		return n, fmt.Errorf("%w: bundle is larger than the size limit", ErrInvalidBundle)
	}
	return n, out.Close()
}
