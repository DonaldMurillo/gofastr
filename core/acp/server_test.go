package acp_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/acp"
)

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
