package services

import (
	"archive/zip"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// zipEntry describes one file to put in a test zip.
type zipEntry struct {
	name    string
	body    string
	symlink bool
}

// makeZip builds a zip file on disk from the given entries and returns its path.
// Building malicious zips in code means no fixture files are needed.
func makeZip(t *testing.T, entries []zipEntry) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "bundle.zip")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		if e.symlink {
			h.SetMode(os.ModeSymlink | 0o777)
		}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return p
}

func assertExists(t *testing.T, p string) {
	t.Helper()
	if _, err := os.Stat(p); err != nil {
		t.Errorf("expected %s to exist: %v", p, err)
	}
}

func assertMissing(t *testing.T, p string) {
	t.Helper()
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Errorf("expected %s not to exist", p)
	}
}

// assertNothingWritten checks a rejected upload left no final or temp folder behind.
func assertNothingWritten(t *testing.T, root, site, id string) {
	t.Helper()
	assertMissing(t, filepath.Join(root, site, id))
	assertMissing(t, filepath.Join(root, site, ".tmp-"+id))
}

func TestExtractSimpleExample(t *testing.T) {
	s := NewStorage(t.TempDir())
	res, err := s.Extract("../examples/simple-bundle.zip", "simple", "d1")
	if err != nil {
		t.Fatalf("extract failed: %v", err)
	}
	dir := s.DeploymentDir("simple", "d1")
	for _, f := range []string{"index.html", "index.js", "style.css", "bigcommerce.png"} {
		assertExists(t, filepath.Join(dir, f))
	}
	assertMissing(t, filepath.Join(dir, "simple-bundle")) // wrapper folder stripped
	assertMissing(t, filepath.Join(dir, "__MACOSX"))      // macOS junk skipped
	if res.FileCount != 4 {
		t.Errorf("FileCount = %d, want 4", res.FileCount)
	}
	if res.SizeBytes <= 0 {
		t.Errorf("SizeBytes = %d, want > 0", res.SizeBytes)
	}
	assertMissing(t, filepath.Join(s.Root, "simple", ".tmp-d1")) // temp folder renamed away
}

func TestExtractComplexExample(t *testing.T) {
	s := NewStorage(t.TempDir())
	res, err := s.Extract("../examples/complex-bundle.zip", "complex", "d1")
	if err != nil {
		t.Fatalf("extract failed: %v", err)
	}
	dir := s.DeploymentDir("complex", "d1")
	for _, f := range []string{"index.html", "about.html", "contact.html", "gallery.html", "style.css", "images/sample1.jpg"} {
		assertExists(t, filepath.Join(dir, filepath.FromSlash(f)))
	}
	if res.FileCount != 9 {
		t.Errorf("FileCount = %d, want 9", res.FileCount)
	}
}

func TestExtractWithoutWrapperFolder(t *testing.T) {
	s := NewStorage(t.TempDir())
	p := makeZip(t, []zipEntry{
		{name: "index.html", body: "<h1>hi</h1>"},
		{name: "css/style.css", body: "body{}"},
	})
	if _, err := s.Extract(p, "site", "d1"); err != nil {
		t.Fatalf("extract failed: %v", err)
	}
	dir := s.DeploymentDir("site", "d1")
	assertExists(t, filepath.Join(dir, "index.html"))
	assertExists(t, filepath.Join(dir, "css", "style.css")) // "css" kept: not a wrapper
}

func TestExtractRejectsBadBundles(t *testing.T) {
	cases := []struct {
		name    string
		entries []zipEntry
	}{
		{"zip slip with ..", []zipEntry{
			{name: "index.html", body: "ok"},
			{name: "../evil.txt", body: "pwned"},
		}},
		{"zip slip nested", []zipEntry{
			{name: "index.html", body: "ok"},
			{name: "assets/../../evil.txt", body: "pwned"},
		}},
		{"absolute path", []zipEntry{
			{name: "index.html", body: "ok"},
			{name: "/tmp/evil.txt", body: "pwned"},
		}},
		{"symlink", []zipEntry{
			{name: "index.html", body: "ok"},
			{name: "link", body: "/etc/passwd", symlink: true},
		}},
		{"no index.html", []zipEntry{
			{name: "about.html", body: "ok"},
		}},
		{"index.html only in a subfolder of several", []zipEntry{
			{name: "a/index.html", body: "ok"},
			{name: "b/other.html", body: "ok"},
		}},
		{"empty zip", []zipEntry{}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			s := NewStorage(root)
			_, err := s.Extract(makeZip(t, tc.entries), "site", "d1")
			if !errors.Is(err, ErrInvalidBundle) {
				t.Fatalf("err = %v, want ErrInvalidBundle", err)
			}
			assertNothingWritten(t, root, "site", "d1")
			assertMissing(t, filepath.Join(root, "evil.txt"))
			assertMissing(t, filepath.Join(filepath.Dir(root), "evil.txt"))
		})
	}
}

func TestExtractRejectsNonZip(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(t.TempDir(), "not.zip")
	if err := os.WriteFile(p, []byte("hello, not a zip"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := NewStorage(root).Extract(p, "site", "d1")
	if !errors.Is(err, ErrInvalidBundle) {
		t.Fatalf("err = %v, want ErrInvalidBundle", err)
	}
}

func TestExtractEnforcesFileLimit(t *testing.T) {
	root := t.TempDir()
	s := NewStorage(root)
	s.MaxFiles = 2
	p := makeZip(t, []zipEntry{
		{name: "index.html", body: "1"},
		{name: "a.css", body: "2"},
		{name: "b.js", body: "3"},
	})
	if _, err := s.Extract(p, "site", "d1"); !errors.Is(err, ErrInvalidBundle) {
		t.Fatalf("err = %v, want ErrInvalidBundle", err)
	}
	assertNothingWritten(t, root, "site", "d1")
}

func TestExtractEnforcesSizeLimit(t *testing.T) {
	root := t.TempDir()
	s := NewStorage(root)
	s.MaxBytes = 10
	p := makeZip(t, []zipEntry{
		{name: "index.html", body: "this body is longer than ten bytes"},
	})
	if _, err := s.Extract(p, "site", "d1"); !errors.Is(err, ErrInvalidBundle) {
		t.Fatalf("err = %v, want ErrInvalidBundle", err)
	}
	assertNothingWritten(t, root, "site", "d1")
}

func TestExtractRejectsDuplicateEntries(t *testing.T) {
	root := t.TempDir()
	p := makeZip(t, []zipEntry{
		{name: "index.html", body: "first"},
		{name: "index.html", body: "second"},
	})
	if _, err := NewStorage(root).Extract(p, "site", "d1"); !errors.Is(err, ErrInvalidBundle) {
		t.Fatalf("err = %v, want ErrInvalidBundle", err)
	}
	assertNothingWritten(t, root, "site", "d1")
}

func TestRemoveDeployment(t *testing.T) {
	s := NewStorage(t.TempDir())
	if _, err := s.Extract("../examples/simple-bundle.zip", "demo", "d1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Extract("../examples/simple-bundle.zip", "demo", "d2"); err != nil {
		t.Fatal(err)
	}

	if err := s.RemoveDeployment("demo", "d1"); err != nil {
		t.Fatal(err)
	}
	assertMissing(t, s.DeploymentDir("demo", "d1"))
	assertExists(t, filepath.Join(s.DeploymentDir("demo", "d2"), "index.html")) // untouched

	// Removing something already gone (or never written, like a failed upload) is fine.
	if err := s.RemoveDeployment("demo", "d1"); err != nil {
		t.Errorf("removing a missing deployment: %v", err)
	}
}
