package mcpserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/auth"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/gate"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/multiplex"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/resources"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/engine"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/skill/skillmd"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
)

const initBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`

type chatProvider func(context.Context, *provider.Request) (<-chan provider.StreamEvent, error)

func (f chatProvider) Name() string { return "fake" }
func (f chatProvider) Chat(ctx context.Context, r *provider.Request) (<-chan provider.StreamEvent, error) {
	return f(ctx, r)
}
func (chatProvider) Models(context.Context) ([]provider.Model, error) { return nil, nil }
func (chatProvider) TokenCount(context.Context, string, []provider.Message) (int, error) {
	return 0, nil
}

func says(text string) []provider.StreamEvent {
	return []provider.StreamEvent{{Kind: provider.KindTextDelta, Text: text}, {Kind: provider.KindStop, FinishReason: "stop"}}
}
func defaultProvider() provider.Provider {
	return roundsProvider([][]provider.StreamEvent{says("mcp-hello")}, nil)
}
func hangingProvider() provider.Provider {
	return chatProvider(func(ctx context.Context, _ *provider.Request) (<-chan provider.StreamEvent, error) {
		ch := make(chan provider.StreamEvent)
		go func() { <-ctx.Done(); close(ch) }()
		return ch, nil
	})
}
func roundsProvider(rounds [][]provider.StreamEvent, ahead func(int)) provider.Provider {
	var served atomic.Int32
	return chatProvider(func(context.Context, *provider.Request) (<-chan provider.StreamEvent, error) {
		n := int(served.Add(1)) - 1
		if ahead != nil {
			ahead(n)
		}
		if n >= len(rounds) {
			return nil, errors.New("no round left")
		}
		ch := make(chan provider.StreamEvent, len(rounds[n]))
		for _, ev := range rounds[n] {
			ch <- ev
		}
		close(ch)
		return ch, nil
	})
}
func gatedProvider(started chan<- struct{}, body func(context.Context, chan<- provider.StreamEvent)) provider.Provider {
	return chatProvider(func(ctx context.Context, _ *provider.Request) (<-chan provider.StreamEvent, error) {
		ch := make(chan provider.StreamEvent, 2)
		go func() {
			defer close(ch)
			select {
			case started <- struct{}{}:
			default:
			}
			body(ctx, ch)
		}()
		return ch, nil
	})
}

func addEngine(t *testing.T, mux *multiplex.Mux, cat *resources.Catalog, prov provider.Provider) (ids.SessionID, *engine.Bus) {
	t.Helper()
	sess := ids.NewSessionID()
	bus, reg := engine.NewBus(sess), tool.NewRegistry()
	eng := engine.NewEngine(sess, bus, prov, "fake", engine.NewDispatcher(bus, reg))
	if mux != nil {
		mux.RegisterEngine(eng)
	}
	if cat != nil {
		cat.RegisterEngine(eng)
	}
	t.Cleanup(bus.Close)
	return sess, bus
}
func newTestServerWith(t *testing.T, prov provider.Provider) (*Server, ids.SessionID, *multiplex.Mux, *engine.Bus) {
	t.Helper()
	if prov == nil {
		prov = defaultProvider()
	}
	mux, cat := multiplex.New(), resources.NewCatalog()
	cat.Tools, cat.Providers, cat.Skills = tool.NewRegistry(), []provider.Provider{prov}, func() []skillmd.Tier1 { return nil }
	sess, bus := addEngine(t, mux, cat, prov)
	return New(mux, cat), sess, mux, bus
}
func newTestServer(t *testing.T) (*Server, ids.SessionID, *multiplex.Mux) {
	s, sess, mux, _ := newTestServerWith(t, nil)
	return s, sess, mux
}

func rpcReq(id int, method string, params any) map[string]any {
	m := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		m["params"] = params
	}
	return m
}
func callTool(id int, name string, args map[string]any) map[string]any {
	return rpcReq(id, "tools/call", map[string]any{"name": name, "arguments": args})
}
func readEventsMsg(id int, uri string) map[string]any {
	return rpcReq(id, "resources/read", map[string]any{"uri": uri})
}
func runShellMsg(id int, sess ids.SessionID, wait string) map[string]any {
	return callTool(id, "harness.run_agent_with_shell_access", map[string]any{"sessionId": string(sess), "prompt": "hi", "wait": wait})
}
func cancelMsg(id int) map[string]any {
	return map[string]any{"jsonrpc": "2.0", "method": "notifications/cancelled", "params": map[string]any{"requestId": id}}
}

func waitCh(t *testing.T, ch <-chan struct{}, d time.Duration, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(d):
		t.Fatal(msg)
	}
}

func runMCPRequest(t *testing.T, s *Server, req map[string]any) map[string]any {
	t.Helper()
	body, _ := json.Marshal(req)
	var out bytes.Buffer
	s.WithIO(bytes.NewBuffer(append(body, '\n')), &out)
	_ = s.Serve(context.Background())
	var resp map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &resp); err != nil {
		t.Fatalf("parse response: %v raw=%q", err, out.String())
	}
	return resp
}

func pipeServer(t *testing.T) (func(map[string]any), func() map[string]any, ids.SessionID, *engine.Bus) {
	t.Helper()
	s, sess, _, bus := newTestServerWith(t, hangingProvider())
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	s.WithIO(inR, outW)
	ctx, cancel := context.WithCancel(context.Background())
	done, lines := make(chan struct{}), make(chan map[string]any, 16)
	go func() { _ = s.Serve(ctx); close(done) }()
	t.Cleanup(func() { cancel(); _ = inW.Close(); _ = outR.Close(); <-done })
	go func() {
		sc := bufio.NewScanner(outR)
		for sc.Scan() {
			var m map[string]any
			if json.Unmarshal(sc.Bytes(), &m) == nil {
				lines <- m
			}
		}
		_ = sc.Err()
	}()
	send := func(m map[string]any) { b, _ := json.Marshal(m); go func() { _, _ = inW.Write(append(b, '\n')) }() }
	recv := func() map[string]any {
		select {
		case m := <-lines:
			return m
		case <-time.After(3 * time.Second):
			return nil
		}
	}
	return send, recv, sess, bus
}

func eventsText(t *testing.T, m map[string]any) []control.EventEnvelope {
	t.Helper()
	contents, _ := m["result"].(map[string]any)["contents"].([]any)
	if len(contents) != 1 {
		t.Fatalf("want one content entry, got %v", m)
	}
	var out []control.EventEnvelope
	text, _ := contents[0].(map[string]any)["text"].(string)
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("events text invalid: %v (%q)", err, text)
	}
	return out
}

func runTurn(t *testing.T, s *Server, session ids.SessionID) (string, string) {
	t.Helper()
	resp := runMCPRequest(t, s, runShellMsg(7, session, "turn"))
	if e, ok := resp["error"].(map[string]any); ok {
		msg, _ := e["message"].(string)
		return "", msg
	}
	return resp["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string), ""
}

func assertUnencodableReply(t *testing.T, site, id, body string) {
	t.Helper()
	var got struct {
		ID    json.RawMessage
		Error *mcp.RPCError
	}
	if err := json.Unmarshal(bytes.TrimSpace([]byte(body)), &got); err != nil || string(got.ID) != id || got.Error == nil || got.Error.Code != -32603 {
		t.Errorf("%s id %s: reply %q (%v)", site, id, body, err)
	}
}

type httpEnv struct {
	s           *Server
	h           *HTTPHandler
	srv         *httptest.Server
	enc         *auth.Encoder
	rl          *auth.RevocationList
	sess        ids.SessionID
	mux         *multiplex.Mux
	bus         *engine.Bus
	bearer, tok string
	jti         ids.JTI
}

func newHTTPEnv(t *testing.T, prov provider.Provider, mut func(*HTTPHandler)) *httpEnv {
	t.Helper()
	s, sess, mux, bus := newTestServerWith(t, prov)
	secret, _ := auth.GenerateSecret()
	enc, rl := auth.NewEncoder(secret), auth.NewRevocationList()
	h := NewHTTPHandler(s, enc, rl)
	if mut != nil {
		mut(h)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	e := &httpEnv{s: s, h: h, srv: srv, enc: enc, rl: rl, sess: sess, mux: mux, bus: bus}
	e.tok, e.jti = e.mint(t, nil)
	e.bearer = "Bearer " + e.tok
	return e
}

func (e *httpEnv) mint(t *testing.T, mut func(*auth.Claims)) (string, ids.JTI) {
	t.Helper()
	c := auth.Claims{Ver: auth.VerCurrent, JTI: ids.NewJTI(), IdentityClass: control.IdentityHuman, ExpiresAt: time.Now().Add(time.Hour).Unix()}
	if mut != nil {
		mut(&c)
	}
	tok, err := e.enc.Encode(c)
	if err != nil {
		t.Fatal(err)
	}
	return tok, c.JTI
}

func (e *httpEnv) doRaw(t *testing.T, method, bearer, ct, mcpSess, body string) (*http.Response, string) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, _ := http.NewRequestWithContext(t.Context(), method, e.srv.URL+"/mcp", rd)
	for k, v := range map[string]string{"Authorization": bearer, "Content-Type": ct, "Mcp-Session-Id": mcpSess} {
		if v != "" {
			req.Header.Set(k, v)
		}
	}
	resp, err := e.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if method == "GET" && resp.StatusCode == 200 {
		return resp, ""
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp, string(raw)
}
func (e *httpEnv) postRaw(t *testing.T, body string) (*http.Response, string) {
	return e.doRaw(t, "POST", e.bearer, "application/json", "", body)
}
func (e *httpEnv) postJSON(t *testing.T, tok, mcpSess string, msg map[string]any) (int, map[string]any, string) {
	t.Helper()
	b, _ := json.Marshal(msg)
	resp, raw := e.doRaw(t, "POST", "Bearer "+tok, "application/json", mcpSess, string(b))
	var parsed map[string]any
	_ = json.Unmarshal([]byte(raw), &parsed)
	return resp.StatusCode, parsed, raw
}
func (e *httpEnv) serveRec(method, mcpSess, body string) *httptest.ResponseRecorder {
	req, rec := httptest.NewRequest(method, "/mcp", strings.NewReader(body)), httptest.NewRecorder()
	req.Header.Set("Authorization", e.bearer)
	if method == "POST" {
		req.Header.Set("Content-Type", "application/json")
	}
	if mcpSess != "" {
		req.Header.Set("Mcp-Session-Id", mcpSess)
	}
	e.h.ServeHTTP(rec, req)
	return rec
}

func mcpRefused(code int, raw string) bool {
	return code == 400 || code == 401 || code == 403 || strings.Contains(raw, `"error"`)
}
func waitTurnEnded(events <-chan control.EventEnvelope, d time.Duration) bool {
	for deadline := time.After(d); ; {
		select {
		case env := <-events:
			if ev, _ := control.DecodeEvent(env); func() bool { _, ok := ev.(control.TurnEnded); return ok }() {
				return true
			}
		case <-deadline:
			return false
		}
	}
}

type asyncRes struct {
	code int
	body string
}

func startAsyncTurn(t *testing.T, e *httpEnv, tok, mcpSess string) <-chan asyncRes {
	t.Helper()
	ch := make(chan asyncRes, 1)
	go func() {
		code, _, raw := e.postJSON(t, tok, mcpSess, runShellMsg(1, e.sess, "turn"))
		ch <- asyncRes{code, raw}
	}()
	return ch
}
func withFastKeepalive(t *testing.T, d time.Duration) {
	t.Helper()
	prev := keepaliveTicker
	keepaliveTicker = func() *time.Ticker { return time.NewTicker(d) }
	t.Cleanup(func() { keepaliveTicker = prev })
}
func runCancelledGET(fn func(context.Context, *httptest.ResponseRecorder)) *httptest.ResponseRecorder {
	ctx, cancel := context.WithCancel(context.Background())
	rec, done := httptest.NewRecorder(), make(chan struct{})
	go func() { fn(ctx, rec); close(done) }()
	time.Sleep(30 * time.Millisecond)
	cancel()
	<-done
	return rec
}

func TestMCPInitialize(t *testing.T) {
	s, _, _ := newTestServer(t)
	if resp := runMCPRequest(t, s, rpcReq(1, "initialize", map[string]any{})); resp["result"].(map[string]any)["protocolVersion"] == nil {
		t.Fatalf("bad initialize: %v", resp)
	}
}
func TestInitializeClaimsNoSubscribe(t *testing.T) {
	s, _, _ := newTestServer(t)
	res, ok := runMCPRequest(t, s, rpcReq(1, "initialize", nil))["result"].(map[string]any)["capabilities"].(map[string]any)["resources"].(map[string]any)
	if !ok {
		t.Fatal("no resources capability")
	}
	if _, claimed := res["subscribe"]; claimed {
		t.Errorf("resources capability claims subscribe: %v", res)
	}
	if sub := runMCPRequest(t, s, rpcReq(2, "resources/subscribe", map[string]any{"uri": "harness/v1://sessions"})); sub["error"] == nil {
		t.Errorf("resources/subscribe answered %v", sub)
	}
}
func TestMCPToolsListIncludesHonestlyNamedTool(t *testing.T) {
	s, _, _ := newTestServer(t)
	for _, raw := range runMCPRequest(t, s, rpcReq(2, "tools/list", nil))["result"].(map[string]any)["tools"].([]any) {
		if entry := raw.(map[string]any); entry["name"] == "harness.run_agent_with_shell_access" {
			if desc := entry["description"].(string); !strings.Contains(desc, "Bash") {
				t.Errorf("description should warn about Bash: %q", desc)
			}
			return
		}
	}
	t.Error("expected harness.run_agent_with_shell_access")
}
func TestMCPRunAgentWithShellAccess(t *testing.T) {
	s, sess, _ := newTestServer(t)
	if text, failure := runTurn(t, s, sess); failure != "" || !strings.Contains(text, "mcp-hello") {
		t.Fatalf("got (%q, %q), want mcp-hello", text, failure)
	}
}
func TestMCPResourcesList(t *testing.T) {
	s, _, _ := newTestServer(t)
	if res := runMCPRequest(t, s, rpcReq(3, "resources/list", nil))["result"].(map[string]any)["resources"].([]any); len(res) == 0 || !strings.HasPrefix(res[0].(map[string]any)["uri"].(string), "harness/v1://") {
		t.Fatalf("bad resources: %v", res)
	}
}
func TestMCPUnknownMethod(t *testing.T) {
	s, _, _ := newTestServer(t)
	if resp := runMCPRequest(t, s, rpcReq(99, "mystery/op", nil)); resp["error"] == nil {
		t.Fatal("expected error for unknown method")
	}
}
func TestMCPRequiredTokenRejected(t *testing.T) {
	s, _, _ := newTestServer(t)
	s.RequiredToken = "expected-tok" // not-a-secret: test fixture token for rejection path
	var out bytes.Buffer
	s.WithIO(bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`+"\n"), &out)
	if s.Serve(context.Background()) == nil {
		t.Fatal("expected error when token mismatched")
	}
}
func TestMCPToolsListDispatchParity(t *testing.T) {
	s, sess, _ := newTestServer(t)
	args := map[string]map[string]any{
		"harness.list_sessions": {}, "harness.run_agent_with_shell_access": {"sessionId": string(sess), "prompt": "hi", "wait": "none"},
		"harness.cancel_turn": {"sessionId": string(sess)}, "harness.answer_permission": {"sessionId": string(sess), "callId": "call_1", "decision": "allow"},
		"harness.set_model": {"sessionId": string(sess), "model": "fake"}, "harness.enter_plan_mode": {"sessionId": string(sess)},
		"harness.exit_plan_mode": {"sessionId": string(sess), "approve": true},
	}
	for _, raw := range runMCPRequest(t, s, rpcReq(1, "tools/list", nil))["result"].(map[string]any)["tools"].([]any) {
		name := raw.(map[string]any)["name"].(string)
		if callArgs, ok := args[name]; !ok {
			t.Errorf("tools/list advertises %q without parity args", name)
		} else if errObj, _ := runMCPRequest(t, s, callTool(2, name, callArgs))["error"].(map[string]any); errObj != nil && errObj["message"] == mcp.ToolNotFound(name).Message {
			t.Errorf("tools/list advertises %q but tools/call answers not found", name)
		}
	}
}
func TestEveryListedResourceReads(t *testing.T) {
	s, _, _ := newTestServer(t)
	for _, r := range runMCPRequest(t, s, rpcReq(1, "resources/list", nil))["result"].(map[string]any)["resources"].([]any) {
		if uri := r.(map[string]any)["uri"].(string); runMCPRequest(t, s, readEventsMsg(2, uri))["error"] != nil {
			t.Errorf("resources/read %s failed", uri)
		}
	}
}
func TestMalformedSessionIDIsBadParams(t *testing.T) {
	s, _, _ := newTestServer(t)
	for _, name := range []string{"harness.cancel_turn", "harness.answer_permission", "harness.set_model", "harness.enter_plan_mode", "harness.exit_plan_mode"} {
		resp := runMCPRequest(t, s, callTool(1, name, map[string]any{"sessionId": "nope", "callId": "nope", "decision": "allow", "model": "m"}))
		if errObj, _ := resp["error"].(map[string]any); errObj == nil || errObj["code"] != float64(-32602) {
			t.Errorf("%s malformed sessionId: %v, want -32602", name, resp)
		}
	}
}
func TestMalformedCallIDIsBadParams(t *testing.T) {
	s, _, _ := newTestServer(t)
	resp := runMCPRequest(t, s, callTool(1, "harness.answer_permission", map[string]any{"sessionId": string(ids.NewSessionID()), "callId": "nope", "decision": "allow"}))
	if errObj, _ := resp["error"].(map[string]any); errObj == nil || errObj["code"] != float64(-32602) {
		t.Errorf("malformed callId: %v, want -32602", resp)
	}
}
func TestMCPSessionListHonoursTokenScope(t *testing.T) {
	s, sessA, _ := newTestServer(t)
	sessB, _ := addEngine(t, nil, s.Catalog, defaultProvider())
	s.Claims = &auth.Claims{Ver: auth.VerCurrent, Sessions: []ids.SessionID{sessA}}
	for name, req := range map[string]map[string]any{"harness.list_sessions": callTool(1, "harness.list_sessions", map[string]any{}), "harness/v1://sessions": readEventsMsg(2, "harness/v1://sessions")} {
		b, _ := json.Marshal(runMCPRequest(t, s, req)["result"])
		if raw := string(b); !strings.Contains(raw, string(sessA)) || strings.Contains(raw, string(sessB)) {
			t.Errorf("SECURITY: %s listed wrong scope: %s", name, raw)
		}
	}
}
func TestEventsResourceReplaysSince(t *testing.T) {
	send, recv, sess, bus := pipeServer(t)
	for _, txt := range []string{"one", "two", "three"} {
		_, _ = bus.Publish(control.TextDelta{Text: txt}, "")
	}
	send(readEventsMsg(1, "harness/v1://session/"+string(sess)+"/events?since=1"))
	if got := eventsText(t, recv()); len(got) != 2 || got[0].ID != 2 || got[1].ID != 3 {
		t.Fatalf("want ids 2,3, got %+v", got)
	}
	send(readEventsMsg(2, "harness/v1://session/"+string(sess)+"/events?since=x"))
	if m := recv(); m == nil || m["error"] == nil {
		t.Fatalf("malformed since not refused: %v", m)
	}
}
func TestEventsResourceHonoursScope(t *testing.T) {
	s, sess, _, bus := newTestServerWith(t, nil)
	_, _ = bus.Publish(control.TextDelta{Text: "secret"}, "")
	s.Claims = &auth.Claims{Sessions: []ids.SessionID{ids.NewSessionID()}}
	resp := runMCPRequest(t, s, readEventsMsg(1, "harness/v1://session/"+string(sess)+"/events?since=0"))
	raw, _ := json.Marshal(resp)
	if strings.Contains(string(raw), "secret") || resp["error"] == nil {
		t.Fatalf("out-of-scope read not refused: %s", raw)
	}
}
func TestCancelTurnReachesRunningTurn(t *testing.T) {
	send, recv, sess, _ := pipeServer(t)
	send(runShellMsg(1, sess, "turn"))
	time.Sleep(100 * time.Millisecond)
	send(callTool(2, "harness.cancel_turn", map[string]any{"sessionId": string(sess)}))
	got := map[float64]bool{}
	for range 2 {
		m := recv()
		if m == nil {
			t.Fatalf("no response; got %v", got)
		}
		got[m["id"].(float64)] = true
	}
	if !got[1] || !got[2] {
		t.Fatalf("got ids %v, want 1 and 2", got)
	}
}
func TestCancelledNotificationEndsTurn(t *testing.T) {
	send, recv, sess, bus := pipeServer(t)
	events := bus.Subscribe(t.Context())
	send(runShellMsg(1, sess, "turn"))
	time.Sleep(100 * time.Millisecond)
	send(map[string]any{"jsonrpc": "2.0", "method": "notifications/cancelled", "params": map[string]any{"requestId": 1, "reason": "esc"}})
	if !waitTurnEnded(events, 3*time.Second) {
		t.Fatal("turn still running after notifications/cancelled")
	}
	send(rpcReq(3, "tools/list", nil))
	if m := recv(); m == nil || m["id"] != float64(3) {
		t.Fatalf("got %v, want only id 3", m)
	}
}
func TestDuplicateInFlightIDRefused(t *testing.T) {
	send, recv, sess, _ := pipeServer(t)
	send(runShellMsg(1, sess, "turn"))
	time.Sleep(100 * time.Millisecond)
	send(rpcReq(1, "tools/list", nil))
	if m := recv(); m == nil || m["error"] == nil {
		t.Fatalf("reused id answered: %v", m)
	}
}
func TestInflightCapPerOwner(t *testing.T) {
	tab, a, b := newInflightTable(), [2]string{"p1", "s1"}, [2]string{"p2", "s1"}
	for i := range maxInFlight {
		if _, _, err := tab.track(context.Background(), a, i); err != nil {
			t.Fatalf("request %d refused: %v", i, err)
		}
	}
	if _, _, err := tab.track(context.Background(), a, "x"); err != errTooManyInFlight {
		t.Fatalf("err = %v, want errTooManyInFlight", err)
	}
	_, release, err := tab.track(context.Background(), b, "x")
	if err != nil {
		t.Fatalf("other owner refused: %v", err)
	}
	release()
	if _, ok := tab.count[b]; ok {
		t.Fatal("released owner count stayed in table")
	}
}

