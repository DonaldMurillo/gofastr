package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	cdplog "github.com/chromedp/cdproto/log"
	cdnetwork "github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

const (
	hlComfortableH      = "44px"
	hlComfortableR      = "8px"
	hlCompactH          = "36px"
	hlSquareR           = "0px"
	hlForceLight        = `document.documentElement.setAttribute('data-color-scheme','light')`
	hlSettleTransitions = `Promise.all(document.getAnimations().filter(a => a instanceof CSSTransition).map(a => a.finished.catch(() => {}))).then(() => true)`
)

func blockRuntime() chromedp.Action[chromedp.Void] {
	return chromedp.Steps(
		chromedptest.Send(cdnetwork.Enable, cdnetwork.EnableParams{}),
		chromedptest.Send(cdnetwork.SetBlockedURLs, cdnetwork.SetBlockedURLsParams{URLPatterns: []*cdnetwork.BlockPattern{
			{URLPattern: "*://*:*/*runtime.js*", Block: true},
			{URLPattern: "*://*:*/*__gofastr/runtime/*", Block: true},
		}}),
	)
}

func waitLocation(ok func(string) bool) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		deadline := time.Now().Add(10 * time.Second)
		var u string
		for time.Now().Before(deadline) {
			if err := chromedp.Do(ctx, chromedptest.Into(&u, chromedp.Location())); err == nil && ok(u) {
				return nil
			}
			time.Sleep(50 * time.Millisecond)
		}
		return fmt.Errorf("the tab stayed on %q", u)
	})
}

func TestLandingRoutesOtherIsARoute(t *testing.T) {
	t.Parallel()
	for _, r := range landingRoutes {
		if got := landingOtherName(r); got == "" || got == r.Name {
			t.Errorf("%s: Other resolves to %q", r.Segment, got)
		}
	}
}

func TestHeadlessLandingRoutesRender(t *testing.T) {
	t.Parallel()
	app := newTestApp(t)
	for _, r := range landingRoutes {
		mustContain(t, r.Segment, appBody(t, app, landingRoutePath(r.Segment)), ">Headless landing", r.Ref.Class())
	}
	if landingRefDense.Class() == landingRefFramework.Class() {
		t.Error("route themes must hash apart")
	}
	for _, page := range []string{"landing", "dashboard"} {
		if got := appServe(app, "GET", "/examples/headless/retro/"+page).Code; got != 404 {
			t.Errorf("unknown theme %s = %d, want 404", page, got)
		}
	}
	paths := (&HeadlessLandingScreen{}).StaticPaths(t.Context())
	if len(paths) != len(landingRoutes) {
		t.Errorf("StaticPaths = %v, want %d", paths, len(landingRoutes))
	}
	seen := map[string]bool{}
	for _, p := range paths {
		if seen[p["theme"]] {
			t.Errorf("StaticPaths repeats %q", p["theme"])
		}
		seen[p["theme"]] = true
	}
	for _, r := range landingRoutes {
		if !seen[r.Segment] {
			t.Errorf("StaticPaths misses %q", r.Segment)
		}
	}
	mustContain(t, "default landing", appBody(t, app, landingRoutePath("default")),
		"Information: ", "Dismiss: Strings from the request", "The tone word and the dismiss name are")
}

