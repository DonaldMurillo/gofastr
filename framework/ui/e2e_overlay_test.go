package ui_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func TestE2E_DropdownInsideAForm(t *testing.T) {
	chromedptest.Parallel(t)
	dd := ui.Dropdown(ui.DropdownConfig{ID: "dd", Label: "Filters", Icon: "filter",
		Content: render.HTML(`<select name="status" id="status" aria-label="Status">` + `<option value="">Any</option><option value="paid" selected>Paid</option></select>`)})
	srv := menuTriggerAxeServer(t, `<form method="get" action="/">`+`<input name="q" id="q" aria-label="Search">`+string(dd)+`</form>`+`<p id="below">below</p>`)
	browser := axetest.NewBrowser(t)
	ctx, cancel := axetest.NewTab(t, browser)
	defer cancel()
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Sleep(700*time.Millisecond))
	var before, after float64
	var open bool
	chromedptest.MustDo(t, ctx,
		chromedptest.EvalInto(`document.getElementById('below').getBoundingClientRect().top`, &before), chromedp.Click(chromedp.CSS(`#dd > summary`)),
		chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(`document.getElementById('below').getBoundingClientRect().top`, &after),
		chromedptest.EvalInto(`document.getElementById('dd').open`, &open),
	)
	fatalIf(t, !open, "the trigger did not open the dropdown")
	mustTrue(t, after == before, "the open panel moved the content below it from %v to %v; it must float", before, after)
	chromedptest.MustDo(t, ctx,
		chromedp.Click(chromedp.CSS(`#below`)), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(`document.getElementById('dd').open`, &open),
	)
	fatalIf(t, open, "a click outside left the dropdown open")
	var search string
	chromedptest.MustDo(t, ctx,
		chromedp.SendKeys(chromedp.CSS(`#q`), "acme"+kb.Enter), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`location.search`, &search),
	)
	mustContainS(t, search, "q=acme", "status=paid")
}

func TestE2E_PopupPanelStaysInTheViewport(t *testing.T) {
	chromedptest.Parallel(t)
	dd := ui.Dropdown(ui.DropdownConfig{ID: "dd", Label: "Filters", Content: render.HTML(`<p>a panel at least fourteen rem wide</p>`)})
	mn := ui.Menu(ui.MenuConfig{ID: "mn", Label: "Columns", Items: []ui.MenuItem{{Label: "A column with a long name", Href: "/a"}}})
	srv := menuTriggerAxeServer(t, `<div class="cui-test-end">`+string(dd)+string(mn)+`</div>`+
		`<style>.cui-test-end{display:flex;justify-content:flex-end;gap:4px}</style>`)
	browser := axetest.NewBrowser(t)
	ctx, cancel := axetest.NewTab(t, browser)
	defer cancel()
	chromedptest.MustDo(t, ctx,
		chromedp.EmulateViewport(390, 700), chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Sleep(700*time.Millisecond),
	)
	for id, root := range map[string]string{"dd": "#dd", "mn": `[data-hui-menu="mn"]`} {
		var edges []float64
		chromedptest.MustDo(t, ctx,
			chromedp.Click(chromedp.CSS(root+` > summary`)), chromedp.Sleep(300*time.Millisecond),
			chromedptest.EvalInto(`(() => { const r = document.querySelector('`+root+` > :not(summary)').getBoundingClientRect();
				return [r.left, r.right, document.documentElement.clientWidth]; })()`, &edges),
			chromedp.Click(chromedp.CSS(`body`)), chromedp.Sleep(200*time.Millisecond),
		)
		failIf(t, edges[0] < 0 || edges[1] > edges[2], "%s: the open panel spans %v..%v in a %v-wide viewport", id, edges[0], edges[1], edges[2])
	}
}

func TestIMEKeepsEscapeConsumers(t *testing.T) {
	chromedptest.Parallel(t)
	for _, fixture := range []struct{ name, body, module, selector, setup, kept, closed string }{
		{
			name: "section menu", body: string(interactive.SectionMenu(interactive.SectionMenuConfig{
				AriaLabel: "Trees", DrawerName: "trees", Filter: true,
				Groups: []interactive.SectionGroup{{Label: "Trees", Items: []interactive.SectionItem{{Label: "しらかば", Href: "/birch"}}}},
			})), module: "sectionmenu", selector: ".cui-section-menu__rail .cui-section-menu__filter-input",
			setup: `document.activeElement.value = 'しらかば'; document.activeElement.dispatchEvent(new Event('input', {bubbles: true}))`,
			kept:  `document.activeElement.value === 'しらかば'`, closed: `document.querySelector('.cui-section-menu__rail .cui-section-menu__filter-input').value === ''`,
		},
		{
			name: "search input", body: string(ui.SearchInput(ui.SearchInputConfig{ID: "ime", Name: "q", ExtraAttrs: map[string]string{"value": "しらかば"}})), module: "searchinput", selector: "#ime", setup: "true",
			kept: `document.getElementById('ime').value === 'しらかば'`, closed: `document.getElementById('ime').value === ''`,
		},
		{
			name: "clear helper", body: `<input id="ime" data-cui-clear-on-esc value="しらかば">`,
			module: "widgethelpers", selector: "#ime", setup: "true",
			kept: `document.getElementById('ime').value === 'しらかば'`, closed: `document.getElementById('ime').value === ''`,
		},
		{
			name: "dropdown", body: `<div data-cui-dropdown-wrap data-cui-dropdown-open><button data-cui-dropdown aria-expanded="true">Options</button><div id="panel" data-cui-dropdown-panel><input id="ime"></div></div>`,
			module: "dropdown", selector: "#ime", setup: "true",
			kept: `!document.getElementById('panel').hidden`, closed: `document.getElementById('panel').hidden`,
		},
		{
			name: "pane host", body: string(headless.PaneHost(headless.PaneHostProps{Primary: render.Text("List"), Secondary: render.Raw(`<input id="ime">`), SecondaryOpen: true}, nil)), module: "headless-panehost", selector: "#ime", setup: "true",
			kept: `!document.querySelector('[data-hui-pane="secondary"]').hidden`, closed: `document.querySelector('[data-hui-pane="secondary"]').hidden`,
		},
		{
			name: "sortable", body: string(headless.SortableList(headless.SortableListProps{Label: "Trees", RPCPath: "/commit", Items: []headless.SortableItem{{Key: "birch", Label: "Birch"}}}, nil)), module: "headless-sortablelist", selector: `[data-hui-sort-key="birch"]`,
			setup: `document.activeElement.dispatchEvent(new KeyboardEvent('keydown', {key: ' ', bubbles: true, cancelable: true}))`,
			kept:  `document.activeElement.classList.contains('is-grabbed')`, closed: `!document.querySelector('[data-hui-sort-key="birch"]').classList.contains('is-grabbed')`,
		},
	} {
		for _, composition := range []string{`isComposing: true`, `isComposing: false, keyCode: 229`} {
			t.Run(fixture.name+"/"+composition, func(t *testing.T) {
				server := menuTriggerAxeServer(t, fixture.body)
				ctx := chromedptest.Context(t)
				width := int64(390)
				if fixture.name == "section menu" {
					width = 1280
				}
				var preserved bool
				chromedptest.MustDo(t, ctx,
					chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: width, Height: 844, DeviceScaleFactor: 1, Mobile: false}),
					chromedp.Navigate(server.URL), chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`window.__gofastr.loadModule(%q)`, fixture.module), chromedp.EvalAsValue),
					chromedp.Poll[chromedp.Void](fmt.Sprintf(`!!window.__gofastr.loadedModules[%q]`, fixture.module)),
					chromedp.Focus(fixture.selector), chromedp.Evaluate[chromedp.Void](fixture.setup), chromedp.Poll[chromedp.Void](fixture.kept),
					chromedptest.EvalInto(fmt.Sprintf(`(() => { const event = new KeyboardEvent('keydown', {key: 'Escape', bubbles: true, cancelable: true, %s}); document.activeElement.dispatchEvent(event); return !event.defaultPrevented && (%s); })()`, composition, fixture.kept), &preserved),
				)
				fatalIf(t, !preserved, "Escape consumer answered an IME key")
				chromedptest.MustDo(t, ctx, chromedp.KeyEvent(kb.Escape), chromedp.Poll[chromedp.Void](fixture.closed))
			})
		}
	}
}

func TestE2E_LightboxSkipsModifiedArrows(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := moduleTestCtx(t, `<div data-cui-widget="lb">
  <div data-cui-comp="ui-lightbox" data-fui-lightbox="lb" data-fui-lightbox-nav="true">
    <button data-fui-lightbox-prev>prev</button><button data-fui-lightbox-next>next</button>
  </div>
</div>
<a data-fui-lightbox-group="g" data-cui-deeplink="src=1.jpg&group=g">1</a>
<a data-fui-lightbox-group="g" data-cui-deeplink="src=2.jpg&group=g">2</a>`)
	mustPollJS(t, ctx, `!!(window.__gofastr && window.__gofastr.lightbox && window.__gofastr.lightbox.rescan)`, "the lightbox marker never loaded the lightbox module")
	mustPollJS(t, ctx, moduleLoaded("widgets"), "the widgets module never loaded")
	var prevented string
	var calls string
	chromedptest.MustDo(t, ctx,
		chromedptest.EvalInto(`		(function(){ var G = window.__gofastr; G._signals = G._signals || {}; G._signals.group = {value: 'g'}; G._signals.src = {value: '1.jpg'}; window.__lbCalls = [];
		G.openWidget = function(name, o){ window.__lbCalls.push(name + ':' + ((o && o.params) || {}).src); }; G._modalStack.length = 0; G._modalStack.push('lb'); var out = [];
		['altKey', 'ctrlKey', 'metaKey', 'shiftKey'].forEach(function (mod) { ['ArrowLeft', 'ArrowRight'].forEach(function (key) { var init = {key: key, bubbles: true, cancelable: true}; init[mod] = true;
		var e = new KeyboardEvent('keydown', init); document.body.dispatchEvent(e); if (e.defaultPrevented) out.push(mod + '+' + key); }); }); return out.join(','); })()`, &prevented),
		chromedp.Sleep(100*time.Millisecond), chromedptest.EvalInto(`window.__lbCalls.join(',')`, &calls),
	)
	fatalIf(t, calls != "" || prevented != "", "a modified arrow drove the lightbox: calls %q, prevented %q", calls, prevented)
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.body.dispatchEvent(new KeyboardEvent('keydown', {key:'ArrowRight', bubbles:true, cancelable:true}))`),
		chromedp.Sleep(100*time.Millisecond), chromedptest.EvalInto(`window.__lbCalls.join(',')`, &calls),
	)
	fatalIf(t, calls != "lb:2.jpg", "a bare ArrowRight: calls %q, want lb:2.jpg", calls)
}

func lightboxZoomTestCtx(t *testing.T, pre ...chromedp.Action[chromedp.Void]) context.Context {
	t.Helper()
	def := ui.Lightbox(ui.LightboxConfig{Name: "lb", NavArrows: true}).Build()
	body := render.Join(render.HTML(`<div data-cui-widget="lb">`), def.Slots[0].Component.Render(), render.HTML(`</div>
<a data-fui-lightbox-group="g" data-cui-deeplink="src=1.jpg&group=g">1</a>
<a data-fui-lightbox-group="g" data-cui-deeplink="src=2.jpg&group=g">2</a>`))
	srv := themeTestPageWithHead(t, `<meta name="viewport" content="width=device-width">`+"<style>"+ui.ComponentCSS(body, style.DefaultTheme())+"</style>", string(body))
	ctx := moduleTestCtxURL(t, srv.URL, pre...)
	mustPollJS(t, ctx, moduleLoaded("lightbox")+" && "+moduleLoaded("widgets"), "the lightbox and widgets modules did not load")
	return ctx
}

func TestE2E_LightboxStepResetsZoom(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := lightboxZoomTestCtx(t)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`		(() => { const g = window.__gofastr; g._signals = g._signals || {}; g._signals.group = {value: 'g'}; g._signals.src = {value: '1.jpg'}; g._modalStack.length = 0; g._modalStack.push('lb');
		g.openWidget = (_, opts) => { window.steppedTo = opts.params.src; }; const viewport = document.querySelector('[data-fui-lightbox-viewport]'); const img = viewport.firstElementChild;
		img.src = 'data:image/gif;base64,R0lGODlhAQABAAAAACw='; img.width = img.height = 200; viewport.focus(); if (document.activeElement !== viewport) throw new Error('the viewport did not take focus');
		const enter = (repeat = false) => viewport.dispatchEvent(new KeyboardEvent('keydown', {key: 'Enter', repeat, bubbles: true, cancelable: true,})); enter();
		if (!img.hasAttribute('data-fui-zoomed')) throw new Error('Enter did not zoom'); enter(true); if (!img.hasAttribute('data-fui-zoomed')) throw new Error('repeated Enter reset zoom'); enter();
		if (img.hasAttribute('data-fui-zoomed')) throw new Error('second Enter did not reset zoom'); const bounds = viewport.getBoundingClientRect();
		const touch = (id, x) => new Touch({identifier: id, target: img, clientX: bounds.left + x, clientY: bounds.top + 65});
		const send = (type, touches, changedTouches = touches) => img.dispatchEvent(new TouchEvent(type, {touches, changedTouches, bubbles: true, cancelable: true,})); const doubleTap = () => { const point = touch(1, 35);
		for (let count = 0; count < 2; count++) { send('touchstart', [point]); send('touchend', [], [point]); } }; doubleTap(); if (!img.hasAttribute('data-fui-zoomed')) throw new Error('double tap did not zoom'); doubleTap();
		if (img.hasAttribute('data-fui-zoomed')) throw new Error('second double tap did not reset zoom'); send('touchstart', [touch(1, 30)]); send('touchstart', [touch(1, 30), touch(2, 70)]);
		send('touchmove', [touch(1, 10), touch(2, 90)]); send('touchend', []);
		if (Math.abs(viewport.scrollLeft - 50) > 1 || Math.abs(viewport.scrollTop - 65) > 1) { throw new Error('first pinch did not anchor at its focal point'); } viewport.scrollLeft = 80; viewport.scrollTop = 90;
		send('touchstart', [touch(1, 30), touch(2, 70)]); send('touchmove', [touch(1, 20), touch(2, 80)]); send('touchend', []); viewport.focus(); })()`))
	if !pollJS(ctx, `		(() => { const viewport = document.querySelector('[data-fui-lightbox-viewport]'); return viewport.firstElementChild.hasAttribute('data-fui-zoomed')
		&& viewport.scrollWidth > viewport.clientWidth && viewport.scrollHeight > viewport.clientHeight
		&& Math.abs(viewport.scrollLeft - 145) <= 1 && Math.abs(viewport.scrollTop - 167.5) <= 1; })()`) {
		t.Fatal("pinching an already zoomed and scrolled image moved the focal point")
	}
	chromedptest.MustDo(t, ctx, chromedp.KeyEvent(kb.ArrowRight))
	mustPollJS(t, ctx, `window.steppedTo === undefined && document.querySelector('[data-fui-lightbox-viewport]').scrollLeft > 145`, "right arrow did not pan the focused zoomed viewport")
	mustExecJS(t, ctx, `document.querySelector('[data-fui-lightbox-next]').click()`)
	if !pollJS(ctx, `		(() => { const viewport = document.querySelector('[data-fui-lightbox-viewport]'); return window.steppedTo === '2.jpg' && !viewport.firstElementChild.hasAttribute('data-fui-zoomed')
		&& viewport.scrollLeft === 0 && viewport.scrollTop === 0
		&& viewport.scrollWidth === viewport.clientWidth && viewport.scrollHeight === viewport.clientHeight; })()`) {
		t.Fatal("Next did not switch images and reset the zoom and scroll offsets")
	}
}

func TestE2E_LightboxDesktopZoomPanAndReset(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := lightboxZoomTestCtx(t, chromedp.EmulateViewport(1280, 800))
	var point []float64
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`		(() => { document.documentElement.lang = 'en'; const image = document.querySelector('[data-fui-lightbox-image]'); image.src = 'data:image/gif;base64,R0lGODlhAQABAAAAACw='; image.width = 960; image.height = 540;
		const viewport = image.closest('[data-fui-lightbox-viewport]'); viewport.addEventListener('scroll', () => { window.zoomScrolled = true; }, {once: true}); const bounds = image.getBoundingClientRect();
		return [bounds.left + 250, bounds.top + 140]; })()`, &point))
	fatalIf(t, len(point) != 2, "could not locate the image: %v", point)
	x, y := point[0], point[1]
	assertLightboxRejectsMousePan(t, ctx, "mouse", 0)
	chromedptest.MustDo(t, ctx, chromedp.MouseClickXY(x, y, chromedp.ClickCount(2)))
	if !pollJS(ctx, `		(() => { const status = document.querySelector('[data-fui-lightbox-zoom-status]'); return window.zoomScrolled && status.getAttribute('role') === 'status' && status.textContent === '200%'
		&& status.parentElement.getAttribute('aria-describedby') === status.id
		&& status.parentElement.clientWidth > 390; })()`) {
		t.Fatal("desktop double-click did not zoom, scroll to the anchor and announce the scale")
	}
	assertLightboxRejectsMousePan(t, ctx, "touch", 0)
	assertLightboxRejectsMousePan(t, ctx, "mouse", 2)
	chromedptest.MustDo(t, ctx,
		chromedp.MouseEvent(chromedp.MousePressed, x, y, chromedp.ButtonLeft, chromedp.ClickCount(1)),
		chromedp.MouseEvent(chromedp.MouseMoved, x-45, y-35, func(p *input.DispatchMouseEventParams) { p.Buttons = 1 }),
		chromedp.MouseEvent(chromedp.MouseReleased, x-45, y-35, chromedp.ButtonLeft, chromedp.ClickCount(1)),
	)
	if !pollJS(ctx, `(() => { const viewport = document.querySelector('[data-fui-lightbox-viewport]'); return Math.abs(viewport.scrollLeft - 295) <= 1 && Math.abs(viewport.scrollTop - 175) <= 1; })()`) {
		t.Fatal("mouse drag did not pan the native scroll viewport")
	}
	mustExecJS(t, ctx, `document.querySelector('[data-cui-widget="lb"]').hidden = true`)
	mustPollJS(t, ctx, lightboxZoomCleared, "closing a zoomed lightbox did not reset the scale and scroll offsets")
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-cui-widget="lb"]').hidden = false`), chromedp.MouseClickXY(x, y, chromedp.ClickCount(2)),
	)
	mustPollJS(t, ctx, `!!document.querySelector('[data-fui-lightbox-image][data-fui-zoomed]')`, "could not zoom before resizing")
	chromedptest.MustDo(t, ctx, chromedp.EmulateViewport(390, 844))
	mustPollJS(t, ctx, lightboxZoomCleared, "resizing a zoomed lightbox did not reset and fit the new window")
	mustPollJS(t, ctx, `document.documentElement.scrollWidth <= innerWidth`, "resizing a zoomed lightbox did not reset and fit the new window")
}

