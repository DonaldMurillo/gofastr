package app_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// --- Shared fill, policy & guard test helpers ---

const hostileErrorText = "boom <img src=x onerror=alert(1)>\u009b[31m\u202eevil"

type boomLoad struct{}

func (*boomLoad) Load(context.Context) error { return errors.New(hostileErrorText) }
func (*boomLoad) Render() render.HTML        { return render.Text("[BOOM-LOAD]") }

type boomRender struct{}

func (*boomRender) Render() render.HTML { panic(hostileErrorText) }

type boomBoundary struct{}

func (*boomBoundary) Render() render.HTML           { panic(hostileErrorText) }
func (*boomBoundary) RenderError(error) render.HTML { return render.Text("[BOUNDARY-FALLBACK]") }

type paramPanicFill struct{ id string }

func (*paramPanicFill) SetParams(map[string]string) { panic("SetParams: " + hostileErrorText) }
func (*paramPanicFill) Render() render.HTML         { return render.Text("[PARAM-PANIC]") }

type dynComp struct{ id string }

func (d *dynComp) SetParams(m map[string]string) { d.id = m["id"] }
func (d *dynComp) Render() render.HTML           { return render.Text("DYN-" + d.id) }

type eventLog struct {
	mu  sync.Mutex
	log []string
}

func (e *eventLog) record(s string) { e.mu.Lock(); e.log = append(e.log, s); e.mu.Unlock() }
func (e *eventLog) snapshot() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.log...)
}
func (e *eventLog) has(s string) bool { return slices.Contains(e.snapshot(), s) }

type sleepyFill struct {
	label   string
	d       time.Duration
	loadErr error
	events  *eventLog
}

func (f *sleepyFill) Load(ctx context.Context) error {
	if f.events != nil {
		f.events.record(f.label + ":start")
	}
	if f.d > 0 {
		select {
		case <-time.After(f.d):
		case <-ctx.Done():
			if f.events != nil {
				f.events.record(f.label + ":cancelled")
			}
			return ctx.Err()
		}
	}
	if f.events != nil {
		f.events.record(f.label + ":done")
	}
	return f.loadErr
}
func (f *sleepyFill) Render() render.HTML { return render.Text("[" + f.label + "]") }

func captureSlog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

func assertNoHostileEcho(t *testing.T, html, logs string) {
	t.Helper()
	assertNoSub(t, html, "onerror", "\u009b", "\u202e")
	assertNoSub(t, logs, "\u009b", "\u202e")
}

type shellOutlets struct{ alpha, beta, gamma, toolbar, aside *app.Outlet }

func threeOutletShell() (*app.Layout, *shellOutlets) {
	o := &shellOutlets{alpha: app.NewOutlet("alpha"), beta: app.NewOutlet("beta"), gamma: app.NewOutlet("gamma")}
	return app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{o.alpha, o.beta, o.gamma}},
		func(_ context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(l.Place(o.alpha), l.Primary(), l.Place(o.beta), l.Place(o.gamma))
		}), o
}

func guardedShell(outletPolicy, areaPolicy app.Policy) (*app.Layout, *labOutlets) {
	o := &labOutlets{
		Toolbar: app.NewOutlet("toolbar"),
		Aside:   app.NewOutlet("aside", app.OutletOptions{Default: &fillComp{label: "HELP"}, Policy: outletPolicy}),
	}
	return app.NewLayout("shell", app.LayoutSpec{
		Outlets: []*app.Outlet{o.Toolbar, o.Aside},
		Areas:   []app.AreaSpec{{Name: "crumbs", Policy: areaPolicy}},
	}, func(_ context.Context, l *app.LayoutTree) render.HTML {
		return render.Join(render.Text("HEADER "),
			l.RouteArea("crumbs", func(_ context.Context, m app.Match) render.HTML { return render.Text("crumbs:" + m.Path()) }),
			l.Place(o.Toolbar), l.Primary(), l.Place(o.Aside))
	}), o
}

func outletCell(t *testing.T, html, addr string) string {
	t.Helper()
	i := strings.Index(html, `data-cui-outlet="`+addr+`"`)
	if i < 0 {
		t.Fatalf("outlet %s missing from %s", addr, html)
	}
	gt := strings.Index(html[i:], ">")
	if gt < 0 {
		t.Fatalf("outlet %s unterminated", addr)
	}
	rest := html[i+gt:]
	end := strings.Index(rest, "</div>")
	if end < 0 {
		t.Fatalf("outlet %s not closed", addr)
	}
	return rest[:end]
}

func panicOf(fn func()) (got string) {
	defer func() {
		if r := recover(); r != nil {
			switch v := r.(type) {
			case string:
				got = strings.TrimSpace(v)
			case error:
				got = strings.TrimSpace(v.Error())
			}
		}
	}()
	fn()
	return ""
}

type homeComp struct{}

func (homeComp) Render() render.HTML { return render.HTML("<p>home</p>") }

type altComp struct{}

func (altComp) Render() render.HTML { return render.HTML("<p>anon-landing</p>") }

type stubComp2 struct{ html string }

func (s *stubComp2) Render() render.HTML { return render.Text(s.html) }

type paramStub struct{}

func (*paramStub) Render() render.HTML         { return "" }
func (*paramStub) SetParams(map[string]string) {}

type requiresParamComp struct{ html render.HTML }

func (c *requiresParamComp) Render() render.HTML         { return c.html }
func (c *requiresParamComp) SetParams(map[string]string) {}

type authedKey struct{}

func authedPolicy() app.Policy {
	return app.PolicyFunc(func(ctx context.Context) app.Decision {
		if v, _ := ctx.Value(authedKey{}).(bool); v {
			return decide.Allow()
		}
		return decide.Redirect("/login")
	})
}

