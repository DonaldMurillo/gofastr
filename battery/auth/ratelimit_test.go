package auth

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/ratelimit"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
	_ "github.com/lib/pq"
)

const (
	deadToken = "deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef" // not-a-secret: an unverifiable fixture token
	jsonType  = "application/json"
	textType  = "text/plain"
	formType  = "application/x-www-form-urlencoded"
)

func newRLAuthManager(t *testing.T, rlCfg RateLimiterConfig) *AuthManager {
	t.Helper()
	rig := newAuthRig(t, rigProd(),
		rigConfig(func(c *AuthConfig) {
			c.SessionTTL, c.SessionCookie, c.LoginRateLimit = time.Hour, "session_id", &rlCfg
		}),
		rigPlugins(
			NewCorePlugin().WithTwoFactorURL("/login/2fa"),
			NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "http://localhost", TokenTTL: time.Minute, RateLimit: &rlCfg, TwoFactorURL: "/login/2fa"}),
			NewTwoFAPlugin(TwoFAConfig{RateLimit: &rlCfg}),
		),
	)
	return rig.mgr
}

func hammer(t *testing.T, r *router.Router, method, path string, payload any, ip string, want429AfterN int, opts ...reqOption) {
	t.Helper()
	base := append([]reqOption{withRemoteAddr(ip + ":12345")}, opts...)
	for i := range want429AfterN + 5 {
		w := serveJSON(r, method, path, payload, base...)
		if i < want429AfterN {
			if w.Code == http.StatusTooManyRequests {
				t.Fatalf("attempt %d: rate limit fired too early (want first %d to pass)", i+1, want429AfterN)
			}
			continue
		}
		wantCode(t, w, http.StatusTooManyRequests)
		if w.Header().Get("Retry-After") == "" {
			t.Errorf("attempt %d: expected Retry-After header on 429", i+1)
		}
		return
	}
	t.Fatal("never saw 429")
}

func expectThrottled(t *testing.T, n int, do func() *httptest.ResponseRecorder, okCodes ...int) *httptest.ResponseRecorder {
	t.Helper()
	var first429 *httptest.ResponseRecorder
	for range n {
		w := do()
		switch {
		case w.Code == http.StatusTooManyRequests:
			if first429 == nil {
				first429 = w
			}
		case slices.Contains(okCodes, w.Code):
		default:
			t.Fatalf("unexpected status %d (body=%s)", w.Code, w.Body.String())
		}
	}
	if first429 == nil {
		t.Fatalf("%d rapid requests were never throttled (0 of %d were 429)", n, n)
	}
	return first429
}

// ─── HTTP rate limit tests ──────────────────────────────────────────────────

func TestRateLimit_Login(t *testing.T) {
	r := mountRoutes(newRLAuthManager(t, RateLimiterConfig{MaxAttempts: 3, Window: time.Minute, BlockDuration: time.Minute}))
	hammer(t, r, http.MethodPost, "/auth/login", map[string]string{"email": "x@y.com", "password": "wrong"}, "1.2.3.4", 3)
}

func TestRateLimit_MagicLinkSend(t *testing.T) {
	r := mountRoutes(newRLAuthManager(t, RateLimiterConfig{MaxAttempts: 2, Window: time.Minute, BlockDuration: time.Minute}))
	hammer(t, r, http.MethodPost, "/auth/magic-link/send", map[string]string{"email": "x@y.com"}, "5.6.7.8", 2)
}