func TestE2E_HeadlessLanding_ThemeVariables(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	for _, tc := range []struct{ seg, cls, h, r, br, prim string }{
		{"default", landingRefFramework.Class(), hlComfortableH, hlComfortableR, hlComfortableR, "#18181B"},
		{"dense", landingRefDense.Class(), hlCompactH, hlSquareR, "0", "#0F766E"},
	} {
		t.Run(tc.seg, func(t *testing.T) {
			ctx := siteBrowserCtx(t)
			mustDo(t, ctx, chromedp.Navigate(base+landingRoutePath(tc.seg)), pageReady(), evalVoid(hlForceLight))
			if !evalBool(t, ctx, `!!document.querySelector('main .`+tc.cls+`')`) {
				t.Fatalf("theme wrapper .%s absent", tc.cls)
			}
			m := evalInto[struct{ Radius, MinH, Density, ButtonRadius, Primary string }](t, ctx, `(() => {
				const cs = getComputedStyle(document.querySelector('#hl-variant-primary'));
				return {radius: cs.borderRadius, minH: cs.minHeight, density: cs.getPropertyValue('--fui-density-control-h').trim(), buttonRadius: cs.getPropertyValue('--fui-button-radius').trim(), primary: cs.getPropertyValue('--color-primary').trim()};
			})()`)
			if m.MinH != tc.h || m.Radius != tc.r || m.Density != tc.h || m.ButtonRadius != tc.br || !strings.EqualFold(m.Primary, tc.prim) {
				t.Errorf("%s: got %+v, want h=%s r=%s br=%s prim=%s", tc.seg, m, tc.h, tc.r, tc.br, tc.prim)
			}
		})
	}
}

func TestE2E_HeadlessLanding_WrapperClassesDiffer(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	const sel = `(document.querySelector('main div[class^="cui-theme-"]')||{}).className||''`
	ctx, base := e2eVisit(t, landingRoutePath("default"))
	defClass := evalStr(t, ctx, sel)
	mustDo(t, ctx, chromedp.Navigate(base+landingRoutePath("dense")), pageReady())
	denseClass := evalStr(t, ctx, sel)
	if defClass != landingRefFramework.Class() || denseClass != landingRefDense.Class() || defClass == denseClass {
		t.Fatalf("wrapper classes = %q / %q", defClass, denseClass)
	}
}

func TestE2E_HeadlessLanding_NestingABA(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	for _, tc := range []struct{ seg, aH, aR, bH, bR string }{
		{"default", hlComfortableH, hlComfortableR, hlCompactH, hlSquareR},
		{"dense", hlCompactH, hlSquareR, hlComfortableH, hlComfortableR},
	} {
		t.Run(tc.seg, func(t *testing.T) {
			ctx := siteBrowserCtx(t)
			mustDo(t, ctx, chromedp.Navigate(base+landingRoutePath(tc.seg)), pageReady())
			all := evalInto[[]struct{ Radius, MinH string }](t, ctx, `Array.from(document.querySelectorAll('#hl-nesting .fui-button--primary')).map(b => { const cs = getComputedStyle(b); return {radius: cs.borderRadius, minH: cs.minHeight}; })`)
			if len(all) != 3 {
				t.Fatalf("got %d primary buttons, want 3", len(all))
			}
			for i, w := range [][2]string{{tc.aH, tc.aR}, {tc.bH, tc.bR}, {tc.aH, tc.aR}} {
				if all[i].MinH != w[0] || all[i].Radius != w[1] {
					t.Errorf("level %d = %s/%s, want %s/%s", i, all[i].MinH, all[i].Radius, w[0], w[1])
				}
			}
		})
	}
}

func TestE2E_HeadlessLanding_OptionsTwinKeepsPalette(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, landingRoutePath("default"))
	type m struct{ Radius, MinH string }
	got := evalInto[struct {
		PagePrim, TwinPrim string
		PageM, TwinM       m
	}](t, ctx, `(() => {
		const sec = document.getElementById('hl-options'), twin = sec.querySelector('div[class^="cui-theme-"]');
		const ps = getComputedStyle(sec.querySelector('.fui-button--primary')), ts = getComputedStyle(twin.querySelector('.fui-button--primary'));
		return {pagePrim: ps.getPropertyValue('--color-primary').trim(), twinPrim: ts.getPropertyValue('--color-primary').trim(), pageM: {radius: ps.borderRadius, minH: ps.minHeight}, twinM: {radius: ts.borderRadius, minH: ts.minHeight}};
	})()`)
	if got.PagePrim != got.TwinPrim || got.PagePrim == "" || got.TwinM.Radius == got.PageM.Radius || got.TwinM.MinH == got.PageM.MinH || got.TwinM.MinH != hlCompactH || got.TwinM.Radius != hlSquareR {
		t.Errorf("twin mismatch: %+v", got)
	}
}

