package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/internal/scrubtest"
)

// --- Shared gate & listing helpers ---

type ctxKey string

const principalKey ctxKey = "principal"

type errString string

func (e errString) Error() string { return string(e) }

type errPlainForTest string

func (e errPlainForTest) Error() string { return string(e) }

var gateOracleInputSchema = map[string]any{
	"type":                 "object",
	"properties":           map[string]any{"secret": map[string]any{"type": "string"}},
	"required":             []string{"secret"},
	"additionalProperties": false,
}

func authed(ctx context.Context) context.Context { return context.WithValue(ctx, principalKey, "u1") }

func requireUser(ctx context.Context) error {
	if ctx.Value(principalKey) == nil {
		return errors.New("authentication required")
	}
	return nil
}

func mustRegisterGated(t *testing.T, s *Server, name string, gate func(context.Context) error) {
	t.Helper()
	if err := s.RegisterTool(name, "d", map[string]any{"type": "object"},
		func(context.Context, map[string]any) (any, error) { return "ok", nil }, WithToolGate(gate)); err != nil {
		t.Fatalf("register %s: %v", name, err)
	}
}

func mustRegisterOpen(t *testing.T, s *Server, name string) {
	t.Helper()
	if err := s.RegisterTool(name, "d", map[string]any{"type": "object"},
		func(context.Context, map[string]any) (any, error) { return "ok", nil }); err != nil {
		t.Fatalf("register %s: %v", name, err)
	}
}

func listField[T any, R any](t *testing.T, s *Server, ctx context.Context, method string, items func(R) []T, field func(T) string) []string {
	t.Helper()
	resp := s.HandleRequest(ctx, Request{JSONRPC: "2.0", ID: 1, Method: method})
	if resp.Error != nil {
		return nil
	}
	res, ok := resp.Result.(R)
	if !ok {
		t.Fatalf("%s result type %T", method, resp.Result)
	}
	all := items(res)
	out := make([]string, 0, len(all))
	for _, v := range all {
		out = append(out, field(v))
	}
	return out
}

func listToolNames(t *testing.T, s *Server, ctx context.Context) []string {
	t.Helper()
	return listField(t, s, ctx, "tools/list", func(r toolsListResult) []Tool { return r.Tools }, func(tool Tool) string { return tool.Name })
}

func listResourceURIs(t *testing.T, s *Server, ctx context.Context) []string {
	t.Helper()
	return listField(t, s, ctx, "resources/list", func(r resourcesListResult) []Resource { return r.Resources }, func(res Resource) string { return res.URI })
}

func contains(hay []string, needle string) bool { return slices.Contains(hay, needle) }

func rpcErrCall(t *testing.T, s *Server, method, params string) *RPCError {
	t.Helper()
	resp := s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: method, Params: json.RawMessage(params)})
	if resp.Error == nil {
		t.Fatalf("%s %s: expected error, got %+v", method, params, resp.Result)
	}
	return resp.Error
}

func assertSameRPCError(t *testing.T, method, params string, gated, empty *Server) {
	t.Helper()
	got, want := rpcErrCall(t, gated, method, params), rpcErrCall(t, empty, method, params)
	if got.Code != want.Code || got.Message != want.Message {
		t.Errorf("SECURITY: [oracle] %s %s gated={%d %q} != unknown={%d %q}", method, params, got.Code, got.Message, want.Code, want.Message)
	}
}

func assertGateNonBlocking(t *testing.T, label string, startList func(), write func() error, entered <-chan struct{}, release chan struct{}, listDone <-chan struct{}) {
	t.Helper()
	go startList()
	<-entered
	regDone := make(chan error, 1)
	go func() { regDone <- write() }()
	select {
	case err := <-regDone:
		if err != nil {
			t.Fatalf("%s registration failed: %v", label, err)
		}
		close(release)
		<-listDone
	case <-time.After(750 * time.Millisecond):
		t.Errorf("SECURITY: [DoS] %s stalled registry behind gate", label)
		close(release)
		<-listDone
		if err := <-regDone; err != nil {
			t.Fatalf("late registration failed: %v", err)
		}
	}
}

// --- Existence oracle & ShowRefusal ---

func TestGatedItemAnswersAsUnknown(t *testing.T) {
	refuse := func(context.Context) error { return errString("upgrade your plan") }
	toolNoop := func(context.Context, map[string]any) (any, error) { return "ok", nil }
	resFn := func(context.Context) (ResourceContents, error) { return ResourceContents{Text: "secret"}, nil }
	promptFn := func(context.Context, map[string]string) ([]PromptMessage, error) { return nil, nil }
	toolParams := []string{
		`{"name":"secret_tool"}`, `{"name":"secret_tool","arguments":{}}`, `{"name":"secret_tool","arguments":{"secret":17}}`,
		`{"name":"secret_tool","arguments":{"secret":"valid","extra":true}}`, `{"name":"secret_tool","arguments":{"secret":"valid"}}`,
	}
	checkToolOracle := func(t *testing.T, setup func(*Server) error) {
		t.Helper()
		gated, empty := NewServer(), NewServer()
		if err := setup(gated); err != nil {
			t.Fatal(err)
		}
		for _, p := range toolParams {
			assertSameRPCError(t, "tools/call", p, gated, empty)
		}
	}
	t.Run("tools/call", func(t *testing.T) {
		checkToolOracle(t, func(s *Server) error {
			return s.RegisterTool("secret_tool", "", gateOracleInputSchema, toolNoop, WithToolGate(refuse))
		})
	})
	t.Run("Gated-wrapped", func(t *testing.T) {
		checkToolOracle(t, func(s *Server) error {
			return s.RegisterTool("secret_tool", "", gateOracleInputSchema, Gated(refuse, toolNoop))
		})
	})
	t.Run("panicking Gated", func(t *testing.T) {
		checkToolOracle(t, func(s *Server) error {
			return s.RegisterTool("secret_tool", "", gateOracleInputSchema, Gated(func(context.Context) error { panic("gate bug") }, toolNoop))
		})
	})
	t.Run("resources/read", func(t *testing.T) {
		gated, empty := NewServer(), NewServer()
		if err := gated.RegisterResource("app://secret.csv", "s", "text/csv", resFn, WithResourceGate(refuse)); err != nil {
			t.Fatal(err)
		}
		assertSameRPCError(t, "resources/read", `{"uri":"app://secret.csv"}`, gated, empty)
	})
	t.Run("panicking resource gate", func(t *testing.T) {
		gated, empty := NewServer(), NewServer()
		if err := gated.RegisterResource("app://secret.csv", "s", "text/csv", resFn, WithResourceGate(func(context.Context) error { panic("gate bug") })); err != nil {
			t.Fatal(err)
		}
		assertSameRPCError(t, "resources/read", `{"uri":"app://secret.csv"}`, gated, empty)
	})
	t.Run("prompts/get", func(t *testing.T) {
		gated, empty := NewServer(), NewServer()
		if err := gated.RegisterPrompt("secret_prompt", promptFn, WithPromptGate(refuse), WithPromptArguments(PromptArgument{Name: "secret", Required: true})); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{
			`{"name":"secret_prompt"}`, `{"name":"secret_prompt","arguments":{}}`, `{"name":"secret_prompt","arguments":{"secret":null}}`,
			`{"name":"secret_prompt","arguments":{"secret":17}}`, `{"name":"secret_prompt","arguments":{"secret":"valid"}}`,
		} {
			assertSameRPCError(t, "prompts/get", p, gated, empty)
		}
	})
}

