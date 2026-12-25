package uihost

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
)

func newPWAHost(name string, opts ...Option) *UIHost {
	a := app.NewApp(name)
	a.Register("/", htmlComp("<p>plain</p>"), nil)
	return New(a, opts...)
}

func newPWACfgHost(cfg PWAConfig, opts ...Option) *UIHost {
	return newPWAHost("x", append(opts, WithPWA(cfg))...)
}

func pwaGet(t *testing.T, ds *UIHost, path string) *httptest.ResponseRecorder {
	t.Helper()
	return get(ds, path)
}

func parsePWAManifest(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var m map[string]any
	mustUnmarshalJSON(t, raw, &m)
	return m
}

func pwaManifest(t *testing.T, ds *UIHost) map[string]any {
	t.Helper()
	w := pwaGet(t, ds, "/manifest.webmanifest")
	wantStatus(t, w, http.StatusOK)
	return parsePWAManifest(t, w.Body.Bytes())
}

func pwaSW(t *testing.T, ds *UIHost) string {
	t.Helper()
	sw, err := ds.PWAServiceWorkerJS("")
	wantNoErr(t, err)
	return sw
}

func pwaStaticSW(t *testing.T, ds *UIHost, base string, exp PWAStaticExport) string {
	t.Helper()
	sw, err := ds.PWAStaticServiceWorkerJS(base, exp)
	wantNoErr(t, err)
	return sw
}

func pwaSWPrecache(t *testing.T, sw string) []string {
	t.Helper()
	_, after, ok := strings.Cut(sw, "var PRECACHE = ")
	if !ok {
		t.Fatalf("no PRECACHE array in sw:\n%s", sw)
	}
	var precache []string
	mustUnmarshalJSON(t, []byte(after[:strings.Index(after, ";\n")]), &precache)
	return precache
}

func pwaPrecacheSet(t *testing.T, sw string) map[string]bool {
	t.Helper()
	got := map[string]bool{}
	for _, p := range pwaSWPrecache(t, sw) {
		got[p] = true
	}
	return got
}

func wantPrecacheHas(t *testing.T, set map[string]bool, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if !set[p] {
			t.Errorf("precache missing %s", p)
		}
	}
}

func wantPrecacheLacks(t *testing.T, set map[string]bool, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if set[p] {
			t.Errorf("precache must not include %s", p)
		}
	}
}

func pwaSWVar(t *testing.T, sw, name string) string {
	t.Helper()
	_, rest, ok := strings.Cut(sw, "var "+name+" = \"")
	if !ok {
		t.Fatalf("var %s not found in worker:\n%s", name, sw)
	}
	return rest[:strings.Index(rest, `"`)]
}

func pwaLiveWorker(t *testing.T, name string) string {
	t.Helper()
	return pwaSW(t, newPWAHost(name, WithPWA(PWAConfig{})))
}

var pwaStyleSeq atomic.Int64

func newPWAStyles(t *testing.T, n int) []*registry.Style {
	t.Helper()
	styles := make([]*registry.Style, n)
	for i := range styles {
		name := fmt.Sprintf("pwa-comp-%d", pwaStyleSeq.Add(1))
		styles[i] = registry.RegisterStyle(name, func(theme style.Theme) string {
			return style.NewComponentSheet(name, theme).Rule(".x").Set("color", "red").End().MustBuild()
		})
	}
	return styles
}

type offlineMarkerComp struct{}

func (offlineMarkerComp) Render() render.HTML {
	return html.Div(html.DivConfig{}, render.Text("custom-offline-marker"))
}

var pwaHexRe = regexp.MustCompile(`^[0-9a-f]+$`)

// --- Manifest, routes, and head tags ---

func TestPWARoutes404WithoutOption(t *testing.T) {
	ds := newPWAHost("x")
	for _, p := range []string{"/manifest.webmanifest", "/service-worker.js", "/__gofastr/pwa/register.js", "/__gofastr/pwa/offline"} {
		wantNot200(t, pwaGet(t, ds, p), p)
	}
}

func TestPWAManifestDefaults(t *testing.T) {
	wantMapValues(t, pwaManifest(t, newPWAHost("Meridian", WithPWA(PWAConfig{}))), map[string]any{
		"name": "Meridian", "start_url": "/", "scope": "/", "display": "standalone", "id": "/",
	})
}

