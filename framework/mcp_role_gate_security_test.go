package framework

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/framework/access"
)

// denyAll is a Decider that refuses every check, the one an operator
// installs to lock a caller out.
func denyAll(context.Context, []string, access.Permission, access.Ref) access.Decision {
	return access.DecisionDeny
}

func controlApp(t *testing.T, opts ...AppOption) *App {
	t.Helper()
	app := NewApp(append([]AppOption{WithMCPControl()}, opts...)...)
	app.RegisterModule(&modStub{name: "reports", manifest: ModuleManifest{}, init: noopInit})
	if err := app.InitPlugins(); err != nil {
		t.Fatalf("InitPlugins: %v", err)
	}
	return app
}

func toolListedFor(app *App, ctx context.Context, name string) bool {
	resp := app.MCP.HandleRequest(ctx, mcp.Request{JSONRPC: "2.0", ID: 1, Method: "tools/list"})
	blob, _ := json.Marshal(resp.Result)
	return strings.Contains(string(blob), `"`+name+`"`)
}

// app_module_disable turns a module off for every user, and on an app with
// open sign-up any account could call it: the gate asked for an identity
// alone. It now needs the admin role, the same default /.debug uses, and a
// signed-in member neither calls nor sees it (2026-10-27 P26).
func TestControlToolsRequireAdmin(t *testing.T) {
	app := controlApp(t)
	bg := context.Background()
	member := handler.SetUser(bg, debugRoleUser{roles: []string{"member"}})
	viaAccess := access.WithRoles(handler.SetUser(bg, "u-9"), []string{"admin"})

	for _, tool := range []string{"app_module_disable", "app_module_enable"} {
		if _, err := app.MCP.CallTool(member, tool, map[string]any{"name": "reports"}); err == nil {
			t.Errorf("SECURITY: %s ran for a signed-in member", tool)
		}
	}
	if !app.Modules().Enabled("reports") {
		t.Fatal("SECURITY: a member's call disabled the module")
	}
	if toolListedFor(app, member, "app_module_disable") {
		t.Error("app_module_disable listed to a member")
	}

	if _, err := app.MCP.CallTool(viaAccess, "app_module_disable", map[string]any{"name": "reports"}); err != nil {
		t.Fatalf("admin via access roles: %v", err)
	}
	if app.Modules().Enabled("reports") {
		t.Fatal("admin's disable did not land")
	}
	if !toolListedFor(app, viaAccess, "app_module_disable") {
		t.Error("app_module_disable hidden from an admin")
	}
}

// WithMCPControlGate replaces the admin default, for an app whose operators
// hold another role.
func TestMCPControlGateOverridesRole(t *testing.T) {
	ops := MCPRequireRole("ops")
	app := controlApp(t, WithMCPControlGate(ops))
	bg := context.Background()
	admin := handler.SetUser(bg, debugRoleUser{roles: []string{"admin"}})
	operator := handler.SetUser(bg, debugRoleUser{roles: []string{"ops"}})

	if _, err := app.MCP.CallTool(admin, "app_module_disable", map[string]any{"name": "reports"}); err == nil {
		t.Error("the replaced admin default still admitted an admin")
	}
	if _, err := app.MCP.CallTool(operator, "app_module_disable", map[string]any{"name": "reports"}); err != nil {
		t.Fatalf("ops caller under WithMCPControlGate(ops): %v", err)
	}
}

// A Decider that answers DecisionDeny binds every gate (access.Decider's
// contract). The framework's MCP gates asked only for an identity and a
// role, so an operator's deny never reached them, and /.debug skipped it
// on both branches (2026-10-27 P22, P27).
func TestMCPGatesHonorDeciderDeny(t *testing.T) {
	admin := handler.SetUser(context.Background(), debugRoleUser{roles: []string{"admin"}})
	denied := access.WithDecider(admin, denyAll)

	for name, gate := range map[string]func(context.Context) error{
		"MCPRequireUser": MCPRequireUser(),
		"MCPRequireRole": MCPRequireRole("admin"),
	} {
		if err := gate(admin); err != nil {
			t.Errorf("%s refused an admin with no decider: %v", name, err)
		}
		if err := gate(denied); err == nil {
			t.Errorf("SECURITY: %s passed a caller the decider denied", name)
		}
		abstain := access.WithDecider(admin, func(context.Context, []string, access.Permission, access.Ref) access.Decision {
			return access.DecisionAbstain
		})
		if err := gate(abstain); err != nil {
			t.Errorf("%s refused on an abstaining decider: %v", name, err)
		}
	}

	app := NewApp()
	app.registerDebugEndpoints()
	if got := debugStatus(app, "/.debug/stats", denied); got != http.StatusForbidden {
		t.Errorf("/.debug/stats for a denied admin = %d, want 403", got)
	}
	custom := NewApp(WithDebugAuthorize(func(context.Context) bool { return true }))
	custom.registerDebugEndpoints()
	if got := debugStatus(custom, "/.debug/stats", denied); got != http.StatusForbidden {
		t.Errorf("/.debug/stats under WithDebugAuthorize for a denied caller = %d, want 403", got)
	}
}

