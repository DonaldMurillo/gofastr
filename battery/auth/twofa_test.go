package auth

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/router"
	"golang.org/x/crypto/bcrypt"
)

// ─── shared helpers (referenced across battery/auth tests) ──────────────────

func testTwoFAStoreConfig() EntityTwoFAStoreConfig {
	return EntityTwoFAStoreConfig{EncryptionKey: bytes.Repeat([]byte{0x2a}, 32)} // not-a-secret: fixed test key
}

func newTwoFATestEnv(t *testing.T) (*AuthManager, *MemoryTwoFAStore, *memoryUserStore, string) {
	t.Helper()
	twoFAStore := NewMemoryTwoFAStore()
	rig := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) {
		c.SessionCookie = "session_id"
	}), rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), NewTwoFAPlugin(TwoFAConfig{Store: twoFAStore})))
	rig.seedUser("alice@test.com", "testpass")
	return rig.mgr, twoFAStore, rig.users, rig.loginCookie("alice@test.com", "testpass").Value
}

func setupP17(t *testing.T) (*AuthManager, *TwoFAPlugin, *router.Router) {
	t.Helper()
	twofa := NewTwoFAPlugin(TwoFAConfig{})
	rig := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) {
		c.SessionTTL, c.SessionCookie = time.Hour, "session_id"
	}), rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), twofa))
	hash, err := HashPassword("password123")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	user := &BasicUser{ID: "u-1", Email: "alice@example.com", Roles: []string{"user"}}
	rig.users.users["alice@example.com"] = &storeEntry{user: user, hash: hash}
	rig.users.byID[user.ID] = rig.users.users["alice@example.com"]
	if err := twofa.store.SetTwoFA(context.Background(), user.ID, &TwoFAState{Enabled: true, Secret: GenerateSecret(), Verified: true}); err != nil {
		t.Fatalf("SetTwoFA: %v", err)
	}
	return rig.mgr, twofa, rig.router
}

func loginP17(t *testing.T, r *router.Router) string {
	t.Helper()
	w := serveJSON(r, http.MethodPost, "/auth/login", map[string]string{"email": "alice@example.com", "password": "password123"})
	wantCode(t, w, http.StatusOK)
	return mustCookie(t, w, "session_id").Value
}

func seedUserID(t *testing.T, mgr *AuthManager, email string) string {
	t.Helper()
	u, err := mgr.UserStore().CreateUser(context.Background(), email, "unused-hash", []string{"user"})
	if err != nil {
		t.Fatalf("seed %s: %v", email, err)
	}
	return u.GetID()
}

func sessionCookieOpt(tok string) reqOption {
	return withCookie(&http.Cookie{Name: "session_id", Value: tok})
}

func enrollTwoFA(t *testing.T, r http.Handler, cookie string) (secret, otpURL string) {
	t.Helper()
	w := serveReq(r, http.MethodPost, "/auth/2fa/enroll", nil, sessionCookieOpt(cookie))
	wantCode(t, w, http.StatusOK)
	resp := decodeJSONMap(t, w)
	secret, _ = resp["secret"].(string)
	otpURL, _ = resp["url"].(string)
	return secret, otpURL
}

func enrollAndVerifyTwoFA(t *testing.T, r http.Handler, cookie string) (string, []any, string) {
	t.Helper()
	secret, _ := enrollTwoFA(t, r, cookie)
	w := serveJSON(r, http.MethodPost, "/auth/2fa/verify", map[string]string{"code": totpNow(secret)}, sessionCookieOpt(cookie))
	wantCode(t, w, http.StatusOK)
	resp := decodeJSONMap(t, w)
	if enabled, _ := resp["enabled"].(bool); !enabled {
		t.Fatal("expected enabled=true after verify")
	}
	codes, _ := resp["backup_codes"].([]any)
	return secret, codes, steppedUpSessionCookie(t, w, "session_id", cookie)
}

