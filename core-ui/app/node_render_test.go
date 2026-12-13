package app

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core/render"
)

type testNodeScreen struct {
	component.ContextOnly
}

func (testNodeScreen) RenderNode(context.Context) render.Node {
	return render.El("section", map[string]string{"id": "node-screen"}, render.TextNode("hello node"))
}

type testStreamScreen struct {
	component.ContextOnly
}

func (testStreamScreen) RenderTo(_ context.Context, w *render.Buf) {
	w.WriteString(`<section id="stream-screen">hello stream</section>`)
}

type testPanicNodeScreen struct {
	component.ContextOnly
	boundary bool
}

func (s testPanicNodeScreen) RenderNode(context.Context) render.Node {
	return render.Func(func(w *render.Buf) {
		w.WriteString(`<div id="partial-leak">should roll back</div>`)
		panic("boom")
	})
}

type testBoundaryNodeScreen struct {
	testPanicNodeScreen
}

func (testBoundaryNodeScreen) RenderError(err error) render.HTML {
	return `<div id="boundary-fallback">caught</div>`
}

func TestNewNodeLayoutStreamsFullAndPartial(t *testing.T) {
	a := NewApp("NodeApp")
	shell := NewNodeLayout("shell", LayoutSpec{
		Areas: []AreaSpec{{Name: "crumbs"}},
	}, func(ctx context.Context, l *LayoutTree) render.Node {
		return render.El("div", map[string]string{"data-shell": "1"},
			l.RouteAreaNode("crumbs", func(_ context.Context, m Match) render.Node {
				return render.TextNode("path:" + m.Path())
			}),
			l.PrimaryNode(),
		)
	})
	a.SetDefaultLayout(shell)
	a.RegisterScreen(NewScreen("/node", testNodeScreen{}).WithTitle("Node"), nil)
	a.RegisterScreen(NewScreen("/stream", testStreamScreen{}).WithTitle("Stream"), nil)

	res, err := a.RenderPageResult(context.Background(), "/node")
	if err != nil {
		t.Fatalf("RenderPageResult(/node): %v", err)
	}
	got := string(res.HTML)
	for _, want := range []string{`<!DOCTYPE html>`, `<title>Node — NodeApp</title>`, `data-shell="1"`, `path:/node`, `id="main-content"`, `id="node-screen"`, `hello node`} {
		if !strings.Contains(got, want) {
			t.Errorf("full /node missing %q in %s", want, got)
		}
	}

	sres, err := a.RenderPageResult(context.Background(), "/stream")
	if err != nil {
		t.Fatalf("RenderPageResult(/stream): %v", err)
	}
	if !strings.Contains(string(sres.HTML), `id="stream-screen"`) {
		t.Errorf("full /stream missing stream-screen: %s", sres.HTML)
	}

	pres, err := a.RenderPartialFromResult(context.Background(), "/stream", "/node")
	if err != nil {
		t.Fatalf("RenderPartialFromResult: %v", err)
	}
	if !strings.Contains(string(pres.HTML), `id="stream-screen"`) {
		t.Errorf("partial /stream missing stream-screen: %s", pres.HTML)
	}
	if len(pres.Fills) == 0 {
		t.Errorf("partial /stream did not collect route area fills")
	}
}

func TestNodePagePanicRollsBackAndHonorsErrorBoundary(t *testing.T) {
	a := NewApp("NodeApp")
	a.SetDefaultLayout(NewNodeLayout("shell", LayoutSpec{}, func(_ context.Context, l *LayoutTree) render.Node {
		return l.PrimaryNode()
	}))
	a.RegisterScreen(NewScreen("/panic", testPanicNodeScreen{}), nil)
	a.RegisterScreen(NewScreen("/boundary", testBoundaryNodeScreen{}), nil)

	if _, err := a.RenderPageResult(context.Background(), "/panic"); !errors.Is(err, ErrScreenPanicked) {
		t.Fatalf("expected ErrScreenPanicked, got %v", err)
	}

	res, err := a.RenderPageResult(context.Background(), "/boundary")
	if err != nil {
		t.Fatalf("boundary screen failed: %v", err)
	}
	got := string(res.HTML)
	if strings.Contains(got, "partial-leak") {
		t.Errorf("partial output leaked before ErrorBoundary rollback: %s", got)
	}
	if !strings.Contains(got, `id="boundary-fallback"`) {
		t.Errorf("missing ErrorBoundary fallback: %s", got)
	}
}

func TestNodeLayoutPanicReturnsErrScreenPanicked(t *testing.T) {
	a := NewApp("NodeApp")
	a.SetDefaultLayout(NewNodeLayout("shell", LayoutSpec{}, func(_ context.Context, _ *LayoutTree) render.Node {
		return render.Func(func(w *render.Buf) {
			w.WriteString(`<div id="layout-partial">leaked</div>`)
			panic("layout boom")
		})
	}))
	a.RegisterScreen(NewScreen("/node", testNodeScreen{}), nil)

	res, err := a.RenderPageResult(context.Background(), "/node")
	if !errors.Is(err, ErrScreenPanicked) {
		t.Fatalf("expected ErrScreenPanicked on panicking node layout, got err=%v html=%q", err, res.HTML)
	}
	if res.HTML != "" {
		t.Errorf("panicking node layout must not return HTML, got %q", res.HTML)
	}
}

func TestNodeLayoutValidatesPrimarySlotAndAreas(t *testing.T) {
	t.Run("duplicate primary rejected", func(t *testing.T) {
		a := NewApp("NodeApp")
		a.SetDefaultLayout(NewNodeLayout("dup", LayoutSpec{}, func(_ context.Context, l *LayoutTree) render.Node {
			return render.Group(l.PrimaryNode(), l.PrimaryNode())
		}))
		a.RegisterScreen(NewScreen("/node", testNodeScreen{}), nil)
		if _, err := a.RenderPageResult(context.Background(), "/node"); err == nil {
			t.Fatalf("expected error for duplicate PrimaryNode")
		}
	})

	t.Run("duplicate primary preserves first screen panic", func(t *testing.T) {
		a := NewApp("NodeApp")
		a.SetDefaultLayout(NewNodeLayout("dup", LayoutSpec{}, func(_ context.Context, l *LayoutTree) render.Node {
			return render.Group(l.PrimaryNode(), l.PrimaryNode())
		}))
		a.RegisterScreen(NewScreen("/panic", testPanicNodeScreen{}), nil)
		if _, err := a.RenderPageResult(context.Background(), "/panic"); !errors.Is(err, ErrScreenPanicked) {
			t.Fatalf("expected ErrScreenPanicked preserved on duplicate PrimaryNode, got %v", err)
		}
	})

	t.Run("omitted primary rejected", func(t *testing.T) {
		a := NewApp("NodeApp")
		a.SetDefaultLayout(NewNodeLayout("empty", LayoutSpec{}, func(_ context.Context, _ *LayoutTree) render.Node {
			return render.El("div", nil, render.TextNode("no primary"))
		}))
		a.RegisterScreen(NewScreen("/node", testNodeScreen{}), nil)
		if _, err := a.RenderPageResult(context.Background(), "/node"); err == nil {
			t.Fatalf("expected error for omitted PrimaryNode")
		}
	})

	t.Run("omitted declared route area rejected", func(t *testing.T) {
		a := NewApp("NodeApp")
		a.SetDefaultLayout(NewNodeLayout("missing-area", LayoutSpec{
			Areas: []AreaSpec{{Name: "crumbs"}},
		}, func(_ context.Context, l *LayoutTree) render.Node {
			return l.PrimaryNode()
		}))
		a.RegisterScreen(NewScreen("/node", testNodeScreen{}), nil)
		if _, err := a.RenderPageResult(context.Background(), "/node"); err == nil {
			t.Fatalf("expected error for omitted declared RouteArea")
		}
	})

	t.Run("HTML Primary accessor works inside NewNodeLayout", func(t *testing.T) {
		a := NewApp("NodeApp")
		a.SetDefaultLayout(NewNodeLayout("html-primary", LayoutSpec{}, func(_ context.Context, l *LayoutTree) render.Node {
			return l.Primary()
		}))
		a.RegisterScreen(NewScreen("/node", testNodeScreen{}), nil)
		res, err := a.RenderPageResult(context.Background(), "/node")
		if err != nil {
			t.Fatalf("RenderPageResult with l.Primary(): %v", err)
		}
		if !strings.Contains(string(res.HTML), `id="node-screen"`) {
			t.Errorf("expected screen content via l.Primary(), got %s", res.HTML)
		}
	})
}

type testArticleNodeScreen struct {
	component.ContextOnly
}

func (testArticleNodeScreen) ScreenArticle() ArticleMeta {
	return ArticleMeta{Headline: "Article"}
}

func (testArticleNodeScreen) RenderNode(context.Context) render.Node {
	return render.El("p", map[string]string{"id": "art-body"}, render.TextNode("article body"))
}

type testSharedIDNodeScreen struct {
	component.ContextOnly
	label string
}

func (s testSharedIDNodeScreen) RenderNode(ctx context.Context) render.Node {
	id := render.UniqueID(ctx, "shared")
	return render.El("div", map[string]string{"id": id}, render.TextNode(s.label))
}

