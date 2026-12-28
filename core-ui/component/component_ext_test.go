package component_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/render"
)

type plainComp struct{}

func (plainComp) Render() render.HTML { return "plain" }

type ctxKey struct{}
type actionCallerKey struct{}

type ctxAwareComp struct{}

func (ctxAwareComp) Render() render.HTML { return "fallback" }
func (ctxAwareComp) RenderCtx(ctx context.Context) render.HTML {
	if v, ok := ctx.Value(ctxKey{}).(string); ok {
		return render.HTML("ctx:" + v)
	}
	return "ctx:nil"
}

type ctxOnlyComp struct{ component.ContextOnly }

func (*ctxOnlyComp) RenderCtx(context.Context) render.HTML { return "ctx-only" }

func TestSafeRenderCtx_PrefersContextComponent(t *testing.T) {
	ctx := context.WithValue(context.Background(), ctxKey{}, "hello")
	if got, err := component.SafeRenderCtx(ctx, ctxAwareComp{}); err != nil || !strings.Contains(string(got), "ctx:hello") {
		t.Fatalf("got %q err=%v", got, err)
	}
}

func TestSafeRenderCtx_FallsBackToRender(t *testing.T) {
	if got, err := component.SafeRenderCtx(context.Background(), plainComp{}); err != nil || got != "plain" {
		t.Fatalf("got %q err=%v", got, err)
	}
}

func TestContextOnly_EmbedSatisfiesComponent(t *testing.T) {
	var c component.Component = &ctxOnlyComp{}
	if got, err := component.SafeRenderCtx(context.Background(), c); err != nil || got != "ctx-only" {
		t.Fatalf("got %q err=%v", got, err)
	}
}

func TestSafeRender_DelegatesToContext(t *testing.T) {
	if got, err := component.SafeRender(ctxAwareComp{}); err != nil || !strings.Contains(string(got), "ctx:nil") {
		t.Fatalf("got %q err=%v", got, err)
	}
}

func TestComponentContext_CarriesRequestContext(t *testing.T) {
	base := context.WithValue(context.Background(), actionCallerKey{}, "caller-77")
	cc := component.NewComponentContextFor(base, "mutate", "target", map[string]string{"id": "42"})
	var asCtx context.Context = cc
	if asCtx.Value(actionCallerKey{}) != "caller-77" || cc.EventName != "mutate" || cc.TargetID != "target" || cc.Param("id") != "42" {
		t.Errorf("context mismatch: %+v", cc)
	}
}

func TestComponentContext_PropagatesCancellation(t *testing.T) {
	base, cancel := context.WithCancel(context.Background())
	cc := component.NewComponentContextFor(base, "e", "", nil)
	select {
	case <-cc.Done():
		t.Fatal("Done fired early")
	default:
	}
	if cc.Err() != nil {
		t.Errorf("Err() = %v", cc.Err())
	}
	cancel()
	select {
	case <-cc.Done():
	case <-time.After(time.Second):
		t.Fatal("Done did not fire")
	}
	if !errors.Is(cc.Err(), context.Canceled) {
		t.Errorf("Err() = %v", cc.Err())
	}
}

func TestComponentContext_PropagatesDeadline(t *testing.T) {
	want := time.Now().Add(time.Hour)
	base, cancel := context.WithDeadline(context.Background(), want)
	defer cancel()
	if got, ok := component.NewComponentContextFor(base, "e", "", nil).Deadline(); !ok || !got.Equal(want) {
		t.Errorf("Deadline() = (%v, %v), want %v", got, ok, want)
	}
}

func TestComponentContext_NilCtxBehavesAsBackground(t *testing.T) {
	for name, cc := range map[string]*component.ComponentContext{
		"NewComponentContext": component.NewComponentContext("e", "", nil),
		"zero value":          {},
	} {
		t.Run(name, func(t *testing.T) {
			if _, ok := cc.Deadline(); ok || cc.Done() != nil || cc.Err() != nil || cc.Value(actionCallerKey{}) != nil {
				t.Errorf("nil ctx mismatch on %s", name)
			}
		})
	}
}

func TestComponentContext_StateAccessorsOptional(t *testing.T) {
	cc := component.NewComponentContext("e", "", nil)
	if cc.GetState("missing") != nil {
		t.Error("expected nil")
	}
	cc.SetState("k", "v")
	store := map[string]any{}
	cc.StateGetter = func(k string) any { return store[k] }
	cc.StateSetter = func(k string, v any) { store[k] = v }
	cc.SetState("k", "v")
	if cc.GetState("k") != "v" || cc.GetState("missing") != nil {
		t.Error("state accessor mismatch")
	}
}

func TestComponentContext_ParamHelpers(t *testing.T) {
	cc := component.NewComponentContext("e", "", map[string]string{"n": "7", "bad": "x"})
	if cc.Param("n") != "7" || cc.Param("absent") != "" {
		t.Error("Param mismatch")
	}
	if got, err := cc.ParamInt("n"); err != nil || got != 7 {
		t.Errorf("ParamInt(n) = (%d, %v)", got, err)
	}
	if _, err := cc.ParamInt("bad"); err == nil {
		t.Error("ParamInt(bad) succeeded")
	}
}

func TestWidgetRendersContext(t *testing.T) {
	for _, child := range []component.Component{ctxAwareComp{}, &ctxOnlyComp{}, plainComp{}} {
		w := component.NewWidget("cart", child)
		ctx := context.WithValue(context.Background(), ctxKey{}, "cart-user")
		want := component.RenderComponentCtx(ctx, child)
		if got := component.RenderComponentCtx(ctx, w); !strings.Contains(string(got), string(want)) || want == "" {
			t.Fatalf("widget %T = %q, want %q", child, got, want)
		}
		if wantBg := component.RenderComponentCtx(context.Background(), child); !strings.Contains(string(w.Render()), string(wantBg)) {
			t.Fatalf("bg widget %T missing %q", child, wantBg)
		}
	}
}

func TestCompositionPrefersContext(t *testing.T) {
	child := &ctxOnlyComp{}
	if component.RenderComponent(child) != "ctx-only" || component.ComponentList(child) != "ctx-only" {
		t.Fatal("composition did not prefer RenderCtx")
	}
}
