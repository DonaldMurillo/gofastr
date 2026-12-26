package static

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/sdkdocs"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

var (
	ssgCompStyle  = testCompStyle("ssg-comp")
	pwaCompStyles = []*registry.Style{testCompStyle("pwa-ssg-comp-1"), testCompStyle("pwa-ssg-comp-2")}
	exportHello   = i18n.Define("static_test.export.hello", "Hello")
)

func testCompStyle(name string) *registry.Style {
	return registry.RegisterStyle(name, func(theme style.Theme) string {
		return style.NewComponentSheet(name, theme).Rule(".x").Set("color", "red").End().MustBuild()
	})
}

func captureSlog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil))) })
	return &buf
}

func attachStaticSourceKind(t *testing.T, a *coreapp.App, b *Builder, kind string, source fstest.MapFS) {
	t.Helper()
	switch kind {
	case "disk":
		dir := t.TempDir()
		if err := os.CopyFS(dir, source); err != nil {
			t.Fatal(err)
		}
		b.Host = uihost.New(a, uihost.WithStaticDir(dir))
	case "embedded":
		b.Host = uihost.New(a)
		b.Host.SetStaticFS(source)
	case "extra":
		b.Host = uihost.New(a)
		b.ExtraDirs = map[string]fs.FS{"/": source}
	}
}

