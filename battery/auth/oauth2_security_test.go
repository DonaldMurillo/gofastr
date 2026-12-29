package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

// ─── Outbound provider egress (redirect refusal & body caps) ────────────────

type providerEgressSurface struct {
	name string
	call func() error
}

func providerEgressSurfaces(endpoint string) []providerEgressSurface {
	ctx := context.Background()
	g := NewGoogleProvider("cid-test", "client-secret-value", "https://app.example.com/cb")
	g.tokenEndpoint, g.userInfoEndpoint = endpoint, endpoint
	gh := NewGitHubProvider("cid-test", "client-secret-value", "https://app.example.com/cb")
	gh.tokenEndpoint, gh.userInfoEndpoint = endpoint, endpoint
	return []providerEgressSurface{
		{"GoogleProvider.ExchangeCode", func() error { _, err := g.ExchangeCode(ctx, "code-live-xyz"); return err }},
		{"GoogleProvider.RefreshToken", func() error { _, err := g.RefreshToken(ctx, "refresh-live-xyz"); return err }},
		{"GoogleProvider.FetchUserInfo", func() error { _, err := g.FetchUserInfo(ctx, "bearer-live-xyz"); return err }},
		{"GitHubProvider.ExchangeCode", func() error { _, err := gh.ExchangeCode(ctx, "code-live-xyz"); return err }},
		{"GitHubProvider.RefreshToken", func() error { _, err := gh.RefreshToken(ctx, "refresh-live-xyz"); return err }},
		{"GitHubProvider.FetchUserInfo", func() error { _, err := gh.FetchUserInfo(ctx, "bearer-live-xyz"); return err }},
	}
}

func TestProviderFetchRefusesRedirect(t *testing.T) {
	var hits atomic.Int32
	var redirectedBody atomic.Value
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Method == http.MethodPost {
			b, _ := io.ReadAll(r.Body)
			redirectedBody.Store(string(b))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"t","refresh_token":"r","expires_in":3600,"id":"1","email":"a@b.test","login":"a","name":"A","picture":"p"}`))
	}))
	t.Cleanup(target.Close)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/catch", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(origin.Close)

	for _, s := range providerEgressSurfaces(origin.URL) {
		before := hits.Load()
		_ = s.call()
		if got := hits.Load() - before; got != 0 {
			body, _ := redirectedBody.Load().(string)
			t.Errorf("SECURITY: [oauth-redirect] %s followed 307 (%d hits, body=%q)", s.name, got, body)
		}
		redirectedBody.Store("")
	}
}

func TestProviderResponseBodiesCapped(t *testing.T) {
	big := `{"access_token":"` + strings.Repeat("A", 2<<20) + `"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(big))
	}))
	t.Cleanup(srv.Close)
	for _, s := range providerEgressSurfaces(srv.URL) {
		if err := s.call(); err == nil {
			t.Errorf("SECURITY: [oauth-bodycap] %s consumed >1 MiB response without error", s.name)
		}
	}
}

// ─── Link second-factor assurance ───────────────────────────────────────────

const linkAssuranceEmail = "victim@example.com"

func TestOAuthLinkNeedsSecondFactor(t *testing.T) {
	op := NewOAuth2Plugin(OAuth2Config{
		Providers:   map[string]OAuth2Provider{"mock": &stubOAuthProvider{name: "mock", userInfo: &OAuth2UserInfo{ID: "prov-id-1", Email: linkAssuranceEmail, EmailVerified: true}}},
		StateSecret: "test-secret-state-01", TwoFactorURL: "/login/2fa",
	})
	rig := newAuthRig(t, rigProd(),
		rigConfig(func(c *AuthConfig) {
			c.JWTSecret = "link-secret-0123456789abcdef-0123456789abcdef"
			c.SessionCookie = "session_id"
		}),
		rigPlugins(
			NewCorePlugin().WithTwoFactorURL("/login/2fa"),
			NewTwoFAPlugin(TwoFAConfig{RateLimit: &RateLimiterConfig{MaxAttempts: 1000, Window: time.Minute, BlockDuration: time.Minute}}),
			op,
		),
	)
	victim := rig.seedUser(linkAssuranceEmail, "victim-password-1")
	early, owner := rig.loginCookie(linkAssuranceEmail, "victim-password-1"), rig.loginCookie(linkAssuranceEmail, "victim-password-1")
	owner = enrollAccountsTwoFA(t, rig, owner)
	pending := rig.loginCookie(linkAssuranceEmail, "victim-password-1")

	linkCb := func(ck *http.Cookie) int {
		state := mustGenState(t, op, "mock", victim.GetID())
		return rig.get("/auth/oauth/mock/callback?state="+state+"&code=fakecode",
			withReqHeader("Sec-Fetch-Site", "same-origin"), withCookies(&http.Cookie{Name: op.stateCookieName(), Value: state}, ck)).Code
	}
	isLinked := func() bool { _, err := rig.users.FindByOAuth(ctxBg(), "mock", "prov-id-1"); return err == nil }

	wantCode(t, rig.postJSON("/auth/password", map[string]string{"current_password": "victim-password-1", "password": "another-password-1"}, withCookie(early)), http.StatusForbidden)
	for _, tc := range []struct {
		label string
		ck    *http.Cookie
	}{{"pre-enrollment", early}, {"pending", pending}} {
		if w := rig.get("/auth/oauth/mock/link", withCookie(tc.ck)); w.Code != http.StatusForbidden {
			t.Errorf("SECURITY: [oauth-link-second-factor] %s session started link (%d)", tc.label, w.Code)
		}
		if code, linked := linkCb(tc.ck), isLinked(); code != http.StatusForbidden || linked {
			t.Errorf("SECURITY: [oauth-link-second-factor] %s session finished link (%d, linked=%v)", tc.label, code, linked)
		}
	}
	if w := rig.get("/auth/oauth/mock/link", withCookie(owner)); w.Code != http.StatusFound {
		t.Errorf("2FA-verified session could not start link (%d)", w.Code)
	}
	if code, linked := linkCb(owner), isLinked(); code != http.StatusFound || !linked {
		t.Errorf("2FA-verified session could not finish link (%d, linked=%v)", code, linked)
	}
}

// ─── Link survives SameSite=Strict cookie via same-site hop ─────────────────

var hopTarget = regexp.MustCompile(`http-equiv="refresh" content="0;url=([^"]+)"`)

type strictLinkFlow struct {
	r           http.Handler
	store       *linkingUserStore
	session     *http.Cookie
	state       string
	stateCookie *http.Cookie
}

func startStrictLinkFlow(t *testing.T) strictLinkFlow {
	t.Helper()
	_, r, store, mgr := linkFixture(t, &OAuth2UserInfo{ID: "prov-strict", Email: "owner@example.com", Provider: "stub", EmailVerified: true})
	owner := store.preExistingUser("owner@example.com")
	sessCk := &http.Cookie{Name: "session_id", Value: oauthVal(mgr.SessionStore().Create(ctxBg(), owner.GetID(), time.Hour))(t).Token}
	w := serveReq(r, http.MethodGet, "/auth/oauth/stub/link", nil, withCookie(sessCk))
	wantCode(t, w, http.StatusFound)
	loc, _ := url.Parse(w.Header().Get("Location"))
	state, stateCk := loc.Query().Get("state"), mustCookie(t, w, oauthStateCookie)
	if state == "" {
		t.Fatal("link start set no state")
	}
	return strictLinkFlow{r: r, store: store, session: sessCk, state: state, stateCookie: stateCk}
}

func (f strictLinkFlow) callbackURL() string {
	return "/auth/oauth/stub/callback?state=" + url.QueryEscape(f.state) + "&code=c"
}

func (f strictLinkFlow) idpReturn(opts ...reqOption) *httptest.ResponseRecorder {
	return serveReq(f.r, http.MethodGet, f.callbackURL(), nil, append([]reqOption{withReqHeader("Sec-Fetch-Site", "cross-site"), withCookie(f.stateCookie)}, opts...)...)
}

func extractHopTarget(t *testing.T, hop *httptest.ResponseRecorder) string {
	t.Helper()
	m := hopTarget.FindStringSubmatch(hop.Body.String())
	if m == nil {
		t.Fatalf("first hop = %d, not a same-site hop page: %s", hop.Code, hop.Body.String())
	}
	return strings.ReplaceAll(m[1], "&amp;", "&")
}

func (f strictLinkFlow) followHop(t *testing.T, hop *httptest.ResponseRecorder, opts ...reqOption) *httptest.ResponseRecorder {
	t.Helper()
	target := extractHopTarget(t, hop)
	if !strings.HasPrefix(target, "/auth/oauth/stub/callback?") {
		t.Fatalf("hop target %q is not same-origin callback", target)
	}
	return serveReq(f.r, http.MethodGet, target, nil, append([]reqOption{withReqHeader("Sec-Fetch-Site", "same-origin"), withCookie(f.stateCookie)}, opts...)...)
}

func testStrictLinkWithheldAndHop(t *testing.T) {
	f := startStrictLinkFlow(t)
	hop := f.idpReturn()
	wantCode(t, hop, http.StatusOK)
	if f.store.linkCalls != 0 {
		t.Fatal("cross-site hop linked before session check")
	}
	if ck := findCookie(hop, oauthStateCookie); ck != nil && ck.MaxAge < 0 {
		t.Fatal("hop cleared state cookie")
	}
	wantNoStore(t, hop)
	if w := f.followHop(t, hop, withCookie(f.session)); w.Code != http.StatusFound || f.store.linkCalls != 1 {
		t.Fatalf("follow-up = %d (links %d), want 302 and 1", w.Code, f.store.linkCalls)
	}
}

func testStrictLinkNoFetchMeta(t *testing.T) {
	for _, tc := range []struct {
		name               string
		opts               func(strictLinkFlow) []reqOption
		wantCode, wantLink int
	}{
		{"with session", func(f strictLinkFlow) []reqOption { return []reqOption{withCookie(f.session)} }, http.StatusFound, 1},
		{"without session", func(strictLinkFlow) []reqOption { return nil }, http.StatusUnauthorized, 0},
	} {
		f := startStrictLinkFlow(t)
		hop := serveReq(f.r, http.MethodGet, f.callbackURL(), nil, withCookie(f.stateCookie))
		target := extractHopTarget(t, hop)
		if hop.Code != http.StatusOK || f.store.linkCalls != 0 || !strings.Contains(target, handler.SameSiteHopParam+"=1") {
			t.Fatalf("%s: no-Fetch-Metadata return = %d (links %d) target=%q", tc.name, hop.Code, f.store.linkCalls, target)
		}
		w := serveReq(f.r, http.MethodGet, target, nil, append([]reqOption{withCookie(f.stateCookie)}, tc.opts(f)...)...)
		if w.Code != tc.wantCode || f.store.linkCalls != tc.wantLink {
			t.Fatalf("%s: reload = %d (links %d), want %d/%d", tc.name, w.Code, f.store.linkCalls, tc.wantCode, tc.wantLink)
		}
	}
}

