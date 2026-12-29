package uihost

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	_ "github.com/DonaldMurillo/gofastr/framework/ui" // registers chrome sheets
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
)

// --- Shared micro-assertion & CSS/theme helpers ---

func mustNilErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mustCond(t *testing.T, ok bool, msg string) {
	t.Helper()
	if !ok {
		t.Fatal(msg)
	}
}

func wantCond(t *testing.T, ok bool, msg string) {
	t.Helper()
	if !ok {
		t.Error(msg)
	}
}

func mustDecodeJSON(t *testing.T, data []byte, dst any) {
	t.Helper()
	mustNilErr(t, json.Unmarshal(data, dst))
}

var nameSeq atomic.Int64

func uniqueName(prefix string) string { return fmt.Sprintf("%s-%d", prefix, nameSeq.Add(1)) }

type innerSpan struct{ body string }

func (i *innerSpan) Render() render.HTML {
	return render.HTML(`<section class="x">` + i.body + `</section>`)
}

type homeWithStyles struct{ styles []*registry.Style }

func (h *homeWithStyles) Render() render.HTML {
	var out strings.Builder
	for _, s := range h.styles {
		out.WriteString(string(s.Render(&innerSpan{body: "x"})))
	}
	return render.HTML(out.String())
}

func registerTestStyle(t *testing.T, prefix string, opts ...registry.Option) *registry.Style {
	t.Helper()
	name := uniqueName(prefix)
	return registry.RegisterStyle(name, func(th style.Theme) string {
		return style.NewComponentSheet(name, th).Rule(".x").Set("color", "{colors.primary}").End().MustBuild()
	}, opts...)
}

func newTestUIHostFor(s *registry.Style) *UIHost { return newTestUIHostForMany(s) }

func newTestUIHostForMany(ss ...*registry.Style) *UIHost {
	a := app.NewApp("Test App")
	a.SetDefaultLayout(chromeTestLayout("main", &testHeaderComp{}, nil, &testFooterComp{}))
	a.RegisterScreen(app.NewScreen("/", &homeWithStyles{styles: ss}).WithTitle("Home"), nil)
	return New(a)
}

func pageBody(t *testing.T, ds *UIHost, path string) string {
	t.Helper()
	return getOK(t, ds, path)
}

func linkedPageBody(t *testing.T, ds *UIHost, path string) string {
	t.Helper()
	WithNoInlineFirstPaint()(ds)
	return getOK(t, ds, path)
}

func blocksOn(head, name string) bool {
	q := regexp.QuoteMeta(name)
	return regexp.MustCompile(`rel="stylesheet"[^>]*[/=,]`+q+`[.&,"]`).MatchString(head) ||
		regexp.MustCompile(`<style data-cui-bundle="(?:[^"]*,)?`+q+`[,"]`).MatchString(head)
}

func brandTheme(hex string) style.Theme {
	t := style.DefaultTheme()
	t.Colors.Primary = style.Color{Name: "primary", Value: hex}
	return t
}

func hostWithTheme(t *testing.T, th style.Theme) *UIHost {
	t.Helper()
	return New(app.NewApp("variant-test").WithTheme(th))
}

func getAppCSS(t *testing.T, ds *UIHost, query string) *httptest.ResponseRecorder {
	t.Helper()
	u := "/__gofastr/app.css"
	if query != "" {
		u += "?" + query
	}
	rec := httptest.NewRecorder()
	ds.handleAppCSS(rec, httptest.NewRequest(http.MethodGet, u, nil))
	return rec
}

// --- Contributed styles (app.css) ---

func TestAppCSSServesContributedStyles(t *testing.T) {
	style.ResetRegistryForTest()
	t.Cleanup(style.ResetRegistryForTest)
	style.Contribute(func(ss *style.StyleSheet) { ss.Rule(".contrib-hero").Set("padding", "{spacing.lg}").End() })
	wantContains(t, get(newTestUIHost(), "/__gofastr/app.css").Body.String(), ".contrib-hero", "var(--spacing-lg)")
}

func TestContributedCSSAfterCustomCSS(t *testing.T) {
	style.ResetRegistryForTest()
	t.Cleanup(style.ResetRegistryForTest)
	style.Contribute(func(ss *style.StyleSheet) { ss.Rule(".order-probe").Set("color", "{colors.primary}").End() })
	ds := newTestUIHost()
	WithCustomCSS(".order-probe { color: red; }")(ds)
	body := ds.AppCSS()
	custom := strings.Index(body, ".order-probe { color: red; }")
	contributed := strings.Index(body, ".order-probe {\n  color: var(--color-primary);\n}")
	mustCond(t, custom != -1 && contributed != -1, "app.css missing custom or contributed rule")
	wantCond(t, contributed >= custom, "contributed rule emitted before customCSS")
}

