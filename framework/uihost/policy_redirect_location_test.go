package uihost

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
)

func TestPolicyRedirectEscapesLocationOnTheWire(t *testing.T) {
	const target = "/search?q=a b"
	const escaped = "/search?q=a%20b"
	const offsite = "https://idp.example/x?q=a bé"
	const offsiteEscaped = "https://idp.example/x?q=a%20b%C3%A9"
	for _, tc := range []struct {
		name, target, header, want string
		fetchMode                  string
		status                     int
		navigate, markdown         bool
	}{
		{name: "document", target: target, header: "Location", want: escaped, status: http.StatusSeeOther},
		{name: "partial", target: target, header: "X-Gofastr-Location", want: escaped, status: http.StatusOK, navigate: true},
		{name: "partial-fallback", target: "/search?q=a b\tc&from=x%2Fy", header: "Location", want: "/search?q=a%20b%09c&from=x%2Fy", status: http.StatusSeeOther, navigate: true},
		{name: "markdown", target: target, header: "Location", want: escaped, status: http.StatusSeeOther, markdown: true},
		{name: "document-redirect-partial", target: offsite, header: "X-Gofastr-Document", want: offsiteEscaped, status: http.StatusOK, navigate: true},
		{name: "document-redirect-page", target: offsite, header: "X-Gofastr-Document", want: offsiteEscaped, status: http.StatusOK, fetchMode: "cors"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := app.NewApp("redirects")
			policy := app.PolicyFunc(func(context.Context) app.Decision { return decide.Redirect(tc.target) })
			a.RegisterScreen(app.NewScreen("/dash", &testHomeComp{}).WithPolicy(policy), nil)
			server := httptest.NewServer(New(a, WithPublicLLMMD(), WithMarkdownNegotiation()))
			t.Cleanup(server.Close)

			req, err := http.NewRequest(http.MethodGet, server.URL+"/dash", nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.navigate {
				req.Header.Set("X-Gofastr-Navigate", "1")
			}
			if tc.markdown {
				req.Header.Set("Accept", "text/markdown")
			}
			if tc.fetchMode != "" {
				req.Header.Set("Sec-Fetch-Mode", tc.fetchMode)
			}
			resp, err := server.Client().Transport.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			got := resp.Header.Get(tc.header)
			if resp.StatusCode != tc.status || got != tc.want {
				t.Fatalf("got %d %s: %q; want %d %s: %q", resp.StatusCode, tc.header, got, tc.status, tc.header, tc.want)
			}
			t.Logf("%d %s: %q", resp.StatusCode, tc.header, got)
		})
	}
}
