package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/internal/scrubtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

// recordingSink is a thread-safe AuditSink shared across auth tests.
type recordingSink struct {
	mu     sync.Mutex
	events []SecurityEvent
}

func (s *recordingSink) SecurityEvent(_ context.Context, ev SecurityEvent) {
	s.mu.Lock()
	s.events = append(s.events, ev)
	s.mu.Unlock()
}

func (s *recordingSink) snapshot() []SecurityEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.events)
}

func (s *recordingSink) kinds() []string {
	evs := s.snapshot()
	out := make([]string, len(evs))
	for i, e := range evs {
		out[i] = e.Kind
	}
	return out
}

func (s *recordingSink) findByKind(kind string) *SecurityEvent {
	for _, e := range s.snapshot() {
		if e.Kind == kind {
			ev := e
			return &ev
		}
	}
	return nil
}

func (s *recordingSink) findByKindAll(kind string) []SecurityEvent {
	var out []SecurityEvent
	for _, e := range s.snapshot() {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

type auditFixture struct {
	mgr      *AuthManager
	store    *userStoreWithPassword
	router   *router.Router
	rec      *recordingSink
	pwSender *stubEmailSender
	mlSender *mockEmailSender
}

func buildAuditManager(t *testing.T, sink AuditSink) (*AuthManager, *userStoreWithPassword, *router.Router, *stubEmailSender, *mockEmailSender) {
	t.Helper()
	store := newUserStoreWithPassword()
	pwSender, mlSender := &stubEmailSender{}, &mockEmailSender{}
	rig := newAuthRig(t,
		rigUserStore(store),
		rigConfig(func(c *AuthConfig) {
			c.SessionTTL, c.SessionCookie, c.AuditSink = time.Hour, "session_id", sink
		}),
		rigPlugins(
			NewCorePlugin().WithTwoFactorURL("/login/2fa"),
			NewTwoFAPlugin(TwoFAConfig{}),
			NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "http://localhost", TokenTTL: time.Hour, EmailSender: pwSender}),
			NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "http://localhost", OnSuccessURL: "/", TokenTTL: time.Hour, EmailSender: mlSender, TwoFactorURL: "/login/2fa"}),
		),
	)
	return rig.mgr, store, rig.router, pwSender, mlSender
}

func auditHarness(t *testing.T) *auditFixture {
	t.Helper()
	rec := &recordingSink{}
	mgr, store, r, pw, ml := buildAuditManager(t, rec)
	return &auditFixture{mgr: mgr, store: store, router: r, rec: rec, pwSender: pw, mlSender: ml}
}

func (f *auditFixture) seedUser(t *testing.T, id, email, password string) {
	t.Helper()
	hash, err := HashPassword(password)
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	e := &storeEntry{user: &BasicUser{ID: id, Email: email, Roles: []string{"user"}}, hash: hash}
	f.store.users[email], f.store.byID[id] = e, e
}

type cookieJar struct{ cookies []*http.Cookie }

func (j *cookieJar) do(r *router.Router, method, path string, body any, remote string) *httptest.ResponseRecorder {
	var opts []reqOption
	if remote != "" {
		opts = append(opts, withRemoteAddr(remote))
	}
	opts = append(opts, withCookies(j.cookies...))
	var rec *httptest.ResponseRecorder
	if body != nil {
		rec = serveJSON(r, method, path, body, opts...)
	} else {
		rec = serveReq(r, method, path, nil, opts...)
	}
	j.cookies = append(j.cookies, rec.Result().Cookies()...)
	return rec
}

func (j *cookieJar) sessionCookieValue() string {
	for _, v := range slices.Backward(j.cookies) {
		if v.Name == "session_id" && v.Value != "" {
			return v.Value
		}
	}
	return ""
}

func mustStatus(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	wantCode(t, rec, want)
}

func requireAuditEvent(t *testing.T, rec *recordingSink, kind string) *SecurityEvent {
	t.Helper()
	ev := rec.findByKind(kind)
	if ev == nil {
		t.Fatalf("no %s; got %v", kind, rec.kinds())
	}
	return ev
}

func sinkHasEvent(c *capturingSink, kind string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, ev := range c.events {
		if ev.Kind == kind {
			return true
		}
	}
	return false
}

