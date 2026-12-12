package log

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

type roleUser struct{ roles []string }

func (u roleUser) GetRoles() []string { return u.roles }

func callLogTool(app *framework.App, ctx context.Context, name, args string) *mcp.RPCError {
	resp := app.MCP.HandleRequest(ctx, mcp.Request{
		JSONRPC: "2.0", ID: 1, Method: "tools/call",
		Params: json.RawMessage(`{"name":"` + name + `","arguments":` + args + `}`),
	})
	return resp.Error
}

// The log tools hand out every caller's request paths, remote IPs and
// request ids, and log_set_level changes what the app records. Any
// signed-in account passed their identity-only gate, and on an app with
// open sign-up that is anyone. They now need the admin role by default
// (2026-10-27 P22).
func TestLogToolsRequireAdmin(t *testing.T) {
	app, p := newLogMCPApp(t)
	before := p.level.Level()
	member := handler.SetUser(context.Background(), roleUser{roles: []string{"member"}})
	admin := handler.SetUser(context.Background(), roleUser{roles: []string{"admin"}})

	for _, tool := range []string{"log_recent", "log_filter", "log_metrics"} {
		if err := callLogTool(app, member, tool, `{}`); err == nil {
			t.Errorf("SECURITY: %s ran for a signed-in member", tool)
		}
		if err := callLogTool(app, admin, tool, `{}`); err != nil {
			t.Errorf("%s refused an admin: %v", tool, err)
		}
	}
	if err := callLogTool(app, member, "log_set_level", `{"level":"DEBUG"}`); err == nil {
		t.Error("SECURITY: log_set_level ran for a signed-in member")
	}
	if got := p.level.Level(); got != before {
		t.Fatalf("SECURITY: a member changed the level to %v", got)
	}
	if err := callLogTool(app, admin, "log_set_level", `{"level":"DEBUG"}`); err != nil {
		t.Errorf("log_set_level refused an admin: %v", err)
	}
}

// Config.MCPGate replaces the admin default for an app whose operators
// hold another role.
func TestLogMCPGateOverridesRole(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "")
	t.Setenv("GOFASTR_DEV_MCP", "0")
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "test"}))
	app.RegisterPlugin(New(Config{
		Sinks: []Sink{discardSink{}}, EnableMCP: true, AllowMCPMutation: true, Level: slog.LevelInfo,
		MCPGate: framework.MCPRequireRole("ops"),
	}))
	if err := app.InitPlugins(); err != nil {
		t.Fatalf("InitPlugins: %v", err)
	}
	admin := handler.SetUser(context.Background(), roleUser{roles: []string{"admin"}})
	ops := handler.SetUser(context.Background(), roleUser{roles: []string{"ops"}})
	for _, tool := range []string{"log_recent", "log_set_level"} {
		args := `{}`
		if tool == "log_set_level" {
			args = `{"level":"WARN"}`
		}
		if err := callLogTool(app, admin, tool, args); err == nil {
			t.Errorf("%s: the replaced admin default still admitted an admin", tool)
		}
		if err := callLogTool(app, ops, tool, args); err != nil {
			t.Errorf("%s refused ops under MCPGate: %v", tool, err)
		}
	}
}

// In the dev loop the read tools run ungated when `gofastr dev` is what
// turned MCP on. A host that enabled MCP itself and set MCPGate gets that
// gate in dev too: with AllowMCPMutation off, the dev-implied mutation
// flag used to skip the host's gate for every read tool.
func TestLogMCPGateHoldsInDev(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_DEV_MCP", "")
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "test"}))
	app.RegisterPlugin(New(Config{
		Sinks: []Sink{discardSink{}}, EnableMCP: true, Level: slog.LevelInfo,
		MCPGate: framework.MCPRequireRole("ops"),
	}))
	if err := app.InitPlugins(); err != nil {
		t.Fatalf("InitPlugins: %v", err)
	}
	member := handler.SetUser(context.Background(), roleUser{roles: []string{"member"}})
	ops := handler.SetUser(context.Background(), roleUser{roles: []string{"ops"}})
	for _, tool := range []string{"log_recent", "log_filter", "log_metrics"} {
		if err := callLogTool(app, member, tool, `{}`); err == nil {
			t.Errorf("SECURITY: %s skipped the host's MCPGate in dev", tool)
		}
		if err := callLogTool(app, ops, tool, `{}`); err != nil {
			t.Errorf("%s refused ops under MCPGate in dev: %v", tool, err)
		}
	}

	// When `gofastr dev` is what turned MCP on, the dev agent keeps
	// ungated reads whatever MCPGate says.
	implied := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "test"}))
	implied.RegisterPlugin(New(Config{
		Sinks: []Sink{discardSink{}}, Level: slog.LevelInfo,
		MCPGate: framework.MCPRequireRole("ops"),
	}))
	if err := implied.InitPlugins(); err != nil {
		t.Fatalf("InitPlugins (implied): %v", err)
	}
	if err := callLogTool(implied, context.Background(), "log_recent", `{}`); err != nil {
		t.Errorf("dev-implied log_recent refused the dev agent: %v", err)
	}
}

