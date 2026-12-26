package app_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/ownstyle"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// --- Shared external test helpers ---

type fillComp struct {
	label   string
	loaded  *[]string
	loadErr error
}

func (f *fillComp) Load(context.Context) error {
	if f.loaded != nil {
		*f.loaded = append(*f.loaded, f.label)
	}
	return f.loadErr
}

func (f *fillComp) Render() render.HTML { return render.Text("[" + f.label + "]") }

type labOutlets struct{ Toolbar, Aside *app.Outlet }

func labShell() (*app.Layout, *labOutlets) { return guardedShell(nil, nil) }

type loadCounter struct {
	label   string
	loads   *int
	decline bool
}

func (c *loadCounter) Load(context.Context) error {
	*c.loads++
	if c.decline {
		return app.ErrNoFill
	}
	return nil
}

func (c *loadCounter) Render() render.HTML { return render.Text("[" + c.label + "]") }

type plainBody struct{}

func (plainBody) Render() render.HTML { return "oops" }

type ownedHandle struct{ *ownstyle.Sheet }

var (
	boardStyle  = ownedHandle{ownstyle.Must("apptest-board", ownstyle.KindScoped, `.col { gap: 1px; }`)}
	reviewStyle = ownstyle.Must("apptest-review", ownstyle.KindScoped, `:scope { gap: 1px; }`)
	appStyle    = ownstyle.Must("app", ownstyle.KindApp, `.x { gap: 1px; }`)
	errNFBoom   = errors.New("nf: fill exploded")
)

func assertSub(t *testing.T, got string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in:\n%s", w, got)
		}
	}
}

func assertNoSub(t *testing.T, got string, banned ...string) {
	t.Helper()
	for _, b := range banned {
		if strings.Contains(got, b) {
			t.Errorf("unexpected %q in:\n%s", b, got)
		}
	}
}