func sinkEventKinds(c *capturingSink) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	kinds := make([]string, 0, len(c.events))
	for _, ev := range c.events {
		kinds = append(kinds, ev.Kind)
	}
	return strings.Join(kinds, ", ")
}

func newTestSQLAuditSink(t *testing.T, table string) (*sql.DB, AuditSink) {
	t.Helper()
	db := sqltest.OpenMemory(t)
	sink, err := NewSQLAuditSink(db, table)
	okErr(t, err)
	return db, sink
}

// ─── core auth audit events ─────────────────────────────────────────────────

func TestAudit_LoginSuccess(t *testing.T) {
	f := auditHarness(t)
	f.seedUser(t, "u-login", "login@example.com", "supersecret1")
	rec := (&cookieJar{}).do(f.router, http.MethodPost, "/auth/login",
		map[string]string{"email": "login@example.com", "password": "supersecret1"}, "203.0.113.9:5555")
	wantCode(t, rec, http.StatusOK)
	ev := requireAuditEvent(t, f.rec, "login.succeeded")
	if ev.UserID != "u-login" || ev.Email != "login@example.com" || ev.Remote != "203.0.113.9" {
		t.Errorf("login.succeeded = %+v", ev)
	}
}

func TestAudit_LoginFailedWrongPassword(t *testing.T) {
	f := auditHarness(t)
	f.seedUser(t, "u-wp", "wp@example.com", "correctpw1")
	rec := (&cookieJar{}).do(f.router, http.MethodPost, "/auth/login",
		map[string]string{"email": "wp@example.com", "password": "WRONGpassword1"}, "")
	wantCode(t, rec, http.StatusUnauthorized)
	ev := requireAuditEvent(t, f.rec, "login.failed")
	if ev.UserID != "u-wp" || ev.Meta["reason"] != "bad_credentials" {
		t.Errorf("login.failed = %+v", ev)
	}
}

func TestAudit_LoginFailedUnknownEmail(t *testing.T) {
	f := auditHarness(t)
	rec := (&cookieJar{}).do(f.router, http.MethodPost, "/auth/login",
		map[string]string{"email": "nobody@example.com", "password": "anypassword1"}, "")
	wantCode(t, rec, http.StatusUnauthorized)
	ev := requireAuditEvent(t, f.rec, "login.failed")
	if ev.UserID != "" || ev.Meta["reason"] != "bad_credentials" {
		t.Errorf("login.failed = %+v", ev)
	}
}

func TestAudit_LogoutRevokesSession(t *testing.T) {
	f := auditHarness(t)
	f.seedUser(t, "u-out", "out@example.com", "supersecret1")
	jar := &cookieJar{}
	jar.do(f.router, http.MethodPost, "/auth/login", map[string]string{"email": "out@example.com", "password": "supersecret1"}, "")
	wantCode(t, jar.do(f.router, http.MethodPost, "/auth/logout", nil, ""), http.StatusNoContent)
	ev := requireAuditEvent(t, f.rec, "session.revoked")
	if ev.UserID != "u-out" || ev.Meta["reason"] != "logout" {
		t.Errorf("session.revoked = %+v", ev)
	}
}

func TestAudit_RegisterSucceeded(t *testing.T) {
	f := auditHarness(t)
	rec := (&cookieJar{}).do(f.router, http.MethodPost, "/auth/register",
		map[string]string{"email": "new@example.com", "password": "newpassword1"}, "")
	wantCode(t, rec, http.StatusAccepted)
	ev := requireAuditEvent(t, f.rec, "register.succeeded")
	if ev.Email != "new@example.com" || ev.UserID == "" {
		t.Errorf("register.succeeded = %+v", ev)
	}
}

