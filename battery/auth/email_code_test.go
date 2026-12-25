package auth

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/router"
)

type emailCodeFixture struct {
	mgr    *AuthManager
	users  *memoryUserStore
	plugin *EmailCodePlugin
	sender *recordingMailer
	twofa  *TwoFAPlugin
	r      *router.Router
}

type emailCodeOpts struct {
	store  MagicLinkTokenStore
	secret string
	twofa  bool
	mail   *RateLimiterConfig
}

func newEmailCodeFixture(t *testing.T, o emailCodeOpts) *emailCodeFixture {
	t.Helper()
	if o.secret == "" {
		o.secret = "test-secret-for-email-codes"
	}
	if o.store == nil {
		o.store = NewMemoryMagicLinkTokenStore()
	}
	if o.mail == nil {
		o.mail = &RateLimiterConfig{MaxAttempts: 1000, Window: time.Minute, BlockDuration: time.Minute}
	}
	sender := &recordingMailer{}
	cfg := EmailCodeConfig{EmailSender: sender, TokenStore: o.store, OnSuccessURL: "/app"}
	var plugins []AuthPlugin
	var twofa *TwoFAPlugin
	if o.twofa {
		twofa = NewTwoFAPlugin(TwoFAConfig{})
		plugins = append(plugins, twofa)
		cfg.TwoFactorURL = "/login/2fa"
	}
	plugin := NewEmailCodePlugin(cfg)
	plugins = append(plugins, plugin)
	rig := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) {
		c.JWTSecret, c.SessionTTL, c.SessionCookie, c.MailAddressRateLimit = o.secret, time.Hour, "session_id", o.mail
	}), rigPlugins(plugins...))
	return &emailCodeFixture{mgr: rig.mgr, users: rig.users, plugin: plugin, sender: sender, twofa: twofa, r: rig.router}
}

func (f *emailCodeFixture) post(t *testing.T, path string, body map[string]string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	return serveJSON(f.r, http.MethodPost, path, body, withCookies(cookies...))
}

// send asks for a code and returns the challenge cookie and the code mailed.
func (f *emailCodeFixture) send(t *testing.T, email string) (*http.Cookie, string) {
	t.Helper()
	w := f.post(t, "/auth/email-code/send", map[string]string{"email": email})
	wantCode(t, w, http.StatusOK)
	c := mustCookie(t, w, f.plugin.cookieName())
	if c.Value == "" || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
		t.Fatalf("challenge cookie must be non-empty HttpOnly SameSite=Strict: %+v", c)
	}
	return c, f.sender.last().Body
}

func (f *emailCodeFixture) verify(t *testing.T, code string, c *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	return f.post(t, "/auth/email-code/verify", map[string]string{"code": code}, c)
}

// wrong returns a code that is not want.
func wrong(want string) string {
	if want == "00000000" {
		return "11111111"
	}
	return "00000000"
}

func TestEmailCode_SendThenVerify_SignsInNewVerifiedAccount(t *testing.T) {
	f := newEmailCodeFixture(t, emailCodeOpts{})
	c, code := f.send(t, "New@Example.com")
	if got := f.sender.last().To; got != "new@example.com" {
		t.Fatalf("code mailed to %q, want canonical address", got)
	}
	if !regexp.MustCompile(`^\d{8}$`).MatchString(code) {
		t.Fatalf("code %q is not eight digits", code)
	}

	w := f.verify(t, code[:4]+" "+code[4:], c)
	wantCode(t, w, http.StatusOK)
	resp := decodeJSONMap(t, w)
	if resp["redirect"] != "/app" || resp["two_factor_required"] != nil {
		t.Fatalf("response: %v", resp)
	}
	sc := mustCookie(t, w, "session_id")
	sess, err := f.mgr.SessionStore().Get(context.Background(), sc.Value)
	if err != nil || sess.PendingTwoFactor {
		t.Fatalf("session: %+v %v", sess, err)
	}
	u, _, err := f.users.FindByEmail(context.Background(), "new@example.com")
	if err != nil || u.GetID() != sess.UserID {
		t.Fatalf("account: %v %v", u, err)
	}
	if ok, _ := f.users.IsEmailVerified(context.Background(), u.GetID()); !ok {
		t.Fatal("the code proved the mailbox, so the new account is verified")
	}
	if cl := findCookie(w, f.plugin.cookieName()); cl == nil || cl.MaxAge >= 0 {
		t.Fatal("verify must clear the challenge cookie")
	}
	wantCode(t, f.verify(t, code, c), http.StatusUnauthorized)
}

