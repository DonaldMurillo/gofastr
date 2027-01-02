package app

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// --- Shared routing test helpers & stubs ---

type nakedComp struct{}

func (nakedComp) Render() render.HTML { return render.HTML("<p>naked</p>") }

type paramComp struct{ got map[string]string }

func (p *paramComp) SetParams(params map[string]string) { p.got = params }
func (p *paramComp) Render() render.HTML                { return render.HTML("<p>param</p>") }

type catchScreen struct{ got map[string]string }

func (s *catchScreen) SetParams(p map[string]string) { s.got = p }
func (s *catchScreen) Render() render.HTML           { return render.HTML("<p>catch</p>") }

type matchParamComp struct{ stubComponent }

func (m *matchParamComp) SetParams(map[string]string) {}

type ixList struct{ component.ContextOnly }

func (s *ixList) RenderCtx(context.Context) render.HTML { return render.Text("LIST") }

type ixDetail struct {
	component.ContextOnly
	id string
}

func (s *ixDetail) SetParams(p map[string]string)      { s.id = p["id"] }
func (s *ixDetail) ScreenTitle(context.Context) string { return "Product" }
func (s *ixDetail) RenderCtx(ctx context.Context) render.HTML {
	out := "DETAIL " + s.id
	if as, ok := OverlayFromContext(ctx); ok {
		out += " AS " + as.String()
	}
	return render.Text(out)
}

type ixCreate struct{ component.ContextOnly }

func (s *ixCreate) RenderCtx(ctx context.Context) render.HTML {
	q := OverlayOriginQueryFromContext(ctx)
	if q != nil {
		q.Set("tab", "mutated")
		q = OverlayOriginQueryFromContext(ctx)
	}
	return render.Text("CREATE FROM [" + OverlayOriginFromContext(ctx) + "] Q[" + q.Encode() + "]")
}

func panicMsg(t *testing.T, fn func()) string {
	t.Helper()
	var msg string
	func() {
		defer func() {
			if r := recover(); r != nil {
				msg = fmt.Sprint(r)
			}
		}()
		fn()
	}()
	if msg == "" {
		t.Fatal("expected panic, got none")
	}
	return msg
}

func assertPanicContains(t *testing.T, fn func(), wants ...string) {
	t.Helper()
	msg := panicMsg(t, fn)
	assertContainsAll(t, msg, wants...)
}

func assertRedirect(t *testing.T, a *App, path, want string, wantOK bool) {
	t.Helper()
	if got, ok := a.ResolveRedirect(path); ok != wantOK || got != want {
		t.Errorf("ResolveRedirect(%q) = %q, %v; want %q, %v", path, got, ok, want, wantOK)
	}
}

func ixApp(t *testing.T) *App {
	t.Helper()
	a := NewApp("ix")
	a.Register("/products", &ixList{}, nil)
	a.Register("/products/:id", &ixDetail{}, nil, InterceptFrom("/products", ScreenDrawer))
	return a
}

func ixCreateApp(t *testing.T) *App {
	t.Helper()
	a := ixApp(t)
	a.Register("/new-product", &ixCreate{}, nil, InterceptFrom("/products", ScreenDrawer, "/products/:id"))
	return a
}

func newMatchRouter() *Router {
	r := NewRouter()
	r.Screen(NewScreen("/session/:sessionId", &matchParamComp{stubComponent{html: render.HTML("<p>session</p>")}}), nil)
	r.Screen(NewScreen("/session/:sessionId/operator", &matchParamComp{stubComponent{html: render.HTML("<p>operator</p>")}}), nil)
	r.Screen(NewScreen("/about", &stubComponent{html: render.HTML("<p>about</p>")}), nil)
	return r
}

func assertMatch(t *testing.T, r *Router, path, wantScreen, paramKey, wantParam string) Match {
	t.Helper()
	m, ok := r.MatchFor(path)
	if !ok {
		t.Fatalf("expected match for %q", path)
	}
	if m.ScreenID() != wantScreen {
		t.Errorf("ScreenID = %q, want %q", m.ScreenID(), wantScreen)
	}
	if paramKey != "" && m.Param(paramKey) != wantParam {
		t.Errorf("Param(%q) = %q, want %q", paramKey, m.Param(paramKey), wantParam)
	}
	return m
}

// --- Catch-all, constraints, guards & group paths ---

func checkCatchAllEmpty(t *testing.T, pattern string) {
	t.Helper()
	r := NewRouter()
	r.Screen(NewScreen(pattern, &catchScreen{}), nil)
	for _, path := range []string{"/", "//", "///", "/docs", "/docs/", "/docs///"} {
		if _, params, ok := r.Resolve(path); ok && params["rest"] == "" {
			t.Errorf("%q matched %q with empty remainder", pattern, path)
		}
	}
	prefix := ""
	if pattern == "/docs/{rest...}" {
		prefix = "/docs"
	}
	for _, rem := range []string{"leaf", "leaf/twig", "%2F", "%252F"} {
		if _, params, ok := r.Resolve(prefix + "/" + rem); !ok || params["rest"] == "" {
			t.Errorf("%q refused nonempty remainder %q", pattern, rem)
		}
	}
}

func TestCatchAllRefusesEmptyRemainder(t *testing.T) {
	for _, pattern := range []string{"/{rest...}", "/docs/{rest...}"} {
		t.Run(pattern, func(t *testing.T) { checkCatchAllEmpty(t, pattern) })
	}
	a := NewApp("redirect")
	a.RedirectPattern("/{rest...}", "/target/{rest...}")
	for _, path := range []string{"/", "//", "///"} {
		if target, ok := a.Router.resolveRedirectOnce(path); ok {
			t.Errorf("empty root remainder redirected %q to %q", path, target)
		}
	}
}

func TestGroupPathsStayInsidePrefix(t *testing.T) {
	for _, tc := range []struct{ prefix, path string }{
		{"/settings", "/legal"},
		{"/settings", "/settings-old/profile"},
		{"/settings", "/settings2"},
		{"/settings", "/"},
		{"/projects/{project}", "/projects/{other}/tasks"},
	} {
		t.Run(tc.prefix+tc.path, func(t *testing.T) {
			g := NewScreenGroup(tc.prefix, nil)
			panicMsg(t, func() { g.Screen(NewScreen(tc.path, NewStaticComponent("body")), nil) })
		})
	}
	for _, tc := range []struct{ prefix, path, want string }{
		{"/settings", "/settings", "/settings"},
		{"/settings", "/settings/", "/settings/"},
		{"/settings", "profile", "/settings/profile"},
		{"/settings", "/settings/profile", "/settings/profile"},
		{"/", "/legal", "/legal"},
		{"", "/legal", "/legal"},
		{"/projects/{project}", "/projects/:project/tasks", "/projects/:project/tasks"},
		{"/projects/:project", "/projects/{project}/tasks", "/projects/{project}/tasks"},
	} {
		t.Run(tc.prefix+tc.path, func(t *testing.T) {
			g := NewScreenGroup(tc.prefix, nil)
			s := NewScreen(tc.path, NewStaticComponent("body"))
			g.Screen(s, nil)
			if s.Path != tc.want {
				t.Fatalf("path=%q, want %q", s.Path, tc.want)
			}
		})
	}
	child := NewScreenGroup("/settings", nil).SubGroup("advanced", nil)
	panicMsg(t, func() { child.Screen(NewScreen("/settings/legal", NewStaticComponent("body")), nil) })
}

func TestNormalizeCatchAllBrace(t *testing.T) {
	if got := normalizeRoutePath("/docs/{path...}"); got != "/docs/:path*" {
		t.Errorf("got %q, want /docs/:path*", got)
	}
}

func TestNormalizeCatchAllColonUnchanged(t *testing.T) {
	if got := normalizeRoutePath("/docs/:path*"); got != "/docs/:path*" {
		t.Errorf("got %q, want /docs/:path*", got)
	}
}