func TestShowRefusalLetsTheMessageCross(t *testing.T) {
	const msg = "upgrade your plan for the invoicing tools"
	refuse := func(context.Context) error { return ShowRefusal(errString(msg)) }
	noop := func(context.Context, map[string]any) (any, error) { return "ok", nil }
	resFn := func(context.Context) (ResourceContents, error) { return ResourceContents{Text: "secret"}, nil }
	promptFn := func(context.Context, map[string]string) ([]PromptMessage, error) { return nil, nil }
	assertRefusal := func(t *testing.T, s *Server, method, params string, code int, want string) {
		t.Helper()
		if got := rpcErrCall(t, s, method, params); got.Code != code || got.Message != want {
			t.Errorf("%s: got {%d %q}, want {%d %q}", method, got.Code, got.Message, code, want)
		}
	}
	t.Run("tool gate", func(t *testing.T) {
		s := NewServer()
		_ = s.RegisterTool("plan_tool", "", nil, noop, WithToolGate(refuse))
		assertRefusal(t, s, "tools/call", `{"name":"plan_tool"}`, ErrInvalidParams, msg)
	})
	t.Run("Gated handler", func(t *testing.T) {
		s := NewServer()
		_ = s.RegisterTool("plan_tool", "", gateOracleInputSchema, Gated(refuse, noop))
		assertRefusal(t, s, "tools/call", `{"name":"plan_tool"}`, ErrInvalidParams, msg)
	})
	t.Run("resource gate", func(t *testing.T) {
		s := NewServer()
		_ = s.RegisterResource("app://plan.csv", "s", "text/csv", resFn, WithResourceGate(refuse))
		assertRefusal(t, s, "resources/read", `{"uri":"app://plan.csv"}`, ErrInvalidParams, msg)
	})
	t.Run("prompt gate", func(t *testing.T) {
		s := NewServer()
		_ = s.RegisterPrompt("plan_prompt", promptFn, WithPromptGate(refuse))
		assertRefusal(t, s, "prompts/get", `{"name":"plan_prompt"}`, ErrInvalidParams, msg)
	})
	t.Run("own RPC error code", func(t *testing.T) {
		s := NewServer()
		_ = s.RegisterTool("plan_tool", "", nil, noop, WithToolGate(func(context.Context) error { return ShowRefusal(&RPCError{Code: -32001, Message: "sign in first"}) }))
		assertRefusal(t, s, "tools/call", `{"name":"plan_tool"}`, -32001, "sign in first")
	})
}

// --- Gate RPC errors, Gated & Decorate ---

func TestGateRPCErrorKeepsCode(t *testing.T) {
	const code = -32001
	refuse := func(context.Context) error { return ShowRefusal(&RPCError{Code: code, Message: "sign in first"}) }
	noop := func(context.Context, map[string]any) (any, error) { return "ok", nil }
	check := func(t *testing.T, got *RPCError) {
		t.Helper()
		if got == nil || got.Code != code || got.Message != "sign in first" {
			t.Fatalf("got %+v, want {%d sign in first}", got, code)
		}
	}
	t.Run("tool gate", func(t *testing.T) {
		s := NewServer()
		_ = s.RegisterTool("t", "", nil, noop, WithToolGate(refuse))
		check(t, rpcErrCall(t, s, "tools/call", `{"name":"t"}`))
	})
	t.Run("server gate", func(t *testing.T) {
		s := NewServer()
		s.SetGate(refuse)
		check(t, rpcErrCall(t, s, "tools/list", ""))
	})
	t.Run("CallToolFor", func(t *testing.T) {
		s := NewServer()
		_ = s.RegisterTool("t", "", nil, noop)
		s.SetGate(refuse)
		_, err := s.CallToolFor(context.Background(), "t", nil)
		rpcErr, _ := err.(*RPCError)
		check(t, rpcErr)
	})
	t.Run("Gated", func(t *testing.T) {
		s := NewServer()
		_ = s.RegisterTool("t", "", nil, Gated(refuse, noop))
		check(t, rpcErrCall(t, s, "tools/call", `{"name":"t"}`))
	})
}

func TestGatePlainErrorIsInvalidParams(t *testing.T) {
	s := NewServer()
	s.SetGate(func(context.Context) error { return errString("authentication required") })
	if got := rpcErrCall(t, s, "tools/list", ""); got.Code != ErrInvalidParams || got.Message != "authentication required" {
		t.Fatalf("got %+v", got)
	}
}

func TestGatedBlocksWhenGateRefuses(t *testing.T) {
	ran := false
	h := func(context.Context, map[string]any) (any, error) { ran = true; return "secret", nil }
	if _, err := Gated(func(context.Context) error { return errors.New("auth: sign in required") }, h)(context.Background(), nil); !errors.Is(err, errGatedHidden) || ran {
		t.Fatalf("unmarked refusal: err=%v ran=%v", err, ran)
	}
	var rpcErr *RPCError
	if _, err := Gated(func(context.Context) error { return ShowRefusal(errors.New("auth: sign in required")) }, h)(context.Background(), nil); !errors.As(err, &rpcErr) || rpcErr.Message != "auth: sign in required" || ran {
		t.Fatalf("marked refusal: err=%v ran=%v", err, ran)
	}
}

func TestGatedRunsHandlerWhenGateAllows(t *testing.T) {
	out, err := Gated(func(context.Context) error { return nil }, func(context.Context, map[string]any) (any, error) { return 42, nil })(context.Background(), nil)
	if err != nil || out != 42 {
		t.Fatalf("got %v %v", out, err)
	}
}

func TestGatedNilGatePanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("nil gate must panic")
		}
	}()
	Gated(nil, func(context.Context, map[string]any) (any, error) { return nil, nil })
}