func TestPWAManifestFull(t *testing.T) {
	ds := newPWACfgHost(PWAConfig{
		ID: "/app", Name: "Acme Tracker", ShortName: "Acme", Description: "Track the things",
		StartURL: "/app", Scope: "/app", Display: PWADisplayMinimalUI,
		ThemeColor: "#112233", BackgroundColor: "#ffffff",
		Icons: []PWAIcon{
			{Src: "/static/icon-192.png", Sizes: "192x192", Type: "image/png"},
			{Src: "/static/icon-maskable.png", Sizes: "512x512", Type: "image/png", Purpose: PWAIconPurposeMaskable},
		},
	})
	m := pwaManifest(t, ds)
	wantMapValues(t, m, map[string]any{
		"short_name": "Acme", "description": "Track the things", "display": "minimal-ui",
		"theme_color": "#112233", "background_color": "#ffffff",
	})
	icons, ok := m["icons"].([]any)
	if !ok || len(icons) != 2 {
		t.Fatalf("expected 2 icons, got %v", m["icons"])
	}
	wantEqual(t, icons[1].(map[string]any)["purpose"], any("maskable"), "second icon purpose")
	if _, has := icons[0].(map[string]any)["purpose"]; has {
		t.Errorf("empty purpose should be omitted: %v", icons[0])
	}
}

func TestPWAManifestEscapesJSON(t *testing.T) {
	name := `Acme "Co" </script>`
	ds := newPWACfgHost(PWAConfig{Name: name})
	wantEqual(t, pwaManifest(t, ds)["name"], any(name), "escaped name")
	wantAbsent(t, pwaGet(t, ds, "/manifest.webmanifest").Body.String(), "</script>")
}

func TestPWAManifestHeaders(t *testing.T) {
	w := pwaGet(t, newPWACfgHost(PWAConfig{}), "/manifest.webmanifest")
	wantHeaderContains(t, w, "Content-Type", "application/manifest+json")
	wantHeader(t, w, "Cache-Control", "no-cache")
}

func TestPWAHeadTags(t *testing.T) {
	wantContains(t, pwaGet(t, newPWACfgHost(PWAConfig{ThemeColor: "#123456"}), "/").Body.String(),
		`<link rel="manifest" href="/manifest.webmanifest">`,
		`src="/__gofastr/pwa/register.js"`,
		`<meta name="theme-color" content="#123456">`,
	)
}

func TestPWAGeneratorsNilSafeWithoutOption(t *testing.T) {
	ds := newPWAHost("x")
	wantEqual(t, ds.PWARegisterJS(""), "", "PWARegisterJS")
	wantEqual(t, ds.PWAOfflineHTML(), "", "PWAOfflineHTML")
	if _, err := ds.PWAManifestJSON(context.Background(), ""); err == nil {
		t.Errorf("PWAManifestJSON without WithPWA should error")
	}
	if _, err := ds.PWAServiceWorkerJS(""); err == nil {
		t.Errorf("PWAServiceWorkerJS without WithPWA should error")
	}
}

func TestPWANoHeadTagsWithoutOption(t *testing.T) {
	wantAbsent(t, pwaGet(t, newPWAHost("x"), "/").Body.String(), "manifest.webmanifest", "/__gofastr/pwa/")
}

// --- Service worker, precache filtering, offline screen, and cache versioning ---

func TestPWAServiceWorkerServed(t *testing.T) {
	w := pwaGet(t, newPWACfgHost(PWAConfig{}), "/service-worker.js")
	wantStatus(t, w, http.StatusOK)
	wantHeaderContains(t, w, "Content-Type", "javascript")
	wantHeader(t, w, "Cache-Control", "no-cache")
	wantContains(t, w.Body.String(), "gofastr-pwa-", "/__gofastr/pwa/offline")
	wantAbsent(t, w.Body.String(), "skipWaiting")
}