func TestResolveCatchAllSingleSegment(t *testing.T) {
	r := NewRouter()
	r.Screen(NewScreen("/docs/{path...}", &catchScreen{}), nil)
	if _, p, ok := r.Resolve("/docs/getting-started"); !ok || p["path"] != "getting-started" {
		t.Fatalf("Resolve = ok:%v params:%v", ok, p)
	}
}

func TestResolveCatchAllMultiSegment(t *testing.T) {
	r := NewRouter()
	r.Screen(NewScreen("/docs/{path...}", &catchScreen{}), nil)
	if _, p, ok := r.Resolve("/docs/a/b/c"); !ok || p["path"] != "a/b/c" {
		t.Fatalf("Resolve = ok:%v params:%v", ok, p)
	}
}

func TestResolveCatchAllNeedsRemainder(t *testing.T) {
	r := NewRouter()
	r.Screen(NewScreen("/docs/{path...}", &catchScreen{}), nil)
	for _, p := range []string{"/docs", "/docs/"} {
		if _, _, ok := r.Resolve(p); ok {
			t.Errorf("%q must not match catch-all", p)
		}
	}
}

func TestResolveCatchAllWithParamPrefix(t *testing.T) {
	r := NewRouter()
	r.Screen(NewScreen("/shop/:cat/{rest...}", &catchScreen{}), nil)
	if _, p, ok := r.Resolve("/shop/books/a/b"); !ok || p["cat"] != "books" || p["rest"] != "a/b" {
		t.Fatalf("Resolve = ok:%v params:%v", ok, p)
	}
}

func TestResolveFixedLengthBeatsCatchAllByOrder(t *testing.T) {
	r := NewRouter()
	r.Screen(NewScreen("/a/{x}", &paramComp{}), nil)
	r.Screen(NewScreen("/a/{y...}", &catchScreen{}), nil)
	s, p, ok := r.Resolve("/a/b")
	if !ok || p["x"] != "b" {
		t.Fatalf("Resolve(/a/b) = ok:%v params:%v", ok, p)
	}
	if _, isCatch := s.Component.(*catchScreen); isCatch {
		t.Error("/a/b matched catch-all instead of fixed route")
	}
	if _, p2, ok2 := r.Resolve("/a/b/c"); !ok2 || p2["y"] != "b/c" {
		t.Errorf("/a/b/c = ok:%v params:%v", ok2, p2)
	}
}

func TestResolveCatchAllFirstWinsSharedCount(t *testing.T) {
	r := NewRouter()
	r.Screen(NewScreen("/a/{y...}", &catchScreen{}), nil)
	r.Screen(NewScreen("/a/{x}", &paramComp{}), nil)
	s, _, ok := r.Resolve("/a/b")
	if !ok {
		t.Fatal("expected match")
	}
	if _, isCatch := s.Component.(*catchScreen); !isCatch {
		t.Error("catch-all registered first should win /a/b")
	}
}

func TestResolveExactMapBeatsCatchAll(t *testing.T) {
	r := NewRouter()
	r.Screen(NewScreen("/docs/index", &paramComp{}), nil)
	r.Screen(NewScreen("/docs/{path...}", &catchScreen{}), nil)
	s, _, ok := r.Resolve("/docs/index")
	if !ok {
		t.Fatal("expected match")
	}
	if _, isCatch := s.Component.(*catchScreen); isCatch {
		t.Error("exact-map /docs/index should beat catch-all")
	}
}

func TestRegisterCatchAllNotFinalPanics(t *testing.T) {
	r := NewRouter()
	assertPanicContains(t, func() { r.Screen(NewScreen("/docs/{p...}/tail", &catchScreen{}), nil) }, "/docs/:p*/tail", "catch-all")
}

func TestResolveCatchAllDecodesOnce(t *testing.T) {
	r := NewRouter()
	r.Screen(NewScreen("/docs/{path...}", &catchScreen{}), nil)
	for escaped, want := range map[string]string{"/docs/a%252Fb": "a%2Fb", "/docs/a%2Fb/c": "a/b/c", "/docs/50%25": "50%"} {
		if _, p, ok := r.Resolve(RoutePath(escaped)); !ok || p["path"] != want {
			t.Errorf("%s: ok=%v got=%q want=%q", escaped, ok, p["path"], want)
		}
	}
}

func TestConstraintIntMatches(t *testing.T) {
	r := NewRouter()
	r.Screen(NewScreen("/orders/{id:int}", &paramComp{}), nil)
	if _, p, ok := r.Resolve("/orders/42"); !ok || p["id"] != "42" {
		t.Errorf("int match: ok=%v params=%v", ok, p)
	}
}

func TestConstraintIntNonMatchFallsThrough(t *testing.T) {
	r := NewRouter()
	r.Screen(NewScreen("/orders/{id:int}", &paramComp{}), nil)
	if _, _, ok := r.Resolve("/orders/abc"); ok {
		t.Error("/orders/abc must not match /orders/{id:int}")
	}
}

func TestConstraintIntFallsThroughToNextRoute(t *testing.T) {
	r := NewRouter()
	r.Screen(NewScreen("/orders/{id:int}", &paramComp{}), nil)
	r.Screen(NewScreen("/orders/{slug}", &paramComp{}), nil)
	s, p, ok := r.Resolve("/orders/abc")
	if !ok || p["slug"] != "abc" {
		t.Fatalf("fallback: ok=%v params=%v", ok, p)
	}
	if _, isParam := s.Component.(*paramComp); !isParam {
		t.Error("expected second route's screen")
	}
}

func TestConstraintUUIDMatches(t *testing.T) {
	r := NewRouter()
	r.Screen(NewScreen("/u/{id:uuid}", &paramComp{}), nil)
	id := "550e8400-e29b-41d4-a716-446655440000"
	if _, p, ok := r.Resolve("/u/" + id); !ok || p["id"] != id {
		t.Errorf("uuid match: ok=%v params=%v", ok, p)
	}
}

func TestConstraintUUIDNonMatch(t *testing.T) {
	r := NewRouter()
	r.Screen(NewScreen("/u/{id:uuid}", &paramComp{}), nil)
	for _, bad := range []string{"not-a-uuid", "550e8400-e29b-41d4-a716", "xyz"} {
		if _, _, ok := r.Resolve("/u/" + bad); ok {
			t.Errorf("/u/%s must not match uuid", bad)
		}
	}
}

func TestConstraintUnknownPanics(t *testing.T) {
	r := NewRouter()
	assertPanicContains(t, func() { r.Screen(NewScreen("/x/{id:slug}", &paramComp{}), nil) }, "unknown constraint", "slug")
}

func TestConstraintOnCatchAllPanics(t *testing.T) {
	r := NewRouter()
	assertPanicContains(t, func() { r.Screen(NewScreen("/x/{p*:int}", &catchScreen{}), nil) }, "catch-all")
}

func TestConstraintNameStripped(t *testing.T) {
	r := NewRouter()
	r.Screen(NewScreen("/orders/{id:int}", &paramComp{}), nil)
	_, p, _ := r.Resolve("/orders/7")
	if _, ok := p["id:int"]; ok || p["id"] != "7" {
		t.Errorf("params = %v, want id=7 without id:int", p)
	}
}

func TestConstraintSetParamsRawString(t *testing.T) {
	r := NewRouter()
	comp := &paramComp{}
	r.Screen(NewScreen("/n/{x:int}", comp), nil)
	s, p, _ := r.Resolve("/n/123")
	if ps, ok := s.Component.(ParamSetter); ok {
		ps.SetParams(p)
	}
	if comp.got["x"] != "123" {
		t.Errorf("SetParams raw value: got %v", comp.got)
	}
}

