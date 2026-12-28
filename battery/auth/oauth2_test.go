package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
	"github.com/chromedp/chromedp"
)

var (
	stateTestRand                 = rand.Reader
	stateTestB64                  = base64.RawURLEncoding
	_             OAuthTokenStore = (*SQLOAuthTokenStore)(nil)
)

func oauthOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func oauthVal[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func oauthSaveTok(t *testing.T, s OAuthTokenStore, rec OAuthTokenRecord) {
	t.Helper()
	oauthOK(t, s.Save(context.Background(), rec))
}

// ─── Shared OAuth2 test doubles & fixtures ──────────────────────────────────

type mockProvider struct {
	name       string
	tokenResp  *OAuth2Token
	tokenErr   error
	userResp   *OAuth2UserInfo
	userErr    error
	authURLFmt string
}

func (m *mockProvider) Name() string { return m.name }
func (m *mockProvider) AuthURL(state string) string {
	if m.authURLFmt != "" {
		return fmt.Sprintf(m.authURLFmt, state)
	}
	return "https://example.com/auth?state=" + state
}
func (m *mockProvider) ExchangeCode(context.Context, string) (*OAuth2Token, error) {
	return m.tokenResp, m.tokenErr
}
func (m *mockProvider) FetchUserInfo(context.Context, string) (*OAuth2UserInfo, error) {
	return m.userResp, m.userErr
}

func newOAuth2Manager(t *testing.T, provider OAuth2Provider) (*AuthManager, *memoryUserStore) {
	t.Helper()
	rig := newAuthRig(t, rigProd(),
		rigConfig(func(c *AuthConfig) { c.SessionCookie = "session_id" }),
		rigPlugins(NewOAuth2Plugin(OAuth2Config{
			Providers: map[string]OAuth2Provider{provider.Name(): provider}, StateSecret: "test-secret-key-state",
		})),
	)
	return rig.mgr, rig.users
}

func mountOAuth2Routes(mgr *AuthManager) *router.Router { return mountRoutes(mgr) }

func oauthCallbackReq(target, state string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.AddCookie(&http.Cookie{Name: oauthStateCookie, Value: state})
	return req
}

func runRedirectCallback(t *testing.T, r *router.Router, provider, code string) *httptest.ResponseRecorder {
	t.Helper()
	w1 := serveReq(r, http.MethodGet, "/auth/oauth/"+provider, nil)
	loc, err := url.Parse(w1.Header().Get("Location"))
	if err != nil || loc.Query().Get("state") == "" {
		t.Fatalf("redirect %s: status=%d location=%q", provider, w1.Code, w1.Header().Get("Location"))
	}
	state := loc.Query().Get("state")
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, oauthCallbackReq("/auth/oauth/"+provider+"/callback?code="+code+"&state="+url.QueryEscape(state), state))
	return w2
}

func mustGenState(t *testing.T, p *OAuth2Plugin, provider, userID string) string {
	t.Helper()
	return oauthVal(p.generateState(provider, userID))(t)
}

func mintBackdatedState(t *testing.T, p *OAuth2Plugin, providerName string, expiry time.Time) string {
	t.Helper()
	nonce := make([]byte, 16)
	_, err := stateTestRand.Read(nonce)
	oauthOK(t, err)
	payload := stateTestB64.EncodeToString(nonce) + "." + providerName + "." + strconv.FormatInt(expiry.Unix(), 10) + "."
	mac := hmac.New(sha256.New, p.stateKey)
	mac.Write([]byte(payload))
	return payload + "." + stateTestB64.EncodeToString(mac.Sum(nil))
}

// linkingUserStore implements UserStore + OAuthLinker + RoleUpdater (without PasswordChecker).
type linkingUserStore struct {
	mu          sync.Mutex
	m           *memoryUserStore
	createCalls int
	linkCalls   int
}

func newLinkingUserStore() *linkingUserStore { return &linkingUserStore{m: newMemoryUserStore()} }

func (s *linkingUserStore) FindByEmail(ctx context.Context, email string) (User, string, error) {
	return s.m.FindByEmail(ctx, email)
}
func (s *linkingUserStore) FindByID(ctx context.Context, id string) (User, error) {
	return s.m.FindByID(ctx, id)
}
func (s *linkingUserStore) CreateUser(ctx context.Context, email, hash string, roles []string) (User, error) {
	s.mu.Lock()
	s.createCalls++
	s.mu.Unlock()
	return s.m.CreateUser(ctx, email, hash, roles)
}
func (s *linkingUserStore) FindByOAuth(ctx context.Context, provider, providerID string) (User, error) {
	return s.m.FindByOAuth(ctx, provider, providerID)
}
func (s *linkingUserStore) LinkOAuth(ctx context.Context, userID, provider, providerID string) error {
	s.mu.Lock()
	s.linkCalls++
	s.mu.Unlock()
	return s.m.LinkOAuth(ctx, userID, provider, providerID)
}
func (s *linkingUserStore) UpdateRoles(ctx context.Context, userID string, roles []string) error {
	return s.m.UpdateRoles(ctx, userID, roles)
}
func (s *linkingUserStore) preExistingUser(email string) User {
	u, _ := s.m.CreateUser(context.Background(), email, "hash", []string{"user"})
	return u
}

func runCallback(t *testing.T, mgr *AuthManager, r *router.Router, providerName string) *httptest.ResponseRecorder {
	t.Helper()
	plugin, _ := mgr.Plugin("oauth2")
	op := plugin.(*OAuth2Plugin)
	state := mustGenState(t, op, providerName, "")
	return serveReq(r, http.MethodGet, "/auth/oauth/"+providerName+"/callback?state="+state+"&code=fakecode", nil,
		withReqHeader("Sec-Fetch-Site", "same-origin"), withCookie(&http.Cookie{Name: op.stateCookieName(), Value: state}))
}

func linkFixture(t *testing.T, info *OAuth2UserInfo) (*OAuth2Plugin, *router.Router, *linkingUserStore, *AuthManager) {
	t.Helper()
	store := newLinkingUserStore()
	plugin := NewOAuth2Plugin(OAuth2Config{
		Providers: map[string]OAuth2Provider{"stub": &stubOAuthProvider{name: "stub", userInfo: info}}, StateSecret: "test-secret-state-01",
	})
	rig := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) { c.SessionTTL = time.Hour; c.SessionCookie = "session_id" }),
		rigUserStore(store), rigPlugins(plugin))
	return plugin, rig.router, store, rig.mgr
}

func linkCallbackReq(t *testing.T, plugin *OAuth2Plugin, r *router.Router, linkUserID, sessionToken string) *httptest.ResponseRecorder {
	t.Helper()
	state := mustGenState(t, plugin, "stub", linkUserID)
	req := oauthCallbackReq("/auth/oauth/stub/callback?state="+state+"&code=fakecode", state)
	if sessionToken != "" {
		req.AddCookie(&http.Cookie{Name: "session_id", Value: sessionToken})
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func newSQLOAuthTokenStore(t *testing.T) *SQLOAuthTokenStore {
	t.Helper()
	return oauthVal(NewSQLOAuthTokenStore(sqltest.OpenMemory(t), SQLOAuthTokenStoreConfig{
		EncryptionKey: []byte("test-oauth-token-store-key-0123456789"),
	}))(t)
}

func mustSQLStateStore(t *testing.T, db *sql.DB, table ...string) *SQLOAuthStateStore {
	t.Helper()
	return oauthVal(NewSQLOAuthStateStore(db, table...))(t)
}

func newGoogleTestProvider(t *testing.T, tokenURL string) *GoogleProvider {
	t.Helper()
	p := NewGoogleProvider("cid", "csec", "http://localhost/cb")
	p.tokenEndpoint, p.httpClient = tokenURL, newOIDCTestHTTPClient(t)
	return p
}

// ─── Core OAuth2 plugin & callback tests ────────────────────────────────────

func TestOAuth2Plugin_Name(t *testing.T) {
	if got := NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-1"}).Name(); got != "oauth2" {
		t.Fatalf("name = %q, want oauth2", got)
	}
}

func TestOAuth2Plugin_Init(t *testing.T) {
	p := NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-1", StateStore: mustSQLStateStore(t, sqltest.OpenMemory(t))})
	oauthOK(t, p.Init(New(AuthConfig{})))
	if p.mgr == nil {
		t.Fatal("mgr should be set after Init")
	}
}

func TestOAuth2Plugin_RegisterProvider(t *testing.T) {
	p := NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-1"})
	p.RegisterProvider("custom", &mockProvider{name: "custom"})
	if _, ok := p.providers["custom"]; !ok {
		t.Fatal("provider should be registered")
	}
}

func TestOAuth2Plugin_Redirect_UnknownProvider(t *testing.T) {
	mgr, _ := newOAuth2Manager(t, &mockProvider{name: "mock"})
	w := serveReq(mountOAuth2Routes(mgr), http.MethodGet, "/auth/oauth/nonexistent", nil)
	wantCode(t, w, http.StatusBadRequest)
	if !strings.Contains(w.Body.String(), "unknown oauth provider") {
		t.Fatalf("unexpected body: %s", w.Body.String())
	}
}

func TestOAuth2Plugin_Redirect_Success(t *testing.T) {
	mgr, _ := newOAuth2Manager(t, &mockProvider{name: "mock"})
	w := serveReq(mountOAuth2Routes(mgr), http.MethodGet, "/auth/oauth/mock", nil)
	wantCode(t, w, http.StatusFound)
	if loc := w.Header().Get("Location"); !strings.Contains(loc, "https://example.com/auth?state=") {
		t.Fatalf("Location = %q", loc)
	}
}

func TestOAuth2Plugin_StateGenerationAndValidation(t *testing.T) {
	p := NewOAuth2Plugin(OAuth2Config{StateSecret: "test-secret-state-01"})
	state := mustGenState(t, p, "mock", "")
	if _, ok := p.validateAndConsumeState(state, "mock"); !ok {
		t.Fatal("state should be valid")
	}
	if _, ok := p.validateAndConsumeState(state, "mock"); ok {
		t.Fatal("replayed state should be rejected")
	}
}

func TestOAuth2Plugin_StateWrongProvider(t *testing.T) {
	p := NewOAuth2Plugin(OAuth2Config{StateSecret: "test-secret-state-01"})
	if _, ok := p.validateAndConsumeState(mustGenState(t, p, "mock", ""), "other"); ok {
		t.Fatal("state validated for wrong provider")
	}
}

func TestOAuth2Plugin_StateExpiry(t *testing.T) {
	p := NewOAuth2Plugin(OAuth2Config{StateSecret: "test-secret-state-01"})
	if _, ok := p.validateAndConsumeState(mintBackdatedState(t, p, "mock", time.Now().Add(time.Minute)), "mock"); !ok {
		t.Fatal("live backdated-format state refused")
	}
	if _, ok := p.validateAndConsumeState(mintBackdatedState(t, p, "mock", time.Now().Add(-15*time.Minute)), "mock"); ok {
		t.Fatal("expired state accepted")
	}
}

func TestOAuth2Plugin_StateSurvivesRestart_Stateless(t *testing.T) {
	p1 := NewOAuth2Plugin(OAuth2Config{StateSecret: "shared-state-key-01"})
	p2 := NewOAuth2Plugin(OAuth2Config{StateSecret: "shared-state-key-01"})
	if _, ok := p2.validateAndConsumeState(mustGenState(t, p1, "mock", ""), "mock"); !ok {
		t.Fatal("stateless state refused on restarted process with same key")
	}
}

func TestOAuth2Plugin_StateReplayRejected(t *testing.T) {
	p := NewOAuth2Plugin(OAuth2Config{StateSecret: "replay-test-key-01"})
	state := mustGenState(t, p, "mock", "")
	if _, ok := p.validateAndConsumeState(state, "mock"); !ok {
		t.Fatal("first validate failed")
	}
	if _, ok := p.validateAndConsumeState(state, "mock"); ok {
		t.Fatal("replayed state accepted")
	}
}

func TestOAuth2Plugin_StateTampered(t *testing.T) {
	p := NewOAuth2Plugin(OAuth2Config{StateSecret: "test-secret-state-01"})
	state := mustGenState(t, p, "mock", "")
	if _, ok := p.validateAndConsumeState("tampered"+state[5:], "mock"); ok {
		t.Fatal("tampered state accepted")
	}
}

func TestOAuth2Plugin_Callback_SuccessExistingUser(t *testing.T) {
	mgr, userStore := newOAuth2Manager(t, &mockProvider{
		name:      "mock",
		tokenResp: &OAuth2Token{AccessToken: "test-access-token", Expiry: time.Now().Add(time.Hour)}, // not-a-secret: fixture
		userResp:  &OAuth2UserInfo{ID: "ext-123", Email: "alice@example.com", Name: "Alice", Provider: "mock", EmailVerified: true},
	})
	ctx := context.Background()
	existing := oauthVal(userStore.CreateUserNoPassword(ctx, "alice@example.com", []string{"user"}))(t)
	if hasPw, _ := userStore.HasPassword(ctx, existing.GetID()); hasPw {
		t.Fatal("seeded user must be passwordless")
	}
	oauthOK(t, userStore.MarkEmailVerified(ctx, existing.GetID()))

	cbW := runRedirectCallback(t, mountOAuth2Routes(mgr), "mock", "test-code")
	wantCode(t, cbW, http.StatusFound)
	if linked := oauthVal(userStore.FindByOAuth(ctx, "mock", "ext-123"))(t); linked.GetID() != existing.GetID() {
		t.Fatalf("auto-link bound %q, want %q", linked.GetID(), existing.GetID())
	}
	sess := oauthVal(mgr.SessionStore().Get(ctx, mustCookie(t, cbW, "session_id").Value))(t)
	if sess.UserID != existing.GetID() {
		t.Fatalf("session UserID = %q, want %q", sess.UserID, existing.GetID())
	}
}

func TestOAuth2Plugin_Callback_SuccessNewUser(t *testing.T) {
	mgr, userStore := newOAuth2Manager(t, &mockProvider{
		name:      "mock",
		tokenResp: &OAuth2Token{AccessToken: "test-access-token", Expiry: time.Now().Add(time.Hour)}, // not-a-secret: fixture
		userResp:  &OAuth2UserInfo{ID: "ext-456", Email: "newuser@example.com", Name: "New User", Provider: "mock"},
	})
	wantCode(t, runRedirectCallback(t, mountOAuth2Routes(mgr), "mock", "test-code"), http.StatusFound)
	user, _, err := userStore.FindByEmail(context.Background(), "newuser@example.com")
	if err != nil || user.GetEmail() != "newuser@example.com" {
		t.Fatalf("auto-create user: %v err=%v", user, err)
	}
}

func TestOAuth2Plugin_Callback_InvalidState(t *testing.T) {
	mgr, _ := newOAuth2Manager(t, &mockProvider{name: "mock", tokenResp: &OAuth2Token{AccessToken: "tok"}, userResp: &OAuth2UserInfo{Email: "x@x.com"}})
	w := httptest.NewRecorder()
	mountOAuth2Routes(mgr).ServeHTTP(w, oauthCallbackReq("/auth/oauth/mock/callback?code=test-code&state=bad-state", "bad-state"))
	wantCode(t, w, http.StatusBadRequest)
	if !strings.Contains(w.Body.String(), "invalid or expired state") {
		t.Fatalf("unexpected body: %s", w.Body.String())
	}
}

func TestOAuth2Plugin_Callback_MissingCode(t *testing.T) {
	p := NewOAuth2Plugin(OAuth2Config{Providers: map[string]OAuth2Provider{"mock": &mockProvider{name: "mock"}}, StateSecret: "test-state-secret-1"})
	_ = p.Init(New(AuthConfig{}))
	state := mustGenState(t, p, "mock", "")
	r := router.New()
	p.RegisterRoutes(r, "/auth")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, oauthCallbackReq("/auth/oauth/mock/callback?state="+state, state))
	wantCode(t, w, http.StatusBadRequest)
	if !strings.Contains(w.Body.String(), "missing authorisation code") {
		t.Fatalf("unexpected body: %s", w.Body.String())
	}
}

