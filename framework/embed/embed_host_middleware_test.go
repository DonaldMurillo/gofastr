package embed

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

var (
	testNonceKey = []byte("nonce-key-nonce-key-nonce-key-32")
	testGrantKey = []byte("grant-key-grant-key-grant-key-32")
)

type testScreen struct{ path string }

func (s testScreen) RoutePath() string { return s.path }

func newSurfaceErr(s Surface) error {
	_, err := New(Config{Surfaces: []Surface{s}, BurnStore: NewMemoryBurnStore()})
	return err
}

func newSurfaceHost(t *testing.T, s Surface, mutate ...func(*Config)) *Host {
	t.Helper()
	cfg := Config{Surfaces: []Surface{s}, BurnStore: NewMemoryBurnStore()}
	for _, m := range mutate {
		m(&cfg)
	}
	h, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	h.SetKeys(testNonceKey, testGrantKey)
	return h
}

func testHost(t *testing.T, mutate ...func(*Config)) *Host {
	t.Helper()
	return newSurfaceHost(t, Surface{
		Name:    "dashboard",
		Screen:  testScreen{"/embed/dashboard"},
		Origins: []string{"https://acme.com", "https://shop.acme.com"},
		Scopes:  []string{"read", "comment"},
		Reach:   []string{"/api/posts"},
	}, mutate...)
}

func middlewareHost(t *testing.T, mutate ...func(*Config)) *Host {
	t.Helper()
	return testHost(t, append([]func(*Config){func(c *Config) {
		c.Resolve = func(_ context.Context, subject string) (any, error) { return subject, nil }
	}}, mutate...)...)
}

func mustMintNonce(t *testing.T, h *Host, surface, subject, origin string, scopes []string) string {
	t.Helper()
	tok, err := h.MintNonce(context.Background(), surface, subject, origin, scopes)
	if err != nil {
		t.Fatalf("MintNonce: %v", err)
	}
	return tok
}

func mustExchange(t *testing.T, h *Host, tok, origin string) ExchangeResult {
	t.Helper()
	res, err := h.Exchange(context.Background(), tok, origin)
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	return res
}

func grantFor(t *testing.T, h *Host) string {
	t.Helper()
	tok := mustMintNonce(t, h, "dashboard", "u-7", "https://acme.com", nil)
	return mustExchange(t, h, tok, "https://acme.com").Grant
}

type probe struct {
	reached, hasGrant, sawCookie bool
	user                         any
	grant                        Grant
}

func (p *probe) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.reached = true
		p.user, _ = ctxUser(r.Context())
		p.grant, p.hasGrant = GrantFromContext(r.Context())
		p.sawCookie = r.Header.Get("Cookie") != ""
		w.WriteHeader(http.StatusOK)
	})
}

func ctxUser(ctx context.Context) (any, bool) { return handler.GetUser(ctx) }

func serveProbe(wrap func(http.Handler) http.Handler, method, path, grant string, mod func(*http.Request)) (*httptest.ResponseRecorder, *probe) {
	p := &probe{}
	req := httptest.NewRequest(method, path, nil)
	if grant != "" {
		req.Header.Set(GrantHeader, grant)
	}
	if mod != nil {
		mod(req)
	}
	rec := httptest.NewRecorder()
	wrap(p.handler()).ServeHTTP(rec, req)
	return rec, p
}

func serveGrant(h *Host, method, path, grant string, mod func(*http.Request)) (*httptest.ResponseRecorder, *probe) {
	return serveProbe(h.Middleware(), method, path, grant, mod)
}

func captureGrantCtx(t *testing.T, h *Host, path, grant string) context.Context {
	t.Helper()
	var held context.Context
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set(GrantHeader, grant)
	rec := httptest.NewRecorder()
	h.Middleware()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		held = r.Context()
	})).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || held == nil {
		t.Fatalf("connect %s: status=%d held=%v", path, rec.Code, held != nil)
	}
	return held
}