func TestConstraintAlphaAndAlnum(t *testing.T) {
	a := NewApp("t")
	a.Register("/u/{handle:alpha}", &basicComp{}, nil)
	a.Register("/u/{handle:alnum}", &basicComp{}, nil)
	for path, want := range map[string]bool{
		"/u/donald": true, "/u/donald42": true, "/u/don-ald": false, "/u/don.png": false, "/u/42": true,
	} {
		if _, _, ok := a.Router.Resolve(path); ok != want {
			t.Errorf("Resolve(%s) = %v, want %v", path, ok, want)
		}
	}
}

func TestConstraintStringRejected(t *testing.T) {
	a := NewApp("t")
	panicMsg(t, func() { a.Register("/x/{v:string}", &basicComp{}, nil) })
}

func TestGuardDynamicNoSetParamsPanics(t *testing.T) {
	r := NewRouter()
	msg := panicMsg(t, func() { r.Screen(NewScreen("/orders/:id", &nakedComp{}), nil) })
	assertContainsAll(t, msg, "/orders/:id", "SetParams", "nakedComp")
	if !strings.HasPrefix(msg, "app:") {
		t.Errorf("panic must start with app:, got %s", msg)
	}
}

func TestGuardDynamicWithSetParamsOK(t *testing.T) {
	r := NewRouter()
	r.Screen(NewScreen("/orders/:id", &paramComp{}), nil)
	if s, _, ok := r.Resolve("/orders/42"); !ok || s == nil {
		t.Fatal("expected to resolve /orders/42")
	}
}

func TestGuardStaticWithSetParamsOK(t *testing.T) {
	NewRouter().Screen(NewScreen("/about", &paramComp{}), nil)
}

func TestGuardStaticWithoutSetParamsOK(t *testing.T) {
	NewRouter().Screen(NewScreen("/about", &nakedComp{}), nil)
}

func TestGuardGroupDynamicNoSetParamsPanics(t *testing.T) {
	g := NewScreenGroup("/admin", bareShell("admin"))
	g.Screen(NewScreen("users/:id", &nakedComp{}), nil)
	assertPanicContains(t, func() { NewRouter().ScreenGroup(g) }, "/admin/users/:id")
}

// --- Intercepts & overlay origin ---

func checkValidInterceptOrigins(t *testing.T, register func(*App, *Screen)) {
	t.Helper()
	for _, tc := range []struct{ pattern, path, canonical string }{
		{"/orders/{id}", "/orders/2", "/orders/:id"},
		{"/orders/:id", "/orders/3", "/orders/:id"},
		{"/teams/{team}/members/{id:int}", "/teams/west/members/7", "/teams/:team/members/:id:int"},
		{"/guides/{rest...}", "/guides/setup/linux", "/guides/:rest*"},
	} {
		for _, also := range []bool{false, true} {
			t.Run(tc.pattern+map[bool]string{false: "/from", true: "/also"}[also], func(t *testing.T) {
				a := NewApp("intercept")
				a.Register(tc.pattern, &ixDetail{}, nil)
				a.Register("/known", &ixList{}, nil)
				ix := &Intercept{From: tc.pattern, As: ScreenSheet}
				if also {
					ix.From, ix.AlsoFrom = "/known", []string{tc.pattern}
				}
				s := NewScreen("/panel", &ixList{})
				s.Intercept = ix
				register(a, s)
				a.Router.ValidateIntercepts()
				got, ok := a.Router.InterceptFor(s.Path, tc.path)
				if !ok || got.As != ScreenSheet || (got.From != tc.canonical && !slices.Contains(got.AlsoFrom, tc.canonical)) {
					t.Fatalf("origin %q: got %+v matched=%v, want %q", tc.path, got, ok, tc.canonical)
				}
			})
		}
	}
}

func checkInvalidInterceptOrigins(t *testing.T, register func(*App, *Screen)) {
	t.Helper()
	for _, tc := range []struct {
		name string
		ix   Intercept
	}{
		{"empty from", Intercept{As: ScreenDrawer}},
		{"relative from", Intercept{From: "orders", As: ScreenDrawer}},
		{"relative also", Intercept{From: "/known", AlsoFrom: []string{"/orders/{id}", "orders"}, As: ScreenDrawer}},
		{"empty also", Intercept{From: "/known", AlsoFrom: []string{""}, As: ScreenDrawer}},
		{"page presentation", Intercept{From: "/known", As: ScreenPage}},
		{"dialog presentation", Intercept{From: "/known", As: ScreenDialog}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewScreen("/panel", &ixList{})
			s.Intercept = &tc.ix
			panicMsg(t, func() { register(NewApp("invalid"), s) })
		})
	}
}

func TestScreenInterceptOrigins(t *testing.T) {
	registrations := []struct {
		name     string
		register func(*App, *Screen)
	}{
		{"router", func(a *App, s *Screen) { a.Router.Screen(s, nil) }},
		{"app", func(a *App, s *Screen) { a.RegisterScreen(s, nil) }},
		{"intercept option", func(a *App, s *Screen) {
			ix := s.Intercept
			a.Register(s.Path, s.Component, nil, InterceptFrom(ix.From, ix.As, ix.AlsoFrom...))
		}},
		{"option", func(a *App, s *Screen) {
			a.Register(s.Path, s.Component, nil, func(target *Screen) { target.Intercept = s.Intercept })
		}},
		{"group", func(a *App, s *Screen) {
			g := NewScreenGroup("/workspace", nil)
			s.Path = "panel"
			g.SubGroup("nested", nil).Screen(s, nil)
			a.Router.ScreenGroup(g)
		}},
	}
	for _, reg := range registrations {
		t.Run(reg.name, func(t *testing.T) {
			checkValidInterceptOrigins(t, reg.register)
			checkInvalidInterceptOrigins(t, reg.register)
		})
	}
}

func TestInterceptFromRejectsBadInput(t *testing.T) {
	for _, tc := range []struct {
		name string
		fn   func()
	}{
		{"relative from", func() { InterceptFrom("products", ScreenDrawer) }},
		{"empty from", func() { InterceptFrom("", ScreenDrawer) }},
		{"relative also", func() { InterceptFrom("/products", ScreenDrawer, "/brands/:id", "brands") }},
		{"page is not an overlay", func() { InterceptFrom("/products", ScreenPage) }},
		{"dialog is not an overlay", func() { InterceptFrom("/products", ScreenDialog) }},
	} {
		t.Run(tc.name, func(t *testing.T) { panicMsg(t, tc.fn) })
	}
}

func TestInterceptForOnlyMatchesDeclaredOrigin(t *testing.T) {
	a := ixApp(t)
	for _, tc := range []struct {
		name, target, origin string
		want                 bool
	}{
		{"declared origin", "/products/42", "/products", true},
		{"origin with query", "/products/42", "/products?page=2&sort=name", true},
		{"different screen", "/products/42", "/products/9", false},
		{"unregistered origin", "/products/42", "/nowhere", false},
		{"empty origin", "/products/42", "", false},
		{"target has no intercept", "/products", "/products", false},
		{"unregistered target", "/nope/1", "/products", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ix, ok := a.Router.InterceptFor(tc.target, tc.origin)
			if ok != tc.want || (ok && ix.As != ScreenDrawer) {
				t.Fatalf("InterceptFor(%q, %q) = %+v, %v; want %v", tc.target, tc.origin, ix, ok, tc.want)
			}
		})
	}
}

func TestOverlayRenderMatchesCanonicalContent(t *testing.T) {
	a := ixApp(t)
	ctx := context.Background()
	page, err := a.RenderPartialResult(ctx, "/products/42")
	if err != nil {
		t.Fatalf("partial: %v", err)
	}
	overlay, err := a.RenderOverlayResult(ctx, "/products/42", "", ScreenDrawer)
	if err != nil {
		t.Fatalf("overlay: %v", err)
	}
	assertContainsAll(t, string(page.HTML), "DETAIL 42")
	assertLacksAll(t, string(page.HTML), "role=")
	assertContainsAll(t, string(overlay.HTML), "DETAIL 42", `role="complementary"`, `aria-label="Product"`)
	if page.Title != "Product" || overlay.Title != "Product" {
		t.Errorf("titles = %q / %q, want Product", page.Title, overlay.Title)
	}
}