func TestNodeLayoutPreservesScreenArticleWrapper(t *testing.T) {
	a := NewApp("NodeApp")
	a.SetDefaultLayout(NewNodeLayout("shell", LayoutSpec{}, func(_ context.Context, l *LayoutTree) render.Node {
		return l.PrimaryNode()
	}))
	a.RegisterScreen(NewScreen("/article", testArticleNodeScreen{}), nil)
	a.RegisterScreen(NewScreen("/alt", testNodeScreen{}).WithPolicy(PolicyFunc(func(context.Context) Decision {
		return Decision{Kind: DecisionRenderAlt, AltFactory: func() component.Component { return testArticleNodeScreen{} }}
	})), nil)

	for _, path := range []string{"/article", "/alt"} {
		full, err := a.RenderPageResult(context.Background(), path)
		if err != nil {
			t.Fatalf("full %s: %v", path, err)
		}
		if !strings.Contains(string(full.HTML), `<article><p id="art-body">article body</p></article>`) {
			t.Errorf("full %s missing <article> wrapper: %s", path, full.HTML)
		}
		part, err := a.RenderPartialResult(context.Background(), path)
		if err != nil {
			t.Fatalf("partial %s: %v", path, err)
		}
		if !strings.Contains(string(part.HTML), `<article><p id="art-body">article body</p></article>`) {
			t.Errorf("partial %s missing <article> wrapper: %s", path, part.HTML)
		}
	}
}

type testMainChartNodeScreen struct {
	component.ContextOnly
}

func (testMainChartNodeScreen) RenderNode(context.Context) render.Node {
	return render.Raw(`<main-chart id="mc">ok</main-chart>`)
}

func TestNodeLayoutBufferedPrimaryInventory(t *testing.T) {
	a := NewApp("NodeApp")
	a.SetDefaultLayout(NewNodeLayout("shell", LayoutSpec{}, func(_ context.Context, l *LayoutTree) render.Node {
		return render.El("div", map[string]string{"class": "wrap"}, render.Render(l.PrimaryNode()))
	}))
	a.RegisterScreen(NewScreen("/chart", testMainChartNodeScreen{}), nil)

	res, err := a.RenderPageResult(render.WithIDScope(context.Background()), "/chart")
	if err != nil {
		t.Fatalf("buffered PrimaryNode with <main-chart> failed inventory check: %v", err)
	}
	if !strings.Contains(string(res.HTML), `<main-chart id="mc">ok</main-chart>`) {
		t.Errorf("buffered PrimaryNode missing screen markup: %s", res.HTML)
	}
}

func TestNodeLayoutIDOrderMatchesPartialNavigation(t *testing.T) {
	a := NewApp("NodeApp")
	a.SetDefaultLayout(NewNodeLayout("shell", LayoutSpec{
		Areas: []AreaSpec{{Name: "crumbs"}},
	}, func(ctx context.Context, l *LayoutTree) render.Node {
		headerID := render.UniqueID(ctx, "shared")
		return render.Group(
			render.El("header", map[string]string{"id": headerID}, render.TextNode("nav")),
			l.RouteAreaNode("crumbs", func(ctx context.Context, m Match) render.Node {
				areaID := render.UniqueID(ctx, "shared")
				return render.El("span", map[string]string{"id": areaID}, render.TextNode(m.Path()))
			}),
			l.PrimaryNode(),
		)
	}))
	// Asymmetric screens: /a allocates NO "shared" ID; /b allocates "shared".
	a.RegisterScreen(NewScreen("/a", testNodeScreen{}), nil)
	a.RegisterScreen(NewScreen("/b", testSharedIDNodeScreen{label: "B"}), nil)

	fullA, err := a.RenderPageResult(render.WithIDScope(context.Background()), "/a")
	if err != nil {
		t.Fatalf("RenderPageResult(/a): %v", err)
	}
	fullB, err := a.RenderPageResult(render.WithIDScope(context.Background()), "/b")
	if err != nil {
		t.Fatalf("RenderPageResult(/b): %v", err)
	}
	partB, err := a.RenderPartialFromResult(render.WithIDScope(context.Background()), "/b", "/a")
	if err != nil {
		t.Fatalf("RenderPartialFromResult(/b <- /a): %v", err)
	}

	const wantHeader = `<header id="_k-l_3ashell--shared">nav</header>`
	const wantAreaB = `<span id="_r-l_3ashell_7ecrumbs--shared">/b</span>`
	if !strings.Contains(string(fullA.HTML), wantHeader) {
		t.Errorf("full /a retained layout header should use isolated chrome namespace %s, got: %s", wantHeader, fullA.HTML)
	}
	if !strings.Contains(string(fullB.HTML), wantHeader) {
		t.Errorf("full /b retained layout header should keep same isolated ID %s, got: %s", wantHeader, fullB.HTML)
	}
	if !strings.Contains(string(fullB.HTML), `<div id="shared">B</div>`) {
		t.Errorf("full screen /b should receive shared, got: %s", fullB.HTML)
	}
	if !strings.Contains(string(partB.HTML), `<div id="shared">B</div>`) {
		t.Errorf("partial screen /b should receive shared without colliding with retained header, got: %s", partB.HTML)
	}
	if !strings.Contains(string(fullB.HTML), wantAreaB) {
		t.Errorf("full /b RouteAreaNode should use isolated area namespace %s, got: %s", wantAreaB, fullB.HTML)
	}
	var partialArea render.HTML
	for _, f := range partB.Fills {
		if f.Addr == "l:shell~crumbs" {
			partialArea = f.HTML
		}
	}
	if string(partialArea) != wantAreaB {
		t.Errorf("partial /b kept RouteAreaNode = %q, want %q", partialArea, wantAreaB)
	}
}

type testPanicAltAreaComp struct {
	component.ContextOnly
}

func (testPanicAltAreaComp) RenderNode(context.Context) render.Node {
	return render.Func(func(w *render.Buf) {
		w.WriteString("partial-before-panic")
		panic("tenant-secret-diagnostic-123")
	})
}

func TestNodeLayoutGuardedAreaPanicDoesNotLeak(t *testing.T) {
	a := NewApp("NodeApp")
	a.SetDefaultLayout(NewNodeLayout("shell", LayoutSpec{
		Areas: []AreaSpec{{
			Name: "crumbs",
			Policy: PolicyFunc(func(context.Context) Decision {
				return Decision{Kind: DecisionRenderAlt, AltFactory: func() component.Component { return testPanicAltAreaComp{} }}
			}),
		}},
	}, func(_ context.Context, l *LayoutTree) render.Node {
		return render.Group(
			l.RouteAreaNode("crumbs", func(_ context.Context, _ Match) render.Node {
				return render.TextNode("normal")
			}),
			l.PrimaryNode(),
		)
	}))
	a.RegisterScreen(NewScreen("/a", testNodeScreen{}), nil)

	res, err := a.RenderPageResult(render.WithIDScope(context.Background()), "/a")
	if err != nil {
		t.Fatalf("RenderPageResult(/a): %v", err)
	}
	got := string(res.HTML)
	for _, forbidden := range []string{"tenant-secret-diagnostic-123", "partial-before-panic", "component render panic"} {
		if strings.Contains(got, forbidden) {
			t.Errorf("guarded area panic leaked %q into response: %s", forbidden, got)
		}
	}
	if !strings.Contains(got, `<div data-cui-area="l:shell~crumbs"></div>`) {
		t.Errorf("expected empty area div after alt panic truncation, got: %s", got)
	}
}