func TestEmailCode_CodeIsBoundToTheRequestingBrowser(t *testing.T) {
	f := newEmailCodeFixture(t, emailCodeOpts{})
	_, victimCode := f.send(t, "victim@example.com")
	attackerCookie, _ := f.send(t, "attacker@example.com")
	forged := &http.Cookie{Name: f.plugin.cookieName(), Value: strings.Repeat("ab", 32)}
	for _, c := range []*http.Cookie{nil, attackerCookie, forged} {
		wantCode(t, f.verify(t, victimCode, c), http.StatusUnauthorized)
	}
}

func TestEmailCode_ChallengeDroppedAfterFiveGuesses(t *testing.T) {
	f := newEmailCodeFixture(t, emailCodeOpts{})
	c, code := f.send(t, "alice@example.com")
	for i := 0; i < emailCodeChallengeGuesses-1; i++ {
		wantCode(t, f.verify(t, wrong(code), c), http.StatusUnauthorized)
	}
	wantCode(t, f.verify(t, code, c), http.StatusOK)

	c, code = f.send(t, "alan@example.com")
	for i := 0; i < emailCodeChallengeGuesses; i++ {
		f.verify(t, wrong(code), c)
	}
	w := f.verify(t, code, c)
	wantCode(t, w, http.StatusTooManyRequests)
	if findCookie(w, "session_id") != nil {
		t.Fatal("a spent challenge must sign in nobody")
	}
	if _, err := f.plugin.peeker.PeekToken(context.Background(), c.Value); err == nil {
		t.Fatal("a spent challenge is dropped from the store")
	}
}

func TestEmailCode_AddressGuessBudgetSpansChallenges(t *testing.T) {
	f := newEmailCodeFixture(t, emailCodeOpts{})
	budget := f.plugin.config.AddressGuessLimit.MaxAttempts
	for spent := 0; spent < budget; {
		c, code := f.send(t, "bob@example.com")
		for i := 0; i < emailCodeChallengeGuesses-1 && spent < budget; i++ {
			f.verify(t, wrong(code), c)
			spent++
		}
	}
	c, code := f.send(t, "bob@example.com")
	wantCode(t, f.verify(t, code, c), http.StatusTooManyRequests)
	c, code = f.send(t, "carol@example.com")
	wantCode(t, f.verify(t, code, c), http.StatusOK)
}

func TestEmailCode_AddressCooldownLooksLikeASend(t *testing.T) {
	f := newEmailCodeFixture(t, emailCodeOpts{mail: &RateLimiterConfig{MaxAttempts: 1, Window: time.Hour, BlockDuration: time.Hour}})
	_, firstCode := f.send(t, "dana@example.com")
	decoy, _ := f.send(t, "dana@example.com")
	if f.sender.count() != 1 {
		t.Fatalf("cooldown must hold back mail: sent %d", f.sender.count())
	}
	wantCode(t, f.verify(t, firstCode, decoy), http.StatusUnauthorized)
}

func TestEmailCode_CooldownChallengeIsIndistinguishable(t *testing.T) {
	cooldown := &RateLimiterConfig{MaxAttempts: 1, Window: time.Hour, BlockDuration: time.Hour}
	resend := func(f *emailCodeFixture, c *http.Cookie) (int, bool, string) {
		w := f.post(t, "/auth/email-code/send", map[string]string{"email": "hal@example.com"}, c)
		return w.Code, findCookie(w, f.plugin.cookieName()) != nil, w.Body.String()
	}
	mailed := newEmailCodeFixture(t, emailCodeOpts{mail: cooldown})
	realC, _ := mailed.send(t, "hal@example.com")

	held := newEmailCodeFixture(t, emailCodeOpts{mail: cooldown})
	held.send(t, "hal@example.com")
	decoy, _ := held.send(t, "hal@example.com")
	if held.sender.count() != 1 {
		t.Fatalf("cooldown challenge code must not be mailed: sent %d", held.sender.count())
	}

	aCode, aCookie, aBody := resend(mailed, realC)
	bCode, bCookie, bBody := resend(held, decoy)
	if aCode != bCode || aCookie != bCookie || aBody != bBody {
		t.Fatalf("resend answers differ: mailed (%d, %v, %q) vs cooldown (%d, %v, %q)", aCode, aCookie, aBody, bCode, bCookie, bBody)
	}
	for _, pair := range []struct {
		f *emailCodeFixture
		c *http.Cookie
	}{{mailed, realC}, {held, decoy}} {
		for i := 0; i < emailCodeChallengeGuesses; i++ {
			pair.f.verify(t, "00000000", pair.c)
		}
		wantCode(t, pair.f.verify(t, "00000000", pair.c), http.StatusTooManyRequests)
	}
}

