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
	"testing"

	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/framework/access"
	fembed "github.com/DonaldMurillo/gofastr/framework/embed"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func TestLiveAdminIntrospectionOffByDefault(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "")
	t.Setenv("GOFASTR_ENV", "production")
	app := mcpInitApp(t, WithMCP())
	wantFalsef(t, app.MCP.HasTool(LiveAdminIntrospectionToolName), "SECURITY: %s registered without opt-in", LiveAdminIntrospectionToolName)
	admin := liveAdminCtx()
	status, reason := app.authorizeLiveAdmin(admin)
	wantEq(t, status, http.StatusNotFound)
	wantEq(t, reason, "disabled")
	for _, path := range []string{DefaultLiveAdminIntrospectionPath, DefaultLiveAdminIntrospectionPath + "/readiness"} {
		checkStatus(t, getLive(app, path, admin), http.StatusNotFound)
	}
}

func TestLiveAdminIntrospectionDevSettingsNeverOptLiveServerIn(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_DEV_MCP", "1")
	t.Setenv("GOFASTR_DEV_MCP_EXPOSE", "1")
	admin := liveAdminCtx()
	for _, env := range []string{"production", "prod", "live", "staging"} {
		t.Run(env, func(t *testing.T) {
			t.Setenv("GOFASTR_ENV", env)
			app := mcpInitApp(t, WithConfig(AppConfig{Name: "live-app", DebugEndpoints: true}))
			wantTruef(t, app.liveAdminIntrospection == nil, "SECURITY: dev env opted %s into live admin introspection", env)
			wantFalsef(t, app.MCP.HasTool(LiveAdminIntrospectionToolName), "SECURITY: %s registered in %s", LiveAdminIntrospectionToolName, env)
			wantEq(t, len(app.MCP.ListTools()), 0, "live server tools in "+env)
			wantLiveGET(t, app, DefaultLiveAdminIntrospectionPath, admin, http.StatusNotFound)
		})
	}
	t.Run("development-does-not-imply-live-admin", func(t *testing.T) {
		t.Setenv("GOFASTR_ENV", "development")
		app := mcpInitApp(t)
		wantFalsef(t, app.MCP.HasTool(LiveAdminIntrospectionToolName), "dev mode must not imply %s", LiveAdminIntrospectionToolName)
		wantLiveGET(t, app, DefaultLiveAdminIntrospectionPath, admin, http.StatusNotFound)
	})
}

func TestLiveAdminIntrospectionUnauthorizedFailClosed(t *testing.T) {
	var sink liveAuditSink
	app := prodLiveApp(t, LiveAdminIntrospectionConfig{Audit: sink.record}, WithMCP())
	admin := liveAdminCtx()
	for _, tc := range []struct {
		name       string
		ctx        context.Context
		wantStatus int
		wantReason string
	}{
		{"anonymous", context.Background(), http.StatusUnauthorized, "unauthenticated"},
		{"no roles", liveUserCtx("u-norole"), http.StatusForbidden, "forbidden"},
		{"member role", liveUserCtx("u-member", "member"), http.StatusForbidden, "forbidden"},
		{"embed grant admin", fembed.WithGrant(admin, fembed.Grant{}), http.StatusForbidden, "embed_grant"},
		{"decider denied admin", access.WithDecider(admin, denyAll), http.StatusForbidden, "decider_denied"},
		{"narrow scoped token", access.WithHeldScopes(admin, []string{"customers:read"}), http.StatusForbidden, "forbidden"},
		{"empty scoped token", access.WithHeldScopes(admin, nil), http.StatusForbidden, "forbidden"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sink.reset()
			checkFalsef(t, toolListedFor(app, tc.ctx, LiveAdminIntrospectionToolName), "SECURITY: %s discovered %s", tc.name, LiveAdminIntrospectionToolName)
			checkEq(t, len(sink.snapshot()), 0, "tools/list audit events")
			checkErrf(t, callLiveErr(app, tc.ctx, "readiness"), "SECURITY: %s called %s", tc.name, LiveAdminIntrospectionToolName)
			for _, path := range []string{DefaultLiveAdminIntrospectionPath, DefaultLiveAdminIntrospectionPath + "/readiness", DefaultLiveAdminIntrospectionPath + "/does-not-exist"} {
				rec := getLive(app, path, tc.ctx)
				checkStatus(t, rec, tc.wantStatus)
				checkEq(t, rec.Header().Get("Cache-Control"), "no-store")
				checkEq(t, rec.Header().Get("X-Content-Type-Options"), "nosniff")
				assertLiveJSONErrorEnvelope(t, path, rec, tc.wantStatus)
			}
			got := sink.snapshot()
			wantEq(t, len(got), 4, "audit events")
			for _, ev := range got {
				checkFalsef(t, ev.Allowed, "audit event unexpectedly allowed: %+v", ev)
				checkEq(t, ev.Reason, tc.wantReason)
			}
		})
	}
}

