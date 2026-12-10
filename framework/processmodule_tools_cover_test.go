package framework

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/moduleproto"
)

// This file adds unit coverage for the PURE tool-namespacing + schema helpers
// in processmodule_tools.go that are not already covered by the existing
// tool-surface tests.

// ---- splitModuleTool ----

func TestSplitModuleTool_validAndInvalid(t *testing.T) {
	cases := []struct {
		in   string
		mod  string
		tool string
		ok   bool
	}{
		{"module.demo.search", "demo", "search", true},
		{"module.a.b.c", "a", "b.c", true}, // tool id may contain dots after the first sep
		{"demo.search", "", "", false},     // missing module. prefix
		{"module.", "", "", false},         // no tool id after sep
		{"module.demo", "", "", false},     // no sep at all
		{"module..search", "", "", false},  // empty module name
		{"plain", "", "", false},           // not a module tool
		{"", "", "", false},
	}
	for _, c := range cases {
		mod, tool, ok := splitModuleTool(c.in)
		if mod != c.mod || tool != c.tool || ok != c.ok {
			t.Errorf("splitModuleTool(%q) = %q,%q,%t want %q,%q,%t",
				c.in, mod, tool, ok, c.mod, c.tool, c.ok)
		}
	}
}

// ---- moduleToolNamespace (round-trip with splitModuleTool) ----

func TestModuleToolNamespace_roundTrips(t *testing.T) {
	name := moduleToolNamespace("demo", "search")
	if name != "module.demo.search" {
		t.Fatalf("namespace = %q", name)
	}
	mod, tool, ok := splitModuleTool(name)
	if !ok || mod != "demo" || tool != "search" {
		t.Errorf("split round-trip = %q,%q,%t", mod, tool, ok)
	}
}

// ---- UnregisterTools ----

func TestUnregisterTools_removesFromServerAndOwner(t *testing.T) {
	srv := mcp.NewServer()
	reg := NewModuleToolRegistry(srv, nil)
	if err := reg.UnregisterTools("unknown"); err != nil {
		t.Fatalf("UnregisterTools(unknown) returned %v, want nil", err)
	}
	demoTool := []moduleproto.Tool{{ID: "ping", Description: "ping"}}
	otherTool := []moduleproto.Tool{{ID: "pong", Description: "pong"}}
	if err := reg.RegisterTools("demo", demoTool); err != nil {
		t.Fatalf("RegisterTools(demo): %v", err)
	}
	if err := reg.RegisterTools("other", otherTool); err != nil {
		t.Fatalf("RegisterTools(other): %v", err)
	}
	if err := reg.UnregisterTools("demo"); err != nil {
		t.Fatalf("UnregisterTools(demo): %v", err)
	}
	if _, ok := reg.ModuleFor("module.demo.ping"); ok {
		t.Error("ModuleFor(module.demo.ping) still reported an owner after UnregisterTools")
	}
	if srv.HasTool("module.demo.ping") {
		t.Error("mcp.Server still holds module.demo.ping after UnregisterTools")
	}
	if mod, ok := reg.ModuleFor("module.other.pong"); !ok || mod != "other" {
		t.Errorf("ModuleFor(module.other.pong) = (%q, %v), want (other, true)", mod, ok)
	}
	if !srv.HasTool("module.other.pong") {
		t.Error("UnregisterTools(demo) removed another module's tool")
	}
	if err := reg.RegisterTools("demo", demoTool); err != nil {
		t.Fatalf("re-registering demo after UnregisterTools failed: %v", err)
	}
	if !srv.HasTool("module.demo.ping") {
		t.Error("re-registered module.demo.ping not found on mcp.Server")
	}
}

func runToolRegLoop(t *testing.T, wg *sync.WaitGroup, label string, fn func() error) {
	t.Helper()
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 25 {
			if err := fn(); err != nil {
				t.Errorf("%s: %v", label, err)
			}
		}
	}()
}

func TestRegisterAndUnregisterTools_concurrentSerialized(t *testing.T) {
	srv := mcp.NewServer()
	reg := NewModuleToolRegistry(srv, nil)
	tools := []moduleproto.Tool{
		{ID: "a", Description: "a"},
		{ID: "b", Description: "b"},
	}
	var wg sync.WaitGroup
	for range 4 {
		runToolRegLoop(t, &wg, "RegisterTools", func() error { return reg.RegisterTools("demo", tools) })
		runToolRegLoop(t, &wg, "UnregisterTools", func() error { return reg.UnregisterTools("demo") })
	}
	wg.Wait()
	if err := reg.UnregisterTools("demo"); err != nil {
		t.Fatalf("final UnregisterTools: %v", err)
	}
	if srv.HasTool("module.demo.a") || srv.HasTool("module.demo.b") {
		t.Fatal("tools still registered after final UnregisterTools")
	}
}

func TestDispatchToolCall_refusesDisabledModule(t *testing.T) {
	sup := &ProcessModuleSupervisor{
		slots: map[string]*moduleSlot{
			"demo": {name: "demo", state: StateReady, enabled: false},
		},
	}
	_, err := sup.dispatchToolCall(context.Background(), "demo", "ping", nil)
	if err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("dispatchToolCall on disabled Ready module = %v, want disabled error", err)
	}
}

