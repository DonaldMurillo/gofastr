package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

// ─── Shared email-test doubles & claim harness ──────────────────────────────

// stubEmailSender records the most recent email sent. Reused across verification,
// reset, claim, passkey, and audit tests.
type stubEmailSender struct {
	mu            sync.Mutex
	lastTo        string
	lastBody      string
	sent          chan struct{}
	sendCount     int
	observedCount int
}

func (s *stubEmailSender) Send(_ context.Context, to, body string) error {
	s.mu.Lock()
	s.lastTo, s.lastBody = to, body
	s.sendCount++
	if s.sent == nil {
		s.sent = make(chan struct{}, 1)
	}
	sent := s.sent
	s.mu.Unlock()
	select {
	case sent <- struct{}{}:
	default:
	}
	return nil
}

func (s *stubEmailSender) delivered(t *testing.T, d time.Duration) (string, string) {
	t.Helper()
	for deadline := time.Now().Add(d); ; time.Sleep(5 * time.Millisecond) {
		s.mu.Lock()
		if s.sendCount > s.observedCount {
			s.observedCount = s.sendCount
			to, body := s.lastTo, s.lastBody
			s.mu.Unlock()
			return to, body
		}
		s.mu.Unlock()
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %v waiting for an email", d)
		}
	}
}

func (s *stubEmailSender) snapshot() (string, string) {
	deadline := time.After(time.Second)
	for {
		s.mu.Lock()
		if s.sendCount > s.observedCount {
			s.observedCount = s.sendCount
			to, body := s.lastTo, s.lastBody
			s.mu.Unlock()
			return to, body
		}
		if s.sent == nil {
			s.sent = make(chan struct{}, 1)
		}
		sent, to, body := s.sent, s.lastTo, s.lastBody
		s.mu.Unlock()
		select {
		case <-sent:
		case <-deadline:
			return to, body
		}
	}
}

func extractTokenFromBody(body string) string {
	_, rest, ok := strings.Cut(body, "token=")
	if !ok {
		return ""
	}
	if amp := strings.IndexByte(rest, '&'); amp > 0 {
		return rest[:amp]
	}
	return rest
}

// userStoreWithPassword is a UserStore + PasswordSetter + EmailVerifier for tests.
type userStoreWithPassword struct {
	*memoryUserStore
	verifiedIDs map[string]bool
}

func newUserStoreWithPassword() *userStoreWithPassword {
	return &userStoreWithPassword{memoryUserStore: newMemoryUserStore(), verifiedIDs: map[string]bool{}}
}

func (s *userStoreWithPassword) SetPassword(_ context.Context, userID, hashedPassword string) error {
	if e, ok := s.byID[userID]; ok {
		e.hash = hashedPassword
		return nil
	}
	return ErrUserNotFound
}

func (s *userStoreWithPassword) MarkEmailVerified(_ context.Context, userID string) error {
	if _, ok := s.byID[userID]; !ok {
		return ErrUserNotFound
	}
	s.verifiedIDs[userID] = true
	return nil
}

type claimLinkSender struct {
	mu   sync.Mutex
	urls []string
}

func (s *claimLinkSender) SendMagicLink(_ context.Context, _, link string) error {
	s.mu.Lock()
	s.urls = append(s.urls, link)
	s.mu.Unlock()
	return nil
}

func (s *claimLinkSender) last(t *testing.T) string {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.urls) == 0 {
		t.Fatal("no magic link sent")
	}
	u, err := url.Parse(s.urls[len(s.urls)-1])
	if err != nil {
		t.Fatalf("parse link: %v", err)
	}
	return u.Query().Get("token")
}

type claimRig struct {
	t        *testing.T
	mgr      *AuthManager
	store    *EntityUserStore
	r        *router.Router
	links    *claimLinkSender
	resets   *stubEmailSender
	verifies *stubEmailSender
	corp     *mockProvider
	google   *mockProvider
	tokens   APITokenStore
}

func newClaimRig(t *testing.T, wrap ...func(*EntityUserStore) UserStore) *claimRig {
	t.Helper()
	db := sqltest.OpenMemory(t)
	store := NewEntityUserStore(db, "claim_users")
	tokens, err := NewSQLAPITokenStore(db)
	if err != nil {
		t.Fatalf("token store: %v", err)
	}
	rig := &claimRig{
		t: t, store: store, tokens: tokens,
		links: &claimLinkSender{}, resets: &stubEmailSender{}, verifies: &stubEmailSender{},
		corp: &mockProvider{
			name:      "corp",
			tokenResp: &OAuth2Token{AccessToken: "corp-access"}, // not-a-secret: mock provider fixture
			userResp:  &OAuth2UserInfo{ID: "attacker-sub", Email: "victim@example.com"},
		},
		google: &mockProvider{
			name:      "google",
			tokenResp: &OAuth2Token{AccessToken: "google-access"}, // not-a-secret: mock provider fixture
			userResp:  &OAuth2UserInfo{ID: "victim-sub", Email: "victim@example.com", EmailVerified: true},
		},
	}
	var users UserStore = store
	for _, w := range wrap {
		users = w(store)
	}
	base := newAuthRig(t, rigProd(),
		rigConfig(func(c *AuthConfig) {
			c.JWTSecret = "claim-secret-0123456789abcdef-0123456789abcdef"
			c.SessionCookie = "session_id"
			c.UserStore = users
			c.MailAddressRateLimit = &RateLimiterConfig{MaxAttempts: 100, Window: time.Minute}
		}),
		rigPlugins(
			NewCorePlugin(),
			NewTokensPlugin(tokens),
			NewMagicLinkPlugin(MagicLinkConfig{EmailSender: rig.links, BaseURL: "http://localhost"}),
			NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "http://localhost", EmailSender: rig.resets}),
			NewEmailVerificationPlugin(EmailVerificationConfig{BaseURL: "http://localhost", EmailSender: rig.verifies}),
			NewOAuth2Plugin(OAuth2Config{
				Providers:   map[string]OAuth2Provider{"corp": rig.corp, "google": rig.google},
				StateSecret: "claim-state-secret-0123456789",
			}),
		),
	)
	rig.mgr, rig.r = base.mgr, base.router
	return rig
}

func (c *claimRig) do(method, path, body, ctype, cookie string) *httptest.ResponseRecorder {
	opts := []reqOption{withReqHeader("Sec-Fetch-Site", "same-origin")}
	if ctype != "" {
		opts = append(opts, withContentType(ctype))
	}
	if cookie != "" {
		opts = append(opts, withCookie(&http.Cookie{Name: "session_id", Value: cookie}))
	}
	return serveReq(c.r, method, path, strings.NewReader(body), opts...)
}

func (c *claimRig) json(path string, body any, cookie string) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	return c.do(http.MethodPost, path, string(b), "application/json", cookie)
}

func sessionCookie(w *httptest.ResponseRecorder) string {
	if ck := findCookie(w, "session_id"); ck != nil {
		return ck.Value
	}
	return ""
}

