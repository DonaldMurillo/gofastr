package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"golang.org/x/net/html"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

const (
	docsTrigger       = `header [data-cui-open="docs-section-menu"]`
	outlineTrigger    = `button[popovertarget="doc-outline"]:not([popovertargetaction])`
	phoneSheetSettled = `document.querySelector('.cui-phone-sheet__sheet').getAnimations({subtree:true}).every(a=>a.playState!=='running')`
	catalogDetail     = "/examples/catalog/kettle"
)

func mobileEmulate(w, h int64) chromedp.Action[chromedp.Void] {
	return chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{
		Width: w, Height: h, DeviceScaleFactor: 1, Mobile: true,
	})
}

func sheetOpen(name string) chromedp.Action[chromedp.Void] {
	return waitFor(`(()=>{const w=document.querySelector('[data-cui-widget="` + name + `"]');
		if(!w||!w.isConnected||w.hidden)return false;
		const l=document.querySelector('link[data-cui-style="` + name + `"]');
		if(l&&!l.sheet)return false;
		if(getComputedStyle(document.documentElement).overflow!=='hidden')return false;
		return w.getAnimations({subtree:true}).every(a=>a.playState!=='running')})()`)
}

func sheetClosed(name string) chromedp.Action[chromedp.Void] {
	return waitFor(`!document.querySelector('[data-cui-widget="` + name + `"]:modal')&&getComputedStyle(document.documentElement).overflow!=='hidden'`)
}

func scrolledTo(y string) chromedp.Action[chromedp.Void] {
	return waitFor(`Math.abs(scrollY-Math.min(` + y + `,document.documentElement.scrollHeight-innerHeight))<1`)
}

func scrollSettled(js string) chromedp.Action[chromedp.Void] {
	return chromedp.Steps(
		evalVoid(`delete window.__scrollSettle`),
		waitFor(`(()=>{const v=`+js+`,s=window.__scrollSettle||(window.__scrollSettle={v:NaN,n:0});if(s.v===v){s.n++}else{s.v=v;s.n=1}return s.n>=6})()`),
	)
}

func jsString(s string) string {
	b := strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `'`, `\'`)
	return "'" + b + "'"
}

func sectionLayerClick(selector string) chromedp.Action[chromedp.Void] {
	return chromedp.Steps(
		evalVoid(`window.__sectionNavDone = false; window.addEventListener('gofastr:navigate', () => { window.__sectionNavDone = true; }, {once: true}); document.querySelector(`+jsString(selector)+`).click()`),
		chromedp.Poll[chromedp.Void](`window.__sectionNavDone === true`),
	)
}

func sectionLayerNav(t *testing.T, from, keep, click, probe string) (string, bool, string) {
	t.Helper()
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	mustDo(t, ctx,
		chromedp.Navigate(base+from),
		chromedp.WaitReady(chromedp.CSS(keep)),
		waitFor(`!!(window.__gofastr && window.__gofastr.loadedModules)`),
		evalVoid(`document.querySelector(`+jsString(keep)+`).__keepTag = 1`),
		sectionLayerClick(click),
	)
	return evalStr(t, ctx, `location.pathname`),
		evalBool(t, ctx, `(document.querySelector(`+jsString(keep)+`) || {}).__keepTag === 1`),
		evalStr(t, ctx, `document.querySelector(`+jsString(probe)+`)?.textContent || ''`)
}

// ─── Section menu & phone navigation ─────────────────────────────────────────

func TestE2E_SectionMenu_DesktopRail(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	mustDo(t, ctx,
		chromedp.Navigate(base+"/docs/entity-declarations"),
		chromedp.WaitReady(chromedp.CSS(`[data-cui-comp="cui-section-menu"]`)),
		chromedp.WaitReady(chromedp.CSS(`.cui-section-menu__rail a.cui-section-menu__link[href="/docs/entity-declarations"][aria-current="page"]`)),
	)
	if d := evalStr(t, ctx, `document.querySelector('`+docsTrigger+`').checkVisibility() ? 'visible' : 'none'`); d != "none" {
		t.Errorf("desktop: mobile trigger must be hidden, got display=%q", d)
	}
	if d := evalStr(t, ctx, `getComputedStyle(document.querySelector('.cui-section-menu__rail')).display`); d == "none" {
		t.Errorf("desktop: rail must be visible, got display=%q", d)
	}
	dot := evalStr(t, ctx, `(()=>{const s=getComputedStyle(document.querySelector('.cui-section-menu__rail .cui-section-menu__link[aria-current="page"]'),'::before');return s.width+' '+s.backgroundColor})()`)
	if !strings.HasPrefix(dot, "6px ") || strings.Contains(dot, ", 0)") {
		t.Errorf("active item should carry a 6px coloured dot, got %q", dot)
	}
}

func TestE2E_SectionMenu_RailRefocusesOnInPageLink(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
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
	ctx, base := e2eVisit(t, "/components/link",
		waitFor(inView("/components/link")),
		clickCSS(`#example a[href="/components/form"]`),
		waitFor(`location.pathname === '/components/form'`),
		waitFor(inView("/components/form")),
	)
	mustDo(t, ctx,
		chromedp.Navigate(base+"/components/link"), pageReady(),
		clickCSS(`#headless a[href="/headless/button"]`),
		waitFor(`location.pathname === '/headless/button'`),
		waitFor(inView("/headless/button")),
	)
}

func TestE2E_SectionMenu_MobileDrawer(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	const drawer = "docs-section-menu"
	mustDo(t, ctx, mobileEmulate(375, 812), chromedp.Navigate(base+"/components/dropdown"), chromedp.WaitReady(chromedp.CSS(docsTrigger)), pageReady())
	if w := evalFloat(t, ctx, `window.innerWidth`); w > 900 {
		t.Fatalf("viewport emulation failed: innerWidth=%.0f", w)
	}
	ovClosed := evalStr(t, ctx, `getComputedStyle(document.documentElement).overflow`)
	topBefore := evalFloat(t, ctx, `document.querySelector('`+docsTrigger+`').getBoundingClientRect().top`)
	mustDo(t, ctx, clickCSS(docsTrigger), sheetOpen(drawer))
	topAfter := evalFloat(t, ctx, `document.querySelector('`+docsTrigger+`').getBoundingClientRect().top`)
	ovOpen := evalStr(t, ctx, `getComputedStyle(document.documentElement).overflow`)
	backdrop := evalBool(t, ctx, `!!document.querySelector('[data-cui-widget="`+drawer+`"]:modal')`)
	mustDo(t, ctx, chromedp.MouseClickXY(187, 60), sheetClosed(drawer))
	ovAfter := evalStr(t, ctx, `getComputedStyle(document.documentElement).overflow`)
	if d := topAfter - topBefore; d > 1 || d < -1 {
		t.Errorf("opening the drawer shifted the trigger by %.1fpx (layout shift)", d)
	}
	if ovClosed == "hidden" {
		t.Errorf("background scroll should not be locked before opening, got %q", ovClosed)
	}
	if ovOpen != "hidden" {
		t.Errorf("opening the drawer should lock background scroll, got overflow=%q", ovOpen)
	}
	if !backdrop {
		t.Error("drawer should render a backdrop")
	}
	if ovAfter == "hidden" {
		t.Errorf("clicking the backdrop must close the drawer; overflow still %q", ovAfter)
	}
}

func TestE2E_SectionMenu_CloseButtonAndScrollPreserved(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	const drawer = "docs-section-menu"
	mustDo(t, ctx, mobileEmulate(375, 812), chromedp.Navigate(base+"/components/dropdown"), chromedp.WaitReady(chromedp.CSS(docsTrigger)), pageReady(),
		evalVoid(`window.scrollTo(0, 600)`), scrolledTo("600"))
	sBefore := evalFloat(t, ctx, `window.scrollY`)
	mustDo(t, ctx, evalVoid(`document.querySelector('`+docsTrigger+`').click()`), sheetOpen(drawer))
	sOpen := evalFloat(t, ctx, `window.scrollY`)
	closeVis := evalBool(t, ctx, `(()=>{const b=document.querySelector('[data-cui-widget="`+drawer+`"] .cui-sheet-head__close');return !!b && b.getBoundingClientRect().width>0})()`)
	mustDo(t, ctx, evalVoid(`document.querySelector('[data-cui-widget="`+drawer+`"] .cui-sheet-head__close').click()`), sheetClosed(drawer))
	sClose := evalFloat(t, ctx, `window.scrollY`)
	ovClose := evalStr(t, ctx, `getComputedStyle(document.documentElement).overflow`)
	if !closeVis {
		t.Error("the drawer must show a visible × close button")
	}
	if ovClose == "hidden" {
		t.Errorf("the × button must close the drawer; overflow=%q", ovClose)
	}
	if d := sOpen - sBefore; d > 1 || d < -1 {
		t.Errorf("opening the drawer scrolled the page by %.0fpx", d)
	}
	if d := sClose - sBefore; d > 1 || d < -1 {
		t.Errorf("closing the drawer scrolled the page by %.0fpx", d)
	}
}

