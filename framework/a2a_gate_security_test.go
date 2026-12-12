package framework

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/a2a"
	"github.com/DonaldMurillo/gofastr/core/mcp"
)

// Property: a derived entity.* A2A skill checks ListToolsFor before reporting
// available operations, so a caller refused by WithMCPGate never sees the
// entity's operation list, and operations hidden by SetCallGate or a per-tool
// gate never appear in rejection messages.
func TestA2AGatedSkillHidesOperations(t *testing.T) {
	t.Run("server MCP gate hides operations on bad or missing op", testA2AServerMCPGateHidesOps)
	t.Run("call gate hides disabled operation from error list", testA2ACallGateHidesOps)
	t.Run("per-tool gate hides forbidden operation from error list", testA2AToolGateHidesOps)
}

func testA2AServerMCPGateHidesOps(t *testing.T) {
	env := newA2ATestEnv(t, A2AConfig{Skills: []a2a.Skill{a2aEchoSkill()}}, WithMCPGate(a2aAdminOnlyGate))
	for _, tc := range []struct {
		name, payload string
	}{
		{"unknown operation", a2aSendMessage("bogus", map[string]any{})},
		{"missing operation", `{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{"message":{"role":"ROLE_USER","metadata":{"skill":"entity.notes"},"parts":[{"text":"hi"}]}}}`},
	} {
		code, body := env.a2aRequest(t, "tok-alice", tc.payload)
		if code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", tc.name, code, body)
		}
		if strings.Contains(string(body), "operations:") || strings.Contains(string(body), "delete") {
			t.Errorf("SECURITY: [disclosure] %s leaked gated entity operations to refused caller: %s", tc.name, body)
		}
		if !strings.Contains(string(body), "mcp is admin-only") {
			t.Errorf("%s: want gate error, got %s", tc.name, body)
		}
	}
}

func testA2ACallGateHidesOps(t *testing.T) {
	env := newA2ATestEnv(t, A2AConfig{Skills: []a2a.Skill{a2aEchoSkill()}})
	env.app.MCP.SetCallGate(func(name string) error {
		if name == "notes_delete" {
			return errors.New("module disabled")
		}
		return nil
	})
	t.Cleanup(func() { env.app.MCP.SetCallGate(nil) })

	_, body := env.a2aRequest(t, "tok-alice", a2aSendMessage("bogus", map[string]any{}))
	if strings.Contains(string(body), "delete") {
		t.Errorf("SECURITY: [disclosure] disabled operation leaked in rejection: %s", body)
	}
	if !strings.Contains(string(body), "list") {
		t.Errorf("control: allowed operations missing from rejection: %s", body)
	}
}

func testA2AToolGateHidesOps(t *testing.T) {
	env := newA2ATestEnv(t, A2AConfig{Skills: []a2a.Skill{a2aEchoSkill()}})
	env.app.MCP.UnregisterTool("notes_delete")
	if err := env.app.MCP.RegisterTool("notes_delete", "delete note", map[string]any{"type": "object"},
		func(context.Context, map[string]any) (any, error) { return nil, nil },
		mcp.WithToolGate(a2aAdminOnlyGate),
	); err != nil {
		t.Fatal(err)
	}
	_, body := env.a2aRequest(t, "tok-alice", a2aSendMessage("bogus", map[string]any{}))
	if strings.Contains(string(body), "delete") {
		t.Errorf("SECURITY: [disclosure] per-tool gated operation leaked to alice: %s", body)
	}
	_, bobBody := env.a2aRequest(t, "tok-bob", a2aSendMessage("bogus", map[string]any{}))
	if !strings.Contains(string(bobBody), "delete") {
		t.Errorf("control: admin bob should still see allowed delete op: %s", bobBody)
	}
}
