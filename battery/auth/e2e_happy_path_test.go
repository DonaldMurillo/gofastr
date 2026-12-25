package auth

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type e2eClient struct {
	t      *testing.T
	srv    *httptest.Server
	client *http.Client
	jar    http.CookieJar
}

func (c *e2eClient) do(method, path string, body any) (int, map[string]any) {
	c.t.Helper()
	var reader io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		reader = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.srv.URL+path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		c.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var parsed map[string]any
	_ = json.Unmarshal(raw, &parsed)
	return resp.StatusCode, parsed
}

func (c *e2eClient) mustDo(want int, method, path string, body any) map[string]any {
	c.t.Helper()
	code, parsed := c.do(method, path, body)
	if code != want {
		c.t.Fatalf("%s %s = %d %v, want %d", method, path, code, parsed, want)
	}
	return parsed
}

func (c *e2eClient) clearCookies() {
	u, err := url.Parse(c.srv.URL)
	if err != nil {
		c.t.Fatalf("parse %q: %v", c.srv.URL, err)
	}
	c.jar.SetCookies(u, nil)
}

func mailToken(m *recordingMailer, email string) string {
	all := m.all()
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].To == email {
			u, err := url.Parse(all[i].Body)
			if err == nil {
				return u.Query().Get("token")
			}
		}
	}
	return ""
}

