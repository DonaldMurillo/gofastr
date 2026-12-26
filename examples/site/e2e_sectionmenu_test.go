package main

// Browser-level e2e for the interactive SectionMenu, the unified docs +
// components navigation. The mobile sheet is the framework's preset.Drawer
// widget, so these assert the real out-of-the-box behaviours the user asked
// for: close-on-outside-click, scroll-lock, and NO layout shift on open.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

const docsTrigger = `header [data-cui-open="docs-section-menu"]`
const outlineTrigger = `button[popovertarget="doc-outline"]:not([popovertargetaction])`

// sheetOpen waits until the named modal widget is mounted and visible,
// its demand-loaded stylesheet has applied, the page is scroll-locked,
// and the entry animations on the sheet and its backdrop have finished:
// the settled open state the tests measure.
func sheetOpen(name string) chromedp.Action[chromedp.Void] {
	return waitFor(`(()=>{const w=document.querySelector('[data-cui-widget="` + name + `"]');
		if(!w||!w.isConnected||w.hidden)return false;
		const l=document.querySelector('link[data-cui-style="` + name + `"]');
		if(l&&!l.sheet)return false;
		if(getComputedStyle(document.documentElement).overflow!=='hidden')return false;
		return w.getAnimations({subtree:true}).every(a=>a.playState!=='running')})()`)
}

// sheetClosed waits until the named modal widget has been dismissed:
// its dialog gone from the top layer and the scroll lock released.
func sheetClosed(name string) chromedp.Action[chromedp.Void] {
	return waitFor(`!document.querySelector('[data-cui-widget="` + name + `"]:modal')&&getComputedStyle(document.documentElement).overflow!=='hidden'`)
}

// scrolledTo waits until a programmatic scroll to y (clamped to the
// page's scroll range) has landed, smooth scrolling included.
func scrolledTo(y string) chromedp.Action[chromedp.Void] {
	return waitFor(`Math.abs(scrollY-Math.min(` + y + `,document.documentElement.scrollHeight-innerHeight))<1`)
}

// scrollSettled waits until the scroll offset js reports holds the same
// value across six consecutive polls (~150ms), for a synthesized touch
// gesture whose distance is unknown in advance: a browser that cannot
// synthesize touch scrolls moves nothing at all.
func scrollSettled(js string) chromedp.Action[chromedp.Void] {
	return chromedp.Steps(
		chromedp.Evaluate[chromedp.Void](`delete window.__scrollSettle`),
		waitFor(`(()=>{const v=`+js+`,s=window.__scrollSettle||(window.__scrollSettle={v:NaN,n:0});if(s.v===v){s.n++}else{s.v=v;s.n=1}return s.n>=6})()`),
	)
}

// phoneSheetSettled is true once the phone sheet popover has no running
// animation, so a tap lands where its link has come to rest.
const phoneSheetSettled = `document.querySelector('.cui-phone-sheet__sheet').getAnimations({subtree:true}).every(a=>a.playState!=='running')`

// Desktop: the menu is a rail (trigger hidden, active group open) and the
// current item is highlighted with the primary-coloured left border.
func TestE2E_SectionMenu_DesktopRail(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t) // 1280×800 → ≥900px → rail mode

	var triggerDisplay, railDisplay, activeDot string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/docs/entity-declarations"),
		chromedp.WaitReady(chromedp.CSS(`[data-cui-comp="cui-section-menu"]`)),
		chromedptest.EvalInto(`document.querySelector('`+docsTrigger+`').checkVisibility() ? 'visible' : 'none'`, &triggerDisplay),
		chromedptest.EvalInto(`getComputedStyle(document.querySelector('.cui-section-menu__rail')).display`, &railDisplay),
		// The docs rail is static chrome in the docs layer: the runtime's
		// active-link sweep marks the current doc (aria-current), not the
		// server, so wait for the mark on the current page's link.
		chromedp.WaitReady(chromedp.CSS(`.cui-section-menu__rail a.cui-section-menu__link[href="/docs/entity-declarations"][aria-current="page"]`)),
		chromedptest.EvalInto(`(()=>{const s=getComputedStyle(document.querySelector('.cui-section-menu__rail .cui-section-menu__link[aria-current="page"]'),'::before');return s.width+' '+s.backgroundColor})()`, &activeDot),
	); err != nil {
		t.Fatalf("desktop rail: %v", err)
	}
	if triggerDisplay != "none" {
		t.Errorf("desktop: the mobile trigger must be hidden, got display=%q", triggerDisplay)
	}
	if railDisplay == "none" {
		t.Errorf("desktop: the rail must be visible, got display=%q", railDisplay)
	}
	if !strings.HasPrefix(activeDot, "6px ") || strings.Contains(activeDot, ", 0)") {
		t.Errorf("active item should carry a 6px coloured dot, got %q", activeDot)
	}
}

