package uihost

//gofastr:test-reads internal/actionscan/testdata/

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	fembed "github.com/DonaldMurillo/gofastr/framework/embed"
)

type changingActionScreenComp struct{ calls int }

func (changingActionScreenComp) Render() render.HTML { return render.HTML("<p>save</p>") }
func (c *changingActionScreenComp) Actions() {
	c.calls++
	js := `G.setState("saved", true)`
	if c.calls == 1 {
		js = `G.serverAction("save")`
	}
	component.On("save", func(*component.ComponentContext) {}, component.WithClientJS(js))
}

type whitespaceServerActionScreenComp struct{}

func (whitespaceServerActionScreenComp) Render() render.HTML { return render.HTML("<p>save</p>") }
func (*whitespaceServerActionScreenComp) Actions() {
	component.On("save", func(*component.ComponentContext) {}, component.WithClientJS(`G.serverAction ("save")`))
}

type parentOfActionComp struct{ child *childActionComp }

func (c *parentOfActionComp) Render() render.HTML { return c.child.Render() }

type cyclicComp struct {
	peer *cyclicComp
	kid  *childActionComp
}

func (*cyclicComp) Render() render.HTML { return render.HTML("<p>cycle</p>") }

type islandHoldingParent struct{ isl *island.Island }

func (c *islandHoldingParent) Render() render.HTML { return c.isl.Render() }

type mapKeyActionParent struct {
	children map[*childActionComp]struct{}
}

func (p *mapKeyActionParent) Render() render.HTML {
	for child := range p.children {
		return child.Render()
	}
	return ""
}

func mountChildActionGate(t *testing.T, name string, root component.Component, child *childActionComp) (*UIHost, string) {
	t.Helper()
	host := buildEmbedGateHost(t, name, app.NewScreen("/reports", root), app.NewScreen("/child-action", child))
	return host, panicFromMount(t, host)
}

func TestEmbedSurfaceWithServerActionPanicsAtBoot(t *testing.T) {
	application, eh := buildEmbedHostWithScreen(t, &serverActionScreenComp{}, "/reports")
	got := panicFromMount(t, New(application, WithEmbed(eh)))
	if got == "" {
		t.Fatal("Mount did not panic for a surface registering G.serverAction")
	}
	wantContains(t, got, "reports", "/reports", "save", "island")
}

func TestEmbedSurfaceWithPlainActionBootsCleanly(t *testing.T) {
	application, eh := buildEmbedHostWithScreen(t, &plainActionScreenComp{}, "/reports")
	if got := panicFromMount(t, New(application, WithEmbed(eh))); got != "" {
		t.Fatalf("Mount panicked for plain client action:\n%s", got)
	}
}

func TestEmbedGateInspectsCompiledActionRegistry(t *testing.T) {
	comp := &changingActionScreenComp{}
	application, eh := buildEmbedHostWithScreen(t, comp, "/reports")
	if got := panicFromMount(t, New(application, WithEmbed(eh))); got == "" {
		t.Fatal("Mount did not reject server action from compiled registry")
	}
	wantEqual(t, comp.calls, 1, "Actions() call count")
}

func TestEmbedGateResolvesCustomScreenThroughRouter(t *testing.T) {
	application := app.NewApp("custom embed screen")
	application.RegisterScreen(app.NewScreen("/reports", &serverActionScreenComp{}), nil)
	eh := newKeyedEmbedHost(t, fembed.Config{
		Surfaces: []fembed.Surface{{Name: "reports", Screen: routeOnlyEmbedScreen("/reports"), Origins: []string{embedTestOrigin}}},
	})
	if got := panicFromMount(t, New(application, WithEmbed(eh))); got == "" {
		t.Fatal("Mount did not reject server action on custom embed screen route")
	}
}