func TestNewRejectsBadConfig(t *testing.T) {
	ok := Surface{Name: "dash", Screen: testScreen{"/d"}, Origins: []string{"https://acme.com"}}
	bad := []struct {
		why string
		cfg Config
	}{
		{"no surfaces", Config{BurnStore: NewMemoryBurnStore()}},
		{"no burn store", Config{Surfaces: []Surface{ok}}},
		{"no origins", Config{Surfaces: []Surface{{Name: "dash", Screen: testScreen{"/d"}}}, BurnStore: NewMemoryBurnStore()}},
		{"relative path", Config{Surfaces: []Surface{{Name: "dash", Screen: testScreen{"d"}, Origins: []string{"https://acme.com"}}}, BurnStore: NewMemoryBurnStore()}},
		{"uppercase name", Config{Surfaces: []Surface{{Name: "Dash", Screen: testScreen{"/d"}, Origins: []string{"https://acme.com"}}}, BurnStore: NewMemoryBurnStore()}},
		{"traversal name", Config{Surfaces: []Surface{{Name: "../x", Screen: testScreen{"/d"}, Origins: []string{"https://acme.com"}}}, BurnStore: NewMemoryBurnStore()}},
		{"duplicate name", Config{Surfaces: []Surface{ok, ok}, BurnStore: NewMemoryBurnStore()}},
	}
	for _, c := range bad {
		if _, err := New(c.cfg); err == nil {
			t.Errorf("New with %s: want an error", c.why)
		}
	}
}

func TestMintNonceEnforcesSurfaceOriginAndScopes(t *testing.T) {
	h := testHost(t)
	ctx := context.Background()
	for _, tc := range []struct {
		name, surface, origin string
		scopes                []string
		wantOK                bool
	}{
		{"listed trailing slash", "dashboard", "https://acme.com/", nil, true},
		{"undeclared surface", "nope", "https://acme.com", nil, false},
		{"unlisted origin", "dashboard", "https://evil.com", nil, false},
		{"narrowed scope", "dashboard", "https://acme.com", []string{"read"}, true},
		{"undeclared scope", "dashboard", "https://acme.com", []string{"admin"}, false},
	} {
		if _, err := h.MintNonce(ctx, tc.surface, "u-1", tc.origin, tc.scopes); (err == nil) != tc.wantOK {
			t.Errorf("%s: err=%v wantOK=%v", tc.name, err, tc.wantOK)
		}
	}
	tok := mustMintNonce(t, h, "dashboard", "u-1", "https://acme.com", nil)
	n, err := VerifyNonce(testNonceKey, tok, time.Now())
	if err != nil {
		t.Fatalf("VerifyNonce: %v", err)
	}
	if len(n.Scopes) != 2 {
		t.Fatalf("scopes = %v, want the surface's declared set", n.Scopes)
	}
}

