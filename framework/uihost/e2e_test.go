package uihost

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/ownstyle"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/testkit/temporal"
	"github.com/DonaldMurillo/gofastr/framework/testkit/temporal/browser"
	_ "github.com/DonaldMurillo/gofastr/framework/ui" // registers component styles & options compiler
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// --- Shared E2E helpers ---

func skipShortBrowser(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("browser test")
	}
}

func e2eServer(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

func e2eExecCtx(t *testing.T) context.Context {
	t.Helper()
	return chromedptest.Context(t,
		chromedptest.Timeout(60*time.Second),
		chromedptest.AllocatorOptions(chromedp.ExecPath(chromedptest.BrowserPath(t))))
}

func e2eInitScript(src string) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		_, err := chromedp.Call(ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: src})
		return err
	})
}

func e2ePoll(js string, d time.Duration) chromedp.Action[chromedp.Void] {
	return chromedp.Poll[chromedp.Void](js, chromedp.WithPollingTimeout(d))
}

func e2eEval[T any](t *testing.T, ctx context.Context, js string) T {
	t.Helper()
	var v T
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(js, &v))
	return v
}

// e2eHolds evaluates js, and is false while the page is being replaced.
func e2eHolds(ctx context.Context, js string) func() bool {
	return func() bool {
		var ok bool
		return chromedp.Do(ctx, chromedptest.EvalInto(js, &ok)) == nil && ok
	}
}

type plainSiteComp struct {
	marker string
	links  [][2]string
}

func (c *plainSiteComp) Render() render.HTML { return c.RenderCtx(context.Background()) }
func (c *plainSiteComp) RenderCtx(_ context.Context) render.HTML {
	var b strings.Builder
	fmt.Fprintf(&b, `<p id="mk-%s">%s</p>`, c.marker, c.marker)
	for _, l := range c.links {
		fmt.Fprintf(&b, ` <a id="%s" href="%s">%s</a>`, l[0], l[1], l[1])
	}
	return render.HTML(b.String())
}

// --- Bottom bar focus & toast clearance ---

func TestFocusedControlClearsABottomBar(t *testing.T) {
	ctx := chromedptest.Context(t)
	barHTML := htmlComp(`<button id="first">First</button><div id="tall">` + strings.Repeat("<p>line</p>", 80) + `</div><button id="last">Last</button>` + strings.Repeat("<p>line</p>", 80))
	stop := func(css string) (gap, toast int) {
		site := app.NewApp("bar")
		site.RegisterScreen(app.NewScreen("/", barHTML).WithTitle("Bar"), nil)
		srv := e2eServer(t, New(site, WithCustomCSS(css)))
		chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`first`)),
			chromedp.Focus(chromedp.ID(`first`)), chromedp.KeyEvent(kb.Tab),
			chromedptest.EvalInto(`Math.round(innerHeight - document.getElementById('last').getBoundingClientRect().bottom)`, &gap),
			chromedptest.EvalInto(`(() => { const t = document.body.appendChild(document.createElement('div')); t.className = 'cui-nav-toast'; return Math.round(innerHeight - t.offsetTop - t.offsetHeight); })()`, &toast))
		return gap, toast
	}
	if gap, toast := stop(""); gap >= 400 || toast >= 400 {
		t.Errorf("no bar: button %dpx, toast %dpx", gap, toast)
	}
	for _, css := range []string{
		":root { --size-widget-bottom: 400px; }",
		`@property --size-widget-bottom { syntax: "<length>"; inherits: true; initial-value: 400px; }`,
	} {
		if gap, toast := stop(css); gap < 400 || toast < 400 {
			t.Errorf("%s: button %dpx, toast %dpx (under bar)", css, gap, toast)
		}
	}
}

// --- CSS minifier parity in Chrome ---

func assertSheetRulesEqual(t *testing.T, name, raw string, want, got []string) {
	t.Helper()
	if len(want) == 0 && raw != "" {
		t.Errorf("%s: Chrome parsed no rules from source", name)
		return
	}
	if len(got) != len(want) {
		t.Errorf("%s: %d rules minified, %d in source", name, len(got), len(want))
		return
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%s rule %d differs\nsource:   %s\nminified: %s", name, i, want[i], got[i])
			return
		}
	}
}

func parseInChrome(t *testing.T, ctx context.Context, css string) []string {
	t.Helper()
	lit, err := json.Marshal(css)
	if err != nil {
		t.Fatal(err)
	}
	return e2eEval[[]string](t, ctx, fmt.Sprintf(`(() => {
		const tokenText = (s) => {
			let out = "", sp = false;
			for (let i = 0; i < s.length; i++) {
				const c = s[i];
				if (c === '"' || c === "'") {
					let j = i + 1;
					while (j < s.length && s[j] !== c) j += s[j] === "\\" ? 2 : 1;
					if (sp && out && !/[,(:]$/.test(out)) out += " ";
					sp = false; out += s.slice(i, j + 1); i = j; continue;
				}
				if (c === "/" && s[i + 1] === "*") {
					const end = s.indexOf("*/", i + 2);
					i = end < 0 ? s.length : end + 1; sp = true; continue;
				}
				if (/\s/.test(c)) { sp = true; continue; }
				if (sp && out && !/[,(:]$/.test(out) && c !== "," && c !== ")") out += " ";
				sp = false; out += c;
			}
			return out;
		};
		const s = new CSSStyleSheet(); s.replaceSync(%s);
		return Array.from(s.cssRules, r => tokenText(r.cssText));
	})()`, lit))
}

func TestMinifiedCSSParsesTheSame(t *testing.T) {
	skipShortBrowser(t)
	th := theme.Default()
	sheets := map[string]string{"app.css": newTestUIHost().AppCSSFor(th)}
	for _, e := range registry.All() {
		sheets[e.Name] = e.StyleFn(th)
	}
	if len(sheets) < 50 {
		t.Fatalf("only %d sheets registered", len(sheets))
	}
	ctx := chromedptest.Context(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate("about:blank"))
	for _, name := range slices.Sorted(maps.Keys(sheets)) {
		raw := sheets[name]
		assertSheetRulesEqual(t, name, raw, parseInChrome(t, ctx, raw), parseInChrome(t, ctx, minify.CSS(raw)))
	}
}

// --- Document direction (RTL/LTR) on soft navigation ---

