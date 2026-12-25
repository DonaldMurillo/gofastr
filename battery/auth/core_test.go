package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/internal/devstate"
	"github.com/DonaldMurillo/gofastr/internal/handlertest"
)

// ─── Password, JWT & middleware basics ──────────────────────────────────────

// testUser is a helper User implementation for tests.
type testUser struct {
	id    string
	email string
	roles []string
}

func (u *testUser) GetID() string      { return u.id }
func (u *testUser) GetEmail() string   { return u.email }
func (u *testUser) GetRoles() []string { return u.roles }

func TestHashAndCheckPassword(t *testing.T) {
	const password = "super-secret-123!"
	hash, err := HashPassword(password)
	if err != nil || hash == "" || hash == password {
		t.Fatalf("HashPassword = (%q, %v)", hash, err)
	}
	if !CheckPassword(password, hash) || CheckPassword("wrong-password", hash) {
		t.Fatal("CheckPassword returned unexpected result")
	}
}

func TestJWTGenerateAndValidate(t *testing.T) {
	j := NewJWTAuth("test-secret-key", time.Hour)
	token, err := j.GenerateToken(&testUser{id: "user-1", email: "alice@example.com", roles: []string{"admin", "editor"}})
	if err != nil || token == "" {
		t.Fatalf("GenerateToken = (%q, %v)", token, err)
	}
	claims, err := j.ValidateToken(token)
	if err != nil {
		t.Fatalf("ValidateToken: %v", err)
	}
	if claims.UserID != "user-1" || claims.Email != "alice@example.com" || !slices.Equal(claims.Roles, []string{"admin", "editor"}) {
		t.Errorf("claims = %+v", claims)
	}
}

func TestJWTExpiredTokenRejected(t *testing.T) {
	j := NewJWTAuth("test-secret-key", -time.Second)
	token, err := j.GenerateToken(&testUser{id: "user-1", email: "alice@example.com", roles: []string{"admin"}})
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	if _, err := j.ValidateToken(token); err == nil {
		t.Fatal("ValidateToken should reject expired tokens")
	}
}

func TestJWTInvalidSignature(t *testing.T) {
	j1, j2 := NewJWTAuth("secret-A", time.Hour), NewJWTAuth("secret-B", time.Hour)
	token, err := j1.GenerateToken(&testUser{id: "user-1", email: "alice@example.com", roles: []string{"admin"}})
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	if _, err := j2.ValidateToken(token); err == nil {
		t.Fatal("ValidateToken should reject token with wrong signature")
	}
}

func TestRequireAuthRejectsMissingToken(t *testing.T) {
	called := false
	srv := RequireAuth(NewJWTAuth("test-secret-key", time.Hour))(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))
	rec := serveReq(srv, http.MethodGet, "/protected", nil)
	if called {
		t.Fatal("inner handler should not be called when token is missing")
	}
	wantCode(t, rec, http.StatusUnauthorized)
}

func TestRequireAuthAcceptsValidToken(t *testing.T) {
	j := NewJWTAuth("test-secret-key", time.Hour)
	token, err := j.GenerateToken(&testUser{id: "user-1", email: "alice@example.com", roles: []string{"admin"}})
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	var gotUser User
	srv := RequireAuth(j)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUser = GetCurrentUser(r.Context())
		w.WriteHeader(http.StatusOK)
	}))
	rec := serveReq(srv, http.MethodGet, "/protected", nil, withBearer(token))
	wantCode(t, rec, http.StatusOK)
	if gotUser == nil || gotUser.GetID() != "user-1" {
		t.Fatalf("gotUser = %v, want user-1", gotUser)
	}
}

func TestRequireRoleRejectsWrongRole(t *testing.T) {
	user := &testUser{id: "user-1", email: "alice@example.com", roles: []string{"editor"}}
	called := false
	srv := RequireRole("admin")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))
	rec := serveReq(srv, http.MethodGet, "/admin-only", nil, withCtx(func(c context.Context) context.Context { return handler.SetUser(c, user) }))
	if called {
		t.Fatal("inner handler should not be called for wrong role")
	}
	wantCode(t, rec, http.StatusForbidden)
}

func TestRequireRoleAcceptsCorrectRole(t *testing.T) {
	user := &testUser{id: "user-1", email: "alice@example.com", roles: []string{"admin", "editor"}}
	called := false
	srv := RequireRole("admin")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))
	rec := serveReq(srv, http.MethodGet, "/admin-only", nil, withCtx(func(c context.Context) context.Context { return handler.SetUser(c, user) }))
	wantCode(t, rec, http.StatusOK)
	if !called {
		t.Fatal("inner handler should be called for correct role")
	}
}

func TestGetCurrentUserNil(t *testing.T) {
	if u := GetCurrentUser(context.Background()); u != nil {
		t.Fatal("expected nil user from empty context")
	}
}

func TestGenerateTokenNilUser(t *testing.T) {
	if _, err := NewJWTAuth("secret", time.Hour).GenerateToken(nil); err == nil {
		t.Fatal("expected error for nil user")
	}
}