func TestOAuth2Plugin_Callback_ExchangeError(t *testing.T) {
	mgr, _ := newOAuth2Manager(t, &mockProvider{name: "mock", tokenErr: fmt.Errorf("exchange failed")})
	wantCode(t, runRedirectCallback(t, mountOAuth2Routes(mgr), "mock", "bad-code"), http.StatusUnauthorized)
}

func TestOAuth2Plugin_Callback_UserInfoError(t *testing.T) {
	mgr, _ := newOAuth2Manager(t, &mockProvider{name: "mock", tokenResp: &OAuth2Token{AccessToken: "tok"}, userErr: fmt.Errorf("userinfo failed")})
	wantCode(t, runRedirectCallback(t, mountOAuth2Routes(mgr), "mock", "test-code"), http.StatusInternalServerError)
}

func TestOAuth2Plugin_Callback_UnknownProvider(t *testing.T) {
	mgr, _ := newOAuth2Manager(t, &mockProvider{name: "mock"})
	w := httptest.NewRecorder()
	mountOAuth2Routes(mgr).ServeHTTP(w, oauthCallbackReq("/auth/oauth/unknown/callback?code=x&state=y", "y"))
	wantCode(t, w, http.StatusBadRequest)
}

func TestOAuth2Plugin_Callback_NoUserStore(t *testing.T) {
	rig := newAuthRig(t, rigProd(), rigUserStore(nil), rigPlugins(NewOAuth2Plugin(OAuth2Config{
		Providers:   map[string]OAuth2Provider{"mock": &mockProvider{name: "mock", tokenResp: &OAuth2Token{AccessToken: "tok"}, userResp: &OAuth2UserInfo{Email: "x@x.com"}}},
		StateSecret: "test-state-secret-1",
	})))
	wantCode(t, runRedirectCallback(t, rig.router, "mock", "test-code"), http.StatusInternalServerError)
}

// ─── Built-in provider tests ────────────────────────────────────────────────

func TestGoogleProvider_Name(t *testing.T) {
	if got := NewGoogleProvider("id", "secret", "http://localhost/cb").Name(); got != "google" {
		t.Fatalf("name = %q, want google", got)
	}
}

func TestGoogleProvider_AuthURL(t *testing.T) {
	u := NewGoogleProvider("test-id", "secret", "http://localhost/cb").AuthURL("mystate")
	for _, want := range []string{"accounts.google.com", "client_id=test-id", "state=mystate"} {
		if !strings.Contains(u, want) {
			t.Fatalf("expected %q in %q", want, u)
		}
	}
}

func TestGitHubProvider_Name(t *testing.T) {
	if got := NewGitHubProvider("id", "secret", "http://localhost/cb").Name(); got != "github" {
		t.Fatalf("name = %q, want github", got)
	}
}

func TestGitHubProvider_AuthURL(t *testing.T) {
	u := NewGitHubProvider("test-id", "secret", "http://localhost/cb").AuthURL("mystate")
	for _, want := range []string{"github.com/login/oauth/authorize", "client_id=test-id", "state=mystate"} {
		if !strings.Contains(u, want) {
			t.Fatalf("expected %q in %q", want, u)
		}
	}
}

func newHangServer(t *testing.T, sleep time.Duration) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(sleep):
			w.WriteHeader(http.StatusOK)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestProviders_TimeoutOnSlowTokenEndpoint(t *testing.T) {
	hang, client := newHangServer(t, time.Second), newOIDCTestHTTPClient(t)
	client.Timeout = 200 * time.Millisecond
	g := NewGoogleProvider("cid", "csec", "http://localhost/cb")
	g.tokenEndpoint, g.userInfoEndpoint, g.httpClient = hang.URL, hang.URL, client
	gh := NewGitHubProvider("cid", "csec", "http://localhost/cb")
	gh.tokenEndpoint, gh.userInfoEndpoint, gh.httpClient = hang.URL, hang.URL, client

	for _, tc := range []struct {
		name string
		p    interface {
			ExchangeCode(context.Context, string) (*OAuth2Token, error)
		}
	}{{"GoogleProvider", g}, {"GitHubProvider", gh}} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			if _, err := tc.p.ExchangeCode(context.Background(), "fake-code"); err == nil {
				t.Fatal("expected error from hanging endpoint")
			}
			if elapsed := time.Since(start); elapsed > time.Second {
				t.Fatalf("ExchangeCode took %v — must time out near 200ms", elapsed)
			}
		})
	}
}

func TestOAuthProviders_DefaultClientHasTimeout(t *testing.T) {
	if g := NewGoogleProvider("a", "b", "c"); g.httpClient == nil || g.httpClient.Timeout == 0 {
		t.Fatal("GoogleProvider.httpClient has no default timeout")
	}
	if gh := NewGitHubProvider("a", "b", "c"); gh.httpClient == nil || gh.httpClient.Timeout == 0 {
		t.Fatal("GitHubProvider.httpClient has no default timeout")
	}
}

func TestGitHubProvider_FallsBackToUserEmailsForHiddenPrimary(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/user", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{"id": 42, "login": "alice", "email": "", "name": "Alice", "avatar_url": "https://example.com/a.png"})
	})
	mux.HandleFunc("/user/emails", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, []map[string]any{
			{"email": "alice+other@example.com", "primary": false, "verified": true},
			{"email": "alice@example.com", "primary": true, "verified": true},
			{"email": "bogus@example.com", "primary": false, "verified": false},
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	prov := NewGitHubProvider("cid", "csec", "http://localhost/cb")
	prov.userInfoEndpoint, prov.httpClient = srv.URL+"/user", newOIDCTestHTTPClient(t)
	if info := oauthVal(prov.FetchUserInfo(context.Background(), "fake-token"))(t); info.Email != "alice@example.com" {
		t.Fatalf("email = %q, want alice@example.com", info.Email)
	}
}

func TestOAuth_StableUserAcrossEmailChange(t *testing.T) {
	store := newLinkingUserStore()
	prov := &stubOAuthProvider{name: "stub", userInfo: &OAuth2UserInfo{ID: "ext-1", Email: "first@example.com", Provider: "stub"}}
	rig := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) { c.SessionTTL = time.Hour; c.SessionCookie = "session_id" }),
		rigUserStore(store), rigPlugins(NewOAuth2Plugin(OAuth2Config{Providers: map[string]OAuth2Provider{"stub": prov}, StateSecret: "test-secret-state-01"})))

	wantCode(t, runCallback(t, rig.mgr, rig.router, "stub"), http.StatusFound)
	if store.createCalls != 1 || store.linkCalls != 1 {
		t.Fatalf("first login: creates=%d links=%d, want 1/1", store.createCalls, store.linkCalls)
	}
	prov.userInfo = &OAuth2UserInfo{ID: "ext-1", Email: "second@example.com", Provider: "stub"}
	wantCode(t, runCallback(t, rig.mgr, rig.router, "stub"), http.StatusFound)
	if store.createCalls != 1 {
		t.Fatalf("created second user on provider+id match: %d creates", store.createCalls)
	}
}

func TestOAuth_RefusesEmailCollisionWithExistingAccount(t *testing.T) {
	store := newLinkingUserStore()
	store.preExistingUser("victim@example.com")
	prov := &stubOAuthProvider{name: "stub", userInfo: &OAuth2UserInfo{ID: "attacker-id", Email: "victim@example.com", Provider: "stub", EmailVerified: true}}
	rig := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) { c.SessionTTL = time.Hour; c.SessionCookie = "session_id" }),
		rigUserStore(store), rigPlugins(NewOAuth2Plugin(OAuth2Config{Providers: map[string]OAuth2Provider{"stub": prov}, StateSecret: "test-secret-state-01"})))

	wantCode(t, runCallback(t, rig.mgr, rig.router, "stub"), http.StatusConflict)
	if store.linkCalls != 0 || store.createCalls != 0 {
		t.Fatalf("collision modified store: links=%d creates=%d", store.linkCalls, store.createCalls)
	}
}

func TestOAuthCallbackNeedsBrowserBinding(t *testing.T) {
	mgr, _ := newOAuth2Manager(t, &mockProvider{
		name: "mock", tokenResp: &OAuth2Token{AccessToken: "tok"},
		userResp: &OAuth2UserInfo{ID: "attacker-1", Email: "attacker@evil.example"},
	})
	r := mountOAuth2Routes(mgr)
	w := serveReq(r, http.MethodGet, "/auth/oauth/mock", nil)
	wantCode(t, w, http.StatusFound)
	loc := oauthVal(url.Parse(w.Header().Get("Location")))(t)
	cw := serveReq(r, http.MethodGet, "/auth/oauth/mock/callback?state="+url.QueryEscape(loc.Query().Get("state"))+"&code=abc", nil)
	if ck := findCookie(cw, "session_id"); ck != nil && ck.Value != "" {
		t.Fatal("SECURITY: [csrf] replayed callback logged a different browser in")
	}
	if cw.Code == http.StatusFound || cw.Code == http.StatusOK {
		t.Errorf("SECURITY: [csrf] callback accepted state without browser binding (%d)", cw.Code)
	}
}

func TestOAuthCallbackSameBrowserSucceeds(t *testing.T) {
	mgr, _ := newOAuth2Manager(t, &mockProvider{
		name: "mock", tokenResp: &OAuth2Token{AccessToken: "tok"},
		userResp: &OAuth2UserInfo{ID: "u-1", Email: "alice@example.com"},
	})
	r := mountOAuth2Routes(mgr)
	w := serveReq(r, http.MethodGet, "/auth/oauth/mock", nil)
	loc, _ := url.Parse(w.Header().Get("Location"))
	cw := serveReq(r, http.MethodGet, "/auth/oauth/mock/callback?state="+url.QueryEscape(loc.Query().Get("state"))+"&code=abc", nil,
		withCookies(w.Result().Cookies()...))
	if ck := findCookie(cw, "session_id"); ck == nil || ck.Value == "" {
		t.Fatalf("same browser refused at callback (%d: %s)", cw.Code, cw.Body.String())
	}
}

// ─── Authenticated link flow tests ──────────────────────────────────────────

func TestOAuth2State_RoundTripsBoundUserID(t *testing.T) {
	p := NewOAuth2Plugin(OAuth2Config{Providers: map[string]OAuth2Provider{"mock": &stubOAuthProvider{name: "mock"}}, StateSecret: "k123456789abcdefg"})
	if uid, ok := p.validateAndConsumeState(mustGenState(t, p, "mock", ""), "mock"); !ok || uid != "" {
		t.Fatalf("login state: uid=%q ok=%v", uid, ok)
	}
	if uid, ok := p.validateAndConsumeState(mustGenState(t, p, "mock", "user-77"), "mock"); !ok || uid != "user-77" {
		t.Fatalf("link state: uid=%q ok=%v", uid, ok)
	}
}

