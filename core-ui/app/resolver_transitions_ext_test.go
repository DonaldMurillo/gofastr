package app_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// --- Shared external test types ---

type stubComp struct{ html render.HTML }

func (s *stubComp) Render() render.HTML { return s.html }

var _ component.Component = (*stubComp)(nil)

type paramScreen struct{ slug string }

func (s *paramScreen) SetParams(m map[string]string) { s.slug = m["project"] }
func (s *paramScreen) Render() render.HTML           { return render.Text("P[" + s.slug + "]") }

func paramKeyApp(t *testing.T) *app.App {
	t.Helper()
	return paramSegmentApp(t, "{project}")
}

func paramSegmentApp(t *testing.T, segment string) *app.App {
	t.Helper()
	a := app.NewApp("t")
	plain := func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() }
	a.SetDefaultLayout(app.NewLayout("shell", app.LayoutSpec{}, plain))
	prefix := "/projects/" + segment
	g := app.NewScreenGroup(prefix, app.NewLayout("project", app.LayoutSpec{}, plain))
	g.Screen(app.NewScreen(prefix, &paramScreen{}), nil)
	g.Screen(app.NewScreen("issues/{n}", &paramScreen{}), nil)
	a.Router.ScreenGroup(g)
	return a
}

// --- Parametric group keys & render path ---

func TestParamGroupLayerKeyedByResolvedValue(t *testing.T) {
	a := paramKeyApp(t)
	assertSub(t, renderPath(t, a, "/projects/billing"), `data-cui-layout-key="g:/projects/billing/:project"`)
	rm := routeMap(a)
	if !slices.Equal(rm["/projects/:project"].Layouts, []string{"l:shell", "g:/projects/{project}/:project"}) {
		t.Errorf("manifest layouts = %v", rm["/projects/:project"].Layouts)
	}
	if same, err := a.RenderPartialFromResult(context.Background(), "/projects/billing/issues/42", "/projects/billing"); err != nil || same.SwapLayer != "g:/projects/billing/:project" {
		t.Fatalf("same project SwapLayer=%q err=%v", same.SwapLayer, err)
	}
	cross, err := a.RenderPartialFromResult(context.Background(), "/projects/search", "/projects/billing")
	if err != nil || cross.SwapLayer != "l:shell" {
		t.Fatalf("cross project SwapLayer=%q err=%v", cross.SwapLayer, err)
	}
	assertSub(t, string(cross.HTML), `data-cui-layout-key="g:/projects/search/:project"`)
}

func TestTypedGroupKeysFollowParams(t *testing.T) {
	for _, seg := range []string{"{project:int}", ":project:int"} {
		t.Run(seg, func(t *testing.T) {
			a := paramSegmentApp(t, seg)
			ctx := context.Background()
			if same, err := a.RenderPartialFromResult(ctx, "/projects/1/issues/42", "/projects/1"); err != nil || same.SwapLayer != "g:/projects/1/:project" {
				t.Errorf("same SwapLayer=%q err=%v", same.SwapLayer, err)
			}
			cross, err := a.RenderPartialFromResult(ctx, "/projects/2/issues/42", "/projects/1/issues/42")
			if err != nil || cross.SwapLayer != "l:shell" {
				t.Errorf("cross SwapLayer=%q err=%v", cross.SwapLayer, err)
			}
			assertSub(t, string(cross.HTML), `data-cui-layout-key="g:/projects/2/:project"`)
		})
	}
}

func TestHandleResolvesInsideGroup(t *testing.T) {
	toc := app.NewOutlet("toc")
	a := app.NewApp("t")
	a.SetDefaultLayout(app.NewLayout("shell", app.LayoutSpec{}, func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() }))
	docs := app.NewLayout("docs", app.LayoutSpec{Outlets: []*app.Outlet{toc}},
		func(_ context.Context, l *app.LayoutTree) render.HTML { return render.Join(l.Place(toc), l.Primary()) })
	g := app.NewScreenGroup("/help", docs)
	g.Screen(app.NewScreen("/help/x", app.NewStaticComponent("X")).Fill(toc, app.NewStaticComponent("TOC-FILL")), nil)
	a.Router.ScreenGroup(g)

	assertSub(t, renderPath(t, a, "/help/x"), `data-cui-outlet="g:/help/:docs#toc"`, "TOC-FILL")
	pres, err := a.RenderPartialFromResult(context.Background(), "/help/x", "/help/y")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range pres.Fills {
		if f.Addr != "g:/help/:docs#toc" && !strings.HasPrefix(f.Addr, "l:shell") {
			t.Errorf("unexpected fill addr %q", f.Addr)
		}
	}
}

type paramEchoComp struct{ id string }

func (p *paramEchoComp) SetParams(m map[string]string) { p.id = m["id"] }
func (p *paramEchoComp) Render() render.HTML           { return render.Text("BODY-" + p.id) }

func TestRenderRawHasRouteState(t *testing.T) {
	a := app.NewApp("t")
	a.SetDefaultLayout(app.NewLayout("shell", app.LayoutSpec{Areas: []app.AreaSpec{{Name: "crumbs"}}},
		func(_ context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(l.RouteArea("crumbs", func(_ context.Context, m app.Match) render.HTML {
				return render.Text("crumbs:" + m.Path() + "/id=" + m.Param("id"))
			}), l.Primary())
		}))
	a.RegisterScreen(app.NewScreen("/x/{id}", &paramEchoComp{}), nil)
	out, err := a.Router.RenderRaw("/x/7")
	if err != nil {
		t.Fatal(err)
	}
	assertSub(t, string(out), "crumbs:/x/7/id=7")
}

type ctxUserKey struct{}

func TestBuildRunsPerRenderWithLiveCtx(t *testing.T) {
	a := app.NewApp("t")
	tb := app.NewOutlet("toolbar")
	aside := app.NewOutlet("aside", app.OutletOptions{Default: app.NewStaticComponent("[HELP]")})
	a.SetDefaultLayout(app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{tb, aside}, Areas: []app.AreaSpec{{Name: "crumbs"}}},
		func(_ context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(
				l.RouteArea("crumbs", func(ctx context.Context, m app.Match) render.HTML {
					u, _ := ctx.Value(ctxUserKey{}).(string)
					return render.Text("user:" + u + " path:" + m.Path())
				}),
				l.Place(tb), l.Primary(), l.Place(aside))
		}))
	a.RegisterScreen(app.NewScreen("/a", app.NewStaticComponent("A")).WithTitle("Page A"), nil)
	a.RegisterScreen(app.NewScreen("/b", app.NewStaticComponent("B")).WithTitle("Page B"), nil)

	fillOf := func(user, dst, src string) string {
		res, err := a.RenderPartialFromResult(context.WithValue(context.Background(), ctxUserKey{}, user), dst, src)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range res.Fills {
			if f.Addr == "l:shell~crumbs" {
				return string(f.HTML)
			}
		}
		return ""
	}
	assertSub(t, fillOf("alice", "/a", "/b"), "user:alice", "path:/a")
	assertSub(t, fillOf("bob", "/b", "/a"), "user:bob", "path:/b")
}

