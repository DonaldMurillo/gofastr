package framework

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/framework/access"
	fembed "github.com/DonaldMurillo/gofastr/framework/embed"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

type liveAdminUser struct {
	id    string
	roles []string
}

func (u liveAdminUser) GetID() string      { return u.id }
func (u liveAdminUser) GetRoles() []string { return u.roles }

type liveTestPlugin struct{ name string }

func (p liveTestPlugin) Name() string    { return p.name }
func (p liveTestPlugin) Init(*App) error { return nil }

type liveTestBattery struct{ name string }

func (b liveTestBattery) Name() string    { return b.name }
func (b liveTestBattery) Init(*App) error { return nil }

type liveAuditLogRecord struct {
	level slog.Level
	msg   string
	attrs map[string]any
}

type liveAuditLogRecorder struct {
	mu      sync.Mutex
	records []liveAuditLogRecord
}

func (r *liveAuditLogRecorder) Enabled(context.Context, slog.Level) bool { return true }
func (r *liveAuditLogRecorder) WithAttrs([]slog.Attr) slog.Handler       { return r }
func (r *liveAuditLogRecorder) WithGroup(string) slog.Handler            { return r }
func (r *liveAuditLogRecorder) Handle(_ context.Context, rec slog.Record) error {
	attrs := map[string]any{}
	rec.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.Any()
		return true
	})
	r.mu.Lock()
	r.records = append(r.records, liveAuditLogRecord{level: rec.Level, msg: rec.Message, attrs: attrs})
	r.mu.Unlock()
	return nil
}

func (r *liveAuditLogRecorder) snapshot() []liveAuditLogRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.records)
}

func mustInitLiveApp(t *testing.T, opts ...AppOption) *App {
	t.Helper()
	app := NewApp(opts...)
	if err := app.InitPlugins(); err != nil {
		t.Fatalf("InitPlugins: %v", err)
	}
	return app
}

func doLiveIntrospectHTTP(app *App, method, path string, ctx context.Context) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	if ctx != nil {
		req = req.WithContext(ctx)
	}
	rec := httptest.NewRecorder()
	app.router.ServeHTTP(rec, req)
	return rec
}

func TestLiveAdminIntrospectionOffByDefault(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "")
	t.Setenv("GOFASTR_ENV", "production")

	app := mustInitLiveApp(t, WithMCP())
	if app.MCP.HasTool(LiveAdminIntrospectionToolName) {
		t.Fatalf("SECURITY: %s registered without WithLiveAdminIntrospection", LiveAdminIntrospectionToolName)
	}
	admin := handler.SetUser(context.Background(), liveAdminUser{id: "admin-1", roles: []string{"admin"}})
	if status, reason := app.authorizeLiveAdmin(admin); status != http.StatusNotFound || reason != "disabled" {
		t.Fatalf("authorizeLiveAdmin without opt-in = (%d, %q), want (404, disabled)", status, reason)
	}
	for _, path := range []string{DefaultLiveAdminIntrospectionPath, DefaultLiveAdminIntrospectionPath + "/readiness"} {
		if rec := doLiveIntrospectHTTP(app, http.MethodGet, path, admin); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s without opt-in = %d, want 404", path, rec.Code)
		}
	}
}

func TestLiveAdminIntrospectionDevSettingsNeverOptLiveServerIn(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_DEV_MCP", "1")
	t.Setenv("GOFASTR_DEV_MCP_EXPOSE", "1")

	admin := handler.SetUser(context.Background(), liveAdminUser{id: "admin-1", roles: []string{"admin"}})
	for _, env := range []string{"production", "prod", "live", "staging"} {
		t.Run(env, func(t *testing.T) {
			assertDevSettingsIgnoredInLiveEnv(t, env, admin)
		})
	}
	t.Run("development-does-not-imply-live-admin", func(t *testing.T) {
		t.Setenv("GOFASTR_ENV", "development")
		app := mustInitLiveApp(t)
		if app.MCP.HasTool(LiveAdminIntrospectionToolName) {
			t.Fatalf("dev mode must not imply %s", LiveAdminIntrospectionToolName)
		}
		if rec := doLiveIntrospectHTTP(app, http.MethodGet, DefaultLiveAdminIntrospectionPath, admin); rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s in dev without opt-in = %d, want 404", DefaultLiveAdminIntrospectionPath, rec.Code)
		}
	})
}

func assertDevSettingsIgnoredInLiveEnv(t *testing.T, env string, admin context.Context) {
	t.Helper()
	t.Setenv("GOFASTR_ENV", env)
	app := mustInitLiveApp(t, WithConfig(AppConfig{Name: "live-app", DebugEndpoints: true}))
	if app.liveAdminIntrospection != nil {
		t.Fatalf("SECURITY: dev env vars opted live server (%s) into live admin introspection", env)
	}
	if app.MCP.HasTool(LiveAdminIntrospectionToolName) {
		t.Fatalf("SECURITY: %s registered in %s via dev settings", LiveAdminIntrospectionToolName, env)
	}
	if got := len(app.MCP.ListTools()); got != 0 {
		t.Fatalf("SECURITY: live server (%s) registered %d MCP tools via dev settings", env, got)
	}
	if rec := doLiveIntrospectHTTP(app, http.MethodGet, DefaultLiveAdminIntrospectionPath, admin); rec.Code != http.StatusNotFound {
		t.Fatalf("GET %s in %s without opt-in = %d, want 404", DefaultLiveAdminIntrospectionPath, env, rec.Code)
	}
}

type liveUnauthorizedCase struct {
	name       string
	ctx        context.Context
	wantStatus int
	wantReason string
}