func TestE2E_DocDirFollowsNavigation(t *testing.T) {
	skipShortBrowser(t)
	a := app.NewApp("DirSite").WithLangFunc(func(p string) string {
		if strings.HasPrefix(p, "/ar") {
			return "ar"
		}
		return ""
	})
	a.RegisterScreen(app.NewScreen("/", &plainSiteComp{marker: "EN", links: [][2]string{{"goAr", "/ar"}}}).WithTitle("Home"), nil)
	a.RegisterScreen(app.NewScreen("/ar", &plainSiteComp{marker: "AR", links: [][2]string{{"goEn", "/"}}}).WithTitle("Ar"), nil)
	host := New(a)

	var fetched atomic.Int32
	srv := e2eServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/__gofastr/runtime/"+app.DocDirBehaviorName+".js" {
			fetched.Add(1)
		}
		host.ServeHTTP(w, r)
	}))
	ctx := e2eExecCtx(t)
	dirIs := func(want string) bool {
		return chromedp.Do(ctx, e2ePoll(`document.documentElement.dir === '`+want+`'`, 10*time.Second)) == nil
	}
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goAr`)))
	if !dirIs("ltr") {
		t.Fatal("English page is not ltr")
	}
	wantEqual(t, fetched.Load(), int32(0), "LTR page doc-dir fetches")
	for _, step := range []struct{ link, marker, dir, lang string }{{"#goAr", "AR", "rtl", "ar"}, {"#goEn", "EN", "ltr", "en"}} {
		chromedptest.MustDof(t, ctx, "click "+step.link,
			chromedp.Click(chromedp.ID(step.link)),
			e2ePoll(`document.getElementById('mk-`+step.marker+`') !== null && document.documentElement.lang === '`+step.lang+`'`, 15*time.Second))
		if !dirIs(step.dir) {
			t.Fatalf("after %s: %q, want dir=%s", step.link, e2eEval[string](t, ctx, `document.documentElement.dir + ' ' + document.documentElement.lang + ' ' + JSON.stringify(window.__gofastr.loadedModules)`), step.dir)
		}
	}
}

// --- First-paint inlining & subset completion under CSP ---

func TestInlinedHeadAppliesUnderCSP(t *testing.T) {
	skipShortBrowser(t)
	registry.IsolateForTest(t)
	srv := e2eServer(t, newTestUIHostForMany(registerTestStyle(t, "fp-e2e-a"), registerTestStyle(t, "fp-e2e-b")))
	var got struct {
		Inline     int      `json:"inline"`
		Applied    int      `json:"applied"`
		Scheme     string   `json:"scheme"`
		Violations []string `json:"violations"`
	}
	chromedptest.MustDo(t, chromedptest.Context(t),
		e2eInitScript(`window.__v=[];document.addEventListener('securitypolicyviolation',e=>window.__v.push(e.violatedDirective+' '+(e.sample||'')),true);`),
		chromedp.Navigate(srv.URL+"/"), chromedp.WaitReady(chromedp.CSS(`body`)),
		chromedptest.EvalInto(`(() => {
			const els = [...document.querySelectorAll('style[data-cui-bundle], style#cui-app-css')];
			return { inline: els.length, applied: els.filter(s => s.sheet && s.sheet.cssRules.length > 0).length,
				scheme: document.documentElement.dataset.colorScheme || '', violations: window.__v };
		})()`, &got))
	wantEqual(t, got.Inline, 2, "inline sheets")
	wantEqual(t, got.Applied, got.Inline, "applied sheets")
	if got.Scheme == "" {
		t.Error("color-scheme bootstrap did not run")
	}
	if len(got.Violations) > 0 {
		t.Errorf("policy violations: %q", got.Violations)
	}
}

func TestSubsetCompletesInTheBrowser(t *testing.T) {
	skipShortBrowser(t)
	registry.IsolateForTest(t)
	registry.RegisterBehavior("fullbundle", fullBundleJS, registry.Markers("[data-cui-bundle-href]"))
	heavy, light := heavySubsetStyle(t, "fui-sub-used", "fui-sub-other"), registerTestStyle(t, "fp-sub-light")
	a := app.NewApp("Test App")
	a.SetDefaultLayout(chromeTestLayout("main", &testHeaderComp{}, nil, &testFooterComp{}))
	a.RegisterScreen(app.NewScreen("/", &classPage{style: heavy, classes: []string{"fui-sub-used"}, also: []*registry.Style{light}}).WithTitle("Home"), nil)
	host := New(a)
	srv := e2eServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/__gofastr/comp-bundle.css" || strings.HasPrefix(r.URL.Path, "/__gofastr/runtime/fullbundle") {
			time.Sleep(400 * time.Millisecond)
		}
		host.ServeHTTP(w, r)
	}))
	var got struct {
		Waited, EarlyNav, NavWaited, Order, Spent bool
		Used, Other                               string
		Foreign, PerComp, Violations              []string
	}
	chromedptest.MustDo(t, chromedptest.Context(t),
		e2eInitScript(`window.__v=[];document.addEventListener('securitypolicyviolation',e=>window.__v.push(e.violatedDirective+' '+(e.sample||'')),true);
			new MutationObserver((_, o) => {
				const s = document.querySelector('style[data-cui-bundle-href]'); if (!s) return; o.disconnect();
				for (const href of ['//evil.invalid/x.css', '/__gofastr/comp/../../evil.css?']) {
					const f = document.createElement('meta'); f.setAttribute('data-cui-bundle-href', href); s.before(f);
				}
			}).observe(document, {childList: true, subtree: true});
			new MutationObserver((_, o) => {
				const l = document.querySelector('link[rel="stylesheet"][href^="/__gofastr/comp-bundle.css"]'); if (!l) return; o.disconnect();
				window.__gofastr._sheetsFor(document).then(() => { window.__waited = !!l.sheet; });
				const n = (l.getAttribute('data-cui-bundle') || '').split(',')[0];
				window.__gofastr._cssReady('<div data-cui-comp="' + n + '"></div>').then(() => { window.__navWaited = !!n && !!l.sheet; });
			}).observe(document, {childList: true, subtree: true});
			document.addEventListener('DOMContentLoaded', () => setTimeout(() => {
				const s = document.querySelector('style[data-cui-bundle]');
				if (!s || document.querySelector('link[data-cui-bundle]')) return;
				const n = (s.getAttribute('data-cui-bundle') || '').split(',')[0];
				window.__gofastr._cssReady('<div data-cui-comp="' + n + '"></div>').then(() => {
					const l = document.querySelector('link[data-cui-bundle]'); window.__earlyNav = !!n && !!l && !!l.sheet;
				});
			}));`),
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitReady(chromedp.CSS(`link[rel="stylesheet"][href^="/__gofastr/comp-bundle.css"]`)),
		chromedptest.EvalInto(`(async () => {
			const link = document.querySelector('link[rel="stylesheet"][href^="/__gofastr/comp-bundle.css"]');
			await window.__gofastr._sheetsFor(document);
			const style = document.querySelector('style[data-cui-bundle]'), app = document.getElementById('cui-app-css');
			const probe = document.createElement('p'); probe.className = 'fui-sub-other';
			document.querySelector('.fui-sub-used').parentElement.appendChild(probe);
			return {
				Waited: window.__waited === true, NavWaited: window.__navWaited === true, EarlyNav: window.__earlyNav === true,
				Used: getComputedStyle(document.querySelector('.fui-sub-used')).color, Other: getComputedStyle(probe).color,
				Order: style.nextElementSibling === link && !!(link.compareDocumentPosition(app) & Node.DOCUMENT_POSITION_FOLLOWING),
				Spent: !document.querySelector('[data-cui-bundle-href]'),
				Foreign: [...document.querySelectorAll('link')].map(l => l.href).filter(h => h.includes('evil')),
				PerComp: performance.getEntriesByType('resource').map(e => e.name).filter(n => n.includes('/__gofastr/comp/')),
				Violations: window.__v,
			};
		})()`, &got, chromedp.EvalAwaitPromise))
	wantEqual(t, got.Waited, true, "waited on full bundle")
	wantEqual(t, got.EarlyNav, true, "early nav waited")
	wantEqual(t, got.NavWaited, true, "nav waited")
	wantEqual(t, got.Used, "rgb(1, 2, 3)", "used class color")
	wantEqual(t, got.Other, "rgb(1, 2, 3)", "deferred class color")
	wantEqual(t, got.Order, true, "full bundle order before app.css")
	wantEqual(t, got.Spent, true, "data-cui-bundle-href spent")
	wantEqual(t, len(got.Foreign), 0, "foreign links")
	wantEqual(t, len(got.PerComp), 0, "per-comp fetches")
	wantEqual(t, len(got.Violations), 0, "CSP violations")
}

// --- Instant area dim, native form, RenderAlt & RenderScreen E2E ---

func TestInstantAreaDoesNotDimWhileBusy(t *testing.T) {
	skipShortBrowser(t)
	shell := app.NewLayout("shell", app.LayoutSpec{Areas: []app.AreaSpec{{Name: "crumbs", Transition: app.Instant()}}},
		func(context.Context, *app.LayoutTree) render.HTML { return "" })
	for _, order := range [][2]string{{frameworkDimCSS, shell.TransitionCSS()}, {shell.TransitionCSS(), frameworkDimCSS}} {
		srv := e2eServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, `<!doctype html><html><head><style>%s</style><style>%s</style></head><body>
<div id="instant" data-cui-area="shell~crumbs" data-cui-vt="vt-shell-crumbs" aria-busy="true">Meridian / Customers</div>
<div id="plain" data-cui-area="shell~side" aria-busy="true">Side</div></body></html>`, order[0], order[1])
		}))
		var got map[string]string
		chromedptest.MustDof(t, chromedptest.Context(t), "probe",
			chromedp.Navigate(srv.URL+"/"),
			chromedptest.EvalInto(`new Promise(r => setTimeout(() => r({instant: getComputedStyle(document.getElementById("instant")).opacity, plain: getComputedStyle(document.getElementById("plain")).opacity}), 600))`, &got, chromedp.EvalAwaitPromise))
		wantEqual(t, got["instant"], "1", "instant opacity")
		if got["plain"] == "1" {
			t.Errorf("busy plain area did not dim")
		}
	}
}

func TestNativeForm_UnadornedFormSubmitsNatively(t *testing.T) {
	type submitRecord struct {
		contentType string
		formValues  map[string]string
	}
	var got atomic.Pointer[submitRecord]
	mux := http.NewServeMux()
	mux.HandleFunc("/submit", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		rec := &submitRecord{contentType: r.Header.Get("Content-Type"), formValues: map[string]string{}}
		for k, v := range r.PostForm {
			if len(v) > 0 {
				rec.formValues[k] = v[0]
			}
		}
		got.Store(rec)
		http.SetCookie(w, &http.Cookie{Name: "session", Value: "real-session-token", Path: "/"})
		http.Redirect(w, r, "/landed", http.StatusSeeOther)
	})
	a := app.NewApp("nf")
	a.RegisterScreen(app.NewScreen("/", htmlComp(`<form id="f" action="/submit" method="POST"><input id="email" name="email" type="text"><input id="password" name="password" type="password"><button id="go" type="submit">Sign in</button></form>`)).WithTitle("login"), nil)
	a.RegisterScreen(app.NewScreen("/landed", htmlComp(`<h1 id="landed">landed</h1>`)).WithTitle("landed"), nil)
	mux.Handle("/", New(a))
	srv := e2eServer(t, mux)

	var url, cookies string
	var beforeShot, afterShot []byte
	chromedptest.MustDo(t, e2eExecCtx(t),
		chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`go`)),
		chromedp.SendKeys(chromedp.ID(`email`), "alice@example.com"),
		chromedp.SendKeys(chromedp.ID(`password`), "hunter22"),
		chromedptest.Into(&beforeShot, chromedp.FullScreenshot(90)),
		chromedp.Click(chromedp.ID(`go`)), chromedp.WaitVisible(chromedp.ID(`landed`)),
		chromedptest.EvalInto(`window.location.pathname`, &url),
		chromedptest.EvalInto(`document.cookie`, &cookies),
		chromedptest.Into(&afterShot, chromedp.FullScreenshot(90)))
	rec := got.Load()
	if rec == nil {
		t.Fatal("/submit never reached")
	}
	if !strings.HasPrefix(strings.ToLower(rec.contentType), "application/x-www-form-urlencoded") {
		t.Errorf("Content-Type = %q, want urlencoded", rec.contentType)
	}
	wantEqual(t, rec.formValues["email"], "alice@example.com", "email")
	wantEqual(t, url, "/landed", "redirect URL")
	wantContains(t, cookies, "session=real-session-token")
	_ = os.WriteFile("/tmp/gofastr-vis-native-form-before.png", beforeShot, 0o644)
	_ = os.WriteFile("/tmp/gofastr-vis-native-form-after.png", afterShot, 0o644)
}

func TestRenderAlt_AnonSeesAltAtSameURL(t *testing.T) {
	a := app.NewApp("vis")
	a.RegisterScreen(app.NewScreen("/", &textComp{tag: "dashboard-real"}).WithTitle("Dashboard").
		WithPolicy(app.PolicyFunc(func(context.Context) app.Decision {
			return decide.RenderAlt(func() component.Component { return &textComp{tag: "anon-landing"} })
		})), nil)
	srv := e2eServer(t, New(a))
	var body string
	var shot []byte
	chromedptest.MustDo(t, e2eExecCtx(t),
		chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.CSS(`[data-text="anon-landing"]`)),
		chromedptest.EvalInto(`document.body.innerText`, &body),
		chromedptest.Into(&shot, chromedp.FullScreenshot(90)))
	wantContains(t, body, "anon-landing")
	wantAbsent(t, body, "dashboard-real")
	_ = os.WriteFile("/tmp/gofastr-vis-render-alt-anon.png", shot, 0o644)
}

func TestRenderScreenE2E_BrandedRecoveryPaints(t *testing.T) {
	a := app.NewApp("fieldassist")
	a.SetDefaultLayout(bareLayout("main"))
	a.RegisterScreen(app.NewScreen("/", htmlComp(`<h1 id="home">sessions</h1>`)).WithTitle("home"), nil)
	a.RegisterScreen(app.NewScreen("/session/{sessionId}", &paramJSONComp{}).WithTitle("session"), nil)
	host := New(a)
	rt := router.New()
	rt.Use(host.RouteMatchMiddleware())
	rt.Use(deadSessionGuard(host, htmlComp(`<h1 id="gone">This session has ended</h1><p>The operator closed it. Ask them to share a new link.</p>`)))
	host.Mount(rt)
	srv := e2eServer(t, rt)
	ctx := e2eExecCtx(t)
	var heading, readyState string
	var shot []byte
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL+"/session/dead"), chromedp.WaitVisible(chromedp.ID("gone")),
		chromedptest.Into(&heading, chromedp.Text(chromedp.ID("gone"))),
		chromedptest.EvalInto(`document.readyState`, &readyState),
		chromedptest.Into(&shot, chromedp.FullScreenshot(640)))
	wantEqual(t, strings.TrimSpace(heading), "This session has ended", "heading")
	wantEqual(t, e2eEval[bool](t, ctx, `typeof window.__gofastr === 'object' && !!document.querySelector('script[src*="runtime.js"]')`), true, "runtime chrome")
	mustNilErr(t, os.WriteFile("/tmp/gofastr-vis-recovery-screen.png", shot, 0o644))
}

// --- Owned styles & cross-shell CSP navigation ---

const (
	ownGreen = "rgb(0, 128, 0)"
	ownRed   = "rgb(255, 0, 0)"
	ownBlue  = "rgb(0, 0, 255)"
	ownNone  = "rgba(0, 0, 0, 0)"
)

func ownedStyleServer(t *testing.T) *httptest.Server {
	t.Helper()
	registry.IsolateForTest(t)
	registry.RegisterStyle("a-kit", func(style.Theme) string { return ".tie2:not(.absent) { color: rgb(255, 0, 0); }" })
	registry.RegisterStyle("tie-kit", func(style.Theme) string { return ".tie:not(.absent) { color: rgb(255, 0, 0); }" })
	ownstyle.Must("app", ownstyle.KindApp, ".app-probe { background-color: rgb(0, 0, 255); }")
	layoutStyle := ownstyle.Must("own-layout", ownstyle.KindScoped, `
