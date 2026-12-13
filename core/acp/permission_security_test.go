package acp_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/acp"
)

// Property: a malformed session/request_permission answer — a null or
// empty result, anything that is neither OutcomeSelected with an
// OptionID nor OutcomeCancelled — is coerced to OutcomeCancelled, never
// returned as the zero Outcome with nil error. The client is the
// untrusted peer on this wire and the outcome is the agent-side
// authorization for the tool call being approved, so a malformed answer
// must read as "no approval" (protocol.go: RequestPermissionOutcome).
func TestRequestPermissionFailClosed(t *testing.T) {
	// Two malformed-answer shapes: result explicitly null (decode arm
	// skipped, len==0) and result {} (decode runs, unmarshals to zero).
	for _, shape := range []struct {
		name   string
		answer map[string]any
	}{
		{"null result", map[string]any{"jsonrpc": "2.0", "result": nil}},
		{"empty object result", map[string]any{"jsonrpc": "2.0", "result": map[string]any{}}},
		{"selected with no optionId", map[string]any{"jsonrpc": "2.0", "result": map[string]any{
			"outcome": "selected",
		}}},
		{"unknown outcome", map[string]any{"jsonrpc": "2.0", "result": map[string]any{
			"outcome": "defer",
		}}},
		// A JSON-RPC 2.0 response carries jsonrpc "2.0" (§5); an
		// approval without it is not a response, so it approves nothing.
		{"approval without jsonrpc", map[string]any{"result": map[string]any{
			"outcome": map[string]any{"outcome": "selected", "optionId": "allow-once"},
		}}},
		{"approval with jsonrpc 1.0", map[string]any{"jsonrpc": "1.0", "result": map[string]any{
			"outcome": map[string]any{"outcome": "selected", "optionId": "allow-once"},
		}}},
	} {
		t.Run(shape.name, func(t *testing.T) {
			outcomeCh := make(chan acp.RequestPermissionOutcome, 1)
			errCh := make(chan error, 1)
			agent := &fakeAgent{newFn: func(ctx context.Context, cwd string) (acp.Session, error) {
				return &fakeSession{id: "s1", promptFn: func(ctx context.Context, prompt []acp.ContentBlock, out *acp.Client) (string, error) {
					outcome, err := out.RequestPermission(ctx,
						acp.ToolCallUpdate{ToolCallID: "c1", Title: new("approve plan")},
						[]acp.PermissionOption{
							{OptionID: "allow-once", Name: "Allow once", Kind: acp.PermissionAllowOnce},
							{OptionID: "reject-once", Name: "Reject", Kind: acp.PermissionRejectOnce},
						})
					outcomeCh <- outcome
					errCh <- err
					return acp.StopEndTurn, nil
				}}, nil
			}}
			d := startDialog(t, agent, nil)
			id := d.newSession("/tmp/p")
			d.request(5, "session/prompt", map[string]any{
				"sessionId": id,
				"prompt":    []any{map[string]any{"type": "text", "text": "go"}},
			})

			ask := d.frame()
			if ask["method"] != "session/request_permission" {
				t.Fatalf("setup: first frame = %v, want session/request_permission", ask)
			}
			shape.answer["id"] = int(ask["id"].(float64))
			d.send(shape.answer)

			select {
			case got := <-outcomeCh:
				err := <-errCh
				if err == nil && got.Outcome != acp.OutcomeCancelled {
					t.Errorf("SECURITY: [acp-perm-failclosed] client answered %s and RequestPermission returned "+
						"{%+v} with nil error — the outcome MUST be cancelled or selected+optionId; the zero "+
						"Outcome is neither, so a malformed/unanswered approval flows on as if the user raised "+
						"no objection", shape.name, got)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("setup: permission outcome never delivered to the session")
			}
		})
	}
}

func TestPermissionErrorDataSettles(t *testing.T) {
	for _, data := range []any{map[string]any{"reason": "user"}, []any{"denied", 7}, "cancelled", nil} {
		t.Run(fmt.Sprint(data), func(t *testing.T) {
			done := make(chan error, 1)
			agent := &fakeAgent{newFn: func(context.Context, string) (acp.Session, error) {
				return &fakeSession{id: "s1", promptFn: func(ctx context.Context, _ []acp.ContentBlock, out *acp.Client) (string, error) {
					_, err := out.RequestPermission(ctx, acp.ToolCallUpdate{ToolCallID: "c1"}, nil)
					done <- err
					return acp.StopEndTurn, nil
				}}, nil
			}}
			d := startDialog(t, agent, nil)
			id := d.newSession("/tmp/p")
			d.request(5, "session/prompt", map[string]any{"sessionId": id, "prompt": []any{map[string]any{"type": "text", "text": "go"}}})
			ask := d.frame()
			if ask["method"] != "session/request_permission" {
				t.Fatalf("expected permission request, got %v", ask)
			}
			d.send(map[string]any{"jsonrpc": "2.0", "id": ask["id"], "error": map[string]any{"code": -32800, "message": "cancelled", "data": data}})
			select {
			case err := <-done:
				if err == nil || !strings.Contains(err.Error(), "error -32800: cancelled") {
					t.Fatalf("permission error = %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("permission error with data never settled")
			}
		})
	}
}

func runPermissionOptionCheck(t *testing.T, loadSurface bool, offered []acp.PermissionOption, reply string) acp.RequestPermissionOutcome {
	t.Helper()
	outcomeCh := make(chan acp.RequestPermissionOutcome, 1)
	errCh := make(chan error, 1)
	askPermission := func(ctx context.Context, out *acp.Client) {
		outcome, err := out.RequestPermission(ctx, acp.ToolCallUpdate{ToolCallID: "c1"}, offered)
		outcomeCh <- outcome
		errCh <- err
	}
	var d *dialog
	if loadSurface {
		agent := &fakeLoadingAgent{loadFn: func(ctx context.Context, id, _ string, out *acp.Client) (acp.Session, error) {
			askPermission(ctx, out)
			return &fakeSession{id: id}, nil
		}}
		d = startDialog(t, agent, nil)
		d.initialize()
		d.request(5, "session/load", map[string]any{"sessionId": "s1", "cwd": "/tmp/p", "mcpServers": []any{}})
	} else {
		agent := &fakeAgent{newFn: func(context.Context, string) (acp.Session, error) {
			return &fakeSession{id: "s1", promptFn: func(ctx context.Context, _ []acp.ContentBlock, out *acp.Client) (string, error) {
				askPermission(ctx, out)
				return acp.StopEndTurn, nil
			}}, nil
		}}
		d = startDialog(t, agent, nil)
		sid := d.newSession("/tmp/p")
		d.request(5, "session/prompt", map[string]any{
			"sessionId": sid,
			"prompt":    []any{map[string]any{"type": "text", "text": "go"}},
		})
	}
	ask := d.frame()
	if ask["method"] != "session/request_permission" {
		t.Fatalf("first frame = %v, want session/request_permission", ask)
	}
	d.send(map[string]any{
		"jsonrpc": "2.0",
		"id":      int(ask["id"].(float64)),
		"result":  map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": reply}},
	})
	select {
	case got := <-outcomeCh:
		if err := <-errCh; err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		return got
	case <-time.After(3 * time.Second):
		t.Fatal("permission outcome timed out")
		return acp.RequestPermissionOutcome{}
	}
}

// Property: Client.RequestPermission coerces a selected answer whose optionId
// was not in the offered PermissionOption list to OutcomeCancelled on both the
// session/prompt and session/load surfaces.
func TestPermissionRefusesUnofferedOption(t *testing.T) {
	allowOrReject := []acp.PermissionOption{
		{OptionID: "allow-once", Name: "Allow once", Kind: acp.PermissionAllowOnce},
		{OptionID: "reject-once", Name: "Reject", Kind: acp.PermissionRejectOnce},
	}
	cases := []struct {
		name    string
		offered []acp.PermissionOption
		reply   string
		want    string
	}{
		{"forged allow-always", allowOrReject, "allow-always", acp.OutcomeCancelled},
		{"forged allow-once against reject-only", allowOrReject[1:], "allow-once", acp.OutcomeCancelled},
		{"forged selection with no options", nil, "allow-once", acp.OutcomeCancelled},
		{"offered allow-once succeeds", allowOrReject, "allow-once", acp.OutcomeSelected},
	}
	for _, surface := range []struct {
		name string
		load bool
	}{{"prompt", false}, {"load", true}} {
		for _, tc := range cases {
			t.Run(surface.name+"/"+tc.name, func(t *testing.T) {
				got := runPermissionOptionCheck(t, surface.load, tc.offered, tc.reply)
				if got.Outcome != tc.want {
					t.Errorf("SECURITY: [acp-perm-option] forged optionId=%q returned %+v, want outcome=%q", tc.reply, got, tc.want)
				}
				if tc.want == acp.OutcomeCancelled && got.OptionID != "" {
					t.Errorf("cancelled outcome kept OptionID %q", got.OptionID)
				}
			})
		}
	}
}