func TestEmailCode_ResendInCooldownKeepsLiveChallenge(t *testing.T) {
	f := newEmailCodeFixture(t, emailCodeOpts{mail: &RateLimiterConfig{MaxAttempts: 1, Window: time.Hour, BlockDuration: time.Hour}})
	c, code := f.send(t, "ed@example.com")
	w := f.post(t, "/auth/email-code/send", map[string]string{"email": "ed@example.com"}, c)
	wantCode(t, w, http.StatusOK)
	if f.sender.count() != 1 || findCookie(w, f.plugin.cookieName()) != nil {
		t.Fatalf("resend must keep live challenge without remailing (sent=%d)", f.sender.count())
	}
	wantCode(t, f.verify(t, code, c), http.StatusOK)
}

func TestEmailCode_ResendInCooldownForAnotherAddressGetsDecoy(t *testing.T) {
	f := newEmailCodeFixture(t, emailCodeOpts{mail: &RateLimiterConfig{MaxAttempts: 1, Window: time.Hour, BlockDuration: time.Hour}})
	c, _ := f.send(t, "fran@example.com")
	f.send(t, "gus@example.com")
	w := f.post(t, "/auth/email-code/send", map[string]string{"email": "gus@example.com"}, c)
	if got := findCookie(w, f.plugin.cookieName()); got == nil || got.Value == c.Value {
		t.Fatal("a cooldown send for another address must answer with a decoy cookie")
	}
}

func TestEmailCode_CrossSiteFormsRefused(t *testing.T) {
	f := newEmailCodeFixture(t, emailCodeOpts{})
	c, code := f.send(t, "erin@example.com")
	for _, tc := range []struct{ path, field, value string }{
		{"/auth/email-code/send", "email", "erin@example.com"},
		{"/auth/email-code/verify", "code", code},
	} {
		w := serveForm(f.r, tc.path, url.Values{tc.field: {tc.value}}, withReqHeader("Sec-Fetch-Site", "cross-site"), withCookie(c))
		wantCode(t, w, http.StatusForbidden)
	}
	wantCode(t, f.verify(t, code, c), http.StatusOK)
}

func TestEmailCode_FormFlowRedirects(t *testing.T) {
	f := newEmailCodeFixture(t, emailCodeOpts{})
	w := serveForm(f.r, "/auth/email-code/send", url.Values{"email": {"fay@example.com"}, "next": {"/login/code"}}, withReqHeader("Sec-Fetch-Site", "same-origin"))
	wantCode(t, w, http.StatusSeeOther)
	if loc := w.Header().Get("Location"); loc != "/login/code" {
		t.Fatalf("send Location = %q, want /login/code", loc)
	}
	c := mustCookie(t, w, f.plugin.cookieName())
	w = serveForm(f.r, "/auth/email-code/verify", url.Values{"code": {f.sender.last().Body}}, withReqHeader("Sec-Fetch-Site", "same-origin"), withCookie(c))
	wantCode(t, w, http.StatusSeeOther)
	if loc := w.Header().Get("Location"); loc != "/app" {
		t.Fatalf("verify Location = %q, want /app", loc)
	}
	mustCookie(t, w, "session_id")
}

func TestEmailCode_TwoFactorAccountStaysPending(t *testing.T) {
	f := newEmailCodeFixture(t, emailCodeOpts{twofa: true})
	u := seedUser(t, f.users, "gail@example.com", "pw-irrelevant-1")
	_ = f.users.MarkEmailVerified(context.Background(), u.GetID())
	if err := f.twofa.store.SetTwoFA(context.Background(), u.GetID(), &TwoFAState{Enabled: true, Verified: true, Secret: GenerateSecret()}); err != nil {
		t.Fatal(err)
	}
	c, code := f.send(t, "gail@example.com")
	w := f.verify(t, code, c)
	wantCode(t, w, http.StatusOK)
	resp := decodeJSONMap(t, w)
	if resp["two_factor_required"] != true || resp["redirect"] != "/login/2fa" {
		t.Fatalf("verify: %v", resp)
	}
	sess, _ := f.mgr.SessionStore().Get(context.Background(), mustCookie(t, w, "session_id").Value)
	if !sess.PendingTwoFactor {
		t.Fatal("a code alone must not pass the second factor")
	}
}

