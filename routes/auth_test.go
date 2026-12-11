package routes

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// request sends a request with exactly the given Authorization header ("" for none).
func request(h http.Handler, method, url, authorization string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, url, nil)
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

// managementRoutes are every endpoint that changes or reveals site data.
var managementRoutes = []struct{ method, url string }{
	{http.MethodPost, "/sites"},
	{http.MethodGet, "/sites/demo"},
	{http.MethodPatch, "/sites/demo"},
	{http.MethodPost, "/sites/demo/deployments"},
	{http.MethodGet, "/sites/demo/deployments"},
	{http.MethodPost, "/sites/demo/deployments/some-id/activate"},
	{http.MethodDelete, "/sites/demo/deployments/some-id"},
}

func TestManagementRoutesRequireAPIKey(t *testing.T) {
	h, _ := newTestServer(t)
	createSite(t, h, "demo")

	badHeaders := map[string]string{
		"no header":          "",
		"wrong key":          "Bearer not-the-key",
		"key without Bearer": testAPIKey,
		"wrong scheme":       "Basic " + testAPIKey,
		"empty bearer":       "Bearer ",
		"key with suffix":    "Bearer " + testAPIKey + "x",
	}
	for _, route := range managementRoutes {
		for name, header := range badHeaders {
			t.Run(route.method+" "+route.url+"/"+name, func(t *testing.T) {
				rr := request(h, route.method, route.url, header)
				if rr.Code != http.StatusUnauthorized {
					t.Fatalf("status = %d, want 401", rr.Code)
				}
				if rr.Header().Get("WWW-Authenticate") == "" {
					t.Error("401 response has no WWW-Authenticate header")
				}
			})
		}
	}
}

func TestCorrectAPIKeyIsAccepted(t *testing.T) {
	h, _ := newTestServer(t)
	createSite(t, h, "demo")
	for _, route := range managementRoutes {
		// The scheme name is case-insensitive in HTTP, so "bearer" works too.
		for _, scheme := range []string{"Bearer ", "bearer "} {
			rr := request(h, route.method, route.url, scheme+testAPIKey)
			if rr.Code == http.StatusUnauthorized {
				t.Errorf("%s %s rejected %q", route.method, route.url, scheme+"<key>")
			}
		}
	}
}

// TestRejectedRequestsChangeNothing makes sure a request without the key is
// stopped before the handler runs, not after it has done its work.
func TestRejectedRequestsChangeNothing(t *testing.T) {
	h, _ := newTestServer(t)
	createSite(t, h, "demo")
	deploy(t, h, "/sites/demo/deployments", simpleZip) // v1, live
	v2 := deploy(t, h, "/sites/demo/deployments?activate=false", complexZip)

	request(h, http.MethodPost, "/sites/demo/deployments/"+v2.ID+"/activate", "Bearer wrong")
	expectPage(t, h, "/s/demo/", "Hello, World!") // v1 still live

	request(h, http.MethodPost, "/sites", "")
	history := decode[[]deploymentView](t, do(h, http.MethodGet, "/sites/demo/deployments", ""))
	if len(history) != 2 {
		t.Errorf("history has %d deployments, want 2", len(history))
	}
}

func TestPublicRoutesNeedNoKey(t *testing.T) {
	h, _ := newTestServer(t)
	createSite(t, h, "demo")
	v := deploy(t, h, "/sites/demo/deployments", simpleZip)

	for _, url := range []string{"/s/demo/", "/s/demo/style.css", v.PreviewURL} {
		if rr := request(h, http.MethodGet, url, ""); rr.Code != http.StatusOK {
			t.Errorf("GET %s without a key: status = %d, want 200", url, rr.Code)
		}
	}
}

func TestEmptyConfiguredKeyRejectsEverything(t *testing.T) {
	h, api := newTestServer(t)
	api.APIKey = "" // misconfiguration must fail closed
	for _, header := range []string{"", "Bearer ", "Bearer anything"} {
		if rr := request(h, http.MethodPost, "/sites", header); rr.Code != http.StatusUnauthorized {
			t.Errorf("header %q: status = %d, want 401", header, rr.Code)
		}
	}
}

// TestValidAPIKey unit-tests the header check on its own, without HTTP.
func TestValidAPIKey(t *testing.T) {
	a := &API{APIKey: "secret"}
	cases := []struct {
		header string
		want   bool
	}{
		{"Bearer secret", true},
		{"bearer secret", true}, // scheme names are case-insensitive
		{"BEARER secret", true},

		{"", false},
		{"secret", false},         // no scheme
		{"Bearer", false},         // no key
		{"Bearer ", false},        // empty key
		{"Bearer secre", false},   // prefix of the key
		{"Bearer secretx", false}, // key plus extra
		{"Bearer Secret", false},  // keys are case-sensitive
		{"Bearer  secret", false}, // extra space becomes part of the key
		{"Basic secret", false},   // wrong scheme
	}
	for _, tc := range cases {
		if got := a.validAPIKey(tc.header); got != tc.want {
			t.Errorf("validAPIKey(%q) = %v, want %v", tc.header, got, tc.want)
		}
	}

	empty := &API{}
	for _, h := range []string{"", "Bearer ", "Bearer anything"} {
		if empty.validAPIKey(h) {
			t.Errorf("with no key configured, %q was accepted", h)
		}
	}
}
