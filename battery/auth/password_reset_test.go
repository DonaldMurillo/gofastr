package auth

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

// ─── shared helpers & harness for password reset ────────────────────────────

type countingResetTokenStore struct {
	inner     MagicLinkTokenStore
	creations int
}

func (s *countingResetTokenStore) CreateToken(ctx context.Context, email string, ttl time.Duration) (string, error) {
	s.creations++
	return s.inner.CreateToken(ctx, email, ttl)
}
func (s *countingResetTokenStore) RedeemToken(ctx context.Context, token string) (string, error) {
	return s.inner.RedeemToken(ctx, token)
}
func (s *countingResetTokenStore) Cleanup(ctx context.Context) (int, error) {
	return s.inner.Cleanup(ctx)
}

func postForm(r http.Handler, path string, form url.Values, referer string) *httptest.ResponseRecorder {
	var opts []reqOption
	if referer != "" {
		opts = append(opts, withReferer(referer))
	}
	return serveForm(r, path, form, opts...)
}

type resetRig struct {
	*authRig
	store  *hookPasswordUserStore
	sentCh chan sentMail
	user   User
}

func newResetRig(t *testing.T, email string, cfgMod func(*AuthConfig), prMod func(*PasswordResetConfig), extra ...AuthPlugin) *resetRig {
	t.Helper()
	store := newHookPasswordUserStore()
	sentCh := make(chan sentMail, 8)
	mailer := &recordingMailer{onSend: func(_ context.Context, to, body string) error {
		sentCh <- sentMail{To: to, Body: body}
		return nil
	}}
	prCfg := PasswordResetConfig{BaseURL: "http://localhost", TokenTTL: time.Hour, EmailSender: mailer}
	if prMod != nil {
		prMod(&prCfg)
	}
	plugins := append([]AuthPlugin{NewCorePlugin(), NewPasswordResetPlugin(prCfg)}, extra...)
	rig := newAuthRig(t, rigUserStore(store), rigPlugins(plugins...), rigConfig(func(c *AuthConfig) {
		c.SessionTTL, c.SessionCookie = time.Hour, "session_id"
		if cfgMod != nil {
			cfgMod(c)
		}
	}))
	return &resetRig{authRig: rig, store: store, sentCh: sentCh, user: rig.seedUser(email, "oldpw123")}
}

func (rr *resetRig) waitMail(t *testing.T) sentMail {
	t.Helper()
	select {
	case m := <-rr.sentCh:
		return m
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for reset mail")
		return sentMail{}
	}
}

func (rr *resetRig) requestToken(t *testing.T, email string) string {
	t.Helper()
	wantCode(t, rr.postJSON("/auth/forgot-password", map[string]string{"email": email}), http.StatusOK)
	tok := extractTokenFromBody(rr.waitMail(t).Body)
	if tok == "" {
		t.Fatal("no token in reset email")
	}
	return tok
}

func (rr *resetRig) resetPW(tok, pw string) *httptest.ResponseRecorder {
	return rr.postJSON("/auth/reset-password", map[string]string{"token": tok, "password": pw})
}

// ─── reset sessions, tokens, siblings & parity ──────────────────────────────

func TestPasswordReset_RevokesExistingSessions(t *testing.T) {
	rr := newResetRig(t, "v@example.com", nil, nil)
	stolen, _ := rr.mintSession(rr.user.GetID())
	_ = mustOK(rr.sessions.Get(context.Background(), stolen.Token))(t)
	wantCode(t, rr.resetPW(rr.requestToken(t, "v@example.com"), "brandnewpw1"), http.StatusOK)
	if _, err := rr.sessions.Get(context.Background(), stolen.Token); err == nil {
		t.Fatal("stolen session still resolves after password reset")
	}
}

func TestPasswordReset_TokenSurvivesBadPassword(t *testing.T) {
	rr := newResetRig(t, "u@example.com", nil, nil)
	tok := rr.requestToken(t, "u@example.com")
	wantCode(t, rr.resetPW(tok, "short"), http.StatusBadRequest)
	wantCode(t, rr.resetPW(tok, "brandnewpw1"), http.StatusOK)
	if w := rr.resetPW(tok, "anotherpw12"); w.Code == http.StatusOK {
		t.Fatal("token replay succeeded after completion")
	}
}

