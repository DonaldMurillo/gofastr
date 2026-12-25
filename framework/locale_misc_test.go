package framework

import (
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	_ "github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/semcov"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func testTranslator(def string, entries ...[3]string) *i18n.Translator {
	cat := i18n.NewMapCatalog()
	for _, e := range entries {
		cat.Set(e[0], e[1], i18n.Message{Text: e[2]})
	}
	return i18n.NewTranslator(cat, def)
}

func TestApp_TWithoutTranslatorReturnsKey(t *testing.T) {
	wantEq(t, NewApp(WithoutDefaultMiddleware()).T(nil, "x"), "x")
}

func TestApp_WithI18nWiresMiddlewareAndExposesT(t *testing.T) {
	a := NewApp(WithI18n(testTranslator("en", [3]string{"en", "hi", "Hello"}, [3]string{"fr", "hi", "Bonjour"})))
	a.Router().Get("/hello", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(a.T(r.Context(), "hi"))) }))
	for _, tc := range []struct{ accept, want string }{
		{"fr;q=1.0,en;q=0.5", "Bonjour"}, {"en", "Hello"}, {"", "Hello"},
	} {
		var opts []reqOpt
		if tc.accept != "" {
			opts = append(opts, withHeader("Accept-Language", tc.accept))
		}
		checkEq(t, serveReq(t, a.Router(), http.MethodGet, "/hello", nil, opts...).Body.String(), tc.want, tc.accept)
	}
}

// A handler panic answers its 500 in the caller's locale.
func TestApp_PanicAnswersInLocale(t *testing.T) {
	a := NewApp(WithI18n(testTranslator("en", [3]string{"fr", "error.internal", "erreur interne du serveur"})))
	a.Router().Get("/boom", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }))
	rr := serveReq(t, a.Router(), http.MethodGet, "/boom", nil, withHeader("Accept-Language", "fr"))
	wantStatus(t, rr, http.StatusInternalServerError)
	wantEq(t, strings.TrimSpace(rr.Body.String()), "erreur interne du serveur")
}

func TestApp_WithI18nPanicsWithWithoutDefaultMiddleware(t *testing.T) {
	mustPanicContains(t, "WithoutDefaultMiddleware", func() {
		NewApp(WithoutDefaultMiddleware(), WithI18n(testTranslator("en")))
	})
}

// TestApp_I18nBridgeWiresTranslatorIntoCtx proves the DefaultMiddleware bridge.
func TestApp_I18nBridgeWiresTranslatorIntoCtx(t *testing.T) {
	a := NewApp(WithI18n(testTranslator("en", [3]string{"en", "ui.pagination.next", "Next"}, [3]string{"fr", "ui.pagination.next", "Suivant"})))
	a.Router().Get("/lbl", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(i18nui.PaginationNext.Text(r.Context())))
	}))
	wantEq(t, serveReq(t, a.Router(), http.MethodGet, "/lbl", nil, withHeader("Accept-Language", "fr")).Body.String(), "Suivant")
}

// TestApp_LocaleResolverCookieWins: WithLocaleResolver(CookieLocale) overrides Accept-Language.
func TestApp_LocaleResolverCookieWins(t *testing.T) {
	tr := testTranslator("en", [3]string{"en", "greeting", "Hello"}, [3]string{"fr", "greeting", "Bonjour"}, [3]string{"de", "greeting", "Hallo"})
	a := NewApp(WithI18n(tr), WithLocaleResolver(i18n.CookieLocale("locale")))
	a.Router().Get("/g", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(a.T(r.Context(), "greeting"))) }))
	rec := serveReq(t, a.Router(), http.MethodGet, "/g", nil, withHeader("Accept-Language", "de"), func(r *http.Request) { r.AddCookie(&http.Cookie{Name: "locale", Value: "fr"}) })
	wantEq(t, rec.Body.String(), "Bonjour")
}

// TestApp_WithLocaleResolverWithoutI18nPanics fails loudly without a translator.
func TestApp_WithLocaleResolverWithoutI18nPanics(t *testing.T) {
	mustPanic(t, func() { NewApp(WithLocaleResolver(i18n.CookieLocale("locale"))) })
}

var hostPricingWord = i18n.Define("framework_test.prefix.pricing", "Pricing")

type prefixPricing struct{ component.ContextOnly }

func (prefixPricing) RenderCtx(ctx context.Context) render.HTML {
	word := render.Text(hostPricingWord.Text(ctx))
	return "<h1>" + word + `</h1><a href="/about">` + word + "</a>"
}
func (prefixPricing) ScreenCanonical() string { return "https://shop.test/pricing" }

func prefixHostApp(t *testing.T) *App {
	t.Helper()
	core := app.NewApp("prefix")
	core.RegisterScreen(app.NewScreen("/pricing", &prefixPricing{}).WithTitle("Pricing"), nil)
	core.RegisterScreen(app.NewScreen("/about", &prefixPricing{}).WithTitle("About"), nil)
	host := uihost.New(core, uihost.WithSitemap(uihost.SitemapConfig{BaseURL: "https://shop.test"}))
	return NewUIHostApp(host, WithI18n(testTranslator("en", [3]string{"es", hostPricingWord.Key(), "Precios"})), WithLocalePrefixes())
}

func getPrefixed(t *testing.T, a *App, path string) (int, string) {
	t.Helper()
	rec := serveReq(t, a.Router(), "GET", path, nil)
	return rec.Code, rec.Body.String()
}

func TestPrefixedScreenSpeaksItsLocale(t *testing.T) {
	code, body := getPrefixed(t, prefixHostApp(t), "/es/pricing")
	wantEq(t, code, 200)
	for _, want := range []string{` lang="es">`, "Precios", `href="/es/about"`} {
		checkContains(t, body, want)
	}
}

