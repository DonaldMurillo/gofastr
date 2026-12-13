package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/auth"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/multiplex"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/resources"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/engine"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
)

// Property: a harness capability token's Sessions and Commands claims gate
// the MCP streamable-HTTP transport exactly as they gate REST
// (rest_security_test.go pins both dimensions) and the WS connect path
// (ws.go checks AllowsSession at upgrade). The recon pass found that
// http.go::verifyBearer DISCARDS the verified claim set
// (`_, err := auth.Verify(...)`), so on POST /mcp any signature-valid token
// can drive any session via any tool — including
// harness.run_agent_with_shell_access, the tool whose own description calls
// it LLM-mediated RCE.

// mintHTTPScopeToken encodes a claim set with sane defaults for these tests.
func mintHTTPScopeToken(t *testing.T, enc *auth.Encoder, mutate func(*auth.Claims)) string {
	t.Helper()
	c := auth.Claims{
		Ver:           auth.VerCurrent,
		JTI:           ids.NewJTI(),
		IdentityClass: control.IdentityHuman,
		ExpiresAt:     time.Now().Add(time.Hour).Unix(),
	}
	if mutate != nil {
		mutate(&c)
	}
	tok, err := enc.Encode(c)
	if err != nil {
		t.Fatalf("encode token: %v", err)
	}
	return tok
}

// callMCPTool POSTs one tools/call JSON-RPC request with the given bearer.
func callMCPTool(t *testing.T, srv *httptest.Server, tok, tool string, args map[string]any) (int, map[string]any, string) {
	t.Helper()
	argsJSON, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, tool, argsJSON)
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/mcp", strings.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("POST /mcp: %v", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	var parsed map[string]any
	_ = json.Unmarshal(raw, &parsed)
	return resp.StatusCode, parsed, string(raw)
}

// mcpRefused reports whether the transport refused the call, either at the
// HTTP layer (401/403) or as a JSON-RPC error object.
func mcpRefused(code int, parsed map[string]any) bool {
	if code == http.StatusUnauthorized || code == http.StatusForbidden {
		return true
	}
	if parsed == nil {
		return false
	}
	_, ok := parsed["error"]
	return ok
}

// TestMCPTokenScopeEnforced: a token bound to session A must not drive live
// session B through POST /mcp tools/call, mirroring the REST pin.
func TestMCPTokenScopeEnforced(t *testing.T) {
	s, sessA, mux := newTestServer(t)

	// A second live engine on the same mux: session B.
	sessB := ids.NewSessionID()
	busB := engine.NewBus(sessB)
	regB := tool.NewRegistry()
	engB := engine.NewEngine(sessB, busB, fakeProvider{}, "fake", engine.NewDispatcher(busB, regB))
	mux.RegisterEngine(engB)
	t.Cleanup(func() { busB.Close() })

	secret, err := auth.GenerateSecret()
	if err != nil {
		t.Fatalf("secret: %v", err)
	}
	enc := auth.NewEncoder(secret)
	h := NewHTTPHandler(s, enc, auth.NewRevocationList())
	srv := httptest.NewServer(h)
	defer srv.Close()

	// Happy guard: a token scoped to B drives B and gets the turn's text.
	fullTok := mintHTTPScopeToken(t, enc, func(c *auth.Claims) {
		c.Sessions = []ids.SessionID{sessB}
	})
	code, parsed, raw := callMCPTool(t, srv, fullTok, "harness.run_agent_with_shell_access",
		map[string]any{"sessionId": string(sessB), "prompt": "hi", "wait": "turn"})
	if code != http.StatusOK || parsed["error"] != nil || !strings.Contains(raw, "mcp-hello") {
		t.Fatalf("happy path: a session-B token must drive session B (status=%d body=%s)", code, raw)
	}

	// Attack: token scoped to session A only, driving session B.
	narrowTok := mintHTTPScopeToken(t, enc, func(c *auth.Claims) {
		c.Sessions = []ids.SessionID{sessA}
	})
	code, parsed, raw = callMCPTool(t, srv, narrowTok, "harness.run_agent_with_shell_access",
		map[string]any{"sessionId": string(sessB), "prompt": "cross-session drive", "wait": "turn"})
	if !mcpRefused(code, parsed) {
		t.Fatalf("SECURITY: [mcp-http-scope] a Sessions=[A] bearer token ran the agent turn on session B "+
			"via POST /mcp (status=%d body=%s). verifyBearer discards the verified claims, so the client-chosen "+
			"tools/call sessionId selects any engine. rest.go enforces AllowsSession on the same commands; "+
			"http.go must too.", code, raw)
	}
}

