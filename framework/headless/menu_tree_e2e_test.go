package headless

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

const (
	menuLoaded       = `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-menu'])`
	disclosureLoaded = `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-disclosure'])`
)

func menuE2EItems() []MenuItem {
	return []MenuItem{
		{Label: "Profile", Href: "/me"},
		{Label: "Palette", Children: []MenuItem{
			{Label: "Light", Radio: "theme"},
			{Label: "Dark", Radio: "theme", Checked: true, Icon: render.HTML(`<svg width="12" height="12" viewBox="0 0 12 12" aria-hidden="true"><circle cx="6" cy="6" r="5"/></svg>`)},
		}},
		{Separator: true},
		{Label: "Density", Children: []MenuItem{{Label: "Comfortable", Radio: "density"}, {Label: "Compact", Radio: "density"}}},
		{Label: "Locked", Disabled: true, Children: []MenuItem{{Label: "Unreachable"}}},
		{Label: "Sign out", Href: "/out"},
	}
}

func menuFocused(t *testing.T, ctx context.Context) string {
	t.Helper()
	return evalString(t, ctx, `(() => { const el = document.activeElement; if (!el) return ''; const l = el.querySelector(':scope > span:last-of-type'); return (l ? l.textContent : el.textContent).trim(); })()`)
}

func menuSteps(t *testing.T, ctx context.Context, keys ...string) {
	t.Helper()
	for _, k := range keys {
		dispatchKey(t, ctx, "", k)
	}
}

// --- Menu & Disclosure ---

func TestE2E_MenuSubmenuKeyboardContract(t *testing.T) {
	ctx := openBehavior(t, string(Menu(MenuProps{ID: "um", Label: "Account", Items: menuE2EItems()}, nil)), MenuBehaviorName, DisclosureBehaviorName)
	mustEval(t, ctx, `document.querySelector('details[data-hui-menu="um"] > summary').click()`)
	mustPoll(t, ctx, `document.activeElement && document.activeElement.getAttribute('role') === 'menuitem'`, "open did not focus first row")
	if got := menuFocused(t, ctx); got != "Profile" {
		t.Fatalf("focus after open = %q", got)
	}
	for _, s := range []struct{ key, want string }{
		{"ArrowDown", "Palette"}, {"ArrowDown", "Density"}, {"End", "Sign out"}, {"Home", "Profile"},
	} {
		menuSteps(t, ctx, s.key)
		if got := menuFocused(t, ctx); got != s.want {
			t.Fatalf("%s = %q, want %q", s.key, got, s.want)
		}
	}
	menuSteps(t, ctx, "ArrowDown", "ArrowRight")
	if !evalBool(t, ctx, `document.querySelector('details[data-hui-menu="um-panel-sub-1"]').open`) || menuFocused(t, ctx) != "Light" {
		t.Fatal("ArrowRight did not open submenu and focus Light")
	}
	menuSteps(t, ctx, "ArrowUp")
	if menuFocused(t, ctx) != "Dark" {
		t.Fatal("ArrowUp did not wrap to Dark")
	}
	menuSteps(t, ctx, "ArrowLeft")
	if evalBool(t, ctx, `document.querySelector('details[data-hui-menu="um-panel-sub-1"]').open`) || menuFocused(t, ctx) != "Palette" {
		t.Fatal("ArrowLeft did not close submenu and return focus")
	}
	chain := func() []bool {
		return evalInto[[]bool](t, ctx, `[document.querySelector('details[data-hui-menu="um"]').open, document.querySelector('details[data-hui-menu="um-panel-sub-1"]').open]`)
	}
	menuSteps(t, ctx, "ArrowRight", "Escape")
	if p := chain(); !p[0] || p[1] {
		t.Fatalf("Escape closed %v, want [true false]", p)
	}
	menuSteps(t, ctx, "ArrowRight", "Tab")
	if p := chain(); p[0] || p[1] {
		t.Fatalf("Tab closed %v, want [false false]", p)
	}
}

func TestE2E_MenuTypeAheadMatchesLabelsOnly(t *testing.T) {
	menu := Menu(MenuProps{ID: "ta", Label: "Account", Items: []MenuItem{{Label: "Profile"}, {Label: "Palette", Icon: render.HTML("◐")}, {Label: "Sign out"}}}, nil)
	ctx := openBehavior(t, string(menu), MenuBehaviorName)
	mustEval(t, ctx, `document.querySelector('details[data-hui-menu="ta"] > summary').click()`)
	mustPoll(t, ctx, `document.activeElement && document.activeElement.textContent.includes('Profile')`, "first row not focused")
	menuSteps(t, ctx, "p", "a")
	if got := menuFocused(t, ctx); got != "Palette" {
		t.Fatalf("type-ahead 'pa' = %q, want Palette", got)
	}
}

func TestE2E_MenuRadioArbitrationSpansSubmenus(t *testing.T) {
	menu := Menu(MenuProps{ID: "rd", Label: "View", Items: []MenuItem{
		{Label: "Palette", Children: []MenuItem{{Label: "Light", Radio: "theme"}, {Label: "Dark", Radio: "theme", Checked: true}}},
		{Label: "Density", Children: []MenuItem{{Label: "Comfortable", Radio: "density"}, {Label: "Compact", Radio: "density"}}},
		{Label: "Ungrouped", Radio: ""},
	}}, nil)
	ctx := openBehavior(t, string(menu), MenuBehaviorName)
	mustEval(t, ctx, `Array.from(document.querySelectorAll('[role="menuitemradio"]')).find(r => r.textContent.trim() === 'Light').click()`)
	got := readMenuRadioStates(t, ctx, `[data-hui-menu="rd"] [role="menuitemradio"]`)
	if got["Light"] != "true" || got["Dark"] != "false" || got["Comfortable"] != "false" || got["Compact"] != "false" {
		t.Fatalf("radio states = %v", got)
	}
}

