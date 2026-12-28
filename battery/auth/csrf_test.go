package auth

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/embed"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// ─── CSRF core middleware & masking ─────────────────────────────────────────

var (
	csrfValueRe     = regexp.MustCompile(`value="([^"]+)"`)
	browserVehicles = []string{"text/ping", "application/csp-report", "application/reports+json"}
)

func csrfOKHandler(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }

func mintCSRFCookie(t *testing.T, mw func(http.Handler) http.Handler) *http.Cookie {
	t.Helper()
	rec := serveReq(mw(http.HandlerFunc(csrfOKHandler)), http.MethodGet, "/", nil)
	wantCode(t, rec, http.StatusOK)
	return mustCookie(t, rec, CSRFCookieName)
}

func csrfValueAccepted(t *testing.T, cookie *http.Cookie, input string) bool {
	t.Helper()
	m := csrfValueRe.FindStringSubmatch(input)
	if m == nil {
		t.Fatalf("no value in %q", input)
	}
	rec := serveForm(CSRF()(http.HandlerFunc(csrfOKHandler)), "/save", url.Values{CSRFFormField: {m[1]}}, withCookie(cookie))
	return rec.Code == http.StatusOK
}

func csrfMaskedEquals(masked, want string) bool {
	rest, ok := strings.CutPrefix(masked, "m1.")
	if !ok {
		return masked == want
	}
	buf, err := base64.RawURLEncoding.DecodeString(rest)
	if err != nil || len(buf)%2 != 0 {
		return false
	}
	n := len(buf) / 2
	out := make([]byte, n)
	for i := range n {
		out[i] = buf[i] ^ buf[n+i]
	}
	return string(out) == want
}

func TestCSRF_GETSetsCookie(t *testing.T) {
	if c := mintCSRFCookie(t, CSRF()); c.Value == "" {
		t.Errorf("expected non-empty %s cookie on GET", CSRFCookieName)
	}
}

func TestCSRF_POSTRejectsMissingToken(t *testing.T) {
	h := CSRF()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("downstream handler should NOT have been called")
	}))
	wantCode(t, serveForm(h, "/save", url.Values{"data": {"x"}}), http.StatusForbidden)
}

func TestCSRF_POSTAcceptsFormBodyToken(t *testing.T) {
	mw := CSRF()
	cookie := mintCSRFCookie(t, mw)
	called := false
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))
	wantCode(t, serveForm(h, "/save", url.Values{CSRFFormField: {cookie.Value}, "data": {"x"}}, withCookie(cookie)), http.StatusOK)
	if !called {
		t.Error("downstream handler not invoked")
	}
}

func TestCSRF_POSTAcceptsHeaderToken(t *testing.T) {
	mw := CSRF()
	cookie := mintCSRFCookie(t, mw)
	rec := serveJSON(mw(http.HandlerFunc(csrfOKHandler)), http.MethodPost, "/save", `{"x":1}`,
		withReqHeader(CSRFHeaderName, cookie.Value), withCookie(cookie))
	wantCode(t, rec, http.StatusOK)
}

func TestCSRFInputHTML_EmitsHiddenInput(t *testing.T) {
	cookie := mintCSRFCookie(t, CSRF())
	req := httptest.NewRequest(http.MethodGet, "/form", nil)
	req.AddCookie(cookie)
	htmlOut := string(CSRFInputHTML(req))
	if !strings.Contains(htmlOut, `name="_csrf"`) || strings.Contains(htmlOut, cookie.Value) || !csrfValueAccepted(t, cookie, htmlOut) {
		t.Errorf("unexpected CSRFInputHTML: %q", htmlOut)
	}
}

func TestCSRFInputFromCtx_MatchesRequestVariant(t *testing.T) {
	var fromCtx, fromReq template.HTML
	rec := serveReq(CSRF()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		fromCtx, fromReq = CSRFInputFromCtx(r.Context()), CSRFInputHTML(r)
	})), http.MethodGet, "/", nil)
	cookie := mustCookie(t, rec, CSRFCookieName)
	if fromCtx == "" {
		t.Fatal("no token after CSRF middleware ran")
	}
	for name, in := range map[string]template.HTML{"ctx": fromCtx, "req": fromReq} {
		if !strings.Contains(string(in), `name="_csrf"`) || !csrfValueAccepted(t, cookie, string(in)) {
			t.Errorf("%s variant invalid: %q", name, in)
		}
	}
}

func TestCSRFInputFromCtx_EmptyWhenNoToken(t *testing.T) {
	if got := CSRFInputFromCtx(context.Background()); got != "" {
		t.Errorf("expected empty markup when no token on ctx, got %q", got)
	}
	if got := CSRFTokenFromCtx(context.Background()); got != "" {
		t.Errorf("expected empty token when none on ctx, got %q", got)
	}
}

func TestCSRF_WithDevCSRFKey_StableAcrossInstantiation(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "dev-csrf.key")
	cookie := mintCSRFCookie(t, CSRF(WithDevCSRFKey(keyPath)))
	mw2 := CSRF(WithDevCSRFKey(keyPath))
	rec := serveForm(mw2(http.HandlerFunc(csrfOKHandler)), "/save", url.Values{CSRFFormField: {cookie.Value}}, withCookie(cookie))
	wantCode(t, rec, http.StatusOK)
}

func TestCSRF_WithCSRFSkipPaths_PinsPerRouteExemption(t *testing.T) {
	h := CSRF(WithCSRFSkipPaths("/webhooks/", "/health"))(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	wantCode(t, serveReq(h, http.MethodPost, "/webhooks/stripe", nil), http.StatusTeapot)
	wantCode(t, serveReq(h, http.MethodPost, "/save", nil), http.StatusForbidden)
	wantCode(t, serveJSON(h, http.MethodPost, "/api/items", `{}`, withBearer("xxx")), http.StatusTeapot)
}

func TestCSRF_SkipsBearerAuth(t *testing.T) {
	called := false
	h := CSRF()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))
	serveJSON(h, http.MethodPost, "/api", `{}`, withBearer("xxx"))
	if !called {
		t.Error("Bearer-auth request blocked by CSRF")
	}
}

func TestCSRFTokensAreMaskedPerRender(t *testing.T) {
	check := func(name, raw string, read func() string) {
		t.Helper()
		a, b := read(), read()
		if a == "" || a == raw || b == raw || a == b || !csrfMaskedEquals(a, raw) || !csrfMaskedEquals(b, raw) {
			t.Errorf("%s: renders %q and %q of token %q are not freshly masked", name, a, b, raw)
		}
	}
	serveReq(CSRF()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		raw := middleware.TokenFromContext(r.Context())
		check("CSRFTokenFromCtx", raw, func() string { return CSRFTokenFromCtx(r.Context()) })
		check("CSRFToken from ctx", raw, func() string { return CSRFToken(r) })
	})), http.MethodGet, "/", nil)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: "cookie-token"})
	check("CSRFToken from cookie", "cookie-token", func() string { return CSRFToken(req) })
}

func TestCSRFInputMatchesUIForm(t *testing.T) {
	input := regexp.MustCompile(`<input type="hidden" name="_csrf"[^>]*>`)
	value := regexp.MustCompile(`value="[^"]*"`)
	var inputs map[string]string
	rec := serveReq(CSRF()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		inputs = map[string]string{
			"CSRFInputHTML":    string(CSRFInputHTML(r)),
			"CSRFInputFromCtx": string(CSRFInputFromCtx(r.Context())),
			"ui.Form":          input.FindString(string(ui.Form(ui.FormConfig{Action: "/save", Ctx: r.Context()}))),
		}
	})), http.MethodGet, "/", nil)
	cookie := mustCookie(t, rec, CSRFCookieName)
	const want = `<input type="hidden" name="_csrf" value="">`
	for name, in := range inputs {
		if value.ReplaceAllString(in, `value=""`) != want {
			t.Errorf("%s renders %q, want shape %q", name, in, want)
		} else if !csrfValueAccepted(t, cookie, in) {
			t.Errorf("%s carries a token the middleware refuses: %q", name, in)
		}
	}
}

// ─── host prefix, scheme, embed exemptions ──────────────────────────────────

func TestCSRF_HostPrefixOnSecure(t *testing.T) {
	rec := serveReq(CSRF(WithCSRFCookieSecure(true))(http.HandlerFunc(csrfOKHandler)), http.MethodGet, "https://example.com/", nil)
	ck := mustCookie(t, rec, "__Host-auth_csrf")
	if !ck.Secure || ck.Path != "/" {
		t.Errorf("__Host- cookie attributes invalid: Secure=%v Path=%q", ck.Secure, ck.Path)
	}
}

func TestCSRF_PlainNameOnInsecure(t *testing.T) {
	rec := serveReq(CSRF()(http.HandlerFunc(csrfOKHandler)), http.MethodGet, "/", nil)
	mustCookie(t, rec, "auth_csrf")
}

func TestCSRFChecksBrowserAttachedAuthorization(t *testing.T) {
	for _, hdr := range []string{"Basic dXNlcjpwYXNz", "Negotiate YIIGhgYJKo"} {
		called := false
		h := CSRF()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
		rec := serveForm(h, "/account/delete", url.Values{"x": {"1"}},
			withReqHeader("Authorization", hdr), withCookie(&http.Cookie{Name: "session_id", Value: "victim-session"}))
		if called || rec.Code != http.StatusForbidden {
			t.Errorf("SECURITY: Authorization %q passed without CSRF (status %d)", hdr, rec.Code)
		}
	}
}

func TestCSRFTokenPrefersHostPrefixedCookie(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: "planted"})
	req.AddCookie(&http.Cookie{Name: "__Host-" + CSRFCookieName, Value: "real"})
	if got := CSRFToken(req); got == "" || !csrfMaskedEquals(got, "real") {
		t.Errorf("CSRFToken = %q, want masked 'real'", got)
	}
}

