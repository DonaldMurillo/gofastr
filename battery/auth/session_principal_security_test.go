package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

// Property: a soft-deleted user cannot reach session-authenticated account
// routes (with or without SessionMiddleware), complete 2FA step-up, redeem a
// pre-delete password reset link, mutate or read password/verification store
// state, nor keep a lasting credential via snapshotCredential.
func TestSoftDeletedUserFailsSessionRoutes(t *testing.T) {
	ctx := context.Background()
	rig := newSoftDeleteSessionRig(t)

	// Happy path before soft-delete.
	req := httptest.NewRequest(http.MethodGet, "/auth/accounts", nil)
	req.AddCookie(&http.Cookie{Name: "session_id", Value: rig.fullSess.Token})
	w := httptest.NewRecorder()
	rig.withMW.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("setup: live user GET /auth/accounts = %d", w.Code)
	}

	if _, err := rig.db.Exec(`UPDATE users SET deleted_at = ? WHERE id = ?`, time.Now().UTC(), rig.user.GetID()); err != nil {
		t.Fatal(err)
	}
	assertSoftDeletedRoutesRefused(t, rig)
	assertSoftDeletedChallengeRefused(t, rig)
	assertSoftDeletedStoreAndResetRefused(t, rig)
	assertUnstorablePasswordStoreRefused(t, rig.db, rig.users)

	snap, err := rig.mgr.snapshotCredential(ctx, rig.user.GetID())
	if err != nil {
		t.Fatalf("snapshotCredential err: %v", err)
	}
	if !snap.moved(ctx, rig.mgr) {
		t.Errorf("SECURITY: [softdelete-snapshot] snapshotCredential for soft-deleted user reported moved()=false; lasting credentials would not be undone")
	}
}

type softDeleteSessionRig struct {
	db          *sql.DB
	mgr         *AuthManager
	users       *EntityUserStore
	r           *router.Router
	withMW      http.Handler
	user        User
	origHash    string
	totpSecret  string
	credID      []byte
	fullSess    *Session
	pendingSess *Session
	resetTok    string
}

func newSoftDeleteSessionRig(t *testing.T) *softDeleteSessionRig {
	t.Helper()
	ctx := context.Background()
	db := sqltest.OpenMemory(t)
	if _, err := db.Exec(`CREATE TABLE users (
		id TEXT PRIMARY KEY, email TEXT UNIQUE NOT NULL,
		password_hash TEXT NOT NULL DEFAULT '', roles TEXT NOT NULL DEFAULT '[]',
		password_set INTEGER NOT NULL DEFAULT 0, deleted_at DATETIME)`); err != nil {
		t.Fatal(err)
	}
	users := NewEntityUserStore(db, "users")
	sessions := NewEntitySessionStore(db, "sessions")
	twofaStore := NewMemoryTwoFAStore()
	pkStore := NewMemoryPasskeyStore()
	resetTokens := NewMemoryMagicLinkTokenStore()
	mgr := New(AuthConfig{
		JWTSecret:           "softdelete-routes-secret-0123456789abcdef",
		SessionCookie:       "session_id",
		SessionTTL:          time.Hour,
		UserStore:           users,
		SessionStore:        sessions,
		AllowInMemoryStores: true,
	})
	mgr.Use(NewCorePlugin().WithTwoFactorURL("/login/2fa"))
	mgr.Use(NewTwoFAPlugin(TwoFAConfig{
		Store:     twofaStore,
		RateLimit: &RateLimiterConfig{MaxAttempts: 1000, Window: time.Minute, BlockDuration: time.Minute},
	}))
	mgr.Use(NewAccountsPlugin())
	mgr.Use(NewPasskeyPlugin(PasskeyConfig{
		Store: pkStore, NoAddedNotice: true, RPID: "example.com",
		Origins: []string{"https://example.com"}, TwoFactorURL: "/login/2fa",
	}))
	mgr.Use(NewOAuth2Plugin(OAuth2Config{
		Providers: map[string]OAuth2Provider{"mock": &stubOAuthProvider{
			name: "mock", userInfo: &OAuth2UserInfo{ID: "p-1", Email: "trashed@example.com", EmailVerified: true},
		}},
		StateSecret: "test-state-secret-0123456789", TwoFactorURL: "/login/2fa",
	}))
	mgr.Use(NewPasswordResetPlugin(PasswordResetConfig{
		BaseURL: "https://example.com", TokenStore: resetTokens, DevMode: true,
	}))
	mgr.Use(NewEmailVerificationPlugin(EmailVerificationConfig{
		BaseURL: "https://example.com", TokenStore: NewMemoryMagicLinkTokenStore(), DevMode: true,
	}))
	if err := mgr.Init(nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.OnStop(context.Background()) })
	return seedSoftDeleteRigData(t, ctx, db, mgr, users, sessions, twofaStore, pkStore, resetTokens)
}

