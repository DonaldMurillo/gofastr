package headless

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/heapprofiler"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

const (
	keptRoutes       = `<script type="application/json" id="gofastr-routes">[{"path":"/p1"},{"path":"/p2"}]</script>`
	pageScrollLocked = `document.documentElement.style.overflow === 'hidden'`
)

func tabsStrip(name string, labels ...string) render.HTML {
	tabs := make([]Tab, len(labels))
	for i, l := range labels {
		tabs[i] = Tab{Label: l, Panel: render.Text(l + " panel")}
	}
	return Tabs(TabsProps{Name: name, Tabs: tabs, StateAttrs: true}, nil)
}

func TestE2E_ThemeToggleArrivingAsASwapRootIsInitialised(t *testing.T) {
	toggleGroup := `<div data-hui-theme-toggle="" role="radiogroup" aria-label="Colour scheme">` +
		`<button type="button" role="radio" aria-checked="false" data-hui-theme-option="light">Light</button>` +
		`<button type="button" role="radio" aria-checked="false" data-hui-theme-option="auto">Auto</button>` +
		`<button type="button" role="radio" aria-checked="false" data-hui-theme-option="dark">Dark</button></div>`
	body := `<a id="top" href="#main" data-hui-back-to-top="">Top</a><div id="isle" data-cui-signal="theme" data-cui-signal-mode="html"><p id="before">before</p></div><a id="swap" href="?theme=1" data-cui-rpc="/__hui/theme" data-cui-rpc-method="GET" data-cui-rpc-signal="theme">Swap</a>`
	_, ctx := openBehaviorMux(t, body, func(mux *http.ServeMux) {
		mux.HandleFunc("/__hui/theme", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, toggleGroup)
		})
	}, NavigationBehaviorName)
	mustClick(t, ctx, `#swap`)
	mustPoll(t, ctx, `(() => { const opt = document.querySelector('[data-hui-theme-option="auto"]'); return !!opt && opt.getAttribute('aria-checked') === 'true'; })()`, "toggle group swap root never initialised")
}

func TestE2E_ChordSkipsRichTextEditors(t *testing.T) {
	page := `<div data-hui-shortcut-focus="/" data-hui-shortcut-target="#q"><input id="q" name="q"></div>` +
		`<button type="button" data-hui-shortcut-click="k" onclick="window.__k=(window.__k||0)+1">K</button>` +
		`<button type="button" data-hui-shortcut-click="?" onclick="window.__help=(window.__help||0)+1">Help</button>` +
		`<div id="ed" contenteditable="true">draft</div><div id="tb" role="textbox" tabindex="0">draft</div>`
	ctx := openBehavior(t, page, NavigationBehaviorName)
	press := func(target, init string) string {
		return `document.getElementById('` + target + `').focus(); document.getElementById('` + target + `').dispatchEvent(new KeyboardEvent('keydown',{` + init + `,bubbles:true,cancelable:true}));`
	}
	mustEval(t, ctx, press("ed", `key:'/'`)+`window.__ed = document.activeElement === document.getElementById('ed');`+
		press("tb", `key:'/'`)+`window.__tb = document.activeElement === document.getElementById('tb');`+
		`document.body.focus(); document.activeElement.blur && document.activeElement.blur();`+
		`document.dispatchEvent(new KeyboardEvent('keydown',{key:'K',shiftKey:true,bubbles:true,cancelable:true}));`+
		`document.dispatchEvent(new KeyboardEvent('keydown',{key:'?',shiftKey:true,bubbles:true,cancelable:true}));`)
	got := evalInto[struct {
		Ed, Tb  bool
		K, Help int
	}](t, ctx, `({ed: window.__ed, tb: window.__tb, k: window.__k||0, help: window.__help||0})`)
	if !got.Ed || !got.Tb || got.K != 0 || got.Help != 1 {
		t.Fatalf("chord results = %+v", got)
	}
}

func TestE2E_ChordMatchesAliasesAndMacOptionCode(t *testing.T) {
	page := `<button type="button" data-hui-shortcut-click="Alt+R" onclick="window.__altR=(window.__altR||0)+1">Refresh</button>` +
		`<button type="button" data-hui-shortcut-click="Opt+K" onclick="window.__optK=(window.__optK||0)+1">OptK</button>` +
		`<button type="button" data-hui-shortcut-click="Esc" onclick="window.__esc=(window.__esc||0)+1">Esc</button>` +
		`<button type="button" data-hui-shortcut-click="Space" onclick="window.__space=(window.__space||0)+1">Space</button>` +
		`<button type="button" data-hui-shortcut-click="Up" onclick="window.__up=(window.__up||0)+1">Up</button>`
	ctx := openBehavior(t, page, NavigationBehaviorName)
	mustEval(t, ctx,
		`document.dispatchEvent(new KeyboardEvent('keydown',{key:'®',code:'KeyR',altKey:true,bubbles:true,cancelable:true}));`+
			`document.dispatchEvent(new KeyboardEvent('keydown',{key:'‰',code:'KeyR',altKey:true,shiftKey:true,bubbles:true,cancelable:true}));`+
			`document.dispatchEvent(new KeyboardEvent('keydown',{key:'˚',code:'KeyK',altKey:true,bubbles:true,cancelable:true}));`+
			`document.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',code:'Escape',bubbles:true,cancelable:true}));`+
			`document.dispatchEvent(new KeyboardEvent('keydown',{key:' ',code:'Space',bubbles:true,cancelable:true}));`+
			`document.dispatchEvent(new KeyboardEvent('keydown',{key:'ArrowUp',code:'ArrowUp',bubbles:true,cancelable:true}));`)
	got := evalInto[struct{ AltR, OptK, Esc, Space, Up int }](t, ctx, `({altR: window.__altR||0, optK: window.__optK||0, esc: window.__esc||0, space: window.__space||0, up: window.__up||0})`)
	if got.AltR != 1 || got.OptK != 1 || got.Esc != 1 || got.Space != 1 || got.Up != 1 {
		t.Fatalf("alias chord counts = %+v, want all 1", got)
	}
}

func TestBackToTopThresholdTracksPage(t *testing.T) {
	page := func(threshold int) string {
		return fmt.Sprintf(`<a href="#" data-hui-back-to-top data-hui-back-to-top-threshold="%d">Top</a>`, threshold)
	}
	b := startBehaviorServer(t, page(950), func(mux *http.ServeMux) {
		mux.HandleFunc("/next", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<main>`+page(130)+page(370)+`</main>`)
		})
		mux.HandleFunc("/empty", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<main id="empty">No links</main>`)
		})
	})
	ctx := behaviorPage(t, b)
	mustPoll(t, ctx, `document.getElementById('cui-backtotop-sentinel')?.style.height === '950px'`, "initial threshold not armed")
	for _, next := range []struct {
		path string
		want int
	}{{"/next", 370}, {"/empty", 0}} {
		mustEval(t, ctx, `window.__gofastr.navigate('`+next.path+`')`)
		mustPollf(t, ctx, fmt.Sprintf(`location.pathname === %q && document.getElementById('cui-backtotop-sentinel').style.height === '%dpx'`, next.path, next.want), "%s threshold != %d", next.path, next.want)
	}
}

func TestBackToTopRemovalLowersThreshold(t *testing.T) {
	for _, thresholds := range [][2]int{{100, 800}, {170, 640}} {
		t.Run(fmt.Sprint(thresholds), func(t *testing.T) {
			page := fmt.Sprintf(`<a href="#" data-hui-back-to-top data-hui-back-to-top-threshold="%d">Top</a><div data-cui-signal="threshold" data-cui-signal-mode="html"><a href="#" data-hui-back-to-top data-hui-back-to-top-threshold="%d">Top</a></div>`, thresholds[0], thresholds[1])
			ctx := behaviorPage(t, startBehaviorServer(t, page))
			mustPoll(t, ctx, fmt.Sprintf(`document.getElementById('cui-backtotop-sentinel')?.style.height === '%dpx'`, thresholds[1]), "initial threshold not armed")
			mustEval(t, ctx, `window.__gofastr.setSignal('threshold', '')`)
			mustPollf(t, ctx, fmt.Sprintf(`document.getElementById('cui-backtotop-sentinel').style.height === '%dpx'`, thresholds[0]), "removal did not lower to %d", thresholds[0])
			mustEval(t, ctx, `document.querySelector('[data-hui-back-to-top]').remove()`)
			mustPoll(t, ctx, `document.getElementById('cui-backtotop-sentinel').style.height === '0px'`, "final removal did not clear threshold")
		})
	}
}

func TestBackToTopReattachedLinkRearms(t *testing.T) {
	ctx := behaviorPage(t, startBehaviorServer(t, `<a id="low" href="#" data-hui-back-to-top data-hui-back-to-top-threshold="100">Low</a><a id="high" href="#" data-hui-back-to-top data-hui-back-to-top-threshold="800">High</a>`))
	mustPoll(t, ctx, `document.getElementById('cui-backtotop-sentinel')?.style.height === '800px'`, "initial threshold not armed")
	mustEval(t, ctx, `window.detachedTop = document.getElementById('high'); window.detachedTop.remove()`)
	mustPoll(t, ctx, `document.getElementById('cui-backtotop-sentinel').style.height === '100px'`, "removing 800px link did not lower threshold")
	mustEval(t, ctx, `document.querySelector('main').append(window.detachedTop)`)
	mustPoll(t, ctx, `document.getElementById('cui-backtotop-sentinel').style.height === '800px'`, "reattached 800px link ignored")
}

