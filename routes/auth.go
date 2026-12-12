package routes

import (
	"crypto/subtle"
	"net/http"
	"strings"
)

// requireAPIKey runs next only if the request sends "Authorization: Bearer <key>"; viewing sites needs no key.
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
	// Compare in constant time, so response timing can't reveal how much of a guess was right.
	return subtle.ConstantTimeCompare([]byte(token), []byte(a.APIKey)) == 1
}