func TestSessionStores_ImplementUserPurge(t *testing.T) {
	if _, ok := any((*MemorySessionStore)(nil)).(SessionUserPurger); !ok {
		t.Fatal("*MemorySessionStore must implement SessionUserPurger")
	}
	if _, ok := any((*EntitySessionStore)(nil)).(SessionUserPurger); !ok {
		t.Fatal("*EntitySessionStore must implement SessionUserPurger")
	}
}

func TestPasswordReset_KillsSiblingTokens(t *testing.T) {
	rr := newResetRig(t, "s@example.com", func(c *AuthConfig) {
		c.MailAddressRateLimit = &RateLimiterConfig{MaxAttempts: 100, Window: time.Minute}
	}, nil)
	leaked, fresh := rr.requestToken(t, "s@example.com"), rr.requestToken(t, "s@example.com")
	if leaked == fresh {
		t.Fatal("two forgot-password requests minted the same token")
	}
	wantCode(t, rr.resetPW(fresh, "firstnewpw1"), http.StatusOK)
	_, hashAfter, err := rr.store.FindByEmail(context.Background(), "s@example.com")
	mustNoErr(t, err)
	wantCode(t, rr.resetPW(leaked, "secondnewpw2"), http.StatusUnauthorized)
	if _, hashNow, _ := rr.store.FindByEmail(context.Background(), "s@example.com"); hashNow != hashAfter {
		t.Error("SECURITY: [reset-sibling-tokens] stale token changed password after reset")
	}
}

func TestForgotPasswordBranchWorkParity(t *testing.T) {
	tokens := &countingResetTokenStore{inner: NewMemoryMagicLinkTokenStore()}
	var sends atomic.Int64
	sent := make(chan struct{}, 4)
	mailer := &recordingMailer{onSend: func(context.Context, string, string) error {
		sends.Add(1)
		select {
		case sent <- struct{}{}:
		default:
		}
		return nil
	}}
	rr := newResetRig(t, "known@example.com", nil, func(c *PasswordResetConfig) { c.TokenStore, c.EmailSender = tokens, mailer })
	wantCode(t, rr.postJSON("/auth/forgot-password", map[string]string{"email": "known@example.com"}), http.StatusOK)
	select {
	case <-sent:
	case <-time.After(time.Second):
		t.Fatal("known reset email was not delivered")
	}
	knownMints, knownSends := tokens.creations, sends.Load()
	wantCode(t, rr.postJSON("/auth/forgot-password", map[string]string{"email": "nobody@example.com"}), http.StatusOK)
	unknownMints, unknownSends := tokens.creations-knownMints, sends.Load()-knownSends
	if unknownMints != knownMints {
		t.Errorf("SECURITY: [forgot-branch-parity] known=%d vs unknown=%d token-store ops", knownMints, unknownMints)
	}
	if unknownSends != 0 || knownSends == 0 {
		t.Errorf("SECURITY: [forgot-branch-parity] knownSends=%d unknownSends=%d", knownSends, unknownSends)
	}
}

// ─── async delivery, shutdown, queue backpressure, send logging ─────────────