func assertLightboxRejectsMousePan(t *testing.T, ctx context.Context, pointerType string, button int) {
	t.Helper()
	var rejected bool
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(fmt.Sprintf(`		(() => { const viewport = document.querySelector('[data-fui-lightbox-viewport]'); const image = viewport.querySelector('[data-fui-lightbox-image]'); const {scrollLeft, scrollTop} = viewport;
		const originalCapture = image.setPointerCapture; let captured = false; image.setPointerCapture = () => { captured = true; }; try { const pointer = {pointerId: 101, pointerType: %q, button: %d, bubbles: true};
		image.dispatchEvent(new PointerEvent('pointerdown', {...pointer, clientX: 130, clientY: 110})); image.dispatchEvent(new PointerEvent('pointermove', {...pointer, clientX: 90, clientY: 80}));
		image.dispatchEvent(new PointerEvent('lostpointercapture', pointer)); } finally { image.setPointerCapture = originalCapture; } return !captured && viewport.scrollLeft === scrollLeft && viewport.scrollTop === scrollTop;
		})()`, pointerType, button), &rejected))
	fatalIf(t, !rejected, "unexpected mouse pan for %s pointer, button %d", pointerType, button)
}

const lightboxZoomCleared = `		(() => { const viewport = document.querySelector('[data-fui-lightbox-viewport]'); return !viewport.firstElementChild.hasAttribute('data-fui-zoomed')
		&& viewport.style.inlineSize === '' && viewport.style.blockSize === ''
		&& viewport.scrollLeft === 0 && viewport.scrollTop === 0
		&& viewport.querySelector('[data-fui-lightbox-zoom-status]').textContent === '100%'; })()`

func TestE2E_LightboxArrowsFlipInRTL(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := moduleTestCtx(t, `<div dir="rtl"><div data-cui-widget="lb">
  <div data-cui-comp="ui-lightbox" data-fui-lightbox="lb" data-fui-lightbox-nav="true">
    <button data-fui-lightbox-prev>prev</button><button data-fui-lightbox-next>next</button>
  </div>
</div></div>
<a data-fui-lightbox-group="g" data-cui-deeplink="src=1.jpg&group=g">1</a>
<a data-fui-lightbox-group="g" data-cui-deeplink="src=2.jpg&group=g">2</a>
<a data-fui-lightbox-group="g" data-cui-deeplink="src=3.jpg&group=g">3</a>`)
	mustPollJS(t, ctx, `!!(window.__gofastr && window.__gofastr.lightbox && window.__gofastr.lightbox.rescan)`, "the lightbox marker never loaded the lightbox module")
	mustPollJS(t, ctx, moduleLoaded("widgets"), "the widgets module never loaded")
	var calls string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`		(function(){ var G = window.__gofastr; G._signals = G._signals || {}; G._signals.group = {value: 'g'}; G._signals.src = {value: '2.jpg'}; window.__lbCalls = [];
		G.openWidget = function(name, o){ window.__lbCalls.push(((o && o.params) || {}).src); }; G._modalStack.length = 0; G._modalStack.push('lb');
		['ArrowLeft', 'ArrowRight'].forEach(function (key) { document.body.dispatchEvent(new KeyboardEvent('keydown', {key: key, bubbles: true, cancelable: true})); }); return true; })()`),
		chromedp.Sleep(100*time.Millisecond), chromedptest.EvalInto(`window.__lbCalls.join(',')`, &calls),
	)
	fatalIf(t, calls != "3.jpg,2.jpg", "[ArrowLeft, ArrowRight] from 2.jpg in RTL opened %q, want 3.jpg then back to 2.jpg", calls)
}

func popupItems() []ui.MenuItem {
	return []ui.MenuItem{{Label: "Profile", Href: "/me"}, {Label: "Settings", Href: "/settings"}, {Label: "Sign out", Href: "/out"}}
}

func popupPage(t *testing.T, anchorPositioning bool) context.Context {
	t.Helper()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	dd := ui.Dropdown(ui.DropdownConfig{ID: "dd", Label: "Filters", Content: render.HTML(`<div style="height: 160px">Filter fields</div>`)})
	body := `<div id="clip" style="overflow: hidden; height: 60px; width: 300px; margin: 20px">` + string(dd) + `</div>` +
		`<div style="position: fixed; bottom: 10px; left: 300px">` + string(ui.Menu(ui.MenuConfig{ID: "mb", Label: "Bottom", Items: popupItems()})) + `</div>` +
		`<div style="position: fixed; top: 10px; left: 400px; color: rgb(160, 30, 40)">` + string(ui.Menu(ui.MenuConfig{ID: "me", Label: "End", Position: ui.MenuBottomEnd, Items: popupItems()})) + `</div>` +
		`<div style="position: fixed; top: 10px; left: 600px">` + string(ui.Dropdown(ui.DropdownConfig{ID: "de", Label: "Columns", Align: ui.DropdownEnd, Content: render.HTML(`<div style="width: 220px">Column toggles</div>`)})) + `</div>` +
		`<div style="position: fixed; top: 200px; left: 500px">` + string(ui.Menu(ui.MenuConfig{ID: "mt", TriggerElement: render.HTML(`<button type="button" id="mtb">Open</button>`), Items: popupItems()})) + `</div>` +
		`<div style="position: fixed; top: 300px; left: 20px">` + string(headless.Disclosure(headless.DisclosureProps{ID: "bare", Dismiss: true, Summary: render.Text("Bare"), Content: render.HTML(`<p>Bare panel</p>`)}, nil)) + `</div>` +
		`<div style="position: fixed; top: 400px; left: 600px">` + string(ui.Menu(ui.MenuConfig{ID: "mu", Label: "Up", Position: ui.MenuTopEnd, Items: popupItems()})) + `</div>` +
		`<p id="outside" style="position: fixed; top: 400px; left: 400px">Outside</p>`
	srv := themeTestPageWithHead(t, kitHead(t, anchorPositioning), body)
	ctx := moduleTestCtxURL(t, srv.URL, emulateFocus(), chromedp.EmulateViewport(900, 600))
	mustPollJS(t, ctx, moduleLoaded("headless-disclosure"), "headless-disclosure or headless-menu did not load")
	mustPollJS(t, ctx, moduleLoaded("headless-menu"), "headless-disclosure or headless-menu did not load")
	return ctx
}

type box struct{ Top, Bottom, Left, Right float64 }

func boxOf(t *testing.T, ctx context.Context, sel string) box {
	t.Helper()
	var b box
	evalJS(t, ctx, `(() => { const r = document.querySelector('`+sel+`').getBoundingClientRect(); return {Top: r.top, Bottom: r.bottom, Left: r.left, Right: r.right}; })()`, &b)
	return b
}

func near(a, b float64) bool { return math.Abs(a-b) <= 2 }

func openRaised(t *testing.T, ctx context.Context, trigger, panel, what string) (p, trig box) {
	t.Helper()
	evalJS(t, ctx, `document.querySelector('`+trigger+`').click()`, nil)
	if !pollJS(ctx, `document.querySelector('`+panel+`').matches(':popover-open')`) {
		t.Fatalf("the %s did not open in the top layer", what)
	}
	settle()
	return boxOf(t, ctx, panel), boxOf(t, ctx, trigger)
}

func lifted(t *testing.T, ctx context.Context, sel string) bool {
	t.Helper()
	var v bool
	evalJS(t, ctx, `document.querySelector('`+sel+`').matches('[popover]:popover-open')`, &v)
	return v
}

func TestDropdownPanelEscapesAClippingBox(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := popupPage(t, true)
	const panel = `#dd > .fui-dropmenu__panel`
	evalJS(t, ctx, `document.querySelector('#dd > summary').click()`, nil)
	mustPollJS(t, ctx, `document.querySelector('`+panel+`').matches(':popover-open')`, "the open dropdown's panel is not an open popover")
	settle()
	p, trig, clip := boxOf(t, ctx, panel), boxOf(t, ctx, `#dd > summary`), boxOf(t, ctx, `#clip`)
	fatalIf(t, !near(p.Top, trig.Bottom+4) || !near(p.Left, trig.Left), "the panel spans (%v, %v)–(%v, %v), want it 4px under the trigger at (%v, %v)", p.Left, p.Top, p.Right, p.Bottom, trig.Left, trig.Bottom)
	fatalIf(t, p.Bottom <= clip.Bottom, "the panel ends at %v inside the clipping box (bottom %v); the test needs one that overhangs it", p.Bottom, clip.Bottom)
	var hit bool
	evalJS(t, ctx, `!!document.elementFromPoint(`+strconv.FormatFloat((p.Left+p.Right)/2, 'f', 1, 64)+`, `+strconv.FormatFloat((clip.Bottom+p.Bottom)/2, 'f', 1, 64)+`)?.closest('`+panel+`')`, &hit)
	fatalIf(t, !hit, "the part of the panel past the clipping box is not drawn: the box still clips it")
	evalJS(t, ctx, `document.getElementById('outside').dispatchEvent(new PointerEvent('pointerdown', {bubbles: true})); document.getElementById('outside').click()`, nil)
	mustPollJS(t, ctx, `!document.getElementById('dd').open && !document.querySelector('`+panel+`').hasAttribute('popover')`, "a press outside did not close the dropdown and take its panel out of the top layer")
}

func TestMenuPanelFlipsAboveNearTheBottom(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := popupPage(t, true)
	const panel = `[data-hui-menu="mb"] > .fui-menu__panel`
	evalJS(t, ctx, `document.querySelector('[data-hui-menu="mb"] > summary').focus()`, nil)
	chromedptest.MustDo(t, ctx, chromedptest.PressEnter())
	mustPollJS(t, ctx, `document.querySelector('`+panel+`').matches(':popover-open') && document.querySelector('`+panel+`').contains(document.activeElement)`, "Enter on the trigger did not open the menu in the top layer with focus on a row")
	settle()
	p, trig := boxOf(t, ctx, panel), boxOf(t, ctx, `[data-hui-menu="mb"] > summary`)
	fatalIf(t, !near(p.Bottom, trig.Top-4) || !near(p.Left, trig.Left), "the panel spans (%v, %v)–(%v, %v), want it flipped 4px above the trigger at (%v, %v)", p.Left, p.Top, p.Right, p.Bottom, trig.Left, trig.Top)
	pressEscape(t, ctx)
	mustPollJS(t, ctx, `!document.querySelector('[data-hui-menu="mb"]').open && document.activeElement === document.querySelector('[data-hui-menu="mb"] > summary') && !document.querySelector('`+panel+`').hasAttribute('popover')`, "Escape did not close the raised menu with focus back on its trigger")
}

func TestMenuEndPanelLinesUpWithTheTriggerEnd(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := popupPage(t, true)
	const panel = `[data-hui-menu="me"] > .fui-menu__panel`
	p, trig := openRaised(t, ctx, `[data-hui-menu="me"] > summary`, panel, "end-aligned menu")
	fatalIf(t, !near(p.Right, trig.Right) || !near(p.Top, trig.Bottom+4), "the panel spans (%v, %v)–(%v, %v), want its end at the trigger's (%v) 4px below it (%v)", p.Left, p.Top, p.Right, p.Bottom, trig.Right, trig.Bottom)
	var colours []string
	evalJS(t, ctx, `[getComputedStyle(document.querySelector('`+panel+`')).color, getComputedStyle(document.querySelector('[data-hui-menu="me"]')).color]`, &colours)
	fatalIf(t, colours[0] != colours[1], "the raised panel's text is %s, want the menu's %s: the popover default must not repaint it", colours[0], colours[1])
}

func TestMenuTopEndPanelOpensAboveTheTriggerEnd(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := popupPage(t, true)
	p, trig := openRaised(t, ctx, `[data-hui-menu="mu"] > summary`, `[data-hui-menu="mu"] > .fui-menu__panel`, "top-end menu")
	fatalIf(t, !near(p.Right, trig.Right) || !near(p.Bottom, trig.Top-4), "the panel spans (%v, %v)–(%v, %v), want it 4px above the trigger (%v) with its end at the trigger's (%v)", p.Left, p.Top, p.Right, p.Bottom, trig.Top, trig.Right)
}

func TestDropdownEndPanelLinesUpWithTheTriggerEnd(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := popupPage(t, true)
	p, trig := openRaised(t, ctx, `#de > summary`, `#de > .fui-dropmenu__panel`, "end-aligned dropdown")
	fatalIf(t, !near(p.Right, trig.Right) || !near(p.Top, trig.Bottom+4), "the panel spans (%v, %v)–(%v, %v), want its end at the trigger's (%v) 4px below it (%v)", p.Left, p.Top, p.Right, p.Bottom, trig.Right, trig.Bottom)
}

func TestCallerTriggerMenuPanelHangsFromTheElement(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := popupPage(t, true)
	p, trig := openRaised(t, ctx, `#mtb`, `details[data-hui-menu="mt"] > .fui-menu__panel`, "caller-trigger menu")
	fatalIf(t, !near(p.Top, trig.Bottom+4) || !near(p.Left, trig.Left), "the panel spans (%v, %v)–(%v, %v), want it 4px under the caller's button at (%v, %v)", p.Left, p.Top, p.Right, p.Bottom, trig.Left, trig.Bottom)
}

func TestPopupPanelFloatsWithoutAnchorPositioning(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := popupPage(t, false)
	const panel = `#dd > .fui-dropmenu__panel`
	evalJS(t, ctx, `document.querySelector('#dd > summary').click()`, nil)
	mustPollJS(t, ctx, `document.getElementById('dd').open && document.querySelector('`+panel+`').style.position === 'fixed'`, "without anchor positioning the clipped panel did not float")
	fatalIf(t, lifted(t, ctx, panel), "without anchor positioning the panel was raised into the top layer, where nothing places it")
}

