package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

var _ MagicLinkTokenStore = (*SQLMagicLinkTokenStore)(nil)

// ─── shared helpers (referenced across battery/auth tests) ──────────────────

func magicConfirmReq(token string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/auth/magic-link/verify", strings.NewReader("token="+token))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	return req
}

type mockEmailSender struct {
	lastEmail string
	lastURL   string
	err       error
}

func (m *mockEmailSender) SendMagicLink(_ context.Context, email, magicLinkURL string) error {
	m.lastEmail, m.lastURL = email, magicLinkURL
	return m.err
}

func newMagicLinkManager(t *testing.T, sender MagicLinkEmailSender) (*AuthManager, *memoryUserStore, *MagicLinkPlugin) {
	t.Helper()
	plugin := NewMagicLinkPlugin(MagicLinkConfig{
		BaseURL: "http://localhost:8080", OnSuccessURL: "/dashboard",
		TokenTTL: 15 * time.Minute, EmailSender: sender, DevMode: sender == nil,
	})
	rig := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) {
		c.SessionCookie = "session_id"
	}), rigPlugins(plugin))
	return rig.mgr, rig.users, plugin
}

func mountMagicLinkRoutes(mgr *AuthManager) *router.Router { return mountRoutes(mgr) }

func magicLinkCSRFRouter(t *testing.T) (*router.Router, *MagicLinkPlugin) {
	t.Helper()
	plugin := NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "http://localhost", TokenTTL: time.Hour, DevMode: true})
	rig := newAuthRig(t, rigConfig(func(c *AuthConfig) {
		c.SessionTTL, c.SessionCookie = time.Hour, "session_id"
	}), rigPlugins(plugin))
	return rig.router, plugin
}

func mintedSession(rec *httptest.ResponseRecorder) string {
	if c := findCookie(rec, "session_id"); c != nil {
		return c.Value
	}
	return ""
}

func newSQLStore(t *testing.T) *SQLMagicLinkTokenStore {
	t.Helper()
	s, err := NewSQLMagicLinkTokenStore(sqltest.OpenMemory(t))
	if err != nil {
		t.Fatalf("NewSQLMagicLinkTokenStore: %v", err)
	}
	return s
}

func mintMagicToken(t *testing.T, store MagicLinkTokenStore, email string, ttl time.Duration) string {
	t.Helper()
	tok, err := createPurposeToken(context.Background(), store, purposeMagicLink, email, ttl)
	if err != nil {
		t.Fatalf("createPurposeToken: %v", err)
	}
	return tok
}

func confirmMagic(h http.Handler, tok string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, magicConfirmReq(tok))
	return w
}

// ─── Memory & SQL token store tests ─────────────────────────────────────────

func TestMemoryMagicLinkTokenStore_CreateAndRedeem(t *testing.T) {
	store := NewMemoryMagicLinkTokenStore()
	ctx := context.Background()
	tok, err := store.CreateToken(ctx, "alice@example.com", 15*time.Minute)
	if err != nil || len(tok) != 64 {
		t.Fatalf("CreateToken = (%q, %v), want 64-char hex", tok, err)
	}
	if email, err := store.RedeemToken(ctx, tok); err != nil || email != "alice@example.com" {
		t.Fatalf("RedeemToken = (%q, %v), want alice@example.com", email, err)
	}
}

func TestMemoryMagicLinkTokenStore_DoubleRedeemFails(t *testing.T) {
	store := NewMemoryMagicLinkTokenStore()
	tok := mintMagicToken(t, store, "alice@example.com", 15*time.Minute)
	if _, err := store.RedeemToken(context.Background(), tok); err != nil {
		t.Fatalf("first RedeemToken: %v", err)
	}
	if _, err := store.RedeemToken(context.Background(), tok); !errors.Is(err, ErrTokenNotFound) {
		t.Errorf("second RedeemToken err = %v, want ErrTokenNotFound", err)
	}
}

func TestMemoryMagicLinkTokenStore_ExpiredTokenFails(t *testing.T) {
	store := NewMemoryMagicLinkTokenStore()
	tok := mintMagicToken(t, store, "alice@example.com", -time.Second)
	if _, err := store.RedeemToken(context.Background(), tok); !errors.Is(err, ErrTokenNotFound) {
		t.Errorf("expired RedeemToken err = %v, want ErrTokenNotFound", err)
	}
}

func TestMemoryMagicLinkTokenStore_UnknownTokenFails(t *testing.T) {
	if _, err := NewMemoryMagicLinkTokenStore().RedeemToken(context.Background(), "nonexistent-token"); err == nil {
		t.Fatal("unknown token should fail redeem")
	}
}

func TestMemoryMagicLinkTokenStore_Cleanup(t *testing.T) {
	store := NewMemoryMagicLinkTokenStore()
	store.lastSweep = time.Now()
	mintMagicToken(t, store, "expired@example.com", -time.Second)
	mintMagicToken(t, store, "fresh@example.com", 15*time.Minute)
	n, err := store.Cleanup(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("Cleanup = (%d, %v), want (1, nil)", n, err)
	}
	store.mu.RLock()
	count := len(store.tokens)
	store.mu.RUnlock()
	if count != 1 {
		t.Fatalf("remaining tokens = %d, want 1", count)
	}
}

func TestSQLMagicLink_CreateRedeem(t *testing.T) {
	s, ctx := newSQLStore(t), context.Background()
	tok, err := s.CreateToken(ctx, "a@b.dev", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if email, err := s.RedeemToken(ctx, tok); err != nil || email != "a@b.dev" {
		t.Fatalf("redeem = %q, %v; want a@b.dev", email, err)
	}
}

func TestSQLMagicLink_SingleUse(t *testing.T) {
	s, ctx := newSQLStore(t), context.Background()
	tok, _ := s.CreateToken(ctx, "a@b.dev", time.Minute)
	if _, err := s.RedeemToken(ctx, tok); err != nil {
		t.Fatalf("first redeem: %v", err)
	}
	if _, err := s.RedeemToken(ctx, tok); !errors.Is(err, ErrTokenNotFound) {
		t.Errorf("second redeem err = %v, want ErrTokenNotFound", err)
	}
}

func TestSQLMagicLink_Expired(t *testing.T) {
	s, ctx := newSQLStore(t), context.Background()
	tok, _ := s.CreateToken(ctx, "a@b.dev", -time.Second)
	if _, err := s.RedeemToken(ctx, tok); !errors.Is(err, ErrTokenNotFound) {
		t.Errorf("expired redeem err = %v, want ErrTokenNotFound", err)
	}
}

func TestSQLMagicLink_Unknown(t *testing.T) {
	if _, err := newSQLStore(t).RedeemToken(context.Background(), "nope"); !errors.Is(err, ErrTokenNotFound) {
		t.Errorf("unknown redeem err = %v, want ErrTokenNotFound", err)
	}
}

func TestSQLMagicLink_Cleanup(t *testing.T) {
	s, ctx := newSQLStore(t), context.Background()
	_, _ = s.CreateToken(ctx, "live@b.dev", time.Minute)
	_, _ = s.CreateToken(ctx, "dead@b.dev", -time.Second)
	if n, err := s.Cleanup(ctx); err != nil || n != 1 {
		t.Fatalf("Cleanup = (%d, %v), want (1, nil)", n, err)
	}
}

// ─── Plugin registration, init & send/verify routes ─────────────────────────

func TestMagicLinkPlugin_Name(t *testing.T) {
	if got := NewMagicLinkPlugin(MagicLinkConfig{}).Name(); got != "magic-link" {
		t.Errorf("Name = %q, want magic-link", got)
	}
}

func TestMagicLinkPlugin_Init(t *testing.T) {
	p := NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "http://localhost:8080"})
	if err := p.Init(New(AuthConfig{DevMode: true})); err != nil || p.mgr == nil {
		t.Fatalf("Init: err=%v mgr=%v", err, p.mgr)
	}
}

