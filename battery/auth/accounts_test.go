package auth

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

// Building an app resolves isolation settings: framework/isolation looks
// for gofastr.settings.yml from the package directory up to the repo
// root, so these tests read the root file.
//
//gofastr:test-reads /gofastr.settings.yml

type linkingStore struct{ *memoryUserStore }

func newLinkingStore() *linkingStore { return &linkingStore{memoryUserStore: newMemoryUserStore()} }

func (s *linkingStore) UnlinkOAuthGuarded(_ context.Context, userID, provider string) (UnlinkOutcome, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.linksMap()
	var found *linkKey
	count := 0
	for k, e := range m {
		if e.userID != userID {
			continue
		}
		count++
		if k.provider == provider {
			kc := k
			found = &kc
		}
	}
	if found == nil {
		return UnlinkNotLinked, nil
	}
	if count <= 1 && (s.byID[userID] == nil || !s.byID[userID].passwordSet) {
		return UnlinkRefusedLast, nil
	}
	delete(m, *found)
	return UnlinkRemoved, nil
}

func setupAccountsRig(t *testing.T, create func(*linkingStore) User, providers ...string) (*authRig, *linkingStore, User, *http.Cookie) {
	t.Helper()
	store := newLinkingStore()
	u := create(store)
	for i, prov := range providers {
		_ = store.LinkOAuth(ctxBg(), u.GetID(), prov, prov+"-id-"+string(rune('1'+i)))
	}
	rig := newAuthRig(t, rigConfig(func(c *AuthConfig) { c.SessionCookie = "session_id" }), rigUserStore(store), rigCore(), rigPlugins(NewAccountsPlugin()))
	_, ck := rig.mintSession(u.GetID())
	return rig, store, u, ck
}

func oauthOnlyAlice(s *linkingStore) User {
	u, _ := s.CreateUserNoPassword(ctxBg(), "alice@example.com", []string{"user"})
	return u
}

func passwordAlice(s *linkingStore) User {
	u, _ := s.CreateUser(ctxBg(), "alice@example.com", "h", []string{"user"})
	return u
}

func setupAccountsTest(t *testing.T) (*AuthManager, *linkingStore, *router.Router, string) {
	t.Helper()
	rig, store, _, ck := setupAccountsRig(t, oauthOnlyAlice, "google", "github")
	return rig.mgr, store, rig.router, ck.Value
}

func TestAccounts_List(t *testing.T) {
	_, _, r, sess := setupAccountsTest(t)
	w := serveReq(r, http.MethodGet, "/auth/accounts", nil, withCookie(&http.Cookie{Name: "session_id", Value: sess}))
	wantCode(t, w, http.StatusOK)
	if resp := decodeJSON[struct {
		Accounts []Account `json:"accounts"`
	}](t, w); len(resp.Accounts) != 2 {
		t.Fatalf("expected 2 linked accounts, got %d", len(resp.Accounts))
	}
}

func TestAccounts_Unlink(t *testing.T) {
	rig, store, u, ck := setupAccountsRig(t, oauthOnlyAlice, "google", "github")
	wantCode(t, rig.delete("/auth/unlink/github", withCookie(ck)), http.StatusOK)
	if accts, _ := store.ListAccounts(ctxBg(), u.GetID()); len(accts) != 1 || accts[0].Provider != "google" {
		t.Fatalf("expected only google linked; got %+v", accts)
	}
}

func TestAccounts_Unlink_OAuthOnlyUserCannotUnlinkLast(t *testing.T) {
	rig, _, _, ck := setupAccountsRig(t, oauthOnlyAlice, "google")
	wantCode(t, rig.delete("/auth/unlink/google", withCookie(ck)), http.StatusConflict)
}

func TestAccounts_Unlink_PasswordUserCanUnlinkAll(t *testing.T) {
	rig, _, _, ck := setupAccountsRig(t, passwordAlice, "google")
	wantCode(t, rig.delete("/auth/unlink/google", withCookie(ck)), http.StatusOK)
}

func TestAccounts_Unlink_OAuthOnlyMultipleLinks_StillCanReduceToOne(t *testing.T) {
	rig, _, _, ck := setupAccountsRig(t, oauthOnlyAlice, "google", "github")
	wantCode(t, rig.delete("/auth/unlink/github", withCookie(ck)), http.StatusOK)
}