var callsAMissingTool = []provider.StreamEvent{
	{Kind: provider.KindToolUseStart, ToolUse: &control.ToolUse{ID: "call_1", Name: "nope"}},
	{Kind: provider.KindToolUseStop}, {Kind: provider.KindStop, FinishReason: "tool_calls"},
}

func TestWaitTurnReturnsTheAnswerAfterAToolError(t *testing.T) {
	s, sess, mux := newTestServer(t)
	mux.EngineFor(sess).Provider = roundsProvider([][]provider.StreamEvent{callsAMissingTool, says("answer without the tool")}, nil)
	if text, failure := runTurn(t, s, sess); text != "answer without the tool" {
		t.Fatalf("text %q, error %q", text, failure)
	}
}
func TestWaitTurnAnswersAnErrorWhenTheTurnFails(t *testing.T) {
	broken := []provider.StreamEvent{{Kind: provider.KindTextDelta, Text: "half"}, {Kind: provider.KindError, Err: errors.New("upstream went away")}}
	many := slices.Repeat([][]provider.StreamEvent{callsAMissingTool}, 30)
	for name, tc := range map[string]struct {
		rounds [][]provider.StreamEvent
		want   []string
	}{
		"stream breaks":    {[][]provider.StreamEvent{broken}, []string{"error", "upstream went away"}},
		"after tool fails": {[][]provider.StreamEvent{callsAMissingTool}, []string{"error", "no round left"}},
		"empty":            {[][]provider.StreamEvent{says("")}, []string{"empty", "no content"}},
		"no stop":          {[][]provider.StreamEvent{{{Kind: provider.KindTextDelta, Text: "half"}}}, []string{"error"}},
		"iteration limit":  {many, []string{"iteration_limit"}},
	} {
		t.Run(name, func(t *testing.T) {
			s, sess, mux := newTestServer(t)
			mux.EngineFor(sess).Provider = roundsProvider(tc.rounds, nil)
			text, failure := runTurn(t, s, sess)
			for _, want := range tc.want {
				if !strings.Contains(failure, want) {
					t.Errorf("text %q error %q, want %q", text, failure, want)
				}
			}
		})
	}
}
func TestWaitTurnAnswersAnErrorWhenTheSessionCloses(t *testing.T) {
	s, sess, mux := newTestServer(t)
	eng, closed := mux.EngineFor(sess), make(chan struct{})
	eng.Provider = roundsProvider([][]provider.StreamEvent{says("too late")}, func(int) { eng.Bus.Close(); close(closed) })
	text, failure := runTurn(t, s, sess)
	<-closed
	if failure == "" {
		t.Fatalf("answered %q as finished after bus closed", text)
	}
}
func TestWaitTurnSkipsTheEndOfTheTurnBefore(t *testing.T) {
	s, sess, mux := newTestServer(t)
	eng, hooked, secondRuns, firstOver := mux.EngineFor(sess), make(chan struct{}), make(chan struct{}), make(chan struct{})
	eng.Provider = roundsProvider([][]provider.StreamEvent{says("first"), says("second")}, func(round int) {
		if round == 0 {
			<-hooked
			return
		}
		close(secondRuns)
		<-firstOver
	})
	ended := eng.Bus.Subscribe(t.Context())
	if err := mux.Dispatch(t.Context(), &mcpClient{id: ids.NewClientID()}, control.SendInput{SessionID: sess, Content: engine.SimpleInput("one")}); err != nil {
		t.Fatal(err)
	}
	var text, failure string
	answered, release := make(chan struct{}), eng.OnTurnEnd
	eng.OnTurnEnd = func() {
		release()
		go func() { defer close(answered); text, failure = runTurn(t, s, sess) }()
		<-secondRuns
	}
	close(hooked)
	for env := range ended {
		if env.Kind == "TurnEnded" {
			break
		}
	}
	close(firstOver)
	<-answered
	if text != "second" {
		t.Fatalf("text %q error %q, want second", text, failure)
	}
}
func TestWriteAnswersUnencodableResult(t *testing.T) {
	var out bytes.Buffer
	New(nil, nil).WithIO(nil, &out).write(mcp.Response{ID: json.RawMessage(`7`), Result: map[string]any{"score": math.NaN()}})
	assertUnencodableReply(t, "harness", "7", out.String())
}
func TestUnencodableResultParity(t *testing.T) {
	core := mcp.NewServer()
	if err := core.RegisterTool("nan", "", nil, func(context.Context, map[string]any) (any, error) {
		return []mcp.Content{{Type: "text", Text: "x", Meta: map[string]any{"score": math.NaN()}}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{`7`, `"req-1"`, `-3`} {
		req, rec := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":`+id+`,"method":"tools/call","params":{"name":"nan"}}`)), httptest.NewRecorder()
		req.Header.Set("Content-Type", "application/json")
		core.ServeHTTP(rec, req)
		var out bytes.Buffer
		New(nil, nil).WithIO(nil, &out).write(mcp.Response{ID: json.RawMessage(id), Result: map[string]any{"score": math.NaN()}})
		assertUnencodableReply(t, "core/mcp", id, rec.Body.String())
		assertUnencodableReply(t, "harness", id, out.String())
	}
}

func TestHTTPInitialize(t *testing.T) {
	resp, raw := newHTTPEnv(t, nil, nil).postRaw(t, initBody)
	var parsed map[string]any
	_ = json.Unmarshal([]byte(raw), &parsed)
	if resp.StatusCode != 200 || resp.Header.Get("Mcp-Session-Id") == "" || parsed["result"] == nil {
		t.Fatalf("init = %d hdr=%q body=%s", resp.StatusCode, resp.Header.Get("Mcp-Session-Id"), raw)
	}
}
func TestHTTPDeleteDropsSession(t *testing.T) {
	e := newHTTPEnv(t, nil, nil)
	if resp, _ := e.doRaw(t, "DELETE", e.bearer, "", "test-session", ""); resp.StatusCode != 204 {
		t.Errorf("status = %d", resp.StatusCode)
	}
}
func TestHTTPGETStreamReturns(t *testing.T) {
	withFastKeepalive(t, 20*time.Millisecond)
	e := newHTTPEnv(t, nil, nil)
	resp, _ := e.doRaw(t, "GET", e.bearer, "", "stream-test", "")
	defer resp.Body.Close()
	if resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Errorf("content-type = %q", resp.Header.Get("Content-Type"))
	}
	done := make(chan struct{})
	go func() { _, _ = resp.Body.Read(make([]byte, 32)); close(done) }()
	waitCh(t, done, time.Second, "never received keepalive")
}

type deadlineWriter struct {
	http.ResponseWriter
	mu        *sync.Mutex
	deadlines *[]time.Time
}

func (d deadlineWriter) Flush() { d.ResponseWriter.(http.Flusher).Flush() }
func (d deadlineWriter) SetWriteDeadline(t time.Time) error {
	d.mu.Lock()
	*d.deadlines = append(*d.deadlines, t)
	d.mu.Unlock()
	return nil
}

func TestHTTPGETClearsWriteDeadline(t *testing.T) {
	withFastKeepalive(t, 10*time.Millisecond)
	e := newHTTPEnv(t, nil, nil)
	var mu sync.Mutex
	var deadlines []time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { e.h.ServeHTTP(deadlineWriter{w, &mu, &deadlines}, r) }))
	req, _ := http.NewRequest("GET", srv.URL+"/mcp", nil)
	req.Header.Set("Authorization", e.bearer)
	req.Header.Set("Mcp-Session-Id", "deadline-test")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, err := io.ReadFull(resp.Body, make([]byte, len(": ping\n\n"))); err != nil {
			t.Fatal(err)
		}
	}
	resp.Body.Close()
	srv.Close()
	mu.Lock()
	defer mu.Unlock()
	if len(deadlines) < 6 {
		t.Fatalf("deadlines %v, want >=6", deadlines)
	}
	for i, d := range deadlines {
		if (i%2 == 0) == d.IsZero() {
			t.Fatalf("deadlines %v not alternating set/clear", deadlines)
		}
	}
}
func TestHTTPPOSTRejectsTextPlain(t *testing.T) {
	e := newHTTPEnv(t, nil, nil)
	if resp, _ := e.doRaw(t, "POST", e.bearer, "text/plain", "", initBody); resp.StatusCode != 415 {
		t.Fatalf("SECURITY: accepted text/plain with %d", resp.StatusCode)
	}
}
func TestHTTPPOSTRejectsMissingContentType(t *testing.T) {
	e := newHTTPEnv(t, nil, nil)
	if resp, _ := e.doRaw(t, "POST", e.bearer, "", "", initBody); resp.StatusCode != 415 {
		t.Fatalf("SECURITY: accepted missing Content-Type with %d", resp.StatusCode)
	}
}
func TestHTTPPOSTSetsNoStore(t *testing.T) {
	if resp, _ := newHTTPEnv(t, nil, nil).postRaw(t, initBody); resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q", resp.Header.Get("Cache-Control"))
	}
}
func TestHTTPGETSetsNoStore(t *testing.T) {
	s, _, _ := newTestServer(t)
	rec := runCancelledGET(func(ctx context.Context, rec *httptest.ResponseRecorder) {
		NewHTTPHandler(s, nil, nil).handleGET(rec, httptest.NewRequest("GET", "/mcp", nil).WithContext(ctx), "cache-test", nil)
	})
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q", rec.Header().Get("Cache-Control"))
	}
}
func TestHTTPDeleteSetsNoStore(t *testing.T) {
	e := newHTTPEnv(t, nil, nil)
	if resp, _ := e.doRaw(t, "DELETE", e.bearer, "", "test-session", ""); resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q", resp.Header.Get("Cache-Control"))
	}
}
func TestHTTPPOSTSessionIDStripsNewlines(t *testing.T) {
	if got := newHTTPEnv(t, nil, nil).serveRec("POST", "sess\nowned", initBody).Header().Get("Mcp-Session-Id"); got != "sess" {
		t.Fatalf("Mcp-Session-Id = %q, want sess", got)
	}
}
func TestHTTPGETSessionIDStripsNewlines(t *testing.T) {
	e := newHTTPEnv(t, nil, nil)
	rec := runCancelledGET(func(ctx context.Context, rec *httptest.ResponseRecorder) {
		req := httptest.NewRequest("GET", "/mcp", nil).WithContext(ctx)
		req.Header.Set("Authorization", e.bearer)
		req.Header.Set("Mcp-Session-Id", "sess\nowned")
		e.h.ServeHTTP(rec, req)
	})
	if got := rec.Header().Get("Mcp-Session-Id"); got != "sess" {
		t.Fatalf("Mcp-Session-Id = %q, want sess", got)
	}
}
func TestMCPSessionIDCutsControlBytes(t *testing.T) {
	e := newHTTPEnv(t, nil, nil)
	for _, tc := range []struct{ raw, want string }{{"sess-123", "sess-123"}, {"sess\x1b[31mred", "sess"}, {"sess\x7fbad", "sess"}, {"sess\x07bell", "sess"}} {
		if got := e.serveRec("POST", tc.raw, initBody).Header().Get("Mcp-Session-Id"); got != tc.want {
			t.Errorf("%q -> %q, want %q", tc.raw, got, tc.want)
		}
	}
}
func TestHTTPHandlerNilEncoderRefuses(t *testing.T) {
	s, _, _ := newTestServer(t)
	srv := httptest.NewServer(NewHTTPHandler(s, nil, nil))
	defer srv.Close()
	resp, err := http.Post(srv.URL+"/mcp", "application/json", strings.NewReader(initBody))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 && resp.StatusCode != 503 {
		t.Fatalf("SECURITY: nil encoder answered %d", resp.StatusCode)
	}
}
func TestNilEncoderAnswers503(t *testing.T) {
	s, _, _ := newTestServer(t)
	rec, req := httptest.NewRecorder(), httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer x.y")
	NewHTTPHandler(s, nil, nil).ServeHTTP(rec, req)
	if rec.Code != 503 {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
}
func TestMCPTokenScopeEnforced(t *testing.T) {
	e := newHTTPEnv(t, nil, nil)
	sessB, _ := addEngine(t, e.mux, nil, defaultProvider())
	tokB, _ := e.mint(t, func(c *auth.Claims) { c.Sessions = []ids.SessionID{sessB} })
	if code, parsed, raw := e.postJSON(t, tokB, "", runShellMsg(1, sessB, "turn")); code != 200 || parsed["error"] != nil || !strings.Contains(raw, "mcp-hello") {
		t.Fatalf("happy path failed: %d %s", code, raw)
	}
	tokA, _ := e.mint(t, func(c *auth.Claims) { c.Sessions = []ids.SessionID{e.sess} })
	if code, _, raw := e.postJSON(t, tokA, "", runShellMsg(1, sessB, "turn")); !mcpRefused(code, raw) {
		t.Fatalf("SECURITY: session A token drove session B: %d %s", code, raw)
	}
}
func TestMCPCommandScopeEnforced(t *testing.T) {
	e := newHTTPEnv(t, nil, nil)
	tok, _ := e.mint(t, func(c *auth.Claims) { c.Sessions = []ids.SessionID{e.sess}; c.Commands = []string{"SendInput"} })
	if code, parsed, raw := e.postJSON(t, tok, "", runShellMsg(1, e.sess, "turn")); code != 200 || parsed["error"] != nil || !strings.Contains(raw, "mcp-hello") {
		t.Fatalf("happy path failed: %d %s", code, raw)
	}
	for _, req := range []map[string]any{callTool(1, "harness.cancel_turn", map[string]any{"sessionId": string(e.sess)}), callTool(1, "harness.set_model", map[string]any{"sessionId": string(e.sess), "model": "giant"})} {
		if code, _, raw := e.postJSON(t, tok, "", req); !mcpRefused(code, raw) {
			t.Fatalf("SECURITY: narrow token ran forbidden verb: %d %s", code, raw)
		}
	}
}
func TestMcpPostRejectsDuplicateKeys(t *testing.T) {
	e := newHTTPEnv(t, nil, nil)
	if resp, raw := e.postRaw(t, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); resp.StatusCode != 200 || strings.Contains(raw, `"error"`) {
		t.Fatalf("happy path = %d %s", resp.StatusCode, raw)
	}
	if resp, raw := e.postRaw(t, `{"jsonrpc":"1.0","jsonrpc":"2.0","id":1,"method":"tools/list"}`); !mcpRefused(resp.StatusCode, raw) {
		t.Errorf("SECURITY: duplicate jsonrpc key accepted: %d %s", resp.StatusCode, raw)
	}
}
func TestMcpPostRejectsCaseFoldedKeys(t *testing.T) {
	if resp, raw := newHTTPEnv(t, nil, nil).postRaw(t, `{"JSONRPC":"2.0","ID":1,"METHOD":"tools/list"}`); !mcpRefused(resp.StatusCode, raw) {
		t.Errorf("SECURITY: case-folded keys accepted: %d %s", resp.StatusCode, raw)
	}
}
func TestMCPArgsRedNestedAmbiguityRefused(t *testing.T) {
	e := newHTTPEnv(t, nil, nil)
	if resp, raw := e.postRaw(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"harness.cancel_turn","arguments":{"sessionId":%q,"note":"clean"}}}`, e.sess)); resp.StatusCode != 200 || strings.Contains(raw, `"error"`) {
		t.Fatalf("happy path = %d %s", resp.StatusCode, raw)
	}
	for _, args := range []string{fmt.Sprintf(`{"sessionId":%q,"meta":{"x":1,"x":2}}`, e.sess), fmt.Sprintf(`{"sessionId":%q,"meta":{"X":1,"x":2}}`, e.sess)} {
		resp, raw := e.postRaw(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"harness.cancel_turn","arguments":%s}}`, args))
		var parsed struct{ Error *mcp.RPCError }
		_ = json.Unmarshal([]byte(raw), &parsed)
		if resp.StatusCode != 400 || parsed.Error == nil || parsed.Error.Code != mcp.ErrInvalidRequest {
			t.Errorf("SECURITY: nested ambiguity accepted: %d %s", resp.StatusCode, raw)
		}
	}
}
func TestMCPGETStreamEndsOnRevoke(t *testing.T) {
	e := newHTTPEnv(t, nil, func(h *HTTPHandler) { h.recheck = 20 * time.Millisecond })
	resp, _ := e.doRaw(t, "GET", e.bearer, "", "", "")
	defer resp.Body.Close()
	e.rl.Revoke(e.jti)
	done := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, resp.Body); close(done) }()
	waitCh(t, done, 2*time.Second, "GET stream outlived revoked token")
}