func TestForgotPasswordReturnsBeforeEmailDelivery(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	mailer := &recordingMailer{onSend: func(ctx context.Context, _, _ string) error {
		close(started)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	rr := newResetRig(t, "known@example.com", nil, func(c *PasswordResetConfig) { c.EmailSender = mailer })
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- rr.postJSON("/auth/forgot-password", map[string]string{"email": "known@example.com"}) }()
	select {
	case w := <-done:
		wantCode(t, w, http.StatusOK)
	case <-time.After(500 * time.Millisecond):
		close(release)
		<-done
		t.Fatal("forgot-password waited for email provider")
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("reset email was not delivered")
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- rr.mgr.OnStop(stopCtx) }()
	select {
	case err := <-stopped:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("OnStop = %v, want DeadlineExceeded", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("OnStop hung on stuck send")
	}
	close(release)
}

func TestPasswordResetDeliveryRefusedAfterStop(t *testing.T) {
	mailer := &recordingMailer{}
	p := NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "http://localhost", EmailSender: mailer})
	mustNoErr(t, p.OnStop(context.Background()))
	p.queueResetEmail(context.Background(), "late@example.com", "http://localhost/reset")
	p.delivery.mu.Lock()
	started, queued := p.delivery.started, len(p.delivery.queue)
	p.delivery.mu.Unlock()
	if started || queued != 0 || mailer.count() != 0 {
		t.Fatalf("delivery after stop: started=%v queued=%d sends=%d", started, queued, mailer.count())
	}
}

func TestPasswordResetDeliveryDroppedWhenQueueFull(t *testing.T) {
	p := NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "http://localhost", EmailSender: &recordingMailer{}})
	p.delivery.queue, p.delivery.started = make(chan mailJob, 1), true
	p.delivery.ctx, p.delivery.cancel = context.WithCancel(context.Background())
	defer p.delivery.cancel()

	p.queueResetEmail(context.Background(), "a@example.com", "http://localhost/reset?a")
	done := make(chan struct{})
	go func() {
		p.queueResetEmail(context.Background(), "b@example.com", "http://localhost/reset?b")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		<-p.delivery.queue
		t.Fatal("queueResetEmail blocked on full delivery queue")
	}
	if len(p.delivery.queue) != 1 || (<-p.delivery.queue).emailHash != hashedIdentifier("a@example.com") {
		t.Fatal("delivery queue did not keep only the first request")
	}
}

type resetLogCapture struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	notify chan struct{}
}

func (c *resetLogCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	n, err := c.buf.Write(p)
	c.mu.Unlock()
	select {
	case c.notify <- struct{}{}:
	default:
	}
	return n, err
}

func (c *resetLogCapture) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

func TestReset_FailingSenderIsLogged(t *testing.T) {
	capture := &resetLogCapture{notify: make(chan struct{}, 4)}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(capture, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	rr := newResetRig(t, "rl@example.com", nil, func(c *PasswordResetConfig) {
		c.EmailSender = &recordingMailer{sendErr: errors.New("smtp delivery down")}
	})
	wantCode(t, rr.postJSON("/auth/forgot-password", map[string]string{"email": "rl@example.com"}), http.StatusOK)
	deadline := time.After(time.Second)
	for !strings.Contains(capture.String(), "password-reset email send failed") {
		select {
		case <-capture.notify:
		case <-deadline:
			t.Fatalf("failing sender not logged; got: %q", capture.String())
		}
	}
}

// ─── HTML reset forms & LinkPath validation ─────────────────────────────────

func TestPasswordResetHTMLForms(t *testing.T) {
	rr := newResetRig(t, "a@example.com", nil, func(c *PasswordResetConfig) { c.LinkPath = "/reset-password" })
	for _, addr := range []string{"a@example.com", "nobody@example.com"} {
		w := postForm(rr.router, "/auth/forgot-password", url.Values{"email": {addr}, "next": {"/forgot-password?sent=1"}}, "")
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/forgot-password?sent=1" {
			t.Fatalf("forgot form for %s: %d Location=%q", addr, w.Code, w.Header().Get("Location"))
		}
	}
	body := rr.waitMail(t).Body
	if !strings.Contains(body, "http://localhost/reset-password?token=") {
		t.Fatalf("mail does not link to LinkPath: %q", body)
	}
	tok := extractTokenFromBody(body)
	bad := postForm(rr.router, "/auth/reset-password", url.Values{"token": {"nope"}, "password": {"brandnewpw1"}}, "http://example.com/reset-password?token=nope")
	if bad.Code != http.StatusSeeOther || !strings.HasPrefix(bad.Header().Get("Location"), "/reset-password?error=") {
		t.Errorf("bad token: %d Location=%q", bad.Code, bad.Header().Get("Location"))
	}
	ok := postForm(rr.router, "/auth/reset-password", url.Values{"token": {tok}, "password": {"brandnewpw1"}, "next": {"/login?reset=1"}}, "")
	if ok.Code != http.StatusSeeOther || ok.Header().Get("Location") != "/login?reset=1" || !verifyPassword("brandnewpw1", rr.store.users["a@example.com"].hash) {
		t.Fatalf("reset form failed: %d Location=%q", ok.Code, ok.Header().Get("Location"))
	}
}

