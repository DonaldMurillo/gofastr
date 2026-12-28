package tool

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
)

type (
	stubSink     struct{}
	fakeTool     string
	staticSource struct {
		name  string
		tools []Tool
	}
)

func (*stubSink) EmitProgress(string)     {}
func (*stubSink) EmitEvent(control.Event) {}
func (f fakeTool) Name() string           { return string(f) }
func (f fakeTool) Description() string    { return "fake " + string(f) }
func (f fakeTool) InputSchema() []byte    { return []byte(`{}`) }
func (f fakeTool) Mutating() bool         { return false }
func (f fakeTool) Run(context.Context, ToolCall, EventSink) (*ToolResult, error) {
	return &ToolResult{}, nil
}
func (s staticSource) Name() string                          { return s.name }
func (s staticSource) Tools(context.Context) ([]Tool, error) { return s.tools, nil }
func src(name string, names ...string) ToolSource {
	ts := make([]Tool, len(names))
	for i, n := range names {
		ts[i] = fakeTool(n)
	}
	return staticSource{name, ts}
}
func TestChainOrder(t *testing.T) {
	var trace []string
	mk := func(l string) Middleware {
		return func(ctx context.Context, c ToolCall, s EventSink, next Handler) (*ToolResult, error) {
			trace = append(trace, "before:"+l)
			r, err := next(ctx, c, s)
			trace = append(trace, "after:"+l)
			return r, err
		}
	}
	base := func(context.Context, ToolCall, EventSink) (*ToolResult, error) {
		trace = append(trace, "base")
		return &ToolResult{}, nil
	}
	if _, err := Chain(base, mk("a"), mk("b"), mk("c"))(context.Background(), ToolCall{}, &stubSink{}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(trace, []string{"before:a", "before:b", "before:c", "base", "after:c", "after:b", "after:a"}) {
		t.Fatalf("trace = %v", trace)
	}
}
func TestChainPropagatesError(t *testing.T) {
	want := errors.New("boom")
	mw := func(ctx context.Context, c ToolCall, s EventSink, next Handler) (*ToolResult, error) {
		return next(ctx, c, s)
	}
	base := func(context.Context, ToolCall, EventSink) (*ToolResult, error) { return nil, want }
	if _, err := Chain(base, mw)(context.Background(), ToolCall{}, &stubSink{}); !errors.Is(err, want) {
		t.Fatalf("err = %v", err)
	}
}
func TestRegistryRegisterAndLookup(t *testing.T) {
	r := NewRegistry()
	if err := r.Register(context.Background(), src("builtin", "Read", "Write")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Lookup("Read"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Lookup("Nope"); err == nil {
		t.Fatal("expected unknown error")
	}
	if got := r.List(); len(got) != 2 || got[0].Name() != "Read" || got[1].Name() != "Write" || r.SourceOf("Read") != "builtin" {
		t.Fatalf("List=%v SourceOf=%q", got, r.SourceOf("Read"))
	}
}
func TestRegistryDuplicateSourceRejected(t *testing.T) {
	r := NewRegistry()
	_ = r.Register(context.Background(), src("builtin", "Read"))
	if err := r.Register(context.Background(), src("builtin", "Read")); err == nil {
		t.Fatal("expected duplicate source error")
	}
}
func TestRegistryNameCollisionAcrossSources(t *testing.T) {
	r := NewRegistry()
	mustOK(t, r.Register(context.Background(), src("a", "X")))
	if err := r.Register(context.Background(), src("b", "X")); err == nil || !strings.Contains(err.Error(), "X") {
		t.Fatalf("err = %v", err)
	}
}
func TestRegistryReplace(t *testing.T) {
	r := NewRegistry()
	_ = r.Register(context.Background(), src("mcp:kiln", "kiln.create_entity"))
	if err := r.Replace(context.Background(), "mcp:kiln", []Tool{fakeTool("kiln.create_entity_v2"), fakeTool("kiln.list")}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Lookup("kiln.create_entity"); err == nil {
		t.Error("old tool present")
	}
	if _, err := r.Lookup("kiln.create_entity_v2"); err != nil {
		t.Error("new tool missing")
	}
}
func TestLookupUnknownIsErrToolUnknown(t *testing.T) {
	if _, err := NewRegistry().Lookup("Nope"); !errors.Is(err, ErrToolUnknown) {
		t.Fatalf("err = %v", err)
	}
}
func TestRegistryCollisionLeavesRegistryUnchanged(t *testing.T) {
	ctx, r := context.Background(), NewRegistry()
	mustOK(t, r.Register(ctx, src("a", "X")))
	if r.Register(ctx, src("b", "Y", "X")) == nil {
		t.Fatal("accepted colliding source")
	}
	if _, err := r.Lookup("Y"); err == nil || r.SourceOf("X") != "a" {
		t.Fatal("refused Register mutated registry")
	}
	if err := r.Register(ctx, src("b", "Y")); err != nil {
		t.Fatal(err)
	}
	if r.Replace(ctx, "b", []Tool{fakeTool("Z"), fakeTool("X")}) == nil {
		t.Fatal("accepted colliding Replace")
	}
	if _, err := r.Lookup("Y"); err != nil {
		t.Fatal("refused Replace removed Y")
	}
	if _, err := r.Lookup("Z"); err == nil || r.SourceOf("X") != "a" {
		t.Fatal("refused Replace mutated registry")
	}
}

func mustOK(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
