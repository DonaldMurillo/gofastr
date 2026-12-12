package uihost

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/router"
)

// The 405 page echoes the request path. The bare error document strips a
// path's invisible characters before it shows it (bare-error-page-escapes);
// this layout-wrapped twin let a bidi override reorder the path it shows.
func TestMethodPagePathStripsInvisibles(t *testing.T) {
	a := app.NewApp("error-page-405")
	a.RegisterScreen(app.NewScreen("/", &testHomeComp{}).WithTitle("Home"), nil)
	a.RegisterScreen(app.NewScreen("/docs/{slug}", &plainComp{}).WithTitle("Doc"), nil)
	ds := New(a)
	r := router.New()
	ds.Mount(r)
	r.Get("/gonly/{id}", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))

	for _, tc := range []struct{ name, path string }{
		{"a screen path", "/docs/a%E2%80%AEb"},           // right-to-left override
		{"another method's route", "/gonly/a%E2%80%ACb"}, // right-to-left embedding
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, tc.path, nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s: POST %s = %d, want 405", tc.name, tc.path, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "ab") {
			t.Fatalf("%s: the 405 page does not echo the path: %q", tc.name, truncate(rec.Body.String(), 400))
		}
		for _, bad := range []rune{'\u202e', '\u202c'} {
			if strings.ContainsRune(rec.Body.String(), bad) {
				t.Errorf("SECURITY: [uihost] 405 page for %s carries U+%04X from the request path — the 404 document strips it, the 405 page lets a bidi override reorder the path it shows", tc.path, bad)
			}
		}
	}
}
