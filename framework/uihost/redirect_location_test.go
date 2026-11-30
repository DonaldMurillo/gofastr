package uihost

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
)

func TestDeclarativeRedirectEscapesLocationOnTheWire(t *testing.T) {
	a := app.NewApp("redirects")
	a.RedirectPattern("/legacy/{slug}", "/posts/{slug}")
	a.Redirect("/old", "/posts/a%2Fb?view=long form#part one")
	server := httptest.NewServer(New(a))
	t.Cleanup(server.Close)

	for _, nav := range []struct {
		name, header string
		status       int
	}{
		{"document", "Location", http.StatusPermanentRedirect},
		{"partial", "X-Gofastr-Location", http.StatusOK},
	} {
		t.Run(nav.name, func(t *testing.T) {
			for _, tc := range []struct{ path, want string }{
				{"/legacy/a%20b", "/posts/a%20b"},
				{"/legacy/a%20b%2Fx%25y", "/posts/a%20b%2Fx%25y"},
				{"/old?ref=a%20b", "/posts/a%2Fb?view=long%20form&ref=a%20b#part%20one"},
				{"/legacy/plain", "/posts/plain"},
			} {
				req, err := http.NewRequest(http.MethodGet, server.URL+tc.path, nil)
				if err != nil {
					t.Fatal(err)
				}
				if nav.status == http.StatusOK {
					req.Header.Set("X-Gofastr-Navigate", "1")
				}
				resp, err := server.Client().Transport.RoundTrip(req)
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
				got := resp.Header.Get(nav.header)
				if resp.StatusCode != nav.status || got != tc.want {
					t.Errorf("GET %s: got %d %s: %s; want %d %s: %s", tc.path, resp.StatusCode, nav.header, got, nav.status, nav.header, tc.want)
				} else {
					t.Logf("GET %s: %d %s: %s", tc.path, resp.StatusCode, nav.header, got)
				}
			}
		})
	}
}