func testRevokedBeforeWrite(t *testing.T) {
	started, release := make(chan struct{}, 1), make(chan struct{})
	e := newHTTPEnv(t, gatedProvider(started, func(ctx context.Context, ch chan<- provider.StreamEvent) {
		select {
		case <-release:
			for _, ev := range says("secret-post-revoke-output") {
				ch <- ev
			}
		case <-ctx.Done():
		}
	}), nil)
	resCh := startAsyncTurn(t, e, e.tok, "mcp-rev")
	<-started
	e.rl.Revoke(e.jti)
	close(release)
	if res := <-resCh; res.code != 401 || strings.Contains(res.body, "secret-post-revoke-output") {
		t.Errorf("got %d %q, want 401 with no output", res.code, res.body)
	}
}
func testRevokedWhileBlocked(t *testing.T) {
	started, cancelled := make(chan struct{}, 1), make(chan struct{})
	e := newHTTPEnv(t, gatedProvider(started, func(ctx context.Context, _ chan<- provider.StreamEvent) { <-ctx.Done(); close(cancelled) }), func(h *HTTPHandler) { h.recheck = 15 * time.Millisecond })
	resCh := startAsyncTurn(t, e, e.tok, "mcp-rev-abort")
	<-started
	e.rl.Revoke(e.jti)
	select {
	case res := <-resCh:
		if res.code != 401 {
			t.Fatalf("status = %d, want 401", res.code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("POST did not return 401 after revocation")
	}
	waitCh(t, cancelled, 2*time.Second, "engine turn not cancelled after revocation")
}
func TestMCPPostStopsOnMidTurnRevocation(t *testing.T) {
	t.Run("revoked before response write", testRevokedBeforeWrite)
	t.Run("revoked while provider blocked aborts turn", testRevokedWhileBlocked)
}
func TestHTTPCancelReachesOtherPOST(t *testing.T) {
	e := newHTTPEnv(t, hangingProvider(), nil)
	events, done := e.bus.Subscribe(t.Context()), startAsyncTurn(t, e, e.tok, "mcp-1")
	time.Sleep(150 * time.Millisecond)
	e.postJSON(t, e.tok, "mcp-1", cancelMsg(1))
	if !waitTurnEnded(events, 3*time.Second) {
		t.Fatal("turn still running after cancel POST")
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("cancelled call POST never answered")
	}
}
func TestHTTPCancelOtherOwnerIgnored(t *testing.T) {
	e := newHTTPEnv(t, hangingProvider(), nil)
	events := e.bus.Subscribe(t.Context())
	stranger, _ := e.mint(t, nil)
	done := startAsyncTurn(t, e, e.tok, "mcp-1")
	time.Sleep(150 * time.Millisecond)
	e.postJSON(t, stranger, "mcp-1", cancelMsg(1))
	e.postJSON(t, e.tok, "mcp-2", cancelMsg(1))
	if waitTurnEnded(events, 400*time.Millisecond) {
		t.Fatal("SECURITY: other owner/session cancel ended turn")
	}
	e.postJSON(t, e.tok, "mcp-1", cancelMsg(1))
	if !waitTurnEnded(events, 3*time.Second) {
		t.Fatal("owner cancel did not end turn")
	}
	<-done
}
func TestHTTPDuplicateIDAcrossPOSTs(t *testing.T) {
	e := newHTTPEnv(t, hangingProvider(), nil)
	done := startAsyncTurn(t, e, e.tok, "mcp-1")
	time.Sleep(150 * time.Millisecond)
	if _, m, _ := e.postJSON(t, e.tok, "mcp-1", rpcReq(1, "tools/list", nil)); m["error"] == nil {
		t.Fatalf("reused id answered across POSTs: %v", m)
	}
	e.postJSON(t, e.tok, "mcp-1", cancelMsg(1))
	<-done
}
func TestHTTPEventsResourceReplays(t *testing.T) {
	e := newHTTPEnv(t, nil, nil)
	for _, txt := range []string{"one", "two", "three"} {
		_, _ = e.bus.Publish(control.TextDelta{Text: txt}, "")
	}
	msg := readEventsMsg(1, "harness/v1://session/"+string(e.sess)+"/events?since=2")
	tok, _ := e.mint(t, func(c *auth.Claims) { c.Sessions = []ids.SessionID{e.sess} })
	if code, m, raw := e.postJSON(t, tok, "", msg); code != 200 || len(eventsText(t, m)) != 1 || eventsText(t, m)[0].ID != 3 {
		t.Fatalf("events replay = %d %s", code, raw)
	}
	other, _ := e.mint(t, func(c *auth.Claims) { c.Sessions = []ids.SessionID{ids.NewSessionID()} })
	if code, _, raw := e.postJSON(t, other, "", msg); !mcpRefused(code, raw) || strings.Contains(raw, "three") {
		t.Fatalf("out-of-scope bearer read events: %d %s", code, raw)
	}
}
func paddedToolsList(n int) string {
	const head, tail = `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"pad":"`, `"}}`
	return head + strings.Repeat("x", n-len(head)-len(tail)) + tail
}
func TestHTTPPOSTBodyAtTheCapIsServed(t *testing.T) {
	e := newHTTPEnv(t, nil, nil)
	if resp, raw := e.postRaw(t, paddedToolsList(gate.MaxCommandBytes)); resp.StatusCode != 200 || !strings.Contains(raw, `"tools"`) {
		t.Fatalf("at cap = %d %.200s", resp.StatusCode, raw)
	}
	if resp, _ := e.postRaw(t, paddedToolsList(gate.MaxCommandBytes+1)); resp.StatusCode != 413 {
		t.Fatalf("over cap = %d, want 413", resp.StatusCode)
	}
}
func TestHTTPPOSTBodyIsOneJSONValue(t *testing.T) {
	e := newHTTPEnv(t, nil, nil)
	var one map[string]any
	if resp, raw := e.postRaw(t, "{\n  \"jsonrpc\": \"2.0\",\n  \"id\": 1,\n  \"method\": \"tools/list\"\n}\n"); resp.StatusCode != 200 || json.Unmarshal([]byte(raw), &one) != nil || one["result"] == nil {
		t.Fatalf("pretty-printed = %d %s", resp.StatusCode, raw)
	}
	if _, raw := e.postRaw(t, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`+"\n"+`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`); json.Unmarshal([]byte(raw), &one) != nil || one["error"] == nil {
		t.Fatalf("two messages answered %q", raw)
	}
}
func TestHTTPToolCallsRunAsTokenClass(t *testing.T) {
	for _, tc := range []struct {
		server, token control.IdentityClass
		answered      bool
	}{{control.IdentityHuman, control.IdentityAgent, false}, {control.IdentityAgent, control.IdentityHuman, true}} {
		t.Run(tc.token.String(), func(t *testing.T) {
			e := newHTTPEnv(t, nil, nil)
			e.s.IdentityClass = tc.server
			tok, _ := e.mint(t, func(c *auth.Claims) { c.IdentityClass = tc.token })
			call := ids.NewCallID()
			answers, unsub := e.mux.Subscribe(e.sess, call)
			defer unsub()
			_, _, raw := e.postJSON(t, tok, "", callTool(1, "harness.answer_permission", map[string]any{"sessionId": string(e.sess), "callId": string(call), "decision": "allow"}))
			select {
			case a := <-answers:
				if !tc.answered {
					t.Fatalf("%s answered prompt: %+v (%s)", tc.token, a, raw)
				}
			default:
				if tc.answered {
					t.Fatalf("%s answer did not reach prompt: %s", tc.token, raw)
				}
			}
		})
	}
}
func TestHTTPToolCallsDispatchAsTokenPrincipal(t *testing.T) {
	e := newHTTPEnv(t, hangingProvider(), nil)
	tok, jti := e.mint(t, func(c *auth.Claims) { c.IdentityClass = control.IdentityAgent })
	other, _ := e.mint(t, nil)
	if _, _, raw := e.postJSON(t, tok, "mcp-1", runShellMsg(1, e.sess, "none")); !strings.Contains(raw, "Dispatched") {
		t.Fatalf("first call: %s", raw)
	}
	defer e.postJSON(t, tok, "mcp-1", callTool(9, "harness.cancel_turn", map[string]any{"sessionId": string(e.sess)}))
	for _, caller := range []string{tok, other} {
		if _, _, raw := e.postJSON(t, caller, "mcp-1", runShellMsg(2, e.sess, "none")); !strings.Contains(raw, "another client is sending input") || strings.Contains(raw, string(jti)) || strings.Contains(raw, "cli_") {
			t.Fatalf("second call leaked or wrong error: %s", raw)
		}
	}
	callID := ids.NewCallID()
	_, unsub := e.mux.Subscribe(e.sess, callID)
	defer unsub()
	ansMsg := callTool(3, "harness.answer_permission", map[string]any{"sessionId": string(e.sess), "callId": string(callID), "decision": "allow"})
	if _, _, raw := e.postJSON(t, tok, "mcp-1", ansMsg); !strings.Contains(raw, multiplex.ErrAgentCannotSelfApprove.Error()) {
		t.Errorf("self-approval not refused: %s", raw)
	}
	otherAgent, _ := e.mint(t, func(c *auth.Claims) { c.IdentityClass = control.IdentityAgent })
	if _, _, raw := e.postJSON(t, otherAgent, "mcp-1", ansMsg); !strings.Contains(raw, multiplex.ErrHumanAnswerRequired.Error()) {
		t.Errorf("other agent not refused: %s", raw)
	}
}
func TestGETStreamsCappedPerToken(t *testing.T) {
	e := newHTTPEnv(t, nil, func(h *HTTPHandler) { h.Seats = control.NewSeatTable() })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for i := 1; i <= 17; i++ {
		req, _ := http.NewRequestWithContext(ctx, "GET", e.srv.URL+"/mcp", nil)
		req.Header.Set("Authorization", e.bearer)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if want := map[bool]int{false: 200, true: 429}[i == 17]; resp.StatusCode != want {
			t.Fatalf("GET stream %d: status %d, want %d", i, resp.StatusCode, want)
		}
	}
}
func TestMCPPostContentTypeParity(t *testing.T) {
	e, core := newHTTPEnv(t, nil, nil), httptest.NewServer(mcp.NewServer())
	defer core.Close()
	const body = `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	for _, ct := range []string{"", "application/json", "Application/JSON; charset=utf-8", "application/vnd.api+json", "text/calendar+json", "text/plain", "application/jsonp", "application/x-www-form-urlencoded", "application/json; charset=\"unclosed"} {
		want := !handler.IsJSONContentType(ct)
		hResp, _ := e.doRaw(t, "POST", e.bearer, ct, "", body)
		req, _ := http.NewRequest("POST", core.URL, strings.NewReader(body))
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		req.Header.Set("Accept", "application/json, text/event-stream")
		cResp, err := core.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		cResp.Body.Close()
		if (hResp.StatusCode == 415) != want || (cResp.StatusCode == 415) != want {
			t.Errorf("ct=%q: harness=%d core=%d wantRefused=%v", ct, hResp.StatusCode, cResp.StatusCode, want)
		}
	}
}

type parityAnswer struct {
	Status, Code      int
	Message, Revision string
}

func doParity(t *testing.T, srv *httptest.Server, method, url, body, bearer string, header []string) parityAnswer {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, _ := http.NewRequest(method, url, rd)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if bearer != "" {
		req.Header.Set("Authorization", bearer)
	}
	for _, v := range header {
		req.Header.Add(mcp.ProtocolVersionHeader, v)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if method == "GET" && resp.StatusCode == 200 {
		return parityAnswer{Status: 200}
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	var parsed struct {
		Result struct{ ProtocolVersion string }
		Error  *mcp.RPCError
	}
	got := parityAnswer{Status: resp.StatusCode}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") && json.Unmarshal(raw, &parsed) == nil {
		got.Revision = parsed.Result.ProtocolVersion
		if parsed.Error != nil {
			got.Code, got.Message = parsed.Error.Code, parsed.Error.Message
		}
	}
	return got
}
func TestMCPProtocolParity(t *testing.T) {
	e, coreSrv := newHTTPEnv(t, nil, nil), mcp.NewServer()
	core, coreSSE := httptest.NewServer(coreSrv), httptest.NewServer(coreSrv.ServeSSE("/mcp"))
	defer core.Close()
	defer coreSSE.Close()
	for _, tc := range []struct {
		name, body string
		header     []string
	}{
		{"init negotiated", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`, nil},
		{"init unknown", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"1999-01-01"}}`, nil},
		{"init empty", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`, nil},
		{"init ignores header", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`, []string{"1999-01-01"}},
		{"unknown tool", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"no.such.tool","arguments":{}}}`, nil},
		{"unsupported header", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"no.such.tool"}}`, []string{"1999-01-01"}},
		{"repeated header", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"no.such.tool"}}`, []string{"2025-06-18", "2025-06-18"}},
		{"supported header", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"no.such.tool"}}`, []string{"2025-06-18"}},
		{"dup envelope key", `{"jsonrpc":"1.0","jsonrpc":"2.0","id":4,"method":"tools/list"}`, nil},
		{"folded envelope key", `{"JSONRPC":"2.0","id":4,"method":"tools/list"}`, nil},
		{"dup deep params", `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"x","arguments":{"m":{"k":1,"k":2}}}}`, nil},
		{"not JSON", `{nope`, nil},
		{"wrong jsonrpc", `{"jsonrpc":"1.0","id":5,"method":"tools/list"}`, nil},
		{"missing jsonrpc", `{"id":5,"method":"tools/list"}`, nil},
		{"object id", `{"jsonrpc":"2.0","id":{"a":1},"method":"tools/list"}`, nil},
		{"array id", `{"jsonrpc":"2.0","id":[1],"method":"tools/list"}`, nil},
		{"wrong jsonrpc + bad header", `{"jsonrpc":"1.0","id":5,"method":"tools/list"}`, []string{"1999-01-01"}},
		{"missing method", `{"jsonrpc":"2.0","id":5}`, nil},
		{"notif no jsonrpc", `{"method":"notifications/cancelled","params":{"requestId":1}}`, nil},
		{"ping", `{"jsonrpc":"2.0","id":6,"method":"ping"}`, nil},
		{"batch", `[{"jsonrpc":"2.0","id":7,"method":"tools/list"}]`, nil},
		{"per-req header no meta", `{"jsonrpc":"2.0","id":8,"method":"tools/list"}`, []string{"2026-07-28"}},
		{"pretty-printed", "{\n  \"jsonrpc\": \"2.0\",\n  \"id\": 10,\n  \"method\": \"tools/list\"\n}", nil},
		{"two messages", "{\"jsonrpc\":\"2.0\",\"id\":11,\"method\":\"ping\"}\n{\"jsonrpc\":\"2.0\",\"id\":12,\"method\":\"ping\"}", nil},
		{"meta no header", `{"jsonrpc":"2.0","id":9,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, want := doParity(t, e.srv, "POST", e.srv.URL+"/mcp", tc.body, e.bearer, tc.header), doParity(t, core, "POST", core.URL, tc.body, "", tc.header); got != want {
				t.Errorf("harness %+v != core/mcp %+v", got, want)
			}
		})
	}
	for _, header := range [][]string{{"1999-01-01"}, {"2025-06-18", "2025-11-25"}} {
		if got, want := doParity(t, e.srv, "GET", e.srv.URL+"/mcp", "", e.bearer, header), doParity(t, coreSSE, "GET", coreSSE.URL+"/mcp", "", "", header); got != want {
			t.Errorf("GET %q: harness %+v != core/mcp %+v", header, got, want)
		}
	}
}
func TestHTTPRefusesPerRequestRevision(t *testing.T) {
	e := newHTTPEnv(t, nil, nil)
	req, _ := http.NewRequest("POST", e.srv.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`))
	for k, v := range map[string]string{"Authorization": e.bearer, "Content-Type": "application/json", mcp.ProtocolVersionHeader: "2026-07-28", mcp.MethodHeader: "tools/list"} {
		req.Header.Set(k, v)
	}
	resp, err := e.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var body struct {
		ID    json.RawMessage
		Error *struct {
			Code int
			Data struct{ Supported []string }
		}
	}
	if err := json.Unmarshal(raw, &body); err != nil || body.Error == nil || resp.StatusCode != 400 || body.Error.Code != mcp.ErrUnsupportedProtocolVersion || string(body.ID) != "1" || !slices.Equal(body.Error.Data.Supported, mcp.HandshakeProtocolVersions()) {
		t.Fatalf("status %d body %s", resp.StatusCode, raw)
	}
}

