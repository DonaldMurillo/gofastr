package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/embed"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// ─── BFF posture & CORS/origin/bearer boundaries ────────────────────────────

func noContentHandler(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }

func newBFFGuardApp(t *testing.T, extra ...framework.AppOption) (*framework.App, *AuthManager) {
	t.Helper()
	mgr := New(AuthConfig{DevMode: true, JWTSecret: "test-secret", UserStore: newMemoryUserStore()})
	opts := append([]framework.AppOption{
		WithBFFPosture(mgr, BFFPostureConfig{AllowedOrigins: []string{"https://app.example.com"}}),
	}, extra...)
	return framework.NewApp(opts...), mgr
}

func newBFFCoreApp(t *testing.T) (*framework.App, *AuthManager) {
	t.Helper()
	app, mgr := newBFFGuardApp(t)
	mgr.Use(NewCorePlugin())
	if err := mgr.Init(nil); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = mgr.OnStop(context.Background()) })
	mgr.RegisterRoutes(app.Router())
	return app, mgr
}

func TestBFFPostureRejectsUntrustedOriginsAndJWTs(t *testing.T) {
	app, mgr := newBFFGuardApp(t)
	app.Router().Get("/api/check", http.HandlerFunc(noContentHandler))
	app.Router().Post("/api/check", http.HandlerFunc(noContentHandler))

	wantCode(t, serveReq(app.Router(), http.MethodGet, "/api/check", nil, withOrigin("https://evil.example")), http.StatusForbidden)
	allowed := serveReq(app.Router(), http.MethodGet, "/api/check", nil, withOrigin("https://app.example.com"))
	if allowed.Code != http.StatusNoContent || allowed.Header().Get("Access-Control-Allow-Credentials") != "true" {
		t.Fatalf("allowed Origin = %d headers=%v", allowed.Code, allowed.Header())
	}
	wantCode(t, serveReq(app.Router(), http.MethodGet, "/api/check", nil, withReqHeader("Authorization", "Bearer header.payload.signature")), http.StatusUnauthorized)
	wantCode(t, serveReq(app.Router(), http.MethodGet, "/api/check", nil, withReqHeader("Authorization", "Bearer\theader.payload.signature")), http.StatusUnauthorized)
	wantCode(t, serveReq(app.Router(), http.MethodGet, "/api/check", nil, withBearer("gfsk_automation-token")), http.StatusNoContent)
	wantCode(t, serveReq(app.Router(), http.MethodPost, "/api/check", nil, withOrigin("https://app.example.com")), http.StatusForbidden)
	if !mgr.Config().CookieOnly || !mgr.Config().SessionSecure || mgr.Config().SessionCookie != "__Host-session" {
		t.Fatalf("BFF auth posture not applied: %+v", mgr.Config())
	}
}

func TestBFFPostureOnlyConsumesCORSPreflight(t *testing.T) {
	app, _ := newBFFGuardApp(t)
	app.Router().Handle(http.MethodOptions, "/api/check", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(299)
	}))
	wantCode(t, serveReq(app.Router(), http.MethodOptions, "/api/check", nil), 299)
	wantCode(t, serveReq(app.Router(), http.MethodOptions, "/api/check", nil,
		withOrigin("https://app.example.com"), withReqHeader("Access-Control-Request-Method", http.MethodPost)), http.StatusNoContent)
}

func TestBFFPostureSuppressesLoginJWT(t *testing.T) {
	_, mgr := newBFFCoreApp(t)
	seedUser(t, mgr.UserStore(), "alice@test.com", "hunter22")
	rec := serveJSON(mountRoutes(mgr), http.MethodPost, "/auth/login", map[string]string{"email": "alice@test.com", "password": "hunter22"})
	wantCode(t, rec, http.StatusOK)
	if strings.Contains(rec.Body.String(), `"token"`) {
		t.Fatalf("cookie-only login leaked a JWT: %s", rec.Body.String())
	}
}

func TestBFFPostureRequiresExactOrigin(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("wildcard AllowedOrigin should panic")
		}
	}()
	_ = WithBFFPosture(New(AuthConfig{DevMode: true, UserStore: newMemoryUserStore()}), BFFPostureConfig{AllowedOrigins: []string{"*"}})
}