func TestFillResolutionOrder(t *testing.T) {
	renderOrder := func(screenFill, innerFill, outerFill *app.StaticComponent) string {
		a := app.NewApp("t")
		aside := app.NewOutlet("aside", app.OutletOptions{Default: app.NewStaticComponent("[HELP]")})
		a.SetDefaultLayout(app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{aside}},
			func(_ context.Context, l *app.LayoutTree) render.HTML {
				return render.Join(l.Place(aside), l.Primary())
			}))
		outer := app.NewScreenGroup("/a", nil)
		if outerFill != nil {
			outer.Fill(aside, outerFill)
		}
		inner := outer.SubGroup("b", nil)
		if innerFill != nil {
			inner.Fill(aside, innerFill)
		}
		scr := app.NewScreen("/a/b/1", app.NewStaticComponent("SCREEN"))
		if screenFill != nil {
			scr.Fill(aside, screenFill)
		}
		inner.Screen(scr, nil)
		a.Router.ScreenGroup(outer)
		return renderPath(t, a, "/a/b/1")
	}
	assertSub(t, renderOrder(app.NewStaticComponent("[SCREEN]"), app.NewStaticComponent("[INNER]"), app.NewStaticComponent("[OUTER]")), "[SCREEN]")
	s := renderOrder(nil, app.NewStaticComponent("[INNER]"), app.NewStaticComponent("[OUTER]"))
	assertSub(t, s, "[INNER]")
	assertNoSub(t, s, "[OUTER]")
	assertSub(t, renderOrder(nil, nil, app.NewStaticComponent("[OUTER]")), "[OUTER]")
	assertSub(t, renderOrder(nil, nil, nil), "[HELP]")
}

// --- Route resolvers & cycle detection ---

type resolveScreen struct {
	keys []*app.Key[string]
	vals []string
}

func (s *resolveScreen) Load(ctx context.Context) error {
	for _, k := range s.keys {
		v, err := k.Get(ctx)
		if err != nil {
			return err
		}
		s.vals = append(s.vals, v)
	}
	return nil
}
func (s *resolveScreen) Render() render.HTML {
	return render.Text("SCREEN[" + strings.Join(s.vals, ",") + "]")
}

type resolveFill struct {
	key *app.Key[string]
	got string
}

func (f *resolveFill) Load(ctx context.Context) error {
	v, err := f.key.Get(ctx)
	if err != nil {
		return err
	}
	f.got = v
	return nil
}
func (f *resolveFill) Render() render.HTML { return render.Text("[FILL:" + f.got + "]") }

func reads(k *app.Key[string]) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) { return k.Get(ctx) }
}

func renderInTime(t *testing.T, ctx context.Context, a *app.App, path string) (*app.RenderResult, error) {
	t.Helper()
	type answer struct {
		res *app.RenderResult
		err error
	}
	ch := make(chan answer, 1)
	go func() { res, err := a.RenderPageResult(ctx, path); ch <- answer{&res, err} }()
	select {
	case got := <-ch:
		return got.res, got.err
	case <-time.After(10 * time.Second):
		t.Fatalf("render of %s hung", path)
		return nil, nil
	}
}

func TestResolverThatReadsItselfIsAnError(t *testing.T) {
	one, two, three := app.NewKey[string]("one"), app.NewKey[string]("two"), app.NewKey[string]("three")
	group := app.NewScreenGroup("/g", nil)
	group.Resolve(one.From(func(context.Context) (string, error) { return "the group's", nil }))
	group.Screen(app.NewScreen("/g", &resolveScreen{keys: []*app.Key[string]{one}}).Resolve(one.From(reads(one))), nil)
	alone := func(rs ...app.Resolver) *app.App {
		a := app.NewApp("t")
		scr := app.NewScreen("/g", &resolveScreen{keys: []*app.Key[string]{one}})
		for _, r := range rs {
			scr.Resolve(r)
		}
		a.RegisterScreen(scr, nil)
		return a
	}
	grouped := app.NewApp("t")
	grouped.Router.ScreenGroup(group)
	for _, tc := range []struct {
		name  string
		app   *app.App
		names string
	}{
		{"self", alone(one.From(reads(one))), "one -> one"},
		{"screen over group", grouped, "one -> one"},
		{"two mutual", alone(one.From(reads(two)), two.From(reads(one))), "two -> one -> two"},
		{"deeper loop", alone(one.From(reads(two)), two.From(reads(three)), three.From(reads(two))), "three -> two -> three"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := renderInTime(t, context.Background(), tc.app, "/g")
			var pe *app.PageError
			if !errors.As(err, &pe) || !strings.Contains(err.Error(), tc.names) {
				t.Fatalf("err = %v, want PageError with %q", err, tc.names)
			}
		})
	}
}

func TestResolversThatReadEachOtherFromTwoFillsAreAnError(t *testing.T) {
	a := app.NewApp("t")
	shell, outlets := labShell()
	a.SetDefaultLayout(shell)
	one, two := app.NewKey[string]("one"), app.NewKey[string]("two")
	oneRuns, twoRuns := make(chan struct{}), make(chan struct{})
	crossed := func(mine, other chan struct{}, k *app.Key[string]) func(context.Context) (string, error) {
		return func(ctx context.Context) (string, error) { close(mine); <-other; return k.Get(ctx) }
	}
	a.RegisterScreen(app.NewScreen("/x", &stubComp{html: "X"}).
		Fill(outlets.Toolbar, &resolveFill{key: one}).
		Fill(outlets.Aside, &resolveFill{key: two}).
		Resolve(one.From(crossed(oneRuns, twoRuns, two))).
		Resolve(two.From(crossed(twoRuns, oneRuns, one))), nil)
	logs := captureSlog(t)
	res, err := renderInTime(t, context.Background(), a, "/x")
	if err != nil {
		t.Fatal(err)
	}
	assertSub(t, string(res.HTML), "X")
	if s := logs.String(); !strings.Contains(s, "one -> two -> one") && !strings.Contains(s, "two -> one -> two") {
		t.Errorf("log missing cycle: %s", s)
	}
}

func TestWaitForAResolverEndsWithTheContext(t *testing.T) {
	a := app.NewApp("t")
	slow := app.NewKey[string]("slow")
	started, release := make(chan struct{}), make(chan struct{})
	first := make(chan error, 1)
	var second error
	a.RegisterScreen(app.NewScreen("/s", &stubComp{html: "S"}).
		Resolve(slow.From(func(context.Context) (string, error) { close(started); <-release; return "V", nil })).
		WithPolicy(app.PolicyFunc(func(ctx context.Context) app.Decision {
			go func() { _, err := slow.Get(ctx); first <- err }()
			<-started
			ended, cancel := context.WithCancel(ctx)
			cancel()
			_, second = slow.Get(ended)
			close(release)
			return app.Decision{Kind: app.DecisionAllow}
		})), nil)
	if _, err := renderInTime(t, context.Background(), a, "/s"); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(second, context.Canceled) {
		t.Errorf("second = %v, want Canceled", second)
	}
	if err := <-first; err != nil {
		t.Errorf("first = %v, want nil", err)
	}
}

func TestResolverOnceUnderConcurrentFills(t *testing.T) {
	var runs atomic.Int32
	release := make(chan struct{})
	a := app.NewApp("t")
	shell, outlets := labShell()
	a.SetDefaultLayout(shell)
	shared := app.NewKey[string]("shared")
	g := app.NewScreenGroup("/x", nil)
	g.Resolve(shared.From(func(context.Context) (string, error) { runs.Add(1); <-release; return "V", nil }))
	g.Screen(app.NewScreen("/x", &stubComp{html: "X"}).Fill(outlets.Toolbar, &resolveFill{key: shared}).Fill(outlets.Aside, &resolveFill{key: shared}), nil)
	a.Router.ScreenGroup(g)
	go func() {
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && runs.Load() != 1; time.Sleep(2 * time.Millisecond) {
		}
		close(release)
	}()
	s := renderPath(t, a, "/x")
	if runs.Load() != 1 || strings.Count(s, "[FILL:V]") != 2 {
		t.Fatalf("runs=%d count=%d html=%s", runs.Load(), strings.Count(s, "[FILL:V]"), s)
	}
}