func TestNodeLayoutGuardedAreaAltAndLoadingNamespacesMatchPartial(t *testing.T) {
	a := NewApp("NodeApp")
	altComp := func() component.Component { return testSharedIDNodeScreen{label: "ALT"} }
	loadingComp := testSharedIDNodeScreen{label: "LOAD"}
	a.SetDefaultLayout(NewNodeLayout("shell", LayoutSpec{
		Primary: PrimaryConfig{Loading: &Loading{Show: loadingComp}},
		Areas: []AreaSpec{{
			Name:    "crumbs",
			Loading: &Loading{Show: loadingComp},
			Policy: PolicyFunc(func(context.Context) Decision {
				return Decision{Kind: DecisionRenderAlt, AltFactory: altComp}
			}),
		}},
	}, func(_ context.Context, l *LayoutTree) render.Node {
		return render.Group(
			l.RouteAreaNode("crumbs", func(_ context.Context, _ Match) render.Node {
				return render.TextNode("normal")
			}),
			l.PrimaryNode(),
		)
	}))
	a.RegisterScreen(NewScreen("/a", testNodeScreen{}), nil)
	a.RegisterScreen(NewScreen("/b", testSharedIDNodeScreen{label: "B"}), nil)

	fullB, err := a.RenderPageResult(render.WithIDScope(context.Background()), "/b")
	if err != nil {
		t.Fatalf("RenderPageResult(/b): %v", err)
	}
	partB, err := a.RenderPartialFromResult(render.WithIDScope(context.Background()), "/b", "/a")
	if err != nil {
		t.Fatalf("RenderPartialFromResult(/b <- /a): %v", err)
	}

	const wantAlt = `<div id="_r-l_3ashell_7ecrumbs--shared">ALT</div>`
	if !strings.Contains(string(fullB.HTML), wantAlt) {
		t.Errorf("full /b guarded area alt missing %s: %s", wantAlt, fullB.HTML)
	}
	var partialArea render.HTML
	for _, f := range partB.Fills {
		if f.Addr == "l:shell~crumbs" {
			partialArea = f.HTML
		}
	}
	if string(partialArea) != wantAlt {
		t.Errorf("partial /b guarded area alt = %q, want %q", partialArea, wantAlt)
	}
	if !strings.Contains(string(fullB.HTML), `<div id="shared">B</div>`) {
		t.Errorf("full /b screen should keep id=\"shared\" despite area/primary loading templates, got: %s", fullB.HTML)
	}
	if !strings.Contains(string(partB.HTML), `<div id="shared">B</div>`) {
		t.Errorf("partial /b screen should keep id=\"shared\", got: %s", partB.HTML)
	}
	const wantAreaLoading = `<div id="_q-l_3ashell_7ecrumbs--shared">LOAD</div>`
	const wantPrimaryLoading = `<div id="_q-l_3ashell--shared">LOAD</div>`
	if !strings.Contains(string(fullB.HTML), wantAreaLoading) {
		t.Errorf("full /b missing isolated area loading ID %s: %s", wantAreaLoading, fullB.HTML)
	}
	if !strings.Contains(string(fullB.HTML), wantPrimaryLoading) {
		t.Errorf("full /b missing isolated primary loading ID %s: %s", wantPrimaryLoading, fullB.HTML)
	}

	// Buffered NewLayout must emit the exact same _q- loading template IDs.
	b := NewApp("NodeApp")
	b.SetDefaultLayout(NewLayout("shell", LayoutSpec{
		Primary: PrimaryConfig{Loading: &Loading{Show: loadingComp}},
		Areas: []AreaSpec{{
			Name:    "crumbs",
			Loading: &Loading{Show: loadingComp},
		}},
	}, func(_ context.Context, l *LayoutTree) render.HTML {
		return render.Join(
			l.RouteArea("crumbs", func(_ context.Context, _ Match) render.HTML { return render.Text("normal") }),
			l.Primary(),
		)
	}))
	b.RegisterScreen(NewScreen("/b", testSharedIDNodeScreen{label: "B"}), nil)
	bufB, err := b.RenderPageResult(render.WithIDScope(context.Background()), "/b")
	if err != nil {
		t.Fatalf("buffered NewLayout RenderPageResult(/b): %v", err)
	}
	if !strings.Contains(string(bufB.HTML), wantAreaLoading) || !strings.Contains(string(bufB.HTML), wantPrimaryLoading) {
		t.Errorf("buffered NewLayout missing matching _q- loading IDs: %s", bufB.HTML)
	}
}

func TestNodeLayoutScreenGroupPreservesWrapper(t *testing.T) {
	a := NewApp("NodeApp")
	shopLayout := NewNodeLayout("shop", LayoutSpec{}, func(_ context.Context, l *LayoutTree) render.Node {
		return l.PrimaryNode()
	})
	g := NewScreenGroup("/shop", shopLayout)
	g.Screen(NewScreen("cart", testNodeScreen{}), nil)
	a.Router.ScreenGroup(g)

	res, err := a.RenderPageResult(render.WithIDScope(context.Background()), "/shop/cart")
	if err != nil {
		t.Fatalf("RenderPageResult(/shop/cart): %v", err)
	}
	got := string(res.HTML)
	if !strings.Contains(got, `<div class="cui-screen-group" data-cui-screen-group="/shop/"><div class="layout-shop"`) {
		t.Errorf("single-layer ScreenGroup NewNodeLayout missing .cui-screen-group wrapper: %s", got)
	}
	if !strings.HasSuffix(got, `</div></div></body></html>`) {
		t.Errorf("single-layer ScreenGroup NewNodeLayout missing closing group wrapper div: %s", got)
	}

	b := NewApp("NodeApp")
	gHTML := NewScreenGroup("/shop", NewLayout("shop", LayoutSpec{}, func(_ context.Context, l *LayoutTree) render.HTML {
		return l.Primary()
	}))
	gHTML.Screen(NewScreen("cart", testNodeScreen{}), nil)
	b.Router.ScreenGroup(gHTML)
	want, err := b.RenderPageResult(render.WithIDScope(context.Background()), "/shop/cart")
	if err != nil {
		t.Fatalf("NewLayout RenderPageResult(/shop/cart): %v", err)
	}
	if got != string(want.HTML) {
		t.Errorf("ScreenGroup NewNodeLayout mismatch vs NewLayout:\ngot:  %s\nwant: %s", got, want.HTML)
	}
}

func TestNodeLayoutDirectRenderToCollectsRouteAreas(t *testing.T) {
	a := NewApp("NodeApp")
	a.SetDefaultLayout(NewNodeLayout("shell", LayoutSpec{
		Areas: []AreaSpec{{Name: "crumbs"}},
	}, func(_ context.Context, l *LayoutTree) render.Node {
		return render.Func(func(w *render.Buf) {
			l.PrimaryNode().RenderTo(w)
			l.RouteAreaNode("crumbs", func(_ context.Context, m Match) render.Node {
				return render.TextNode("trail:" + m.Path())
			}).RenderTo(w)
		})
	}))
	a.RegisterScreen(NewScreen("/a", testNodeScreen{}), nil)
	a.RegisterScreen(NewScreen("/b", testNodeScreen{}), nil)

	fullA, err := a.RenderPageResult(render.WithIDScope(context.Background()), "/a")
	if err != nil {
		t.Fatalf("RenderPageResult(/a): %v", err)
	}
	if !strings.Contains(string(fullA.HTML), `trail:/a`) {
		t.Errorf("full /a missing direct-streamed area: %s", fullA.HTML)
	}
	partB, err := a.RenderPartialFromResult(render.WithIDScope(context.Background()), "/b", "/a")
	if err != nil {
		t.Fatalf("RenderPartialFromResult(/b <- /a): %v", err)
	}
	found := false
	for _, f := range partB.Fills {
		if f.Addr == "l:shell~crumbs" && string(f.HTML) == "trail:/b" {
			found = true
		}
	}
	if !found {
		t.Errorf("partial /b missing collected fill l:shell~crumbs=trail:/b, got fills: %+v", partB.Fills)
	}
}

type testPanicErrorBoundaryAlt struct {
	component.ContextOnly
}

func (testPanicErrorBoundaryAlt) RenderNode(context.Context) render.Node {
	panic("alt-render-boom")
}

func (testPanicErrorBoundaryAlt) RenderError(error) render.HTML {
	panic("alt-boundary-boom")
}

func TestNodeLayoutGuardedAreaAltFactoryAndBoundaryPanicsClearFill(t *testing.T) {
	cases := []struct {
		name    string
		factory func() component.Component
	}{
		{"factory panics", func() component.Component { panic("alt-factory-secret") }},
		{"error boundary panics", func() component.Component { return testPanicErrorBoundaryAlt{} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertGuardedAreaAltPanicClearsFill(t, tc.factory)
		})
	}
}

func assertGuardedAreaAltPanicClearsFill(t *testing.T, factory func() component.Component) {
	t.Helper()
	a := NewApp("NodeApp")
	a.SetDefaultLayout(NewNodeLayout("shell", LayoutSpec{
		Areas: []AreaSpec{{
			Name: "crumbs",
			Policy: PolicyFunc(func(ctx context.Context) Decision {
				if m, ok := MatchFromContext(ctx); ok && m.Path() == "/b" {
					return Decision{Kind: DecisionRenderAlt, AltFactory: factory}
				}
				return Decision{Kind: DecisionAllow}
			}),
		}},
	}, func(_ context.Context, l *LayoutTree) render.Node {
		return render.Group(
			l.RouteAreaNode("crumbs", func(_ context.Context, m Match) render.Node {
				return render.TextNode("allowed:" + m.Path())
			}),
			l.PrimaryNode(),
		)
	}))
	a.RegisterScreen(NewScreen("/a", testNodeScreen{}), nil)
	a.RegisterScreen(NewScreen("/b", testNodeScreen{}), nil)

	fullB, err := a.RenderPageResult(render.WithIDScope(context.Background()), "/b")
	if err != nil {
		t.Fatalf("full /b: %v", err)
	}
	for _, bad := range []string{"alt-factory-secret", "alt-render-boom", "alt-boundary-boom"} {
		if strings.Contains(string(fullB.HTML), bad) {
			t.Errorf("full /b leaked %q: %s", bad, fullB.HTML)
		}
	}
	if !strings.Contains(string(fullB.HTML), `<div data-cui-area="l:shell~crumbs"></div>`) {
		t.Errorf("full /b should render empty area div, got: %s", fullB.HTML)
	}

	partB, err := a.RenderPartialFromResult(render.WithIDScope(context.Background()), "/b", "/a")
	if err != nil {
		t.Fatalf("partial /b <- /a: %v", err)
	}
	assertEmptyAreaFill(t, partB.Fills, "l:shell~crumbs")
}

