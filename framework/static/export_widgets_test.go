package static

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	stdimage "image"
	"image/color"
	"image/png"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/compute"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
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

func assertContainsAll(t *testing.T, label, got string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(got, want) {
			t.Errorf("%s missing %q:\n%s", label, want, got)
		}
	}
}

func setupEsLocales(t *testing.T, host *uihost.UIHost) context.Context {
	t.Helper()
	cat := i18n.NewMapCatalog()
	cat.Set("es", exportHello.Key(), i18n.Message{Text: "Hola"})
	tr := i18n.NewTranslator(cat, "en")
	set, err := i18n.NewPathLocales(tr)
	if err != nil {
		t.Fatal(err)
	}
	host.SetPathLocales(set)
	return i18n.WithTranslator(context.Background(), tr)
}

type mixedIDs struct{ productScreen }

func (*mixedIDs) StaticPaths(context.Context) []map[string]string {
	return []map[string]string{{"slug": "a%"}, {"slug": "café"}, {"slug": "café%"}}
}

func TestSitemapKeepsMixedIDPage(t *testing.T) {
	a := coreapp.NewApp("t")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/products/:slug", &mixedIDs{}, nil)
	out := t.TempDir()
	res, err := (&Builder{Host: uihost.New(a, uihost.WithSitemap(uihost.SitemapConfig{BaseURL: "https://x.test"})), OutDir: out}).Build(context.Background())
	if err != nil || len(res.Pages) != 4 {
		t.Fatalf("Build: err=%v pages=%v", err, res.Pages)
	}
	assertContainsAll(t, "sitemap", readOut(t, out, "sitemap.xml"),
		"<loc>https://x.test/products/a%25/</loc>",
		"<loc>https://x.test/products/caf%C3%A9/</loc>",
		"<loc>https://x.test/products/caf%C3%A9%25/</loc>",
	)
}

func checkExportAlternates(t *testing.T, origin string) {
	a := coreapp.NewApp("Alternates")
	a.Register("/about", &helloScreen{}, nil)
	host := uihost.New(a, uihost.WithSitemap(uihost.SitemapConfig{BaseURL: origin}))
	ctx := setupEsLocales(t, host)
	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out, BasePath: "/site"}).Build(ctx); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"about/index.html", "es/about/index.html"} {
		assertContainsAll(t, p, readOut(t, out, p),
			`hreflang="en" href="https://example.com/site/about"`,
			`hreflang="es" href="https://example.com/site/es/about"`,
			`hreflang="x-default" href="https://example.com/site/about"`,
		)
	}
}

func TestExportAlternatesIncludeBase(t *testing.T) {
	for _, origin := range []string{"https://example.com", "https://example.com/site"} {
		t.Run(origin, func(t *testing.T) { checkExportAlternates(t, origin) })
	}
}

func TestRewriteBaseURLs_PrefixesSrcset(t *testing.T) {
	b := &Builder{BasePath: "/gofastr"}
	in := `<picture><source srcset="/img/hero-400.webp 400w, /img/hero-800.webp 800w" sizes="100vw">` +
		`<source type="image/avif" srcset="/__gofastr/img/a.avif 1x, /__gofastr/img/b.avif 2x">` +
		`<img class="fui-image__img" src="/img/hero.jpg" srcset="/img/hero.jpg, https://cdn.example.com/x.jpg 2x, //cdn.example.com/y.jpg 3x" alt=""></picture>` +
		`<img srcset="data:image/jpeg;base64,/9j/4AAQ 1x, photo.jpg 2x" alt="">`
	assertContainsAll(t, "rewriteBaseURLs", b.rewriteBaseURLs(in),
		`srcset="/gofastr/img/hero-400.webp 400w, /gofastr/img/hero-800.webp 800w"`,
		`srcset="/gofastr/__gofastr/img/a.avif 1x, /gofastr/__gofastr/img/b.avif 2x"`,
		`src="/gofastr/img/hero.jpg"`,
		`srcset="/gofastr/img/hero.jpg, https://cdn.example.com/x.jpg 2x, //cdn.example.com/y.jpg 3x"`,
		`srcset="data:image/jpeg;base64,/9j/4AAQ 1x, photo.jpg 2x"`,
	)
	if apex := (&Builder{}).rewriteBaseURLs(in); apex != in {
		t.Errorf("apex export altered srcset:\n%s", apex)
	}
}

func TestRewriteBaseURLs_IgnoresAttrCase(t *testing.T) {
	out := (&Builder{BasePath: "/docs"}).rewriteBaseURLs(`<a HREF="/up">up</a><img Src="/a.png" SRCSET="/b.png 2x" alt="">`)
	assertContainsAll(t, "rewriteBaseURLs", out, `HREF="/docs/up"`, `Src="/docs/a.png"`, `SRCSET="/docs/b.png 2x"`)
}

func TestBasePrefixesVideoPosterAndFormaction(t *testing.T) {
	video := ui.Video(ui.VideoConfig{Sources: []ui.VideoSource{{URL: "/media/a.mp4", Type: "video/mp4"}}, Width: 640, Height: 360, Poster: "/media/a.jpg", Label: "Tour"})
	out := (&Builder{BasePath: "/repo"}).rewriteBaseURLs(string(video) + `<button formaction="/save">Save</button><video poster="https://cdn.example.com/b.jpg"></video>`)
	assertContainsAll(t, "rewriteBaseURLs", out, `="/repo/media/a.mp4"`, `poster="/repo/media/a.jpg"`, `formaction="/repo/save"`, `poster="https://cdn.example.com/b.jpg"`)
}

func TestBasePrefixesPollAndActionEndpoint(t *testing.T) {
	out := (&Builder{BasePath: "/gofastr"}).rewriteBaseURLs(`<div data-cui-poll-src="/feed/latest"></div><form data-hui-action-endpoint="/__actions/save"></form>`)
	assertContainsAll(t, "rewriteBaseURLs", out, `data-cui-poll-src="/gofastr/feed/latest"`, `data-hui-action-endpoint="/gofastr/__actions/save"`)
}

func TestBasePrefixesInterceptFrom(t *testing.T) {
	in := `<script type="application/json" id="gofastr-routes">[{"path":"/examples/catalog"},{"path":"/examples/catalog/:id","intercept":{"from":"/examples/catalog","also":["/tour"],"as":"drawer"}},{"path":"/x","layouts":["from \"/not-a-path\""]}]</script>`
	assertContainsAll(t, "rewriteBaseURLs", (&Builder{BasePath: "/gofastr"}).rewriteBaseURLs(in),
		`"path":"/gofastr/examples/catalog"`, `"from":"/gofastr/examples/catalog"`, `"also":["/gofastr/tour"]`, `"as":"drawer"`, `from \"/not-a-path\"`)
}

func TestBasePrefixesRouteGraphScriptsAndRedirect(t *testing.T) {
	in := `<script type="application/json" id="gofastr-routes">[{"path":"/old","redirect":"/new"},{"path":"/docs","docScripts":["/static/a.js","/__gofastr/b.js"]},{"path":"/__gofastr/x"}]</script>`
	out := (&Builder{BasePath: "/gofastr"}).rewriteBaseURLs(in)
	assertContainsAll(t, "rewriteBaseURLs", out, `"redirect":"/gofastr/new"`, `"docScripts":["/gofastr/static/a.js","/gofastr/__gofastr/b.js"]`, `"path":"/gofastr/__gofastr/x"`)
	if strings.Contains(out, "/gofastr/gofastr/") {
		t.Errorf("path prefixed twice: %s", out)
	}
}

func TestBasePrefixesRuntimeURLAttributes(t *testing.T) {
	in := `<button data-hui-action-untoggle="/api/unlike"></button><button data-cui-rpc="/api/save" data-cui-rpc-navigate="/done"></button><main data-cui-intercept-panel="/records/7"></main><form data-search-page="/search"></form>`
	assertContainsAll(t, "rewriteBaseURLs", (&Builder{BasePath: "/gofastr"}).rewriteBaseURLs(in),
		`data-hui-action-untoggle="/gofastr/api/unlike"`, `data-cui-rpc="/gofastr/api/save"`,
		`data-cui-rpc-navigate="/gofastr/done"`, `data-cui-intercept-panel="/gofastr/records/7"`, `data-search-page="/gofastr/search"`)
}