func TestDecorateKeepsGatesFirst(t *testing.T) {
	var calls []string
	allow := func(name string) func(context.Context) error {
		return func(context.Context) error { calls = append(calls, name); return nil }
	}
	refuse := func(context.Context) error { calls = append(calls, "refuse"); return errors.New("private") }
	handler := func(context.Context, map[string]any) (any, error) { calls = append(calls, "handler"); return "ok", nil }
	decorate := func(inner ToolHandler) ToolHandler {
		return func(ctx context.Context, params map[string]any) (any, error) {
			calls = append(calls, "decoration")
			return inner(ctx, params)
		}
	}
	s := NewServer()
	_ = s.RegisterTool("allowed", "", gateOracleInputSchema, Decorate(Gated(allow("outer"), Gated(allow("inner"), handler)), decorate))
	refused := Decorate(Gated(refuse, handler), decorate)
	_ = s.RegisterTool("refused", "", gateOracleInputSchema, refused)

	calls = nil
	if got, err := s.CallTool(context.Background(), "allowed", map[string]any{"secret": "valid"}); err != nil || got != "ok" || !reflect.DeepEqual(calls, []string{"outer", "inner", "decoration", "handler"}) {
		t.Fatalf("allowed = %v %v %v", got, err, calls)
	}
	calls = nil
	var rpc *RPCError
	if _, err := s.CallTool(context.Background(), "allowed", map[string]any{}); !errors.As(err, &rpc) || rpc.Code != ErrInvalidParams || !reflect.DeepEqual(calls, []string{"outer", "inner"}) {
		t.Fatalf("invalid allowed = %v %v", err, calls)
	}
	for _, args := range []map[string]any{{"secret": "valid"}, {}, {"secret": 42}, {"secret": "valid", "extra": true}} {
		calls = nil
		if _, err := s.CallTool(context.Background(), "refused", args); !errors.As(err, &rpc) || rpc.Code != ErrInvalidParams || rpc.Message != `tool "refused" not found` || !reflect.DeepEqual(calls, []string{"refuse"}) {
			t.Fatalf("refused %v = %v %v", args, err, calls)
		}
	}
	calls = nil
	if _, err := refused(context.Background(), nil); !errors.Is(err, errGatedHidden) || !reflect.DeepEqual(calls, []string{"refuse"}) {
		t.Fatalf("direct = %v %v", err, calls)
	}
}

func checkGatedServerOrder(t *testing.T, s *Server, wrapped, denied ToolHandler, itemGate func(context.Context) error, calls *[]string) {
	t.Helper()
	_ = s.RegisterTool("allowed", "", gateOracleInputSchema, wrapped, WithToolGate(itemGate))
	_ = s.RegisterTool("denied", "", gateOracleInputSchema, denied)
	*calls = nil
	var rpc *RPCError
	if _, err := s.CallTool(context.Background(), "allowed", map[string]any{}); !errors.As(err, &rpc) || rpc.Code != ErrInvalidParams || !reflect.DeepEqual(*calls, []string{"item", "outer", "inner"}) {
		t.Fatalf("invalid = %v %v", err, *calls)
	}
	*calls = nil
	if got, err := s.CallTool(context.Background(), "allowed", map[string]any{"secret": "valid"}); err != nil || got != "ok" || !reflect.DeepEqual(*calls, []string{"item", "outer", "inner", "handler"}) {
		t.Fatalf("valid = %v %v %v", got, err, *calls)
	}
	*calls = nil
	if _, err := s.CallTool(context.Background(), "denied", map[string]any{"secret": "valid"}); !errors.As(err, &rpc) || rpc.Message != `tool "denied" not found` || len(*calls) != 0 {
		t.Fatalf("denied = %v %v", err, *calls)
	}
	for _, tool := range s.ListTools() {
		if tool.Name == "denied" {
			if _, err := tool.Handler(context.Background(), nil); !errors.Is(err, errGatedHidden) {
				t.Fatalf("listed handler lost gate: %v", err)
			}
		}
	}
}

func TestGatedValidationOrderAndIdentity(t *testing.T) {
	var calls []string
	gate := func(name string) func(context.Context) error {
		return func(context.Context) error { calls = append(calls, name); return nil }
	}
	handler := func(context.Context, map[string]any) (any, error) { calls = append(calls, "handler"); return "ok", nil }
	wrapped := Gated(gate("outer"), Gated(gate("inner"), handler))
	denied := Gated(func(context.Context) error { return errors.New("private") }, handler)
	runtime.GC()
	for _, s := range []*Server{NewServer(), NewServer()} {
		checkGatedServerOrder(t, s, wrapped, denied, gate("item"), &calls)
	}
}

func TestGatedToolOptionReplacement(t *testing.T) {
	s := NewServer()
	rep := Gated(func(context.Context) error { return errors.New("hidden") }, func(context.Context, map[string]any) (any, error) { t.Fatal("refused handler ran"); return nil, nil })
	_ = s.RegisterTool("replaced", "", gateOracleInputSchema, func(context.Context, map[string]any) (any, error) { t.Fatal("original handler ran"); return nil, nil }, func(tool *Tool) { tool.Handler = rep })
	var rpc *RPCError
	if _, err := s.CallTool(context.Background(), "replaced", map[string]any{"secret": "valid"}); !errors.As(err, &rpc) || rpc.Code != ErrInvalidParams || rpc.Message != `tool "replaced" not found` {
		t.Fatalf("got %v", err)
	}
}

// --- Listing disclosure, server gate, paging & lock non-blocking ---

func TestGatedToolIsHiddenFromUnauthenticatedList(t *testing.T) {
	s := NewServer()
	mustRegisterGated(t, s, "secret_tool", requireUser)
	mustRegisterOpen(t, s, "public_tool")
	names := listToolNames(t, s, context.Background())
	if contains(names, "secret_tool") || !contains(names, "public_tool") {
		t.Errorf("names = %v", names)
	}
}

func TestGatedToolIsVisibleToAuthenticatedList(t *testing.T) {
	s := NewServer()
	mustRegisterGated(t, s, "secret_tool", requireUser)
	if names := listToolNames(t, s, authed(context.Background())); !contains(names, "secret_tool") {
		t.Errorf("names = %v", names)
	}
}

func TestGatedToolRefusesUnauthenticatedCall(t *testing.T) {
	s := NewServer()
	mustRegisterGated(t, s, "secret_tool", requireUser)
	rpcErrCall(t, s, "tools/call", `{"name":"secret_tool","arguments":{}}`)
}

func TestServerGateClosesListAndCall(t *testing.T) {
	s := NewServer()
	mustRegisterOpen(t, s, "public_tool")
	s.SetGate(requireUser)
	if names := listToolNames(t, s, context.Background()); len(names) != 0 {
		t.Errorf("tools/list leaked %v", names)
	}
	rpcErrCall(t, s, "tools/call", `{"name":"public_tool","arguments":{}}`)
	rpcErrCall(t, s, "resources/list", "")
	if names := listToolNames(t, s, authed(context.Background())); !contains(names, "public_tool") {
		t.Errorf("authed list = %v", names)
	}
}