func TestBFFPostureFollowsAppAPIPrefixRegardlessOfOptionOrder(t *testing.T) {
	cfg := BFFPostureConfig{AllowedOrigins: []string{"https://app.example.com"}}
	cases := []struct {
		name string
		opts func(*AuthManager) []framework.AppOption
	}{
		{"prefix before posture", func(m *AuthManager) []framework.AppOption {
			return []framework.AppOption{framework.WithAPIPrefix("/api/v1"), WithBFFPosture(m, cfg)}
		}},
		{"posture before prefix", func(m *AuthManager) []framework.AppOption {
			return []framework.AppOption{WithBFFPosture(m, cfg), framework.WithAPIPrefix("/api/v1")}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := framework.NewApp(tc.opts(New(AuthConfig{DevMode: true, UserStore: newMemoryUserStore()}))...)
			app.Router().Get("/api/v1/check", http.HandlerFunc(noContentHandler))
			wantCode(t, serveReq(app.Router(), http.MethodGet, "/api/v1/check", nil, withOrigin("https://evil.example")), http.StatusForbidden)
		})
	}
}

func TestBFFPostureSignOutFormPassesLogoutOriginGuard(t *testing.T) {
	app, _ := newBFFCoreApp(t)
	app.Router().Get("/account", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(ui.SignOut(ui.SignOutConfig{Ctx: r.Context(), Next: "/"})))
	}))
	pageRec := serveReq(app.Router(), http.MethodGet, "/account", nil)
	csrfCookie := mustCookie(t, pageRec, "__Host-"+CSRFCookieName)
	if !strings.Contains(pageRec.Body.String(), `data-cui-comp="ui-sign-out"`) {
		t.Fatalf("account page omitted SignOut: %s", pageRec.Body.String())
	}
	wantCode(t, serveForm(app.Router(), "/auth/logout", url.Values{"next": {"/"}}, withCookie(csrfCookie)), http.StatusSeeOther)
}

func TestBFFPostureLogoutExemptionStaysSameOriginAndExact(t *testing.T) {
	app, _ := newBFFCoreApp(t)
	app.Router().Post("/auth/logout-all", http.HandlerFunc(noContentHandler))
	wantCode(t, serveForm(app.Router(), "/auth/logout", url.Values{"next": {"/"}},
		withReqHeader("Sec-Fetch-Site", "cross-site"), withOrigin("https://evil.example")), http.StatusForbidden)
	wantCode(t, serveReq(app.Router(), http.MethodPost, "/auth/logout-all", nil), http.StatusForbidden)
}