func TestAudit_TwoFALifecycle(t *testing.T) {
	f := auditHarness(t)
	f.seedUser(t, "u-2fa", "2fa@example.com", "supersecret1")
	jar := &cookieJar{}
	jar.do(f.router, http.MethodPost, "/auth/login", map[string]string{"email": "2fa@example.com", "password": "supersecret1"}, "")
	enroll := jar.do(f.router, http.MethodPost, "/auth/2fa/enroll", nil, "")
	wantCode(t, enroll, http.StatusOK)
	secret := decodeJSONMap(t, enroll)["secret"].(string)
	step := uint64(time.Now().Unix()) / 30
	jar.do(f.router, http.MethodPost, "/auth/2fa/verify", map[string]string{"code": GenerateTOTP(secret, step)}, "")
	jar.do(f.router, http.MethodPost, "/auth/2fa/challenge", map[string]string{"code": GenerateTOTP(secret, step)}, "")
	wantCode(t, jar.do(f.router, http.MethodPost, "/auth/2fa/challenge", map[string]string{"code": "000000"}, ""), http.StatusUnauthorized)
	jar.do(f.router, http.MethodPost, "/auth/2fa/disable", nil, "")

	got := f.rec.kinds()
	want := []string{"login.succeeded", "2fa.enrolled", "2fa.challenge_succeeded", "2fa.challenge_failed", "2fa.disabled"}
	if len(got) < len(want) || !slices.Equal(got[:len(want)], want) {
		t.Fatalf("events = %v, want prefix %v", got, want)
	}
}

func TestAudit_PasswordResetFlow(t *testing.T) {
	f := auditHarness(t)
	f.seedUser(t, "u-reset", "reset@example.com", "oldpassword1")
	jar := &cookieJar{}
	jar.do(f.router, http.MethodPost, "/auth/forgot-password", map[string]string{"email": "reset@example.com"}, "")
	_, knownBody := f.pwSender.snapshot()
	jar.do(f.router, http.MethodPost, "/auth/forgot-password", map[string]string{"email": "ghost@example.com"}, "")

	reqs := f.rec.findByKindAll("password.reset_requested")
	if len(reqs) != 2 {
		t.Fatalf("expected 2 reset_requested, got %d (%v)", len(reqs), f.rec.kinds())
	}
	var known, unknown *SecurityEvent
	for i := range reqs {
		if reqs[i].UserID != "" {
			known = &reqs[i]
		} else {
			unknown = &reqs[i]
		}
	}
	if known == nil || known.UserID != "u-reset" || unknown == nil || unknown.Email != "ghost@example.com" {
		t.Errorf("reset_requested events: known=%+v unknown=%+v", known, unknown)
	}
	tok := extractTokenFromBody(knownBody)
	if tok == "" {
		t.Fatalf("no reset token in email body: %q", knownBody)
	}
	wantCode(t, jar.do(f.router, http.MethodPost, "/auth/reset-password", map[string]string{"token": tok, "password": "brandnewpw1"}, ""), http.StatusOK)
	if ev := f.rec.findByKind("password.reset_completed"); ev == nil || ev.UserID != "u-reset" {
		t.Errorf("reset_completed = %+v", ev)
	}
	if rev := requireAuditEvent(t, f.rec, "session.revoked"); rev.Meta["reason"] != "password_reset" {
		t.Errorf("reason = %q, want password_reset", rev.Meta["reason"])
	}
}

func TestAudit_MagicLinkFlow(t *testing.T) {
	f := auditHarness(t)
	wantCode(t, (&cookieJar{}).do(f.router, http.MethodPost, "/auth/magic-link/send", map[string]string{"email": "magic@example.com"}, ""), http.StatusOK)
	if ev := f.rec.findByKind("magiclink.requested"); ev == nil || ev.Email != "magic@example.com" {
		t.Errorf("magiclink.requested = %+v", ev)
	}
	tok := extractTokenFromBody(f.mlSender.lastURL)
	if tok == "" {
		t.Fatalf("no token in magic link URL: %q", f.mlSender.lastURL)
	}
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, magicConfirmReq(tok))
	wantCode(t, rec, http.StatusFound)
	if ev := requireAuditEvent(t, f.rec, "magiclink.consumed"); ev.Email != "magic@example.com" {
		t.Errorf("consumed Email = %q, want magic@example.com", ev.Email)
	}
}