// The log tools read every tenant's requests and mutate the process-wide
// log level, so a tenant-scoped admin must be refused by the default gate.
func TestLogMCPToolsRefuseTenantAdmin(t *testing.T) {
	app, p := newLogMCPApp(t)
	before := p.level.Level()

	platformAdmin := handler.SetUser(context.Background(), roleUser{roles: []string{"admin"}})
	tenantAdmin := tenant.SetTenantID(platformAdmin, "acme")

	for _, tc := range []struct {
		tool string
		args string
	}{
		{"log_recent", `{}`},
		{"log_filter", `{}`},
		{"log_metrics", `{}`},
		{"log_set_level", `{"level":"DEBUG"}`},
	} {
		if err := callLogTool(app, tenantAdmin, tc.tool, tc.args); err == nil {
			t.Errorf("SECURITY: %s allowed a tenant-scoped admin", tc.tool)
		}
		if err := callLogTool(app, platformAdmin, tc.tool, tc.args); err != nil {
			t.Errorf("%s refused platform admin: %v", tc.tool, err)
		}
	}
	if got := p.level.Level(); got != slog.LevelDebug {
		t.Fatalf("platform admin did not change level; got %v (before %v)", got, before)
	}
}

// An app that enabled MCP explicitly keeps the default admin gate on read
// tools even under dev when AllowMCPMutation is false.
func TestExplicitReadToolsStayGatedInDev(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_DEV_MCP", "")
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "test"}))
	app.RegisterPlugin(New(Config{
		Sinks:     []Sink{discardSink{}},
		EnableMCP: true,
		Level:     slog.LevelInfo,
	}))
	if err := app.InitPlugins(); err != nil {
		t.Fatalf("InitPlugins: %v", err)
	}

	anon := context.Background()
	member := handler.SetUser(anon, roleUser{roles: []string{"member"}})
	admin := handler.SetUser(anon, roleUser{roles: []string{"admin"}})

	for _, tool := range []string{"log_recent", "log_filter", "log_metrics"} {
		if err := callLogTool(app, anon, tool, `{}`); err == nil {
			t.Errorf("SECURITY: %s ran unauthenticated under dev despite explicit EnableMCP", tool)
		}
		if err := callLogTool(app, member, tool, `{}`); err == nil {
			t.Errorf("SECURITY: %s ran for non-admin member under dev despite explicit EnableMCP", tool)
		}
		if err := callLogTool(app, admin, tool, `{}`); err != nil {
			t.Errorf("%s refused admin under dev: %v", tool, err)
		}
	}

	// When dev is what turned MCP on, UnregisterDevImpliedTools withdraws
	// every dev-implied log tool as one set (including log_metrics).
	implied := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "test"}))
	implied.RegisterPlugin(New(Config{
		Sinks: []Sink{discardSink{}},
		Level: slog.LevelInfo,
	}))
	if err := implied.InitPlugins(); err != nil {
		t.Fatalf("InitPlugins (implied): %v", err)
	}
	implied.MCP.UnregisterDevImpliedTools()
	assertDevImpliedLogToolsWithdrawn(t, implied)
}

func assertDevImpliedLogToolsWithdrawn(t *testing.T, app *framework.App) {
	t.Helper()
	anon := context.Background()
	resp := app.MCP.HandleRequest(anon, mcp.Request{JSONRPC: "2.0", ID: 1, Method: "tools/list"})
	if resp.Error != nil {
		t.Fatalf("tools/list: %v", resp.Error)
	}
	raw, err := json.Marshal(resp.Result)
	if err != nil {
		t.Fatalf("marshal tools/list: %v", err)
	}
	var list struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("unmarshal tools/list: %v", err)
	}
	forbidden := map[string]bool{"log_recent": true, "log_filter": true, "log_metrics": true, "log_set_level": true}
	for _, tool := range list.Tools {
		if forbidden[tool.Name] {
			t.Errorf("SECURITY: %s stayed listed after UnregisterDevImpliedTools", tool.Name)
		}
	}
	if err := callLogTool(app, anon, "log_metrics", `{}`); err == nil {
		t.Errorf("SECURITY: log_metrics answered unauthenticated tools/call after UnregisterDevImpliedTools")
	}
}