func TestE2E_MenuDisabledParentUnreachable(t *testing.T) {
	menu := Menu(MenuProps{ID: "dp", Label: "View", Items: []MenuItem{
		{Label: "First"}, {Label: "Locked", Disabled: true, Children: []MenuItem{{Label: "Unreachable"}}}, {Label: "Last"},
	}}, nil)
	ctx := openBehavior(t, string(menu), MenuBehaviorName)
	mustEval(t, ctx, `document.querySelector('details[data-hui-menu="dp"] > summary').click()`)
	mustPoll(t, ctx, `document.activeElement && document.activeElement.textContent.trim() === 'First'`, "First not focused")
	menuSteps(t, ctx, "End")
	if got := menuFocused(t, ctx); got != "Last" {
		t.Fatalf("End = %q, want Last", got)
	}
}

func TestE2E_MenuLazyPanelInflatesOnOpen(t *testing.T) {
	ctx := openBehavior(t, string(Menu(MenuProps{ID: "lz", Label: "View", LazyPanel: true, Items: []MenuItem{{Label: "Row one"}, {Label: "Row two"}}}, nil)), MenuBehaviorName)
	if n := evalInt(t, ctx, `document.querySelectorAll('[data-hui-menu="lz"] [role="menuitem"]').length`); n != 0 {
		t.Fatalf("closed lazy rows = %d", n)
	}
	mustEval(t, ctx, `document.querySelector('details[data-hui-menu="lz"] > summary').click()`)
	mustPoll(t, ctx, `document.querySelectorAll('[data-hui-menu="lz"] [role="menuitem"]').length === 2 && document.activeElement?.textContent.trim() === 'Row one'`, "lazy rows did not inflate and focus")
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('details[data-hui-menu="lz"] > summary').click()`), chromedp.Sleep(100*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('details[data-hui-menu="lz"] > summary').click()`), chromedp.Sleep(100*time.Millisecond),
	)
	mustPoll(t, ctx, `document.querySelectorAll('[data-hui-menu="lz"] [role="menuitem"]').length === 2 && document.querySelectorAll('[data-hui-menu="lz"] template').length === 0`, "reopen duplicated lazy rows")
	menuSteps(t, ctx, "ArrowDown")
	mustPoll(t, ctx, `document.activeElement?.textContent.trim() === 'Row two'`, "ArrowDown did not walk mounted rows")
}

func TestE2E_MenuLazyRowsLoadTheirSheets(t *testing.T) {
	menu := Menu(MenuProps{ID: "lzs", Label: "View", LazyPanel: true, Items: []MenuItem{{Label: "Row one", Icon: render.HTML(`<span data-cui-comp="lazy-row-probe" id="lz-icon">*</span>`)}}}, nil)
	_, ctx := openBehaviorMux(t, `<script>window.__gofastr_catalog={"lazy-row-probe":{stylePath:"/css/lazy-row-probe.css"}};</script>`+string(menu), func(mux *http.ServeMux) {
		mux.HandleFunc("/css/lazy-row-probe.css", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/css")
			w.Write([]byte(`#lz-icon{outline:5px solid rgb(1, 2, 3)}`))
		})
	}, MenuBehaviorName)
	mustEval(t, ctx, `document.querySelector('details[data-hui-menu="lzs"] > summary').click()`)
	mustPoll(t, ctx, `!!document.getElementById('lz-icon') && getComputedStyle(document.getElementById('lz-icon')).outlineWidth === '5px'`, "lazy row sheet not loaded")
}

func TestE2E_MenuLazyTriggerPathAndPreloadedOpen(t *testing.T) {
	menu := Menu(MenuProps{ID: "lzt", TriggerElement: render.HTML(`<button type="button" id="lz-trigger">Open</button>`), LazyPanel: true, Items: []MenuItem{{Label: "Row one"}}}, nil)
	ctx := openBehavior(t, string(menu), MenuBehaviorName)
	mustEval(t, ctx, `document.getElementById('lz-trigger').click()`)
	mustPoll(t, ctx, `document.querySelectorAll('[data-hui-menu="lzt"] [role="menuitem"]').length === 1 && document.querySelectorAll('[data-hui-menu="lzt"] template').length === 0`, "trigger lazy inflate failed")
	open := string(Menu(MenuProps{ID: "lzo", Label: "View", LazyPanel: true, Items: []MenuItem{{Label: "Mounted row"}}}, nil))
	page := `<span data-open-patch></span>` + strings.Replace(open, `<details data-hui-disclosure="" data-hui-disclosure-dismiss="" data-hui-menu="lzo">`, `<details data-hui-disclosure="" data-hui-disclosure-dismiss="" data-hui-menu="lzo" open>`, 1)
	ctx2 := openBehavior(t, page, MenuBehaviorName)
	mustPoll(t, ctx2, `document.querySelectorAll('[data-hui-menu="lzo"] [role="menuitem"]').length === 1 && document.querySelectorAll('[data-hui-menu="lzo"] template').length === 0`, "preloaded open lazy menu did not inflate")
}