type seoScreen struct{}

func (seoScreen) Render() render.HTML { return render.Text("catalog") }
func (seoScreen) ScreenSEO(context.Context) uihost.SEO {
	return uihost.SEO{Description: "Browse the catalog", Canonical: "https://example.com/products"}
}

func TestExportLLMMDKeepsSEOFrontMatter(t *testing.T) {
	a := coreapp.NewApp("t")
	a.Register("/", &homeScreen{}, nil)
	a.RegisterScreen(coreapp.NewScreen("/products", seoScreen{}).WithTitle("Products"), nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	srv := httptest.NewServer(uihost.New(a, uihost.WithPublicLLMMD()))
	t.Cleanup(srv.Close)
	resp, err := srv.Client().Get(srv.URL + "/products/llm.md")
	if err != nil {
		t.Fatal(err)
	}
	live, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(live), `description: "Browse the catalog"`) {
		t.Fatalf("live llm.md lacks SEO front matter:\n%s", live)
	}
	if got := readOut(t, out, "products/llm.md"); got != string(live) {
		t.Errorf("exported llm.md differs from live:\n%s\nvs:\n%s", got, live)
	}
}

type pathLinks struct{ component.ContextOnly }

func (pathLinks) RenderCtx(ctx context.Context) render.HTML {
	r := coreapp.RequestFromContext(ctx)
	return render.HTML(`<a href="` + r.URL.Path + `/7">row 7</a>`)
}

type itemLinks struct{ pathLinks }

func (itemLinks) SetParams(map[string]string) {}
func (itemLinks) StaticPaths(context.Context) []map[string]string {
	return []map[string]string{{"id": "a#b"}}
}

func TestExportDocSeesPageRequest(t *testing.T) {
	a := coreapp.NewApp("t")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/customers", pathLinks{}, nil)
	a.Register("/items/:id", itemLinks{}, nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	assertContainsAll(t, "customers/index.html", readOut(t, out, "customers/index.html"), "/customers/7")
	assertContainsAll(t, "customers/llm.md", readOut(t, out, "customers/llm.md"), "/customers/7")
	assertContainsAll(t, "items/a#b/llm.md", readOut(t, out, "items/a#b/llm.md"), "/items/a#b/7")
}

type docLinkScreen struct{ component.ContextOnly }

func (docLinkScreen) RenderCtx(ctx context.Context) render.HTML {
	return "<p>" + render.Text(exportHello.Text(ctx)) + `</p><a href="/about">about</a><a href="/brochure.pdf">pdf</a>`
}

func TestExportWritesLocaleLLMMD(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "brochure.pdf"), []byte("pdf"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := coreapp.NewApp("SSGLocaleDoc")
	a.Register("/", docLinkScreen{}, nil)
	a.Register("/about", docLinkScreen{}, nil)
	host := uihost.New(a, uihost.WithStaticDir(src))
	ctx := setupEsLocales(t, host)
	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out}).Build(ctx); err != nil {
		t.Fatalf("Build: %v", err)
	}
	for file, wants := range map[string][]string{
		"es/about/llm.md": {"Hola", "(/es/about)", "(/brochure.pdf)"},
		"es/llm.md":       {"Hola", "(/es/about)"},
		"es/llm-pages.md": {"/es/about/llm.md"},
		"about/llm.md":    {"Hello", "(/about)", "(/brochure.pdf)"},
		"llm-pages.md":    {"/about/llm.md"},
	} {
		assertContainsAll(t, file, readOut(t, out, file), wants...)
	}
}

var indexRowLink = regexp.MustCompile(`^\| \[[^\]]*\]\(([^)]*)\)`)

type goneScreen struct{}

func (*goneScreen) ScreenStatusCode() int { return 404 }
func (*goneScreen) Render() render.HTML   { return "<p>gone</p>" }

func TestExpandLiteralColonRoute(t *testing.T) {
	const route = "/a:b"
	a := coreapp.NewApp("literal-colon")
	a.Register(route, &homeScreen{}, nil)
	if _, params, ok := a.Router.Resolve(route); !ok || len(params) != 0 {
		t.Fatalf("router resolved %q = %t params=%v", route, ok, params)
	}
	if paths, err := expandRoute(context.Background(), a, route); err != nil || !slices.Equal(paths, []string{route}) {
		t.Fatalf("expandRoute(%q) = %v, %v", route, paths, err)
	}
}

type nonPortableCase struct {
	name, route, slug, locale string
	redirect                  bool
}

func checkNonPortableRoute(t *testing.T, tc nonPortableCase) {
	a := coreapp.NewApp("portable-path")
	a.Register("/", &homeScreen{}, nil)
	switch {
	case tc.redirect:
		a.Redirect(tc.route, "/")
	case tc.slug != "":
		a.Register(tc.route, &keyedScreen{paths: []map[string]string{{"slug": tc.slug}}}, nil)
	case tc.route != "/":
		a.Register(tc.route, &homeScreen{}, nil)
	}
	host := uihost.New(a)
	if tc.locale != "" {
		host.SetPathLocales(i18n.PathLocales{Default: "en", Prefixed: []string{tc.locale}})
	}
	root := t.TempDir()
	_, err := (&Builder{Host: host, OutDir: filepath.Join(root, "site")}).Build(context.Background())
	if err == nil || !strings.Contains(err.Error(), tc.route) || !strings.Contains(err.Error(), "portable filename") {
		t.Errorf("Build = %v, want portable filename error for %q", err, tc.route)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Errorf("export touched output before rejecting %q: %v (err=%v)", tc.route, entries, err)
	}
}

func TestBuildRefusesNonPortableRouteBeforeWriting(t *testing.T) {
	for _, tc := range []nonPortableCase{
		{name: "colon", route: "/a:b"},
		{name: "nested reserved name", route: "/posts/CoN.txt"},
		{name: "trailing dot", route: "/posts/ending."},
		{name: "reserved punctuation", route: "/has*star"},
		{name: "question mark", route: "/posts/:slug", slug: "a?b"},
		{name: "expanded path", route: "/posts/:slug", slug: "chapter/a:b"},
		{name: "redirect", route: "/old/AUX", redirect: true},
		{name: "escaped redirect", route: "/old/A%55X", redirect: true},
		{name: "locale prefix", route: "/", locale: "aux"},
	} {
		t.Run(tc.name, func(t *testing.T) { checkNonPortableRoute(t, tc) })
	}
}

func checkIndexDocLinksExist(t *testing.T, out, index, md string) {
	t.Helper()
	for _, line := range strings.Split(md, "\n") {
		if m := indexRowLink.FindStringSubmatch(line); m != nil {
			if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(strings.TrimPrefix(m[1], "/")))); err != nil {
				t.Errorf("%s links missing %s", index, m[1])
			}
		}
	}
}

func TestExportIndexLinksWrittenDocs(t *testing.T) {
	a := coreapp.NewApp("t")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/products/:slug", &productScreen{}, nil)
	a.Register("/gone", &goneScreen{}, nil)
	host := uihost.New(a)
	host.SetPathLocales(i18n.PathLocales{Default: "en", Prefixed: []string{"es"}})
	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	for _, index := range []string{"llm-pages.md", "es/llm-pages.md"} {
		md := readOut(t, out, index)
		pre := strings.TrimSuffix(strings.TrimSuffix(index, "llm-pages.md"), "/")
		if pre != "" {
			pre = "/" + pre
		}
		assertContainsAll(t, index, md, "("+pre+"/products/alpha/llm.md)", "("+pre+"/products/beta/llm.md)")
		checkIndexDocLinksExist(t, out, index, md)
	}
}