func TestE2E_TabsKeyboardContract(t *testing.T) {
	ctx := openBehavior(t, string(tabsStrip("kb", "General", "Secrets", "Advanced")), TabsBehaviorName)
	mustEval(t, ctx, `document.querySelector('[data-hui-tabs] [role="tab"][tabindex="0"]').focus()`)
	dispatchKey(t, ctx, "", "ArrowRight")
	mustPoll(t, ctx, `document.querySelector('[data-hui-tabs] [aria-selected="true"]').textContent === 'Secrets' && document.activeElement.textContent === 'Secrets'`, "ArrowRight did not move selection and focus")
	dispatchKey(t, ctx, "", "End")
	mustPoll(t, ctx, `document.querySelector('[data-hui-tabs] [aria-selected="true"]').textContent === 'Advanced'`, "End did not select last tab")
	dispatchKey(t, ctx, "", "Home")
	mustPoll(t, ctx, `document.querySelector('[data-hui-tabs] [aria-selected="true"]').textContent === 'General'`, "Home did not select first tab")
	idx := evalInto[[]int](t, ctx, `Array.from(document.querySelectorAll('[data-hui-tabs] [role="tab"]')).map(t => t.tabIndex)`)
	if len(idx) != 3 || idx[0] != 0 || idx[1] != -1 || idx[2] != -1 {
		t.Fatalf("roving tabindex = %v, want [0 -1 -1]", idx)
	}
}

func TestE2E_TabsArrowsSwapInRTL(t *testing.T) {
	ctx := openBehavior(t, `<div dir="rtl">`+string(tabsStrip("rtl", "One", "Two"))+`</div>`, TabsBehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-tabs] [role="tab"][tabindex="0"]').focus()`), pressKey("ArrowLeft"))
	mustPoll(t, ctx, `document.querySelector('[data-hui-tabs] [aria-selected="true"]').textContent === 'Two'`, "ArrowLeft (RTL) failed")
	dispatchKey(t, ctx, "", "ArrowRight")
	mustPoll(t, ctx, `document.querySelector('[data-hui-tabs] [aria-selected="true"]').textContent === 'One'`, "ArrowRight (RTL) failed")
}

func TestE2E_TabsInsertedStripArmedOnceSingleListener(t *testing.T) {
	ctx := openBehavior(t, string(tabsStrip("first", "A", "B")), TabsBehaviorName)
	mustEval(t, ctx, `(() => { window.__kdCount = 0; const orig = document.addEventListener.bind(document); document.addEventListener = function (t) { if (t === 'keydown') window.__kdCount++; return orig.apply(this, arguments); }; const d = document.createElement('div'); d.innerHTML = `+strconv.Quote(string(tabsStrip("second", "X", "Y")))+`; document.body.appendChild(d.firstElementChild); })()`)
	mustPoll(t, ctx, `!!document.querySelector('[data-hui-tabs] [aria-selected="true"][data-cui-signal-set^="second"]') || document.querySelectorAll('[data-hui-tabs]').length === 2`, "inserted strip never arrived")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.querySelectorAll('[data-hui-tabs]')[1].querySelector('[role="tab"][tabindex="0"]').focus()`), pressKey("ArrowRight"))
	mustPoll(t, ctx, `Array.from(document.querySelectorAll('[data-hui-tabs]')[1].querySelectorAll('[role="tab"]')).some(t => t.textContent === 'Y' && t.getAttribute('aria-selected') === 'true')`, "inserted strip never armed")
	if n := evalInt(t, ctx, `window.__kdCount`); n != 0 {
		t.Fatalf("%d document keydown listeners added on insertion, want 0", n)
	}
}

func TestE2E_TabsVacateRestoreOnShowRoundTrip(t *testing.T) {
	strip := Tabs(TabsProps{Name: "vac", VacateHidden: true, StateAttrs: true, Tabs: []Tab{
		{Label: "One", Panel: render.HTML(`<p id="vac-p1">First panel body</p>`)},
		{Label: "Two", Panel: render.HTML(`<p id="vac-p2">Second panel body</p>`)},
	}}, nil)
	ctx := openBehavior(t, string(strip), TabsBehaviorName)
	mustPoll(t, ctx, `document.getElementById('vac-panel-1')?.children.length === 0 && document.querySelector('script[data-hui-tabs-stash]') !== null`, "hidden panel not vacated")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-tabs] [role="tab"][tabindex="0"]').focus()`), pressKey("ArrowRight"), chromedp.Sleep(200*time.Millisecond))
	mustPoll(t, ctx, `document.getElementById('vac-panel-1').querySelector('#vac-p2') !== null && document.querySelector('script[data-hui-tabs-stash]') === null`, "vacated panel not restored")
	chromedptest.MustDo(t, ctx, pressKey("ArrowLeft"), chromedp.Sleep(150*time.Millisecond), pressKey("ArrowRight"), chromedp.Sleep(150*time.Millisecond))
	if n := evalInt(t, ctx, `document.querySelectorAll('#vac-panel-1 #vac-p2').length`); n != 1 {
		t.Fatalf("restored panel carries %d copies, want 1", n)
	}
}

func TestE2E_TabsDisabledTabIgnoresClicks(t *testing.T) {
	strip := Tabs(TabsProps{Name: "dis", StateAttrs: true, Tabs: []Tab{
		{Label: "General", Panel: render.Text("General panel")},
		{Label: "Locked", Panel: render.Text("Locked panel"), Disabled: true},
	}}, nil)
	ctx := openBehavior(t, string(strip), TabsBehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`dis-tab-1`)), chromedp.Sleep(200*time.Millisecond))
	got := evalInto[struct{ Selected, Signal, Hash string }](t, ctx, `({selected: document.querySelector('[data-hui-tabs] [aria-selected="true"]').textContent, signal: String(window.__gofastr.getSignal('dis')), hash: location.hash})`)
	if got.Selected != "General" || got.Signal == "1" || got.Hash != "" {
		t.Fatalf("click on disabled tab acted: %+v", got)
	}
}

