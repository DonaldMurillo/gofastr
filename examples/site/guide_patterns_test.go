package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The browser's pattern attribute is advice: each endpoint refuses the
// same values on its own.
func TestGuidePatternsHoldOnTheServer(t *testing.T) {
	const (
		workspace = "/__site/textfield/workspace"
		subdomain = "/__site/inputgroup/subdomain"
	)
	app := newTestApp(t)
	for _, tc := range []struct {
		name string
		path string
		body string
		want int
	}{
		{"slug and domain", workspace, `{"workspace_slug":"acme-ops","custom_domain":"app.example.com"}`, http.StatusNoContent},
		{"slug with digits and symbols", workspace, `{"workspace_slug":"12!@#","custom_domain":"app.example.com"}`, http.StatusBadRequest},
		{"slug that ends in a hyphen", workspace, `{"workspace_slug":"acme-","custom_domain":"app.example.com"}`, http.StatusBadRequest},
		{"domain with spaces", workspace, `{"workspace_slug":"acme-ops","custom_domain":"a domain.com sadf"}`, http.StatusBadRequest},
		{"domain with one label", workspace, `{"workspace_slug":"acme-ops","custom_domain":"localhost"}`, http.StatusBadRequest},
		{"domain with a newline", workspace, `{"workspace_slug":"acme-ops","custom_domain":"app.example.com\n"}`, http.StatusBadRequest},
		{"subdomain", subdomain, `{"subdomain":"acme-2"}`, http.StatusOK},
		{"subdomain with symbols", subdomain, `{"subdomain":"acme qe.#$%@"}`, http.StatusBadRequest},
		{"subdomain with a dot", subdomain, `{"subdomain":"a.b"}`, http.StatusBadRequest},
	} {
		req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		req.Host = "localhost:8083"
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		app.Router().ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: got %d, want %d: %s", tc.name, rec.Code, tc.want, rec.Body)
		}
	}
}