func checkResolverPhasePageError(t *testing.T, a *app.App, path string, wantNF bool, wantResolver string) {
	t.Helper()
	_, err := a.RenderPageResult(context.Background(), path)
	var pe *app.PageError
	if !errors.As(err, &pe) || pe.NotFound != wantNF {
		t.Fatalf("%s: err=%v, want PageError NotFound=%v", path, err, wantNF)
	}
	if wantResolver != "" {
		var re *app.ResolverError
		if !errors.As(err, &re) || re.Name != wantResolver {
			t.Errorf("%s: want ResolverError %q, got %v", path, wantResolver, err)
		}
	}
}

func checkResolverFillAndPart(t *testing.T) {
	t.Helper()
	t.Run("fill-read-contained", func(t *testing.T) {
		logs := captureSlog(t)
		a := app.NewApp("t")
		shell, outlets := labShell()
		a.SetDefaultLayout(shell)
		boom := app.NewKey[string]("boom")
		g := app.NewScreenGroup("/f", nil)
		g.Resolve(boom.From(func(context.Context) (string, error) { return "", errors.New("fill store down") }))
		g.Screen(app.NewScreen("/f", &stubComp{html: "F"}).Fill(outlets.Aside, &resolveFill{key: boom}), nil)
		a.Router.ScreenGroup(g)
		res := renderAt(t, a, context.Background(), "/f")
		if res.Kind != app.DecisionAllow {
			t.Fatalf("Kind = %v", res.Kind)
		}
		assertSub(t, string(res.HTML), "F", "[HELP]")
		assertSub(t, logs.String(), "fill failed")
	})
	t.Run("part-request-resets", func(t *testing.T) {
		a := app.NewApp("t")
		shell, outlets := labShell()
		a.SetDefaultLayout(shell)
		boom := app.NewKey[string]("boom")
		g := app.NewScreenGroup("/pr", nil)
		g.Resolve(boom.From(func(context.Context) (string, error) { return "", errors.New("down") }))
		g.Requires(boom)
		g.Screen(app.NewScreen("/pr", &stubComp{html: "PR"}).Fill(outlets.Aside, &resolveFill{key: boom}), nil)
		a.Router.ScreenGroup(g)
		if _, out := a.RenderPartResult(context.Background(), "/pr", "l:shell#aside"); out != app.PartReset {
			t.Fatalf("outcome = %d, want PartReset", out)
		}
	})
}

