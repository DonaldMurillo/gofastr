package embed

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/access"
)

func grantStatus(t *testing.T, h *Host, path string) (int, bool) {
	t.Helper()
	rec, p := serveGrant(h, http.MethodGet, path, grantFor(t, h), nil)
	return rec.Code, p.reached
}

func assertMayReach(t *testing.T, s *ResolvedSurface, label string, in, out []string) {
	t.Helper()
	for _, p := range in {
		if !s.MayReach(p) {
			t.Errorf("%s: MayReach(%q) = false, want true", label, p)
		}
	}
	for _, p := range out {
		if s.MayReach(p) {
			t.Errorf("%s: MayReach(%q) = true, want false", label, p)
		}
	}
}

func TestGrantReachesOnlyItsSurfaceAndDeclaredPrefixes(t *testing.T) {
	h := middlewareHost(t)
	grant := grantFor(t, h)
	for _, ok := range []string{"/embed/dashboard", "/embed/dashboard/rows", "/__gofastr/action", "/api/posts", "/api/posts/42"} {
		if rec, _ := serveGrant(h, http.MethodPost, ok, grant, nil); rec.Code == http.StatusForbidden {
			t.Errorf("%s was refused; it is in reach", ok)
		}
	}
	for _, denied := range []string{"/admin/users", "/auth/tokens", "/mcp", "/api/invoices", "/openapi.json", "/embed/dashboard-admin"} {
		if rec, _ := serveGrant(h, http.MethodPost, denied, grant, nil); rec.Code != http.StatusForbidden {
			t.Errorf("%s answered %d, want 403", denied, rec.Code)
		}
	}
}

func TestReachMatchesTheCleanedPath(t *testing.T) {
	h := middlewareHost(t)
	if _, p := serveGrant(h, http.MethodPost, "/embed/dashboard/../../admin/users", grantFor(t, h), nil); p.reached {
		t.Fatal("traversal reached an admin route under the surface prefix")
	}
}

func TestReachRefusalNamesTheReachEntry(t *testing.T) {
	h := middlewareHost(t)
	rec, _ := serveGrant(h, http.MethodPost, "/api/invoices/42", grantFor(t, h), nil)
	body := rec.Body.String()
	for _, want := range []string{"dashboard", "/api/invoices/42", `"/api/invoices"`} {
		if !strings.Contains(body, want) {
			t.Errorf("403 body does not mention %s:\n%s", want, body)
		}
	}
}

func TestReachRefusesConfigurationsThatCannotBeRight(t *testing.T) {
	for _, bad := range []struct{ reach, why string }{
		{"/", "the whole app"},
		{"/mcp", "a framework-mounted route"},
		{"/admin", "the back office"},
		{"/auth/tokens", "token minting"},
		{"/admin/reports", "beneath a framework-mounted route"},
		{"relative", "not absolute"},
	} {
		if err := newSurfaceErr(Surface{
			Name: "dashboard", Screen: testScreen{"/embed/dashboard"},
			Origins: []string{"https://acme.com"}, Reach: []string{bad.reach},
		}); err == nil {
			t.Errorf("Reach %q (%s) was accepted at boot", bad.reach, bad.why)
		}
	}
	if err := newSurfaceErr(Surface{
		Name: "dashboard", Screen: testScreen{"/embed/dashboard"},
		Origins: []string{"https://acme.com"}, Reach: []string{"/api/orders"},
	}); err != nil {
		t.Errorf("legitimate Reach was refused: %v", err)
	}
}

func assertRoutedPathRefused(t *testing.T, raw string) {
	t.Helper()
	u, err := url.ParseRequestURI(raw)
	if err != nil {
		t.Fatalf("ParseRequestURI(%q): %v", raw, err)
	}
	if got, ok := RoutedPath(u); ok {
		t.Errorf("RoutedPath(%q) = (%q, true), want refused (URL.Path=%q EscapedPath=%q)", raw, got, u.Path, u.EscapedPath())
	}
}

func assertRoutedPathOK(t *testing.T, raw, want string) {
	t.Helper()
	u, err := url.ParseRequestURI(raw)
	if err != nil {
		t.Fatalf("ParseRequestURI(%q): %v", raw, err)
	}
	if got, ok := RoutedPath(u); !ok || got != want {
		t.Errorf("RoutedPath(%q) = (%q, %v), want (%q, true)", raw, got, ok, want)
	}
}