func TestE2E_SectionMenu_DrawerClosesOnNav(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	const drawer = "docs-section-menu"
	mustDo(t, ctx, mobileEmulate(375, 812), chromedp.Navigate(base+"/components/"), chromedp.WaitReady(chromedp.CSS(docsTrigger)), pageReady(),
		waitFor(`!document.querySelector('`+outlineTrigger+`') && document.querySelector('`+docsTrigger+`').checkVisibility()`),
		clickCSS(docsTrigger), sheetOpen(drawer))
	before := evalStr(t, ctx, `location.pathname`)
	mustDo(t, ctx,
		clickCSS(`[data-cui-widget="`+drawer+`"] .cui-section-menu__lead`),
		waitFor(`location.pathname!=='/components/'&&getComputedStyle(document.documentElement).overflow!=='hidden'`),
		chromedp.WaitVisible(chromedp.CSS(outlineTrigger)), pageReady(),
	)
	if after := evalStr(t, ctx, `location.pathname`); after == before {
		t.Errorf("tapping a drawer link should navigate (before=%s after=%s)", before, after)
	}
	if ov := evalStr(t, ctx, `getComputedStyle(document.documentElement).overflow`); ov == "hidden" {
		t.Errorf("the drawer must auto-close after navigation; overflow=%q", ov)
	}
}

func TestE2E_PaletteKeepsDocsRailVisible(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/docs/auth",
		chromedp.WaitReady(chromedp.CSS(`[data-cui-comp="cui-section-menu"] .cui-section-menu__rail`)),
		evalVoid(`window.scrollTo(0, 1500)`), scrolledTo("1500"),
		clickCSS(`[data-cui-scope="docsite-header"] .cmd`), sheetOpen("site-command-palette"),
	)
	got := evalInto[struct {
		Display             string
		Top, Bottom, InnerH float64
	}](t, ctx, `(() => { const el = document.querySelector('.cui-section-menu__rail'), r = el.getBoundingClientRect(); return {display: getComputedStyle(el).display, top: r.top, bottom: r.bottom, innerH: window.innerHeight}; })()`)
	if got.Display == "none" {
		t.Fatal("rail display went none on palette open")
	}
	if got.Top > got.InnerH || got.Bottom < 0 {
		t.Errorf("opening the palette dislodged the sticky rail off-screen: top=%.0f bottom=%.0f innerHeight=%.0f", got.Top, got.Bottom, got.InnerH)
	}
}

func TestE2E_SectionMenu_Gallery(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	for _, width := range []int64{1280, 320} {
		ctx := siteBrowserCtx(t)
		menu := `.cui-section-menu__rail`
		mustDo(t, ctx, chromedp.EmulateViewport(width, 800), chromedp.Navigate(base+"/docs/overview"), pageReady())
		if width == 320 {
			menu = `[data-cui-widget="docs-section-menu"]`
			const toggle = `summary[aria-label="Components"]`
			mustDo(t, ctx, clickCSS(docsTrigger), sheetOpen(docsDrawer))
			aligned := evalBool(t, ctx, `(() => {
				const sheet = document.querySelector('`+menu+`'), toggle = sheet.querySelector('`+toggle+`');
				const linked = toggle.closest('.cui-section-menu__group'), plain = sheet.querySelector('details.cui-section-menu__group');
				const rect = (g, p) => g.querySelector('.cui-section-menu__' + p).getBoundingClientRect();
				return ['count', 'chevron'].every(p => Math.abs(rect(linked, p).right - rect(plain, p).right) < 1)
					&& rect(linked, 'group-summary').height === rect(plain, 'group-summary').height
					&& toggle.getBoundingClientRect().width >= 44
					&& rect(linked, 'group-label').right <= toggle.getBoundingClientRect().left;
			})()`)
			mustDo(t, ctx,
				clickCSS(menu+` `+toggle),
				clickCSS(menu+` .cui-section-menu__subgroup:has(a[href="/components/button"]) > summary`),
				chromedp.WaitVisible(chromedp.CSS(menu+` details[open] a[href="/components/button"]`)),
				clickCSS(menu+` `+toggle),
				waitFor(`!document.querySelector('`+menu+` `+toggle+`').parentElement.open && location.pathname === '/docs/overview'`),
			)
			if !aligned {
				t.Error("Components must align with other group rows and keep an independent 44px toggle")
			}
		}
		mustDo(t, ctx,
			sendCSS(menu+` .cui-section-menu__filter-input`, "components"),
			clickCSS(menu+` a.cui-section-menu__group-label[href="/components/"]`),
			waitFor(`location.pathname === '/components/' && !document.querySelector('[data-cui-widget="docs-section-menu"]:modal')`),
			chromedp.WaitReady(chromedp.CSS(`.cui-section-menu__rail a[href="/components/"][aria-current="page"]`)),
		)
	}
}

func TestE2E_SectionMenu_CurrentPageAndSheetFilter(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	const drawer = "docs-section-menu"
	sheet := `[data-cui-widget="` + drawer + `"]`
	sheetTop := `document.querySelector('` + sheet + `').getBoundingClientRect().top`
	mustDo(t, ctx, mobileEmulate(390, 844), chromedp.Navigate(base+"/components/tabs"), chromedp.WaitReady(chromedp.CSS(docsTrigger)), pageReady(),
		clickCSS(docsTrigger), sheetOpen(drawer), waitFor(`!!document.querySelector('`+sheet+` details[open] a[aria-current="page"]')`))
	openGroup := evalStr(t, ctx, `[...document.querySelectorAll('`+sheet+` details[open]')].map(el=>el.matches('.cui-section-menu__subgroup') ? el.querySelector('summary').textContent : el.closest('.cui-section-menu__group').querySelector('.cui-section-menu__group-label').textContent).join('|')`)
	current := evalStr(t, ctx, `document.querySelector('`+sheet+` details[open] a[aria-current="page"]').textContent.trim()`)
	before := evalFloat(t, ctx, sheetTop)
	mustDo(t, ctx, sendCSS(sheet+` .cui-section-menu__filter-input`, "datefield"),
		waitFor(`[...document.querySelectorAll('`+sheet+` .cui-section-menu__link')].filter(a=>a.getClientRects().length).map(a=>a.textContent).join('|')==='DateField'`))
	after := evalFloat(t, ctx, sheetTop)
	shown := evalStr(t, ctx, `[...document.querySelectorAll('`+sheet+` .cui-section-menu__link')].filter(a=>a.getClientRects().length).map(a=>a.textContent).join('|')`)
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
		t.Errorf("sheet moved down from %.1f to %.1f with one match", before, after)
	}
}

