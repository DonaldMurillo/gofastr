package headless

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func setViewport(w, h int64) chromedp.Action[chromedp.Void] {
	return chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: w, Height: h, DeviceScaleFactor: 1})
}

// --- Disclosure dismiss, escape, link close, persistence, trap ---

func TestE2E_DisclosureRestoreKeepsCurrentSidebarRouteVisible(t *testing.T) {
	ctx := openBehavior(t, `<nav><details id="section" data-hui-disclosure data-hui-disclosure-persist="current-section"><summary>Section</summary><a data-cui-activelink aria-current="page" href="/">Current</a></details><details id="other" data-hui-disclosure data-hui-disclosure-persist="other-section"><summary>Other</summary>Other</details></nav>`, DisclosureBehaviorName)
	mustEval(t, ctx, `sessionStorage.setItem('gofastr.disclosure.current-section','0');sessionStorage.setItem('gofastr.disclosure.other-section','0');document.getElementById('section').open=false;document.getElementById('other').open=false;window.dispatchEvent(new CustomEvent('gofastr:navigate',{detail:{path:'/'}}));`)
	mustPoll(t, ctx, `document.getElementById('section').open && !document.getElementById('other').open`, "saved closed state hid current route")
}

func TestE2E_DisclosureDismissOutside(t *testing.T) {
	pop := Disclosure(DisclosureProps{Summary: render.Text("Filters"), Dismiss: true, Open: true, ID: "pop", Content: render.HTML(`<input id="inside" aria-label="q">`)}, nil)
	plain := Disclosure(DisclosureProps{Summary: render.Text("Section"), Open: true, ID: "plain", Content: render.Text("body")}, nil)
	menu := Menu(MenuProps{ID: "m", Label: "Options", Items: []MenuItem{{Label: "One", Href: "/one"}}}, nil)
	ctx := openBehavior(t, string(pop)+string(plain)+string(menu)+`<p id="outside">outside</p>`, DisclosureBehaviorName)
	mustClick(t, ctx, `#inside`)
	mustPoll(t, ctx, `document.getElementById('pop').open`, "press inside closed popup")
	mustClick(t, ctx, `details[data-hui-menu="m"] > summary`)
	mustPoll(t, ctx, `document.querySelector('details[data-hui-menu="m"]').open && !document.getElementById('pop').open`, "opening menu did not dismiss popup")
	mustClick(t, ctx, `#outside`)
	mustPoll(t, ctx, `!document.querySelector('details[data-hui-menu="m"]').open && document.getElementById('plain').open`, "outside click failed to close menu or closed plain section")
}

func TestE2E_DisclosureDismissOnTouchRelease(t *testing.T) {
	pop := Disclosure(DisclosureProps{Summary: render.Text("Filters"), Dismiss: true, Open: true, ID: "pop", Content: render.Text("panel")}, nil)
	ctx := openBehavior(t, string(pop)+`<main tabindex="-1"><p id="outside">outside</p><button id="off" disabled>off</button></main>`, DisclosureBehaviorName)
	release := func(id, kind string) {
		mustEval(t, ctx, fmt.Sprintf(`document.getElementById(%q).dispatchEvent(new PointerEvent('pointerup', { bubbles: true, pointerType: %q })); true`, id, kind))
	}
	release("outside", "mouse")
	mustPoll(t, ctx, `document.getElementById('pop').open`, "mouse pointerup closed popup")
	release("pop", "touch")
	mustPoll(t, ctx, `document.getElementById('pop').open`, "touch release inside closed popup")
	release("outside", "touch")
	mustPoll(t, ctx, `!document.getElementById('pop').open`, "touch release outside left popup open")
	mustEval(t, ctx, `document.getElementById('pop').open = true; true`)
	release("off", "touch")
	mustPoll(t, ctx, `!document.getElementById('pop').open`, "touch release on disabled control left popup open")
}