func TestResolverErrorByPhase(t *testing.T) {
	t.Run("policy-read", func(t *testing.T) {
		a := app.NewApp("t")
		shell, _ := labShell()
		a.SetDefaultLayout(shell)
		key := app.NewKey[string]("boom")
		scr := app.NewScreen("/g", &stubComp{html: "G"}).WithPolicy(app.PolicyFunc(func(ctx context.Context) app.Decision {
			if _, err := key.Get(ctx); err != nil {
				return app.Decision{Kind: app.DecisionBlock, Status: 500}
			}
			return app.Decision{Kind: app.DecisionAllow}
		}))
		scr.Resolve(key.From(func(context.Context) (string, error) { return "", errors.New("policy store down") }))
		a.RegisterScreen(scr, nil)
		checkResolverPhasePageError(t, a, "/g", false, "boom")
	})
	t.Run("not-found", func(t *testing.T) {
		a := app.NewApp("t")
		shell, _ := labShell()
		a.SetDefaultLayout(shell)
		team := app.NewKey[string]("team")
		g := app.NewScreenGroup("/team", nil)
		g.Resolve(team.From(func(context.Context) (string, error) { return "", app.ErrNotFound }))
		g.Requires(team)
		g.Screen(app.NewScreen("/team", &stubComp{html: "T"}), nil)
		a.Router.ScreenGroup(g)
		checkResolverPhasePageError(t, a, "/team", true, "")
	})
	t.Run("eager", func(t *testing.T) {
		a := app.NewApp("t")
		shell, _ := labShell()
		a.SetDefaultLayout(shell)
		var ran atomic.Int32
		eager := app.NewKey[string]("eager")
		g := app.NewScreenGroup("/e", nil)
		g.Resolve(eager.From(func(context.Context) (string, error) { ran.Add(1); return "", errors.New("eager failed") }))
		g.Requires(eager)
		g.Screen(app.NewScreen("/e", &stubComp{html: "E"}), nil)
		a.Router.ScreenGroup(g)
		checkResolverPhasePageError(t, a, "/e", false, "")
		if ran.Load() != 1 {
			t.Fatalf("ran = %d, want 1", ran.Load())
		}
	})
	t.Run("load-read", func(t *testing.T) {
		a := app.NewApp("t")
		shell, _ := labShell()
		a.SetDefaultLayout(shell)
		boom := app.NewKey[string]("boom")
		scr := app.NewScreen("/l", &resolveScreen{keys: []*app.Key[string]{boom}})
		scr.Resolve(boom.From(func(context.Context) (string, error) { return "", errors.New("load store down") }))
		a.RegisterScreen(scr, nil)
		checkResolverPhasePageError(t, a, "/l", false, "")
	})
	checkResolverFillAndPart(t)
	t.Run("panic", func(t *testing.T) {
		a := app.NewApp("t")
		shell, _ := labShell()
		a.SetDefaultLayout(shell)
		key := app.NewKey[string]("panic")
		scr := app.NewScreen("/p", &resolveScreen{keys: []*app.Key[string]{key}})
		scr.Resolve(key.From(func(context.Context) (string, error) { panic("resolver exploded") }))
		a.RegisterScreen(scr, nil)
		_, err := a.RenderPageResult(context.Background(), "/p")
		var pe *app.PageError
		if !errors.As(err, &pe) || !strings.Contains(err.Error(), "resolver exploded") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("outside-render", func(t *testing.T) {
		if _, err := app.NewKey[string]("x").Get(context.Background()); !errors.Is(err, app.ErrNoResolver) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("undeclared-key", func(t *testing.T) {
		declared, stray := app.NewKey[string]("declared"), app.NewKey[string]("stray")
		a := app.NewApp("t")
		shell, _ := labShell()
		a.SetDefaultLayout(shell)
		scr := app.NewScreen("/u", &resolveScreen{keys: []*app.Key[string]{stray}})
		scr.Resolve(declared.From(func(context.Context) (string, error) { return "d", nil }))
		a.RegisterScreen(scr, nil)
		if _, err := a.RenderPageResult(context.Background(), "/u"); !errors.Is(err, app.ErrNoResolver) || !strings.Contains(err.Error(), `"stray"`) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestSameNameKeysStayApart(t *testing.T) {
	a := app.NewApp("t")
	shell, _ := labShell()
	a.SetDefaultLayout(shell)
	byName, byID := app.NewKey[string]("project"), app.NewKey[int]("project")
	var got string
	var gotID int
	scr := app.NewScreen("/k", &stubComp{html: "K"}).WithPolicy(app.PolicyFunc(func(ctx context.Context) app.Decision {
		got, _ = byName.Get(ctx)
		gotID, _ = byID.Get(ctx)
		return app.Decision{Kind: app.DecisionAllow}
	}))
	scr.Resolve(byName.From(func(context.Context) (string, error) { return "billing", nil }))
	scr.Resolve(byID.From(func(context.Context) (int, error) { return 42, nil }))
	a.RegisterScreen(scr, nil)
	renderPath(t, a, "/k")
	if got != "billing" || gotID != 42 {
		t.Fatalf("got %q %d", got, gotID)
	}
}

func TestResolverOnceSequentialValue(t *testing.T) {
	a := app.NewApp("t")
	shell, outlets := labShell()
	a.SetDefaultLayout(shell)
	v := app.NewKey[string]("v")
	g := app.NewScreenGroup("/v", nil)
	g.Resolve(v.From(func(context.Context) (string, error) { return "val", nil }))
	g.Screen(app.NewScreen("/v", &resolveScreen{keys: []*app.Key[string]{v}}).Fill(outlets.Toolbar, &resolveFill{key: v}), nil)
	a.Router.ScreenGroup(g)
	assertSub(t, renderPath(t, a, "/v"), "SCREEN[val]", "[FILL:val]")
}

// --- ScreenGroup, Subgroup & Per-request Screen Instancing ---

func TestScreenGroupPrefix(t *testing.T) {
	if got := app.NewScreenGroup("/settings", nil).Prefix(); got != "/settings/" {
		t.Errorf("Prefix() = %q", got)
	}
}

func TestScreenGroupNormalizesPrefix(t *testing.T) {
	for in, want := range map[string]string{"settings": "/settings/", "/settings": "/settings/", "/settings/": "/settings/", "": "/", "/": "/"} {
		if got := app.NewScreenGroup(in, nil).Prefix(); got != want {
			t.Errorf("NewScreenGroup(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestScreenGroupRegistersScreens(t *testing.T) {
	sg := app.NewScreenGroup("/settings", app.BareShell("settings"))
	sg.Screen(app.NewScreen("profile", &stubComp{html: "profile"}), nil)
	sg.Screen(app.NewScreen("security", &stubComp{html: "security"}), nil)
	sc := sg.Screens()
	if len(sc) != 2 || sc[0].Path != "/settings/profile" || sc[1].Path != "/settings/security" {
		t.Fatalf("screens = %+v", sc)
	}
}

func TestScreenGroupLayoutInherited(t *testing.T) {
	l := app.BareShell("settings")
	sg := app.NewScreenGroup("/settings", l)
	s := app.NewScreen("profile", &stubComp{html: "profile"})
	sg.Screen(s, nil)
	if s.Layout != l {
		t.Error("screen did not inherit layout")
	}
}

func TestScreenGroupLayoutExplicit(t *testing.T) {
	sg := app.NewScreenGroup("/settings", app.BareShell("group"))
	exp := app.BareShell("explicit")
	s := app.NewScreen("profile", &stubComp{html: "profile"})
	sg.Screen(s, exp)
	if s.Layout != exp {
		t.Error("screen did not keep explicit layout")
	}
}

func TestSubGroup(t *testing.T) {
	parent := app.NewScreenGroup("/settings", app.BareShell("parent"))
	child := parent.SubGroup("advanced", app.BareShell("child"))
	child.Screen(app.NewScreen("security", &stubComp{html: "security"}), nil)
	if child.Prefix() != "/settings/advanced/" {
		t.Errorf("Prefix = %q", child.Prefix())
	}
	if all := parent.AllScreens(); len(all) != 1 || all[0].Path != "/settings/advanced/security" {
		t.Fatalf("AllScreens = %+v", all)
	}
}

func TestSubGroupInheritsParentLayout(t *testing.T) {
	pl := app.BareShell("parent")
	if app.NewScreenGroup("/settings", pl).SubGroup("advanced", nil).Layout() != pl {
		t.Error("child did not inherit parent layout")
	}
}

func TestGroupScreenHonorsExplicitLayoutOverride(t *testing.T) {
	g := app.NewScreenGroup("/shop", app.SidebarShell("group", app.NewStaticComponent("GROUP_SHELL")))
	g.Screen(app.NewScreen("checkout", &stubComp{html: "CHECKOUT"}), app.SidebarShell("override", app.NewStaticComponent("OVERRIDE_SHELL")))
	r := app.NewRouter()
	r.ScreenGroup(g)
	out, err := r.RenderRaw("/shop/checkout")
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	assertSub(t, s, "OVERRIDE_SHELL", `data-cui-screen-group="/shop/"`, "CHECKOUT")
	assertNoSub(t, s, "GROUP_SHELL")
}

func TestNestedGroupRendersNestedLayoutShells(t *testing.T) {
	parent := app.NewScreenGroup("/settings", app.SidebarShell("parent", app.NewStaticComponent("PARENT_SHELL")))
	parent.SubGroup("advanced", app.SidebarShell("child", app.NewStaticComponent("CHILD_SHELL"))).
		Screen(app.NewScreen("security", &stubComp{html: "SECURITY_CONTENT"}), nil)
	r := app.NewRouter()
	r.ScreenGroup(parent)
	out, err := r.RenderRaw("/settings/advanced/security")
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	assertSub(t, s, "PARENT_SHELL", "CHILD_SHELL", `data-cui-screen-group="/settings/"`, `data-cui-screen-group="/settings/advanced/"`, "SECURITY_CONTENT")
	if strings.Index(s, `data-cui-screen-group="/settings/"`) >= strings.Index(s, `data-cui-screen-group="/settings/advanced/"`) {
		t.Errorf("outer marker must precede inner marker")
	}
}

func TestRouterScreenGroup(t *testing.T) {
	r := app.NewRouter()
	sg := app.NewScreenGroup("/admin", app.HeaderShell("admin", &stubComp{html: "admin header"}))
	sg.Screen(app.NewScreen("dashboard", &stubComp{html: "dashboard"}), nil)
	sg.Screen(app.NewScreen("users", &stubComp{html: "users"}), nil)
	r.ScreenGroup(sg)
	for _, p := range []string{"/admin/dashboard", "/admin/users"} {
		if _, _, ok := r.Resolve(p); !ok {
			t.Errorf("%s not found", p)
		}
	}
}

func TestScreenGroupRenderLayout(t *testing.T) {
	sg := app.NewScreenGroup("/test", app.HeaderShell("test", &stubComp{html: "<h1>Header</h1>"}))
	assertSub(t, string(sg.RenderLayout("<p>Content</p>")), "data-cui-screen-group", "<h1>Header</h1>", "<p>Content</p>")
}

func TestScreenGroupRenderLayoutNil(t *testing.T) {
	if got := app.NewScreenGroup("/test", nil).RenderLayout("<p>Content</p>"); got != "<p>Content</p>" {
		t.Errorf("got %q", got)
	}
}

func TestNestedGroupChainEmitsLayerKeys(t *testing.T) {
	outer := app.NewScreenGroup("/app", app.HeaderShell("outer", &stubComp{html: "<h1>Outer</h1>"}))
	outer.SubGroup("settings", app.HeaderShell("inner", &stubComp{html: "<h2>Inner</h2>"})).
		Screen(app.NewScreen("profile", &stubComp{html: "<p>Content</p>"}), nil)
	r := app.NewRouter()
	r.ScreenGroup(outer)
	out, err := r.RenderRaw("/app/settings/profile")
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	assertSub(t, s, "Outer", "Inner", "<p>Content</p>",
		`data-cui-layout-key="g:/app/:outer"`, `data-cui-layout-key="g:/app/settings/:inner"`,
		`data-cui-layout-slot="g:/app/:outer"`, `data-cui-layout-slot="g:/app/settings/:inner"`)
	if strings.Index(s, `data-cui-layout-key="g:/app/:outer"`) >= strings.Index(s, `data-cui-layout-key="g:/app/settings/:inner"`) {
		t.Error("outer layer must wrap inner")
	}
}

func TestSubGroupNormalizesRelativePrefix(t *testing.T) {
	for _, tc := range []struct{ parent, child, want string }{
		{"/docs", "guides", "/docs/guides/"},
		{"/docs", "/guides/", "/docs/guides/"},
		{"/accounts/", "members/", "/accounts/members/"},
		{"/accounts", "", "/accounts/"},
		{"/accounts", "/", "/accounts/"},
		{"/", "//reports//daily//", "/reports/daily/"},
	} {
		t.Run(tc.parent+"+"+tc.child, func(t *testing.T) {
			g := app.NewScreenGroup(tc.parent, nil).SubGroup(tc.child, nil)
			if g.Prefix() != tc.want {
				t.Errorf("Prefix = %q, want %q", g.Prefix(), tc.want)
			}
			s := app.NewScreen("detail", &stubComp{html: "detail"})
			g.Screen(s, nil)
			if s.Path != tc.want+"detail" {
				t.Errorf("Path = %q, want %q", s.Path, tc.want+"detail")
			}
		})
	}
}

type leakyScreen struct {
	params map[string]string
	food   string
	loaded bool
}

func (s *leakyScreen) SetParams(p map[string]string) { s.params = p }
func (s *leakyScreen) Load(context.Context) error {
	s.loaded = true
	if s.params["slug"] == "coffee" {
		s.food = "Coffee"
	}
	return nil
}
func (s *leakyScreen) Render() render.HTML { return render.HTML("<p>" + s.food + "</p>") }

type echoSlugScreen struct {
	params map[string]string
	slug   string
}

func (s *echoSlugScreen) SetParams(p map[string]string) { s.params = p }
func (s *echoSlugScreen) Load(context.Context) error    { s.slug = s.params["slug"]; return nil }
func (s *echoSlugScreen) Render() render.HTML           { return render.HTML("<p>" + s.slug + "</p>") }

type configuredScreen struct{ Greeting string }

func (s *configuredScreen) Render() render.HTML { return render.HTML("<p>" + s.Greeting + "</p>") }

func TestScreen_PerRequestInstance_NoStateLeak(t *testing.T) {
	a := app.NewApp("t")
	a.RegisterScreen(app.NewScreen("/foods/:slug", &leakyScreen{}), nil)
	assertSub(t, renderPath(t, a, "/foods/coffee"), "<p>Coffee</p>")
	s2 := renderPath(t, a, "/foods/oatmeal")
	assertNoSub(t, s2, "<p>Coffee</p>")
	assertSub(t, s2, "<p></p>")
}

func TestScreen_PerRequestInstance_ParallelIsolation(t *testing.T) {
	a := app.NewApp("t")
	a.RegisterScreen(app.NewScreen("/foods/:slug", &echoSlugScreen{}), nil)
	var wg sync.WaitGroup
	var mismatches atomic.Int32
	for i := range 50 {
		slug := fmt.Sprintf("food-%d", i)
		wg.Go(func() {
			res, err := a.RenderPageResult(context.Background(), "/foods/"+slug)
			if err != nil {
				t.Errorf("err %s: %v", slug, err)
				return
			}
			if !strings.Contains(string(res.HTML), "<p>"+slug+"</p>") {
				mismatches.Add(1)
			}
		})
	}
	wg.Wait()
	if m := mismatches.Load(); m > 0 {
		t.Fatalf("%d/50 parallel renders leaked", m)
	}
}

func TestScreen_PerRequestInstance_PreservesConstructionFields(t *testing.T) {
	a := app.NewApp("t")
	a.RegisterScreen(app.NewScreen("/cfg", &configuredScreen{Greeting: "hello"}), nil)
	assertSub(t, renderPath(t, a, "/cfg"), "hello")
}

func TestScreen_PerRequestInstance_RenderPartialAlsoIsolated(t *testing.T) {
	a := app.NewApp("t")
	a.RegisterScreen(app.NewScreen("/foods/:slug", &leakyScreen{}), nil)
	if _, err := a.RenderPartialResult(context.Background(), "/foods/coffee"); err != nil {
		t.Fatal(err)
	}
	res2, err := a.RenderPartialResult(context.Background(), "/foods/oatmeal")
	if err != nil {
		t.Fatal(err)
	}
	assertNoSub(t, string(res2.HTML), "Coffee")
}

// --- Titles, Retired Methods & View Transitions ---

var helpTitle = i18n.Define("app_test.help_title", "Help center")

type phrasedTitleComp struct{}

func (phrasedTitleComp) Render() render.HTML                    { return "body" }
func (phrasedTitleComp) ScreenTitle(ctx context.Context) string { return helpTitle.Text(ctx, nil) }

type retiredTitleComp struct{}

func (retiredTitleComp) Render() render.HTML { return "body" }
func (retiredTitleComp) ScreenTitle() string { return "Old title" }

type retiredDescComp struct{}

func (retiredDescComp) Render() render.HTML       { return "body" }
func (retiredDescComp) ScreenDescription() string { return "Old description" }

type retiredSEOComp struct{}

func (retiredSEOComp) Render() render.HTML { return "body" }
func (retiredSEOComp) ScreenSEO() struct{} { return struct{}{} }

type retiredSchemaComp struct{}

func (*retiredSchemaComp) Render() render.HTML { return "body" }
func (*retiredSchemaComp) ScreenSchema() []any { return nil }

func TestScreenTitleSpeaksLocale(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("fr", "app_test.help_title", i18n.Message{Text: "Centre d'aide"})
	ctx := i18n.WithContext(i18n.WithTranslator(context.Background(), i18n.NewTranslator(cat, "en")), i18n.Locale{Tag: "fr"})
	a := app.NewApp("Luna")
	a.Register("/help", phrasedTitleComp{}, nil)
	res := renderAt(t, a, ctx, "/help")
	assertSub(t, string(res.HTML), "<title>Centre d&#39;aide — Luna</title>")
	if scr, _, _ := a.Router.Resolve("/help"); scr.Title != "Help center" {
		t.Fatalf("registered title = %q", scr.Title)
	}
}

func TestRetiredTitleMethodPanics(t *testing.T) {
	for _, tc := range []struct {
		name string
		comp component.Component
		want string
	}{
		{"title", retiredTitleComp{}, "ScreenTitle(ctx context.Context) now"},
		{"description", retiredDescComp{}, "ScreenDescription(ctx context.Context) now"},
		{"seo", retiredSEOComp{}, "ScreenSEO(ctx context.Context) now"},
		{"schema", &retiredSchemaComp{}, "ScreenSchema(ctx context.Context) now"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertPanicSub(t, func() { app.NewApp("Luna").Register("/old", tc.comp, nil) }, "/old", tc.want)
		})
	}
}

func TestRetiredTitleAtRenderPanics(t *testing.T) {
	alt := app.PolicyFunc(func(context.Context) app.Decision {
		return decide.RenderAlt(func() component.Component { return retiredTitleComp{} })
	})
	newApp := func() *app.App {
		a := app.NewApp("Luna")
		a.RegisterScreen(app.NewScreen("/dash", phrasedTitleComp{}).WithPolicy(alt), nil)
		return a
	}
	ctx := context.Background()
	for name, fn := range map[string]func(){
		"alt page":          func() { _, _ = newApp().RenderPageResult(ctx, "/dash") },
		"alt partial":       func() { _, _ = newApp().RenderPartialResult(ctx, "/dash") },
		"not-found":         func() { _, _ = newApp().RenderNotFoundPageResult(ctx, "/x", retiredTitleComp{}) },
		"not-found partial": func() { _, _ = newApp().RenderNotFoundFromResult(ctx, "/x", "/dash", retiredTitleComp{}) },
		"error":             func() { _, _ = newApp().RenderErrorPageResult(ctx, "/x", retiredTitleComp{}) },
		"error partial":     func() { _, _ = newApp().RenderErrorFromResult(ctx, "/x", "/dash", retiredTitleComp{}) },
	} {
		t.Run(name, func(t *testing.T) { assertPanicSub(t, fn, "ScreenTitle(ctx context.Context) now") })
	}
}

func TestRetiredTitleOnNotFoundPanics(t *testing.T) {
	assertPanicSub(t, func() { app.NewApp("Luna").WithNotFoundBody(retiredTitleComp{}) }, "ScreenTitle(ctx context.Context) now")
}

type suffixTitleComp struct{ Title string }

func (c *suffixTitleComp) Render() render.HTML                { return "Help center" }
func (c *suffixTitleComp) ScreenTitle(context.Context) string { return c.Title }

func TestPageTitleSuffix(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		for _, title := range []string{"Help center", "Help center — Luna Help", "Luna Help — Other"} {
			t.Run(title+map[bool]string{false: "/screen", true: "/outlet"}[fallback], func(t *testing.T) {
				a := app.NewApp("Luna Help")
				c := &suffixTitleComp{Title: title}
				a.Register("/help", c, nil)
				if fallback {
					shell, _ := nfShell()
					a.SetDefaultLayout(shell)
					a.WithNotFoundBody(c)
				}
				res := renderAt(t, a, context.Background(), "/help")
				want := title
				if title != "Help center — Luna Help" {
					want += " — Luna Help"
				}
				assertSub(t, string(res.HTML), "<title>"+want+"</title>")
				if res.NotFoundOutlet != fallback {
					t.Fatal("wrong rendering path")
				}
			})
		}
	}
}

func pickShell(set map[string]app.Transition, tf func(context.Context) string) *app.Layout {
	return app.NewLayout("shell", app.LayoutSpec{Primary: app.PrimaryConfig{Transitions: set, TransitionFor: tf}},
		func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() })
}

func TestTransitionNamesRefused(t *testing.T) {
	for _, name := range []string{"forward", "back", "reload"} {
		mustPanicLike(t, func() {
			pickShell(map[string]app.Transition{name: app.Crossfade(time.Millisecond)}, func(context.Context) string { return name })
		})
	}
	mustPanicLike(t, func() {
		app.NewLayout("l", app.LayoutSpec{Primary: app.PrimaryConfig{
			Transition: app.Crossfade(time.Millisecond), Transitions: map[string]app.Transition{"fade": app.Crossfade(time.Millisecond)},
			TransitionFor: func(context.Context) string { return "fade" },
		}}, func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() })
	})
	mustPanicLike(t, func() { pickShell(nil, func(context.Context) string { return "x" }) })
}

func TestTransitionPickedPerRender(t *testing.T) {
	set := map[string]app.Transition{
		"slide": app.Slide(app.Right, 120*time.Millisecond), "fade": app.Crossfade(90 * time.Millisecond), "softer": app.FadeThrough(90 * time.Millisecond),
	}
	renderPick := func(pick string) string {
		a := app.NewApp("t")
		a.SetDefaultLayout(pickShell(set, func(context.Context) string { return pick }))
		a.RegisterScreen(app.NewScreen("/", &stubComp{html: "HOME"}), nil)
		return renderPath(t, a, "/")
	}
	assertSub(t, renderPick("slide"), `data-cui-vt="vt-shell-primary-slide"`)
	assertSub(t, renderPick("fade"), `data-cui-vt="vt-shell-primary-fade"`)
	assertNoSub(t, renderPick("nosuch"), "data-cui-vt=")
	css := pickShell(set, nil).TransitionCSS()
	assertSub(t, css, "vt-shell-primary-fade", "vt-shell-primary-slide", "vt-shell-primary-softer")
	if strings.Index(css, "vt-shell-primary-slide") > strings.Index(css, "vt-shell-primary-softer") {
		t.Errorf("CSS not sorted:\n%s", css)
	}
}

func TestTransitionPickCarriedOnPartialAnswer(t *testing.T) {
	a := app.NewApp("t")
	a.SetDefaultLayout(pickShell(map[string]app.Transition{
		"slide": app.Slide(app.Right, 120*time.Millisecond), "fade": app.Crossfade(90 * time.Millisecond),
	}, func(ctx context.Context) string {
		if m, _ := app.MatchFromContext(ctx); strings.HasSuffix(m.Path(), "b") {
			return "fade"
		}
		return "slide"
	}))
	a.RegisterScreen(app.NewScreen("/a", &stubComp{html: "A"}), nil)
	a.RegisterScreen(app.NewScreen("/b", &stubComp{html: "B"}), nil)
	assertSub(t, renderPath(t, a, "/a"), `data-cui-vt-kinds="fade slide"`)
	if pres, err := a.RenderPartialFromResult(context.Background(), "/b", "/a"); err != nil || pres.Transition != "fade" {
		t.Fatalf("Transition=%q err=%v", pres.Transition, err)
	}
}

func TestOutletMarksItsPickedTransition(t *testing.T) {
	a := app.NewApp("t")
	aside := app.NewOutlet("aside", app.OutletOptions{
		Transitions: map[string]app.Transition{"fade": app.Crossfade(90 * time.Millisecond), "slide": app.Slide(app.Right, 90*time.Millisecond)},
		TransitionFor: func(ctx context.Context) string {
			m, _ := app.MatchFromContext(ctx)
			return strings.TrimPrefix(m.Path(), "/")
		},
	})
	layout := app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{aside}},
		func(_ context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(l.Primary(), l.Place(aside))
		})
	a.SetDefaultLayout(layout)
	for _, pick := range []string{"fade", "slide", "unknown"} {
		t.Run(pick, func(t *testing.T) {
			a.Register("/"+pick, &stubComp{html: "HOME"}, nil)
			markup := renderPath(t, a, "/"+pick)
			if pick == "unknown" {
				assertNoSub(t, markup, `data-cui-vt="`)
				return
			}
			name := "vt-shell-aside-" + pick
			assertSub(t, layout.TransitionCSS(), name)
			assertSub(t, markup, `data-cui-vt="`+name+`"`)
		})
	}
}

func TestTransitionInnermostLayerWins(t *testing.T) {
	a := app.NewApp("t")
	a.SetDefaultLayout(pickShell(map[string]app.Transition{"slide": app.Slide(app.Right, 120*time.Millisecond)}, func(context.Context) string { return "slide" }))
	a.RegisterScreen(app.NewScreen("/", &stubComp{html: "ROOT"}), nil)
	g := app.NewScreenGroup("/in", pickShell(map[string]app.Transition{"fade": app.Crossfade(90 * time.Millisecond)}, func(context.Context) string { return "fade" }))
	g.Screen(app.NewScreen("/in", &stubComp{html: "IN"}), nil)
	a.Router.ScreenGroup(g)
	if pres, err := a.RenderPartialFromResult(context.Background(), "/in", "/"); err != nil || pres.Transition != "fade" {
		t.Fatalf("Transition=%q err=%v", pres.Transition, err)
	}
}

func TestTypedTransitionMarkersRender(t *testing.T) {
	a := app.NewApp("t")
	tb := app.NewOutlet("toolbar", app.OutletOptions{Transition: app.Crossfade(150 * time.Millisecond)})
	aside := app.NewOutlet("aside", app.OutletOptions{Default: &fillComp{label: "HELP"}})
	a.SetDefaultLayout(app.NewLayout("shell", app.LayoutSpec{
		Primary: app.PrimaryConfig{Transition: app.Slide(app.Right, 220*time.Millisecond)},
		Outlets: []*app.Outlet{tb, aside},
	}, func(_ context.Context, l *app.LayoutTree) render.HTML {
		return render.Join(l.Place(tb), l.Primary(), l.Place(aside))
	}))
	a.RegisterScreen(app.NewScreen("/", &stubComp{html: "HOME"}), nil)
	s := renderPath(t, a, "/")
	assertSub(t, s, `data-cui-vt="vt-shell-primary"`, `data-cui-vt="vt-shell-toolbar"`, `data-cui-outlet="l:shell#aside"`)
	assertNoSub(t, s, `data-cui-outlet="l:shell#aside" data-cui-vt`)
}

func TestTypedTransitionRawNameEscapeHatch(t *testing.T) {
	a := app.NewApp("t")
	shell := app.NewLayout("shell", app.LayoutSpec{Primary: app.PrimaryConfig{Transition: app.Transition{Name: "detail"}}},
		func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() })
	a.SetDefaultLayout(shell)
	a.RegisterScreen(app.NewScreen("/", &stubComp{html: "HOME"}), nil)
	assertSub(t, renderPath(t, a, "/"), `data-cui-vt="detail"`)
	css := shell.TransitionCSS()
	assertSub(t, css, `[data-cui-vt="detail"] { view-transition-name: detail; }`)
	assertNoSub(t, css, "@keyframes")
}

func TestTransitionCSSGeneratesSlideAndBackVariant(t *testing.T) {
	l := app.NewLayout("items", app.LayoutSpec{Primary: app.PrimaryConfig{Transition: app.Slide(app.Right, 220*time.Millisecond)}},
		func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() })
	css := l.TransitionCSS()
	assertSub(t, css,
		`[data-cui-vt="vt-items-primary"] { view-transition-name: vt-items-primary; }`,
		`::view-transition-new(vt-items-primary) { animation: vt-items-primary-in 220ms var(--easing-ease-in-out, ease) both; }`,
		`@keyframes vt-items-primary-in { 0%, 50% { transform: translateX(var(--spacing-xl, 24px)); opacity: 0; } }`,
		`:root:active-view-transition-type(back)::view-transition-new(vt-items-primary) { animation-name: vt-items-primary-in-back; }`,
		`@keyframes vt-items-primary-in-back { 0%, 50% { transform: translateX(calc(-1 * var(--spacing-xl, 24px))); opacity: 0; } }`,
		`::view-transition-old(vt-items-primary) { animation: vt-items-primary-out 220ms var(--easing-ease-in-out, ease) both; }`,
		`@keyframes vt-items-primary-out { 50%, to { opacity: 0; } }`,
	)
	for _, line := range strings.Split(css, "\n") {
		for _, arg := range strings.Split(line, "translateX(")[1:] {
			arg = arg[:strings.Index(arg, ")")]
			if strings.Contains(arg, "%") || !strings.Contains(arg, "--spacing-xl") {
				t.Errorf("bad slide translateX arg in %s", line)
			}
		}
	}
	l2 := app.NewLayout("items", app.LayoutSpec{Primary: app.PrimaryConfig{Transition: app.Slide(app.Left, 220*time.Millisecond)}},
		func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() })
	assertSub(t, l2.TransitionCSS(), "translateX(calc(-1 * var(--spacing-xl, 24px)))")
}

func TestTransitionCSSZeroAndOutlet(t *testing.T) {
	if css := app.NewLayout("e", app.LayoutSpec{}, func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() }).TransitionCSS(); css != "" {
		t.Errorf("unexpected CSS: %s", css)
	}
	l := app.NewLayout("shell", app.LayoutSpec{
		Outlets: []*app.Outlet{app.NewOutlet("toolbar", app.OutletOptions{Transition: app.Crossfade(120 * time.Millisecond)})},
	}, func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() })
	assertSub(t, l.TransitionCSS(), `[data-cui-vt="vt-shell-toolbar"]`, "@keyframes vt-shell-toolbar-in { from { opacity: 0; } }")
}