func (c *claimRig) login(email, pw string) string {
	w := c.json("/auth/login", map[string]string{"email": email, "password": pw}, "")
	if w.Code != http.StatusOK {
		return ""
	}
	return sessionCookie(w)
}

func (c *claimRig) magicLink(email string) string {
	c.t.Helper()
	wantCode(c.t, c.json("/auth/magic-link/send", map[string]string{"email": email}, ""), http.StatusOK)
	w := c.do(http.MethodPost, "/auth/magic-link/verify", url.Values{"token": {c.links.last(c.t)}}.Encode(), formURLEncoded, "")
	wantCode(c.t, w, http.StatusFound)
	return c.sessionUser(sessionCookie(w))
}

func (c *claimRig) sessionUser(token string) string {
	c.t.Helper()
	if token == "" {
		c.t.Fatal("no session cookie")
	}
	sess, err := c.mgr.SessionStore().Get(context.Background(), token)
	if err != nil {
		c.t.Fatalf("session get: %v", err)
	}
	return sess.UserID
}

func (c *claimRig) oauth(provider string) (string, int) {
	c.t.Helper()
	w1 := serveReq(c.r, http.MethodGet, "/auth/oauth/"+provider, nil)
	wantCode(c.t, w1, http.StatusFound)
	loc := w1.Header().Get("Location")
	state := loc[strings.LastIndex(loc, "state=")+len("state="):]
	w2 := serveReq(c.r, http.MethodGet, "/auth/oauth/"+provider+"/callback?state="+url.QueryEscape(state)+"&code=c", nil,
		withReqHeader("Sec-Fetch-Site", "same-origin"), withCookie(findCookie(w1, oauthStateCookie)))
	if w2.Code != http.StatusFound {
		return "", w2.Code
	}
	return c.sessionUser(sessionCookie(w2)), w2.Code
}

func (c *claimRig) verified(uid string) bool {
	c.t.Helper()
	v, err := c.store.IsEmailVerified(context.Background(), uid)
	if err != nil {
		c.t.Fatalf("IsEmailVerified: %v", err)
	}
	return v
}

func (c *claimRig) linked(uid, provider string) bool {
	c.t.Helper()
	accts, err := c.store.ListAccounts(context.Background(), uid)
	if err != nil {
		c.t.Fatalf("ListAccounts: %v", err)
	}
	for _, a := range accts {
		if a.Provider == provider {
			return true
		}
	}
	return false
}

// ─── Email length cap, binding, canonicalization, Unicode & storage safety ──

func TestEmailLengthCap_EmailEndpoints(t *testing.T) {
	over := strings.Repeat("a", maxEmailLen+1)
	mailer := &recordingMailer{}
	r := newAuthRig(t, rigProd(), rigPlugins(NewMagicLinkPlugin(MagicLinkConfig{
		BaseURL: "http://localhost:8080", OnSuccessURL: "/dashboard", TokenTTL: 15 * time.Minute, EmailSender: mailer,
	})))
	wantCode(t, r.postJSON("/auth/magic-link/send", map[string]string{"email": over}), http.StatusBadRequest)
	if mailer.last().To == over {
		t.Errorf("SECURITY: [email-bound] oversized email handed to sender")
	}
	atLimit := strings.Repeat("b", maxEmailLen-len("@x.io")) + "@x.io"
	wantCode(t, r.postJSON("/auth/magic-link/send", map[string]string{"email": atLimit}), http.StatusOK)

	r2 := newAuthRig(t, rigUserStore(newUserStoreWithPassword()), rigCore(),
		rigPlugins(NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "http://localhost", TokenTTL: time.Hour, EmailSender: &stubEmailSender{}})))
	wantCode(t, r2.postJSON("/auth/forgot-password", map[string]string{"email": over}), http.StatusBadRequest)
}

func TestVerifyLinkBindsTheMailedAddress(t *testing.T) {
	for _, tc := range []struct {
		name, to string
		strip    bool
		verified bool
	}{
		{"address unchanged", "alice@example.com", false, true},
		{"same address, another spelling", "Alice@Example.com", false, true},
		{"address changed to one never proven", "new@example.com", false, false},
		{"address changed, link's tag stripped", "new@example.com", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newUserStoreWithPassword()
			mails := &stubEmailSender{}
			r := newAuthRig(t, rigProd(), rigUserStore(store), rigCore(),
				rigPlugins(NewEmailVerificationPlugin(EmailVerificationConfig{BaseURL: "http://localhost", EmailSender: mails})))
			u := r.seedUser("alice@example.com", "password123")
			cookie := r.loginCookie("alice@example.com", "password123")
			wantCode(t, r.do(http.MethodPost, "/auth/send-verification", nil, withCookie(cookie), withReqHeader("Sec-Fetch-Site", "same-origin")), http.StatusOK)
			_, body := mails.snapshot()
			link := extractTokenFromBody(body)
			if tc.strip {
				link, _, _ = strings.Cut(link, ".")
			}
			e := store.users["alice@example.com"]
			delete(store.users, "alice@example.com")
			e.user.(*BasicUser).Email = tc.to
			store.users[tc.to] = e
			w := r.get("/auth/verify-email?token="+url.QueryEscape(link), withCookie(cookie), withReqHeader("Sec-Fetch-Site", "same-origin"))
			if got := store.verifiedIDs[u.GetID()]; got != tc.verified {
				t.Fatalf("SECURITY: moved to %s: status=%d verified=%v, want %v", tc.to, w.Code, got, tc.verified)
			}
		})
	}
}

func TestCanonicalEmail(t *testing.T) {
	for in, want := range map[string]string{
		"Owner@Example.COM": "owner@example.com", "  bob@example.com  ": "bob@example.com",
		"MiXeD@CaSe.Io": "mixed@case.io", "already@lower.dev": "already@lower.dev",
		"": "", "\tTabbed@Example.com": "tabbed@example.com",
	} {
		if got, err := CanonicalEmail(in); err != nil || got != want {
			t.Errorf("CanonicalEmail(%q) = (%q, %v), want (%q, nil)", in, got, err, want)
		}
	}
}

func TestLoginEmailCaseInsensitive(t *testing.T) {
	r := newAuthRig(t, rigCore())
	r.seedUser("owner@example.com", "supersecret1")
	wantCode(t, r.postJSON("/auth/login", map[string]string{"email": "  Owner@Example.COM ", "password": "supersecret1"}), http.StatusOK)
}

func TestRegisterStoresCanonicalEmail(t *testing.T) {
	r := newAuthRig(t, rigCore())
	wantCode(t, r.postJSON("/auth/register", map[string]string{"email": "Bob@Example.COM", "password": "supersecret1"}), http.StatusAccepted)
	if _, ok := r.users.users["bob@example.com"]; !ok {
		t.Fatalf("store missing canonical bob@example.com")
	}
	wantCode(t, r.postJSON("/auth/login", map[string]string{"email": "bob@example.com", "password": "supersecret1"}), http.StatusOK)
}

