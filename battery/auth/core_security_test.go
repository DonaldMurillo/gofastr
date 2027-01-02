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
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/internal/devstate"
	"github.com/DonaldMurillo/gofastr/internal/handlertest"
	"github.com/DonaldMurillo/gofastr/internal/scrubtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
	"golang.org/x/crypto/bcrypt"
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
	cookie = &http.Cookie{Name: "session_id", Value: steppedUpSessionCookie(t, vw, "session_id", cookie.Value)}

	bw := r.do(http.MethodPost, "/auth/2fa/backup-codes", nil, withCookie(cookie))
	wantCode(t, bw, http.StatusOK)
	wantNoStore(t, bw)

	_, ts, _ := newTokenTestDB(t)
	plugin := NewTokensPlugin(ts)
	tokRig := newAuthRig(t, rigUserStore(nil), rigPlugins(plugin))
	req := withTestSession(t, tokRig.mgr, bearerRequestWithJSON(http.MethodPost, "/auth/tokens", `{"name":"n"}`), &BasicUser{ID: "alice"})
	tw := httptest.NewRecorder()
	plugin.createTokenHandler().ServeHTTP(tw, req)
	wantCode(t, tw, http.StatusOK)
	wantNoStore(t, tw)
}

func TestAuthListsRedNoStore(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	plugin := NewTokensPlugin(ts)
	tokRig := newAuthRig(t, rigUserStore(nil), rigPlugins(plugin))
	req := withTestSession(t, tokRig.mgr, httptest.NewRequest(http.MethodGet, "/auth/tokens", nil), &BasicUser{ID: "alice", Roles: []string{"user"}})
	rec := httptest.NewRecorder()
	plugin.listTokensHandler().ServeHTTP(rec, req)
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
	if logs := buf.String(); strings.Contains(logs, "token=") || strings.Contains(logs, "http://localhost:8080") { // not-a-secret: test fixture
		t.Fatalf("SECURITY: [auth-log] magic-link dev mode logged live takeover URL: %q", logs)
	}
}

func TestPasswordReset_DevModeDoesNotLogLiveURL(t *testing.T) {
	buf := captureDefaultLogger(t)
	r := newAuthRig(t, rigUserStore(newHookPasswordUserStore()), rigCore(),
		rigPlugins(NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "http://localhost", TokenTTL: time.Hour, DevMode: true})))
	r.seedUser("reset@example.com", "oldpw123")
	wantCode(t, r.postJSON("/auth/forgot-password", map[string]string{"email": "reset@example.com"}), http.StatusOK)
	if logs := buf.String(); strings.Contains(logs, "token=") || strings.Contains(logs, "http://localhost/auth/reset-password") { // not-a-secret: test fixture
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
	if logs := buf.String(); strings.Contains(logs, "token=") || strings.Contains(logs, "http://localhost/auth/verify-email") { // not-a-secret: test fixture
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
	rig := newAuthRig(t, rigUserStore(nil), rigPlugins(plugin))
	alice := &BasicUser{ID: "alice", Email: "alice@example.com", Roles: []string{"user"}}
	for _, id := range []string{"a\xffb", "\xc3"} {
		req := withTestSession(t, rig.mgr, httptest.NewRequest(http.MethodDelete, "/auth/tokens/x", nil), alice)
		req.SetPathValue("id", id)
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

// ─── Password, JWT & middleware basics ──────────────────────────────────────

// testUser is a helper User implementation for tests.
type testUser struct {
	id    string
	email string
	roles []string
}

func (u *testUser) GetID() string      { return u.id }
func (u *testUser) GetEmail() string   { return u.email }
func (u *testUser) GetRoles() []string { return u.roles }

func TestHashAndCheckPassword(t *testing.T) {
	const password = "super-secret-123!" // not-a-secret: test fixture
	hash, err := HashPassword(password)
	if err != nil || hash == "" || hash == password {
		t.Fatalf("HashPassword = (%q, %v)", hash, err)
	}
	if !CheckPassword(password, hash) || CheckPassword("wrong-password", hash) {
		t.Fatal("CheckPassword returned unexpected result")
	}
}

func TestJWTGenerateAndValidate(t *testing.T) {
	j := NewJWTAuth("test-secret-key", time.Hour)
	token, err := j.GenerateToken(&testUser{id: "user-1", email: "alice@example.com", roles: []string{"admin", "editor"}})
	if err != nil || token == "" {
		t.Fatalf("GenerateToken = (%q, %v)", token, err)
	}
	claims, err := j.ValidateToken(token)
	if err != nil {
		t.Fatalf("ValidateToken: %v", err)
	}
	if claims.UserID != "user-1" || claims.Email != "alice@example.com" || !slices.Equal(claims.Roles, []string{"admin", "editor"}) {
		t.Errorf("claims = %+v", claims)
	}
}

func TestJWTExpiredTokenRejected(t *testing.T) {
	j := NewJWTAuth("test-secret-key", -time.Second)
	token, err := j.GenerateToken(&testUser{id: "user-1", email: "alice@example.com", roles: []string{"admin"}})
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	if _, err := j.ValidateToken(token); err == nil {
		t.Fatal("ValidateToken should reject expired tokens")
	}
}

func TestJWTInvalidSignature(t *testing.T) {
	j1, j2 := NewJWTAuth("secret-A", time.Hour), NewJWTAuth("secret-B", time.Hour)
	token, err := j1.GenerateToken(&testUser{id: "user-1", email: "alice@example.com", roles: []string{"admin"}})
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	if _, err := j2.ValidateToken(token); err == nil {
		t.Fatal("ValidateToken should reject token with wrong signature")
	}
}

func TestRequireAuthRejectsMissingToken(t *testing.T) {
	called := false
	srv := RequireAuth(NewJWTAuth("test-secret-key", time.Hour))(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))
	rec := serveReq(srv, http.MethodGet, "/protected", nil)
	if called {
		t.Fatal("inner handler should not be called when token is missing")
	}
	wantCode(t, rec, http.StatusUnauthorized)
}

func TestRequireAuthAcceptsValidToken(t *testing.T) {
	j := NewJWTAuth("test-secret-key", time.Hour)
	token, err := j.GenerateToken(&testUser{id: "user-1", email: "alice@example.com", roles: []string{"admin"}})
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	var gotUser User
	srv := RequireAuth(j)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUser = GetCurrentUser(r.Context())
		w.WriteHeader(http.StatusOK)
	}))
	rec := serveReq(srv, http.MethodGet, "/protected", nil, withBearer(token))
	wantCode(t, rec, http.StatusOK)
	if gotUser == nil || gotUser.GetID() != "user-1" {
		t.Fatalf("gotUser = %v, want user-1", gotUser)
	}
}

