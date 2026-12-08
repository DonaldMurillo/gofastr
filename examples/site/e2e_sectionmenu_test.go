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
)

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

// Desktop: the menu is a rail (trigger hidden, groups force-expanded) and the
// current item is highlighted with the primary-coloured left border.
func TestE2E_SectionMenu_DesktopRail(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t) // 1280×800 → ≥900px → rail mode

	var triggerDisplay, railDisplay, activeDot string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/docs/entity-declarations"),
		chromedp.WaitReady(chromedp.CSS(`[data-cui-comp="cui-section-menu"]`)),
		chromedptest.EvalInto(`getComputedStyle(document.querySelector('.cui-sheet-pill')).display`, &triggerDisplay),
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

// Mobile: the trigger opens the framework drawer. Asserts no layout shift, a
// scroll-locked backdrop, and close-on-outside-click (the two reported bugs).
func TestE2E_SectionMenu_MobileDrawer(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	const drawer = "components-section-menu"
	var viewportW, triggerTopBefore, triggerTopAfter float64
	var overflowClosed, overflowOpen, overflowAfterBackdrop string
	var backdropPresent bool

	if err := chromedp.Do(ctx,
		chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 375, Height: 812, DeviceScaleFactor: 1, Mobile: true}),
		chromedp.Navigate(base+"/components/dropdown"),
		chromedp.WaitReady(chromedp.CSS(`.cui-sheet-pill`)),
		pageReady(),
		chromedptest.EvalInto(`window.innerWidth`, &viewportW),
		chromedptest.EvalInto(`getComputedStyle(document.documentElement).overflow`, &overflowClosed),
		chromedptest.EvalInto(`document.querySelector('.cui-sheet-pill').getBoundingClientRect().top`, &triggerTopBefore),
		// Open the drawer.
		chromedp.Click(chromedp.CSS(`.cui-sheet-pill`)),
		sheetOpen(drawer), // lazy widget chrome + open
		chromedptest.EvalInto(`document.querySelector('.cui-sheet-pill').getBoundingClientRect().top`, &triggerTopAfter),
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
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	const drawer = "components-section-menu"

	var closeVisible bool
	var scrollBefore, scrollAfterOpen, scrollAfterClose float64
	var overflowAfterClose string
	// Use JS .click() (not chromedp.Click, which auto-scrolls the target into
	// view) so we measure the widget's own scroll behaviour, not the harness's.
	if err := chromedp.Do(ctx,
		chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 375, Height: 812, DeviceScaleFactor: 1, Mobile: true}),
		chromedp.Navigate(base+"/components/dropdown"),
		chromedp.WaitReady(chromedp.CSS(`.cui-sheet-pill`)),
		pageReady(),
		// Scroll the page down so an open/close scroll jump would be visible.
		chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, 600)`),
		scrolledTo("600"),
		chromedptest.EvalInto(`window.scrollY`, &scrollBefore),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('.cui-sheet-pill').click()`),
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
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	const drawer = "components-section-menu"

	var pathBefore, pathAfter, overflowAfter string
	if err := chromedp.Do(ctx,
		chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 375, Height: 812, DeviceScaleFactor: 1, Mobile: true}),
		chromedp.Navigate(base+"/components/dropdown"),
		chromedp.WaitReady(chromedp.CSS(`.cui-sheet-pill`)),
		pageReady(),
		chromedp.Click(chromedp.CSS(`.cui-sheet-pill`)),
		sheetOpen(drawer),
		chromedptest.EvalInto(`location.pathname`, &pathBefore),
		// Tap the "Overview" lead link inside the open drawer.
		chromedp.Click(chromedp.CSS(`[data-cui-widget="`+drawer+`"] .cui-section-menu__lead`)),
		// The SPA navigation lands and the drawer auto-closes.
		waitFor(`location.pathname!=='/components/dropdown'&&getComputedStyle(document.documentElement).overflow!=='hidden'`),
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