func TestExportIndexLinksUseBasePath(t *testing.T) {
	const base = "/repo"
	a := coreapp.NewApp("t")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/about", &homeScreen{}, nil)
	a.Register("/products/:slug", &productScreen{}, nil)
	overlay := coreapp.NewScreen("/details", &homeScreen{})
	overlay.Type = coreapp.ScreenDrawer
	a.RegisterScreen(overlay, nil)
	host := uihost.New(a)
	host.SetPathLocales(i18n.PathLocales{Default: "en", Prefixed: []string{"es"}})
	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out, BasePath: base}).Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, locale := range []string{"", "/es"} {
		index := strings.TrimPrefix(locale+"/llm-pages.md", "/")
		md := readOut(t, out, index)
		for _, p := range []string{"/llm.md", "/about/llm.md", "/products/alpha/llm.md", "/details/llm.md"} {
			readOut(t, out, strings.TrimPrefix(locale+p, "/"))
			assertContainsAll(t, index, md, "]("+base+locale+p+")")
		}
		if strings.Contains(md, "/api/llm.md") {
			t.Errorf("%s links /api/llm.md:\n%s", index, md)
		}
	}
}

type invalidDocStatus struct{ code int }

func (s invalidDocStatus) ScreenStatusCode() int { return s.code }
func (invalidDocStatus) Render() render.HTML     { return "<p>Exported page</p>" }

func TestExportIgnoresInvalidDocStatus(t *testing.T) {
	a := coreapp.NewApp("status")
	a.Register("/below", invalidDocStatus{code: 99}, nil)
	a.Register("/above", invalidDocStatus{code: 1000}, nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	index := readOut(t, out, "llm-pages.md")
	for _, route := range []string{"below", "above"} {
		t.Run(route, func(t *testing.T) {
			readOut(t, out, route+"/index.html")
			readOut(t, out, route+"/llm.md")
			assertContainsAll(t, "index", index, "](/"+route+"/llm.md)")
		})
	}
}

type linkingScreen struct{}

func (linkingScreen) Render() render.HTML {
	return `<p><a href="/about">About</a> <a href="/repo/intro">Intro</a> <img src="/__gofastr/icons/icon.png" alt="logo"> <a href="//cdn.example/x">CDN</a></p>`
}

func TestExportDocBodyLinksUseBasePath(t *testing.T) {
	const base = "/repo"
	a := coreapp.NewApp("t")
	a.Register("/", linkingScreen{}, nil)
	a.Register("/about", &homeScreen{}, nil)
	a.Register("/repo/intro", &homeScreen{}, nil)
	host := uihost.New(a)
	host.SetPathLocales(i18n.PathLocales{Default: "en", Prefixed: []string{"es"}})
	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out, BasePath: base}).Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertContainsAll(t, "llm.md", readOut(t, out, "llm.md"),
		"]("+base+"/about)", "]("+base+"/repo/intro)", "]("+base+"/__gofastr/icons/icon.png)", "](//cdn.example/x)")
	assertContainsAll(t, "es/llm.md", readOut(t, out, "es/llm.md"),
		"]("+base+"/es/about)", "]("+base+"/es/repo/intro)", "]("+base+"/__gofastr/icons/icon.png)", "](//cdn.example/x)")
}