// ─── AuthManager construction, CorePlugin routes & lifecycle ────────────────

func TestAuthManager_New(t *testing.T) {
	mgr := New(AuthConfig{JWTSecret: "test-secret"})
	if mgr.Name() != "auth" {
		t.Fatalf("expected name 'auth', got %q", mgr.Name())
	}
	if mgr.SessionStore() == nil {
		t.Fatal("expected default session store")
	}
}

func TestAuthManager_UseRegistersPlugins(t *testing.T) {
	mgr := New(AuthConfig{})
	mgr.Use(NewCorePlugin())
	if _, ok := mgr.Plugin("core"); !ok {
		t.Fatal("core plugin should be registered")
	}
}

func TestAuthManager_UseDuplicatePanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic on duplicate plugin")
		}
	}()
	mgr := New(AuthConfig{})
	mgr.Use(NewCorePlugin())
	mgr.Use(NewCorePlugin())
}

func TestNew_NoCoreRoutesUntilUse(t *testing.T) {
	mgr := New(AuthConfig{DevMode: true})
	if _, ok := mgr.Plugin("core"); ok {
		t.Fatal("New must not install the core plugin; Plugin(\"core\") should be absent until Use")
	}
	wantCode(t, serveReq(mountRoutes(mgr), http.MethodGet, "/auth/me", nil), http.StatusNotFound)

	mgr.Use(NewCorePlugin())
	if _, ok := mgr.Plugin("core"); !ok {
		t.Fatal("Use(NewCorePlugin()) must register the core plugin")
	}
	if err := mgr.Init(nil); err != nil {
		t.Fatalf("Init after Use: %v", err)
	}
	wantCode(t, serveReq(mountRoutes(mgr), http.MethodGet, "/auth/me", nil), http.StatusUnauthorized)
}

func TestCorePlugin_Register(t *testing.T) {
	r := newAuthRig(t, rigCore())
	w := r.postJSON("/auth/register", map[string]string{"email": "new@example.com", "password": "password123"})
	wantCode(t, w, http.StatusAccepted)
	for _, h := range []string{"Cache-Control", "Pragma", "Expires"} {
		if got := w.Header().Get(h); got != "" {
			t.Errorf("registration response %s = %q, want no credential header", h, got)
		}
	}
	resp := decodeJSONMap(t, w)
	if accepted, _ := resp["accepted"].(bool); !accepted {
		t.Fatalf("expected {\"accepted\":true}, got %v", resp)
	}
	u, _, err := r.mgr.UserStore().FindByEmail(context.Background(), "new@example.com")
	if err != nil || u == nil || u.GetEmail() != "new@example.com" {
		t.Fatalf("created user = (%v, %v)", u, err)
	}
}

func TestCorePlugin_LoginLogout(t *testing.T) {
	r := newAuthRig(t, rigCore())
	r.seedUser("alice@test.com", "hunter22")
	w := r.postJSON("/auth/login", map[string]string{"email": "alice@test.com", "password": "hunter22"})
	wantCode(t, w, http.StatusOK)
	if !strings.Contains(w.Header().Get("Set-Cookie"), "session_id=") {
		t.Fatalf("expected session cookie, got %q", w.Header().Get("Set-Cookie"))
	}
	if _, hasToken := decodeJSONMap(t, w)["token"]; !hasToken {
		t.Fatal("expected JWT token in login response")
	}
	cookie := mustCookie(t, w, "session_id")
	wantCode(t, r.do(http.MethodPost, "/auth/logout", nil, withCookie(cookie)), http.StatusNoContent)
}

func TestCorePlugin_LoginBadPassword(t *testing.T) {
	r := newAuthRig(t, rigCore())
	r.seedUser("alice@test.com", "hunter22")
	wantCode(t, r.postJSON("/auth/login", map[string]string{"email": "alice@test.com", "password": "wrong"}), http.StatusUnauthorized)
}

func TestCorePlugin_Me(t *testing.T) {
	r := newAuthRig(t, rigCore())
	r.seedUser("alice@test.com", "hunter22")
	w := r.get("/auth/me", withCookie(r.loginCookie("alice@test.com", "hunter22")))
	wantCode(t, w, http.StatusOK)
	if decodeJSONMap(t, w)["userId"] == nil {
		t.Fatal("expected userId in me response")
	}
}

func TestCorePlugin_MeUnauthenticated(t *testing.T) {
	r := newAuthRig(t, rigCore())
	wantCode(t, r.get("/auth/me"), http.StatusUnauthorized)
}

func TestCorePlugin_RegisterDuplicateEmail(t *testing.T) {
	r := newAuthRig(t, rigCore())
	r.seedUser("alice@test.com", "hunter22")
	// Anti-enumeration: taken address answers uniform 202 {"accepted":true}.
	wantCode(t, r.postJSON("/auth/register", map[string]string{"email": "alice@test.com", "password": "newpass1"}), http.StatusAccepted)
}