func TestManifestStaysOutOfExportTree(t *testing.T) {
	a := coreapp.NewApp("t")
	a.Register("/", &homeScreen{}, nil)
	parent := t.TempDir()
	out := filepath.Join(parent, "site")
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if err := filepath.WalkDir(out, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.Contains(d.Name(), "gofastr-pages") {
			t.Errorf("export tree holds prune manifest %s", p)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	assertContainsAll(t, "manifest", readOut(t, parent, ".site.gofastr-pages"), "index.html")
}

func TestManifestRefusesRootOutDir(t *testing.T) {
	root := filepath.VolumeName(os.TempDir()) + string(filepath.Separator)
	if _, _, err := (&Builder{OutDir: root}).pageManifest(); err == nil {
		t.Fatalf("pageManifest(%q) succeeded, want error", root)
	}
	dir, name, err := (&Builder{OutDir: filepath.Join(t.TempDir(), "site")}).pageManifest()
	if err != nil || name != ".site.gofastr-pages" || filepath.Base(filepath.Join(dir, "site")) != "site" {
		t.Fatalf("pageManifest = %q, %q, %v", dir, name, err)
	}
}

type stopContributor struct{ started bool }

func (c *stopContributor) ExportStart(context.Context) error {
	c.started = true
	return errors.New("stop")
}
func (c *stopContributor) ExportPage(string, string) error                        { return nil }
func (c *stopContributor) ExportFiles(context.Context) (map[string][]byte, error) { return nil, nil }

func TestRootOutDirFailsBeforeWriting(t *testing.T) {
	a := coreapp.NewApp("t")
	a.Register("/", &homeScreen{}, nil)
	root := filepath.VolumeName(os.TempDir()) + string(filepath.Separator)
	stop := &stopContributor{}
	_, err := (&Builder{Host: uihost.New(a), OutDir: root, Contributors: []Contributor{stop}}).Build(context.Background())
	if err == nil || !strings.Contains(err.Error(), "filesystem root") {
		t.Fatalf("Build(%q) = %v, want filesystem-root refusal", root, err)
	}
	if stop.started {
		t.Error("Build reached contributors before refusing filesystem-root OutDir")
	}
}

func TestRebuildPrunesGatedPage(t *testing.T) {
	gated := false
	a := coreapp.NewApp("t")
	a.Register("/", &homeScreen{}, nil)
	a.RegisterScreen(coreapp.NewScreen("/private", &homeScreen{}).WithPolicy(coreapp.PolicyFunc(func(context.Context) coreapp.Decision {
		if gated {
			return coreapp.Decision{Kind: coreapp.DecisionBlock, Status: 403}
		}
		return coreapp.Decision{Kind: coreapp.DecisionAllow}
	})), nil)
	out := t.TempDir()
	b := &Builder{Host: uihost.New(a), OutDir: out}
	if _, err := b.Build(context.Background()); err != nil {
		t.Fatalf("first Build: %v", err)
	}
	readOut(t, out, "private/index.html")
	writeFiles(t, out, map[string]string{"private/notes.txt": "mine"})

	gated = true
	if _, err := b.Build(context.Background()); err != nil {
		t.Fatalf("second Build: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, "private", "index.html")); err == nil {
		t.Errorf("rebuild kept gated /private")
	}
	readOut(t, out, "index.html")
	readOut(t, out, "private/notes.txt")
}

type shrinkingProducts struct {
	productScreen
	drop *bool
}

func (p *shrinkingProducts) StaticPaths(context.Context) []map[string]string {
	if *p.drop {
		return []map[string]string{{"slug": "alpha"}}
	}
	return []map[string]string{{"slug": "alpha"}, {"slug": "beta"}}
}

func TestRebuildPrunesDroppedPageAndDoc(t *testing.T) {
	drop := false
	a := coreapp.NewApp("t")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/products/:slug", &shrinkingProducts{drop: &drop}, nil)
	out := t.TempDir()
	b := &Builder{Host: uihost.New(a), OutDir: out}
	if _, err := b.Build(context.Background()); err != nil {
		t.Fatalf("first Build: %v", err)
	}
	readOut(t, out, "products/beta/index.html")
	readOut(t, out, "products/beta/llm.md")

	drop = true
	b.ExtraDirs = map[string]fs.FS{"/products/beta": fstest.MapFS{"index.html": {Data: []byte("ARCHIVED")}}}
	if _, err := b.Build(context.Background()); err != nil {
		t.Fatalf("second Build: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, "products", "beta", "llm.md")); err == nil {
		t.Error("rebuild kept dropped page llm.md")
	}
	if got := readOut(t, out, "products/beta/index.html"); got != "ARCHIVED" {
		t.Errorf("ExtraDirs file = %q, want ARCHIVED", got)
	}
}

type styledScreen struct{ style *registry.Style }

func (s *styledScreen) ScreenTitle(context.Context) string       { return "Styled" }
func (s *styledScreen) ScreenDescription(context.Context) string { return "" }
func (s *styledScreen) ScreenType() coreapp.ScreenType           { return coreapp.ScreenPage }
func (s *styledScreen) Render() render.HTML {
	return s.style.WrapHTML(render.HTML(`<div class="x">hi</div>`))
}

func TestSSGEmitsCatalogAndPerComponentCSS(t *testing.T) {
	st := ssgCompStyle
	name := st.Name()
	a := coreapp.NewApp("SSGTest")
	a.Register("/", &styledScreen{style: st}, nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	assertContainsAll(t, "comp css", readOut(t, out, "__gofastr/comp/"+name+".css"), `[data-cui-comp="`+name+`"] .x`)
	idx := readOut(t, out, "index.html")
	assertContainsAll(t, "index.html", idx, `<script type="application/json" id="gofastr-catalog">`, `"`+name+`"`, "/__gofastr/comp/"+name+".css")
	if strings.Contains(idx, "/__gofastr/comp-bundle.css") {
		t.Error("SSG output referenced comp-bundle.css")
	}
	for _, gone := range []string{"__gofastr/catalog.js", "__gofastr/routes.js"} {
		if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(gone))); err == nil {
			t.Errorf("SSG should not emit %s", gone)
		}
	}
}

type linksScreen struct{}

func (linksScreen) ScreenTitle(context.Context) string       { return "Links" }
func (linksScreen) ScreenDescription(context.Context) string { return "" }
func (linksScreen) ScreenType() coreapp.ScreenType           { return coreapp.ScreenPage }
func (linksScreen) Render() render.HTML {
	return render.HTML(`<a href="/">root</a><a href="/about">page</a><a href="/about?tab=2#team">query</a>` +
		`<a href="/about/">slashed</a><a href="/products/alpha">expanded</a><a href="/team">registered slashed</a>` +
		`<a href="/products/gamma">not exported</a><a href="/files/report.pdf">file</a>` +
		`<a href="https://example.com/about">absolute</a><form action="/about" method="get"></form><pre>href=&quot;/about&quot;</pre>`)
}

func checkSlashedLinks(t *testing.T, f, page, base string) {
	t.Helper()
	assertContainsAll(t, f, page,
		`href="`+base+`/"`, `href="`+base+`/about/"`, `href="`+base+`/about/?tab=2#team"`,
		`href="`+base+`/products/alpha/"`, `href="`+base+`/team/"`, `action="`+base+`/about/"`,
		`href="`+base+`/products/gamma"`, `href="`+base+`/files/report.pdf"`,
		`href="https://example.com/about"`, `href=&quot;/about&quot;`)
	clean := strings.ReplaceAll(page, `&quot;/about&quot;`, "")
	for _, bad := range []string{`/about"`, `/about//`, `/products/alpha"`, `/team"`} {
		if strings.Contains(clean, `href="`+base+bad) {
			t.Errorf("%s still links %s", f, base+bad)
		}
	}
}

func TestExportLinksPagesWithSlash(t *testing.T) {
	def := widget.New("ssg-slash-test").Hidden().Slot("body", linksScreen{}).Build()
	widget.Mount(router.New(), &def)
	for _, base := range []string{"", "/gofastr"} {
		t.Run("base="+base, func(t *testing.T) {
			a := coreapp.NewApp("SSGTest")
			a.Register("/", &linksScreen{}, nil)
			a.Register("/about", &homeScreen{}, nil)
			a.Register("/products/:slug", &productScreen{}, nil)
			a.Register("/team/", &homeScreen{}, nil)
			out := t.TempDir()
			if _, err := (&Builder{Host: uihost.New(a), OutDir: out, BasePath: base}).Build(context.Background()); err != nil {
				t.Fatalf("Build: %v", err)
			}
			for _, f := range []string{"index.html", "core-ui/widget/ssg-slash-test/chrome"} {
				checkSlashedLinks(t, f, readOut(t, out, f), base)
			}
		})
	}
}

func TestExportOfflinePageLinksWithSlash(t *testing.T) {
	a := coreapp.NewApp("SSGTest")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/about", &homeScreen{}, nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a, uihost.WithPWA(uihost.PWAConfig{OfflineScreen: linksScreen{}})), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if page := readOut(t, out, "__gofastr/pwa/offline/index.html"); !strings.Contains(page, `href="/about/"`) || strings.Contains(page, `href="/about"`) {
		t.Errorf("offline page link wrong: %s", page)
	}
}

type nfStaticFill string

func (f nfStaticFill) Render() render.HTML { return render.HTML("<span>" + string(f) + "</span>") }

type nfStaticScreen string

func (s nfStaticScreen) Render() render.HTML { return render.HTML("<p>" + string(s) + "</p>") }

func TestStaticBuildSkipsNotFoundOutlet(t *testing.T) {
	buf := captureSlog(t)
	a := coreapp.NewApp("SSGNF")
	toc := coreapp.NewOutlet("toc", coreapp.OutletOptions{Fallback: coreapp.FallbackNotFound})
	aside := coreapp.NewOutlet("aside", coreapp.OutletOptions{Default: nfStaticFill("help")})
	a.SetDefaultLayout(coreapp.NewLayout("shell", coreapp.LayoutSpec{Outlets: []*coreapp.Outlet{toc, aside}}, func(_ context.Context, l *coreapp.LayoutTree) render.HTML {
		return render.Join(l.Place(toc), l.Primary(), l.Place(aside))
	}))
	a.RegisterScreen(coreapp.NewScreen("/present", nfStaticScreen("PRESENT")).Fill(toc, nfStaticFill("TOC")), nil)
	a.RegisterScreen(coreapp.NewScreen("/missing", nfStaticScreen("MISSING")), nil)

	out := t.TempDir()
	res, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background())
	if err != nil || !slices.Equal(res.Pages, []string{"/present"}) {
		t.Fatalf("Build err=%v pages=%v", err, res.Pages)
	}
	assertContainsAll(t, "log", buf.String(), "/missing", "404")
	for _, gone := range []string{"missing/index.html", "missing/llm.md"} {
		if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(gone))); !os.IsNotExist(err) {
			t.Errorf("%s should not exist", gone)
		}
	}
	readOut(t, out, "present/llm.md")
	assertContainsAll(t, "present/index.html", readOut(t, out, "present/index.html"), "PRESENT")
}

