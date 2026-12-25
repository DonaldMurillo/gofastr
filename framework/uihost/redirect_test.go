package uihost

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/redirecturl"
)

type paramJSONComp struct{ id string }

func (p *paramJSONComp) SetParams(m map[string]string) { p.id = m["id"] }
func (p *paramJSONComp) Render() render.HTML           { return render.HTML("<p>" + p.id + "</p>") }

func requireHardRedirect(t *testing.T, ds *UIHost, path, wantLocation string) {
	t.Helper()
	rec := get(ds, path)
	wantStatus(t, rec, http.StatusPermanentRedirect)
	wantHeader(t, rec, "Location", wantLocation)
}

func wireGet(t *testing.T, srv *httptest.Server, path string, hdrs ...string) (int, http.Header) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(hdrs); i += 2 {
		req.Header.Set(hdrs[i], hdrs[i+1])
	}
	resp, err := srv.Client().Transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode, resp.Header
}

func wireExpect(t *testing.T, srv *httptest.Server, path, header, want string, status int, hdrs ...string) {
	t.Helper()
	code, hdr := wireGet(t, srv, path, hdrs...)
	if got := hdr.Get(header); code != status || got != want {
		t.Errorf("GET %s: got %d %s: %q; want %d %s: %q", path, code, header, got, status, header, want)
	}
}

func assertNoControlBytes(t *testing.T, label, loc string) {
	t.Helper()
	for i := range len(loc) {
		if c := loc[i]; c < 0x20 || c == 0x7f {
			t.Errorf("SECURITY: [uihost] %s Location %q carries raw control byte 0x%02x at %d", label, loc, c, i)
			return
		}
	}
}

func assertNotOffOrigin(t *testing.T, where, loc string) {
	t.Helper()
	got := strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(loc)
	if strings.HasPrefix(got, "//") || strings.HasPrefix(got, "/\\") || strings.Contains(got, "://") {
		t.Errorf("SECURITY: [uihost] %s: Location %q reads as %q once tab/CR/LF stripped: off-origin redirect", where, loc, got)
	}
	if strings.ContainsAny(loc, "\t\r\n") {
		t.Errorf("SECURITY: [uihost] %s: Location %q carries raw tab/CR/LF", where, loc)
	}
}

func tabRedirectHost() *UIHost {
	a := app.NewApp("redirect-tab")
	a.Register("/", &testHomeComp{}, nil)
	a.RedirectPattern("/old/{rest...}", "/{rest...}")
	return New(a)
}

func TestRedirectHardGET308(t *testing.T) {
	a := app.NewApp("redirects")
	a.Register("/", &testHomeComp{}, nil)
	a.Redirect("/old", "/new")
	a.Register("/new", &testHomeComp{}, nil)
	requireHardRedirect(t, New(a), "/old", "/new")
}

func TestRedirectPatternHardGET308(t *testing.T) {
	a := app.NewApp("redirects")
	a.Register("/", &testHomeComp{}, nil)
	a.RedirectPattern("/old/{id}", "/new/{id}")
	a.Register("/new/{id}", &paramJSONComp{}, nil)
	requireHardRedirect(t, New(a), "/old/42", "/new/42")
}

func TestRedirectInRouteManifest(t *testing.T) {
	a := app.NewApp("redirects")
	a.Register("/", &testHomeComp{}, nil)
	a.Redirect("/old", "/new")
	for _, e := range manifestEntries(t, New(a)) {
		if e["path"] == "/old" {
			wantEqual(t, e["redirect"], any("/new"), "manifest redirect field")
			return
		}
	}
	t.Fatal("redirect /old missing from manifest")
}

