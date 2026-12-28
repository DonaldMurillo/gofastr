package auth

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
	"github.com/lib/pq"
	"golang.org/x/crypto/bcrypt"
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
			w := r.get("/auth/verify-email?token="+url.QueryEscape(link), withCookie(cookie), withReqHeader("Sec-Fetch-Site", "same-origin")) // not-a-secret: test fixture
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

type claimCodeSender struct {
	mu    sync.Mutex
	codes []string
}

func (s *claimCodeSender) SendSignInCode(_ context.Context, _, code string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.codes = append(s.codes, code)
	return nil
}

func (s *claimCodeSender) last(t *testing.T) string {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.codes) == 0 {
		t.Fatal("no email sign-in code sent")
	}
	return s.codes[len(s.codes)-1]
}

type claimTwoFARig struct {
	*claimRig
	codes *claimCodeSender
	twofa *TwoFAPlugin
	audit *capturingSink
}

func newClaimTwoFARig(t *testing.T, twofaStore TwoFAStore) *claimTwoFARig {
	t.Helper()
	db := sqltest.OpenMemory(t)
	store := NewEntityUserStore(db, "claim_twofa_users")
	links, resets, codes, sink := &claimLinkSender{}, &stubEmailSender{}, &claimCodeSender{}, &capturingSink{}
	if twofaStore == nil {
		twofaStore = NewMemoryTwoFAStore()
	}
	twofa := NewTwoFAPlugin(TwoFAConfig{
		Store:     twofaStore,
		RateLimit: &RateLimiterConfig{MaxAttempts: 100, Window: time.Minute, BlockDuration: time.Minute},
	})
	mgr := New(AuthConfig{
		JWTSecret:            "claim-twofa-secret-0123456789abcdef-0123456789abcdef",
		SessionCookie:        "session_id",
		SessionTTL:           24 * time.Hour,
		UserStore:            store,
		AllowInMemoryStores:  true,
		AuditSink:            sink,
		MailAddressRateLimit: &RateLimiterConfig{MaxAttempts: 100, Window: time.Minute},
	})
	mgr.Use(NewCorePlugin().WithTwoFactorURL("/login/2fa"))
	mgr.Use(twofa)
	mgr.Use(NewMagicLinkPlugin(MagicLinkConfig{EmailSender: links, BaseURL: "http://localhost", TwoFactorURL: "/login/2fa"}))
	mgr.Use(NewEmailCodePlugin(EmailCodeConfig{EmailSender: codes, TwoFactorURL: "/login/2fa"}))
	mgr.Use(NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "http://localhost", EmailSender: resets}))
	if err := mgr.Init(nil); err != nil {
		t.Fatalf("Init: %v", err)
	}
	r := router.New()
	mgr.RegisterRoutes(r)
	return &claimTwoFARig{
		claimRig: &claimRig{t: t, mgr: mgr, store: store, r: r, links: links, resets: resets},
		codes:    codes,
		twofa:    twofa,
		audit:    sink,
	}
}

func (c *claimTwoFARig) squatWithTwoFA(email, pw string) string {
	c.t.Helper()
	wantCode(c.t, c.json("/auth/register", map[string]string{"email": email, "password": pw}, ""), http.StatusAccepted)
	attacker := c.login(email, pw)
	uid := c.sessionUser(attacker)

	ew := c.json("/auth/2fa/enroll", nil, attacker)
	wantCode(c.t, ew, http.StatusOK)
	secret := decodeJSON[struct{ Secret string }](c.t, ew).Secret
	wantCode(c.t, c.json("/auth/2fa/verify", map[string]string{"code": totpNow(secret)}, attacker), http.StatusOK)
	if on, err := c.twofa.HasTwoFactorEnabled(context.Background(), uid); err != nil || !on {
		c.t.Fatalf("precondition: squatter 2FA not enabled: on=%v err=%v", on, err)
	}
	return uid
}

func (c *claimTwoFARig) claimViaMagicLink(email string) string {
	c.t.Helper()
	wantCode(c.t, c.json("/auth/magic-link/send", map[string]string{"email": email}, ""), http.StatusOK)
	form := url.Values{"token": {c.links.last(c.t)}}
	w := c.do(http.MethodPost, "/auth/magic-link/verify", form.Encode(), "application/x-www-form-urlencoded", "")
	wantCode(c.t, w, http.StatusFound)
	return sessionCookie(w)
}

func (c *claimTwoFARig) claimViaEmailCode(email string) string {
	c.t.Helper()
	sw := c.json("/auth/email-code/send", map[string]string{"email": email}, "")
	wantCode(c.t, sw, http.StatusOK)
	vw := serveJSON(c.r, http.MethodPost, "/auth/email-code/verify", map[string]string{"code": c.codes.last(c.t)},
		withReqHeader("Sec-Fetch-Site", "same-origin"), withCookies(sw.Result().Cookies()...))
	wantCode(c.t, vw, http.StatusOK)
	return sessionCookie(vw)
}

func (c *claimTwoFARig) claimViaPasswordReset(email, newPW string) string {
	c.t.Helper()
	wantCode(c.t, c.json("/auth/forgot-password", map[string]string{"email": email}, ""), http.StatusOK)
	_, mail := c.resets.snapshot()
	tok := extractTokenFromBody(mail)
	wantCode(c.t, c.json("/auth/reset-password", map[string]string{"token": tok, "password": newPW}, ""), http.StatusOK)
	return c.login(email, newPW)
}

func (c *claimTwoFARig) assertTwoFARemovedAudit(uid string) {
	c.t.Helper()
	c.audit.mu.Lock()
	defer c.audit.mu.Unlock()
	for _, ev := range c.audit.events {
		if ev.Kind == "account.claimed" && ev.UserID == uid {
			if ev.Meta["twofa_removed"] != "true" {
				c.t.Errorf("account.claimed Meta[twofa_removed] = %q, want true", ev.Meta["twofa_removed"])
			}
			return
		}
	}
	c.t.Error("missing account.claimed security event")
}

func assertClaimPurgesSquatterTwoFA(t *testing.T, name, email, attackerPW string, claim func(*claimTwoFARig) string) {
	t.Helper()
	c := newClaimTwoFARig(t, nil)
	uid := c.squatWithTwoFA(email, attackerPW)

	victimCookie := claim(c)
	ctx := context.Background()
	if st, err := c.twofa.store.GetTwoFA(ctx, uid); err != nil || st != nil {
		t.Fatalf("SECURITY: squatter 2FA survived %s claim: state=%+v err=%v", name, st, err)
	}
	sess, err := c.mgr.SessionStore().Get(ctx, victimCookie)
	if err != nil || sess == nil || sess.UserID != uid {
		t.Fatalf("victim session lookup: sess=%+v err=%v", sess, err)
	}
	if sess.PendingTwoFactor {
		t.Fatalf("SECURITY: victim session after %s claim has PendingTwoFactor=true (squatter 2FA lockout)", name)
	}
	c.assertTwoFARemovedAudit(uid)
}

func TestClaimAccountPurgesSquatterTwoFA(t *testing.T) {
	const email, attackerPW = "victim@example.com", "attacker-chosen-pw-1"
	flows := []struct {
		name  string
		claim func(c *claimTwoFARig) string
	}{
		{"magic-link", func(c *claimTwoFARig) string { return c.claimViaMagicLink(email) }},
		{"email-code", func(c *claimTwoFARig) string { return c.claimViaEmailCode(email) }},
		{"password-reset", func(c *claimTwoFARig) string { return c.claimViaPasswordReset(email, "victim-fresh-pw-1") }},
	}
	for _, tc := range flows {
		t.Run(tc.name, func(t *testing.T) {
			assertClaimPurgesSquatterTwoFA(t, tc.name, email, attackerPW, tc.claim)
		})
	}
}

type failingDeleteTwoFAStore struct {
	TwoFAStore
	failDelete bool
}

func (s *failingDeleteTwoFAStore) DeleteTwoFA(ctx context.Context, userID string) error {
	if s.failDelete {
		return errors.New("twofa delete failed")
	}
	return s.TwoFAStore.DeleteTwoFA(ctx, userID)
}

