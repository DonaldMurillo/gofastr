package framework

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/framework/ratelimit"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

// AppConfig.TrustedProxies reaches a mounted uihost that sets no
// uihost.WithTrustedProxies: the agent card and the page Link header take
// https from the X-Forwarded-Proto a listed proxy sends, and http when any
// other peer sends it.
func TestAppProxiesReachUIHost(t *testing.T) {
	on := true
	site := uiapp.NewApp("proxied")
	site.RegisterScreen(uiapp.NewScreen("/", &isAgenticScreen{}).WithTitle("Home"), nil)
	host := uihost.New(site, uihost.WithAgentReady(uihost.AgentReadyConfig{
		Title: "Proxied", AgentCard: &uihost.AgentCardConfig{Name: "Proxied", MCPEndpoint: "/mcp"}, LinkHeaders: &on,
	}))
	app := NewUIHostApp(host,
		WithConfig(AppConfig{Name: "proxied", TrustedProxies: []string{"10.0.0.0/8"}}),
		WithSecret("proxied-test-secret-with-32-bytes!!"))
	started, cleanup := startApp(t, app)
	defer cleanup()
	for _, c := range []struct{ remote, want string }{
		{"10.1.2.3:4444", "https://app.example.com"},
		{"203.0.113.9:4444", "http://app.example.com"},
	} {
		get := func(path string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Host = "app.example.com"
			req.Header.Set("X-Forwarded-Proto", "https")
			req.RemoteAddr = c.remote
			rec := httptest.NewRecorder()
			started.router.ServeHTTP(rec, req)
			return rec
		}
		if card := get("/.well-known/agent-card.json").Body.String(); !strings.Contains(card, `"`+c.want+`/mcp"`) {
			t.Errorf("peer %s: card service URL wants origin %s, card:\n%s", c.remote, c.want, card)
		}
		if link := get("/").Header().Get("Link"); !strings.Contains(link, "<"+c.want+"/.well-known/agent-card.json>") {
			t.Errorf("peer %s: Link wants origin %s, Link: %q", c.remote, c.want, link)
		}
		wantHSTS := strings.HasPrefix(c.want, "https://")
		if gotHSTS := get("/").Header().Get("Strict-Transport-Security") != ""; gotHSTS != wantHSTS {
			t.Errorf("peer %s: HSTS present=%v, want %v", c.remote, gotHSTS, wantHSTS)
		}
	}
}

// Every setting that lists trusted proxies refuses an entry that is no IP
// or CIDR when it is built, so a typo cannot leave one surface trusting
// nothing while another falls back to the App's list (or, for the limiter,
// trusting every peer's X-Forwarded-For).
func TestTrustedProxiesTypoPanicsAtConstruction(t *testing.T) {
	typo := []string{"10.0.0.0/8", "proxy.internal"}
	keyByPath := func(r *http.Request) string { return r.URL.Path }
	for _, tc := range []struct {
		name, setting string
		build         func()
	}{
		{"AppConfig", "framework: AppConfig.TrustedProxies", func() { NewApp(WithConfig(AppConfig{TrustedProxies: typo})) }},
		{"uihost", "uihost: WithTrustedProxies", func() { uihost.New(uiapp.NewApp("p"), uihost.WithTrustedProxies(typo...)) }},
		{"island", "island: WithTrustedProxies", func() { island.NewManager(island.WithTrustedProxies(typo...)) }},
		{"SecurityHeaders", "middleware: SecurityHeadersConfig.TrustedProxies", func() {
			middleware.SecurityHeaders(middleware.SecurityHeadersConfig{TrustedProxies: typo})
		}},
		{"CSRF", "middleware: CSRFConfig.TrustedProxies", func() { middleware.CSRF(middleware.CSRFConfig{TrustedProxies: typo}) }},
		{"RateLimit", "middleware: RateLimitConfig.TrustedProxies", func() {
			middleware.RateLimit(middleware.RateLimitConfig{TrustProxyHeaders: true, TrustedProxies: typo})
		}},
		{"RateLimit without proxy headers", "middleware: RateLimitConfig.TrustedProxies", func() {
			middleware.RateLimit(middleware.RateLimitConfig{TrustedProxies: typo})
		}},
		{"RateLimit with its own KeyFunc", "middleware: RateLimitConfig.TrustedProxies", func() {
			middleware.RateLimit(middleware.RateLimitConfig{TrustProxyHeaders: true, KeyFunc: keyByPath, TrustedProxies: typo})
		}},
		{"ratelimit.Config", "ratelimit: Config.TrustedProxies", func() {
			ratelimit.NewLimiter(ratelimit.Config{TrustForwardedFor: true, TrustedProxies: typo})
		}},
		{"ratelimit.Config without forwarded-for", "ratelimit: Config.TrustedProxies", func() {
			ratelimit.NewLimiter(ratelimit.Config{TrustedProxies: typo})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				msg := fmt.Sprint(recover())
				if !strings.Contains(msg, tc.setting) || !strings.Contains(msg, "proxy.internal") {
					t.Fatalf("panic = %q, want one naming %s and the entry", msg, tc.setting)
				}
			}()
			tc.build()
		})
	}
}
