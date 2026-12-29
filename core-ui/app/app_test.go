package app

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
	"github.com/DonaldMurillo/gofastr/internal/renderdiag"
)

// Test-visible shell builders exported to package app_test.
var (
	ChromeShell  = chromeShell
	HeaderShell  = headerShell
	SidebarShell = sidebarShell
	BareShell    = bareShell
)

func chromeShell(name string, header, sidebar, footer component.Component) *Layout {
	return NewLayout(name, LayoutSpec{}, func(ctx context.Context, l *LayoutTree) render.HTML {
		var body []render.HTML
		if sidebar != nil {
			inner, _ := component.SafeRenderCtx(ctx, sidebar)
			body = append(body, html.Nav(html.NavConfig{Label: "Sidebar"}, inner))
		}
		body = append(body, l.Primary())
		var out []render.HTML
		if header != nil {
			inner, _ := component.SafeRenderCtx(ctx, header)
			out = append(out, html.Header(html.HeaderConfig{Banner: true}, inner))
		}
		out = append(out, html.Div(html.DivConfig{Class: "layout-body"}, body...))
		if footer != nil {
			inner, _ := component.SafeRenderCtx(ctx, footer)
			out = append(out, html.Footer(html.FooterConfig{ContentInfo: true}, inner))
		}
		return render.Join(out...)
	})
}

func bareShell(name string) *Layout {
	return NewLayout(name, LayoutSpec{}, func(ctx context.Context, l *LayoutTree) render.HTML { return l.Primary() })
}

func headerShell(name string, header component.Component) *Layout {
	return chromeShell(name, header, nil, nil)
}
func sidebarShell(name string, sidebar component.Component) *Layout {
	return chromeShell(name, nil, sidebar, nil)
}

// --- Shared test types & helpers ---

type stubComponent struct{ html render.HTML }

func (s *stubComponent) Render() render.HTML         { return s.html }
func (s *stubComponent) SetParams(map[string]string) {}

type stubService struct{ Value string }

type loadObs struct {
	calls  int
	gotCtx context.Context
}

type loaderComponent struct {
	obs      *loadObs
	failWith error
	body     string
}

func (l *loaderComponent) Load(ctx context.Context) error {
	if l.obs != nil {
		l.obs.calls++
		l.obs.gotCtx = ctx
	}
	return l.failWith
}

func (l *loaderComponent) Render() render.HTML {
	calls := 0
	if l.obs != nil {
		calls = l.obs.calls
	}
	return render.HTML(fmt.Sprintf(`<div data-loaded="%d">%s</div>`, calls, l.body))
}

func renderPageOK(t *testing.T, a *App, ctx context.Context, path string) string {
	t.Helper()
	out, err := a.RenderPage(ctx, path)
	if err != nil {
		t.Fatalf("RenderPage(%q): %v", path, err)
	}
	return string(out)
}

func openingTag(s string, idx int) string {
	if idx < 0 || idx >= len(s) {
		return ""
	}
	start, end := strings.LastIndex(s[:idx], "<"), strings.Index(s[idx:], ">")
	if start < 0 || end < 0 {
		return ""
	}
	return s[start : idx+end]
}

// --- App, Screen, Layout, Router & Loader core tests ---

func TestNewApp(t *testing.T) {
	a := NewApp("TestApp")
	if a.Name != "TestApp" || a.Container == nil || a.Router == nil || a.Theme != nil {
		t.Fatalf("unexpected NewApp: %+v", a)
	}
}

func TestAppWithTheme(t *testing.T) {
	a := NewApp("ThemedApp")
	if got := a.WithTheme(style.DefaultTheme()); got != a || a.Theme == nil || a.Theme.Name != "default" {
		t.Fatalf("WithTheme failed: %+v", a.Theme)
	}
}

func TestNewScreen(t *testing.T) {
	comp := &stubComponent{html: render.Raw("<p>Hello</p>")}
	s := NewScreen("/home", comp)
	if s.Path != "/home" || s.Type != ScreenPage || s.Component != comp {
		t.Fatalf("unexpected NewScreen: %+v", s)
	}
}

func TestNewOverlayScreen(t *testing.T) {
	for _, o := range []struct {
		name    string
		build   func(string, component.Component) *Screen
		kind    ScreenType
		content string
	}{
		{"drawer", NewDrawer, ScreenDrawer, "<nav>Menu</nav>"},
		{"sheet", NewSheet, ScreenSheet, "<p>Sheet content</p>"},
		{"dialog", NewDialog, ScreenDialog, "<p>Dialog content</p>"},
	} {
		t.Run(o.name, func(t *testing.T) {
			s := o.build("/"+o.name, &stubComponent{html: render.Raw(o.content)})
			if s.Type != o.kind {
				t.Errorf("type = %v, want %v", s.Type, o.kind)
			}
			got := string(s.Render())
			assertContainsAll(t, got, o.content)
			assertLacksAll(t, got, "overlay-backdrop")
		})
	}
}

func TestScreenRender(t *testing.T) {
	s := NewScreen("/", &stubComponent{html: render.Raw("<p>Page content</p>")})
	assertContainsAll(t, string(s.Render()), "<main", `role="main"`, "<p>Page content</p>")
}

func TestLayoutWrapCtx(t *testing.T) {
	l := chromeShell("app",
		&stubComponent{html: render.Raw("<h1>Header</h1>")},
		&stubComponent{html: render.Raw("<ul><li>Nav</li></ul>")},
		&stubComponent{html: render.Raw("<p>Footer</p>")})
	got := string(l.WrapCtx(context.Background(), render.Raw("<p>Content</p>")))
	assertContainsAll(t, got, `class="layout-app`, `role="banner"`, "<h1>Header</h1>", `aria-label="Sidebar"`, `class="layout-body"`, `role="contentinfo"`, "<p>Content</p>")
}

func TestLayoutWrapCtxNil(t *testing.T) {
	var l *Layout
	if got := string(l.WrapCtx(context.Background(), render.Raw("<p>Just content</p>"))); got != "<p>Just content</p>" {
		t.Errorf("nil layout = %q", got)
	}
}

func TestRouter(t *testing.T) {
	r := NewRouter()
	s := NewScreen("/", &stubComponent{html: render.Raw("<p>Home</p>")})
	r.Screen(s, nil)
	if got, _, ok := r.Resolve("/"); !ok || got != s {
		t.Errorf("Resolve(/) = %v %v", got, ok)
	}
	if _, _, ok := r.Resolve("/nonexistent"); ok {
		t.Error("expected miss for /nonexistent")
	}
}

func TestRouterRender(t *testing.T) {
	r := NewRouter()
	r.Screen(NewScreen("/", &stubComponent{html: render.Raw("<p>Home</p>")}), nil)
	out, err := r.RenderRaw("/")
	if err != nil {
		t.Fatalf("RenderRaw: %v", err)
	}
	assertContainsAll(t, string(out), "<p>Home</p>")
	if _, err := r.RenderRaw("/nonexistent"); err == nil {
		t.Error("expected error for unregistered path")
	}
}

func TestRouterRenderWithLayout(t *testing.T) {
	r := NewRouter()
	r.Screen(NewScreen("/", &stubComponent{html: render.Raw("<p>Home</p>")}), headerShell("sidebar", &stubComponent{html: render.Raw("<h1>App</h1>")}))
	out, err := r.RenderRaw("/")
	if err != nil {
		t.Fatalf("RenderRaw: %v", err)
	}
	assertContainsAll(t, string(out), `class="layout-sidebar"`, "<h1>App</h1>")
}

func TestRouterPaths(t *testing.T) {
	r := NewRouter()
	r.Screen(NewScreen("/", &stubComponent{html: render.Raw("a")}), nil)
	r.Screen(NewScreen("/about", &stubComponent{html: render.Raw("b")}), nil)
	r.Screen(NewScreen("/contact", &stubComponent{html: render.Raw("c")}), nil)
	if got := r.Paths(); !slices.Equal(got, []string{"/", "/about", "/contact"}) {
		t.Errorf("Paths = %v", got)
	}
}