func TestHreflangPerLocale(t *testing.T) {
	_, body := getPrefixed(t, prefixHostApp(t), "/es/pricing")
	for _, want := range []string{
		`rel="alternate" hreflang="en" href="https://shop.test/pricing">`,
		`rel="alternate" hreflang="es" href="https://shop.test/es/pricing">`,
		`rel="alternate" hreflang="x-default" href="https://shop.test/pricing">`,
	} {
		checkContains(t, body, want)
	}
}

func TestCanonicalCarriesPrefix(t *testing.T) {
	_, body := getPrefixed(t, prefixHostApp(t), "/es/pricing")
	checkContains(t, body, `rel="canonical" href="https://shop.test/es/pricing">`)
	_, body = getPrefixed(t, prefixHostApp(t), "/pricing")
	checkContains(t, body, `rel="canonical" href="https://shop.test/pricing">`)
}

func TestSitemapEveryLocale(t *testing.T) {
	_, body := getPrefixed(t, prefixHostApp(t), "/sitemap.xml")
	for _, want := range []string{
		`xmlns:xhtml="http://www.w3.org/1999/xhtml"`,
		`<loc>https://shop.test/pricing</loc>`, `<loc>https://shop.test/es/pricing</loc>`,
		`<xhtml:link rel="alternate" hreflang="es" href="https://shop.test/es/about"/>`,
		`<xhtml:link rel="alternate" hreflang="x-default" href="https://shop.test/about"/>`,
	} {
		checkContains(t, body, want)
	}
}

func TestManifestPublishesLocales(t *testing.T) {
	_, body := getPrefixed(t, prefixHostApp(t), "/__gofastr/manifest.js")
	wantContains(t, body, `window.__gofastr_locales={"default":"en","prefixes":["es"],"base":""};`)
}

// A policy redirect names the plain login path; the page rewriter adds the reader's prefix.
func TestLoginRedirectKeepsPrefix(t *testing.T) {
	core := app.NewApp("prefix")
	core.RegisterScreen(app.NewScreen("/account", &prefixPricing{}).WithPolicy(app.PolicyFunc(
		func(context.Context) app.Decision { return decide.Redirect("/login?next=/account") })), nil)
	a := NewUIHostApp(uihost.New(core), WithI18n(testTranslator("en", [3]string{"es", hostPricingWord.Key(), "Precios"})), WithLocalePrefixes())
	checkEq(t, serveReq(t, a.Router(), "GET", "/es/account", nil).Header().Get("Location"), "/es/login?next=/account")
}

// The export renders the default tree and one /<tag>/ tree per prefixed locale.
func TestExportStaticLocaleTrees(t *testing.T) {
	dir := t.TempDir()
	must(t, prefixHostApp(t).ExportStatic(context.Background(), dir, ""))
	for file, want := range map[string]string{"pricing/index.html": "<h1>Pricing</h1>", "es/pricing/index.html": "<h1>Precios</h1>"} {
		b, err := os.ReadFile(filepath.Join(dir, file))
		must(t, err)
		checkContains(t, string(b), want, file)
	}
}

func TestNotFoundUnderPrefix(t *testing.T) {
	code, body := getPrefixed(t, prefixHostApp(t), "/es/missing")
	wantEq(t, code, 404)
	checkContains(t, body, ` lang="es">`)
}

// TestScreenMethodUnderPrefix: POST /es/pricing answers 405 in Spanish, OPTIONS 204s, unknown POST 404s.
func TestScreenMethodUnderPrefix(t *testing.T) {
	a := prefixHostApp(t)
	rec := serveReq(t, a.Router(), "POST", "/es/pricing", nil)
	wantStatus(t, rec, 405)
	checkEq(t, rec.Header().Get("Allow"), "GET, HEAD")
	checkEq(t, len(rec.Header().Values("Set-Cookie")), 0, "minted a session")
	checkContains(t, rec.Body.String(), ` lang="es">`)
	checkNotContains(t, rec.Body.String(), "Precios")
	opt := serveReq(t, a.Router(), "OPTIONS", "/es/pricing", nil)
	checkStatus(t, opt, 204)
	checkEq(t, opt.Header().Get("Allow"), "GET, HEAD")
	checkStatus(t, serveReq(t, a.Router(), "POST", "/es/missing", nil), 404)
	checkStatus(t, serveReq(t, a.Router(), "GET", "/es/pricing", nil), 200)
}

func loadingHostApp(t *testing.T, opts ...uihost.Option) *App {
	t.Helper()
	core := app.NewApp("prefix-loading")
	core.RegisterScreen(app.NewScreen("/pricing", &prefixPricing{}).WithTitle("Pricing").
		WithLoading(&app.Loading{Show: app.NewContextComponent(func(ctx context.Context) render.HTML { return ui.Spinner(ui.SpinnerConfig{Ctx: ctx}) })}), nil)
	tr := testTranslator("en", [3]string{"es", hostPricingWord.Key(), "Precios"}, [3]string{"es", i18nui.Loading.Key(), "Cargando"})
	return NewUIHostApp(uihost.New(core, opts...), WithI18n(tr), WithLocalePrefixes())
}

var manifestSrc = regexp.MustCompile(`src="(/__gofastr/manifest\.js\?v=[0-9a-f]+)"`)

func manifestURLFor(t *testing.T, a *App, page string) string {
	t.Helper()
	_, body := getPrefixed(t, a, page)
	m := manifestSrc.FindStringSubmatch(body)
	wantFalsef(t, m == nil, "%s links no manifest", page)
	return m[1]
}

// The page links the manifest of its own locale.
func TestLoadingManifestPerLocale(t *testing.T) {
	a := loadingHostApp(t)
	for page, want := range map[string][2]string{"/pricing": {"Loading…", "Cargando"}, "/es/pricing": {"Cargando", "Loading…"}} {
		_, js := getPrefixed(t, a, manifestURLFor(t, a, page))
		checkContains(t, js, `"loading":`, page)
		checkContains(t, js, want[0], page)
		checkNotContains(t, js, want[1], page)
	}
}

