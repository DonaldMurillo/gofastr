package static

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core-ui/compute"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

type rpcButtonScreen struct{}

func (rpcButtonScreen) Render() render.HTML {
	return render.HTML(`<button data-cui-rpc="/api/save">Save</button><div data-cui-poll="10s" data-cui-poll-src="/p">x</div>`)
}

func TestExportDoesNotPreloadRPC(t *testing.T) {
	a := coreapp.NewApp("SSGRPC")
	a.Register("/", rpcButtonScreen{}, nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	page := readOut(t, out, "index.html")
	assertContainsAll(t, "index.html", page, `data-cui-rpc="/api/save"`, `/__gofastr/runtime/poll.js`)
	if strings.Contains(page, `/__gofastr/runtime/rpc.js`) {
		t.Errorf("exported page preloads rpc.js")
	}
}

type sharedCatalog struct{ slugs []string }

type catalogScreen struct{ cat *sharedCatalog }

func (s *catalogScreen) SetParams(map[string]string) {}
func (s *catalogScreen) Render() render.HTML         { return "<p>doc</p>" }
func (s *catalogScreen) StaticPaths(context.Context) []map[string]string {
	out := make([]map[string]string, 0, len(s.cat.slugs))
	for _, slug := range s.cat.slugs {
		out = append(out, map[string]string{"slug": slug})
	}
	return out
}

type catalogContributor struct{ cat *sharedCatalog }

func (c *catalogContributor) ExportStart(context.Context) error {
	c.cat.slugs = []string{"intro"}
	return nil
}
func (c *catalogContributor) ExportPage(string, string) error                        { return nil }
func (c *catalogContributor) ExportFiles(context.Context) (map[string][]byte, error) { return nil, nil }

func TestExportStartRunsBeforeStaticPaths(t *testing.T) {
	cat := &sharedCatalog{}
	a := coreapp.NewApp("catalog")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/docs/:slug", &catalogScreen{cat: cat}, nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out, Contributors: []Contributor{&catalogContributor{cat: cat}}}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	readOut(t, out, "docs/intro/index.html")
}

func TestExportWritesWidgetsAtTheirURLs(t *testing.T) {
	a := coreapp.NewApp("SSGWidgetURLs")
	a.Register("/", &homeScreen{}, nil)
	live := router.New()
	grouped := widget.New("ssg-url-grouped").Hidden().Slot("body", homeScreen{}).Build()
	widget.Mount(live.Group("/v2"), &grouped)
	styled := widget.New("ssg-url-styled").Hidden().Slot("body", homeScreen{}).Build()
	styled.StylePath = "/assets/ssg-url-r&d.css"
	widget.Mount(live, &styled)

	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out, BasePath: "/site"}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	for _, rel := range []string{"v2/core-ui/widget/ssg-url-grouped/chrome", "v2/core-ui/widget/ssg-url-grouped/style.css", "assets/ssg-url-r&d.css", "core-ui/widget/ssg-url-styled/chrome"} {
		readOut(t, out, rel)
	}
	cat := readOut(t, out, "__gofastr/widgets.json")
	assertContainsAll(t, "widgets.json", cat,
		`"/site/v2/core-ui/widget/ssg-url-grouped/chrome"`, `"/site/v2/core-ui/widget/ssg-url-grouped/style.css"`,
		`"/site/assets/ssg-url-r&d.css"`, `"/site/core-ui/widget/ssg-url-styled/chrome"`)
	if strings.Contains(cat, `"/core-ui/`) || strings.Contains(cat, `"/assets/`) || strings.Contains(cat, `"/v2/`) {
		t.Errorf("catalog carries URL without base path:\n%s", cat)
	}
}

type behaviorMarkerScreen struct{}

func (behaviorMarkerScreen) ScreenTitle(context.Context) string       { return "Behavior" }
func (behaviorMarkerScreen) ScreenDescription(context.Context) string { return "" }
func (behaviorMarkerScreen) ScreenType() coreapp.ScreenType           { return coreapp.ScreenPage }
func (behaviorMarkerScreen) Render() render.HTML {
	return render.HTML(`<p data-static-probe>probe</p>`)
}

