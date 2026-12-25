package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// ─── JWT claims, SameSite login/logout cookies, and init fail-closed ────────

func newProdTestManager(t *testing.T) (*AuthManager, *memoryUserStore) {
	t.Helper()
	return newCoreManager(t, func(c *AuthConfig) { c.AllowInMemoryStores = true })
}

func mustGenerateJWT(t *testing.T, ja *JWTAuth, u User) string {
	t.Helper()
	tok, err := ja.GenerateToken(u)
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	return tok
}

func jwtRotationUser() User {
	return &BasicUser{ID: "user-1", Email: "alice@example.com", Roles: []string{"user"}}
}

func TestJWTRejectsFutureIssuedAt(t *testing.T) {
	ja := NewJWTAuth("test-secret-key", time.Hour)
	tok, err := encodeToken(ja.Secret, ja.Issuer, Claims{
		UserID: "user-1", Email: "alice@example.com", Roles: []string{"user"},
		IssuedAt: time.Now().Add(2 * time.Hour), ExpiresAt: time.Now().Add(3 * time.Hour),
	})
	if err != nil {
		t.Fatalf("encodeToken: %v", err)
	}
	if _, err := ja.ValidateToken(tok); err == nil {
		t.Fatal("SECURITY: [auth-jwt] JWT with future iat was accepted")
	}
}

func TestJWTRejectsEmptySubject(t *testing.T) {
	ja := NewJWTAuth("test-secret-key", time.Hour)
	tok, err := encodeToken(ja.Secret, ja.Issuer, Claims{
		UserID: "", Email: "alice@example.com", Roles: []string{"admin"},
		IssuedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("encodeToken: %v", err)
	}
	if _, err := ja.ValidateToken(tok); err == nil {
		t.Fatal("SECURITY: [auth-jwt] JWT with empty subject was accepted")
	}
}

func TestCorePlugin_LoginCookieUsesStrictSameSite(t *testing.T) {
	r := newAuthRig(t, rigProd(), rigCore())
	r.seedUser("alice@test.com", "hunter22")
	rec := r.postJSON("/auth/login", map[string]string{"email": "alice@test.com", "password": "hunter22"})
	wantCode(t, rec, http.StatusOK)
	if !strings.Contains(rec.Header().Get("Set-Cookie"), "SameSite=Strict") {
		t.Fatalf("SECURITY: [auth-cookie] login cookie not SameSite=Strict: %q", rec.Header().Get("Set-Cookie"))
	}
}

func TestCorePlugin_LogoutCookieUsesStrictSameSite(t *testing.T) {
	r := newAuthRig(t, rigProd(), rigCore())
	r.seedUser("alice@test.com", "hunter22")
	c := r.loginCookie("alice@test.com", "hunter22")
	rec := r.do(http.MethodPost, "/auth/logout", nil, withCookie(c))
	wantCode(t, rec, http.StatusNoContent)
	if !strings.Contains(rec.Header().Get("Set-Cookie"), "SameSite=Strict") {
		t.Fatalf("SECURITY: [auth-cookie] logout cookie clear not SameSite=Strict: %q", rec.Header().Get("Set-Cookie"))
	}
}

func TestInit_ProdEmptySecretFailsClosed(t *testing.T) {
	err := New(AuthConfig{DevMode: false}).Init(nil)
	if err == nil {
		t.Fatal("Init must fail closed with DevMode=false and no JWTSecret")
	}
	for _, want := range []string{"JWTSecret", "DevMode: true"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error should mention %q, got: %v", want, err)
		}
	}
}

func TestInit_ProdWithSecretOK(t *testing.T) {
	r := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) { c.JWTSecret = "a-real-secret" }))
	if r.mgr.JWT() == nil {
		t.Error("JWT helper should be configured when a secret is set")
	}
}