func TestCSRFExemptsEmbedEndpoints(t *testing.T) {
	reached := false
	h := CSRF(WithCSRFSecret([]byte("csrf-secret-csrf-secret-csrf-32b")))(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached = true
		w.WriteHeader(http.StatusOK)
	}))
	for _, path := range []string{embed.ExchangePath, embed.RefreshPath} {
		reached = false
		rec := serveJSON(h, http.MethodPost, path, `{}`)
		if rec.Code == http.StatusForbidden || !reached {
			t.Errorf("%s refused by CSRF: code=%d reached=%v", path, rec.Code, reached)
		}
	}
	reached = false
	if rec := serveJSON(h, http.MethodPost, "/api/posts", `{}`); rec.Code != http.StatusForbidden || reached {
		t.Errorf("ordinary POST without CSRF got %d (reached=%v), want 403", rec.Code, reached)
	}
}

func TestCSRFExemptsGrantBearingRequestsOnOrdinaryRoutes(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/posts", nil)
	if embed.CSRFExempt(req) {
		t.Fatal("ordinary POST with no grant was exempted from CSRF")
	}
	req.Header.Set(embed.GrantHeader, "emg_whatever")
	if !embed.CSRFExempt(req) {
		t.Error("grant-bearing POST to ordinary route was not exempted")
	}
}

// ─── browser build, session manager, twofa store wiring ─────────────────────

func echoToken(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(CSRFToken(r))) }

func csrfVisit(h http.Handler, cookies ...*http.Cookie) (*http.Cookie, string) {
	w := serveReq(h, http.MethodGet, "/", nil, withCookies(cookies...))
	if set := w.Result().Cookies(); len(set) > 0 {
		return set[0], w.Body.String()
	}
	return nil, w.Body.String()
}

func withHeader(r *http.Request, token string) *http.Request {
	r.Header.Set(CSRFHeaderName, token)
	return r
}

func TestCSRFInABrowserBuild(t *testing.T) {
	native := CSRF()(http.HandlerFunc(echoToken))
	t.Setenv("GOFASTR_WASM_HOST", "browser")
	t.Setenv("GOFASTR_SECRET", "kept in this browser") // not-a-secret: for this test
	before, after := CSRF()(http.HandlerFunc(echoToken)), CSRF()(http.HandlerFunc(echoToken))

	servers, serverToken := csrfVisit(native)
	own, token := csrfVisit(before, servers)
	if servers.Name != CSRFCookieName || own.Name != "gofastr_"+CSRFCookieName || own.HttpOnly || own.SameSite != http.SameSiteLaxMode {
		t.Fatalf("cookies %v and %v", servers, own)
	}
	if again, _ := csrfVisit(after, servers, own); again != nil {
		t.Errorf("a restart made another cookie: %v", again)
	}
	if again, _ := csrfVisit(native, own, servers); again != nil {
		t.Errorf("browser app took server cookie: %v", again)
	}

	t.Setenv("GOFASTR_SECRET", "of another browser") // not-a-secret: for this test
	elsewhere := CSRF()(http.HandlerFunc(echoToken))
	planted := &http.Cookie{Name: own.Name, Value: "planted"}
	for name, c := range map[string]struct {
		h      http.Handler
		token  string
		cookie *http.Cookie
		want   int
	}{
		"its own token":            {before, token, own, 200},
		"after a restart":          {after, token, own, 200},
		"in another browser":       {elsewhere, token, own, 403},
		"the server's token":       {after, serverToken, own, 403},
		"beside a planted cookie":  {after, "planted", planted, 403},
		"the server's to a server": {native, serverToken, servers, 200},
	} {
		if got := serveReq(c.h, http.MethodPost, "/", nil, withReqHeader(CSRFHeaderName, c.token), withCookies(c.cookie, servers)).Code; got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(servers)
	r.AddCookie(own)
	if !(middleware.CSRFConfig{}).Carries(withHeader(r, CSRFToken(r)), own.Value) {
		t.Error("a page outside middleware holds the server's token")
	}
}

func factorIs(p *TwoFAPlugin, user User, want bool) error {
	if on, err := p.HasTwoFactorEnabled(context.Background(), user.GetID()); err != nil || on != want {
		return fmt.Errorf("the factor is on: %v, %w", on, err)
	}
	return nil
}

func TestInitKeepsTheTwoFAStoreItIsGiven(t *testing.T) {
	given := NewMemoryTwoFAStore()
	if err := given.SetTwoFA(t.Context(), "ana", &TwoFAState{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	p := NewTwoFAPlugin(TwoFAConfig{Store: NewMemoryTwoFAStore()})
	p.SetStore(given)
	_ = newAuthRig(t, rigPlugins(p))
	if err := factorIs(p, &BasicUser{ID: "ana"}, true); err != nil {
		t.Error(err)
	}
}

func TestSessionManagerNamesWhoSignedTheUserIn(t *testing.T) {
	mgr, factors, _, user := newBuiltInAssuranceRig(t)
	var got *AuthManager
	var factor bool
	h := SessionMiddleware(mgr)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got, factor = SessionManager(r.Context()) }))
	visit := func(tok string) {
		serveReq(h, http.MethodGet, "/", nil, withCookie(&http.Cookie{Name: mgr.Config().SessionCookie, Value: tok}))
	}

	sess, _, err := mgr.MintSession(t.Context(), user.GetID(), mgr.Config().SessionTTL)
	if err != nil {
		t.Fatal(err)
	}
	if visit("nobody's"); got != nil || factor {
		t.Errorf("without session: %v, %v", got, factor)
	}
	if visit(sess.Token); got != mgr || factor {
		t.Errorf("with session: %v, %v", got == mgr, factor)
	}
	if err := mgr.SessionStore().(SessionTwoFAMarker).MarkTwoFactorVerified(t.Context(), sess.Token); err != nil {
		t.Fatal(err)
	}
	if visit(sess.Token); got != mgr || !factor {
		t.Errorf("after challenge: %v, %v", got == mgr, factor)
	}
	other := NewMemoryTwoFAStore()
	if err := other.SetTwoFA(t.Context(), user.GetID(), &TwoFAState{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if factors.SetStore(NewMemoryTwoFAStore()); factorIs(factors, user, false) != nil {
		t.Error("plugin still asks old store")
	}
	if factors.SetStore(other); factorIs(factors, user, true) != nil {
		t.Error("plugin does not ask given store")
	}
}

// ─── login CSRF & browser no-preflight POST vehicles ────────────────────────

func setupLoginCSRF(t *testing.T) *router.Router {
	t.Helper()
	r := newAuthRig(t, rigProd(), rigCore(), rigConfig(func(c *AuthConfig) {
		c.JWTSecret = "k"
		c.SessionTTL = time.Hour
		c.SessionCookie = "session_id"
	}))
	hash, _ := HashPassword("password123")
	entry := &storeEntry{user: &BasicUser{ID: "u-1", Email: "alice@example.com", Roles: []string{"user"}}, hash: hash, passwordSet: true}
	r.users.users["alice@example.com"] = entry
	r.users.byID["u-1"] = entry
	return r.router
}

func postAuthForm(r *router.Router, path string, opts ...reqOption) *httptest.ResponseRecorder {
	all := append([]reqOption{withHost("app.example")}, opts...)
	return serveForm(r, path, url.Values{"email": {"alice@example.com"}, "password": {"password123"}}, all...)
}

func TestLoginFormCrossOriginRejected(t *testing.T) {
	w := postAuthForm(setupLoginCSRF(t), "/auth/login", withOrigin("https://evil.example"))
	wantCode(t, w, http.StatusForbidden)
	if c := findCookie(w, "session_id"); c != nil && c.Value != "" {
		t.Fatal("cross-origin login minted a session cookie")
	}
}

func TestLoginFormSameOriginAllowed(t *testing.T) {
	wantCode(t, postAuthForm(setupLoginCSRF(t), "/auth/login", withOrigin("https://app.example")), http.StatusSeeOther)
}

func TestLoginFormNoOriginAllowed(t *testing.T) {
	wantCode(t, postAuthForm(setupLoginCSRF(t), "/auth/login"), http.StatusSeeOther)
}

func TestRegisterFormCrossOriginRejected(t *testing.T) {
	rec := serveForm(setupLoginCSRF(t), "/auth/register", url.Values{"email": {"new@example.com"}, "password": {"long-enough-password-123"}},
		withHost("app.example"), withOrigin("https://evil.example"))
	wantCode(t, rec, http.StatusForbidden)
}

func TestLoginFormCrossSiteFetchMetadataRejected(t *testing.T) {
	wantCode(t, postAuthForm(setupLoginCSRF(t), "/auth/login", withReqHeader("Sec-Fetch-Site", "cross-site")), http.StatusForbidden)
}

func TestLoginFormNullOriginSameSiteAllowed(t *testing.T) {
	wantCode(t, postAuthForm(setupLoginCSRF(t), "/auth/login", withOrigin("null"), withReqHeader("Sec-Fetch-Site", "same-origin")), http.StatusSeeOther)
}

func siblingVehiclePost(h http.Handler, path, ct, session, body string) *httptest.ResponseRecorder {
	opts := []reqOption{
		withHost("app.example.com"), withContentType(ct), withOrigin("https://evil.app.example.com"),
		withReqHeader("Sec-Fetch-Site", "same-site"), withReqHeader("Sec-Fetch-Mode", "no-cors"),
	}
	if session != "" {
		opts = append(opts, withCookie(&http.Cookie{Name: "session_id", Value: session}))
	}
	return serveReq(h, http.MethodPost, path, strings.NewReader(body), opts...)
}

func TestPingPostCannotDisableTwoFA(t *testing.T) {
	_, twofa, r := setupP17(t)
	session := loginP17(t, r)
	state, err := twofa.store.GetTwoFA(context.Background(), "u-1")
	if err != nil || state == nil {
		t.Fatalf("GetTwoFA = %v, %v", state, err)
	}
	code := GenerateTOTP(state.Secret, uint64(time.Now().Unix())/30)
	cw := serveJSON(r, http.MethodPost, "/auth/2fa/challenge", map[string]string{"code": code}, withCookie(&http.Cookie{Name: "session_id", Value: session}))
	wantCode(t, cw, http.StatusOK)
	if c := findCookie(cw, "session_id"); c != nil && c.Value != "" {
		session = c.Value
	}
	for _, ct := range browserVehicles {
		w := siblingVehiclePost(r, "/auth/2fa/disable", ct, session, "PING")
		if st, err := twofa.store.GetTwoFA(context.Background(), "u-1"); err != nil || st == nil || !st.Enabled {
			t.Fatalf("SECURITY: cross-site POST with %s disabled 2FA (status %d)", ct, w.Code)
		}
		wantCode(t, w, http.StatusForbidden)
	}
}

func TestCSPReportCannotSignOut(t *testing.T) {
	r := setupLoginCSRF(t)
	sess := mustCookie(t, postAuthForm(r, "/auth/login", withOrigin("https://app.example")), "session_id")
	for _, ct := range browserVehicles {
		w := siblingVehiclePost(r, "/auth/logout", ct, sess.Value, "{}")
		if mw := serveReq(r, http.MethodGet, "/auth/me", nil, withCookie(sess)); mw.Code != http.StatusOK {
			t.Fatalf("SECURITY: cross-site POST with %s signed session out (logout status %d)", ct, w.Code)
		}
		wantCode(t, w, http.StatusForbidden)
	}
}

const deployTestSecret = "test-secret-0123456789abcdef0123"

// storeFindings drops the rate limiter findings, which every manager on
// default limits has.
func storeFindings(got []framework.DeployFinding) []framework.DeployFinding {
	var out []framework.DeployFinding
	for _, f := range got {
		if !strings.Contains(f.Problem, "rate limiters") {
			out = append(out, f)
		}
	}
	return out
}

// stubDurableSessions stands for a shared store: any SessionStore that is
// not the in-memory one.
type stubDurableSessions struct{ SessionStore }

type stubLimitStore struct{}

func (stubLimitStore) Allow(context.Context, string, RateLimiterConfig) (bool, time.Duration, error) {
	return true, 0, nil
}

type initHookPlugin struct {
	name string
	init func(*AuthManager) error
}

func (p initHookPlugin) Name() string              { return p.name }
func (p initHookPlugin) Init(m *AuthManager) error { return p.init(m) }

func newDeployMgr(cfg AuthConfig) *AuthManager {
	cfg.JWTSecret = deployTestSecret
	cfg.AllowInMemoryStores = true
	return New(cfg)
}

func newDeployCoreMgr(t *testing.T, cfg AuthConfig) *AuthManager {
	t.Helper()
	m := newDeployMgr(cfg)
	m.Use(NewCorePlugin())
	if err := m.Init(nil); err != nil {
		t.Fatal(err)
	}
	return m
}

func newDeployApp(opts ...framework.AppOption) *framework.App {
	base := []framework.AppOption{
		framework.WithoutDefaultMiddleware(),
		framework.WithSecret("0123456789abcdef0123456789abcdef"),
	}
	return framework.NewApp(append(base, opts...)...)
}

func bootErr(t *testing.T, app *framework.App) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- app.Start("127.0.0.1:0") }()
	select {
	case err := <-done:
		return err
	case <-time.After(30 * time.Second):
		t.Fatal("the app served instead of refusing its deploy shape")
		return nil
	}
}