func TestE2E_TapBelowPopupHitsTarget(t *testing.T) {
	pop := Disclosure(DisclosureProps{Summary: render.Text("Filters"), Dismiss: true, Open: true, ID: "pop", Content: render.HTML(`<div style="height:300px">panel</div>`)}, nil)
	ctx := openBehavior(t, string(pop)+`<button id="below" style="height:40px">below</button><div style="height:2000px"></div>`, DisclosureBehaviorName)
	mustEval(t, ctx, `window.hits = 0; document.getElementById('below').addEventListener('click', () => window.hits++); true`)
	at := evalInto[[]float64](t, ctx, `(() => { const r = document.getElementById('below').getBoundingClientRect(); return [r.left + r.width / 2, r.top + r.height / 2]; })()`)
	chromedptest.MustDo(t, ctx,
		chromedptest.Send(emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: true}),
		chromedptest.Send(input.DispatchTouchEvent, input.DispatchTouchEventParams{Type: input.DispatchTouchEventTypeTouchStart, TouchPoints: []*input.TouchPoint{{X: at[0], Y: at[1]}}}),
		chromedptest.Send(input.DispatchTouchEvent, input.DispatchTouchEventParams{Type: input.DispatchTouchEventTypeTouchEnd, TouchPoints: []*input.TouchPoint{}}),
	)
	mustPoll(t, ctx, `!document.getElementById('pop').open && window.hits === 1`, "tap below popup did not close popup and hit button")
}

func TestE2E_ComboboxEscapeInsideDisclosureClosesOneLevel(t *testing.T) {
	box := Combobox(ComboboxProps{ID: "cq", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Alpha"}, {Label: "Beta"}}}, nil)
	d := Disclosure(DisclosureProps{ID: "pop", Summary: render.Text("Filter"), Open: true, Dismiss: true, Content: box}, nil)
	ctx := openBehavior(t, string(d), DisclosureBehaviorName, ComboboxBehaviorName)
	mustClick(t, ctx, `#cq`)
	mustPoll(t, ctx, `document.getElementById('cq').getAttribute('aria-expanded') === 'true'`, "listbox never opened")
	chromedptest.MustDo(t, ctx, chromedp.KeyEvent("\u001b"))
	time.Sleep(200 * time.Millisecond)
	if got := evalString(t, ctx, `JSON.stringify([document.getElementById('cq').getAttribute('aria-expanded'), document.getElementById('pop').open])`); got != `["false",true]` {
		t.Fatalf("one Escape left %s, want [\"false\",true]", got)
	}
	chromedptest.MustDo(t, ctx, chromedp.KeyEvent("\u001b"))
	mustPoll(t, ctx, `!document.getElementById('pop').open`, "second Escape left popover open")
}

func TestE2E_EscapeElsewhereClosesPopupsNotSections(t *testing.T) {
	faq := Disclosure(DisclosureProps{ID: "faq", Summary: render.Text("Shipping"), Open: true, Content: render.Text("We ship.")}, nil)
	pop := Disclosure(DisclosureProps{ID: "pop", Summary: render.Text("Filter"), Open: true, Dismiss: true, Content: render.Text("Filters")}, nil)
	ctx := openBehavior(t, `<input id="other" type="text">`+string(faq)+string(pop), DisclosureBehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`#other`)), chromedp.KeyEvent("\u001b"))
	mustPoll(t, ctx, `!document.getElementById('pop').open`, "Escape outside left popup open")
	if !evalBool(t, ctx, `document.getElementById('faq').open`) {
		t.Fatal("Escape closed accordion section")
	}
}

func TestE2E_TabClickInsideDisclosureKeepsItOpen(t *testing.T) {
	d := Disclosure(DisclosureProps{ID: "acc", Summary: render.Text("Details"), Open: true, Content: tabsStrip("inner", "One", "Two")}, nil)
	ctx := openBehavior(t, string(d), DisclosureBehaviorName, TabsBehaviorName)
	mustClick(t, ctx, `#acc [role="tab"][data-cui-tab-index="1"]`)
	time.Sleep(300 * time.Millisecond)
	if !evalBool(t, ctx, `document.getElementById('acc').open`) {
		t.Fatal("tab click collapsed disclosure")
	}
}