func TestInit_DevModeEmptySecretOK(t *testing.T) {
	boot := func() *AuthManager {
		r := newAuthRig(t, rigUserStore(nil), rigConfig(func(c *AuthConfig) { c.JWTSecret = "" }))
		if r.mgr.JWT() == nil || len(r.mgr.Config().JWTSecret) < 43 {
			t.Fatalf("DevMode minted invalid JWTSecret (len=%d)", len(r.mgr.Config().JWTSecret))
		}
		return r.mgr
	}
	a, b := boot(), boot()
	tok := mustGenerateJWT(t, a.JWT(), &BasicUser{ID: "u1", Email: "u1@example.com"})
	if _, err := a.JWT().ValidateToken(tok); err != nil {
		t.Fatalf("token does not verify on its own manager: %v", err)
	}
	if _, err := b.JWT().ValidateToken(tok); err == nil {
		t.Fatal("token verified on a second DevMode manager")
	}
}

// ─── JWT lifecycle & credential binding ─────────────────────────────────────

func (c *claimRig) loginJWT(email, pw string) string {
	c.t.Helper()
	w := c.json("/auth/login", map[string]string{"email": email, "password": pw}, "")
	wantCode(c.t, w, http.StatusOK)
	body := decodeJSON[struct {
		Token string `json:"token"`
	}](c.t, w)
	if body.Token == "" {
		c.t.Fatalf("login answer carries no token: %s", w.Body.String())
	}
	return body.Token
}