func TestE2E_SectionMenu_SheetTouchScrolls(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	sheet := `document.querySelector('[data-cui-widget="docs-section-menu"]')`
	list := sheet + `.querySelector('.cui-slot-scroll')`
	closeTop := `(()=>{const s=` + sheet + `;return s.querySelector('.cui-sheet-head__close').getBoundingClientRect().top-s.getBoundingClientRect().top})()`
	swipe := chromedptest.Send(input.SynthesizeScrollGesture, input.SynthesizeScrollGestureParams{X: 195, Y: 500, YDistance: -200, GestureSourceType: input.GestureSourceTypeTouch, PreventFling: new(false)})
	mustDo(t, ctx,
		mobileEmulate(390, 844),
		chromedptest.Send(emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: true}),
		chromedp.Navigate(base+"/docs"), chromedp.WaitReady(chromedp.CSS(docsTrigger)), pageReady(),
		swipe, scrollSettled(`scrollY`),
	)
	control := evalFloat(t, ctx, `(()=>{const y=scrollY;scrollTo(0,0);return y})()`)
	mustDo(t, ctx,
		evalVoid(`document.querySelector('`+docsTrigger+`').click()`), sheetOpen("docs-section-menu"),
		evalVoid(`document.querySelector('[data-cui-widget="docs-section-menu"] a[href="/docs/auth"]').closest('details').open=true`),
	)
	overflow := evalFloat(t, ctx, `(()=>{const s=`+list+`;return s.scrollHeight-s.clientHeight})()`)
	closeBefore := evalFloat(t, ctx, closeTop)
	rootTouch := evalStr(t, ctx, `getComputedStyle(`+sheet+`).touchAction`)
	handleTouch := evalStr(t, ctx, `getComputedStyle(`+sheet+`.querySelector('.cui-widget-drag-handle')).touchAction`)
	mustDo(t, ctx, swipe)
	if control < 100 {
		mustDo(t, ctx, scrollSettled(list+`.scrollTop`))
	} else {
		mustDo(t, ctx, waitFor(list+`.scrollTop>=100`))
	}
	scrolled := evalFloat(t, ctx, list+`.scrollTop`)
	mustDo(t, ctx, scrollSettled(list+`.scrollTop`), evalVoid(list+`.scrollTop=300`), waitFor(list+`.scrollTop>=300`))
	closeAfter := evalFloat(t, ctx, closeTop)
	sheetScroll := evalFloat(t, ctx, sheet+`.scrollTop`)
	mustDo(t, ctx, evalVoid(list+`.scrollTop=0`), waitFor(list+`.scrollTop===0`))
	handle := evalInto[[]float64](t, ctx, `(()=>{const r=`+sheet+`.querySelector('.cui-widget-drag-handle').getBoundingClientRect();return [r.left+r.width/2,r.top+r.height/2]})()`)
	if overflow < 200 {
		t.Fatalf("the docs sheet overflows by %.0fpx", overflow)
	}
	if rootTouch == "none" {
		t.Error("sheet root has touch-action: none")
	}
	if handleTouch != "none" {
		t.Errorf("drag handle touch-action = %q, want none", handleTouch)
	}
	if closeAfter != closeBefore || sheetScroll != 0 {
		t.Errorf("scrolling list moved close button %.0fpx -> %.0fpx (sheet scrollTop %.0f)", closeBefore, closeAfter, sheetScroll)
	}
	if control >= 100 && scrolled < 100 {
		t.Errorf("a 200px swipe scrolled the sheet %.0fpx", scrolled)
	}
	touch := func(typ input.DispatchTouchEventType, y float64) chromedp.Action[chromedp.Void] {
		pts := []*input.TouchPoint{}
		if typ != input.DispatchTouchEventTypeTouchEnd {
			pts = append(pts, &input.TouchPoint{X: handle[0], Y: y})
		}
		return chromedptest.Send(input.DispatchTouchEvent, input.DispatchTouchEventParams{Type: typ, TouchPoints: pts})
	}
	steps := []chromedp.Action[chromedp.Void]{touch(input.DispatchTouchEventTypeTouchStart, handle[1])}
	for i := 1; i <= 6; i++ {
		steps = append(steps, touch(input.DispatchTouchEventTypeTouchMove, handle[1]+float64(i)*25), chromedp.Sleep(16*time.Millisecond))
	}
	steps = append(steps, touch(input.DispatchTouchEventTypeTouchEnd, 0), waitFor(`getComputedStyle(document.documentElement).overflow!=='hidden'`))
	mustDo(t, ctx, steps...)
	if evalStr(t, ctx, `getComputedStyle(document.documentElement).overflow`) == "hidden" {
		t.Error("a 150px drag down on the handle left the sheet open")
	}
}

func TestE2E_HubTOC_PhoneSheet(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	const label = `document.querySelector('` + outlineTrigger + ` .cui-sheet-pill__label').textContent`
	const open = `document.querySelector('.cui-phone-sheet__sheet').matches(':popover-open')`
	mustDo(t, ctx, mobileEmulate(390, 844), chromedp.Navigate(base+"/framework"), chromedp.WaitReady(chromedp.CSS(outlineTrigger)), pageReady(),
		evalVoid(`document.getElementById('migrations').scrollIntoView()`),
		waitFor(`document.querySelector('#doc-outline a[href="#migrations"][aria-current]:not([aria-current="false"])') !== null`),
		waitFor(label+`==='Migrations'`),
	)
	if pill := evalStr(t, ctx, label); pill != "Migrations" {
		t.Errorf("pill = %q with Migrations in view", pill)
	}
	mustDo(t, ctx, clickCSS(outlineTrigger), waitFor(open+`+'|'+document.querySelector('.cui-sheet-head__title').textContent==='true|On this page'&&`+phoneSheetSettled))
	if opened := evalStr(t, ctx, open+`+'|'+document.querySelector('.cui-sheet-head__title').textContent`); opened != "true|On this page" {
		t.Errorf("sheet open|title = %q", opened)
	}
	if entries := evalStr(t, ctx, `[...document.querySelectorAll('.cui-phone-sheet__sheet .fui-toc__link')].map(a=>a.textContent).slice(0,2).join('|')`); entries != "Components|Theming" {
		t.Errorf("sheet entries start %q, want Components|Theming", entries)
	}
	mustDo(t, ctx, clickCSS(`.cui-phone-sheet__sheet a[href="#auth"]`), waitFor(`!(`+open+`)&&Math.abs(document.getElementById('auth').getBoundingClientRect().top)<=200`))
	if !evalBool(t, ctx, `!(`+open+`)`) || evalFloat(t, ctx, `Math.abs(document.getElementById('auth').getBoundingClientRect().top)`) > 200 {
		t.Error("after tapping Auth: sheet did not close or Auth section not near top")
	}
}

func checkPhoneCodeFits(t *testing.T, ctx context.Context, base, path string) {
	t.Helper()
	mustDo(t, ctx, mobileEmulate(320, 568), chromedp.Navigate(base+path), pageReady())
	res := evalInto[struct {
		Install, Tabs  bool
		Clipped, Width int
	}](t, ctx, `(()=>{
		document.querySelector('#tour-dev summary')?.click();
		const fits = el => !!el && el.clientWidth > 0 && el.scrollWidth <= el.clientWidth;
		const cmd = [...document.querySelectorAll('pre')].find(b => b.textContent.includes('go install github.com/DonaldMurillo/gofastr/cmd/gofastr@'));
		return {install: fits(cmd), tabs: fits(document.querySelector('.fui-code-tabs__nav')), clipped: [...document.querySelectorAll('.fui-code-block__head')].filter(h => h.clientWidth && !fits(h)).length, width: document.documentElement.scrollWidth};
	})()`)
	if path == "/philosophy" || path == "/docs/overview" {
		vis := evalBool(t, ctx, `(()=>{const l = document.querySelector('[data-cui-comp="ui-markdown"] a[href="/get-started"]'), b = l?.getBoundingClientRect(); return !!b && b.bottom <= innerHeight && l.contains(document.elementFromPoint(b.left+5, b.top+5));})()`)
		err := chromedp.Do(ctx, clickCSS(`[data-cui-comp="ui-markdown"] a[href="/get-started"]`), waitFor(`location.pathname === '/get-started' && document.querySelector('h1')?.textContent.trim() === 'Get started'`))
		if err != nil || !vis || res.Install {
			t.Errorf("%s: expected one visible shortcut instead of installation, visible=%v install=%v err=%v", path, vis, res.Install, err)
		}
	}
	if (path == "/" || path == "/get-started") && !res.Install {
		t.Errorf("%s: install command missing or clipped at 320px", path)
	}
	if path == "/" && !res.Tabs {
		t.Error("homepage example tabs do not fit at 320px")
	}
	if res.Clipped != 0 || res.Width > 320 {
		t.Errorf("%s at 320px: %d clipped code headers, page width %d", path, res.Clipped, res.Width)
	}
}