func TestMintRefusesWithoutKeys(t *testing.T) {
	h, err := New(Config{
		Surfaces:  []Surface{{Name: "dash", Screen: testScreen{"/d"}, Origins: []string{"https://acme.com"}}},
		BurnStore: NewMemoryBurnStore(),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if h.Ready() {
		t.Fatal("a keyless host reports ready")
	}
	if _, err := h.MintNonce(context.Background(), "dash", "u", "https://acme.com", nil); err == nil {
		t.Error("minting without a key succeeded")
	}
	if _, err := h.Exchange(context.Background(), "emb_x.y", ""); err == nil {
		t.Error("exchanging without a key succeeded")
	}
}

func TestExchangeIsSingleUseAndIdempotent(t *testing.T) {
	h := testHost(t)
	tok := mustMintNonce(t, h, "dashboard", "u-1", "https://acme.com", nil)
	first := mustExchange(t, h, tok, "https://acme.com")
	if first.Replay {
		t.Fatal("the first exchange reported a replay")
	}
	if !strings.HasPrefix(first.Grant, GrantPrefix) {
		t.Fatalf("grant %q missing prefix", first.Grant)
	}
	second := mustExchange(t, h, tok, "https://acme.com")
	if !second.Replay || second.Grant != first.Grant || !second.Expires.Equal(first.Expires) {
		t.Fatalf("second exchange = %+v, want replay of %+v", second, first)
	}
}

func TestExchangeRejectsSpentNonceAfterWindow(t *testing.T) {
	h := testHost(t, func(c *Config) { c.GrantTTL = 30 * time.Millisecond })
	tok := mustMintNonce(t, h, "dashboard", "u-1", "https://acme.com", nil)
	mustExchange(t, h, tok, "https://acme.com")
	time.Sleep(60 * time.Millisecond)
	if _, err := h.Exchange(context.Background(), tok, "https://acme.com"); !errors.Is(err, ErrSpent) {
		t.Fatalf("after the idempotency window: err = %v, want ErrSpent", err)
	}
}

func TestExchangeChecksFramedOrigin(t *testing.T) {
	ctx := context.Background()
	h := testHost(t)
	tok := mustMintNonce(t, h, "dashboard", "u-1", "https://acme.com", nil)
	if _, err := h.Exchange(ctx, tok, "https://ACME.com:443/"); err != nil {
		t.Fatalf("normalized-equal framed origin rejected: %v", err)
	}

	h2 := testHost(t)
	tok2 := mustMintNonce(t, h2, "dashboard", "u-1", "https://acme.com", nil)
	for _, bad := range []string{"https://shop.acme.com", "https://evil.com"} {
		if _, err := h2.Exchange(ctx, tok2, bad); err == nil {
			t.Errorf("Exchange(%q) succeeded, want error", bad)
		}
	}
	if res, err := h2.Exchange(ctx, tok2, "https://acme.com"); err != nil || res.Replay {
		t.Errorf("a rejected exchange consumed the nonce: res=%+v err=%v", res, err)
	}
}

func TestExchangeFailsClosedWhenConfigChanges(t *testing.T) {
	ctx := context.Background()
	tok := mustMintNonce(t, testHost(t), "dashboard", "u-1", "https://acme.com", nil)
	gone := newSurfaceHost(t, Surface{Name: "other", Screen: testScreen{"/o"}, Origins: []string{"https://acme.com"}})
	if _, err := gone.Exchange(ctx, tok, "https://acme.com"); err == nil {
		t.Error("a nonce for a removed surface still exchanged")
	}
	delisted := newSurfaceHost(t, Surface{Name: "dashboard", Screen: testScreen{"/embed/dashboard"}, Origins: []string{"https://other.example"}})
	if _, err := delisted.Exchange(ctx, tok, "https://acme.com"); err == nil {
		t.Error("a nonce for a de-listed origin still exchanged")
	}
}

func TestHostVerifyGrantTracksConfig(t *testing.T) {
	ctx := context.Background()
	h := testHost(t)
	tok := mustMintNonce(t, h, "dashboard", "u-1", "https://acme.com", []string{"read"})
	res := mustExchange(t, h, tok, "https://acme.com")
	g, err := h.VerifyGrant(ctx, res.Grant)
	if err != nil {
		t.Fatalf("VerifyGrant: %v", err)
	}
	if g.Subject != "u-1" || !g.HasScope("read") || g.HasScope("comment") {
		t.Fatalf("grant claims wrong: %+v", g)
	}
	if _, err := h.VerifyGrant(ctx, tok); err == nil {
		t.Error("Host.VerifyGrant accepted a nonce")
	}
	delisted := newSurfaceHost(t, Surface{Name: "dashboard", Screen: testScreen{"/embed/dashboard"}, Origins: []string{"https://other.example"}})
	if _, err := delisted.VerifyGrant(ctx, res.Grant); err == nil {
		t.Error("a grant for a de-listed origin still verified")
	}
}

func TestPrunesExpiredBurns(t *testing.T) {
	assertBurnStorePrunes(t, NewMemoryBurnStore())
}

func TestSpentNonceSurvivesAPruneWhenItOutlivesItsGrant(t *testing.T) {
	h := testHost(t, func(c *Config) {
		c.BurnStore = NewMemoryBurnStore()
		c.NonceTTL = time.Hour
		c.GrantTTL = 50 * time.Millisecond
		c.GrantMaxAge = time.Hour
	})
	ctx := context.Background()
	tok := mustMintNonce(t, h, "dashboard", "u-1", "https://acme.com", nil)
	first := mustExchange(t, h, tok, "https://acme.com")

	time.Sleep(80 * time.Millisecond)
	if err := h.Prune(ctx); err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if second, err := h.Exchange(ctx, tok, "https://acme.com"); !errors.Is(err, ErrSpent) {
		t.Fatalf("after prune: res=%+v (first=%q) err=%v, want ErrSpent", second, first.Grant, err)
	}
}

func TestExchangeRequiresAReportedOrigin(t *testing.T) {
	h := testHost(t)
	tok := mustMintNonce(t, h, "dashboard", "u-1", "https://acme.com", nil)
	if _, err := h.Exchange(context.Background(), tok, ""); err == nil {
		t.Fatal("an exchange with no reported origin succeeded")
	}
	if res, err := h.Exchange(context.Background(), tok, "https://acme.com"); err != nil || res.Replay {
		t.Fatalf("the rejected exchange consumed the nonce: res=%+v err=%v", res, err)
	}
}

func TestVerifyGrantIntersectsWithCurrentScopes(t *testing.T) {
	ctx := context.Background()
	wide := testHost(t, func(c *Config) { c.Surfaces[0].Scopes = []string{"read", "admin"} })
	tok := mustMintNonce(t, wide, "dashboard", "u-1", "https://acme.com", nil)
	res := mustExchange(t, wide, tok, "https://acme.com")
	if g, err := wide.VerifyGrant(ctx, res.Grant); err != nil || !g.HasScope("admin") {
		t.Fatalf("baseline: want admin scope: %+v %v", g, err)
	}

	narrowed := testHost(t, func(c *Config) { c.Surfaces[0].Scopes = []string{"read"} })
	g, err := narrowed.VerifyGrant(ctx, res.Grant)
	if err != nil {
		t.Fatalf("VerifyGrant on narrowed host: %v", err)
	}
	if g.HasScope("admin") || !g.HasScope("read") {
		t.Fatalf("narrowed grant scopes = %v, want [read]", g.Scopes)
	}
	ref, err := narrowed.Refresh(ctx, res.Grant)
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	after, err := narrowed.VerifyGrant(ctx, ref.Token)
	if err != nil {
		t.Fatalf("VerifyGrant after refresh: %v", err)
	}
	if after.HasScope("admin") {
		t.Fatalf("refresh restored a revoked scope: %v", after.Scopes)
	}
}

func TestMiddlewarePassesThroughOrdinaryRequests(t *testing.T) {
	rec, p := serveGrant(middlewareHost(t), http.MethodGet, "/api/posts", "", func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: "session", Value: "abc"})
	})
	if !p.reached || rec.Code != http.StatusOK || p.hasGrant || !p.sawCookie {
		t.Fatalf("ordinary request: status=%d reached=%v hasGrant=%v sawCookie=%v", rec.Code, p.reached, p.hasGrant, p.sawCookie)
	}
}