func TestAppRenderPage(t *testing.T) {
	a := NewApp("MyApp")
	a.RegisterScreen(NewScreen("/", &stubComponent{html: render.Raw("<p>Welcome</p>")}), nil)
	s := renderPageOK(t, a, context.Background(), "/")
	if !strings.HasPrefix(s, "<!DOCTYPE html>") {
		t.Errorf("missing DOCTYPE")
	}
	if strings.Count(s, `<meta content="scale" name="text-scale">`) != 1 {
		t.Errorf("expected one text-scale meta")
	}
	assertContainsAll(t, s, `<html dir="ltr" lang="en"`, `charset="UTF-8"`, `name="viewport"`,
		"<title>MyApp</title>", `class="skip-link"`, "Skip to main content", `href="#main-content"`, `data-skip-link=""`, "<p>Welcome</p>")
}

func TestAppRenderPageDoesNotInlineThemeStyles(t *testing.T) {
	a := NewApp("ThemedApp").WithTheme(style.DefaultTheme())
	a.RegisterScreen(NewScreen("/", &stubComponent{html: render.Raw("<p>Content</p>")}), nil)
	assertLacksAll(t, renderPageOK(t, a, context.Background(), "/"), "<style>", ":root {")
}

func TestAppThemeCustomPropertiesAccessible(t *testing.T) {
	a := NewApp("ThemedApp").WithTheme(style.DefaultTheme())
	if a.Theme == nil {
		t.Fatal("Theme is nil")
	}
	assertContainsAll(t, a.Theme.CSSCustomProperties(), ":root {", "--color-primary")
}

func TestAppRenderScreenWithLayout(t *testing.T) {
	a := NewApp("LayoutApp")
	a.RegisterScreen(NewScreen("/dashboard", &stubComponent{html: render.Raw("<p>Screen content</p>")}),
		headerShell("dashboard", &stubComponent{html: render.Raw("<h1>Dashboard</h1>")}))
	assertContainsAll(t, renderPageOK(t, a, context.Background(), "/dashboard"), `class="layout-dashboard"`, "<h1>Dashboard</h1>", "<p>Screen content</p>")
}

func TestDefaultLayout(t *testing.T) {
	a := NewApp("DefaultLayoutApp")
	a.RegisterScreen(NewScreen("/", &stubComponent{html: render.Raw("<p>Home</p>")}), nil)
	a.RegisterScreen(NewScreen("/about", &stubComponent{html: render.Raw("<p>About</p>")}), nil)
	a.SetDefaultLayout(headerShell("default", &stubComponent{html: render.Raw("<h1>Global Header</h1>")}))
	assertContainsAll(t, renderPageOK(t, a, context.Background(), "/"), `class="layout-default"`, "<h1>Global Header</h1>")
	assertContainsAll(t, renderPageOK(t, a, context.Background(), "/about"), `class="layout-default"`)
}

func TestDefaultLayoutOverride(t *testing.T) {
	a := NewApp("OverrideApp")
	a.SetDefaultLayout(headerShell("default", &stubComponent{html: render.Raw("<h1>Default</h1>")}))
	a.RegisterScreen(NewScreen("/", &stubComponent{html: render.Raw("<p>Home</p>")}), nil)
	a.RegisterScreen(NewScreen("/special", &stubComponent{html: render.Raw("<p>Special</p>")}), headerShell("custom", &stubComponent{html: render.Raw("<h1>Custom</h1>")}))
	assertContainsAll(t, renderPageOK(t, a, context.Background(), "/"), `class="layout-default"`)
	assertContainsAll(t, renderPageOK(t, a, context.Background(), "/special"), `class="layout-custom"`, "<h1>Custom</h1>")
}

func TestStandaloneGroupSkipsDefaultLayout(t *testing.T) {
	a := NewApp("StandaloneApp")
	a.SetDefaultLayout(sidebarShell("app", &stubComponent{html: render.Raw("<nav>App nav</nav>")}))
	admin := NewScreenGroup("/admin/entities", sidebarShell("admin", &stubComponent{html: render.Raw("<nav>Admin nav</nav>")})).Standalone()
	admin.Screen(NewScreen("customers", &stubComponent{html: render.Raw("<p>Customers</p>")}), nil)
	a.Router.ScreenGroup(admin)

	plain := NewScreenGroup("/dash", bareShell("dash"))
	plain.Screen(NewScreen("home", &stubComponent{html: render.Raw("<p>Home</p>")}), nil)
	a.Router.ScreenGroup(plain)

	adminHTML := renderPageOK(t, a, context.Background(), "/admin/entities/customers")
	assertContainsAll(t, adminHTML, "layout-admin")
	assertLacksAll(t, adminHTML, "layout-app")
	assertContainsAll(t, renderPageOK(t, a, context.Background(), "/dash/home"), "layout-app")
}

func TestAppProvideAndInject(t *testing.T) {
	a := NewApp("DIApp")
	_ = a.Provide(&stubService{Value: "app-injected"})
	var tgt struct {
		Service *stubService `inject:""`
	}
	_ = a.Inject(&tgt)
	if tgt.Service == nil || tgt.Service.Value != "app-injected" {
		t.Errorf("got %v", tgt.Service)
	}
}

func TestRenderPageUnregistered(t *testing.T) {
	if _, err := NewApp("EmptyApp").RenderPage(context.Background(), "/nonexistent"); err == nil {
		t.Error("expected error")
	}
}

func TestScreenTypeString(t *testing.T) {
	for _, tt := range []struct {
		t    ScreenType
		want string
	}{
		{ScreenPage, "page"}, {ScreenDrawer, "drawer"}, {ScreenSheet, "sheet"}, {ScreenDialog, "dialog"}, {ScreenType(99), "unknown(99)"},
	} {
		if got := tt.t.String(); got != tt.want {
			t.Errorf("ScreenType(%d) = %q, want %q", tt.t, got, tt.want)
		}
	}
}

func TestLayoutWrapNoHeaderNoFooter(t *testing.T) {
	got := string(sidebarShell("minimal", &stubComponent{html: render.Raw("<nav>Links</nav>")}).WrapCtx(context.Background(), render.Raw("<p>Content</p>")))
	assertContainsAll(t, got, `class="layout-body"`, `aria-label="Sidebar"`)
	assertLacksAll(t, got, `role="banner"`, `role="contentinfo"`)
}

func TestRouteParamsIsolation(t *testing.T) {
	r := NewRouter()
	r.Screen(NewScreen("/users/:id", &stubComponent{html: render.Raw("<p>User</p>")}), nil)
	r.Screen(NewScreen("/posts/:slug", &stubComponent{html: render.Raw("<p>Post</p>")}), nil)
	s1, p1, ok1 := r.Resolve("/users/42")
	s2, p2, ok2 := r.Resolve("/posts/hello-world")
	if !ok1 || p1["id"] != "42" || !ok2 || p2["slug"] != "hello-world" || s1 == s2 {
		t.Fatalf("unexpected resolve: %v %v / %v %v", p1, ok1, p2, ok2)
	}
}

func TestRouteParamsNotMutatedOnSecondResolve(t *testing.T) {
	r := NewRouter()
	r.Screen(NewScreen("/items/:id", &stubComponent{html: render.Raw("<p>Item</p>")}), nil)
	_, p1, _ := r.Resolve("/items/1")
	_, p2, _ := r.Resolve("/items/2")
	if p1["id"] != "1" || p2["id"] != "2" {
		t.Fatalf("params mutated: p1=%v p2=%v", p1, p2)
	}
}

func TestRouterAcceptsBraceParamSyntax(t *testing.T) {
	r := NewRouter()
	r.Screen(NewScreen("/products/{slug}", &stubComponent{html: render.Raw("<p>Product</p>")}), nil)
	if s, p, ok := r.Resolve("/products/widget"); !ok || s == nil || p["slug"] != "widget" {
		t.Fatalf("brace param failed: s=%v p=%v ok=%v", s, p, ok)
	}
}