.owned { background-color: rgb(0, 128, 0); }
.tie, .tie2 { color: rgb(0, 128, 0); }
.nest { outline-color: rgb(255, 0, 0); }
.dark-probe { @media (--dark) { background-color: rgb(0, 128, 0); } }`)
	nested := ownstyle.Must("own-nested", ownstyle.KindScoped, `:scope { outline-color: rgb(0, 128, 0); }`)
	screenB := ownstyle.Must("own-screen-b", ownstyle.KindScoped, `.owned-b { background-color: rgb(0, 128, 0); }`)
	otherStyle := ownstyle.Must("own-other", ownstyle.KindScoped, `.owned-o { background-color: rgb(0, 128, 0); }`)

	aside := app.NewOutlet("aside", app.OutletOptions{Default: htmlComp(`<p>aside</p>`)})
	layout := app.NewLayout("owned", app.LayoutSpec{Style: layoutStyle, Outlets: []*app.Outlet{aside}},
		func(_ context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(l.Primary(), l.Place(aside))
		})
	other := app.NewLayout("other", app.LayoutSpec{Style: otherStyle},
		func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() })
	a := app.NewApp("owned")
	a.RegisterScreen(app.NewScreen("/plain", htmlComp(`<p id="plain">plain</p><a id="goA" href="/styled/a">a</a>`)).WithTitle("Plain"), nil)
	a.RegisterScreen(app.NewScreen("/styled/a", htmlComp(`<p class="owned" id="slot">slot</p>`+
		`<div data-cui-internal><p class="owned" id="internal-own">i</p><p class="app-probe" id="internal-app">i</p></div>`+
		`<p class="app-probe" id="app">app</p><p class="tie" id="tie-in">tie</p><p class="tie2" id="tie2-in">tie</p>`+
		`<div data-cui-internal data-cui-comp="tie-kit"><p class="tie" id="tie-out">k</p></div>`+
		`<div data-cui-internal data-cui-comp="a-kit"><p class="tie2" id="tie2-out">k</p></div>`+
		`<p class="dark-probe" id="dark">dark</p>`+
		string(nested.Scope(`<section class="nest owned" id="nested-root"><p class="owned" id="nested-child">n</p></section>`))+
		`<a id="goB" href="/styled/b">b</a>`)).WithTitle("A"), layout)
	a.RegisterScreen(app.NewScreen("/styled/b", htmlComp(`<p class="owned-b" id="b">b</p><a id="goOther" href="/other">other</a>`)).WithStyle(screenB).WithTitle("B"), layout)
	a.RegisterScreen(app.NewScreen("/other", htmlComp(`<p class="owned-o" id="other">other</p>`)).WithTitle("Other"), other)
	a.RegisterScreen(app.NewScreen("/styled/lazy", htmlComp(`<p id="lazy">lazy</p>`)).WithTitle("Lazy"), layout)
	return e2eServer(t, New(a))
}

func wantOwnProp(t *testing.T, ctx context.Context, prop string, want map[string]string) {
	t.Helper()
	ids := slices.Sorted(maps.Keys(want))
	got := e2eEval[map[string]string](t, ctx, `Object.fromEntries(['`+strings.Join(ids, `','`)+`'].map(id => [id, getComputedStyle(document.getElementById(id))['`+prop+`']]))`)
	for id, w := range want {
		wantEqual(t, got[id], w, prop+" #"+id)
	}
}

func TestAppStyleReachesEveryHead(t *testing.T) {
	registry.IsolateForTest(t)
	ownstyle.Must("app", ownstyle.KindApp, ".x { gap: 1px; }")
	a := app.NewApp("appstyle")
	a.RegisterScreen(app.NewScreen("/", htmlComp(`<p>no markers</p>`)).WithTitle("Home"), nil)
	ds := New(a)
	if !blocksOn(getOK(t, ds, "/"), "app") {
		t.Error("page with no markers must carry app style")
	}
	wantContains(t, ds.componentCSSTags(`<p>no markers</p>`, false), `href="/__gofastr/comp/app.css?v=`)
}

func TestOwnedStyleScopeInBrowser(t *testing.T) {
	srv, ctx := ownedStyleServer(t), e2eExecCtx(t)
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL+"/styled/a"), chromedp.WaitVisible(chromedp.ID(`slot`)),
		chromedp.Evaluate[chromedp.Void](`document.documentElement.setAttribute('data-color-scheme','light')`))
	wantOwnProp(t, ctx, "backgroundColor", map[string]string{
		"slot": ownGreen, "nested-root": ownGreen, "nested-child": ownNone,
		"internal-own": ownNone, "app": ownBlue, "internal-app": ownNone, "dark": ownNone,
	})
	wantOwnProp(t, ctx, "outlineColor", map[string]string{"nested-root": ownGreen})
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.documentElement.setAttribute('data-color-scheme','dark')`))
	wantOwnProp(t, ctx, "backgroundColor", map[string]string{"dark": ownGreen})
}

func TestOwnedRuleWinsAgainstMoreSpecificKit(t *testing.T) {
	srv, ctx := ownedStyleServer(t), e2eExecCtx(t)
	t.Run("ssr-head", func(t *testing.T) {
		var href string
		chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/styled/a"), chromedp.WaitVisible(chromedp.ID(`slot`)),
			chromedptest.EvalInto(`(document.querySelector('[data-cui-bundle*="own-layout"]') || {getAttribute: () => ''}).getAttribute('data-cui-bundle')`, &href))
		ak, own, tk := strings.Index(href, "a-kit"), strings.Index(href, "own-layout"), strings.Index(href, "tie-kit")
		if ak < 0 || tk < 0 || !(ak < own && own < tk) {
			t.Fatalf("want bundle ordering a-kit < own-layout < tie-kit, got %q", href)
		}
		wantOwnProp(t, ctx, "color", map[string]string{"tie-in": ownGreen, "tie2-in": ownGreen, "tie-out": ownRed, "tie2-out": ownRed})
	})
	t.Run("runtime-load-after", func(t *testing.T) {
		chromedptest.MustDof(t, ctx, "lazy kit load",
			chromedp.Navigate(srv.URL+"/styled/lazy"), chromedp.WaitVisible(chromedp.ID(`lazy`)),
			chromedp.Evaluate[chromedp.Void](`(() => {
				if (document.querySelector('link[href*="tie-kit"], [data-cui-bundle*="tie-kit"]')) return 'kit already in head';
				const p = document.getElementById('lazy');
				p.insertAdjacentHTML('afterend', window.__gofastr._html('<p class="tie" id="lazy-in">t</p><div data-cui-internal data-cui-comp="tie-kit"><p class="tie" id="lazy-out">k</p></div>'));
				window.__gofastr.scanAndLoadCSS(p.parentNode); return 'ok';
			})()`),
			e2ePoll(`getComputedStyle(document.getElementById('lazy-out')).color === '`+ownRed+`'`, 10*time.Second))
		order := e2eEval[[]string](t, ctx, `[...document.querySelectorAll('link[rel=stylesheet], style[data-cui-bundle]')].map(l => l.href || l.getAttribute('data-cui-bundle')).filter(h => h.includes('own-layout') || h.includes('tie-kit'))`)
		if len(order) != 2 || !strings.Contains(order[0], "own-layout") || !strings.Contains(order[1], "tie-kit") {
			t.Fatalf("want kit link after owned sheet, got %q", order)
		}
		wantOwnProp(t, ctx, "color", map[string]string{"lazy-in": ownGreen, "lazy-out": ownRed})
	})
}

func TestOwnedStylesLoadOnSoftNav(t *testing.T) {
	srv, ctx := ownedStyleServer(t), e2eExecCtx(t)
	var ok bool
	chromedptest.MustDof(t, ctx, "navigate plain",
		chromedp.Navigate(srv.URL+"/plain"), chromedp.WaitVisible(chromedp.ID(`goA`)),
		chromedptest.EvalInto(`window.__stay = 1; !document.querySelector('link[href*="own-"]')`, &ok))
	wantEqual(t, ok, true, "plain page has no owned sheet")
	for _, s := range []struct {
		link, probe string
		envelope    bool
	}{{"#goA", "slot", false}, {"#goB", "b", false}, {"#goOther", "other", true}} {
		if s.envelope {
			chromedptest.MustDof(t, ctx, "envelope hook", e2ePoll(`!!window.__gofastr._navHooks?.envelope`, 10*time.Second))
		}
		chromedptest.MustDof(t, ctx, "nav "+s.link,
			chromedp.Click(chromedp.CSS(s.link)), chromedp.WaitVisible(chromedp.CSS(`#`+s.probe)),
			e2ePoll(`getComputedStyle(document.getElementById('`+s.probe+`')).backgroundColor === '`+ownGreen+`'`, 10*time.Second))
		wantEqual(t, e2eEval[int](t, ctx, `window.__stay || 0`), 1, s.link+" stayed client-side")
	}
}