func altPolicy() app.Policy {
	return app.PolicyFunc(func(ctx context.Context) app.Decision {
		if v, _ := ctx.Value(authedKey{}).(bool); v {
			return decide.Allow()
		}
		return decide.RenderAlt(func() component.Component { return &altComp{} })
	})
}

func blockPolicy() app.Policy {
	return app.PolicyFunc(func(context.Context) app.Decision { return decide.Block(403) })
}

func renderAt(t *testing.T, a *app.App, ctx context.Context, path string) app.RenderResult {
	t.Helper()
	res, err := a.RenderPageResult(ctx, path)
	if err != nil {
		t.Fatalf("render %s: %v", path, err)
	}
	return res
}

// --- Fill ID scoping & settling ---

type idFill struct{ wait time.Duration }

func (c *idFill) Load(context.Context) error { time.Sleep(c.wait); return nil }
func (c *idFill) Render() render.HTML        { return "" }
func (c *idFill) RenderCtx(ctx context.Context) render.HTML {
	return render.Raw(`<h2 id="` + render.UniqueID(ctx, "features") + `"></h2>`)
}

var idAttr = regexp.MustCompile(`id="([^"]*features[^"]*)"`)

func featureIDs(s string) []string {
	var out []string
	for _, m := range idAttr.FindAllStringSubmatch(s, -1) {
		out = append(out, m[1])
	}
	return out
}

func TestSlotIDsSettleInSlotOrder(t *testing.T) {
	a := app.NewApp("t")
	one, two, three := app.NewOutlet("one"), app.NewOutlet("two"), app.NewOutlet("three")
	a.SetDefaultLayout(app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{one, two, three}},
		func(_ context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(l.Primary(), l.Place(one), l.Place(two), l.Place(three))
		}))
	a.RegisterScreen(app.NewScreen("/", &idFill{}).
		Fill(one, &idFill{wait: 30 * time.Millisecond}).
		Fill(two, &idFill{wait: 10 * time.Millisecond}).
		Fill(three, &idFill{}), nil)
	res, err := a.RenderPageResult(render.WithIDScope(store.WithValues(context.Background())), "/")
	if err != nil {
		t.Fatal(err)
	}
	s := string(res.HTML)
	if got := featureIDs(s); !slices.Equal(got, []string{"features", "features-2", "features-3", "features-4"}) {
		t.Errorf("ids = %v", got)
	}
	assertNoSub(t, s, "gofastr-idref-")
}

func TestDeferredPartMatchesPageIDs(t *testing.T) {
	a := app.NewApp("t")
	aside := app.NewOutlet("aside", app.OutletOptions{Deferred: true})
	a.SetDefaultLayout(app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{aside}},
		func(_ context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(l.Primary(), l.Place(aside))
		}))
	a.RegisterScreen(app.NewScreen("/", &idFill{}).Fill(aside, &idFill{}), nil)

	res, err := a.RenderPageResult(render.WithIDScope(store.WithValues(context.Background())), "/")
	if err != nil {
		t.Fatal(err)
	}
	page := featureIDs(outletCell(t, string(res.HTML), "l:shell#aside"))
	fill, out := a.RenderPartResult(render.WithIDScope(store.WithValues(context.Background())), "/", "l:shell#aside")
	if out != app.PartApplied {
		t.Fatalf("outcome = %v", out)
	}
	if part := featureIDs(string(fill.HTML)); len(page) != 1 || !slices.Equal(page, part) {
		t.Errorf("page=%v part=%v", page, part)
	}
	if got := featureIDs(string(res.HTML)); !slices.Equal(got, []string{"features", "_l-shell-aside--features"}) {
		t.Errorf("page ids = %v", got)
	}
}

func TestKeptAreaMatchesPageIDs(t *testing.T) {
	a := app.NewApp("t")
	site := app.NewLayout("site", app.LayoutSpec{Areas: []app.AreaSpec{{Name: "crumbs"}}},
		func(_ context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(l.RouteArea("crumbs", func(ctx context.Context, _ app.Match) render.HTML { return (&idFill{}).RenderCtx(ctx) }), l.Primary())
		})
	docs := app.NewLayout("docs", app.LayoutSpec{}, func(ctx context.Context, l *app.LayoutTree) render.HTML {
		return render.Join((&idFill{}).RenderCtx(ctx), l.Primary())
	})
	a.SetDefaultLayout(site)
	g := app.NewScreenGroup("/docs", docs)
	g.Screen(app.NewScreen("intro", &idFill{}), nil)
	a.Router.ScreenGroup(g)
	a.Register("/about", &stubComp{html: "ABOUT"}, nil)

	full, err := a.RenderPageResult(render.WithIDScope(store.WithValues(context.Background())), "/docs/intro")
	if err != nil {
		t.Fatal(err)
	}
	part, err := a.RenderPartialFromResult(render.WithIDScope(store.WithValues(context.Background())), "/docs/intro", "/about")
	if err != nil {
		t.Fatal(err)
	}
	var crumbs string
	for _, f := range part.Fills {
		if f.Addr == "l:site~crumbs" {
			crumbs = string(f.HTML)
		}
	}
	want := []string{"features-3", "features-2", "features"}
	if got := featureIDs(string(full.HTML)); !slices.Equal(got, want) {
		t.Errorf("full = %v, want %v", got, want)
	}
	if got := append(featureIDs(crumbs), featureIDs(string(part.HTML))...); !slices.Equal(got, want) {
		t.Errorf("partial = %v, want %v", got, want)
	}
}

type namedFill struct{}

func (namedFill) Render() render.HTML { return "" }
func (namedFill) RenderCtx(ctx context.Context) render.HTML {
	render.ReserveID(ctx, "features")
	return render.Raw(`<p id="features"></p>`)
}

type writtenFill struct{}