func TestDisabledTabArrowsKeepOrder(t *testing.T) {
	for _, dir := range []string{"ltr", "rtl"} {
		page := `<div dir="` + dir + `">` + string(Tabs(TabsProps{Name: "disabled", Active: 1,
			Tabs: []Tab{{Label: "First"}, {Label: "Blocked", Disabled: true}, {Label: "Next"}, {Label: "Last"}}}, nil)) + `</div>`
		ctx := openBehavior(t, page, TabsBehaviorName)
		for _, key := range []string{"ArrowLeft", "ArrowRight"} {
			want := "First"
			if (key == "ArrowRight") != (dir == "rtl") {
				want = "Next"
			}
			var got string
			chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.querySelector('[aria-disabled="true"]').focus()`), pressKey(key), chromedptest.EvalInto(`document.activeElement.textContent`, &got))
			if got != want {
				t.Errorf("%s %s: focused %q, want %q", dir, key, got, want)
			}
		}
	}
}

func TestE2E_TabsPanelsFollowSelection(t *testing.T) {
	strip := Tabs(TabsProps{Name: "pf", Tabs: []Tab{
		{Label: "General", Panel: render.Text("General panel")},
		{Label: "Secrets", Panel: render.Text("Secrets panel")},
		{Label: "Locked", Panel: render.Text("Locked panel"), Disabled: true},
	}}, nil)
	ctx := openBehavior(t, string(strip), TabsBehaviorName)
	mustClick(t, ctx, `#pf-tab-1`)
	mustPoll(t, ctx, `(() => { const p = i => document.getElementById('pf-panel-' + i); return !p(1).hasAttribute('hidden') && p(1).tabIndex === 0 && !p(1).hasAttribute('aria-hidden') && p(0).getAttribute('hidden') === 'until-found' && p(0).tabIndex === -1 && p(0).getAttribute('aria-hidden') === 'true' && p(2).getAttribute('hidden') === ''; })()`, "panels did not follow selection")
}

func TestE2E_TabsFoundPanelSelectsItsTab(t *testing.T) {
	strip := Tabs(TabsProps{Name: "fs", Tabs: []Tab{
		{Label: "General", Panel: render.Text("General panel")},
		{Label: "Secrets", Panel: render.HTML(`<p id="needle">API key</p>`)},
		{Label: "Locked", Panel: render.HTML(`<p id="locked">Locked text</p>`), Disabled: true},
	}}, nil)
	ctx := openBehavior(t, string(strip), TabsBehaviorName)
	mustEval(t, ctx, `location.hash = '#needle'`)
	mustPoll(t, ctx, `document.querySelector('#fs-tab-1').getAttribute('aria-selected') === 'true' && String(window.__gofastr.getSignal('fs')) === '1' && document.querySelector('#needle').checkVisibility() && document.querySelector('#fs-panel-0').getAttribute('hidden') === 'until-found'`, "revealing second panel failed")
	mustEval(t, ctx, `location.hash = '#locked'`)
	if !evalBool(t, ctx, `!document.querySelector('#locked').checkVisibility() && document.querySelector('#fs-tab-1').getAttribute('aria-selected') === 'true'`) {
		t.Fatal("fragment link opened disabled tab panel")
	}
}

func TestE2E_TabsFragmentOnLoadSelectsItsTab(t *testing.T) {
	for _, tc := range []struct {
		name, frag string
		vacate     bool
	}{{"text in the panel", "#needle", false}, {"the panel itself", "#ld-panel-1", false}, {"a vacated panel", "#ld-panel-1", true}} {
		t.Run(tc.name, func(t *testing.T) {
			strip := Tabs(TabsProps{Name: "ld", VacateHidden: tc.vacate, Tabs: []Tab{
				{Label: "General", Panel: render.Text("General panel")},
				{Label: "Secrets", Panel: render.HTML(`<p id="needle">API key</p>`)},
			}}, nil)
			b := startBehaviorServer(t, string(strip))
			ctx := behaviorBrowserCtx(t)
			chromedptest.MustDo(t, ctx, chromedp.Navigate(b.srv.URL+"/"+tc.frag), chromedp.WaitVisible(chromedp.ID(`ready`)))
			mustPoll(t, ctx, modLoadedExpr(TabsBehaviorName), "headless-tabs never loaded")
			mustPoll(t, ctx, `document.querySelector('#ld-tab-1').getAttribute('aria-selected') === 'true' && document.querySelector('[data-hui-tabs]').getAttribute('data-active') === '1' && !document.querySelector('#ld-panel-1').hasAttribute('hidden') && !!document.querySelector('#needle') && document.querySelector('#needle').checkVisibility() && document.querySelector('#ld-panel-0').getAttribute('hidden') === 'until-found'`, "loading fragment did not select second tab")
		})
	}
}

func TestTabsServerPaintsNoAriaHidden(t *testing.T) {
	hasNot(t, Tabs(TabsProps{Name: "na", Tabs: []Tab{{Label: "One", Panel: render.Text("one")}, {Label: "Two", Panel: render.Text("two")}}}, nil), "aria-hidden", "no-script reveal would leave panel hidden from AT")
}

func TestE2E_TabsEarlyClickIsNotTakenForAReveal(t *testing.T) {
	ctx := openBehavior(t, string(tabsStrip("first", "A", "B")), TabsBehaviorName)
	strip := string(Tabs(TabsProps{Name: "early", Tabs: []Tab{{Label: "One", Panel: render.Text("one")}, {Label: "Two", Panel: render.Text("two")}}}, nil))
	mustEval(t, ctx, `(() => { const d = document.createElement('div'); d.innerHTML = `+strconv.Quote(strip)+`; d.firstElementChild.setAttribute('data-active', '1'); document.body.appendChild(d.firstElementChild); })()`)
	mustPoll(t, ctx, `(() => { const w = document.querySelector('[data-cui-signal="early"]'); return !!w && w.getAttribute('data-active') === '1' && document.getElementById('early-tab-1').getAttribute('aria-selected') === 'true' && !document.getElementById('early-panel-1').hasAttribute('hidden') && document.getElementById('early-panel-0').getAttribute('hidden') === 'until-found'; })()`, "early click was undone")
}

const (
	serverOwnedSidebar = `<div data-hui-sidebar id="srv" data-collapsed="true"><button type="button" id="srv-toggle" data-hui-sidebar-toggle aria-controls="srv-inline" aria-expanded="false" aria-label="Expand navigation" data-hui-sidebar-collapse-label="Collapse sidebar" data-hui-sidebar-expand-label="Expand sidebar"><span aria-hidden="true">&#8249;</span></button><nav aria-label="Primary"><ul id="srv-inline"><li><a href="/">Home</a></li></ul></nav></div>`
	autoSidebar        = `<div data-hui-sidebar id="auto" data-hui-sidebar-storage="test.sidebar.key"><button type="button" id="auto-toggle" data-hui-sidebar-toggle aria-controls="auto-inline" aria-expanded="true" aria-label="Collapse navigation" data-hui-sidebar-collapse-label="Collapse sidebar" data-hui-sidebar-expand-label="Expand sidebar"><span aria-hidden="true">&#8249;</span></button><nav aria-label="Primary"><ul id="auto-inline"><li><a href="/">Home</a></li></ul></nav></div>`
	groupsSidebar      = `<div data-hui-sidebar id="groups"><nav aria-label="Secondary"><ul><li><button type="button" id="grp" data-hui-sidebar-group-toggle aria-expanded="false" aria-controls="groups-inline-g1"><span>Settings</span></button><ul id="groups-inline-g1" hidden><li><a href="/settings/profile">Profile</a></li></ul></li></ul></nav></div>`
)

func TestE2E_SidebarServerOwnedCollapseIgnoresStorage(t *testing.T) {
	ctx := openBehavior(t, serverOwnedSidebar, SidebarBehaviorName)
	var before, after string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`(() => { localStorage.setItem('gofastr.sidebar.ui-sidebar-drawer.collapsed', 'false'); localStorage.setItem('gofastr.sidebar-collapse.' + encodeURIComponent('gofastr.sidebar.ui-sidebar-drawer.collapsed'), 'false'); })()`),
		chromedptest.EvalInto(`[document.getElementById('srv').getAttribute('data-collapsed'), document.getElementById('srv-toggle').getAttribute('aria-expanded'), document.getElementById('srv-toggle').getAttribute('aria-label')].join('|')`, &before),
		chromedp.Click(chromedp.ID(`srv-toggle`)),
		chromedptest.EvalInto(`[document.getElementById('srv').getAttribute('data-collapsed'), document.getElementById('srv-toggle').getAttribute('aria-expanded'), document.getElementById('srv-toggle').getAttribute('aria-label'), localStorage.length].join('|')`, &after),
	)
	if before != "true|false|Expand navigation" || after != "false|true|Collapse sidebar|2" {
		t.Fatalf("before=%q after=%q", before, after)
	}
}

func TestE2E_SidebarAutoRestoreAndGroupToggle(t *testing.T) {
	b := startBehaviorServer(t, "", func(mux *http.ServeMux) {
		mux.HandleFunc("/auto", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, `<!doctype html><html><head><script type="application/json" id="gofastr-behaviors">%s</script></head><body><span id="ready">ready</span>%s%s<script src="/__gofastr/runtime.js"></script></body></html>`, runtime.BehaviorsJSON(), autoSidebar, groupsSidebar)
		})
	})
	ctx := behaviorPage(t, b)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`localStorage.setItem('gofastr.sidebar-collapse.' + encodeURIComponent('test.sidebar.key'), 'true')`), chromedp.Navigate(b.srv.URL+"/auto"))
	mustPoll(t, ctx, modLoadedExpr(SidebarBehaviorName), "sidebar never loaded")
	var before, after string
	chromedptest.MustDo(t, ctx,
		chromedptest.EvalInto(`[document.getElementById('auto').getAttribute('data-collapsed'), document.getElementById('auto-toggle').getAttribute('aria-label'), getComputedStyle(document.getElementById('groups-inline-g1')).display].join('|')`, &before),
		chromedp.Click(chromedp.ID(`auto-toggle`)),
		chromedp.Click(chromedp.ID(`grp`)),
		chromedptest.EvalInto(`[localStorage.getItem('gofastr.sidebar-collapse.' + encodeURIComponent('test.sidebar.key')), document.getElementById('grp').getAttribute('aria-expanded'), document.getElementById('groups-inline-g1').hasAttribute('hidden')].join('|')`, &after),
	)
	if before != "true|Expand sidebar|none" || after != "false|true|false" {
		t.Fatalf("before=%q after=%q", before, after)
	}
}

func TestE2E_SidebarStorageKeyIsEncoded(t *testing.T) {
	ctx := openBehavior(t, `<div data-hui-sidebar data-hui-sidebar-collapse="none"></div><div id="host"></div>`, SidebarBehaviorName)
	var foreign, namespaced string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('host').innerHTML = '<div data-hui-sidebar id="sbx" data-hui-sidebar-storage="gofastr.planted-by-attr"><button type="button" id="sbxc" data-hui-sidebar-toggle>Collapse</button></div>'`),
		chromedp.Sleep(300*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('sbxc').click()`),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`String(localStorage.getItem('gofastr.planted-by-attr'))`, &foreign),
		chromedptest.EvalInto(`String(localStorage.getItem('gofastr.sidebar-collapse.' + encodeURIComponent('gofastr.planted-by-attr')))`, &namespaced),
	)
	if (foreign != "null" && foreign != "") || (namespaced != "true" && namespaced != "false") {
		t.Fatalf("foreign=%q namespaced=%q", foreign, namespaced)
	}
}

func TestE2E_SidebarLinkClickIsNavigationNotCollapse(t *testing.T) {
	sidebar := Sidebar(SidebarProps{Variant: "collapsible", Collapse: "auto", CollapseStorageKey: "k", Items: []SidebarItem{{Label: "Intro", Href: "#intro"}}, NavLabel: "Docs", ID: "sb"}, nil)
	ctx := openBehavior(t, string(sidebar), SidebarBehaviorName)
	var before, afterLink, afterToggle, flipped, labelAfter string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`window.__prev = 'unset'; document.addEventListener('click', function (e) { window.__prev = e.defaultPrevented; });`),
		chromedptest.EvalInto(`String(document.getElementById('sb').getAttribute('data-collapsed'))`, &before),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('#sb a[href="#intro"]').click()`), chromedp.Sleep(150*time.Millisecond),
		chromedptest.EvalInto(`String(window.__prev)`, &afterLink),
		chromedptest.EvalInto(`String(document.getElementById('sb').getAttribute('data-collapsed'))`, &afterToggle),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('#sb [data-hui-sidebar-toggle]').click()`), chromedp.Sleep(150*time.Millisecond),
		chromedptest.EvalInto(`String(document.getElementById('sb').getAttribute('data-collapsed'))`, &flipped),
		chromedptest.EvalInto(`String(document.querySelector('#sb [data-hui-sidebar-toggle]').getAttribute('aria-label'))`, &labelAfter),
	)
	if afterLink != "false" || afterToggle != before || flipped == before || flipped == "" || labelAfter != "Docs" {
		t.Fatalf("before=%q afterLink=%q afterToggle=%q flipped=%q label=%q", before, afterLink, afterToggle, flipped, labelAfter)
	}
}