func assertEmptyAreaFill(t *testing.T, fills []Fill, addr string) {
	t.Helper()
	for _, f := range fills {
		if f.Addr != addr {
			continue
		}
		if f.HTML != "" {
			t.Errorf("partial fill %s HTML = %q, want empty to clear previous content", addr, f.HTML)
		}
		return
	}
	t.Errorf("partial omitted %s fill, leaving stale content visible: %+v", addr, fills)
}

func TestNodeLayoutMixedRouteAreaHTMLFullAndPartialIDParity(t *testing.T) {
	a := NewApp("NodeApp")
	a.SetDefaultLayout(NewNodeLayout("shell", LayoutSpec{
		Areas: []AreaSpec{{Name: "crumbs"}},
	}, func(_ context.Context, l *LayoutTree) render.Node {
		return render.Group(
			l.RouteArea("crumbs", func(ctx context.Context, m Match) render.HTML {
				id := render.UniqueID(ctx, "shared")
				return render.Render(render.El("div", map[string]string{"id": id}, render.TextNode(m.Path()+":"+id)))
			}),
			l.PrimaryNode(),
		)
	}))
	a.RegisterScreen(NewScreen("/a", testSharedIDNodeScreen{label: "screen-a"}), nil)
	a.RegisterScreen(NewScreen("/b", testSharedIDNodeScreen{label: "screen-b"}), nil)

	fullB, err := a.RenderPageResult(render.WithIDScope(context.Background()), "/b")
	if err != nil {
		t.Fatalf("full /b: %v", err)
	}
	partB, err := a.RenderPartialFromResult(render.WithIDScope(context.Background()), "/b", "/a")
	if err != nil {
		t.Fatalf("partial /b <- /a: %v", err)
	}

	wantScreen := `<div id="shared">screen-b</div>`
	if !strings.Contains(string(fullB.HTML), wantScreen) {
		t.Errorf("full /b missing screen %q: %s", wantScreen, fullB.HTML)
	}
	if !strings.Contains(string(partB.HTML), wantScreen) {
		t.Errorf("partial /b missing screen %q: %s", wantScreen, partB.HTML)
	}
	if strings.Contains(string(fullB.HTML), `id="shared-2"`) || strings.Contains(string(partB.HTML), `id="shared-2"`) {
		t.Errorf("unexpected shared-2 collision across full/partial:\nfull=%s\npart=%s", fullB.HTML, partB.HTML)
	}

	var areaFill render.HTML
	for _, f := range partB.Fills {
		if f.Addr == "l:shell~crumbs" {
			areaFill = f.HTML
		}
	}
	if areaFill == "" {
		t.Fatalf("partial /b missing l:shell~crumbs fill: %+v", partB.Fills)
	}
	wantArea := `<div data-cui-area="l:shell~crumbs">` + string(areaFill) + `</div>`
	if !strings.Contains(string(fullB.HTML), wantArea) {
		t.Errorf("full /b area markup differs from partial fill:\nwant substring: %s\nfull: %s", wantArea, fullB.HTML)
	}
}

type testMainAndSharedIDNodeScreen struct {
	component.ContextOnly
}

func (testMainAndSharedIDNodeScreen) RenderNode(ctx context.Context) render.Node {
	shared := render.UniqueID(ctx, "shared")
	mainID := render.UniqueID(ctx, "main-content")
	announceID := render.UniqueID(ctx, "cui-route-announce")
	return render.Group(
		render.El("div", map[string]string{"id": shared}, render.TextNode(shared)),
		render.El("div", map[string]string{"id": mainID}, render.TextNode(mainID)),
		render.El("div", map[string]string{"id": announceID}, render.TextNode(announceID)),
	)
}

func TestNodeLayoutPartialNavigationReservesRetainedChromeAndMainIDs(t *testing.T) {
	a := NewApp("NodeApp")
	a.SetDefaultLayout(NewNodeLayout("shell", LayoutSpec{}, func(_ context.Context, l *LayoutTree) render.Node {
		return render.Group(
			render.El("header", map[string]string{"id": "shared"}, render.TextNode("chrome")),
			l.PrimaryNode(),
		)
	}))
	a.RegisterScreen(NewScreen("/a", testNodeScreen{}), nil)
	a.RegisterScreen(NewScreen("/b", testMainAndSharedIDNodeScreen{}), nil)

	fullB, err := a.RenderPageResult(render.WithIDScope(context.Background()), "/b")
	if err != nil {
		t.Fatalf("full /b: %v", err)
	}
	partB, err := a.RenderPartialFromResult(render.WithIDScope(context.Background()), "/b", "/a")
	if err != nil {
		t.Fatalf("partial /b <- /a: %v", err)
	}

	for name, out := range map[string]string{
		"full":    string(fullB.HTML),
		"partial": string(partB.HTML),
	} {
		if !strings.Contains(out, `<div id="shared-2">shared-2</div>`) {
			t.Errorf("%s /b should suffix shared to shared-2 (retained chrome holds id=\"shared\"): %s", name, out)
		}
		if !strings.Contains(out, `<div id="main-content-2">main-content-2</div>`) {
			t.Errorf("%s /b should suffix main-content to main-content-2 (retained <main id=\"main-content\">): %s", name, out)
		}
		if !strings.Contains(out, `<div id="cui-route-announce-2">cui-route-announce-2</div>`) {
			t.Errorf("%s /b should suffix cui-route-announce to cui-route-announce-2 (retained shell announcer): %s", name, out)
		}
		if strings.Contains(out, `<div id="shared">`) || strings.Contains(out, `<div id="main-content">`) || strings.Contains(out, `<div id="cui-route-announce">`) {
			t.Errorf("%s /b duplicated retained chrome/shell ID: %s", name, out)
		}
	}
}

func TestNodeLayoutNamespacedDerivedIDsAvoidExplicitCollisions(t *testing.T) {
	a := NewApp("NodeApp")
	a.SetDefaultLayout(NewNodeLayout("shell", LayoutSpec{
		Areas: []AreaSpec{{Name: "crumbs"}},
	}, func(ctx context.Context, l *LayoutTree) render.Node {
		headerID := render.UniqueID(ctx, "shared")
		return render.Group(
			render.El("header", map[string]string{"id": headerID}, render.TextNode("derived-chrome")),
			render.El("span", map[string]string{"id": "_k-l_3ashell--shared"}, render.TextNode("explicit-chrome")),
			l.RouteAreaNode("crumbs", func(ctx context.Context, m Match) render.Node {
				areaID := render.UniqueID(ctx, "shared")
				return render.Group(
					render.El("nav", map[string]string{"id": areaID}, render.TextNode(m.Path())),
					render.El("span", map[string]string{"id": "_r-l_3ashell_7ecrumbs--shared"}, render.TextNode("explicit-area")),
				)
			}),
			l.PrimaryNode(),
		)
	}))
	a.RegisterScreen(NewScreen("/a", testNodeScreen{}), nil)
	a.RegisterScreen(NewScreen("/b", testNodeScreen{}), nil)

	fullB, err := a.RenderPageResult(render.WithIDScope(context.Background()), "/b")
	if err != nil {
		t.Fatalf("full /b: %v", err)
	}
	if !strings.Contains(string(fullB.HTML), `<header id="_k-l_3ashell--shared-2">derived-chrome</header>`) {
		t.Errorf("full /b chrome derived ID collided with explicit sibling: %s", fullB.HTML)
	}
	if !strings.Contains(string(fullB.HTML), `<span id="_k-l_3ashell--shared">explicit-chrome</span>`) {
		t.Errorf("full /b explicit chrome ID was rewritten: %s", fullB.HTML)
	}
	if !strings.Contains(string(fullB.HTML), `<nav id="_r-l_3ashell_7ecrumbs--shared-2">/b</nav>`) {
		t.Errorf("full /b area derived ID collided with explicit sibling: %s", fullB.HTML)
	}

	partB, err := a.RenderPartialFromResult(render.WithIDScope(context.Background()), "/b", "/a")
	if err != nil {
		t.Fatalf("partial /b <- /a: %v", err)
	}
	var areaFill string
	for _, f := range partB.Fills {
		if f.Addr == "l:shell~crumbs" {
			areaFill = string(f.HTML)
		}
	}
	if !strings.Contains(areaFill, `<nav id="_r-l_3ashell_7ecrumbs--shared-2">/b</nav>`) ||
		!strings.Contains(areaFill, `<span id="_r-l_3ashell_7ecrumbs--shared">explicit-area</span>`) {
		t.Errorf("partial /b area fill did not suffix derived ID around explicit ID: %s", areaFill)
	}
}

type testExplicitIDNodeScreen struct {
	component.ContextOnly
	id        string
	bindSlice *store.Slice[string]
}

func (s testExplicitIDNodeScreen) RenderNode(ctx context.Context) render.Node {
	if s.bindSlice != nil {
		return render.Group(
			render.El("div", map[string]string{"id": s.id}, render.TextNode("explicit-screen")),
			s.bindSlice.BindHTML(ctx, "span", nil),
		)
	}
	return render.El("div", map[string]string{"id": s.id}, render.TextNode("explicit-screen"))
}