func (writtenFill) Render() render.HTML                   { return "" }
func (writtenFill) RenderCtx(context.Context) render.HTML { return render.Raw(`<p id="features"></p>`) }

func TestPageExplicitIDWins(t *testing.T) {
	for _, fill := range []component.Component{namedFill{}, writtenFill{}} {
		a := app.NewApp("t")
		aside := app.NewOutlet("aside")
		a.SetDefaultLayout(app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{aside}},
			func(_ context.Context, l *app.LayoutTree) render.HTML {
				return render.Join(l.Primary(), l.Place(aside))
			}))
		a.RegisterScreen(app.NewScreen("/", &idFill{}).Fill(aside, fill), nil)
		res, err := a.RenderPageResult(render.WithIDScope(store.WithValues(context.Background())), "/")
		if err != nil {
			t.Fatal(err)
		}
		assertSub(t, string(res.HTML), `<h2 id="features-2">`, `<p id="features">`)
	}
}

func TestDeferredOutletNamespacesDiffer(t *testing.T) {
	a := app.NewApp("t")
	names := []string{"aside-a", "aside_a", "Aside", "aside"}
	var outlets []*app.Outlet
	for _, n := range names {
		outlets = append(outlets, app.NewOutlet(n, app.OutletOptions{Deferred: true}))
	}
	a.SetDefaultLayout(app.NewLayout("shell", app.LayoutSpec{Outlets: outlets}, func(_ context.Context, l *app.LayoutTree) render.HTML {
		parts := []render.HTML{l.Primary()}
		for _, o := range outlets {
			parts = append(parts, l.Place(o))
		}
		return render.Join(parts...)
	}))
	s := app.NewScreen("/", &stubComp{html: "home"})
	for _, o := range outlets {
		s = s.Fill(o, &idFill{})
	}
	a.RegisterScreen(s, nil)
	res, err := a.RenderPageResult(render.WithIDScope(store.WithValues(context.Background())), "/")
	if err != nil {
		t.Fatal(err)
	}
	got := featureIDs(string(res.HTML))
	seen := map[string]bool{}
	for _, id := range got {
		if seen[id] {
			t.Errorf("duplicate deferred id %q in %v", id, got)
		}
		seen[id] = true
	}
	if len(got) != len(names) || !seen["_l-shell-aside--features"] {
		t.Errorf("ids = %v", got)
	}
}

var seedPanel = store.New("idseed").String("panel", "")

type idSeedFill struct{ ns string }

func (idSeedFill) Render() render.HTML { return "" }
func (f idSeedFill) RenderCtx(ctx context.Context) render.HTML {
	if f.ns != "" {
		ctx = render.WithIDNamespace(ctx, f.ns)
		ids := render.NewRegionBatch(ctx, 1)
		h := idSeedFill{}.RenderCtx(ids.Context(0))
		return ids.Settle(0)(h)
	}
	seedPanel.Seed(ctx, `<h2 id="`+render.UniqueID(ctx, "features")+`"></h2>`)
	return seedPanel.BindHTML(ctx, "div", nil)
}

func TestSeededHTMLCarriesSettledIDs(t *testing.T) {
	for _, ns := range []string{"", "cart"} {
		a := app.NewApp("t")
		a.Register("/", idSeedFill{ns: ns}, nil)
		ctx := render.WithIDScope(store.WithValues(context.Background()))
		res, err := a.RenderPageResult(ctx, "/")
		if err != nil {
			t.Fatal(err)
		}
		v, _ := store.SeedFor(ctx, string(res.HTML))["idseed.panel"].(string)
		if want := featureIDs(string(res.HTML)); len(want) != 1 || !strings.Contains(v, `id="`+want[0]+`"`) {
			t.Errorf("ns %q: seed=%q ids=%v", ns, v, want)
		}
	}
}

// --- Fill containment & concurrent loading ---

func renderAsideFailure(t *testing.T, fill component.Component) (string, string) {
	t.Helper()
	a := app.NewApp("t")
	shell, outlets := labShell()
	a.SetDefaultLayout(shell)
	a.RegisterScreen(app.NewScreen("/", &stubComp{html: "HOME"}).Fill(outlets.Aside, fill), nil)
	logs := captureSlog(t)
	res, err := a.RenderPageResult(context.Background(), "/")
	if err != nil {
		t.Fatalf("fill failure must be contained: %v", err)
	}
	return string(res.HTML), logs.String()
}

func TestP2FillLoadError(t *testing.T) {
	html, logs := renderAsideFailure(t, &boomLoad{})
	assertSub(t, html, "HOME", "[HELP]")
	assertSub(t, logs, "app: fill failed; outlet degraded to fallback")
	assertNoHostileEcho(t, html, logs)
}

func TestP2FillRenderPanic(t *testing.T) {
	html, logs := renderAsideFailure(t, &boomRender{})
	assertSub(t, html, "[HELP]")
	assertNoSub(t, html, "cui-render-error")
	assertSub(t, logs, "app: fill failed; outlet degraded to fallback")
	assertNoHostileEcho(t, html, logs)
}

func TestP2FillBoundaryFallback(t *testing.T) {
	html, _ := renderAsideFailure(t, &boomBoundary{})
	assertSub(t, html, "[BOUNDARY-FALLBACK]")
	assertNoSub(t, html, "[HELP]")
}

func TestP2ErrNoFillStillDeclines(t *testing.T) {
	a := app.NewApp("t")
	shell, outlets := labShell()
	a.SetDefaultLayout(shell)
	var loaded []string
	a.RegisterScreen(app.NewScreen("/", &stubComp{html: "HOME"}).
		Fill(outlets.Toolbar, &fillComp{label: "DECLINED", loadErr: app.ErrNoFill}).
		Fill(outlets.Aside, &fillComp{label: "ALSO_OUT", loaded: &loaded, loadErr: app.ErrNoFill}), nil)
	html := renderPath(t, a, "/")
	assertNoSub(t, html, "[DECLINED]", "[ALSO_OUT]")
	assertSub(t, html, "[HELP]")
}