func TestPWAServiceWorkerPrecache(t *testing.T) {
	ds := newPWACfgHost(PWAConfig{
		Precache: []string{"/static/hero.png"},
		Icons:    []PWAIcon{{Src: "/static/icon-192.png", Sizes: "192x192", Type: "image/png"}},
	})
	wantContains(t, pwaGet(t, ds, "/service-worker.js").Body.String(),
		`"/__gofastr/runtime.js"`, `"/__gofastr/color-scheme.js"`, `"/__gofastr/app.css"`,
		`"/static/hero.png"`, `"/static/icon-192.png"`,
	)
}

func TestPWAServiceWorkerDeterministic(t *testing.T) {
	build := func(p ...string) string {
		return pwaGet(t, newPWACfgHost(PWAConfig{Precache: p}), "/service-worker.js").Body.String()
	}
	one, two := build("/static/a.png"), build("/static/a.png")
	wantEqual(t, one, two, "identical config worker")
	if pwaSWVar(t, one, "CACHE_NAME") == pwaSWVar(t, build("/static/b.png"), "CACHE_NAME") {
		t.Errorf("changed precache set must rotate cache version")
	}
}

func TestPWAFingerprintsServedFile(t *testing.T) {
	embedded := fstest.MapFS{"logo.svg": {Data: []byte("embedded")}}
	build := func(onDisk string) string {
		dir := t.TempDir()
		staticWriteFile(t, filepath.Join(dir, "logo.svg"), onDisk)
		ds := newPWACfgHost(PWAConfig{Precache: []string{"/logo.svg"}}, WithStaticDir(dir))
		ds.SetStaticFS(embedded)
		wantEqual(t, pwaGet(t, ds, "/logo.svg").Body.String(), onDisk, "served logo.svg")
		return pwaGet(t, ds, "/service-worker.js").Body.String()
	}
	if build("disk one") == build("disk two") {
		t.Error("changed served bytes kept the same service worker")
	}
}

func TestPWAPrecacheDropsSensitive(t *testing.T) {
	banned := []string{
		"/__gofastr/sse", "/__gofastr/session", "/__gofastr/action",
		"/api/users", "/auth/login", "https://evil.example/x.js", "//evil.example/x.js", "relative/no-slash",
	}
	ds := newPWACfgHost(PWAConfig{Precache: append(slices.Clone(banned), "/static/ok.png")})
	got := pwaPrecacheSet(t, pwaGet(t, ds, "/service-worker.js").Body.String())
	wantPrecacheHas(t, got, "/static/ok.png")
	wantPrecacheLacks(t, got, banned...)
}

func TestPWAPrecacheDecodesBeforeDeny(t *testing.T) {
	entries := []string{"/a%70i/me?v=1", "/%61uth/login", "/static/../api/users", "/api%2Fusers", "/static/%zz.png"}
	ds := newPWACfgHost(PWAConfig{Precache: append(slices.Clone(entries), "/static/ok%20file.png")})
	got := pwaPrecacheSet(t, pwaGet(t, ds, "/service-worker.js").Body.String())
	wantPrecacheLacks(t, got, entries...)
	wantPrecacheHas(t, got, "/static/ok%20file.png")
}

func TestPWAServiceWorkerDenyList(t *testing.T) {
	wantContains(t, pwaGet(t, newPWACfgHost(PWAConfig{}), "/service-worker.js").Body.String(),
		"/__gofastr/sse", "/__gofastr/session", "/__gofastr/action", "/api/", "/auth/",
	)
}

func TestPWARegisterScript(t *testing.T) {
	w := pwaGet(t, newPWACfgHost(PWAConfig{}), "/__gofastr/pwa/register.js")
	wantStatus(t, w, http.StatusOK)
	wantHeaderContains(t, w, "Content-Type", "javascript")
	wantContains(t, w.Body.String(), `var url = "/service-worker.js"`, "gofastr:pwa-update")
	wantAbsent(t, w.Body.String(), "skipWaiting")
}

func TestPWAOfflineDefault(t *testing.T) {
	w := pwaGet(t, newPWAHost("Meridian", WithPWA(PWAConfig{})), "/__gofastr/pwa/offline")
	wantStatus(t, w, http.StatusOK)
	wantHeaderContains(t, w, "Content-Type", "text/html")
	wantContains(t, strings.ToLower(w.Body.String()), "offline")
	wantContains(t, w.Body.String(), "/__gofastr/app.css")
}