func TestOverlayRenderKnowsItsPresentation(t *testing.T) {
	a := ixApp(t)
	ctx := context.Background()
	page, err := a.RenderPartialResult(ctx, "/products/42")
	if err != nil {
		t.Fatal(err)
	}
	assertLacksAll(t, string(page.HTML), " AS ")
	for _, as := range []ScreenType{ScreenDrawer, ScreenSheet} {
		got, err := a.RenderOverlayResult(ctx, "/products/42", "", as)
		if err != nil {
			t.Fatal(err)
		}
		assertContainsAll(t, string(got.HTML), "DETAIL 42 AS "+as.String())
	}
}

func TestRegisterAppliesScreenOptions(t *testing.T) {
	a := ixApp(t)
	scr, ok := a.Router.ScreenByPattern("/products/:id")
	if !ok || scr.Intercept == nil || scr.Intercept.From != "/products" || scr.Intercept.As != ScreenDrawer || scr.Type != ScreenPage {
		t.Fatalf("unexpected screen: ok=%v %+v", ok, scr)
	}
}

func TestInterceptForAlsoFrom(t *testing.T) {
	a := ixCreateApp(t)
	for origin, want := range map[string]bool{"/products": true, "/products/9?tab=related": true, "/nowhere": false, "": false} {
		if _, ok := a.Router.InterceptFor("/new-product", origin); ok != want {
			t.Errorf("InterceptFor(new, %q) = %v, want %v", origin, ok, want)
		}
	}
}

func TestOverlayKnowsItsOrigin(t *testing.T) {
	a := ixCreateApp(t)
	ctx := context.Background()
	for origin, want := range map[string]string{
		"/products/9?tab=related#x":   "CREATE FROM [/products/9] Q[tab=related]",
		"/products?sort=name&dir=asc": "CREATE FROM [/products] Q[dir=asc&amp;sort=name]",
		"/products?bad=%zz":           "CREATE FROM [/products] Q[]",
		"/products#a?b=c":             "CREATE FROM [/products] Q[]",
		"//evil.example/products?x=1": "CREATE FROM [] Q[]",
		`/\evil.example`:              "CREATE FROM [] Q[]",
	} {
		res, err := a.RenderOverlayResult(ctx, "/new-product", origin, ScreenDrawer)
		if err != nil {
			t.Fatal(err)
		}
		assertContainsAll(t, string(res.HTML), want)
	}
	if page, err := a.RenderPartialResult(ctx, "/new-product"); err != nil || !strings.Contains(string(page.HTML), "CREATE FROM [] Q[]") {
		t.Errorf("page render has overlay origin: %s %v", page.HTML, err)
	}
}

func TestOverlayOriginRefusesUnsafePaths(t *testing.T) {
	a := ixCreateApp(t)
	ctx := context.Background()
	res, err := a.RenderOverlayResult(ctx, "/new-product", "/products/9?tab=related", ScreenDrawer)
	if err != nil {
		t.Fatal(err)
	}
	assertContainsAll(t, string(res.HTML), "CREATE FROM [/products/9] Q[tab=related]")
	for _, tc := range []struct{ name, origin string }{
		{"tab-split-protocol-relative", "/\t/evil.example?a=1"},
		{"encoded-double-slash", "/%2F/evil.example?a=1"},
		{"encoded-backslash", "/%5Cevil.example?a=1"},
		{"crlf-control-byte", "/products\r\nX-Injected: 1"},
		{"dot-dot-traversal", "/products/../../admin?a=1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := a.RenderOverlayResult(ctx, "/new-product", tc.origin, ScreenDrawer)
			if err != nil {
				t.Fatal(err)
			}
			assertContainsAll(t, string(res.HTML), "CREATE FROM [] Q[]")
		})
	}
}

// --- Match, PatternPath, RoutePath & router path invariants ---

func TestMatchForReturnsDynamicParams(t *testing.T) {
	m := assertMatch(t, newMatchRouter(), "/session/abc", "/session/:sessionId", "sessionId", "abc")
	if m.Path() != "/session/abc" {
		t.Errorf("Path = %q, want /session/abc", m.Path())
	}
}

func TestMatchForPicksRegisteredRoute(t *testing.T) {
	assertMatch(t, newMatchRouter(), "/session/abc/operator", "/session/:sessionId/operator", "sessionId", "abc")
}

func TestMatchForTrailingSlashKeepsParams(t *testing.T) {
	assertMatch(t, newMatchRouter(), "/session/abc/", "/session/:sessionId", "sessionId", "abc")
}

func TestMatchForStaticRouteHasNoParams(t *testing.T) {
	m := assertMatch(t, newMatchRouter(), "/about", "/about", "", "")
	if m.Param("sessionId") != "" {
		t.Errorf("static route Param = %q, want empty", m.Param("sessionId"))
	}
}

func TestMatchForUnknownPathMisses(t *testing.T) {
	if m, ok := newMatchRouter().MatchFor("/nope"); ok || m.ScreenID() != "" || m.Path() != "" || m.Param("x") != "" {
		t.Errorf("miss = %+v ok=%v, want zero Match", m, ok)
	}
}

func TestMatchFromContextWithoutMatch(t *testing.T) {
	if m, ok := MatchFromContext(context.Background()); ok {
		t.Fatalf("unexpected match: %+v", m)
	}
	if m, ok := MatchFromContext(nil); ok || m.ScreenID() != "" || m.Path() != "" || m.Param("x") != "" {
		t.Error("nil context must yield zero Match")
	}
}

func TestMatchFromContextRoundTrip(t *testing.T) {
	m, ok := newMatchRouter().MatchFor("/session/abc")
	if !ok {
		t.Fatal("expected match")
	}
	if got, ok := MatchFromContext(WithMatch(context.Background(), m)); !ok || got.Param("sessionId") != "abc" {
		t.Errorf("round trip = %+v ok=%v", got, ok)
	}
}

func TestMatchParamsCopiedFromSource(t *testing.T) {
	src := map[string]string{"sessionId": "abc"}
	m := newMatch("/session/:sessionId", "/session/abc", src)
	src["sessionId"] = "tampered"
	if got := m.Param("sessionId"); got != "abc" {
		t.Errorf("Param mutated to %q", got)
	}
}

func TestMatchForMatchesAreIndependent(t *testing.T) {
	r := newMatchRouter()
	first := assertMatch(t, r, "/session/one", "/session/:sessionId", "sessionId", "one")
	second := assertMatch(t, r, "/session/two", "/session/:sessionId", "sessionId", "two")
	if first.Param("sessionId") != "one" || second.Param("sessionId") != "two" {
		t.Errorf("matches shared state: %q / %q", first.Param("sessionId"), second.Param("sessionId"))
	}
}

func TestPatternPathRoutingForm(t *testing.T) {
	for _, c := range []struct {
		pattern string
		params  map[string]string
		want    string
	}{
		{"/items/:id", map[string]string{"id": "a/b"}, "/items/a%2Fb"},
		{"/items/:id", map[string]string{"id": "a%b"}, "/items/a%25b"},
		{"/items/:id:int", map[string]string{"id": "7"}, "/items/7"},
		{"/docs/:rest*", map[string]string{"rest": "x%y/z"}, "/docs/x%25y/z"},
		{"/items/:id", map[string]string{}, "/items/:id"},
		{"/items/:id", map[string]string{"id": "café?"}, "/items/café?"},
	} {
		if got := PatternPath(c.pattern, c.params); got != c.want {
			t.Errorf("PatternPath(%q, %v) = %q, want %q", c.pattern, c.params, got, c.want)
		}
	}
}