func TestPopupPanelHidesWhileItsTriggerIsClippedOut(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := popupPage(t, false)
	const panel = `#dd > .fui-dropmenu__panel`
	evalJS(t, ctx, `(() => { const c = document.getElementById('clip'); c.style.overflow = 'auto'; c.style.marginTop = '300px'; const s = document.createElement('div'); s.style.height = '400px'; c.append(s); })()`, nil)
	evalJS(t, ctx, `document.querySelector('#dd > summary').click()`, nil)
	mustPollJS(t, ctx, `document.getElementById('dd').open && document.querySelector('`+panel+`').style.position === 'fixed' && getComputedStyle(document.querySelector('`+panel+`')).visibility === 'visible'`, "without anchor positioning the open panel did not float, drawn")
	evalJS(t, ctx, `document.getElementById('clip').scrollTop = 120`, nil)
	mustPollJS(t, ctx, `getComputedStyle(document.querySelector('`+panel+`')).visibility === 'hidden'`, "the floating panel is still drawn after its trigger scrolled out of its box")
	var trigTop float64
	evalJS(t, ctx, `document.querySelector('#dd > summary').getBoundingClientRect().bottom`, &trigTop)
	fatalIf(t, trigTop <= 0, "the trigger's bottom is at %v, off the viewport; the test needs it clipped only by the box", trigTop)
	evalJS(t, ctx, `document.getElementById('clip').scrollTop = 0`, nil)
	mustPollJS(t, ctx, `getComputedStyle(document.querySelector('`+panel+`')).visibility === 'visible'`, "the floating panel did not show again when its trigger scrolled back into its box")
	evalJS(t, ctx, `(() => { const b = document.createElement('button'); b.id = 'in-panel'; b.textContent = 'Apply'; const p = document.querySelector('`+panel+`'); p.append(b); b.focus(); window.__top = p.style.top;
		document.getElementById('clip').scrollTop = 120; })()`, nil)
	mustPollJS(t, ctx, `document.querySelector('`+panel+`').style.top !== window.__top`, "the panel's placement never ran after the scroll")
	var state string
	evalJS(t, ctx, `document.activeElement.id + '|' + getComputedStyle(document.querySelector('`+panel+`')).visibility`, &state)
	fatalIf(t, state != "in-panel|visible", "with focus inside, after its trigger scrolled out the panel is (focus|visibility) %s, want in-panel|visible", state)
	evalJS(t, ctx, `document.activeElement.blur()`, nil)
	mustPollJS(t, ctx, `getComputedStyle(document.querySelector('`+panel+`')).visibility === 'hidden'`, "the panel stayed drawn after focus left it with its trigger still clipped out")
	evalJS(t, ctx, `document.getElementById('clip').scrollTop = 8`, nil)
	mustPollJS(t, ctx, `getComputedStyle(document.querySelector('`+panel+`')).visibility === 'visible'`, "the panel is hidden while its trigger is only partly clipped")
}

func TestPopupPanelHidesWhileItsTriggerIsOffThePage(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := popupPage(t, false)
	const panel = `#dd > .fui-dropmenu__panel`
	evalJS(t, ctx, `(() => { document.getElementById('clip').style.marginTop = '300px'; const s = document.createElement('div'); s.style.height = '3000px'; document.body.append(s); })()`, nil)
	evalJS(t, ctx, `document.querySelector('#dd > summary').click()`, nil)
	mustPollJS(t, ctx, `document.getElementById('dd').open && document.querySelector('`+panel+`').style.position === 'fixed' && getComputedStyle(document.querySelector('`+panel+`')).visibility === 'visible'`, "without anchor positioning the open panel did not float, drawn")
	evalJS(t, ctx, `window.scrollTo(0, 500)`, nil)
	mustPollJS(t, ctx, `getComputedStyle(document.querySelector('`+panel+`')).visibility === 'hidden'`, "the floating panel is still drawn after the page scrolled its trigger away")
	evalJS(t, ctx, `window.scrollTo(0, 0)`, nil)
	mustPollJS(t, ctx, `getComputedStyle(document.querySelector('`+panel+`')).visibility === 'visible'`, "the floating panel did not show again when the page scrolled its trigger back")
	evalJS(t, ctx, `(() => { const w = document.createElement('div'); w.style.width = '4000px'; w.style.height = '1px'; document.body.append(w); window.scrollTo(1500, 0); })()`, nil)
	mustPollJS(t, ctx, `getComputedStyle(document.querySelector('`+panel+`')).visibility === 'hidden'`, "the floating panel is still drawn after the page scrolled its trigger away sideways")
	evalJS(t, ctx, `document.getElementById('dd').open = false`, nil)
	mustPollJS(t, ctx, `!document.querySelector('`+panel+`').style.position`, "the closed panel did not land")
	evalJS(t, ctx, `(() => { window.scrollTo(0, 0); const c = document.getElementById('clip'); c.style.height = '600px'; })()`, nil)
	evalJS(t, ctx, `document.querySelector('#dd > summary').click()`, nil)
	mustPollJS(t, ctx, `document.getElementById('dd').open`, "the dropdown did not open again")
	settle()
	var state string
	evalJS(t, ctx, `(() => { const p = document.querySelector('`+panel+`'); return (p.style.position || 'in flow') + '|' + getComputedStyle(p).visibility; })()`, &state)
	fatalIf(t, state != "in flow|visible", "reopened where it fits, the panel is (position|visibility) %s, want in flow|visible", state)
}

func TestPopupPanelHidesWithACallerTriggerClippedOut(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := popupPage(t, false)
	const panel = `#mt-panel`
	evalJS(t, ctx, `(() => { const d = document.querySelector('details[data-hui-menu="mt"]'); const w = document.querySelector('[data-hui-menu-trigger="mt"]'); const big = document.createElement('div'); big.style.cssText = 'position: fixed; top: 150px; left: 50px; width: 400px; height: 300px; overflow: hidden'; const pad = document.createElement('div'); pad.style.height = '280px'; big.append(pad, d); document.body.append(big); const box = document.createElement('div'); box.id = 'tbox'; box.style.cssText = 'position: fixed; top: 200px; left: 100px; width: 150px; height: 60px; overflow: auto'; const above = document.createElement('div'); above.style.height = '100px'; const below = document.createElement('div'); below.style.height = '200px'; box.append(above, w, below); document.body.append(box); box.scrollTop = 100; })()`, nil)
	evalJS(t, ctx, `document.getElementById('mtb').click()`, nil)
	mustPollJS(t, ctx, `document.querySelector('`+panel+`').style.position === 'fixed' && getComputedStyle(document.querySelector('`+panel+`')).visibility === 'visible'`, "the caller-trigger menu's panel did not float, drawn")
	evalJS(t, ctx, `document.activeElement.blur(); document.getElementById('tbox').scrollTop = 0`, nil)
	var inBig bool
	evalJS(t, ctx, `(() => { const r = document.getElementById('mtb').getBoundingClientRect(); return r.top >= 150 && r.bottom <= 450; })()`, &inBig)
	fatalIf(t, !inBig, "the test needs the clipped-out trigger still inside the <details>'s box")
	mustPollJS(t, ctx, `getComputedStyle(document.querySelector('`+panel+`')).visibility === 'hidden'`, "the panel is still drawn after its caller-owned trigger was clipped out of its own box")
}

func TestPopupPanelChecksOnlyTheAxesABoxClips(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := popupPage(t, false)
	const panel = `#dd > .fui-dropmenu__panel`
	evalJS(t, ctx, `(() => { const c = document.getElementById('clip'); c.style.overflow = ''; c.style.overflowX = 'clip'; c.style.overflowY = 'visible'; c.style.height = '10px'; const s = document.createElement('div'); s.style.height = '20px'; c.prepend(s); })()`, nil)
	evalJS(t, ctx, `document.querySelector('#dd > summary').click()`, nil)
	mustPollJS(t, ctx, `document.getElementById('dd').open && document.querySelector('`+panel+`').style.position === 'fixed'`, "the panel in the x-clipping box did not float")
	var below bool
	evalJS(t, ctx, `document.querySelector('#dd > summary').getBoundingClientRect().top >= document.getElementById('clip').getBoundingClientRect().bottom`, &below)
	fatalIf(t, !below, "the test needs the trigger drawn wholly below the box")
	evalJS(t, ctx, `document.activeElement.blur(); window.dispatchEvent(new Event('resize'))`, nil)
	settle()
	var vis string
	evalJS(t, ctx, `getComputedStyle(document.querySelector('`+panel+`')).visibility`, &vis)
	fatalIf(t, vis != "visible", "a trigger below a box that clips only x left its panel %s, want visible", vis)
}

func TestPopupPanelHidesInAnEmptyClippingBox(t *testing.T) {
	chromedptest.Parallel(t)
	hidesInAnEmptyClip(t, `c.style.height = '0'`, `translateY(-10px)`, `r.top < c.top && r.bottom > c.top`, "empty box")
}

func TestPopupPanelHidesInAZeroWidthClippingBox(t *testing.T) {
	chromedptest.Parallel(t)
	hidesInAnEmptyClip(t, `c.style.width = '0'; c.style.height = '60px'`, `translateX(-10px)`, `r.left < c.left && r.right > c.left`, "zero-width box")
}

func hidesInAnEmptyClip(t *testing.T, shrink, nudge, straddle, box string) {
	t.Helper()
	ctx := popupPage(t, false)
	const panel = `#dd > .fui-dropmenu__panel`
	evalJS(t, ctx, `(() => { const c = document.getElementById('clip'); c.style.overflow = 'hidden'; `+shrink+`; document.querySelector('#dd > summary').style.transform = '`+nudge+`'; })()`, nil)
	evalJS(t, ctx, `document.querySelector('#dd > summary').click()`, nil)
	if !pollJS(ctx, `document.getElementById('dd').open && document.querySelector('`+panel+`').style.position === 'fixed'`) {
		t.Fatalf("the panel in the %s did not float", box)
	}
	var straddles bool
	evalJS(t, ctx, `(() => { const r = document.querySelector('#dd > summary').getBoundingClientRect(), c = document.getElementById('clip').getBoundingClientRect(); return `+straddle+`; })()`, &straddles)
	fatalIf(t, !straddles, "the test needs the trigger straddling the %s's edge", box)
	evalJS(t, ctx, `document.activeElement.blur(); window.dispatchEvent(new Event('resize'))`, nil)
	if !pollJS(ctx, `getComputedStyle(document.querySelector('`+panel+`')).visibility === 'hidden'`) {
		t.Fatalf("the panel stayed drawn though its trigger's %s shows none of it", box)
	}
}

func TestBareDismissDisclosureStaysInPlace(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := popupPage(t, true)
	evalJS(t, ctx, `document.querySelector('#bare > summary').click()`, nil)
	mustPollJS(t, ctx, `document.getElementById('bare').open`, "the bare disclosure did not open")
	settle()
	var has bool
	evalJS(t, ctx, `document.querySelector('#bare > :not(summary)').hasAttribute('popover')`, &has)
	fatalIf(t, has, "a disclosure the kit does not anchor was made a popover")
}

func TestDropdownRenderedOpenIsRaisedOnArrival(t *testing.T) {
	chromedptest.Parallel(t)
	dd := ui.Dropdown(ui.DropdownConfig{ID: "dd", Label: "Filters", Open: true, Content: render.HTML(`<div style="height: 160px">Filter fields</div>`)})
	ctx := openKitPage(t, `<div style="overflow: hidden; height: 60px; width: 300px; margin: 20px">`+string(dd)+`</div>`, 900, 600)
	mustPollJS(t, ctx, moduleLoaded("headless-disclosure"), "headless-disclosure did not load")
	const panel = `#dd > .fui-dropmenu__panel`
	mustPollJS(t, ctx, `document.querySelector('`+panel+`').matches(':popover-open')`, "a dropdown rendered open was not raised when the module arrived")
	evalJS(t, ctx, `window.__gofastr._moduleScanners['headless-disclosure'](document)`, nil)
	settle()
	fatalIf(t, !lifted(t, ctx, panel), "a second scan took the open panel out of the top layer")
}

func TestPopupPanelTheBrowserWillNotRaiseStillDraws(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := popupPage(t, true)
	const panel = `#dd > .fui-dropmenu__panel`
	var anchored string
	evalJS(t, ctx, `(() => { const p = document.querySelector('`+panel+`'); p.setAttribute('popover', 'manual'); const a = getComputedStyle(p).positionAnchor; p.removeAttribute('popover'); return a; })()`, &anchored)
	fatalIf(t, anchored != "--hui-disclosure", "the panel's position-anchor is %q; the test needs one the module lifts", anchored)
	evalJS(t, ctx, `HTMLElement.prototype.showPopover = function () { throw new DOMException('refused', 'InvalidStateError'); }`, nil)
	evalJS(t, ctx, `document.querySelector('#dd > summary').click()`, nil)
	mustPollJS(t, ctx, `document.getElementById('dd').open`, "the dropdown did not open")
	settle()
	var shown string
	evalJS(t, ctx, `(() => { const p = document.querySelector('`+panel+`'); return p.hasAttribute('popover') ? 'kept the popover attribute' : getComputedStyle(p).display === 'none' ? 'not drawn' : p.style.position !== 'fixed' ? 'not floated out of its clipping box' : 'drawn'; })()`, &shown)
	fatalIf(t, shown != "drawn", "a panel whose showPopover threw is %s, want it drawn and floated as without the top layer", shown)
}

type popupCase struct {
	html           render.HTML
	details, panel string
}

func TestPopupHangsFromItsTriggerAsSoonAsItOpens(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	popups := map[string]popupCase{
		"dropdown": {ui.Dropdown(ui.DropdownConfig{ID: "dd", Label: "Filters", Content: render.HTML(`<div style="height: 160px">Filter fields</div>`)}),
			`#dd`, `.fui-dropmenu__panel`},
		"menu": {ui.Menu(ui.MenuConfig{ID: "mm", Label: "Actions", Items: popupItems()}),
			`[data-hui-menu="mm"]`, `.fui-menu__panel`},
	}
	for name, c := range popups {
		t.Run(name, func(t *testing.T) { popupHangsFromItsTrigger(t, c) })
	}
}

func popupHangsFromItsTrigger(t *testing.T, c popupCase) {
	body := `<style>` + c.panel + ` { animation: none !important }</style>` +
		`<div style="height: 400px"></div><div style="position: sticky; top: 40px; padding: 8px; background: Canvas">` + string(c.html) + `</div>` +
		`<div style="height: 3000px"></div>`
	srv := themeTestPageWithHead(t, kitHead(t, true), body)
	ctx := moduleTestCtxURL(t, srv.URL, chromedptest.Send(page.BringToFront, cdp.Empty{}), chromedp.EmulateViewport(900, 600))
	mustPollJS(t, ctx, moduleLoaded("headless-disclosure"), "headless-disclosure did not load")
	evalJS(t, ctx, `requestAnimationFrame(() => requestAnimationFrame(() => { const d = document.querySelector('`+c.details+`');
		const p = d.querySelector(':scope > `+c.panel+`'), s = d.querySelector(':scope > summary');
		let toggled = false;
		d.addEventListener('toggle', () => { toggled = true; }, {once: true});
		window.scrollTo(0, 1400);
		s.click();
		p.offsetWidth;
		queueMicrotask(() => {
			const r = p.getBoundingClientRect(), a = s.getBoundingClientRect();
			window.__opened = {Top: r.top, Left: r.left, TriggerBottom: a.bottom, TriggerLeft: a.left, Raised: p.matches(':popover-open'), Toggled: toggled};
		});
	}))`, nil)
	mustPollJS(t, ctx, `!!window.__opened`, "the popup did not open")
	var got struct {
		Top, Left, TriggerBottom, TriggerLeft float64
		Raised, Toggled                       bool
	}
	evalJS(t, ctx, `window.__opened`, &got)
	fatalIf(t, got.Toggled, "the toggle event came before the read; the test needs the moment between them")
	fatalIf(t, !got.Raised, "the popup's panel was not raised into the top layer when the click returned")
	fatalIf(t, !near(got.Top, got.TriggerBottom+4) || !near(got.Left, got.TriggerLeft), "right after opening the panel's corner is at (%v, %v), want it 4px under the trigger at (%v, %v)", got.Left, got.Top, got.TriggerLeft, got.TriggerBottom)
}

func TestPopupOpenInItsFlowHangsFromItsTriggerWhenRaised(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	dd := ui.Dropdown(ui.DropdownConfig{ID: "dd", Label: "Filters", Open: true, Content: render.HTML(`<div style="height: 160px">Filter fields</div>`)})
	body := `<style>.fui-dropmenu__panel { animation: none !important }</style>` +
		`<div style="height: 1000px"></div>` + string(dd) + `<div style="height: 3000px"></div>`
	srv := themeTestPageWithHead(t, kitHead(t, true), body)
	ctx := moduleTestCtxURL(t, srv.URL, chromedptest.Send(page.BringToFront, cdp.Empty{}), chromedp.EmulateViewport(900, 600))
	const panel = `#dd > .fui-dropmenu__panel`
	mustPollJS(t, ctx, moduleLoaded("headless-disclosure"), "headless-disclosure did not raise the dropdown rendered open")
	mustPollJS(t, ctx, `document.querySelector('`+panel+`').matches(':popover-open')`, "headless-disclosure did not raise the dropdown rendered open")
	evalJS(t, ctx, `		(() => { const d = document.getElementById('dd'), p = d.querySelector(':scope > .fui-dropmenu__panel'), s = d.querySelector(':scope > summary'); window.scrollTo(0, 900); p.hidePopover(); p.removeAttribute('popover');
		requestAnimationFrame(() => requestAnimationFrame(() => { window.__gofastr._moduleScanners['headless-disclosure'](document); const r = p.getBoundingClientRect(), a = s.getBoundingClientRect();
		window.__raised = {Top: r.top, Left: r.left, TriggerBottom: a.bottom, TriggerLeft: a.left, Raised: p.matches(':popover-open')}; })); })()`, nil)
	mustPollJS(t, ctx, `!!window.__raised`, "the rescan did not run")
	var got struct {
		Top, Left, TriggerBottom, TriggerLeft float64
		Raised                                bool
	}
	evalJS(t, ctx, `window.__raised`, &got)
	fatalIf(t, !got.Raised, "the rescan did not raise the open dropdown")
	fatalIf(t, !near(got.Top, got.TriggerBottom+4) || !near(got.Left, got.TriggerLeft), "right after it was raised the panel's corner is at (%v, %v), want it 4px under the trigger at (%v, %v)", got.Left, got.Top, got.TriggerLeft, got.TriggerBottom)
}