func TestRequireRoleRejectsWrongRole(t *testing.T) {
	user := &testUser{id: "user-1", email: "alice@example.com", roles: []string{"editor"}}
	called := false
	srv := RequireRole("admin")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))
	rec := serveReq(srv, http.MethodGet, "/admin-only", nil, withCtx(func(c context.Context) context.Context { return handler.SetUser(c, user) }))
	if called {
		t.Fatal("inner handler should not be called for wrong role")
	}
	wantCode(t, rec, http.StatusForbidden)
}

func TestRequireRoleAcceptsCorrectRole(t *testing.T) {
	user := &testUser{id: "user-1", email: "alice@example.com", roles: []string{"admin", "editor"}}
	called := false
	srv := RequireRole("admin")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))
	rec := serveReq(srv, http.MethodGet, "/admin-only", nil, withCtx(func(c context.Context) context.Context { return handler.SetUser(c, user) }))
	wantCode(t, rec, http.StatusOK)
	if !called {
		t.Fatal("inner handler should be called for correct role")
	}
}

func TestGetCurrentUserNil(t *testing.T) {
	if u := GetCurrentUser(context.Background()); u != nil {
		t.Fatal("expected nil user from empty context")
	}
}

func TestGenerateTokenNilUser(t *testing.T) {
	if _, err := NewJWTAuth("secret", time.Hour).GenerateToken(nil); err == nil {
		t.Fatal("expected error for nil user")
	}
}

// ─── AuthManager construction, CorePlugin routes & lifecycle ────────────────

func TestAuthManager_New(t *testing.T) {
	mgr := New(AuthConfig{JWTSecret: "test-secret"})
	if mgr.Name() != "auth" {
		t.Fatalf("expected name 'auth', got %q", mgr.Name())
	}
	if mgr.SessionStore() == nil {
		t.Fatal("expected default session store")
	}
}

func TestAuthManager_UseRegistersPlugins(t *testing.T) {
	mgr := New(AuthConfig{})
	mgr.Use(NewCorePlugin())
	if _, ok := mgr.Plugin("core"); !ok {
		t.Fatal("core plugin should be registered")
	}
}

func TestAuthManager_UseDuplicatePanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic on duplicate plugin")
		}
	}()
	mgr := New(AuthConfig{})
	mgr.Use(NewCorePlugin())
	mgr.Use(NewCorePlugin())
}

func TestNew_NoCoreRoutesUntilUse(t *testing.T) {
	mgr := New(AuthConfig{DevMode: true})
	if _, ok := mgr.Plugin("core"); ok {
		t.Fatal("New must not install the core plugin; Plugin(\"core\") should be absent until Use")
	}
	wantCode(t, serveReq(mountRoutes(mgr), http.MethodGet, "/auth/me", nil), http.StatusNotFound)

	mgr.Use(NewCorePlugin())
	if _, ok := mgr.Plugin("core"); !ok {
		t.Fatal("Use(NewCorePlugin()) must register the core plugin")
	}
	if err := mgr.Init(nil); err != nil {
		t.Fatalf("Init after Use: %v", err)
	}
	wantCode(t, serveReq(mountRoutes(mgr), http.MethodGet, "/auth/me", nil), http.StatusUnauthorized)
}

func TestCorePlugin_Register(t *testing.T) {
	r := newAuthRig(t, rigCore())
	w := r.postJSON("/auth/register", map[string]string{"email": "new@example.com", "password": "password123"})
	wantCode(t, w, http.StatusAccepted)
	for _, h := range []string{"Cache-Control", "Pragma", "Expires"} {
		if got := w.Header().Get(h); got != "" {
			t.Errorf("registration response %s = %q, want no credential header", h, got)
		}
	}
	resp := decodeJSONMap(t, w)
	if accepted, _ := resp["accepted"].(bool); !accepted {
		t.Fatalf("expected {\"accepted\":true}, got %v", resp)
	}
	u, _, err := r.mgr.UserStore().FindByEmail(context.Background(), "new@example.com")
	if err != nil || u == nil || u.GetEmail() != "new@example.com" {
		t.Fatalf("created user = (%v, %v)", u, err)
	}
}

func TestCorePlugin_LoginLogout(t *testing.T) {
	r := newAuthRig(t, rigCore())
	r.seedUser("alice@test.com", "hunter22")
	w := r.postJSON("/auth/login", map[string]string{"email": "alice@test.com", "password": "hunter22"})
	wantCode(t, w, http.StatusOK)
	if !strings.Contains(w.Header().Get("Set-Cookie"), "session_id=") {
		t.Fatalf("expected session cookie, got %q", w.Header().Get("Set-Cookie"))
	}
	if _, hasToken := decodeJSONMap(t, w)["token"]; !hasToken {
		t.Fatal("expected JWT token in login response")
	}
	cookie := mustCookie(t, w, "session_id")
	wantCode(t, r.do(http.MethodPost, "/auth/logout", nil, withCookie(cookie)), http.StatusNoContent)
}