func TestEmailCode_InitNeedsTwoFactorURLNextToTwoFA(t *testing.T) {
	rig := newAuthRig(t, rigProd(), rigNoInit(), rigPlugins(NewTwoFAPlugin(TwoFAConfig{}), NewEmailCodePlugin(EmailCodeConfig{EmailSender: &recordingMailer{}})))
	if err := rig.mgr.Init(nil); err == nil || !strings.Contains(err.Error(), "TwoFactorURL") {
		t.Fatalf("Init: %v", err)
	}
}

func TestEmailCode_NoSenderFailsClosed(t *testing.T) {
	rig := newAuthRig(t, rigProd(), rigPlugins(NewEmailCodePlugin(EmailCodeConfig{})))
	wantCode(t, rig.postJSON("/auth/email-code/send", map[string]string{"email": "a@example.com"}), http.StatusServiceUnavailable)
}

func TestEmailCode_ReplicasShareCodes(t *testing.T) {
	store := NewMemoryMagicLinkTokenStore()
	a := newEmailCodeFixture(t, emailCodeOpts{store: store})
	b := newEmailCodeFixture(t, emailCodeOpts{store: store})
	other := newEmailCodeFixture(t, emailCodeOpts{store: store, secret: "a-different-secret-entirely"})

	c, code := a.send(t, "hal@example.com")
	wantCode(t, other.verify(t, code, c), http.StatusUnauthorized)
	wantCode(t, b.verify(t, code, c), http.StatusOK)
}

func TestEmailCode_PasswordResetDropsOutstandingCodes(t *testing.T) {
	f := newEmailCodeFixture(t, emailCodeOpts{})
	u := seedUser(t, f.users, "ivy@example.com", "pw-irrelevant-2")
	_ = f.users.MarkEmailVerified(context.Background(), u.GetID())
	c, code := f.send(t, "Ivy@Example.com")
	if err := f.mgr.dropMagicLinks(context.Background(), u.GetID(), "password_reset", ""); err != nil {
		t.Fatal(err)
	}
	wantCode(t, f.verify(t, code, c), http.StatusUnauthorized)
}

func TestEmailCode_TokensDoNotCrossFlows(t *testing.T) {
	f := newEmailCodeFixture(t, emailCodeOpts{})
	link, _ := createPurposeToken(context.Background(), f.plugin.tokenStore, purposeMagicLink, "jo@example.com", time.Minute)
	c := &http.Cookie{Name: f.plugin.cookieName(), Value: link}
	wantCode(t, f.verify(t, f.plugin.codeFor(link), c), http.StatusUnauthorized)
	if _, err := f.plugin.peeker.PeekToken(context.Background(), link); err != nil {
		t.Fatal("the refused attempt must not burn the magic link")
	}
	for i := 0; i < emailCodeChallengeGuesses; i++ {
		wantCode(t, f.verify(t, f.plugin.codeFor(link), c), http.StatusUnauthorized)
	}
}

func TestEmailCode_DevModeLogsNoCode(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	p := NewEmailCodePlugin(EmailCodeConfig{DevMode: true})
	rig := newAuthRig(t, rigProd(), rigPlugins(p))
	w := rig.postJSON("/auth/email-code/send", map[string]string{"email": "dev@example.com"})
	wantCode(t, w, http.StatusOK)
	code := p.codeFor(mustCookie(t, w, p.cookieName()).Value)
	if strings.Contains(buf.String(), code) || strings.Contains(buf.String(), "dev@example.com") {
		t.Fatalf("dev log carries code or address: %s", buf.String())
	}
	if !strings.Contains(buf.String(), hashedIdentifier(code)) {
		t.Fatalf("dev log missing code hash: %s", buf.String())
	}
}

type failingLimitStore struct{}

func (failingLimitStore) Allow(context.Context, string, RateLimiterConfig) (bool, time.Duration, error) {
	return false, time.Second, errors.New("limiter store unreachable")
}