var retainedAnchorSlice = store.New("retained").String("anchor", "")

type sharedResolverPanelScreen struct {
	component.ContextOnly
	key      *Key[string]
	allocate bool
}

func (s sharedResolverPanelScreen) RenderNode(ctx context.Context) render.Node {
	var extra render.Node
	if s.allocate {
		extra = render.El("span", map[string]string{"id": render.UniqueID(ctx, "panel")}, render.TextNode("other"))
	}
	id, err := s.key.Get(ctx)
	if err != nil {
		panic(err)
	}
	return render.Group(extra, render.El("div", map[string]string{"id": id}, render.TextNode("screen")))
}

type deferredAsideFill struct {
	component.ContextOnly
}

func (deferredAsideFill) RenderCtx(ctx context.Context) render.HTML {
	return render.Raw(`<section id="` + render.UniqueID(ctx, "features") + `">aside</section>`)
}

type resolverFillComp struct {
	component.ContextOnly
	key *Key[string]
}

func (c resolverFillComp) RenderCtx(ctx context.Context) render.HTML {
	id, err := c.key.Get(ctx)
	if err != nil {
		panic(err)
	}
	return render.Raw(`<section id="` + id + `">fill</section>`)
}

type panicSeedLoadingComp struct {
	component.ContextOnly
}

func (panicSeedLoadingComp) RenderCtx(ctx context.Context) render.HTML {
	retainedAnchorSlice.Seed(ctx, render.UniqueID(ctx, "busy"))
	panic("loading failed")
}

func expectedResolverID(k *Key[string], id string) string {
	return render.UniqueID(render.WithIDNamespaceKind(render.WithIDScope(context.Background()), 'v', resolverNamespace(k.id)), id)
}

func TestNodeLayoutNamespacedIsolationAndSharedResolverParity(t *testing.T) {
	t.Run("shared-resolver-matches-across-chrome-area-and-screen", testPartialNavSharedResolverNoPlaceholderLeak)
	t.Run("shared-resolver-stable-with-sibling-same-name-key", testSharedResolverStableWithSiblingSameNameKey)
	t.Run("buffered-outlet-does-not-shift-chrome-id", testBufferedOutletDoesNotShiftChromeID)
	t.Run("nested-route-area-id-from-chrome-explicit-wins", testNestedRouteAreaIDFromChromeExplicitWins)
	t.Run("panicking-retained-layout-settles-fills-and-seeds", testPanickingRetainedLayoutSettlesFillsAndSeeds)
	t.Run("unscoped-render-no-placeholder-leak", testUnscopedPublicRenderNoPlaceholderLeak)
	t.Run("nested-generated-ids-in-chrome-and-seed", testNestedGeneratedIDsInChromeAndSeed)
	t.Run("lazy-route-area-sibling-order", testLazyRouteAreaSiblingOrderParity)
	t.Run("loading-template-explicit-id-wins", testLoadingTemplateExplicitIDWins)
	t.Run("loading-template-panic-settles-seed", testLoadingTemplatePanicSettlesSeed)
	t.Run("deferred-outlet-namespace-per-island", testDeferredOutletNamespacePerIslandParity)
	t.Run("deferred-outlet-resolver-parity", testDeferredOutletResolverParity)
	t.Run("concurrent-outlet-resolvers-deterministic", testConcurrentOutletResolversDeterministic)
	t.Run("chrome-derived-from-resolver-explicit-wins", testChromeDerivedFromResolverExplicitWins)
	t.Run("chrome-id-referenced-by-route-area", testNodeLayoutChromeIDReferencedByRouteArea)
	t.Run("resolver-order-matches-full-ssr", testPartialNavResolverOrderMatchesFullSSR)
	t.Run("chrome-seed-settles-cleanly", testNodeLayoutChromeSeedSettlesCleanly)
}

func testPartialNavSharedResolverNoPlaceholderLeak(t *testing.T) {
	panelKey := NewKey[string]("shared-panel")
	panelRes := panelKey.From(func(ctx context.Context) (string, error) {
		return render.UniqueID(ctx, "panel"), nil
	})
	a := NewApp("SharedResolverApp")
	a.SetDefaultLayout(NewNodeLayout("site", LayoutSpec{
		Areas: []AreaSpec{{Name: "toolbar"}},
	}, func(ctx context.Context, l *LayoutTree) render.Node {
		hdrID, err := panelKey.Get(ctx)
		if err != nil {
			t.Errorf("chrome panelKey.Get: %v", err)
		}
		return render.Group(
			render.El("header", nil, render.El("button", map[string]string{"aria-controls": hdrID}, render.TextNode("hdr"))),
			l.RouteAreaNode("toolbar", func(ctx context.Context, _ Match) render.Node {
				id, err := panelKey.Get(ctx)
				if err != nil {
					t.Errorf("toolbar panelKey.Get: %v", err)
				}
				return render.El("button", map[string]string{"aria-controls": id}, render.TextNode("toggle"))
			}),
			l.PrimaryNode(),
		)
	}))
	a.Router.Screen(NewScreen("/a", sharedResolverPanelScreen{key: panelKey}).Resolve(panelRes), nil)
	a.Router.Screen(NewScreen("/b", sharedResolverPanelScreen{key: panelKey, allocate: true}).Resolve(panelRes), nil)

	fullA, err := a.RenderPageResult(render.WithIDScope(context.Background()), "/a")
	if err != nil {
		t.Fatalf("full /a: %v", err)
	}
	fullB, err := a.RenderPageResult(render.WithIDScope(context.Background()), "/b")
	if err != nil {
		t.Fatalf("full /b: %v", err)
	}
	partB, err := a.RenderPartialFromResult(render.WithIDScope(context.Background()), "/b", "/a")
	if err != nil {
		t.Fatalf("partial /b <- /a: %v", err)
	}
	if partB.SwapLayer != "l:site" || len(partB.Fills) != 1 {
		t.Fatalf("SwapLayer=%q fills=%d, want l:site and 1", partB.SwapLayer, len(partB.Fills))
	}
	wantID := expectedResolverID(panelKey, "panel")
	wantHdr := `<header><button aria-controls="` + wantID + `">hdr</button></header>`
	wantOther := `<span id="panel">other</span>`
	wantScreen := `<div id="` + wantID + `">screen</div>`
	wantButton := `<button aria-controls="` + wantID + `">toggle</button>`
	assertSettledMarkupContains(t, "full /a", string(fullA.HTML), wantHdr, wantScreen, wantButton)
	assertSettledMarkupContains(t, "full /b", string(fullB.HTML), wantHdr, wantOther, wantScreen, wantButton)
	assertSettledMarkupContains(t, "partial /b screen", string(partB.HTML), wantOther, wantScreen)
	if string(partB.Fills[0].HTML) != wantButton {
		t.Errorf("partial /b toolbar fill = %q, want %q", partB.Fills[0].HTML, wantButton)
	}
}

func testSharedResolverStableWithSiblingSameNameKey(t *testing.T) {
	sharedKey := NewKey[string]("panel")
	extraKey := NewKey[string]("panel")
	sharedRes := sharedKey.From(func(ctx context.Context) (string, error) {
		return render.UniqueID(ctx, "panel"), nil
	})
	extraRes := extraKey.From(func(ctx context.Context) (string, error) {
		return render.UniqueID(ctx, "panel"), nil
	})
	a := NewApp("SiblingKeyApp")
	a.SetDefaultLayout(NewNodeLayout("site", LayoutSpec{}, func(ctx context.Context, l *LayoutTree) render.Node {
		hdrID, err := sharedKey.Get(ctx)
		if err != nil {
			t.Errorf("chrome sharedKey.Get: %v", err)
		}
		return render.Group(
			render.El("header", nil, render.El("button", map[string]string{"aria-controls": hdrID}, render.TextNode("hdr"))),
			l.PrimaryNode(),
		)
	}))
	a.Router.Screen(NewScreen("/a", sharedResolverPanelScreen{key: sharedKey}).Resolve(sharedRes), nil)
	a.Router.Screen(NewScreen("/b", sharedResolverPanelScreen{key: sharedKey}).Resolve(extraRes).Resolve(sharedRes), nil)

	wantID := expectedResolverID(sharedKey, "panel")
	fullA, err := a.RenderPageResult(render.WithIDScope(context.Background()), "/a")
	if err != nil {
		t.Fatalf("full /a: %v", err)
	}
	partB, err := a.RenderPartialFromResult(render.WithIDScope(context.Background()), "/b", "/a")
	if err != nil {
		t.Fatalf("partial /b <- /a: %v", err)
	}
	assertSettledMarkupContains(t, "full /a", string(fullA.HTML),
		`<button aria-controls="`+wantID+`">hdr</button>`,
		`<div id="`+wantID+`">screen</div>`,
	)
	assertSettledMarkupContains(t, "partial /b", string(partB.HTML), `<div id="`+wantID+`">screen</div>`)
}