func TestE2E_DisclosureClosesOnlyForAFollowedLink(t *testing.T) {
	links := `<a id="taken" href="#taken-x">Taken</a><a id="blank" href="#blank-x" target="_blank">Blank</a><a id="plain" href="#plain-x">Plain</a>`
	pop := Disclosure(DisclosureProps{ID: "pop", Summary: render.Text("Menu"), Open: true, Dismiss: true, Content: render.Raw(links)}, nil)
	sec := Disclosure(DisclosureProps{ID: "sec", Summary: render.Text("Section"), Open: true, Content: render.Raw(`<a id="read" href="#read-x">Read on</a>`)}, nil)
	ctx := openBehavior(t, string(pop)+string(sec), DisclosureBehaviorName)
	mustEval(t, ctx, `document.getElementById('taken').addEventListener('click', e => e.preventDefault())`)
	for _, c := range []struct{ name, js string }{
		{"prevented click", `document.getElementById('taken').click()`},
		{"ctrl-click", `document.getElementById('plain').dispatchEvent(new MouseEvent('click', {bubbles: true, cancelable: true, ctrlKey: true}))`},
		{"target=_blank", `document.getElementById('blank').click()`},
		{"middle click", `document.getElementById('plain').dispatchEvent(new MouseEvent('click', {bubbles: true, cancelable: true, button: 1}))`},
	} {
		mustEval(t, ctx, c.js)
		if !evalBool(t, ctx, `document.getElementById('pop').open`) {
			t.Fatalf("%s closed popup", c.name)
		}
	}
	mustEval(t, ctx, `document.getElementById('plain').click()`)
	mustPoll(t, ctx, `!document.getElementById('pop').open`, "plain followed link left popup open")
	mustEval(t, ctx, `document.getElementById('read').click()`)
	if !evalBool(t, ctx, `document.getElementById('sec').open`) {
		t.Fatal("followed link closed reading section")
	}
}

func TestE2E_DrawerClosesOnAFollowedLink(t *testing.T) {
	d := Disclosure(DisclosureProps{ID: "drawer", Summary: render.Text("Menu"), Trap: true, Content: render.Raw(`<a id="pricing" href="#pricing-x">Pricing</a>`)}, nil)
	ctx := openBehavior(t, string(d), DisclosureBehaviorName)
	mustClick(t, ctx, `#drawer > summary`)
	mustPoll(t, ctx, `document.getElementById('drawer').open`, "drawer never opened")
	mustClick(t, ctx, `#pricing`)
	mustPoll(t, ctx, `!document.getElementById('drawer').open && document.querySelectorAll('body > [inert]').length === 0`, "followed link left drawer open or page inert")
}

func TestE2E_DrawerOpenAtLoadIsTrapped(t *testing.T) {
	d := Disclosure(DisclosureProps{ID: "drawer", Summary: render.Text("Menu"), Trap: true, Open: true, Content: render.Raw(`<a id="pricing" href="#pricing-x">Pricing</a>`)}, nil)
	ctx := openBehavior(t, string(d), DisclosureBehaviorName)
	mustPoll(t, ctx, `document.querySelectorAll('body > [inert]').length > 0`, "page under open drawer not inert")
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`window.__gofastr._moduleScanners['headless-disclosure'](document)`),
		chromedp.Click(chromedp.CSS(`#drawer > summary`)),
	)
	mustPoll(t, ctx, `!document.getElementById('drawer').open && document.querySelectorAll('body > [inert]').length === 0`, "closing drawer left page inert")
}

func TestE2E_CheckboxInASummaryChanges(t *testing.T) {
	d := Disclosure(DisclosureProps{ID: "acc", Content: render.Text("Body"),
		Summary: render.Raw(`<input type="checkbox" id="pick"><input type="radio" id="only"><button type="button" id="more">More</button>`)}, nil)
	ctx := openBehavior(t, string(d), DisclosureBehaviorName)
	state := `['pick', 'only'].map((id) => document.getElementById(id).checked) + ' open=' + document.getElementById('acc').open`
	for _, step := range []struct{ id, want string }{{"pick", "true,false open=false"}, {"only", "true,true open=false"}, {"more", "true,true open=true"}} {
		mustClick(t, ctx, `#`+step.id)
		if got := evalString(t, ctx, state); got != step.want {
			t.Errorf("after #%s: %s, want %s", step.id, got, step.want)
		}
	}
}