func TestP2PartialPathContainment(t *testing.T) {
	a := app.NewApp("t")
	shell, outlets := labShell()
	a.SetDefaultLayout(shell)
	a.RegisterScreen(app.NewScreen("/", &stubComp{html: "HOME"}), nil)
	a.RegisterScreen(app.NewScreen("/broken", &stubComp{html: "BROKEN"}).Fill(outlets.Aside, &boomLoad{}), nil)
	captureSlog(t)
	res, err := a.RenderPartialFromResult(context.Background(), "/broken", "/")
	if err != nil {
		t.Fatal(err)
	}
	var aside string
	for _, f := range res.Fills {
		if f.Addr == "l:shell#aside" {
			aside = string(f.HTML)
		}
	}
	assertSub(t, aside, "[HELP]")
}

func TestFillsLoadConcurrently(t *testing.T) {
	a := app.NewApp("t")
	shell, o := threeOutletShell()
	a.SetDefaultLayout(shell)
	a.RegisterScreen(app.NewScreen("/", &stubComp{html: "HOME"}).
		Fill(o.alpha, &sleepyFill{label: "A", d: 200 * time.Millisecond}).
		Fill(o.beta, &sleepyFill{label: "B", d: 200 * time.Millisecond}).
		Fill(o.gamma, &sleepyFill{label: "G", d: 200 * time.Millisecond}), nil)
	start := time.Now()
	res, err := a.RenderPageResult(context.Background(), "/")
	elapsed := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	assertSub(t, string(res.HTML), "[A]", "[B]", "[G]", "HOME")
	if elapsed >= 300*time.Millisecond {
		t.Errorf("three 200ms fills took %v; expected concurrent load", elapsed)
	}
}

func TestP3ConcurrentResolvesEveryOutlet(t *testing.T) {
	a := app.NewApp("t")
	shell, o := threeOutletShell()
	a.SetDefaultLayout(shell)
	a.RegisterScreen(app.NewScreen("/", &stubComp{html: "HOME"}).
		Fill(o.alpha, &sleepyFill{label: "A", d: 30 * time.Millisecond}).
		Fill(o.beta, &sleepyFill{label: "B", d: 15 * time.Millisecond}).
		Fill(o.gamma, &sleepyFill{label: "G"}), nil)
	html := renderPath(t, a, "/")
	for addr, label := range map[string]string{"l:shell#alpha": "[A]", "l:shell#beta": "[B]", "l:shell#gamma": "[G]"} {
		assertSub(t, outletCell(t, html, addr), label)
	}
}

func TestContainedFillFailuresRecordedInDeclarationOrder(t *testing.T) {
	a := app.NewApp("t")
	shell, o := threeOutletShell()
	a.SetDefaultLayout(shell)
	a.RegisterScreen(app.NewScreen("/", &stubComp{html: "HOME"}).
		Fill(o.alpha, &sleepyFill{label: "A", d: 25 * time.Millisecond, loadErr: errors.New("alpha-failed")}).
		Fill(o.beta, &sleepyFill{label: "B", loadErr: errors.New("beta-failed")}), nil)
	logs := captureSlog(t)
	res, err := a.RenderPageResult(context.Background(), "/")
	if err != nil {
		t.Fatal(err)
	}
	assertSub(t, string(res.HTML), "HOME")
	if len(res.FillFailures) != 2 || res.FillFailures[0].Addr != "l:shell#alpha" || res.FillFailures[1].Addr != "l:shell#beta" {
		t.Fatalf("FillFailures = %+v", res.FillFailures)
	}
	assertSub(t, res.FillFailures[0].Err.Error(), "alpha-failed")
	assertNoSub(t, logs.String(), "context canceled")
}

func TestFillingSiblingRunsToCompletionAfterFailure(t *testing.T) {
	a := app.NewApp("t")
	shell, o := threeOutletShell()
	a.SetDefaultLayout(shell)
	events := &eventLog{}
	a.RegisterScreen(app.NewScreen("/", &stubComp{html: "HOME"}).
		Fill(o.alpha, &sleepyFill{label: "first", loadErr: errors.New("nope")}).
		Fill(o.beta, &sleepyFill{label: "after", d: 20 * time.Millisecond, events: events}), nil)
	captureSlog(t)
	html := renderPath(t, a, "/")
	if !events.has("after:done") {
		t.Errorf("sibling did not complete: %v", events.snapshot())
	}
	assertSub(t, html, "[after]")
}

func TestP3RequestCancellationPropagates(t *testing.T) {
	a := app.NewApp("t")
	shell, o := threeOutletShell()
	a.SetDefaultLayout(shell)
	events := &eventLog{}
	a.RegisterScreen(app.NewScreen("/", &stubComp{html: "HOME"}).
		Fill(o.alpha, &sleepyFill{label: "slow", d: 300 * time.Millisecond, events: events}), nil)
	captureSlog(t)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(20 * time.Millisecond); cancel() }()
	_, _ = a.RenderPageResult(ctx, "/")
	if !events.has("slow:cancelled") {
		t.Errorf("cancellation missed: %v", events.snapshot())
	}
}

func TestP3PanicInResolutionConverted(t *testing.T) {
	a := app.NewApp("t")
	shell, outlets := labShell()
	a.SetDefaultLayout(shell)
	a.RegisterScreen(app.NewScreen("/{id}", &dynComp{}).Fill(outlets.Aside, &paramPanicFill{}), nil)
	logs := captureSlog(t)
	html := renderPath(t, a, "/7")
	assertSub(t, html, "[HELP]")
	if !strings.Contains(logs.String(), "fill resolution panicked") && !strings.Contains(logs.String(), "SetParams") {
		t.Errorf("missing panic diagnostic: %q", logs.String())
	}
	assertNoHostileEcho(t, html, logs.String())
}