// Following an in-page link (same layout or across to the /headless layout)
// must reveal the newly active item inside the desktop rail.
func TestE2E_SectionMenu_RailRefocusesOnInPageLink(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	inView := func(href string) string {
		return `(() => {
			const rail = document.querySelector('.cui-section-menu__rail');
			const a = rail && rail.querySelector('a[href="` + href + `"][aria-current="page"]');
			if (!a || !a.getClientRects().length) return false;
			let box = a.parentElement;
			while (box && box !== document.body) {
				const o = getComputedStyle(box).overflowY;
				if ((o === 'auto' || o === 'scroll') && box.scrollHeight > box.clientHeight) break;
				box = box.parentElement;
			}
			if (!box || box === document.body) return false;
			const b = box.getBoundingClientRect();
			const head = a.closest('.cui-section-menu__group')?.querySelector('.cui-section-menu__group-summary');
			const top = b.top + (head && !head.contains(a) ? head.getBoundingClientRect().height : 0);
			const r = a.getBoundingClientRect();
			return r.top >= top - 1 && r.bottom <= b.bottom - 4;
		})()`
	}

	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/link"),
		pageReady(),
		waitFor(inView("/components/link")),
		// Follow an in-page link to a component in a different subgroup.
		chromedp.Click(chromedp.CSS(`#example a[href="/components/form"]`)),
		waitFor(`location.pathname === '/components/form'`),
		waitFor(inView("/components/form")),
		// Navigate back to /components/link and follow its cross-layout link to /headless/button.
		chromedp.Navigate(base+"/components/link"),
		pageReady(),
		chromedp.Click(chromedp.CSS(`#headless a[href="/headless/button"]`)),
		waitFor(`location.pathname === '/headless/button'`),
		waitFor(inView("/headless/button")),
	); err != nil {
		t.Fatalf("rail refocus on in-page link: %v", err)
	}
}

// Mobile: the trigger opens the framework drawer. Asserts no layout shift, a
// scroll-locked backdrop, and close-on-outside-click (the two reported bugs).
func TestE2E_SectionMenu_MobileDrawer(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	const drawer = "docs-section-menu"
	var viewportW, triggerTopBefore, triggerTopAfter float64
	var overflowClosed, overflowOpen, overflowAfterBackdrop string
	var backdropPresent bool

	if err := chromedp.Do(ctx,
		chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 375, Height: 812, DeviceScaleFactor: 1, Mobile: true}),
		chromedp.Navigate(base+"/components/dropdown"),
		chromedp.WaitReady(chromedp.CSS(docsTrigger)),
		pageReady(),
		chromedptest.EvalInto(`window.innerWidth`, &viewportW),
		chromedptest.EvalInto(`getComputedStyle(document.documentElement).overflow`, &overflowClosed),
		chromedptest.EvalInto(`document.querySelector('`+docsTrigger+`').getBoundingClientRect().top`, &triggerTopBefore),
		// Open the drawer.
		chromedp.Click(chromedp.CSS(docsTrigger)),
		sheetOpen(drawer), // lazy widget chrome + open
		chromedptest.EvalInto(`document.querySelector('`+docsTrigger+`').getBoundingClientRect().top`, &triggerTopAfter),
		chromedptest.EvalInto(`getComputedStyle(document.documentElement).overflow`, &overflowOpen),
		chromedptest.EvalInto(`!!document.querySelector('[data-cui-widget="`+drawer+`"]:modal')`, &backdropPresent),
		// Close on OUTSIDE click: tap the dim strip above the bottom sheet
		// (at most 75vh tall). Clicking the sheet itself would (correctly)
		// NOT dismiss.
		chromedp.MouseClickXY(187, 60),
		sheetClosed(drawer),
		chromedptest.EvalInto(`getComputedStyle(document.documentElement).overflow`, &overflowAfterBackdrop),
	); err != nil {
		t.Fatalf("mobile drawer: %v", err)
	}

	if viewportW > 900 {
		t.Fatalf("viewport emulation failed: innerWidth=%.0f", viewportW)
	}
	// Bug #2: the trigger must NOT move when the drawer opens (no layout shift).
	if d := triggerTopAfter - triggerTopBefore; d > 1 || d < -1 {
		t.Errorf("opening the drawer shifted the trigger by %.1fpx (layout shift)", d)
	}
	if overflowClosed == "hidden" {
		t.Errorf("background scroll should not be locked before opening, got %q", overflowClosed)
	}
	if overflowOpen != "hidden" {
		t.Errorf("opening the drawer should lock background scroll, got overflow=%q", overflowOpen)
	}
	if !backdropPresent {
		t.Error("drawer should render a backdrop")
	}
	// Bug #1: tapping the backdrop (outside) must close the drawer.
	if overflowAfterBackdrop == "hidden" {
		t.Errorf("clicking the backdrop must close the drawer (scroll-lock released); overflow still %q", overflowAfterBackdrop)
	}
}

