package uihost

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	stdhtml "html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	fembed "github.com/DonaldMurillo/gofastr/framework/embed"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

// Registers at init so the frozen host catalog includes a theme-reading component style.
var r3ThemeProbeStyle = registry.RegisterStyle("r3themeprobe", func(th style.Theme) string {
	return ".r3themeprobe{color:" + th.Colors.Primary.Value + "}"
})

func wantExactAncestors(t *testing.T, csp string, want ...string) string {
	t.Helper()
	ancestors := frameAncestorsOf(t, csp)
	wantContains(t, ancestors, want...)
	wantAbsent(t, ancestors, "'none'", "*")
	return ancestors
}

func wantAncestorsNone(t *testing.T, f embedFixture, path string) {
	t.Helper()
	wantEqual(t, frameAncestorsOf(t, f.get(t, path).Header().Get("Content-Security-Policy")), "frame-ancestors 'none'", path)
}

func themedShell(t *testing.T, f embedFixture, surface, token, val string) string {
	t.Helper()
	return f.get(t, "/__gofastr/embed/"+surface+"?theme="+embedThemeParam(t, map[string]string{token: val})).Body.String()
}

// tamperSignature flips one decoded HMAC byte so verification always fails (avoids base64 slack bits).
func tamperSignature(t *testing.T, token string) string {
	t.Helper()
	dot := strings.LastIndex(token, ".")
	if dot < 0 {
		t.Fatalf("token has no signature separator: %q", token)
	}
	sig, err := base64.RawURLEncoding.DecodeString(token[dot+1:])
	if err != nil || len(sig) == 0 {
		t.Fatalf("decode signature: %v", err)
	}
	sig[0] ^= 0x01
	return token[:dot+1] + base64.RawURLEncoding.EncodeToString(sig)
}

// ---------------------------------------------------------------------------
// Framing, shell, cookies, exchange, content, refresh
// ---------------------------------------------------------------------------

func TestEmbedShellFramingHeaders(t *testing.T) {
	rec := newEmbedFixture(t).get(t, "/__gofastr/embed/reports")
	wantStatus(t, rec, http.StatusOK)
	wantExactAncestors(t, rec.Header().Get("Content-Security-Policy"), embedTestOrigin, embedTestOrigin2)
	wantHeader(t, rec, "X-Frame-Options", "")
	wantHeader(t, rec, "Cross-Origin-Resource-Policy", "cross-origin")
}

func TestEmbedShellFramingIsPerSurface(t *testing.T) {
	rec := newEmbedFixture(t).get(t, "/__gofastr/embed/other")
	wantAbsent(t, rec.Header().Get("Content-Security-Policy"), embedTestOrigin2)
}

func TestEmbedShellCarriesRuntimeAndConfig(t *testing.T) {
	body := newEmbedFixture(t).get(t, "/__gofastr/embed/reports").Body.String()
	wantContains(t, body, `<meta name="gofastr-embed"`, `id="gofastr-embed-root"`, embedRuntimePath, `content="noindex, nofollow"`)
	wantAbsent(t, body, `"/__gofastr/runtime.js"`, "viewer:")
}

func TestEmbedShellCarriesTheComponentCatalog(t *testing.T) {
	body := newEmbedFixture(t).get(t, "/__gofastr/embed/reports").Body.String()
	wantContains(t, body, `id="gofastr-catalog"`, `id="gofastr-runtime-modules"`)
}

func TestEmbedUnknownSurfaceIs404(t *testing.T) {
	f := newEmbedFixture(t)
	for _, path := range []string{"/__gofastr/embed/nope", "/__gofastr/embed/nope/content"} {
		wantStatus(t, f.get(t, path), http.StatusNotFound)
	}
}

func TestEmbedRoutesAbsentWithoutConfig(t *testing.T) {
	a := app.NewApp("No Embed")
	a.RegisterScreen(app.NewScreen("/", &embedSubjectComp{}).WithTitle("Home"), nil)
	ds := New(a)
	for _, path := range []string{"/__gofastr/embed.js", "/__gofastr/embed-runtime.js", "/__gofastr/embed/reports"} {
		if rec := get(ds, path); rec.Code == http.StatusOK {
			t.Errorf("%s answered 200 without embed host", path)
		}
	}
}

func TestEmbedIgnoresSessionCookie(t *testing.T) {
	f := newEmbedFixture(t)
	withCookie := withEmbedSessionCookies(f.host.CreateSession().Token)
	wantStatus(t, f.get(t, "/__gofastr/embed/reports/content", withCookie), http.StatusUnauthorized)

	grant := f.grantFor(t, "reports")
	rec := f.getWithGrant(t, "/__gofastr/embed/reports/content", grant, withCookie)
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec.Body.String(), "viewer:user-7", "cookie:none")

	for _, path := range []string{"/__gofastr/embed/reports", "/__gofastr/embed/reports/content"} {
		wantHeader(t, f.getWithGrant(t, path, grant, withCookie), "Set-Cookie", "")
	}
}

func TestEmbedExchangeRejectsGET(t *testing.T) {
	f := newEmbedFixture(t)
	for _, path := range []string{"/__gofastr/embed-exchange", "/__gofastr/embed-refresh"} {
		wantStatus(t, f.get(t, path), http.StatusMethodNotAllowed)
	}
}

func TestEmbedExchangeIsIdempotent(t *testing.T) {
	f := newEmbedFixture(t)
	nonce := f.mintNonce(t, "reports", "user-7", embedTestOrigin)
	first, second := f.exchange(t, nonce, embedTestOrigin), f.exchange(t, nonce, embedTestOrigin)
	wantStatus(t, first, http.StatusOK)
	wantStatus(t, second, http.StatusOK)
	g1, _ := decodeEmbedGrant(t, first)
	g2, _ := decodeEmbedGrant(t, second)
	wantEqual(t, g1, g2, "idempotent grant")
	wantHeader(t, first, "Cache-Control", "no-store")
}