func renderPath(t *testing.T, a *app.App, path string) string {
	t.Helper()
	res, err := a.RenderPageResult(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	return string(res.HTML)
}

func mustPanicLike(t *testing.T, fn func()) any {
	t.Helper()
	var r any
	func() {
		defer func() { r = recover() }()
		fn()
	}()
	if r == nil {
		t.Fatal("expected a panic")
	}
	return r
}

func assertPanicSub(t *testing.T, fn func(), wants ...string) {
	t.Helper()
	msg, ok := mustPanicLike(t, fn).(string)
	if !ok {
		t.Fatalf("expected string panic, got non-string")
	}
	assertSub(t, msg, wants...)
}

func routeMap(a *app.App) map[string]app.RouteEntry {
	m := map[string]app.RouteEntry{}
	for _, e := range a.Routes() {
		m[e.Path] = e
	}
	return m
}

// --- Layout chains, keys & App.Layouts ---

func TestDirectScreenLayoutReplacesDefault(t *testing.T) {
	a := app.NewApp("t")
	a.SetDefaultLayout(app.HeaderShell("site", app.NewStaticComponent("SITE")))
	a.Register("/x", &stubComp{html: "X"}, app.HeaderShell("bare", app.NewStaticComponent("OWN")))
	s := renderPath(t, a, "/x")
	assertNoSub(t, s, "SITE")
	assertSub(t, s, "OWN", `data-cui-layout-key="l:bare"`)
}

func TestGroupNestsUnderDefaultWithOneMain(t *testing.T) {
	a := app.NewApp("t")
	a.SetDefaultLayout(app.HeaderShell("site", app.NewStaticComponent("SITE")))
	g := app.NewScreenGroup("/docs", app.SidebarShell("docs", app.NewStaticComponent("DOCS_NAV")))
	g.Screen(app.NewScreen("intro", &stubComp{html: "INTRO"}), nil)
	a.Router.ScreenGroup(g)

	s := renderPath(t, a, "/docs/intro")
	if strings.Count(s, "<main") != 1 {
		t.Fatalf("want 1 <main>:\n%s", s)
	}
	assertSub(t, s, `data-cui-layout-slot="l:site"`, `data-cui-layout-key="g:/docs/:docs"`)
	if strings.Index(s, `data-cui-layout-key="l:site"`) >= strings.Index(s, `data-cui-layout-key="g:/docs/:docs"`) {
		t.Errorf("default layer must wrap group layer:\n%s", s)
	}
}

func TestStandaloneGroupSkipsDefault(t *testing.T) {
	a := app.NewApp("t")
	a.SetDefaultLayout(app.HeaderShell("site", app.NewStaticComponent("SITE")))
	g := app.NewScreenGroup("/admin", app.SidebarShell("admin", app.NewStaticComponent("ADMIN"))).Standalone()
	g.Screen(app.NewScreen("home", &stubComp{html: "H"}), nil)
	a.Router.ScreenGroup(g)

	s := renderPath(t, a, "/admin/home")
	assertNoSub(t, s, "SITE")
	if strings.Count(s, "<main") != 1 {
		t.Fatalf("want 1 <main>:\n%s", s)
	}
	assertSub(t, s, `<main data-cui-layout-slot="g:/admin/:admin"`)
}

func TestInheritedSubgroupLayerIsMarkerOnly(t *testing.T) {
	parent := app.NewScreenGroup("/settings", app.SidebarShell("settings", app.NewStaticComponent("NAV")))
	parent.SubGroup("advanced", nil).Screen(app.NewScreen("security", &stubComp{html: "SEC"}), nil)
	r := app.NewRouter()
	r.ScreenGroup(parent)
	out, err := r.RenderRaw("/settings/advanced/security")
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if strings.Count(s, "NAV") != 1 {
		t.Errorf("inherited layout rendered %d times", strings.Count(s, "NAV"))
	}
	assertSub(t, s, `data-cui-layout-key="g:/settings/advanced/"`, `data-cui-layout-slot="g:/settings/advanced/"`, `data-cui-layout-key="g:/settings/:settings"`)
}

func TestOverrideScreenKeyDiffersFromSibling(t *testing.T) {
	g := app.NewScreenGroup("/shop", app.SidebarShell("shop", app.NewStaticComponent("SHOP")))
	g.Screen(app.NewScreen("browse", &stubComp{html: "B"}), nil)
	g.Screen(app.NewScreen("checkout", &stubComp{html: "C"}), app.BareShell("focus"))
	a := app.NewApp("t")
	a.Router.ScreenGroup(g)
	rm := routeMap(a)
	if !slices.Equal(rm["/shop/browse"].Layouts, []string{"g:/shop/:shop"}) || !slices.Equal(rm["/shop/checkout"].Layouts, []string{"g:/shop/:focus"}) {
		t.Errorf("chains = browse:%v checkout:%v", rm["/shop/browse"].Layouts, rm["/shop/checkout"].Layouts)
	}
}

func TestOverlayScreensHaveNoChain(t *testing.T) {
	a := app.NewApp("t")
	a.SetDefaultLayout(app.BareShell("site"))
	a.RegisterScreen(app.NewDrawer("/cart", &stubComp{html: "CART"}), nil)
	if got := routeMap(a)["/cart"].Layouts; len(got) != 0 {
		t.Errorf("drawer chain = %v, want empty", got)
	}
}

func TestPartialFromSiblingIsBareWithSwapLayer(t *testing.T) {
	a := app.NewApp("t")
	g := app.NewScreenGroup("/docs", app.SidebarShell("docs", app.NewStaticComponent("NAV")))
	g.Screen(app.NewScreen("a", &stubComp{html: "PAGE_A"}), nil)
	g.Screen(app.NewScreen("b", &stubComp{html: "PAGE_B"}), nil)
	a.Router.ScreenGroup(g)

	res, err := a.RenderPartialFromResult(context.Background(), "/docs/b", "/docs/a")
	if err != nil || res.SwapLayer != "g:/docs/:docs" {
		t.Fatalf("SwapLayer=%q err=%v", res.SwapLayer, err)
	}
	assertSub(t, string(res.HTML), "PAGE_B")
	assertNoSub(t, string(res.HTML), "NAV", "data-cui-layout-key")
}

func TestPartialFromRendersOnlyDivergingLayers(t *testing.T) {
	a := app.NewApp("t")
	a.SetDefaultLayout(app.HeaderShell("site", app.NewStaticComponent("SITE")))
	g := app.NewScreenGroup("/docs", app.SidebarShell("docs", app.NewStaticComponent("DOCS_NAV")))
	g.Screen(app.NewScreen("intro", &stubComp{html: "INTRO"}), nil)
	a.Router.ScreenGroup(g)
	a.Register("/about", &stubComp{html: "ABOUT"}, nil)

	res, err := a.RenderPartialFromResult(context.Background(), "/docs/intro", "/about")
	if err != nil || res.SwapLayer != "l:site" {
		t.Fatalf("SwapLayer=%q err=%v", res.SwapLayer, err)
	}
	s := string(res.HTML)
	assertNoSub(t, s, "SITE", "<main")
	assertSub(t, s, "DOCS_NAV", "INTRO", `data-cui-layout-slot="g:/docs/:docs"`)
}

func TestPartialFromUnknownOriginIsBare(t *testing.T) {
	a := app.NewApp("t")
	a.SetDefaultLayout(app.BareShell("site"))
	a.Register("/x", &stubComp{html: "X"}, nil)
	res, err := a.RenderPartialFromResult(context.Background(), "/x", "/nope")
	if err != nil || res.SwapLayer != "" {
		t.Fatalf("SwapLayer=%q err=%v", res.SwapLayer, err)
	}
	assertSub(t, string(res.HTML), "X")
}

func TestPartialFromDisjointChainsIsBare(t *testing.T) {
	a := app.NewApp("t")
	a.Register("/m", &stubComp{html: "M"}, app.BareShell("marketing"))
	a.Register("/app", &stubComp{html: "A"}, app.BareShell("app"))
	res, err := a.RenderPartialFromResult(context.Background(), "/app", "/m")
	if err != nil || res.SwapLayer != "" {
		t.Fatalf("SwapLayer=%q err=%v", res.SwapLayer, err)
	}
	assertNoSub(t, string(res.HTML), "data-cui-layout-key")
}

func TestPreloadOptionValidatesMode(t *testing.T) {
	a := app.NewApp("t")
	a.Register("/p", &stubComp{html: "P"}, nil, app.Preload(app.PreloadHover))
	if got := routeMap(a)["/p"].Preload; got != "hover" {
		t.Errorf("Preload = %q, want hover", got)
	}
	mustPanicLike(t, func() { app.Preload("sometimes") })
}

func TestNoScreenCacheOptionSetsRouteEntry(t *testing.T) {
	a := app.NewApp("t")
	a.Register("/live", &stubComp{html: "L"}, nil, app.NoScreenCache())
	a.Register("/cached", &stubComp{html: "C"}, nil)
	rm := routeMap(a)
	if !rm["/live"].NoScreenCache || rm["/cached"].NoScreenCache {
		t.Fatalf("NoScreenCache = live:%v cached:%v", rm["/live"].NoScreenCache, rm["/cached"].NoScreenCache)
	}
}

func TestLayoutKeyOverridesLayerIdentity(t *testing.T) {
	a := app.NewApp("t")
	a.Register("/en", &stubComp{html: "EN"}, app.BareShell("docs").WithKey("docs-en"))
	a.Register("/es", &stubComp{html: "ES"}, app.BareShell("docs").WithKey("docs-es"))
	for path, wantKey := range map[string]string{"/en": `data-cui-layout-key="l:docs-en"`, "/es": `data-cui-layout-key="l:docs-es"`} {
		assertSub(t, renderPath(t, a, path), wantKey, `data-cui-layout="docs"`, `class="layout-docs"`)
	}
	rm := routeMap(a)
	if !slices.Equal(rm["/en"].Layouts, []string{"l:docs-en"}) || !slices.Equal(rm["/es"].Layouts, []string{"l:docs-es"}) {
		t.Errorf("chains = /en:%v /es:%v", rm["/en"].Layouts, rm["/es"].Layouts)
	}
}

func TestGroupLayerKeyUsesDeclaredKey(t *testing.T) {
	g := app.NewScreenGroup("/es", app.BareShell("docs").WithKey("docs-es"))
	g.Screen(app.NewScreen("x", &stubComp{html: "X"}), nil)
	a := app.NewApp("t")
	a.Router.ScreenGroup(g)
	assertSub(t, renderPath(t, a, "/es/x"), `data-cui-layout-key="g:/es/:docs-es"`, `data-cui-layout="docs"`)
}

func TestAppLayoutsEachOnceByName(t *testing.T) {
	build := func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() }
	shell, items, print := app.NewLayout("shell", app.LayoutSpec{}, build), app.NewLayout("items", app.LayoutSpec{}, build), app.NewLayout("print", app.LayoutSpec{}, build)
	_ = app.NewLayout("unused", app.LayoutSpec{}, build)

	a := app.NewApp("layouts")
	a.SetDefaultLayout(shell)
	a.RegisterScreen(app.NewScreen("/", &stubComp{html: "home"}), nil)
	a.RegisterScreen(app.NewScreen("/print", &stubComp{html: "print"}), print)
	for _, prefix := range []string{"/a", "/b"} {
		g := app.NewScreenGroup(prefix, items)
		g.Screen(app.NewScreen(prefix+"/list", &stubComp{html: "item"}), nil)
		a.Router.ScreenGroup(g)
	}
	var got []string
	for _, l := range a.Layouts() {
		got = append(got, l.Name)
	}
	if !slices.Equal(got, []string{"items", "print", "shell"}) {
		t.Fatalf("Layouts() = %v", got)
	}
}