func TestAuthManager_PluginLifecycle(t *testing.T) {
	mgr := New(AuthConfig{JWTSecret: "secret", AllowInMemoryStores: true})
	mgr.Use(NewCorePlugin())
	if err := mgr.Init(nil); err != nil {
		t.Fatalf("Init: %v", err)
	}
	ctx := context.Background()
	if err := mgr.OnStart(ctx); err != nil {
		t.Fatalf("OnStart: %v", err)
	}
	if err := mgr.OnStop(ctx); err != nil {
		t.Fatalf("OnStop: %v", err)
	}
}

func TestAuthManager_DevModeMintsJWT(t *testing.T) {
	mgr := New(AuthConfig{DevMode: true})
	mgr.Use(NewCorePlugin())
	if err := mgr.Init(nil); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if mgr.JWT() == nil {
		t.Fatal("DevMode should mint a JWT secret, leaving JWT() non-nil")
	}
}

func TestAuthConfig_DefaultsAreSecure(t *testing.T) {
	var cfg AuthConfig
	cfg.defaults()
	if !cfg.SessionSecure {
		t.Errorf("SessionSecure must default to true; got false")
	}
	if cfg.SessionCookie != "__Host-session" {
		t.Errorf("SessionCookie = %q, want __Host-session", cfg.SessionCookie)
	}
}

func TestAuthConfig_DevMode_RelaxedDefaults(t *testing.T) {
	cfg := AuthConfig{DevMode: true}
	cfg.defaults()
	if cfg.SessionSecure {
		t.Errorf("DevMode must allow Secure=false; got true")
	}
	if cfg.SessionCookie != "session_id" {
		t.Errorf("DevMode SessionCookie = %q, want session_id", cfg.SessionCookie)
	}
}

func TestLogin_TimingSafe_NoEnumerationByResponseTime(t *testing.T) {
	rl := RateLimiterConfig{MaxAttempts: 1000, Window: time.Hour, BlockDuration: time.Hour}
	r := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) {
		c.SessionCookie = "session_id"
		c.LoginRateLimit = &rl
	}), rigCore())
	r.seedUser("existing@example.com", "realpassword")

	measure(t, r.router, "existing@example.com", "wrongpassword")
	measure(t, r.router, "missing@example.com", "anypassword")

	const samples = 15
	exist := make([]time.Duration, 0, samples)
	missing := make([]time.Duration, 0, samples)
	for range samples {
		exist = append(exist, measure(t, r.router, "existing@example.com", "wrongpassword"))
		missing = append(missing, measure(t, r.router, "missing@example.com", "anypassword"))
	}
	slices.Sort(exist)
	slices.Sort(missing)
	existMedian, missingMedian := exist[samples/2], missing[samples/2]
	t.Logf("existing-median=%v  missing-median=%v", existMedian, missingMedian)
	if missingMedian*2 < existMedian {
		t.Fatalf("login is user-enumerable via timing: existing=%v missing=%v", existMedian, missingMedian)
	}
}

func measure(t *testing.T, r *router.Router, email, password string) time.Duration {
	t.Helper()
	start := time.Now()
	serveJSON(r, http.MethodPost, "/auth/login", map[string]string{"email": email, "password": password})
	return time.Since(start)
}

func TestAuthNotedOnlyWithMiddleware(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*AuthManager, *framework.App) error
		want  bool
	}{
		{"init alone", func(m *AuthManager, a *framework.App) error { return m.Init(a) }, false},
		{"middleware then init", func(m *AuthManager, a *framework.App) error { _ = SessionMiddleware(m); return m.Init(a) }, true},
		{"init then middleware", func(m *AuthManager, a *framework.App) error { err := m.Init(a); _ = SessionMiddleware(m); return err }, true},
		{"manager middleware", func(m *AuthManager, a *framework.App) error { err := m.Init(a); _ = m.Middleware(); return err }, true},
		{"require auth over the manager's JWT", func(m *AuthManager, a *framework.App) error { err := m.Init(a); _ = RequireAuth(m.JWT()); return err }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := framework.NewApp(framework.WithoutDefaultMiddleware())
			m := New(AuthConfig{DevMode: true, UserStore: newMemoryUserStore()})
			if err := tc.setup(m, app); err != nil {
				t.Fatal(err)
			}
			if app.AuthenticatorNoted() != tc.want {
				t.Fatalf("AuthenticatorNoted() = %v, want %v", app.AuthenticatorNoted(), tc.want)
			}
		})
	}
}

// ─── Config TTL, 2FA period & documented defaults ───────────────────────────

func TestNegativeSessionTTLRefused(t *testing.T) {
	err := New(AuthConfig{DevMode: true, SessionTTL: -time.Hour}).Init(nil)
	if err == nil || !strings.Contains(err.Error(), "SessionTTL") {
		t.Fatalf("Init with SessionTTL -1h: err = %v, want SessionTTL refusal", err)
	}
	if got := New(AuthConfig{DevMode: true}).Config().SessionTTL; got != 7*24*time.Hour {
		t.Fatalf("zero SessionTTL defaulted to %v, want 7 days", got)
	}
}