func TestEmailCode_GuessBudgetStoreErrorRefuses(t *testing.T) {
	f := newEmailCodeFixture(t, emailCodeOpts{})
	c, code := f.send(t, "eve@example.com")
	healthy := f.plugin.address
	f.plugin.address = newScopedRateLimiter(RateLimiterConfig{MaxAttempts: 10, Window: time.Hour, BlockDuration: time.Hour, Store: failingLimitStore{}}, "emailcode_address")
	for i := 0; i <= emailCodeChallengeGuesses; i++ {
		wantCode(t, f.verify(t, code, c), http.StatusServiceUnavailable)
	}
	if _, err := f.plugin.peeker.PeekToken(context.Background(), c.Value); err != nil {
		t.Fatal("a store error must not drop the challenge")
	}
	f.plugin.address = healthy
	wantCode(t, f.verify(t, code, c), http.StatusOK)
}

type noCheckerUsers struct{ UserStore }

func TestMailboxSignInRefusesStoreWithoutVerifiedChecker(t *testing.T) {
	users := newMemoryUserStore()
	seedUser(t, users, "ida@example.com", "pw-irrelevant-3")
	sender := &recordingMailer{}
	p := NewEmailCodePlugin(EmailCodeConfig{EmailSender: sender})
	rig := newAuthRig(t, rigProd(), rigUserStore(noCheckerUsers{users}), rigConfig(func(c *AuthConfig) {
		c.SessionCookie = "session_id"
	}), rigPlugins(p))
	f := &emailCodeFixture{mgr: rig.mgr, plugin: p, sender: sender, r: rig.router}
	c, code := f.send(t, "ida@example.com")
	w := f.verify(t, code, c)
	wantErrReason(t, w, http.StatusInternalServerError, reasonStoreNoVerifiedChecker.Code())
	if findCookie(w, "session_id") != nil {
		t.Fatal("no session for a sign-in the store cannot judge")
	}
}

func TestEmailCode_SentToNamesTheBrowsersAddress(t *testing.T) {
	f := newEmailCodeFixture(t, emailCodeOpts{})
	c, code := f.send(t, "ada@example.com")
	ask := func(cookies ...*http.Cookie) string {
		r := httptest.NewRequest(http.MethodGet, "/sign-in/code", nil)
		for _, ck := range cookies {
			r.AddCookie(ck)
		}
		return f.plugin.SentTo(r)
	}
	if got := ask(c); got != "ada@example.com" {
		t.Errorf("SentTo = %q, want ada@example.com", got)
	}
	forged, foreign := *c, *c
	forged.Value = "not-a-challenge"
	link, err := createPurposeToken(context.Background(), f.plugin.tokenStore, purposeMagicLink, "ada@example.com", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	foreign.Value = link
	if got := ask() + ask(&forged) + ask(&foreign); got != "" {
		t.Errorf("SentTo = %q for non-challenge browser", got)
	}
	f.verify(t, code, c)
	if got := ask(c); got != "" {
		t.Errorf("SentTo = %q after code was used", got)
	}
}

// ─── cross-flow token purpose binding ───────────────────────────────────────

type tokenPurposeHarness struct {
	t            *testing.T
	rig          *authRig
	store        *hookPasswordUserStore
	resetSender  *recordingMailer
	verifySender *recordingMailer
	magicSender  *recordingMailer
	victimEmail  string
	victimID     string
}

func newTokenPurposeHarnessOn(t *testing.T, tokenStore MagicLinkTokenStore) *tokenPurposeHarness {
	t.Helper()
	store := newHookPasswordUserStore()
	resetSender, verifySender, magicSender := &recordingMailer{}, &recordingMailer{}, &recordingMailer{}
	rig := newAuthRig(t,
		rigUserStore(store),
		rigConfig(func(c *AuthConfig) {
			c.SessionTTL, c.SessionCookie = time.Hour, "session_id"
			c.MailAddressRateLimit = &RateLimiterConfig{MaxAttempts: 100, Window: time.Minute}
		}),
		rigCore(),
		rigPlugins(
			NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "http://localhost", TokenTTL: time.Hour, EmailSender: resetSender, TokenStore: tokenStore}),
			NewEmailVerificationPlugin(EmailVerificationConfig{BaseURL: "http://localhost", EmailSender: verifySender, TokenStore: tokenStore}),
			NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "http://localhost", EmailSender: magicSender, TokenStore: tokenStore}),
		),
	)
	u := rig.seedUser("v@example.com", "oldpw123")
	return &tokenPurposeHarness{
		t: t, rig: rig, store: store,
		resetSender: resetSender, verifySender: verifySender, magicSender: magicSender,
		victimEmail: "v@example.com", victimID: u.GetID(),
	}
}

