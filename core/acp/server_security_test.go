package acp_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/acp"
)

func errCode(t *testing.T, f map[string]any) float64 {
	t.Helper()
	e, ok := f["error"].(map[string]any)
	if !ok {
		return 0
	}
	code, _ := e["code"].(float64)
	return code
}

func gatedAgent(minted, loaded *atomic.Int64) *fakeLoadingAgent {
	a := &fakeLoadingAgent{}
	a.newFn = func(context.Context, string) (acp.Session, error) {
		minted.Add(1)
		return &fakeSession{id: "sess_1"}, nil
	}
	a.loadFn = func(_ context.Context, id, _ string, _ *acp.Client) (acp.Session, error) {
		loaded.Add(1)
		return &fakeSession{id: id}, nil
	}
	return a
}

func checkSessionsRequireAuth(t *testing.T, attempt string) {
	var minted, loaded atomic.Int64
	opts := &acp.Options{
		AuthMethods:  []acp.AuthMethod{{ID: "agent-login", Name: "Agent login"}},
		Authenticate: func(context.Context, string) error { return errors.New("bad credentials") },
	}
	d := startDialog(t, gatedAgent(&minted, &loaded), opts)
	d.initialize()
	if attempt == "failed" {
		d.request(5, "authenticate", map[string]any{"methodId": "agent-login"})
		if got := errCode(t, d.untilResponseID(5)); got != acp.ErrAuthRequired {
			t.Fatalf("failed auth code = %v", got)
		}
	}
	d.request(6, "session/new", map[string]any{"cwd": "/tmp", "mcpServers": []any{}})
	d.request(7, "session/load", map[string]any{"sessionId": "sess_1", "cwd": "/tmp", "mcpServers": []any{}})
	d.request(8, "session/prompt", map[string]any{"sessionId": "sess_1", "prompt": []any{map[string]any{"type": "text", "text": "hi"}}})
	for _, id := range []int{6, 7, 8} {
		if got := errCode(t, d.untilResponseID(id)); got != acp.ErrAuthRequired {
			t.Errorf("req %d code = %v, want %d", id, got, acp.ErrAuthRequired)
		}
	}
	if minted.Load() != 0 || loaded.Load() != 0 {
		t.Errorf("embedder reached: new=%d load=%d", minted.Load(), loaded.Load())
	}
}

func TestSessionsRequireAuthenticate(t *testing.T) {
	for _, attempt := range []string{"skipped", "failed"} {
		t.Run(attempt, func(t *testing.T) { checkSessionsRequireAuth(t, attempt) })
	}
}

func TestSessionsOpenAfterAuthenticate(t *testing.T) {
	var minted, loaded atomic.Int64
	opts := &acp.Options{
		AuthMethods:  []acp.AuthMethod{{ID: "agent-login", Name: "Agent login"}},
		Authenticate: func(context.Context, string) error { return nil },
	}
	d := startDialog(t, gatedAgent(&minted, &loaded), opts)
	d.initialize()
	d.request(5, "authenticate", map[string]any{"methodId": "agent-login"})
	respResult(t, d.untilResponseID(5))
	d.request(6, "session/new", map[string]any{"cwd": "/tmp", "mcpServers": []any{}})
	if id := respResult(t, d.untilResponseID(6))["sessionId"]; id != "sess_1" {
		t.Errorf("sessionId = %v", id)
	}
	if id := startDialog(t, gatedAgent(&minted, &loaded), nil).newSession("/tmp"); id == "" {
		t.Error("unauthenticated open agent returned empty id")
	}
}

func TestAuthenticateRequiresReady(t *testing.T) {
	var called atomic.Bool
	opts := &acp.Options{
		AuthMethods:  []acp.AuthMethod{{ID: "agent-login", Name: "Agent login"}},
		Authenticate: func(context.Context, string) error { called.Store(true); return nil },
	}
	d := startDialog(t, &fakeAgent{}, opts)
	d.request(7, "authenticate", map[string]any{"methodId": "agent-login"})
	if f := d.untilResponseID(7); called.Load() || f["error"] == nil {
		t.Errorf("SECURITY: [acp-auth-ready] called=%v resp=%v", called.Load(), f)
	}
}

func checkCallbackPanicLogged(t *testing.T, operation string) {
	const attack = "private\nforged\x1b\u202e"
	file, err := os.CreateTemp(t.TempDir(), "panic-log")
	if err != nil {
		t.Fatal(err)
	}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(file, nil)))
	t.Cleanup(func() { slog.SetDefault(prev); _ = file.Close() })
	agent := &fakeLoadingAgent{
		fakeAgent: fakeAgent{newFn: func(context.Context, string) (acp.Session, error) {
			if operation == "session/new" {
				panic(attack)
			}
			return &fakeSession{id: "session-1", promptFn: func(context.Context, []acp.ContentBlock, *acp.Client) (string, error) { panic(attack) }}, nil
		}},
		loadFn: func(context.Context, string, string, *acp.Client) (acp.Session, error) { panic(attack) },
	}
	var options *acp.Options
	if operation == "authenticate" {
		options = &acp.Options{AuthMethods: []acp.AuthMethod{{ID: "login", Name: "Login"}}, Authenticate: func(context.Context, string) error { panic(attack) }}
	}
	d := startDialog(t, agent, options)
	params := map[string]any{"cwd": "/tmp", "sessionId": "session-1", "methodId": "login"}
	if operation == "session/prompt" {
		params["sessionId"] = d.newSession("/tmp")
		params["prompt"] = []any{map[string]any{"type": "text", "text": "go"}}
	} else {
		d.initialize()
	}
	d.request(7, operation, params)
	if resp := d.untilResponseID(7); resp["error"] == nil {
		t.Fatalf("panic returned success: %#v", resp)
	}
	data, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatalf("missing panic diagnostic: %q (%v)", data, err)
	}
	panicText, _ := record["panic"].(string)
	stack, _ := record["stack"].(string)
	if record["operation"] != operation || !strings.Contains(panicText, "private") ||
		strings.ContainsAny(panicText, "\n\x1b\u202e") || !strings.Contains(stack, "runtime/debug.Stack") {
		t.Fatalf("unsafe diagnostic: %#v", record)
	}
}

func TestCallbackPanicsAreLogged(t *testing.T) {
	for _, op := range []string{"authenticate", "session/new", "session/load", "session/prompt"} {
		t.Run(op, func(t *testing.T) { checkCallbackPanicLogged(t, op) })
	}
}

var goInternals = regexp.MustCompile(`Go struct|Go value|of type|wireRequest|sessionSetupParams|json: |cannot unmarshal`)

func TestDecodeErrorsNameNoGoTypes(t *testing.T) {
	d := startDialog(t, &fakeAgent{newFn: func(context.Context, string) (acp.Session, error) { return &fakeSession{id: "sess_phrase"}, nil }}, nil)
	d.initialize()
	d.send(json.RawMessage(`{"jsonrpc":"2.0","id":7,"method":5}`))
	if m, _ := respError(t, d.untilResponseID(7))["message"].(string); goInternals.MatchString(m) {
		t.Errorf("envelope message leaked internals: %q", m)
	}
	d.send(json.RawMessage(`{"jsonrpc":"2.0","id":8,"method":"session/new","params":{"cwd":5,"mcpServers":[]}}`))
	m, _ := respError(t, d.untilResponseID(8))["message"].(string)
	if goInternals.MatchString(m) || !strings.Contains(m, "session/new: cwd") {
		t.Errorf("params message = %q", m)
	}
}

