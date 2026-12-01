package mcpserver

import (
	"io"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/auth"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/multiplex"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
)

// Each MCP tool call is its own connection, but every call made with one
// token is that token's principal: a second call while the first call's
// turn runs is refused. The refusal says a turn is running without naming
// who holds it, so another token never learns the holder's JTI. The agent
// token's answer to a prompt raised in its own turn, from another call, is
// refused as self-approval, which another agent token's answer is not.
func TestHTTPToolCallsDispatchAsTokenPrincipal(t *testing.T) {
	url, enc, sess, _, mux := hangingHTTPMux(t)
	jti := ids.NewJTI()
	agent := func(c *auth.Claims) { c.IdentityClass = control.IdentityAgent }
	bearer := "Bearer " + mintHTTPScopeToken(t, enc, func(c *auth.Claims) { c.JTI = jti; agent(c) })
	other := "Bearer " + mintHTTPScopeToken(t, enc, nil)
	call := func(bearer string, id int) string {
		t.Helper()
		resp, err := postMCP(t.Context(), t, url, bearer, "mcp-1", callTool(id, "harness.run_agent_with_shell_access", map[string]any{
			"sessionId": string(sess), "prompt": "hi", "wait": "none",
		}))
		if err != nil {
			t.Fatalf("POST: %v", err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return string(b)
	}
	if got := call(bearer, 1); !strings.Contains(got, "Dispatched") {
		t.Fatalf("first call: %s", got)
	}
	defer func() {
		if resp, err := postMCP(t.Context(), t, url, bearer, "mcp-1", callTool(9, "harness.cancel_turn", map[string]any{"sessionId": string(sess)})); err == nil {
			_ = resp.Body.Close()
		}
	}()
	for name, b := range map[string]string{"the same token": bearer, "another token": other} {
		got := call(b, 2)
		if !strings.Contains(got, "another client is sending input") {
			t.Fatalf("second call from %s: %s, want a turn-in-progress refusal", name, got)
		}
		if strings.Contains(got, string(jti)) || strings.Contains(got, "cli_") {
			t.Fatalf("second call from %s: %s names who holds the turn", name, got)
		}
	}

	callID := ids.NewCallID()
	mux.Subscribe(sess, callID)
	defer mux.Unsubscribe(sess, callID)
	answer := func(bearer string) string {
		t.Helper()
		resp, err := postMCP(t.Context(), t, url, bearer, "mcp-1", callTool(3, "harness.answer_permission", map[string]any{
			"sessionId": string(sess), "callId": string(callID), "decision": "allow",
		}))
		if err != nil {
			t.Fatalf("POST: %v", err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return string(b)
	}
	if got := answer(bearer); !strings.Contains(got, multiplex.ErrAgentCannotSelfApprove.Error()) {
		t.Errorf("the agent token answering its own turn's prompt: %s, want self-approval refused", got)
	}
	if got := answer("Bearer " + mintHTTPScopeToken(t, enc, agent)); !strings.Contains(got, multiplex.ErrHumanAnswerRequired.Error()) {
		t.Errorf("another agent token answering: %s, want a human answer required", got)
	}
}