func TestMalformedRequestsAreRefusedWithTheirCause(t *testing.T) {
	s, sess, _ := newTestServer(t)
	gone := string(ids.NewSessionID())
	numbered := map[string]any{"sessionId": 7, "prompt": "hi"}
	for _, tc := range []struct {
		req  map[string]any
		code float64
		want string
	}{
		{rpcReq(1, "tools/call", map[string]any{"name": 7}), -32602, "bad params: json: cannot unmarshal number"},
		{callTool(1, "harness.cancel_turn", numbered), -32602, "json: cannot unmarshal number"},
		{callTool(1, "harness.run_agent_with_shell_access", numbered), -32602, "json: cannot unmarshal number"},
		{runShellMsg(1, "nope", "turn"), -32602, "ids: ulid: missing prefix or body"},
		{runShellMsg(1, ids.SessionID(gone), "turn"), -32602, "unknown session " + gone},
		{rpcReq(1, "resources/read", map[string]any{"uri": 7}), -32602, "json: cannot unmarshal number"},
		{readEventsMsg(1, "harness/v1://session/"+gone+"/events"), -32602, "unknown session: " + gone},
		{readEventsMsg(1, "harness/v1://session/nope/events"), -32602, "invalid session id in harness/v1://session/nope/events"},
		{readEventsMsg(1, "harness/v1://session/"+string(sess)+"/events?since=1&since=2"), -32602, "events URI takes one since=<id> parameter"},
		{readEventsMsg(1, "harness/v1://session/"+string(sess)+"/events?limit=3"), -32602, "events URI takes one since=<id> parameter"},
		{readEventsMsg(1, "harness/v1://nothing"), -32602, "unknown URI: harness/v1://nothing"},
	} {
		errObj, _ := runMCPRequest(t, s, tc.req)["error"].(map[string]any)
		if msg, _ := errObj["message"].(string); errObj["code"] != tc.code || !strings.Contains(msg, tc.want) {
			t.Errorf("%v answered %v, want %v with %q", tc.req["params"], errObj, tc.code, tc.want)
		}
	}
	quiet := readEventsMsg(2, "harness/v1://session/"+string(sess)+"/events")
	if got := eventsText(t, runMCPRequest(t, s, quiet)); got == nil || len(got) != 0 {
		t.Errorf("a session with no events read as %#v, want an empty list", got)
	}
}