func TestLiveAdminIntrospectionUnauthorizedFailClosed(t *testing.T) {
	t.Setenv("GOFASTR_ENV", "production")

	var mu sync.Mutex
	var events []LiveAdminIntrospectionAuditEvent
	record := func(_ context.Context, ev LiveAdminIntrospectionAuditEvent) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	}

	app := mustInitLiveApp(t,
		WithMCP(),
		WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{Audit: record}),
	)

	bg := context.Background()
	admin := handler.SetUser(bg, liveAdminUser{id: "admin-1", roles: []string{"admin"}})
	cases := []liveUnauthorizedCase{
		{"anonymous", bg, http.StatusUnauthorized, "unauthenticated"},
		{"no roles", handler.SetUser(bg, liveAdminUser{id: "u-norole"}), http.StatusForbidden, "forbidden"},
		{"member role", handler.SetUser(bg, liveAdminUser{id: "u-member", roles: []string{"member"}}), http.StatusForbidden, "forbidden"},
		{"embed grant admin", fembed.WithGrant(admin, fembed.Grant{}), http.StatusForbidden, "embed_grant"},
		{"decider denied admin", access.WithDecider(admin, denyAll), http.StatusForbidden, "decider_denied"},
		{"narrow scoped token", access.WithHeldScopes(admin, []string{"customers:read"}), http.StatusForbidden, "forbidden"},
		{"empty scoped token", access.WithHeldScopes(admin, nil), http.StatusForbidden, "forbidden"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			events = nil
			mu.Unlock()
			assertUnauthorizedCallerDenied(t, app, tc, &mu, &events)
		})
	}
}

func assertUnauthorizedCallerDenied(
	t *testing.T,
	app *App,
	tc liveUnauthorizedCase,
	mu *sync.Mutex,
	events *[]LiveAdminIntrospectionAuditEvent,
) {
	t.Helper()
	if toolListedFor(app, tc.ctx, LiveAdminIntrospectionToolName) {
		t.Errorf("SECURITY: %s discovered %s in tools/list", tc.name, LiveAdminIntrospectionToolName)
	}
	mu.Lock()
	listCount := len(*events)
	mu.Unlock()
	if listCount != 0 {
		t.Errorf("tools/list by unauthorized caller emitted %d audit events, want 0", listCount)
	}
	if _, err := app.MCP.CallTool(tc.ctx, LiveAdminIntrospectionToolName, map[string]any{"section": "readiness"}); err == nil {
		t.Errorf("SECURITY: %s called %s", tc.name, LiveAdminIntrospectionToolName)
	}
	assertUnauthorizedHTTPPaths(t, app, tc)
	mu.Lock()
	gotEvents := slices.Clone(*events)
	mu.Unlock()
	assertDeniedAuditEvents(t, gotEvents, tc.wantReason)
}

func assertUnauthorizedHTTPPaths(t *testing.T, app *App, tc liveUnauthorizedCase) {
	t.Helper()
	paths := []string{
		DefaultLiveAdminIntrospectionPath,
		DefaultLiveAdminIntrospectionPath + "/readiness",
		DefaultLiveAdminIntrospectionPath + "/does-not-exist",
	}
	for _, path := range paths {
		rec := doLiveIntrospectHTTP(app, http.MethodGet, path, tc.ctx)
		if rec.Code != tc.wantStatus {
			t.Errorf("SECURITY: GET %s as %s = %d, want %d", path, tc.name, rec.Code, tc.wantStatus)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("GET %s Cache-Control = %q, want no-store", path, cc)
		}
		if nosniff := rec.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
			t.Errorf("GET %s X-Content-Type-Options = %q, want nosniff", path, nosniff)
		}
		assertLiveJSONErrorEnvelope(t, path, rec, tc.wantStatus)
	}
}