func TestAudit_NilSinkNoPanic(t *testing.T) {
	rig := newAuthRig(t, rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa")))
	rig.seedUser("nil@example.com", "supersecret1")
	wantCode(t, rig.postJSON("/auth/login", map[string]string{"email": "nil@example.com", "password": "supersecret1"}), http.StatusOK)
}

func TestAudit_PanickingSinkRecovered(t *testing.T) {
	inner := &recordingSink{}
	panicSink := &recordingAuditSink{onEmit: func(ctx context.Context, ev SecurityEvent) {
		inner.SecurityEvent(ctx, ev)
		panic("synthetic sink failure")
	}}
	rig := newAuthRig(t, rigCore(), rigConfig(func(c *AuthConfig) { c.AuditSink = panicSink }))
	rig.seedUser("panic@example.com", "supersecret1")
	wantCode(t, rig.postJSON("/auth/login", map[string]string{"email": "panic@example.com", "password": "supersecret1"}), http.StatusOK)
	requireAuditEvent(t, inner, "login.succeeded")
}

func TestAudit_NoSecretsLeak(t *testing.T) {
	f := auditHarness(t)
	const loginPw, resetPw, userEmail = "hunter2-XYZZY-leak", "freshpw-PLUGH-leak", "leak@example.com"
	f.seedUser(t, "u-leak", userEmail, loginPw)
	jar := &cookieJar{}
	jar.do(f.router, http.MethodPost, "/auth/login", map[string]string{"email": userEmail, "password": loginPw}, "")
	sessionToken := jar.sessionCookieValue()
	if sessionToken == "" {
		t.Fatal("no session cookie captured")
	}
	totpSecret := decodeJSONMap(t, jar.do(f.router, http.MethodPost, "/auth/2fa/enroll", nil, ""))["secret"].(string)
	verify := jar.do(f.router, http.MethodPost, "/auth/2fa/verify", map[string]string{"code": GenerateTOTP(totpSecret, uint64(time.Now().Unix())/30)}, "")
	jar.do(f.router, http.MethodPost, "/auth/forgot-password", map[string]string{"email": userEmail}, "")
	_, emailBody := f.pwSender.snapshot()
	resetTok := extractTokenFromBody(emailBody)
	jar.do(f.router, http.MethodPost, "/auth/reset-password", map[string]string{"token": resetTok, "password": resetPw}, "")

	secrets := []string{loginPw, resetPw, sessionToken, totpSecret, resetTok}
	if codes, _ := decodeJSONMap(t, verify)["backup_codes"].([]any); len(codes) > 0 {
		for _, c := range codes {
			if s, ok := c.(string); ok {
				secrets = append(secrets, s)
			}
		}
	}
	assertNoSecretInEvents(t, f.rec.snapshot(), secrets)
}

func assertNoSecretInEvents(t *testing.T, events []SecurityEvent, secrets []string) {
	t.Helper()
	for i, ev := range events {
		b, err := json.Marshal(ev)
		if err != nil {
			t.Fatalf("marshal event %d: %v", i, err)
		}
		for _, secret := range secrets {
			if secret != "" && strings.Contains(string(b), secret) {
				t.Errorf("SECRET LEAK: %q found in event %d (%s): %s", secret, i, ev.Kind, b)
			}
		}
	}
}

func TestSQLAuditSink_WritesRow(t *testing.T) {
	db, sink := newTestSQLAuditSink(t, "")
	sink.SecurityEvent(context.Background(), SecurityEvent{
		Kind: "login.failed", UserID: "u-sql", Email: "sql@example.com",
		Remote: "198.51.100.7", Meta: map[string]string{"reason": "bad_credentials"},
	})
	var entity, op, recordID, actorID, diff string
	if err := db.QueryRow(`SELECT entity, op, record_id, actor_id, diff FROM audit_log LIMIT 1`).Scan(&entity, &op, &recordID, &actorID, &diff); err != nil {
		t.Fatalf("scan audit row: %v", err)
	}
	if entity != "auth" || op != "login.failed" || recordID != "u-sql" || actorID != "u-sql" {
		t.Errorf("row = (%q, %q, %q, %q)", entity, op, recordID, actorID)
	}
	var d map[string]any
	if err := json.Unmarshal([]byte(diff), &d); err != nil {
		t.Fatalf("diff decode: %v", err)
	}
	if d["email"] != "sql@example.com" || d["remote"] != "198.51.100.7" || d["reason"] != "bad_credentials" {
		t.Errorf("diff = %v", d)
	}
}

func TestSQLAuditSink_EmptyUserIDRecordDash(t *testing.T) {
	db, sink := newTestSQLAuditSink(t, "audit_log")
	sink.SecurityEvent(context.Background(), SecurityEvent{Kind: "login.failed", Email: "ghost@example.com"})
	var recordID string
	if err := db.QueryRow(`SELECT record_id FROM audit_log LIMIT 1`).Scan(&recordID); err != nil {
		t.Fatalf("scan: %v", err)
	}
	if recordID != "-" {
		t.Errorf("record_id = %q, want '-' for empty UserID", recordID)
	}
}

func TestAudit_OAuthLinkedLoginRefused(t *testing.T) {
	mountOAuth := func(store UserStore, info *OAuth2UserInfo) (*authRig, *recordingSink) {
		rec := &recordingSink{}
		rig := newAuthRig(t,
			rigUserStore(store),
			rigConfig(func(c *AuthConfig) { c.AuditSink = rec }),
			rigPlugins(NewOAuth2Plugin(OAuth2Config{
				Providers:   map[string]OAuth2Provider{"stub": &stubOAuthProvider{name: "stub", userInfo: info}},
				StateSecret: "test-secret-state-01",
			})),
		)
		return rig, rec
	}

	rig, rec := mountOAuth(newLinkingUserStore(), &OAuth2UserInfo{ID: "ext-1", Email: "first@example.com", Provider: "stub"})
	wantCode(t, runCallback(t, rig.mgr, rig.router, "stub"), http.StatusFound)
	if ev := requireAuditEvent(t, rec, "oauth.linked"); ev.Meta["provider"] != "stub" {
		t.Errorf("provider = %q", ev.Meta["provider"])
	}
	wantCode(t, runCallback(t, rig.mgr, rig.router, "stub"), http.StatusFound)
	requireAuditEvent(t, rec, "oauth.login")

	store2 := newLinkingUserStore()
	store2.preExistingUser("victim@example.com")
	rig2, rec2 := mountOAuth(store2, &OAuth2UserInfo{ID: "attacker-id", Email: "victim@example.com", Provider: "stub", EmailVerified: true})
	wantCode(t, runCallback(t, rig2.mgr, rig2.router, "stub"), http.StatusConflict)
	if ev := requireAuditEvent(t, rec2, "oauth.refused"); ev.Meta["reason"] != "link_conflict" {
		t.Errorf("reason = %q", ev.Meta["reason"])
	}
}

// ─── panic scrubbing ────────────────────────────────────────────────────────

const redAuditPayload = "boom \x1b]0;pwned \u202e and \u009bCSI"

func assertPanicScrubbed(t *testing.T, sink *scrubtest.Sink, tag string, wantSubstrs ...string) {
	t.Helper()
	got := sink.Get("panic")
	if got == "" {
		t.Fatalf("setup broken: panic never reached slog sink (attrs=%v)", sink.Attrs())
	}
	for _, bad := range []string{"\x1b", "\u202e", "\u009b"} {
		if strings.Contains(got, bad) {
			t.Errorf("SECURITY: [%s] recovered panic value reached slog unscrubbed: raw %q in %q", tag, bad, got)
		}
	}
	for _, sub := range wantSubstrs {
		if !strings.Contains(got, sub) {
			t.Errorf("SECURITY: [%s] positive control: visible panic text %q lost in %q", tag, sub, got)
		}
	}
}

func TestAuthAuditRedPanicScrubbed(t *testing.T) {
	sink := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, sink)
	panicSink := &recordingAuditSink{onEmit: func(context.Context, SecurityEvent) { panic(redAuditPayload) }}
	rig := newAuthRig(t, rigCore(), rigConfig(func(c *AuthConfig) { c.AuditSink = panicSink }))
	rig.mgr.emitSecurity(context.Background(), SecurityEvent{Kind: "login.succeeded", UserID: "u-red"})
	assertPanicScrubbed(t, sink, "auth-audit-panic-scrub", "boom", "pwned")
}

