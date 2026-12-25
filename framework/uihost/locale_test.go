package uihost

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
)

var cacheLoadingWord = i18n.Define("uihost_test.loading", "Waiting")

func esPrefixLang(path string) string {
	if strings.HasPrefix(path, "/es/") {
		return "es"
	}
	return ""
}

func serveNotFoundBody(ds *UIHost, req *http.Request, path string) string {
	rec := httptest.NewRecorder()
	ds.serveNotFound(rec, req, path)
	return rec.Body.String()
}

func noDefaultTranslator(t *testing.T) {
	prev := i18n.Default()
	i18n.SetDefault(nil)
	t.Cleanup(func() { i18n.SetDefault(prev) })
}

func loadingHost(show func(ctx context.Context) render.HTML, opts ...Option) *UIHost {
	a := app.NewApp("loading-cache")
	a.RegisterScreen(app.NewScreen("/r", htmlComp("<p>r</p>")).
		WithLoading(&app.Loading{Show: app.NewContextComponent(show)}), nil)
	return New(a, opts...)
}

func saysWaiting(ctx context.Context) render.HTML {
	return "<i>" + render.Text(cacheLoadingWord.Text(ctx)) + "</i>"
}

func spanishTranslator() *i18n.Translator {
	cat := i18n.NewMapCatalog()
	cat.Set("es", cacheLoadingWord.Key(), i18n.Message{Text: "Esperando"})
	return i18n.NewTranslator(cat, "en")
}

func readerCtx(tr *i18n.Translator, tag string) context.Context {
	ctx := i18n.WithContext(context.Background(), i18n.Locale{Tag: tag})
	if tr != nil {
		ctx = i18n.WithTranslator(ctx, tr)
	}
	return ctx
}

func frenchRequest(path string, tr map[i18n.Phrase]string) *http.Request {
	cat := i18n.NewMapCatalog()
	for p, text := range tr {
		cat.Set("fr", p.Key(), i18n.Message{Text: text})
	}
	ctx := readerCtx(i18n.NewTranslator(cat, "en"), "fr")
	return httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx)
}

func notFoundBody(ds *UIHost, path string) string {
	return serveNotFoundBody(ds, httptest.NewRequest(http.MethodGet, path, nil), path)
}

func TestEffectiveLangResolvesConfig(t *testing.T) {
	wantEqual(t, New(app.NewApp("x")).EffectiveLang(), "en", "default lang")
	wantEqual(t, New(app.NewApp("x").WithLang("de")).EffectiveLang(), "de", "app lang")
	wantEqual(t, New(app.NewApp("x").WithLang("de"), WithLang("ja")).EffectiveLang(), "ja", "host override")
}

func TestServeNotFoundUsesConfiguredLang(t *testing.T) {
	wantContains(t, notFoundBody(New(app.NewApp("x"), WithLang("es")), "/nope"), `<html dir="ltr" lang="es">`)
}

func TestLangForPrecedence(t *testing.T) {
	bg := context.Background()
	ds := New(app.NewApp("x").WithLang("en"), WithLangFunc(esPrefixLang))
	wantEqual(t, ds.LangFor(bg, "/es/docs"), "es", "host WithLangFunc")
	wantEqual(t, ds.LangFor(bg, "/docs"), "en", "empty fallback")

	always := New(app.NewApp("x").WithLang("en"), WithLangFunc(func(string) string { return "fr" }))
	wantEqual(t, always.LangFor(bg, ""), "en", "pathless skips LangFunc")
	wantEqual(t, always.LangFor(bg, "/x"), "fr", "real path uses LangFunc")

	fromApp := New(app.NewApp("x").WithLang("en").WithLangFunc(esPrefixLang))
	wantEqual(t, fromApp.LangFor(bg, "/es/docs"), "es", "app LangFunc")

	hostDeclines := New(app.NewApp("x").WithLang("en").WithLangFunc(func(string) string { return "pt" }),
		WithLangFunc(func(string) string { return "" }))
	wantEqual(t, hostDeclines.LangFor(bg, "/x"), "pt", "host decline falls through to app")

	hostWins := New(app.NewApp("x").WithLangFunc(func(string) string { return "de" }),
		WithLangFunc(func(string) string { return "ja" }))
	wantEqual(t, hostWins.LangFor(bg, "/x"), "ja", "host overrides app")

	unset := New(app.NewApp("x").WithLang("de"))
	wantEqual(t, unset.LangFor(bg, "/anything"), "de", "no LangFunc uses EffectiveLang")

	ar := i18n.WithContext(bg, i18n.Locale{Tag: "ar"})
	wantEqual(t, unset.LangFor(ar, "/anything"), "ar", "negotiated locale")
	wantEqual(t, hostWins.LangFor(ar, "/x"), "ja", "route rule beats negotiated")
	wantContains(t, unset.documentShell(ar, "/x", "t", ""), `<html dir="rtl" lang="ar">`)
}