func (h *tokenPurposeHarness) mintToken(path string, payload any, sender *recordingMailer, opts ...reqOption) string {
	h.t.Helper()
	got := make(chan string, 1)
	sender.onSend = func(_ context.Context, _, body string) error {
		select {
		case got <- body:
		default:
		}
		return nil
	}
	wantCode(h.t, h.rig.postJSON(path, payload, opts...), http.StatusOK)
	var body string
	select {
	case body = <-got:
	case <-time.After(5 * time.Second):
		h.t.Fatalf("timed out waiting for email from %s", path)
	}
	tok := extractTokenFromBody(body)
	if tok == "" {
		h.t.Fatalf("no token in email body for %s: %q", path, body)
	}
	return tok
}

func (h *tokenPurposeHarness) mintResetToken() string {
	return h.mintToken("/auth/forgot-password", map[string]string{"email": h.victimEmail}, h.resetSender)
}

func (h *tokenPurposeHarness) mintVerificationToken() string {
	_, c := h.rig.mintSession(h.victimID)
	return h.mintToken("/auth/send-verification", map[string]string{}, h.verifySender, withCookie(c))
}

func (h *tokenPurposeHarness) mintMagicLinkToken() string {
	return h.mintToken("/auth/magic-link/send", map[string]string{"email": h.victimEmail}, h.magicSender)
}

func (h *tokenPurposeHarness) attemptReset(tok string) int {
	return h.rig.postJSON("/auth/reset-password", map[string]string{"token": tok, "password": "attackerpw1"}).Code
}

func (h *tokenPurposeHarness) attemptVerifyEmail(tok string) int {
	_, c := h.rig.mintSession(h.victimID)
	return h.rig.get("/auth/verify-email?token="+tok, withCookie(c)).Code
}

func (h *tokenPurposeHarness) attemptMagicVerify(tok string) int {
	return h.rig.postForm("/auth/magic-link/verify", url.Values{"token": {tok}}, withReqHeader("Sec-Fetch-Site", "same-origin")).Code
}

func (h *tokenPurposeHarness) passwordHash() string {
	h.t.Helper()
	_, hash, err := h.store.FindByEmail(context.Background(), h.victimEmail)
	if err != nil {
		h.t.Fatalf("FindByEmail: %v", err)
	}
	return hash
}

func (h *tokenPurposeHarness) assertTokenRefusedAtReset(tok, label, where string) {
	h.t.Helper()
	before := h.passwordHash()
	if code := h.attemptReset(tok); code != http.StatusUnauthorized {
		h.t.Errorf("SECURITY: [token-purpose] %s at /auth/reset-password%s: got %d, want 401", label, where, code)
	}
	if after := h.passwordHash(); after != before {
		h.t.Errorf("SECURITY: [token-purpose] %s changed victim's password hash%s", label, where)
	}
}

func (h *tokenPurposeHarness) assertResetTokenRefusedElsewhere(where string) {
	h.t.Helper()
	if code := h.attemptVerifyEmail(h.mintResetToken()); code != http.StatusUnauthorized {
		h.t.Errorf("SECURITY: [token-purpose] reset token at /auth/verify-email%s: got %d, want 401", where, code)
	}
	if ok, _ := h.store.IsEmailVerified(context.Background(), h.victimID); ok {
		h.t.Error("SECURITY: [token-purpose] reset token marked victim's email verified" + where)
	}
	if code := h.attemptMagicVerify(h.mintResetToken()); code != http.StatusUnauthorized {
		h.t.Errorf("SECURITY: [token-purpose] reset token at /auth/magic-link/verify%s: got %d, want 401", where, code)
	}
	if _, _, err := h.store.FindByEmail(context.Background(), h.victimID); err == nil {
		h.t.Error("SECURITY: [token-purpose] reset token auto-created an account keyed by userID")
	}
}