func TestCorePlugin_LoginBadPassword(t *testing.T) {
	r := newAuthRig(t, rigCore())
	r.seedUser("alice@test.com", "hunter22")
	wantCode(t, r.postJSON("/auth/login", map[string]string{"email": "alice@test.com", "password": "wrong"}), http.StatusUnauthorized)
}

func TestCorePlugin_Me(t *testing.T) {
	r := newAuthRig(t, rigCore())
	r.seedUser("alice@test.com", "hunter22")
	w := r.get("/auth/me", withCookie(r.loginCookie("alice@test.com", "hunter22")))
	wantCode(t, w, http.StatusOK)
	if decodeJSONMap(t, w)["userId"] == nil {
		t.Fatal("expected userId in me response")
	}
}

func TestCorePlugin_MeUnauthenticated(t *testing.T) {
	r := newAuthRig(t, rigCore())
	wantCode(t, r.get("/auth/me"), http.StatusUnauthorized)
}

func TestCorePlugin_RegisterDuplicateEmail(t *testing.T) {
	r := newAuthRig(t, rigCore())
	r.seedUser("alice@test.com", "hunter22")
	// Anti-enumeration: taken address answers uniform 202 {"accepted":true}.
	wantCode(t, r.postJSON("/auth/register", map[string]string{"email": "alice@test.com", "password": "newpass1"}), http.StatusAccepted)
}

func TestAuthManager_PluginLifecycle(t *testing.T) {
	mgr := New(AuthConfig{JWTSecret: "secret", AllowInMemoryStores: true})
	mgr.Use(NewCorePlugin())
	if err := mgr.Init(nil); err != nil {
		t.Fatalf("Init: %v", err)
	}
	ctx := context.Background()
	if err := mgr.OnStart(ctx); err != nil {
		t.Fatalf("OnStart: %v", err)
	}
	if err := mgr.OnStop(ctx); err != nil {
		t.Fatalf("OnStop: %v", err)
	}
}

func TestAuthManager_DevModeMintsJWT(t *testing.T) {
	mgr := New(AuthConfig{DevMode: true})
	mgr.Use(NewCorePlugin())
	if err := mgr.Init(nil); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if mgr.JWT() == nil {
		t.Fatal("DevMode should mint a JWT secret, leaving JWT() non-nil")
	}
}

func TestAuthConfig_DefaultsAreSecure(t *testing.T) {
	var cfg AuthConfig
	cfg.defaults()
	if !cfg.SessionSecure {
		t.Errorf("SessionSecure must default to true; got false")
	}
	if cfg.SessionCookie != "__Host-session" {
		t.Errorf("SessionCookie = %q, want __Host-session", cfg.SessionCookie)
	}
}

func TestAuthConfig_DevMode_RelaxedDefaults(t *testing.T) {
	cfg := AuthConfig{DevMode: true}
	cfg.defaults()
	if cfg.SessionSecure {
		t.Errorf("DevMode must allow Secure=false; got true")
	}
	if cfg.SessionCookie != "session_id" {
		t.Errorf("DevMode SessionCookie = %q, want session_id", cfg.SessionCookie)
	}
}

// costHasher records the bcrypt cost of every hash a login checks.
type costHasher struct{ checked *[]int }

func (costHasher) Hash(p string) (string, error) { return BcryptHasher{}.Hash(p) }
func (h costHasher) Verify(p, hash string) bool {
	cost, _ := bcrypt.Cost([]byte(hash))
	*h.checked = append(*h.checked, cost)
	return BcryptHasher{}.Verify(p, hash)
}

// Hashing is nearly all of a login's time, so this compares the hashes each
// path checks. Timing the two on a busy machine compares its other work.
func TestLogin_TimingSafe_NoEnumerationByResponseTime(t *testing.T) {
	var checked []int
	for _, h := range []PasswordHasher{costHasher{&checked}, BcryptHasher{}} {
		dummyHashes.Delete(hasherKey(h))
		t.Cleanup(func() { dummyHashes.Delete(hasherKey(h)) })
	}
	withDefaultHasher(t, costHasher{&checked})
	r := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) { c.SessionCookie = "session_id" }), rigCore())
	r.seedUser("existing@example.com", "realpassword")
	hashesChecked := func(email string) []int {
		t.Helper()
		checked = nil
		wantCode(t, serveJSON(r.router, http.MethodPost, "/auth/login", map[string]string{"email": email, "password": "wrongpassword"}), http.StatusUnauthorized)
		return checked
	}
	exist, missing := hashesChecked("existing@example.com"), hashesChecked("missing@example.com")
	if !slices.Equal(exist, []int{bcryptCost}) || !slices.Equal(missing, exist) {
		t.Fatalf("login is user-enumerable via timing: a known email checks hashes of cost %v, an unknown one %v; want one of cost %d each", exist, missing, bcryptCost)
	}

	DefaultHasher = BcryptHasher{}
	stored := mustOK(HashPassword("realpassword"))(t)
	if want, got := mustOK(bcrypt.Cost([]byte(stored)))(t), mustOK(bcrypt.Cost([]byte(dummyHashFor(DefaultHasher))))(t); got != want {
		t.Fatalf("login is user-enumerable via timing: the default hasher stores cost %d and the dummy has cost %d", want, got)
	}
}