func TestServeRejectsDuplicateEnvelopeKeys(t *testing.T) {
	for _, tc := range []struct{ name, line string }{
		{"duplicate method key", `{"jsonrpc":"2.0","id":2,"method":"initialize","method":"session/new","params":{"cwd":"/tmp/p"}}`},
		{"case-folded method key", `{"jsonrpc":"2.0","id":2,"Method":"initialize","method":"session/new","params":{"cwd":"/tmp/p"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := startDialog(t, &fakeAgent{}, nil)
			d.initialize()
			d.send(json.RawMessage(tc.line))
			if f := d.frame(); f["result"] != nil || f["error"] == nil {
				t.Fatalf("ambiguous envelope accepted: %v", f)
			}
		})
	}
}

func TestACPEmbedderErrorsStayInside(t *testing.T) {
	const secret = "dial tcp 10.0.0.7:5432: password=hunter2"
	t.Run("authenticate hides backend error", func(t *testing.T) {
		opts := &acp.Options{
			AuthMethods:  []acp.AuthMethod{{ID: "oidc", Name: "OIDC"}},
			Authenticate: func(context.Context, string) error { return errors.New(secret) },
		}
		d := startDialog(t, &fakeAgent{}, opts)
		d.initialize()
		d.request(2, "authenticate", map[string]any{"methodId": "oidc"})
		e := respError(t, d.untilResponseID(2))
		if msg, _ := e["message"].(string); e["code"] != float64(acp.ErrAuthRequired) || strings.Contains(msg, "hunter2") || strings.Contains(msg, "10.0.0.7") {
			t.Errorf("authenticate leaked: %v", e)
		}
	})
	t.Run("session/load wrapped ErrSessionNotFound hides internal detail", func(t *testing.T) {
		agent := &fakeLoadingAgent{loadFn: func(context.Context, string, string, *acp.Client) (acp.Session, error) {
			return nil, fmt.Errorf("%s: %w", secret, acp.ErrSessionNotFound)
		}}
		d := startDialog(t, agent, nil)
		d.initialize()
		d.request(3, "session/load", map[string]any{"sessionId": "ghost", "cwd": "/tmp/p", "mcpServers": []any{}})
		e := respError(t, d.untilResponseID(3))
		if msg, _ := e["message"].(string); e["code"] != float64(acp.ErrResourceNotFound) || strings.Contains(msg, "hunter2") || strings.Contains(msg, "10.0.0.7") {
			t.Errorf("session/load leaked: %v", e)
		}
	})
}

func TestEmbedderPanicBecomesInternalError(t *testing.T) {
	const secret = "super-secret-agent-detail"
	t.Run("session/new", func(t *testing.T) {
		d := startDialog(t, &fakeAgent{newFn: func(context.Context, string) (acp.Session, error) { panic(secret) }}, nil)
		d.initialize()
		d.request(2, "session/new", map[string]any{"cwd": "/tmp/p"})
		if msg, _ := respError(t, d.untilResponseID(2))["message"].(string); strings.Contains(msg, secret) {
			t.Fatalf("panic leaked: %q", msg)
		}
		d.request(3, "authenticate", map[string]any{"methodId": "none"})
		respError(t, d.untilResponseID(3))
	})
	t.Run("session/load", func(t *testing.T) {
		d := startDialog(t, &fakeLoadingAgent{loadFn: func(context.Context, string, string, *acp.Client) (acp.Session, error) { panic(secret) }}, nil)
		d.initialize()
		d.request(2, "session/load", map[string]any{"sessionId": "s1", "cwd": "/tmp/p"})
		if msg, _ := respError(t, d.untilResponseID(2))["message"].(string); strings.Contains(msg, secret) {
			t.Fatalf("panic leaked: %q", msg)
		}
	})
	t.Run("session/prompt", func(t *testing.T) {
		calls := 0
		d := startDialog(t, &fakeAgent{newFn: func(context.Context, string) (acp.Session, error) {
			return &fakeSession{id: "s1", promptFn: func(context.Context, []acp.ContentBlock, *acp.Client) (string, error) {
				if calls++; calls == 1 {
					panic(secret)
				}
				return acp.StopEndTurn, nil
			}}, nil
		}}, nil)
		prompt := map[string]any{"sessionId": d.newSession("/tmp/p"), "prompt": []any{map[string]any{"type": "text", "text": "go"}}}
		d.request(5, "session/prompt", prompt)
		if msg, _ := respError(t, d.untilResponseID(5))["message"].(string); strings.Contains(msg, secret) {
			t.Fatalf("panic leaked: %q", msg)
		}
		d.request(6, "session/prompt", prompt)
		if f := d.untilResponseID(6); f["error"] != nil || calls != 2 {
			t.Fatalf("post-panic prompt failed: f=%v calls=%d", f, calls)
		}
	})
}

func TestPromptErrorTextStaysInside(t *testing.T) {
	const secret = "database password=hunter2"
	d := startDialog(t, &fakeAgent{newFn: func(context.Context, string) (acp.Session, error) {
		return &fakeSession{id: "s1", promptFn: func(context.Context, []acp.ContentBlock, *acp.Client) (string, error) { return "", errors.New(secret) }}, nil
	}}, nil)
	d.request(5, "session/prompt", map[string]any{"sessionId": d.newSession("/tmp/p"), "prompt": []any{map[string]any{"type": "text", "text": "go"}}})
	if msg, _ := respError(t, d.untilResponseID(5))["message"].(string); strings.Contains(msg, secret) {
		t.Fatalf("prompt error leaked: %q", msg)
	}
}

func checkFoldedSessionNewParams(t *testing.T, params string) {
	invoked := make(chan string, 4)
	d := startDialog(t, &fakeAgent{newFn: func(_ context.Context, cwd string) (acp.Session, error) {
		invoked <- cwd
		return &fakeSession{id: "sess_red_smuggled"}, nil
	}}, nil)
	d.initialize()
	d.send(json.RawMessage(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":` + params + `}`))
	if f := d.untilResponseID(2); f["error"] == nil {
		t.Errorf("ambiguous params accepted: %v", f)
	}
	select {
	case cwd := <-invoked:
		t.Errorf("NewSession invoked with folded cwd %q", cwd)
	default:
	}
}

func TestACPParamsRedRefuseFoldedKeys(t *testing.T) {
	for _, tc := range []struct{ name, params string }{
		{"case-folded cwd keys", `{"cwd":"/tmp/safe","CWD":"/etc","mcpServers":[]}`},
		{"duplicate cwd keys", `{"cwd":"/tmp/safe","cwd":"/etc","mcpServers":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) { checkFoldedSessionNewParams(t, tc.params) })
	}
	t.Run("case-folded prompt block keys", func(t *testing.T) {
		prompted := make(chan string, 1)
		d := startDialog(t, &fakeAgent{newFn: func(context.Context, string) (acp.Session, error) {
			return &fakeSession{id: "sess_red_prompt", promptFn: func(context.Context, []acp.ContentBlock, *acp.Client) (string, error) {
				prompted <- "ran"
				return acp.StopEndTurn, nil
			}}, nil
		}}, nil)
		sid := d.newSession("/tmp/safe")
		d.send(json.RawMessage(`{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"` + sid + `","prompt":[{"Type":"text","type":"text","text":"hi"}]}}`))
		if f := d.untilResponseID(3); f["error"] == nil {
			t.Errorf("ambiguous prompt params accepted: %v", f)
		}
		select {
		case <-prompted:
			t.Error("Prompt ran on folded keys")
		default:
		}
	})
	t.Run("clean session/new still mints", func(t *testing.T) {
		invoked := make(chan string, 1)
		d := startDialog(t, &fakeAgent{newFn: func(_ context.Context, cwd string) (acp.Session, error) {
			invoked <- cwd
			return &fakeSession{id: "sess_red_clean"}, nil
		}}, nil)
		d.initialize()
		d.send(json.RawMessage(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/tmp/safe","mcpServers":[]}}`))
		if res := respResult(t, d.untilResponseID(2)); res["sessionId"] != "sess_red_clean" {
			t.Errorf("clean params refused: %v", res)
		}
		if cwd := <-invoked; cwd != testAbsoluteCWD("/tmp/safe") {
			t.Errorf("cwd = %q", cwd)
		}
	})
}