func TestAppLayoutsVersionMovesOnRegistration(t *testing.T) {
	a := app.NewApp("gen")
	v0 := a.LayoutsVersion()
	a.RegisterScreen(app.NewScreen("/", &stubComp{html: "home"}), nil)
	v1 := a.LayoutsVersion()
	a.SetDefaultLayout(app.NewLayout("shell", app.LayoutSpec{}, func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() }))
	if v1 == v0 || a.LayoutsVersion() == v1 {
		t.Fatalf("version did not move: %d, %d, %d", v0, v1, a.LayoutsVersion())
	}
}

// --- LayoutTree, Outlets, Areas, 404 Outlet & Typed Handles ---

func TestFillResolutionOrderScreenGroupDefault(t *testing.T) {
	build := func(screenFill *fillComp) string {
		a := app.NewApp("t")
		shell, outlets := labShell()
		a.SetDefaultLayout(shell)
		g := app.NewScreenGroup("/inbox", nil)
		g.Fill(outlets.Toolbar, &fillComp{label: "GROUP"})
		inbox := app.NewScreen("/inbox", &stubComp{html: "INBOX"})
		if screenFill != nil {
			inbox.Fill(outlets.Toolbar, screenFill)
		}
		g.Screen(inbox, nil)
		a.Router.ScreenGroup(g)
		return renderPath(t, a, "/inbox")
	}
	s1 := build(&fillComp{label: "SCREEN"})
	assertSub(t, s1, "[SCREEN]")
	assertNoSub(t, s1, "[GROUP]")
	assertSub(t, build(nil), "[GROUP]", "[HELP]")
}

func TestFillFallsThroughErrNoFillToDefault(t *testing.T) {
	a := app.NewApp("t")
	shell, outlets := labShell()
	a.SetDefaultLayout(shell)
	var loaded []string
	a.RegisterScreen(app.NewScreen("/", &stubComp{html: "HOME"}).
		Fill(outlets.Toolbar, &fillComp{label: "DECLINED", loadErr: app.ErrNoFill}).
		Fill(outlets.Aside, &fillComp{label: "ALSO_OUT", loaded: &loaded, loadErr: app.ErrNoFill}), nil)
	assertSub(t, renderPath(t, a, "/"), `<div data-cui-outlet="l:shell#toolbar"></div>`, "[HELP]")
	if !slices.Equal(loaded, []string{"ALSO_OUT"}) {
		t.Errorf("loaded = %v, want [ALSO_OUT]", loaded)
	}
}

func TestFillErrorContainedToOutlet(t *testing.T) {
	for _, tc := range []struct {
		name string
		fill func() component.Component
		want string
	}{
		{"load error", func() component.Component { return &boomLoad{} }, "[HELP]"},
		{"render panic", func() component.Component { return &boomRender{} }, "[HELP]"},
		{"ErrorBoundary fill", func() component.Component { return &boomBoundary{} }, "[BOUNDARY-FALLBACK]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := app.NewApp("t")
			shell, outlets := labShell()
			a.SetDefaultLayout(shell)
			a.RegisterScreen(app.NewScreen("/", &stubComp{html: "HOME"}).Fill(outlets.Aside, tc.fill()), nil)
			logs := captureSlog(t)
			res, err := a.RenderPageResult(context.Background(), "/")
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if res.NotFoundOutlet {
				t.Error("contained failure must not set NotFoundOutlet")
			}
			html := string(res.HTML)
			assertSub(t, html, "HOME", tc.want)
			assertSub(t, logs.String(), "app: fill failed; outlet degraded to fallback")
			assertNoHostileEcho(t, html, logs.String())
		})
	}
}

func TestTreeLayoutMarkers(t *testing.T) {
	a := app.NewApp("t")
	shell, _ := labShell()
	a.SetDefaultLayout(shell)
	a.RegisterScreen(app.NewScreen("/", &stubComp{html: "HOME"}), nil)
	s := renderPath(t, a, "/")
	if strings.Count(s, "<main") != 1 {
		t.Fatalf("want 1 <main>:\n%s", s)
	}
	assertSub(t, s, `<main data-cui-layout-slot="l:shell"`, `data-cui-outlet="l:shell#toolbar"`, `data-cui-outlet="l:shell#aside"`, `data-cui-area="l:shell~crumbs"`, "crumbs:/")
}

