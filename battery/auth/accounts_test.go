//gofastr:test-reads /gofastr.settings.yml
//gofastr:test-reads /framework/docs/content/auth.md

package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/embed"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

// Building an app resolves isolation settings: framework/isolation looks
// for gofastr.settings.yml from the package directory up to the repo
// root, so these tests read the root file.
//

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

func enrollAccountsTwoFA(t *testing.T, rig *authRig, ck *http.Cookie) *http.Cookie {
	t.Helper()
	er := decodeJSON[struct{ Secret string }](t, rig.do(http.MethodPost, "/auth/2fa/enroll", nil, withCookie(ck)))
	vw := rig.postJSON("/auth/2fa/verify", map[string]string{"code": totpNow(er.Secret)}, withCookie(ck))
	wantCode(t, vw, http.StatusOK)
	return &http.Cookie{Name: "session_id", Value: steppedUpSessionCookie(t, vw, "session_id", ck.Value)}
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
	owner = enrollAccountsTwoFA(t, rig, owner)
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

// ─── audit sink & middleware helpers ────────────────────────────────────────

type capturingSink struct {
	mu     sync.Mutex
	events []SecurityEvent
}

func (c *capturingSink) SecurityEvent(_ context.Context, ev SecurityEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, ev)
}

func (c *capturingSink) assertNoLeak(t *testing.T, needle string) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, ev := range c.events {
		if strings.Contains(ev.Kind, needle) {
			t.Errorf("audit event[%d].Kind contains plaintext: %q", i, ev.Kind)
		}
		for k, v := range ev.Meta {
			if strings.Contains(v, needle) {
				t.Errorf("audit event[%d].Meta[%q] contains plaintext: %q", i, k, v)
			}
		}
	}
}

func (c *capturingSink) assertAuthFailedReason(t *testing.T, reason string) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, ev := range c.events {
		if ev.Kind == "token.auth_failed" && ev.Meta["reason"] == reason {
			return
		}
	}
	t.Errorf("missing token.auth_failed reason=%s audit event", reason)
}

func tokRunMwClearsUser(t *testing.T, users UserStore, accounts ServiceAccountStore, tokens APITokenStore, cred string, opts ...TokenMiddlewareOption) User {
	t.Helper()
	req := bearerRequest("GET", "/x", cred, "")
	return tokProbeMW(TokenMiddleware(users, accounts, tokens, opts...), req.WithContext(handler.SetUser(req.Context(), &BasicUser{ID: "outer-user", Email: "outer@example.com"}))).user
}

// ─── plaintext storage, fail-closed auth & auditing ─────────────────────────

func TestAPIToken_PlaintextNeverStored(t *testing.T) {
	db, ts, _ := newTokenTestDB(t)
	pt, rec := tokMustIssue(t, ts, TokenSpec{Name: "secret", OwnerKind: "user", OwnerID: "u1", Scopes: []string{"a:b"}})
	if !strings.HasPrefix(pt, TokenPrefix) || len(pt) != 45 {
		t.Fatalf("unexpected token shape: %q", pt)
	}
	cols := []string{"id", "name", "owner_kind", "owner_id", "prefix", "hash", "scopes", "expires_at", "last_used_at", "revoked_at", "created_at"}
	rawVals, ptrs := make([]any, len(cols)), make([]any, len(cols))
	for i := range rawVals {
		ptrs[i] = &rawVals[i]
	}
	pkMust(t, db.QueryRow("SELECT "+strings.Join(cols, ", ")+" FROM auth_api_tokens WHERE id = $1", rec.ID).Scan(ptrs...))
	for i, col := range cols {
		if got := fmt.Sprintf("%v", rawVals[i]); strings.Contains(got, pt) {
			t.Errorf("column %q contains plaintext token: %q", col, got)
		}
	}
}

func TestAPIToken_UnknownTokenClearsUser(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	cred, _ := generateAPITokenPlaintext(TokenPrefix)
	if seen := tokRunMwClearsUser(t, tokSingleUser("u"), nil, ts, cred); seen != nil {
		t.Errorf("IDENTITY LEAK: unknown gfsk_ token left outer user %+v", seen)
	}
}

func TestAPIToken_RevokedTokenClearsUser(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	pt, rec := tokMustIssue(t, ts, TokenSpec{Name: "t", OwnerKind: "user", OwnerID: "u"})
	pkMust(t, ts.Revoke(context.Background(), rec.ID, "user", "u"))
	if seen := tokRunMwClearsUser(t, tokSingleUser("u"), nil, ts, pt); seen != nil {
		t.Errorf("IDENTITY LEAK: revoked token left outer user %+v", seen)
	}
}

func TestAPIToken_ExpiredTokenClearsUser(t *testing.T) {
	db, ts, _ := newTokenTestDB(t)
	pt, rec := tokMustIssue(t, ts, TokenSpec{Name: "t", OwnerKind: "user", OwnerID: "u", TTL: time.Hour})
	tokMustExecSQL(t, db, "UPDATE auth_api_tokens SET expires_at = $1 WHERE id = $2", time.Now().Add(-time.Hour), rec.ID)
	if seen := tokRunMwClearsUser(t, tokSingleUser("u"), nil, ts, pt); seen != nil {
		t.Errorf("IDENTITY LEAK: expired token left outer user %+v", seen)
	}
}

func TestAPIToken_DisabledServiceAccountAnonymous(t *testing.T) {
	_, ts, ss := newTokenTestDB(t)
	ctx, sa := context.Background(), NewServiceAccount("bot", []string{"deploy"})
	pkMust(t, ss.Create(ctx, sa))
	pt, _ := tokMustIssue(t, ts, TokenSpec{Name: "t", OwnerKind: "service", OwnerID: sa.ID})
	pkMust(t, ss.SetDisabled(ctx, sa.ID, true))
	if seen := tokRunMwClearsUser(t, nil, ss, ts, pt); seen != nil {
		t.Errorf("IDENTITY LEAK: disabled service account resolved as %+v", seen)
	}
}

func TestAPIToken_OwnerMissingAudits(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	pt, _ := tokMustIssue(t, ts, TokenSpec{Name: "t", OwnerKind: "user", OwnerID: "ghost"})
	sink := &capturingSink{}
	if seen := tokRunMwClearsUser(t, &staticUserStore{byID: map[string]User{}}, nil, ts, pt, WithTokenAudit(sink)); seen != nil {
		t.Errorf("owner_missing token resolved as %+v, want anonymous", seen)
	}
	sink.assertAuthFailedReason(t, "owner_missing")
	sink.assertNoLeak(t, pt)
}

func TestAPIToken_NonGfskBearerPassesThrough(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	if seen := tokRunMwClearsUser(t, tokSingleUser("u"), nil, ts, "plain-jwt-value"); seen == nil || seen.GetID() != "outer-user" {
		t.Errorf("non-gfsk bearer must pass through; saw %+v, want outer-user", seen)
	}
}

func TestAPIToken_CreateIgnoresBodyOwner(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	ctx := context.Background()
	plugin := tokPluginRig(t, ts)
	wantCode(t, tokServeSession(t, plugin, plugin.createTokenHandler(), "POST", "/auth/tokens", `{"name":"pwn","owner_kind":"service","owner_id":"evil","scopes":["a:b"]}`, &BasicUser{ID: "alice"}), http.StatusOK)
	if toks, err := ts.List(ctx, "user", "alice"); err != nil || len(toks) != 1 {
		t.Errorf("alice tokens = %d (err=%v), want 1", len(toks), err)
	}
	for _, kind := range []string{"user", "service"} {
		if toks, _ := ts.List(ctx, kind, "evil"); len(toks) != 0 {
			t.Errorf("body owner leaked: %d %s tokens owned by evil", len(toks), kind)
		}
	}
}

func TestAPIToken_RevokeOwnerScopedHTTP(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	plugin, alice, bob := tokPluginRig(t, ts), &BasicUser{ID: "alice"}, &BasicUser{ID: "bob"}
	createRec := tokServeSession(t, plugin, plugin.createTokenHandler(), "POST", "/auth/tokens", `{"name":"alice-tok"}`, alice)
	wantCode(t, createRec, http.StatusOK)
	id := decodeJSON[struct{ ID string }](t, createRec).ID
	wantCode(t, tokServeDelete(t, plugin, id, bob), http.StatusNotFound)
	wantCode(t, tokServeDelete(t, plugin, id, alice), http.StatusNoContent)
}

func TestAPIToken_EmptyScopesDenied(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	users := tokSingleUser("u")
	pt, _ := tokMustIssue(t, ts, TokenSpec{Name: "t", OwnerKind: "user", OwnerID: "u"})
	var got bool
	TokenMiddleware(users, nil, ts)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = HasScope(r.Context(), "anything:read") })).ServeHTTP(httptest.NewRecorder(), bearerRequest("GET", "/x", pt, ""))
	if got {
		t.Error("empty-scopes token HasScope = true, want false")
	}
	rec := httptest.NewRecorder()
	TokenMiddleware(users, nil, ts)(RequireScope("posts:read")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))).ServeHTTP(rec, bearerRequest("GET", "/x", pt, ""))
	wantCode(t, rec, http.StatusForbidden)
}

func TestAPIToken_AuditNeverContainsPlaintext(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	pt, rec := tokMustIssue(t, ts, TokenSpec{Name: "t", OwnerKind: "user", OwnerID: "u"})
	pkMust(t, ts.Revoke(context.Background(), rec.ID, "user", "u"))
	sink := &capturingSink{}
	tokProbeMW(TokenMiddleware(tokSingleUser("u"), nil, ts, WithTokenAudit(sink)), bearerRequest("GET", "/x", pt, ""))
	sink.assertAuthFailedReason(t, "revoked")
	sink.assertNoLeak(t, pt)
}

func TestAPIToken_IssueTokenErrorsNoPlaintext(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	good, _ := tokMustIssue(t, ts, TokenSpec{Name: "t", OwnerKind: "user", OwnerID: "u"})
	if _, _, err := IssueToken(context.Background(), ts, TokenSpec{OwnerKind: "user", OwnerID: "u"}); err == nil || strings.Contains(err.Error(), good) {
		t.Errorf("validation error leaked plaintext: %v", err)
	}
}

func TestAPIToken_MalformedGfskTokenAnonymous(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	valid, err := generateAPITokenPlaintext(TokenPrefix)
	pkMust(t, err)
	for i, cred := range []string{valid[:len(TokenPrefix)+3], TokenPrefix + strings.Repeat("z", 40), valid[:len(TokenPrefix)]} {
		if seen := tokRunMwClearsUser(t, tokSingleUser("u"), nil, ts, cred); seen != nil {
			t.Errorf("malformed gfsk_[%d] %q resolved as %+v", i, cred, seen)
		}
	}
}

func TestTokenCreateRejectsNegativeTTL(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	plugin := tokPluginRig(t, ts)
	wantCode(t, tokServeSession(t, plugin, plugin.createTokenHandler(), "POST", "/auth/tokens", `{"name":"oops","ttl_seconds":-1}`, &BasicUser{ID: "alice"}), http.StatusBadRequest)
	if rows, err := ts.List(context.Background(), "user", "alice"); err != nil || len(rows) != 0 {
		t.Fatalf("negative-ttl mint left %d rows (err=%v)", len(rows), err)
	}
}

type tokFailingStore struct {
	APITokenStore
	err error
}

func (s tokFailingStore) Create(context.Context, APIToken, string) error { return s.err }

func TestTokenCreate_StoreErrNotLeaked(t *testing.T) {
	plugin := tokPluginRig(t, tokFailingStore{err: errors.New("pq: connect ECONNREFUSED internal-host.db:5432 SENTINEL-7f3a2b")})
	w := tokServeSession(t, plugin, plugin.createTokenHandler(), "POST", "/auth/tokens", `{"name":"n"}`, &BasicUser{ID: "alice"})
	if strings.Contains(w.Body.String(), "SENTINEL-7f3a2b") {
		t.Errorf("SECURITY: POST /auth/tokens echoed raw store error: %s", w.Body)
	}
	wantCode(t, w, http.StatusInternalServerError)
}