func assertLiveJSONErrorEnvelope(t *testing.T, label string, rec *httptest.ResponseRecorder, wantCode int) {
	t.Helper()
	var env struct {
		Success bool   `json:"success"`
		Code    int    `json:"code"`
		Error   string `json:"error"`
		Reason  string `json:"reason"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("%s: expected JSON error envelope, got %q (%v)", label, rec.Body.String(), err)
	}
	if env.Success || env.Code != wantCode || env.Error == "" || env.Reason == "" {
		t.Errorf("%s: unexpected error envelope %+v (want code=%d)", label, env, wantCode)
	}
}

func assertDeniedAuditEvents(t *testing.T, got []LiveAdminIntrospectionAuditEvent, wantReason string) {
	t.Helper()
	if len(got) != 4 {
		t.Fatalf("got %d audit events, want 4 (1 MCP call + 3 HTTP requests)", len(got))
	}
	for _, ev := range got {
		if ev.Allowed {
			t.Errorf("audit event unexpectedly allowed: %+v", ev)
		}
		if ev.Reason != wantReason {
			t.Errorf("audit reason = %q, want %q (%+v)", ev.Reason, wantReason, ev)
		}
	}
}

func TestLiveAdminIntrospectionCustomAuthorizerFailClosed(t *testing.T) {
	t.Setenv("GOFASTR_ENV", "production")
	t.Run("error hides internal message", testLiveAdminAuthzErrorHidden)
	t.Run("panic fails closed and audits authorization_unavailable", testLiveAdminAuthzPanic)
	t.Run("permissive authorizer still checks identity, embed, decider, and admin scope", testLiveAdminPermissiveAuthz)
}

func testLiveAdminAuthzErrorHidden(t *testing.T) {
	app := mustInitLiveApp(t, WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{
		Authorize: func(context.Context) error {
			return errors.New("internal policy backend timeout: db=secret")
		},
	}))
	admin := handler.SetUser(context.Background(), liveAdminUser{id: "a-1", roles: []string{"admin"}})
	rec := doLiveIntrospectHTTP(app, http.MethodGet, DefaultLiveAdminIntrospectionPath, admin)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "secret") || strings.Contains(rec.Body.String(), "policy backend") {
		t.Fatalf("SECURITY: raw authorizer error leaked in body: %q", rec.Body.String())
	}
	if toolListedFor(app, admin, LiveAdminIntrospectionToolName) {
		t.Fatal("SECURITY: tool listed despite failing authorizer")
	}
}

func testLiveAdminAuthzPanic(t *testing.T) {
	var got LiveAdminIntrospectionAuditEvent
	app := mustInitLiveApp(t, WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{
		Authorize: func(context.Context) error { panic("idp unavailable") },
		Audit:     func(_ context.Context, ev LiveAdminIntrospectionAuditEvent) { got = ev },
	}))
	admin := handler.SetUser(context.Background(), liveAdminUser{id: "a-1", roles: []string{"admin"}})
	rec := doLiveIntrospectHTTP(app, http.MethodGet, DefaultLiveAdminIntrospectionPath, admin)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	if got.Allowed || got.Reason != "authorization_unavailable" {
		t.Fatalf("audit = %+v, want allowed=false reason=authorization_unavailable", got)
	}
	if toolListedFor(app, admin, LiveAdminIntrospectionToolName) {
		t.Fatal("SECURITY: tool listed despite panicking authorizer")
	}
}

func testLiveAdminPermissiveAuthz(t *testing.T) {
	app := mustInitLiveApp(t, WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{
		Authorize: func(context.Context) error { return nil },
	}))
	bg := context.Background()
	u := handler.SetUser(bg, liveAdminUser{id: "u-1"})
	checks := []struct {
		label string
		ctx   context.Context
		want  int
	}{
		{"anonymous", bg, http.StatusUnauthorized},
		{"embed", fembed.WithGrant(u, fembed.Grant{}), http.StatusForbidden},
		{"decider denied", access.WithDecider(u, denyAll), http.StatusForbidden},
		{"narrow token", access.WithHeldScopes(u, []string{"orders:read"}), http.StatusForbidden},
		{"role:admin token", access.WithHeldScopes(u, []string{"role:admin"}), http.StatusOK},
	}
	for _, tc := range checks {
		if rec := doLiveIntrospectHTTP(app, http.MethodGet, DefaultLiveAdminIntrospectionPath, tc.ctx); rec.Code != tc.want {
			t.Errorf("%s status = %d, want %d", tc.label, rec.Code, tc.want)
		}
	}
}

type liveDiscoveryDoc struct {
	Surface  string `json:"surface"`
	ReadOnly bool   `json:"read_only"`
	Sections []struct {
		Name string `json:"name"`
		Path string `json:"path"`
	} `json:"sections"`
}

func TestLiveAdminIntrospectionAuthorizedDiscoveryAndUse(t *testing.T) {
	t.Setenv("GOFASTR_ENV", "production")

	app := NewApp(
		WithConfig(AppConfig{Name: "acme-live"}),
		WithMCP(),
		WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{}),
	)
	app.RegisterPlugin(liveTestPlugin{name: "metrics-plug"})
	app.RegisterBattery(liveTestBattery{name: "cache-bat"})
	app.RegisterModule(&modStub{name: "billing", manifest: ModuleManifest{Version: "1.2.0", Description: "Billing module"}, init: noopInit})
	app.RegisterReadiness("db", func(context.Context) error { return nil })
	app.Router().Get("/ping", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	if err := app.InitPlugins(); err != nil {
		t.Fatalf("InitPlugins: %v", err)
	}

	admin := handler.SetUser(context.Background(), liveAdminUser{id: "sysadmin-1", roles: []string{"admin"}})
	scopedAdmin := access.WithHeldScopes(
		access.WithRoles(handler.SetUser(context.Background(), liveAdminUser{id: "sysadmin-2"}), []string{"admin"}),
		[]string{"role:admin"},
	)

	disc := assertLiveHTTPDiscovery(t, app, admin)
	assertLiveHTTPSections(t, app, disc, scopedAdmin, admin)
	assertLiveMCPDiscoveryAndUse(t, app, admin, scopedAdmin)
}

func assertLiveHTTPDiscovery(t *testing.T, app *App, admin context.Context) liveDiscoveryDoc {
	t.Helper()
	rec := doLiveIntrospectHTTP(app, http.MethodGet, DefaultLiveAdminIntrospectionPath, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET discovery = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing security headers: %v", rec.Header())
	}
	var disc liveDiscoveryDoc
	if err := json.Unmarshal(rec.Body.Bytes(), &disc); err != nil {
		t.Fatalf("decode discovery: %v", err)
	}
	if disc.Surface != "live_admin_introspection" || !disc.ReadOnly || len(disc.Sections) == 0 {
		t.Fatalf("unexpected discovery payload: %+v", disc)
	}
	if disc.Sections[0].Path == "" {
		t.Fatalf("HTTP discovery missing section path: %+v", disc.Sections[0])
	}
	return disc
}

func assertLiveHTTPSections(t *testing.T, app *App, disc liveDiscoveryDoc, scopedAdmin, admin context.Context) {
	t.Helper()
	for _, s := range disc.Sections {
		secRec := doLiveIntrospectHTTP(app, http.MethodGet, s.Path, scopedAdmin)
		if secRec.Code != http.StatusOK {
			t.Errorf("GET %s = %d (%s), want 200", s.Path, secRec.Code, secRec.Body.String())
			continue
		}
		var body map[string]any
		if err := json.Unmarshal(secRec.Body.Bytes(), &body); err != nil {
			t.Errorf("decode %s: %v", s.Path, err)
			continue
		}
		if s.Name == "runtime" {
			assertRuntimeNoStacks(t, body)
		}
	}
	if rec := doLiveIntrospectHTTP(app, http.MethodGet, DefaultLiveAdminIntrospectionPath+"/unknown", admin); rec.Code != http.StatusNotFound {
		t.Errorf("unknown section status = %d, want 404", rec.Code)
	} else {
		assertLiveJSONErrorEnvelope(t, "unknown section", rec, http.StatusNotFound)
	}
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		if rec := doLiveIntrospectHTTP(app, method, DefaultLiveAdminIntrospectionPath+"/modules", admin); rec.Code == http.StatusOK {
			t.Errorf("SECURITY: %s %s/modules succeeded on read-only surface", method, DefaultLiveAdminIntrospectionPath)
		}
	}
}

func assertRuntimeNoStacks(t *testing.T, body map[string]any) {
	t.Helper()
	if _, hasStacks := body["stacks"]; hasStacks {
		t.Error("SECURITY: runtime section must never include raw goroutine stacks")
	}
	if _, hasLeaks := body["goroutine_leaks"]; !hasLeaks {
		t.Error("runtime section missing goroutine_leaks count")
	}
}

func assertLiveMCPDiscoveryAndUse(t *testing.T, app *App, admin, scopedAdmin context.Context) {
	t.Helper()
	if !toolListedFor(app, admin, LiveAdminIntrospectionToolName) {
		t.Fatalf("authorized admin did not see %s in tools/list", LiveAdminIntrospectionToolName)
	}
	mcpDisc, err := app.MCP.CallTool(admin, LiveAdminIntrospectionToolName, map[string]any{})
	if err != nil {
		t.Fatalf("MCP discovery call: %v", err)
	}
	mcpDiscMap := mcpDisc.(map[string]any)
	if mcpDiscMap["read_only"] != true {
		t.Fatalf("unexpected MCP discovery payload: %#v", mcpDisc)
	}
	mcpSections := mcpDiscMap["sections"].([]map[string]any)
	if _, hasPath := mcpSections[0]["path"]; hasPath {
		t.Fatalf("MCP discovery should not advertise HTTP path: %#v", mcpSections[0])
	}
	if _, err := app.toolLiveAdminIntrospect(admin, map[string]any{"section": "bogus"}); err == nil {
		t.Fatal("unknown section in toolLiveAdminIntrospect must return error")
	}
	mcpReadiness, err := app.MCP.CallTool(scopedAdmin, LiveAdminIntrospectionToolName, map[string]any{"section": "readiness"})
	if err != nil || mcpReadiness.(map[string]any)["ready"] != true {
		t.Fatalf("MCP readiness = (%#v, %v), want ready=true", mcpReadiness, err)
	}
}

func TestLiveAdminIntrospectionCustomRoles(t *testing.T) {
	t.Setenv("GOFASTR_ENV", "production")

	app := mustInitLiveApp(t, WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{
		Roles: []string{"", "sysadmin"},
	}))
	bg := context.Background()
	sysadmin := handler.SetUser(bg, liveAdminUser{id: "s-1", roles: []string{"sysadmin"}})
	checks := []struct {
		label string
		ctx   context.Context
		want  int
	}{
		{"empty role", handler.SetUser(bg, liveAdminUser{id: "e-1", roles: []string{""}}), http.StatusForbidden},
		{"admin role", handler.SetUser(bg, liveAdminUser{id: "a-1", roles: []string{"admin"}}), http.StatusForbidden},
		{"role:admin token", access.WithHeldScopes(sysadmin, []string{"role:admin"}), http.StatusForbidden},
		{"role:sysadmin token", access.WithHeldScopes(sysadmin, []string{"role:sysadmin"}), http.StatusOK},
	}
	for _, tc := range checks {
		if rec := doLiveIntrospectHTTP(app, http.MethodGet, DefaultLiveAdminIntrospectionPath, tc.ctx); rec.Code != tc.want {
			t.Errorf("%s status = %d, want %d", tc.label, rec.Code, tc.want)
		}
	}
}

func TestLiveAdminIntrospectionExcludesDevAndMutatingControls(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_DEV_MCP", "1")
	t.Setenv("GOFASTR_DEV_MCP_EXPOSE", "1")
	t.Setenv("GOFASTR_ENV", "production")

	app := mustInitLiveApp(t, WithMCP(), WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{}))
	admin := handler.SetUser(context.Background(), liveAdminUser{id: "admin-1", roles: []string{"admin"}})
	listed := toolNames(t, app, admin)
	if !slices.Equal(listed, []string{LiveAdminIntrospectionToolName}) {
		t.Fatalf("SECURITY: live admin introspection exposed unexpected tools: %v, want [%s]", listed, LiveAdminIntrospectionToolName)
	}
	forbidden := []string{
		"contracts_verify", "contracts_fix", "contracts_list", "contracts_explain", "contracts_capabilities",
		"app_module_enable", "app_module_disable", "app_goroutine_leaks", "app_routes",
	}
	for _, name := range forbidden {
		if app.MCP.HasTool(name) {
			t.Errorf("SECURITY: dev or mutating tool %q registered under WithLiveAdminIntrospection", name)
		}
	}
}

func TestLiveAdminIntrospectionRedactsSensitiveData(t *testing.T) {
	t.Setenv("GOFASTR_ENV", "production")

	app := NewApp(
		WithConfig(AppConfig{Name: "acme postgres://dbuser:s3cr3tPass@db.internal:5432/app?token=tok_live_999\r\ninjected"}),
		WithVerboseReadiness(),
		WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{}),
	)
	app.RegisterModule(&modStub{
		name: "billing",
		manifest: ModuleManifest{
			Version:     "1.0",
			Description: "sync Authorization: Bearer eyJhbGci.secret.sig api_key=sk_live_12345",
		},
		init: noopInit,
	})
	app.RegisterReadiness("primary-db", func(context.Context) error {
		return errors.New("dial tcp: password=supersecret_db_pwd")
	})
	if err := app.InitPlugins(); err != nil {
		t.Fatalf("InitPlugins: %v", err)
	}

	admin := handler.SetUser(context.Background(), liveAdminUser{id: "admin-1", roles: []string{"admin"}})
	leaks := []string{"s3cr3tPass", "tok_live_999", "eyJhbGci.secret.sig", "sk_live_12345", "supersecret_db_pwd", "\r\n"}
	for _, section := range []string{"runtime", "config", "modules", "readiness"} {
		assertSectionRedacted(t, app, admin, section, leaks)
	}
	assertCustomLiveRedactors(t, admin)
}

func assertSectionRedacted(t *testing.T, app *App, admin context.Context, section string, leaks []string) {
	t.Helper()
	rec := doLiveIntrospectHTTP(app, http.MethodGet, DefaultLiveAdminIntrospectionPath+"/"+section, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d", section, rec.Code)
	}
	assertNoLeaks(t, "HTTP "+section, rec.Body.String(), leaks)

	res, err := app.MCP.CallTool(admin, LiveAdminIntrospectionToolName, map[string]any{"section": section})
	if err != nil {
		t.Fatalf("MCP %s: %v", section, err)
	}
	raw, _ := json.Marshal(res)
	assertNoLeaks(t, "MCP "+section, string(raw), leaks)
}

func assertNoLeaks(t *testing.T, label, payload string, leaks []string) {
	t.Helper()
	for _, secret := range leaks {
		if strings.Contains(payload, secret) {
			t.Errorf("SECURITY: %s leaked sensitive value %q in %s", label, secret, payload)
		}
	}
}

func assertCustomLiveRedactors(t *testing.T, admin context.Context) {
	t.Helper()
	panicApp := mustInitLiveApp(t,
		WithConfig(AppConfig{Name: "acme-sensitive"}),
		WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{
			Redact: func(string, map[string]any) map[string]any { panic("redactor boom") },
		}),
	)
	res, err := panicApp.MCP.CallTool(admin, LiveAdminIntrospectionToolName, map[string]any{"section": "config"})
	if err != nil {
		t.Fatalf("panicking redactor err: %v", err)
	}
	m := res.(map[string]any)
	if m["redacted"] != true || m["status"] != "redaction_failed" {
		t.Fatalf("panicking redactor did not fail closed: %#v", m)
	}
	if _, leaked := m["name"]; leaked {
		t.Fatalf("SECURITY: panicking redactor leaked raw payload: %#v", m)
	}

	customApp := mustInitLiveApp(t,
		WithConfig(AppConfig{Name: "acme-custom"}),
		WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{
			Redact: func(_ string, p map[string]any) map[string]any {
				p["name"] = "masked"
				return p
			},
		}),
	)
	customRes, err := customApp.MCP.CallTool(admin, LiveAdminIntrospectionToolName, map[string]any{"section": "config"})
	if err != nil || customRes.(map[string]any)["name"] != "masked" {
		t.Fatalf("custom redactor = (%#v, %v), want name=masked", customRes, err)
	}

	nilApp := mustInitLiveApp(t, WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{
		Redact: func(string, map[string]any) map[string]any { return nil },
	}))
	nilRes, err := nilApp.MCP.CallTool(admin, LiveAdminIntrospectionToolName, map[string]any{"section": "config"})
	if err != nil {
		t.Fatalf("nil redactor err: %v", err)
	}
	nilMap := nilRes.(map[string]any)
	if nilMap == nil || len(nilMap) != 0 {
		t.Fatalf("nil redactor = %#v, want non-nil empty map", nilMap)
	}

	badJSONApp := mustInitLiveApp(t, WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{
		Redact: func(string, map[string]any) map[string]any { return map[string]any{"bad": make(chan int)} },
	}))
	badRes, err := badJSONApp.MCP.CallTool(admin, LiveAdminIntrospectionToolName, map[string]any{"section": "config"})
	if err != nil || badRes.(map[string]any)["status"] != "redaction_failed" {
		t.Fatalf("unmarshalable redactor = (%#v, %v), want status=redaction_failed", badRes, err)
	}
}

func TestLiveAdminIntrospectionAuditsToLogDBAndHook(t *testing.T) {
	t.Setenv("GOFASTR_ENV", "production")

	recLog := &liveAuditLogRecorder{}
	db := sqltest.OpenMemory(t)
	var mu sync.Mutex
	var hooked []LiveAdminIntrospectionAuditEvent

	app := NewApp(
		WithDB(db),
		WithLogger(slog.New(recLog)),
		WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{
			Audit: func(_ context.Context, ev LiveAdminIntrospectionAuditEvent) {
				mu.Lock()
				hooked = append(hooked, ev)
				mu.Unlock()
			},
		}),
	)
	app.WithAuditLog(AuditConfig{
		Actor: func(ctx context.Context) string {
			if id := access.UserID(ctx); id != "" {
				return "audit:" + id
			}
			return ""
		},
	})
	if err := app.InitPlugins(); err != nil {
		t.Fatalf("InitPlugins: %v", err)
	}

	admin := handler.SetUser(context.Background(), liveAdminUser{id: "admin-42", roles: []string{"admin"}})
	member := handler.SetUser(context.Background(), liveAdminUser{id: "member-7", roles: []string{"member"}})

	doLiveIntrospectHTTP(app, http.MethodGet, DefaultLiveAdminIntrospectionPath, context.Background())
	doLiveIntrospectHTTP(app, http.MethodGet, DefaultLiveAdminIntrospectionPath+"/config", admin)
	_, _ = app.MCP.CallTool(member, LiveAdminIntrospectionToolName, map[string]any{"section": "config"})
	if !toolListedFor(app, admin, LiveAdminIntrospectionToolName) {
		t.Fatalf("admin did not discover %s in tools/list", LiveAdminIntrospectionToolName)
	}
	if _, err := app.MCP.CallTool(admin, LiveAdminIntrospectionToolName, map[string]any{"section": "runtime"}); err != nil {
		t.Fatalf("MCP runtime: %v", err)
	}
	if _, err := app.MCP.CallTool(admin, LiveAdminIntrospectionToolName, map[string]any{"section": "bogus"}); err == nil {
		t.Fatal("MCP bogus section must fail")
	}

	mu.Lock()
	gotHooked := slices.Clone(hooked)
	mu.Unlock()
	assertHookedLiveAuditEvents(t, gotHooked)
	assertLiveAuditDBRows(t, db)
	assertLiveAuditStructuredLogs(t, recLog.snapshot())
	assertLiveAuditEdgeHooks(t, admin, member)
}

func assertHookedLiveAuditEvents(t *testing.T, got []LiveAdminIntrospectionAuditEvent) {
	t.Helper()
	if len(got) != 6 {
		t.Fatalf("audit hook received %d events, want 6: %+v", len(got), got)
	}
	want := []LiveAdminIntrospectionAuditEvent{
		{Surface: "http", Action: "discover", ActorID: "", Allowed: false, Reason: "unauthenticated"},
		{Surface: "http", Action: "config", ActorID: "audit:admin-42", Allowed: true},
		{Surface: "mcp", Action: "call", ActorID: "audit:member-7", Allowed: false, Reason: "forbidden"},
		{Surface: "mcp", Action: "discover", ActorID: "audit:admin-42", Allowed: true},
		{Surface: "mcp", Action: "runtime", ActorID: "audit:admin-42", Allowed: true},
		{Surface: "mcp", Action: "invalid_args", ActorID: "audit:admin-42", Allowed: true, Reason: "invalid_args"},
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("event[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func assertLiveAuditDBRows(t *testing.T, db *sql.DB) {
	t.Helper()
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE entity = 'live_introspection'`).Scan(&count); err != nil {
		t.Fatalf("query audit_log: %v", err)
	}
	if count != 6 {
		t.Fatalf("audit_log rows for live_introspection = %d, want 6", count)
	}
	var allowDiff, denyDiff string
	if err := db.QueryRow(`SELECT diff FROM audit_log WHERE entity = 'live_introspection' AND op = 'introspect_allow' LIMIT 1`).Scan(&allowDiff); err != nil {
		t.Fatalf("query allow diff: %v", err)
	}
	if strings.Contains(allowDiff, `"reason"`) {
		t.Errorf("allowed audit diff unexpectedly carries reason: %s", allowDiff)
	}
	if err := db.QueryRow(`SELECT diff FROM audit_log WHERE entity = 'live_introspection' AND op = 'introspect_deny' LIMIT 1`).Scan(&denyDiff); err != nil {
		t.Fatalf("query deny diff: %v", err)
	}
	if !strings.Contains(denyDiff, `"reason"`) {
		t.Errorf("denied audit diff missing reason: %s", denyDiff)
	}
}