func TestAreaLoadingTemplateRidesBesideCell(t *testing.T) {
	withLoading := app.NewLayout("shell", app.LayoutSpec{
		Areas: []app.AreaSpec{{Name: "crumbs", Loading: &app.Loading{Show: &stubComp{html: "TRAIL-SKELETON"}, After: 150 * time.Millisecond}}},
	}, func(ctx context.Context, l *app.LayoutTree) render.HTML {
		return render.Join(l.RouteArea("crumbs", func(ctx context.Context, m app.Match) render.HTML { return render.Text("crumbs:" + m.Path()) }), l.Primary())
	})
	renderShell := func(shell *app.Layout) string {
		a := app.NewApp("t")
		a.SetDefaultLayout(shell)
		a.RegisterScreen(app.NewScreen("/", &stubComp{html: "HOME"}), nil)
		return renderPath(t, a, "/")
	}
	tpl := `<template data-cui-after="150" data-cui-loading="l:shell~crumbs" data-cui-min="0">TRAIL-SKELETON</template>`
	s := renderShell(withLoading)
	assertSub(t, s, tpl)
	if strings.Index(s, tpl) < strings.Index(s, `data-cui-area="l:shell~crumbs"`) {
		t.Errorf("loading template must follow area cell:\n%s", s)
	}
	plain, _ := labShell()
	assertNoSub(t, renderShell(plain), "data-cui-loading")
}

func TestInlineAreaRendersASpan(t *testing.T) {
	shell := app.NewLayout("shell", app.LayoutSpec{
		Areas: []app.AreaSpec{{Name: "count", Inline: true}, {Name: "crumbs"}},
	}, func(ctx context.Context, l *app.LayoutTree) render.HTML {
		return render.Join(
			l.RouteArea("count", func(context.Context, app.Match) render.HTML { return render.Text("12") }),
			l.RouteArea("crumbs", func(context.Context, app.Match) render.HTML { return render.Text("trail") }),
			l.Primary(),
		)
	})
	a := app.NewApp("t")
	a.SetDefaultLayout(shell)
	a.RegisterScreen(app.NewScreen("/", &stubComp{html: "HOME"}), nil)
	assertSub(t, renderPath(t, a, "/"), `<span data-cui-area="l:shell~count">12</span>`, `<div data-cui-area="l:shell~crumbs">trail</div>`)
}

func TestPartialFromResultExportsKeptLayerFills(t *testing.T) {
	a := app.NewApp("t")
	shell, outlets := labShell()
	a.SetDefaultLayout(shell)
	a.RegisterScreen(app.NewScreen("/inbox/1", &stubComp{html: "MSG"}).Fill(outlets.Toolbar, &fillComp{label: "ACTIONS"}), nil)
	a.RegisterScreen(app.NewScreen("/settings", &stubComp{html: "SET"}), nil)

	res, err := a.RenderPartialFromResult(context.Background(), "/inbox/1", "/settings")
	if err != nil || res.SwapLayer != "l:shell" {
		t.Fatalf("SwapLayer=%q err=%v", res.SwapLayer, err)
	}
	fills := map[string]string{}
	for _, f := range res.Fills {
		fills[f.Addr] = string(f.HTML)
	}
	for _, want := range []string{"l:shell#toolbar", "l:shell#aside", "l:shell~crumbs"} {
		if _, ok := fills[want]; !ok {
			t.Errorf("missing fill %q in %v", want, fills)
		}
	}
	assertNoSub(t, string(res.HTML), "data-cui-outlet")
	assertSub(t, fills["l:shell~crumbs"], "crumbs:/inbox/1")
}

func nfShell() (*app.Layout, *app.Outlet) {
	gone := app.NewOutlet("gone", app.OutletOptions{Fallback: app.FallbackNotFound})
	aside := app.NewOutlet("aside", app.OutletOptions{Default: &fillComp{label: "HELP"}})
	return app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{gone, aside}},
		func(ctx context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(render.Text("HEADER "), l.Place(gone), l.Primary(), l.Place(aside))
		}), gone
}

func TestNotFoundOutletOutcome(t *testing.T) {
	renderNF := func(fill component.Component) app.RenderResult {
		a := app.NewApp("t")
		shell, gone := nfShell()
		a.SetDefaultLayout(shell)
		s := app.NewScreen("/x", &stubComp{html: "SCREEN-BODY"}).WithTitle("Screen title")
		if fill != nil {
			s = s.Fill(gone, fill)
		}
		a.RegisterScreen(s, nil)
		res, err := a.RenderPageResult(context.Background(), "/x")
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	t.Run("unfilled", func(t *testing.T) {
		res := renderNF(nil)
		if !res.NotFoundOutlet || res.Title != "Page not found" {
			t.Fatalf("res = NotFound:%v Title:%q", res.NotFoundOutlet, res.Title)
		}
		s := string(res.HTML)
		assertSub(t, s, "404: Page not found", "[HELP]", `<div data-cui-outlet="l:shell#gone"></div>`, "<title>Page not found — t</title>")
		assertNoSub(t, s, "SCREEN-BODY")
	})
	t.Run("declining fill", func(t *testing.T) {
		res := renderNF(&fillComp{label: "DECLINED", loadErr: app.ErrNoFill})
		if !res.NotFoundOutlet {
			t.Fatal("expected NotFoundOutlet")
		}
		assertSub(t, string(res.HTML), "404: Page not found")
	})
	t.Run("contained failure", func(t *testing.T) {
		res := renderNF(&fillComp{label: "BROKEN", loadErr: errNFBoom})
		if res.NotFoundOutlet {
			t.Error("contained failure must not set NotFoundOutlet")
		}
		assertSub(t, string(res.HTML), "SCREEN-BODY")
	})
}

func TestValidateRefusesNotFoundWithDefault(t *testing.T) {
	assertPanicSub(t, func() {
		app.NewLayout("shell", app.LayoutSpec{
			Outlets: []*app.Outlet{app.NewOutlet("gone", app.OutletOptions{Default: &fillComp{label: "D"}, Fallback: app.FallbackNotFound})},
		}, func(ctx context.Context, l *app.LayoutTree) render.HTML { return l.Primary() })
	}, "shell", "gone")
}

func TestOutlet404PartRequestIsWholePageReset(t *testing.T) {
	a := app.NewApp("t")
	slow := app.NewOutlet("slow", app.OutletOptions{Deferred: true, Fallback: app.FallbackNotFound, Loading: &app.Loading{Show: &fillComp{label: "LOADING"}}})
	a.SetDefaultLayout(app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{slow}},
		func(ctx context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(l.Place(slow), l.Primary())
		}))
	a.RegisterScreen(app.NewScreen("/gone", &stubComp{html: "GONE"}), nil)
	a.RegisterScreen(app.NewScreen("/ok", &stubComp{html: "OK"}).Fill(slow, &fillComp{label: "SLOW"}), nil)

	if _, out := a.RenderPartResult(context.Background(), "/gone", "l:shell#slow"); out != app.PartReset {
		t.Errorf("gone outcome = %v, want PartReset", out)
	}
	fill, out := a.RenderPartResult(context.Background(), "/ok", "l:shell#slow")
	if out != app.PartApplied {
		t.Errorf("ok outcome = %v, want PartApplied", out)
	}
	assertSub(t, string(fill.HTML), "[SLOW]")
}