func TestRateLimit_TwoFAChallenge(t *testing.T) {
	mgr := newRLAuthManager(t, RateLimiterConfig{MaxAttempts: 2, Window: time.Minute, BlockDuration: time.Minute})
	user, err := mgr.UserStore().CreateUser(t.Context(), "ux@example.com", "hash", []string{"user"})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := mgr.SessionStore().Create(t.Context(), user.GetID(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	hammer(t, mountRoutes(mgr), http.MethodPost, "/auth/2fa/challenge", `{"code":"000000"}`, "9.9.9.9", 2,
		withCookie(&http.Cookie{Name: "session_id", Value: sess.Token}))
}

func TestRateLimit_IgnoresUnconfiguredXFF(t *testing.T) {
	r := mountRoutes(newRLAuthManager(t, RateLimiterConfig{MaxAttempts: 2, Window: time.Minute, BlockDuration: time.Minute}))
	body := map[string]string{"email": "x@y.com", "password": "wrong"}
	for i := range 5 {
		w := serveJSON(r, http.MethodPost, "/auth/login", body,
			withReqHeader("X-Forwarded-For", fmt.Sprintf("10.0.0.%d", i)), withRemoteAddr("5.6.7.8:9999"))
		if i >= 2 && w.Code != http.StatusTooManyRequests {
			t.Fatalf("attempt %d: expected 429 with untrusted XFF, got %d", i+1, w.Code)
		}
	}
}

func TestRateLimit_PerAccount_BlocksIPRotationAttack(t *testing.T) {
	rig := newAuthRig(t, rigProd(), rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa")),
		rigConfig(func(c *AuthConfig) {
			c.LoginRateLimit = &RateLimiterConfig{MaxAttempts: 1000, Window: time.Minute, BlockDuration: time.Minute}
			c.LoginRateLimitPerAccount = &RateLimiterConfig{MaxAttempts: 3, Window: time.Minute, BlockDuration: time.Minute}
		}))
	body := map[string]string{"email": "victim@example.com", "password": "wrong"}
	for i := range 6 {
		w := rig.postJSON("/auth/login", body, withRemoteAddr(fmt.Sprintf("10.0.0.%d:9999", i+1)))
		if i >= 3 && w.Code != http.StatusTooManyRequests {
			t.Fatalf("attempt %d from rotating IP must 429; got %d", i+1, w.Code)
		}
	}
}

func TestRateLimit_PerAccount_DifferentEmailsNotBlocked(t *testing.T) {
	rig := newAuthRig(t, rigProd(), rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa")),
		rigConfig(func(c *AuthConfig) {
			c.LoginRateLimitPerAccount = &RateLimiterConfig{MaxAttempts: 2, Window: time.Minute, BlockDuration: time.Minute}
		}))
	for range 3 {
		rig.postJSON("/auth/login", map[string]string{"email": "victim@example.com", "password": "wrong"}, withRemoteAddr("1.2.3.4:9999"))
	}
	if w := rig.postJSON("/auth/login", map[string]string{"email": "other@example.com", "password": "wrong"}, withRemoteAddr("1.2.3.4:9999")); w.Code == http.StatusTooManyRequests {
		t.Fatal("other@example.com got 429 after victim@ was burned")
	}
}

func TestRateLimit_TrustForwardedFor_OptIn(t *testing.T) {
	r := mountRoutes(newRLAuthManager(t, RateLimiterConfig{MaxAttempts: 2, Window: time.Minute, BlockDuration: time.Minute, TrustForwardedFor: true}))
	body := map[string]string{"email": "x@y.com", "password": "wrong"}
	for i := range 5 {
		w := serveJSON(r, http.MethodPost, "/auth/login", body,
			withReqHeader("X-Forwarded-For", fmt.Sprintf("10.0.0.%d", i)), withRemoteAddr("5.6.7.8:9999"))
		if w.Code == http.StatusTooManyRequests {
			t.Fatalf("attempt %d: with TrustForwardedFor and rotating XFF, must NOT 429", i+1)
		}
	}
}

func TestRateLimit_DevModeRelaxesPerIPLogin(t *testing.T) {
	rig := newAuthRig(t, rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa")),
		rigConfig(func(c *AuthConfig) {
			c.DevMode = true
			c.LoginRateLimit = &RateLimiterConfig{MaxAttempts: 3, Window: time.Minute, BlockDuration: time.Minute}
			c.LoginRateLimitPerAccount = &RateLimiterConfig{MaxAttempts: 1_000_000, Window: time.Minute}
		}))
	for i := range 10 {
		w := rig.postJSON("/auth/login", map[string]string{"email": fmt.Sprintf("tool-%d@example.com", i), "password": "wrong"}, withRemoteAddr("127.0.0.1:1234"))
		if w.Code == http.StatusTooManyRequests {
			t.Fatalf("attempt %d: DevMode per-IP login limiter throttled local tooling", i+1)
		}
	}
}

func TestAuthLimitRoundsUpRetryAfter(t *testing.T) {
	rl := NewRateLimiter(RateLimiterConfig{MaxAttempts: 1, BlockDuration: 1250 * time.Millisecond})
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if !rl.guard(httptest.NewRecorder(), req) {
		t.Fatal("first request blocked")
	}
	w := httptest.NewRecorder()
	if rl.guard(w, req) || w.Code != http.StatusTooManyRequests || w.Result().Header.Get("Retry-After") != "2" {
		t.Errorf("expected 429 with Retry-After 2, got %d %v", w.Code, w.Header())
	}
}

func TestRetryAfterNeverZeroWhileLimited(t *testing.T) {
	rl := newScopedRateLimiter(RateLimiterConfig{MaxAttempts: 1, Window: time.Second, BlockDuration: 400 * time.Millisecond}, "retry_after_test")
	if !rl.guard(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/login", nil)) {
		t.Fatal("first attempt was not allowed")
	}
	blocked := httptest.NewRecorder()
	if rl.guard(blocked, httptest.NewRequest(http.MethodPost, "/login", nil)) {
		t.Fatal("second attempt was allowed inside the window")
	}
	wantCode(t, blocked, http.StatusTooManyRequests)
	if got := blocked.Header().Get("Retry-After"); got != "1" {
		t.Errorf("SECURITY: [retry-after-zero] Retry-After = %q, want \"1\"", got)
	}
}

// ─── default endpoint throttles & body limits ───────────────────────────────

func rigSessID() rigOption {
	return rigConfig(func(c *AuthConfig) { c.SessionCookie = "session_id" })
}

func setupDefaultResetRig(t *testing.T) *authRig {
	t.Helper()
	rig := newAuthRig(t, rigProd(), rigUserStore(newHookPasswordUserStore()), rigCore(), rigPlugins(NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "http://localhost", DevMode: true})))
	rig.seedUser("alice@example.com", "password123")
	return rig
}

func setupDefaultMagicRig(t *testing.T) *authRig {
	t.Helper()
	return newAuthRig(t, rigProd(), rigCore(), rigPlugins(NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "http://localhost", DevMode: true})))
}

func setupTwoFADefaultRig(t *testing.T, state TwoFAState) (*authRig, *http.Cookie, string) {
	t.Helper()
	twofa := NewTwoFAPlugin(TwoFAConfig{})
	rig := newAuthRig(t, rigProd(), rigSessID(), rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), twofa))
	u := rig.seedUser("alice@example.com", "password123")
	if state.Secret == "" {
		state.Secret = GenerateSecret()
	}
	if err := twofa.store.SetTwoFA(context.Background(), u.GetID(), &state); err != nil {
		t.Fatal(err)
	}
	return rig, rig.loginCookie("alice@example.com", "password123"), GenerateTOTP(state.Secret, 0)
}

func TestResetRequestDefaultThrottle(t *testing.T) {
	rig := setupDefaultResetRig(t)
	expectThrottled(t, 100, func() *httptest.ResponseRecorder {
		return rig.postJSON("/auth/forgot-password", map[string]string{"email": "alice@example.com"})
	}, http.StatusOK)
}

func TestResetConfirmDefaultThrottle(t *testing.T) {
	rig := setupDefaultResetRig(t)
	expectThrottled(t, 100, func() *httptest.ResponseRecorder {
		return rig.postJSON("/auth/reset-password", map[string]string{"token": deadToken, "password": "newpassword123"})
	}, http.StatusUnauthorized)
}

func TestMagicLinkSendDefaultThrottle(t *testing.T) {
	rig := setupDefaultMagicRig(t)
	expectThrottled(t, 100, func() *httptest.ResponseRecorder {
		return rig.postJSON("/auth/magic-link/send", map[string]string{"email": "alice@example.com"})
	}, http.StatusOK)
}

func TestMagicLinkVerifyDefaultThrottle(t *testing.T) {
	rig := setupDefaultMagicRig(t)
	expectThrottled(t, 100, func() *httptest.ResponseRecorder {
		return rig.do(http.MethodPost, "/auth/magic-link/verify?token="+deadToken, nil)
	}, http.StatusUnauthorized)
}

func TestVerifyEmailSendDefaultThrottle(t *testing.T) {
	rig := newAuthRig(t, rigProd(), rigCore(), rigPlugins(NewEmailVerificationPlugin(EmailVerificationConfig{BaseURL: "http://localhost", DevMode: true})))
	rig.seedUser("alice@example.com", "password123")
	ck := rig.loginCookie("alice@example.com", "password123")
	expectThrottled(t, 100, func() *httptest.ResponseRecorder {
		return rig.do(http.MethodPost, "/auth/send-verification", nil, withCookie(ck))
	}, http.StatusOK)
}

func TestTwoFADefaultChallengeThrottle(t *testing.T) {
	rig, ck, wrongCode := setupTwoFADefaultRig(t, TwoFAState{Enabled: true, Verified: true})
	expectThrottled(t, 100, func() *httptest.ResponseRecorder {
		return rig.postJSON("/auth/2fa/challenge", map[string]string{"code": wrongCode}, withCookie(ck))
	}, http.StatusUnauthorized, http.StatusBadRequest)
}

