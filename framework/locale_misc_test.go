package framework

import (
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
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
	fembed "github.com/DonaldMurillo/gofastr/framework/embed"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/routegroup"
	"github.com/DonaldMurillo/gofastr/framework/semcov"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/scrubtest"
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
	semcov.SetScreenObserver(nil)
}

func assertRecordsEveryKind(t *testing.T, dir string) {
	t.Helper()
	exercisePolicyHookEvent(t)
	must(t, semcov.Flush())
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
	app.Router().Get("/orders/{id}", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		exercisePolicyHookEvent(t)
		w.WriteHeader(http.StatusOK)
	}))
	wantStatus(t, serveReq(t, app.Router(), http.MethodGet, "/orders/42", nil), http.StatusOK)
	m, err := semcov.Read(dir)
	mustf(t, err, "manifest not written during serving")
	checkTruef(t, m.CoveredRoute("GET", "/orders/{id}"), "routes: %v", m.Routes)
	checkTruef(t, m.CoveredPermission("orders:read") && m.CoveredRole("editor"), "perms/roles: %v %v", m.Permissions, m.Roles)
	checkTruef(t, m.CoveredHook("orders", "beforecreate"), "hooks: %v", m.Hooks)
	checkTruef(t, m.CoveredEvent("order.placed"), "events: %v", m.Events)
	checkTruef(t, m.CoveredEntity("orders"), "entities: %v", m.Entities)
}

func TestPreviewListenAddressIsDevOnly(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ISOLATION", "off")
	t.Setenv("GOFASTR_VERIFY_PREVIEW", "1")
	for env, want := range map[string]string{"development": "127.0.0.1:0", "production": ":8080"} {
		t.Setenv("GOFASTR_ENV", env)
		addr := ":8080"
		must(t, NewApp().resolveListenAddr(&addr))
		if addr != want {
			t.Errorf("%s listen address = %q, want %q", env, addr, want)
		}
	}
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

// WithMCPApp bundles an MCP App, a ui:// resource plus the tool that opens
// it, onto the app's /mcp server, registered during InitPlugins.
func TestWithMCPApp_RegistersResourceAndTool(t *testing.T) {
	app := mcpInitApp(t, WithMCPApp(mcp.AppConfig{
		Name: "studio", Description: "open the studio widget", InputSchema: map[string]any{"type": "object"},
		Handler: noopTool, ResourceURI: "ui://demo/studio.html", HTML: "<h1>studio</h1>",
	}))
	found := mcpFindTool(app, "studio")
	wantFalse(t, found == nil, "studio tool not registered")
	ui, _ := found.Meta["ui"].(map[string]any)
	checkFalsef(t, ui == nil || ui["resourceUri"] != "ui://demo/studio.html", "tool _meta ui.resourceUri wrong: %v", found.Meta)
	checkAnyEq(t, mustVal(app.MCP.CallTool(context.Background(), "studio", nil))(t), "ok")
}

func TestWithMCPApp_DuplicateNameFailsBuild(t *testing.T) {
	cfg := mcp.AppConfig{Name: "dup", Handler: answerWith(nil, nil), ResourceURI: "ui://demo/a.html", HTML: "<p>a</p>"}
	cfg2 := cfg
	cfg2.ResourceURI = "ui://demo/b.html"
	wantErr(t, NewApp(WithMCPApp(cfg), WithMCPApp(cfg2)).InitPlugins(), "duplicate MCP app tool name should fail the build")
}

func TestExplicitControlGateInDev(t *testing.T) {
	setDevEnv(t)
	app := NewApp(WithMCPControlGate(MCPRequireRole("ops")))
	app.RegisterModule(&modStub{name: "reports", manifest: ModuleManifest{}, init: noopInit})
	mustInit(t, app)
	for label, ctx := range map[string]context.Context{"anon": context.Background(), "member": roleCtx("member")} {
		checkFalsef(t, toolListedFor(app, ctx, "app_module_disable"), "SECURITY: [authz] %s listed app_module_disable", label)
		checkErrf(t, callModTool(app, ctx, "app_module_disable", "reports"), "SECURITY: [authz] %s called app_module_disable", label)
	}
	wantTrue(t, app.Modules().Enabled("reports"), "SECURITY: [authz] unauthorized call disabled reports")
	mustf(t, callModTool(app, roleCtx("ops"), "app_module_disable", "reports"), "ops caller refused")
}

func TestLiveEnvironmentNeverImpliesMCP(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_DEV_MCP", "1")
	t.Setenv("GOFASTR_DEV_MCP_EXPOSE", "1")
	for _, env := range []string{"production", "prod", "live", "staging"} {
		t.Setenv("GOFASTR_ENV", env)
		app := mcpInitApp(t)
		checkFalsef(t, app.mcpAutoMount || app.mcpControl || app.mcpIntrospection || app.routerHasMCPRoute(), "%s enabled development MCP", env)
	}
}

// WithMCPControl is the mutating half of the MCP surface: a locally
// connected agent can toggle modules on the RUNNING app. Registered
// separately from WithMCPIntrospection so read-only introspection can
// ship to surfaces where mutation must stay off.
//
// The explicit opt-in gates its tools on an admin
// (TestControlToolsGatedInProduction), so these calls carry one on
// the context, as a real /mcp request would, via the session
// middleware on that route.
func TestMCPControlTogglesModules(t *testing.T) {
	app := controlApp(t)
	out := callToolMap(t, app, mcpCallerCtx(), "app_module_disable", map[string]any{"name": "reports"})
	wantFalse(t, app.Modules().Enabled("reports"), "module still enabled after app_module_disable")
	wantFalsef(t, out["enabled"] != false || out["name"] != "reports", "unexpected disable payload: %#v", out)
	mustf(t, callModTool(app, mcpCallerCtx(), "app_module_enable", "reports"), "app_module_enable")
	wantTrue(t, app.Modules().Enabled("reports"), "module still disabled after app_module_enable")
}

func TestMCPControlUnknownModuleErrors(t *testing.T) {
	app := mcpInitApp(t, WithMCPControl())
	wantErrContains(t, callModTool(app, mcpCallerCtx(), "app_module_enable", "ghost"), "not registered")
	wantErr(t, err2(app.MCP.CallTool(mcpCallerCtx(), "app_module_disable", map[string]any{})), "missing name must error")
}

// The dev loop implies the whole MCP agent surface without any option:
// `gofastr dev` (GOFASTR_DEV) is livereload for agents. Introspection
// AND control tools register on a plain NewApp().
func TestDevLoopImpliesMCPSurface(t *testing.T) {
	setDevLoopEnv(t)
	app := mcpInitApp(t)
	for _, want := range []string{"app_routes", "app_module_enable", "app_module_disable"} {
		checkTruef(t, app.MCP.HasTool(want), "dev loop did not imply tool %q", want)
	}
}

func TestDevMCPOptOutEnv(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_DEV_MCP", "0")
	wantEq(t, len(mcpInitApp(t).MCP.ListTools()), 0)
}

func TestDevMCPOffInProductionEnv(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ENV", "production")
	wantEq(t, len(mcpInitApp(t).MCP.ListTools()), 0)
}

// Older scaffolds hand-mount POST /mcp. The dev-implied auto-mount must
// yield to it, running an existing app under `gofastr dev` can never
// become a route-conflict panic.
func TestDevImpliedMountYieldsToManualMCPRoute(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	app := NewApp()
	app.Router().Handle("POST", "/mcp", app.MCP)
	ready, done := make(chan string, 1), make(chan error, 1)
	app.OnReady(func(addr string) { ready <- addr })
	go func() { done <- app.Start("127.0.0.1:0") }()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("Start failed (dev auto-mount conflicted with manual /mcp?): %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("server never became ready")
	}
	http.DefaultClient.CloseIdleConnections()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	mustf(t, app.Shutdown(shutdownCtx), "shutdown")
}

// In the dev loop, entity DATA tools are implied too: every
// CRUD-enabled entity serves its MCP tools without `MCP: true`, the
// local agent can read and write app data. Outside dev the explicit
// flag stays the only path.
func TestDevLoopImpliesEntityMCPTools(t *testing.T) {
	setDevLoopEnv(t)
	app := postsEntityApp(t)
	for _, want := range []string{"posts_list", "posts_create", "posts_update", "posts_delete"} {
		checkTruef(t, app.MCP.HasTool(want), "dev loop did not imply entity tool %q", want)
	}
}

func TestNoDevEntityMCPStaysOptIn(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "")
	wantFalse(t, postsEntityApp(t).MCP.HasTool("posts_create"), "entity MCP tools registered outside dev without MCP: true")
}

// Control tools must not piggyback on introspection: read-only opt-in
// stays read-only.
func TestIntrospectionAloneRegistersNoControlTools(t *testing.T) {
	app := mcpInitApp(t, WithMCPIntrospection())
	wantFalse(t, app.MCP.HasTool("app_module_enable"), "introspection-only app registered app_module_enable")
	wantFalse(t, app.MCP.HasTool("app_module_disable"), "introspection-only app registered app_module_disable")
}

func TestReadinessToolReportsDraining(t *testing.T) {
	for _, withCheck := range []bool{true, false} {
		app := NewApp(WithMCPIntrospection())
		calls := 0
		if withCheck {
			app.RegisterReadiness("healthy", func(context.Context) error { calls++; return nil })
		}
		mustInit(t, app)
		app.draining.Store(true)
		got := callReadiness(t, app, t.Context())
		wantFalsef(t, got["ready"] != false || got["reason"] != "draining" || calls != 0, "readiness=%v checks run=%d", got, calls)
	}
}