func TestOAuth_AuthenticatedLinkBindsProviderToProvenUser(t *testing.T) {
	plugin, r, store, mgr := linkFixture(t, &OAuth2UserInfo{ID: "prov-id-1", Email: "owner@example.com", Provider: "stub", EmailVerified: true})
	owner := store.preExistingUser("owner@example.com")
	sess := oauthVal(mgr.SessionStore().Create(context.Background(), owner.GetID(), time.Hour))(t)
	wantCode(t, linkCallbackReq(t, plugin, r, owner.GetID(), sess.Token), http.StatusFound)
	if store.linkCalls != 1 {
		t.Fatalf("linkCalls = %d, want 1", store.linkCalls)
	}
}

func TestOAuth_AuthenticatedLinkRefusesSessionMismatch(t *testing.T) {
	plugin, r, store, mgr := linkFixture(t, &OAuth2UserInfo{ID: "prov-id-2", Email: "a@example.com", Provider: "stub", EmailVerified: true})
	userA, userB := store.preExistingUser("a@example.com"), store.preExistingUser("b@example.com")
	sessB := oauthVal(mgr.SessionStore().Create(context.Background(), userB.GetID(), time.Hour))(t)
	wantCode(t, linkCallbackReq(t, plugin, r, userA.GetID(), sessB.Token), http.StatusForbidden)
	if store.linkCalls != 0 {
		t.Fatalf("linked on session mismatch: %d", store.linkCalls)
	}
}

func TestOAuth_AuthenticatedLinkRequiresSession(t *testing.T) {
	plugin, r, store, _ := linkFixture(t, &OAuth2UserInfo{ID: "prov-id-3", Email: "c@example.com", Provider: "stub", EmailVerified: true})
	owner := store.preExistingUser("c@example.com")
	wantCode(t, linkCallbackReq(t, plugin, r, owner.GetID(), ""), http.StatusUnauthorized)
	if store.linkCalls != 0 {
		t.Fatalf("linked without session: %d", store.linkCalls)
	}
}

func TestOAuthLinkRefusesBoundIdentity(t *testing.T) {
	store := newLinkingUserStore()
	plugin := NewOAuth2Plugin(OAuth2Config{
		Providers: map[string]OAuth2Provider{"stub": &stubOAuthProvider{
			name: "stub", userInfo: &OAuth2UserInfo{ID: "prov-taken", Email: "mallory@example.com", EmailVerified: true},
		}},
		StateSecret: "test-secret-state-01",
	})
	rig := newAuthRig(t, rigProd(), rigAudit(),
		rigConfig(func(c *AuthConfig) { c.SessionTTL = time.Hour; c.SessionCookie = "session_id" }),
		rigUserStore(store), rigPlugins(plugin),
	)
	victim := store.preExistingUser("victim@example.com")
	oauthOK(t, store.LinkOAuth(context.Background(), victim.GetID(), "stub", "prov-taken"))
	linksBefore := store.linkCalls
	mallory := store.preExistingUser("mallory@example.com")
	sess, _ := rig.mintSession(mallory.GetID())

	wantCode(t, linkCallbackReq(t, plugin, rig.router, mallory.GetID(), sess.Token), http.StatusConflict)
	if store.linkCalls != linksBefore {
		t.Fatalf("SECURITY: [oauth-link-theft] LinkOAuth calls went %d -> %d", linksBefore, store.linkCalls)
	}
	if owner := oauthVal(store.FindByOAuth(context.Background(), "stub", "prov-taken"))(t); owner.GetID() != victim.GetID() {
		t.Fatalf("SECURITY: [oauth-link-theft] victim binding disturbed: %v", owner)
	}
	ev, ok := rig.audit.find("oauth.refused")
	if !ok || ev.Meta["reason"] != "provider_already_linked" {
		t.Fatalf("SECURITY: [oauth-link-theft] audit = (%+v, %v), want provider_already_linked", ev, ok)
	}
}

// ─── Cross-site landing hop & browser sign-in tests ─────────────────────────

func landingApp(t *testing.T, authURLFmt string) *router.Router {
	t.Helper()
	provider := &mockProvider{
		name: "mock", tokenResp: &OAuth2Token{AccessToken: "at"},
		userResp: &OAuth2UserInfo{ID: "idp-1", Email: "new@example.com", EmailVerified: true}, authURLFmt: authURLFmt,
	}
	rig := newAuthRig(t, rigNoInit(), rigUserStore(newLinkingUserStore()),
		rigPlugins(NewOAuth2Plugin(OAuth2Config{Providers: map[string]OAuth2Provider{"mock": provider}, StateSecret: "test-secret-key-state"})))
	oauthOK(t, rig.mgr.Init(nil))
	t.Cleanup(func() { _ = rig.mgr.OnStop(context.Background()) })
	r := router.New()
	r.Use(SessionMiddleware(rig.mgr))
	rig.mgr.RegisterRoutes(r)
	r.Get("/{$}", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		who := "anonymous"
		if GetCurrentUser(req.Context()) != nil {
			who = "signed-in"
		}
		_, _ = io.WriteString(w, `<!doctype html><title>home</title><p id="who">`+who+`</p><a id="login" href="/auth/oauth/mock">sign in</a>`)
	}))
	return r
}

func startedFlow(t *testing.T, r *router.Router) *http.Request {
	t.Helper()
	rec := serveReq(r, http.MethodGet, "/auth/oauth/mock", nil)
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || loc.Query().Get("state") == "" {
		t.Fatalf("no state in redirect %q (%d)", rec.Header().Get("Location"), rec.Code)
	}
	req := httptest.NewRequest(http.MethodGet, "/auth/oauth/mock/callback?code=c1&state="+url.QueryEscape(loc.Query().Get("state")), nil)
	for _, c := range rec.Result().Cookies() {
		req.AddCookie(c)
	}
	return req
}

func TestOAuthCrossSiteCallbackHopsToLanding(t *testing.T) {
	r := landingApp(t, "https://idp.example/authorize?state=%s")
	req := startedFlow(t, r)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	wantCode(t, rec, http.StatusOK)
	if got := rec.Header().Get("Refresh"); got != "0;url=/" {
		t.Fatalf("Refresh = %q, want 0;url=/", got)
	}
	if s := mustCookie(t, rec, "session_id"); s.Value == "" || s.SameSite != http.SameSiteStrictMode {
		t.Fatalf("session cookie = %+v, want non-empty Strict", s)
	}
	if !strings.Contains(rec.Body.String(), `href="/"`) {
		t.Fatalf("hop page missing continue link:\n%s", rec.Body.String())
	}
}

func TestOAuthCallbackHopsWithoutFetchMeta(t *testing.T) {
	r := landingApp(t, "https://idp.example/authorize?state=%s")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, startedFlow(t, r))
	if rec.Code != http.StatusOK || rec.Header().Get("Refresh") != "0;url=/" {
		t.Fatalf("got %d Refresh %q, want 200 hop", rec.Code, rec.Header().Get("Refresh"))
	}
	if ck := findCookie(rec, "session_id"); ck == nil || ck.Value == "" {
		t.Fatal("hop page set no session cookie")
	}
}

func TestOAuthSameOriginCallbackRedirects(t *testing.T) {
	r := landingApp(t, "https://idp.example/authorize?state=%s")
	req := startedFlow(t, r)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/" {
		t.Fatalf("got %d Location %q, want 302 to /", rec.Code, rec.Header().Get("Location"))
	}
}

func TestOAuthSignInLandsSignedIn(t *testing.T) {
	browser := chromedptest.BrowserPath(t)
	var appPort string
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		back := "http://localhost:" + appPort + "/auth/oauth/mock/callback?code=c1&state=" + url.QueryEscape(req.URL.Query().Get("state"))
		fmt.Fprintf(w, `<!doctype html><title>provider</title><a id="approve" href="%s">approve</a>`, back)
	}))
	t.Cleanup(idp.Close)
	app := httptest.NewServer(landingApp(t, idp.URL+"/authorize?state=%s"))
	t.Cleanup(app.Close)
	_, appPort, err := net.SplitHostPort(strings.TrimPrefix(app.URL, "http://"))
	oauthOK(t, err)

	ctx, cancel := context.WithTimeout(chromedptest.Context(t, chromedptest.AllocatorOptions(chromedp.ExecPath(browser))), 40*time.Second)
	defer cancel()
	var landed string
	oauthOK(t, chromedp.Do(ctx,
		chromedp.Navigate("http://localhost:"+appPort+"/"),
		chromedp.Click(chromedp.ID(`login`)),
		chromedp.WaitVisible(chromedp.ID(`approve`)),
		chromedp.Click(chromedp.ID(`approve`)),
		chromedp.WaitVisible(chromedp.ID(`who`)),
		chromedptest.Into(&landed, chromedp.Text(chromedp.ID(`who`))),
	))
	if landed != "signed-in" {
		t.Fatalf("landed rendered %q, want signed-in", landed)
	}
}

// ─── OAuth rules & 2FA URL tests ────────────────────────────────────────────

func TestOAuthTokenWrongKeyFailsToOpen(t *testing.T) {
	db := sqltest.OpenMemory(t)
	a := oauthVal(NewSQLOAuthTokenStore(db, SQLOAuthTokenStoreConfig{EncryptionKey: []byte("key-one")}))(t)
	oauthSaveTok(t, a, OAuthTokenRecord{UserID: "u1", Provider: "google", AccessToken: "acc"})
	b := oauthVal(NewSQLOAuthTokenStore(db, SQLOAuthTokenStoreConfig{EncryptionKey: []byte("key-two")}))(t)
	if rec, err := b.Get(context.Background(), "u1", "google"); err == nil {
		t.Errorf("row sealed under another key opened: %+v", rec)
	}
}

func TestOIDCEcPointOffCurveRejected(t *testing.T) {
	zero := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	if _, err := buildECKey("P-256", zero, zero); err == nil {
		t.Error("off-curve P-256 point accepted")
	}
}

func TestGitHubPublicEmailUnconfirmedIsUnverified(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/user", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{"id": 42, "email": "alice@example.com"})
	})
	mux.HandleFunc("/user/emails", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "down", http.StatusInternalServerError) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	prov := NewGitHubProvider("cid", "csec", "http://localhost/cb")
	prov.userInfoEndpoint, prov.httpClient = srv.URL+"/user", newOIDCTestHTTPClient(t)
	if info := oauthVal(prov.FetchUserInfo(context.Background(), "tok"))(t); info.Email != "alice@example.com" || info.EmailVerified {
		t.Errorf("unconfirmed public email = %q verified=%v, want kept & unverified", info.Email, info.EmailVerified)
	}
}

func TestOAuthInitRequiresTwoFactorURLWith2FA(t *testing.T) {
	for i, ps := range [][]AuthPlugin{
		{NewTwoFAPlugin(TwoFAConfig{}), NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-01"})},
		{NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-01"}), NewTwoFAPlugin(TwoFAConfig{})},
	} {
		rig := newAuthRig(t, rigProd(), rigNoInit(), rigPlugins(ps...))
		if err := rig.mgr.Init(nil); err == nil || !strings.Contains(err.Error(), "TwoFactorURL") {
			t.Errorf("order %d: Init = %v, want TwoFactorURL refusal", i, err)
		}
	}
}

func TestOAuthPendingSignInGoesToTwoFactorURL(t *testing.T) {
	ctx := context.Background()
	twofa := NewTwoFAPlugin(TwoFAConfig{})
	prov := &mockProvider{name: "mock", tokenResp: &OAuth2Token{AccessToken: "a"}, userResp: &OAuth2UserInfo{ID: "ext-1", Email: "two@example.com", EmailVerified: true}}
	rig := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) { c.SessionTTL = time.Hour; c.SessionCookie = "session_id" }),
		rigPlugins(twofa, NewOAuth2Plugin(OAuth2Config{Providers: map[string]OAuth2Provider{"mock": prov}, StateSecret: "test-state-secret-01", TwoFactorURL: "/sign-in/code"})))
	u := oauthVal(rig.users.CreateUser(ctx, "two@example.com", "h", []string{"user"}))(t)
	oauthOK(t, rig.users.LinkOAuth(ctx, u.GetID(), "mock", "ext-1"))
	oauthOK(t, twofa.store.SetTwoFA(ctx, u.GetID(), &TwoFAState{Secret: "S", Enabled: true}))
	w := runRedirectCallback(t, rig.router, "mock", "c")
	wantCode(t, w, http.StatusFound)
	if got := w.Header().Get("Location"); got != "/sign-in/code" {
		t.Errorf("Location = %q, want /sign-in/code", got)
	}
}

// ─── OAuth state replay store tests ─────────────────────────────────────────

func mustConsume(t *testing.T, s OAuthStateStore, nonce string, exp time.Time) {
	t.Helper()
	if ok, err := s.Consume(context.Background(), nonce, exp); !ok || err != nil {
		t.Fatalf("Consume(%q) = (%v, %v), want (true, nil)", nonce, ok, err)
	}
}

func mustRejectConsume(t *testing.T, s OAuthStateStore, nonce string, exp time.Time) {
	t.Helper()
	if ok, err := s.Consume(context.Background(), nonce, exp); ok || err != nil {
		t.Fatalf("Consume(%q) = (%v, %v), want (false, nil)", nonce, ok, err)
	}
}

func mustUsed(t *testing.T, s OAuthStateStore, nonce string) {
	t.Helper()
	if used, err := s.Used(context.Background(), nonce); !used || err != nil {
		t.Fatalf("Used(%q) = (%v, %v), want (true, nil)", nonce, used, err)
	}
}