// Mobile: the pill names the current page and its group, the sheet opens
// on that page's group, and typing in the sheet's filter narrows the list.
func TestE2E_SectionMenu_PillAndSheetFilter(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	const drawer = "components-section-menu"
	sheet := `[data-cui-widget="` + drawer + `"]`

	var pill, openGroup, shown string
	if err := chromedp.Do(ctx,
		chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 390, Height: 844, DeviceScaleFactor: 1, Mobile: true}),
		chromedp.Navigate(base+"/components/tabs"),
		chromedp.WaitReady(chromedp.CSS(`.cui-sheet-pill`)),
		pageReady(),
		waitFor(`(()=>{const b=document.querySelector('.cui-sheet-pill');return b.querySelector('.cui-sheet-pill__label').textContent+'|'+b.querySelector('.cui-sheet-pill__detail').textContent})()==='Tabs|Navigation'`),
		chromedptest.EvalInto(`(()=>{const b=document.querySelector('.cui-sheet-pill');return b.querySelector('.cui-sheet-pill__label').textContent+'|'+b.querySelector('.cui-sheet-pill__detail').textContent})()`, &pill),
		chromedp.Click(chromedp.CSS(`.cui-sheet-pill`)),
		sheetOpen(drawer),
		waitFor(`[...document.querySelectorAll('`+sheet+` details[open] .cui-section-menu__group-label')].map(e=>e.textContent).join('|')==='Navigation'`),
		chromedptest.EvalInto(`[...document.querySelectorAll('`+sheet+` details[open] .cui-section-menu__group-label')].map(e=>e.textContent).join('|')`, &openGroup),
		chromedp.SendKeys(chromedp.CSS(sheet+` .cui-section-menu__filter-input`), "datefield"),
		waitFor(`[...document.querySelectorAll('`+sheet+` .cui-section-menu__link')].filter(a=>a.getClientRects().length).map(a=>a.textContent).join('|')==='DateField'`),
		chromedptest.EvalInto(`[...document.querySelectorAll('`+sheet+` .cui-section-menu__link')].filter(a=>a.getClientRects().length).map(a=>a.textContent).join('|')`, &shown),
	); err != nil {
		t.Fatalf("pill + sheet filter: %v", err)
	}
	if pill != "Tabs|Navigation" {
		t.Errorf("pill = %q, want Tabs|Navigation", pill)
	}
	if openGroup != "Navigation" {
		t.Errorf("sheet opened groups %q, want only Navigation", openGroup)
	}
	if shown != "DateField" {
		t.Errorf(`filter "datefield" shows %q, want DateField`, shown)
	}
}

