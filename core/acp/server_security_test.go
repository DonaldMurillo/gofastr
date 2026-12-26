package acp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"runtime"
	"strings"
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
