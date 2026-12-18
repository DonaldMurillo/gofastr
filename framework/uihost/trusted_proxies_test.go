package uihost

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
)

type originMenuScreen struct {
	gotOrigin       *string
	gotTrustedEmpty *bool
}

func (s *originMenuScreen) Render() render.HTML { return s.RenderCtx(context.Background()) }
func (s *originMenuScreen) RenderCtx(ctx context.Context) render.HTML {
	*s.gotOrigin = render.RequestOrigin(ctx)
	if s.gotTrustedEmpty != nil {
		*s.gotTrustedEmpty = clientip.TrustedFrom(ctx).Empty()
	}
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
	appReq := func(xff string) *http.Request {
		r := req(xff)
		return r.WithContext(clientip.WithTrusted(r.Context(), clientip.ParseProxies([]string{"10.0.0.0/8"})))
	}
	if plain.ClientKey(appReq("198.51.100.1"), anon) == plain.ClientKey(appReq("198.51.100.2"), anon) {
		t.Fatal("host without WithTrustedProxies failed to inherit App proxies for islands")
	}
	blank := New(app.NewApp("p"), WithTrustedProxies("", " ")).Islands
	if blank.ClientKey(appReq("198.51.100.1"), anon) == blank.ClientKey(appReq("198.51.100.2"), anon) {
		t.Fatal("blank WithTrustedProxies hid App proxies from islands")
	}
}

func TestWithTrustedProxiesPanicsOnMalformedEntry(t *testing.T) {
	t.Run("uihost", func(t *testing.T) {
		defer func() {
			r := recover()
			if r == nil {
				t.Fatal("expected panic on malformed uihost.WithTrustedProxies entry")
			}
			if !strings.Contains(r.(string), "uihost: WithTrustedProxies") {
				t.Fatalf("panic = %v, want uihost: WithTrustedProxies", r)
			}
		}()
		New(app.NewApp("p"), WithTrustedProxies("not-an-ip"))
	})
	t.Run("island", func(t *testing.T) {
		defer func() {
			r := recover()
			if r == nil {
				t.Fatal("expected panic on malformed island.WithTrustedProxies entry")
			}
			if !strings.Contains(r.(string), "island: WithTrustedProxies") {
				t.Fatalf("panic = %v, want island: WithTrustedProxies", r)
			}
		}()
		island.NewManager(island.WithTrustedProxies("not-an-ip"))
	})
}

func TestBlankTrustedProxiesFallBackForDiscoveryAndCookies(t *testing.T) {
	a := app.NewApp("p")
	a.RegisterScreen(app.NewScreen("/home", &isoScreen{}).WithTitle("Home"), nil)
	ds := New(a, WithTrustedProxies("", " "))
	req := httptest.NewRequest(http.MethodGet, "/home", nil)
	req.Host = "localhost"
	req.RemoteAddr = "10.0.0.1:4000"
	req.Header.Set("X-Forwarded-Proto", "https")
	req = req.WithContext(clientip.WithTrusted(req.Context(), clientip.ParseProxies([]string{"10.0.0.0/8"})))
	if got := ds.resolveBaseURL(req); got != "https://localhost" {
		t.Fatalf("resolveBaseURL = %q, want https://localhost", got)
	}
	rec := httptest.NewRecorder()
	ds.ServeHTTP(rec, req)
	var sawSecure bool
	for _, c := range rec.Result().Cookies() {
		if strings.HasPrefix(c.Name, "__Host-") && c.Secure {
			sawSecure = true
		}
	}
	if !sawSecure {
		t.Fatalf("expected Secure __Host- session cookie on localhost when blank WithTrustedProxies falls back to App proxies; cookies=%v", rec.Result().Cookies())
	}
}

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
		wantEmpty  bool
	}{
		{"host trusted proxy", []string{"10.0.0.1"}, false, "/orders?status=open", "10.0.0.1:4000", "https://app.example.com", true, false},
		{"untrusted peer", []string{"10.0.0.1"}, false, "/orders?status=open", "203.0.113.9:4000", "http://app.example.com", false, false},
		{"host list replaces App list", []string{"192.168.0.0/16"}, true, "/orders?status=open", "10.0.0.1:4000", "http://app.example.com", false, false},
		{"empty host list falls back to App list", []string{}, true, "/orders?status=open", "10.0.0.1:4000", "https://app.example.com", true, false},
		{"blank host list falls back to App list", []string{"", " "}, true, "/orders?status=open", "10.0.0.1:4000", "https://app.example.com", true, false},
		{"explicit request scheme wins", []string{"10.0.0.1"}, false, "http://app.example.com/orders?status=open", "10.0.0.1:4000", "http://app.example.com", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotOrigin string
			var gotTrustedEmpty bool
			a := app.NewApp("p")
			a.RegisterScreen(app.NewScreen("/orders", &originMenuScreen{gotOrigin: &gotOrigin, gotTrustedEmpty: &gotTrustedEmpty}).WithTitle("Orders"), nil)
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
			if gotOrigin != tc.wantOrigin || gotTrustedEmpty != tc.wantEmpty {
				t.Errorf("origin=%q empty=%v; want %q, %v", gotOrigin, gotTrustedEmpty, tc.wantOrigin, tc.wantEmpty)
			}
			gotOpen := strings.Contains(rec.Body.String(), `<a aria-current="page" class="cui-section-menu__link is-active" data-cui-activelink="" href="https://app.example.com/orders?status=open">Open</a>`)
			if gotOpen != tc.wantOpen {
				t.Errorf("Open tab current = %v, want %v (origin=%q)", gotOpen, tc.wantOpen, gotOrigin)
			}
		})
	}
}