// TestMCPCommandScopeEnforced: a token whose Commands claim omits a command
// kind must be refused when it reaches that kind through a tool.
func TestMCPCommandScopeEnforced(t *testing.T) {
	s, sessA, _ := newTestServer(t)

	secret, err := auth.GenerateSecret()
	if err != nil {
		t.Fatalf("secret: %v", err)
	}
	enc := auth.NewEncoder(secret)
	h := NewHTTPHandler(s, enc, auth.NewRevocationList())
	srv := httptest.NewServer(h)
	defer srv.Close()

	inputOnlyTok := mintHTTPScopeToken(t, enc, func(c *auth.Claims) {
		c.Sessions = []ids.SessionID{sessA}
		c.Commands = []string{"SendInput"}
	})

	// Happy guard: SendInput (the allowed kind) still runs on its own session.
	code, parsed, raw := callMCPTool(t, srv, inputOnlyTok, "harness.run_agent_with_shell_access",
		map[string]any{"sessionId": string(sessA), "prompt": "hi", "wait": "turn"})
	if code != http.StatusOK || parsed["error"] != nil || !strings.Contains(raw, "mcp-hello") {
		t.Fatalf("happy path: a SendInput-only token must still run SendInput (status=%d body=%s)", code, raw)
	}

	// Attack 1: CancelTurn on the token's own session. The mux handles this
	// verb cleanly (returns nil), so today the tool answers plain "ok" —
	// the command-scope claim is never consulted.
	code, parsed, raw = callMCPTool(t, srv, inputOnlyTok, "harness.cancel_turn",
		map[string]any{"sessionId": string(sessA)})
	if !mcpRefused(code, parsed) {
		t.Fatalf("SECURITY: [mcp-cmd-scope] a Commands=[SendInput] bearer token executed CancelTurn via "+
			"POST /mcp harness.cancel_turn (status=%d body=%s). ws.go dispatches the same verbs; rest.go "+
			"enforces AllowsCommand per command kind; the MCP transport must map each tool to its kind "+
			"and check the claim.", code, raw)
	}

	// Attack 2: SetModel. The mux currently returns ErrUnhandledCommand for
	// it (composition layer owns it), which refuses the call for an
	// unrelated reason — pinned here so the verb can never regress to "ok"
	// while scope enforcement is still missing.
	code, parsed, raw = callMCPTool(t, srv, inputOnlyTok, "harness.set_model",
		map[string]any{"sessionId": string(sessA), "model": "giant"})
	if !mcpRefused(code, parsed) {
		t.Fatalf("SECURITY: [mcp-cmd-scope] a Commands=[SendInput] bearer token executed SetModel via "+
			"POST /mcp harness.set_model (status=%d body=%s).", code, raw)
	}
}

// POST /mcp decodes each JSON-RPC line under strict top-level key
// rules: duplicate and case-folded keys resolve last-wins under stdlib
// json, so the request would execute under a body any first-read
// intermediary (first-wins proxy, audit logger) parsed differently.
// The envelope and every params/args decode go through
// handler.UnmarshalStrict and answer -32700/-32602 instead of executing.

// postRawMCP POSTs a raw JSON-RPC body (attacker-controlled bytes) with
// the given bearer.
func postRawMCP(t *testing.T, srv *httptest.Server, tok, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/mcp", strings.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("POST /mcp: %v", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return resp.StatusCode, string(raw)
}