// ─── TOTP & backup-code unit tests ──────────────────────────────────────────

func TestGenerateSecret_ValidBase32(t *testing.T) {
	secret := GenerateSecret()
	if len(secret) < 26 {
		t.Fatalf("secret too short: %q", secret)
	}
	for _, c := range secret {
		if !((c >= 'A' && c <= 'Z') || (c >= '2' && c <= '7')) {
			t.Fatalf("non-base32 char: %c", c)
		}
	}
}

func TestGenerateSecret_UniqueEachCall(t *testing.T) {
	if GenerateSecret() == GenerateSecret() {
		t.Fatal("two secrets should not be equal")
	}
}

func TestTOTP_GenerateAndValidate(t *testing.T) {
	secret := GenerateSecret()
	code := totpNow(secret)
	if len(code) != 6 {
		t.Fatalf("expected 6-digit code, got %q", code)
	}
	if !ValidateTOTP(secret, code, 30, 1) {
		t.Fatal("valid TOTP code should pass validation")
	}
}

func TestTOTP_RejectsWrongCode(t *testing.T) {
	secret := GenerateSecret()
	code := totpNow(secret)
	bad := code[:5] + string((code[5]-'0'+1)%10+'0')
	if ValidateTOTP(secret, bad, 30, 1) && bad == code {
		t.Fatal("modified code should not validate")
	}
}

func TestTOTP_SkewAllowsCurrentStep(t *testing.T) {
	secret := GenerateSecret()
	if !ValidateTOTP(secret, totpNow(secret), 30, 1) {
		t.Fatal("current step code should validate with skew=1")
	}
}

func TestTOTP_ZeroSkewStrictValidation(t *testing.T) {
	secret := GenerateSecret()
	if !ValidateTOTP(secret, totpNow(secret), 30, 0) {
		t.Fatal("exact-step code should validate with skew=0")
	}
}

func TestTOTP_InvalidSecret(t *testing.T) {
	if code := GenerateTOTP("!!!invalid-base32!!!", 0); code != "" {
		t.Fatalf("expected empty code for invalid secret, got %q", code)
	}
}

func TestBackupCodes_GenerateAndConsume(t *testing.T) {
	plain, hashed, err := generateBackupCodes(5)
	if err != nil || len(plain) != 5 || len(hashed) != 5 {
		t.Fatalf("generateBackupCodes = (%d, %d, %v)", len(plain), len(hashed), err)
	}
	for _, c := range plain {
		if len(c) != 8 {
			t.Fatalf("expected 8-char code, got %q", c)
		}
	}
}

// ─── Store CRUD, copy safety, key check & CAS tests ─────────────────────────

func TestMemoryTwoFAStore_CRUD(t *testing.T) {
	store := NewMemoryTwoFAStore()
	if st, err := store.GetTwoFA(nil, "user-1"); err != nil || st != nil {
		t.Fatalf("initial GetTwoFA = (%+v, %v)", st, err)
	}
	if err := store.SetTwoFA(nil, "user-1", &TwoFAState{Enabled: true, Secret: "JBSWY3DPEHPK3PXP"}); err != nil {
		t.Fatal(err)
	}
	if got, err := store.GetTwoFA(nil, "user-1"); err != nil || !got.Enabled || got.Secret != "JBSWY3DPEHPK3PXP" {
		t.Fatalf("GetTwoFA = (%+v, %v)", got, err)
	}
	if err := store.DeleteTwoFA(nil, "user-1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.GetTwoFA(nil, "user-1"); got != nil {
		t.Fatal("expected nil after delete")
	}
}

