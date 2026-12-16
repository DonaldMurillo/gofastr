package static

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

// A static export is public: anyone can fetch every file in it. A
// widget whose live /chrome endpoint 403s an anonymous caller
// (RequireSession, RequireAuthenticated) must not have its chrome
// written into the tree; the export dumped every widget's chrome.
func TestBuildSkipsGatedWidgetChrome(t *testing.T) {
	widget.IsolateForTest(t)
	a := coreapp.NewApp("SSGGated")
	a.Register("/", &homeScreen{}, nil)
	host := uihost.New(a)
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
	if _, err := (&Builder{Host: host, OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	exists := func(rel string) bool {
		_, err := os.Stat(filepath.Join(out, rel))
		return err == nil
	}
	if !exists("core-ui/widget/ssg-gate-open/chrome") {
		t.Error("an ungated widget's chrome is missing from the export")
	}
	for _, name := range []string{"ssg-gate-session", "ssg-gate-auth"} {
		if exists("core-ui/widget/" + name + "/chrome") {
			t.Errorf("%s: a gated widget's chrome shipped in the public export", name)
		}
		if !exists("core-ui/widget/" + name + "/style.css") {
			t.Errorf("%s: style.css is missing; the live sheet is ungated", name)
		}
	}
}

// A widget its ListedFor hook hides from an anonymous caller (battery/admin's
// drawer, palette and shortcut sheet, whose body slot renders the back-office
// nav) is left out of widgets.json; its chrome must stay out of the public
// export too, where only the session gate was checked.
func TestBuildSkipsUnlistedWidgetChrome(t *testing.T) {
	widget.IsolateForTest(t)
	a := coreapp.NewApp("SSGUnlisted")
	a.Register("/", &homeScreen{}, nil)
	host := uihost.New(a)
	live := router.New()
	def := widget.New("ssg-unlisted").Hidden().Slot("body", homeScreen{}).Build()
	def.ListedFor = func(*http.Request) bool { return false }
	widget.Mount(live, &def)
	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, "core-ui/widget/ssg-unlisted/chrome")); err == nil {
		t.Error("an unlisted widget's chrome shipped in the public export")
	}
	if _, err := os.Stat(filepath.Join(out, "core-ui/widget/ssg-unlisted/style.css")); err != nil {
		t.Errorf("style.css is missing; the live sheet is ungated: %v", err)
	}
}

// The two tests above mount widgets into the process-global registry; each
// isolates it, so a later export in this binary sees none of them.
func TestGatedWidgetTestsLeaveNoWidgets(t *testing.T) {
	t.Run("gated", TestBuildSkipsGatedWidgetChrome)
	t.Run("unlisted", TestBuildSkipsUnlistedWidgetChrome)
	for _, name := range []string{"ssg-gate-open", "ssg-gate-session", "ssg-gate-auth", "ssg-unlisted"} {
		if _, ok := widget.Lookup(name); ok {
			t.Errorf("%s is still registered after its test", name)
		}
	}
}

// Property: a page-scope-restricted widget whose route matchers accept no
// exported page is omitted from widgets.json, writes no chrome or style file
// into the public export, and is absent from Result.Assets and PWA precache.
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

	host := uihost.New(a, uihost.WithPWA(uihost.PWAConfig{}))
	out := t.TempDir()
	res, err := (&Builder{Host: host, OutDir: out, ExcludeRoutes: []string{"/internal"}}).Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	cat := readOut(t, out, "__gofastr/widgets.json")
	if !strings.Contains(cat, `"pub-docs-widget"`) {
		t.Errorf("widgets.json dropped widget scoped to exported /docs:\n%s", cat)
	}
	if _, err := os.Stat(filepath.Join(out, "core-ui", "widget", "pub-docs-widget", "chrome")); err != nil {
		t.Errorf("missing chrome for widget on exported /docs: %v", err)
	}
	assertWidgetNotExported(t, out, cat, res.Assets, "gated-admin-widget", "excluded-ops-widget", "ghost-page-widget")
}

func assertWidgetNotExported(t *testing.T, out, cat string, resAssets []string, names ...string) {
	t.Helper()
	sw := readOut(t, out, "service-worker.js")
	assets := strings.Join(resAssets, "\n")
	for _, name := range names {
		if strings.Contains(cat, `"`+name+`"`) {
			t.Errorf("SECURITY: [static] widgets.json names unexported scoped widget %s", name)
		}
		for _, leaf := range []string{"chrome", "style.css"} {
			rel := filepath.Join("core-ui", "widget", name, leaf)
			if _, err := os.Stat(filepath.Join(out, rel)); !os.IsNotExist(err) {
				t.Errorf("SECURITY: [static] unexported scoped widget wrote %s into public export", rel)
			}
		}
		if strings.Contains(assets, name) || strings.Contains(sw, name) {
			t.Errorf("SECURITY: [static] assets or service worker names unexported scoped widget %s", name)
		}
	}
}

// Property: rebuilding into the same OutDir prunes stale widget chrome (and
// locale chrome copies) once the widget becomes gated or its page scope is no
// longer exported, keeping global gated style.css per widget-files-at-their-urls.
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
	for _, rel := range []string{
		"core-ui/widget/ops-panel/chrome",
		"es/core-ui/widget/ops-panel/chrome",
		"core-ui/widget/team-panel/chrome",
	} {
		if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("setup: first build missing %s: %v", rel, err)
		}
	}

	gated = true
	opsDef.RequireAuthenticated = true
	widget.Mount(router.New(), &opsDef)
	if _, err := b.Build(context.Background()); err != nil {
		t.Fatalf("second Build: %v", err)
	}
	for _, rel := range []string{
		"core-ui/widget/ops-panel/chrome",
		"es/core-ui/widget/ops-panel/chrome",
		"core-ui/widget/team-panel/chrome",
		"core-ui/widget/team-panel/style.css",
	} {
		if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Errorf("SECURITY: [static] rebuild kept stale gated widget file %s", rel)
		}
	}
	if _, err := os.Stat(filepath.Join(out, "core-ui", "widget", "ops-panel", "style.css")); err != nil {
		t.Errorf("global gated widget lost style.css: %v", err)
	}
}