func TestEmbedExchangeFailuresAreIndistinguishable(t *testing.T) {
	f := newEmbedFixture(t)
	good := f.mintNonce(t, "reports", "user-7", embedTestOrigin)

	spentFixture := newEmbedFixture(t, func(c *fembed.Config) { c.GrantTTL = 20 * time.Millisecond })
	spent := spentFixture.mintNonce(t, "reports", "user-7", embedTestOrigin)
	if _, err := spentFixture.embed.Exchange(context.Background(), spent, embedTestOrigin); err != nil {
		t.Fatalf("pre-spend: %v", err)
	}
	time.Sleep(50 * time.Millisecond)

	var bodies []string
	for _, c := range []struct {
		name   string
		target embedFixture
		token  string
		origin string
	}{
		{"garbage", f, "not-a-token", embedTestOrigin},
		{"wrong prefix", f, "emg_" + strings.TrimPrefix(good, "emb_"), embedTestOrigin},
		{"tampered", f, tamperSignature(t, good), embedTestOrigin},
		{"wrong framed origin", f, good, "https://evil.example"},
		{"already used", spentFixture, spent, embedTestOrigin},
	} {
		rec := c.target.exchange(t, c.token, c.origin)
		wantEqual(t, rec.Code, http.StatusUnauthorized, c.name)
		bodies = append(bodies, rec.Body.String())
	}
	for i := 1; i < len(bodies); i++ {
		wantEqual(t, bodies[i], bodies[0], "indistinguishable rejection body")
	}
}

func TestEmbedContentRequiresAGrant(t *testing.T) {
	f := newEmbedFixture(t)
	wantStatus(t, f.get(t, "/__gofastr/embed/reports/content"), http.StatusUnauthorized)
	nonce := f.mintNonce(t, "reports", "user-7", embedTestOrigin)
	wantStatus(t, f.getWithGrant(t, "/__gofastr/embed/reports/content", nonce), http.StatusUnauthorized)
}

func TestEmbedContentRejectsCrossSurfaceGrant(t *testing.T) {
	f := newEmbedFixture(t)
	grant := f.grantFor(t, "reports")
	rec := f.getWithGrant(t, "/__gofastr/embed/other/content", grant)
	wantStatus(t, rec, http.StatusNotFound)
	unknown := f.getWithGrant(t, "/__gofastr/embed/no-such-thing/content", grant)
	wantEqual(t, unknown.Code, rec.Code, "status")
	wantEqual(t, unknown.Body.String(), rec.Body.String(), "body")
}

func TestEmbedContentIsChromeLessAndUncacheable(t *testing.T) {
	rec := newEmbedFixture(t).getReportsContent(t)
	wantStatus(t, rec, http.StatusOK)
	body := rec.Body.String()
	wantAbsent(t, body, "Test Header")
	wantEqual(t, strings.Count(body, "<main"), 1, "<main> landmark count")
	wantHeader(t, rec, "Cache-Control", "no-store")
}

func TestEmbedContentFailsClosedOnResolverError(t *testing.T) {
	f := newEmbedFixture(t, func(c *fembed.Config) {
		c.Resolve = func(context.Context, string) (any, error) { return nil, context.DeadlineExceeded }
	})
	rec := f.getReportsContent(t)
	wantStatus(t, rec, http.StatusForbidden)
	wantAbsent(t, rec.Body.String(), "viewer:")
}

func TestEmbedRefreshRollsTheGrantForward(t *testing.T) {
	f := newEmbedFixture(t)
	rec := f.do(t, http.MethodPost, "/__gofastr/embed-refresh", "", withEmbedGrant(f.grantFor(t, "reports")))
	wantStatus(t, rec, http.StatusOK)
	refreshed, exp := decodeEmbedGrant(t, rec)
	if refreshed == "" || exp <= 0 {
		t.Fatalf("unusable refreshed grant: grant=%q expires_in_ms=%d", refreshed, exp)
	}
	wantStatus(t, f.getWithGrant(t, "/__gofastr/embed/reports/content", refreshed), http.StatusOK)
	nonce := f.mintNonce(t, "reports", "user-7", embedTestOrigin)
	wantStatus(t, f.do(t, http.MethodPost, "/__gofastr/embed-refresh", "", withEmbedGrant(nonce)), http.StatusUnauthorized)
}

// ---------------------------------------------------------------------------
// Theme, assets, CSP, SSE, observer
// ---------------------------------------------------------------------------

func TestEmbedThemeAppliesOnlyAllowedTokens(t *testing.T) {
	f := newEmbedFixture(t)
	wantAbsent(t, f.get(t, "/__gofastr/embed/reports").Body.String(), "app.css?t=")
	wantContains(t, themedShell(t, f, "reports", "color-primary", "#123456"), "app.css?t=")
	wantAbsent(t, themedShell(t, f, "reports", "color-danger", "#ff0000"), "app.css?t=")
	wantAbsent(t, themedShell(t, f, "other", "color-primary", "#123456"), "app.css?t=")
}

func TestEmbedThemeVariantsAreCapped(t *testing.T) {
	f := newEmbedFixture(t)
	for _, hex := range []string{"#111111", "#222222", "#333333", "#444444"} {
		wantContains(t, themedShell(t, f, "reports", "color-primary", hex), "app.css?t=")
	}
	if got := f.host.ThemeVariantCount(); got > 2 {
		t.Fatalf("registry holds %d variants against cap of 2", got)
	}
}

func TestEmbedThemeCapDoesNotLockOutTheCustomer(t *testing.T) {
	f := newEmbedFixture(t)
	for i := range 32 {
		themedShell(t, f, "reports", "color-primary", fmt.Sprintf("#%06x", i+1))
	}
	wantContains(t, themedShell(t, f, "reports", "color-primary", "#ff6600"), "app.css?t=")
	if got := f.host.ThemeVariantCount(); got > 2 {
		t.Fatalf("registry grew to %d despite cap of 2", got)
	}
}

func TestEmbedThemeIgnoresMalformedInput(t *testing.T) {
	f := newEmbedFixture(t)
	for _, param := range []string{
		"not-base64!!",
		base64.RawURLEncoding.EncodeToString([]byte("{not json")),
		embedThemeParam(t, map[string]string{"color-primary": "red; --x:}"}),
		embedThemeParam(t, map[string]string{}),
	} {
		rec := f.get(t, "/__gofastr/embed/reports?theme="+param)
		wantEqual(t, rec.Code, http.StatusOK, "theme="+param)
		wantAbsent(t, rec.Body.String(), "app.css?t=")
	}
}

func TestEmbedThemeVariantCSSIsWellFormed(t *testing.T) {
	f := newEmbedFixture(t)
	body := themedShell(t, f, "reports", "color-primary", "#abcdef")
	_, after, ok := strings.Cut(body, "app.css?t=")
	if !ok {
		t.Fatalf("no variant link:\n%s", body)
	}
	css := get(f.host, "/__gofastr/app.css?t="+after[:strings.IndexByte(after, '"')]).Body.String()
	wantContains(t, css, "#abcdef")
	wantEqual(t, strings.Count(css, "{"), strings.Count(css, "}"), "balanced braces")
}