func TestAccounts_Unlink_RefusesLast(t *testing.T) {
	rig, _, _, ck := setupAccountsRig(t, oauthOnlyAlice, "google", "github")
	wantCode(t, rig.delete("/auth/unlink/github", withCookie(ck)), http.StatusOK)
	wantCode(t, rig.delete("/auth/unlink/google", withCookie(ck)), http.StatusConflict)
}

// ─── concurrent unlink atomicity & assurance ───────────────────────────────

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
	store := newLinkingStore()
	u := oauthVal(store.CreateUserNoPassword(ctxBg(), "race@example.com", []string{"user"}))(t)
	for _, pair := range [][2]string{{"google", "g-1"}, {"github", "gh-1"}, {"gitlab", "gl-1"}} {
		oauthOK(t, store.LinkOAuth(ctxBg(), u.GetID(), pair[0], pair[1]))
	}
	rv := &rendezvousUnlinkStore{linkingStore: store, rendezvous: rendezvous{release: make(chan struct{})}}
	rig := newAuthRig(t, rigConfig(func(c *AuthConfig) { c.SessionCookie = "session_id" }), rigUserStore(rv), rigCore(), rigPlugins(NewAccountsPlugin()))
	_, ck := rig.mintSession(u.GetID())

	wantCode(t, rig.delete("/auth/unlink/gitlab", withCookie(ck)), http.StatusOK)
	rv.armed.Store(true)
	outcomes := make(chan int, 2)
	for _, prov := range []string{"google", "github"} {
		go func(p string) { outcomes <- rig.delete("/auth/unlink/"+p, withCookie(ck)).Code }(prov)
	}
	codes := []int{<-outcomes, <-outcomes}
	succeeded := 0
	for _, c := range codes {
		if c == http.StatusOK {
			succeeded++
		}
	}
	if remaining := oauthVal(store.ListAccounts(ctxBg(), u.GetID()))(t); succeeded == 2 && len(remaining) == 0 {
		t.Errorf("SECURITY: [unlink-race] both concurrent unlinks succeeded (%v) and 0 methods remain", codes)
	}
}

func enrollAccountsTwoFA(t *testing.T, rig *authRig, ck *http.Cookie) {
	t.Helper()
	er := decodeJSON[struct{ Secret string }](t, rig.do(http.MethodPost, "/auth/2fa/enroll", nil, withCookie(ck)))
	wantCode(t, rig.postJSON("/auth/2fa/verify", map[string]string{"code": totpNow(er.Secret)}, withCookie(ck)), http.StatusOK)
}