func TestE2E_BareRegionGroupToggleOpens(t *testing.T) {
	body := SidebarRegion(SidebarProps{NavLabel: "Sections", GroupMarkup: "button", GroupIDPrefix: "bare",
		Items: []SidebarItem{{Label: "Home", Href: "/"}, {Label: "Settings", Children: []SidebarItem{{Label: "Profile", Href: "/settings/profile"}}}}}, nil)
	ctx := openBehavior(t, string(body), SidebarBehaviorName)
	const toggle = `document.querySelector('[data-hui-sidebar-group-toggle]')`
	const panel = `document.getElementById(` + toggle + `.getAttribute('aria-controls'))`
	mustPoll(t, ctx, toggle+`.getAttribute('aria-expanded') === 'false' && `+panel+`.hidden`, "group did not ship closed")
	mustEval(t, ctx, toggle+`.click()`)
	mustPoll(t, ctx, toggle+`.getAttribute('aria-expanded') === 'true' && !`+panel+`.hidden`, "group toggle click did not open panel")
}

func railPage(nav render.HTML) string {
	return string(nav) + `<div id="region"><section id="one" style="min-height:120vh">Section one</section><section id="two" style="min-height:120vh">Section two</section><section id="three" style="min-height:120vh">Section three</section></div>`
}

func railActiveExpr(sel, id string) string {
	return `(() => { const a = document.querySelector('` + sel + ` a[href="#` + id + `"]'); return !!a && a.getAttribute('aria-current') === 'true' && a.classList.contains('is-active'); })()`
}

func threeItemRail(label string) render.HTML {
	return Rail(RailProps{Label: label, ObserveSelector: "#region", Items: []RailItem{{Anchor: "one", Text: "One"}, {Anchor: "two", Text: "Two"}, {Anchor: "three", Text: "Three"}}}, nil)
}

func twoItemTOC() render.HTML {
	return TableOfContents(TableOfContentsProps{TargetSelector: "#region", Items: []TOCItem{{ID: "one", Label: "One"}, {ID: "two", Label: "Two"}}}, nil)
}

func TestE2E_RailMarksTheAnchorWhoseSectionIsInView(t *testing.T) {
	ctx := openBehavior(t, railPage(threeItemRail("On this page")), RailBehaviorName)
	mustPoll(t, ctx, railActiveExpr("[data-hui-rail]", "one"), "bootstrap did not mark one")
	mustEval(t, ctx, `document.getElementById('two').scrollIntoView()`)
	mustPoll(t, ctx, railActiveExpr("[data-hui-rail]", "two"), "scroll to two did not mark two")
	if n := evalInt(t, ctx, `document.querySelectorAll('[data-hui-rail] a[aria-current]').length`); n != 1 {
		t.Fatalf("%d anchors marked, want 1", n)
	}
}

func TestE2E_RailStaticAndMalformedSelectorAreSafe(t *testing.T) {
	static := Rail(RailProps{Label: "Steps", Items: []RailItem{{Anchor: "one", Text: "One"}}}, nil)
	b, _ := openBehaviorMux(t, railPage(static), nil)
	for range 5 {
		if b.hits.Load() != 0 {
			t.Fatal("static rail loaded headless-rail")
		}
	}
	broken := Rail(RailProps{Label: "Steps", ObserveSelector: "#a:not(", Items: []RailItem{{Anchor: "one", Text: "One"}}}, nil)
	ctx2 := openBehavior(t, railPage(broken), RailBehaviorName)
	mustPoll(t, ctx2, `!!document.querySelector('[data-hui-rail] a[href="#one"]')`, "rail link lost")
}

func TestE2E_TOCListIsServerRenderedAndActiveStateMoves(t *testing.T) {
	ctx := openBehavior(t, railPage(twoItemTOC()), TOCBehaviorName, RailBehaviorName)
	mustPoll(t, ctx, railActiveExpr("[data-hui-toc]", "one"), "toc did not mark one")
	mustEval(t, ctx, `document.getElementById('two').scrollIntoView()`)
	mustPoll(t, ctx, railActiveExpr("[data-hui-toc]", "two"), "toc did not move to two")
}

func TestE2E_RailSkipsSectionUnderStickyHeader(t *testing.T) {
	for _, top := range []string{"--ui-sticky-top:100px", "--ui-sticky-top:calc(40px + calc(2 * 25px + 10px))", "--ui-sticky-top:40px;--ui-sheet-bar-offset:60px", "--ui-sheet-bar-offset:100px"} {
		t.Run(top, func(t *testing.T) {
			ctx := behaviorPage(t, startBehaviorServer(t, `<style>:root{`+top+`}</style>`+railPage(twoItemTOC())))
			mustPoll(t, ctx, railActiveExpr("[data-hui-toc]", "one"), "bootstrap did not mark one")
			mustEval(t, ctx, `(() => { const one = document.getElementById('one'); scrollTo(0, one.offsetTop + one.offsetHeight - 50); })()`)
			mustPoll(t, ctx, railActiveExpr("[data-hui-toc]", "two"), "section behind sticky header kept active")
		})
	}
}

func TestE2E_RailBandFollowsResize(t *testing.T) {
	ctx := behaviorPage(t, startBehaviorServer(t, `<style>@media (max-width: 600px) { :root { --ui-sheet-bar-offset: 100px } }</style>`+railPage(twoItemTOC())))
	chromedptest.MustDo(t, ctx, chromedp.EmulateViewport(1280, 800))
	mustPoll(t, ctx, railActiveExpr("[data-hui-toc]", "one"), "bootstrap did not mark one")
	chromedptest.MustDo(t, ctx, chromedp.EmulateViewport(390, 800), chromedp.Evaluate[chromedp.Void](`(() => { const one = document.getElementById('one'); scrollTo(0, one.offsetTop + one.offsetHeight - 50); })()`))
	mustPoll(t, ctx, railActiveExpr("[data-hui-toc]", "two"), "after narrowing section behind bar kept active")
}

func TestE2E_RailReleasesRemovedNav(t *testing.T) {
	ctx := behaviorPage(t, startBehaviorServer(t, railPage(twoItemTOC())))
	mustPoll(t, ctx, railActiveExpr("[data-hui-toc]", "one"), "bootstrap did not mark one")
	mustEval(t, ctx, `(() => { const nav = document.querySelector('[data-hui-toc]'); window.__navRef = new WeakRef(nav); nav.remove(); window.__gofastr._moduleScanners['headless-rail'](document); })()`)
	for range 5 {
		var released bool
		chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`new Promise((done) => requestAnimationFrame(() => done()))`, chromedp.EvalAwaitPromise), chromedptest.Send(heapprofiler.CollectGarbage, cdp.Empty{}), chromedptest.EvalInto(`window.__navRef.deref() === undefined`, &released))
		if released {
			return
		}
	}
	t.Fatal("removed nav still held after scan and GC")
}

func TestE2E_RailIgnoresSliverInBand(t *testing.T) {
	for _, spacer := range []string{"0px", "100.4px"} {
		t.Run(spacer, func(t *testing.T) {
			page := `<style>body{margin:0}</style><div style="height:` + spacer + `"></div>` + string(twoItemTOC()) + `<div id="region"><section id="one" style="height:1000px">One</section><section id="two" style="height:2000px">Two</section></div>`
			ctx := behaviorPage(t, startBehaviorServer(t, page))
			mustPoll(t, ctx, railActiveExpr("[data-hui-toc]", "one"), "bootstrap did not mark one")
			mustEval(t, ctx, `document.getElementById('two').scrollIntoView()`)
			mustPoll(t, ctx, railActiveExpr("[data-hui-toc]", "two"), "section one sliver kept active")
		})
	}
}

func TestE2E_RailArmsInsertedMarkupWithoutDoubleBinding(t *testing.T) {
	first := Rail(RailProps{Label: "First", ObserveSelector: "#region", Items: []RailItem{{Anchor: "one", Text: "One"}}}, nil)
	ctx := openBehavior(t, railPage(first), RailBehaviorName)
	second := string(Rail(RailProps{Label: "Second", ObserveSelector: "#region", ID: "late-rail", Items: []RailItem{{Anchor: "one", Text: "One"}}}, nil))
	mustEval(t, ctx, `(() => { const d = document.createElement('div'); d.innerHTML = `+strconv.Quote(second)+`; document.body.appendChild(d.firstElementChild); })()`)
	mustPoll(t, ctx, railActiveExpr("#late-rail", "one"), "inserted rail never armed")
	if n := evalInt(t, ctx, `document.querySelectorAll('a[aria-current="true"]').length`); n != 2 {
		t.Fatalf("%d anchors marked, want 2", n)
	}
}

func TestE2E_RailMarksLastPassedAfterJump(t *testing.T) {
	page := string(threeItemRail("Steps")) + `<div style="height:150vh">Intro</div><div id="region"><section id="one" style="height:60vh">One</section><section id="two" style="height:60vh">Two</section><section id="three" style="height:60vh">Three</section></div><div style="height:300vh">After</div>`
	ctx := behaviorPage(t, startBehaviorServer(t, page))
	mustPoll(t, ctx, railActiveExpr("[data-hui-rail]", "one"), "bootstrap did not mark one")
	mustEval(t, ctx, `window.scrollTo(0, document.documentElement.scrollHeight)`)
	mustPoll(t, ctx, railActiveExpr("[data-hui-rail]", "three"), "jump past sections kept old mark")
}

