//go:build chromium

package interactive

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	uiruntime "github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func mustActiveLink(t *testing.T) string {
	t.Helper()
	s, ok := uiruntime.Module("activelink")
	if !ok {
		t.Fatal("activelink module not embedded")
	}
	return s
}

func serveRuntimeJS(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Path != "/__menu-runtime.js" {
		return false
	}
	w.Header().Set("Content-Type", "application/javascript")
	fmt.Fprint(w, uiruntime.MustRuntimeJS())
	return true
}

func menuPage(t *testing.T, body string, js bool) string {
	t.Helper()
	css := kitCSS(&sectionMenuStyle) + "\n" + sectionMenuDrawerStyle.Entry().CSSFor(style.Theme{})
	script := ""
	if js {
		script = `<script src="/__menu-runtime.js"></script><script>` + mustActiveLink(t) + "</script><script>" + sectionMenuJS + "</script>"
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serveRuntimeJS(w, r) {
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><meta charset=utf-8><style>body{margin:0;font-family:sans-serif}</style><style>%s</style>%s%s`, css, body, script)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func longMenu() SectionMenuConfig {
	cfg := sampleMenu()
	cfg.Groups = nil
	for _, g := range []string{"Alpha", "Beta", "Gamma"} {
		var items []SectionItem
		for i := range 15 {
			items = append(items, SectionItem{Label: fmt.Sprintf("%s %02d", g, i), Href: fmt.Sprintf("/%s/%d", strings.ToLower(g), i)})
		}
		cfg.Groups = append(cfg.Groups, SectionGroup{Label: g, Items: items})
	}
	return cfg
}

func reqWithMeta(r *http.Request, withOrigin bool) context.Context {
	ctx := render.WithRequestQuery(render.WithRequestEscapedPath(render.WithRequestPath(r.Context(), r.URL.Path), r.URL.EscapedPath()), r.URL.RawQuery)
	if withOrigin {
		ctx = render.WithRequestOrigin(ctx, "http://"+r.Host)
	}
	return ctx
}

func serveSectionMenu(t *testing.T, menu func(r *http.Request) SectionMenuConfig) string {
	t.Helper()
	activeLink := mustActiveLink(t)
	css := kitCSS(&sectionMenuStyle)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serveRuntimeJS(w, r) {
			return
		}
		cfg := menu(r)
		cfg.AriaLabel = "Orders"
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><meta charset=utf-8><style>%s</style><div style="width:240px">%s</div>
<script>window.__ssr = [...document.querySelectorAll('.cui-section-menu__rail a[aria-current="page"]')].map((a) => a.textContent.trim())</script>
<script src="/__menu-runtime.js"></script><script>%s</script><script>%s</script>`, css, SectionMenu(cfg), activeLink, sectionMenuJS)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

type sectionMenuCase struct {
	name, url string
	ssr, want []string
}

func runSectionMenuCases(t *testing.T, cases []sectionMenuCase) {
	t.Helper()
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
	const marked = `[...document.querySelectorAll('.cui-section-menu__rail a[aria-current="page"]')].map((a) => a.textContent.trim())`
	for _, tc := range cases {
		var ssr, swept []string
		if err := chromedp.Do(ctx,
			chromedp.Navigate(tc.url),
			chromedp.WaitVisible(chromedp.CSS(`.cui-section-menu__rail`)),
			chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.activelink`, chromedp.WithPollingTimeout(10*time.Second)),
			chromedp.Sleep(100*time.Millisecond),
			chromedptest.EvalInto(`window.__ssr`, &ssr),
			chromedptest.EvalInto(marked, &swept),
		); err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(ssr) != fmt.Sprint(tc.ssr) || fmt.Sprint(swept) != fmt.Sprint(tc.want) {
			t.Errorf("%s: ssr=%v (want %v), swept=%v (want %v)", tc.name, ssr, tc.ssr, swept, tc.want)
		}
	}
}

type menuSiteOpts struct {
	menu            func(path string) SectionMenuConfig
	paths           []string
	column          string
	disclosureFirst bool
}

func filterMenuSite(t *testing.T) string { return menuSite(t, menuSiteOpts{}) }

func menuSite(t *testing.T, opts menuSiteOpts) string {
	t.Helper()
	activeLink := mustActiveLink(t)
	disclosure, err := os.ReadFile(filepath.Join("..", "..", "framework", "headless", "disclosure.js"))
	if err != nil {
		t.Fatal(err)
	}
	css := kitCSS(&sectionMenuStyle)
	if opts.menu == nil {
		opts.menu = func(path string) SectionMenuConfig {
			return SectionMenuConfig{AriaLabel: "Docs", Filter: true, CurrentPath: path, Groups: []SectionGroup{
				{Label: "Guides", Items: []SectionItem{{Label: "Auth", Href: "/docs/auth"}}},
				{Label: "Components", Items: []SectionItem{
					{Subgroup: "Inputs", Label: "Button", Href: "/components/button"},
					{Subgroup: "Inputs", Label: "Checkbox", Href: "/components/checkbox"},
				}},
			}}
		}
		opts.paths = []string{"/docs/auth", "/components/button", "/components/checkbox"}
	}
	if opts.column == "" {
		opts.column = "width:240px"
	}
	var routes []string
	for _, p := range opts.paths {
		routes = append(routes, fmt.Sprintf(`{"path":%q,"layouts":["l:docs"]}`, p))
	}
	content := func(path string) string {
		return `<h1 id="page">` + path + `</h1><a id="go" href="` + opts.paths[1] + `">go</a>`
	}
	scripts := []string{activeLink, string(disclosure)}
	if opts.disclosureFirst {
		scripts[0], scripts[1] = scripts[1], scripts[0]
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serveRuntimeJS(w, r) {
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", r.URL.Path)
			w.Header().Set("X-Gofastr-Swap", "l:docs")
			fmt.Fprint(w, content(r.URL.Path))
			return
		}
		fmt.Fprintf(w, `<!doctype html><html><head><meta charset=utf-8><title>menu</title>
<script type="application/json" id="gofastr-routes">[%s]</script>
<style>body{margin:0;font-family:sans-serif}</style><style>%s</style></head><body>
<div data-cui-layout="docs" data-cui-layout-key="l:docs"><div style="%s">%s</div>
<main role="main" tabindex="-1" data-cui-layout-slot="l:docs">%s</main></div>
<script src="/__menu-runtime.js"></script><script>%s</script><script>%s</script><script>%s</script></body></html>`,
			strings.Join(routes, ","), css, opts.column, SectionMenu(opts.menu(r.URL.Path)), content(r.URL.Path), scripts[0], scripts[1], sectionMenuJS)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

const subgroupState = `(() => {
	const d = document.querySelector('.cui-section-menu__rail details.cui-section-menu__subgroup');
	const k = d.getAttribute('data-hui-disclosure-persist');
	return { open: d.open, current: d.querySelector('a[aria-current="page"]')?.textContent.trim() || '', stored: k ? sessionStorage.getItem('gofastr.disclosure.' + encodeURIComponent(k)) : null };
})()`

type subgroupRead struct {
	Open    bool    `json:"open"`
	Current string  `json:"current"`
	Stored  *string `json:"stored"`
}

func storedText(p *string) string {
	if p == nil {
		return "none"
	}
	return fmt.Sprintf("%q", *p)
}

var menuReady = chromedp.Poll[chromedp.Void](`!!(window.__gofastr?.loadedModules?.['headless-disclosure'] && window.__gofastr.loadedModules.sectionmenu && window.__gofastr.loadedModules.activelink)`, chromedp.WithPollingTimeout(10*time.Second))

func TestSectionMenuRailShowsCollapsedGroups(t *testing.T) {
	cfg := sampleMenu()
	cfg.Groups = append(cfg.Groups, SectionGroup{Label: "Tucked", Collapsed: true, Items: []SectionItem{{Label: "Hidden one", Href: "/docs/hidden"}}})
	url := menuPage(t, SectionMenu(cfg).String(), false)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
	const painted = `(() => { const a = document.querySelector('.cui-section-menu__rail a[href="/docs/hidden"]'); const r = a.getBoundingClientRect(); return r.height > 0 && document.elementFromPoint(r.left + 30, r.top + r.height / 2) === a; })()`
	var shown, afterClick bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(url), chromedptest.EvalInto(painted, &shown),
		chromedp.Click(chromedp.CSS(`.cui-section-menu__rail .cui-section-menu__group:last-child > .cui-section-menu__group-summary`)),
		chromedptest.EvalInto(painted, &afterClick),
	); err != nil {
		t.Fatal(err)
	}
	if !shown || !afterClick {
		t.Errorf("collapsed group painted before=%v afterClick=%v", shown, afterClick)
	}
}

func TestSectionMenuSwapAtMatchesRow(t *testing.T) {
	for _, tc := range []struct {
		swap  SwapWidth
		width int
		rail  bool
	}{
		{SwapDefault, 840, false}, {SwapDefault, 920, true},
		{SwapMD, 760, false}, {SwapMD, 840, true},
		{SwapLG, 920, false}, {SwapLG, 1040, true},
	} {
		cfg := sampleMenu()
		cfg.DrawerName, cfg.FillColumn, cfg.SwapAt = "sections", true, tc.swap
		url := menuPage(t, SectionMenu(cfg).String(), false)
		ctx := chromedptest.Context(t, chromedptest.WindowSize(tc.width, 800))
		var got map[string]bool
		if err := chromedp.Do(ctx, chromedp.Navigate(url), chromedptest.EvalInto(`(() => { const s = sel => getComputedStyle(document.querySelector(sel)).display !== 'none'; return {rail: s('.cui-section-menu__rail'), trigger: s('.cui-sheet-pill')}; })()`, &got)); err != nil {
			t.Fatal(err)
		}
		if got["rail"] != tc.rail || got["trigger"] == tc.rail {
			t.Errorf("SwapAt %q at %dpx: %v want rail=%v", tc.swap, tc.width, got, tc.rail)
		}
	}
}

func TestSectionMenuRevealsSubgroupHeading(t *testing.T) {
	cfg := longMenu()
	cfg.FillColumn = true
	for i := range 6 {
		cfg.Groups[1].Items[i].Subgroup = "Menus, dialogs and disclosure"
	}
	cfg.Groups[1].Items[1].Active = true
	url := menuPage(t, `<div style="width:185px;height:360px;display:flex;flex-direction:column">`+SectionMenu(cfg).String()+`</div>`, true)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
	var visible bool
	if err := chromedp.Do(ctx, chromedp.Navigate(url+"/beta/1"), chromedptest.EvalInto(`(() => {
		const rail = document.querySelector('.cui-section-menu__rail > .cui-section-menu__body');
		const link = rail.querySelector('a[href="/beta/1"]');
		const heading = link.closest('details').querySelector('summary');
		const pinned = link.closest('.cui-section-menu__group').querySelector('.cui-section-menu__group-summary');
		return rail.scrollTop > 0 && heading.getBoundingClientRect().top >= pinned.getBoundingClientRect().bottom - 1 && link.getBoundingClientRect().bottom <= rail.getBoundingClientRect().bottom;
	})()`, &visible)); err != nil {
		t.Fatal(err)
	}
	if !visible {
		t.Fatal("subgroup heading and current link not visible below pinned header")
	}
}

func TestSectionMenuRailInsetsHeadsAndLinks(t *testing.T) {
	for _, tc := range []struct {
		fill bool
		head float64
	}{{false, 12}, {true, 16}} {
		cfg := sampleMenu()
		cfg.FillColumn = tc.fill
		ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
		var m map[string]float64
		if err := chromedp.Do(ctx, chromedp.Navigate(menuPage(t, SectionMenu(cfg).String(), false)), chromedptest.EvalInto(`(() => {
			const rail = document.querySelector('.cui-section-menu__rail'), edge = rail.getBoundingClientRect().left;
			const left = sel => {
				const walk = document.createTreeWalker(rail.querySelector(sel), NodeFilter.SHOW_TEXT, {acceptNode: n => n.textContent.trim() ? NodeFilter.FILTER_ACCEPT : NodeFilter.FILTER_SKIP});
				const r = document.createRange(); r.selectNodeContents(walk.nextNode()); return r.getBoundingClientRect().left - edge;
			};
			return { lead: left('.cui-section-menu__lead'), head: left('.cui-section-menu__group-summary'), link: left('.cui-section-menu__link') };
		})()`, &m)); err != nil {
			t.Fatal(err)
		}
		if m["head"] != tc.head || m["link"] != tc.head+14 || m["lead"] != m["link"] {
			t.Errorf("fill=%v: %v (want head=%.0f link/lead=%.0f)", tc.fill, m, tc.head, tc.head+14)
		}
	}
}

func TestSectionMenuDotFollowsRTL(t *testing.T) {
	url := menuPage(t, `<div dir="rtl" style="width:280px">`+SectionMenu(sampleMenu()).String()+`</div>`, false)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
	var m map[string]float64
	if err := chromedp.Do(ctx, chromedp.Navigate(url), chromedptest.EvalInto(`(() => {
		const s = getComputedStyle(document.querySelector('.cui-section-menu__rail [aria-current="page"]'), '::before');
		return {right: parseFloat(s.right), left: parseFloat(s.left), w: parseFloat(s.width)};
	})()`, &m)); err != nil {
		t.Fatal(err)
	}
	if m["w"] != 6 || m["right"] != 13 || m["left"] < m["right"] {
		t.Errorf("rtl dot mismatch: %v", m)
	}
}

func TestSectionMenuGroupHeaderPins(t *testing.T) {
	cfg := longMenu()
	cfg.FillColumn = true
	url := menuPage(t, `<div style="height:420px;display:flex;flex-direction:column">`+SectionMenu(cfg).String()+`</div>`, false)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
	var m map[string]float64
	if err := chromedp.Do(ctx, chromedp.Navigate(url), chromedptest.EvalInto(`(() => {
		const body = document.querySelector('.cui-section-menu__rail > .cui-section-menu__body'), groups = body.querySelectorAll('.cui-section-menu__group');
		body.scrollTop = groups[1].offsetTop - body.offsetTop + 200;
		const top = body.getBoundingClientRect().top;
		return { overflow: body.scrollHeight - body.clientHeight, beta: groups[1].querySelector('.cui-section-menu__group-summary').getBoundingClientRect().top - top, alpha: groups[0].querySelector('.cui-section-menu__group-summary').getBoundingClientRect().bottom - top };
	})()`, &m)); err != nil {
		t.Fatal(err)
	}
	if m["overflow"] <= 0 || m["beta"] < -0.5 || m["beta"] > 0.5 || m["alpha"] > 0.5 {
		t.Errorf("pinning mismatch: %v", m)
	}
}

func TestSectionMenuPillFloats(t *testing.T) {
	for _, inline := range []bool{false, true} {
		cfg := sampleMenu()
		cfg.InlineTrigger = inline
		url := menuPage(t, `<p style="height:60px;margin:0">top</p>`+SectionMenu(cfg).String()+`<div style="height:1500px"></div><p id="end" style="margin:0">end</p>`, false)
		ctx := chromedptest.Context(t, chromedptest.WindowSize(600, 800))
		var m map[string]float64
		if err := chromedp.Do(ctx, chromedp.Navigate(url), chromedptest.EvalInto(`(() => {
			const r = document.querySelector('.cui-sheet-pill').getBoundingClientRect();
			document.documentElement.dir = 'rtl';
			const rr = document.querySelector('.cui-sheet-pill').getBoundingClientRect(), rtl = rr.left + rr.width / 2 - innerWidth / 2;
			document.documentElement.dir = '';
			const pad = parseFloat(getComputedStyle(document.body).paddingBottom);
			scrollTo(0, document.documentElement.scrollHeight);
			return {top: r.top, bottom: innerHeight - r.bottom, centre: r.left + r.width / 2 - innerWidth / 2, rtl: rtl, pad: pad, clear: document.querySelector('.cui-sheet-pill').getBoundingClientRect().top - document.getElementById('end').getBoundingClientRect().bottom};
		})()`, &m)); err != nil {
			t.Fatal(err)
		}
		if inline {
			if m["top"] != 60 || m["pad"] != 0 {
				t.Errorf("inline pill mismatch: %v", m)
			}
			continue
		}
		if m["bottom"] < 15.5 || m["bottom"] > 16.5 || m["centre"] < -1 || m["centre"] > 1 || m["rtl"] < -1 || m["rtl"] > 1 || m["clear"] < 8 {
			t.Errorf("floating pill mismatch: %v", m)
		}
	}
}

func TestSectionMenuFilterHidesNonMatches(t *testing.T) {
	cfg := sampleMenu()
	cfg.Filter = true
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
	const state = `(() => {
		const rail = document.querySelector('.cui-section-menu__rail');
		const shown = sel => [...rail.querySelectorAll(sel)].filter(e => e.getClientRects().length).map(e => e.textContent.trim()).join('|');
		return { links: shown('.cui-section-menu__lead, .cui-section-menu__link'), groups: shown('.cui-section-menu__group-label'), marks: shown('.cui-section-menu__mark'), counts: shown('.cui-section-menu__count'), empty: !rail.querySelector('.cui-section-menu__empty').hidden };
	})()`
	type view struct {
		Links, Groups, Marks, Counts string
		Empty                        bool
	}
	var typed, none, cleared view
	if err := chromedp.Do(ctx,
		chromedp.Navigate(menuPage(t, SectionMenu(cfg).String(), true)),
		chromedp.SendKeys(chromedp.CSS(`.cui-section-menu__rail .cui-section-menu__filter-input`), "dsl"),
		chromedptest.EvalInto(state, &typed),
		chromedp.Evaluate[chromedp.Void](`(() => { const i = document.querySelector('.cui-section-menu__rail .cui-section-menu__filter-input'); i.value = ''; i.dispatchEvent(new Event('input')); })()`),
		chromedp.SendKeys(chromedp.CSS(`.cui-section-menu__rail .cui-section-menu__filter-input`), "zzz"),
		chromedptest.EvalInto(state, &none),
		chromedp.KeyEvent("\x1b"),
		chromedptest.EvalInto(state, &cleared),
	); err != nil {
		t.Fatal(err)
	}
	if typed.Links != "Filter DSL" || typed.Groups != "Modeling" || typed.Marks != "DSL" || typed.Counts != "1/2" || typed.Empty ||
		none.Links != "" || !none.Empty ||
		cleared.Links != "Overview|Entities|Filter DSL|HTTP" || cleared.Marks != "" || cleared.Counts != "2|1" || cleared.Empty {
		t.Errorf("filter mismatch: typed=%+v none=%+v cleared=%+v", typed, none, cleared)
	}
}

func TestSectionMenuPillFollowsNavigation(t *testing.T) {
	ctx := chromedptest.Context(t, chromedptest.WindowSize(600, 800))
	const nav = `((path, fresh) => {
		window.dispatchEvent(new CustomEvent('gofastr:navigate', {detail: {path, root: fresh ? document.body : undefined}}));
		const b = document.querySelector('.cui-sheet-pill');
		return b.querySelector('.cui-sheet-pill__label').textContent + '|' + b.querySelector('.cui-sheet-pill__detail').textContent;
	})`
	var first, httpVal, off, fresh string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(menuPage(t, SectionMenu(sampleMenu()).String(), true)),
		chromedptest.EvalInto(nav+`('/docs/dsl')`, &first),
		chromedptest.EvalInto(nav+`('/docs/http')`, &httpVal),
		chromedptest.EvalInto(nav+`('/elsewhere')`, &off),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('a[href="/docs/entities"]').setAttribute('aria-current', 'page')`),
		chromedptest.EvalInto(nav+`('/docs/entities/42', true)`, &fresh),
	); err != nil {
		t.Fatal(err)
	}
	if first != "Filter DSL|Modeling" || httpVal != "HTTP|Serving" || off != "Sections|" || fresh != "Entities|Modeling" {
		t.Errorf("pill nav mismatch: %q %q %q %q", first, httpVal, off, fresh)
	}
}

func TestSectionMenuRetainedPillUsesNormalizedCurrentLink(t *testing.T) {
	cfg := sampleMenu()
	cfg.Groups[0].Items = append(cfg.Groups[0].Items, SectionItem{Label: "Guía", Href: "/guía/"})
	r := router.New()
	widget.MountRuntime(r)
	r.Get("/", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><main></main>%s%s`, SectionMenu(cfg), widget.RuntimeTag())
	}))
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(600, 800))
	var got struct{ Current, Pill string }
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL),
		chromedp.Poll[chromedp.Void](`window.__gofastr?.loadedModules?.sectionmenu && window.__gofastr?.loadedModules?.activelink === true`),
		chromedptest.EvalInto(`(() => {
			const menu = document.querySelector('.cui-section-menu');
			history.pushState({}, '', '/gu%C3%ADa');
			window.dispatchEvent(new CustomEvent('gofastr:navigate', {detail: {path: location.pathname}}));
			return { Current: menu.querySelector('a[href="/guía/"]').getAttribute('aria-current'), Pill: menu.querySelector('.cui-sheet-pill__label').textContent };
		})()`, &got),
	); err != nil {
		t.Fatal(err)
	}
	if got.Current != "page" || got.Pill != "Guía" {
		t.Errorf("got %+v", got)
	}
}

func TestSectionMenuCacheRestoreClearsFilter(t *testing.T) {
	cfg := sampleMenu()
	cfg.Filter = true
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
	var got map[string]string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(menuPage(t, `<div id="slot">`+SectionMenu(cfg).String()+`</div>`, true)),
		chromedp.SendKeys(chromedp.CSS(`.cui-section-menu__filter-input`), "dsl"),
		chromedptest.EvalInto(`(() => {
			const slot = document.getElementById('slot');
			slot.innerHTML = slot.innerHTML;
			window.__gofastr._moduleScanners.sectionmenu(slot);
			const rail = slot.querySelector('.cui-section-menu__rail');
			const shown = sel => [...rail.querySelectorAll(sel)].filter(e => e.getClientRects().length).map(e => e.textContent.trim()).join('|');
			const before = shown('.cui-section-menu__link');
			const i = rail.querySelector('.cui-section-menu__filter-input');
			i.value = 'http'; i.dispatchEvent(new Event('input'));
			return { restored: before, marks: String(rail.querySelectorAll('.cui-section-menu__mark').length), counts: shown('.cui-section-menu__count') };
		})()`, &got),
	); err != nil {
		t.Fatal(err)
	}
	if got["restored"] != "Entities|Filter DSL|HTTP" || got["counts"] != "1/1" || got["marks"] != "1" {
		t.Errorf("cache restore mismatch: %v", got)
	}
}

func TestSectionMenuSheetFilterRestoresGroups(t *testing.T) {
	cfg := sampleMenu()
	cfg.Filter = true
	url := menuPage(t, sectionMenuDrawerSlot{cfg: cfg}.Render().String()+`<script>window.escapes = 0; document.addEventListener('keydown', e => { if (e.key === 'Escape') window.escapes++; });</script>`, true)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(390, 800))
	const open = `[...document.querySelectorAll('details.cui-section-menu__group')].map(d => d.open ? 'open' : 'shut').join('|')`
	var before, typed, cleared string
	var fontSize float64
	var first, second int
	if err := chromedp.Do(ctx,
		chromedp.Navigate(url),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr._moduleScanners.sectionmenu(document.body)`),
		chromedptest.EvalInto(open, &before),
		chromedp.SendKeys(chromedp.CSS(`.cui-section-menu__filter-input`), "http"),
		chromedptest.EvalInto(`parseFloat(getComputedStyle(document.activeElement).fontSize)`, &fontSize),
		chromedptest.EvalInto(open, &typed),
		chromedp.KeyEvent("\x1b"), chromedptest.EvalInto(open, &cleared), chromedptest.EvalInto(`window.escapes`, &first),
		chromedp.KeyEvent("\x1b"), chromedptest.EvalInto(`window.escapes`, &second),
	); err != nil {
		t.Fatal(err)
	}
	if fontSize < 16 || before != "open|shut" || typed != "open|open" || cleared != "open|shut" || first != 0 || second != 1 {
		t.Errorf("sheet filter mismatch: font=%g groups=%q/%q/%q esc=%d/%d", fontSize, before, typed, cleared, first, second)
	}
}

func TestSectionMenuSheetRevealsBelowChrome(t *testing.T) {
	cfg := longMenu()
	cfg.Filter = true
	cfg.Groups[1].Items[7].Href = "/here"
	url := menuPage(t, `<div id="box" style="height:320px;overflow:visible">`+sectionMenuDrawerSlot{cfg: cfg}.Render().String()+`</div>`, true)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(390, 800))
	var m map[string]float64
	if err := chromedp.Do(ctx, chromedp.Navigate(url+"/here"), chromedptest.EvalInto(`new Promise(done => {
		const box = document.getElementById('box');
		document.dispatchEvent(new CustomEvent('fui:widget-open', {detail: {root: box}}));
		let n = 0;
		const tick = () => {
			if (++n === 3) box.style.overflow = 'auto';
			if (n < 40) return requestAnimationFrame(tick);
			const a = box.querySelector('a[href="/here"]').getBoundingClientRect(), bar = box.querySelector('.cui-section-menu__sheet-top').getBoundingClientRect();
			const head = box.querySelector('a[href="/here"]').closest('details').querySelector('summary').getBoundingClientRect();
			done({scrolled: box.scrollTop, gap: a.top - Math.max(bar.bottom, head.bottom), below: box.getBoundingClientRect().bottom - a.bottom});
		};
		requestAnimationFrame(tick);
	})`, &m, chromedp.EvalAwaitPromise)); err != nil {
		t.Fatal(err)
	}
	if m["scrolled"] <= 0 || m["gap"] < 0 || m["below"] < 8 {
		t.Errorf("sheet reveal mismatch: %v", m)
	}
}