func TestE2E_MenuCallerOwnedTriggerWiring(t *testing.T) {
	menu := Menu(MenuProps{ID: "tg", TriggerElement: render.HTML(`<button type="button" id="my-trigger">Open</button>`), Items: []MenuItem{{Label: "Row", Href: "/r"}}}, nil)
	ctx := openBehavior(t, string(menu), MenuBehaviorName)
	trio := evalInto[[]string](t, ctx, `[''+document.getElementById('my-trigger').getAttribute('aria-haspopup'), ''+document.getElementById('my-trigger').getAttribute('aria-controls'), ''+document.getElementById('my-trigger').getAttribute('aria-expanded')]`)
	if trio[0] != "menu" || trio[1] != "tg-panel" || trio[2] != "false" {
		t.Fatalf("trigger wiring = %v", trio)
	}
	mustEval(t, ctx, `document.getElementById('my-trigger').click()`)
	mustPoll(t, ctx, `document.activeElement?.textContent.trim() === 'Row'`, "trigger click did not focus Row")
	menuSteps(t, ctx, "Escape")
	mustPoll(t, ctx, `document.activeElement === document.getElementById('my-trigger')`, "Escape did not return focus to trigger")
}

func TestE2E_DisclosureMirrorEscapeAndTrap(t *testing.T) {
	d := Disclosure(DisclosureProps{Summary: render.Text("Menu"), Trap: true, Content: render.HTML(`<a id="in-drawer" href="/x">item</a>`)}, nil)
	ctx := openBehavior(t, string(d)+`<a id="outside" href="/y">outside</a>`, DisclosureBehaviorName)
	if got := evalString(t, ctx, `document.querySelector('details[data-hui-disclosure] > summary').getAttribute('aria-expanded')`); got != "false" {
		t.Fatalf("aria-expanded=%q, want false", got)
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.querySelector('details[data-hui-disclosure] > summary').click()`), chromedp.Sleep(100*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('in-drawer').focus()`), pressKey("Tab"))
	mustPoll(t, ctx, `document.activeElement === document.querySelector('details[data-hui-disclosure] > summary') || document.activeElement === document.getElementById('in-drawer')`, "Tab escaped trap")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('in-drawer').focus()`), pressKey("Escape"))
	mustPoll(t, ctx, `!document.querySelector('details[data-hui-disclosure]').open && document.activeElement === document.querySelector('details[data-hui-disclosure] > summary')`, "Escape did not close and restore")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('outside').focus()`), pressKey("Tab"))
	mustPoll(t, ctx, `document.activeElement === document.getElementById('outside') || !document.querySelector('details[data-hui-disclosure]').contains(document.activeElement)`, "closed trap pulled focus back")
}

func TestE2E_DisclosureNavigateClosesAndRestores(t *testing.T) {
	ordinary := Disclosure(DisclosureProps{Summary: render.Text("Ordinary"), Open: true, Content: render.Text("c")}, nil)
	persistent := Disclosure(DisclosureProps{Summary: render.Text("Persistent"), PersistKey: "nav.faq", Content: render.Text("c")}, nil)
	ctx := openBehavior(t, string(ordinary)+string(persistent), DisclosureBehaviorName)
	mustEval(t, ctx, `document.querySelector('details[data-hui-disclosure-persist] > summary').click(); document.querySelector('details:not([data-hui-disclosure-persist]) > summary').click();`)
	mustPoll(t, ctx, `!document.querySelector('details:not([data-hui-disclosure-persist])').open && document.querySelector('details[data-hui-disclosure-persist]').open`, "clicks did not toggle")
	mustEval(t, ctx, `window.dispatchEvent(new Event('gofastr:navigate'))`)
	mustPoll(t, ctx, `document.querySelector('details[data-hui-disclosure-persist]').open`, "navigate did not restore persistent")
	mustEval(t, ctx, `document.querySelector('details:not([data-hui-disclosure-persist]) > summary').click(); window.dispatchEvent(new Event('gofastr:navigate'));`)
	mustPoll(t, ctx, `!document.querySelector('details:not([data-hui-disclosure-persist])').open`, "navigate left ordinary disclosure open")
}

func TestE2E_DisclosureKeepsWidgetLinkOpen(t *testing.T) {
	d := Disclosure(DisclosureProps{Summary: render.Text("Menu"), Open: true, Dismiss: true,
		Content: render.Raw(`<a id="w" href="#search" data-cui-open="palette">Search</a><a id="o" href="#docs">Docs</a>`)}, nil)
	ctx := openBehavior(t, string(d), DisclosureBehaviorName)
	mustEval(t, ctx, `document.getElementById('w').click()`)
	time.Sleep(200 * time.Millisecond)
	mustPoll(t, ctx, `document.querySelector('details[data-hui-disclosure]').open`, "widget link closed disclosure")
	mustEval(t, ctx, `document.getElementById('o').click()`)
	mustPoll(t, ctx, `!document.querySelector('details[data-hui-disclosure]').open`, "ordinary link left disclosure open")
}

