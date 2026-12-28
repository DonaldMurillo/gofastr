package component

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
)

type staticComp struct{ html render.HTML }

func (s *staticComp) Render() render.HTML { return s.html }

type interactiveComp struct {
	component ComponentBase
	clicks    int
}

func (*interactiveComp) Render() render.HTML {
	return render.Tag("button", nil, render.Text("click me"))
}
func (*interactiveComp) Actions() {
	On("click", func(*ComponentContext) {})
	On("hover", func(*ComponentContext) {})
}

type childComp struct{ label string }

func (c *childComp) Render() render.HTML { return render.Tag("span", nil, render.Text(c.label)) }

type parentComp struct{ child *childComp }

func (p *parentComp) Render() render.HTML { return render.Tag("div", nil, p.child.Render()) }

type greetComponent struct{ name string }

func (g *greetComponent) Render() render.HTML {
	return render.Tag("span", nil, render.Text("Hello "+g.name))
}

type counterComponent struct{}

func (*counterComponent) Render() render.HTML { return render.Tag("button", nil, render.Text("count")) }
func (*counterComponent) Actions()            { On("click", func(*ComponentContext) {}) }

type panicComponent struct{ msg string }

func (p panicComponent) Render() render.HTML { panic(p.msg) }

type customErrorBoundary struct{}

func (*customErrorBoundary) Render() render.HTML { panic("oh no") }
func (*customErrorBoundary) RenderError(err error) render.HTML {
	return render.HTML("<div>Custom error: " + err.Error() + "</div>")
}

type panicActionsComponent struct{ interactiveComp }

func (*panicActionsComponent) Actions() {
	On("partial", func(*ComponentContext) {})
	panic("actions\nforged\x1b\u202e")
}

type testStreamNodeComponent struct{ streamBody, nodeBody, htmlBody string }

func (c testStreamNodeComponent) Render() render.HTML { return render.HTML(c.htmlBody) }
func (c testStreamNodeComponent) RenderNode(context.Context) render.Node {
	return render.HTML(c.nodeBody)
}
func (c testStreamNodeComponent) RenderTo(_ context.Context, b *render.Buf) {
	b.WriteString(c.streamBody)
}

type testOnlyNodeComponent struct{ nodeBody string }

func (c testOnlyNodeComponent) Render() render.HTML { return "fallback" }
func (c testOnlyNodeComponent) RenderNode(context.Context) render.Node {
	return render.HTML(c.nodeBody)
}

type testPanickingStreamComponent struct{}

func (testPanickingStreamComponent) Render() render.HTML { return "" }
func (testPanickingStreamComponent) RenderTo(_ context.Context, b *render.Buf) {
	b.WriteString(`<div class="partial">leaked-before-panic`)
	panic("boom <script>")
}

type testPanickingBoundaryStream struct{}

func (testPanickingBoundaryStream) Render() render.HTML { return "" }
func (testPanickingBoundaryStream) RenderTo(_ context.Context, b *render.Buf) {
	b.WriteString("<p>partial-fragment")
	panic("boundary-boom")
}
func (testPanickingBoundaryStream) RenderError(error) render.HTML {
	return `<div class="custom-fallback">handled</div>`
}

type testCtxOnlyComp struct {
	ContextOnly
	body string
}

func (c testCtxOnlyComp) RenderCtx(context.Context) render.HTML { return render.HTML(c.body) }

type testPlainComp struct{ body string }

func (c testPlainComp) Render() render.HTML { return render.HTML(c.body) }

type testNilNodeComp struct{}

func (testNilNodeComp) Render() render.HTML                    { return "unused" }
func (testNilNodeComp) RenderNode(context.Context) render.Node { return nil }

func TestInteractiveComponent(t *testing.T) {
	var c Component = &interactiveComp{}
	ic, ok := c.(InteractiveComponent)
	if !ok {
		t.Fatal("interactiveComp should satisfy InteractiveComponent")
	}
	ic.Actions()
}

func TestIsInteractive(t *testing.T) {
	if IsInteractive(&staticComp{}) || !IsInteractive(&interactiveComp{}) {
		t.Error("IsInteractive mismatch")
	}
}

func TestComponentList(t *testing.T) {
	if got := ComponentList(&staticComp{html: render.Raw("<p>a</p>")}, &staticComp{html: render.Raw("<p>b</p>")}); got != "<p>a</p><p>b</p>" {
		t.Fatalf("ComponentList = %q", got)
	}
}

func TestRenderComponent(t *testing.T) {
	c := &staticComp{html: render.Raw("<span>hi</span>")}
	if got := RenderComponent(c); got != c.Render() {
		t.Fatalf("RenderComponent = %q", got)
	}
}

func TestComponentContext(t *testing.T) {
	ctx := NewComponentContext("click", "btn-1", map[string]string{"x": "42", "y": "hello"})
	if ctx.EventName != "click" || ctx.TargetID != "btn-1" {
		t.Errorf("ctx = %+v", ctx)
	}
}