func TestMagicLinkPlugin_Defaults(t *testing.T) {
	p := NewMagicLinkPlugin(MagicLinkConfig{})
	if p.config.TokenTTL != 15*time.Minute || p.config.OnSuccessURL != "/" {
		t.Errorf("defaults = (%v, %q), want (15m, /)", p.config.TokenTTL, p.config.OnSuccessURL)
	}
}

func TestMagicLink_Send_Returns200(t *testing.T) {
	sender := &mockEmailSender{}
	mgr, _, _ := newMagicLinkManager(t, sender)
	w := serveJSON(mountRoutes(mgr), http.MethodPost, "/auth/magic-link/send", map[string]string{"email": "alice@example.com"})
	wantCode(t, w, http.StatusOK)
	if resp := decodeJSONMap(t, w); resp["success"] != true {
		t.Errorf("success = %v, want true", resp["success"])
	}
	if sender.lastEmail != "alice@example.com" || !strings.Contains(sender.lastURL, "/auth/magic-link/verify?token=") {
		t.Errorf("sent (%q, %q)", sender.lastEmail, sender.lastURL)
	}
}

func TestMagicLink_Send_NoEmail_Returns400(t *testing.T) {
	mgr, _, _ := newMagicLinkManager(t, &mockEmailSender{})
	wantCode(t, serveJSON(mountRoutes(mgr), http.MethodPost, "/auth/magic-link/send", map[string]string{"email": ""}), http.StatusBadRequest)
}

func TestMagicLink_Send_DevMode_LogsURL(t *testing.T) {
	mgr, _, _ := newMagicLinkManager(t, nil)
	wantCode(t, serveJSON(mountRoutes(mgr), http.MethodPost, "/auth/magic-link/send", map[string]string{"email": "alice@example.com"}), http.StatusOK)
}

func TestMagicLink_Verify_ValidToken_SetsCookieAndRedirects(t *testing.T) {
	mgr, userStore, plugin := newMagicLinkManager(t, &mockEmailSender{})
	seedUser(t, userStore, "alice@example.com", "irrelevant")
	tok := mintMagicToken(t, plugin.tokenStore, "alice@example.com", 15*time.Minute)
	w := confirmMagic(mountRoutes(mgr), tok)
	wantCode(t, w, http.StatusFound)
	if loc := w.Header().Get("Location"); loc != "/dashboard" {
		t.Errorf("Location = %q, want /dashboard", loc)
	}
	sc := mustCookie(t, w, "session_id")
	if sess, err := mgr.SessionStore().Get(context.Background(), sc.Value); err != nil || sess.UserID == "" {
		t.Fatalf("session = (%+v, %v)", sess, err)
	}
}

func TestMagicLink_Verify_InvalidToken_Returns401(t *testing.T) {
	mgr, _, _ := newMagicLinkManager(t, &mockEmailSender{})
	wantCode(t, serveReq(mountRoutes(mgr), http.MethodGet, "/auth/magic-link/verify?token=badtoken", nil), http.StatusUnauthorized)
}

func TestMagicLink_Verify_ExpiredToken_Returns401(t *testing.T) {
	mgr, _, plugin := newMagicLinkManager(t, &mockEmailSender{})
	tok := mintMagicToken(t, plugin.tokenStore, "alice@example.com", -time.Second)
	wantCode(t, confirmMagic(mountRoutes(mgr), tok), http.StatusUnauthorized)
}

func TestMagicLink_Verify_NoToken_Returns401(t *testing.T) {
	mgr, _, _ := newMagicLinkManager(t, &mockEmailSender{})
	wantCode(t, serveReq(mountRoutes(mgr), http.MethodGet, "/auth/magic-link/verify", nil), http.StatusUnauthorized)
}

func TestMagicLink_Verify_CreatesUserIfNotExists(t *testing.T) {
	mgr, userStore, plugin := newMagicLinkManager(t, &mockEmailSender{})
	const email = "newuser@example.com"
	if _, _, err := userStore.FindByEmail(context.Background(), email); err == nil {
		t.Fatal("user should not exist yet")
	}
	wantCode(t, confirmMagic(mountRoutes(mgr), mintMagicToken(t, plugin.tokenStore, email, 15*time.Minute)), http.StatusFound)
	if user, _, err := userStore.FindByEmail(context.Background(), email); err != nil || user.GetEmail() != email {
		t.Fatalf("created user = (%v, %v)", user, err)
	}
}

func TestMagicLink_Verify_FindsExistingUser(t *testing.T) {
	mgr, userStore, plugin := newMagicLinkManager(t, &mockEmailSender{})
	const email = "existing@example.com"
	existingID := seedUser(t, userStore, email, "irrelevant").GetID()
	w := confirmMagic(mountRoutes(mgr), mintMagicToken(t, plugin.tokenStore, email, 15*time.Minute))
	wantCode(t, w, http.StatusFound)
	sess, _ := mgr.SessionStore().Get(context.Background(), mustCookie(t, w, "session_id").Value)
	if sess.UserID != existingID {
		t.Errorf("session UserID = %q, want %q", sess.UserID, existingID)
	}
	if found, _, err := userStore.FindByEmail(context.Background(), email); err != nil || found.GetID() != existingID {
		t.Fatalf("user duplicated or missing: %v %v", found, err)
	}
}

func TestMagicLink_Verify_TokenConsumedAfterUse(t *testing.T) {
	mgr, _, plugin := newMagicLinkManager(t, &mockEmailSender{})
	r := mountRoutes(mgr)
	tok := mintMagicToken(t, plugin.tokenStore, "alice@example.com", 15*time.Minute)
	wantCode(t, confirmMagic(r, tok), http.StatusFound)
	wantCode(t, confirmMagic(r, tok), http.StatusUnauthorized)
}

func TestMagicLink_SendThenVerify_EndToEnd(t *testing.T) {
	sender := &mockEmailSender{}
	rig := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) { c.SessionCookie = "session_id" }), rigCore(),
		rigPlugins(NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "http://localhost:8080", OnSuccessURL: "/dashboard", TokenTTL: 15 * time.Minute, EmailSender: sender})))
	wantCode(t, rig.postJSON("/auth/magic-link/send", map[string]string{"email": "e2e@example.com"}), http.StatusOK)
	tok := extractTokenFromBody(sender.lastURL)
	if tok == "" {
		t.Fatalf("magic link URL missing token: %q", sender.lastURL)
	}
	vw := confirmMagic(rig.router, tok)
	wantCode(t, vw, http.StatusFound)
	wantCode(t, rig.get("/auth/me", withCookie(mustCookie(t, vw, "session_id"))), http.StatusOK)
}