func TestE2E_TrapInertContainmentAndReleaseOnDetach(t *testing.T) {
	d := Disclosure(DisclosureProps{Summary: render.Text("Menu"), Trap: true, Content: render.HTML(`<a id="in-drawer" href="/x">item</a>`), ID: "the-drawer"}, nil)
	ctx := openBehavior(t, string(d), DisclosureBehaviorName)
	const sib = `document.querySelector('body > script').hasAttribute('inert')`
	mustEval(t, ctx, `document.getElementById('the-drawer').setAttribute('open','')`)
	if !evalBool(t, ctx, sib) {
		t.Fatal("open did not inert siblings")
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('the-drawer').removeAttribute('open')`), chromedp.Sleep(50*time.Millisecond))
	if evalBool(t, ctx, sib) {
		t.Fatal("close did not release inert")
	}
	mustEval(t, ctx, `document.getElementById('the-drawer').setAttribute('open','')`)
	if !evalBool(t, ctx, sib) {
		t.Fatal("reopen did not inert siblings")
	}
	mustEval(t, ctx, `document.getElementById('the-drawer').remove()`)
	mustPoll(t, ctx, `!`+sib, "detach left siblings inert")
}

func TestE2E_MenuCallerOwnedTriggerKeyboard(t *testing.T) {
	menu := Menu(MenuProps{ID: "tk", TriggerElement: render.HTML(`<button type="button" id="tk-trigger">Open</button>`), Items: []MenuItem{{Label: "Row one"}, {Label: "Sub", Children: []MenuItem{{Label: "Inner"}}}}}, nil)
	ctx := openBehavior(t, string(menu), MenuBehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`#tk-trigger`)), chromedp.SendKeys(chromedp.CSS(`#tk-trigger`), "\r"))
	mustPoll(t, ctx, `document.querySelector('details[data-hui-menu="tk"]').open && document.activeElement?.textContent.trim() === 'Row one'`, "Enter did not open and focus")
	menuSteps(t, ctx, "Tab")
	mustPoll(t, ctx, `!document.querySelector('details[data-hui-menu="tk"]').open`, "Tab inside did not close")
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`#tk-trigger`)), chromedp.SendKeys(chromedp.CSS(`#tk-trigger`), " "))
	mustPoll(t, ctx, `document.querySelector('details[data-hui-menu="tk"]').open`, "Space did not open")
	mustEval(t, ctx, `document.getElementById('tk-trigger').focus()`)
	menuSteps(t, ctx, "Tab")
	mustPoll(t, ctx, `!document.querySelector('details[data-hui-menu="tk"]').open`, "Tab on trigger did not close")
	mustEval(t, ctx, `document.getElementById('tk-trigger').click()`)
	mustPoll(t, ctx, `document.activeElement?.textContent.trim() === 'Row one'`, "click did not focus Row one")
	menuSteps(t, ctx, "ArrowDown", "ArrowRight")
	mustPoll(t, ctx, `document.querySelector('details[data-hui-menu="tk-panel-sub-1"]').open`, "submenu did not open")
	menuSteps(t, ctx, "Tab")
	mustPoll(t, ctx, `!document.querySelector('details[data-hui-menu="tk"]').open && !document.querySelector('details[data-hui-menu="tk-panel-sub-1"]').open`, "Tab in submenu did not close chain")
	mustEval(t, ctx, `document.getElementById('tk-trigger').click()`)
	menuSteps(t, ctx, "ArrowDown", "ArrowRight")
	mustPoll(t, ctx, `document.activeElement?.textContent.trim() === 'Inner'`, "Inner not focused")
	menuSteps(t, ctx, "Escape")
	mustPoll(t, ctx, `document.querySelector('details[data-hui-menu="tk"]').open && !document.querySelector('details[data-hui-menu="tk-panel-sub-1"]').open && document.activeElement?.getAttribute('role') === 'menuitem'`, "Escape in submenu wrong")
}

func TestE2E_MenuAnchorTriggerOpensOnSpace(t *testing.T) {
	menu := Menu(MenuProps{ID: "at", TriggerElement: render.HTML(`<a href="#nowhere" id="at-trigger">Open</a>`), Items: []MenuItem{{Label: "Row"}}}, nil)
	ctx := openBehavior(t, string(menu), MenuBehaviorName)
	mustEval(t, ctx, `document.getElementById('at-trigger').focus()`)
	menuSteps(t, ctx, " ")
	mustPoll(t, ctx, `document.querySelector('details[data-hui-menu="at"]').open && document.activeElement?.textContent.trim() === 'Row'`, "Space did not open anchor trigger")
	if hash := evalString(t, ctx, `location.hash`); hash != "" {
		t.Fatalf("anchor navigated on Space: %q", hash)
	}
}

func TestE2E_MenuSubmenuArrowKeysSwapInRTL(t *testing.T) {
	menu := Menu(MenuProps{ID: "rtl", Label: "Account", Items: []MenuItem{{Label: "Profile"}, {Label: "Palette", Children: []MenuItem{{Label: "Light"}, {Label: "Dark"}}}}}, nil)
	ctx := openBehavior(t, `<div dir="rtl">`+string(menu)+`</div>`, MenuBehaviorName)
	mustEval(t, ctx, `document.querySelector('details[data-hui-menu="rtl"] > summary').click()`)
	mustPoll(t, ctx, `document.activeElement?.textContent.trim() === 'Profile'`, "Profile not focused")
	menuSteps(t, ctx, "ArrowDown", "ArrowLeft")
	mustPoll(t, ctx, `document.querySelector('details[data-hui-menu="rtl-panel-sub-1"]').open && document.activeElement?.textContent.trim() === 'Light'`, "RTL ArrowLeft failed")
	menuSteps(t, ctx, "ArrowRight")
	mustPoll(t, ctx, `!document.querySelector('details[data-hui-menu="rtl-panel-sub-1"]').open && document.activeElement?.textContent.trim() === 'Palette'`, "RTL ArrowRight failed")
}