func TestRoutePathKeepsEscapedSlash(t *testing.T) {
	for escaped, want := range map[string]string{
		"/orders/a%2Fb": "/orders/a%2Fb", "/orders/a%2fb": "/orders/a%2Fb",
		"/caf%C3%A9": "/café", "/orders/50%25": "/orders/50%25",
		"/orders/a%252Fb": "/orders/a%252Fb", "/plain/path": "/plain/path",
		"/orders/bad%zz": "/orders/bad%25zz", "/orders/s%201/c%2F2": "/orders/s 1/c%2F2",
	} {
		if got := RoutePath(escaped); got != want {
			t.Errorf("RoutePath(%q) = %q, want %q", escaped, got, want)
		}
	}
}

func TestEscapeRoutePathInvertsRoutePath(t *testing.T) {
	for _, escaped := range []string{"/orders/a%2Fb", "/caf%C3%A9", "/orders/50%25", "/orders/a%252Fb", "/plain/path", "/"} {
		if got := EscapeRoutePath(RoutePath(escaped)); got != escaped {
			t.Errorf("EscapeRoutePath(RoutePath(%q)) = %q", escaped, got)
		}
	}
}

func TestResolveKeyWithSlash(t *testing.T) {
	r := NewRouter()
	r.Screen(NewScreen("/orders/a/b", &catchScreen{}), nil)
	r.Screen(NewScreen("/orders/:id", &catchScreen{}), nil)
	r.Screen(NewScreen("/enrollments/:student/:course", &catchScreen{}), nil)
	if s, p, ok := r.Resolve(RoutePath("/orders/a%2Fb")); !ok || s.Path != "/orders/:id" || p["id"] != "a/b" {
		t.Fatalf("/orders/a%%2Fb = %v %v %v", s, p, ok)
	}
	if _, p, ok := r.Resolve(RoutePath("/enrollments/s%2F1/c%25")); !ok || p["student"] != "s/1" || p["course"] != "c%" {
		t.Fatalf("composite params = %v ok=%v", p, ok)
	}
	if s, _, _ := r.Resolve(RoutePath("/orders/a/b")); s == nil || s.Path != "/orders/a/b" {
		t.Fatalf("/orders/a/b must stay static screen, got %v", s)
	}
}

func TestMatchPathIsDecoded(t *testing.T) {
	r := NewRouter()
	r.Screen(NewScreen("/orders/:id", &catchScreen{}), nil)
	if m, ok := r.MatchFor(RoutePath("/orders/a%2Fb")); !ok || m.Path() != "/orders/a/b" || m.Param("id") != "a/b" {
		t.Fatalf("match = %q id=%q ok=%v", m.Path(), m.Param("id"), ok)
	}
}

func TestPathsAreSorted(t *testing.T) {
	r := NewRouter()
	comp := &stubComponent{html: render.Raw("<p>x</p>")}
	for _, p := range []string{"/zeta", "/alpha", "/mid", "/b/:id", "/beta", "/a/:slug", "/omega", "/delta"} {
		r.Screen(NewScreen(p, comp), nil)
	}
	want := []string{"/alpha", "/beta", "/delta", "/mid", "/omega", "/zeta", "/b/:id", "/a/:slug"}
	for range 20 {
		if got := r.Paths(); !slices.Equal(got, want) {
			t.Fatalf("Paths = %q, want %q", got, want)
		}
	}
}

func TestEveryPathFindsItsScreenByPattern(t *testing.T) {
	r := NewRouter()
	for _, p := range []string{"/about", "/docs/", "/items/{slug}/", "/teams/:team/", "/files/{rest...}"} {
		r.Screen(NewScreen(p, &matchParamComp{}), nil)
	}
	for _, p := range r.Paths() {
		if s, ok := r.ScreenByPattern(p); !ok || s == nil {
			t.Errorf("ScreenByPattern(%q) missed", p)
		}
	}
	if _, ok := r.ScreenByPattern("/items/{slug}/"); !ok {
		t.Error("ScreenByPattern missed registered spelling")
	}
	r.ValidateIntercepts()
}

func TestScreenRouterRejectsExactEndMarker(t *testing.T) {
	assertPanicContains(t, func() { NewRouter().Screen(NewScreen("/notes/{$}", &matchParamComp{}), nil) }, "/notes/{$}", "{$} end marker")
}

func TestTrailingSlashOnADynamicPatternIsIgnored(t *testing.T) {
	for _, pair := range [][2]string{{"/items/{id}/", "/items/{id}"}, {"/items/{id}", "/items/:id/"}} {
		a := NewApp("intercept")
		a.Register(pair[0], &ixDetail{}, nil)
		s := NewScreen("/panel", &ixList{})
		s.Intercept = &Intercept{From: pair[1], As: ScreenSheet}
		a.Router.Screen(s, nil)
		a.Router.ValidateIntercepts()
		if _, ok := a.Router.InterceptFor(s.Path, "/items/7"); !ok {
			t.Errorf("screen %q with origin %q: overlay did not open", pair[0], pair[1])
		}
		if !slices.ContainsFunc(a.Routes(), func(e RouteEntry) bool { return e.Path == "/items/:id" }) {
			t.Errorf("screen %q missing from route manifest", pair[0])
		}
	}
}

// --- Redirects & redirect security ---

func TestRedirectKeepsCatchAllSegments(t *testing.T) {
	a := NewApp("redirect")
	a.Register("/help/{rest...}", &catchScreen{}, nil)
	a.RedirectPattern("/docs/{rest...}", "/help/{rest...}")
	for src, want := range map[string]string{
		"/docs/red%2Foak": "/help/red%2Foak", "/docs/red/oak": "/help/red/oak",
		"/docs/red%2Foak/leaves": "/help/red%2Foak/leaves", "/docs/red%252Foak/leaves": "/help/red%252Foak/leaves",
		"/docs/50%25/a%3Fb%23c": "/help/50%25/a%3Fb%23c", "/docs/%2F/%252F": "/help/%2F/%252F",
	} {
		t.Run(src, func(t *testing.T) {
			got, ok := a.ResolveRedirect(RoutePath(src))
			if !ok || got != want {
				t.Fatalf("redirect = %q, %v; want %q", got, ok, want)
			}
			if _, p, ok := a.Router.Resolve(RoutePath(got)); !ok || p["rest"] == "" {
				t.Fatalf("target does not resolve: %q %v", got, p)
			}
		})
	}
}

func TestRedirectKeepsParamBoundaries(t *testing.T) {
	for _, tc := range []struct{ name, from, to, source, want string }{
		{"single to rest", "/old/{key}", "/new/{key...}", "/old/red%2Foak", "/new/red%2Foak"},
		{"rest to single", "/old/{key...}", "/new/{key}", "/old/red%2Foak/leaf", "/new/red%2Foak%2Fleaf"},
		{"prefix and rest", "/old/{locale}/{key...}", "/new/{locale}/{key...}", "/old/en%2FUS/red%2Foak/leaf", "/new/en%2FUS/red%2Foak/leaf"},
		{"constrained prefix", "/old/{id:int}/{key...}", "/new/{id}/{key...}", "/old/%31/red%2Foak", "/new/1/red%2Foak"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := NewApp("redirect")
			a.RedirectPattern(tc.from, tc.to)
			assertRedirect(t, a, RoutePath(tc.source), tc.want, true)
		})
	}
	a := NewApp("redirect")
	a.RedirectPattern("/docs/{rest...}", "/help/{rest...}")
	a.RedirectPattern("/help/{rest...}", "/archive/{rest...}")
	assertRedirect(t, a, RoutePath("/docs/red%2Foak/leaf"), "/archive/red%2Foak/leaf", true)
}