func TestCrossShellNavigationRaisesNoPolicyViolation(t *testing.T) {
	skipShortBrowser(t)
	for _, tc := range []struct {
		name, from, to, probe string
		envelope              bool
	}{{"envelope navigator", "/styled/b", "/other", "other", true}, {"core navigator", "/other", "/styled/b", "b", false}} {
		t.Run(tc.name, func(t *testing.T) {
			srv, ctx := ownedStyleServer(t), e2eExecCtx(t)
			probe := `document.getElementById('` + tc.probe + `')`
			var got struct {
				Path, Styled   string
				Soft, Envelope bool
				Violations     []string
			}
			chromedptest.MustDof(t, ctx, "cross-shell nav",
				e2eInitScript(`window.__v=[];document.addEventListener('securitypolicyviolation',e=>window.__v.push(e.violatedDirective+' '+e.blockedURI),true);`),
				chromedp.Navigate(srv.URL+tc.from), chromedp.WaitReady(chromedp.CSS(`main`)),
				e2ePoll(`!!(window.__gofastr && window.__gofastr.navigate) && document.readyState === 'complete'`, 10*time.Second),
				chromedp.Sleep(200*time.Millisecond),
				chromedp.Evaluate[chromedp.Void](`window.__sameDocument = 1; window.__gofastr.navigate('`+tc.to+`')`),
				e2ePoll(`!!`+probe+` && getComputedStyle(`+probe+`).backgroundColor === '`+ownGreen+`'`, 10*time.Second),
				chromedp.Sleep(200*time.Millisecond),
				chromedptest.EvalInto(`({Path: location.pathname, Soft: window.__sameDocument === 1, Envelope: performance.getEntriesByType('resource').some(e => e.name.includes('/runtime/envelope')), Styled: `+probe+` ? getComputedStyle(`+probe+`).backgroundColor : '', Violations: window.__v})`, &got))
			wantEqual(t, got.Path, tc.to, "path")
			wantEqual(t, got.Soft, true, "soft nav")
			wantEqual(t, got.Envelope, tc.envelope, "envelope loaded")
			wantEqual(t, got.Styled, ownGreen, "destination styled")
			wantEqual(t, len(got.Violations), 0, "CSP violations")
		})
	}
}

// --- PWA full Chrome lifecycle ---

type pwaLab struct {
	ctx         context.Context
	addr, base  string
	current     atomic.Pointer[UIHost]
	partialHits atomic.Int64
}

func pwaHost(extraCSS string) *UIHost {
	a := app.NewApp("PWA Demo")
	a.Register("/", &plainComp{}, nil)
	a.Register("/other", &plainComp{}, nil)
	opts := []Option{WithPWA(PWAConfig{ThemeColor: "#112233"})}
	if extraCSS != "" {
		opts = append(opts, WithCustomCSS(extraCSS))
	}
	return New(a, opts...)
}

func (l *pwaLab) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Gofastr-Navigate") == "1" {
		l.partialHits.Add(1)
	}
	l.current.Load().ServeHTTP(w, r)
}

func (l *pwaLab) load(t *testing.T, url, step string) {
	t.Helper()
	chromedptest.MustDof(t, l.ctx, step, chromedp.Navigate(url), chromedp.WaitReady(chromedp.CSS("body")))
}

func (l *pwaLab) cacheKeys(t *testing.T) []string {
	t.Helper()
	chromedptest.MustDo(t, l.ctx, chromedp.Evaluate[chromedp.Void](`caches.keys().then(k => { window.__ck = k; }); true`),
		e2ePoll(`Array.isArray(window.__ck)`, 10*time.Second))
	keys := e2eEval[[]string](t, l.ctx, `window.__ck`)
	chromedptest.MustDo(t, l.ctx, chromedp.Evaluate[chromedp.Void](`delete window.__ck; true`))
	return keys
}

func (l *pwaLab) deployV2(t *testing.T) *http.Server {
	l.current.Store(pwaHost("/* v2 */"))
	var ln2 net.Listener
	var err error
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		if ln2, err = net.Listen("tcp", l.addr); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("rebind %s: %v", l.addr, err)
		}
	}
	srv2 := &http.Server{Handler: http.HandlerFunc(l.serve)}
	go srv2.Serve(ln2)
	l.load(t, l.base+"/", "v2 navigate")
	chromedptest.MustDof(t, l.ctx, "v2 cache", e2ePoll(`(function(){ caches.keys().then(k => { window.__n = k.length; }); return window.__n === 2; })()`, 30*time.Second))
	return srv2
}

func (l *pwaLab) waitV1CacheRemoved(t *testing.T, v1Cache string) {
	for deadline := time.Now().Add(30 * time.Second); ; {
		chromedptest.MustDof(t, l.ctx, "release/return",
			chromedp.Navigate("about:blank"), chromedp.Sleep(500*time.Millisecond),
			chromedp.Navigate(l.base+"/"), chromedp.WaitReady(chromedp.CSS("body")))
		keys := l.cacheKeys(t)
		if len(keys) == 1 {
			if keys[0] == v1Cache || !strings.HasPrefix(keys[0], "gofastr-pwa-pwa-demo.") {
				t.Fatalf("unexpected surviving cache: %v (v1=%s)", keys, v1Cache)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("old cache never cleaned up: %v", keys)
		}
	}
}

func TestPWAChromeE2E(t *testing.T) {
	skipShortBrowser(t)
	l := &pwaLab{}
	l.current.Store(pwaHost(""))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l.addr, l.base = ln.Addr().String(), "http://"+ln.Addr().String()
	srv := &http.Server{Handler: http.HandlerFunc(l.serve)}
	go srv.Serve(ln)
	l.ctx = chromedptest.Context(t, chromedptest.Timeout(120*time.Second))

	l.load(t, l.base+"/", "navigate")
	wantEqual(t, e2eEval[bool](t, l.ctx, `!!document.querySelector('link[rel="manifest"][href="/manifest.webmanifest"]')`), true, "manifest link")
	chromedptest.MustDo(t, l.ctx, chromedp.Evaluate[chromedp.Void](`fetch('/manifest.webmanifest').then(r => r.json()).then(m => { window.__m = m; }); true`),
		e2ePoll(`!!window.__m`, 10*time.Second))
	m := e2eEval[map[string]any](t, l.ctx, `window.__m`)
	if m["name"] != "PWA Demo" || m["start_url"] != "/" || m["scope"] != "/" || m["display"] != "standalone" || m["theme_color"] != "#112233" {
		t.Errorf("manifest metadata wrong: %v", m)
	}
	chromedptest.MustDof(t, l.ctx, "SW controller", e2ePoll(`!!(navigator.serviceWorker && navigator.serviceWorker.controller)`, 30*time.Second))

	chromedptest.MustDo(t, l.ctx, chromedp.Evaluate[chromedp.Void](
		`fetch('/other',{headers:{'X-Gofastr-Navigate':'1','X-Gofastr-Markup':'2','X-Gofastr-From':'/'}}).then(r=>{window.__p1=r.headers.get('X-Gofastr-Partial');}).then(()=>fetch('/other',{headers:{'X-Gofastr-Navigate':'1','X-Gofastr-Markup':'2','X-Gofastr-From':'/'}})).then(r=>{window.__p2=r.headers.get('X-Gofastr-Partial');}); true`),
		e2ePoll(`!!window.__p2`, 10*time.Second))
	wantEqual(t, e2eEval[string](t, l.ctx, `window.__p1`), "true", "partial 1")
	wantEqual(t, e2eEval[string](t, l.ctx, `window.__p2`), "true", "partial 2")
	wantEqual(t, l.partialHits.Load(), int64(2), "partial server hits")

	v1Keys := l.cacheKeys(t)
	if len(v1Keys) != 1 || !strings.HasPrefix(v1Keys[0], "gofastr-pwa-pwa-demo.") {
		t.Fatalf("expected one owned cache, got %v", v1Keys)
	}
	if err := srv.Close(); err != nil {
		t.Fatal(err)
	}
	l.load(t, l.base+"/other", "offline navigation")
	wantContains(t, e2eEval[string](t, l.ctx, `document.body.innerText`), "You're offline")

	srv2 := l.deployV2(t)
	defer srv2.Close()
	l.waitV1CacheRemoved(t, v1Keys[0])
}

// --- Scoped theme dark mode & nested options ---

func themeOptServer(t *testing.T, th style.Theme, body string) *httptest.Server {
	t.Helper()
	a := app.NewApp("themeopt").WithTheme(th)
	a.RegisterScreen(app.NewScreen("/", htmlComp(body)).WithTitle("theme options"), nil)
	return e2eServer(t, New(a))
}

func assertThemeOptPairs(t *testing.T, body, waitID, p1, p2 string, want map[string]string) {
	t.Helper()
	srv, ctx := themeOptServer(t, theme.Default(), body), e2eExecCtx(t)
	ids := slices.Sorted(maps.Keys(want))
	var got map[string]string
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(waitID)),
		chromedptest.EvalInto(fmt.Sprintf(`Object.fromEntries(['%s'].map(id => { const cs = getComputedStyle(document.getElementById(id)); return [id, cs.getPropertyValue('%s').trim() + '|' + cs.getPropertyValue('%s').trim()]; }))`, strings.Join(ids, "','"), p1, p2), &got))
	for id, w := range want {
		wantEqual(t, got[id], minify.ServedCSS(w), id)
	}
}