func TestRouterColonParamSyntaxUnchanged(t *testing.T) {
	r := NewRouter()
	r.Screen(NewScreen("/users/:id", &stubComponent{html: render.Raw("<p>User</p>")}), nil)
	if s, p, ok := r.Resolve("/users/42"); !ok || s == nil || p["id"] != "42" {
		t.Fatalf("colon param failed: s=%v p=%v ok=%v", s, p, ok)
	}
}

func TestRenderPageRunsLoaderBeforeRender(t *testing.T) {
	a := NewApp("LoaderApp")
	obs := &loadObs{}
	a.Register("/p", &loaderComponent{obs: obs, body: "after-load"}, nil)
	type ctxKey struct{}
	ctx := context.WithValue(context.Background(), ctxKey{}, "marker")
	got := renderPageOK(t, a, ctx, "/p")
	if obs.calls != 1 || obs.gotCtx == nil || obs.gotCtx.Value(ctxKey{}) != "marker" {
		t.Fatalf("loader obs = %+v", obs)
	}
	assertContainsAll(t, got, "after-load", `data-loaded="1"`)
}

func TestRenderPagePropagatesLoadError(t *testing.T) {
	a := NewApp("LoaderApp")
	want := errors.New("boom")
	a.Register("/p", &loaderComponent{failWith: want}, nil)
	if _, err := a.RenderPage(context.Background(), "/p"); !errors.Is(err, want) {
		t.Errorf("err = %v, want %v", err, want)
	}
}

func TestRenderPartialRunsLoader(t *testing.T) {
	a := NewApp("LoaderApp")
	obs := &loadObs{}
	a.Register("/p", &loaderComponent{obs: obs, body: "partial"}, nil)
	if _, err := a.RenderPartial(context.Background(), "/p"); err != nil || obs.calls != 1 {
		t.Fatalf("RenderPartial err=%v calls=%d", err, obs.calls)
	}
}

func TestRenderPageNoContextStillWorks(t *testing.T) {
	a := NewApp("LoaderApp")
	obs := &loadObs{}
	a.Register("/p", &loaderComponent{obs: obs, body: "no-ctx"}, nil)
	renderPageOK(t, a, context.Background(), "/p")
	if obs.gotCtx == nil {
		t.Error("expected non-nil context")
	}
}

// --- DI, Document shell, Embed layout, ID namespace & Layout tests ---

type diTestConfig struct{ Env string }
type diTestLogger struct{ Prefix string }
type diTestDB struct{ DSN string }

type diTestService struct {
	Log *diTestLogger `inject:""`
	DB  *diTestDB     `inject:""`
}

func TestDI_AppProvideAndResolve(t *testing.T) {
	a := NewApp("test")
	if err := a.Provide(func() *diTestConfig { return &diTestConfig{Env: "testing"} }); err != nil {
		t.Fatalf("Provide: %v", err)
	}
	var cfg *diTestConfig
	if err := a.Container.Resolve(&cfg); err != nil || cfg.Env != "testing" {
		t.Fatalf("Resolve = %+v err=%v", cfg, err)
	}
}

func TestDI_AppInject(t *testing.T) {
	a := NewApp("test")
	if err := a.Provide(&diTestLogger{Prefix: "app"}); err != nil {
		t.Fatalf("Provide logger: %v", err)
	}
	if err := a.Provide(&diTestDB{DSN: "test://db"}); err != nil {
		t.Fatalf("Provide db: %v", err)
	}
	svc := &diTestService{}
	if err := a.Inject(svc); err != nil || svc.Log == nil || svc.Log.Prefix != "app" || svc.DB == nil || svc.DB.DSN != "test://db" {
		t.Fatalf("Inject = %+v err=%v", svc, err)
	}
}

func TestDocShellMarksOutermostLayerOnly(t *testing.T) {
	a := NewApp("t").WithLang("es").WithSkipLabel("Saltar al contenido principal")
	a.SetDefaultLayout(headerShell("site", NewStaticComponent("SITE")))
	g := NewScreenGroup("/docs", sidebarShell("docs", NewStaticComponent("NAV")))
	g.Screen(NewScreen("a", &stubComponent{html: render.Raw("A")}), nil)
	a.Router.ScreenGroup(g)

	res, err := a.RenderPageResult(context.Background(), "/docs/a")
	if err != nil {
		t.Fatal(err)
	}
	s := string(res.HTML)
	if strings.Count(s, "data-cui-lang") != 1 || strings.Count(s, "data-cui-skip-label") != 1 {
		t.Errorf("expected single doc markers:\n%s", s)
	}
	assertContainsAll(t, openingTag(s, strings.Index(s, `data-cui-layout-key="l:site"`)), `data-cui-lang="es"`, "data-cui-skip-label")
	assertLacksAll(t, openingTag(s, strings.Index(s, `data-cui-layout-key="g:/docs/:docs"`)), "data-cui-lang")
}

func TestPartialDocShellOnFirstRenderedLayer(t *testing.T) {
	a := NewApp("t").WithLang("es").WithSkipLabel("Saltar al contenido principal")
	a.SetDefaultLayout(headerShell("site", NewStaticComponent("SITE")))
	g := NewScreenGroup("/docs", sidebarShell("docs", NewStaticComponent("NAV")))
	g.Screen(NewScreen("intro", &stubComponent{html: render.Raw("INTRO")}), nil)
	a.Router.ScreenGroup(g)
	a.Register("/about", &stubComponent{html: render.Raw("ABOUT")}, nil)

	res, err := a.RenderPartialFromResult(context.Background(), "/docs/intro", "/about")
	if err != nil {
		t.Fatal(err)
	}
	s := string(res.HTML)
	assertLacksAll(t, s, `data-cui-layout-key="l:site"`)
	if strings.Count(s, "data-cui-lang") != 1 {
		t.Errorf("expected single data-cui-lang:\n%s", s)
	}
	assertContainsAll(t, openingTag(s, strings.Index(s, `data-cui-layout-key="g:/docs/:docs"`)), `data-cui-lang="es"`, "data-cui-skip-label")
}

func TestMarkerOnlyPartialCarriesDocShell(t *testing.T) {
	parent := NewScreenGroup("/settings", sidebarShell("settings", NewStaticComponent("NAV")))
	parent.SubGroup("advanced", nil).Screen(NewScreen("security", &stubComponent{html: render.Raw("SEC")}), nil)
	parent.Screen(NewScreen("base", &stubComponent{html: render.Raw("BASE")}), nil)
	a := NewApp("t").WithLang("fr")
	a.Router.ScreenGroup(parent)

	res, err := a.RenderPartialFromResult(context.Background(), "/settings/advanced/security", "/settings/base")
	if err != nil {
		t.Fatal(err)
	}
	s := string(res.HTML)
	if strings.Count(s, "data-cui-lang") != 1 {
		t.Fatalf("expected single data-cui-lang:\n%s", s)
	}
	assertContainsAll(t, openingTag(s, strings.Index(s, `data-cui-layout-key="g:/settings/advanced/"`)), `data-cui-lang="fr"`)
}

func TestLayoutlessDocShellOnMain(t *testing.T) {
	a := NewApp("t").WithLang("fr").WithSkipLabel("Aller au contenu principal")
	a.RegisterScreen(NewScreen("/x", &stubComponent{html: render.Raw("X")}), nil)
	res, err := a.RenderPageResult(context.Background(), "/x")
	if err != nil {
		t.Fatal(err)
	}
	assertContainsAll(t, openingTag(string(res.HTML), strings.Index(string(res.HTML), "<main")), `data-cui-lang="fr"`, "data-cui-skip-label")
}

