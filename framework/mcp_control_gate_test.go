package framework

import (
	"context"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
)

func TestExplicitControlGateInDev(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ENV", "development")
	t.Setenv("GOFASTR_DEV_MCP", "")

	app := NewApp(WithMCPControlGate(MCPRequireRole("ops")))
	app.RegisterModule(&modStub{name: "reports", manifest: ModuleManifest{}, init: noopInit})
	if err := app.InitPlugins(); err != nil {
		t.Fatalf("InitPlugins: %v", err)
	}

	anon := context.Background()
	member := handler.SetUser(anon, debugRoleUser{roles: []string{"member"}})
	ops := handler.SetUser(anon, debugRoleUser{roles: []string{"ops"}})

	for label, ctx := range map[string]context.Context{"anon": anon, "member": member} {
		if toolListedFor(app, ctx, "app_module_disable") {
			t.Errorf("SECURITY: [authz] %s listed app_module_disable under explicit WithMCPControlGate(ops) in dev", label)
		}
		if _, err := app.MCP.CallTool(ctx, "app_module_disable", map[string]any{"name": "reports"}); err == nil {
			t.Errorf("SECURITY: [authz] %s called app_module_disable under explicit WithMCPControlGate(ops) in dev", label)
		}
	}
	if !app.Modules().Enabled("reports") {
		t.Fatal("SECURITY: [authz] unauthorized call disabled reports despite WithMCPControlGate")
	}
	if _, err := app.MCP.CallTool(ops, "app_module_disable", map[string]any{"name": "reports"}); err != nil {
		t.Fatalf("ops caller refused under WithMCPControlGate(ops): %v", err)
	}
}

func TestLiveEnvironmentNeverImpliesMCP(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_DEV_MCP", "1")
	t.Setenv("GOFASTR_DEV_MCP_EXPOSE", "1")
	for _, env := range []string{"production", "prod", "live", "staging"} {
		t.Setenv("GOFASTR_ENV", env)
		app := NewApp()
		if err := app.InitPlugins(); err != nil {
			t.Fatal(err)
		}
		if app.mcpAutoMount || app.mcpControl || app.mcpIntrospection || app.routerHasMCPRoute() {
			t.Errorf("%s enabled development MCP", env)
		}
	}
}
