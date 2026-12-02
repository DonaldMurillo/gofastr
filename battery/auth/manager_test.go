package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
)

// memoryUserStore is a simple in-memory UserStore for testing.
type memoryUserStore struct {
	users  map[string]*storeEntry // keyed by email
	byID   map[string]*storeEntry // keyed by id
	nextID int

	// mu guards ALL fields above and the linker `links` map. The store is
	// exercised concurrently by the OAuth-linking concurrency test
	// (resolveOAuthUser under N goroutines), so every method that touches
	// state locks it. A value-type mutex is zero-value safe, so existing
	// zero-value memoryUserStore values keep working with no lazy init.
	mu    sync.Mutex
	links map[linkKey]memoryLinkEntry
}

type storeEntry struct {
	user User
	hash string
	// passwordSet distinguishes a real-password user from one created via
	// CreateUserNoPassword. Defaults to true (zero value of bool is false,
	// but all pre-existing seed/CreateUser paths set it explicitly).
	passwordSet bool
	// emailVerified mirrors EntityUserStore's email_verified column:
	// false until a flow proves the mailbox.
	emailVerified bool
}

func newMemoryUserStore() *memoryUserStore {
	return &memoryUserStore{
		users: make(map[string]*storeEntry),
		byID:  make(map[string]*storeEntry),
	}
}

func (s *memoryUserStore) FindByEmail(_ context.Context, email string) (User, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.users[email]
	if !ok {
		return nil, "", ErrUserNotFound
	}
	return e.user, e.hash, nil
}

func (s *memoryUserStore) FindByID(_ context.Context, id string) (User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.byID[id]
	if !ok {
		return nil, ErrUserNotFound
	}
	return e.user, nil
}

func (s *memoryUserStore) CreateUser(_ context.Context, email, hashedPassword string, roles []string) (User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.users[email]; exists {
		return nil, ErrEmailTaken
	}
	s.nextID++
	id := fmt.Sprintf("user-%d", s.nextID)
	user := &BasicUser{ID: id, Email: email, Roles: roles}
	// passwordSet defaults to true for the CreateUser path: existing tests
	// that hash a real password (seedUser) get HasPassword() == true. The
	// CreateUserNoPassword extension in memory_user_store_linker_test.go
	// flips this to false.
	entry := &storeEntry{user: user, hash: hashedPassword, passwordSet: true}
	s.users[email] = entry
	s.byID[id] = entry
	return user, nil
}

// ============================================================================
// AuthManager construction
// ============================================================================

func TestAuthManager_New(t *testing.T) {
	mgr := New(AuthConfig{
		JWTSecret: "test-secret",
	})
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
		r := recover()
		if r == nil {
			t.Fatal("expected panic on duplicate plugin")
		}
	}()
	mgr := New(AuthConfig{})
	mgr.Use(NewCorePlugin())
	mgr.Use(NewCorePlugin())
}

// ============================================================================
// CorePlugin routes via AuthManager
// ============================================================================

// newTestManager is a DevMode core manager: httptest serves plain HTTP,
// and DevMode keeps the cookie unprefixed and Secure=false so AddCookie
// works.
func newTestManager(t *testing.T) (*AuthManager, *memoryUserStore) {
	t.Helper()
	return newCoreManager(t, func(c *AuthConfig) { c.DevMode = true })
}

// newCoreManager inits a manager running only the core plugin on a fresh
// memory user store, after mode sets the fields the caller's case needs.
func newCoreManager(t *testing.T, mode func(*AuthConfig)) (*AuthManager, *memoryUserStore) {
	t.Helper()
	userStore := newMemoryUserStore()
	cfg := AuthConfig{
		JWTSecret:  "test-secret",
		JWTExpiry:  time.Hour,
		SessionTTL: 24 * time.Hour,
		UserStore:  userStore,
	}
	mode(&cfg)
	mgr := New(cfg)
	mgr.Use(NewCorePlugin())
	if err := mgr.Init(nil); err != nil {
		t.Fatalf("Init: %v", err)
	}
	return mgr, userStore
}

func mountRoutes(mgr *AuthManager) *router.Router {
	r := router.New()
	mgr.RegisterRoutes(r)
	return r
}