func TestE2E_HeadlessLanding_ScopedDarkModeFollowsDocument(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, landingRoutePath("dense"), evalVoid(hlForceLight))
	probe := fmt.Sprintf(`getComputedStyle(document.querySelector(%q)).getPropertyValue('--color-background').trim()`, "main ."+landingRefDense.Class())
	light := evalStr(t, ctx, probe)
	mustDo(t, ctx, evalVoid(`document.documentElement.setAttribute('data-color-scheme','dark')`))
	dark, rootDark := evalStr(t, ctx, probe), evalStr(t, ctx, `getComputedStyle(document.body).getPropertyValue('--color-background').trim()`)
	if dark == light || dark == rootDark || !strings.Contains(strings.ToLower(dark), "#0c1a19") {
		t.Errorf("scoped dark bg = %q (light=%q rootDark=%q)", dark, light, rootDark)
	}
}

func TestE2E_HeadlessLanding_BareHeadlessStaysUnstyled(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, landingRoutePath("default"))
	if cls := evalStr(t, ctx, `document.getElementById('hl-bare-button').className`); strings.Contains(cls, "fui-") {
		t.Errorf("bare button has fui- class %q", cls)
	}
	if evalStr(t, ctx, `getComputedStyle(document.getElementById('hl-bare-button')).backgroundColor`) == evalStr(t, ctx, `getComputedStyle(document.getElementById('hl-styled-button')).backgroundColor`) {
		t.Error("bare and styled buttons share background")
	}
}

func TestE2E_HeadlessLanding_ColdLoadAutoSheet(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	sink := &consoleErrSink{}
	sink.listen(ctx)
	mustDo(t, ctx, chromedptest.Send(runtime.Enable, cdp.Empty{}), chromedptest.Send(cdplog.Enable, cdp.Empty{}),
		chromedp.Navigate(base+landingRoutePath("default")), pageReady())
	if !evalBool(t, ctx, `document.querySelector('link[data-cui-style="ui-callout"]') === null`) {
		t.Error("ui-callout sheet already present before click")
	}
	mustDo(t, ctx, clickCSS(`#hl-late-button`), waitFor(`!!document.getElementById('hl-late-fragment') && !!document.querySelector('link[data-cui-style="ui-callout"]')`))
	if errs := sink.errors(); len(errs) > 0 {
		t.Errorf("cold load console/CSP errors: %v", errs)
	}
}

func TestE2E_HeadlessLanding_NewsletterIslandRoundTrip(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	sink := &consoleErrSink{}
	sink.listen(ctx)
	mustDo(t, ctx, chromedptest.Send(runtime.Enable, cdp.Empty{}), chromedptest.Send(cdplog.Enable, cdp.Empty{}),
		chromedp.Navigate(base+landingRoutePath("default")), pageReady(),
		clickCSS(`#hl-newsletter button[type="submit"]`), waitFor(`!!document.getElementById('hl-subscribe-errors')`))
	if !evalBool(t, ctx, `document.activeElement === document.getElementById('hl-subscribe-errors')`) {
		t.Error("focus did not land on error summary")
	}
	mustDo(t, ctx, setCSS(`#hl-subscribe-email`, "reader@example.com"), clickCSS(`#hl-newsletter button[type="submit"]`),
		waitFor(`!!document.getElementById('hl-subscribe-done')`))
	if errs := sink.errorsExcludingExpectedReject("/__site/headless/subscribe"); len(errs) > 0 {
		t.Errorf("newsletter console errors: %v", errs)
	}
}