func assertLiveAuditStructuredLogs(t *testing.T, logs []liveAuditLogRecord) {
	t.Helper()
	var sawAllow, sawDeny bool
	for _, entry := range logs {
		switch entry.msg {
		case "live admin introspection audit hook panicked":
			t.Fatalf("unexpected audit hook panic log: %+v", entry)
		case "live admin introspection access":
			assertLiveAllowLog(t, entry)
			sawAllow = true
		case "live admin introspection denied":
			assertLiveDenyLog(t, entry)
			sawDeny = true
		}
	}
	if !sawAllow || !sawDeny {
		t.Fatalf("expected both allow and deny audit logs, got sawAllow=%v sawDeny=%v", sawAllow, sawDeny)
	}
}

func assertLiveAllowLog(t *testing.T, entry liveAuditLogRecord) {
	t.Helper()
	if entry.level != slog.LevelInfo {
		t.Errorf("allow log level = %v, want INFO", entry.level)
	}
	if _, hasReason := entry.attrs["reason"]; hasReason && entry.attrs["action"] != "invalid_args" {
		t.Errorf("allow log unexpectedly carries reason: %+v", entry.attrs)
	}
}

func assertLiveDenyLog(t *testing.T, entry liveAuditLogRecord) {
	t.Helper()
	if entry.level != slog.LevelWarn {
		t.Errorf("deny log level = %v, want WARN", entry.level)
	}
	if entry.attrs["reason"] == "" || entry.attrs["reason"] == nil {
		t.Errorf("deny log missing reason: %+v", entry.attrs)
	}
}