func TestPasswordResetLinkPathMustBeAPath(t *testing.T) {
	for _, bad := range []string{"https://evil.example/r", "//evil.example/r", "/r?x=1", "reset"} {
		mgr := New(AuthConfig{UserStore: newHookPasswordUserStore(), DevMode: true})
		mgr.Use(NewCorePlugin())
		mgr.Use(NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "http://localhost", LinkPath: bad}))
		if err := mgr.Init(nil); err == nil {
			t.Errorf("LinkPath %q was accepted", bad)
		}
	}
}

// ─── purge failures, API token revocation, OAuth unlink on reset ────────────

func TestResetPurgeFailStillRevokes(t *testing.T) {
	f := newPasskeyFixture(t)
	f.enrol(t, "u-alice")
	stolen := f.session(t, "u-alice")
	f.pk.store = failingPurgeStore{f.pk.store}
	wantCode(t, f.do(t, "POST", "/forgot-password", "", map[string]string{"email": "alice@example.com"}), http.StatusOK)
	_, mail := f.mail.snapshot()
	wantCode(t, f.do(t, "POST", "/reset-password", "", map[string]string{"token": extractTokenFromBody(mail), "password": "brandnewpw1"}), http.StatusInternalServerError)
	if sess, err := f.mgr.SessionStore().Get(context.Background(), stolen); err == nil && sess != nil {
		t.Fatal("session survived failed passkey purge")
	}
}

func TestResetFailsIfSiblingPurgeFails(t *testing.T) {
	mintPair := func(t *testing.T, store MagicLinkTokenStore) (*purgeHarness, string, string) {
		t.Helper()
		h := newPurgeHarness(t, "m@example.com", nil)
		h.reset.store = store
		return h, mustOK(createPurposeToken(context.Background(), store, purposeReset, h.user.ID, time.Hour))(t),
			mustOK(createPurposeToken(context.Background(), store, purposeReset, h.user.ID, time.Hour))(t)
	}
	t.Run("store purges", func(t *testing.T) {
		h, stale, used := mintPair(t, NewMemoryMagicLinkTokenStore())
		if code := h.post(t, "/auth/reset-password", map[string]string{"token": used, "password": "brandnewpw1"}, ""); code != http.StatusOK {
			t.Fatalf("reset = %d, want 200", code)
		}
		if _, err := h.reset.store.RedeemToken(context.Background(), stale); err == nil {
			t.Fatal("sibling reset link survived reset")
		}
	})
	t.Run("store cannot purge", func(t *testing.T) {
		down := newHookTokenStore()
		down.onDeletePayload = func(context.Context, string) (int, error) { return 0, errors.New("purge down") }
		h, _, used := mintPair(t, down)
		if code := h.post(t, "/auth/reset-password", map[string]string{"token": used, "password": "brandnewpw1"}, ""); code != http.StatusInternalServerError {
			t.Fatalf("SECURITY: reset with failed sibling purge answered %d, want 500", code)
		}
	})
}

type failingListTokens struct{ APITokenStore }

func (failingListTokens) List(context.Context, string, string) ([]APIToken, error) {
	return nil, errors.New("db down")
}