func TestPolicyRedirectEscapesLocationOnTheWire(t *testing.T) {
	const (
		target         = "/search?q=a b"
		escaped        = "/search?q=a%20b"
		offsite        = "https://idp.example/x?q=a bé"
		offsiteEscaped = "https://idp.example/x?q=a%20b%C3%A9"
	)
	for _, tc := range []struct {
		name, target, header, want string
		status                     int
		hdrs                       []string
	}{
		{"document", target, "Location", escaped, http.StatusSeeOther, nil},
		{"partial", target, "X-Gofastr-Location", escaped, http.StatusOK, []string{"X-Gofastr-Navigate", "1"}},
		{"partial-fallback", "/search?q=a b\tc&from=x%2Fy", "Location", "/search?q=a%20b%09c&from=x%2Fy", http.StatusSeeOther, []string{"X-Gofastr-Navigate", "1"}},
		{"markdown", target, "Location", escaped, http.StatusSeeOther, []string{"Accept", "text/markdown"}},
		{"document-redirect-partial", offsite, "X-Gofastr-Document", offsiteEscaped, http.StatusOK, []string{"X-Gofastr-Navigate", "1"}},
		{"document-redirect-page", offsite, "X-Gofastr-Document", offsiteEscaped, http.StatusOK, []string{"Sec-Fetch-Mode", "cors"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := app.NewApp("redirects")
			policy := app.PolicyFunc(func(context.Context) app.Decision { return decide.Redirect(tc.target) })
			a.RegisterScreen(app.NewScreen("/dash", &testHomeComp{}).WithPolicy(policy), nil)
			srv := httptest.NewServer(New(a, WithPublicLLMMD(), WithMarkdownNegotiation()))
			t.Cleanup(srv.Close)
			wireExpect(t, srv, "/dash", tc.header, tc.want, tc.status, tc.hdrs...)
		})
	}
}

func TestDeclarativeRedirectEscapesLocationOnTheWire(t *testing.T) {
	a := app.NewApp("redirects")
	a.RedirectPattern("/legacy/{slug}", "/posts/{slug}")
	a.Redirect("/old", "/posts/a%2Fb?view=long form#part one")
	srv := httptest.NewServer(New(a))
	t.Cleanup(srv.Close)

	paths := []struct{ path, want string }{
		{"/legacy/a%20b", "/posts/a%20b"},
		{"/legacy/a%20b%2Fx%25y", "/posts/a%20b%2Fx%25y"},
		{"/old?ref=a%20b", "/posts/a%2Fb?view=long%20form&ref=a%20b#part%20one"},
		{"/legacy/plain", "/posts/plain"},
	}
	for _, nav := range []struct {
		name, header string
		status       int
		hdrs         []string
	}{
		{"document", "Location", http.StatusPermanentRedirect, nil},
		{"partial", "X-Gofastr-Location", http.StatusOK, []string{"X-Gofastr-Navigate", "1"}},
	} {
		t.Run(nav.name, func(t *testing.T) {
			for _, tc := range paths {
				wireExpect(t, srv, tc.path, nav.header, tc.want, nav.status, nav.hdrs...)
			}
		})
	}
}

func TestRedirectChainWithQueryOrFragment(t *testing.T) {
	for _, c := range []struct{ name, middle, next, want string }{
		{"query", "/middle?view=all", "/new", "/new?view=all&lang=en"},
		{"fragment", "/middle#section", "/new", "/new?lang=en#section"},
		{"override", "/middle?la%6eg=first&view=all#section", "/new?lang=last#end", "/new?lang=last&view=all#end"},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := app.NewApp("redirects")
			a.Redirect("/old", c.middle)
			a.Redirect("/middle", c.next)
			srv := httptest.NewServer(New(a))
			t.Cleanup(srv.Close)
			wireExpect(t, srv, "/old?lang=en", "Location", c.want, http.StatusPermanentRedirect)
		})
	}
}

func TestRedirectKeepsQuery(t *testing.T) {
	a := app.NewApp("redirects")
	a.Register("/", &testHomeComp{}, nil)
	a.Register("/pricing", &testHomeComp{}, nil)
	a.Redirect("/old-pricing", "/pricing")
	a.Redirect("/promo", "/pricing?plan=team")
	ds := New(a)
	for _, c := range []struct{ url, want string }{
		{"/old-pricing?plan=pro&utm_source=x", "/pricing?plan=pro&utm_source=x"},
		{"/old-pricing", "/pricing"},
		{"/promo?plan=pro&utm_source=x", "/pricing?plan=team&utm_source=x"},
	} {
		requireHardRedirect(t, ds, c.url, c.want)
		wantHeader(t, get(ds, c.url, "X-Gofastr-Navigate", "1"), "X-Gofastr-Location", c.want)
	}
}