func TestEmbedLoaderIsCrossOriginReadable(t *testing.T) {
	rec := newEmbedFixture(t).get(t, "/__gofastr/embed.js")
	wantStatus(t, rec, http.StatusOK)
	wantHeader(t, rec, "Cross-Origin-Resource-Policy", "cross-origin")
	wantHeader(t, rec, "X-Content-Type-Options", "nosniff")
	wantContains(t, rec.Body.String(), "gofastr-embed/1")
}

func TestEmbedRuntimeIsServed(t *testing.T) {
	rec := newEmbedFixture(t).get(t, "/__gofastr/embed-runtime.js")
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec.Body.String(), "gofastr-embed/1")
}

func TestEmbedWithoutKeysRefuses(t *testing.T) {
	a := app.NewApp("Keyless")
	scr := app.NewScreen("/reports", &embedSubjectComp{}).WithTitle("Reports")
	a.RegisterScreen(scr, nil)
	eh, err := fembed.New(fembed.Config{
		Surfaces:  []fembed.Surface{{Name: "reports", Screen: scr, Origins: []string{embedTestOrigin}}},
		BurnStore: fembed.NewMemoryBurnStore(),
	})
	if err != nil {
		t.Fatalf("embed.New: %v", err)
	}
	ds := New(a, WithEmbed(eh))
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/__gofastr/embed-exchange"},
		{http.MethodPost, "/__gofastr/embed-refresh"},
		{http.MethodGet, "/__gofastr/embed/reports/content"},
		{http.MethodGet, "/__gofastr/embed/reports"},
	} {
		rec := serveBody(ds, tc.method, tc.path, "{}", "Content-Type", "application/json")
		wantEqual(t, rec.Code, http.StatusServiceUnavailable, tc.method+" "+tc.path)
	}
}

func TestEmbedContentIgnoresAMiddlewareInstalledUser(t *testing.T) {
	f := newEmbedFixture(t, func(c *fembed.Config) { c.Resolve = nil })
	req := httptest.NewRequest(http.MethodGet, "/__gofastr/embed/reports/content", nil)
	req.Header.Set(embedGrantHeader, f.grantFor(t, "reports"))
	rec := serveReq(f.host, req.WithContext(handler.SetUser(req.Context(), "attacker-from-cookie")))
	wantStatus(t, rec, http.StatusOK)
	wantAbsent(t, rec.Body.String(), "attacker-from-cookie")
	wantContains(t, rec.Body.String(), "viewer:anonymous")
}

func TestEmbedThemeCapBoundsTheVariantRegistry(t *testing.T) {
	f := newEmbedFixture(t)
	for _, hex := range []string{"#111111", "#222222", "#333333", "#444444", "#555555", "#666666"} {
		themedShell(t, f, "reports", "color-primary", hex)
	}
	if registered := f.host.ThemeVariantCount(); registered > 2 {
		t.Fatalf("theme registry holds %d variants against cap of 2", registered)
	}
}

func TestEmbedThemeCapHoldsUnderConcurrency(t *testing.T) {
	const racers, maxSlots = 40, 2
	var state embedThemeState
	var admitted atomic.Int32
	var wg, reserved sync.WaitGroup
	start := make(chan struct{})
	reserved.Add(racers)

	for i := range racers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			param := fmt.Sprintf("theme-%d", i)
			<-start
			ok, _, _ := state.reserve("reports", param, maxSlots)
			reserved.Done()
			if !ok {
				return
			}
			admitted.Add(1)
			reserved.Wait()
			state.record("reports", param, "key-"+param)
		}(i)
	}
	close(start)
	wg.Wait()

	wantEqual(t, admitted.Load(), int32(maxSlots), "concurrent admitted themes")
	state.mu.Lock()
	held := len(state.resolved["reports"])
	state.mu.Unlock()
	wantEqual(t, held, maxSlots, "resolved cache entries")
}

func TestEmbedThemeRejectionsConsumeNothing(t *testing.T) {
	f := newEmbedFixture(t)
	for i := range 50 {
		bad := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("{not json %d", i)))
		f.get(t, "/__gofastr/embed/reports?theme="+bad)
	}
	cached, stamped := embedThemeCounts(f.host, "reports")
	wantEqual(t, cached, 0, "resolved entries")
	wantEqual(t, stamped, 0, "used entries")

	good := 0
	for _, hex := range []string{"#111111", "#222222"} {
		if strings.Contains(themedShell(t, f, "reports", "color-primary", hex), "app.css?t=") {
			good++
		}
	}
	wantEqual(t, good, 2, "valid themes after rejections")
}

func TestEmbedFramingKeepsTheRestOfTheCSP(t *testing.T) {
	csp := newEmbedFixture(t).get(t, "/__gofastr/embed/reports").Header().Get("Content-Security-Policy")
	wantContains(t, csp, "default-src", "img-src", "object-src", "form-action", "base-uri")
	wantEqual(t, strings.Count(csp, "frame-ancestors"), 1, "frame-ancestors count")
	wantAbsent(t, csp, "frame-ancestors 'none'")
}

func TestWithFrameAncestors(t *testing.T) {
	origins := []string{"https://a.example", "https://b.example"}
	for _, c := range []struct{ in, want string }{
		{"", "frame-ancestors https://a.example https://b.example"},
		{"default-src 'self'; frame-ancestors 'none'; img-src 'self' data:",
			"default-src 'self'; frame-ancestors https://a.example https://b.example; img-src 'self' data:"},
		{"default-src 'self'",
			"default-src 'self'; frame-ancestors https://a.example https://b.example"},
		{"default-src 'self'; Frame-Ancestors 'none'",
			"default-src 'self'; frame-ancestors https://a.example https://b.example"},
	} {
		wantEqual(t, withFrameAncestors(c.in, origins), c.want, c.in)
	}
}