func TestMistypedOutletDoesNotCompile(t *testing.T) {
	out, err := exec.Command("go", "vet", "-tags", "mistakes", ".").CombinedOutput()
	if err == nil {
		t.Fatal("go vet -tags mistakes succeeded unexpectedly")
	}
	assertSub(t, string(out), `cannot use "tolbar"`)
}

func TestNewLayoutRefusesSharedHandle(t *testing.T) {
	shared := app.NewOutlet("toolbar")
	build := func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() }
	_ = app.NewLayout("first", app.LayoutSpec{Outlets: []*app.Outlet{shared}}, build)
	assertPanicSub(t, func() { app.NewLayout("second", app.LayoutSpec{Outlets: []*app.Outlet{shared}}, build) }, "second", "first", "toolbar")
}

func TestValidateRefusesBadName(t *testing.T) {
	for _, name := range []string{"", "tool bar", "tool#bar", "tool~bar", "tool/bar"} {
		assertPanicSub(t, func() { app.NewOutlet(name) }, name)
	}
	assertPanicSub(t, func() {
		app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{app.NewOutlet("toolbar"), app.NewOutlet("toolbar")}},
			func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() })
	}, "shell", "toolbar")
	if o := app.NewOutlet("tool-bar_2"); o.Name() != "tool-bar_2" {
		t.Errorf("valid name = %q", o.Name())
	}
}

func TestValidateRefusesFillForLayoutNotInChain(t *testing.T) {
	build := func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() }
	t.Run("layout not in chain", func(t *testing.T) {
		tb := app.NewOutlet("toolbar")
		_ = app.NewLayout("shell-b", app.LayoutSpec{Outlets: []*app.Outlet{tb}}, build)
		a := app.NewApp("t")
		a.SetDefaultLayout(app.NewLayout("shell-a", app.LayoutSpec{}, build))
		a.RegisterScreen(app.NewScreen("/x", app.NewStaticComponent("X")).Fill(tb, app.NewStaticComponent("NEVER")), nil)
		assertPanicSub(t, func() { _, _ = a.RenderPageResult(context.Background(), "/x") }, "shell-b", "toolbar")
	})
	t.Run("ownerless handle", func(t *testing.T) {
		ghost := app.NewOutlet("ghost")
		a := app.NewApp("t")
		a.SetDefaultLayout(app.NewLayout("shell", app.LayoutSpec{}, build))
		a.RegisterScreen(app.NewScreen("/x", app.NewStaticComponent("X")).Fill(ghost, app.NewStaticComponent("NEVER")), nil)
		assertPanicSub(t, func() { _, _ = a.RenderPageResult(context.Background(), "/x") }, "ghost", "no layout declares")
	})
	t.Run("in-chain control", func(t *testing.T) {
		tb := app.NewOutlet("toolbar")
		a := app.NewApp("t")
		a.SetDefaultLayout(app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{tb}},
			func(_ context.Context, l *app.LayoutTree) render.HTML { return render.Join(l.Place(tb), l.Primary()) }))
		a.RegisterScreen(app.NewScreen("/x", app.NewStaticComponent("X")).Fill(tb, app.NewStaticComponent("OK")), nil)
		assertSub(t, renderPath(t, a, "/x"), "OK")
	})
}

func TestInventoryRefusesDuplicateOutletMarker(t *testing.T) {
	for _, tc := range []struct {
		name  string
		build func(*app.Outlet) app.LayoutFunc
	}{
		{"place twice", func(o *app.Outlet) app.LayoutFunc {
			return func(_ context.Context, l *app.LayoutTree) render.HTML {
				return render.Join(l.Place(o), l.Primary(), l.Place(o))
			}
		}},
		{"copied markup", func(o *app.Outlet) app.LayoutFunc {
			return func(_ context.Context, l *app.LayoutTree) render.HTML {
				c := l.Place(o)
				return render.Join(c, l.Primary(), c)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := app.NewOutlet("toolbar")
			a := app.NewApp("t")
			a.SetDefaultLayout(app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{o}}, tc.build(o)))
			a.RegisterScreen(app.NewScreen("/", app.NewStaticComponent("HOME")).Fill(o, app.NewStaticComponent("TB")), nil)
			_, err := a.RenderPageResult(context.Background(), "/")
			if err == nil {
				t.Fatal("expected error")
			}
			assertSub(t, err.Error(), "shell", "toolbar", "2 times")
		})
	}
}

