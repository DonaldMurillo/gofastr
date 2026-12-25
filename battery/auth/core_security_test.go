package auth

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/internal/scrubtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

// ─── Shared logging capture helper ──────────────────────────────────────────

func captureDefaultLogger(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

// ─── Core plugin rules & edge cases ─────────────────────────────────────────

func TestLoginCrossSitePostsDontBurnLoginBudget(t *testing.T) {
	rl := RateLimiterConfig{MaxAttempts: 2, Window: time.Minute, BlockDuration: time.Minute}
	r := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) { c.LoginRateLimit = &rl }), rigCore())
	r.seedUser("victim@example.com", "supersecret1")
	for range 5 {
		r.postForm("/auth/login", url.Values{"email": {"victim@example.com"}, "password": {"x"}},
			withOrigin("https://evil.example"), withHost("app.example"), withRemoteAddr("203.0.113.9:4444"))
	}
	wantCode(t, r.postJSON("/auth/login", map[string]string{"email": "victim@example.com", "password": "supersecret1"},
		withRemoteAddr("203.0.113.9:4444")), http.StatusOK)
}

func TestSessionCookieAttributes(t *testing.T) {
	cfg := AuthConfig{SessionCookie: "__Host-session", SessionSecure: true}
	rec := httptest.NewRecorder()
	mintSessionCookie(rec, cfg, "tok", time.Now().Add(time.Hour))
	c := rec.Result().Cookies()[0]
	if !c.HttpOnly || !c.Secure || c.Path != "/" || c.SameSite != http.SameSiteStrictMode || c.Domain != "" || c.Value != "tok" {
		t.Errorf("session cookie = %+v, want HttpOnly Secure Path=/ SameSite=Strict no Domain", c)
	}
	rec = httptest.NewRecorder()
	mintSessionCookie(rec, cfg, "", time.Time{})
	c = rec.Result().Cookies()[0]
	if c.MaxAge >= 0 || !c.Expires.Before(time.Unix(1, 0)) || !c.HttpOnly || !c.Secure {
		t.Errorf("logout cookie = %+v, want MaxAge<0, epoch Expires and same flags", c)
	}
}

func TestLoginSessionCreateFailureIsNotATwoFactorFailure(t *testing.T) {
	sessions := newHookSessionStore()
	sessions.onCreate = func(context.Context, string, time.Duration) (*Session, error) {
		return nil, errors.New("session store down")
	}
	r := newAuthRig(t, rigSessionStore(sessions), rigAudit(), rigCore())
	r.seedUser("a@example.com", "supersecret1")
	wantCode(t, r.postJSON("/auth/login", map[string]string{"email": "a@example.com", "password": "supersecret1"}), http.StatusInternalServerError)
	for _, ev := range r.audit.events() {
		if ev.Meta["reason"] == "twofa_failclosed" {
			t.Error("session-store failure was audited as a two-factor failure")
		}
	}
}

func TestLoginRefusedWhenEmailNowNamesAnotherUser(t *testing.T) {
	users := newHookUserStore()
	calls := 0
	users.onFindByEmail = func(ctx context.Context, email string) (User, string, error) {
		u, h, err := users.memoryUserStore.FindByEmail(ctx, email)
		calls++
		if calls > 1 && err == nil {
			return &BasicUser{ID: "someone-else", Email: email}, h, nil
		}
		return u, h, err
	}
	r := newAuthRig(t, rigUserStore(users), rigCore())
	r.seedUser("a@example.com", "supersecret1")
	wantCode(t, r.postJSON("/auth/login", map[string]string{"email": "a@example.com", "password": "supersecret1"}), http.StatusUnauthorized)
}

func TestSanitiseErrMakesURLAndHTMLSafe(t *testing.T) {
	if got := sanitiseErr("a b\n<x>&y=\"z'?#%+\x7f\xc3\xa9ok"); got != "a+b++x++y++z++++++++ok" {
		t.Errorf("sanitiseErr = %q", got)
	}
}

func TestPolicyOptionPrecedenceAltFirst(t *testing.T) {
	o := policyOpts{altFactory: func() component.Component { return nil }, redirect: "/login", block: 403}
	if d := failureDecision(context.Background(), o); d.Kind != app.DecisionRenderAlt {
		t.Errorf("alt+redirect+block = %v, want RenderAlt", d.Kind)
	}
	o.altFactory = nil
	if d := failureDecision(context.Background(), o); d.Kind != app.DecisionRedirect {
		t.Errorf("redirect+block = %v, want Redirect", d.Kind)
	}
}

func TestUpdateRolesEmptyStaysEmpty(t *testing.T) {
	store := NewEntityUserStore(setupTestDB(t), "users")
	ctx := context.Background()
	u, err := store.CreateUser(ctx, "a@example.com", "hash", []string{"admin"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateRoles(ctx, u.GetID(), nil); err != nil {
		t.Fatal(err)
	}
	got, err := store.FindByID(ctx, u.GetID())
	if err != nil || len(got.GetRoles()) != 0 {
		t.Errorf("roles after clearing = (%v, %v), want none", got, err)
	}
}

func TestLinkBaseURLNeedsAHost(t *testing.T) {
	for _, base := range []string{"https://", "http:///path"} {
		if invalidLinkBaseURL(base) == "" {
			t.Errorf("BaseURL %q with no host was accepted", base)
		}
	}
	if why := invalidLinkBaseURL("https://app.example"); why != "" {
		t.Errorf("plain origin refused: %s", why)
	}
}

func TestRegisterStoreFailureIs500(t *testing.T) {
	users := newHookUserStore()
	users.onCreateUser = func(context.Context, string, string, []string) (User, error) {
		return nil, errors.New("db down")
	}
	r := newAuthRig(t, rigUserStore(users), rigCore())
	wantCode(t, r.postJSON("/auth/register", map[string]string{"email": "a@example.com", "password": "supersecret1"}), http.StatusInternalServerError)
}

func TestDuplicateNoticeSenderPanicRecovered(t *testing.T) {
	sent := make(chan string, 1)
	sender := &recordingMailer{onSend: func(_ context.Context, to, _ string) error {
		if to == "first@example.com" {
			panic("sender exploded")
		}
		sent <- to
		return nil
	}}
	r := newAuthRig(t, rigConfig(func(c *AuthConfig) { c.RegisterEmailSender = sender }), rigCore())
	for _, email := range []string{"first@example.com", "second@example.com"} {
		r.seedUser(email, "supersecret1")
		r.postJSON("/auth/register", map[string]string{"email": email, "password": "supersecret1"})
	}
	select {
	case to := <-sent:
		if to != "second@example.com" {
			t.Fatalf("second notice went to %q", to)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("notice after panicking send never arrived: panic took mail worker down")
	}
}

func TestCanonicalizerErrorTextNotEchoed(t *testing.T) {
	r := newAuthRig(t, rigConfig(func(c *AuthConfig) {
		c.CanonicalizeEmail = func(string) (string, error) { return "", errors.New("internal-detail-xyz") }
	}), rigCore())
	rec := r.postJSON("/auth/register", map[string]string{"email": "a@example.com", "password": "supersecret1"})
	wantCode(t, rec, http.StatusBadRequest)
	if strings.Contains(rec.Body.String(), "internal-detail-xyz") {
		t.Errorf("unphrased error text reached caller: %s", rec.Body.String())
	}
}

// ─── Manager rules & plugin ordering ────────────────────────────────────────

type orderPlugin struct {
	name    string
	log     *[]string
	stopErr error
}

func (p *orderPlugin) Name() string            { return p.name }
func (p *orderPlugin) Init(*AuthManager) error { return nil }
func (p *orderPlugin) OnStop(context.Context) error {
	*p.log = append(*p.log, "stop:"+p.name)
	return p.stopErr
}
func (p *orderPlugin) Middleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			*p.log = append(*p.log, "mw:"+p.name)
			next.ServeHTTP(w, r)
		})
	}
}

type swapStorePlugin struct{ store UserStore }

func (p *swapStorePlugin) Name() string              { return "swap" }
func (p *swapStorePlugin) Init(m *AuthManager) error { m.SetUserStore(p.store); return nil }