func TestPromptsListAndTurnSummaryReportWhatTheyWereGiven(t *testing.T) {
	s, _, _ := newTestServer(t)
	s.Catalog.Skills = func() []skillmd.Tier1 {
		return []skillmd.Tier1{{Name: "deploy", Description: "Ship it"}, {Name: "review", Description: "Read it"}}
	}
	prompts, _ := json.Marshal(runMCPRequest(t, s, rpcReq(1, "prompts/list", nil))["result"])
	if string(prompts) != `{"prompts":[{"description":"Ship it","name":"deploy"},{"description":"Read it","name":"review"}]}` {
		t.Errorf("prompts/list = %s", prompts)
	}
	var turn turnSummary
	for _, ev := range []control.Event{
		control.TextDelta{Text: "Do"}, control.ToolCallStarted{Tool: "bash"}, control.CostIncremented{USD: 0.25},
		control.ToolCallStarted{Tool: "read"}, control.CostIncremented{USD: 0.5}, control.TextDelta{Text: "ne"},
	} {
		if done, err := turn.apply(ev); done || err != nil {
			t.Fatalf("%T ended the turn: %v, %v", ev, done, err)
		}
	}
	if turn.text.String() != "Done" || !slices.Equal(turn.toolCalls, []string{"bash", "read"}) || turn.cost != 0.75 {
		t.Errorf("summary = %q, %v, %v", turn.text.String(), turn.toolCalls, turn.cost)
	}
	if done, err := turn.apply(control.TurnEnded{}); !done || err != nil {
		t.Errorf("a clean TurnEnded gave %v, %v", done, err)
	}
	if got := requestKey(func() {}); !strings.HasPrefix(got, "0x") {
		t.Errorf("requestKey of an unencodable id = %q, want its printed form", got)
	}
	cli := s.newClient()
	if _, open := <-cli.Subscribe(t.Context()); open || cli.Send(t.Context(), control.CancelTurn{}) != nil || cli.Close() != nil {
		t.Error("the MCP client stub delivered an event or failed a no-op")
	}
}