func TestTwoFAVerifyDefaultThrottle(t *testing.T) {
	rig, ck, wrongCode := setupTwoFADefaultRig(t, TwoFAState{Enabled: false})
	expectThrottled(t, 100, func() *httptest.ResponseRecorder {
		return rig.postJSON("/auth/2fa/verify", map[string]string{"code": wrongCode}, withCookie(ck))
	}, http.StatusUnauthorized, http.StatusBadRequest)
}

func TestVerifyEmailRedeemDefaultThrottle(t *testing.T) {
	r, session := newProbeVerifyRig(t).routes(t)
	first429 := expectThrottled(t, 100, func() *httptest.ResponseRecorder {
		return probeDo(r, session, get("/auth/verify-email?token="+deadToken).withCookie())
	}, http.StatusUnauthorized)
	if first429.Header().Get("Retry-After") == "" {
		t.Fatal("429 without Retry-After")
	}
}

func postOversizedExpect413(t *testing.T, r http.Handler, path, field string, opts ...reqOption) {
	t.Helper()
	w := serveJSON(r, http.MethodPost, path, map[string]string{field: strings.Repeat("A", 5*1024*1024)}, opts...)
	wantCode(t, w, http.StatusRequestEntityTooLarge)
}

func TestHandlerBodyLimit_MagicLinkSend(t *testing.T) {
	rig := newAuthRig(t, rigCore(), rigPlugins(NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "http://localhost", EmailSender: &recordingMailer{}})))
	postOversizedExpect413(t, rig.router, "/auth/magic-link/send", "email")
}

func TestHandlerBodyLimit_TwoFAEndpoints(t *testing.T) {
	for _, path := range []string{"/auth/2fa/verify", "/auth/2fa/challenge"} {
		t.Run(path, func(t *testing.T) {
			rig := newAuthRig(t, rigProd(), rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), NewTwoFAPlugin(TwoFAConfig{})))
			u := rig.seedUser("u1@example.com", "hash")
			_, ck := rig.mintSession(u.GetID())
			postOversizedExpect413(t, rig.router, path, "code", withCookie(ck))
		})
	}
}

func TestHandlerBodyLimit_Login(t *testing.T) {
	rig := newAuthRig(t, rigProd(), rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), NewTwoFAPlugin(TwoFAConfig{})))
	postOversizedExpect413(t, rig.router, "/auth/login", "email")
}

func TestHandlerBodyLimit_Register(t *testing.T) {
	rig := newAuthRig(t, rigProd(), rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), NewTwoFAPlugin(TwoFAConfig{})))
	postOversizedExpect413(t, rig.router, "/auth/register", "email")
}

// ─── limiter ordering (refused requests spare the budget) ───────────────────

type probeCall struct {
	method, path, body, ctype string
	withSession, crossSite    bool
}

func post(path, body, ctype string) probeCall {
	return probeCall{method: http.MethodPost, path: path, body: body, ctype: ctype}
}

func get(path string) probeCall              { return probeCall{method: http.MethodGet, path: path} }
func (c probeCall) withCookie() probeCall    { c.withSession = true; return c }
func (c probeCall) fromOtherSite() probeCall { c.crossSite = true; return c }
func form(fields url.Values) string          { return fields.Encode() }

func probeDo(r *router.Router, session string, c probeCall) *httptest.ResponseRecorder {
	var opts []reqOption
	if c.ctype != "" {
		opts = append(opts, withContentType(c.ctype))
	}
	if c.withSession && session != "" {
		opts = append(opts, withReqHeader("Cookie", "session_id="+session))
	}
	if c.crossSite {
		opts = append(opts, withOrigin("https://evil.example"), withHost("app.example"))
	} else {
		opts = append(opts, withReqHeader("Sec-Fetch-Site", "same-origin"))
	}
	return serveReq(r, c.method, c.path, strings.NewReader(c.body), opts...)
}

type probeVerifyRig struct {
	store  *userStoreWithPassword
	plugin *EmailVerificationPlugin
	mails  *stubEmailSender
	r      *router.Router
}

func newProbeVerifyRig(t *testing.T) *probeVerifyRig {
	t.Helper()
	g := &probeVerifyRig{store: newUserStoreWithPassword(), mails: &stubEmailSender{}}
	g.plugin = NewEmailVerificationPlugin(EmailVerificationConfig{BaseURL: "http://localhost", EmailSender: g.mails})
	rig := newAuthRig(t, rigProd(), rigSessID(), rigUserStore(g.store), rigCore(), rigPlugins(g.plugin))
	hash, err := HashPassword("password123")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	e := &storeEntry{user: &BasicUser{ID: "u-1", Email: "alice@example.com", Roles: []string{"user"}}, hash: hash}
	g.store.users["alice@example.com"], g.store.byID["u-1"] = e, e
	g.r = rig.router
	return g
}

func (g *probeVerifyRig) routes(t *testing.T) (*router.Router, string) {
	t.Helper()
	rec := serveJSON(g.r, http.MethodPost, "/auth/login", map[string]string{"email": "alice@example.com", "password": "password123"})
	wantCode(t, rec, http.StatusOK)
	return g.r, mustCookie(t, rec, "session_id").Value
}

func (g *probeVerifyRig) moveAddress(from, to string) {
	e := g.store.users[from]
	delete(g.store.users, from)
	e.user.(*BasicUser).Email = to
	g.store.users[to] = e
}

type probeShape struct {
	name    string
	refusal int
	call    probeCall
}

type budgetSurface struct {
	name        string
	limit, want int
	build       func(t *testing.T) (*router.Router, string)
	shapes      []probeShape
	legit       probeCall
}

func TestRefusedRequestsSpareTheBudget(t *testing.T) {
	for _, s := range budgetSurfaces() {
		for _, shape := range s.shapes {
			t.Run(s.name+" ["+shape.name+"]", func(t *testing.T) { assertSparesBudget(t, s, shape) })
		}
	}
}

func assertSparesBudget(t *testing.T, s budgetSurface, shape probeShape) {
	t.Helper()
	r, session := s.build(t)
	for i := range s.limit {
		if w := probeDo(r, session, shape.call); w.Code == http.StatusTooManyRequests {
			t.Fatalf("refused request %d was counted: 429", i+1)
		}
	}
	if w := probeDo(r, session, s.legit); w.Code != s.want {
		t.Fatalf("SECURITY: %d %q requests consumed budget: legit answered %d, want %d", s.limit, shape.name, w.Code, s.want)
	}
	r, session = s.build(t)
	wantCode(t, probeDo(r, session, shape.call), shape.refusal)
}