func TestOwnerExtractorReadsCurrentUser(t *testing.T) {
	ex := owner.GetExtractor()
	if ex == nil {
		t.Fatal("importing battery/auth installs no owner extractor")
	}
	if _, ok := ex(context.Background()); ok {
		t.Error("no user in context yields an owner")
	}
	if _, ok := ex(handler.SetUser(context.Background(), &BasicUser{})); ok {
		t.Error("empty ID yields an owner")
	}
	if id, ok := ex(handler.SetUser(context.Background(), &BasicUser{ID: "u1"})); !ok || id != "u1" {
		t.Errorf("owner = (%v, %v), want (u1, true)", id, ok)
	}
}

func TestZeroSessionTTLDefaultsToSevenDays(t *testing.T) {
	var cfg AuthConfig
	cfg.defaults()
	if cfg.SessionTTL != 7*24*time.Hour || cfg.BasePath != "/auth" {
		t.Errorf("defaults: SessionTTL=%v BasePath=%q", cfg.SessionTTL, cfg.BasePath)
	}
}

func TestDefaultThrottlesInstalledInDevModeToo(t *testing.T) {
	want := map[string]RateLimiterConfig{
		"login":       {MaxAttempts: 30, Window: time.Minute, BlockDuration: 5 * time.Minute},
		"account":     {MaxAttempts: 10, Window: time.Minute, BlockDuration: 15 * time.Minute},
		"register":    {MaxAttempts: 10, Window: time.Minute, BlockDuration: 15 * time.Minute},
		"mailAddress": {MaxAttempts: 1, Window: 2 * time.Minute, BlockDuration: 2 * time.Minute},
	}
	for _, dev := range []bool{false, true} {
		cfg := AuthConfig{DevMode: dev}
		cfg.defaults()
		got := map[string]*RateLimiterConfig{
			"login": cfg.LoginRateLimit, "account": cfg.LoginRateLimitPerAccount,
			"register": cfg.RegisterRateLimit, "mailAddress": cfg.MailAddressRateLimit,
		}
		for k, w := range want {
			if got[k] == nil || !reflect.DeepEqual(*got[k], w) {
				t.Errorf("DevMode=%v %s limit = %+v, want %+v", dev, k, got[k], w)
			}
		}
	}
}

func TestDefaultRolesReturnsACopy(t *testing.T) {
	mgr := New(AuthConfig{JWTSecret: "s", DefaultRoles: []string{"member"}})
	r := mgr.DefaultRoles()
	r[0] = "admin"
	if got := mgr.DefaultRoles(); got[0] != "member" {
		t.Errorf("mutating DefaultRoles changed config: %v", got)
	}
	if got := New(AuthConfig{JWTSecret: "s"}).DefaultRoles(); !slices.Equal(got, []string{"user"}) {
		t.Errorf("empty DefaultRoles = %v, want [user]", got)
	}
}

func TestJWTResolvesAgainstStoreAPluginInstalled(t *testing.T) {
	first, second := newMemoryUserStore(), newMemoryUserStore()
	u := seedUser(t, first, "a@example.com", "supersecret1")
	r := newAuthRig(t, rigConfig(func(c *AuthConfig) { c.JWTSecret = "s"; c.UserStore = first }), rigPlugins(&swapStorePlugin{store: second}))
	j := NewJWTAuth("s", time.Hour)
	j.SetUserStore(first)
	tok, err := j.GenerateToken(u)
	if err != nil {
		t.Fatal(err)
	}
	h := RequireAuth(r.mgr.JWT())(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	wantCode(t, serveReq(h, http.MethodGet, "/", nil, withBearer(tok)), http.StatusUnauthorized)
}

func TestSetUserRolesRefusesUnstorableID(t *testing.T) {
	users := newHookUserStore()
	users.onUpdateRoles = func(context.Context, string, []string) error { return nil }
	sink := &recordingAuditSink{}
	mgr := New(AuthConfig{JWTSecret: "s", UserStore: users, AuditSink: sink, AllowInMemoryStores: true})
	if err := mgr.SetUserRoles(context.Background(), "u\x00", []string{"admin"}); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("SetUserRoles on unstorable id = %v, want ErrUserNotFound", err)
	}
	if sink.count("roles.updated") != 0 {
		t.Error("refused SetUserRoles emitted roles.updated")
	}
}

func TestPluginMiddlewareFirstRegisteredOutermostAndStopReversed(t *testing.T) {
	var log []string
	boom := errors.New("boom")
	mgr := New(AuthConfig{JWTSecret: "s"})
	mgr.Use(&orderPlugin{name: "a", log: &log, stopErr: boom})
	mgr.Use(&orderPlugin{name: "b", log: &log, stopErr: errors.New("second")})
	serveReq(mgr.Middleware()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})), http.MethodGet, "/", nil)
	err := mgr.OnStop(context.Background())
	want := []string{"mw:a", "mw:b", "stop:b", "stop:a"}
	if !slices.Equal(log, want) {
		t.Errorf("order = %v, want %v", log, want)
	}
	if err == nil || errors.Is(err, boom) {
		t.Errorf("OnStop error = %v, want plugin b failure", err)
	}
}

// ─── Sweep rules (accounts, tokens, resolver, argon2, sessions, OAuth PKCE) ─

func TestAccountsRefusePendingSession(t *testing.T) {
	r := newAuthRig(t, rigCore(), rigPlugins(NewAccountsPlugin()))
	u := r.seedUser("p@example.com", "pw123456")
	sess, cookie := r.mintSession(u.GetID())
	_ = r.sessions.(SessionPendingMarker).MarkPendingTwoFactor(context.Background(), sess.Token)
	wantCode(t, r.get("/auth/accounts", withCookie(cookie)), http.StatusForbidden)
}

func TestIssueTokenRefusesBadNameAndNegativeTTL(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	for name, spec := range map[string]TokenSpec{
		"nul name":     {Name: "a\x00b", OwnerKind: OwnerKindUser, OwnerID: "u1"},
		"long name":    {Name: strings.Repeat("n", maxTokenNameBytes+1), OwnerKind: OwnerKindUser, OwnerID: "u1"},
		"negative ttl": {Name: "ok", OwnerKind: OwnerKindUser, OwnerID: "u1", TTL: -time.Second},
	} {
		if _, _, err := IssueToken(context.Background(), ts, spec); !errors.Is(err, ErrInvalidTokenSpec) {
			t.Errorf("%s: IssueToken = %v, want ErrInvalidTokenSpec", name, err)
		}
	}
}

func TestWithTokenPrefixPanicsOnBadBrand(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("WithTokenPrefix accepted invalid brand")
		}
	}()
	WithTokenPrefix("Bad-Brand")
}

func TestHostResolverKeepsItsCanonicalizer(t *testing.T) {
	prev, had := datexport.ResolveIdentity(datexport.IdentityEmail)
	t.Cleanup(func() {
		if had {
			datexport.RegisterIdentityResolver(datexport.IdentityEmail, prev)
		} else {
			datexport.UnregisterIdentityResolver(datexport.IdentityEmail)
		}
	})
	datexport.RegisterIdentityResolver(datexport.IdentityEmail, datexport.DataIdentityResolver{
		Table: "members", IDColumn: "member_id", ValueColumn: "mail",
		Canonicalize: func(s string) string { return "host:" + s },
	})
	_ = newAuthRig(t, rigConfig(func(c *AuthConfig) { c.AllowInMemoryStores = true }))
	res, _ := datexport.ResolveIdentity(datexport.IdentityEmail)
	if res.Canonicalize == nil || res.Canonicalize("x") != "host:x" {
		t.Error("Init replaced host resolver's own canonicalizer")
	}
}

func TestEntitySessionStoreExpiredIsNotFound(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	store := NewEntitySessionStore(db, "sessions")
	sess, err := store.Create(context.Background(), "u1", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	if _, err := store.Get(context.Background(), sess.Token); !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("expired session Get = %v, want ErrSessionNotFound", err)
	}
}

func TestOverlongShapedEmailRefused(t *testing.T) {
	r := newAuthRig(t, rigCore())
	email := strings.Repeat("a", maxEmailLen) + "@x.io"
	wantCode(t, r.postJSON("/auth/register", map[string]string{"email": email, "password": "supersecret1"}), http.StatusBadRequest)
}