func TestEmbedFramingKeepsEveryCSPField(t *testing.T) {
	rec := httptest.NewRecorder()
	h := rec.Header()
	h.Add("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
	h.Add("Content-Security-Policy", "frame-ancestors 'none', script-src 'none'")
	h.Add("Content-Security-Policy", "img-src 'self'")
	applyEmbedFraming(rec, []string{"https://a.example"})
	want := []string{
		"default-src 'self'; frame-ancestors https://a.example",
		"frame-ancestors https://a.example, script-src 'none'",
		"img-src 'self'",
	}
	if got := h.Values("Content-Security-Policy"); !slices.Equal(got, want) {
		t.Fatalf("CSP fields = %q, want %q", got, want)
	}
}

func TestEmbedFramingAddsDirectiveOnce(t *testing.T) {
	rec := httptest.NewRecorder()
	h := rec.Header()
	h.Add("Content-Security-Policy", "default-src 'self', img-src 'self'")
	h.Add("Content-Security-Policy", "script-src 'none'")
	applyEmbedFraming(rec, nil)
	want := []string{"default-src 'self'; frame-ancestors 'none', img-src 'self'", "script-src 'none'"}
	if got := h.Values("Content-Security-Policy"); !slices.Equal(got, want) {
		t.Fatalf("CSP fields = %q, want %q", got, want)
	}
	empty := httptest.NewRecorder()
	applyEmbedFraming(empty, []string{"https://a.example"})
	if v := empty.Header().Values("Content-Security-Policy"); !slices.Equal(v, []string{"frame-ancestors https://a.example"}) {
		t.Fatalf("no CSP: got %q", v)
	}
}

func TestEmbedAssetsAreNotLongCached(t *testing.T) {
	f := newEmbedFixture(t)
	for _, path := range []string{"/__gofastr/embed.js", "/__gofastr/embed-runtime.js", "/__gofastr/embed/reports"} {
		wantHeader(t, f.get(t, path), "Cache-Control", "no-cache")
	}
	wantHeader(t, f.getReportsContent(t), "Cache-Control", "no-store")
}

func TestEmbedGrantOpensTheWidgetCatalog(t *testing.T) {
	f := newEmbedFixture(t)
	if rec := f.get(t, "/__gofastr/widgets?page=/reports"); rec.Code == http.StatusOK {
		t.Fatal("widget catalog answered anonymous request")
	}
	wantStatus(t, f.getWithGrant(t, "/__gofastr/widgets?page=/reports", f.grantFor(t, "reports")), http.StatusOK)
	if bad := f.getWithGrant(t, "/__gofastr/widgets?page=/reports", "emg_forged.forged"); bad.Code == http.StatusOK {
		t.Fatal("widget catalog accepted forged grant")
	}
}

func TestEmbedGrantIsRefusedOnSSE(t *testing.T) {
	f := newEmbedFixture(t)
	grant := f.grantFor(t, "reports")
	sess := f.host.CreateSession()
	if sess.Token == "" || sess.ID == "" {
		t.Fatal("could not mint session")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/__gofastr/sse?session="+sess.ID, nil).WithContext(ctx)
	req.Header.Set(embedGrantHeader, grant)
	req.AddCookie(&http.Cookie{Name: sessionCookieSecureName, Value: sess.Token})
	rec := serveReq(f.host, req)
	wantStatus(t, rec, http.StatusUnauthorized)
	wantContains(t, rec.Body.String(), "EventSource", "data-cui-poll")
}

func TestEmbedShellAnnouncesTheSurfacePath(t *testing.T) {
	wantContains(t, newEmbedFixture(t).get(t, "/__gofastr/embed/reports").Body.String(), "&#34;path&#34;:&#34;/reports&#34;")
}

func TestEmbedStripsAuthHeaders(t *testing.T) {
	rec := newEmbedFixture(t).getReportsContent(t, func(req *http.Request) {
		req.Header.Set("Cookie", "session=ambient-session")
		req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("u:p")))
		req.Header.Set("X-API-Key", "ambient-key")
	})
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec.Body.String(), "cookie:none", "authorization:none", "x-api-key:none")
}

func TestContentFramingIsGrantOrigin(t *testing.T) {
	rec := newEmbedFixture(t).getReportsContent(t)
	wantStatus(t, rec, http.StatusOK)
	wantAbsent(t, wantExactAncestors(t, rec.Header().Get("Content-Security-Policy"), embedTestOrigin), embedTestOrigin2)
}

func TestObserverSeesAnEmbeddedScreen(t *testing.T) {
	f := newEmbedFixture(t)
	grant := f.grantFor(t, "reports")
	var seen []string
	SetObserver(func(pattern string) { seen = append(seen, pattern) })
	t.Cleanup(func() { SetObserver(nil) })
	f.getWithGrant(t, "/__gofastr/embed/reports/content", "forged")
	f.getWithGrant(t, "/__gofastr/embed/reports/content", grant)
	if want := []string{"/reports"}; !slices.Equal(seen, want) {
		t.Errorf("observed %q, want %q", seen, want)
	}
}

// ---------------------------------------------------------------------------
// Grant gating, widget scoping, theme reservation & waiting
// ---------------------------------------------------------------------------

func TestContentRenderExposesTheGrant(t *testing.T) {
	wantContains(t, newEmbedFixture(t).getReportsContent(t).Body.String(), "grant:present/reports/read")
}

func TestFirstPartyRenderHasNoGrant(t *testing.T) {
	wantContains(t, newEmbedFixture(t).get(t, "/reports").Body.String(), "grant:absent")
}

func TestEmbedRuntimeCarriesActions(t *testing.T) {
	f := newEmbedFixture(t)
	js := f.get(t, "/__gofastr/embed-runtime.js").Body.String()
	if f.host.GetActionJS() == "" {
		t.Fatal("fixture compiled no action JS")
	}
	wantContains(t, js, "G.register(", "embed-probe")
}

func TestActionsEndpointsAcceptAGrant(t *testing.T) {
	f := newEmbedFixture(t)
	rec := f.getWithGrant(t, "/__gofastr/actions.js", f.grantFor(t, "reports"))
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec.Body.String(), "G.register(")
	wantStatus(t, f.get(t, "/__gofastr/actions.js"), http.StatusUnauthorized)
}