func TestPasswordResetRevokesAPITokens(t *testing.T) {
	ctx := context.Background()
	tokens := mustOK(NewSQLAPITokenStore(sqltest.OpenMemory(t)))(t)
	rr := newResetRig(t, "v@example.com", nil, nil, NewTokensPlugin(tokens))
	_, stolen, err := IssueToken(ctx, tokens, TokenSpec{Name: "x", OwnerKind: "user", OwnerID: rr.user.GetID(), Scopes: []string{"a:read"}})
	mustNoErr(t, err)
	_, other, err := IssueToken(ctx, tokens, TokenSpec{Name: "y", OwnerKind: "user", OwnerID: "u-other", Scopes: []string{"a:read"}})
	mustNoErr(t, err)
	wantCode(t, rr.resetPW(rr.requestToken(t, "v@example.com"), "brandnewpw1"), http.StatusOK)

	live := func(owner, id string) bool {
		for _, x := range mustOK(tokens.List(ctx, "user", owner))(t) {
			if x.ID == id {
				return x.RevokedAt == nil
			}
		}
		t.Fatalf("token %s missing", id)
		return false
	}
	if live(rr.user.GetID(), stolen.ID) || !live("u-other", other.ID) {
		t.Fatal("API token revocation mismatch after password reset")
	}
}

func TestPasswordResetFailsIfTokensStay(t *testing.T) {
	tokens := mustOK(NewSQLAPITokenStore(sqltest.OpenMemory(t)))(t)
	rr := newResetRig(t, "v@example.com", nil, nil, NewTokensPlugin(failingListTokens{tokens}))
	_ = rr.store.MarkEmailVerified(context.Background(), rr.user.GetID())
	wantCode(t, rr.resetPW(rr.requestToken(t, "v@example.com"), "brandnewpw1"), http.StatusInternalServerError)
}

func TestResetUnlinksOAuthOnVerified(t *testing.T) {
	c := newClaimRig(t)
	uid, code := c.oauth("google")
	if uid == "" || !c.verified(uid) || !c.linked(uid, "google") {
		t.Fatalf("google sign-in setup failed: uid=%q code=%d", uid, code)
	}
	wantCode(t, c.json("/auth/forgot-password", map[string]string{"email": "victim@example.com"}, ""), http.StatusOK)
	_, body := c.resets.snapshot()
	wantCode(t, c.json("/auth/reset-password", map[string]string{"token": extractTokenFromBody(body), "password": "owner-new-pw-1"}, ""), http.StatusOK)
	if c.linked(uid, "google") {
		t.Fatal("google link survived reset of verified account")
	}
	if to, notice := c.resets.snapshot(); to != "victim@example.com" || strings.Contains(notice, "token=") || !strings.Contains(notice, "google") { // not-a-secret: asserts notice carries no reset link
		t.Fatalf("unexpected confirmation mail: to=%q body=%q", to, notice)
	}
}

type listHookUsers struct {
	*EntityUserStore
	once sync.Once
	hook func()
}

func (h *listHookUsers) ListAccounts(ctx context.Context, userID string) ([]Account, error) {
	if h.hook != nil {
		h.once.Do(h.hook)
	}
	return h.EntityUserStore.ListAccounts(ctx, userID)
}

func TestResetRevokesIdPSessionMidUnlink(t *testing.T) {
	var hooked *listHookUsers
	c := newClaimRig(t, func(s *EntityUserStore) UserStore {
		hooked = &listHookUsers{EntityUserStore: s}
		return hooked
	})
	uid, code := c.oauth("google")
	if uid == "" {
		t.Fatalf("google sign-in: code %d", code)
	}
	wantCode(t, c.json("/auth/forgot-password", map[string]string{"email": "victim@example.com"}, ""), http.StatusOK)
	_, body := c.resets.snapshot()
	fired := false
	hooked.hook = func() {
		fired = true
		_ = mustOK(c.mgr.SessionStore().Create(context.Background(), uid, time.Hour))(t)
	}
	wantCode(t, c.json("/auth/reset-password", map[string]string{"token": extractTokenFromBody(body), "password": "owner-new-pw-1"}, ""), http.StatusOK)
	if !fired {
		t.Fatal("reset never listed OAuth links")
	}
	if n := liveSessions(t, c, "victim@example.com"); n != 0 {
		t.Fatalf("SECURITY: %d session(s) minted during unlink survived reset", n)
	}
}