// A ?v= naming another locale's body serves that body, cached immutable.
func TestManifestHashPicksLocale(t *testing.T) {
	a := loadingHostApp(t)
	esURL := manifestURLFor(t, a, "/es/pricing")
	checkContains(t, serveReq(t, a.Router(), "GET", esURL, nil).Header().Get("Cache-Control"), "immutable")
	wantNeq(t, manifestURLFor(t, a, "/pricing"), esURL, "plain and /es/ share a manifest URL")
}

// The export writes the inline route graph into each page per locale.
func TestExportLoadingPerLocale(t *testing.T) {
	dir := t.TempDir()
	must(t, loadingHostApp(t).ExportStatic(context.Background(), dir, ""))
	for file, want := range map[string][2]string{"pricing/index.html": {"Loading…", "Cargando"}, "es/pricing/index.html": {"Cargando", "Loading…"}} {
		b, err := os.ReadFile(filepath.Join(dir, file))
		must(t, err)
		_, routes, ok := strings.Cut(string(b), `id="gofastr-routes">`)
		routes, _, _ = strings.Cut(routes, "</script>")
		checkTrue(t, ok, file)
		checkContains(t, routes, want[0], file)
		checkNotContains(t, routes, want[1], file)
	}
}

// The service worker precaches every locale's manifest.
func TestPWAPrecachesEveryManifest(t *testing.T) {
	a := loadingHostApp(t, uihost.WithPWA(uihost.PWAConfig{Name: "Shop"}))
	_, sw := getPrefixed(t, a, "/service-worker.js")
	for _, page := range []string{"/pricing", "/es/pricing"} {
		checkContains(t, sw, manifestURLFor(t, a, page), page)
	}
}

// The default locale's 308 never sends the reader off the site.
func TestDefaultPrefixRedirectStaysLocal(t *testing.T) {
	for target, want := range map[string]string{
		"/en//evil.com": "/", "/en/%2F%2Fevil.com": "/", "/en/%5Cevil.com": "/", "/en///evil.com/x?q=1": "/",
		"/en/docs/a%3Fb?x=1": "/docs/a%3Fb?x=1", "/en/caf%C3%A9?menu=on": "/caf%C3%A9?menu=on",
		"/%65n/page?x=1": "/page?x=1", "/%65n": "/",
	} {
		rec := serveReq(t, prefixApp(t).Router(), "GET", target, nil)
		checkStatus(t, rec, http.StatusPermanentRedirect)
		checkEq(t, rec.Header().Get("Location"), want, target)
	}
}

var prefixHello = i18n.Define("framework_test.prefix.hello", "hello")

func prefixApp(t *testing.T, opts ...AppOption) *App {
	t.Helper()
	tr := testTranslator("en", [3]string{"es", prefixHello.Key(), "hola"}, [3]string{"fr", prefixHello.Key(), "bonjour"})
	app := NewApp(append([]AppOption{WithI18n(tr), WithLocalePrefixes()}, opts...)...)
	app.Router().Get("/page", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, prefixHello.Text(r.Context())+" "+r.URL.Path+" from="+r.Header.Get("X-Gofastr-From")+` <a href="/other">o</a><!--`+strings.Repeat(" ", 2048)+"-->")
	}))
	app.Router().Get("/esmeralda", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "plain route") }))
	return app
}

func TestPrefixedPathSameScreen(t *testing.T) {
	got := serveReq(t, prefixApp(t).Router(), "GET", "/es/page", nil).Body.String()
	wantTruef(t, strings.HasPrefix(got, "hola /page "), "got %q", got)
}

func TestPageLinksGainPrefix(t *testing.T) {
	wantContains(t, serveReq(t, prefixApp(t).Router(), "GET", "/fr/page", nil).Body.String(), `href="/fr/other"`)
}

func TestCompressedPageRewritten(t *testing.T) {
	app := prefixApp(t, func(a *App) { a.Config.Compression = true })
	rec := serveReq(t, app.Router(), "GET", "/es/page", nil, withHeader("Accept-Encoding", "gzip"))
	wantEq(t, rec.Header().Get("Content-Encoding"), "gzip")
	zr, err := gzip.NewReader(rec.Body)
	must(t, err)
	b, _ := io.ReadAll(zr)
	wantContains(t, string(b), `href="/es/other"`)
}

func TestUnprefixedPinsDefault(t *testing.T) {
	rec := serveReq(t, prefixApp(t).Router(), "GET", "/page", nil, withHeader("Accept-Language", "es"), func(r *http.Request) { r.AddCookie(&http.Cookie{Name: "locale", Value: "fr"}) })
	got := rec.Body.String()
	wantTruef(t, strings.HasPrefix(got, "hello /page "), "got %q", got)
	wantContains(t, got, `href="/other"`)
}

func TestDefaultPrefixRedirects308(t *testing.T) {
	for path, want := range map[string]string{"/en/page?q=1&r=2": "/page?q=1&r=2", "/en": "/"} {
		rec := serveReq(t, prefixApp(t).Router(), "GET", path, nil)
		wantStatus(t, rec, http.StatusPermanentRedirect)
		wantEq(t, rec.Header().Get("Location"), want, path)
	}
}

func TestUnknownSegmentIsRoute(t *testing.T) {
	wantEq(t, serveReq(t, prefixApp(t).Router(), "GET", "/esmeralda", nil).Body.String(), "plain route")
	wantStatus(t, serveReq(t, prefixApp(t).Router(), "GET", "/ES/page", nil), http.StatusNotFound)
}