func TestMagicLinkVerify_NewUser_DoesNotRunBcryptPerSignup(t *testing.T) {
	withDefaultBcryptCost(t)
	r, plugin := magicLinkCSRFRouter(t)
	confirmMagic(r, mintMagicToken(t, plugin.tokenStore, "warm@example.com", time.Hour))

	const samples = 5
	var total time.Duration
	for i := range samples {
		tok := mintMagicToken(t, plugin.tokenStore, "fresh"+string(rune('a'+i))+"@example.com", time.Hour)
		start := time.Now()
		w := confirmMagic(r, tok)
		total += time.Since(start)
		wantCode(t, w, http.StatusFound)
	}
	if mean := total / samples; mean > 20*time.Millisecond {
		t.Fatalf("magic-link verify mean=%v — likely running bcrypt per signup", mean)
	}
}

func sendMagicLinkWith(t *testing.T, cfg MagicLinkConfig) *httptest.ResponseRecorder {
	t.Helper()
	cfg.BaseURL, cfg.TokenTTL = "http://localhost", time.Minute
	rig := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) { c.SessionCookie = "session_id" }), rigPlugins(NewMagicLinkPlugin(cfg)))
	return rig.postJSON("/auth/magic-link/send", map[string]string{"email": "alice@example.com"})
}

func TestMagicLink_NilSenderWithoutDevMode_FailsClosed(t *testing.T) {
	wantCode(t, sendMagicLinkWith(t, MagicLinkConfig{}), http.StatusServiceUnavailable)
}

func TestMagicLink_NilSenderWithDevMode_LogsAndReturns200(t *testing.T) {
	wantCode(t, sendMagicLinkWith(t, MagicLinkConfig{DevMode: true}), http.StatusOK)
}

func TestMagicLink_RealSender_NoDevMode_Works(t *testing.T) {
	sender := &mockEmailSender{}
	wantCode(t, sendMagicLinkWith(t, MagicLinkConfig{EmailSender: sender}), http.StatusOK)
	if sender.lastEmail == "" {
		t.Fatal("sender was not called")
	}
}

func TestMagicLinkUsesConfiguredRoles(t *testing.T) {
	plugin := NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "http://localhost:8080", OnSuccessURL: "/dashboard", TokenTTL: 15 * time.Minute, EmailSender: &mockEmailSender{}})
	rig := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) {
		c.SessionCookie, c.DefaultRoles = "session_id", []string{"member", "editor"}
	}), rigPlugins(plugin))
	const email = "newuser@example.com"
	wantCode(t, confirmMagic(rig.router, mintMagicToken(t, plugin.tokenStore, email, 15*time.Minute)), http.StatusFound)
	u, _, err := rig.users.FindByEmail(context.Background(), email)
	if err != nil {
		t.Fatalf("user missing after verify: %v", err)
	}
	if got := u.GetRoles(); len(got) != 2 || got[0] != "member" || got[1] != "editor" {
		t.Fatalf("roles = %v, want [member editor]", got)
	}
}

// ─── Rules, queue, headers, locale ──────────────────────────────────────────

type recordingRateStore struct{ keys []string }

func (s *recordingRateStore) Allow(_ context.Context, key string, _ RateLimiterConfig) (bool, time.Duration, error) {
	s.keys = append(s.keys, key)
	return true, 0, nil
}

func TestMailAddressLimitKeyIsADigest(t *testing.T) {
	st := &recordingRateStore{}
	allowAddress(context.Background(), newScopedRateLimiter(RateLimiterConfig{MaxAttempts: 1, Window: time.Minute, Store: st}, "mail_address"), "victim@example.com")
	if len(st.keys) == 0 {
		t.Fatal("limiter store never called")
	}
	for _, k := range st.keys {
		if strings.Contains(k, "victim") {
			t.Errorf("limiter key %q carries raw address", k)
		}
	}
}

func TestConfirmPageRefusesOtherFlowToken(t *testing.T) {
	h := newTokenPurposeHarnessOn(t, newSQLStore(t))
	wantCode(t, h.rig.get("/auth/magic-link/verify?token="+h.mintResetToken()), http.StatusUnauthorized)
}

func TestMagicLinkVerifyCapsBody(t *testing.T) {
	mgr, _, _ := newMagicLinkManager(t, &mockEmailSender{})
	body := "token=" + strings.Repeat("A", 5*1024*1024) // not-a-secret: synthetic oversized form field
	w := serveReq(mountRoutes(mgr), http.MethodPost, "/auth/magic-link/verify", strings.NewReader(body), withContentType("application/x-www-form-urlencoded"))
	wantCode(t, w, http.StatusRequestEntityTooLarge)
}

func TestMailQueueRecoversSenderPanic(t *testing.T) {
	logs := captureDefaultLogger(t)
	q := newMailQueue("test")
	ran := make(chan struct{})
	q.enqueue(context.Background(), "a@example.com", func(context.Context) {
		panic("sender exploded on https://app.example/auth/reset?token=takeover-secret-xyz")
	})
	q.enqueue(context.Background(), "b@example.com", func(context.Context) { close(ran) })
	select {
	case <-ran:
	case <-time.After(5 * time.Second):
		t.Fatal("send after panicking job never ran")
	}
	if err := q.stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if q.enqueue(context.Background(), "a@example.com", func(context.Context) {}) {
		t.Error("enqueue after stop was accepted")
	}
	if out := logs.String(); !strings.Contains(out, "email delivery panicked") || strings.Contains(out, "takeover-secret-xyz") {
		t.Errorf("SECURITY: panic backstop must log without secret value:\n%s", out)
	}
}

func TestMailQueueDrainsOnStop(t *testing.T) {
	q := newMailQueue("test")
	var sent atomic.Int32
	const queued = mailQueueWorkers * 3
	for range queued {
		q.enqueue(context.Background(), "a@example.com", func(ctx context.Context) {
			select {
			case <-time.After(20 * time.Millisecond):
				sent.Add(1)
			case <-ctx.Done():
			}
		})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := q.stop(ctx); err != nil {
		t.Fatal(err)
	}
	if n := sent.Load(); n != queued {
		t.Fatalf("graceful stop sent %d of %d queued mails", n, queued)
	}
}

func TestMagicLinkStoresPurgeByPayload(t *testing.T) {
	ctx := context.Background()
	for name, st := range map[string]MagicLinkTokenStore{"memory": NewMemoryMagicLinkTokenStore(), "sql": newSQLStore(t)} {
		mine, _ := st.CreateToken(ctx, "magiclink:a@example.com", time.Minute)
		other, _ := st.CreateToken(ctx, "magiclink:b@example.com", time.Minute)
		if n, err := st.(MagicLinkTokenPurger).DeleteTokensForPayload(ctx, "magiclink:a@example.com"); err != nil || n != 1 {
			t.Errorf("%s purge = %d, %v; want 1, nil", name, n, err)
		}
		if _, err := st.RedeemToken(ctx, mine); err == nil {
			t.Errorf("%s: purged token still redeems", name)
		}
		if _, err := st.RedeemToken(ctx, other); err != nil {
			t.Errorf("%s: purge took other address's token: %v", name, err)
		}
	}
}

func TestMagicLinkInitRefusesBadBaseURL(t *testing.T) {
	rig := newAuthRig(t, rigNoInit(), rigPlugins(NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "javascript:alert(1)", DevMode: true})))
	if err := rig.mgr.Init(nil); err == nil {
		t.Error("javascript: BaseURL passed Init")
	}
}