func (c *claimRig) jwtStatus(token string) int {
	h := RequireAuth(c.mgr.JWT())(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	return serveReq(h, http.MethodGet, "/private", nil, withBearer(token)).Code
}

func registerClaimUser(t *testing.T, email, pw string) *claimRig {
	t.Helper()
	c := newClaimRig(t)
	wantCode(t, c.json("/auth/register", map[string]string{"email": email, "password": pw}, ""), http.StatusAccepted)
	return c
}

func wantJWTStatus(t *testing.T, c *claimRig, tok string, want int, label string) {
	t.Helper()
	if got := c.jwtStatus(tok); got != want {
		t.Fatalf("%s = %d, want %d", label, got, want)
	}
}

func testJWTDiesOnPasswordlessClaim(t *testing.T, email string) {
	c := newClaimRig(t)
	u, err := c.store.CreateUserNoPassword(context.Background(), email, nil)
	if err != nil {
		t.Fatal(err)
	}
	tok := mustGenerateJWT(t, c.mgr.JWT(), u)
	wantJWTStatus(t, c, tok, http.StatusOK, "fresh JWT")
	if got := c.magicLink(email); got != u.GetID() {
		t.Fatalf("magic link signed into %s, want %s", got, u.GetID())
	}
	wantJWTStatus(t, c, tok, http.StatusUnauthorized, "squatter JWT after claim")
}

func testJWTDiesOnPasswordReset(t *testing.T, email, pw string) {
	c := registerClaimUser(t, email, pw)
	tok := c.loginJWT(email, pw)
	wantCode(t, c.json("/auth/forgot-password", map[string]string{"email": email}, ""), http.StatusOK)
	_, body := c.resets.snapshot()
	wantCode(t, c.json("/auth/reset-password", map[string]string{"token": extractTokenFromBody(body), "password": "owner-new-pw-1"}, ""), http.StatusOK)
	wantJWTStatus(t, c, tok, http.StatusUnauthorized, "JWT after reset")
	wantJWTStatus(t, c, c.loginJWT(email, "owner-new-pw-1"), http.StatusOK, "JWT from new password")
}

func testJWTDiesOnPasswordChange(t *testing.T, email, pw string) {
	c := registerClaimUser(t, email, pw)
	uid := c.sessionUser(c.login(email, pw))
	if err := c.store.MarkEmailVerified(context.Background(), uid); err != nil {
		t.Fatal(err)
	}
	tok, sess := c.loginJWT(email, pw), c.login(email, pw)
	wantCode(t, c.json("/auth/password", map[string]string{"current_password": pw, "password": "changed-pw-2"}, sess), http.StatusOK)
	wantJWTStatus(t, c, tok, http.StatusUnauthorized, "JWT after change")
}

func testJWTUntaggedRefused(t *testing.T, email, pw string) {
	c := registerClaimUser(t, email, pw)
	uid := c.sessionUser(c.login(email, pw))
	bare := NewJWTAuth(c.mgr.JWT().Secret, time.Hour)
	bare.Issuer = c.mgr.JWT().Issuer
	tok := mustGenerateJWT(t, bare, &BasicUser{ID: uid, Email: email})
	if _, err := c.mgr.JWT().ValidateToken(tok); err != nil {
		t.Fatalf("signature should still verify: %v", err)
	}
	wantJWTStatus(t, c, tok, http.StatusUnauthorized, "untagged JWT")
}

func TestJWTDiesWithCredentialChange(t *testing.T) {
	const email, pw = "victim@example.com", "attacker-chosen-pw-1"
	t.Run("magic-link claim", func(t *testing.T) {
		c := registerClaimUser(t, email, pw)
		tok := c.loginJWT(email, pw)
		wantJWTStatus(t, c, tok, http.StatusOK, "fresh JWT")
		c.magicLink(email)
		wantJWTStatus(t, c, tok, http.StatusUnauthorized, "squatter JWT after claim")
	})
	t.Run("passwordless account claim", func(t *testing.T) { testJWTDiesOnPasswordlessClaim(t, email) })
	t.Run("password reset", func(t *testing.T) { testJWTDiesOnPasswordReset(t, email, pw) })
	t.Run("password change", func(t *testing.T) { testJWTDiesOnPasswordChange(t, email, pw) })
	t.Run("token without a credential tag", func(t *testing.T) { testJWTUntaggedRefused(t, email, pw) })
	t.Run("rotated key keeps the tag", func(t *testing.T) {
		c := registerClaimUser(t, email, pw)
		tok := c.loginJWT(email, pw)
		j := c.mgr.JWT()
		j.PreviousSecrets, j.Secret = []string{j.Secret}, "rotated-signing-key-0123456789abcdef"
		wantJWTStatus(t, c, tok, http.StatusOK, "JWT across key rotation")
	})
	t.Run("mint for another user's address", func(t *testing.T) {
		c := registerClaimUser(t, email, pw)
		if _, err := c.mgr.JWT().GenerateToken(&BasicUser{ID: "someone-else", Email: email}); err == nil {
			t.Fatal("GenerateToken bound a token to another user's credential")
		}
	})
}

func TestJWTFailsClosedAfterUserDelete(t *testing.T) {
	r := newAuthRig(t, rigCore())
	admin := &BasicUser{ID: "admin-1", Email: "admin@example.com", Roles: []string{"admin"}}
	hash, err := HashPassword("supersecret1")
	if err != nil {
		t.Fatal(err)
	}
	r.users.mu.Lock()
	entry := &storeEntry{user: admin, hash: hash, passwordSet: true}
	r.users.users[admin.Email], r.users.byID[admin.ID] = entry, entry
	r.users.mu.Unlock()

	tok := mustGenerateJWT(t, r.mgr.JWT(), admin)
	protected := RequireAuth(r.mgr.JWT())(RequireRole("admin")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})))
	do := func() int { return serveReq(protected, http.MethodGet, "/admin", nil, withBearer(tok)).Code }
	if code := do(); code != http.StatusOK {
		t.Fatalf("pre-lifecycle status = %d, want 200", code)
	}
	r.users.mu.Lock()
	admin.Roles = []string{"user"}
	r.users.mu.Unlock()
	if do() == http.StatusOK {
		t.Error("SECURITY: [jwt-lifecycle] admin route answered 200 after role downgrade")
	}
	r.users.mu.Lock()
	admin.Roles = []string{"admin"}
	delete(r.users.users, admin.Email)
	delete(r.users.byID, admin.ID)
	r.users.mu.Unlock()
	if do() == http.StatusOK {
		t.Error("SECURITY: [jwt-lifecycle] admin route answered 200 after owner deletion")
	}
}

// ─── JWT rotation & rules ───────────────────────────────────────────────────