func budgetSurfaces() []budgetSurface {
	resetBody := `{"token":"` + deadToken + `","password":"newpassword123"}`
	codeBody, totpBody := `{"code":"12345678"}`, `{"code":"000000"}`
	pwBody := `{"current_password":"wrongpassword1","password":"newpassword123"}`
	probePw := func(t *testing.T) (*router.Router, string) {
		rig := newAuthRig(t, rigProd(), rigSessID(), rigUserStore(newHookPasswordUserStore()), rigCore())
		u := rig.seedUser("alice@example.com", "password123")
		_, ck := rig.mintSession(u.GetID())
		return rig.router, ck.Value
	}
	probeReset := func(t *testing.T) (*router.Router, string) { return setupDefaultResetRig(t).router, "" }
	probeMagic := func(t *testing.T) (*router.Router, string) { return setupDefaultMagicRig(t).router, "" }
	probeCode := func(t *testing.T) (*router.Router, string) {
		return newAuthRig(t, rigProd(), rigCore(), rigPlugins(NewEmailCodePlugin(EmailCodeConfig{DevMode: true}))).router, ""
	}
	probeEnrol := func(t *testing.T) (*router.Router, string) {
		rig, ck, _ := setupTwoFADefaultRig(t, TwoFAState{Enabled: false})
		return rig.router, ck.Value
	}
	probeChallenge := func(t *testing.T) (*router.Router, string) {
		rig, ck, _ := setupTwoFADefaultRig(t, TwoFAState{Enabled: true, Verified: true})
		return rig.router, ck.Value
	}
	probeVerify := func(t *testing.T) (*router.Router, string) { return newProbeVerifyRig(t).routes(t) }
	return []budgetSurface{
		{"POST /auth/password", 30, http.StatusUnprocessableEntity, probePw, []probeShape{
			{"cross-site", http.StatusForbidden, post("/auth/password", pwBody, textType).withCookie().fromOtherSite()},
			{"no session", http.StatusUnauthorized, post("/auth/password", pwBody, jsonType)},
			{"media type", http.StatusUnsupportedMediaType, post("/auth/password", pwBody, textType).withCookie()},
		}, post("/auth/password", pwBody, jsonType).withCookie()},
		{"POST /auth/forgot-password", 10, http.StatusOK, probeReset, []probeShape{
			{"cross-site", http.StatusForbidden, post("/auth/forgot-password", form(url.Values{"email": {"alice@example.com"}}), formType).fromOtherSite()},
			{"media type", http.StatusUnsupportedMediaType, post("/auth/forgot-password", `{"email":"alice@example.com"}`, textType)},
		}, post("/auth/forgot-password", `{"email":"alice@example.com"}`, jsonType)},
		{"POST /auth/reset-password", 10, http.StatusUnauthorized, probeReset, []probeShape{
			{"cross-site", http.StatusForbidden, post("/auth/reset-password", form(url.Values{"token": {deadToken}, "password": {"newpassword123"}}), formType).fromOtherSite()},
			{"media type", http.StatusUnsupportedMediaType, post("/auth/reset-password", resetBody, textType)},
		}, post("/auth/reset-password", resetBody, jsonType)},
		{"POST /auth/magic-link/send", 10, http.StatusOK, probeMagic, []probeShape{
			{"cross-site", http.StatusForbidden, post("/auth/magic-link/send", `{"email":"alice@example.com"}`, textType).fromOtherSite()},
			{"media type", http.StatusUnsupportedMediaType, post("/auth/magic-link/send", `{"email":"alice@example.com"}`, textType)},
		}, post("/auth/magic-link/send", `{"email":"alice@example.com"}`, jsonType)},
		{"POST /auth/magic-link/verify", 30, http.StatusUnauthorized, probeMagic, []probeShape{
			{"cross-site", http.StatusForbidden, post("/auth/magic-link/verify", form(url.Values{"token": {deadToken}}), formType).fromOtherSite()},
		}, post("/auth/magic-link/verify?token="+deadToken, "", "")},
		{"POST /auth/email-code/send", 10, http.StatusOK, probeCode, []probeShape{
			{"cross-site", http.StatusForbidden, post("/auth/email-code/send", form(url.Values{"email": {"erin@example.com"}}), formType).fromOtherSite()},
			{"media type", http.StatusUnsupportedMediaType, post("/auth/email-code/send", `{"email":"erin@example.com"}`, textType)},
		}, post("/auth/email-code/send", `{"email":"erin@example.com"}`, jsonType)},
		{"POST /auth/email-code/verify", 30, http.StatusUnauthorized, probeCode, []probeShape{
			{"cross-site", http.StatusForbidden, post("/auth/email-code/verify", form(url.Values{"code": {"12345678"}}), formType).fromOtherSite()},
			{"media type", http.StatusUnsupportedMediaType, post("/auth/email-code/verify", codeBody, textType)},
		}, post("/auth/email-code/verify", codeBody, jsonType)},
		{"POST /auth/send-verification", 10, http.StatusOK, probeVerify, []probeShape{
			{"cross-site", http.StatusForbidden, post("/auth/send-verification", "", "").withCookie().fromOtherSite()},
			{"no session", http.StatusUnauthorized, post("/auth/send-verification", "", "")},
		}, post("/auth/send-verification", "", "").withCookie()},
		{"GET /auth/verify-email", 30, http.StatusUnauthorized, probeVerify, []probeShape{
			{"no session", http.StatusUnauthorized, get("/auth/verify-email?token=" + deadToken)},
		}, get("/auth/verify-email?token=" + deadToken).withCookie()},
		{"POST /auth/2fa/verify", 10, http.StatusUnauthorized, probeEnrol, []probeShape{
			{"cross-site", http.StatusForbidden, post("/auth/2fa/verify", totpBody, textType).withCookie().fromOtherSite()},
			{"media type", http.StatusUnsupportedMediaType, post("/auth/2fa/verify", totpBody, textType).withCookie()},
			{"no session", http.StatusUnauthorized, post("/auth/2fa/verify", totpBody, jsonType)},
		}, post("/auth/2fa/verify", totpBody, jsonType).withCookie()},
		{"POST /auth/2fa/challenge", 10, http.StatusUnauthorized, probeChallenge, []probeShape{
			{"cross-site", http.StatusForbidden, post("/auth/2fa/challenge", form(url.Values{"code": {"000000"}}), formType).withCookie().fromOtherSite()},
			{"media type", http.StatusUnsupportedMediaType, post("/auth/2fa/challenge", totpBody, textType).withCookie()},
			{"no session", http.StatusUnauthorized, post("/auth/2fa/challenge", totpBody, jsonType)},
		}, post("/auth/2fa/challenge", totpBody, jsonType).withCookie()},
	}
}