func TestRedirectChainMatchesEscapedPathLikeDirectGET(t *testing.T) {
	for _, slug := range []string{"a%2Fb", "a%2fb", "a%20b", "a%25b"} {
		t.Run(slug, func(t *testing.T) {
			a := app.NewApp("redirects")
			middle := "/legacy/" + slug
			a.Redirect("/old", middle+"?x=1")
			a.Redirect("/plain", middle)
			a.RedirectPattern("/legacy/{slug}", "/posts/{slug}")
			ds := New(a)
			rec := get(ds, middle)
			wantStatus(t, rec, http.StatusPermanentRedirect)
			direct := rec.Header().Get("Location")
			requireHardRedirect(t, ds, "/plain", direct)
			requireHardRedirect(t, ds, "/old", direct+"?x=1")
		})
	}
}

func TestRedirectChainMatchesEscapedExactSource(t *testing.T) {
	a := app.NewApp("redirects")
	a.Redirect("/plain", "/caf%C3%A9")
	a.Redirect("/old", "/caf%C3%A9?x=1")
	a.Redirect("/caf%C3%A9", "/new")
	ds := New(a)
	for _, c := range []struct{ path, target string }{
		{"/plain", "/new"}, {"/old", "/new?x=1"}, {"/caf%C3%A9", "/new"},
	} {
		requireHardRedirect(t, ds, c.path, c.target)
	}
}

func TestCarryQueryKeepsFragmentLast(t *testing.T) {
	wantEqual(t, redirecturl.CarryQuery("/pricing#plans", "a=1"), "/pricing?a=1#plans", "carryQuery")
}

func TestRedirect308LocationScrubbed(t *testing.T) {
	a := app.NewApp("redirect-ctl")
	a.Register("/", &testHomeComp{}, nil)
	a.RedirectPattern("/old/{rest...}", "/new/{rest...}")
	a.Register("/new/{rest...}", &paramJSONComp{}, nil)
	rec := get(New(a), "/old/a%01b%7fc")
	if rec.Code == http.StatusPermanentRedirect {
		t.Errorf("SECURITY: [uihost] control-byte pattern redirect still 308s (Location %q)", rec.Header().Get("Location"))
	}
	assertNoControlBytes(t, "pattern redirect", rec.Header().Get("Location"))
}

func TestTrailingSlashLocationScrubbed(t *testing.T) {
	a := app.NewApp("slash-ctl")
	a.Register("/", &testHomeComp{}, nil)
	a.RegisterScreen(app.NewScreen("/fo\x01o/", &testHomeComp{}).WithTitle("Foo"), nil)
	rec := get(New(a), "/fo%01o")
	loc := rec.Header().Get("Location")
	if rec.Code != http.StatusMovedPermanently || loc == "" {
		t.Fatalf("expected 301 + Location, got %d %q", rec.Code, loc)
	}
	assertNoControlBytes(t, "trailing-slash", loc)
}

func TestRedirectPatternTabIsNotOpenRedirect(t *testing.T) {
	ds := tabRedirectHost()
	for _, p := range []string{"/old/%09/evil.example", "/old/%0a/evil.example", "/old/%0d/evil.example", "/old/%09%09/evil.example"} {
		rec := get(ds, p)
		assertNotOffOrigin(t, "GET "+p, rec.Header().Get("Location"))
		if rec.Code == http.StatusPermanentRedirect {
			t.Errorf("SECURITY: [uihost] GET %s: 308 to %q", p, rec.Header().Get("Location"))
		}
		if loc := get(ds, p, "X-Gofastr-Navigate", "1").Header().Get("X-Gofastr-Location"); loc != "" {
			t.Errorf("SECURITY: [uihost] navigate %s: X-Gofastr-Location %q", p, loc)
		}
	}
	requireHardRedirect(t, ds, "/old/docs/intro", "/docs/intro")
}

func TestRedirectPatternTabOnTheWire(t *testing.T) {
	srv := httptest.NewServer(tabRedirectHost())
	defer srv.Close()
	code, hdr := wireGet(t, srv, "/old/%09/evil.example")
	assertNotOffOrigin(t, "wire", hdr.Get("Location"))
	if code == http.StatusPermanentRedirect {
		t.Errorf("SECURITY: [uihost] wire: 308 to %q", hdr.Get("Location"))
	}
}

func TestScrubCtlEncodesTab(t *testing.T) {
	for in, want := range map[string]string{
		"/\t/evil.example": "/%09/evil.example", "/a\nb\rc": "/a%0ab%0dc", "/a\x7fb": "/a%7fb", "/plain": "/plain",
	} {
		wantEqual(t, scrubCtl(in), want, "scrubCtl("+in+")")
	}
}
