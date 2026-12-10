package middleware

import (
	"crypto/rand"
	"encoding/hex"
	"log"
	"net/http"
	"time"
)

// LoggingMiddleware logs one line per request after it finishes, e.g.
//
//	GET /s/demo/ 200 1.2ms 780B id=3f9a2c1d
//
// It also sends the id back in an X-Request-ID header, so a request a user
// reports (from their browser's network tab or curl -i) can be found in the logs.
func LoggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		id := newRequestID()
		w.Header().Set("X-Request-ID", id)

		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)

		log.Printf("%s %s %d %s %dB id=%s",
			r.Method, r.URL.Path, rec.Status(), time.Since(start).Round(time.Microsecond), rec.bytes, id)
	})
}

// statusRecorder wraps a ResponseWriter to remember the status code and how
// many body bytes were written, which the standard ResponseWriter doesn't expose.
type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.status == 0 { // only the first call counts, as in net/http
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK // writing a body without WriteHeader means 200
	}
	n, err := r.ResponseWriter.Write(b)
	r.bytes += int64(n)
	return n, err
}

// Status is the code sent to the client; 200 if the handler wrote nothing.
func (r *statusRecorder) Status() int {
	if r.status == 0 {
		return http.StatusOK
	}
	return r.status
}

// Unwrap lets http.ResponseController reach the underlying writer, so
// features like flushing and deadlines keep working through the wrapper.
func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

// newRequestID returns 8 random hex characters: short enough to read in a log,
// random enough not to repeat in practice.
func newRequestID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