// ─── erasure & window parity ────────────────────────────────────────────────

func TestEraseRemovesLoginLimitRows(t *testing.T) {
	for _, scope := range []string{"", "acct_login"} {
		t.Run("scope="+scope, func(t *testing.T) { eraseLoginLimitRows(t, scope) })
	}
}

func eraseLoginLimitRows(t *testing.T, scope string) {
	t.Helper()
	ctx, rig := context.Background(), newEraseRig(t)
	ensureSchemas(t, rig.users, rig.sessions)
	cfg := RateLimiterConfig{MaxAttempts: 1, Window: time.Hour, BlockDuration: time.Hour, Store: NewSQLRateLimitStore(rig.db, "login_limits"), Scope: scope}
	mgrCfg := rig.config()
	mgrCfg.LoginRateLimitPerAccount = &cfg
	initAuthManager(t, mgrCfg, NewCorePlugin())

	const email, other = "erase-limit@example.com", "keep-limit@example.com"
	u := seedUser(t, rig.users, email, "password123")
	limiter := newScopedRateLimiter(cfg, "login_account")
	for _, e := range []string{email, email, other, other} {
		limiter.AllowContext(ctx, "account:"+e)
	}
	tables := []string{"login_limits", "login_limits_attempts"}
	rows := func(table, addr string) int {
		return countRows(t, rig.db, `"`+table+`" WHERE rl_key LIKE ?`, "%account:"+addr)
	}
	for _, tbl := range tables {
		if rows(tbl, email) == 0 || rows(tbl, other) == 0 {
			t.Fatalf("setup bug: %s holds no row for both accounts", tbl)
		}
	}
	rig.erase(t, u.GetID())
	for _, tbl := range tables {
		if n := rows(tbl, email); n != 0 {
			t.Errorf("%s still holds %d row(s) for erased email", tbl, n)
		}
		if rows(tbl, other) == 0 {
			t.Errorf("%s lost another account's rows", tbl)
		}
	}
}

func TestEraseRemovesFoldedLoginLimit(t *testing.T) {
	ctx, rig := context.Background(), newEraseRig(t)
	ensureSchemas(t, rig.users, rig.sessions)
	cfg := RateLimiterConfig{MaxAttempts: 1, Window: time.Hour, BlockDuration: time.Hour, Store: NewSQLRateLimitStore(rig.db, "login_limits")}
	mgrCfg := rig.config()
	mgrCfg.LoginRateLimitPerAccount = &cfg
	initAuthManager(t, mgrCfg, NewCorePlugin())

	email := strings.Repeat("a", 237) + "@example.com"
	u := seedUser(t, rig.users, email, "password123")
	limiter := newScopedRateLimiter(cfg, "login_account")
	for range 2 {
		limiter.AllowContext(ctx, "account:"+email)
	}
	key := ratelimit.StoreKey("login_account", "account:"+email)
	if !strings.Contains(key, "|sha256:") {
		t.Fatalf("setup bug: key stored as written (%q)", key)
	}
	tables := []string{"login_limits", "login_limits_attempts"}
	for _, tbl := range tables {
		if countRows(t, rig.db, `"`+tbl+`" WHERE rl_key = ?`, key) == 0 {
			t.Fatalf("setup bug: %s holds no row for folded key", tbl)
		}
	}
	rig.erase(t, u.GetID())
	for _, tbl := range tables {
		if n := countRows(t, rig.db, `"`+tbl+`" WHERE rl_key = ?`, key); n != 0 {
			t.Errorf("SECURITY: %s still holds %d row(s) for erased address", tbl, n)
		}
	}
}

func TestRateLimitWindowParity(t *testing.T) {
	const block = 400 * time.Millisecond
	cfg := ratelimit.Config{MaxAttempts: 3, Window: time.Minute, BlockDuration: block, Scope: "parity"}
	sqlStore := func(open func(*testing.T) *sql.DB) func(*testing.T) ratelimit.Store {
		return func(t *testing.T) ratelimit.Store {
			s := NewSQLRateLimitStore(open(t), "parity_rate_limits")
			if err := s.EnsureSchema(context.Background()); err != nil {
				t.Fatal(err)
			}
			return s
		}
	}
	sites := map[string]func(*testing.T) ratelimit.Store{
		"memory":   func(*testing.T) ratelimit.Store { return nil },
		"sqlite":   sqlStore(func(t *testing.T) *sql.DB { return sqltest.OpenMemory(t) }),
		"postgres": sqlStore(pgtest.DB),
	}
	for name, open := range sites {
		t.Run(name, func(t *testing.T) {
			c := cfg
			c.Store = open(t)
			rl := ratelimit.NewLimiter(c)
			admitWindow(t, rl, "first window", block, "k")
			time.Sleep(block + 100*time.Millisecond)
			admitWindow(t, rl, "after the block", block, "k")
			if ok, _, err := rl.Admit(context.Background(), "other"); !ok || err != nil {
				t.Fatalf("another key was refused: %v", err)
			}
			for _, folded := range []string{strings.Repeat("long", 65), "own\x00er"} {
				admitWindow(t, rl, "folded key", block, folded)
				time.Sleep(block + 100*time.Millisecond)
				admitWindow(t, rl, "folded key after block", block, folded)
			}
		})
	}
}

func admitWindow(t *testing.T, rl *ratelimit.Limiter, phase string, block time.Duration, key string) {
	t.Helper()
	for i, w := range []bool{true, true, true, false, false} {
		ok, retry, err := rl.Admit(context.Background(), key)
		if err != nil || ok != w {
			t.Fatalf("%s attempt %d: allowed %v, %v; want %v", phase, i+1, ok, err, w)
		}
		if !ok && (retry <= 0 || retry > block) {
			t.Fatalf("%s attempt %d: retry %v, want within %v", phase, i+1, retry, block)
		}
	}
}

// ─── SQLRateLimitStore unit, atomicity & sweep tests ────────────────────────

func newRLStore(t *testing.T) (*SQLRateLimitStore, *sql.DB) {
	t.Helper()
	db := sqltest.OpenMemory(t)
	s := NewSQLRateLimitStore(db, "auth_rate_limits")
	okErr(t, s.EnsureSchema(context.Background()))
	return s, db
}

func rlTestConfig() RateLimiterConfig {
	return RateLimiterConfig{MaxAttempts: 3, Window: time.Hour, BlockDuration: time.Hour}
}

func wantRLAllow(t *testing.T, s *SQLRateLimitStore, key string, cfg RateLimiterConfig) {
	t.Helper()
	if ok, retry, err := s.Allow(context.Background(), key, cfg); err != nil || !ok {
		t.Fatalf("Allow(%q) = ok=%v retry=%v err=%v; want allowed", key, ok, retry, err)
	}
}

