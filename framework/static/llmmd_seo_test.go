package static

import (
	"bytes"
	"context"
	stdimage "image"
	"image/color"
	"image/png"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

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