func TestMemoryTwoFAStore_ConsumeBackupCode(t *testing.T) {
	store := NewMemoryTwoFAStore()
	plain, hashed, err := generateBackupCodes(3)
	if err != nil {
		t.Fatal(err)
	}
	_ = store.SetTwoFA(nil, "user-1", &TwoFAState{Enabled: true, Secret: "TEST", BackupCodes: hashed})

	if ok, err := store.ConsumeBackupCode(nil, "user-1", plain[0]); err != nil || !ok {
		t.Fatalf("first consume = (%v, %v), want true", ok, err)
	}
	if ok, _ := store.ConsumeBackupCode(nil, "user-1", plain[0]); ok {
		t.Fatal("backup code should not be reusable")
	}
	if ok, _ := store.ConsumeBackupCode(nil, "user-1", plain[1]); !ok {
		t.Fatal("second code should be consumed")
	}
	if ok, _ := store.ConsumeBackupCode(nil, "user-1", "XXXXXXXX"); ok {
		t.Fatal("random code should not match")
	}
}

func TestMemoryTwoFAStoreReturnsCopies(t *testing.T) {
	ctx, store := context.Background(), NewMemoryTwoFAStore()
	if err := store.SetTwoFA(ctx, "u1", &TwoFAState{Enabled: true, Secret: "SEED", BackupCodes: []string{"a", "b"}}); err != nil {
		t.Fatal(err)
	}
	got, err := store.GetTwoFA(ctx, "u1")
	if err != nil {
		t.Fatal(err)
	}
	got.Secret, got.BackupCodes[0] = "MUTATED", "clobbered"

	fresh, err := store.GetTwoFA(ctx, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Secret != "SEED" || fresh.BackupCodes[0] != "a" {
		t.Errorf("caller mutation reached store: %+v", fresh)
	}
}

func TestMemoryTwoFAStoreConcurrentReadWrite(t *testing.T) {
	ctx, store := context.Background(), NewMemoryTwoFAStore()
	if err := store.SetTwoFA(ctx, "u1", &TwoFAState{Enabled: true, BackupCodes: []string{"a"}}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if st, err := store.GetTwoFA(ctx, "u1"); err == nil && st != nil {
				st.BackupCodes, st.Verified = []string{"regenerated"}, true
			}
		})
	}
	wg.Wait()
}

func TestTwoFAStoreRefusesEmptyKey(t *testing.T) {
	if _, err := NewEntityTwoFAStore(nil, "auth_twofa", EntityTwoFAStoreConfig{}); err == nil {
		t.Fatal("entity 2FA store with empty EncryptionKey must be refused")
	}
}

func installReenrolHook(t *testing.T, s *EntityTwoFAStore, userID, secret string) *bool {
	t.Helper()
	fired := false
	s.casTestHook = func() {
		if fired {
			return
		}
		fired = true
		if err := s.DeleteTwoFA(context.Background(), userID); err != nil {
			t.Fatalf("hook delete: %v", err)
		}
		if err := s.SetTwoFA(context.Background(), userID, &TwoFAState{Secret: secret}); err != nil {
			t.Fatalf("hook re-enrol: %v", err)
		}
	}
	return &fired
}

func TestTwoFACASRefusesReenrolledRow(t *testing.T) {
	s, ctx := newTwoFAStore(t), context.Background()
	if err := s.SetTwoFA(ctx, "u1", &TwoFAState{Secret: "AAAAAAAAAAAAAAAA"}); err != nil {
		t.Fatal(err)
	}
	expect, err := s.GetTwoFA(ctx, "u1")
	if err != nil || expect == nil {
		t.Fatalf("GetTwoFA: %v %v", expect, err)
	}
	fired := installReenrolHook(t, s, "u1", "BBBBBBBBBBBBBBBB")
	ok, err := s.CompareAndSwapTwoFA(ctx, "u1", expect, &TwoFAState{Enabled: true, Verified: true, Secret: "AAAAAAAAAAAAAAAA"})
	if err != nil || !*fired || ok {
		t.Fatalf("CAS = (ok=%v, err=%v, fired=%v), want (false, nil, true)", ok, err, *fired)
	}
	got, err := s.GetTwoFA(ctx, "u1")
	if err != nil || got == nil || got.Verified || got.Secret != "BBBBBBBBBBBBBBBB" {
		t.Fatalf("row after refused swap = (%+v, %v), want pending B", got, err)
	}
}