type seedFill struct {
	sl    *store.Slice[string]
	label string
}

var seedCount = store.New("fillpolicy").String("count", "0")

func (f *seedFill) Load(ctx context.Context) error { f.sl.Seed(ctx, f.label); return nil }
func (f *seedFill) Render() render.HTML            { return render.Text("[" + f.label + "]") }

type policySvc struct{ N int }

type injectedFill struct {
	Label string
	Svc   *policySvc `inject:""`
}

func (*injectedFill) Load(context.Context) error { return nil }
func (f *injectedFill) Render() render.HTML {
	if f.Svc == nil || f.Svc.N != 42 {
		panic("injectedFill: service not injected")
	}
	return render.Text("[" + f.Label + "]")
}

func TestP3ConcurrentSharedStateExercise(t *testing.T) {
	a := app.NewApp("t")
	if err := a.Provide(&policySvc{N: 42}); err != nil {
		t.Fatal(err)
	}
	shell, o := threeOutletShell()
	a.SetDefaultLayout(shell)
	a.RegisterScreen(app.NewScreen("/", &stubComp{html: "HOME"}).
		Fill(o.alpha, &seedFill{sl: seedCount, label: "SEED-A"}).
		Fill(o.beta, &injectedFill{Label: "DI-B"}).
		Fill(o.gamma, &seedFill{sl: seedCount, label: "SEED-G"}), nil)
	for range 20 {
		assertSub(t, renderPath(t, a, "/"), "[SEED-A]", "[DI-B]", "[SEED-G]", "HOME")
	}
}

// --- Screen policies, PagePolicy, PatternPolicy, Region Guards & Requires ---

func TestPagePolicyMatchesRender(t *testing.T) {
	a := app.NewApp("t")
	shell, outlets := guardedShell(app.PolicyFunc(func(context.Context) app.Decision { return decide.Redirect("/login") }), nil)
	a.SetDefaultLayout(shell)
	a.RegisterScreen(app.NewScreen("/g", &stubComp2{html: "G"}).Fill(outlets.Aside, &stubComp2{html: "F"}), nil)
	boom := app.NewKey[string]("boom")
	g := app.NewScreenGroup("/e", nil)
	g.Resolve(boom.From(func(context.Context) (string, error) { return "", errors.New("down") }))
	g.Requires(boom)
	g.Screen(app.NewScreen("/e", &stubComp2{html: "E"}), nil)
	a.Router.ScreenGroup(g)

	if d, ok, err := a.PagePolicy(context.Background(), "/g"); !ok || err != nil || d.Kind != app.DecisionRedirect || d.URL != "/login" {
		t.Errorf("/g = %+v ok=%v err=%v", d, ok, err)
	}
	if _, ok, err := a.PagePolicy(context.Background(), "/e"); !ok || err == nil {
		t.Errorf("/e = ok:%v err:%v", ok, err)
	}
	if _, ok, _ := a.PagePolicy(context.Background(), "/nope"); ok {
		t.Error("/nope should not match")
	}
}

func makeGuardNotFoundApp() (*app.App, *app.Screen) {
	a := app.NewApp("t")
	row := app.NewKey[string]("row")
	shell, _ := guardedShell(app.PolicyFunc(func(ctx context.Context) app.Decision {
		_, _ = row.Get(ctx)
		return app.Decision{Kind: app.DecisionAllow}
	}), nil)
	a.SetDefaultLayout(shell)
	scr := app.NewScreen("/r", &stubComp2{html: "R"}).
		Resolve(row.From(func(context.Context) (string, error) { return "", app.ErrNotFound }))
	a.RegisterScreen(scr, nil)
	return a, scr
}

func TestPagePolicyGuardReadNotFound(t *testing.T) {
	a, _ := makeGuardNotFoundApp()
	if _, err := a.RenderPageResult(context.Background(), "/r"); !errors.Is(err, app.ErrNotFound) {
		t.Fatalf("render err = %v", err)
	}
	if d, ok, err := a.PagePolicy(context.Background(), "/r"); !ok || !errors.Is(err, app.ErrNotFound) {
		t.Errorf("PagePolicy = %+v ok=%v err=%v", d, ok, err)
	}
}

func TestPatternPolicyWithholdsFailedPage(t *testing.T) {
	a, scr := makeGuardNotFoundApp()
	if d := a.PatternPolicy(context.Background(), scr); d.Kind != app.DecisionBlock {
		t.Errorf("PatternPolicy = %+v, want Block", d)
	}
}

func TestPatternPolicyWithholdsDynamicRequires(t *testing.T) {
	a := app.NewApp("t")
	row := app.NewKey[string]("row")
	g := app.NewScreenGroup("/p", nil)
	g.Resolve(row.From(func(context.Context) (string, error) { return "", app.ErrNotFound }))
	g.Requires(row)
	req := app.NewScreen("/p/:id", &paramStub{})
	g.Screen(req, nil)
	a.Router.ScreenGroup(g)
	open := app.NewScreen("/q/:id", &paramStub{})
	a.RegisterScreen(open, nil)

	if d := a.PatternPolicy(context.Background(), req); d.Kind != app.DecisionBlock {
		t.Errorf("/p/:id = %+v, want Block", d)
	}
	if d := a.PatternPolicy(context.Background(), open); d.Kind != app.DecisionAllow {
		t.Errorf("/q/:id = %+v, want Allow", d)
	}
}