func TestRawPathStrippedToo(t *testing.T) {
	app := prefixApp(t)
	app.Router().Get("/files/{name}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, r.PathValue("name")) }))
	for _, p := range []string{"/es/files/a%2Fb", "/%65s/files/a%2Fb"} {
		checkEq(t, serveReq(t, app.Router(), "GET", p, nil).Body.String(), "a/b", p)
	}
}

func TestSameLocaleFromStripped(t *testing.T) {
	wantContains(t, serveReq(t, prefixApp(t).Router(), "GET", "/es/page", nil, withHeader("X-Gofastr-From", "/es/list?page=2")).Body.String(), "from=/list?page=2 ")
}

func TestCrossLocaleFromDropped(t *testing.T) {
	for _, c := range []struct{ path, from string }{{"/es/page", "/list"}, {"/es/page", "/fr/list"}, {"/page", "/es/list"}} {
		checkContains(t, serveReq(t, prefixApp(t).Router(), "GET", c.path, nil, withHeader("X-Gofastr-From", c.from)).Body.String(), "from= ", c.path)
	}
	checkContains(t, serveReq(t, prefixApp(t).Router(), "GET", "/page", nil, withHeader("X-Gofastr-From", "/list")).Body.String(), "from=/list ")
}

func TestLocalePrefixesNeedI18n(t *testing.T) {
	mustPanic(t, func() { NewApp(WithLocalePrefixes()) })
}

func TestLocalePrefixesRefuseResolver(t *testing.T) {
	mustPanic(t, func() { prefixApp(t, WithLocaleResolver(i18n.CookieLocale("locale"))) })
}

func TestLocaleSegmentRoutePanics(t *testing.T) {
	app := prefixApp(t)
	app.checkLocaleRoutes()
	app.Router().Get("/es/promo", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	mustPanic(t, func() { app.checkLocaleRoutes() })
}

// Start runs the check after every battery and plugin registered its routes.
func TestStartRefusesLocaleRoute(t *testing.T) {
	app := prefixApp(t)
	app.Router().Get("/es/promo", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	ready, refused := make(chan string, 1), make(chan any, 1)
	app.OnReady(func(addr string) { ready <- addr })
	go func() {
		defer func() { refused <- recover() }()
		_ = app.Start("127.0.0.1:0")
	}()
	select {
	case p := <-refused:
		wantFalse(t, p == nil, "Start returned without refusing /es/promo")
	case <-ready:
		_ = app.Shutdown(context.Background())
		t.Fatal("Start served a route under a locale segment")
	case <-time.After(10 * time.Second):
		t.Fatal("Start neither refused nor became ready")
	}
}

func TestServeLocaleReadsPrefix(t *testing.T) {
	var tag string
	h := prefixApp(t).serveLocale(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { tag = i18n.FromContext(r.Context()).Tag }))
	serveReq(t, h, "GET", "/fr/page", nil, withHeader("Accept-Language", "es"))
	wantEq(t, tag, "fr")
}

func facadeEntity(t *testing.T, name string) *entity.Entity {
	t.Helper()
	return Define(name, EntityConfig{Fields: []schema.Field{{Name: "title", Type: schema.String}}}.WithTimestamps(false))
}

func TestFacadeAccessWrappersDelegate(t *testing.T) {
	policy := NewRolePolicy()
	wantFalse(t, policy == nil, "NewRolePolicy returned nil")
	must(t, policy.Grant("editor", Permission("posts:write")))
	ctx := WithRoles(WithPolicy(context.Background(), policy), []string{"editor"})
	checkTrue(t, Can(ctx, Permission("posts:write")), "editor posts:write")
	checkTrue(t, slices.Equal(GetRoles(ctx), []string{"editor"}), "GetRoles")
	checkTrue(t, len(GetPermissions(ctx)) > 0, "GetPermissions")
	checkFalse(t, NewGrantStore(sqltest.OpenMemory(t), policy) == nil, "NewGrantStore")
	resolver := NewCachedResolver(func(context.Context) []string { return []string{"editor"} }, WithResolverTTL(time.Minute))
	wantFalse(t, resolver == nil, "NewCachedResolver")
	var reached bool
	h := AccessMiddleware(policy, resolver.Resolve)(RequirePermission(Permission("posts:write"))(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true })))
	checkStatus(t, serveReq(t, h, http.MethodGet, "/", nil), http.StatusOK)
	checkTrue(t, reached, "middleware chain")
	allowAll := access.Decider(func(context.Context, []string, access.Permission, access.Ref) access.Decision { return DecisionAllow })
	dctx := WithDecider(context.Background(), allowAll)
	checkFalse(t, GetDecider(dctx) == nil, "GetDecider")
	checkTrue(t, CanResource(dctx, Permission("projects:edit"), access.Ref{Type: "project", ID: "42"}), "CanResource")
	var sawDecider bool
	serveReq(t, DeciderMiddleware(allowAll)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { sawDecider = GetDecider(r.Context()) != nil })), http.MethodGet, "/", nil)
	checkTrue(t, sawDecider, "DeciderMiddleware")
}