func TestBarePartialHasNoDocShellMarkers(t *testing.T) {
	g := NewScreenGroup("/docs", sidebarShell("docs", NewStaticComponent("NAV")))
	g.Screen(NewScreen("a", &stubComponent{html: render.Raw("A")}), nil)
	g.Screen(NewScreen("b", &stubComponent{html: render.Raw("B")}), nil)
	a := NewApp("t").WithLang("es")
	a.Router.ScreenGroup(g)
	res, err := a.RenderPartialFromResult(context.Background(), "/docs/b", "/docs/a")
	if err != nil {
		t.Fatal(err)
	}
	assertLacksAll(t, string(res.HTML), "data-cui-lang", "data-cui-skip-label")
}

func TestLayoutlessPartialForcesFullOnLangChange(t *testing.T) {
	a := NewApp("t").WithLangFunc(func(p string) string {
		if strings.HasPrefix(p, "/es/") {
			return "es"
		}
		return ""
	})
	a.Register("/en/x", &stubComponent{html: render.Raw("EN")}, nil)
	a.Register("/en/y", &stubComponent{html: render.Raw("EN2")}, nil)
	a.Register("/es/x", &stubComponent{html: render.Raw("ES")}, nil)

	res, err := a.RenderPartialFromResult(context.Background(), "/es/x", "/en/x")
	if err != nil || res.SwapLayer != "doc:es" {
		t.Fatalf("SwapLayer=%q err=%v", res.SwapLayer, err)
	}
	assertLacksAll(t, string(res.HTML), "data-cui-lang")
	if same, err := a.RenderPartialFromResult(context.Background(), "/en/y", "/en/x"); err != nil || same.SwapLayer != "" {
		t.Errorf("same-lang SwapLayer=%q err=%v", same.SwapLayer, err)
	}
}

func TestEmbedLayoutIsNotViewportTall(t *testing.T) {
	out := string(EmbedLayout().WrapCtx(context.Background(), "<p>body</p>"))
	assertLacksAll(t, out, `class="layout-body"`, `data-cui-comp="ui-shell"`)
	assertContainsAll(t, out, "<p>body</p>")
}

func TestEmbedLayoutCSSMatchesTheEmittedLayoutName(t *testing.T) {
	l := EmbedLayout()
	if l.Name != EmbedLayoutName {
		t.Fatalf("Name = %q, want %q", l.Name, EmbedLayoutName)
	}
	out := string(l.WrapCtx(context.Background(), "<p>body</p>"))
	assertContainsAll(t, out, `class="layout-`+EmbedLayoutName+`"`, `data-cui-layout="`+EmbedLayoutName+`"`)
}

func TestEmbedLayoutHasNoChrome(t *testing.T) {
	out := string(EmbedLayout().WrapCtx(context.Background(), "<p>body</p>"))
	if strings.Count(out, "<main") != 1 {
		t.Fatalf("expected 1 <main>:\n%s", out)
	}
	assertLacksAll(t, out, "<header", "<footer", "<nav")
}

func TestIDNamespaceIsOneToOne(t *testing.T) {
	seen := map[string]string{}
	for _, a := range []string{
		"l:shell#aside", "l:shell#aside-a", "l:shell#aside_a", "l:shell#Aside",
		"l:a-b#c", "l:a#b-c", "g:/g:l:a#b", "l:shell#aside-",
	} {
		ns := idNamespace(a)
		if prev, ok := seen[ns]; ok {
			t.Errorf("%q and %q share namespace %q", prev, a, ns)
		}
		seen[ns] = a
	}
	if got := idNamespace("l:shell#aside"); got != "shell-aside" {
		t.Errorf("got %q, want shell-aside", got)
	}
}

func TestOutletAndIslandNamespacesDiffer(t *testing.T) {
	page := render.WithIDScope(context.Background())
	for _, addr := range []string{"l:shell#aside", "l:shell#aside-a"} {
		outlet := render.UniqueID(outletIDs(page, addr), "features")
		for _, island := range []string{addr, idNamespace(addr), "l-shell-aside", "l_3ashell_23aside-a"} {
			if got := render.UniqueID(render.WithIDNamespace(render.WithIDScope(context.Background()), island), "features"); got == outlet {
				t.Errorf("island %q and outlet %q collide on %q", island, addr, got)
			}
		}
	}
}

func TestRouteAreaContentsKeepsSwapAddress(t *testing.T) {
	tree := &LayoutTree{ctx: context.Background(), key: "docs", spec: &LayoutSpec{Areas: []AreaSpec{{Name: "header", Contents: true}}}}
	out := string(tree.RouteArea("header", func(context.Context, Match) render.HTML { return render.Raw("<header>Navigation</header>") }))
	assertContainsAll(t, out, `data-cui-area="docs~header"`, `data-cui-comp="cui-layout-area"`, `<header>Navigation</header>`)
}

type layoutCtxKey struct{}

type ctxChrome struct {
	component.ContextOnly
	prefix string
}

func (c ctxChrome) RenderCtx(ctx context.Context) render.HTML {
	v, _ := ctx.Value(layoutCtxKey{}).(string)
	return render.Raw(c.prefix + ":" + v)
}

func TestLayoutChromeReceivesContext(t *testing.T) {
	a := NewApp("ctxchrome")
	a.RegisterScreen(NewScreen("/p", &stubComponent{html: render.Raw("BODY")}),
		chromeShell("main", ctxChrome{prefix: "HEADER"}, ctxChrome{prefix: "SIDEBAR"}, ctxChrome{prefix: "FOOTER"}))
	ctx := context.WithValue(context.Background(), layoutCtxKey{}, "ada")
	assertContainsAll(t, renderPageOK(t, a, ctx, "/p"), "SIDEBAR:ada", "HEADER:ada", "FOOTER:ada")
}

func TestLayoutNamesAreAddresses(t *testing.T) {
	for _, name := range []string{"", "main shell", "side#bar", "left~right", "café", "line\nbreak", "x;y"} {
		t.Run("layout/"+name, func(t *testing.T) { panicMsg(t, func() { NewLayout(name, LayoutSpec{}, nil) }) })
		t.Run("area/"+name, func(t *testing.T) {
			panicMsg(t, func() { NewLayout("shell", LayoutSpec{Areas: []AreaSpec{{Name: name}}}, nil) })
		})
	}
	assertPanicContains(t, func() { NewLayout("shell", LayoutSpec{Areas: []AreaSpec{{Name: "crumbs"}, {Name: "crumbs"}}}, nil) }, "crumbs")
	l := NewLayout("0Root-_", LayoutSpec{Areas: []AreaSpec{{Name: "3Aside-_", Transition: Crossfade(time.Millisecond)}}}, nil)
	assertContainsAll(t, string(l.TransitionCSS()), "vt-0Root-_-3Aside-_")
}

// --- Language, SkipLabel, Request & Status tests ---

type langScreen struct{ lang string }

func (s *langScreen) Render() render.HTML { return render.Raw("<p>hola</p>") }
func (s *langScreen) ScreenLang() string  { return s.lang }

type loadLangScreen struct{ lang string }

func (s *loadLangScreen) Render() render.HTML        { return render.Raw("<p>olá</p>") }
func (s *loadLangScreen) ScreenLang() string         { return s.lang }
func (s *loadLangScreen) Load(context.Context) error { s.lang = "pt-BR"; return nil }

func TestRenderPageUsesConfiguredLang(t *testing.T) {
	a := NewApp("LangApp").WithLang("fr")
	a.RegisterScreen(NewScreen("/", &stubComponent{html: render.Raw("<p>bonjour</p>")}), nil)
	assertContainsAll(t, renderPageOK(t, a, context.Background(), "/"), `<html dir="ltr" lang="fr">`)
}

func TestRenderPageDefaultsToEnglishLang(t *testing.T) {
	a := NewApp("LangApp")
	a.RegisterScreen(NewScreen("/", &stubComponent{html: render.Raw("<p>hi</p>")}), nil)
	assertContainsAll(t, renderPageOK(t, a, context.Background(), "/"), `<html dir="ltr" lang="en">`)
}