func TestNewLayoutRefusesBadTransitionName(t *testing.T) {
	for _, bad := range []string{"9lives", "two words", "none", "dot.name"} {
		mustPanicLike(t, func() {
			app.NewLayout("l", app.LayoutSpec{Primary: app.PrimaryConfig{Transition: app.Transition{Name: bad}}},
				func(_ context.Context, _ *app.LayoutTree) render.HTML { return "" })
		})
	}
}

func TestViewTransitionPresets(t *testing.T) {
	for _, name := range []string{"fade", "slide", "none"} {
		css, err := app.ViewTransitionPresetCSS(name)
		if err != nil {
			t.Fatalf("preset %s: %v", name, err)
		}
		assertSub(t, css, "::view-transition-")
	}
	if _, err := app.ViewTransitionPresetCSS("slid"); err == nil {
		t.Error("expected error for unknown preset")
	}
	css, _ := app.ViewTransitionPresetCSS("slide")
	assertSub(t, css, ":active-view-transition-type(back)::view-transition-new(root)")
}

func TestAreaTransitionMarkerAndCSS(t *testing.T) {
	a := app.NewApp("t")
	shell := app.NewLayout("shell", app.LayoutSpec{Areas: []app.AreaSpec{{Name: "crumbs", Transition: app.FadeThrough(160 * time.Millisecond)}}},
		func(_ context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(l.RouteArea("crumbs", func(context.Context, app.Match) render.HTML { return render.Text("HOME") }), l.Primary())
		})
	a.SetDefaultLayout(shell)
	a.RegisterScreen(app.NewScreen("/", &stubComp{html: "HOME"}), nil)
	assertSub(t, renderPath(t, a, "/"), `data-cui-area="l:shell~crumbs" data-cui-vt="vt-shell-crumbs"`)
	css := shell.TransitionCSS()
	assertSub(t, css, `[data-cui-vt="vt-shell-crumbs"] { view-transition-name: vt-shell-crumbs; }`,
		`@keyframes vt-shell-crumbs-in { 0%, 50% { opacity: 0; } }`, `@keyframes vt-shell-crumbs-out { 50%, to { opacity: 0; } }`)
	assertNoSub(t, css, "transform")
}