func TestE2E_RailFollowsASwappedRegion(t *testing.T) {
	ctx := openBehavior(t, railPage(threeItemRail("On this page")), RailBehaviorName)
	mustPoll(t, ctx, railActiveExpr("[data-hui-rail]", "one"), "bootstrap did not mark one")
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`(() => { document.getElementById('region').innerHTML = ['one','two','three'].map(id => '<section id="' + id + '" style="min-height:120vh">Swapped ' + id + '</section>').join(''); })()`),
		chromedp.Sleep(200*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('two').scrollIntoView()`),
	)
	mustPoll(t, ctx, railActiveExpr("[data-hui-rail]", "two"), "swapped region did not mark two")
}

func TestE2E_RailScrollsToAndMarksAnEncodedFragment(t *testing.T) {
	nav := Rail(RailProps{Label: "Contents", ObserveSelector: "#region", Items: []RailItem{{Anchor: "start", Text: "Start"}, {Anchor: "chapter%20one", Text: "Chapter one"}}}, nil)
	ctx := behaviorPage(t, startBehaviorServer(t, string(nav)+`<div id="region"><section id="start" style="min-height:120vh">Start</section><section id="chapter%20one" style="min-height:120vh">Chapter one</section></div>`))
	mustPoll(t, ctx, railActiveExpr("[data-hui-rail]", "start"), "did not mark start")
	mustClick(t, ctx, `[data-hui-rail] a[href="#chapter%2520one"]`)
	mustPoll(t, ctx, railActiveExpr("[data-hui-rail]", "chapter%2520one"), "did not mark encoded fragment")
}

var railPaths = []struct{ name, prefix string }{{"native", ""}, {"fallback", `<script>delete Element.prototype.checkVisibility</script>`}}

func TestRailSkipsHiddenTargets(t *testing.T) {
	for _, path := range railPaths {
		t.Run(path.name, func(t *testing.T) {
			for _, hidden := range []string{`<section id="concealed" hidden>Hidden</section>`, `<section id="concealed" style="display:none">Hidden</section>`, `<details><summary>More</summary><section id="concealed">Hidden</section></details>`} {
				t.Run(hidden, func(t *testing.T) {
					nav := Rail(RailProps{Label: "Sections", ObserveSelector: "#region", Items: []RailItem{{Anchor: "visible", Text: "Visible"}, {Anchor: "concealed", Text: "Hidden"}}}, nil)
					ctx := openBehavior(t, path.prefix+string(nav)+`<div style="height:120vh"></div><div id="region"><section id="visible" style="height:120vh">Visible</section>`+hidden+`</div><div style="height:200vh"></div>`, RailBehaviorName)
					if evalBool(t, ctx, railActiveExpr("[data-hui-rail]", "concealed")) {
						t.Error("hidden target active above sections")
					}
					chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`(() => { const s = document.getElementById('visible'); scrollTo(0, s.offsetTop + s.offsetHeight + 100); })()`), chromedp.Poll[chromedp.Void](railActiveExpr("[data-hui-rail]", "visible"), chromedp.WithPollingTimeout(2*time.Second)))
				})
			}
		})
	}
}

func TestRailBootSkipsHiddenTargets(t *testing.T) {
	for _, path := range railPaths {
		t.Run(path.name, func(t *testing.T) {
			for _, sc := range []struct{ name, body, active string }{
				{"hidden first", `<section id="concealed" hidden>Hidden</section><section id="visible">Visible</section>`, "visible"},
				{"hidden last", `<section id="visible">Visible</section><section id="concealed" hidden>Hidden</section>`, "visible"},
				{"closed details", `<details><summary>More</summary><section id="concealed">Hidden</section></details><section id="visible">Visible</section>`, "visible"},
				{"all hidden", `<section id="concealed" hidden>Hidden</section>`, ""},
			} {
				t.Run(sc.name, func(t *testing.T) {
					nav := Rail(RailProps{Label: "Sections", ObserveSelector: "#region", Items: []RailItem{{Anchor: "concealed", Text: "Hidden"}, {Anchor: "visible", Text: "Visible"}}}, nil)
					ctx := openBehavior(t, path.prefix+string(nav)+`<div style="height:120vh"></div><div id="region">`+sc.body+`</div>`, RailBehaviorName)
					var active string
					chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))`, chromedp.EvalAwaitPromise), chromedptest.EvalInto(`document.querySelector('[data-hui-rail] a.is-active')?.getAttribute('href').slice(1) || ''`, &active))
					if active != sc.active {
						t.Fatalf("active = %q, want %q", active, sc.active)
					}
				})
			}
		})
	}
}

func TestE2E_RailAtTheTopReplacesAStaleMark(t *testing.T) {
	stale := `<script>(() => { const a = document.querySelector('[data-hui-rail] a[href="#three"]'); a.classList.add('is-active'); a.setAttribute('aria-current', 'true'); })()</script>`
	ctx := openBehavior(t, string(threeItemRail("On this page"))+`<div style="height:60vh"></div>`+railPage("")+stale, RailBehaviorName)
	mustPoll(t, ctx, railActiveExpr("[data-hui-rail]", "one"), "kept stale mark instead of one")
	if n := evalInt(t, ctx, `document.querySelectorAll('[data-hui-rail] a[aria-current], [data-hui-rail] a.is-active').length`); n != 1 {
		t.Fatalf("%d anchors marked, want 1", n)
	}
}

func tbItem(id string) render.HTML {
	return render.Tag("div", html.Attrs{"id": id}, Button(ButtonProps{ID: "btn-" + id, Label: id}, nil))
}

func tbPinned(id string) render.HTML {
	return render.Tag("div", Merge(html.Attrs{"id": id}, ToolbarPinHooks()), Button(ButtonProps{ID: "btn-" + id, Label: id}, nil))
}

func tbOrderExpr(id string) string {
	return `(() => { const bar = document.getElementById('` + id + `'), menu = bar.querySelector('[data-hui-toolbar-overflow-menu]'); return [...bar.children].filter(el => el !== menu).map(el => el.id || 'spacer').join(','); })()`
}

func TestE2E_ToolbarOverflowCollapsesPreservesStateAndRestores(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	bar := Toolbar(ToolbarProps{ID: "tb", Overflow: true}, nil,
		render.Tag("div", Merge(ToolbarPinHooks(), html.Attrs{"id": "grp-pin"}), Button(ButtonProps{ID: "btn-pin", Label: "PinnedPrimaryAction"}, nil)),
		render.Tag("div", html.Attrs{"id": "grp-mid"}, Button(ButtonProps{ID: "btn-mid", Label: "MiddleFormattingTools"}, nil)),
		render.Tag("div", html.Attrs{"id": "grp-end"}, Button(ButtonProps{ID: "btn-end", Label: "TrailingExportActions"}, nil)),
	)
	page := `<style>#wrap{width:900px}#tb{display:flex;flex-wrap:wrap;gap:8px}#tb[data-hui-toolbar-ready]{flex-wrap:nowrap}#tb>div{flex-shrink:0;white-space:nowrap}#tb button{min-width:180px}</style><div id="wrap">` + string(bar) + `</div>`
	ctx := openBehavior(t, page, ToolbarBehaviorName, DisclosureBehaviorName)
	mustPoll(t, ctx, `document.querySelector('#tb [data-hui-toolbar-overflow-menu]').hidden === true && document.querySelector('#tb [data-hui-toolbar-overflow-panel]').childElementCount === 0`, "wide toolbar should hide overflow")
	mustEval(t, ctx, `document.getElementById('wrap').style.width = '300px'`)
	mustPoll(t, ctx, `(() => { const m = document.querySelector('#tb [data-hui-toolbar-overflow-menu]'), p = document.querySelector('#tb [data-hui-toolbar-overflow-panel]'); return !m.hidden && document.querySelector('#tb > #grp-pin') !== null && [...p.children].map(el => el.id).join(',') === 'grp-mid,grp-end'; })()`, "narrow toolbar collapse wrong")
	mustClick(t, ctx, `#tb [data-hui-toolbar-overflow-menu] > summary`)
	mustPoll(t, ctx, `document.querySelector('#tb [data-hui-toolbar-overflow-menu]').open === true`, "overflow did not open")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('btn-mid').setAttribute('aria-pressed', 'true')`), chromedp.KeyEvent(kb.Escape))
	mustPoll(t, ctx, `document.querySelector('#tb [data-hui-toolbar-overflow-menu]').open === false`, "Escape did not close overflow")
	mustEval(t, ctx, `document.getElementById('wrap').style.width = '900px'`)
	mustPoll(t, ctx, `document.querySelector('#tb [data-hui-toolbar-overflow-menu]').hidden === true && `+tbOrderExpr("tb")+` === 'grp-pin,grp-mid,grp-end' && document.getElementById('btn-mid').getAttribute('aria-pressed') === 'true'`, "widening toolbar failed")
}

func TestE2E_ToolbarPinnedOrderAndFocus(t *testing.T) {
	bar := Toolbar(ToolbarProps{ID: "tools", Overflow: true}, nil, tbItem("a"), tbPinned("middle"), tbItem("b"), ToolbarSpacer(nil), tbPinned("last"))
	ctx := behaviorPage(t, startBehaviorServer(t, `<style>#tools{display:flex;width:270px}#tools>div[id]{flex:none;width:100px}#tools details{flex:none;width:50px}#tools [data-hui-toolbar-overflow-panel]{position:absolute}</style>`+string(bar)))
	mustPoll(t, ctx, `document.querySelector('#tools [data-hui-toolbar-overflow-panel]')?.childElementCount===2`, "toolbar didn't collapse")
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS("#tools summary")), chromedptest.PressEnter(), chromedp.KeyEvent(kb.Tab))
	mustPoll(t, ctx, `document.activeElement.id==='btn-a'`, "Tab didn't enter overflow")
	resize := func(width, order, count, focus string) {
		t.Helper()
		mustEval(t, ctx, `document.getElementById('tools').style.width='`+width+`px'`)
		mustPollf(t, ctx, tbOrderExpr("tools")+`==='`+order+`' && document.querySelector('#tools [data-hui-toolbar-overflow-panel]').childElementCount===`+count+` && document.activeElement.id==='`+focus+`'`, "at %spx expected %s focus %s", width, order, focus)
	}
	resize("370", "a,middle,spacer,last", "1", "btn-a")
	resize("270", "middle,spacer,last", "2", "btn-a")
	resize("500", "a,middle,b,spacer,last", "0", "btn-a")
	resize("270", "middle,spacer,last", "2", "")
	mustPoll(t, ctx, `document.activeElement.matches('#tools summary')`, "closed overflow didn't receive focus")
	resize("500", "a,middle,b,spacer,last", "0", "btn-a")
}