func TestShouldTouchLastUsedBoundaries(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name string
		last *time.Time
		want bool
	}{
		{"never used", nil, true},
		{"59s ago", new(now.Add(-59 * time.Second)), false},
		{"61s ago", new(now.Add(-lastUsedTouchInterval - time.Second)), true},
	} {
		if got := shouldTouchLastUsed(tc.last); got != tc.want {
			t.Errorf("%s: shouldTouchLastUsed = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestTokenExpiryBoundaryFailsClosed(t *testing.T) {
	db, ts, _ := newTokenTestDB(t)
	users := tokSingleUser("u")
	atBoundary, rec := tokMustIssue(t, ts, TokenSpec{Name: "boundary", OwnerKind: "user", OwnerID: "u", TTL: time.Hour})
	tokMustExecSQL(t, db, "UPDATE auth_api_tokens SET expires_at = $1 WHERE id = $2", time.Now().UTC(), rec.ID)
	if seen := tokRunMwClearsUser(t, users, nil, ts, atBoundary); seen != nil {
		t.Errorf("SECURITY: at-now expiry resolved as %+v", seen)
	}
	future, _ := tokMustIssue(t, ts, TokenSpec{Name: "future", OwnerKind: "user", OwnerID: "u", TTL: time.Hour})
	if p := tokProbeMW(TokenMiddleware(users, nil, ts), bearerRequest("GET", "/x", future, "")); p.user == nil || p.user.GetID() != "u" {
		t.Errorf("future-expiry control got %v, want u", p.user)
	}
}

func TestGarbageOwnerKindFailsClosed(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	cred, err := generateAPITokenPlaintext(TokenPrefix)
	pkMust(t, err)
	pkMust(t, ts.Create(context.Background(), APIToken{
		ID: "tok-garbage-kind", Name: "t", OwnerKind: "attacker", OwnerID: "u",
		Prefix: tokenDisplayPrefix(cred), Scopes: []string{"a:read"}, CreatedAt: time.Now().UTC(),
	}, sha256hex(cred)))
	sink := &capturingSink{}
	if p := tokProbeMW(TokenMiddleware(tokSingleUser("u"), nil, ts, WithTokenAudit(sink)), bearerRequest("GET", "/x", cred, "")); p.user != nil {
		t.Errorf("SECURITY: garbage owner_kind resolved as %+v", p.user)
	}
	sink.assertAuthFailedReason(t, "owner_missing")
	sink.assertNoLeak(t, cred)
}

// ─── erasure, mint step-up, TTL bounds & text validation ────────────────────

func TestEraseRemovesUserAPITokens(t *testing.T) {
	db, ctx := sqltest.OpenMemory(t), context.Background()
	s, err := NewSQLAPITokenStore(db, WithAPITokenTable("machine_tokens"))
	pkMust(t, err)
	for _, tok := range []APIToken{
		{ID: "t1", Name: "mine", OwnerKind: OwnerKindUser, OwnerID: "u1"},
		{ID: "t2", Name: "svc", OwnerKind: OwnerKindService, OwnerID: "u1"},
		{ID: "t3", Name: "theirs", OwnerKind: OwnerKindUser, OwnerID: "u2"},
	} {
		tok.Prefix, tok.CreatedAt = "gf_", time.Now()
		pkMust(t, s.Create(ctx, tok, "hash-"+tok.ID))
	}
	app, dir := framework.NewApp(framework.WithDB(db)), t.TempDir()
	pkMust(t, app.ExportData(ctx, dir))
	if rows := ndjsonRows(t, dir, "auth_api_tokens-machine_tokens"); len(rows) != 3 {
		t.Errorf("export holds %d token row(s), want 3", len(rows))
	}
	_, err = app.EraseUserData(ctx, "u1")
	pkMust(t, err)
	for hash, want := range map[string]bool{"hash-t1": false, "hash-t2": true, "hash-t3": true} {
		if got, err := s.FindByHash(ctx, hash); err != nil || (got != nil) != want {
			t.Errorf("token %s stored = %v (err=%v), want %v", hash, got != nil, err, want)
		}
	}
}

type tokMintRig struct {
	t           *testing.T
	sessH, jwtH http.Handler
	tokens      *SQLAPITokenStore
}

func newTokMintRig(t *testing.T) *tokMintRig {
	t.Helper()
	_, ts, _ := newTokenTestDB(t)
	r := newAuthRig(t, rigProd(),
		rigConfig(func(c *AuthConfig) {
			c.JWTSecret, c.SessionCookie = "mint-secret-0123456789abcdef-0123456789abcdef", "session_id"
		}),
		rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), NewTwoFAPlugin(TwoFAConfig{RateLimit: new(pkTightLimit(1000))}), NewTokensPlugin(ts)),
	)
	r.seedUser("victim@example.com", "victim-password-1")
	return &tokMintRig{t: t, sessH: SessionMiddleware(r.mgr)(r.router), jwtH: RequireAuth(r.mgr.JWT())(r.router), tokens: ts}
}

func (g *tokMintRig) do(h http.Handler, method, path, body, bearer, cookie string) *httptest.ResponseRecorder {
	var opts []reqOption
	if body != "" {
		opts = append(opts, withContentType("application/json"))
	}
	if bearer != "" {
		opts = append(opts, withBearer(bearer))
	}
	if cookie != "" {
		opts = append(opts, withReqHeader("Cookie", "session_id="+cookie))
	}
	return serveReq(h, method, path, strings.NewReader(body), opts...)
}

func (g *tokMintRig) login() (cookie, jwt string) {
	g.t.Helper()
	w := g.do(g.sessH, http.MethodPost, "/auth/login", `{"email":"victim@example.com","password":"victim-password-1"}`, "", "")
	wantCode(g.t, w, http.StatusOK)
	return mustCookie(g.t, w, "session_id").Value, decodeJSON[struct{ Token string }](g.t, w).Token
}

func (g *tokMintRig) enroll(cookie string) string {
	g.t.Helper()
	secret := decodeJSON[struct{ Secret string }](g.t, g.do(g.sessH, http.MethodPost, "/auth/2fa/enroll", "", "", cookie)).Secret
	w := g.do(g.sessH, http.MethodPost, "/auth/2fa/verify", fmt.Sprintf(`{"code":%q}`, totpNow(secret)), "", cookie)
	wantCode(g.t, w, http.StatusOK)
	return steppedUpSessionCookie(g.t, w, "session_id", cookie)
}

const tokMintAll = `{"name":"x","scopes":["*:*"]}`

func TestTokenMintNeedsSteppedUpSessionOn2FAAccount(t *testing.T) {
	g := newTokMintRig(t)
	early, earlyJWT := g.login()
	owner, _ := g.login()
	wantCode(t, g.do(g.sessH, http.MethodPost, "/auth/tokens", tokMintAll, "", early), http.StatusOK)
	owner = g.enroll(owner)
	wantCode(t, g.do(g.sessH, http.MethodPost, "/auth/tokens", tokMintAll, "", early), http.StatusForbidden)
	wantCode(t, g.do(g.sessH, http.MethodGet, "/auth/tokens", "", "", early), http.StatusForbidden)
	wantCode(t, g.do(g.jwtH, http.MethodPost, "/auth/tokens", tokMintAll, earlyJWT, ""), http.StatusUnauthorized)
	wantCode(t, g.do(g.sessH, http.MethodPost, "/auth/tokens", tokMintAll, "", owner), http.StatusOK)
	wantCode(t, serveReq(g.sessH, http.MethodGet, "/auth/tokens", nil, withReqHeader("Cookie", "session_id="+early+"; session_id="+owner)), http.StatusOK)
}

