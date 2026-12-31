package app_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os/exec"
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

type nfBody struct {
	loadErr error
	boom    bool
}

func (b *nfBody) Load(context.Context) error         { return b.loadErr }
func (b *nfBody) ScreenTitle(context.Context) string { return "Lost" }
func (b *nfBody) Render() render.HTML {
	if b.boom {
		panic("nf body boom")
	}
	return render.Text("CUSTOM-404")
}

func nfApp(body component.Component) *app.App {
	a := app.NewApp("t")
	shell, gone := nfShell()
	a.SetDefaultLayout(shell)
	if body != nil {
		a.WithNotFoundBody(body)
	}
	a.RegisterScreen(app.NewScreen("/x", &stubComp{html: "SCREEN-BODY"}).WithTitle("Screen title"), nil)
	a.RegisterScreen(app.NewScreen("/y", &stubComp{html: "Y"}).Fill(gone, &fillComp{label: "HERE"}), nil)
	return a
}

func TestNotFoundOutletOnPartialNavigation(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		body        component.Component
		title, text string
	}{
		{nil, "Page not found", "404: Page not found"},
		{&nfBody{}, "Lost", "CUSTOM-404"},
	} {
		res, err := nfApp(tc.body).RenderPartialFromResult(ctx, "/x", "/y?tab=1")
		if err != nil || !res.NotFoundOutlet || res.Title != tc.title || res.SwapLayer != "l:shell" {
			t.Fatalf("partial = NotFound:%v Title:%q SwapLayer:%q err:%v", res.NotFoundOutlet, res.Title, res.SwapLayer, err)
		}
		assertSub(t, string(res.HTML), tc.text)
		assertNoSub(t, string(res.HTML), "SCREEN-BODY")
		fills := map[string]string{}
		for _, f := range res.Fills {
			fills[f.Addr] = string(f.HTML)
		}
		if fills["l:shell#aside"] != "[HELP]" || fills["l:shell#gone"] != "" {
			t.Errorf("fills = %v", fills)
		}
	}
}

func TestNotFoundBodyFailureNamesThePath(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		body component.Component
		want string
	}{
		{&nfBody{loadErr: errNFBoom}, `app: not-found body load failed for "/x": `},
		{&nfBody{boom: true}, `app: not-found body render error for "/x": `},
	} {
		a := nfApp(tc.body)
		if _, err := a.RenderPageResult(ctx, "/x"); err == nil || !strings.HasPrefix(err.Error(), tc.want) {
			t.Errorf("full page error = %v, want prefix %q", err, tc.want)
		}
		if _, err := a.RenderPartialFromResult(ctx, "/x", "/y"); err == nil || !strings.HasPrefix(err.Error(), tc.want) {
			t.Errorf("partial error = %v, want prefix %q", err, tc.want)
		}
	}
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