func TestE2E_ToolbarSwapReplacesItemsCleanly(t *testing.T) {
	bar := Toolbar(ToolbarProps{ID: "tb-swap", Overflow: true}, nil, tbItem("a"), tbItem("b"), ToolbarSpacer(nil), tbPinned("last"))
	ctx := behaviorPage(t, startBehaviorServer(t, `<style>#tb-swap{display:flex;width:270px}#tb-swap>div[id]{flex:none;width:100px}#tb-swap details{flex:none;width:50px}</style>`+string(bar)))
	mustPoll(t, ctx, `document.querySelector('#tb-swap [data-hui-toolbar-overflow-panel]')?.childElementCount===1 && document.getElementById('b')?.parentElement?.matches('[data-hui-toolbar-overflow-panel]')`, "never collapsed b")
	mustEval(t, ctx, `(() => { const a2 = document.createElement('div'); a2.id = 'a2'; a2.textContent = 'A2'; document.getElementById('a').replaceWith(a2); document.getElementById('tb-swap').style.width = '500px'; })()`)
	mustPoll(t, ctx, tbOrderExpr("tb-swap")+` === 'a2,b,spacer,last' && !document.getElementById('a') && document.querySelector('#tb-swap [data-hui-toolbar-overflow-menu]').hidden === true`, "collapsed swap broke order")
	mustEval(t, ctx, `document.getElementById('tb-swap').style.width='270px'`)
	mustPoll(t, ctx, `document.getElementById('tb-swap').hasAttribute('data-hui-toolbar-collapsed')`, "did not re-collapse")
	mustEval(t, ctx, `(() => { const bar = document.getElementById('tb-swap'), menu = bar.querySelector('[data-hui-toolbar-overflow-menu]'), panel = menu.querySelector('[data-hui-toolbar-overflow-panel]'); for (const el of [...bar.children]) if (el !== menu) el.remove(); for (const el of [...panel.children]) el.remove(); window.__gofastr._moduleScanners['headless-toolbar'](bar.parentElement); })()`)
	mustPoll(t, ctx, `(() => { const bar = document.getElementById('tb-swap'); return bar.querySelector('[data-hui-toolbar-overflow-menu]').hidden === true && !bar.hasAttribute('data-hui-toolbar-collapsed') && !bar.hasAttribute('data-hui-toolbar-ready'); })()`, "empty swap left stale markers")
}

func TestE2E_ToolbarCollapsedPanelReplaceAndCachedWire(t *testing.T) {
	bar := Toolbar(ToolbarProps{ID: "tb-p", Overflow: true}, nil, tbItem("a"), tbItem("b"), tbItem("c"), ToolbarSpacer(nil), tbPinned("last"))
	ctx := behaviorPage(t, startBehaviorServer(t, `<style>#tb-p{display:flex;width:270px}#tb-p>div[id]{flex:none;width:100px}#tb-p details{flex:none;width:50px}</style>`+string(bar)))
	mustPoll(t, ctx, `document.querySelector('#tb-p [data-hui-toolbar-overflow-panel]')?.childElementCount===2`, "did not collapse b and c")
	mustEval(t, ctx, `(() => { const bar = document.getElementById('tb-p'); bar.querySelector('[data-hui-toolbar-overflow-menu]').open = true; document.getElementById('btn-c').focus(); const b2 = document.createElement('div'); b2.id = 'b2'; b2.textContent = 'B2'; document.getElementById('b').replaceWith(b2); bar.style.width = '271px'; })()`)
	mustPoll(t, ctx, `document.activeElement?.id==='btn-c'`, "self-heal dropped focus")
	mustEval(t, ctx, `document.getElementById('tb-p').style.width='600px'`)
	mustPoll(t, ctx, tbOrderExpr("tb-p")+` === 'a,b2,c,spacer,last'`, "replaced collapsed item wrong order")
	mustEval(t, ctx, `document.getElementById('tb-p').style.width = '270px'`)
	mustPoll(t, ctx, `document.querySelector('#tb-p [data-hui-toolbar-overflow-panel]')?.childElementCount===2`, "did not re-collapse")
	mustEval(t, ctx, `(() => { const old = document.getElementById('tb-p'), clone = old.cloneNode(true); old.replaceWith(clone); window.__gofastr._moduleScanners['headless-toolbar'](clone.parentElement); clone.style.width = '600px'; })()`)
	mustPoll(t, ctx, tbOrderExpr("tb-p")+` === 'a,b2,c,spacer,last' && !document.querySelector('#tb-p [data-hui-toolbar-overflow-menu]').hasAttribute('data-hui-toolbar-idx') && document.querySelector('#tb-p [data-hui-toolbar-overflow-menu]').hidden === true`, "cached collapsed toolbar failed to re-wire")
}

func TestE2E_ToolbarPanelMultiAppendAndFullReplaceFocus(t *testing.T) {
	bar := Toolbar(ToolbarProps{ID: "tb-m", Overflow: true}, nil, tbItem("a"), tbItem("b"), tbItem("c"), tbItem("d"), ToolbarSpacer(nil), tbPinned("last"))
	ctx := behaviorPage(t, startBehaviorServer(t, `<style>#tb-m{display:flex;width:370px}#tb-m>div[id]{flex:none;width:100px}#tb-m details{flex:none;width:50px}</style>`+string(bar)))
	mustPoll(t, ctx, `document.querySelector('#tb-m [data-hui-toolbar-overflow-panel]')?.childElementCount===2`, "did not collapse c and d")
	mustEval(t, ctx, `(() => { const bar = document.getElementById('tb-m'), panel = bar.querySelector('[data-hui-toolbar-overflow-panel]'); bar.querySelector('summary').focus(); for (const id of ['x', 'y']) { const el = document.createElement('div'); el.id = id; el.textContent = id; panel.appendChild(el); } bar.style.width = '900px'; })()`)
	mustPoll(t, ctx, tbOrderExpr("tb-m")+` === 'a,b,c,d,x,y,spacer,last' && document.activeElement?.id === 'btn-c'`, "multi-append order or focus restore failed")
	mustEval(t, ctx, `document.getElementById('tb-m').style.width='370px'`)
	mustPoll(t, ctx, `document.querySelector('#tb-m [data-hui-toolbar-overflow-panel]')?.childElementCount===4`, "did not collapse 4 items")
	mustEval(t, ctx, `(() => { const bar = document.getElementById('tb-m'), panel = bar.querySelector('[data-hui-toolbar-overflow-panel]'); document.getElementById('a').remove(); for (const child of [...panel.children]) { const repl = document.createElement('div'); repl.id = child.id + '2'; repl.textContent = repl.id; child.replaceWith(repl); } bar.style.width = '900px'; })()`)
	mustPoll(t, ctx, tbOrderExpr("tb-m")+` === 'b,c2,d2,x2,y2,spacer,last'`, "bar removal + full panel replacement broke order")
}

func TestE2E_PaneHostCraftedValueNoOp(t *testing.T) {
	ctx := openBehavior(t, string(PaneHost(PaneHostProps{Primary: render.Text("The list"), Secondary: render.Text("S"), Tertiary: render.Text("T")}, nil)), PaneHostBehaviorName)
	bad := evalInto[[]string](t, ctx, `(() => { window.__paneErr = ''; window.addEventListener('error', e => { window.__paneErr = e.message || String(e); }); var host = document.querySelector('[data-hui-panehost]'), ter = host.querySelector('[data-hui-pane="tertiary"]'), sec = host.querySelector('[data-hui-pane="secondary"]'), b1 = document.createElement('button'); b1.setAttribute('data-hui-pane-open-control', 'secondary"], [data-hui-pane="tertiary'); host.appendChild(b1); b1.click(); var bad = []; if (!ter.hasAttribute('hidden')) bad.push('wrong pane opened'); if (!sec.hasAttribute('hidden')) bad.push('secondary opened'); if (window.__paneErr) bad.push('threw: ' + window.__paneErr); return bad; })()`)
	if len(bad) > 0 {
		t.Errorf("SECURITY: crafted pane selector matched: %s", strings.Join(bad, "; "))
	}
}