func TestEncodedPathCannotOutrunTheRouter(t *testing.T) {
	for _, tc := range []struct{ name, raw string }{
		{"encoded dot segments clean into the surface subtree", "/api/docs/%2e%2e/%2e%2e/reports"},
		{"encoded separator forges a runtime prefix", "/__gofastr%2Fprivate"},
		{"encoded dot segments climb out of the surface subtree", "/reports/%2e%2e/admin/users"},
		{"mixed-case encoding is not a bypass", "/api/docs/%2E%2E/%2e%2e/reports"},
		{"encoded backslash", `/__gofastr%5Cprivate`},
	} {
		t.Run(tc.name, func(t *testing.T) { assertRoutedPathRefused(t, tc.raw) })
	}
}

func TestRoutedPathKeepsOrdinaryEscapes(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"/reports/quarterly%20review", "/reports/quarterly review"},
		{"/reports/a%2Bb", "/reports/a+b"},
		{"/reports/caf%C3%A9", "/reports/café"},
		{"/reports/", "/reports/"},
		{"/reports", "/reports"},
	} {
		assertRoutedPathOK(t, tc.raw, tc.want)
	}
}

func TestMiddlewareRefusesNonCanonicalPaths(t *testing.T) {
	h := middlewareHost(t)
	rec, p := serveGrant(h, http.MethodGet, "/api/docs/%2e%2e/%2e%2e/embed/dashboard", grantFor(t, h), nil)
	if p.reached || rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d reached=%v, want 400 and no handler", rec.Code, p.reached)
	}
}

func TestSurfacePathIsValidatedLikeReach(t *testing.T) {
	for _, p := range []string{"/auth", "/admin", "/mcp", "/print", "/api/docs", "/"} {
		err := newSurfaceErr(Surface{Name: "s", Screen: testScreen{p}, Origins: []string{"https://acme.example"}})
		if err == nil || !strings.Contains(err.Error(), "Path") {
			t.Fatalf("New(%q) error = %v, want error naming Path", p, err)
		}
	}
}

func TestSurfacePathTrailingSlashStillOwnsItsSubtree(t *testing.T) {
	h := newSurfaceHost(t, Surface{Name: "reports", Screen: testScreen{"/reports/"}, Origins: []string{"https://acme.example"}})
	s, ok := h.Lookup("reports")
	if !ok {
		t.Fatal("surface not found")
	}
	assertMayReach(t, s, "/reports/", []string{"/reports", "/reports/", "/reports/rows"}, nil)
}

func TestAddReservedPrefixesRefusesASurfaceOverAMountedBattery(t *testing.T) {
	h := newSurfaceHost(t, Surface{Name: "s", Screen: testScreen{"/back-office"}, Origins: []string{"https://acme.example"}})
	if err := h.AddReservedPrefixes("/back-office"); err == nil {
		t.Fatal("AddReservedPrefixes accepted a prefix a surface already sits on")
	}
	if err := h.AddReservedPrefixes("/somewhere-else"); err != nil {
		t.Fatalf("AddReservedPrefixes(unrelated) = %v, want nil", err)
	}
}

func TestRoutedPathRefusesSeparatorDecoding(t *testing.T) {
	refused := []string{
		`/reports/a\b`, "/reports/a%5cb", "/reports/row%2f42",
		"/reports/..%2fadmin", "/__gofastr/plugin%5Cx",
	}
	for _, raw := range refused {
		assertRoutedPathRefused(t, raw)
	}
	h := middlewareHost(t)
	grant := grantFor(t, h)
	for _, raw := range refused {
		if rec, p := serveGrant(h, http.MethodGet, raw, grant, nil); rec.Code != http.StatusBadRequest || p.reached {
			t.Errorf("GET %q: status=%d reached=%v, want 400 and no handler", raw, rec.Code, p.reached)
		}
	}
	assertRoutedPathOK(t, "/reports/quarterly%20review", "/reports/quarterly review")
	assertRoutedPathOK(t, "/reports/%252e%252e", "/reports/%2e%2e")
}