func TestMagicLinkReaperPanicScrubbed(t *testing.T) {
	sink := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, sink)
	ts := newHookTokenStore()
	ts.onCleanup = func(context.Context) (int, error) { panic(redAuditPayload) }
	(&MagicLinkPlugin{tokenStore: ts}).reapExpiredTokens()
	assertPanicScrubbed(t, sink, "auth-reaper-panic-scrub", "boom")
}

// ─── identity mutation audit coverage ───────────────────────────────────────

func TestVerifyEmailAuditsMutation(t *testing.T) {
	sink, mailer := &capturingSink{}, &recordingMailer{}
	rig := newAuthRig(t, rigProd(), rigCore(),
		rigConfig(func(c *AuthConfig) { c.AuditSink = sink }),
		rigPlugins(NewEmailVerificationPlugin(EmailVerificationConfig{BaseURL: "http://localhost", EmailSender: mailer})),
	)
	u := rig.seedUser("alice@example.com", "password123")
	ck := rig.loginCookie("alice@example.com", "password123")
	wantCode(t, rig.postJSON("/auth/send-verification", nil, withCookie(ck)), http.StatusOK)
	tok := extractTokenFromBody(mailer.last().Body)
	if tok == "" {
		t.Fatalf("no token in verification email body: %q", mailer.last().Body)
	}
	wantCode(t, rig.get("/auth/verify-email?token="+tok, withCookie(ck)), http.StatusOK)
	if ok, _ := rig.users.IsEmailVerified(context.Background(), u.GetID()); !ok {
		t.Fatal("mutation did not land: user not marked verified")
	}
	if !sinkHasEvent(sink, "email.verified") {
		t.Errorf("SECURITY: [audit-gap] MarkEmailVerified emitted no email.verified event (got [%s])", sinkEventKinds(sink))
	}
}