// Property: a Hidden field never reaches a published tool schema. An
// entity Endpoint with MCP: true registers its twin via
// openapi.EndpointInputSchema(endpoint) (app.registerEntityEndpoints and
// the routegroup variant), and tools/list serves that inputSchema to any
// caller the gate lets see the tool at all — per WithToolGate's own doc,
// "the inputSchema is the disclosure". Reusing the entity's field slice
// for the endpoint's InputSchema — the pattern entity.Endpoint's docs
// invite ("the same representation the entity's own CRUD schema is built
// from") — must not publish the hidden column's name or wire key there,
// neither as a property nor as a required entry.
//
// The CRUD-generated tools build their schemas from VisibleFields; only
// the custom-endpoint path feeds an unfiltered developer slice into a
// published tool schema.
func TestMCPEndpointToolSchemaExcludesHidden(t *testing.T) {
	fields := []schema.Field{
		{Name: "title", Type: schema.String, Required: true},
		{Name: "internal_note", Type: schema.String, Hidden: true, Required: true},
		{Name: "audit_meta", Type: schema.String, Hidden: true, Required: true, WireName: "auditMeta"},
	}
	app := NewApp(WithoutDefaultMiddleware())
	app.Entity("invoices", entity.EntityConfig{
		Table: "invoices", Fields: fields, Exposure: &entity.ExposureConfig{CRUD: new(false)},
		Endpoints: []entity.Endpoint{{Method: "POST", Path: "export", Name: "export_invoices", MCP: true, MCPHandler: noopTool, InputSchema: fields}},
	})
	found := mcpFindTool(app, "export_invoices")
	wantFalse(t, found == nil || found.InputSchema == nil, "export_invoices tool not registered")
	props, ok := found.InputSchema["properties"].(map[string]any)
	wantTruef(t, ok, "tool inputSchema properties are %T, not map[string]any", found.InputSchema["properties"])
	wantMapKey(t, props, "title")
	for _, hidden := range []string{"internal_note", "internalNote", "audit_meta", "auditMeta"} {
		checkNoMapKey(t, props, hidden)
	}
	reqs, ok := found.InputSchema["required"].([]string)
	wantTruef(t, ok, "tool inputSchema required list missing or not []string: %#v", found.InputSchema["required"])
	for _, r := range reqs {
		checkFalsef(t, slices.Contains([]string{"internal_note", "audit_meta"}, r), "SECURITY: [framework] hidden field %q listed as required", r)
	}
}

// An entity's MCP tools used to list for every caller: the route refused a
// viewer's notes_delete, but tools/list still handed them the tool and its
// input schema. Each tool now carries its operation's Access permission as
// a listing gate, judged for any caller the MCP request already resolved.
func TestEntityMCPToolsListOnlyWhatTheCallerMayDo(t *testing.T) {
	app := NewApp(WithDB(sqliteDB(t)))
	app.Entity("notes", entity.EntityConfig{
		Table: "notes", Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}},
		Exposure: &entity.ExposureConfig{MCP: true, Access: entity.AccessControl{Read: "notes:read", Create: "notes:write", Update: "notes:write", Delete: "notes:admin"}},
	})
	policy := NewRolePolicy()
	policy.Grant("viewer", "notes:read")
	policy.Grant("editor", "notes:read", "notes:write")
	policy.Grant("admin", "notes:read", "notes:write", "notes:admin")
	as := func(role string) context.Context {
		return WithRoles(WithPolicy(handler.SetUser(context.Background(), struct{ ID string }{ID: role}), policy), []string{role})
	}
	all := []string{"notes_create", "notes_delete", "notes_get", "notes_list", "notes_update"}
	for _, tc := range []struct {
		name string
		ctx  context.Context
		want []string
	}{
		{"viewer", as("viewer"), []string{"notes_get", "notes_list"}},
		{"editor", as("editor"), []string{"notes_create", "notes_get", "notes_list", "notes_update"}},
		{"admin", as("admin"), all},
		{"no role", as("nobody"), nil},
		{"unresolved", context.Background(), all},
	} {
		got := entityToolNames(t, app, tc.ctx, "notes_")
		checkTruef(t, slices.Equal(got, tc.want), "SECURITY: [disclosure] %s tools/list = %v, want %v", tc.name, got, tc.want)
	}
	resp := callMCPAs(t, app, as("viewer"), "notes_create", map[string]any{"title": "x"})
	wantFalse(t, resp.Error == nil, "SECURITY: [authz] a viewer's notes_create call was not refused")
	checkEq(t, resp.Error.Code, mcp.ErrInvalidParams)
	checkEq(t, resp.Error.Message, `tool "notes_create" not found`)
}

// A grouped entity's route runs the group's own middleware, which may
// install a policy the /mcp request never sees. Judging on the /mcp
// context's policy would hide a tool the group's policy allows, so the
// grouped entity's tools are left to the route.
func TestGroupedEntityMCPToolsAreLeftToTheRoute(t *testing.T) {
	app := NewApp(WithDB(sqliteDB(t)))
	groupPolicy, rootPolicy := NewRolePolicy(), NewRolePolicy()
	groupPolicy.Grant("viewer", "notes:read", "notes:write")
	rootPolicy.Grant("viewer", "notes:read")
	g := app.Group("/team", routegroup.WithAccess(AccessMiddleware(groupPolicy, func(context.Context) []string { return []string{"viewer"} })))
	app.GroupEntity(g, "notes", entity.EntityConfig{Table: "notes", Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}}, Exposure: &entity.ExposureConfig{MCP: true, Access: entity.AccessControl{Read: "notes:read", Create: "notes:write"}}})
	ctx := WithRoles(WithPolicy(handler.SetUser(context.Background(), struct{ ID string }{ID: "v"}), rootPolicy), []string{"viewer"})
	checkTruef(t, slices.Contains(entityToolNames(t, app, ctx, "notes_"), "notes_create"), "SECURITY: [authz] grouped notes_create hidden on root policy")
}

var (
	postsSimpleCfg = entity.EntityConfig{Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String}}}.WithTimestamps(false)
	postsMCPCfg    = entity.EntityConfig{Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String}}, Exposure: &entity.ExposureConfig{MCP: true}}.WithTimestamps(false)
)

// An entity that opts into MCP tools (Exposure.MCP: true) registers its
// tools on app.MCP, but without WithMCP() (or a hand-mounted /mcp route)
// nothing serves them in production. Dev auto-mounts /mcp, so the
// misconfiguration is invisible until deploy day: boot must warn instead.
func TestStartWarnsWhenEntityMCPToolsUnreachable(t *testing.T) {
	got := entityMCPWarningLog(t, postsMCPCfg)
	checkContains(t, got, "/mcp")
	checkContains(t, got, "WithMCP()")
}

// The warning is specific: WithMCP() mounting /mcp silences it.
func TestStartEntityMCPWarningSilencedByWithMCP(t *testing.T) {
	checkNotContains(t, entityMCPWarningLog(t, postsMCPCfg, WithMCP()), "WithMCP()")
}

// Entities that never opted into MCP tools must not trigger the warning.
func TestStartNoEntityMCPWarningWithoutOptIn(t *testing.T) {
	checkNotContains(t, entityMCPWarningLog(t, postsSimpleCfg), "MCP")
}

// The mutating control tools already refused an unauthenticated CALL, but
// they still appeared in tools/list with their full input schema, mcp.Gated
// wraps handlers, and the listing never consulted it. An anonymous caller
// learned that this app can be reconfigured over MCP and exactly how.
func TestControlToolsHiddenFromUnauthenticatedList(t *testing.T) {
	names := toolNames(t, NewApp(WithMCPControl()), context.Background())
	for _, n := range names {
		checkFalsef(t, strings.HasPrefix(n, "app_module_"), "SECURITY: [disclosure] unauthenticated tools/list exposed %q; got %v", n, names)
	}
}

// WithMCPGate closes the whole data surface for hosts whose /mcp is private.
func TestWithMCPGateClosesDiscovery(t *testing.T) {
	app := NewApp(WithMCPIntrospection(), WithMCPGate(func(context.Context) error { return errAuthRequired }))
	wantFalse(t, mcpReq(app, context.Background(), "tools/list").Error == nil, "SECURITY: [disclosure] WithMCPGate did not cover tools/list")
	init := mcpReq(app, context.Background(), "initialize")
	checkTruef(t, init.Error == nil, "initialize refused: %v", init.Error)
}

// WithMCPGate set the gate on whatever server existed when the option ran,
// so a later WithMCPServer swapped in an ungated one: the order of two
// options decided whether /mcp was private.
func TestMCPGateSurvivesWithMCPServer(t *testing.T) {
	s := mcp.NewServer()
	app := NewApp(WithMCPGate(func(context.Context) error { return errAuthRequired }), WithMCPServer(s), WithMCP())
	wantTrue(t, app.MCP == s, "WithMCPServer did not install the server")
	wantFalse(t, mcpReq(app, context.Background(), "tools/list").Error == nil, "SECURITY: [authz] WithMCPGate before WithMCPServer left the served server ungated")
}

// MCPRequireUser is the predicate the framework ships for direct-handler
// tools. It must refuse a context with no resolved principal and accept one
// that has one, a gate that accepted anonymous callers would be worse than
// no gate, because it reads as protection.
func TestMCPRequireUserRefusesAnonymous(t *testing.T) {
	wantErr(t, MCPRequireUser()(context.Background()), "SECURITY: [authz] MCPRequireUser accepted a context with no user")
}

// TestMCPAppRoutinesListsRegisteredRoutines pins app_routines surfaces every
// registered routine with name, dialect, checksum, and ledger state.
func TestMCPAppRoutinesListsRegisteredRoutines(t *testing.T) {
	app, db := routinesApp(t, DialectSQLite,
		migrate.Routine{Name: "f1", Up: "DROP VIEW IF EXISTS f1;\nCREATE VIEW f1 AS SELECT 1"},
		migrate.Routine{Name: "pg_only", Up: "CREATE OR REPLACE FUNCTION pg_only() RETURNS int AS $$ SELECT 1 $$ LANGUAGE sql", Dialect: migrate.DialectPostgres})
	migrateRoutines(t, db, app)
	text := appRoutinesText(t, app)
	for _, want := range []string{"f1", "pg_only", "postgres", "present"} {
		checkContains(t, text, want)
	}
}

// TestMCPAppRoutinesReportsLedgerDrift proves that when the registered Up
// drifts from the ledger checksum, the tool surfaces "drifted".
func TestMCPAppRoutinesReportsLedgerDrift(t *testing.T) {
	app, db := routinesApp(t, DialectSQLite, migrate.Routine{Name: "f1", Up: "DROP VIEW IF EXISTS f1;\nCREATE VIEW f1 AS SELECT 1 AS a"})
	migrateRoutines(t, db, app)
	execSQL(t, db, "UPDATE gofastr_routines SET checksum = 'deadbeef' WHERE name = 'f1'")
	checkContains(t, appRoutinesText(t, app), "drifted")
}

// TestMCPAppRoutinesReportsMissingLedgerRow proves that when no ledger row
// exists for a registered routine (e.g. auto-migrate was skipped), the tool
// surfaces "missing".
func TestMCPAppRoutinesReportsMissingLedgerRow(t *testing.T) {
	app, _ := routinesApp(t, DialectSQLite, migrate.Routine{Name: "never_applied", Up: "DROP VIEW IF EXISTS never_applied;\nCREATE VIEW never_applied AS SELECT 1"})
	text := appRoutinesText(t, app)
	checkContains(t, text, "never_applied")
	checkContains(t, text, "missing")
}