func TestAuthNotedOnlyWithMiddleware(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*AuthManager, *framework.App) error
		want  bool
	}{
		{"init alone", func(m *AuthManager, a *framework.App) error { return m.Init(a) }, false},
		{"middleware then init", func(m *AuthManager, a *framework.App) error { _ = SessionMiddleware(m); return m.Init(a) }, true},
		{"init then middleware", func(m *AuthManager, a *framework.App) error { err := m.Init(a); _ = SessionMiddleware(m); return err }, true},
		{"manager middleware", func(m *AuthManager, a *framework.App) error { err := m.Init(a); _ = m.Middleware(); return err }, true},
		{"require auth over the manager's JWT", func(m *AuthManager, a *framework.App) error { err := m.Init(a); _ = RequireAuth(m.JWT()); return err }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := framework.NewApp(framework.WithoutDefaultMiddleware())
			m := New(AuthConfig{DevMode: true, UserStore: newMemoryUserStore()})
			if err := tc.setup(m, app); err != nil {
				t.Fatal(err)
			}
			if app.AuthenticatorNoted() != tc.want {
				t.Fatalf("AuthenticatorNoted() = %v, want %v", app.AuthenticatorNoted(), tc.want)
			}
		})
	}
}

// ─── Config TTL, 2FA period & documented defaults ───────────────────────────

func TestNegativeSessionTTLRefused(t *testing.T) {
	err := New(AuthConfig{DevMode: true, SessionTTL: -time.Hour}).Init(nil)
	if err == nil || !strings.Contains(err.Error(), "SessionTTL") {
		t.Fatalf("Init with SessionTTL -1h: err = %v, want SessionTTL refusal", err)
	}
	if got := New(AuthConfig{DevMode: true}).Config().SessionTTL; got != 7*24*time.Hour {
		t.Fatalf("zero SessionTTL defaulted to %v, want 7 days", got)
	}
}

func TestEnrollURLCarriesPeriod(t *testing.T) {
	r := newAuthRig(t, rigProd(),
		rigConfig(func(c *AuthConfig) { c.SessionCookie = "session_id" }),
		rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), NewTwoFAPlugin(TwoFAConfig{Store: NewMemoryTwoFAStore(), Period: 60})),
	)
	r.seedUser("alice@test.com", "testpass")
	cookie := r.loginCookie("alice@test.com", "testpass")
	w := r.do(http.MethodPost, "/auth/2fa/enroll", nil, withCookie(cookie))
	wantCode(t, w, http.StatusOK)
	resp := decodeJSON[struct {
		URL string `json:"url"`
	}](t, w)
	u, err := url.Parse(resp.URL)
	if err != nil {
		t.Fatal(err)
	}
	if got := u.Query().Get("period"); got != "60" {
		t.Fatalf("otpauth period = %q, want 60 (url %s)", got, resp.URL)
	}
	if got := u.Query().Get("digits"); got != "6" {
		t.Fatalf("otpauth digits = %q, want 6", got)
	}
}

func TestDefaultArgon2Cost(t *testing.T) {
	hash, err := Argon2Hasher{}.Hash("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(hash, "$m=65536,t=3,p=2$") {
		t.Errorf("Argon2Hasher{} hashed with %s, want 64 MiB, t=3, p=2", hash)
	}
}