func TestE2E_PhoneCodeFits(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	for _, path := range []string{"/", "/philosophy", "/docs/overview", "/get-started", "/examples"} {
		checkPhoneCodeFits(t, ctx, base, path)
	}
}

func TestE2E_PhoneOpeningOutlinesFit(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	for _, path := range []string{"/docs/overview", "/philosophy", "/docs/browser-runtime", "/get-started", "/docs/building-with-agents", "/docs/project-structure", "/docs/ui-getting-started"} {
		mustDo(t, ctx, chromedp.EmulateViewport(320, 568), chromedp.Navigate(base+path), pageReady())
		if !evalBool(t, ctx, `(() => { const l = document.querySelector('`+outlineTrigger+` .cui-sheet-pill__label'); return !!l?.clientWidth && l.scrollWidth <= l.clientWidth; })()`) {
			t.Errorf("%s: opening outline missing or clipped at 320px", path)
		}
	}
}

func TestE2E_GetStartedOutlineFocus(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/get-started",
		chromedp.Focus(`nav[aria-label="On this page"] a[href="#install-gofastr"]`),
		chromedptest.PressEnter(), waitFor(`location.hash === '#install-gofastr'`),
	)
	focused := evalBool(t, ctx, `document.activeElement.matches('section#install-gofastr')`)
	mustDo(t, ctx, chromedp.KeyEvent(kb.Tab))
	inside := evalBool(t, ctx, `document.activeElement.matches('#install-gofastr button')`)
	if !focused || !inside {
		t.Errorf("Enter focused installation section: %t; Tab reached copy button: %t", focused, inside)
	}
}

func TestE2E_PhoneTutorialBookmark(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	mustDo(t, ctx, chromedp.EmulateViewport(320, 568), chromedp.Navigate(base+"/get-started#s1"), pageReady(), scrollSettled(`scrollY`))
	if !evalBool(t, ctx, `(() => { const bar = document.querySelector('`+outlineTrigger+`').getBoundingClientRect(), h = document.querySelector('#install-gofastr h2').getBoundingClientRect(); return bar.height > 0 && h.top >= bar.bottom - 1 && h.bottom <= innerHeight; })()`) {
		t.Error("legacy #s1 bookmark must leave Install GoFastr visible below the phone outline")
	}
}

func TestE2E_PhoneMarkdownOutlineJump(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	mustDo(t, ctx, mobileEmulate(375, 739), chromedp.Navigate(base+"/"), pageReady(),
		clickCSS(`a[href="/docs/browser-runtime"]`), chromedp.WaitVisible(chromedp.CSS(outlineTrigger)),
		clickCSS(outlineTrigger), waitFor(`document.querySelector('.cui-phone-sheet__sheet').matches(':popover-open') && `+phoneSheetSettled),
		clickCSS(`.cui-phone-sheet__sheet a[href="#delta-navigation"]`),
		waitFor(`location.hash === '#delta-navigation' && !document.querySelector('.cui-phone-sheet__sheet:popover-open')`),
		scrollSettled(`scrollY`),
	)
	if !evalBool(t, ctx, `(()=>{const bar = document.querySelector('`+outlineTrigger+`').getBoundingClientRect(), h = document.getElementById('delta-navigation').getBoundingClientRect(); return h.top >= bar.bottom - 1 && h.bottom <= innerHeight;})()`) {
		t.Error("Delta navigation heading is not visible below the outline bar")
	}
}

func TestE2E_DocsIndex_OnThisPageBar(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	const barReady = `(() => {
		const docs = document.querySelector('` + docsTrigger + `'), outline = document.querySelector('` + outlineTrigger + `');
		if (docs.getAttribute('aria-label') !== 'Browse docs' || !outline.innerText.includes('On this page')) return false;
		const header = docs.closest('header').getBoundingClientRect();
		return Math.abs(header.bottom - outline.getBoundingClientRect().top) < 2 &&
			[docs, outline].every(c => { const r = c.getBoundingClientRect(); return r.width >= 44 && r.height >= 44 && r.top >= 0 && r.bottom <= innerHeight && c.contains(document.elementFromPoint(r.left + r.width/2, r.top + r.height/2)); });
	})()`
	mustDo(t, ctx, mobileEmulate(320, 568), chromedp.Navigate(base+"/docs/"), pageReady(),
		chromedp.WaitVisible(chromedp.CSS(outlineTrigger)), waitFor(barReady),
		clickCSS(outlineTrigger),
		waitFor(`document.querySelector('#doc-outline:popover-open') && `+phoneSheetSettled+` && Math.abs(document.getElementById('doc-outline').getBoundingClientRect().top - document.querySelector('`+outlineTrigger+`').getBoundingClientRect().bottom) < 1`),
		clickCSS(`#doc-outline a[href="#data"]`),
		waitFor(`!document.querySelector('#doc-outline:popover-open') && document.querySelector('#doc-outline a[href="#data"][aria-current]:not([aria-current="false"])') !== null`),
		scrollSettled(`scrollY`),
		waitFor(`(() => { const s = document.getElementById('data').getBoundingClientRect(); return s.top >= document.querySelector('`+outlineTrigger+`').getBoundingClientRect().bottom - 1 && s.top < innerHeight; })()`),
		waitFor(barReady),
	)
}

// ─── Section layers ──────────────────────────────────────────────────────────

func TestE2E_SectionLayers_HubKeepsFrameAndRefillsTOC(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	const layer = `[data-cui-layout-key="g:/:docs"]`
	path, kept, toc := sectionLayerNav(t, "/primitives", layer, `#where-next a[href="/framework"]`, layer+` [data-cui-comp="ui-toc"]`)
	if path != "/framework" {
		t.Fatalf("path after hub link = %q, want /framework", path)
	}
	if !kept {
		t.Error("the hub layer was rebuilt on hub→hub navigation")
	}
	mustContain(t, "toc after nav", toc, "Entities", "Migrations", "Theming")
}

func TestE2E_SectionLayers_PluginNavColumnKept(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	const nav = `[data-cui-layout-key="g:/:docs"] .cui-section-menu__rail`
	path, kept, h1 := sectionLayerNav(t, "/plugins", nav, `[data-cui-layout-key="g:/:docs"] article a[href="/plugins/mermaid"]`, `h1`)
	if path != "/plugins/mermaid" || !kept || h1 != "mermaid" {
		t.Fatalf("plugin nav: path=%q kept=%v h1=%q", path, kept, h1)
	}
}

func TestE2E_SectionLayers_ExamplesNavColumnKept(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	const nav = `[data-cui-layout-key="g:/:docs"] .cui-section-menu__rail`
	path, kept, h1 := sectionLayerNav(t, "/examples/workspace", nav, nav+` a[href="/examples/catalog"]`, `h1`)
	if path != "/examples/catalog" || !kept || h1 != "Catalog" {
		t.Fatalf("examples nav: path=%q kept=%v h1=%q", path, kept, h1)
	}
}

func TestE2E_SectionLayers_LeavingSectionDropsLayer(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	path, kept, _ := sectionLayerNav(t, "/plugins", `[data-cui-layout-key="g:/:docs"]`, `[data-cui-scope="docsite-header"] a[href="/"]`, `h1`)
	if path != "/" {
		t.Fatalf("path = %q, want /", path)
	}
	if kept {
		t.Error("the docs layer survived navigating home")
	}
}