func TestMayReachBoundaryIsSegmentAligned(t *testing.T) {
	h := newSurfaceHost(t, Surface{
		Name: "reports", Screen: testScreen{"/reports"},
		Origins: []string{"https://acme.example"}, Reach: []string{"/api/orders"},
	})
	s, ok := h.Lookup("reports")
	if !ok {
		t.Fatal("surface missing")
	}
	assertMayReach(t, s, "reports",
		[]string{"/reports", "/reports/42", "/reports/42/rows", "/api/orders", "/api/orders/7"},
		[]string{"/reports-archive", "/Reports/42", "/api", "/api/orders-archive", "/api/ordersx", "/report"},
	)
	mh := middlewareHost(t)
	grant := grantFor(t, mh)
	for _, p := range []string{"/api/posts-archive", "/API/posts"} {
		if rec, pr := serveGrant(mh, http.MethodPost, p, grant, nil); rec.Code != http.StatusForbidden || pr.reached {
			t.Errorf("POST %q: status=%d reached=%v, want 403", p, rec.Code, pr.reached)
		}
	}
}

func TestCSRFExemptAdmitsOnlyDocumentedCases(t *testing.T) {
	for _, tc := range []struct {
		name, method, path string
		grant, want        bool
	}{
		{"exchange endpoint", http.MethodPost, ExchangePath, false, true},
		{"refresh endpoint", http.MethodPost, RefreshPath, false, true},
		{"surface shell GET", http.MethodGet, "/__gofastr/embed/reports", false, true},
		{"surface shell HEAD", http.MethodHead, "/__gofastr/embed/reports", false, true},
		{"surface content OPTIONS", http.MethodOptions, "/__gofastr/embed/reports/content", false, true},
		{"grant-bearing app POST", http.MethodPost, "/api/invoices/42", true, true},
		{"grant-bearing app DELETE", http.MethodDelete, "/api/invoices/42", true, true},
		{"app route POST, no grant", http.MethodPost, "/api/invoices/42", false, false},
		{"app route PUT, no grant", http.MethodPut, "/api/invoices/42", false, false},
		{"surface prefix POST, no grant", http.MethodPost, "/__gofastr/embed/reports", false, false},
		{"case-variant prefix", http.MethodGet, "/__GOFASTR/embed/reports", false, false},
		{"loader script POST", http.MethodPost, LoaderPath, false, false},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		if tc.grant {
			req.Header.Set(GrantHeader, "gfsomegrant")
		}
		if got := CSRFExempt(req); got != tc.want {
			t.Errorf("%s %s (%s): CSRFExempt = %v, want %v", tc.method, tc.path, tc.name, got, tc.want)
		}
	}
	if rec, p := serveGrant(middlewareHost(t), http.MethodPost, "/embed/dashboard/data", "forged-grant", nil); rec.Code != http.StatusUnauthorized || p.reached {
		t.Errorf("forged grant: status=%d reached=%v, want 401 and no handler", rec.Code, p.reached)
	}
}

func TestEmbedAcceptsDynamicRoutes(t *testing.T) {
	check := func(routes []string, wantDynamic bool) {
		for _, route := range routes {
			t.Run(route, func(t *testing.T) {
				h := newSurfaceHost(t, Surface{Name: "summary", Screen: testScreen{route}, Origins: []string{"https://customer.example"}})
				if s, _ := h.Lookup("summary"); s.Dynamic() != wantDynamic {
					t.Errorf("surface %q: Dynamic() = %v, want %v", route, s.Dynamic(), wantDynamic)
				}
			})
		}
	}
	check([]string{"/reports/:id", "/reports/:id:int", "/teams/{team}/summary", "/catalog/{slug:string}", "/files/{p...}"}, true)
	check([]string{"/reports/monthly", "/teams/overview/", "/catalog/customer-summary"}, false)
}

func TestDynamicRouteCannotCoverReserved(t *testing.T) {
	for _, route := range []string{"/:section/summary", "/{section}", "/{rest...}", "/auth/:id"} {
		t.Run(route, func(t *testing.T) {
			err := newSurfaceErr(Surface{Name: "summary", Screen: testScreen{route}, Origins: []string{"https://customer.example"}})
			if err == nil || !strings.Contains(err.Error(), "framework mounts itself") {
				t.Fatalf("New(%q) = %v, want reserved-prefix refusal", route, err)
			}
		})
	}
	h1 := newSurfaceHost(t, Surface{Name: "summary", Screen: testScreen{"/reports/:id"}, Origins: []string{"https://customer.example"}})
	if err := h1.AddReservedPrefixes("/reports/admin"); err == nil {
		t.Error("AddReservedPrefixes(/reports/admin) accepted a surface on /reports/:id")
	}
	h2 := newSurfaceHost(t, Surface{Name: "summary", Screen: testScreen{"/reports/:id:int"}, Origins: []string{"https://customer.example"}})
	if err := h2.AddReservedPrefixes("/reports/admin"); err != nil {
		t.Errorf("AddReservedPrefixes(/reports/admin) beside /reports/:id:int: %v", err)
	}
}