func TestSectionMenuRailRevealsOnNavigate(t *testing.T) {
	cfg := longMenu()
	cfg.FillColumn = true
	cfg.Groups[0].Items[0].Href = "/top"
	cfg.Groups[1].Items[12].Href = "/deep"
	url := menuPage(t, `<div style="width:240px;height:260px;display:flex;flex-direction:column">`+SectionMenu(cfg).String()+`</div>`, true)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
	const checkInView = `((href) => {
		const body = document.querySelector('.cui-section-menu__rail > .cui-section-menu__body'), a = body.querySelector('a[href="' + href + '"]');
		const b = body.getBoundingClientRect(), r = a.getBoundingClientRect(), head = a.closest('.cui-section-menu__group').querySelector('.cui-section-menu__group-summary');
		return { scrollTop: body.scrollTop, gap: r.top - (b.top + (head ? head.getBoundingClientRect().height : 0)), below: b.bottom - r.bottom };
	})`
	var down, up map[string]float64
	if err := chromedp.Do(ctx,
		chromedp.Navigate(url+"/top"),
		chromedp.Evaluate[chromedp.Void](`history.pushState({}, '', '/deep'); window.dispatchEvent(new CustomEvent('gofastr:navigate', {detail: {path: '/deep'}}));`),
		chromedptest.EvalInto(checkInView+`('/deep')`, &down),
		chromedp.Evaluate[chromedp.Void](`history.pushState({}, '', '/top'); window.dispatchEvent(new CustomEvent('gofastr:navigate', {detail: {path: '/top'}}));`),
		chromedptest.EvalInto(checkInView+`('/top')`, &up),
	); err != nil {
		t.Fatal(err)
	}
	if down["scrollTop"] <= 0 || down["gap"] < -1 || down["below"] < 8 || up["gap"] < -1 || up["below"] < 8 {
		t.Errorf("rail reveal on nav mismatch: down=%v up=%v", down, up)
	}
}