type nfSetStatusScreen struct{ component.ContextOnly }

func (nfSetStatusScreen) RenderCtx(ctx context.Context) render.HTML {
	coreapp.SetStatus(ctx, http.StatusNotFound)
	return "<p>GONE</p>"
}

type nfDeclaredGone struct{}

func (nfDeclaredGone) Render() render.HTML   { return "<p>GONE FOR GOOD</p>" }
func (nfDeclaredGone) ScreenStatusCode() int { return http.StatusGone }

func TestStaticBuildSkipsSetStatusPage(t *testing.T) {
	buf := captureSlog(t)
	a := coreapp.NewApp("SSGStatus")
	a.RegisterScreen(coreapp.NewScreen("/present", nfStaticScreen("PRESENT")), nil)
	a.RegisterScreen(coreapp.NewScreen("/gone", &nfSetStatusScreen{}), nil)
	a.RegisterScreen(coreapp.NewScreen("/declared", nfDeclaredGone{}), nil)
	a.RegisterScreen(coreapp.NewScreen("/drawn", nfSetStatusScreen{}), nil)

	out := t.TempDir()
	res, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background())
	if err != nil || !slices.Equal(res.Pages, []string{"/present"}) {
		t.Fatalf("Build err=%v pages=%v", err, res.Pages)
	}
	assertContainsAll(t, "log", buf.String(), "/gone", "404")
	for _, f := range []string{"gone/index.html", "gone/llm.md", "declared/index.html", "declared/llm.md", "drawn/index.html", "drawn/llm.md"} {
		if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(f))); !os.IsNotExist(err) {
			t.Errorf("%s written for 404/410 screen", f)
		}
	}
	readOut(t, out, "present/llm.md")
}

type staticTestRegistry struct{ entities []*entity.Entity }