func mustUnused(t *testing.T, s OAuthStateStore, nonce string) {
	t.Helper()
	if used, err := s.Used(context.Background(), nonce); used || err != nil {
		t.Fatalf("Used(%q) = (%v, %v), want (false, nil)", nonce, used, err)
	}
}

func TestOAuthStateExpiryDuringSQLWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, mock, err := sqlmock.New()
		oauthOK(t, err)
		defer db.Close()
		store := &SQLOAuthStateStore{sqlTable: sqlTable{db: db, table: "replays"}}
		store.dialect.set(migrate.DialectSQLite)
		mock.ExpectQuery("INSERT INTO").WillDelayFor(time.Second).WillReturnRows(sqlmock.NewRows([]string{"live"}).AddRow(true))
		mock.ExpectExec("DELETE FROM").WillReturnResult(sqlmock.NewResult(0, 0))
		if ok, err := store.Consume(t.Context(), "delayed", time.Now().Add(time.Second)); ok || err != nil {
			t.Fatalf("SQL write completed at expiry: %v, %v", ok, err)
		}
		oauthOK(t, mock.ExpectationsWereMet())
	})
}

type delayedOAuthStates struct{}

func (delayedOAuthStates) Used(context.Context, string) (bool, error) {
	time.Sleep(time.Second)
	return false, nil
}
func (delayedOAuthStates) Consume(_ context.Context, _ string, expiry time.Time) (bool, error) {
	time.Sleep(time.Until(expiry))
	return true, nil
}

func TestOAuthStateExpiryDuringCustomConsume(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-01", StateStore: delayedOAuthStates{}})
		state := mustGenState(t, p, "mock", "")
		time.Sleep(stateTTL - time.Second)
		if _, ok := p.validateAndConsumeState(state, "mock"); ok {
			t.Fatal("accepted state after custom store finished at expiry")
		}
		if _, _, _, ok := p.verifyState(state, "mock"); ok {
			t.Fatal("state at signed expiry still reached replay store")
		}
	})
}

func TestOAuthStateExpiryDuringLinkLookup(t *testing.T) {
	p, routes, _, _ := linkFixture(t, &OAuth2UserInfo{Provider: "stub"})
	p.stateStore = delayedOAuthStates{}
	synctest.Test(t, func(t *testing.T) {
		state := mustGenState(t, p, "stub", "user")
		time.Sleep(stateTTL - time.Second)
		req := oauthCallbackReq("/auth/oauth/stub/callback?code=c&state="+state, state)
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		w, start := httptest.NewRecorder(), time.Now()
		routes.ServeHTTP(w, req)
		if time.Since(start) != time.Second {
			t.Fatal("callback did not reach delayed link lookup")
		}
		wantErrReason(t, w, http.StatusBadRequest, reasonInvalidOrExpiredState.Code())
	})
}

func TestOAuthReplayShapeBeforeInit(t *testing.T) {
	db, mock, err := sqlmock.New()
	oauthOK(t, err)
	defer db.Close()
	m := New(AuthConfig{JWTSecret: "test-secret", UserStore: NewEntityUserStore(db, "users")})
	m.SetSessionStore(stubDurableSessions{m.SessionStore()})
	m.Use(NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-01"}))
	if got := storeFindings(m.CheckDeployShape(framework.DeployShape{Replicas: 2, ScaleToZero: true})); len(got) != 0 {
		t.Fatalf("automatic SQL replay reported as memory before Init: %+v", got)
	}
	m.Use(NewTwoFAPlugin(TwoFAConfig{}))
	got := storeFindings(m.CheckDeployShape(framework.DeployShape{Replicas: 2}))
	if len(got) != 1 || !got[0].Refuse || !strings.Contains(got[0].Problem, "2FA enrollments") {
		t.Fatalf("automatic SQL replay hid sibling memory store: %+v", got)
	}
	oauthOK(t, mock.ExpectationsWereMet())
}

func TestOAuthSeparateSQLiteReplayShape(t *testing.T) {
	db := oauthVal(sql.Open("sqlite3", filepath.Join(t.TempDir(), "replay.sqlite")))(t)
	defer db.Close()
	m := New(AuthConfig{JWTSecret: "test-secret", UserStore: NewEntityUserStore(sqltest.OpenMemory(t), "users")})
	m.SetSessionStore(stubDurableSessions{m.SessionStore()})
	m.Use(NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-01", StateStore: mustSQLStateStore(t, db)}))
	for _, shape := range []framework.DeployShape{{Replicas: 2}, {Disk: framework.DiskEphemeral}} {
		if got := storeFindings(m.CheckDeployShape(shape)); len(got) != 1 || !got[0].Refuse || !strings.Contains(got[0].Problem, "SQLite") {
			t.Errorf("separate SQLite replay on %+v: %+v", shape, got)
		}
	}
	if got := storeFindings(m.CheckDeployShape(framework.DeployShape{Replicas: 1, ScaleToZero: true})); len(got) != 0 {
		t.Fatalf("persistent SQLite on 1 replica: %+v", got)
	}
}

func TestOAuthStateReplaySurvivesDatabaseReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "oauth.sqlite")
	open := func() (*sql.DB, *SQLOAuthStateStore) {
		db := oauthVal(sql.Open("sqlite3", path))(t)
		t.Cleanup(func() { db.Close() })
		return db, mustSQLStateStore(t, db)
	}
	db, first := open()
	mustConsume(t, first, "state-nonce", time.Now().Add(stateTTL))
	var stored string
	if err := db.QueryRow("SELECT nonce_hash FROM oauth_state_replays").Scan(&stored); err != nil || stored == "state-nonce" {
		t.Fatalf("stored digest = %q, %v", stored, err)
	}
	oauthOK(t, db.Close())
	_, restarted := open()
	mustRejectConsume(t, restarted, "state-nonce", time.Now().Add(stateTTL))
	mustUsed(t, restarted, "state-nonce")
}