func TestServeNotFoundUsesPerRouteLang(t *testing.T) {
	ds := New(app.NewApp("x"), WithLangFunc(esPrefixLang))
	wantContains(t, notFoundBody(ds, "/es/nope"), `<html dir="ltr" lang="es">`)
	wantContains(t, notFoundBody(ds, "/nope"), `<html dir="ltr" lang="en">`)
}

func TestShellLangIsAttributeEscaped(t *testing.T) {
	ds := New(app.NewApp("x"), WithLangFunc(func(string) string { return `en"><script>alert(1)</script>` }))
	wantAbsent(t, notFoundBody(ds, "/nope"), "<script>")
}

func TestPWAOfflineLangMatchesBody(t *testing.T) {
	ds := New(app.NewApp("x"), WithLang("pt"), WithPWA(PWAConfig{Name: "PWA"}))
	wantContains(t, ds.PWAOfflineHTML(), `<html dir="ltr" lang="en">`)

	ds = New(app.NewApp("x"), WithLang("pt"), WithPWA(PWAConfig{Name: "PWA", OfflineScreen: htmlComp("<div>custom-offline-marker</div>")}))
	wantContains(t, ds.PWAOfflineHTML(), `<html dir="ltr" lang="pt">`)
}

func TestLocaleCachesBoundedByCatalog(t *testing.T) {
	noDefaultTranslator(t)
	tr := spanishTranslator()
	ds := loadingHost(saysWaiting)
	_, esHash := ds.manifestJS(readerCtx(tr, "es"))
	for _, tag := range []string{"es-mx", "zz-a", "zz-b", "x-attacker-1", "", "en"} {
		_, h := ds.manifestJS(readerCtx(tr, tag))
		if tag == "es-mx" {
			wantEqual(t, h, esHash, "es-mx manifest hash")
		}
		ds.buildRouteScript(readerCtx(tr, tag))
	}
	wantEqual(t, strings.Join(slices.Sorted(maps.Keys(ds.manifests.m)), ","), "en,es", "manifests keys")
	wantEqual(t, strings.Join(slices.Sorted(maps.Keys(ds.routeScripts.m)), ","), "en,es", "routeScripts keys")
	wantContains(t, ds.buildRouteScript(readerCtx(tr, "es")), "Esperando")
}

func TestNoTranslatorOneManifest(t *testing.T) {
	noDefaultTranslator(t)
	ds := loadingHost(func(ctx context.Context) render.HTML {
		if i18n.TranslatorFrom(ctx) != nil || i18n.FromContext(ctx).Tag != "" {
			return "LEAKED"
		}
		return "PLAIN"
	})
	_, first := ds.manifestJS(readerCtx(nil, "es"))
	for _, tag := range []string{"fr", "zz", ""} {
		_, h := ds.manifestJS(readerCtx(nil, tag))
		wantEqual(t, h, first, "manifest hash for "+tag)
	}
	keys := slices.Collect(maps.Keys(ds.manifests.m))
	if len(keys) != 1 || keys[0] != "" {
		t.Errorf("manifest keys = %q, want [\"\"]", keys)
	}
	body, _ := ds.manifestJS(context.Background())
	wantContains(t, body, "PLAIN")
}

func TestManifestServesBodyByHash(t *testing.T) {
	noDefaultTranslator(t)
	tr := spanishTranslator()
	_, esHash := loadingHost(saysWaiting).manifestJS(readerCtx(tr, "es"))
	ds := loadingHost(saysWaiting)
	fetch := func(v string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/__gofastr/manifest.js?v="+v, nil).WithContext(readerCtx(tr, "en"))
		w := httptest.NewRecorder()
		ds.handleManifestJS(w, r)
		return w
	}
	w := fetch(esHash)
	wantContains(t, w.Body.String(), "Esperando")
	wantHeaderContains(t, w, "Cache-Control", "immutable")

	w = fetch("0123456789ab")
	wantContains(t, w.Body.String(), "Waiting")
	wantHeader(t, w, "Cache-Control", "no-cache")
	wantEqual(t, len(ds.manifests.m), 2, "manifest count")
}

func TestWorkerPrecachesRequestLocales(t *testing.T) {
	noDefaultTranslator(t)
	tr := spanishTranslator()
	ds := loadingHost(saysWaiting, WithPWA(PWAConfig{}))
	_, esHash := ds.manifestJS(readerCtx(tr, "es"))
	w := httptest.NewRecorder()
	ds.handlePWAServiceWorker(w, httptest.NewRequest(http.MethodGet, "/sw.js", nil).WithContext(readerCtx(tr, "en")))
	wantContains(t, w.Body.String(), "/__gofastr/manifest.js?v="+esHash)
}

//go:noinline
func buildThatPanics() string { panic("build refused") }

func TestPerLocalePanicIsNotMemoized(t *testing.T) {
	var p perLocale[string]
	stack := func() (s string) {
		defer func() {
			if r := recover(); r != nil {
				s = string(debug.Stack())
			}
		}()
		p.get("en", buildThatPanics)
		return ""
	}
	for i := range 2 {
		s := stack()
		if s == "" {
			t.Fatalf("get %d: panic did not reach caller", i)
		}
		wantContains(t, s, "buildThatPanics")
	}
	calls := 0
	ok := func() string { calls++; return "v" }
	wantEqual(t, p.get("en", ok), "v", "get after panic")
	wantEqual(t, p.get("en", ok), "v", "memoized get")
	wantEqual(t, calls, 1, "build count")
}