func TestRedirectPatternRefusesShadowsAndDuplicates(t *testing.T) {
	build := func() *App {
		a := NewApp("redir")
		a.Register("/orders/:id", &catchScreen{}, nil)
		a.Register("/files/{rest...}", &catchScreen{}, nil)
		a.Register("/about", &stubComponent{html: "about"}, nil)
		a.RedirectPattern("/o/{id:int}", "/orders/{id}")
		a.RedirectPattern("/d/{rest...}", "/files/{rest...}")
		return a
	}
	for _, tc := range []struct{ from, to, want string }{
		{"/o/{n:int}", "/about", "app: duplicate redirect from /o/:n:int"},
		{"/d/{more...}", "/about", "app: duplicate redirect from /d/:more*"},
		{"/orders/{id}", "/about", "app: redirect from /orders/:id overlaps registered screen /orders/:id"},
		{"/files/a/{rest...}", "/about", "app: redirect from /files/a/:rest* overlaps registered screen /files/:rest*."},
		{"/{page}", "/orders/1", "app: redirect from /:page overlaps registered screen /about. Redirects are consulted before screens"},
		{"/x/{id}", "/orders/{other}", "app: redirect target /orders/:other references param :other not declared in from /x/:id"},
	} {
		assertPanicContains(t, func() { build().RedirectPattern(tc.from, tc.to) }, tc.want)
	}
	a := build()
	a.RedirectPattern("/o/{id}/print", "/orders/{id}")
	a.RedirectPattern("/o/{slug:alpha}", "/about")
	a.RedirectPattern("/d", "/about")
	assertRedirect(t, a, "/o/7", "/orders/7", true)
	assertRedirect(t, a, "/o/7/print", "/orders/7", true)
	assertRedirect(t, a, "/o/seven", "/about", true)
	assertRedirect(t, a, "/d", "/about", true)
}

func TestRedirectCarriesSlashKey(t *testing.T) {
	a := NewApp("redir")
	a.Register("/orders/:id", &catchScreen{}, nil)
	a.RedirectPattern("/o/:id", "/orders/:id")
	assertRedirect(t, a, RoutePath("/o/a%2Fb"), "/orders/a%2Fb", true)
}

func TestRedirectEscapesQueryChars(t *testing.T) {
	a := NewApp("redir")
	a.Register("/orders/:id", &catchScreen{}, nil)
	a.Register("/files/{rest...}", &catchScreen{}, nil)
	a.RedirectPattern("/o/:id", "/orders/:id")
	a.RedirectPattern("/f/{rest...}", "/files/{rest...}")
	for from, want := range map[string]string{
		"/o/a%3Fb": "/orders/a%3Fb", "/o/a%23b": "/orders/a%23b",
		"/f/x/a%3Fb": "/files/x/a%3Fb", "/f/x/a%2523b": "/files/x/a%2523b",
	} {
		assertRedirect(t, a, RoutePath(from), want, true)
	}
}

func TestResolveRedirectRefusesControlBytes(t *testing.T) {
	a := NewApp("t")
	a.RedirectPattern("/old/{rest...}", "/{rest...}")
	for _, p := range []string{"/old/\t/evil.example", "/old/\n/evil.example", "/old/\r/evil.example", "/old/a\x01b", "/old/a\x7fb"} {
		assertRedirect(t, a, p, "", false)
	}
	assertRedirect(t, a, "/old/docs/intro", "/docs/intro", true)
}

func TestRedirectTargetControlBytePanics(t *testing.T) {
	a := NewApp("t")
	for _, bad := range []string{"/\t/evil.com", "/a\nb", "/a\x00b"} {
		assertPanicContains(t, func() { a.Redirect("/old", bad) }, "control byte")
	}
}

func TestRedirectDecodedUnsafeTargetPanics(t *testing.T) {
	for _, bad := range []string{
		"/%2F%2Fevil.com", "/%2Fevil.com", "/%2f%2fevil.com", "/a%5Cb", "/%5Cevil.com",
		"/a%00b", "/a%0db", "/a%0ab", "/a%09b", "/%ZZ", "/a/../b", "/./b", "/a/%2E%2E/b",
	} {
		assertPanicContains(t, func() { NewApp("t").Redirect("/x", bad) }, "safe relative same-app path")
		assertPanicContains(t, func() { NewApp("t").RedirectPattern("/old/{id}", bad+"/{id}") }, "safe relative same-app path")
	}
	okApp := NewApp("t")
	for i, good := range []string{"/new", "/caf%C3%A9", "/docs/a%2Fb", "/out/%2F%2Fevil.com", "/search?q=a+b&next=https%3A%2F%2Fexample.com#top"} {
		okApp.Redirect("/ok-"+string(rune('a'+i)), good)
	}
	okApp.RedirectPattern("/p1/{id}", "/new/{id}")
	okApp.RedirectPattern("/p2/{path...}", "/docs/{path...}")
	okApp.RedirectPattern("/p3/{id}", "/studio/{id}/?view=grid#sec")
}

func TestResolveRedirectRefusesDecodedUnsafeTarget(t *testing.T) {
	a := NewApp("t")
	a.RedirectPattern("/out/{rest...}", "/{rest...}")
	a.Redirect("/via-pattern", "/out/%2F%2Fevil.com")
	for _, tc := range []struct {
		path, want string
		ok         bool
	}{
		{"/out/%2F%2Fevil.com", "", false},
		{"/out/a%5Cb", "", false},
		{"/out/a%09b", "", false},
		{"/via-pattern", "/out/%2F%2Fevil.com", true},
		{"/out/docs/intro", "/docs/intro", true},
	} {
		assertRedirect(t, a, tc.path, tc.want, tc.ok)
	}
}

func TestRedirectExactResolves(t *testing.T) {
	a := NewApp("t")
	a.Redirect("/old", "/new")
	assertRedirect(t, a, "/old", "/new", true)
	assertRedirect(t, a, "/unrelated", "", false)
}

func TestRedirectExactInRoutes(t *testing.T) {
	a := NewApp("t")
	a.Register("/", &stubComponent{html: render.Raw("<p>home</p>")}, nil)
	a.Redirect("/old", "/new")
	entries := a.Routes()
	idx := slices.IndexFunc(entries, func(e RouteEntry) bool { return e.Path == "/old" })
	if idx < 0 || entries[idx].RedirectTo != "/new" {
		t.Fatalf("redirect /old missing or wrong in Routes(): %+v", entries)
	}
}

func TestRedirectEscapedExactSourceInRoutes(t *testing.T) {
	a := NewApp("t")
	a.Redirect("/caf%C3%A9", "/new")
	routes := a.Routes()
	if len(routes) != 1 || routes[0].Path != "/caf%C3%A9" || routes[0].RedirectTo != "/new" {
		t.Fatalf("Routes() = %+v", routes)
	}
	assertRedirect(t, a, routes[0].Path, "/new", true)
}

func TestRedirectPatternParamPassthrough(t *testing.T) {
	a := NewApp("t")
	a.RedirectPattern("/old/{id}", "/new/{id}")
	assertRedirect(t, a, "/old/42", "/new/42", true)
}

func TestRedirectPatternCatchAllPassthrough(t *testing.T) {
	a := NewApp("t")
	a.RedirectPattern("/legacy/{path...}", "/docs/{path...}")
	assertRedirect(t, a, "/legacy/a/b/c", "/docs/a/b/c", true)
}

func TestRedirectCollisionWithScreenPanics(t *testing.T) {
	a := NewApp("t")
	a.Register("/exists", &stubComponent{html: render.Raw("x")}, nil)
	assertPanicContains(t, func() { a.Redirect("/exists", "/elsewhere") }, "collides")
}

func TestRedirectDuplicatePanics(t *testing.T) {
	a := NewApp("t")
	a.Redirect("/old", "/new")
	assertPanicContains(t, func() { a.Redirect("/old", "/other") }, "duplicate")
}

func TestRedirectAbsoluteTargetPanics(t *testing.T) {
	a := NewApp("t")
	for _, bad := range []string{"https://evil.com/x", "//evil.com/x", "http://x"} {
		assertPanicContains(t, func() { a.Redirect("/old", bad) }, "redirect target")
	}
}

func TestRedirectPatternUndeclaredParamPanics(t *testing.T) {
	assertPanicContains(t, func() { NewApp("t").RedirectPattern("/old/{id}", "/new/{other}") }, "other", "not declared")
}