func TestLangFuncResolvesPerRoute(t *testing.T) {
	a := NewApp("LangApp").WithLang("en").WithLangFunc(func(p string) string {
		if strings.HasPrefix(p, "/es/") {
			return "es"
		}
		return ""
	})
	a.RegisterScreen(NewScreen("/docs", &stubComponent{html: render.Raw("<p>hi</p>")}), nil)
	a.RegisterScreen(NewScreen("/es/docs", &stubComponent{html: render.Raw("<p>hola</p>")}), nil)
	assertContainsAll(t, renderPageOK(t, a, context.Background(), "/docs"), `<html dir="ltr" lang="en">`)
	assertContainsAll(t, renderPageOK(t, a, context.Background(), "/es/docs"), `<html dir="ltr" lang="es">`)
}

func TestLangFuncEmptyResultFallsBackToLang(t *testing.T) {
	a := NewApp("LangApp").WithLang("fr").WithLangFunc(func(string) string { return "" })
	a.RegisterScreen(NewScreen("/", &stubComponent{html: render.Raw("<p>bonjour</p>")}), nil)
	assertContainsAll(t, renderPageOK(t, a, context.Background(), "/"), `<html dir="ltr" lang="fr">`)
}

func TestScreenLangerOverridesLangFunc(t *testing.T) {
	a := NewApp("LangApp").WithLang("en").WithLangFunc(func(string) string { return "de" })
	a.RegisterScreen(NewScreen("/", &langScreen{lang: "ja"}), nil)
	assertContainsAll(t, renderPageOK(t, a, context.Background(), "/"), `<html dir="ltr" lang="ja">`)
}

func TestScreenLangerEmptyFallsThrough(t *testing.T) {
	a := NewApp("LangApp").WithLangFunc(func(string) string { return "de" })
	a.RegisterScreen(NewScreen("/", &langScreen{}), nil)
	assertContainsAll(t, renderPageOK(t, a, context.Background(), "/"), `<html dir="ltr" lang="de">`)
}

func TestScreenLangerReadAfterLoad(t *testing.T) {
	a := NewApp("LangApp")
	a.RegisterScreen(NewScreen("/", &loadLangScreen{}), nil)
	assertContainsAll(t, renderPageOK(t, a, context.Background(), "/"), `<html dir="ltr" lang="pt-BR">`)
}

func TestLangIsAttributeEscaped(t *testing.T) {
	a := NewApp("LangApp").WithLangFunc(func(string) string { return `en"><script>alert(1)</script>` })
	a.RegisterScreen(NewScreen("/", &stubComponent{html: render.Raw("<p>hi</p>")}), nil)
	assertLacksAll(t, renderPageOK(t, a, context.Background(), "/"), "<script>")
}