func TestClaimAccountFailsClosedWhenTwoFAPurgeFails(t *testing.T) {
	store := &failingDeleteTwoFAStore{TwoFAStore: NewMemoryTwoFAStore()}
	c := newClaimTwoFARig(t, store)
	uid := c.squatWithTwoFA("victim@example.com", "attacker-chosen-pw-1")

	store.failDelete = true
	if err := c.mgr.claimAccount(context.Background(), uid, "magic_link", "", true); err == nil {
		t.Fatal("SECURITY: claimAccount succeeded although DeleteTwoFA failed")
	}
	if c.verified(uid) {
		t.Fatal("SECURITY: MarkEmailVerified ran although DeleteTwoFA failed")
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

var batteryPGLogged atomic.Bool

func resolveBatteryPG() (string, error) {
	dsn, _, err := pgtest.ResolveEnv()
	return dsn, err
}

func pgExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(), query, args...); err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
}

func dropBatteryPGSchema(t *testing.T, admin *sql.DB, schema string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := admin.ExecContext(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
		t.Errorf("drop test schema %s: %v", schema, err)
	}
}

func openPGForBattery(t *testing.T) *sql.DB {
	t.Helper()
	base, source, err := pgtest.ResolveEnv()
	if err != nil {
		t.Skipf("Postgres unavailable: %v", err)
	}
	if !batteryPGLogged.Swap(true) {
		t.Logf("battery/auth Postgres tests using %s", source)
	}
	schema := fmt.Sprintf("battery_auth_%d", time.Now().UnixNano())
	dsn, err := pgtest.DSNWithSearchPath(base, schema)
	if err != nil {
		t.Fatalf("battery/auth: invalid TEST_POSTGRES_DSN: %v", err)
	}
	db, err := sql.Open("postgres", dsn)
	okErr(t, err)
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	okErr(t, pgtest.PingRetry(db, 25, 500*time.Millisecond, 200*time.Millisecond))
	pgExec(t, db, "CREATE SCHEMA "+schema)
	t.Cleanup(func() { dropBatteryPGSchema(t, db, schema) })
	pgExec(t, db, `CREATE TABLE users (id TEXT PRIMARY KEY, email TEXT UNIQUE NOT NULL, password_hash TEXT NOT NULL, roles TEXT DEFAULT '["user"]', password_set BOOLEAN NOT NULL DEFAULT FALSE)`)
	pgExec(t, db, `CREATE TABLE sessions (id TEXT PRIMARY KEY, token TEXT NOT NULL UNIQUE, user_id TEXT NOT NULL, created_at TIMESTAMPTZ NOT NULL, expires_at TIMESTAMPTZ NOT NULL, two_factor_verified BOOLEAN NOT NULL DEFAULT FALSE, pending_two_factor BOOLEAN NOT NULL DEFAULT FALSE)`)
	return db
}

func openPGMultiConn(t *testing.T) *sql.DB {
	t.Helper()
	baseDSN, err := resolveBatteryPG()
	if err != nil {
		t.Skipf("Postgres unavailable: %v", err)
	}
	schema := fmt.Sprintf("battery_auth_mc_%d", time.Now().UnixNano())
	pinnedDSN, err := pgtest.DSNWithSearchPath(baseDSN, schema)
	if err != nil {
		t.Fatalf("battery/auth: invalid TEST_POSTGRES_DSN: %v", err)
	}
	admin, err := sql.Open("postgres", baseDSN)
	okErr(t, err)
	t.Cleanup(func() { _ = admin.Close() })
	okErr(t, pgtest.PingRetry(admin, 25, 500*time.Millisecond, 200*time.Millisecond))
	pgExec(t, admin, "CREATE SCHEMA "+schema)
	t.Cleanup(func() { dropBatteryPGSchema(t, admin, schema) })
	db, err := sql.Open("postgres", pinnedDSN)
	okErr(t, err)
	db.SetMaxOpenConns(8)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func newPGTwoFAStore(t *testing.T, db *sql.DB) *EntityTwoFAStore {
	t.Helper()
	s, err := NewEntityTwoFAStore(db, "auth_twofa", testTwoFAStoreConfig())
	okErr(t, err)
	okErr(t, s.EnsureSchema(context.Background()))
	return s
}

func assertPGColumnType(t *testing.T, db *sql.DB, table, col, want string) {
	t.Helper()
	var typ string
	q := `SELECT data_type FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = $1 AND column_name = $2`
	okErr(t, db.QueryRow(q, table, col).Scan(&typ))
	if typ != want {
		t.Fatalf("legacy %s.%s type = %q, want %s", table, col, typ, want)
	}
}

func slowHash(t *testing.T, code string) string {
	t.Helper()
	h, err := bcrypt.GenerateFromPassword([]byte(code), 10)
	okErr(t, err)
	return string(h)
}

// ─── EntityUserStore & EntitySessionStore on Postgres ───────────────────────

func TestEntityUserStore_Postgres_RoundTrip(t *testing.T) {
	db, ctx := openPGForBattery(t), context.Background()
	store := NewEntityUserStore(db, "users")
	hash, err := HashPassword("secret123")
	okErr(t, err)
	u, err := store.CreateUser(ctx, "alice@pg.test", hash, []string{"admin"})
	if err != nil || u.GetID() == "" {
		t.Fatalf("CreateUser = %v, %v", u, err)
	}
	got, gotHash, err := store.FindByEmail(ctx, "alice@pg.test")
	if err != nil || got.GetID() != u.GetID() || !CheckPassword("secret123", gotHash) {
		t.Fatalf("FindByEmail = %v, err=%v", got, err)
	}
	_, err = store.CreateUser(ctx, "alice@pg.test", hash, []string{"user"})
	wantIs(t, err, ErrEmailTaken)
	_, _, err = store.FindByEmail(ctx, "nobody@pg.test")
	wantIs(t, err, ErrUserNotFound)
}

func checkPGSessionTwoFAState(t *testing.T, store *EntitySessionStore, tok string, wantPending, wantVerified bool) *Session {
	t.Helper()
	s, err := store.Get(context.Background(), tok)
	okErr(t, err)
	if s.PendingTwoFactor != wantPending || s.TwoFactorVerified != wantVerified {
		t.Fatalf("2FA flags = (pending=%v, verified=%v), want (%v, %v)", s.PendingTwoFactor, s.TwoFactorVerified, wantPending, wantVerified)
	}
	return s
}

func TestEntitySessionStore_Postgres_TwoFARoundTrip(t *testing.T) {
	db, ctx := openPGForBattery(t), context.Background()
	store := NewEntitySessionStore(db, "sessions")
	sess, err := store.Create(ctx, "user-pg", time.Hour)
	if err != nil || sess.Token == "" {
		t.Fatalf("Create = %v, %v", sess, err)
	}
	if loaded := checkPGSessionTwoFAState(t, store, sess.Token, false, false); loaded.CreatedAt.IsZero() || loaded.ExpiresAt.IsZero() {
		t.Fatalf("timestamps lost: created=%v expires=%v", loaded.CreatedAt, loaded.ExpiresAt)
	}
	okErr(t, store.MarkPendingTwoFactor(ctx, sess.Token))
	checkPGSessionTwoFAState(t, store, sess.Token, true, false)
	okErr(t, store.MarkTwoFactorVerified(ctx, sess.Token))
	checkPGSessionTwoFAState(t, store, sess.Token, false, true)
	okErr(t, store.Delete(ctx, sess.Token))
	_, err = store.Get(ctx, sess.Token)
	wantIs(t, err, ErrSessionNotFound)
}

func TestEntitySessionStore_Postgres_ExpiryAndCleanup(t *testing.T) {
	db, ctx := openPGForBattery(t), context.Background()
	store := NewEntitySessionStore(db, "sessions")
	store.lastSweep = time.Now()
	tok, err := newSessionToken()
	okErr(t, err)
	sid, err := generateUserID()
	okErr(t, err)
	now := time.Now().UTC()
	pgExec(t, db, store.qTable("INSERT INTO %s (id, token, user_id, created_at, expires_at) VALUES ($1, $2, $3, $4, $5)"),
		sid, tok, "user-expired", now, now.Add(-time.Hour))
	_, err = store.Get(ctx, tok)
	wantIs(t, err, ErrSessionNotFound)
	fresh, err := store.Create(ctx, "user-fresh", time.Hour)
	okErr(t, err)
	if n, err := store.Cleanup(ctx); err != nil || n != 1 {
		t.Fatalf("Cleanup = %d, %v; want 1", n, err)
	}
	_, err = store.Get(ctx, fresh.Token)
	okErr(t, err)
}

func TestUserStorePGFreshSchema(t *testing.T) {
	db, ctx := openPGForBattery(t), context.Background()
	pgExec(t, db, `DROP TABLE users`)
	store := NewEntityUserStore(db, "users")
	okErr(t, store.EnsureSchema(ctx))
	hash, _ := HashPassword("secret123")
	_, err := store.CreateUser(ctx, "fresh@pg.test", hash, []string{"admin"})
	okErr(t, err)
}

func TestUserStorePGLegacyBool(t *testing.T) {
	db, ctx := openPGForBattery(t), context.Background()
	pgExec(t, db, `DROP TABLE users`)
	pgExec(t, db, `CREATE TABLE users (id TEXT PRIMARY KEY, email TEXT UNIQUE NOT NULL, password_hash TEXT NOT NULL, roles TEXT NOT NULL DEFAULT '["user"]', password_set INTEGER NOT NULL DEFAULT 0)`)
	store := NewEntityUserStore(db, "users")
	okErr(t, store.EnsureSchema(ctx))
	assertPGColumnType(t, db, "users", "password_set", "boolean")
	hash, _ := HashPassword("secret123")
	_, err := store.CreateUser(ctx, "legacy@pg.test", hash, []string{"user"})
	okErr(t, err)
}

func TestSessionStorePGLegacyBools(t *testing.T) {
	db, ctx := openPGForBattery(t), context.Background()
	pgExec(t, db, `DROP TABLE sessions`)
	pgExec(t, db, `CREATE TABLE sessions (id TEXT NOT NULL, token TEXT UNIQUE NOT NULL, user_id TEXT NOT NULL, created_at TIMESTAMP NOT NULL, expires_at TIMESTAMP NOT NULL, two_factor_verified INTEGER NOT NULL DEFAULT 0, pending_two_factor INTEGER NOT NULL DEFAULT 0)`)
	store := NewEntitySessionStore(db, "sessions")
	okErr(t, store.EnsureSchema(ctx))
	assertPGColumnType(t, db, "sessions", "pending_two_factor", "boolean")
	sess, err := store.Create(ctx, "legacy-user", time.Hour)
	okErr(t, err)
	okErr(t, store.MarkPendingTwoFactor(ctx, sess.Token))
}

func TestBatteryPostgresFixturesFailOnInvalidDSN(t *testing.T) {
	const child, secret = "GOFASTR_BATTERY_AUTH_INVALID_DSN_CHILD", "fake-secret-marker"
	switch os.Getenv(child) {
	case "single":
		openPGForBattery(t)
		return
	case "multi":
		openPGMultiConn(t)
		return
	}
	for _, tc := range []struct{ name, dsn string }{
		{"single", "postgres://test:" + secret + "@localhost/%"},
		{"multi", "password='" + secret},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestBatteryPostgresFixturesFailOnInvalidDSN$", "-test.v")
			cmd.Env = append(os.Environ(), child+"="+tc.name, "TEST_POSTGRES_DSN="+tc.dsn)
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), "invalid TEST_POSTGRES_DSN") || strings.Contains(string(out), secret) {
				t.Fatalf("fixture did not fail with a redacted DSN error: %v\n%s", err, out)
			}
		})
	}
}