func (f *staticTestRegistry) All() map[string]*entity.Entity {
	out := make(map[string]*entity.Entity, len(f.entities))
	for _, e := range f.entities {
		out[e.Config.Name] = e
	}
	return out
}
func (f *staticTestRegistry) AllSorted() []*entity.Entity { return f.entities }
func (f *staticTestRegistry) Get(name string) (*entity.Entity, error) {
	for _, e := range f.entities {
		if e.Config.Name == name {
			return e, nil
		}
	}
	return nil, fmt.Errorf("no entity %q", name)
}

func TestBuildExportsSDKDocsAndExtraDirs(t *testing.T) {
	reg := &staticTestRegistry{entities: []*entity.Entity{
		entity.Define("posts", entity.EntityConfig{Exposure: &entity.ExposureConfig{Public: true}, Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}}}),
	}}
	a := coreapp.NewApp("SDK Export")
	a.Register("/", &homeScreen{}, nil)
	if err := sdkdocs.Mount(a, router.New(), sdkdocs.Config{Registry: reg}); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	b := &Builder{Host: uihost.New(a), OutDir: out, ExtraDirs: map[string]fs.FS{
		"/docs/api/sdk": fstest.MapFS{
			"go.zip":        {Data: []byte("zip-bytes")},
			"manifest.json": {Data: []byte(`{"schemaVersion":1,"artifacts":{"go":{"file":"sdk-go.zip","sha256":"aa"}}}`)},
		},
	}}
	if _, err := b.Build(context.Background()); err != nil {
		t.Fatalf("build: %v", err)
	}
	assertContainsAll(t, "docs/api/index.html", readOut(t, out, "docs/api/index.html"), "SDKs")
	assertContainsAll(t, "entity page", readOut(t, out, "docs/api/entities/posts/index.html"), "title")
	if got := readOut(t, out, "docs/api/sdk/go.zip"); got != "zip-bytes" {
		t.Errorf("go.zip = %q", got)
	}
}

func TestBuildExtraDirsNeverClobber(t *testing.T) {
	a := coreapp.NewApp("Clobber")
	a.Register("/", &homeScreen{}, nil)
	staticDir := t.TempDir()
	writeFiles(t, staticDir, map[string]string{"dl/file.txt": "user-owned"})
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a, uihost.WithStaticDir(staticDir)), OutDir: out, ExtraDirs: map[string]fs.FS{"/dl": fstest.MapFS{"file.txt": {Data: []byte("extra-owned")}}}}).Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := readOut(t, out, "dl/file.txt"); got != "user-owned" {
		t.Errorf("dl/file.txt = %q, want user-owned", got)
	}
}

func TestExtraDirsRebuildRefreshes(t *testing.T) {
	a := coreapp.NewApp("Rebuild")
	a.Register("/", &homeScreen{}, nil)
	host, out := uihost.New(a), t.TempDir()
	for _, v := range []string{"v1", "v2"} {
		if _, err := (&Builder{Host: host, OutDir: out, ExtraDirs: map[string]fs.FS{"/dl": fstest.MapFS{"go.zip": {Data: []byte(v)}}}}).Build(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := readOut(t, out, "dl/go.zip"); got != v {
			t.Errorf("build %s left dl/go.zip = %q", v, got)
		}
	}
}

func TestExtraDirsKeepRenderedPage(t *testing.T) {
	a := coreapp.NewApp("PageWins")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/dl", &homeScreen{}, nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out, ExtraDirs: map[string]fs.FS{"/dl": fstest.MapFS{"index.html": {Data: []byte("extra-owned")}}}}).Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	if readOut(t, out, "dl/index.html") == "extra-owned" {
		t.Error("extra dir replaced rendered /dl page")
	}
}

func TestBuildWarnsOnDynamicRouteWithoutStaticPaths(t *testing.T) {
	buf := captureSlog(t)
	a := coreapp.NewApp("SSGWarn")
	a.Register("/items/:id", &productScreenWithoutPaths{}, nil)
	res, err := (&Builder{Host: uihost.New(a), OutDir: t.TempDir()}).Build(context.Background())
	if err != nil || len(res.Pages) != 0 {
		t.Fatalf("Build err=%v pages=%v", err, res.Pages)
	}
	assertContainsAll(t, "log", buf.String(), "/items/:id", "StaticPaths")
}