func TestE2E_SectionLayers_DocsNavKeptAcrossDocs(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	_, dest, _ := findDocEntry("health-checks")
	const layer = `[data-cui-layout-key="g:/:docs"]`
	const rail = `nav[aria-label="Documentation sections"] .cui-section-menu__rail`
	destLink, list := rail+` a[href="/docs/`+dest.Slug+`"]`, rail+" > .cui-section-menu__body"
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	mustDo(t, ctx, chromedp.Navigate(base+"/docs/auth"), chromedp.WaitReady(chromedp.CSS(rail)), waitFor(`!!(window.__gofastr && window.__gofastr.loadedModules)`))
	scrollBefore := evalFloat(t, ctx, `(()=>{const r=document.querySelector(`+jsString(rail)+`); r.__keepTag=1; const l=document.querySelector(`+jsString(list)+`); document.querySelector(`+jsString(destLink)+`).scrollIntoView({block:'center'}); return l.scrollTop})()`)
	mustDo(t, ctx, sectionLayerClick(destLink), chromedp.Poll[chromedp.Void](`document.querySelector(`+jsString(rail+` a[aria-current="page"]`)+`)?.getAttribute('href') === `+jsString("/docs/"+dest.Slug)))
	if p := evalStr(t, ctx, `location.pathname`); p != "/docs/"+dest.Slug {
		t.Fatalf("path = %q, want /docs/%s", p, dest.Slug)
	}
	if !evalBool(t, ctx, `(document.querySelector(`+jsString(rail)+`) || {}).__keepTag === 1`) {
		t.Error("the docs nav was rebuilt on a doc-to-doc navigation")
	}
	if scrollBefore <= 0 {
		t.Fatalf("the docs rail's list did not scroll (scrollTop %v)", scrollBefore)
	}
	if sAfter := evalFloat(t, ctx, `(document.querySelector(`+jsString(list)+`) || {scrollTop: -1}).scrollTop`); sAfter != scrollBefore {
		t.Errorf("docs rail scrollTop = %v after nav, want %v", sAfter, scrollBefore)
	}
	if cur := evalStr(t, ctx, `document.querySelector(`+jsString(rail+` a[aria-current="page"]`)+`)?.getAttribute("href") || ""`); cur != "/docs/"+dest.Slug {
		t.Errorf("rail current link = %q, want /docs/%s", cur, dest.Slug)
	}
	if crumbs := evalStr(t, ctx, `document.querySelector(`+jsString(layer+` [data-cui-outlet$="#crumbs"]`)+`)?.textContent || ""`); !strings.Contains(crumbs, dest.Title) {
		t.Errorf("crumbs after nav = %q, want %q", crumbs, dest.Title)
	}
	if prev := evalStr(t, ctx, `document.querySelector(`+jsString(layer+` [data-cui-outlet$="#pager"] a`)+`)?.getAttribute("href") || ""`); prev != "/docs/dotenv" {
		t.Errorf("pager's first card = %q, want /docs/dotenv", prev)
	}
}

func TestE2E_SectionLayers_GuideToComponent(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	const rail = `nav[aria-label="Documentation sections"] .cui-section-menu__rail`
	path, kept, cur := sectionLayerNav(t, "/docs/overview", rail, rail+` a[href="/components/tabs"]`, rail+` [role="group"] a[aria-current="page"]`)
	if !kept || path != "/components/tabs" || strings.TrimSpace(cur) != "Tabs" {
		t.Fatalf("guide to component: kept=%v, path=%q, active=%q", kept, path, cur)
	}
}

func TestE2E_SectionLayers_PagerKeepsCurrentTopicVisible(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/",
		sectionLayerClick(`[data-cui-scope="docsite-footer"] a[href="/philosophy"]`),
		chromedp.WaitVisible(`.cui-section-menu__rail a[aria-current="page"]`), pageReady(),
		sectionLayerClick(`nav[aria-label="Docs pages"] a[href="/get-started"]`),
	)
	if !evalBool(t, ctx, `document.querySelector('.cui-section-menu__rail a[href="/get-started"][aria-current="page"]')?.checkVisibility() ?? false`) {
		t.Fatal("Next hid the current page in the Start here group")
	}
}

// ─── PaneHost deep-links, intercepting routes, modal popstate, search ────────

func paneHostOpenClass(h string) bool {
	i := strings.Index(h, `data-hui-panehost`)
	if i < 0 {
		return false
	}
	start, end := strings.LastIndex(h[:i], "<"), strings.Index(h[i:], ">")
	if start < 0 || end < 0 {
		return false
	}
	tag := h[start : i+end]
	k := strings.Index(tag, `class="`)
	if k < 0 {
		return false
	}
	val := tag[k+len(`class="`):]
	if j := strings.Index(val, `"`); j >= 0 {
		val = val[:j]
	}
	for _, tok := range strings.Fields(val) {
		if tok == "fui-pane-host--secondary-open" {
			return true
		}
	}
	return false
}

func fetchE2E(t *testing.T, base, path string) (int, http.Header, string) {
	t.Helper()
	res, err := http.Get(base + path)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, res.Header, string(b)
}

func TestWorkspaceDeepLinkRendersServerSide(t *testing.T) {
	t.Parallel()
	base := siteE2EServer(t)
	t.Run("open and filled", func(t *testing.T) {
		_, _, h := fetchE2E(t, base, "/examples/workspace?pane=secondary:4021")
		if !paneHostOpenClass(h) {
			t.Error("deep-linked pane did not render open")
		}
		mustContain(t, "open workspace", h, "SSO login", `data-hui-pane-deeplink="pane"`)
	})
	t.Run("no param renders closed", func(t *testing.T) {
		_, _, h := fetchE2E(t, base, "/examples/workspace")
		if paneHostOpenClass(h) {
			t.Error("pane rendered open without a deep link")
		}
		mustContain(t, "closed workspace", h, "Select a ticket")
	})
	t.Run("unknown ticket degrades", func(t *testing.T) {
		_, _, h := fetchE2E(t, base, "/examples/workspace?pane=secondary:not-a-ticket")
		if paneHostOpenClass(h) {
			t.Error("unknown key should not open the pane")
		}
		mustNotContain(t, "unknown ticket", h, "not-a-ticket")
	})
	t.Run("bogus slot degrades", func(t *testing.T) {
		_, _, h := fetchE2E(t, base, "/examples/workspace?pane=primary:4021")
		if paneHostOpenClass(h) {
			t.Error("primary is not an openable pane and must not deep-link")
		}
	})
}

func TestWorkspaceDeepLinkRoundTrip(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	const (
		paneParam = `new URL(location.href).searchParams.get('pane')`
		secOpen   = `document.querySelector('[data-hui-pane="secondary"]').hasAttribute('hidden') === false`
		terOpen   = `document.querySelector('[data-hui-pane="tertiary"]').hasAttribute('hidden') === false`
		detail    = `document.querySelector('[data-cui-signal="ws-ticket"]').textContent`
	)
	ctx, _ := e2eVisit(t, "/examples/workspace",
		chromedp.WaitVisible(`button[data-hui-pane-key="4021"]`),
		evalVoid(`document.querySelector('button[data-hui-pane-key="4021"]').click()`),
		waitFor(paneParam+` === 'secondary:4021' && `+secOpen+` && `+detail+`.includes('SSO login')`), pageReady(),
	)
	if evalStr(t, ctx, paneParam) != "secondary:4021" || !evalBool(t, ctx, secOpen) {
		t.Error("open did not record or show secondary:4021")
	}
	mustDo(t, ctx, evalVoid(`document.querySelector('[data-hui-pane-open-control="tertiary"]').click()`), waitFor(terOpen), pageReady())
	if p := evalStr(t, ctx, paneParam); p != "secondary:4021" {
		t.Errorf("unkeyed tertiary trigger changed the URL: pane=%q", p)
	}
	mustDo(t, ctx, evalVoid(`history.back()`), waitFor(`!`+paneParam+` && !(`+secOpen+`)`), pageReady())
	if evalStr(t, ctx, paneParam) != "" || evalBool(t, ctx, secOpen) {
		t.Error("Back did not clear URL or close pane")
	}
	mustDo(t, ctx, evalVoid(`history.forward()`), waitFor(paneParam+` === 'secondary:4021' && `+secOpen+` && `+detail+`.includes('SSO login')`), pageReady())
	if evalStr(t, ctx, paneParam) != "secondary:4021" || !evalBool(t, ctx, secOpen) || !strings.Contains(evalStr(t, ctx, detail), "SSO login") {
		t.Error("Forward did not restore URL, open pane, and replay content")
	}
}

