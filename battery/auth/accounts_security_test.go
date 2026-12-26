package auth

// Atomicity of the unlink last-credential guard.
//
// Property: the last-credential guard on /auth/unlink holds under
// concurrency — two concurrent unlinks of a 2-method OAuth-only account
// cannot strip it to zero login methods. The single-request half of the
// invariant is pinned in accounts_test.go (RefusesLast,
// OAuthOnlyUserCannotUnlink); this file extends it to concurrent
// presentation. The guard rides the AtomicUnlinker store seam
// (UnlinkOAuthGuarded), which decides and deletes in one operation, so
// exactly one of two racing unlinks can win.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

// rendezvousUnlinkStore pins the old list→delete race window open
// deterministically: under the atomic path the handler never consults
// ListAccounts for the guard, so the rendezvous simply never fires; under
// a regression to check-then-act, both handlers hold the 2-link snapshot
// before either UnlinkOAuth can run.
type rendezvousUnlinkStore struct {
	*linkingStore
	rendezvous
}

func (s *rendezvousUnlinkStore) ListAccounts(ctx context.Context, userID string) ([]Account, error) {
	accts, err := s.linkingStore.ListAccounts(ctx, userID)
	if err != nil {
		return nil, err
	}
	if err := s.gate(ctx); err != nil {
		return nil, err
	}
	return accts, nil
}

func TestUnlinkAtomicMethodCount(t *testing.T) {
	ctx := context.Background()
	store := newLinkingStore()
	user, err := store.CreateUser(ctx, "race@example.com", "", []string{"user"})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if err := store.LinkOAuth(ctx, user.GetID(), "google", "g-1"); err != nil {
		t.Fatalf("LinkOAuth google: %v", err)
	}
	if err := store.LinkOAuth(ctx, user.GetID(), "github", "gh-1"); err != nil {
		t.Fatalf("LinkOAuth github: %v", err)
	}
	rendezvous := &rendezvousUnlinkStore{linkingStore: store, rendezvous: rendezvous{release: make(chan struct{})}}

	mgr := New(AuthConfig{
		SessionTTL:    time.Hour,
		SessionCookie: "session_id",
		UserStore:     rendezvous,
		DevMode:       true,
	})
	mgr.Use(NewCorePlugin())
	mgr.Use(NewAccountsPlugin())
	if err := mgr.Init(nil); err != nil {
		t.Fatalf("Init: %v", err)
	}
	sess, err := mgr.SessionStore().Create(ctx, user.GetID(), time.Hour)
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	r := router.New()
	mgr.RegisterRoutes(r)

	// Positive control: one ordinary unlink of a 3-method account succeeds
	// (remaining=2 satisfies the guard), proving the harness drives the
	// handler end to end before the race is armed.
	if err := store.LinkOAuth(ctx, user.GetID(), "gitlab", "gl-1"); err != nil {
		t.Fatalf("LinkOAuth gitlab: %v", err)
	}
	req := httptest.NewRequest(http.MethodDelete, "/auth/unlink/gitlab", nil)
	req.AddCookie(&http.Cookie{Name: "session_id", Value: sess.Token})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("setup: single unlink of a 3-method account got %d (body=%s), want 200 — harness broken, not the seam", w.Code, w.Body.String())
	}

	// The race: both remaining unlinks fire concurrently.
	rendezvous.armed.Store(true)
	outcomes := make(chan int, 2)
	for _, provider := range []string{"google", "github"} {
		go func(provider string) {
			req := httptest.NewRequest(http.MethodDelete, "/auth/unlink/"+provider, nil)
			req.AddCookie(&http.Cookie{Name: "session_id", Value: sess.Token})
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			outcomes <- w.Code
		}(provider)
	}
	codes := []int{<-outcomes, <-outcomes}

	succeeded := 0
	for _, c := range codes {
		if c == http.StatusOK {
			succeeded++
		}
	}
	remaining, err := store.ListAccounts(ctx, user.GetID())
	if err != nil {
		t.Fatalf("post-race ListAccounts: %v", err)
	}
	if succeeded == 2 && len(remaining) == 0 {
		t.Errorf("SECURITY: [unlink-race] both concurrent unlinks of a 2-method OAuth-only account "+
			"succeeded (statuses %v) and the account retains 0 login methods — the refuse-the-last "+
			"invariant must be decided inside the store operation, not by a check-then-act "+
			"ListAccounts→UnlinkOAuth pair", codes)
	}
}

// accountsAssuranceRig wires Core + TwoFA + Accounts + TokenMiddleware on real SQL stores.
type accountsAssuranceRig struct {
	users  *EntityUserStore
	tokens APITokenStore
	r      *router.Router
	h      http.Handler
	user   User
}