func testBufferedOutletDoesNotShiftChromeID(t *testing.T) {
	aside := NewOutlet("aside")
	a := NewApp("BufferedOutletChromeApp")
	a.SetDefaultLayout(NewNodeLayout("shell", LayoutSpec{
		Outlets: []*Outlet{aside},
		Areas:   []AreaSpec{{Name: "bar"}},
	}, func(ctx context.Context, l *LayoutTree) render.Node {
		hdrID := render.UniqueID(ctx, "nav")
		return render.Group(
			render.El("header", map[string]string{"id": hdrID}, render.TextNode("hdr")),
			l.Place(aside),
			l.RouteAreaNode("bar", func(_ context.Context, _ Match) render.Node {
				return render.El("button", map[string]string{"aria-controls": hdrID}, render.TextNode("jump"))
			}),
			l.PrimaryNode(),
		)
	}))
	a.RegisterScreen(NewScreen("/a", testNodeScreen{}).Fill(aside, testExplicitIDNodeScreen{id: "_k-l_3ashell--nav"}), nil)
	a.RegisterScreen(NewScreen("/b", testNodeScreen{}).Fill(aside, testExplicitIDNodeScreen{id: "plain-aside"}), nil)

	fullA, err := a.RenderPageResult(render.WithIDScope(context.Background()), "/a")
	if err != nil {
		t.Fatalf("full /a: %v", err)
	}
	partB, err := a.RenderPartialFromResult(render.WithIDScope(context.Background()), "/b", "/a")
	if err != nil {
		t.Fatalf("partial /b <- /a: %v", err)
	}
	assertSettledMarkupContains(t, "full /a", string(fullA.HTML),
		`<header id="_k-l_3ashell--nav">hdr</header>`,
		`<button aria-controls="_k-l_3ashell--nav">jump</button>`,
	)
	var barFill string
	for _, f := range partB.Fills {
		if f.Addr == "l:shell~bar" {
			barFill = string(f.HTML)
		}
	}
	if barFill != `<button aria-controls="_k-l_3ashell--nav">jump</button>` {
		t.Errorf("partial /b bar fill = %q, want aria-controls=\"_k-l_3ashell--nav\"", barFill)
	}
}

func testNestedRouteAreaIDFromChromeExplicitWins(t *testing.T) {
	a := NewApp("ChromeToAreaExplicitApp")
	a.SetDefaultLayout(NewNodeLayout("site", LayoutSpec{
		Areas: []AreaSpec{{Name: "bar"}},
	}, func(ctx context.Context, l *LayoutTree) render.Node {
		hdrID := render.UniqueID(ctx, "nav")
		return render.Group(
			render.El("header", map[string]string{"id": hdrID}, render.TextNode("hdr")),
			l.RouteAreaNode("bar", func(areaCtx context.Context, _ Match) render.Node {
				helpID := render.UniqueID(areaCtx, hdrID+"-help")
				return render.Group(
					render.El("div", map[string]string{"id": helpID}, render.TextNode("derived")),
					render.El("span", map[string]string{"id": "_r-l_3asite_7ebar--_k-l_3asite--nav-help"}, render.TextNode("explicit")),
				)
			}),
			l.PrimaryNode(),
		)
	}))
	a.RegisterScreen(NewScreen("/a", testNodeScreen{}), nil)
	a.RegisterScreen(NewScreen("/b", testNodeScreen{}), nil)

	wantDerived := `<div id="_r-l_3asite_7ebar--_k-l_3asite--nav-help-2">derived</div>`
	wantExplicit := `<span id="_r-l_3asite_7ebar--_k-l_3asite--nav-help">explicit</span>`
	fullB, err := a.RenderPageResult(render.WithIDScope(context.Background()), "/b")
	if err != nil {
		t.Fatalf("full /b: %v", err)
	}
	assertSettledMarkupContains(t, "full /b", string(fullB.HTML), wantDerived, wantExplicit)

	partB, err := a.RenderPartialFromResult(render.WithIDScope(context.Background()), "/b", "/a")
	if err != nil {
		t.Fatalf("partial /b <- /a: %v", err)
	}
	if len(partB.Fills) != 1 {
		t.Fatalf("partial /b fills = %d, want 1", len(partB.Fills))
	}
	assertSettledMarkupContains(t, "partial /b fill", string(partB.Fills[0].HTML), wantDerived, wantExplicit)
}

func testPanickingRetainedLayoutSettlesFillsAndSeeds(t *testing.T) {
	a := NewApp("PanicRetainedLayoutApp")
	a.SetDefaultLayout(NewNodeLayout("site", LayoutSpec{
		Areas: []AreaSpec{{Name: "bar"}},
	}, func(ctx context.Context, l *LayoutTree) render.Node {
		hdrID := render.UniqueID(ctx, "nav")
		retainedAnchorSlice.Seed(ctx, hdrID)
		return render.Group(
			l.RouteAreaNode("bar", func(_ context.Context, _ Match) render.Node {
				return render.El("button", map[string]string{"aria-controls": hdrID}, render.TextNode("jump"))
			}),
			render.Func(func(*render.Buf) {
				panic("late chrome panic")
			}),
			l.PrimaryNode(),
		)
	}))
	a.RegisterScreen(NewScreen("/a", testExplicitIDNodeScreen{id: "a", bindSlice: retainedAnchorSlice}), nil)
	a.RegisterScreen(NewScreen("/b", testExplicitIDNodeScreen{id: "b", bindSlice: retainedAnchorSlice}), nil)

	ctx := store.WithValues(render.WithIDScope(context.Background()))
	partB, err := a.RenderPartialFromResult(ctx, "/b", "/a")
	if err != nil {
		t.Fatalf("partial /b <- /a: %v", err)
	}
	if len(partB.Fills) != 1 || partB.Fills[0].Addr != "l:site~bar" ||
		string(partB.Fills[0].HTML) != `<button aria-controls="_k-l_3asite--nav">jump</button>` {
		t.Errorf("panicking retained layout fills = %+v, want one settled l:site~bar button", partB.Fills)
	}
	seedVal, _ := store.SeedFor(ctx, string(partB.HTML))["retained.anchor"].(string)
	if seedVal != "_k-l_3asite--nav" || strings.Contains(seedVal, "gofastr-idref-") {
		t.Errorf("panicking retained layout left unresolved signal seed: %q", seedVal)
	}

	// Streaming full-page late panic after multiple exclusions must remain contained.
	if _, err := a.RenderPageResult(render.WithIDScope(context.Background()), "/b"); !errors.Is(err, ErrScreenPanicked) {
		t.Errorf("late streaming layout panic err = %v, want ErrScreenPanicked", err)
	}
}

func assertSettledMarkupContains(t *testing.T, label, htmlStr string, want ...string) {
	t.Helper()
	if strings.Contains(htmlStr, "gofastr-idref-") {
		t.Errorf("%s leaked unresolved placeholder: %s", label, htmlStr)
	}
	for _, sub := range want {
		if !strings.Contains(htmlStr, sub) {
			t.Errorf("%s missing %q: %s", label, sub, htmlStr)
		}
	}
}

func testUnscopedPublicRenderNoPlaceholderLeak(t *testing.T) {
	panelKey := NewKey[string]("unscoped-panel")
	panelRes := panelKey.From(func(ctx context.Context) (string, error) {
		return render.UniqueID(ctx, "panel"), nil
	})
	a := NewApp("UnscopedApp")
	a.SetDefaultLayout(NewNodeLayout("site", LayoutSpec{
		Areas: []AreaSpec{{Name: "bar"}},
	}, func(_ context.Context, l *LayoutTree) render.Node {
		return render.Group(
			l.RouteAreaNode("bar", func(ctx context.Context, _ Match) render.Node {
				id, err := panelKey.Get(ctx)
				if err != nil {
					t.Errorf("panelKey.Get: %v", err)
				}
				return render.El("button", map[string]string{"aria-controls": id}, render.TextNode("btn"))
			}),
			l.PrimaryNode(),
		)
	}))
	a.Router.Screen(NewScreen("/a", sharedResolverPanelScreen{key: panelKey}).Resolve(panelRes), nil)

	res, err := a.RenderPageResult(context.Background(), "/a")
	if err != nil {
		t.Fatalf("unscoped RenderPageResult(/a): %v", err)
	}
	if strings.Contains(string(res.HTML), "gofastr-idref-") ||
		!strings.Contains(string(res.HTML), `<button aria-controls="panel">btn</button>`) ||
		!strings.Contains(string(res.HTML), `<div id="panel">screen</div>`) {
		t.Errorf("unscoped render leaked placeholder or diverged: %s", res.HTML)
	}
}

func testNestedGeneratedIDsInChromeAndSeed(t *testing.T) {
	a := NewApp("NestedIDApp")
	a.SetDefaultLayout(NewNodeLayout("site", LayoutSpec{}, func(ctx context.Context, l *LayoutTree) render.Node {
		id := render.UniqueID(ctx, "nav")
		child := render.UniqueID(ctx, id+"-help")
		grand := render.UniqueID(ctx, child+"-btn")
		retainedAnchorSlice.Seed(ctx, child)
		return render.Group(
			render.El("header", map[string]string{"id": id},
				render.El("span", map[string]string{"id": child}, render.TextNode("help")),
				render.El("button", map[string]string{"id": grand}, render.TextNode("btn")),
			),
			l.PrimaryNode(),
		)
	}))
	a.RegisterScreen(NewScreen("/a", testExplicitIDNodeScreen{id: "a", bindSlice: retainedAnchorSlice}), nil)

	ctx := store.WithValues(render.WithIDScope(context.Background()))
	res, err := a.RenderPageResult(ctx, "/a")
	if err != nil {
		t.Fatalf("full /a: %v", err)
	}
	if strings.Contains(string(res.HTML), "gofastr-idref-") {
		t.Errorf("nested generated IDs leaked placeholder in HTML: %s", res.HTML)
	}
	seedVal, _ := store.SeedFor(ctx, string(res.HTML))["retained.anchor"].(string)
	if seedVal == "" || strings.Contains(seedVal, "gofastr-idref-") {
		t.Errorf("nested generated ID leaked placeholder in signal seed: %q", seedVal)
	}
}