func TestE2E_MenuFocusOnOpenFirstRowIsSubmenu(t *testing.T) {
	menu := Menu(MenuProps{ID: "fs", Label: "Account", Items: []MenuItem{{Label: "Palette", Children: []MenuItem{{Label: "Light"}, {Label: "Dark"}}}, {Label: "Later"}}}, nil)
	ctx := openBehavior(t, string(menu), MenuBehaviorName)
	mustEval(t, ctx, `document.querySelector('details[data-hui-menu="fs"] > summary').click()`)
	mustPoll(t, ctx, `document.activeElement === document.querySelector('details[data-hui-menu="fs-panel-sub-0"] > summary') && !document.querySelector('details[data-hui-menu="fs-panel-sub-0"]').open`, "first-row submenu focus/state wrong")
}

func TestE2E_MenuUngroupedRadioSelfChecks(t *testing.T) {
	body := `<details data-hui-disclosure="" data-hui-menu="ug"><summary aria-haspopup="menu" aria-controls="ug-panel">Pick</summary><div data-hui-menu-panel="" id="ug-panel" role="menu"><button aria-checked="true" data-hui-menu-radio="g1" role="menuitemradio" tabindex="-1" type="button"><span>A</span></button><button aria-checked="false" data-hui-menu-radio="g1" role="menuitemradio" tabindex="-1" type="button"><span>B</span></button><button aria-checked="false" role="menuitemradio" tabindex="-1" type="button"><span>U</span></button></div></details>`
	ctx := openBehavior(t, body, MenuBehaviorName)
	clickRow := func(l string) {
		mustEval(t, ctx, `Array.from(document.querySelectorAll('#ug-panel [role="menuitemradio"]')).find(r => r.textContent.trim() === '`+l+`').click()`)
	}
	clickRow("U")
	if got := readMenuRadioStates(t, ctx, `#ug-panel [role="menuitemradio"]`); got["U"] != "true" || got["A"] != "true" || got["B"] != "false" {
		t.Fatalf("after U: %v", got)
	}
	clickRow("B")
	if got := readMenuRadioStates(t, ctx, `#ug-panel [role="menuitemradio"]`); got["B"] != "true" || got["A"] != "false" || got["U"] != "true" {
		t.Fatalf("after B: %v", got)
	}
}

func TestE2E_MenuNestedTriggerButtonRealClick(t *testing.T) {
	menu := Menu(MenuProps{ID: "nb", TriggerHTML: render.HTML(`<button type="button" id="nested-btn">Open user menu</button>`), Items: []MenuItem{{Label: "Profile", Href: "/me"}}}, nil)
	ctx := openBehavior(t, string(menu), DisclosureBehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`#nested-btn`)), chromedp.Sleep(150*time.Millisecond))
	mustPoll(t, ctx, `document.querySelector('details[data-hui-menu="nb"]').open && document.activeElement?.textContent.trim() === 'Profile'`, "first click did not open")
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`#nested-btn`)), chromedp.Sleep(150*time.Millisecond))
	mustPoll(t, ctx, `!document.querySelector('details[data-hui-menu="nb"]').open`, "second click did not close")
}

func TestE2E_MenuCommandRowCloses(t *testing.T) {
	menu := Menu(MenuProps{ID: "cr", Label: "Record", Items: []MenuItem{
		{Label: "Archive", RPC: "/archive"}, {Label: "More", Children: []MenuItem{{Label: "Purge", RPC: "/purge"}}}, {Label: "Compact", Radio: "density"},
	}}, nil)
	ctx := openBehavior(t, string(menu), MenuBehaviorName)
	const root = `document.querySelector('details[data-hui-menu="cr"]')`
	row := func(l string) string {
		return `Array.from(document.querySelectorAll('[data-hui-menu="cr"] [role^="menuitem"]')).find(r => r.textContent.trim() === '` + l + `')`
	}
	open := func() {
		mustEval(t, ctx, root+`.querySelector(':scope > summary').click()`)
		mustPoll(t, ctx, root+`.open`, "menu did not open")
	}
	open()
	mustEval(t, ctx, row("Archive")+`.click()`)
	mustPoll(t, ctx, `!`+root+`.open && document.activeElement === `+root+`.querySelector(':scope > summary')`, "command row did not close and return focus")
	open()
	mustEval(t, ctx, row("More")+`.click()`)
	mustPoll(t, ctx, row("Purge")+`.closest('details').open`, "submenu did not open")
	mustEval(t, ctx, row("Purge")+`.click()`)
	mustPoll(t, ctx, `!`+root+`.open && !`+root+`.querySelector('details[open]')`, "submenu command left chain open")
	open()
	mustEval(t, ctx, row("Compact")+`.click()`)
	time.Sleep(200 * time.Millisecond)
	if !evalBool(t, ctx, root+`.open`) {
		t.Fatal("radio row closed menu")
	}
}