func TestEnrollURLCarriesPeriod(t *testing.T) {
	r := newAuthRig(t, rigProd(),
		rigConfig(func(c *AuthConfig) { c.SessionCookie = "session_id" }),
		rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), NewTwoFAPlugin(TwoFAConfig{Store: NewMemoryTwoFAStore(), Period: 60})),
	)
	r.seedUser("alice@test.com", "testpass")
	cookie := r.loginCookie("alice@test.com", "testpass")
	w := r.do(http.MethodPost, "/auth/2fa/enroll", nil, withCookie(cookie))
	wantCode(t, w, http.StatusOK)
	resp := decodeJSON[struct {
		URL string `json:"url"`
	}](t, w)
	u, err := url.Parse(resp.URL)
	if err != nil {
		t.Fatal(err)
	}
	if got := u.Query().Get("period"); got != "60" {
		t.Fatalf("otpauth period = %q, want 60 (url %s)", got, resp.URL)
	}
	if got := u.Query().Get("digits"); got != "6" {
		t.Fatalf("otpauth digits = %q, want 6", got)
	}
}

func TestDefaultArgon2Cost(t *testing.T) {
	hash, err := Argon2Hasher{}.Hash("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(hash, "$m=65536,t=3,p=2$") {
		t.Errorf("Argon2Hasher{} hashed with %s, want 64 MiB, t=3, p=2", hash)
	}
}