func menuTriggerAxeServer(t *testing.T, body string) *httptest.Server {
	t.Helper()
	js, err := runtime.RuntimeJS()
	mustNoErr(t, err)
	behaviors := runtime.BehaviorsJSON()
	fatalIf(t, behaviors == nil, "no registered behaviours in this binary")
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(js))
	})
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		src, ok := runtime.Module(name)
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(src))
	})
	mux.HandleFunc("/__gofastr/comp/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/comp/"), ".css")
		for _, e := range registry.All() {
			if e.Name == name {
				w.Header().Set("Content-Type", "text/css")
				w.Write([]byte(e.CSSFor(style.Theme{})))
				return
			}
		}
		http.NotFound(w, r)
	})
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`[]`))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		cat := map[string]map[string]string{}
		for _, e := range registry.All() {
			cat[e.Name] = map[string]string{"stylePath": "/__gofastr/comp/" + e.Name + ".css", "version": e.VersionFor(style.Theme{}), "loadMode": "auto"}
		}
		catJSON, _ := json.Marshal(cat)
		fmt.Fprintf(w, `<!doctype html><html lang="en"><head><title>menu trigger</title>
<style>body { color: #18181B; background: #FFF; }</style>
<script type="application/json" id="gofastr-catalog">%s</script>
<script type="application/json" id="gofastr-behaviors">%s</script>
</head><body>
<main><h1>Menu trigger fixture</h1>
%s
<span id="ready">ready</span>
</main>
<script src="/__gofastr/runtime.js"></script>
</body></html>`, catJSON, behaviors, body)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func renderTriggerMenu() string {
	return string(ui.Menu(ui.MenuConfig{
		ID: "um", TriggerElement: render.HTML(`<button type="button" class="rounded-full">Open user menu</button>`),
		Items: []ui.MenuItem{
			{Label: "Profile", Href: "/me"},
			{Label: "Palette", Children: []ui.MenuItem{{Label: "Light", Radio: "theme"}, {Label: "Dark", Radio: "theme", Checked: true}}},
			{Separator: true},
			{Label: "Stop impersonation", Action: &ui.MenuAction{Path: "/admin/stop", Fields: map[string]string{"csrf": "tok"}}},
		},
	}))
}

var menuTriggerAxeAllowlist = map[string]string{"aria-allowed-role": "summary role=menuitem is the existing submenu-parent dialect, not the trigger-element surface"}

func TestMenuTriggerAxeClean(t *testing.T) {
	chromedptest.Parallel(t)
	srv := menuTriggerAxeServer(t, renderTriggerMenu())
	browser := axetest.NewBrowser(t)
	for _, scheme := range axetest.Schemes {
		menuAxeScan(t, browser, srv.URL, scheme, "closed menu")
		menuAxeScan(t, browser, srv.URL, scheme, "open menu", chromedp.Click(chromedp.CSS(`button.rounded-full`)))
	}
}

func menuAxeScan(t *testing.T, browser context.Context, srvURL, scheme, label string, open ...chromedp.Action[chromedp.Void]) {
	t.Helper()
	ctx, cancel := axetest.NewTab(t, browser)
	acts := []chromedp.Action[chromedp.Void]{
		chromedp.Navigate(srvURL + "/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Sleep(700 * time.Millisecond),
		axetest.Prepare(scheme),
	}
	if len(open) > 0 {
		acts = append(acts, open...)
		acts = append(acts, chromedp.Sleep(250*time.Millisecond))
	}
	if err := chromedp.Do(ctx, acts...); err != nil {
		cancel()
		t.Fatalf("axe setup %s (%s): %v", label, scheme, err)
	}
	vs, err := axetest.Scan(ctx, scheme, nil)
	cancel()
	fatalIf(t, err != nil, "axe scan %s (%s): %v", label, scheme, err)
	for _, v := range vs {
		if reason, ok := menuTriggerAxeAllowlist[v.ID]; ok {
			t.Logf("(%s, %s) allowlisted %s: %s", scheme, label, v.ID, reason)
			continue
		}
		t.Errorf("%s (%s scheme): [%s] %s", label, scheme, v.ID, v.Help)
	}
}

func TestMenuTriggerAxeNestingControl(t *testing.T) {
	chromedptest.Parallel(t)
	body := string(ui.Menu(ui.MenuConfig{
		ID: "sm", TriggerHTML: render.HTML(`<button type="button" class="rounded-full">Open user menu</button>`),
		Items: []ui.MenuItem{{Label: "Profile", Href: "/me"}},
	}))
	srv := menuTriggerAxeServer(t, body)
	browser := axetest.NewBrowser(t)
	ctx, cancel := axetest.NewTab(t, browser)
	defer cancel()
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Sleep(700*time.Millisecond),
		axetest.Prepare(axetest.Schemes[0]),
	)
	vs, err := axetest.Scan(ctx, axetest.Schemes[0], nil)
	mustNoErr(t, err)
	for _, v := range vs {
		if v.ID == "nested-interactive" {
			return // the scanner sees the class; the clean scan is meaningful
		}
	}
	t.Errorf("summary-path TriggerHTML nesting produced %d violations, none nested-interactive — the axe gate is blind to the rule this API exists to satisfy", len(vs))
}

func TestMenuLazyAxeClean(t *testing.T) {
	chromedptest.Parallel(t)
	srv := menuTriggerAxeServer(t, renderLazyMenu())
	browser := axetest.NewBrowser(t)
	for _, scheme := range axetest.Schemes {
		menuAxeScan(t, browser, srv.URL, scheme, "closed lazy menu")
		menuAxeScan(t, browser, srv.URL, scheme, "open lazy menu", chromedp.Click(chromedp.CSS(`button#lz-open`)))
	}
}

func renderLazyMenu() string {
	return string(ui.Menu(ui.MenuConfig{
		ID: "lz", TriggerElement: render.HTML(`<button type="button" id="lz-open">Open lazy menu</button>`), LazyPanel: true,
		Items: []ui.MenuItem{{Label: "Row one", Href: "/one"}, {Label: "Row two", Href: "/two"}},
	}))
}

func renderCarousel() string {
	return string(ui.Carousel(ui.CarouselConfig{
		ID: "axe-carousel", Label: "Featured work",
		Slides: []ui.CarouselSlide{{Content: render.HTML(`<p>Slide one</p>`)}, {Content: render.HTML(`<p>Slide two</p>`)}, {Content: render.HTML(`<p>Slide three</p>`)}},
	}))
}

func TestCarouselAxeClean(t *testing.T) {
	chromedptest.Parallel(t)
	srv := menuTriggerAxeServer(t, renderCarousel())
	browser := axetest.NewBrowser(t)
	for _, scheme := range axetest.Schemes {
		ctx, cancel := axetest.NewTab(t, browser)
		if err := chromedp.Do(ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Sleep(700*time.Millisecond), axetest.Prepare(scheme)); err != nil {
			cancel()
			t.Fatalf("axe setup (%s): %v", scheme, err)
		}
		vs, err := axetest.Scan(ctx, scheme, nil)
		cancel()
		fatalIf(t, err != nil, "axe scan (%s): %v", scheme, err)
		for _, v := range vs {
			t.Errorf("carousel (%s scheme): [%s] %s", scheme, v.ID, v.Help)
		}
	}
}

func menuPanelDisplay(dst *string, id string) chromedp.Action[chromedp.Void] {
	return chromedptest.EvalInto(`getComputedStyle(document.querySelector('#`+id+`')).display`, dst)
}

func menuPanelDetailsOpen(dst *string, menu string) chromedp.Action[chromedp.Void] {
	return chromedptest.EvalInto(`String(document.querySelector('details[data-hui-menu="`+menu+`"]').open)`, dst)
}

func renderSummaryMenu() string {
	return string(ui.Menu(ui.MenuConfig{
		ID: "sm", Label: "Account",
		Items: []ui.MenuItem{
			{Label: "Profile", Href: "/me"},
			{Label: "Palette", Children: []ui.MenuItem{{Label: "Light", Radio: "theme"}, {Label: "Dark", Radio: "theme", Checked: true}}},
		},
	}))
}

func TestMenuTriggerPanelDisplay(t *testing.T) {
	chromedptest.Parallel(t)
	srv := menuTriggerAxeServer(t, renderTriggerMenu()+"\n"+renderSummaryMenu())
	browser := axetest.NewBrowser(t)
	ctx, cancel := axetest.NewTab(t, browser)
	defer cancel()
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Sleep(700*time.Millisecond))
	var disp string
	chromedptest.MustDo(t, ctx, menuPanelDisplay(&disp, "um-panel"))
	fatalIf(t, disp != "none", "trigger menu closed: #um-panel computed display = %q, want %q", disp, "none")
	chromedptest.MustDo(t, ctx, menuPanelDisplay(&disp, "sm-panel"))
	fatalIf(t, disp != "none", "summary menu closed: #sm-panel computed display = %q, want %q", disp, "none")
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-menu-trigger="um"] button').click()`), chromedp.Sleep(250*time.Millisecond),
		menuPanelDetailsOpen(&disp, "um"),
	)
	fatalIf(t, disp != "true", "trigger menu open state = %q, want %q (click did not open the details)", disp, "true")
	chromedptest.MustDo(t, ctx, menuPanelDisplay(&disp, "um-panel"))
	if disp == "none" {
		t.Fatal("trigger menu OPEN: #um-panel computed display = \"none\" — a closed-panel rule matches the div root's descendant panel while the details is open (issue #386)")
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('details[data-hui-menu="sm"] > summary.fui-menu__trigger').click()`),
		chromedp.Sleep(250*time.Millisecond),
		menuPanelDetailsOpen(&disp, "sm"),
	)
	fatalIf(t, disp != "true", "summary menu open state = %q, want %q (click did not open the details)", disp, "true")
	chromedptest.MustDo(t, ctx, menuPanelDisplay(&disp, "sm-panel"))
	if disp == "none" {
		t.Fatal("summary menu OPEN: #sm-panel computed display = \"none\" — the details-scoped closed-panel rule still matches an open details root")
	}
}

func menuPanelVisible(dst *string, id string) chromedp.Action[chromedp.Void] {
	return chromedptest.EvalInto(`String(document.querySelector('#`+id+`').checkVisibility())`, dst)
}

func TestMenuTriggerPanelSubmenuDisplay(t *testing.T) {
	chromedptest.Parallel(t)
	srv := menuTriggerAxeServer(t, renderTriggerMenu())
	browser := axetest.NewBrowser(t)
	ctx, cancel := axetest.NewTab(t, browser)
	defer cancel()
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Sleep(700*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-menu-trigger="um"] button').click()`), chromedp.Sleep(250*time.Millisecond),
	)
	var open string
	chromedptest.MustDo(t, ctx, menuPanelDetailsOpen(&open, "um"))
	fatalIf(t, open != "true", "trigger menu open state = %q, want %q", open, "true")
	var vis, rowVis string
	chromedptest.MustDo(t, ctx,
		menuPanelVisible(&vis, "um-panel-sub-1-panel"),
		chromedptest.EvalInto(`String(document.querySelector('#um-panel-sub-1-panel [role="menuitemradio"]').checkVisibility())`, &rowVis),
	)
	fatalIf(t, vis != "false", "submenu closed inside open trigger menu: #um-panel-sub-1-panel visible = %s, want false (a closed submenu must not render)", vis)
	fatalIf(t, rowVis != "false", "submenu closed inside open trigger menu: radio row visible = %s, want false", rowVis)
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('details[data-hui-menu="um-panel-sub-1"] > summary').click()`), chromedp.Sleep(250*time.Millisecond),
		menuPanelDetailsOpen(&open, "um-panel-sub-1"),
	)
	fatalIf(t, open != "true", "submenu open state = %q, want %q (click did not open the submenu)", open, "true")
	var disp string
	chromedptest.MustDo(t, ctx, menuPanelDisplay(&disp, "um-panel-sub-1-panel"), menuPanelVisible(&vis, "um-panel-sub-1-panel"))
	if disp == "none" {
		t.Fatal("submenu OPEN inside open trigger menu: #um-panel-sub-1-panel computed display = \"none\" — a closed-panel rule matches nested panels regardless of the submenu's own disclosure state")
	}
	fatalIf(t, vis != "true", "submenu OPEN inside open trigger menu: #um-panel-sub-1-panel visible = %s, want true", vis)
}

func toastOfflineServer(t *testing.T, opts ...uihost.Option) *httptest.Server {
	t.Helper()
	site := app.NewApp("Offline")
	site.RegisterScreen(app.NewScreen("/", app.NewStaticComponent(render.HTML(`<main><h1>Page</h1></main>`))), nil)
	host := uihost.New(site, opts...)
	fw := framework.NewApp()
	fw.Use(host.RouteMatchMiddleware())
	fw.Mount(host)
	mustNoErr(t, fw.InitPlugins())
	host.ValidateBoot()
	srv := httptest.NewServer(fw.Router())
	t.Cleanup(srv.Close)
	return srv
}

func headSheetNames(t *testing.T, url string) map[string]bool {
	t.Helper()
	resp, err := http.Get(url)
	mustNoErr(t, err)
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	mustNoErr(t, err)
	doc := string(raw)
	head := doc[:strings.Index(doc, "</head>")]
	got := map[string]bool{}
	for _, m := range regexp.MustCompile(`data-cui-(?:bundle|style)="([^"]+)"`).FindAllStringSubmatch(head, -1) {
		for _, n := range strings.Split(m[1], ",") {
			got[n] = true
		}
	}
	return got
}

func TestOfflineToastStylesInFirstDocument(t *testing.T) {
	t.Parallel()
	for name, opts := range map[string][]uihost.Option{"inline": nil, "linked": {uihost.WithNoInlineFirstPaint()}} {
		t.Run(name, func(t *testing.T) {
			got := headSheetNames(t, toastOfflineServer(t, opts...).URL+"/")
			for _, want := range []string{"ui-toast-stack", "ui-notification"} {
				mustTrue(t, got[want], "head lacks the %s sheet: %v", want, got)
			}
		})
	}
}

func TestOfflineToastIsStyled(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	var largeAppCSS strings.Builder
	largeAppCSS.WriteString(":root{")
	for i := range 1800 {
		sum := sha256.Sum256(fmt.Appendf(nil, "%d", i))
		fmt.Fprintf(&largeAppCSS, "--offline-probe-%d:%x;", i, sum[:16])
	}
	largeAppCSS.WriteString("}")
	for _, tc := range []struct {
		name string
		opts []uihost.Option
	}{
		{name: "inline"},
		{name: "linked-app", opts: []uihost.Option{uihost.WithCustomCSS(largeAppCSS.String())}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := toastOfflineServer(t, tc.opts...)
			ctx := chromedptest.Context(t)
			var display string
			var subset, linkedApp bool
			chromedptest.MustDo(t, ctx,
				chromedptest.Send(network.Enable, network.EnableParams{}),
				chromedptest.Send(network.SetBlockedURLs, network.SetBlockedURLsParams{URLPatterns: []*network.BlockPattern{{URLPattern: srv.URL + "/__gofastr/comp-bundle.css*", Block: true}}}),
				chromedp.Navigate(srv.URL+"/"), chromedp.WaitReady(chromedp.CSS("main")), chromedp.Poll[chromedp.Void](`!!window.__gofastr`),
				chromedptest.EvalInto(`!!document.querySelector('style[data-cui-bundle]')`, &subset),
				chromedptest.EvalInto(`!!document.querySelector('link#cui-app-css')`, &linkedApp),
				chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
					_, err := chromedp.Call(ctx, network.EmulateNetworkConditionsByRule, network.EmulateNetworkConditionsByRuleParams{MatchedNetworkConditions: []*network.Conditions{{URLPattern: "", Offline: true}}})
					return err
				}),
				chromedp.Evaluate[chromedp.Void](`window.__gofastr._toastOrFallback({variant: 'error', title: 'Request failed', ttl: 60000}); true`),
				chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-cui-toast-stack] [data-cui-comp="ui-notification"]')`),
				chromedptest.EvalInto(`getComputedStyle(document.querySelector('[data-cui-toast-stack] [data-cui-comp="ui-notification"]')).display`, &display),
			)
			mustTrue(t, display == "grid", "offline toast row display = %q, want grid (the notification sheet never applied)", display)
			fatalIf(t, tc.name == "linked-app" && (!subset || !linkedApp), "fixture did not inline the component subset beside linked app.css")
		})
	}
}