// Mobile: a visible × button closes the drawer, and closing preserves the
// page's scroll position (no jump, the two reported bugs).
func TestE2E_SectionMenu_CloseButtonAndScrollPreserved(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	const drawer = "docs-section-menu"

	var closeVisible bool
	var scrollBefore, scrollAfterOpen, scrollAfterClose float64
	var overflowAfterClose string
	// Use JS .click() (not chromedp.Click, which auto-scrolls the target into
	// view) so we measure the widget's own scroll behaviour, not the harness's.
	if err := chromedp.Do(ctx,
		chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 375, Height: 812, DeviceScaleFactor: 1, Mobile: true}),
		chromedp.Navigate(base+"/components/dropdown"),
		chromedp.WaitReady(chromedp.CSS(docsTrigger)),
		pageReady(),
		// Scroll the page down so an open/close scroll jump would be visible.
		chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, 600)`),
		scrolledTo("600"),
		chromedptest.EvalInto(`window.scrollY`, &scrollBefore),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('`+docsTrigger+`').click()`),
		sheetOpen(drawer),
		chromedptest.EvalInto(`window.scrollY`, &scrollAfterOpen),
		// The × close button must be visible inside the drawer.
		chromedptest.EvalInto(`(()=>{const b=document.querySelector('[data-cui-widget="`+drawer+`"] .cui-sheet-head__close');return !!b && b.getBoundingClientRect().width>0})()`, &closeVisible),
		// Close via the × button (data-cui-action="close").
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-cui-widget="`+drawer+`"] .cui-sheet-head__close').click()`),
		sheetClosed(drawer),
		chromedptest.EvalInto(`window.scrollY`, &scrollAfterClose),
		chromedptest.EvalInto(`getComputedStyle(document.documentElement).overflow`, &overflowAfterClose),
	); err != nil {
		t.Fatalf("close button: %v", err)
	}
	if !closeVisible {
		t.Error("the drawer must show a visible × close button")
	}
	if overflowAfterClose == "hidden" {
		t.Errorf("the × button must close the drawer (scroll-lock released); overflow=%q", overflowAfterClose)
	}
	// Opening and closing must not move the page.
	if d := scrollAfterOpen - scrollBefore; d > 1 || d < -1 {
		t.Errorf("opening the drawer scrolled the page by %.0fpx", d)
	}
	if d := scrollAfterClose - scrollBefore; d > 1 || d < -1 {
		t.Errorf("closing the drawer scrolled the page by %.0fpx (the reported bug)", d)
	}
}

// Mobile: picking a link inside the drawer navigates AND auto-closes it.
func TestE2E_SectionMenu_DrawerClosesOnNav(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	const drawer = "docs-section-menu"

	var pathBefore, pathAfter, overflowAfter string
	if err := chromedp.Do(ctx,
		chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 375, Height: 812, DeviceScaleFactor: 1, Mobile: true}),
		chromedp.Navigate(base+"/components/"),
		chromedp.WaitReady(chromedp.CSS(docsTrigger)),
		pageReady(),
		waitFor(`!document.querySelector('`+outlineTrigger+`') && document.querySelector('`+docsTrigger+`').checkVisibility()`),
		chromedp.Click(chromedp.CSS(docsTrigger)),
		sheetOpen(drawer),
		chromedptest.EvalInto(`location.pathname`, &pathBefore),
		// Tap the "All docs" lead link inside the open drawer.
		chromedp.Click(chromedp.CSS(`[data-cui-widget="`+drawer+`"] .cui-section-menu__lead`)),
		// The SPA navigation lands and the drawer auto-closes.
		waitFor(`location.pathname!=='/components/'&&getComputedStyle(document.documentElement).overflow!=='hidden'`),
		chromedp.WaitVisible(chromedp.CSS(outlineTrigger)),
		pageReady(),
		chromedptest.EvalInto(`location.pathname`, &pathAfter),
		chromedptest.EvalInto(`getComputedStyle(document.documentElement).overflow`, &overflowAfter),
	); err != nil {
		t.Fatalf("drawer nav: %v", err)
	}
	if pathAfter == pathBefore {
		t.Errorf("tapping a drawer link should navigate (before=%s after=%s)", pathBefore, pathAfter)
	}
	if overflowAfter == "hidden" {
		t.Errorf("the drawer must auto-close after navigation (scroll-lock released); overflow=%q", overflowAfter)
	}
}