func TestBuildNoWarnWhenStaticPathsProvided(t *testing.T) {
	buf := captureSlog(t)
	a := coreapp.NewApp("SSGOK")
	a.Register("/products/:slug", &productScreen{}, nil)
	if _, err := (&Builder{Host: uihost.New(a), OutDir: t.TempDir()}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if strings.Contains(buf.String(), "/products/:slug") && strings.Contains(buf.String(), "StaticPaths") {
		t.Errorf("unexpected StaticPaths warning:\n%s", buf.String())
	}
}

type gatedStaticComp struct{ id string }

func (c *gatedStaticComp) SetParams(m map[string]string) { c.id = m["id"] }
func (c *gatedStaticComp) Render() render.HTML           { return render.HTML("<p>secret admin body</p>") }
func (c *gatedStaticComp) StaticPaths(context.Context) []map[string]string {
	return []map[string]string{{"id": "7"}}
}

type altLoginComp struct{}

func (*altLoginComp) Render() render.HTML { return render.HTML("<p>Please log in.</p>") }

type badPathsComp struct{ id string }

func (c *badPathsComp) SetParams(m map[string]string) { c.id = m["id"] }
func (c *badPathsComp) Render() render.HTML           { return render.Raw("x") }
func (c *badPathsComp) StaticPaths(context.Context) []map[string]string {
	return []map[string]string{{"id": "abc"}}
}

func TestBuildGatedScreenExportsWithheldDoc(t *testing.T) {
	a := coreapp.NewApp("t")
	a.Register("/", &productScreen{}, nil)
	scr := coreapp.NewScreen("/admin/{id:int}", &gatedStaticComp{}).WithPolicy(coreapp.PolicyFunc(func(context.Context) coreapp.Decision {
		return coreapp.Decision{Kind: coreapp.DecisionRenderAlt, AltFactory: func() component.Component { return &altLoginComp{} }}
	}))
	scr.Title = "Project NIGHTFALL"
	a.RegisterScreen(scr, nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("build: %v", err)
	}
	body := readOut(t, out, "admin/7/llm.md")
	assertContainsAll(t, "llm.md", body, "withheld")
	if strings.Contains(body, "NIGHTFALL") || strings.Contains(body, "secret admin body") {
		t.Errorf("gated llm.md leaked content:\n%s", body)
	}
	if strings.Contains(readOut(t, out, "admin/7/index.html"), "secret admin body") {
		t.Error("gated page leaked content")
	}
}

func checkGatedScreenSkipped(t *testing.T, decision coreapp.Decision, wantSubs []string) {
	buf := captureSlog(t)
	a := coreapp.NewApp("t")
	a.Register("/", &homeScreen{}, nil)
	a.RegisterScreen(coreapp.NewScreen("/dashboard", &homeScreen{}).WithPolicy(coreapp.PolicyFunc(func(context.Context) coreapp.Decision { return decision })), nil)
	out := t.TempDir()
	res, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background())
	if err != nil {
		t.Fatalf("gated screen aborted export: %v", err)
	}
	readOut(t, out, "index.html")
	if _, err := os.Stat(filepath.Join(out, "dashboard", "index.html")); !os.IsNotExist(err) {
		t.Errorf("gated page written to OutDir")
	}
	if slices.Contains(res.Pages, "/dashboard") {
		t.Errorf("gated page in res.Pages: %v", res.Pages)
	}
	assertContainsAll(t, "log", buf.String(), append([]string{"/dashboard"}, wantSubs...)...)
}

func TestGatedScreenSkippedNotFatal(t *testing.T) {
	for _, tc := range []struct {
		name     string
		decision coreapp.Decision
		wantSubs []string
	}{
		{"redirect", coreapp.Decision{Kind: coreapp.DecisionRedirect, URL: "/login"}, []string{"redirect to", "/login"}},
		{"block", coreapp.Decision{Kind: coreapp.DecisionBlock, Status: 403}, []string{"block status 403"}},
	} {
		t.Run(tc.name, func(t *testing.T) { checkGatedScreenSkipped(t, tc.decision, tc.wantSubs) })
	}
}

func TestBuildFailsOnUnresolvableStaticPath(t *testing.T) {
	a := coreapp.NewApp("t")
	a.Register("/", &productScreen{}, nil)
	a.Register("/admin/{id:int}", &badPathsComp{}, nil)
	if _, err := (&Builder{Host: uihost.New(a), OutDir: t.TempDir()}).Build(context.Background()); err == nil || !strings.Contains(err.Error(), "/admin/abc") {
		t.Errorf("expected loud failure naming /admin/abc, got %v", err)
	}
}

type helloScreen struct{ component.ContextOnly }

func (helloScreen) RenderCtx(ctx context.Context) render.HTML {
	return "<p>" + render.Text(exportHello.Text(ctx)) + `</p><a href="/about">about</a>`
}