func assertLiveAuditEdgeHooks(t *testing.T, admin, member context.Context) {
	t.Helper()
	nilHookLog := &liveAuditLogRecorder{}
	nilHookApp := mustInitLiveApp(t,
		WithLogger(slog.New(nilHookLog)),
		WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{}),
	)
	if rec := doLiveIntrospectHTTP(nilHookApp, http.MethodGet, DefaultLiveAdminIntrospectionPath, admin); rec.Code != http.StatusOK {
		t.Fatalf("nil audit hook status = %d, want 200", rec.Code)
	}
	for _, entry := range nilHookLog.snapshot() {
		if entry.msg == "live admin introspection audit hook panicked" {
			t.Fatalf("nil audit hook logged a panic: %+v", entry)
		}
	}

	panicLog := &liveAuditLogRecorder{}
	panicAuditApp := mustInitLiveApp(t,
		WithLogger(slog.New(panicLog)),
		WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{
			Audit: func(context.Context, LiveAdminIntrospectionAuditEvent) { panic("audit sink down") },
		}),
	)
	if rec := doLiveIntrospectHTTP(panicAuditApp, http.MethodGet, DefaultLiveAdminIntrospectionPath, member); rec.Code != http.StatusForbidden {
		t.Fatalf("panicking audit hook status = %d, want 403", rec.Code)
	}
	if rec := doLiveIntrospectHTTP(panicAuditApp, http.MethodGet, DefaultLiveAdminIntrospectionPath, admin); rec.Code != http.StatusOK {
		t.Fatalf("panicking audit hook admin status = %d, want 200", rec.Code)
	}
	if !hasAuditHookPanicLog(panicLog.snapshot(), "audit sink down") {
		t.Fatalf("expected panicking audit hook log, got %+v", panicLog.snapshot())
	}
}