func TestMagicLinkSendIsNotCached(t *testing.T) {
	mgr, _, _ := newMagicLinkManager(t, &mockEmailSender{})
	w := serveJSON(mountRoutes(mgr), http.MethodPost, "/auth/magic-link/send", map[string]string{"email": "a@example.com"})
	wantCode(t, w, http.StatusOK)
	wantNoStore(t, w)
}

func TestConfirmPageIsNotCachedOrReferred(t *testing.T) {
	w := httptest.NewRecorder()
	writeConfirmPage(w, httptest.NewRequest(http.MethodGet, "/", nil), nil, ConfirmPageData{Token: "t", Action: "/auth/magic-link/verify"})
	if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("headers = %v, want no-store and no-referrer", w.Header())
	}
}

func TestDefaultConfirmPageRefusesUnsafeAction(t *testing.T) {
	if page := string(defaultConfirmPage(context.Background(), ConfirmPageData{Token: "t", Action: "javascript:alert(1)"})); strings.Contains(page, "javascript:") {
		t.Errorf("unsafe Action reached form: %s", page)
	}
}

func TestMemoryMagicLinkPeekRefusesExpired(t *testing.T) {
	st := NewMemoryMagicLinkTokenStore()
	tok, _ := st.CreateToken(context.Background(), "a@example.com", time.Millisecond)
	time.Sleep(5 * time.Millisecond)
	if _, err := st.PeekToken(context.Background(), tok); !errors.Is(err, ErrTokenNotFound) {
		t.Errorf("peek of expired token = %v, want ErrTokenNotFound", err)
	}
}

func TestConfirmPageSpeaksLocale(t *testing.T) {
	r, plugin := magicLinkCSRFRouter(t)
	cat := i18n.NewMapCatalog()
	cat.Set("ar", "auth.confirm_title", i18n.Message{Text: "تأكيد تسجيل الدخول"})
	cat.Set("ar", "auth.confirm_as", i18n.Message{Text: "متابعة تسجيل الدخول باسم {{who}}؟"})
	cat.Set("ar", "auth.confirm_submit", i18n.Message{Text: "تسجيل الدخول"})
	h := i18n.Middleware(i18n.NewTranslator(cat, "en"))(r)
	tok := mintMagicToken(t, plugin.tokenStore, "a<b>@example.com", time.Hour)
	body := serveReq(h, http.MethodGet, "/auth/magic-link/verify?token="+tok, nil, withReqHeader("Accept-Language", "ar-EG")).Body.String() // not-a-secret: test fixture
	for _, want := range []string{
		`<html lang="ar" dir="rtl">`,
		"<title>تأكيد تسجيل الدخول</title>",
		"متابعة تسجيل الدخول باسم <strong>a&lt;b&gt;@example.com</strong>؟",
		`<button type="submit">تسجيل الدخول</button>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q:\n%s", want, body)
		}
	}
}

func TestConfirmPageEnglishByDefault(t *testing.T) {
	r, plugin := magicLinkCSRFRouter(t)
	tok := mintMagicToken(t, plugin.tokenStore, "alice@example.com", time.Hour)
	body := serveReq(r, http.MethodGet, "/auth/magic-link/verify?token="+tok, nil).Body.String()
	for _, want := range []string{`<html lang="en" dir="ltr">`, "Continue to sign in as <strong>alice@example.com</strong>?"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q:\n%s", want, body)
		}
	}
}

func TestPasswordStrengthErrorsArePhrased(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("fr", "auth.password_too_short", i18n.Message{Text: "mot de passe trop court"})
	cat.Set("fr", "auth.password_empty", i18n.Message{Text: "mot de passe vide"})
	ctx := i18n.WithContext(i18n.WithTranslator(context.Background(), i18n.NewTranslator(cat, "en")), i18n.Locale{Tag: "fr"})
	for in, want := range map[string]string{"x": "mot de passe trop court", "": "mot de passe vide"} {
		if got, _ := i18n.ErrorText(ctx, ValidatePasswordStrength(in), i18n.Phrase{}); got != want {
			t.Errorf("ValidatePasswordStrength(%q) = %q, want %q", in, got, want)
		}
	}
	if !errors.Is(ValidatePasswordStrength("x"), ErrPasswordTooShort) {
		t.Error("errors.Is lost sentinel")
	}
}

func TestBodyTemplateGetsRequestLocale(t *testing.T) {
	sender := &mockEmailSender{}
	mgr, _, plugin := newMagicLinkManager(t, sender)
	plugin.config.BodyTemplate = func(ctx context.Context, u string) string { return i18n.FromContext(ctx).Tag + " " + u }
	serveJSON(mountRoutes(mgr), http.MethodPost, "/auth/magic-link/send", map[string]string{"email": "alice@example.com"},
		withCtx(func(ctx context.Context) context.Context { return i18n.WithContext(ctx, i18n.Locale{Tag: "fr"}) }))
	if !strings.HasPrefix(sender.lastURL, "fr http://") {
		t.Fatalf("body = %q, want prefix 'fr http://'", sender.lastURL)
	}
}

// ─── CSRF & confirmation page security ──────────────────────────────────────

var csrfInputRe = regexp.MustCompile(`name="_csrf"\s+value="([^"]*)"`)

func TestVerifyRejectsCrossSiteTextPlain(t *testing.T) {
	r, plugin := magicLinkCSRFRouter(t)
	tok := mintMagicToken(t, plugin.tokenStore, "attacker@evil.example", time.Hour)
	rec := serveReq(r, http.MethodPost, "/auth/magic-link/verify?token="+tok, strings.NewReader(""), // not-a-secret: test fixture
		withContentType("text/plain;charset=UTF-8"), withOrigin("https://evil.example"),
		withReqHeader("Sec-Fetch-Site", "cross-site"), withReqHeader("Sec-Fetch-Mode", "navigate"))
	if got := mintedSession(rec); got != "" {
		t.Fatalf("cross-site text/plain POST minted session (status %d, session_id=%q)", rec.Code, got)
	}
}

func TestVerifyRejectsCrossSiteNoBody(t *testing.T) {
	r, plugin := magicLinkCSRFRouter(t)
	tok := mintMagicToken(t, plugin.tokenStore, "attacker@evil.example", time.Hour)
	rec := serveReq(r, http.MethodPost, "/auth/magic-link/verify?token="+tok, nil,
		withOrigin("https://evil.example"), withReqHeader("Sec-Fetch-Site", "cross-site"))
	if got := mintedSession(rec); got != "" {
		t.Fatalf("cross-site bodyless POST minted session (status %d, session_id=%q)", rec.Code, got)
	}
}