// --- Built-in CSS floor & resets ---

func TestBuiltinCSSStylesSignalFlash(t *testing.T) {
	css := frameworkBuiltinCSS
	block := regexp.MustCompile(`@media \(prefers-reduced-motion: no-preference\) \{\s*\.cui-flash \{[^}]*animation:[^}]*\}`).FindString(css)
	mustCond(t, block != "", "missing .cui-flash animation inside prefers-reduced-motion: no-preference")
	wantContains(t, block, "var(--duration-", "var(--easing-")
	kf := regexp.MustCompile(`@keyframes cui-flash \{[^@]*\}\s*\}`).FindString(css)
	mustCond(t, kf != "", "missing @keyframes cui-flash")
	wantContains(t, kf, "var(--color-primary")
	wantCond(t, !regexp.MustCompile(`(?m)^\.cui-flash`).MatchString(css), ".cui-flash styled outside reduced-motion guard")
}

func TestBuiltinCSSHidesHiddenAttribute(t *testing.T) {
	wantContains(t, frameworkResetCSS, `[hidden]:not([hidden="until-found" i]) { display: none !important; }`)
}

func TestBuiltinCSSLeavesUntilFoundToTheBrowser(t *testing.T) {
	for _, line := range strings.Split(frameworkResetCSS, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "[hidden]") && strings.Contains(line, "display: none") {
			wantContains(t, line, `:not([hidden="until-found" i])`)
		}
	}
}

func TestHostedSafeAreaViewport(t *testing.T) {
	wantContains(t, getOK(t, newTestUIHost(), "/"), `content="width=device-width, initial-scale=1.0, viewport-fit=cover" name="viewport"`)
}

func TestHostSkipLinkHasSafeArea(t *testing.T) {
	_, focus, _ := strings.Cut(frameworkBuiltinCSS, ".skip-link:focus {")
	decl, _, _ := strings.Cut(focus, "}")
	wantContains(t, decl,
		"inset-block-start: calc(var(--spacing-md, 8px) + var(--fui-safe-block-start))",
		"inset-inline-start: calc(var(--spacing-md, 8px) + var(--fui-safe-inline-start))",
	)
}

func TestBuiltinCSSHidesWithClipPath(t *testing.T) {
	css := frameworkBuiltinCSS + frameworkPageLoadingCSS + frameworkProgressStripCSS + frameworkDimCSS
	wantEqual(t, regexp.MustCompile(`(^|[^-])clip\s*:[^;]*`).FindString(css), "", "deprecated clip property")
	wantCond(t, strings.Count(css, "clip-path: inset(50%)") >= 2, "visually-hidden and skip-link must use clip-path: inset(50%)")
}

func TestBuiltinCSSStylesLeafKbd(t *testing.T) {
	wantContains(t, frameworkBuiltinCSS, ":where(kbd:not(:has(kbd)))")
}

func TestBuiltinCSSHidesManualPopoverBackdrop(t *testing.T) {
	wantContains(t, frameworkBuiltinCSS, `:where([popover="manual"])::backdrop { display: none; }`)
}

// --- Component CSS registry & bundling ---

func TestCSSLoadOrder_AppCSSWinsOverComponentCSS(t *testing.T) {
	registry.IsolateForTest(t)
	body := linkedPageBody(t, newTestUIHostFor(registerTestStyle(t, "order")), "/")
	appIdx, compIdx := strings.Index(body, `href="/__gofastr/app.css?v=`), strings.Index(body, "/__gofastr/comp/")
	if compIdx == -1 {
		compIdx = strings.Index(body, "/__gofastr/comp-bundle.css")
	}
	mustCond(t, appIdx != -1 && compIdx != -1, "missing app.css or component CSS link")
	wantCond(t, appIdx >= compIdx, "app.css must load after component CSS")
}

func TestComponentCSS_SingleComponentEmitsDirectLink(t *testing.T) {
	registry.IsolateForTest(t)
	st := registerTestStyle(t, "single")
	body := linkedPageBody(t, newTestUIHostFor(st), "/")
	wantContains(t, body, `<link rel="stylesheet" href="/__gofastr/comp/`+st.Name()+`.css?v=`)
	wantAbsent(t, body, "comp-bundle.css")
}

func TestComponentCSS_MultipleComponentsBundleLink(t *testing.T) {
	registry.IsolateForTest(t)
	a, b := registerTestStyle(t, "bundle-a"), registerTestStyle(t, "bundle-b")
	wantNames := []string{a.Name(), b.Name()}
	slices.Sort(wantNames)
	wantContains(t, linkedPageBody(t, newTestUIHostForMany(a, b), "/"), "/__gofastr/comp-bundle.css?names=", "names="+strings.Join(wantNames, ","))
}