func TestLiveAdminIntrospectionCustomAuthorizerFailClosed(t *testing.T) {
	t.Run("error hides internal message", func(t *testing.T) {
		app := prodLiveApp(t, LiveAdminIntrospectionConfig{Authorize: func(context.Context) error { return errors.New("internal policy backend timeout: db=secret") }})
		admin := liveUserCtx("a-1", "admin")
		rec := wantLiveGET(t, app, DefaultLiveAdminIntrospectionPath, admin, http.StatusForbidden)
		wantNotContains(t, rec.Body.String(), "secret")
		wantNotContains(t, rec.Body.String(), "policy backend")
		wantFalse(t, toolListedFor(app, admin, LiveAdminIntrospectionToolName), "SECURITY: tool listed despite failing authorizer")
	})
	t.Run("panic fails closed and audits authorization_unavailable", func(t *testing.T) {
		var got LiveAdminIntrospectionAuditEvent
		app := prodLiveApp(t, LiveAdminIntrospectionConfig{
			Authorize: func(context.Context) error { panic("idp unavailable") },
			Audit:     func(_ context.Context, ev LiveAdminIntrospectionAuditEvent) { got = ev },
		})
		admin := liveUserCtx("a-1", "admin")
		wantLiveGET(t, app, DefaultLiveAdminIntrospectionPath, admin, http.StatusForbidden)
		wantFalsef(t, got.Allowed || got.Reason != "authorization_unavailable", "audit = %+v", got)
		wantFalse(t, toolListedFor(app, admin, LiveAdminIntrospectionToolName), "SECURITY: tool listed despite panicking authorizer")
	})
	t.Run("permissive authorizer still checks identity, embed, decider, and admin scope", func(t *testing.T) {
		app := prodLiveApp(t, LiveAdminIntrospectionConfig{Authorize: func(context.Context) error { return nil }})
		u := liveUserCtx("u-1")
		for _, tc := range []struct {
			ctx  context.Context
			want int
		}{
			{context.Background(), http.StatusUnauthorized},
			{fembed.WithGrant(u, fembed.Grant{}), http.StatusForbidden},
			{access.WithDecider(u, denyAll), http.StatusForbidden},
			{access.WithHeldScopes(u, []string{"orders:read"}), http.StatusForbidden},
			{access.WithHeldScopes(u, []string{"role:admin"}), http.StatusOK},
		} {
			checkStatus(t, getLive(app, DefaultLiveAdminIntrospectionPath, tc.ctx), tc.want)
		}
	})
}