func TestE2E_PaneHostDeepLinkRoundTrip(t *testing.T) {
	host := PaneHost(PaneHostProps{
		Primary: render.Join(
			render.Tag("button", kv("id", "keyed", "type", "button", "data-hui-pane-open-control", "secondary", "data-hui-pane-key", "k1"), render.Text("open k1")),
			render.Tag("button", kv("id", "unkeyed", "type", "button", "data-hui-pane-open-control", "tertiary"), render.Text("open tertiary")),
			render.Tag("button", kv("id", "close-ter", "type", "button", "data-hui-pane-close", "tertiary"), render.Text("close tertiary")),
		),
		Secondary: render.Text("S"), Tertiary: render.Text("T"), DeepLinkParam: "pane",
	}, nil)
	ctx := openBehavior(t, string(host), PaneHostBehaviorName)
	const param = `new URL(location.href).searchParams.get('pane')`
	const secOpen = `!document.querySelector('[data-hui-pane="secondary"]').hasAttribute('hidden')`
	const terOpen = `!document.querySelector('[data-hui-pane="tertiary"]').hasAttribute('hidden')`
	var afterKeyed, afterUnkeyed, afterCloseTer, afterBack, afterFwd string
	var secAfterKeyed, terAfterUnkeyed, terAfterClose, secAfterBack, secAfterFwd bool
	var lenAfterKeyed, lenAfterFwd, clicks int
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`window.__clicks = 0; document.getElementById('keyed').addEventListener('click', () => { window.__clicks++; });`),
		chromedp.Click(`#keyed`), chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(param, &afterKeyed), chromedptest.EvalInto(secOpen, &secAfterKeyed), chromedptest.EvalInto(`history.length`, &lenAfterKeyed),
		chromedp.Click(`#unkeyed`), chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(param, &afterUnkeyed), chromedptest.EvalInto(terOpen, &terAfterUnkeyed),
		chromedp.Click(`#close-ter`), chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(param, &afterCloseTer), chromedptest.EvalInto(terOpen, &terAfterClose),
		chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.Sleep(time.Second),
		chromedptest.EvalInto(param, &afterBack), chromedptest.EvalInto(secOpen, &secAfterBack),
		chromedp.Evaluate[chromedp.Void](`history.forward()`), chromedp.Sleep(time.Second),
		chromedptest.EvalInto(param, &afterFwd), chromedptest.EvalInto(secOpen, &secAfterFwd),
		chromedptest.EvalInto(`history.length`, &lenAfterFwd), chromedptest.EvalInto(`window.__clicks`, &clicks),
	)
	if afterKeyed != "secondary:k1" || !secAfterKeyed || afterUnkeyed != "secondary:k1" || !terAfterUnkeyed || afterCloseTer != "secondary:k1" || terAfterClose {
		t.Fatalf("open/close sequence wrong: keyed=%q/%v unkeyed=%q/%v close=%q/%v", afterKeyed, secAfterKeyed, afterUnkeyed, terAfterUnkeyed, afterCloseTer, terAfterClose)
	}
	if afterBack != "" || secAfterBack || afterFwd != "secondary:k1" || !secAfterFwd || clicks != 2 || lenAfterFwd != lenAfterKeyed {
		t.Fatalf("back/fwd wrong: back=%q/%v fwd=%q/%v clicks=%d len=%d->%d", afterBack, secAfterBack, afterFwd, secAfterFwd, clicks, lenAfterKeyed, lenAfterFwd)
	}
}

func TestE2E_PaneHostSwapIsOneHistoryEntry(t *testing.T) {
	host := PaneHost(PaneHostProps{
		Primary: render.Join(
			render.Tag("button", kv("id", "sec", "type", "button", "data-hui-pane-open-control", "secondary", "data-hui-pane-key", "a"), render.Text("a")),
			render.Tag("button", kv("id", "swap", "type", "button", "data-hui-pane-swap", "tertiary", "data-hui-pane-key", "b"), render.Text("b")),
		),
		Secondary: render.Text("S"), Tertiary: render.Text("T"), DeepLinkParam: "pane",
	}, nil)
	ctx := openBehavior(t, string(host), PaneHostBehaviorName)
	var before, after int
	var param string
	chromedptest.MustDo(t, ctx,
		chromedp.Click(`#sec`), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`history.length`, &before),
		chromedp.Click(`#swap`), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`history.length`, &after),
		chromedptest.EvalInto(`new URL(location.href).searchParams.get('pane')`, &param),
	)
	if param != "tertiary:b" || after != before+1 {
		t.Fatalf("param=%q len=%d->%d", param, before, after)
	}
}

func TestE2E_PaneHostBareCloseClosesTopmost(t *testing.T) {
	host := PaneHost(PaneHostProps{
		Primary: render.Join(
			render.Tag("button", kv("id", "open-sec", "type", "button", "data-hui-pane-open-control", "secondary"), render.Text("sec")),
			render.Tag("button", kv("id", "open-ter", "type", "button", "data-hui-pane-open-control", "tertiary"), render.Text("ter")),
			render.Tag("button", kv("id", "bare", "type", "button", "data-hui-pane-close", ""), render.Text("close")),
		),
		Secondary: render.Text("S"), Tertiary: render.Text("T"),
	}, nil)
	ctx := openBehavior(t, string(host), PaneHostBehaviorName)
	var secOpen, terHidden bool
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('open-sec').click(); document.getElementById('open-ter').click()`), chromedp.Sleep(300*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('bare').click()`), chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`!document.querySelector('[data-hui-pane="secondary"]').hasAttribute('hidden')`, &secOpen),
		chromedptest.EvalInto(`document.querySelector('[data-hui-pane="tertiary"]').hasAttribute('hidden')`, &terHidden),
	)
	if !secOpen || !terHidden {
		t.Errorf("secondary open=%v tertiary hidden=%v", secOpen, terHidden)
	}
}

func TestE2E_PaneHostAPIAndEvents(t *testing.T) {
	page := string(PaneHost(PaneHostProps{ID: "host-a", Primary: render.Text("P"), Secondary: render.Text("S")}, nil)) +
		`<script>window.__evts = []; document.addEventListener('pane-host:open', e => window.__evts.push(['open', e.detail.pane, e.target.id])); document.addEventListener('pane-host:close', e => window.__evts.push(['close', e.detail.pane, e.target.id]));</script>`
	ctx := openBehavior(t, page, PaneHostBehaviorName)
	var open, closed bool
	var raw string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`__gofastr.openPane('host-a', 'secondary')`), chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`!document.querySelector('[data-hui-pane="secondary"]').hasAttribute('hidden')`, &open),
		chromedp.Evaluate[chromedp.Void](`__gofastr.closePane('host-a', 'secondary')`), chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`document.querySelector('[data-hui-pane="secondary"]').hasAttribute('hidden')`, &closed),
		chromedptest.EvalInto(`JSON.stringify(window.__evts)`, &raw),
	)
	if !open || !closed || raw != `[["open","secondary","host-a"],["close","secondary","host-a"]]` {
		t.Fatalf("open=%v closed=%v evts=%s", open, closed, raw)
	}
}

func TestE2E_PaneHostOutsideTriggerTarget(t *testing.T) {
	mk := func(id string) string {
		return string(PaneHost(PaneHostProps{ID: id, Primary: render.Text("P " + id), Secondary: render.Text("S " + id)}, nil))
	}
	ctx := openBehavior(t, mk("first")+mk("second")+`<button type="button" id="outside" data-hui-pane-open-control="secondary" data-hui-pane-host-target="second">open</button>`, PaneHostBehaviorName)
	var firstClosed, secondOpen bool
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('outside').click()`), chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`document.getElementById('first').querySelector('[data-hui-pane="secondary"]').hasAttribute('hidden')`, &firstClosed),
		chromedptest.EvalInto(`!document.getElementById('second').querySelector('[data-hui-pane="secondary"]').hasAttribute('hidden')`, &secondOpen),
	)
	if !secondOpen || !firstClosed {
		t.Errorf("second open=%v first closed=%v", secondOpen, firstClosed)
	}
}

func phonePaneHost(tag string) string {
	return string(PaneHost(PaneHostProps{
		ExtraAttrs: kv("data-test-host", tag),
		Primary: render.Join(
			render.Tag("button", kv("id", "open-"+tag, "type", "button", "data-hui-pane-open-control", "secondary"), render.Text("open")),
			render.Tag("button", kv("id", "close-"+tag, "type", "button", "data-hui-pane-close", ""), render.Text("close")),
		),
		Secondary: render.Text("S"),
	}, nil))
}

func TestE2E_PaneLockFreedWhenHostSwappedOut(t *testing.T) {
	ctx := openBehavior(t, phonePaneHost("a"), PaneHostBehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.EmulateViewport(390, 800), chromedp.Evaluate[chromedp.Void](`document.getElementById('open-a').click()`))
	mustPoll(t, ctx, pageScrollLocked, "overlay drawer never took scroll lock")
	mustEval(t, ctx, `document.querySelector('[data-test-host="a"]').remove(); window.dispatchEvent(new CustomEvent('gofastr:navigate'))`)
	mustPoll(t, ctx, `document.documentElement.style.overflow === ''`, "swapped-out host kept scroll lock")
}

func TestE2E_PaneLocksAreOwnedPerHost(t *testing.T) {
	ctx := openBehavior(t, phonePaneHost("a")+phonePaneHost("b"), PaneHostBehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.EmulateViewport(390, 800), chromedp.Evaluate[chromedp.Void](`document.getElementById('open-a').click(); document.getElementById('open-b').click()`))
	mustPoll(t, ctx, `document.querySelectorAll('[data-hui-pane-mode="overlay"]').length === 2 && `+pageScrollLocked, "both drawers should hold lock")
	var locked bool
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('close-a').click()`), chromedp.Sleep(100*time.Millisecond), chromedptest.EvalInto(pageScrollLocked, &locked))
	if !locked {
		t.Fatal("closing one drawer released the other's lock")
	}
}