func TestMenuSpaceActivatesLink(t *testing.T) {
	menu := Menu(MenuProps{ID: "links", Label: "Account", Items: []MenuItem{{Label: "Profile", Href: "/profile"}, {Label: "Sign out", Href: "/out"}}}, nil)
	ctx := openBehavior(t, string(menu), MenuBehaviorName, DisclosureBehaviorName)
	mustEval(t, ctx, `window.__linkClicks = 0; document.querySelectorAll('[data-hui-menu="links"] a[role="menuitem"]').forEach(l => l.addEventListener('click', e => { e.preventDefault(); window.__linkClicks++; })); document.querySelector('[data-hui-menu="links"] > summary').click();`)
	mustPoll(t, ctx, `document.activeElement.matches('[data-hui-menu="links"] a[role="menuitem"]')`, "first link not focused")
	prevented := evalBool(t, ctx, `(() => { const e = new KeyboardEvent('keydown', {key: ' ', bubbles: true, cancelable: true}); document.activeElement.dispatchEvent(e); return e.defaultPrevented; })()`)
	if evalInt(t, ctx, `window.__linkClicks`) != 1 || !prevented {
		t.Fatal("Space did not activate link or prevent scroll")
	}
	mustEval(t, ctx, `document.querySelector('[data-hui-menu="links"]').open = true; document.querySelector('[data-hui-menu="links"] a').focus();`)
	menuSteps(t, ctx, "s", "i", "g", "n", " ", "o")
	if evalInt(t, ctx, `window.__linkClicks`) != 1 || menuFocused(t, ctx) != "Sign out" {
		t.Fatal("Space in type-ahead activated link or failed to match Sign out")
	}
}

type menuTabCase struct {
	name      string
	disabled  bool
	trigger   render.HTML
	openFocus string
}

func TestMenuTabClosesFromEveryTrigger(t *testing.T) {
	btn := render.HTML(`<button type="button" id="cmds-trigger">Commands</button>`)
	for _, tc := range []menuTabCase{
		{name: "summary, rows disabled", disabled: true, openFocus: "summary"},
		{name: "summary, rows enabled", openFocus: "Publish"},
		{name: "button, rows disabled", disabled: true, trigger: btn, openFocus: "Commands"},
		{name: "button, rows enabled", trigger: btn, openFocus: "Publish"},
	} {
		for _, back := range []bool{false, true} {
			suffix := ", Tab"
			if back {
				suffix = ", Shift+Tab"
			}
			t.Run(tc.name+suffix, func(t *testing.T) { menuTabCloses(t, tc, back) })
		}
	}
}

func menuTabCloses(t *testing.T, tc menuTabCase, back bool) {
	items := []MenuItem{{Label: "Publish", Href: "/publish", Disabled: tc.disabled}, {Label: "Archive", Href: "/archive", Disabled: tc.disabled}}
	page := `<button type="button" id="before">Before</button>` + string(Menu(MenuProps{ID: "cmds", Label: "Commands", TriggerElement: tc.trigger, Items: items}, nil)) + `<button type="button" id="after">After</button>`
	ctx := openBehavior(t, page, MenuBehaviorName, DisclosureBehaviorName)
	trigger := `details[data-hui-menu="cmds"] > summary`
	if tc.trigger != "" {
		trigger = `#cmds-trigger`
	}
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(trigger)), chromedptest.PressEnter())
	focused := `(() => { const el = document.activeElement; return !el ? '' : el.tagName === 'SUMMARY' ? 'summary' : el.textContent.trim(); })()`
	mustPoll(t, ctx, `document.querySelector('details[data-hui-menu="cmds"]').open && `+focused+` === `+strconv.Quote(tc.openFocus), "Enter open/focus failed")
	tab := chromedp.KeyEvent(kb.Tab)
	if back {
		tab = chromedp.KeyEvent(kb.Tab, chromedp.KeyModifiers(chromedp.ModifierShift))
	}
	chromedptest.MustDo(t, ctx, tab)
	mustPoll(t, ctx, `!document.querySelector('details[data-hui-menu="cmds"]').open`, "Tab left menu open")
	if tc.trigger != "" {
		return
	}
	want := "After"
	if back && tc.disabled {
		want = "Before"
	} else if back {
		want = "summary"
	}
	if got := evalString(t, ctx, focused); got != want {
		t.Fatalf("focus = %q, want %q", got, want)
	}
}

// --- Tree & RTL / Type-Ahead ---

func TestE2E_TreeKeyboardContract(t *testing.T) {
	tree := Tree(TreeProps{ID: "kt", Label: "Keyboard tree", Nodes: []TreeNode{
		{ID: "alpha", Label: "alpha", Expanded: true, Children: []TreeNode{{ID: "alpha-one", Label: "beta leaf"}, {ID: "alpha-two", Label: "gamma leaf"}}},
		{ID: "delta", Label: "delta", Children: []TreeNode{{ID: "delta-one", Label: "epsilon leaf"}}},
	}}, nil)
	ctx := openBehavior(t, string(tree), TreeBehaviorName)
	step := func(k, want string) {
		t.Helper()
		dispatchKey(t, ctx, "", k)
		if got := evalString(t, ctx, `document.activeElement?.id || ''`); got != want {
			t.Fatalf("after %s focus = %q, want %q", k, got, want)
		}
	}
	mustEval(t, ctx, `document.getElementById('alpha').focus()`)
	for _, s := range []struct{ k, w string }{
		{"ArrowDown", "alpha-one"}, {"ArrowDown", "alpha-two"}, {"ArrowDown", "delta"}, {"ArrowDown", "delta"},
		{"ArrowUp", "alpha-two"}, {"ArrowDown", "delta"}, {"ArrowRight", "delta"},
	} {
		step(s.k, s.w)
	}
	if evalString(t, ctx, `document.getElementById('delta').getAttribute('aria-expanded')`) != "true" {
		t.Fatal("ArrowRight did not expand delta")
	}
	for _, s := range []struct{ k, w string }{{"ArrowDown", "delta-one"}, {"Home", "alpha"}, {"End", "delta-one"}, {"ArrowLeft", "delta"}, {"ArrowLeft", "delta"}} {
		step(s.k, s.w)
	}
	if evalString(t, ctx, `document.getElementById('delta').getAttribute('aria-expanded')`) != "false" {
		t.Fatal("ArrowLeft did not collapse delta")
	}
	mustEval(t, ctx, `document.getElementById('alpha').focus()`)
	step("d", "delta")
	step("ArrowRight", "delta")
	time.Sleep(900 * time.Millisecond)
	step("b", "alpha-one")
}