func TestLiveAdminIntrospectionAuthorizedDiscoveryAndUse(t *testing.T) {
	t.Setenv("GOFASTR_ENV", "production")
	app := NewApp(WithConfig(AppConfig{Name: "acme-live"}), WithMCP(), WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{}))
	app.RegisterPlugin(&stubPlugin{name: "metrics-plug"})
	app.RegisterBattery(&stubBattery{name: "cache-bat"})
	app.RegisterModule(&modStub{name: "billing", manifest: ModuleManifest{Version: "1.2.0", Description: "Billing module"}, init: noopInit})
	app.RegisterReadiness("db", func(context.Context) error { return nil })
	app.Router().Get("/ping", noopHTTP)
	mustInit(t, app)
	admin := liveUserCtx("sysadmin-1", "admin")
	scopedAdmin := access.WithHeldScopes(access.WithRoles(liveUserCtx("sysadmin-2"), []string{"admin"}), []string{"role:admin"})
	rec := wantLiveGET(t, app, DefaultLiveAdminIntrospectionPath, admin, http.StatusOK)
	wantEq(t, rec.Header().Get("Cache-Control"), "no-store")
	wantEq(t, rec.Header().Get("X-Content-Type-Options"), "nosniff")
	disc := decodeJSON[liveDiscoveryDoc](t, rec)
	wantFalsef(t, disc.Surface != "live_admin_introspection" || !disc.ReadOnly || len(disc.Sections) == 0, "unexpected discovery payload: %+v", disc)
	wantFalsef(t, disc.Sections[0].Path == "", "HTTP discovery missing section path: %+v", disc.Sections[0])
	assertLiveHTTPSections(t, app, disc, scopedAdmin, admin)
	assertLiveMCPDiscoveryAndUse(t, app, admin, scopedAdmin)
}

func assertLiveHTTPSections(t *testing.T, app *App, disc liveDiscoveryDoc, scopedAdmin, admin context.Context) {
	t.Helper()
	for _, s := range disc.Sections {
		secRec := getLive(app, s.Path, scopedAdmin)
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
			checkNoMapKey(t, body, "stacks")
			checkMapKey(t, body, "goroutine_leaks")
		}
	}
	unknown := getLive(app, DefaultLiveAdminIntrospectionPath+"/unknown", admin)
	checkStatus(t, unknown, http.StatusNotFound)
	if unknown.Code == http.StatusNotFound {
		assertLiveJSONErrorEnvelope(t, "unknown section", unknown, http.StatusNotFound)
	}
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		checkFalsef(t, doLiveIntrospectHTTP(app, method, DefaultLiveAdminIntrospectionPath+"/modules", admin).Code == http.StatusOK, "SECURITY: %s succeeded on read-only surface", method)
	}
}

func assertLiveMCPDiscoveryAndUse(t *testing.T, app *App, admin, scopedAdmin context.Context) {
	t.Helper()
	wantTruef(t, toolListedFor(app, admin, LiveAdminIntrospectionToolName), "authorized admin did not see %s", LiveAdminIntrospectionToolName)
	mcpDisc := callToolMap(t, app, admin, LiveAdminIntrospectionToolName, map[string]any{})
	wantAnyEq(t, mcpDisc["read_only"], true)
	wantNoMapKey(t, mcpDisc["sections"].([]map[string]any)[0], "path")
	wantErr(t, err2(app.toolLiveAdminIntrospect(admin, map[string]any{"section": "bogus"})), "unknown section must error")
	wantAnyEq(t, callLiveSection(t, app, scopedAdmin, "readiness")["ready"], true)
}

func TestLiveAdminIntrospectionCustomRoles(t *testing.T) {
	app := prodLiveApp(t, LiveAdminIntrospectionConfig{Roles: []string{"", "sysadmin"}})
	sysadmin := liveUserCtx("s-1", "sysadmin")
	for _, tc := range []struct {
		ctx  context.Context
		want int
	}{
		{liveUserCtx("e-1", ""), http.StatusForbidden},
		{liveUserCtx("a-1", "admin"), http.StatusForbidden},
		{access.WithHeldScopes(sysadmin, []string{"role:admin"}), http.StatusForbidden},
		{access.WithHeldScopes(sysadmin, []string{"role:sysadmin"}), http.StatusOK},
	} {
		checkStatus(t, getLive(app, DefaultLiveAdminIntrospectionPath, tc.ctx), tc.want)
	}
}