func TestFacadeEntityWrappersDelegate(t *testing.T) {
	ent := facadeEntity(t, "facade_posts")
	checkEq(t, ent.GetName(), "facade_posts")
	for _, rel := range []Relation{HasOne("profile", "profiles", "user_id"), HasMany("posts", "posts", "author_id"), BelongsTo("author", "users", "author_id"), ManyToMany("tags", "tags", "post_tags", "post_id", "tag_id")} {
		checkFalsef(t, rel.Name == "" || rel.Entity == "", "relation: %+v", rel)
	}
	checkFalse(t, NewStringColumn("title").Eq("x").SQL() == "", "NewStringColumn SQL")
	NewIntColumn("n")
	NewFloatColumn("f")
	NewBoolColumn("b")
	NewTimestampColumn("ts")
	var _ TimestampColumn = NewDateColumn("d")
	NewUUIDColumn("id")
	wantFalse(t, NewValidationRegistry() == nil, "NewValidationRegistry")
	checkTrue(t, len(Required("title")(context.Background(), map[string]any{})) > 0, "Required")
	checkTrue(t, len(Unique("title", func(context.Context, any) bool { return false })(context.Background(), map[string]any{"title": "dup"})) > 0, "Unique")
	checkTrue(t, len(Custom("always", func(context.Context, map[string]any) map[string]string { return map[string]string{"title": "nope"} })(context.Background(), map[string]any{})) > 0, "Custom")
	checkEq(t, len(FormatValidationErrors(map[string]string{"title": "bad"})), 1)
	checkFalse(t, And(Or(NewStringColumn("title").Eq("a"), NewStringColumn("title").Eq("b")), Not(NewStringColumn("title").Eq("c"))).SQL() == "", "And/Or/Not SQL")
}

func TestFacadeCrudWrappersDelegate(t *testing.T) {
	db := sqltest.OpenMemory(t)
	ent := facadeEntity(t, "facade_items")
	mustf(t, MigrateEntity(db, ent), "MigrateEntity")
	ent.SetDB(db)
	ch := NewCrudHandler(ent, db)
	wantFalse(t, ch == nil, "NewCrudHandler")
	r := router.New()
	RegisterCrudRoutes(r, ch, "/api/items")
	wantFalse(t, RegisterCrudRoutesFunc(r, facadeEntity(t, "facade_others"), db, "/api/others") == nil, "RegisterCrudRoutesFunc")
	loaded, err := EagerLoad(context.Background(), db, ent, nil, nil)
	checkFalsef(t, err != nil || loaded == nil, "EagerLoad = %v, %v", loaded, err)
	wantFalse(t, WithReadHooks(WithServerWrites(context.Background())) == nil, "context wrappers")
	wantFalse(t, NewValidationError(map[string][]schema.Violation{"title": {{Reason: schema.ReasonRequired}}}) == nil, "NewValidationError")
	wantNoErrf(t, RegisterEntityMCPTools(mcp.NewServer(), ch, r), "RegisterEntityMCPTools")
}

func TestFacadeMigrateWrappersDelegate(t *testing.T) {
	db := sqltest.OpenMemory(t)
	mustf(t, MigrateEntityDialect(db, facadeEntity(t, "facade_migr"), migrate.DialectSQLite), "MigrateEntityDialect")
	checkEq(t, DetectDialect(db), migrate.DialectSQLite)
	reg := NewRegistry()
	reg.SetDB(db)
	must(t, reg.Register(facadeEntity(t, "facade_migr2")))
	snap := SnapshotFromRegistry(reg, migrate.DialectSQLite)
	checkTrue(t, len(snap.Tables) > 0, "SnapshotFromRegistry")
	up, _, next, err := GenerateMigration(reg, migrate.SchemaSnapshot{}, migrate.DialectSQLite)
	checkFalsef(t, err != nil || up == "" || len(next.Tables) == 0, "GenerateMigration: %v", err)
	plan := migrate.Plan{Registry: reg}
	wantNoErrf(t, AutoMigratePlanContext(context.Background(), db, plan), "AutoMigratePlanContext")
	checkTrue(t, len(SnapshotFromPlan(plan, migrate.DialectSQLite).Tables) > 0, "SnapshotFromPlan")
	_, _, _, err = GeneratePlan(plan, migrate.SchemaSnapshot{}, migrate.DialectSQLite)
	wantNoErrf(t, err, "GeneratePlan")
	rendered, err := RenderMigrationFileChecked(1, "facade", "CREATE TABLE x (id TEXT);", "DROP TABLE x;")
	checkFalsef(t, err != nil || rendered == "", "RenderMigrationFileChecked: %v", err)
	path := filepath.Join(t.TempDir(), "snap.json")
	mustf(t, SaveSnapshot(path, snap), "SaveSnapshot")
	loaded, err := LoadSnapshot(path)
	wantNoErrf(t, err, "LoadSnapshot")
	checkEq(t, len(loaded.Tables), len(snap.Tables))
}

func TestFacadeObservabilityWrappersDelegate(t *testing.T) {
	m := NewMetrics()
	wantFalse(t, m == nil, "NewMetrics")
	h := MetricsMiddleware(m)(Tracing()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })))
	checkStatus(t, serveReq(t, h, http.MethodGet, "/facade", nil), http.StatusNoContent)
	checkStatus(t, serveReq(t, MetricsHandler(m), http.MethodGet, "/metrics", nil), http.StatusOK)
}

func TestFacadeTenantCronEventHookWrappersDelegate(t *testing.T) {
	ent := facadeEntity(t, "facade_tenant")
	checkFalse(t, WithMultiTenant(ent, DefaultTenantConfig()) == nil, "WithMultiTenant")
	var captured string
	tm := TenantMiddleware("")(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { captured = GetTenantID(r.Context()) }))
	serveReq(t, tm, http.MethodGet, "/", nil, withCtx(func(ctx context.Context) context.Context { return handler.SetTenant(ctx, "acme") }))
	checkEq(t, captured, "acme")
	data := map[string]any{}
	InjectTenantID(data, tenant.SetTenantID(context.Background(), "acme"))
	checkAnyEq(t, data["tenant_id"], "acme")
	checkFalse(t, NewScheduler() == nil, "NewScheduler")
	checkFalse(t, NewEventBus() == nil, "NewEventBus")
	checkFalse(t, NewHookRegistry() == nil, "NewHookRegistry")
}

func initSemcovDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	semcov.Reset()
	clearCoverageObservers()
	t.Cleanup(func() { semcov.Reset(); clearCoverageObservers() })
	t.Setenv("GOFASTR_SEMANTIC_COVERAGE_DIR", dir)
	return dir
}