func TestComponentCSS_MixedRenderedAutoAndEagerUnion(t *testing.T) {
	registry.IsolateForTest(t)
	auto := registerTestStyle(t, "mix-auto")
	eagerOnly := registerTestStyle(t, "mix-always", registry.WithLoad(registry.LoadAlways))
	eagerRendered := registerTestStyle(t, "mix-both", registry.WithLoad(registry.LoadAlways))
	body := linkedPageBody(t, newTestUIHostForMany(auto, eagerRendered), "/")

	links := regexp.MustCompile(`comp-bundle\.css\?names=([^&"]+)`).FindAllStringSubmatch(body, -1)
	mustCond(t, len(links) == 1, "want exactly 1 bundle link")
	names := strings.Split(links[0][1], ",")
	counts := make(map[string]int, len(names))
	for _, n := range names {
		counts[n]++
	}
	wantEqual(t, len(names), 3, "bundle component count")
	for _, n := range []string{auto.Name(), eagerOnly.Name(), eagerRendered.Name()} {
		wantEqual(t, counts[n], 1, "bundle count for "+n)
		wantAbsent(t, body, `href="/__gofastr/comp/`+n+`.css`)
	}
}

func TestComponentCSS_EagerLinkEvenWithoutRender(t *testing.T) {
	registry.IsolateForTest(t)
	st := registerTestStyle(t, "always", registry.WithLoad(registry.LoadAlways))
	wantContains(t, linkedPageBody(t, newTestUIHost(), "/"), "/__gofastr/comp/"+st.Name()+".css")
}

func TestComponentCSS_ServeIndividualSheetIsScoped(t *testing.T) {
	registry.IsolateForTest(t)
	st := registerTestStyle(t, "serve")
	wantContains(t, getOK(t, newTestUIHostFor(st), "/__gofastr/comp/"+st.Name()+".css"), `[data-cui-comp="`+st.Name()+`"] .x`)
}

func TestComponentCSS_BundleConcatenates(t *testing.T) {
	registry.IsolateForTest(t)
	a, b := registerTestStyle(t, "bun-a"), registerTestStyle(t, "bun-b")
	body := getOK(t, newTestUIHostForMany(a, b), "/__gofastr/comp-bundle.css?names="+a.Name()+","+b.Name())
	wantContains(t, body, `[data-cui-comp="`+a.Name()+`"]`, `[data-cui-comp="`+b.Name()+`"]`)
}

func TestComponentCSS_BundleDedupesNames(t *testing.T) {
	registry.IsolateForTest(t)
	a := registerTestStyle(t, "dup-a")
	body := getOK(t, newTestUIHostFor(a), "/__gofastr/comp-bundle.css?names="+a.Name()+","+a.Name())
	wantEqual(t, strings.Count(body, `[data-cui-comp="`+a.Name()+`"]`), 1, "deduped occurrences")
}

func TestComponentCSS_CatalogShipsViaManifestJS(t *testing.T) {
	registry.IsolateForTest(t)
	st := registerTestStyle(t, "cat")
	ds := newTestUIHostFor(st)
	body := getOK(t, ds, "/")
	wantAbsent(t, body, `<script type="application/json" id="gofastr-catalog">`)
	wantContains(t, body, `/__gofastr/manifest.js?v=`)
	wantContains(t, getOK(t, ds, "/__gofastr/manifest.js"), `"`+st.Name()+`"`, `"loadMode":"auto"`)
	wantStatus(t, get(ds, "/__gofastr/catalog.js"), http.StatusNotFound)
}

func TestComponentCSS_CacheHeaderImmutableOnlyWhenVMatches(t *testing.T) {
	registry.IsolateForTest(t)
	st := registerTestStyle(t, "cache")
	ds := newTestUIHostFor(st)
	v := st.Entry().VersionFor(ds.ActiveTheme())
	wantHeaderContains(t, get(ds, "/__gofastr/comp/"+st.Name()+".css?v="+v), "Cache-Control", "immutable")
	for _, q := range []string{"?v=deadbeef", ""} {
		wantAbsent(t, get(ds, "/__gofastr/comp/"+st.Name()+".css"+q).Header().Get("Cache-Control"), "immutable")
	}
}

func TestComponentCSS_RejectsInvalidNames(t *testing.T) {
	ds := newTestUIHost()
	for _, p := range []string{"/__gofastr/comp/../etc/passwd.css", "/__gofastr/comp/a%2Fb.css", "/__gofastr/comp/.css"} {
		wantStatus(t, get(ds, p), http.StatusNotFound)
	}
}