func TestOAuthStateConsumedOnceAcrossReplicas(t *testing.T) {
	store := mustSQLStateStore(t, sqltest.OpenMemory(t))
	first := NewOAuth2Plugin(OAuth2Config{StateSecret: "shared-state-key-01", StateStore: store})
	second := NewOAuth2Plugin(OAuth2Config{StateSecret: "shared-state-key-01", StateStore: store})
	state := mustGenState(t, first, "mock", "")
	var accepted atomic.Int32
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, ok := []*OAuth2Plugin{first, second}[i%2].validateAndConsumeState(state, "mock"); ok {
				accepted.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if got := accepted.Load(); got != 1 {
		t.Fatalf("replicas accepted state %d times", got)
	}
}

type unavailableOAuthStates struct{}

func (unavailableOAuthStates) Consume(context.Context, string, time.Time) (bool, error) {
	return false, errors.New("replay store unavailable")
}
func (unavailableOAuthStates) Used(context.Context, string) (bool, error) {
	return false, errors.New("replay store unavailable")
}

func TestOAuthStateStoreFailsClosedAtCallback(t *testing.T) {
	mgr, _ := newOAuth2Manager(t, &mockProvider{name: "mock"})
	p, _ := PluginAs[*OAuth2Plugin](mgr, "oauth2")
	p.stateStore = unavailableOAuthStates{}
	state := mustGenState(t, p, "mock", "")
	w := httptest.NewRecorder()
	mountOAuth2Routes(mgr).ServeHTTP(w, oauthCallbackReq("/auth/oauth/mock/callback?code=c&state="+state, state))
	wantErrReason(t, w, http.StatusBadRequest, reasonInvalidOrExpiredState.Code())
	if p.stateUnspent("nonce") {
		t.Fatal("unavailable replay store allowed a link-flow hop")
	}
}

type linkLookupFailure struct {
	OAuth2Provider
	lookups, consumes, exchanges int
}

func (f *linkLookupFailure) Used(context.Context, string) (bool, error) {
	f.lookups++
	return false, errors.New("lookup unavailable")
}
func (f *linkLookupFailure) Consume(context.Context, string, time.Time) (bool, error) {
	f.consumes++
	return true, nil
}
func (f *linkLookupFailure) ExchangeCode(context.Context, string) (*OAuth2Token, error) {
	f.exchanges++
	return nil, errors.New("unexpected code exchange")
}

func TestOAuthLinkLookupFailureStopsCallback(t *testing.T) {
	p, routes, _, _ := linkFixture(t, &OAuth2UserInfo{Provider: "stub"})
	f := &linkLookupFailure{OAuth2Provider: p.providers["stub"]}
	p.stateStore, p.providers["stub"] = f, f
	state := mustGenState(t, p, "stub", "user")
	req := oauthCallbackReq("/auth/oauth/stub/callback?code=c&state="+state, state)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	w := httptest.NewRecorder()
	routes.ServeHTTP(w, req)
	if f.lookups != 1 || f.consumes != 0 || f.exchanges != 0 {
		t.Fatalf("lookup failure: lookups=%d consumes=%d exchanges=%d", f.lookups, f.consumes, f.exchanges)
	}
	wantErrReason(t, w, http.StatusBadRequest, reasonInvalidOrExpiredState.Code())
}

func TestOAuthMemoryReplayStoreFailsClosedAtCapacity(t *testing.T) {
	p := NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-01"})
	state := mustGenState(t, p, "mock", "")
	if _, ok := p.validateAndConsumeState(state, "mock"); !ok {
		t.Fatal("first state refused")
	}
	for i := 0; len(p.usedNonces) < nonceMaxEntries; i++ {
		p.usedNonces[time.Unix(int64(i), 0).String()] = time.Now().Add(stateTTL)
	}
	if _, ok := p.validateAndConsumeState(mustGenState(t, p, "mock", ""), "mock"); ok {
		t.Fatal("memory fallback admitted state past hard cap")
	}
	if _, ok := p.validateAndConsumeState(state, "mock"); ok {
		t.Fatal("memory capacity pressure forgot consumed state")
	}
}

func TestOAuthEntityUserStoreSuppliesDurableState(t *testing.T) {
	p := NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-01"})
	_ = newAuthRig(t, rigProd(), rigUserStore(NewEntityUserStore(sqltest.OpenMemory(t), "users")), rigPlugins(p))
	if _, ok := p.stateStore.(*SQLOAuthStateStore); !ok {
		t.Fatalf("automatic replay backend = %T", p.stateStore)
	}
	if stores := p.memoryStores(); len(stores) != 0 {
		t.Fatalf("SQL replay described as in-memory: %v", stores)
	}
	if got := p.CheckDeployShape(framework.DeployShape{Replicas: 2, ScaleToZero: true, Disk: framework.DiskEphemeral}); len(got) != 2 || !got[0].Refuse || got[1].Refuse {
		t.Fatalf("automatic in-memory SQLite findings = %+v", got)
	}
}

func TestOAuthStateStoreValidationAndFailures(t *testing.T) {
	db := sqltest.OpenMemory(t)
	for _, name := range []string{"bad-name", strings.Repeat("x", query.MaxIdentBytes+1)} {
		if _, err := NewSQLOAuthStateStore(db, name); err == nil {
			t.Fatalf("invalid table %q accepted", name)
		}
	}
	if _, err := NewSQLOAuthStateStore(nil); err == nil {
		t.Fatal("nil replay db accepted")
	}
	mustSQLStateStore(t, db)
	oauthOK(t, db.Close())
	if _, err := NewSQLOAuthStateStore(db); err == nil {
		t.Fatal("closed db accepted by constructor")
	}
}

func TestOAuthStateStoreRefusesExpiredAndUnavailable(t *testing.T) {
	db := sqltest.OpenMemory(t)
	store := mustSQLStateStore(t, db)
	mustRejectConsume(t, store, "expired", time.Now().Add(-time.Second))
	mustRejectConsume(t, store, "", time.Now().Add(stateTTL))
	mustUnused(t, store, "unknown")
	oauthOK(t, db.Close())
	if ok, err := store.Consume(context.Background(), "live", time.Now().Add(stateTTL)); ok || err == nil {
		t.Fatalf("closed db Consume = %v, %v", ok, err)
	}
	if used, err := store.Used(context.Background(), "live"); used || err == nil {
		t.Fatalf("closed db Used = %v, %v", used, err)
	}
}

func TestOAuthStateSweepRetainsLiveReplayRecords(t *testing.T) {
	db := sqltest.OpenMemory(t)
	store := mustSQLStateStore(t, db)
	mustConsume(t, store, "consumed-live", time.Now().Add(stateTTL))
	_, err := db.Exec(`INSERT INTO oauth_state_replays VALUES ($1, $2)`, sha256hex("expired"), time.Now().Add(-time.Minute).Unix())
	oauthOK(t, err)
	mustConsume(t, store, "between-sweeps", time.Now().Add(stateTTL))
	mustUsed(t, store, "expired")
	store.lastSweep = time.Time{}
	mustConsume(t, store, "next-state", time.Now().Add(stateTTL))
	mustUnused(t, store, "expired")
	mustRejectConsume(t, store, "consumed-live", time.Now().Add(stateTTL))
}

func TestOAuthStateStoreQualifiedUserTable(t *testing.T) {
	db := sqltest.OpenMemory(t)
	_, err := db.Exec(`ATTACH DATABASE $1 AS tenant`, filepath.Join(t.TempDir(), "tenant.sqlite"))
	oauthOK(t, err)
	store := oauthVal(NewEntityUserStore(db, "tenant.users").oauthStateStore())(t)
	mustConsume(t, store, "schema-nonce", time.Now().Add(stateTTL))
	var records int
	if err := db.QueryRow(`SELECT count(*) FROM tenant.users_oauth_state_replays`).Scan(&records); err != nil || records != 1 {
		t.Fatalf("replay records = %d, %v", records, err)
	}
	p := NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-01", StateStore: store})
	if got := p.CheckDeployShape(framework.DeployShape{Disk: framework.DiskEphemeral}); len(got) != 1 || !got[0].Refuse {
		t.Fatalf("replay file attached to memory db: %+v", got)
	}
}

func TestOAuthInitChecksReplayStoreWithoutUserStore(t *testing.T) {
	p := NewOAuth2Plugin(OAuth2Config{})
	if err := p.Init(New(AuthConfig{JWTSecret: "test-secret"})); err == nil || !strings.Contains(err.Error(), "StateStore") {
		t.Fatalf("Init = %v, want StateStore error", err)
	}
}

func TestOAuthCachedRefusalsSkipDurableCalls(t *testing.T) {
	store := &linkLookupFailure{}
	p := NewOAuth2Plugin(OAuth2Config{StateStore: store})
	expiry := time.Now().Add(stateTTL)
	if !p.consumeNonce("first", expiry) || store.consumes != 1 {
		t.Fatal("fresh nonce did not reach durable store")
	}
	if p.stateUnspent("first") || p.consumeNonce("first", expiry) || store.lookups != 0 || store.consumes != 1 {
		t.Fatalf("known nonce reached durable store: lookups=%d consumes=%d", store.lookups, store.consumes)
	}
}

func TestOAuthRejectsTypedNilReplayStore(t *testing.T) {
	var store *SQLOAuthStateStore
	rig := newAuthRig(t, rigProd(), rigNoInit(), rigUserStore(NewEntityUserStore(sqltest.OpenMemory(t), "users")),
		rigPlugins(NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-01", StateStore: store})))
	if err := rig.mgr.Init(nil); err == nil || !strings.Contains(err.Error(), "OAuth2Config.StateStore") {
		t.Fatalf("Init = %v, want config error", err)
	}
}

func TestOAuthConfiguredReplayStoreTakesPrecedence(t *testing.T) {
	db := sqltest.OpenMemory(t)
	store := mustSQLStateStore(t, db, "shared_replays")
	p := NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-01", StateStore: store})
	_ = newAuthRig(t, rigProd(), rigUserStore(NewEntityUserStore(db, "users")), rigPlugins(p))
	state := mustGenState(t, p, "mock", "")
	if _, accepted := p.validateAndConsumeState(state, "mock"); !accepted {
		t.Fatal("configured replay store refused first callback")
	}
	nonce, _, _ := strings.Cut(state, ".")
	mustUsed(t, store, nonce)
}

func TestOAuthMemoryReplayIsReportedOnReplicas(t *testing.T) {
	mgr := New(AuthConfig{JWTSecret: "test-secret", AllowInMemoryStores: true})
	mgr.Use(NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-01"}))
	findings := mgr.CheckDeployShape(framework.DeployShape{Replicas: 2})
	for _, f := range findings {
		if strings.Contains(f.Problem, "OAuth state replay nonces") && f.Refuse && strings.Contains(f.Fix, "NewSQLOAuthStateStore") {
			return
		}
	}
	t.Fatalf("memory replay not refused on replicas: %+v", findings)
}

type retryOAuthInit struct{ failed bool }

func (*retryOAuthInit) Name() string { return "retry-init" }
func (p *retryOAuthInit) Init(*AuthManager) error {
	if !p.failed {
		p.failed = true
		return errors.New("retry requested")
	}
	return nil
}

func TestOAuthRetryFollowsReplacementUserStore(t *testing.T) {
	first := sqltest.OpenMemory(t)
	p := NewOAuth2Plugin(OAuth2Config{})
	rig := newAuthRig(t, rigNoInit(), rigUserStore(NewEntityUserStore(first, "users")), rigPlugins(p, &retryOAuthInit{}))
	if err := rig.mgr.Init(nil); err == nil || !strings.Contains(err.Error(), "retry requested") {
		t.Fatalf("first init: %v", err)
	}
	oauthOK(t, first.Close())
	second := sqltest.OpenMemory(t)
	rig.mgr.SetUserStore(NewEntityUserStore(second, "users"))
	oauthOK(t, rig.mgr.Init(nil))
	if !p.consumeNonce("after-retry", time.Now().Add(stateTTL)) {
		t.Fatal("could not consume state after replacing user db")
	}
	var count int
	if err := second.QueryRow(`SELECT count(*) FROM users_oauth_state_replays`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("replacement replay table: rows=%d err=%v", count, err)
	}
}

func TestOAuthStateRejectsMissingColumnDefaults(t *testing.T) {
	check := func(t *testing.T, db *sql.DB) {
		for _, tc := range []struct {
			name, extra string
			valid       bool
		}{
			{"required", "TEXT NOT NULL", false},
			{"null_default", "TEXT NOT NULL DEFAULT NULL", false},
			{"literal_null", "TEXT NOT NULL DEFAULT 'null'", true},
			{"optional", "TEXT", true},
			{"defaulted", "TEXT NOT NULL DEFAULT 'ok'", true},
		} {
			_, err := db.Exec(`CREATE TABLE ` + tc.name + ` (nonce_hash TEXT PRIMARY KEY, expires_at BIGINT NOT NULL, extra ` + tc.extra + `)`)
			oauthOK(t, err)
			if _, err := NewSQLOAuthStateStore(db, tc.name); (err == nil) != tc.valid {
				t.Errorf("%s: err=%v, want valid=%t", tc.name, err, tc.valid)
			}
		}
	}
	t.Run("sqlite", func(t *testing.T) { check(t, sqltest.OpenMemory(t)) })
	t.Run("postgres", func(t *testing.T) { check(t, openPGForBattery(t)) })
}

func TestOAuthStateRequiresUniqueNonce(t *testing.T) {
	check := func(t *testing.T, db *sql.DB) {
		_, err := db.Exec(`CREATE TABLE replays (nonce_hash TEXT NOT NULL, expires_at BIGINT NOT NULL)`)
		oauthOK(t, err)
		if _, err := NewSQLOAuthStateStore(db, "replays"); err == nil {
			t.Fatal("accepted replay table without unique nonces")
		}
		_, err = db.Exec(`CREATE UNIQUE INDEX replays_nonce ON replays (nonce_hash)`)
		oauthOK(t, err)
		mustSQLStateStore(t, db, "replays")
	}
	t.Run("sqlite", func(t *testing.T) { check(t, sqltest.OpenMemory(t)) })
	t.Run("postgres", func(t *testing.T) { check(t, openPGForBattery(t)) })
}

func TestOAuthStatePostgresRejectsDeferredNonce(t *testing.T) {
	db := openPGForBattery(t)
	_, err := db.Exec(`CREATE TABLE replays (nonce_hash TEXT NOT NULL UNIQUE DEFERRABLE, expires_at BIGINT NOT NULL)`)
	oauthOK(t, err)
	if _, err := NewSQLOAuthStateStore(db, "replays"); err == nil {
		t.Fatal("accepted deferrable nonce key")
	}
	_, err = db.Exec(`CREATE TABLE compatible (nonce_hash TEXT PRIMARY KEY, expires_at BIGINT NOT NULL, extra TEXT UNIQUE DEFERRABLE)`)
	oauthOK(t, err)
	mustConsume(t, mustSQLStateStore(t, db, "compatible"), "live", time.Now().Add(stateTTL))
}

func mockPostgresReplayStore(t *testing.T) (*SQLOAuthStateStore, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	oauthOK(t, err)
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	mock.ExpectQuery(`SELECT version`).WillReturnRows(sqlmock.NewRows([]string{"version"}).AddRow("PostgreSQL 17"))
	mock.ExpectQuery(`SELECT pg_try_advisory_lock`).WillReturnRows(sqlmock.NewRows([]string{"held"}).AddRow(true))
	mock.ExpectExec(`CREATE TABLE IF NOT EXISTS "oauth_state_replays"`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`EXPLAIN INSERT INTO "oauth_state_replays"`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT attname FROM pg_attribute`).WillReturnRows(sqlmock.NewRows([]string{"attname"}))
	mock.ExpectQuery(`SELECT pg_advisory_unlock`).WillReturnRows(sqlmock.NewRows([]string{"released"}).AddRow(true))
	return mustSQLStateStore(t, db), mock
}

func TestOAuthStateSchemaUsesPostgresLock(t *testing.T) {
	store, mock := mockPostgresReplayStore(t)
	oauthOK(t, mock.ExpectationsWereMet())
	p := NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-01", StateStore: store})
	if got := p.CheckDeployShape(framework.DeployShape{Replicas: 2, Disk: framework.DiskEphemeral}); len(got) != 0 {
		t.Fatalf("shared PostgreSQL refused: %+v", got)
	}
}

func TestOAuthStateExpiryUsesAuthoritativeDBClock(t *testing.T) {
	t.Run("sqlite", testOAuthStateDBClockSQLite)
	t.Run("postgres", testOAuthStateDBClockPostgres)
}

func testOAuthStateDBClockSQLite(t *testing.T) {
	db := sqltest.OpenMemory(t)
	store := mustSQLStateStore(t, db)
	var dbNow int64
	oauthOK(t, db.QueryRow(`SELECT CAST(strftime('%s', 'now') AS INTEGER)`).Scan(&dbNow))
	atBoundary := time.Unix(dbNow, 0)
	_, err := db.Exec(`INSERT INTO oauth_state_replays (nonce_hash, expires_at) VALUES ($1, $2)`, sha256hex("boundary"), atBoundary.Unix())
	oauthOK(t, err)
	store.lastSweep = time.Time{}
	mustConsume(t, store, "trigger-live", time.Unix(dbNow+600, 0))
	mustUnused(t, store, "boundary")
	mustRejectConsume(t, store, "boundary", atBoundary)
	mustUnused(t, store, "boundary")
}

func testOAuthStateDBClockPostgres(t *testing.T) {
	store, mock := mockPostgresReplayStore(t)
	exp := time.Now().Add(stateTTL)
	const dbClock = `CAST\(FLOOR\(EXTRACT\(EPOCH FROM clock_timestamp\(\)\)\) AS BIGINT\)`
	const insert = `INSERT INTO "oauth_state_replays" \(nonce_hash, expires_at\) SELECT \$1, \$2 WHERE \$2 > ` + dbClock + ` ON CONFLICT \(nonce_hash\) DO NOTHING RETURNING expires_at > ` + dbClock
	mock.ExpectQuery(insert).WithArgs(sha256hex("pg-nonce"), exp.Unix()).WillReturnRows(sqlmock.NewRows([]string{"live"}).AddRow(true))
	mock.ExpectExec(`DELETE FROM "oauth_state_replays" WHERE expires_at <= ` + dbClock).WillReturnResult(sqlmock.NewResult(0, 0))
	mustConsume(t, store, "pg-nonce", exp)
	mock.ExpectQuery(insert).WithArgs(sha256hex("late"), exp.Unix()).WillReturnRows(sqlmock.NewRows([]string{"live"}).AddRow(false))
	mustRejectConsume(t, store, "late", exp)
	oauthOK(t, mock.ExpectationsWereMet())
}

func TestOAuthStatePostgresExpiryAtInsert(t *testing.T) {
	db := openPGForBattery(t)
	store := mustSQLStateStore(t, db)
	_, err := db.Exec(`CREATE FUNCTION expire_at_write() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			NEW.expires_at := floor(extract(epoch FROM clock_timestamp()));
			RETURN NEW;
		END $$;
		CREATE TRIGGER expire_at_write BEFORE INSERT ON oauth_state_replays
		FOR EACH ROW EXECUTE FUNCTION expire_at_write()`)
	oauthOK(t, err)
	mustRejectConsume(t, store, "late", time.Now().Add(stateTTL))
}

func TestOAuthStatePostgresConcurrentBootstrap(t *testing.T) {
	db := openPGForBattery(t)
	db.SetMaxOpenConns(4)
	stores := make(chan OAuthStateStore, 8)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if store, err := NewSQLOAuthStateStore(db); err != nil {
				t.Error(err)
			} else {
				stores <- store
			}
		}()
	}
	wg.Wait()
	close(stores)
	var accepted atomic.Int32
	for store := range stores {
		wg.Add(1)
		go func(s OAuthStateStore) {
			defer wg.Done()
			if ok, err := s.Consume(context.Background(), "shared-postgres-nonce", time.Now().Add(stateTTL)); err != nil {
				t.Error(err)
			} else if ok {
				accepted.Add(1)
			}
		}(store)
	}
	wg.Wait()
	if got := accepted.Load(); got != 1 {
		t.Fatalf("concurrent PostgreSQL stores accepted same state %d times", got)
	}
}

// ─── OAuth token store & refresh tests ──────────────────────────────────────

func TestOAuthTokenStore_SaveGet(t *testing.T) {
	s := newSQLOAuthTokenStore(t)
	rec := OAuthTokenRecord{UserID: "u1", Provider: "google", AccessToken: "at-1", RefreshToken: "rt-1", Expiry: time.Now().Add(time.Hour).Truncate(time.Second)}
	oauthSaveTok(t, s, rec)
	got := oauthVal(s.Get(context.Background(), "u1", "google"))(t)
	if got.AccessToken != "at-1" || got.RefreshToken != "rt-1" || !got.Expiry.Equal(rec.Expiry) {
		t.Fatalf("round-trip mismatch: %+v", got)
	}
}

func TestOAuthTokenStore_SaveUpserts(t *testing.T) {
	s := newSQLOAuthTokenStore(t)
	base := OAuthTokenRecord{UserID: "u1", Provider: "google", AccessToken: "old", RefreshToken: "rt", Expiry: time.Now().Add(time.Hour)}
	oauthSaveTok(t, s, base)
	base.AccessToken = "new"
	oauthSaveTok(t, s, base)
	if got := oauthVal(s.Get(context.Background(), "u1", "google"))(t); got.AccessToken != "new" {
		t.Fatalf("upsert failed: %+v", got)
	}
}

func TestOAuthTokenStore_GetNotFound(t *testing.T) {
	if _, err := newSQLOAuthTokenStore(t).Get(context.Background(), "nobody", "google"); err != ErrOAuthTokenNotFound {
		t.Fatalf("Get err = %v, want ErrOAuthTokenNotFound", err)
	}
}

func TestOAuthTokenStore_StoredOpaque(t *testing.T) {
	db, ctx := sqltest.OpenMemory(t), context.Background()
	s := oauthVal(NewSQLOAuthTokenStore(db, SQLOAuthTokenStoreConfig{EncryptionKey: []byte("0123456789abcdef0123456789abcdef")}))(t)
	oauthSaveTok(t, s, OAuthTokenRecord{UserID: "u1", Provider: "google", AccessToken: "super-secret-access", RefreshToken: "super-secret-refresh", Expiry: time.Now().Add(time.Hour)}) // not-a-secret: fixture
	var rawAccess, rawRefresh string
	oauthOK(t, db.QueryRowContext(ctx, "SELECT access_token, refresh_token FROM oauth_tokens WHERE user_id='u1'").Scan(&rawAccess, &rawRefresh))
	if rawAccess == "super-secret-access" || rawRefresh == "super-secret-refresh" {
		t.Fatalf("tokens stored as plaintext: %q / %q", rawAccess, rawRefresh)
	}
	if got := oauthVal(s.Get(ctx, "u1", "google"))(t); got.AccessToken != "super-secret-access" || got.RefreshToken != "super-secret-refresh" {
		t.Fatalf("encrypted round-trip mismatch: %+v", got)
	}
}

func fakeTokenEndpoint(t *testing.T, newAccess string, expiresIn int64) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil || r.FormValue("grant_type") != "refresh_token" || r.FormValue("refresh_token") == "" {
			http.Error(w, "expected refresh_token grant", http.StatusBadRequest)
			return
		}
		writeJSON(t, w, map[string]any{"access_token": newAccess, "expires_in": expiresIn, "token_type": "Bearer"})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestRefresh_ExpiredTokenRefreshed(t *testing.T) {
	srv := fakeTokenEndpoint(t, "fresh-access", 3600)
	prov, store := newGoogleTestProvider(t, srv.URL), newSQLOAuthTokenStore(t)
	oauthSaveTok(t, store, OAuthTokenRecord{UserID: "u1", Provider: "google", AccessToken: "stale-access", RefreshToken: "rt-valid", Expiry: time.Now().Add(-time.Minute)}) // not-a-secret: fixture
	if rec := oauthVal(RefreshOAuthToken(context.Background(), store, prov, "u1"))(t); rec.AccessToken != "fresh-access" {
		t.Fatalf("access token = %q, want fresh-access", rec.AccessToken)
	}
	if got := oauthVal(store.Get(context.Background(), "u1", "google"))(t); got.AccessToken != "fresh-access" || !got.Expiry.After(time.Now()) {
		t.Fatalf("store not updated: %+v", got)
	}
}

func TestRefresh_KeepsRefreshTokenWhenOmitted(t *testing.T) {
	srv := fakeTokenEndpoint(t, "fresh", 3600)
	prov, store := newGoogleTestProvider(t, srv.URL), newSQLOAuthTokenStore(t)
	oauthSaveTok(t, store, OAuthTokenRecord{UserID: "u1", Provider: "google", AccessToken: "old", RefreshToken: "rt-keep", Expiry: time.Now().Add(-time.Minute)})
	if rec := oauthVal(RefreshOAuthToken(context.Background(), store, prov, "u1"))(t); rec.RefreshToken != "rt-keep" {
		t.Fatalf("refresh token dropped: %+v", rec)
	}
}

func TestValidToken_RefreshesNearExpiry(t *testing.T) {
	srv := fakeTokenEndpoint(t, "renewed", 3600)
	prov, store := newGoogleTestProvider(t, srv.URL), newSQLOAuthTokenStore(t)
	oauthSaveTok(t, store, OAuthTokenRecord{UserID: "u1", Provider: "google", AccessToken: "almost-dead", RefreshToken: "rt", Expiry: time.Now().Add(10 * time.Second)}) // not-a-secret: fixture
	if at := oauthVal(ValidOAuthToken(context.Background(), store, prov, "u1"))(t); at != "renewed" {
		t.Fatalf("ValidOAuthToken = %q, want renewed", at)
	}
}

func TestValidToken_NoRefreshWhenFresh(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("token endpoint called for fresh token")
		http.Error(w, "no", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	prov, store := newGoogleTestProvider(t, srv.URL), newSQLOAuthTokenStore(t)
	oauthSaveTok(t, store, OAuthTokenRecord{UserID: "u1", Provider: "google", AccessToken: "fresh", RefreshToken: "rt", Expiry: time.Now().Add(time.Hour)})
	if at := oauthVal(ValidOAuthToken(context.Background(), store, prov, "u1"))(t); at != "fresh" {
		t.Fatalf("ValidOAuthToken = %q, want fresh", at)
	}
}

func TestLogin_PersistsRefreshToken(t *testing.T) {
	mock := &mockProvider{
		name:      "mock",
		tokenResp: &OAuth2Token{AccessToken: "access-1", RefreshToken: "refresh-1", Expiry: time.Now().Add(time.Hour)}, // not-a-secret: fixture
		userResp:  &OAuth2UserInfo{ID: "ext-1", Email: "bob@example.com", Name: "Bob", Provider: "mock"},
	}
	tokStore := newSQLOAuthTokenStore(t)
	rig := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) { c.SessionCookie = "session_id" }),
		rigPlugins(NewOAuth2Plugin(OAuth2Config{Providers: map[string]OAuth2Provider{"mock": mock}, StateSecret: "test-secret-key-state", TokenStore: tokStore})))
	bob := rig.seedUser("bob@example.com", "pw-existing")
	oauthOK(t, rig.users.LinkOAuth(context.Background(), bob.GetID(), "mock", "ext-1"))
	wantCode(t, runRedirectCallback(t, rig.router, "mock", "c"), http.StatusFound)
	if rec := oauthVal(tokStore.Get(context.Background(), bob.GetID(), "mock"))(t); rec.RefreshToken != "refresh-1" {
		t.Fatalf("persisted token = %+v, want refresh-1", rec)
	}
}

func TestGoogleRefreshToken_ParsesResponse(t *testing.T) {
	var gotForm url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		gotForm = r.Form
		writeJSON(t, w, map[string]any{"access_token": "ga", "expires_in": 1800})
	}))
	t.Cleanup(srv.Close)
	if tok := oauthVal(newGoogleTestProvider(t, srv.URL).RefreshToken(context.Background(), "rt-1"))(t); tok.AccessToken != "ga" {
		t.Fatalf("access = %q", tok.AccessToken)
	}
	if gotForm.Get("grant_type") != "refresh_token" || gotForm.Get("client_id") != "cid" {
		t.Fatalf("unexpected form: %v", gotForm)
	}
}

func TestOAuthStore_RequiresKey(t *testing.T) {
	db := sqltest.OpenMemory(t)
	if _, err := NewSQLOAuthTokenStore(db); err == nil {
		t.Fatal("empty EncryptionKey accepted")
	}
	_ = oauthVal(NewSQLOAuthTokenStore(db, SQLOAuthTokenStoreConfig{EncryptionKey: []byte("real-key-material-xyz")}))(t)
}

func TestRefreshDoesNotClobberNewerToken(t *testing.T) {
	store := newSQLOAuthTokenStore(t)
	oauthSaveTok(t, store, OAuthTokenRecord{UserID: "u1", Provider: "google", AccessToken: "stale-access", RefreshToken: "rt-old", Expiry: time.Now().Add(-time.Minute)}) // not-a-secret: fixture
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if err := store.Save(context.Background(), OAuthTokenRecord{UserID: "u1", Provider: "google", AccessToken: "newer-access", RefreshToken: "rt-newer", Expiry: time.Now().Add(time.Hour)}); err != nil { // not-a-secret: fixture
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(t, w, map[string]any{"access_token": "refreshed-access", "expires_in": 3600})
	}))
	t.Cleanup(srv.Close)
	_ = oauthVal(RefreshOAuthToken(context.Background(), store, newGoogleTestProvider(t, srv.URL), "u1"))(t)
	if got := oauthVal(store.Get(context.Background(), "u1", "google"))(t); got.RefreshToken != "rt-newer" {
		t.Fatalf("SECURITY: [oauth-refresh-lost-update] stored %+v, want rt-newer", got)
	}
}

func TestSQLOAuthTokenStore_MigrateRefreshSHASingleConn(t *testing.T) {
	db := sqltest.OpenMemory(t)
	db.SetMaxOpenConns(1)

	key := []byte("test-oauth-migrate-key-0123456789abcdef")
	sealer, err := newAEADSealer(key)
	if err != nil {
		t.Fatal(err)
	}
	at1, _ := sealer.seal("at-1")
	rt1, _ := sealer.seal("rt-1")
	at2, _ := sealer.seal("at-2")
	rt2, _ := sealer.seal("rt-2")

	if _, err := db.Exec(`CREATE TABLE oauth_tokens (
		user_id TEXT NOT NULL,
		provider TEXT NOT NULL,
		access_token TEXT NOT NULL,
		refresh_token TEXT NOT NULL,
		expires_at BIGINT NOT NULL,
		PRIMARY KEY (user_id, provider)
	)`); err != nil {
		t.Fatal(err)
	}
	for _, row := range [][4]string{
		{"u1", "google", at1, rt1},
		{"u2", "github", at2, rt2},
	} {
		if _, err := db.Exec(`INSERT INTO oauth_tokens (user_id, provider, access_token, refresh_token, expires_at) VALUES ($1, $2, $3, $4, $5)`,
			row[0], row[1], row[2], row[3], time.Now().Add(time.Hour).Unix()); err != nil {
			t.Fatal(err)
		}
	}

	done := make(chan *SQLOAuthTokenStore, 1)
	errCh := make(chan error, 1)
	go func() {
		s, err := NewSQLOAuthTokenStore(db, SQLOAuthTokenStoreConfig{EncryptionKey: key})
		if err != nil {
			errCh <- err
			return
		}
		done <- s
	}()

	var store *SQLOAuthTokenStore
	select {
	case err := <-errCh:
		t.Fatalf("NewSQLOAuthTokenStore: %v", err)
	case store = <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("DEADLOCK: migrateRefreshSHA blocked on MaxOpenConns(1) SQLite while writing inside rows.Next")
	}

	ctx := context.Background()
	saved, err := store.SaveIfRefreshUnchanged(ctx, OAuthTokenRecord{
		UserID: "u1", Provider: "google", AccessToken: "at-1-new", RefreshToken: "rt-1-new", Expiry: time.Now().Add(time.Hour), // not-a-secret: made-up test values
	}, "rt-1")
	if err != nil || !saved {
		t.Fatalf("SaveIfRefreshUnchanged after migration = (%v, %v), want (true, nil)", saved, err)
	}
}

func newPositionalOAuthTokenStore(t *testing.T) (*SQLOAuthTokenStore, time.Time) {
	t.Helper()
	db := sqltest.OpenPositional(t)
	store, err := NewSQLOAuthTokenStore(db, SQLOAuthTokenStoreConfig{
		EncryptionKey: []byte("test-oauth-positional-key-0123456789"),
	})
	if err != nil {
		t.Fatalf("NewSQLOAuthTokenStore: %v", err)
	}
	exp := time.Now().Add(time.Hour).Truncate(time.Second)
	if err := store.Save(context.Background(), OAuthTokenRecord{
		UserID: "u1", Provider: "google", AccessToken: "at-1", RefreshToken: "rt-1", Expiry: exp,
	}); err != nil {
		t.Fatal(err)
	}
	return store, exp
}

func TestSQLOAuthTokenStore_PositionalLeaseRefresh(t *testing.T) {
	store, _ := newPositionalOAuthTokenStore(t)
	ctx := context.Background()

	got, err := store.LeaseRefresh(ctx, "u1", "google", "rt-1", time.Now().Add(time.Minute))
	if err != nil || !got {
		t.Fatalf("first LeaseRefresh = (%v, %v), want (true, nil)", got, err)
	}
	got, err = store.LeaseRefresh(ctx, "u1", "google", "rt-1", time.Now().Add(time.Minute))
	if err != nil || got {
		t.Fatalf("competing LeaseRefresh = (%v, %v), want (false, nil)", got, err)
	}
	if err := store.ReleaseRefresh(ctx, "u1", "google", "rt-1"); err != nil {
		t.Fatalf("ReleaseRefresh: %v", err)
	}
	got, err = store.LeaseRefresh(ctx, "u1", "google", "rt-1", time.Now().Add(time.Minute))
	if err != nil || !got {
		t.Fatalf("LeaseRefresh after release = (%v, %v), want (true, nil)", got, err)
	}
}

func TestSQLOAuthTokenStore_PositionalSaveIfRefreshUnchanged(t *testing.T) {
	store, _ := newPositionalOAuthTokenStore(t)
	ctx := context.Background()

	nextExp := time.Now().Add(2 * time.Hour).Truncate(time.Second)
	saved, err := store.SaveIfRefreshUnchanged(ctx, OAuthTokenRecord{
		UserID: "u1", Provider: "google", AccessToken: "at-wrong", RefreshToken: "rt-wrong", Expiry: nextExp, // not-a-secret: made-up test values
	}, "rt-stale")
	if err != nil || saved {
		t.Fatalf("stale SaveIfRefreshUnchanged = (%v, %v), want (false, nil)", saved, err)
	}
	saved, err = store.SaveIfRefreshUnchanged(ctx, OAuthTokenRecord{
		UserID: "u1", Provider: "google", AccessToken: "at-2", RefreshToken: "rt-2", Expiry: nextExp,
	}, "rt-1")
	if err != nil || !saved {
		t.Fatalf("matching SaveIfRefreshUnchanged = (%v, %v), want (true, nil)", saved, err)
	}
	rec, err := store.Get(ctx, "u1", "google")
	if err != nil {
		t.Fatal(err)
	}
	if rec.AccessToken != "at-2" || rec.RefreshToken != "rt-2" || !rec.Expiry.Equal(nextExp) {
		t.Fatalf("stored record after CAS = %+v, want at-2/rt-2/%v", rec, nextExp)
	}
}

// ─── Refresh settlement & GitHub 200-error handling ─────────────────────────

func TestGitHubRefusedRefreshKeepsTheStoredToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"error":"bad_refresh_token","error_description":"The refresh token passed is incorrect or expired.","error_uri":"https://docs.github.com"}`))
	}))
	t.Cleanup(srv.Close)
	gh := NewGitHubProvider("id", "secret", "https://app/cb")
	gh.tokenEndpoint, gh.httpClient = srv.URL, srv.Client()

	ts, ctx := newSQLOAuthTokenStore(t), context.Background()
	oauthSaveTok(t, ts, OAuthTokenRecord{UserID: "u", Provider: "github", AccessToken: "at-still-valid", RefreshToken: "rt-0", Expiry: time.Now().Add(time.Hour).Truncate(time.Second)}) // not-a-secret: fixture
	if rec, err := RefreshOAuthToken(ctx, ts, gh, "u"); err == nil {
		t.Errorf("RefreshOAuthToken returned nil error; access = %q", rec.AccessToken)
	}
	if stored := oauthVal(ts.Get(ctx, "u", "github"))(t); stored.AccessToken != "at-still-valid" {
		t.Errorf("stored token = %+v, want at-still-valid", stored)
	}
	if tok, err := ValidOAuthToken(ctx, ts, gh, "u"); err == nil && tok == "" {
		t.Error("ValidOAuthToken returned empty token with nil error")
	}
}