func TestCanonicalizerOverrideOutputMustBeStorable(t *testing.T) {
	if _, err := canonicalizeEmailWith(func(string) (string, error) { return "a\x00@x.io", nil }, "a@x.io"); err == nil {
		t.Error("override returning NUL was accepted")
	}
}

func TestMagicLinkClaimRevokesSquatterAPITokens(t *testing.T) {
	c := newClaimRig(t)
	const email, pw = "victim@example.com", "attacker-chosen-pw-1"
	wantCode(t, c.json("/auth/register", map[string]string{"email": email, "password": pw}, ""), http.StatusAccepted)
	uid := c.sessionUser(c.login(email, pw))
	if _, _, err := IssueToken(context.Background(), c.tokens, TokenSpec{Name: "squat", OwnerKind: OwnerKindUser, OwnerID: uid}); err != nil {
		t.Fatal(err)
	}
	c.magicLink(email)
	list, err := c.tokens.List(context.Background(), OwnerKindUser, uid)
	if err != nil {
		t.Fatal(err)
	}
	for _, tk := range list {
		if tk.RevokedAt == nil {
			t.Errorf("token %s survived mailbox owner's claim", tk.ID)
		}
	}
}

func TestEntityStoreGuardedUnlinkRefusesLastMethod(t *testing.T) {
	ctx := context.Background()
	store := NewEntityUserStore(setupTestDB(t), "users")
	if err := store.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	u, err := store.CreateUserNoPassword(ctx, "o@example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.LinkOAuth(ctx, u.GetID(), "google", "g1"); err != nil {
		t.Fatal(err)
	}
	if out, err := store.UnlinkOAuthGuarded(ctx, u.GetID(), "google"); err != nil || out != UnlinkRefusedLast {
		t.Errorf("unlinking only method = (%v, %v), want UnlinkRefusedLast", out, err)
	}
	if err := store.LinkOAuth(ctx, u.GetID(), "github", "h1"); err != nil {
		t.Fatal(err)
	}
	if out, err := store.UnlinkOAuthGuarded(ctx, u.GetID(), "google"); err != nil || out != UnlinkRemoved {
		t.Errorf("unlinking one of two = (%v, %v), want UnlinkRemoved", out, err)
	}
}

func TestArgon2PHCRefusesOversizedParams(t *testing.T) {
	salt := base64.RawStdEncoding.EncodeToString([]byte("0123456789abcdef"))
	key := base64.RawStdEncoding.EncodeToString(make([]byte, 32))
	for _, params := range []string{"m=2097152,t=3,p=2", "m=65536,t=101,p=2", "m=65536,t=3,p=17"} {
		if _, ok := parseArgon2PHC("$argon2id$v=19$" + params + "$" + salt + "$" + key); ok {
			t.Errorf("stored hash with %s parsed", params)
		}
	}
}

func TestMailQueueDetachesFromRequestCancel(t *testing.T) {
	q := newMailQueue("test")
	defer q.stop(context.Background())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got := make(chan error, 1)
	q.enqueue(ctx, "a@example.com", func(sctx context.Context) { got <- sctx.Err() })
	if err := <-got; err != nil {
		t.Errorf("send queued from cancelled request ran cancelled: %v", err)
	}
}

func TestMemorySessionStoreRefusesNegativeTTL(t *testing.T) {
	if _, err := NewMemorySessionStore().Create(context.Background(), "u1", -time.Second); err == nil {
		t.Error("negative ttl minted a session")
	}
}

func TestSessionMiddlewareLoadsNoPendingUser(t *testing.T) {
	r := newAuthRig(t)
	u := r.seedUser("p@example.com", "supersecret1")
	sess, cookie := r.mintSession(u.GetID())
	_ = r.sessions.(SessionPendingMarker).MarkPendingTwoFactor(context.Background(), sess.Token)
	var got User
	h := SessionMiddleware(r.mgr)(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) { got = GetCurrentUser(req.Context()) }))
	serveReq(h, http.MethodGet, "/", nil, withCookie(cookie))
	if got != nil {
		t.Errorf("pending session loaded user %s", got.GetID())
	}
}

func TestResetOfVerifiedAccountEvictsEverything(t *testing.T) {
	c := newClaimRig(t)
	const email, pw = "victim@example.com", "first-password-1"
	wantCode(t, c.json("/auth/register", map[string]string{"email": email, "password": pw}, ""), http.StatusAccepted)
	cookie := c.login(email, pw)
	uid := c.sessionUser(cookie)
	ctx := context.Background()
	if err := c.store.MarkEmailVerified(ctx, uid); err != nil {
		t.Fatal(err)
	}
	if err := c.store.LinkOAuth(ctx, uid, "corp", "planted-1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := IssueToken(ctx, c.tokens, TokenSpec{Name: "planted", OwnerKind: OwnerKindUser, OwnerID: uid}); err != nil {
		t.Fatal(err)
	}
	wantCode(t, c.json("/auth/forgot-password", map[string]string{"email": email}, ""), http.StatusOK)
	_, body := c.resets.snapshot()
	wantCode(t, c.json("/auth/reset-password", map[string]string{"token": extractTokenFromBody(body), "password": "owner-new-pw-1"}, ""), http.StatusOK)
	if _, err := c.mgr.SessionStore().Get(ctx, cookie); err == nil {
		t.Error("session from before reset still resolves")
	}
	if c.linked(uid, "corp") {
		t.Error("OAuth link from before reset survived")
	}
	list, _ := c.tokens.List(ctx, OwnerKindUser, uid)
	for _, tk := range list {
		if tk.RevokedAt == nil {
			t.Errorf("API token %s survived reset", tk.ID)
		}
	}
}

func TestOAuthRedirectSendsPKCEChallenge(t *testing.T) {
	p := NewGoogleProvider("cid", "csec", "http://localhost/cb")
	r := newAuthRig(t, rigProd(), rigPlugins(NewOAuth2Plugin(OAuth2Config{
		Providers: map[string]OAuth2Provider{p.Name(): p}, StateSecret: "test-secret-key-state",
	})))
	w := r.get("/auth/oauth/google")
	loc, err := url.Parse(w.Header().Get("Location"))
	if err != nil || loc.Query().Get("code_challenge") == "" || loc.Query().Get("code_challenge_method") != "S256" {
		t.Errorf("provider redirect %q carries no S256 challenge", w.Header().Get("Location"))
	}
}

func TestOAuthCallbackRefusesAnotherFlowsCookie(t *testing.T) {
	p := &hookOAuthProvider{
		name: "mock", token: &OAuth2Token{AccessToken: "tok"},
		info: &OAuth2UserInfo{ID: "attacker-1", Email: "attacker@evil.example"},
	}
	r := newAuthRig(t, rigProd(), rigPlugins(NewOAuth2Plugin(OAuth2Config{
		Providers: map[string]OAuth2Provider{"mock": p}, StateSecret: "test-secret-key-state",
	})))
	start := func() (string, []*http.Cookie) {
		w := r.get("/auth/oauth/mock")
		loc, _ := url.Parse(w.Header().Get("Location"))
		return loc.Query().Get("state"), w.Result().Cookies()
	}
	attackerState, _ := start()
	_, victimCookies := start()
	cw := r.get("/auth/oauth/mock/callback?state="+url.QueryEscape(attackerState)+"&code=abc", withCookies(victimCookies...))
	if cw.Code == http.StatusFound || cw.Code == http.StatusOK {
		t.Errorf("callback with another flow's state cookie = %d, want refusal", cw.Code)
	}
}

// ─── Auth bypass, 2FA URL & Cache-Control: no-store ─────────────────────────

func TestAuthBypass_ExpiredJWTRejected(t *testing.T) {
	j := NewJWTAuth("test-secret-key", -time.Second)
	tok, err := j.GenerateToken(&BasicUser{ID: "user-1", Email: "alice@example.com", Roles: []string{"user"}})
	if err != nil {
		t.Fatalf("generate token: %v", err)
	}
	if _, err := j.ValidateToken(tok); err == nil {
		t.Errorf("SECURITY: [auth_bypass] expired JWT accepted")
	}
}