func seedSoftDeleteRigData(t *testing.T, ctx context.Context, db *sql.DB, mgr *AuthManager, users *EntityUserStore, sessions *EntitySessionStore, twofaStore *MemoryTwoFAStore, pkStore *MemoryPasskeyStore, resetTokens *MemoryMagicLinkTokenStore) *softDeleteSessionRig {
	t.Helper()
	u := seedUser(t, users, "trashed@example.com", "supersecret123")
	_, origHash, err := users.FindByEmail(ctx, "trashed@example.com")
	if err != nil {
		t.Fatal(err)
	}
	_ = users.LinkOAuth(ctx, u.GetID(), "google", "g-1")
	_ = users.LinkOAuth(ctx, u.GetID(), "github", "gh-1")
	secret := GenerateSecret()
	if err := twofaStore.SetTwoFA(ctx, u.GetID(), &TwoFAState{Enabled: true, Verified: true, Secret: secret}); err != nil {
		t.Fatal(err)
	}
	credID := []byte("cred-trash")
	if err := pkStore.AddPasskey(ctx, PasskeyCredential{
		ID: credID, UserID: u.GetID(), Name: "Keep", CreatedAt: time.Now().Add(-time.Hour),
	}, 10); err != nil {
		t.Fatal(err)
	}
	fullSess, err := sessions.Create(ctx, u.GetID(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := sessions.MarkTwoFactorVerified(ctx, fullSess.Token); err != nil {
		t.Fatal(err)
	}
	pendingSess, _, err := mgr.MintSession(ctx, u.GetID(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	resetTok, err := createPurposeToken(ctx, resetTokens, purposeReset, u.GetID(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	r := mountRoutes(mgr)
	return &softDeleteSessionRig{
		db: db, mgr: mgr, users: users, r: r,
		withMW: SessionMiddleware(mgr, WithSessionLogger(nil))(r),
		user:   u, origHash: origHash, totpSecret: secret, credID: credID,
		fullSess: fullSess, pendingSess: pendingSess, resetTok: resetTok,
	}
}

func assertSoftDeletedRoutesRefused(t *testing.T, rig *softDeleteSessionRig) {
	t.Helper()
	renameBody := `{"id":"` + b64url.EncodeToString(rig.credID) + `","name":"Moved"}`
	for _, tc := range []struct {
		name, method, path, body string
		h                        http.Handler
	}{
		{"mw accounts", http.MethodGet, "/auth/accounts", "", rig.withMW},
		{"mw unlink", http.MethodDelete, "/auth/unlink/google", "", rig.withMW},
		{"direct accounts", http.MethodGet, "/auth/accounts", "", rig.r},
		{"direct unlink", http.MethodDelete, "/auth/unlink/google", "", rig.r},
		{"mw 2fa enroll", http.MethodPost, "/auth/2fa/enroll", "", rig.withMW},
		{"direct 2fa enroll", http.MethodPost, "/auth/2fa/enroll", "", rig.r},
		{"direct 2fa disable", http.MethodPost, "/auth/2fa/disable", "", rig.r},
		{"direct 2fa backup-codes", http.MethodPost, "/auth/2fa/backup-codes", "", rig.r},
		{"mw passkey list", http.MethodGet, "/auth/passkey/list", "", rig.withMW},
		{"direct passkey list", http.MethodGet, "/auth/passkey/list", "", rig.r},
		{"direct passkey rename", http.MethodPost, "/auth/passkey/rename", renameBody, rig.r},
		{"direct oauth link", http.MethodGet, "/auth/oauth/mock/link", "", rig.r},
		{"direct send-verification", http.MethodPost, "/auth/send-verification", "", rig.r},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.AddCookie(&http.Cookie{Name: "session_id", Value: rig.fullSess.Token})
		w := httptest.NewRecorder()
		tc.h.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("SECURITY: [softdelete-session] %s (%s %s) admitted soft-deleted user: %d %s", tc.name, tc.method, tc.path, w.Code, w.Body.String())
		}
	}
}

func assertSoftDeletedChallengeRefused(t *testing.T, rig *softDeleteSessionRig) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/auth/2fa/challenge", strings.NewReader(`{"code":"`+totpNow(rig.totpSecret)+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: "session_id", Value: rig.pendingSess.Token})
	w := httptest.NewRecorder()
	rig.withMW.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("SECURITY: [softdelete-2fa-challenge] POST /auth/2fa/challenge minted verified session for soft-deleted user: %d %s", w.Code, w.Body.String())
	}
	if mintedSession(w) != "" {
		t.Errorf("SECURITY: [softdelete-2fa-challenge] POST /auth/2fa/challenge set a session cookie for soft-deleted user")
	}
}

func assertSoftDeletedStoreAndResetRefused(t *testing.T, rig *softDeleteSessionRig) {
	t.Helper()
	ctx := context.Background()
	uid := rig.user.GetID()
	if ok, err := rig.users.SwapPassword(ctx, uid, rig.origHash, "new-hash"); err != nil || ok {
		t.Errorf("SECURITY: [softdelete-store] SwapPassword on soft-deleted user = (%v, %v), want (false, nil)", ok, err)
	}
	resetBody, _ := json.Marshal(map[string]string{"token": rig.resetTok, "password": "brandnewpassword123"})
	resetReq := httptest.NewRequest(http.MethodPost, "/auth/reset-password", strings.NewReader(string(resetBody)))
	resetReq.Header.Set("Content-Type", "application/json")
	resetW := httptest.NewRecorder()
	rig.r.ServeHTTP(resetW, resetReq)
	if resetW.Code != http.StatusNotFound {
		t.Errorf("SECURITY: [softdelete-reset] POST /auth/reset-password wrote soft-deleted user: %d %s", resetW.Code, resetW.Body.String())
	}
	if err := rig.users.SetPassword(ctx, uid, "new-hash"); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("SECURITY: [softdelete-store] SetPassword on soft-deleted user = %v, want ErrUserNotFound", err)
	}
	if _, err := rig.users.HasPassword(ctx, uid); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("SECURITY: [softdelete-store] HasPassword on soft-deleted user = %v, want ErrUserNotFound", err)
	}
	if _, err := rig.users.IsEmailVerified(ctx, uid); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("SECURITY: [softdelete-store] IsEmailVerified on soft-deleted user = %v, want ErrUserNotFound", err)
	}
	if err := rig.users.MarkEmailVerified(ctx, uid); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("SECURITY: [softdelete-store] MarkEmailVerified on soft-deleted user = %v, want ErrUserNotFound", err)
	}
	if err := rig.users.ClearPassword(ctx, uid); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("SECURITY: [softdelete-store] ClearPassword on soft-deleted user = %v, want ErrUserNotFound", err)
	}
}

func assertUnstorablePasswordStoreRefused(t *testing.T, db *sql.DB, users *EntityUserStore) {
	t.Helper()
	ctx := context.Background()
	const badID = "id\x00tail"
	if _, err := db.Exec(`INSERT INTO users (id, email, password_hash, password_set, email_verified) VALUES (?, 'bad@example.com', 'h0', 1, 1)`, badID); err != nil {
		t.Fatal(err)
	}
	if err := users.SetPassword(ctx, badID, "h1"); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("SECURITY: [unstorable-store] SetPassword accepted unstorable ID: %v", err)
	}
	if ok, err := users.SwapPassword(ctx, badID, "h0", "h1"); ok || !errors.Is(err, ErrUserNotFound) {
		t.Errorf("SECURITY: [unstorable-store] SwapPassword accepted unstorable ID: (%v, %v)", ok, err)
	}
	if _, err := users.HasPassword(ctx, badID); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("SECURITY: [unstorable-store] HasPassword accepted unstorable ID: %v", err)
	}
	if _, err := users.IsEmailVerified(ctx, badID); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("SECURITY: [unstorable-store] IsEmailVerified accepted unstorable ID: %v", err)
	}
	if err := users.MarkEmailVerified(ctx, badID); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("SECURITY: [unstorable-store] MarkEmailVerified accepted unstorable ID: %v", err)
	}
	if err := users.ClearPassword(ctx, badID); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("SECURITY: [unstorable-store] ClearPassword accepted unstorable ID: %v", err)
	}
}

// Property: GET /auth/me and POST /auth/logout act only on the context
// principal's sessions when an outer middleware set one, and refuse API-token
// and embed-grant callers even when a session cookie rides along.
func TestMeAndLogoutBoundToPrincipal(t *testing.T) {
	ctx := context.Background()
	g := newTwoFASplitRig(t)
	_, tokens, _ := newTokenTestDB(t)

	_, attackerJWT, _ := g.login("attacker")
	victimSess, _, _ := g.login("victim")
	attackerSess, _, _ := g.login("attacker")

	jwtWrapped := RequireAuth(g.mgr.JWT())(g.r)
	assertForeignJWTBlocked(t, g, jwtWrapped, attackerJWT, victimSess)
	assertCrossUserCookieLogoutSafe(t, g, attackerSess, victimSess)

	victimTok, _, err := IssueToken(ctx, tokens, TokenSpec{
		Name: "narrow", OwnerKind: OwnerKindUser, OwnerID: g.victim.GetID(), Scopes: []string{"posts:read"},
	})
	if err != nil {
		t.Fatal(err)
	}
	freshVictim, _, _ := g.login("victim")
	tokWrapped := SessionMiddleware(g.mgr)(TokenMiddleware(g.mgr.UserStore(), nil, tokens)(g.r))
	assertDelegatedBlockedOnMeLogout(t, g, tokWrapped, freshVictim, victimTok, false)
	assertDelegatedBlockedOnMeLogout(t, g, g.r, freshVictim, "", true)
}

func assertForeignJWTBlocked(t *testing.T, g *twofaSplitRig, h http.Handler, attackerJWT, victimSess string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/auth/me", nil)
	req.Header.Set("Authorization", "Bearer "+attackerJWT)
	req.Header.Set("Cookie", "session_id="+victimSess)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code == http.StatusOK {
		t.Errorf("SECURITY: [me-principal] GET /auth/me answered 200 with victim's session under attacker's JWT: %s", w.Body.String())
	}
	lreq := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	lreq.Header.Set("Authorization", "Bearer "+attackerJWT)
	lreq.Header.Set("Cookie", "session_id="+victimSess)
	lw := httptest.NewRecorder()
	h.ServeHTTP(lw, lreq)
	if _, err := g.mgr.SessionStore().Get(context.Background(), victimSess); err != nil {
		t.Errorf("SECURITY: [logout-principal] POST /auth/logout under attacker's JWT revoked victim's session cookie")
	}
}

func assertCrossUserCookieLogoutSafe(t *testing.T, g *twofaSplitRig, attackerSess, victimSess string) {
	t.Helper()
	ctx := context.Background()
	h := SessionMiddleware(g.mgr)(g.r)
	req := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	req.Header.Set("Cookie", "session_id="+attackerSess+"; session_id="+victimSess)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if _, err := g.mgr.SessionStore().Get(ctx, victimSess); err != nil {
		t.Errorf("SECURITY: [logout-principal] POST /auth/logout as attacker revoked co-present victim session")
	}
	if _, err := g.mgr.SessionStore().Get(ctx, attackerSess); err == nil {
		t.Errorf("happy path: attacker's own session was not revoked on logout")
	}
}

func assertDelegatedBlockedOnMeLogout(t *testing.T, g *twofaSplitRig, h http.Handler, victimSess, bearer string, embed bool) {
	t.Helper()
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/auth/me"},
		{http.MethodPost, "/auth/logout"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("Cookie", "session_id="+victimSess)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if embed {
			req = req.WithContext(handler.SetUser(grantCtx(t), g.victim))
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("SECURITY: [delegated-session-route] %s %s admitted delegated caller (embed=%v): %d %s", tc.method, tc.path, embed, w.Code, w.Body.String())
		}
	}
	if _, err := g.mgr.SessionStore().Get(context.Background(), victimSess); err != nil {
		t.Errorf("SECURITY: [delegated-session-route] refused delegated logout (embed=%v) revoked victim's session", embed)
	}
}

// Property: RequireAuth clears any outer SessionMiddleware sessionAssurance
// when authenticating a JWT, so an in-process call or post-RecheckPrincipal
// context cannot carry a revoked session's 2FA assurance under a JWT.
func TestRequireAuthClearsSessionAssurance(t *testing.T) {
	manager, twofa, sessions, user := newInProcessAssuranceRig(t)
	if err := twofa.store.SetTwoFA(t.Context(), user.GetID(), &TwoFAState{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	sess, err := sessions.Create(t.Context(), user.GetID(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := sessions.MarkTwoFactorVerified(t.Context(), sess.Token); err != nil {
		t.Fatal(err)
	}
	jwtTok, err := manager.JWT().GenerateToken(user)
	if err != nil {
		t.Fatal(err)
	}

	// Happy control: SessionMiddleware alone carries verified assurance into InProcessHandler.
	sessionCtx := inProcessOuterContext(t, manager, sess.Token)
	ctrl := httptest.NewRecorder()
	inProcessAssuranceApp(manager, twofa).InProcessHandler().ServeHTTP(ctrl,
		httptest.NewRequest(http.MethodGet, "/protected", nil).WithContext(sessionCtx))
	if ctrl.Code != http.StatusNoContent {
		t.Fatalf("happy control: live verified session got %d, want 204", ctrl.Code)
	}

	// Attack: SessionMiddleware outer + RequireAuth(JWT) inner; revoke session and recheck.
	var captured context.Context
	chain := SessionMiddleware(manager)(RequireAuth(manager.JWT())(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		captured = r.Context()
	})))
	req := httptest.NewRequest(http.MethodGet, "/api", nil)
	req.AddCookie(&http.Cookie{Name: manager.Config().SessionCookie, Value: sess.Token})
	req.Header.Set("Authorization", "Bearer "+jwtTok)
	w := httptest.NewRecorder()
	chain.ServeHTTP(w, req)
	if captured == nil {
		t.Fatalf("setup: chain did not reach handler (code=%d)", w.Code)
	}
	if err := sessions.Delete(t.Context(), sess.Token); err != nil {
		t.Fatal(err)
	}
	refreshed, ok := handler.RecheckPrincipal(captured)
	if !ok {
		t.Fatal("setup: JWT RecheckPrincipal unexpectedly failed")
	}
	rec := httptest.NewRecorder()
	inProcessAssuranceApp(manager, twofa).InProcessHandler().ServeHTTP(rec,
		httptest.NewRequest(http.MethodGet, "/protected", nil).WithContext(refreshed))
	if rec.Code == http.StatusNoContent {
		t.Errorf("SECURITY: [jwt-assurance-leak] RequireAuth retained outer SessionMiddleware 2FA assurance after replacing PrincipalCheck with jwtRecheck: revoked session passed RequireTwoFA (%d)", rec.Code)
	}
}

type delegatedAuthRig struct {
	users           *EntityUserStore
	twofaStore      *MemoryTwoFAStore
	pkStore         *MemoryPasskeyStore
	verifyMails     *stubEmailSender
	r               *router.Router
	h               http.Handler
	user            User
	credID          []byte
	totpSecret      string
	verifiedSess    *Session
	pendingSess     *Session
	signedVerifyTok string
	plainTok        string
}

func newDelegatedAuthRig(t *testing.T) *delegatedAuthRig {
	t.Helper()
	ctx := context.Background()
	db := sqltest.OpenMemory(t)
	users := NewEntityUserStore(db, "users")
	sessions := NewEntitySessionStore(db, "sessions")
	_, tokens, _ := newTokenTestDB(t)
	verifyMails := &stubEmailSender{}
	twofaStore := NewMemoryTwoFAStore()
	pkStore := NewMemoryPasskeyStore()
	verifyTokens := NewMemoryMagicLinkTokenStore()
	mgr := New(AuthConfig{
		JWTSecret:           "delegated-auth-secret-0123456789abcdef",
		SessionCookie:       "session_id",
		SessionTTL:          time.Hour,
		UserStore:           users,
		SessionStore:        sessions,
		AllowInMemoryStores: true,
	})
	verify := NewEmailVerificationPlugin(EmailVerificationConfig{
		BaseURL: "https://example.com", EmailSender: verifyMails, TokenStore: verifyTokens,
		RateLimit:       &RateLimiterConfig{MaxAttempts: 1000, Window: time.Minute, BlockDuration: time.Minute},
		VerifyRateLimit: &RateLimiterConfig{MaxAttempts: 1000, Window: time.Minute, BlockDuration: time.Minute},
	})
	mgr.Use(NewCorePlugin().WithTwoFactorURL("/login/2fa"))
	mgr.Use(NewTwoFAPlugin(TwoFAConfig{
		Store:     twofaStore,
		RateLimit: &RateLimiterConfig{MaxAttempts: 1000, Window: time.Minute, BlockDuration: time.Minute},
	}))
	mgr.Use(NewPasskeyPlugin(PasskeyConfig{
		Store: pkStore, NoAddedNotice: true, RPID: "example.com",
		Origins: []string{"https://example.com"}, TwoFactorURL: "/login/2fa",
	}))
	mgr.Use(NewOAuth2Plugin(OAuth2Config{
		Providers: map[string]OAuth2Provider{"mock": &stubOAuthProvider{
			name: "mock", userInfo: &OAuth2UserInfo{ID: "p-1", Email: "alice@example.com", EmailVerified: true},
		}},
		StateSecret: "test-state-secret-0123456789", TwoFactorURL: "/login/2fa",
	}))
	mgr.Use(verify)
	if err := mgr.Init(nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.OnStop(context.Background()) })
	return seedDelegatedAuthData(t, ctx, mgr, users, sessions, tokens, twofaStore, pkStore, verify, verifyTokens, verifyMails)
}

func seedDelegatedAuthData(t *testing.T, ctx context.Context, mgr *AuthManager, users *EntityUserStore, sessions *EntitySessionStore, tokens APITokenStore, twofaStore *MemoryTwoFAStore, pkStore *MemoryPasskeyStore, verify *EmailVerificationPlugin, verifyTokens *MemoryMagicLinkTokenStore, verifyMails *stubEmailSender) *delegatedAuthRig {
	t.Helper()
	u := seedUser(t, users, "alice@example.com", "supersecret123")
	secret := GenerateSecret()
	if err := twofaStore.SetTwoFA(ctx, u.GetID(), &TwoFAState{Enabled: true, Verified: true, Secret: secret}); err != nil {
		t.Fatal(err)
	}
	credID := []byte("cred-1")
	if err := pkStore.AddPasskey(ctx, PasskeyCredential{
		ID: credID, UserID: u.GetID(), Name: "Original Key", CreatedAt: time.Now().Add(-time.Hour),
	}, 10); err != nil {
		t.Fatal(err)
	}
	verifiedSess, err := sessions.Create(ctx, u.GetID(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := sessions.MarkTwoFactorVerified(ctx, verifiedSess.Token); err != nil {
		t.Fatal(err)
	}
	pendingSess, _, err := mgr.MintSession(ctx, u.GetID(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	rawVerifyTok, err := createPurposeToken(ctx, verifyTokens, purposeVerify, u.GetID(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	plainTok, _, err := IssueToken(ctx, tokens, TokenSpec{
		Name: "read-only", OwnerKind: OwnerKindUser, OwnerID: u.GetID(), Scopes: []string{"posts:read"},
	})
	if err != nil {
		t.Fatal(err)
	}
	r := mountRoutes(mgr)
	return &delegatedAuthRig{
		users: users, twofaStore: twofaStore, pkStore: pkStore, verifyMails: verifyMails,
		r: r, h: SessionMiddleware(mgr)(TokenMiddleware(users, nil, tokens)(r)),
		user: u, credID: credID, totpSecret: secret, verifiedSess: verifiedSess,
		pendingSess: pendingSess, signedVerifyTok: verify.linkToken(rawVerifyTok, "alice@example.com"), plainTok: plainTok,
	}
}

// Property: delegated callers (scoped API tokens and embed grants) are refused
// with 401 on every interactive account route even when the user's session
// cookie rides on the request, leaving all account state untouched.
func TestDelegatedCallersRefusedOnAuth(t *testing.T) {
	rig := newDelegatedAuthRig(t)
	renameBody := `{"id":"` + b64url.EncodeToString(rig.credID) + `","name":"Pwned"}`
	challengeBody := `{"code":"` + totpNow(rig.totpSecret) + `"}`
	routes := []struct{ name, method, path, body, cookie string }{
		{"2fa disable", http.MethodPost, "/auth/2fa/disable", "", rig.verifiedSess.Token},
		{"2fa backup-codes", http.MethodPost, "/auth/2fa/backup-codes", "", rig.verifiedSess.Token},
		{"2fa challenge", http.MethodPost, "/auth/2fa/challenge", challengeBody, rig.pendingSess.Token},
		{"passkey list", http.MethodGet, "/auth/passkey/list", "", rig.verifiedSess.Token},
		{"passkey rename", http.MethodPost, "/auth/passkey/rename", renameBody, rig.verifiedSess.Token},
		{"oauth link", http.MethodGet, "/auth/oauth/mock/link", "", rig.verifiedSess.Token},
		{"send-verification", http.MethodPost, "/auth/send-verification", "", rig.verifiedSess.Token},
		{"verify-email", http.MethodGet, "/auth/verify-email?token=" + rig.signedVerifyTok, "", rig.verifiedSess.Token}, // not-a-secret: the rig's own signed link
	}
	for _, mode := range []string{"api-token", "embed"} {
		for _, tc := range routes {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				assertDelegatedAuthRefused(t, rig, mode, tc.method, tc.path, tc.body, tc.cookie)
			})
		}
	}
	assertDelegatedAuthStateUnchanged(t, rig)
}

func assertDelegatedAuthRefused(t *testing.T, rig *delegatedAuthRig, mode, method, path, body, cookie string) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(&http.Cookie{Name: "session_id", Value: cookie})
	w := httptest.NewRecorder()
	if mode == "api-token" {
		req.Header.Set("Authorization", "Bearer "+rig.plainTok)
		rig.h.ServeHTTP(w, req)
	} else {
		rig.r.ServeHTTP(w, req.WithContext(handler.SetUser(grantCtx(t), rig.user)))
	}
	if w.Code != http.StatusUnauthorized {
		t.Errorf("SECURITY: [delegated-route] %s on %s %s answered %d (body=%s), want 401", mode, method, path, w.Code, w.Body.String())
	}
}

func assertDelegatedAuthStateUnchanged(t *testing.T, rig *delegatedAuthRig) {
	t.Helper()
	ctx := context.Background()
	if st, _ := rig.twofaStore.GetTwoFA(ctx, rig.user.GetID()); st == nil || !st.Enabled {
		t.Errorf("SECURITY: [delegated-route] delegated caller disabled 2FA")
	}
	if cred, _ := rig.pkStore.GetPasskey(ctx, rig.credID); cred.Name != "Original Key" {
		t.Errorf("SECURITY: [delegated-route] delegated caller renamed passkey to %q", cred.Name)
	}
	if to, _ := rig.verifyMails.snapshot(); to != "" {
		t.Errorf("SECURITY: [delegated-route] delegated caller sent verification email to %q", to)
	}
	if verified, _ := rig.users.IsEmailVerified(ctx, rig.user.GetID()); verified {
		t.Errorf("SECURITY: [delegated-route] delegated caller marked email verified")
	}
}