// Opening the ⌘K command palette on a scrolled docs page must NOT dislodge the
// sticky nav rail. The reported bug: the scroll-lock set overflow:hidden on
// <body>, which turns the body into a clipped scroll container and breaks the
// rail's position:sticky, the whole side menu scrolls off-screen. The lock
// must go on <html> so sticky descendants survive.
func TestE2E_PaletteKeepsDocsRailVisible(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t) // 1280×800 → rail mode

	var railTop, railBottom, innerH float64
	var railDisplay string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/docs/auth"),
		chromedp.WaitReady(chromedp.CSS(`[data-cui-comp="cui-section-menu"] .cui-section-menu__rail`)),
		pageReady(),
		// Scroll well past the fold so the rail is sticky-pinned.
		chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, 1500)`),
		scrolledTo("1500"),
		// Open the palette (⌘K trigger in the header).
		chromedp.Click(chromedp.CSS(`[data-cui-scope="docsite-header"] .cmd`)),
		sheetOpen("site-command-palette"),
		chromedptest.EvalInto(`window.innerHeight`, &innerH),
		chromedptest.EvalInto(`getComputedStyle(document.querySelector('.cui-section-menu__rail')).display`, &railDisplay),
		chromedptest.EvalInto(`document.querySelector('.cui-section-menu__rail').getBoundingClientRect().top`, &railTop),
		chromedptest.EvalInto(`document.querySelector('.cui-section-menu__rail').getBoundingClientRect().bottom`, &railBottom),
	); err != nil {
		t.Fatalf("palette + rail: %v", err)
	}
	if railDisplay == "none" {
		t.Fatalf("rail display went none on palette open")
	}
	// The rail must still intersect the viewport: top above the fold and
	// bottom below 0. The bug drove top to ≈ -1364 (fully off-screen above).
	if railTop > innerH || railBottom < 0 {
		t.Errorf("opening the palette dislodged the sticky rail off-screen: top=%.0f bottom=%.0f innerHeight=%.0f", railTop, railBottom, innerH)
	}
}

func TestE2E_SectionMenu_Gallery(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	for _, width := range []int64{1280, 320} {
		ctx := siteBrowserCtx(t)
		menu := `.cui-section-menu__rail`
		if err := chromedp.Do(ctx, chromedp.EmulateViewport(width, 800), chromedp.Navigate(base+"/docs/overview"), pageReady()); err != nil {
			t.Fatal(err)
		}
		if width == 320 {
			menu = `[data-cui-widget="docs-section-menu"]`
			const toggle = `summary[aria-label="Components"]`
			var aligned bool
			if err := chromedp.Do(ctx,
				chromedp.Click(chromedp.CSS(docsTrigger)), sheetOpen(docsDrawer),
				chromedptest.EvalInto(`(() => {
					const sheet = document.querySelector('`+menu+`');
					const toggle = sheet.querySelector('`+toggle+`');
					const linked = toggle.closest('.cui-section-menu__group');
					const plain = sheet.querySelector('details.cui-section-menu__group');
					const rect = (group, part) => group.querySelector('.cui-section-menu__' + part).getBoundingClientRect();
					return ['count', 'chevron'].every(part => Math.abs(rect(linked, part).right - rect(plain, part).right) < 1)
						&& rect(linked, 'group-summary').height === rect(plain, 'group-summary').height
						&& toggle.getBoundingClientRect().width >= 44
						&& rect(linked, 'group-label').right <= toggle.getBoundingClientRect().left;
				})()`, &aligned),
				chromedp.Click(chromedp.CSS(menu+` `+toggle)),
				chromedp.Click(chromedp.CSS(menu+` .cui-section-menu__subgroup:has(a[href="/components/button"]) > summary`)),
				chromedp.WaitVisible(chromedp.CSS(menu+` details[open] a[href="/components/button"]`)),
				chromedp.Click(chromedp.CSS(menu+` `+toggle)),
				waitFor(`!document.querySelector('`+menu+` `+toggle+`').parentElement.open && location.pathname === '/docs/overview'`),
			); err != nil {
				t.Fatalf("expand and collapse Components without navigating: %v", err)
			}
			if !aligned {
				t.Error("Components must align with other group rows and keep an independent 44px toggle")
			}
		}
		if err := chromedp.Do(ctx,
			chromedp.SendKeys(chromedp.CSS(menu+` .cui-section-menu__filter-input`), "components"),
			chromedp.Click(chromedp.CSS(menu+` a.cui-section-menu__group-label[href="/components/"]`)),
			waitFor(`location.pathname === '/components/' && !document.querySelector('[data-cui-widget="docs-section-menu"]:modal')`),
			chromedp.WaitReady(chromedp.CSS(`.cui-section-menu__rail a[href="/components/"][aria-current="page"]`)),
		); err != nil {
			t.Fatalf("%dpx Components link: %v", width, err)
		}
	}
}

func TestE2E_SectionMenu_CurrentPageAndSheetFilter(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	const drawer = "docs-section-menu"
	sheet := `[data-cui-widget="` + drawer + `"]`

	var current, openGroup, shown string
	sheetTop := `document.querySelector('` + sheet + `').getBoundingClientRect().top`
	var before, after float64
	if err := chromedp.Do(ctx,
		chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 390, Height: 844, DeviceScaleFactor: 1, Mobile: true}),
		chromedp.Navigate(base+"/components/tabs"),
		chromedp.WaitReady(chromedp.CSS(docsTrigger)),
		pageReady(),
		chromedp.Click(chromedp.CSS(docsTrigger)),
		sheetOpen(drawer),
		waitFor(`!!document.querySelector('`+sheet+` details[open] a[aria-current="page"]')`),
		chromedptest.EvalInto(`[...document.querySelectorAll('`+sheet+` details[open]')].map(el=>el.matches('.cui-section-menu__subgroup') ? el.querySelector('summary').textContent : el.closest('.cui-section-menu__group').querySelector('.cui-section-menu__group-label').textContent).join('|')`, &openGroup),
		chromedptest.EvalInto(`document.querySelector('`+sheet+` details[open] a[aria-current="page"]').textContent.trim()`, &current),
		chromedptest.EvalInto(sheetTop, &before),
		chromedp.SendKeys(chromedp.CSS(sheet+` .cui-section-menu__filter-input`), "datefield"),
		waitFor(`[...document.querySelectorAll('`+sheet+` .cui-section-menu__link')].filter(a=>a.getClientRects().length).map(a=>a.textContent).join('|')==='DateField'`),
		chromedptest.EvalInto(sheetTop, &after),
		chromedptest.EvalInto(`[...document.querySelectorAll('`+sheet+` .cui-section-menu__link')].filter(a=>a.getClientRects().length).map(a=>a.textContent).join('|')`, &shown),
	); err != nil {
		t.Fatalf("current page + sheet filter: %v", err)
	}
	if current != "Tabs" {
		t.Errorf("current page = %q, want Tabs", current)
	}
	if openGroup != "Components|Navigation" {
		t.Errorf("sheet opened groups %q, want only Components and Navigation", openGroup)
	}
	if shown != "DateField" {
		t.Errorf(`filter "datefield" shows %q, want DateField`, shown)
	}
	if after > before+1 {
		t.Errorf("sheet moved down from %.1f to %.1f with one match; keep the filter above the phone keyboard", before, after)
	}
}

// Mobile: a finger swipe on the open sheet scrolls its list, and a drag
// down on the handle bar still closes it. The sheet root is its own
// scroller, so a touch-action: none on it leaves the browser no pan to
// perform and the list never moves; the handle keeps its own none so
// the drag reaches the runtime instead of becoming a scroll.
func TestE2E_SectionMenu_SheetTouchScrolls(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	sheet := `document.querySelector('[data-cui-widget="docs-section-menu"]')`
	// The list scrolls inside the sheet; the handle and the title bar above
	// it stay where they are.
	list := sheet + `.querySelector('.cui-slot-scroll')`
	closeTop := `(()=>{const s=` + sheet + `;return s.querySelector('.cui-sheet-head__close').getBoundingClientRect().top-s.getBoundingClientRect().top})()`

	var overflow, scrolled, control, closeBefore, closeAfter, sheetScroll float64
	var handle []float64
	var lockAfterDrag, rootTouch, handleTouch string
	touch := func(typ input.DispatchTouchEventType, y float64) chromedp.Action[chromedp.Void] {
		pts := []*input.TouchPoint{}
		if typ != input.DispatchTouchEventTypeTouchEnd {
			pts = append(pts, &input.TouchPoint{X: handle[0], Y: y})
		}
		return chromedptest.Send(input.DispatchTouchEvent, input.DispatchTouchEventParams{Type: typ, TouchPoints: pts})
	}
	if err := chromedp.Do(ctx,
		chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 390, Height: 844, DeviceScaleFactor: 1, Mobile: true}),
		chromedptest.Send(emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: true}),
		chromedp.Navigate(base+"/docs"),
		chromedp.WaitReady(chromedp.CSS(docsTrigger)),
		pageReady(),
		// Control: the same swipe on the page itself. A browser build that
		// cannot synthesize a touch scroll (CI's Linux Chrome moved neither
		// the page nor the sheet) leaves this at 0.
		chromedptest.Send(input.SynthesizeScrollGesture, input.SynthesizeScrollGestureParams{X: 195, Y: 500, YDistance: -200, GestureSourceType: input.GestureSourceTypeTouch, PreventFling: new(false)}),
		// The page may legitimately not move (a browser that cannot
		// synthesize touch scrolls), so wait for scrollY to settle.
		scrollSettled(`scrollY`),
		chromedptest.EvalInto(`(()=>{const y=scrollY;scrollTo(0,0);return y})()`, &control),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('`+docsTrigger+`').click()`),
		sheetOpen("docs-section-menu"),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-cui-widget="docs-section-menu"] a[href="/docs/auth"]').closest('details').open=true`),
		chromedptest.EvalInto(`(()=>{const s=`+list+`;return s.scrollHeight-s.clientHeight})()`, &overflow),
		chromedptest.EvalInto(closeTop, &closeBefore),
		chromedptest.EvalInto(`getComputedStyle(`+sheet+`).touchAction`, &rootTouch),
		chromedptest.EvalInto(`getComputedStyle(`+sheet+`.querySelector('.cui-widget-drag-handle')).touchAction`, &handleTouch),
		chromedptest.Send(input.SynthesizeScrollGesture, input.SynthesizeScrollGestureParams{X: 195, Y: 500, YDistance: -200, GestureSourceType: input.GestureSourceTypeTouch, PreventFling: new(false)}),
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			if control < 100 {
				return chromedp.Do(ctx, scrollSettled(list+`.scrollTop`))
			}
			return chromedp.Do(ctx, waitFor(list+`.scrollTop>=100`))
		}),
		chromedptest.EvalInto(list+`.scrollTop`, &scrolled),
		scrollSettled(list+`.scrollTop`),
		// Scroll the list directly too, so a browser that cannot synthesize
		// a touch scroll still checks that the title bar holds still.
		chromedp.Evaluate[chromedp.Void](list+`.scrollTop=300`),
		waitFor(list+`.scrollTop>=300`),
		chromedptest.EvalInto(closeTop, &closeAfter),
		chromedptest.EvalInto(sheet+`.scrollTop`, &sheetScroll),
		chromedp.Evaluate[chromedp.Void](list+`.scrollTop=0`),
		waitFor(list+`.scrollTop===0`),
		chromedptest.EvalInto(`(()=>{const r=`+sheet+`.querySelector('.cui-widget-drag-handle').getBoundingClientRect();return [r.left+r.width/2,r.top+r.height/2]})()`, &handle),
	); err != nil {
		t.Fatalf("sheet touch scroll: %v", err)
	}
	if overflow < 200 {
		t.Fatalf("the docs sheet overflows by %.0fpx; the swipe needs a list taller than the sheet", overflow)
	}
	if rootTouch == "none" {
		t.Errorf("sheet root has touch-action: none; a finger cannot pan its list")
	}
	if handleTouch != "none" {
		t.Errorf("drag handle touch-action = %q, want none so a drag reaches the runtime", handleTouch)
	}
	if closeAfter != closeBefore || sheetScroll != 0 {
		t.Errorf("scrolling the list moved the close button from %.0fpx to %.0fpx below the sheet top (sheet scrollTop %.0f); the title bar must stay put", closeBefore, closeAfter, sheetScroll)
	}
	switch {
	case control < 100:
		t.Logf("this browser does not synthesize touch scrolls (the page moved %.0fpx); the swipe check is skipped", control)
	case scrolled < 100:
		t.Errorf("a 200px swipe scrolled the sheet %.0fpx, want it to follow the finger", scrolled)
	}

	y := handle[1]
	steps := []chromedp.Action[chromedp.Void]{touch(input.DispatchTouchEventTypeTouchStart, y)}
	for i := 1; i <= 6; i++ {
		steps = append(steps, touch(input.DispatchTouchEventTypeTouchMove, y+float64(i)*25), chromedp.Sleep(16*time.Millisecond)) // deliberate: paces the synthesized drag at one move per frame
	}
	steps = append(steps, touch(input.DispatchTouchEventTypeTouchEnd, 0), waitFor(`getComputedStyle(document.documentElement).overflow!=='hidden'`),
		chromedptest.EvalInto(`getComputedStyle(document.documentElement).overflow`, &lockAfterDrag))
	if err := chromedp.Do(ctx, steps...); err != nil {
		t.Fatalf("handle drag: %v", err)
	}
	if lockAfterDrag == "hidden" {
		t.Error("a 150px drag down on the handle left the sheet open (scroll lock still held)")
	}
}