func TestDynamicSurfaceReach(t *testing.T) {
	for route, c := range map[string]struct{ in, out []string }{
		"/reports/:id":          {[]string{"/reports/42", "/reports/42/export", "/reports/abc"}, []string{"/reports", "/reports/", "/reports-x/42", "/other/42"}},
		"/teams/{team}/summary": {[]string{"/teams/red/summary", "/teams/red/summary/rows"}, []string{"/teams/red", "/teams/red/other", "/teams//summary"}},
		"/reports/:id:int":      {[]string{"/reports/42", "/reports/42/export"}, []string{"/reports/abc", "/reports/abc/export", "/reports/4a"}},
		"/teams/{team:uuid}":    {[]string{"/teams/0f8fad5b-d9cb-469f-a165-70867728950e"}, []string{"/teams/red", "/teams/red/x"}},
		"/files/{p...}":         {[]string{"/files/a", "/files/a/b/c"}, []string{"/files", "/files/", "/filesx/a"}},
	} {
		h := newSurfaceHost(t, Surface{Name: "s", Screen: testScreen{route}, Origins: []string{"https://customer.example"}})
		s, _ := h.Lookup("s")
		assertMayReach(t, s, route, c.in, c.out)
	}
}

func TestRouteWithinRefusesEmptySegment(t *testing.T) {
	for pattern, p := range map[string]string{
		"/reports/:id":        "/reports//export",
		"/teams/{team}/x":     "/teams//x",
		"/files/{p...}":       "/files/",
		"/reports/:id/export": "/reports/42",
	} {
		if routeWithin(pattern, p) {
			t.Errorf("routeWithin(%q, %q) = true, want false", pattern, p)
		}
	}
}

func TestNoSurfaceRendersSlashContent(t *testing.T) {
	for _, route := range []string{"/:slug", "/:slug:alpha", "/:c:alnum", "/{p...}", "/:p*", "/:id:int", "/:id:uuid"} {
		host, err := New(Config{
			Surfaces:  []Surface{{Name: "s", Screen: testScreen{route}, Origins: []string{"https://customer.example"}}},
			BurnStore: NewMemoryBurnStore(),
		})
		if err != nil {
			continue
		}
		if s, _ := host.Lookup("s"); routeWithin(s.Path(), "/content") {
			t.Errorf("New(%q) accepted a surface that renders /content", route)
		}
	}
}

func TestRoutesOverlapEitherWay(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"/reports/:id:int", "/reports/admin", false},
		{"/reports/admin", "/reports/:id:int", false},
		{"/reports/:id:int", "/reports/7", true},
		{"/reports/7", "/reports/:id:int", true},
		{"/reports/:id", "/reports/admin", true},
		{"/reports/:id:int", "/reports/:slug:alpha", true},
	} {
		if got := routesOverlap(c.a, c.b); got != c.want {
			t.Errorf("routesOverlap(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestEmbedAcceptsLiteralBraceRoutes(t *testing.T) {
	for _, route := range []string{"/reports/rev{1}", "/reports/{}", "/reports/a:b"} {
		t.Run(route, func(t *testing.T) {
			application := app.NewApp("literal")
			screen := app.NewScreen(route, app.NewContextComponent(func(context.Context) render.HTML { return "static" }))
			application.RegisterScreen(screen, nil)
			if got, params, ok := application.Router.Resolve(route); !ok || got != screen || len(params) != 0 {
				t.Fatalf("router does not treat %q as static: ok=%v params=%v", route, ok, params)
			}
			if _, _, ok := application.Router.Resolve("/reports/other"); ok {
				t.Fatalf("router matched /reports/other against %q", route)
			}
			h := newSurfaceHost(t, Surface{Name: "literal", Screen: screen, Origins: []string{"https://customer.example"}})
			if s, _ := h.Lookup("literal"); s.Dynamic() || s.MayReach("/reports/other") {
				t.Errorf("literal route %q treated as pattern: Dynamic=%v", route, s.Dynamic())
			}
		})
	}
}

func TestSurfaceCarriesAScreenNotAPath(t *testing.T) {
	for _, tc := range []struct {
		name    string
		screen  Screen
		wantErr string
	}{
		{"nil screen is a boot error", nil, "Screen is required"},
		{"root route reaches the whole app", testScreen{"/"}, "whole app"},
		{"reserved prefix is rejected", testScreen{"/auth"}, "covers"},
		{"another reserved prefix", testScreen{"/admin"}, "covers"},
		{"relative route is rejected", testScreen{"reports"}, "absolute app route"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := newSurfaceErr(Surface{Name: "reports", Screen: tc.screen, Origins: []string{"https://acme.example"}})
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("New(%s) = %v, want error mentioning %q", tc.name, err, tc.wantErr)
			}
		})
	}
}