func TestScopedDarkModeFollowsTheDocument(t *testing.T) {
	skipShortBrowser(t)
	root, scoped := theme.Default(), theme.Default()
	scoped.Colors.Primary = style.Color{Name: "primary", Value: "#7C3AED"}
	scoped.Colors.Background = style.Color{Name: "background", Value: "#F0FDF4"}
	scoped.DarkColors["background"] = "#052E16"
	ref := style.RegisterThemeOverride(scoped)

	srv := themeOptServer(t, root, fmt.Sprintf(`<div class="%s"><p id="in-scope">scoped</p></div><p id="out-of-scope">root</p>`, ref.Class()))
	ctx := e2eExecCtx(t)
	var vars map[string]string
	chromedptest.MustDof(t, ctx, "light",
		chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`in-scope`)),
		chromedp.Evaluate[chromedp.Void](`document.documentElement.setAttribute('data-color-scheme','light')`),
		chromedptest.EvalInto(`({in: getComputedStyle(document.getElementById('in-scope')).getPropertyValue('--color-background').trim()})`, &vars))
	wantEqual(t, vars["in"], "#F0FDF4", "light scoped background")

	chromedptest.MustDof(t, ctx, "dark",
		chromedp.Evaluate[chromedp.Void](`document.documentElement.setAttribute('data-color-scheme','dark')`),
		chromedptest.EvalInto(`({in: getComputedStyle(document.getElementById('in-scope')).getPropertyValue('--color-background').trim(), out: getComputedStyle(document.getElementById('out-of-scope')).getPropertyValue('--color-background').trim()})`, &vars))
	wantEqual(t, vars["in"], "#052E16", "dark scoped background")
	if !strings.EqualFold(vars["out"], root.DarkColors["background"]) {
		t.Errorf("dark root background = %q, want %s", vars["out"], root.DarkColors["background"])
	}
}

func TestNestedScopedThemeOptionsWinByProximity(t *testing.T) {
	skipShortBrowser(t)
	refA := style.RegisterThemeOverride(theme.Default(theme.Overrides{
		Primary: "#7C3AED", Dark: &theme.Overrides{},
		Components: theme.ComponentOptions{Density: theme.Compact, Button: theme.ButtonOptions{Treatment: theme.Outline, Radius: theme.Square}},
	}))
	refB := style.RegisterThemeOverride(theme.Default(theme.Overrides{
		Primary: "#0EA5E9", Dark: &theme.Overrides{},
		Components: theme.ComponentOptions{Density: theme.Comfortable, Button: theme.ButtonOptions{Treatment: theme.Filled, Radius: theme.Pill}},
	}))
	body := fmt.Sprintf(`<div class="%s"><p id="probe-a1">A</p><div class="%s"><p id="probe-b">B</p><div class="%s"><p id="probe-a2">A2</p></div></div></div>`, refA.Class(), refB.Class(), refA.Class())
	assertThemeOptPairs(t, body, "probe-a2", "--fui-button-radius", "--fui-density-control-h", map[string]string{
		"probe-a1": "0|36px", "probe-b": "9999px|44px", "probe-a2": "0|36px",
	})
}

func TestNestedFieldOptionsWinByProximity(t *testing.T) {
	skipShortBrowser(t)
	refA := style.RegisterThemeOverride(theme.Default(theme.Overrides{
		Primary: "#7C3AED", Dark: &theme.Overrides{},
		Components: theme.ComponentOptions{Field: theme.FieldOptions{Layout: theme.Stacked, Radius: theme.FieldSquare}},
	}))
	refB := style.RegisterThemeOverride(theme.Default(theme.Overrides{
		Primary: "#0EA5E9", Dark: &theme.Overrides{},
		Components: theme.ComponentOptions{Field: theme.FieldOptions{Layout: theme.Inline, Radius: theme.FieldRound}},
	}))
	body := fmt.Sprintf(`<div class="%s"><p id="fprobe-a">A</p><div class="%s"><p id="fprobe-b">B</p></div></div>`, refA.Class(), refB.Class())
	assertThemeOptPairs(t, body, "fprobe-b", "--fui-field-columns", "--fui-field-radius", map[string]string{
		"fprobe-a": "minmax(0, 1fr)|0", "fprobe-b": "minmax(8rem, 1fr) minmax(0, 3fr)|8px",
	})
}

// --- Trusted Types enforcement ---

func TestRuntimeSwapsUnderTrustedTypes(t *testing.T) {
	registry.IsolateForTest(t)
	aside := app.NewOutlet("aside", app.OutletOptions{Default: htmlComp(`<p id="aside">aside</p>`)})
	shell := app.NewLayout("tt-shell", app.LayoutSpec{Outlets: []*app.Outlet{aside}},
		func(_ context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(l.Primary(), l.Place(aside))
		})
	other := app.NewLayout("tt-other", app.LayoutSpec{}, func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() })
	a := app.NewApp("tt")
	a.RegisterScreen(app.NewScreen("/", htmlComp(`<p id="home">home</p><div id="poll" data-cui-poll="5s" data-cui-poll-src="/frag">waiting</div><div id="sig" data-cui-signal="tt" data-cui-signal-mode="html"></div><a id="goB" href="/b">b</a>`)).WithTitle("Home"), shell)
	a.RegisterScreen(app.NewScreen("/b", htmlComp(`<p id="b">b</p><a id="goC" href="/c">c</a>`)).WithTitle("B"), shell)
	a.RegisterScreen(app.NewScreen("/c", htmlComp(`<p id="c">c</p>`)).WithTitle("C"), other)

	mux := http.NewServeMux()
	mux.HandleFunc("/frag", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<span id="polled">polled</span>`))
	})
	mux.Handle("/", New(a))
	srv := e2eServer(t, middleware.SecurityHeaders(middleware.SecurityHeadersConfig{})(mux))

	resp, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	wantContains(t, resp.Header.Get("Content-Security-Policy"), "require-trusted-types-for 'script'")

	ctx := e2eExecCtx(t)
	wait := func(js string) chromedp.Action[chromedp.Void] { return e2ePoll(js, 15*time.Second) }
	var got struct {
		Path     string
		Soft     bool
		Problems []string
	}
	chromedptest.MustDof(t, ctx, "drive runtime",
		e2eInitScript(`window.__tt=[];document.addEventListener('securitypolicyviolation',e=>__tt.push(e.violatedDirective+' '+e.blockedURI+' '+e.sample),true);addEventListener('error',e=>__tt.push('error '+e.message));addEventListener('unhandledrejection',e=>__tt.push('rejection '+(e.reason&&e.reason.message||e.reason)));`),
		chromedp.Navigate(srv.URL+"/"),
		wait(`!!(window.__gofastr && window.__gofastr.navigate) && document.readyState === 'complete'`),
		chromedp.Evaluate[chromedp.Void](`window.__soft = 1`),
		wait(`!!document.getElementById('polled')`),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.setSignal('tt', '<b id="sigb">bold</b>')`),
		wait(`!!document.getElementById('sigb')`),
		chromedp.Click(chromedp.CSS(`#goB`)), wait(`!!document.getElementById('b') && location.pathname === '/b'`),
		chromedp.Click(chromedp.CSS(`#goC`)), wait(`!!document.getElementById('c') && location.pathname === '/c'`),
		chromedp.Evaluate[chromedp.Void](`history.back()`), wait(`!!document.getElementById('b') && location.pathname === '/b'`),
		chromedp.Evaluate[chromedp.Void](`history.back()`), wait(`!!document.getElementById('home') && location.pathname === '/'`),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`({Path: location.pathname, Soft: window.__soft === 1, Problems: window.__tt})`, &got))
	wantEqual(t, got.Soft, true, "stayed in runtime")
	if len(got.Problems) > 0 {
		t.Errorf("Trusted Types violations/errors:\n%s", strings.Join(got.Problems, "\n"))
	}
	wantEqual(t, e2eEval[string](t, ctx, `(() => { try { document.createElement('div').innerHTML = '<i>x</i>'; return 'accepted'; } catch (e) { return 'refused'; } })()`), "refused", "raw innerHTML refused")
}

type sharedCSRFHarness struct {
	srv             *httptest.Server
	sharedNavHeader atomic.Int32
	signHits        atomic.Int32
	lastSignStatus  atomic.Int32
}