func TestSectionMenuHydratesOneCurrentLink(t *testing.T) {
	tabs := []SectionGroup{{Label: "Orders", Items: []SectionItem{{Label: "All", Href: "/orders"}, {Label: "Open", Href: "/orders?status=open"}}}}
	heading := serveSectionMenu(t, func(r *http.Request) SectionMenuConfig {
		return SectionMenuConfig{CurrentPath: r.URL.RequestURI(), Groups: []SectionGroup{{Label: "Open orders", Href: "/orders/?status=open", Items: []SectionItem{{Label: "Open", Href: "/orders?status=open"}}}}}
	})
	fromRequest := serveSectionMenu(t, func(r *http.Request) SectionMenuConfig {
		return SectionMenuConfig{Ctx: render.WithRequestQuery(render.WithRequestPath(r.Context(), r.URL.Path), r.URL.RawQuery), Groups: tabs}
	})
	pathOnly := serveSectionMenu(t, func(r *http.Request) SectionMenuConfig {
		return SectionMenuConfig{CurrentPath: r.URL.Path, Groups: tabs}
	})
	handSet := serveSectionMenu(t, func(r *http.Request) SectionMenuConfig {
		return SectionMenuConfig{CurrentPath: r.URL.RequestURI(), Groups: []SectionGroup{{Label: "Orders", Items: []SectionItem{{Label: "Index", Href: "/orders/"}, {Label: "Orders", Href: "/orders", Active: true}}}}}
	})
	otherScreen := serveSectionMenu(t, func(r *http.Request) SectionMenuConfig {
		return SectionMenuConfig{CurrentPath: r.URL.RequestURI(), Groups: []SectionGroup{{Label: "Orders", Items: []SectionItem{{Label: "All", Href: "/orders"}, {Label: "Open", Href: "/orders?status=open"}, {Label: "Reports", Href: "/reports", Active: true}}}}}
	})
	runSectionMenuCases(t, []sectionMenuCase{
		{"heading and item", heading + "/orders?status=open", []string{"Open"}, []string{"Open"}},
		{"request query, filter tab", fromRequest + "/orders?status=open", []string{"Open"}, []string{"Open"}},
		{"request query, paged view", fromRequest + "/orders?page=2", nil, nil},
		{"path-only menu, paged view", pathOnly + "/orders?page=2", []string{"All"}, nil},
		{"hand-set item", handSet + "/orders", []string{"Orders"}, []string{"Orders"}},
		{"other screen mark", otherScreen + "/orders?page=2", []string{"Reports"}, []string{"Reports"}},
	})
}