func TestBFFPreflightWorksWithoutOPTIONSRoute(t *testing.T) {
	app, _ := newBFFGuardApp(t)
	app.Router().Get("/api/posts", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	rec := serveReq(app.Router(), http.MethodOptions, "/api/posts", nil,
		withOrigin("https://app.example.com"), withReqHeader("Access-Control-Request-Method", "POST"))
	wantCode(t, rec, http.StatusNoContent)
	if rec.Header().Get("Access-Control-Allow-Origin") != "https://app.example.com" {
		t.Fatalf("preflight missing CORS headers: %v", rec.Header())
	}
}

func TestBFFNoAPIPrefixGuardsWholeApp(t *testing.T) {
	app, _ := newBFFGuardApp(t)
	app.Router().Get("/posts", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	wantCode(t, serveReq(app.Router(), http.MethodGet, "/posts", nil, withOrigin("https://evil.example")), http.StatusForbidden)
	wantCode(t, serveReq(app.Router(), http.MethodGet, "/posts", nil, withBearer("header.payload.signature")), http.StatusUnauthorized)
	wantCode(t, serveReq(app.Router(), http.MethodGet, "/posts", nil), http.StatusOK)
}

func TestLogoutRejectsSameSiteSiblingOrigin(t *testing.T) {
	app, _ := newBFFCoreApp(t)
	wantCode(t, serveForm(app.Router(), "https://app.example.com/auth/logout", url.Values{"next": {"/"}},
		withReqHeader("Sec-Fetch-Site", "same-site"), withOrigin("https://evil.example.com")), http.StatusForbidden)
	if rec := serveForm(app.Router(), "https://app.example.com/auth/logout", url.Values{"next": {"/"}},
		withReqHeader("Sec-Fetch-Site", "same-origin"), withOrigin("https://app.example.com")); rec.Code == http.StatusForbidden {
		t.Fatalf("same-origin logout unexpectedly rejected: %d", rec.Code)
	}
}

//gofastr:test-reads /framework/docs/content/auth.md
func TestBFFDefaultPrefixDocs(t *testing.T) {
	source, err := os.ReadFile("../../framework/docs/content/auth.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, found := strings.Cut(string(source), "`AllowedOrigins` requires exact")
	section, _, _ = strings.Cut(section, "`framework/ui.SignOut`")
	if !found || strings.Contains(section, "(default `/api`)") || !strings.Contains(section, "whole app") || !strings.Contains(section, "own origin") {
		t.Fatalf("BFF guide must describe the bare mount's origin guard: %s", section)
	}
}

func TestBFFAcceptsConfiguredTokenBrand(t *testing.T) {
	for _, brand := range []string{"", "acme_"} {
		cfg := BFFPostureConfig{AllowedOrigins: []string{"https://app.example.com"}}
		if err := json.Unmarshal([]byte(`{"TokenPrefix":"`+brand+`"}`), &cfg); err != nil {
			t.Fatal(err)
		}
		app := framework.NewApp(WithBFFPosture(New(AuthConfig{DevMode: true, UserStore: newMemoryUserStore()}), cfg))
		app.Router().Get("/api/check", http.HandlerFunc(noContentHandler))
		wantPrefix := brand
		if wantPrefix == "" {
			wantPrefix = TokenPrefix
		}
		for _, cred := range []string{"gfsk_example", "acme_example", "jwt.example.signature"} {
			want := http.StatusUnauthorized
			if cred == wantPrefix+"example" {
				want = http.StatusNoContent
			}
			wantCode(t, serveReq(app.Router(), http.MethodGet, "/api/check", nil, withBearer(cred)), want)
		}
	}
}

func TestBFFRejectsInvalidTokenBrand(t *testing.T) {
	cfg := BFFPostureConfig{AllowedOrigins: []string{"https://app.example.com"}}
	if err := json.Unmarshal([]byte(`{"TokenPrefix":"/"}`), &cfg); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if recover() == nil {
			t.Error("invalid token prefix was accepted")
		}
	}()
	WithBFFPosture(New(AuthConfig{DevMode: true, UserStore: newMemoryUserStore()}), cfg)
}

func assertAllowedOriginHeaders(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Header().Get("Access-Control-Allow-Origin") != "https://app.example.com" {
		t.Errorf("allowed Origin not echoed: ACAO=%q", rec.Header().Get("Access-Control-Allow-Origin"))
	}
	if rec.Header().Get("Access-Control-Allow-Credentials") != "true" {
		t.Errorf("allowed Origin missing Allow-Credentials:true")
	}
	if !strings.Contains(rec.Header().Get("Vary"), "Origin") {
		t.Errorf("allowed Origin missing Vary: Origin")
	}
}

func TestBFFOriginEchoAllowlistOnly(t *testing.T) {
	app, _ := newBFFGuardApp(t)
	app.Router().Get("/api/check", http.HandlerFunc(noContentHandler))
	for _, tc := range []struct {
		name, origin string
		want         int
	}{
		{"allow-listed origin", "https://app.example.com", http.StatusNoContent},
		{"foreign origin", "https://evil.example", http.StatusForbidden},
		{"serialized null origin", "null", http.StatusForbidden},
		{"trailing-slash variant", "https://app.example.com/", http.StatusForbidden},
		{"uppercase-host variant", "https://APP.example.com", http.StatusForbidden},
		{"subdomain lookalike", "https://app.example.com.evil.example", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveReq(app.Router(), http.MethodGet, "/api/check", nil, withOrigin(tc.origin))
			wantCode(t, rec, tc.want)
			if echo := rec.Header().Get("Access-Control-Allow-Origin"); echo != "" && echo != "https://app.example.com" {
				t.Errorf("SECURITY: [bff-origin-echo] Origin %q reflected as %q", tc.origin, echo)
			}
			if tc.want == http.StatusNoContent {
				assertAllowedOriginHeaders(t, rec)
			}
		})
	}
}

func TestBFFBearerRejectedEverySpelling(t *testing.T) {
	app, _ := newBFFGuardApp(t)
	app.Router().Get("/api/check", http.HandlerFunc(noContentHandler))
	for _, tc := range []struct {
		name, auth string
		want       int
	}{
		{"lowercase bearer", "bearer header.payload.signature", http.StatusUnauthorized},
		{"uppercase BEARER", "BEARER header.payload.signature", http.StatusUnauthorized},
		{"double space", "Bearer  header.payload.signature", http.StatusUnauthorized},
		{"tab separator", "Bearer\theader.payload.signature", http.StatusUnauthorized},
		{"gfsk api token", "Bearer gfsk_automation-token", http.StatusNoContent},
		{"basic scheme", "Basic dXNlcjpwYXNz", http.StatusNoContent},
		{"three tokens", "Bearer header.payload.signature extra", http.StatusNoContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantCode(t, serveReq(app.Router(), http.MethodGet, "/api/check", nil, withReqHeader("Authorization", tc.auth)), tc.want)
		})
	}
}