func getCatalogDetail(t *testing.T, base string, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, base+catalogDetail, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", catalogDetail, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestInterceptRouteIsStillAPage(t *testing.T) {
	t.Parallel()
	base := siteE2EServer(t)
	t.Run("hard load renders the full page", func(t *testing.T) {
		resp, b := getCatalogDetail(t, base, nil)
		if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Gofastr-Overlay") != "" {
			t.Fatalf("status=%d overlay=%q", resp.StatusCode, resp.Header.Get("X-Gofastr-Overlay"))
		}
		mustContain(t, "hard load", b, "Pour-over kettle", "<html")
	})
	t.Run("server refuses an overlay from an undeclared origin", func(t *testing.T) {
		resp, _ := getCatalogDetail(t, base, map[string]string{"X-Gofastr-Navigate": "1", "X-Gofastr-Intercept": "1", "X-Gofastr-From": "/examples/workspace"})
		if got := resp.Header.Get("X-Gofastr-Overlay"); got != "" {
			t.Errorf("overlay granted from undeclared origin: %q", got)
		}
	})
	t.Run("server grants an overlay from the declared origin", func(t *testing.T) {
		resp, b := getCatalogDetail(t, base, map[string]string{"X-Gofastr-Navigate": "1", "X-Gofastr-Intercept": "1", "X-Gofastr-From": "/examples/catalog"})
		if got := resp.Header.Get("X-Gofastr-Overlay"); got != "drawer" {
			t.Fatalf("X-Gofastr-Overlay = %q, want drawer", got)
		}
		mustContain(t, "overlay drawer", b, `role="complementary"`, "Pour-over kettle")
	})
	t.Run("origin query string still matches", func(t *testing.T) {
		resp, _ := getCatalogDetail(t, base, map[string]string{"X-Gofastr-Navigate": "1", "X-Gofastr-Intercept": "1", "X-Gofastr-From": "/examples/catalog?page=2&sort=name"})
		if resp.Header.Get("X-Gofastr-Overlay") != "drawer" {
			t.Error("a paged list is still the declared origin")
		}
	})
	t.Run("plain partial is unchanged", func(t *testing.T) {
		resp, b := getCatalogDetail(t, base, map[string]string{"X-Gofastr-Navigate": "1"})
		if resp.Header.Get("X-Gofastr-Overlay") != "" {
			t.Error("overlay granted without the client asking")
		}
		mustNotContain(t, "partial", b, "<html")
	})
}

func TestInterceptOpensAsDrawerAndClosesToList(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	const overlay = `!!document.querySelector('[data-cui-intercept-overlay]')`
	const listAlive = `!!document.getElementById('catalog-list')`
	mustDo(t, ctx,
		chromedp.Navigate(base+"/examples/catalog"), chromedp.WaitVisible(`a[href="/examples/catalog/kettle"]`),
		clickCSS(`a[href="/examples/catalog/kettle"]`),
		waitFor(`location.pathname === '`+catalogDetail+`' && (document.querySelector('[data-cui-intercept-overlay]')?.textContent || '').includes('Pour-over kettle')`),
	)
	var urlOpen, urlClosed string
	mustDo(t, ctx, chromedptest.Into(&urlOpen, chromedp.Location()))
	if !evalBool(t, ctx, overlay) || !strings.Contains(urlOpen, catalogDetail) ||
		evalStr(t, ctx, `document.querySelector('[data-cui-intercept-overlay] > :last-child')?.getAttribute('data-cui-intercept-as') || ""`) != "drawer" ||
		!strings.Contains(evalStr(t, ctx, `document.querySelector('[data-cui-intercept-overlay]')?.textContent || ""`), "Pour-over kettle") ||
		!evalBool(t, ctx, listAlive) {
		t.Fatalf("overlay failed to open as drawer over live list (url=%q)", urlOpen)
	}
	mustDo(t, ctx, chromedp.KeyEvent(kb.Escape), waitFor(`location.pathname === '/examples/catalog' && !`+overlay), chromedptest.Into(&urlClosed, chromedp.Location()))
	if evalBool(t, ctx, overlay) || !strings.HasSuffix(urlClosed, "/examples/catalog") || !evalBool(t, ctx, listAlive) {
		t.Errorf("Escape close failed: overlay=%v url=%q list=%v", evalBool(t, ctx, overlay), urlClosed, evalBool(t, ctx, listAlive))
	}
}

func TestE2E_Modal_DeepLinkPopstateCloses(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	const modal = `!!document.querySelector('[data-cui-widget="site-demo-modal"]')`
	ctx, _ := e2eVisit(t, "/components/modal",
		chromedp.WaitVisible(`button[data-cui-open="site-demo-modal"][data-cui-deeplink]`),
		evalVoid(`document.querySelector('button[data-cui-open="site-demo-modal"][data-cui-deeplink]').click()`),
		waitFor(`location.search !== '' && `+modal),
	)
	urlOpen := evalStr(t, ctx, `location.search`)
	if !evalBool(t, ctx, modal) || urlOpen == "" {
		t.Fatalf("deep-linked modal did not open with search=%q", urlOpen)
	}
	mustDo(t, ctx, evalVoid(`window.__searchOpen = location.search; history.back()`), waitFor(`location.search !== window.__searchOpen && !`+modal), pageReady())
	if evalBool(t, ctx, modal) || evalStr(t, ctx, `location.search`) == urlOpen {
		t.Error("Back did not close modal or update URL")
	}
}

func TestE2E_PaletteSearchFindsSection(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/docs/",
		evalVoid(`document.querySelector('[data-cui-open="site-command-palette"]').click()`),
		chromedp.WaitVisible(chromedp.ID(`site-command-palette-input`)),
		waitMod("headless-combobox"),
		sendID(`site-command-palette-input`, "darkcolors"),
		chromedp.WaitVisible(chromedp.CSS(`[data-search-result][data-cui-push-state]`)),
		chromedp.Poll[chromedp.Void](`(() => { const i = document.getElementById('site-command-palette-input'), f = document.querySelector('[data-search-result][data-cui-push-state]'); return document.activeElement === i && f?.id === i?.getAttribute('aria-activedescendant'); })()`),
	)
	rows := evalInto[[]string](t, ctx, `[...document.querySelectorAll('[data-search-result][data-cui-push-state]')].map(r => r.getAttribute('data-cui-push-state'))`)
	if len(rows) < 2 || rows[0] != "/docs/theming" || !strings.HasPrefix(rows[1], "/docs/theming#") {
		t.Fatalf("result rows = %q, want /docs/theming then one of its sections", rows)
	}
	mustDo(t, ctx, chromedptest.PressEnter(), chromedp.Poll[chromedp.Void](`location.pathname === '/docs/theming'`, chromedp.WithPollingTimeout(10*time.Second)))
}

// ─── Head injection, SEO, and print ──────────────────────────────────────────

func collectHeadHTML(t *testing.T, ctx context.Context, url string) string {
	t.Helper()
	mustDo(t, ctx, chromedp.Navigate(url), pageReady())
	return evalStr(t, ctx, `document.head.innerHTML`)
}

func tokenMatchesAttrs(tok html.Token, attrs map[string]string) bool {
	got := make(map[string]string, len(tok.Attr))
	for _, a := range tok.Attr {
		got[a.Key] = a.Val
	}
	for k, v := range attrs {
		if actual, ok := got[k]; !ok || actual != v {
			return false
		}
	}
	return true
}