func TestJWT_KeyRotationAcceptsPreviousSecret(t *testing.T) {
	const oldS, newS = "old-signing-secret-aaaaaaaaaaaaa", "new-signing-secret-bbbbbbbbbbbbb"
	tok := mustGenerateJWT(t, NewJWTAuth(oldS, time.Hour), jwtRotationUser())
	rotated := NewJWTAuth(newS, time.Hour)
	rotated.PreviousSecrets = []string{oldS}
	if _, err := rotated.ValidateToken(tok); err != nil {
		t.Fatalf("rotated JWTAuth rejected previous-secret token: %v", err)
	}
}

func TestJWT_KeyRotationRejectsWhenPreviousMissing(t *testing.T) {
	tok := mustGenerateJWT(t, NewJWTAuth("old-signing-secret-aaaaaaaaaaaaa", time.Hour), jwtRotationUser())
	if _, err := NewJWTAuth("new-signing-secret-bbbbbbbbbbbbb", time.Hour).ValidateToken(tok); err == nil {
		t.Fatal("retired secret token was accepted")
	}
}

func TestJWT_KeyRotationSignsWithCurrent(t *testing.T) {
	const newS = "new-signing-secret-bbbbbbbbbbbbb"
	tok := mustGenerateJWT(t, NewJWTAuth(newS, time.Hour), jwtRotationUser())
	claims, err := NewJWTAuth(newS, time.Hour).ValidateToken(tok)
	if err != nil || claims.UserID != "user-1" {
		t.Fatalf("current-only validate = (%+v, %v)", claims, err)
	}
	retired := NewJWTAuth("third-signing-secret-ccccccccccccc", time.Hour)
	retired.PreviousSecrets = []string{"some-other-retired-secret-dddddddddddddd"}
	if _, err := retired.ValidateToken(tok); err == nil {
		t.Fatal("token validated after its secret was retired")
	}
}

func TestJWT_KeyRotationMultiplePreviousSecrets(t *testing.T) {
	const secA, secB = "previous-secret-a-aaaaaaaaaaaa", "previous-secret-b-bbbbbbbbbbb"
	rotated := NewJWTAuth("new-signing-secret-bbbbbbbbbbbbb", time.Hour)
	rotated.PreviousSecrets = []string{secA, secB}
	for _, old := range []string{secA, secB} {
		tok := mustGenerateJWT(t, NewJWTAuth(old, time.Hour), jwtRotationUser())
		if _, err := rotated.ValidateToken(tok); err != nil {
			t.Fatalf("previous secret %q rejected: %v", old, err)
		}
	}
}

func TestJWT_RotationCoversRequireAuthMiddleware(t *testing.T) {
	const oldS, newS = "old-signing-secret-aaaaaaaaaaaaa", "new-signing-secret-bbbbbbbbbbbbb"
	tok := mustGenerateJWT(t, NewJWTAuth(oldS, time.Hour), jwtRotationUser())
	rotated := NewJWTAuth(newS, time.Hour)
	rotated.PreviousSecrets = []string{oldS}
	reached := false
	h := RequireAuth(rotated)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	rec := serveReq(h, http.MethodGet, "/protected", nil, withBearer(tok))
	if !reached {
		t.Fatalf("RequireAuth rejected previous-secret JWT: status %d", rec.Code)
	}
}

func TestJWTConfig_RotationWiredFromAuthConfig(t *testing.T) {
	const prev = "previous-config-secret-fffff"
	r := newAuthRig(t, rigConfig(func(c *AuthConfig) {
		c.JWTSecret = "current-config-secret-eeeeee"
		c.JWTPreviousSecrets = []string{prev}
	}))
	ja := r.mgr.JWT()
	if ja == nil || len(ja.PreviousSecrets) != 1 || ja.PreviousSecrets[0] != prev {
		t.Fatalf("PreviousSecrets not wired: %v", ja)
	}
	if _, err := ja.ValidateToken(mustGenerateJWT(t, NewJWTAuth(prev, time.Hour), jwtRotationUser())); err != nil {
		t.Fatalf("manager JWTAuth rejected previous-config-secret token: %v", err)
	}
}