func dsnWithStatementTimeout(t *testing.T, base, timeout string) string {
	t.Helper()
	cfg, err := pq.NewConfig(base)
	okErr(t, err)
	options := strings.TrimSpace(cfg.Options + " -c statement_timeout=" + timeout)
	if strings.HasPrefix(base, "postgres://") || strings.HasPrefix(base, "postgresql://") {
		u, err := url.Parse(base)
		okErr(t, err)
		q := u.Query()
		q.Set("options", options)
		u.RawQuery = q.Encode()
		return u.String()
	}
	return base + " options='" + strings.NewReplacer("\\", "\\\\", "'", "\\'").Replace(options) + "'"
}

func TestBatteryPostgresFixturesPreserveStartupOptions(t *testing.T) {
	const child, want = "GOFASTR_PG_FIXTURE_STARTUP_OPTIONS_TEST", "13579ms"
	if os.Getenv(child) == "" {
		base, err := resolveBatteryPG()
		if err != nil {
			t.Skipf("Postgres unavailable: %v", err)
		}
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestBatteryPostgresFixturesPreserveStartupOptions$")
		cmd.Env = append(os.Environ(), child+"=1", "TEST_POSTGRES_DSN="+dsnWithStatementTimeout(t, base, want))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("Postgres fixture startup options: %v\n%s", err, out)
		}
		return
	}
	for _, tc := range []struct {
		name string
		open func(*testing.T) *sql.DB
	}{{"single", openPGForBattery}, {"multi", openPGMultiConn}} {
		ran := false
		t.Run(tc.name, func(t *testing.T) {
			db := tc.open(t)
			ran = true
			var got string
			okErr(t, db.QueryRow("SHOW statement_timeout").Scan(&got))
			if got != want {
				t.Errorf("statement_timeout = %q, want %q", got, want)
			}
		})
		if !ran {
			t.Errorf("configured Postgres fixture %s skipped", tc.name)
		}
	}
}

type pgSwapResult struct {
	updated bool
	err     error
}

func waitForPGBlocker(t *testing.T, ctx context.Context, db *sql.DB, blocker int, result <-chan pgSwapResult) {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		var waiting bool
		okErr(t, db.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, blocker).Scan(&waiting))
		if waiting {
			return
		}
		select {
		case got := <-result:
			t.Fatalf("swap returned before revocation committed: %+v", got)
		case <-tick.C:
		case <-ctx.Done():
			t.Fatal("swap never tried to update the locked account")
		}
	}
}