// A ledger that exists but cannot be read is not an empty ledger: the
// routine's state is unknown, not missing.
func TestRoutinesUnreadableLedgerUnknown(t *testing.T) {
	app, db := routinesApp(t, DialectSQLite, migrate.Routine{Name: "f1", Up: "DROP VIEW IF EXISTS f1;\nCREATE VIEW f1 AS SELECT 1"})
	execSQL(t, db, `CREATE TABLE gofastr_routines (name TEXT PRIMARY KEY)`)
	checkEq(t, routineField(t, appRoutinesMap(t, app), "f1", "ledger_state"), any("unknown"))
}

// The ledger read runs under the caller's context: a call whose request
// is gone does not hold a connection waiting on the ledger.
func TestRoutinesLedgerReadUsesCallerCtx(t *testing.T) {
	app, db := routinesApp(t, DialectSQLite, migrate.Routine{Name: "f1", Up: "DROP VIEW IF EXISTS f1;\nCREATE VIEW f1 AS SELECT 1"})
	migrateRoutines(t, db, app)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	checkEq(t, routineField(t, app.routinesSnapshot(ctx), "f1", "ledger_state"), any("unknown"))
}

// After boot, a call does not probe the dialect again: the probe ran on a
// background context with three 5s attempts, so a call on an exhausted
// pool held its caller about 15s whatever its context said. The boot's
// seed-hook probe fills the App's dialect cache, and the tool reads it.
func TestRoutinesNoDialectProbeAfterBoot(t *testing.T) {
	app, db := routinesApp(t, DialectSQLite, migrate.Routine{Name: "f1", Up: "DROP VIEW IF EXISTS f1;\nCREATE VIEW f1 AS SELECT 1"})
	mustf(t, app.runSeedHooksSerialized(), "seed hooks")
	db.SetMaxOpenConns(1)
	held := mustVal(db.Conn(context.Background()))(t)
	defer held.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	_ = app.routinesSnapshot(ctx)
	wantFalsef(t, time.Since(start) > 2*time.Second, "app_routines on a canceled context took %s", time.Since(start))
}

// TestMCPAppRoutinesSurvivesNilDB proves the tool returns the static fields
// (name, dialect, checksum) and an "unknown" ledger/liveness state when no DB
// is wired. Never panics.
func TestMCPAppRoutinesSurvivesNilDB(t *testing.T) {
	app := mcpInitApp(t, WithMCPIntrospection())
	app.Routine(migrate.Routine{Name: "f1", Up: "SELECT 1"})
	text := appRoutinesText(t, app)
	checkContains(t, text, "f1")
	checkContains(t, text, "unknown")
}

// TestMCPAppRoutines_ListedInGuidance pins the guidance-pin contract for the
// new tool: it must be registered when WithMCPIntrospection is on.
func TestMCPAppRoutines_ListedInGuidance(t *testing.T) {
	wantTrue(t, mcpInitApp(t, WithMCPIntrospection()).MCP.HasTool("app_routines"), "app_routines not registered")
}

// TestApp_RoutinesFS_PlaysWithIntrospection pins the full happy path:
// routines loaded from FS are visible through app_routines.
func TestApp_RoutinesFS_PlaysWithIntrospection(t *testing.T) {
	app, db := routinesApp(t, DialectSQLite)
	app.RoutinesFS(fstest.MapFS{"db/routines/embedded.sql": &fstest.MapFile{Data: []byte("DROP VIEW IF EXISTS embedded;\nCREATE VIEW embedded AS SELECT 1 AS x")}}, "db/routines")
	migrateRoutines(t, db, app)
	checkContains(t, appRoutinesText(t, app), "embedded")
}

// TestMCPAppRoutines_ProbesPgLiveness proves the Postgres liveness probe:
// a routine that's been applied reports liveness=present via a real
// pg_proc / pg_views lookup. Uses a real Postgres testcontainer.
func TestMCPAppRoutines_ProbesPgLiveness(t *testing.T) {
	app, db := routinesApp(t, DialectPostgres,
		migrate.Routine{Name: "live_fn", Up: "CREATE OR REPLACE FUNCTION live_fn() RETURNS int AS $$ SELECT 42 $$ LANGUAGE sql"},
		migrate.Routine{Name: "live_view", Up: "CREATE OR REPLACE VIEW live_view AS SELECT 1 AS x"})
	migrateRoutines(t, db, app)
	routines := appRoutinesMap(t, app)["routines"].([]map[string]any)
	wantEq(t, len(routines), 2)
	for _, r := range routines {
		checkAnyEq(t, r["liveness"], "present")
		checkAnyEq(t, r["ledger_state"], "present")
	}
}

// TestMCPAppRoutines_ReportsAbsentObjectOnPG proves the liveness probe
// reports "absent" on Postgres when the registered routine was never applied
// (so the catalog has no matching pg_proc / pg_views entry).
func TestMCPAppRoutines_ReportsAbsentObjectOnPG(t *testing.T) {
	app, db := routinesApp(t, DialectPostgres, migrate.Routine{Name: "phantom_fn", Up: "CREATE OR REPLACE FUNCTION phantom_fn() RETURNS int AS $$ SELECT 1 $$ LANGUAGE sql"})
	mustf(t, migrate.AutoMigratePlanContext(context.Background(), db, migrate.Plan{Registry: app.Registry, Routines: []migrate.Routine{{Name: "seed", Up: "CREATE OR REPLACE FUNCTION seed() RETURNS int AS $$ SELECT 1 $$ LANGUAGE sql"}}}), "seed migrate")
	res := appRoutinesMap(t, app)
	checkAnyEq(t, routineField(t, res, "phantom_fn", "liveness"), "absent")
	checkAnyEq(t, routineField(t, res, "phantom_fn", "ledger_state"), "missing")
}

// TestMCPIntrospectionDisabledByDefault pins the opt-in contract:
// NewApp without WithMCPIntrospection() registers no introspection
// tools.
func TestMCPIntrospectionDisabledByDefault(t *testing.T) {
	app := mcpInitApp(t)
	for _, name := range []string{"app_routes", "app_plugins", "app_batteries", "app_config", "app_readiness"} {
		checkFalsef(t, app.MCP.HasTool(name), "introspection tool %q registered without WithMCPIntrospection()", name)
	}
}

// TestMCPIntrospectionRegistersTools pins that WithMCPIntrospection()
// installs the introspection tools (the docs tools are
// framework.WithMCPTools(mcptools.Register) from framework/docs/mcptools, a separate opt-in).
func TestMCPIntrospectionRegistersTools(t *testing.T) {
	app := mcpInitApp(t, WithMCPIntrospection())
	for _, name := range []string{"app_routes", "app_plugins", "app_batteries", "app_config", "app_readiness"} {
		checkTruef(t, app.MCP.HasTool(name), "introspection tool %q was not registered", name)
	}
}

// TestMCPAppRoutesReturnsRegisteredRoutes pins app_routes against a few
// hand-registered routes.
func TestMCPAppRoutesReturnsRegisteredRoutes(t *testing.T) {
	app := NewApp(WithMCPIntrospection())
	app.Router().Get("/health", noopHTTP)
	app.Router().Post("/users", noopHTTP)
	mustInit(t, app)
	got := map[string]string{}
	for _, r := range callToolMap(t, app, context.Background(), "app_routes", map[string]any{})["routes"].([]map[string]any) {
		got[r["pattern"].(string)] = r["method"].(string)
	}
	checkEq(t, got["/health"], "GET")
	checkEq(t, got["/users"], "POST")
}

// TestMCPAppConfigReturnsSnapshot pins app_config against a set
// AppConfig.
func TestMCPAppConfigReturnsSnapshot(t *testing.T) {
	app := mcpInitApp(t, WithMCPIntrospection(), WithConfig(AppConfig{Name: "introspect-test", DebugEndpoints: true}))
	m := callToolMap(t, app, context.Background(), "app_config", map[string]any{})
	checkAnyEq(t, m["name"], "introspect-test")
	checkAnyEq(t, m["debug_endpoints"], true)
}

// TestMCPAppReadinessReportsChecks pins app_readiness round-trips the
// registered checks correctly.
func TestMCPAppReadinessReportsChecks(t *testing.T) {
	app := NewApp(WithMCPIntrospection())
	app.RegisterReadiness("good", func(context.Context) error { return nil })
	app.RegisterReadiness("bad", func(context.Context) error { return errSentinel })
	mustInit(t, app)
	m := callReadiness(t, app, context.Background())
	checkAnyEq(t, m["ready"], false)
	statusByName := map[string]string{}
	for _, c := range m["checks"].([]map[string]any) {
		statusByName[c["name"].(string)] = c["status"].(string)
	}
	checkEq(t, statusByName["good"], "ok")
	checkEq(t, statusByName["bad"], "error")
}

// TestMCPAppReadinessAllOKReportsReady catches the regression where the
// aggregate "ready" bool was derived from a Status field the underlying
// helper never sets, so all-passing checks still reported ready=false.
func TestMCPAppReadinessAllOKReportsReady(t *testing.T) {
	app := NewApp(WithMCPIntrospection())
	app.RegisterReadiness("good", func(context.Context) error { return nil })
	mustInit(t, app)
	checkAnyEq(t, callReadiness(t, app, context.Background())["ready"], true)
}

func TestMCPAppReadinessShutdownDuringCheck(t *testing.T) {
	app := NewApp(WithMCPIntrospection())
	app.RegisterReadiness("dependency", func(ctx context.Context) error { return app.Shutdown(ctx) })
	mustInit(t, app)
	got := callReadiness(t, app, t.Context())
	checks := got["checks"].([]map[string]any)
	wantFalsef(t, got["ready"] != false || got["reason"] != "draining" || checks == nil || len(checks) != 0, "readiness after shutdown began = %v", got)
}

// TestMCPAppReadinessNoChecksNotReady pins that an app with no
// readiness checks registered reports ready=false + a reason, rather
// than silently reporting ready=true, which would hide a wiring miss.
func TestMCPAppReadinessNoChecksNotReady(t *testing.T) {
	m := callReadiness(t, mcpInitApp(t, WithMCPIntrospection()), context.Background())
	checkAnyEq(t, m["ready"], false)
	checkMapKey(t, m, "reason")
}