func openPhonePage(t *testing.T, b *behaviorServer, path string) context.Context {
	t.Helper()
	ctx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, ctx,
		chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 400, Height: 800, DeviceScaleFactor: 1}),
		chromedp.Navigate(b.srv.URL+path), chromedp.WaitVisible(chromedp.ID(`ready`)),
	)
	mustPoll(t, ctx, pageScrollLocked, "open pane never took scroll lock at phone width")
	return ctx
}

func islandDrawerPage(t *testing.T) context.Context {
	t.Helper()
	host := string(PaneHost(PaneHostProps{ID: "ph", Primary: render.Text("list"), Secondary: render.Text("detail"), SecondaryOpen: true}, nil))
	return openPhonePage(t, startBehaviorServer(t, `<div id="isl">`+host+`</div><template id="next">`+host+`</template>`), "/")
}

func TestE2E_PaneDrawerIslandSwapReleasesScrollLock(t *testing.T) {
	ctx := islandDrawerPage(t)
	mustEval(t, ctx, `window.__stay = 1; document.getElementById('isl').innerHTML = '<p id="swapped">fresh island</p>'`)
	mustPoll(t, ctx, `window.__stay === 1 && !!document.getElementById('swapped') && document.documentElement.style.overflow !== 'hidden'`, "island swap kept scroll lock")
}

func TestE2E_PaneDrawerIslandSwapWithTheHostKeepsTheLock(t *testing.T) {
	ctx := islandDrawerPage(t)
	mustEval(t, ctx, `window.__old = document.getElementById('ph'); document.getElementById('isl').innerHTML = document.getElementById('next').innerHTML`)
	mustPoll(t, ctx, `document.getElementById('ph') !== window.__old && document.getElementById('ph').getAttribute('data-hui-pane-mode') === 'overlay'`, "re-rendered host never became drawer")
	time.Sleep(300 * time.Millisecond)
	if got := evalString(t, ctx, `document.documentElement.style.overflow`); got != "hidden" {
		t.Fatalf("overflow = %q, want hidden", got)
	}
}

func TestE2E_PaneDrawerNavigationReleasesScrollLock(t *testing.T) {
	host := PaneHost(PaneHostProps{ID: "ph", Primary: render.Text("list"), Secondary: render.HTML(`<a id="away" href="/away">open full page</a>`), SecondaryOpen: true}, nil)
	b := startBehaviorServer(t, awayRoutes+string(host), func(mux *http.ServeMux) {
		mux.HandleFunc("/away", func(w http.ResponseWriter, r *http.Request) {
			shellPage(w, awayRoutes+`<p id="arrived">another page</p>`)
		})
	})
	ctx := openPhonePage(t, b, "/")
	mustPoll(t, ctx, `document.getElementById('ph').getAttribute('data-hui-pane-mode') === 'overlay'`, "not overlay mode")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__stay = 1`), chromedp.Click(chromedp.ID(`away`)))
	mustPoll(t, ctx, `location.pathname === "/away" && !!document.getElementById("arrived") && window.__stay === 1`, "client nav never landed")
	time.Sleep(300 * time.Millisecond)
	if got := evalString(t, ctx, `document.documentElement.style.overflow`); got == "hidden" {
		t.Fatal("new page still scroll-locked")
	}
}

func TestE2E_PaneDrawerInKeptChromeKeepsItsLock(t *testing.T) {
	host := string(PaneHost(PaneHostProps{ID: "ph", Primary: render.Text("list"), Secondary: render.Text("detail"), SecondaryOpen: true}, nil))
	b := startBehaviorServer(t, "", func(mux *http.ServeMux) {
		mux.HandleFunc("/p1", func(w http.ResponseWriter, r *http.Request) {
			chromeShellPage(w, host, keptRoutes+`<a id="go" href="/p2">next</a>`)
		})
		mux.HandleFunc("/p2", func(w http.ResponseWriter, r *http.Request) {
			chromeShellPage(w, host, keptRoutes+`<p id="arrived">p2</p>`)
		})
	})
	ctx := openPhonePage(t, b, "/p1")
	mustEval(t, ctx, `window.__stay = 1; window.__ph = document.getElementById('ph'); window.__gofastr.navigate('/p2')`)
	mustPoll(t, ctx, `!!document.getElementById('arrived') && window.__stay === 1 && document.getElementById('ph') === window.__ph`, "kept chrome nav failed")
	time.Sleep(300 * time.Millisecond)
	if got := evalString(t, ctx, `document.documentElement.style.overflow + '|' + document.getElementById('ph').getAttribute('data-hui-pane-mode')`); got != "hidden|overlay" {
		t.Fatalf("kept drawer = %q, want hidden|overlay", got)
	}
}

func sharedKeyPaneHost() render.HTML {
	return PaneHost(PaneHostProps{
		Primary: render.Join(
			render.Tag("button", kv("id", "keyed", "type", "button", "data-hui-pane-open-control", "secondary", "data-hui-pane-key", "k1"), render.Text("open k1")),
			render.Tag("button", kv("id", "other", "type", "button", "data-hui-pane-open-control", "secondary", "data-hui-pane-key", "k2"), render.Text("open k2")),
			render.Tag("button", kv("id", "dup-ter", "type", "button", "data-hui-pane-open-control", "tertiary", "data-hui-pane-key", "dup"), render.Text("edit dup")),
			render.Tag("button", kv("id", "dup-sec", "type", "button", "data-hui-pane-open-control", "secondary", "data-hui-pane-key", "dup"), render.Text("view dup")),
			render.Tag("button", kv("id", "close-sec", "type", "button", "data-hui-pane-close", "secondary"), render.Text("close")),
			render.Tag("button", kv("id", "swap", "type", "button", "data-hui-pane-swap", "tertiary", "data-hui-pane-key", "sw"), render.Text("swap")),
		),
		Secondary: render.Text("S"), Tertiary: render.Text("T"), DeepLinkParam: "pane",
	}, nil)
}

func TestE2E_PaneHostDeepLinkReload(t *testing.T) {
	b := startBehaviorServer(t, string(sharedKeyPaneHost()))
	ctx := behaviorPage(t, b)
	for _, c := range []struct{ name, value, trigger string }{
		{"keyed", "secondary:k1", "keyed"},
		{"unknown key", "secondary:nope", ""},
		{"crafted key", `secondary:k1"], [data-hui-pane-key="k2`, ""},
		{"key on both panes", "secondary:dup", "dup-sec"},
		{"keyed swap", "tertiary:sw", "swap"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var before int
			chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`history.length`, &before), chromedp.Navigate(b.srv.URL+"/?pane="+url.QueryEscape(c.value)), chromedp.WaitVisible(chromedp.ID(`ready`)))
			mustPoll(t, ctx, modLoadedExpr(PaneHostBehaviorName), "panehost never loaded")
			slot := strings.SplitN(c.value, ":", 2)[0]
			mustPoll(t, ctx, `!document.querySelector('[data-hui-pane="`+slot+`"]').hasAttribute('hidden')`, "deep-linked pane did not open")
			raw := evalString(t, ctx, `JSON.stringify({clicked: (() => { var m = document.querySelector('[data-hui-panehost]').__huiPaneTrigger; var el = m && m.get('`+slot+`'); return el ? el.id : ''; })(), param: new URL(location.href).searchParams.get('pane'), entries: history.length})`)
			var got struct {
				Clicked, Param string
				Entries        int
			}
			if err := json.Unmarshal([]byte(raw), &got); err != nil {
				t.Fatal(err)
			}
			if got.Clicked != c.trigger || got.Param != c.value || got.Entries != before+1 {
				t.Errorf("got=%+v want trigger=%q param=%q entries=%d", got, c.trigger, c.value, before+1)
			}
		})
	}
}

func TestE2E_PaneHostPopstateMatchesPane(t *testing.T) {
	ctx := openBehavior(t, string(sharedKeyPaneHost()), PaneHostBehaviorName)
	var param, clicked string
	var terOpen bool
	chromedptest.MustDo(t, ctx,
		chromedp.Click(`#dup-sec`), chromedp.Sleep(300*time.Millisecond),
		chromedp.Click(`#close-sec`), chromedp.Sleep(300*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`delete document.querySelector('[data-hui-panehost]').__huiPaneTrigger; history.back()`), chromedp.Sleep(time.Second),
		chromedptest.EvalInto(`new URL(location.href).searchParams.get('pane')`, &param),
		chromedptest.EvalInto(`(() => { var m = document.querySelector('[data-hui-panehost]').__huiPaneTrigger; var el = m && m.get('secondary'); return el ? el.id : ''; })()`, &clicked),
		chromedptest.EvalInto(`!document.querySelector('[data-hui-pane="tertiary"]').hasAttribute('hidden')`, &terOpen),
	)
	if param != "secondary:dup" || clicked != "dup-sec" || terOpen {
		t.Fatalf("param=%q clicked=%q terOpen=%v", param, clicked, terOpen)
	}
}
