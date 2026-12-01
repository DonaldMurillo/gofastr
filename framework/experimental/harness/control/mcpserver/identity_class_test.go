package mcpserver

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/auth"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
)

// A tool call over HTTP runs as the verified token's identity class, as
// REST and ws do, whatever class the parent Server was built with.
func TestHTTPToolCallsRunAsTokenClass(t *testing.T) {
	for _, tc := range []struct {
		server, token control.IdentityClass
		answered      bool
	}{
		{control.IdentityHuman, control.IdentityAgent, false},
		{control.IdentityAgent, control.IdentityHuman, true},
	} {
		t.Run(tc.token.String()+" token, "+tc.server.String()+" server", func(t *testing.T) {
			s, session, mux := newTestServer(t)
			s.IdentityClass = tc.server
			enc := auth.NewEncoder(mustTestSecret(t))
			srv := httptest.NewServer(NewHTTPHandler(s, enc, auth.NewRevocationList()))
			defer srv.Close()
			tok := mintHTTPScopeToken(t, enc, func(c *auth.Claims) { c.IdentityClass = tc.token })
			call := ids.NewCallID()
			answers := mux.Subscribe(session, call)
			defer mux.Unsubscribe(session, call)
			_, _, raw := callMCPTool(t, srv, tok, "harness.answer_permission",
				map[string]any{"sessionId": string(session), "callId": string(call), "decision": "allow"})
			select {
			case a := <-answers:
				if !tc.answered {
					t.Fatalf("a token of class %s answered a permission prompt as the server's %s class: %+v (%s)", tc.token, tc.server, a, raw)
				}
			default:
				if tc.answered {
					t.Fatalf("a token of class %s: its answer never reached the prompt: %s", tc.token, strings.TrimSpace(raw))
				}
			}
		})
	}
}