func TestGrantSatisfiesTheWidgetSessionCheck(t *testing.T) {
	ran := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	scratch := router.New()
	widget.Mount(scratch, &widget.Definition{Name: "r3gate-mine", Routes: widgetOnlyRoute("/reports"), RequireSession: true,
		RPCs: []widget.RPCEndpoint{{Method: http.MethodPost, Path: "/api/r3gate/mine", Handler: ran}}})
	widget.Mount(scratch, &widget.Definition{Name: "r3gate-theirs", Routes: widgetOnlyRoute("/admin"), RequireSession: true,
		RPCs: []widget.RPCEndpoint{{Method: http.MethodPost, Path: "/api/r3gate/theirs", Handler: ran}}})

	grant := newEmbedFixture(t).grantFor(t, "reports")
	wantEqual(t, serve(scratch, http.MethodGet, "/core-ui/widget/r3gate-mine/chrome", embedGrantHeader, grant).Code, http.StatusOK, "own chrome")
	wantEqual(t, serve(scratch, http.MethodPost, "/api/r3gate/mine", embedGrantHeader, grant).Code, http.StatusOK, "own rpc")
	wantEqual(t, serve(scratch, http.MethodGet, "/core-ui/widget/r3gate-theirs/chrome", embedGrantHeader, grant).Code, http.StatusForbidden, "other chrome")
	wantEqual(t, serve(scratch, http.MethodPost, "/api/r3gate/theirs", embedGrantHeader, grant).Code, http.StatusForbidden, "other rpc")
	wantEqual(t, serve(scratch, http.MethodPost, "/api/r3gate/mine").Code, http.StatusForbidden, "no credential")

	check := widget.SessionCheck()
	if check == nil {
		t.Fatal("no session predicate installed")
	}
	req := httptest.NewRequest(http.MethodGet, "/core-ui/widget/r3gate-mine/chrome", nil)
	req.Header.Set(embedGrantHeader, grant)
	if check(req) {
		t.Error("predicate took widget from URL of un-gated request")
	}
}

func TestWidgetCatalogIsScopedToTheGrantsSurface(t *testing.T) {
	scratch := router.New()
	widget.Mount(scratch, &widget.Definition{Name: "r2gate-reports", Routes: widgetOnlyRoute("/reports")})
	widget.Mount(scratch, &widget.Definition{Name: "r2gate-admin", Routes: widgetOnlyRoute("/admin")})

	f := newEmbedFixture(t)
	grant := f.grantFor(t, "reports")
	body := f.getWithGrant(t, "/__gofastr/widgets?page=/admin", grant).Body.String()
	wantAbsent(t, body, "r2gate-admin")
	wantContains(t, body, "r2gate-reports")
	wantAbsent(t, f.getWithGrant(t, "/__gofastr/widgets", grant).Body.String(), "r2gate-admin")
}

func TestRejectedThemesLeaveNoBookkeeping(t *testing.T) {
	f := newEmbedFixture(t)
	for _, bad := range []string{"!!!not-base64!!!", "bm90LWpzb24", "e30", strings.Repeat("A", 32<<10)} {
		f.get(t, "/__gofastr/embed/reports?theme="+bad)
	}
	for i := range 200 {
		f.get(t, "/__gofastr/embed/reports?theme=zzz"+strings.Repeat("q", i))
	}
	if resolved, used := embedThemeCounts(f.host, "reports"); resolved != 0 || used != 0 {
		t.Fatalf("rejected theme params retained: resolved=%d used=%d, want 0/0", resolved, used)
	}
}

func TestOversizeThemeCannotEvictARealTheme(t *testing.T) {
	f := newEmbedFixture(t)
	first := embedThemeParam(t, map[string]string{"color-primary": "#111111"})
	second := embedThemeParam(t, map[string]string{"color-primary": "#222222"})
	for _, param := range []string{first, second} {
		wantContains(t, f.get(t, "/__gofastr/embed/reports?theme="+param).Body.String(), "app.css?t=")
	}
	f.get(t, "/__gofastr/embed/reports?theme="+strings.Repeat("A", 64<<10))

	f.host.embedThemes.mu.Lock()
	var held []string
	for param := range f.host.embedThemes.resolved["reports"] {
		held = append(held, param)
	}
	f.host.embedThemes.mu.Unlock()

	wantEqual(t, len(held), 2, "held variant count")
	for _, want := range []string{first, second} {
		if !slices.Contains(held, want) {
			t.Errorf("real theme evicted by oversize param")
		}
	}
}

func TestExchangeIsIdempotentOnTheGrant(t *testing.T) {
	f := newEmbedFixture(t)
	nonce := f.mintNonce(t, "reports", "user-7", embedTestOrigin)
	first := f.exchange(t, nonce, embedTestOrigin)
	time.Sleep(1100 * time.Millisecond) // cross 1s boundary so re-mint would differ
	second := f.exchange(t, nonce, embedTestOrigin)
	wantStatus(t, first, http.StatusOK)
	wantStatus(t, second, http.StatusOK)
	g1, _ := decodeEmbedGrant(t, first)
	g2, _ := decodeEmbedGrant(t, second)
	wantEqual(t, g1, g2, "replayed grant")
}

func TestReserveDistinguishesDuplicateFromFull(t *testing.T) {
	var state embedThemeState
	if ok, _, dup := state.reserve("reports", "brand-a", 2); !ok || dup {
		t.Fatalf("first reserve: ok=%v dup=%v, want true/false", ok, dup)
	}
	if ok, _, dup := state.reserve("reports", "brand-a", 2); ok || !dup {
		t.Errorf("duplicate reserve: ok=%v dup=%v, want false/true", ok, dup)
	}
	state.reserve("reports", "brand-b", 2)
	if ok, _, dup := state.reserve("reports", "brand-c", 2); ok || dup {
		t.Errorf("full cap reserve: ok=%v dup=%v, want false/false", ok, dup)
	}
}

func TestEmbedComponentCSSFollowsTheCustomerTheme(t *testing.T) {
	f := newEmbedFixture(t)
	const customer = "#0d9488"
	shell := themedShell(t, f, "reports", "color-primary", customer)
	_, rest, ok := strings.Cut(shell, `id="gofastr-catalog"`)
	if !ok {
		t.Fatal("shell emitted no component catalog")
	}
	catalogJSON, _, _ := strings.Cut(rest, "</script>")
	_, catalogJSON, _ = strings.Cut(catalogJSON, ">")

	var catalog map[string]struct {
		StylePath string `json:"stylePath"`
		Version   string `json:"version"`
	}
	if err := json.Unmarshal([]byte(stdhtml.UnescapeString(catalogJSON)), &catalog); err != nil {
		t.Fatalf("catalog JSON: %v", err)
	}
	entry, ok := catalog["r3themeprobe"]
	if !ok {
		t.Fatal("probe component missing from catalog")
	}
	href := entry.StylePath
	if entry.Version != "" {
		sep := "?"
		if strings.Contains(href, "?") {
			sep = "&"
		}
		href += sep + "v=" + entry.Version
	}
	wantContains(t, f.get(t, href).Body.String(), customer)
}