func TestInventoryRefusesMainFromBuild(t *testing.T) {
	ownMain := render.HTML("<main id='not-the-slot'>BAD</main>")
	plain := func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() }
	withMain := func(_ context.Context, l *app.LayoutTree) render.HTML { return render.Join(l.Primary(), ownMain) }
	newApp := func(outer, inner app.LayoutFunc) *app.App {
		a := app.NewApp("t")
		a.SetDefaultLayout(app.NewLayout("shell", app.LayoutSpec{}, outer))
		g := app.NewScreenGroup("/g", app.NewLayout("inner", app.LayoutSpec{}, inner))
		g.Screen(app.NewScreen("/g/x", app.NewStaticComponent("X")), nil)
		a.Router.ScreenGroup(g)
		return a
	}
	t.Run("outer", func(t *testing.T) {
		_, err := newApp(withMain, plain).RenderPageResult(context.Background(), "/g/x")
		if err == nil {
			t.Fatal("expected error")
		}
		assertSub(t, err.Error(), "shell", "<main")
	})
	t.Run("inner", func(t *testing.T) {
		_, err := newApp(plain, withMain).RenderPageResult(context.Background(), "/g/x")
		if err == nil {
			t.Fatal("expected error")
		}
		assertSub(t, err.Error(), "inner", "<main")
	})
	t.Run("control", func(t *testing.T) {
		if n := strings.Count(renderPath(t, newApp(plain, plain), "/g/x"), "<main"); n != 1 {
			t.Errorf("got %d <main>, want 1", n)
		}
	})
}

// --- Ownstyle scoping & kind checks ---

func TestWithThemeChecksOwnedSheets(t *testing.T) {
	registry.IsolateForTest(t)
	ownstyle.Must("apptest-bp", ownstyle.KindScoped, "@media (--above-md) { :scope { gap: 1px; } }\n")
	if got := panicOf(func() { app.NewApp("t").WithTheme(style.DefaultTheme()) }); got != "" {
		t.Fatalf("default theme panicked: %s", got)
	}
	theme := style.DefaultTheme()
	theme.Breakpoints.MD.Name = "tablet"
	assertSub(t, panicOf(func() { app.NewApp("t").WithTheme(theme) }), "apptest-bp", "--above-md")
}

func TestLayoutStyleStampsLayoutRoot(t *testing.T) {
	a := app.NewApp("t")
	l := app.NewLayout("review", app.LayoutSpec{Style: reviewStyle}, func(_ context.Context, lt *app.LayoutTree) render.HTML { return lt.Primary() })
	a.RegisterScreen(app.NewScreen("/r", &stubComp{html: "R"}), l)
	if !regexp.MustCompile(`<div class="layout-review"[^>]* data-cui-scope="apptest-review"`).MatchString(renderPath(t, a, "/r")) {
		t.Fatal("layout root missing scope")
	}
}

func TestScreenStyleWrapsContentInOneDiv(t *testing.T) {
	a := app.NewApp("t")
	shell, _ := labShell()
	a.SetDefaultLayout(shell)
	a.RegisterScreen(app.NewScreen("/b", &stubComp{html: "BOARD"}).WithStyle(boardStyle), nil)
	got := renderPath(t, a, "/b")
	assertSub(t, got, `<div data-cui-scope="apptest-board">BOARD</div>`)
	if strings.Count(got, "data-cui-scope=") != 1 || regexp.MustCompile(`<(main|div class="layout-content")[^>]*data-cui-scope`).MatchString(got) {
		t.Fatalf("bad scope placement:\n%s", got)
	}
}

func TestScreenStyleGoesOnTheArticle(t *testing.T) {
	a := app.NewApp("t")
	shell, _ := labShell()
	a.SetDefaultLayout(shell)
	story := app.NewScreen("/a", &stubComp{html: "STORY"}).WithStyle(boardStyle)
	app.AsArticle()(story)
	a.RegisterScreen(story, nil)
	assertSub(t, renderPath(t, a, "/a"), `<article data-cui-scope="apptest-board">STORY</article>`)
}

func TestScreenWithoutStyleIsNotWrapped(t *testing.T) {
	a := app.NewApp("t")
	shell, _ := labShell()
	a.SetDefaultLayout(shell)
	a.RegisterScreen(app.NewScreen("/p", &stubComp{html: "PLAIN"}), nil)
	assertNoSub(t, renderPath(t, a, "/p"), "data-cui-scope", "<div>PLAIN</div>")
}

func TestFillsSitOutsideTheScreenWrapper(t *testing.T) {
	a := app.NewApp("t")
	shell, outlets := labShell()
	a.SetDefaultLayout(shell)
	a.RegisterScreen(app.NewScreen("/f", &stubComp{html: "MAIN"}).WithStyle(boardStyle).Fill(outlets.Toolbar, &fillComp{label: "TOOLS"}), nil)
	got := renderPath(t, a, "/f")
	m := regexp.MustCompile(`<div data-cui-scope="apptest-board">(.*?)</div>`).FindStringSubmatch(got)
	if m == nil || m[1] != "MAIN" {
		t.Fatalf("screen wrapper mismatch: %v\n%s", m, got)
	}
	assertSub(t, got, "[TOOLS]")
}

func TestOwnerKindChecksPanic(t *testing.T) {
	build := func(_ context.Context, lt *app.LayoutTree) render.HTML { return lt.Primary() }
	for _, c := range []struct {
		name, want string
		fn         func()
	}{
		{"layout app style", `app: layout "x" Style: the app style covers every page`, func() { app.NewLayout("x", app.LayoutSpec{Style: appStyle}, build) }},
		{"screen app style", `app: screen "/s" WithStyle: the app style covers every page`, func() { app.NewScreen("/s", &stubComp{}).WithStyle(appStyle) }},
		{"app scoped style", `app: App.WithStyle: "apptest-review" is a scoped style`, func() { app.NewApp("t").WithStyle(reviewStyle) }},
		{"screen nil style", `app: screen "/s" WithStyle: nil style`, func() { app.NewScreen("/s", &stubComp{}).WithStyle(nil) }},
		{"app empty handle", `app: App.WithStyle: the style handle holds no sheet`, func() { app.NewApp("t").WithStyle(ownedHandle{}) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := panicOf(c.fn); !strings.HasPrefix(got, c.want) {
				t.Fatalf("panic = %q, want prefix %q", got, c.want)
			}
		})
	}
	if got := panicOf(func() { app.NewApp("t").WithStyle(appStyle) }); got != "" {
		t.Fatalf("app style panicked: %s", got)
	}
}