func TestRedirectDynamicFromPanics(t *testing.T) {
	assertPanicContains(t, func() { NewApp("t").Redirect("/old/{id}", "/new") }, "RedirectPattern")
}

func TestScreenOverRedirectPanics(t *testing.T) {
	a := NewApp("t")
	a.Redirect("/taken", "/elsewhere")
	assertPanicContains(t, func() { a.Register("/taken", &stubComponent{html: render.Raw("x")}, nil) }, "collides")
}

func TestResolveRedirectNoMatchForScreen(t *testing.T) {
	a := NewApp("t")
	a.Register("/page", &stubComponent{html: render.Raw("x")}, nil)
	a.Redirect("/old", "/new")
	assertRedirect(t, a, "/page", "", false)
}

func TestRedirectChainResolvesToFinal(t *testing.T) {
	a := NewApp("t")
	a.Redirect("/a", "/b")
	a.Redirect("/b", "/c")
	assertRedirect(t, a, "/a", "/c", true)
}

func TestRedirectCycleFailsClosed(t *testing.T) {
	a := NewApp("t")
	a.Redirect("/a", "/b")
	a.Redirect("/b", "/a")
	assertRedirect(t, a, "/a", "", false)
}

func TestRedirectPatternChainWithSuffixes(t *testing.T) {
	a := NewApp("t")
	a.Redirect("/old", "/middle/42?view=all#section")
	a.RedirectPattern("/middle/{id}", "/studio/{id}/?view=grid")
	a.Redirect("/studio/42/", "/new")
	assertRedirect(t, a, "/old", "/new?view=grid#section", true)
}

func TestRedirectChainPathAndFragment(t *testing.T) {
	for _, c := range []struct{ name, middle, next, want string }{
		{"fragment-precedence", "/middle/slug#first", "/new#last", "/new#last"},
		{"hop-path-normalization", "/middle/a%2fb?x=1", "/new/{id}", "/new/a%2Fb?x=1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := NewApp("t")
			a.Redirect("/old", c.middle)
			a.RedirectPattern("/middle/{id}", c.next)
			assertRedirect(t, a, "/old", c.want, true)
		})
	}
}

func TestRedirectCycleWithSuffixesFailsClosed(t *testing.T) {
	a := NewApp("t")
	a.Redirect("/a", "/b?view=all")
	a.Redirect("/b", "/a#section")
	assertRedirect(t, a, "/a", "", false)
}

func TestRedirectBackslashTargetPanics(t *testing.T) {
	assertPanicContains(t, func() { NewApp("t").Redirect("/old", `/\evil.com`) }, "backslash")
}

func TestRedirectSubstitutedUnsafeFailsClosed(t *testing.T) {
	a := NewApp("t")
	a.RedirectPattern("/old/{p...}", "/{p...}")
	assertRedirect(t, a, "/old//evil.com", "", false)
	assertRedirect(t, a, "/old/x/y", "/x/y", true)
}

func TestRoutesRedirectOrderDeterministic(t *testing.T) {
	a := NewApp("t")
	a.Register("/", &stubComponent{html: render.Raw("x")}, nil)
	a.Redirect("/z", "/1")
	a.Redirect("/a", "/2")
	a.Redirect("/m", "/3")
	var got []string
	for _, e := range a.Routes() {
		if e.RedirectTo != "" {
			got = append(got, e.Path)
		}
	}
	if !slices.Equal(got, []string{"/a", "/m", "/z"}) {
		t.Errorf("redirect entries = %v, want [/a /m /z]", got)
	}
}

func makeRedirectChain(n int) *App {
	a := NewApp("t")
	for i := range n - 1 {
		a.Redirect(fmt.Sprintf("/h%d", i), fmt.Sprintf("/h%d", i+1))
	}
	a.Redirect(fmt.Sprintf("/h%d", n-1), "/final")
	return a
}

func TestRedirectTenHopChainResolves(t *testing.T) {
	assertRedirect(t, makeRedirectChain(10), "/h0", "/final", true)
}

func TestRedirectElevenHopChainFailsClosed(t *testing.T) {
	assertRedirect(t, makeRedirectChain(11), "/h0", "", false)
}

func TestRedirectParamRenameStillCollides(t *testing.T) {
	a := NewApp("t")
	a.Register("/users/{id}", &basicComp{}, nil)
	assertPanicContains(t, func() { a.RedirectPattern("/users/{slug}", "/new/{slug}") }, "overlap")

	b := NewApp("t")
	b.RedirectPattern("/users/{slug}", "/new/{slug}")
	assertPanicContains(t, func() { b.Register("/users/{id}", &basicComp{}, nil) }, "overlap")

	c := NewApp("t")
	c.Register("/users/{id:int}", &basicComp{}, nil)
	assertPanicContains(t, func() { c.RedirectPattern("/users/{slug}", "/new/{slug}") }, "overlap")

	d := NewApp("t")
	d.Register("/users/{id:int}", &basicComp{}, nil)
	d.RedirectPattern("/users/{handle:alpha}", "/profiles/{handle}")
}

func TestPatternRedirectOverExactScreen(t *testing.T) {
	a := NewApp("t")
	a.RedirectPattern("/old/{id}", "/new/{id}")
	assertPanicContains(t, func() { a.Register("/old/special", &basicComp{}, nil) }, "unreachable")

	b := NewApp("t")
	b.Register("/old/special", &basicComp{}, nil)
	assertPanicContains(t, func() { b.RedirectPattern("/old/{id}", "/new/{id}") }, "overlap")

	c := NewApp("t")
	c.RedirectPattern("/old/{id}", "/new/{id}")
	assertPanicContains(t, func() { c.Register("/old/{slug}", &basicComp{}, nil) }, "overlap")
}

func TestExactRedirectOverDynamicScreenAllowed(t *testing.T) {
	a := NewApp("t")
	a.Register("/users/{id}", &basicComp{}, nil)
	a.Redirect("/users/me", "/profile")
	assertRedirect(t, a, "/users/me", "/profile", true)
	if _, _, ok := a.Router.Resolve("/users/42"); !ok {
		t.Error("dynamic screen must still serve other ids")
	}
}

func TestRedirectOverlapAndValidation(t *testing.T) {
	a := NewApp("t")
	a.Register("/users/{id}", &basicComp{}, nil)
	assertPanicContains(t, func() { a.RedirectPattern("/users/{n:int}", "/legacy/{n}") }, "overlap")

	b := NewApp("t")
	b.Register("/files/{name}", &basicComp{}, nil)
	assertPanicContains(t, func() { b.RedirectPattern("/files/{p...}", "/blobs/{p...}") }, "overlap")

	c := NewApp("t")
	assertPanicContains(t, func() { c.RedirectPattern("/u/{h:string}", "/profiles/{h}") }, "unknown constraint")
	assertPanicContains(t, func() { c.RedirectPattern("/x/{p...}/y", "/z/{p...}") }, "final segment")
}

func TestRedirectConstrainedCatchAllPanics(t *testing.T) {
	assertPanicContains(t, func() { NewApp("t").RedirectPattern("/f/{p:int...}", "/g/{p...}") }, "not allowed on a catch-all")
	assertPanicContains(t, func() { NewApp("t").RedirectPattern("/f/{p...:int}", "/g/{p}") }, "malformed")
}

func TestCatchAllVsCatchAllOverlap(t *testing.T) {
	a := NewApp("t")
	a.Register("/docs/{p...}", &catchScreen{}, nil)
	assertPanicContains(t, func() { a.RedirectPattern("/docs/sub/{q...}", "/x/{q...}") }, "overlap")
}

func TestUUIDDisjointConstraintsCoexist(t *testing.T) {
	a := NewApp("t")
	a.Register("/r/{id:uuid}", &basicComp{}, nil)
	a.RedirectPattern("/r/{n:int}", "/nums/{n}")
}

// --- Router security probes ---