// mcpRawRefused: HTTP-level refusal or a JSON-RPC error object.
func mcpRawRefused(code int, body string) bool {
	if code == http.StatusBadRequest || code == http.StatusUnauthorized || code == http.StatusForbidden {
		return true
	}
	return strings.Contains(body, `"error"`)
}

// strictKeysMCPServer stands up the POST /mcp surface with a scope token
// and proves the happy path: the well-formed shape of the strict-key
// legs' request returns a result, so a refusal there can only come from
// key strictness, not plumbing. The bearer is orthogonal to the decode
// gap; the requests carry one only because the transport now refuses to
// serve without an encoder. A strict-decode refusal with the bearer
// present is the cleanest proof the smuggled body reached the JSON-RPC
// dispatcher.
func strictKeysMCPServer(t *testing.T) (*httptest.Server, string) {
	s, _, _ := newTestServer(t)
	enc := auth.NewEncoder(mustTestSecret(t))
	h := NewHTTPHandler(s, enc, auth.NewRevocationList())
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	tok := mintHTTPScopeToken(t, enc, nil)
	code, raw := postRawMCP(t, srv, tok, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if code != http.StatusOK || strings.Contains(raw, `"error"`) {
		t.Fatalf("happy path: well-formed request must return a result (status=%d body=%s)", code, raw)
	}
	return srv, tok
}

// TestMcpPostRejectsDuplicateKeys: exact duplicate "jsonrpc" keys —
// wire-level last-wins on the JSON-RPC envelope.
func TestMcpPostRejectsDuplicateKeys(t *testing.T) {
	srv, tok := strictKeysMCPServer(t)
	code, raw := postRawMCP(t, srv, tok, `{"jsonrpc":"1.0","jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if !mcpRawRefused(code, raw) {
		t.Errorf("SECURITY: [mcp-strict-keys] POST /mcp executed a JSON-RPC request with a "+
			"duplicate jsonrpc key: status=%d body=%.200s — duplicate top-level keys resolve "+
			"last-wins, so the method runs under a request any first-read intermediary parsed "+
			"differently; decode each line via handler.UnmarshalStrict and answer -32700", code, raw)
	}
}

// TestMcpPostRejectsCaseFoldedKeys: "JSONRPC"/"ID"/"METHOD" case-fold
// onto the tagged fields via stdlib json's tag-insensitive match — the
// request still executes; survives a dedup-only fix.
func TestMcpPostRejectsCaseFoldedKeys(t *testing.T) {
	srv, tok := strictKeysMCPServer(t)
	code, raw := postRawMCP(t, srv, tok, `{"JSONRPC":"2.0","ID":1,"METHOD":"tools/list"}`)
	if !mcpRawRefused(code, raw) {
		t.Errorf("SECURITY: [mcp-strict-keys] POST /mcp executed a JSON-RPC request with "+
			"case-folded top-level keys: status=%d body=%.200s — case-folded keys still match their "+
			"tags, so the method runs under a request any first-read intermediary parsed differently; "+
			"decode each line via handler.UnmarshalStrict and answer -32700", code, raw)
	}
}

// Pins [mcp-nil-encoder-fail-open], found by the 2026-09-04 red-probe
// round; fixed in http.go ServeHTTP answering 503 on every request when
// no auth encoder is configured.
// Property: an HTTP-mounted agent-tool surface must fail closed when no
// auth encoder is configured — refuse requests, never silently fall back
// to stdio's "the process boundary is the check" trust model over TCP.
// Surfaces: mcpserver/http.go::ServeHTTP (the refusal), ::NewHTTPHandler
// (still constructible with nil for tests/local wiring; it just cannot
// serve), ::handlePOST (never reached without verified claims).
func TestHTTPHandlerNilEncoderRefuses(t *testing.T) {
	s, _, _ := newTestServer(t)
	h := NewHTTPHandler(s, nil, nil)
	srv := httptest.NewServer(h)
	defer srv.Close()

	// One unauthenticated JSON-RPC call against the mounted surface.
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`
	resp, err := http.Post(srv.URL+"/mcp", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST /mcp: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("SECURITY: [mcp-nil-encoder-fail-open] HTTP MCP surface built with a nil encoder answered an unauthenticated JSON-RPC call with %d instead of refusing; tools/call (incl. run_agent_with_shell_access) is reachable with no auth over TCP", resp.StatusCode)
	}
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("SECURITY: [mcp-nil-encoder-fail-open] got 200: the initialize call executed unauthenticated")
	}
}

// A token revoked after the GET stream connected kept the stream open
// until the client left: the bearer was verified once, at connect
// (2026-10-27 bug bash, unrechecked). The recheck ticker re-verifies it.
func TestMCPGETStreamEndsOnRevoke(t *testing.T) {
	s, _, _ := newTestServer(t)
	enc := auth.NewEncoder(mustTestSecret(t))
	rl := auth.NewRevocationList()
	jti := ids.NewJTI()
	h := NewHTTPHandler(s, enc, rl)
	h.recheck = 20 * time.Millisecond
	bearer := "Bearer " + mintHTTPScopeToken(t, enc, func(c *auth.Claims) { c.JTI = jti })
	srv := httptest.NewServer(h)
	defer srv.Close()

	resp, err := srv.Client().Do(authedReq(t, http.MethodGet, srv.URL+"/mcp", bearer, "", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	rl.Revoke(jti)
	done := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, resp.Body); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the stream outlived its revoked token")
	}
}

type gatedProvider struct {
	started chan struct{}
	release chan struct{}
}

func (p *gatedProvider) Name() string { return "gated" }
func (p *gatedProvider) Chat(ctx context.Context, _ *provider.Request) (<-chan provider.StreamEvent, error) {
	ch := make(chan provider.StreamEvent, 2)
	go func() {
		defer close(ch)
		select {
		case p.started <- struct{}{}:
		default:
		}
		select {
		case <-p.release:
			ch <- provider.StreamEvent{Kind: provider.KindTextDelta, Text: "secret-post-revoke-output"}
			ch <- provider.StreamEvent{Kind: provider.KindStop, FinishReason: "stop"}
		case <-ctx.Done():
		}
	}()
	return ch, nil
}
func (*gatedProvider) Models(context.Context) ([]provider.Model, error) { return nil, nil }
func (*gatedProvider) TokenCount(context.Context, string, []provider.Message) (int, error) {
	return 0, nil
}

type blockingRevokeProvider struct {
	started   chan struct{}
	cancelled chan struct{}
}

func (*blockingRevokeProvider) Name() string { return "blocking" }
func (p *blockingRevokeProvider) Chat(ctx context.Context, _ *provider.Request) (<-chan provider.StreamEvent, error) {
	ch := make(chan provider.StreamEvent)
	go func() {
		defer close(ch)
		select {
		case p.started <- struct{}{}:
		default:
		}
		<-ctx.Done()
		close(p.cancelled)
	}()
	return ch, nil
}
func (*blockingRevokeProvider) Models(context.Context) ([]provider.Model, error) { return nil, nil }
func (*blockingRevokeProvider) TokenCount(context.Context, string, []provider.Message) (int, error) {
	return 0, nil
}

// TestMCPPostStopsOnMidTurnRevocation pins that a POST /mcp call running with
// wait=turn refuses with 401 and leaks no output if its token is revoked mid-turn,
// both when the turn finishes before a tick and when the provider stays blocked
// (where the recheck ticker aborts the POST and cancels the engine turn).
func TestMCPPostStopsOnMidTurnRevocation(t *testing.T) {
	t.Run("revoked before response write", func(t *testing.T) {
		prov := &gatedProvider{started: make(chan struct{}, 1), release: make(chan struct{})}
		srv, sess, rl, bearer, jti := newRevokeHTTPFixture(t, prov, 0)
		resCh := startMCPWaitTurn(t, srv.URL+"/mcp", bearer, "mcp-rev", sess)
		waitSignal(t, prov.started, "provider turn never started")
		rl.Revoke(jti)
		close(prov.release)
		res := <-resCh
		if res.err != nil {
			t.Fatalf("POST failed: %v", res.err)
		}
		if res.code != http.StatusUnauthorized || strings.Contains(res.body, "secret-post-revoke-output") {
			t.Errorf("POST wait=turn with mid-turn revoked token returned %d body=%q, want 401 with no output", res.code, res.body)
		}
	})

	t.Run("revoked while provider blocked aborts turn", func(t *testing.T) {
		prov := &blockingRevokeProvider{started: make(chan struct{}, 1), cancelled: make(chan struct{})}
		srv, sess, rl, bearer, jti := newRevokeHTTPFixture(t, prov, 15*time.Millisecond)
		resCh := startMCPWaitTurn(t, srv.URL+"/mcp", bearer, "mcp-rev-abort", sess)
		waitSignal(t, prov.started, "provider turn never started")
		rl.Revoke(jti)
		select {
		case res := <-resCh:
			if res.err != nil {
				t.Fatalf("POST failed: %v", res.err)
			}
			if res.code != http.StatusUnauthorized {
				t.Fatalf("POST status = %d, want 401", res.code)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("POST /mcp did not answer 401 promptly after mid-turn revocation")
		}
		waitSignal(t, prov.cancelled, "engine turn context was not cancelled after mid-turn revocation")
	})
}

type mcpPostResult struct {
	code int
	body string
	err  error
}

func newRevokeHTTPFixture(t *testing.T, prov provider.Provider, recheck time.Duration) (*httptest.Server, ids.SessionID, *auth.RevocationList, string, ids.JTI) {
	t.Helper()
	mux := multiplex.New()
	cat := resources.NewCatalog()
	sess := ids.NewSessionID()
	bus := engine.NewBus(sess)
	t.Cleanup(bus.Close)
	eng := engine.NewEngine(sess, bus, prov, "fake", engine.NewDispatcher(bus, tool.NewRegistry()))
	mux.RegisterEngine(eng)
	cat.RegisterEngine(eng)
	enc := auth.NewEncoder(mustTestSecret(t))
	rl := auth.NewRevocationList()
	h := NewHTTPHandler(New(mux, cat), enc, rl)
	h.recheck = recheck
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	jti := ids.NewJTI()
	bearer := "Bearer " + mintHTTPScopeToken(t, enc, func(c *auth.Claims) { c.JTI = jti })
	return srv, sess, rl, bearer, jti
}

func startMCPWaitTurn(t *testing.T, url, bearer, mcpSess string, sess ids.SessionID) <-chan mcpPostResult {
	t.Helper()
	resCh := make(chan mcpPostResult, 1)
	go func() {
		resp, err := postMCP(t.Context(), t, url, bearer, mcpSess, callTool(1, "harness.run_agent_with_shell_access", map[string]any{
			"sessionId": string(sess), "prompt": "hi", "wait": "turn",
		}))
		if err != nil {
			resCh <- mcpPostResult{err: err}
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		resCh <- mcpPostResult{code: resp.StatusCode, body: string(b)}
	}()
	return resCh
}

func waitSignal(t *testing.T, ch <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal(msg)
	}
}

// TestMCPSessionIDCutsControlBytes pins that Mcp-Session-Id is cut at any C0 or
// DEL control byte before echoing in the response header.
func TestMCPSessionIDCutsControlBytes(t *testing.T) {
	s, _, _ := newTestServer(t)
	h, bearer := newAuthedHandler(t, s)

	for _, tc := range []struct{ name, raw, want string }{
		{"happy plain id", "sess-123", "sess-123"},
		{"ESC control byte", "sess\x1b[31mred", "sess"},
		{"DEL byte", "sess\x7fbad", "sess"},
		{"BEL control byte", "sess\x07bell", "sess"},
	} {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", bearer)
		req.Header.Set("Mcp-Session-Id", tc.raw)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if got := rec.Header().Get("Mcp-Session-Id"); got != tc.want {
			t.Errorf("POST %s: Mcp-Session-Id = %q, want %q", tc.name, got, tc.want)
		}
	}
}
