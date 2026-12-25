package auth

import (
	"context"
	"encoding/base64"
	"fmt"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/router"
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