func hasAuditHookPanicLog(logs []liveAuditLogRecord, wantPanic string) bool {
	for _, entry := range logs {
		if entry.msg == "live admin introspection audit hook panicked" && entry.attrs["panic"] == wantPanic {
			return true
		}
	}
	return false
}

func TestLiveAdminIntrospectionDisableHTTPAndListingHints(t *testing.T) {
	t.Setenv("GOFASTR_ENV", "production")

	warnLog := &liveAuditLogRecorder{}
	app := mustInitLiveApp(t,
		WithLogger(slog.New(warnLog)),
		WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{DisableHTTP: true}),
	)
	if !hasLogContaining(warnLog.snapshot(), "DisableHTTP") {
		t.Fatalf("expected startup warning when DisableHTTP=true without WithMCP(), got %+v", warnLog.snapshot())
	}
	admin := handler.SetUser(context.Background(), liveAdminUser{id: "admin-1", roles: []string{"admin"}})
	if rec := doLiveIntrospectHTTP(app, http.MethodGet, DefaultLiveAdminIntrospectionPath, admin); rec.Code != http.StatusNotFound {
		t.Fatalf("DisableHTTP: GET %s = %d, want 404", DefaultLiveAdminIntrospectionPath, rec.Code)
	}

	tools, err := app.MCP.ListToolsFor(admin)
	if err != nil {
		t.Fatalf("ListToolsFor: %v", err)
	}
	if len(tools) != 1 || tools[0].Name != LiveAdminIntrospectionToolName {
		t.Fatalf("tools = %v, want [%s]", tools, LiveAdminIntrospectionToolName)
	}
	const wantHints = "readOnly=true destructive=false idempotent=true openWorld=false"
	if got := hintString(tools[0].Annotations); got != wantHints {
		t.Fatalf("%s hints = %q, want %q", LiveAdminIntrospectionToolName, got, wantHints)
	}
}