func TestAccountsRequireTwoFAAndSession(t *testing.T) {
	db := sqltest.OpenMemory(t)
	users, sessions := NewEntityUserStore(db, "users"), NewEntitySessionStore(db, "sessions")
	_, tokens, _ := newTokenTestDB(t)
	rig := newAuthRig(t, rigProd(),
		rigConfig(func(c *AuthConfig) {
			c.JWTSecret = "accounts-assurance-secret-0123456789abcdef"
			c.SessionCookie = "session_id"
			c.SessionTTL = time.Hour
		}),
		rigUserStore(users), rigSessionStore(sessions),
		rigPlugins(
			NewCorePlugin().WithTwoFactorURL("/login/2fa"),
			NewTwoFAPlugin(TwoFAConfig{Store: NewMemoryTwoFAStore(), RateLimit: &RateLimiterConfig{MaxAttempts: 1000, Window: time.Minute, BlockDuration: time.Minute}}),
			NewAccountsPlugin(),
		),
	)
	u := rig.seedUser("alice@example.com", "supersecret123")
	for _, prov := range []string{"google", "github", "gitlab"} {
		oauthOK(t, users.LinkOAuth(ctxBg(), u.GetID(), prov, prov+"-id"))
	}
	h := SessionMiddleware(rig.mgr)(TokenMiddleware(users, nil, tokens)(rig.router))
	early, owner := rig.loginCookie("alice@example.com", "supersecret123"), rig.loginCookie("alice@example.com", "supersecret123")
	enrollAccountsTwoFA(t, rig, owner)
	pending := rig.loginCookie("alice@example.com", "supersecret123")
	plainTok, _, err := IssueToken(ctxBg(), tokens, TokenSpec{Name: "read-only", OwnerKind: OwnerKindUser, OwnerID: u.GetID(), Scopes: []string{"posts:read"}})
	oauthOK(t, err)
	embedOpt := withCtx(func(context.Context) context.Context { return grantCtx(t) })

	for _, tc := range []struct {
		name, method, path string
		opts               []reqOption
		want               int
	}{
		{"pre-2fa list", http.MethodGet, "/auth/accounts", []reqOption{withCookie(early)}, http.StatusForbidden},
		{"pre-2fa unlink", http.MethodDelete, "/auth/unlink/google", []reqOption{withCookie(early)}, http.StatusForbidden},
		{"pending list", http.MethodGet, "/auth/accounts", []reqOption{withCookie(pending)}, http.StatusForbidden},
		{"pending unlink", http.MethodDelete, "/auth/unlink/google", []reqOption{withCookie(pending)}, http.StatusForbidden},
		{"api-token list", http.MethodGet, "/auth/accounts", []reqOption{withCookie(owner), withBearer(plainTok)}, http.StatusUnauthorized},
		{"api-token unlink", http.MethodDelete, "/auth/unlink/google", []reqOption{withCookie(owner), withBearer(plainTok)}, http.StatusUnauthorized},
		{"embed list", http.MethodGet, "/auth/accounts", []reqOption{withCookie(owner), embedOpt}, http.StatusUnauthorized},
		{"embed unlink", http.MethodDelete, "/auth/unlink/google", []reqOption{withCookie(owner), embedOpt}, http.StatusUnauthorized},
	} {
		if w := serveReq(h, tc.method, tc.path, nil, tc.opts...); w.Code != tc.want {
			t.Errorf("SECURITY: [accounts-assurance] %s = %d, want %d", tc.name, w.Code, tc.want)
		}
	}
	if accts := oauthVal(users.ListAccounts(ctxBg(), u.GetID()))(t); len(accts) != 3 {
		t.Errorf("SECURITY: [accounts-assurance] refused attacks removed links: %d left", len(accts))
	}
	for _, tc := range []struct{ method, path string }{{http.MethodGet, "/auth/accounts"}, {http.MethodDelete, "/auth/unlink/gitlab"}} {
		w := serveReq(h, tc.method, tc.path, nil, withCookie(owner))
		wantCode(t, w, http.StatusOK)
		wantNoStore(t, w)
	}
}

// ─── account guard security ────────────────────────────────────────────────

func TestRegisterNoticeKeepsMailCooldown(t *testing.T) {
	sender := &recordingMailer{}
	rig := newAuthRig(t, rigConfig(func(c *AuthConfig) {
		c.SessionCookie = "session_id"
		c.RegisterEmailSender = sender
		c.RegisterRateLimit = &RateLimiterConfig{MaxAttempts: 100, Window: time.Minute, BlockDuration: time.Minute}
	}), rigCore())
	rig.seedUser("holder@example.com", "supersecret1")
	for _, ip := range []string{"203.0.113.1:9", "203.0.113.2:9", "203.0.113.3:9", "203.0.113.4:9", "203.0.113.5:9"} {
		wantCode(t, rig.postJSON("/auth/register", map[string]string{"email": "holder@example.com", "password": "supersecret1"}, withRemoteAddr(ip)), http.StatusAccepted)
	}
	stopCtx, cancel := context.WithTimeout(ctxBg(), 5*time.Second)
	defer cancel()
	oauthOK(t, rig.mgr.OnStop(stopCtx))
	if n := sender.count(); n != 1 {
		t.Errorf("SECURITY: %d duplicate-registration notices sent, want 1", n)
	}
}

type bareSessions struct{ SessionStore }

func TestChangeFailsIfSessionsStay(t *testing.T) {
	h := newChangeHarness(t, nil)
	h.mgr.sessionStore = bareSessions{h.mgr.sessionStore}
	if w := h.change(h.sess.Token, map[string]string{"current_password": "oldpw123", "password": "brandnewpw1"}); w.Code == http.StatusOK {
		t.Errorf("SECURITY: change without session purger answered %d", w.Code)
	}
}