func TestMiddlewareAuthenticatesAGrantCarryingRequest(t *testing.T) {
	h := middlewareHost(t)
	rec, p := serveGrant(h, http.MethodPost, "/api/posts", grantFor(t, h), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", rec.Code)
	}
	if got, _ := p.user.(string); got != "u-7" {
		t.Fatalf("handler saw user %v, want u-7", p.user)
	}
	if !p.hasGrant || !p.grant.HasScope("read") {
		t.Fatalf("grant did not reach handler: %+v hasGrant=%v", p.grant, p.hasGrant)
	}
}

type callbackOriginSource struct {
	stubOriginSource
	allows func() bool
}

func (s *callbackOriginSource) Allows(context.Context, string, string) (bool, error) {
	return s.allows(), nil
}

func TestMiddlewareUsesTheSurfaceResolvedDuringVerification(t *testing.T) {
	h := middlewareHost(t)
	now := time.Now()
	token, err := MintGrant(testGrantKey, Nonce{
		Surface: "dashboard", Subject: "u-7", Origin: "https://custom.example",
	}, time.Minute, now.Add(time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	h.originSource = &callbackOriginSource{allows: func() bool {
		delete(h.surfaces, "dashboard")
		return true
	}}
	req := httptest.NewRequest(http.MethodGet, "/embed/dashboard", nil)
	req.Header.Set(GrantHeader, token)
	p := &probe{}
	serve := h.Middleware()(p.handler())
	rec := httptest.NewRecorder()
	serve.ServeHTTP(rec, req.Clone(req.Context()))
	if rec.Code != http.StatusOK || !p.hasGrant {
		t.Fatalf("status=%d hasGrant=%t, want 200 with grant", rec.Code, p.hasGrant)
	}
	rec = httptest.NewRecorder()
	serve.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unknown surface at verification: status=%d, want 401", rec.Code)
	}
}

func TestMiddlewareDiscardsCookiesOnAnEmbedRequest(t *testing.T) {
	h := middlewareHost(t)
	_, p := serveGrant(h, http.MethodPost, "/api/posts", grantFor(t, h), func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: "__Host-gofastr-session", Value: "someone-elses-session"})
	})
	if p.sawCookie {
		t.Fatal("embed request reached handler with cookie intact")
	}
	if got, _ := p.user.(string); got != "u-7" {
		t.Fatalf("handler saw user %v, want u-7", p.user)
	}
}