func TestEntityUserStore_Postgres_SwapRolesRejectsConcurrentWrite(t *testing.T) {
	db := openPGForBattery(t)
	db.SetMaxOpenConns(3)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	pgExec(t, db, `ALTER TABLE users ALTER COLUMN roles DROP DEFAULT, ALTER COLUMN roles TYPE jsonb USING roles::jsonb`)
	pgExec(t, db, `INSERT INTO users (id, email, password_hash, roles) VALUES ('target', 'target@example.test', 'unused', '["admin","support","support"]')`)
	store, previous := NewEntityUserStore(db, "users"), []string{"support", "admin"}
	if updated, err := store.SwapRoles(ctx, "target", previous, previous); err != nil || !updated {
		t.Fatalf("swap equivalent role set = %t, %v", updated, err)
	}
	tx, err := db.BeginTx(ctx, nil)
	okErr(t, err)
	defer tx.Rollback()
	var blocker int
	okErr(t, tx.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&blocker))
	_, err = tx.ExecContext(ctx, `UPDATE users SET roles = '["support"]' WHERE id = 'target'`)
	okErr(t, err)
	result := make(chan pgSwapResult, 1)
	go func() {
		u, err := store.SwapRoles(ctx, "target", previous, []string{"admin", "editor"})
		result <- pgSwapResult{u, err}
	}()
	waitForPGBlocker(t, ctx, db, blocker, result)
	okErr(t, tx.Commit())
	select {
	case got := <-result:
		if got.updated || got.err != nil {
			t.Errorf("swap after revocation = %+v, want false, nil", got)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if user, err := store.FindByID(ctx, "target"); err != nil || !slices.Equal(user.GetRoles(), []string{"support"}) {
		t.Errorf("roles after revocation = %v, %v; want [support]", user, err)
	}
}

// ─── EntityTwoFAStore & SQLRateLimitStore on Postgres ───────────────────────

func TestEntityTwoFA_Postgres_SelfHealIgnoresOtherSchema(t *testing.T) {
	db, ctx := openPGMultiConn(t), context.Background()
	pgExec(t, db, "CREATE SCHEMA decoy_other")
	t.Cleanup(func() { _, _ = db.Exec("DROP SCHEMA decoy_other CASCADE") })
	pgExec(t, db, "CREATE TABLE decoy_other.auth_twofa (user_id TEXT PRIMARY KEY, version BIGINT NOT NULL DEFAULT 0)")
	pgExec(t, db, "CREATE TABLE auth_twofa (user_id TEXT PRIMARY KEY, enabled BOOLEAN NOT NULL DEFAULT FALSE, secret TEXT NOT NULL DEFAULT '', backup_codes TEXT NOT NULL DEFAULT '[]', verified BOOLEAN NOT NULL DEFAULT FALSE)")
	s := newPGTwoFAStore(t, db)
	okErr(t, s.SetTwoFA(ctx, "u1", &TwoFAState{Enabled: true, BackupCodes: []string{hashCode(t, "alpha")}}))
	if ok, err := s.ConsumeBackupCode(ctx, "u1", "alpha"); err != nil || !ok {
		t.Fatalf("ConsumeBackupCode after self-heal: %v, %v", ok, err)
	}
}

func TestTwoFAPGLegacyBools(t *testing.T) {
	db := openPGMultiConn(t)
	pgExec(t, db, `CREATE TABLE auth_twofa (user_id TEXT PRIMARY KEY, enabled INTEGER NOT NULL DEFAULT 0, secret TEXT NOT NULL DEFAULT '', backup_codes TEXT NOT NULL DEFAULT '[]', verified INTEGER NOT NULL DEFAULT 0)`)
	store := newPGTwoFAStore(t, db)
	assertPGColumnType(t, db, "auth_twofa", "enabled", "boolean")
	okErr(t, store.SetTwoFA(context.Background(), "u1", &TwoFAState{Enabled: true}))
}

func TestEntityTwoFA_Postgres_EnsureSchemaIdempotent(t *testing.T) {
	db := openPGMultiConn(t)
	s := newPGTwoFAStore(t, db)
	for range 2 {
		okErr(t, s.EnsureSchema(context.Background()))
	}
}

func TestEntityTwoFA_Postgres_RoundTripAndConsume(t *testing.T) {
	db, ctx := openPGForBattery(t), context.Background()
	s := newPGTwoFAStore(t, db)
	if got, err := s.GetTwoFA(ctx, "u1"); err != nil || got != nil {
		t.Fatalf("unenrolled = %v, %v", got, err)
	}
	state := &TwoFAState{Enabled: true, Secret: "JBSWY3DP", BackupCodes: []string{hashCode(t, "alpha"), hashCode(t, "beta")}, Verified: true}
	okErr(t, s.SetTwoFA(ctx, "u1", state))
	if got, err := s.GetTwoFA(ctx, "u1"); err != nil || !got.Enabled || !got.Verified || got.Secret != "JBSWY3DP" || len(got.BackupCodes) != 2 {
		t.Fatalf("round-trip mismatch = %+v, %v", got, err)
	}
	okErr(t, s.SetTwoFA(ctx, "u1", &TwoFAState{Secret: "second", Enabled: true}))
	if got, _ := s.GetTwoFA(ctx, "u1"); got.Secret != "second" {
		t.Fatalf("upsert did not replace: %+v", got)
	}
	okErr(t, s.SetTwoFA(ctx, "u1", state))
	if ok, err := s.ConsumeBackupCode(ctx, "u1", "alpha"); err != nil || !ok {
		t.Fatalf("consume alpha = %v, %v", ok, err)
	}
	if ok, err := s.ConsumeBackupCode(ctx, "u1", "alpha"); err != nil || ok {
		t.Fatalf("double-consume = %v, %v; want false", ok, err)
	}
	okErr(t, s.DeleteTwoFA(ctx, "u1"))
	if got, _ := s.GetTwoFA(ctx, "u1"); got != nil {
		t.Fatalf("after delete = %+v; want nil", got)
	}
}

func TestEntityTwoFA_Postgres_ReenrolKeepsNewCodes(t *testing.T) {
	assertTwoFAReenrolKeepsNewCodes(t, newPGTwoFAStore(t, openPGForBattery(t)))
}

func TestEntityTwoFA_Postgres_ConcurrentConsumeSingleUse(t *testing.T) {
	db, ctx := openPGMultiConn(t), context.Background()
	s := newPGTwoFAStore(t, db)
	codes := []string{slowHash(t, "pad-0"), slowHash(t, "pad-1"), slowHash(t, "shared"), slowHash(t, "other")}
	okErr(t, s.SetTwoFA(ctx, "u1", &TwoFAState{Enabled: true, BackupCodes: codes}))
	var wins atomic.Int32
	runConcurrent(8, func(int) {
		ok, err := s.ConsumeBackupCode(ctx, "u1", "shared")
		if err != nil {
			t.Errorf("ConsumeBackupCode: %v", err)
		}
		if ok {
			wins.Add(1)
		}
	})
	if wins.Load() != 1 {
		t.Fatalf("concurrent same-code consume: %d wins, want 1", wins.Load())
	}
	if got, err := s.GetTwoFA(ctx, "u1"); err != nil || len(got.BackupCodes) != len(codes)-1 {
		t.Fatalf("remaining codes = %+v, %v", got, err)
	}
	if ok, _ := s.ConsumeBackupCode(ctx, "u1", "shared"); ok {
		t.Fatal("shared code should be spent")
	}
	if ok, _ := s.ConsumeBackupCode(ctx, "u1", "other"); !ok {
		t.Fatal("untouched code should still be consumable")
	}
}

func TestEntityTwoFA_Postgres_ConcurrentDistinctCodesAllSucceed(t *testing.T) {
	db, ctx := openPGMultiConn(t), context.Background()
	s := newPGTwoFAStore(t, db)
	const n = 8
	codes, hashes := make([]string, n), make([]string, n)
	for i := range n {
		codes[i] = fmt.Sprintf("code-%d", i)
		hashes[i] = hashCode(t, codes[i])
	}
	okErr(t, s.SetTwoFA(ctx, "u1", &TwoFAState{Enabled: true, BackupCodes: hashes}))
	var got atomic.Int32
	runConcurrent(n, func(i int) {
		ok, err := s.ConsumeBackupCode(ctx, "u1", codes[i])
		if err != nil {
			t.Errorf("ConsumeBackupCode(%s): %v", codes[i], err)
		}
		if ok {
			got.Add(1)
		}
	})
	if got.Load() != n {
		t.Fatalf("all %d distinct valid codes must consume; only %d did", n, got.Load())
	}
	if st, _ := s.GetTwoFA(ctx, "u1"); len(st.BackupCodes) != 0 {
		t.Fatalf("all codes should be spent; %d remain", len(st.BackupCodes))
	}
}

func TestSQLRateLimit_Postgres_BlockAndShare(t *testing.T) {
	db, ctx := openPGForBattery(t), context.Background()
	s := NewSQLRateLimitStore(db, "auth_rate_limits")
	okErr(t, s.EnsureSchema(ctx))
	cfg := rlTestConfig()
	for range cfg.MaxAttempts {
		wantRLAllow(t, s, "login_ip|1.2.3.4", cfg)
	}
	if retry := wantRLBlock(t, s, "login_ip|1.2.3.4", cfg); retry <= 0 {
		t.Fatalf("over-budget retry = %v, want > 0", retry)
	}
	wantRLAllow(t, s, "twofa|1.2.3.4", cfg)
}

func TestPGMultiConnDropsSchemaAfterPoolCloses(t *testing.T) {
	base, err := resolveBatteryPG()
	if err != nil {
		t.Skipf("Postgres unavailable: %v", err)
	}
	admin, err := sql.Open("postgres", base)
	okErr(t, err)
	defer admin.Close()
	var schema string
	defer func() {
		if schema != "" {
			_, _ = admin.Exec("DROP SCHEMA IF EXISTS " + pq.QuoteIdentifier(schema) + " CASCADE")
		}
	}()
	if !t.Run("close scoped pool", func(t *testing.T) {
		db := openPGMultiConn(t)
		var current string
		okErr(t, db.QueryRow("SELECT current_schema()").Scan(&current))
		if !strings.HasPrefix(current, "battery_auth_mc_") {
			t.Fatalf("expected disposable auth schema, got %q", current)
		}
		schema = current
		okErr(t, db.Close())
	}) {
		return
	}
	if schema == "" {
		t.Fatal("configured Postgres fixture skipped")
	}
	var exists bool
	okErr(t, admin.QueryRow("SELECT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = $1)", schema).Scan(&exists))
	if exists {
		t.Errorf("schema %s survived cleanup after scoped pool closed", schema)
	}
}

func keepEmailResolver(t *testing.T) {
	t.Helper()
	prev, had := datexport.ResolveIdentity(datexport.IdentityEmail)
	t.Cleanup(func() {
		if had {
			datexport.RegisterIdentityResolver(datexport.IdentityEmail, prev)
		} else {
			datexport.UnregisterIdentityResolver(datexport.IdentityEmail)
		}
	})
}

type wrappedUsers struct{ UserStore }

func ndjsonRows(t *testing.T, dir, name string) []map[string]any {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, name+".ndjson"))
	okErr(t, err)
	defer f.Close()
	var out []map[string]any
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		var row map[string]any
		okErr(t, json.Unmarshal(sc.Bytes(), &row))
		out = append(out, row)
	}
	okErr(t, sc.Err())
	return out
}