func TestSectionMenuServerAndBrowserKeyAlike(t *testing.T) {
	menu := serveSectionMenu(t, func(r *http.Request) SectionMenuConfig {
		return SectionMenuConfig{Ctx: reqWithMeta(r, false), Groups: []SectionGroup{{Label: "Pages", Items: []SectionItem{
			{Label: "All", Href: "/orders"}, {Label: "Open", Href: "/orders?status=open#details"},
			{Label: "Escaped", Href: "/orders%3Fstatus=open"}, {Label: "Slash", Href: "/docs/a/b"},
			{Label: "Encoded slash", Href: "/docs/a%2Fb"}, {Label: "Café", Href: "/café"},
			{Label: "Thé", Href: "/th%C3%A9"}, {Label: "Pipe", Href: "/a|b%2Fc"}, {Label: "Caret", Href: "/a^b"},
		}}}}
	})
	runSectionMenuCases(t, []sectionMenuCase{
		{"escaped ?", menu + "/orders%3Fstatus=open", []string{"Escaped"}, []string{"Escaped"}},
		{"escaped /", menu + "/docs/a%2Fb", []string{"Encoded slash"}, []string{"Encoded slash"}},
		{"plain /", menu + "/docs/a/b", []string{"Slash"}, []string{"Slash"}},
		{"raw Unicode", menu + "/caf%C3%A9", []string{"Café"}, []string{"Café"}},
		{"escaped Unicode", menu + "/thé", []string{"Thé"}, []string{"Thé"}},
		{"fragment", menu + "/orders?status=open#details", []string{"Open"}, []string{"Open"}},
		{"raw |", menu + "/a|b%2Fc", []string{"Pipe"}, []string{"Pipe"}},
		{"raw ^", menu + "/a^b", []string{"Caret"}, []string{"Caret"}},
	})
	frag := serveSectionMenu(t, func(r *http.Request) SectionMenuConfig {
		return SectionMenuConfig{Ctx: reqWithMeta(r, false), Groups: []SectionGroup{{Label: "Pages", Items: []SectionItem{{Label: "Details", Href: "/orders#details?spec"}, {Label: "Ask", Href: "/ask"}}}}}
	})
	runSectionMenuCases(t, []sectionMenuCase{{"? in fragment", frag + "/orders?page=2", []string{"Details"}, []string{"Details"}}})
}