// TestMCPAppReadinessRedactsEvenWhenVerbose pins that app_readiness
// does NOT honour the App's verbose-readiness flag, /mcp may have a
// different trust boundary than /readyz, so raw error text must never
// leak through introspection.
func TestMCPAppReadinessRedactsEvenWhenVerbose(t *testing.T) {
	app := NewApp(WithMCPIntrospection(), WithVerboseReadiness())
	app.RegisterReadiness("bad", func(context.Context) error { return errSentinel })
	mustInit(t, app)
	checks := callReadiness(t, app, context.Background())["checks"].([]map[string]any)
	wantEq(t, len(checks), 1)
	checkFalsef(t, checks[0]["error"] == errSentinel.Error(), "error leaked raw text %q under verbose flag", checks[0]["error"])
}

func TestWithMCPInstructionsReachesInitialize(t *testing.T) {
	app := NewApp(WithMCPInstructions("Generate barcodes."), WithMCPServer(mcp.NewServer()))
	resp := mcpReq(app, context.Background(), "initialize")
	wantTruef(t, resp.Error == nil, "initialize: %v", resp.Error)
	wantAnyEq(t, resp.Result.(map[string]any)["instructions"], "Generate barcodes.")
}

func TestOpenAIAppsChallengeServed(t *testing.T) {
	app := startAppCleanup(t, NewApp(WithOpenAIAppsChallenge("  tok_AbC-123.xyz\n")))
	rec := serveReq(t, app.router, http.MethodGet, "/.well-known/openai-apps-challenge", nil)
	wantStatus(t, rec, http.StatusOK)
	wantEq(t, rec.Body.String(), "tok_AbC-123.xyz")
	checkEq(t, rec.Header().Get("Content-Type"), "text/plain; charset=utf-8")
	checkEq(t, rec.Header().Get("X-Content-Type-Options"), "nosniff")
	bare := startAppCleanup(t, NewApp(WithOpenAIAppsChallenge("")))
	wantStatus(t, serveReq(t, bare.router, http.MethodGet, "/.well-known/openai-apps-challenge", nil), http.StatusNotFound)
}

func TestOpenAIAppsChallengeRefusesBadToken(t *testing.T) {
	for name, token := range map[string]string{"newline": "Zq9\nX-Injected: 1", "carriage": "Zq9\rabc", "nul": "Zq9\x00abc", "space": "Zq9 abc", "non-ascii": "Zq9\u202eabc", "del": "Zq9\x7fabc", "too long": "Zq9" + strings.Repeat("a", maxOpenAIAppsChallengeBytes)} {
		t.Run(name, func(t *testing.T) {
			rec := mustPanic(t, func() { WithOpenAIAppsChallenge(token) })
			checkNotContains(t, fmt.Sprint(rec), "Zq9")
		})
	}
}

func TestDevModeWarnsOnUnannotatedTools(t *testing.T) {
	sink := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, sink)
	t.Setenv("GOFASTR_DEV", "")
	must(t, NewApp().MCP.RegisterTool("bare_prod", "", nil, answerWith(nil, nil)))
	wantEq(t, sink.Get("tool"), "", "warned outside dev mode")
	t.Setenv("GOFASTR_DEV", "1")
	must(t, NewApp().MCP.RegisterTool("bare_dev", "", nil, answerWith(nil, nil)))
	wantEq(t, sink.Get("tool"), "bare_dev")
	wantContains(t, sink.Get("missing"), "readOnlyHint")
}

func TestBuiltinMCPToolsCarryListingHints(t *testing.T) {
	setDevLoopEnv(t)
	t.Setenv("GOFASTR_DEV_MCP", "")
	const (
		read   = "readOnly=true destructive=false idempotent=true openWorld=false"
		toggle = "readOnly=false destructive=false idempotent=true openWorld=false"
		write  = "readOnly=false destructive=true idempotent=false openWorld=false"
	)
	want := map[string]string{
		"app_routes": read, "app_plugins": read, "app_batteries": read, "app_modules": read,
		"app_config": read, "app_readiness": read, "app_goroutine_leaks": read,
		"app_routines": read, "app_unmounted": read,
		"app_pages": read, "app_entities": read, "app_find_route": read,
		"contracts_list": read, "contracts_explain": read, "contracts_capabilities": read,
		"contracts_verify": read, "contracts_fix": write,
		"app_module_enable": toggle, "app_module_disable": toggle,
	}
	got := map[string]string{}
	for _, tool := range mcpInitApp(t, WithMCPIntrospection(), WithMCPControl()).MCP.ListTools() {
		got[tool.Name] = hintString(tool.Annotations)
	}
	for name, hints := range want {
		checkEq(t, got[name], hints, name)
	}
	for name := range got {
		checkMapKey(t, want, name)
	}
}

func TestEndpointMCPAnnotationsServed(t *testing.T) {
	ep := func(name string) []entity.Endpoint {
		return []entity.Endpoint{{
			Method: http.MethodGet, Path: "summary", Name: name, MCP: true, Public: true, MCPHandler: noopTool,
			MCPAnnotations: &mcp.Annotations{ReadOnlyHint: mcp.Bool(true), DestructiveHint: mcp.Bool(false), OpenWorldHint: mcp.Bool(true)},
		}}
	}
	noCRUD, fields := &entity.ExposureConfig{CRUD: new(false)}, []schema.Field{{Name: "n", Type: schema.String}}
	app := NewApp()
	app.Entity("orders", entity.EntityConfig{Fields: fields, Exposure: noCRUD, Endpoints: ep("orders_summary")})
	app.GroupEntity(app.Group("/v2"), "invoices", entity.EntityConfig{Fields: fields, Exposure: noCRUD, Endpoints: ep("invoices_summary")})
	resp := mcpReq(app, context.Background(), "tools/list")
	wantTruef(t, resp.Error == nil, "tools/list: %v", resp.Error)
	listed := unmarshalJSON[struct {
		Tools []struct {
			Name        string          `json:"name"`
			Annotations json.RawMessage `json:"annotations"`
		} `json:"tools"`
	}](t, mustMarshalJSON(t, resp.Result))
	got := map[string]string{}
	for _, tool := range listed.Tools {
		got[tool.Name] = string(tool.Annotations)
	}
	const want = `{"readOnlyHint":true,"destructiveHint":false,"openWorldHint":true}`
	checkEq(t, got["orders_summary"], want, "orders_summary")
	checkEq(t, got["invoices_summary"], want, "invoices_summary")
}

func TestDevWarningsCoverToolsOnACustomServer(t *testing.T) {
	sink := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, sink)
	t.Setenv("GOFASTR_DEV", "1")
	custom := mcp.NewServer()
	must(t, custom.RegisterTool("early_bare", "", nil, answerWith(nil, nil)))
	NewApp(WithMCPServer(custom))
	wantEq(t, sink.Get("tool"), "early_bare")
}

// TestMCPManifest_ServedWhenMCPMounted pins the is-agentic mcp-server
// contract: with WithMCP the manifest is 200 application/json naming the
// /mcp endpoint and its streamable-http transport, in BOTH field
// conventions (flat endpoint/transport and nested mcpServers).
func TestMCPManifest_ServedWhenMCPMounted(t *testing.T) {
	app := NewApp(WithConfig(AppConfig{Name: "manifest-app"}), WithMCP())
	app.Entity("posts", postsSimpleCfg)
	rec := getManifest(startAppCleanup(t, app))
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec.Header().Get("Content-Type"), "json")
	doc := decodeJSON[struct {
		Name, Description, Endpoint, Transport string
		MCPServers                             map[string]struct{ URL, Transport string } `json:"mcpServers"`
	}](t, rec)
	checkTruef(t, strings.HasSuffix(doc.Endpoint, "/mcp"), "endpoint %q", doc.Endpoint)
	checkEq(t, doc.Transport, "streamable-http")
	checkFalse(t, doc.Name == "", "name missing")
	checkFalse(t, doc.Description == "", "description missing")
	srv, ok := doc.MCPServers[doc.Name]
	wantTruef(t, ok, "mcpServers missing %q", doc.Name)
	checkTruef(t, strings.HasSuffix(srv.URL, "/mcp") && srv.Transport == "streamable-http", "mcpServers[%q] = %+v", doc.Name, srv)
}

// TestMCPManifest_AbsentWithoutMCP is the negative control for the mount's
// gating: no WithMCP, no /mcp endpoint, so no manifest route either — a
// scanner must not be told an MCP server exists when none is mounted.
func TestMCPManifest_AbsentWithoutMCP(t *testing.T) {
	app := NewApp(WithConfig(AppConfig{Name: "no-mcp"}))
	app.Entity("posts", postsSimpleCfg)
	wantStatus(t, getManifest(startAppCleanup(t, app)), http.StatusNotFound)
}

func TestWithMCP_MountsEndpoint(t *testing.T) {
	app := startAppCleanup(t, NewApp(WithMCP()))
	rec := serveReq(t, app.router, http.MethodPost, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`, withJSON())
	wantStatus(t, rec, http.StatusOK)
	resp := decodeJSON[struct {
		Result struct{ ProtocolVersion string }
		Error  any
	}](t, rec)
	wantTruef(t, resp.Error == nil, "initialize returned error: %v", resp.Error)
	checkFalse(t, resp.Result.ProtocolVersion == "", "initialize result missing protocolVersion")
}

func TestWithMCP_NotMountedByDefault(t *testing.T) {
	app := startAppCleanup(t, NewApp())
	rec := serveReq(t, app.router, http.MethodPost, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`, withJSON())
	checkNotContains(t, rec.Body.String(), "protocolVersion")
}