func TestLiveAdminIntrospectionExcludesDevAndMutatingControls(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_DEV_MCP", "1")
	t.Setenv("GOFASTR_DEV_MCP_EXPOSE", "1")
	app := prodLiveApp(t, LiveAdminIntrospectionConfig{}, WithMCP())
	listed := toolNames(t, app, liveAdminCtx())
	wantTruef(t, slices.Equal(listed, []string{LiveAdminIntrospectionToolName}), "SECURITY: exposed unexpected tools: %v", listed)
	for _, name := range []string{"contracts_verify", "contracts_fix", "contracts_list", "contracts_explain", "contracts_capabilities", "app_module_enable", "app_module_disable", "app_goroutine_leaks", "app_routes"} {
		checkFalsef(t, app.MCP.HasTool(name), "SECURITY: dev or mutating tool %q registered", name)
	}
}

func TestLiveAdminIntrospectionRedactsSensitiveData(t *testing.T) {
	t.Setenv("GOFASTR_ENV", "production")
	app := NewApp(WithConfig(AppConfig{Name: "acme postgres://dbuser:s3cr3tPass@db.internal:5432/app?token=tok_live_999\r\ninjected"}), WithVerboseReadiness(), WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{}))
	app.RegisterModule(&modStub{name: "billing", manifest: ModuleManifest{Version: "1.0", Description: "sync Authorization: Bearer eyJhbGci.secret.sig api_key=sk_live_12345"}, init: noopInit})
	app.RegisterReadiness("primary-db", func(context.Context) error { return errors.New("dial tcp: password=supersecret_db_pwd") })
	mustInit(t, app)
	admin := liveAdminCtx()
	leaks := []string{"s3cr3tPass", "tok_live_999", "eyJhbGci.secret.sig", "sk_live_12345", "supersecret_db_pwd", "\r\n"}
	for _, section := range []string{"runtime", "config", "modules", "readiness"} {
		rec := wantLiveGET(t, app, DefaultLiveAdminIntrospectionPath+"/"+section, admin, http.StatusOK)
		assertNoLeaks(t, "HTTP "+section, rec.Body.String(), leaks)
		assertNoLeaks(t, "MCP "+section, string(mustMarshalJSON(t, callLiveSection(t, app, admin, section))), leaks)
	}
	assertCustomLiveRedactors(t, admin)
}

func assertCustomLiveRedactors(t *testing.T, admin context.Context) {
	t.Helper()
	call := func(cfg LiveAdminIntrospectionConfig, opts ...AppOption) map[string]any {
		return callLiveSection(t, prodLiveApp(t, cfg, opts...), admin, "config")
	}
	m := call(LiveAdminIntrospectionConfig{Redact: func(string, map[string]any) map[string]any { panic("redactor boom") }}, WithConfig(AppConfig{Name: "acme-sensitive"}))
	wantFalsef(t, m["redacted"] != true || m["status"] != "redaction_failed", "panicking redactor: %#v", m)
	wantNoMapKey(t, m, "name")
	wantAnyEq(t, call(LiveAdminIntrospectionConfig{Redact: func(_ string, p map[string]any) map[string]any { p["name"] = "masked"; return p }}, WithConfig(AppConfig{Name: "acme-custom"}))["name"], "masked")
	nilMap := call(LiveAdminIntrospectionConfig{Redact: func(string, map[string]any) map[string]any { return nil }})
	wantFalsef(t, nilMap == nil || len(nilMap) != 0, "nil redactor = %#v", nilMap)
	wantAnyEq(t, call(LiveAdminIntrospectionConfig{Redact: func(string, map[string]any) map[string]any { return map[string]any{"bad": make(chan int)} }})["status"], "redaction_failed")
}

