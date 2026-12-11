package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"static-site-hosting/services"
)

// These tests start the real server with run(), on a random port, and talk to
// it over real TCP connections, the same way curl and a browser do.

const simpleZip = "../examples/simple-bundle.zip"

// testConfig is the production config pointed at temp folders and a random port.
func testConfig(t *testing.T) config {
	dir := t.TempDir()
	cfg := defaultConfig()
	cfg.Addr = "127.0.0.1:0" // port 0: the OS picks a free port
	cfg.DBPath = filepath.Join(dir, "db", "app.db")
	cfg.DataDir = filepath.Join(dir, "data")
	cfg.APIKey = testAPIKey
	return cfg
}

const testAPIKey = "test-api-key"

// authed sends a request carrying the API key, like an authorized client.
func authed(method, url, contentType string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+testAPIKey)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	return http.DefaultClient.Do(req)
}

type runningServer struct {
	URL    string
	cancel context.CancelFunc
	done   chan error
}

// start runs the server in the background and waits until it is listening.
func start(t *testing.T, cfg config) *runningServer {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	addr := make(chan string, 1)
	s := &runningServer{cancel: cancel, done: make(chan error, 1)}
	go func() { s.done <- run(ctx, cfg, func(a string) { addr <- a }) }()

	select {
	case a := <-addr:
		s.URL = "http://" + a
	case err := <-s.done:
		t.Fatalf("server failed to start: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("server did not start within 10s")
	}
	t.Cleanup(func() { cancel() })
	return s
}

// stop triggers a graceful shutdown (like Ctrl+C) and waits for run to return.
func (s *runningServer) stop(t *testing.T) {
	t.Helper()
	s.cancel()
	select {
	case err := <-s.done:
		if err != nil {
			t.Fatalf("run returned an error on shutdown: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("server did not shut down within 10s")
	}
}

// multipartZip builds a `curl -F file=@...` style body from a file.
func multipartZip(t *testing.T, path string) (body []byte, contentType string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", "bundle.zip")
	if err != nil {
		t.Fatal(err)
	}
	fw.Write(data)
	mw.Close()
	return buf.Bytes(), mw.FormDataContentType()
}

func mustStatus(t *testing.T, resp *http.Response, err error, want int) string {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != want {
		t.Fatalf("status = %d, want %d; body: %s", resp.StatusCode, want, body)
	}
	return string(body)
}

// TestServerSurvivesRestart deploys a site over the network, stops the server,
// starts a new one on the same database and data folder, and checks the site
// is still served.
func TestServerSurvivesRestart(t *testing.T) {
	cfg := testConfig(t)

	s := start(t, cfg)
	resp, err := authed(http.MethodPost, s.URL+"/sites", "application/json", strings.NewReader(`{"name":"demo"}`))
	mustStatus(t, resp, err, http.StatusCreated)
	body, ct := multipartZip(t, simpleZip)
	resp, err = authed(http.MethodPost, s.URL+"/sites/demo/deployments", ct, bytes.NewReader(body))
	mustStatus(t, resp, err, http.StatusCreated)
	resp, err = http.Get(s.URL + "/s/demo/")
	if page := mustStatus(t, resp, err, http.StatusOK); !strings.Contains(page, "Hello, World!") {
		t.Fatal("site not served before restart")
	}
	s.stop(t)

	// Restart: a fresh server process with the same storage.
	s = start(t, cfg)
	resp, err = http.Get(s.URL + "/s/demo/")
	if page := mustStatus(t, resp, err, http.StatusOK); !strings.Contains(page, "Hello, World!") {
		t.Fatal("site not served after restart")
	}
	s.stop(t)
}

// TestGracefulShutdownFinishesUploads starts an upload, triggers shutdown
// halfway through it, and checks the upload still completes while new
// connections are refused.
func TestGracefulShutdownFinishesUploads(t *testing.T) {
	cfg := testConfig(t)
	s := start(t, cfg)
	resp, err := authed(http.MethodPost, s.URL+"/sites", "application/json", strings.NewReader(`{"name":"demo"}`))
	mustStatus(t, resp, err, http.StatusCreated)

	// Send the upload body through a pipe so we control when it finishes.
	body, ct := multipartZip(t, simpleZip)
	pr, pw := io.Pipe()
	type result struct {
		resp *http.Response
		err  error
	}
	uploaded := make(chan result, 1)
	go func() {
		resp, err := authed(http.MethodPost, s.URL+"/sites/demo/deployments", ct, pr)
		uploaded <- result{resp, err}
	}()

	half := len(body) / 2
	if _, err := pw.Write(body[:half]); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond) // let the server start handling the upload

	s.cancel() // like pressing Ctrl+C, mid-upload
	time.Sleep(200 * time.Millisecond)

	select {
	case err := <-s.done:
		t.Fatalf("server stopped before the in-flight upload finished (err=%v)", err)
	default:
	}
	if _, err := http.Get(s.URL + "/sites/demo"); err == nil {
		t.Error("server accepted a new connection while shutting down")
	}

	// Finish sending the upload: it must succeed.
	if _, err := pw.Write(body[half:]); err != nil {
		t.Fatal(err)
	}
	pw.Close()
	r := <-uploaded
	mustStatus(t, r.resp, r.err, http.StatusCreated)

	select {
	case err := <-s.done:
		if err != nil {
			t.Fatalf("run returned an error: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("server did not stop after the upload finished")
	}
}

// TestSlowClientIsDisconnected sends half a request and then stalls, like a
// Slowloris attack. The server must close the connection after
// ReadHeaderTimeout instead of holding it open.
func TestSlowClientIsDisconnected(t *testing.T) {
	cfg := testConfig(t)
	cfg.ReadHeaderTimeout = 200 * time.Millisecond
	s := start(t, cfg)

	conn, err := net.Dial("tcp", strings.TrimPrefix(s.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// Headers never finish: there is no blank line ending them.
	if _, err := conn.Write([]byte("GET /sites/demo HTTP/1.1\r\nHost: localhost\r\n")); err != nil {
		t.Fatal(err)
	}

	// Wait up to 5s for the server to hang up.
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	started := time.Now()
	_, err = io.ReadAll(conn)
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		t.Fatal("server kept the stalled connection open")
	}
	if waited := time.Since(started); waited > 2*time.Second {
		t.Errorf("server took %v to close the connection, want about 200ms", waited)
	}
	s.stop(t)
}

func TestBadAddressFailsFast(t *testing.T) {
	cfg := testConfig(t)
	cfg.Addr = "not-an-address"
	if err := run(context.Background(), cfg, nil); err == nil {
		t.Fatal("run started with an invalid address")
	}
}

// TestStartupRecoversInterruptedUploads fakes the state a crash mid-upload
// leaves behind (a deployment stuck at "uploading" and a half-written temp
// folder), starts the server, and checks both are cleaned up.
func TestStartupRecoversInterruptedUploads(t *testing.T) {
	cfg := testConfig(t)

	// Leftovers from the "crash".
	db, err := services.OpenDB(cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	store, err := services.NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateSite("demo", "", ""); err != nil {
		t.Fatal(err)
	}
	id := services.NewDeploymentID()
	if _, err := store.CreateDeployment("demo", id); err != nil { // status: uploading
		t.Fatal(err)
	}
	db.Close()
	tmpDir := filepath.Join(cfg.DataDir, "demo", ".tmp-"+id)
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "index.html"), []byte("half"), 0o644); err != nil {
		t.Fatal(err)
	}

	s := start(t, cfg)
	defer s.stop(t)

	if _, err := os.Stat(tmpDir); !os.IsNotExist(err) {
		t.Error("temp folder from the interrupted upload is still on disk")
	}
	resp, err := authed(http.MethodGet, s.URL+"/sites/demo/deployments", "", nil)
	history := mustStatus(t, resp, err, http.StatusOK)
	if !strings.Contains(history, `"status":"failed"`) || strings.Contains(history, `"status":"uploading"`) {
		t.Errorf("interrupted deployment not marked failed: %s", history)
	}
}

func TestRunRequiresAPIKey(t *testing.T) {
	cfg := testConfig(t)
	cfg.APIKey = ""
	if err := run(context.Background(), cfg, nil); err == nil {
		t.Fatal("run started without an API key")
	}
}

// TestManagementNeedsKeyOverTheNetwork checks the key is enforced on the real
// server, while sites stay public.
func TestManagementNeedsKeyOverTheNetwork(t *testing.T) {
	s := start(t, testConfig(t))
	defer s.stop(t)

	resp, err := http.Post(s.URL+"/sites", "application/json", strings.NewReader(`{"name":"demo"}`))
	mustStatus(t, resp, err, http.StatusUnauthorized)

	resp, err = authed(http.MethodPost, s.URL+"/sites", "application/json", strings.NewReader(`{"name":"demo"}`))
	mustStatus(t, resp, err, http.StatusCreated)

	body, ct := multipartZip(t, simpleZip)
	resp, err = authed(http.MethodPost, s.URL+"/sites/demo/deployments", ct, bytes.NewReader(body))
	mustStatus(t, resp, err, http.StatusCreated)

	resp, err = http.Get(s.URL + "/s/demo/") // a visitor: no key
	mustStatus(t, resp, err, http.StatusOK)
}

func TestGeneratedAPIKeysAreLongAndUnique(t *testing.T) {
	a, b := generateAPIKey(), generateAPIKey()
	if len(a) != 64 {
		t.Errorf("key length = %d, want 64 hex characters", len(a))
	}
	if a == b {
		t.Error("two generated keys are identical")
	}
}