func testStrictLinkNoHopOffOrigin(t *testing.T) {
	plugin, _, store, _ := linkFixture(t, &OAuth2UserInfo{ID: "p", Email: "o@example.com", EmailVerified: true})
	owner := store.preExistingUser("o@example.com")
	for _, path := range []string{"//evil.example/cb", "evil.example/cb"} {
		state := mustGenState(t, plugin, "stub", owner.GetID())
		req := httptest.NewRequest(http.MethodGet, "/cb?state="+url.QueryEscape(state)+"&code=c", nil)
		req.URL.Path = path
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		req.AddCookie(&http.Cookie{Name: oauthStateCookie, Value: state})
		if w := httptest.NewRecorder(); plugin.sameSiteHop(w, req, state, "stub") {
			t.Fatalf("hop page for path %q: %s", path, w.Body.String())
		}
	}
}

func testStrictLinkLoginFirstRequest(t *testing.T) {
	_, r, _, _ := linkFixture(t, &OAuth2UserInfo{ID: "p-new", Email: "new@example.com", EmailVerified: true})
	start := serveReq(r, http.MethodGet, "/auth/oauth/stub", nil)
	loc, _ := url.Parse(start.Header().Get("Location"))
	state := loc.Query().Get("state")
	w := serveReq(r, http.MethodGet, "/auth/oauth/stub/callback?state="+url.QueryEscape(state)+"&code=c", nil,
		withReqHeader("Sec-Fetch-Site", "cross-site"), withCookie(&http.Cookie{Name: oauthStateCookie, Value: state}))
	if ck := findCookie(w, "session_id"); w.Code != http.StatusOK || ck == nil || ck.Value == "" || w.Header().Get("Refresh") != "0;url=/" {
		t.Fatalf("cross-site login = %d Refresh %q, want 200 with session & /", w.Code, w.Header().Get("Refresh"))
	}
}

func testStrictLinkRefusalCases(t *testing.T) {
	t.Run("hop without a session still refuses", func(t *testing.T) {
		f := startStrictLinkFlow(t)
		if w := f.followHop(t, f.idpReturn()); w.Code != http.StatusUnauthorized || f.store.linkCalls != 0 {
			t.Fatalf("follow-up without session = %d (links %d)", w.Code, f.store.linkCalls)
		}
	})
	t.Run("no hop for a callback from another browser", func(t *testing.T) {
		f := startStrictLinkFlow(t)
		if w := serveReq(f.r, http.MethodGet, f.callbackURL(), nil, withReqHeader("Sec-Fetch-Site", "cross-site")); w.Code != http.StatusBadRequest || hopTarget.MatchString(w.Body.String()) {
			t.Fatalf("without state cookie = %d, want 400", w.Code)
		}
	})
	t.Run("no hop for a spent state", func(t *testing.T) {
		f := startStrictLinkFlow(t)
		wantCode(t, f.followHop(t, f.idpReturn(), withCookie(f.session)), http.StatusFound)
		if w := f.idpReturn(); w.Code != http.StatusBadRequest || hopTarget.MatchString(w.Body.String()) {
			t.Fatalf("replayed return = %d, want 400", w.Code)
		}
	})
	t.Run("no hop for a forged state", func(t *testing.T) {
		f := startStrictLinkFlow(t)
		f.state += "x"
		f.stateCookie.Value = f.state
		if w := f.idpReturn(); w.Code != http.StatusBadRequest || hopTarget.MatchString(w.Body.String()) {
			t.Fatalf("forged state = %d, want 400", w.Code)
		}
	})
}

func TestOAuthLinkSurvivesStrictCookie(t *testing.T) {
	t.Run("cookie withheld, then the same-site hop", testStrictLinkWithheldAndHop)
	t.Run("no Fetch Metadata hops once", testStrictLinkNoFetchMeta)
	t.Run("no hop when the session rides", func(t *testing.T) {
		f := startStrictLinkFlow(t)
		if w := f.idpReturn(withCookie(f.session)); w.Code != http.StatusFound || f.store.linkCalls != 1 {
			t.Fatalf("with session = %d (links %d), want 302/1", w.Code, f.store.linkCalls)
		}
	})
	t.Run("no hop off this origin", testStrictLinkNoHopOffOrigin)
	t.Run("a login flow completes on its first request", testStrictLinkLoginFirstRequest)
	testStrictLinkRefusalCases(t)
}

// ─── Nonce cap & eviction security ──────────────────────────────────────────

func durableOAuthStates(t *testing.T, p *OAuth2Plugin) {
	t.Helper()
	p.stateStore = mustSQLStateStore(t, sqltest.OpenMemory(t))
}

func fillNonceMap(p *OAuth2Plugin, prefix string, n int, exp time.Time) {
	p.noncesMu.Lock()
	defer p.noncesMu.Unlock()
	for i := 0; len(p.usedNonces) < n; i++ {
		p.usedNonces[fmt.Sprintf("%s-%d", prefix, i)] = exp
	}
	p.lastNonceSweep = time.Now()
}

func TestOAuthCallbackReplayRejectedAfterNonceEviction(t *testing.T) {
	mgr, _ := newOAuth2Manager(t, &mockProvider{
		name:      "mock",
		tokenResp: &OAuth2Token{AccessToken: "test-access-token"}, // not-a-secret: fixture
		userResp:  &OAuth2UserInfo{ID: "eviction-user", Email: "eviction@example.com", EmailVerified: true},
	})
	r := mountOAuth2Routes(mgr)
	p, _ := PluginAs[*OAuth2Plugin](mgr, "oauth2")
	durableOAuthStates(t, p)

	start := serveReq(r, http.MethodGet, "/auth/oauth/mock", nil)
	loc, _ := url.Parse(start.Header().Get("Location"))
	state := loc.Query().Get("state")
	cb := "/auth/oauth/mock/callback?code=callback-code&state=" + url.QueryEscape(state)
	first := httptest.NewRecorder()
	r.ServeHTTP(first, oauthCallbackReq(cb, state))
	wantCode(t, first, http.StatusFound)

	fillNonceMap(p, "later", nonceMaxEntries, time.Now().Add(time.Hour))
	if _, ok := p.validateAndConsumeState(mustGenState(t, p, "mock", ""), "mock"); !ok {
		t.Fatal("fresh flow locked out by full replay map")
	}
	replayed := httptest.NewRecorder()
	r.ServeHTTP(replayed, oauthCallbackReq(cb, state))
	wantCode(t, replayed, http.StatusBadRequest)
}

func TestOAuth2NonceMapHasHardCap(t *testing.T) {
	p := NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-01"})
	durableOAuthStates(t, p)
	now := time.Now()
	fillNonceMap(p, "used", nonceMaxEntries, now.Add(time.Hour))
	p.usedNonces["used-0"], p.lastNonceSweep = now.Add(time.Minute), now

	if _, ok := p.validateAndConsumeState(mustGenState(t, p, "mock", ""), "mock"); !ok {
		t.Fatal("callback refused while replay map was full")
	}
	if _, kept := p.usedNonces["used-0"]; kept {
		t.Error("earliest-expiring entry survived eviction")
	}
	if got, want := len(p.usedNonces), nonceMaxEntries-nonceEvictBatch+1; got != want || got > nonceMaxEntries {
		t.Errorf("after eviction map holds %d entries, want %d", got, want)
	}
}

func TestOAuth2NonceSweepIsRateLimitedAndReclaimsExpired(t *testing.T) {
	p := NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-01"})
	now := time.Now()
	fillNonceMap(p, "live", nonceGCThreshold+1, now.Add(time.Hour))
	p.lastNonceSweep = now

	if _, ok := p.validateAndConsumeState(mustGenState(t, p, "mock", ""), "mock"); !ok || !p.lastNonceSweep.Equal(now) {
		t.Fatal("fresh state refused or sweep ran early")
	}
	p.lastNonceSweep = now.Add(-nonceGCSweepInterval)
	for nonce := range p.usedNonces {
		p.usedNonces[nonce] = now.Add(-time.Second)
	}
	if _, ok := p.validateAndConsumeState(mustGenState(t, p, "mock", ""), "mock"); !ok || len(p.usedNonces) != 1 {
		t.Fatalf("expired entries survived sweep: len=%d", len(p.usedNonces))
	}
}

// ─── resolveOAuthUser decision table & registry keying ──────────────────────

func newResolveManager(t *testing.T, store UserStore) (*OAuth2Plugin, *AuthManager) {
	t.Helper()
	plugin := NewOAuth2Plugin(OAuth2Config{StateSecret: "test-secret-state-01"})
	rig := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) { c.SessionTTL = time.Hour; c.SessionCookie = "session_id" }),
		rigUserStore(store), rigPlugins(plugin))
	return plugin, rig.mgr
}

func TestResolveOAuth_ExistingLink_LogsIn(t *testing.T) {
	store := newMemoryUserStore()
	existing := oauthVal(store.CreateUserNoPassword(ctxBg(), "alice@example.com", []string{"user"}))(t)
	oauthOK(t, store.LinkOAuth(ctxBg(), existing.GetID(), "google", "g-1"))
	plugin, _ := newResolveManager(t, store)
	got, linked, err := plugin.resolveOAuthUser(ctxBg(), store, &OAuth2UserInfo{ID: "g-1", Email: "alice@example.com", Provider: "google", EmailVerified: true})
	if err != nil || linked || got.GetID() != existing.GetID() {
		t.Fatalf("resolve = (%v, %v, %v), want (%q, false, nil)", got, linked, err, existing.GetID())
	}
}

func TestResolveOAuth_VerifiedEmailAndPassword_Refuses(t *testing.T) {
	store := newMemoryUserStore()
	_ = oauthVal(store.CreateUser(ctxBg(), "victim@example.com", "realhash", []string{"user"}))(t)
	plugin, _ := newResolveManager(t, store)
	if _, _, err := plugin.resolveOAuthUser(ctxBg(), store, &OAuth2UserInfo{ID: "attacker-id", Email: "victim@example.com", Provider: "google", EmailVerified: true}); !errors.Is(err, errOAuthEmailCollision) {
		t.Fatalf("err = %v, want errOAuthEmailCollision", err)
	}
}

func TestResolveOAuth_VerifiedEmailAndPasswordless_AutoLinks(t *testing.T) {
	store := newMemoryUserStore()
	existing := oauthVal(store.CreateUserNoPassword(ctxBg(), "alice@example.com", []string{"user"}))(t)
	oauthOK(t, store.MarkEmailVerified(ctxBg(), existing.GetID()))
	plugin, _ := newResolveManager(t, store)
	info := &OAuth2UserInfo{ID: "g-1", Email: "alice@example.com", Provider: "google", EmailVerified: true}
	if got, linked, err := plugin.resolveOAuthUser(ctxBg(), store, info); err != nil || !linked || got.GetID() != existing.GetID() {
		t.Fatalf("first = (%v, %v, %v)", got, linked, err)
	}
	if got, linked, err := plugin.resolveOAuthUser(ctxBg(), store, info); err != nil || linked || got.GetID() != existing.GetID() {
		t.Fatalf("second = (%v, %v, %v)", got, linked, err)
	}
}