func TestE2E_HeadlessLanding_NewsletterNoScriptRoundTrip(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	ctx := freshSiteBrowserCtx(t)
	var afterInvalid, afterValid string
	mustDo(t, ctx, blockRuntime(), chromedp.Navigate(base+landingRoutePath("default")), pageReady(),
		setCSS(`#hl-subscribe-email`, "not-an-address"), clickCSS(`#hl-newsletter button[type="submit"]`),
		chromedp.WaitVisible(chromedp.ID(`hl-subscribe-errors`)), chromedptest.Into(&afterInvalid, chromedp.Location()),
		setCSS(`#hl-subscribe-email`, "reader@example.com"), clickCSS(`#hl-newsletter button[type="submit"]`),
		chromedp.WaitVisible(chromedp.ID(`hl-subscribe-done`)), chromedptest.Into(&afterValid, chromedp.Location()))
	prefix := base + landingRoutePath("default") + "?"
	if !strings.HasPrefix(afterInvalid, prefix) || !strings.Contains(afterInvalid, "subscribe=invalid") || strings.Contains(afterInvalid, "not-an-address") {
		t.Fatalf("after invalid submit URL = %q", afterInvalid)
	}
	if !strings.HasPrefix(afterValid, prefix) || !strings.Contains(afterValid, "subscribe=ok") {
		t.Fatalf("after valid submit URL = %q", afterValid)
	}
}

func TestE2E_HeadlessLanding_FieldLayoutsUnderConstraint(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	for _, route := range landingRoutes {
		for _, vp := range [][2]int64{{1280, 800}, {390, 844}} {
			t.Run(fmt.Sprintf("%s/%dx%d", route.Segment, vp[0], vp[1]), func(t *testing.T) {
				ctx := siteBrowserCtx(t)
				mustDo(t, ctx, chromedp.EmulateViewport(vp[0], vp[1]), chromedp.Navigate(base+landingRoutePath(route.Segment)), pageReady(), chromedp.WaitVisible(chromedp.ID(`hl-field-layout-section`)))
				got := evalInto[struct{ Overflow, HintVisible, ErrorVisible, LongWraps, CheckboxVisible, CellOverflow bool }](t, ctx, `(() => {
					let cellOverflow = false;
					for (const f of document.querySelectorAll('#hl-field-layout-section .fui-field')) if (f.scrollWidth > f.clientWidth + 1) cellOverflow = true;
					const fieldOf = id => document.getElementById(id).closest('.fui-field'), both = fieldOf('hl-field-both');
					const hint = both.querySelector('.fui-field__hint'), err = both.querySelector('.fui-field__error');
					const ll = fieldOf('hl-field-long').querySelector('.fui-field__label'), bl = both.querySelector('.fui-field__label'), cb = document.getElementById('hl-field-checkbox');
					return {overflow: document.documentElement.scrollWidth > window.innerWidth + 1, hintVisible: !!hint && hint.offsetParent !== null, errorVisible: !!err && err.offsetParent !== null, longWraps: !!ll && !!bl && ll.offsetHeight > bl.offsetHeight + 4, checkboxVisible: !!cb && cb.offsetParent !== null, cellOverflow};
				})()`)
				if got.Overflow || got.CellOverflow || !got.HintVisible || !got.ErrorVisible || !got.LongWraps || !got.CheckboxVisible {
					t.Errorf("field layout probe failed: %+v", got)
				}
				mustDo(t, ctx, waitFor(`(() => {
					const b = document.getElementById('hl-field-both').closest('.fui-field'), h = b.querySelector('.fui-field__hint'), e = b.querySelector('.fui-field__error'), c = b.querySelector('input,select,textarea');
					const before = (x, y) => !!x && !!y && (x.compareDocumentPosition(y) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0;
					return before(h, c) && before(c, e) && h.getBoundingClientRect().top < c.getBoundingClientRect().top && c.getBoundingClientRect().top < e.getBoundingClientRect().top;
				})()`))
			})
		}
	}
}