func limiterFindings(got []framework.DeployFinding) []string {
	var out []string
	for _, f := range got {
		if strings.Contains(f.Problem, "rate limiters") {
			out = append(out, f.Problem)
		}
	}
	return out
}

func TestCheckDeployShapeRefusesMemorySessionsOnReplicas(t *testing.T) {
	m := newDeployMgr(AuthConfig{})
	if got := m.CheckDeployShape(framework.DeployShape{Replicas: 1}); len(got) != 0 {
		t.Fatalf("1 replica on memory sessions: %+v", got)
	}
	got := storeFindings(m.CheckDeployShape(framework.DeployShape{Replicas: 3}))
	if len(got) != 1 || !got[0].Refuse || !strings.Contains(got[0].Problem, "3 replicas") {
		t.Fatalf("3 replicas on memory sessions, AllowInMemoryStores set: %+v", got)
	}
	m.SetSessionStore(stubDurableSessions{m.SessionStore()})
	if got := storeFindings(m.CheckDeployShape(framework.DeployShape{Replicas: 3})); len(got) != 0 {
		t.Fatalf("3 replicas on a durable store: %+v", got)
	}
}

func TestCheckDeployShapeNamesEveryMemoryStore(t *testing.T) {
	m := newDeployMgr(AuthConfig{})
	m.SetSessionStore(stubDurableSessions{m.SessionStore()})
	m.Use(NewTwoFAPlugin(TwoFAConfig{}))
	m.Use(NewMagicLinkPlugin(MagicLinkConfig{}))
	got := storeFindings(m.CheckDeployShape(framework.DeployShape{Replicas: 2, ScaleToZero: true}))
	if len(got) != 2 || !got[0].Refuse || got[1].Refuse {
		t.Fatalf("want a refusal and a warning: %+v", got)
	}
	for _, store := range []string{"2FA enrollments", "magic-link tokens"} {
		if !strings.Contains(got[0].Problem, store) || !strings.Contains(got[1].Problem, store) {
			t.Fatalf("%s not named: %+v", store, got)
		}
	}
}

func TestDeployShapeSeesASessionStoreSwappedInInit(t *testing.T) {
	app := newDeployApp(framework.WithDeployShape(framework.DeployShape{Replicas: 2}))
	m := newDeployMgr(AuthConfig{})
	m.SetSessionStore(stubDurableSessions{m.SessionStore()})
	m.Use(initHookPlugin{"memory-sessions", func(m *AuthManager) error {
		m.SetSessionStore(NewMemorySessionStore())
		return nil
	}})
	app.RegisterBattery(m)
	if err := bootErr(t, app); err == nil || !strings.Contains(err.Error(), "auth keeps sessions in memory") {
		t.Fatalf("an auth plugin swapped in memory sessions on 2 replicas: %v", err)
	}
}

func TestDeployShapeAcceptsASessionStoreMadeDurableInInit(t *testing.T) {
	app := newDeployApp(framework.WithDeployShape(framework.DeployShape{Replicas: 2}))
	m := newDeployMgr(AuthConfig{})
	m.Use(initHookPlugin{"durable-sessions", func(m *AuthManager) error {
		m.SetSessionStore(stubDurableSessions{m.SessionStore()})
		return nil
	}})
	app.RegisterBattery(m)
	app.OnReady(func(string) { go func() { _ = app.Shutdown(context.Background()) }() })
	if err := bootErr(t, app); err != nil {
		t.Fatalf("a durable store installed in Init was refused: %v", err)
	}
}

func TestInitAppChecksTheDeployShape(t *testing.T) {
	app := newDeployApp(framework.WithDeployShape(framework.DeployShape{Replicas: 2}))
	m := newDeployMgr(AuthConfig{})
	if err := m.Init(app); err != nil {
		t.Fatal(err)
	}
	if err := bootErr(t, app); err == nil || !strings.Contains(err.Error(), "auth keeps sessions in memory") {
		t.Fatalf("boot with memory sessions on 2 replicas: %v", err)
	}
}

func TestCheckDeployShapeSkipsWorkers(t *testing.T) {
	app := framework.NewApp(framework.WithoutDefaultMiddleware(), framework.WithRole(framework.RoleWorker))
	m := newDeployMgr(AuthConfig{})
	if err := m.Init(app); err != nil {
		t.Fatal(err)
	}
	if got := m.CheckDeployShape(framework.DeployShape{Replicas: 3}); len(got) != 0 {
		t.Fatalf("worker replicas, which resolve no sessions, got findings: %+v", got)
	}
}

func TestCheckDeployShapeNamesInMemoryRateLimiters(t *testing.T) {
	shared := &RateLimiterConfig{MaxAttempts: 30, Window: time.Minute, Store: stubLimitStore{}}
	m := newDeployCoreMgr(t, AuthConfig{LoginRateLimit: shared})
	if got := limiterFindings(m.CheckDeployShape(framework.DeployShape{Replicas: 1, Disk: framework.DiskEphemeral})); len(got) != 0 {
		t.Fatalf("1 replica: %q", got)
	}
	got := strings.Join(limiterFindings(m.CheckDeployShape(framework.DeployShape{Replicas: 2})), "\n")
	if !strings.Contains(got, "register") || !strings.Contains(got, "2 replicas") {
		t.Fatalf("2 replicas on default limits: %q", got)
	}
	if strings.Contains(got, "login_ip") {
		t.Fatalf("a limiter on a shared store was named: %q", got)
	}
	if strings.Contains(got, "mail_address") {
		t.Fatalf("the per-address mail cooldown, which auth.md advises keeping in memory, was named: %q", got)
	}
	m.Use(NewEmailCodePlugin(EmailCodeConfig{}))
	if got := strings.Join(limiterFindings(m.CheckDeployShape(framework.DeployShape{ScaleToZero: true})), "\n"); !strings.Contains(got, "emailcode_challenge") {
		t.Fatalf("scale to zero, email codes: %q", got)
	}
}

func TestLimiterFindingsFollowTheShape(t *testing.T) {
	m := newDeployCoreMgr(t, AuthConfig{})
	if got := limiterFindings(m.CheckDeployShape(framework.DeployShape{Replicas: 2})); len(got) != 1 || !strings.Contains(got[0], "2 replicas") {
		t.Fatalf("2 replicas: %q", got)
	}
	if got := limiterFindings(m.CheckDeployShape(framework.DeployShape{Replicas: 1, ScaleToZero: true})); len(got) != 1 || !strings.Contains(got[0], "idle app") {
		t.Fatalf("scale to zero: %q", got)
	}
	shared := func() *RateLimiterConfig {
		return &RateLimiterConfig{MaxAttempts: 30, Window: time.Minute, Store: stubLimitStore{}}
	}
	all := newDeployCoreMgr(t, AuthConfig{LoginRateLimit: shared(), LoginRateLimitPerAccount: shared(), RegisterRateLimit: shared()})
	if got := limiterFindings(all.CheckDeployShape(framework.DeployShape{Replicas: 2, ScaleToZero: true})); len(got) != 0 {
		t.Fatalf("every limiter on a shared store: %q", got)
	}
}