func TestComponentCSS_BundleEmitsBundleAttr(t *testing.T) {
	registry.IsolateForTest(t)
	a, b := registerTestStyle(t, "battr-a"), registerTestStyle(t, "battr-b")
	body := getOK(t, newTestUIHostForMany(a, b), "/")
	wantContains(t, body, `data-cui-bundle="`)
	for _, name := range []string{a.Name(), b.Name()} {
		wantCond(t, strings.Contains(body, `"`+name) || strings.Contains(body, name+`,`) ||
			strings.Contains(body, `,`+name+`"`) || strings.Contains(body, `"`+name+`"`), "bundle attr missing "+name)
	}
}

func TestComponentCSS_PageReferencesManifestJS(t *testing.T) {
	registry.IsolateForTest(t)
	body := getOK(t, newTestUIHostFor(registerTestStyle(t, "pglink")), "/")
	wantContains(t, body, `src="/__gofastr/manifest.js?v=`)
	wantAbsent(t, body, `src="/__gofastr/catalog.js"`)
}

// --- Chrome prewarm, unknown markers & font preload ---

func TestChromeSheetsPrewarmNotEager(t *testing.T) {
	ds := newTestUIHost()
	body := getOK(t, ds, "/")
	head := body[:strings.Index(body, "</head>")]
	wantCond(t, !blocksOn(head, "ui-sidebar") && !blocksOn(head, "ui-page-header"), "chrome sheets must not block first paint")
	wantCond(t, blocksOn(head, "ui-button"), "ui-button lost eager sheet")
	var cat map[string]struct {
		LoadMode string `json:"loadMode"`
	}
	mustDecodeJSON(t, catalogJSON(ds, ds.activeTheme(), ""), &cat)
	wantEqual(t, cat["ui-sidebar"].LoadMode, "prewarm", "ui-sidebar loadMode")
	wantEqual(t, cat["ui-page-header"].LoadMode, "prewarm", "ui-page-header loadMode")
}

func TestUnknownMarkerDoesNotBreakTheBundle(t *testing.T) {
	registry.IsolateForTest(t)
	a, b := registerTestStyle(t, "stray-a"), registerTestStyle(t, "stray-b")
	screen := fnComp(func(context.Context) render.HTML {
		return render.HTML(string((&homeWithStyles{styles: []*registry.Style{a, b}}).Render()) +
			`<div data-cui-comp="not-registered-anywhere">stray</div>`)
	})
	application := app.NewApp("Stray")
	application.SetDefaultLayout(chromeTestLayout("main", &testHeaderComp{}, nil, &testFooterComp{}))
	application.RegisterScreen(app.NewScreen("/", screen).WithTitle("Home"), nil)
	ds := New(application)
	body := linkedPageBody(t, ds, "/")
	wantAbsent(t, body, "not-registered-anywhere,", ",not-registered-anywhere", "names=not-registered-anywhere")
	m := regexp.MustCompile(`href="(/__gofastr/comp-bundle\.css\?[^"]+)"`).FindStringSubmatch(body)
	mustCond(t, m != nil, "no bundle link")
	wantContains(t, getOK(t, ds, strings.ReplaceAll(m[1], "&amp;", "&")), a.Name(), b.Name())
}

func TestBundleSkipsUnknownNames(t *testing.T) {
	registry.IsolateForTest(t)
	a := registerTestStyle(t, "skip-a")
	ds := newTestUIHostFor(a)
	th := ds.activeTheme()
	e, _ := registry.Lookup(a.Name())
	known := hashStrings(e.VersionForHash(th, style.ThemeHash(th)))
	wantHeader(t, get(ds, "/__gofastr/comp-bundle.css?names="+a.Name()+"&v="+known), "Cache-Control", "public, max-age=31536000, immutable")
	rec := get(ds, "/__gofastr/comp-bundle.css?names="+a.Name()+",gone-in-this-build&v="+known)
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec.Body.String(), a.Name())
	wantHeader(t, rec, "Cache-Control", "no-cache")
	wantStatus(t, get(ds, "/__gofastr/comp-bundle.css?names=gone-a,gone-b"), http.StatusNotFound)
}

func TestWithFontPreload(t *testing.T) {
	page := renderHeadPage(t, WithFontPreload("", style.WebFont{Family: "Bricolage Grotesque"}, style.WebFont{}, style.WebFont{Family: "'\\"}))
	wantContains(t, page, `<link rel="preload" as="font" type="font/woff2" href="/fonts/bricolage-grotesque.woff2" crossorigin>`)
	wantEqual(t, strings.Count(page, `as="font"`), 1, "font preload count")
	page = renderHeadPage(t, WithFontPreload("", style.WebFont{Family: "Inter", File: "inter"}, style.WebFont{Family: "Inter", File: "unused"}, style.WebFont{Family: "Mono"}))
	wantContains(t, page, "/fonts/inter.woff2", "/fonts/mono.woff2")
	wantAbsent(t, page, "unused.woff2")
	wantAbsent(t, renderHeadPage(t, WithFontPreload("javascript:alert(1)//", style.WebFont{Family: "X"})), "javascript:")
}

