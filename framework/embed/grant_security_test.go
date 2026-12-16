package embed

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
)

// Property: a refreshed grant is a NEW token for the SAME claims — the
// absolute deadline never moves (that is what stops refresh being an
// immortal credential) and the scopes it carries are the surface's CURRENT
// set, so narrowing Surface.Scopes takes effect on the next refresh, not at
// grant expiry. The deadline half is the load-bearing clamp that
// TestMintGrantClampsExpiryToDeadline pins at mint time; this pins it across
// the refresh loop and through the scope intersection VerifyGrant performs.
func TestRefreshKeepsDeadlineAndScopes(t *testing.T) {
	ctx := context.Background()
	wide := testHost(t) // scopes: read, comment
	narrow := testHost(t, func(c *Config) {
		c.Surfaces[0].Scopes = []string{"read"}
	})

	tok, err := wide.MintNonce(ctx, "dashboard", "u-1", "https://acme.com", nil)
	if err != nil {
		t.Fatalf("MintNonce: %v", err)
	}
	res, err := wide.Exchange(ctx, tok, "https://acme.com")
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	orig, err := narrow.VerifyGrant(ctx, res.Grant)
	if err != nil {
		t.Fatalf("VerifyGrant on narrow host: %v", err)
	}

	next, err := narrow.Refresh(ctx, res.Grant)
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	rolled, err := narrow.VerifyGrant(ctx, next.Token)
	if err != nil {
		t.Fatalf("VerifyGrant(refreshed): %v", err)
	}
	if !rolled.Deadline.Equal(orig.Deadline) {
		t.Errorf("refresh moved the absolute deadline: %v -> %v (refresh must never extend it)", orig.Deadline, rolled.Deadline)
	}
	if !rolled.HasScope("read") {
		t.Error("refreshed grant lost the still-declared scope")
	}
	if rolled.HasScope("comment") {
		t.Error("refreshed grant kept a scope the surface no longer declares")
	}
}

// Property: on long-lived grant-authenticated requests, handler.RecheckPrincipal
// re-verifies the grant against current config (OriginSource revocation and
// outages fail closed) whether or not subject/tenant resolvers are configured.
func TestRecheckFailsWhenOriginRevoked(t *testing.T) {
	for _, tc := range []struct {
		name      string
		subject   string
		resolvers bool
	}{
		{"with_resolvers", "u-7", true},
		{"without_resolvers", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const customer = "https://shop.acme.example"
			src := &liveSource{origins: map[string]bool{customer: true}}
			h := recheckOriginHost(t, src, tc.resolvers)
			held := connectGrantStream(t, h, tc.subject, customer)

			if _, ok := handler.RecheckPrincipal(held); !ok {
				t.Fatal("RecheckPrincipal failed while origin is still allowed")
			}
			src.err = errors.New("origin store down")
			if _, ok := handler.RecheckPrincipal(held); ok {
				t.Fatal("SECURITY: [embed] RecheckPrincipal passed while OriginSource errored")
			}
			src.err = nil
			delete(src.origins, customer)
			if _, ok := handler.RecheckPrincipal(held); ok {
				t.Fatal("SECURITY: [embed] RecheckPrincipal passed after customer origin was revoked from OriginSource")
			}
		})
	}
}

func recheckOriginHost(t *testing.T, src OriginSource, resolvers bool) *Host {
	t.Helper()
	cfg := Config{
		Surfaces: []Surface{{
			Name:    "reports",
			Screen:  testScreen{"/reports"},
			Origins: []string{"https://static.example"},
			Scopes:  []string{"read", "write"},
		}},
		BurnStore:    NewMemoryBurnStore(),
		OriginSource: src,
	}
	if resolvers {
		cfg.Resolve = func(_ context.Context, s string) (any, error) { return s, nil }
		cfg.ResolveTenant = func(context.Context, string) (string, error) { return "t-1", nil }
	}
	h, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	h.SetKeys(testNonceKey, testGrantKey)
	return h
}