// ---- decodeModuleToolSchema ----

func TestDecodeModuleToolSchema_emptyAndInvalid(t *testing.T) {
	if got := decodeModuleToolSchema(nil); len(got) != 0 {
		t.Errorf("decodeModuleToolSchema(nil) = %+v, want empty map", got)
	}
	if got := decodeModuleToolSchema(json.RawMessage(`not-json`)); len(got) != 0 {
		t.Errorf("decodeModuleToolSchema(garbage) = %+v, want empty map", got)
	}
	// A non-object JSON value (array) → empty map.
	if got := decodeModuleToolSchema(json.RawMessage(`[1,2]`)); len(got) != 0 {
		t.Errorf("decodeModuleToolSchema(array) = %+v, want empty map", got)
	}
}

func TestDecodeModuleToolSchema_object(t *testing.T) {
	got := decodeModuleToolSchema(json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}}}`))
	if got["type"] != "object" {
		t.Errorf("decodeModuleToolSchema = %+v", got)
	}
}

// ---- ModuleToolDigest edge cases ----

func TestModuleToolDigest_emptySchemaDeterministic(t *testing.T) {
	a := ModuleToolDigest(moduleproto.Tool{ID: "x", Name: "X"})
	b := ModuleToolDigest(moduleproto.Tool{ID: "x", Name: "X"})
	if a != b {
		t.Error("ModuleToolDigest not deterministic for identical tools")
	}
	// Different input → different digest.
	c := ModuleToolDigest(moduleproto.Tool{ID: "x", Name: "Y"})
	if a == c {
		t.Error("digest collision on different Name")
	}
}

func TestModuleToolDigest_schemaChangeAltersDigest(t *testing.T) {
	base := moduleproto.Tool{ID: "x", Name: "X", InputSchema: json.RawMessage(`{"type":"object"}`)}
	alt := base
	alt.InputSchema = json.RawMessage(`{"type":"string"}`)
	if ModuleToolDigest(base) == ModuleToolDigest(alt) {
		t.Error("schema change did not alter digest")
	}
}

// ---- GateForModule without supervisor (covers the nil-sup branch) ----

func TestGateForModule_nilSupervisorErrors(t *testing.T) {
	reg := NewModuleToolRegistry(mcp.NewServer(), nil)
	if err := reg.GateForModule("demo"); err == nil {
		t.Error("GateForModule with nil supervisor must error (omit tool)")
	}
}

// ---- RegisterTools collision against a non-module tool already in server ----

func TestRegisterTools_shadowedByNonModuleTool(t *testing.T) {
	srv := mcp.NewServer()
	// Pre-install an in-process tool whose name collides with the namespaced
	// form a module would claim, so RegisterTools hits the "shadowed by a
	if err := srv.RegisterTool("module.demo.x", "in-process shadow", nil, func(_ context.Context, _ map[string]any) (any, error) { return nil, nil }); err != nil {
		t.Fatalf("seed shadow tool: %v", err)
	}
	reg := NewModuleToolRegistry(srv, nil)
	err := reg.RegisterTools("demo", []moduleproto.Tool{{ID: "x", Name: "X"}})
	if err == nil {
		t.Fatal("RegisterTools must refuse a name shadowed by a non-module tool")
	}
	if !strings.Contains(err.Error(), "module.demo.x") {
		t.Errorf("collision error = %v, want namespaced name in message", err)
	}
}

// A tool call with no supervisor, or a not-ready module, answers the
// retryable unavailable error, never the internal not-ready sentinel.
func TestModuleToolHandler_notReadyAnswersUnavailable(t *testing.T) {
	sup := newBareTestSupervisor(t, newTestStore(t), &TrustedProcessRunner{})
	defer sup.Close(context.Background())
	for name, r := range map[string]*ModuleToolRegistry{
		"nil supervisor": NewModuleToolRegistry(nil, nil),
		"not ready":      NewModuleToolRegistry(nil, sup),
	} {
		_, err := r.newToolHandler("demo", "search")(context.Background(), nil)
		if err != errModuleToolUnavailable || errors.Is(err, ErrModuleToolNotReady) {
			t.Errorf("%s: err = %v, want errModuleToolUnavailable and not ErrModuleToolNotReady", name, err)
		}
	}
}

// ---- callerFromCtx (user-present + anonymous branches) ----

func TestCallerFromCtx_anonymousAndWithUser(t *testing.T) {
	// Anonymous: no user in context → empty Subject.
	got := callerFromCtx(context.Background(), "hdl")
	if got.Subject != "" || got.Delegation != "hdl" {
		t.Errorf("anonymous callerFromCtx = %+v", got)
	}
	// With a resolved user → Subject is its fmt.Sprint form.
	ctx := handler.SetUser(context.Background(), "user-7")
	got = callerFromCtx(ctx, "hdl2")
	if got.Subject != "user-7" || got.Delegation != "hdl2" {
		t.Errorf("callerFromCtx with user = %+v", got)
	}
}