func initBlockedSemcov(t *testing.T) {
	t.Helper()
	blocked := filepath.Join(t.TempDir(), "not-a-directory")
	must(t, os.WriteFile(blocked, []byte("x"), 0o644))
	semcov.Reset()
	t.Cleanup(semcov.Reset)
	t.Setenv("GOFASTR_SEMANTIC_COVERAGE_DIR", blocked)
}

func exercisePolicyHookEvent(t *testing.T) {
	t.Helper()
	policy := access.NewRolePolicy()
	policy.Grant("editor", "orders:read")
	access.Can(access.WithRoles(access.WithPolicy(context.Background(), policy), []string{"editor"}), "orders:read")
	reg := hook.NewHookRegistry()
	reg.SetLabel("orders")
	reg.RegisterHook(hook.BeforeCreate, func(context.Context, any) error { return nil })
	must(t, reg.ExecuteHooks(context.Background(), hook.BeforeCreate, nil))
	must(t, event.NewEventBus().Emit(context.Background(), event.Event{Type: "order.placed"}))
	must(t, semcov.Flush())
}

// Drives the whole semantic coverage loop: exercise routes, flush the manifest, and run the testing analyzer.
func TestSemanticCoverageLoopFromRecordingToRule(t *testing.T) {
	dir := initSemcovDir(t)
	const source = `package main

import (
	"net/http"

	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/framework"
)

func build() *framework.App {
	app := framework.NewApp()
	app.Router().Get("/covered", http.HandlerFunc(nil))
	app.Router().Get("/never-tested", http.HandlerFunc(nil))
	uiapp.NewScreen("/reports/{id}", nil)
	uiapp.NewScreen("/files/{path...}", nil)
	uiapp.NewScreen("/teams/:id", nil)
	uiapp.NewScreen("/untested/{id}", nil)
	return app
}
`
	must(t, os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/app\n\ngo 1.26\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "main.go"), []byte(source), 0o644))
	site := app.NewApp("loop")
	for _, pattern := range []string{"/reports/{id}", "/files/{path...}", "/teams/:id", "/untested/{id}"} {
		site.RegisterScreen(app.NewScreen(pattern, covScreen{}), nil)
	}
	fwApp := NewUIHostApp(uihost.New(site))
	noop := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	fwApp.Router().Get("/covered", noop)
	fwApp.Router().Get("/never-tested", noop)
	fwApp.installSemanticCoverage(func() {})
	for _, path := range []string{"/covered", "/reports/7", "/files/a/b", "/teams/7"} {
		wantStatus(t, serveReq(t, fwApp.Router(), http.MethodGet, path, nil), http.StatusOK)
	}
	mustf(t, semcov.Flush(), "Flush")
	mustf(t, err2(os.Stat(filepath.Join(dir, ".gofastr", "semantic-coverage.json"))), "manifest not written")
	pass, err := contracts.NewPass(dir, contracts.DefaultConfig())
	must(t, err)
	report, err := contracts.Run(pass, contracts.RunOptions{Analyzers: []string{"testing"}})
	must(t, err)
	var untested []string
	for _, d := range report.Diagnostics {
		switch d.RuleID {
		case contracts.RuleRouteNotExercised:
			untested = append(untested, d.Message)
		case contracts.RuleNoCoverageManifest:
			t.Error("analyzer reported no manifest despite flush")
		}
	}
	slices.Sort(untested)
	want := []string{"no recorded test request reached GET /never-tested", "no recorded test request reached GET /untested/{id}"}
	checkTruef(t, slices.Equal(untested, want), "reported untested:\n got %q\nwant %q", untested, want)
}

type covScreen struct{}

func (covScreen) Render() render.HTML         { return render.Text("report") }
func (covScreen) SetParams(map[string]string) {}

func TestBothCoverageEntrypointsRecordEveryKind(t *testing.T) {
	for name, enable := range map[string]func(*testing.T, *App){
		"RecordSemanticCoverage": func(t *testing.T, a *App) { RecordSemanticCoverage(t, a) },
		"GOFASTR_SEMANTIC_COVERAGE": func(t *testing.T, a *App) {
			t.Setenv(semanticCoverageEnv, "1")
			a.enableSemanticCoverageFromEnv()
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := initSemcovDir(t)
			t.Setenv(semanticCoverageOptOut, "")
			fwApp := NewApp(WithConfig(AppConfig{Name: "cov-" + name}))
			for _, ent := range []string{"orders", "invoices"} {
				fwApp.Entity(ent, EntityConfig{Fields: []schema.Field{{Name: "total", Type: schema.String}}})
			}
			fwApp.Router().Get("/orders/{id}", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
			site := app.NewApp("cov")
			site.RegisterScreen(app.NewScreen("/reports/:id", covScreen{}), nil)
			site.RegisterScreen(app.NewScreen("/invoices/:id", covScreen{}), nil)
			fwApp.Mount(uihost.New(site))
			enable(t, fwApp)
			for _, p := range []string{"/reports/7", "/invoices/7", "/orders/42"} {
				serveReq(t, fwApp.Router(), http.MethodGet, p, nil)
			}
			assertRecordsEveryKind(t, dir)
		})
	}
}

func clearCoverageObservers() {
	access.SetObserver(nil)
	hook.SetObserver(nil)
	event.SetObserver(nil)
	uihost.SetObserver(nil)
}