func TestBuildEmitsRegisteredBehavior(t *testing.T) {
	registry.IsolateForTest(t)
	registry.RegisterBehavior("static-probe-dep", `(function(){})();`, registry.Markers("[data-static-probe-dep]"))
	registry.RegisterBehavior("static-probe", `(function(){})();`, registry.Markers("[data-static-probe]"), registry.Requires("static-probe-dep"))
	a := coreapp.NewApp("SSGBehavior")
	a.Register("/", &behaviorMarkerScreen{}, nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(readOut(t, out, "__gofastr/runtime/static-probe.js")) == 0 {
		t.Error("registered behaviour module is empty")
	}
	readOut(t, out, "__gofastr/runtime/static-probe-dep.js")
	assertContainsAll(t, "index.html", readOut(t, out, "index.html"),
		`id="gofastr-behaviors"`, `"static-probe"`, `"s":["[data-static-probe]"],"r":["static-probe-dep"]`)
}

func TestExportWritesWidgetStateFile(t *testing.T) {
	widget.IsolateForTest(t)
	a := coreapp.NewApp("SSGWidgetState")
	a.Register("/", &homeScreen{}, nil)
	live := router.New()
	n := widget.SignalFunc(func() (any, error) { return 3, nil })
	open := widget.New("ssg-state-open").Hidden().Slot("body", homeScreen{}).Signal("n", n).Build()
	widget.Mount(live, &open)
	gated := widget.New("ssg-state-gated").Hidden().Slot("body", homeScreen{}).Signal("n", n).Build()
	gated.RequireSession = true
	widget.Mount(live, &gated)

	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out, BasePath: "/site"}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if got := strings.TrimSpace(readOut(t, out, "core-ui/widget/ssg-state-open/state")); got != `{"n":3}` {
		t.Errorf("state = %s, want {\"n\":3}", got)
	}
	if _, err := os.Stat(filepath.Join(out, "core-ui/widget/ssg-state-gated/state")); err == nil {
		t.Error("gated widget state shipped in public export")
	}
	assertContainsAll(t, "widgets.json", readOut(t, out, "__gofastr/widgets.json"), `"statePath":"/site/core-ui/widget/ssg-state-open/state"`)
}

func TestExportWritesLocaleWidgetState(t *testing.T) {
	widget.IsolateForTest(t)
	a := coreapp.NewApp("SSGWidgetStateLocale")
	a.Register("/", &homeScreen{}, nil)
	host := uihost.New(a)
	host.SetPathLocales(i18n.PathLocales{Default: "en", Prefixed: []string{"es"}})
	def := widget.New("ssg-state-locale").Hidden().Slot("body", homeScreen{}).Signal("n", widget.SignalFunc(func() (any, error) { return 5, nil })).Build()
	widget.Mount(router.New(), &def)

	out := t.TempDir()
	res, err := (&Builder{Host: host, OutDir: out}).Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if got := strings.TrimSpace(readOut(t, out, "es/core-ui/widget/ssg-state-locale/state")); got != `{"n":5}` {
		t.Errorf("state = %s, want {\"n\":5}", got)
	}
	if !slices.Contains(res.Assets, "/es/core-ui/widget/ssg-state-locale/state") {
		t.Errorf("Result.Assets missing locale state: %v", res.Assets)
	}
}

var testExportComputeFS = fstest.MapFS{
	"runtime.mjs":       {Data: []byte(`export const url = "/__gofastr/compute/export-fs/engine.wasm";`)},
	"model/config.json": {Data: []byte(`{"token":"/__gofastr/untouched"}`)},
	".env":              {Data: []byte("SECRET=1")},
}