func TestSurfaceScreenRouteIsResolvedAndReachable(t *testing.T) {
	h := newSurfaceHost(t, Surface{Name: "reports", Screen: testScreen{"/reports/"}, Origins: []string{"https://acme.example"}})
	s, ok := h.Lookup("reports")
	if !ok {
		t.Fatal("Lookup(reports) miss")
	}
	if s.Path() != "/reports" {
		t.Fatalf("Path() = %q, want /reports", s.Path())
	}
	assertMayReach(t, s, "reports", []string{"/reports/42"}, []string{"/reports-archive"})
	if s.Screen == nil || s.Screen.RoutePath() != "/reports/" {
		t.Errorf("Screen = %v, want retained screen with RoutePath /reports/", s.Screen)
	}
}

func TestWidgetReachNeedsTheHook(t *testing.T) {
	get := func(h *Host, p string) (int, bool) {
		rec, pr := serveGrant(h, http.MethodGet, "/", grantFor(t, h), func(r *http.Request) { r.URL.Path = p })
		return rec.Code, pr.reached
	}
	if code, reached := get(middlewareHost(t), "/core-ui/widget/w/state"); code != http.StatusForbidden || reached {
		t.Errorf("no hook: status=%d reached=%v, want 403", code, reached)
	}
	var asked []string
	hooked := middlewareHost(t)
	hooked.SetWidgetReach(func(name, surfacePath string) bool {
		asked = append(asked, name+"@"+surfacePath)
		return name != "v"
	})
	if code, reached := get(hooked, "/core-ui/widget/w/state"); code != http.StatusOK || !reached {
		t.Errorf("hooked widget: status=%d reached=%v, want 200", code, reached)
	}
	for _, p := range []string{
		"/core-ui/widget/v/state", "/core-ui/widget/w/rpc", "/core-ui/widget/v/../w/state",
		"/core-ui/widget/w", "/core-ui/widget//state", "/core-ui/widget/w/state/",
		"/state", "/w/state", "/other/widget/w/state",
	} {
		if code, reached := get(hooked, p); code == http.StatusOK || reached {
			t.Errorf("%s: status=%d reached=%v, want refusal", p, code, reached)
		}
	}
	if len(asked) < 1 || asked[0] != "w@"+hooked.surfaces["dashboard"].path {
		t.Errorf("hook calls %q, want first to name w on surface path", asked)
	}
}

func TestGrantRuntimeReachIsAllowlist(t *testing.T) {
	h := middlewareHost(t)
	for _, ok := range []string{
		"/__gofastr/action", "/__gofastr/sse", "/__gofastr/runtime.js",
		"/__gofastr/widgets", "/__gofastr/widget/dashboard-table",
		"/__gofastr/comp/ui/card.css", "/__gofastr/runtime/signals.js",
		"/__gofastr/embed-refresh", "/__gofastr/embed/dashboard/content",
	} {
		if code, reached := grantStatus(t, h, ok); !reached {
			t.Errorf("%s answered %d; expected allowlisted runtime endpoint", ok, code)
		}
	}
	for _, denied := range []string{
		"/__gofastr/rtc", "/__gofastr/rtc/room", "/__gofastr/desktop/manifest.json",
		"/__gofastr/plugin/host/pluginhost.js", "/__gofastr/t/vendor",
		"/__gofastr/session", "/__gofastr/private", "/__gofastr/actionx", "/__gofastr/widgetsx",
	} {
		if code, reached := grantStatus(t, h, denied); reached || code != http.StatusForbidden {
			t.Errorf("%s answered %d (reached=%v), want 403", denied, code, reached)
		}
	}
}