func TestCanonicalEmailRefusesNonAddress(t *testing.T) {
	for _, in := range []string{"notanemail", "@example.com", "bob@", "a@b@c.com", "bo b@example.com",
		"bob@exa mple.com", "  @  ", "bo\x01b@example.com", "bob@example.com\x1b", "bob@exam\x7fple.com"} {
		if got, err := CanonicalEmail(in); err == nil {
			t.Errorf("CanonicalEmail(%q) = %q, want refusal", in, got)
		}
	}
	for _, in := range []string{"bob@example.com", "b+tag@x.io", "user@localhost"} {
		if _, err := CanonicalEmail(in); err != nil {
			t.Errorf("CanonicalEmail(%q): %v", in, err)
		}
	}
	if got, err := canonicalizeEmailWith(func(e string) (string, error) { return e, nil }, "operator"); err != nil || got != "operator" {
		t.Errorf("override bare name = (%q, %v)", got, err)
	}
}

func TestRegisterRefusesNonAddress(t *testing.T) {
	r := newAuthRig(t, rigCore())
	wantCode(t, r.postJSON("/auth/register", map[string]string{"email": "notanemail", "password": "supersecret1"}), http.StatusBadRequest)
	if len(r.users.users) != 0 {
		t.Fatal("SECURITY: non-address became an account")
	}
}

func TestOAuthRefusesNonAddressEmail(t *testing.T) {
	p := &hookOAuthProvider{
		name:  "mock",
		token: &OAuth2Token{AccessToken: "test-access-token", Expiry: time.Now().Add(time.Hour)}, // not-a-secret: mock provider fixture
		info:  &OAuth2UserInfo{ID: "ext-789", Email: "alice", Provider: "mock"},
	}
	r := newAuthRig(t, rigProd(), rigPlugins(NewOAuth2Plugin(OAuth2Config{
		Providers: map[string]OAuth2Provider{"mock": p}, StateSecret: "test-secret-key-state",
	})))
	w1 := r.get("/auth/oauth/mock")
	loc, _ := url.Parse(w1.Header().Get("Location"))
	cbW := r.get("/auth/oauth/mock/callback?code=test-code&state="+url.QueryEscape(loc.Query().Get("state")),
		withCookies(w1.Result().Cookies()...), withReqHeader("Sec-Fetch-Site", "same-origin"))
	wantErrReason(t, cbW, http.StatusBadRequest, "invalid_email")
	if len(r.users.users) != 0 {
		t.Fatal("SECURITY: non-address OAuth email created an account")
	}
}

func TestInitRefusesNonIdempotentCanonicalizer(t *testing.T) {
	boot := func(fold func(string) (string, error)) error {
		return New(AuthConfig{JWTSecret: "x", DevMode: true, UserStore: newMemoryUserStore(), CanonicalizeEmail: fold}).Init(nil)
	}
	if err := boot(func(s string) (string, error) { return "c-" + strings.ToLower(s), nil }); err == nil || !strings.Contains(err.Error(), "not idempotent") {
		t.Fatalf("prefixing canonicalizer booted: %v", err)
	}
	oneDot := func(s string) (string, error) {
		c, err := CanonicalEmail(s)
		l, d, _ := strings.Cut(c, "@")
		return strings.Replace(l, ".", "", 1) + "@" + d, err
	}
	if err := boot(oneDot); err == nil {
		t.Fatal("one-dot canonicalizer booted")
	}
	allDots := func(s string) (string, error) {
		c, err := CanonicalEmail(s)
		l, d, _ := strings.Cut(c, "@")
		return strings.ReplaceAll(l, ".", "") + "@" + d, err
	}
	if err := boot(allDots); err != nil {
		t.Fatalf("idempotent canonicalizer refused: %v", err)
	}
	gmailOnly := func(s string) (string, error) {
		if !strings.HasSuffix(strings.ToLower(s), "@gmail.com") {
			return "", ErrEmailNotComposed
		}
		return CanonicalEmail(s)
	}
	if err := boot(gmailOnly); err != nil {
		t.Fatalf("gmailOnly refused: %v", err)
	}
}

func TestNonIdempotentCanonicalizerRefusedAtRuntime(t *testing.T) {
	corpOneDot := func(s string) (string, error) {
		c, err := CanonicalEmail(s)
		if err != nil || !strings.HasSuffix(c, "@corp.example") {
			return "", ErrEmailNotComposed
		}
		l, d, _ := strings.Cut(c, "@")
		return strings.Replace(l, ".", "", 1) + "@" + d, nil
	}
	r := newAuthRig(t, rigConfig(func(c *AuthConfig) { c.CanonicalizeEmail = corpOneDot }))
	if _, err := r.mgr.canonicalizeEmail("f.i.r.s.t@corp.example"); err == nil {
		t.Fatal("non-idempotent address accepted")
	}
	if got, err := r.mgr.canonicalizeEmail("first@corp.example"); err != nil || got != "first@corp.example" {
		t.Fatalf("stable address = (%q, %v)", got, err)
	}
}

func TestManagerCanonicalEmailFollowsOverride(t *testing.T) {
	noDots := func(s string) (string, error) {
		c, err := CanonicalEmail(s)
		l, d, _ := strings.Cut(c, "@")
		return strings.ReplaceAll(l, ".", "") + "@" + d, err
	}
	r := newAuthRig(t, rigAudit(), rigConfig(func(c *AuthConfig) { c.CanonicalizeEmail = noDots }))
	if got, err := r.mgr.CanonicalEmail("A.Lice@Example.com"); err != nil || got != "alice@example.com" {
		t.Fatalf("CanonicalEmail = (%q, %v)", got, err)
	}
	r.mgr.emitSecurity(context.Background(), SecurityEvent{Kind: "magiclink.requested", Email: "A.Lice@Example.com"})
	if ev, ok := r.audit.find("magiclink.requested"); !ok || ev.Email != "alice@example.com" {
		t.Fatalf("audit sink saw (%+v, %v)", ev, ok)
	}
}

func TestInvisibleTwinEmailsOneAccount(t *testing.T) {
	r := newAuthRig(t, rigCore())
	wantCode(t, r.postJSON("/auth/register", map[string]string{"email": "owner@example.com", "password": "supersecret1"}), http.StatusAccepted)
	for _, twin := range []string{
		"ow\u200Bner@example.com", "owner@example.com\uFEFF",
		"ow\u202Ener@example.com", "ow\u2066ner\u2069@example.com",
	} {
		r.postJSON("/auth/register", map[string]string{"email": twin, "password": "supersecret1"})
	}
	if len(r.users.users) != 1 {
		t.Fatalf("SECURITY: [email-invisible] produced %d accounts, want 1", len(r.users.users))
	}
}