func TestE2E_DashboardSettingsJourney(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/examples/headless/default/dashboard",
		waitFor(`(() => { const r = document.querySelectorAll('#hd-settings [data-hui-when]'); return r.length >= 2 && r[0].hidden && r[1].hidden && document.querySelector('input[name="webhook"]').disabled; })()`),
		evalVoid(`document.querySelector('input[name="notify"][value="webhook"]').click()`),
		waitFor(`(r => !r[0].hidden && r[1].hidden && !document.querySelector('input[name="webhook"]').disabled)(document.querySelectorAll('#hd-settings [data-hui-when]'))`),
		evalVoid(`document.getElementById('hd-retries').click()`),
		waitFor(`!document.querySelectorAll('#hd-settings [data-hui-when]')[1].hidden`),
		clickCSS(`#hd-settings button[type="submit"]`),
		waitFor(`!!document.getElementById('hd-settings-errors')`))
	if !strings.Contains(evalStr(t, ctx, `(document.activeElement || {}).id || document.activeElement.tagName`), "hd-settings-errors") {
		t.Error("focus did not land on validation summary")
	}
	if evalStr(t, ctx, `document.getElementById('hd-display').getAttribute('aria-invalid') || ''`) != "true" {
		t.Error("failing control not marked aria-invalid")
	}
	if got := evalStr(t, ctx, `location.pathname+location.search`); got != "/examples/headless/default/dashboard" {
		t.Errorf("island submit navigated to %q", got)
	}
	mustContain(t, "summary", evalStr(t, ctx, `(document.getElementById('hd-settings-errors') || {}).textContent || ''`), "display name")
	mustDo(t, ctx, evalVoid(`document.getElementById('hd-display').value = 'Ada'`),
		clickCSS(`#hd-settings button[type="submit"]`), waitFor(`!!document.getElementById('hd-settings-done')`))
}

func TestHeadlessSettingsHandlerAnswersBothWays(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodPost, dashboardSettingsPath, strings.NewReader(`{"display":"","notify":"none","theme":"default"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	serveHeadlessSettings(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("island POST = %d, want 200", rec.Code)
	}
	mustContain(t, "island POST", rec.Body.String(), "hd-settings-errors", `aria-invalid="true"`)

	req = httptest.NewRequest(http.MethodPost, dashboardSettingsPath, strings.NewReader("display=&notify=none&theme=dense"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	serveHeadlessSettings(rec, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != dashboardRoutePath("dense")+"?settings=invalid-name" {
		t.Fatalf("native POST = %d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestHeadlessSettingsMultipartLimits(t *testing.T) {
	t.Setenv("GODEBUG", "multipartmaxparts=1")
	const theme = "--part\r\nContent-Disposition: form-data; name=\"theme\"\r\n\r\ndefault\r\n"
	const display = "--part\r\nContent-Disposition: form-data; name=\"display\"\r\n\r\nAlex\r\n"
	const end = "--part--\r\n"
	for _, tc := range []struct {
		name, body string
		want       int
	}{{"at limit", theme + end, http.StatusOK}, {"over limit", theme + display + end, http.StatusRequestEntityTooLarge}, {"truncated", theme, http.StatusBadRequest}} {
		req := httptest.NewRequest(http.MethodPost, dashboardSettingsPath, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "multipart/form-data; boundary=part")
		rec := httptest.NewRecorder()
		serveHeadlessSettings(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, rec.Code, tc.want)
		}
	}
}

func TestHeadlessDashboardComposesOnEveryRoute(t *testing.T) {
	t.Parallel()
	app := newTestApp(t)
	for _, r := range landingRoutes {
		page := appBody(t, app, dashboardRoutePath(r.Segment))
		mustContain(t, r.Segment, page, `id="hd-summary"`, `id="hd-summary-metrics"`, `id="hd-usage-chart"`, `id="hd-invoices-table"`, `id="hd-settings"`, `aria-labelledby="hd-usage-title"`, "Account settings")
		for _, m := range dashboardUsageMonths {
			mustContain(t, r.Segment, page, m+" requests")
		}
		for _, inv := range dashboardInvoices {
			mustContain(t, r.Segment, page, inv.Number)
		}
	}
}

func TestHeadlessDashboardInvoiceSorting(t *testing.T) {
	t.Parallel()
	app := newTestApp(t)
	for _, c := range []struct{ query, first, last string }{
		{"", "INV‑018", "INV‑014"}, {"?sort=issued&dir=asc", "INV‑014", "INV‑018"}, {"?sort=issued&dir=desc", "INV‑018", "INV‑014"},
		{"?sort=amount&dir=asc", "INV‑014", "INV‑018"}, {"?sort=amount&dir=desc", "INV‑018", "INV‑014"},
	} {
		page := appBody(t, app, dashboardRoutePath("soft")+c.query)
		if f, l := strings.Index(page, c.first), strings.Index(page, c.last); f < 0 || l < 0 || f > l {
			t.Errorf("%q: %s/%s order wrong", c.query, c.first, c.last)
		}
		if c.query != "" {
			q, _ := url.ParseQuery(strings.TrimPrefix(c.query, "?"))
			want := map[string]string{"asc": "ascending", "desc": "descending"}[q.Get("dir")]
			if th := regexp.MustCompile(`<th aria-sort="([a-z]+)"[^>]*><a [^>]*data-hui-table-sort="` + q.Get("sort") + `"`).FindStringSubmatch(page); th == nil || th[1] != want {
				t.Errorf("%q: aria-sort=%v want %q", c.query, th, want)
			}
		}
	}
	rec := appServe(app, http.MethodGet, "/__site/headless/invoices/editorial?sort=amount&dir=asc")
	if i, j := strings.Index(rec.Body.String(), "INV‑014"), strings.Index(rec.Body.String(), "INV‑018"); rec.Code != http.StatusOK || i < 0 || i > j {
		t.Fatalf("island GET: %d", rec.Code)
	}
	if got := appServe(app, http.MethodGet, "/__site/headless/invoices/retro?sort=amount&dir=asc").Code; got != http.StatusBadRequest {
		t.Errorf("unknown theme = %d, want 400", got)
	}
}

func TestE2E_HeadlessDashboard_SortLinkRoundTripsNoScript(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	ctx := freshSiteBrowserCtx(t)
	var afterURL string
	mustDo(t, ctx, blockRuntime(), chromedp.Navigate(base+dashboardRoutePath("contrast")), pageReady(),
		clickCSS(`#hd-invoices-table th a[href*="sort=amount"]`),
		waitLocation(func(u string) bool { return strings.Contains(u, "sort=amount") }),
		chromedp.WaitVisible(chromedp.CSS(`#hd-invoices-table`)), chromedptest.Into(&afterURL, chromedp.Location()))
	if !strings.HasPrefix(afterURL, base+dashboardRoutePath("contrast")+"?") || !strings.Contains(afterURL, "dir=asc") {
		t.Fatalf("after sort URL = %q", afterURL)
	}
	if first := evalStr(t, ctx, `document.querySelector('#hd-invoices-table tbody tr td').textContent.trim()`); !strings.HasPrefix(first, "INV‑014") {
		t.Errorf("first row = %q, want INV-014", first)
	}
}