func TestInstantAreaSwapsInOneFrame(t *testing.T) {
	shell := app.NewLayout("shell", app.LayoutSpec{Areas: []app.AreaSpec{{Name: "crumbs", Transition: app.Instant()}}},
		func(_ context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(l.RouteArea("crumbs", func(context.Context, app.Match) render.HTML { return render.Text("HOME") }), l.Primary())
		})
	css := shell.TransitionCSS()
	assertSub(t, css, `[data-cui-vt="vt-shell-crumbs"] { view-transition-name: vt-shell-crumbs; }`,
		`::view-transition-group(vt-shell-crumbs), ::view-transition-new(vt-shell-crumbs) { animation: none; }`,
		`::view-transition-old(vt-shell-crumbs) { animation: none; opacity: 0; }`,
		`[data-cui-vt="vt-shell-crumbs"][data-cui-vt][aria-busy="true"] { opacity: 1; transition: none; }`)
	assertNoSub(t, css, "@keyframes")
}

func TestNewLayoutRefusesBadAreaTransitionName(t *testing.T) {
	mustPanicLike(t, func() {
		app.NewLayout("l", app.LayoutSpec{Areas: []app.AreaSpec{{Name: "crumbs", Transition: app.Transition{Name: "none"}}}},
			func(_ context.Context, _ *app.LayoutTree) render.HTML { return "" })
	})
}