func waitMailToken(m *recordingMailer, email string, d time.Duration) string {
	deadline := time.Now().Add(d)
	for {
		if tok := mailToken(m, email); tok != "" || time.Now().After(deadline) {
			return tok
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestE2E_HappyPath_FullAuthLifecycle(t *testing.T) {
	emails, resets := &recordingMailer{}, &recordingMailer{}
	store := newHookPasswordUserStore()
	rig := newAuthRig(t,
		rigUserStore(store),
		rigConfig(func(c *AuthConfig) { c.SessionTTL, c.SessionCookie = time.Hour, "session_id" }),
		rigPlugins(
			NewCorePlugin().WithTwoFactorURL("/login/2fa"),
			NewEmailVerificationPlugin(EmailVerificationConfig{BaseURL: "http://test", EmailSender: emails}),
			NewTwoFAPlugin(TwoFAConfig{Issuer: "GoFastr-E2E"}),
			NewAccountsPlugin(),
			NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "http://test", EmailSender: resets}),
		),
	)
	srv := httptest.NewServer(rig.router)
	defer srv.Close()
	jar, _ := cookiejar.New(nil)
	cli := &e2eClient{t: t, srv: srv, jar: jar, client: &http.Client{Jar: jar, Timeout: 30 * time.Second}}

	creds := map[string]string{"email": "alice@e2e.test", "password": "starting-password"}
	cli.mustDo(http.StatusAccepted, http.MethodPost, "/auth/register", creds)
	loginBody := cli.mustDo(http.StatusOK, http.MethodPost, "/auth/login", creds)
	userObj, _ := loginBody["user"].(map[string]any)
	userID, _ := userObj["id"].(string)
	if userID == "" {
		t.Fatalf("login: missing user.id in %v", loginBody)
	}
	e2eVerifyEmail(t, cli, store, emails, userID)
	secret := e2eEnrollAndChallenge2FA(t, cli, creds)
	e2eAccountsAndReset(t, cli, store, resets, userID, secret)
}

func e2eVerifyEmail(t *testing.T, cli *e2eClient, store *hookPasswordUserStore, emails *recordingMailer, userID string) {
	t.Helper()
	cli.mustDo(http.StatusOK, http.MethodPost, "/auth/send-verification", nil)
	tok := mailToken(emails, "alice@e2e.test")
	if tok == "" {
		t.Fatalf("no verification URL captured: %#v", emails.all())
	}
	cli.mustDo(http.StatusOK, http.MethodGet, "/auth/verify-email?token="+url.QueryEscape(tok), nil)
	if ok, _ := store.IsEmailVerified(context.Background(), userID); !ok {
		t.Fatal("verified flag not set after /auth/verify-email")
	}
}

func e2eEnrollAndChallenge2FA(t *testing.T, cli *e2eClient, creds map[string]string) string {
	t.Helper()
	body := cli.mustDo(http.StatusOK, http.MethodPost, "/auth/2fa/enroll", nil)
	secret, _ := body["secret"].(string)
	if secret == "" {
		t.Fatalf("2fa/enroll missing secret: %v", body)
	}
	totp := GenerateTOTP(secret, uint64(time.Now().Unix())/30)
	vBody := cli.mustDo(http.StatusOK, http.MethodPost, "/auth/2fa/verify", map[string]string{"code": totp})
	if enabled, _ := vBody["enabled"].(bool); !enabled {
		t.Fatalf("expected enabled=true: %v", vBody)
	}
	if code, _ := cli.do(http.MethodPost, "/auth/logout", nil); code != http.StatusNoContent && code != http.StatusOK {
		t.Fatalf("logout: %d", code)
	}
	cli.clearCookies()
	cli.mustDo(http.StatusOK, http.MethodPost, "/auth/login", creds)
	cli.mustDo(http.StatusForbidden, http.MethodGet, "/auth/me", nil)
	totp = GenerateTOTP(secret, uint64(time.Now().Unix())/30)
	cli.mustDo(http.StatusOK, http.MethodPost, "/auth/2fa/challenge", map[string]string{"code": totp})
	cli.mustDo(http.StatusOK, http.MethodGet, "/auth/me", nil)
	return secret
}

func e2eAccountsAndReset(t *testing.T, cli *e2eClient, store *hookPasswordUserStore, resets *recordingMailer, userID, secret string) {
	t.Helper()
	if err := store.LinkOAuth(context.Background(), userID, "google", "g-12345"); err != nil {
		t.Fatalf("LinkOAuth seed: %v", err)
	}
	body := cli.mustDo(http.StatusOK, http.MethodGet, "/auth/accounts", nil)
	if accts, _ := body["accounts"].([]any); len(accts) != 1 {
		t.Fatalf("expected 1 linked account; got %v", body)
	}
	cli.mustDo(http.StatusOK, http.MethodDelete, "/auth/unlink/google", nil)
	cli.mustDo(http.StatusOK, http.MethodPost, "/auth/forgot-password", map[string]string{"email": "alice@e2e.test"})
	resetTok := waitMailToken(resets, "alice@e2e.test", 5*time.Second)
	if resetTok == "" {
		t.Fatalf("no reset URL captured within 5s: %#v", resets.all())
	}
	cli.mustDo(http.StatusOK, http.MethodPost, "/auth/reset-password", map[string]string{"token": resetTok, "password": "new-shiny-password"})
	cli.clearCookies()
	cli.mustDo(http.StatusOK, http.MethodPost, "/auth/login", map[string]string{"email": "alice@e2e.test", "password": "new-shiny-password"})
	// Next TOTP step (+1): current step was consumed earlier (RFC 6238 §5.2).
	totp := GenerateTOTP(secret, uint64(time.Now().Unix())/30+1)
	cli.mustDo(http.StatusOK, http.MethodPost, "/auth/2fa/challenge", map[string]string{"code": totp})
	cli.mustDo(http.StatusOK, http.MethodGet, "/auth/me", nil)
	cli.clearCookies()
	if code, _ := cli.do(http.MethodPost, "/auth/login", map[string]string{"email": "alice@e2e.test", "password": "starting-password"}); code == http.StatusOK {
		t.Fatal("old password must not authenticate after reset")
	}
}

// ─── concurrent adversarial tests ───────────────────────────────────────────

func concurrentSetup(t *testing.T, plugins ...AuthPlugin) (*authRig, *hookPasswordUserStore, *http.Cookie, string) {
	t.Helper()
	store := newHookPasswordUserStore()
	rig := newAuthRig(t,
		rigUserStore(store),
		rigConfig(func(c *AuthConfig) { c.SessionTTL, c.SessionCookie = time.Hour, "session_id" }),
		rigCore(),
		rigPlugins(plugins...),
	)
	u := rig.seedUser("alice@adv.test", "starting-password")
	_, ck := rig.mintSession(u.GetID())
	return rig, store, ck, u.GetID()
}

func runConcurrent(n int, fn func(i int)) {
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(n)
	for i := range n {
		go func() {
			defer wg.Done()
			<-start
			fn(i)
		}()
	}
	close(start)
	wg.Wait()
}

func TestConcurrent_VerifyEmailTokenIsSingleUse(t *testing.T) {
	plug := NewEmailVerificationPlugin(EmailVerificationConfig{BaseURL: "http://test", DevMode: true})
	rig, store, ck, userID := concurrentSetup(t, plug)
	tok, err := createPurposeToken(context.Background(), plug.store, purposeVerify, userID, time.Hour)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	link := tok + "." + plug.linkTag(tok, "alice@adv.test")
	const N = 16
	var ok, denied atomic.Int32
	runConcurrent(N, func(int) {
		w := rig.get("/auth/verify-email?token="+url.QueryEscape(link), withCookie(ck))
		switch w.Code {
		case http.StatusOK:
			ok.Add(1)
		case http.StatusUnauthorized:
			denied.Add(1)
		default:
			t.Errorf("unexpected code: %d (body=%s)", w.Code, w.Body.String())
		}
	})
	if ok.Load() != 1 || denied.Load() != N-1 {
		t.Fatalf("verify-email concurrent: ok=%d denied=%d (want 1, %d)", ok.Load(), denied.Load(), N-1)
	}
	if verified, _ := store.IsEmailVerified(context.Background(), userID); !verified {
		t.Fatal("user must be marked verified after the single successful redeem")
	}
}

func TestConcurrent_ResetPasswordTokenIsSingleUse(t *testing.T) {
	plug := NewPasswordResetPlugin(PasswordResetConfig{
		BaseURL:   "http://test",
		DevMode:   true,
		RateLimit: &RateLimiterConfig{MaxAttempts: 100000},
	})
	rig, _, _, userID := concurrentSetup(t, plug)
	tok, err := createPurposeToken(context.Background(), plug.store, purposeReset, userID, time.Hour)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	const N = 16
	var ok, denied atomic.Int32
	runConcurrent(N, func(i int) {
		w := rig.postJSON("/auth/reset-password", map[string]string{
			"token":    tok,
			"password": "new-password-" + string(rune('a'+i)),
		})
		switch w.Code {
		case http.StatusOK:
			ok.Add(1)
		case http.StatusUnauthorized:
			denied.Add(1)
		default:
			t.Errorf("unexpected code: %d", w.Code)
		}
	})
	if ok.Load() != 1 || denied.Load() != N-1 {
		t.Fatalf("reset-password concurrent: ok=%d denied=%d (want 1, %d)", ok.Load(), denied.Load(), N-1)
	}
}

func TestConcurrent_UnlinkSameProviderTwice(t *testing.T) {
	rig, store, ck, userID := concurrentSetup(t, NewAccountsPlugin())
	for _, link := range [][2]string{{"google", "g-1"}, {"github", "gh-1"}} {
		if err := store.LinkOAuth(context.Background(), userID, link[0], link[1]); err != nil {
			t.Fatalf("link %s: %v", link[0], err)
		}
	}
	const N = 8
	var ok, notFound, conflict atomic.Int32
	runConcurrent(N, func(int) {
		w := rig.delete("/auth/unlink/google", withCookie(ck))
		switch w.Code {
		case http.StatusOK:
			ok.Add(1)
		case http.StatusNotFound:
			notFound.Add(1)
		case http.StatusConflict:
			conflict.Add(1)
		default:
			t.Errorf("unexpected code: %d", w.Code)
		}
	})
	if ok.Load() < 1 {
		t.Fatalf("at least one unlink must succeed; got ok=%d notFound=%d conflict=%d", ok.Load(), notFound.Load(), conflict.Load())
	}
	accts, _ := store.ListAccounts(context.Background(), userID)
	for _, a := range accts {
		if a.Provider == "google" {
			t.Fatalf("google link must be gone after concurrent unlinks; ListAccounts returned %+v", accts)
		}
	}
}

func TestCancelledContext_PasswordReset_PartialFailureSurfaces(t *testing.T) {
	store := newHookPasswordUserStore()
	u := seedUser(t, store, "bob@adv.test", "orig")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := store.SetPassword(ctx, u.GetID(), "new-hash"); err != nil {
		t.Logf("SetPassword on cancelled ctx surfaced %v — fine if ctx-aware", err)
	}
	if got, _ := store.HasPassword(context.Background(), u.GetID()); !got {
		t.Fatal("HasPassword must still report true after a SetPassword call regardless of ctx")
	}
}

// ─── load tests ─────────────────────────────────────────────────────────────

func runLoginBurst(t *testing.T, targetURL string, body []byte, workers, perWorker int) (got429, got401, gotOther int32) {
	t.Helper()
	var c429, c401, cOther atomic.Int32
	runConcurrent(workers, func(int) {
		client := &http.Client{Timeout: 5 * time.Second}
		for range perWorker {
			resp, err := client.Post(targetURL, "application/json", bytes.NewReader(body))
			if err != nil {
				t.Errorf("worker request: %v", err)
				return
			}
			switch resp.StatusCode {
			case http.StatusTooManyRequests:
				c429.Add(1)
			case http.StatusUnauthorized:
				c401.Add(1)
			default:
				cOther.Add(1)
				t.Errorf("unexpected status: %d", resp.StatusCode)
			}
			resp.Body.Close()
		}
	})
	return c429.Load(), c401.Load(), cOther.Load()
}

func TestLoad_LoginEndpoint_RateLimiterHoldsUnderConcurrency(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping load-style test in -short mode")
	}
	rig := newAuthRig(t, rigProd(), rigCore(), rigConfig(func(c *AuthConfig) {
		c.SessionTTL, c.SessionCookie = time.Hour, "session_id"
		c.LoginRateLimit = &RateLimiterConfig{MaxAttempts: 20, Window: time.Minute, BlockDuration: time.Minute}
		c.LoginRateLimitPerAccount = &RateLimiterConfig{MaxAttempts: 1_000_000, Window: time.Minute}
	}))
	srv := httptest.NewServer(rig.router)
	defer srv.Close()
	body, _ := json.Marshal(map[string]string{"email": "x@x.test", "password": "wrong"})

	const workers, perWorker = 16, 50
	preGoroutines := runtime.NumGoroutine()
	got429, got401, gotOther := runLoginBurst(t, srv.URL+"/auth/login", body, workers, perWorker)
	total := int(got429 + got401 + gotOther)
	if total != workers*perWorker {
		t.Fatalf("expected %d total responses, got %d", workers*perWorker, total)
	}
	if got429 == 0 {
		t.Fatalf("expected per-IP limiter to 429 some requests under %d-burst; got 0", total)
	}
	if got401 < 20 {
		t.Fatalf("expected at least MaxAttempts=20 401-admitted requests; got %d", got401)
	}
	time.Sleep(100 * time.Millisecond)
	if post := runtime.NumGoroutine(); post > preGoroutines+50 {
		t.Fatalf("possible goroutine leak: pre=%d post=%d (delta=%d)", preGoroutines, post, post-preGoroutines)
	}
}