func TestJWTConfig_ProdModeRejectsPreviousOnly(t *testing.T) {
	err := New(AuthConfig{DevMode: false, JWTPreviousSecrets: []string{"a-retired-secret-gggggggggggg"}}).Init(nil)
	if err == nil || !strings.Contains(err.Error(), "JWTSecret") {
		t.Fatalf("Init err = %v, want JWTSecret failure", err)
	}
}

func TestJWTConfig_DevModeNoCurrentIgnoresPreviousOnly(t *testing.T) {
	r := newAuthRig(t, rigConfig(func(c *AuthConfig) {
		c.JWTSecret = ""
		c.JWTPreviousSecrets = []string{"orphan-previous-secret-hhhhhhh"}
	}))
	if r.mgr.JWT() == nil || r.mgr.JWT().Secret == "" {
		t.Fatal("DevMode minted no current JWTSecret")
	}
}

func TestJWTWithoutCredentialTagRefused(t *testing.T) {
	store := newMemoryUserStore()
	u := seedUser(t, store, "a@example.com", "supersecret1")
	tok := mustGenerateJWT(t, NewJWTAuth("s", time.Hour), u)
	j := NewJWTAuth("s", time.Hour)
	j.SetUserStore(store)
	c, err := j.ValidateToken(tok)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := j.resolveOwner(context.Background(), c); ok {
		t.Error("token without credential tag resolved an owner")
	}
}

func TestJWTCredentialLookupOtherUserRefused(t *testing.T) {
	store := newHookUserStore()
	u := seedUser(t, store, "a@example.com", "supersecret1")
	j := NewJWTAuth("s", time.Hour)
	j.SetUserStore(store)
	c, _ := j.ValidateToken(mustGenerateJWT(t, j, u))
	store.onFindByEmail = func(ctx context.Context, email string) (User, string, error) {
		_, hash, err := store.memoryUserStore.FindByEmail(ctx, email)
		return &BasicUser{ID: "someone-else", Email: email}, hash, err
	}
	if _, ok := j.resolveOwner(context.Background(), c); ok {
		t.Error("credential read from another user's row vouched for the token")
	}
}

func TestGenerateTokenRefusesUnknownUser(t *testing.T) {
	j := NewJWTAuth("s", time.Hour)
	j.SetUserStore(newMemoryUserStore())
	if _, err := j.GenerateToken(&BasicUser{ID: "ghost", Email: "ghost@example.com"}); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("GenerateToken for unknown user = %v, want ErrUnauthorized", err)
	}
}

func TestJWTSignsOnlyWithCurrentSecret(t *testing.T) {
	j := NewJWTAuth("current-secret", time.Hour)
	j.PreviousSecrets = []string{"old-secret"}
	tok := mustGenerateJWT(t, j, &BasicUser{ID: "u1"})
	if _, err := NewJWTAuth("current-secret", time.Hour).ValidateToken(tok); err != nil {
		t.Errorf("new token did not verify under current secret alone: %v", err)
	}
}

func TestJWTCredentialTagSurvivesRotation(t *testing.T) {
	store := newMemoryUserStore()
	u := seedUser(t, store, "a@example.com", "supersecret1")
	old := NewJWTAuth("old-secret", time.Hour)
	old.SetUserStore(store)
	tok := mustGenerateJWT(t, old, u)
	rotated := NewJWTAuth("new-secret", time.Hour)
	rotated.PreviousSecrets = []string{"old-secret"}
	rotated.SetUserStore(store)
	c, err := rotated.ValidateToken(tok)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := rotated.resolveOwner(context.Background(), c); !ok {
		t.Error("pre-rotation token lost its owner during drain window")
	}
}

func TestExtractBearerTokenNeedsBearerScheme(t *testing.T) {
	for hdr, want := range map[string]string{"Bearer abc": "abc", "bearer  abc ": "abc", "Basic abc": "", "abc": "", "": ""} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Authorization", hdr)
		if got := extractBearerToken(r); got != want {
			t.Errorf("extractBearerToken(%q) = %q, want %q", hdr, got, want)
		}
	}
}