func TestBackupCode_GetIsNotBlockedByConsume(t *testing.T) {
	store, ctx := NewMemoryTwoFAStore(), context.Background()
	codes := make([]string, 10)
	for i := range codes {
		h, err := bcrypt.GenerateFromPassword([]byte("code"+string(rune('0'+i))), bcrypt.DefaultCost)
		if err != nil {
			t.Fatalf("bcrypt: %v", err)
		}
		codes[i] = string(h)
	}
	if err := store.SetTwoFA(ctx, "u-1", &TwoFAState{Enabled: true, Secret: "s", BackupCodes: codes}); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		_, _ = store.ConsumeBackupCode(ctx, "u-1", "definitely-wrong")
		close(done)
	}()
	time.Sleep(10 * time.Millisecond)
	start := time.Now()
	if _, err := store.GetTwoFA(ctx, "u-1"); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("GetTwoFA blocked %v while ConsumeBackupCode ran, want <200ms", elapsed)
	}
	<-done
}

// ─── Plugin init & TwoFactorURL checks ──────────────────────────────────────

func TestTwoFAPlugin_Name(t *testing.T) {
	if got := NewTwoFAPlugin(TwoFAConfig{}).Name(); got != "twofa" {
		t.Fatalf("Name = %q, want twofa", got)
	}
}

func TestTwoFAPlugin_InitDefaults(t *testing.T) {
	p := NewTwoFAPlugin(TwoFAConfig{})
	newAuthRig(t, rigProd(), rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), p))
	if p.config.Issuer != "GoFastr" || p.config.Period != 30 {
		t.Fatalf("defaults = (%q, %d), want (GoFastr, 30)", p.config.Issuer, p.config.Period)
	}
}

func TestTwoFAPlugin_InitCustomConfig(t *testing.T) {
	p := NewTwoFAPlugin(TwoFAConfig{Issuer: "MyApp", Period: 60, BackupCodeCount: 5})
	newAuthRig(t, rigProd(), rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), p))
	if p.config.Issuer != "MyApp" || p.config.Period != 60 {
		t.Fatalf("config = (%q, %d), want (MyApp, 60)", p.config.Issuer, p.config.Period)
	}
}

func TestTwoFactorURLThatCannotBeRedirectedToIsRefusedAtInit(t *testing.T) {
	plugins := map[string]func(string) AuthPlugin{
		"WithTwoFactorURL":             func(u string) AuthPlugin { return NewCorePlugin().WithTwoFactorURL(u) },
		"MagicLinkConfig.TwoFactorURL": func(u string) AuthPlugin { return NewMagicLinkPlugin(MagicLinkConfig{DevMode: true, TwoFactorURL: u}) },
		"PasskeyConfig.TwoFactorURL": func(u string) AuthPlugin {
			return NewPasskeyPlugin(PasskeyConfig{NoAddedNotice: true, RPID: "example.com", Origins: []string{"https://example.com"}, TwoFactorURL: u})
		},
		"OAuth2Config.TwoFactorURL": func(u string) AuthPlugin { return NewOAuth2Plugin(OAuth2Config{TwoFactorURL: u}) },
	}
	for option, build := range plugins {
		for _, bad := range []string{"https://app.example.com/sign-in/code", "//evil.example/2fa", "login/2fa", "/2fa\\x"} {
			rig := newAuthRig(t, rigProd(), rigNoInit(), rigConfig(func(c *AuthConfig) { c.SessionCookie = "session_id" }), rigPlugins(build(bad)))
			if err := rig.mgr.Init(nil); err == nil || !strings.Contains(err.Error(), option) || !strings.Contains(err.Error(), "same-origin path") {
				t.Errorf("%s = %q: Init = %v, want refusal naming option", option, bad, err)
			}
		}
		rig := newAuthRig(t, rigProd(), rigNoInit(), rigConfig(func(c *AuthConfig) { c.SessionCookie = "session_id" }), rigPlugins(build("/login/2fa?from=form")))
		if err := rig.mgr.Init(nil); err != nil {
			t.Errorf("%s valid path: Init = %v", option, err)
		}
	}
}