func TestBFFGuardPrefixIsSegmentScoped(t *testing.T) {
	app, _ := newBFFGuardApp(t, framework.WithAPIPrefix("/api"))
	for _, p := range []string{"/api", "/api/", "/api/x", "/apifoo"} {
		app.Router().Get(p, http.HandlerFunc(noContentHandler))
	}
	for _, p := range []string{"/api", "/api/", "/api/x"} {
		wantCode(t, serveReq(app.Router(), http.MethodGet, p, nil, withOrigin("https://evil.example")), http.StatusForbidden)
	}
	wantCode(t, serveReq(app.Router(), http.MethodGet, "/apifoo", nil, withOrigin("https://evil.example")), http.StatusNoContent)
}

// ─── embed grant escalation & scope gates ───────────────────────────────────

func grantCtx(t *testing.T) context.Context {
	t.Helper()
	return embed.WithGrant(context.Background(), embed.Grant{
		Surface: "reports", Subject: "alice", Scopes: []string{"reports:read"}, Origin: "https://acme.com",
	})
}

func TestEmbedGrantCannotMintAPITokens(t *testing.T) {
	p := &TokensPlugin{}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/auth/tokens", strings.NewReader(`{"scopes":["*:*"]}`))
	req = req.WithContext(handler.SetUser(grantCtx(t), &BasicUser{ID: "alice", Email: "alice@example.com"}))
	if _, ok := p.requireSessionUserID(rec, req); ok {
		t.Fatal("embed grant was accepted for token management")
	}
	wantCode(t, rec, http.StatusUnauthorized)
}

func TestEmbedGrantCannotPassMCPGates(t *testing.T) {
	admin := &BasicUser{ID: "alice", Email: "alice@example.com", Roles: []string{"admin"}}
	ctx := handler.SetUser(grantCtx(t), admin)
	if err := MCPUser()(ctx); err == nil {
		t.Error("MCPUser admitted an embed grant")
	}
	if err := MCPRole("admin")(ctx); err == nil {
		t.Error("MCPRole admitted an embed grant")
	}
	plain := handler.SetUser(context.Background(), admin)
	if err := MCPUser()(plain); err != nil {
		t.Errorf("MCPUser refused ordinary session: %v", err)
	}
	if err := MCPRole("admin")(plain); err != nil {
		t.Errorf("MCPRole refused ordinary session: %v", err)
	}
}

func TestSessionMiddlewareKeepsTheGrantSubject(t *testing.T) {
	r := newAuthRig(t)
	var seen any
	h := SessionMiddleware(r.mgr)(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		seen, _ = handler.GetUser(req.Context())
	}))
	serveReq(h, http.MethodGet, "/reports", nil, withCtx(func(context.Context) context.Context {
		return handler.SetUser(grantCtx(t), &BasicUser{ID: "alice", Email: "alice@example.com"})
	}))
	if u, ok := seen.(*BasicUser); !ok || u.ID != "alice" {
		t.Fatalf("handler saw %#v, want grant subject alice", seen)
	}
}