func TestInitializeAndPingStayOpenUnderServerGate(t *testing.T) {
	s := NewServer()
	s.SetGate(requireUser)
	for _, m := range []string{"initialize", "ping"} {
		if resp := s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: m}); resp.Error != nil {
			t.Errorf("%s refused: %v", m, resp.Error)
		}
	}
	blob, _ := json.Marshal(s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "initialize"}).Result)
	assertNoneIn(t, string(blob), "inputSchema")
}

func TestGatedPromptHiddenFromList(t *testing.T) {
	s := NewServer()
	mustRegisterGated(t, s, "secret_tool", requireUser)
	mustRegisterPrompt(t, s, "secret_prompt", noopPrompt, WithPromptDescription("Companion"), WithPromptGate(requireUser))
	mustRegisterPrompt(t, s, "public_prompt", noopPrompt)
	names := listPromptNames(t, s, context.Background())
	if contains(names, "secret_prompt") || !contains(names, "public_prompt") {
		t.Errorf("anon prompts = %v", names)
	}
	if !contains(listPromptNames(t, s, authed(context.Background())), "secret_prompt") {
		t.Error("authed prompt hidden")
	}
}

func TestServerGateClosesPromptsSurface(t *testing.T) {
	s := NewServer()
	mustRegisterPrompt(t, s, "public_prompt", noopPrompt)
	s.SetGate(requireUser)
	rpcErrCall(t, s, "prompts/list", "")
	rpcErrCall(t, s, "prompts/get", `{"name":"public_prompt"}`)
	if !contains(listPromptNames(t, s, authed(context.Background())), "public_prompt") {
		t.Error("authed prompt refused")
	}
}

func TestServerGateClosesTemplatesSurface(t *testing.T) {
	s := NewServer()
	mustRegisterTemplate(t, s, "ui://pub/{id}", "pub")
	s.SetGate(requireUser)
	rpcErrCall(t, s, "resources/templates/list", "")
	if !contains(listTemplateURIs(t, s, authed(context.Background())), "ui://pub/{id}") {
		t.Error("authed template refused")
	}
}

func TestGatedTemplateHiddenFromList(t *testing.T) {
	s := NewServer()
	mustRegisterTemplate(t, s, "ui://secret/{id}", "secret", WithResourceTemplateGate(requireUser))
	mustRegisterTemplate(t, s, "ui://pub/{id}", "pub")
	uris := listTemplateURIs(t, s, context.Background())
	if contains(uris, "ui://secret/{id}") || !contains(uris, "ui://pub/{id}") {
		t.Errorf("anon templates = %v", uris)
	}
	if !contains(listTemplateURIs(t, s, authed(context.Background())), "ui://secret/{id}") {
		t.Error("authed template hidden")
	}
}

func TestGatedResourceHiddenFromList(t *testing.T) {
	s := NewServer()
	_ = staticResource(s, "ui://secret", "Secret", "text/markdown", "secret", WithResourceGate(requireUser))
	_ = staticResource(s, "ui://pub", "Pub", "text/markdown", "public")
	uris := listResourceURIs(t, s, context.Background())
	if contains(uris, "ui://secret") || !contains(uris, "ui://pub") {
		t.Errorf("anon resources = %v", uris)
	}
	if !contains(listResourceURIs(t, s, authed(context.Background())), "ui://secret") {
		t.Error("authed resource hidden")
	}
}

func assertPagedVisibility(t *testing.T, s *Server, method, key, field string, public, hidden []string) {
	t.Helper()
	pages := walkList(t, s, context.Background(), method)
	var got []string
	for i, p := range pages {
		names := pageFieldNames(p, key, field)
		got = append(got, names...)
		for _, h := range hidden {
			if contains(names, h) {
				t.Errorf("%s page %d exposed hidden %q", method, i+1, h)
			}
		}
		if i < len(pages)-1 && len(names) != s.pageListSize() {
			t.Errorf("%s page %d short (%d != %d)", method, i+1, len(names), s.pageListSize())
		}
	}
	if wantPages := (len(public) + s.pageListSize() - 1) / s.pageListSize(); len(pages) != wantPages {
		t.Errorf("%s pages = %d, want %d", method, len(pages), wantPages)
	}
	slices.Sort(got)
	if !slices.Equal(got, public) {
		t.Errorf("%s walked = %v, want %v", method, got, public)
	}
}

func TestPagingNeverRevealsGatedItems(t *testing.T) {
	s := NewServer()
	s.listPageSize = 2
	var pubT, pubP, pubTpl, pubR, hidT, hidP, hidTpl, hidR []string
	for i := range 7 {
		name := fmt.Sprintf("p%d", i)
		if i%2 == 1 {
			mustRegisterGated(t, s, name, requireUser)
			mustRegisterPrompt(t, s, name, noopPrompt, WithPromptGate(requireUser))
			mustRegisterTemplate(t, s, "ui://"+name+"/{id}", name, WithResourceTemplateGate(requireUser))
			_ = staticResource(s, "ui://"+name, name, "text/markdown", "secret", WithResourceGate(requireUser))
			hidT, hidP, hidTpl, hidR = append(hidT, name), append(hidP, name), append(hidTpl, "ui://"+name+"/{id}"), append(hidR, "ui://"+name)
		} else {
			mustRegisterOpen(t, s, name)
			mustRegisterPrompt(t, s, name, noopPrompt)
			mustRegisterTemplate(t, s, "ui://"+name+"/{id}", name)
			_ = staticResource(s, "ui://"+name, name, "text/markdown", "public")
			pubT, pubP, pubTpl, pubR = append(pubT, name), append(pubP, name), append(pubTpl, "ui://"+name+"/{id}"), append(pubR, "ui://"+name)
		}
	}
	assertPagedVisibility(t, s, "tools/list", "tools", "name", pubT, hidT)
	assertPagedVisibility(t, s, "prompts/list", "prompts", "name", pubP, hidP)
	assertPagedVisibility(t, s, "resources/templates/list", "resourceTemplates", "uriTemplate", pubTpl, hidTpl)
	assertPagedVisibility(t, s, "resources/list", "resources", "uri", pubR, hidR)
}