func connectGrantStream(t *testing.T, h *Host, subject, origin string) context.Context {
	t.Helper()
	nonce, err := h.MintNonce(context.Background(), "reports", subject, origin, nil)
	if err != nil {
		t.Fatalf("MintNonce: %v", err)
	}
	res, err := h.Exchange(context.Background(), nonce, origin)
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	var held context.Context
	req := httptest.NewRequest(http.MethodGet, "/__gofastr/sse", nil)
	req.Header.Set(GrantHeader, res.Grant)
	rec := httptest.NewRecorder()
	h.Middleware()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		held = r.Context()
	})).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || held == nil {
		t.Fatalf("connect: status=%d held=%v", rec.Code, held != nil)
	}
	return held
}

// Property: every grant-bearing request through Host.Middleware must carry
// either no Origin header or a single same-host Origin matching r.Host; foreign,
// opaque null, or duplicate Origin headers answer 403 before the handler runs.
func TestGrantMiddlewareRefusesForeignOrigin(t *testing.T) {
	h := middlewareHost(t)
	grant := grantFor(t, h)

	send := func(origins ...string) (int, bool) {
		p := &probe{}
		req := httptest.NewRequest(http.MethodPost, "/api/posts", nil)
		req.Header.Set(GrantHeader, grant)
		for _, o := range origins {
			req.Header.Add("Origin", o)
		}
		rec := httptest.NewRecorder()
		h.Middleware()(p.handler()).ServeHTTP(rec, req)
		return rec.Code, p.reached
	}

	if code, reached := send(); code != http.StatusOK || !reached {
		t.Fatalf("absent Origin: status=%d reached=%v, want 200", code, reached)
	}
	if code, reached := send("http://example.com"); code != http.StatusOK || !reached {
		t.Fatalf("same-host Origin: status=%d reached=%v, want 200", code, reached)
	}
	for name, origins := range map[string][]string{
		"foreign":   {"https://evil.example"},
		"null":      {"null"},
		"duplicate": {"http://example.com", "https://evil.example"},
		"framing":   {"https://shop.acme.com"},
	} {
		if code, reached := send(origins...); code != http.StatusForbidden || reached {
			t.Errorf("SECURITY: [embed] %s Origin=%v: status=%d reached=%v, want 403 and no handler", name, origins, code, reached)
		}
	}
}

// Property: any request carrying a non-empty GrantHeader line must never bypass
// Host.Middleware or Host.RequireScope via a leading empty header line, and
// multiple GrantHeader lines are refused rather than silently picking index 0.
func TestGrantHeaderSmugglingRefused(t *testing.T) {
	h := middlewareHost(t)
	grant := grantFor(t, h)

	p := &probe{}
	req := httptest.NewRequest(http.MethodPost, "/api/posts", nil)
	req.AddCookie(&http.Cookie{Name: "session", Value: "victim"})
	rec := httptest.NewRecorder()
	h.Middleware()(h.RequireScope("admin")(p.handler())).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !p.reached || !p.sawCookie {
		t.Fatalf("ordinary request: status=%d reached=%v cookie=%v", rec.Code, p.reached, p.sawCookie)
	}

	for name, vals := range map[string][]string{
		"empty_then_forged": {"", "forged-grant"},
		"empty_then_valid":  {"", grant},
		"valid_then_forged": {grant, "forged-grant"},
		"two_valid":         {grant, grant},
	} {
		p := &probe{}
		req := httptest.NewRequest(http.MethodPost, "/api/posts", nil)
		req.AddCookie(&http.Cookie{Name: "session", Value: "victim"})
		for _, v := range vals {
			req.Header.Add(GrantHeader, v)
		}
		rec := httptest.NewRecorder()
		h.Middleware()(p.handler()).ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized || p.reached {
			t.Errorf("SECURITY: [embed] Middleware %s: status=%d reached=%v sawCookie=%v, want 401 and no handler", name, rec.Code, p.reached, p.sawCookie)
		}
	}

	p = &probe{}
	req = httptest.NewRequest(http.MethodPost, "/api/posts", nil)
	req.Header.Add(GrantHeader, "")
	req.Header.Add(GrantHeader, grant)
	rec = httptest.NewRecorder()
	h.RequireScope("admin")(p.handler()).ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || p.reached {
		t.Errorf("SECURITY: [embed] RequireScope leading-empty: status=%d reached=%v, want 403 and no handler", rec.Code, p.reached)
	}
}