// --- Layout transition sheets ---

func TestLayoutTransitionsLoadWithTheLayer(t *testing.T) {
	build := func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() }
	items := app.NewLayout("items", app.LayoutSpec{Primary: app.PrimaryConfig{Transition: app.Slide(app.Right, 220*time.Millisecond)}}, build)
	sheet := items.TransitionSheet()
	mustCond(t, sheet != "", "layout declaring transition has no sheet")
	site := app.NewApp("transitions")
	site.SetDefaultLayout(app.NewLayout("shell", app.LayoutSpec{}, build))
	site.RegisterScreen(app.NewScreen("/", htmlComp("page")), nil)
	for _, prefix := range []string{"/a", "/b"} {
		g := app.NewScreenGroup(prefix, items)
		g.Screen(app.NewScreen(prefix+"/list", htmlComp("page")), nil)
		site.Router.ScreenGroup(g)
	}
	ds := New(site)
	rule := minify.ServedCSS("::view-transition-new(vt-items-primary) { animation: vt-items-primary-in 220ms var(--easing-ease-in-out, ease) both; }")
	css, _ := ds.appCSSCached()
	wantAbsent(t, css, "vt-items-primary")
	wantEqual(t, strings.Count(ds.ComponentCSSFiles()["/__gofastr/comp/"+sheet+".css"], rule), 1, "transition rule count")
	wantContains(t, getOK(t, ds, "/a/list"), `data-cui-comp="`+sheet+`"`)
	wantAbsent(t, getOK(t, ds, "/"), sheet)
}

func TestLateTransitionLayoutWarns(t *testing.T) {
	build := func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() }
	site := app.NewApp("late")
	site.RegisterScreen(app.NewScreen("/", htmlComp("page")), nil)
	ds := New(site)
	catalogJSON(ds, ds.activeTheme(), "")
	before, _ := ds.appCSSCached()
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(prev)
	name := uniqueName("late")
	late := app.NewLayout(name, app.LayoutSpec{Primary: app.PrimaryConfig{Transition: app.Slide(app.Right, 230*time.Millisecond)}}, build)
	site.RegisterScreen(app.NewScreen("/late", htmlComp("page")), late)
	after, _ := ds.appCSSCached()
	ds.appCSSCached()
	wantEqual(t, after, before, "app.css unchanged")
	wantEqual(t, strings.Count(logs.String(), "layout="+name), 1, "late layout warning count")
}

// --- Boot-time dark palette & contrast warnings ---

type recordingHandler struct {
	mu      sync.Mutex
	records []slog.Record
}

func (h *recordingHandler) Enabled(_ context.Context, _ slog.Level) bool { return true }
func (h *recordingHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	h.records = append(h.records, r)
	h.mu.Unlock()
	return nil
}
func (h *recordingHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *recordingHandler) WithGroup(string) slog.Handler      { return h }
func (h *recordingHandler) warns() []slog.Record {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []slog.Record
	for _, r := range h.records {
		if r.Level == slog.LevelWarn {
			out = append(out, r)
		}
	}
	return out
}

func bootThemeWarns(t *testing.T, th style.Theme) []slog.Record {
	t.Helper()
	h := &recordingHandler{}
	old := slog.Default()
	slog.SetDefault(slog.New(h))
	t.Cleanup(func() { slog.SetDefault(old) })
	a := app.NewApp("theme-boot-test")
	a.WithTheme(th)
	a.RegisterScreen(app.NewScreen("/", &testHomeComp{}).WithTitle("Home"), nil)
	New(a)
	return h.warns()
}

func TestBootWarnsOnPartialDarkPalette(t *testing.T) {
	th := theme.Default()
	delete(th.DarkColors, "surface-soft")
	delete(th.DarkColors, "code-border")
	warns := bootThemeWarns(t, th)
	mustCond(t, len(warns) == 1, fmt.Sprintf("got %d warnings, want 1", len(warns)))
	wantContains(t, warns[0].Message, "no dark value", "Theme.DarkColors")
	var tokens []string
	warns[0].Attrs(func(a slog.Attr) bool {
		if a.Key == "tokens" {
			tokens, _ = a.Value.Any().([]string)
		}
		return true
	})
	wantCond(t, slices.Contains(tokens, "surface-soft") && slices.Contains(tokens, "code-border"), fmt.Sprintf("tokens %v missing gap", tokens))
}

func TestBootNoWarnOnCompleteDarkPalette(t *testing.T) {
	wantEqual(t, len(bootThemeWarns(t, theme.Default())), 0, "complete dark palette warnings")
}