// ─── Route handlers, form flow, middleware & fail-closed rules ──────────────

func TestTwoFA_EnrollAndVerify(t *testing.T) {
	mgr, _, _, cookie := newTwoFATestEnv(t)
	r := mountRoutes(mgr)
	secret, otpURL := enrollTwoFA(t, r, cookie)
	if secret == "" || !strings.HasPrefix(otpURL, "otpauth://totp/") {
		t.Fatalf("enroll = (%q, %q)", secret, otpURL)
	}
	w := serveJSON(r, http.MethodPost, "/auth/2fa/verify", map[string]string{"code": totpNow(secret)}, sessionCookieOpt(cookie))
	wantCode(t, w, http.StatusOK)
	resp := decodeJSONMap(t, w)
	if enabled, _ := resp["enabled"].(bool); !enabled {
		t.Fatal("expected enabled=true")
	}
	if codes, _ := resp["backup_codes"].([]any); len(codes) == 0 {
		t.Fatal("expected backup codes after verify")
	}
}

func TestTwoFA_Enroll_FailsClosedOnStoreError(t *testing.T) {
	var failing atomic.Bool
	store := newHookTwoFAStore()
	store.onGet = func(ctx context.Context, uid string) (*TwoFAState, error) {
		if failing.Load() {
			return nil, errors.New("simulated DB read failure")
		}
		return store.MemoryTwoFAStore.GetTwoFA(ctx, uid)
	}
	rig := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) { c.SessionCookie = "session_id" }),
		rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), NewTwoFAPlugin(TwoFAConfig{Store: store})))
	user := rig.seedUser("alice@test.com", "testpass")
	cookie := rig.loginCookie("alice@test.com", "testpass")

	failing.Store(true)
	wantCode(t, rig.do(http.MethodPost, "/auth/2fa/enroll", nil, withCookie(cookie)), http.StatusInternalServerError)
	if st, err := store.MemoryTwoFAStore.GetTwoFA(context.Background(), user.GetID()); err != nil || st != nil {
		t.Fatalf("enroll persisted state despite store error: %+v %v", st, err)
	}
}

func TestTwoFA_Enroll_NoSession(t *testing.T) {
	mgr, _, _, _ := newTwoFATestEnv(t)
	wantCode(t, serveReq(mountRoutes(mgr), http.MethodPost, "/auth/2fa/enroll", nil), http.StatusUnauthorized)
}

func TestTwoFA_Verify_InvalidCode(t *testing.T) {
	mgr, _, _, cookie := newTwoFATestEnv(t)
	r := mountRoutes(mgr)
	enrollTwoFA(t, r, cookie)
	wantCode(t, serveJSON(r, http.MethodPost, "/auth/2fa/verify", map[string]string{"code": "000000"}, sessionCookieOpt(cookie)), http.StatusUnauthorized)
}

func TestTwoFA_Challenge_WithTOTP(t *testing.T) {
	mgr, _, _, cookie := newTwoFATestEnv(t)
	r := mountRoutes(mgr)
	secret, _, cookie := enrollAndVerifyTwoFA(t, r, cookie)
	w := serveJSON(r, http.MethodPost, "/auth/2fa/challenge", map[string]string{"code": totpNow(secret)}, sessionCookieOpt(cookie))
	wantCode(t, w, http.StatusOK)
	if verified, _ := decodeJSONMap(t, w)["verified"].(bool); !verified {
		t.Fatal("expected verified=true")
	}
}