func TestInFlightThemeIsNotAHit(t *testing.T) {
	var state embedThemeState
	if ok, _, _ := state.reserve("reports", "brand-a", 2); !ok {
		t.Fatal("first reserve refused")
	}
	if key, found := state.lookup("reports", "brand-a"); found {
		t.Fatalf("in-flight reservation reported hit (key=%q)", key)
	}
	state.record("reports", "brand-a", "variant-key")
	if key, found := state.lookup("reports", "brand-a"); !found || key != "variant-key" {
		t.Fatalf("lookup after record = %q, %v; want variant-key, true", key, found)
	}
}

func TestInvalidGrantDoesNotFallBackToASession(t *testing.T) {
	f := newEmbedFixture(t)
	rec := f.getWithGrant(t, "/__gofastr/actions.js", "emg_not-a-real-grant", withEmbedSessionCookies(f.host.CreateSession().Token))
	wantStatus(t, rec, http.StatusUnauthorized)
}

func TestServerActionRefusesAnEmbedGrant(t *testing.T) {
	f := newEmbedFixture(t)
	body := `{"componentId":"other","action":"embed-probe","params":{}}`
	if rec := f.do(t, http.MethodPost, "/__gofastr/action", body, withEmbedGrant(f.grantFor(t, "reports"))); rec.Code == http.StatusOK {
		t.Fatalf("embed grant invoked server action: %s", rec.Body.String())
	}
}

func TestRefusedGrantNeverFallsBackOnWidgetRoutes(t *testing.T) {
	scratch := router.New()
	widget.Mount(scratch, &widget.Definition{Name: "r4fall-admin", Routes: widgetOnlyRoute("/admin"), RequireSession: true})
	f := newEmbedFixture(t)
	withCookie := withEmbedSessionCookies(f.host.CreateSession().Token)
	withDeadGrant := withEmbedGrant("emg_expired-or-forged")

	wantStatus(t, f.get(t, "/__gofastr/widgets?page=/admin", withDeadGrant, withCookie), http.StatusUnauthorized)

	chrome := func(muts ...func(*http.Request)) int {
		req := httptest.NewRequest(http.MethodGet, "/core-ui/widget/r4fall-admin/chrome", nil)
		for _, m := range muts {
			m(req)
		}
		return serveReq(scratch, req).Code
	}
	wantEqual(t, chrome(withCookie), http.StatusOK, "cookie alone")
	wantEqual(t, chrome(withDeadGrant, withCookie), http.StatusForbidden, "dead grant + cookie")
}

func TestDuplicateThemeWaitsForTheOwner(t *testing.T) {
	var state embedThemeState
	if ok, _, _ := state.reserve("reports", "brand-a", 2); !ok {
		t.Fatal("first reserve refused")
	}
	go func() {
		time.Sleep(30 * time.Millisecond)
		state.record("reports", "brand-a", "variant-key")
	}()
	start := time.Now()
	if key, ok := state.waitFor("reports", "brand-a", 2*time.Second); !ok || key != "variant-key" {
		t.Fatalf("duplicate saw key=%q ok=%v; want variant-key, true", key, ok)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("duplicate waited %v (timed out instead of waking)", elapsed)
	}
}

func TestDuplicateGivesUpWhenTheOwnerFails(t *testing.T) {
	var state embedThemeState
	state.reserve("reports", "brand-b", 2)
	go func() {
		time.Sleep(20 * time.Millisecond)
		state.release("reports", "brand-b")
	}()
	start := time.Now()
	key, _ := state.waitFor("reports", "brand-b", 2*time.Second)
	wantEqual(t, key, "", "released key")
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("duplicate waited %v after owner released", elapsed)
	}
}

// ---------------------------------------------------------------------------
// OriginSource
// ---------------------------------------------------------------------------

type perCustomerSource struct {
	byCustomer map[string][]string
	fails      string
	err        error
	calls      atomic.Int32
}

func (s *perCustomerSource) Origins(_ context.Context, _, customer string) ([]string, error) {
	s.calls.Add(1)
	if s.err != nil && customer == s.fails {
		return nil, s.err
	}
	if os, ok := s.byCustomer[customer]; ok {
		return append([]string(nil), os...), nil
	}
	return nil, nil
}

func (s *perCustomerSource) Allows(_ context.Context, _, origin string) (bool, error) {
	if s.err != nil && s.fails == "*" {
		return false, s.err
	}
	for _, list := range s.byCustomer {
		if slices.Contains(list, origin) {
			return true, nil
		}
	}
	return false, nil
}

func originSourceFixture(t *testing.T, src fembed.OriginSource) embedFixture {
	t.Helper()
	return newEmbedFixture(t, func(cfg *fembed.Config) {
		cfg.Surfaces[0].Origins = []string{"https://acme.com", "https://shop.acme.com", "https://globex.com"}
		cfg.OriginSource = src
	})
}

func TestEmbedShellServesPerCustomerOrigins(t *testing.T) {
	f := originSourceFixture(t, &perCustomerSource{byCustomer: map[string][]string{
		"acme":   {"https://acme.com", "https://shop.acme.com"},
		"globex": {"https://globex.com"},
	}})
	for _, tc := range []struct {
		customer    string
		want        []string
		mustNotHave string
	}{
		{"acme", []string{"https://acme.com", "https://shop.acme.com"}, "https://globex.com"},
		{"globex", []string{"https://globex.com"}, "https://acme.com"},
	} {
		rec := f.get(t, "/__gofastr/embed/reports?customer="+tc.customer)
		wantStatus(t, rec, http.StatusOK)
		wantAbsent(t, wantExactAncestors(t, rec.Header().Get("Content-Security-Policy"), tc.want...), tc.mustNotHave)
	}
}

func TestEmbedShellPerCustomerLeakGrantsNoFraming(t *testing.T) {
	f := originSourceFixture(t, &perCustomerSource{byCustomer: map[string][]string{
		"acme": {"https://acme.com"}, "globex": {"https://globex.com"},
	}})
	ancestors := frameAncestorsOf(t, f.get(t, "/__gofastr/embed/reports?customer=globex").Header().Get("Content-Security-Policy"))
	wantContains(t, ancestors, "https://globex.com")
	wantAbsent(t, ancestors, "https://acme.com")
	if _, err := f.embed.MintNonce(context.Background(), "reports", "attacker", "https://evil.com", nil); err == nil {
		t.Fatal("minting for disallowed origin succeeded")
	}
}

func TestEmbedShellFailsClosedOnUnknownCustomer(t *testing.T) {
	f := originSourceFixture(t, &perCustomerSource{byCustomer: map[string][]string{"acme": {"https://acme.com"}}})
	wantAncestorsNone(t, f, "/__gofastr/embed/reports?customer=ghost")
}

