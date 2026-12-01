package mcpserver

import (
	"io"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/auth"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
)

// Each MCP tool call is its own connection, but every call made with one
// token is that token's principal: a second call while the first call's
// turn runs is refused. The refusal says a turn is running without naming
// who holds it, so another token never learns the holder's JTI.
func TestHTTPToolCallsDispatchAsTokenPrincipal(t *testing.T) {
	url, enc, sess, _ := hangingHTTP(t)
	jti := ids.NewJTI()
	bearer := "Bearer " + mintHTTPScopeToken(t, enc, func(c *auth.Claims) { c.JTI = jti })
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
}