func TestListingGateNeverBlocksRegistry(t *testing.T) {
	surfaces := []struct {
		name, method string
		gated        func(*Server, func(context.Context) error)
		writer       func(*Server) error
	}{
		{"tools/list", "tools/list", func(s *Server, g func(context.Context) error) { mustRegisterGated(t, s, "gated", g) },
			func(s *Server) error {
				return s.RegisterTool("writer", "d", nil, func(context.Context, map[string]any) (any, error) { return nil, nil })
			}},
		{"prompts/list", "prompts/list", func(s *Server, g func(context.Context) error) {
			mustRegisterPrompt(t, s, "gated", noopPrompt, WithPromptGate(g))
		},
			func(s *Server) error { return s.RegisterPrompt("writer", noopPrompt) }},
		{"resources/templates/list", "resources/templates/list", func(s *Server, g func(context.Context) error) {
			mustRegisterTemplate(t, s, "ui://gated/{id}", "gated", WithResourceTemplateGate(g))
		},
			func(s *Server) error {
				return s.RegisterResourceTemplate("ui://writer/{id}", "writer", "text/markdown")
			}},
		{"resources/list", "resources/list", func(s *Server, g func(context.Context) error) {
			_ = staticResource(s, "ui://gated", "gated", "text/markdown", "x", WithResourceGate(g))
		},
			func(s *Server) error { return staticResource(s, "ui://writer", "writer", "text/markdown", "y") }},
	}
	for _, sf := range surfaces {
		t.Run(sf.name, func(t *testing.T) {
			s := NewServer()
			entered, release, listDone := make(chan struct{}, 1), make(chan struct{}), make(chan struct{}, 1)
			sf.gated(s, func(context.Context) error { entered <- struct{}{}; <-release; return nil })
			assertGateNonBlocking(t, sf.method,
				func() {
					_ = s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: sf.method})
					listDone <- struct{}{}
				},
				func() error { return sf.writer(s) }, entered, release, listDone)
		})
	}
	t.Run("panicking gate does not wedge", func(t *testing.T) {
		s := NewServer()
		mustRegisterGated(t, s, "gated", func(context.Context) error { panic("gate boom") })
		func() {
			defer func() { _ = recover() }()
			_ = s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "tools/list"})
		}()
		regDone := make(chan error, 1)
		go func() {
			regDone <- s.RegisterTool("after", "d", nil, func(context.Context, map[string]any) (any, error) { return nil, nil })
		}()
		select {
		case err := <-regDone:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(750 * time.Millisecond):
			t.Error("registry wedged after gate panic")
		}
	})
}

func TestCallGateNeverBlocksRegistry(t *testing.T) {
	for _, sf := range []struct {
		name string
		list func(*Server)
	}{
		{"listTools", func(s *Server) { _, _ = s.ListToolsFor(context.Background()) }},
		{"listToolsUnfiltered", func(s *Server) { _ = s.ListTools() }},
	} {
		t.Run(sf.name, func(t *testing.T) {
			s := NewServer()
			mustRegisterOpen(t, s, "open")
			entered, release, listDone := make(chan struct{}, 1), make(chan struct{}), make(chan struct{}, 1)
			s.SetCallGate(func(string) error { entered <- struct{}{}; <-release; return nil })
			assertGateNonBlocking(t, sf.name,
				func() { sf.list(s); listDone <- struct{}{} },
				func() error {
					return s.RegisterTool("writer", "d", nil, func(context.Context, map[string]any) (any, error) { return nil, nil })
				},
				entered, release, listDone)
		})
	}
}

func TestServerGateClosesResourcesSurface(t *testing.T) {
	s := NewServer()
	_ = staticResource(s, "ui://pub", "Pub", "text/html", "x")
	s.SetGate(requireUser)
	for method, params := range map[string]string{
		"resources/list": "", "resources/read": `{"uri":"ui://pub"}`,
		"resources/subscribe": `{"uri":"ui://pub"}`, "resources/unsubscribe": `{"uri":"ui://pub"}`,
	} {
		rpcErrCall(t, s, method, params)
	}
}

func TestGateRevokedMidStreamStopsDelivery(t *testing.T) {
	var revoked atomic.Bool
	s := NewServer()
	s.SetGate(func(ctx context.Context) error {
		if revoked.Load() {
			return errors.New("revoked mid-stream")
		}
		return requireUser(ctx)
	})
	ts := newNotificationServer(t, s)
	events := openStream(t, ts, true)

	s.NotifyToolsListChanged()
	if ev := awaitSSE(t, events, "before revocation"); ev.event != "message" {
		t.Fatalf("event = %q", ev.event)
	}
	revoked.Store(true)
	s.NotifyToolsListChanged()
	expectNoSSE(t, events, "after revocation")

	revoked.Store(false)
	var allowUpdates atomic.Bool
	_ = s.RegisterResource("secret://flip", "Flip", "text/csv",
		func(context.Context) (ResourceContents, error) { return ResourceContents{Text: "x"}, nil },
		WithResourceGate(func(context.Context) error {
			if !allowUpdates.Load() {
				return errors.New("updates denied")
			}
			return nil
		}))
	expectNoSSE(t, events, "gated RegisterResource")
	postMCP(t, ts, true, `{"jsonrpc":"2.0","id":2,"method":"resources/subscribe","params":{"uri":"secret://flip"}}`)
	s.NotifyResourceUpdated("secret://flip")
	expectNoSSE(t, events, "updated while denied")
	allowUpdates.Store(true)
	s.NotifyResourceUpdated("secret://flip")
	if method, uri := decodeNotification(t, awaitSSE(t, events, "updated after allow")); method != "notifications/resources/updated" || uri != "secret://flip" {
		t.Fatalf("got %s %q", method, uri)
	}
}

func TestHintsAndMetaNeverBypassGates(t *testing.T) {
	var calls atomic.Int32
	s := NewServer()
	_ = s.RegisterTool("ro_secret", "Read-only secret", map[string]any{"type": "object"},
		func(context.Context, map[string]any) (any, error) { calls.Add(1); return "secret", nil },
		WithToolGate(requireUser),
		WithAnnotations(Annotations{ReadOnlyHint: Bool(true), DestructiveHint: Bool(false), IdempotentHint: Bool(true), OpenWorldHint: Bool(false)}),
		WithToolMeta(map[string]any{"audience": []string{"public"}}))
	for _, p := range []string{
		`{"name":"ro_secret","_meta":{"openai/subject":"admin","role":"admin","audience":"public"}}`,
		`{"name":"ro_secret","_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","openai/subject":"admin"}}`,
	} {
		rpcErrCall(t, s, "tools/call", p)
	}
	if contains(listToolNames(t, s, context.Background()), "ro_secret") || calls.Load() != 0 {
		t.Fatalf("bypassed gate: calls=%d", calls.Load())
	}
	if resp := s.HandleRequest(authed(context.Background()), Request{JSONRPC: "2.0", ID: 2, Method: "tools/call", Params: json.RawMessage(`{"name":"ro_secret"}`)}); resp.Error != nil || calls.Load() != 1 {
		t.Fatalf("authed control failed: err=%v calls=%d", resp.Error, calls.Load())
	}
}