func seedUser(t *testing.T, store *memoryUserStore, email, password string) User {
	t.Helper()
	hash, err := HashPassword(password)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	user, err := store.CreateUser(context.Background(), email, hash, []string{"user"})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	return user
}

// postAuthJSON issues a JSON POST against a mounted auth route and returns
// the recorded response, sharing the request plumbing across auth tests.
// An empty contentType sends no Content-Type header at all, for the
// missing-content-type smuggling cases.
func postAuthJSON(r *router.Router, path string, payload map[string]string, contentType string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestCorePlugin_Register(t *testing.T) {
	mgr, _ := newTestManager(t)
	r := mountRoutes(mgr)

	body, _ := json.Marshal(map[string]string{
		"email":    "new@example.com",
		"password": "password123",
	})
	req := httptest.NewRequest(http.MethodPost, "/auth/register", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", w.Code, w.Body.String())
	}

	for _, header := range []string{"Cache-Control", "Pragma", "Expires"} {
		if got := w.Header().Get(header); got != "" {
			t.Errorf("registration response %s = %q, want no credential header", header, got)
		}
	}

	// The uniform 202 body is deliberately non-committal (no user echo:
	// an account-existence oracle); verify the account via the store.
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode body: %v (%s)", err, w.Body.String())
	}
	if accepted, _ := resp["accepted"].(bool); !accepted {
		t.Fatalf("expected {\"accepted\":true}, got %v", resp)
	}
	mgrStore := mgr.UserStore()
	u, _, err := mgrStore.FindByEmail(context.Background(), "new@example.com")
	if err != nil || u == nil {
		t.Fatalf("created user not found: %v", err)
	}
	if u.GetEmail() != "new@example.com" {
		t.Fatalf("expected email new@example.com, got %v", u.GetEmail())
	}
}

func TestCorePlugin_LoginLogout(t *testing.T) {
	mgr, store := newTestManager(t)
	seedUser(t, store, "alice@test.com", "hunter22")
	r := mountRoutes(mgr)

	// Login
	body, _ := json.Marshal(map[string]string{"email": "alice@test.com", "password": "hunter22"})
	req := httptest.NewRequest(http.MethodPost, "/auth/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("login: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Header().Get("Set-Cookie"), "session_id=") {
		t.Fatalf("expected session cookie, got %q", w.Header().Get("Set-Cookie"))
	}

	// Verify JWT token in response
	var loginResp map[string]any
	json.Unmarshal(w.Body.Bytes(), &loginResp)
	if _, hasToken := loginResp["token"]; !hasToken {
		t.Fatal("expected JWT token in login response")
	}

	// Extract cookie for logout
	var cookie *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == "session_id" {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatal("no session cookie set")
	}

	// Logout
	logoutReq := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	logoutReq.AddCookie(cookie)
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, logoutReq)

	if w2.Code != http.StatusNoContent {
		t.Fatalf("logout: expected 204, got %d", w2.Code)
	}
}

func TestCorePlugin_LoginBadPassword(t *testing.T) {
	mgr, store := newTestManager(t)
	seedUser(t, store, "alice@test.com", "hunter22")
	r := mountRoutes(mgr)

	rec := postAuthJSON(r, "/auth/login", map[string]string{"email": "alice@test.com", "password": "wrong"}, "application/json")

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
}

func TestCorePlugin_Me(t *testing.T) {
	mgr, store := newTestManager(t)
	seedUser(t, store, "alice@test.com", "hunter22")
	r := mountRoutes(mgr)

	// Login first
	body, _ := json.Marshal(map[string]string{"email": "alice@test.com", "password": "hunter22"})
	loginReq := httptest.NewRequest(http.MethodPost, "/auth/login", bytes.NewReader(body))
	loginReq.Header.Set("Content-Type", "application/json")
	loginW := httptest.NewRecorder()
	r.ServeHTTP(loginW, loginReq)

	var cookie *http.Cookie
	for _, c := range loginW.Result().Cookies() {
		if c.Name == "session_id" {
			cookie = c
		}
	}

	// Me
	meReq := httptest.NewRequest(http.MethodGet, "/auth/me", nil)
	meReq.AddCookie(cookie)
	meW := httptest.NewRecorder()
	r.ServeHTTP(meW, meReq)

	if meW.Code != http.StatusOK {
		t.Fatalf("me: expected 200, got %d: %s", meW.Code, meW.Body.String())
	}

	var resp map[string]any
	json.Unmarshal(meW.Body.Bytes(), &resp)
	if resp["userId"] == nil {
		t.Fatal("expected userId in me response")
	}
}