func testAppIconsStatic(t *testing.T) map[int][]byte {
	t.Helper()
	img := stdimage.NewNRGBA(stdimage.Rect(0, 0, 32, 32))
	for y := range 32 {
		for x := range 32 {
			img.Set(x, y, color.NRGBA{R: 30, G: 90, B: 200, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode test icon: %v", err)
	}
	out := make(map[int][]byte, len(uihost.AppIconSizes()))
	for _, size := range uihost.AppIconSizes() {
		out[size] = buf.Bytes()
	}
	return out
}

func TestBuildWritesSitemapAndRobots(t *testing.T) {
	a := coreapp.NewApp("SSGTest")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/about", &homeScreen{}, nil)
	a.Register("/products/:slug", &productScreen{}, nil)
	a.Register("/admin", &homeScreen{}, nil)
	host := uihost.New(a,
		uihost.WithSitemap(uihost.SitemapConfig{BaseURL: "https://example.com", ExcludePaths: []string{"/admin"}}),
		uihost.WithRobots(uihost.RobotsConfig{Disallow: []string{"/admin"}}),
	)
	out := t.TempDir()
	res, err := (&Builder{Host: host, OutDir: out}).Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	sm := readOut(t, out, "sitemap.xml")
	assertContainsAll(t, "sitemap.xml", sm,
		"<loc>https://example.com/</loc>", "<loc>https://example.com/about/</loc>",
		"<loc>https://example.com/products/alpha/</loc>", "<loc>https://example.com/products/beta/</loc>")
	if strings.Contains(sm, "/admin") {
		t.Errorf("sitemap.xml leaked excluded /admin:\n%s", sm)
	}
	assertContainsAll(t, "robots.txt", readOut(t, out, "robots.txt"), "Disallow: /admin", "Sitemap: https://example.com/sitemap.xml")
	for _, want := range []string{"/sitemap.xml", "/robots.txt"} {
		if !slices.Contains(res.Assets, want) {
			t.Errorf("res.Assets missing %s: %v", want, res.Assets)
		}
	}
}

func checkSitemapRobotsBase(t *testing.T, baseURL, site string) {
	a := coreapp.NewApp("SSGTest")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/about", &homeScreen{}, nil)
	host := uihost.New(a, uihost.WithSitemap(uihost.SitemapConfig{BaseURL: baseURL}), uihost.WithRobots(uihost.RobotsConfig{}))
	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out, BasePath: "/gofastr"}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	sm := readOut(t, out, "sitemap.xml")
	assertContainsAll(t, "sitemap.xml", sm, "<loc>"+site+"/</loc>", "<loc>"+site+"/about/</loc>")
	if n := strings.Count(sm, "<loc>"); n != 2 {
		t.Errorf("sitemap lists %d URLs, want 2:\n%s", n, sm)
	}
	assertContainsAll(t, "robots.txt", readOut(t, out, "robots.txt"), "Sitemap: "+site+"/sitemap.xml\n")
}

func TestBuildSitemapRobotsBasePath(t *testing.T) {
	for _, c := range []struct{ baseURL, site string }{
		{"https://user.github.io", "https://user.github.io/gofastr"},
		{"https://user.github.io/gofastr", "https://user.github.io/gofastr"},
		{"https://user.github.io/gofastr/", "https://user.github.io/gofastr"},
		{"https://user.github.io/mygofastr", "https://user.github.io/mygofastr/gofastr"},
	} {
		t.Run(c.baseURL, func(t *testing.T) { checkSitemapRobotsBase(t, c.baseURL, c.site) })
	}
}

func TestBuildSkipsSitemapRobotsWhenNotConfigured(t *testing.T) {
	a := coreapp.NewApp("SSGTest")
	a.Register("/", &homeScreen{}, nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	for _, f := range []string{"sitemap.xml", "robots.txt"} {
		if _, err := os.Stat(filepath.Join(out, f)); err == nil {
			t.Errorf("%s must not be written when unconfigured", f)
		}
	}
}

func TestBuildKeepsUserSuppliedRobotsAndSitemap(t *testing.T) {
	staticDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(staticDir, "robots.txt"), []byte("User-agent: *\nDisallow: /mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staticDir, "sitemap.xml"), []byte("<urlset>mine</urlset>"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := coreapp.NewApp("SSGTest")
	a.Register("/", &homeScreen{}, nil)
	host := uihost.New(a, uihost.WithStaticDir(staticDir), uihost.WithSitemap(uihost.SitemapConfig{BaseURL: "https://example.com"}), uihost.WithRobots(uihost.RobotsConfig{}))
	out := t.TempDir()
	res, err := (&Builder{Host: host, OutDir: out}).Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	for _, p := range []string{"/robots.txt", "/sitemap.xml"} {
		if n := slices.Index(res.Assets, p); n < 0 || slices.Contains(res.Assets[n+1:], p) {
			t.Errorf("assets list %s other than once: %v", p, res.Assets)
		}
	}
	assertContainsAll(t, "robots.txt", readOut(t, out, "robots.txt"), "Disallow: /mine")
	if got := readOut(t, out, "sitemap.xml"); got != "<urlset>mine</urlset>" {
		t.Errorf("user sitemap.xml = %q", got)
	}
}

func TestBuildDumpsAppIcons(t *testing.T) {
	a := coreapp.NewApp("SSGTest")
	a.Register("/", &homeScreen{}, nil)
	out := t.TempDir()
	res, err := (&Builder{Host: uihost.New(a, uihost.WithAppIcons(testAppIconsStatic(t))), OutDir: out}).Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	for _, rel := range []string{"__gofastr/icons/icon-32.png", "__gofastr/icons/icon-180.png", "__gofastr/icons/icon-192.png", "__gofastr/icons/icon-512.png", "favicon.ico"} {
		if _, err := os.Stat(filepath.Join(out, rel)); err != nil {
			t.Errorf("missing exported icon %s: %v", rel, err)
		}
	}
	if !slices.Contains(res.Assets, "/__gofastr/icons/icon-192.png") {
		t.Errorf("res.Assets missing icon entries: %v", res.Assets)
	}
}

func checkSitemapOnlyExported(t *testing.T, baseURL, basePath, site string) {
	a := coreapp.NewApp("SitemapSkips")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/about", &homeScreen{}, nil)
	a.Register("/docs/about", &homeScreen{}, nil)
	a.Register("/broken", &homeScreen{}, nil)
	a.RegisterScreen(coreapp.NewScreen("/gone", nfDeclaredGone{}), nil)
	out := t.TempDir()
	b := &Builder{Host: uihost.New(a, uihost.WithSitemap(uihost.SitemapConfig{BaseURL: baseURL})), OutDir: out, BasePath: basePath, ExcludeRoutes: []string{"/broken", "/docs"}}
	if _, err := b.Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	sm := readOut(t, out, "sitemap.xml")
	assertContainsAll(t, "sitemap.xml", sm, "<loc>"+site+"/</loc>", "<loc>"+site+"/about/</loc>")
	for _, gone := range []string{"/broken", "/gone", "/docs/about"} {
		if strings.Contains(sm, site+gone) {
			t.Errorf("sitemap lists skipped %s:\n%s", gone, sm)
		}
	}
	if n := strings.Count(sm, "<url>"); n != 2 {
		t.Errorf("sitemap has %d entries, want 2:\n%s", n, sm)
	}
}

func TestSitemapListsOnlyExportedPages(t *testing.T) {
	for _, c := range []struct{ baseURL, basePath, site string }{
		{"https://example.com", "", "https://example.com"},
		{"https://example.com", "/sub", "https://example.com/sub"},
		{"https://example.com/sub", "/sub", "https://example.com/sub"},
		{"https://example.com/docs", "", "https://example.com/docs"},
	} {
		t.Run(c.baseURL+c.basePath, func(t *testing.T) { checkSitemapOnlyExported(t, c.baseURL, c.basePath, c.site) })
	}
}

func TestSitemapLocalesListOnlyExported(t *testing.T) {
	a := coreapp.NewApp("SitemapLocales")
	a.Register("/", &helloScreen{}, nil)
	a.Register("/about", &helloScreen{}, nil)
	a.Register("/broken", &helloScreen{}, nil)
	host := uihost.New(a, uihost.WithSitemap(uihost.SitemapConfig{BaseURL: "https://example.com"}))
	ctx := setupEsLocales(t, host)
	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out, ExcludeRoutes: []string{"/broken"}}).Build(ctx); err != nil {
		t.Fatalf("Build: %v", err)
	}
	sm := readOut(t, out, "sitemap.xml")
	assertContainsAll(t, "sitemap.xml", sm, "<loc>https://example.com/es/about/</loc>", "<loc>https://example.com/about/</loc>")
	if strings.Contains(sm, "broken") {
		t.Errorf("sitemap lists excluded /broken:\n%s", sm)
	}
}

type flipScreen struct {
	productScreen
	calls *int
}

func (f *flipScreen) StaticPaths(context.Context) []map[string]string {
	*f.calls++
	if *f.calls%2 == 0 {
		return []map[string]string{{"slug": "beta"}, {"slug": "alpha"}}
	}
	return []map[string]string{{"slug": "alpha"}, {"slug": "beta"}}
}

func TestSitemapKeysEntriesByPage(t *testing.T) {
	a := coreapp.NewApp("SitemapFlip")
	a.Register("/", &homeScreen{}, nil)
	calls := 0
	a.Register("/products/:slug", &flipScreen{calls: &calls}, nil)
	a.Redirect("/products/beta", "/")
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a, uihost.WithSitemap(uihost.SitemapConfig{BaseURL: "https://example.com"})), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	sm := readOut(t, out, "sitemap.xml")
	if !strings.Contains(sm, "https://example.com/products/alpha") || strings.Contains(sm, "https://example.com/products/beta") {
		t.Errorf("sitemap wrong:\n%s", sm)
	}
}

type growScreen struct {
	productScreen
	calls *int
}

func (g *growScreen) StaticPaths(context.Context) []map[string]string {
	*g.calls++
	if *g.calls%2 == 0 {
		return []map[string]string{{"slug": "alpha"}, {"slug": "gamma"}}
	}
	return []map[string]string{{"slug": "alpha"}}
}

func TestSitemapDropsUnwrittenPages(t *testing.T) {
	a := coreapp.NewApp("SitemapGrow")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/admin", &homeScreen{}, nil)
	calls := 0
	a.Register("/products/:slug", &growScreen{calls: &calls}, nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a, uihost.WithSitemap(uihost.SitemapConfig{BaseURL: "https://example.com"})), OutDir: out, ExcludeRoutes: []string{"/admin"}}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	sm := readOut(t, out, "sitemap.xml")
	assertContainsAll(t, "sitemap.xml", sm, "https://example.com/products/alpha")
	for _, gone := range []string{"/admin", "/products/gamma"} {
		if strings.Contains(sm, "https://example.com"+gone) {
			t.Errorf("sitemap lists unwritten %s:\n%s", gone, sm)
		}
	}
}

func buildPWASite(t *testing.T, basePath string, offline ...component.Component) string {
	t.Helper()
	var offlineScreen component.Component
	if len(offline) > 0 {
		offlineScreen = offline[0]
	}
	staticDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(staticDir, "icons"), 0o755); err != nil {
		t.Fatal(err)
	}
	for rel, body := range map[string]string{
		filepath.Join("icons", "icon-192.png"): "png-192",
		"hero.png":                             "png-hero",
	} {
		if err := os.WriteFile(filepath.Join(staticDir, rel), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	a := coreapp.NewApp("Meridian")
	a.Register("/", &homeScreen{}, nil)
	host := uihost.New(a, uihost.WithStaticDir(staticDir), uihost.WithPWA(uihost.PWAConfig{
		ThemeColor:    "#112233",
		Icons:         []uihost.PWAIcon{{Src: "/icons/icon-192.png", Sizes: "192x192", Type: "image/png"}},
		Precache:      []string{"/hero.png"},
		OfflineScreen: offlineScreen,
	}))
	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out, BasePath: basePath}).Build(context.Background()); err != nil {
		t.Fatalf("build: %v", err)
	}
	return out
}

func readOut(t *testing.T, out, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("expected %s in export: %v", rel, err)
	}
	return string(b)
}

func readJSONMap(t *testing.T, out, rel string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(readOut(t, out, rel)), &m); err != nil {
		t.Fatalf("%s invalid JSON: %v", rel, err)
	}
	return m
}

func TestBuildEmitsPWAAssets(t *testing.T) {
	out := buildPWASite(t, "")
	m := readJSONMap(t, out, "manifest.webmanifest")
	if m["start_url"] != "/" || m["scope"] != "/" {
		t.Errorf("apex manifest = %v / %v, want / / /", m["start_url"], m["scope"])
	}
	if sw := readOut(t, out, "service-worker.js"); !strings.Contains(sw, `"/__gofastr/runtime.js"`) || !strings.Contains(sw, `"/hero.png"`) {
		t.Errorf("sw missing shell/assets:\n%s", sw)
	}
	if reg := readOut(t, out, "__gofastr/pwa/register.js"); !strings.Contains(reg, `var url = "/service-worker.js"`) {
		t.Errorf("register.js wrong target:\n%s", reg)
	}
	if off := readOut(t, out, "__gofastr/pwa/offline/index.html"); !strings.Contains(strings.ToLower(off), "offline") {
		t.Errorf("offline page missing offline content:\n%s", off)
	}
	if page := readOut(t, out, "index.html"); !strings.Contains(page, `<link rel="manifest" href="/manifest.webmanifest">`) {
		t.Errorf("exported page missing manifest link:\n%s", page)
	}
}