func TestEmbedShellFailsClosedOnEmptyOrAbsentCustomerID(t *testing.T) {
	f := originSourceFixture(t, &perCustomerSource{byCustomer: map[string][]string{"acme": {"https://acme.com"}}})
	wantAncestorsNone(t, f, "/__gofastr/embed/reports?customer=")
	wantAncestorsNone(t, f, "/__gofastr/embed/reports")
}

func TestEmbedShellFailsClosedOnSourceError(t *testing.T) {
	f := originSourceFixture(t, &perCustomerSource{
		byCustomer: map[string][]string{"acme": {"https://acme.com"}},
		fails:      "acme",
		err:        errors.New("db down"),
	})
	wantAncestorsNone(t, f, "/__gofastr/embed/reports?customer=acme")
}

func TestEmbedShellStaticOriginsWhenNoSource(t *testing.T) {
	ancestors := frameAncestorsOf(t, newEmbedFixture(t).get(t, "/__gofastr/embed/reports?customer=acme").Header().Get("Content-Security-Policy"))
	wantContains(t, ancestors, embedTestOrigin, embedTestOrigin2)
}

// ---------------------------------------------------------------------------
// Dynamic path params
// ---------------------------------------------------------------------------

type embedParamComp struct{ name, value string }

func (c *embedParamComp) SetParams(p map[string]string) { c.value = p[c.name] }
func (c *embedParamComp) Render() render.HTML {
	return render.HTML("<p>" + c.name + ":" + stdhtml.EscapeString(c.value) + "</p>")
}

func newParamEmbedFixture(t *testing.T) embedFixture {
	t.Helper()
	a := app.NewApp("Embed Params")
	report := app.NewScreen("/reports/:id:int", &embedParamComp{name: "id"})
	edit := app.NewScreen("/reports/:id/edit", &embedParamComp{name: "id"})
	files := app.NewScreen("/files/{p...}", &embedParamComp{name: "p"})
	static := app.NewScreen("/static", &embedSubjectComp{})
	for _, s := range []*app.Screen{report, edit, files, static} {
		a.RegisterScreen(s, nil)
	}
	eh := newKeyedEmbedHost(t, fembed.Config{
		Surfaces: []fembed.Surface{
			{Name: "report", Screen: report, Origins: []string{embedTestOrigin}},
			{Name: "files", Screen: files, Origins: []string{embedTestOrigin}},
			{Name: "static", Screen: static, Origins: []string{embedTestOrigin}},
		},
		Resolve: func(_ context.Context, subject string) (any, error) { return subject, nil },
	})
	return embedFixture{host: New(a, WithEmbed(eh)), embed: eh, surface: "report"}
}

var embedCfgRe = regexp.MustCompile(`<meta name="gofastr-embed" content="([^"]*)">`)

func shellConfig(t *testing.T, body string) map[string]string {
	t.Helper()
	m := embedCfgRe.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("shell carries no gofastr-embed config:\n%s", body)
	}
	var cfg map[string]string
	if err := json.Unmarshal([]byte(stdhtml.UnescapeString(m[1])), &cfg); err != nil {
		t.Fatalf("decode shell config: %v", err)
	}
	return cfg
}

func assertEmbedShellConfig(t *testing.T, f embedFixture, shell, wantPath, wantContent string) {
	t.Helper()
	rec := f.get(t, shell)
	wantStatus(t, rec, http.StatusOK)
	cfg := shellConfig(t, rec.Body.String())
	wantEqual(t, cfg["path"], wantPath, shell+" path")
	wantEqual(t, cfg["content"], wantContent, shell+" content")
}

func assertEmbedContentOK(t *testing.T, f embedFixture, surface, query, want string) {
	t.Helper()
	rec := f.getWithGrant(t, "/__gofastr/embed/"+surface+"/content"+query, f.grantFor(t, surface))
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec.Body.String(), want)
}

func assertEmbedContent404(t *testing.T, f embedFixture, surface string, queries ...string) {
	t.Helper()
	for _, q := range queries {
		rec := f.getWithGrant(t, "/__gofastr/embed/"+surface+"/content"+q, f.grantFor(t, surface))
		wantEqual(t, rec.Code, http.StatusNotFound, surface+" content"+q)
	}
}

func TestEmbedSurfaceBindsPathParams(t *testing.T) {
	f := newParamEmbedFixture(t)
	assertEmbedShellConfig(t, f, "/__gofastr/embed/report/reports/42", "/reports/42", "/__gofastr/embed/report/content?path=%2Freports%2F42")
	assertEmbedShellConfig(t, f, "/__gofastr/embed/files/files/a/b", "/files/a/b", "/__gofastr/embed/files/content?path=%2Ffiles%2Fa%2Fb")
	assertEmbedShellConfig(t, f, "/__gofastr/embed/static", "/static", "/__gofastr/embed/static/content")

	for _, shell := range []string{
		"/__gofastr/embed/report", "/__gofastr/embed/report/reports/abc",
		"/__gofastr/embed/report/reports/42/edit", "/__gofastr/embed/report/other",
		"/__gofastr/embed/report/reports/4%2F2", "/__gofastr/embed/files/files/a%2Fb",
		"/__gofastr/embed/files/files/a%5Cb", "/__gofastr/embed/files/files/%2E%2E/x",
		"/__gofastr/embed/static/static",
	} {
		wantEqual(t, f.get(t, shell).Code, http.StatusNotFound, "GET "+shell)
	}

	assertEmbedContentOK(t, f, "report", "?path=%2Freports%2F42", "<p>id:42</p>")
	assertEmbedContentOK(t, f, "report", "?path=%2Freports%2F7", "<p>id:7</p>")
	assertEmbedContentOK(t, f, "files", "?path=%2Ffiles%2Fa%2Fb", "<p>p:a/b</p>")
	assertEmbedContent404(t, f, "report", "", "?path=%2Freports%2Fabc", "?path=%2Freports%2F42%2Fedit", "?path=reports%2F42", "?path=%2Freports%2F..%2F42")
	assertEmbedContent404(t, f, "files", "?path=files%2Fa", "?path=%2Ffiles%2F%25zz", "?path=%2Ffiles%2Fa%252Fb", "?path=%2Ffiles%2F%252E%252E%2Fx")
	assertEmbedContent404(t, f, "static", "?path=%2Fstatic")
}