func TestSectionMenuHydrationResolvesHrefs(t *testing.T) {
	menu := serveSectionMenu(t, func(r *http.Request) SectionMenuConfig {
		return SectionMenuConfig{CurrentPath: r.URL.RequestURI(), Groups: []SectionGroup{{Label: "Pages", Items: []SectionItem{
			{Label: "All", Href: "/orders"}, {Label: "Open", Href: "?status=open"},
			{Label: "Café", Href: "/search?q=café"}, {Label: "Tea", Href: "/search?q=tea"}, {Label: "Here", Href: "/docs/../here"},
		}}}}
	})
	runSectionMenuCases(t, []sectionMenuCase{
		{"query-only href", menu + "/orders?status=open", []string{"Open"}, []string{"Open"}},
		{"raw Unicode query", menu + "/search?q=caf%C3%A9", []string{"Café"}, []string{"Café"}},
		{"dot segments", menu + "/here", []string{"Here"}, []string{"Here"}},
	})
}

func TestSectionMenuSameOriginAbsoluteHref(t *testing.T) {
	tabs := func(open string) string {
		return serveSectionMenu(t, func(r *http.Request) SectionMenuConfig {
			href := strings.NewReplacer(
				"PADDED", strings.Replace(r.Host, ":", ":0", 1),
				"SHORTV4", strings.Replace(r.Host, "127.0.0.1", "127.1", 1),
				"PCV4", strings.Replace(r.Host, "127.0.0.1", "127%2E0%2E0%2E1", 1),
				"HOST", r.Host,
			).Replace(open)
			return SectionMenuConfig{Ctx: reqWithMeta(r, true), Groups: []SectionGroup{{Label: "Orders", Items: []SectionItem{
				{Label: "All", Href: "/orders"}, {Label: "Open", Href: href},
			}}}}
		})
	}
	absolute := tabs("http://HOST/orders?status=open")
	runSectionMenuCases(t, []sectionMenuCase{
		{"padded port", tabs("http://PADDED/orders?status=open") + "/orders?status=open", []string{"Open"}, []string{"Open"}},
		{"absolute", absolute + "/orders?status=open", []string{"Open"}, []string{"Open"}},
		{"upper case", tabs("HTTP://HOST/orders?status=open") + "/orders?status=open", []string{"Open"}, []string{"Open"}},
		{"other page", absolute + "/orders", []string{"All"}, []string{"All"}},
		{"protocol-relative", tabs("//HOST/orders?status=open") + "/orders?status=open", []string{"All"}, []string{"All"}},
		{"double-port", tabs("http://HOST:080/orders?status=open") + "/orders?status=open", []string{"All"}, []string{"All"}},
		{"short IPv4", tabs("http://SHORTV4/orders?status=open") + "/orders?status=open", []string{"Open"}, []string{"Open"}},
		{"pct IPv4", tabs("http://PCV4/orders?status=open") + "/orders?status=open", []string{"Open"}, []string{"Open"}},
		{"same-scheme rel", tabs("http:/orders?status=open") + "/orders?status=open", []string{"Open"}, []string{"Open"}},
	})
}