func TestEmailRefusesUnstorableText(t *testing.T) {
	overrides := []func(string) (string, error){nil, func(string) (string, error) { return "safe@example.com", nil }}
	for _, invalid := range []string{"bad\x00@example.com", "bad\xff@example.com", "bad\xe2\x82@example.com", "bad\xff\u200b@example.com"} {
		for _, ov := range overrides {
			mgr := New(AuthConfig{CanonicalizeEmail: ov})
			checkUnstorableEmail(t, invalid, func(raw string) (string, error) { return canonicalizeEmailWith(ov, raw) })
			checkUnstorableEmail(t, invalid, mgr.canonicalizeEmail)
		}
		if _, err := New(AuthConfig{CanonicalizeEmail: func(string) (string, error) { return invalid, nil }}).canonicalizeEmail("safe@example.com"); err == nil {
			t.Errorf("override emitted unstorable %q", invalid)
		}
	}
}

func checkUnstorableEmail(t *testing.T, invalid string, fn func(string) (string, error)) {
	t.Helper()
	if _, err := fn(invalid); err == nil || err.Error() != reasonInvalidEmail.Format(nil) {
		t.Errorf("canonicalization accepted %q or lost invalid_email: %v", invalid, err)
	}
}

func TestEmailRoutesRefuseBadText(t *testing.T) {
	r := newAuthRig(t, rigCore())
	for _, path := range []string{"/auth/register", "/auth/login"} {
		for _, invalid := range []string{"bad\x00@example.com", "bad\xff\u200b@example.com", "bad\xe2\x82@example.com"} {
			res := r.postForm(path, url.Values{"email": {invalid}, "password": {"supersecret1"}},
				withReqHeader("Accept", "application/json"), withReqHeader("Sec-Fetch-Site", "same-origin"))
			wantErrReason(t, res, http.StatusBadRequest, "invalid_email")
		}
	}
	if len(r.users.users) != 0 {
		t.Error("invalid registration reached user storage")
	}
	magicPlugin := NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "http://localhost:8080", TokenTTL: 15 * time.Minute, EmailSender: &recordingMailer{}})
	resetPlugin := NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "http://localhost", EmailSender: &stubEmailSender{}})
	r2 := newAuthRig(t, rigUserStore(newUserStoreWithPassword()), rigCore(), rigPlugins(magicPlugin, resetPlugin))
	for _, path := range []string{"/auth/magic-link/send", "/auth/forgot-password"} {
		wantErrReason(t, r2.postJSON(path, `{"email":"bad\u0000@example.com"}`), http.StatusBadRequest, "invalid_email")
	}
	if len(magicPlugin.tokenStore.(*MemoryMagicLinkTokenStore).tokens) != 0 || len(resetPlugin.store.(*MemoryMagicLinkTokenStore).tokens) != 0 {
		t.Error("invalid email minted a token")
	}
}

func foldAcute(e string) (string, error) {
	out := ""
	for _, r := range e {
		if r == 0x0301 && len(out) > 0 && out[len(out)-1] == 'e' {
			out = out[:len(out)-1] + "é"
			continue
		}
		out += string(r)
	}
	return out, nil
}

func TestRegisterFoldsUnicodeTwinEmails(t *testing.T) {
	r := newAuthRig(t, rigCore())
	const nfc, nfd = "jos\u00e9@example.com", "jose\u0301@example.com"
	cNFC, err1 := CanonicalEmail(nfc)
	cNFD, err2 := CanonicalEmail(nfd)
	if err1 != nil || err2 != nil || cNFC != cNFD || cNFC != nfc {
		t.Fatalf("SECURITY: [email-unicode] canonical forms = (%q,%v) vs (%q,%v)", cNFC, err1, cNFD, err2)
	}
	for _, e := range []string{nfc, nfd} {
		wantCode(t, r.postJSON("/auth/register", map[string]string{"email": e, "password": "supersecret1"}), http.StatusAccepted)
	}
	if len(r.users.users) != 1 || r.users.users[nfc] == nil {
		t.Fatalf("SECURITY: [email-unicode] stored keys = %d, want 1 under NFC", len(r.users.users))
	}
	wantCode(t, r.postJSON("/auth/login", map[string]string{"email": nfd, "password": "supersecret1"}), http.StatusOK)
}

func TestCanonicalizeEmailOverride(t *testing.T) {
	r := newAuthRig(t, rigConfig(func(c *AuthConfig) { c.CanonicalizeEmail = foldAcute }), rigCore())
	const nfc, nfd = "jos\u00e9@example.com", "jose\u0301@example.com"
	wantCode(t, r.postJSON("/auth/register", map[string]string{"email": nfc, "password": "supersecret1"}), http.StatusAccepted)
	wantCode(t, r.postJSON("/auth/register", map[string]string{"email": nfd, "password": "supersecret1"}), http.StatusAccepted)
	if len(r.users.users) != 1 || r.users.users[nfc] == nil || r.users.users[nfd] != nil {
		t.Errorf("override: expected 1 folded NFC identity, got %d (nfd present=%v)", len(r.users.users), r.users.users[nfd] != nil)
	}
}

// ─── Email claim semantics, CSRF, webmail hops & verification/reset flows ───

func TestMagicLinkClaimKillsSquatter(t *testing.T) {
	c := newClaimRig(t)
	const email, pw = "victim@example.com", "attacker-chosen-pw-1"
	wantCode(t, c.json("/auth/register", map[string]string{"email": email, "password": pw}, ""), http.StatusAccepted)
	attacker := c.login(email, pw)
	uid := c.sessionUser(attacker)
	if c.verified(uid) {
		t.Fatal("registration marked address verified")
	}
	ctx := context.Background()
	if _, _, err := IssueToken(ctx, c.tokens, TokenSpec{Name: "planted", OwnerKind: "user", OwnerID: uid, Scopes: []string{"a:read"}}); err != nil {
		t.Fatal(err)
	}
	if got := c.magicLink(email); got != uid {
		t.Fatalf("magic link signed into %s, want %s", got, uid)
	}
	if w := c.do(http.MethodGet, "/auth/me", "", "", attacker); w.Code == http.StatusOK {
		t.Fatalf("squatter session survived claim")
	}
	if c.login(email, pw) != "" {
		t.Fatal("squatter password survived claim")
	}
	list, err := c.tokens.List(ctx, "user", uid)
	if err != nil {
		t.Fatal(err)
	}
	for _, tk := range list {
		if tk.RevokedAt == nil {
			t.Fatal("squatter API token survived claim")
		}
	}
	if !c.verified(uid) {
		t.Fatal("claim did not mark account verified")
	}
}