func TestE2E_PersistedDisclosureBootMatchesHydration(t *testing.T) {
	owned := Disclosure(DisclosureProps{ID: "owned", Summary: render.Text("Owned"), Open: true, PersistKey: "parity:owned",
		Content: render.Raw(`<a href="/" data-cui-activelink aria-current="page">Here</a>`)}, nil)
	hand := Disclosure(DisclosureProps{ID: "hand", Summary: render.Text("Hand"), Open: true, PersistKey: "parity:hand",
		Content: render.Raw(`<a href="/elsewhere" aria-current="page">Hand-marked</a>`)}, nil)
	watch := `<script>window.__opens = []; new MutationObserver((ms) => { for (const m of ms) {` +
		`const was = m.oldValue !== null, now = m.target.hasAttribute('open');` +
		`if (was !== now) window.__opens.push({id: m.target.id, now, mod: !!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-disclosure'])});` +
		`} }).observe(document.querySelector('main'), {subtree: true, attributes: true, attributeFilter: ['open'], attributeOldValue: true});</script>`
	ctx := openBehavior(t, string(owned)+string(hand)+watch, DisclosureBehaviorName)
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`sessionStorage.setItem('gofastr.disclosure.' + encodeURIComponent('parity:owned'), '0'); sessionStorage.setItem('gofastr.disclosure.' + encodeURIComponent('parity:hand'), '0')`),
		chromedp.Reload(),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
	)
	mustPoll(t, ctx, modLoadedExpr(DisclosureBehaviorName), "disclosure never reloaded")
	time.Sleep(300 * time.Millisecond)
	got := evalInto[struct {
		Owned, Hand bool
		Opens       []map[string]any
	}](t, ctx, `({owned: document.getElementById('owned').open, hand: document.getElementById('hand').open, opens: window.__opens})`)
	if !got.Owned || got.Hand {
		t.Errorf("owned=%v hand=%v, want true false", got.Owned, got.Hand)
	}
	for _, o := range got.Opens {
		if o["mod"] == true {
			t.Errorf("hydration disagreed with boot: %v", got.Opens)
		}
	}
}

func embedDisclosureServer(t *testing.T) *httptest.Server {
	t.Helper()
	js, err := runtime.EmbedJS()
	if err != nil {
		t.Fatal(err)
	}
	block := runtime.BehaviorsJSON()
	plain := Disclosure(DisclosureProps{ID: "plain", Summary: render.Text("Plain"), Content: render.Text("plain body")}, nil)
	kept := Disclosure(DisclosureProps{ID: "kept", Summary: render.Text("Kept"), PersistKey: "embed:kept", Content: render.Text("kept body")}, nil)
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/embed-runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(js))
	})
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		if src, ok := runtime.Module(name); ok {
			w.Header().Set("Content-Type", "application/javascript")
			w.Write([]byte(src))
			return
		}
		http.NotFound(w, r)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html><head><title>embed</title>`+
			`<script>window.__errs = []; addEventListener('error', (e) => window.__errs.push(String(e.message))); addEventListener('unhandledrejection', (e) => window.__errs.push(String(e.reason)));</script>`+
			`<script type="application/json" id="gofastr-behaviors">%s</script></head><body><main role="main"><span id="ready">ready</span>%s%s</main><script src="/__gofastr/embed-runtime.js"></script></body></html>`,
			block, plain, kept)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestE2E_DisclosureRunsInTheEmbedFrame(t *testing.T) {
	srv := embedDisclosureServer(t)
	ctx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)))
	mustPoll(t, ctx, modLoadedExpr(DisclosureBehaviorName), "disclosure did not load in embed")
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`#plain > summary`)), chromedp.Click(chromedp.CSS(`#kept > summary`)), chromedp.Sleep(200*time.Millisecond))
	if errs := evalInto[[]string](t, ctx, `window.__errs`); len(errs) > 0 {
		t.Fatalf("embed errors: %v", errs)
	}
	if got := evalString(t, ctx, `document.querySelector('#plain > summary').getAttribute('aria-expanded') || ''`); got != "true" {
		t.Errorf("plain aria-expanded=%q", got)
	}
	chromedptest.MustDo(t, ctx, chromedp.Reload(), chromedp.WaitVisible(chromedp.ID(`ready`)))
	mustPoll(t, ctx, modLoadedExpr(DisclosureBehaviorName), "disclosure did not reload")
	mustPoll(t, ctx, `document.getElementById('kept').open`, "persisted disclosure came back closed")
	got := evalInto[struct {
		Kept, Plain bool
		Expanded    string
		Errs        []string
	}](t, ctx, `({kept: document.getElementById('kept').open, plain: document.getElementById('plain').open, expanded: document.querySelector('#kept > summary').getAttribute('aria-expanded') || '', errs: window.__errs})`)
	if len(got.Errs) > 0 || got.Plain || got.Expanded != "true" {
		t.Fatalf("after reload: %+v", got)
	}
}