func TestResolveOAuth_UnverifiedEmail_DoesNotMatchPasswordAccount(t *testing.T) {
	store := newMemoryUserStore()
	victim := oauthVal(store.CreateUser(ctxBg(), "victim@example.com", "realhash", []string{"user"}))(t)
	plugin, _ := newResolveManager(t, store)
	_, _, err := plugin.resolveOAuthUser(ctxBg(), store, &OAuth2UserInfo{ID: "attacker-id", Email: "victim@example.com", Provider: "google"})
	if err == nil || errors.Is(err, errOAuthEmailCollision) {
		t.Fatalf("err = %v, want non-nil non-collision", err)
	}
	if linked, lerr := store.FindByOAuth(ctxBg(), "google", "attacker-id"); !errors.Is(lerr, ErrUserNotFound) {
		t.Fatalf("TAKEOVER REGRESSION: FindByOAuth = (%v, %v)", linked, lerr)
	}
	if accts, _ := store.ListAccounts(ctxBg(), victim.GetID()); len(accts) != 0 {
		t.Fatalf("victim gained OAuth links: %+v", accts)
	}
}

func TestResolveOAuth_UnverifiedEmail_NoExistingAccount_CreatesFresh(t *testing.T) {
	store := newMemoryUserStore()
	plugin, _ := newResolveManager(t, store)
	if got, linked, err := plugin.resolveOAuthUser(ctxBg(), store, &OAuth2UserInfo{ID: "g-fresh", Email: "fresh@example.com", Provider: "google"}); err != nil || !linked || got.GetID() == "" {
		t.Fatalf("resolve = (%v, %v, %v)", got, linked, err)
	}
}

func TestResolveOAuth_NoMatch_CreatesAndLinks(t *testing.T) {
	store := newMemoryUserStore()
	plugin, _ := newResolveManager(t, store)
	if got, linked, err := plugin.resolveOAuthUser(ctxBg(), store, &OAuth2UserInfo{ID: "g-1", Email: "fresh@example.com", Provider: "google", EmailVerified: true}); err != nil || !linked || got.GetID() == "" {
		t.Fatalf("resolve = (%v, %v, %v)", got, linked, err)
	}
	_ = oauthVal(store.FindByOAuth(ctxBg(), "google", "g-1"))(t)
}

func TestResolveOAuth_NoLinker_FailsClosed(t *testing.T) {
	store := &staticUserStore{byID: map[string]User{"u-1": &BasicUser{ID: "u-1", Email: "x@x.com", Roles: []string{"user"}}}}
	p := NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-1"})
	if _, _, err := p.resolveOAuthUser(ctxBg(), store, &OAuth2UserInfo{ID: "g-1", Email: "x@x.com", Provider: "google", EmailVerified: true}); !errors.Is(err, errOAuthNoLinker) {
		t.Fatalf("err = %v, want errOAuthNoLinker", err)
	}
}

func TestResolveOAuth_LookupError_FailsClosed(t *testing.T) {
	store := &flakyUserStore{err: errors.New("connection refused")}
	plugin, _ := newResolveManager(t, store)
	if _, _, err := plugin.resolveOAuthUser(ctxBg(), store, &OAuth2UserInfo{ID: "g-1", Email: "x@x.com", Provider: "google", EmailVerified: true}); !errors.Is(err, errOAuthLookupFailed) {
		t.Fatalf("err = %v, want errOAuthLookupFailed", err)
	}
}

func TestResolveOAuth_HasPasswordError_FailsClosed(t *testing.T) {
	store := newHookUserStore()
	store.onHasPassword = func(context.Context, string) (bool, error) { return false, errors.New("password store unreachable") }
	_ = oauthVal(store.CreateUser(ctxBg(), "victim@example.com", "realhash", []string{"user"}))(t)
	plugin, _ := newResolveManager(t, store)
	if _, _, err := plugin.resolveOAuthUser(ctxBg(), store, &OAuth2UserInfo{ID: "attacker-id", Email: "victim@example.com", Provider: "google", EmailVerified: true}); !errors.Is(err, errOAuthLookupFailed) {
		t.Fatalf("err = %v, want errOAuthLookupFailed", err)
	}
}

func countMatchingLinks(t *testing.T, store *memoryUserStore, userID, provider, providerID string) int {
	t.Helper()
	n := 0
	for _, a := range oauthVal(store.ListAccounts(ctxBg(), userID))(t) {
		if a.Provider == provider && a.ProviderID == providerID {
			n++
		}
	}
	return n
}

func TestResolveOAuth_ConcurrentSameIdentityProducesOneLink(t *testing.T) {
	store := newMemoryUserStore()
	plugin, _ := newResolveManager(t, store)
	info := &OAuth2UserInfo{ID: "g-race", Email: "racer@example.com", Provider: "google", EmailVerified: true}
	var wg sync.WaitGroup
	var succeeded atomic.Int32
	start := make(chan struct{})
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if u, _, err := plugin.resolveOAuthUser(ctxBg(), store, info); err == nil && u != nil && u.GetID() != "" {
				succeeded.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if succeeded.Load() == 0 {
		t.Fatal("at least one goroutine must succeed")
	}
	got := oauthVal(store.FindByOAuth(ctxBg(), "google", "g-race"))(t)
	if count := countMatchingLinks(t, store, got.GetID(), "google", "g-race"); count != 1 {
		t.Fatalf("found %d link rows, want 1", count)
	}
}

func sessionUserFromResp(t *testing.T, mgr *AuthManager, w *httptest.ResponseRecorder) string {
	t.Helper()
	return oauthVal(mgr.SessionStore().Get(ctxBg(), mustCookie(t, w, "session_id").Value))(t).UserID
}

func TestOAuthLinksKeyedToRegistryName(t *testing.T) {
	store := newLinkingUserStore()
	plugin := NewOAuth2Plugin(OAuth2Config{
		Providers: map[string]OAuth2Provider{
			"oidc-a": &stubOAuthProvider{name: "oidc", userInfo: &OAuth2UserInfo{ID: "sub-123", Email: "alice@a.example", EmailVerified: true}},
			"oidc-b": &stubOAuthProvider{name: "oidc", userInfo: &OAuth2UserInfo{ID: "sub-123", Email: "bob@b.example", EmailVerified: true}},
		},
		StateSecret: "test-secret-state-01",
	})
	rig := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) { c.SessionTTL = time.Hour; c.SessionCookie = "session_id" }),
		rigUserStore(store), rigPlugins(plugin))
	alice := store.preExistingUser("alice@a.example")
	oauthOK(t, store.LinkOAuth(ctxBg(), alice.GetID(), "oidc-a", "sub-123"))
	cb := func(key string) *httptest.ResponseRecorder {
		w := runCallback(t, rig.mgr, rig.router, key)
		wantCode(t, w, http.StatusFound)
		return w
	}

	wb := cb("oidc-b")
	if owner, err := store.FindByOAuth(ctxBg(), "oidc-b", "sub-123"); err == nil && owner.GetID() == alice.GetID() {
		t.Fatalf("SECURITY: [oauth-registry-key] oidc-b resolved to oidc-a's user %s", alice.GetID())
	}
	if owner := oauthVal(store.FindByOAuth(ctxBg(), "oidc-a", "sub-123"))(t); owner.GetID() != alice.GetID() {
		t.Fatalf("oidc-a binding disturbed: %v", owner)
	}
	if uid := sessionUserFromResp(t, rig.mgr, wb); uid == alice.GetID() {
		t.Fatalf("SECURITY: [oauth-registry-key] oidc-b session belongs to %s", alice.GetID())
	}
	if uid := sessionUserFromResp(t, rig.mgr, cb("oidc-a")); uid != alice.GetID() {
		t.Fatalf("oidc-a resolved to %s, want %s", uid, alice.GetID())
	}
}

// ─── __Host- state cookie prefix ────────────────────────────────────────────

func TestOAuthStateCookieHostPrefixed(t *testing.T) {
	mgr, _ := newOAuth2Manager(t, &mockProvider{
		name: "mock", tokenResp: &OAuth2Token{AccessToken: "tok"}, userResp: &OAuth2UserInfo{ID: "attacker-1", Email: "attacker@evil.example"},
	})
	r := mountOAuth2Routes(mgr)
	start := serveReq(r, http.MethodGet, "/auth/oauth/mock", nil)
	wantCode(t, start, http.StatusFound)
	loc, _ := url.Parse(start.Header().Get("Location"))
	state := loc.Query().Get("state")

	bound := findCookie(start, "__Host-gofastr_oauth_state")
	if bound == nil || bound.Value != state || !bound.Secure || bound.Path != "/" || bound.Domain != "" {
		t.Errorf("SECURITY: state cookie = %+v; want __Host-gofastr_oauth_state Secure Path=/ host-only", bound)
	}
	if cw := serveReq(r, http.MethodGet, "/auth/oauth/mock/callback?state="+url.QueryEscape(state)+"&code=abc", nil,
		withCookie(&http.Cookie{Name: "gofastr_oauth_state", Value: state})); cw.Code == http.StatusFound || cw.Code == http.StatusOK {
		t.Errorf("SECURITY: planted unprefixed state cookie passed binding (%d)", cw.Code)
	}
}

func TestOAuthStateCookieDevPlain(t *testing.T) {
	rig := newAuthRig(t, rigConfig(func(c *AuthConfig) { c.SessionTTL = time.Hour; c.SessionCookie = "session_id" }),
		rigPlugins(NewOAuth2Plugin(OAuth2Config{
			Providers:   map[string]OAuth2Provider{"mock": &mockProvider{name: "mock", tokenResp: &OAuth2Token{AccessToken: "tok"}, userResp: &OAuth2UserInfo{ID: "u-1", Email: "alice@example.com"}}},
			StateSecret: "test-secret-key-state",
		})))
	start := rig.get("/auth/oauth/mock")
	loc, _ := url.Parse(start.Header().Get("Location"))
	mustCookie(t, start, "gofastr_oauth_state")
	cw := rig.get("/auth/oauth/mock/callback?state="+url.QueryEscape(loc.Query().Get("state"))+"&code=abc", withCookies(start.Result().Cookies()...))
	if cw.Code != http.StatusFound && cw.Code != http.StatusOK {
		t.Errorf("dev callback = %d, want success", cw.Code)
	}
}

// ─── Callback rate throttling ───────────────────────────────────────────────

type countingProvider struct {
	*mockProvider
	exchanges atomic.Int32
}

func (p *countingProvider) ExchangeCode(ctx context.Context, code string) (*OAuth2Token, error) {
	p.exchanges.Add(1)
	return p.mockProvider.ExchangeCode(ctx, code)
}