func headTokens(t *testing.T, b string) []html.Token {
	t.Helper()
	z := html.NewTokenizer(strings.NewReader(b))
	inHead := false
	var out []html.Token
	for {
		switch z.Next() {
		case html.ErrorToken:
			if err := z.Err(); err != io.EOF {
				t.Fatalf("parse head: %v", err)
			}
			return out
		case html.EndTagToken:
			if z.Token().Data == "head" {
				return out
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			tok := z.Token()
			inHead = inHead || tok.Data == "head"
			if inHead {
				out = append(out, tok)
			}
		}
	}
}

func hasHeadElement(t *testing.T, b, tag string, attrs map[string]string) bool {
	t.Helper()
	for _, tok := range headTokens(t, b) {
		if tok.Data == tag && tokenMatchesAttrs(tok, attrs) {
			return true
		}
	}
	return false
}

func TestHeadElementMatchesAttributes(t *testing.T) {
	t.Parallel()
	b := `<html><head><meta content="A &amp; B" data-cui-page-meta="" name="description"></head><body><template data-cui-page-head><link rel="canonical" href="/carrier-only"></template></body></html>`
	if !hasHeadElement(t, b, "meta", map[string]string{"name": "description", "content": "A & B"}) {
		t.Error("missed reordered, escaped head attributes")
	}
	if hasHeadElement(t, b, "meta", map[string]string{"content": "wrong description"}) {
		t.Error("accepted an incorrect attribute value")
	}
	if hasHeadElement(t, b, "link", map[string]string{"rel": "canonical", "href": "/carrier-only"}) {
		t.Error("accepted body carrier metadata as a document head element")
	}
}

func TestE2E_HeadInjection_AllGlobalTagsPresent(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	headHTML := collectHeadHTML(t, ctx, base+"/")
	headDoc := "<head>" + headHTML + "</head>"
	for _, tc := range []struct {
		label string
		attrs map[string]string
	}{
		{"og:title", map[string]string{"property": "og:title"}},
		{"og:image", map[string]string{"property": "og:image", "content": publicURL() + shareImagePath}},
		{"og:type", map[string]string{"property": "og:type", "content": "website"}},
		{"og:description", map[string]string{"property": "og:description"}},
		{"twitter:card", map[string]string{"name": "twitter:card", "content": "summary_large_image"}},
		{"description", map[string]string{"name": "description"}},
	} {
		t.Run(tc.label, func(t *testing.T) {
			if !hasHeadElement(t, headDoc, "meta", tc.attrs) {
				t.Errorf("head missing %s tag: want %v", tc.label, tc.attrs)
			}
		})
	}
}

func TestE2E_HeadInjection_CanonicalOnSEOPage(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	collectHeadHTML(t, ctx, base+"/seo")
	if c := evalStr(t, ctx, `document.head.querySelector('link[rel="canonical"]')?.href || ""`); c != publicURL()+"/seo" {
		t.Errorf("/seo canonical = %q, want %q", c, publicURL()+"/seo")
	}
	collectHeadHTML(t, ctx, base+"/")
	if c := evalStr(t, ctx, `document.head.querySelector('link[rel="canonical"]')?.href || ""`); c != "" {
		t.Errorf("home page should NOT emit a canonical link, got %q", c)
	}
}

func TestE2E_HeadInjection_NoSEOLeakageAcrossPages(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	if n := strings.Count(collectHeadHTML(t, ctx, base+"/components/collapsible"), `property="og:title"`); n != 1 {
		t.Errorf("expected 1 og:title on /components/collapsible, got %d", n)
	}
}

func TestE2E_HeadInjection_MultiplePagesAllGetGlobalTags(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	const ogTitle = `[document.head.querySelector('meta[property="og:title"]')?.content || '', document.title]`
	for _, path := range []string{"/", "/components/collapsible", "/components/tabs"} {
		t.Run(path, func(t *testing.T) {
			collectHeadHTML(t, ctx, base+path)
			got := evalInto[[]string](t, ctx, ogTitle)
			if len(got) != 2 || got[0] == "" || got[0] != got[1] {
				t.Errorf("%s: og:title %q, document title %q", path, got[0], got[1])
			}
		})
	}
	mustDo(t, ctx, chromedp.Navigate(base+"/"), pageReady(), sectionLayerClick(`[data-cui-scope="docsite-footer"] a[href="/philosophy"]`))
	if got := evalInto[[]string](t, ctx, ogTitle); len(got) != 2 || got[0] == "" || got[0] != got[1] {
		t.Errorf("after client nav: og:title %q, document title %q", got[0], got[1])
	}
}

func TestE2E_HeadInjection_TitleTag(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, base := e2eVisit(t, "/")
	if title := evalStr(t, ctx, `document.title`); !strings.Contains(title, "GoFastr") {
		t.Errorf("home title = %q, want GoFastr", title)
	}
	mustDo(t, ctx, chromedp.Navigate(base+"/components/collapsible"), pageReady())
	if title := evalStr(t, ctx, `document.title`); !strings.Contains(title, "Collapsible") {
		t.Errorf("collapsible title = %q, want Collapsible", title)
	}
}

func TestE2ESitemapXML(t *testing.T) {
	t.Parallel()
	skipShort(t)
	code, hdr, b := fetchE2E(t, siteE2EServer(t), "/sitemap.xml")
	if code != 200 || !strings.Contains(hdr.Get("Content-Type"), "xml") {
		t.Fatalf("sitemap status=%d ct=%q", code, hdr.Get("Content-Type"))
	}
	mustContain(t, "sitemap", b, `<?xml version="1.0"`, `xmlns="http://www.sitemaps.org/schemas/sitemap/0.9"`,
		fmt.Sprintf("<loc>%s/</loc>", publicURL()), fmt.Sprintf("<loc>%s/seo</loc>", publicURL()))
}

func TestE2ERobotsTxt(t *testing.T) {
	t.Parallel()
	skipShort(t)
	code, hdr, b := fetchE2E(t, siteE2EServer(t), "/robots.txt")
	if code != 200 || !strings.Contains(hdr.Get("Content-Type"), "text/plain") {
		t.Fatalf("robots status=%d ct=%q", code, hdr.Get("Content-Type"))
	}
	mustContain(t, "robots.txt", b, "User-agent: *", "Disallow: /__gofastr/", "Sitemap: "+publicURL()+"/sitemap.xml")
}

func TestE2EAutoMetaDescription(t *testing.T) {
	t.Parallel()
	skipShort(t)
	code, _, b := fetchE2E(t, siteE2EServer(t), "/seo")
	if code != 200 {
		t.Fatalf("expected 200, got %d", code)
	}
	if !hasHeadElement(t, b, "meta", map[string]string{"name": "description", "content": new(SEOScreen).ScreenDescription(context.Background())}) {
		t.Error("expected auto-emitted meta description from ScreenDescriber")
	}
}

func TestE2ECanonicalLink(t *testing.T) {
	t.Parallel()
	skipShort(t)
	_, _, b := fetchE2E(t, siteE2EServer(t), "/seo")
	if !hasHeadElement(t, b, "link", map[string]string{"rel": "canonical", "href": publicURL() + "/seo"}) {
		t.Error("expected per-page canonical on /seo")
	}
}

func TestE2EHreflangAlternates(t *testing.T) {
	t.Parallel()
	skipShort(t)
	_, _, b := fetchE2E(t, siteE2EServer(t), "/seo")
	for _, lang := range []string{"en", "x-default"} {
		if !hasHeadElement(t, b, "link", map[string]string{"rel": "alternate", "hreflang": lang}) {
			t.Errorf("missing alternate for %q in head", lang)
		}
	}
}

func TestE2EJSONLDArticleAndBreadcrumb(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/seo")
	scripts := evalInto[[]string](t, ctx, `Array.from(document.querySelectorAll('script[type="application/ld+json"]'), s => s.textContent)`)
	if len(scripts) < 2 {
		t.Fatalf("expected ≥2 JSON-LD scripts, got %d", len(scripts))
	}
	wantTypes := map[string]bool{"Article": false, "BreadcrumbList": false}
	for _, s := range scripts {
		var v map[string]any
		if err := json.Unmarshal([]byte(strings.ReplaceAll(s, `<\/`, "</")), &v); err != nil {
			t.Errorf("JSON-LD not parseable: %v", err)
			continue
		}
		if tp, ok := v["@type"].(string); ok {
			if _, exp := wantTypes[tp]; exp {
				wantTypes[tp] = true
			}
		}
	}
	for typ, found := range wantTypes {
		if !found {
			t.Errorf("expected JSON-LD @type %q in head", typ)
		}
	}
}

func TestE2ESEOBundleEmitsHead(t *testing.T) {
	t.Parallel()
	skipShort(t)
	_, _, b := fetchE2E(t, siteE2EServer(t), "/seo-bundle")
	for _, want := range []struct {
		tag   string
		attrs map[string]string
	}{
		{"meta", map[string]string{"name": "description", "content": "Bundle-style SEO declaration in one method."}},
		{"link", map[string]string{"rel": "canonical", "href": publicURL() + "/seo-bundle"}},
		{"link", map[string]string{"rel": "alternate", "hreflang": "en"}},
		{"link", map[string]string{"rel": "alternate", "hreflang": "x-default"}},
		{"meta", map[string]string{"name": "robots", "content": "index,follow"}},
		{"meta", map[string]string{"property": "og:title", "content": "GoFastr SEO bundle"}},
		{"meta", map[string]string{"property": "og:type", "content": "article"}},
		{"meta", map[string]string{"name": "twitter:card", "content": "summary_large_image"}},
		{"script", map[string]string{"type": "application/ld+json"}},
	} {
		if !hasHeadElement(t, b, want.tag, want.attrs) {
			t.Errorf("missing %s %v in bundle <head>", want.tag, want.attrs)
		}
	}
	mustContain(t, "seo bundle", b, `"headline":"GoFastr SEO bundle"`)
}

func TestE2EPrintRendersChromeFree(t *testing.T) {
	chromedptest.Parallel(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	var h1 string
	mustDo(t, ctx, chromedp.Navigate(base+"/print/invoice/42"), chromedp.WaitVisible(chromedp.CSS("body.print-doc")), chromedptest.Into(&h1, chromedp.Text(chromedp.CSS("h1"))))
	if !strings.Contains(h1, "Invoice 42") {
		t.Errorf("h1 = %q, want Invoice 42", h1)
	}
	if cls := evalStr(t, ctx, `document.body.className`); cls != "print-doc" {
		t.Errorf("body class = %q, want print-doc", cls)
	}
	if evalBool(t, ctx, `!!document.querySelector('script[src*="runtime"]')`) {
		t.Error("print page must not load runtime.js")
	}
	if evalBool(t, ctx, `document.querySelectorAll('nav').length > 0`) {
		t.Error("print page must not render host nav chrome")
	}
	css := evalStr(t, ctx, `([...document.querySelectorAll('style')].find(s => s.textContent.includes('@page'))?.textContent) || ''`)
	if !strings.Contains(css, "@page") || !strings.Contains(css, "A4") {
		t.Errorf("@page rule missing or wrong size: %q", css)
	}
}

func TestE2EPrintNoConsoleErrors(t *testing.T) {
	chromedptest.Parallel(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	sink := &consoleSink{}
	listenConsoleErrors(ctx, sink)
	mustDo(t, ctx, chromedp.Navigate(base+"/print/receipt"), chromedp.WaitVisible(chromedp.CSS("body.print-doc")))
	if errs := sink.hasErrors(); len(errs) > 0 {
		t.Errorf("console errors fired on print page: %v", errs)
	}
}

func TestE2EPrintRouteStatuses(t *testing.T) {
	t.Parallel()
	base := siteE2EServer(t)
	for _, c := range []struct {
		path string
		want int
	}{
		{"/print/invoice/42", http.StatusOK},
		{"/print/receipt", http.StatusOK},
		{"/print/invoice/42/pdf", http.StatusNotImplemented},
		{"/print/statement/42", http.StatusUnauthorized},
	} {
		code, _, _ := fetchE2E(t, base, c.path)
		if code != c.want {
			t.Errorf("GET %s = %d, want %d", c.path, code, c.want)
		}
	}
}

func TestFullscreenHistory(t *testing.T) {
	skipShort(t)
	open := []chromedp.Action[chromedp.Void]{clickCSS("[data-hui-fullscreen-trigger]"), waitFor(`!!document.querySelector('dialog:modal')`)}
	e2eVisit(t, "/components/sidebar", waitMod("headless-fullscreen"),
		chromedp.Steps(open...),
		clickCSS(`dialog:modal a[href="/components/tabs"]`),
		waitFor(`location.pathname==='/components/tabs' && !document.documentElement.style.overflow`),
		chromedp.NavigateBack(),
		waitFor(`!!document.querySelector('[data-hui-fullscreen-trigger][aria-expanded="false"]') && !document.querySelector('dialog[open]')`),
		chromedp.Steps(open...),
		evalVoid(`document.querySelector('dialog:modal [data-hui-fullscreen-content]').replaceChildren('Updated')`),
		clickCSS("dialog:modal [data-hui-fullscreen-close]"),
		waitFor(`!document.documentElement.style.overflow && document.querySelector('[data-hui-fullscreen-slot]').textContent === 'Updated'`),
		chromedp.NavigateForward(),
		waitFor(`location.pathname==='/components/tabs' && !document.documentElement.style.overflow`),
	)
}

func TestBackToTopHistory(t *testing.T) {
	skipShort(t)
	ctx, _ := e2eVisit(t, "/components/backtotop", waitMod("headless-navigation"),
		clickCSS(`a[href="/components/backtotop?guide-pos=bc"]`),
		waitFor(`location.search==='?guide-pos=bc'`), chromedp.NavigateBack(),
		waitFor(`location.search==='' && !!document.querySelector('#guide-btt-secondary.fui-back-to-top--br')`))
	for range 2 {
		mustDo(t, ctx, evalVoid(`window.scrollTo(0,700)`),
			waitFor(`getComputedStyle(document.querySelector('#guide-btt-secondary')).opacity === '1'`),
			clickID("guide-btt-secondary"),
			waitFor(`scrollY===0 && !document.querySelector('[data-hui-back-to-top-visible]')`))
	}
}

// swipeUp drags one finger up the page. Chrome's own scroll gesture lifts
// the finger without moving it on Linux, so each move is sent here.
func swipeUp(x, y, distance float64) chromedp.Action[chromedp.Void] {
	touch := func(typ input.DispatchTouchEventType, points ...*input.TouchPoint) chromedp.Action[chromedp.Void] {
		return chromedptest.Send(input.DispatchTouchEvent, input.DispatchTouchEventParams{Type: typ, TouchPoints: append([]*input.TouchPoint{}, points...)})
	}
	steps := []chromedp.Action[chromedp.Void]{touch(input.DispatchTouchEventTypeTouchStart, &input.TouchPoint{X: x, Y: y})}
	for moved := 20.0; moved <= distance; moved += 20 {
		steps = append(steps, touch(input.DispatchTouchEventTypeTouchMove, &input.TouchPoint{X: x, Y: y - moved}),
			chromedp.Sleep(16*time.Millisecond)) // deliberate: paces the drag at one move per frame
	}
	steps = append(steps, touch(input.DispatchTouchEventTypeTouchEnd))
	return chromedp.Steps(steps...)
}

func TestFullscreenTouchScroll(t *testing.T) {
	skipShort(t)
	base := siteE2EServer(t)
	for _, tc := range []struct {
		slug string
		act  []chromedp.Action[chromedp.Void]
	}{
		// Rounding can leave the box a pixel shorter than the Workbench. A
		// box that scrolled would take the whole swipe for that pixel.
		{"workbench", []chromedp.Action[chromedp.Void]{
			evalVoid(`(() => {
				const box = document.querySelector('dialog:modal .fui-box--bounded');
				box.style.cssText = 'flex:none;height:' + (box.offsetHeight - 3) + 'px';
			})()`),
			swipeUp(170, 420, 220),
			waitFor(`document.querySelector('dialog:modal [data-hui-fullscreen-body]').scrollTop > 0`),
		}},
		{"panehost", []chromedp.Action[chromedp.Void]{
			clickCSS(`dialog:modal [data-hui-pane-open-control="secondary"]`),
			waitFor(`!!document.querySelector('dialog:modal [data-hui-pane-mode="overlay"]')`),
			waitFor(`(() => {
				const exit = document.querySelector('dialog:modal [data-hui-fullscreen-close]');
				const r = exit.getBoundingClientRect();
				return exit.contains(document.elementFromPoint(r.x + r.width/2, r.y + r.height/2));
			})()`),
		}},
	} {
		t.Run(tc.slug, func(t *testing.T) {
			ctx := siteBrowserCtx(t)
			mustDo(t, ctx,
				chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 360, Height: 500, DeviceScaleFactor: 1, Mobile: true}),
				chromedptest.Send(emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: true}),
				chromedp.Navigate(base+"/components/"+tc.slug), pageReady(), waitMod("headless-fullscreen"),
				clickCSS("[data-hui-fullscreen-trigger]"),
				waitFor(`document.querySelector('dialog:modal')?.getAnimations().length === 0`))
			mustDo(t, ctx, tc.act...)
			mustDo(t, ctx, clickCSS("dialog:modal [data-hui-fullscreen-close]"),
				waitFor(`!document.documentElement.style.overflow && !document.querySelector('dialog[open]')`))
		})
	}
}