func TestMagicLinkVerifiedSkipsClaim(t *testing.T) {
	c := newClaimRig(t)
	const email, pw = "owner@example.com", "owner-password-1"
	wantCode(t, c.json("/auth/register", map[string]string{"email": email, "password": pw}, ""), http.StatusAccepted)
	sess := c.login(email, pw)
	if err := c.store.MarkEmailVerified(context.Background(), c.sessionUser(sess)); err != nil {
		t.Fatal(err)
	}
	c.magicLink(email)
	wantCode(t, c.do(http.MethodGet, "/auth/me", "", "", sess), http.StatusOK)
	if c.login(email, pw) == "" {
		t.Fatal("verified owner's password cleared")
	}
}

func TestNewMagicLinkUserIsVerified(t *testing.T) {
	c := newClaimRig(t)
	if !c.verified(c.magicLink("fresh@example.com")) {
		t.Fatal("magic-link auto-create left account unverified")
	}
}

func TestOAuthUnverifiedPrecreateNoMerge(t *testing.T) {
	c := newClaimRig(t)
	uid1, code := c.oauth("corp")
	if code != http.StatusFound || c.verified(uid1) {
		t.Fatalf("corp: code=%d verified=%v", code, c.verified(uid1))
	}
	uid2, code := c.oauth("google")
	if uid2 == uid1 || code != http.StatusConflict || c.linked(uid1, "google") {
		t.Fatalf("google: uid=%q code=%d linked=%v", uid2, code, c.linked(uid1, "google"))
	}
}

func TestClaimDropsSquatterOAuthLink(t *testing.T) {
	c := newClaimRig(t)
	uid1, _ := c.oauth("corp")
	if got := c.magicLink("victim@example.com"); got != uid1 {
		t.Fatalf("magic link signed into %s, want %s", got, uid1)
	}
	if c.linked(uid1, "corp") {
		t.Fatal("squatter corp link survived claim")
	}
	if got, _ := c.oauth("corp"); got == uid1 {
		t.Fatal("squatter IdP identity still signs into claimed account")
	}
	if got, code := c.oauth("google"); got != uid1 {
		t.Fatalf("owner verified login after claim: user=%q code=%d, want %s", got, code, uid1)
	}
}

func TestResetClaimsUnverifiedAccount(t *testing.T) {
	c := newClaimRig(t)
	uid1, _ := c.oauth("corp")
	wantCode(t, c.json("/auth/forgot-password", map[string]string{"email": "victim@example.com"}, ""), http.StatusOK)
	_, body := c.resets.snapshot()
	wantCode(t, c.json("/auth/reset-password", map[string]string{"token": extractTokenFromBody(body), "password": "owner-new-pw-1"}, ""), http.StatusOK)
	if c.linked(uid1, "corp") || !c.verified(uid1) {
		t.Fatalf("post-reset: linked=%v verified=%v", c.linked(uid1, "corp"), c.verified(uid1))
	}
}

func TestVerifyEmailNeedsOwnSession(t *testing.T) {
	c := newClaimRig(t)
	const email, pw = "victim@example.com", "attacker-chosen-pw-1"
	c.json("/auth/register", map[string]string{"email": email, "password": pw}, "")
	attacker := c.login(email, pw)
	uid := c.sessionUser(attacker)
	c.json("/auth/register", map[string]string{"email": "other@example.com", "password": "bystander-pw-1"}, "")
	other := c.login("other@example.com", "bystander-pw-1")

	wantCode(t, c.json("/auth/send-verification", map[string]string{}, attacker), http.StatusOK)
	_, body := c.verifies.snapshot()
	path := "/auth/verify-email?token=" + url.QueryEscape(extractTokenFromBody(body))

	wantCode(t, c.do(http.MethodGet, path, "", "", other), http.StatusForbidden)
	wantCode(t, c.do(http.MethodGet, path, "", "", ""), http.StatusUnauthorized)
	if c.verified(uid) {
		t.Fatal("click without registrant's session verified account")
	}
	wantCode(t, c.do(http.MethodGet, path, "", "", attacker), http.StatusOK)
	if !c.verified(uid) {
		t.Fatal("own-session open did not verify")
	}
}

func TestVerifiedLoginMarksAccount(t *testing.T) {
	c := newClaimRig(t)
	ctx := context.Background()
	u, err := c.store.CreateUserNoPassword(ctx, "victim@example.com", []string{"user"})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.store.LinkOAuth(ctx, u.GetID(), "corp", "attacker-sub"); err != nil {
		t.Fatal(err)
	}
	if err := c.store.LinkOAuth(ctx, u.GetID(), "google", "victim-sub"); err != nil {
		t.Fatal(err)
	}
	if got, _ := c.oauth("corp"); got != u.GetID() || c.verified(u.GetID()) {
		t.Fatalf("corp login: got=%q verified=%v", got, c.verified(u.GetID()))
	}
	c.google.userResp = &OAuth2UserInfo{ID: "victim-sub", Email: "other@example.com", EmailVerified: true}
	c.oauth("google")
	if c.verified(u.GetID()) {
		t.Fatal("verified assertion for another address marked account")
	}
	c.google.userResp = &OAuth2UserInfo{ID: "victim-sub", Email: "victim@example.com", EmailVerified: true}
	c.oauth("google")
	if !c.verified(u.GetID()) {
		t.Fatal("verified login for account's address did not mark it")
	}
}