type rotatingRefresher struct {
	hookOAuthProvider
	hangUp context.CancelFunc
	spends int
}

func (*rotatingRefresher) Name() string { return "rot" }
func (p *rotatingRefresher) RefreshToken(_ context.Context, refreshToken string) (*OAuth2Token, error) {
	p.spends++
	if refreshToken != "rt-0" {
		return nil, errors.New("invalid_grant: refresh token already used")
	}
	p.hangUp()
	return &OAuth2Token{AccessToken: "at-1", RefreshToken: "rt-1", Expiry: time.Now().Add(time.Hour)}, nil
}

func TestRefreshStoresRotatedGrantWhenCallerHangsUp(t *testing.T) {
	ts, bg := newSQLOAuthTokenStore(t), context.Background()
	oauthSaveTok(t, ts, OAuthTokenRecord{UserID: "u", Provider: "rot", AccessToken: "at-0", RefreshToken: "rt-0", Expiry: time.Now().Add(-time.Minute)})
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	p := &rotatingRefresher{hangUp: cancel}

	_, _ = RefreshOAuthToken(ctx, ts, p, "u")
	if p.spends != 1 {
		t.Fatalf("refresh token spent %d times, want 1", p.spends)
	}
	if stored := oauthVal(ts.Get(bg, "u", "rot"))(t); stored.RefreshToken != "rt-1" {
		t.Fatalf("stored grant = %+v, want rt-1", stored)
	}
	next, cancelNext := context.WithTimeout(bg, 500*time.Millisecond)
	defer cancelNext()
	if tok, err := ValidOAuthToken(next, ts, p, "u"); err != nil || tok != "at-1" {
		t.Errorf("next ValidOAuthToken = %q, %v; want at-1", tok, err)
	}
}