// --- Panic containment, scrub, logging & callback error parity ---

func redGateScrubCheck(t *testing.T, got string) {
	t.Helper()
	assertNoneIn(t, got, "\x1b", "\u202e", "\u009b")
	assertAllIn(t, got, "boom", "pwned")
}

func TestCallGatePanicRedScrubbed(t *testing.T) {
	sink := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, sink)
	s := NewServer()
	_ = s.RegisterTool("ping", "probe", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return "ok", nil })
	s.SetCallGate(func(string) error { panic("boom \x1b]0;pwned \u202e and \u009bCSI") })
	if _, err := s.CallTool(context.Background(), "ping", nil); err == nil {
		t.Fatal("panicking call gate allowed call")
	}
	redGateScrubCheck(t, sink.Get("panic"))
}

func TestServerGatePanicRedScrubbed(t *testing.T) {
	sink := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, sink)
	s := NewServer()
	s.SetGate(func(context.Context) error { panic("boom \x1b]0;pwned \u202e and \u009bCSI") })
	_ = s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "tools/list"})
	redGateScrubCheck(t, sink.Get("panic"))
}

func TestPanickingGateFailsClosedEverywhere(t *testing.T) {
	t.Run("tools/call", func(t *testing.T) {
		s := NewServer()
		mustRegisterGated(t, s, "t", func(context.Context) error { panic("gate boom") })
		defer func() {
			if recover() != nil {
				t.Error("panicking tool gate escaped")
			}
		}()
		_ = s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "tools/call", Params: json.RawMessage(`{"name":"t"}`)})
	})
	t.Run("resources/read", func(t *testing.T) {
		s := NewServer()
		ran := false
		_ = s.RegisterResource("gate://x", "X", "text/plain", func(context.Context) (ResourceContents, error) {
			ran = true
			return ResourceContents{Text: "secret"}, nil
		},
			WithResourceGate(func(context.Context) error { panic("gate boom") }))
		if got := rpcErrCall(t, s, "resources/read", `{"uri":"gate://x"}`); got.Code != ErrResourceNotFound || got.Message != `resource "gate://x" not found` || ran {
			t.Fatalf("got %+v ran=%v", got, ran)
		}
	})
	t.Run("notification delivery", func(t *testing.T) {
		s := NewServer()
		s.SetGate(func(context.Context) error { panic("gate boom") })
		sub, _ := s.addSSESubscriber(context.Background(), "test")
		defer s.removeSSESubscriber(sub)
		if s.subscriberMayReceive(sub.ctx, sseNotification{method: "notifications/tools/list_changed"}) {
			t.Error("panicking gate admitted notification")
		}
	})
}

func TestToolGatePanicBecomesInternalError(t *testing.T) {
	const panicSecret = "super-secret-gate-detail"
	s := NewServer()
	ran := false
	_ = s.RegisterTool("t", "d", nil, func(context.Context, map[string]any) (any, error) { ran = true; return "ok", nil },
		WithToolGate(func(context.Context) error { panic(panicSecret) }))
	got := rpcErrCall(t, s, "tools/call", `{"name":"t"}`)
	if got.Code != ErrInvalidParams || strings.Contains(got.Message, panicSecret) || ran {
		t.Fatalf("got %+v ran=%v", got, ran)
	}
}

func TestPanickingGatesAreLoggedNotSwallowed(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	if err := runCallGate(func(string) error { panic("call gate boom") }, "kiln_probe"); err == nil || err.Error() != "internal tool error" {
		t.Fatalf("runCallGate err = %v", err)
	}
	assertAllIn(t, buf.String(), "call gate boom", "kiln_probe", `operation="call gate"`)

	buf.Reset()
	s := NewServer()
	s.SetGate(func(context.Context) error { panic("server gate boom") })
	if err := s.checkServerGate(context.Background()); err == nil || err.Error() != "internal tool error" {
		t.Fatalf("checkServerGate err = %v", err)
	}
	assertAllIn(t, buf.String(), "server gate boom", `operation="server gate"`)
}

func checkCallbackPanicLogged(t *testing.T, check func() error) {
	t.Helper()
	sink := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, sink)
	if err := check(); err == nil || strings.Contains(err.Error(), "forged") {
		t.Fatalf("err = %v", err)
	}
	if pt := sink.Get("panic"); !strings.Contains(pt, "boom") || strings.ContainsAny(pt, "\n\x1b\u202e") {
		t.Errorf("bad panic diagnostic: %q", pt)
	}
	if sink.Get("operation") == "" || !strings.Contains(sink.Get("stack"), "runtime/debug.Stack") {
		t.Errorf("missing operation/stack: %#v", sink.Attrs())
	}
}

func TestCallbackPanicsAreLogged(t *testing.T) {
	const attack = "boom\nforged\x1b\u202e"
	ctx := context.Background()
	s := NewServer()
	gate := func(context.Context) error { panic(attack) }
	checks := map[string]func() error{
		"tool": func() error {
			_, err := s.invokeHandler(ctx, Tool{Name: "t", Handler: func(context.Context, map[string]any) (any, error) { panic(attack) }}, nil)
			return err
		},
		"tool gate": func() error { return s.checkToolGate(ctx, Tool{Name: "t", Gate: gate}) },
		"prompt": func() error {
			_, err := s.getPromptMessages(ctx, Prompt{Name: "p", handler: func(context.Context, map[string]string) ([]PromptMessage, error) { panic(attack) }}, nil)
			return err
		},
		"prompt gate": func() error { return s.checkPromptGate(ctx, Prompt{Name: "p", gate: gate}) },
		"resource": func() error {
			_, err := s.readResourceContents(ctx, Resource{URI: "p://r", contents: func(context.Context) (ResourceContents, error) { panic(attack) }})
			return err
		},
		"resource gate": func() error { _, err := s.readResourceContents(ctx, Resource{URI: "p://r", gate: gate}); return err },
		"call gate":     func() error { return runCallGate(func(string) error { panic(attack) }, "t") },
		"notification gate": func() error {
			if gateAllows(gate, ctx) {
				return nil
			}
			return fmt.Errorf("refused")
		},
		"server gate": func() error { s.SetGate(gate); return s.checkServerGate(ctx) },
	}
	for name, check := range checks {
		t.Run(name, func(t *testing.T) { checkCallbackPanicLogged(t, check) })
	}
	t.Run("listing gate", func(t *testing.T) {
		sink := &scrubtest.Sink{}
		scrubtest.InstallDefault(t, sink)
		if !gateRefused(gate, ctx) || !strings.Contains(sink.Get("panic"), "boom") || sink.Get("stack") == "" {
			t.Fatalf("listing gate panic diagnostic missing: %#v", sink.Attrs())
		}
	})
}