func TestOauthUnlinkAuditsMutation(t *testing.T) {
	sink := &capturingSink{}
	rig := newAuthRig(t, rigProd(), rigCore(),
		rigConfig(func(c *AuthConfig) { c.AuditSink = sink }),
		rigPlugins(NewAccountsPlugin()),
	)
	u := rig.seedUser("alice@example.com", "password123")
	ctx := context.Background()
	for _, l := range [][2]string{{"google", "g-1"}, {"github", "gh-1"}} {
		if err := rig.users.LinkOAuth(ctx, u.GetID(), l[0], l[1]); err != nil {
			t.Fatalf("LinkOAuth %s: %v", l[0], err)
		}
	}
	_, ck := rig.mintSession(u.GetID())
	wantCode(t, rig.delete("/auth/unlink/google", withCookie(ck)), http.StatusOK)
	if accts, err := rig.users.ListAccounts(ctx, u.GetID()); err != nil || len(accts) != 1 {
		t.Fatalf("accounts after unlink = %v (err %v)", accts, err)
	}
	if !sinkHasEvent(sink, "oauth.unlinked") {
		t.Errorf("SECURITY: [audit-gap] OAuth unlink emitted no oauth.unlinked event (got [%s])", sinkEventKinds(sink))
	}
}

func TestSetUserRolesAuditsMutation(t *testing.T) {
	sink := &capturingSink{}
	rig := newAuthRig(t, rigProd(), rigCore(), rigConfig(func(c *AuthConfig) { c.AuditSink = sink }))
	u := rig.seedUser("alice@example.com", "password123")
	if err := rig.mgr.SetUserRoles(context.Background(), u.GetID(), []string{"admin"}); err != nil {
		t.Fatalf("SetUserRoles: %v", err)
	}
	after, err := rig.users.FindByID(context.Background(), u.GetID())
	if err != nil || len(after.GetRoles()) != 1 || after.GetRoles()[0] != "admin" {
		t.Fatalf("roles after SetUserRoles = %v (err %v)", after, err)
	}
	if !sinkHasEvent(sink, "roles.updated") {
		t.Errorf("SECURITY: [audit-gap] SetUserRoles emitted no roles.updated event (got [%s])", sinkEventKinds(sink))
	}
}

// ─── audit settlement, context isolation & address redaction ────────────────

type cancelAfterRoles struct {
	*EntityUserStore
	cancel context.CancelFunc
}