func TestRateLimitersListsEveryPluginLimiter(t *testing.T) {
	m := newDeployMgr(AuthConfig{})
	m.Use(NewCorePlugin().WithTwoFactorURL("/2fa"))
	m.Use(NewTwoFAPlugin(TwoFAConfig{}))
	m.Use(NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "https://app.example", TwoFactorURL: "/2fa"}))
	m.Use(NewEmailCodePlugin(EmailCodeConfig{TwoFactorURL: "/2fa"}))
	m.Use(NewPasskeyPlugin(PasskeyConfig{RPID: "app.example", RPName: "x", Origins: []string{"https://app.example"}, NoAddedNotice: true, TwoFactorURL: "/2fa"}))
	m.Use(NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "https://app.example"}))
	m.Use(NewEmailVerificationPlugin(EmailVerificationConfig{BaseURL: "https://app.example"}))
	if err := m.Init(nil); err != nil {
		t.Fatal(err)
	}
	listed, limiterType, fields := m.rateLimiters(), reflect.TypeOf((*RateLimiter)(nil)), 0
	for _, name := range m.order {
		rv := reflect.ValueOf(m.plugins[name]).Elem()
		for i := range rv.NumField() {
			f := rv.Field(i)
			if f.Type() != limiterType || f.IsNil() {
				continue
			}
			fields++
			if !slices.Contains(listed, (*RateLimiter)(f.UnsafePointer())) {
				t.Errorf("%s.%s is not in rateLimiters()", rv.Type().Name(), rv.Type().Field(i).Name)
			}
		}
	}
	if fields == 0 {
		t.Fatal("found no limiter fields")
	}
	if slices.Contains(listed, m.mailAddressLimit) {
		t.Error("the per-address mail cooldown is listed")
	}
}

func TestEmailCodeChallengeLimitSharesTheVerifyStore(t *testing.T) {
	p := NewEmailCodePlugin(EmailCodeConfig{VerifyRateLimit: &RateLimiterConfig{MaxAttempts: 5, Window: time.Minute, Store: stubLimitStore{}}})
	if !p.challenge.Shared() {
		t.Fatal("the challenge limiter counts in memory while the verify limiter has a store")
	}
}

func TestOAuth2NeedsAStateSecretOnReplicas(t *testing.T) {
	random := NewOAuth2Plugin(OAuth2Config{})
	if got := random.CheckDeployShape(framework.DeployShape{Replicas: 1}); len(got) != 0 {
		t.Fatalf("1 replica: %+v", got)
	}
	if got := random.CheckDeployShape(framework.DeployShape{Replicas: 2}); len(got) != 1 || !got[0].Refuse {
		t.Fatalf("2 replicas, random state key: %+v", got)
	}
	if got := random.CheckDeployShape(framework.DeployShape{Replicas: 1, ScaleToZero: true}); len(got) != 1 || got[0].Refuse {
		t.Fatalf("scale to zero, random state key: want one warning, got %+v", got)
	}
	set := NewOAuth2Plugin(OAuth2Config{StateSecret: "0123456789abcdef"})
	if got := set.CheckDeployShape(framework.DeployShape{Replicas: 2, ScaleToZero: true}); len(got) != 0 {
		t.Fatalf("2 replicas with a StateSecret: %+v", got)
	}
	m := newDeployMgr(AuthConfig{})
	m.Use(random)
	found := false
	for _, f := range m.CheckDeployShape(framework.DeployShape{Replicas: 2}) {
		if strings.Contains(f.Problem, "OAuth2Plugin signs its state") {
			found = true
		}
	}
	if !found {
		t.Fatal("the manager did not ask the OAuth2 plugin")
	}
}

type e2eClient struct {
	t      *testing.T
	srv    *httptest.Server
	client *http.Client
	jar    http.CookieJar
}

func (c *e2eClient) do(method, path string, body any) (int, map[string]any) {
	c.t.Helper()
	var reader io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		reader = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.srv.URL+path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		c.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var parsed map[string]any
	_ = json.Unmarshal(raw, &parsed)
	return resp.StatusCode, parsed
}

func (c *e2eClient) mustDo(want int, method, path string, body any) map[string]any {
	c.t.Helper()
	code, parsed := c.do(method, path, body)
	if code != want {
		c.t.Fatalf("%s %s = %d %v, want %d", method, path, code, parsed, want)
	}
	return parsed
}

func (c *e2eClient) clearCookies() {
	u, err := url.Parse(c.srv.URL)
	if err != nil {
		c.t.Fatalf("parse %q: %v", c.srv.URL, err)
	}
	c.jar.SetCookies(u, nil)
}

func mailToken(m *recordingMailer, email string) string {
	all := m.all()
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].To == email {
			u, err := url.Parse(all[i].Body)
			if err == nil {
				return u.Query().Get("token")
			}
		}
	}
	return ""
}