func assertRecordsEveryKind(t *testing.T, dir string) {
	t.Helper()
	exercisePolicyHookEvent(t)
	m, err := semcov.Read(dir)
	must(t, err)
	for kind, ok := range map[string]bool{
		"route": m.CoveredRoute("GET", "/orders/{id}"), "screen": m.CoveredRoute("GET", "/reports/:id"),
		"entity": m.CoveredEntity("orders"), "permission": m.CoveredPermission("orders:read"),
		"role": m.CoveredRole("editor"), "hook": m.CoveredHook("orders", "beforecreate"), "event": m.CoveredEvent("order.placed"),
	} {
		checkTruef(t, ok, "%s not recorded", kind)
	}
	checkFalse(t, !m.CoveredRoute("GET", "/invoices/:id") || m.CoveredEntity("invoices"), "screen named after entity credited entity")
}

// TestHarnessRecordsRoutesItReaches verifies requests record against route patterns.
func TestHarnessRecordsRoutesItReaches(t *testing.T) {
	dir := initSemcovDir(t)
	app := NewApp(WithConfig(AppConfig{Name: "semcov"}))
	app.Router().Get("/widgets/{id}", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	app.Router().Get("/never-called", http.NotFoundHandler())
	TestHarness(t, app).Get("/widgets/42").AssertStatus(t, http.StatusOK)
	must(t, semcov.Flush())
	m, err := semcov.Read(dir)
	mustf(t, err, "read manifest")
	checkTruef(t, m.CoveredRoute("GET", "/widgets/{id}"), "route not recorded: %v", m.Routes)
	checkFalse(t, m.CoveredRoute("GET", "/widgets/42"), "recorded concrete path instead of pattern")
	checkFalse(t, m.CoveredRoute("GET", "/never-called"), "unreached route recorded")
}

func TestRecordingIsOffWhenOptedOut(t *testing.T) {
	dir := initSemcovDir(t)
	t.Setenv(semanticCoverageOptOut, "1")
	app := NewApp(WithConfig(AppConfig{Name: "semcov-off"}))
	app.Router().Get("/x", http.NotFoundHandler())
	TestHarness(t, app).Get("/x")
	wantFalse(t, semcov.Enabled(), "opt-out did not take effect")
	checkErr(t, err2(semcov.Read(dir)), "manifest written despite opt-out")
}

// TestPermissionEvaluationsAreRecorded verifies both granted and denied permissions and roles record.
func TestPermissionEvaluationsAreRecorded(t *testing.T) {
	dir := initSemcovDir(t)
	policy := access.NewRolePolicy()
	policy.Grant("editor", "posts:write")
	app := NewApp(WithConfig(AppConfig{Name: "perm-cov"}))
	app.Use(access.Middleware(policy, func(context.Context) []string { return []string{"editor"} }))
	for path, perm := range map[string]access.Permission{"/granted": "posts:write", "/denied": "posts:delete"} {
		app.Router().Get(path, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			access.Can(r.Context(), perm)
			w.WriteHeader(http.StatusOK)
		}))
	}
	ta := TestHarness(t, app)
	ta.Get("/granted").AssertStatus(t, http.StatusOK)
	ta.Get("/denied").AssertStatus(t, http.StatusOK)
	must(t, semcov.Flush())
	m, err := semcov.Read(dir)
	must(t, err)
	checkTruef(t, m.CoveredPermission("posts:write"), "granted permission not recorded: %v", m.Permissions)
	checkTruef(t, m.CoveredPermission("posts:delete"), "denied permission not recorded: %v", m.Permissions)
	checkFalse(t, m.CoveredPermission("posts:publish"), "unchecked permission recorded")
	checkTruef(t, m.CoveredRole("editor"), "role not recorded: %v", m.Roles)
	checkFalse(t, m.CoveredRole("admin"), "unused role recorded")
}

// TestHookFiringsAreRecorded proves registered hooks credit coverage while empty hook points do not.
func TestHookFiringsAreRecorded(t *testing.T) {
	dir := initSemcovDir(t)
	semcov.Enable(dir)
	hook.SetObserver(func(f hook.Firing) { semcov.RecordHook(f.Entity, f.Type.String()) })
	reg := hook.NewHookRegistry()
	reg.SetLabel("posts")
	reg.RegisterHook(hook.BeforeCreate, func(context.Context, any) error { return nil })
	must(t, reg.ExecuteHooks(context.Background(), hook.BeforeCreate, nil))
	must(t, reg.ExecuteHooks(context.Background(), hook.AfterDelete, nil))
	must(t, semcov.Flush())
	m, err := semcov.Read(dir)
	must(t, err)
	checkTruef(t, m.CoveredHook("posts", "beforecreate"), "hook not recorded: %v", m.Hooks)
	checkFalse(t, m.CoveredHook("posts", "afterdelete"), "unregistered hook recorded")
}

func TestEntityOpForMapsCrudShape(t *testing.T) {
	for _, c := range []struct{ method, pattern, want string }{
		{"GET", "/posts", "list"}, {"GET", "/posts/{id}", "get"}, {"POST", "/posts", "create"},
		{"PUT", "/posts/{id}", "update"}, {"PATCH", "/posts/{id}", "update"}, {"DELETE", "/posts/{id}", "delete"},
	} {
		checkEq(t, entityOpFor(c.method, c.pattern), c.want, c.method+" "+c.pattern)
	}
}