// Mobile: a finger swipe on the open sheet scrolls its list, and a drag
// down on the handle bar still closes it. The sheet root is its own
// scroller, so a touch-action: none on it leaves the browser no pan to
// perform and the list never moves; the handle keeps its own none so
// the drag reaches the runtime instead of becoming a scroll.
func TestE2E_SectionMenu_SheetTouchScrolls(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	sheet := `document.querySelector('[data-cui-widget="docs-section-menu"]')`

	var overflow, scrolled, control float64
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
		chromedp.WaitReady(chromedp.CSS(`.cui-sheet-pill`)),
		pageReady(),
		// Control: the same swipe on the page itself. A browser build that
		// cannot synthesize a touch scroll (CI's Linux Chrome moved neither
		// the page nor the sheet) leaves this at 0.
		chromedptest.Send(input.SynthesizeScrollGesture, input.SynthesizeScrollGestureParams{X: 195, Y: 500, YDistance: -200, GestureSourceType: input.GestureSourceTypeTouch, PreventFling: new(false)}),
		// The page may legitimately not move (a browser that cannot
		// synthesize touch scrolls), so wait for scrollY to settle.
		scrollSettled(`scrollY`),
		chromedptest.EvalInto(`(()=>{const y=scrollY;scrollTo(0,0);return y})()`, &control),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('.cui-sheet-pill').click()`),
		sheetOpen("docs-section-menu"),
		chromedptest.EvalInto(`(()=>{const s=`+sheet+`;return s.scrollHeight-s.clientHeight})()`, &overflow),
		chromedptest.EvalInto(`getComputedStyle(`+sheet+`).touchAction`, &rootTouch),
		chromedptest.EvalInto(`getComputedStyle(`+sheet+`.querySelector('.cui-widget-drag-handle')).touchAction`, &handleTouch),
		chromedptest.Send(input.SynthesizeScrollGesture, input.SynthesizeScrollGestureParams{X: 195, Y: 500, YDistance: -200, GestureSourceType: input.GestureSourceTypeTouch, PreventFling: new(false)}),
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			if control < 100 {
				return chromedp.Do(ctx, scrollSettled(sheet+`.scrollTop`))
			}
			return chromedp.Do(ctx, waitFor(sheet+`.scrollTop>=100`))
		}),
		chromedptest.EvalInto(sheet+`.scrollTop`, &scrolled),
		chromedptest.EvalInto(`(()=>{const s=`+sheet+`;s.scrollTop=0;const r=s.querySelector('.cui-widget-drag-handle').getBoundingClientRect();return [r.left+r.width/2,r.top+r.height/2]})()`, &handle),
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

// Hub pages on a phone: the on-this-page list folds into the same pill,
// which names the concept in view and opens the list as a sheet; a
// tapped entry closes the sheet and jumps to its section.
func TestE2E_HubTOC_PhonePill(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	const label = `document.querySelector('.cui-sheet-pill__label').textContent`
	const open = `document.querySelector('.cui-phone-sheet__sheet').matches(':popover-open')`

	var aside, pill, opened, entries string
	var closed bool
	var jumped float64
	if err := chromedp.Do(ctx,
		chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 390, Height: 844, DeviceScaleFactor: 1, Mobile: true}),
		chromedp.Navigate(base+"/framework"),
		chromedp.WaitReady(chromedp.CSS(`.cui-sheet-pill`)),
		pageReady(),
		chromedptest.EvalInto(`(()=>{const a=document.querySelector('.fui-content-row__aside');return Math.round(a.getBoundingClientRect().height)+'|'+getComputedStyle(a).borderTopWidth})()`, &aside),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('migrations').scrollIntoView()`),
		waitFor(label+`==='Migrations'`),
		chromedptest.EvalInto(label, &pill),
		chromedp.Click(chromedp.CSS(`.cui-sheet-pill`)),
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
	if aside != "0|0px" {
		t.Errorf("stacked aside height|rule = %s, want 0|0px", aside)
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

// The docs index on a phone keeps both navigations: the docs nav's pill
// floats alone at the bottom, and the on-this-page rail folds into a
// bar pinned under the site header. The bar names the intent in view,
// drops the rail from under the header, and a tapped entry closes it
// and lands below the bar.
func TestE2E_DocsIndex_OnThisPageBar(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	const bar = `document.querySelector('.cui-sheet-pill--bar')`
	const open = `document.querySelector('.cui-phone-sheet__sheet').matches(':popover-open')`

	var layout, pinned, opened, landed string
	if err := chromedp.Do(ctx,
		chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 390, Height: 844, DeviceScaleFactor: 1, Mobile: true}),
		chromedp.Navigate(base+"/docs/"),
		chromedp.WaitReady(chromedp.CSS(`.cui-sheet-pill--bar`)),
		pageReady(),
		chromedptest.EvalInto(`(()=>{
			const floating=[...document.querySelectorAll('.cui-sheet-pill')].filter(p=>getComputedStyle(p).position==='fixed');
			const rail=document.querySelector('[data-cui-comp="ui-anchored-rail"]').getClientRects().length;
			return 'floating='+floating.length+' docs pill='+!!floating[0]?.closest('[data-cui-comp="cui-section-menu"]')+' rail boxes='+rail;
		})()`, &layout),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('serving').scrollIntoView()`),
		waitFor(`(()=>{const b=`+bar+`, h=document.querySelector('header').getBoundingClientRect();
			const top=b.getBoundingClientRect().top;
			return (Math.round(top)===parseFloat(getComputedStyle(b).top) && top<=h.bottom)+'|'+b.textContent.replace(/\s+/g,' ').trim()})()==='true|On this page: Auth, HTTP & batteries'`),
		chromedptest.EvalInto(`(()=>{const b=`+bar+`, h=document.querySelector('header').getBoundingClientRect();
			const top=b.getBoundingClientRect().top;
			return (Math.round(top)===parseFloat(getComputedStyle(b).top) && top<=h.bottom)+'|'+b.textContent.replace(/\s+/g,' ').trim()})()`, &pinned),
		chromedp.Evaluate[chromedp.Void](bar+`.click()`),
		waitFor(`(`+open+`+'|'+document.querySelector('.cui-phone-sheet .cui-sheet-head__title').textContent+'|'+
			Math.round(document.querySelector('.cui-phone-sheet__sheet').getBoundingClientRect().top - `+bar+`.getBoundingClientRect().bottom))==='true|On this page|0'&&`+phoneSheetSettled),
		chromedptest.EvalInto(open+`+'|'+document.querySelector('.cui-phone-sheet .cui-sheet-head__title').textContent+'|'+
			Math.round(document.querySelector('.cui-phone-sheet__sheet').getBoundingClientRect().top - `+bar+`.getBoundingClientRect().bottom)`, &opened),
		chromedp.Click(chromedp.CSS(`.cui-phone-sheet__sheet a[href="#data"]`)),
		waitFor(`(()=>{const b=`+bar+`.getBoundingClientRect(), s=document.getElementById('data').getBoundingClientRect();
			return `+open+`+'|'+(s.top>=b.bottom)+'|'+`+bar+`.querySelector('.cui-sheet-pill__label').textContent})()==='false|true|Data & entities'`),
		chromedptest.EvalInto(`(()=>{const b=`+bar+`.getBoundingClientRect(), s=document.getElementById('data').getBoundingClientRect();
			return `+open+`+'|'+(s.top>=b.bottom)+'|'+`+bar+`.querySelector('.cui-sheet-pill__label').textContent})()`, &landed),
	); err != nil {
		t.Fatalf("docs index bar: %v", err)
	}
	if layout != "floating=1 docs pill=true rail boxes=0" {
		t.Errorf("phone layout: %s", layout)
	}
	if pinned != "true|On this page: Auth, HTTP & batteries" {
		t.Errorf("bar pinned under the header|text = %q", pinned)
	}
	if opened != "true|On this page|0" {
		t.Errorf("sheet open|title|top below the bar's bottom = %q", opened)
	}
	if landed != "false|true|Data & entities" {
		t.Errorf("after tapping Data & entities: open|below bar|label = %q", landed)
	}
}