func wantRLBlock(t *testing.T, s *SQLRateLimitStore, key string, cfg RateLimiterConfig) time.Duration {
	t.Helper()
	ok, retry, err := s.Allow(context.Background(), key, cfg)
	if err != nil || ok {
		t.Fatalf("Allow(%q) = ok=%v retry=%v err=%v; want blocked", key, ok, retry, err)
	}
	return retry
}

func TestSQLRateLimit_BlocksAtMax(t *testing.T) {
	s, _ := newRLStore(t)
	cfg := rlTestConfig()
	for range 3 {
		wantRLAllow(t, s, "ip:1.2.3.4", cfg)
	}
	if retry := wantRLBlock(t, s, "ip:1.2.3.4", cfg); retry != cfg.BlockDuration {
		t.Errorf("retryAfter = %v, want %v", retry, cfg.BlockDuration)
	}
	if retry := wantRLBlock(t, s, "ip:1.2.3.4", cfg); retry <= 0 {
		t.Fatalf("blocked follow-up retry = %v, want > 0", retry)
	}
}

func TestSQLRateLimit_KeysIndependent(t *testing.T) {
	s, _ := newRLStore(t)
	cfg := rlTestConfig()
	for range 4 {
		_, _, _ = s.Allow(context.Background(), "ip:1.1.1.1", cfg)
	}
	wantRLAllow(t, s, "ip:2.2.2.2", cfg)
}

func TestSQLRateLimit_SharedAcrossLimiters(t *testing.T) {
	s, _ := newRLStore(t)
	cfg := RateLimiterConfig{MaxAttempts: 3, Window: time.Hour, BlockDuration: time.Hour, Store: s, Scope: "login_ip"}
	replicaA, replicaB := NewRateLimiter(cfg), NewRateLimiter(cfg)
	for i, rl := range []*RateLimiter{replicaA, replicaB, replicaA} {
		if ok, _ := rl.Allow("9.9.9.9"); !ok {
			t.Fatalf("attempt %d should pass", i+1)
		}
	}
	if ok, _ := replicaB.Allow("9.9.9.9"); ok {
		t.Fatal("attempt 4 via B must block")
	}
	if ok, retry := replicaA.Allow("9.9.9.9"); ok || retry <= 0 {
		t.Fatalf("block must propagate to A: ok=%v retry=%v", ok, retry)
	}
}

func TestSQLRateLimit_ScopesIsolated(t *testing.T) {
	s, _ := newRLStore(t)
	base := RateLimiterConfig{MaxAttempts: 2, Window: time.Hour, BlockDuration: time.Hour, Store: s}
	login, twofa := newScopedRateLimiter(base, "login_ip"), newScopedRateLimiter(base, "twofa")
	login.Allow("1.2.3.4")
	login.Allow("1.2.3.4")
	if ok, _ := login.Allow("1.2.3.4"); ok {
		t.Fatal("login budget should be exhausted")
	}
	if ok, _ := twofa.Allow("1.2.3.4"); !ok {
		t.Fatal("2FA budget must be independent of login's")
	}
}

func TestSQLRateLimit_WindowExpiry(t *testing.T) {
	s, db := newRLStore(t)
	cfg := rlTestConfig()
	old := time.Now().Add(-2 * cfg.Window).UnixMilli()
	for range 3 {
		pgExec(t, db, "INSERT INTO auth_rate_limits_attempts (rl_key, attempted_at_ms) VALUES ('ip:5.5.5.5', $1)", old)
	}
	wantRLAllow(t, s, "ip:5.5.5.5", cfg)
}

func TestSQLRateLimit_BlockExpiry(t *testing.T) {
	s, db := newRLStore(t)
	pgExec(t, db, "INSERT INTO auth_rate_limits (rl_key, blocked_until_ms) VALUES ('ip:6.6.6.6', $1)", time.Now().Add(-time.Minute).UnixMilli())
	wantRLAllow(t, s, "ip:6.6.6.6", rlTestConfig())
}

func TestSQLRateLimit_StoreErrorFailsClosed(t *testing.T) {
	s, db := newRLStore(t)
	wantRLAllow(t, s, "ip:7.7.7.7", rlTestConfig())
	_ = db.Close()
	rl := NewRateLimiter(RateLimiterConfig{MaxAttempts: 3, Window: time.Hour, BlockDuration: time.Hour, Store: s, Scope: "login_ip"})
	if ok, retry := rl.Allow("7.7.7.7"); ok || retry <= 0 {
		t.Fatalf("store error must fail closed with retry hint: ok=%v retry=%v", ok, retry)
	}
}

func TestSQLRateLimit_RecoversAfterTransientSchemaError(t *testing.T) {
	cfg := rlTestConfig()
	deadDB := sqltest.OpenMemory(t)
	_ = deadDB.Close()
	s := NewSQLRateLimitStore(deadDB, "auth_rate_limits")
	if ok, _, err := s.Allow(context.Background(), "login_ip|1.2.3.4", cfg); err == nil || ok {
		t.Fatalf("first Allow on dead DB: ok=%v err=%v", ok, err)
	}
	s.db = sqltest.OpenMemory(t)
	wantRLAllow(t, s, "login_ip|1.2.3.4", cfg)
}

func sweepMustPreserveSeed(t *testing.T, s *SQLRateLimitStore, db *sql.DB, seedKey, allowKey string, shortCfg RateLimiterConfig, failMsg string) {
	t.Helper()
	pgExec(t, db, "INSERT INTO auth_rate_limits_attempts (rl_key, attempted_at_ms) VALUES ($1, $2)", seedKey, time.Now().Add(-30*time.Minute).UnixMilli())
	wantRLAllow(t, s, allowKey, shortCfg)
	if n := countRows(t, db, "auth_rate_limits_attempts WHERE rl_key = $1", seedKey); n != 1 {
		t.Fatalf("%s: %d remain, want 1", failMsg, n)
	}
}

func TestSQLRateLimit_SweepScopedNotCrossWindow(t *testing.T) {
	s, db := newRLStore(t)
	sweepMustPreserveSeed(t, s, db, "login_account|bob", "twofa|attacker",
		RateLimiterConfig{MaxAttempts: 3, Window: time.Minute, BlockDuration: time.Hour, Scope: "twofa"},
		"short-window (1m) sweep deleted a long-window (1h) co-tenant's still-valid attempt")
}