func hasLogContaining(logs []liveAuditLogRecord, substr string) bool {
	for _, entry := range logs {
		if strings.Contains(entry.msg, substr) {
			return true
		}
	}
	return false
}

func TestLiveAdminIntrospectionRedactionHelpers(t *testing.T) {
	in := map[string]any{
		"password":      "hunter2",
		"client_secret": "cs_999",
		"nested": map[string]any{
			"apiKey": "ak_secret",
			"note":   "Bearer tok_abc Basic dXNlcjpwYXNz token=secret123 -----BEGIN PRIVATE KEY-----\nMIIE\n-----END PRIVATE KEY-----", // not-a-secret: synthetic redaction test fixture
		},
		"items": []any{
			"pwd=mysecret",
			`{"password":"json_secret","api_key":"json_key"}`,                                                          // not-a-secret: synthetic redaction test fixture
			`'token': 'quoted_tok' password="spaced_val secret_tail" host=db password='single_val pass_tail' user=app`, // not-a-secret: synthetic redaction test fixture
			`refresh_token=rt_live_111 password_hash=ph_live_222 password=[REDACTED]tail_secret`,                       // not-a-secret: synthetic redaction test fixture
			`Cookie: session=only_one`,                       // not-a-secret: synthetic redaction test fixture
			`Cookie: theme=dark; session=sess_live_123`,      // not-a-secret: synthetic redaction test fixture
			`Set-Cookie: sid=set_live_456; Path=/; HttpOnly`, // not-a-secret: synthetic redaction test fixture
			"before\r\nafter",
			map[string]any{"session_key": "sess_123"},
		},
	}
	out := redactDiagnosticMap(in)
	items := out["items"].([]any)
	scrubbed := items[7].(string)
	if strings.ContainsAny(scrubbed, "\r\n") {
		t.Fatalf("control bytes survived in decoded string: %q", scrubbed)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	assertNoLeaks(t, "redactDiagnosticMap", string(raw), []string{
		"hunter2", "cs_999", "ak_secret", "tok_abc", "dXNlcjpwYXNz", "secret123", "MIIE",
		"mysecret", "json_secret", "json_key", "quoted_tok", "spaced_val", "secret_tail", "single_val", "pass_tail",
		"rt_live_111", "ph_live_222", "tail_secret", "only_one", "sess_live_123", "set_live_456", "sess_123",
	})
}

func TestLiveAdminIntrospectionDecodedControlBytesAndMultiCookie(t *testing.T) {
	t.Setenv("GOFASTR_ENV", "production")

	app := NewApp(
		WithConfig(AppConfig{Name: "before\r\nafter"}),
		WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{}),
	)
	app.RegisterModule(&modStub{
		name: "web",
		manifest: ModuleManifest{
			Version:     "1.0",
			Description: "Cookie: theme=dark; session=sess_live_987 password=\"spaced pass\"", // not-a-secret: synthetic redaction test fixture
		},
		init: noopInit,
	})
	if err := app.InitPlugins(); err != nil {
		t.Fatalf("InitPlugins: %v", err)
	}
	admin := handler.SetUser(context.Background(), liveAdminUser{id: "admin-1", roles: []string{"admin"}})

	assertConfigControlBytesScrubbed(t, app, admin)

	// Inspect decoded HTTP JSON and raw MCP values for multi-cookie + quoted-password redaction.
	rec := doLiveIntrospectHTTP(app, http.MethodGet, DefaultLiveAdminIntrospectionPath+"/modules", admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET modules = %d", rec.Code)
	}
	var decoded struct {
		Modules []struct {
			Description string `json:"description"`
		} `json:"modules"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode modules: %v", err)
	}
	httpDesc := decoded.Modules[0].Description
	assertDecodedDescriptionRedacted(t, "HTTP", httpDesc)

	// Inspect raw MCP map before JSON serialization.
	mcpRes, err := app.MCP.CallTool(admin, LiveAdminIntrospectionToolName, map[string]any{"section": "modules"})
	if err != nil {
		t.Fatalf("MCP modules: %v", err)
	}
	mcpMods := mcpRes.(map[string]any)["modules"].([]map[string]any)
	assertDecodedDescriptionRedacted(t, "MCP", mcpMods[0]["description"].(string))
}

func assertConfigControlBytesScrubbed(t *testing.T, app *App, admin context.Context) {
	t.Helper()
	cfgRec := doLiveIntrospectHTTP(app, http.MethodGet, DefaultLiveAdminIntrospectionPath+"/config", admin)
	if cfgRec.Code != http.StatusOK {
		t.Fatalf("GET config = %d", cfgRec.Code)
	}
	var cfgDecoded struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(cfgRec.Body.Bytes(), &cfgDecoded); err != nil {
		t.Fatalf("decode config: %v", err)
	}
	if strings.ContainsAny(cfgDecoded.Name, "\r\n") {
		t.Errorf("SECURITY: HTTP decoded config name retained control bytes: %q", cfgDecoded.Name)
	}
	mcpCfgRes, err := app.MCP.CallTool(admin, LiveAdminIntrospectionToolName, map[string]any{"section": "config"})
	if err != nil {
		t.Fatalf("MCP config: %v", err)
	}
	mcpName := mcpCfgRes.(map[string]any)["name"].(string)
	if strings.ContainsAny(mcpName, "\r\n") {
		t.Errorf("SECURITY: MCP raw config name retained control bytes: %q", mcpName)
	}
}

func assertDecodedDescriptionRedacted(t *testing.T, label, desc string) {
	t.Helper()
	if strings.ContainsAny(desc, "\r\n") {
		t.Errorf("SECURITY: %s decoded description retained control bytes: %q", label, desc)
	}
	assertNoLeaks(t, label, desc, []string{"sess_live_987", "spaced", "pass"})
}

func TestLiveAdminIntrospectionDeciderPanicAuditsAuthorizationUnavailable(t *testing.T) {
	t.Setenv("GOFASTR_ENV", "production")

	var mu sync.Mutex
	var events []LiveAdminIntrospectionAuditEvent
	app := mustInitLiveApp(t, WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{
		Audit: func(_ context.Context, ev LiveAdminIntrospectionAuditEvent) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
	}))

	admin := handler.SetUser(context.Background(), liveAdminUser{id: "admin-1", roles: []string{"admin"}})
	panicking := access.WithDecider(admin, func(context.Context, []string, access.Permission, access.Ref) access.Decision {
		panic("decider store down")
	})

	if rec := doLiveIntrospectHTTP(app, http.MethodGet, DefaultLiveAdminIntrospectionPath, panicking); rec.Code != http.StatusForbidden {
		t.Fatalf("HTTP panicking decider status = %d, want 403", rec.Code)
	}
	if _, err := app.MCP.CallTool(panicking, LiveAdminIntrospectionToolName, map[string]any{"section": "config"}); err == nil {
		t.Fatal("MCP panicking decider must be refused")
	}

	mu.Lock()
	got := slices.Clone(events)
	mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("got %d audit events, want 2: %+v", len(got), got)
	}
	for _, ev := range got {
		if ev.Allowed || ev.Reason != "authorization_unavailable" {
			t.Errorf("event = %+v, want allowed=false reason=authorization_unavailable", ev)
		}
	}
}

func TestLiveAdminIntrospectionCollisionAndInitRetry(t *testing.T) {
	t.Run("dev entity collision fails InitPlugins instead of silently skipping", func(t *testing.T) {
		t.Setenv("GOFASTR_ENV", "development")
		t.Setenv("GOFASTR_DEV", "1")
		app := NewApp(WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{}))
		app.devEntityMCPTools.Store(LiveAdminIntrospectionToolName, struct{}{})
		if err := app.MCP.RegisterTool(LiveAdminIntrospectionToolName, "entity tool", nil, func(context.Context, map[string]any) (any, error) {
			return nil, nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := app.InitPlugins(); err == nil || !strings.Contains(err.Error(), "already registered") {
			t.Fatalf("InitPlugins with dev entity collision = %v, want already registered error", err)
		}
	})

	t.Run("retry succeeds after earlier RegisterApp failure", func(t *testing.T) {
		t.Setenv("GOFASTR_ENV", "production")
		app := NewApp(
			WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{}),
			WithMCPApp(mcp.AppConfig{
				Name:        "widget",
				Description: "Widget",
				ResourceURI: "ui://widget/app",
				HTML:        "<p>hi</p>",
				Handler:     func(context.Context, map[string]any) (any, error) { return "ok", nil },
			}),
		)
		if err := app.MCP.RegisterTool("widget", "conflict", nil, func(context.Context, map[string]any) (any, error) {
			return nil, nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := app.InitPlugins(); err == nil {
			t.Fatal("first InitPlugins must fail on widget collision")
		}
		app.MCP.UnregisterTool("widget")
		if err := app.InitPlugins(); err != nil {
			t.Fatalf("retry InitPlugins after clearing conflict failed: %v", err)
		}
		if !app.MCP.HasTool(LiveAdminIntrospectionToolName) {
			t.Fatalf("%s missing after InitPlugins retry", LiveAdminIntrospectionToolName)
		}
	})
}

type sseReadyRecorder struct {
	*httptest.ResponseRecorder
	once  sync.Once
	ready chan struct{}
}

func (r *sseReadyRecorder) Flush() {
	r.ResponseRecorder.Flush()
	r.once.Do(func() { close(r.ready) })
}

func TestLiveAdminIntrospectionUnregisterNotificationNotAuditedAsDiscover(t *testing.T) {
	t.Setenv("GOFASTR_ENV", "production")

	var mu sync.Mutex
	var events []LiveAdminIntrospectionAuditEvent
	app := mustInitLiveApp(t,
		WithMCP(),
		WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{
			Audit: func(_ context.Context, ev LiveAdminIntrospectionAuditEvent) {
				mu.Lock()
				events = append(events, ev)
				mu.Unlock()
			},
		}),
	)

	admin := handler.SetUser(context.Background(), liveAdminUser{id: "admin-1", roles: []string{"admin"}})
	streamCtx, cancel := context.WithCancel(admin)
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/mcp", nil).WithContext(streamCtx)
	req.Header.Set("Accept", "text/event-stream")
	rec := &sseReadyRecorder{ResponseRecorder: httptest.NewRecorder(), ready: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		app.MCP.ServeSSE("/mcp").ServeHTTP(rec, req)
	}()

	<-rec.ready
	app.MCP.UnregisterTool(LiveAdminIntrospectionToolName)
	cancel()
	<-done

	mu.Lock()
	got := slices.Clone(events)
	mu.Unlock()
	if len(got) != 0 {
		t.Fatalf("UnregisterTool notification unexpectedly emitted audit events: %+v", got)
	}
}
