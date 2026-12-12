//go:build red

package framework

import (
	"context"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
)

// Open finding: an explicit WithMCPControlGate is silently dropped for
// dev-implied control tools under GOFASTR_DEV=1 when WithMCPControl() is not
// passed, because controlToolGate returns nil whenever devImplied is true.
//
// Conflicts with accepted decision dev-implied-ungated-bounded-by-bind in
// primitives/app/mcp/primitive.yml:
// "Dev-implied MCP tools carry no gate, and their exposure is bounded by
// withdrawing them on a non-loopback bind."
//
// Whether an explicit WithMCPControlGate should apply to dev-implied control
// tools or the accepted decision should stand as written is the owner's call.
func TestRedExplicitControlGateIgnoredInDev(t *testing.T) {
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