type eraseRig struct {
	db       *sql.DB
	users    *EntityUserStore
	sessions *EntitySessionStore
}

func newEraseRig(t *testing.T) *eraseRig {
	t.Helper()
	db := sqltest.OpenMemory(t)
	return &eraseRig{db: db, users: NewEntityUserStore(db, "users"), sessions: NewEntitySessionStore(db, "sessions")}
}

func (r *eraseRig) config() AuthConfig {
	return AuthConfig{
		JWTSecret: "erase-test", SessionCookie: "session_id", SessionTTL: time.Hour,
		UserStore: r.users, SessionStore: r.sessions,
	}
}

func (r *eraseRig) erase(t *testing.T, userID string) framework.EraseReport {
	t.Helper()
	rep, err := framework.NewApp(framework.WithDB(r.db)).EraseUserData(context.Background(), userID)
	okErr(t, err)
	return rep
}

func initAuthManager(t *testing.T, cfg AuthConfig, plugins ...AuthPlugin) *AuthManager {
	t.Helper()
	mgr := New(cfg)
	for _, p := range plugins {
		mgr.Use(p)
	}
	okErr(t, mgr.Init(nil))
	return mgr
}

func ensureSchemas(t *testing.T, stores ...interface{ EnsureSchema(context.Context) error }) {
	t.Helper()
	for _, s := range stores {
		okErr(t, s.EnsureSchema(context.Background()))
	}
}

func mintPurposeTokens(t *testing.T, store MagicLinkTokenStore, payload string, purposes ...tokenPurpose) {
	t.Helper()
	for _, p := range purposes {
		_, err := createPurposeToken(context.Background(), store, p, payload, time.Hour)
		okErr(t, err)
	}
}

func newConfiguredPasskeys(t *testing.T, db *sql.DB) (*SQLPasskeyStore, *SQLMagicLinkTokenStore, *PasskeyPlugin) {
	t.Helper()
	passkeys, err := NewSQLPasskeyStore(db, "passkeys")
	okErr(t, err)
	challenges, err := NewSQLMagicLinkTokenStore(db, "passkey_challenges")
	okErr(t, err)
	plugin := NewPasskeyPlugin(PasskeyConfig{
		NoAddedNotice: true, RPID: "example.com", Origins: []string{"https://example.com"},
		Store: passkeys, ChallengeStore: challenges, TwoFactorURL: "/2fa",
	})
	return passkeys, challenges, plugin
}

func seedAccountRows(t *testing.T, users *EntityUserStore, sessions SessionStore, twofa TwoFAStore, passkeys *SQLPasskeyStore, userID string, oauthIDs ...string) {
	t.Helper()
	ctx := context.Background()
	_, err := sessions.Create(ctx, userID, time.Hour)
	okErr(t, err)
	for _, pid := range oauthIDs {
		okErr(t, users.LinkOAuth(ctx, userID, "google", pid))
	}
	okErr(t, twofa.SetTwoFA(ctx, userID, &TwoFAState{Enabled: true, Secret: GenerateSecret(), Verified: true}))
	okErr(t, passkeys.AddPasskey(ctx, PasskeyCredential{
		ID: []byte("cred-1"), UserID: userID, PublicKey: []byte{1}, Algorithm: coseAlgES256, CreatedAt: time.Now(),
	}, 20))
}

func countRows(t *testing.T, db *sql.DB, where string, args ...any) int {
	t.Helper()
	var n int
	okErr(t, db.QueryRow("SELECT COUNT(*) FROM "+where, args...).Scan(&n))
	return n
}

func memoryEraser(t *testing.T, mgr *AuthManager) datexport.StoreEraser {
	t.Helper()
	for _, e := range datexport.AllStoreErasers() {
		if e.Name == mgr.memoryEraseName {
			return e
		}
	}
	t.Fatal("no in-memory store eraser registered")
	return datexport.StoreEraser{}
}

func authErasersByName() map[string]datexport.DataEraser {
	out := map[string]datexport.DataEraser{}
	for _, e := range datexport.AllErasers() {
		if e.Source == "auth" {
			out[e.Name] = e
		}
	}
	return out
}

// ─── eraser registration & SQL end-to-end erasure ───────────────────────────

func TestAuthErasersRegistered(t *testing.T) {
	got := authErasersByName()
	for name, col := range map[string]string{"auth_sessions": "user_id", "auth_users": "id"} {
		e, ok := got[name]
		if !ok {
			t.Errorf("%s eraser not registered", name)
			continue
		}
		if e.Mode != datexport.EraseDelete || e.Column != col {
			t.Errorf("%s = (mode=%v col=%q), want (EraseDelete, %q)", name, e.Mode, e.Column, col)
		}
	}
}

func TestAuthErasersCoverCredentialTables(t *testing.T) {
	registerCanonicalErasers()
	got := map[string]string{}
	for _, e := range datexport.AllErasers() {
		if e.Source == "auth" {
			got[e.Table] = e.Column
		}
	}
	for table, col := range map[string]string{
		"auth_users": "id", "auth_twofa": "user_id",
		"users_oauth_links": "user_id", "auth_passkeys": "user_id",
	} {
		if got[table] != col {
			t.Errorf("auth eraser for %q: got %q, want %q", table, got[table], col)
		}
	}
}

func TestAuthErasersCoverMagicLinkTokens(t *testing.T) {
	registerCanonicalErasers()
	r, ok := datexport.ResolveIdentity(datexport.IdentityEmail)
	if !ok || r.Table != "auth_users" || r.IDColumn != "id" || r.ValueColumn != "email" {
		t.Fatalf("IdentityEmail resolver = %+v (ok=%v)", r, ok)
	}
	ml, ok := authErasersByName()["magic_link_tokens"]
	if !ok || ml.Table != "magic_link_tokens" || ml.Column != "email" || ml.Mode != datexport.EraseDelete ||
		ml.Identity != datexport.IdentityEmail || ml.ValuePrefix != "magiclink:" {
		t.Fatalf("magic_link_tokens eraser = %+v (ok=%v)", ml, ok)
	}
}

func newEraseE2EDB(t *testing.T) (*sql.DB, string, string) {
	t.Helper()
	db, ctx := sqltest.OpenMemory(t), context.Background()
	users, sessions := NewEntityUserStore(db, "auth_users"), NewEntitySessionStore(db, "auth_sessions")
	twofa, err := NewEntityTwoFAStore(db, "auth_twofa", testTwoFAStoreConfig())
	okErr(t, err)
	ensureSchemas(t, users, sessions, twofa)
	ml, err := NewSQLMagicLinkTokenStore(db)
	okErr(t, err)
	pgExec(t, db, `CREATE TABLE IF NOT EXISTS users_oauth_links (
		provider TEXT NOT NULL, provider_id TEXT NOT NULL, user_id TEXT NOT NULL,
		email TEXT, name TEXT, avatar_url TEXT,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		PRIMARY KEY (provider, provider_id))`)
	victim := seedUser(t, users, "victim@erased.example", "hash").GetID()
	keeper := seedUser(t, users, "keeper@keep.example", "hash").GetID()
	for _, u := range []struct{ id, email, secret, code, oauthID string }{
		{victim, "victim@erased.example", "S1", "h1", "g-victim"},
		{keeper, "keeper@keep.example", "S2", "h2", "g-keeper"},
	} {
		_, err := sessions.Create(ctx, u.id, time.Hour)
		okErr(t, err)
		okErr(t, twofa.SetTwoFA(ctx, u.id, &TwoFAState{Enabled: true, Secret: u.secret, BackupCodes: []string{u.code}, Verified: true}))
		pgExec(t, db, `INSERT INTO users_oauth_links (provider, provider_id, user_id, email) VALUES ('google', $1, $2, $3)`, u.oauthID, u.id, u.email)
		mintPurposeTokens(t, ml, u.email, purposeMagicLink)
	}
	return db, victim, keeper
}