func TestEmbedDynamicCatalogUsesThePattern(t *testing.T) {
	widget.Mount(router.New(), widget.New("dynrep-section").PagesPrefix("/reports/").Definition())
	widget.Mount(router.New(), widget.New("dynrep-admin").Pages("/admin").Definition())
	f := newParamEmbedFixture(t)
	rec := f.getWithGrant(t, "/__gofastr/widgets?page=%2Fadmin", f.grantFor(t, "report"))
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec.Body.String(), `"dynrep-section"`)
	wantAbsent(t, rec.Body.String(), `"dynrep-admin"`)
}

// ---------------------------------------------------------------------------
// Policy, tenant isolation, theme size bound & wait, render-built child
// ---------------------------------------------------------------------------

func TestEmbedContentHonorsScreenPolicy(t *testing.T) {
	for _, tc := range []struct {
		name     string
		decision app.Decision
	}{
		{"block", app.Decision{Kind: app.DecisionBlock, Status: http.StatusForbidden}},
		{"redirect", app.Decision{Kind: app.DecisionRedirect, URL: "/onboarding"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := policyEmbedFixture(t, app.PolicyFunc(func(context.Context) app.Decision { return tc.decision })).getReportsContent(t)
			wantStatus(t, rec, http.StatusForbidden)
			wantAbsent(t, rec.Body.String(), "viewer:user-7")
		})
	}
}

func tenantFixture(t *testing.T, mutate ...func(*fembed.Config)) embedFixture {
	t.Helper()
	echo := fnComp(func(ctx context.Context) render.HTML {
		tid := tenant.GetTenantID(ctx)
		if tid == "" {
			tid = "NONE"
		}
		amb := "none"
		if v, ok := handler.GetTenant(ctx); ok && v != nil {
			amb = "present"
		}
		user := "anonymous"
		if u, ok := handler.GetUser(ctx); ok && u != nil {
			if s, ok := u.(string); ok {
				user = s
			} else {
				user = "non-string-user"
			}
		}
		return render.HTML("<p>tenant:" + tid + "</p><p>ambient:" + amb + "</p><p>user:" + user + "</p>")
	})
	return singleSurfaceEmbedFixture(t, "Embed Tenant Test", app.NewScreen("/reports", echo).WithTitle("Reports"), mutate...)
}

func TestEmbedContentInstallsTheResolvedTenant(t *testing.T) {
	f := tenantFixture(t, func(c *fembed.Config) {
		c.ResolveTenant = func(_ context.Context, subject string) (string, error) {
			wantEqual(t, subject, "user-7", "tenant resolver subject")
			return "tenant-of-user-7", nil
		}
	})
	rec := f.getReportsContent(t)
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec.Body.String(), "tenant:tenant-of-user-7")
}

func TestEmbedContentDoesNotInheritTheAmbientTenant(t *testing.T) {
	f := tenantFixture(t)
	req := httptest.NewRequest(http.MethodGet, "/__gofastr/embed/reports/content", nil)
	req.Header.Set(embedGrantHeader, f.grantFor(t, "reports"))
	ctx := tenant.SetTenantID(handler.SetTenant(req.Context(), "cookie-visitors-tenant"), "cookie-visitors-tenant")
	body := serveReq(f.host, req.WithContext(ctx)).Body.String()
	wantAbsent(t, body, "cookie-visitors-tenant")
	wantContains(t, body, "tenant:NONE", "ambient:none")
}

func TestEmbedContentFailsClosedWhenTheTenantDoesNotResolve(t *testing.T) {
	f := tenantFixture(t, func(c *fembed.Config) {
		c.ResolveTenant = func(context.Context, string) (string, error) { return "", context.DeadlineExceeded }
	})
	wantStatus(t, f.getReportsContent(t), http.StatusForbidden)
}

func TestEmbedContentDoesNotInstallATypedNilUser(t *testing.T) {
	type user struct{ ID string }
	f := tenantFixture(t, func(c *fembed.Config) {
		c.Resolve = func(context.Context, string) (any, error) { var u *user; return u, nil }
	})
	body := f.getReportsContent(t).Body.String()
	wantAbsent(t, body, "non-string-user")
	wantContains(t, body, "user:anonymous")
}

func TestResolveEmbedThemeRejectsADecodedPayloadPastTheByteBound(t *testing.T) {
	ds, surface := embedThemeSurface(t, 0, "color-primary")
	obj := map[string]string{"color-primary": "#ff0000"}
	seed, _ := json.Marshal(obj)
	if pad := 4200 - len(seed); pad > 0 {
		obj["padding"] = strings.Repeat("a", pad)
	}
	raw, _ := json.Marshal(obj)
	if len(raw) <= 4<<10 {
		t.Fatalf("setup: decoded %d <= 4096", len(raw))
	}
	encoded := base64.RawURLEncoding.EncodeToString(raw)
	if len(encoded) > maxEmbedThemeParam {
		t.Fatalf("setup: encoded %d > %d", len(encoded), maxEmbedThemeParam)
	}
	if key, ok := ds.resolveEmbedTheme(surface, encoded); ok {
		t.Fatalf("resolveEmbedTheme accepted >4 KiB decoded payload: key=%q", key)
	}
}

func TestEmbedThemeKeyWaitsForAnInFlightOwner(t *testing.T) {
	ds, surface := embedThemeSurface(t, 4, "color-primary")
	const param, ownerKey = "brand-A", "variant-owner"
	if ok, _, _ := ds.embedThemes.reserve("reports", param, 4); !ok {
		t.Fatal("owner reserve refused")
	}
	go func() {
		time.Sleep(40 * time.Millisecond)
		ds.embedThemes.record("reports", param, ownerKey)
	}()
	start := time.Now()
	wantEqual(t, ds.embedThemeKey(surface, param), ownerKey, "embedThemeKey")
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("embedThemeKey waited %v instead of waking", elapsed)
	}
}

type renderBuiltChildParent struct{}

func (renderBuiltChildParent) Render() render.HTML { return (&childActionComp{}).Render() }

func TestBootWalkCannotSeeRenderBuiltChild(t *testing.T) {
	host := buildEmbedGateHost(t, "embed render-built child",
		app.NewScreen("/reports", renderBuiltChildParent{}),
		app.NewScreen("/child-action", &childActionComp{}))
	got := panicFromMount(t, host)
	wantContains(t, host.GetActionJS(), `G._serverActionFor("child-action"`)
	if got != "" {
		t.Fatalf("boot walk unexpectedly caught render-built child: %s", got)
	}
}
