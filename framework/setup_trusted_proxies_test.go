package framework

import (
	"io"
	"net/http"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework/ratelimit"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
)

// trustReportingSetup is a setup runner whose wizard answers whether the
// request's X-Forwarded-Proto counts as https under the trusted-proxy
// list its context carries, the check battery/setup's cookie makes.
type trustReportingSetup struct{ mockSetupRunnerSwappable }

func (m *trustReportingSetup) Handler(func(), http.HandlerFunc, http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if clientip.IsHTTPS(r, clientip.TrustedFrom(r.Context())) {
			io.WriteString(w, "https")
			return
		}
		io.WriteString(w, "http")
	})
}

// The setup wizard serves outside the router, so the App hands it the same
// TrustedProxies the router's requests carry: behind a listed proxy the
// setup cookie is Secure, and from an unlisted peer the header is ignored.
func TestSetupWizardSeesAppTrustedProxies(t *testing.T) {
	for _, tc := range []struct {
		name    string
		trusted []string
		want    string
	}{
		{"listed peer", []string{"127.0.0.1"}, "https"},
		{"no proxies", nil, "http"},
		{"unlisted peer", []string{"10.0.0.1"}, "http"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOFASTR_SETUP", "")
			t.Setenv("GOFASTR_ROLE", "")
			app := NewApp(
				WithoutDefaultMiddleware(),
				WithConfig(AppConfig{TrustedProxies: tc.trusted}),
				WithSetup(&trustReportingSetup{mockSetupRunnerSwappable{incomplete: true}}),
			)
			addr, stop := startOnRandomPort(t, app)
			defer stop()
			req, _ := http.NewRequest(http.MethodGet, "http://"+addr+"/setup", nil)
			req.Header.Set("X-Forwarded-Proto", "https")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			if string(body) != tc.want {
				t.Fatalf("TrustedProxies %v: the wizard read X-Forwarded-Proto: https as %q, want %q", tc.trusted, body, tc.want)
			}
		})
	}
}

// A WrapServer wrapper runs outside the router, so the App stamps its
// TrustedProxies outermost: a wrapper's own handler.IsHTTPS and
// ratelimit.ClientIP read the same list the router's requests carry.
func TestServerWrappersSeeAppTrustedProxies(t *testing.T) {
	for _, tc := range []struct {
		name    string
		trusted []string
		want    string
	}{
		{"listed peer", []string{"127.0.0.1"}, "https 198.51.100.7"},
		{"no proxies", nil, "http 127.0.0.1"},
		{"unlisted peer", []string{"10.0.0.1"}, "http 127.0.0.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOFASTR_SETUP", "")
			t.Setenv("GOFASTR_ROLE", "")
			app := NewApp(WithoutDefaultMiddleware(), WithConfig(AppConfig{TrustedProxies: tc.trusted}))
			app.WrapServer(func(http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					scheme := "http"
					if handler.IsHTTPS(r) {
						scheme = "https"
					}
					io.WriteString(w, scheme+" "+ratelimit.ClientIP(r))
				})
			})
			addr, stop := startOnRandomPort(t, app)
			defer stop()
			req, _ := http.NewRequest(http.MethodGet, "http://"+addr+"/", nil)
			req.Header.Set("X-Forwarded-Proto", "https")
			req.Header.Set("X-Forwarded-For", "198.51.100.7")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			if string(body) != tc.want {
				t.Fatalf("TrustedProxies %v: the wrapper read %q, want %q", tc.trusted, body, tc.want)
			}
		})
	}
}