func TestExportWritesLocaleTrees(t *testing.T) {
	def := widget.New("ssg-locale-test").Hidden().Slot("body", helloScreen{}).Build()
	widget.Mount(router.New(), &def)
	grouped := widget.New("ssg-locale-grouped").Hidden().Slot("body", helloScreen{}).Build()
	widget.Mount(router.New().Group("/v2"), &grouped)
	a := coreapp.NewApp("SSGLocale")
	a.Register("/", &helloScreen{}, nil)
	a.Register("/about", &helloScreen{}, nil)
	host := uihost.New(a)
	ctx := setupEsLocales(t, host)
	out := t.TempDir()
	res, err := (&Builder{Host: host, OutDir: out, BasePath: "/site"}).Build(ctx)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	assertContainsAll(t, "es/about", readOut(t, out, "es/about/index.html"), `lang="es"`, "Hola", `href="/site/es/about/"`, `"base":"/site"`)
	assertContainsAll(t, "about", readOut(t, out, "about/index.html"), "Hello", `href="/site/about/"`)
	assertContainsAll(t, "es/index", readOut(t, out, "es/index.html"), "Hola")
	assertContainsAll(t, "es grouped widget", readOut(t, out, "es/v2/core-ui/widget/ssg-locale-grouped/chrome"), "Hola")
	assertContainsAll(t, "es widget", readOut(t, out, "es/core-ui/widget/ssg-locale-test/chrome"), "Hola")
	assertContainsAll(t, "en widget", readOut(t, out, "core-ui/widget/ssg-locale-test/chrome"), "Hello")
	if !slices.Contains(res.Pages, "/es/about") {
		t.Errorf("Result.Pages = %v, want /es/about", res.Pages)
	}
}

type fileLinkScreen struct{}

func (fileLinkScreen) Render() render.HTML {
	return `<a href="/files/report.pdf">report</a><a href="/dl/go.zip">sdk</a><a href="/nowhere">gone</a><a href="/about">about</a>`
}

func TestLocaleTreeKeepsFileLinks(t *testing.T) {
	src := t.TempDir()
	writeFiles(t, src, map[string]string{"files/report.pdf": "%PDF"})
	a := coreapp.NewApp("SSGLocaleFiles")
	a.Register("/", fileLinkScreen{}, nil)
	a.Register("/about", fileLinkScreen{}, nil)
	a.Register("/files/:slug", &productScreen{}, nil)
	a.Register("/dl/:slug", &productScreen{}, nil)
	host := uihost.New(a, uihost.WithStaticDir(src))
	ctx := setupEsLocales(t, host)
	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out, ExtraDirs: map[string]fs.FS{"/dl": fstest.MapFS{"go.zip": {Data: []byte("zip")}}}}).Build(ctx); err != nil {
		t.Fatalf("Build: %v", err)
	}
	assertContainsAll(t, "es/about", readOut(t, out, "es/about/index.html"), `href="/files/report.pdf"`, `href="/dl/go.zip"`, `href="/nowhere"`, `href="/es/about/"`)
	readOut(t, out, "files/report.pdf")
	readOut(t, out, "dl/go.zip")
}

func TestExportLoadingSpeaksLocale(t *testing.T) {
	a := coreapp.NewApp("SSGLoading")
	a.RegisterScreen(coreapp.NewScreen("/", &helloScreen{}).WithLoading(&coreapp.Loading{Show: coreapp.NewContextComponent(func(ctx context.Context) render.HTML {
		return "<i>" + render.Text(exportHello.Text(ctx)) + "</i>"
	})}), nil)
	host := uihost.New(a)
	ctx := setupEsLocales(t, host)
	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out}).Build(ctx); err != nil {
		t.Fatalf("Build: %v", err)
	}
	for file, want := range map[string]string{"index.html": `\u003ci\u003eHello`, "es/index.html": `\u003ci\u003eHola`} {
		_, routes, _ := strings.Cut(readOut(t, out, file), `id="gofastr-routes">`)
		routes, _, _ = strings.Cut(routes, "</script>")
		assertContainsAll(t, file, routes, want)
	}
}

type cafeLinkScreen struct{}

func (cafeLinkScreen) Render() render.HTML { return `<a href="/caf%C3%A9">cafe</a>` }

func TestLocaleTreeTargetsFollowLinkRule(t *testing.T) {
	src := t.TempDir()
	writeFiles(t, src, map[string]string{"files/report.pdf": "%PDF"})
	a := coreapp.NewApp("SSGLocaleTargets")
	a.Register("/", cafeLinkScreen{}, nil)
	a.Register("/about", cafeLinkScreen{}, nil)
	a.Register("/café", cafeLinkScreen{}, nil)
	a.Redirect("/download", "/files/report.pdf")
	a.Redirect("/hola", "/es/about")
	a.Redirect("/team", "/about")
	host := uihost.New(a, uihost.WithStaticDir(src))
	ctx := setupEsLocales(t, host)
	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out}).Build(ctx); err != nil {
		t.Fatalf("Build: %v", err)
	}
	for from, want := range map[string]string{"es/download/index.html": `url=/files/report.pdf"`, "es/hola/index.html": `url=/es/about/"`, "es/team/index.html": `url=/es/about/"`} {
		assertContainsAll(t, from, readOut(t, out, from), want)
	}
	assertContainsAll(t, "_redirects", readOut(t, out, "_redirects"), "/es/download /files/report.pdf 308\n", "/es/hola /es/about/ 308\n")
	assertContainsAll(t, "es/about", readOut(t, out, "es/about/index.html"), `href="/es/caf%C3%A9`)
}