func newSharedCSRFHarness(t *testing.T) *sharedCSRFHarness {
	t.Helper()
	aside := app.NewOutlet("aside", app.OutletOptions{Default: htmlComp(`<p>aside</p>`)})
	envLayout := app.NewLayout("private-env", app.LayoutSpec{Outlets: []*app.Outlet{aside}},
		func(_ context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(l.Primary(), l.Place(aside))
		})
	plainLayout := app.NewLayout("private-plain", app.LayoutSpec{},
		func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() })
	sharedLayout := app.NewLayout("public-shared", app.LayoutSpec{},
		func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() })

	a := app.NewApp("shared-csrf")
	a.RegisterScreen(app.NewScreen("/private", htmlComp(`<a id="to-shared" href="/shared">Shared</a>`)).WithTitle("Private"), plainLayout)
	a.RegisterScreen(app.NewScreen("/open", htmlComp(`<a id="to-shared" href="/shared">Shared</a>`)).WithTitle("Open"), plainLayout)
	a.RegisterScreen(app.NewScreen("/private-env", htmlComp(`<a id="to-shared" href="/shared">Shared</a>`)).WithTitle("PrivateEnv"), envLayout)
	a.Register("/shared-a", htmlComp(`<a id="to-shared" href="/shared">Shared</a>`), plainLayout, app.Shared(app.SharedPage{}))
	a.Register("/shared", htmlComp(
		`<form id="sign" method="post" action="/sign"><input name="name" value="ana"><button id="send" type="submit" name="how" value="ink">Sign</button></form>`,
	), sharedLayout, app.Shared(app.SharedPage{}))

	h := &sharedCSRFHarness{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /sign", func(w http.ResponseWriter, r *http.Request) {
		n := h.signHits.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<!doctype html><html><body><p id="signed">signed %d by %s with %s</p></body></html>`, n, r.FormValue("name"), r.FormValue("how"))
	})
	ds := New(a)
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/shared" && r.Header.Get("X-Gofastr-Navigate") != "" {
			h.sharedNavHeader.Add(1)
		}
		ds.ServeHTTP(w, r)
	}))
	csrfHandler := middleware.CSRF(middleware.CSRFConfig{
		SecretKey: []byte("0123456789abcdef0123456789abcdef"),
		Skip:      func(r *http.Request) bool { return r.URL.Path == "/open" },
	})(mux)
	h.srv = e2eServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/sign" {
			csrfHandler.ServeHTTP(w, r)
			return
		}
		sw := &statusCaptureWriter{ResponseWriter: w, code: http.StatusOK}
		csrfHandler.ServeHTTP(sw, r)
		h.lastSignStatus.Store(int32(sw.code))
	}))
	return h
}

func (h *sharedCSRFHarness) runCase(t *testing.T, name, start string) {
	t.Helper()
	beforeHits := h.signHits.Load()
	h.lastSignStatus.Store(0)
	ctx := e2eExecCtx(t)
	wait := func(js string) chromedp.Action[chromedp.Void] { return e2ePoll(js, 10*time.Second) }
	var got struct {
		Soft   bool
		Signed string
	}
	chromedptest.MustDof(t, ctx, name+" nav",
		chromedp.Navigate(h.srv.URL+start),
		wait(`!!(window.__gofastr && window.__gofastr.navigate) && !!document.getElementById('to-shared')`),
		chromedp.Evaluate[chromedp.Void](`window.__sameDoc = 1`),
		chromedp.Click(chromedp.ID(`to-shared`)),
		wait(`location.pathname === '/shared' && !!document.getElementById('send')`),
		chromedptest.EvalInto(`window.__sameDoc === 1`, &got.Soft),
		chromedp.Click(chromedp.ID(`send`)),
	)
	for deadline := time.Now().Add(10 * time.Second); h.lastSignStatus.Load() == 0 && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
	if code := h.lastSignStatus.Load(); code != http.StatusOK {
		t.Fatalf("POST /sign status = %d, want 200", code)
	}
	chromedptest.MustDof(t, ctx, name+" result",
		chromedp.WaitVisible(chromedp.ID(`signed`)),
		chromedptest.EvalInto(`document.getElementById('signed').textContent`, &got.Signed),
	)
	wantEqual(t, got.Soft, true, "cross-layout nav stayed soft")
	if !strings.Contains(got.Signed, "by ana with ink") {
		t.Fatalf("signed = %q, want 'by ana with ink'", got.Signed)
	}
	if hits := h.signHits.Load() - beforeHits; hits != 1 {
		t.Fatalf("POST /sign hit %d times, want 1", hits)
	}
}

func TestCrossShellToSharedNativeFormSubmitsWithCSRF(t *testing.T) {
	skipShortBrowser(t)
	registry.IsolateForTest(t)
	h := newSharedCSRFHarness(t)

	warmResp, err := http.Get(h.srv.URL + "/shared")
	if err != nil {
		t.Fatal(err)
	}
	warmResp.Body.Close()
	if warmResp.Header.Get("ETag") == "" {
		t.Fatal("/shared did not serve a shared cached document (missing ETag)")
	}

	for _, tc := range []struct {
		name, start string
	}{
		{"core nav from non-shared page with CSRF meta", "/private"},
		{"envelope nav from non-shared page with CSRF meta", "/private-env"},
		{"core nav from non-shared page without CSRF meta hydrates via visitor", "/open"},
		{"core nav from shared page with visitor.js loaded does not double submit", "/shared-a"},
	} {
		t.Run(tc.name, func(t *testing.T) { h.runCase(t, tc.name, tc.start) })
	}
	if n := h.sharedNavHeader.Load(); n != 0 {
		t.Fatalf("/shared received X-Gofastr-Navigate %d times; GET must stay CDN-cacheable", n)
	}
}

func TestAdoptVisitorBoundedAndScopedToSharedPages(t *testing.T) {
	skipShortBrowser(t)
	registry.IsolateForTest(t)

	plainA := app.NewLayout("adopt-a", app.LayoutSpec{}, func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() })
	plainB := app.NewLayout("adopt-b", app.LayoutSpec{}, func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() })
	sharedL := app.NewLayout("adopt-shared", app.LayoutSpec{}, func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() })

	a := app.NewApp("adopt-visitor-bounded")
	a.RegisterScreen(app.NewScreen("/start", htmlComp(
		`<a id="to-shared" href="/shared">Shared</a><a id="to-other" href="/other">Other</a>`,
	)).WithTitle("Start"), plainA)
	a.RegisterScreen(app.NewScreen("/other", htmlComp(
		`<p id="other-page">other ok</p><a id="back-start" href="/start">Start</a>`,
	)).WithTitle("Other"), plainB)
	a.Register("/shared", htmlComp(
		`<p id="shared-page">shared ok</p><a id="to-start" href="/start">Start</a><form id="sign" method="post" action="/sign"><input name="name" value="ana"><button id="send" type="submit">Sign</button></form>`,
	), sharedL, app.Shared(app.SharedPage{}))

	var visitorHits atomic.Int32
	var signHits atomic.Int32
	stallHit := make(chan struct{}, 4)
	releaseStall := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseStall) }) }
	t.Cleanup(release)

	mux := http.NewServeMux()
	mux.HandleFunc("POST /sign", func(w http.ResponseWriter, r *http.Request) {
		signHits.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<!doctype html><html><body><p id="signed">signed %s</p></body></html>`, r.FormValue("name"))
	})
	ds := New(a)
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == visitorScriptPath && visitorHits.Add(1) == 1 {
			select {
			case stallHit <- struct{}{}:
			default:
			}
			select {
			case <-releaseStall:
			case <-r.Context().Done():
				return
			}
		}
		ds.ServeHTTP(w, r)
	}))
	srv := e2eServer(t, middleware.CSRF(middleware.CSRFConfig{
		SecretKey: []byte("0123456789abcdef0123456789abcdef"),
	})(mux))

	t.Run("non-shared navigation does not wait on stalled visitor.js", func(t *testing.T) {
		ctx := e2eExecCtx(t)
		wait := func(js string, d time.Duration) chromedp.Action[chromedp.Void] { return e2ePoll(js, d) }
		chromedptest.MustDof(t, ctx, "start stall",
			chromedp.Navigate(srv.URL+"/start"),
			wait(`!!(window.__gofastr && window.__gofastr.navigate) && !!document.getElementById('to-shared')`, 10*time.Second),
			chromedp.Click(chromedp.ID(`to-shared`)),
		)
		select {
		case <-stallHit:
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for stalled /__gofastr/visitor.js request")
		}
		// While visitor.js is still stalled, navigating to /other (non-shared) must complete promptly (< 3s).
		chromedptest.MustDof(t, ctx, "non-shared bypasses stalled visitor",
			chromedp.Click(chromedp.ID(`to-other`)),
			wait(`location.pathname === '/other' && !!document.getElementById('other-page')`, 3*time.Second),
		)
	})

	t.Run("stalled visitor.js times out and retries cleanly on next shared navigation", func(t *testing.T) {
		visitorHits.Store(0)
		signHits.Store(0)
		ctx := e2eExecCtx(t)
		wait := func(js string, d time.Duration) chromedp.Action[chromedp.Void] { return e2ePoll(js, d) }
		chromedptest.MustDof(t, ctx, "stalled shared nav completes after bounded timeout",
			chromedp.Navigate(srv.URL+"/start"),
			wait(`!!(window.__gofastr && window.__gofastr.navigate) && !!document.getElementById('to-shared')`, 10*time.Second),
			chromedp.Click(chromedp.ID(`to-shared`)),
			wait(`location.pathname === '/shared' && !!document.getElementById('shared-page')`, 9*time.Second),
		)
		// Stalled script element must have been removed so a later navigation can retry cleanly.
		if has := e2eEval[bool](t, ctx, `!!document.querySelector('script[data-cui-visitor]')`); has {
			t.Fatal("timed-out script[data-cui-visitor] was left in document.head")
		}
		release()
		chromedptest.MustDof(t, ctx, "retry loads visitor.js and submits form",
			chromedp.Click(chromedp.ID(`to-start`)),
			wait(`location.pathname === '/start' && !!document.getElementById('to-shared')`, 10*time.Second),
			chromedp.Click(chromedp.ID(`to-shared`)),
			wait(`location.pathname === '/shared' && !!document.querySelector('script[data-cui-visitor]')`, 10*time.Second),
			chromedp.Click(chromedp.ID(`send`)),
			chromedp.WaitVisible(chromedp.ID(`signed`)),
		)
		if got := signHits.Load(); got != 1 {
			t.Fatalf("POST /sign hits = %d, want 1", got)
		}
	})
}