func TestTokenRoutesRejectBearerJWTWithoutSession(t *testing.T) {
	g := newTokMintRig(t)
	cookie, jwt := g.login()

	w := g.do(g.sessH, http.MethodPost, "/auth/tokens", `{"name":"legit","scopes":["posts:read"]}`, "", cookie)
	wantCode(t, w, http.StatusOK)
	created := decodeJSON[struct{ ID string }](t, w)

	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodPost, "/auth/tokens", tokMintAll},
		{http.MethodGet, "/auth/tokens", ""},
		{http.MethodDelete, "/auth/tokens/" + created.ID, ""},
	} {
		resp := g.do(g.jwtH, tc.method, tc.path, tc.body, jwt, "")
		if resp.Code != http.StatusUnauthorized {
			t.Errorf("SECURITY: %s %s with Bearer JWT (2FA off) = %d %s, want 401", tc.method, tc.path, resp.Code, resp.Body.String())
		}
	}
	rows, err := g.tokens.db.Query(`SELECT id, revoked_at FROM auth_api_tokens`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	total := 0
	for rows.Next() {
		var id string
		var revoked any
		if err := rows.Scan(&id, &revoked); err != nil {
			t.Fatal(err)
		}
		total++
		if revoked != nil {
			t.Errorf("SECURITY: Bearer JWT revoked token %s", id)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if total != 1 {
		t.Errorf("SECURITY: Bearer JWT minted extra tokens; total rows = %d, want 1", total)
	}
}

func TestTokenMintRefusesWrappingTTL(t *testing.T) {
	g := newTokMintRig(t)
	cookie, _ := g.login()
	for _, ttl := range []string{"-1", "-36028797018963968", "18446744074", "9223372036854775807"} {
		wantCode(t, g.do(g.sessH, http.MethodPost, "/auth/tokens", `{"name":"x","ttl_seconds":`+ttl+`}`, "", cookie), http.StatusBadRequest)
	}
	w := g.do(g.sessH, http.MethodPost, "/auth/tokens", fmt.Sprintf(`{"name":"x","ttl_seconds":%d}`, maxTokenTTLSeconds), "", cookie)
	wantCode(t, w, http.StatusOK)
	if exp := decodeJSON[struct{ ExpiresAt *time.Time }](t, w).ExpiresAt; exp == nil || time.Until(*exp) < 200*365*24*time.Hour {
		t.Errorf("max ttl expires at %v, want ~292 years out", exp)
	}
}

func tokAssertUnreadableTimestampFailsClosed(t *testing.T, expr string) {
	t.Helper()
	db, ts, _ := newTokenTestDB(t)
	pt, rec := tokMustIssue(t, ts, TokenSpec{Name: "n", OwnerKind: OwnerKindUser, OwnerID: "alice"})
	tokMustExecSQL(t, db, "UPDATE auth_api_tokens SET revoked_at = "+expr+", expires_at = "+expr+" WHERE id = $1", rec.ID)
	got, err := ts.FindByHash(context.Background(), sha256hex(pt))
	pkMust(t, err)
	if got.RevokedAt == nil || got.ExpiresAt == nil || got.ExpiresAt.After(time.Now()) {
		t.Errorf("SECURITY: %s read as live: revoked=%v expires=%v", expr, got.RevokedAt, got.ExpiresAt)
	}
	if p := tokProbeMW(TokenMiddleware(tokSingleUser("alice"), nil, ts), bearerRequest(http.MethodGet, "/x", pt, "")); p.user != nil {
		t.Errorf("SECURITY: token with revoked_at = %s authenticated", expr)
	}
}

func TestTokenUnreadableRevokedAtFailsClosed(t *testing.T) {
	for _, expr := range []string{"unixepoch()", "julianday('now')", "'2026-11-01T10:00:00.123+0000'", "CURRENT_TIMESTAMP"} {
		tokAssertUnreadableTimestampFailsClosed(t, expr)
	}
	_, ts, _ := newTokenTestDB(t)
	pt, _ := tokMustIssue(t, ts, TokenSpec{Name: "n", OwnerKind: OwnerKindUser, OwnerID: "alice"})
	if got, _ := ts.FindByHash(context.Background(), sha256hex(pt)); got.RevokedAt != nil || got.ExpiresAt != nil {
		t.Errorf("NULL timestamps read as set: %+v", got)
	}
}

func TestTokenDisplayPrefixKeepsRandomChars(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	for _, brand := range []string{"", "gfsk_", "acmecorpprod_", "abcdefghijklmno_"} {
		_, a := tokMustIssue(t, ts, TokenSpec{Name: "a", OwnerKind: OwnerKindUser, OwnerID: "u", Prefix: brand})
		_, b := tokMustIssue(t, ts, TokenSpec{Name: "b", OwnerKind: OwnerKindUser, OwnerID: "u", Prefix: brand})
		want := brand
		if want == "" {
			want = TokenPrefix
		}
		if !strings.HasPrefix(a.Prefix, want) || len(a.Prefix) != len(want)+tokenDisplayRandLen || a.Prefix == b.Prefix {
			t.Errorf("brand %q: prefixes a=%q b=%q", brand, a.Prefix, b.Prefix)
		}
	}
	if got := tokenDisplayPrefix("no-underscore-here-at-all"); got != "no-underscor" {
		t.Errorf("unbranded input: %q", got)
	}
}

func TestAuthReservesItsBasePathFromEmbeds(t *testing.T) {
	mgr := New(AuthConfig{JWTSecret: "x", DevMode: true, BasePath: "/account"})
	var er interface{ ReservedEmbedPrefixes() []string } = mgr
	p := NewTokensPlugin(nil).WithPrefix("acme_")
	pkMust(t, p.Init(mgr))
	for _, got := range [][]string{er.ReservedEmbedPrefixes(), p.ReservedEmbedPrefixes()} {
		if len(got) != 1 || got[0] != "/account" {
			t.Errorf("ReservedEmbedPrefixes = %v, want [/account]", got)
		}
	}
}

func TestTokenTextRejectedBeforeStore(t *testing.T) {
	db, store, _ := newTokenTestDB(t)
	ctx := context.Background()
	for _, invalid := range []string{"a\x00b", "other\xff", "short\xe2\x82", strings.Repeat("x", 257)} {
		_, _, err := IssueToken(ctx, store, TokenSpec{Name: invalid, OwnerKind: OwnerKindUser, OwnerID: "alice"})
		pkWantErrIs(t, err, ErrInvalidTokenSpec)
	}
	for _, invalid := range []string{"owner\x00", "owner\xfe"} {
		_, _, err := IssueToken(ctx, store, TokenSpec{Name: "valid", OwnerKind: OwnerKindUser, OwnerID: invalid})
		pkWantErrIs(t, err, ErrInvalidTokenSpec)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM auth_api_tokens`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("invalid token text wrote %d rows: %v", count, err)
	}
	for _, name := range []string{strings.Repeat("x", 256), strings.Repeat("é", 128)} {
		tokMustIssue(t, store, TokenSpec{Name: name, OwnerKind: OwnerKindUser, OwnerID: "alice"})
	}
}

func TestTokenNameRefusalNamesField(t *testing.T) {
	rig := newTokMintRig(t)
	cookie, _ := rig.login()
	for _, name := range []string{"a\x00b", strings.Repeat("z", 257)} {
		body, _ := json.Marshal(map[string]string{"name": name})
		w := rig.do(rig.sessH, http.MethodPost, "/auth/tokens", string(body), "", cookie)
		if w.Code != http.StatusBadRequest || decodeJSON[struct{ Fields map[string]string }](t, w).Fields["name"] == "" {
			t.Errorf("got %d %s", w.Code, w.Body)
		}
	}
	var count int
	if err := rig.tokens.db.QueryRow(`SELECT COUNT(*) FROM auth_api_tokens`).Scan(&count); err != nil || count != 0 {
		t.Errorf("invalid names wrote %d tokens: %v", count, err)
	}
}

// ─── scope error envelope & read-surface parity ─────────────────────────────

func TestScopeErrorFlatEnvelope(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	check := func(t *testing.T, h http.Handler, method, path, scope string) {
		t.Helper()
		rec := serveReq(h, method, path, nil, withCtx(func(ctx context.Context) context.Context {
			return context.WithValue(ctx, tokenScopesKey{}, []string{scope})
		}))
		wantCode(t, rec, http.StatusForbidden)
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Fatalf("Content-Type = %q, want application/json", ct)
		}
		env := decodeJSON[struct {
			Error   any
			Success *bool
			Code    int
		}](t, rec)
		if msg, ok := env.Error.(string); !ok || msg == "" || env.Success == nil || *env.Success || env.Code != http.StatusForbidden {
			t.Fatalf("flat envelope invalid: %+v", env)
		}
	}
	t.Run("RequireAPIScopes", func(t *testing.T) { check(t, RequireAPIScopes("/api")(ok), "POST", "/api/customers", "invoices:read") })
	t.Run("RequireScope", func(t *testing.T) { check(t, RequireScope("posts:read")(ok), "GET", "/anything", "other:read") })
}

type tokScopeSurface struct {
	name string
	read func() ([]string, error)
}

func tokReadSurfaces(ctx context.Context, ts *SQLAPITokenStore, pt, ownerID string) []tokScopeSurface {
	return []tokScopeSurface{
		{"FindByHash", func() ([]string, error) {
			tok, err := ts.FindByHash(ctx, sha256hex(pt))
			if err != nil || tok == nil {
				return nil, fmt.Errorf("FindByHash: %v %v", tok, err)
			}
			return tok.Scopes, nil
		}},
		{"List", func() ([]string, error) {
			toks, err := ts.List(ctx, "user", ownerID)
			if err != nil || len(toks) != 1 {
				return nil, fmt.Errorf("List: %d toks, err %v", len(toks), err)
			}
			return toks[0].Scopes, nil
		}},
		{"ListAll", func() ([]string, error) {
			toks, err := ts.ListAll(ctx)
			if err != nil || len(toks) != 1 {
				return nil, fmt.Errorf("ListAll: %d toks, err %v", len(toks), err)
			}
			return toks[0].Scopes, nil
		}},
	}
}

func tokAssertScopesOnAllSurfaces(t *testing.T, ts *SQLAPITokenStore, pt, ownerID string, want []string) {
	t.Helper()
	wantJoined := strings.Join(want, "\x00")
	for _, s := range tokReadSurfaces(context.Background(), ts, pt, ownerID) {
		got, err := s.read()
		pkMust(t, err)
		if strings.Join(got, "\x00") != wantJoined {
			t.Errorf("SECURITY: [token-scope-envelope] %s returned %q, want %q", s.name, got, want)
		}
	}
}

func TestScopesRoundTripEveryReadSurface(t *testing.T) {
	for _, shape := range []struct {
		name   string
		scopes []string
	}{
		{"nil scopes", nil}, {"empty scopes", []string{}},
		{"single scope", []string{"customers:read"}}, {"multiple scopes", []string{"customers:*", "invoices:read"}},
	} {
		t.Run(shape.name, func(t *testing.T) {
			_, ts, _ := newTokenTestDB(t)
			pt, _ := tokMustIssue(t, ts, TokenSpec{Name: "t-" + shape.name, OwnerKind: "user", OwnerID: "u1", Scopes: shape.scopes})
			tokAssertScopesOnAllSurfaces(t, ts, pt, "u1", shape.scopes)
		})
	}
}

func TestTouchRevokeKeepScopeEnvelope(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	ctx, want := context.Background(), []string{"customers:read", "invoices:write"}
	pt, rec := tokMustIssue(t, ts, TokenSpec{Name: "t", OwnerKind: "user", OwnerID: "u1", Scopes: want})
	pkMust(t, ts.TouchLastUsed(ctx, rec.ID, time.Now().UTC()))
	pkMust(t, ts.Revoke(ctx, rec.ID, "user", "u1"))
	if tok, err := ts.FindByHash(ctx, sha256hex(pt)); err != nil || tok == nil || tok.RevokedAt == nil || strings.Join(tok.Scopes, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("after touch+revoke: tok=%+v err=%v", tok, err)
	}
}

func TestCorruptScopesColumnNoPanicEverySurface(t *testing.T) {
	db, ts, _ := newTokenTestDB(t)
	pt, rec := tokMustIssue(t, ts, TokenSpec{Name: "t", OwnerKind: "user", OwnerID: "u1", Scopes: []string{"a:read"}})
	tokMustExecSQL(t, db, `UPDATE auth_api_tokens SET scopes = 'not-json{' WHERE id = $1`, rec.ID)
	tokAssertScopesOnAllSurfaces(t, ts, pt, "u1", nil)
}

// ─── shared API token test fixtures ─────────────────────────────────────────

func newTokenTestDB(t *testing.T) (*sql.DB, *SQLAPITokenStore, *SQLServiceAccountStore) {
	t.Helper()
	db := sqltest.OpenMemory(t)
	ts, err := NewSQLAPITokenStore(db)
	pkMust(t, err)
	ss, err := NewSQLServiceAccountStore(db)
	pkMust(t, err)
	return db, ts, ss
}

type staticUserStore struct{ byID map[string]User }

func (s *staticUserStore) FindByEmail(context.Context, string) (User, string, error) {
	return nil, "", ErrUserNotFound
}
func (s *staticUserStore) FindByID(_ context.Context, id string) (User, error) {
	if u, ok := s.byID[id]; ok {
		return u, nil
	}
	return nil, ErrUserNotFound
}
func (s *staticUserStore) CreateUser(context.Context, string, string, []string) (User, error) {
	return nil, ErrEmailTaken
}
func (s *staticUserStore) UpdateRoles(context.Context, string, []string) error { return nil }

func tokSingleUser(id string) *staticUserStore {
	return &staticUserStore{byID: map[string]User{id: &BasicUser{ID: id, Email: id + "@example.com", Roles: []string{"user"}}}}
}

func bearerRequest(method, target, plaintext, body string) *http.Request {
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
	} else {
		r = httptest.NewRequest(method, target, nil)
	}
	r.Header.Set("Authorization", "Bearer "+plaintext)
	return r
}

func bearerRequestWithJSON(method, target, body string) *http.Request {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	return r
}

func tokMustIssue(t *testing.T, ts APITokenStore, spec TokenSpec) (string, APIToken) {
	t.Helper()
	pt, rec, err := IssueToken(context.Background(), ts, spec)
	pkMust(t, err)
	return pt, rec
}

func tokPluginRig(t *testing.T, ts APITokenStore) *TokensPlugin {
	t.Helper()
	p := NewTokensPlugin(ts)
	pkMust(t, p.Init(newAuthRig(t, rigUserStore(nil)).mgr))
	return p
}

func tokServeCtx(h http.Handler, method, target, body string, ctxFn func(context.Context) context.Context) *httptest.ResponseRecorder {
	var opts []reqOption
	if body != "" {
		opts = append(opts, withContentType("application/json"))
	}
	if ctxFn != nil {
		opts = append(opts, withCtx(ctxFn))
	}
	return serveReq(h, method, target, strings.NewReader(body), opts...)
}

func withTestSession(t *testing.T, mgr *AuthManager, req *http.Request, user User) *http.Request {
	t.Helper()
	sess, err := mgr.SessionStore().Create(context.Background(), user.GetID(), time.Hour)
	if err != nil {
		t.Fatalf("create test session: %v", err)
	}
	req.AddCookie(&http.Cookie{Name: mgr.Config().SessionCookie, Value: sess.Token})
	return req.WithContext(handler.SetUser(req.Context(), user))
}

func tokServeSession(t *testing.T, p *TokensPlugin, h http.Handler, method, target, body string, u User) *httptest.ResponseRecorder {
	t.Helper()
	req := withTestSession(t, p.mgr, bearerRequestWithJSON(method, target, body), u)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func tokServeUser(h http.Handler, method, target, body string, u User) *httptest.ResponseRecorder {
	return tokServeCtx(h, method, target, body, func(ctx context.Context) context.Context { return handler.SetUser(ctx, u) })
}

func tokServeDelete(t *testing.T, p *TokensPlugin, id string, u User) *httptest.ResponseRecorder {
	t.Helper()
	req := withTestSession(t, p.mgr, httptest.NewRequest(http.MethodDelete, "/auth/tokens/"+id, nil), u)
	req.SetPathValue("id", id)
	rec := httptest.NewRecorder()
	p.revokeTokenHandler().ServeHTTP(rec, req)
	return rec
}

type tokProbe struct {
	user           User
	scopes         []string
	scopesOK, idOK bool
	id             string
}

func tokProbeMW(mw func(http.Handler) http.Handler, req *http.Request) tokProbe {
	var p tokProbe
	mw(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		p.user = GetCurrentUser(r.Context())
		p.scopes, p.scopesOK = TokenScopes(r.Context())
		p.id, p.idOK = TokenID(r.Context())
	})).ServeHTTP(httptest.NewRecorder(), req)
	return p
}

func tokServeScopes(h http.Handler, method, path string, scopes []string) int {
	var opts []reqOption
	if scopes != nil {
		opts = append(opts, withCtx(func(ctx context.Context) context.Context { return context.WithValue(ctx, tokenScopesKey{}, scopes) }))
	}
	return serveReq(h, method, path, nil, opts...).Code
}

func driveAPIScopes(t *testing.T, prefix, method, path string, scopes []string) int {
	t.Helper()
	h := RequireAPIScopes(prefix)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	return tokServeScopes(h, method, path, scopes)
}

func tokWaitLastUsed(t *testing.T, db *sql.DB, id string) *time.Time {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		var raw any
		pkMust(t, db.QueryRow("SELECT last_used_at FROM auth_api_tokens WHERE id = $1", id).Scan(&raw))
		if p := timePtrFromRaw(raw); p != nil {
			return p
		}
	}
	t.Fatal("last_used_at never set within timeout")
	return nil
}

func tokMustExecSQL(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	_, err := db.ExecContext(context.Background(), q, args...)
	pkMust(t, err)
}

// ─── IssueToken & SQL stores ────────────────────────────────────────────────

func TestIssueToken_ValidatesSpec(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	big := make([]string, 33)
	for i := range big {
		big[i] = "posts:read"
	}
	for _, tc := range []struct {
		name string
		spec TokenSpec
		want string
	}{
		{"empty name", TokenSpec{OwnerKind: "user", OwnerID: "u1"}, "name"},
		{"bad owner kind", TokenSpec{Name: "n", OwnerKind: "alien", OwnerID: "u1"}, "owner_kind"},
		{"empty owner id", TokenSpec{Name: "n", OwnerKind: "user"}, "owner_id"},
		{"bad scope format", TokenSpec{Name: "n", OwnerKind: "user", OwnerID: "u1", Scopes: []string{"nope"}}, "scope"},
		{"too many scopes", TokenSpec{Name: "n", OwnerKind: "user", OwnerID: "u1", Scopes: big}, "scopes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := IssueToken(context.Background(), ts, tc.spec)
			pkWantErrSub(t, err, tc.want)
		})
	}
}

func TestIssueToken_WildcardScopesIssuable(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	for _, scopes := range [][]string{{"*:*"}, {"*:read"}, {"posts:*"}} {
		if pt, _ := tokMustIssue(t, ts, TokenSpec{Name: "n", OwnerKind: "user", OwnerID: "u1", Scopes: scopes}); pt == "" {
			t.Fatalf("IssueToken(scopes=%v) returned empty plaintext", scopes)
		}
	}
}

func TestIssueToken_PlaintextFormat(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	pt, rec := tokMustIssue(t, ts, TokenSpec{Name: "ci", OwnerKind: "user", OwnerID: "u1", Scopes: []string{"posts:read"}})
	if !strings.HasPrefix(pt, TokenPrefix) || len(pt) != 45 || len(rec.Prefix) != tokenPrefixLen || rec.Prefix != pt[:tokenPrefixLen] {
		t.Fatalf("plaintext=%q (len=%d) prefix=%q", pt, len(pt), rec.Prefix)
	}
}

func TestSQLAPIToken_FindByHash(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	ctx := context.Background()
	pt, rec := tokMustIssue(t, ts, TokenSpec{Name: "t", OwnerKind: "user", OwnerID: "u1", Scopes: []string{"a:b"}})
	if got, err := ts.FindByHash(ctx, sha256hex(pt)); err != nil || got == nil || got.ID != rec.ID || got.Name != rec.Name || len(got.Scopes) != 1 || got.Scopes[0] != "a:b" {
		t.Fatalf("FindByHash = %+v, %v", got, err)
	}
	if other, err := ts.FindByHash(ctx, sha256hex("gfsk_nope_no_real_token_here")); err != nil || other != nil {
		t.Errorf("unknown hash = %v, %v; want nil,nil", other, err)
	}
}

func TestSQLServiceAccount_CreateGet(t *testing.T) {
	_, _, ss := newTokenTestDB(t)
	ctx, sa := context.Background(), NewServiceAccount("deploy-bot", []string{"admin", "deploy"})
	pkMust(t, ss.Create(ctx, sa))
	if got, err := ss.Get(ctx, sa.ID); err != nil || got == nil || got.Name != "deploy-bot" || len(got.Roles) != 2 {
		t.Fatalf("Get = %+v, %v", got, err)
	}
	_, err := ss.Get(ctx, "missing")
	pkMust(t, err)
}

func TestRevoke_IdempotentAndOwnerScoped(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	ctx := context.Background()
	_, rec := tokMustIssue(t, ts, TokenSpec{Name: "t", OwnerKind: "user", OwnerID: "alice"})
	pkMust(t, ts.Revoke(ctx, rec.ID, "user", "alice"))
	pkMust(t, ts.Revoke(ctx, rec.ID, "user", "alice"))
	pkWantErrIs(t, ts.Revoke(ctx, rec.ID, "user", "bob"), ErrTokenNotFound)
}

// ─── middleware, identity, branding & management ────────────────────────────

func TestTokenMiddleware_AuthUser(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	pt, _ := tokMustIssue(t, ts, TokenSpec{Name: "t", OwnerKind: "user", OwnerID: "alice", Scopes: []string{"posts:read"}})
	if p := tokProbeMW(TokenMiddleware(tokSingleUser("alice"), nil, ts), bearerRequest("GET", "/x", pt, "")); p.user == nil || p.user.GetID() != "alice" || !p.scopesOK || len(p.scopes) != 1 || p.scopes[0] != "posts:read" {
		t.Fatalf("probe = %+v", p)
	}
}

func TestTokenMiddleware_AuthServiceAccount(t *testing.T) {
	_, ts, ss := newTokenTestDB(t)
	sa := NewServiceAccount("ci-runner", []string{"deploy", "reader"})
	pkMust(t, ss.Create(context.Background(), sa))
	pt, _ := tokMustIssue(t, ts, TokenSpec{Name: "ci", OwnerKind: "service", OwnerID: sa.ID, Scopes: []string{"deploys:run"}})
	if p := tokProbeMW(TokenMiddleware(nil, ss, ts), bearerRequest("POST", "/deploys", pt, "")); p.user == nil || p.user.GetID() != sa.ID || len(p.user.GetRoles()) != 2 || p.user.GetRoles()[0] != "deploy" || p.user.GetEmail() != "" {
		t.Fatalf("service principal = %+v", p.user)
	}
}

func TestTokenMiddleware_ExposesTokenID(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	pt, issued := tokMustIssue(t, ts, TokenSpec{Name: "meter-me", OwnerKind: "user", OwnerID: "alice"})
	if p := tokProbeMW(TokenMiddleware(tokSingleUser("alice"), nil, ts), bearerRequest("GET", "/x", pt, "")); !p.idOK || p.id != issued.ID {
		t.Fatalf("TokenID(ctx) = (%q, %v), want (%q, true)", p.id, p.idOK, issued.ID)
	}
	if id, ok := TokenID(context.Background()); ok || id != "" {
		t.Fatalf("TokenID on non-token ctx = (%q, %v), want empty", id, ok)
	}
}

func tokFindByID(t *testing.T, toks []APIToken, id string) APIToken {
	t.Helper()
	for _, tok := range toks {
		if tok.ID == id {
			return tok
		}
	}
	t.Fatalf("token %s missing from %+v", id, toks)
	return APIToken{}
}

func TestSQLAPITokenStore_AdminListAndRevoke(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	ctx := context.Background()
	_, ta := tokMustIssue(t, ts, TokenSpec{Name: "a", OwnerKind: "user", OwnerID: "alice"})
	_, tb := tokMustIssue(t, ts, TokenSpec{Name: "b", OwnerKind: "user", OwnerID: "bob"})

	all, err := ts.ListAll(ctx)
	if err != nil || len(all) != 2 {
		t.Fatalf("ListAll = %d, %v", len(all), err)
	}
	if a, b := tokFindByID(t, all, ta.ID), tokFindByID(t, all, tb.ID); a.Prefix == "" || b.Prefix == "" || a.OwnerID != "alice" || b.OwnerID != "bob" {
		t.Fatalf("ListAll tokens: %+v %+v", a, b)
	}
	pkMust(t, ts.RevokeAny(ctx, tb.ID))
	all, err = ts.ListAll(ctx)
	pkMust(t, err)
	if tokFindByID(t, all, tb.ID).RevokedAt == nil || tokFindByID(t, all, ta.ID).RevokedAt != nil {
		t.Fatalf("unexpected RevokedAt state: %+v", all)
	}
	pkMust(t, ts.RevokeAny(ctx, tb.ID))
	pkWantErrIs(t, ts.RevokeAny(ctx, "no-such-id"), ErrTokenNotFound)
}

func TestTokenPrefixBranding(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	users := tokSingleUser("alice")
	pt, rec := tokMustIssue(t, ts, TokenSpec{Name: "branded", OwnerKind: "user", OwnerID: "alice", Prefix: "btk_"})
	if !strings.HasPrefix(pt, "btk_") || !strings.HasPrefix(rec.Prefix, "btk_") {
		t.Fatalf("branded prefix: pt=%q display=%q", pt, rec.Prefix)
	}
	t.Run("branded middleware authenticates", func(t *testing.T) {
		if p := tokProbeMW(TokenMiddleware(users, nil, ts, WithTokenPrefix("btk_")), bearerRequest("GET", "/x", pt, "")); p.user == nil || p.user.GetID() != "alice" {
			t.Fatalf("branded auth got %+v", p.user)
		}
	})
	t.Run("default middleware passes branded token through untouched", func(t *testing.T) {
		req := bearerRequest("GET", "/x", pt, "")
		if p := tokProbeMW(TokenMiddleware(users, nil, ts), req.WithContext(handler.SetUser(req.Context(), &BasicUser{ID: "outer"}))); p.user == nil || p.user.GetID() != "outer" {
			t.Fatalf("non-matching prefix must preserve outer ctx, got %+v", p.user)
		}
	})
	t.Run("invalid prefixes rejected", func(t *testing.T) {
		for _, bad := range []string{"NoCaps_", "nounderscore"} {
			_, _, err := IssueToken(context.Background(), ts, TokenSpec{Name: "bad", OwnerKind: "user", OwnerID: "a", Prefix: bad})
			pkWantErr(t, err, "prefix "+bad+" accepted")
		}
	})
}

func TestTokensPlugin_RejectsTokenAuthCaller(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	plugin := tokPluginRig(t, ts)
	tokCtx := func(ctx context.Context) context.Context {
		return WithTokenScopes(handler.SetUser(ctx, &BasicUser{ID: "alice", Roles: []string{"user"}}), []string{"posts:read"})
	}
	wantCode(t, tokServeCtx(plugin.createTokenHandler(), "POST", "/auth/tokens", `{"name":"pwn","scopes":["*:*"]}`, tokCtx), http.StatusUnauthorized)
	wantCode(t, tokServeCtx(plugin.listTokensHandler(), "GET", "/auth/tokens", "", tokCtx), http.StatusUnauthorized)
	wantCode(t, tokServeCtx(plugin.revokeTokenHandler(), "DELETE", "/auth/tokens/some-id", "", tokCtx), http.StatusUnauthorized)
	if list, err := ts.List(context.Background(), OwnerKindUser, "alice"); err != nil || len(list) != 0 {
		t.Fatalf("token-auth caller minted %d tokens (err=%v)", len(list), err)
	}
}

func TestTokensPlugin_CreateListRevoke(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	plugin, alice := tokPluginRig(t, ts), &BasicUser{ID: "alice", Email: "alice@example.com", Roles: []string{"user"}}
	createRec := tokServeSession(t, plugin, plugin.createTokenHandler(), "POST", "/auth/tokens", `{"name":"ci","scopes":["posts:read"],"ttl_seconds":3600,"owner_kind":"service","owner_id":"evil"}`, alice)
	wantCode(t, createRec, http.StatusOK)
	created := decodeJSON[struct {
		Token, ID, Prefix string
		ExpiresAt         *time.Time
	}](t, createRec)
	if !strings.HasPrefix(created.Token, TokenPrefix) || created.ExpiresAt == nil {
		t.Fatalf("created = %+v", created)
	}
	listRec := tokServeSession(t, plugin, plugin.listTokensHandler(), "GET", "/auth/tokens", "", alice)
	wantCode(t, listRec, http.StatusOK)
	if strings.Contains(listRec.Body.String(), created.Token) || !strings.Contains(listRec.Body.String(), created.Prefix) {
		t.Fatalf("list body = %s", listRec.Body)
	}
	mw := TokenMiddleware(tokSingleUser("alice"), nil, ts)
	if p := tokProbeMW(mw, bearerRequest("GET", "/x", created.Token, "")); p.user == nil || p.user.GetID() != "alice" {
		t.Fatalf("before revoke: got %+v", p.user)
	}
	wantCode(t, tokServeDelete(t, plugin, created.ID, alice), http.StatusNoContent)
	if p := tokProbeMW(mw, bearerRequest("GET", "/x", created.Token, "")); p.user != nil {
		t.Fatalf("after revoke: got %+v, want nil", p.user)
	}
}

type tokCountingTouchStore struct {
	APITokenStore
	count *atomic.Int32
}

func (c *tokCountingTouchStore) TouchLastUsed(ctx context.Context, id string, at time.Time) error {
	c.count.Add(1)
	return c.APITokenStore.TouchLastUsed(ctx, id, at)
}

func TestTokenMiddleware_LastUsedThrottle(t *testing.T) {
	db, ts, _ := newTokenTestDB(t)
	pt, rec := tokMustIssue(t, ts, TokenSpec{Name: "t", OwnerKind: "user", OwnerID: "u"})
	var writeCount atomic.Int32
	mw := TokenMiddleware(tokSingleUser("u"), nil, &tokCountingTouchStore{APITokenStore: ts, count: &writeCount})
	tokProbeMW(mw, bearerRequest("GET", "/x", pt, ""))
	tokProbeMW(mw, bearerRequest("GET", "/x", pt, ""))
	first := tokWaitLastUsed(t, db, rec.ID)
	time.Sleep(50 * time.Millisecond)
	if c := writeCount.Load(); c != 1 {
		t.Errorf("TouchLastUsed calls = %d, want 1", c)
	}
	var raw any
	pkMust(t, db.QueryRow("SELECT last_used_at FROM auth_api_tokens WHERE id = $1", rec.ID).Scan(&raw))
	if p := timePtrFromRaw(raw); p == nil || !p.Equal(*first) {
		t.Errorf("last_used_at drifted: first=%v now=%v", first, p)
	}
}

// ─── scope matching, API scopes, CRUD mounts & export ───────────────────────

func TestScopeMatches(t *testing.T) {
	for _, c := range []struct {
		held []string
		want string
		ok   bool
	}{
		{[]string{"posts:read"}, "posts:read", true}, {[]string{"posts:read"}, "posts:write", false},
		{[]string{"posts:*"}, "posts:read", true}, {[]string{"posts:*"}, "users:read", false},
		{[]string{"*:*"}, "anything:here", true}, {[]string{"*:*"}, "posts:read", true},
		{nil, "posts:read", false}, {[]string{}, "posts:read", false},
		{[]string{"posts:read", "users:*"}, "users:delete", true},
	} {
		if scopeMatches(c.held, c.want) != c.ok || ScopeMatch(c.held, c.want) != c.ok {
			t.Errorf("scope match(%v, %q) != %v", c.held, c.want, c.ok)
		}
	}
}

func TestRequireScope_TokenAllowedDenied(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	allowed, _ := tokMustIssue(t, ts, TokenSpec{Name: "t", OwnerKind: "user", OwnerID: "u", Scopes: []string{"posts:read"}})
	none, _ := tokMustIssue(t, ts, TokenSpec{Name: "t", OwnerKind: "user", OwnerID: "u"})
	okH := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	for _, tc := range []struct {
		pt, scope string
		want      int
	}{
		{allowed, "posts:read", http.StatusOK}, {allowed, "posts:write", http.StatusForbidden}, {none, "posts:read", http.StatusForbidden},
	} {
		rec := httptest.NewRecorder()
		TokenMiddleware(tokSingleUser("u"), nil, ts)(RequireScope(tc.scope)(okH)).ServeHTTP(rec, bearerRequest("GET", "/x", tc.pt, ""))
		wantCode(t, rec, tc.want)
	}
}

func TestRequireScope_SessionPasses(t *testing.T) {
	h := RequireScope("posts:read")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	wantCode(t, tokServeUser(h, "GET", "/x", "", &BasicUser{ID: "u"}), http.StatusOK)
}

func TestAPIScopes_DerivedFromRoute(t *testing.T) {
	for _, c := range []struct {
		method, path string
		scopes       []string
		want         int
	}{
		{"GET", "/api/customers", []string{"customers:read"}, 200}, {"GET", "/api/customers/42", []string{"customers:*"}, 200},
		{"GET", "/api/customers/_events", []string{"customers:read"}, 200}, {"POST", "/api/customers", []string{"customers:read"}, 403},
		{"POST", "/api/customers", []string{"customers:write"}, 200}, {"PATCH", "/api/customers/_batch", []string{"customers:write"}, 200},
		{"DELETE", "/api/customers/42", []string{"*:*"}, 200}, {"GET", "/api/invoices", []string{"customers:*"}, 403},
		{"POST", "/api/invoices", []string{}, 403},
	} {
		if got := driveAPIScopes(t, "/api", c.method, c.path, c.scopes); got != c.want {
			t.Errorf("%s %s scopes=%v = %d, want %d", c.method, c.path, c.scopes, got, c.want)
		}
	}
}

func TestAPIScopes_SessionAndOffPrefixPass(t *testing.T) {
	for _, c := range []struct {
		method, path string
		scopes       []string
	}{
		{"DELETE", "/api/customers/42", nil}, {"GET", "/login", []string{}}, {"GET", "/apiary/things", []string{}},
	} {
		if got := driveAPIScopes(t, "/api", c.method, c.path, c.scopes); got != http.StatusOK {
			t.Errorf("%s %s = %d, want 200", c.method, c.path, got)
		}
	}
}

func tokCRUDRouter(mounts [][2]string) *router.Router {
	r := router.New()
	r.Use(RequireAPIScopes("/api"), func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	})
	for _, m := range mounts {
		ent := entity.Define(m[0], entity.EntityConfig{Fields: []schema.Field{{Name: "name", Type: schema.String}}})
		crud.RegisterCrudRoutes(r, crud.NewCrudHandler(ent, nil), m[1])
	}
	return r
}

func TestCRUDSubroutesScopeToTheirTable(t *testing.T) {
	r := tokCRUDRouter([][2]string{{"v1", "/api/v1"}, {"v3", "/api/v2/v3"}, {"posts", "/api/v2/posts"}})
	for _, tc := range []struct {
		method, path string
		scopes       []string
		want         int
	}{
		{"POST", "/api/v1/_batch", []string{"v1:write"}, 204}, {"POST", "/api/v1/_batch", []string{"_batch:write"}, 403},
		{"DELETE", "/api/v1/_batch", []string{"v1:write"}, 204}, {"GET", "/api/v1/_events", []string{"v1:read"}, 204},
		{"GET", "/api/v1/_events", []string{"_events:read"}, 403}, {"GET", "/api/v1/llm.md", []string{"v1:read"}, 204},
		{"GET", "/api/v1/llm.md", []string{"llm.md:read"}, 403}, {"POST", "/api/v2/v3/_batch", []string{"v3:write"}, 204},
		{"POST", "/api/v2/v3/_batch", []string{"_batch:write"}, 403}, {"GET", "/api/v2/v3/_events", []string{"v3:read"}, 204},
		{"POST", "/api/v2/posts/_batch", []string{"posts:write"}, 204}, {"GET", "/api/v2/posts/7", []string{"posts:read"}, 204},
		{"GET", "/api/v1/7", []string{"v1:read"}, 204},
	} {
		if got := tokServeScopes(r, tc.method, tc.path, tc.scopes); got != tc.want {
			t.Errorf("%s %s with %v = %d, want %d", tc.method, tc.path, tc.scopes, got, tc.want)
		}
	}
}

func TestCRUDMountScopesToEntityTable(t *testing.T) {
	r := tokCRUDRouter([][2]string{{"orders", "/api/orders/v1"}})
	for _, tc := range []struct {
		path, scope string
		want        int
	}{
		{"/api/orders/v1", "orders:read", 204}, {"/api/orders/v1", "v1:read", 403},
		{"/api/orders/v1/7", "orders:read", 204}, {"/api/orders/v1/_events", "v1:read", 403},
	} {
		if got := tokServeScopes(r, http.MethodGet, tc.path, []string{tc.scope}); got != tc.want {
			t.Errorf("GET %s with %s = %d, want %d", tc.path, tc.scope, got, tc.want)
		}
	}
}

func TestAPIScopes_VersionSegmentNeverSwallowsResource(t *testing.T) {
	versioned := []string{"/api/v1/posts", "/api/v1/posts/{id}", "/api/v2/posts", "/api/v1.2/posts"}
	v1Table := []string{"/api/v1", "/api/v1/{id}", "/api/v2"}
	for _, tc := range []struct {
		name         string
		routes       []string
		method, path string
		scopes       []string
		want         int
	}{
		{"v1 prefix maps to posts", versioned, "GET", "/api/v1/posts", []string{"posts:read"}, 200},
		{"v2 prefix maps to posts", versioned, "GET", "/api/v2/posts", []string{"posts:read"}, 200},
		{"versioned record maps to posts", versioned, "GET", "/api/v1/posts/7", []string{"posts:read"}, 200},
		{"minor version prefix", versioned, "GET", "/api/v1.2/posts", []string{"posts:read"}, 200},
		{"versioned write needs write", versioned, "POST", "/api/v1/posts", []string{"posts:read"}, 403},
		{"versioned path rejects wrong resource", versioned, "GET", "/api/v1/posts", []string{"orders:read"}, 403},
		{"table named v1 still gated", v1Table, "GET", "/api/v1", []string{"orders:read"}, 403},
		{"table named v1 allowed with scope", v1Table, "GET", "/api/v1", []string{"v1:read"}, 200},
		{"table named v2 write gated", v1Table, "POST", "/api/v2", []string{"v2:read"}, 403},
		{"v1 record id is not a resource", v1Table, "GET", "/api/v1/orders", []string{"orders:read"}, 403},
		{"v1 record needs v1 scope", v1Table, "GET", "/api/v1/orders", []string{"v1:read"}, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := router.New()
			r.Use(RequireAPIScopes("/api"))
			ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
			for _, p := range tc.routes {
				r.Get(p, ok)
				r.Post(p, ok)
			}
			if got := tokServeScopes(r, tc.method, tc.path, tc.scopes); got != tc.want {
				t.Errorf("%s %s with %v = %d, want %d", tc.method, tc.path, tc.scopes, got, tc.want)
			}
		})
	}
}

func TestAPIScopes_UnroutedNeedsEveryCandidate(t *testing.T) {
	for _, c := range []struct {
		path   string
		scopes []string
		want   int
	}{
		{"/api/v1/orders", []string{"orders:read"}, 403}, {"/api/v1/orders", []string{"v1:read"}, 403},
		{"/api/v1/orders", []string{"v1:read", "orders:read"}, 200},
		{"/api/v1", []string{"v1:read"}, 200}, {"/api/v1/", []string{"orders:read"}, 403},
	} {
		if got := driveAPIScopes(t, "/api", "GET", c.path, c.scopes); got != c.want {
			t.Errorf("GET %s with %v = %d, want %d", c.path, c.scopes, got, c.want)
		}
	}
}

func TestExportRestoreKeepsServiceAccountsTheirTokensName(t *testing.T) {
	ctx := context.Background()
	srcDB, srcTokens, srcAccounts := newTokenTestDB(t)
	sa := NewServiceAccount("ci-bot", []string{"deployer"})
	pkMust(t, srcAccounts.Create(ctx, sa))
	plaintext, _ := tokMustIssue(t, srcTokens, TokenSpec{Name: "ci", OwnerKind: OwnerKindService, OwnerID: sa.ID, Scopes: []string{"deploy:write"}})
	resolve := func(ts APITokenStore, ss ServiceAccountStore) (User, string) {
		tok, err := ts.FindByHash(ctx, sha256hex(plaintext))
		if err != nil || tok == nil {
			return nil, "token_missing"
		}
		return resolveTokenOwner(ctx, tok, nil, ss, nil)
	}
	if u, reason := resolve(srcTokens, srcAccounts); u == nil {
		t.Fatalf("before export: %s", reason)
	}
	dir := t.TempDir()
	pkMust(t, framework.NewApp(framework.WithDB(srcDB)).ExportData(ctx, dir))
	dstDB, dstTokens, dstAccounts := newTokenTestDB(t)
	pkMust(t, framework.NewApp(framework.WithDB(dstDB)).ImportData(ctx, dir))
	if tok, err := dstTokens.FindByHash(ctx, sha256hex(plaintext)); err != nil || tok == nil {
		t.Fatalf("service token not restored: %v", err)
	}
	if got, _ := dstAccounts.Get(ctx, sa.ID); got == nil {
		t.Errorf("service account %q missing from restored archive", sa.ID)
	}
	if u, reason := resolve(dstTokens, dstAccounts); u == nil {
		t.Errorf("restored service token does not authenticate: %s", reason)
	}
}

// fakeApple is the OIDC fake set up the way Apple answers: email_verified as
// the string "true", and client_secret signed as an ES256 JWT by the team key.
type fakeApple struct {
	*fakeIdP
	key *ecdsa.PrivateKey
	pem []byte
}

func newFakeApple(t *testing.T) *fakeApple {
	t.Helper()
	f := newFakeIdP(t)
	f.clientID, f.omitUserinfoEp = "com.example.web", true
	key := mustECKey(t)
	der := oauthVal(x509.MarshalPKCS8PrivateKey(key))(t)
	return &fakeApple{fakeIdP: f, key: key, pem: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})}
}

func (f *fakeApple) provider(t *testing.T) *AppleProvider {
	t.Helper()
	return oauthVal(NewAppleProvider(AppleConfig{
		ClientID: f.clientID, TeamID: "TEAM123456", KeyID: "KEY1234567",
		PrivateKey: f.pem, RedirectURL: "https://app.example.com/auth/oauth/apple/callback",
		Issuer: f.issuer, HTTPClient: newOIDCTestHTTPClient(t),
	}))(t)
}

func (f *fakeApple) appleClaims(email string) map[string]any {
	c := standardIDClaims(f.issuer, f.clientID)
	delete(c, "name")
	delete(c, "picture")
	c["sub"], c["email"], c["email_verified"] = "001234.abcdef.0987", email, "true"
	return c
}

func (f *fakeApple) checkClientSecret(t *testing.T) {
	t.Helper()
	f.tokenMu.Lock()
	form := f.tokenForm
	f.tokenMu.Unlock()
	if form.Get("client_id") != f.clientID {
		t.Fatalf("client_id = %q", form.Get("client_id"))
	}
	parts := strings.Split(form.Get("client_secret"), ".")
	if len(parts) != 3 {
		t.Fatalf("client_secret is not a JWT: %q", form.Get("client_secret"))
	}
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if len(sig) != 64 || !ecdsa.Verify(&f.key.PublicKey, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Fatal("client_secret not signed by team key")
	}
	var header map[string]string
	var claims map[string]any
	hb, _ := base64.RawURLEncoding.DecodeString(parts[0])
	cb, _ := base64.RawURLEncoding.DecodeString(parts[1])
	_ = json.Unmarshal(hb, &header)
	_ = json.Unmarshal(cb, &claims)
	if header["alg"] != "ES256" || header["kid"] != "KEY1234567" || claims["iss"] != "TEAM123456" || claims["sub"] != f.clientID || claims["aud"] != f.issuer {
		t.Fatalf("header=%v claims=%v", header, claims)
	}
	iat, _ := claims["iat"].(float64)
	exp, _ := claims["exp"].(float64)
	if exp <= iat || exp-iat > (6*30*24*time.Hour).Seconds() {
		t.Fatalf("iat=%v exp=%v", iat, exp)
	}
}

func startAppleFormPost(t *testing.T, h http.Handler, issuer string, extra url.Values) (state string, stateCookie *http.Cookie, target string) {
	t.Helper()
	start := serveReq(h, http.MethodGet, "/auth/oauth/apple", nil)
	loc, _ := url.Parse(start.Header().Get("Location"))
	state, stateCookie = loc.Query().Get("state"), findCookie(start, oauthStateCookie)
	if state == "" || stateCookie == nil || loc.Query().Get("response_mode") != "form_post" {
		t.Fatalf("start: %d %q", start.Code, start.Header().Get("Location"))
	}
	form := url.Values{"code": {"the-code"}, "state": {state}}
	for k, vs := range extra {
		form[k] = vs
	}
	hop := serveForm(h, "/auth/oauth/apple/callback", form, withReqHeader("Sec-Fetch-Site", "cross-site"), withOrigin(issuer))
	wantCode(t, hop, http.StatusOK)
	if findCookie(hop, "session_id") != nil {
		t.Fatal("POST itself must sign in nobody")
	}
	var ok bool
	if target, ok = strings.CutPrefix(hop.Header().Get("Refresh"), "0;url="); !ok || !strings.HasPrefix(target, "/auth/oauth/apple/callback?") {
		t.Fatalf("hop Refresh: %q", hop.Header().Get("Refresh"))
	}
	return state, stateCookie, target
}

func postAppleCrossSite(h http.Handler, issuer, path string) *httptest.ResponseRecorder {
	return serveForm(h, path, url.Values{"code": {"c"}, "state": {"s"}}, withOrigin(issuer), withReqHeader("Sec-Fetch-Site", "cross-site"))
}

func TestApple_AuthURLAsksForFormPost(t *testing.T) {
	f := newFakeApple(t)
	q := oauthVal(url.Parse(f.provider(t).AuthURLWithChallenge("st", "ch")))(t).Query()
	if q.Get("response_mode") != "form_post" || q.Get("scope") != "openid email" ||
		q.Get("client_id") != f.clientID || q.Get("state") != "st" || q.Get("code_challenge") != "ch" {
		t.Fatalf("auth URL query: %v", q)
	}
}

func TestApple_ExchangeSignsClientSecretAndReadsStringVerified(t *testing.T) {
	f := newFakeApple(t)
	f.claims = f.appleClaims("kim@privaterelay.appleid.com")
	p := f.provider(t)
	tok := oauthVal(p.ExchangeCodeWithVerifier(ctxBg(), "the-code", "the-verifier"))(t)
	f.checkClientSecret(t)
	if info := oauthVal(p.FetchUserInfo(ctxBg(), tok.AccessToken))(t); info.Provider != "apple" || info.ID != "001234.abcdef.0987" || info.Email != "kim@privaterelay.appleid.com" || !info.EmailVerified {
		t.Fatalf("info: %+v", info)
	}
}

func TestApple_ConfigRefusals(t *testing.T) {
	f := newFakeApple(t)
	encodePEM := func(der []byte) []byte { return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}) }
	rsaDER, _ := x509.MarshalPKCS8PrivateKey(mustRSAKey(t, 2048))
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	p384DER, _ := x509.MarshalPKCS8PrivateKey(p384)
	good := AppleConfig{ClientID: "c", TeamID: "t", KeyID: "k", PrivateKey: f.pem, RedirectURL: "https://x/cb"}
	for name, mut := range map[string]func(*AppleConfig){
		"no client":   func(c *AppleConfig) { c.ClientID = "" },
		"no team":     func(c *AppleConfig) { c.TeamID = "" },
		"no key id":   func(c *AppleConfig) { c.KeyID = "" },
		"no redirect": func(c *AppleConfig) { c.RedirectURL = "" },
		"not pem":     func(c *AppleConfig) { c.PrivateKey = []byte("hello") },
		"rsa key":     func(c *AppleConfig) { c.PrivateKey = encodePEM(rsaDER) },
		"p-384 key":   func(c *AppleConfig) { c.PrivateKey = encodePEM(p384DER) },
	} {
		c := good
		mut(&c)
		if _, err := NewAppleProvider(c); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	_ = oauthVal(NewAppleProvider(good))(t)
	junk := good
	junk.PrivateKey = encodePEM([]byte("not pkcs8"))
	if _, err := NewAppleProvider(junk); err == nil || !strings.Contains(err.Error(), "PKCS #8") {
		t.Fatalf("non-PKCS8 PEM: %v", err)
	}
}

func TestApple_FormPostCallbackSignsIn(t *testing.T) {
	f := newFakeApple(t)
	f.claims = f.appleClaims("lee@example.com")
	mgr, users := newOAuth2Manager(t, f.provider(t))
	r := mountOAuth2Routes(mgr)
	state, stateCookie, target := startAppleFormPost(t, r, f.issuer, url.Values{"user": {`{"name":{}}`}})
	tu, _ := url.Parse(target)
	if tu.Query().Get("code") != "the-code" || tu.Query().Get("state") != state || tu.Query().Has("user") {
		t.Fatalf("hop target query: %v", tu.Query())
	}
	done := httptest.NewRecorder()
	r.ServeHTTP(done, oauthCallbackReq(target, stateCookie.Value))
	if done.Code != http.StatusFound && done.Code != http.StatusSeeOther {
		t.Fatalf("GET callback: %d %s", done.Code, done.Body)
	}
	mustCookie(t, done, "session_id")
	f.checkClientSecret(t)
	if _, _, err := users.FindByEmail(ctxBg(), "lee@example.com"); err != nil {
		t.Fatalf("account: %v", err)
	}
}

func TestApple_FormPostHopDoesNotBindAnotherBrowser(t *testing.T) {
	f := newFakeApple(t)
	f.claims = f.appleClaims("mo@example.com")
	mgr, _ := newOAuth2Manager(t, f.provider(t))
	r := mountOAuth2Routes(mgr)
	_, _, target := startAppleFormPost(t, r, f.issuer, nil)
	if w := serveReq(r, http.MethodGet, target, nil, withReqHeader("Sec-Fetch-Site", "same-origin")); w.Code != http.StatusBadRequest || findCookie(w, "session_id") != nil {
		t.Fatalf("callback without state cookie: %d", w.Code)
	}
}

func TestOAuthFormPostRouteOnlyForFormPostProviders(t *testing.T) {
	mgr, _ := newOAuth2Manager(t, &mockProvider{name: "github"})
	if w := serveForm(mountOAuth2Routes(mgr), "/auth/oauth/github/callback", url.Values{"code": {"c"}, "state": {"s"}}); w.Code != http.StatusBadRequest || w.Header().Get("Refresh") != "" {
		t.Fatalf("POST callback for redirect provider: %d %q", w.Code, w.Header().Get("Refresh"))
	}
}

func TestBFFPostureLetsFormPostCallbackThrough(t *testing.T) {
	f := newFakeApple(t)
	rig := newAuthRig(t, rigNoInit(), rigPlugins(NewOAuth2Plugin(OAuth2Config{Providers: map[string]OAuth2Provider{"apple": f.provider(t)}, StateSecret: "test-secret-key-state"})))
	app := framework.NewApp(WithBFFPosture(rig.mgr, BFFPostureConfig{AllowedOrigins: []string{"https://app.example.com"}}))
	oauthOK(t, rig.mgr.Init(nil))
	t.Cleanup(func() { _ = rig.mgr.OnStop(ctxBg()) })
	rig.mgr.RegisterRoutes(app.Router())
	app.Router().Post("/auth/oauth/apple/other", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	if w := postAppleCrossSite(app.Router(), f.issuer, "/auth/oauth/apple/callback"); w.Code != http.StatusOK || w.Header().Get("Refresh") == "" {
		t.Fatalf("Apple POST under BFF posture: %d %s", w.Code, w.Body)
	}
	wantCode(t, postAppleCrossSite(app.Router(), f.issuer, "/auth/oauth/apple/other"), http.StatusForbidden)
}

func TestIsFormPostCallback(t *testing.T) {
	for path, want := range map[string]bool{
		"/auth/oauth/apple/callback":     true,
		"/auth/oauth/apple/callback/x":   false,
		"/auth/oauth//callback":          false,
		"/auth/oauth/a/b/callback":       false,
		"/other/oauth/apple/callback":    false,
		"/auth/oauth/apple/link":         false,
		"/auth/oauth/apple/callbackish":  false,
		"/auth/oauth/apple/callback?x=1": false,
	} {
		if got := isFormPostCallback("/auth", path); got != want {
			t.Errorf("%q: %v", path, got)
		}
	}
}

func TestCSRFAuthRoutesLetsFormPostCallbackThrough(t *testing.T) {
	f := newFakeApple(t)
	rig := newAuthRig(t, rigNoInit(), rigCore(), rigPlugins(NewOAuth2Plugin(OAuth2Config{Providers: map[string]OAuth2Provider{"apple": f.provider(t)}, StateSecret: "test-secret-key-state"})))
	app := framework.NewApp()
	app.Use(CSRF(WithCSRFAuthRoutes(rig.mgr)))
	oauthOK(t, rig.mgr.Init(nil))
	t.Cleanup(func() { _ = rig.mgr.OnStop(ctxBg()) })
	rig.mgr.RegisterRoutes(app.Router())
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	app.Router().Post("/auth/oauth/apple/other", ok)
	app.Router().Post("/auth/logout-all", ok)
	app.Router().Delete("/auth/logout", ok)

	if w := postAppleCrossSite(app.Router(), f.issuer, "/auth/oauth/apple/callback"); w.Code != http.StatusOK || w.Header().Get("Refresh") == "" {
		t.Fatalf("Apple POST under CSRF(WithCSRFAuthRoutes): %d %s", w.Code, w.Body)
	}
	for _, path := range []string{"/auth/oauth/apple/other", "/auth/logout-all"} {
		wantCode(t, postAppleCrossSite(app.Router(), f.issuer, path), http.StatusForbidden)
	}
	victim, ck := rig.mintSession("u-victim")
	wantCode(t, serveForm(app.Router(), "/auth/logout", nil, withReqHeader("Sec-Fetch-Site", "cross-site"), withCookie(ck)), http.StatusForbidden)
	_ = oauthVal(rig.mgr.SessionStore().Get(ctxBg(), victim.Token))(t)
	wantCode(t, serveReq(app.Router(), http.MethodDelete, "/auth/logout", nil), http.StatusForbidden)
	wantCode(t, serveForm(app.Router(), "/auth/logout", nil), http.StatusSeeOther)
}

// ─── BFF posture & CORS/origin/bearer boundaries ────────────────────────────

func noContentHandler(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }

func newBFFGuardApp(t *testing.T, extra ...framework.AppOption) (*framework.App, *AuthManager) {
	t.Helper()
	mgr := New(AuthConfig{DevMode: true, JWTSecret: "test-secret", UserStore: newMemoryUserStore()})
	opts := append([]framework.AppOption{
		WithBFFPosture(mgr, BFFPostureConfig{AllowedOrigins: []string{"https://app.example.com"}}),
	}, extra...)
	return framework.NewApp(opts...), mgr
}

func newBFFCoreApp(t *testing.T) (*framework.App, *AuthManager) {
	t.Helper()
	app, mgr := newBFFGuardApp(t)
	mgr.Use(NewCorePlugin())
	if err := mgr.Init(nil); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = mgr.OnStop(context.Background()) })
	mgr.RegisterRoutes(app.Router())
	return app, mgr
}

func TestBFFPostureRejectsUntrustedOriginsAndJWTs(t *testing.T) {
	app, mgr := newBFFGuardApp(t)
	app.Router().Get("/api/check", http.HandlerFunc(noContentHandler))
	app.Router().Post("/api/check", http.HandlerFunc(noContentHandler))

	wantCode(t, serveReq(app.Router(), http.MethodGet, "/api/check", nil, withOrigin("https://evil.example")), http.StatusForbidden)
	allowed := serveReq(app.Router(), http.MethodGet, "/api/check", nil, withOrigin("https://app.example.com"))
	if allowed.Code != http.StatusNoContent || allowed.Header().Get("Access-Control-Allow-Credentials") != "true" {
		t.Fatalf("allowed Origin = %d headers=%v", allowed.Code, allowed.Header())
	}
	wantCode(t, serveReq(app.Router(), http.MethodGet, "/api/check", nil, withReqHeader("Authorization", "Bearer header.payload.signature")), http.StatusUnauthorized)
	wantCode(t, serveReq(app.Router(), http.MethodGet, "/api/check", nil, withReqHeader("Authorization", "Bearer\theader.payload.signature")), http.StatusUnauthorized)
	wantCode(t, serveReq(app.Router(), http.MethodGet, "/api/check", nil, withBearer("gfsk_automation-token")), http.StatusNoContent)
	wantCode(t, serveReq(app.Router(), http.MethodPost, "/api/check", nil, withOrigin("https://app.example.com")), http.StatusForbidden)
	if !mgr.Config().CookieOnly || !mgr.Config().SessionSecure || mgr.Config().SessionCookie != "__Host-session" {
		t.Fatalf("BFF auth posture not applied: %+v", mgr.Config())
	}
}

func TestBFFPostureOnlyConsumesCORSPreflight(t *testing.T) {
	app, _ := newBFFGuardApp(t)
	app.Router().Handle(http.MethodOptions, "/api/check", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(299)
	}))
	wantCode(t, serveReq(app.Router(), http.MethodOptions, "/api/check", nil), 299)
	wantCode(t, serveReq(app.Router(), http.MethodOptions, "/api/check", nil,
		withOrigin("https://app.example.com"), withReqHeader("Access-Control-Request-Method", http.MethodPost)), http.StatusNoContent)
}

func TestBFFPostureSuppressesLoginJWT(t *testing.T) {
	_, mgr := newBFFCoreApp(t)
	seedUser(t, mgr.UserStore(), "alice@test.com", "hunter22")
	rec := serveJSON(mountRoutes(mgr), http.MethodPost, "/auth/login", map[string]string{"email": "alice@test.com", "password": "hunter22"})
	wantCode(t, rec, http.StatusOK)
	if strings.Contains(rec.Body.String(), `"token"`) {
		t.Fatalf("cookie-only login leaked a JWT: %s", rec.Body.String())
	}
}

func TestBFFPostureRequiresExactOrigin(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("wildcard AllowedOrigin should panic")
		}
	}()
	_ = WithBFFPosture(New(AuthConfig{DevMode: true, UserStore: newMemoryUserStore()}), BFFPostureConfig{AllowedOrigins: []string{"*"}})
}

func TestBFFPostureFollowsAppAPIPrefixRegardlessOfOptionOrder(t *testing.T) {
	cfg := BFFPostureConfig{AllowedOrigins: []string{"https://app.example.com"}}
	cases := []struct {
		name string
		opts func(*AuthManager) []framework.AppOption
	}{
		{"prefix before posture", func(m *AuthManager) []framework.AppOption {
			return []framework.AppOption{framework.WithAPIPrefix("/api/v1"), WithBFFPosture(m, cfg)}
		}},
		{"posture before prefix", func(m *AuthManager) []framework.AppOption {
			return []framework.AppOption{WithBFFPosture(m, cfg), framework.WithAPIPrefix("/api/v1")}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := framework.NewApp(tc.opts(New(AuthConfig{DevMode: true, UserStore: newMemoryUserStore()}))...)
			app.Router().Get("/api/v1/check", http.HandlerFunc(noContentHandler))
			wantCode(t, serveReq(app.Router(), http.MethodGet, "/api/v1/check", nil, withOrigin("https://evil.example")), http.StatusForbidden)
		})
	}
}

func TestBFFPostureSignOutFormPassesLogoutOriginGuard(t *testing.T) {
	app, _ := newBFFCoreApp(t)
	app.Router().Get("/account", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(ui.SignOut(ui.SignOutConfig{Ctx: r.Context(), Next: "/"})))
	}))
	pageRec := serveReq(app.Router(), http.MethodGet, "/account", nil)
	csrfCookie := mustCookie(t, pageRec, "__Host-"+CSRFCookieName)
	if !strings.Contains(pageRec.Body.String(), `data-cui-comp="ui-sign-out"`) {
		t.Fatalf("account page omitted SignOut: %s", pageRec.Body.String())
	}
	wantCode(t, serveForm(app.Router(), "/auth/logout", url.Values{"next": {"/"}}, withCookie(csrfCookie)), http.StatusSeeOther)
}

func TestBFFPostureLogoutExemptionStaysSameOriginAndExact(t *testing.T) {
	app, _ := newBFFCoreApp(t)
	app.Router().Post("/auth/logout-all", http.HandlerFunc(noContentHandler))
	wantCode(t, serveForm(app.Router(), "/auth/logout", url.Values{"next": {"/"}},
		withReqHeader("Sec-Fetch-Site", "cross-site"), withOrigin("https://evil.example")), http.StatusForbidden)
	wantCode(t, serveReq(app.Router(), http.MethodPost, "/auth/logout-all", nil), http.StatusForbidden)
}

func TestBFFPreflightWorksWithoutOPTIONSRoute(t *testing.T) {
	app, _ := newBFFGuardApp(t)
	app.Router().Get("/api/posts", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	rec := serveReq(app.Router(), http.MethodOptions, "/api/posts", nil,
		withOrigin("https://app.example.com"), withReqHeader("Access-Control-Request-Method", "POST"))
	wantCode(t, rec, http.StatusNoContent)
	if rec.Header().Get("Access-Control-Allow-Origin") != "https://app.example.com" {
		t.Fatalf("preflight missing CORS headers: %v", rec.Header())
	}
}

func TestBFFNoAPIPrefixGuardsWholeApp(t *testing.T) {
	app, _ := newBFFGuardApp(t)
	app.Router().Get("/posts", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	wantCode(t, serveReq(app.Router(), http.MethodGet, "/posts", nil, withOrigin("https://evil.example")), http.StatusForbidden)
	wantCode(t, serveReq(app.Router(), http.MethodGet, "/posts", nil, withBearer("header.payload.signature")), http.StatusUnauthorized)
	wantCode(t, serveReq(app.Router(), http.MethodGet, "/posts", nil), http.StatusOK)
}

func TestLogoutRejectsSameSiteSiblingOrigin(t *testing.T) {
	app, _ := newBFFCoreApp(t)
	wantCode(t, serveForm(app.Router(), "https://app.example.com/auth/logout", url.Values{"next": {"/"}},
		withReqHeader("Sec-Fetch-Site", "same-site"), withOrigin("https://evil.example.com")), http.StatusForbidden)
	if rec := serveForm(app.Router(), "https://app.example.com/auth/logout", url.Values{"next": {"/"}},
		withReqHeader("Sec-Fetch-Site", "same-origin"), withOrigin("https://app.example.com")); rec.Code == http.StatusForbidden {
		t.Fatalf("same-origin logout unexpectedly rejected: %d", rec.Code)
	}
}

func TestBFFDefaultPrefixDocs(t *testing.T) {
	source, err := os.ReadFile("../../framework/docs/content/auth.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, found := strings.Cut(string(source), "`AllowedOrigins` requires exact")
	section, _, _ = strings.Cut(section, "`framework/ui.SignOut`")
	if !found || strings.Contains(section, "(default `/api`)") || !strings.Contains(section, "whole app") || !strings.Contains(section, "own origin") {
		t.Fatalf("BFF guide must describe the bare mount's origin guard: %s", section)
	}
}

func TestBFFAcceptsConfiguredTokenBrand(t *testing.T) {
	for _, brand := range []string{"", "acme_"} {
		cfg := BFFPostureConfig{AllowedOrigins: []string{"https://app.example.com"}}
		if err := json.Unmarshal([]byte(`{"TokenPrefix":"`+brand+`"}`), &cfg); err != nil {
			t.Fatal(err)
		}
		app := framework.NewApp(WithBFFPosture(New(AuthConfig{DevMode: true, UserStore: newMemoryUserStore()}), cfg))
		app.Router().Get("/api/check", http.HandlerFunc(noContentHandler))
		wantPrefix := brand
		if wantPrefix == "" {
			wantPrefix = TokenPrefix
		}
		for _, cred := range []string{"gfsk_example", "acme_example", "jwt.example.signature"} {
			want := http.StatusUnauthorized
			if cred == wantPrefix+"example" {
				want = http.StatusNoContent
			}
			wantCode(t, serveReq(app.Router(), http.MethodGet, "/api/check", nil, withBearer(cred)), want)
		}
	}
}

func TestBFFRejectsInvalidTokenBrand(t *testing.T) {
	cfg := BFFPostureConfig{AllowedOrigins: []string{"https://app.example.com"}}
	if err := json.Unmarshal([]byte(`{"TokenPrefix":"/"}`), &cfg); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if recover() == nil {
			t.Error("invalid token prefix was accepted")
		}
	}()
	WithBFFPosture(New(AuthConfig{DevMode: true, UserStore: newMemoryUserStore()}), cfg)
}

func assertAllowedOriginHeaders(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Header().Get("Access-Control-Allow-Origin") != "https://app.example.com" {
		t.Errorf("allowed Origin not echoed: ACAO=%q", rec.Header().Get("Access-Control-Allow-Origin"))
	}
	if rec.Header().Get("Access-Control-Allow-Credentials") != "true" {
		t.Errorf("allowed Origin missing Allow-Credentials:true")
	}
	if !strings.Contains(rec.Header().Get("Vary"), "Origin") {
		t.Errorf("allowed Origin missing Vary: Origin")
	}
}

func TestBFFOriginEchoAllowlistOnly(t *testing.T) {
	app, _ := newBFFGuardApp(t)
	app.Router().Get("/api/check", http.HandlerFunc(noContentHandler))
	for _, tc := range []struct {
		name, origin string
		want         int
	}{
		{"allow-listed origin", "https://app.example.com", http.StatusNoContent},
		{"foreign origin", "https://evil.example", http.StatusForbidden},
		{"serialized null origin", "null", http.StatusForbidden},
		{"trailing-slash variant", "https://app.example.com/", http.StatusForbidden},
		{"uppercase-host variant", "https://APP.example.com", http.StatusForbidden},
		{"subdomain lookalike", "https://app.example.com.evil.example", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveReq(app.Router(), http.MethodGet, "/api/check", nil, withOrigin(tc.origin))
			wantCode(t, rec, tc.want)
			if echo := rec.Header().Get("Access-Control-Allow-Origin"); echo != "" && echo != "https://app.example.com" {
				t.Errorf("SECURITY: [bff-origin-echo] Origin %q reflected as %q", tc.origin, echo)
			}
			if tc.want == http.StatusNoContent {
				assertAllowedOriginHeaders(t, rec)
			}
		})
	}
}

func TestBFFBearerRejectedEverySpelling(t *testing.T) {
	app, _ := newBFFGuardApp(t)
	app.Router().Get("/api/check", http.HandlerFunc(noContentHandler))
	for _, tc := range []struct {
		name, auth string
		want       int
	}{
		{"lowercase bearer", "bearer header.payload.signature", http.StatusUnauthorized},
		{"uppercase BEARER", "BEARER header.payload.signature", http.StatusUnauthorized},
		{"double space", "Bearer  header.payload.signature", http.StatusUnauthorized},
		{"tab separator", "Bearer\theader.payload.signature", http.StatusUnauthorized},
		{"gfsk api token", "Bearer gfsk_automation-token", http.StatusNoContent},
		{"basic scheme", "Basic dXNlcjpwYXNz", http.StatusNoContent},
		{"three tokens", "Bearer header.payload.signature extra", http.StatusNoContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantCode(t, serveReq(app.Router(), http.MethodGet, "/api/check", nil, withReqHeader("Authorization", tc.auth)), tc.want)
		})
	}
}

func TestBFFGuardPrefixIsSegmentScoped(t *testing.T) {
	app, _ := newBFFGuardApp(t, framework.WithAPIPrefix("/api"))
	for _, p := range []string{"/api", "/api/", "/api/x", "/apifoo"} {
		app.Router().Get(p, http.HandlerFunc(noContentHandler))
	}
	for _, p := range []string{"/api", "/api/", "/api/x"} {
		wantCode(t, serveReq(app.Router(), http.MethodGet, p, nil, withOrigin("https://evil.example")), http.StatusForbidden)
	}
	wantCode(t, serveReq(app.Router(), http.MethodGet, "/apifoo", nil, withOrigin("https://evil.example")), http.StatusNoContent)
}

// ─── embed grant escalation & scope gates ───────────────────────────────────

func grantCtx(t *testing.T) context.Context {
	t.Helper()
	return embed.WithGrant(context.Background(), embed.Grant{
		Surface: "reports", Subject: "alice", Scopes: []string{"reports:read"}, Origin: "https://acme.com",
	})
}

func TestEmbedGrantCannotMintAPITokens(t *testing.T) {
	p := &TokensPlugin{}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/auth/tokens", strings.NewReader(`{"scopes":["*:*"]}`))
	req = req.WithContext(handler.SetUser(grantCtx(t), &BasicUser{ID: "alice", Email: "alice@example.com"}))
	if _, ok := p.requireSessionUserID(rec, req); ok {
		t.Fatal("embed grant was accepted for token management")
	}
	wantCode(t, rec, http.StatusUnauthorized)
}

func TestEmbedGrantCannotPassMCPGates(t *testing.T) {
	admin := &BasicUser{ID: "alice", Email: "alice@example.com", Roles: []string{"admin"}}
	ctx := handler.SetUser(grantCtx(t), admin)
	if err := MCPUser()(ctx); err == nil {
		t.Error("MCPUser admitted an embed grant")
	}
	if err := MCPRole("admin")(ctx); err == nil {
		t.Error("MCPRole admitted an embed grant")
	}
	plain := handler.SetUser(context.Background(), admin)
	if err := MCPUser()(plain); err != nil {
		t.Errorf("MCPUser refused ordinary session: %v", err)
	}
	if err := MCPRole("admin")(plain); err != nil {
		t.Errorf("MCPRole refused ordinary session: %v", err)
	}
}

func TestSessionMiddlewareKeepsTheGrantSubject(t *testing.T) {
	r := newAuthRig(t)
	var seen any
	h := SessionMiddleware(r.mgr)(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		seen, _ = handler.GetUser(req.Context())
	}))
	serveReq(h, http.MethodGet, "/reports", nil, withCtx(func(context.Context) context.Context {
		return handler.SetUser(grantCtx(t), &BasicUser{ID: "alice", Email: "alice@example.com"})
	}))
	if u, ok := seen.(*BasicUser); !ok || u.ID != "alice" {
		t.Fatalf("handler saw %#v, want grant subject alice", seen)
	}
}

func TestRequireAuthAcceptsAVerifiedGrant(t *testing.T) {
	jwtAuth := NewJWTAuth("embed-order-test", time.Hour)
	var reached bool
	h := RequireAuth(jwtAuth)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	rec := serveReq(h, http.MethodGet, "/reports", nil, withCtx(func(context.Context) context.Context {
		return handler.SetUser(grantCtx(t), &BasicUser{ID: "alice", Email: "alice@example.com"})
	}))
	if !reached {
		t.Fatalf("RequireAuth refused verified embed grant: status %d", rec.Code)
	}
	reached = false
	plain := serveReq(h, http.MethodGet, "/reports", nil)
	if reached || plain.Code != http.StatusUnauthorized {
		t.Errorf("uncredentialed request admitted: reached=%v status=%d", reached, plain.Code)
	}
}

func TestRequireRoleRefusesAnEmbedGrant(t *testing.T) {
	admin := &BasicUser{ID: "alice", Email: "alice@example.com", Roles: []string{"admin"}}
	var reached bool
	h := RequireRole("admin")(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	rec := serveReq(h, http.MethodGet, "/admin/users", nil, withCtx(func(context.Context) context.Context {
		return handler.SetUser(grantCtx(t), admin)
	}))
	if reached || rec.Code != http.StatusForbidden {
		t.Fatalf("embed grant reached RequireRole(admin): reached=%v status=%d", reached, rec.Code)
	}
	reached = false
	serveReq(h, http.MethodGet, "/admin/users", nil, withCtx(func(context.Context) context.Context {
		return handler.SetUser(context.Background(), admin)
	}))
	if !reached {
		t.Error("ordinary admin session was refused")
	}
}

func TestRequireAuthRefusesASubjectlessGrant(t *testing.T) {
	var reached bool
	h := RequireAuth(NewJWTAuth("subjectless-test", time.Hour))(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	serveReq(h, http.MethodGet, "/reports", nil, withCtx(func(context.Context) context.Context {
		return handler.SetUser(grantCtx(t), nil)
	}))
	if reached {
		t.Fatal("RequireAuth passed subjectless embed grant")
	}
}

func assertGrantScopeWriteRefused(t *testing.T, wrap func(http.Handler) http.Handler, grant embed.Grant) {
	t.Helper()
	reached := false
	h := wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	rec := serveReq(h, http.MethodDelete, "/api/orders/42", nil, withCtx(func(ctx context.Context) context.Context {
		return embed.WithGrant(ctx, grant)
	}))
	if reached || rec.Code != http.StatusForbidden {
		t.Fatalf("read-only grant write: reached=%v status=%d, want false/403", reached, rec.Code)
	}
}

func TestGrantScopesGateLikeTokenScopes(t *testing.T) {
	readOnly := embed.Grant{Surface: "reports", Subject: "u-7", Scopes: []string{"orders:read"}}
	t.Run("HasScope reports the grant's own scopes", func(t *testing.T) {
		ctx := embed.WithGrant(t.Context(), readOnly)
		if !HasScope(ctx, "orders:read") || HasScope(ctx, "orders:write") || HasScope(ctx, "admin:all") {
			t.Fatal("HasScope did not match grant scopes")
		}
	})
	t.Run("a grant with no scopes holds none", func(t *testing.T) {
		if HasScope(embed.WithGrant(t.Context(), embed.Grant{Surface: "pricing"}), "orders:read") {
			t.Fatal("scopeless grant was treated as unrestricted")
		}
	})
	t.Run("RequireScope refuses a grant lacking the scope", func(t *testing.T) {
		assertGrantScopeWriteRefused(t, RequireScope("orders:write"), readOnly)
	})
	t.Run("RequireAPIScopes refuses a write from a read-only grant", func(t *testing.T) {
		assertGrantScopeWriteRefused(t, RequireAPIScopes("/api"), readOnly)
	})
	t.Run("a read stays allowed", func(t *testing.T) {
		reached := false
		h := RequireAPIScopes("/api")(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
		serveReq(h, http.MethodGet, "/api/orders", nil, withCtx(func(ctx context.Context) context.Context {
			return embed.WithGrant(ctx, readOnly)
		}))
		if !reached {
			t.Fatal("grant scoped orders:read was refused a read")
		}
	})
}

func TestSessionsRemainUnscoped(t *testing.T) {
	var seen []access.Evaluation
	access.SetObserver(func(e access.Evaluation) { seen = append(seen, e) })
	t.Cleanup(func() { access.SetObserver(nil) })
	if HasScope(embed.WithGrant(t.Context(), embed.Grant{Scopes: []string{"orders:read"}}), "orders:write") || len(seen) != 1 || seen[0].Permission != "orders:write" || seen[0].Granted {
		t.Errorf("a scope check was not reported to the observer: %+v", seen)
	}
	if !HasScope(t.Context(), "anything:at-all") {
		t.Fatal("request with neither token nor grant was treated as scoped")
	}
}

type scriptedAccounts struct {
	ServiceAccountStore
	sa  *ServiceAccount
	err error
}

func (s scriptedAccounts) Get(context.Context, string) (*ServiceAccount, error) { return s.sa, s.err }

func TestResolveTokenOwnerFailsClosed(t *testing.T) {
	down := errors.New("db down")
	users := func(u User, err error) UserStore {
		s := newHookUserStore()
		s.onFindByID = func(context.Context, string) (User, error) { return u, err }
		return s
	}
	alice, bot := &BasicUser{ID: "u1", Email: "alice@example.com"}, &ServiceAccount{ID: "sa1", Roles: []string{"ci"}}
	for name, c := range map[string]struct {
		kind     string
		users    UserStore
		accounts ServiceAccountStore
		wantID   string
		reason   string
	}{
		"user":                      {OwnerKindUser, users(alice, nil), nil, "u1", ""},
		"user, no user store":       {OwnerKindUser, nil, scriptedAccounts{sa: bot}, "", "owner_missing"},
		"user lookup fails":         {OwnerKindUser, users(alice, down), nil, "", "owner_missing"},
		"user gone":                 {OwnerKindUser, users(nil, nil), nil, "", "owner_missing"},
		"service account":           {OwnerKindService, nil, scriptedAccounts{sa: bot}, "sa1", ""},
		"service, no account store": {OwnerKindService, users(alice, nil), nil, "", "owner_missing"},
		"service lookup fails":      {OwnerKindService, nil, scriptedAccounts{sa: bot, err: down}, "", "owner_missing"},
		"service account gone":      {OwnerKindService, nil, scriptedAccounts{}, "", "owner_missing"},
		"service account disabled":  {OwnerKindService, nil, scriptedAccounts{sa: &ServiceAccount{ID: "sa1", Disabled: true}}, "", "owner_disabled"},
		"unknown owner kind":        {"team", users(alice, nil), scriptedAccounts{sa: bot}, "", "owner_missing"},
	} {
		got, reason := resolveTokenOwner(context.Background(), &APIToken{OwnerKind: c.kind, OwnerID: "id"}, c.users, c.accounts, nil)
		if reason != c.reason || (got == nil) != (c.wantID == "") || got != nil && got.GetID() != c.wantID {
			t.Errorf("%s: principal %v, reason %q; want id %q, reason %q", name, got, reason, c.wantID, c.reason)
		}
	}
	sa, _ := resolveTokenOwner(context.Background(), &APIToken{OwnerKind: OwnerKindService}, nil, scriptedAccounts{sa: bot}, nil)
	if sa.GetEmail() != "" || strings.Join(sa.GetRoles(), ",") != "ci" || !sa.(interface{ IsServiceAccount() bool }).IsServiceAccount() {
		t.Errorf("service principal = %+v", sa)
	}
}

type swapStore struct {
	*memoryUserStore
	swapped bool
	err     error
	calls   int
}

func (s *swapStore) SwapRoles(context.Context, string, []string, []string) (bool, error) {
	s.calls++
	return s.swapped, s.err
}

func TestSwapUserRolesAuditsOnlyAnAppliedSwap(t *testing.T) {
	store, down := &swapStore{memoryUserStore: newMemoryUserStore()}, errors.New("db down")
	rig := newAuthRig(t, rigUserStore(store), rigAudit(), rigCore())
	for _, c := range []struct {
		id      string
		swapped bool
		err     error
		wantErr error
		events  int
		calls   int
	}{
		{"u1", true, nil, nil, 1, 1}, {"u1", false, nil, nil, 0, 1}, {"u1", false, down, down, 0, 1}, {"u\x001", true, nil, ErrUserNotFound, 0, 0},
	} {
		store.swapped, store.err, store.calls = c.swapped, c.err, 0
		before := rig.audit.count("roles.updated")
		got, err := rig.mgr.SwapUserRoles(context.Background(), c.id, []string{"user"}, []string{"admin"})
		if got != (c.swapped && c.wantErr == nil) || !errors.Is(err, c.wantErr) || rig.audit.count("roles.updated")-before != c.events || store.calls != c.calls {
			t.Errorf("%q swapped=%v err=%v: got %v, %v after %d store calls", c.id, c.swapped, c.err, got, err, store.calls)
		}
	}
	if ev, _ := rig.audit.find("roles.updated"); ev.UserID != "u1" || ev.Meta["roles"] != "admin" {
		t.Errorf("audit event = %+v", ev)
	}
	if ok, err := newAuthRig(t).mgr.SwapUserRoles(context.Background(), "u1", nil, nil); ok || err == nil || !strings.Contains(err.Error(), "does not support conditional role updates") {
		t.Errorf("store without SwapRoles: %v, %v", ok, err)
	}
	if p, err := PluginAs[*TwoFAPlugin](rig.mgr, "core"); p != nil || err == nil || !strings.Contains(err.Error(), `plugin "core" is not *auth.TwoFAPlugin`) {
		t.Errorf("PluginAs with the wrong type = %v, %v", p, err)
	}
}