func TestCorePlugin_MeUnauthenticated(t *testing.T) {
	mgr, _ := newTestManager(t)
	r := mountRoutes(mgr)

	req := httptest.NewRequest(http.MethodGet, "/auth/me", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}
}

func TestCorePlugin_RegisterDuplicateEmail(t *testing.T) {
	mgr, store := newTestManager(t)
	seedUser(t, store, "alice@test.com", "hunter22")
	r := mountRoutes(mgr)

	body, _ := json.Marshal(map[string]string{"email": "alice@test.com", "password": "newpass1"})
	req := httptest.NewRequest(http.MethodPost, "/auth/register", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	// Anti-enumeration (2026-09-04 round 3): the taken address answers
	// EXACTLY what a fresh one answers — 202 {"accepted":true} — instead
	// of the old 409 oracle. TestRegisterNoEmailTakenOracle pins the
	// shape parity; this pin keeps the duplicate branch from crashing.
	if w.Code != http.StatusAccepted {
		t.Fatalf("expected uniform 202, got %d (%s)", w.Code, w.Body.String())
	}
}

// ============================================================================
// AuthPlugin lifecycle
// ============================================================================

func TestAuthManager_PluginLifecycle(t *testing.T) {
	mgr := New(AuthConfig{JWTSecret: "secret", AllowInMemoryStores: true})
	core := NewCorePlugin()
	mgr.Use(core)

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

// TestAuthManager_DevModeMintsJWT: with no explicit JWTSecret, the only
// reachable boot path is DevMode (production fails closed, see
// TestInit_ProdEmptySecretFailsClosed). DevMode mints a per-process
// secret, so the JWT helper is configured rather than nil.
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

// AuthConfig must default to Secure cookies and the __Host- prefix.
// Today SessionSecure defaults to false (zero value) and the cookie
// name to plain "session_id", first-deploy-to-prod ships cleartext
// cookies vulnerable to subdomain injection.

func TestAuthConfig_DefaultsAreSecure(t *testing.T) {
	cfg := AuthConfig{}
	cfg.defaults()

	if !cfg.SessionSecure {
		t.Errorf("SessionSecure must default to true; got false (insecure cookies in production)")
	}
	if cfg.SessionCookie != "__Host-session" {
		t.Errorf("SessionCookie should default to __Host-session for prefix-based protection; got %q", cfg.SessionCookie)
	}
}

func TestAuthConfig_DevMode_RelaxedDefaults(t *testing.T) {
	cfg := AuthConfig{DevMode: true}
	cfg.defaults()

	if cfg.SessionSecure {
		t.Errorf("DevMode must allow Secure=false (HTTP dev); got true")
	}
	if cfg.SessionCookie != "session_id" {
		t.Errorf("DevMode should use plain session_id (no __Host- prefix); got %q", cfg.SessionCookie)
	}
}

// CorePlugin.loginHandler must be timing-safe: a request with a known-
// missing email should run the same bcrypt cost as a request with a
// known-existing email + wrong password. Today missing-email skips
// bcrypt entirely, leaking user existence via response time.
//
// Strategy: take many samples of each path, compare the medians. The
// per-bcrypt cost (≥10ms at default cost) is large enough to swamp
// httptest jitter. We assert the medians are within a tight ratio.

func TestLogin_TimingSafe_NoEnumerationByResponseTime(t *testing.T) {
	mgr := newRLAuthManager(t, RateLimiterConfig{
		MaxAttempts: 1000, Window: time.Hour, BlockDuration: time.Hour,
	})
	r := router.New()
	mgr.RegisterRoutes(r)

	// Seed an existing user.
	hash, err := HashPassword("realpassword")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	store := mgr.UserStore().(*memoryUserStore)
	store.users["existing@example.com"] = &storeEntry{
		user: &BasicUser{ID: "u-1", Email: "existing@example.com", Roles: []string{"user"}},
		hash: hash,
	}

	// Warm-up: discard one of each so the JIT/init overhead doesn't bias.
	measure(t, r, "existing@example.com", "wrongpassword")
	measure(t, r, "missing@example.com", "anypassword")

	const samples = 15

	exist := make([]time.Duration, 0, samples)
	missing := make([]time.Duration, 0, samples)
	for range samples {
		exist = append(exist, measure(t, r, "existing@example.com", "wrongpassword"))
		missing = append(missing, measure(t, r, "missing@example.com", "anypassword"))
	}
	slices.Sort(exist)
	slices.Sort(missing)
	existMedian := exist[samples/2]
	missingMedian := missing[samples/2]

	t.Logf("existing-median=%v  missing-median=%v", existMedian, missingMedian)

	// Both code paths should perform a bcrypt comparison. The package's
	// tests hash at bcrypt's minimum cost (bcryptcost_test.go), about 1ms,
	// so a single GC pause or scheduler stall can outweigh it: a mean of
	// five once read 4.2ms against 1.2ms on CI. The median drops that
	// outlier. If the missing-email path skips bcrypt, its median falls
	// to tens of microseconds, far under the 50% bound.
	if missingMedian*2 < existMedian {
		t.Fatalf("login is user-enumerable via timing: existing=%v missing=%v (missing must be ≥50%% of existing)",
			existMedian, missingMedian)
	}
}

func measure(t *testing.T, r *router.Router, email, password string) time.Duration {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"email": email, "password": password})
	req := httptest.NewRequest(http.MethodPost, "/auth/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	start := time.Now()
	r.ServeHTTP(w, req)
	return time.Since(start)
}

// The banner's "no auth is wired" line goes quiet only once callers can
// actually be signed in: Init mounts the routes, but without a resolving
// middleware every protected route still answers 401. Init alone must
// leave the hint up; Init plus SessionMiddleware or Middleware(), in
// either order, quiets it.
func TestAuthNotedOnlyWithMiddleware(t *testing.T) {
	newMgr := func() *AuthManager {
		return New(AuthConfig{DevMode: true, UserStore: newMemoryUserStore()})
	}
	initApp := func(t *testing.T, m *AuthManager, app *framework.App) {
		t.Helper()
		if err := m.Init(app); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("init alone", func(t *testing.T) {
		app := framework.NewApp(framework.WithoutDefaultMiddleware())
		initApp(t, newMgr(), app)
		if app.AuthenticatorNoted() {
			t.Fatal("Init without a resolving middleware must not quiet the banner")
		}
	})
	t.Run("middleware then init", func(t *testing.T) {
		app := framework.NewApp(framework.WithoutDefaultMiddleware())
		m := newMgr()
		_ = SessionMiddleware(m)
		initApp(t, m, app)
		if !app.AuthenticatorNoted() {
			t.Fatal("SessionMiddleware before Init must quiet the banner")
		}
	})
	t.Run("init then middleware", func(t *testing.T) {
		app := framework.NewApp(framework.WithoutDefaultMiddleware())
		m := newMgr()
		initApp(t, m, app)
		_ = SessionMiddleware(m)
		if !app.AuthenticatorNoted() {
			t.Fatal("SessionMiddleware after Init must quiet the banner")
		}
	})
	t.Run("manager middleware", func(t *testing.T) {
		app := framework.NewApp(framework.WithoutDefaultMiddleware())
		m := newMgr()
		initApp(t, m, app)
		_ = m.Middleware()
		if !app.AuthenticatorNoted() {
			t.Fatal("AuthManager.Middleware after Init must quiet the banner")
		}
	})
	t.Run("require auth over the manager's JWT", func(t *testing.T) {
		app := framework.NewApp(framework.WithoutDefaultMiddleware())
		m := newMgr()
		initApp(t, m, app)
		_ = RequireAuth(m.JWT())
		if !app.AuthenticatorNoted() {
			t.Fatal("RequireAuth(mgr.JWT()) after Init must quiet the banner")
		}
	})
}