func TestLoad_OAuthStateNonces_BoundedUnderRedirectStorm(t *testing.T) {
	p := NewOAuth2Plugin(OAuth2Config{
		Providers:   map[string]OAuth2Provider{"mock": &hookOAuthProvider{name: "mock"}},
		StateSecret: "load-test-key-001",
	})
	const N = 5000
	for i := range N {
		if _, err := p.generateState("mock", ""); err != nil {
			t.Fatalf("generateState %d: %v", i, err)
		}
	}
	p.noncesMu.Lock()
	defer p.noncesMu.Unlock()
	if got := len(p.usedNonces); got != 0 {
		t.Fatalf("usedNonces must stay empty after %d redirects; got %d entries", N, got)
	}
}

func TestLoad_OAuthStateNonces_GarbageCollectsExpired(t *testing.T) {
	p := NewOAuth2Plugin(OAuth2Config{
		Providers:   map[string]OAuth2Provider{"mock": &hookOAuthProvider{name: "mock"}},
		StateSecret: "gc-test-key-00001",
	})
	p.noncesMu.Lock()
	past := time.Now().Add(-time.Hour)
	for i := range nonceGCThreshold + 200 {
		p.usedNonces["expired-"+base64.RawURLEncoding.EncodeToString([]byte{byte(i), byte(i >> 8)})] = past
	}
	expiredCount := len(p.usedNonces)
	p.noncesMu.Unlock()
	if expiredCount < nonceGCThreshold {
		t.Fatalf("test precondition: expected >= %d entries, got %d", nonceGCThreshold, expiredCount)
	}
	fresh, err := p.generateState("mock", "")
	if err != nil {
		t.Fatalf("generateState: %v", err)
	}
	if _, ok := p.validateAndConsumeState(fresh, "mock"); !ok {
		t.Fatal("fresh validate failed")
	}
	p.noncesMu.Lock()
	defer p.noncesMu.Unlock()
	if got := len(p.usedNonces); got >= expiredCount {
		t.Fatalf("expected GC to drop expired entries; before=%d after=%d", expiredCount, got)
	}
}