func TestHTTPRefusesAForeignHostOriginTokenAndMethod(t *testing.T) {
	e := newHTTPEnv(t, nil, func(h *HTTPHandler) {
		h.AllowedHosts, h.AllowedOrigins = []string{"harness.test"}, []string{"https://app.test"}
	})
	for _, tc := range []struct {
		name, method, host, origin, bearer string
		code                               int
		want                               string
	}{
		{"foreign host", "POST", "evil.test", "", e.bearer, 403, i18n.ReasonCrossOriginHost.Text(t.Context())},
		{"foreign origin", "POST", "harness.test", "https://evil.test", e.bearer, 403, i18n.ReasonOriginRefused.Text(t.Context())},
		{"forged token", "POST", "harness.test", "https://app.test", e.bearer + "x", 401, "Unauthorized"},
		{"unsupported method", "PUT", "harness.test", "https://app.test", e.bearer, 405, "Method Not Allowed"},
	} {
		req, rec := httptest.NewRequest(tc.method, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)), httptest.NewRecorder()
		req.Host = tc.host
		req.Header.Set("Authorization", tc.bearer)
		req.Header.Set("Content-Type", "application/json")
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		e.h.ServeHTTP(rec, req)
		if rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.want) || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: %d %q (Cache-Control %q), want %d with %q", tc.name, rec.Code, rec.Body.String(), rec.Header().Get("Cache-Control"), tc.code, tc.want)
		}
	}
}