func oauthThrottleRouter(t *testing.T, limit *RateLimiterConfig) (*countingProvider, http.Handler) {
	t.Helper()
	prov := &countingProvider{mockProvider: &mockProvider{
		name: "mock", tokenResp: &OAuth2Token{AccessToken: "tok"}, userResp: &OAuth2UserInfo{ID: "u-1", Email: "alice@example.com"},
	}}
	rig := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) { c.SessionCookie = "session_id" }),
		rigPlugins(NewOAuth2Plugin(OAuth2Config{Providers: map[string]OAuth2Provider{"mock": prov}, StateSecret: "test-secret-key-state", CallbackRateLimit: limit})))
	return prov, rig.router
}

func oauthFlowFrom(t *testing.T, r http.Handler, clientIP string) int {
	t.Helper()
	w := serveReq(r, http.MethodGet, "/auth/oauth/mock", nil, withRemoteAddr(clientIP))
	wantCode(t, w, http.StatusFound)
	loc, _ := url.Parse(w.Header().Get("Location"))
	return serveReq(r, http.MethodGet, "/auth/oauth/mock/callback?state="+url.QueryEscape(loc.Query().Get("state"))+"&code=abc", nil,
		withRemoteAddr(clientIP), withReqHeader("Sec-Fetch-Site", "same-origin"), withCookies(w.Result().Cookies()...)).Code
}

const oauthThrottleIP = "192.0.2.10:4444"

func testThrottleDefaultFloor(t *testing.T) {
	prov, r := oauthThrottleRouter(t, nil)
	signedIn, throttled := 0, 0
	for range 100 {
		switch oauthFlowFrom(t, r, oauthThrottleIP) {
		case http.StatusFound:
			signedIn++
		case http.StatusTooManyRequests:
			throttled++
		default:
			t.Fatal("callback answered neither 302 nor 429")
		}
	}
	if signedIn != 30 || throttled != 70 || prov.exchanges.Load() != 30 {
		t.Errorf("100 flows: %d/%d/%d, want 30/70/30", signedIn, throttled, prov.exchanges.Load())
	}
}

func testThrottleConfiguredBudget(t *testing.T) {
	prov, r := oauthThrottleRouter(t, &RateLimiterConfig{MaxAttempts: 2, Window: time.Minute, BlockDuration: time.Minute})
	for i, wc := range []int{http.StatusFound, http.StatusFound, http.StatusTooManyRequests} {
		if got := oauthFlowFrom(t, r, oauthThrottleIP); got != wc {
			t.Fatalf("flow %d = %d, want %d", i+1, got, wc)
		}
	}
	if got := prov.exchanges.Load(); got != 2 {
		t.Errorf("provider exchanges = %d, want 2", got)
	}
}

func testThrottlePerIP(t *testing.T) {
	_, r := oauthThrottleRouter(t, &RateLimiterConfig{MaxAttempts: 1, Window: time.Minute, BlockDuration: time.Minute})
	for _, tc := range []struct {
		ip   string
		want int
	}{{oauthThrottleIP, http.StatusFound}, {oauthThrottleIP, http.StatusTooManyRequests}, {"198.51.100.7:9999", http.StatusFound}} {
		if got := oauthFlowFrom(t, r, tc.ip); got != tc.want {
			t.Fatalf("ip %s = %d, want %d", tc.ip, got, tc.want)
		}
	}
}

func TestOAuthCallbackDefaultThrottle(t *testing.T) {
	t.Run("default floor", testThrottleDefaultFloor)
	t.Run("configured budget", testThrottleConfiguredBudget)
	t.Run("per IP", testThrottlePerIP)
}

func TestOAuthCallbackLimiterListed(t *testing.T) {
	mgr, _ := newOAuth2Manager(t, &mockProvider{name: "mock"})
	op := oauthVal(PluginAs[*OAuth2Plugin](mgr, "oauth2"))(t)
	if !slices.Contains(mgr.rateLimiters(), op.callbackLimit) {
		t.Error("OAuth callback limiter not in manager rateLimiters()")
	}
}

// ─── Audit follows session mint ─────────────────────────────────────────────

func runOAuthAuditFlow(t *testing.T, wrapTwoFA func(*TwoFAPlugin)) (*httptest.ResponseRecorder, int, int) {
	t.Helper()
	twofa := NewTwoFAPlugin(TwoFAConfig{})
	prov := &mockProvider{name: "mock", tokenResp: &OAuth2Token{AccessToken: "a"}, userResp: &OAuth2UserInfo{ID: "ext-audit", Email: "oauth@example.com", EmailVerified: true}}
	rig := newAuthRig(t, rigProd(), rigAudit(), rigConfig(func(c *AuthConfig) { c.SessionTTL = time.Hour; c.SessionCookie = "session_id" }),
		rigPlugins(twofa, NewOAuth2Plugin(OAuth2Config{Providers: map[string]OAuth2Provider{"mock": prov}, StateSecret: "test-state-secret-01", TwoFactorURL: "/sign-in/code"})))
	u := oauthVal(rig.users.CreateUser(ctxBg(), "oauth@example.com", "h", []string{"user"}))(t)
	oauthOK(t, rig.users.LinkOAuth(ctxBg(), u.GetID(), "mock", "ext-audit"))
	if wrapTwoFA != nil {
		wrapTwoFA(twofa)
	}
	w := runRedirectCallback(t, rig.router, "mock", "c")
	failures := 0
	for _, ev := range rig.audit.events() {
		if ev.Kind == "login.failed" && ev.Meta["reason"] == "twofa_failclosed" && ev.Meta["via"] == "oauth" {
			failures++
		}
	}
	return w, rig.audit.count("oauth.login") + rig.audit.count("oauth.linked"), failures
}

func TestOAuthAuditFollowsSessionMint(t *testing.T) {
	w, okN, failN := runOAuthAuditFlow(t, func(tf *TwoFAPlugin) { tf.store = brokenTwoFAStore{tf.store} })
	if w.Code != http.StatusInternalServerError || okN != 0 || failN != 1 || !strings.Contains(w.Body.String(), reasonTwoFactorUnavailable.Code()) {
		t.Fatalf("failed mint: status %d, ok %d, fail %d, body %s", w.Code, okN, failN, w.Body)
	}
	w, okN, failN = runOAuthAuditFlow(t, nil)
	if w.Code != http.StatusFound || okN != 1 || failN != 0 {
		t.Fatalf("successful mint: status %d, ok %d, fail %d", w.Code, okN, failN)
	}
}

// ─── Bug-bash security regressions ──────────────────────────────────────────

func TestOIDCRemappedEmailClaimDoesNotInheritVerified(t *testing.T) {
	for _, tc := range []struct {
		name, preferred string
		want            bool
	}{
		{"mapped claim names another address", "victim@example.com", false},
		{"mapped claim is the verified address", "attacker@example.com", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeIdP(t)
			f.claims = baseClaims(f)
			f.claims["email"], f.claims["email_verified"], f.claims["preferred_username"] = "attacker@example.com", true, tc.preferred
			_, info := mustExchangeInfo(t, newTestProvider(t, f, func(c *OIDCConfig) { c.Claims = OIDCClaimsMapping{EmailClaim: "preferred_username"} }))
			if info.Email != tc.preferred || info.EmailVerified != tc.want {
				t.Errorf("SECURITY: Email=%q EmailVerified=%v, want %q/%v", info.Email, info.EmailVerified, tc.preferred, tc.want)
			}
		})
	}
}

func TestOIDCUserinfoRemappedEmailClaimDoesNotInheritVerified(t *testing.T) {
	f := newFakeIdP(t)
	f.userinfo = map[string]any{"email": "attacker@example.com", "email_verified": true, "preferred_username": "victim@example.com"}
	f.userinfoSub = "user-123"
	info := oauthVal(newTestProvider(t, f, func(c *OIDCConfig) { c.Claims = OIDCClaimsMapping{EmailClaim: "preferred_username"} }).FetchUserInfo(ctxBg(), "uncached-access-token"))(t)
	if info.Email != "victim@example.com" || info.EmailVerified {
		t.Errorf("SECURITY: userinfo Email=%q EmailVerified=%v", info.Email, info.EmailVerified)
	}
}

func TestOAuthEmptyEmailNeverMergesAccounts(t *testing.T) {
	c := newClaimRig(t)
	c.corp.userResp = &OAuth2UserInfo{ID: "sub-a", Email: "", EmailVerified: true}
	uidA, codeA := c.oauth("corp")
	c.corp.userResp = &OAuth2UserInfo{ID: "sub-b", Email: "", EmailVerified: true}
	uidB, codeB := c.oauth("corp")
	if (uidA != "" && uidA == uidB) || codeA != http.StatusBadRequest || codeB != http.StatusBadRequest {
		t.Fatalf("SECURITY: email-less sign-ups: (%q,%d) (%q,%d)", uidA, codeA, uidB, codeB)
	}
	if _, _, err := c.store.FindByEmail(ctxBg(), ""); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("empty-email account created: %v", err)
	}
}

func TestOAuthEmptyEmailLinkedIdentitySignsIn(t *testing.T) {
	c := newClaimRig(t)
	u := oauthVal(c.store.CreateUserNoPassword(ctxBg(), "linked@example.com", []string{"user"}))(t)
	oauthOK(t, c.store.LinkOAuth(ctxBg(), u.GetID(), "corp", "sub-linked"))
	c.corp.userResp = &OAuth2UserInfo{ID: "sub-linked", Email: ""}
	if got, code := c.oauth("corp"); got != u.GetID() {
		t.Fatalf("linked email-less identity = %q (%d), want %s", got, code, u.GetID())
	}
}

func TestOAuthOverlongEmailRefused(t *testing.T) {
	c := newClaimRig(t)
	c.corp.userResp = &OAuth2UserInfo{ID: "sub-long", Email: strings.Repeat("a", maxEmailLen) + "@example.com"}
	if uid, code := c.oauth("corp"); uid != "" || code != http.StatusBadRequest {
		t.Fatalf("overlong email: uid=%q code=%d, want 400", uid, code)
	}
}

func withClaimTokenStore(t *testing.T, c *claimRig, store OAuthTokenStore) {
	t.Helper()
	oauthVal(PluginAs[*OAuth2Plugin](c.mgr, "oauth2"))(t).tokenStore = store
}

func newHookedClaimRig(t *testing.T) (*claimRig, *hookedLinks) {
	t.Helper()
	var hooked *hookedLinks
	return newClaimRig(t, func(s *EntityUserStore) UserStore { hooked = &hookedLinks{EntityUserStore: s}; return hooked }), hooked
}

func mustSquatCorp(t *testing.T, c *claimRig) string {
	t.Helper()
	uid, code := c.oauth("corp")
	if uid == "" {
		t.Fatalf("setup: squatter sign-in = %d", code)
	}
	return uid
}

func mustClaimVictim(t *testing.T, c *claimRig, uid string) {
	t.Helper()
	if got := c.magicLink("victim@example.com"); got != uid {
		t.Errorf("magic link signed into %s, want %s", got, uid)
	}
}

func wantNoToken(t *testing.T, tokens *SQLOAuthTokenStore, uid, prov string) {
	t.Helper()
	if _, err := tokens.Get(ctxBg(), uid, prov); !errors.Is(err, ErrOAuthTokenNotFound) {
		t.Errorf("SECURITY: stored %s tokens survived (err=%v)", prov, err)
	}
}