func TestFlushSemanticCoverageIsCallableFromTestMain(t *testing.T) {
	dir := initSemcovDir(t)
	app := NewApp(WithConfig(AppConfig{Name: "flush-api"}))
	app.Router().Get("/x", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	TestHarness(t, app).Get("/x")
	mustf(t, FlushSemanticCoverage(), "FlushSemanticCoverage")
	m, err := semcov.Read(dir)
	must(t, err)
	checkTrue(t, m.CoveredRoute("GET", "/x"), "exported flush did not write route")
}

func TestRecordSemanticCoverageIgnoresANilApp(t *testing.T) {
	semcov.Reset()
	t.Cleanup(semcov.Reset)
	RecordSemanticCoverage(t, nil)
	checkFalse(t, semcov.Enabled(), "nil app switched recording on")
}

func TestEntityForPatternWithoutARegistry(t *testing.T) {
	checkEq(t, (&App{}).entityForPattern("/posts/{id}"), "")
}

func TestEntityForPatternIgnoresParameterSegments(t *testing.T) {
	app := NewApp(WithConfig(AppConfig{Name: "entity-lookup"}))
	for _, pattern := range []string{"/", "", "/{id}", "/{a}/{b}"} {
		checkEq(t, app.entityForPattern(pattern), "", pattern)
	}
}

func TestEntityForPatternResolvesThroughTheTableName(t *testing.T) {
	app := NewApp(WithConfig(AppConfig{Name: "entity-table"}))
	app.Entity("BlogPost", EntityConfig{Table: "blog_posts", Fields: []schema.Field{{Name: "title", Type: schema.String}}})
	checkEq(t, app.entityForPattern("/api/v1/blog_posts/{id}"), "BlogPost")
	checkEq(t, app.entityForPattern("/api/v1/unrelated"), "")
	checkEq(t, app.entityForPattern("/admin/BlogPost"), "BlogPost")
}

func TestEntityOpForUnknownMethod(t *testing.T) {
	checkEq(t, entityOpFor("OPTIONS", "/posts"), "options")
}

func TestFlushFailureIsLoggedNotFatal(t *testing.T) {
	initBlockedSemcov(t)
	app := NewApp(WithConfig(AppConfig{Name: "flush-fail"}))
	app.Router().Get("/x", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	TestHarness(t, app).Get("/x")
	wantErr(t, semcov.Flush(), "expected write failure against non-directory")
}

// TestServingProcessRecordsWhenEnvIsSet verifies GOFASTR_SEMANTIC_COVERAGE=1 records all dimensions.
func TestServingProcessRecordsWhenEnvIsSet(t *testing.T) {
	dir := initSemcovDir(t)
	t.Setenv(semanticCoverageEnv, "1")
	app := NewApp(WithConfig(AppConfig{Name: "serving-cov"}))
	app.Entity("orders", EntityConfig{Fields: []schema.Field{{Name: "total", Type: schema.String}}})
	app.Router().Get("/orders/{id}", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	app.enableSemanticCoverageFromEnv()
	wantStatus(t, serveReq(t, app.Router(), http.MethodGet, "/orders/42", nil), http.StatusOK)
	exercisePolicyHookEvent(t)
	m, err := semcov.Read(dir)
	mustf(t, err, "manifest not written during serving")
	checkTruef(t, m.CoveredRoute("GET", "/orders/{id}"), "routes: %v", m.Routes)
	checkTruef(t, m.CoveredPermission("orders:read") && m.CoveredRole("editor"), "perms/roles: %v %v", m.Permissions, m.Roles)
	checkTruef(t, m.CoveredHook("orders", "beforecreate"), "hooks: %v", m.Hooks)
	checkTruef(t, m.CoveredEvent("order.placed"), "events: %v", m.Events)
	checkTruef(t, m.CoveredEntity("orders"), "entities: %v", m.Entities)
}

func TestServingProcessSurvivesAnUnwritableManifest(t *testing.T) {
	initBlockedSemcov(t)
	t.Setenv(semanticCoverageEnv, "1")
	app := NewApp(WithConfig(AppConfig{Name: "serving-unwritable"}))
	app.Router().Get("/x", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }))
	app.enableSemanticCoverageFromEnv()
	wantStatus(t, serveReq(t, app.Router(), http.MethodGet, "/x", nil), http.StatusTeapot)
}

func TestServingProcessIsSilentWithoutTheEnvVar(t *testing.T) {
	dir := initSemcovDir(t)
	t.Setenv(semanticCoverageEnv, "")
	app := NewApp(WithConfig(AppConfig{Name: "serving-nocov"}))
	app.Router().Get("/x", http.NotFoundHandler())
	app.enableSemanticCoverageFromEnv()
	serveReq(t, app.Router(), http.MethodGet, "/x", nil)
	wantFalse(t, semcov.Enabled(), "production process switched recording on")
	checkErr(t, err2(semcov.Read(dir)), "manifest written without env var")
}

// Server wrappers outside the router receive the negotiated locale on ctx.
func TestServeOutsideRouterHasLocale(t *testing.T) {
	t.Setenv("GOFASTR_SETUP", "")
	t.Setenv("GOFASTR_ROLE", "")
	app := NewApp(WithI18n(testTranslator("en", [3]string{"fr", "x.hello", "bonjour"})))
	app.WrapServer(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/gate" {
				_, _ = io.WriteString(w, i18n.FromContext(r.Context()).Tag)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	addr, stop := startOnRandomPort(t, app)
	defer stop()
	req, _ := http.NewRequest(http.MethodGet, "http://"+addr+"/gate", nil)
	req.Header.Set("Accept-Language", "fr-CA, en;q=0.5")
	resp, err := http.DefaultClient.Do(req)
	must(t, err)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	wantEq(t, string(body), "fr")
}

// A locale resolver that panics in front of the router is recovered by the router's recovery.
func TestServeLocaleResolverPanicRecovers(t *testing.T) {
	t.Setenv("GOFASTR_SETUP", "")
	t.Setenv("GOFASTR_ROLE", "")
	app := NewApp(
		WithI18n(testTranslator("en", [3]string{"fr", "x.hello", "bonjour"})),
		WithLocaleResolver(i18n.LocaleResolver{Resolve: func(*http.Request) (string, bool) { panic("resolver") }}),
	)
	addr, stop := startOnRandomPort(t, app)
	defer stop()
	resp, err := http.Get("http://" + addr + "/no-such-page")
	mustf(t, err, "request failed")
	resp.Body.Close()
	wantEq(t, resp.StatusCode, http.StatusInternalServerError)
}