func TestActionRegistry(t *testing.T) {
	reg := NewActionRegistry()
	if reg.HasActions() {
		t.Error("new registry has actions")
	}
	h := func(*ComponentContext) {}
	reg.Register(ActionDef{Event: "click", Handler: h})
	reg.Register(ActionDef{Event: "submit", Handler: h})
	if click, ok := reg.Get("click"); !reg.HasActions() || !ok || click.Event != "click" || len(reg.All()) != 2 {
		t.Fatalf("registry mismatch: %+v", reg.All())
	}
	if _, ok := reg.Get("hover"); ok {
		t.Error("Get(hover) succeeded")
	}
}

func TestOn(t *testing.T) {
	reg := NewActionRegistry()
	prev := currentRegistry
	currentRegistry = reg
	defer func() { currentRegistry = prev }()
	def := On("keydown", func(*ComponentContext) {})
	if got, ok := reg.Get("keydown"); def.Event != "keydown" || !reg.HasActions() || !ok || got.Handler == nil {
		t.Errorf("On mismatch: %+v", def)
	}
}

func TestExtractActions(t *testing.T) {
	reg := ExtractActions(&interactiveComp{})
	click, ok1 := reg.Get("click")
	_, ok2 := reg.Get("hover")
	if !reg.HasActions() || !ok1 || click.Handler == nil || !ok2 || len(reg.All()) != 2 {
		t.Fatalf("ExtractActions mismatch: %+v", reg.All())
	}
}

func TestExtractActionsNonInteractive(t *testing.T) {
	if ExtractActions(&staticComp{html: render.Raw("<p>hi</p>")}).HasActions() {
		t.Error("expected empty registry")
	}
}

func TestComponentComposition(t *testing.T) {
	if got := (&parentComp{child: &childComp{label: "inner"}}).Render(); got != "<div><span>inner</span></div>" {
		t.Fatalf("composition = %q", got)
	}
}

func TestNewWidget(t *testing.T) {
	if w := NewWidget("greet", &greetComponent{name: "World"}); w.ID != "greet" {
		t.Errorf("ID = %s", w.ID)
	}
}

func TestWidgetRender(t *testing.T) {
	s := string(NewWidget("greet", &greetComponent{name: "World"}).Render())
	if !strings.Contains(s, `data-widget="greet"`) || strings.Contains(s, `data-hydrate=`) || !strings.Contains(s, "Hello World") {
		t.Errorf("widget render = %s", s)
	}
}

func TestSafeRenderPanickingComponent(t *testing.T) {
	if html, err := SafeRender(panicComponent{msg: "oh no"}); err == nil || !strings.Contains(string(html), "Error:") {
		t.Errorf("got html=%q err=%v", html, err)
	}
}

func TestSafeRenderErrorBoundary(t *testing.T) {
	if html, err := SafeRender(&customErrorBoundary{}); err == nil || !strings.Contains(string(html), "Custom error") {
		t.Errorf("got html=%q err=%v", html, err)
	}
}

func TestSafeRenderNormalComponent(t *testing.T) {
	if html, err := SafeRender(&staticComp{html: render.Raw("<p>fine</p>")}); err != nil || html != "<p>fine</p>" {
		t.Errorf("got html=%q err=%v", html, err)
	}
}

func TestWidgetInteractive(t *testing.T) {
	if NewWidget("greet", &greetComponent{name: "World"}).IsInteractive() || !NewWidget("counter", &counterComponent{}).IsInteractive() {
		t.Error("Widget.IsInteractive mismatch")
	}
}

func TestActionsSortedByEvent(t *testing.T) {
	reg := NewActionRegistry()
	want := []string{"change", "click", "input", "keydown", "submit"}
	for _, ev := range want {
		reg.Register(ActionDef{Event: ev})
	}
	for range 100 {
		var got []string
		for _, a := range reg.All() {
			got = append(got, a.Event)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}

func TestActionPanicIsLoggedAndEmpty(t *testing.T) {
	var out bytes.Buffer
	prevLog := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&out, nil)))
	t.Cleanup(func() { slog.SetDefault(prevLog) })
	prevReg, sentinel := currentRegistry, NewActionRegistry()
	currentRegistry = sentinel
	t.Cleanup(func() { currentRegistry = prevReg })
	reg := ExtractActions(&panicActionsComponent{})
	if reg == nil || reg.HasActions() || currentRegistry != sentinel {
		t.Fatalf("panic extraction failed: reg=%#v", reg)
	}
	var rec map[string]any
	if err := json.Unmarshal(out.Bytes(), &rec); err != nil {
		t.Fatalf("missing log: %q (%v)", out.String(), err)
	}
	pt, _ := rec["panic"].(string)
	st, _ := rec["stack"].(string)
	if !strings.Contains(pt, "actions") || strings.ContainsAny(pt, "\n\x1b\u202e") || !strings.Contains(st, "runtime/debug.Stack") || rec["component"] == nil {
		t.Fatalf("unsafe diagnostic: %#v", rec)
	}
	if healthy := ExtractActions(&interactiveComp{}); healthy == nil || len(healthy.All()) != 2 || currentRegistry != sentinel {
		t.Fatalf("poisoned next extraction: %#v", healthy)
	}
}