func TestGitHubRefusedExchangeIsAnError(t *testing.T) {
	for body, want := range map[string]string{
		`{"error":"bad_verification_code","error_description":"The code passed is incorrect or expired."}`: "github: token exchange was refused: bad_verification_code",
		`{"error":"<b>not a code</b>\r\nX-Injected: 1"}`:                                                   "github: token exchange was refused",
		`{}`: "github: token exchange returned no access token",
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
		}))
		gh := NewGitHubProvider("id", "secret", "https://app/cb")
		gh.tokenEndpoint, gh.httpClient = srv.URL, srv.Client()
		tok, err := gh.ExchangeCode(context.Background(), "code")
		srv.Close()
		if err == nil || err.Error() != want {
			t.Errorf("ExchangeCode(%s) = %+v, %v; want %q", body, tok, err, want)
		}
	}
}

type refusingRefresher struct{ rotatingRefresher }

func (*refusingRefresher) RefreshToken(context.Context, string) (*OAuth2Token, error) {
	return &OAuth2Token{}, nil
}

func TestRefreshWithoutAnAccessTokenStoresNothing(t *testing.T) {
	ts, ctx := newSQLOAuthTokenStore(t), context.Background()
	oauthSaveTok(t, ts, OAuthTokenRecord{UserID: "u", Provider: "rot", AccessToken: "at-0", RefreshToken: "rt-0", Expiry: time.Now().Add(-time.Minute)})
	if _, err := RefreshOAuthToken(ctx, ts, &refusingRefresher{}, "u"); !errors.Is(err, errOAuthRefreshNoToken) {
		t.Fatalf("RefreshOAuthToken = %v, want errOAuthRefreshNoToken", err)
	}
	if stored := oauthVal(ts.Get(ctx, "u", "rot"))(t); stored.AccessToken != "at-0" || stored.RefreshToken != "rt-0" {
		t.Fatalf("stored grant = %+v, want untouched", stored)
	}
	next, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	if tok, err := ValidOAuthToken(next, ts, &rotatingRefresher{hangUp: func() {}}, "u"); err != nil || tok != "at-1" {
		t.Fatalf("refresh after refused one = %q, %v; want at-1", tok, err)
	}
}

// ─── OIDC negative / security suite ─────────────────────────────────────────

func mustFailExchange(t *testing.T, p *OIDCProvider) error {
	t.Helper()
	tok, err := p.ExchangeCode(ctxBg(), "any-code")
	if err == nil {
		t.Fatalf("ExchangeCode unexpectedly succeeded: %+v", tok)
	}
	return err
}

func baseClaims(f *fakeIdP) map[string]any {
	return map[string]any{
		"iss": f.issuer, "sub": "user-123", "aud": f.clientID,
		"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "email": "alice@example.com",
	}
}

func failOIDCExchange(t *testing.T, setup func(*fakeIdP)) {
	t.Helper()
	f := newFakeIdP(t)
	setup(f)
	mustFailExchange(t, newTestProvider(t, f))
}

func failOIDCClaim(t *testing.T, mut func(map[string]any, *fakeIdP)) {
	t.Helper()
	failOIDCExchange(t, func(f *fakeIdP) { c := baseClaims(f); mut(c, f); f.claims = c })
}

// ── alg confusion & integrity ───────────────────────────────────────────────

func TestOIDCSec_AlgNone(t *testing.T) {
	failOIDCExchange(t, func(f *fakeIdP) {
		f.header = map[string]any{"alg": "none"}
		f.sign = func([]byte) []byte { return nil }
	})
}

func TestOIDCSec_AlgHS256(t *testing.T) {
	failOIDCExchange(t, func(f *fakeIdP) {
		f.header = map[string]any{"alg": "HS256"}
		f.sign = func(in []byte) []byte {
			mac := hmac.New(sha256.New, f.rsaKey.PublicKey.N.Bytes())
			mac.Write(in)
			return mac.Sum(nil)
		}
	})
}

func TestOIDCSec_AlgLowercase(t *testing.T) {
	failOIDCExchange(t, func(f *fakeIdP) { f.header = map[string]any{"alg": "rs256"} })
}

func TestOIDCSec_TamperedPayload(t *testing.T) {
	failOIDCExchange(t, func(f *fakeIdP) {
		f.transform = func(tok string) string {
			parts := strings.Split(tok, ".")
			b := []byte(parts[1])
			if b[0] == 'A' {
				b[0] = 'B'
			} else {
				b[0] = 'A'
			}
			return parts[0] + "." + string(b) + "." + parts[2]
		}
	})
}

func TestOIDCSec_MalformedIDToken(t *testing.T) {
	for _, tok := range []string{"only.two", "a.b.c.d", "!!!.payload.sig", "."} {
		failOIDCExchange(t, func(f *fakeIdP) { f.idToken = tok })
	}
}

func TestOIDCSec_ECKeyForRS256(t *testing.T) {
	failOIDCExchange(t, func(f *fakeIdP) {
		f.jwksFn = func(int) []map[string]any { return []map[string]any{ecJWKMap(f.rsaKID, &f.ecKey.PublicKey)} }
	})
}

func TestOIDCSec_ES256DERSig(t *testing.T) {
	failOIDCExchange(t, func(f *fakeIdP) {
		f.signAlg = "ES256"
		f.sign = func(in []byte) []byte { return signES256DER(t, f.ecKey, in) }
		f.jwksFn = func(int) []map[string]any { return []map[string]any{ecJWKMap(f.ecKID, &f.ecKey.PublicKey)} }
	})
}

// ── claim violations ────────────────────────────────────────────────────────

func TestOIDCSec_WrongIssuer(t *testing.T) {
	failOIDCClaim(t, func(c map[string]any, _ *fakeIdP) { c["iss"] = "https://wrong.example" })
}

func TestOIDCSec_AudMissingClient(t *testing.T) {
	failOIDCClaim(t, func(c map[string]any, _ *fakeIdP) { c["aud"] = "someone-else" })
}

func TestOIDCSec_AudArrayNoAzp(t *testing.T) {
	failOIDCClaim(t, func(c map[string]any, f *fakeIdP) { c["aud"] = []string{f.clientID, "other"} })
}

func TestOIDCSec_SingleAudBadAzp(t *testing.T) {
	failOIDCClaim(t, func(c map[string]any, f *fakeIdP) { c["aud"], c["azp"] = f.clientID, "totally-different-client" })
}

func TestOIDCSec_FutureNbf(t *testing.T) {
	failOIDCClaim(t, func(c map[string]any, _ *fakeIdP) { c["nbf"] = time.Now().Add(2 * time.Hour).Unix() })
}

func TestOIDCSec_Expired(t *testing.T) {
	failOIDCClaim(t, func(c map[string]any, _ *fakeIdP) { c["exp"] = time.Now().Add(-10 * time.Minute).Unix() })
}

func TestOIDCSec_FutureIat(t *testing.T) {
	failOIDCClaim(t, func(c map[string]any, _ *fakeIdP) { c["iat"] = time.Now().Add(10 * time.Minute).Unix() })
}

// ── token response / discovery / jwks ───────────────────────────────────────

func TestOIDCSec_MissingIDToken(t *testing.T) {
	failOIDCExchange(t, func(f *fakeIdP) { f.idMissing = true })
}

func TestOIDCSec_DiscoveryIssuerMismatch(t *testing.T) {
	failOIDCExchange(t, func(f *fakeIdP) { f.discoveryIssuer = "https://attacker.example" })
}

func TestOIDCSec_WeakRSAKey(t *testing.T) {
	failOIDCExchange(t, func(f *fakeIdP) {
		weak := mustRSAKey(t, 1024)
		f.rsaKey = weak
		f.jwksFn = func(int) []map[string]any { return []map[string]any{rsaJWKMap(f.rsaKID, &weak.PublicKey)} }
	})
}

func TestOIDCSec_UnknownKidRotationSpent(t *testing.T) {
	f := newFakeIdP(t)
	f.header = map[string]any{"alg": "RS256", "kid": "absent-kid"}
	f.jwksFn = func(int) []map[string]any { return []map[string]any{rsaJWKMap(f.rsaKID, &f.rsaKey.PublicKey)} }
	p := newTestProvider(t, f)
	mustFailExchange(t, p)
	if got := f.jwksHit.Load(); got != 2 {
		t.Fatalf("jwks hits after first = %d, want 2", got)
	}
	mustFailExchange(t, p)
	if got := f.jwksHit.Load(); got != 2 {
		t.Fatalf("jwks hits after second = %d, want 2", got)
	}
}

func TestOIDCSec_EncUseKeyRejected(t *testing.T) {
	failOIDCExchange(t, func(f *fakeIdP) {
		f.jwksFn = func(int) []map[string]any {
			jwk := rsaJWKMap(f.rsaKID, &f.rsaKey.PublicKey)
			jwk["use"] = "enc"
			return []map[string]any{jwk}
		}
	})
}