func TestBuildPWABasePath(t *testing.T) {
	out := buildPWASite(t, "/sub")
	m := readJSONMap(t, out, "manifest.webmanifest")
	if m["start_url"] != "/sub/" || m["scope"] != "/sub/" || m["id"] != "/sub/" {
		t.Errorf("base manifest = %v / %v / %v", m["start_url"], m["scope"], m["id"])
	}
	if icons := m["icons"].([]any); icons[0].(map[string]any)["src"] != "/sub/icons/icon-192.png" {
		t.Errorf("icon src = %v", icons[0])
	}
	sw := readOut(t, out, "service-worker.js")
	for _, want := range []string{`"/sub/__gofastr/runtime.js"`, `"/sub/hero.png"`, `"/sub/__gofastr/pwa/offline"`} {
		if !strings.Contains(sw, want) {
			t.Errorf("sw missing %s:\n%s", want, sw)
		}
	}
	if strings.Contains(sw, `"/__gofastr/runtime.js"`) {
		t.Errorf("sw kept unprefixed shell entry:\n%s", sw)
	}
	if reg := readOut(t, out, "__gofastr/pwa/register.js"); !strings.Contains(reg, `var url = "/sub/service-worker.js"`) || !strings.Contains(reg, `scope: "/sub/"`) {
		t.Errorf("register.js wrong base:\n%s", reg)
	}
	if off := readOut(t, out, "__gofastr/pwa/offline/index.html"); !strings.Contains(off, `href="/sub/__gofastr/app.css"`) {
		t.Errorf("offline page assets not base-prefixed:\n%s", off)
	}
}

type pwaStyledOffline struct{ styles []*registry.Style }

func (c pwaStyledOffline) Render() render.HTML {
	out := render.HTML("<p>offline</p>")
	for _, st := range c.styles {
		out += st.WrapHTML(render.HTML(`<div class="x">x</div>`))
	}
	return out
}

func TestBuildPWAPrecacheEntriesAllResolve(t *testing.T) {
	out := buildPWASite(t, "/sub", pwaStyledOffline{pwaCompStyles})
	sw := readOut(t, out, "service-worker.js")
	_, after, ok := strings.Cut(sw, "var PRECACHE = ")
	if !ok {
		t.Fatalf("no PRECACHE in sw:\n%s", sw)
	}
	var precache []string
	if err := json.Unmarshal([]byte(after[:strings.Index(after, ";\n")]), &precache); err != nil {
		t.Fatalf("PRECACHE not JSON: %v", err)
	}
	for _, u := range precache {
		p := strings.TrimPrefix(u, "/sub")
		if q := strings.IndexAny(p, "?#"); q >= 0 {
			p = p[:q]
		}
		rel := strings.TrimPrefix(p, "/")
		if p == "/__gofastr/pwa/offline" {
			rel = "__gofastr/pwa/offline/index.html"
		}
		if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(rel))); err != nil {
			t.Errorf("precached URL %s missing file %s", u, rel)
		}
	}
}

func TestBuildNoPWAAssetsWithoutOption(t *testing.T) {
	a := coreapp.NewApp("x")
	a.Register("/", &homeScreen{}, nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("build: %v", err)
	}
	for _, rel := range []string{"manifest.webmanifest", "service-worker.js", "__gofastr/pwa/register.js", "__gofastr/pwa/offline/index.html"} {
		if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(rel))); err == nil {
			t.Errorf("%s should not exist without WithPWA", rel)
		}
	}
}

func checkPWAHashesSuppliedFile(t *testing.T, rel string) {
	a := coreapp.NewApp("t")
	a.Register("/", &homeScreen{}, nil)
	host := uihost.New(a, uihost.WithPWA(uihost.PWAConfig{}))
	host.SetPathLocales(i18n.PathLocales{Default: "en", Prefixed: []string{"es"}})
	src := fstest.MapFS{rel: {Data: []byte("original")}}
	host.SetStaticFS(src)
	b := &Builder{Host: host, OutDir: t.TempDir()}
	build := func() string {
		if _, err := b.Build(context.Background()); err != nil {
			t.Fatal(err)
		}
		return readOut(t, b.OutDir, "service-worker.js")
	}
	first := build()
	src[rel].Data = []byte("updated")
	second := build()
	if got := readOut(t, b.OutDir, rel); got != "updated" {
		t.Fatalf("supplied file = %q, want updated", got)
	}
	if first == second {
		t.Error("supplied file changed but worker stayed identical")
	}
	if second != build() {
		t.Error("unchanged supplied file produced different worker")
	}
}

func TestPWAHashesSuppliedFiles(t *testing.T) {
	for _, rel := range []string{"__gofastr/pwa/offline/index.html", "__gofastr/pwa/register.js", "manifest.webmanifest", "es/manifest.webmanifest"} {
		t.Run(rel, func(t *testing.T) { checkPWAHashesSuppliedFile(t, rel) })
	}
}

func TestPWAOfflinePageCarriesCSP(t *testing.T) {
	policy := "default-src 'self'; font-src 'self' https://fonts.gstatic.com; frame-ancestors 'none'"
	a := coreapp.NewApp("t")
	a.Register("/", &homeScreen{}, nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a, uihost.WithPWA(uihost.PWAConfig{ThemeColor: "#112233"})), OutDir: out, ContentSecurityPolicy: policy}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	page := readOut(t, out, "__gofastr/pwa/offline/index.html")
	want := `<meta http-equiv="Content-Security-Policy" content="default-src 'self'; font-src 'self' https://fonts.gstatic.com">`
	if !strings.Contains(page, want) {
		t.Errorf("offline page lacks CSP meta %s:\n%s", want, page)
	}
}

type linkHome struct{}

func (linkHome) Render() render.HTML {
	return `<a href="/items/a%23b">item</a><a href="/items/caf%C3%A9">c</a>`
}

func TestPWAPrecachesEscapedPagePath(t *testing.T) {
	a := coreapp.NewApp("Esc")
	a.Register("/", linkHome{}, nil)
	a.Register("/items/:id", &keyedScreen{paths: []map[string]string{{"id": "a#b"}, {"id": "café"}}}, nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a, uihost.WithPWA(uihost.PWAConfig{})), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	sw := readOut(t, out, "service-worker.js")
	if !strings.Contains(sw, `"/items/a%23b/"`) || strings.Contains(sw, `"/items/a#b/"`) || !strings.Contains(sw, `"/items/a%23b/llm.md"`) {
		t.Errorf("worker escaped precache wrong:\n%s", sw)
	}
	home := readOut(t, out, "index.html")
	for _, want := range []string{`href="/items/a%23b/"`, `href="/items/caf%C3%A9/"`} {
		if !strings.Contains(home, want) {
			t.Errorf("home lacks %s", want)
		}
	}
	readOut(t, out, "items/a#b/index.html")
}

func TestExportWritesLocaleManifests(t *testing.T) {
	a := coreapp.NewApp("Meridian")
	a.Register("/", &homeScreen{}, nil)
	host := uihost.New(a, uihost.WithPWA(uihost.PWAConfig{}))
	cat := i18n.NewMapCatalog()
	cat.Set("es", exportHello.Key(), i18n.Message{Text: "Hola"})
	tr := i18n.NewTranslator(cat, "en")
	set, err := i18n.NewPathLocales(tr)
	if err != nil {
		t.Fatal(err)
	}
	host.SetPathLocales(set)
	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out, BasePath: "/sub"}).Build(i18n.WithTranslator(context.Background(), tr)); err != nil {
		t.Fatalf("build: %v", err)
	}
	m := readJSONMap(t, out, "es/manifest.webmanifest")
	if m["start_url"] != "/sub/es" || m["scope"] != "/sub/" || m["id"] != "/sub/" {
		t.Errorf("es manifest = %v / %v / %v", m["start_url"], m["scope"], m["id"])
	}
	if root := readJSONMap(t, out, "manifest.webmanifest"); root["start_url"] != "/sub/" {
		t.Errorf("root manifest start_url = %v", root["start_url"])
	}
	if page := readOut(t, out, "es/index.html"); !strings.Contains(page, `<link rel="manifest" href="/sub/es/manifest.webmanifest">`) {
		t.Errorf("es page should link its own manifest:\n%s", page)
	}
	if sw := readOut(t, out, "service-worker.js"); !strings.Contains(sw, `"/sub/es/manifest.webmanifest"`) {
		t.Errorf("worker should precache es manifest:\n%s", sw)
	}
}