func TestNarrowRegionMarkersRender(t *testing.T) {
	a := app.NewApp("t")
	shell := app.NewLayout("project", app.LayoutSpec{
		Primary: app.PrimaryConfig{Transition: app.Transition{Enter: app.SlideFrom(app.Right, 220*time.Millisecond), Exit: app.Fade(220 * time.Millisecond), Narrow: "920px"}},
	}, func(_ context.Context, l *app.LayoutTree) render.HTML {
		return render.Join(html.Div(html.DivConfig{Class: "panes", ExtraAttrs: l.VTRegion()}), l.Primary())
	})
	a.SetDefaultLayout(shell)
	a.RegisterScreen(app.NewScreen("/", &stubComp{html: "HOME"}), nil)
	assertSub(t, renderPath(t, a, "/"),
		`data-cui-vt="vt-project-primary" data-cui-vt-when="(width &lt; 920px)"`,
		`data-cui-vt="vt-project-primary" data-cui-vt-when="(width &gt;= 920px)"`)
	css := shell.TransitionCSS()
	assertSub(t, css,
		`@media (width >= 920px) { [data-cui-vt="vt-project-primary"][data-cui-vt-when="(width >= 920px)"] { view-transition-name: vt-project-primary; } }`,
		`@media (width < 920px) { [data-cui-vt="vt-project-primary"][data-cui-vt-when="(width < 920px)"] { view-transition-name: vt-project-primary; } }`)
	assertNoSub(t, css, `[data-cui-vt="vt-project-primary"] {`)
}