func TestE2E_TrapHiddenByBreakpointLetsGo(t *testing.T) {
	for _, tc := range []struct {
		name     string
		observer bool
	}{{"resize-observer", true}, {"no-resize-observer", false}} {
		t.Run(tc.name, func(t *testing.T) { trapHiddenByBreakpointLetsGo(t, tc.observer) })
	}
}

func trapHiddenByBreakpointLetsGo(t *testing.T, observer bool) {
	menu := Disclosure(DisclosureProps{ID: "menu", Summary: render.Text("Menu"), Trap: true, Content: render.Raw(`<a id="in-menu" href="#x">Pricing</a>`)}, nil)
	b := startBehaviorServer(t, `<style>@media (min-width: 700px) { #menu { display: none; } }</style>`+string(menu)+`<a id="desktop-link" href="#y">Pricing</a><button id="outside" type="button">Save</button>`)
	ctx := freshBehaviorBrowserCtx(t)
	if !observer {
		chromedptest.MustDo(t, ctx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			_, err := chromedp.Call(ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: `Object.defineProperty(window, 'ResizeObserver', { value: undefined, configurable: true });`})
			return err
		}))
	}
	chromedptest.MustDo(t, ctx, setViewport(400, 800), chromedp.Navigate(b.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)))
	mustPoll(t, ctx, modLoadedExpr(DisclosureBehaviorName), "disclosure never loaded")
	if evalBool(t, ctx, `!!window.ResizeObserver`) != observer {
		t.Fatalf("ResizeObserver mismatch, want %v", observer)
	}
	const armed = `document.getElementById('menu').open && document.getElementById('region').hasAttribute('inert')`
	const free = `!document.getElementById('region').hasAttribute('inert') && !document.getElementById('menu').open`
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`(() => { const r = document.createElement('div'); r.id = 'region'; r.innerHTML = '<button id="dismiss" type="button">Dismiss</button>'; document.body.appendChild(r); })()`),
		chromedp.Click(chromedp.CSS(`#menu > summary`)),
	)
	mustPoll(t, ctx, armed, "trap never armed")
	chromedptest.MustDo(t, ctx, setViewport(1000, 800))
	mustPoll(t, ctx, `getComputedStyle(document.getElementById('menu')).display === 'none'`, "wide viewport did not hide menu")
	if observer {
		mustPoll(t, ctx, free, "ResizeObserver did not release hidden trap")
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.activeElement && document.activeElement.blur()`), chromedp.KeyEvent(kb.Tab))
	if focused := evalString(t, ctx, `document.activeElement.id || document.activeElement.tagName`); focused != "desktop-link" {
		t.Fatalf("Tab landed on %q, want desktop-link", focused)
	}
	mustPoll(t, ctx, free+` && document.querySelector('#menu > summary').getAttribute('aria-expanded') === 'false'`, "hidden trap stayed armed or expanded")
	chromedptest.MustDo(t, ctx, setViewport(400, 800), chromedp.WaitVisible(chromedp.CSS(`#menu > summary`)), chromedp.Click(chromedp.CSS(`#menu > summary`)))
	mustPoll(t, ctx, armed, "re-opened narrow trap did not arm")
	mustClick(t, ctx, `#menu > summary`)
	mustPoll(t, ctx, free, "closing re-opened trap left page inert")
}