func TestAuthEraseEndToEndDeletesLinkedRows(t *testing.T) {
	registerCanonicalErasers()
	db, victim, keeper := newEraseE2EDB(t)
	_, err := framework.NewApp(framework.WithDB(db)).EraseUserData(context.Background(), victim)
	okErr(t, err)
	for _, tc := range []struct {
		want int
		sql  string
		arg  any
	}{
		{0, "auth_users WHERE id = $1", victim}, {0, "auth_sessions WHERE user_id = $1", victim},
		{0, "auth_twofa WHERE user_id = $1", victim}, {0, "users_oauth_links WHERE user_id = $1", victim},
		{0, "magic_link_tokens WHERE email = $1", "magiclink:victim@erased.example"},
		{1, "auth_users WHERE id = $1", keeper}, {1, "auth_sessions WHERE user_id = $1", keeper},
		{1, "auth_twofa WHERE user_id = $1", keeper}, {1, "users_oauth_links WHERE user_id = $1", keeper},
		{1, "magic_link_tokens WHERE email = $1", "magiclink:keeper@keep.example"},
	} {
		if n := countRows(t, db, tc.sql, tc.arg); n != tc.want {
			t.Errorf("SECURITY: [erase-completeness] %q = %d rows, want %d", tc.sql, n, tc.want)
		}
	}
}

func TestAuthEraseIdempotentSecondRun(t *testing.T) {
	registerCanonicalErasers()
	db, victim, keeper := newEraseE2EDB(t)
	app, ctx := framework.NewApp(framework.WithDB(db)), context.Background()
	_, err := app.EraseUserData(ctx, victim)
	okErr(t, err)
	_, err = app.EraseUserData(ctx, victim)
	okErr(t, err)
	if n := countRows(t, db, "auth_users WHERE id = $1", keeper); n != 1 {
		t.Errorf("second erasure disturbed keeper: %d rows", n)
	}
	if n := countRows(t, db, "magic_link_tokens WHERE email = $1", "magiclink:keeper@keep.example"); n != 1 {
		t.Errorf("second erasure disturbed keeper magic links: %d rows", n)
	}
}

func TestEraseCoversConfiguredStoreTables(t *testing.T) {
	rig := newEraseRig(t)
	twofaRows, err := NewEntityTwoFAStore(rig.db, "auth_twofa", testTwoFAStoreConfig())
	okErr(t, err)
	ensureSchemas(t, rig.users, rig.sessions, twofaRows)
	magicLinks, err := NewSQLMagicLinkTokenStore(rig.db)
	okErr(t, err)
	passkeys, challenges, passkeyPlugin := newConfiguredPasskeys(t, rig.db)
	initAuthManager(t, rig.config(),
		NewCorePlugin().WithTwoFactorURL("/login/2fa"),
		NewTwoFAPlugin(TwoFAConfig{Store: twofaRows}),
		NewMagicLinkPlugin(MagicLinkConfig{TokenStore: magicLinks, DevMode: true, TwoFactorURL: "/login/2fa"}),
		passkeyPlugin,
	)

	email := "erase-wiring@example.com"
	userID := seedUser(t, rig.users, email, "password123").GetID()
	seedAccountRows(t, rig.users, rig.sessions, twofaRows, passkeys, userID, "ew-1")
	mintPurposeTokens(t, magicLinks, email, purposeMagicLink)
	mintPurposeTokens(t, challenges, userID, purposePasskeyRegister, purposePasskeyRegisterQuiet, purposePasskeyReauth)

	rowsFor := func(table, col, val string) int { return countRows(t, rig.db, `"`+table+`" WHERE "`+col+`" = ?`, val) }
	tables := map[string]struct{ col, val string }{
		"users": {"id", userID}, "sessions": {"user_id", userID}, "auth_twofa": {"user_id", userID},
		"users_oauth_links": {"user_id", userID}, "magic_link_tokens": {"email", "magiclink:" + email},
		"passkeys": {"user_id", userID}, "passkey_challenges": {"email", "passkeyreg:" + userID},
	}
	for table, m := range tables {
		if rowsFor(table, m.col, m.val) == 0 {
			t.Fatalf("setup bug: %s holds no row before erasure", table)
		}
	}
	rig.erase(t, userID)
	for table, m := range tables {
		if n := rowsFor(table, m.col, m.val); n != 0 {
			t.Errorf("%s still holds %d row(s) after erasure", table, n)
		}
	}
	for _, p := range []tokenPurpose{purposePasskeyRegisterQuiet, purposePasskeyReauth} {
		if n := rowsFor("passkey_challenges", "email", string(p)+":"+userID); n != 0 {
			t.Errorf("passkey_challenges still holds %d %s token(s)", n, p)
		}
	}
}

// ─── email-keyed & purpose-tagged token erasure ─────────────────────────────

func TestEraseReachesEmailKeyedTokensFromLegacyRow(t *testing.T) {
	for _, store := range []struct {
		name string
		open func(*testing.T, *sql.DB) MagicLinkTokenStore
	}{
		{"sql", func(t *testing.T, db *sql.DB) MagicLinkTokenStore {
			s, err := NewSQLMagicLinkTokenStore(db)
			okErr(t, err)
			return s
		}},
		{"memory", func(*testing.T, *sql.DB) MagicLinkTokenStore { return NewMemoryMagicLinkTokenStore() }},
	} {
		t.Run(store.name, func(t *testing.T) { eraseEmailKeyedTokens(t, store.open) })
	}
}

func eraseEmailKeyedTokens(t *testing.T, open func(*testing.T, *sql.DB) MagicLinkTokenStore) {
	ctx, rig := context.Background(), newEraseRig(t)
	tokens := open(t, rig.db)
	cfg := rig.config()
	cfg.AllowInMemoryStores = true
	mgr := initAuthManager(t, cfg,
		NewCorePlugin(),
		NewMagicLinkPlugin(MagicLinkConfig{TokenStore: tokens, DevMode: true}),
		NewEmailCodePlugin(EmailCodeConfig{TokenStore: tokens, DevMode: true}),
	)
	t.Cleanup(func() { _ = mgr.OnStop(context.Background()) })

	victim := mintLegacyUser(t, rig, tokens, "Victim@Erase.Example", "victim@erase.example")
	mintLegacyUser(t, rig, tokens, "Keeper@Erase.Example", "keeper@erase.example")

	peeker, rep := tokens.(MagicLinkTokenPurger), rig.erase(t, victim)
	for _, tc := range []struct {
		payload string
		want    int
	}{
		{"magiclink:victim@erase.example", 0}, {"emailcode:victim@erase.example", 0},
		{"magiclink:keeper@erase.example", 1}, {"emailcode:keeper@erase.example", 1},
	} {
		if n, _ := peeker.DeleteTokensForPayload(ctx, tc.payload); n != tc.want {
			t.Errorf("token %q: %d, want %d (report %+v)", tc.payload, n, tc.want, rep)
		}
	}
}

func mintLegacyUser(t *testing.T, rig *eraseRig, tokens MagicLinkTokenStore, stored, canonical string) string {
	t.Helper()
	u, err := rig.users.CreateUser(context.Background(), canonical, "unused-hash", []string{"user"})
	okErr(t, err)
	pgExec(t, rig.db, `UPDATE users SET email = ? WHERE id = ?`, stored, u.GetID())
	mintPurposeTokens(t, tokens, canonical, purposeMagicLink, purposeEmailCode)
	return u.GetID()
}

func TestEraseReachesTaggedTokens(t *testing.T) {
	rig := newEraseRig(t)
	links, err := NewSQLMagicLinkTokenStore(rig.db)
	okErr(t, err)
	initAuthManager(t, rig.config(),
		NewCorePlugin(),
		NewMagicLinkPlugin(MagicLinkConfig{TokenStore: links, DevMode: true}),
		NewPasswordResetPlugin(PasswordResetConfig{TokenStore: links, DevMode: true}),
		NewEmailVerificationPlugin(EmailVerificationConfig{TokenStore: links, DevMode: true}),
	)
	mint := func(email string) string {
		u, err := rig.users.CreateUser(context.Background(), email, "unused-hash", []string{"user"})
		okErr(t, err)
		mintPurposeTokens(t, links, email, purposeMagicLink)
		mintPurposeTokens(t, links, u.GetID(), purposeReset, purposeVerify)
		return u.GetID()
	}
	victim, keeper := mint("victim@erase.example"), mint("keeper@erase.example")
	rig.erase(t, victim)
	for _, tc := range []struct {
		payload string
		want    int
	}{
		{"magiclink:victim@erase.example", 0}, {"pwreset:" + victim, 0}, {"verify:" + victim, 0},
		{"magiclink:keeper@erase.example", 1}, {"pwreset:" + keeper, 1}, {"verify:" + keeper, 1},
	} {
		if n := countRows(t, rig.db, "magic_link_tokens WHERE email = ?", tc.payload); n != tc.want {
			t.Errorf("token %q: %d rows, want %d", tc.payload, n, tc.want)
		}
	}
}