func TestSectionMenuNavigationKeepsStoredChoice(t *testing.T) {
	for _, tc := range []struct {
		name, stored string
		filter       bool
	}{
		{"filter then Escape, stored closed", "'0'", true},
		{"in-page link, stored closed", "'0'", false},
		{"in-page link, no stored choice", "null", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runStoredChoiceCase(t, tc.stored, tc.filter)
		})
	}
}

func runStoredChoiceCase(t *testing.T, stored string, filter bool) {
	t.Helper()
	const input = `.cui-section-menu__rail .cui-section-menu__filter-input`
	url := filterMenuSite(t)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
	var start, nav, end subgroupRead
	var soft bool
	steps := []chromedp.Action[chromedp.Void]{
		chromedp.Navigate(url + "/docs/auth"), chromedp.WaitVisible(chromedp.CSS(input)), menuReady,
		chromedp.Evaluate[chromedp.Void](`(() => { const d = document.querySelector('.cui-section-menu__rail details.cui-section-menu__subgroup'); const k = 'gofastr.disclosure.' + encodeURIComponent(d.getAttribute('data-hui-disclosure-persist')); ` + stored + ` === null ? sessionStorage.removeItem(k) : sessionStorage.setItem(k, ` + stored + `); })()`),
		chromedp.Reload(), chromedp.WaitVisible(chromedp.CSS(input)), menuReady, chromedp.Sleep(150 * time.Millisecond),
		chromedptest.EvalInto(subgroupState, &start), chromedp.Evaluate[chromedp.Void](`window.__softNav = 1`),
	}
	if filter {
		steps = append(steps,
			chromedp.Evaluate[chromedp.Void](`(() => { const i = document.querySelector('`+input+`'); i.value = 'Button'; i.dispatchEvent(new Event('input', { bubbles: true })); })()`),
			chromedp.Sleep(150*time.Millisecond), chromedp.Click(chromedp.CSS(`.cui-section-menu__rail a[href="/components/button"]`)))
	} else {
		steps = append(steps, chromedp.Click(chromedp.ID(`go`)))
	}
	steps = append(steps,
		chromedp.Poll[chromedp.Void](`document.getElementById('page')?.textContent === '/components/button'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(`window.__softNav === 1`, &soft), chromedptest.EvalInto(subgroupState, &nav))
	if filter {
		steps = append(steps,
			chromedp.Evaluate[chromedp.Void](`document.querySelector('`+input+`').dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }))`),
			chromedp.Sleep(200*time.Millisecond))
	}
	steps = append(steps, chromedptest.EvalInto(subgroupState, &end))
	if err := chromedp.Do(ctx, steps...); err != nil {
		t.Fatal(err)
	}
	want := "none"
	if stored == "'0'" {
		want = `"0"`
	}
	if start.Open || storedText(start.Stored) != want || !soft || !end.Open || end.Current != "Button" || storedText(nav.Stored) != want || storedText(end.Stored) != want {
		t.Errorf("stored choice mismatch: start=%+v nav=%+v end=%+v soft=%v wantStored=%s", start, nav, end, soft, want)
	}
}

func TestSectionMenuNoPersistKeepsCurrentGroupOpen(t *testing.T) {
	for _, disclosureFirst := range []bool{false, true} {
		name := "activelink first"
		if disclosureFirst {
			name = "disclosure first"
		}
		t.Run(name, func(t *testing.T) {
			url := menuSite(t, menuSiteOpts{
				menu: func(path string) SectionMenuConfig {
					return SectionMenuConfig{AriaLabel: "Docs", NoPersist: true, CurrentPath: path, Groups: []SectionGroup{
						{Label: "Guides", Items: []SectionItem{{Label: "Auth", Href: "/docs/auth"}}},
						{Label: "Components", Items: []SectionItem{{Subgroup: "Inputs", Label: "Button", Href: "/components/button"}, {Subgroup: "Inputs", Label: "Checkbox", Href: "/components/checkbox"}}},
					}}
				},
				paths: []string{"/docs/auth", "/components/button", "/components/checkbox"}, disclosureFirst: disclosureFirst,
			})
			ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
			var start, end subgroupRead
			if err := chromedp.Do(ctx,
				chromedp.Navigate(url+"/docs/auth"), chromedp.WaitVisible(chromedp.ID(`go`)), menuReady,
				chromedptest.EvalInto(subgroupState, &start), chromedp.Click(chromedp.ID(`go`)),
				chromedp.Poll[chromedp.Void](`document.getElementById('page')?.textContent === '/components/button'`, chromedp.WithPollingTimeout(10*time.Second)),
				chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(subgroupState, &end),
			); err != nil {
				t.Fatal(err)
			}
			if start.Open || !end.Open || end.Current != "Button" {
				t.Errorf("NoPersist subgroup mismatch: start=%+v end=%+v", start, end)
			}
		})
	}
}

func TestSectionMenuPersistentRailKeepsOffsetOnBack(t *testing.T) {
	url := menuSite(t, menuSiteOpts{
		menu: func(path string) SectionMenuConfig {
			cfg := longMenu()
			cfg.FillColumn, cfg.CurrentPath = true, path
			return cfg
		},
		paths: []string{"/alpha/0", "/gamma/12"}, column: "width:240px;height:260px;display:flex;flex-direction:column",
	})
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
	const body = `document.querySelector('.cui-section-menu__rail > .cui-section-menu__body')`
	var deep, seen, after float64
	if err := chromedp.Do(ctx,
		chromedp.Navigate(url+"/alpha/0"), chromedp.WaitVisible(chromedp.ID(`go`)), menuReady, chromedp.Sleep(200*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](body+`.scrollTop = 300`), chromedp.Sleep(300*time.Millisecond),
		chromedp.Click(chromedp.ID(`go`)),
		chromedp.Poll[chromedp.Void](`document.getElementById('page')?.textContent === '/gamma/12'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(400*time.Millisecond), chromedptest.EvalInto(body+`.scrollTop`, &deep),
		chromedp.Evaluate[chromedp.Void](`addEventListener('gofastr:navigate', () => { window.__seen = `+body+`.scrollTop; })`),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.Poll[chromedp.Void](`document.getElementById('page')?.textContent === '/alpha/0'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(400*time.Millisecond), chromedptest.EvalInto(`window.__seen`, &seen), chromedptest.EvalInto(body+`.scrollTop`, &after),
	); err != nil {
		t.Fatal(err)
	}
	if deep < 400 || seen < 290 || seen > 310 || after < 290 || after > 310 {
		t.Errorf("Back offset mismatch: deep=%v seen=%v after=%v", deep, seen, after)
	}
}

func TestSectionMenuHrefLessLinkIsNotCurrent(t *testing.T) {
	menu := serveSectionMenu(t, func(r *http.Request) SectionMenuConfig {
		return SectionMenuConfig{CurrentPath: r.URL.RequestURI(), Groups: []SectionGroup{{Label: "Pages", Items: []SectionItem{{Label: "Backslash", Href: `/a\b`}, {Label: "Slash", Href: "/a/b"}}}}}
	})
	runSectionMenuCases(t, []sectionMenuCase{{"backslash ahead of slash", menu + "/a/b", []string{"Slash"}, []string{"Slash"}}})
}

func TestSectionMenuChromiumParitySpecialURLs(t *testing.T) {
	var host string
	menu := serveSectionMenu(t, func(r *http.Request) SectionMenuConfig {
		ctx := render.WithRequestOrigin(render.WithRequestPath(r.Context(), r.URL.Path), "http://"+r.Host)
		return SectionMenuConfig{Ctx: ctx, CurrentPath: r.URL.RequestURI(), Groups: []SectionGroup{{Label: "Pages", Items: []SectionItem{
			{Label: "Triple", Href: "http:///" + host + "/triple"},
			{Label: "FullwidthIP", Href: "http://127。1:" + strings.Split(host, ":")[1] + "/ip"},
			{Label: "ColonRef", Href: "http:/url://ref"},
		}}}}
	})
	host = strings.TrimPrefix(menu, "http://")
	runSectionMenuCases(t, []sectionMenuCase{
		{"triple-slash", menu + "/triple", []string{"Triple"}, []string{"Triple"}},
		{"fullwidth IPv4", menu + "/ip", []string{"FullwidthIP"}, []string{"FullwidthIP"}},
		{"colon ref", menu + "/url://ref", []string{"ColonRef"}, []string{"ColonRef"}},
	})
}

func TestSectionMenuFilterClearKeepsCurrentGroup(t *testing.T) {
	url := filterMenuSite(t)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
	const sub, input = `.cui-section-menu__rail details.cui-section-menu__subgroup`, `.cui-section-menu__rail .cui-section-menu__filter-input`
	const stored = `(() => { const d = document.querySelector('` + sub + `'); return sessionStorage.getItem('gofastr.disclosure.' + encodeURIComponent(d.getAttribute('data-hui-disclosure-persist'))); })()`
	setFilter := func(q string) chromedp.Action[chromedp.Void] {
		return chromedp.Evaluate[chromedp.Void](`(() => { const i = document.querySelector('` + input + `'); i.value = ` + fmt.Sprintf("%q", q) + `; i.dispatchEvent(new Event('input', { bubbles: true })); })()`)
	}
	var atStart, afterFilter, afterNav, afterClear *string
	var openFiltered, open, soft bool
	var current string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(url+"/docs/auth"), chromedp.WaitVisible(chromedp.CSS(input)), menuReady, chromedp.Sleep(150*time.Millisecond),
		chromedptest.EvalInto(stored, &atStart), setFilter("Button"), chromedp.Sleep(150*time.Millisecond),
		chromedptest.EvalInto(`document.querySelector('`+sub+`').open`, &openFiltered), chromedptest.EvalInto(stored, &afterFilter),
		chromedp.Evaluate[chromedp.Void](`window.__softNav = 1`),
		chromedp.Click(chromedp.CSS(`.cui-section-menu__rail a[href="/components/button"]`)),
		chromedp.Poll[chromedp.Void](`document.getElementById('page')?.textContent === '/components/button'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(`window.__softNav === 1`, &soft), chromedptest.EvalInto(stored, &afterNav),
		setFilter(""), chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`document.querySelector('`+sub+`').open`, &open),
		chromedptest.EvalInto(`document.querySelector('`+sub+` a[aria-current="page"]')?.textContent || ''`, &current),
		chromedptest.EvalInto(stored, &afterClear),
	); err != nil {
		t.Fatal(err)
	}
	if atStart != nil || !openFiltered || !soft || strings.TrimSpace(current) != "Button" || !open || afterFilter != nil || afterNav != nil || afterClear != nil {
		t.Errorf("filter clear mismatch: openFiltered=%v soft=%v open=%v current=%q stored=%s/%s/%s/%s",
			openFiltered, soft, open, current, storedText(atStart), storedText(afterFilter), storedText(afterNav), storedText(afterClear))
	}
}