func TestMiddlewareRefusesABadGrant(t *testing.T) {
	h := middlewareHost(t)
	nonce := mustMintNonce(t, h, "dashboard", "u-7", "https://acme.com", nil)
	for name, tok := range map[string]string{
		"garbage":        "not-a-grant",
		"a nonce":        nonce,
		"wrong key":      "emg_eyJzIjoiZGFzaGJvYXJkIn0.AAAA",
		"empty-ish junk": "emg_.",
	} {
		rec, p := serveGrant(h, http.MethodPost, "/api/posts", tok, nil)
		if rec.Code != http.StatusUnauthorized || p.reached {
			t.Errorf("%s: status=%d reached=%v, want 401 and no handler", name, rec.Code, p.reached)
		}
	}
}

func TestMiddlewareFailsClosedWhenTheSubjectVanishes(t *testing.T) {
	h := middlewareHost(t, func(c *Config) {
		c.Resolve = func(context.Context, string) (any, error) { return nil, context.DeadlineExceeded }
	})
	rec, p := serveGrant(h, http.MethodPost, "/api/posts", grantFor(t, h), nil)
	if rec.Code != http.StatusForbidden || p.reached {
		t.Fatalf("status=%d reached=%v, want 403 and no handler", rec.Code, p.reached)
	}
}

func TestCSRFExemptRejectsPathTraversal(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/__gofastr/embed/%2e%2e/%2e%2e/admin/delete", nil)
	if CSRFExempt(req) {
		t.Fatal("CSRFExempt exempted a traversal path that escapes the embed prefix")
	}
}

func TestCSRFExemptSurfacePrefixIsSafeMethodsOnly(t *testing.T) {
	for _, m := range []string{http.MethodGet, http.MethodHead, http.MethodOptions} {
		if !CSRFExempt(httptest.NewRequest(m, "/__gofastr/embed/reports", nil)) {
			t.Errorf("%s on surface prefix was not exempt", m)
		}
	}
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		if CSRFExempt(httptest.NewRequest(m, "/__gofastr/embed/reports/export", nil)) {
			t.Errorf("%s under surface prefix was exempted from CSRF", m)
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/__gofastr/embed/reports/export", nil)
	req.Header.Set(GrantHeader, "emg_whatever")
	if !CSRFExempt(req) {
		t.Error("grant-bearing POST lost its exemption")
	}
}

func TestMiddlewareRefusesToRunAfterAnAuthenticator(t *testing.T) {
	h := middlewareHost(t)
	grant := grantFor(t, h)
	for _, tc := range []struct {
		name string
		seed func(context.Context) context.Context
	}{
		{"a user is already resolved", func(ctx context.Context) context.Context { return handler.SetUser(ctx, "cookie-user") }},
		{"a tenant is already resolved", func(ctx context.Context) context.Context { return handler.SetTenant(ctx, "tenant-of-the-cookie") }},
		{"a tenant id is already resolved", func(ctx context.Context) context.Context { return tenant.SetTenantID(ctx, "tenant-of-the-cookie") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, p := serveGrant(h, http.MethodGet, "/embed/dashboard", grant, func(r *http.Request) {
				*r = *r.WithContext(tc.seed(r.Context()))
			})
			if p.reached || rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "OUTERMOST") {
				t.Fatalf("status=%d reached=%v body=%q, want 500 naming OUTERMOST", rec.Code, p.reached, rec.Body.String())
			}
		})
	}
}

func TestGrantResponsesAreNotCacheable(t *testing.T) {
	h := middlewareHost(t)
	rec, p := serveGrant(h, http.MethodGet, "/embed/dashboard", grantFor(t, h), nil)
	if !p.reached {
		t.Fatalf("handler did not run: %d %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); !strings.Contains(got, "no-store") {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	if vary := rec.Header().Values("Vary"); !containsFold(vary, GrantHeader) {
		t.Fatalf("Vary = %v, want %q", vary, GrantHeader)
	}
}

type grantReadFromRecorder struct {
	*httptest.ResponseRecorder
	copied bool
}

func (r *grantReadFromRecorder) ReadFrom(src io.Reader) (int64, error) {
	r.copied = true
	return io.Copy(r.ResponseRecorder, src)
}

func TestGrantCachePolicySurvivesDownstreamHeaders(t *testing.T) {
	h := middlewareHost(t)
	grant := grantFor(t, h)
	for _, tc := range []struct {
		name   string
		status int
		write  func(http.ResponseWriter)
	}{
		{"explicit", http.StatusAccepted, func(w http.ResponseWriter) { w.WriteHeader(http.StatusAccepted) }},
		{"implicit", http.StatusOK, func(w http.ResponseWriter) { _, _ = w.Write([]byte("asset")) }},
		{"copy", http.StatusOK, func(w http.ResponseWriter) {
			_, _ = io.Copy(w, struct{ io.Reader }{strings.NewReader("asset")})
		}},
		{"flush", http.StatusOK, func(w http.ResponseWriter) {
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Error(err)
			}
		}},
		{"no write", http.StatusOK, func(http.ResponseWriter) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkGrantCachePolicyCase(t, h, grant, tc.name, tc.status, tc.write)
		})
	}
}