func (h *tokenPurposeHarness) assertEachFlowServesOwnToken() {
	if code := h.attemptReset(h.mintResetToken()); code != http.StatusOK {
		h.t.Errorf("reset token at /auth/reset-password: got %d, want 200", code)
	}
	if code := h.attemptVerifyEmail(h.mintVerificationToken()); code != http.StatusOK {
		h.t.Errorf("verification token at /auth/verify-email: got %d, want 200", code)
	}
	if code := h.attemptMagicVerify(h.mintMagicLinkToken()); code != http.StatusFound {
		h.t.Errorf("magic-link token at /auth/magic-link/verify: got %d, want 302", code)
	}
}

func TestSharedStoreStillServesOwnFlows(t *testing.T) {
	newTokenPurposeHarnessOn(t, newSQLStore(t)).assertEachFlowServesOwnToken()
}

func TestVerificationTokenCannotResetPassword(t *testing.T) {
	h := newTokenPurposeHarnessOn(t, newSQLStore(t))
	h.assertTokenRefusedAtReset(h.mintVerificationToken(), "verification token", "")
}

func TestResetTokenCannotDriveOtherFlows(t *testing.T) {
	newTokenPurposeHarnessOn(t, newSQLStore(t)).assertResetTokenRefusedElsewhere("")
}

func TestMagicLinkTokenCannotResetPassword(t *testing.T) {
	h := newTokenPurposeHarnessOn(t, newSQLStore(t))
	tok := h.mintMagicLinkToken()
	if code := h.attemptReset(tok); code != http.StatusUnauthorized {
		t.Errorf("SECURITY: [token-purpose] magic-link token at /auth/reset-password: got %d, want 401", code)
	}
	if code := h.attemptMagicVerify(tok); code != http.StatusFound {
		t.Errorf("SECURITY: [token-purpose] magic-link token was consumed by reset endpoint; got %d, want 302", code)
	}
}

// nonPeekingTokenStore exposes only the bare MagicLinkTokenStore methods
// (no PeekToken, no DeleteTokensForPayload) so the post-redeem purpose check runs.
type nonPeekingTokenStore struct{ inner *SQLMagicLinkTokenStore }

func (s *nonPeekingTokenStore) CreateToken(ctx context.Context, payload string, ttl time.Duration) (string, error) {
	return s.inner.CreateToken(ctx, payload, ttl)
}
func (s *nonPeekingTokenStore) RedeemToken(ctx context.Context, token string) (string, error) {
	return s.inner.RedeemToken(ctx, token)
}
func (s *nonPeekingTokenStore) Cleanup(ctx context.Context) (int, error) {
	return s.inner.Cleanup(ctx)
}

func newNonPeekingHarness(t *testing.T) *tokenPurposeHarness {
	t.Helper()
	s := &nonPeekingTokenStore{inner: newSQLStore(t)}
	if _, ok := any(s).(MagicLinkTokenPeeker); ok {
		t.Fatal("nonPeekingTokenStore must not implement MagicLinkTokenPeeker")
	}
	if _, ok := any(s).(MagicLinkTokenPurger); ok {
		t.Fatal("nonPeekingTokenStore must not implement MagicLinkTokenPurger")
	}
	return newTokenPurposeHarnessOn(t, s)
}

func TestNonPeekingStoreStillServesOwnFlows(t *testing.T) {
	newNonPeekingHarness(t).assertEachFlowServesOwnToken()
}

func TestNonPeekingStoreRefusesVerificationTokenAtReset(t *testing.T) {
	h := newNonPeekingHarness(t)
	h.assertTokenRefusedAtReset(h.mintVerificationToken(), "verification token", " on a non-peeking store")
}

func TestNonPeekingStoreRefusesResetTokenElsewhere(t *testing.T) {
	newNonPeekingHarness(t).assertResetTokenRefusedElsewhere(" on a non-peeking store")
}

func TestNonPeekingStoreRefusesMagicLinkTokenAtReset(t *testing.T) {
	h := newNonPeekingHarness(t)
	h.assertTokenRefusedAtReset(h.mintMagicLinkToken(), "magic-link token", " on a non-peeking store")
}

func TestNonPeekingStoreBurnsMisdirectedToken(t *testing.T) {
	h := newNonPeekingHarness(t)
	tok := h.mintMagicLinkToken()
	if code := h.attemptReset(tok); code != http.StatusUnauthorized {
		t.Fatalf("magic-link token at /auth/reset-password: got %d, want 401", code)
	}
	if code := h.attemptMagicVerify(tok); code != http.StatusUnauthorized {
		t.Errorf("misdirected token on non-peeking store: got %d, want 401 (consumed)", code)
	}
}