// The role gate passes the caller's roles to the decider, so a rule keyed
// on a role works.
func TestMCPRequireRolePassesRoles(t *testing.T) {
	var seen []string
	ctx := access.WithDecider(handler.SetUser(context.Background(), debugRoleUser{roles: []string{"admin"}}),
		func(_ context.Context, roles []string, capability access.Permission, ref access.Ref) access.Decision {
			seen = roles
			if capability != access.RoleGateCapability || ref != (access.Ref{}) {
				return access.DecisionDeny
			}
			return access.DecisionAbstain
		})
	if err := MCPRequireRole("admin")(ctx); err != nil {
		t.Fatalf("MCPRequireRole: %v", err)
	}
	if len(seen) != 1 || seen[0] != "admin" {
		t.Errorf("decider saw roles %v, want [admin]", seen)
	}
	if err := MCPRequireRole("admin")(handler.SetUser(context.Background(), debugRoleUser{roles: []string{"member"}})); !errors.Is(err, errRoleRequired) {
		t.Errorf("member refused with %v, want errRoleRequired", err)
	}
}

type failingModuleStore struct{ err error }

func (f failingModuleStore) Load(context.Context) (map[string]bool, error) {
	return map[string]bool{}, nil
}

func (f failingModuleStore) SetEnabled(context.Context, string, bool) error { return f.err }

func assertDevControlWithdrawn(t *testing.T, barBeforeInit bool) {
	t.Helper()
	app := NewApp()
	app.RegisterModule(&modStub{name: "reports", manifest: ModuleManifest{}, init: noopInit})
	if barBeforeInit {
		app.MCP.UnregisterDevImpliedTools()
	}
	if err := app.InitPlugins(); err != nil {
		t.Fatalf("InitPlugins: %v", err)
	}
	if !barBeforeInit {
		app.MCP.UnregisterDevImpliedTools()
	}
	for _, tool := range []string{"app_module_disable", "app_module_enable"} {
		if app.MCP.HasTool(tool) {
			t.Errorf("SECURITY: [authz] dev-implied control tool %s survived UnregisterDevImpliedTools", tool)
		}
		if _, err := app.MCP.CallTool(context.Background(), tool, map[string]any{"name": "reports"}); err == nil {
			t.Errorf("SECURITY: [authz] anonymous caller invoked %s after UnregisterDevImpliedTools", tool)
		}
	}
}

// Property: dev-implied control tools carry mcp.WithDevImplied so
// UnregisterDevImpliedTools withdraws them and bars late registration,
// while an explicit WithMCPControl stays registered behind its gate.
func TestDevControlWithdrawnAsDevImplied(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ENV", "development")
	t.Setenv("GOFASTR_DEV_MCP", "")

	t.Run("after-init", func(t *testing.T) { assertDevControlWithdrawn(t, false) })
	t.Run("before-init", func(t *testing.T) { assertDevControlWithdrawn(t, true) })

	explicit := NewApp(WithMCPControl())
	if err := explicit.InitPlugins(); err != nil {
		t.Fatalf("InitPlugins: %v", err)
	}
	explicit.MCP.UnregisterDevImpliedTools()
	if !explicit.MCP.HasTool("app_module_disable") {
		t.Error("explicit WithMCPControl tool was withdrawn by UnregisterDevImpliedTools")
	}
}

// Property: app_module_enable and app_module_disable keep caller-argument
// refusals as -32602 RPC errors and redact store persistence failures to the
// generic -32603 internal tool error without echoing driver/secret text.
func TestControlStoreErrorNotLeaked(t *testing.T) {
	const secret = "pq: password authentication failed for user app on /srv/prod.db"
	app := controlApp(t)
	app.Modules().store = failingModuleStore{err: errors.New(secret)}

	for _, tool := range []string{"app_module_disable", "app_module_enable"} {
		params, _ := json.Marshal(map[string]any{"name": tool, "arguments": map[string]any{"name": "reports"}})
		resp := app.MCP.HandleRequest(mcpCallerCtx(), mcp.Request{
			JSONRPC: "2.0", ID: 1, Method: "tools/call", Params: params,
		})
		if resp.Error == nil {
			t.Fatalf("%s unexpectedly succeeded against a failing store", tool)
		}
		if strings.Contains(resp.Error.Message, secret) || strings.Contains(resp.Error.Message, "password") {
			t.Errorf("SECURITY: [err-leak] %s leaked store error text over JSON-RPC: %q", tool, resp.Error.Message)
		}
		if resp.Error.Code != mcp.ErrInternalError {
			t.Errorf("%s store failure code = %d, want %d (internal error)", tool, resp.Error.Code, mcp.ErrInternalError)
		}
	}

	params, _ := json.Marshal(map[string]any{"name": "app_module_enable", "arguments": map[string]any{"name": "ghost"}})
	resp := app.MCP.HandleRequest(mcpCallerCtx(), mcp.Request{
		JSONRPC: "2.0", ID: 2, Method: "tools/call", Params: params,
	})
	if resp.Error == nil || resp.Error.Code != mcp.ErrInvalidParams || !strings.Contains(resp.Error.Message, "not registered") {
		t.Fatalf("unknown module refusal = %+v, want -32602 naming not registered", resp.Error)
	}
}