func checkGrantCachePolicyCase(t *testing.T, h *Host, grant, name string, wantStatus int, write func(http.ResponseWriter)) {
	t.Helper()
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.Header().Set("Vary", "Accept-Encoding")
		write(w)
	})
	req := httptest.NewRequest(http.MethodGet, "/embed/dashboard", nil)
	req.Header.Set(GrantHeader, grant)
	rec := &grantReadFromRecorder{ResponseRecorder: httptest.NewRecorder()}
	h.Middleware()(next).ServeHTTP(rec, req)
	if name == "copy" && (!rec.copied || rec.Body.String() != "asset") {
		t.Errorf("ReadFrom called=%t body=%q, want true and asset", rec.copied, rec.Body.String())
	}
	res := rec.Result()
	defer res.Body.Close()
	if res.StatusCode != wantStatus {
		t.Errorf("status = %d, want %d", res.StatusCode, wantStatus)
	}
	if got := res.Header.Get("Cache-Control"); got != "private, no-store" {
		t.Errorf("Cache-Control = %q, want private, no-store", got)
	}
	if vary := res.Header.Values("Vary"); !containsFold(vary, GrantHeader) || !containsFold(vary, "Accept-Encoding") {
		t.Errorf("Vary = %v, want %s and Accept-Encoding", vary, GrantHeader)
	}
}

func TestOrdinaryRequestsKeepTheirCacheability(t *testing.T) {
	rec, p := serveGrant(middlewareHost(t), http.MethodGet, "/embed/dashboard", "", nil)
	if !p.reached {
		t.Fatal("request with no grant should pass through untouched")
	}
	if got := rec.Header().Get("Cache-Control"); got != "" {
		t.Fatalf("Cache-Control = %q on non-embed request, want empty", got)
	}
}

func TestGrantExpiryBoundsTheRequestContext(t *testing.T) {
	const ttl = 5 * time.Second
	h := middlewareHost(t, func(c *Config) { c.GrantTTL = ttl; c.GrantMaxAge = time.Minute })
	held := captureGrantCtx(t, h, "/embed/dashboard", grantFor(t, h))
	deadline, hadDeadline := held.Deadline()
	if !hadDeadline {
		t.Fatal("request context carried no deadline")
	}
	if until := time.Until(deadline); until > ttl {
		t.Fatalf("deadline is %s away, want bounded by %s", until, ttl)
	}
}

func TestTypedNilSubjectIsNotInstalledAsAUser(t *testing.T) {
	type user struct{ ID string }
	h := testHost(t, func(c *Config) {
		c.Resolve = func(context.Context, string) (any, error) { var u *user; return u, nil }
	})
	_, p := serveGrant(h, http.MethodGet, "/embed/dashboard", grantFor(t, h), nil)
	if !p.reached || p.user != nil {
		t.Fatalf("reached=%v user=%#v, want reached with nil user", p.reached, p.user)
	}
}

func containsFold(vals []string, want string) bool {
	for _, v := range vals {
		for part := range strings.SplitSeq(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), want) {
				return true
			}
		}
	}
	return false
}

func TestRequireScopeRefusesAGrantWithoutIt(t *testing.T) {
	h := middlewareHost(t)
	rec, p := serveProbe(func(next http.Handler) http.Handler {
		return h.Middleware()(h.RequireScope("admin")(next))
	}, http.MethodPost, "/embed/dashboard/delete", grantFor(t, h), nil)
	if p.reached || rec.Code != http.StatusForbidden {
		t.Fatalf("status=%d reached=%v, want 403 and no handler", rec.Code, p.reached)
	}
}

func TestRequireScopeAdmitsADeclaredScope(t *testing.T) {
	h := middlewareHost(t)
	rec, p := serveProbe(func(next http.Handler) http.Handler {
		return h.Middleware()(h.RequireScope("read")(next))
	}, http.MethodGet, "/embed/dashboard/data", grantFor(t, h), nil)
	if !p.reached {
		t.Fatalf("grant carrying read was refused: status %d", rec.Code)
	}
	if p.grant.Subject != "u-7" {
		t.Errorf("subject = %q, want u-7", p.grant.Subject)
	}
}

