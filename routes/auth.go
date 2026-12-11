package routes

import (
	"crypto/subtle"
	"net/http"
	"strings"
)

// requireAPIKey wraps a management handler so it only runs for requests that
// send the API key as "Authorization: Bearer <key>". Viewing sites (/s/, /p/)
// is never wrapped: visitors don't need a key, only people who deploy.
func (a *API) requireAPIKey(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.validAPIKey(r.Header.Get("Authorization")) {
			// Tells clients which kind of credential is expected (RFC 6750).
			w.Header().Set("WWW-Authenticate", `Bearer realm="static-site-hosting"`)
			writeError(w, http.StatusUnauthorized, "missing or invalid API key")
			return
		}
		next(w, r)
	}
}

// validAPIKey checks an Authorization header against the configured key.
func (a *API) validAPIKey(header string) bool {
	// Fail closed: with no key configured, nobody is let in.
	if a.APIKey == "" {
		return false
	}
	// "Bearer <key>". The scheme name is case-insensitive in HTTP.
	scheme, token, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return false
	}
	// A normal == stops at the first differing byte, so response timing would
	// leak how much of a guess was right. ConstantTimeCompare takes the same
	// time however much matches.
	return subtle.ConstantTimeCompare([]byte(token), []byte(a.APIKey)) == 1
}