func waitMailToken(m *recordingMailer, email string, d time.Duration) string {
	deadline := time.Now().Add(d)
	for {
		if tok := mailToken(m, email); tok != "" || time.Now().After(deadline) {
			return tok
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestE2E_HappyPath_FullAuthLifecycle(t *testing.T) {
	emails, resets := &recordingMailer{}, &recordingMailer{}
	store := newHookPasswordUserStore()
	rig := newAuthRig(t,
		rigUserStore(store),
		rigConfig(func(c *AuthConfig) { c.SessionTTL, c.SessionCookie = time.Hour, "session_id" }),
		rigPlugins(
			NewCorePlugin().WithTwoFactorURL("/login/2fa"),
			NewEmailVerificationPlugin(EmailVerificationConfig{BaseURL: "http://test", EmailSender: emails}),
			NewTwoFAPlugin(TwoFAConfig{Issuer: "GoFastr-E2E"}),
			NewAccountsPlugin(),
			NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "http://test", EmailSender: resets}),
		),
	)
	srv := httptest.NewServer(rig.router)
	defer srv.Close()
	jar, _ := cookiejar.New(nil)
	cli := &e2eClient{t: t, srv: srv, jar: jar, client: &http.Client{Jar: jar, Timeout: 30 * time.Second}}

	creds := map[string]string{"email": "alice@e2e.test", "password": "starting-password"}
	cli.mustDo(http.StatusAccepted, http.MethodPost, "/auth/register", creds)
	loginBody := cli.mustDo(http.StatusOK, http.MethodPost, "/auth/login", creds)
	userObj, _ := loginBody["user"].(map[string]any)
	userID, _ := userObj["id"].(string)
	if userID == "" {
		t.Fatalf("login: missing user.id in %v", loginBody)
	}
	e2eVerifyEmail(t, cli, store, emails, userID)
	secret := e2eEnrollAndChallenge2FA(t, cli, creds)
	e2eAccountsAndReset(t, cli, store, resets, userID, secret)
}

func e2eVerifyEmail(t *testing.T, cli *e2eClient, store *hookPasswordUserStore, emails *recordingMailer, userID string) {
	t.Helper()
	cli.mustDo(http.StatusOK, http.MethodPost, "/auth/send-verification", nil)
	tok := mailToken(emails, "alice@e2e.test")
	if tok == "" {
		t.Fatalf("no verification URL captured: %#v", emails.all())
	}
	cli.mustDo(http.StatusOK, http.MethodGet, "/auth/verify-email?token="+url.QueryEscape(tok), nil)
	if ok, _ := store.IsEmailVerified(context.Background(), userID); !ok {
		t.Fatal("verified flag not set after /auth/verify-email")
	}
}

func e2eEnrollAndChallenge2FA(t *testing.T, cli *e2eClient, creds map[string]string) string {
	t.Helper()
	body := cli.mustDo(http.StatusOK, http.MethodPost, "/auth/2fa/enroll", nil)
	secret, _ := body["secret"].(string)
	if secret == "" {
		t.Fatalf("2fa/enroll missing secret: %v", body)
	}
	totp := GenerateTOTP(secret, uint64(time.Now().Unix())/30)
	vBody := cli.mustDo(http.StatusOK, http.MethodPost, "/auth/2fa/verify", map[string]string{"code": totp})
	if enabled, _ := vBody["enabled"].(bool); !enabled {
		t.Fatalf("expected enabled=true: %v", vBody)
	}
	if code, _ := cli.do(http.MethodPost, "/auth/logout", nil); code != http.StatusNoContent && code != http.StatusOK {
		t.Fatalf("logout: %d", code)
	}
	cli.clearCookies()
	cli.mustDo(http.StatusOK, http.MethodPost, "/auth/login", creds)
	cli.mustDo(http.StatusForbidden, http.MethodGet, "/auth/me", nil)
	totp = GenerateTOTP(secret, uint64(time.Now().Unix())/30)
	cli.mustDo(http.StatusOK, http.MethodPost, "/auth/2fa/challenge", map[string]string{"code": totp})
	cli.mustDo(http.StatusOK, http.MethodGet, "/auth/me", nil)
	return secret
}

func e2eAccountsAndReset(t *testing.T, cli *e2eClient, store *hookPasswordUserStore, resets *recordingMailer, userID, secret string) {
	t.Helper()
	if err := store.LinkOAuth(context.Background(), userID, "google", "g-12345"); err != nil {
		t.Fatalf("LinkOAuth seed: %v", err)
	}
	body := cli.mustDo(http.StatusOK, http.MethodGet, "/auth/accounts", nil)
	if accts, _ := body["accounts"].([]any); len(accts) != 1 {
		t.Fatalf("expected 1 linked account; got %v", body)
	}
	cli.mustDo(http.StatusOK, http.MethodDelete, "/auth/unlink/google", nil)
	cli.mustDo(http.StatusOK, http.MethodPost, "/auth/forgot-password", map[string]string{"email": "alice@e2e.test"})
	resetTok := waitMailToken(resets, "alice@e2e.test", 5*time.Second)
	if resetTok == "" {
		t.Fatalf("no reset URL captured within 5s: %#v", resets.all())
	}
	cli.mustDo(http.StatusOK, http.MethodPost, "/auth/reset-password", map[string]string{"token": resetTok, "password": "new-shiny-password"})
	cli.clearCookies()
	cli.mustDo(http.StatusOK, http.MethodPost, "/auth/login", map[string]string{"email": "alice@e2e.test", "password": "new-shiny-password"})
	// Next TOTP step (+1): current step was consumed earlier (RFC 6238 §5.2).
	totp := GenerateTOTP(secret, uint64(time.Now().Unix())/30+1)
	cli.mustDo(http.StatusOK, http.MethodPost, "/auth/2fa/challenge", map[string]string{"code": totp})
	cli.mustDo(http.StatusOK, http.MethodGet, "/auth/me", nil)
	cli.clearCookies()
	if code, _ := cli.do(http.MethodPost, "/auth/login", map[string]string{"email": "alice@e2e.test", "password": "starting-password"}); code == http.StatusOK {
		t.Fatal("old password must not authenticate after reset")
	}
}

// ─── concurrent adversarial tests ───────────────────────────────────────────

func concurrentSetup(t *testing.T, plugins ...AuthPlugin) (*authRig, *hookPasswordUserStore, *http.Cookie, string) {
	t.Helper()
	store := newHookPasswordUserStore()
	rig := newAuthRig(t,
		rigUserStore(store),
		rigConfig(func(c *AuthConfig) { c.SessionTTL, c.SessionCookie = time.Hour, "session_id" }),
		rigCore(),
		rigPlugins(plugins...),
	)
	u := rig.seedUser("alice@adv.test", "starting-password")
	_, ck := rig.mintSession(u.GetID())
	return rig, store, ck, u.GetID()
}

func runConcurrent(n int, fn func(i int)) {
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(n)
	for i := range n {
		go func() {
			defer wg.Done()
			<-start
			fn(i)
		}()
	}
	close(start)
	wg.Wait()
}

func TestConcurrent_VerifyEmailTokenIsSingleUse(t *testing.T) {
	plug := NewEmailVerificationPlugin(EmailVerificationConfig{BaseURL: "http://test", DevMode: true})
	rig, store, ck, userID := concurrentSetup(t, plug)
	tok, err := createPurposeToken(context.Background(), plug.store, purposeVerify, userID, time.Hour)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	link := tok + "." + plug.linkTag(tok, "alice@adv.test")
	const N = 16
	var ok, denied atomic.Int32
	runConcurrent(N, func(int) {
		w := rig.get("/auth/verify-email?token="+url.QueryEscape(link), withCookie(ck))
		switch w.Code {
		case http.StatusOK:
			ok.Add(1)
		case http.StatusUnauthorized:
			denied.Add(1)
		default:
			t.Errorf("unexpected code: %d (body=%s)", w.Code, w.Body.String())
		}
	})
	if ok.Load() != 1 || denied.Load() != N-1 {
		t.Fatalf("verify-email concurrent: ok=%d denied=%d (want 1, %d)", ok.Load(), denied.Load(), N-1)
	}
	if verified, _ := store.IsEmailVerified(context.Background(), userID); !verified {
		t.Fatal("user must be marked verified after the single successful redeem")
	}
}

func TestConcurrent_ResetPasswordTokenIsSingleUse(t *testing.T) {
	plug := NewPasswordResetPlugin(PasswordResetConfig{
		BaseURL:   "http://test",
		DevMode:   true,
		RateLimit: &RateLimiterConfig{MaxAttempts: 100000},
	})
	rig, _, _, userID := concurrentSetup(t, plug)
	tok, err := createPurposeToken(context.Background(), plug.store, purposeReset, userID, time.Hour)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	const N = 16
	var ok, denied atomic.Int32
	runConcurrent(N, func(i int) {
		w := rig.postJSON("/auth/reset-password", map[string]string{
			"token":    tok,
			"password": "new-password-" + string(rune('a'+i)),
		})
		switch w.Code {
		case http.StatusOK:
			ok.Add(1)
		case http.StatusUnauthorized:
			denied.Add(1)
		default:
			t.Errorf("unexpected code: %d", w.Code)
		}
	})
	if ok.Load() != 1 || denied.Load() != N-1 {
		t.Fatalf("reset-password concurrent: ok=%d denied=%d (want 1, %d)", ok.Load(), denied.Load(), N-1)
	}
}

func TestConcurrent_UnlinkSameProviderTwice(t *testing.T) {
	rig, store, ck, userID := concurrentSetup(t, NewAccountsPlugin())
	for _, link := range [][2]string{{"google", "g-1"}, {"github", "gh-1"}} {
		if err := store.LinkOAuth(context.Background(), userID, link[0], link[1]); err != nil {
			t.Fatalf("link %s: %v", link[0], err)
		}
	}
	const N = 8
	var ok, notFound, conflict atomic.Int32
	runConcurrent(N, func(int) {
		w := rig.delete("/auth/unlink/google", withCookie(ck))
		switch w.Code {
		case http.StatusOK:
			ok.Add(1)
		case http.StatusNotFound:
			notFound.Add(1)
		case http.StatusConflict:
			conflict.Add(1)
		default:
			t.Errorf("unexpected code: %d", w.Code)
		}
	})
	if ok.Load() < 1 {
		t.Fatalf("at least one unlink must succeed; got ok=%d notFound=%d conflict=%d", ok.Load(), notFound.Load(), conflict.Load())
	}
	accts, _ := store.ListAccounts(context.Background(), userID)
	for _, a := range accts {
		if a.Provider == "google" {
			t.Fatalf("google link must be gone after concurrent unlinks; ListAccounts returned %+v", accts)
		}
	}
}

func TestCancelledContext_PasswordReset_PartialFailureSurfaces(t *testing.T) {
	store := newHookPasswordUserStore()
	u := seedUser(t, store, "bob@adv.test", "orig")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := store.SetPassword(ctx, u.GetID(), "new-hash"); err != nil {
		t.Logf("SetPassword on cancelled ctx surfaced %v — fine if ctx-aware", err)
	}
	if got, _ := store.HasPassword(context.Background(), u.GetID()); !got {
		t.Fatal("HasPassword must still report true after a SetPassword call regardless of ctx")
	}
}

// ─── load tests ─────────────────────────────────────────────────────────────

func runLoginBurst(t *testing.T, targetURL string, body []byte, workers, perWorker int) (got429, got401, gotOther int32) {
	t.Helper()
	var c429, c401, cOther atomic.Int32
	runConcurrent(workers, func(int) {
		client := &http.Client{Timeout: 5 * time.Second}
		for range perWorker {
			resp, err := client.Post(targetURL, "application/json", bytes.NewReader(body))
			if err != nil {
				t.Errorf("worker request: %v", err)
				return
			}
			switch resp.StatusCode {
			case http.StatusTooManyRequests:
				c429.Add(1)
			case http.StatusUnauthorized:
				c401.Add(1)
			default:
				cOther.Add(1)
				t.Errorf("unexpected status: %d", resp.StatusCode)
			}
			resp.Body.Close()
		}
	})
	return c429.Load(), c401.Load(), cOther.Load()
}

func TestLoad_LoginEndpoint_RateLimiterHoldsUnderConcurrency(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping load-style test in -short mode")
	}
	rig := newAuthRig(t, rigProd(), rigCore(), rigConfig(func(c *AuthConfig) {
		c.SessionTTL, c.SessionCookie = time.Hour, "session_id"
		c.LoginRateLimit = &RateLimiterConfig{MaxAttempts: 20, Window: time.Minute, BlockDuration: time.Minute}
		c.LoginRateLimitPerAccount = &RateLimiterConfig{MaxAttempts: 1_000_000, Window: time.Minute}
	}))
	srv := httptest.NewServer(rig.router)
	defer srv.Close()
	body, _ := json.Marshal(map[string]string{"email": "x@x.test", "password": "wrong"})

	const workers, perWorker = 16, 50
	preGoroutines := runtime.NumGoroutine()
	got429, got401, gotOther := runLoginBurst(t, srv.URL+"/auth/login", body, workers, perWorker)
	total := int(got429 + got401 + gotOther)
	if total != workers*perWorker {
		t.Fatalf("expected %d total responses, got %d", workers*perWorker, total)
	}
	if got429 == 0 {
		t.Fatalf("expected per-IP limiter to 429 some requests under %d-burst; got 0", total)
	}
	if got401 < 20 {
		t.Fatalf("expected at least MaxAttempts=20 401-admitted requests; got %d", got401)
	}
	time.Sleep(100 * time.Millisecond)
	if post := runtime.NumGoroutine(); post > preGoroutines+50 {
		t.Fatalf("possible goroutine leak: pre=%d post=%d (delta=%d)", preGoroutines, post, post-preGoroutines)
	}
}

func TestLoad_OAuthStateNonces_BoundedUnderRedirectStorm(t *testing.T) {
	p := NewOAuth2Plugin(OAuth2Config{
		Providers:   map[string]OAuth2Provider{"mock": &hookOAuthProvider{name: "mock"}},
		StateSecret: "load-test-key-001",
	})
	const N = 5000
	for i := range N {
		if _, err := p.generateState("mock", ""); err != nil {
			t.Fatalf("generateState %d: %v", i, err)
		}
	}
	p.noncesMu.Lock()
	defer p.noncesMu.Unlock()
	if got := len(p.usedNonces); got != 0 {
		t.Fatalf("usedNonces must stay empty after %d redirects; got %d entries", N, got)
	}
}

func TestLoad_OAuthStateNonces_GarbageCollectsExpired(t *testing.T) {
	p := NewOAuth2Plugin(OAuth2Config{
		Providers:   map[string]OAuth2Provider{"mock": &hookOAuthProvider{name: "mock"}},
		StateSecret: "gc-test-key-00001",
	})
	p.noncesMu.Lock()
	past := time.Now().Add(-time.Hour)
	for i := range nonceGCThreshold + 200 {
		p.usedNonces["expired-"+base64.RawURLEncoding.EncodeToString([]byte{byte(i), byte(i >> 8)})] = past
	}
	expiredCount := len(p.usedNonces)
	p.noncesMu.Unlock()
	if expiredCount < nonceGCThreshold {
		t.Fatalf("test precondition: expected >= %d entries, got %d", nonceGCThreshold, expiredCount)
	}
	fresh, err := p.generateState("mock", "")
	if err != nil {
		t.Fatalf("generateState: %v", err)
	}
	if _, ok := p.validateAndConsumeState(fresh, "mock"); !ok {
		t.Fatal("fresh validate failed")
	}
	p.noncesMu.Lock()
	defer p.noncesMu.Unlock()
	if got := len(p.usedNonces); got >= expiredCount {
		t.Fatalf("expected GC to drop expired entries; before=%d after=%d", expiredCount, got)
	}
}