func TestLiveAdminIntrospectionAuditsToLogDBAndHook(t *testing.T) {
	t.Setenv("GOFASTR_ENV", "production")
	recLog, db := &liveAuditLogRecorder{}, sqltest.OpenMemory(t)
	var sink liveAuditSink
	app := NewApp(WithDB(db), WithLogger(slog.New(recLog)), WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{Audit: sink.record}))
	app.WithAuditLog(AuditConfig{Actor: func(ctx context.Context) string {
		if id := access.UserID(ctx); id != "" {
			return "audit:" + id
		}
		return ""
	}})
	mustInit(t, app)
	admin, member := liveUserCtx("admin-42", "admin"), liveUserCtx("member-7", "member")
	getLive(app, DefaultLiveAdminIntrospectionPath, context.Background())
	getLive(app, DefaultLiveAdminIntrospectionPath+"/config", admin)
	_ = callLiveErr(app, member, "config")
	wantTruef(t, toolListedFor(app, admin, LiveAdminIntrospectionToolName), "admin did not discover %s", LiveAdminIntrospectionToolName)
	mustf(t, callLiveErr(app, admin, "runtime"), "MCP runtime")
	wantErr(t, callLiveErr(app, admin, "bogus"), "MCP bogus section must fail")
	assertHookedLiveAuditEvents(t, sink.snapshot())
	assertLiveAuditDBRows(t, db)
	assertLiveAuditStructuredLogs(t, recLog.snapshot())
	assertLiveAuditEdgeHooks(t, admin, member)
}

func assertHookedLiveAuditEvents(t *testing.T, got []LiveAdminIntrospectionAuditEvent) {
	t.Helper()
	want := []LiveAdminIntrospectionAuditEvent{
		{Surface: "http", Action: "discover", ActorID: "", Allowed: false, Reason: "unauthenticated"},
		{Surface: "http", Action: "config", ActorID: "audit:admin-42", Allowed: true},
		{Surface: "mcp", Action: "call", ActorID: "audit:member-7", Allowed: false, Reason: "forbidden"},
		{Surface: "mcp", Action: "discover", ActorID: "audit:admin-42", Allowed: true},
		{Surface: "mcp", Action: "runtime", ActorID: "audit:admin-42", Allowed: true},
		{Surface: "mcp", Action: "invalid_args", ActorID: "audit:admin-42", Allowed: true, Reason: "invalid_args"},
	}
	wantEq(t, len(got), len(want))
	for i := range want {
		checkEq(t, got[i], want[i])
	}
}

func assertLiveAuditDBRows(t *testing.T, db *sql.DB) {
	t.Helper()
	wantEq(t, queryInt(t, db, `SELECT COUNT(*) FROM audit_log WHERE entity = 'live_introspection'`), 6)
	checkNotContains(t, privStr(t, db, `SELECT diff FROM audit_log WHERE entity = 'live_introspection' AND op = 'introspect_allow' LIMIT 1`), `"reason"`)
	checkContains(t, privStr(t, db, `SELECT diff FROM audit_log WHERE entity = 'live_introspection' AND op = 'introspect_deny' LIMIT 1`), `"reason"`)
}

func assertLiveAuditStructuredLogs(t *testing.T, logs []liveAuditLogRecord) {
	t.Helper()
	var sawAllow, sawDeny bool
	for _, entry := range logs {
		switch entry.msg {
		case "live admin introspection audit hook panicked":
			t.Fatalf("unexpected audit hook panic log: %+v", entry)
		case "live admin introspection access":
			checkEq(t, entry.level, slog.LevelInfo)
			if _, hasReason := entry.attrs["reason"]; hasReason && entry.attrs["action"] != "invalid_args" {
				t.Errorf("allow log unexpectedly carries reason: %+v", entry.attrs)
			}
			sawAllow = true
		case "live admin introspection denied":
			checkEq(t, entry.level, slog.LevelWarn)
			checkFalsef(t, entry.attrs["reason"] == "" || entry.attrs["reason"] == nil, "deny log missing reason: %+v", entry.attrs)
			sawDeny = true
		}
	}
	wantTruef(t, sawAllow && sawDeny, "expected both allow and deny audit logs, got sawAllow=%v sawDeny=%v", sawAllow, sawDeny)
}