func TestE2E_TrapDrawnSurvivesResize(t *testing.T) {
	menu := Disclosure(DisclosureProps{ID: "menu", Summary: render.Text("Menu"), Trap: true, Content: render.Raw(`<a id="in-menu" href="#x">Pricing</a>`)}, nil)
	b := startBehaviorServer(t, string(menu)+`<button id="outside" type="button">Save</button>`)
	ctx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, ctx, setViewport(400, 800), chromedp.Navigate(b.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)))
	mustPoll(t, ctx, modLoadedExpr(DisclosureBehaviorName), "disclosure never loaded")
	const armed = `document.getElementById('menu').open && document.getElementById('region').hasAttribute('inert')`
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`(() => { const r = document.createElement('div'); r.id = 'region'; document.body.appendChild(r); })()`),
		chromedp.Click(chromedp.CSS(`#menu > summary`)),
	)
	mustPoll(t, ctx, armed, "trap never armed")
	chromedptest.MustDo(t, ctx, setViewport(1000, 600),
		chromedp.Evaluate[chromedp.Void](`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => r(true))))`, chromedp.EvalAwaitPromise),
		chromedp.KeyEvent(kb.Tab),
	)
	if !evalBool(t, ctx, armed) || evalString(t, ctx, `document.activeElement.id || document.activeElement.tagName`) == "outside" {
		t.Fatal("drawn trap lost trap or let Tab escape on resize")
	}
}

// --- Overlay ---

func TestOverlayPanicsOnUnknownPlacement(t *testing.T) {
	mustRefuse(t, "unknown Placement", func() { _ = Overlay(OverlayProps{Placement: "diagonal"}, nil) })
}

func overlayPage(t *testing.T) context.Context {
	t.Helper()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	page := string(render.Join(
		Overlay(OverlayProps{ID: "demo-drawer", Placement: OverlayEnd, Title: "Release details", TriggerLabel: "Open drawer"}, nil,
			render.Tag("a", map[string]string{"id": "ov-link", "href": "#x"}, render.Text("Docs")),
			render.Tag("button", map[string]string{"id": "ov-action", "type": "button"}, render.Text("Promote")),
		),
		render.Tag("button", map[string]string{"id": "ext-open", "type": "button", "data-hui-overlay-open": "demo-drawer"}, render.Text("External open")),
	))
	return openBehavior(t, page, OverlayBehaviorName, "overlay")
}