func TestLocaleLinksEscapePath(t *testing.T) {
	set := i18n.PathLocales{Default: "en", Prefixed: []string{"es"}}
	var got []string
	for _, l := range localeLinks(set, "https://x.test", "/docs/a?b c") {
		got = append(got, l.Lang+" "+l.URL)
	}
	want := "en https://x.test/docs/a%3Fb%20c|es https://x.test/es/docs/a%3Fb%20c|x-default https://x.test/docs/a%3Fb%20c"
	wantEqual(t, strings.Join(got, "|"), want, "localeLinks")
}

func TestStrictLinkUnderLocalePrefix(t *testing.T) {
	ds := linkHost(t, strictSiteOptions, chromeFooter(
		footerLink{Label: "Español", Href: "/es/"},
		footerLink{Label: "Términos", Href: "/es/terms"},
	))
	ds.SetPathLocales(i18n.PathLocales{Default: "en", Prefixed: []string{"es"}})
	msg := bootCheckPanic(t, ds, nil)
	wantContains(t, msg, "/es/terms")
	wantAbsent(t, msg, `"/es/"`, "/es/ ")
}

func TestStaleMarkupReloadKeepsPrefix(t *testing.T) {
	set := i18n.PathLocales{Default: "en", Prefixed: []string{"es"}}
	r := httptest.NewRequest(http.MethodGet, "/a?x=1", nil)
	r = r.WithContext(i18n.WithPathLocale(r.Context(), set, "es"))

	w := httptest.NewRecorder()
	writeStaleMarkupReload(w, r, "/a", "")
	wantContains(t, w.Body.String(), `url='/es/a?x=1'`)

	w = httptest.NewRecorder()
	writeStaleMarkupReload(w, r, app.RoutePath("/k/a%2Fb"), "")
	wantContains(t, w.Body.String(), `url='/es/k/a%2Fb?x=1'`)
}

func TestRobotsRulesCoverPrefixes(t *testing.T) {
	ds := New(app.NewApp("x"), WithRobots(RobotsConfig{
		Allow:    []string{"/pricing"},
		Disallow: []string{"/app", "/__gofastr/"},
	}))
	ds.SetPathLocales(i18n.PathLocales{Default: "en", Prefixed: []string{"es", "fr"}})
	doc, _ := ds.RobotsTXT("")
	wantContains(t, doc,
		"Disallow: /app\n", "Disallow: /es/app\n", "Disallow: /fr/app\n",
		"Disallow: /es/__gofastr/\n", "Allow: /fr/pricing\n",
	)
	wantAbsent(t, doc, "/en/")
}

func TestBareErrorPagesInLocale(t *testing.T) {
	ds := New(app.NewApp("x"))
	tr := map[i18n.Phrase]string{
		pageNotFoundTitle:       "404 : page introuvable",
		pageNoRoute:             "Aucune route pour {{path}}.",
		pageBackHome:            "Retour à l'accueil",
		pageNotFoundDocTitle:    "Introuvable : {{app}}",
		pageErrorTitle:          "Une erreur est survenue",
		pageServerErrorTitle:    "500 : erreur serveur",
		pageServerErrorDocTitle: "Erreur serveur : {{app}}",
		problemRenderFailed:     "La page n'a pas pu s'afficher.",
	}

	nf := serveNotFoundBody(ds, frenchRequest("/nope", tr), "/nope")
	wantContains(t, nf, "<title>Introuvable : x</title>", "404 : page introuvable", "Aucune route pour <code>/nope</code>.", "Retour à l&#39;accueil")

	er := httptest.NewRecorder()
	ds.serveError(er, frenchRequest("/boom", tr), "/boom")
	wantContains(t, er.Body.String(), "Une erreur est survenue")

	se := httptest.NewRecorder()
	ds.serveServerError(se, frenchRequest("/boom", tr), "/boom")
	wantContains(t, se.Body.String(), "<title>Erreur serveur : x</title>", "500 : erreur serveur", "La page n&#39;a pas pu s&#39;afficher.")
}

func TestStaleMarkupNoticeInLocale(t *testing.T) {
	tr := map[i18n.Phrase]string{
		pageAppUpdated: "アプリが更新されました。",
		pageReloadPage: "ページを再読み込みしてください。",
	}
	w := httptest.NewRecorder()
	writeStaleMarkupReload(w, frenchRequest("/a", tr), "/a", "")
	wantContains(t, w.Body.String(), `<p role="alert">アプリが更新されました。 <a href="/a">ページを再読み込みしてください。</a></p>`)

	w = httptest.NewRecorder()
	writeStaleMarkupReload(w, frenchRequest("/a", tr), "//evil", "")
	wantEqual(t, w.Body.String(), `<p role="alert">アプリが更新されました。 ページを再読み込みしてください。</p>`, "bare body")
}