func TestPWAStaticChromeE2E(t *testing.T) {
	if testing.Short() {
		t.Skip("boots Chrome")
	}
	execPath := chromedptest.BrowserPath(t)
	a := coreapp.NewApp("Static App")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/products/:slug", &productScreen{}, nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a, uihost.WithPWA(uihost.PWAConfig{})), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	srv := &http.Server{Handler: http.FileServer(http.Dir(out))}
	go srv.Serve(ln)

	ctx := chromedptest.Context(t, chromedptest.AllocatorOptions(chromedp.ExecPath(execPath)), chromedptest.Timeout(120*time.Second))
	if err := chromedp.Do(ctx, chromedp.Navigate(base+"/"), chromedp.WaitReady(chromedp.CSS("body"))); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	if err := chromedptest.Poll(ctx, `!!(navigator.serviceWorker && navigator.serviceWorker.controller)`, 30*time.Second); err != nil {
		t.Fatalf("service worker never took control: %v", err)
	}
	if err := srv.Close(); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Do(ctx, chromedp.Navigate(base+"/products/beta"), chromedp.WaitReady(chromedp.CSS("body"))); err != nil {
		t.Fatalf("offline navigation: %v", err)
	}
	var body, spa string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`document.body.innerText`, &body)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "product-beta") {
		t.Errorf("offline page = %q, want product-beta", body)
	}
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`fetch('/products/alpha/').then((r) => r.text(), (e) => 'failed: ' + e)`, &spa, chromedp.EvalAwaitPromise)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(spa, "product-alpha") {
		t.Errorf("offline SPA fetch missed precache: %.200q", spa)
	}
}

func TestSweepStaticDefaultCSPDirectives(t *testing.T) {
	for _, d := range []string{"default-src 'self'", "object-src 'none'", "form-action 'self'", "frame-ancestors 'none'", "base-uri 'none'", "worker-src 'self'", "require-trusted-types-for 'script'", "trusted-types gofastr"} {
		if !strings.Contains(staticExportCSP, d) {
			t.Errorf("the default export policy lacks %s: %s", d, staticExportCSP)
		}
	}
}

func TestSweepStaticCSPRefusesAngleBrackets(t *testing.T) {
	for _, p := range []string{"default-src 'self' <x", "default-src 'self' x>"} {
		if checkExportCSP(p) == nil {
			t.Errorf("checkExportCSP accepted %q", p)
		}
	}
}

func TestSweepStaticCSPMeta(t *testing.T) {
	own := `<html><head><meta http-equiv="Content-Security-Policy" content="default-src 'none'"></head></html>`
	if got := applyStaticCSP(own, staticExportCSP); got != own {
		t.Errorf("a page carrying its own policy meta was changed:\n%s", got)
	}
	got := applyStaticCSP("<html><head></head></html>", "default-src https://a.example/?x&y")
	if !strings.Contains(got, `content="default-src https://a.example/?x&amp;y"`) {
		t.Errorf("the meta does not escape &:\n%s", got)
	}
}

func TestSweepStaticSrcsetCommaEndsCandidate(t *testing.T) {
	if got := prefixSrcset("/a.png, /b.png 2x", "/base"); got != "/base/a.png, /base/b.png 2x" {
		t.Errorf("prefixSrcset = %q", got)
	}
}

func TestSweepStaticSlashLinksStayInBase(t *testing.T) {
	b := &Builder{BasePath: "/base"}
	pages := pageSet([]string{"/about"})
	if got := b.slashPageLinks(` href="/basex/about"`, pages); got != ` href="/basex/about"` {
		t.Errorf("a link outside the base path was slashed: %s", got)
	}
	if got := b.slashPageLinks(` href="/base/about"`, pages); got != ` href="/base/about/"` {
		t.Errorf("a page link under the base was not slashed: %s", got)
	}
	if got := (&Builder{}).slashPageLinks(` href="/items/caf%C3%A9"`, pageSet([]string{"/items/café"})); got != ` href="/items/caf%C3%A9/"` {
		t.Errorf("an escaped page link was not slashed: %s", got)
	}
}

func TestSweepStaticNotFoundPage(t *testing.T) {
	a := coreapp.NewApp("SSG404")
	a.SetDefaultLayout(coreapp.NewLayout("shell", coreapp.LayoutSpec{}, func(ctx context.Context, l *coreapp.LayoutTree) render.HTML {
		return render.Join(render.HTML(`<nav><a href="/about">about</a></nav>`), l.Primary())
	}))
	a.Register("/", &homeScreen{}, nil)
	a.Register("/about", &homeScreen{}, nil)
	out := t.TempDir()
	res, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	page := readOut(t, out, "404.html")
	for _, want := range []string{"data-cui-static", `http-equiv="Content-Security-Policy"`, `href="/about/"`} {
		if !strings.Contains(page, want) {
			t.Errorf("404.html lacks %s:\n%s", want, page)
		}
	}
	found := false
	for _, p := range res.Assets {
		found = found || p == "/404.html"
	}
	if !found {
		t.Errorf("Result.Assets lacks /404.html: %v", res.Assets)
	}
}

func TestSweepStaticKeepUnprefixedRedirect(t *testing.T) {
	a := coreapp.NewApp("Keep")
	a.Register("/about", &homeScreen{}, nil)
	a.Redirect("/old", "/about")
	b := &Builder{Host: uihost.New(a)}
	if b.keepUnprefixed("/old") {
		t.Error("a redirect's path is kept unprefixed")
	}
	if !b.keepUnprefixed("/nothing") {
		t.Error("a path no route or redirect takes is prefixed")
	}
}

func TestSweepStaticRedirectHelpers(t *testing.T) {
	if got := urlBytesEscaper("/a b\x01\x7f"); got != "/a%20b%01%7F" {
		t.Errorf("urlBytesEscaper = %q", got)
	}
	if got := (&Builder{}).redirectHref("/team", map[string]bool{"/team/": true}); got != "/team/" {
		t.Errorf("redirectHref to a page registered with its slash = %q", got)
	}
	if page := redirectPage(context.Background(), "/x", staticExportCSP); !strings.Contains(page, `<html lang="en">`) {
		t.Errorf("a redirect page without a locale is not English:\n%s", page)
	}
}

func TestSweepStaticExcludedRedirectAndDoc(t *testing.T) {
	a := coreapp.NewApp("Exclude")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/secret", &homeScreen{}, nil)
	a.Redirect("/old", "/")
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out, ExcludeRoutes: []string{"/old", "/secret/"}}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	for _, rel := range []string{"old/index.html", "secret/index.html", "secret/llm.md"} {
		if _, err := os.Stat(filepath.Join(out, rel)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("an excluded route wrote %s", rel)
		}
	}
	if idx := readOut(t, out, "llm-pages.md"); strings.Contains(idx, "/secret/llm.md") {
		t.Errorf("the doc index links an excluded route's doc:\n%s", idx)
	}
}

func TestSweepStaticRouteExcludedIsSegmentAligned(t *testing.T) {
	b := &Builder{ExcludeRoutes: []string{"/broken/"}}
	if !b.routeExcluded("/broken") || !b.routeExcluded("/broken/load") {
		t.Error("an entry does not cover its own route and subtree")
	}
	if b.routeExcluded("/brokenly") {
		t.Error("an entry covers a route that only shares its prefix")
	}
}

type sweepGatedPaths struct{}

func (sweepGatedPaths) Render() render.HTML         { return "<p>secret admin body</p>" }
func (sweepGatedPaths) SetParams(map[string]string) {}
func (sweepGatedPaths) StaticPaths(context.Context) []map[string]string {
	return []map[string]string{{"id": "abc"}}
}