func TestLegacyUsersStayUnverified(t *testing.T) {
	ctx := context.Background()
	db := sqltest.OpenMemory(t)
	for _, stmt := range []string{
		`CREATE TABLE legacy_users (id TEXT PRIMARY KEY, email TEXT UNIQUE NOT NULL, password_hash TEXT NOT NULL DEFAULT '', roles TEXT NOT NULL DEFAULT '[]', password_set INTEGER NOT NULL DEFAULT 0)`,
		`INSERT INTO legacy_users (id, email, password_hash, roles, password_set) VALUES ('u1', 'old@example.com', 'x', '[]', 1)`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	store := NewEntityUserStore(db, "legacy_users")
	for range 2 {
		if err := store.EnsureSchema(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if v, err := store.IsEmailVerified(ctx, "u1"); err != nil || v {
		t.Fatalf("legacy row: verified=%v err=%v", v, err)
	}
	if err := store.MarkEmailVerified(ctx, "u1"); err != nil {
		t.Fatal(err)
	}
	if v, _ := store.IsEmailVerified(ctx, "u1"); !v {
		t.Fatal("MarkEmailVerified did not stick")
	}
	if err := store.MarkEmailVerified(ctx, "nope"); err == nil {
		t.Fatal("MarkEmailVerified on missing user returned nil")
	}
}

func TestLegacyPGUsersStayUnverified(t *testing.T) {
	db := openPGForBattery(t)
	ctx := context.Background()
	store := NewEntityUserStore(db, "users")
	u, err := store.CreateUser(ctx, "old@pg.test", "x", []string{"user"})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := store.EnsureSchema(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if v, err := store.IsEmailVerified(ctx, u.GetID()); err != nil || v {
		t.Fatalf("legacy PG row: verified=%v err=%v", v, err)
	}
	if err := store.MarkEmailVerified(ctx, u.GetID()); err != nil {
		t.Fatal(err)
	}
	if v, _ := store.IsEmailVerified(ctx, u.GetID()); !v {
		t.Fatal("MarkEmailVerified did not stick")
	}
	if err := store.ClearPassword(ctx, u.GetID()); err != nil {
		t.Fatal(err)
	}
	if has, _ := store.HasPassword(ctx, u.GetID()); has {
		t.Fatal("ClearPassword left password_set true")
	}
}

func TestSendVerificationRejectsCrossSite(t *testing.T) {
	sender := &stubEmailSender{}
	r := newAuthRig(t, rigProd(), rigUserStore(newUserStoreWithPassword()), rigCore(),
		rigPlugins(NewEmailVerificationPlugin(EmailVerificationConfig{BaseURL: "http://localhost", EmailSender: sender})))
	r.seedUser("alice@example.com", "password123")
	cookie := r.loginCookie("alice@example.com", "password123")

	wantCode(t, r.do(http.MethodPost, "/auth/send-verification", nil,
		withCookie(cookie), withReqHeader("Sec-Fetch-Mode", "navigate"),
		withOrigin("http://example.com"), withReqHeader("Sec-Fetch-Site", "same-origin")), http.StatusOK)
	_, sent1 := sender.snapshot()
	if sent1 == "" {
		t.Fatal("same-origin send dispatched no email")
	}
	rr := r.do(http.MethodPost, "/auth/send-verification", nil,
		withCookie(cookie), withReqHeader("Sec-Fetch-Mode", "navigate"),
		withOrigin("https://evil.example"), withReqHeader("Sec-Fetch-Site", "cross-site"))
	_, sent2 := sender.snapshot()
	if rr.Code < 400 || rr.Code >= 500 || sent2 != sent1 {
		t.Errorf("SECURITY: [emailverify-csrf] cross-site send-verification status=%d mailed=%v", rr.Code, sent2 != sent1)
	}
}

func sendClaimVerifyPath(t *testing.T, email, pw string) (*claimRig, string, string, string) {
	t.Helper()
	c := newClaimRig(t)
	c.json("/auth/register", map[string]string{"email": email, "password": pw}, "")
	sess := c.login(email, pw)
	uid := c.sessionUser(sess)
	wantCode(t, c.json("/auth/send-verification", map[string]string{}, sess), http.StatusOK)
	_, body := c.verifies.snapshot()
	return c, sess, uid, "/auth/verify-email?token=" + url.QueryEscape(extractTokenFromBody(body))
}

func TestVerifyLinkFromWebmailHops(t *testing.T) {
	c, sess, uid, path := sendClaimVerifyPath(t, "owner@example.com", "owner-chosen-pw-1")
	w := serveReq(c.r, http.MethodGet, path, nil, withReqHeader("Sec-Fetch-Site", "cross-site"))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `url=`+strings.ReplaceAll(path, "&", "&amp;")) {
		t.Fatalf("webmail click = %d %s", w.Code, w.Body.String())
	}
	wantNoStore(t, w)
	if c.verified(uid) {
		t.Fatal("SECURITY: sessionless hop marked account verified")
	}
	wantCode(t, serveReq(c.r, http.MethodGet, path, nil, withReqHeader("Sec-Fetch-Site", "same-origin")), http.StatusUnauthorized)
	w2 := serveReq(c.r, http.MethodGet, path, nil, withReqHeader("Sec-Fetch-Site", "same-origin"), withCookie(&http.Cookie{Name: "session_id", Value: sess}))
	if w2.Code != http.StatusOK || !c.verified(uid) {
		t.Fatalf("hop follow-up with session = %d verified=%v", w2.Code, c.verified(uid))
	}
}

func TestVerifyLinkWithoutFetchMetaHops(t *testing.T) {
	c, sess, uid, path := sendClaimVerifyPath(t, "nofm@example.com", "owner-chosen-pw-1")
	reload := path + "&" + handler.SameSiteHopParam + "=1"
	w := serveReq(c.r, http.MethodGet, path, nil)
	if w.Code != http.StatusOK || w.Header().Get("Refresh") != "0;url="+reload {
		t.Fatalf("no-Fetch-Meta click = %d Refresh=%q, want 0;url=%s", w.Code, w.Header().Get("Refresh"), reload)
	}
	if c.verified(uid) {
		t.Fatal("SECURITY: sessionless hop marked account verified")
	}
	wantCode(t, serveReq(c.r, http.MethodGet, reload, nil), http.StatusUnauthorized)
	w2 := serveReq(c.r, http.MethodGet, reload, nil, withCookie(&http.Cookie{Name: "session_id", Value: sess}))
	if w2.Code != http.StatusOK || !c.verified(uid) {
		t.Fatalf("reload with session = %d verified=%v", w2.Code, c.verified(uid))
	}
}

func TestEmailVerification_Flow(t *testing.T) {
	testEmailVerificationFlow(t, nil)
}

func TestEmailVerificationDottedStoreToken(t *testing.T) {
	mkDotted := func() *hookTokenStore {
		s := newHookTokenStore()
		s.onCreate = func(_ context.Context, payload string, ttl time.Duration) (string, error) {
			const token = "region.v1.fixture" // not-a-secret: fixed dotted fixture token
			s.mu.Lock()
			s.tokens[token] = &magicLinkEntry{email: payload, expiresAt: time.Now().Add(ttl)}
			s.mu.Unlock()
			return token, nil
		}
		return s
	}
	t.Run("with peek", func(t *testing.T) { testEmailVerificationFlow(t, mkDotted()) })
	t.Run("without peek", func(t *testing.T) { testEmailVerificationFlow(t, struct{ MagicLinkTokenStore }{mkDotted()}) })
}

func testEmailVerificationFlow(t *testing.T, tokens MagicLinkTokenStore) {
	t.Helper()
	store := newUserStoreWithPassword()
	sender := &stubEmailSender{}
	r := newAuthRig(t, rigUserStore(store), rigCore(), rigPlugins(NewEmailVerificationPlugin(EmailVerificationConfig{
		BaseURL: "http://localhost", TokenStore: tokens, TokenTTL: time.Hour, EmailSender: sender,
	})))
	u := r.seedUser("u@example.com", "pwlong123")
	cookie := r.loginCookie("u@example.com", "pwlong123")
	wantCode(t, r.do(http.MethodPost, "/auth/send-verification", nil, withCookie(cookie)), http.StatusOK)
	to, emailBody := sender.snapshot()
	tok := extractTokenFromBody(emailBody)
	if to != "u@example.com" || tok == "" {
		t.Fatalf("mail = (%q, %q)", to, emailBody)
	}
	wantCode(t, r.get("/auth/verify-email?token="+tok, withCookie(cookie)), http.StatusOK)
	if !store.verifiedIDs[u.GetID()] {
		t.Fatal("user not marked verified after token consume")
	}
}

func TestPasswordReset_Flow(t *testing.T) {
	store := newUserStoreWithPassword()
	sender := &stubEmailSender{}
	r := newAuthRig(t, rigUserStore(store), rigCore(), rigPlugins(NewPasswordResetPlugin(PasswordResetConfig{
		BaseURL: "http://localhost", TokenTTL: time.Hour, EmailSender: sender,
	})))
	u := r.seedUser("r@example.com", "oldpw")
	wantCode(t, r.postJSON("/auth/forgot-password", map[string]string{"email": "r@example.com"}), http.StatusOK)
	to, emailBody := sender.snapshot()
	tok := extractTokenFromBody(emailBody)
	if to != "r@example.com" || tok == "" {
		t.Fatalf("reset mail = (%q, %q)", to, emailBody)
	}
	resetW := r.postJSON("/auth/reset-password", map[string]string{"token": tok, "password": "newpw123"})
	wantCode(t, resetW, http.StatusOK)
	for _, h := range []string{"Cache-Control", "Pragma", "Expires"} {
		if got := resetW.Header().Get(h); got != "" {
			t.Errorf("reset %s = %q, want empty", h, got)
		}
	}
	if resetW.Body.String() != "{\"updated\":true}\n" {
		t.Errorf("reset body = %q", resetW.Body.String())
	}
	if !CheckPassword("newpw123", store.byID[u.GetID()].hash) || CheckPassword("oldpw", store.byID[u.GetID()].hash) {
		t.Fatal("password not updated properly")
	}
}

func TestPasswordReset_ForgotDoesNotEnumerate(t *testing.T) {
	sender := &stubEmailSender{}
	r := newAuthRig(t, rigUserStore(newUserStoreWithPassword()), rigCore(), rigPlugins(NewPasswordResetPlugin(PasswordResetConfig{
		BaseURL: "http://localhost", TokenTTL: time.Hour, EmailSender: sender,
	})))
	wantCode(t, r.postJSON("/auth/forgot-password", map[string]string{"email": "nobody@example.com"}), http.StatusOK)
	if to, _ := sender.snapshot(); to != "" {
		t.Fatalf("sent email to unknown address: %q", to)
	}
}

// ─── Address change, transactional canonical writes & claim purge failures ──

type addressRig struct {
	*authRig
	db     *sql.DB
	store  *EntityUserStore
	links  *MagicLinkPlugin
	reset  *PasswordResetPlugin
	mailCh chan sentMail
}

func newAddressRig(t *testing.T, canonicalize func(string) (string, error)) *addressRig {
	t.Helper()
	db := sqltest.OpenMemory(t)
	store := NewEntityUserStore(db, "accounts")
	if err := store.EnsureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	ch := make(chan sentMail, 8)
	mailer := &recordingMailer{onSend: func(_ context.Context, to, body string) error {
		ch <- sentMail{To: to, Body: body}
		return nil
	}}
	links := NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "https://app.test", EmailSender: mailer})
	reset := NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "https://app.test", EmailSender: mailer})
	base := newAuthRig(t, rigProd(),
		rigConfig(func(c *AuthConfig) {
			c.SessionCookie = "session_id"
			c.UserStore = store
			c.CanonicalizeEmail = canonicalize
		}),
		rigPlugins(NewCorePlugin(), links, reset),
	)
	return &addressRig{authRig: base, db: db, store: store, links: links, reset: reset, mailCh: ch}
}