func TestResolveRejectsEmptyParamSegs(t *testing.T) {
	r := NewRouter()
	r.Screen(NewScreen("/:slug", &stubComponent{html: render.Raw("S")}), nil)
	r.Screen(NewScreen("/files/:name/edit", &stubComponent{html: render.Raw("F")}), nil)
	for _, tc := range []struct{ name, path string }{
		{"root binds single-param route", "/"},
		{"interior empty segment", "/files//edit"},
		{"all empty segments", "//"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, params, ok := r.Resolve(tc.path)
			if !ok {
				return
			}
			for _, v := range params {
				if v == "" {
					t.Errorf("SECURITY: Resolve(%q) bound empty param %v", tc.path, params)
					return
				}
			}
		})
	}
}

func hasUnsafeRouteChars(s string) bool {
	if strings.ContainsAny(s, "\\\r\n\x00") {
		return true
	}
	for seg := range strings.SplitSeq(s, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

func TestRouteParamsAndPathsDropUnsafe(t *testing.T) {
	r := NewRouter()
	r.Screen(NewScreen("/docs/:slug", &catchScreen{}), nil)
	r.Screen(NewScreen("/files/:rest*", &catchScreen{}), nil)
	assertRouteMatchSanitized(t, r)
	assertRouteSeedSanitized(t)
	assertPatternPathSanitized(t)
}

func assertRouteMatchSanitized(t *testing.T, r *Router) {
	t.Helper()
	if m, ok := r.MatchFor(RoutePath("/docs/v1.2")); !ok || m.Param("slug") != "v1.2" || m.Path() != "/docs/v1.2" {
		t.Fatalf("happy param match = %+v ok=%v", m, ok)
	}
	for _, tc := range []struct{ name, rawPath, param string }{
		{"backslash-host", "/docs/%5Cevil.example", "slug"},
		{"backslash-dotdot", "/docs/..%5Cadmin", "slug"},
		{"single-dot", "/docs/.", "slug"},
		{"catchall-dot", "/files/a%2F.%2Fb", "rest"},
		{"crlf-path", "/docs/x%0d%0aSet-Cookie:a=1", "slug"},
		{"nul-path", "/docs/x%00y", "slug"},
	} {
		t.Run("match/"+tc.name, func(t *testing.T) {
			m, ok := r.MatchFor(RoutePath(tc.rawPath))
			if !ok {
				return
			}
			if v := m.Param(tc.param); hasUnsafeRouteChars(v) {
				t.Errorf("SECURITY: Param(%q) = %q unsafe", tc.param, v)
			}
			if p := m.Path(); hasUnsafeRouteChars(p) {
				t.Errorf("SECURITY: Path() = %q unsafe", p)
			}
		})
	}
}

func assertRouteSeedSanitized(t *testing.T) {
	t.Helper()
	for _, raw := range []string{"/docs/x%0d%0aEvil:1", "/docs/%5Cevil.example", "/docs/.."} {
		ctx := store.WithValues(context.Background())
		seedRouteValues(ctx, RoutePath(raw), "/docs/:slug", "Doc", map[string]string{"slug": "x"}, nil)
		seed := store.SeedFor(ctx, `<span data-cui-signal="route.path"></span>`)
		if got, _ := seed["route.path"].(string); hasUnsafeRouteChars(got) {
			t.Errorf("SECURITY: route.path seed for %q = %q unsafe", raw, got)
		}
	}
}

func assertPatternPathSanitized(t *testing.T) {
	t.Helper()
	if got := PatternPath("/items/:id", map[string]string{"id": "v1.2"}); got != "/items/v1.2" {
		t.Fatalf("happy PatternPath = %q, want /items/v1.2", got)
	}
	for _, tc := range []struct {
		name, pattern string
		params        map[string]string
	}{
		{"dotdot", "/docs/:slug/edit", map[string]string{"slug": ".."}},
		{"single-dot", "/docs/:slug", map[string]string{"slug": "."}},
		{"backslash-dotdot", "/docs/:slug", map[string]string{"slug": "..\\admin"}},
		{"crlf-nul", "/docs/:slug", map[string]string{"slug": "a\r\nX-Evil: 1\x00"}},
		{"catchall-escape", "/files/:rest*", map[string]string{"rest": "a/../../secret"}},
		{"leading-empty-no-proto-rel", "/:a/:b", map[string]string{"a": "..", "b": "evil.example"}},
	} {
		t.Run("pattern/"+tc.name, func(t *testing.T) {
			if got := PatternPath(tc.pattern, tc.params); hasUnsafeRouteChars(got) || strings.HasPrefix(got, "//") {
				t.Errorf("SECURITY: PatternPath(%q, %v) = %q unsafe", tc.pattern, tc.params, got)
			}
		})
	}
}

type sharedComp struct{}

func (sharedComp) Render() render.HTML { return "ok" }

type sharedParamComp struct{ sharedComp }

func (*sharedParamComp) SetParams(map[string]string) {}

func panicText(fn func()) (text string) {
	defer func() {
		if v := recover(); v != nil {
			text, _ = v.(string)
		}
	}()
	fn()
	return ""
}

func TestSharedRefusesAMalformedPage(t *testing.T) {
	for want, p := range map[string]SharedPage{
		"MaxAge":           {MaxAge: -1},
		`"a:b"`:            {Entities: []string{"a:b"}},
		`"a b"`:            {Tags: []string{"a b"}},
		`""`:               {Tags: []string{""}},
		"SharedPage.Query": {Query: []string{""}},
	} {
		if got := panicText(func() { Shared(p) }); !strings.Contains(got, want) {
			t.Errorf("Shared(%+v) panics with %q, want %s in it", p, got, want)
		}
	}
}

func TestSharedCopiesItsArguments(t *testing.T) {
	names, query := []string{"posts"}, []string{"b", "a", "b"}
	a := NewApp("x")
	a.Register("/", sharedComp{}, nil, Shared(SharedPage{Entities: names, Query: query}))
	names[0], query[0] = "changed", "changed"
	scr, _ := a.Router.ScreenByPattern("/")
	if scr.Shared.Entities[0] != "posts" || !slices.Equal(scr.Shared.Query, []string{"a", "b"}) || scr.Shared.MaxAge != DefaultSharedMaxAge {
		t.Errorf("Shared = %+v", *scr.Shared)
	}
}

func TestSharedScreenHasNoPolicy(t *testing.T) {
	for _, path := range []string{"/x", "/x/:id"} {
		a := NewApp("x")
		a.Register(path, &sharedParamComp{}, nil, Shared(SharedPage{}))
		scr, _ := a.Router.ScreenByPattern(path)
		scr.WithPolicy(PolicyFunc(func(context.Context) Decision { return Decision{Kind: DecisionAllow} }))
		if got := panicText(a.Router.ValidateShared); !strings.Contains(got, path) {
			t.Errorf("%s: ValidateShared panics with %q", path, got)
		}
	}
}

func TestTagPageRecordsOnlyWhereTracked(t *testing.T) {
	TagPage(context.Background(), "posts:1")
	ctx, tags := TrackPageTags(context.Background())
	TagPage(ctx, "posts:1", "", "posts:1")
	TagPage(ctx, "tags")
	if got := tags(); !slices.Equal(got, []string{"posts:1", "tags"}) {
		t.Errorf("tags = %q", got)
	}
}

func TestLazyJSOption(t *testing.T) {
	for _, mode := range []string{LazyInteraction, LazyHover, LazyVisible, LazyIdle, LazyNever} {
		a := NewApp("x")
		a.Register("/"+mode, sharedComp{}, nil, LazyJS(mode))
		scr, ok := a.Router.ScreenByPattern("/" + mode)
		if !ok || scr.LazyJS != mode {
			t.Errorf("mode %q: Screen.LazyJS = %q", mode, scr.LazyJS)
		}
	}
	if got := panicText(func() { LazyJS("bogus") }); !strings.Contains(got, "bogus") {
		t.Errorf("unknown mode panic = %q, want mention of bogus", got)
	}
}