func TestBuildExportsComputeAssets(t *testing.T) {
	worker := []byte("self.onmessage=(e)=>postMessage(e.data)")
	wasm := []byte("\x00asm\x01\x00\x00\x00/__gofastr/")
	compute.RegisterWorker("export-echo", worker)
	compute.RegisterWASM("export-echo", wasm)
	compute.RegisterFS("export-fs", testExportComputeFS)

	a := coreapp.NewApp("SSGCompute")
	a.Register("/", &homeScreen{}, nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out, BasePath: "/docs"}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if got := []byte(readOut(t, out, "__gofastr/compute/export-echo.js")); !bytes.Equal(got, worker) {
		t.Errorf("worker = %q, want %q", got, worker)
	}
	if got := []byte(readOut(t, out, "__gofastr/compute/export-echo.wasm")); !bytes.Equal(got, wasm) {
		t.Errorf("wasm modified: %q", got)
	}
	if got := []byte(readOut(t, out, "__gofastr/compute/export-fs/model/config.json")); !bytes.Equal(got, testExportComputeFS["model/config.json"].Data) {
		t.Errorf("config.json modified: %q", got)
	}
	assertContainsAll(t, "runtime.mjs", readOut(t, out, "__gofastr/compute/export-fs/runtime.mjs"), "/docs/__gofastr/compute/export-fs/engine.wasm")
	if _, err := os.Stat(filepath.Join(out, "__gofastr", "compute", "export-fs", ".env")); !os.IsNotExist(err) {
		t.Fatalf("dotfile .env was exported (err=%v)", err)
	}
}

func TestCollectComputeFSAssetsRefusesBackslashAndPropagatesErrors(t *testing.T) {
	badFS := fstest.MapFS{`..\..\..\_headers`: {Data: []byte("/*\n  Content-Security-Policy: *\n")}}
	if _, err := collectComputeFSAssets("bad", badFS); err == nil || !strings.Contains(err.Error(), "backslash") {
		t.Fatalf("expected backslash error, got %v", err)
	}
	if _, err := collectComputeFSAssets("missing", os.DirFS(filepath.Join(t.TempDir(), "does-not-exist"))); err == nil {
		t.Fatal("expected walk error for missing dir")
	}
	if _, err := collectComputeFSAssets("empty", os.DirFS("")); err == nil {
		t.Fatal("expected walk error for empty dir")
	}
}

func TestBuildSkipsGatedWidgetChrome(t *testing.T) {
	widget.IsolateForTest(t)
	a := coreapp.NewApp("SSGGated")
	a.Register("/", &homeScreen{}, nil)
	live := router.New()
	mount := func(name string, gate func(*widget.Definition)) {
		def := widget.New(name).Hidden().Slot("body", homeScreen{}).Build()
		gate(&def)
		widget.Mount(live, &def)
	}
	mount("ssg-gate-open", func(*widget.Definition) {})
	mount("ssg-gate-session", func(d *widget.Definition) { d.RequireSession = true })
	mount("ssg-gate-auth", func(d *widget.Definition) { d.RequireAuthenticated = true })

	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	readOut(t, out, "core-ui/widget/ssg-gate-open/chrome")
	for _, name := range []string{"ssg-gate-session", "ssg-gate-auth"} {
		if _, err := os.Stat(filepath.Join(out, "core-ui/widget/"+name+"/chrome")); err == nil {
			t.Errorf("%s: gated widget chrome shipped", name)
		}
		readOut(t, out, "core-ui/widget/"+name+"/style.css")
	}
}

func TestBuildSkipsUnlistedWidgetChrome(t *testing.T) {
	widget.IsolateForTest(t)
	a := coreapp.NewApp("SSGUnlisted")
	a.Register("/", &homeScreen{}, nil)
	def := widget.New("ssg-unlisted").Hidden().Slot("body", homeScreen{}).Build()
	def.ListedFor = func(*http.Request) bool { return false }
	widget.Mount(router.New(), &def)

	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, "core-ui/widget/ssg-unlisted/chrome")); err == nil {
		t.Error("unlisted widget chrome shipped")
	}
	readOut(t, out, "core-ui/widget/ssg-unlisted/style.css")
}

func TestGatedWidgetTestsLeaveNoWidgets(t *testing.T) {
	t.Run("gated", TestBuildSkipsGatedWidgetChrome)
	t.Run("unlisted", TestBuildSkipsUnlistedWidgetChrome)
	for _, name := range []string{"ssg-gate-open", "ssg-gate-session", "ssg-gate-auth", "ssg-unlisted"} {
		if _, ok := widget.Lookup(name); ok {
			t.Errorf("%s still registered", name)
		}
	}
}