func TestBootWarnsOnLowContrastPairs(t *testing.T) {
	contrastWarns := func(th style.Theme) (n int) {
		for _, r := range bootThemeWarns(t, th) {
			if strings.Contains(r.Message, "contrast floor") {
				n++
			}
		}
		return n
	}
	wantEqual(t, contrastWarns(theme.Default()), 0, "default contrast warnings")
	th := theme.Default()
	th.Colors.TextSubtle.Value = "oklch(0.92 0 0)"
	wantEqual(t, contrastWarns(th), 1, "low-contrast warnings")
}

// --- Theme variants, isolation, refcounting & cache eviction ---

func assertVariantStableAfterMutate(t *testing.T, th style.Theme, wantPre string, mutate func()) string {
	t.Helper()
	ds := hostWithTheme(t, style.DefaultTheme())
	key := ds.RegisterThemeVariant(th)
	before := getAppCSS(t, ds, "t="+key).Body.String()
	mustCond(t, wantPre == "" || strings.Contains(before, wantPre), "precondition missing "+wantPre)
	mutate()
	after := getAppCSS(t, ds, "t="+key).Body.String()
	wantEqual(t, after, before, "variant bytes after caller mutation")
	return after
}

func TestAppCSS_DefaultURLUnchanged(t *testing.T) {
	rec := getAppCSS(t, hostWithTheme(t, brandTheme("#4F46E5")), "")
	wantHeader(t, rec, "Cache-Control", "no-cache")
	wantContains(t, rec.Body.String(), minify.ServedCSS("--color-primary: #4F46E5"))
}

func TestAppCSS_RegisteredVariantIsServedImmutable(t *testing.T) {
	ds := hostWithTheme(t, brandTheme("#4F46E5"))
	rec := getAppCSS(t, ds, "t="+ds.RegisterThemeVariant(brandTheme("#0D9488")))
	wantContains(t, rec.Body.String(), minify.ServedCSS("--color-primary: #0D9488"))
	wantAbsent(t, rec.Body.String(), minify.ServedCSS("--color-primary: #4F46E5"))
	wantHeaderContains(t, rec, "Cache-Control", "immutable")
}

func TestAppCSS_UnknownVariantFallsBackAndIsNotImmutable(t *testing.T) {
	rec := getAppCSS(t, hostWithTheme(t, brandTheme("#4F46E5")), "t=deadbeefcafe")
	wantContains(t, rec.Body.String(), minify.ServedCSS("--color-primary: #4F46E5"))
	wantAbsent(t, rec.Header().Get("Cache-Control"), "immutable")
}

func TestAppCSS_RequestCannotInjectCSS(t *testing.T) {
	ds := hostWithTheme(t, brandTheme("#4F46E5"))
	wantPrimary := minify.ServedCSS("--color-primary: #4F46E5")
	for _, probe := range []string{"t=red;--x:}body{display:none}", "t=" + style.ThemeHash(brandTheme("#123456")), "t=../../etc/passwd", "t=%3Cscript%3E"} {
		body := getAppCSS(t, ds, probe).Body.String()
		wantAbsent(t, body, "body{display:none}", "<script")
		wantContains(t, body, wantPrimary)
	}
}

func TestAppCSS_VariantRegistrationIsIdempotentByContent(t *testing.T) {
	ds := hostWithTheme(t, style.DefaultTheme())
	h1 := ds.RegisterThemeVariant(brandTheme("#0D9488"))
	wantEqual(t, ds.RegisterThemeVariant(brandTheme("#0D9488")), h1, "duplicate registration")
	named := brandTheme("#0D9488")
	named.Name = "renamed-but-identical-css"
	wantEqual(t, ds.RegisterThemeVariant(named), h1, "name-only difference")
	wantEqual(t, ds.ThemeVariantCount(), 1, "variant count")
	wantCond(t, ds.RegisterThemeVariant(brandTheme("#B45309")) != h1, "different theme must get different hash")
	wantEqual(t, ds.ThemeVariantCount(), 2, "variant count")
}

func TestAppCSS_VariantKeyCoversCustomCSSNotJustPalette(t *testing.T) {
	th := brandTheme("#0D9488")
	plain := New(app.NewApp("k1").WithTheme(style.DefaultTheme()))
	withCustom := New(app.NewApp("k2").WithTheme(style.DefaultTheme()), WithCustomCSS(".host-rule{color:red}"))
	k1, k2 := plain.RegisterThemeVariant(th), withCustom.RegisterThemeVariant(th)
	wantCond(t, k1 != k2, "same palette with different custom CSS produced identical key")
	wantContains(t, getAppCSS(t, withCustom, "t="+k2).Body.String(), ".host-rule")
}

func TestAppCSS_VariantIsIsolatedFromCallerMutation(t *testing.T) {
	th := brandTheme("#0D9488")
	th.DarkColors = map[string]string{"primary": "#5EEAD4"}
	wantAbsent(t, assertVariantStableAfterMutate(t, th, "", func() { th.DarkColors["primary"] = "#FF00FF" }), "#FF00FF")
}