func TestAdoptedVisitorScriptLeavesWidgetsToTheServer(t *testing.T) {
	skipShortBrowser(t)
	registry.IsolateForTest(t)
	widget.IsolateForTest(t)
	layout := func(name string) *app.Layout {
		return app.NewLayout(name, app.LayoutSpec{}, func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() })
	}
	a := app.NewApp("adopted-widgets")
	a.RegisterScreen(app.NewScreen("/open", htmlComp(`<a id="to-shared" href="/shared">Shared</a>`)).WithTitle("Open"), layout("open"))
	a.Register("/shared", htmlComp(`<p id="shared-page">shared</p>`), layout("shared"), app.Shared(app.SharedPage{}))
	ds, routes := New(a), router.New()
	ds.Mount(routes)
	ds.ValidateBoot() // registers the toast stack, a widget on every page
	var asked atomic.Int32
	srv := e2eServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/__gofastr/widgets" && asked.Add(1) == 1 {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		routes.ServeHTTP(w, r)
	}))
	ctx := e2eExecCtx(t)
	chromedptest.MustDof(t, ctx, "open", chromedp.Navigate(srv.URL+"/open"),
		e2ePoll(`!!(window.__gofastr && window.__gofastr.navigate) && !!document.getElementById('to-shared')`, 10*time.Second))
	eventually(t, "the first page asks for its widgets", func() bool { return asked.Load() == 1 })
	chromedptest.MustDof(t, ctx, "the shared page gets the widgets the first page missed",
		chromedp.Click(chromedp.ID(`to-shared`)),
		e2ePoll(`!!document.querySelector('script[data-cui-visitor]') && !!document.getElementById('shared-page')`, 10*time.Second),
		e2ePoll(`Object.keys(window.__gofastr._widgetCatalog || {}).length > 0`, 5*time.Second))
}

func TestVisitorCancelsReplayWhenSubmitterDetaches(t *testing.T) {
	skipShortBrowser(t)
	registry.IsolateForTest(t)

	sharedL := app.NewLayout("detach-shared", app.LayoutSpec{}, func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() })
	a := app.NewApp("visitor-detach-submitter")
	a.Register("/shared", htmlComp(
		`<form id="sign" method="post" action="/default-action"><input name="name" value="ana"><button id="alt" type="submit" formaction="/alt-action" name="how" value="alt">Alt</button></form>`,
	), sharedL, app.Shared(app.SharedPage{}))

	var defaultHits, altHits atomic.Int32
	visitorEntered := make(chan struct{}, 2)
	releaseVisitor := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseVisitor) }) }
	t.Cleanup(release)

	mux := http.NewServeMux()
	mux.HandleFunc("POST /default-action", func(w http.ResponseWriter, r *http.Request) {
		defaultHits.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, `<!doctype html><html><body><p id="done">default</p></body></html>`)
	})
	mux.HandleFunc("POST /alt-action", func(w http.ResponseWriter, r *http.Request) {
		altHits.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, `<!doctype html><html><body><p id="done">alt</p></body></html>`)
	})
	ds := New(a)
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == visitorPath {
			select {
			case visitorEntered <- struct{}{}:
			default:
			}
			select {
			case <-releaseVisitor:
			case <-r.Context().Done():
				return
			}
		}
		ds.ServeHTTP(w, r)
	}))
	srv := e2eServer(t, middleware.CSRF(middleware.CSRFConfig{
		SecretKey: []byte("0123456789abcdef0123456789abcdef"),
	})(mux))

	ctx := e2eExecCtx(t)
	chromedptest.MustDof(t, ctx, "click submitter on cold shared page",
		chromedp.Navigate(srv.URL+"/shared"),
		e2ePoll(`!!document.getElementById('alt')`, 10*time.Second),
		chromedp.Click(chromedp.ID(`alt`)),
	)
	select {
	case <-visitorEntered:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for /__gofastr/visitor")
	}
	chromedptest.MustDof(t, ctx, "detach submitter before visitor responds",
		chromedp.Evaluate[chromedp.Void](`document.getElementById('alt').remove()`),
	)
	release()
	chromedptest.MustDof(t, ctx, "wait for visitor csrf meta hydration",
		e2ePoll(`!!document.querySelector('meta[name="csrf-token"]')?.content`, 10*time.Second),
	)
	time.Sleep(300 * time.Millisecond)
	if got := defaultHits.Load(); got != 0 {
		t.Fatalf("POST /default-action hit %d times after submitter detached, want 0", got)
	}
	if got := altHits.Load(); got != 0 {
		t.Fatalf("POST /alt-action hit %d times after submitter detached, want 0", got)
	}
	if got := e2eEval[string](t, ctx, `location.pathname`); got != "/shared" {
		t.Fatalf("path = %q, want /shared (replay should have been cancelled)", got)
	}
}

type statusCaptureWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusCaptureWriter) WriteHeader(code int) {
	w.code = code
	w.ResponseWriter.WriteHeader(code)
}

func TestE2E_LazyJSScreenModes(t *testing.T) {
	a := app.NewApp("lazy-e2e")
	var mountHits atomic.Int32
	slowComp := &actionTestComp{
		html: `<main><div data-component="slowact"><div data-action-mount="ping"></div><button id="go-slow" data-cui-signal-inc="s">+</button><output id="s-val" data-cui-signal="s">0</output></div></main>`,
		actions: func() {
			component.On("ping", func(*component.ComponentContext) { mountHits.Add(1) }, component.WithClientJS(`G.serverAction("ping", params);`))
		},
	}
	a.Register("/never", htmlComp(`<main><h1>Static</h1><a id="go" href="/dest">Go</a></main>`), nil, app.LazyJS(app.LazyNever))
	a.Register("/dest", htmlComp(`<main><h1 id="arrived">Arrived</h1></main>`), nil, app.LazyJS(app.LazyNever))
	a.Register("/shared-lazy", htmlComp(`<main><button id="inc" data-cui-signal-inc="n">+</button><output id="val" data-cui-signal="n">0</output></main>`), nil, app.Shared(app.SharedPage{}), app.LazyJS(app.LazyInteraction))
	a.Register("/slow-widget", slowComp, nil, app.LazyJS(app.LazyInteraction))

	ds := New(a)
	ds.CompileActions("slowact", slowComp)
	r := router.New()
	ds.Mount(r)
	var hits sync.Map
	wrapped := middleware.SecurityHeaders(middleware.SecurityHeadersConfig{})(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		v, _ := hits.LoadOrStore(req.URL.Path, new(atomic.Int32))
		v.(*atomic.Int32).Add(1)
		if req.URL.Path == "/__gofastr/widget/slowact.js" {
			time.Sleep(250 * time.Millisecond)
		}
		r.ServeHTTP(w, req)
	}))
	srv := e2eServer(t, wrapped)

	ctx := e2eExecCtx(t)
	chromedptest.MustDof(t, ctx, "open LazyNever page and follow native link",
		chromedp.Navigate(srv.URL+"/never"),
		chromedp.WaitVisible(chromedp.ID(`go`)),
		chromedp.Click(chromedp.ID(`go`)),
		chromedp.WaitVisible(chromedp.ID(`arrived`)),
	)
	for _, forbidden := range []string{"/__gofastr/runtime.js", "/__gofastr/manifest.js", "/__gofastr/lazy.js"} {
		if v, ok := hits.Load(forbidden); ok && v.(*atomic.Int32).Load() != 0 {
			t.Fatalf("LazyNever fetched %s", forbidden)
		}
	}

	chromedptest.MustDof(t, ctx, "open Shared+LazyInteraction page",
		chromedp.Navigate(srv.URL+"/shared-lazy"),
		e2ePoll(`!!document.getElementById('inc') && document.readyState === 'complete'`, 10*time.Second),
	)
	time.Sleep(150 * time.Millisecond)
	if v, ok := hits.Load("/__gofastr/runtime.js"); ok && v.(*atomic.Int32).Load() != 0 {
		t.Fatal("Shared+LazyInteraction loaded runtime.js before user click")
	}
	chromedptest.MustDof(t, ctx, "click signal button to lazy-load and replay",
		chromedp.Click(chromedp.ID(`inc`)),
		e2ePoll(`document.getElementById('val')?.textContent === '1'`, 10*time.Second),
	)
	if v, ok := hits.Load("/__gofastr/runtime.js"); !ok || v.(*atomic.Int32).Load() != 1 {
		t.Fatalf("expected exactly 1 runtime.js load after first click")
	}

	// Slow widget script must not be double-loaded or double-mounted by actionloader while pending.
	chromedptest.MustDof(t, ctx, "open slow-widget lazy screen and click",
		chromedp.Navigate(srv.URL+"/slow-widget"),
		e2ePoll(`!!document.getElementById('go-slow') && document.readyState === 'complete'`, 10*time.Second),
		chromedp.Click(chromedp.ID(`go-slow`)),
		e2ePoll(`document.getElementById('s-val')?.textContent === '1' && window.__gofastr?.loadedModules?.actionloader === true`, 10*time.Second),
	)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && mountHits.Load() < 1 {
		time.Sleep(25 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	if got := mountHits.Load(); got != 1 {
		t.Fatalf("slow widget data-action-mount fired %d times, want 1", got)
	}
	if v, ok := hits.Load("/__gofastr/widget/slowact.js"); !ok || v.(*atomic.Int32).Load() != 1 {
		t.Fatalf("slow widget script fetched %d times, want 1", v.(*atomic.Int32).Load())
	}
}

type temporalItemStore struct {
	mu    sync.Mutex
	items []string
}

func (s *temporalItemStore) add(title string) {
	s.mu.Lock()
	s.items = append(s.items, title)
	s.mu.Unlock()
}

func (s *temporalItemStore) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.items)
}