type originCaptureComp struct {
	component.ContextOnly
	origin   *string
	hasScope *bool
}

func (c originCaptureComp) RenderCtx(ctx context.Context) render.HTML {
	if c.origin != nil {
		*c.origin = render.RequestOrigin(ctx)
	}
	if c.hasScope != nil {
		*c.hasScope = render.HasIDScope(ctx)
	}
	return render.HTML("<div>ok</div>")
}

// Bare custom 404 fallback, 405 layout wrapping, and inline widget chrome all
// receive render.RequestOrigin(ctx) behind WithTrustedProxies, and inline
// widget chrome stays free of the page's ID scope.
func TestTrustedProxiesReachErrorPagesAndInlineWidgets(t *testing.T) {
	proxied := func(method, target string) *http.Request {
		r := httptest.NewRequest(method, target, nil)
		r.Host = "app.example.com"
		r.RemoteAddr = "10.0.0.1:4000"
		r.Header.Set("X-Forwarded-Proto", "https")
		return r
	}

	t.Run("bare custom 404", func(t *testing.T) {
		var got string
		a := app.NewApp("p")
		ds := New(a, WithTrustedProxies("10.0.0.1"), WithNotFoundScreen(originCaptureComp{origin: &got}))
		rec := httptest.NewRecorder()
		ds.ServeNotFound(rec, proxied(http.MethodGet, "/missing"))
		if rec.Code != http.StatusNotFound || got != "https://app.example.com" {
			t.Errorf("bare 404: status=%d origin=%q; want 404, https://app.example.com", rec.Code, got)
		}
	})

	t.Run("405 layout", func(t *testing.T) {
		var got string
		a := app.NewApp("p")
		a.SetDefaultLayout(chromeTestLayout("l", originCaptureComp{origin: &got}, nil, &testFooterComp{}))
		a.RegisterScreen(app.NewScreen("/onlyget", &isoScreen{}).WithTitle("OnlyGet"), nil)
		ds := New(a, WithTrustedProxies("10.0.0.1"))
		rec := httptest.NewRecorder()
		ds.renderMethodNotAllowed(rec, proxied(http.MethodPost, "/onlyget"))
		if rec.Code != http.StatusMethodNotAllowed || got != "https://app.example.com" {
			t.Errorf("405 layout: status=%d origin=%q; want 405, https://app.example.com", rec.Code, got)
		}
	})

	t.Run("inline widget slot", func(t *testing.T) {
		var got string
		var scoped bool
		rtr := router.New()
		widget.MountBuilder(rtr, widget.New("r13-origin-inline").
			Hidden().
			DeepLink("r13w", "open").
			Slot("body", originCaptureComp{origin: &got, hasScope: &scoped}))
		a := app.NewApp("p")
		a.RegisterScreen(app.NewScreen("/r13-widget-origin", &isoScreen{}).WithTitle("Home"), nil)
		ds := New(a, WithTrustedProxies("10.0.0.1"))
		rec := httptest.NewRecorder()
		ds.ServeHTTP(rec, proxied(http.MethodGet, "/r13-widget-origin?r13w=open"))
		if rec.Code != http.StatusOK || got != "https://app.example.com" || scoped {
			t.Errorf("inline widget: status=%d origin=%q hasScope=%v; want 200, https://app.example.com, false", rec.Code, got, scoped)
		}
	})
}

// A WithTrustedProxies list that holds only blank entries lists nothing,
// so the host and its island manager read the App's list off the request,
// as the middleware does, instead of trusting no proxy at all.
func TestBlankTrustedProxiesFallBackToTheAppList(t *testing.T) {
	ds := New(app.NewApp("p"), WithTrustedProxies("", " "))
	r := httptest.NewRequest(http.MethodGet, "/__gofastr/sse?session=s", nil)
	r.RemoteAddr = "10.0.0.1:4711"
	r.Header.Set("X-Forwarded-Proto", "https")
	r = r.WithContext(clientip.WithTrusted(r.Context(), clientip.ParseProxies([]string{"10.0.0.0/8"})))
	if !ds.trustedFor(r).ContainsAddr(r.RemoteAddr) {
		t.Fatal("blank WithTrustedProxies entries hid the App's TrustedProxies from the host")
	}
	anon := island.PresenceIdentity{}
	a, b := r.Clone(r.Context()), r.Clone(r.Context())
	a.Header.Set("X-Forwarded-For", "198.51.100.1")
	b.Header.Set("X-Forwarded-For", "198.51.100.2")
	if ds.Islands.ClientKey(a, anon) == ds.Islands.ClientKey(b, anon) {
		t.Fatal("blank WithTrustedProxies entries hid the App's TrustedProxies from the island manager")
	}
}