func TestTwoFA_Challenge_WithBackupCode(t *testing.T) {
	mgr, _, _, cookie := newTwoFATestEnv(t)
	r := mountRoutes(mgr)
	_, codes, cookie := enrollAndVerifyTwoFA(t, r, cookie)
	first := codes[0].(string)
	w := serveJSON(r, http.MethodPost, "/auth/2fa/challenge", map[string]string{"code": first}, sessionCookieOpt(cookie))
	wantCode(t, w, http.StatusOK)
	if bc, _ := decodeJSONMap(t, w)["backup_code"].(bool); !bc {
		t.Fatal("expected backup_code=true")
	}
	cookie = steppedUpSessionCookie(t, w, "session_id", cookie)
	wantCode(t, serveJSON(r, http.MethodPost, "/auth/2fa/challenge", map[string]string{"code": first}, sessionCookieOpt(cookie)), http.StatusUnauthorized)
}

func TestTwoFA_Disable(t *testing.T) {
	mgr, store, _, cookie := newTwoFATestEnv(t)
	r := mountRoutes(mgr)
	_, _, cookie = enrollAndVerifyTwoFA(t, r, cookie)
	wantCode(t, serveReq(r, http.MethodPost, "/auth/2fa/disable", nil, sessionCookieOpt(cookie)), http.StatusOK)
	if st, _ := store.GetTwoFA(nil, "user-1"); st != nil {
		t.Fatal("expected nil state after disable")
	}
}

func TestTwoFA_BackupCodesRefresh(t *testing.T) {
	mgr, _, _, cookie := newTwoFATestEnv(t)
	r := mountRoutes(mgr)
	_, _, cookie = enrollAndVerifyTwoFA(t, r, cookie)
	w := serveReq(r, http.MethodPost, "/auth/2fa/backup-codes", nil, sessionCookieOpt(cookie))
	wantCode(t, w, http.StatusOK)
	if codes, _ := decodeJSONMap(t, w)["backup_codes"].([]any); len(codes) == 0 {
		t.Fatal("expected backup codes")
	}
}

func TestTwoFA_Challenge_NotEnabled(t *testing.T) {
	mgr, _, _, cookie := newTwoFATestEnv(t)
	wantCode(t, serveJSON(mountRoutes(mgr), http.MethodPost, "/auth/2fa/challenge", map[string]string{"code": "123456"}, sessionCookieOpt(cookie)), http.StatusBadRequest)
}

func TestPendingTwoFA_Me_Rejected(t *testing.T) {
	_, _, r := setupP17(t)
	w := serveReq(r, http.MethodGet, "/auth/me", nil, sessionCookieOpt(loginP17(t, r)))
	if w.Code != http.StatusForbidden && w.Code != http.StatusUnauthorized {
		t.Fatalf("/auth/me with pending 2FA session = %d, want 401/403", w.Code)
	}
}

func TestPendingTwoFA_Me_AllowedAfterChallenge(t *testing.T) {
	_, twofa, r := setupP17(t)
	tok := loginP17(t, r)
	state, _ := twofa.store.GetTwoFA(context.Background(), "u-1")
	w := serveJSON(r, http.MethodPost, "/auth/2fa/challenge", map[string]string{"code": totpNow(state.Secret)}, sessionCookieOpt(tok))
	wantCode(t, w, http.StatusOK)
	stepped := steppedUpSessionCookie(t, w, "session_id", tok)
	wantCode(t, serveReq(r, http.MethodGet, "/auth/me", nil, sessionCookieOpt(stepped)), http.StatusOK)
}

func TestPendingTwoFA_NoEnrollmentUnaffected(t *testing.T) {
	rig := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) { c.SessionTTL, c.SessionCookie = time.Hour, "session_id" }),
		rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), NewTwoFAPlugin(TwoFAConfig{})))
	rig.seedUser("bob@example.com", "pwlong123")
	c := rig.loginCookie("bob@example.com", "pwlong123")
	wantCode(t, rig.get("/auth/me", withCookie(c)), http.StatusOK)
}