func TestE2E_OverlayOpenTrapEscapeAndFocusRestore(t *testing.T) {
	ctx := overlayPage(t)
	const closed = `document.querySelector('#demo-drawer dialog')?.open === false && document.querySelector('#demo-drawer [data-hui-overlay-trigger]').getAttribute('aria-expanded') === 'false'`
	mustClick(t, ctx, `#demo-drawer [data-hui-overlay-trigger]`)
	mustPoll(t, ctx, `document.querySelector('#demo-drawer dialog')?.open === true`, "inline trigger did not open overlay")
	if !evalBool(t, ctx, `getComputedStyle(document.documentElement).overflow === 'hidden'`) {
		t.Error("open overlay did not lock scroll")
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('ov-action').focus()`), chromedp.KeyEvent(kb.Tab))
	if !evalBool(t, ctx, `document.activeElement === document.querySelector('#demo-drawer [data-hui-overlay-close]')`) {
		t.Error("Tab did not wrap to first control")
	}
	chromedptest.MustDo(t, ctx, chromedp.KeyEvent(kb.Escape))
	mustPoll(t, ctx, closed, "Escape did not close overlay")
	if !evalBool(t, ctx, `document.activeElement === document.querySelector('#demo-drawer [data-hui-overlay-trigger]')`) {
		t.Error("Escape did not restore focus to trigger")
	}
	mustClick(t, ctx, `#ext-open`)
	mustPoll(t, ctx, `document.querySelector('#demo-drawer dialog')?.open === true`, "external trigger did not open overlay")
	mustClick(t, ctx, `#demo-drawer [data-hui-overlay-close]`)
	mustPoll(t, ctx, closed, "close button did not close overlay")
	if !evalBool(t, ctx, `document.activeElement === document.getElementById('ext-open')`) {
		t.Error("close button did not restore focus to ext-open")
	}
}

func TestE2E_OverlayReopenBeforeCloseEvent(t *testing.T) {
	ctx := overlayPage(t)
	var failure string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(async () => {
		const dialog = document.querySelector('#demo-drawer dialog'), inline = document.querySelector('#demo-drawer [data-hui-overlay-trigger]'), external = document.getElementById('ext-open');
		let notifications = 0;
		document.addEventListener('overlay:close', () => notifications++);
		const closed = () => new Promise(resolve => dialog.addEventListener('close', resolve, { once: true }));
		inline.click(); const first = closed(); dialog.close(); external.click(); await first;
		if (!dialog.open || inline.getAttribute('aria-expanded') !== 'true' || getComputedStyle(document.documentElement).overflow !== 'hidden') return 'old close tore down reopened drawer';
		const second = closed(); dialog.close(); await second;
		if (document.activeElement !== external) return 'old close consumed new opener';
		if (inline.getAttribute('aria-expanded') !== 'false' || getComputedStyle(document.documentElement).overflow === 'hidden') return 'final close left drawer active';
		inline.click(); const both = closed().then(closed); dialog.close(); external.click(); dialog.close(); await both;
		if (document.activeElement !== external) return 'two queued closes restored wrong opener';
		if (notifications !== 4) return 'missing overlay:close notification';
		return '';
	})()`, &failure, chromedp.EvalAwaitPromise))
	if failure != "" {
		t.Fatal(failure)
	}
}

// --- Resizable ---

func TestE2E_ResizablePresetsKeyboardAndPointerDrag(t *testing.T) {
	if testing.Short() {
		t.Skip("browser test")
	}
	ctx := openBehavior(t, resizableE2EMarkup(), "headless-resizable")
	t.Run("horizontal", func(t *testing.T) { testResizableHorizontal(t, ctx) })
	t.Run("vertical", func(t *testing.T) { testResizableVertical(t, ctx) })
	t.Run("split", func(t *testing.T) { testResizableSplit(t, ctx) })
}

func resizableE2EMarkup() string {
	classes := Classes{
		PartRoot: "r-root", PartResizableStage: "r-stage", PartResizablePane: "r-pane",
		PartResizableSecondary: "r-sec", PartResizableHandle: "r-handle", PartResizablePreset: "r-preset", PartResizableSize: "r-size",
	}
	return `<style>.r-root{width:800px;margin-bottom:24px}.r-stage{display:flex;width:100%}.r-pane{flex:0 1 auto;width:min(var(--hui-resizable-size,100%),100%);box-sizing:border-box}.r-handle{flex:0 0 20px;width:20px;cursor:col-resize;touch-action:none}#rz-v .r-stage{flex-direction:column}#rz-v .r-pane{width:100%;height:var(--hui-resizable-size,180px)}#rz-v .r-handle{width:100%;height:20px;cursor:row-resize}#rz-split .r-pane{flex:0 0 auto;width:var(--hui-resizable-size,50%)}#rz-split .r-sec{flex:1 1 0;min-width:0}</style>` +
		string(Resizable(ResizableProps{ID: "rz", Min: 240, Step: 40, ShowSize: true, Presets: []ResizablePreset{{Label: "320px", Width: 320}, {Label: "500px", Width: 500}, {Width: 0}}}, classes, render.HTML("<p>Body</p>"))) +
		string(Resizable(ResizableProps{ID: "rz-v", Axis: "vertical", Min: 120, Max: 500, Initial: 200, Step: 30, ShowSize: true}, classes, render.HTML("<p>Vertical</p>"))) +
		string(Resizable(ResizableProps{ID: "rz-split", Min: 150, MinSecondary: 150, ShowSize: true, Secondary: render.HTML("<p>Right</p>"), HandleContent: render.Text("⋮")}, classes, render.HTML("<p>Left</p>")))
}

func dragResizable(t *testing.T, ctx context.Context, id, coord, edge string, pid, delta int) {
	t.Helper()
	mustEval(t, ctx, fmt.Sprintf(`(() => {
		const h = document.querySelector('#%s [data-hui-resizable-handle]'), r = h.getBoundingClientRect();
		h.dispatchEvent(new PointerEvent('pointerdown', { pointerId: %d, pointerType: 'mouse', button: 0, %s: r.%s + 5, bubbles: true }));
		h.dispatchEvent(new PointerEvent('pointermove', { pointerId: %d, pointerType: 'mouse', %s: r.%s + %d, bubbles: true }));
		h.dispatchEvent(new PointerEvent('pointerup', { pointerId: %d, pointerType: 'mouse', %s: r.%s + %d, bubbles: true }));
	})()`, id, pid, coord, edge, pid, coord, edge, 5+delta, pid, coord, edge, 5+delta))
}

func testResizableHorizontal(t *testing.T, ctx context.Context) {
	mustPoll(t, ctx, `document.querySelector('#rz [data-hui-resizable-size]')?.textContent === '780px'`, "initial size != 780px")
	mustClick(t, ctx, `#rz [data-hui-resizable-preset="320"]`)
	mustPoll(t, ctx, `document.querySelector('#rz [data-hui-resizable-size]')?.textContent === '320px' && document.querySelector('#rz [data-hui-resizable-preset="320"]')?.getAttribute('aria-pressed') === 'true'`, "preset 320px failed")
	mustEval(t, ctx, `document.querySelector('#rz [data-hui-resizable-handle]').focus()`)
	dispatchKey(t, ctx, `#rz [data-hui-resizable-handle]`, "ArrowRight")
	mustPoll(t, ctx, `document.querySelector('#rz [data-hui-resizable-size]')?.textContent === '360px'`, "ArrowRight failed")
	dragResizable(t, ctx, "rz", "clientX", "left", 1, 100)
	mustPoll(t, ctx, `document.querySelector('#rz [data-hui-resizable-size]')?.textContent === '460px'`, "pointer drag failed")
	dispatchKey(t, ctx, `#rz [data-hui-resizable-handle]`, "End")
	mustPoll(t, ctx, `document.querySelector('#rz [data-hui-resizable-size]')?.textContent === '780px' && document.querySelector('#rz [data-hui-resizable-preset="0"]')?.getAttribute('aria-pressed') === 'true'`, "End reset failed")
}

func testResizableVertical(t *testing.T, ctx context.Context) {
	mustPoll(t, ctx, `document.querySelector('#rz-v [data-hui-resizable-size]')?.textContent === '200px'`, "vertical initial != 200px")
	dispatchKey(t, ctx, `#rz-v [data-hui-resizable-handle]`, "ArrowDown")
	mustPoll(t, ctx, `document.querySelector('#rz-v [data-hui-resizable-size]')?.textContent === '230px'`, "vertical ArrowDown failed")
	dragResizable(t, ctx, "rz-v", "clientY", "top", 2, 70)
	mustPoll(t, ctx, `document.querySelector('#rz-v [data-hui-resizable-size]')?.textContent === '300px'`, "vertical pointer drag failed")
}

func testResizableSplit(t *testing.T, ctx context.Context) {
	dragResizable(t, ctx, "rz-split", "clientX", "left", 3, 495)
	mustPoll(t, ctx, `document.querySelector('#rz-split [data-hui-resizable-size]')?.textContent === '630px' && Math.round(document.querySelector('#rz-split [data-hui-resizable-secondary]').getBoundingClientRect().width) === 150`, "split clamp failed")
}
