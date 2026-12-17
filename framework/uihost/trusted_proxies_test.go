package uihost

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
)

type originMenuScreen struct {
	gotOrigin *string
}

func (s *originMenuScreen) Render() render.HTML { return s.RenderCtx(context.Background()) }
func (s *originMenuScreen) RenderCtx(ctx context.Context) render.HTML {
	*s.gotOrigin = render.RequestOrigin(ctx)
	return interactive.SectionMenu(interactive.SectionMenuConfig{
		AriaLabel: "Orders",
		Ctx:       ctx,
		Groups: []interactive.SectionGroup{{Label: "Orders", Items: []interactive.SectionItem{
			{Label: "All", Href: "/orders"},
			{Label: "Open", Href: "https://app.example.com/orders?status=open"},
		}}},
	})
}

// WithTrustedProxies reaches the island manager: behind a listed proxy,
// two anonymous visitors count as two clients for the stream cap; with
// no list they are the proxy's one address (2026-10-27 R26).
func TestTrustedProxiesReachTheStreamCap(t *testing.T) {
	req := func(xff string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/__gofastr/sse?session=s", nil)
		r.RemoteAddr = "10.0.0.1:4711"
		r.Header.Set("X-Forwarded-For", xff)
		return r
	}
	anon := island.PresenceIdentity{}
	proxied := New(app.NewApp("p"), WithTrustedProxies("10.0.0.0/8")).Islands
	if proxied.ClientKey(req("198.51.100.1"), anon) == proxied.ClientKey(req("198.51.100.2"), anon) {
		t.Fatal("visitors behind a listed proxy share one stream budget")
	}
	plain := New(app.NewApp("p")).Islands
	if plain.ClientKey(req("198.51.100.1"), anon) != plain.ClientKey(req("198.51.100.2"), anon) {
		t.Fatal("X-Forwarded-For was read with no trusted proxy")
	}
}

// WithTrustedProxies reaches RenderCtx's render.RequestOrigin so absolute
// HTTPS SectionMenu tabs resolve as same-origin during SSR behind a listed
// proxy, while host overrides (including an invalid/empty host list) replace
// any App-level proxy list and explicit request URL schemes are preserved.
func TestTrustedProxiesReachRenderedRequestOrigin(t *testing.T) {
	appList := clientip.ParseProxies([]string{"10.0.0.0/8"})
	cases := []struct {
		name       string
		host       []string
		withApp    bool
		target     string
		remote     string
		wantOrigin string
		wantOpen   bool
	}{
		{"host trusted proxy", []string{"10.0.0.1"}, false, "/orders?status=open", "10.0.0.1:4000", "https://app.example.com", true},
		{"untrusted peer", []string{"10.0.0.1"}, false, "/orders?status=open", "203.0.113.9:4000", "http://app.example.com", false},
		{"host list replaces App list", []string{"192.168.0.0/16"}, true, "/orders?status=open", "10.0.0.1:4000", "http://app.example.com", false},
		{"unparseable host list replaces App list", []string{"not-an-ip"}, true, "/orders?status=open", "10.0.0.1:4000", "http://app.example.com", false},
		{"explicit request scheme wins", []string{"10.0.0.1"}, false, "http://app.example.com/orders?status=open", "10.0.0.1:4000", "http://app.example.com", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotOrigin string
			a := app.NewApp("p")
			a.RegisterScreen(app.NewScreen("/orders", &originMenuScreen{gotOrigin: &gotOrigin}).WithTitle("Orders"), nil)
			ds := New(a, WithTrustedProxies(tc.host...))
			req := httptest.NewRequest(http.MethodGet, tc.target, nil)
			req.Host = "app.example.com"
			req.RemoteAddr = tc.remote
			req.Header.Set("X-Forwarded-Proto", "https")
			if tc.withApp {
				req = req.WithContext(clientip.WithTrusted(req.Context(), appList))
			}
			rec := httptest.NewRecorder()
			ds.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			if gotOrigin != tc.wantOrigin {
				t.Errorf("render.RequestOrigin(ctx) = %q, want %q", gotOrigin, tc.wantOrigin)
			}
			gotOpen := strings.Contains(rec.Body.String(), `<a aria-current="page" class="cui-section-menu__link is-active" data-cui-activelink="" href="https://app.example.com/orders?status=open">Open</a>`)
			if gotOpen != tc.wantOpen {
				t.Errorf("Open tab current = %v, want %v (origin=%q)", gotOpen, tc.wantOpen, gotOrigin)
			}
		})
	}
}