// ─── resolver & in-memory store erasure ─────────────────────────────────────

func TestInitKeepsHostEmailResolver(t *testing.T) {
	keepEmailResolver(t)
	datexport.RegisterIdentityResolver(datexport.IdentityEmail, datexport.DataIdentityResolver{
		Table: "members", IDColumn: "member_id", ValueColumn: "mail",
	})
	newAuthRig(t, rigUserStore(wrappedUsers{newMemoryUserStore()}), rigConfig(func(c *AuthConfig) { c.AllowInMemoryStores = true }))
	r, ok := datexport.ResolveIdentity(datexport.IdentityEmail)
	if !ok || r.Table != "members" || r.IDColumn != "member_id" || r.ValueColumn != "mail" {
		t.Fatalf("host resolver replaced: %+v", r)
	}
	if r.Canonicalize == nil || r.Canonicalize("Mixed@Example.com") != "mixed@example.com" {
		t.Fatal("host resolver should gain default canonicalizer when none set")
	}
}

func TestMemoryEraserCanonicalizesOnce(t *testing.T) {
	keepEmailResolver(t)
	once := func(s string) (string, error) { return "c-" + strings.ToLower(s), nil }
	tokens := NewMemoryMagicLinkTokenStore()
	rig := newAuthRig(t, rigConfig(func(c *AuthConfig) { c.AllowInMemoryStores = true }),
		rigPlugins(NewEmailCodePlugin(EmailCodeConfig{TokenStore: tokens, DevMode: true})))
	var calls atomic.Int32
	rig.mgr.config.CanonicalizeEmail = func(s string) (string, error) { calls.Add(1); return once(s) }
	canonical, _ := once("Ann@Example.com")
	mintPurposeTokens(t, tokens, canonical, purposeEmailCode)
	calls.Store(0)
	n, err := memoryEraser(t, rig.mgr).EraseResolved(context.Background(), datexport.ErasedUser{
		ID: "u1", Identities: map[datexport.IdentityKind]string{datexport.IdentityEmail: canonical},
	}, false)
	if err != nil || n != 1 || calls.Load() != 0 {
		t.Fatalf("erased=%d err=%v calls=%d; want 1, nil, 0", n, err, calls.Load())
	}
}

func TestMemoryEraserReportsUserLookupFailure(t *testing.T) {
	failing := newHookUserStore()
	failing.onFindByID = func(context.Context, string) (User, error) { return nil, errors.New("user store unreachable") }
	for name, users := range map[string]UserStore{"failing": failing, "absent": newMemoryUserStore()} {
		t.Run(name, func(t *testing.T) {
			keepEmailResolver(t)
			tokens := NewMemoryMagicLinkTokenStore()
			rig := newAuthRig(t, rigUserStore(users), rigConfig(func(c *AuthConfig) { c.AllowInMemoryStores = true }),
				rigPlugins(NewEmailCodePlugin(EmailCodeConfig{TokenStore: tokens, DevMode: true})))
			mintPurposeTokens(t, tokens, "bo@example.com", purposeEmailCode)
			_, err := memoryEraser(t, rig.mgr).EraseResolved(context.Background(), datexport.ErasedUser{ID: "u-missing"}, false)
			if name == "failing" && err == nil {
				t.Fatal("failed user lookup must fail store erasure")
			}
			if name == "absent" && err != nil {
				t.Fatalf("absent user should not error: %v", err)
			}
		})
	}
}

func TestEmailCode_ResendKeepsChallengeOnStoreReadFailure(t *testing.T) {
	store := newHookTokenStore()
	var fail bool
	store.onPeek = func(ctx context.Context, tok string) (string, error) {
		if fail {
			return "", errors.New("token store read timed out")
		}
		return store.MemoryMagicLinkTokenStore.PeekToken(ctx, tok)
	}
	f := newEmailCodeFixture(t, emailCodeOpts{store: store, mail: &RateLimiterConfig{MaxAttempts: 1, Window: time.Hour, BlockDuration: time.Hour}})
	c, code := f.send(t, "cy@example.com")
	fail = true
	w := f.post(t, "/auth/email-code/send", map[string]string{"email": "cy@example.com"}, c)
	fail = false
	wantCode(t, w, http.StatusServiceUnavailable)
	if cookieNamed(w.Result().Cookies(), f.plugin.cookieName()) != nil {
		t.Fatal("failing resend must not replace the challenge cookie")
	}
	wantCode(t, f.verify(t, code, c), http.StatusOK)
}

func seedMemoryEraseState(t *testing.T, mgr *AuthManager, twofa *TwoFAPlugin, tokens *MemoryMagicLinkTokenStore, ids, emails []string) {
	t.Helper()
	ctx := context.Background()
	for _, id := range ids {
		_, err := mgr.SessionStore().Create(ctx, id, time.Hour)
		okErr(t, err)
		okErr(t, twofa.store.SetTwoFA(ctx, id, &TwoFAState{Secret: "S", Enabled: true}))
		mintPurposeTokens(t, tokens, id, purposeReset, purposePasskeyRegister, purposePasskeyRegisterQuiet, purposePasskeyReauth)
	}
	for _, email := range emails {
		mintPurposeTokens(t, tokens, email, purposeMagicLink, purposeEmailCode)
	}
}

func TestMemoryStoresReachedByErasure(t *testing.T) {
	ctx, resetTokens, twofa := context.Background(), NewMemoryMagicLinkTokenStore(), NewTwoFAPlugin(TwoFAConfig{})
	rig := newAuthRig(t, rigConfig(func(c *AuthConfig) { c.AllowInMemoryStores = true }), rigPlugins(
		NewCorePlugin().WithTwoFactorURL("/login/2fa"), twofa,
		NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "http://localhost", TokenStore: resetTokens, EmailSender: &stubEmailSender{}}),
	))
	u, other := rig.seedUser("erase-me@example.com", "h"), rig.seedUser("keep-me@example.com", "h")
	seedMemoryEraseState(t, rig.mgr, twofa, resetTokens, []string{u.GetID(), other.GetID()}, []string{"erase-me@example.com", "keep-me@example.com"})

	eraser := memoryEraser(t, rig.mgr)
	run := func(id string, dryRun bool) int {
		n, err := eraser.EraseResolved(ctx, datexport.ErasedUser{ID: id}, dryRun)
		okErr(t, err)
		return n
	}
	if got := run(u.GetID(), true); got != 8 {
		t.Fatalf("dry run = %d, want 8", got)
	}
	if got := run(u.GetID(), false); got != 8 {
		t.Fatalf("erased = %d, want 8", got)
	}
	if got := run(u.GetID(), false); got != 0 {
		t.Errorf("re-run erased %d more", got)
	}
	if st, _ := twofa.store.GetTwoFA(ctx, u.GetID()); st != nil {
		t.Error("SECURITY: erased user's 2FA seed survives")
	}
	if got := run(other.GetID(), true); got != 8 {
		t.Errorf("other user's items = %d, want 8 untouched", got)
	}
	name := rig.mgr.memoryEraseName
	okErr(t, rig.mgr.OnStop(ctx))
	for _, e := range datexport.AllStoreErasers() {
		if e.Name == name {
			t.Errorf("store eraser %q still registered after OnStop", name)
		}
	}
}

func TestMemoryTokenStoreErasedByResolvedEmail(t *testing.T) {
	tokens := NewMemoryMagicLinkTokenStore()
	rig := newAuthRig(t, rigConfig(func(c *AuthConfig) { c.AllowInMemoryStores = true }),
		rigPlugins(NewMagicLinkPlugin(MagicLinkConfig{TokenStore: tokens, DevMode: true})))
	for _, email := range []string{"mixed@example.com", "keep@example.com"} {
		mintPurposeTokens(t, tokens, email, purposeMagicLink, purposeEmailCode)
	}
	gone := datexport.ErasedUser{ID: "u-gone", Identities: map[datexport.IdentityKind]string{datexport.IdentityEmail: "mixed@example.com"}}
	if n, err := memoryEraser(t, rig.mgr).EraseResolved(context.Background(), gone, false); err != nil || n != 2 {
		t.Fatalf("erased %d, %v; want 2", n, err)
	}
	for _, p := range []tokenPurpose{purposeMagicLink, purposeEmailCode} {
		if n := countMatching(tokens.tokens, func(e *magicLinkEntry) bool { return e.email == string(p)+":keep@example.com" }); n != 1 {
			t.Errorf("another address's %s token: %d, want 1", p, n)
		}
	}
}

