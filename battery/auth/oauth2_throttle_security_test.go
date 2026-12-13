package auth

// The OAuth callback redeems a code at the provider with the client
// secret, then mints a session and stores the provider's tokens. It is
// an unauthenticated route, and it had no per-IP floor: a flow start and
// a callback bought one client-authenticated exchange, so one caller
// could drive the provider's throttle onto the app's client and sign
// everyone out of OAuth.
//
// Property: the callback admits OAuth2Config.CallbackRateLimit attempts
// per client IP (30 a minute with a 5-minute block when unset) and
// answers the rest 429 before it reads the state or the provider.
// Surface: GET {basePath}/oauth/{provider}/callback.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

type countingProvider struct {
	*mockProvider
	exchanges atomic.Int32
}

func (p *countingProvider) ExchangeCode(ctx context.Context, code string) (*OAuth2Token, error) {
	p.exchanges.Add(1)
	return p.mockProvider.ExchangeCode(ctx, code)
}

// oauthThrottleRouter mounts the oauth2 plugin over prov with limit (nil:
// the default) and returns the provider and the router.
func oauthThrottleRouter(t *testing.T, limit *RateLimiterConfig) (*countingProvider, http.Handler) {
	t.Helper()
	prov := &countingProvider{mockProvider: &mockProvider{
		name:      "mock",
		tokenResp: &OAuth2Token{AccessToken: "tok"},
		userResp:  &OAuth2UserInfo{ID: "u-1", Email: "alice@example.com"},
	}}
	mgr := New(AuthConfig{
		JWTSecret:           "test-secret",
		SessionTTL:          24 * time.Hour,
		SessionCookie:       "session_id",
		UserStore:           newMemoryUserStore(),
		AllowInMemoryStores: true,
	})
	mgr.Use(NewOAuth2Plugin(OAuth2Config{
		Providers:         map[string]OAuth2Provider{"mock": prov},
		StateSecret:       "test-secret-key-state",
		CallbackRateLimit: limit,
	}))
	if err := mgr.Init(nil); err != nil {
		t.Fatalf("Init: %v", err)
	}
	return prov, mountOAuth2Routes(mgr)
}

// oauthFlowFrom starts a sign-in in one browser at clientIP and finishes
// it, the way a browser does; it answers the callback's status.
func oauthFlowFrom(t *testing.T, r http.Handler, clientIP string) int {
	t.Helper()
	start := httptest.NewRequest(http.MethodGet, "/auth/oauth/mock", nil)
	start.RemoteAddr = clientIP
	w := httptest.NewRecorder()
	r.ServeHTTP(w, start)
	loc, err := url.Parse(w.Header().Get("Location"))
	if err != nil || w.Code != http.StatusFound {
		t.Fatalf("flow start = %d (%v)", w.Code, err)
	}
	cb := httptest.NewRequest(http.MethodGet, "/auth/oauth/mock/callback?state="+url.QueryEscape(loc.Query().Get("state"))+"&code=abc", nil)
	cb.RemoteAddr = clientIP
	cb.Header.Set("Sec-Fetch-Site", "same-origin")
	for _, c := range w.Result().Cookies() {
		cb.AddCookie(c)
	}
	cw := httptest.NewRecorder()
	r.ServeHTTP(cw, cb)
	return cw.Code
}

const oauthThrottleIP = "192.0.2.10:4444"

func TestOAuthCallbackDefaultThrottle(t *testing.T) {
	t.Run("default floor", oauthCallbackDefaultFloor)
	t.Run("configured budget", oauthCallbackConfiguredBudget)
	t.Run("per IP", oauthCallbackFloorPerIP)
}

func oauthCallbackDefaultFloor(t *testing.T) {
	prov, r := oauthThrottleRouter(t, nil)
	signedIn, throttled := 0, 0
	for range 100 {
		switch oauthFlowFrom(t, r, oauthThrottleIP) {
		case http.StatusFound:
			signedIn++
		case http.StatusTooManyRequests:
			throttled++
		default:
			t.Fatal("a callback answered neither the sign-in nor 429")
		}
	}
	if signedIn != 30 || throttled != 70 || prov.exchanges.Load() != 30 {
		t.Errorf("100 flows from one IP: %d signed in, %d refused 429, %d provider exchanges; want 30, 70, 30", signedIn, throttled, prov.exchanges.Load())
	}
}

func oauthCallbackConfiguredBudget(t *testing.T) {
	prov, r := oauthThrottleRouter(t, &RateLimiterConfig{MaxAttempts: 2, Window: time.Minute, BlockDuration: time.Minute})
	for i := range 3 {
		got := oauthFlowFrom(t, r, oauthThrottleIP)
		if i < 2 {
			if got != http.StatusFound {
				t.Fatalf("flow %d under the configured budget = %d, want 302", i+1, got)
			}
			continue
		}
		if got != http.StatusTooManyRequests {
			t.Fatalf("flow %d over the configured budget = %d, want 429", i+1, got)
		}
	}
	if got := prov.exchanges.Load(); got != 2 {
		t.Errorf("provider exchanges = %d, want the configured 2", got)
	}
}

func oauthCallbackFloorPerIP(t *testing.T) {
	_, r := oauthThrottleRouter(t, &RateLimiterConfig{MaxAttempts: 1, Window: time.Minute, BlockDuration: time.Minute})
	if got := oauthFlowFrom(t, r, oauthThrottleIP); got != http.StatusFound {
		t.Fatalf("first flow = %d, want 302", got)
	}
	if got := oauthFlowFrom(t, r, oauthThrottleIP); got != http.StatusTooManyRequests {
		t.Fatalf("second flow from the same IP = %d, want 429", got)
	}
	if got := oauthFlowFrom(t, r, "198.51.100.7:9999"); got != http.StatusFound {
		t.Errorf("a flow from another IP = %d, want 302: the floor is per IP", got)
	}
}

// The callback limiter counts in memory, so the deploy-shape warning for
// replicas has to name it: it is listed with the other auth limiters.
func TestOAuthCallbackLimiterListed(t *testing.T) {
	mgr, _ := newOAuth2Manager(t, &mockProvider{name: "mock"})
	op, err := PluginAs[*OAuth2Plugin](mgr, "oauth2")
	if err != nil {
		t.Fatalf("oauth2 plugin: %v", err)
	}
	if !slices.Contains(mgr.rateLimiters(), op.callbackLimit) {
		t.Error("the OAuth callback limiter is not in the manager's rateLimiters(), so the replica warning skips it")
	}
}