func TestAccountClaimDropsProviderTokens(t *testing.T) {
	c, tokens := newClaimRig(t), newSQLOAuthTokenStore(t)
	withClaimTokenStore(t, c, tokens)
	uid := mustSquatCorp(t, c)
	_ = oauthVal(tokens.Get(ctxBg(), uid, "corp"))(t)
	oauthSaveTok(t, tokens, OAuthTokenRecord{UserID: uid, Provider: "google", AccessToken: "x", RefreshToken: "y"})
	mustClaimVictim(t, c, uid)
	wantNoToken(t, tokens, uid, "corp")
	wantNoToken(t, tokens, uid, "google")
}

type failingDeleteTokens struct{ OAuthTokenStore }

func (failingDeleteTokens) Delete(context.Context, string, string) error {
	return errors.New("token store down")
}

func TestAccountClaimFailsWhenTokensSurvive(t *testing.T) {
	c, tokens := newClaimRig(t), newSQLOAuthTokenStore(t)
	withClaimTokenStore(t, c, tokens)
	uid := mustSquatCorp(t, c)
	withClaimTokenStore(t, c, failingDeleteTokens{tokens})
	wantCode(t, c.json("/auth/magic-link/send", map[string]string{"email": "victim@example.com"}, ""), http.StatusOK)
	if w := c.do(http.MethodPost, "/auth/magic-link/verify", "token="+c.links.last(t), "application/x-www-form-urlencoded", ""); w.Code == http.StatusFound || c.verified(uid) { // not-a-secret: test fixture
		t.Errorf("SECURITY: claim succeeded/verified=%v despite surviving tokens (code=%d)", c.verified(uid), w.Code)
	}
}

func TestOAuthLoginRefusedAsLinkRemovedStoresNoTokens(t *testing.T) {
	c, hooked := newHookedClaimRig(t)
	tokens := newSQLOAuthTokenStore(t)
	withClaimTokenStore(t, c, tokens)
	uid := mustSquatCorp(t, c)
	hooked.arm(1, func() { mustClaimVictim(t, c, uid) })
	if got, _ := c.oauth("corp"); got != "" {
		t.Fatal("overtaken sign-in kept a session")
	}
	hooked.mustHaveFired(t)
	wantNoToken(t, tokens, uid, "corp")
}

func TestOAuthClaimAfterLinkRecheckLeavesNoTokens(t *testing.T) {
	c, hooked := newHookedClaimRig(t)
	tokens := newSQLOAuthTokenStore(t)
	withClaimTokenStore(t, c, tokens)
	uid := mustSquatCorp(t, c)
	hooked.arm(2, func() { mustClaimVictim(t, c, uid) })
	_ = runRedirectCallback(t, c.r, "corp", "c")
	hooked.mustHaveFired(t)
	wantNoToken(t, tokens, uid, "corp")
}

func TestOAuthNonceFloodDoesNotLockOutCallbacks(t *testing.T) {
	p := NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-01"})
	durableOAuthStates(t, p)
	fillNonceMap(p, "flood", nonceMaxEntries, time.Now().Add(stateTTL))
	state := mustGenState(t, p, "mock", "")
	if _, ok := p.validateAndConsumeState(state, "mock"); !ok || len(p.usedNonces) > nonceMaxEntries {
		t.Fatalf("SECURITY: full replay map refused callback or exceeded cap (%d)", len(p.usedNonces))
	}
	if _, ok := p.validateAndConsumeState(state, "mock"); ok {
		t.Fatal("SECURITY: consumed state replayed after eviction")
	}
}

func TestOAuthCallbackWithoutCodeRecordsNoNonce(t *testing.T) {
	mgr, _ := newOAuth2Manager(t, &mockProvider{name: "mock"})
	op, _ := PluginAs[*OAuth2Plugin](mgr, "oauth2")
	state := mustGenState(t, op, "mock", "")
	wantCode(t, serveReq(mountOAuth2Routes(mgr), http.MethodGet, "/auth/oauth/mock/callback?state="+state, nil,
		withCookie(&http.Cookie{Name: op.stateCookieName(), Value: state})), http.StatusBadRequest)
	op.noncesMu.Lock()
	n := len(op.usedNonces)
	op.noncesMu.Unlock()
	if n != 0 {
		t.Errorf("code-less callback recorded %d nonce(s)", n)
	}
}

// ─── Concurrent refresh, rotation, leases & clobber prevention ──────────────

type rotatingTokenEndpoint struct {
	mu     sync.Mutex
	spent  map[string]bool
	n      int
	hits   atomic.Int32
	delay  time.Duration
	before func(refresh string) int
}

func (e *rotatingTokenEndpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	e.hits.Add(1)
	_ = r.ParseForm()
	rt := r.PostForm.Get("refresh_token")
	if e.before != nil {
		if st := e.before(rt); st != 0 {
			w.WriteHeader(st)
			return
		}
	}
	time.Sleep(e.delay)
	e.mu.Lock()
	if e.spent[rt] {
		e.mu.Unlock()
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
		return
	}
	e.spent[rt] = true
	e.n++
	n := e.n
	e.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": fmt.Sprintf("at-%d", n), "refresh_token": fmt.Sprintf("rt-%d", n), "expires_in": 3600})
}

func newRotatingGoogle(t *testing.T, e *rotatingTokenEndpoint) *GoogleProvider {
	t.Helper()
	e.spent = map[string]bool{}
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	return newGoogleTestProvider(t, srv.URL)
}

func TestConcurrentRefreshSpendsRefreshTokenOnce(t *testing.T) {
	e := &rotatingTokenEndpoint{delay: 100 * time.Millisecond}
	prov, store := newRotatingGoogle(t, e), newSQLOAuthTokenStore(t)
	oauthSaveTok(t, store, OAuthTokenRecord{UserID: "u1", Provider: "google", AccessToken: "at-0", RefreshToken: "rt-0", Expiry: time.Now().Add(-time.Minute)}) // not-a-secret: fixture

	const callers = 8
	var wg sync.WaitGroup
	results, errs := make([]string, callers), make([]error, callers)
	for i := range callers {
		wg.Add(1)
		go func() { defer wg.Done(); results[i], errs[i] = ValidOAuthToken(ctxBg(), store, prov, "u1") }()
	}
	wg.Wait()
	for i := range callers {
		if errs[i] != nil || results[i] != "at-1" {
			t.Errorf("caller %d: (%q, %v), want at-1", i, results[i], errs[i])
		}
	}
	if got := e.hits.Load(); got != 1 {
		t.Errorf("SECURITY: single-use refresh token POSTed %d times", got)
	}
}

func TestRefreshFailureReturnsNewerRecord(t *testing.T) {
	store := newSQLOAuthTokenStore(t)
	prov := newRotatingGoogle(t, &rotatingTokenEndpoint{before: func(string) int {
		_ = store.Save(ctxBg(), OAuthTokenRecord{UserID: "u1", Provider: "google", AccessToken: "at-other", RefreshToken: "rt-other", Expiry: time.Now().Add(time.Hour)}) // not-a-secret: fixture
		return http.StatusBadRequest
	}})
	oauthSaveTok(t, store, OAuthTokenRecord{UserID: "u1", Provider: "google", AccessToken: "at-0", RefreshToken: "rt-0", Expiry: time.Now().Add(-time.Minute)}) // not-a-secret: fixture
	if rec := oauthVal(RefreshOAuthToken(ctxBg(), store, prov, "u1"))(t); rec.AccessToken != "at-other" {
		t.Fatalf("got %q, want at-other", rec.AccessToken)
	}
}