func TestVerifyAcceptsSameOriginBodylessQueryToken(t *testing.T) {
	r, plugin := magicLinkCSRFRouter(t)

	tok := mintMagicToken(t, plugin.tokenStore, "alice@example.com", time.Hour)
	rec := serveReq(r, http.MethodPost, "/auth/magic-link/verify?token="+tok, nil,
		withReqHeader("Sec-Fetch-Site", "same-origin"))
	if got := mintedSession(rec); got == "" {
		t.Fatalf("same-origin bodyless POST with ?token= minted no session (status %d, body %q)",
			rec.Code, strings.TrimSpace(rec.Body.String()))
	}

	tok2 := mintMagicToken(t, plugin.tokenStore, "alice@example.com", time.Hour)
	rec = serveReq(r, http.MethodPost, "/auth/magic-link/verify?token="+tok2, strings.NewReader("x"), // not-a-secret: test fixture
		withReqHeader("Sec-Fetch-Site", "same-origin"))
	wantCode(t, rec, http.StatusUnsupportedMediaType)
}

func TestVerifyAllowsCrossOriginJSON(t *testing.T) {
	r, plugin := magicLinkCSRFRouter(t)
	tok := mintMagicToken(t, plugin.tokenStore, "alice@example.com", time.Hour)
	rec := serveReq(r, http.MethodPost, "/auth/magic-link/verify?token="+tok, nil,
		withContentType("application/json"), withOrigin("https://spa.example"), withReqHeader("Sec-Fetch-Site", "cross-site"))
	if rec.Code == http.StatusForbidden {
		t.Fatalf("cross-origin JSON refused as forged form: %d %q", rec.Code, strings.TrimSpace(rec.Body.String()))
	}
}

func TestConfirmPageFormWorksBehindCSRF(t *testing.T) {
	r, plugin := magicLinkCSRFRouter(t)
	guarded := CSRF()(r)
	tok := mintMagicToken(t, plugin.tokenStore, "alice@example.com", time.Hour)
	getRec := serveReq(guarded, http.MethodGet, "/auth/magic-link/verify?token="+tok, nil)
	wantCode(t, getRec, http.StatusOK)
	m := csrfInputRe.FindStringSubmatch(getRec.Body.String())
	if m == nil {
		t.Fatal("confirmation page rendered no _csrf field")
	}
	postRec := serveForm(guarded, "/auth/magic-link/verify", url.Values{"token": {tok}, "_csrf": {m[1]}},
		withReqHeader("Sec-Fetch-Site", "same-origin"), withCookies(getRec.Result().Cookies()...))
	if postRec.Code == http.StatusForbidden || mintedSession(postRec) == "" {
		t.Fatalf("confirmed sign-in failed behind CSRF: status=%d body=%q", postRec.Code, postRec.Body.String())
	}
}

// ─── At-rest opacity, redirects & base URL scheme validation ────────────────

func TestMagicLinkRedStoredOpaque(t *testing.T) {
	db := sqltest.OpenMemory(t)
	s, err := NewSQLMagicLinkTokenStore(db)
	if err != nil {
		t.Fatalf("NewSQLMagicLinkTokenStore: %v", err)
	}
	ctx := context.Background()
	tok, err := s.CreateToken(ctx, "alice@example.com", 15*time.Minute)
	if err != nil || len(tok) != 64 {
		t.Fatalf("CreateToken = (%q, %v)", tok, err)
	}
	var stored string
	if err := db.QueryRowContext(ctx, "SELECT token FROM magic_link_tokens").Scan(&stored); err != nil {
		t.Fatalf("SELECT stored token: %v", err)
	}
	if stored == tok {
		t.Errorf("SECURITY: [magiclink-plaintext-at-rest] magic_link_tokens.token stores raw token verbatim")
	}
	if email, err := s.RedeemToken(ctx, tok); err != nil || email != "alice@example.com" {
		t.Fatalf("RedeemToken control = (%q, %v)", email, err)
	}
	resetTok, err := createPurposeToken(ctx, s, purposeReset, "u-reset", time.Hour)
	if err != nil {
		t.Fatalf("createPurposeToken: %v", err)
	}
	var resetStored string
	if err := db.QueryRowContext(ctx, "SELECT token FROM magic_link_tokens WHERE email = 'pwreset:u-reset'").Scan(&resetStored); err != nil {
		t.Fatalf("SELECT reset token: %v", err)
	}
	if resetStored == resetTok {
		t.Errorf("SECURITY: [magiclink-plaintext-at-rest] password-reset token stored verbatim")
	}
}

func TestSessionRedStoredOpaque(t *testing.T) {
	db, ctx := sqltest.OpenMemory(t), context.Background()
	store := NewEntitySessionStore(db, "auth_sessions")
	if err := store.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	sess, err := store.Create(ctx, "u1", time.Hour)
	if err != nil || len(sess.Token) < 32 {
		t.Fatalf("Create = (%+v, %v)", sess, err)
	}
	var stored string
	if err := db.QueryRowContext(ctx, "SELECT token FROM auth_sessions WHERE user_id = 'u1'").Scan(&stored); err != nil {
		t.Fatalf("SELECT stored token: %v", err)
	}
	if stored == sess.Token {
		t.Errorf("SECURITY: [session-plaintext-at-rest] auth_sessions.token stores raw cookie value verbatim")
	}
	if got, err := store.Get(ctx, sess.Token); err != nil || got.UserID != "u1" {
		t.Fatalf("Get control = (%+v, %v)", got, err)
	}
	if err := store.MarkTwoFactorVerified(ctx, sess.Token); err != nil {
		t.Fatalf("MarkTwoFactorVerified: %v", err)
	}
	if got, err := store.Get(ctx, sess.Token); err != nil || !got.TwoFactorVerified {
		t.Fatalf("Get after MarkTwoFactorVerified = (%+v, %v)", got, err)
	}
}

func TestSafeRedirectRedFullGrammar(t *testing.T) {
	for _, tc := range []struct {
		name, in, want string
	}{
		{"backslash_bypass", "/\\evil.com/x", "/"},
		{"encoded_backslash", "/%5Cevil.com", "/"},
		{"crlf_injection", "/x\r\nSet-Cookie: pwn=1", "/"},
		{"protocol_relative", "//evil.com", "/"},
		{"valid_relative", "/dashboard", "/dashboard"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := safeRedirectURL(tc.in); got != tc.want {
				t.Errorf("SECURITY: [magiclink-saferedirect-weak] safeRedirectURL(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestEmailBaseURLRedSchemeValidated(t *testing.T) {
	ctlSender := &recordingMailer{}
	ctlRig := newAuthRig(t, rigUserStore(newHookPasswordUserStore()), rigConfig(func(c *AuthConfig) {
		c.SessionTTL, c.SessionCookie = time.Hour, "session_id"
	}), rigCore(), rigPlugins(NewPasswordResetPlugin(PasswordResetConfig{
		BaseURL: "https://app.example.com", TokenTTL: time.Hour, EmailSender: ctlSender,
	})))
	ctlRig.seedUser("ctl@example.com", "ctlpw123")
	wantCode(t, ctlRig.postJSON("/auth/forgot-password", map[string]string{"email": "ctl@example.com"}), http.StatusOK)
	_ = ctlRig.mgr.OnStop(context.Background())
	if body := ctlSender.last().Body; !strings.Contains(body, "https://app.example.com/auth/reset-password?token=") {
		t.Fatalf("control reset link missing https origin: %q", body)
	}

	hostileRig := newAuthRig(t, rigNoInit(), rigUserStore(newHookPasswordUserStore()), rigCore(),
		rigPlugins(NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "//evil.example", TokenTTL: time.Hour, EmailSender: &recordingMailer{}})))
	if err := hostileRig.mgr.Init(nil); err == nil {
		t.Errorf("SECURITY: [auth-email-baseurl-scheme] PasswordResetPlugin.Init accepted BaseURL %q", "//evil.example")
	}
}

// ─── Bug-bash regressions: 2FA URL, per-address mail limits, audit & sweep ──

func TestMagicLinkInitRequiresTwoFactorURLWith2FA(t *testing.T) {
	orders := [][]AuthPlugin{
		{NewTwoFAPlugin(TwoFAConfig{}), NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "http://localhost", DevMode: true})},
		{NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "http://localhost", DevMode: true}), NewTwoFAPlugin(TwoFAConfig{})},
	}
	for i, ps := range orders {
		rig := newAuthRig(t, rigProd(), rigNoInit(), rigPlugins(ps...))
		if err := rig.mgr.Init(nil); err == nil || !strings.Contains(err.Error(), "TwoFactorURL") {
			t.Errorf("order %d: Init = %v, want refusal naming TwoFactorURL", i, err)
		}
	}
	rig := newAuthRig(t, rigProd(), rigNoInit(), rigPlugins(
		NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "http://localhost", DevMode: true, TwoFactorURL: "/login/2fa"}),
		NewTwoFAPlugin(TwoFAConfig{}),
	))
	if err := rig.mgr.Init(nil); err != nil {
		t.Fatalf("Init with TwoFactorURL: %v", err)
	}
}