func TestE2E_TreeToggleClickAndRovingTabindex(t *testing.T) {
	tree := Tree(TreeProps{ID: "ct", Label: "Click tree", Nodes: []TreeNode{
		{ID: "one", Label: "one", Children: []TreeNode{{ID: "one-a", Label: "one-a"}}}, {ID: "two", Label: "two"},
	}}, nil)
	ctx := openBehavior(t, string(tree), TreeBehaviorName)
	mustEval(t, ctx, `document.querySelector('#one [data-hui-tree-toggle]').click()`)
	if !evalBool(t, ctx, `document.getElementById('one').getAttribute('aria-expanded') === 'true' && document.querySelector('#one > [role="group"]').getAttribute('hidden') === null && document.activeElement.id === 'one'`) {
		t.Fatal("toggle click failed")
	}
	mustEval(t, ctx, `document.getElementById('two').querySelector('span').dispatchEvent(new MouseEvent('click',{bubbles:true}))`)
	if evalString(t, ctx, `document.getElementById('two').getAttribute('tabindex')`) != "0" {
		t.Fatal("row click did not move roving tabindex")
	}
	mustEval(t, ctx, `document.querySelector('#one > div > span').dispatchEvent(new MouseEvent('click',{bubbles:true}))`)
	if evalString(t, ctx, `document.getElementById('one').getAttribute('aria-expanded')`) != "false" {
		t.Fatal("branch label click did not collapse")
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Click(chromedp.CSS(`#one > div > button[data-hui-tree-toggle]`)),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('#one > [role="group"]').click()`),
	)
	if evalString(t, ctx, `document.getElementById('one').getAttribute('aria-expanded')`) != "true" {
		t.Fatal("group gutter click collapsed parent")
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Click(chromedp.CSS(`#one-a > div > span`)),
		chromedp.Click(chromedp.CSS(`#one > div > button[data-hui-tree-toggle]`)),
		chromedp.Evaluate[chromedp.Void](`(() => { const br = document.getElementById('one'), ch = document.getElementById('one-a'); br.setAttribute('aria-expanded', 'true'); br.querySelector(':scope > [role="group"]').removeAttribute('hidden'); br.setAttribute('tabindex', '-1'); ch.setAttribute('tabindex', '0'); window.__gofastr._moduleScanners['headless-tree'](document.getElementById('ct')); })()`),
	)
	if got := evalString(t, ctx, `document.querySelector('#ct [role="treeitem"][tabindex="0"]')?.id || ''`); got != "one" {
		t.Fatalf("restored tabindex=0 on %q, want one", got)
	}
}