func TestPWAOfflineCustomScreen(t *testing.T) {
	wantContains(t, pwaGet(t, newPWACfgHost(PWAConfig{OfflineScreen: offlineMarkerComp{}}), "/__gofastr/pwa/offline").Body.String(), "custom-offline-marker")
}

func TestPWAOfflineNoBundleCSS(t *testing.T) {
	registry.IsolateForTest(t)
	styles := newPWAStyles(t, 2)
	ds := newPWACfgHost(PWAConfig{OfflineScreen: fnComp(func(context.Context) render.HTML {
		out := render.HTML("<p>offline</p>")
		for _, st := range styles {
			out += st.WrapHTML(`<div class="x">x</div>`)
		}
		return out
	})})
	offline := ds.PWAOfflineHTML()
	wantAbsent(t, offline, "comp-bundle.css")
	wantContains(t, offline, "/__gofastr/comp/")
	for _, p := range pwaSWPrecache(t, pwaSW(t, ds)) {
		wantAbsent(t, p, "comp-bundle.css")
	}
}

func TestPWAPrecachesAssetsNotLinks(t *testing.T) {
	links := htmlComp(`<a href="/dashboard">Dashboard</a><area href="/account"><link rel="stylesheet" href="/x.css"><script src="/boot.js?a=1&amp;b=2"></script>`)
	got := pwaPrecacheSet(t, pwaSW(t, newPWACfgHost(PWAConfig{OfflineScreen: links})))
	wantPrecacheLacks(t, got, "/dashboard", "/account", "/boot.js?a=1&amp;b=2")
	wantPrecacheHas(t, got, "/x.css", "/boot.js?a=1&b=2")
}

func TestPWADenyCoversLocalePrefix(t *testing.T) {
	ds := newPWACfgHost(PWAConfig{Precache: []string{"/es/api/me?v=1", "/en/auth/session", "/es/__gofastr/sse", "/es/static/a.css"}})
	ds.SetPathLocales(i18n.PathLocales{Default: "en", Prefixed: []string{"es"}})
	sw := pwaSW(t, ds)
	got := pwaPrecacheSet(t, sw)
	wantPrecacheLacks(t, got, "/es/api/me?v=1", "/en/auth/session", "/es/__gofastr/sse")
	wantPrecacheHas(t, got, "/es/static/a.css")
	wantContains(t, sw, `"/es/api/"`)
}

func TestPWAServiceWorkerExactMatching(t *testing.T) {
	sw := pwaSW(t, newPWACfgHost(PWAConfig{}))
	wantAbsent(t, sw, "ignoreSearch")
	sawModule := false
	for _, p := range pwaSWPrecache(t, sw) {
		if strings.HasPrefix(p, "/__gofastr/runtime/") {
			sawModule = true
			wantContains(t, p, "?v=")
		}
	}
	wantEqual(t, sawModule, true, "split runtime modules precached")
}

func TestPWAServiceWorkerRewrapsPrecache(t *testing.T) {
	sw := pwaSW(t, newPWACfgHost(PWAConfig{}))
	wantAbsent(t, sw, "addAll")
	wantContains(t, sw, "cache.put", "new Response")
}

func TestPWAVersionTracksAssetBytes(t *testing.T) {
	build := func(iconBytes string) string {
		dir := t.TempDir()
		staticWriteFile(t, filepath.Join(dir, "icons", "icon-192.png"), iconBytes)
		return pwaSW(t, newPWACfgHost(PWAConfig{Icons: []PWAIcon{{Src: "/icons/icon-192.png", Sizes: "192x192", Type: "image/png"}}}, WithStaticDir(dir)))
	}
	if pwaSWVar(t, build("placeholder-png"), "CACHE_NAME") == pwaSWVar(t, build("real-branding-png"), "CACHE_NAME") {
		t.Errorf("changed asset bytes at same path must rotate cache version")
	}
}

func TestPWADenyPathsExtendDenyList(t *testing.T) {
	sw := pwaSW(t, newPWACfgHost(PWAConfig{DenyPaths: []string{"/v1"}, Precache: []string{"/v1/products", "/static/ok.png"}}))
	wantPrecacheLacks(t, pwaPrecacheSet(t, sw), "/v1/products")
	wantContains(t, sw, `"/v1"`, `"/v1/"`)
}