// TestWithMCP_SetsServerNameFromConfig confirms the app's Config.Name is
// advertised as serverInfo.name in the handshake.
func TestWithMCP_SetsServerNameFromConfig(t *testing.T) {
	app := startAppCleanup(t, NewApp(WithConfig(AppConfig{Name: "myapp"}), WithMCP()))
	rec := serveReq(t, app.router, http.MethodPost, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`, withJSON())
	checkEq(t, decodeJSON[struct {
		Result struct{ ServerInfo struct{ Name string } }
	}](t, rec).Result.ServerInfo.Name, "myapp")
}

func TestReadinessToolUsesProbeDeadline(t *testing.T) {
	for _, timeout := range []time.Duration{15 * time.Millisecond, 35 * time.Millisecond} {
		t.Run(timeout.String(), func(t *testing.T) {
			app := NewApp(WithMCPIntrospection(), WithReadinessTimeout(timeout))
			app.RegisterReadiness("slow", func(ctx context.Context) error {
				if _, bounded := ctx.Deadline(); !bounded {
					return nil
				}
				<-ctx.Done()
				return ctx.Err()
			})
			mustInit(t, app)
			_, readiness := app.healthHandlers()
			wantStatus(t, serveReq(t, readiness, http.MethodGet, "/readyz", nil), http.StatusServiceUnavailable)
			wantAnyEq(t, callReadiness(t, app, context.Background())["ready"], false)
		})
	}
}

func TestReadinessToolKeepsCallerDeadline(t *testing.T) {
	app := NewApp(WithMCPIntrospection(), WithReadinessTimeout(time.Second))
	parent, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	want, _ := parent.Deadline()
	app.RegisterReadiness("deadline", func(ctx context.Context) error {
		got, ok := ctx.Deadline()
		checkTruef(t, ok && got.Equal(want), "caller deadline changed: %v, %v; want %v", got, ok, want)
		return nil
	})
	mustInit(t, app)
	_ = callReadiness(t, app, parent)
}

// app_module_disable turns a module off for every user, and on an app with
// open sign-up any account could call it: the gate asked for an identity
// alone. It now needs the admin role, the same default /.debug uses, and a
// signed-in member neither calls nor sees it (2026-10-27 P26).
func TestControlToolsRequireAdmin(t *testing.T) {
	app := controlApp(t)
	member := roleCtx("member")
	viaAccess := access.WithRoles(handler.SetUser(context.Background(), "u-9"), []string{"admin"})
	for _, tool := range []string{"app_module_disable", "app_module_enable"} {
		checkErrf(t, callModTool(app, member, tool, "reports"), "SECURITY: %s ran for a signed-in member", tool)
	}
	wantTrue(t, app.Modules().Enabled("reports"), "SECURITY: a member's call disabled the module")
	checkFalse(t, toolListedFor(app, member, "app_module_disable"), "app_module_disable listed to a member")
	mustf(t, callModTool(app, viaAccess, "app_module_disable", "reports"), "admin via access roles")
	wantFalse(t, app.Modules().Enabled("reports"), "admin's disable did not land")
	checkTrue(t, toolListedFor(app, viaAccess, "app_module_disable"), "app_module_disable hidden from an admin")
}

// WithMCPControlGate replaces the admin default, for an app whose operators
// hold another role.
func TestMCPControlGateOverridesRole(t *testing.T) {
	app := controlApp(t, WithMCPControlGate(MCPRequireRole("ops")))
	checkErr(t, callModTool(app, roleCtx("admin"), "app_module_disable", "reports"), "the replaced admin default still admitted an admin")
	mustf(t, callModTool(app, roleCtx("ops"), "app_module_disable", "reports"), "ops caller under WithMCPControlGate(ops)")
}

// A Decider that answers DecisionDeny binds every gate (access.Decider's
// contract). The framework's MCP gates asked only for an identity and a
// role, so an operator's deny never reached them, and /.debug skipped it
// on both branches (2026-10-27 P22, P27).
func TestMCPGatesHonorDeciderDeny(t *testing.T) {
	admin := roleCtx("admin")
	denied := access.WithDecider(admin, denyAll)
	abstain := access.WithDecider(admin, func(context.Context, []string, access.Permission, access.Ref) access.Decision {
		return access.DecisionAbstain
	})
	for name, gate := range map[string]func(context.Context) error{"MCPRequireUser": MCPRequireUser(), "MCPRequireRole": MCPRequireRole("admin")} {
		wantNoErrf(t, gate(admin), "%s admin", name)
		checkErrf(t, gate(denied), "SECURITY: %s passed denied caller", name)
		wantNoErrf(t, gate(abstain), "%s abstain", name)
	}
	for _, app := range []*App{NewApp(), NewApp(WithDebugAuthorize(func(context.Context) bool { return true }))} {
		app.registerDebugEndpoints()
		checkEq(t, debugStatus(app, "/.debug/stats", denied), http.StatusForbidden)
	}
}

// The role gate passes the caller's roles to the decider, so a rule keyed
// on a role works.
func TestMCPRequireRolePassesRoles(t *testing.T) {
	var seen []string
	ctx := access.WithDecider(roleCtx("admin"), func(_ context.Context, roles []string, capability access.Permission, ref access.Ref) access.Decision {
		seen = roles
		if capability != access.RoleGateCapability || ref != (access.Ref{}) {
			return access.DecisionDeny
		}
		return access.DecisionAbstain
	})
	mustf(t, MCPRequireRole("admin")(ctx), "MCPRequireRole")
	checkTruef(t, slices.Equal(seen, []string{"admin"}), "decider saw roles %v", seen)
	checkErrIs(t, MCPRequireRole("admin")(roleCtx("member")), errRoleRequired)
}

func assertDevControlAbsent(t *testing.T, app *App) {
	t.Helper()
	for _, tool := range []string{"app_module_disable", "app_module_enable"} {
		checkFalsef(t, app.MCP.HasTool(tool), "SECURITY: [authz] dev-implied control tool %s survived", tool)
		checkErrf(t, callModTool(app, context.Background(), tool, "reports"), "SECURITY: [authz] anonymous called %s", tool)
	}
}

// Property: dev-implied control tools carry mcp.WithDevImplied so
// UnregisterDevImpliedTools withdraws them and bars late registration,
// while an explicit WithMCPControl stays registered behind its gate.
func TestDevControlWithdrawnAsDevImplied(t *testing.T) {
	setDevEnv(t)
	newReports := func() *App {
		a := NewApp()
		a.RegisterModule(&modStub{name: "reports", manifest: ModuleManifest{}, init: noopInit})
		return a
	}
	t.Run("after-init", func(t *testing.T) {
		a := newReports()
		mustInit(t, a)
		a.MCP.UnregisterDevImpliedTools()
		assertDevControlAbsent(t, a)
	})
	t.Run("before-init", func(t *testing.T) {
		a := newReports()
		a.MCP.UnregisterDevImpliedTools()
		mustInit(t, a)
		assertDevControlAbsent(t, a)
	})
	explicit := mcpInitApp(t, WithMCPControl())
	explicit.MCP.UnregisterDevImpliedTools()
	checkTrue(t, explicit.MCP.HasTool("app_module_disable"), "explicit WithMCPControl tool was withdrawn")
}

// Property: app_module_enable and app_module_disable keep caller-argument
// refusals as -32602 RPC errors and redact store persistence failures to the
// generic -32603 internal tool error without echoing driver/secret text.
func TestControlStoreErrorNotLeaked(t *testing.T) {
	const secret = "pq: password authentication failed for user app on /srv/prod.db"
	app := controlApp(t)
	app.Modules().store = failingModuleStore{err: errors.New(secret)}
	for _, tool := range []string{"app_module_disable", "app_module_enable"} {
		resp := callMCPAs(t, app, mcpCallerCtx(), tool, map[string]any{"name": "reports"})
		wantFalsef(t, resp.Error == nil, "%s unexpectedly succeeded", tool)
		checkNotContains(t, resp.Error.Message, secret)
		checkNotContains(t, resp.Error.Message, "password")
		checkEq(t, resp.Error.Code, mcp.ErrInternalError)
	}
	resp := callMCPAs(t, app, mcpCallerCtx(), "app_module_enable", map[string]any{"name": "ghost"})
	wantFalse(t, resp.Error == nil, "unknown module succeeded")
	checkEq(t, resp.Error.Code, mcp.ErrInvalidParams)
	checkContains(t, resp.Error.Message, "not registered")
}

// An API token carries its owner's roles, so an admin's token minted for a
// reporting job ("customers:read") passed every framework role gate: the
// control tools, battery/log's tools (both MCPRequireRole) and /.debug. A
// scope-restricted caller now acts on a role only when a held scope grants
// access.RoleScope(role) (2026-10-31 O11).
func TestRoleGatesNarrowByScope(t *testing.T) {
	admin := roleCtx("admin")
	viaAccess := access.WithRoles(handler.SetUser(context.Background(), "u-1"), []string{"admin"})
	gate, app := MCPRequireRole("admin"), NewApp()
	app.registerDebugEndpoints()
	for _, tc := range []struct {
		name   string
		ctx    context.Context
		passes bool
	}{
		{"session admin", admin, true},
		{"token for customers:read", access.WithHeldScopes(admin, []string{"customers:read"}), false},
		{"access-role token for customers:read", access.WithHeldScopes(viaAccess, []string{"customers:read"}), false},
		{"empty-scoped token", access.WithHeldScopes(admin, nil), false},
		{"token for another role", access.WithHeldScopes(admin, []string{"role:ops"}), false},
		{"token for role:admin", access.WithHeldScopes(admin, []string{"role:admin"}), true},
		{"token for role:*", access.WithHeldScopes(admin, []string{"role:*"}), true},
		{"token for *:*", access.WithHeldScopes(admin, []string{"*:*"}), true},
	} {
		checkEq(t, gate(tc.ctx) == nil, tc.passes, tc.name)
		want := http.StatusForbidden
		if tc.passes {
			want = http.StatusOK
		}
		checkEq(t, debugStatus(app, "/.debug/stats", tc.ctx), want, tc.name)
	}
	both := roleCtx("admin", "ops")
	checkErr(t, MCPRequireRole("admin")(access.WithHeldScopes(both, []string{"role:ops"})), "SECURITY: role:ops passed admin gate")
	wantNoErrf(t, MCPRequireRole("admin", "ops")(access.WithHeldScopes(both, []string{"role:ops"})), "role:ops on admin/ops gate")
}

// The control tools run behind MCPRequireRole("admin"): a narrow token from
// an admin neither calls nor sees app_module_disable.
func TestControlToolsRefuseNarrowToken(t *testing.T) {
	app := controlApp(t)
	token := access.WithHeldScopes(roleCtx("admin"), []string{"customers:read"})
	checkErr(t, callModTool(app, token, "app_module_disable", "reports"), "SECURITY: narrow token disabled module")
	wantTrue(t, app.Modules().Enabled("reports"), "SECURITY: narrow token disabled module")
	checkFalse(t, toolListedFor(app, token, "app_module_disable"), "app_module_disable listed to narrow token")
}

// The scope narrows what a token may GRANT on, never what a Decider sees:
// the decider still gets every role the caller holds, so a deny keyed on a
// role the token's scopes leave out keeps binding.
func TestRoleGateDeciderSeesAllRoles(t *testing.T) {
	var seen []string
	ctx := access.WithHeldScopes(access.WithDecider(roleCtx("admin", "suspended"),
		func(_ context.Context, roles []string, _ access.Permission, _ access.Ref) access.Decision {
			seen = roles
			if slices.Contains(roles, "suspended") {
				return access.DecisionDeny
			}
			return access.DecisionAbstain
		}), []string{"role:admin"})
	checkErr(t, MCPRequireRole("admin")(ctx), "SECURITY: decider deny on suspended skipped")
	checkTruef(t, slices.Contains(seen, "suspended"), "decider saw roles %v", seen)
}

// WithMCPTools runs the registrar against the app's MCP server at init,
// so a leaf package can add tools without importing the framework root.
func TestWithMCPToolsRegistersAtInit(t *testing.T) {
	app := NewApp(WithMCPTools(registerNamed("leaf_tool")))
	wantFalse(t, app.MCP.HasTool("leaf_tool"), "registrar ran before InitPlugins")
	mustInit(t, app)
	wantTrue(t, app.MCP.HasTool("leaf_tool"), "leaf_tool not registered after InitPlugins")
}

// A registrar's error fails the boot and names the registrar's problem,
// the way a plugin Init error does.
func TestWithMCPToolsErrorFailsInit(t *testing.T) {
	boom := errors.New("leaf registrar failed")
	err := NewApp(WithMCPTools(func(*mcp.Server) error { return boom })).InitPlugins()
	wantErrIs(t, err, boom)
	wantErrContains(t, err, "MCP tools")
}

// Two registrars claiming one name collide inside the MCP server, and
// that collision fails the boot too.
func TestWithMCPToolsCollisionFailsInit(t *testing.T) {
	wantErrContains(t, NewApp(WithMCPTools(registerNamed("dup_tool")), WithMCPTools(registerNamed("dup_tool"))).InitPlugins(), "dup_tool")
}

// A nil registrar is a wiring mistake at the call site, said there, not
// a nil-func panic deep inside InitPlugins.
func TestWithMCPToolsNilPanics(t *testing.T) {
	mustPanicContains(t, "nil registrar", func() { WithMCPTools(nil) })
}

// Host registrars run BEFORE the dev-implied introspection set, so a
// host tool that shares a name with an introspection tool wins and the
// introspection side downgrades to a warning. The reverse order would
// fail the boot with a collision the host cannot avoid.
func TestWithMCPToolsRunsBeforeDevIntrospection(t *testing.T) {
	setDevLoopEnv(t)
	tl := mcpFindTool(mcpInitApp(t, WithMCPTools(registerNamed("app_routes"))), "app_routes")
	wantTrue(t, tl != nil && tl.Description == "test tool", "the host's app_routes did not survive dev-implied introspection")
}

func TestLiveAdminIntrospectionOffByDefault(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "")
	t.Setenv("GOFASTR_ENV", "production")
	app := mcpInitApp(t, WithMCP())
	wantFalsef(t, app.MCP.HasTool(LiveAdminIntrospectionToolName), "SECURITY: %s registered without opt-in", LiveAdminIntrospectionToolName)
	admin := liveAdminCtx()
	status, reason := app.authorizeLiveAdmin(admin)
	wantEq(t, status, http.StatusNotFound)
	wantEq(t, reason, "disabled")
	for _, path := range []string{DefaultLiveAdminIntrospectionPath, DefaultLiveAdminIntrospectionPath + "/readiness"} {
		checkStatus(t, getLive(app, path, admin), http.StatusNotFound)
	}
}

func TestLiveAdminIntrospectionDevSettingsNeverOptLiveServerIn(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_DEV_MCP", "1")
	t.Setenv("GOFASTR_DEV_MCP_EXPOSE", "1")
	admin := liveAdminCtx()
	for _, env := range []string{"production", "prod", "live", "staging"} {
		t.Run(env, func(t *testing.T) {
			t.Setenv("GOFASTR_ENV", env)
			app := mcpInitApp(t, WithConfig(AppConfig{Name: "live-app", DebugEndpoints: true}))
			wantTruef(t, app.liveAdminIntrospection == nil, "SECURITY: dev env opted %s into live admin introspection", env)
			wantFalsef(t, app.MCP.HasTool(LiveAdminIntrospectionToolName), "SECURITY: %s registered in %s", LiveAdminIntrospectionToolName, env)
			wantEq(t, len(app.MCP.ListTools()), 0, "live server tools in "+env)
			wantLiveGET(t, app, DefaultLiveAdminIntrospectionPath, admin, http.StatusNotFound)
		})
	}
	t.Run("development-does-not-imply-live-admin", func(t *testing.T) {
		t.Setenv("GOFASTR_ENV", "development")
		app := mcpInitApp(t)
		wantFalsef(t, app.MCP.HasTool(LiveAdminIntrospectionToolName), "dev mode must not imply %s", LiveAdminIntrospectionToolName)
		wantLiveGET(t, app, DefaultLiveAdminIntrospectionPath, admin, http.StatusNotFound)
	})
}

func TestLiveAdminIntrospectionUnauthorizedFailClosed(t *testing.T) {
	var sink liveAuditSink
	app := prodLiveApp(t, LiveAdminIntrospectionConfig{Audit: sink.record}, WithMCP())
	admin := liveAdminCtx()
	for _, tc := range []struct {
		name       string
		ctx        context.Context
		wantStatus int
		wantReason string
	}{
		{"anonymous", context.Background(), http.StatusUnauthorized, "unauthenticated"},
		{"no roles", liveUserCtx("u-norole"), http.StatusForbidden, "forbidden"},
		{"member role", liveUserCtx("u-member", "member"), http.StatusForbidden, "forbidden"},
		{"embed grant admin", fembed.WithGrant(admin, fembed.Grant{}), http.StatusForbidden, "embed_grant"},
		{"decider denied admin", access.WithDecider(admin, denyAll), http.StatusForbidden, "decider_denied"},
		{"narrow scoped token", access.WithHeldScopes(admin, []string{"customers:read"}), http.StatusForbidden, "forbidden"},
		{"empty scoped token", access.WithHeldScopes(admin, nil), http.StatusForbidden, "forbidden"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sink.reset()
			checkFalsef(t, toolListedFor(app, tc.ctx, LiveAdminIntrospectionToolName), "SECURITY: %s discovered %s", tc.name, LiveAdminIntrospectionToolName)
			checkEq(t, len(sink.snapshot()), 0, "tools/list audit events")
			checkErrf(t, callLiveErr(app, tc.ctx, "readiness"), "SECURITY: %s called %s", tc.name, LiveAdminIntrospectionToolName)
			for _, path := range []string{DefaultLiveAdminIntrospectionPath, DefaultLiveAdminIntrospectionPath + "/readiness", DefaultLiveAdminIntrospectionPath + "/does-not-exist"} {
				rec := getLive(app, path, tc.ctx)
				checkStatus(t, rec, tc.wantStatus)
				checkEq(t, rec.Header().Get("Cache-Control"), "no-store")
				checkEq(t, rec.Header().Get("X-Content-Type-Options"), "nosniff")
				assertLiveJSONErrorEnvelope(t, path, rec, tc.wantStatus)
			}
			got := sink.snapshot()
			wantEq(t, len(got), 4, "audit events")
			for _, ev := range got {
				checkFalsef(t, ev.Allowed, "audit event unexpectedly allowed: %+v", ev)
				checkEq(t, ev.Reason, tc.wantReason)
			}
		})
	}
}

func TestLiveAdminIntrospectionCustomAuthorizerFailClosed(t *testing.T) {
	t.Run("error hides internal message", func(t *testing.T) {
		app := prodLiveApp(t, LiveAdminIntrospectionConfig{Authorize: func(context.Context) error { return errors.New("internal policy backend timeout: db=secret") }})
		admin := liveUserCtx("a-1", "admin")
		rec := wantLiveGET(t, app, DefaultLiveAdminIntrospectionPath, admin, http.StatusForbidden)
		wantNotContains(t, rec.Body.String(), "secret")
		wantNotContains(t, rec.Body.String(), "policy backend")
		wantFalse(t, toolListedFor(app, admin, LiveAdminIntrospectionToolName), "SECURITY: tool listed despite failing authorizer")
	})
	t.Run("panic fails closed and audits authorization_unavailable", func(t *testing.T) {
		var got LiveAdminIntrospectionAuditEvent
		app := prodLiveApp(t, LiveAdminIntrospectionConfig{
			Authorize: func(context.Context) error { panic("idp unavailable") },
			Audit:     func(_ context.Context, ev LiveAdminIntrospectionAuditEvent) { got = ev },
		})
		admin := liveUserCtx("a-1", "admin")
		wantLiveGET(t, app, DefaultLiveAdminIntrospectionPath, admin, http.StatusForbidden)
		wantFalsef(t, got.Allowed || got.Reason != "authorization_unavailable", "audit = %+v", got)
		wantFalse(t, toolListedFor(app, admin, LiveAdminIntrospectionToolName), "SECURITY: tool listed despite panicking authorizer")
	})
	t.Run("permissive authorizer still checks identity, embed, decider, and admin scope", func(t *testing.T) {
		app := prodLiveApp(t, LiveAdminIntrospectionConfig{Authorize: func(context.Context) error { return nil }})
		u := liveUserCtx("u-1")
		for _, tc := range []struct {
			ctx  context.Context
			want int
		}{
			{context.Background(), http.StatusUnauthorized},
			{fembed.WithGrant(u, fembed.Grant{}), http.StatusForbidden},
			{access.WithDecider(u, denyAll), http.StatusForbidden},
			{access.WithHeldScopes(u, []string{"orders:read"}), http.StatusForbidden},
			{access.WithHeldScopes(u, []string{"role:admin"}), http.StatusOK},
		} {
			checkStatus(t, getLive(app, DefaultLiveAdminIntrospectionPath, tc.ctx), tc.want)
		}
	})
}

func TestLiveAdminIntrospectionAuthorizedDiscoveryAndUse(t *testing.T) {
	t.Setenv("GOFASTR_ENV", "production")
	app := NewApp(WithConfig(AppConfig{Name: "acme-live"}), WithMCP(), WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{}))
	app.RegisterPlugin(&stubPlugin{name: "metrics-plug"})
	app.RegisterBattery(&stubBattery{name: "cache-bat"})
	app.RegisterModule(&modStub{name: "billing", manifest: ModuleManifest{Version: "1.2.0", Description: "Billing module"}, init: noopInit})
	app.RegisterReadiness("db", func(context.Context) error { return nil })
	app.Router().Get("/ping", noopHTTP)
	mustInit(t, app)
	admin := liveUserCtx("sysadmin-1", "admin")
	scopedAdmin := access.WithHeldScopes(access.WithRoles(liveUserCtx("sysadmin-2"), []string{"admin"}), []string{"role:admin"})
	rec := wantLiveGET(t, app, DefaultLiveAdminIntrospectionPath, admin, http.StatusOK)
	wantEq(t, rec.Header().Get("Cache-Control"), "no-store")
	wantEq(t, rec.Header().Get("X-Content-Type-Options"), "nosniff")
	disc := decodeJSON[liveDiscoveryDoc](t, rec)
	wantFalsef(t, disc.Surface != "live_admin_introspection" || !disc.ReadOnly || len(disc.Sections) == 0, "unexpected discovery payload: %+v", disc)
	wantFalsef(t, disc.Sections[0].Path == "", "HTTP discovery missing section path: %+v", disc.Sections[0])
	assertLiveHTTPSections(t, app, disc, scopedAdmin, admin)
	assertLiveMCPDiscoveryAndUse(t, app, admin, scopedAdmin)
}

func assertLiveHTTPSections(t *testing.T, app *App, disc liveDiscoveryDoc, scopedAdmin, admin context.Context) {
	t.Helper()
	for _, s := range disc.Sections {
		secRec := getLive(app, s.Path, scopedAdmin)
		if secRec.Code != http.StatusOK {
			t.Errorf("GET %s = %d (%s), want 200", s.Path, secRec.Code, secRec.Body.String())
			continue
		}
		var body map[string]any
		if err := json.Unmarshal(secRec.Body.Bytes(), &body); err != nil {
			t.Errorf("decode %s: %v", s.Path, err)
			continue
		}
		if s.Name == "runtime" {
			checkNoMapKey(t, body, "stacks")
			checkMapKey(t, body, "goroutine_leaks")
		}
	}
	unknown := getLive(app, DefaultLiveAdminIntrospectionPath+"/unknown", admin)
	checkStatus(t, unknown, http.StatusNotFound)
	if unknown.Code == http.StatusNotFound {
		assertLiveJSONErrorEnvelope(t, "unknown section", unknown, http.StatusNotFound)
	}
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		checkFalsef(t, doLiveIntrospectHTTP(app, method, DefaultLiveAdminIntrospectionPath+"/modules", admin).Code == http.StatusOK, "SECURITY: %s succeeded on read-only surface", method)
	}
}

func assertLiveMCPDiscoveryAndUse(t *testing.T, app *App, admin, scopedAdmin context.Context) {
	t.Helper()
	wantTruef(t, toolListedFor(app, admin, LiveAdminIntrospectionToolName), "authorized admin did not see %s", LiveAdminIntrospectionToolName)
	mcpDisc := callToolMap(t, app, admin, LiveAdminIntrospectionToolName, map[string]any{})
	wantAnyEq(t, mcpDisc["read_only"], true)
	wantNoMapKey(t, mcpDisc["sections"].([]map[string]any)[0], "path")
	wantErr(t, err2(app.toolLiveAdminIntrospect(admin, map[string]any{"section": "bogus"})), "unknown section must error")
	wantAnyEq(t, callLiveSection(t, app, scopedAdmin, "readiness")["ready"], true)
}

func TestLiveAdminIntrospectionCustomRoles(t *testing.T) {
	app := prodLiveApp(t, LiveAdminIntrospectionConfig{Roles: []string{"", "sysadmin"}})
	sysadmin := liveUserCtx("s-1", "sysadmin")
	for _, tc := range []struct {
		ctx  context.Context
		want int
	}{
		{liveUserCtx("e-1", ""), http.StatusForbidden},
		{liveUserCtx("a-1", "admin"), http.StatusForbidden},
		{access.WithHeldScopes(sysadmin, []string{"role:admin"}), http.StatusForbidden},
		{access.WithHeldScopes(sysadmin, []string{"role:sysadmin"}), http.StatusOK},
	} {
		checkStatus(t, getLive(app, DefaultLiveAdminIntrospectionPath, tc.ctx), tc.want)
	}
}

func TestLiveAdminIntrospectionExcludesDevAndMutatingControls(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_DEV_MCP", "1")
	t.Setenv("GOFASTR_DEV_MCP_EXPOSE", "1")
	app := prodLiveApp(t, LiveAdminIntrospectionConfig{}, WithMCP())
	listed := toolNames(t, app, liveAdminCtx())
	wantTruef(t, slices.Equal(listed, []string{LiveAdminIntrospectionToolName}), "SECURITY: exposed unexpected tools: %v", listed)
	for _, name := range []string{"contracts_verify", "contracts_fix", "contracts_list", "contracts_explain", "contracts_capabilities", "app_module_enable", "app_module_disable", "app_goroutine_leaks", "app_routes"} {
		checkFalsef(t, app.MCP.HasTool(name), "SECURITY: dev or mutating tool %q registered", name)
	}
}

func TestLiveAdminIntrospectionRedactsSensitiveData(t *testing.T) {
	t.Setenv("GOFASTR_ENV", "production")
	app := NewApp(WithConfig(AppConfig{Name: "acme postgres://dbuser:s3cr3tPass@db.internal:5432/app?token=tok_live_999\r\ninjected"}), WithVerboseReadiness(), WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{}))
	app.RegisterModule(&modStub{name: "billing", manifest: ModuleManifest{Version: "1.0", Description: "sync Authorization: Bearer eyJhbGci.secret.sig api_key=sk_live_12345"}, init: noopInit})
	app.RegisterReadiness("primary-db", func(context.Context) error { return errors.New("dial tcp: password=supersecret_db_pwd") })
	mustInit(t, app)
	admin := liveAdminCtx()
	leaks := []string{"s3cr3tPass", "tok_live_999", "eyJhbGci.secret.sig", "sk_live_12345", "supersecret_db_pwd", "\r\n"}
	for _, section := range []string{"runtime", "config", "modules", "readiness"} {
		rec := wantLiveGET(t, app, DefaultLiveAdminIntrospectionPath+"/"+section, admin, http.StatusOK)
		assertNoLeaks(t, "HTTP "+section, rec.Body.String(), leaks)
		assertNoLeaks(t, "MCP "+section, string(mustMarshalJSON(t, callLiveSection(t, app, admin, section))), leaks)
	}
	assertCustomLiveRedactors(t, admin)
}

func assertCustomLiveRedactors(t *testing.T, admin context.Context) {
	t.Helper()
	call := func(cfg LiveAdminIntrospectionConfig, opts ...AppOption) map[string]any {
		return callLiveSection(t, prodLiveApp(t, cfg, opts...), admin, "config")
	}
	m := call(LiveAdminIntrospectionConfig{Redact: func(string, map[string]any) map[string]any { panic("redactor boom") }}, WithConfig(AppConfig{Name: "acme-sensitive"}))
	wantFalsef(t, m["redacted"] != true || m["status"] != "redaction_failed", "panicking redactor: %#v", m)
	wantNoMapKey(t, m, "name")
	wantAnyEq(t, call(LiveAdminIntrospectionConfig{Redact: func(_ string, p map[string]any) map[string]any { p["name"] = "masked"; return p }}, WithConfig(AppConfig{Name: "acme-custom"}))["name"], "masked")
	nilMap := call(LiveAdminIntrospectionConfig{Redact: func(string, map[string]any) map[string]any { return nil }})
	wantFalsef(t, nilMap == nil || len(nilMap) != 0, "nil redactor = %#v", nilMap)
	wantAnyEq(t, call(LiveAdminIntrospectionConfig{Redact: func(string, map[string]any) map[string]any { return map[string]any{"bad": make(chan int)} }})["status"], "redaction_failed")
}

func TestLiveAdminIntrospectionAuditsToLogDBAndHook(t *testing.T) {
	t.Setenv("GOFASTR_ENV", "production")
	recLog, db := &liveAuditLogRecorder{}, sqltest.OpenMemory(t)
	var sink liveAuditSink
	app := NewApp(WithDB(db), WithLogger(slog.New(recLog)), WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{Audit: sink.record}))
	app.WithAuditLog(AuditConfig{Actor: func(ctx context.Context) string {
		if id := access.UserID(ctx); id != "" {
			return "audit:" + id
		}
		return ""
	}})
	mustInit(t, app)
	admin, member := liveUserCtx("admin-42", "admin"), liveUserCtx("member-7", "member")
	getLive(app, DefaultLiveAdminIntrospectionPath, context.Background())
	getLive(app, DefaultLiveAdminIntrospectionPath+"/config", admin)
	_ = callLiveErr(app, member, "config")
	wantTruef(t, toolListedFor(app, admin, LiveAdminIntrospectionToolName), "admin did not discover %s", LiveAdminIntrospectionToolName)
	mustf(t, callLiveErr(app, admin, "runtime"), "MCP runtime")
	wantErr(t, callLiveErr(app, admin, "bogus"), "MCP bogus section must fail")
	assertHookedLiveAuditEvents(t, sink.snapshot())
	assertLiveAuditDBRows(t, db)
	assertLiveAuditStructuredLogs(t, recLog.snapshot())
	assertLiveAuditEdgeHooks(t, admin, member)
}

func assertHookedLiveAuditEvents(t *testing.T, got []LiveAdminIntrospectionAuditEvent) {
	t.Helper()
	want := []LiveAdminIntrospectionAuditEvent{
		{Surface: "http", Action: "discover", ActorID: "", Allowed: false, Reason: "unauthenticated"},
		{Surface: "http", Action: "config", ActorID: "audit:admin-42", Allowed: true},
		{Surface: "mcp", Action: "call", ActorID: "audit:member-7", Allowed: false, Reason: "forbidden"},
		{Surface: "mcp", Action: "discover", ActorID: "audit:admin-42", Allowed: true},
		{Surface: "mcp", Action: "runtime", ActorID: "audit:admin-42", Allowed: true},
		{Surface: "mcp", Action: "invalid_args", ActorID: "audit:admin-42", Allowed: true, Reason: "invalid_args"},
	}
	wantEq(t, len(got), len(want))
	for i := range want {
		checkEq(t, got[i], want[i])
	}
}

func assertLiveAuditDBRows(t *testing.T, db *sql.DB) {
	t.Helper()
	wantEq(t, queryInt(t, db, `SELECT COUNT(*) FROM audit_log WHERE entity = 'live_introspection'`), 6)
	checkNotContains(t, privStr(t, db, `SELECT diff FROM audit_log WHERE entity = 'live_introspection' AND op = 'introspect_allow' LIMIT 1`), `"reason"`)
	checkContains(t, privStr(t, db, `SELECT diff FROM audit_log WHERE entity = 'live_introspection' AND op = 'introspect_deny' LIMIT 1`), `"reason"`)
}

func assertLiveAuditStructuredLogs(t *testing.T, logs []liveAuditLogRecord) {
	t.Helper()
	var sawAllow, sawDeny bool
	for _, entry := range logs {
		switch entry.msg {
		case "live admin introspection audit hook panicked":
			t.Fatalf("unexpected audit hook panic log: %+v", entry)
		case "live admin introspection access":
			checkEq(t, entry.level, slog.LevelInfo)
			if _, hasReason := entry.attrs["reason"]; hasReason && entry.attrs["action"] != "invalid_args" {
				t.Errorf("allow log unexpectedly carries reason: %+v", entry.attrs)
			}
			sawAllow = true
		case "live admin introspection denied":
			checkEq(t, entry.level, slog.LevelWarn)
			checkFalsef(t, entry.attrs["reason"] == "" || entry.attrs["reason"] == nil, "deny log missing reason: %+v", entry.attrs)
			sawDeny = true
		}
	}
	wantTruef(t, sawAllow && sawDeny, "expected both allow and deny audit logs, got sawAllow=%v sawDeny=%v", sawAllow, sawDeny)
}

func assertLiveAuditEdgeHooks(t *testing.T, admin, member context.Context) {
	t.Helper()
	nilHookLog, panicLog := &liveAuditLogRecorder{}, &liveAuditLogRecorder{}
	wantLiveGET(t, prodLiveApp(t, LiveAdminIntrospectionConfig{}, WithLogger(slog.New(nilHookLog))), DefaultLiveAdminIntrospectionPath, admin, http.StatusOK)
	for _, entry := range nilHookLog.snapshot() {
		wantFalsef(t, entry.msg == "live admin introspection audit hook panicked", "nil audit hook logged a panic: %+v", entry)
	}
	panicAuditApp := prodLiveApp(t, LiveAdminIntrospectionConfig{Audit: func(context.Context, LiveAdminIntrospectionAuditEvent) { panic("audit sink down") }}, WithLogger(slog.New(panicLog)))
	wantLiveGET(t, panicAuditApp, DefaultLiveAdminIntrospectionPath, member, http.StatusForbidden)
	wantLiveGET(t, panicAuditApp, DefaultLiveAdminIntrospectionPath, admin, http.StatusOK)
	wantTruef(t, slices.ContainsFunc(panicLog.snapshot(), func(e liveAuditLogRecord) bool {
		return e.msg == "live admin introspection audit hook panicked" && e.attrs["panic"] == "audit sink down"
	}), "expected panicking audit hook log, got %+v", panicLog.snapshot())
}

func TestLiveAdminIntrospectionDisableHTTPAndListingHints(t *testing.T) {
	warnLog := &liveAuditLogRecorder{}
	app := prodLiveApp(t, LiveAdminIntrospectionConfig{DisableHTTP: true}, WithLogger(slog.New(warnLog)))
	wantTruef(t, slices.ContainsFunc(warnLog.snapshot(), func(e liveAuditLogRecord) bool { return strings.Contains(e.msg, "DisableHTTP") }), "expected DisableHTTP startup warning")
	admin := liveAdminCtx()
	wantLiveGET(t, app, DefaultLiveAdminIntrospectionPath, admin, http.StatusNotFound)
	tools := mustVal(app.MCP.ListToolsFor(admin))(t)
	wantFalsef(t, len(tools) != 1 || tools[0].Name != LiveAdminIntrospectionToolName, "tools = %v", tools)
	wantEq(t, hintString(tools[0].Annotations), "readOnly=true destructive=false idempotent=true openWorld=false")
}

func TestLiveAdminIntrospectionRedactionHelpers(t *testing.T) {
	in := map[string]any{
		"password":      "hunter2",
		"client_secret": "cs_999",
		"nested": map[string]any{
			"apiKey": "ak_secret",
			"note":   "Bearer tok_abc Basic dXNlcjpwYXNz token=secret123 -----BEGIN PRIVATE KEY-----\nMIIE\n-----END PRIVATE KEY-----", // not-a-secret: synthetic redaction test fixture
		},
		"items": []any{
			"pwd=mysecret",
			`{"password":"json_secret","api_key":"json_key"}`,                                                          // not-a-secret: synthetic redaction test fixture
			`'token': 'quoted_tok' password="spaced_val secret_tail" host=db password='single_val pass_tail' user=app`, // not-a-secret: synthetic redaction test fixture
			`refresh_token=rt_live_111 password_hash=ph_live_222 password=[REDACTED]tail_secret`,                       // not-a-secret: synthetic redaction test fixture
			`Cookie: session=only_one`,                       // not-a-secret: synthetic redaction test fixture
			`Cookie: theme=dark; session=sess_live_123`,      // not-a-secret: synthetic redaction test fixture
			`Set-Cookie: sid=set_live_456; Path=/; HttpOnly`, // not-a-secret: synthetic redaction test fixture
			"before\r\nafter",
			map[string]any{"session_key": "sess_123"},
		},
	}
	out := redactDiagnosticMap(in)
	scrubbed := out["items"].([]any)[7].(string)
	wantFalsef(t, strings.ContainsAny(scrubbed, "\r\n"), "control bytes survived: %q", scrubbed)
	assertNoLeaks(t, "redactDiagnosticMap", string(mustMarshalJSON(t, out)), []string{
		"hunter2", "cs_999", "ak_secret", "tok_abc", "dXNlcjpwYXNz", "secret123", "MIIE",
		"mysecret", "json_secret", "json_key", "quoted_tok", "spaced_val", "secret_tail", "single_val", "pass_tail",
		"rt_live_111", "ph_live_222", "tail_secret", "only_one", "sess_live_123", "set_live_456", "sess_123",
	})
}

func TestLiveAdminIntrospectionDecodedControlBytesAndMultiCookie(t *testing.T) {
	t.Setenv("GOFASTR_ENV", "production")
	app := NewApp(WithConfig(AppConfig{Name: "before\r\nafter"}), WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{}))
	app.RegisterModule(&modStub{
		name:     "web",
		manifest: ModuleManifest{Version: "1.0", Description: "Cookie: theme=dark; session=sess_live_987 password=\"spaced pass\""}, // not-a-secret: synthetic redaction test fixture
		init:     noopInit,
	})
	mustInit(t, app)
	admin := liveAdminCtx()
	cfgRec := wantLiveGET(t, app, DefaultLiveAdminIntrospectionPath+"/config", admin, http.StatusOK)
	checkFalsef(t, strings.ContainsAny(decodeJSON[struct{ Name string }](t, cfgRec).Name, "\r\n"), "HTTP config retained control bytes")
	checkFalsef(t, strings.ContainsAny(callLiveSection(t, app, admin, "config")["name"].(string), "\r\n"), "MCP config retained control bytes")
	rec := wantLiveGET(t, app, DefaultLiveAdminIntrospectionPath+"/modules", admin, http.StatusOK)
	httpDesc := decodeJSON[struct {
		Modules []struct{ Description string }
	}](t, rec).Modules[0].Description
	mcpDesc := callLiveSection(t, app, admin, "modules")["modules"].([]map[string]any)[0]["description"].(string)
	for label, desc := range map[string]string{"HTTP": httpDesc, "MCP": mcpDesc} {
		checkFalsef(t, strings.ContainsAny(desc, "\r\n"), "SECURITY: %s description retained control bytes: %q", label, desc)
		assertNoLeaks(t, label, desc, []string{"sess_live_987", "spaced", "pass"})
	}
}

func TestLiveAdminIntrospectionDeciderPanicAuditsAuthorizationUnavailable(t *testing.T) {
	var sink liveAuditSink
	app := prodLiveApp(t, LiveAdminIntrospectionConfig{Audit: sink.record})
	panicking := access.WithDecider(liveAdminCtx(), func(context.Context, []string, access.Permission, access.Ref) access.Decision {
		panic("decider store down")
	})
	wantLiveGET(t, app, DefaultLiveAdminIntrospectionPath, panicking, http.StatusForbidden)
	wantErr(t, callLiveErr(app, panicking, "config"), "MCP panicking decider must be refused")
	got := sink.snapshot()
	wantEq(t, len(got), 2)
	for _, ev := range got {
		checkFalsef(t, ev.Allowed || ev.Reason != "authorization_unavailable", "event = %+v", ev)
	}
}

func TestLiveAdminIntrospectionCollisionAndInitRetry(t *testing.T) {
	t.Run("dev entity collision fails InitPlugins instead of silently skipping", func(t *testing.T) {
		setDevEnv(t)
		app := NewApp(WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{}))
		app.devEntityMCPTools.Store(LiveAdminIntrospectionToolName, struct{}{})
		must(t, app.MCP.RegisterTool(LiveAdminIntrospectionToolName, "entity tool", nil, answerWith(nil, nil)))
		wantErrContains(t, app.InitPlugins(), "already registered")
	})
	t.Run("retry succeeds after earlier RegisterApp failure", func(t *testing.T) {
		t.Setenv("GOFASTR_ENV", "production")
		app := NewApp(
			WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{}),
			WithMCPApp(mcp.AppConfig{Name: "widget", Description: "Widget", ResourceURI: "ui://widget/app", HTML: "<p>hi</p>", Handler: noopTool}),
		)
		must(t, app.MCP.RegisterTool("widget", "conflict", nil, answerWith(nil, nil)))
		wantErr(t, app.InitPlugins(), "first InitPlugins must fail on widget collision")
		app.MCP.UnregisterTool("widget")
		mustInit(t, app)
		wantTruef(t, app.MCP.HasTool(LiveAdminIntrospectionToolName), "%s missing after InitPlugins retry", LiveAdminIntrospectionToolName)
	})
}

func TestLiveAdminIntrospectionUnregisterNotificationNotAuditedAsDiscover(t *testing.T) {
	var sink liveAuditSink
	app := prodLiveApp(t, LiveAdminIntrospectionConfig{Audit: sink.record}, WithMCP())
	streamCtx, cancel := context.WithCancel(liveAdminCtx())
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/mcp", nil).WithContext(streamCtx)
	req.Header.Set("Accept", "text/event-stream")
	rec := &sseReadyRecorder{ResponseRecorder: httptest.NewRecorder(), ready: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		app.MCP.ServeSSE("/mcp").ServeHTTP(rec, req)
	}()
	<-rec.ready
	app.MCP.UnregisterTool(LiveAdminIntrospectionToolName)
	cancel()
	<-done
	wantEq(t, len(sink.snapshot()), 0, "UnregisterTool notification audit events")
}