func testLazyRouteAreaSiblingOrderParity(t *testing.T) {
	a := NewApp("LazyOrderApp")
	a.SetDefaultLayout(NewNodeLayout("site", LayoutSpec{
		Areas: []AreaSpec{{Name: "bar"}},
	}, func(ctx context.Context, l *LayoutTree) render.Node {
		var hdrID string
		return render.Group(
			render.Func(func(w *render.Buf) {
				hdrID = render.UniqueID(ctx, "nav")
				w.WriteString(`<header id="`)
				w.WriteEscaped(hdrID)
				w.WriteString(`">top</header>`)
			}),
			l.RouteAreaNode("bar", func(_ context.Context, _ Match) render.Node {
				return render.El("button", map[string]string{"aria-controls": hdrID}, render.TextNode("jump"))
			}),
			l.PrimaryNode(),
		)
	}))
	a.RegisterScreen(NewScreen("/a", testNodeScreen{}), nil)
	a.RegisterScreen(NewScreen("/b", testNodeScreen{}), nil)

	wantBtn := `<button aria-controls="_k-l_3asite--nav">jump</button>`
	fullB, err := a.RenderPageResult(render.WithIDScope(context.Background()), "/b")
	if err != nil {
		t.Fatalf("full /b: %v", err)
	}
	if !strings.Contains(string(fullB.HTML), wantBtn) {
		t.Errorf("full /b missing %q: %s", wantBtn, fullB.HTML)
	}
	partB, err := a.RenderPartialFromResult(render.WithIDScope(context.Background()), "/b", "/a")
	if err != nil {
		t.Fatalf("partial /b <- /a: %v", err)
	}
	if len(partB.Fills) != 1 || string(partB.Fills[0].HTML) != wantBtn {
		t.Errorf("partial /b bar fill = %+v, want %q", partB.Fills, wantBtn)
	}
}

type explicitCollisionLoadingComp struct {
	component.ContextOnly
}

func (explicitCollisionLoadingComp) RenderCtx(ctx context.Context) render.HTML {
	return render.Raw(`<div id="` + render.UniqueID(ctx, "busy") + `"></div><span id="_q-l_3asite--busy"></span>`)
}

func testLoadingTemplateExplicitIDWins(t *testing.T) {
	a := NewApp("LoadingIDApp")
	a.SetDefaultLayout(NewNodeLayout("site", LayoutSpec{
		Primary: PrimaryConfig{Loading: &Loading{Show: explicitCollisionLoadingComp{}}},
	}, func(_ context.Context, l *LayoutTree) render.Node {
		return l.PrimaryNode()
	}))
	a.RegisterScreen(NewScreen("/a", testNodeScreen{}), nil)

	res, err := a.RenderPageResult(render.WithIDScope(context.Background()), "/a")
	if err != nil {
		t.Fatalf("full /a: %v", err)
	}
	want := `<div id="_q-l_3asite--busy-2"></div><span id="_q-l_3asite--busy"></span>`
	if !strings.Contains(string(res.HTML), want) {
		t.Errorf("loading template failed to reserve explicit ID before settling derived ID: %s", res.HTML)
	}
}

func testLoadingTemplatePanicSettlesSeed(t *testing.T) {
	a := NewApp("LoadingPanicSeedApp")
	a.SetDefaultLayout(NewNodeLayout("site", LayoutSpec{
		Primary: PrimaryConfig{Loading: &Loading{Show: panicSeedLoadingComp{}}},
	}, func(_ context.Context, l *LayoutTree) render.Node {
		return l.PrimaryNode()
	}))
	a.RegisterScreen(NewScreen("/a", testExplicitIDNodeScreen{id: "a", bindSlice: retainedAnchorSlice}), nil)

	ctx := store.WithValues(render.WithIDScope(context.Background()))
	res, err := a.RenderPageResult(ctx, "/a")
	if err != nil {
		t.Fatalf("full /a: %v", err)
	}
	seedVal, _ := store.SeedFor(ctx, string(res.HTML))["retained.anchor"].(string)
	if seedVal != "_q-l_3asite--busy" || strings.Contains(seedVal, "gofastr-idref-") {
		t.Errorf("panicking loading component left unsettled seed: %q", seedVal)
	}
}

func testDeferredOutletResolverParity(t *testing.T) {
	featKey := NewKey[string]("deferred-feat")
	featRes := featKey.From(func(ctx context.Context) (string, error) {
		return render.UniqueID(ctx, "features"), nil
	})
	aside := NewOutlet("aside", OutletOptions{Deferred: true})
	a := NewApp("DeferredResolverApp")
	a.SetDefaultLayout(NewLayout("shell", LayoutSpec{
		Outlets: []*Outlet{aside},
	}, func(_ context.Context, l *LayoutTree) render.HTML {
		return l.Place(aside) + l.Primary()
	}))
	a.Router.Screen(NewScreen("/a", testNodeScreen{}).Resolve(featRes).Fill(aside, resolverFillComp{key: featKey}), nil)

	want := `<section id="` + expectedResolverID(featKey, "features") + `">fill</section>`
	fullA, err := a.RenderPageResult(render.WithIDScope(context.Background()), "/a")
	if err != nil {
		t.Fatalf("full /a: %v", err)
	}
	if !strings.Contains(string(fullA.HTML), want) {
		t.Errorf("full /a missing %q: %s", want, fullA.HTML)
	}
	partA, outcome := a.RenderPartResult(render.WithIDScope(context.Background()), "/a", "l:shell#aside")
	if outcome != PartApplied || string(partA.HTML) != want {
		t.Errorf("standalone deferred resolver part = (%v, %q), want (PartApplied, %q)", outcome, partA.HTML, want)
	}
}

func testConcurrentOutletResolversDeterministic(t *testing.T) {
	for _, firstWaits := range []bool{true, false} {
		gate := make(chan struct{})
		kA := NewKey[string]("out-a")
		kB := NewKey[string]("out-b")
		rA := kA.From(func(ctx context.Context) (string, error) {
			if firstWaits {
				<-gate
			}
			id := render.UniqueID(ctx, "item")
			if !firstWaits {
				close(gate)
			}
			return id, nil
		})
		rB := kB.From(func(ctx context.Context) (string, error) {
			if !firstWaits {
				<-gate
			}
			id := render.UniqueID(ctx, "item")
			if firstWaits {
				close(gate)
			}
			return id, nil
		})
		oA := NewOutlet("a")
		oB := NewOutlet("b")
		a := NewApp("ConcurrentResApp")
		a.SetDefaultLayout(NewLayout("shell", LayoutSpec{
			Outlets: []*Outlet{oA, oB},
		}, func(_ context.Context, l *LayoutTree) render.HTML {
			return l.Place(oA) + l.Place(oB) + l.Primary()
		}))
		a.Router.Screen(NewScreen("/x", testNodeScreen{}).Resolve(rA).Resolve(rB).
			Fill(oA, resolverFillComp{key: kA}).Fill(oB, resolverFillComp{key: kB}), nil)

		res, err := a.RenderPageResult(render.WithIDScope(context.Background()), "/x")
		if err != nil {
			t.Fatalf("firstWaits=%v: %v", firstWaits, err)
		}
		assertSettledMarkupContains(t, "concurrent outlets", string(res.HTML),
			`<section id="`+expectedResolverID(kA, "item")+`">fill</section>`,
			`<section id="`+expectedResolverID(kB, "item")+`">fill</section>`,
		)
	}
}

func testChromeDerivedFromResolverExplicitWins(t *testing.T) {
	panelKey := NewKey[string]("shared-panel")
	panelRes := panelKey.From(func(ctx context.Context) (string, error) {
		return render.UniqueID(ctx, "panel"), nil
	})
	wantBase := expectedResolverID(panelKey, "panel")
	a := NewApp("ChromeResolverExplicitApp")
	a.SetDefaultLayout(NewNodeLayout("site", LayoutSpec{}, func(ctx context.Context, l *LayoutTree) render.Node {
		base, err := panelKey.Get(ctx)
		if err != nil {
			t.Errorf("panelKey.Get: %v", err)
		}
		child := render.UniqueID(ctx, base+"-help")
		return render.Group(
			render.El("div", map[string]string{"id": child}, render.TextNode("derived")),
			render.El("span", map[string]string{"id": "_k-l_3asite--" + wantBase + "-help"}, render.TextNode("explicit")),
			l.PrimaryNode(),
		)
	}))
	a.Router.Screen(NewScreen("/a", testNodeScreen{}).Resolve(panelRes), nil)

	res, err := a.RenderPageResult(render.WithIDScope(context.Background()), "/a")
	if err != nil {
		t.Fatalf("full /a: %v", err)
	}
	assertSettledMarkupContains(t, "chrome explicit wins", string(res.HTML),
		`<div id="_k-l_3asite--`+wantBase+`-help-2">derived</div>`,
		`<span id="_k-l_3asite--`+wantBase+`-help">explicit</span>`,
	)
}