func TestAppCSS_VariantComponentsIsolatedFromCallerMutation(t *testing.T) {
	th := brandTheme("#0D9488")
	th.Components = map[string]string{"density": "compact"}
	assertVariantStableAfterMutate(t, th, minify.ServedCSS("--fui-density-control-h: 36px;"), func() { th.Components["density"] = "comfortable" })
}

type variantGlowTokens struct{ Glow style.Color }

func TestAppCSS_VariantExtensionsIsolatedFromCallerMutation(t *testing.T) {
	glow := &variantGlowTokens{Glow: style.Color{Name: "variant-glow", Value: "#0D9488"}}
	th := brandTheme("#0D9488")
	th.Extensions = []any{glow}
	assertVariantStableAfterMutate(t, th, "--color-variant-glow", func() { glow.Glow.Value = "#FF00FF" })
}

func warmedStyleEntry(t *testing.T, name, css string, th style.Theme) (*registry.Entry, string) {
	t.Helper()
	e := registry.RegisterStyle(name, func(style.Theme) string { return css }).Entry()
	h := style.ThemeHash(th)
	e.CSSFor(th)
	mustCond(t, e.HasCachedTheme(h), "precondition: theme cached after CSSFor")
	return e, h
}

func TestReleaseThemeVariantEvictsComponentCSSCaches(t *testing.T) {
	registry.IsolateForTest(t)
	ds, th := hostWithTheme(t, style.DefaultTheme()), brandTheme("#0D9488")
	key := ds.RegisterThemeVariant(th)
	e, h := warmedStyleEntry(t, "uihost-evict-test", ".uihost-evict-test{color:red}", th)
	ds.ReleaseThemeVariant(key)
	mustCond(t, !e.HasCachedTheme(h), "released variant was not evicted from component CSS cache")
}

func TestReleaseThemeVariantKeepsAppThemeCache(t *testing.T) {
	registry.IsolateForTest(t)
	appTheme := brandTheme("#4F46E5")
	ds := hostWithTheme(t, appTheme)
	e, appHash := warmedStyleEntry(t, "uihost-evict-keeps", ".uihost-evict-keeps{color:blue}", appTheme)
	ds.ReleaseThemeVariant(ds.RegisterThemeVariant(brandTheme("#0D9488")))
	mustCond(t, e.HasCachedTheme(appHash), "releasing unrelated variant evicted app theme cache")
}

func TestReleaseThemeVariantKeepsAVariantWhileAHolderRemains(t *testing.T) {
	ds, th := hostWithTheme(t, style.DefaultTheme()), brandTheme("#ff0000")
	key1, key2 := ds.RegisterThemeVariant(th), ds.RegisterThemeVariant(th)
	wantEqual(t, key1, key2, "identical theme keys")
	ds.ReleaseThemeVariant(key1)
	_, ok := ds.themeVariant(key1)
	mustCond(t, ok, "releasing one of two holders deleted the variant")
	wantEqual(t, ds.ThemeVariantCount(), 1, "variant count")
	ds.ReleaseThemeVariant(key1)
	_, ok = ds.themeVariant(key1)
	wantCond(t, !ok, "variant still resolvable after last release")
}

func TestThemeVariantKeyAddressesServedCSS(t *testing.T) {
	ds := hostWithTheme(t, style.DefaultTheme())
	key := ds.RegisterThemeVariant(brandTheme("#00ff00"))
	wantEqual(t, style.CSSFingerprint(getOK(t, ds, "/__gofastr/app.css?t="+key)), key, "variant CSS fingerprint")
}

// --- Toast stack mounting & styles ---

func mountToastHost(name string, opts ...Option) (*UIHost, *router.Router) {
	a := app.NewApp(name)
	a.Register("/", tkTitledDesc{htmlComp: "<div>hi</div>", title: "Pricing", desc: "Plans and prices."}, nil)
	host, routes := New(a, opts...), router.New()
	host.Mount(routes)
	return host, routes
}

func assertLocalStylesheetsOK(t *testing.T, h http.Handler, markup string) {
	t.Helper()
	hrefRe, styles := regexp.MustCompile(`href="([^"]+)"`), 0
	for _, link := range regexp.MustCompile(`<link\b[^>]*>`).FindAllString(markup, -1) {
		if !strings.Contains(link, `rel="stylesheet"`) {
			continue
		}
		m := hrefRe.FindStringSubmatch(link)
		mustCond(t, len(m) == 2, "stylesheet without href: "+link)
		if !strings.HasPrefix(m[1], "https://") {
			wantStatus(t, get(h, m[1]), http.StatusOK)
			styles++
		}
	}
	mustCond(t, styles > 0, "page linked no stylesheets")
}

