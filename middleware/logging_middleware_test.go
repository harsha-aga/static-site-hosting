package middleware

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
)

// captureLog sends log output to a buffer for the rest of the test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &buf
}

func serve(h http.Handler, method, path string) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(method, path, nil))
	return rr
}

func TestLoggingMiddleware(t *testing.T) {
	buf := captureLog(t)

	called := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	})

	serve(LoggingMiddleware(next), "GET", "/test-path")

	if !called {
		t.Error("Expected next handler to be called")
	}

	logged := buf.String()
	if !strings.Contains(logged, "GET /test-path") {
		t.Errorf("Expected log to contain 'GET /test-path', got %q", logged)
	}
}

func TestLoggingMiddlewareRecordsStatusSizeAndID(t *testing.T) {
	cases := []struct {
		name    string
		handler http.HandlerFunc
		status  string
		bytes   string
	}{
		{"explicit status", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte("missing"))
		}, " 404 ", " 7B "},
		{"body without WriteHeader is 200", func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte("hello"))
		}, " 200 ", " 5B "},
		{"nothing written is 200", func(w http.ResponseWriter, r *http.Request) {}, " 200 ", " 0B "},
		{"only the first status counts", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusConflict)
			w.WriteHeader(http.StatusInternalServerError) // ignored by net/http too
		}, " 409 ", " 0B "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			buf := captureLog(t)
			rr := serve(LoggingMiddleware(tc.handler), "POST", "/sites")
			line := buf.String()

			if !strings.Contains(line, "POST /sites"+tc.status) {
				t.Errorf("log %q missing status%s", line, tc.status)
			}
			if !strings.Contains(line, tc.bytes) {
				t.Errorf("log %q missing size%s", line, tc.bytes)
			}

			id := rr.Header().Get("X-Request-ID")
			if !regexp.MustCompile(`^[0-9a-f]{8}$`).MatchString(id) {
				t.Fatalf("X-Request-ID = %q, want 8 hex characters", id)
			}
			if !strings.Contains(line, "id="+id) {
				t.Errorf("log %q does not contain the request id %s", line, id)
			}
		})
	}
}

func TestRequestIDsDiffer(t *testing.T) {
	captureLog(t)
	h := LoggingMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		id := serve(h, "GET", "/").Header().Get("X-Request-ID")
		if seen[id] {
			t.Fatalf("request id %s repeated", id)
		}
		seen[id] = true
	}
}

func TestLoggingMiddlewareKeepsResponseController(t *testing.T) {
	captureLog(t)
	h := LoggingMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Flushing must still reach the real writer through the wrapper.
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("Flush through the wrapper failed: %v", err)
		}
	}))
	serve(h, "GET", "/")
}