func TestChangeFailsIfMailedLinksStay(t *testing.T) {
	h := newPurgeHarness(t, "m@example.com", failingLinkPurge{NewMemoryMagicLinkTokenStore()})
	sess := oauthVal(h.mgr.SessionStore().Create(ctxBg(), h.user.ID, time.Hour))(t)
	if code := h.post(t, "/auth/password", map[string]string{"current_password": "oldpw123", "password": "brandnewpw1"}, sess.Token); code == http.StatusOK {
		t.Errorf("SECURITY: change whose mailed-link purge failed answered %d", code)
	}
}

func TestMeFailsClosedOnLookupError(t *testing.T) {
	h := newChangeHarness(t, nil)
	h.mgr.SetUserStore(&flakyUserStore{err: errors.New("connection refused")})
	if w := serveReq(h.r, http.MethodGet, "/auth/me", nil, withCookie(&http.Cookie{Name: "session_id", Value: h.sess.Token})); w.Code == http.StatusOK {
		t.Errorf("SECURITY: /me answered %d on lookup failure", w.Code)
	}
}

// ─── unlink token revocation & retry ───────────────────────────────────────

type failFirstDelete struct {
	OAuthTokenStore
	failed bool
}

func (s *failFirstDelete) Delete(ctx context.Context, userID, provider string) error {
	if !s.failed {
		s.failed = true
		return errors.New("transient delete failure")
	}
	return s.OAuthTokenStore.Delete(ctx, userID, provider)
}

func setupUnlinkTokenRig(t *testing.T, wrap func(*SQLOAuthTokenStore) OAuthTokenStore) (*authRig, *SQLOAuthTokenStore, User, *http.Cookie) {
	t.Helper()
	db := sqltest.OpenMemory(t)
	users := NewEntityUserStore(db, "users")
	oauthOK(t, users.EnsureSchema(ctxBg()))
	inner := oauthVal(NewSQLOAuthTokenStore(db, SQLOAuthTokenStoreConfig{EncryptionKey: []byte("test-oauth-token-store-key-0123456789")}))(t)
	var tokenStore OAuthTokenStore = inner
	if wrap != nil {
		tokenStore = wrap(inner)
	}
	u := seedUser(t, users, "alice@example.com", "supersecret1")
	oauthOK(t, users.LinkOAuth(ctxBg(), u.GetID(), "stub", "ext-1"))
	oauthSaveTok(t, inner, OAuthTokenRecord{UserID: u.GetID(), Provider: "stub", AccessToken: "at-secret", RefreshToken: "rt-secret", Expiry: time.Now().Add(time.Hour)}) // not-a-secret: fixture
	rig := newAuthRig(t, rigConfig(func(c *AuthConfig) { c.SessionCookie = "session_id" }), rigUserStore(users), rigCore(),
		rigPlugins(NewOAuth2Plugin(OAuth2Config{TokenStore: tokenStore, StateSecret: "unlink-test-state-01"}), NewAccountsPlugin()))
	return rig, inner, u, rig.loginCookie("alice@example.com", "supersecret1")
}

func TestUnlinkRetryDropsStrandedToken(t *testing.T) {
	rig, inner, u, ck := setupUnlinkTokenRig(t, func(s *SQLOAuthTokenStore) OAuthTokenStore { return &failFirstDelete{OAuthTokenStore: s} })
	wantCode(t, rig.delete("/auth/unlink/stub", withCookie(ck)), http.StatusInternalServerError)
	_ = rig.delete("/auth/unlink/stub", withCookie(ck))
	if _, err := inner.Get(ctxBg(), u.GetID(), "stub"); err == nil {
		t.Fatal("retried unlink left provider refresh token stored")
	}
}

func TestUnlinkDropsStoredProviderTokens(t *testing.T) {
	rig, inner, u, ck := setupUnlinkTokenRig(t, nil)
	wantCode(t, rig.delete("/auth/unlink/stub", withCookie(ck)), http.StatusOK)
	if _, err := inner.Get(ctxBg(), u.GetID(), "stub"); err == nil {
		t.Fatal("SECURITY: [unlink-tokens] stored OAuth token survived DELETE /auth/unlink/stub")
	}
}