func TestE2E_HeadlessLanding_NewThemeComputedStyles(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	for _, scheme := range []struct{ name, force string }{{"light", hlForceLight}, {"dark", `document.documentElement.setAttribute('data-color-scheme','dark')`}} {
		for _, seg := range []string{"soft", "editorial", "contrast"} {
			t.Run(seg+"-"+scheme.name, func(t *testing.T) {
				checkHeadlessThemeStyle(t, base, seg, scheme.name, scheme.force)
			})
		}
	}
}

func checkHeadlessThemeStyle(t *testing.T, base, seg, scheme, force string) {
	t.Helper()
	const probe = `(() => {
		const el = document.querySelector('#hl-variant-primary'), cs = getComputedStyle(el), p = document.createElement('span');
		p.style.backgroundColor = cs.getPropertyValue('--color-primary').trim(); document.body.appendChild(p);
		const primary = getComputedStyle(p).backgroundColor; p.remove();
		const h1 = document.querySelector('div[class^="cui-theme-"] h1');
		return {radius: cs.borderRadius, height: el.getBoundingClientRect().height, bg: cs.backgroundColor, borderTopWidth: cs.borderTopWidth, borderTopColor: cs.borderTopColor, primary, headingFont: h1 ? getComputedStyle(h1).fontFamily : ''};
	})()`
	ctx := siteBrowserCtx(t)
	mustDo(t, ctx, chromedp.Navigate(base+landingRoutePath(seg)), pageReady(), evalVoid(force), chromedp.Evaluate[chromedp.Void](hlSettleTransitions, chromedp.EvalAwaitPromise))
	m := evalInto[struct {
		Radius, BG, BorderTopWidth, BorderTopColor, Primary, HeadingFont string
		Height                                                           float64
	}](t, ctx, probe)
	rPx, err := strconv.ParseFloat(strings.TrimSuffix(m.Radius, "px"), 64)
	if err != nil {
		t.Fatalf("border-radius %q: %v", m.Radius, err)
	}
	transparent, isPrimary := m.BG == "rgba(0, 0, 0, 0)", strings.EqualFold(m.BG, m.Primary)
	switch seg {
	case "soft":
		if rPx < m.Height/2 || transparent || isPrimary {
			t.Errorf("soft/%s: %+v", scheme, m)
		}
	case "editorial":
		if !strings.HasPrefix(m.HeadingFont, `"Iowan Old Style"`) || m.Radius != "0px" {
			t.Errorf("editorial/%s: %+v", scheme, m)
		}
	case "contrast":
		if !transparent || m.BorderTopWidth == "0px" || !strings.EqualFold(m.BorderTopColor, m.Primary) {
			t.Errorf("contrast/%s: %+v", scheme, m)
		}
	}
}