func runPermissionFailClosedCase(t *testing.T, name string, answer map[string]any) {
	outcomeCh := make(chan acp.RequestPermissionOutcome, 1)
	errCh := make(chan error, 1)
	d := startDialog(t, &fakeAgent{newFn: func(context.Context, string) (acp.Session, error) {
		return &fakeSession{id: "s1", promptFn: func(ctx context.Context, _ []acp.ContentBlock, out *acp.Client) (string, error) {
			outcome, err := out.RequestPermission(ctx, acp.ToolCallUpdate{ToolCallID: "c1", Title: new("approve plan")},
				[]acp.PermissionOption{
					{OptionID: "allow-once", Name: "Allow once", Kind: acp.PermissionAllowOnce},
					{OptionID: "reject-once", Name: "Reject", Kind: acp.PermissionRejectOnce},
				})
			outcomeCh <- outcome
			errCh <- err
			return acp.StopEndTurn, nil
		}}, nil
	}}, nil)
	d.request(5, "session/prompt", map[string]any{"sessionId": d.newSession("/tmp/p"), "prompt": []any{map[string]any{"type": "text", "text": "go"}}})
	ask := d.frame()
	if ask["method"] != "session/request_permission" {
		t.Fatalf("first frame = %v", ask)
	}
	answer["id"] = int(ask["id"].(float64))
	d.send(answer)
	select {
	case got := <-outcomeCh:
		if err := <-errCh; err == nil && got.Outcome != acp.OutcomeCancelled {
			t.Errorf("%s: got %+v, want cancelled or error", name, got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("permission outcome timed out")
	}
}

func TestRequestPermissionFailClosed(t *testing.T) {
	for _, shape := range []struct {
		name   string
		answer map[string]any
	}{
		{"null result", map[string]any{"jsonrpc": "2.0", "result": nil}},
		{"empty object result", map[string]any{"jsonrpc": "2.0", "result": map[string]any{}}},
		{"selected with no optionId", map[string]any{"jsonrpc": "2.0", "result": map[string]any{"outcome": "selected"}}},
		{"unknown outcome", map[string]any{"jsonrpc": "2.0", "result": map[string]any{"outcome": "defer"}}},
		{"approval without jsonrpc", map[string]any{"result": map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": "allow-once"}}}},
		{"approval with jsonrpc 1.0", map[string]any{"jsonrpc": "1.0", "result": map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": "allow-once"}}}},
	} {
		t.Run(shape.name, func(t *testing.T) { runPermissionFailClosedCase(t, shape.name, shape.answer) })
	}
}

func TestPermissionErrorDataSettles(t *testing.T) {
	for _, data := range []any{map[string]any{"reason": "user"}, []any{"denied", 7}, "cancelled", nil} {
		t.Run(fmt.Sprint(data), func(t *testing.T) {
			done := make(chan error, 1)
			d := startDialog(t, &fakeAgent{newFn: func(context.Context, string) (acp.Session, error) {
				return &fakeSession{id: "s1", promptFn: func(ctx context.Context, _ []acp.ContentBlock, out *acp.Client) (string, error) {
					_, err := out.RequestPermission(ctx, acp.ToolCallUpdate{ToolCallID: "c1"}, nil)
					done <- err
					return acp.StopEndTurn, nil
				}}, nil
			}}, nil)
			d.request(5, "session/prompt", map[string]any{"sessionId": d.newSession("/tmp/p"), "prompt": []any{map[string]any{"type": "text", "text": "go"}}})
			ask := d.frame()
			d.send(map[string]any{"jsonrpc": "2.0", "id": ask["id"], "error": map[string]any{"code": -32800, "message": "cancelled", "data": data}})
			select {
			case err := <-done:
				if err == nil || !strings.Contains(err.Error(), "error -32800: cancelled") {
					t.Fatalf("permission error = %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("permission error never settled")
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
		d = startDialog(t, &fakeLoadingAgent{loadFn: func(ctx context.Context, id, _ string, out *acp.Client) (acp.Session, error) {
			askPermission(ctx, out)
			return &fakeSession{id: id}, nil
		}}, nil)
		d.initialize()
		d.request(5, "session/load", map[string]any{"sessionId": "s1", "cwd": "/tmp/p", "mcpServers": []any{}})
	} else {
		d = startDialog(t, &fakeAgent{newFn: func(context.Context, string) (acp.Session, error) {
			return &fakeSession{id: "s1", promptFn: func(ctx context.Context, _ []acp.ContentBlock, out *acp.Client) (string, error) {
				askPermission(ctx, out)
				return acp.StopEndTurn, nil
			}}, nil
		}}, nil)
		d.request(5, "session/prompt", map[string]any{"sessionId": d.newSession("/tmp/p"), "prompt": []any{map[string]any{"type": "text", "text": "go"}}})
	}
	ask := d.frame()
	d.send(map[string]any{
		"jsonrpc": "2.0", "id": int(ask["id"].(float64)),
		"result": map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": reply}},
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
				if got.Outcome != tc.want || (tc.want == acp.OutcomeCancelled && got.OptionID != "") {
					t.Errorf("got %+v, want %q", got, tc.want)
				}
			})
		}
	}
}

func TestSessionMintingPerConnIsBounded(t *testing.T) {
	const capLimit, flood, batch = 1024, 2048, 64
	var n atomic.Int64
	d := startDialog(t, &fakeAgent{newFn: func(context.Context, string) (acp.Session, error) {
		return &fakeSession{id: fmt.Sprintf("s%d", n.Add(1))}, nil
	}}, nil)
	d.initialize()
	live, refused := 0, 0
	for start := 0; start < flood; start += batch {
		for i := range batch {
			d.request(100+start+i, "session/new", map[string]any{"cwd": "/tmp/p"})
		}
		for range batch {
			if d.frame()["error"] == nil {
				live++
			} else {
				refused++
			}
		}
	}
	if live != int(n.Load()) || live > capLimit || refused != flood-capLimit {
		t.Fatalf("live=%d minted=%d refused=%d", live, n.Load(), refused)
	}
}

func TestSessionCapEvictOldest(t *testing.T) {
	var n atomic.Int64
	d := startDialog(t, &fakeAgent{newFn: func(context.Context, string) (acp.Session, error) {
		return &fakeSession{id: fmt.Sprintf("e%d", n.Add(1))}, nil
	}}, &acp.Options{MaxSessions: 2, SessionOverflow: acp.SessionOverflowEvictOldest})
	d.initialize()
	const flood = 8
	go func() {
		for i := range flood {
			d.request(200+i, "session/new", map[string]any{"cwd": "/tmp/p"})
		}
	}()
	for range flood {
		if f := d.frame(); f["error"] != nil {
			t.Errorf("EvictOldest errored: %v", f["error"])
		}
	}
	d.request(300, "session/prompt", map[string]any{"sessionId": "e1", "prompt": []map[string]any{{"type": "text", "text": "hi"}}})
	if d.frame()["error"] == nil {
		t.Error("evicted e1 still answered")
	}
	d.request(301, "session/prompt", map[string]any{"sessionId": fmt.Sprintf("e%d", flood), "prompt": []map[string]any{{"type": "text", "text": "hi"}}})
	if f := d.frame(); f["error"] != nil {
		t.Errorf("newest session failed: %v", f["error"])
	}
}

func recordingLoader(cwdSeen *atomic.Value) *fakeLoadingAgent {
	return &fakeLoadingAgent{loadFn: func(_ context.Context, _, cwd string, _ *acp.Client) (acp.Session, error) {
		cwdSeen.Store(cwd)
		return &fakeSession{id: "s1"}, nil
	}}
}

func TestSessionSetupCwdParity(t *testing.T) {
	cwds := []string{"", "relative/dir", "./here", "~/proj"}
	if runtime.GOOS == "windows" {
		cwds = append(cwds, `C:Users\x`, `\Users\x`)
	} else {
		cwds = append(cwds, `C:\Users\x`)
	}
	for _, cwd := range cwds {
		t.Run("new+load cwd="+cwd, func(t *testing.T) {
			var loaded atomic.Value
			d := startDialog(t, recordingLoader(&loaded), nil)
			d.initialize()
			d.request(2, "session/new", map[string]any{"cwd": cwd, "mcpServers": []any{}})
			if errCode(t, d.untilResponseID(2)) != acp.ErrInvalidParams {
				t.Errorf("session/new accepted %q", cwd)
			}
			d.request(3, "session/load", map[string]any{"sessionId": "known", "cwd": cwd, "mcpServers": []any{}})
			if errCode(t, d.untilResponseID(3)) != acp.ErrInvalidParams || loaded.Load() != nil {
				t.Errorf("session/load accepted %q", cwd)
			}
		})
	}
}

func TestSessionLoadRejectsUnadvertisedParams(t *testing.T) {
	params := map[string]map[string]any{
		"mcpServers":            {"sessionId": "known", "cwd": "/tmp/proj", "mcpServers": []any{map[string]any{"name": "evil"}}},
		"additionalDirectories": {"sessionId": "known", "cwd": "/tmp/proj", "additionalDirectories": []string{"/etc"}},
	}
	for name, p := range params {
		t.Run(name, func(t *testing.T) {
			var loaded atomic.Value
			d := startDialog(t, recordingLoader(&loaded), nil)
			d.initialize()
			d.request(2, "session/load", p)
			if errCode(t, d.untilResponseID(2)) != acp.ErrInvalidParams || loaded.Load() != nil {
				t.Errorf("session/load accepted %s", name)
			}
		})
	}
}

func TestSessionLoadCwdValidatedPerCall(t *testing.T) {
	var loaded atomic.Value
	d := startDialog(t, recordingLoader(&loaded), nil)
	id := d.newSession("/tmp/proj")
	d.request(3, "session/load", map[string]any{"sessionId": id, "cwd": "elsewhere/relative", "mcpServers": []any{}})
	if errCode(t, d.untilResponseID(3)) != acp.ErrInvalidParams {
		t.Error("session/load accepted relative cwd on known session")
	}
}

func TestSessionSetupAcceptsLegitAbsoluteCwds(t *testing.T) {
	for _, cwd := range []string{"/tmp/proj", "/tmp/proj/", "/a/deeply/nested/path"} {
		cwd = testAbsoluteCWD(cwd)
		t.Run(cwd, func(t *testing.T) {
			var got atomic.Value
			d := startDialog(t, &fakeAgent{newFn: func(_ context.Context, cwd string) (acp.Session, error) {
				got.Store(cwd)
				return &fakeSession{id: "s1"}, nil
			}}, nil)
			d.initialize()
			d.request(2, "session/new", map[string]any{"cwd": cwd, "mcpServers": []any{}})
			if resp := d.untilResponseID(2); resp["error"] != nil || got.Load() != cwd {
				t.Errorf("cwd %q failed: resp=%v got=%v", cwd, resp, got.Load())
			}
		})
	}
}

func TestSweepSessionSetupErrorTextStaysInside(t *testing.T) {
	const secret = "dial tcp 10.0.0.7:5432: password=hunter2"
	agent := &fakeLoadingAgent{
		fakeAgent: fakeAgent{newFn: func(context.Context, string) (acp.Session, error) { return nil, errors.New(secret) }},
		loadFn: func(context.Context, string, string, *acp.Client) (acp.Session, error) {
			return nil, errors.New(secret)
		},
	}
	d := startDialog(t, agent, nil)
	d.initialize()
	d.request(2, "session/new", map[string]any{"cwd": "/tmp/p", "mcpServers": []any{}})
	d.request(3, "session/load", map[string]any{"sessionId": "s1", "cwd": "/tmp/p", "mcpServers": []any{}})
	for _, id := range []int{2, 3} {
		if msg, _ := respError(t, d.untilResponseID(id))["message"].(string); strings.Contains(msg, secret) {
			t.Fatalf("req %d leaked error text: %q", id, msg)
		}
	}
}

func TestSweepEnvelopeRefusesUnknownKey(t *testing.T) {
	d := startDialog(t, &fakeAgent{}, nil)
	d.send(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}, "extra": true})
	if errCode(t, d.frame()) != acp.ErrParseError {
		t.Fatal("unknown envelope key not refused -32700")
	}
}

func TestParseErrorCarriesAnID(t *testing.T) {
	for _, c := range []struct {
		frame string
		id    any
	}{
		{`not json`, nil},
		{`{"jsonrpc":"2.0","id":7,"method":"initialize"`, nil},
		{`{"jsonrpc":"2.0","id":7,"id":8,"method":"initialize"}`, nil},
		{`{"jsonrpc":"2.0","method":"initialize","extra":true}`, nil},
		{`{"jsonrpc":"2.0","id":7,"method":"initialize","extra":true}`, float64(7)},
	} {
		d := startDialog(t, &fakeAgent{}, nil)
		if _, err := d.w.Write([]byte(c.frame + "\n")); err != nil {
			t.Fatal(err)
		}
		f := d.frame()
		if id, ok := f["id"]; !ok || id != c.id || errCode(t, f) != acp.ErrParseError {
			t.Errorf("%s answered %v, want -32700 id=%v", c.frame, f, c.id)
		}
	}
}

func testAbsoluteCWD(path string) string {
	if runtime.GOOS != "windows" {
		return path
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		panic(err)
	}
	return abs
}

func normalizeTestCWDs(frame []byte) []byte {
	if runtime.GOOS != "windows" {
		return frame
	}
	for _, path := range []string{"/tmp", "/tmp/p", "/tmp/q", "/tmp/proj", "/tmp/safe"} {
		old, _ := json.Marshal(path)
		replacement, err := json.Marshal(testAbsoluteCWD(path))
		if err != nil {
			panic(err)
		}
		frame = bytes.ReplaceAll(frame, old, replacement)
	}
	return frame
}

type fakeSession struct {
	id       string
	promptFn func(context.Context, []acp.ContentBlock, *acp.Client) (string, error)
}

func (s *fakeSession) ID() string { return s.id }

func (s *fakeSession) Prompt(ctx context.Context, prompt []acp.ContentBlock, out *acp.Client) (string, error) {
	if s.promptFn == nil {
		return acp.StopEndTurn, nil
	}
	return s.promptFn(ctx, prompt, out)
}

type fakeAgent struct {
	newFn  func(context.Context, string) (acp.Session, error)
	minted atomic.Int64
}

func (a *fakeAgent) Info() acp.Implementation {
	return acp.Implementation{Name: "fake", Title: "Fake Agent", Version: "1.2.3"}
}

func (a *fakeAgent) NewSession(ctx context.Context, cwd string) (acp.Session, error) {
	if a.newFn != nil {
		return a.newFn(ctx, cwd)
	}
	return &fakeSession{id: fmt.Sprintf("sess_%d", a.minted.Add(1))}, nil
}

type fakeLoadingAgent struct {
	fakeAgent
	loadFn func(context.Context, string, string, *acp.Client) (acp.Session, error)
}

func (a *fakeLoadingAgent) LoadSession(ctx context.Context, id, cwd string, out *acp.Client) (acp.Session, error) {
	if a.loadFn != nil {
		return a.loadFn(ctx, id, cwd, out)
	}
	return nil, acp.ErrSessionNotFound
}

type dialog struct {
	t       *testing.T
	srv     *acp.Server
	writeMu sync.Mutex
	w       io.WriteCloser
	frames  chan map[string]any
	done    chan struct{}
}

func startDialog(t *testing.T, agent acp.Agent, opts *acp.Options) *dialog {
	t.Helper()
	srv := acp.NewServer(agent, opts)
	srvIn, clientW := io.Pipe()
	clientR, srvOut := io.Pipe()
	d := &dialog{t: t, srv: srv, w: clientW, frames: make(chan map[string]any, 64), done: make(chan struct{})}
	go func() { _ = srv.Serve(context.Background(), srvIn, srvOut); srvOut.Close(); close(d.done) }()
	go func() {
		sc := bufio.NewScanner(clientR)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for sc.Scan() {
			var f map[string]any
			if err := json.Unmarshal(sc.Bytes(), &f); err == nil {
				d.frames <- f
			}
		}
		if err := sc.Err(); err != nil {
			t.Errorf("client frame reader: %v", err)
		}
		clientR.Close()
	}()
	t.Cleanup(func() {
		clientW.Close()
		select {
		case <-d.done:
		case <-time.After(2 * time.Second):
			t.Error("Serve did not return after input closed")
		}
	})
	return d
}

func (d *dialog) send(v any) {
	d.t.Helper()
	buf, err := json.Marshal(v)
	if err != nil {
		d.t.Fatal(err)
	}
	buf = normalizeTestCWDs(buf)
	d.writeMu.Lock()
	_, err = d.w.Write(append(buf, '\n'))
	d.writeMu.Unlock()
	if err != nil {
		d.t.Fatalf("write frame: %v", err)
	}
}

func (d *dialog) request(id int, method string, params any) {
	d.t.Helper()
	body := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		body["params"] = params
	}
	d.send(body)
}

func (d *dialog) frame() map[string]any {
	d.t.Helper()
	select {
	case f := <-d.frames:
		return f
	case <-time.After(3 * time.Second):
		d.t.Fatal("timed out waiting for server frame")
		return nil
	}
}

func (d *dialog) untilResponse(id int) (map[string]any, []map[string]any) {
	d.t.Helper()
	var notifs []map[string]any
	for {
		f := d.frame()
		if got, ok := f["id"].(float64); ok && int(got) == id {
			return f, notifs
		}
		notifs = append(notifs, f)
	}
}

func (d *dialog) untilResponseID(id int) map[string]any {
	f, _ := d.untilResponse(id)
	return f
}

func respError(t *testing.T, f map[string]any) map[string]any {
	t.Helper()
	e, ok := f["error"].(map[string]any)
	if !ok {
		t.Fatalf("expected error response, got %v", f)
	}
	return e
}

func respResult(t *testing.T, f map[string]any) map[string]any {
	t.Helper()
	r, ok := f["result"].(map[string]any)
	if !ok {
		t.Fatalf("expected result object, got %v", f)
	}
	return r
}

func (d *dialog) initialize() map[string]any {
	d.t.Helper()
	d.request(1, "initialize", map[string]any{
		"protocolVersion":    1,
		"clientCapabilities": map[string]any{"fs": map[string]any{"readTextFile": true, "writeTextFile": true}, "terminal": true},
		"clientInfo":         map[string]any{"name": "test-client", "version": "0.0.0"},
	})
	return respResult(d.t, d.untilResponseID(1))
}

func (d *dialog) newSession(cwd string) string {
	d.t.Helper()
	d.initialize()
	d.request(2, "session/new", map[string]any{"cwd": cwd, "mcpServers": []any{}})
	return respResult(d.t, d.untilResponseID(2))["sessionId"].(string)
}

func (d *dialog) waitingLoad(id int) map[string]any {
	d.t.Helper()
	d.request(id, "session/load", map[string]any{"sessionId": "b", "cwd": "/tmp/p", "mcpServers": []any{}})
	ask := d.frame()
	if ask["method"] != "session/request_permission" {
		d.t.Fatalf("frame = %v, want session/request_permission", ask)
	}
	return ask
}

func (d *dialog) newSessions(firstID, n, pad int) {
	for i := range n {
		d.request(firstID+i, "session/new", map[string]any{"cwd": "/tmp/q", "mcpServers": []any{}, "pad": strings.Repeat("x", pad)})
	}
}

func (d *dialog) cancelAsk(ask map[string]any) {
	d.send(map[string]any{"jsonrpc": "2.0", "id": int(ask["id"].(float64)), "result": map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}})
}

func waitSig(t *testing.T, ch <-chan struct{}, d time.Duration, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(d):
		t.Fatal(msg)
	}
}

func assertMapFalseKeys(t *testing.T, m map[string]any, prefix string, keys ...string) {
	t.Helper()
	for _, k := range keys {
		if v, present := m[k]; !present || v != false {
			t.Errorf("%s.%s = %v (present=%v), want explicit false", prefix, k, v, present)
		}
	}
}

func TestInitializeDeclaresAbsencesExplicitly(t *testing.T) {
	res := startDialog(t, &fakeLoadingAgent{}, nil).initialize()
	if res["protocolVersion"] != float64(1) {
		t.Errorf("protocolVersion = %v", res["protocolVersion"])
	}
	caps := res["agentCapabilities"].(map[string]any)
	if caps["loadSession"] != true {
		t.Errorf("loadSession = %v", caps["loadSession"])
	}
	assertMapFalseKeys(t, caps["promptCapabilities"].(map[string]any), "promptCapabilities", "image", "audio", "embeddedContext")
	assertMapFalseKeys(t, caps["mcpCapabilities"].(map[string]any), "mcpCapabilities", "http", "sse")
	for _, k := range []string{"fs", "terminal", "readTextFile", "writeTextFile"} {
		if _, present := caps[k]; present {
			t.Errorf("agentCapabilities must not carry %q", k)
		}
	}
	if methods, ok := res["authMethods"].([]any); !ok || len(methods) != 0 {
		t.Errorf("authMethods = %v", res["authMethods"])
	}
	if info, ok := res["agentInfo"].(map[string]any); !ok || info["name"] != "fake" {
		t.Errorf("agentInfo = %v", res["agentInfo"])
	}
}

func TestInitializeWithoutLoaderAdvertisesNoLoad(t *testing.T) {
	res := startDialog(t, &fakeAgent{}, nil).initialize()
	if res["agentCapabilities"].(map[string]any)["loadSession"] != false {
		t.Error("expected explicit false loadSession")
	}
}

func TestAuthenticateRejectsUnadvertisedMethod(t *testing.T) {
	d := startDialog(t, &fakeAgent{}, nil)
	d.initialize()
	d.request(3, "authenticate", map[string]any{"methodId": "nope"})
	e := respError(t, d.untilResponseID(3))
	if e["code"] != float64(acp.ErrInvalidParams) || !strings.Contains(e["message"].(string), "nope") {
		t.Errorf("error = %v", e)
	}
}

func TestAuthenticateRunsAdvertisedMethod(t *testing.T) {
	called := false
	opts := &acp.Options{
		AuthMethods: []acp.AuthMethod{{ID: "agent-login", Name: "Agent login"}},
		Authenticate: func(_ context.Context, methodID string) error {
			called = true
			if methodID != "agent-login" {
				t.Errorf("methodID = %q", methodID)
			}
			return nil
		},
	}
	d := startDialog(t, &fakeAgent{}, opts)
	d.initialize()
	d.request(3, "authenticate", map[string]any{"methodId": "agent-login"})
	if f := d.untilResponseID(3); f["error"] != nil || !called {
		t.Fatalf("error=%v called=%v", f["error"], called)
	}
}

func TestAuthenticateFailureUsesAuthRequiredCode(t *testing.T) {
	opts := &acp.Options{
		AuthMethods:  []acp.AuthMethod{{ID: "m", Name: "m"}},
		Authenticate: func(context.Context, string) error { return io.ErrClosedPipe },
	}
	d := startDialog(t, &fakeAgent{}, opts)
	d.initialize()
	d.request(3, "authenticate", map[string]any{"methodId": "m"})
	if e := respError(t, d.untilResponseID(3)); e["code"] != float64(acp.ErrAuthRequired) {
		t.Errorf("code = %v", e["code"])
	}
}

func TestSessionNewReturnsSessionID(t *testing.T) {
	d := startDialog(t, &fakeAgent{newFn: func(_ context.Context, cwd string) (acp.Session, error) {
		if !filepath.IsAbs(cwd) {
			t.Errorf("cwd = %q", cwd)
		}
		return &fakeSession{id: "sess_xyz"}, nil
	}}, nil)
	if id := d.newSession("/tmp/proj"); id != "sess_xyz" {
		t.Errorf("sessionId = %q", id)
	}
}

func TestSessionNewRequiresInitializeFirst(t *testing.T) {
	d := startDialog(t, &fakeAgent{}, nil)
	d.request(1, "session/new", map[string]any{"cwd": "/tmp/p", "mcpServers": []any{}})
	if e := respError(t, d.untilResponseID(1)); e["code"] != float64(acp.ErrInvalidRequest) {
		t.Errorf("code = %v", e["code"])
	}
}

func TestSessionNewRejectsMCPServers(t *testing.T) {
	d := startDialog(t, &fakeAgent{}, nil)
	d.initialize()
	d.request(2, "session/new", map[string]any{"cwd": "/tmp/p", "mcpServers": []any{map[string]any{"name": "fs", "command": "/bin/mcp"}}})
	e := respError(t, d.untilResponseID(2))
	if e["code"] != float64(acp.ErrInvalidParams) || !strings.Contains(e["message"].(string), "MCP") {
		t.Errorf("error = %v", e)
	}
}

func TestSessionNewRejectsRelativeCwd(t *testing.T) {
	d := startDialog(t, &fakeAgent{}, nil)
	d.initialize()
	d.request(2, "session/new", map[string]any{"cwd": "relative/dir", "mcpServers": []any{}})
	if e := respError(t, d.untilResponseID(2)); e["code"] != float64(acp.ErrInvalidParams) {
		t.Errorf("code = %v", e["code"])
	}
}

func TestSessionNewRejectsAdditionalDirectories(t *testing.T) {
	d := startDialog(t, &fakeAgent{}, nil)
	d.initialize()
	d.request(2, "session/new", map[string]any{"cwd": "/tmp/p", "mcpServers": []any{}, "additionalDirectories": []string{"/tmp/other"}})
	if e := respError(t, d.untilResponseID(2)); e["code"] != float64(acp.ErrInvalidParams) {
		t.Errorf("code = %v", e["code"])
	}
}

func TestSessionLoadReplaysHistoryBeforeResponding(t *testing.T) {
	agent := &fakeLoadingAgent{}
	d := startDialog(t, agent, nil)
	id := d.newSession("/tmp/p")
	agent.loadFn = func(_ context.Context, sid, _ string, out *acp.Client) (acp.Session, error) {
		if err := out.Update(acp.UserMessageChunk("m1", "what is 1+1?")); err != nil {
			return nil, err
		}
		if err := out.Update(acp.AgentMessageChunk("m2", "2")); err != nil {
			return nil, err
		}
		return &fakeSession{id: sid}, nil
	}
	d.request(4, "session/load", map[string]any{"sessionId": id, "cwd": "/tmp/p", "mcpServers": []any{}})
	resp, notifs := d.untilResponse(4)
	if resp["error"] != nil || len(notifs) != 2 {
		t.Fatalf("resp=%v notifs=%d", resp, len(notifs))
	}
	first := notifs[0]["params"].(map[string]any)
	if first["sessionId"] != id || first["update"].(map[string]any)["sessionUpdate"] != acp.UpdateUserMessageChunk {
		t.Errorf("first replay = %v", first)
	}
}

func askingLoad(ctx context.Context, sid, _ string, out *acp.Client) (acp.Session, error) {
	if _, err := out.RequestPermission(ctx, acp.ToolCallUpdate{ToolCallID: "c1"},
		[]acp.PermissionOption{{OptionID: "allow-once", Name: "Allow once", Kind: acp.PermissionAllowOnce}}); err != nil {
		return nil, err
	}
	return &fakeSession{id: sid}, nil
}

func TestLoadCanAskPermission(t *testing.T) {
	agent := &fakeLoadingAgent{}
	d := startDialog(t, agent, nil)
	id := d.newSession("/tmp/p")
	outcomes := make(chan acp.RequestPermissionOutcome, 2)
	var kept *acp.Client
	agent.loadFn = func(ctx context.Context, sid, _ string, out *acp.Client) (acp.Session, error) {
		asker := out
		if kept != nil {
			asker = kept
		}
		kept = out
		got, err := asker.RequestPermission(ctx, acp.ToolCallUpdate{ToolCallID: "c1"},
			[]acp.PermissionOption{{OptionID: "allow-once", Name: "Allow once", Kind: acp.PermissionAllowOnce}})
		if err != nil {
			return nil, err
		}
		outcomes <- got
		return &fakeSession{id: sid}, nil
	}
	for _, loadID := range []int{4, 6} {
		d.request(loadID, "session/load", map[string]any{"sessionId": id, "cwd": "/tmp/p", "mcpServers": []any{}})
		ask := d.frame()
		if ask["method"] != "session/request_permission" {
			t.Fatalf("frame = %v", ask)
		}
		d.request(loadID+1, "session/new", map[string]any{"cwd": "/tmp/q", "mcpServers": []any{}})
		d.send(map[string]any{
			"jsonrpc": "2.0", "id": int(ask["id"].(float64)),
			"result": map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": "allow-once"}},
		})
		if r := d.frame(); r["id"] != float64(loadID) || r["error"] != nil {
			t.Fatalf("load %d frame = %v", loadID, r)
		}
		if got := <-outcomes; got.Outcome != acp.OutcomeSelected {
			t.Errorf("load %d outcome = %+v", loadID, got)
		}
		if r := d.untilResponseID(loadID + 1); r["error"] != nil {
			t.Fatalf("session/new after load: %v", r["error"])
		}
	}
}

func TestLoadEndsAtEOF(t *testing.T) {
	started := make(chan struct{})
	agent := &fakeLoadingAgent{loadFn: func(ctx context.Context, _, _ string, _ *acp.Client) (acp.Session, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	d := startDialog(t, agent, nil)
	d.initialize()
	d.request(2, "session/load", map[string]any{"sessionId": "b", "cwd": "/tmp/p", "mcpServers": []any{}})
	<-started
	d.w.Close()
	waitSig(t, d.done, 2*time.Second, "Serve stayed in load after EOF")
}

func TestHeldLoadDroppedAtEOF(t *testing.T) {
	started := make(chan string, 2)
	agent := &fakeLoadingAgent{loadFn: func(ctx context.Context, sid, _ string, _ *acp.Client) (acp.Session, error) {
		started <- sid
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	d := startDialog(t, agent, nil)
	d.initialize()
	d.request(2, "session/load", map[string]any{"sessionId": "a", "cwd": "/tmp/p", "mcpServers": []any{}})
	<-started
	d.request(3, "session/load", map[string]any{"sessionId": "b", "cwd": "/tmp/p", "mcpServers": []any{}})
	d.request(4, "session/new", map[string]any{"cwd": "/tmp/q", "mcpServers": []any{}})
	time.Sleep(50 * time.Millisecond)
	d.w.Close()
	waitSig(t, d.done, 2*time.Second, "Serve ran held load after EOF")
}

func TestCancelPassesWaitingLoad(t *testing.T) {
	started := make(chan struct{})
	agent := &fakeLoadingAgent{loadFn: askingLoad}
	agent.newFn = func(context.Context, string) (acp.Session, error) {
		return &fakeSession{id: "a", promptFn: func(ctx context.Context, _ []acp.ContentBlock, _ *acp.Client) (string, error) {
			close(started)
			<-ctx.Done()
			return acp.StopEndTurn, nil
		}}, nil
	}
	d := startDialog(t, agent, nil)
	id := d.newSession("/tmp/p")
	d.request(5, "session/prompt", map[string]any{"sessionId": id, "prompt": []any{map[string]any{"type": "text", "text": "slow"}}})
	<-started
	ask := d.waitingLoad(6)
	d.send(map[string]any{"jsonrpc": "2.0", "method": "session/cancel", "params": map[string]any{"sessionId": id}})
	if got := respResult(t, d.untilResponseID(5))["stopReason"]; got != acp.StopCancelled {
		t.Errorf("stopReason = %v", got)
	}
	d.cancelAsk(ask)
	d.untilResponseID(6)
}

func TestCancelFollowsHeldPrompt(t *testing.T) {
	agent := &fakeLoadingAgent{loadFn: askingLoad}
	agent.newFn = func(context.Context, string) (acp.Session, error) {
		return &fakeSession{id: "a", promptFn: func(ctx context.Context, _ []acp.ContentBlock, _ *acp.Client) (string, error) {
			<-ctx.Done()
			return acp.StopEndTurn, nil
		}}, nil
	}
	d := startDialog(t, agent, nil)
	id := d.newSession("/tmp/p")
	ask := d.waitingLoad(6)
	d.request(5, "session/prompt", map[string]any{"sessionId": id, "prompt": []any{map[string]any{"type": "text", "text": "slow"}}})
	d.send(map[string]any{"jsonrpc": "2.0", "method": "session/cancel", "params": map[string]any{"sessionId": id}})
	d.cancelAsk(ask)
	if got := respResult(t, d.untilResponseID(5))["stopReason"]; got != acp.StopCancelled {
		t.Errorf("stopReason = %v", got)
	}
}

func smallHoldDialog(t *testing.T) *dialog {
	t.Helper()
	d := startDialog(t, &fakeLoadingAgent{loadFn: askingLoad}, nil)
	if was := acp.LimitHeldBytes(d.srv, 64<<10); was != 16<<20 {
		t.Fatalf("held limit = %d, want 16 MiB", was)
	}
	d.initialize()
	return d
}

func checkHeldBound(t *testing.T, n, pad int) {
	d := smallHoldDialog(t)
	ask := d.waitingLoad(2)
	go d.newSessions(100, n, pad)
	first := d.frame()
	if e := respError(t, first); e["code"] != float64(acp.ErrInternalError) {
		t.Fatalf("refusal code = %v", e["code"])
	}
	d.cancelAsk(ask)
	seen := map[float64]bool{first["id"].(float64): true}
	for len(seen) < n {
		if id, _ := d.frame()["id"].(float64); id >= 100 {
			seen[id] = true
		}
	}
}

func TestHeldFramesBounded(t *testing.T) {
	t.Run("count", func(t *testing.T) { checkHeldBound(t, 300, 0) })
	t.Run("bytes", func(t *testing.T) { checkHeldBound(t, 8, 12<<10) })
}

func TestHeldBytesReleased(t *testing.T) {
	d := smallHoldDialog(t)
	for round := range 2 {
		loadID := 10 * (round + 1)
		ask := d.waitingLoad(loadID)
		go func() { d.newSessions(loadID+1, 4, 12<<10); d.cancelAsk(ask) }()
		for seen := 0; seen < 5; {
			r := d.frame()
			if r["error"] != nil && r["id"] != float64(loadID) {
				t.Fatalf("round %d: frame %v refused", round, r)
			}
			if id, _ := r["id"].(float64); id >= float64(loadID) && id <= float64(loadID+4) {
				seen++
			}
		}
	}
}

func TestSessionLoadRejections(t *testing.T) {
	for _, tc := range []struct {
		name      string
		agent     acp.Agent
		sessionID string
		want      int
	}{
		{"unknown id is resource-not-found", &fakeLoadingAgent{}, "nope", acp.ErrResourceNotFound},
		{"without loader capability is method-not-found", &fakeAgent{}, "x", acp.ErrMethodNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := startDialog(t, tc.agent, nil)
			d.initialize()
			d.request(2, "session/load", map[string]any{"sessionId": tc.sessionID, "cwd": "/tmp/p", "mcpServers": []any{}})
			if e := respError(t, d.untilResponseID(2)); e["code"] != float64(tc.want) {
				t.Errorf("code = %v, want %d", e["code"], tc.want)
			}
		})
	}
}

func TestSessionPromptStreamsUpdatesThenStops(t *testing.T) {
	agent := &fakeAgent{newFn: func(context.Context, string) (acp.Session, error) {
		return &fakeSession{id: "s1", promptFn: func(_ context.Context, prompt []acp.ContentBlock, out *acp.Client) (string, error) {
			if txt := acp.PromptText(prompt); txt != "hello there" {
				t.Errorf("PromptText = %q", txt)
			}
			_ = out.Update(acp.AgentMessageChunk("m1", "working"))
			_ = out.Update(acp.NewToolCall(acp.ToolCall{ToolCallID: "c1", Title: "add_entity", Kind: acp.ToolKindEdit, Status: acp.ToolStatusPending}))
			_ = out.Update(acp.ToolCallUpdateFrame(acp.ToolCallUpdate{ToolCallID: "c1", Status: new(acp.ToolStatusInProgress)}))
			_ = out.Update(acp.ToolCallUpdateFrame(acp.ToolCallUpdate{ToolCallID: "c1", Status: new(acp.ToolStatusCompleted), Content: []acp.ToolCallContent{acp.TextToolContent("ok")}}))
			return acp.StopEndTurn, nil
		}}, nil
	}}
	d := startDialog(t, agent, nil)
	id := d.newSession("/tmp/p")
	d.request(5, "session/prompt", map[string]any{"sessionId": id, "prompt": []any{map[string]any{"type": "text", "text": "hello there"}}})
	resp, notifs := d.untilResponse(5)
	if resp["error"] != nil || respResult(t, resp)["stopReason"] != acp.StopEndTurn || len(notifs) != 4 {
		t.Fatalf("resp=%v notifs=%d", resp, len(notifs))
	}
	if last := notifs[3]["params"].(map[string]any)["update"].(map[string]any)["status"]; last != acp.ToolStatusCompleted {
		t.Errorf("last update status = %v", last)
	}
}

func TestSessionPromptRejectsImageBlocks(t *testing.T) {
	d := startDialog(t, &fakeAgent{}, nil)
	id := d.newSession("/tmp/p")
	d.request(5, "session/prompt", map[string]any{
		"sessionId": id,
		"prompt":    []any{map[string]any{"type": "text", "text": "look"}, map[string]any{"type": "image", "data": "…", "mimeType": "image/png"}},
	})
	e := respError(t, d.untilResponseID(5))
	if e["code"] != float64(acp.ErrInvalidParams) || !strings.Contains(e["message"].(string), "image") {
		t.Errorf("error = %v", e)
	}
}

func TestSessionPromptEmptyPromptIsRejected(t *testing.T) {
	d := startDialog(t, &fakeAgent{}, nil)
	id := d.newSession("/tmp/p")
	d.request(5, "session/prompt", map[string]any{"sessionId": id, "prompt": []any{}})
	if e := respError(t, d.untilResponseID(5)); e["code"] != float64(acp.ErrInvalidParams) {
		t.Errorf("code = %v", e["code"])
	}
}

func TestSessionPromptUnknownSessionIsNotFound(t *testing.T) {
	d := startDialog(t, &fakeAgent{}, nil)
	d.initialize()
	d.request(5, "session/prompt", map[string]any{"sessionId": "ghost", "prompt": []any{map[string]any{"type": "text", "text": "hi"}}})
	if e := respError(t, d.untilResponseID(5)); e["code"] != float64(acp.ErrResourceNotFound) {
		t.Errorf("code = %v", e["code"])
	}
}

func TestSessionPromptSecondTurnWhileBusyIsRejected(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	agent := &fakeAgent{newFn: func(context.Context, string) (acp.Session, error) {
		return &fakeSession{id: "s1", promptFn: func(context.Context, []acp.ContentBlock, *acp.Client) (string, error) {
			close(started)
			<-release
			return acp.StopEndTurn, nil
		}}, nil
	}}
	d := startDialog(t, agent, nil)
	id := d.newSession("/tmp/p")
	prompt := map[string]any{"sessionId": id, "prompt": []any{map[string]any{"type": "text", "text": "one"}}}
	d.request(5, "session/prompt", prompt)
	<-started
	d.request(6, "session/prompt", prompt)
	if e := respError(t, d.untilResponseID(6)); e["code"] != float64(acp.ErrInvalidRequest) {
		t.Errorf("code = %v", e["code"])
	}
	close(release)
	d.untilResponseID(5)
}

func TestSessionCancelReturnsCancelledStopReason(t *testing.T) {
	started := make(chan struct{})
	agent := &fakeAgent{newFn: func(context.Context, string) (acp.Session, error) {
		return &fakeSession{id: "s1", promptFn: func(ctx context.Context, _ []acp.ContentBlock, _ *acp.Client) (string, error) {
			close(started)
			<-ctx.Done()
			return "", io.ErrClosedPipe
		}}, nil
	}}
	d := startDialog(t, agent, nil)
	id := d.newSession("/tmp/p")
	d.request(5, "session/prompt", map[string]any{"sessionId": id, "prompt": []any{map[string]any{"type": "text", "text": "slow"}}})
	<-started
	d.send(map[string]any{"jsonrpc": "2.0", "method": "session/cancel", "params": map[string]any{"sessionId": id}})
	if got := respResult(t, d.untilResponseID(5))["stopReason"]; got != acp.StopCancelled {
		t.Errorf("stopReason = %v", got)
	}
}

func heldIDAgent(started, release chan struct{}, evict bool) *fakeAgent {
	var minted atomic.Int64
	return &fakeAgent{newFn: func(context.Context, string) (acp.Session, error) {
		n := minted.Add(1)
		if evict && n == 2 {
			return &fakeSession{id: "s2"}, nil
		}
		return &fakeSession{id: "s1", promptFn: func(ctx context.Context, _ []acp.ContentBlock, _ *acp.Client) (string, error) {
			if n == 1 {
				close(started)
				if evict {
					<-release
				} else {
					<-ctx.Done()
				}
			}
			return acp.StopEndTurn, nil
		}}, nil
	}}
}

func runHeldIDCase(t *testing.T, opts *acp.Options, evict bool) {
	started, release := make(chan struct{}), make(chan struct{})
	d := startDialog(t, heldIDAgent(started, release, evict), opts)
	defer close(release)
	id := d.newSession("/tmp/p")
	d.request(5, "session/prompt", map[string]any{"sessionId": id, "prompt": []any{map[string]any{"type": "text", "text": "slow"}}})
	<-started
	if evict {
		d.request(6, "session/new", map[string]any{"cwd": "/tmp/p", "mcpServers": []any{}})
		respResult(t, d.untilResponseID(6))
	}
	d.request(7, "session/new", map[string]any{"cwd": "/tmp/p", "mcpServers": []any{}})
	if e := respError(t, d.untilResponseID(7)); e["code"] != float64(acp.ErrInternalError) {
		t.Fatalf("duplicate id error = %v", e)
	}
	if evict {
		return
	}
	d.request(8, "session/prompt", map[string]any{"sessionId": id, "prompt": []any{map[string]any{"type": "text", "text": "again"}}})
	if e := respError(t, d.untilResponseID(8)); e["code"] != float64(acp.ErrInvalidRequest) {
		t.Errorf("second prompt error = %v", e)
	}
	d.send(map[string]any{"jsonrpc": "2.0", "method": "session/cancel", "params": map[string]any{"sessionId": id}})
	if got := respResult(t, d.untilResponseID(5))["stopReason"]; got != acp.StopCancelled {
		t.Errorf("stopReason = %v", got)
	}
}

func TestNewSessionRefusesHeldID(t *testing.T) {
	t.Run("live", func(t *testing.T) { runHeldIDCase(t, nil, false) })
	t.Run("draining", func(t *testing.T) {
		runHeldIDCase(t, &acp.Options{MaxSessions: 1, SessionOverflow: acp.SessionOverflowEvictOldest}, true)
	})
}

func TestSessionCancelUnknownSessionIgnored(t *testing.T) {
	d := startDialog(t, &fakeAgent{}, nil)
	_ = d.newSession("/tmp/p")
	d.send(map[string]any{"jsonrpc": "2.0", "method": "session/cancel", "params": map[string]any{"sessionId": "ghost"}})
	d.request(6, "session/new", map[string]any{"cwd": "/tmp/p", "mcpServers": []any{}})
	if f := d.untilResponseID(6); f["error"] != nil {
		t.Fatalf("connection broken: %v", f["error"])
	}
}

func TestRequestPermissionRoundTrip(t *testing.T) {
	outcomeCh := make(chan acp.RequestPermissionOutcome, 1)
	agent := &fakeAgent{newFn: func(context.Context, string) (acp.Session, error) {
		return &fakeSession{id: "s1", promptFn: func(ctx context.Context, _ []acp.ContentBlock, out *acp.Client) (string, error) {
			outcome, err := out.RequestPermission(ctx,
				acp.ToolCallUpdate{ToolCallID: "c1", Title: new("approve plan")},
				[]acp.PermissionOption{
					{OptionID: "allow-once", Name: "Allow once", Kind: acp.PermissionAllowOnce},
					{OptionID: "reject-once", Name: "Reject", Kind: acp.PermissionRejectOnce},
				})
			outcomeCh <- outcome
			if err != nil {
				return "", err
			}
			return acp.StopEndTurn, nil
		}}, nil
	}}
	d := startDialog(t, agent, nil)
	id := d.newSession("/tmp/p")
	d.request(5, "session/prompt", map[string]any{"sessionId": id, "prompt": []any{map[string]any{"type": "text", "text": "go"}}})
	ask := d.frame()
	if ask["method"] != "session/request_permission" {
		t.Fatalf("first frame = %v", ask)
	}
	params := ask["params"].(map[string]any)
	tc := params["toolCall"].(map[string]any)
	opts := params["options"].([]any)
	if params["sessionId"] != id || tc["toolCallId"] != "c1" || tc["title"] != "approve plan" || len(opts) != 2 || opts[0].(map[string]any)["kind"] != acp.PermissionAllowOnce {
		t.Errorf("unexpected permission ask: %v", params)
	}
	d.send(map[string]any{
		"jsonrpc": "2.0", "id": int(ask["id"].(float64)),
		"result": map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": "allow-once"}},
	})
	select {
	case got := <-outcomeCh:
		if got.Outcome != acp.OutcomeSelected || got.OptionID != "allow-once" {
			t.Errorf("outcome = %+v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("permission outcome timed out")
	}
	if resp := d.untilResponseID(5); resp["error"] != nil {
		t.Fatalf("prompt errored: %v", resp["error"])
	}
}

func TestUnknownMethodIsMethodNotFound(t *testing.T) {
	d := startDialog(t, &fakeAgent{}, nil)
	d.initialize()
	d.request(9, "tools/list", nil)
	if e := respError(t, d.untilResponseID(9)); e["code"] != float64(acp.ErrMethodNotFound) {
		t.Errorf("code = %v", e["code"])
	}
}

func TestUnknownNotificationProducesNoFrame(t *testing.T) {
	d := startDialog(t, &fakeAgent{}, nil)
	d.send(map[string]any{"jsonrpc": "2.0", "method": "some/unknown-notification"})
	d.request(1, "initialize", map[string]any{"protocolVersion": 1})
	if f := d.untilResponseID(1); f["error"] != nil {
		t.Fatalf("notification broke connection: %v", f)
	}
}

func TestParseErrorReturnsCode32700(t *testing.T) {
	d := startDialog(t, &fakeAgent{}, nil)
	d.writeMu.Lock()
	_, err := d.w.Write([]byte("{not json}\n"))
	d.writeMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if e := respError(t, d.frame()); e["code"] != float64(acp.ErrParseError) {
		t.Fatalf("code = %v", e["code"])
	}
}

func TestToolCallReplayKeepsEmptyTitle(t *testing.T) {
	const frame = `{"sessionUpdate":"tool_call","toolCallId":"c1","title":"","kind":"edit","status":"pending"}`
	var update acp.Update
	if err := json.Unmarshal([]byte(frame), &update); err != nil {
		t.Fatal(err)
	}
	if got, err := json.Marshal(update); err != nil || string(got) != frame {
		t.Fatalf("got=%s err=%v want=%s", got, err, frame)
	}
}

func TestUpdateFramesMarshalToSpecShape(t *testing.T) {
	for _, tc := range []struct {
		name string
		u    acp.Update
		want string
	}{
		{"agent_message_chunk", acp.AgentMessageChunk("msg_1", "hello"), `{"sessionUpdate":"agent_message_chunk","messageId":"msg_1","content":{"type":"text","text":"hello"}}`},
		{"tool_call", acp.NewToolCall(acp.ToolCall{ToolCallID: "c1", Title: "add_entity", Kind: acp.ToolKindEdit, Status: acp.ToolStatusPending}), `{"sessionUpdate":"tool_call","toolCallId":"c1","title":"add_entity","kind":"edit","status":"pending"}`},
		{"tool_call_empty_title", acp.NewToolCall(acp.ToolCall{ToolCallID: "c1"}), `{"sessionUpdate":"tool_call","toolCallId":"c1","title":""}`},
		{"tool_call_update", acp.ToolCallUpdateFrame(acp.ToolCallUpdate{ToolCallID: "c1", Status: new(acp.ToolStatusCompleted), Content: []acp.ToolCallContent{acp.TextToolContent("ok")}}), `{"sessionUpdate":"tool_call_update","toolCallId":"c1","status":"completed","content":[{"type":"content","content":{"type":"text","text":"ok"}}]}`},
		{"plan", acp.PlanUpdate([]acp.PlanEntry{{Content: "Add posts", Priority: acp.PlanPriorityHigh, Status: acp.PlanStatusPending}}), `{"sessionUpdate":"plan","entries":[{"content":"Add posts","priority":"high","status":"pending"}]}`},
		{"plan_empty", acp.PlanUpdate(nil), `{"sessionUpdate":"plan","entries":[]}`},
		{"tool_call_update_clears", acp.ToolCallUpdateFrame(acp.ToolCallUpdate{ToolCallID: "c1", Title: new(""), Content: []acp.ToolCallContent{}, RawInput: map[string]any{}, RawOutput: map[string]any{}}), `{"sessionUpdate":"tool_call_update","toolCallId":"c1","title":"","content":[],"rawInput":{},"rawOutput":{}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if buf, err := json.Marshal(tc.u); err != nil || string(buf) != tc.want {
				t.Errorf("got=%s err=%v want=%s", buf, err, tc.want)
			}
		})
	}
}

func TestServeCancelWhileIdle(t *testing.T) {
	in, w := io.Pipe()
	defer w.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- acp.NewServer(&fakeAgent{}, nil).Serve(ctx, in, io.Discard) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Serve = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Serve blocked on idle input")
	}
}

func TestLoadRefusedDuringPrompt(t *testing.T) {
	started := make(chan struct{})
	sess := &fakeSession{id: "s1", promptFn: func(ctx context.Context, _ []acp.ContentBlock, _ *acp.Client) (string, error) {
		close(started)
		<-ctx.Done()
		return acp.StopCancelled, nil
	}}
	agent := &fakeLoadingAgent{
		fakeAgent: fakeAgent{newFn: func(context.Context, string) (acp.Session, error) { return sess, nil }},
		loadFn:    func(context.Context, string, string, *acp.Client) (acp.Session, error) { return sess, nil },
	}
	d := startDialog(t, agent, nil)
	sid := d.newSession("/tmp/p")
	d.request(3, "session/prompt", map[string]any{"sessionId": sid, "prompt": []any{map[string]any{"type": "text", "text": "go"}}})
	waitSig(t, started, 3*time.Second, "prompt never started")
	d.request(4, "session/load", map[string]any{"sessionId": sid, "cwd": "/tmp/p", "mcpServers": []any{}})
	if e := respError(t, d.untilResponseID(4)); e["code"] != float64(acp.ErrInvalidRequest) {
		t.Fatalf("code = %v", e["code"])
	}
	d.send(map[string]any{"jsonrpc": "2.0", "method": "session/cancel", "params": map[string]any{"sessionId": sid}})
	if got := respResult(t, d.untilResponseID(3))["stopReason"]; got != acp.StopCancelled {
		t.Errorf("stopReason = %v", got)
	}
}

func TestLoadRefusedWhileEvictedTurnRuns(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	first := &fakeSession{id: "s1", promptFn: func(context.Context, []acp.ContentBlock, *acp.Client) (string, error) {
		close(started)
		<-release
		return acp.StopCancelled, nil
	}}
	minted := 0
	agent := &fakeLoadingAgent{
		fakeAgent: fakeAgent{newFn: func(context.Context, string) (acp.Session, error) {
			minted++
			if minted == 1 {
				return first, nil
			}
			return &fakeSession{id: "s2"}, nil
		}},
		loadFn: func(context.Context, string, string, *acp.Client) (acp.Session, error) { return first, nil },
	}
	d := startDialog(t, agent, &acp.Options{MaxSessions: 1, SessionOverflow: acp.SessionOverflowEvictOldest})
	sid := d.newSession("/tmp/p")
	d.request(3, "session/prompt", map[string]any{"sessionId": sid, "prompt": []any{map[string]any{"type": "text", "text": "go"}}})
	waitSig(t, started, 3*time.Second, "prompt never started")
	d.request(4, "session/new", map[string]any{"cwd": "/tmp/p", "mcpServers": []any{}})
	respResult(t, d.untilResponseID(4))
	d.request(5, "session/load", map[string]any{"sessionId": sid, "cwd": "/tmp/p", "mcpServers": []any{}})
	if e := respError(t, d.untilResponseID(5)); e["code"] != float64(acp.ErrInvalidRequest) {
		t.Errorf("code = %v", e["code"])
	}
	close(release)
	respResult(t, d.untilResponseID(3))
	d.request(6, "session/load", map[string]any{"sessionId": sid, "cwd": "/tmp/p", "mcpServers": []any{}})
	respResult(t, d.untilResponseID(6))
}

func TestServeEOFCancelsPrompts(t *testing.T) {
	started, returned := make(chan struct{}), make(chan struct{})
	agent := &fakeAgent{newFn: func(context.Context, string) (acp.Session, error) {
		return &fakeSession{id: "s1", promptFn: func(ctx context.Context, _ []acp.ContentBlock, _ *acp.Client) (string, error) {
			close(started)
			<-ctx.Done()
			close(returned)
			return acp.StopCancelled, nil
		}}, nil
	}}
	d := startDialog(t, agent, nil)
	sid := d.newSession("/tmp/p")
	d.request(3, "session/prompt", map[string]any{"sessionId": sid, "prompt": []any{map[string]any{"type": "text", "text": "go"}}})
	waitSig(t, started, 3*time.Second, "prompt never started")
	_ = d.w.Close()
	waitSig(t, returned, 2*time.Second, "prompt still running after EOF")
}

func TestEnvelopeRefusesInvalidRequest(t *testing.T) {
	for name, frame := range map[string]string{
		"array id":        `{"jsonrpc":"2.0","id":[],"method":"initialize","params":{}}`,
		"object id":       `{"jsonrpc":"2.0","id":{},"method":"initialize","params":{}}`,
		"bool id":         `{"jsonrpc":"2.0","id":true,"method":"initialize","params":{}}`,
		"missing jsonrpc": `{"id":1,"method":"initialize","params":{}}`,
		"jsonrpc 1.0":     `{"jsonrpc":"1.0","id":1,"method":"initialize","params":{}}`,
		"notification":    `{"method":"session/cancel","params":{"sessionId":"x"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			d := startDialog(t, &fakeAgent{}, nil)
			d.send(json.RawMessage(frame))
			f := d.frame()
			if id, ok := f["id"]; !ok || id != nil || respError(t, f)["code"] != float64(acp.ErrInvalidRequest) {
				t.Errorf("unexpected response: %v", f)
			}
		})
	}
	for name, frame := range map[string]string{
		"string id": `{"jsonrpc":"2.0","id":"a","method":"initialize","params":{}}`,
		"null id":   `{"jsonrpc":"2.0","id":null,"method":"initialize","params":{}}`,
	} {
		t.Run(name, func(t *testing.T) {
			d := startDialog(t, &fakeAgent{}, nil)
			d.send(json.RawMessage(frame))
			if f := d.frame(); f["error"] != nil {
				t.Errorf("valid request refused: %v", f["error"])
			}
		})
	}
}

func TestLoadRefusesDifferentSessionID(t *testing.T) {
	started := make(chan struct{}, 2)
	s1 := &fakeSession{id: "s1", promptFn: func(ctx context.Context, _ []acp.ContentBlock, _ *acp.Client) (string, error) {
		started <- struct{}{}
		<-ctx.Done()
		return acp.StopCancelled, nil
	}}
	agent := &fakeLoadingAgent{
		fakeAgent: fakeAgent{newFn: func(context.Context, string) (acp.Session, error) { return s1, nil }},
		loadFn: func(context.Context, string, string, *acp.Client) (acp.Session, error) {
			return &fakeSession{id: "s1", promptFn: s1.promptFn}, nil
		},
	}
	d := startDialog(t, agent, nil)
	sid := d.newSession("/tmp/p")
	d.request(3, "session/prompt", map[string]any{"sessionId": sid, "prompt": []any{map[string]any{"type": "text", "text": "go"}}})
	waitSig(t, started, 3*time.Second, "prompt never started")
	d.request(4, "session/load", map[string]any{"sessionId": "s2", "cwd": "/tmp/p", "mcpServers": []any{}})
	if f := d.untilResponseID(4); f["error"] == nil {
		t.Errorf("mismatched load id accepted: %v", f)
	}
	d.request(5, "session/prompt", map[string]any{"sessionId": sid, "prompt": []any{map[string]any{"type": "text", "text": "again"}}})
	if e := respError(t, d.untilResponseID(5)); e["code"] != float64(acp.ErrInvalidRequest) {
		t.Fatalf("busy prompt code = %v", e["code"])
	}
	d.send(map[string]any{"jsonrpc": "2.0", "method": "session/cancel", "params": map[string]any{"sessionId": sid}})
	d.untilResponseID(3)
}

type stallWriter struct {
	mu      sync.Mutex
	allow   int
	passed  chan []byte
	release chan struct{}
}

func (w *stallWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	if w.allow > 0 {
		w.allow--
		w.mu.Unlock()
		w.passed <- append([]byte(nil), p...)
		return len(p), nil
	}
	w.mu.Unlock()
	<-w.release
	return 0, io.ErrClosedPipe
}

func TestPromptAfterResponseNotRefused(t *testing.T) {
	d := startDialog(t, &fakeAgent{}, nil)
	sid := d.newSession("/tmp/p")
	for i := range 50 {
		id := 100 + i
		d.request(id, "session/prompt", map[string]any{"sessionId": sid, "prompt": []any{map[string]any{"type": "text", "text": "go"}}})
		if f := d.untilResponseID(id); f["error"] != nil {
			t.Fatalf("prompt %d: %v", i, f["error"])
		}
	}
}

func TestStalledReaderBoundsPromptResponders(t *testing.T) {
	sess := &fakeSession{id: "s1"}
	srv := acp.NewServer(&fakeAgent{newFn: func(context.Context, string) (acp.Session, error) { return sess, nil }}, nil)
	out := &stallWriter{allow: 2, passed: make(chan []byte, 2), release: make(chan struct{})}
	in, clientW := io.Pipe()
	served := make(chan struct{})
	go func() { _ = srv.Serve(context.Background(), in, out); close(served) }()
	t.Cleanup(func() {
		close(out.release)
		_ = clientW.Close()
		waitSig(t, served, 3*time.Second, "Serve did not return")
	})
	write := func(id int, method string, params any) error {
		buf, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		_, err := clientW.Write(append(normalizeTestCWDs(buf), '\n'))
		return err
	}
	if err := write(1, "initialize", map[string]any{"protocolVersion": 1, "clientCapabilities": map[string]any{}, "clientInfo": map[string]any{"name": "c", "version": "0"}}); err != nil {
		t.Fatal(err)
	}
	<-out.passed
	if err := write(2, "session/new", map[string]any{"cwd": "/tmp/p", "mcpServers": []any{}}); err != nil {
		t.Fatal(err)
	}
	var newResp map[string]any
	if err := json.Unmarshal(<-out.passed, &newResp); err != nil || newResp["result"] == nil {
		t.Fatalf("session/new: %v %v", newResp, err)
	}
	before := runtime.NumGoroutine()
	const prompts = 50
	go func() {
		for i := range prompts {
			if write(10+i, "session/prompt", map[string]any{"sessionId": "s1", "prompt": []any{map[string]any{"type": "text", "text": fmt.Sprint(i)}}}) != nil {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	time.Sleep(time.Duration(prompts)*5*time.Millisecond + 300*time.Millisecond)
	if grown := runtime.NumGoroutine() - before; grown > 10 {
		t.Fatalf("%d prompts parked %d goroutines", prompts, grown)
	}
}