func TestSectionMenuQueryTabsHaveOneCurrentPage(t *testing.T) {
	menu := serveSectionMenu(t, func(r *http.Request) SectionMenuConfig {
		return SectionMenuConfig{CurrentPath: r.URL.RequestURI(), Groups: []SectionGroup{{
			Label: "Orders", Items: []SectionItem{{Label: "All", Href: "/orders"}, {Label: "Open", Href: "/orders?status=open"}},
		}}}
	})
	runSectionMenuCases(t, []sectionMenuCase{
		{"open tab", menu + "/orders?status=open", []string{"Open"}, []string{"Open"}},
		{"all tab", menu + "/orders", []string{"All"}, []string{"All"}},
	})
}

func TestSectionMenuRefusedHrefIgnoresActive(t *testing.T) {
	menu := serveSectionMenu(t, func(r *http.Request) SectionMenuConfig {
		return SectionMenuConfig{CurrentPath: r.URL.RequestURI(), Groups: []SectionGroup{{Label: "Pages", Items: []SectionItem{{Label: "Backslash", Href: `/a\b`, Active: true}, {Label: "Slash", Href: "/a/b"}}}}}
	})
	runSectionMenuCases(t, []sectionMenuCase{{"hand-set refused href", menu + "/a/b", []string{"Slash"}, []string{"Slash"}}})
}