type emailCodeFixture struct {
	mgr    *AuthManager
	users  *memoryUserStore
	plugin *EmailCodePlugin
	sender *recordingMailer
	twofa  *TwoFAPlugin
	r      *router.Router
}

type emailCodeOpts struct {
	store  MagicLinkTokenStore
	secret string
	twofa  bool
	mail   *RateLimiterConfig
}

func newEmailCodeFixture(t *testing.T, o emailCodeOpts) *emailCodeFixture {
	t.Helper()
	if o.secret == "" {
		o.secret = "test-secret-for-email-codes"
	}
	if o.store == nil {
		o.store = NewMemoryMagicLinkTokenStore()
	}
	if o.mail == nil {
		o.mail = &RateLimiterConfig{MaxAttempts: 1000, Window: time.Minute, BlockDuration: time.Minute}
	}
	sender := &recordingMailer{}
	cfg := EmailCodeConfig{EmailSender: sender, TokenStore: o.store, OnSuccessURL: "/app"}
	var plugins []AuthPlugin
	var twofa *TwoFAPlugin
	if o.twofa {
		twofa = NewTwoFAPlugin(TwoFAConfig{})
		plugins = append(plugins, twofa)
		cfg.TwoFactorURL = "/login/2fa"
	}
	plugin := NewEmailCodePlugin(cfg)
	plugins = append(plugins, plugin)
	rig := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) {
		c.JWTSecret, c.SessionTTL, c.SessionCookie, c.MailAddressRateLimit = o.secret, time.Hour, "session_id", o.mail
	}), rigPlugins(plugins...))
	return &emailCodeFixture{mgr: rig.mgr, users: rig.users, plugin: plugin, sender: sender, twofa: twofa, r: rig.router}
}

func (f *emailCodeFixture) post(t *testing.T, path string, body map[string]string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	return serveJSON(f.r, http.MethodPost, path, body, withCookies(cookies...))
}

// send asks for a code and returns the challenge cookie and the code mailed.
func (f *emailCodeFixture) send(t *testing.T, email string) (*http.Cookie, string) {
	t.Helper()
	w := f.post(t, "/auth/email-code/send", map[string]string{"email": email})
	wantCode(t, w, http.StatusOK)
	c := mustCookie(t, w, f.plugin.cookieName())
	if c.Value == "" || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
		t.Fatalf("challenge cookie must be non-empty HttpOnly SameSite=Strict: %+v", c)
	}
	return c, f.sender.last().Body
}

func (f *emailCodeFixture) verify(t *testing.T, code string, c *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	return f.post(t, "/auth/email-code/verify", map[string]string{"code": code}, c)
}

// wrong returns a code that is not want.
func wrong(want string) string {
	if want == "00000000" {
		return "11111111"
	}
	return "00000000"
}

func TestEmailCode_SendThenVerify_SignsInNewVerifiedAccount(t *testing.T) {
	f := newEmailCodeFixture(t, emailCodeOpts{})
	c, code := f.send(t, "New@Example.com")
	if got := f.sender.last().To; got != "new@example.com" {
		t.Fatalf("code mailed to %q, want canonical address", got)
	}
	if !regexp.MustCompile(`^\d{8}$`).MatchString(code) {
		t.Fatalf("code %q is not eight digits", code)
	}

	w := f.verify(t, code[:4]+" "+code[4:], c)
	wantCode(t, w, http.StatusOK)
	resp := decodeJSONMap(t, w)
	if resp["redirect"] != "/app" || resp["two_factor_required"] != nil {
		t.Fatalf("response: %v", resp)
	}
	sc := mustCookie(t, w, "session_id")
	sess, err := f.mgr.SessionStore().Get(context.Background(), sc.Value)
	if err != nil || sess.PendingTwoFactor {
		t.Fatalf("session: %+v %v", sess, err)
	}
	u, _, err := f.users.FindByEmail(context.Background(), "new@example.com")
	if err != nil || u.GetID() != sess.UserID {
		t.Fatalf("account: %v %v", u, err)
	}
	if ok, _ := f.users.IsEmailVerified(context.Background(), u.GetID()); !ok {
		t.Fatal("the code proved the mailbox, so the new account is verified")
	}
	if cl := findCookie(w, f.plugin.cookieName()); cl == nil || cl.MaxAge >= 0 {
		t.Fatal("verify must clear the challenge cookie")
	}
	wantCode(t, f.verify(t, code, c), http.StatusUnauthorized)
}

func TestEmailCode_CodeIsBoundToTheRequestingBrowser(t *testing.T) {
	f := newEmailCodeFixture(t, emailCodeOpts{})
	_, victimCode := f.send(t, "victim@example.com")
	attackerCookie, _ := f.send(t, "attacker@example.com")
	forged := &http.Cookie{Name: f.plugin.cookieName(), Value: strings.Repeat("ab", 32)}
	for _, c := range []*http.Cookie{nil, attackerCookie, forged} {
		wantCode(t, f.verify(t, victimCode, c), http.StatusUnauthorized)
	}
}

func TestEmailCode_ChallengeDroppedAfterFiveGuesses(t *testing.T) {
	f := newEmailCodeFixture(t, emailCodeOpts{})
	c, code := f.send(t, "alice@example.com")
	for i := 0; i < emailCodeChallengeGuesses-1; i++ {
		wantCode(t, f.verify(t, wrong(code), c), http.StatusUnauthorized)
	}
	wantCode(t, f.verify(t, code, c), http.StatusOK)

	c, code = f.send(t, "alan@example.com")
	for i := 0; i < emailCodeChallengeGuesses; i++ {
		f.verify(t, wrong(code), c)
	}
	w := f.verify(t, code, c)
	wantCode(t, w, http.StatusTooManyRequests)
	if findCookie(w, "session_id") != nil {
		t.Fatal("a spent challenge must sign in nobody")
	}
	if _, err := f.plugin.peeker.PeekToken(context.Background(), c.Value); err == nil {
		t.Fatal("a spent challenge is dropped from the store")
	}
}

func TestEmailCode_AddressGuessBudgetSpansChallenges(t *testing.T) {
	f := newEmailCodeFixture(t, emailCodeOpts{})
	budget := f.plugin.config.AddressGuessLimit.MaxAttempts
	for spent := 0; spent < budget; {
		c, code := f.send(t, "bob@example.com")
		for i := 0; i < emailCodeChallengeGuesses-1 && spent < budget; i++ {
			f.verify(t, wrong(code), c)
			spent++
		}
	}
	c, code := f.send(t, "bob@example.com")
	wantCode(t, f.verify(t, code, c), http.StatusTooManyRequests)
	c, code = f.send(t, "carol@example.com")
	wantCode(t, f.verify(t, code, c), http.StatusOK)
}

func TestEmailCode_AddressCooldownLooksLikeASend(t *testing.T) {
	f := newEmailCodeFixture(t, emailCodeOpts{mail: &RateLimiterConfig{MaxAttempts: 1, Window: time.Hour, BlockDuration: time.Hour}})
	_, firstCode := f.send(t, "dana@example.com")
	decoy, _ := f.send(t, "dana@example.com")
	if f.sender.count() != 1 {
		t.Fatalf("cooldown must hold back mail: sent %d", f.sender.count())
	}
	wantCode(t, f.verify(t, firstCode, decoy), http.StatusUnauthorized)
}

func TestEmailCode_CooldownChallengeIsIndistinguishable(t *testing.T) {
	cooldown := &RateLimiterConfig{MaxAttempts: 1, Window: time.Hour, BlockDuration: time.Hour}
	resend := func(f *emailCodeFixture, c *http.Cookie) (int, bool, string) {
		w := f.post(t, "/auth/email-code/send", map[string]string{"email": "hal@example.com"}, c)
		return w.Code, findCookie(w, f.plugin.cookieName()) != nil, w.Body.String()
	}
	mailed := newEmailCodeFixture(t, emailCodeOpts{mail: cooldown})
	realC, _ := mailed.send(t, "hal@example.com")

	held := newEmailCodeFixture(t, emailCodeOpts{mail: cooldown})
	held.send(t, "hal@example.com")
	decoy, _ := held.send(t, "hal@example.com")
	if held.sender.count() != 1 {
		t.Fatalf("cooldown challenge code must not be mailed: sent %d", held.sender.count())
	}

	aCode, aCookie, aBody := resend(mailed, realC)
	bCode, bCookie, bBody := resend(held, decoy)
	if aCode != bCode || aCookie != bCookie || aBody != bBody {
		t.Fatalf("resend answers differ: mailed (%d, %v, %q) vs cooldown (%d, %v, %q)", aCode, aCookie, aBody, bCode, bCookie, bBody)
	}
	for _, pair := range []struct {
		f *emailCodeFixture
		c *http.Cookie
	}{{mailed, realC}, {held, decoy}} {
		for i := 0; i < emailCodeChallengeGuesses; i++ {
			pair.f.verify(t, "00000000", pair.c)
		}
		wantCode(t, pair.f.verify(t, "00000000", pair.c), http.StatusTooManyRequests)
	}
}

func TestEmailCode_ResendInCooldownKeepsLiveChallenge(t *testing.T) {
	f := newEmailCodeFixture(t, emailCodeOpts{mail: &RateLimiterConfig{MaxAttempts: 1, Window: time.Hour, BlockDuration: time.Hour}})
	c, code := f.send(t, "ed@example.com")
	w := f.post(t, "/auth/email-code/send", map[string]string{"email": "ed@example.com"}, c)
	wantCode(t, w, http.StatusOK)
	if f.sender.count() != 1 || findCookie(w, f.plugin.cookieName()) != nil {
		t.Fatalf("resend must keep live challenge without remailing (sent=%d)", f.sender.count())
	}
	wantCode(t, f.verify(t, code, c), http.StatusOK)
}