func toastPage(t *testing.T, pre ...chromedp.Action[chromedp.Void]) context.Context {
	t.Helper()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	def := preset.ToastStack("toasts").Definition()
	head := kitHead(t, true) + "<style>" + widget.RenderCSS(def) + "</style>"
	body := `<button id="elsewhere" type="button">Elsewhere</button>` +
		`<dialog id="dlg"><p>A dialog</p><button id="close" type="button" onclick="this.closest('dialog').close()">Close</button></dialog>` +
		`<div id="cover" popover="manual" style="position: fixed; inset: auto 0 0 auto; margin: 0; width: 600px; height: 400px; background: #ccc">Cover</div>` +
		widget.RenderChrome(def)
	srv := themeTestPageWithHead(t, head, body)
	ctx := moduleTestCtxURL(t, srv.URL, append([]chromedp.Action[chromedp.Void]{emulateFocus(), chromedp.EmulateViewport(900, 600)}, pre...)...)
	mustPollJS(t, ctx, moduleLoaded("headless-feedback"), "headless-feedback did not load")
	return ctx
}

const stackHost = `document.querySelector('[data-cui-widget="toasts"]')`

func rowCount(t *testing.T, ctx context.Context) int {
	t.Helper()
	var n int
	evalJS(t, ctx, `document.querySelectorAll('[data-cui-toast-stack="toasts"] [data-hui-toast-id]').length`, &n)
	return n
}

func TestToastStackRisesIntoTheTopLayer(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := toastPage(t)
	evalJS(t, ctx, `document.getElementById('cover').showPopover()`, nil)
	evalJS(t, ctx, `window.__gofastr.toast({title: 'Saved', ttl: 0})`, nil)
	mustPollJS(t, ctx, stackHost+`.matches(':popover-open')`, "the stack's widget is not an open popover after a toast")
	var hit string
	evalJS(t, ctx, `(() => { const r = document.querySelector('[data-cui-toast-stack="toasts"] [data-hui-toast-id]').getBoundingClientRect(); const el = document.elementFromPoint((r.left + r.right) / 2, (r.top + r.bottom) / 2); return el && el.closest('[data-hui-toast-id]') ? 'toast' : (el ? el.id || el.tagName : ''); })()`, &hit)
	fatalIf(t, hit != "toast", "the point at the toast's centre hits %q: the toast is under the popover", hit)
	var edge struct{ Left, Top, Right, Bottom, VW, VH float64 }
	evalJS(t, ctx, `(() => { const r = `+stackHost+`.getBoundingClientRect(); return {Left: r.left, Top: r.top, Right: r.right, Bottom: r.bottom, VW: document.documentElement.clientWidth, VH: document.documentElement.clientHeight}; })()`, &edge)
	fatalIf(t, math.Abs(edge.VW-edge.Right-20) > 2 || math.Abs(edge.VH-edge.Bottom-20) > 2 || edge.Left < edge.VW/2 || edge.Top < edge.VH/2, "the raised stack spans (%v, %v)–(%v, %v) in a %v×%v viewport, want it in the bottom-right corner, 20px in", edge.Left, edge.Top, edge.Right, edge.Bottom, edge.VW, edge.VH)
}

func TestToastStackLeavesTheTopLayerWhenEmpty(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := toastPage(t)
	evalJS(t, ctx, `window.__toastID = window.__gofastr.toast({title: 'Saved', ttl: 0})`, nil)
	mustPollJS(t, ctx, stackHost+`.matches(':popover-open')`, "the stack did not rise for a toast")
	evalJS(t, ctx, `(() => { const row = document.querySelector('[data-hui-toast-id="' + window.__toastID + '"]'); window.__gofastr._dismissToast(row, window.__toastID); })()`, nil)
	mustPollJS(t, ctx, `!document.querySelector('[data-hui-toast-id]') && !`+stackHost+`.matches(':popover-open')`, "the stack stayed in the top layer after its last toast left")
}

func TestToastHeldWhileAModalIsOpen(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := toastPage(t)
	evalJS(t, ctx, `document.getElementById('dlg').showModal()`, nil)
	var id string
	evalJS(t, ctx, `window.__gofastr.toast({title: 'Saved', ttl: 0})`, &id)
	fatalIf(t, id == "", "toast() returned no id for a held toast")
	settle()
	if n := rowCount(t, ctx); n != 0 {
		t.Fatalf("%d toast rows were added behind an open modal, want them held", n)
	}
	evalJS(t, ctx, `document.getElementById('dlg').close()`, nil)
	mustPollJS(t, ctx, `!!document.querySelector('[data-hui-toast-id="`+id+`"]') && `+stackHost+`.matches(':popover-open')`, "the held toast did not show once the modal closed")
}

func TestToastHeldWhileTheStackIsInert(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := toastPage(t)
	evalJS(t, ctx, stackHost+`.setAttribute('inert', '')`, nil)
	evalJS(t, ctx, `window.__gofastr.toast({title: 'Saved', ttl: 0})`, nil)
	settle()
	if n := rowCount(t, ctx); n != 0 {
		t.Fatalf("%d toast rows were added to an inert stack, want them held", n)
	}
	evalJS(t, ctx, stackHost+`.removeAttribute('inert')`, nil)
	mustPollJS(t, ctx, `document.querySelectorAll('[data-cui-toast-stack="toasts"] [data-hui-toast-id]').length === 1`, "the held toast did not show once the stack was live again")
}

func TestToastHeldWhileAWidgetModalIsOpen(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := toastPage(t)
	evalJS(t, ctx, `(window.__gofastr._modalStack = window.__gofastr._modalStack || []).push('custom')`, nil)
	evalJS(t, ctx, `window.__gofastr.toast({title: 'Saved', ttl: 0})`, nil)
	settle()
	if n := rowCount(t, ctx); n != 0 {
		t.Fatalf("%d toast rows were added behind an open widget modal, want them held", n)
	}
	evalJS(t, ctx, `window.__gofastr._modalStack.pop(); document.dispatchEvent(new CustomEvent('fui:widget-close', {detail: {name: 'custom'}}))`, nil)
	mustPollJS(t, ctx, `document.querySelectorAll('[data-cui-toast-stack="toasts"] [data-hui-toast-id]').length === 1`, "the held toast did not show once the widget modal closed")
}

func TestToastRisesAgainOverALaterPopover(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := toastPage(t)
	evalJS(t, ctx, `window.__gofastr.toast({title: 'First', ttl: 0})`, nil)
	mustPollJS(t, ctx, stackHost+`.matches(':popover-open')`, "the stack did not rise for the first toast")
	evalJS(t, ctx, `document.querySelector('[data-hui-toast-dismiss]').focus(); document.getElementById('cover').showPopover()`, nil)
	var second string
	evalJS(t, ctx, `window.__gofastr.toast({title: 'Second', ttl: 0})`, &second)
	settle()
	var hit string
	evalJS(t, ctx, `(() => { const r = document.querySelector('[data-hui-toast-id="`+second+`"]').getBoundingClientRect(); const el = document.elementFromPoint((r.left + r.right) / 2, (r.top + r.bottom) / 2); return el && el.closest('[data-hui-toast-id]') ? 'toast' : (el ? el.id || el.tagName : ''); })()`, &hit)
	fatalIf(t, hit != "toast", "the second toast's centre hits %q: it is under the popover opened after the stack rose", hit)
	var focused bool
	evalJS(t, ctx, `document.activeElement === document.querySelector('[data-hui-toast-dismiss]')`, &focused)
	fatalIf(t, !focused, "raising the stack again moved focus off the first toast's dismiss button")
	var toggles int
	evalJS(t, ctx, `(() => { window.__toggles = 0; `+stackHost+`.addEventListener('toggle', () => window.__toggles++); window.__gofastr._initToasts(document.body); })()`, nil)
	settle()
	evalJS(t, ctx, `window.__toggles`, &toggles)
	fatalIf(t, toggles != 0, "a sync that added no row toggled the stack's widget %d times, want none", toggles)
}

func TestToastRowSwappedIntoAStackOpensIt(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := toastPage(t)
	evalJS(t, ctx, `document.querySelector('[data-cui-toast-stack="toasts"]').insertAdjacentHTML('beforeend', '<div id="slot"></div>')`, nil)
	settle()
	var open bool
	evalJS(t, ctx, stackHost+`.matches(':popover-open')`, &open)
	fatalIf(t, open, "the stack rose with no row in it")
	evalJS(t, ctx, `document.getElementById('slot').innerHTML = '<div data-hui-toast role="status">Swapped</div>'`, nil)
	mustPollJS(t, ctx, stackHost+`.matches(':popover-open')`, "a row swapped into the stack left its widget closed")
}

func TestToastDismissInASlotKeepsTheStackUp(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := toastPage(t)
	evalJS(t, ctx, `window.__gofastr.toast({title: 'Kept', ttl: 0})`, nil)
	evalJS(t, ctx, `document.querySelector('[data-cui-toast-stack="toasts"]').insertAdjacentHTML('beforeend', '<div id="slot"><div data-hui-toast data-hui-toast-id="swapped" role="status">Swapped</div></div>')`, nil)
	mustPollJS(t, ctx, `!!document.querySelector('#slot [data-hui-toast-id]') && `+stackHost+`.matches(':popover-open')`, "the swapped row was not armed in a raised stack")
	evalJS(t, ctx, `(() => { const row = document.querySelector('#slot [data-hui-toast-id]'); window.__gofastr._dismissToast(row, row.getAttribute('data-hui-toast-id')); })()`, nil)
	mustPollJS(t, ctx, `!document.querySelector('#slot [data-hui-toast-id]')`, "the swapped row was not dismissed")
	settle()
	var open bool
	evalJS(t, ctx, stackHost+`.matches(':popover-open')`, &open)
	fatalIf(t, !open, "dismissing the row in the slot closed the stack while another row remains")
}

func TestToastShowsOverAFullscreenElement(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := toastPage(t)
	evalJS(t, ctx, `(() => { const b = document.createElement('button'); b.id = 'fs'; b.textContent = 'Fullscreen'; b.addEventListener('click', () => document.getElementById('cover').requestFullscreen()); document.body.prepend(b); })()`, nil)
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`fs`)))
	if !pollJS(ctx, `document.fullscreenElement === document.getElementById('cover')`) {
		t.Skip("this browser did not enter fullscreen")
	}
	evalJS(t, ctx, `window.__gofastr.toast({title: 'Saved', ttl: 0})`, nil)
	mustPollJS(t, ctx, `document.querySelectorAll('[data-cui-toast-stack="toasts"] [data-hui-toast-id]').length === 1 && `+stackHost+`.matches(':popover-open')`, "a toast raised over a fullscreen element was held")
}

func TestToastStackTheBrowserWillNotRaiseStillDraws(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := toastPage(t)
	evalJS(t, ctx, `HTMLElement.prototype.showPopover = function () { throw new DOMException('refused', 'InvalidStateError'); }`, nil)
	evalJS(t, ctx, `window.__gofastr.toast({title: 'Saved', ttl: 0})`, nil)
	mustPollJS(t, ctx, `!!document.querySelector('[data-cui-toast-stack="toasts"] [data-hui-toast-id]')`, "the toast was not added")
	var shown string
	evalJS(t, ctx, `(() => { const h = `+stackHost+`; return h.hasAttribute('popover') ? 'kept the popover attribute' : getComputedStyle(h).display === 'none' ? 'not drawn' : 'drawn'; })()`, &shown)
	fatalIf(t, shown != "drawn", "a stack whose showPopover threw is %s, want it drawn in place", shown)
}

func TestMovedToastStackRisesAgain(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := toastPage(t)
	evalJS(t, ctx, `window.__gofastr.toast({title: 'Saved', ttl: 0})`, nil)
	mustPollJS(t, ctx, stackHost+`.matches(':popover-open')`, "the stack did not rise for a toast")
	evalJS(t, ctx, `document.body.append(`+stackHost+`)`, nil)
	mustPollJS(t, ctx, stackHost+`.matches(':popover-open')`, "the moved stack stayed out of the top layer, hidden")
}

func TestToastStackRisesBeforeTheWidgetRuntimeLoads(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := toastPage(t, chromedptest.Send(network.Enable, network.EnableParams{}), chromedptest.Send(network.SetBlockedURLs, network.SetBlockedURLsParams{URLPatterns: []*network.BlockPattern{{URLPattern: "*://*:*/__gofastr/runtime/widgets.js*", Block: true}}}))
	settle()
	var loaded bool
	evalJS(t, ctx, `!!(window.__gofastr.loadedModules || {}).widgets || typeof window.__gofastr.mountWidget === 'function'`, &loaded)
	fatalIf(t, loaded, "widgets.js loaded; the test needs a page without the widget runtime")
	evalJS(t, ctx, `window.__gofastr.toast({title: 'Saved', ttl: 0})`, nil)
	mustPollJS(t, ctx, stackHost+`.matches(':popover-open')`, "a toast shown before the widget runtime loaded left its stack out of the top layer")
}

type tipMode int

const (
	anchoredKit tipMode = iota // the kit's sheet, with anchor positioning
	fallbackKit                // the kit's sheet in a browser without it: the module places
	noKit                      // no sheet at all
)

func (m tipMode) String() string {
	return [...]string{"anchored", "fallback", "no kit sheet"}[m]
}

func noAnchorPositioning() chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		_, err := chromedp.Call(ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: `(() => { const s = CSS.supports.bind(CSS); CSS.supports = (...a) => /anchor|position-area/.test(a.join(':')) ? false : s(...a); })()`})
		return err
	})
}

func tooltipBodyPage(t *testing.T, mode tipMode, body string, w, h int64, pre ...chromedp.Action[chromedp.Void]) context.Context {
	t.Helper()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	head := ""
	switch mode {
	case anchoredKit:
		head = kitHead(t, true)
	case fallbackKit:
		head = kitHead(t, false)
		pre = append(pre, noAnchorPositioning())
	}
	srv := themeTestPageWithHead(t, head, body)
	ctx := moduleTestCtxURL(t, srv.URL, append(pre, emulateFocus(), chromedp.EmulateViewport(w, h))...)
	mustPollJS(t, ctx, moduleLoaded("headless-tooltip"), "headless-tooltip did not load")
	return ctx
}

func waitOpen(t *testing.T, ctx context.Context, id, why string) {
	t.Helper()
	if !pollJS(ctx, `document.getElementById('`+id+`').matches(':popover-open')`) {
		t.Fatal(why)
	}
	settle()
}

func focusID(t *testing.T, ctx context.Context, id string) {
	t.Helper()
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`#`+id)))
}

func side(pop, trigger tipRect) string {
	const slack = 0.5
	switch {
	case pop.Bottom <= trigger.Top+slack:
		return "top"
	case pop.Top >= trigger.Bottom-slack:
		return "bottom"
	case pop.Right <= trigger.Left+slack:
		return "left"
	case pop.Left >= trigger.Right-slack:
		return "right"
	}
	return ""
}

func TestTooltipOpensOnItsPreferredSide(t *testing.T) {
	chromedptest.Parallel(t)
	cases := []struct {
		name      string
		placement ui.TooltipPlacement
		rtl       bool
		want      string
	}{
		{"top", "", false, "top"},
		{"bottom", ui.TooltipBottom, false, "bottom"},
		{"left", ui.TooltipLeft, false, "left"},
		{"right", ui.TooltipRight, false, "right"},
		{"left in a right-to-left subtree", ui.TooltipLeft, true, "right"},
		{"right in a right-to-left subtree", ui.TooltipRight, true, "left"},
	}
	for _, mode := range []tipMode{anchoredKit, fallbackKit} {
		for _, c := range cases {
			t.Run(mode.String()+"/"+c.name, func(t *testing.T) {
				dir := ""
				if c.rtl {
					dir = ` dir="rtl"`
				}
				tip := ui.Tooltip(ui.TooltipConfig{Text: "Opens the settings", ID: "tip", Placement: c.placement},
					render.HTML(`<button id="trigger" type="button">Settings</button>`))
				ctx := tooltipBodyPage(t, mode, `<div`+dir+` style="padding: 220px 0; text-align: center">`+string(tip)+`</div>`, 900, 600)
				hoverID(t, ctx, "trigger")
				waitOpen(t, ctx, "tip", "hover did not open the pop")
				pop, trigger := rectOf(t, ctx, "tip"), rectOf(t, ctx, "trigger")
				if got := side(pop, trigger); got != c.want {
					t.Fatalf("the pop %+v is on side %q of the trigger %+v, want %q", pop, got, trigger, c.want)
				}
			})
		}
	}
}

func TestTooltipLeavesItsTriggerUncoveredOnANarrowScreen(t *testing.T) {
	chromedptest.Parallel(t)
	for _, mode := range []tipMode{anchoredKit, fallbackKit} {
		t.Run(mode.String(), func(t *testing.T) {
			tip := ui.Tooltip(ui.TooltipConfig{Text: "Opens the settings for this workspace", ID: "tip", Placement: ui.TooltipRight},
				render.HTML(`<button id="trigger" type="button">Settings</button>`))
			ctx := tooltipBodyPage(t, mode, `<div style="padding: 200px 0; text-align: center">`+string(tip)+`</div>`, 320, 500)
			hoverID(t, ctx, "trigger")
			waitOpen(t, ctx, "tip", "hover did not open the pop")
			pop, trigger := rectOf(t, ctx, "tip"), rectOf(t, ctx, "trigger")
			fatalIf(t, side(pop, trigger) == "", "the pop %+v covers its trigger %+v", pop, trigger)
		})
	}
}