func TestRequireScopeLetsOrdinaryTrafficPast(t *testing.T) {
	h := middlewareHost(t)
	rec, p := serveProbe(func(next http.Handler) http.Handler {
		return h.Middleware()(h.RequireScope("admin")(next))
	}, http.MethodGet, "/embed/dashboard/data", "", nil)
	if !p.reached {
		t.Fatalf("ordinary request with no grant was refused: status %d", rec.Code)
	}
}

func TestRequireScopeRefusesAnUncheckedGrantHeader(t *testing.T) {
	h := middlewareHost(t)
	rec, p := serveProbe(h.RequireScope("admin"), http.MethodPost, "/embed/dashboard/delete", grantFor(t, h), nil)
	if p.reached || rec.Code != http.StatusForbidden {
		t.Fatalf("status=%d reached=%v, want 403 and no handler", rec.Code, p.reached)
	}
}

func TestMiddlewareDropsBearerCredentials(t *testing.T) {
	h := middlewareHost(t)
	req := httptest.NewRequest(http.MethodGet, "/embed/dashboard/data", nil)
	req.Header.Set(GrantHeader, grantFor(t, h))
	req.Header.Set("Authorization", "Bearer someone-elses-jwt")
	req.Header.Set("X-API-Key", "gfsk_someone_elses_token")
	req.AddCookie(&http.Cookie{Name: "session", Value: "someone-elses-session"})
	var saw http.Header
	h.Middleware()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		saw = r.Header.Clone()
	})).ServeHTTP(httptest.NewRecorder(), req)
	for _, hdr := range []string{"Authorization", "X-API-Key", "Cookie"} {
		if saw.Get(hdr) != "" {
			t.Errorf("%s survived into an embed request: %q", hdr, saw.Get(hdr))
		}
	}
}

func TestVerifyRejectsAnEmptyKey(t *testing.T) {
	now := time.Now()
	forgedGrant, err := sign(GrantPrefix, []byte{}, grantClaims{
		Surface: "dashboard", Origin: "https://acme.com",
		Expires: now.Add(time.Hour).Unix(), Deadline: now.Add(time.Hour).Unix(),
	})
	if err != nil {
		t.Fatalf("sign grant: %v", err)
	}
	if _, err := VerifyGrant(nil, forgedGrant, now); err == nil {
		t.Error("VerifyGrant accepted a token under a nil key")
	}
	forgedNonce, err := sign(NoncePrefix, []byte{}, nonceClaims{
		Surface: "dashboard", ID: "n1", Origin: "https://acme.com",
		Expires: now.Add(time.Hour).Unix(),
	})
	if err != nil {
		t.Fatalf("sign nonce: %v", err)
	}
	if _, err := VerifyNonce([]byte{}, forgedNonce, now); err == nil {
		t.Error("VerifyNonce accepted a token under an empty key")
	}
}

func TestGrantMaxAgeMustExceedGrantTTL(t *testing.T) {
	_, err := New(Config{
		Surfaces:    []Surface{{Name: "dashboard", Screen: testScreen{"/d"}, Origins: []string{"https://acme.com"}}},
		BurnStore:   NewMemoryBurnStore(),
		GrantTTL:    15 * time.Minute,
		GrantMaxAge: 15 * time.Minute,
	})
	if err == nil {
		t.Fatal("GrantMaxAge == GrantTTL was accepted")
	}
}

type tenantProbe struct {
	reached  bool
	tenantID string
	ctxValue any
}

func serveTenantGrant(t *testing.T, h *Host, mod func(*http.Request)) (*httptest.ResponseRecorder, *tenantProbe) {
	t.Helper()
	p := &tenantProbe{}
	req := httptest.NewRequest(http.MethodGet, "/embed/dashboard", nil)
	req.Header.Set(GrantHeader, grantFor(t, h))
	if mod != nil {
		mod(req)
	}
	rec := httptest.NewRecorder()
	h.Middleware()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		p.reached = true
		p.tenantID = tenant.GetTenantID(r.Context())
		p.ctxValue, _ = handler.GetTenant(r.Context())
	})).ServeHTTP(rec, req)
	return rec, p
}