func TestEmailCode_ResendInCooldownForAnotherAddressGetsDecoy(t *testing.T) {
	f := newEmailCodeFixture(t, emailCodeOpts{mail: &RateLimiterConfig{MaxAttempts: 1, Window: time.Hour, BlockDuration: time.Hour}})
	c, _ := f.send(t, "fran@example.com")
	f.send(t, "gus@example.com")
	w := f.post(t, "/auth/email-code/send", map[string]string{"email": "gus@example.com"}, c)
	if got := findCookie(w, f.plugin.cookieName()); got == nil || got.Value == c.Value {
		t.Fatal("a cooldown send for another address must answer with a decoy cookie")
	}
}

func TestEmailCode_CrossSiteFormsRefused(t *testing.T) {
	f := newEmailCodeFixture(t, emailCodeOpts{})
	c, code := f.send(t, "erin@example.com")
	for _, tc := range []struct{ path, field, value string }{
		{"/auth/email-code/send", "email", "erin@example.com"},
		{"/auth/email-code/verify", "code", code},
	} {
		w := serveForm(f.r, tc.path, url.Values{tc.field: {tc.value}}, withReqHeader("Sec-Fetch-Site", "cross-site"), withCookie(c))
		wantCode(t, w, http.StatusForbidden)
	}
	wantCode(t, f.verify(t, code, c), http.StatusOK)
}

func TestEmailCode_FormFlowRedirects(t *testing.T) {
	f := newEmailCodeFixture(t, emailCodeOpts{})
	w := serveForm(f.r, "/auth/email-code/send", url.Values{"email": {"fay@example.com"}, "next": {"/login/code"}}, withReqHeader("Sec-Fetch-Site", "same-origin"))
	wantCode(t, w, http.StatusSeeOther)
	if loc := w.Header().Get("Location"); loc != "/login/code" {
		t.Fatalf("send Location = %q, want /login/code", loc)
	}
	c := mustCookie(t, w, f.plugin.cookieName())
	w = serveForm(f.r, "/auth/email-code/verify", url.Values{"code": {f.sender.last().Body}}, withReqHeader("Sec-Fetch-Site", "same-origin"), withCookie(c))
	wantCode(t, w, http.StatusSeeOther)
	if loc := w.Header().Get("Location"); loc != "/app" {
		t.Fatalf("verify Location = %q, want /app", loc)
	}
	mustCookie(t, w, "session_id")
}

func TestEmailCode_TwoFactorAccountStaysPending(t *testing.T) {
	f := newEmailCodeFixture(t, emailCodeOpts{twofa: true})
	u := seedUser(t, f.users, "gail@example.com", "pw-irrelevant-1")
	_ = f.users.MarkEmailVerified(context.Background(), u.GetID())
	if err := f.twofa.store.SetTwoFA(context.Background(), u.GetID(), &TwoFAState{Enabled: true, Verified: true, Secret: GenerateSecret()}); err != nil {
		t.Fatal(err)
	}
	c, code := f.send(t, "gail@example.com")
	w := f.verify(t, code, c)
	wantCode(t, w, http.StatusOK)
	resp := decodeJSONMap(t, w)
	if resp["two_factor_required"] != true || resp["redirect"] != "/login/2fa" {
		t.Fatalf("verify: %v", resp)
	}
	sess, _ := f.mgr.SessionStore().Get(context.Background(), mustCookie(t, w, "session_id").Value)
	if !sess.PendingTwoFactor {
		t.Fatal("a code alone must not pass the second factor")
	}
}

func TestEmailCode_InitNeedsTwoFactorURLNextToTwoFA(t *testing.T) {
	rig := newAuthRig(t, rigProd(), rigNoInit(), rigPlugins(NewTwoFAPlugin(TwoFAConfig{}), NewEmailCodePlugin(EmailCodeConfig{EmailSender: &recordingMailer{}})))
	if err := rig.mgr.Init(nil); err == nil || !strings.Contains(err.Error(), "TwoFactorURL") {
		t.Fatalf("Init: %v", err)
	}
}

func TestEmailCode_NoSenderFailsClosed(t *testing.T) {
	rig := newAuthRig(t, rigProd(), rigPlugins(NewEmailCodePlugin(EmailCodeConfig{})))
	wantCode(t, rig.postJSON("/auth/email-code/send", map[string]string{"email": "a@example.com"}), http.StatusServiceUnavailable)
}

func TestEmailCode_ReplicasShareCodes(t *testing.T) {
	store := NewMemoryMagicLinkTokenStore()
	a := newEmailCodeFixture(t, emailCodeOpts{store: store})
	b := newEmailCodeFixture(t, emailCodeOpts{store: store})
	other := newEmailCodeFixture(t, emailCodeOpts{store: store, secret: "a-different-secret-entirely"})

	c, code := a.send(t, "hal@example.com")
	wantCode(t, other.verify(t, code, c), http.StatusUnauthorized)
	wantCode(t, b.verify(t, code, c), http.StatusOK)
}

func TestEmailCode_PasswordResetDropsOutstandingCodes(t *testing.T) {
	f := newEmailCodeFixture(t, emailCodeOpts{})
	u := seedUser(t, f.users, "ivy@example.com", "pw-irrelevant-2")
	_ = f.users.MarkEmailVerified(context.Background(), u.GetID())
	c, code := f.send(t, "Ivy@Example.com")
	if err := f.mgr.dropMagicLinks(context.Background(), u.GetID(), "password_reset", ""); err != nil {
		t.Fatal(err)
	}
	wantCode(t, f.verify(t, code, c), http.StatusUnauthorized)
}

func TestEmailCode_TokensDoNotCrossFlows(t *testing.T) {
	f := newEmailCodeFixture(t, emailCodeOpts{})
	link, _ := createPurposeToken(context.Background(), f.plugin.tokenStore, purposeMagicLink, "jo@example.com", time.Minute)
	c := &http.Cookie{Name: f.plugin.cookieName(), Value: link}
	wantCode(t, f.verify(t, f.plugin.codeFor(link), c), http.StatusUnauthorized)
	if _, err := f.plugin.peeker.PeekToken(context.Background(), link); err != nil {
		t.Fatal("the refused attempt must not burn the magic link")
	}
	for i := 0; i < emailCodeChallengeGuesses; i++ {
		wantCode(t, f.verify(t, f.plugin.codeFor(link), c), http.StatusUnauthorized)
	}
}

func TestEmailCode_DevModeLogsNoCode(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	p := NewEmailCodePlugin(EmailCodeConfig{DevMode: true})
	rig := newAuthRig(t, rigProd(), rigPlugins(p))
	w := rig.postJSON("/auth/email-code/send", map[string]string{"email": "dev@example.com"})
	wantCode(t, w, http.StatusOK)
	code := p.codeFor(mustCookie(t, w, p.cookieName()).Value)
	if strings.Contains(buf.String(), code) || strings.Contains(buf.String(), "dev@example.com") {
		t.Fatalf("dev log carries code or address: %s", buf.String())
	}
	if !strings.Contains(buf.String(), hashedIdentifier(code)) {
		t.Fatalf("dev log missing code hash: %s", buf.String())
	}
}

type failingLimitStore struct{}

func (failingLimitStore) Allow(context.Context, string, RateLimiterConfig) (bool, time.Duration, error) {
	return false, time.Second, errors.New("limiter store unreachable")
}

func TestEmailCode_GuessBudgetStoreErrorRefuses(t *testing.T) {
	f := newEmailCodeFixture(t, emailCodeOpts{})
	c, code := f.send(t, "eve@example.com")
	healthy := f.plugin.address
	f.plugin.address = newScopedRateLimiter(RateLimiterConfig{MaxAttempts: 10, Window: time.Hour, BlockDuration: time.Hour, Store: failingLimitStore{}}, "emailcode_address")
	for i := 0; i <= emailCodeChallengeGuesses; i++ {
		wantCode(t, f.verify(t, code, c), http.StatusServiceUnavailable)
	}
	if _, err := f.plugin.peeker.PeekToken(context.Background(), c.Value); err != nil {
		t.Fatal("a store error must not drop the challenge")
	}
	f.plugin.address = healthy
	wantCode(t, f.verify(t, code, c), http.StatusOK)
}

type noCheckerUsers struct{ UserStore }

func TestMailboxSignInRefusesStoreWithoutVerifiedChecker(t *testing.T) {
	users := newMemoryUserStore()
	seedUser(t, users, "ida@example.com", "pw-irrelevant-3")
	sender := &recordingMailer{}
	p := NewEmailCodePlugin(EmailCodeConfig{EmailSender: sender})
	rig := newAuthRig(t, rigProd(), rigUserStore(noCheckerUsers{users}), rigConfig(func(c *AuthConfig) {
		c.SessionCookie = "session_id"
	}), rigPlugins(p))
	f := &emailCodeFixture{mgr: rig.mgr, plugin: p, sender: sender, r: rig.router}
	c, code := f.send(t, "ida@example.com")
	w := f.verify(t, code, c)
	wantErrReason(t, w, http.StatusInternalServerError, reasonStoreNoVerifiedChecker.Code())
	if findCookie(w, "session_id") != nil {
		t.Fatal("no session for a sign-in the store cannot judge")
	}
}