func checkRedirectStaticFileCollision(t *testing.T, from, file, kind string) {
	const body = "static asset"
	source := fstest.MapFS{file: {Data: []byte(body)}}
	a := coreapp.NewApp("t")
	a.Register("/", &homeScreen{}, nil)
	a.Redirect(from, "/")
	b := &Builder{OutDir: t.TempDir()}
	attachStaticSourceKind(t, a, b, kind, source)
	if kind != "extra" {
		rec := httptest.NewRecorder()
		b.Host.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, from, nil))
		if rec.Code != http.StatusOK || rec.Body.String() != body {
			t.Fatalf("live GET %s = %d %q", from, rec.Code, rec.Body.String())
		}
	}
	want := fmt.Sprintf("redirect source %q conflicts with static file %q", from, "/"+file)
	if _, err := b.Build(context.Background()); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Build error = %v, want %q", err, want)
	}
}

func TestExportRefusesRedirectStaticFileCollision(t *testing.T) {
	for _, tc := range []struct{ name, from, file string }{{"plain", "/robots.txt", "robots.txt"}, {"escaped", "/caf%C3%A9.txt", "café.txt"}} {
		for _, kind := range []string{"disk", "embedded", "extra"} {
			t.Run(tc.name+"/"+kind, func(t *testing.T) { checkRedirectStaticFileCollision(t, tc.from, tc.file, kind) })
		}
	}
}

func configureCollisionSource(t *testing.T, a *coreapp.App, b *Builder, file, src string) string {
	t.Helper()
	source := fstest.MapFS{strings.TrimPrefix(file, "/"): {Data: []byte("asset")}}
	if src == "disk" || src == "embedded" || src == "extra" {
		attachStaticSourceKind(t, a, b, src, source)
		return "static"
	}
	switch src {
	case "404":
		a.SetDefaultLayout(coreapp.NewLayout("shell", coreapp.LayoutSpec{}, func(_ context.Context, l *coreapp.LayoutTree) render.HTML { return l.Primary() }))
	case "contributor":
		b.Contributors = []Contributor{fileContributor{file}}
	case "pwa":
		b.Host = uihost.New(a, uihost.WithPWA(uihost.PWAConfig{}))
	case "redirect":
		a.Redirect("/old", "/")
	case "seo":
		b.Host = uihost.New(a, uihost.WithRobots(uihost.RobotsConfig{}))
	}
	return "generated"
}

func TestExportRefusesRedirectDirectoryFileCollision(t *testing.T) {
	for _, tc := range []struct{ name, from, file, source string }{
		{"parent disk", "/a/b", "/a", "disk"}, {"parent embedded", "/a/b", "/a", "embedded"},
		{"ancestor extra", "/a/b/c", "/a", "extra"}, {"case twin", "/Robots.txt", "/robots.txt", "embedded"},
		{"normalization twin", "/cafe\u0301.txt", "/café.txt", "embedded"}, {"page", "/index.html", "/index.html", ""},
		{"contributor", "/data.json", "/data.json", "contributor"}, {"headers", "/_headers", "/_headers", ""},
		{"redirect rules", "/_redirects", "/_redirects", ""}, {"redirect stub", "/old/index.html", "/old/index.html", "redirect"},
		{"not found page", "/404.html", "/404.html", "404"}, {"page markdown", "/llm.md", "/llm.md", ""},
		{"markdown index", "/llm-pages.md", "/llm-pages.md", ""}, {"runtime asset", "/__gofastr/runtime.js", "/__gofastr/runtime.js", ""},
		{"SEO asset", "/robots.txt", "/robots.txt", "seo"}, {"PWA asset", "/service-worker.js", "/service-worker.js", "pwa"},
		{"PWA register script", "/__gofastr/pwa/register.js", "/__gofastr/pwa/register.js", "pwa"},
		{"PWA offline page", "/__gofastr/pwa/offline", "/__gofastr/pwa/offline/index.html", "pwa"},
		{"PWA offline page trailing slash", "/__gofastr/pwa/offline/", "/__gofastr/pwa/offline/index.html", "pwa"},
		{"PWA offline page file", "/__gofastr/pwa/offline/index.html", "/__gofastr/pwa/offline/index.html", "pwa"},
		{"PWA offline page case twin", "/__gofastr/PWA/Offline", "/__gofastr/pwa/offline/index.html", "pwa"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := coreapp.NewApp("t")
			a.Register("/", &homeScreen{}, nil)
			a.Redirect(tc.from, "/")
			b := &Builder{Host: uihost.New(a), OutDir: t.TempDir()}
			kind := configureCollisionSource(t, a, b, tc.file, tc.source)
			want := fmt.Sprintf("redirect source %q conflicts with %s file %q", tc.from, kind, tc.file)
			if _, err := b.Build(context.Background()); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("Build error = %v, want %s", err, want)
			}
		})
	}
}