func assertLiveAuditEdgeHooks(t *testing.T, admin, member context.Context) {
	t.Helper()
	nilHookLog, panicLog := &liveAuditLogRecorder{}, &liveAuditLogRecorder{}
	wantLiveGET(t, prodLiveApp(t, LiveAdminIntrospectionConfig{}, WithLogger(slog.New(nilHookLog))), DefaultLiveAdminIntrospectionPath, admin, http.StatusOK)
	for _, entry := range nilHookLog.snapshot() {
		wantFalsef(t, entry.msg == "live admin introspection audit hook panicked", "nil audit hook logged a panic: %+v", entry)
	}
	panicAuditApp := prodLiveApp(t, LiveAdminIntrospectionConfig{Audit: func(context.Context, LiveAdminIntrospectionAuditEvent) { panic("audit sink down") }}, WithLogger(slog.New(panicLog)))
	wantLiveGET(t, panicAuditApp, DefaultLiveAdminIntrospectionPath, member, http.StatusForbidden)
	wantLiveGET(t, panicAuditApp, DefaultLiveAdminIntrospectionPath, admin, http.StatusOK)
	wantTruef(t, slices.ContainsFunc(panicLog.snapshot(), func(e liveAuditLogRecord) bool {
		return e.msg == "live admin introspection audit hook panicked" && e.attrs["panic"] == "audit sink down"
	}), "expected panicking audit hook log, got %+v", panicLog.snapshot())
}

func TestLiveAdminIntrospectionDisableHTTPAndListingHints(t *testing.T) {
	warnLog := &liveAuditLogRecorder{}
	app := prodLiveApp(t, LiveAdminIntrospectionConfig{DisableHTTP: true}, WithLogger(slog.New(warnLog)))
	wantTruef(t, slices.ContainsFunc(warnLog.snapshot(), func(e liveAuditLogRecord) bool { return strings.Contains(e.msg, "DisableHTTP") }), "expected DisableHTTP startup warning")
	admin := liveAdminCtx()
	wantLiveGET(t, app, DefaultLiveAdminIntrospectionPath, admin, http.StatusNotFound)
	tools := mustVal(app.MCP.ListToolsFor(admin))(t)
	wantFalsef(t, len(tools) != 1 || tools[0].Name != LiveAdminIntrospectionToolName, "tools = %v", tools)
	wantEq(t, hintString(tools[0].Annotations), "readOnly=true destructive=false idempotent=true openWorld=false")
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
	scrubbed := out["items"].([]any)[7].(string)
	wantFalsef(t, strings.ContainsAny(scrubbed, "\r\n"), "control bytes survived: %q", scrubbed)
	assertNoLeaks(t, "redactDiagnosticMap", string(mustMarshalJSON(t, out)), []string{
		"hunter2", "cs_999", "ak_secret", "tok_abc", "dXNlcjpwYXNz", "secret123", "MIIE",
		"mysecret", "json_secret", "json_key", "quoted_tok", "spaced_val", "secret_tail", "single_val", "pass_tail",
		"rt_live_111", "ph_live_222", "tail_secret", "only_one", "sess_live_123", "set_live_456", "sess_123",
	})
}