func TestGrantRefusedAtReservedPrefix(t *testing.T) {
	h := middlewareHost(t)
	if err := h.AddReservedPrefixes("/__gofastr/widget/private", "/__gofastr/rtc"); err != nil {
		t.Fatalf("AddReservedPrefixes: %v", err)
	}
	for _, p := range []string{"/__gofastr/widget/private", "/__gofastr/widget/private/x", "/__gofastr/rtc"} {
		if code, reached := grantStatus(t, h, p); reached || code != http.StatusForbidden {
			t.Errorf("%s answered %d (reached=%v), want 403", p, code, reached)
		}
	}
	if _, reached := grantStatus(t, h, "/__gofastr/widget/public"); !reached {
		t.Error("sibling of reserved prefix was refused")
	}
}

func TestSweepEmbedSurfaceNameIsBounded(t *testing.T) {
	mk := func(name string) error {
		return newSurfaceErr(Surface{Name: name, Screen: testScreen{"/d"}, Origins: []string{"https://acme.com"}})
	}
	if err := mk(strings.Repeat("a", 64)); err != nil {
		t.Fatalf("64-byte name: %v", err)
	}
	if err := mk(strings.Repeat("a", 65)); err == nil {
		t.Fatal("65-byte surface name booted")
	}
}

type countingStore struct {
	BurnStore
	burns atomic.Int32
}

func (s *countingStore) Burn(ctx context.Context, id, grant string, expires time.Time) (string, bool, error) {
	s.burns.Add(1)
	return s.BurnStore.Burn(ctx, id, grant, expires)
}

