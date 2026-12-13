package acp_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/acp"
)

// Property: embedder errors from Options.Authenticate and wrapped
// ErrSessionNotFound errors from SessionLoader.LoadSession never leak raw
// internal error text over the wire, matching NewSession, LoadSession (other
// errors) and Prompt.
func TestACPEmbedderErrorsStayInside(t *testing.T) {
	const secret = "dial tcp 10.0.0.7:5432: password=hunter2"

	t.Run("authenticate hides backend error", func(t *testing.T) {
		opts := &acp.Options{
			AuthMethods: []acp.AuthMethod{{ID: "oidc", Name: "OIDC"}},
			Authenticate: func(context.Context, string) error {
				return errors.New(secret)
			},
		}
		d := startDialog(t, &fakeAgent{}, opts)
		d.initialize()
		d.request(2, "authenticate", map[string]any{"methodId": "oidc"})
		e := respError(t, d.untilResponseID(2))
		if e["code"] != float64(acp.ErrAuthRequired) {
			t.Fatalf("code = %v, want %d", e["code"], acp.ErrAuthRequired)
		}
		if msg, _ := e["message"].(string); strings.Contains(msg, "hunter2") || strings.Contains(msg, "10.0.0.7") {
			t.Errorf("SECURITY: [acp-error-leak] authenticate leaked internal error text to unauthenticated client: %q", msg)
		}
	})

	t.Run("session/load wrapped ErrSessionNotFound hides internal detail", func(t *testing.T) {
		agent := &fakeLoadingAgent{
			loadFn: func(context.Context, string, string, *acp.Client) (acp.Session, error) {
				return nil, fmt.Errorf("%s: %w", secret, acp.ErrSessionNotFound)
			},
		}
		d := startDialog(t, agent, nil)
		d.initialize()
		d.request(3, "session/load", map[string]any{"sessionId": "ghost", "cwd": "/tmp/p", "mcpServers": []any{}})
		e := respError(t, d.untilResponseID(3))
		if e["code"] != float64(acp.ErrResourceNotFound) {
			t.Fatalf("code = %v, want %d", e["code"], acp.ErrResourceNotFound)
		}
		if msg, _ := e["message"].(string); strings.Contains(msg, "hunter2") || strings.Contains(msg, "10.0.0.7") {
			t.Errorf("SECURITY: [acp-error-leak] session/load leaked wrapped ErrSessionNotFound detail: %q", msg)
		}
	})
}