func TestLangFor(t *testing.T) {
	ctx := context.Background()
	if got := NewApp("LangApp").LangFor(ctx, "/anything"); got != "en" {
		t.Errorf("unset = %q, want en", got)
	}
	a := NewApp("LangApp").WithLang("en").WithLangFunc(func(p string) string {
		if p == "/es" {
			return "es"
		}
		return ""
	})
	ar := i18n.WithContext(ctx, i18n.Locale{Tag: "ar"})
	for _, tc := range []struct {
		ctx        context.Context
		path, want string
	}{
		{ctx, "/es", "es"}, {ctx, "/", "en"}, {ar, "/", "ar"}, {ar, "/es", "es"},
	} {
		if got := a.LangFor(tc.ctx, tc.path); got != tc.want {
			t.Errorf("LangFor(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
}

func TestDocumentDirFollowsLang(t *testing.T) {
	a := NewApp("DirApp")
	a.RegisterScreen(NewScreen("/", &stubComponent{html: render.Raw("<p>مرحبا</p>")}), nil)
	ar := i18n.WithContext(context.Background(), i18n.Locale{Tag: "ar"})
	assertContainsAll(t, renderPageOK(t, a, ar, "/"), `<html dir="rtl" lang="ar"`, `data-cui-dir="rtl"`)
	assertContainsAll(t, renderPageOK(t, a, context.Background(), "/"), `<html dir="ltr" lang="en"`)
}

func TestSkipLabelFor(t *testing.T) {
	for _, tc := range []struct {
		name string
		app  *App
		path string
		want string
	}{
		{"default", NewApp("t"), "/x", "Skip to main content"},
		{"app label", NewApp("t").WithSkipLabel("Zum Inhalt springen"), "/x", "Zum Inhalt springen"},
		{"func wins", NewApp("t").WithSkipLabel("Skip").WithSkipLabelFunc(func(string) string { return "Saltar al contenido principal" }), "/x", "Saltar al contenido principal"},
		{"func empty falls back", NewApp("t").WithSkipLabel("Skip").WithSkipLabelFunc(func(string) string { return "  " }), "/x", "Skip"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.app.SkipLabelFor(context.Background(), tc.path); got != tc.want {
				t.Errorf("SkipLabelFor = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSkipLinkUsesSkipLabelFor(t *testing.T) {
	a := NewApp("t").WithSkipLabelFunc(func(p string) string {
		if strings.HasPrefix(p, "/es/") {
			return "Saltar al contenido principal"
		}
		return ""
	})
	a.RegisterScreen(NewScreen("/es/x", &stubComponent{html: render.Raw("<p>hola</p>")}), nil)
	assertContainsAll(t, renderPageOK(t, a, context.Background(), "/es/x"), `data-skip-link`, `>Saltar al contenido principal</a>`)
}

func TestRequestFromContextReturnsNilWhenUnset(t *testing.T) {
	if r := RequestFromContext(context.Background()); r != nil {
		t.Errorf("got %v, want nil", r)
	}
}

func TestWithRequestStoresAndRetrieves(t *testing.T) {
	ctx := WithRequest(context.Background(), httptest.NewRequest("GET", "/x?sort=email&dir=desc", nil))
	got := RequestFromContext(ctx)
	if got == nil || got.URL.Path != "/x" || render.RequestPath(ctx) != "/x" || render.RequestURI(ctx) != "/x?sort=email&dir=desc" {
		t.Fatalf("unexpected request ctx: req=%v path=%q uri=%q", got, render.RequestPath(ctx), render.RequestURI(ctx))
	}
}

func TestWithRequestKeepsEscapedPath(t *testing.T) {
	for _, tc := range []struct{ target, path, uri string }{
		{"/orders%3Fstatus=open", "/orders?status=open", "/orders%3Fstatus=open"},
		{"/docs/a%2Fb?x=1", "/docs/a/b", "/docs/a%2Fb?x=1"},
		{"/caf%C3%A9", "/café", "/caf%C3%A9"},
	} {
		ctx := WithRequest(context.Background(), httptest.NewRequest("GET", tc.target, nil))
		if render.RequestPath(ctx) != tc.path || render.RequestURI(ctx) != tc.uri {
			t.Errorf("%s: path=%q uri=%q", tc.target, render.RequestPath(ctx), render.RequestURI(ctx))
		}
	}
}

func TestWithRequestCarriesOrigin(t *testing.T) {
	secure := httptest.NewRequest("GET", "/x", nil)
	secure.TLS = &tls.ConnectionState{}
	hostless := httptest.NewRequest("GET", "/x", nil)
	hostless.Host = ""
	for _, tc := range []struct {
		name string
		r    *http.Request
		want string
	}{
		{"plain", httptest.NewRequest("GET", "/x", nil), "http://example.com"},
		{"tls", secure, "https://example.com"},
		{"absolute", httptest.NewRequest("GET", "HTTPS://Example.com:8443/x", nil), "https://Example.com:8443"},
		{"no host", hostless, ""},
	} {
		if got := render.RequestOrigin(WithRequest(context.Background(), tc.r)); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestOriginSchemeTrustsOnlyProxies(t *testing.T) {
	proxied := func(target, peer string) *http.Request {
		r := httptest.NewRequest("GET", target, nil)
		r.RemoteAddr = peer + ":4000"
		r.Header.Set("X-Forwarded-Proto", "https")
		return r.WithContext(clientip.WithTrusted(r.Context(), clientip.ParseProxies([]string{"10.0.0.1"})))
	}
	untrusted := httptest.NewRequest("GET", "/x", nil)
	untrusted.Header.Set("X-Forwarded-Proto", "https")
	for _, tc := range []struct {
		name string
		r    *http.Request
		want string
	}{
		{"trusted", proxied("/x", "10.0.0.1"), "https://example.com"},
		{"untrusted peer", proxied("/x", "10.0.0.2"), "http://example.com"},
		{"no proxies", untrusted, "http://example.com"},
		{"absolute", proxied("http://example.com/x", "10.0.0.1"), "http://example.com"},
	} {
		if got := render.RequestOrigin(WithRequest(context.Background(), tc.r)); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestOriginSchemeReadsTrustedProxiesFromCtx(t *testing.T) {
	req := httptest.NewRequest("GET", "/x", nil)
	req.RemoteAddr = "10.0.0.1:4000"
	req.Header.Set("X-Forwarded-Proto", "https")
	trustedCtx := clientip.WithTrusted(context.Background(), clientip.ParseProxies([]string{"10.0.0.1"}))
	if got := render.RequestOrigin(WithRequest(trustedCtx, req)); got != "https://example.com" {
		t.Errorf("ctx trusted: got %q", got)
	}
	otherCtx := clientip.WithTrusted(context.Background(), clientip.ParseProxies([]string{"192.168.0.1"}))
	reqWithApp := req.WithContext(clientip.WithTrusted(req.Context(), clientip.ParseProxies([]string{"10.0.0.1"})))
	if got := render.RequestOrigin(WithRequest(otherCtx, reqWithApp)); got != "http://example.com" {
		t.Errorf("ctx override: got %q", got)
	}
}

func TestQueryFromContextReadsValues(t *testing.T) {
	q := QueryFromContext(WithRequest(context.Background(), httptest.NewRequest("GET", "/x?sort=email&dir=desc&p=3", nil)))
	if q.Get("sort") != "email" || q.Get("dir") != "desc" || q.Get("p") != "3" {
		t.Errorf("query = %v", q)
	}
}

func TestQueryFromContextEmptyWhenNoRequest(t *testing.T) {
	if q := QueryFromContext(context.Background()); len(q) != 0 {
		t.Errorf("got %v", q)
	}
}

func TestWithRequestNilIsNoop(t *testing.T) {
	if r := RequestFromContext(WithRequest(context.Background(), nil)); r != nil {
		t.Errorf("got %v", r)
	}
}

func TestWithRequestPreservesHeaders(t *testing.T) {
	req := httptest.NewRequest("GET", "/x", nil)
	req.Header.Set("X-Something", "value")
	got := RequestFromContext(WithRequest(context.Background(), req))
	if got.Header.Get("X-Something") != "value" || got.Method != http.MethodGet {
		t.Errorf("got header=%q method=%q", got.Header.Get("X-Something"), got.Method)
	}
}

func TestSetStatusFirstWins(t *testing.T) {
	SetStatus(context.Background(), http.StatusNotFound)
	ctx, recorded := TrackStatus(context.Background())
	if recorded() != 0 {
		t.Fatalf("initial = %d", recorded())
	}
	SetStatus(ctx, 99)
	SetStatus(ctx, 1000)
	if recorded() != 0 {
		t.Fatalf("out-of-range = %d", recorded())
	}
	SetStatus(ctx, http.StatusNotFound)
	SetStatus(ctx, http.StatusGone)
	if recorded() != http.StatusNotFound {
		t.Fatalf("recorded = %d, want 404", recorded())
	}
}

// --- Screen contract, Value components, Panic containment & AST hook guard ---

type minimalScreenSpec struct{ title string }

func (m *minimalScreenSpec) Render() render.HTML                { return render.Text("minimal spec content") }
func (m *minimalScreenSpec) ScreenTitle(context.Context) string { return m.title }

type nestedMainScreen struct{}

func (nestedMainScreen) Render() render.HTML {
	return render.Raw(`<main class="content"><p>Nested!</p></main>`)
}
func (nestedMainScreen) ScreenTitle(context.Context) string       { return "Nested" }
func (nestedMainScreen) ScreenDescription(context.Context) string { return "Test nested main" }
func (nestedMainScreen) ScreenType() ScreenType                   { return ScreenPage }

func TestDefaultScreenTypeViaRegister(t *testing.T) {
	a := NewApp("DefaultTypeApp")
	a.Register("/test", &minimalScreenSpec{title: "TestPage"}, nil)
	s, _, ok := a.Router.Resolve("/test")
	if !ok || s.Type != ScreenPage || s.Title != "TestPage" {
		t.Fatalf("screen = %+v ok=%v", s, ok)
	}
}

type describedDrawer struct{}

func (describedDrawer) Render() render.HTML                      { return render.Raw("<p>edit form</p>") }
func (describedDrawer) ScreenTitle(context.Context) string       { return "Edit order" }
func (describedDrawer) ScreenDescription(context.Context) string { return "Change one order" }
func (describedDrawer) ScreenType() ScreenType                   { return ScreenDrawer }
func (describedDrawer) SetParams(map[string]string)              {}

func loadingRoutesApp() (*App, *Layout) {
	a := NewApp("t")
	shell := bareShell("shell")
	a.SetDefaultLayout(shell)
	g := NewScreenGroup("/admin", nil).WithLoading(&Loading{
		Show: LoadingComponent(render.Raw("<p>group wait</p>")), After: 300 * time.Millisecond, Min: 80 * time.Millisecond,
	})
	g.Screen(NewScreen("/admin/users", &stubComponent{html: "USERS"}).WithDescription("All users").WithNoScreenCache(), nil)
	g.Screen(NewScreen("/admin/audit", &stubComponent{html: "AUDIT"}).WithLoading(&Loading{Show: ssrBoomScreen{}}), nil)
	a.Router.ScreenGroup(g)
	a.Register("/orders/:id/edit", describedDrawer{}, nil)
	a.RedirectPattern("/o/:id", "/orders/:id/edit")
	return a, shell
}

func TestRoutesCarryLoadingDescriptionAndPatternRedirects(t *testing.T) {
	a, _ := loadingRoutesApp()
	routes := map[string]RouteEntry{}
	for _, e := range a.Routes() {
		routes[e.Path] = e
	}
	ctx := context.Background()
	users, audit := routes["/admin/users"], routes["/admin/audit"]
	if users.Description != "All users" || !users.NoScreenCache || users.Loading == nil ||
		users.Loading.After != 300 || users.Loading.Min != 80 || users.Loading.HTML(ctx) != "<p>group wait</p>" {
		t.Errorf("users entry = %+v, loading %+v", users, users.Loading)
	}
	if audit.NoScreenCache || audit.Loading == nil || audit.Loading.After != 120 || audit.Loading.Min != 0 || audit.Loading.HTML(ctx) != "" {
		t.Errorf("audit entry = %+v, loading %+v", audit, audit.Loading)
	}
	var none *LoadingManifest
	if none.HTML(ctx) != "" || routes["/orders/:id/edit"].Loading != nil {
		t.Error("a route without a Loading declaration should carry no manifest")
	}
	if e := routes["/orders/:id/edit"]; e.Title != "Edit order" || e.Description != "Change one order" {
		t.Errorf("drawer entry = %+v", e)
	}
	if e := routes["/o/:id"]; e.RedirectTo != "/orders/:id/edit" {
		t.Errorf("pattern redirect entry = %+v", e)
	}
}

func TestRouterHandsBackItsScreensAndRendersThemRaw(t *testing.T) {
	a, shell := loadingRoutesApp()
	if a.Router.GetDefaultLayout() != shell || a.Router.Screens()["/admin/users"].RoutePath() != "/admin/users" {
		t.Error("the router should hand back the registered default layout and screens")
	}
	if !RouteHasParams("/orders/{id}/edit") || RouteHasParams("/admin/users") {
		t.Error("RouteHasParams misreads the patterns")
	}
	raw, err := a.RenderScreenRaw("/orders/7/edit")
	if err != nil || string(raw) != `<div aria-label="Edit order" role="complementary"><p>edit form</p></div>` {
		t.Errorf("RenderScreenRaw = %q, %v", raw, err)
	}
	if _, err := a.RenderScreenRaw("/nope"); err == nil || err.Error() != `app: no screen registered for path "/nope"` {
		t.Errorf("unregistered path error = %v", err)
	}
}

func TestPolicyChainsSkipNilAndRunOutermostFirst(t *testing.T) {
	var order []string
	named := func(name string, kind DecisionKind) Policy {
		return PolicyFunc(func(context.Context) Decision {
			order = append(order, name)
			return Decision{Kind: kind}
		})
	}
	outer := NewScreenGroup("/a", nil).WithPolicy(nil).WithPolicy(named("outer", DecisionAllow))
	inner := outer.SubGroup("/b", nil, named("inner", DecisionAllow))
	scr := NewScreen("/a/b/c", &stubComponent{html: "C"}).WithPolicy(nil).WithPolicy(named("screen", DecisionBlock)).WithPolicy(named("late", DecisionAllow))
	inner.Screen(scr, nil)
	own := scr.PolicyChain()
	if len(own) != 2 || len(EffectivePolicies(scr)) != 4 || EffectivePolicies(nil) != nil || NewScreen("/x", nil).PolicyChain() != nil {
		t.Fatalf("own chain %d, effective %d", len(own), len(EffectivePolicies(scr)))
	}
	own[0] = nil
	if d := ResolvePolicy(context.Background(), scr); d.Kind != DecisionBlock || !slices.Equal(order, []string{"outer", "inner", "screen"}) {
		t.Errorf("decision %v after running %v", d.Kind, order)
	}
	a := NewApp("t")
	if d := a.PatternPolicy(context.Background(), nil); d.Kind != DecisionBlock {
		t.Errorf("PatternPolicy(nil) = %v, want a block", d.Kind)
	}
}

func TestInterceptOverlayCSSAndContextComponent(t *testing.T) {
	assertContainsAll(t, InterceptOverlayCSS(),
		"[data-cui-intercept-overlay] {\n  position: fixed;\n  inset: 0;",
		"z-index: var(--z-modal, 300);",
		"[data-cui-intercept-overlay] > [data-cui-intercept-as=\"drawer\"] {\n  inset-block: 0;\n  inset-inline-end: 0;",
		"border-inline-start: "+style.OverlayBorder+";",
		"[data-cui-intercept-overlay] > * { animation: cui-intercept-in "+style.OverlayEnterDuration+" "+style.OverlayEnterEasing+"; }",
	)
	type who struct{}
	greet := NewContextComponent(func(ctx context.Context) render.HTML {
		name, _ := ctx.Value(who{}).(string)
		return render.Text("hello " + name)
	})
	if got := greet.Render(); got != "hello " {
		t.Errorf("Render without a context = %q", got)
	}
	if got, err := component.SafeRenderCtx(context.WithValue(context.Background(), who{}, "<ada>"), greet); err != nil || got != "hello &lt;ada&gt;" {
		t.Errorf("RenderCtx = %q, %v", got, err)
	}
}

func TestDefaultScreenTypeRenderPage(t *testing.T) {
	a := NewApp("DefaultTypeApp")
	a.Register("/minimal", &minimalScreenSpec{title: "Minimal"}, nil)
	assertContainsAll(t, renderPageOK(t, a, context.Background(), "/minimal"), "<main", "minimal spec content")
}

func TestBareComponentDefaults(t *testing.T) {
	a := NewApp("DescApp")
	a.Register("/desc", &stubComponent{html: render.Raw("<p>desc</p>")}, nil)
	if s, _, ok := a.Router.Resolve("/desc"); !ok || s.Type != ScreenPage {
		t.Fatalf("screen = %+v ok=%v", s, ok)
	}
}

func TestNestedMainWarning(t *testing.T) {
	s := NewScreen("/nested", &nestedMainScreen{})
	warnings := ValidateScreenOutput(s, string(s.Component.Render()))
	if !slices.ContainsFunc(warnings, func(w string) bool { return strings.Contains(w, "<main>") || strings.Contains(w, "nested") }) {
		t.Errorf("expected nested-main warning, got %v", warnings)
	}
}

func TestNoNestedMainWarningForValidScreen(t *testing.T) {
	s := NewScreen("/valid", &stubComponent{html: render.Raw("<p>Valid content</p>")})
	for _, w := range ValidateScreenOutput(s, string(s.Component.Render())) {
		if strings.Contains(w, "main") {
			t.Errorf("unexpected warning: %s", w)
		}
	}
}

func TestNestedMainNotFlaggedForDrawer(t *testing.T) {
	d := NewDrawer("/drawer", &nestedMainScreen{})
	for _, w := range ValidateScreenOutput(d, string(d.Component.Render())) {
		if strings.Contains(w, "main") {
			t.Errorf("drawer flagged nested main: %s", w)
		}
	}
}

type statelessValue struct{}

func (statelessValue) Render() render.HTML { return render.HTML("<p>value ok</p>") }

type wantsInjectionValue struct {
	Svc *struct{} `inject:""`
}

func (wantsInjectionValue) Render() render.HTML { return render.HTML("x") }

type embedsInjectionValue struct{ wantsInjectionValue }

func TestValueComponentEmbeddedInjectFails(t *testing.T) {
	a := NewApp("t")
	a.Register("/", embedsInjectionValue{}, nil)
	if _, err := a.RenderPageResult(context.Background(), "/"); err == nil || !strings.Contains(err.Error(), "inject-tagged") {
		t.Fatalf("err = %v", err)
	}
}

func TestRenderValueComponentStateless(t *testing.T) {
	a := NewApp("t")
	a.Register("/", statelessValue{}, nil)
	res, err := a.RenderPageResult(context.Background(), "/")
	if err != nil {
		t.Fatal(err)
	}
	assertContainsAll(t, string(res.HTML), "value ok")
}

func TestRenderPartialValueComponentStateless(t *testing.T) {
	a := NewApp("t")
	a.Register("/", statelessValue{}, nil)
	res, err := a.RenderPartialResult(context.Background(), "/")
	if err != nil {
		t.Fatal(err)
	}
	assertContainsAll(t, string(res.HTML), "value ok")
}

func TestRenderValueComponentWithInjectTagsFails(t *testing.T) {
	a := NewApp("t")
	a.Register("/", wantsInjectionValue{}, nil)
	_, err := a.RenderPageResult(context.Background(), "/")
	if err == nil {
		t.Fatal("expected error")
	}
	assertContainsAll(t, err.Error(), "wantsInjectionValue", "pointer", "inject-tagged")
}

type brokenRenderBoundary struct{}

func (brokenRenderBoundary) RenderError(error) render.HTML { panic("fallback exploded") }

func TestLayoutRecoveryReportsPanic(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(context.Context)
	}{
		{"build", func(ctx context.Context) {
			containedBuild(ctx, func(context.Context, *LayoutTree) render.HTML { panic("build exploded") }, nil)
		}},
		{"area", func(ctx context.Context) {
			containedArea(ctx, func(context.Context, Match) render.HTML { panic("area exploded") }, Match{})
		}},
		{"fallback", func(ctx context.Context) { containedRenderError(ctx, brokenRenderBoundary{}, nil) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var msgs []string
			tc.run(renderdiag.WithObserver(context.Background(), func(s string) { msgs = append(msgs, s) }))
			if len(msgs) != 1 || !strings.Contains(msgs[0], tc.name+" exploded") {
				t.Fatalf("recovered %s panic unreported: %v", tc.name, msgs)
			}
		})
	}
}

type rawPanicScreen struct{}

func (rawPanicScreen) Render() render.HTML { panic("test: raw boom") }

type boundaryPanicsTwice struct{}

func (boundaryPanicsTwice) Render() render.HTML           { panic("test: render boom") }
func (boundaryPanicsTwice) RenderError(error) render.HTML { panic("test: fallback boom") }

func TestRenderRawLayoutPanicIsTagged(t *testing.T) {
	for _, withLayout := range []bool{true, false} {
		r := NewRouter()
		var l *Layout
		if withLayout {
			l = bareShell("shell")
		}
		r.Screen(NewScreen("/boom", rawPanicScreen{}), l)
		if _, err := r.RenderRaw("/boom"); !errors.Is(err, ErrScreenPanicked) {
			t.Errorf("layout=%v: err=%v, want ErrScreenPanicked", withLayout, err)
		}
	}
}

func TestBoundaryFallbackPanicIsContained(t *testing.T) {
	a := NewApp("boundary-twice")
	a.Register("/boom", boundaryPanicsTwice{}, nil)
	if _, err := a.RenderPageResult(context.Background(), "/boom"); !errors.Is(err, ErrScreenPanicked) {
		t.Fatalf("err=%v, want ErrScreenPanicked", err)
	}
}

type ssrBoomScreen struct{}

func (ssrBoomScreen) Render() render.HTML { panic("test: screen render boom") }

type ssrBoomCtxScreen struct{ component.ContextOnly }

func (ssrBoomCtxScreen) RenderCtx(context.Context) render.HTML { panic("test: screen ctx render boom") }

type ssrLoadBoom struct{}

func (*ssrLoadBoom) Load(context.Context) error { panic("test: screen load boom") }
func (*ssrLoadBoom) Render() render.HTML        { return render.Text("loaded") }

type ssrTitleBoom struct{ calls int }

func (*ssrTitleBoom) Render() render.HTML { return render.Text("titled") }
func (c *ssrTitleBoom) ScreenTitle(context.Context) string {
	c.calls++
	if c.calls > 1 {
		panic("test: screen title boom")
	}
	return "first"
}

func ssrNoPanic(t *testing.T, tag, what string, f func()) {
	t.Helper()
	var escaped any
	func() {
		defer func() { escaped = recover() }()
		f()
	}()
	if escaped != nil {
		t.Errorf("SECURITY: [%s] %s: panic %v escaped", tag, what, escaped)
	}
}

func checkSSRRenderArm(t *testing.T, tag, what string, layout bool, comp component.Component, run func(*App) error, wantSentinel bool) {
	t.Helper()
	a := NewApp(what)
	if layout {
		a.SetDefaultLayout(bareShell("ctl"))
	}
	a.Register("/", comp, nil)
	ssrNoPanic(t, tag, what, func() {
		err := run(a)
		if err == nil {
			t.Errorf("%s: expected error, got nil", what)
		} else if wantSentinel && !errors.Is(err, ErrScreenPanicked) {
			t.Errorf("%s: err = %v, want ErrScreenPanicked", what, err)
		}
	})
}

func TestSSRPipelineContainsHostHookPanics(t *testing.T) {
	ctx := context.Background()
	page := func(a *App) error { _, err := a.RenderPageResult(ctx, "/"); return err }
	partial := func(a *App) error { _, err := a.RenderPartialResult(ctx, "/"); return err }
	overlay := func(a *App) error { _, err := a.RenderOverlayResult(ctx, "/", "", ScreenDrawer); return err }

	checkSSRRenderArm(t, "ssr-containment", "no-layout Render", false, ssrBoomScreen{}, page, true)
	checkSSRRenderArm(t, "ssr-containment", "no-layout RenderCtx", false, ssrBoomCtxScreen{}, page, true)
	checkSSRRenderArm(t, "ssr-containment", "with-layout Render", true, ssrBoomScreen{}, page, false)
	checkSSRRenderArm(t, "ssr-containment", "overlay Render", true, ssrBoomScreen{}, overlay, true)
	checkSSRRenderArm(t, "ssr-loadhook", "page Load", true, &ssrLoadBoom{}, page, false)
	checkSSRRenderArm(t, "ssr-loadhook", "partial Load", true, &ssrLoadBoom{}, partial, false)

	ssrNoPanic(t, "ssr-containment", "Screen.Render", func() {
		assertContainsAll(t, string(NewScreen("/x", ssrBoomScreen{}).Render()), "cui-render-error")
	})

	aTitle := NewApp("ssr-title")
	aTitle.SetDefaultLayout(bareShell("ctl"))
	aTitle.Register("/", &ssrTitleBoom{}, nil)
	ssrNoPanic(t, "ssr-loadhook", "2nd-call ScreenTitle", func() {
		res, err := aTitle.RenderPageResult(ctx, "/")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		assertContainsAll(t, string(res.HTML), "titled")
	})
}

var hookAllowlist = map[string]string{
	"screen.go:Render": "(*Screen).Render delegates to (*Screen).RenderCtx, which nets via component.SafeRenderCtx",
}

func TestHostRenderHooksAreNetted(t *testing.T) {
	for _, pkgDir := range []string{".", filepath.Join("..", "widget"), filepath.Join("..", "widget", "preset")} {
		files, err := filepath.Glob(filepath.Join(pkgDir, "*.go"))
		if err != nil {
			t.Fatalf("scan %s: %v", pkgDir, err)
		}
		for _, path := range files {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", path, err)
			}
			for _, v := range unnettedHookCalls(fset, f, filepath.Base(path)) {
				t.Errorf("SECURITY: [ssr-hook-unnetted] %s:%d %s outside containment (key %q)", filepath.Base(path), v.line, v.shape, v.key)
			}
		}
	}
}

type hookSite struct {
	line       int
	shape, key string
	pos        token.Pos
}

type fnRange struct {
	pos, end token.Pos
	isDecl   bool
	name     string
}

func resolveHookEnclosure(h hookSite, fns []fnRange, recovers []token.Pos, file string) (bool, string) {
	netted, key := false, file+":<toplevel>"
	for _, fn := range fns {
		if fn.pos > h.pos || h.pos > fn.end {
			continue
		}
		if slices.ContainsFunc(recovers, func(r token.Pos) bool { return fn.pos <= r && r <= fn.end }) {
			netted = true
		}
		if fn.isDecl {
			key = file + ":" + fn.name
		}
	}
	return netted, key
}

func inspectHookCall(fset *token.FileSet, v *ast.CallExpr, recovers *[]token.Pos, hooks *[]hookSite) {
	if id, ok := v.Fun.(*ast.Ident); ok && id.Name == "recover" && len(v.Args) == 0 {
		*recovers = append(*recovers, v.Pos())
	}
	if sel, ok := v.Fun.(*ast.SelectorExpr); ok {
		if shape, ok := hookShape(sel, v); ok {
			*hooks = append(*hooks, hookSite{line: fset.Position(v.Pos()).Line, shape: shape, pos: v.Pos()})
		}
	}
}

func unnettedHookCalls(fset *token.FileSet, f *ast.File, file string) []hookSite {
	var fns []fnRange
	var recovers []token.Pos
	var hooks []hookSite
	ast.Inspect(f, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.FuncDecl:
			fns = append(fns, fnRange{v.Pos(), v.End(), true, v.Name.Name})
		case *ast.FuncLit:
			fns = append(fns, fnRange{v.Pos(), v.End(), false, "<literal>"})
		case *ast.CallExpr:
			inspectHookCall(fset, v, &recovers, &hooks)
		}
		return true
	})
	var out []hookSite
	for _, h := range hooks {
		netted, key := resolveHookEnclosure(h, fns, recovers, file)
		if _, allowed := hookAllowlist[key]; !netted && !allowed {
			h.key = key
			out = append(out, h)
		}
	}
	return out
}

func hookShape(sel *ast.SelectorExpr, call *ast.CallExpr) (string, bool) {
	switch {
	case sel.Sel.Name == "Render" && len(call.Args) == 0:
		return ".Render()", true
	case sel.Sel.Name == "RenderCtx" && len(call.Args) >= 1:
		return ".RenderCtx(...)", true
	case sel.Sel.Name == "Load" && len(call.Args) == 1:
		if id, ok := call.Args[0].(*ast.Ident); ok && id.Name == "ctx" {
			return ".Load(ctx)", true
		}
	}
	return "", false
}