func TestAuthBypass_SessionFixationViaCookieInjection(t *testing.T) {
	r := newAuthRig(t, rigCore())
	r.seedUser("victim@example.com", "password123")
	cookieName := r.mgr.Config().SessionCookie
	const attackerCookie = "attacker-known-session-id"
	w := r.postJSON("/auth/login", map[string]string{"email": "victim@example.com", "password": "password123"},
		withCookie(&http.Cookie{Name: cookieName, Value: attackerCookie}))
	wantCode(t, w, http.StatusOK)
	minted := mustCookie(t, w, cookieName).Value
	if minted == "" || minted == attackerCookie {
		t.Fatalf("SECURITY: [auth_bypass] login accepted attacker session token without rotation (%q)", minted)
	}
}

func TestAuthBypass_DefaultBruteForceLimiter(t *testing.T) {
	r := newAuthRig(t, rigCore())
	r.seedUser("target@example.com", "correctpassword")
	successes := 0
	for i := range 20 {
		if w := r.postJSON("/auth/login", map[string]string{"email": "target@example.com", "password": fmt.Sprintf("wrong-password-%d", i)}); w.Code == http.StatusOK {
			successes++
		}
	}
	if successes > 0 {
		t.Errorf("SECURITY: [auth_bypass] %d/20 brute-force attempts succeeded", successes)
	}
	w := r.postJSON("/auth/login", map[string]string{"email": "target@example.com", "password": "correctpassword"})
	if w.Code != http.StatusTooManyRequests {
		t.Errorf("SECURITY: [auth_bypass] correct password accepted after 20 failures (status %d, want 429)", w.Code)
	}
}

func TestAuthBypass_AlgNoneJWTRejected(t *testing.T) {
	j := NewJWTAuth("test-secret-key", time.Hour)
	hdr, _ := json.Marshal(map[string]string{"alg": "none", "typ": "JWT"})
	pay, _ := json.Marshal(map[string]any{
		"sub": "user-1", "email": "attacker@example.com", "roles": []string{"admin"},
		"iss": "gofastr", "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
	})
	forged := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(pay) + "."
	if _, err := j.ValidateToken(forged); err == nil {
		t.Errorf("SECURITY: [auth_bypass] alg:none JWT accepted (CWE-327)")
	}
}

func TestCoreInitRequiresTwoFactorURLWith2FA(t *testing.T) {
	for _, plugins := range [][]AuthPlugin{
		{NewTwoFAPlugin(TwoFAConfig{}), NewCorePlugin()},
		{NewCorePlugin(), NewTwoFAPlugin(TwoFAConfig{})},
	} {
		r := newAuthRig(t, rigProd(), rigNoInit(), rigPlugins(plugins...))
		if err := r.mgr.Init(nil); err == nil || !strings.Contains(err.Error(), "WithTwoFactorURL") {
			t.Errorf("Init = %v, want WithTwoFactorURL refusal", err)
		}
	}
	_ = newAuthRig(t, rigProd(), rigCore())
}

func TestCoreFormLoginOf2FAAccountGoesToTwoFactorURL(t *testing.T) {
	twofa := NewTwoFAPlugin(TwoFAConfig{})
	r := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) { c.SessionCookie = "session_id" }),
		rigPlugins(NewCorePlugin().WithTwoFactorURL("/sign-in/code"), twofa))
	two := r.seedUser("two@example.com", "correct-horse-1")
	r.seedUser("one@example.com", "correct-horse-1")
	if err := twofa.store.SetTwoFA(context.Background(), two.GetID(), &TwoFAState{Secret: "S", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	formLogin := func(email string) string {
		w := r.postForm("/auth/login", url.Values{"email": {email}, "password": {"correct-horse-1"}, "next": {"/dashboard"}})
		wantCode(t, w, http.StatusSeeOther)
		return w.Header().Get("Location")
	}
	if got := formLogin("two@example.com"); got != "/sign-in/code" {
		t.Errorf("2FA form login Location = %q, want /sign-in/code", got)
	}
	if got := formLogin("one@example.com"); got != "/dashboard" {
		t.Errorf("non-2FA form login Location = %q, want /dashboard", got)
	}
}

func TestCredentialResponsesSetNoStore(t *testing.T) {
	r := newAuthRig(t, rigConfig(func(c *AuthConfig) { c.SessionCookie = "session_id" }),
		rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), NewTwoFAPlugin(TwoFAConfig{})))
	r.seedUser("alice@test.com", "testpass")

	lw := r.postJSON("/auth/login", map[string]string{"email": "alice@test.com", "password": "testpass"})
	wantCode(t, lw, http.StatusOK)
	wantNoStore(t, lw)
	cookie := mustCookie(t, lw, "session_id")

	mw := r.get("/auth/me", withCookie(cookie))
	wantCode(t, mw, http.StatusOK)
	wantNoStore(t, mw)

	ew := r.do(http.MethodPost, "/auth/2fa/enroll", nil, withCookie(cookie))
	wantCode(t, ew, http.StatusOK)
	wantNoStore(t, ew)
	secret := decodeJSONMap(t, ew)["secret"].(string)

	code := GenerateTOTP(secret, uint64(time.Now().Unix())/30)
	vw := r.postJSON("/auth/2fa/verify", map[string]string{"code": code}, withCookie(cookie))
	wantCode(t, vw, http.StatusOK)
	wantNoStore(t, vw)

	bw := r.do(http.MethodPost, "/auth/2fa/backup-codes", nil, withCookie(cookie))
	wantCode(t, bw, http.StatusOK)
	wantNoStore(t, bw)

	_, ts, _ := newTokenTestDB(t)
	plugin := NewTokensPlugin(ts)
	_ = newAuthRig(t, rigUserStore(nil), rigPlugins(plugin))
	tw := serveJSON(plugin.createTokenHandler(), http.MethodPost, "/auth/tokens", `{"name":"n"}`,
		withCtx(func(c context.Context) context.Context { return handler.SetUser(c, &BasicUser{ID: "alice"}) }))
	wantCode(t, tw, http.StatusOK)
	wantNoStore(t, tw)
}

func TestAuthListsRedNoStore(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	plugin := NewTokensPlugin(ts)
	_ = newAuthRig(t, rigPlugins(plugin))
	rec := serveReq(plugin.listTokensHandler(), http.MethodGet, "/auth/tokens", nil,
		withCtx(func(c context.Context) context.Context {
			return handler.SetUser(c, &BasicUser{ID: "alice", Roles: []string{"user"}})
		}))
	wantCode(t, rec, http.StatusOK)
	wantNoStore(t, rec)

	r := newAuthRig(t, rigCore(), rigPlugins(NewAccountsPlugin()))
	u := r.seedUser("alice@example.com", "pw123456")
	_, cookie := r.mintSession(u.GetID())
	arec := r.get("/auth/accounts", withCookie(cookie))
	wantCode(t, arec, http.StatusOK)
	wantNoStore(t, arec)
}

// ─── Dev logging, logout fail-closed, name tags & notify panic scrub ────────

func TestMagicLink_DevModeDoesNotLogLiveURL(t *testing.T) {
	buf := captureDefaultLogger(t)
	r := newAuthRig(t, rigProd(), rigPlugins(NewMagicLinkPlugin(MagicLinkConfig{
		BaseURL: "http://localhost:8080", OnSuccessURL: "/dashboard", TokenTTL: 15 * time.Minute, DevMode: true,
	})))
	wantCode(t, r.postJSON("/auth/magic-link/send", map[string]string{"email": "alice@example.com"}), http.StatusOK)
	if logs := buf.String(); strings.Contains(logs, "token=") || strings.Contains(logs, "http://localhost:8080") {
		t.Fatalf("SECURITY: [auth-log] magic-link dev mode logged live takeover URL: %q", logs)
	}
}

func TestPasswordReset_DevModeDoesNotLogLiveURL(t *testing.T) {
	buf := captureDefaultLogger(t)
	r := newAuthRig(t, rigUserStore(newHookPasswordUserStore()), rigCore(),
		rigPlugins(NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "http://localhost", TokenTTL: time.Hour, DevMode: true})))
	r.seedUser("reset@example.com", "oldpw123")
	wantCode(t, r.postJSON("/auth/forgot-password", map[string]string{"email": "reset@example.com"}), http.StatusOK)
	if logs := buf.String(); strings.Contains(logs, "token=") || strings.Contains(logs, "http://localhost/auth/reset-password") {
		t.Fatalf("SECURITY: [auth-log] password-reset dev mode logged live takeover URL: %q", logs)
	}
}