func TestSweepEmbedUnverifiedNonceNeverReachesTheStore(t *testing.T) {
	store := &countingStore{BurnStore: NewMemoryBurnStore()}
	h := testHost(t, func(c *Config) { c.BurnStore = store })
	forged, err := MintNonce([]byte("not-the-host-key-not-the-host-k"), "dashboard", "u-1", "https://acme.com", nil, time.Minute, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, tok := range []string{"", "garbage", NoncePrefix + "e30.AAAA", forged} {
		if _, err := h.Exchange(context.Background(), tok, "https://acme.com"); err == nil {
			t.Fatalf("Exchange(%q) succeeded", tok)
		}
	}
	if n := store.burns.Load(); n != 0 {
		t.Fatalf("%d unverified nonce(s) reached the burn store", n)
	}
}

func TestSweepEmbedMiddlewareWithoutKeysAnswers503(t *testing.T) {
	h, err := New(Config{
		Surfaces:  []Surface{{Name: "dashboard", Screen: testScreen{"/embed/dashboard"}, Origins: []string{"https://acme.com"}}},
		BurnStore: NewMemoryBurnStore(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec, p := serveGrant(h, http.MethodGet, "/embed/dashboard", "emg_anything.x", nil); rec.Code != http.StatusServiceUnavailable || p.reached {
		t.Fatalf("keyless host answered %d (reached=%v), want 503", rec.Code, p.reached)
	}
}

func TestSweepEmbedWithGrantHoldsOnlyItsScopes(t *testing.T) {
	held, ok := access.HeldScopes(WithGrant(context.Background(), Grant{Surface: "s", Origin: "https://a.com", Scopes: []string{"read"}}))
	if !ok || len(held) != 1 || string(held[0]) != "read" {
		t.Fatalf("held scopes = %v, %v; want [read]", held, ok)
	}
	if _, ok := access.HeldScopes(WithGrant(context.Background(), Grant{Surface: "s", Origin: "https://a.com"})); !ok {
		t.Fatal("grant with no scopes left request unrestricted")
	}
}

func TestSweepEmbedIdenticalGrantReplayIsAReplay(t *testing.T) {
	eachBurnStore(t, func(t *testing.T, s BurnStore) {
		exp := time.Now().Add(time.Hour)
		if _, replay := mustBurn(t, s, "n1", "same", exp); replay {
			t.Fatal("first burn reported replay")
		}
		if got, replay := mustBurn(t, s, "n1", "same", exp); !replay || got != "same" {
			t.Fatalf("second burn = %q (replay=%v), want stored grant as replay", got, replay)
		}
	})
}

type vanishingExec struct {
	*sql.DB
	table  string
	vanish bool
}

type noRowsAffected struct{ sql.Result }

func (noRowsAffected) RowsAffected() (int64, error) { return 0, errors.New("unsupported") }

func (e *vanishingExec) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	res, err := e.DB.ExecContext(ctx, q, args...)
	if err != nil || !strings.HasPrefix(q, "INSERT") {
		return res, err
	}
	if e.vanish {
		if _, err := e.DB.ExecContext(ctx, `DELETE FROM `+e.table); err != nil {
			return nil, err
		}
	}
	return noRowsAffected{res}, nil
}

func TestSweepEmbedSQLBurnWithoutRowsAffected(t *testing.T) {
	base := newSQLiteBurnStore(t)
	raw := base.db.(*sql.DB)
	keep := &SQLBurnStore{db: &vanishingExec{DB: raw, table: base.table}, table: base.table}
	if got, _ := mustBurn(t, keep, "n1", "grant-1", time.Now().Add(time.Hour)); got != "grant-1" {
		t.Fatalf("claim = %q, want grant-1", got)
	}
	if got, replay := mustBurn(t, keep, "n1", "grant-2", time.Now().Add(time.Hour)); got != "grant-1" || !replay {
		t.Fatalf("replay = %q, %v; want grant-1 as replay", got, replay)
	}
	gone := &SQLBurnStore{db: &vanishingExec{DB: raw, table: base.table, vanish: true}, table: base.table}
	if got, replay := mustBurn(t, gone, "n2", "grant-3", time.Now().Add(time.Hour)); got != "" || !replay {
		t.Fatalf("vanished row = %q, replay=%v; want spent", got, replay)
	}
}

func TestSweepEmbedReplayReportsTheStoredExpiry(t *testing.T) {
	h := testHost(t)
	start := time.Now()
	h.now = func() time.Time { return start }
	tok := mustMintNonce(t, h, "dashboard", "u-1", "https://acme.com", nil)
	first := mustExchange(t, h, tok, "https://acme.com")
	h.now = func() time.Time { return start.Add(5 * time.Second) }
	again := mustExchange(t, h, tok, "https://acme.com")
	if !again.Replay || !again.Expires.Equal(first.Expires) {
		t.Fatalf("replay = %+v, want stored expiry %v", again, first.Expires)
	}
}

func TestSweepEmbedLiveCredentialsFollowTheConfig(t *testing.T) {
	store := NewMemoryBurnStore()
	h := testHost(t, func(c *Config) { c.BurnStore = store })
	tok := mustMintNonce(t, h, "dashboard", "u-1", "https://acme.com", nil)
	res := mustExchange(t, h, tok, "https://acme.com")
	delisted := testHost(t, func(c *Config) {
		c.BurnStore = store
		c.Surfaces[0].Origins = []string{"https://other.example"}
	})
	delisted.now = func() time.Time { return time.Now().Add(90 * time.Second) }
	if got, err := delisted.Exchange(context.Background(), tok, "https://acme.com"); err == nil || got.Grant != "" {
		t.Fatalf("expired nonce for de-listed origin got %+v", got)
	}
	gone := testHost(t, func(c *Config) { c.Surfaces[0].Name = "other" })
	if _, err := gone.VerifyGrant(context.Background(), res.Grant); err == nil {
		t.Fatal("grant for removed surface still verified")
	}
}

func TestSweepEmbedRefreshExpiryNeverPassesTheDeadline(t *testing.T) {
	h := testHost(t)
	now := time.Now()
	deadline := time.Unix(now.Add(time.Minute).Unix(), 0)
	tok, err := MintGrant(h.grantKey, Nonce{Surface: "dashboard", Subject: "u-1", Origin: "https://acme.com"}, 30*time.Second, deadline, now)
	if err != nil {
		t.Fatal(err)
	}
	next, err := h.Refresh(context.Background(), tok)
	if err != nil {
		t.Fatal(err)
	}
	if next.Expires.After(deadline) {
		t.Fatalf("refreshed expiry %v is past deadline %v", next.Expires, deadline)
	}
}

func TestSweepEmbedNormalizeOriginRefusesMalformedHosts(t *testing.T) {
	assertNormalizeErrs(t, []string{
		"https://acme.com:0", "https://acme.com:65536", "https://acme.com.",
		"https://" + strings.Repeat("a.", 126) + "com", "https://" + strings.Repeat("a", 64) + ".com",
		"https://-acme.com", "https://acme-.com",
	})
	if _, err := NormalizeOrigin("https://" + strings.Repeat("a", 63) + ".com:65535"); err != nil {
		t.Errorf("63-byte label on port 65535: %v", err)
	}
}

func TestSweepEmbedOneBadSourceOriginFailsTheCustomer(t *testing.T) {
	src := &stubOriginSource{byCustomer: map[string][]string{"acme": {"https://acme.com", "https://*.acme.com"}}}
	if got, err := ResolveCustomerOrigins(context.Background(), src, "reports", "acme"); err == nil {
		t.Fatalf("list with one invalid origin served %v", got)
	}
}

func TestSweepEmbedEmptyTenantInstallsNoTenant(t *testing.T) {
	h := testHost(t, func(c *Config) { c.ResolveTenant = func(context.Context, string) (string, error) { return "", nil } })
	if _, has := handler.GetTenant(captureGrantCtx(t, h, "/embed/dashboard", grantFor(t, h))); has {
		t.Fatal("empty resolved tenant was installed as a tenant")
	}
}

func TestSweepEmbedEveryFrameworkPrefixIsReserved(t *testing.T) {
	for _, p := range []string{"/mcp", "/openapi.json", "/api/docs", "/api/llm.md", "/.debug", "/auth", "/admin", "/print", "/semantic", "/metrics"} {
		if err := newSurfaceErr(Surface{Name: "d", Screen: testScreen{"/d"}, Origins: []string{"https://acme.com"}, Reach: []string{p}}); err == nil {
			t.Errorf("Reach %q booted", p)
		}
	}
}

func TestSweepEmbedAddReservedPrefixesChecksReach(t *testing.T) {
	h := testHost(t, func(c *Config) { c.Surfaces[0].Reach = []string{"/back-office/api"} })
	if err := h.AddReservedPrefixes("/back-office"); err == nil {
		t.Fatal("AddReservedPrefixes accepted a prefix a Reach entry sits under")
	}
}

func TestSweepEmbedVerifyGrantRequiresAnOrigin(t *testing.T) {
	now := time.Now()
	for _, c := range []grantClaims{
		{Surface: "dashboard", Expires: now.Add(time.Hour).Unix(), Deadline: now.Add(2 * time.Hour).Unix()},
		{Origin: "https://acme.com", Expires: now.Add(time.Hour).Unix(), Deadline: now.Add(2 * time.Hour).Unix()},
	} {
		tok, err := sign(GrantPrefix, testGrantKey, c)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyGrant(testGrantKey, tok, now); !errors.Is(err, ErrMalformed) {
			t.Errorf("grant %+v verified with err %v, want ErrMalformed", c, err)
		}
	}
}

func TestSweepEmbedCSRFExemptReadsAnEmptyMethodAsGET(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, SurfacePrefix+"dashboard", nil)
	r.Method = ""
	if !CSRFExempt(r) {
		t.Fatal("empty method was not exempt under surface prefix")
	}
}

func TestSweepEmbedMayReachCleansADirectCallersPath(t *testing.T) {
	s, _ := testHost(t).Lookup("dashboard")
	assertMayReach(t, s, "dashboard", nil, []string{"/embed/dashboard/../../admin/users", "/api/posts/../../admin"})
}

func TestSweepEmbedCSRFExemptJudgesTheCleanedPath(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.URL.Path = SurfacePrefix + "../../admin/delete"
	if CSRFExempt(r) {
		t.Fatal("traversal out of surface prefix was exempt")
	}
}

func TestSweepEmbedReachCoveringAReservedPrefixFailsBoot(t *testing.T) {
	if err := newSurfaceErr(Surface{Name: "d", Screen: testScreen{"/d"}, Origins: []string{"https://acme.com"}, Reach: []string{"/api"}}); err == nil {
		t.Fatal(`Reach "/api", which covers /api/docs, booted`)
	}
}