func TestSafeRenderEscapesPanicMessage(t *testing.T) {
	for _, tc := range []struct{ name, msg, raw, esc string }{
		{"img", `<img src=x onerror=alert(1)>`, `<img src=x onerror=alert(1)>`, `&lt;img src=x onerror=alert(1)&gt;`},
		{"script", `</strong><script>alert(1)</script>`, `<script>alert(1)</script>`, `&lt;script&gt;`},
		{"attr", `"><svg/onload=alert(1)>`, `<svg/onload=alert(1)>`, `&lt;svg/onload=alert(1)&gt;`},
		{"benign", "oh no", "", "oh no"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			html, err := SafeRender(panicComponent{msg: tc.msg})
			out := string(html)
			if err == nil || (tc.raw != "" && strings.Contains(out, tc.raw)) || !strings.Contains(out, tc.esc) {
				t.Errorf("escape mismatch: err=%v out=%s", err, out)
			}
		})
	}
}

func TestSafeRenderFallbackScrubsPanicValue(t *testing.T) {
	html, err := SafeRender(panicComponent{msg: "boom\x00\x1b]0;pwned\x07"})
	out := string(html)
	if err == nil || strings.ContainsAny(out, "\x00\x1b\x07") || !strings.Contains(out, "boom]0;pwned") {
		t.Errorf("scrub mismatch: err=%v out=%q", err, out)
	}
	html, err = SafeRender(panicComponent{msg: strings.Repeat("A", 8<<10)})
	if err == nil || len(html) > (4<<10)+512 || !strings.Contains(string(html), " … (truncated)") {
		t.Errorf("truncation mismatch: err=%v len=%d", err, len(html))
	}
}

func TestWidgetBehaviorURLMatchesRuntimeGate(t *testing.T) {
	shape := regexp.MustCompile(`^/__gofastr/widget/[A-Za-z0-9_-]+\.js$`)
	for _, id := range []string{"user-edit", "a b", "inv/2024", "café", `quote"`, "..%2eevil", "tab\tid"} {
		out := string(NewWidget(id, &counterComponent{}).Render())
		i := strings.Index(out, `data-behavior="`)
		if i < 0 {
			t.Fatalf("widget %q missing data-behavior", id)
		}
		val := out[i+len(`data-behavior="`):]
		if j := strings.Index(val, `"`); j >= 0 {
			val = val[:j]
		}
		if !shape.MatchString(strings.ReplaceAll(val, "&quot;", `"`)) {
			t.Errorf("SECURITY: NewWidget(%q) emitted data-behavior=%q", id, val)
		}
	}
}

func TestSafeRenderToPrefersStreamThenNode(t *testing.T) {
	var b render.Buf
	SafeRenderTo(context.Background(), testStreamNodeComponent{streamBody: "<p>stream</p>", nodeBody: "<p>node</p>", htmlBody: "<p>html</p>"}, &b)
	if b.HTML() != "<p>stream</p>" {
		t.Fatalf("got %q", b.HTML())
	}
	b.Truncate(0)
	SafeRenderTo(context.Background(), testOnlyNodeComponent{nodeBody: "<p>node-only</p>"}, &b)
	if b.HTML() != "<p>node-only</p>" {
		t.Fatalf("got %q", b.HTML())
	}
}

func TestSafeRenderToRollsBackPartialWritesOnPanic(t *testing.T) {
	var b render.Buf
	b.WriteString("<header>keep</header>")
	SafeRenderTo(context.Background(), testPanickingStreamComponent{}, &b)
	if got := string(b.HTML()); !strings.HasPrefix(got, "<header>keep</header>") || strings.Contains(got, "leaked-before-panic") || strings.Contains(got, "<script>") {
		t.Fatalf("rollback mismatch: %q", got)
	}
	b.Truncate(0)
	b.WriteString("<header>keep</header>")
	SafeRenderTo(context.Background(), testPanickingBoundaryStream{}, &b)
	if b.HTML() != `<header>keep</header><div class="custom-fallback">handled</div>` {
		t.Fatalf("boundary rollback mismatch: %q", b.HTML())
	}
}

func TestRenderComponentCtxAndToAllDispatchPaths(t *testing.T) {
	ctx := context.Background()
	if RenderComponentCtx(ctx, testStreamNodeComponent{streamBody: "<s>1</s>"}) != "<s>1</s>" ||
		RenderComponentCtx(ctx, testOnlyNodeComponent{nodeBody: "<n>2</n>"}) != "<n>2</n>" {
		t.Fatal("RenderComponentCtx dispatch mismatch")
	}
	var b render.Buf
	RenderComponentTo(ctx, testCtxOnlyComp{body: "<c>3</c>"}, &b)
	RenderComponentTo(ctx, testPlainComp{body: "<p>4</p>"}, &b)
	RenderComponentTo(ctx, testNilNodeComp{}, &b)
	if b.HTML() != "<c>3</c><p>4</p>" {
		t.Fatalf("RenderComponentTo = %q", b.HTML())
	}
}