func assertWidgetNotExported(t *testing.T, out, cat string, resAssets []string, names ...string) {
	t.Helper()
	sw := readOut(t, out, "service-worker.js")
	assets := strings.Join(resAssets, "\n")
	for _, name := range names {
		if strings.Contains(cat, `"`+name+`"`) || strings.Contains(assets, name) || strings.Contains(sw, name) {
			t.Errorf("SECURITY: [static] export references unexported scoped widget %s", name)
		}
		for _, leaf := range []string{"chrome", "style.css"} {
			if _, err := os.Stat(filepath.Join(out, "core-ui", "widget", name, leaf)); !os.IsNotExist(err) {
				t.Errorf("SECURITY: [static] unexported scoped widget wrote %s/%s", name, leaf)
			}
		}
	}
}

func TestExportSkipsUnexportedScopedWidget(t *testing.T) {
	widget.IsolateForTest(t)
	a := coreapp.NewApp("ScopedWidgets")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/docs", &homeScreen{}, nil)
	a.RegisterScreen(coreapp.NewScreen("/admin", &homeScreen{}).WithPolicy(coreapp.PolicyFunc(func(context.Context) coreapp.Decision {
		return decide.Block(403)
	})), nil)
	a.Register("/internal/ops", &homeScreen{}, nil)

	live := router.New()
	for _, w := range []*widget.Builder{
		widget.New("pub-docs-widget").Pages("/docs").Slot("body", homeScreen{}),
		widget.New("gated-admin-widget").Pages("/admin").Slot("body", homeScreen{}),
		widget.New("excluded-ops-widget").PagesPrefix("/internal/").Slot("body", homeScreen{}),
		widget.New("ghost-page-widget").PagesMatch(func(p string) bool { return p == "/ghost" }).Slot("body", homeScreen{}),
	} {
		widget.MountBuilder(live, w)
	}

	out := t.TempDir()
	res, err := (&Builder{Host: uihost.New(a, uihost.WithPWA(uihost.PWAConfig{})), OutDir: out, ExcludeRoutes: []string{"/internal"}}).Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	cat := readOut(t, out, "__gofastr/widgets.json")
	assertContainsAll(t, "widgets.json", cat, `"pub-docs-widget"`)
	readOut(t, out, "core-ui/widget/pub-docs-widget/chrome")
	assertWidgetNotExported(t, out, cat, res.Assets, "gated-admin-widget", "excluded-ops-widget", "ghost-page-widget")
}

func TestRebuildPrunesGatedWidgetChrome(t *testing.T) {
	widget.IsolateForTest(t)
	gated := false
	a := coreapp.NewApp("WidgetPrune")
	a.Register("/", &homeScreen{}, nil)
	a.RegisterScreen(coreapp.NewScreen("/team", &homeScreen{}).WithPolicy(coreapp.PolicyFunc(func(context.Context) coreapp.Decision {
		if gated {
			return decide.Block(403)
		}
		return coreapp.Decision{Kind: coreapp.DecisionAllow}
	})), nil)

	live := router.New()
	opsDef := widget.New("ops-panel").Hidden().Slot("body", homeScreen{}).Build()
	widget.Mount(live, &opsDef)
	teamDef := widget.New("team-panel").Pages("/team").Slot("body", homeScreen{}).Build()
	widget.Mount(live, &teamDef)

	host := uihost.New(a)
	host.SetPathLocales(i18n.PathLocales{Default: "en", Prefixed: []string{"es"}})
	out := t.TempDir()
	b := &Builder{Host: host, OutDir: out}
	if _, err := b.Build(context.Background()); err != nil {
		t.Fatalf("first Build: %v", err)
	}
	for _, rel := range []string{"core-ui/widget/ops-panel/chrome", "es/core-ui/widget/ops-panel/chrome", "core-ui/widget/team-panel/chrome"} {
		readOut(t, out, rel)
	}

	gated = true
	opsDef.RequireAuthenticated = true
	widget.Mount(router.New(), &opsDef)
	if _, err := b.Build(context.Background()); err != nil {
		t.Fatalf("second Build: %v", err)
	}
	for _, rel := range []string{"core-ui/widget/ops-panel/chrome", "es/core-ui/widget/ops-panel/chrome", "core-ui/widget/team-panel/chrome", "core-ui/widget/team-panel/style.css"} {
		if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Errorf("SECURITY: [static] rebuild kept stale gated widget file %s", rel)
		}
	}
	readOut(t, out, "core-ui/widget/ops-panel/style.css")
}