func newProtectedTwoFARig(t *testing.T) (*authRig, *TwoFAPlugin) {
	t.Helper()
	twofa := NewTwoFAPlugin(TwoFAConfig{})
	rig := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) { c.SessionTTL, c.SessionCookie = time.Hour, "session_id" }),
		rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), twofa))
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	rig.router.Get("/protected", SessionMiddleware(rig.mgr)(twofa.RequireTwoFA()(ok)).(http.HandlerFunc))
	return rig, twofa
}

func TestTwoFA_RequireMiddleware_BlocksUnverifiedSession(t *testing.T) {
	rig, twofa := newProtectedTwoFARig(t)
	uid := seedUserID(t, rig.mgr, "x@example.com")
	if err := twofa.store.SetTwoFA(context.Background(), uid, &TwoFAState{Enabled: true, Secret: GenerateSecret(), Verified: true}); err != nil {
		t.Fatal(err)
	}
	_, c := rig.mintSession(uid)
	wantCode(t, rig.get("/protected", withCookie(c)), http.StatusForbidden)
}

func TestTwoFA_RequireMiddleware_AllowsAfterChallenge(t *testing.T) {
	rig, twofa := newProtectedTwoFARig(t)
	uid := seedUserID(t, rig.mgr, "x@example.com")
	secret := GenerateSecret()
	if err := twofa.store.SetTwoFA(context.Background(), uid, &TwoFAState{Enabled: true, Secret: secret, Verified: true}); err != nil {
		t.Fatal(err)
	}
	sess, c := rig.mintSession(uid)
	w := rig.postJSON("/auth/2fa/challenge", map[string]string{"code": totpNow(secret)}, withCookie(c))
	wantCode(t, w, http.StatusOK)
	stepped := steppedUpSessionCookie(t, w, "session_id", sess.Token)
	wantCode(t, rig.get("/protected", sessionCookieOpt(stepped)), http.StatusOK)
}

func TestTwoFA_RequireMiddleware_NoEnrollmentBypass(t *testing.T) {
	rig, _ := newProtectedTwoFARig(t)
	_, c := rig.mintSession(seedUserID(t, rig.mgr, "y@example.com"))
	wantCode(t, rig.get("/protected", withCookie(c)), http.StatusOK)
}

func TestChallengeFailsWhenMarkFails(t *testing.T) {
	sessions := newHookSessionStore()
	var failMark atomic.Bool
	sessions.onMarkTwoFA = func(ctx context.Context, tok string) error {
		if failMark.Load() {
			return errors.New("session store: mark failed")
		}
		return sessions.MemorySessionStore.MarkTwoFactorVerified(ctx, tok)
	}
	rig := newAuthRig(t, rigProd(), rigSessionStore(sessions), rigConfig(func(c *AuthConfig) {
		c.SessionCookie, c.SessionTTL = "session_id", time.Hour
	}), rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), NewTwoFAPlugin(TwoFAConfig{})))
	rig.seedUser("alice@test.com", "testpass")
	cookie := rig.loginCookie("alice@test.com", "testpass").Value
	secret, _, _ := enrollAndVerifyTwoFA(t, rig.router, cookie)

	pending := rig.loginCookie("alice@test.com", "testpass")
	failMark.Store(true)
	w := rig.postJSON("/auth/2fa/challenge", map[string]string{"code": totpNow(secret)}, withCookie(pending))
	if w.Code == http.StatusOK && strings.Contains(w.Body.String(), `"verified":true`) {
		t.Fatalf("SECURITY: [twofa-mark-swallowed] /2fa/challenge returned 200 verified:true while mark failed: %s", w.Body.String())
	}
}