func TestEmbedGateRejectsWhitespaceServerActionCall(t *testing.T) {
	application, eh := buildEmbedHostWithScreen(t, &whitespaceServerActionScreenComp{}, "/reports")
	got := panicFromMount(t, New(application, WithEmbed(eh)))
	if got == "" {
		t.Fatal("Mount did not reject G.serverAction with whitespace before '('")
	}
	wantContains(t, got, "G.serverAction(")
}

func TestEmbedGateFlagsRenderedChildAction(t *testing.T) {
	child := &childActionComp{}
	host, got := mountChildActionGate(t, "embed child action", &parentOfActionComp{child: child}, child)
	if got == "" {
		wantContains(t, host.GetActionJS(), `G._serverActionFor("child-action"`)
		t.Fatal("Mount accepted embeddable screen with server-action child")
	}
	wantContains(t, got, "reports", "/reports", "child-action", "save", "island")
}

func TestEmbedGateIgnoresUnreachedServerAction(t *testing.T) {
	host := buildEmbedGateHost(t, "embed unreached action",
		app.NewScreen("/reports", &plainActionScreenComp{}),
		app.NewScreen("/elsewhere", &serverActionScreenComp{}))
	if got := panicFromMount(t, host); got != "" {
		t.Fatalf("Mount panicked for unreached server action:\n%s", got)
	}
}

func TestEmbedGateSkipsNilChild(t *testing.T) {
	host := buildEmbedGateHost(t, "embed nil child",
		app.NewScreen("/reports", &parentOfActionComp{}),
		app.NewScreen("/child-action", &childActionComp{}))
	if got := panicFromMount(t, host); got != "" {
		t.Fatalf("Mount panicked for nil child field:\n%s", got)
	}
}

func TestReachWalkTerminatesOnCycle(t *testing.T) {
	a, b := &cyclicComp{}, &cyclicComp{kid: &childActionComp{}}
	a.peer, b.peer = b, a
	if !reachableComponentTypes(a)[reflect.TypeFor[childActionComp]()] {
		t.Fatal("walk did not reach child across cycle")
	}
}

func TestServerActionCallScansPastNonCallAndUnicodeWhitespace(t *testing.T) {
	if !serverActionCall("// G.serverAction helper\nG.serverAction\u00a0(\"save\")") {
		t.Fatal("serverActionCall missed call with Unicode whitespace")
	}
}