func TestSQLRateLimit_ScopeSeparatorSweepPreservesLongWindow(t *testing.T) {
	s, db := newRLStore(t)
	longCfg := RateLimiterConfig{MaxAttempts: 10, Window: time.Hour, BlockDuration: time.Hour, Scope: "shared|long"}
	longKey := ratelimit.NamespaceScope(longCfg.Scope) + "|victim"
	wantRLAllow(t, s, longKey, longCfg)
	pgExec(t, db, "UPDATE auth_rate_limits_attempts SET attempted_at_ms = $1 WHERE rl_key = $2", time.Now().Add(-30*time.Minute).UnixMilli(), longKey)
	s.mu.Lock()
	s.lastSweep["shared"] = time.Now().Add(-time.Hour)
	s.mu.Unlock()
	shortCfg := RateLimiterConfig{MaxAttempts: 10, Window: time.Minute, BlockDuration: time.Hour, Scope: "shared"}
	wantRLAllow(t, s, ratelimit.NamespaceScope(shortCfg.Scope)+"|long|victim", shortCfg)
	if n := countRows(t, db, "auth_rate_limits_attempts WHERE rl_key = $1", longKey); n != 1 {
		t.Fatalf("colliding scope sweep removed long-window attempt: %d remain, want 1", n)
	}
}

func TestSQLRateLimit_SweepNotStarvedByBusyScope(t *testing.T) {
	s, db := newRLStore(t)
	old := time.Now().Add(-2 * time.Hour).UnixMilli()
	for i := range 50 {
		pgExec(t, db, "INSERT INTO auth_rate_limits_attempts (rl_key, attempted_at_ms) VALUES ($1, $2)", fmt.Sprintf("password_reset|bot-%d", i), old)
	}
	cfg := func(scope string) RateLimiterConfig {
		return RateLimiterConfig{MaxAttempts: 100, Window: time.Minute, BlockDuration: time.Hour, Scope: scope}
	}
	wantRLAllow(t, s, "login_ip|x", cfg("login_ip"))
	wantRLAllow(t, s, "password_reset|user", cfg("password_reset"))
	if n := countRows(t, db, `auth_rate_limits_attempts WHERE rl_key LIKE 'password_reset|%'`); n != 1 {
		t.Fatalf("busy scope starved password_reset GC: %d remain, want 1", n)
	}
}

func TestSQLRateLimit_SweepEscapesScopeMetacharacters(t *testing.T) {
	s, db := newRLStore(t)
	sweepMustPreserveSeed(t, s, db, "abc|victim", "a_c|attacker",
		RateLimiterConfig{MaxAttempts: 3, Window: time.Minute, BlockDuration: time.Hour, Scope: "a_c"},
		"unescaped LIKE metacharacter in scope deleted a sibling scope's row")
}

func TestSQLRateLimit_PipeInKeyCannotCrossScope(t *testing.T) {
	s, _ := newRLStore(t)
	cfg := RateLimiterConfig{MaxAttempts: 2, Window: time.Hour, BlockDuration: time.Hour, Store: s}
	login, twofa := newScopedRateLimiter(cfg, "login_ip"), newScopedRateLimiter(cfg, "twofa")
	login.Allow("twofa|victim")
	login.Allow("twofa|victim")
	if ok, _ := login.Allow("twofa|victim"); ok {
		t.Fatal("login budget should be exhausted")
	}
	for i := range 2 {
		if ok, _ := twofa.Allow("victim"); !ok {
			t.Fatalf("2FA budget attempt %d touched by login-scope attack", i+1)
		}
	}
}

func TestSQLRateLimit_RejectsBadTableName(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("NewSQLRateLimitStore must panic on unsafe table name")
		}
	}()
	NewSQLRateLimitStore(nil, "limits; DROP TABLE users --")
}

func TestSQLRateLimit_WindowBoundaryAttempt(t *testing.T) {
	s, db := newRLStore(t)
	cfg := RateLimiterConfig{MaxAttempts: 1, Window: time.Hour, BlockDuration: time.Hour}
	pgExec(t, db, "INSERT INTO auth_rate_limits_attempts (rl_key, attempted_at_ms) VALUES ('ip:boundary', $1)", time.Now().Add(-cfg.Window).UnixMilli())
	wantRLAllow(t, s, "ip:boundary", cfg)
	pgExec(t, db, "INSERT INTO auth_rate_limits_attempts (rl_key, attempted_at_ms) VALUES ('ip:inwindow', $1)", time.Now().Add(-30*time.Minute).UnixMilli())
	wantRLBlock(t, s, "ip:inwindow", cfg)
}

func TestSQLRateLimit_BlockExpiryResetsBudget(t *testing.T) {
	s, db := newRLStore(t)
	cfg := RateLimiterConfig{MaxAttempts: 1, Window: time.Hour, BlockDuration: time.Hour}
	pgExec(t, db, "INSERT INTO auth_rate_limits (rl_key, blocked_until_ms) VALUES ('ip:reset', $1)", time.Now().Add(-time.Minute).UnixMilli())
	pgExec(t, db, "INSERT INTO auth_rate_limits_attempts (rl_key, attempted_at_ms) VALUES ('ip:reset', $1)", time.Now().Add(-30*time.Minute).UnixMilli())
	wantRLAllow(t, s, "ip:reset", cfg)
	if blocks := countRows(t, db, "auth_rate_limits WHERE rl_key = 'ip:reset'"); blocks != 0 {
		t.Errorf("expired block row survived: %d remain", blocks)
	}
}

func TestSQLRateLimit_BlockBoundaryClears(t *testing.T) {
	s, db := newRLStore(t)
	pgExec(t, db, "INSERT INTO auth_rate_limits (rl_key, blocked_until_ms) VALUES ('ip:edge', $1)", time.Now().UnixMilli())
	wantRLAllow(t, s, "ip:edge", rlTestConfig())
}

func assertBurstCapped(t *testing.T, stores []*SQLRateLimitStore) {
	t.Helper()
	cfg := RateLimiterConfig{MaxAttempts: 10, Window: time.Minute, BlockDuration: 15 * time.Minute, Scope: "twofa"}
	for trial := range 5 {
		key := fmt.Sprintf("twofa|203.0.113.%d", trial+1)
		var admitted atomic.Int64
		runConcurrent(50, func(i int) {
			ok, _, err := stores[i%len(stores)].Allow(context.Background(), key, cfg)
			if err != nil {
				t.Errorf("Allow: %v", err)
				return
			}
			if ok {
				admitted.Add(1)
			}
		})
		if got := admitted.Load(); got > int64(cfg.MaxAttempts) {
			t.Fatalf("trial %d: %d of 50 admitted, MaxAttempts=%d", trial, got, cfg.MaxAttempts)
		}
		for _, s := range stores {
			wantRLBlock(t, s, key, cfg)
		}
	}
}