func (f *addressRig) tx(t *testing.T, fn func(*sql.Tx) error) error {
	t.Helper()
	tx, err := f.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func (f *addressRig) resetToken(t *testing.T, address string) string {
	t.Helper()
	wantCode(t, f.postJSON("/auth/forgot-password", map[string]string{"email": address}, withReqHeader("Sec-Fetch-Site", "same-origin")), http.StatusOK)
	select {
	case m := <-f.mailCh:
		u, err := url.Parse(m.Body)
		if err != nil {
			t.Fatal(err)
		}
		return u.Query().Get("token")
	case <-time.After(5 * time.Second):
		t.Fatal("no reset mail arrived")
		return ""
	}
}

func TestAnAddressChangeEndsTheOldMailboxesResetLink(t *testing.T) {
	f, ctx := newAddressRig(t, nil), context.Background()
	u, err := f.store.CreateUserNoPassword(ctx, "old@client.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	other, err := f.store.CreateUserNoPassword(ctx, "other@client.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	oldTok, otherTok := f.resetToken(t, "old@client.test"), f.resetToken(t, other.GetEmail())
	if err := f.tx(t, func(tx *sql.Tx) error { return f.store.ChangeEmailTx(ctx, tx, u.GetID(), "new@client.test") }); err != nil {
		t.Fatal(err)
	}
	if err := f.mgr.WithdrawMailedSignIns(ctx, u.GetID(), "old@client.test"); err != nil {
		t.Fatal(err)
	}
	same := withReqHeader("Sec-Fetch-Site", "same-origin")
	wantCode(t, f.postJSON("/auth/reset-password", map[string]string{"token": oldTok, "password": "correct horse battery"}, same), http.StatusUnauthorized)
	if w := f.postJSON("/auth/login", map[string]string{"email": "new@client.test", "password": "correct horse battery"}, same); w.Code == http.StatusOK {
		t.Error("old mailbox set password of account")
	}
	for _, tok := range []string{otherTok, f.resetToken(t, "new@client.test")} {
		wantCode(t, f.postJSON("/auth/reset-password", map[string]string{"token": tok, "password": "correct horse battery"}, same), http.StatusOK)
	}
	if err := f.mgr.WithdrawMailedSignIns(ctx, "", "old@client.test"); err == nil {
		t.Error("empty user id accepted")
	}
	f.reset.store = struct{ MagicLinkTokenStore }{NewMemoryMagicLinkTokenStore()}
	if err := f.mgr.WithdrawMailedSignIns(ctx, u.GetID(), "old@client.test"); err == nil {
		t.Error("unpurgeable reset store not reported")
	}
}

func TestAResetAskedForDuringAnAddressChangeMailsNothing(t *testing.T) {
	f, ctx := newAddressRig(t, nil), context.Background()
	u, err := f.store.CreateUserNoPassword(ctx, "old@client.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	tokens := newHookTokenStore()
	tokens.onCreate = func(ctx context.Context, payload string, ttl time.Duration) (string, error) {
		if strings.HasPrefix(payload, string(purposeReset)) {
			if err := f.tx(t, func(tx *sql.Tx) error { return f.store.ChangeEmailTx(ctx, tx, u.GetID(), "new@client.test") }); err != nil {
				t.Error(err)
			}
			if err := f.mgr.WithdrawMailedSignIns(ctx, u.GetID(), "old@client.test"); err != nil {
				t.Error(err)
			}
		}
		return tokens.MemoryMagicLinkTokenStore.CreateToken(ctx, payload, ttl)
	}
	f.reset.store = tokens
	wantCode(t, f.postJSON("/auth/forgot-password", map[string]string{"email": "old@client.test"}, withReqHeader("Sec-Fetch-Site", "same-origin")), http.StatusOK)
	select {
	case got := <-f.mailCh:
		t.Fatalf("link went to %q", got.To)
	case <-time.After(100 * time.Millisecond):
	}
	if n, _, err := purgePurposeTokens(ctx, tokens, purposeReset, u.GetID()); err != nil || n != 0 {
		t.Errorf("%d links left, %v", n, err)
	}
}

func (f *addressRig) txCreate(t *testing.T, email string) (u User, err error) {
	t.Helper()
	err = f.tx(t, func(tx *sql.Tx) error {
		u, err = f.store.CreateUserNoPasswordTx(context.Background(), tx, email, nil)
		return err
	})
	return u, err
}

func (f *addressRig) txChange(t *testing.T, id, email string) error {
	t.Helper()
	return f.tx(t, func(tx *sql.Tx) error { return f.store.ChangeEmailTx(context.Background(), tx, id, email) })
}

func (f *addressRig) verifyCanonicalLifecycle(t *testing.T, typed, stored, moved, lands string) {
	t.Helper()
	ctx := context.Background()
	u, err := f.txCreate(t, typed)
	if err != nil || u.GetEmail() != stored {
		t.Fatalf("created (%v, %v), want %q", u, err, stored)
	}
	if _, err := f.links.CreateLink(ctx, typed, MagicLinkOptions{}); err != nil {
		t.Errorf("link for typed: %v", err)
	}
	if _, err := f.txCreate(t, stored); !errors.Is(err, ErrEmailTaken) {
		t.Errorf("duplicate tx create: %v", err)
	}
	if _, err := f.store.CreateUserNoPassword(ctx, typed, nil); !errors.Is(err, ErrEmailTaken) {
		t.Errorf("duplicate non-tx create: %v", err)
	}
	if err := f.txChange(t, u.GetID(), moved); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.store.FindByEmail(ctx, lands); err != nil {
		t.Errorf("not under %q: %v", lands, err)
	}
	if _, err := f.links.CreateLink(ctx, moved, MagicLinkOptions{}); err != nil {
		t.Errorf("link for moved: %v", err)
	}
	for _, empty := range []string{"", "  "} {
		if f.txChange(t, u.GetID(), empty) == nil {
			t.Errorf("change accepted empty %q", empty)
		}
		if _, err := f.txCreate(t, empty); err == nil {
			t.Errorf("create accepted empty %q", empty)
		}
	}
}

func TestTxAccountWritesStoreTheCanonicalAddress(t *testing.T) {
	plus := func(s string) (string, error) {
		s = strings.ToLower(strings.TrimSpace(s))
		if name, rest, ok := strings.Cut(s, "+"); ok {
			_, host, _ := strings.Cut(rest, "@")
			s = name + "@" + host
		}
		return s, nil
	}
	for _, tc := range []struct {
		name, typed, stored, moved, lands string
		rule                              func(string) (string, error)
	}{
		{"default", " Elena@Client.test", "elena@client.test", "Elena.R@Client.test ", "elena.r@client.test", nil},
		{"own rule", "Elena+portal@Client.test", "elena@client.test", "E+new@Client.test", "e@client.test", plus},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newAddressRig(t, tc.rule).verifyCanonicalLifecycle(t, tc.typed, tc.stored, tc.moved, tc.lands)
		})
	}
}

func TestClaimPurgeFailStillRevokes(t *testing.T) {
	f := newPasskeyFixture(t)
	f.enrol(t, "u-alice")
	var minted string
	f.pk.store = &hookPasskeyStore{
		MemoryPasskeyStore: f.pk.store.(*MemoryPasskeyStore),
		onDeleteAll: func(_ context.Context, userID string) (int, error) {
			if sess, _, err := f.mgr.MintSession(context.Background(), userID, time.Hour); err != nil {
				t.Error(err)
			} else {
				minted = sess.Token
			}
			return 0, errors.New("db down")
		},
	}
	delete(f.mgr.UserStore().(*userStoreWithPassword).verifiedIDs, "u-alice")
	if err := f.mgr.claimAccount(context.Background(), "u-alice", "magic_link", "", true); err == nil {
		t.Fatal("claim with failed passkey purge returned nil")
	}
	if minted == "" {
		t.Fatal("fixture never minted session")
	}
	if sess, err := f.mgr.SessionStore().Get(context.Background(), minted); err == nil && sess != nil {
		t.Fatal("session minted during claim survived failed passkey purge")
	}
	if f.mgr.UserStore().(*userStoreWithPassword).verifiedIDs["u-alice"] {
		t.Fatal("failed claim marked account verified")
	}
}

func TestClaimSessionFailStillPurges(t *testing.T) {
	f := newPasskeyFixture(t)
	f.enrol(t, "u-alice")
	s := &hookSessionStore{
		MemorySessionStore: f.mgr.sessionStore.(*MemorySessionStore),
		onDeleteByUser:     func(context.Context, string) (int, error) { return 0, errors.New("connection reset") },
	}
	f.mgr.sessionStore = s
	delete(f.mgr.UserStore().(*userStoreWithPassword).verifiedIDs, "u-alice")
	if err := f.mgr.claimAccount(context.Background(), "u-alice", "magic_link", "", true); err == nil {
		t.Fatal("claim with failed session purge returned nil")
	}
	if pks, err := f.pk.store.ListPasskeys(context.Background(), "u-alice"); err != nil || len(pks) != 0 {
		t.Fatalf("passkeys after failed session purge = %d (err %v), want 0", len(pks), err)
	}
	if f.mgr.UserStore().(*userStoreWithPassword).verifiedIDs["u-alice"] {
		t.Fatal("failed claim marked account verified")
	}
}

type setterOnlyStore struct {
	*userStoreWithPassword
	ClearPassword struct{}
}

func TestClaimViaSetterWritesFreshHash(t *testing.T) {
	store := &setterOnlyStore{userStoreWithPassword: newUserStoreWithPassword()}
	if _, ok := any(store).(PasswordClearer); ok {
		t.Fatal("setterOnlyStore still implements PasswordClearer")
	}
	r := newAuthRig(t, rigProd(), rigUserStore(store))
	ctx := context.Background()
	u, err := store.CreateUser(ctx, "s@example.com", passwordPlaceholderHash, nil)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{passwordPlaceholderHash: true}
	for range 2 {
		if err := r.mgr.claimAccount(ctx, u.GetID(), "magic_link", "", true); err != nil {
			t.Fatal(err)
		}
		_, hash, err := store.FindByEmail(ctx, "s@example.com")
		if err != nil {
			t.Fatal(err)
		}
		if seen[hash] {
			t.Fatalf("claim left already-seen hash: %q", hash)
		}
		seen[hash] = true
	}
}
