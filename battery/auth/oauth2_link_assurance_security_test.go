package auth

// The OAuth link adds a sign-in method to an account. Password change,
// passkey management and API-token mint hold one bar there on an account
// with a second factor: only a cookie session that passed it. The link
// route held the pending check alone, so a session minted before
// enrollment (never stepped up, and refused by those siblings) could
// still bind an identity to the account.
//
// Property: only a session that is neither pending nor, on an account
// with a second factor, unverified starts or finishes a link.
// Surfaces: GET {basePath}/oauth/{provider}/link and the callback's link
// branch.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const linkAssuranceEmail = "victim@example.com"

type linkAssuranceRig struct {
	t     *testing.T
	r     http.Handler
	store *memoryUserStore
	op    *OAuth2Plugin
}

func newLinkAssuranceRig(t *testing.T) *linkAssuranceRig {
	t.Helper()
	store := newMemoryUserStore()
	hash, err := HashPassword("victim-password-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateUser(context.Background(), linkAssuranceEmail, hash, []string{"user"}); err != nil {
		t.Fatal(err)
	}
	mgr := New(AuthConfig{
		JWTSecret:           "link-secret-0123456789abcdef-0123456789abcdef",
		SessionCookie:       "session_id",
		SessionTTL:          24 * time.Hour,
		UserStore:           store,
		AllowInMemoryStores: true,
	})
	mgr.Use(NewCorePlugin().WithTwoFactorURL("/login/2fa"))
	mgr.Use(NewTwoFAPlugin(TwoFAConfig{RateLimit: &RateLimiterConfig{MaxAttempts: 1000, Window: time.Minute, BlockDuration: time.Minute}}))
	mgr.Use(NewOAuth2Plugin(OAuth2Config{
		Providers: map[string]OAuth2Provider{"mock": &stubOAuthProvider{
			name: "mock", userInfo: &OAuth2UserInfo{ID: "prov-id-1", Email: linkAssuranceEmail, EmailVerified: true}}},
		StateSecret:  "test-secret-state-01",
		TwoFactorURL: "/login/2fa",
	}))
	if err := mgr.Init(nil); err != nil {
		t.Fatal(err)
	}
	op, err := PluginAs[*OAuth2Plugin](mgr, "oauth2")
	if err != nil {
		t.Fatal(err)
	}
	return &linkAssuranceRig{t: t, r: mountOAuth2Routes(mgr), store: store, op: op}
}

func (g *linkAssuranceRig) do(method, path, body, cookie string) *httptest.ResponseRecorder {
	g.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != "" {
		req.Header.Set("Cookie", "session_id="+cookie)
	}
	w := httptest.NewRecorder()
	g.r.ServeHTTP(w, req)
	return w
}

func (g *linkAssuranceRig) login() string {
	g.t.Helper()
	w := g.do(http.MethodPost, "/auth/login", `{"email":"`+linkAssuranceEmail+`","password":"victim-password-1"}`, "")
	if w.Code != http.StatusOK {
		g.t.Fatalf("login: %d %s", w.Code, w.Body.String())
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == "session_id" {
			return c.Value
		}
	}
	g.t.Fatal("login set no session cookie")
	return ""
}

func (g *linkAssuranceRig) enroll(cookie string) string {
	g.t.Helper()
	w := g.do(http.MethodPost, "/auth/2fa/enroll", "", cookie)
	var er struct {
		Secret string `json:"secret"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &er)
	if w = g.do(http.MethodPost, "/auth/2fa/verify", fmt.Sprintf(`{"code":%q}`, totpNow(er.Secret)), cookie); w.Code != http.StatusOK {
		g.t.Fatalf("2fa verify: %d %s", w.Code, w.Body.String())
	}
	return steppedUpSessionCookie(g.t, w, "session_id", cookie)
}

// callback finishes a link flow for the account under cookie.
func (g *linkAssuranceRig) callback(cookie string) int {
	g.t.Helper()
	victim, _, err := g.store.FindByEmail(context.Background(), linkAssuranceEmail)
	if err != nil {
		g.t.Fatal(err)
	}
	state, err := g.op.generateState("mock", victim.GetID())
	if err != nil {
		g.t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/auth/oauth/mock/callback?state="+state+"&code=fakecode", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.AddCookie(&http.Cookie{Name: g.op.stateCookieName(), Value: state})
	req.AddCookie(&http.Cookie{Name: "session_id", Value: cookie})
	w := httptest.NewRecorder()
	g.r.ServeHTTP(w, req)
	return w.Code
}

func (g *linkAssuranceRig) linked() bool {
	g.t.Helper()
	_, err := g.store.FindByOAuth(context.Background(), "mock", "prov-id-1")
	return err == nil && !errors.Is(err, ErrUserNotFound)
}

func TestOAuthLinkNeedsSecondFactor(t *testing.T) {
	g := newLinkAssuranceRig(t)
	early := g.login()
	owner := g.login()
	owner = g.enroll(owner)

	// The siblings' bar, in the same rig: the pre-enrollment session does not change the password.
	body := `{"current_password":"victim-password-1","password":"another-password-1"}`
	if w := g.do(http.MethodPost, "/auth/password", body, early); w.Code != http.StatusForbidden {
		t.Fatalf("rig: password change with a pre-enrollment session = %d, want 403", w.Code)
	}

	if w := g.do(http.MethodGet, "/auth/oauth/mock/link", "", early); w.Code != http.StatusForbidden {
		t.Errorf("SECURITY: [oauth-link-second-factor] a session that predates 2FA enrollment started a link (status %d)", w.Code)
	}
	if code, linked := g.callback(early), g.linked(); code != http.StatusForbidden || linked {
		t.Errorf("SECURITY: [oauth-link-second-factor] a session that predates 2FA enrollment finished a link (status %d, linked %v)", code, linked)
	}

	// On a 2FA account the password alone leaves the session pending until the challenge passes.
	pending := g.login()
	if w := g.do(http.MethodGet, "/auth/oauth/mock/link", "", pending); w.Code != http.StatusForbidden {
		t.Errorf("a pending session started a link (status %d)", w.Code)
	}
	if code, linked := g.callback(pending), g.linked(); code != http.StatusForbidden || linked {
		t.Errorf("a pending session finished a link (status %d, linked %v)", code, linked)
	}

	if w := g.do(http.MethodGet, "/auth/oauth/mock/link", "", owner); w.Code != http.StatusFound {
		t.Errorf("the session that passed the factor could not start a link (status %d)", w.Code)
	}
	if code, linked := g.callback(owner), g.linked(); code != http.StatusFound || !linked {
		t.Errorf("the session that passed the factor could not finish a link (status %d, linked %v)", code, linked)
	}
}