func (c cancelAfterRoles) UpdateRoles(ctx context.Context, id string, roles []string) error {
	err := c.EntityUserStore.UpdateRoles(ctx, id, roles)
	c.cancel()
	return err
}

func TestAuditRowSurvivesCancelledRequest(t *testing.T) {
	ctx := context.Background()
	db, sink := newTestSQLAuditSink(t, "")
	users := NewEntityUserStore(db, "users")
	if err := users.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	reqCtx, cancel := context.WithCancel(ctx)
	mgr := New(AuthConfig{JWTSecret: "x", DevMode: true, UserStore: cancelAfterRoles{users, cancel}, AuditSink: sink})
	u, err := users.CreateUser(ctx, "v@example.com", "h", []string{"user"})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.SetUserRoles(reqCtx, u.GetID(), []string{"admin"}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE op = 'roles.updated'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("SECURITY: privilege change committed with %d roles.updated audit rows, want 1", n)
	}
}

func TestAuditActorlessRowHoldsNoAddress(t *testing.T) {
	ctx := context.Background()
	db, sink := newTestSQLAuditSink(t, "")
	sink.SecurityEvent(ctx, SecurityEvent{Kind: "magiclink.requested", Email: "victim@example.com", Remote: "203.0.113.9"})
	sink.SecurityEvent(ctx, SecurityEvent{Kind: "login.succeeded", UserID: "u1", Email: "owner@example.com"})
	rows, err := db.Query(`SELECT op, diff FROM audit_log ORDER BY op`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var op string
		var diff sql.NullString
		if err := rows.Scan(&op, &diff); err != nil {
			t.Fatal(err)
		}
		if op == "magiclink.requested" && (strings.Contains(diff.String, "victim@example.com") || !strings.Contains(diff.String, hashedIdentifier("victim@example.com"))) {
			t.Errorf("actor-less row diff = %s, want email_hash and no address", diff.String)
		}
		if op == "login.succeeded" && !strings.Contains(diff.String, "owner@example.com") {
			t.Errorf("actor row lost its address: %s", diff.String)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestAuditCustomSinkContextBounded(t *testing.T) {
	var deadline, cancelled bool
	sink := &recordingAuditSink{onEmit: func(ctx context.Context, _ SecurityEvent) {
		_, deadline = ctx.Deadline()
		cancelled = ctx.Err() != nil
	}}
	mgr := New(AuthConfig{JWTSecret: "x", DevMode: true, AuditSink: sink})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	mgr.emitSecurity(ctx, SecurityEvent{Kind: "login.succeeded"})
	if cancelled || !deadline {
		t.Errorf("sink context: cancelled=%v deadline=%v, want not cancelled with deadline", cancelled, deadline)
	}
}

type cancelAfterFind struct {
	APITokenStore
	cancel context.CancelFunc
}

func (c cancelAfterFind) FindByHash(ctx context.Context, hash string) (*APIToken, error) {
	tok, err := c.APITokenStore.FindByHash(ctx, hash)
	c.cancel()
	return tok, err
}

func TestTokenAuditGoesThroughDeliverAudit(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	var called, deadline, cancelled bool
	sink := &recordingAuditSink{onEmit: func(ctx context.Context, _ SecurityEvent) {
		called = true
		_, deadline = ctx.Deadline()
		cancelled = ctx.Err() != nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	h := TokenMiddleware(&staticUserStore{byID: map[string]User{}}, nil, cancelAfterFind{ts, cancel}, WithTokenAudit(sink))(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}),
	)
	h.ServeHTTP(httptest.NewRecorder(), bearerRequest(http.MethodGet, "/x", "gfsk_"+strings.Repeat("0", 40), "").WithContext(ctx))
	if !called || cancelled || !deadline {
		t.Errorf("token audit context: called=%v cancelled=%v deadline=%v", called, cancelled, deadline)
	}
}

func TestAuditEmailHashIsCanonical(t *testing.T) {
	db, sink := newTestSQLAuditSink(t, "")
	sink.SecurityEvent(context.Background(), SecurityEvent{Kind: "magiclink.requested", Email: "  Victim@Example.COM "})
	var diff string
	if err := db.QueryRow(`SELECT diff FROM audit_log`).Scan(&diff); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diff, hashedIdentifier("victim@example.com")) {
		t.Errorf("email_hash of non-canonical spelling = %s, want canonical digest", diff)
	}
}

type rewritingSink struct{ next AuditSink }

func (s rewritingSink) SecurityEvent(ctx context.Context, ev SecurityEvent) {
	ev.Email = "Support@Example.com"
	s.next.SecurityEvent(ctx, ev)
}

func TestAuditDigestFollowsTheManagersFold(t *testing.T) {
	for name, c := range map[string]struct {
		wrap func(AuditSink) AuditSink
		want string
	}{
		"manager's fold kept":      {func(s AuditSink) AuditSink { return s }, "Mixed@Example.com"},
		"rewritten by the wrapper": {func(s AuditSink) AuditSink { return rewritingSink{s} }, "support@example.com"},
	} {
		db, sink := newTestSQLAuditSink(t, "")
		keepCase := func(s string) (string, error) { return strings.TrimSpace(s), nil }
		rig := newAuthRig(t, rigConfig(func(cfg *AuthConfig) {
			cfg.CanonicalizeEmail, cfg.AuditSink = keepCase, c.wrap(sink)
		}))
		rig.mgr.emitSecurity(context.Background(), SecurityEvent{Kind: "magiclink.requested", Email: " Mixed@Example.com "})
		var diff string
		if err := db.QueryRow(`SELECT diff FROM audit_log`).Scan(&diff); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(diff, hashedIdentifier(c.want)) {
			t.Errorf("%s: email_hash in %s, want digest of %q", name, diff, c.want)
		}
	}
}

func TestAuditEventKeepsNoSecondAddress(t *testing.T) {
	sink := &recordingSink{}
	rig := newAuthRig(t, rigConfig(func(c *AuthConfig) { c.AuditSink = sink }))
	rig.mgr.emitSecurity(context.Background(), SecurityEvent{Kind: "magiclink.requested", Email: "victim@example.com"})
	ev := requireAuditEvent(t, sink, "magiclink.requested")
	ev.Email = ""
	if s := fmt.Sprintf("%+v", *ev); strings.Contains(s, "victim@example.com") {
		t.Fatalf("a cleared event still prints the address: %s", s)
	}
}

// ─── audit-log.md vocabulary sync ───────────────────────────────────────────

var eventKind = regexp.MustCompile(`^[a-z0-9_]+\.[a-z0-9_]+$`)

//gofastr:test-reads /framework/docs/content/audit-log.md
func TestAuditLogDocListsEveryEventKind(t *testing.T) {
	emitted := emittedEventKinds(t)
	if len(emitted) < 30 {
		t.Fatalf("found %d event kinds in the package; the scan no longer sees them", len(emitted))
	}
	listed := listedEventKinds(t)
	for k := range listed {
		if emitted[k] == "" {
			t.Errorf("audit-log.md lists `%s`, which nothing in this package emits", k)
		}
	}
	for k, file := range emitted {
		if !listed[k] {
			t.Errorf("%s emits %q, which audit-log.md's event table does not list", file, k)
		}
	}
}

func emittedEventKinds(t *testing.T) map[string]string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				s, _ := strconv.Unquote(lit.Value)
				if eventKind.MatchString(s) && !strings.HasPrefix(s, "auth.") && !strings.HasPrefix(s, "webauthn.") {
					kinds[s] = name
				}
			}
			return true
		})
	}
	return kinds
}

func listedEventKinds(t *testing.T) map[string]bool {
	t.Helper()
	doc, err := os.ReadFile("../../framework/docs/content/audit-log.md")
	if err != nil {
		t.Fatal(err)
	}
	_, table, ok := strings.Cut(string(doc), "| Area | Events |")
	table, _, ended := strings.Cut(table, "\n\n")
	if !ok || !ended {
		t.Fatal("audit-log.md has no event table")
	}
	kinds := map[string]bool{}
	for _, m := range regexp.MustCompile("`([^`]+)`").FindAllStringSubmatch(table, -1) {
		kinds[m[1]] = true
	}
	return kinds
}