func TestEmailVerification_DevModeDoesNotLogLiveURL(t *testing.T) {
	buf := captureDefaultLogger(t)
	r := newAuthRig(t, rigUserStore(newHookPasswordUserStore()), rigCore(),
		rigPlugins(NewEmailVerificationPlugin(EmailVerificationConfig{BaseURL: "http://localhost", TokenTTL: time.Hour, DevMode: true})))
	r.seedUser("verify@example.com", "pwlong123")
	c := r.loginCookie("verify@example.com", "pwlong123")
	wantCode(t, r.do(http.MethodPost, "/auth/send-verification", nil, withCookie(c)), http.StatusOK)
	if logs := buf.String(); strings.Contains(logs, "token=") || strings.Contains(logs, "http://localhost/auth/verify-email") {
		t.Fatalf("SECURITY: [auth-log] email-verification dev mode logged live takeover URL: %q", logs)
	}
}

func newLogoutFailopenRig(t *testing.T) (*authRig, *Session, *http.Cookie) {
	t.Helper()
	sessions := newHookSessionStore()
	sessions.onDelete = func(context.Context, string) error {
		return errors.New("simulated session-store outage: delete failed")
	}
	r := newAuthRig(t, rigSessionStore(sessions), rigAudit(), rigCore())
	sess, cookie := r.mintSession("u-logout-failopen")
	return r, sess, cookie
}

func assertSessionStillLive(t *testing.T, r *authRig, tok string) {
	t.Helper()
	if _, err := r.sessions.Get(context.Background(), tok); err != nil {
		t.Fatalf("premise broken: session %q not live after failed delete: %v", tok, err)
	}
}

func TestLogoutFailsClosedOnRevokeFailure(t *testing.T) {
	t.Run("json client must not get a 2xx while the revoke failed", func(t *testing.T) {
		r, sess, c := newLogoutFailopenRig(t)
		rr := r.do(http.MethodPost, "/auth/logout", nil, withCookie(c))
		assertSessionStillLive(t, r, sess.Token)
		if got := rr.Header().Get("Clear-Site-Data"); got != "" {
			t.Errorf("failed logout sent Clear-Site-Data %q", got)
		}
		if rr.Code >= 200 && rr.Code < 300 {
			t.Errorf("logout answered %d (2xx) while SessionStore().Delete failed", rr.Code)
		}
	})
	t.Run("form client must not be redirected to the success target while the revoke failed", func(t *testing.T) {
		r, sess, c := newLogoutFailopenRig(t)
		rr := r.postForm("/auth/logout?next=/after-logout", url.Values{}, withCookie(c))
		assertSessionStillLive(t, r, sess.Token)
		if rr.Code == http.StatusSeeOther && rr.Header().Get("Location") == "/after-logout" {
			t.Errorf("logout redirected to /after-logout while Delete failed")
		}
	})
	t.Run("audit ledger must not record session.revoked for a still-live session", func(t *testing.T) {
		r, sess, c := newLogoutFailopenRig(t)
		r.do(http.MethodPost, "/auth/logout", nil, withCookie(c))
		assertSessionStillLive(t, r, sess.Token)
		if n := r.audit.count("session.revoked"); n != 0 {
			t.Errorf("audit recorded %d session.revoked events for a still-live session", n)
		}
	})
}

func TestCleanNameTagsAndHangulFillers(t *testing.T) {
	scotland := "\U0001F3F4\U000E0067\U000E0062\U000E0073\U000E0063\U000E0074\U000E007F"
	if got, err := CleanName("Ana " + scotland); err != nil || got != "Ana "+scotland {
		t.Errorf("CleanName(flag) = (%q, %v), want kept", got, err)
	}
	for _, name := range []string{"Ana\U000E0069\U000E0067\U000E006E", "ㅤ", "Aﾠna"} {
		if _, err := CleanName(name); !errors.Is(err, ErrInvalidName) {
			t.Errorf("CleanName(%q) err = %v, want ErrInvalidName", name, err)
		}
	}
}

func TestCanonicalEmailStripsTagCharacters(t *testing.T) {
	got, err := CanonicalEmail("ow\U000E0078nerㅤ@example.com")
	if err != nil || got != "owner@example.com" {
		t.Errorf("CanonicalEmail = (%q, %v), want owner@example.com", got, err)
	}
}

func TestAuthNotifyRedPanicScrubbed(t *testing.T) {
	sink := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, sink)
	sender := &recordingMailer{onSend: func(context.Context, string, string) error {
		panic("boom \x1b]0;pwned \u202e and \u009bCSI")
	}}
	r := newAuthRig(t, rigConfig(func(c *AuthConfig) { c.RegisterEmailSender = sender }), rigCore())
	for range 2 {
		wantCode(t, r.postJSON("/auth/register", map[string]string{"email": "dup@example.com", "password": "supersecret1"}), http.StatusAccepted)
	}
	var got string
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		if got = sink.Get("panic"); got != "" {
			break
		}
	}
	if got == "" {
		t.Fatalf("duplicate-notice sender panic never reached slog sink (attrs=%v)", sink.Attrs())
	}
	for _, bad := range []string{"\x1b", "\u202e", "\u009b"} {
		if strings.Contains(got, bad) {
			t.Errorf("SECURITY: [auth-notify-panic-scrub] raw %q in panic attr %q", bad, got)
		}
	}
	if !strings.Contains(got, "boom") || !strings.Contains(got, "pwned") {
		t.Errorf("SECURITY: [auth-notify-panic-scrub] visible panic text destroyed: %q", got)
	}
}

// ─── Open redirect & Referer validation ─────────────────────────────────────

func TestOpenRedirect_SafeRelativePath(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		safe        bool
	}{
		{"absolute_url", "https://evil.com", false},
		{"protocol_relative", "//evil.com", false},
		{"javascript_uri", "javascript:alert(1)", false},
		{"backslash_bypass", "/\\evil.com", false},
		{"null_byte", "/\x00evil.com", false},
		{"crlf", "/\r\nLocation: evil.com", false},
		{"encoded_backslash", "/%5Cevil.com", false},
		{"encoded_slash", "/%2F%2Fevil.com", false},
		{"control_char", "/\x01admin", false},
		{"valid_relative", "/dashboard", true},
		{"valid_with_query", "/dashboard?tab=settings", true},
		{"empty", "", false},
		{"no_leading_slash", "dashboard", false},
		{"data_uri", "data:text/html,<script>alert(1)</script>", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := handler.IsSafeRelativePath(tc.input); got != tc.safe {
				t.Errorf("SECURITY: [open_redirect] IsSafeRelativePath(%q) = %v, want %v", tc.input, got, tc.safe)
			}
		})
	}
}

func TestOpenRedirect_SuccessRedirectValidatesNext(t *testing.T) {
	for _, tc := range []struct {
		name, nextURL, fallback, want string
	}{
		{"evil_absolute", "https://evil.com", "/home", "/home"},
		{"protocol_relative", "//evil.com", "/home", "/home"},
		{"valid_relative", "/dashboard", "/home", "/dashboard"},
		{"missing_next", "", "/home", "/home"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/auth/login?next="+tc.nextURL, nil)
			if got := successRedirect(httptest.NewRecorder(), req, tc.fallback); got != tc.want {
				t.Errorf("SECURITY: [open_redirect] successRedirect(%q) = %q, want %q", tc.nextURL, got, tc.want)
			}
		})
	}
}

func TestOpenRedirect_SanitiseErr(t *testing.T) {
	for _, tc := range []struct{ name, input string }{
		{"crlf", "ok\r\nSet-Cookie: evil=true"},
		{"html", "<script>alert(1)</script>"},
		{"url_special", "error&next=/evil#fragment"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitiseErr(tc.input)
			if strings.ContainsAny(got, "\r\n") || strings.Contains(got, "<script>") {
				t.Errorf("SECURITY: [open_redirect] sanitiseErr(%q) = %q", tc.input, got)
			}
		})
	}
}

