package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework"
)

// framework.App mounts the entity API at the cleaned prefix, so the
// guards that scope themselves to it must clean it the same way; one
// left on /v1//api while the API answers at /v1/api fails open.
var uncleanAPIPrefixes = []string{"v1//api", "./v1/api", "v1/api/.", "v1/x/../api", "/v1/api/"}

func TestAPIScopesCleanThePrefix(t *testing.T) {
	for _, prefix := range uncleanAPIPrefixes {
		if got := driveAPIScopes(t, prefix, "POST", "/v1/api/customers", []string{"customers:read"}); got != http.StatusForbidden {
			t.Errorf("RequireAPIScopes(%q): a read-only token wrote to /v1/api/customers (status %d)", prefix, got)
		}
	}
}

func TestBFFGuardCleansTheAPIPrefix(t *testing.T) {
	for _, prefix := range uncleanAPIPrefixes {
		mgr := New(AuthConfig{DevMode: true, UserStore: newMemoryUserStore()})
		app := framework.NewApp(framework.WithAPIPrefix(prefix), WithBFFPosture(mgr, BFFPostureConfig{AllowedOrigins: []string{"https://app.example.com"}}))
		app.Router().Get("/v1/api/check", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		req := httptest.NewRequest(http.MethodGet, "/v1/api/check", nil)
		req.Header.Set("Origin", "https://evil.example")
		rec := httptest.NewRecorder()
		app.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("api prefix %q: a foreign Origin reached /v1/api/check (status %d)", prefix, rec.Code)
		}
	}
}