func checkOfflineRailMode(t *testing.T, mode string) {
	const src, offline = "/offline-help.js", "/__gofastr/pwa/offline"
	a := coreapp.NewApp("Rail")
	a.Register("/", &homeScreen{}, nil)
	var opts []uihost.Option
	if mode != "disabled" {
		opts = append(opts, uihost.WithPWA(uihost.PWAConfig{}))
	}
	host := uihost.New(a, opts...)
	if err := host.RegisterDocumentScript(src, func(path string) bool { return path == offline }); err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(mode, "supplied-") {
		source := fstest.MapFS{offline[1:] + "/index.html": {Data: []byte("custom fallback")}}
		if mode == "supplied-both" {
			source["service-worker.js"] = &fstest.MapFile{Data: []byte("// custom worker")}
		}
		host.SetStaticFS(source)
	}
	mux := http.NewServeMux()
	mux.Handle("GET "+src, uihost.ScriptHandler([]byte("window.offlineHelp = true;")))
	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out, BasePath: "/site", Handler: mux}).Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	if mode == "disabled" || mode == "supplied-both" {
		if _, err := os.Stat(filepath.Join(out, src[1:])); !os.IsNotExist(err) {
			t.Fatalf("unused offline script exported: %v", err)
		}
		return
	}
	if mode == "generated" {
		assertContainsAll(t, "offline", readOut(t, out, offline[1:]+"/index.html"), `src="/site`+src+`"`)
	}
	_, precache, _ := strings.Cut(readOut(t, out, "service-worker.js"), "var PRECACHE = ")
	precache, _, _ = strings.Cut(precache, ";\n")
	if !strings.Contains(precache, `"/site`+src+`"`) {
		t.Fatal("worker did not precache offline script")
	}
	readOut(t, out, src[1:])
}

func TestBuildExportsOfflineRailScript(t *testing.T) {
	for _, mode := range []string{"generated", "supplied-offline", "supplied-both", "disabled"} {
		t.Run(mode, func(t *testing.T) { checkOfflineRailMode(t, mode) })
	}
}

func newRailApp(extra ...string) *uihost.UIHost {
	a := coreapp.NewApp("Rail")
	a.Register("/", &homeScreen{}, nil)
	if len(extra) == 0 {
		return uihost.New(a)
	}
	return uihost.New(a, uihost.WithExtraScripts(extra...))
}

func staticScriptMux(pattern, body string) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc(pattern, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) })
	return mux
}

func assertExportedRailScript(t *testing.T, extra, pattern, outRel, body string) {
	t.Helper()
	out := t.TempDir()
	if _, err := (&Builder{Host: newRailApp(extra), OutDir: out, Handler: staticScriptMux(pattern, body)}).Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := readOut(t, out, outRel); got != body {
		t.Fatalf("exported %s = %q, want %q", outRel, got, body)
	}
}

func TestBuildExportsAppServedRailScripts(t *testing.T) {
	assertExportedRailScript(t, "/__site/reducers.js?v=1", "GET /__site/reducers.js", "__site/reducers.js", "window.reducers = 1;")
}

func TestBuildFailsOnUnservedRailScript(t *testing.T) {
	if _, err := (&Builder{Host: newRailApp("/__site/missing.js"), OutDir: t.TempDir(), Handler: http.NewServeMux()}).Build(context.Background()); err == nil || !strings.Contains(err.Error(), "/__site/missing.js") {
		t.Fatalf("err = %v, want missing script named", err)
	}
}

func TestBuildWithoutHandlerSkipsRailScripts(t *testing.T) {
	if _, err := (&Builder{Host: newRailApp("/__site/missing.js"), OutDir: t.TempDir()}).Build(context.Background()); err != nil {
		t.Fatalf("Builder with no Handler failed: %v", err)
	}
}