func TestDefaultPasskeyChallengeLasts5Minutes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newPasskeyFixture(t)
		alice := f.session(t, "u-alice")
		for wait, want := range map[time.Duration]bool{5*time.Minute - time.Second: true, 5*time.Minute + time.Second: false} {
			w := f.do(t, "POST", "/passkey/login/options", "", nil)
			var opts struct {
				PublicKey struct {
					Timeout int64 `json:"timeout"`
				} `json:"publicKey"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &opts); err != nil || opts.PublicKey.Timeout != 300_000 {
				t.Errorf("sign-in options timeout = %d ms, want 300000: %v", opts.PublicKey.Timeout, err)
			}
			ch := challengeOf(t, f.do(t, "POST", "/passkey/register/options", alice, nil))
			time.Sleep(wait)
			w = f.do(t, "POST", "/passkey/register", alice, registerBody(newFakeAuthenticator(t, coseAlgES256), ch))
			if got := w.Code == http.StatusCreated; got != want {
				t.Errorf("challenge after %v registered = %v, want %v: %d %s", wait, got, want, w.Code, w.Body)
			}
		}
	})
}

func TestDefaultPasskeyCapIs20(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newPasskeyFixture(t)
		for range 20 {
			f.enrol(t, "u-alice")
			time.Sleep(10 * time.Second)
		}
		if w := f.do(t, "POST", "/passkey/register/options", f.session(t, "u-alice"), nil); w.Code != http.StatusConflict {
			t.Errorf("options for a 21st passkey: %d %s, want 409", w.Code, w.Body)
		}
	})
}

func TestDefaultReauthProofLasts5Minutes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newPasskeyFixture(t)
		a := f.enrol(t, "u-alice")
		f.age(t, a)
		alice := f.session(t, "u-alice")
		for wait, want := range map[time.Duration]bool{5*time.Minute - time.Second: true, 5*time.Minute + time.Second: false} {
			proof := f.proof(t, alice, a, "u-alice")
			time.Sleep(wait)
			if err := f.redeem(alice, proof); (err == nil) != want {
				t.Errorf("proof after %v: %v, want accepted = %v", wait, err, want)
			}
		}
	})
}

func TestDefaultReauthNeedsAPasskeyOneHourOld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newPasskeyFixture(t)
		a := f.enrol(t, "u-alice")
		time.Sleep(time.Hour - 2*time.Second)
		refusedTooNew(t, f.do(t, "POST", "/passkey/reauth/options", f.session(t, "u-alice"), nil), "a passkey just under an hour old")
		time.Sleep(4 * time.Second)
		if w := f.reauth(t, f.session(t, "u-alice"), a, "u-alice"); w.Code != http.StatusOK {
			t.Errorf("step-up with a passkey over an hour old: %d %s", w.Code, w.Body)
		}
	})
}

// ─── Dev people ─────────────────────────────────────────────────────────────

func newDevPeople(t *testing.T) devPeople {
	t.Helper()
	return devPeople{New(AuthConfig{DevMode: true, JWTSecret: "s", UserStore: NewEntityUserStore(setupTestDB(t), "users"), SessionStore: NewMemorySessionStore()})}
}

func TestDevSessionSignsInByEmailOrID(t *testing.T) {
	p := newDevPeople(t)
	ctx := context.Background()
	ada, err := p.DevCreateUser(ctx, "Ada@Example.com", "", []string{"admin"})
	if err != nil {
		t.Fatal(err)
	}
	bob, err := p.DevCreateUser(ctx, "bob@example.com", "a long password", nil)
	if err != nil || !slices.Equal(bob.Roles, p.m.DefaultRoles()) || !slices.Equal(ada.Roles, []string{"admin"}) {
		t.Fatalf("bob = %+v, ada = %+v, %v", bob, ada, err)
	}
	if _, hash, err := p.m.UserStore().FindByEmail(ctx, "bob@example.com"); err != nil || !CheckPassword("a long password", hash) {
		t.Errorf("bob's password does not sign in: %v", err)
	}
	var seen User
	h := SessionMiddleware(p.m)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { seen = GetCurrentUser(r.Context()) }))
	for _, who := range []string{"ada@example.com", "ADA@example.com", ada.ID} {
		cookie, err := p.DevSession(ctx, who)
		if err != nil {
			t.Fatalf("%s: %v", who, err)
		}
		seen = nil
		serveReq(h, http.MethodGet, "/", nil, withCookie(cookie))
		if seen == nil || seen.GetID() != ada.ID {
			t.Errorf("%s signed in as %v", who, seen)
		}
	}
	if _, err := p.DevSession(ctx, "eve@example.com"); err == nil || !strings.Contains(err.Error(), "dev_users") {
		t.Errorf("no such user: %v", err)
	}
	users, total, err := p.DevUsers(ctx, 10)
	if err != nil || total != 2 || len(users) != 2 {
		t.Errorf("users = %+v, %d, %v", users, total, err)
	}
}

func TestDevAccountWithNoRoles(t *testing.T) {
	p := newDevPeople(t)
	made, err := p.DevCreateUser(t.Context(), "none@example.com", "", []string{})
	if err != nil || len(made.Roles) != 0 {
		t.Fatalf("made = %+v, %v", made, err)
	}
	if stored, _, err := p.m.UserStore().FindByEmail(t.Context(), "none@example.com"); err != nil || len(stored.GetRoles()) != 0 {
		t.Errorf("stored = %+v, %v", stored, err)
	}
}

func TestDevAccountWithNoRolesIsOneWrite(t *testing.T) {
	p := newDevPeople(t)
	store := p.m.UserStore().(*EntityUserStore)
	for email, tc := range map[string]struct{ give, want []string }{
		"nil@example.com":   {nil, []string{"user"}},
		"empty@example.com": {[]string{}, []string{}},
	} {
		if _, err := store.CreateUser(t.Context(), email, "hash", tc.give); err != nil {
			t.Fatal(err)
		}
		if u, _, err := store.FindByEmail(t.Context(), email); err != nil || !slices.Equal(u.GetRoles(), tc.want) {
			t.Errorf("SECURITY: [privilege] %s has %v, %v; want %v", email, u.GetRoles(), err, tc.want)
		}
	}
}

func TestDevSessionDoesNotSkipASecondFactor(t *testing.T) {
	p := newDevPeople(t)
	p.m.Use(enrolledCheckerPlugin{})
	ctx := context.Background()
	ada, err := p.DevCreateUser(ctx, "ada@example.com", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cookie, err := p.DevSession(ctx, ada.ID); err == nil || !strings.Contains(err.Error(), "second factor") {
		t.Errorf("SECURITY: [2fa] a dev session was made for a user with a second factor: %v, %v", cookie, err)
	}
	if n := len(p.m.SessionStore().(*MemorySessionStore).sessions); n != 0 {
		t.Errorf("%d pending sessions left behind", n)
	}
}

func TestDevPeopleWithoutAUserStore(t *testing.T) {
	p := devPeople{New(AuthConfig{})}
	if _, err := p.DevCreateUser(t.Context(), "ada@example.com", "", nil); !errors.Is(err, errNoDevStore) {
		t.Errorf("create: %v", err)
	}
	if _, err := p.DevSession(t.Context(), "ada@example.com"); !errors.Is(err, errNoDevStore) {
		t.Errorf("session: %v", err)
	}
}

func TestAttachLeavesTheAppsOwnDevPeople(t *testing.T) {
	record, err := devstate.NewRecorder(t.TempDir(), "127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	defer record.Close()
	t.Setenv("GOFASTR_ENV", "development")
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_DEV_MCP", "")
	t.Setenv(devstate.DirEnv, record.Dir())
	m := newDevPeople(t).m

	app := framework.NewApp()
	m.attach(app)
	if _, ok := app.DevPeople().(devPeople); !ok {
		t.Errorf("without its own, the app has %T", app.DevPeople())
	}
	type ownPeople struct{ framework.DevPeople }
	app = framework.NewApp()
	app.SetDevPeople(ownPeople{})
	m.attach(app)
	if _, ok := app.DevPeople().(ownPeople); !ok {
		t.Errorf("the app's own accounts became %T", app.DevPeople())
	}
}

// ─── Pages hook & design system boundary ────────────────────────────────────

// recordPages is a Pages that records what the battery handed it.
type recordPages struct {
	confirm *ConfirmPageData
	hop     *HopPageData
	locale  string
	headers http.Header
}

func (p *recordPages) MagicLinkConfirm(w http.ResponseWriter, r *http.Request, d ConfirmPageData) {
	p.confirm, p.locale, p.headers = &d, i18n.FromContext(r.Context()).Tag, w.Header().Clone()
	w.WriteHeader(http.StatusOK)
}

func (p *recordPages) Hop(w http.ResponseWriter, r *http.Request, d HopPageData) {
	p.hop, p.headers = &d, w.Header().Clone()
	w.WriteHeader(http.StatusOK)
}

func wantCredentialHeaders(t *testing.T, h http.Header) {
	t.Helper()
	if got := h.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control before Pages = %q, want no-store", got)
	}
	if got := h.Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("Referrer-Policy before Pages = %q, want no-referrer", got)
	}
}

func TestPagesRenderMagicLinkConfirm(t *testing.T) {
	pages := &recordPages{}
	plugin := NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "http://localhost", TokenTTL: time.Hour, DevMode: true})
	r := newAuthRig(t, rigConfig(func(c *AuthConfig) {
		c.SessionCookie = "session_id"
		c.Pages = pages
	}), rigPlugins(plugin))
	token, err := createPurposeToken(context.Background(), plugin.tokenStore, purposeMagicLink, "a<b>@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	r.get("/auth/magic-link/verify?token="+token, withCtx(func(c context.Context) context.Context {
		return i18n.WithContext(c, i18n.Locale{Tag: "fr"})
	}))
	d := pages.confirm
	if d == nil {
		t.Fatal("Pages.MagicLinkConfirm was not called")
	}
	if d.Token != token || d.Action != "/auth/magic-link/verify" {
		t.Errorf("data = token %q action %q", d.Token, d.Action)
	}
	if pages.locale != "fr" {
		t.Errorf("Pages saw locale %q, want fr", pages.locale)
	}
	if d.Words.Title != "Confirm sign-in" || d.Words.Submit != "Sign in" || d.Words.Warning == "" {
		t.Errorf("words = %+v", d.Words)
	}
	if !strings.Contains(string(d.Words.Ask), "<strong>a&lt;b&gt;@example.com</strong>") {
		t.Errorf("SECURITY: Ask = %q, want escaped address inside <strong>", d.Words.Ask)
	}
	wantCredentialHeaders(t, pages.headers)
}

func TestPagesRenderHop(t *testing.T) {
	c := newClaimRig(t)
	pages := &recordPages{}
	c.mgr.config.Pages = pages
	const email, pw = "owner@example.com", "owner-chosen-pw-1"
	c.json("/auth/register", map[string]string{"email": email, "password": pw}, "")
	sess := c.login(email, pw)
	wantCode(t, c.json("/auth/send-verification", map[string]string{}, sess), http.StatusOK)
	_, body := c.verifies.snapshot()
	path := "/auth/verify-email?token=" + url.QueryEscape(extractTokenFromBody(body))
	serveReq(c.r, http.MethodGet, path, nil, withReqHeader("Sec-Fetch-Site", "cross-site"))

	d := pages.hop
	if d == nil {
		t.Fatal("Pages.Hop was not called")
	}
	if d.Target != path || d.Title != "Verifying your email" || d.Continue != "Continue" {
		t.Errorf("hop data = %+v, want target %q", *d, path)
	}
	if got := pages.headers.Get("Refresh"); got != "0;url="+path {
		t.Errorf("Refresh before Pages = %q, want 0;url=%s", got, path)
	}
	wantCredentialHeaders(t, pages.headers)
}

func TestBatteryDoesNotImportTheDesignSystem(t *testing.T) {
	out, err := exec.Command("go", "list", "-f", `{{join .Imports "\n"}}`, ".").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}
	const ui = "github.com/DonaldMurillo/gofastr/framework/ui"
	if !strings.Contains(string(out), "github.com/DonaldMurillo/gofastr/framework\n") {
		t.Fatalf("go list named no framework import\n%s", out)
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		if line == ui || strings.HasPrefix(line, ui+"/") {
			t.Errorf("battery/auth imports %s: draw a screen in battery/auth/authui behind AuthConfig.Pages instead", line)
		}
	}
}

// ─── Display name, user listing, schema fields & owner wiring ───────────────

func TestEntityUserStoreName(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	store := NewEntityUserStore(db, "users")
	ctx := context.Background()
	for range 2 {
		if err := store.EnsureSchema(ctx); err != nil {
			t.Fatalf("ensure schema: %v", err)
		}
	}
	u, err := store.CreateUser(ctx, "ada@example.com", "hash", []string{"user"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	var _ NameStore = store
	if name, err := store.UserName(ctx, u.GetID()); err != nil || name != "" {
		t.Fatalf("new user name = (%q, %v), want empty", name, err)
	}
	if err := store.SetUserName(ctx, u.GetID(), "  Ada Lovelace  "); err != nil {
		t.Fatalf("set name: %v", err)
	}
	if name, err := store.UserName(ctx, u.GetID()); err != nil || name != "Ada Lovelace" {
		t.Fatalf("name = (%q, %v), want trimmed", name, err)
	}
	if err := store.SetUserName(ctx, u.GetID(), ""); err != nil {
		t.Fatalf("clear name: %v", err)
	}
	if name, _ := store.UserName(ctx, u.GetID()); name != "" {
		t.Fatalf("cleared name = %q", name)
	}
	if _, err := store.UserName(ctx, "nobody"); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("unknown UserName: %v", err)
	}
	if err := store.SetUserName(ctx, "nobody", "X"); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("unknown SetUserName: %v", err)
	}
}

func TestCleanNameRefusesUnsafeNames(t *testing.T) {
	for _, bad := range []string{"Ada\nLovelace", "Ada\x1b[31m", "Ada\u202eecalevoL", "\xff\xfe", strings.Repeat("a", MaxNameRunes+1)} {
		if _, err := CleanName(bad); !errors.Is(err, ErrInvalidName) {
			t.Errorf("CleanName(%q) = %v, want ErrInvalidName", bad, err)
		}
	}
	if got, err := CleanName(strings.Repeat("é", MaxNameRunes)); err != nil || got == "" {
		t.Errorf("name at cap refused: %v", err)
	}
	db := setupTestDB(t)
	defer db.Close()
	store := NewEntityUserStore(db, "users")
	ctx := context.Background()
	if err := store.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	u, _ := store.CreateUser(ctx, "ada@example.com", "hash", nil)
	if err := store.SetUserName(ctx, u.GetID(), "Ada\nLovelace"); !errors.Is(err, ErrInvalidName) {
		t.Errorf("store accepted newline name: %v", err)
	}
}

type recordingLister struct {
	*memoryUserStore
	got ListUsersOptions
}

func (r *recordingLister) ListUsers(_ context.Context, opts ListUsersOptions) ([]User, int, error) {
	r.got = opts
	return nil, 0, nil
}

func TestListUsersUnsupportedStore(t *testing.T) {
	mgr := New(AuthConfig{JWTSecret: "test-secret", UserStore: newMemoryUserStore(), DevMode: true})
	users, total, err := mgr.ListUsers(context.Background(), ListUsersOptions{Limit: 10})
	if !errors.Is(err, ErrListUsersUnsupported) || users != nil || total != 0 {
		t.Fatalf("ListUsers = (%v, %d, %v), want nil/0/ErrListUsersUnsupported", users, total, err)
	}
}

func TestListUsersClampsOptions(t *testing.T) {
	for _, tc := range []struct {
		name               string
		in                 ListUsersOptions
		wantLimit, wantOff int
	}{
		{"zero limit → 50", ListUsersOptions{Limit: 0, Offset: 0}, 50, 0},
		{"negative limit → 50", ListUsersOptions{Limit: -1, Offset: 5}, 50, 5},
		{"over max → 500", ListUsersOptions{Limit: 9999, Offset: 0}, 500, 0},
		{"negative offset → 0", ListUsersOptions{Limit: 20, Offset: -3}, 20, 0},
		{"in-range passthrough", ListUsersOptions{Limit: 7, Offset: 14}, 7, 14},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &recordingLister{memoryUserStore: newMemoryUserStore()}
			mgr := New(AuthConfig{JWTSecret: "test-secret", UserStore: rec, DevMode: true})
			if _, _, err := mgr.ListUsers(context.Background(), tc.in); err != nil {
				t.Fatalf("ListUsers: %v", err)
			}
			if rec.got.Limit != tc.wantLimit || rec.got.Offset != tc.wantOff {
				t.Errorf("got %+v, want Limit=%d Offset=%d", rec.got, tc.wantLimit, tc.wantOff)
			}
		})
	}
}

func TestUserEntityFieldsWithAppendsAndPreservesCanon(t *testing.T) {
	got := UserEntityFields().With(
		schema.Field{Name: "username", Type: schema.String, Unique: true},
		schema.Field{Name: "disabled_at", Type: schema.Timestamp},
	)
	canon := UserEntityFields()
	if len(got) != len(canon)+2 {
		t.Fatalf("len(got)=%d, want %d", len(got), len(canon)+2)
	}
	for i, f := range canon {
		if got[i].Name != f.Name {
			t.Fatalf("canon[%d] = %q, want %q", i, got[i].Name, f.Name)
		}
	}
	if got[len(canon)].Name != "username" || got[len(canon)+1].Name != "disabled_at" {
		t.Fatalf("appended = %q, %q", got[len(canon)].Name, got[len(canon)+1].Name)
	}
}

func TestUserEntityFieldsWithDoesNotMutateCanon(t *testing.T) {
	a := UserEntityFields()
	_ = a.With(schema.Field{Name: "added"})
	if b := UserEntityFields(); len(a) != len(b) {
		t.Fatalf("With() leaked into base slice: a=%d b=%d", len(a), len(b))
	}
}

func TestUserEntityFieldsAssignableToSchemaSlice(t *testing.T) {
	var slice []schema.Field = UserEntityFields()
	if len(slice) == 0 {
		t.Fatal("UserEntityFields returned empty slice")
	}
}

func TestAuthInitRegistersOwnerExtractor(t *testing.T) {
	if id, ok := owner.Get(context.Background()); ok {
		t.Fatalf("extractor reported owner on empty ctx (id=%v)", id)
	}
	ctx := handler.SetUser(context.Background(), &BasicUser{ID: "real-user-id-42", Email: "u@example.com", Roles: []string{"user"}})
	gotID, ok := owner.Get(ctx)
	if !ok || gotID != "real-user-id-42" {
		t.Fatalf("owner.Get = (%v, %v), want (real-user-id-42, true)", gotID, ok)
	}
}

func TestAuthExtractorIgnoresUnknownCtxType(t *testing.T) {
	ctx := handler.SetUser(context.Background(), map[string]string{"id": "fake"})
	if _, ok := owner.Get(ctx); ok {
		t.Errorf("extractor returned ok=true for non-User ctx value")
	}
}

func TestAuthExtractorRefusesEmptyID(t *testing.T) {
	ctx := handler.SetUser(context.Background(), &BasicUser{ID: "", Email: "noid@example.com"})
	if _, ok := owner.Get(ctx); ok {
		t.Errorf("extractor accepted empty GetID()")
	}
}

// ─── In-process posture, encode failure & error envelope ────────────────────

func TestInProcessSessionAndCSRF(t *testing.T) {
	app := framework.NewApp()
	app.Use(SessionMiddleware(newAuthRig(t).mgr))
	app.Use(CSRF())
	testInProcessAuthPosture(t, app, http.StatusForbidden)
}

func TestInProcessBFFPosture(t *testing.T) {
	app := framework.NewApp(WithBFFPosture(newAuthRig(t).mgr, BFFPostureConfig{
		AllowedOrigins: []string{"https://app.example.com"},
	}))
	testInProcessAuthPosture(t, app, http.StatusForbidden)
}

func TestInProcessRequireAuth(t *testing.T) {
	app := framework.NewApp()
	app.Use(RequireAuth(NewJWTAuth("inprocess-requireauth", time.Hour)))
	testInProcessAuthPosture(t, app, http.StatusUnauthorized)
}

func testInProcessAuthPosture(t *testing.T, app *framework.App, refused int) {
	t.Helper()
	app.Router().Post("/check", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, _ := handler.GetUser(r.Context()); user == nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	withAlice := withCtx(func(c context.Context) context.Context { return handler.SetUser(c, &BasicUser{ID: "alice"}) })
	for _, tc := range []struct {
		name   string
		h      http.Handler
		opts   []reqOption
		status int
	}{
		{"Local", app.InProcessHandler(), []reqOption{withAlice}, http.StatusNoContent},
		{"AnonymousLocal", app.InProcessHandler(), nil, http.StatusUnauthorized},
		{"Network", app.Router(), []reqOption{withAlice}, refused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantCode(t, serveReq(tc.h, http.MethodPost, "/check", nil, tc.opts...), tc.status)
		})
	}
}

func TestMeAnswersEncodeFailure(t *testing.T) {
	r := newAuthRig(t, rigCore())
	r.mgr.SetUserStore(nil)
	s := newHookSessionStore()
	s.onGet = func(context.Context, string) (*Session, error) {
		return &Session{UserID: "u", ExpiresAt: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}, nil
	}
	r.mgr.SetSessionStore(s)
	w := r.get("/auth/me", withCookie(&http.Cookie{Name: "session_id", Value: "test"}))
	if w.Code != http.StatusInternalServerError || !json.Valid(w.Body.Bytes()) {
		t.Fatalf("response = %d %q; want JSON 500", w.Code, w.Body.String())
	}
}

func TestAuthErrorIsTheHandlerEnvelope(t *testing.T) {
	handlertest.CheckEnvelope(t, func(w http.ResponseWriter, r *http.Request, status int, reason i18n.Phrase) {
		writeAuthError(w, r, status, reason)
	})
}

func TestAuthFieldErrorIsTheHandlerEnvelope(t *testing.T) {
	for _, tc := range []struct {
		reason i18n.Phrase
		field  string
		why    schema.Violation
		want   string
	}{
		{reasonPasswordTooLong, "password", schema.Violation{Reason: schema.ReasonMaxLength, Params: map[string]any{"max": 128}},
			`{"code":422,"error":"password too long","field_reasons":{"password":["max_length"]},"fields":{"password":["must be at most 128 characters"]},"reason":"password_too_long","success":false}`},
		{reasonPasswordsMismatch, "confirm_password", schema.Violation{Reason: reasonConfirmMismatch}, ""},
	} {
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		w := httptest.NewRecorder()
		writeAuthFieldError(w, req, tc.reason, tc.field, tc.why)
		got := strings.TrimSpace(w.Body.String())
		if tc.want != "" && got != tc.want {
			t.Errorf("%s: body %s, want %s", tc.field, got, tc.want)
		}
		ref := httptest.NewRecorder()
		handler.WriteError(ref, req, &handler.Error{Code: http.StatusUnprocessableEntity, Reason: tc.reason, Violations: map[string][]schema.Violation{tc.field: {tc.why}}})
		if want := strings.TrimSpace(ref.Body.String()); got != want {
			t.Errorf("%s: body %s, WriteError sends %s", tc.field, got, want)
		}
		if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
			t.Errorf("%s: answered %d with Cache-Control %q", tc.field, w.Code, w.Header().Get("Cache-Control"))
		}
	}
}