func TestDefaultPasskeyChallengeLasts5Minutes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newPasskeyFixture(t)
		alice := f.session(t, "u-alice")
		for wait, want := range map[time.Duration]bool{5*time.Minute - time.Second: true, 5*time.Minute + time.Second: false} {
			w := f.do(t, "POST", "/passkey/login/options", "", nil)
			var opts struct {
				PublicKey struct {
					Timeout int64 `json:"timeout"`
				} `json:"publicKey"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &opts); err != nil || opts.PublicKey.Timeout != 300_000 {
				t.Errorf("sign-in options timeout = %d ms, want 300000: %v", opts.PublicKey.Timeout, err)
			}
			ch := challengeOf(t, f.do(t, "POST", "/passkey/register/options", alice, nil))
			time.Sleep(wait)
			w = f.do(t, "POST", "/passkey/register", alice, registerBody(newFakeAuthenticator(t, coseAlgES256), ch))
			if got := w.Code == http.StatusCreated; got != want {
				t.Errorf("challenge after %v registered = %v, want %v: %d %s", wait, got, want, w.Code, w.Body)
			}
		}
	})
}

func TestDefaultPasskeyCapIs20(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newPasskeyFixture(t)
		for range 20 {
			f.enrol(t, "u-alice")
			time.Sleep(10 * time.Second)
		}
		if w := f.do(t, "POST", "/passkey/register/options", f.session(t, "u-alice"), nil); w.Code != http.StatusConflict {
			t.Errorf("options for a 21st passkey: %d %s, want 409", w.Code, w.Body)
		}
	})
}

func TestDefaultReauthProofLasts5Minutes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newPasskeyFixture(t)
		a := f.enrol(t, "u-alice")
		f.age(t, a)
		alice := f.session(t, "u-alice")
		for wait, want := range map[time.Duration]bool{5*time.Minute - time.Second: true, 5*time.Minute + time.Second: false} {
			proof := f.proof(t, alice, a, "u-alice")
			time.Sleep(wait)
			if err := f.redeem(alice, proof); (err == nil) != want {
				t.Errorf("proof after %v: %v, want accepted = %v", wait, err, want)
			}
		}
	})
}

func TestDefaultReauthNeedsAPasskeyOneHourOld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newPasskeyFixture(t)
		a := f.enrol(t, "u-alice")
		time.Sleep(time.Hour - 2*time.Second)
		refusedTooNew(t, f.do(t, "POST", "/passkey/reauth/options", f.session(t, "u-alice"), nil), "a passkey just under an hour old")
		time.Sleep(4 * time.Second)
		if w := f.reauth(t, f.session(t, "u-alice"), a, "u-alice"); w.Code != http.StatusOK {
			t.Errorf("step-up with a passkey over an hour old: %d %s", w.Code, w.Body)
		}
	})
}

// ─── Dev people ─────────────────────────────────────────────────────────────

func newDevPeople(t *testing.T) devPeople {
	t.Helper()
	return devPeople{New(AuthConfig{DevMode: true, JWTSecret: "s", UserStore: NewEntityUserStore(setupTestDB(t), "users"), SessionStore: NewMemorySessionStore()})}
}

func TestDevSessionSignsInByEmailOrID(t *testing.T) {
	p := newDevPeople(t)
	ctx := context.Background()
	ada, err := p.DevCreateUser(ctx, "Ada@Example.com", "", []string{"admin"})
	if err != nil {
		t.Fatal(err)
	}
	bob, err := p.DevCreateUser(ctx, "bob@example.com", "a long password", nil)
	if err != nil || !slices.Equal(bob.Roles, p.m.DefaultRoles()) || !slices.Equal(ada.Roles, []string{"admin"}) {
		t.Fatalf("bob = %+v, ada = %+v, %v", bob, ada, err)
	}
	if _, hash, err := p.m.UserStore().FindByEmail(ctx, "bob@example.com"); err != nil || !CheckPassword("a long password", hash) {
		t.Errorf("bob's password does not sign in: %v", err)
	}
	var seen User
	h := SessionMiddleware(p.m)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { seen = GetCurrentUser(r.Context()) }))
	for _, who := range []string{"ada@example.com", "ADA@example.com", ada.ID} {
		cookie, err := p.DevSession(ctx, who)
		if err != nil {
			t.Fatalf("%s: %v", who, err)
		}
		seen = nil
		serveReq(h, http.MethodGet, "/", nil, withCookie(cookie))
		if seen == nil || seen.GetID() != ada.ID {
			t.Errorf("%s signed in as %v", who, seen)
		}
	}
	if _, err := p.DevSession(ctx, "eve@example.com"); err == nil || !strings.Contains(err.Error(), "dev_users") {
		t.Errorf("no such user: %v", err)
	}
	users, total, err := p.DevUsers(ctx, 10)
	if err != nil || total != 2 || len(users) != 2 {
		t.Errorf("users = %+v, %d, %v", users, total, err)
	}
}

func TestDevAccountWithNoRoles(t *testing.T) {
	p := newDevPeople(t)
	made, err := p.DevCreateUser(t.Context(), "none@example.com", "", []string{})
	if err != nil || len(made.Roles) != 0 {
		t.Fatalf("made = %+v, %v", made, err)
	}
	if stored, _, err := p.m.UserStore().FindByEmail(t.Context(), "none@example.com"); err != nil || len(stored.GetRoles()) != 0 {
		t.Errorf("stored = %+v, %v", stored, err)
	}
}

func TestDevAccountWithNoRolesIsOneWrite(t *testing.T) {
	p := newDevPeople(t)
	store := p.m.UserStore().(*EntityUserStore)
	for email, tc := range map[string]struct{ give, want []string }{
		"nil@example.com":   {nil, []string{"user"}},
		"empty@example.com": {[]string{}, []string{}},
	} {
		if _, err := store.CreateUser(t.Context(), email, "hash", tc.give); err != nil {
			t.Fatal(err)
		}
		if u, _, err := store.FindByEmail(t.Context(), email); err != nil || !slices.Equal(u.GetRoles(), tc.want) {
			t.Errorf("SECURITY: [privilege] %s has %v, %v; want %v", email, u.GetRoles(), err, tc.want)
		}
	}
}

func TestDevSessionDoesNotSkipASecondFactor(t *testing.T) {
	p := newDevPeople(t)
	p.m.Use(enrolledCheckerPlugin{})
	ctx := context.Background()
	ada, err := p.DevCreateUser(ctx, "ada@example.com", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cookie, err := p.DevSession(ctx, ada.ID); err == nil || !strings.Contains(err.Error(), "second factor") {
		t.Errorf("SECURITY: [2fa] a dev session was made for a user with a second factor: %v, %v", cookie, err)
	}
	if n := len(p.m.SessionStore().(*MemorySessionStore).sessions); n != 0 {
		t.Errorf("%d pending sessions left behind", n)
	}
}

func TestDevPeopleWithoutAUserStore(t *testing.T) {
	p := devPeople{New(AuthConfig{})}
	if _, err := p.DevCreateUser(t.Context(), "ada@example.com", "", nil); !errors.Is(err, errNoDevStore) {
		t.Errorf("create: %v", err)
	}
	if _, err := p.DevSession(t.Context(), "ada@example.com"); !errors.Is(err, errNoDevStore) {
		t.Errorf("session: %v", err)
	}
}

func TestAttachLeavesTheAppsOwnDevPeople(t *testing.T) {
	record, err := devstate.NewRecorder(t.TempDir(), "127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	defer record.Close()
	t.Setenv("GOFASTR_ENV", "development")
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_DEV_MCP", "")
	t.Setenv(devstate.DirEnv, record.Dir())
	m := newDevPeople(t).m

	app := framework.NewApp()
	m.attach(app)
	if _, ok := app.DevPeople().(devPeople); !ok {
		t.Errorf("without its own, the app has %T", app.DevPeople())
	}
	type ownPeople struct{ framework.DevPeople }
	app = framework.NewApp()
	app.SetDevPeople(ownPeople{})
	m.attach(app)
	if _, ok := app.DevPeople().(ownPeople); !ok {
		t.Errorf("the app's own accounts became %T", app.DevPeople())
	}
}

// ─── Pages hook & design system boundary ────────────────────────────────────

// recordPages is a Pages that records what the battery handed it.
type recordPages struct {
	confirm *ConfirmPageData
	hop     *HopPageData
	locale  string
	headers http.Header
}

func (p *recordPages) MagicLinkConfirm(w http.ResponseWriter, r *http.Request, d ConfirmPageData) {
	p.confirm, p.locale, p.headers = &d, i18n.FromContext(r.Context()).Tag, w.Header().Clone()
	w.WriteHeader(http.StatusOK)
}

func (p *recordPages) Hop(w http.ResponseWriter, r *http.Request, d HopPageData) {
	p.hop, p.headers = &d, w.Header().Clone()
	w.WriteHeader(http.StatusOK)
}

func wantCredentialHeaders(t *testing.T, h http.Header) {
	t.Helper()
	if got := h.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control before Pages = %q, want no-store", got)
	}
	if got := h.Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("Referrer-Policy before Pages = %q, want no-referrer", got)
	}
}

func TestPagesRenderMagicLinkConfirm(t *testing.T) {
	pages := &recordPages{}
	plugin := NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "http://localhost", TokenTTL: time.Hour, DevMode: true})
	r := newAuthRig(t, rigConfig(func(c *AuthConfig) {
		c.SessionCookie = "session_id"
		c.Pages = pages
	}), rigPlugins(plugin))
	token, err := createPurposeToken(context.Background(), plugin.tokenStore, purposeMagicLink, "a<b>@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	r.get("/auth/magic-link/verify?token="+token, withCtx(func(c context.Context) context.Context {
		return i18n.WithContext(c, i18n.Locale{Tag: "fr"})
	}))
	d := pages.confirm
	if d == nil {
		t.Fatal("Pages.MagicLinkConfirm was not called")
	}
	if d.Token != token || d.Action != "/auth/magic-link/verify" {
		t.Errorf("data = token %q action %q", d.Token, d.Action)
	}
	if pages.locale != "fr" {
		t.Errorf("Pages saw locale %q, want fr", pages.locale)
	}
	if d.Words.Title != "Confirm sign-in" || d.Words.Submit != "Sign in" || d.Words.Warning == "" {
		t.Errorf("words = %+v", d.Words)
	}
	if !strings.Contains(string(d.Words.Ask), "<strong>a&lt;b&gt;@example.com</strong>") {
		t.Errorf("SECURITY: Ask = %q, want escaped address inside <strong>", d.Words.Ask)
	}
	wantCredentialHeaders(t, pages.headers)
}

func TestPagesRenderHop(t *testing.T) {
	c := newClaimRig(t)
	pages := &recordPages{}
	c.mgr.config.Pages = pages
	const email, pw = "owner@example.com", "owner-chosen-pw-1"
	c.json("/auth/register", map[string]string{"email": email, "password": pw}, "")
	sess := c.login(email, pw)
	wantCode(t, c.json("/auth/send-verification", map[string]string{}, sess), http.StatusOK)
	_, body := c.verifies.snapshot()
	path := "/auth/verify-email?token=" + url.QueryEscape(extractTokenFromBody(body))
	serveReq(c.r, http.MethodGet, path, nil, withReqHeader("Sec-Fetch-Site", "cross-site"))

	d := pages.hop
	if d == nil {
		t.Fatal("Pages.Hop was not called")
	}
	if d.Target != path || d.Title != "Verifying your email" || d.Continue != "Continue" {
		t.Errorf("hop data = %+v, want target %q", *d, path)
	}
	if got := pages.headers.Get("Refresh"); got != "0;url="+path {
		t.Errorf("Refresh before Pages = %q, want 0;url=%s", got, path)
	}
	wantCredentialHeaders(t, pages.headers)
}

func TestBatteryDoesNotImportTheDesignSystem(t *testing.T) {
	out, err := exec.Command("go", "list", "-f", `{{join .Imports "\n"}}`, ".").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}
	const ui = "github.com/DonaldMurillo/gofastr/framework/ui"
	if !strings.Contains(string(out), "github.com/DonaldMurillo/gofastr/framework\n") {
		t.Fatalf("go list named no framework import\n%s", out)
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		if line == ui || strings.HasPrefix(line, ui+"/") {
			t.Errorf("battery/auth imports %s: draw a screen in battery/auth/authui behind AuthConfig.Pages instead", line)
		}
	}
}

// ─── Display name, user listing, schema fields & owner wiring ───────────────

func TestEntityUserStoreName(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	store := NewEntityUserStore(db, "users")
	ctx := context.Background()
	for range 2 {
		if err := store.EnsureSchema(ctx); err != nil {
			t.Fatalf("ensure schema: %v", err)
		}
	}
	u, err := store.CreateUser(ctx, "ada@example.com", "hash", []string{"user"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	var _ NameStore = store
	if name, err := store.UserName(ctx, u.GetID()); err != nil || name != "" {
		t.Fatalf("new user name = (%q, %v), want empty", name, err)
	}
	if err := store.SetUserName(ctx, u.GetID(), "  Ada Lovelace  "); err != nil {
		t.Fatalf("set name: %v", err)
	}
	if name, err := store.UserName(ctx, u.GetID()); err != nil || name != "Ada Lovelace" {
		t.Fatalf("name = (%q, %v), want trimmed", name, err)
	}
	if err := store.SetUserName(ctx, u.GetID(), ""); err != nil {
		t.Fatalf("clear name: %v", err)
	}
	if name, _ := store.UserName(ctx, u.GetID()); name != "" {
		t.Fatalf("cleared name = %q", name)
	}
	if _, err := store.UserName(ctx, "nobody"); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("unknown UserName: %v", err)
	}
	if err := store.SetUserName(ctx, "nobody", "X"); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("unknown SetUserName: %v", err)
	}
}

func TestCleanNameRefusesUnsafeNames(t *testing.T) {
	for _, bad := range []string{"Ada\nLovelace", "Ada\x1b[31m", "Ada\u202eecalevoL", "\xff\xfe", strings.Repeat("a", MaxNameRunes+1)} {
		if _, err := CleanName(bad); !errors.Is(err, ErrInvalidName) {
			t.Errorf("CleanName(%q) = %v, want ErrInvalidName", bad, err)
		}
	}
	if got, err := CleanName(strings.Repeat("é", MaxNameRunes)); err != nil || got == "" {
		t.Errorf("name at cap refused: %v", err)
	}
	db := setupTestDB(t)
	defer db.Close()
	store := NewEntityUserStore(db, "users")
	ctx := context.Background()
	if err := store.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	u, _ := store.CreateUser(ctx, "ada@example.com", "hash", nil)
	if err := store.SetUserName(ctx, u.GetID(), "Ada\nLovelace"); !errors.Is(err, ErrInvalidName) {
		t.Errorf("store accepted newline name: %v", err)
	}
}

type recordingLister struct {
	*memoryUserStore
	got ListUsersOptions
}

func (r *recordingLister) ListUsers(_ context.Context, opts ListUsersOptions) ([]User, int, error) {
	r.got = opts
	return nil, 0, nil
}

func TestListUsersUnsupportedStore(t *testing.T) {
	mgr := New(AuthConfig{JWTSecret: "test-secret", UserStore: newMemoryUserStore(), DevMode: true})
	users, total, err := mgr.ListUsers(context.Background(), ListUsersOptions{Limit: 10})
	if !errors.Is(err, ErrListUsersUnsupported) || users != nil || total != 0 {
		t.Fatalf("ListUsers = (%v, %d, %v), want nil/0/ErrListUsersUnsupported", users, total, err)
	}
}

func TestListUsersClampsOptions(t *testing.T) {
	for _, tc := range []struct {
		name               string
		in                 ListUsersOptions
		wantLimit, wantOff int
	}{
		{"zero limit → 50", ListUsersOptions{Limit: 0, Offset: 0}, 50, 0},
		{"negative limit → 50", ListUsersOptions{Limit: -1, Offset: 5}, 50, 5},
		{"over max → 500", ListUsersOptions{Limit: 9999, Offset: 0}, 500, 0},
		{"negative offset → 0", ListUsersOptions{Limit: 20, Offset: -3}, 20, 0},
		{"in-range passthrough", ListUsersOptions{Limit: 7, Offset: 14}, 7, 14},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &recordingLister{memoryUserStore: newMemoryUserStore()}
			mgr := New(AuthConfig{JWTSecret: "test-secret", UserStore: rec, DevMode: true})
			if _, _, err := mgr.ListUsers(context.Background(), tc.in); err != nil {
				t.Fatalf("ListUsers: %v", err)
			}
			if rec.got.Limit != tc.wantLimit || rec.got.Offset != tc.wantOff {
				t.Errorf("got %+v, want Limit=%d Offset=%d", rec.got, tc.wantLimit, tc.wantOff)
			}
		})
	}
}

func TestUserEntityFieldsWithAppendsAndPreservesCanon(t *testing.T) {
	got := UserEntityFields().With(
		schema.Field{Name: "username", Type: schema.String, Unique: true},
		schema.Field{Name: "disabled_at", Type: schema.Timestamp},
	)
	canon := UserEntityFields()
	if len(got) != len(canon)+2 {
		t.Fatalf("len(got)=%d, want %d", len(got), len(canon)+2)
	}
	for i, f := range canon {
		if got[i].Name != f.Name {
			t.Fatalf("canon[%d] = %q, want %q", i, got[i].Name, f.Name)
		}
	}
	if got[len(canon)].Name != "username" || got[len(canon)+1].Name != "disabled_at" {
		t.Fatalf("appended = %q, %q", got[len(canon)].Name, got[len(canon)+1].Name)
	}
}

func TestUserEntityFieldsWithDoesNotMutateCanon(t *testing.T) {
	a := UserEntityFields()
	_ = a.With(schema.Field{Name: "added"})
	if b := UserEntityFields(); len(a) != len(b) {
		t.Fatalf("With() leaked into base slice: a=%d b=%d", len(a), len(b))
	}
}

func TestUserEntityFieldsAssignableToSchemaSlice(t *testing.T) {
	var slice []schema.Field = UserEntityFields()
	if len(slice) == 0 {
		t.Fatal("UserEntityFields returned empty slice")
	}
}

func TestAuthInitRegistersOwnerExtractor(t *testing.T) {
	if id, ok := owner.Get(context.Background()); ok {
		t.Fatalf("extractor reported owner on empty ctx (id=%v)", id)
	}
	ctx := handler.SetUser(context.Background(), &BasicUser{ID: "real-user-id-42", Email: "u@example.com", Roles: []string{"user"}})
	gotID, ok := owner.Get(ctx)
	if !ok || gotID != "real-user-id-42" {
		t.Fatalf("owner.Get = (%v, %v), want (real-user-id-42, true)", gotID, ok)
	}
}

func TestAuthExtractorIgnoresUnknownCtxType(t *testing.T) {
	ctx := handler.SetUser(context.Background(), map[string]string{"id": "fake"})
	if _, ok := owner.Get(ctx); ok {
		t.Errorf("extractor returned ok=true for non-User ctx value")
	}
}

func TestAuthExtractorRefusesEmptyID(t *testing.T) {
	ctx := handler.SetUser(context.Background(), &BasicUser{ID: "", Email: "noid@example.com"})
	if _, ok := owner.Get(ctx); ok {
		t.Errorf("extractor accepted empty GetID()")
	}
}

// ─── In-process posture, encode failure & error envelope ────────────────────

func TestInProcessSessionAndCSRF(t *testing.T) {
	app := framework.NewApp()
	app.Use(SessionMiddleware(newAuthRig(t).mgr))
	app.Use(CSRF())
	testInProcessAuthPosture(t, app, http.StatusForbidden)
}

func TestInProcessBFFPosture(t *testing.T) {
	app := framework.NewApp(WithBFFPosture(newAuthRig(t).mgr, BFFPostureConfig{
		AllowedOrigins: []string{"https://app.example.com"},
	}))
	testInProcessAuthPosture(t, app, http.StatusForbidden)
}

func TestInProcessRequireAuth(t *testing.T) {
	app := framework.NewApp()
	app.Use(RequireAuth(NewJWTAuth("inprocess-requireauth", time.Hour)))
	testInProcessAuthPosture(t, app, http.StatusUnauthorized)
}

func testInProcessAuthPosture(t *testing.T, app *framework.App, refused int) {
	t.Helper()
	app.Router().Post("/check", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, _ := handler.GetUser(r.Context()); user == nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	withAlice := withCtx(func(c context.Context) context.Context { return handler.SetUser(c, &BasicUser{ID: "alice"}) })
	for _, tc := range []struct {
		name   string
		h      http.Handler
		opts   []reqOption
		status int
	}{
		{"Local", app.InProcessHandler(), []reqOption{withAlice}, http.StatusNoContent},
		{"AnonymousLocal", app.InProcessHandler(), nil, http.StatusUnauthorized},
		{"Network", app.Router(), []reqOption{withAlice}, refused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantCode(t, serveReq(tc.h, http.MethodPost, "/check", nil, tc.opts...), tc.status)
		})
	}
}

func TestMeAnswersEncodeFailure(t *testing.T) {
	r := newAuthRig(t, rigCore())
	r.mgr.SetUserStore(nil)
	s := newHookSessionStore()
	s.onGet = func(context.Context, string) (*Session, error) {
		return &Session{UserID: "u", ExpiresAt: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}, nil
	}
	r.mgr.SetSessionStore(s)
	w := r.get("/auth/me", withCookie(&http.Cookie{Name: "session_id", Value: "test"}))
	if w.Code != http.StatusInternalServerError || !json.Valid(w.Body.Bytes()) {
		t.Fatalf("response = %d %q; want JSON 500", w.Code, w.Body.String())
	}
}

func TestAuthErrorIsTheHandlerEnvelope(t *testing.T) {
	handlertest.CheckEnvelope(t, func(w http.ResponseWriter, r *http.Request, status int, reason i18n.Phrase) {
		writeAuthError(w, r, status, reason)
	})
}

func TestAuthFieldErrorIsTheHandlerEnvelope(t *testing.T) {
	for _, tc := range []struct {
		reason i18n.Phrase
		field  string
		why    schema.Violation
		want   string
	}{
		{reasonPasswordTooLong, "password", schema.Violation{Reason: schema.ReasonMaxLength, Params: map[string]any{"max": 128}},
			`{"code":422,"error":"password too long","field_reasons":{"password":["max_length"]},"fields":{"password":["must be at most 128 characters"]},"reason":"password_too_long","success":false}`},
		{reasonPasswordsMismatch, "confirm_password", schema.Violation{Reason: reasonConfirmMismatch}, ""},
	} {
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		w := httptest.NewRecorder()
		writeAuthFieldError(w, req, tc.reason, tc.field, tc.why)
		got := strings.TrimSpace(w.Body.String())
		if tc.want != "" && got != tc.want {
			t.Errorf("%s: body %s, want %s", tc.field, got, tc.want)
		}
		ref := httptest.NewRecorder()
		handler.WriteError(ref, req, &handler.Error{Code: http.StatusUnprocessableEntity, Reason: tc.reason, Violations: map[string][]schema.Violation{tc.field: {tc.why}}})
		if want := strings.TrimSpace(ref.Body.String()); got != want {
			t.Errorf("%s: body %s, WriteError sends %s", tc.field, got, want)
		}
		if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
			t.Errorf("%s: answered %d with Cache-Control %q", tc.field, w.Code, w.Header().Get("Cache-Control"))
		}
	}
}

func TestDecodeTokenRefusesWellSignedMalformedTokens(t *testing.T) {
	const secret, issuer = "0123456789abcdef0123456789abcdef", "gofastr"
	enc := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	sign := func(header, payload string) string {
		return header + "." + payload + "." + signHMAC(secret, header+"."+payload)
	}
	header, payload := enc(`{"alg":"HS256","typ":"JWT"}`), enc(`{"sub":"u1","iss":"gofastr","exp":1700000000}`)
	if c, err := decodeToken(secret, issuer, sign(header, payload)); err != nil || c.UserID != "u1" || c.ExpiresAt.Unix() != 1700000000 {
		t.Fatalf("well-formed token: %+v %v", c, err)
	}
	for _, c := range []struct{ want, token string }{
		{"invalid token format", header + "." + payload},
		{"invalid signature", header + "." + payload + "." + signHMAC("another-secret", header+"."+payload)},
		{"decode header", sign("!!", payload)},
		{"unmarshal header", sign(enc("{"), payload)},
		{"unexpected token type", sign(enc(`{"alg":"none","typ":"JWT"}`), payload)},
		{"unexpected token type", sign(enc(`{"alg":"HS256","typ":"at+jwt"}`), payload)},
		{"decode payload", sign(header, "!!")},
		{"unmarshal payload", sign(header, enc(`["u1"]`))},
		{"invalid issuer", sign(header, enc(`{"sub":"u1","iss":"another-app"}`))},
	} {
		if got, err := decodeToken(secret, issuer, c.token); err == nil || !strings.Contains(err.Error(), c.want) || got.UserID != "" {
			t.Errorf("decodeToken = %+v, %v; want %q", got, err, c.want)
		}
	}
}