func TestRenderPageResult_AllowsByDefault(t *testing.T) {
	a := app.NewApp("t")
	a.Register("/", &homeComp{}, nil)
	res := renderAt(t, a, context.Background(), "/")
	if res.Kind != app.DecisionAllow {
		t.Fatalf("Kind = %v", res.Kind)
	}
	assertSub(t, string(res.HTML), "<p>home</p>")
}

func TestRenderPageResult_RedirectsOnPolicyFail(t *testing.T) {
	a := app.NewApp("t")
	a.RegisterScreen(app.NewScreen("/dash", &homeComp{}).WithPolicy(authedPolicy()), nil)
	if res := renderAt(t, a, context.Background(), "/dash"); res.Kind != app.DecisionRedirect || res.URL != "/login" {
		t.Fatalf("got %+v", res)
	}
}

func TestRenderPageResult_RendersAltForAnon(t *testing.T) {
	a := app.NewApp("t")
	a.RegisterScreen(app.NewScreen("/", &homeComp{}).WithPolicy(altPolicy()), nil)
	res := renderAt(t, a, context.Background(), "/")
	if res.Kind != app.DecisionRenderAlt {
		t.Fatalf("Kind = %v", res.Kind)
	}
	assertSub(t, string(res.HTML), "anon-landing")
	assertNoSub(t, string(res.HTML), "<p>home</p>")

	res = renderAt(t, a, context.WithValue(context.Background(), authedKey{}, true), "/")
	if res.Kind != app.DecisionAllow {
		t.Fatalf("authed Kind = %v", res.Kind)
	}
	assertSub(t, string(res.HTML), "<p>home</p>")
}

func TestRenderPageResult_BlocksWithStatus(t *testing.T) {
	a := app.NewApp("t")
	a.RegisterScreen(app.NewScreen("/admin", &homeComp{}).WithPolicy(blockPolicy()), nil)
	if res := renderAt(t, a, context.Background(), "/admin"); res.Kind != app.DecisionBlock || res.Status != 403 {
		t.Fatalf("got %+v", res)
	}
}

func TestPolicy_GroupInheritsThroughScreen(t *testing.T) {
	a := app.NewApp("t")
	g := app.NewScreenGroup("/dash", nil, authedPolicy())
	g.Screen(app.NewScreen("home", &homeComp{}), nil)
	a.Router.ScreenGroup(g)
	if res := renderAt(t, a, context.Background(), "/dash/home"); res.Kind != app.DecisionRedirect {
		t.Fatalf("anon Kind = %v", res.Kind)
	}
	if res := renderAt(t, a, context.WithValue(context.Background(), authedKey{}, true), "/dash/home"); res.Kind != app.DecisionAllow {
		t.Fatalf("authed Kind = %v", res.Kind)
	}
}

func TestPolicy_SubGroupAddsToParentChain(t *testing.T) {
	a := app.NewApp("t")
	g := app.NewScreenGroup("/dash", nil, authedPolicy())
	g.SubGroup("admin", nil, blockPolicy()).Screen(app.NewScreen("panel", &homeComp{}), nil)
	a.Router.ScreenGroup(g)
	if res := renderAt(t, a, context.Background(), "/dash/admin/panel"); res.Kind != app.DecisionRedirect {
		t.Fatalf("anon Kind = %v", res.Kind)
	}
	if res := renderAt(t, a, context.WithValue(context.Background(), authedKey{}, true), "/dash/admin/panel"); res.Kind != app.DecisionBlock || res.Status != 403 {
		t.Fatalf("authed = %+v", res)
	}
}

type recordingComp struct{ id int }

func (recordingComp) Render() render.HTML { return render.HTML("<p>alt</p>") }

func assertDistinctAlts(t *testing.T, alts []*recordingComp, want int) {
	t.Helper()
	seen := make(map[*recordingComp]bool, want)
	for _, c := range alts {
		if seen[c] {
			t.Fatalf("alt instance %p reused", c)
		}
		seen[c] = true
	}
	if len(alts) != want {
		t.Fatalf("got %d alt instances, want %d", len(alts), want)
	}
}

func runConcurrentAltFactory(t *testing.T, numScreens, perScreen int) {
	t.Helper()
	var mu sync.Mutex
	var alts []*recordingComp
	next := 0
	pol := app.PolicyFunc(func(context.Context) app.Decision {
		return decide.RenderAlt(func() component.Component {
			mu.Lock()
			next++
			c := &recordingComp{id: next}
			alts = append(alts, c)
			mu.Unlock()
			return c
		})
	})
	a := app.NewApp("t")
	paths := make([]string, numScreens)
	for i := range numScreens {
		p := "/"
		if numScreens > 1 {
			p = "/s" + string(rune('0'+i))
		}
		paths[i] = p
		a.RegisterScreen(app.NewScreen(p, &homeComp{}).WithPolicy(pol), nil)
	}
	var wg sync.WaitGroup
	for _, p := range paths {
		for range perScreen {
			wg.Go(func() {
				if res, err := a.RenderPageResult(context.Background(), p); err != nil || res.Kind != app.DecisionRenderAlt {
					t.Errorf("path %s: kind=%v err=%v", p, res.Kind, err)
				}
			})
		}
	}
	wg.Wait()
	assertDistinctAlts(t, alts, numScreens*perScreen)
}

func TestRenderAlt_FactoryPerRequest(t *testing.T)              { runConcurrentAltFactory(t, 1, 8) }
func TestRenderAlt_FactoryConcurrentAcrossScreens(t *testing.T) { runConcurrentAltFactory(t, 8, 4) }

func TestRenderPage_LegacyShape_ErrorsOnRedirect(t *testing.T) {
	a := app.NewApp("t")
	a.RegisterScreen(app.NewScreen("/dash", &homeComp{}).WithPolicy(authedPolicy()), nil)
	if _, err := a.RenderPage(context.Background(), "/dash"); err == nil {
		t.Fatal("expected error")
	}
}