func (s *temporalItemStore) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.items)
}

type temporalItemsScreen struct {
	component.ContextOnly
	store *temporalItemStore
}

func (s *temporalItemsScreen) ScreenTitle(context.Context) string       { return "Items" }
func (s *temporalItemsScreen) ScreenDescription(context.Context) string { return "" }
func (s *temporalItemsScreen) ScreenType() app.ScreenType               { return app.ScreenPage }
func (s *temporalItemsScreen) RenderCtx(ctx context.Context) render.HTML {
	items := s.store.snapshot()
	var b strings.Builder
	fmt.Fprintf(&b, `<h1>Items (<span id="item-count">%d</span>)</h1>`, len(items))
	b.WriteString(`<p><a href="/items?sort=asc">Asc</a> <a href="/items?sort=desc">Desc</a> <a href="/about">About</a></p>`)
	b.WriteString(`<form method="post" action="/items"><input name="title" required><button type="submit">Add</button></form><ul>`)
	for _, it := range items {
		fmt.Fprintf(&b, `<li>%s</li>`, render.Escape(it))
	}
	b.WriteString(`</ul>`)
	return render.HTML(b.String())
}

func TestPropertyUIHostRuntimeTemporal(t *testing.T) {
	skipShortBrowser(t)
	registry.IsolateForTest(t)

	store := &temporalItemStore{items: []string{"Alpha", "Beta"}}
	layout := app.NewLayout("temporal-shell", app.LayoutSpec{}, func(_ context.Context, l *app.LayoutTree) render.HTML {
		return `<nav><a href="/items">Items</a> <a href="/about">About</a></nav>` + l.Primary()
	})
	a := app.NewApp("temporal-runtime")
	a.Register("/items", &temporalItemsScreen{store: store}, layout)
	a.Register("/about", htmlComp(`<h1>About</h1><p><a href="/items">Back to items</a></p>`), layout)

	mux := http.NewServeMux()
	mux.HandleFunc("POST /items", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		if title := strings.TrimSpace(r.PostFormValue("title")); title != "" {
			store.add(title)
		}
		http.Redirect(w, r, "/items", http.StatusSeeOther)
	})
	mux.Handle("/", New(a))
	srv := e2eServer(t, mux)

	drv := browser.NewTestDriver(t, browser.Config{
		Origin:      srv.URL + "/items",
		SettleDelay: 60 * time.Millisecond,
		Extractors: map[string]string{
			"itemCount":         `(() => { const el = document.getElementById('item-count'); return el ? parseInt(el.textContent || '-1', 10) : -1; })()`,
			"injectedBoldCount": `Array.from(document.querySelectorAll('b')).filter(b => /^\d+$/.test((b.textContent || '').trim())).length`,
		},
	})
	props := append(browser.GoFastrDefaults(),
		browser.NoHardNavigation("/items", "/about"),
		temporal.Property[browser.State]{
			Name: "ui-count-matches-server",
			Formula: temporal.Always(temporal.Observe(func(st browser.State) temporal.Formula[browser.State] {
				if st.Path != "/items" {
					return temporal.True[browser.State]()
				}
				got, ok := st.Custom["itemCount"].(float64)
				if !ok || int(got) != store.count() {
					return temporal.False[browser.State](fmt.Sprintf("UI item-count=%v, server has %d", st.Custom["itemCount"], store.count()))
				}
				return temporal.True[browser.State]()
			})),
		},
		temporal.Property[browser.State]{
			Name: "no-unescaped-bold-injection",
			Formula: temporal.Always(temporal.Observe(func(st browser.State) temporal.Formula[browser.State] {
				if n, _ := st.Custom["injectedBoldCount"].(float64); n > 0 {
					return temporal.False[browser.State](fmt.Sprintf("injected %d <b> nodes on %s", int(n), st.Path))
				}
				return temporal.True[browser.State]()
			})),
		},
	)
	res := temporal.Check(t, context.Background(), temporal.Config[browser.State, browser.Action]{
		Driver:          drv,
		Properties:      props,
		Actions:         browser.DefaultActionsWithForms(),
		Seed:            31,
		MaxSteps:        50,
		ExitOnViolation: true,
	})
	if store.count() <= 2 {
		t.Fatalf("expected DefaultActionsWithForms to create new items, count stayed at %d (steps=%d)", store.count(), res.Steps)
	}
	t.Logf("uihost runtime temporal run: steps=%d serverItems=2->%d", res.Steps, store.count())
}

// Each screen asks for the interaction mode and holds a control that cannot wait for it.
func TestE2E_LazyJSServesControlsThatCannotWait(t *testing.T) {
	a := app.NewApp("lazy-controls")
	picker := string(headless.Combobox(headless.ComboboxProps{ID: "cb", Name: "q", Label: "Owner", Island: &headless.Island{Endpoint: "/owners", Signal: "owners"}, Pick: &headless.ComboboxPick{Name: "owner", Value: "42", Label: "Ann"}}, nil))
	for path, body := range map[string]string{
		"/sent":  `<h1>Sent</h1>`,
		"/draft": `<textarea id="d" data-cui-persist-storage="lazy"></textarea>`,
		"/count": `<textarea id="s"></textarea><span id="n" data-cui-charcount-source="#s">0</span>`,
		"/when":  `<div id="w" data-hui-when="c" data-hui-when-value="x"><input></div><select name="c"><option>y</option></select>`,
		"/pick":  `<form action="/sent">` + picker + `<button id="save">Save</button></form>`,
	} {
		a.Register(path, htmlComp("<main>"+body+"</main>"), nil, app.LazyJS(app.LazyInteraction))
	}
	ds := New(a)
	r := router.New()
	ds.Mount(r)
	srv, ctx := e2eServer(t, r), e2eExecCtx(t)
	for _, tc := range []struct {
		path, done string
		acts       []chromedp.Action[chromedp.Void]
	}{
		{"/sent", `!localStorage.setItem('gofastr.persist.lazy', 'old draft')`, nil},
		{"/draft", `document.getElementById('d').value === 'old draft'`, nil},
		{"/count", `document.getElementById('n').textContent.includes('3')`, []chromedp.Action[chromedp.Void]{chromedp.Focus("#s"), chromedp.KeyEvent("abc")}},
		{"/when", `document.getElementById('w').hidden`, nil},
		{"/pick", `location.pathname === '/sent' && new URLSearchParams(location.search).get('owner') === ''`, []chromedp.Action[chromedp.Void]{
			chromedp.Focus("#cb"), chromedp.Evaluate[chromedp.Void](`document.getElementById('cb').select()`), chromedp.KeyEvent("\b"), chromedp.KeyEvent("\t"), chromedp.Click("#save")}},
	} {
		chromedptest.MustDof(t, ctx, tc.path, append([]chromedp.Action[chromedp.Void]{chromedp.Navigate(srv.URL + tc.path)}, tc.acts...)...)
		pollUntil(t, e2eHolds(ctx, tc.done), 10*time.Second, tc.path+": "+tc.done)
	}
}

// A screen with a registered keydown interaction gives the module its keys, and
// leaves them to a link, a button and a field outside the module's scope.
func TestE2E_LazyJSRegisteredKeys(t *testing.T) {
	registry.IsolateForTest(t)
	registry.RegisterBehavior("grid-keys", `(() => { document.addEventListener('keydown', (e) => { if (e.target.closest('[data-grid]')) window.gridKeys = (window.gridKeys || '') + e.key; }); window.__gofastr.loadedModules['grid-keys'] = true; })();`,
		registry.Markers("[data-grid]"), registry.Interactions(registry.Interaction{Event: "keydown", Keys: []string{"Enter", "k"}, Scope: "[data-grid]"}))
	a := app.NewApp("lazy-keys")
	a.Register("/", htmlComp(`<main><div id="grid" data-grid tabindex="0">Grid</div><a id="link" href="/there">Go</a>`+
		`<button id="btn" type="button" popovertarget="pop">Open</button><div id="pop" popover>P</div><form action="/there"><input id="field" name="q"></form></main>`), nil, app.LazyJS(app.LazyInteraction))
	a.Register("/there", htmlComp(`<main><h1>There</h1></main>`), nil)
	ds := New(a)
	r := router.New()
	ds.Mount(r)
	srv, ctx := e2eServer(t, r), e2eExecCtx(t)
	k := chromedptest.Send(input.DispatchKeyEvent, input.DispatchKeyEventParams{Type: "keyDown", Key: "k", Code: "KeyK", Text: "k", WindowsVirtualKeyCode: 75})
	for _, tc := range []struct {
		focus, did string
		keys       []chromedp.Action[chromedp.Void]
	}{
		{"#grid", `window.gridKeys === 'Enterk'`, []chromedp.Action[chromedp.Void]{chromedptest.PressEnter(), k}},
		{"#link", `location.pathname === '/there'`, []chromedp.Action[chromedp.Void]{chromedptest.PressEnter()}},
		{"#btn", `document.getElementById('pop').matches(':popover-open')`, []chromedp.Action[chromedp.Void]{chromedptest.PressEnter()}},
		{"#field", `document.getElementById('field').value === 'k'`, []chromedp.Action[chromedp.Void]{k}},
		{"#field", `location.pathname === '/there'`, []chromedp.Action[chromedp.Void]{chromedptest.PressEnter()}},
	} {
		chromedptest.MustDof(t, ctx, "open "+tc.focus, chromedp.Navigate(srv.URL+"/"), e2ePoll(`window.__gofastr?.loadedModules?.['grid-keys'] === true`, 10*time.Second), chromedp.Focus(tc.focus))
		chromedptest.MustDof(t, ctx, "press on "+tc.focus, tc.keys...)
		pollUntil(t, e2eHolds(ctx, tc.did), 10*time.Second, tc.focus+": "+tc.did)
	}
}