func TestSafeRefererKeepsPathEscapes(t *testing.T) {
	refReq := func(ref string) string {
		req := httptest.NewRequest(http.MethodPost, "/auth/login", nil)
		req.Header.Set("Referer", ref)
		req.Host = "app.example.com"
		return safeReferer(req)
	}
	for _, ref := range []string{"https://app.example.com/login%3Fnext=/admin?drop=1", "/login%3Fnext=/admin?drop=1"} {
		if got := refReq(ref); got != "/login%3Fnext=/admin" {
			t.Errorf("safeReferer(%q) = %q, want /login%%3Fnext=/admin", ref, got)
		}
	}
	if got := refReq("https://app.example.com/a%23b"); got != "/a%23b" {
		t.Errorf("safeReferer = %q, want /a%%23b", got)
	}
	for _, ref := range []string{"https://app.example.com/%2Fevil.com", "/%2Fevil.com", "/%5Cevil.com"} {
		if got := refReq(ref); got != "" {
			t.Errorf("SECURITY: safeReferer(%q) = %q, want refused", ref, got)
		}
	}
}

func TestOpenRedirect_SafeRefererRejectsCrossOrigin(t *testing.T) {
	for _, tc := range []struct {
		name, referer, host string
		wantSafe            bool
	}{
		{"same_origin", "https://app.example.com/login", "app.example.com", true},
		{"cross_origin", "https://evil.com/login", "app.example.com", false},
		{"empty", "", "app.example.com", false},
		{"different_port", "https://app.example.com:8080/login", "app.example.com", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/auth/login", nil)
			req.Header.Set("Referer", tc.referer)
			req.Host = tc.host
			got := safeReferer(req)
			if (got != "") != tc.wantSafe {
				t.Errorf("SECURITY: [open_redirect] safeReferer(%q, host=%q) = %q, wantSafe=%v", tc.referer, tc.host, got, tc.wantSafe)
			}
		})
	}
}

// ─── RequireAuth, RequireSession, Role gates, Decider & MCP ─────────────────

func TestRequireAuthWiredBeforeInit(t *testing.T) {
	store := newMemoryUserStore()
	u := seedUser(t, store, "a@example.com", "correct horse battery")
	mgr := New(AuthConfig{DevMode: true, JWTSecret: "s3cret-0123456789abcdef", UserStore: store})
	fwApp := framework.NewApp(framework.WithoutDefaultMiddleware())
	mw := RequireAuth(mgr.JWT())
	if err := mgr.Init(fwApp); err != nil {
		t.Fatal(err)
	}
	if !fwApp.AuthenticatorNoted() {
		t.Error("RequireAuth(mgr.JWT()) wired before Init never quieted no-auth banner")
	}
	tok, err := mgr.JWT().GenerateToken(u)
	if err != nil {
		t.Fatal(err)
	}
	var ran string
	h := mw(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if cu := GetCurrentUser(r.Context()); cu != nil {
			ran = cu.GetID()
		}
	}))
	rec := serveReq(h, http.MethodGet, "/x", nil, withBearer(tok))
	if rec.Code != http.StatusOK || ran != u.GetID() {
		t.Errorf("valid JWT: status %d ran=%q, want 200 as %s", rec.Code, ran, u.GetID())
	}
}

func TestRequireAuthNilPanicsAtWiring(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("RequireAuth(nil) did not panic")
		}
	}()
	RequireAuth(nil)
}

func TestNegativeJWTExpiryRefused(t *testing.T) {
	mgr := New(AuthConfig{DevMode: true, JWTSecret: "s3cret-0123456789abcdef", JWTExpiry: -time.Hour, UserStore: newMemoryUserStore()})
	if err := mgr.Init(nil); err == nil {
		t.Error("Init accepted negative JWTExpiry")
	}
}

func TestRequireSessionRedRefusesBearer(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	ctx := context.Background()
	users := newHookUserStore()
	users.onFindByID = func(_ context.Context, id string) (User, error) {
		if id == "u" {
			return &BasicUser{ID: "u"}, nil
		}
		return nil, ErrUserNotFound
	}
	pt, _, err := IssueToken(ctx, ts, TokenSpec{Name: "red", OwnerKind: "user", OwnerID: "u", Scopes: []string{"customers:read"}})
	if err != nil {
		t.Fatal(err)
	}
	hit := false
	chain := TokenMiddleware(users, nil, ts)(RequireSession()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hit = true
		w.WriteHeader(http.StatusOK)
	})))
	rec := serveReq(chain, http.MethodGet, "/admin/dashboard", nil, withBearer(pt))
	if rec.Code != http.StatusUnauthorized || hit {
		t.Errorf("SECURITY: [requiresession-bearer-passthrough] RequireSession returned %d (hit=%v), want 401", rec.Code, hit)
	}

	tokenCtx := WithTokenScopes(handler.SetUser(ctx, &BasicUser{ID: "alice", Roles: []string{"user"}}), []string{"customers:read"})
	if d := SessionPolicy().Decide(tokenCtx); d.Kind == app.DecisionAllow {
		t.Errorf("SECURITY: [requiresession-bearer-passthrough] SessionPolicy allowed token caller")
	}
	adminTokenCtx := WithTokenScopes(handler.SetUser(ctx, &BasicUser{ID: "adm", Roles: []string{"admin"}}), []string{"customers:read"})
	if d := RolePolicy(Roles("admin")).Decide(adminTokenCtx); d.Kind == app.DecisionAllow {
		t.Errorf("SECURITY: [requiresession-bearer-passthrough] RolePolicy allowed token caller")
	}
	if d := RolePolicy(Roles("admin")).Decide(handler.SetUser(ctx, &BasicUser{ID: "adm", Roles: []string{"admin"}})); d.Kind != app.DecisionAllow {
		t.Fatalf("RolePolicy refused plain admin session (Kind=%d)", d.Kind)
	}

	r := newAuthRig(t, rigProd(), rigCore())
	r.seedUser("alice@test.com", "hunter22")
	cookie := r.loginCookie("alice@test.com", "hunter22")
	sessHit := false
	gated := SessionMiddleware(r.mgr)(RequireSession()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sessHit = true
		w.WriteHeader(http.StatusOK)
	})))
	dashRec := serveReq(gated, http.MethodGet, "/admin/dashboard", nil, withCookie(cookie))
	if dashRec.Code != http.StatusOK || !sessHit {
		t.Fatalf("real session cookie refused by RequireSession (%d, hit=%v)", dashRec.Code, sessHit)
	}
}