func TestVTRegionNilWithoutNarrow(t *testing.T) {
	a := app.NewApp("t")
	a.SetDefaultLayout(app.NewLayout("project", app.LayoutSpec{Primary: app.PrimaryConfig{Transition: app.Slide(app.Right, 220*time.Millisecond)}},
		func(_ context.Context, l *app.LayoutTree) render.HTML {
			if l.VTRegion() != nil {
				t.Error("VTRegion must be nil without Narrow")
			}
			return l.Primary()
		}))
	a.RegisterScreen(app.NewScreen("/", &stubComp{html: "HOME"}), nil)
	assertNoSub(t, renderPath(t, a, "/"), "data-cui-vt-when")
}

func TestNewLayoutNamesTheInvalidDeclaration(t *testing.T) {
	fade := app.Fade(time.Millisecond)
	owned := app.NewOutlet("owned")
	app.NewLayout("first", app.LayoutSpec{Outlets: []*app.Outlet{owned}}, func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() })
	pick := func(context.Context) string { return "a" }
	for _, tc := range []struct {
		spec app.LayoutSpec
		want string
	}{
		{app.LayoutSpec{Primary: app.PrimaryConfig{Transition: app.Transition{Name: "9lives"}}}, `primary: Transition.Name "9lives" is not a valid view-transition name`},
		{app.LayoutSpec{Primary: app.PrimaryConfig{TransitionFor: pick}}, `primary: TransitionFor with an empty Transitions set has nothing to pick`},
		{app.LayoutSpec{Primary: app.PrimaryConfig{Transitions: map[string]app.Transition{"a b": {Enter: fade}}}}, `primary: Transition.Name "a b" is not a valid view-transition name`},
		{app.LayoutSpec{Primary: app.PrimaryConfig{Transitions: map[string]app.Transition{"back": {Enter: fade}}}}, `transition name "back" is a direction type (forward/back/reload) and cannot be reused`},
		{app.LayoutSpec{Primary: app.PrimaryConfig{Transitions: map[string]app.Transition{"a": {Name: "x y"}}}}, `primary a: Transition.Name "x y" is not a valid view-transition name`},
		{app.LayoutSpec{Primary: app.PrimaryConfig{Transitions: map[string]app.Transition{"a": {Enter: fade, Narrow: "1.px"}}}}, `primary a: Transition.Narrow "1.px" is not a plain CSS length`},
		{app.LayoutSpec{Outlets: []*app.Outlet{nil}}, `app: layout "l" declares a nil outlet handle`},
		{app.LayoutSpec{Outlets: []*app.Outlet{app.NewOutlet("o"), app.NewOutlet("o")}}, `declares outlet "o" twice: an address must name one region`},
		{app.LayoutSpec{Outlets: []*app.Outlet{owned}}, `cannot declare outlet "owned": the handle is already bound to layout "first"`},
		{app.LayoutSpec{Outlets: []*app.Outlet{app.NewOutlet("o", app.OutletOptions{Transition: app.Transition{Enter: fade, Narrow: "rem"}})}}, `outlet o: Transition.Narrow "rem" is not a plain CSS length`},
		{app.LayoutSpec{Areas: []app.AreaSpec{{Name: "a b"}}}, `area name "a b" is invalid (allowed: letters, digits, '-', '_')`},
		{app.LayoutSpec{Areas: []app.AreaSpec{{Name: "a"}, {Name: "a"}}}, `declares area "a" twice: an address must name one region`},
		{app.LayoutSpec{Areas: []app.AreaSpec{{Name: "a", Transition: app.Transition{Name: "inherit"}}}}, `area a: Transition.Name "inherit" is not a valid view-transition name`},
		{app.LayoutSpec{Areas: []app.AreaSpec{{Name: "a", Transition: app.Transition{Enter: fade, Narrow: "1.5.2em"}}}}, `area a: Transition.Narrow "1.5.2em" is not a plain CSS length`},
	} {
		assertPanicSub(t, func() {
			app.NewLayout("l", tc.spec, func(_ context.Context, _ *app.LayoutTree) render.HTML { return "" })
		}, tc.want)
	}
	assertPanicSub(t, func() { app.NewLayout("a b", app.LayoutSpec{}, nil) }, `app: layout name "a b" is invalid`)
	ok := app.NewLayout("l", app.LayoutSpec{Primary: app.PrimaryConfig{Transition: app.Transition{Enter: fade, Narrow: "48.5rem"}}},
		func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() })
	assertSub(t, ok.TransitionCSS(), `@media (width >= 48.5rem) { [data-cui-vt="vt-l-primary"][data-cui-vt-when="(width >= 48.5rem)"] { view-transition-name: vt-l-primary; } }`)
}

func TestNewLayoutRefusesBadNarrowWidth(t *testing.T) {
	for _, bad := range []string{"920", "100%", "wide", "920 PX"} {
		mustPanicLike(t, func() {
			app.NewLayout("l", app.LayoutSpec{Primary: app.PrimaryConfig{Transition: app.Transition{Enter: app.Fade(time.Millisecond), Narrow: bad}}},
				func(_ context.Context, _ *app.LayoutTree) render.HTML { return "" })
		})
	}
}