func checkRejectedRedirectReexport(t *testing.T, name, from, file, kind string) {
	ctx := context.Background()
	b := &Builder{OutDir: t.TempDir()}
	var opts []uihost.Option
	switch name {
	case "disk", "directory spelling":
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{strings.TrimPrefix(file, "/"): "static asset"})
		opts = append(opts, uihost.WithStaticDir(dir))
	case "PWA":
		opts = append(opts, uihost.WithPWA(uihost.PWAConfig{}))
	}
	export := func(src string) error {
		a := coreapp.NewApp("t")
		a.Register("/", &homeScreen{}, nil)
		a.Redirect(src, "/")
		b.Host = uihost.New(a, opts...)
		_, err := b.Build(ctx)
		return err
	}
	want := fmt.Sprintf("redirect source %q conflicts with %s file %q", from, kind, file)
	if name == "directory spelling" {
		want = "differ only in case"
	}
	if err := export(from); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("first export: %v, want %s", err, want)
	}
	oldStub := filepath.Join(b.OutDir, strings.TrimPrefix(from, "/"), "index.html")
	for _, p := range []string{oldStub, filepath.Join(b.OutDir, "_redirects")} {
		if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("after rejection %s exists: %v", p, err)
		}
	}
	if err := export("/moved"); err != nil {
		t.Fatalf("second export: %v", err)
	}
	readOut(t, b.OutDir, "moved/index.html")
	if _, err := os.Stat(oldStub); !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
		t.Fatalf("after re-export old stub stat = %v", err)
	}
}

func TestRejectedRedirectDoesNotSurviveReexport(t *testing.T) {
	for _, tc := range []struct{ name, from, file, kind string }{
		{"disk", "/Robots.txt", "/robots.txt", "static"},
		{"markdown", "/llm-pages.md", "/llm-pages.md", "generated"},
		{"PWA", "/service-worker.js", "/service-worker.js", "generated"},
		{"directory spelling", "/About/old", "/about/file.txt", "static"},
	} {
		t.Run(tc.name, func(t *testing.T) { checkRejectedRedirectReexport(t, tc.name, tc.from, tc.file, tc.kind) })
	}
}

func TestStaticSourceKeepsBuiltAssets(t *testing.T) {
	const index, stale = "search/index.json", "stale copy"
	for _, kind := range []string{"disk", "embedded", "extra"} {
		t.Run(kind, func(t *testing.T) {
			source := fstest.MapFS{index: {Data: []byte(stale)}, "llm-pages.md": {Data: []byte(stale)}, "__gofastr/runtime.js": {Data: []byte(stale)}}
			a := coreapp.NewApp("t")
			a.Register("/", &homeScreen{}, nil)
			b := &Builder{OutDir: t.TempDir(), Contributors: []Contributor{fileContributor{"/" + index}}}
			attachStaticSourceKind(t, a, b, kind, source)
			if _, err := b.Build(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := readOut(t, b.OutDir, index); got != "ASSET" {
				t.Errorf("contributor asset = %q, want ASSET", got)
			}
			for _, rel := range []string{"llm-pages.md", "__gofastr/runtime.js"} {
				if readOut(t, b.OutDir, rel) == stale {
					t.Errorf("%s overwritten by static source", rel)
				}
			}
		})
	}
}

type slashProducts struct{ productScreen }

func (*slashProducts) StaticPaths(context.Context) []map[string]string {
	return []map[string]string{{"slug": "a/b"}}
}

func assertBuildErrContains(t *testing.T, a *coreapp.App, want string) {
	t.Helper()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: t.TempDir()}).Build(context.Background()); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Build error = %v, want %q", err, want)
	}
}

func TestExportRefusesSharedPageFile(t *testing.T) {
	a := coreapp.NewApp("t")
	a.Register("/products/:slug", &slashProducts{}, nil)
	a.Register("/products/a/b", &homeScreen{}, nil)
	assertBuildErrContains(t, a, "products/a/b/index.html")
}

type caseProducts struct{ productScreen }

func (*caseProducts) StaticPaths(context.Context) []map[string]string {
	return []map[string]string{{"slug": "A"}, {"slug": "a"}}
}

func TestExportRefusesCaseFoldedFile(t *testing.T) {
	a := coreapp.NewApp("t")
	a.Register("/products/:slug", &caseProducts{}, nil)
	assertBuildErrContains(t, a, "both export to")
}

func TestExportRefusesCaseFoldedRedirect(t *testing.T) {
	for name, setup := range map[string]func(*coreapp.App){
		"page and redirect": func(a *coreapp.App) { a.Register("/About", &homeScreen{}, nil); a.Redirect("/about", "/About") },
		"two redirects": func(a *coreapp.App) {
			a.Register("/next", &homeScreen{}, nil)
			a.Redirect("/old", "/next")
			a.Redirect("/OLD", "/next")
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := coreapp.NewApp("t")
			setup(a)
			assertBuildErrContains(t, a, "both export to")
		})
	}
}