func assertUnstorableRoleIDRefused(t *testing.T, db *sql.DB, store *EntityUserStore, invalid string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO users (id, email, password_hash, roles) VALUES (?, ?, '', '["user"]')`, invalid, invalid+"@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.FindByID(t.Context(), invalid); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("FindByID accepted unstorable %q: %v", invalid, err)
	}
	if err := store.UpdateRoles(t.Context(), invalid, []string{"admin"}); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("UpdateRoles accepted unstorable %q: %v", invalid, err)
	}
	var roles string
	if err := db.QueryRow(`SELECT roles FROM users WHERE id = ?`, invalid).Scan(&roles); err != nil || roles != `["user"]` {
		t.Errorf("unstorable ID changed roles to %q: %v", roles, err)
	}
}

func TestRoleIDsRefuseUnstorableText(t *testing.T) {
	db := setupTestDB(t)
	t.Cleanup(func() { db.Close() })
	store := NewEntityUserStore(db, "users")
	invalids := []string{"id\x00tail", "id\xff", "id\xe2\x82"}
	for _, inv := range invalids {
		assertUnstorableRoleIDRefused(t, db, store, inv)
	}
	writes := 0
	counter := newHookUserStore()
	counter.onUpdateRoles = func(context.Context, string, []string) error { writes++; return nil }
	mgr := New(AuthConfig{UserStore: counter})
	for _, inv := range invalids {
		if err := mgr.SetUserRoles(t.Context(), inv, []string{"admin"}); !errors.Is(err, ErrUserNotFound) {
			t.Errorf("manager accepted unstorable %q: %v", inv, err)
		}
	}
	if writes != 0 {
		t.Errorf("manager forwarded %d unstorable IDs", writes)
	}
	if _, err := db.Exec(`INSERT INTO users (id, email, password_hash) VALUES (' padded ', 'valid@example.com', '')`); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateRoles(t.Context(), " padded ", []string{"admin"}); err != nil {
		t.Fatalf("exact padded ID refused: %v", err)
	}
	if _, err := store.FindByID(t.Context(), "padded"); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("lookup trimmed an ID: %v", err)
	}
}

func TestSoftDeletedAndBadIDStoreRefused(t *testing.T) {
	ctx := context.Background()
	db := sqltest.OpenMemory(t)
	if _, err := db.Exec(`CREATE TABLE users (
		id TEXT PRIMARY KEY, email TEXT UNIQUE NOT NULL,
		password_hash TEXT NOT NULL DEFAULT '', roles TEXT NOT NULL DEFAULT '[]',
		password_set INTEGER NOT NULL DEFAULT 0, deleted_at DATETIME)`); err != nil {
		t.Fatal(err)
	}
	users := NewEntityUserStore(db, "users")
	r := newAuthRig(t, rigUserStore(users), rigAudit())
	u := seedUser(t, users, "alice@example.com", "supersecret123")
	if err := users.SetUserName(ctx, u.GetID(), "Alice"); err != nil {
		t.Fatalf("SetUserName: %v", err)
	}
	if got, err := users.UserName(ctx, u.GetID()); err != nil || got != "Alice" {
		t.Fatalf("UserName = (%q, %v)", got, err)
	}
	if _, err := db.Exec(`UPDATE users SET deleted_at = ? WHERE id = ?`, time.Now().UTC(), u.GetID()); err != nil {
		t.Fatal(err)
	}
	assertSoftDeletedStoreRefused(t, users, r.mgr, r.audit, u.GetID())
	for _, invalid := range []string{"id\x00tail", "id\xff"} {
		if _, err := db.Exec(`INSERT INTO users (id, email, password_hash, name) VALUES (?, ?, '', 'Raw')`, invalid, invalid+"@example.com"); err != nil {
			t.Fatal(err)
		}
		if _, err := users.UserName(ctx, invalid); !errors.Is(err, ErrUserNotFound) {
			t.Errorf("SECURITY: [unstorable-name] UserName accepted %q: %v", invalid, err)
		}
		if err := users.SetUserName(ctx, invalid, "Changed"); !errors.Is(err, ErrUserNotFound) {
			t.Errorf("SECURITY: [unstorable-name] SetUserName accepted %q: %v", invalid, err)
		}
	}
}

func assertSoftDeletedStoreRefused(t *testing.T, users *EntityUserStore, mgr *AuthManager, sink *recordingAuditSink, id string) {
	t.Helper()
	ctx := context.Background()
	if err := users.UpdateRoles(ctx, id, []string{"admin"}); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("SECURITY: [softdelete-store] UpdateRoles = %v", err)
	}
	if err := mgr.SetUserRoles(ctx, id, []string{"admin"}); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("SECURITY: [softdelete-store] SetUserRoles = %v", err)
	}
	if sink.count("roles.updated") != 0 {
		t.Errorf("SECURITY: [softdelete-store] SetUserRoles emitted roles.updated")
	}
	if got, err := users.UserName(ctx, id); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("SECURITY: [softdelete-store] UserName = (%q, %v)", got, err)
	}
	if err := users.SetUserName(ctx, id, "Mallory"); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("SECURITY: [softdelete-store] SetUserName = %v", err)
	}
}

func roleGateDenier(gated string) access.Decider {
	return func(_ context.Context, roles []string, _ access.Permission, _ access.Ref) access.Decision {
		if len(roles) == 0 || slices.Contains(roles, gated) {
			return access.DecisionDeny
		}
		return access.DecisionAbstain
	}
}

func TestRequireRoleHonorsDecider(t *testing.T) {
	user := &BasicUser{ID: "u1", Email: "u1@example.com", Roles: []string{"editor"}}
	srv := RequireRole("editor")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	wantCode(t, serveReq(srv, http.MethodGet, "/admin/posts", nil,
		withCtx(func(c context.Context) context.Context { return handler.SetUser(c, user) })), http.StatusOK)
	rec := serveReq(srv, http.MethodGet, "/admin/posts", nil,
		withCtx(func(c context.Context) context.Context {
			return access.WithDecider(handler.SetUser(c, user), roleGateDenier("editor"))
		}))
	if rec.Code != http.StatusForbidden {
		t.Errorf("SECURITY: [decider-role] RequireRole returned %d under DecisionDeny, want 403", rec.Code)
	}
}

func TestMCPGatesHonorDecider(t *testing.T) {
	base := handler.SetUser(context.Background(), &BasicUser{ID: "a1", Email: "a1@example.com", Roles: []string{"admin"}})
	if err := MCPUser()(base); err != nil {
		t.Fatalf("MCPUser refused admin: %v", err)
	}
	if err := MCPRole("admin")(base); err != nil {
		t.Fatalf("MCPRole refused admin: %v", err)
	}
	denied := access.WithDecider(base, roleGateDenier("admin"))
	if err := MCPUser()(denied); err == nil {
		t.Errorf("SECURITY: [decider-role] MCPUser admitted caller denied by decider")
	}
	if err := MCPRole("admin")(denied); err == nil {
		t.Errorf("SECURITY: [decider-role] MCPRole admitted caller denied by decider")
	}
}

func TestRoleGateTokenNeedsRoleScope(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	for _, tc := range []struct {
		name     string
		scopes   []string
		wantCode int
	}{
		{"session", nil, http.StatusOK},
		{"unrelated scope", []string{"customers:read"}, http.StatusForbidden},
		{"empty scopes", []string{}, http.StatusForbidden},
		{"role scope", []string{"customers:read", "role:admin"}, http.StatusOK},
		{"role wildcard", []string{"role:*"}, http.StatusOK},
		{"other role", []string{"role:editor"}, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := handler.SetUser(context.Background(), &BasicUser{ID: "u1", Email: "u1@example.com", Roles: []string{"admin"}})
			if tc.scopes != nil {
				ctx = WithTokenScopes(ctx, tc.scopes)
			}
			rec := serveReq(RequireRole("admin")(inner), http.MethodGet, "/admin", nil,
				withCtx(func(context.Context) context.Context { return ctx }))
			if rec.Code != tc.wantCode {
				t.Errorf("RequireRole: got %d, want %d", rec.Code, tc.wantCode)
			}
			if err := MCPRole("admin")(ctx); (err == nil) != (tc.wantCode == http.StatusOK) {
				t.Errorf("MCPRole: err=%v, wantCode=%d", err, tc.wantCode)
			}
		})
	}
}

func TestRolePolicyRedHonorsDecider(t *testing.T) {
	base := handler.SetUser(context.Background(), &BasicUser{ID: "a1", Email: "a1@example.com", Roles: []string{"admin"}})
	pol := RolePolicy(Roles("admin"))
	if d := pol.Decide(base); d.Kind != app.DecisionAllow {
		t.Fatalf("RolePolicy refused plain admin (Kind=%d)", d.Kind)
	}
	if d := pol.Decide(access.WithDecider(base, roleGateDenier("admin"))); d.Kind == app.DecisionAllow {
		t.Errorf("SECURITY: [rolepolicy-decider-bypass] RolePolicy allowed caller denied by decider")
	}
	abstain := access.Decider(func(context.Context, []string, access.Permission, access.Ref) access.Decision {
		return access.DecisionAbstain
	})
	if d := pol.Decide(access.WithDecider(base, abstain)); d.Kind != app.DecisionAllow {
		t.Errorf("SECURITY: [rolepolicy-decider-bypass] RolePolicy refused admin under abstain (Kind=%d)", d.Kind)
	}
}

func TestGatedCustomToolOverTheWire(t *testing.T) {
	sessions := newHookSessionStore()
	sessions.onGet = func(_ context.Context, tok string) (*Session, error) {
		if tok == "tok" {
			return &Session{Token: "tok", UserID: "u1", ExpiresAt: time.Now().Add(time.Hour)}, nil
		}
		return nil, ErrSessionNotFound
	}
	users := newHookUserStore()
	users.onFindByID = func(context.Context, string) (User, error) {
		return &BasicUser{ID: "u1", Email: "u1@example.com", Roles: []string{"admin"}}, nil
	}
	r := newAuthRig(t, rigConfig(func(c *AuthConfig) { c.SessionCookie = "test_session" }), rigSessionStore(sessions), rigUserStore(users))

	server := mcp.NewServer()
	ran := false
	if err := server.RegisterTool("reports_rebuild", "rebuild reports", map[string]any{"type": "object"},
		mcp.Gated(MCPRole("admin"), func(context.Context, map[string]any) (any, error) {
			ran = true
			return map[string]any{"ok": true}, nil
		})); err != nil {
		t.Fatal(err)
	}
	h := SessionMiddleware(r.mgr)(server)
	const payload = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"reports_rebuild","arguments":{}}}`

	anonRec := serveJSON(h, http.MethodPost, "/mcp", payload)
	resp := decodeJSON[struct {
		Error *struct{ Message string } `json:"error"`
	}](t, anonRec)
	if resp.Error == nil || !strings.Contains(resp.Error.Message, "not found") || ran {
		t.Fatalf("anonymous call: body=%s ran=%v", anonRec.Body.String(), ran)
	}

	adminRec := serveJSON(h, http.MethodPost, "/mcp", payload, withCookie(&http.Cookie{Name: "test_session", Value: "tok"}))
	if strings.Contains(adminRec.Body.String(), `"error"`) || !ran {
		t.Fatalf("authenticated admin: body=%s ran=%v", adminRec.Body.String(), ran)
	}
}