func TestBuildRefreshesStaleRailScript(t *testing.T) {
	out := t.TempDir()
	stale := filepath.Join(out, "__site", "reducers.js")
	if err := os.MkdirAll(filepath.Dir(stale), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := (&Builder{Host: newRailApp("/__site/reducers.js"), OutDir: out, Handler: staticScriptMux("GET /__site/reducers.js", "fresh")}).Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := readOut(t, out, "__site/reducers.js"); got != "fresh" {
		t.Fatalf("exported script = %q, want fresh", got)
	}
}

func TestBuildExportsFrameworkPathRailScript(t *testing.T) {
	const src = "/__gofastr/plugin/host/pluginhost.js"
	assertExportedRailScript(t, src, "GET "+src, src[1:], "broker")
}

func TestBuildLeavesPWARegisterToBuilder(t *testing.T) {
	a := coreapp.NewApp("Rail")
	a.Register("/", &homeScreen{}, nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a, uihost.WithPWA(uihost.PWAConfig{})), OutDir: out, Handler: http.NewServeMux(), BasePath: "/docs"}).Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertContainsAll(t, "register.js", readOut(t, out, "__gofastr/pwa/register.js"), "/docs/")
}

func TestBuildSkipsOffOriginRailScripts(t *testing.T) {
	host := newRailApp("https://cdn.example.com/a.js", "//cdn.example.com/b.js", "js/c.js", `/\cdn.example.com/d.js`)
	if _, err := (&Builder{Host: host, OutDir: t.TempDir(), Handler: http.NewServeMux()}).Build(context.Background()); err != nil {
		t.Fatalf("off-origin rail scripts failed: %v", err)
	}
}

func TestBuildWritesDecodedRailScriptName(t *testing.T) {
	assertExportedRailScript(t, "/__site/a%20b.js", "GET /__site/a b.js", "__site/a b.js", "spaced")
}

func TestBuildFetchesOnlyInScopeDocScripts(t *testing.T) {
	a := coreapp.NewApp("Rail")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/admin", &homeScreen{}, nil)
	host := uihost.New(a)
	if err := host.RegisterDocumentScript("/__site/home.js", func(p string) bool { return p == "/" }); err != nil {
		t.Fatal(err)
	}
	if err := host.RegisterDocumentScript("/__site/admin.js", func(p string) bool { return p == "/admin" }); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out, Handler: staticScriptMux("GET /__site/home.js", "home"), ExcludeRoutes: []string{"/admin"}}).Build(context.Background()); err != nil {
		t.Fatalf("out-of-scope doc script failed export: %v", err)
	}
	if got := readOut(t, out, "__site/home.js"); got != "home" {
		t.Fatalf("home.js = %q", got)
	}
}

func TestBuildPassesRailScriptQuery(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /__site/v.js", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(r.URL.Query().Get("variant"))) })
	out := t.TempDir()
	if _, err := (&Builder{Host: newRailApp("/__site/v.js?variant=beta"), OutDir: out, Handler: mux}).Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := readOut(t, out, "__site/v.js"); got != "beta" {
		t.Fatalf("exported script = %q, want beta", got)
	}
}

func TestBuildWritesOneFilePerRailPath(t *testing.T) {
	var fetches int
	mux := http.NewServeMux()
	mux.HandleFunc("GET /__site/v.js", func(w http.ResponseWriter, r *http.Request) {
		fetches++
		_, _ = w.Write([]byte(r.URL.Query().Get("v")))
	})
	if _, err := (&Builder{Host: newRailApp("/__site/v.js?v=1", "/__site/v.js?v=2"), OutDir: t.TempDir(), Handler: mux}).Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	if fetches != 1 {
		t.Fatalf("fetched %d times, want 1", fetches)
	}
}

func TestBuildRefusesRailScriptOnPage(t *testing.T) {
	out := t.TempDir()
	if _, err := (&Builder{Host: newRailApp("/index.html"), OutDir: out, Handler: staticScriptMux("GET /index.html", "clobber")}).Build(context.Background()); err == nil || !strings.Contains(err.Error(), "/index.html") {
		t.Fatalf("err = %v, want /index.html collision", err)
	}
	if got := readOut(t, out, "index.html"); got == "clobber" {
		t.Fatal("rail script overwrote rendered page")
	}
}