func TestRenderPageAndPartialAnswerDecisionsAlike(t *testing.T) {
	a := app.NewApp("t")
	a.Register("/open", &homeComp{}, nil)
	a.RegisterScreen(app.NewScreen("/alt", &homeComp{}).WithPolicy(altPolicy()), nil)
	a.RegisterScreen(app.NewScreen("/dash", &homeComp{}).WithPolicy(authedPolicy()), nil)
	a.RegisterScreen(app.NewScreen("/vault", &homeComp{}).WithPolicy(blockPolicy()), nil)
	ctx := context.Background()
	for _, r := range []struct {
		what, result string
		render       func(context.Context, string) (render.HTML, error)
	}{
		{"page", "RenderPageResult", a.RenderPage},
		{"partial", "RenderPartialResult", a.RenderPartial},
	} {
		if html, err := r.render(ctx, "/open"); err != nil || !strings.Contains(string(html), "<p>home</p>") {
			t.Errorf("%s /open: %q %v", r.what, html, err)
		}
		if html, err := r.render(ctx, "/alt"); err != nil || !strings.Contains(string(html), "anon-landing") {
			t.Errorf("%s /alt: %q %v", r.what, html, err)
		}
		for path, want := range map[string]string{
			"/dash":  `app: ` + r.what + ` "/dash" policy returned redirect to "/login"; use ` + r.result + ` to handle`,
			"/vault": `app: ` + r.what + ` "/vault" policy returned block status 403; use ` + r.result + ` to handle`,
		} {
			if html, err := r.render(ctx, path); err == nil || err.Error() != want || html != "" {
				t.Errorf("%s %s: %q %v want %q", r.what, path, html, err, want)
			}
		}
	}
}

type blockedDefaultBoundary struct{ sleepyFill }

func (*blockedDefaultBoundary) RenderError(error) render.HTML { return "[DEFAULT-ERROR]" }

func runBlockedDefaultCase(t *testing.T, def component.Component, failure error, want render.HTML) {
	t.Helper()
	const addr = "l:shell#aside"
	ctx := context.Background()
	a := app.NewApp("t")
	aside := app.NewOutlet("aside", app.OutletOptions{
		Default: def, Deferred: true,
		Policy: app.PolicyFunc(func(context.Context) app.Decision { return decide.Block(403) }),
	})
	a.SetDefaultLayout(app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{aside}},
		func(_ context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(l.Primary(), l.Place(aside))
		}))
	var loads int
	a.RegisterScreen(app.NewScreen("/", &stubComp{html: "HOME"}).Fill(aside, &loadCounter{loads: &loads}), nil)
	page, err := a.RenderPageResult(ctx, "/")
	if err != nil {
		t.Fatal(err)
	}
	if want != "" {
		if len(page.FillFailures) != 1 || page.FillFailures[0].Addr != addr || !errors.Is(page.FillFailures[0].Err, failure) {
			t.Errorf("FillFailures = %v", page.FillFailures)
		}
	} else if len(page.FillFailures) != 0 {
		t.Errorf("unexpected FillFailures = %v", page.FillFailures)
	}
	if fill, out := a.RenderPartResult(ctx, "/", addr); out != app.PartApplied || fill.HTML != want {
		t.Errorf("part = %q (%v), want %q", fill.HTML, out, want)
	}
	if loads != 0 {
		t.Errorf("blocked fill loaded %d times", loads)
	}
}

func TestBlockedDefaultUsesFillErrorPath(t *testing.T) {
	failure := errors.New("default load failed")
	for _, tc := range []struct {
		name string
		def  component.Component
		want render.HTML
	}{
		{"failure", &blockedDefaultBoundary{sleepyFill{loadErr: failure}}, "[DEFAULT-ERROR]"},
		{"declined", &sleepyFill{loadErr: app.ErrNoFill}, ""},
		{"absent", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) { runBlockedDefaultCase(t, tc.def, failure, tc.want) })
	}
}

func TestRegionGuardRunsBeforeLoad(t *testing.T) {
	var screenLoads, fillLoads int
	a := app.NewApp("t")
	shell, outlets := guardedShell(app.PolicyFunc(func(context.Context) app.Decision { return decide.Redirect("/login") }), nil)
	a.SetDefaultLayout(shell)
	a.RegisterScreen(app.NewScreen("/g", &loadCounter{label: "S", loads: &screenLoads}).Fill(outlets.Aside, &loadCounter{label: "F", loads: &fillLoads}), nil)
	res := renderAt(t, a, context.Background(), "/g")
	if res.Kind != app.DecisionRedirect || res.URL != "/login" || screenLoads != 0 || fillLoads != 0 {
		t.Fatalf("res=%+v screenLoads=%d fillLoads=%d", res, screenLoads, fillLoads)
	}
}

func checkPartGuardOutcomes(t *testing.T) {
	t.Helper()
	build := func(p app.Policy) *app.App {
		a := app.NewApp("t")
		tb := app.NewOutlet("toolbar")
		aside := app.NewOutlet("aside", app.OutletOptions{Default: &fillComp{label: "HELP"}, Deferred: true, Policy: p})
		a.SetDefaultLayout(app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{tb, aside}},
			func(_ context.Context, l *app.LayoutTree) render.HTML {
				return render.Join(l.Place(tb), l.Primary(), l.Place(aside))
			}))
		var loads int
		a.RegisterScreen(app.NewScreen("/p", &stubComp{html: "P"}).Fill(aside, &loadCounter{label: "F", loads: &loads}), nil)
		return a
	}
	if fill, out := build(app.PolicyFunc(func(context.Context) app.Decision { return decide.Redirect("/login") })).
		RenderPartResult(context.Background(), "/p", "l:shell#aside"); out != app.PartReset || fill.HTML != "" {
		t.Fatalf("redirect part = %q (%d), want reset", fill.HTML, out)
	}
	fill, out := build(blockPolicy()).RenderPartResult(context.Background(), "/p", "l:shell#aside")
	if out != app.PartApplied {
		t.Fatalf("blocked part outcome = %d, want PartApplied", out)
	}
	assertSub(t, string(fill.HTML), "[HELP]")
}