func TestMagicLinkPendingSignInGoesToTwoFactorURL(t *testing.T) {
	_, _, magic, r := setupP17WithMagicLink(t)
	w := confirmMagic(r, mintMagicToken(t, magic.tokenStore, "alice@example.com", time.Hour))
	wantCode(t, w, http.StatusFound)
	if loc := w.Header().Get("Location"); loc != "/login/2fa" {
		t.Errorf("pending magic-link redirect = %q, want /login/2fa", loc)
	}
}

func sendFromIP(r http.Handler, path, email string, i int) *httptest.ResponseRecorder {
	return serveJSON(r, http.MethodPost, path, map[string]string{"email": email}, withRemoteAddr("198.51.100."+strconv.Itoa(i+1)+":1234"))
}

func TestMagicLinkSendPerAddressLimit(t *testing.T) {
	mailer := &recordingMailer{}
	rig := newAuthRig(t, rigProd(), rigPlugins(NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "http://localhost", EmailSender: mailer})))
	var first string
	for i := range 12 {
		w := sendFromIP(rig.router, "/auth/magic-link/send", "victim@example.com", i)
		wantCode(t, w, http.StatusOK)
		if i == 0 {
			first = w.Body.String()
		} else if w.Body.String() != first {
			t.Errorf("send %d body %q != first %q", i+1, w.Body.String(), first)
		}
	}
	if mailer.count() != 1 {
		t.Errorf("SECURITY: [mail-flood] %d links mailed from 12 IPs inside one cooldown, want 1", mailer.count())
	}
	sendFromIP(rig.router, "/auth/magic-link/send", "other@example.com", 50)
	if mailer.count() != 2 || mailer.last().To != "other@example.com" {
		t.Errorf("other address did not get its own budget: count=%d last=%q", mailer.count(), mailer.last().To)
	}
}

func TestForgotPasswordPerAddressLimit(t *testing.T) {
	mailer := &recordingMailer{}
	rig := newAuthRig(t, rigUserStore(newHookPasswordUserStore()), rigPlugins(
		NewCorePlugin().WithTwoFactorURL("/login/2fa"),
		NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "http://localhost", EmailSender: mailer}),
	))
	rig.seedUser("victim@example.com", "hunter2222")
	for i := range 12 {
		w := sendFromIP(rig.router, "/auth/forgot-password", "victim@example.com", i)
		if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"sent":true}` {
			t.Fatalf("forgot %d = %d %q", i+1, w.Code, w.Body.String())
		}
	}
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline) && mailer.count() < 1; {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	if n := mailer.count(); n != 1 {
		t.Errorf("SECURITY: [mail-flood] %d reset mails sent from 12 IPs inside one cooldown, want 1", n)
	}
}

func TestMagicLinkRequestedEventCarriesUserID(t *testing.T) {
	rig := newAuthRig(t, rigProd(), rigAudit(), rigPlugins(NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "http://localhost", EmailSender: &recordingMailer{}})))
	u := rig.seedUser("known@example.com", "hunter2222")
	sendFromIP(rig.router, "/auth/magic-link/send", "known@example.com", 0)
	sendFromIP(rig.router, "/auth/magic-link/send", "nobody@example.com", 1)

	byEmail := map[string]string{}
	for _, ev := range rig.audit.events() {
		if ev.Kind == "magiclink.requested" {
			byEmail[ev.Email] = ev.UserID
		}
	}
	if byEmail["known@example.com"] != u.GetID() {
		t.Errorf("known UserID = %q, want %q", byEmail["known@example.com"], u.GetID())
	}
	if got, ok := byEmail["nobody@example.com"]; !ok || got != "" {
		t.Errorf("unknown address: present=%v UserID=%q, want present empty", ok, got)
	}
}

func TestSQLMagicLinkCreateTokenSurvivesSweepFailure(t *testing.T) {
	db, ctx := sqltest.OpenMemory(t), context.Background()
	s, err := NewSQLMagicLinkTokenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO magic_link_tokens (token, email, expires_at) VALUES ('stale', 'old@example.com', 1)`,
		`CREATE TRIGGER no_delete BEFORE DELETE ON magic_link_tokens BEGIN SELECT RAISE(ABORT, 'sweep refused'); END`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	tok, err := s.CreateToken(ctx, "new@example.com", time.Hour)
	if err != nil || tok == "" {
		t.Fatalf("CreateToken with failing sweep = (%q, %v)", tok, err)
	}
	if got, err := s.PeekToken(ctx, tok); err != nil || got != "new@example.com" {
		t.Fatalf("PeekToken = (%q, %v)", got, err)
	}
	if _, err := db.Exec(`DROP TRIGGER no_delete`); err != nil {
		t.Fatal(err)
	}
	staleRows := func() int {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM magic_link_tokens WHERE token = 'stale'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if _, err := s.CreateToken(ctx, "next@example.com", time.Hour); err != nil {
		t.Fatal(err)
	}
	if staleRows() != 1 {
		t.Error("mint immediately after failed sweep should not re-sweep")
	}
	s.sweepMu.Lock()
	s.lastSweep = s.lastSweep.Add(-magicLinkSweepRetry)
	s.sweepMu.Unlock()
	if _, err := s.CreateToken(ctx, "later@example.com", time.Hour); err != nil {
		t.Fatal(err)
	}
	if staleRows() != 0 {
		t.Error("failed sweep did not retry after magicLinkSweepRetry")
	}
}