func TestRequireAuthAcceptsAVerifiedGrant(t *testing.T) {
	jwtAuth := NewJWTAuth("embed-order-test", time.Hour)
	var reached bool
	h := RequireAuth(jwtAuth)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	rec := serveReq(h, http.MethodGet, "/reports", nil, withCtx(func(context.Context) context.Context {
		return handler.SetUser(grantCtx(t), &BasicUser{ID: "alice", Email: "alice@example.com"})
	}))
	if !reached {
		t.Fatalf("RequireAuth refused verified embed grant: status %d", rec.Code)
	}
	reached = false
	plain := serveReq(h, http.MethodGet, "/reports", nil)
	if reached || plain.Code != http.StatusUnauthorized {
		t.Errorf("uncredentialed request admitted: reached=%v status=%d", reached, plain.Code)
	}
}

func TestRequireRoleRefusesAnEmbedGrant(t *testing.T) {
	admin := &BasicUser{ID: "alice", Email: "alice@example.com", Roles: []string{"admin"}}
	var reached bool
	h := RequireRole("admin")(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	rec := serveReq(h, http.MethodGet, "/admin/users", nil, withCtx(func(context.Context) context.Context {
		return handler.SetUser(grantCtx(t), admin)
	}))
	if reached || rec.Code != http.StatusForbidden {
		t.Fatalf("embed grant reached RequireRole(admin): reached=%v status=%d", reached, rec.Code)
	}
	reached = false
	serveReq(h, http.MethodGet, "/admin/users", nil, withCtx(func(context.Context) context.Context {
		return handler.SetUser(context.Background(), admin)
	}))
	if !reached {
		t.Error("ordinary admin session was refused")
	}
}

func TestRequireAuthRefusesASubjectlessGrant(t *testing.T) {
	var reached bool
	h := RequireAuth(NewJWTAuth("subjectless-test", time.Hour))(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	serveReq(h, http.MethodGet, "/reports", nil, withCtx(func(context.Context) context.Context {
		return handler.SetUser(grantCtx(t), nil)
	}))
	if reached {
		t.Fatal("RequireAuth passed subjectless embed grant")
	}
}

func assertGrantScopeWriteRefused(t *testing.T, wrap func(http.Handler) http.Handler, grant embed.Grant) {
	t.Helper()
	reached := false
	h := wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	rec := serveReq(h, http.MethodDelete, "/api/orders/42", nil, withCtx(func(ctx context.Context) context.Context {
		return embed.WithGrant(ctx, grant)
	}))
	if reached || rec.Code != http.StatusForbidden {
		t.Fatalf("read-only grant write: reached=%v status=%d, want false/403", reached, rec.Code)
	}
}

func TestGrantScopesGateLikeTokenScopes(t *testing.T) {
	readOnly := embed.Grant{Surface: "reports", Subject: "u-7", Scopes: []string{"orders:read"}}
	t.Run("HasScope reports the grant's own scopes", func(t *testing.T) {
		ctx := embed.WithGrant(t.Context(), readOnly)
		if !HasScope(ctx, "orders:read") || HasScope(ctx, "orders:write") || HasScope(ctx, "admin:all") {
			t.Fatal("HasScope did not match grant scopes")
		}
	})
	t.Run("a grant with no scopes holds none", func(t *testing.T) {
		if HasScope(embed.WithGrant(t.Context(), embed.Grant{Surface: "pricing"}), "orders:read") {
			t.Fatal("scopeless grant was treated as unrestricted")
		}
	})
	t.Run("RequireScope refuses a grant lacking the scope", func(t *testing.T) {
		assertGrantScopeWriteRefused(t, RequireScope("orders:write"), readOnly)
	})
	t.Run("RequireAPIScopes refuses a write from a read-only grant", func(t *testing.T) {
		assertGrantScopeWriteRefused(t, RequireAPIScopes("/api"), readOnly)
	})
	t.Run("a read stays allowed", func(t *testing.T) {
		reached := false
		h := RequireAPIScopes("/api")(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
		serveReq(h, http.MethodGet, "/api/orders", nil, withCtx(func(ctx context.Context) context.Context {
			return embed.WithGrant(ctx, readOnly)
		}))
		if !reached {
			t.Fatal("grant scoped orders:read was refused a read")
		}
	})
}

func TestSessionsRemainUnscoped(t *testing.T) {
	if !HasScope(t.Context(), "anything:at-all") {
		t.Fatal("request with neither token nor grant was treated as scoped")
	}
}