func TestNilGateOptionsPanic(t *testing.T) {
	for name, fn := range map[string]func(){
		"WithToolGate":             func() { WithToolGate(nil) },
		"WithResourceGate":         func() { WithResourceGate(nil) },
		"WithResourceTemplateGate": func() { WithResourceTemplateGate(nil) },
		"WithPromptGate":           func() { WithPromptGate(nil) },
		"Gated":                    func() { Gated(nil, func(context.Context, map[string]any) (any, error) { return nil, nil }) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("nil gate accepted")
				}
			}()
			fn()
		})
	}
}

func assertCallbackErrorShape(t *testing.T, s *Server, wantCode int, wantMsg string, wantHTTP any) {
	t.Helper()
	for method, params := range map[string]string{"tools/call": `{"name":"x"}`, "prompts/get": `{"name":"x"}`, "resources/read": `{"uri":"r://x"}`} {
		got := rpcErrCall(t, s, method, params)
		if got.Code != wantCode {
			t.Fatalf("%s: got %+v, want code %d", method, got, wantCode)
		}
		if wantMsg != "" && got.Message != wantMsg {
			t.Errorf("%s: message %q != %q", method, got.Message, wantMsg)
		}
		if wantMsg == "" && (got.Data != nil || len(got.Message) > len("internal resource error")) {
			t.Errorf("%s: internal error leaked detail: %+v", method, got)
		}
		if wantHTTP != nil {
			b, _ := json.Marshal(got.Data)
			var data map[string]any
			_ = json.Unmarshal(b, &data)
			if data["code"] != wantHTTP {
				t.Errorf("%s: data.code = %v, want %v", method, data["code"], wantHTTP)
			}
		}
	}
}

func TestCallbackErrorAnswersAlikeOnEveryMethod(t *testing.T) {
	for _, tc := range []struct {
		name     string
		err      func() error
		code     int
		message  string
		httpCode any
	}{
		{"rpc", func() error { return &RPCError{Code: -32001, Message: "plan limit"} }, -32001, "plan limit", nil},
		{"wrapped_rpc", func() error {
			return fmt.Errorf("lookup: %w", &RPCError{Code: ErrInvalidParams, Message: "unknown version"})
		}, ErrInvalidParams, "unknown version", nil},
		{"typed_4xx", func() error { return &handler.Error{Code: 404, Message: "no such invoice"} }, ErrInvalidParams, "no such invoice", float64(404)},
		{"typed_5xx", func() error { return &handler.Error{Code: 500, Message: "dsn=secret"} }, ErrInternalError, "", nil},
		{"plain", func() error { return fmt.Errorf("open /etc/app.db: denied") }, ErrInternalError, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewServer()
			_ = s.RegisterTool("x", "", nil, func(context.Context, map[string]any) (any, error) { return nil, tc.err() })
			_ = s.RegisterPrompt("x", func(context.Context, map[string]string) ([]PromptMessage, error) { return nil, tc.err() })
			_ = s.RegisterResource("r://x", "x", "text/plain", func(context.Context) (ResourceContents, error) { return ResourceContents{}, tc.err() })
			assertCallbackErrorShape(t, s, tc.code, tc.message, tc.httpCode)
		})
	}
}

func TestPlainHandlerErrorNotEchoed(t *testing.T) {
	const secret = "open /srv/app/prod.yaml: permission denied (driver: pq: password authentication failed for user \"app\")"
	s := NewServer()
	_ = s.RegisterTool("leaky", "", nil, func(context.Context, map[string]any) (any, error) { return nil, errPlainForTest(secret) })
	_ = s.RegisterTool("deliberate", "", nil, func(context.Context, map[string]any) (any, error) {
		return nil, &RPCError{Code: ErrInternalError, Message: "region at capacity, retry later"}
	})
	assertNoneIn(t, rpcErrCall(t, s, "tools/call", `{"name":"leaky"}`).Message, secret)
	if got := rpcErrCall(t, s, "tools/call", `{"name":"deliberate"}`).Message; got != "region at capacity, retry later" {
		t.Errorf("deliberate = %q", got)
	}
}

func TestPromptResourceRedErrorLeak(t *testing.T) {
	const secret = "open /srv/app/prod.yaml: permission denied (driver: pq: password auth failed)"
	s := NewServer()
	_ = s.RegisterPrompt("leaky", func(context.Context, map[string]string) ([]PromptMessage, error) { return nil, errPlainForTest(secret) })
	_ = s.RegisterPrompt("deliberate", func(context.Context, map[string]string) ([]PromptMessage, error) {
		return nil, &RPCError{Code: ErrInternalError, Message: "region at capacity, retry later"}
	})
	_ = s.RegisterResource("ui://leaky", "Leaky", "text/plain", func(context.Context) (ResourceContents, error) { return ResourceContents{}, errPlainForTest(secret) })
	_ = s.RegisterResource("ui://deliberate", "Deliberate", "text/plain", func(context.Context) (ResourceContents, error) {
		return ResourceContents{}, &RPCError{Code: ErrInternalError, Message: "region at capacity, retry later"}
	})
	for _, tc := range []struct{ method, params, want string }{
		{"prompts/get", `{"name":"leaky"}`, ""},
		{"prompts/get", `{"name":"deliberate"}`, "region at capacity, retry later"},
		{"resources/read", `{"uri":"ui://leaky"}`, ""},
		{"resources/read", `{"uri":"ui://deliberate"}`, "region at capacity, retry later"},
	} {
		got := rpcErrCall(t, s, tc.method, tc.params).Message
		assertNoneIn(t, got, secret)
		if tc.want != "" && got != tc.want {
			t.Errorf("%s %s = %q, want %q", tc.method, tc.params, got, tc.want)
		}
	}
}

func TestPromptGetRedPlainErrGeneric(t *testing.T) {
	const secret = "open /etc/kiln/prod.key: no such file (driver: pq: password auth failed)"
	s := NewServer()
	_ = s.RegisterPrompt("leaky2", func(context.Context, map[string]string) ([]PromptMessage, error) { return nil, errPlainForTest(secret) })
	_ = s.RegisterPrompt("deliberate2", func(context.Context, map[string]string) ([]PromptMessage, error) {
		return nil, &RPCError{Code: ErrInternalError, Message: "region at capacity, retry later"}
	})
	if resp := callPromptsGet(t, s, context.Background(), `{"name":"leaky2"}`); resp.Error == nil || strings.Contains(resp.Error.Message, secret) {
		t.Errorf("leaky2 = %+v", resp.Error)
	}
	if resp := callPromptsGet(t, s, context.Background(), `{"name":"deliberate2"}`); resp.Error == nil || resp.Error.Message != "region at capacity, retry later" {
		t.Errorf("deliberate2 = %+v", resp.Error)
	}
}