func TestResolveTenantInstallsTheSubjectsTenant(t *testing.T) {
	h := testHost(t, func(c *Config) {
		c.Resolve = func(_ context.Context, subject string) (any, error) { return subject, nil }
		c.ResolveTenant = func(_ context.Context, subject string) (string, error) {
			if subject != "u-7" {
				t.Fatalf("resolver saw subject %q, want u-7", subject)
			}
			return "tenant-of-u-7", nil
		}
	})
	_, p := serveTenantGrant(t, h, nil)
	if !p.reached || p.tenantID != "tenant-of-u-7" || p.ctxValue != "tenant-of-u-7" {
		t.Fatalf("tenant probe = %+v, want reached with tenant-of-u-7", p)
	}
}

func TestRequestCannotInfluenceTheResolvedTenant(t *testing.T) {
	h := testHost(t, func(c *Config) {
		c.ResolveTenant = func(context.Context, string) (string, error) { return "correct-tenant", nil }
	})
	_, p := serveTenantGrant(t, h, func(r *http.Request) {
		r.Header.Set("X-Tenant-ID", "attacker-tenant")
		r.Header.Set("X-Tenant", "attacker-tenant")
		r.Header.Set("Cookie", "tenant=attacker-tenant")
	})
	if p.tenantID != "correct-tenant" {
		t.Fatalf("tenant = %q — request influenced it", p.tenantID)
	}
}

func TestResolveTenantErrorFailsClosed(t *testing.T) {
	h := testHost(t, func(c *Config) {
		c.ResolveTenant = func(context.Context, string) (string, error) { return "", errors.New("tenant lookup down") }
	})
	rec, p := serveTenantGrant(t, h, nil)
	if p.reached || rec.Code != http.StatusForbidden {
		t.Fatalf("status=%d reached=%v, want 403 and no handler", rec.Code, p.reached)
	}
}

func TestWithoutResolveTenantNothingIsInstalled(t *testing.T) {
	_, p := serveTenantGrant(t, testHost(t), nil)
	if !p.reached || p.tenantID != "" || p.ctxValue != nil {
		t.Fatalf("tenant probe = %+v, want reached with empty tenant", p)
	}
}

func TestEmptyTenantIsNotAnError(t *testing.T) {
	h := testHost(t, func(c *Config) {
		c.ResolveTenant = func(context.Context, string) (string, error) { return "", nil }
	})
	_, p := serveTenantGrant(t, h, nil)
	if !p.reached || p.tenantID != "" {
		t.Fatalf("tenant probe = %+v, want reached with empty tenant", p)
	}
}

func TestRecheckRepeatsTheSubjectLookups(t *testing.T) {
	tid, gone, userless := "tenant-a", false, false
	h := testHost(t, func(c *Config) {
		c.Resolve = func(_ context.Context, subject string) (any, error) {
			if gone {
				return nil, errors.New("subject deleted")
			}
			if userless {
				return nil, nil
			}
			return subject, nil
		}
		c.ResolveTenant = func(context.Context, string) (string, error) { return tid, nil }
	})
	held := captureGrantCtx(t, h, "/embed/dashboard", grantFor(t, h))

	tid = "tenant-b"
	if fresh, ok := handler.RecheckPrincipal(held); !ok || tenant.GetTenantID(fresh) != "tenant-b" {
		t.Fatalf("re-check = (%q, %v), want tenant-b", tenant.GetTenantID(fresh), ok)
	}
	tid = ""
	if fresh, ok := handler.RecheckPrincipal(held); !ok || tenant.GetTenantID(fresh) != "" {
		t.Fatalf("re-check kept tenant %q", tenant.GetTenantID(fresh))
	}
	userless = true
	if _, ok := handler.RecheckPrincipal(held); ok {
		t.Fatal("re-check passed for userless subject")
	}
	gone = true
	if _, ok := handler.RecheckPrincipal(held); ok {
		t.Fatal("re-check passed for deleted subject")
	}
}

func TestRecheckFailsOnTenantLookupError(t *testing.T) {
	var down bool
	h := testHost(t, func(c *Config) {
		c.ResolveTenant = func(context.Context, string) (string, error) {
			if down {
				return "", errors.New("tenant lookup down")
			}
			return "tenant-a", nil
		}
	})
	held := captureGrantCtx(t, h, "/embed/dashboard", grantFor(t, h))
	down = true
	if _, ok := handler.RecheckPrincipal(held); ok {
		t.Fatal("re-check passed while tenant lookup failed")
	}
}