func TestPrecacheRefusesWidgetState(t *testing.T) {
	host := newPWAHost("widgets", WithPWA(PWAConfig{Precache: []string{
		"/core-ui/widget/counter/state", "/core-ui/widget/profile/chrome", "/core-ui/widget",
		"/core-ui/%77idget/cart/state", "/static/../core-ui/widget/alerts/chrome", "/core-ui/widget-icons.svg",
	}}))
	for _, entry := range pwaSWPrecache(t, pwaGet(t, host, "/service-worker.js").Body.String()) {
		if entry != "/core-ui/widget-icons.svg" && strings.Contains(entry, "/core-ui/") {
			t.Errorf("credentialed widget endpoint entered precache: %s", entry)
		}
	}
	wantEqual(t, pwaAllowedPrecache("/core-ui/widget-icons.svg", host.pwaDenyPaths(PWAConfig{})), true, "widget sibling asset allowed")
}

// --- Static export service workers, prefix isolation, and migration ---

func TestStaticServiceWorkerPrecachesWholeSite(t *testing.T) {
	ds := newPWACfgHost(PWAConfig{})
	exp := PWAStaticExport{
		Pages: []string{"/", "/docs", "/api/tokens"}, Assets: []string{"/static/hero.png"},
		OptionalAssets: []string{"/media/big-video.mp4"}, ContentHash: "content-hash-1",
	}
	sw := pwaStaticSW(t, ds, "", exp)
	wantContains(t, sw, `"/"`, `"/docs"`, `"/static/hero.png"`, `"/__gofastr/runtime.js"`, "/__gofastr/pwa/offline")
	wantAbsent(t, sw, "/api/tokens", "skipWaiting", "ignoreSearch")
	exp.ContentHash = "content-hash-2"
	if pwaSWVar(t, sw, "CACHE_NAME") == pwaSWVar(t, pwaStaticSW(t, ds, "", exp), "CACHE_NAME") {
		t.Error("content change must rotate cache version")
	}
}

func TestStaticServiceWorkerHonorsBasePath(t *testing.T) {
	wantContains(t, pwaStaticSW(t, newPWACfgHost(PWAConfig{}), "/sub", PWAStaticExport{Pages: []string{"/docs"}, ContentHash: "h"}), `"/sub/docs"`)
}

func TestStaticServiceWorkerRequiresPWA(t *testing.T) {
	if _, err := newPWAHost("x").PWAStaticServiceWorkerJS("", PWAStaticExport{ContentHash: "h"}); err == nil {
		t.Fatal("expected error without WithPWA")
	}
}

func TestStaticServiceWorkerReviewContracts(t *testing.T) {
	ds := newPWACfgHost(PWAConfig{})
	sw := pwaStaticSW(t, ds, "", PWAStaticExport{Pages: []string{"/"}, OptionalAssets: []string{"/media/huge.mp4"}, ContentHash: "h"})
	wantContains(t, sw, `/__gofastr/comp/`, `.css?v=`, `"/media/huge.mp4"`, "PRECACHE_OPT", `.catch(function () {})`, "matchPage", `pathname + "/"`)

	livePrefix, staticPrefix := pwaSWVar(t, pwaSW(t, ds), "CACHE_PREFIX"), pwaSWVar(t, sw, "CACHE_PREFIX")
	if strings.HasPrefix(staticPrefix, livePrefix) || strings.HasPrefix(livePrefix, staticPrefix) {
		t.Errorf("live (%q) and static (%q) cache prefixes overlap", livePrefix, staticPrefix)
	}
	if pwaSWVar(t, pwaStaticSW(t, ds, "/docs", PWAStaticExport{Pages: []string{"/"}, ContentHash: "h"}), "CACHE_PREFIX") == staticPrefix {
		t.Errorf("static exports at different basePaths must not share a cache prefix")
	}
}

func TestPWAPrefixNotPrefixOfSibling(t *testing.T) {
	acme, acmeDocs := pwaLiveWorker(t, "Acme"), pwaLiveWorker(t, "Acme Docs")
	for _, p := range [][2]string{{acme, acmeDocs}, {acmeDocs, acme}} {
		if del, other := pwaSWVar(t, p[0], "CACHE_PREFIX"), pwaSWVar(t, p[1], "CACHE_NAME"); strings.HasPrefix(other, del) {
			t.Errorf("delete-prefix %q prefixes sibling cache %q", del, other)
		}
	}
}