func TestOIDCSec_JWKAlgMismatchRejected(t *testing.T) {
	failOIDCExchange(t, func(f *fakeIdP) {
		f.jwksFn = func(int) []map[string]any {
			jwk := rsaJWKMap(f.rsaKID, &f.rsaKey.PublicKey)
			jwk["alg"] = "PS256"
			return []map[string]any{jwk}
		}
	})
}

func TestOIDCSec_DegenerateRSAExponent(t *testing.T) {
	nB64 := b64u(mustRSAKey(t, 2048).PublicKey.N.Bytes())
	for _, e := range []int64{0, 1, 2} {
		if _, err := buildRSAKey(nB64, b64u(big.NewInt(e).Bytes())); err == nil {
			t.Errorf("buildRSAKey accepted exponent %d", e)
		}
	}
}

func TestOIDCSec_OversizedRSAModulus(t *testing.T) {
	eB64 := b64u(big.NewInt(65537).Bytes())
	huge := new(big.Int).Lsh(big.NewInt(1), 16383)
	huge.SetBit(huge, 0, 1)
	if _, err := buildRSAKey(b64u(huge.Bytes()), eB64); err == nil {
		t.Fatal("accepted 16384-bit modulus")
	}
	atCap := new(big.Int).Lsh(big.NewInt(1), 8191)
	atCap.SetBit(atCap, 0, 1)
	_ = oauthVal(buildRSAKey(b64u(atCap.Bytes()), eB64))(t)
}

// ── userinfo ────────────────────────────────────────────────────────────────

func failUserinfoMerge(t *testing.T, setup func(*fakeIdP), msg string) {
	t.Helper()
	f := newFakeIdP(t)
	c := baseClaims(f)
	delete(c, "email")
	f.claims = c
	setup(f)
	p := newTestProvider(t, f)
	tok := oauthVal(p.ExchangeCode(ctxBg(), "any-code"))(t)
	if _, err := p.FetchUserInfo(ctxBg(), tok.AccessToken); err == nil {
		t.Fatal(msg)
	}
}

func TestOIDCSec_UserinfoSubMismatch(t *testing.T) {
	failUserinfoMerge(t, func(f *fakeIdP) {
		f.userinfo = map[string]any{"email": "ui@example.com"}
		f.userinfoSub = "different-subject"
	}, "sub mismatch accepted")
}

func TestOIDCSec_UserinfoMissingSub(t *testing.T) {
	failUserinfoMerge(t, func(f *fakeIdP) {
		f.userinfo = map[string]any{"email": "unanchored@example.com"}
		f.omitUserinfoSub = true
	}, "SECURITY: [oidc-userinfo-sub] sub-less userinfo merged")
}

// ── information-disclosure & transport guards ───────────────────────────────

func TestOIDCSec_NoSecretsInErrors(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*fakeIdP)
	}{
		{"alg none", func(f *fakeIdP) {
			f.header = map[string]any{"alg": "none"}
			f.sign = func([]byte) []byte { return nil }
		}},
		{"wrong iss", func(f *fakeIdP) { c := baseClaims(f); c["iss"] = "https://wrong.example"; f.claims = c }},
		{"discovery mismatch", func(f *fakeIdP) { f.discoveryIssuer = "https://attacker.example" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeIdP(t)
			tc.setup(f)
			sig := strings.Split(f.mintIDToken(t), ".")[2]
			msg := mustFailExchange(t, newTestProvider(t, f)).Error()
			for _, leak := range []string{"test-secret", "test-access-token", sig} {
				if leak != "" && strings.Contains(msg, leak) {
					t.Errorf("error leaks %q: %q", leak, msg)
				}
			}
		})
	}
}

func TestOIDCHttpIssuerOnlyLiteralLoopback(t *testing.T) {
	for _, iss := range []string{"http://localtest.me", "http://127.0.0.2", "http://localhost.evil.com", "http://[::ffff:127.0.0.1]"} {
		if _, err := NewOIDCProvider(OIDCConfig{Issuer: iss, ClientID: "c", ClientSecret: "s", RedirectURL: "r"}); err == nil {
			t.Errorf("SECURITY: [oidc-loopback] http issuer %q accepted", iss)
		}
	}
	for _, iss := range []string{"http://localhost", "http://localhost:8080", "http://127.0.0.1:8080", "http://[::1]:9999"} {
		_ = oauthVal(NewOIDCProvider(OIDCConfig{Issuer: iss, ClientID: "c", ClientSecret: "s", RedirectURL: "r"}))(t)
	}
}

func TestOIDCNoKidAmbiguousKeyset(t *testing.T) {
	failOIDCExchange(t, func(f *fakeIdP) {
		f.header = map[string]any{"alg": "RS256", "kid": "", "typ": "JWT"}
		f.jwksFn = func(int) []map[string]any {
			return []map[string]any{rsaJWKMap("rsa-1", &f.rsaKey.PublicKey), ecJWKMap("ec-1", &f.ecKey.PublicKey)}
		}
	})
}

func TestOIDCSec_EndpointDowngradeRefused(t *testing.T) {
	for _, tc := range []struct {
		field string
		drive func(*OIDCProvider) error
	}{
		{"token_endpoint", func(p *OIDCProvider) error { _, err := p.ExchangeCode(ctxBg(), "code-1"); return err }},
		{"jwks_uri", func(p *OIDCProvider) error { _, err := p.ExchangeCode(ctxBg(), "code-1"); return err }},
		{"userinfo_endpoint", func(p *OIDCProvider) error { _, err := p.FetchUserInfo(ctxBg(), "some-access-token"); return err }},
	} {
		t.Run(tc.field, func(t *testing.T) {
			f := newFakeIdP(t)
			f.endpointsOverride = map[string]string{tc.field: "http://attacker.example/leak"}
			if err := tc.drive(newTestProvider(t, f)); err == nil || !strings.Contains(err.Error(), "must be https") {
				t.Fatalf("downgraded %s err = %v", tc.field, err)
			}
		})
	}
}

func TestOIDCSec_TokenRedirectKeepsSecret(t *testing.T) {
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(fmt.Sprintf("status%d", status), func(t *testing.T) {
			var mu sync.Mutex
			var bodies []string
			collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				mu.Lock()
				bodies = append(bodies, fmt.Sprintf("%s %s", r.Method, b))
				mu.Unlock()
				writeJSON(t, w, map[string]any{})
			}))
			t.Cleanup(collector.Close)
			var idp *httptest.Server
			idp = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/.well-known/openid-configuration":
					writeJSON(t, w, map[string]any{"issuer": idp.URL, "authorization_endpoint": idp.URL + "/authorize", "token_endpoint": idp.URL + "/token", "jwks_uri": idp.URL + "/jwks", "userinfo_endpoint": idp.URL + "/userinfo"})
				case "/token":
					http.Redirect(w, r, collector.URL+"/steal", status)
				default:
					writeJSON(t, w, map[string]any{})
				}
			}))
			t.Cleanup(idp.Close)
			const secret = "super-secret-do-not-forward"
			p := oauthVal(NewOIDCProvider(OIDCConfig{Issuer: idp.URL, ClientID: "test-client", ClientSecret: secret, RedirectURL: "https://app.example.com/cb"}))(t)
			_, err := p.ExchangeCode(ctxBg(), "auth-code-1")
			mu.Lock()
			got := strings.Join(bodies, " | ")
			mu.Unlock()
			if strings.Contains(got, secret) || strings.Contains(got, "auth-code-1") {
				t.Fatalf("SECURITY: redirect target received exchange payload: %s", got)
			}
			if err == nil {
				t.Fatal("exchange must fail on redirect")
			}
		})
	}
}

func TestValidateOIDCEndpoint(t *testing.T) {
	for _, tc := range []struct {
		raw      string
		loopback bool
		want     bool
	}{
		{"https://any.example/token", false, true},
		{"https://other.origin.example/jwks", false, true},
		{"https://alice:pw@idp.example/token", false, false},
		{"http://idp.example/token", false, false},
		{"http://localhost:8080/jwks", false, false},
		{"javascript:alert(1)", false, false},
		{"/relative/path", false, false},
		{"http://localhost:9999/jwks", true, true},
		{"http://127.0.0.1:9999/token", true, true},
		{"http://[::1]:9999/userinfo", true, true},
		{"http://127.0.0.2:9999/jwks", true, false},
		{"http://intra.example/token", true, false},
	} {
		if err := validateOIDCEndpoint(tc.raw, tc.loopback); (err == nil) != tc.want {
			t.Errorf("validateOIDCEndpoint(%q, %v) err=%v, want ok=%v", tc.raw, tc.loopback, err, tc.want)
		}
	}
}

// ── email_verified handling & takeover prevention ───────────────────────────

func exchangeWithClaimMut(t *testing.T, mut func(map[string]any), mods ...func(*OIDCConfig)) *OAuth2UserInfo {
	t.Helper()
	f := newFakeIdP(t)
	f.claims = baseClaims(f)
	mut(f.claims)
	_, info := mustExchangeInfo(t, newTestProvider(t, f, mods...))
	return info
}

func TestOIDCSec_EmailVerified_True(t *testing.T) {
	if !exchangeWithClaimMut(t, func(c map[string]any) { c["email_verified"] = true }).EmailVerified {
		t.Fatal("email_verified=true must surface as true")
	}
}

func TestOIDCSec_EmailVerified_False(t *testing.T) {
	if exchangeWithClaimMut(t, func(c map[string]any) { c["email_verified"] = false }).EmailVerified {
		t.Fatal("email_verified=false must surface as false")
	}
}

func TestOIDCSec_EmailVerified_MissingDefaultsFalse(t *testing.T) {
	if exchangeWithClaimMut(t, func(c map[string]any) { delete(c, "email_verified") }).EmailVerified {
		t.Fatal("absent email_verified must default to false")
	}
}

func TestOIDCSec_EmailVerified_StringTrue(t *testing.T) {
	if !exchangeWithClaimMut(t, func(c map[string]any) { c["email_verified"] = "true" }).EmailVerified {
		t.Fatal(`email_verified="true" must surface as true`)
	}
}

func TestOIDCSec_EmailVerified_StringFalse(t *testing.T) {
	if exchangeWithClaimMut(t, func(c map[string]any) { c["email_verified"] = "false" }).EmailVerified {
		t.Fatal(`email_verified="false" must surface as false`)
	}
}

func TestOIDCSec_EmailVerified_CustomClaim(t *testing.T) {
	info := exchangeWithClaimMut(t, func(c map[string]any) {
		c["sub"], c["email"], c["verified_email_custom"] = "user-9", "bob@example.com", true
	}, func(cfg *OIDCConfig) {
		cfg.ProviderName = "custom"
		cfg.Claims = OIDCClaimsMapping{EmailVerifiedClaim: "verified_email_custom"}
	})
	if !info.EmailVerified {
		t.Fatal("custom email_verified claim must surface as true")
	}
}

func assertNoSessionForUser(t *testing.T, mgr *AuthManager, rec *httptest.ResponseRecorder, cookieName, userID string) {
	t.Helper()
	if ck := findCookie(rec, cookieName); ck != nil {
		if sess, err := mgr.SessionStore().Get(ctxBg(), ck.Value); err == nil && sess.UserID == userID {
			t.Fatalf("TAKEOVER REGRESSION: unverified OIDC email signed in as victim %q", userID)
		}
	}
}

func TestOIDCSec_UnverifiedEmailCannotTakeoverPasswordAccount(t *testing.T) {
	f := newFakeIdP(t)
	f.claims = baseClaims(f)
	f.claims["email"], f.claims["email_verified"] = "victim@example.com", false
	plugin := NewOAuth2Plugin(OAuth2Config{Providers: map[string]OAuth2Provider{"oidc": newTestProvider(t, f)}, StateSecret: "test-secret-state-01"})
	rig := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) { c.SessionCookie = "session_id"; c.SessionTTL = time.Hour }), rigPlugins(plugin))
	victim := oauthVal(rig.users.CreateUser(ctxBg(), "victim@example.com", "realhash", []string{"user"}))(t)
	state := mustGenState(t, plugin, "oidc", "")
	rec := httptest.NewRecorder()
	rig.router.ServeHTTP(rec, oauthCallbackReq("/auth/oauth/oidc/callback?state="+state+"&code=fakecode", state))
	if rec.Code == http.StatusFound {
		assertNoSessionForUser(t, rig.mgr, rec, "session_id", victim.GetID())
	}
	if accts, _ := rig.users.ListAccounts(ctxBg(), victim.GetID()); len(accts) != 0 {
		t.Fatalf("victim gained OAuth link from unverified callback: %+v", accts)
	}
}

func TestOIDCVerifiedFlagNeedsSameEmail(t *testing.T) {
	for _, tc := range []struct {
		name, uiEmail string
		verified      bool
	}{{"other address", "attacker@example.com", false}, {"same address", "alice@example.com", true}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeIdP(t)
			f.claims = baseClaims(f)
			f.userinfo = map[string]any{"email": tc.uiEmail, "email_verified": true}
			_, info := mustExchangeInfo(t, newTestProvider(t, f))
			if info.Email != "alice@example.com" || info.EmailVerified != tc.verified {
				t.Errorf("SECURITY: Email=%q EmailVerified=%v (ui=%q), want alice@example.com/%v", info.Email, info.EmailVerified, tc.uiEmail, tc.verified)
			}
		})
	}
}