func TestRegionGuardRendersAltAndBlocks(t *testing.T) {
	t.Run("outlet-block", func(t *testing.T) {
		a := app.NewApp("t")
		shell, outlets := guardedShell(blockPolicy(), nil)
		a.SetDefaultLayout(shell)
		var runs int
		a.RegisterScreen(app.NewScreen("/b", &stubComp{html: "B"}).Fill(outlets.Aside, &loadCounter{label: "F", loads: &runs}), nil)
		assertSub(t, renderPath(t, a, "/b"), "[HELP]", "B")
		if runs != 0 {
			t.Fatalf("runs = %d, want 0", runs)
		}
	})
	t.Run("fill-guard-alt", func(t *testing.T) {
		a := app.NewApp("t")
		shell, outlets := labShell()
		a.SetDefaultLayout(shell)
		var runs int
		a.RegisterScreen(app.NewScreen("/a", &stubComp{html: "A"}).Fill(outlets.Toolbar, &loadCounter{label: "F", loads: &runs},
			app.FillPolicy(app.PolicyFunc(func(context.Context) app.Decision {
				return decide.RenderAlt(func() component.Component { return &stubComp2{html: "[ARCHIVED]"} })
			}))), nil)
		assertSub(t, renderPath(t, a, "/a"), "[ARCHIVED]")
		if runs != 0 {
			t.Fatalf("runs = %d, want 0", runs)
		}
	})
	t.Run("area-block-and-alt", func(t *testing.T) {
		build := func(p app.Policy) string {
			a := app.NewApp("t")
			shell, _ := guardedShell(nil, p)
			a.SetDefaultLayout(shell)
			a.RegisterScreen(app.NewScreen("/c", &stubComp{html: "C"}), nil)
			return renderPath(t, a, "/c")
		}
		assertNoSub(t, build(blockPolicy()), "crumbs:/c")
		alt := build(app.PolicyFunc(func(context.Context) app.Decision {
			return decide.RenderAlt(func() component.Component { return &stubComp2{html: "ALT-TRAIL"} })
		}))
		assertSub(t, alt, "ALT-TRAIL")
		assertNoSub(t, alt, "crumbs:/c")
	})
	t.Run("part-request-guard-outcomes", checkPartGuardOutcomes)
	t.Run("guards-read-resolvers", func(t *testing.T) {
		a := app.NewApp("t")
		team := app.NewKey[string]("team")
		shell, _ := guardedShell(app.PolicyFunc(func(ctx context.Context) app.Decision {
			if _, err := team.Get(ctx); err != nil {
				return decide.Block(500)
			}
			return decide.Allow()
		}), nil)
		a.SetDefaultLayout(shell)
		scr := app.NewScreen("/r", &stubComp{html: "R"})
		scr.Resolve(team.From(func(context.Context) (string, error) { return "", app.ErrNotFound }))
		a.RegisterScreen(scr, nil)
		_, err := a.RenderPageResult(context.Background(), "/r")
		var pe *app.PageError
		if !errors.As(err, &pe) || !pe.NotFound {
			t.Fatalf("err = %v, want PageError NotFound", err)
		}
	})
}

func TestRequiresNameUnknownPanicsAtRender(t *testing.T) {
	a := app.NewApp("t")
	shell, _ := labShell()
	a.SetDefaultLayout(shell)
	a.Router.ValidateFills()
	g := app.NewScreenGroup("/late", nil)
	g.Requires(app.NewKey[string]("nope"))
	g.Screen(app.NewScreen("/late/:id", &requiresParamComp{html: "L"}), nil)
	a.Router.ScreenGroup(g)
	want := `app: group "/late/" requires resolver "nope", but no resolver for that key is visible to "/late/:id"`
	if got := panicOf(func() { _, _ = a.RenderPageResult(context.Background(), "/late/7") }); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestRequiresNameUnknownPanicsInValidateRequires(t *testing.T) {
	a := app.NewApp("t")
	project, issue := app.NewKey[string]("project"), app.NewKey[string]("issue")
	g := app.NewScreenGroup("/x", nil)
	g.Resolve(project.From(func(context.Context) (string, error) { return "p", nil }))
	g.Requires(issue)
	g.Screen(app.NewScreen("/x", &stubComp{html: "X"}), nil)
	a.Router.ScreenGroup(g)
	want := `app: group "/x/" requires resolver "issue", but no resolver for that key is visible to "/x"`
	if got := panicOf(func() { a.Router.ValidateRequires() }); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestRequiresNameVisibleRunsEagerly(t *testing.T) {
	a := app.NewApp("t")
	shell, _ := labShell()
	a.SetDefaultLayout(shell)
	var ran atomic.Int32
	ok := app.NewKey[string]("ok")
	g := app.NewScreenGroup("/ok", nil)
	g.Resolve(ok.From(func(context.Context) (string, error) { ran.Add(1); return "V", nil }))
	g.Requires(ok)
	g.Screen(app.NewScreen("/ok", &stubComp{html: "OK"}), nil)
	a.Router.ScreenGroup(g)
	if got := panicOf(func() { a.Router.ValidateRequires() }); got != "" {
		t.Fatalf("unexpected panic: %s", got)
	}
	assertSub(t, renderPath(t, a, "/ok"), "OK")
	if ran.Load() != 1 {
		t.Fatalf("ran = %d, want 1", ran.Load())
	}
}