func TestAddressLimitIsACooldownALinkOutlives(t *testing.T) {
	cfg := defaultMailAddressRateLimit()
	gap := cfg.Window + cfg.BlockDuration
	if gap > 5*time.Minute {
		t.Errorf("per-address gap = %v, want <= 5m", gap)
	}
	for name, ttl := range map[string]time.Duration{
		"magic link":     NewMagicLinkPlugin(MagicLinkConfig{}).config.TokenTTL,
		"password reset": NewPasswordResetPlugin(PasswordResetConfig{}).cfg.TokenTTL,
	} {
		if ttl <= gap {
			t.Errorf("%s TokenTTL %v does not outlive gap %v", name, ttl, gap)
		}
	}
}

func newSharedMailBudgetRig(t *testing.T, opts ...rigOption) (*authRig, *atomic.Int32) {
	t.Helper()
	var creations atomic.Int32
	tokens := newHookTokenStore()
	tokens.onCreate = func(ctx context.Context, payload string, ttl time.Duration) (string, error) {
		creations.Add(1)
		return tokens.MemoryMagicLinkTokenStore.CreateToken(ctx, payload, ttl)
	}
	mailer := &recordingMailer{}
	base := []rigOption{
		rigProd(),
		rigUserStore(newHookPasswordUserStore()),
		rigConfig(func(c *AuthConfig) { c.SessionCookie, c.SessionTTL = "session_id", time.Hour }),
		rigCore(),
		rigPlugins(
			NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "http://localhost", TokenTTL: time.Hour, TokenStore: tokens, EmailSender: mailer}),
			NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "http://localhost", TokenTTL: time.Hour, TokenStore: tokens, EmailSender: mailer}),
		),
	}
	return newAuthRig(t, append(base, opts...)...), &creations
}

func TestMailAddressRateLimitSharedBySendAndForgot(t *testing.T) {
	rig, creations := newSharedMailBudgetRig(t)
	const addr = "shared@example.com"
	wantCode(t, rig.postJSON("/auth/magic-link/send", map[string]string{"email": addr}), http.StatusOK)
	if creations.Load() != 1 {
		t.Fatalf("first send minted %d, want 1", creations.Load())
	}
	wantCode(t, rig.postJSON("/auth/forgot-password", map[string]string{"email": addr}), http.StatusOK)
	if creations.Load() != 1 {
		t.Errorf("SECURITY: [mail-address-budget] forgot-password minted during shared cooldown (%d creations, want 1)", creations.Load())
	}
	wantCode(t, rig.postJSON("/auth/magic-link/send", map[string]string{"email": "other@example.com"}), http.StatusOK)
	if creations.Load() != 2 {
		t.Errorf("other address throttled by shared budget: %d creations, want 2", creations.Load())
	}
}

func TestMailAddressRateLimitConfigLoosensBothEndpoints(t *testing.T) {
	rig, creations := newSharedMailBudgetRig(t, rigConfig(func(c *AuthConfig) {
		c.MailAddressRateLimit = &RateLimiterConfig{MaxAttempts: 100, Window: time.Minute}
	}))
	for i, path := range []string{"/auth/magic-link/send", "/auth/forgot-password", "/auth/magic-link/send"} {
		wantCode(t, rig.postJSON(path, map[string]string{"email": "loose@example.com"}), http.StatusOK)
		if got := int(creations.Load()); got != i+1 {
			t.Errorf("after %d requests: %d tokens minted, want %d", i+1, got, i+1)
		}
	}
}

// ─── Purge on password reset/change ─────────────────────────────────────────

type purgeHarness struct {
	mgr   *AuthManager
	r     *router.Router
	reset *PasswordResetPlugin
	magic *MagicLinkPlugin
	links *mockEmailSender
	user  *BasicUser
}

func newPurgeHarness(t *testing.T, email string, tokens MagicLinkTokenStore) *purgeHarness {
	t.Helper()
	reset := NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "http://localhost", TokenTTL: time.Hour, EmailSender: &recordingMailer{}})
	links := &mockEmailSender{}
	magic := NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "http://localhost", TokenTTL: time.Hour, EmailSender: links, TokenStore: tokens})
	rig := newAuthRig(t, rigUserStore(newHookPasswordUserStore()), rigConfig(func(c *AuthConfig) {
		c.SessionTTL, c.SessionCookie = time.Hour, "session_id"
	}), rigCore(), rigPlugins(reset, magic))
	u := rig.seedUser(email, "oldpw123").(*BasicUser)
	return &purgeHarness{mgr: rig.mgr, r: rig.router, reset: reset, magic: magic, links: links, user: u}
}

func (h *purgeHarness) post(t *testing.T, path string, body map[string]string, cookie string) int {
	t.Helper()
	var opts []reqOption
	if cookie != "" {
		opts = append(opts, withCookie(&http.Cookie{Name: "session_id", Value: cookie}))
	}
	return serveJSON(h.r, http.MethodPost, path, body, opts...).Code
}

func (h *purgeHarness) mailLink(t *testing.T, addr string) string {
	t.Helper()
	if code := h.post(t, "/auth/magic-link/send", map[string]string{"email": addr}, ""); code != http.StatusOK {
		t.Fatalf("magic-link send = %d", code)
	}
	u, err := url.Parse(h.links.lastURL)
	if err != nil || u.Query().Get("token") == "" {
		t.Fatalf("no token in link %q", h.links.lastURL)
	}
	return u.Query().Get("token")
}

func (h *purgeHarness) linkDead(t *testing.T, tok string) {
	t.Helper()
	if _, err := h.magic.tokenStore.(MagicLinkTokenPeeker).PeekToken(context.Background(), tok); !errors.Is(err, ErrTokenNotFound) {
		t.Fatalf("SECURITY: magic link survived password change (peek err = %v)", err)
	}
}