func TestSectionMenuTrimsHrefEnds(t *testing.T) {
	menu := serveSectionMenu(t, func(r *http.Request) SectionMenuConfig {
		return SectionMenuConfig{CurrentPath: r.URL.RequestURI(), Groups: []SectionGroup{{Label: "Pages", Items: []SectionItem{
			{Label: "Section", Href: " #sec"}, {Label: "Orders", Href: " /orders"}, {Label: "Hi", Href: "/search?q=hi "}, {Label: "Tea", Href: "/search?q=tea"},
		}}}}
	})
	runSectionMenuCases(t, []sectionMenuCase{
		{"leading space", menu + "/orders", []string{"Orders"}, []string{"Orders"}},
		{"trailing space query", menu + "/search?q=hi", []string{"Hi"}, []string{"Hi"}},
	})
}

func TestSectionMenuActiveNeedsAPageLink(t *testing.T) {
	for _, href := range []string{" #sec", "   "} {
		menu := serveSectionMenu(t, func(r *http.Request) SectionMenuConfig {
			return SectionMenuConfig{CurrentPath: r.URL.RequestURI(), Groups: []SectionGroup{{Label: "Pages", Items: []SectionItem{{Label: "Section", Href: href, Active: true}, {Label: "Orders", Href: "/orders"}}}}}
		})
		runSectionMenuCases(t, []sectionMenuCase{{"hand-set " + strconv.Quote(href), menu + "/orders", []string{"Orders"}, []string{"Orders"}}})
	}
}

func TestMenuFilterKeepsLocaleDigits(t *testing.T) {
	cfg := sampleMenu()
	cfg.Ctx = i18n.WithContext(context.Background(), i18n.Locale{Tag: "ar-EG"})
	cfg.Filter = true
	cfg.Groups = []SectionGroup{{Label: "Group", Items: []SectionItem{{Label: "Alpha", Href: "/alpha"}, {Label: "Beta", Href: "/beta"}}}}
	body := `<script>document.documentElement.lang = 'ar-EG';</script>` + SectionMenu(cfg).String()
	ctx := chromedptest.Context(t)
	var filtered, cleared string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(menuPage(t, body, true)),
		chromedptest.EvalInto(`(() => { const input = document.querySelector('.cui-section-menu__filter-input'); input.value = 'Alpha'; input.dispatchEvent(new Event('input')); return document.querySelector('.cui-section-menu__count').textContent; })()`, &filtered),
		chromedptest.EvalInto(`(() => { const input = document.querySelector('.cui-section-menu__filter-input'); input.value = ''; input.dispatchEvent(new Event('input')); return document.querySelector('.cui-section-menu__count').textContent; })()`, &cleared),
	); err != nil {
		t.Fatal(err)
	}
	if filtered != "١/٢" || cleared != "٢" {
		t.Fatalf("filtered=%q cleared=%q; want ١/٢ and ٢", filtered, cleared)
	}
}

func TestSectionMenuFreshLoadRevealsReloadKeeps(t *testing.T) {
	activeLink := mustActiveLink(t)
	css := kitCSS(&sectionMenuStyle)
	page := func(path string) string {
		cfg := longMenu()
		cfg.FillColumn = true
		cfg.Groups[0].Items[0].Href = "/top"
		cfg.Groups[2].Items[12].Href = "/deep"
		if path == "/top" {
			cfg.Groups[0].Items[0].Active = true
		} else {
			cfg.Groups[2].Items[12].Active = true
		}
		return fmt.Sprintf(`<!doctype html><meta charset=utf-8><style>body{margin:0;font-family:sans-serif}</style><style>%s</style><div style="width:240px;height:260px;display:flex;flex-direction:column">%s</div><script src="/__menu-runtime.js"></script><script>%s</script><script>%s</script>`, css, SectionMenu(cfg), activeLink, sectionMenuJS)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serveRuntimeJS(w, r) {
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, page(r.URL.Path))
	}))
	t.Cleanup(srv.Close)
	const rail = `.cui-section-menu__rail > .cui-section-menu__body`
	const railState = `(() => { const body = document.querySelector('` + rail + `'), a = body.querySelector('a[aria-current="page"]'), b = body.getBoundingClientRect(), r = a.getBoundingClientRect(); return { scrollTop: body.scrollTop, restored: !!body._cuiScrollRestored, inView: r.top >= b.top && r.bottom <= b.bottom }; })()`
	type railRead struct {
		ScrollTop float64 `json:"scrollTop"`
		Restored  bool    `json:"restored"`
		InView    bool    `json:"inView"`
	}
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
	var top, fresh, reloaded railRead
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/top"), chromedp.WaitVisible(chromedp.CSS(rail)), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(railState, &top),
		chromedp.Navigate(srv.URL+"/deep"), chromedp.WaitVisible(chromedp.CSS(rail)), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(railState, &fresh),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('`+rail+`').scrollTop = 0`), chromedp.Sleep(300*time.Millisecond),
		chromedp.Reload(), chromedp.WaitVisible(chromedp.CSS(rail)), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(railState, &reloaded),
	); err != nil {
		t.Fatal(err)
	}
	if top.ScrollTop != 0 || !top.InView || fresh.Restored || !fresh.InView || fresh.ScrollTop <= 0 || !reloaded.Restored || reloaded.ScrollTop != 0 || reloaded.InView {
		t.Errorf("restore mismatch: top=%+v fresh=%+v reloaded=%+v", top, fresh, reloaded)
	}
}