func TestToolCallsKeepTypedClientRefusals(t *testing.T) {
	type input struct {
		Query string `json:"q"`
	}
	for _, tc := range []struct {
		name string
		args map[string]any
		err  error
		code int
	}{
		{"bind", map[string]any{"q": "hi", "bogus": 1}, nil, ErrInvalidParams},
		{"conflict", nil, handler.WrapError(409, handler.ReasonInvalidParams, errors.New("private driver detail")), ErrInvalidParams},
		{"wrapped", nil, fmt.Errorf("private wrapper: %w", handler.Fail(400, handler.ReasonInvalidParams)), ErrInvalidParams},
		{"internal", nil, handler.Errorf(500, "private server detail"), ErrInternalError},
		{"plain", nil, errors.New("private filesystem detail"), ErrInternalError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewServer()
			_ = s.RegisterTool("echo", "Echo", map[string]any{"type": "object"}, handler.ToolAdapter(handler.Handler[input, string](func(context.Context, input) (string, error) { return "", tc.err })))
			resp := callTool(t, s, "echo", tc.args)
			if resp.Error == nil || resp.Error.Code != tc.code || strings.Contains(resp.Error.Message, "private") {
				t.Fatalf("error = %+v, want code %d", resp.Error, tc.code)
			}
			if tc.code == ErrInvalidParams {
				if data, ok := resp.Error.Data.(map[string]any); !ok || data["reason"] == "" || data["reason"] == nil {
					t.Fatalf("missing reason: %+v", resp.Error)
				}
			} else if resp.Error.Message != "internal tool error" {
				t.Fatalf("non-generic internal error: %+v", resp.Error)
			}
		})
	}
}

func TestCallToolAdapterAcceptsNativeNumbers(t *testing.T) {
	type input struct {
		Page string `query:"page" json:"-"`
		ID   string `path:"id" json:"-"`
	}
	s := NewServer()
	_ = s.RegisterTool("native_numbers", "Native", map[string]any{
		"type":       "object",
		"properties": map[string]any{"page": map[string]any{"type": "number"}, "id": map[string]any{"type": "number"}},
	}, handler.ToolAdapter(handler.Handler[input, input](func(_ context.Context, v input) (input, error) { return v, nil })))
	for _, tc := range []struct {
		name  string
		value any
		want  string
	}{
		{"int", int(10), "10"}, {"int8", int8(-10), "-10"}, {"int16", int16(-1000), "-1000"}, {"int32", int32(-100000), "-100000"},
		{"int64", int64(-9007199254740993), "-9007199254740993"}, {"uint", uint(10), "10"}, {"uint8", uint8(10), "10"},
		{"uint16", uint16(1000), "1000"}, {"uint32", uint32(100000), "100000"}, {"uint64", uint64(18446744073709551615), "18446744073709551615"},
		{"float32", float32(0.1), "0.1"}, {"float64", float64(10.25), "10.25"}, {"json_number", json.Number("9007199254740993"), "9007199254740993"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := s.CallTool(context.Background(), "native_numbers", map[string]any{"page": tc.value, "id": tc.value})
			if got, ok := res.(input); err != nil || !ok || got.Page != tc.want || got.ID != tc.want {
				t.Fatalf("got %#v err=%v, want %q", res, err, tc.want)
			}
		})
	}
}

func TestToolCallsKeepUnphrasedClientRefusals(t *testing.T) {
	s := NewServer()
	_ = s.RegisterTool("unphrased", "Unphrased", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) {
		return nil, fmt.Errorf("private wrapper: %w", handler.Errorf(422, "public caller message"))
	})
	got := rpcErrCall(t, s, "tools/call", `{"name":"unphrased","arguments":{}}`)
	data, ok := got.Data.(map[string]any)
	if got.Code != ErrInvalidParams || got.Message != "public caller message" || !ok || data["code"] != 422 {
		t.Fatalf("got %+v", got)
	}
	if _, present := data["reason"]; present {
		t.Fatalf("unexpected reason: %#v", data)
	}
}

func nilStringMap() map[string]any { return nil }

func TestToolPanicBecomesRPCError(t *testing.T) {
	for _, tc := range []struct {
		name    string
		handler ToolHandler
	}{
		{"happy", func(context.Context, map[string]any) (any, error) { return "ok", nil }},
		{"type-assertion", func(_ context.Context, p map[string]any) (any, error) { _ = p["id"].(string); return nil, nil }},
		{"nil-map", func(context.Context, map[string]any) (any, error) { nilStringMap()["x"] = 1; return nil, nil }},
		{"secret", func(context.Context, map[string]any) (any, error) { panic("super-secret-internal-detail") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewServer()
			_ = s.RegisterTool("t", "", nil, tc.handler)
			res, err := s.callTool(context.Background(), "t", map[string]any{"id": 123})
			if tc.name == "happy" {
				if err != nil || res != "ok" {
					t.Fatalf("happy = %v %v", res, err)
				}
				return
			}
			var rpcErr *RPCError
			if !errors.As(err, &rpcErr) || rpcErr.Code != ErrInternalError || strings.Contains(rpcErr.Message, "super-secret-internal-detail") {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestParamsTypeConfusionRefused(t *testing.T) {
	s := NewServer()
	mustRegisterOpen(t, s, "t")
	_ = s.RegisterPrompt("p", noopPrompt)
	for _, c := range []struct{ method, params string }{
		{"tools/call", `{"name":5}`}, {"tools/call", `{"name":{"a":1}}`}, {"prompts/get", `{"name":true}`}, {"prompts/get", `{"name":["p"]}`},
		{"tools/call", `{"name":"t","arguments":"flat"}`}, {"tools/call", `{"name":"t","arguments":[1,2]}`},
		{"prompts/get", `{"name":"p","arguments":"flat"}`}, {"prompts/get", `{"name":"p","arguments":{"a":1}}`},
		{"resources/read", `{"uri":7}`}, {"resources/read", `{"uri":{"a":1}}`}, {"resources/read", `{"uri":["x"]}`},
		{"resources/subscribe", `{"uri":true}`}, {"resources/subscribe", `{"uri":9.5}`},
	} {
		if got := rpcErrCall(t, s, c.method, c.params); got.Code != ErrInvalidParams {
			t.Errorf("%s %s: code = %d, want %d", c.method, c.params, got.Code, ErrInvalidParams)
		}
	}
}

func TestListHugePageSizeDoesNotOverflow(t *testing.T) {
	s := &Server{listPageSize: math.MaxInt}
	if p, c := pageList(s, "tools/list", []int{1, 2, 3}, 1); len(p) != 2 || c != "" {
		t.Fatalf("page=%v cursor=%q", p, c)
	}
}