func TestSweepStaticUnresolvedDocIsWithheld(t *testing.T) {
	a := coreapp.NewApp("t")
	gate := coreapp.PolicyFunc(func(ctx context.Context) coreapp.Decision {
		return coreapp.Decision{Kind: coreapp.DecisionBlock}
	})
	scr := coreapp.NewScreen("/admin/{id:int}", sweepGatedPaths{}).WithPolicy(gate)
	scr.Title = "Project NIGHTFALL"
	a.RegisterScreen(scr, nil)
	out := t.TempDir()
	b := &Builder{Host: uihost.New(a), OutDir: out}
	locales, err := b.planLocales(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.writeLLMMD(locales[0], &Result{}, map[string]bool{}); err != nil {
		t.Fatal(err)
	}
	if doc := readOut(t, out, "admin/abc/llm.md"); strings.Contains(doc, "NIGHTFALL") || strings.Contains(doc, "secret admin body") {
		t.Errorf("an unresolved path's doc carries the gated screen:\n%s", doc)
	}
}

type sweepBrokenFill struct{}

func (sweepBrokenFill) Load(context.Context) error {
	return errors.New("boom \u202eevil\x1b[31m")
}
func (sweepBrokenFill) Render() render.HTML { return "<p>fill</p>" }

func TestSweepStaticFillFailureIsScrubbed(t *testing.T) {
	a := coreapp.NewApp("Fill")
	aside := coreapp.NewOutlet("aside", coreapp.OutletOptions{})
	a.SetDefaultLayout(coreapp.NewLayout("shell", coreapp.LayoutSpec{Outlets: []*coreapp.Outlet{aside}}, func(ctx context.Context, l *coreapp.LayoutTree) render.HTML {
		return render.Join(l.Primary(), l.Place(aside))
	}))
	a.RegisterScreen(coreapp.NewScreen("/broken", &homeScreen{}).Fill(aside, sweepBrokenFill{}), nil)
	_, err := (&Builder{Host: uihost.New(a), OutDir: t.TempDir()}).Build(context.Background())
	if err == nil {
		t.Fatal("a contained fill failure did not refuse the export")
	}
	if strings.ContainsAny(err.Error(), "\u202e\x1b") {
		t.Errorf("the refusal carries unscrubbed error text: %q", err)
	}
}

func TestExportRejectsBlockedDefaultError(t *testing.T) {
	a := coreapp.NewApp("Fill")
	aside := coreapp.NewOutlet("aside", coreapp.OutletOptions{
		Default: sweepBrokenFill{},
		Policy:  coreapp.PolicyFunc(func(context.Context) coreapp.Decision { return decide.Block(403) }),
	})
	a.SetDefaultLayout(coreapp.NewLayout("shell", coreapp.LayoutSpec{Outlets: []*coreapp.Outlet{aside}}, func(_ context.Context, l *coreapp.LayoutTree) render.HTML {
		return render.Join(l.Primary(), l.Place(aside))
	}))
	a.Register("/broken", &homeScreen{}, nil)
	_, err := (&Builder{Host: uihost.New(a), OutDir: t.TempDir()}).Build(context.Background())
	if err == nil || !strings.Contains(err.Error(), "l:shell#aside") {
		t.Fatalf("Build error = %v, want the blocked outlet's default failure", err)
	}
}

func TestSweepStaticWalkSkipAndNilHost(t *testing.T) {
	a := coreapp.NewApp("Walk")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/products/:slug", &productScreen{}, nil)
	var seen []string
	err := Walk(context.Background(), uihost.New(a), func(p string) bool { return p == "/products/beta" }, func(p, _ string, err error) error {
		seen = append(seen, p)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range seen {
		if p == "/products/beta" {
			t.Errorf("Walk rendered a skipped path: %v", seen)
		}
	}
	if Walk(context.Background(), nil, nil, nil) == nil {
		t.Error("Walk accepted a nil host")
	}
	if _, err := (&Builder{OutDir: t.TempDir()}).Build(context.Background()); err == nil {
		t.Error("Build accepted a nil Host")
	}
	t.Chdir(t.TempDir())
	if _, err := (&Builder{Host: uihost.New(a), OutDir: " "}).Build(context.Background()); err == nil {
		t.Error("Build accepted a blank OutDir")
	}
}

type sweepContributor struct {
	start  error
	files  map[string][]byte
	pages  []string
	starts int
}

func (c *sweepContributor) ExportStart(context.Context) error { c.starts++; return c.start }
func (c *sweepContributor) ExportPage(_, html string) error {
	c.pages = append(c.pages, html)
	return nil
}
func (c *sweepContributor) ExportFiles(context.Context) (map[string][]byte, error) {
	return c.files, nil
}

func TestSweepStaticContributorContract(t *testing.T) {
	a := coreapp.NewApp("Contrib")
	a.Register("/", &homeScreen{}, nil)
	build := func(c *sweepContributor) error {
		_, err := (&Builder{Host: uihost.New(a), OutDir: t.TempDir(), Contributors: []Contributor{c}}).Build(context.Background())
		return err
	}
	if err := build(&sweepContributor{start: errors.New("no")}); err == nil {
		t.Error("a failed ExportStart did not fail the build")
	}
	if err := build(&sweepContributor{files: map[string][]byte{"index.json": nil}}); err == nil {
		t.Error("a contributor file that is not root-absolute was accepted")
	}
	c := &sweepContributor{}
	if err := build(c); err != nil {
		t.Fatal(err)
	}
	if len(c.pages) != 1 || strings.Contains(c.pages[0], "data-cui-static") {
		t.Errorf("ExportPage did not get the live HTML: %q", c.pages)
	}
}

func TestSweepStaticDiskValueRefusals(t *testing.T) {
	for _, v := range []string{"", ".", "a\\b", "a\x00b", "a//b"} {
		if _, err := applyParams("/p/:slug", map[string]string{"slug": v}); err == nil {
			t.Errorf("applyParams accepted %q", v)
		}
	}
	if got, err := applyParams("/p/:slug", map[string]string{"slug": "a/b"}); err != nil || pathToFile(got) != filepath.Join("p", "a", "b", "index.html") {
		t.Errorf("a slash in a one-segment key = %q, %v", got, err)
	}
}

func TestSweepStaticSourceWinsOverExtraDir(t *testing.T) {
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "docs", "x.txt"), []byte("static"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := coreapp.NewApp("Extra")
	a.Register("/", &homeScreen{}, nil)
	out := t.TempDir()
	b := &Builder{Host: uihost.New(a, uihost.WithStaticDir(src)), OutDir: out,
		ExtraDirs: map[string]fs.FS{"/docs": fstest.MapFS{"x.txt": {Data: []byte("extra")}}}}
	if _, err := b.Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := readOut(t, out, "docs/x.txt"); got != "static" {
		t.Errorf("docs/x.txt = %q, want the static source's copy", got)
	}
}

type foldFS struct{ m fstest.MapFS }

func (f foldFS) Open(name string) (fs.File, error) {
	if _, ok := f.m[name]; ok || name == "." {
		return f.m.Open(name)
	}
	for k := range f.m {
		if strings.EqualFold(k, name) {
			return f.m.Open(k)
		}
	}
	return nil, fs.ErrNotExist
}

func TestSweepStaticSpelledInNeedsExactName(t *testing.T) {
	fsys := foldFS{fstest.MapFS{"MANIFEST.webmanifest": {Data: []byte("{}")}}}
	if spelledIn(fsys, "manifest.webmanifest") {
		t.Error("spelledIn matched another spelling")
	}
	if !spelledIn(fsys, "MANIFEST.webmanifest") {
		t.Error("spelledIn missed the exact spelling")
	}
}

func TestSweepStaticRailScriptTakesBasePath(t *testing.T) {
	a := coreapp.NewApp("Rail")
	a.Register("/", &homeScreen{}, nil)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /__site/r.js", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`fetch("/__gofastr/x")`))
	})
	out := t.TempDir()
	host := uihost.New(a, uihost.WithExtraScripts("/__site/r.js"))
	if _, err := (&Builder{Host: host, OutDir: out, Handler: mux, BasePath: "/base"}).Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := readOut(t, out, "__site/r.js"); !strings.Contains(got, `"/base/__gofastr/x"`) {
		t.Errorf("the rail script kept its root URLs: %s", got)
	}
}

func TestSweepStaticWidgetChrome(t *testing.T) {
	def := widget.New("ssg-sweep-chrome").Hidden().Slot("body", helloScreen{}).Build()
	widget.Mount(router.New(), &def)
	a := coreapp.NewApp("Chrome")
	a.Register("/", &helloScreen{}, nil)
	a.Register("/about", &helloScreen{}, nil)
	host := uihost.New(a)
	cat := i18n.NewMapCatalog()
	cat.Set("es", exportHello.Key(), i18n.Message{Text: "Hola"})
	tr := i18n.NewTranslator(cat, "en")
	set, err := i18n.NewPathLocales(tr)
	if err != nil {
		t.Fatal(err)
	}
	host.SetPathLocales(set)
	out := t.TempDir()
	ctx := i18n.WithContext(i18n.WithTranslator(context.Background(), tr), i18n.Locale{Tag: "es"})
	if _, err := (&Builder{Host: host, OutDir: out, BasePath: "/site"}).Build(ctx); err != nil {
		t.Fatal(err)
	}
	chrome := readOut(t, out, "core-ui/widget/ssg-sweep-chrome/chrome")
	if !strings.Contains(chrome, "Hello") || !strings.Contains(chrome, `href="/site/about/"`) {
		t.Errorf("the root chrome is not in the default locale under the base path:\n%s", chrome)
	}
}

func TestSweepStaticWorkerHash(t *testing.T) {
	build := func(out, name string) string {
		t.Helper()
		src := t.TempDir()
		if err := os.WriteFile(filepath.Join(src, name), []byte("same"), 0o644); err != nil {
			t.Fatal(err)
		}
		a := coreapp.NewApp("Hash")
		a.Register("/", &homeScreen{}, nil)
		host := uihost.New(a, uihost.WithStaticDir(src), uihost.WithPWA(uihost.PWAConfig{}))
		if _, err := (&Builder{Host: host, OutDir: out}).Build(context.Background()); err != nil {
			t.Fatal(err)
		}
		return readOut(t, out, "service-worker.js")
	}
	out := t.TempDir()
	first := build(out, "a.txt")
	if again := build(out, "a.txt"); again != first {
		t.Error("a rebuild over the last build's output changed the worker")
	}
	if renamed := build(t.TempDir(), "b.txt"); renamed == first {
		t.Error("renaming a file left the worker unchanged")
	}
	if worker := build(t.TempDir(), "café.txt"); !strings.Contains(worker, "caf%C3%A9.txt") {
		t.Error("the worker lists a static file unescaped")
	}
	if !strings.Contains(readOut(t, out, "__gofastr/pwa/offline/index.html"), "data-cui-static") {
		t.Error("the offline page lacks the static-mode stamp")
	}
}

func TestSweepStaticPruneKeepsAssetOnOldPage(t *testing.T) {
	src := t.TempDir()
	out := filepath.Join(t.TempDir(), "site")
	a := coreapp.NewApp("Prune")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/foo", &homeScreen{}, nil)
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, "foo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "foo", "index.html"), []byte("static"), 0o644); err != nil {
		t.Fatal(err)
	}
	b := coreapp.NewApp("Prune")
	b.Register("/", &homeScreen{}, nil)
	if _, err := (&Builder{Host: uihost.New(b, uihost.WithStaticDir(src)), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := readOut(t, out, "foo/index.html"); got != "static" {
		t.Errorf("foo/index.html = %q, want the static file this build copied", got)
	}
}

func TestSweepStaticRefusesNULName(t *testing.T) {
	if refuseSeparatorName("a\x00b") == nil {
		t.Error("a NUL in a file name was accepted")
	}
}

func TestSweepStaticWatch(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := &mtimeMap{}
	m.files = m.scan([]string{dir})
	if err := os.Remove(f); err != nil {
		t.Fatal(err)
	}
	if !m.changed([]string{dir}) {
		t.Error("a deleted file is not a change")
	}
	var reported atomic.Int32
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := (&Builder{}).Watch(ctx, nil, time.Millisecond, func(error) { reported.Add(1) }); err != nil {
		t.Fatal(err)
	}
	if reported.Load() == 0 {
		t.Error("a failed first build was not reported to onError")
	}
}

func TestSweepStaticWorkerHashesUserFileUnderPWADir(t *testing.T) {
	build := func(body string) string {
		t.Helper()
		src := t.TempDir()
		if err := os.MkdirAll(filepath.Join(src, "__gofastr", "pwa"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, "__gofastr", "pwa", "extra.txt"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		a := coreapp.NewApp("Hash")
		a.Register("/", &homeScreen{}, nil)
		out := t.TempDir()
		host := uihost.New(a, uihost.WithStaticDir(src), uihost.WithPWA(uihost.PWAConfig{}))
		if _, err := (&Builder{Host: host, OutDir: out}).Build(context.Background()); err != nil {
			t.Fatal(err)
		}
		return readOut(t, out, "service-worker.js")
	}
	if build("one") == build("two") {
		t.Error("a user file under __gofastr/pwa/ changed without changing the worker")
	}
}

func TestSweepStaticSourceHasMatchesCopy(t *testing.T) {
	seo := func(h *uihost.UIHost) string {
		t.Helper()
		out := t.TempDir()
		if _, err := (&Builder{Host: h, OutDir: out}).Build(context.Background()); err != nil {
			t.Fatal(err)
		}
		got, _ := os.ReadFile(filepath.Join(out, "robots.txt"))
		return string(got)
	}
	opts := []uihost.Option{uihost.WithRobots(uihost.RobotsConfig{})}

	src, outside := t.TempDir(), filepath.Join(t.TempDir(), "robots.txt")
	if err := os.WriteFile(outside, []byte("User-agent: *\nDisallow: /outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(src, "robots.txt")); err != nil {
		t.Skipf("symlink: %v", err)
	}
	if got := seo(uihost.New(sweepSourceApp(), append(opts, uihost.WithStaticDir(src))...)); strings.Contains(got, "/outside") || got == "" {
		t.Errorf("an escaping symlink kept the generated robots.txt out: %q", got)
	}

	h := uihost.New(sweepSourceApp(), opts...)
	h.SetStaticFS(sweepUnstattableFS{fstest.MapFS{"robots.txt": {Mode: fs.ModeNamedPipe}}})
	if got := seo(h); got == "" {
		t.Error("an entry that cannot be stat'ed and is listed as a pipe kept the generated robots.txt out")
	}
}

func sweepSourceApp() *coreapp.App {
	a := coreapp.NewApp("Source")
	a.Register("/", &homeScreen{}, nil)
	return a
}

type sweepUnstattableFS struct{ fstest.MapFS }

func (f sweepUnstattableFS) Open(name string) (fs.File, error) {
	if name == "robots.txt" {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrPermission}
	}
	return f.MapFS.Open(name)
}

func (f sweepUnstattableFS) Stat(name string) (fs.FileInfo, error) {
	if name == "robots.txt" {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrPermission}
	}
	return f.MapFS.Stat(name)
}

func TestExportFollowsTrustedTypesSettings(t *testing.T) {
	if got := (&Builder{TrustedTypesPolicies: []string{"charts"}}).policy(); !strings.HasSuffix(got, "trusted-types gofastr charts") {
		t.Errorf("an extra policy name is not in the export policy: %q", got)
	}
	if got := (&Builder{NoTrustedTypes: true}).policy(); strings.Contains(got, "trusted-types") {
		t.Errorf("NoTrustedTypes kept a Trusted Types directive: %q", got)
	}
	if got := (&Builder{ContentSecurityPolicy: "default-src 'self'", NoTrustedTypes: true}).policy(); got != "default-src 'self'" {
		t.Errorf("a configured policy was rewritten: %q", got)
	}
}

func TestStaticSource404ReplacesBuiltPage(t *testing.T) {
	a := coreapp.NewApp("Own404")
	a.SetDefaultLayout(coreapp.NewLayout("shell", coreapp.LayoutSpec{}, func(ctx context.Context, l *coreapp.LayoutTree) render.HTML {
		return l.Primary()
	}))
	a.Register("/", &homeScreen{}, nil)
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "404.html"), []byte("OWN-404"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a, uihost.WithStaticDir(src)), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if got := readOut(t, out, "404.html"); got != "OWN-404" {
		t.Errorf("404.html is the generated page (%d bytes), want the static source copy", len(got))
	}
}