func TestMCPRoleRefusesWrongRole(t *testing.T) {
	ctx := handler.SetUser(context.Background(), &BasicUser{ID: "u1", Email: "u1@example.com", Roles: []string{"viewer"}})
	if err := MCPRole("admin")(ctx); err == nil || !strings.Contains(err.Error(), "requires role") {
		t.Fatalf("want role refusal, got %v", err)
	}
	if err := MCPUser()(ctx); err != nil {
		t.Fatalf("MCPUser refused authenticated user: %v", err)
	}
}

// ─── Unstorable path params, API prefix cleaning & private entity audit ─────

type unlinkRecorder struct {
	*EntityUserStore
	providers []string
}

func (s *unlinkRecorder) UnlinkOAuthGuarded(ctx context.Context, userID, provider string) (UnlinkOutcome, error) {
	s.providers = append(s.providers, provider)
	return s.EntityUserStore.UnlinkOAuthGuarded(ctx, userID, provider)
}

func TestUnlinkRefusesUnstorableProvider(t *testing.T) {
	users := &unlinkRecorder{EntityUserStore: NewEntityUserStore(sqltest.OpenMemory(t), "users")}
	if err := users.EnsureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	r := newAuthRig(t, rigUserStore(users), rigCore(), rigPlugins(NewAccountsPlugin()))
	r.seedUser("alice@example.com", "supersecret1")
	c := r.loginCookie("alice@example.com", "supersecret1")
	wantCode(t, r.delete("/auth/unlink/a%FFb", withCookie(c), withRemoteAddr("203.0.113.9:5555")), http.StatusNotFound)
	if len(users.providers) != 0 {
		t.Errorf("store asked to unlink unstorable %q", users.providers)
	}
}

type revokeRecorder struct {
	APITokenStore
	ids []string
}

func (s *revokeRecorder) Revoke(ctx context.Context, id, ownerKind, ownerID string) error {
	s.ids = append(s.ids, id)
	return s.APITokenStore.Revoke(ctx, id, ownerKind, ownerID)
}

func TestRevokeTokenRefusesUnstorableID(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	store := &revokeRecorder{APITokenStore: ts}
	plugin := NewTokensPlugin(store)
	_ = newAuthRig(t, rigPlugins(plugin))
	alice := &BasicUser{ID: "alice", Email: "alice@example.com", Roles: []string{"user"}}
	for _, id := range []string{"a\xffb", "\xc3"} {
		req := httptest.NewRequest(http.MethodDelete, "/auth/tokens/x", nil)
		req.SetPathValue("id", id)
		req = req.WithContext(handler.SetUser(req.Context(), alice))
		rec := httptest.NewRecorder()
		plugin.revokeTokenHandler().ServeHTTP(rec, req)
		wantCode(t, rec, http.StatusNotFound)
	}
	if len(store.ids) != 0 {
		t.Errorf("store asked to revoke unstorable %q", store.ids)
	}
}

var uncleanAPIPrefixes = []string{"v1//api", "./v1/api", "v1/api/.", "v1/x/../api", "/v1/api/"}

func TestAPIScopesCleanThePrefix(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	for _, prefix := range uncleanAPIPrefixes {
		rec := serveReq(RequireAPIScopes(prefix)(ok), http.MethodPost, "/v1/api/customers", nil,
			withCtx(func(c context.Context) context.Context { return WithTokenScopes(c, []string{"customers:read"}) }))
		if rec.Code != http.StatusForbidden {
			t.Errorf("RequireAPIScopes(%q): read-only token got %d, want 403", prefix, rec.Code)
		}
	}
}

func TestBFFGuardCleansTheAPIPrefix(t *testing.T) {
	for _, prefix := range uncleanAPIPrefixes {
		mgr := New(AuthConfig{DevMode: true, UserStore: newMemoryUserStore()})
		fwApp := framework.NewApp(framework.WithAPIPrefix(prefix), WithBFFPosture(mgr, BFFPostureConfig{AllowedOrigins: []string{"https://app.example.com"}}))
		fwApp.Router().Get("/v1/api/check", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		rec := serveReq(fwApp.Router(), http.MethodGet, "/v1/api/check", nil, withOrigin("https://evil.example"))
		if rec.Code != http.StatusForbidden {
			t.Errorf("api prefix %q: foreign Origin got %d, want 403", prefix, rec.Code)
		}
	}
}

func TestVerifyAuthEntitiesPrivate_FlagsDangerousConfig(t *testing.T) {
	reg := framework.NewRegistry()
	crudOn := true
	_ = reg.Register(entity.Define("users", entity.EntityConfig{
		Pagination: &entity.PaginationConfig{}, Fields: UserEntityFields(),
		Exposure: &entity.ExposureConfig{CRUD: &crudOn, MCP: true},
	}))
	var sink bytes.Buffer
	VerifyAuthEntitiesPrivate(reg, "users", "", slog.New(slog.NewTextHandler(&sink, &slog.HandlerOptions{Level: slog.LevelDebug})))
	out := sink.String()
	if !strings.Contains(out, "users") || !strings.Contains(strings.ToLower(out), "warn") || !strings.Contains(out, "UserEntityConfig") {
		t.Errorf("expected WARN naming users and UserEntityConfig; got %q", out)
	}
}

func TestVerifyAuthEntitiesPrivate_SilentOnSafeConfig(t *testing.T) {
	reg := framework.NewRegistry()
	_ = reg.Register(entity.Define("users", UserEntityConfig()))
	_ = reg.Register(entity.Define("sessions", SessionEntityConfig()))
	var sink bytes.Buffer
	VerifyAuthEntitiesPrivate(reg, "users", "sessions", slog.New(slog.NewTextHandler(&sink, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if sink.Len() > 0 {
		t.Errorf("safe config produced log noise: %q", sink.String())
	}
}

func TestVerifyAuthEntitiesPrivate_WarnsOnMissingEntity(t *testing.T) {
	reg := framework.NewRegistry()
	var sink bytes.Buffer
	VerifyAuthEntitiesPrivate(reg, "users", "", slog.New(slog.NewTextHandler(&sink, &slog.HandlerOptions{Level: slog.LevelDebug})))
	out := sink.String()
	if !strings.Contains(out, "not registered yet") || !strings.Contains(out, "users") {
		t.Errorf("expected missing-entity WARN for users; got %q", out)
	}
}

func TestAuditSeesEveryVersion(t *testing.T) {
	crudOn := true
	mkUsers := func(version string) *entity.Entity {
		e := entity.Define("zzr2_users", entity.EntityConfig{
			Table: "zzr2_users",
			Fields: []schema.Field{
				{Name: "email", Type: schema.String},
				{Name: "password_hash", Type: schema.String},
			},
			Exposure: &entity.ExposureConfig{CRUD: &crudOn},
		}.WithTimestamps(false))
		e.Version = version
		return e
	}
	reg := framework.NewRegistry()
	for _, v := range []string{"/api/v1", "/api/v2"} {
		if err := reg.Register(mkUsers(v)); err != nil {
			t.Fatalf("register %s: %v", v, err)
		}
	}
	var buf bytes.Buffer
	VerifyAuthEntitiesPrivate(reg, "zzr2_users", "", slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	if !strings.Contains(buf.String(), "exposed via auto-CRUD/MCP") {
		t.Fatalf("exposure audit never fired for versioned users:\n%s", buf.String())
	}
}