func TestTooltipDismissalHoldsWhileEitherStays(t *testing.T) {
	chromedptest.Parallel(t)
	open := func(t *testing.T) context.Context {
		ctx := tooltipPage(t, true)
		mustPollJS(t, ctx, moduleLoaded("headless-tooltip"), "headless-tooltip did not load")
		hoverID(t, ctx, "trigger")
		focusID(t, ctx, "trigger")
		waitOpen(t, ctx, "tip", "hover and focus did not open the pop")
		pressEscape(t, ctx)
		settle()
		fatalIf(t, tipOpen(ctx, "tip"), "Escape did not close the pop")
		return ctx
	}
	t.Run("the pointer leaves and comes back", func(t *testing.T) {
		ctx := open(t)
		movePointer(t, ctx, 880, 580)
		settle()
		hoverID(t, ctx, "trigger")
		settle()
		fatalIf(t, tipOpen(ctx, "tip"), "the dismissed pop came back with the pointer while focus never left")
	})
	t.Run("focus leaves and comes back", func(t *testing.T) {
		ctx := open(t)
		focusID(t, ctx, "elsewhere")
		settle()
		focusID(t, ctx, "trigger")
		settle()
		fatalIf(t, tipOpen(ctx, "tip"), "the dismissed pop came back with focus while the pointer never left")
	})
}

func TestTooltipOneOpenAtATime(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := tooltipPage(t, true)
	evalJS(t, ctx, cloneTooltip, nil)
	mustPollJS(t, ctx, moduleLoaded("headless-tooltip"), "headless-tooltip did not load")
	focusID(t, ctx, "trigger")
	waitOpen(t, ctx, "tip", "focus did not open the first pop")
	hoverID(t, ctx, "trigger2")
	waitOpen(t, ctx, "tip2", "hover did not open the second pop")
	fatalIf(t, tipOpen(ctx, "tip"), "the first pop stayed open when the second opened")
}

func TestTooltipHoverOutlastsFocus(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := tooltipPage(t, true)
	mustPollJS(t, ctx, moduleLoaded("headless-tooltip"), "headless-tooltip did not load")
	hoverID(t, ctx, "trigger")
	focusID(t, ctx, "trigger")
	waitOpen(t, ctx, "tip", "hover and focus did not open the pop")
	focusID(t, ctx, "elsewhere")
	settle()
	fatalIf(t, !tipOpen(ctx, "tip"), "the pop closed when focus left while the pointer stayed on the trigger")
}

func TestTooltipFallbackFollowsScrollAndStaysOnScreen(t *testing.T) {
	chromedptest.Parallel(t)
	t.Run("scroll", func(t *testing.T) {
		tip := ui.Tooltip(ui.TooltipConfig{Text: "Saves the draft", ID: "tip"}, render.HTML(`<button id="trigger" type="button">Save</button>`))
		ctx := tooltipBodyPage(t, fallbackKit, `<div style="height: 2000px; padding-top: 300px; text-align: center">`+string(tip)+`</div>`, 900, 600)
		focusID(t, ctx, "trigger")
		waitOpen(t, ctx, "tip", "focus did not open the pop")
		before, trigger := rectOf(t, ctx, "tip"), rectOf(t, ctx, "trigger")
		evalJS(t, ctx, `window.scrollBy(0, 80)`, nil)
		settle()
		after, moved := rectOf(t, ctx, "tip"), rectOf(t, ctx, "trigger")
		fatalIf(t, math.Abs((moved.Top-trigger.Top)+80) > 1, "the trigger moved from %v to %v, want 80px up: the page did not scroll", trigger.Top, moved.Top)
		if gap := (after.Top - moved.Top) - (before.Top - trigger.Top); math.Abs(gap) > 1 {
			t.Fatalf("the pop drifted %vpx from its trigger on scroll", gap)
		}
	})
	t.Run("edge", func(t *testing.T) {
		tip := ui.Tooltip(ui.TooltipConfig{Text: "A long description of what this control does", ID: "tip"}, render.HTML(`<button id="trigger" type="button">?</button>`))
		ctx := tooltipBodyPage(t, fallbackKit, `<div style="padding: 200px 2px 0 0; text-align: right">`+string(tip)+`</div>`, 600, 500)
		hoverID(t, ctx, "trigger")
		waitOpen(t, ctx, "tip", "hover did not open the pop")
		pop := rectOf(t, ctx, "tip")
		var vw float64
		evalJS(t, ctx, `document.documentElement.clientWidth`, &vw)
		fatalIf(t, pop.Right > vw-8+0.5 || pop.Left < 8-0.5, "the pop %+v leaves the 8px edge of a %vpx viewport", pop, vw)
	})
}

func TestTooltipFallbackHidesWithItsClippedTrigger(t *testing.T) {
	chromedptest.Parallel(t)
	tip := ui.Tooltip(ui.TooltipConfig{Text: "Saves the draft", ID: "tip"}, render.HTML(`<button id="trigger" type="button">Save</button>`))
	ctx := tooltipBodyPage(t, fallbackKit, `<div id="box" style="overflow: auto; height: 120px; width: 300px; margin: 300px 0 0 200px"><div style="height: 400px; padding-top: 40px">`+string(tip)+`</div></div>`, 900, 700)
	focusID(t, ctx, "trigger")
	waitOpen(t, ctx, "tip", "focus did not open the pop")
	evalJS(t, ctx, `document.getElementById('box').scrollTop = 200`, nil)
	settle()
	var visible bool
	evalJS(t, ctx, `getComputedStyle(document.getElementById('tip')).visibility === 'visible'`, &visible)
	fatalIf(t, visible, "the pop is still drawn for a trigger its box has scrolled out of view")
}

func TestTooltipStaysAfterATap(t *testing.T) {
	chromedptest.Parallel(t)
	tip := ui.Tooltip(ui.TooltipConfig{Text: "Ada Lovelace", ID: "tip"},
		render.HTML(`<span id="trigger" style="display: inline-block; width: 40px; height: 40px; background: #888; border-radius: 50%"></span>`))
	ctx := tooltipBodyPage(t, anchoredKit, `<div style="padding: 150px 200px">`+string(tip)+`</div>`, 600, 500)
	tap := func(x, y float64) {
		t.Helper()
		chromedptest.MustDo(t, ctx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			if err := chromedp.Do(ctx, chromedptest.Send(input.DispatchTouchEvent, input.DispatchTouchEventParams{Type: input.DispatchTouchEventTypeTouchStart, TouchPoints: []*input.TouchPoint{{X: x, Y: y}}})); err != nil {
				return err
			}
			return chromedp.Do(ctx, chromedptest.Send(input.DispatchTouchEvent, input.DispatchTouchEventParams{Type: input.DispatchTouchEventTypeTouchEnd, TouchPoints: []*input.TouchPoint{}}))
		}))
	}
	r := rectOf(t, ctx, "trigger")
	tap((r.Left+r.Right)/2, (r.Top+r.Bottom)/2)
	time.Sleep(600 * time.Millisecond)
	fatalIf(t, !tipOpen(ctx, "tip"), "the pop did not stay open after a tap on its trigger")
	tap(20, 480)
	settle()
	fatalIf(t, tipOpen(ctx, "tip"), "the pop stayed open after a tap elsewhere")
}

func TestTooltipClickOnThePopStaysOnThePop(t *testing.T) {
	chromedptest.Parallel(t)
	tip := ui.Tooltip(ui.TooltipConfig{Text: "Explains the option", ID: "tip", Placement: ui.TooltipBottom},
		render.HTML(`<span id="trigger" tabindex="0">Remember me</span>`))
	ctx := tooltipBodyPage(t, anchoredKit, `<label style="display: block; padding: 150px 200px"><input type="checkbox" id="box"> `+string(tip)+`</label>`, 900, 600)
	hoverID(t, ctx, "trigger")
	waitOpen(t, ctx, "tip", "hover did not open the pop")
	pop := rectOf(t, ctx, "tip")
	x, y := (pop.Left+pop.Right)/2, (pop.Top+pop.Bottom)/2
	movePointer(t, ctx, x, y)
	chromedptest.MustDo(t, ctx, chromedp.MouseClickXY(x, y))
	settle()
	var checked bool
	evalJS(t, ctx, `document.getElementById('box').checked`, &checked)
	fatalIf(t, checked, "a click on the pop toggled the checkbox of the label it sits in")
}

func TestTooltipNestedLetsGoOfTheOuter(t *testing.T) {
	chromedptest.Parallel(t)
	inner := ui.Tooltip(ui.TooltipConfig{Text: "Inner help", ID: "inner", Placement: ui.TooltipBottom},
		render.HTML(`<button id="inner-trigger" type="button">Inner</button>`))
	outer := ui.Tooltip(ui.TooltipConfig{Text: "Outer help", ID: "outer"},
		render.HTML(`<span id="outer-trigger" tabindex="0" style="display: inline-block; padding: 20px; background: #eee">Outer `+string(inner)+`</span>`))
	ctx := tooltipBodyPage(t, anchoredKit, `<div style="padding: 150px 200px">`+string(outer)+`</div><button id="elsewhere" type="button" style="margin: 200px">Elsewhere</button>`, 1000, 700)
	o := rectOf(t, ctx, "outer-trigger")
	movePointer(t, ctx, o.Left+4, o.Top+4)
	settle()
	hoverID(t, ctx, "inner-trigger")
	settle()
	movePointer(t, ctx, 990, 690)
	settle()
	focusID(t, ctx, "outer-trigger")
	waitOpen(t, ctx, "outer", "focus did not open the outer pop")
	focusID(t, ctx, "elsewhere")
	settle()
	fatalIf(t, tipOpen(ctx, "outer"), "the outer pop stayed open with focus and the pointer both elsewhere")
}

func TestTooltipLeavesAnEscapeAlreadyTaken(t *testing.T) {
	chromedptest.Parallel(t)
	taker := chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		_, err := chromedp.Call(ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: `document.addEventListener('keydown', (e) => { if (e.key === 'Escape' && window.__takeEscape) e.preventDefault(); }, true)`})
		return err
	})
	ctx := tooltipPage(t, true, taker)
	mustPollJS(t, ctx, moduleLoaded("headless-tooltip"), "headless-tooltip did not load")
	hoverID(t, ctx, "trigger")
	waitOpen(t, ctx, "tip", "hover did not open the pop")
	evalJS(t, ctx, `window.__takeEscape = true`, nil)
	pressEscape(t, ctx)
	settle()
	fatalIf(t, !tipOpen(ctx, "tip"), "the pop closed on an Escape another handler had already taken")
}

func TestHeadlessTooltipWithoutTheKitSheetSitsBesideItsTrigger(t *testing.T) {
	chromedptest.Parallel(t)
	tip := headless.Tooltip(headless.TooltipProps{Text: "Saves the draft", ID: "tip", Trigger: render.HTML(`<button id="trigger" type="button">Save</button>`)}, nil)
	ctx := tooltipBodyPage(t, noKit, `<div style="padding: 40px">`+string(tip)+`</div>`, 900, 600)
	hoverID(t, ctx, "trigger")
	waitOpen(t, ctx, "tip", "hover did not open the pop")
	pop, trigger := rectOf(t, ctx, "tip"), rectOf(t, ctx, "trigger")
	if s := side(pop, trigger); s != "top" && s != "bottom" {
		t.Fatalf("the pop %+v is not above or below its trigger %+v", pop, trigger)
	}
	if mid := (pop.Left + pop.Right) / 2; mid < trigger.Left || mid > trigger.Right {
		t.Fatalf("the pop's centre %v is not over its trigger (%v..%v)", mid, trigger.Left, trigger.Right)
	}
}

func TestTooltipClickOnThePopGetsItOutOfTheWay(t *testing.T) {
	chromedptest.Parallel(t)
	row := func(n string) string {
		tip := ui.Tooltip(ui.TooltipConfig{Text: "Edits this row and everything in it", ID: "tip" + n},
			render.HTML(`<button id="edit`+n+`" type="button" onclick="window.__clicks`+n+` = (window.__clicks`+n+` || 0) + 1">Edit</button>`))
		return `<div style="height: 32px; display: flex; align-items: center">` + string(tip) + `</div>`
	}
	ctx := tooltipBodyPage(t, anchoredKit, `<div style="padding: 150px 300px">`+row("1")+row("2")+`</div>`, 900, 600)
	hoverID(t, ctx, "edit2")
	waitOpen(t, ctx, "tip2", "hover did not open the second row's pop")
	target, pop := rectOf(t, ctx, "edit1"), rectOf(t, ctx, "tip2")
	x, y := (target.Left+target.Right)/2, (target.Top+target.Bottom)/2
	fatalIf(t, x < pop.Left || x > pop.Right || y < pop.Top || y > pop.Bottom, "the second row's pop %+v does not cover the first row's button %+v, so the test proves nothing", pop, target)
	movePointer(t, ctx, x, y)
	settle()
	fatalIf(t, !tipOpen(ctx, "tip2"), "the pop closed when the pointer moved onto it")
	chromedptest.MustDo(t, ctx, chromedp.MouseClickXY(x, y))
	settle()
	fatalIf(t, tipOpen(ctx, "tip2"), "a click on the pop left it open over the control beneath")
	chromedptest.MustDo(t, ctx, chromedp.MouseClickXY(x, y))
	settle()
	var clicks int
	evalJS(t, ctx, `window.__clicks1 || 0`, &clicks)
	fatalIf(t, clicks != 1, "the first row's button got %d clicks after the pop was clicked away, want 1", clicks)
}

func TestTooltipKeepsAnEdgeInForcedColours(t *testing.T) {
	chromedptest.Parallel(t)
	forced := chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "forced-colors", Value: "active"}}})
	tip := ui.Tooltip(ui.TooltipConfig{Text: "Saves the draft", ID: "tip"}, render.HTML(`<button id="trigger" type="button">Save</button>`))
	ctx := tooltipBodyPage(t, anchoredKit, `<div style="padding: 200px; text-align: center">`+string(tip)+`</div>`, 900, 600, forced)
	hoverID(t, ctx, "trigger")
	waitOpen(t, ctx, "tip", "hover did not open the pop")
	var edge bool
	evalJS(t, ctx, `(() => { const s = getComputedStyle(document.getElementById('tip')); return s.borderTopStyle !== 'none' && parseFloat(s.borderTopWidth) >= 1; })()`, &edge)
	fatalIf(t, !edge, "the open pop has no border under forced colours")
}

func TestTooltipLongTextWrapsOnAPhone(t *testing.T) {
	chromedptest.Parallel(t)
	for _, mode := range []tipMode{anchoredKit, fallbackKit} {
		t.Run(mode.String(), func(t *testing.T) {
			tip := ui.Tooltip(ui.TooltipConfig{Text: "Saves the draft to your workspace without closing the editor, so you can keep writing", ID: "tip"},
				render.HTML(`<button id="trigger" type="button">Save</button>`))
			ctx := tooltipBodyPage(t, mode, `<div style="padding: 200px 0; text-align: center">`+string(tip)+`</div>`, 375, 600)
			hoverID(t, ctx, "trigger")
			waitOpen(t, ctx, "tip", "hover did not open the pop")
			pop := rectOf(t, ctx, "tip")
			var spill bool
			evalJS(t, ctx, `(() => { const e = document.getElementById('tip'); return e.scrollWidth > e.clientWidth + 1; })()`, &spill)
			fatalIf(t, spill || pop.Left < 0 || pop.Right > 375, "the pop %+v spills its text (%v) or leaves a 375px screen", pop, spill)
		})
	}
}

func TestTooltipEscapePassesWhenItsPopIsAlreadyHidden(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := tooltipPage(t, true)
	mustPollJS(t, ctx, moduleLoaded("headless-tooltip"), "headless-tooltip did not load")
	hoverID(t, ctx, "trigger")
	waitOpen(t, ctx, "tip", "hover did not open the pop")
	evalJS(t, ctx, `window.__escSeen = 0; document.addEventListener('keydown', e => { if (e.key === 'Escape') window.__escSeen++; }); document.getElementById('tip').hidePopover()`, nil)
	pressEscape(t, ctx)
	var seen int
	evalJS(t, ctx, `window.__escSeen`, &seen)
	fatalIf(t, seen != 1, "after other code hid the pop, the page saw %d Escape presses, want 1", seen)
}