func testDeferredOutletNamespacePerIslandParity(t *testing.T) {
	aside := NewOutlet("aside", OutletOptions{Deferred: true})
	a := NewApp("DeferredParityApp")
	a.SetDefaultLayout(NewLayout("shell", LayoutSpec{
		Outlets: []*Outlet{aside},
	}, func(_ context.Context, l *LayoutTree) render.HTML {
		return l.Place(aside) + l.Primary()
	}))
	a.RegisterScreen(NewScreen("/a", testNodeScreen{}).Fill(aside, deferredAsideFill{}), nil)
	a.RegisterScreen(NewScreen("/b", testExplicitIDNodeScreen{id: "_l-shell-aside--features"}).Fill(aside, deferredAsideFill{}), nil)

	wantFill := `<section id="_l-shell-aside--features">aside</section>`
	fullB, err := a.RenderPageResult(render.WithIDScope(context.Background()), "/b")
	if err != nil {
		t.Fatalf("full /b: %v", err)
	}
	if !strings.Contains(string(fullB.HTML), wantFill) {
		t.Errorf("full /b deferred outlet diverged from namespace-per-island: %s", fullB.HTML)
	}
	partB, err := a.RenderPartialFromResult(render.WithIDScope(context.Background()), "/b", "/a")
	if err != nil {
		t.Fatalf("partial /b <- /a: %v", err)
	}
	if len(partB.Fills) != 1 || string(partB.Fills[0].HTML) != wantFill {
		t.Errorf("partial /b deferred outlet = %+v, want %q", partB.Fills, wantFill)
	}
	standalone, outcome := a.RenderPartResult(render.WithIDScope(context.Background()), "/b", "l:shell#aside")
	if outcome != PartApplied || string(standalone.HTML) != wantFill {
		t.Errorf("standalone deferred part outcome=%v html=%q, want PartApplied %q", outcome, standalone.HTML, wantFill)
	}
}

func testNodeLayoutChromeIDReferencedByRouteArea(t *testing.T) {
	a := NewApp("ChromeRefApp")
	a.SetDefaultLayout(NewNodeLayout("shell", LayoutSpec{
		Areas: []AreaSpec{{Name: "bar"}},
	}, func(ctx context.Context, l *LayoutTree) render.Node {
		hdrID := render.UniqueID(ctx, "nav")
		return render.Group(
			render.El("header", map[string]string{"id": hdrID}, render.TextNode("hdr")),
			l.RouteAreaNode("bar", func(ctx context.Context, _ Match) render.Node {
				return render.Group(
					render.El("nav", map[string]string{"id": render.UniqueID(ctx, "nav")}, render.TextNode("bar")),
					render.El("button", map[string]string{"aria-controls": hdrID}, render.TextNode("jump")),
				)
			}),
			l.PrimaryNode(),
		)
	}))
	a.RegisterScreen(NewScreen("/a", testExplicitIDNodeScreen{id: "nav"}), nil)
	a.RegisterScreen(NewScreen("/b", testExplicitIDNodeScreen{id: "info"}), nil)

	wantHdr := `<header id="_k-l_3ashell--nav">hdr</header>`
	wantBar := `<nav id="_r-l_3ashell_7ebar--nav">bar</nav><button aria-controls="_k-l_3ashell--nav">jump</button>`
	fullA, err := a.RenderPageResult(render.WithIDScope(context.Background()), "/a")
	if err != nil {
		t.Fatalf("full /a: %v", err)
	}
	if !strings.Contains(string(fullA.HTML), wantHdr) || !strings.Contains(string(fullA.HTML), wantBar) {
		t.Errorf("full /a chrome/area mismatch: %s", fullA.HTML)
	}
	partB, err := a.RenderPartialFromResult(render.WithIDScope(context.Background()), "/b", "/a")
	if err != nil {
		t.Fatalf("partial /b <- /a: %v", err)
	}
	if partB.SwapLayer != "l:shell" || len(partB.Fills) != 1 {
		t.Fatalf("SwapLayer=%q fills=%d, want l:shell and 1", partB.SwapLayer, len(partB.Fills))
	}
	if string(partB.Fills[0].HTML) != wantBar {
		t.Errorf("partial /b bar fill = %q, want %q", partB.Fills[0].HTML, wantBar)
	}
}

func testPartialNavResolverOrderMatchesFullSSR(t *testing.T) {
	type reqMarkerKey struct{}
	var resCalls int
	var sawMarker string
	areaIDKey := NewKey[string]("area-id")
	areaIDRes := areaIDKey.From(func(ctx context.Context) (string, error) {
		resCalls++
		sawMarker, _ = ctx.Value(reqMarkerKey{}).(string)
		return render.UniqueID(ctx, "btn"), nil
	})
	rb := NewApp("ResolverOrderApp")
	rb.SetDefaultLayout(NewNodeLayout("site", LayoutSpec{
		Areas: []AreaSpec{{Name: "nav"}},
	}, func(_ context.Context, l *LayoutTree) render.Node {
		return render.Group(
			l.RouteAreaNode("nav", func(ctx context.Context, _ Match) render.Node {
				first := render.UniqueID(ctx, "btn")
				cctx := context.WithValue(ctx, reqMarkerKey{}, "from-area")
				second, err := areaIDKey.Get(cctx)
				if err != nil {
					t.Errorf("areaIDKey.Get: %v", err)
				}
				return render.El("nav", nil,
					render.El("a", map[string]string{"id": first}, render.TextNode("first")),
					render.El("button", map[string]string{"id": second}, render.TextNode("second")),
				)
			}),
			l.PrimaryNode(),
		)
	}))
	rb.Router.Screen(NewScreen("/a", testNodeScreen{}).Resolve(areaIDRes), nil)
	rb.Router.Screen(NewScreen("/b", testNodeScreen{}).Resolve(areaIDRes), nil)

	fullRes, err := rb.RenderPageResult(render.WithIDScope(context.Background()), "/b")
	if err != nil {
		t.Fatalf("full /b: %v", err)
	}
	resCalls = 0
	sawMarker = ""
	partRes, err := rb.RenderPartialFromResult(render.WithIDScope(context.Background()), "/b", "/a")
	if err != nil {
		t.Fatalf("partial /b <- /a: %v", err)
	}
	if partRes.SwapLayer != "l:site" || len(partRes.Fills) != 1 {
		t.Fatalf("SwapLayer=%q fills=%d, want l:site and 1", partRes.SwapLayer, len(partRes.Fills))
	}
	if resCalls != 1 || sawMarker != "from-area" {
		t.Errorf("resolver calls=%d marker=%q, want 1 and from-area", resCalls, sawMarker)
	}
	wantNav := `<nav><a id="_r-l_3asite_7enav--btn">first</a><button id="` + expectedResolverID(areaIDKey, "btn") + `">second</button></nav>`
	if !strings.Contains(string(fullRes.HTML), wantNav) {
		t.Fatalf("full SSR missing expected nav order: %s", fullRes.HTML)
	}
	if string(partRes.Fills[0].HTML) != wantNav {
		t.Errorf("partial fill diverged from full SSR order:\ngot:  %s\nwant: %s", partRes.Fills[0].HTML, wantNav)
	}
}

func testNodeLayoutChromeSeedSettlesCleanly(t *testing.T) {
	sApp := NewApp("SeedApp")
	sApp.SetDefaultLayout(NewNodeLayout("shell", LayoutSpec{}, func(ctx context.Context, l *LayoutTree) render.Node {
		id := render.UniqueID(ctx, "shared")
		retainedAnchorSlice.Seed(ctx, id)
		return render.Group(
			render.El("header", map[string]string{"id": id}, render.TextNode("nav")),
			l.PrimaryNode(),
		)
	}))
	sApp.RegisterScreen(NewScreen("/a", testExplicitIDNodeScreen{id: "a", bindSlice: retainedAnchorSlice}), nil)
	sApp.RegisterScreen(NewScreen("/b", testExplicitIDNodeScreen{id: "b", bindSlice: retainedAnchorSlice}), nil)

	seedCtx := store.WithValues(render.WithIDScope(context.Background()))
	partSeed, err := sApp.RenderPartialFromResult(seedCtx, "/b", "/a")
	if err != nil {
		t.Fatalf("partial seed /b <- /a: %v", err)
	}
	seedVal, _ := store.SeedFor(seedCtx, string(partSeed.HTML))["retained.anchor"].(string)
	if seedVal != "_k-l_3ashell--shared" || strings.Contains(seedVal, "gofastr-idref-") {
		t.Errorf("retained.anchor seed = %q, want settled _k-l_3ashell--shared", seedVal)
	}
}
