package auth

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/middleware"
)

func echoToken(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(CSRFToken(r))) }

func csrfVisit(t *testing.T, h http.Handler, cookies ...*http.Cookie) (*http.Cookie, string) {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	set := w.Result().Cookies()
	if len(set) == 0 {
		return nil, w.Body.String()
	}
	return set[0], w.Body.String()
}

func csrfPost(h http.Handler, token, server string, cookies ...*http.Cookie) int {
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r = r.WithContext(WithServerCSRFToken(r.Context(), server))
	r.Header.Set(CSRFHeaderName, token)
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code
}

// TestCSRFInABrowserBuild: the app in the browser shares an origin, and so
// every script-readable cookie, with the server that sent it, and its worker
// starts again many times while a page stays open.
func TestCSRFInABrowserBuild(t *testing.T) {
	native := CSRF()(http.HandlerFunc(echoToken))
	t.Setenv("GOFASTR_WASM_HOST", "browser")
	t.Setenv("GOFASTR_SECRET", "kept in this browser") // not-a-secret: for this test
	before, after := CSRF()(http.HandlerFunc(echoToken)), CSRF()(http.HandlerFunc(echoToken))

	servers, serverToken := csrfVisit(t, native)
	own, token := csrfVisit(t, before, servers)
	if servers.Name != CSRFCookieName || own.Name != "gofastr_"+CSRFCookieName || own.HttpOnly || own.SameSite != http.SameSiteLaxMode {
		t.Fatalf("cookies %v and %v", servers, own)
	}
	if again, _ := csrfVisit(t, after, servers, own); again != nil {
		t.Errorf("a restart made another cookie: %v", again)
	}
	if again, _ := csrfVisit(t, native, own, servers); again != nil {
		t.Errorf("the app in the browser took the server's cookie: %v", again)
	}

	t.Setenv("GOFASTR_SECRET", "of another browser") // not-a-secret: for this test
	elsewhere := CSRF()(http.HandlerFunc(echoToken))
	planted := &http.Cookie{Name: own.Name, Value: "planted"}
	for name, c := range map[string]struct {
		h             http.Handler
		token, server string
		cookie        *http.Cookie
		want          int
	}{
		"its own token":                       {before, token, "", own, 200},
		"after a restart":                     {after, token, "", own, 200},
		"in another browser":                  {elsewhere, token, "", own, 403},
		"the server's token":                  {after, serverToken, "", own, 403},
		"the server's, which the caller has":  {after, serverToken, middleware.MaskCSRFToken(servers.Value), own, 200},
		"another, while the caller has one":   {after, "other", serverToken, own, 403},
		"the server's beside a planted one":   {after, serverToken, serverToken, planted, 403},
		"the server's to a server":            {native, serverToken, serverToken, servers, 200},
		"another to a server, named the same": {native, "other", "other", servers, 403},
	} {
		if got := csrfPost(c.h, c.token, c.server, c.cookie, servers); got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(servers)
	r.AddCookie(own)
	if !(middleware.CSRFConfig{}).Carries(withHeader(r, CSRFToken(r)), own.Value) {
		t.Error("a page outside the middleware holds the server's token")
	}
}

// An app can have the token sent elsewhere, and in larger forms.
func TestCSRFInABrowserBuildLooksWhereTheAppSays(t *testing.T) {
	t.Setenv("GOFASTR_WASM_HOST", "browser")
	h := CSRF(func(c *middleware.CSRFConfig) { c.HeaderName, c.FormField, c.MaxFormBytes = "X-Token", "token", 2<<20 })(http.HandlerFunc(echoToken))
	own, _ := csrfVisit(t, h)
	form := func(field, token string) *http.Request {
		body := url.Values{"a": {strings.Repeat("x", 1<<20)}, field: {token}}.Encode()
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return r
	}
	header := httptest.NewRequest(http.MethodPost, "/", nil)
	header.Header.Set("X-Token", "the server's")
	for name, c := range map[string]struct {
		r    *http.Request
		want int
	}{
		"its header": {header, 200}, "its field": {form("token", "the server's"), 200}, "another field": {form(CSRFFormField, "the server's"), 403},
		"another token": {form("token", "of nobody"), 403},
	} {
		c.r.AddCookie(own)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, c.r.WithContext(WithServerCSRFToken(t.Context(), "the server's")))
		if w.Code != c.want {
			t.Errorf("%s: %d, want %d", name, w.Code, c.want)
		}
	}
}

func withHeader(r *http.Request, token string) *http.Request {
	r.Header.Set(CSRFHeaderName, token)
	return r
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
	mgr := New(AuthConfig{DevMode: true})
	mgr.Use(p)
	if err := mgr.Init(nil); err != nil {
		t.Fatal(err)
	}
	if err := factorIs(p, &BasicUser{ID: "ana"}, true); err != nil {
		t.Error(err)
	}
}

func TestSessionManagerNamesWhoSignedTheUserIn(t *testing.T) {
	mgr, factors, _, user := newBuiltInAssuranceRig(t)
	var got *AuthManager
	var factor bool
	h := SessionMiddleware(mgr)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got, factor = SessionManager(r.Context()) }))
	visit := func(token string) {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.AddCookie(&http.Cookie{Name: mgr.Config().SessionCookie, Value: token})
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
	session, _, err := mgr.MintSession(t.Context(), user.GetID(), mgr.Config().SessionTTL)
	if err != nil {
		t.Fatal(err)
	}
	if visit("nobody's"); got != nil || factor {
		t.Errorf("without a session: %v, %v", got, factor)
	}
	if visit(session.Token); got != mgr || factor {
		t.Errorf("with a session: %v, %v", got == mgr, factor)
	}
	if err := mgr.SessionStore().(SessionTwoFAMarker).MarkTwoFactorVerified(t.Context(), session.Token); err != nil {
		t.Fatal(err)
	}
	if visit(session.Token); got != mgr || !factor {
		t.Errorf("after the challenge: %v, %v", got == mgr, factor)
	}

	other := NewMemoryTwoFAStore()
	if err := other.SetTwoFA(t.Context(), user.GetID(), &TwoFAState{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if factors.SetStore(NewMemoryTwoFAStore()); factorIs(factors, user, false) != nil {
		t.Error("the plugin still asks the store it had")
	}
	if factors.SetStore(other); factorIs(factors, user, true) != nil {
		t.Error("the plugin does not ask the store it was given")
	}
}