func TestMemoryEmailCodeStoreErased(t *testing.T) {
	ctx, codes := context.Background(), NewMemoryMagicLinkTokenStore()
	rig := newAuthRig(t, rigConfig(func(c *AuthConfig) { c.AllowInMemoryStores = true }),
		rigPlugins(NewEmailCodePlugin(EmailCodeConfig{TokenStore: codes, DevMode: true})))
	for _, email := range []string{"gone@example.com", "keep@example.com"} {
		mintPurposeTokens(t, codes, email, purposeEmailCode)
	}
	eraser := memoryEraser(t, rig.mgr)
	gone := datexport.ErasedUser{ID: "u-gone", Identities: map[datexport.IdentityKind]string{datexport.IdentityEmail: "gone@example.com"}}
	if n, err := eraser.EraseResolved(ctx, gone, true); err != nil || n != 1 {
		t.Fatalf("dry run = %d, %v; want 1", n, err)
	}
	if n, err := eraser.EraseResolved(ctx, gone, false); err != nil || n != 1 {
		t.Fatalf("erased = %d, %v; want 1", n, err)
	}
	if n := countMatching(codes.tokens, func(e *magicLinkEntry) bool { return e.email == "emailcode:gone@example.com" }); n != 0 {
		t.Errorf("erased address's code survived: %d", n)
	}
	if n := countMatching(codes.tokens, func(e *magicLinkEntry) bool { return e.email == "emailcode:keep@example.com" }); n != 1 {
		t.Errorf("another address's code: %d, want 1", n)
	}
}

// ─── export registration & export/erase parity ──────────────────────────────

func TestAuthExportersRegistered(t *testing.T) {
	want := map[string]bool{"auth_users": false, "auth_sessions": false, "auth_passkeys": false}
	for _, ex := range datexport.All() {
		if _, ok := want[ex.Name]; ok && ex.Source == "auth" {
			want[ex.Name] = true
			if ex.PrimaryKey != "id" || len(ex.Columns) == 0 {
				t.Errorf("%s exporter invalid: pk=%q cols=%d", ex.Name, ex.PrimaryKey, len(ex.Columns))
			}
		}
	}
	for name, saw := range want {
		if !saw {
			t.Errorf("%s exporter not registered", name)
		}
	}
}

func TestPasskeyExportMatchesStore(t *testing.T) {
	want := strings.Split(passkeyColumns, ", ")
	for _, ex := range datexport.All() {
		if ex.Name == "auth_passkeys" && ex.Source == "auth" {
			if !slices.Equal(ex.Columns, want) {
				t.Errorf("auth_passkeys exporter columns = %v, want %v", ex.Columns, want)
			}
			return
		}
	}
	t.Fatal("auth_passkeys exporter not registered")
}

func TestAuthExportEraseParity(t *testing.T) {
	registerCanonicalErasers()
	registerCanonicalExporters()
	assertAuthExportParity(t)
	erasers := authErasersByName()
	for _, name := range []string{"auth_users", "users_oauth_links", "auth_sessions", "auth_twofa", "auth_passkeys"} {
		if erasers[name].Table != name {
			t.Errorf("canonical %s eraser reaches %q", name, erasers[name].Table)
		}
	}
}

func assertAuthExportParity(t *testing.T) {
	t.Helper()
	exporters := map[string]datexport.DataExporter{}
	for _, ex := range datexport.All() {
		if ex.Source == "auth" {
			exporters[ex.Name] = ex
		}
	}
	for _, e := range datexport.AllErasers() {
		if e.Source != "auth" || strings.HasPrefix(e.Name, "magic_link_tokens") {
			continue
		}
		ex, ok := exporters[e.Name]
		if !ok {
			t.Errorf("eraser %q (table %q) has no exporter", e.Name, e.Table)
		} else if ex.Table != e.Table {
			t.Errorf("%s: exporter dumps %q, eraser reaches %q", e.Name, ex.Table, e.Table)
		}
	}
	if _, ok := exporters["magic_link_tokens"]; ok {
		t.Error("magic_link_tokens is exported: a restored token is a live login link")
	}
}

func TestExportCoversConfiguredStoreTables(t *testing.T) {
	t.Cleanup(func() { registerCanonicalErasers(); registerCanonicalExporters() })
	for _, ut := range []string{"users", "members"} {
		t.Run(ut, func(t *testing.T) { exportConfiguredStores(t, ut) })
	}
}

type exportedAuthTable struct {
	table, col string
	rows       int
}

func exportConfiguredStores(t *testing.T, userTable string) {
	db, ctx := sqltest.OpenMemory(t), context.Background()
	users, sessions := NewEntityUserStore(db, userTable), NewEntitySessionStore(db, "sessions")
	twofa, err := NewEntityTwoFAStore(db, "user_twofa", testTwoFAStoreConfig())
	okErr(t, err)
	passkeys, _, passkeyPlugin := newConfiguredPasskeys(t, db)
	initAuthManager(t, AuthConfig{
		JWTSecret: "export-wiring", SessionCookie: "session_id", SessionTTL: time.Hour,
		UserStore: users, SessionStore: sessions,
	}, NewCorePlugin().WithTwoFactorURL("/login/2fa"), NewTwoFAPlugin(TwoFAConfig{Store: twofa}), passkeyPlugin)
	ensureSchemas(t, twofa)

	id := seedUser(t, users, "export-wiring@example.com", "password123").GetID()
	okErr(t, users.MarkEmailVerified(ctx, id))
	okErr(t, users.SetUserName(ctx, id, "Ada"))
	seedAccountRows(t, users, sessions, twofa, passkeys, id, "g-1", "g-2")

	app, dir := framework.NewApp(framework.WithDB(db)), t.TempDir()
	okErr(t, app.ExportData(ctx, dir, framework.WithExportPageSize(1)))
	tables := map[string]exportedAuthTable{
		"auth_users": {userTable, "id", 1}, "auth_sessions": {"sessions", "user_id", 1},
		"auth_twofa": {"user_twofa", "user_id", 1}, "users_oauth_links": {userTable + "_oauth_links", "user_id", 2},
		"auth_passkeys": {"passkeys", "user_id", 1},
	}
	assertExportedRows(t, dir, tables, id)
	if row := ndjsonRows(t, dir, "auth_users")[0]; row["name"] != "Ada" || (row["email_verified"] != true && row["email_verified"] != float64(1)) {
		t.Errorf("user row lost name or verified flag: %v", row)
	}
	assertAuthExportParity(t)
	restoreAndVerifyExport(t, app, db, dir, tables, users, twofa, id)
}

func restoreAndVerifyExport(t *testing.T, app *framework.App, db *sql.DB, dir string, tables map[string]exportedAuthTable, users *EntityUserStore, twofa *EntityTwoFAStore, id string) {
	t.Helper()
	ctx := context.Background()
	for _, m := range tables {
		pgExec(t, db, `DELETE FROM "`+m.table+`"`)
	}
	okErr(t, app.ImportData(ctx, dir))
	if st, err := twofa.GetTwoFA(ctx, id); err != nil || st == nil || !st.Enabled {
		t.Errorf("2FA after restore = %+v, %v", st, err)
	}
	if lu, err := users.FindByOAuth(ctx, "google", "g-1"); err != nil || lu == nil || lu.GetID() != id {
		t.Errorf("OAuth link after restore = %v, %v", lu, err)
	}
	if ok, err := users.IsEmailVerified(ctx, id); err != nil || !ok {
		t.Errorf("email verified after restore = %v, %v", ok, err)
	}
}

func assertExportedRows(t *testing.T, dir string, tables map[string]exportedAuthTable, id string) {
	t.Helper()
	for name, m := range tables {
		rows := ndjsonRows(t, dir, name)
		if len(rows) != m.rows {
			t.Errorf("%s holds %d row(s), want %d: %v", name, len(rows), m.rows, rows)
		}
		for _, r := range rows {
			if r[m.col] != id {
				t.Errorf("%s row %v does not name %s", name, r, id)
			}
		}
	}
}