func assertCSSResponse(t *testing.T, h http.Handler, u string) {
	t.Helper()
	rec := get(h, u)
	wantStatus(t, rec, http.StatusOK)
	wantHeaderContains(t, rec, "Content-Type", "text/css")
	wantCond(t, rec.Body.Len() > 0, "empty CSS body for "+u)
}

func httpGetOK(t *testing.T, client *http.Client, u string) (string, string) {
	t.Helper()
	resp, err := client.Get(u)
	mustNilErr(t, err)
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	mustNilErr(t, err)
	mustCond(t, resp.StatusCode == http.StatusOK, fmt.Sprintf("GET %s: %d", u, resp.StatusCode))
	return resp.Header.Get("Content-Type"), string(body)
}

func TestCustomToastStylesAcrossHosts(t *testing.T) {
	widget.IsolateForTest(t)
	names := []string{"custom", "other"}
	routers := make([]*router.Router, 0, len(names))
	for _, name := range names {
		host, routes := mountToastHost(name, WithNoInlineFirstPaint())
		if name == "custom" {
			widget.MountBuilder(routes.Group("/shared"), preset.ToastStack("mine"))
		}
		host.ValidateBoot()
		host.ValidateBoot()
		routers = append(routers, routes)
	}
	_, exists := widget.Lookup(DefaultToastStack)
	wantCond(t, !exists, "second host registered default stack beside custom")
	def, _ := widget.Lookup("mine")
	for i, routes := range routers {
		t.Run(names[i], func(t *testing.T) {
			markup := getOK(t, routes, "/")
			wantEqual(t, strings.Count(markup, `data-cui-toast-stack="`), 1, "toast stack count")
			wantContains(t, markup, `data-cui-toast-stack="mine"`)
			assertLocalStylesheetsOK(t, routes, markup)
			assertCSSResponse(t, routes, def.StyleURL())
		})
	}
}

func TestToastStylesAcrossHosts(t *testing.T) {
	widget.IsolateForTest(t)
	for _, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) {
			host, routes := mountToastHost(name, WithNoInlineFirstPaint())
			host.ValidateBoot()
			host.ValidateBoot()
			srv := httptest.NewServer(routes)
			defer srv.Close()
			def, ok := widget.Lookup(DefaultToastStack)
			mustCond(t, ok, "missing default toast registration")
			httpGetOK(t, srv.Client(), srv.URL+"/")
			ct, body := httpGetOK(t, srv.Client(), srv.URL+def.StyleURL())
			wantContains(t, ct, "text/css")
			mustCond(t, len(body) > 0, "toast stylesheet is empty")
		})
	}
}

func bootedHost(t *testing.T, beforeBoot func(r *router.Router)) {
	t.Helper()
	widget.IsolateForTest(t)
	host, routes := mountToastHost("demo")
	if beforeBoot != nil {
		beforeBoot(routes)
	}
	host.ValidateBoot()
}

func TestBootMountsTheDefaultToastStack(t *testing.T) {
	bootedHost(t, nil)
	d, ok := widget.Lookup(DefaultToastStack)
	mustCond(t, ok && preset.IsToastStack(d), "ValidateBoot did not mount preset toast stack")
}

func TestBootMountsToastBesideOtherWidgets(t *testing.T) {
	bootedHost(t, func(r *router.Router) { widget.MountBuilder(r, widget.New("not-a-toast")) })
	_, ok := widget.Lookup(DefaultToastStack)
	mustCond(t, ok, "unrelated widget suppressed default toast stack")
}

func TestBootKeepsTheAppsOwnToastStack(t *testing.T) {
	bootedHost(t, func(r *router.Router) { widget.MountBuilder(r, preset.ToastStack("mine")) })
	_, defOK := widget.Lookup(DefaultToastStack)
	_, mineOK := widget.Lookup("mine")
	mustCond(t, !defOK && mineOK, "expected app's own toast stack alone")
}

func TestToastStylesUnderOtherPrefix(t *testing.T) {
	widget.IsolateForTest(t)
	first, firstRoutes := mountToastHost("first", WithNoInlineFirstPaint())
	widget.MountBuilder(firstRoutes.Group("/first"), preset.ToastStack("mine"))
	first.ValidateBoot()
	a := app.NewApp("second")
	a.Register("/", tkTitledDesc{htmlComp: "<div>hi</div>", title: "Pricing", desc: "Plans and prices."}, nil)
	second, secondRoutes := New(a, WithNoInlineFirstPaint()), router.New()
	second.Mount(secondRoutes.Group("/second"))
	second.ValidateBoot()
	def, _ := widget.Lookup("mine")
	assertCSSResponse(t, secondRoutes, def.StyleURL())
}