func TestE2E_HubTOC_PhoneSheet(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	const label = `document.querySelector('` + outlineTrigger + ` .cui-sheet-pill__label').textContent`
	const open = `document.querySelector('.cui-phone-sheet__sheet').matches(':popover-open')`

	var pill, opened, entries string
	var closed bool
	var jumped float64
	if err := chromedp.Do(ctx,
		chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 390, Height: 844, DeviceScaleFactor: 1, Mobile: true}),
		chromedp.Navigate(base+"/framework"),
		chromedp.WaitReady(chromedp.CSS(outlineTrigger)),
		pageReady(),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('migrations').scrollIntoView()`),
		waitFor(`document.querySelector('#doc-outline a[href="#migrations"][aria-current]:not([aria-current="false"])') !== null`),
		waitFor(label+`==='Migrations'`),
		chromedptest.EvalInto(label, &pill),
		chromedp.Click(chromedp.CSS(outlineTrigger)),
		waitFor(open+`+'|'+document.querySelector('.cui-sheet-head__title').textContent==='true|On this page'&&`+phoneSheetSettled),
		chromedptest.EvalInto(open+`+'|'+document.querySelector('.cui-sheet-head__title').textContent`, &opened),
		chromedptest.EvalInto(`[...document.querySelectorAll('.cui-phone-sheet__sheet .fui-toc__link')].map(a=>a.textContent).slice(0,2).join('|')`, &entries),
		chromedp.Click(chromedp.CSS(`.cui-phone-sheet__sheet a[href="#auth"]`)),
		waitFor(`!(`+open+`)&&Math.abs(document.getElementById('auth').getBoundingClientRect().top)<=200`),
		chromedptest.EvalInto(`!(`+open+`)`, &closed),
		chromedptest.EvalInto(`Math.abs(document.getElementById('auth').getBoundingClientRect().top)`, &jumped),
	); err != nil {
		t.Fatalf("hub toc pill: %v", err)
	}
	if pill != "Migrations" {
		t.Errorf("pill = %q with Migrations in view", pill)
	}
	if opened != "true|On this page" {
		t.Errorf("sheet open|title = %q", opened)
	}
	if entries != "Components|Theming" {
		t.Errorf("sheet entries start %q, want Components|Theming", entries)
	}
	if !closed || jumped > 200 {
		t.Errorf("after tapping Auth: closed=%v, Auth section %vpx from the top", closed, jumped)
	}
}

func TestE2E_PhoneCodeFits(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	for _, path := range []string{"/", "/philosophy", "/docs/overview", "/get-started", "/examples"} {
		var result struct {
			Install bool `json:"install"`
			Tabs    bool `json:"tabs"`
			Clipped int  `json:"clipped"`
			Width   int  `json:"width"`
		}
		if err := chromedp.Do(ctx,
			chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 320, Height: 568, DeviceScaleFactor: 1, Mobile: true}),
			chromedp.Navigate(base+path),
			pageReady(),
			chromedptest.EvalInto(`(()=>{
				document.querySelector('#tour-dev summary')?.click();
				const fits = element => !!element && element.clientWidth > 0 && element.scrollWidth <= element.clientWidth;
				const command = [...document.querySelectorAll('pre')].find(block => block.textContent.includes('go install github.com/DonaldMurillo/gofastr/cmd/gofastr@'));
				return {
					install: fits(command),
					tabs: fits(document.querySelector('.fui-code-tabs__nav')),
					clipped: [...document.querySelectorAll('.fui-code-block__head')].filter(head => head.clientWidth && !fits(head)).length,
					width: document.documentElement.scrollWidth
				};
			})()`, &result),
		); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if path == "/philosophy" || path == "/docs/overview" {
			var visible bool
			if err := chromedp.Do(ctx,
				chromedptest.EvalInto(`(()=>{
					const link = document.querySelector('[data-cui-comp="ui-markdown"] a[href="/get-started"]');
					const box = link?.getBoundingClientRect();
					return !!box && box.bottom <= innerHeight && link.contains(document.elementFromPoint(box.left+5, box.top+5));
				})()`, &visible),
				chromedp.Click(chromedp.CSS(`[data-cui-comp="ui-markdown"] a[href="/get-started"]`)),
				waitFor(`location.pathname === '/get-started' && document.querySelector('h1')?.textContent.trim() === 'Get started'`),
			); err != nil || !visible || result.Install {
				t.Errorf("%s: expected one visible shortcut instead of installation, visible=%v install=%v err=%v", path, visible, result.Install, err)
			}
		}
		if (path == "/" || path == "/get-started") && !result.Install {
			t.Errorf("%s: install command missing or clipped at 320px", path)
		}
		if path == "/" && !result.Tabs {
			t.Error("homepage example tabs do not fit at 320px")
		}
		if result.Clipped != 0 || result.Width > 320 {
			t.Errorf("%s at 320px: %d clipped code headers, page width %d", path, result.Clipped, result.Width)
		}
	}
}

func TestE2E_PhoneOpeningOutlinesFit(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	for _, path := range []string{"/docs/overview", "/philosophy", "/docs/browser-runtime", "/get-started", "/docs/building-with-agents", "/docs/project-structure", "/docs/ui-getting-started"} {
		var fits bool
		if err := chromedp.Do(ctx,
			chromedp.EmulateViewport(320, 568),
			chromedp.Navigate(base+path), pageReady(),
			chromedptest.EvalInto(`(() => {
				const label = document.querySelector('`+outlineTrigger+` .cui-sheet-pill__label');
				return !!label?.clientWidth && label.scrollWidth <= label.clientWidth;
			})()`, &fits),
		); err != nil || !fits {
			t.Errorf("%s: opening outline missing or clipped at 320px, err=%v", path, err)
		}
	}
}

func TestE2E_GetStartedOutlineFocus(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	var focused, inside bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/get-started"), pageReady(),
		chromedp.Focus(`nav[aria-label="On this page"] a[href="#install-gofastr"]`),
		chromedptest.PressEnter(),
		waitFor(`location.hash === '#install-gofastr'`),
		chromedptest.EvalInto(`document.activeElement.matches('section#install-gofastr')`, &focused),
		chromedp.KeyEvent(kb.Tab),
		chromedptest.EvalInto(`document.activeElement.matches('#install-gofastr button')`, &inside),
	); err != nil {
		t.Fatal(err)
	}
	if !focused || !inside {
		t.Errorf("Enter focused the installation section: %t; Tab reached its copy button: %t", focused, inside)
	}
}

func TestE2E_PhoneTutorialBookmark(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	var visible bool
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(320, 568),
		chromedp.Navigate(base+"/get-started#s1"), pageReady(),
		scrollSettled(`scrollY`),
		chromedptest.EvalInto(`(() => {
			const bar = document.querySelector('`+outlineTrigger+`').getBoundingClientRect();
			const heading = document.querySelector('#install-gofastr h2').getBoundingClientRect();
			return bar.height > 0 && heading.top >= bar.bottom - 1 && heading.bottom <= innerHeight;
		})()`, &visible),
	); err != nil {
		t.Fatal(err)
	}
	if !visible {
		t.Error("legacy #s1 bookmark must leave Install GoFastr visible below the phone outline")
	}
}

func TestE2E_PhoneMarkdownOutlineJump(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	var visible bool
	if err := chromedp.Do(ctx,
		chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 375, Height: 739, DeviceScaleFactor: 1, Mobile: true}),
		chromedp.Navigate(base+"/"),
		pageReady(),
		chromedp.Click(chromedp.CSS(`a[href="/docs/browser-runtime"]`)),
		chromedp.WaitVisible(chromedp.CSS(outlineTrigger)),
		chromedp.Click(chromedp.CSS(outlineTrigger)),
		waitFor(`document.querySelector('.cui-phone-sheet__sheet').matches(':popover-open') && `+phoneSheetSettled),
		chromedp.Click(chromedp.CSS(`.cui-phone-sheet__sheet a[href="#delta-navigation"]`)),
		waitFor(`location.hash === '#delta-navigation' && !document.querySelector('.cui-phone-sheet__sheet:popover-open')`),
		scrollSettled(`scrollY`),
		chromedptest.EvalInto(`(()=>{
			const bar = document.querySelector('`+outlineTrigger+`').getBoundingClientRect();
			const heading = document.getElementById('delta-navigation').getBoundingClientRect();
			return heading.top >= bar.bottom - 1 && heading.bottom <= innerHeight;
		})()`, &visible),
	); err != nil {
		t.Fatalf("phone outline jump: %v", err)
	}
	if !visible {
		t.Error("Delta navigation heading is not visible below the outline bar")
	}
}

func TestE2E_DocsIndex_OnThisPageBar(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	const barReady = `(() => {
		const docs = document.querySelector('` + docsTrigger + `');
		const outline = document.querySelector('` + outlineTrigger + `');
		if (docs.getAttribute('aria-label') !== 'Browse docs' || !outline.innerText.includes('On this page')) return false;
		const header = docs.closest('header').getBoundingClientRect();
		return Math.abs(header.bottom - outline.getBoundingClientRect().top) < 2 &&
			[docs, outline].every(control => {
				const rect = control.getBoundingClientRect();
				return rect.width >= 44 && rect.height >= 44 && rect.top >= 0 && rect.bottom <= innerHeight &&
					control.contains(document.elementFromPoint(rect.left + rect.width / 2, rect.top + rect.height / 2));
			});
	})()`
	if err := chromedp.Do(ctx,
		chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 320, Height: 568, DeviceScaleFactor: 1, Mobile: true}),
		chromedp.Navigate(base+"/docs/"),
		pageReady(),
		chromedp.WaitVisible(chromedp.CSS(outlineTrigger)),
		waitFor(barReady),
		chromedp.Click(chromedp.CSS(outlineTrigger)),
		waitFor(`document.querySelector('#doc-outline:popover-open') && `+phoneSheetSettled+` && Math.abs(document.getElementById('doc-outline').getBoundingClientRect().top - document.querySelector('`+outlineTrigger+`').getBoundingClientRect().bottom) < 1`),
		chromedp.Click(chromedp.CSS(`#doc-outline a[href="#data"]`)),
		waitFor(`!document.querySelector('#doc-outline:popover-open') && document.querySelector('#doc-outline a[href="#data"][aria-current]:not([aria-current="false"])') !== null`),
		scrollSettled(`scrollY`),
		waitFor(`(() => {
			const section = document.getElementById('data').getBoundingClientRect();
			return section.top >= document.querySelector('`+outlineTrigger+`').getBoundingClientRect().bottom - 1 && section.top < innerHeight;
		})()`),
		waitFor(barReady),
	); err != nil {
		t.Fatalf("docs index outline: %v", err)
	}
}