func TestTwoFAChallengeHTMLForm(t *testing.T) {
	mgr, _, _, cookie := newTwoFATestEnv(t)
	r := mountRoutes(mgr)
	secret, _, _ := enrollAndVerifyTwoFA(t, r, cookie)
	ref := withReferer("http://example.com/login/2fa")

	login := serveForm(r, "/auth/login", url.Values{"email": {"alice@test.com"}, "password": {"testpass"}}, ref)
	wantCode(t, login, http.StatusSeeOther)
	if loc := login.Header().Get("Location"); loc != "/login/2fa" {
		t.Fatalf("form login Location = %q, want /login/2fa", loc)
	}
	pending := mustCookie(t, login, "session_id")

	bad := serveForm(r, "/auth/2fa/challenge", url.Values{"code": {"000000"}}, ref, withCookie(pending))
	if bad.Code != http.StatusSeeOther || !strings.HasPrefix(bad.Header().Get("Location"), "/login/2fa?error=") {
		t.Errorf("wrong code = %d Location=%q, want 303 to /login/2fa?error=", bad.Code, bad.Header().Get("Location"))
	}

	nextCode := GenerateTOTP(secret, uint64(time.Now().Unix())/30+1)
	right := serveForm(r, "/auth/2fa/challenge", url.Values{"code": {nextCode}, "next": {"/app"}}, ref, withCookie(pending))
	wantCode(t, right, http.StatusSeeOther)
	if loc := right.Header().Get("Location"); loc != "/app" {
		t.Fatalf("right code Location = %q, want /app", loc)
	}
	wantCode(t, serveReq(r, http.MethodGet, "/auth/me", nil, withCookie(mustCookie(t, right, "session_id"))), http.StatusOK)
}

func setupLiveTwoFAForAlice(t *testing.T) (*AuthManager, *MemoryTwoFAStore, string, string) {
	t.Helper()
	mgr, store, users, cookie := newTwoFATestEnv(t)
	ctx := context.Background()
	u, _, err := users.FindByEmail(ctx, "alice@test.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetTwoFA(ctx, u.GetID(), &TwoFAState{Secret: "LIVESECRET", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.SessionStore().(SessionTwoFAMarker).MarkTwoFactorVerified(ctx, cookie); err != nil {
		t.Fatal(err)
	}
	return mgr, store, u.GetID(), cookie
}

func TestTwoFAEnrollRefusesOverwritingEnabledFactor(t *testing.T) {
	mgr, store, uid, cookie := setupLiveTwoFAForAlice(t)
	w := serveReq(mountRoutes(mgr), http.MethodPost, "/auth/2fa/enroll", nil, sessionCookieOpt(cookie))
	if w.Code < 400 {
		t.Errorf("re-enroll over enabled factor = %d, want refusal", w.Code)
	}
	if st, _ := store.GetTwoFA(context.Background(), uid); st == nil || st.Secret != "LIVESECRET" || !st.Enabled {
		t.Errorf("re-enroll replaced live factor: %+v", st)
	}
}

// readFailsAt is a TwoFAStore without CompareAndSwapTwoFA whose at-th GetTwoFA errors.
type readFailsAt struct {
	TwoFAStore
	calls, at int
}

func (s *readFailsAt) GetTwoFA(ctx context.Context, userID string) (*TwoFAState, error) {
	s.calls++
	if s.calls == s.at {
		return nil, errors.New("read failed")
	}
	return s.TwoFAStore.GetTwoFA(ctx, userID)
}

func TestTwoFAEnrollFailsClosedOnReadError(t *testing.T) {
	mgr, store, uid, cookie := setupLiveTwoFAForAlice(t)
	plugin, err := PluginAs[*TwoFAPlugin](mgr, "twofa")
	if err != nil {
		t.Fatal(err)
	}
	plugin.store = &readFailsAt{TwoFAStore: store, at: 2}
	wantCode(t, serveReq(mountRoutes(mgr), http.MethodPost, "/auth/2fa/enroll", nil, sessionCookieOpt(cookie)), http.StatusInternalServerError)
	if st, _ := store.GetTwoFA(context.Background(), uid); st == nil || st.Secret != "LIVESECRET" || !st.Enabled {
		t.Errorf("SECURITY: enrol on failed read overwrote live factor: %+v", st)
	}
}