func TestLiveAdminIntrospectionDecodedControlBytesAndMultiCookie(t *testing.T) {
	t.Setenv("GOFASTR_ENV", "production")
	app := NewApp(WithConfig(AppConfig{Name: "before\r\nafter"}), WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{}))
	app.RegisterModule(&modStub{
		name:     "web",
		manifest: ModuleManifest{Version: "1.0", Description: "Cookie: theme=dark; session=sess_live_987 password=\"spaced pass\""}, // not-a-secret: synthetic redaction test fixture
		init:     noopInit,
	})
	mustInit(t, app)
	admin := liveAdminCtx()
	cfgRec := wantLiveGET(t, app, DefaultLiveAdminIntrospectionPath+"/config", admin, http.StatusOK)
	checkFalsef(t, strings.ContainsAny(decodeJSON[struct{ Name string }](t, cfgRec).Name, "\r\n"), "HTTP config retained control bytes")
	checkFalsef(t, strings.ContainsAny(callLiveSection(t, app, admin, "config")["name"].(string), "\r\n"), "MCP config retained control bytes")
	rec := wantLiveGET(t, app, DefaultLiveAdminIntrospectionPath+"/modules", admin, http.StatusOK)
	httpDesc := decodeJSON[struct {
		Modules []struct{ Description string }
	}](t, rec).Modules[0].Description
	mcpDesc := callLiveSection(t, app, admin, "modules")["modules"].([]map[string]any)[0]["description"].(string)
	for label, desc := range map[string]string{"HTTP": httpDesc, "MCP": mcpDesc} {
		checkFalsef(t, strings.ContainsAny(desc, "\r\n"), "SECURITY: %s description retained control bytes: %q", label, desc)
		assertNoLeaks(t, label, desc, []string{"sess_live_987", "spaced", "pass"})
	}
}

func TestLiveAdminIntrospectionDeciderPanicAuditsAuthorizationUnavailable(t *testing.T) {
	var sink liveAuditSink
	app := prodLiveApp(t, LiveAdminIntrospectionConfig{Audit: sink.record})
	panicking := access.WithDecider(liveAdminCtx(), func(context.Context, []string, access.Permission, access.Ref) access.Decision {
		panic("decider store down")
	})
	wantLiveGET(t, app, DefaultLiveAdminIntrospectionPath, panicking, http.StatusForbidden)
	wantErr(t, callLiveErr(app, panicking, "config"), "MCP panicking decider must be refused")
	got := sink.snapshot()
	wantEq(t, len(got), 2)
	for _, ev := range got {
		checkFalsef(t, ev.Allowed || ev.Reason != "authorization_unavailable", "event = %+v", ev)
	}
}

func TestLiveAdminIntrospectionCollisionAndInitRetry(t *testing.T) {
	t.Run("dev entity collision fails InitPlugins instead of silently skipping", func(t *testing.T) {
		setDevEnv(t)
		app := NewApp(WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{}))
		app.devEntityMCPTools.Store(LiveAdminIntrospectionToolName, struct{}{})
		must(t, app.MCP.RegisterTool(LiveAdminIntrospectionToolName, "entity tool", nil, answerWith(nil, nil)))
		wantErrContains(t, app.InitPlugins(), "already registered")
	})
	t.Run("retry succeeds after earlier RegisterApp failure", func(t *testing.T) {
		t.Setenv("GOFASTR_ENV", "production")
		app := NewApp(
			WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{}),
			WithMCPApp(mcp.AppConfig{Name: "widget", Description: "Widget", ResourceURI: "ui://widget/app", HTML: "<p>hi</p>", Handler: noopTool}),
		)
		must(t, app.MCP.RegisterTool("widget", "conflict", nil, answerWith(nil, nil)))
		wantErr(t, app.InitPlugins(), "first InitPlugins must fail on widget collision")
		app.MCP.UnregisterTool("widget")
		mustInit(t, app)
		wantTruef(t, app.MCP.HasTool(LiveAdminIntrospectionToolName), "%s missing after InitPlugins retry", LiveAdminIntrospectionToolName)
	})
}

func TestLiveAdminIntrospectionUnregisterNotificationNotAuditedAsDiscover(t *testing.T) {
	var sink liveAuditSink
	app := prodLiveApp(t, LiveAdminIntrospectionConfig{Audit: sink.record}, WithMCP())
	streamCtx, cancel := context.WithCancel(liveAdminCtx())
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
	wantEq(t, len(sink.snapshot()), 0, "UnregisterTool notification audit events")
}