func TestNonExpiringProviderTokenIsUsable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"gho_classic","token_type":"bearer"}`))
	}))
	t.Cleanup(srv.Close)
	gh := NewGitHubProvider("cid", "csec", "http://localhost/cb")
	gh.tokenEndpoint, gh.httpClient = srv.URL, srv.Client()
	if tok := oauthVal(gh.ExchangeCode(ctxBg(), "code"))(t); !tok.Expiry.IsZero() {
		t.Errorf("GitHub Expiry = %v, want zero", tok.Expiry)
	}
	if tok := oauthVal(newGoogleTestProvider(t, srv.URL).ExchangeCode(ctxBg(), "code"))(t); !tok.Expiry.IsZero() {
		t.Errorf("Google Expiry = %v, want zero", tok.Expiry)
	}
	store := newSQLOAuthTokenStore(t)
	oauthSaveTok(t, store, OAuthTokenRecord{UserID: "u1", Provider: "github", AccessToken: "gho_classic"}) // not-a-secret: fixture
	if at := oauthVal(ValidOAuthToken(ctxBg(), store, gh, "u1"))(t); at != "gho_classic" {
		t.Fatalf("ValidOAuthToken = %q, want gho_classic", at)
	}
}

func TestLinkFlowStoresProviderTokens(t *testing.T) {
	plugin, r, store, mgr := linkFixture(t, &OAuth2UserInfo{ID: "prov-link-tok", Email: "owner@example.com", Provider: "stub", EmailVerified: true})
	tokens := newSQLOAuthTokenStore(t)
	plugin.tokenStore = tokens
	owner := store.preExistingUser("owner@example.com")
	sess := oauthVal(mgr.SessionStore().Create(ctxBg(), owner.GetID(), time.Hour))(t)
	wantCode(t, linkCallbackReq(t, plugin, r, owner.GetID(), sess.Token), http.StatusFound)
	if rec := oauthVal(tokens.Get(ctxBg(), owner.GetID(), "stub"))(t); rec.AccessToken != "tok" {
		t.Fatalf("linked provider tokens = %+v", rec)
	}
}

type racedLinkStore struct {
	*linkingUserStore
	other string
	raced bool
}

func (s *racedLinkStore) FindByOAuth(ctx context.Context, provider, providerID string) (User, error) {
	if !s.raced {
		s.raced = true
		_ = s.linkingUserStore.LinkOAuth(ctx, s.other, provider, providerID)
		return nil, ErrUserNotFound
	}
	return s.linkingUserStore.FindByOAuth(ctx, provider, providerID)
}

func TestLinkFlowLosingBindingRaceIsRefused(t *testing.T) {
	inner := newLinkingUserStore()
	owner, other := inner.preExistingUser("owner@example.com"), inner.preExistingUser("other@example.com")
	plugin := NewOAuth2Plugin(OAuth2Config{
		Providers:   map[string]OAuth2Provider{"stub": &stubOAuthProvider{name: "stub", userInfo: &OAuth2UserInfo{ID: "contested", Email: "owner@example.com", EmailVerified: true}}},
		StateSecret: "test-secret-state-01",
	})
	rig := newAuthRig(t, rigProd(), rigAudit(), rigConfig(func(c *AuthConfig) { c.SessionTTL = time.Hour; c.SessionCookie = "session_id" }),
		rigUserStore(&racedLinkStore{linkingUserStore: inner, other: other.GetID()}), rigPlugins(plugin))
	sess, _ := rig.mintSession(owner.GetID())
	wantCode(t, linkCallbackReq(t, plugin, rig.router, owner.GetID(), sess.Token), http.StatusConflict)
	if ev, ok := rig.audit.find("oauth.linked"); ok {
		t.Errorf("SECURITY: oauth.linked audited for %s, bound to %s", ev.UserID, other.GetID())
	}
}

// ─── JWKS refresh concurrency & discovery deadline ──────────────────────────

func jwksTestClock(c *jwksCache) func(time.Duration) {
	var mu sync.Mutex
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	c.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	return func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
}

func jwksWaiter(c *jwksCache) <-chan struct{} {
	ch := make(chan struct{})
	var once sync.Once
	c.waiting = func() { once.Do(func() { close(ch) }) }
	return ch
}

func newGate(t *testing.T) (entered, release chan struct{}, unblock func()) {
	t.Helper()
	entered, release = make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock = func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	return entered, release, unblock
}

func warmStaleJWKS(t *testing.T, srv *httptest.Server) *jwksCache {
	t.Helper()
	c := &jwksCache{httpClient: srv.Client(), ttl: time.Millisecond}
	advance := jwksTestClock(c)
	_ = oauthVal(c.getKey(ctxBg(), srv.URL, "kid-a"))(t)
	advance(time.Second)
	return c
}

func awaitErr(t *testing.T, ch <-chan error, timeout time.Duration, msg string) {
	t.Helper()
	select {
	case err := <-ch:
		if err != nil {
			t.Errorf("%s: %v", msg, err)
		}
	case <-time.After(timeout):
		t.Fatalf("%s: timed out", msg)
	}
}

func TestJWKSRefreshFailureBacksOff(t *testing.T) {
	keyA := mustRSAKey(t, 2048)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if hits.Add(1) > 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		writeJSON(t, w, map[string]any{"keys": []map[string]any{rsaJWKMap("kid-a", &keyA.PublicKey)}})
	}))
	t.Cleanup(srv.Close)
	c := warmStaleJWKS(t, srv)
	for range 5 {
		_ = oauthVal(c.getKey(ctxBg(), srv.URL, "kid-a"))(t)
	}
	if got := hits.Load(); got != 2 {
		t.Errorf("JWKS fetched %d times, want 2", got)
	}
}

func TestJWKSRefreshDoesNotBlockStaleReaders(t *testing.T) {
	keyA := mustRSAKey(t, 2048)
	entered, release, unblock := newGate(t)
	srv, _ := newJWKSTestServer(t, func(n int32) []map[string]any {
		if n > 1 {
			close(entered)
			<-release
		}
		return []map[string]any{rsaJWKMap("kid-a", &keyA.PublicKey)}
	})
	c := warmStaleJWKS(t, srv)
	go func() { _, _ = c.getKey(ctxBg(), srv.URL, "kid-a") }()
	<-entered
	done := make(chan error, 1)
	go func() { _, err := c.getKey(ctxBg(), srv.URL, "kid-a"); done <- err }()
	awaitErr(t, done, 2*time.Second, "stale reader")
	unblock()
}

func TestJWKSConcurrentRotatedKidWaitsForInFlightFetch(t *testing.T) {
	keyA, keyB := mustRSAKey(t, 2048), mustRSAKey(t, 2048)
	entered, release, unblock := newGate(t)
	srv, hits := newJWKSTestServer(t, func(n int32) []map[string]any {
		keys := []map[string]any{rsaJWKMap("kid-a", &keyA.PublicKey)}
		if n > 1 {
			close(entered)
			<-release
			keys = append(keys, rsaJWKMap("kid-b", &keyB.PublicKey))
		}
		return keys
	})
	c := &jwksCache{httpClient: srv.Client(), ttl: time.Hour}
	waited := jwksWaiter(c)
	_ = oauthVal(c.getKey(ctxBg(), srv.URL, "kid-a"))(t)
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { _, err := c.getKey(ctxBg(), srv.URL, "kid-b"); first <- err }()
	<-entered
	go func() { _, err := c.getKey(ctxBg(), srv.URL, "kid-b"); second <- err }()
	select {
	case <-waited:
	case err := <-second:
		t.Fatalf("second login returned without waiting: %v", err)
	}
	unblock()
	awaitErr(t, first, 5*time.Second, "login 1")
	awaitErr(t, second, 5*time.Second, "login 2")
	if got := hits.Load(); got != 2 {
		t.Errorf("JWKS fetched %d times, want 2", got)
	}
}

func TestJWKSDeadlineFailureBacksOff(t *testing.T) {
	keyA := mustRSAKey(t, 2048)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) > 1 {
			<-r.Context().Done()
			return
		}
		writeJSON(t, w, map[string]any{"keys": []map[string]any{rsaJWKMap("kid-a", &keyA.PublicKey)}})
	}))
	t.Cleanup(srv.Close)
	c := warmStaleJWKS(t, srv)
	for range 3 {
		ctx, cancel := context.WithTimeout(ctxBg(), 30*time.Millisecond)
		_, err := c.getKey(ctx, srv.URL, "kid-a")
		cancel()
		oauthOK(t, err)
	}
	if got := hits.Load(); got != 2 {
		t.Errorf("JWKS fetched %d times while IdP hung, want 2", got)
	}
}

func TestJWKSForcedRefetchDoesNotReuseStaleInFlightFetch(t *testing.T) {
	keyA, keyB := mustRSAKey(t, 2048), mustRSAKey(t, 2048)
	entered, release, unblock := newGate(t)
	srv, _ := newJWKSTestServer(t, func(n int32) []map[string]any {
		keys := []map[string]any{rsaJWKMap("kid-a", &keyA.PublicKey)}
		if n == 2 {
			close(entered)
			<-release
		} else if n > 2 {
			keys = append(keys, rsaJWKMap("kid-b", &keyB.PublicKey))
		}
		return keys
	})
	c := warmStaleJWKS(t, srv)
	waited := jwksWaiter(c)
	go func() { _, _ = c.getKey(ctxBg(), srv.URL, "kid-a") }()
	<-entered
	rotated := make(chan error, 1)
	go func() { _, err := c.getKey(ctxBg(), srv.URL, "kid-b"); rotated <- err }()
	select {
	case <-waited:
	case err := <-rotated:
		t.Fatalf("rotated login returned without queueing: %v", err)
	}
	unblock()
	awaitErr(t, rotated, 5*time.Second, "rotated kid")
}

func TestOIDCDiscoveryWaitHonoursCallerDeadline(t *testing.T) {
	entered, release, unblock := newGate(t)
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		once.Do(func() { close(entered) })
		<-release
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	p := oauthVal(NewOIDCProvider(OIDCConfig{Issuer: srv.URL, ClientID: "c", ClientSecret: "s", RedirectURL: "https://app.example.com/cb", HTTPClient: newOIDCTestHTTPClient(t)}))(t)
	go func() { _, _ = p.ensureDiscovery(ctxBg()) }()
	<-entered
	done := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(ctxBg(), 50*time.Millisecond)
		defer cancel()
		_, _ = p.ensureDiscovery(ctx)
		done <- nil
	}()
	awaitErr(t, done, 2*time.Second, "discovery deadline wait")
	unblock()
}

// ─── Provider key validation, conflict audit & plugin token registry key ────

func TestOAuthProviderKeyShapeIsValidated(t *testing.T) {
	mustPanic := func(name string, fn func()) {
		defer func() {
			if recover() == nil {
				t.Errorf("%s: accepted invalid key", name)
			}
		}()
		fn()
	}
	mustPanic("config key with dot", func() {
		NewOAuth2Plugin(OAuth2Config{Providers: map[string]OAuth2Provider{"corp.sso": &mockProvider{name: "corp"}}, StateSecret: "test-state-secret-01"})
	})
	p := NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-01"})
	for name, key := range map[string]string{"dot": "a.b", "empty": "", "slash": "a/b"} {
		mustPanic("RegisterProvider "+name, func() { p.RegisterProvider(key, &mockProvider{name: "a"}) })
	}
	p.RegisterProvider("keycloak-prod_1", &mockProvider{name: "oidc"})
}

func TestOAuthLinkConflictEventNamesLocalUser(t *testing.T) {
	mock := &mockProvider{name: "mock", tokenResp: &OAuth2Token{AccessToken: "a"}, userResp: &OAuth2UserInfo{ID: "ext-9", Email: "bob@example.com", EmailVerified: true}} // not-a-secret: fixture
	rig := newAuthRig(t, rigProd(), rigAudit(), rigConfig(func(c *AuthConfig) { c.SessionCookie = "session_id" }),
		rigPlugins(NewOAuth2Plugin(OAuth2Config{Providers: map[string]OAuth2Provider{"mock": mock}, StateSecret: "test-secret-key-state"})))
	bob := rig.seedUser("bob@example.com", "pw-existing-1")
	wantCode(t, runCallback(t, rig.mgr, rig.router, "mock"), http.StatusConflict)
	ev, ok := rig.audit.find("oauth.refused")
	if !ok || ev.Meta["reason"] != "link_conflict" || ev.UserID != bob.GetID() {
		t.Fatalf("audit = (%+v, %v), want link_conflict for %s", ev, ok, bob.GetID())
	}
}

type refreshingMock struct {
	mockProvider
	refreshed atomic.Int32
}

func (m *refreshingMock) RefreshToken(context.Context, string) (*OAuth2Token, error) {
	m.refreshed.Add(1)
	return &OAuth2Token{AccessToken: "kc-refreshed", Expiry: time.Now().Add(time.Hour)}, nil // not-a-secret: fixture
}

func TestPluginTokenMethodsUseRegistryKey(t *testing.T) {
	prov := &refreshingMock{mockProvider: mockProvider{
		name: "oidc", tokenResp: &OAuth2Token{AccessToken: "kc-access", RefreshToken: "kc-rt", Expiry: time.Now().Add(time.Hour)}, // not-a-secret: fixture
		userResp: &OAuth2UserInfo{ID: "kc-1", Email: "kc@example.com"},
	}}
	tokens := newSQLOAuthTokenStore(t)
	op := NewOAuth2Plugin(OAuth2Config{Providers: map[string]OAuth2Provider{"keycloak": prov}, StateSecret: "test-secret-key-state", TokenStore: tokens})
	rig := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) { c.SessionTTL = time.Hour; c.SessionCookie = "session_id" }), rigPlugins(op))
	wantCode(t, runCallback(t, rig.mgr, rig.router, "keycloak"), http.StatusFound)
	u, _, err := rig.users.FindByEmail(ctxBg(), "kc@example.com")
	oauthOK(t, err)
	if at := oauthVal(op.ValidOAuthToken(ctxBg(), "keycloak", u.GetID()))(t); at != "kc-access" {
		t.Fatalf("ValidOAuthToken = %q", at)
	}
	if rec := oauthVal(op.RefreshOAuthToken(ctxBg(), "keycloak", u.GetID()))(t); rec.AccessToken != "kc-refreshed" {
		t.Fatalf("RefreshOAuthToken = %+v", rec)
	}
	if stored := oauthVal(tokens.Get(ctxBg(), u.GetID(), "keycloak"))(t); stored.AccessToken != "kc-refreshed" {
		t.Fatalf("stored = %+v", stored)
	}
	if _, err := op.ValidOAuthToken(ctxBg(), "nope", u.GetID()); err == nil {
		t.Error("unregistered provider key answered a token")
	}
}

// ─── Account claim & link race security ─────────────────────────────────────

type hookedLinks struct {
	*EntityUserStore
	mu        sync.Mutex
	calls, at int
	hook      func()
}

func (h *hookedLinks) FindByOAuth(ctx context.Context, provider, providerID string) (User, error) {
	u, err := h.EntityUserStore.FindByOAuth(ctx, provider, providerID)
	h.mu.Lock()
	h.calls++
	var run func()
	if h.hook != nil && h.calls == h.at {
		run, h.hook = h.hook, nil
	}
	h.mu.Unlock()
	if run != nil {
		run()
	}
	return u, err
}

func (h *hookedLinks) arm(at int, hook func()) {
	h.mu.Lock()
	h.calls, h.at, h.hook = 0, at, hook
	h.mu.Unlock()
}

func (h *hookedLinks) mustHaveFired(t *testing.T) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.hook != nil {
		t.Fatalf("hook armed for lookup %d never ran (%d lookups)", h.at, h.calls)
	}
}

type nilLinker struct{ UserStore }

func (nilLinker) FindByOAuth(context.Context, string, string) (User, error) { return nil, nil }
func (nilLinker) LinkOAuth(context.Context, string, string, string) error   { return nil }

func TestLinkRecheckNilUserIsGone(t *testing.T) {
	if (&OAuth2Plugin{}).linkStillNames(ctxBg(), nilLinker{}, &OAuth2UserInfo{Provider: "github", ID: "1"}, "alice") {
		t.Error("(nil, nil) link lookup kept session")
	}
}

func TestOAuthLoginOvertakenByClaim(t *testing.T) {
	c, hooked := newHookedClaimRig(t)
	uid := mustSquatCorp(t, c)
	hooked.arm(1, func() { mustClaimVictim(t, c, uid) })
	got, _ := c.oauth("corp")
	hooked.mustHaveFired(t)
	if c.linked(uid, "corp") || got != "" {
		t.Errorf("SECURITY: overtaken sign-in linked=%v session=%q", c.linked(uid, "corp"), got)
	}
	if n := liveSessions(t, c, "victim@example.com"); n != 1 {
		t.Errorf("SECURITY: %d live sessions after claim, want 1", n)
	}
}

func TestOAuthLoginLinkMovedAway(t *testing.T) {
	c, hooked := newHookedClaimRig(t)
	uid := mustSquatCorp(t, c)
	other := oauthVal(c.store.CreateUser(ctxBg(), "other@example.com", "irrelevant-hash", []string{"user"}))(t)
	hooked.arm(1, func() {
		_ = c.store.UnlinkOAuth(ctxBg(), uid, "corp")
		_ = c.store.LinkOAuth(ctxBg(), other.GetID(), "corp", "attacker-sub")
	})
	got, _ := c.oauth("corp")
	hooked.mustHaveFired(t)
	if got != "" {
		t.Errorf("SECURITY: sign-in whose link moved kept session for %s", got)
	}
}

func TestOAuthReturnRefreshesProfile(t *testing.T) {
	c := newClaimRig(t)
	uid := mustSquatCorp(t, c)
	c.corp.userResp = &OAuth2UserInfo{ID: "attacker-sub", Email: "victim@example.com", Name: "Renamed"}
	if got, code := c.oauth("corp"); got != uid {
		t.Fatalf("returning sign-in = %q (%d), want %s", got, code, uid)
	}
	if accts := oauthVal(c.store.ListAccounts(ctxBg(), uid))(t); len(accts) != 1 || accts[0].Name != "Renamed" {
		t.Fatalf("profile = %+v, want Renamed", accts)
	}
}

func TestRefreshOAuthProfileUpdatesOnly(t *testing.T) {
	f := newOAuthLinkFixture(t)
	alice, bob := f.createUser(t, "alice@example.com"), f.createUser(t, "bob@example.com")
	prof := OAuthAccountProfile{Name: "Mallory"}
	oauthOK(t, f.store.RefreshOAuthProfile(f.ctx, alice.GetID(), "google", "g-1", prof))
	if _, err := f.store.FindByOAuth(f.ctx, "google", "g-1"); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("SECURITY: refreshing absent link created it (%v)", err)
	}
	oauthOK(t, f.store.LinkOAuthEnriched(f.ctx, bob.GetID(), "google", "g-2", OAuthAccountProfile{Name: "Bob"}))
	oauthOK(t, f.store.RefreshOAuthProfile(f.ctx, alice.GetID(), "google", "g-2", prof))
	if accts := oauthVal(f.store.ListAccounts(f.ctx, bob.GetID()))(t); len(accts) != 1 || accts[0].Name != "Bob" {
		t.Fatalf("SECURITY: bob's link = %+v, want Bob", accts)
	}
}

type listHooked struct {
	*EntityUserStore
	mu   sync.Mutex
	hook func()
}

func (h *listHooked) ListAccounts(ctx context.Context, userID string) ([]Account, error) {
	accts, err := h.EntityUserStore.ListAccounts(ctx, userID)
	h.mu.Lock()
	run := h.hook
	h.hook = nil
	h.mu.Unlock()
	if run != nil {
		run()
	}
	return accts, err
}

func squatterLink(t *testing.T, c *claimRig, provider string) (string, func() int) {
	t.Helper()
	const email, pw = "victim@example.com", "attacker-chosen-pw-1"
	if w := c.json("/auth/register", map[string]string{"email": email, "password": pw}, ""); w.Code >= 300 {
		t.Fatalf("register = %d %s", w.Code, w.Body)
	}
	cookie := c.login(email, pw)
	if cookie == "" {
		t.Fatal("squatter login refused")
	}
	w1 := c.do(http.MethodGet, "/auth/oauth/"+provider+"/link", "", "", cookie)
	wantCode(t, w1, http.StatusFound)
	loc, _ := url.Parse(w1.Header().Get("Location"))
	return c.sessionUser(cookie), func() int {
		return serveReq(c.r, http.MethodGet, "/auth/oauth/"+provider+"/callback?state="+url.QueryEscape(loc.Query().Get("state"))+"&code=c", nil,
			withCookies(w1.Result().Cookies()...), withCookie(&http.Cookie{Name: "session_id", Value: cookie})).Code
	}
}

func TestLinkCallbackOvertakenByClaim(t *testing.T) {
	c, hooked := newHookedClaimRig(t)
	uid, finish := squatterLink(t, c, "corp")
	hooked.arm(1, func() { mustClaimVictim(t, c, uid) })
	code := finish()
	hooked.mustHaveFired(t)
	if code == http.StatusFound || c.linked(uid, "corp") {
		t.Errorf("SECURITY: overtaken link callback code=%d linked=%v", code, c.linked(uid, "corp"))
	}
	if got, _ := c.oauth("corp"); got == uid {
		t.Error("SECURITY: squatter's IdP identity signed into claimed account")
	}
}

func TestLinkLandsMidClaim(t *testing.T) {
	var hooked *listHooked
	c := newClaimRig(t, func(s *EntityUserStore) UserStore { hooked = &listHooked{EntityUserStore: s}; return hooked })
	uid, finish := squatterLink(t, c, "corp")
	code := 0
	hooked.hook = func() { code = finish() }
	mustClaimVictim(t, c, uid)
	if code == 0 || code == http.StatusFound || c.linked(uid, "corp") {
		t.Errorf("SECURITY: mid-claim link code=%d linked=%v", code, c.linked(uid, "corp"))
	}
}

func TestLinkCallbackStillLinks(t *testing.T) {
	c := newClaimRig(t)
	uid, finish := squatterLink(t, c, "corp")
	if code := finish(); code != http.StatusFound || !c.linked(uid, "corp") {
		t.Fatalf("link callback = %d linked=%v, want 302/true", code, c.linked(uid, "corp"))
	}
}

func TestLinkClaimAfterRecheckLeavesNoTokens(t *testing.T) {
	var hooked *hookedUsers
	c := newClaimRig(t, func(s *EntityUserStore) UserStore { hooked = &hookedUsers{EntityUserStore: s}; return hooked })
	tokens := newSQLOAuthTokenStore(t)
	withClaimTokenStore(t, c, tokens)
	uid, finish := squatterLink(t, c, "corp")
	fired := false
	hooked.arm(2, func() { fired = true; mustClaimVictim(t, c, uid) })
	finish()
	if !fired {
		t.Fatal("re-check credential lookup never ran claim")
	}
	wantNoToken(t, tokens, uid, "corp")
}

// ─── PKCE security ──────────────────────────────────────────────────────────

type pkceIdP struct {
	mu               sync.Mutex
	challenge, codes map[string]string
	user             *OAuth2UserInfo
}

func (*pkceIdP) Name() string                  { return "pkce" }
func (m *pkceIdP) AuthURL(state string) string { return m.AuthURLWithChallenge(state, "") }
func (m *pkceIdP) ExchangeCode(ctx context.Context, code string) (*OAuth2Token, error) {
	return m.ExchangeCodeWithVerifier(ctx, code, "")
}
func (m *pkceIdP) FetchUserInfo(context.Context, string) (*OAuth2UserInfo, error) { return m.user, nil }
func (m *pkceIdP) AuthURLWithChallenge(state, challenge string) string {
	m.mu.Lock()
	m.challenge[state] = challenge
	m.mu.Unlock()
	return "https://idp.example/authorize?state=" + url.QueryEscape(state)
}
func (m *pkceIdP) issue(state, code string) {
	m.mu.Lock()
	m.codes[code] = m.challenge[state]
	m.mu.Unlock()
}
func (m *pkceIdP) ExchangeCodeWithVerifier(_ context.Context, code, verifier string) (*OAuth2Token, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if bound := m.codes[code]; bound == "" || pkceChallenge(verifier) != bound {
		return nil, errors.New("invalid_grant: code_verifier does not match")
	}
	return &OAuth2Token{AccessToken: "at-" + code}, nil
}

func TestOAuthStolenCodeDoesNotRedeemInAnotherFlow(t *testing.T) {
	idp := &pkceIdP{challenge: map[string]string{}, codes: map[string]string{}, user: &OAuth2UserInfo{ID: "victim-sub", Email: "victim@example.com", EmailVerified: true}}
	mgr, _ := newOAuth2Manager(t, idp)
	r := mountOAuth2Routes(mgr)
	start := func() (string, *http.Cookie) {
		w := serveReq(r, http.MethodGet, "/auth/oauth/pkce", nil)
		loc, _ := url.Parse(w.Header().Get("Location"))
		return loc.Query().Get("state"), mustCookie(t, w, oauthStateCookie)
	}
	cb := func(state, code string, ck *http.Cookie) int {
		return serveReq(r, http.MethodGet, "/auth/oauth/pkce/callback?code="+code+"&state="+url.QueryEscape(state), nil,
			withReqHeader("Sec-Fetch-Site", "same-origin"), withCookie(ck)).Code
	}
	vState, vCookie := start()
	idp.issue(vState, "victim-code")
	aState, aCookie := start()
	if code := cb(aState, "victim-code", aCookie); code == http.StatusFound {
		t.Fatalf("SECURITY: stolen code redeemed in attacker flow (%d)", code)
	}
	if code := cb(vState, "victim-code", vCookie); code != http.StatusFound {
		t.Errorf("victim callback = %d, want 302", code)
	}
}

func TestBuiltInProvidersSendPKCE(t *testing.T) {
	var gotVerifier string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		gotVerifier = r.PostForm.Get("code_verifier")
		writeJSON(t, w, map[string]any{"access_token": "a"})
	}))
	t.Cleanup(srv.Close)
	gh := NewGitHubProvider("id", "secret", "https://app.example/cb")
	gh.tokenEndpoint, gh.httpClient = srv.URL, srv.Client()
	g := newGoogleTestProvider(t, srv.URL)
	providers := map[string]OAuth2PKCEProvider{"github": gh, "google": g}
	for name, p := range providers {
		u, _ := url.Parse(p.AuthURLWithChallenge("st", "chal"))
		if u.Query().Get("code_challenge") != "chal" || u.Query().Get("code_challenge_method") != "S256" {
			t.Errorf("%s: missing S256 challenge: %s", name, u)
		}
		if _, err := p.ExchangeCodeWithVerifier(ctxBg(), "c", "ver"); err != nil || gotVerifier != "ver" {
			t.Errorf("%s: verifier = %q err=%v", name, gotVerifier, err)
		}
	}
	gh.DisablePKCE, g.DisablePKCE = true, true
	for name, p := range providers {
		if u, _ := url.Parse(p.AuthURLWithChallenge("st", "chal")); u.Query().Has("code_challenge") {
			t.Errorf("%s: DisablePKCE sent challenge", name)
		}
		gotVerifier = "unset"
		if _, err := p.ExchangeCodeWithVerifier(ctxBg(), "c", "ver"); err != nil || gotVerifier != "" {
			t.Errorf("%s: DisablePKCE verifier = %q err=%v", name, gotVerifier, err)
		}
	}
}

func TestPKCEVerifierShape(t *testing.T) {
	p := NewOAuth2Plugin(OAuth2Config{StateSecret: "test-state-secret-01"})
	v := p.pkceVerifier("some.state")
	if len(v) < 43 || len(v) > 128 || strings.Trim(v, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~") != "" {
		t.Errorf("verifier %q invalid", v)
	}
	if v == p.pkceVerifier("other.state") || NewOAuth2Plugin(OAuth2Config{StateSecret: "another-secret-0001"}).pkceVerifier("some.state") == v {
		t.Error("verifier must depend on state and state key")
	}
}

// ─── Refresh lease, clobber window, state key floor & user erasure ──────────

func leaseRig(t *testing.T) (*SQLOAuthTokenStore, *GitHubProvider, *atomic.Int32) {
	t.Helper()
	var spends atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		spends.Add(1)
		writeJSON(t, w, map[string]any{"access_token": "at-new", "refresh_token": "rt-new", "expires_in": 3600})
	}))
	t.Cleanup(srv.Close)
	gh := NewGitHubProvider("id", "secret", "https://app/cb")
	gh.tokenEndpoint, gh.httpClient = srv.URL, srv.Client()
	ts := newSQLOAuthTokenStore(t)
	oauthSaveTok(t, ts, OAuthTokenRecord{UserID: "u", Provider: "github", AccessToken: "at-old", RefreshToken: "rt-0", Expiry: time.Now().Add(-time.Minute)})
	return ts, gh, &spends
}

func TestRefreshWaitsForAnotherReplicasLease(t *testing.T) {
	ts, gh, spends := leaseRig(t)
	if !oauthVal(ts.LeaseRefresh(ctxBg(), "u", "github", "rt-0", time.Now().Add(oauthRefreshLease)))(t) {
		t.Fatal("setup lease")
	}
	go func() {
		time.Sleep(150 * time.Millisecond)
		_, _ = ts.SaveIfRefreshUnchanged(ctxBg(), OAuthTokenRecord{UserID: "u", Provider: "github", AccessToken: "at-b", RefreshToken: "rt-b", Expiry: time.Now().Add(time.Hour)}, "rt-0")
	}()
	if rec := oauthVal(RefreshOAuthToken(ctxBg(), ts, gh, "u"))(t); rec.AccessToken != "at-b" {
		t.Fatalf("got %q, want at-b", rec.AccessToken)
	}
	if n := spends.Load(); n != 0 {
		t.Errorf("SECURITY: spent %d times under another lease", n)
	}
}

func TestRefreshFailsClosedWhenTheLeaseHolderNeverFinishes(t *testing.T) {
	ts, gh, spends := leaseRig(t)
	if !oauthVal(ts.LeaseRefresh(ctxBg(), "u", "github", "rt-0", time.Now().Add(oauthRefreshLease)))(t) {
		t.Fatal("setup lease")
	}
	ctx, cancel := context.WithTimeout(ctxBg(), 300*time.Millisecond)
	defer cancel()
	if _, err := RefreshOAuthToken(ctx, ts, gh, "u"); !errors.Is(err, ErrOAuthRefreshInProgress) {
		t.Errorf("err = %v, want ErrOAuthRefreshInProgress", err)
	}
	if n := spends.Load(); n != 0 {
		t.Errorf("SECURITY: spent %d times under active lease", n)
	}
}

func TestRefreshLeaseLapsesAndClears(t *testing.T) {
	ts, gh, spends := leaseRig(t)
	if !oauthVal(ts.LeaseRefresh(ctxBg(), "u", "github", "rt-0", time.Now().Add(-time.Second)))(t) {
		t.Fatal("setup lease")
	}
	if rec := oauthVal(RefreshOAuthToken(ctxBg(), ts, gh, "u"))(t); rec.AccessToken != "at-new" || spends.Load() != 1 {
		t.Fatalf("refresh = %+v spends=%d", rec, spends.Load())
	}
	if !oauthVal(ts.LeaseRefresh(ctxBg(), "u", "github", "rt-new", time.Now().Add(time.Minute)))(t) {
		t.Error("lease not cleared by refresh")
	}
}

type lateGrantStore struct {
	inner        OAuthTokenStore
	exchangeDone atomic.Bool
	injected     bool
	injectErr    error
}

func (s *lateGrantStore) Get(ctx context.Context, userID, provider string) (OAuthTokenRecord, error) {
	snap, err := s.inner.Get(ctx, userID, provider)
	if err == nil {
		s.inject(ctx, userID, provider)
	}
	return snap, err
}
func (s *lateGrantStore) Save(ctx context.Context, rec OAuthTokenRecord) error {
	s.inject(ctx, rec.UserID, rec.Provider)
	return s.inner.Save(ctx, rec)
}
func (s *lateGrantStore) SaveIfRefreshUnchanged(ctx context.Context, rec OAuthTokenRecord, from string) (bool, error) {
	s.inject(ctx, rec.UserID, rec.Provider)
	return s.inner.SaveIfRefreshUnchanged(ctx, rec, from)
}
func (s *lateGrantStore) Delete(ctx context.Context, userID, provider string) error {
	return s.inner.Delete(ctx, userID, provider)
}
func (s *lateGrantStore) inject(ctx context.Context, userID, provider string) {
	if !s.exchangeDone.Load() || s.injected {
		return
	}
	s.injected = true
	s.injectErr = s.inner.Save(ctx, OAuthTokenRecord{
		UserID: userID, Provider: provider, AccessToken: "newer-access", RefreshToken: "rt-newer", Expiry: time.Now().Add(time.Hour), // not-a-secret: fixture
	})
}

func TestOAuthRedRefreshClobberWindow(t *testing.T) {
	store := newSQLOAuthTokenStore(t)
	oauthSaveTok(t, store, OAuthTokenRecord{UserID: "u1", Provider: "google", AccessToken: "stale-access", RefreshToken: "rt-old", Expiry: time.Now().Add(-time.Minute)}) // not-a-secret: fixture
	wrapped := &lateGrantStore{inner: store}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		wrapped.exchangeDone.Store(true)
		writeJSON(t, w, map[string]any{"access_token": "refreshed-access", "expires_in": 3600})
	}))
	t.Cleanup(srv.Close)
	_ = oauthVal(RefreshOAuthToken(ctxBg(), wrapped, newGoogleTestProvider(t, srv.URL), "u1"))(t)
	if wrapped.injectErr != nil || !wrapped.injected {
		t.Fatalf("injection setup: injected=%v err=%v", wrapped.injected, wrapped.injectErr)
	}
	if got := oauthVal(store.Get(ctxBg(), "u1", "google"))(t); got.RefreshToken != "rt-newer" || got.AccessToken != "newer-access" {
		t.Errorf("SECURITY: [oauth-refresh-clobber-window] stored %+v, want newer-access/rt-newer", got)
	}
}

func TestStateSecretTooShortRefused(t *testing.T) {
	for _, secret := range []string{"s", strings.Repeat("a", 8), strings.Repeat("a", 15)} {
		func() {
			defer func() { _ = recover() }()
			_ = NewOAuth2Plugin(OAuth2Config{StateSecret: secret})
			t.Errorf("SECURITY: [oauth-state-key] accepted StateSecret of %d bytes", len(secret))
		}()
	}
	_ = NewOAuth2Plugin(OAuth2Config{})
	_ = NewOAuth2Plugin(OAuth2Config{StateSecret: strings.Repeat("a", 16)})
}

func TestEraseRemovesOAuthTokens(t *testing.T) {
	db := sqltest.OpenMemory(t)
	s := oauthVal(NewSQLOAuthTokenStore(db, SQLOAuthTokenStoreConfig{Table: "provider_tokens", EncryptionKey: []byte("erase-oauth-token-key")}))(t)
	for _, u := range []string{"victim", "bystander"} {
		oauthSaveTok(t, s, OAuthTokenRecord{UserID: u, Provider: "google", AccessToken: "at-" + u, RefreshToken: "rt-" + u, Expiry: time.Now().Add(time.Hour)})
	}
	app, dir := framework.NewApp(framework.WithDB(db)), t.TempDir()
	oauthOK(t, app.ExportData(ctxBg(), dir))
	if rows := ndjsonRows(t, dir, "oauth_tokens-provider_tokens"); len(rows) != 2 {
		t.Errorf("export holds %d token row(s), want 2", len(rows))
	}
	_ = oauthVal(app.EraseUserData(ctxBg(), "victim"))(t)
	if _, err := s.Get(ctxBg(), "victim", "google"); err == nil {
		t.Error("erased user's provider token still stored")
	}
	_ = oauthVal(s.Get(ctxBg(), "bystander", "google"))(t)
}