func TestTooltipFocusedOneComesBackAfterAHover(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := tooltipPage(t, true)
	evalJS(t, ctx, cloneTooltip, nil)
	mustPollJS(t, ctx, moduleLoaded("headless-tooltip"), "headless-tooltip did not load")
	focusID(t, ctx, "trigger")
	waitOpen(t, ctx, "tip", "focus did not open the first pop")
	hoverID(t, ctx, "trigger2")
	waitOpen(t, ctx, "tip2", "hover did not open the second pop")
	movePointer(t, ctx, 880, 580)
	settle()
	fatalIf(t, tipOpen(ctx, "tip2") || !tipOpen(ctx, "tip"), "after the pointer left: hovered pop open %v, focused pop open %v; want closed and open", tipOpen(ctx, "tip2"), tipOpen(ctx, "tip"))
}

func TestTooltipGapFollowsTheSpacingToken(t *testing.T) {
	chromedptest.Parallel(t)
	for _, mode := range []tipMode{anchoredKit, fallbackKit} {
		t.Run(mode.String(), func(t *testing.T) {
			tip := ui.Tooltip(ui.TooltipConfig{Text: "Saves the draft", ID: "tip", Placement: ui.TooltipBottom},
				render.HTML(`<button id="trigger" type="button">Save</button>`))
			ctx := tooltipBodyPage(t, mode, `<style>:root { --spacing-sm: 10px; }</style><div style="padding: 200px 0; text-align: center">`+string(tip)+`</div>`, 900, 600)
			hoverID(t, ctx, "trigger")
			waitOpen(t, ctx, "tip", "hover did not open the pop")
			pop, trigger := rectOf(t, ctx, "tip"), rectOf(t, ctx, "trigger")
			if gap := pop.Top - trigger.Bottom; math.Abs(gap-15) > 1 {
				t.Fatalf("the pop sits %vpx below its trigger, want 15 (1.5 × a 10px --spacing-sm)", gap)
			}
		})
	}
}

func TestTooltipFallbackClipsOnlyOnTheAxisABoxClips(t *testing.T) {
	chromedptest.Parallel(t)
	tip := ui.Tooltip(ui.TooltipConfig{Text: "Saves the draft", ID: "tip"}, render.HTML(`<button id="trigger" type="button">Save</button>`))
	ctx := tooltipBodyPage(t, fallbackKit, `<div style="overflow-x: clip; overflow-y: visible; height: 40px; width: 300px; margin: 150px 0 0 200px"><div style="padding-top: 80px">`+string(tip)+`</div></div>`, 900, 700)
	focusID(t, ctx, "trigger")
	waitOpen(t, ctx, "tip", "focus did not open the pop")
	var visible bool
	evalJS(t, ctx, `getComputedStyle(document.getElementById('tip')).visibility === 'visible'`, &visible)
	fatalIf(t, !visible, "the pop was hidden for a trigger below a box that clips only horizontally")
}

func TestTooltipFallbackHidesInAnEmptyClippingBox(t *testing.T) {
	chromedptest.Parallel(t)
	tip := ui.Tooltip(ui.TooltipConfig{Text: "Saves the draft", ID: "tip"}, render.HTML(`<button id="trigger" type="button">Save</button>`))
	ctx := tooltipBodyPage(t, fallbackKit, `<div id="box" style="overflow: hidden; height: 0; width: 300px; margin: 150px 0 0 200px"><div style="transform: translateY(-10px)">`+string(tip)+`</div></div>`, 900, 700)
	focusID(t, ctx, "trigger")
	waitOpen(t, ctx, "tip", "focus did not open the pop")
	var straddles bool
	evalJS(t, ctx, `(() => { const r = document.getElementById('trigger').getBoundingClientRect(), c = document.getElementById('box').getBoundingClientRect(); return r.top < c.top && r.bottom > c.top; })()`, &straddles)
	fatalIf(t, !straddles, "the test needs the trigger straddling the empty box")
	settle()
	var visible bool
	evalJS(t, ctx, `getComputedStyle(document.getElementById('tip')).visibility === 'visible'`, &visible)
	fatalIf(t, visible, "the pop is drawn though its trigger's clipping box shows none of it")
}

func TestTooltipNestedHoverReachesTheOuter(t *testing.T) {
	chromedptest.Parallel(t)
	inner := ui.Tooltip(ui.TooltipConfig{Text: "Inner help", ID: "inner", Placement: ui.TooltipBottom},
		render.HTML(`<button id="inner-trigger" type="button">Inner</button>`))
	outer := ui.Tooltip(ui.TooltipConfig{Text: "Outer help", ID: "outer"},
		render.HTML(`<span id="outer-trigger" tabindex="0" style="display: inline-block; padding: 20px; background: #eee">Outer `+string(inner)+`</span>`))
	ctx := tooltipBodyPage(t, anchoredKit, `<div style="padding: 150px 200px">`+string(outer)+`</div><button id="elsewhere" type="button" style="margin: 200px">Elsewhere</button>`, 1000, 700)
	movePointer(t, ctx, 990, 690)
	hoverID(t, ctx, "inner-trigger")
	waitOpen(t, ctx, "inner", "hover did not open the inner pop")
	focusID(t, ctx, "outer-trigger")
	waitOpen(t, ctx, "outer", "focus did not open the outer pop")
	focusID(t, ctx, "elsewhere")
	settle()
	fatalIf(t, !tipOpen(ctx, "outer"), "the outer pop closed when focus left while the pointer stayed inside its wrapper")
}

func tooltipPage(t *testing.T, anchorPositioning bool, pre ...chromedp.Action[chromedp.Void]) context.Context {
	t.Helper()
	url := tooltipServer(t, anchorPositioning, nil)
	return moduleTestCtxURL(t, url, append(pre, emulateFocus(), chromedp.EmulateViewport(900, 600))...)
}

func tooltipServer(t *testing.T, anchorPositioning bool, extra func(mux *http.ServeMux)) string {
	t.Helper()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	tip := ui.Tooltip(ui.TooltipConfig{Text: "Saves the draft without closing it", ID: "tip"},
		render.HTML(`<button id="trigger" type="button"><span id="trigger-label">Save</span></button>`))
	inDialog := ui.Tooltip(ui.TooltipConfig{Text: "Inside the dialog", ID: "tip-dialog"}, render.HTML(`<button id="dialog-trigger" type="button">Help</button>`))
	body := `<div id="clip" style="overflow: hidden; width: 220px; height: 36px; margin: 4px 120px">` + string(tip) + `</div>` +
		`<button id="elsewhere" type="button" style="margin: 300px 0 0 20px">Elsewhere</button>` +
		`<dialog id="dlg"><p>A dialog</p>` + string(inDialog) + `</dialog>`
	var adds []func(mux *http.ServeMux)
	if extra != nil {
		adds = append(adds, extra)
	}
	return themeTestPageWithHead(t, kitHead(t, anchorPositioning), body, adds...).URL
}

type tipRect struct {
	Top, Bottom, Left, Right float64
}

func rectOf(t *testing.T, ctx context.Context, id string) tipRect {
	t.Helper()
	var r tipRect
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(() => { const r = document.getElementById('`+id+`').getBoundingClientRect(); return {Top: r.top, Bottom: r.bottom, Left: r.left, Right: r.right}; })()`, &r))
	return r
}

func movePointer(t *testing.T, ctx context.Context, x, y float64) {
	t.Helper()
	chromedptest.MustDo(t, ctx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		return chromedp.Do(ctx, chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseMoved, X: x, Y: y}))
	}))
}

func hoverID(t *testing.T, ctx context.Context, id string) {
	t.Helper()
	r := rectOf(t, ctx, id)
	movePointer(t, ctx, (r.Left+r.Right)/2, (r.Top+r.Bottom)/2)
}

func tipOpen(ctx context.Context, id string) bool {
	var open bool
	_ = chromedp.Do(ctx, chromedptest.EvalInto(`document.getElementById('`+id+`').matches(':popover-open')`, &open))
	return open
}

func pressEscape(t *testing.T, ctx context.Context) {
	t.Helper()
	chromedptest.MustDo(t, ctx, chromedp.KeyEvent("\x1b"))
}

func settle() { time.Sleep(400 * time.Millisecond) }

// holdTimers stops the timers the page sets from now on, until
// window.__releaseTimers(), and returns a reader of the delays still due.
func holdTimers(t *testing.T, ctx context.Context) func() []float64 {
	t.Helper()
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		const set = window.setTimeout, clear = window.clearTimeout, held = new Map();
		let id = 0;
		window.setTimeout = (fn, ms, ...args) => { held.set(--id, { fn, ms, args }); return id; };
		window.clearTimeout = (n) => { if (!held.delete(n)) clear(n); };
		window.__heldTimers = () => Array.from(held.values(), (h) => h.ms);
		window.__releaseTimers = () => {
			window.setTimeout = set;
			for (const [n, h] of held) set(() => { if (held.delete(n)) h.fn(...h.args); }, h.ms);
		};
	})()`))
	return func() []float64 { return evalInto[[]float64](t, ctx, `window.__heldTimers()`) }
}

func TestTooltipRisesIntoTheTopLayerOutOfAClippingBox(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := tooltipPage(t, true)
	mustPollJS(t, ctx, moduleLoaded("headless-tooltip"), "headless-tooltip did not load")
	hoverID(t, ctx, "trigger")
	mustPollJS(t, ctx, `document.getElementById('tip').matches(':popover-open')`, "hovering the trigger did not open the pop as a popover")
	pop, trigger, clip := rectOf(t, ctx, "tip"), rectOf(t, ctx, "trigger"), rectOf(t, ctx, "clip")
	mustTrue(t, pop.Top >= trigger.Bottom-1, "the pop's top %v is above the trigger's bottom %v: with no room above it should flip below", pop.Top, trigger.Bottom)
	if mid := (pop.Left + pop.Right) / 2; mid < trigger.Left || mid > trigger.Right {
		t.Errorf("pop centre %v is not over the trigger (%v..%v)", mid, trigger.Left, trigger.Right)
	}
	fatalIf(t, pop.Bottom <= clip.Bottom, "the pop (bottom %v) does not reach past the clipping box (bottom %v), so the test proves nothing", pop.Bottom, clip.Bottom)
	hit := evalStr(t, ctx, `(() => { const r = document.getElementById('tip').getBoundingClientRect(); const el = document.elementFromPoint((r.left + r.right) / 2, r.bottom - 2); return el ? el.id : ''; })()`)
	fatalIf(t, hit != "tip", "the part of the pop past the clipping box is not drawn (hit %q): it is not in the top layer", hit)
}

func TestTooltipCanBeHoveredAndClosesWhenThePointerLeaves(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := tooltipPage(t, true)
	mustPollJS(t, ctx, moduleLoaded("headless-tooltip"), "headless-tooltip did not load")
	hoverID(t, ctx, "trigger")
	mustPollJS(t, ctx, `document.getElementById('tip').matches(':popover-open')`, "hover did not open the pop")
	trigger, pop := rectOf(t, ctx, "trigger"), rectOf(t, ctx, "tip")
	held := holdTimers(t, ctx)
	movePointer(t, ctx, (trigger.Left+trigger.Right)/2, (trigger.Bottom+pop.Top)/2)
	closing := held()
	fatalIf(t, len(closing) != 1, "the pointer in the gap set timers %v, want the one that closes the pop", closing)
	fatalIf(t, closing[0] < 100, "the pop closes %vms after the pointer enters the gap, too soon to cross it", closing[0])
	movePointer(t, ctx, (pop.Left+pop.Right)/2, (pop.Top+pop.Bottom)/2)
	fatalIf(t, len(held()) != 0, "the pointer reached the pop and timers %v are still due to close it", held())
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__releaseTimers()`))
	settle()
	fatalIf(t, !tipOpen(ctx, "tip"), "the pop closed while the pointer was over it")
	movePointer(t, ctx, 880, 580)
	settle()
	fatalIf(t, tipOpen(ctx, "tip"), "the pop stayed open after the pointer left the trigger and the pop")
}

func TestTooltipEscapeDismissesWithoutMovingThePointer(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := tooltipPage(t, true)
	mustPollJS(t, ctx, moduleLoaded("headless-tooltip"), "headless-tooltip did not load")
	hoverID(t, ctx, "trigger")
	mustPollJS(t, ctx, `document.getElementById('tip').matches(':popover-open')`, "hover did not open the pop")
	pressEscape(t, ctx)
	settle()
	fatalIf(t, tipOpen(ctx, "tip"), "Escape did not close the pop")
	r, label := rectOf(t, ctx, "trigger"), rectOf(t, ctx, "trigger-label")
	fatalIf(t, label.Left-r.Left < 2, "the trigger (%v..%v) has no padding beside its label (%v..%v) to move onto", r.Left, r.Right, label.Left, label.Right)
	movePointer(t, ctx, r.Left+1, (r.Top+r.Bottom)/2)
	movePointer(t, ctx, (label.Left+label.Right)/2, (label.Top+label.Bottom)/2)
	settle()
	fatalIf(t, tipOpen(ctx, "tip"), "the dismissed pop came back while the pointer stayed on the trigger")
	shown := evalBool(t, ctx, `getComputedStyle(document.getElementById('tip')).display !== 'none'`)
	fatalIf(t, shown, "the dismissed pop is still drawn while the pointer rests on the trigger")
	movePointer(t, ctx, 880, 580)
	settle()
	hoverID(t, ctx, "trigger")
	mustPollJS(t, ctx, `document.getElementById('tip').matches(':popover-open')`, "the pop did not open again after the pointer left and came back")
}

func TestTooltipFollowsFocus(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := tooltipPage(t, true)
	mustPollJS(t, ctx, moduleLoaded("headless-tooltip"), "headless-tooltip did not load")
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`#trigger`)))
	mustPollJS(t, ctx, `document.getElementById('tip').matches(':popover-open')`, "focusing the trigger did not open the pop")
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`#elsewhere`)))
	settle()
	fatalIf(t, tipOpen(ctx, "tip"), "moving focus away did not close the pop")
}

func TestTooltipEscapeLeavesTheDialogOpen(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := tooltipPage(t, true)
	mustExecJS(t, ctx, `document.getElementById('dlg').showModal()`)
	mustPollJS(t, ctx, moduleLoaded("headless-tooltip"), "headless-tooltip did not load")
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`#dialog-trigger`)))
	mustPollJS(t, ctx, `document.getElementById('tip-dialog').matches(':popover-open')`, "focus inside the dialog did not open its tooltip")
	pressEscape(t, ctx)
	settle()
	dialogOpen := evalBool(t, ctx, `document.getElementById('dlg').open`)
	fatalIf(t, tipOpen(ctx, "tip-dialog") || !dialogOpen, "after one Escape: tooltip open %v, dialog open %v; want closed and open", tipOpen(ctx, "tip-dialog"), dialogOpen)
	pressEscape(t, ctx)
	settle()
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.getElementById('dlg').open`, &dialogOpen))
	fatalIf(t, dialogOpen, "the second Escape did not reach the dialog")
}

func TestTooltipPlacesItselfWithoutAnchorPositioning(t *testing.T) {
	chromedptest.Parallel(t)
	noAnchor := chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		_, err := chromedp.Call(ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: `(() => { const s = CSS.supports.bind(CSS); CSS.supports = (...a) => /anchor|position-area/.test(a.join(':')) ? false : s(...a); })()`})
		return err
	})
	ctx := tooltipPage(t, false, noAnchor)
	mustPollJS(t, ctx, moduleLoaded("headless-tooltip"), "headless-tooltip did not load")
	hoverID(t, ctx, "trigger")
	mustPollJS(t, ctx, `document.getElementById('tip').matches(':popover-open')`, "hover did not open the pop")
	placed := evalStr(t, ctx, `document.getElementById('tip').style.top`)
	fatalIf(t, placed == "", "the module did not place the pop when anchor positioning is absent")
	pop, trigger := rectOf(t, ctx, "tip"), rectOf(t, ctx, "trigger")
	fatalIf(t, pop.Top < trigger.Bottom-1 || pop.Top > trigger.Bottom+24, "pop top %v, trigger bottom %v: want the pop just below the trigger", pop.Top, trigger.Bottom)
	if mid := (pop.Left + pop.Right) / 2; mid < trigger.Left || mid > trigger.Right {
		t.Fatalf("pop centre %v is not over the trigger (%v..%v)", mid, trigger.Left, trigger.Right)
	}
}

func TestTooltipEscapeIsConsumed(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := tooltipPage(t, true)
	mustPollJS(t, ctx, moduleLoaded("headless-tooltip"), "headless-tooltip did not load")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__escSeen = 0; document.addEventListener('keydown', e => { if (e.key === 'Escape') window.__escSeen++; }); document.addEventListener('keydown', e => { if (e.key === 'Escape') window.__escSeen++; }, true)`))
	hoverID(t, ctx, "trigger")
	mustPollJS(t, ctx, `document.getElementById('tip').matches(':popover-open')`, "hover did not open the pop")
	pressEscape(t, ctx)
	settle()
	seen := evalInto[int](t, ctx, `window.__escSeen`)
	fatalIf(t, seen != 0, "the page saw %d Escape presses that closed a tooltip", seen)
	pressEscape(t, ctx)
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.__escSeen`, &seen))
	fatalIf(t, seen != 2, "with no tooltip open, the page's two listeners saw %d Escape presses, want 2", seen)
}

func TestTooltipFocusAndDismissalOutlastThePointer(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := tooltipPage(t, true)
	mustPollJS(t, ctx, moduleLoaded("headless-tooltip"), "headless-tooltip did not load")
	hoverID(t, ctx, "trigger")
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`#trigger`)))
	mustPollJS(t, ctx, `document.getElementById('tip').matches(':popover-open')`, "hover and focus did not open the pop")
	movePointer(t, ctx, 880, 580)
	settle()
	fatalIf(t, !tipOpen(ctx, "tip"), "the pop closed when the pointer left while focus stayed on the trigger")
	pressEscape(t, ctx)
	settle()
	hoverID(t, ctx, "trigger")
	settle()
	fatalIf(t, tipOpen(ctx, "tip"), "the pop dismissed by Escape came back on hover while focus stayed on the trigger")
}