func TestEmailCode_SentToNamesTheBrowsersAddress(t *testing.T) {
	f := newEmailCodeFixture(t, emailCodeOpts{})
	c, code := f.send(t, "ada@example.com")
	ask := func(cookies ...*http.Cookie) string {
		r := httptest.NewRequest(http.MethodGet, "/sign-in/code", nil)
		for _, ck := range cookies {
			r.AddCookie(ck)
		}
		return f.plugin.SentTo(r)
	}
	if got := ask(c); got != "ada@example.com" {
		t.Errorf("SentTo = %q, want ada@example.com", got)
	}
	forged, foreign := *c, *c
	forged.Value = "not-a-challenge"
	link, err := createPurposeToken(context.Background(), f.plugin.tokenStore, purposeMagicLink, "ada@example.com", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	foreign.Value = link
	if got := ask() + ask(&forged) + ask(&foreign); got != "" {
		t.Errorf("SentTo = %q for non-challenge browser", got)
	}
	f.verify(t, code, c)
	if got := ask(c); got != "" {
		t.Errorf("SentTo = %q after code was used", got)
	}
}

// ─── cross-flow token purpose binding ───────────────────────────────────────

type tokenPurposeHarness struct {
	t            *testing.T
	rig          *authRig
	store        *hookPasswordUserStore
	resetSender  *recordingMailer
	verifySender *recordingMailer
	magicSender  *recordingMailer
	victimEmail  string
	victimID     string
}

func newTokenPurposeHarnessOn(t *testing.T, tokenStore MagicLinkTokenStore) *tokenPurposeHarness {
	t.Helper()
	store := newHookPasswordUserStore()
	resetSender, verifySender, magicSender := &recordingMailer{}, &recordingMailer{}, &recordingMailer{}
	rig := newAuthRig(t,
		rigUserStore(store),
		rigConfig(func(c *AuthConfig) {
			c.SessionTTL, c.SessionCookie = time.Hour, "session_id"
			c.MailAddressRateLimit = &RateLimiterConfig{MaxAttempts: 100, Window: time.Minute}
		}),
		rigCore(),
		rigPlugins(
			NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "http://localhost", TokenTTL: time.Hour, EmailSender: resetSender, TokenStore: tokenStore}),
			NewEmailVerificationPlugin(EmailVerificationConfig{BaseURL: "http://localhost", EmailSender: verifySender, TokenStore: tokenStore}),
			NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "http://localhost", EmailSender: magicSender, TokenStore: tokenStore}),
		),
	)
	u := rig.seedUser("v@example.com", "oldpw123")
	return &tokenPurposeHarness{
		t: t, rig: rig, store: store,
		resetSender: resetSender, verifySender: verifySender, magicSender: magicSender,
		victimEmail: "v@example.com", victimID: u.GetID(),
	}
}

func (h *tokenPurposeHarness) mintToken(path string, payload any, sender *recordingMailer, opts ...reqOption) string {
	h.t.Helper()
	got := make(chan string, 1)
	sender.onSend = func(_ context.Context, _, body string) error {
		select {
		case got <- body:
		default:
		}
		return nil
	}
	wantCode(h.t, h.rig.postJSON(path, payload, opts...), http.StatusOK)
	var body string
	select {
	case body = <-got:
	case <-time.After(5 * time.Second):
		h.t.Fatalf("timed out waiting for email from %s", path)
	}
	tok := extractTokenFromBody(body)
	if tok == "" {
		h.t.Fatalf("no token in email body for %s: %q", path, body)
	}
	return tok
}

func (h *tokenPurposeHarness) mintResetToken() string {
	return h.mintToken("/auth/forgot-password", map[string]string{"email": h.victimEmail}, h.resetSender)
}

func (h *tokenPurposeHarness) mintVerificationToken() string {
	_, c := h.rig.mintSession(h.victimID)
	return h.mintToken("/auth/send-verification", map[string]string{}, h.verifySender, withCookie(c))
}

func (h *tokenPurposeHarness) mintMagicLinkToken() string {
	return h.mintToken("/auth/magic-link/send", map[string]string{"email": h.victimEmail}, h.magicSender)
}

func (h *tokenPurposeHarness) attemptReset(tok string) int {
	return h.rig.postJSON("/auth/reset-password", map[string]string{"token": tok, "password": "attackerpw1"}).Code
}

func (h *tokenPurposeHarness) attemptVerifyEmail(tok string) int {
	_, c := h.rig.mintSession(h.victimID)
	return h.rig.get("/auth/verify-email?token="+tok, withCookie(c)).Code
}

func (h *tokenPurposeHarness) attemptMagicVerify(tok string) int {
	return h.rig.postForm("/auth/magic-link/verify", url.Values{"token": {tok}}, withReqHeader("Sec-Fetch-Site", "same-origin")).Code
}

func (h *tokenPurposeHarness) passwordHash() string {
	h.t.Helper()
	_, hash, err := h.store.FindByEmail(context.Background(), h.victimEmail)
	if err != nil {
		h.t.Fatalf("FindByEmail: %v", err)
	}
	return hash
}

func (h *tokenPurposeHarness) assertTokenRefusedAtReset(tok, label, where string) {
	h.t.Helper()
	before := h.passwordHash()
	if code := h.attemptReset(tok); code != http.StatusUnauthorized {
		h.t.Errorf("SECURITY: [token-purpose] %s at /auth/reset-password%s: got %d, want 401", label, where, code)
	}
	if after := h.passwordHash(); after != before {
		h.t.Errorf("SECURITY: [token-purpose] %s changed victim's password hash%s", label, where)
	}
}

func (h *tokenPurposeHarness) assertResetTokenRefusedElsewhere(where string) {
	h.t.Helper()
	if code := h.attemptVerifyEmail(h.mintResetToken()); code != http.StatusUnauthorized {
		h.t.Errorf("SECURITY: [token-purpose] reset token at /auth/verify-email%s: got %d, want 401", where, code)
	}
	if ok, _ := h.store.IsEmailVerified(context.Background(), h.victimID); ok {
		h.t.Error("SECURITY: [token-purpose] reset token marked victim's email verified" + where)
	}
	if code := h.attemptMagicVerify(h.mintResetToken()); code != http.StatusUnauthorized {
		h.t.Errorf("SECURITY: [token-purpose] reset token at /auth/magic-link/verify%s: got %d, want 401", where, code)
	}
	if _, _, err := h.store.FindByEmail(context.Background(), h.victimID); err == nil {
		h.t.Error("SECURITY: [token-purpose] reset token auto-created an account keyed by userID")
	}
}

func (h *tokenPurposeHarness) assertEachFlowServesOwnToken() {
	if code := h.attemptReset(h.mintResetToken()); code != http.StatusOK {
		h.t.Errorf("reset token at /auth/reset-password: got %d, want 200", code)
	}
	if code := h.attemptVerifyEmail(h.mintVerificationToken()); code != http.StatusOK {
		h.t.Errorf("verification token at /auth/verify-email: got %d, want 200", code)
	}
	if code := h.attemptMagicVerify(h.mintMagicLinkToken()); code != http.StatusFound {
		h.t.Errorf("magic-link token at /auth/magic-link/verify: got %d, want 302", code)
	}
}

func TestSharedStoreStillServesOwnFlows(t *testing.T) {
	newTokenPurposeHarnessOn(t, newSQLStore(t)).assertEachFlowServesOwnToken()
}

func TestVerificationTokenCannotResetPassword(t *testing.T) {
	h := newTokenPurposeHarnessOn(t, newSQLStore(t))
	h.assertTokenRefusedAtReset(h.mintVerificationToken(), "verification token", "")
}

func TestResetTokenCannotDriveOtherFlows(t *testing.T) {
	newTokenPurposeHarnessOn(t, newSQLStore(t)).assertResetTokenRefusedElsewhere("")
}

func TestMagicLinkTokenCannotResetPassword(t *testing.T) {
	h := newTokenPurposeHarnessOn(t, newSQLStore(t))
	tok := h.mintMagicLinkToken()
	if code := h.attemptReset(tok); code != http.StatusUnauthorized {
		t.Errorf("SECURITY: [token-purpose] magic-link token at /auth/reset-password: got %d, want 401", code)
	}
	if code := h.attemptMagicVerify(tok); code != http.StatusFound {
		t.Errorf("SECURITY: [token-purpose] magic-link token was consumed by reset endpoint; got %d, want 302", code)
	}
}

// nonPeekingTokenStore exposes only the bare MagicLinkTokenStore methods
// (no PeekToken, no DeleteTokensForPayload) so the post-redeem purpose check runs.
type nonPeekingTokenStore struct{ inner *SQLMagicLinkTokenStore }

func (s *nonPeekingTokenStore) CreateToken(ctx context.Context, payload string, ttl time.Duration) (string, error) {
	return s.inner.CreateToken(ctx, payload, ttl)
}
func (s *nonPeekingTokenStore) RedeemToken(ctx context.Context, token string) (string, error) {
	return s.inner.RedeemToken(ctx, token)
}
func (s *nonPeekingTokenStore) Cleanup(ctx context.Context) (int, error) {
	return s.inner.Cleanup(ctx)
}

func newNonPeekingHarness(t *testing.T) *tokenPurposeHarness {
	t.Helper()
	s := &nonPeekingTokenStore{inner: newSQLStore(t)}
	if _, ok := any(s).(MagicLinkTokenPeeker); ok {
		t.Fatal("nonPeekingTokenStore must not implement MagicLinkTokenPeeker")
	}
	if _, ok := any(s).(MagicLinkTokenPurger); ok {
		t.Fatal("nonPeekingTokenStore must not implement MagicLinkTokenPurger")
	}
	return newTokenPurposeHarnessOn(t, s)
}

func TestNonPeekingStoreStillServesOwnFlows(t *testing.T) {
	newNonPeekingHarness(t).assertEachFlowServesOwnToken()
}

func TestNonPeekingStoreRefusesVerificationTokenAtReset(t *testing.T) {
	h := newNonPeekingHarness(t)
	h.assertTokenRefusedAtReset(h.mintVerificationToken(), "verification token", " on a non-peeking store")
}

func TestNonPeekingStoreRefusesResetTokenElsewhere(t *testing.T) {
	newNonPeekingHarness(t).assertResetTokenRefusedElsewhere(" on a non-peeking store")
}

func TestNonPeekingStoreRefusesMagicLinkTokenAtReset(t *testing.T) {
	h := newNonPeekingHarness(t)
	h.assertTokenRefusedAtReset(h.mintMagicLinkToken(), "magic-link token", " on a non-peeking store")
}

func TestNonPeekingStoreBurnsMisdirectedToken(t *testing.T) {
	h := newNonPeekingHarness(t)
	tok := h.mintMagicLinkToken()
	if code := h.attemptReset(tok); code != http.StatusUnauthorized {
		t.Fatalf("magic-link token at /auth/reset-password: got %d, want 401", code)
	}
	if code := h.attemptMagicVerify(tok); code != http.StatusUnauthorized {
		t.Errorf("misdirected token on non-peeking store: got %d, want 401 (consumed)", code)
	}
}