// --- Parallel parts, guard reads, error title, inventory escape & llmmd resolver ---

func partsApp(t *testing.T) (*app.App, *app.Layout, *int, *int, *int) {
	t.Helper()
	var screenLoads, toolbarLoads, asideLoads int
	a := app.NewApp("t")
	toolbar := app.NewOutlet("toolbar")
	aside := app.NewOutlet("aside", app.OutletOptions{
		Default:  &fillComp{label: "HELP"},
		Deferred: true,
		Loading:  &app.Loading{Show: app.LoadingComponent(render.Text("LOADING-ASIDE"))},
	})
	shell := app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{toolbar, aside}},
		func(_ context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(l.Place(toolbar), l.Primary(), l.Place(aside))
		})
	a.SetDefaultLayout(shell)
	a.RegisterScreen(app.NewScreen("/", &loadCounter{label: "SCREEN", loads: &screenLoads}).
		Fill(toolbar, &loadCounter{label: "TOOLBAR", loads: &toolbarLoads}).
		Fill(aside, &loadCounter{label: "ASIDE", loads: &asideLoads}), nil)
	a.RegisterScreen(app.NewScreen("/other", &loadCounter{label: "OTHER", loads: &screenLoads}).
		Fill(toolbar, &loadCounter{label: "TOOLBAR2", loads: &toolbarLoads}).
		Fill(aside, &loadCounter{label: "ASIDE2", loads: &asideLoads}), nil)
	return a, shell, &screenLoads, &toolbarLoads, &asideLoads
}

func TestPageRequestSkipsDeferredLoaders(t *testing.T) {
	a, _, screenLoads, toolbarLoads, asideLoads := partsApp(t)
	res, err := a.RenderPartialFromResultDefer(store.WithValues(context.Background()), "/other", "/")
	if err != nil {
		t.Fatal(err)
	}
	if *toolbarLoads != 1 || *asideLoads != 0 || *screenLoads != 1 {
		t.Errorf("loads screen=%d toolbar=%d aside=%d", *screenLoads, *toolbarLoads, *asideLoads)
	}
	var aside string
	for _, f := range res.Fills {
		if f.Addr == "l:shell#aside" {
			aside = string(f.HTML)
		}
	}
	assertSub(t, aside, "LOADING-ASIDE")
}

func TestFirstLoadCarriesDeferredRegions(t *testing.T) {
	a, _, _, _, asideLoads := partsApp(t)
	res, err := a.RenderPageResult(store.WithValues(context.Background()), "/")
	if err != nil {
		t.Fatal(err)
	}
	if *asideLoads != 1 {
		t.Errorf("asideLoads = %d, want 1", *asideLoads)
	}
	assertSub(t, outletCell(t, string(res.HTML), "l:shell#aside"), "[ASIDE]")
	assertNoSub(t, string(res.HTML), "LOADING-ASIDE</div>")
}

func TestDeferredOutletWhoseScreenFillDeclines(t *testing.T) {
	var screenLoads, asideLoads int
	a := app.NewApp("t")
	aside := app.NewOutlet("aside", app.OutletOptions{Default: &fillComp{label: "HELP"}, Deferred: true})
	a.SetDefaultLayout(app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{aside}},
		func(_ context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(l.Primary(), l.Place(aside))
		}))
	a.RegisterScreen(app.NewScreen("/", &loadCounter{label: "SCREEN", loads: &screenLoads}).
		Fill(aside, &loadCounter{label: "DECLINED", loads: &asideLoads, decline: true}), nil)

	if got := routeMap(a)["/"].Deferred; !slices.Equal(got, []string{"l:shell#aside"}) {
		t.Fatalf("Deferred = %v", got)
	}
	fill, out := a.RenderPartResult(store.WithValues(context.Background()), "/", "l:shell#aside")
	if out != app.PartApplied {
		t.Fatalf("outcome = %v, want PartApplied", out)
	}
	assertSub(t, string(fill.HTML), "[HELP]")
}

func TestPartRequestRunsOnlyItsFill(t *testing.T) {
	a, _, screenLoads, toolbarLoads, asideLoads := partsApp(t)
	ctx := store.WithValues(context.Background())
	fill, out := a.RenderPartResult(ctx, "/", "l:shell#aside")
	if out != app.PartApplied {
		t.Fatalf("outcome = %v", out)
	}
	assertSub(t, string(fill.HTML), "[ASIDE]")
	if *screenLoads != 0 || *toolbarLoads != 0 || *asideLoads != 1 {
		t.Errorf("loads screen=%d toolbar=%d aside=%d", *screenLoads, *toolbarLoads, *asideLoads)
	}
	for _, tc := range [][2]string{{"/", "l:shell#toolbar"}, {"/nope", "l:shell#aside"}, {"/", "forged#addr"}} {
		if _, out := a.RenderPartResult(ctx, tc[0], tc[1]); out != app.PartReset {
			t.Errorf("(%s, %s) outcome = %v, want PartReset", tc[0], tc[1], out)
		}
	}
}

func TestPartPolicyRedirectIsReset(t *testing.T) {
	a := app.NewApp("t")
	aside := app.NewOutlet("aside", app.OutletOptions{Deferred: true})
	a.SetDefaultLayout(app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{aside}},
		func(_ context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(l.Primary(), l.Place(aside))
		}))
	a.RegisterScreen(app.NewScreen("/", &stubComp{html: "HOME"}).Fill(aside, &fillComp{label: "ASIDE"}), nil)
	a.RegisterScreen(app.NewScreen("/guard", &stubComp{html: "GUARD"}).
		WithPolicy(app.PolicyFunc(func(context.Context) app.Decision { return app.Decision{Kind: app.DecisionRedirect, URL: "/"} })).
		Fill(aside, &fillComp{label: "NEVER"}), nil)
	if _, out := a.RenderPartResult(store.WithValues(context.Background()), "/guard", "l:shell#aside"); out != app.PartReset {
		t.Errorf("outcome = %v, want PartReset", out)
	}
}