const cloneTooltip = `		(() => { const c = document.querySelector('#clip [data-hui-tooltip]').cloneNode(true); c.querySelector('#trigger').id = 'trigger2'; c.querySelector('#tip').id = 'tip2'; const box = document.createElement('div');
		box.style.cssText = 'position: fixed; left: 420px; top: 220px'; box.append(c); document.body.append(box); })()`

func gateModule(requested, release chan struct{}) func(mux *http.ServeMux) {
	return func(mux *http.ServeMux) {
		mux.HandleFunc("/__gofastr/runtime/headless-tooltip.js", func(w http.ResponseWriter, r *http.Request) {
			close(requested)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			case <-time.After(15 * time.Second):
			}
			src, ok := runtime.Module("headless-tooltip")
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/javascript")
			w.Write([]byte(src))
		})
	}
}

func TestTooltipOpensForATriggerUsedBeforeTheModuleLoads(t *testing.T) {
	chromedptest.Parallel(t)
	for _, how := range []string{"focus", "hover", "focus and hover", "focus here, hover there"} {
		t.Run(how, func(t *testing.T) { tooltipOpensForEarlyTrigger(t, how) })
	}
}

func tooltipOpensForEarlyTrigger(t *testing.T, how string) {
	requested, release := make(chan struct{}), make(chan struct{})
	url := tooltipServer(t, true, gateModule(requested, release))
	ctx := chromedptest.Context(t)
	chromedptest.MustDo(t, ctx, emulateFocus(), chromedp.EmulateViewport(900, 600),
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			_, err := chromedp.Call(ctx, page.Navigate, page.NavigateParams{URL: url})
			return err
		}),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
	)
	select {
	case <-requested:
	case <-time.After(10 * time.Second):
		t.Fatal("the page never asked for headless-tooltip")
	}
	if how == "focus here, hover there" {
		mustExecJS(t, ctx, cloneTooltip)
		hoverID(t, ctx, "trigger2")
	} else if how != "focus" {
		hoverID(t, ctx, "trigger")
	}
	if how != "hover" {
		chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`#trigger`)))
	}
	fatalIf(t, tipOpen(ctx, "tip"), "the pop is a popover before the module loaded, so the test proves nothing")
	close(release)
	mustPollJS(t, ctx, moduleLoaded("headless-tooltip"), "headless-tooltip did not load")
	if !pollJS(ctx, `document.getElementById('tip').matches(':popover-open')`) {
		t.Fatalf("the trigger that had %s before the module loaded did not open on the top layer", how)
	}
	if how == "focus here, hover there" {
		drawn := evalBool(t, ctx, `(() => { const s = getComputedStyle(document.getElementById('tip2')); return s.display !== 'none' && s.visibility === 'visible' && parseFloat(s.opacity) > 0; })()`)
		fatalIf(t, drawn, "the hovered tooltip is still drawn while the focused one is open: two tooltips show at once")
	}
	if how == "focus and hover" {
		chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`#elsewhere`)))
		settle()
		fatalIf(t, !tipOpen(ctx, "tip"), "the pop closed when focus left while the pointer stayed on the trigger")
	}
}

func TestTooltipEscapePassesWhenItsTooltipIsGone(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := tooltipPage(t, true)
	mustPollJS(t, ctx, moduleLoaded("headless-tooltip"), "headless-tooltip did not load")
	hoverID(t, ctx, "trigger")
	mustPollJS(t, ctx, `document.getElementById('tip').matches(':popover-open')`, "hover did not open the pop")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__escSeen = 0; document.addEventListener('keydown', e => { if (e.key === 'Escape') window.__escSeen++; }); document.getElementById('clip').replaceChildren()`))
	pressEscape(t, ctx)
	seen := evalInto[int](t, ctx, `window.__escSeen`)
	fatalIf(t, seen != 1, "after the open tooltip was removed, the page saw %d Escape presses, want 1", seen)
}

func TestTooltipDismissedOneLetsTheOpenOneClose(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := tooltipPage(t, true)
	mustExecJS(t, ctx, cloneTooltip)
	mustPollJS(t, ctx, moduleLoaded("headless-tooltip"), "headless-tooltip did not load")
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`#trigger`)))
	mustPollJS(t, ctx, `document.getElementById('tip').matches(':popover-open')`, "focus did not open the first pop")
	pressEscape(t, ctx)
	hoverID(t, ctx, "trigger2")
	mustPollJS(t, ctx, `document.getElementById('tip2').matches(':popover-open')`, "hover did not open the second pop")
	hoverID(t, ctx, "trigger")
	settle()
	fatalIf(t, tipOpen(ctx, "tip2"), "the second pop stayed open after the pointer left it for a dismissed tooltip")
	fatalIf(t, tipOpen(ctx, "tip"), "the dismissed pop came back")
}

func lightboxPageServer(t *testing.T, cfg ui.LightboxConfig, noModule bool, body string) *httptest.Server {
	t.Helper()
	r := router.New()
	widget.MountBuilder(r, ui.Lightbox(cfg))
	widget.MountRuntime(r)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var width, height int
		size, _ := fmt.Sscanf(req.URL.Path, "/%dx%d.svg", &width, &height)
		sheet, isSheet := strings.CutPrefix(req.URL.Path, "/__gofastr/comp/")
		switch {
		case noModule && req.URL.Path == "/__gofastr/runtime/lightbox.js":
			http.NotFound(w, req)
		case size == 2:
			w.Header().Set("Content-Type", "image/svg+xml")
			fmt.Fprintf(w, `<svg xmlns="http://www.w3.org/2000/svg" width="%[1]d" height="%[2]d" viewBox="0 0 %[1]d %[2]d"><rect width="%[1]d" height="%[2]d" fill="#2563eb"/></svg>`, width, height)
		case isSheet:
			e, ok := registry.Lookup(strings.TrimSuffix(sheet, ".css"))
			if !ok {
				http.NotFound(w, req)
				return
			}
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
			fmt.Fprint(w, e.CSSFor(theme.Default()))
		case req.URL.Path == "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<!doctype html><meta charset=utf-8>`+phoneKitHead("body{margin:0}")+body+`<div id="ready">ready</div>`+widget.RuntimeTag())
		default:
			r.ServeHTTP(w, req)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func lightboxPanelTestServer(t *testing.T, noModule bool) *httptest.Server {
	t.Helper()
	return lightboxPageServer(t, ui.LightboxConfig{Name: "lb", NavArrows: true, ShowCaption: true, AllowDownload: true}, noModule,
		`<button id="open-sq" type="button" data-cui-open="lb" data-fui-lightbox-group="g" data-cui-deeplink="src=/300x300.svg&alt=Square&caption=Square+shot&group=g">Open square</button>
<button id="open-wide" type="button" data-cui-open="lb" data-fui-lightbox-group="g" data-cui-deeplink="src=/700x120.svg&alt=Wide&caption=Wide+shot&group=g">Open wide</button>`)
}

func lightboxOpenTrigger(t *testing.T, ctx context.Context, id string) {
	t.Helper()
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID(id))); err != nil {
		t.Fatalf("click %s: %v", id, err)
	}
	if !pollJS(ctx, `(() => {
		const m = document.querySelector('[data-cui-widget="lb"]');
		const img = m && m.querySelector('[data-fui-lightbox-image]');
		return !!(m && m.matches(':modal') && img && img.complete && img.getBoundingClientRect().width > 50);
	})()`) {
		t.Fatalf("lightbox did not open with loaded image for %s", id)
	}
}

func lightboxWaitClosed(t *testing.T, ctx context.Context, why string) {
	t.Helper()
	if !pollJS(ctx, `!document.querySelector('[data-cui-widget="lb"]')?.matches(':modal')`) {
		t.Fatalf("%s did not close lightbox", why)
	}
}

func lightboxAssertFocus(t *testing.T, ctx context.Context, want, why string) {
	t.Helper()
	if focused := evalStr(t, ctx, `document.activeElement?.id || ''`); focused != want {
		t.Errorf("%s focus = %q, want %s", why, focused, want)
	}
}

func TestE2E_LightboxPanelAndClose(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	srv := lightboxPanelTestServer(t, false)
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(1280, 800))
	mustPollJS(t, ctx, `!!window.__gofastr`, "runtime did not boot")

	lightboxOpenTrigger(t, ctx, "open-sq")
	var sq struct {
		PanelW     float64 `json:"panelW"`
		ImgW       float64 `json:"imgW"`
		CloseLast  bool    `json:"closeLast"`
		CloseLabel string  `json:"closeLabel"`
		BackdropX  float64 `json:"backdropX"`
		BackdropY  float64 `json:"backdropY"`
	}
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(() => {
		const m = document.querySelector('[data-cui-widget="lb"]');
		const panel = m.querySelector('.cui-panel').getBoundingClientRect();
		const img = m.querySelector('[data-fui-lightbox-image]').getBoundingClientRect();
		const tb = m.querySelector('.fui-lightbox__toolbar');
		const close = m.querySelector('[data-cui-action="close"]');
		return {
			panelW: panel.width,
			imgW: img.width,
			closeLast: !!(tb && close && tb.lastElementChild === close),
			closeLabel: close ? (close.getAttribute('aria-label') || '') : '',
			backdropX: Math.max(10, img.left - 80),
			backdropY: img.top + img.height / 2,
		};
	})()`, &sq))
	if sq.PanelW > sq.ImgW+40 {
		t.Errorf("panel width %.1f is much wider than image %.1f", sq.PanelW, sq.ImgW)
	}
	if !sq.CloseLast || sq.CloseLabel == "" {
		t.Fatalf("close button missing, not last in toolbar, or unnamed: %+v", sq)
	}

	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`[data-cui-widget="lb"] [data-cui-action="close"]`)))
	lightboxWaitClosed(t, ctx, "close button")
	lightboxAssertFocus(t, ctx, "open-sq", "close button")

	lightboxOpenTrigger(t, ctx, "open-sq")
	chromedptest.MustDo(t, ctx, chromedp.MouseClickXY(sq.BackdropX, sq.BackdropY))
	lightboxWaitClosed(t, ctx, "backdrop click outside image")

	lightboxOpenTrigger(t, ctx, "open-wide")
	lightboxClickBesideToolbar(t, ctx)
	lightboxWaitClosed(t, ctx, "click beside toolbar")

	lightboxOpenTrigger(t, ctx, "open-wide")
	chromedptest.MustDo(t, ctx, chromedp.KeyEvent(kb.Escape))
	lightboxWaitClosed(t, ctx, "Escape")
	lightboxAssertFocus(t, ctx, "open-wide", "Escape")
}

func lightboxClickBesideToolbar(t *testing.T, ctx context.Context) {
	t.Helper()
	var at struct {
		X float64 `json:"x"`
		Y float64 `json:"y"`
	}
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(() => {
		const m = document.querySelector('[data-cui-widget="lb"]');
		const panel = m.querySelector('.cui-panel').getBoundingClientRect();
		const tb = m.querySelector('.fui-lightbox__toolbar').getBoundingClientRect();
		return {x: panel.left + 20, y: tb.top + tb.height / 2};
	})()`, &at))
	chromedptest.MustDo(t, ctx, chromedp.MouseClickXY(at.X, at.Y))
}

// The viewer shows before its own module arrives, and a click beside the
// image must close it then too.
func TestE2E_LightboxClosesBeforeItsModuleLoads(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	srv := lightboxPanelTestServer(t, true)
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(1280, 800))
	mustPollJS(t, ctx, `!!window.__gofastr`, "runtime did not boot")
	lightboxOpenTrigger(t, ctx, "open-wide")
	var open bool
	chromedptest.MustDo(t, ctx,
		chromedp.Click(chromedp.CSS(`[data-cui-widget="lb"] figcaption`)),
		chromedptest.EvalInto(`!window.__gofastr.loadedModules.lightbox && document.querySelector('[data-cui-widget="lb"]').matches(':modal')`, &open))
	if !open {
		t.Fatal("a click on the caption closed the lightbox, or its module loaded")
	}
	lightboxClickBesideToolbar(t, ctx)
	lightboxWaitClosed(t, ctx, "click beside toolbar without the module")
}

func TestE2E_GalleryOverlayCaptionClicks(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	gal := ui.Gallery(ui.GalleryConfig{
		ID: "strip", Label: "Strip gallery", Variant: ui.GalleryStrip, Lightbox: "lb", CaptionMode: ui.GalleryCaptionOverlay,
		Items: []ui.GalleryItem{{Src: "/600x100.svg", Alt: "Banner", Caption: "Flight banner", Width: 600, Height: 100}},
	})
	srv := lightboxPageServer(t, ui.LightboxConfig{Name: "lb", ShowCaption: true}, false, `<style>body{padding:24px}</style>`+string(gal))
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(1280, 800))
	mustPollJS(t, ctx, `!!window.__gofastr`, "runtime did not boot")

	var pts struct {
		Pos    string  `json:"pos"`
		EmptyX float64 `json:"emptyX"`
		EmptyY float64 `json:"emptyY"`
		TxtX1  float64 `json:"txtX1"`
		TxtX2  float64 `json:"txtX2"`
		TxtY   float64 `json:"txtY"`
	}
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(() => {
		const cap = document.querySelector('#strip .fui-gallery__caption');
		const r = cap.getBoundingClientRect();
		const range = document.createRange();
		range.selectNodeContents(cap);
		const tr = range.getBoundingClientRect();
		return {
			pos: getComputedStyle(cap).position,
			emptyX: r.right - 20,
			emptyY: r.top + r.height / 2,
			txtX1: tr.left + 2,
			txtX2: tr.right - 2,
			txtY: tr.top + tr.height / 2,
		};
	})()`, &pts))
	if pts.Pos != "absolute" {
		t.Fatalf("caption position = %q, want absolute (sheet not applied)", pts.Pos)
	}

	chromedptest.MustDo(t, ctx,
		chromedp.MouseEvent(chromedp.MouseMoved, pts.EmptyX, pts.EmptyY),
		chromedp.MouseClickXY(pts.EmptyX, pts.EmptyY),
	)
	if !pollJS(ctx, `document.querySelector('[data-cui-widget="lb"]')?.matches(':modal')`) {
		t.Fatalf("clicking empty part of caption bar at (%.0f, %.0f) did not open lightbox", pts.EmptyX, pts.EmptyY)
	}

	chromedptest.MustDo(t, ctx, chromedp.KeyEvent(kb.Escape))
	if !pollJS(ctx, `!document.querySelector('[data-cui-widget="lb"]')?.matches(':modal')`) {
		t.Fatal("Escape did not close lightbox")
	}

	chromedptest.MustDo(t, ctx,
		chromedp.MouseEvent(chromedp.MouseMoved, pts.TxtX1, pts.TxtY),
		chromedp.MouseEvent(chromedp.MousePressed, pts.TxtX1, pts.TxtY, chromedp.ButtonLeft, chromedp.ClickCount(1)),
		chromedp.MouseEvent(chromedp.MouseMoved, (pts.TxtX1+pts.TxtX2)/2, pts.TxtY, chromedp.ButtonLeft, func(p *input.DispatchMouseEventParams) { p.Buttons = 1 }),
		chromedp.MouseEvent(chromedp.MouseMoved, pts.TxtX2, pts.TxtY, chromedp.ButtonLeft, func(p *input.DispatchMouseEventParams) { p.Buttons = 1 }),
		chromedp.MouseEvent(chromedp.MouseReleased, pts.TxtX2, pts.TxtY, chromedp.ButtonLeft, chromedp.ClickCount(1)),
	)
	var afterDrag struct {
		Selection string `json:"selection"`
		Open      bool   `json:"open"`
	}
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`({
		selection: String(window.getSelection() || '').trim(),
		open: !!document.querySelector('[data-cui-widget="lb"]')?.matches(':modal'),
	})`, &afterDrag))
	if afterDrag.Selection == "" {
		t.Errorf("dragging across caption text produced empty selection")
	}
	if afterDrag.Open {
		t.Errorf("selecting caption text unexpectedly opened lightbox (selection=%q)", afterDrag.Selection)
	}
}