func TestResetDropsMagicLinks(t *testing.T) {
	for _, stored := range []string{"m@example.com", "Mixed@Example.com"} {
		t.Run(stored, func(t *testing.T) {
			h := newPurgeHarness(t, stored, nil)
			link := h.mailLink(t, stored)
			reset, err := createPurposeToken(context.Background(), h.reset.store, purposeReset, h.user.ID, time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			if code := h.post(t, "/auth/reset-password", map[string]string{"token": reset, "password": "brandnewpw1"}, ""); code != http.StatusOK {
				t.Fatalf("reset = %d", code)
			}
			h.linkDead(t, link)
		})
	}
}

func TestChangeDropsMagicLinks(t *testing.T) {
	for _, stored := range []string{"m@example.com", "Mixed@Example.com"} {
		t.Run(stored, func(t *testing.T) {
			h := newPurgeHarness(t, stored, nil)
			link := h.mailLink(t, stored)
			sess, err := h.mgr.SessionStore().Create(context.Background(), h.user.ID, time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			if code := h.post(t, "/auth/password", map[string]string{"current_password": "oldpw123", "password": "brandnewpw1"}, sess.Token); code != http.StatusOK {
				t.Fatalf("change = %d", code)
			}
			h.linkDead(t, link)
		})
	}
}

type failingLinkPurge struct{ *MemoryMagicLinkTokenStore }

func (failingLinkPurge) DeleteTokensForPayload(context.Context, string) (int, error) {
	return 0, errors.New("purge down")
}

func TestResetFailsIfLinkPurgeFails(t *testing.T) {
	h := newPurgeHarness(t, "m@example.com", failingLinkPurge{NewMemoryMagicLinkTokenStore()})
	reset, err := createPurposeToken(context.Background(), h.reset.store, purposeReset, h.user.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if code := h.post(t, "/auth/reset-password", map[string]string{"token": reset, "password": "brandnewpw1"}, ""); code != http.StatusInternalServerError {
		t.Fatalf("reset with failed link purge = %d, want 500", code)
	}
}

// ─── Races & reaper lifecycle ───────────────────────────────────────────────

func TestMagicLinkCreateRaceSignsIn(t *testing.T) {
	store := newHookUserStore()
	var missed atomic.Bool
	store.onFindByEmail = func(ctx context.Context, email string) (User, string, error) {
		if missed.CompareAndSwap(false, true) {
			return nil, "", ErrUserNotFound
		}
		return store.memoryUserStore.FindByEmail(ctx, email)
	}
	plugin := NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "http://localhost:8080", OnSuccessURL: "/dashboard", TokenTTL: 15 * time.Minute, DevMode: true})
	rig := newAuthRig(t, rigProd(), rigUserStore(store), rigConfig(func(c *AuthConfig) { c.SessionCookie = "session_id" }), rigPlugins(plugin))

	ctx := context.Background()
	const email = "race@example.com"
	u, err := store.memoryUserStore.CreateUserNoPassword(ctx, email, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.memoryUserStore.MarkEmailVerified(ctx, u.GetID()); err != nil {
		t.Fatal(err)
	}
	wantCode(t, confirmMagic(rig.router, mintMagicToken(t, plugin.tokenStore, email, 15*time.Minute)), http.StatusFound)
}

func setupMagicLinkResetRace(t *testing.T, email, oldPW, newPW string) (*claimRig, *hookedUsers, func(), string) {
	t.Helper()
	var hooked *hookedUsers
	c := newClaimRig(t, func(s *EntityUserStore) UserStore {
		hooked = &hookedUsers{EntityUserStore: s}
		return hooked
	})
	wantCode(t, c.json("/auth/register", map[string]string{"email": email, "password": oldPW}, ""), http.StatusAccepted)
	u, _, err := c.store.FindByEmail(context.Background(), email)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.store.MarkEmailVerified(context.Background(), u.GetID()); err != nil {
		t.Fatal(err)
	}
	wantCode(t, c.json("/auth/forgot-password", map[string]string{"email": email}, ""), http.StatusOK)
	_, body := c.resets.snapshot()
	resetTok := extractTokenFromBody(body)
	reset := func() {
		if w := c.json("/auth/reset-password", map[string]string{"token": resetTok, "password": newPW}, ""); w.Code != http.StatusOK {
			t.Errorf("reset-password: %d %s", w.Code, w.Body.String())
		}
	}
	wantCode(t, c.json("/auth/magic-link/send", map[string]string{"email": email}, ""), http.StatusOK)
	return c, hooked, reset, c.links.last(t)
}

func verifyClaimMagicLink(c *claimRig, tok string) *http.Response {
	return c.do(http.MethodPost, "/auth/magic-link/verify", url.Values{"token": {tok}}.Encode(), "application/x-www-form-urlencoded", "").Result()
}

func TestMagicLinkLosesRaceToReset(t *testing.T) {
	const email, oldPW, newPW = "racer@example.com", "old-password-1", "new-password-1"
	t.Run("reset between the redeem and the session", func(t *testing.T) {
		c, hooked, reset, tok := setupMagicLinkResetRace(t, email, oldPW, newPW)
		hooked.arm(1, reset)
		resp := verifyClaimMagicLink(c, tok)
		hooked.mustHaveFired(t)
		if resp.StatusCode == http.StatusFound {
			t.Errorf("magic link racing reset = %d, want refusal", resp.StatusCode)
		}
		if got := liveSessions(t, c, email); got != 0 {
			t.Fatalf("%d live sessions after reset, want 0", got)
		}
	})
	t.Run("no reset", func(t *testing.T) {
		c, _, _, tok := setupMagicLinkResetRace(t, email, oldPW, newPW)
		if resp := verifyClaimMagicLink(c, tok); resp.StatusCode != http.StatusFound {
			t.Fatalf("plain magic link = %d, want 302", resp.StatusCode)
		}
		if got := liveSessions(t, c, email); got != 1 {
			t.Fatalf("%d live sessions, want 1", got)
		}
	})
}

func TestMagicLinkStoreSweepsExpired(t *testing.T) {
	db, ctx := sqltest.OpenMemory(t), context.Background()
	s, err := NewSQLMagicLinkTokenStore(db)
	if err != nil {
		t.Fatalf("NewSQLMagicLinkTokenStore: %v", err)
	}
	if _, err := s.CreateToken(ctx, "stale@example.com", -time.Second); err != nil {
		t.Fatal(err)
	}
	live, err := s.CreateToken(ctx, "live@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM magic_link_tokens WHERE expires_at <= ?`, time.Now().Unix()).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("SECURITY: [magiclink-reaper] %d expired rows survived a later mint", n)
	}
	if _, err := s.PeekToken(ctx, live); err != nil {
		t.Fatalf("live token failed to peek after sweep: %v", err)
	}
}

func TestAuthManagerStopsMagicLinkReaper(t *testing.T) {
	plugin := NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "https://example.com"})
	rig := newAuthRig(t, rigProd(), rigCore(), rigPlugins(plugin))
	ctx := context.Background()
	if err := rig.mgr.OnStart(ctx); err != nil {
		t.Fatalf("OnStart: %v", err)
	}
	firstStopCh := plugin.stopCh
	if err := rig.mgr.OnStart(ctx); err != nil {
		t.Fatalf("repeated OnStart: %v", err)
	}
	if firstStopCh != plugin.stopCh {
		t.Fatal("repeated OnStart launched a second reaper")
	}
	if err := rig.mgr.OnStop(ctx); err != nil {
		t.Fatalf("OnStop: %v", err)
	}
	select {
	case <-firstStopCh:
	default:
		t.Fatal("OnStop did not close reaper stopCh")
	}
	select {
	case <-plugin.reaperDone:
	default:
		t.Fatal("OnStop returned before reaper exited")
	}
}

func TestMemoryMagicLinkStoreReapsExpiredOnMint(t *testing.T) {
	store := NewMemoryMagicLinkTokenStore()
	stale, err := store.CreateToken(context.Background(), "stale@example.com", -time.Second)
	if err != nil {
		t.Fatal(err)
	}
	live, err := store.CreateToken(context.Background(), "live@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	store.mu.RLock()
	_, staleRetained := store.tokens[stale]
	_, liveRetained := store.tokens[live]
	retained := len(store.tokens)
	store.mu.RUnlock()
	if staleRetained || !liveRetained || retained != 1 {
		t.Fatalf("stale=%v live=%v count=%d, want false true 1", staleRetained, liveRetained, retained)
	}
}

func TestMagicLinkPluginRefusesStartAfterStop(t *testing.T) {
	plugin := NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "https://example.com"})
	if err := plugin.OnStop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := plugin.OnStart(context.Background()); err == nil {
		t.Fatal("OnStart after OnStop returned nil, want refusal")
	}
	plugin.lifecycleMu.Lock()
	started, stopCh := plugin.started, plugin.stopCh
	plugin.lifecycleMu.Unlock()
	if started || stopCh != nil {
		t.Fatalf("refused start still launched reaper (started=%v stopCh=%v)", started, stopCh != nil)
	}
}