func TestRoutesOmitDeferredWhenEmpty(t *testing.T) {
	a, _, _, _, _ := partsApp(t)
	if len(routeMap(a)["/"].Deferred) != 1 {
		t.Errorf("route / deferred missing")
	}
	plain := app.NewApp("p")
	plain.SetDefaultLayout(app.NewLayout("shell", app.LayoutSpec{}, func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() }))
	plain.RegisterScreen(app.NewScreen("/", &stubComp{html: "X"}), nil)
	for _, e := range plain.Routes() {
		if e.Deferred != nil {
			t.Errorf("route %s deferred = %v, want nil", e.Path, e.Deferred)
		}
	}
}

func guardReadApp(chain app.Policy) (*app.App, *int, *int) {
	var loads, guardRuns int
	a := app.NewApp("t")
	row := app.NewKey[string]("row")
	aside := app.NewOutlet("aside", app.OutletOptions{
		Default:  &fillComp{label: "HELP"},
		Deferred: true,
		Policy: app.PolicyFunc(func(ctx context.Context) app.Decision {
			guardRuns++
			_, _ = row.Get(ctx)
			return app.Decision{Kind: app.DecisionAllow}
		}),
	})
	a.SetDefaultLayout(app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{aside}},
		func(_ context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(l.Primary(), l.Place(aside))
		}))
	scr := app.NewScreen("/r", &loadCounter{label: "R", loads: &loads}).
		Resolve(row.From(func(context.Context) (string, error) { return "", app.ErrNotFound }))
	if chain != nil {
		scr = scr.WithPolicy(chain)
	}
	a.RegisterScreen(scr, nil)
	return a, &loads, &guardRuns
}

func TestPartResetsOnGuardReadFail(t *testing.T) {
	a, _, _ := guardReadApp(nil)
	if _, err := a.RenderPageResult(context.Background(), "/r"); !errors.Is(err, app.ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	if _, out := a.RenderPartResult(context.Background(), "/r", "l:shell#aside"); out != app.PartReset {
		t.Errorf("outcome = %d, want PartReset", out)
	}
}

func TestGuardReadFailSkipsLoad(t *testing.T) {
	a, loads, _ := guardReadApp(nil)
	if _, err := a.RenderPageResult(context.Background(), "/r"); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("page err = %v", err)
	}
	if _, err := a.RenderPartialResult(context.Background(), "/r"); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("partial err = %v", err)
	}
	if *loads != 0 {
		t.Errorf("loads = %d, want 0", *loads)
	}
}

func TestLLMMDGuardReadIsNoPage(t *testing.T) {
	a, _, _ := guardReadApp(nil)
	if res, ok := app.ScreenLLMMDForPath(context.Background(), a, "/r"); ok {
		t.Errorf("llm.md served for 404 page:\n%s", res.MD)
	}
}

func TestChainRefusalSkipsRegionGuards(t *testing.T) {
	for _, d := range []app.Decision{
		{Kind: app.DecisionBlock, Status: http.StatusForbidden},
		{Kind: app.DecisionRedirect, URL: "/login"},
	} {
		a, _, guardRuns := guardReadApp(app.PolicyFunc(func(context.Context) app.Decision { return d }))
		res, err := a.RenderPageResult(context.Background(), "/r")
		if err != nil || res.Kind != d.Kind || *guardRuns != 0 {
			t.Errorf("d=%+v: res=%+v err=%v guardRuns=%d", d, res, err, *guardRuns)
		}
	}
}

func TestErrorPartialCarriesErrorTitle(t *testing.T) {
	a := app.NewApp("Luna")
	a.Register("/", plainBody{}, nil)
	a.RegisterScreen(app.NewScreen("/billing", plainBody{}).WithTitle("Billing"), nil)
	res, err := a.RenderErrorFromResult(context.Background(), "/billing", "/", plainBody{})
	if err != nil || res.Title != "Something went wrong" {
		t.Fatalf("Title=%q err=%v", res.Title, err)
	}
}

func TestParamGroupKeyWithMarkupCharsRenders(t *testing.T) {
	a := paramKeyApp(t)
	for _, slug := range []string{"o'neil", "r&d", `x"y`, "a<b"} {
		s := renderPath(t, a, "/projects/"+slug)
		if !strings.Contains(s, "P["+slug+"]") && !strings.Contains(s, "P[") {
			t.Fatalf("/projects/%s missing body:\n%s", slug, s)
		}
	}
}

type slugScreen struct {
	key  *app.Key[string]
	slug string
}

func (s *slugScreen) SetParams(map[string]string) {}
func (s *slugScreen) Load(ctx context.Context) error {
	v, err := s.key.Get(ctx)
	s.slug = v
	return err
}
func (s *slugScreen) Render() render.HTML { return render.Text("ARTICLE[" + s.slug + "]") }

func TestLLMMDForPathRunsResolvers(t *testing.T) {
	a := app.NewApp("t")
	slug := app.NewKey[string]("slug")
	a.RegisterScreen(app.NewScreen("/d/{slug}", &slugScreen{key: slug}).
		Resolve(slug.From(func(ctx context.Context) (string, error) {
			m, _ := app.MatchFromContext(ctx)
			if m.Param("slug") == "missing" {
				return "", fmt.Errorf("no doc: %w", app.ErrNotFound)
			}
			return m.Param("slug"), nil
		})), nil)
	if res, ok := app.ScreenLLMMDForPath(context.Background(), a, "/d/hello"); !ok || !strings.Contains(res.MD, "ARTICLE[hello]") {
		t.Errorf("/d/hello ok=%v md=%s", ok, res.MD)
	}
	if _, ok := app.ScreenLLMMDForPath(context.Background(), a, "/d/missing"); ok {
		t.Error("/d/missing should not resolve")
	}
}