func TestPWAStaticPrefixNotPrefixOfSibling(t *testing.T) {
	ds := newPWAHost("Acme", WithPWA(PWAConfig{}))
	sws := map[string]string{}
	for _, base := range []string{"/gofastr", "/gofastr-docs", "/a/b", "/ab"} {
		sws[base] = pwaStaticSW(t, ds, base, PWAStaticExport{Pages: []string{"/"}, ContentHash: "h"})
	}
	for aPath, aSW := range sws {
		del := pwaSWVar(t, aSW, "CACHE_PREFIX")
		for bPath, bSW := range sws {
			if aPath != bPath && strings.HasPrefix(pwaSWVar(t, bSW, "CACHE_NAME"), del) {
				t.Errorf("static %q delete-prefix %q prefixes %q cache", aPath, del, bPath)
			}
		}
	}
}

func TestPWAMigrationReapsOnlyOwnOldCache(t *testing.T) {
	sw := pwaLiveWorker(t, "Acme")
	oldPrefix, wantOld := pwaSWVar(t, sw, "OLD_PREFIX"), "gofastr-pwa-acme-"
	wantEqual(t, oldPrefix, wantOld, "OLD_PREFIX")
	wantContains(t, sw, "/^[0-9a-f]+$/", "OLD_PREFIX.length")

	migrate := func(name string) bool {
		return strings.HasPrefix(name, oldPrefix) && pwaHexRe.MatchString(name[len(oldPrefix):])
	}
	wantEqual(t, migrate(pwaSWVar(t, sw, "CACHE_NAME")), false, "migrate newCache")
	wantEqual(t, migrate(wantOld+strings.Repeat("a", 12)), true, "migrate ownOld")
	wantEqual(t, migrate("gofastr-pwa-acme-docs-"+strings.Repeat("f", 12)), false, "migrate siblingOld")
	wantContains(t, pwaStaticSW(t, newPWAHost("Acme", WithPWA(PWAConfig{})), "/gofastr", PWAStaticExport{Pages: []string{"/"}, ContentHash: "h"}), "/^[0-9a-f]+$/", "OLD_PREFIX.length")
}

// --- Locale manifests ---

func localePWAHost(cfg PWAConfig) *UIHost {
	ds := newPWACfgHost(cfg)
	ds.SetPathLocales(i18n.PathLocales{Default: "en", Prefixed: []string{"es"}})
	return ds
}

func TestPWAManifestPerLocale(t *testing.T) {
	ds := localePWAHost(PWAConfig{StartURL: "/app"})
	set, _ := ds.PathLocales()
	manifest := func(tag string) map[string]any {
		w := getWithLocale(ds, "/manifest.webmanifest", set, tag)
		wantStatus(t, w, http.StatusOK)
		return parsePWAManifest(t, w.Body.Bytes())
	}
	wantMapValues(t, manifest("es"), map[string]any{"start_url": "/es/app", "id": "/app", "scope": "/"})
	wantEqual(t, manifest("en")["start_url"], any("/app"), "en start_url")
	wantContains(t, getWithLocale(ds, "/", set, "es").Body.String(), `<link rel="manifest" href="/es/manifest.webmanifest">`)
	wantContains(t, getWithLocale(ds, "/", set, "en").Body.String(), `<link rel="manifest" href="/manifest.webmanifest">`)
	wantPrecacheHas(t, pwaPrecacheSet(t, pwaSW(t, ds)), "/manifest.webmanifest", "/es/manifest.webmanifest")
}

func TestPWAStartURLLocaleEdges(t *testing.T) {
	for start, want := range map[string]string{"/": "/es", "https://x.example/home": "https://x.example/home", "/es/app": "/es/app"} {
		ds := localePWAHost(PWAConfig{StartURL: start})
		set, _ := ds.PathLocales()
		body, err := ds.PWAManifestJSON(i18n.WithPathLocale(context.Background(), set, "es"), "")
		wantNoErr(t, err)
		wantEqual(t, parsePWAManifest(t, body)["start_url"], any(want), "StartURL "+start)
	}
}