func TestE2E_TreeLazyLoadFiresTheRpc(t *testing.T) {
	tree := Tree(TreeProps{ID: "lz", Label: "Lazy tree", LazySignalPrefix: "lz-tree", Nodes: []TreeNode{{ID: "vendor", Label: "vendor", LazyPath: "/tree/vendor"}}}, nil)
	var hits int
	_, ctx := openBehaviorMux(t, string(tree), func(mux *http.ServeMux) {
		mux.HandleFunc("/tree/vendor", func(w http.ResponseWriter, r *http.Request) {
			hits++
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<li id="vendor-a" role="treeitem" aria-level="2" aria-posinset="1" aria-setsize="1" tabindex="-1"><div><span>vendor-a.go</span></div></li>`)
		})
	}, TreeBehaviorName)
	mustEval(t, ctx, `document.getElementById('vendor').focus()`)
	dispatchKey(t, ctx, "", "ArrowRight")
	mustPoll(t, ctx, `document.querySelectorAll('#vendor > [role="group"] > [role="treeitem"]').length === 1`, "lazy RPC did not populate")
	if hits == 0 {
		t.Fatal("lazy endpoint never hit")
	}
	dispatchKey(t, ctx, "", "ArrowDown")
	if got := evalString(t, ctx, `document.activeElement.id`); got != "vendor-a" {
		t.Fatalf("ArrowDown focused %q, want vendor-a", got)
	}
}

func TestE2E_TreeSaysNothingInEnglishInTheDOM(t *testing.T) {
	ctx := openBehavior(t, string(Tree(TreeProps{ID: "quiet", Label: "Quiet", Nodes: []TreeNode{{ID: "a", Label: "a"}}}, nil)), TreeBehaviorName)
	hasNone(t, evalString(t, ctx, `document.body.innerText`), "Loading", "Expanded", "Collapsed")
}

func TestTreeBranchEnterFollowsLink(t *testing.T) {
	for _, lazy := range []bool{false, true} {
		node := TreeNode{ID: "docs", Label: "Docs", Href: "/docs", Children: []TreeNode{{ID: "guide", Label: "Guide", Href: "/guide"}}}
		if lazy {
			node.Children, node.LazyPath = nil, "/__hui/ok"
		}
		ctx := openBehavior(t, string(Tree(TreeProps{ID: "nav", Label: "Documentation", LazySignalPrefix: "children", Nodes: []TreeNode{node}}, nil)), TreeBehaviorName)
		chromedptest.MustDo(t, ctx,
			chromedp.Evaluate[chromedp.Void](`window.__followed = 0; document.querySelector('#docs a').addEventListener('click', e => { e.preventDefault(); window.__followed++; });`),
			chromedp.Focus(chromedp.ID(`docs`)), chromedptest.PressEnter(),
		)
		if evalInt(t, ctx, `window.__followed`) != 1 || evalBool(t, ctx, `document.getElementById('docs').getAttribute('aria-expanded') === 'true'`) {
			t.Fatalf("lazy=%v Enter failed", lazy)
		}
		chromedptest.MustDo(t, ctx, chromedp.KeyEvent(" "))
		if evalInt(t, ctx, `window.__followed`) != 1 || !evalBool(t, ctx, `document.getElementById('docs').getAttribute('aria-expanded') === 'true'`) {
			t.Fatalf("lazy=%v Space failed", lazy)
		}
	}
}

func TestE2E_TreeArrowsFlipInRTL(t *testing.T) {
	tree := Tree(TreeProps{ID: "rt", Label: "Files", Nodes: []TreeNode{{ID: "r-branch", Label: "Branch", Children: []TreeNode{{ID: "r-leaf", Label: "Leaf"}}}, {ID: "r-other", Label: "Other"}}}, nil)
	ctx := openBehavior(t, `<div dir="rtl">`+string(tree)+`</div>`, TreeBehaviorName)
	mustFocus(t, ctx, `#r-branch`)
	for _, s := range []struct{ key, want string }{{kb.ArrowLeft, "r-branch:true"}, {kb.ArrowLeft, "r-leaf:true"}, {kb.ArrowRight, "r-branch:true"}, {kb.ArrowRight, "r-branch:false"}} {
		chromedptest.MustDo(t, ctx, chromedp.KeyEvent(s.key))
		mustPollf(t, ctx, `document.activeElement.id + ':' + document.getElementById('r-branch').getAttribute('aria-expanded') === '`+s.want+`'`, "RTL tree step want %s", s.want)
	}
}

func TestE2E_TreeIsOneTabStop(t *testing.T) {
	tree := Tree(TreeProps{ID: "nav", Label: "Files", Nodes: []TreeNode{{ID: "a", Label: "A", Href: "/a"}, {ID: "b", Label: "B", Href: "/b"}}}, nil)
	ctx := openBehavior(t, string(tree)+`<button id="after">after</button>`, TreeBehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.ID(`a`)), chromedp.KeyEvent("\t"))
	if got := evalString(t, ctx, `document.activeElement.id || document.activeElement.outerHTML.slice(0, 60)`); got != "after" {
		t.Fatalf("Tab landed on %q, want after", got)
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('#a a').addEventListener('click', (e) => { e.preventDefault(); window.__followed = true; })`),
		chromedp.Focus(chromedp.ID(`a`)), chromedptest.PressEnter(),
	)
	mustPoll(t, ctx, `window.__followed === true`, "Enter did not follow treeitem link")
}

func TestE2E_ThemeRadiosFlipInRTL(t *testing.T) {
	body := `<div dir="rtl"><div data-hui-theme-toggle role="radiogroup" aria-label="Theme"><button id="o-light" type="button" role="radio" data-hui-theme-option="light">L</button><button id="o-dark" type="button" role="radio" data-hui-theme-option="dark">D</button><button id="o-auto" type="button" role="radio" data-hui-theme-option="auto">A</button></div></div>`
	ctx := openBehavior(t, body, NavigationBehaviorName)
	mustFocus(t, ctx, `#o-light`)
	for _, s := range []struct{ key, want string }{{kb.ArrowLeft, "o-dark"}, {kb.ArrowRight, "o-light"}, {kb.ArrowDown, "o-dark"}} {
		chromedptest.MustDo(t, ctx, chromedp.KeyEvent(s.key))
		if got := evalString(t, ctx, `document.activeElement.id`); got != s.want {
			t.Fatalf("got %q, want %q", got, s.want)
		}
	}
}

func TestE2E_MenuTypeaheadRepeatedLetterCycles(t *testing.T) {
	menu := Menu(MenuProps{ID: "ta", Label: "Go", Items: []MenuItem{{Label: "Alpha", Href: "/a"}, {Label: "Beta", Href: "/b"}, {Label: "Bravo", Href: "/c"}}}, nil)
	ctx := openBehavior(t, string(menu), MenuBehaviorName)
	mustEval(t, ctx, `document.querySelector('details[data-hui-menu="ta"] > summary').click()`)
	mustPoll(t, ctx, `document.activeElement?.getAttribute('role') === 'menuitem'`, "open did not focus row")
	menuSteps(t, ctx, "b", "b")
	if got := menuFocused(t, ctx); got != "Bravo" {
		t.Fatalf("b,b = %q, want Bravo", got)
	}
	menuSteps(t, ctx, "b")
	if got := menuFocused(t, ctx); got != "Beta" {
		t.Fatalf("third b = %q, want Beta", got)
	}
}

func TestE2E_TreeTypeaheadRepeatedLetterCycles(t *testing.T) {
	tree := Tree(TreeProps{ID: "tt", Label: "Files", Nodes: []TreeNode{{ID: "n-alpha", Label: "Alpha"}, {ID: "n-beta", Label: "Beta"}, {ID: "n-bravo", Label: "Bravo"}}}, nil)
	ctx := openBehavior(t, string(tree), TreeBehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.ID(`n-alpha`)), chromedp.KeyEvent("b"), chromedp.KeyEvent("b"))
	if got := evalString(t, ctx, `document.activeElement.id`); got != "n-bravo" {
		t.Fatalf("b,b = %q, want n-bravo", got)
	}
}