func newAccountsAssuranceRig(t *testing.T) *accountsAssuranceRig {
	t.Helper()
	ctx := context.Background()
	db := sqltest.OpenMemory(t)
	users := NewEntityUserStore(db, "users")
	sessions := NewEntitySessionStore(db, "sessions")
	_, tokens, _ := newTokenTestDB(t)
	mgr := New(AuthConfig{
		JWTSecret:           "accounts-assurance-secret-0123456789abcdef",
		SessionCookie:       "session_id",
		SessionTTL:          time.Hour,
		UserStore:           users,
		SessionStore:        sessions,
		AllowInMemoryStores: true,
	})
	mgr.Use(NewCorePlugin().WithTwoFactorURL("/login/2fa"))
	mgr.Use(NewTwoFAPlugin(TwoFAConfig{
		Store:     NewMemoryTwoFAStore(),
		RateLimit: &RateLimiterConfig{MaxAttempts: 1000, Window: time.Minute, BlockDuration: time.Minute},
	}))
	mgr.Use(NewAccountsPlugin())
	if err := mgr.Init(nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.OnStop(context.Background()) })
	u := seedUser(t, users, "alice@example.com", "supersecret123")
	for _, prov := range []string{"google", "github", "gitlab"} {
		if err := users.LinkOAuth(ctx, u.GetID(), prov, prov+"-id"); err != nil {
			t.Fatal(err)
		}
	}
	r := mountRoutes(mgr)
	return &accountsAssuranceRig{
		users: users, tokens: tokens, r: r,
		h: SessionMiddleware(mgr)(TokenMiddleware(users, nil, tokens)(r)), user: u,
	}
}

func (g *accountsAssuranceRig) login(t *testing.T) string {
	t.Helper()
	w := postAuthJSON(g.r, "/auth/login", map[string]string{"email": "alice@example.com", "password": "supersecret123"}, "application/json")
	if w.Code != http.StatusOK {
		t.Fatalf("login: %d %s", w.Code, w.Body.String())
	}
	return mintedSession(w)
}

func (g *accountsAssuranceRig) enrollTwoFA(t *testing.T, session string) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/auth/2fa/enroll", nil)
	req.AddCookie(&http.Cookie{Name: "session_id", Value: session})
	w := httptest.NewRecorder()
	g.r.ServeHTTP(w, req)
	var er struct{ Secret string }
	_ = json.Unmarshal(w.Body.Bytes(), &er)
	vreq := httptest.NewRequest(http.MethodPost, "/auth/2fa/verify", strings.NewReader(`{"code":"`+totpNow(er.Secret)+`"}`))
	vreq.Header.Set("Content-Type", "application/json")
	vreq.AddCookie(&http.Cookie{Name: "session_id", Value: session})
	vw := httptest.NewRecorder()
	g.r.ServeHTTP(vw, vreq)
	if vw.Code != http.StatusOK {
		t.Fatalf("2fa verify: %d %s", vw.Code, vw.Body.String())
	}
	return steppedUpSessionCookie(t, vw, "session_id", session)
}

// Property: GET /auth/accounts and DELETE /auth/unlink/{provider} require an
// interactive session that passed 2FA when enabled, refusing pre-2FA sessions,
// pending sessions, API tokens, and embed grants, and send Cache-Control: no-store.
func TestAccountsRequireTwoFAAndSession(t *testing.T) {
	g := newAccountsAssuranceRig(t)
	early := g.login(t)
	owner := g.login(t)
	owner = g.enrollTwoFA(t, owner)
	pending := g.login(t)
	plainTok, _, err := IssueToken(context.Background(), g.tokens, TokenSpec{
		Name: "read-only", OwnerKind: OwnerKindUser, OwnerID: g.user.GetID(), Scopes: []string{"posts:read"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, method, path, cookie, bearer string
		embed                              bool
		want                               int
	}{
		{"pre-2fa list", http.MethodGet, "/auth/accounts", early, "", false, http.StatusForbidden},
		{"pre-2fa unlink", http.MethodDelete, "/auth/unlink/google", early, "", false, http.StatusForbidden},
		{"pending list", http.MethodGet, "/auth/accounts", pending, "", false, http.StatusForbidden},
		{"pending unlink", http.MethodDelete, "/auth/unlink/google", pending, "", false, http.StatusForbidden},
		{"api-token list", http.MethodGet, "/auth/accounts", owner, plainTok, false, http.StatusUnauthorized},
		{"api-token unlink", http.MethodDelete, "/auth/unlink/google", owner, plainTok, false, http.StatusUnauthorized},
		{"embed list", http.MethodGet, "/auth/accounts", owner, "", true, http.StatusUnauthorized},
		{"embed unlink", http.MethodDelete, "/auth/unlink/google", owner, "", true, http.StatusUnauthorized},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.AddCookie(&http.Cookie{Name: "session_id", Value: tc.cookie})
		if tc.bearer != "" {
			req.Header.Set("Authorization", "Bearer "+tc.bearer)
		}
		if tc.embed {
			req = req.WithContext(grantCtx(t))
		}
		w := httptest.NewRecorder()
		g.h.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("SECURITY: [accounts-assurance] %s answered %d (body=%s), want %d", tc.name, w.Code, w.Body.String(), tc.want)
		}
	}
	if accts, err := g.users.ListAccounts(context.Background(), g.user.GetID()); err != nil || len(accts) != 3 {
		t.Errorf("SECURITY: [accounts-assurance] refused attacks removed OAuth links: %d left (err=%v), want 3", len(accts), err)
	}
	assertAccountsHappyNoStore(t, g.h, owner)
}

func assertAccountsHappyNoStore(t *testing.T, h http.Handler, owner string) {
	t.Helper()
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/auth/accounts"},
		{http.MethodDelete, "/auth/unlink/gitlab"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.AddCookie(&http.Cookie{Name: "session_id", Value: owner})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("happy %s %s = %d %s, want 200", tc.method, tc.path, w.Code, w.Body.String())
		}
		if cc := w.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
			t.Errorf("SECURITY: [accounts-nostore] %s %s Cache-Control = %q, want no-store", tc.method, tc.path, cc)
		}
	}
}