func TestSQLRateLimitBurstCappedSQLite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rl.db")
	open := func() *sql.DB {
		db, err := sql.Open("sqlite3", "file:"+path+"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)")
		okErr(t, err)
		db.SetMaxOpenConns(16)
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	a, b := NewSQLRateLimitStore(open(), "auth_rate_limits"), NewSQLRateLimitStore(open(), "auth_rate_limits")
	okErr(t, a.EnsureSchema(context.Background()))
	assertBurstCapped(t, []*SQLRateLimitStore{a, b})
}

func TestSQLRateLimitExpiryKeepsNewerAttempts(t *testing.T) {
	s, db := newRLStore(t)
	pgExec(t, db, "INSERT INTO auth_rate_limits (rl_key, blocked_until_ms) VALUES ('ip:8.8.8.8', $1)", time.Now().Add(-time.Minute).UnixMilli())
	after := time.Now().Add(-30 * time.Second).UnixMilli()
	for range 3 {
		pgExec(t, db, "INSERT INTO auth_rate_limits_attempts (rl_key, attempted_at_ms) VALUES ('ip:8.8.8.8', $1)", after)
	}
	wantRLBlock(t, s, "ip:8.8.8.8", rlTestConfig())
}

func openPGRLStore(t *testing.T, prefix string, maxConns int) (func() *sql.DB, string) {
	t.Helper()
	dsn, _, err := pgtest.ResolveEnv()
	if err != nil {
		t.Skip("TEST_POSTGRES_DSN not set")
	}
	open := func() *sql.DB {
		db, err := sql.Open("postgres", dsn)
		okErr(t, err)
		if maxConns > 0 {
			db.SetMaxOpenConns(maxConns)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	table := fmt.Sprintf("%s_%d", prefix, time.Now().UnixNano())
	t.Cleanup(func() {
		db := open()
		_, _ = db.Exec("DROP TABLE IF EXISTS " + table)
		_, _ = db.Exec("DROP TABLE IF EXISTS " + table + "_attempts")
	})
	return open, table
}

func TestSQLRateLimitBurstCappedPostgres(t *testing.T) {
	open, table := openPGRLStore(t, "rl_burst", 20)
	a, b := NewSQLRateLimitStore(open(), table), NewSQLRateLimitStore(open(), table)
	okErr(t, a.EnsureSchema(context.Background()))
	assertBurstCapped(t, []*SQLRateLimitStore{a, b})
}

func TestSQLRateLimitSweepClearsAttemptsUnderExpiredBlock(t *testing.T) {
	s, db := newRLStore(t)
	checkSweepClearsCoveredAttempts(t, s, db, "auth_rate_limits")
}

func TestSQLRateLimitSweepClearsAttemptsUnderExpiredBlockPostgres(t *testing.T) {
	open, table := openPGRLStore(t, "rl_sweep", 0)
	db := open()
	s := NewSQLRateLimitStore(db, table)
	okErr(t, s.EnsureSchema(context.Background()))
	checkSweepClearsCoveredAttempts(t, s, db, table)
}

func checkSweepClearsCoveredAttempts(t *testing.T, s *SQLRateLimitStore, db *sql.DB, table string) {
	t.Helper()
	cfg := RateLimiterConfig{MaxAttempts: 3, Window: time.Hour, BlockDuration: time.Minute, Scope: "login_ip"}
	key, other := "login_ip|203.0.113.9", "login_ip|203.0.113.10"
	attemptAt, blockedUntil := time.Now().Add(-10*time.Minute).UnixMilli(), time.Now().Add(-9*time.Minute).UnixMilli()
	qBlocks, qAttempts := query.QuoteFolded(table), query.QuoteFolded(table+"_attempts")
	for _, k := range []string{key, other} {
		for range 4 {
			pgExec(t, db, fmt.Sprintf("INSERT INTO %s (rl_key, attempted_at_ms) VALUES ($1, $2)", qAttempts), k, attemptAt)
		}
		pgExec(t, db, fmt.Sprintf("INSERT INTO %s (rl_key, blocked_until_ms) VALUES ($1, $2)", qBlocks), k, blockedUntil)
	}
	pgExec(t, db, fmt.Sprintf("INSERT INTO %s (rl_key, attempted_at_ms) VALUES ($1, $2)", qAttempts), other, time.Now().Add(-time.Minute).UnixMilli())
	wantRLAllow(t, s, "login_ip|198.51.100.1", cfg)
	wantRLAllow(t, s, key, cfg)
	if left := countRows(t, db, table+"_attempts WHERE rl_key = $1", other); left != 1 {
		t.Errorf("sweep left %d attempts for other key, want 1", left)
	}
}

func checkRLScopeCaseParity(t *testing.T, db *sql.DB) {
	t.Helper()
	store := NewSQLRateLimitStore(db, "auth_rate_limits")
	okErr(t, store.EnsureSchema(context.Background()))
	scope := "login_é%|"
	keys := []string{
		ratelimit.NamespaceScope(scope) + "|covered",
		ratelimit.NamespaceScope("Login_é%|") + "|covered",
	}
	seedRLCaseKeys(t, db, keys, time.Now())
	cfg := RateLimiterConfig{Scope: scope, MaxAttempts: 3, Window: time.Minute, BlockDuration: time.Minute}
	wantRLAllow(t, store, ratelimit.NamespaceScope(scope)+"|sweep", cfg)
	for i, key := range keys {
		attempts := countRows(t, db, "auth_rate_limits_attempts WHERE rl_key = $1", key)
		blocks := countRows(t, db, "auth_rate_limits WHERE rl_key = $1", key)
		if want := 1 + 2*i; attempts != want || blocks != i {
			t.Errorf("%q kept %d attempts and %d blocks; want %d and %d", key, attempts, blocks, want, i)
		}
	}
}

func seedRLCaseKeys(t *testing.T, db *sql.DB, keys []string, now time.Time) {
	t.Helper()
	for _, key := range keys {
		for _, at := range []time.Time{now.Add(-time.Hour), now.Add(-20 * time.Second), now.Add(-time.Second)} {
			pgExec(t, db, "INSERT INTO auth_rate_limits_attempts (rl_key, attempted_at_ms) VALUES ($1, $2)", key, at.UnixMilli())
		}
		pgExec(t, db, "INSERT INTO auth_rate_limits (rl_key, blocked_until_ms) VALUES ($1, $2)", key, now.Add(-10*time.Second).UnixMilli())
	}
}

func TestRateLimitScopeCaseParity(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		_, db := newRLStore(t)
		checkRLScopeCaseParity(t, db)
	})
	t.Run("postgres", func(t *testing.T) { checkRLScopeCaseParity(t, pgtest.DB(t)) })
}