func TestHeadlessThemeSwitcherSSR(t *testing.T) {
	t.Parallel()
	app := newTestApp(t)
	for _, page := range []struct {
		name   string
		pathOf func(string) string
	}{{"landing", landingRoutePath}, {"dashboard", dashboardRoutePath}} {
		for _, r := range landingRoutes {
			nav := between(appBody(t, app, page.pathOf(r.Segment)), `id="hl-theme-nav"`, "</nav>")
			if nav == "" || strings.Count(nav, "<a ") != len(landingRoutes) || strings.Count(nav, `aria-current="page"`) != 1 {
				t.Fatalf("%s/%s: bad theme nav (links=%d current=%d)", page.name, r.Segment, strings.Count(nav, "<a "), strings.Count(nav, `aria-current="page"`))
			}
			marker := strings.Index(nav, `aria-current="page"`)
			tagStart := strings.LastIndex(nav[:marker], "<a ")
			tag := nav[tagStart : marker+strings.Index(nav[marker:], ">")]
			link := nav[tagStart : tagStart+strings.Index(nav[tagStart:], "</a>")+4]
			mustContain(t, page.name+"/"+r.Segment, tag, `href="`+page.pathOf(r.Segment)+`"`)
			mustContain(t, page.name+"/"+r.Segment, link, ">"+r.Name+"</a>")
		}
	}
}

func TestE2E_HeadlessLanding_ThemeSwitcher(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	for _, page := range []struct {
		name   string
		pathOf func(string) string
	}{{"landing", landingRoutePath}, {"dashboard", dashboardRoutePath}} {
		for _, r := range landingRoutes {
			target := landingRoutes[len(landingRoutes)-1]
			if target.Segment == r.Segment {
				target = landingRoutes[0]
			}
			wantURL := base + page.pathOf(target.Segment)
			mustDo(t, ctx, chromedp.Navigate(base+page.pathOf(r.Segment)), pageReady(),
				evalVoid(`document.querySelector('#hl-theme-nav a[href="`+page.pathOf(target.Segment)+`"]').click()`),
				waitLocation(func(u string) bool { return strings.HasPrefix(u, wantURL) }))
		}
	}
}

func TestE2E_HeadlessLanding_NestingLabelIsOtherName(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	for _, r := range landingRoutes {
		mustDo(t, ctx, chromedp.Navigate(base+landingRoutePath(r.Segment)), pageReady())
		labels := evalInto[[]string](t, ctx, `Array.from(document.querySelectorAll('#hl-nesting h3')).map(h => h.textContent.trim())`)
		want := []string{r.Name, landingOtherName(r), r.Name + " again"}
		if strings.Join(labels, "|") != strings.Join(want, "|") {
			t.Errorf("%s: labels %v, want %v", r.Segment, labels, want)
		}
	}
}