func TestBootScanAgreesWithCorpus(t *testing.T) {
	_, self, _, _ := runtime.Caller(0)
	data, err := os.ReadFile(filepath.Join(filepath.Dir(self), "..", "..", "internal", "actionscan", "testdata", "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		JS   string `json:"js"`
		Want bool   `json:"want"`
		Why  string `json:"why"`
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 20 {
		t.Fatalf("setup broken: %d corpus cases", len(cases))
	}
	for _, c := range cases {
		if got := serverActionCall(c.JS); got != c.Want {
			t.Errorf("serverActionCall(%q) = %v, want %v (%s)", c.JS, got, c.Want, c.Why)
		}
	}
}

func TestEmbedCatalogKeepsPercentRoutes(t *testing.T) {
	for _, tc := range []struct{ name, route string }{
		{"embedpct-off", "/embedpct/50%off"},
		{"embedpct-hex", "/embedpct/%41"},
	} {
		widget.Mount(router.New(), &widget.Definition{Name: tc.name, Routes: widgetOnlyRoute(tc.route)})
		f := newEmbedFixture(t, func(cfg *fembed.Config) {
			cfg.Surfaces[1].Screen = app.NewScreen(tc.route, &embedSubjectComp{}).WithTitle("Pct")
		})
		rec := f.getWithGrant(t, "/__gofastr/widgets", f.grantFor(t, "other"))
		wantStatus(t, rec, http.StatusOK)
		wantContains(t, rec.Body.String(), tc.name)
	}
}

func TestEmbedExchangeRejectsDuplicateKeys(t *testing.T) {
	f := newEmbedFixture(t)
	body := `{"token":"first-token","token":"second-token","origin":"` + embedTestOrigin + `"}`
	wantStatus(t, f.do(t, http.MethodPost, "/__gofastr/embed-exchange", body), http.StatusBadRequest)
}

func TestEmbedExchangeRejectsCaseFoldedKeys(t *testing.T) {
	f := newEmbedFixture(t)
	for _, body := range []string{
		`{"Token":"first-token","token":"second-token","origin":"` + embedTestOrigin + `"}`,
		`{"token":"first-token","origin":"` + embedTestOrigin + `","Origin":"https://evil.example"}`,
	} {
		wantStatus(t, f.do(t, http.MethodPost, "/__gofastr/embed-exchange", body), http.StatusBadRequest)
	}
}

func TestGateFollowsIslandChild(t *testing.T) {
	child := &childActionComp{}
	host, got := mountChildActionGate(t, "embed island child", &islandHoldingParent{isl: island.NewIsland("panel", child)}, child)
	wantContains(t, host.GetActionJS(), `G._serverActionFor("child-action"`)
	if got == "" {
		t.Fatal("boot gate accepted embeddable screen wrapping server-action child inside island")
	}
}

func TestGateFollowsMapKeyChild(t *testing.T) {
	child := &childActionComp{}
	root := &mapKeyActionParent{children: map[*childActionComp]struct{}{child: {}}}
	host, got := mountChildActionGate(t, "embed map-key child", root, child)
	if got != "" {
		return
	}
	if js := host.GetActionJS(); !strings.Contains(js, `G._serverActionFor("child-action"`) {
		t.Fatalf("test setup: map-key child's server action not compiled:\n%s", js)
	}
	t.Fatal("Mount accepted embeddable screen rendering map-key child with server action")
}

func TestResolveEmbedThemeRejectsDupKeys(t *testing.T) {
	ds, surface := embedThemeSurface(t, 0, "color-primary")
	rawParam := func(obj string) string { return base64.RawURLEncoding.EncodeToString([]byte(obj)) }

	if key, ok := ds.resolveEmbedTheme(surface, rawParam(`{"color-primary":"#111111","color-primary":"#ff0000"}`)); ok {
		t.Errorf("SECURITY: [embed-theme-lenient] duplicate key registered variant %q", key)
	}
	if key, ok := ds.resolveEmbedTheme(surface, rawParam(`{"Color-Primary":"#0a0a0a","color-primary":"#ff0000"}`)); ok {
		t.Errorf("SECURITY: [embed-theme-lenient] case-folded key registered variant %q", key)
	}
	if key, ok := ds.resolveEmbedTheme(surface, rawParam(`{"color-primary":"#0d5c4d"}`)); !ok || key == "" {
		t.Fatalf("single-key theme must register a variant (ok=%v key=%q)", ok, key)
	}
}

func TestEmbedGrantReachesItsSurfaceWidgets(t *testing.T) {
	rt := router.New()
	widget.Mount(rt, &widget.Definition{Name: "u31-mine", Routes: widgetOnlyRoute("/reports")})
	widget.Mount(rt, &widget.Definition{Name: "u31-theirs", Routes: widgetOnlyRoute("/admin")})
	widget.Mount(rt, &widget.Definition{Name: "u31-gated", Routes: widgetOnlyRoute("/reports"), RequireSession: true})

	f := newEmbedFixture(t)
	grant := f.grantFor(t, "reports")
	h := f.embed.Middleware()(rt)

	for _, c := range []struct {
		path string
		want int
	}{
		{"/core-ui/widget/u31-mine/style.css", http.StatusOK},
		{"/core-ui/widget/u31-mine/chrome", http.StatusOK},
		{"/core-ui/widget/u31-gated/chrome", http.StatusOK},
		{"/core-ui/widget/u31-theirs/style.css", http.StatusForbidden},
		{"/core-ui/widget/u31-theirs/chrome", http.StatusForbidden},
		{"/core-ui/widget/u31-nope/style.css", http.StatusForbidden},
		{"/core-ui/widget/u31-mine/other", http.StatusForbidden},
	} {
		wantEqual(t, get(h, c.path, embedGrantHeader, grant).Code, c.want, "GET "+c.path)
	}
}

type builtInRenderChild struct{ server bool }

func (*builtInRenderChild) Render() render.HTML {
	return render.HTML(`<button data-component="built-child" data-action="built-child-act">x</button>`)
}

func (c *builtInRenderChild) Actions() {
	js := "/* built-child-js */"
	if c.server {
		js = `G.serverAction("built-child-act")`
	}
	component.On("built-child-act", func(*component.ComponentContext) {}, component.WithClientJS(js))
}

type buildsChildInRender struct{}

func (*buildsChildInRender) Render() render.HTML { return (&builtInRenderChild{}).Render() }

// A frame gets the actions of the components its registered screen holds. A
// child the screen builds inside Render is not among them: its button reached
// the frame with no handler and did nothing. A surface names such a child.
func TestEmbedFrameGetsNamedChildActions(t *testing.T) {
	host := func(server bool, components ...string) *UIHost {
		application := app.NewApp("built in render")
		screen := app.NewScreen("/reports", &buildsChildInRender{})
		application.RegisterScreen(screen, nil)
		h := New(application, WithEmbed(newKeyedEmbedHost(t, fembed.Config{
			Surfaces: []fembed.Surface{{Name: "reports", Screen: screen, Origins: []string{embedTestOrigin}, Components: components}},
		})))
		h.CompileActions("built-child", &builtInRenderChild{server: server})
		return h
	}
	unnamed := host(false)
	if strings.Contains(unnamed.embedActionJS(), "built-child-act") {
		t.Error("a component no surface reaches or names shipped to the frame")
	}
	if got := unnamed.actionsNoFrameGets(); !slices.Equal(got, []string{"built-child"}) {
		t.Errorf("components reported as reaching no frame = %v, want [built-child]", got)
	}
	named := host(false, "built-child")
	if !strings.Contains(named.embedActionJS(), "built-child-act") {
		t.Error("the frame did not get the actions of the component its surface names")
	}
	if got := named.actionsNoFrameGets(); len(got) != 0 {
		t.Errorf("a named component is still reported: %v", got)
	}
	if got := panicFromMount(t, host(true, "built-child")); !strings.Contains(got, "built-child") {
		t.Errorf("Mount = %q, want a refusal of the named component's server action", got)
	}
}

// Naming a component must not widen what a frame gets: not to a screen's own
// actions, and not to a server action compiled after boot checked for one.
func TestEmbedNamedComponentLimits(t *testing.T) {
	host := func(components ...string) *UIHost {
		application := app.NewApp("named limits")
		reports := app.NewScreen("/reports", &buildsChildInRender{})
		application.RegisterScreen(reports, nil)
		application.RegisterScreen(app.NewScreen("/admin", &adminOnlyActionComp{}), nil)
		return New(application, WithEmbed(newKeyedEmbedHost(t, fembed.Config{
			Surfaces: []fembed.Surface{{Name: "reports", Screen: reports, Origins: []string{embedTestOrigin}, Components: components}},
		})))
	}
	screenOwned := host("admin")
	if got := panicFromMount(t, screenOwned); !strings.Contains(got, "a screen's own actions") {
		t.Errorf("Mount = %q, want a refusal of the screen-owned id", got)
	}
	if !strings.Contains(screenOwned.GetActionJS(), "admin-secret-purge") {
		t.Fatal("setup: the admin screen compiled no action")
	}
	if strings.Contains(screenOwned.embedActionJS(), "admin-secret-purge") {
		t.Error("a frame got the admin screen's actions because a surface named its id")
	}
	late := host("built-child")
	if got := panicFromMount(t, late); got != "" {
		t.Fatalf("Mount = %q, want none before the child is compiled", got)
	}
	late.CompileActions("built-child", &builtInRenderChild{server: true})
	if strings.Contains(late.embedActionJS(), "built-child-act") {
		t.Error("a frame got a named component's server action that was compiled after boot")
	}
}
