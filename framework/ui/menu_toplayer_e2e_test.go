package ui_test

// Menu and dropdown panels on the top layer (#706): where the browser has
// anchor positioning, the kit's sheet anchors a popup's panel to its
// trigger and headless-disclosure opens it as a manual popover, so a
// clipping box cannot cut it and the browser flips it when its side has
// no room. Elsewhere today's measured shift and float place it.

import (
	"context"
	"math"
	"strconv"
	"testing"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func popupItems() []ui.MenuItem {
	return []ui.MenuItem{{Label: "Profile", Href: "/me"}, {Label: "Settings", Href: "/settings"}, {Label: "Sign out", Href: "/out"}}
}

// popupPage serves a dropdown inside a box that clips it, a menu at the
// bottom of the viewport, an end-aligned menu with room on both sides
// and a text colour of its own, a menu
// on a caller's own trigger and a bare headless disclosure that asks for
// light dismiss.
func popupPage(t *testing.T, anchorPositioning bool) context.Context {
	t.Helper()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	dd := ui.Dropdown(ui.DropdownConfig{ID: "dd", Label: "Filters",
		Content: render.HTML(`<div style="height: 160px">Filter fields</div>`)})
	body := `<div id="clip" style="overflow: hidden; height: 60px; width: 300px; margin: 20px">` + string(dd) + `</div>` +
		`<div style="position: fixed; bottom: 10px; left: 300px">` + string(ui.Menu(ui.MenuConfig{ID: "mb", Label: "Bottom", Items: popupItems()})) + `</div>` +
		`<div style="position: fixed; top: 10px; left: 400px; color: rgb(160, 30, 40)">` + string(ui.Menu(ui.MenuConfig{ID: "me", Label: "End", Position: ui.MenuBottomEnd, Items: popupItems()})) + `</div>` +
		`<div style="position: fixed; top: 10px; left: 600px">` + string(ui.Dropdown(ui.DropdownConfig{ID: "de", Label: "Columns", Align: ui.DropdownEnd,
		Content: render.HTML(`<div style="width: 220px">Column toggles</div>`)})) + `</div>` +
		`<div style="position: fixed; top: 200px; left: 500px">` + string(ui.Menu(ui.MenuConfig{ID: "mt",
		TriggerElement: render.HTML(`<button type="button" id="mtb">Open</button>`), Items: popupItems()})) + `</div>` +
		`<div style="position: fixed; top: 300px; left: 20px">` + string(headless.Disclosure(headless.DisclosureProps{ID: "bare", Dismiss: true,
		Summary: render.Text("Bare"), Content: render.HTML(`<p>Bare panel</p>`)}, nil)) + `</div>` +
		`<div style="position: fixed; top: 400px; left: 600px">` + string(ui.Menu(ui.MenuConfig{ID: "mu", Label: "Up", Position: ui.MenuTopEnd, Items: popupItems()})) + `</div>` +
		`<p id="outside" style="position: fixed; top: 400px; left: 400px">Outside</p>`
	srv := themeTestPageWithHead(t, kitHead(t, anchorPositioning), body)
	ctx := moduleTestCtxURL(t, srv.URL, emulateFocus(), chromedp.EmulateViewport(900, 600))
	if !pollJS(ctx, moduleLoaded("headless-disclosure")) || !pollJS(ctx, moduleLoaded("headless-menu")) {
		t.Fatal("headless-disclosure or headless-menu did not load")
	}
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

func lifted(t *testing.T, ctx context.Context, sel string) bool {
	t.Helper()
	var v bool
	evalJS(t, ctx, `document.querySelector('`+sel+`').matches('[popover]:popover-open')`, &v)
	return v
}

// A dropdown in a box that clips it opens in the top layer under its
// trigger, whole, and leaves the top layer when it closes.
func TestDropdownPanelEscapesAClippingBox(t *testing.T) {
	ctx := popupPage(t, true)
	const panel = `#dd > .fui-dropmenu__panel`
	evalJS(t, ctx, `document.querySelector('#dd > summary').click()`, nil)
	if !pollJS(ctx, `document.querySelector('`+panel+`').matches(':popover-open')`) {
		t.Fatal("the open dropdown's panel is not an open popover")
	}
	settle()
	p, trig, clip := boxOf(t, ctx, panel), boxOf(t, ctx, `#dd > summary`), boxOf(t, ctx, `#clip`)
	if !near(p.Top, trig.Bottom+4) || !near(p.Left, trig.Left) {
		t.Fatalf("the panel spans (%v, %v)–(%v, %v), want it 4px under the trigger at (%v, %v)", p.Left, p.Top, p.Right, p.Bottom, trig.Left, trig.Bottom)
	}
	if p.Bottom <= clip.Bottom {
		t.Fatalf("the panel ends at %v inside the clipping box (bottom %v); the test needs one that overhangs it", p.Bottom, clip.Bottom)
	}
	var hit bool
	evalJS(t, ctx, `!!document.elementFromPoint(`+strconv.FormatFloat((p.Left+p.Right)/2, 'f', 1, 64)+`, `+strconv.FormatFloat((clip.Bottom+p.Bottom)/2, 'f', 1, 64)+`)?.closest('`+panel+`')`, &hit)
	if !hit {
		t.Fatal("the part of the panel past the clipping box is not drawn: the box still clips it")
	}
	evalJS(t, ctx, `document.getElementById('outside').dispatchEvent(new PointerEvent('pointerdown', {bubbles: true})); document.getElementById('outside').click()`, nil)
	if !pollJS(ctx, `!document.getElementById('dd').open && !document.querySelector('`+panel+`').hasAttribute('popover')`) {
		t.Fatal("a press outside did not close the dropdown and take its panel out of the top layer")
	}
}

// A menu at the bottom of the viewport opens above its trigger, the
// keyboard lands inside the raised panel, and Escape closes it with
// focus back on the trigger.
func TestMenuPanelFlipsAboveNearTheBottom(t *testing.T) {
	ctx := popupPage(t, true)
	const panel = `[data-hui-menu="mb"] > .fui-menu__panel`
	evalJS(t, ctx, `document.querySelector('[data-hui-menu="mb"] > summary').focus()`, nil)
	if err := chromedp.Run(ctx, chromedp.KeyEvent("\r")); err != nil {
		t.Fatal(err)
	}
	if !pollJS(ctx, `document.querySelector('`+panel+`').matches(':popover-open') && document.querySelector('`+panel+`').contains(document.activeElement)`) {
		t.Fatal("Enter on the trigger did not open the menu in the top layer with focus on a row")
	}
	settle()
	p, trig := boxOf(t, ctx, panel), boxOf(t, ctx, `[data-hui-menu="mb"] > summary`)
	if !near(p.Bottom, trig.Top-4) || !near(p.Left, trig.Left) {
		t.Fatalf("the panel spans (%v, %v)–(%v, %v), want it flipped 4px above the trigger at (%v, %v)", p.Left, p.Top, p.Right, p.Bottom, trig.Left, trig.Top)
	}
	pressEscape(t, ctx)
	if !pollJS(ctx, `!document.querySelector('[data-hui-menu="mb"]').open && document.activeElement === document.querySelector('[data-hui-menu="mb"] > summary') && !document.querySelector('`+panel+`').hasAttribute('popover')`) {
		t.Fatal("Escape did not close the raised menu with focus back on its trigger")
	}
}

// An end-aligned menu lines its panel up with the trigger's end edge.
func TestMenuEndPanelLinesUpWithTheTriggerEnd(t *testing.T) {
	ctx := popupPage(t, true)
	const panel = `[data-hui-menu="me"] > .fui-menu__panel`
	evalJS(t, ctx, `document.querySelector('[data-hui-menu="me"] > summary').click()`, nil)
	if !pollJS(ctx, `document.querySelector('`+panel+`').matches(':popover-open')`) {
		t.Fatal("the end-aligned menu did not open in the top layer")
	}
	settle()
	p, trig := boxOf(t, ctx, panel), boxOf(t, ctx, `[data-hui-menu="me"] > summary`)
	if !near(p.Right, trig.Right) || !near(p.Top, trig.Bottom+4) {
		t.Fatalf("the panel spans (%v, %v)–(%v, %v), want its end at the trigger's (%v) 4px below it (%v)", p.Left, p.Top, p.Right, p.Bottom, trig.Right, trig.Bottom)
	}
	var colours []string
	evalJS(t, ctx, `[getComputedStyle(document.querySelector('`+panel+`')).color, getComputedStyle(document.querySelector('[data-hui-menu="me"]')).color]`, &colours)
	if colours[0] != colours[1] {
		t.Fatalf("the raised panel's text is %s, want the menu's %s: the popover default must not repaint it", colours[0], colours[1])
	}
}

// A top-end menu with room everywhere opens above its trigger, its end
// at the trigger's.
func TestMenuTopEndPanelOpensAboveTheTriggerEnd(t *testing.T) {
	ctx := popupPage(t, true)
	const panel = `[data-hui-menu="mu"] > .fui-menu__panel`
	evalJS(t, ctx, `document.querySelector('[data-hui-menu="mu"] > summary').click()`, nil)
	if !pollJS(ctx, `document.querySelector('`+panel+`').matches(':popover-open')`) {
		t.Fatal("the top-end menu did not open in the top layer")
	}
	settle()
	p, trig := boxOf(t, ctx, panel), boxOf(t, ctx, `[data-hui-menu="mu"] > summary`)
	if !near(p.Right, trig.Right) || !near(p.Bottom, trig.Top-4) {
		t.Fatalf("the panel spans (%v, %v)–(%v, %v), want it 4px above the trigger (%v) with its end at the trigger's (%v)", p.Left, p.Top, p.Right, p.Bottom, trig.Top, trig.Right)
	}
}

// An end-aligned dropdown lines its panel up with the trigger's end
// edge.
func TestDropdownEndPanelLinesUpWithTheTriggerEnd(t *testing.T) {
	ctx := popupPage(t, true)
	const panel = `#de > .fui-dropmenu__panel`
	evalJS(t, ctx, `document.querySelector('#de > summary').click()`, nil)
	if !pollJS(ctx, `document.querySelector('`+panel+`').matches(':popover-open')`) {
		t.Fatal("the end-aligned dropdown did not open in the top layer")
	}
	settle()
	p, trig := boxOf(t, ctx, panel), boxOf(t, ctx, `#de > summary`)
	if !near(p.Right, trig.Right) || !near(p.Top, trig.Bottom+4) {
		t.Fatalf("the panel spans (%v, %v)–(%v, %v), want its end at the trigger's (%v) 4px below it (%v)", p.Left, p.Top, p.Right, p.Bottom, trig.Right, trig.Bottom)
	}
}

// A menu on a caller's own trigger hangs its raised panel from that
// element.
func TestCallerTriggerMenuPanelHangsFromTheElement(t *testing.T) {
	ctx := popupPage(t, true)
	const panel = `details[data-hui-menu="mt"] > .fui-menu__panel`
	evalJS(t, ctx, `document.getElementById('mtb').click()`, nil)
	if !pollJS(ctx, `document.querySelector('`+panel+`').matches(':popover-open')`) {
		t.Fatal("the caller-trigger menu did not open in the top layer")
	}
	settle()
	p, trig := boxOf(t, ctx, panel), boxOf(t, ctx, `#mtb`)
	if !near(p.Top, trig.Bottom+4) || !near(p.Left, trig.Left) {
		t.Fatalf("the panel spans (%v, %v)–(%v, %v), want it 4px under the caller's button at (%v, %v)", p.Left, p.Top, p.Right, p.Bottom, trig.Left, trig.Bottom)
	}
}

// Without anchor positioning the panel is not raised: the measured
// float takes it out of the clipping box as before.
func TestPopupPanelFloatsWithoutAnchorPositioning(t *testing.T) {
	ctx := popupPage(t, false)
	const panel = `#dd > .fui-dropmenu__panel`
	evalJS(t, ctx, `document.querySelector('#dd > summary').click()`, nil)
	if !pollJS(ctx, `document.getElementById('dd').open && document.querySelector('`+panel+`').style.position === 'fixed'`) {
		t.Fatal("without anchor positioning the clipped panel did not float")
	}
	if lifted(t, ctx, panel) {
		t.Fatal("without anchor positioning the panel was raised into the top layer, where nothing places it")
	}
}

// Without anchor positioning a floating panel is hidden while its trigger
// is clipped out of the box that scrolls it, as a tooltip is, and drawn
// again when the trigger comes back.
func TestPopupPanelHidesWhileItsTriggerIsClippedOut(t *testing.T) {
	ctx := popupPage(t, false)
	const panel = `#dd > .fui-dropmenu__panel`
	// The box sits low enough that the trigger scrolled out of it is still
	// inside the viewport: only the box clips it.
	evalJS(t, ctx, `(() => { const c = document.getElementById('clip'); c.style.overflow = 'auto'; c.style.marginTop = '300px';
		const s = document.createElement('div'); s.style.height = '400px'; c.append(s); })()`, nil)
	evalJS(t, ctx, `document.querySelector('#dd > summary').click()`, nil)
	if !pollJS(ctx, `document.getElementById('dd').open && document.querySelector('`+panel+`').style.position === 'fixed' && getComputedStyle(document.querySelector('`+panel+`')).visibility === 'visible'`) {
		t.Fatal("without anchor positioning the open panel did not float, drawn")
	}
	evalJS(t, ctx, `document.getElementById('clip').scrollTop = 120`, nil)
	if !pollJS(ctx, `getComputedStyle(document.querySelector('`+panel+`')).visibility === 'hidden'`) {
		t.Fatal("the floating panel is still drawn after its trigger scrolled out of its box")
	}
	var trigTop float64
	evalJS(t, ctx, `document.querySelector('#dd > summary').getBoundingClientRect().bottom`, &trigTop)
	if trigTop <= 0 {
		t.Fatalf("the trigger's bottom is at %v, off the viewport; the test needs it clipped only by the box", trigTop)
	}
	evalJS(t, ctx, `document.getElementById('clip').scrollTop = 0`, nil)
	if !pollJS(ctx, `getComputedStyle(document.querySelector('`+panel+`')).visibility === 'visible'`) {
		t.Fatal("the floating panel did not show again when its trigger scrolled back into its box")
	}
	// A panel holding focus stays drawn: hiding it would drop focus. The
	// panel's top moving shows its placement ran after the scroll.
	evalJS(t, ctx, `(() => { const b = document.createElement('button'); b.id = 'in-panel'; b.textContent = 'Apply';
		const p = document.querySelector('`+panel+`'); p.append(b); b.focus(); window.__top = p.style.top;
		document.getElementById('clip').scrollTop = 120; })()`, nil)
	if !pollJS(ctx, `document.querySelector('`+panel+`').style.top !== window.__top`) {
		t.Fatal("the panel's placement never ran after the scroll")
	}
	var state string
	evalJS(t, ctx, `document.activeElement.id + '|' + getComputedStyle(document.querySelector('`+panel+`')).visibility`, &state)
	if state != "in-panel|visible" {
		t.Fatalf("with focus inside, after its trigger scrolled out the panel is (focus|visibility) %s, want in-panel|visible", state)
	}
	evalJS(t, ctx, `document.activeElement.blur()`, nil)
	if !pollJS(ctx, `getComputedStyle(document.querySelector('`+panel+`')).visibility === 'hidden'`) {
		t.Fatal("the panel stayed drawn after focus left it with its trigger still clipped out")
	}
	// A trigger only partly clipped still has its panel drawn.
	evalJS(t, ctx, `document.getElementById('clip').scrollTop = 8`, nil)
	if !pollJS(ctx, `getComputedStyle(document.querySelector('`+panel+`')).visibility === 'visible'`) {
		t.Fatal("the panel is hidden while its trigger is only partly clipped")
	}
}

// The same panel hides while the page scrolls its trigger out of the
// viewport, and landing it (closed) clears the hidden state, so a later
// open that does not float is drawn.
func TestPopupPanelHidesWhileItsTriggerIsOffThePage(t *testing.T) {
	ctx := popupPage(t, false)
	const panel = `#dd > .fui-dropmenu__panel`
	evalJS(t, ctx, `(() => { document.getElementById('clip').style.marginTop = '300px';
		const s = document.createElement('div'); s.style.height = '3000px'; document.body.append(s); })()`, nil)
	evalJS(t, ctx, `document.querySelector('#dd > summary').click()`, nil)
	if !pollJS(ctx, `document.getElementById('dd').open && document.querySelector('`+panel+`').style.position === 'fixed' && getComputedStyle(document.querySelector('`+panel+`')).visibility === 'visible'`) {
		t.Fatal("without anchor positioning the open panel did not float, drawn")
	}
	evalJS(t, ctx, `window.scrollTo(0, 500)`, nil)
	if !pollJS(ctx, `getComputedStyle(document.querySelector('`+panel+`')).visibility === 'hidden'`) {
		t.Fatal("the floating panel is still drawn after the page scrolled its trigger away")
	}
	evalJS(t, ctx, `window.scrollTo(0, 0)`, nil)
	if !pollJS(ctx, `getComputedStyle(document.querySelector('`+panel+`')).visibility === 'visible'`) {
		t.Fatal("the floating panel did not show again when the page scrolled its trigger back")
	}
	evalJS(t, ctx, `(() => { const w = document.createElement('div'); w.style.width = '4000px'; w.style.height = '1px'; document.body.append(w); window.scrollTo(1500, 0); })()`, nil)
	if !pollJS(ctx, `getComputedStyle(document.querySelector('`+panel+`')).visibility === 'hidden'`) {
		t.Fatal("the floating panel is still drawn after the page scrolled its trigger away sideways")
	}
	evalJS(t, ctx, `document.getElementById('dd').open = false`, nil)
	if !pollJS(ctx, `!document.querySelector('`+panel+`').style.position`) {
		t.Fatal("the closed panel did not land")
	}
	evalJS(t, ctx, `(() => { window.scrollTo(0, 0); const c = document.getElementById('clip'); c.style.height = '600px'; })()`, nil)
	evalJS(t, ctx, `document.querySelector('#dd > summary').click()`, nil)
	if !pollJS(ctx, `document.getElementById('dd').open`) {
		t.Fatal("the dropdown did not open again")
	}
	settle()
	var state string
	evalJS(t, ctx, `(() => { const p = document.querySelector('`+panel+`'); return (p.style.position || 'in flow') + '|' + getComputedStyle(p).visibility; })()`, &state)
	if state != "in flow|visible" {
		t.Fatalf("reopened where it fits, the panel is (position|visibility) %s, want in flow|visible", state)
	}
}

// A caller-owned trigger can sit in a box that clips it apart from its
// menu's <details>; the floating panel hides when that box clips the
// trigger out, though the trigger is still inside the <details>'s box.
func TestPopupPanelHidesWithACallerTriggerClippedOut(t *testing.T) {
	ctx := popupPage(t, false)
	const panel = `#mt-panel`
	evalJS(t, ctx, `(() => {
		const d = document.querySelector('details[data-hui-menu="mt"]');
		const w = document.querySelector('[data-hui-menu-trigger="mt"]');
		const big = document.createElement('div');
		big.style.cssText = 'position: fixed; top: 150px; left: 50px; width: 400px; height: 300px; overflow: hidden';
		const pad = document.createElement('div'); pad.style.height = '280px';
		big.append(pad, d); document.body.append(big);
		const box = document.createElement('div');
		box.id = 'tbox'; box.style.cssText = 'position: fixed; top: 200px; left: 100px; width: 150px; height: 60px; overflow: auto';
		const above = document.createElement('div'); above.style.height = '100px';
		const below = document.createElement('div'); below.style.height = '200px';
		box.append(above, w, below); document.body.append(box); box.scrollTop = 100;
	})()`, nil)
	evalJS(t, ctx, `document.getElementById('mtb').click()`, nil)
	if !pollJS(ctx, `document.querySelector('`+panel+`').style.position === 'fixed' && getComputedStyle(document.querySelector('`+panel+`')).visibility === 'visible'`) {
		t.Fatal("the caller-trigger menu's panel did not float, drawn")
	}
	// Opening a menu moves focus onto its first item, and a panel holding
	// focus stays drawn.
	evalJS(t, ctx, `document.activeElement.blur(); document.getElementById('tbox').scrollTop = 0`, nil)
	var inBig bool
	evalJS(t, ctx, `(() => { const r = document.getElementById('mtb').getBoundingClientRect(); return r.top >= 150 && r.bottom <= 450; })()`, &inBig)
	if !inBig {
		t.Fatal("the test needs the clipped-out trigger still inside the <details>'s box")
	}
	if !pollJS(ctx, `getComputedStyle(document.querySelector('`+panel+`')).visibility === 'hidden'`) {
		t.Fatal("the panel is still drawn after its caller-owned trigger was clipped out of its own box")
	}
}

// A box that clips only one axis hides the trigger only past that axis:
// with overflow-x clip and overflow-y visible, a trigger drawn below the
// box is in view, and its floating panel stays drawn.
func TestPopupPanelChecksOnlyTheAxesABoxClips(t *testing.T) {
	ctx := popupPage(t, false)
	const panel = `#dd > .fui-dropmenu__panel`
	evalJS(t, ctx, `(() => { const c = document.getElementById('clip'); c.style.overflow = ''; c.style.overflowX = 'clip'; c.style.overflowY = 'visible'; c.style.height = '10px';
		const s = document.createElement('div'); s.style.height = '20px'; c.prepend(s); })()`, nil)
	evalJS(t, ctx, `document.querySelector('#dd > summary').click()`, nil)
	if !pollJS(ctx, `document.getElementById('dd').open && document.querySelector('`+panel+`').style.position === 'fixed'`) {
		t.Fatal("the panel in the x-clipping box did not float")
	}
	var below bool
	evalJS(t, ctx, `document.querySelector('#dd > summary').getBoundingClientRect().top >= document.getElementById('clip').getBoundingClientRect().bottom`, &below)
	if !below {
		t.Fatal("the test needs the trigger drawn wholly below the box")
	}
	evalJS(t, ctx, `document.activeElement.blur(); window.dispatchEvent(new Event('resize'))`, nil)
	settle()
	var vis string
	evalJS(t, ctx, `getComputedStyle(document.querySelector('`+panel+`')).visibility`, &vis)
	if vis != "visible" {
		t.Fatalf("a trigger below a box that clips only x left its panel %s, want visible", vis)
	}
}

// A clipping box with no height shows none of a trigger that straddles
// it, so the floating panel hides.
func TestPopupPanelHidesInAnEmptyClippingBox(t *testing.T) {
	ctx := popupPage(t, false)
	const panel = `#dd > .fui-dropmenu__panel`
	evalJS(t, ctx, `(() => { const c = document.getElementById('clip'); c.style.overflow = 'hidden'; c.style.height = '0';
		document.querySelector('#dd > summary').style.transform = 'translateY(-10px)'; })()`, nil)
	evalJS(t, ctx, `document.querySelector('#dd > summary').click()`, nil)
	if !pollJS(ctx, `document.getElementById('dd').open && document.querySelector('`+panel+`').style.position === 'fixed'`) {
		t.Fatal("the panel in the empty box did not float")
	}
	var straddles bool
	evalJS(t, ctx, `(() => { const r = document.querySelector('#dd > summary').getBoundingClientRect(), c = document.getElementById('clip').getBoundingClientRect(); return r.top < c.top && r.bottom > c.top; })()`, &straddles)
	if !straddles {
		t.Fatal("the test needs the trigger straddling the empty box")
	}
	evalJS(t, ctx, `document.activeElement.blur(); window.dispatchEvent(new Event('resize'))`, nil)
	if !pollJS(ctx, `getComputedStyle(document.querySelector('`+panel+`')).visibility === 'hidden'`) {
		t.Fatal("the panel stayed drawn though its trigger's clipping box shows none of it")
	}
}

// The same on the other axis: a clipping box with no width shows none
// of a trigger straddling its edge.
func TestPopupPanelHidesInAZeroWidthClippingBox(t *testing.T) {
	ctx := popupPage(t, false)
	const panel = `#dd > .fui-dropmenu__panel`
	evalJS(t, ctx, `(() => { const c = document.getElementById('clip'); c.style.overflow = 'hidden'; c.style.width = '0'; c.style.height = '60px';
		document.querySelector('#dd > summary').style.transform = 'translateX(-10px)'; })()`, nil)
	evalJS(t, ctx, `document.querySelector('#dd > summary').click()`, nil)
	if !pollJS(ctx, `document.getElementById('dd').open && document.querySelector('`+panel+`').style.position === 'fixed'`) {
		t.Fatal("the panel in the zero-width box did not float")
	}
	var straddles bool
	evalJS(t, ctx, `(() => { const r = document.querySelector('#dd > summary').getBoundingClientRect(), c = document.getElementById('clip').getBoundingClientRect(); return r.left < c.left && r.right > c.left; })()`, &straddles)
	if !straddles {
		t.Fatal("the test needs the trigger straddling the zero-width box's edge")
	}
	evalJS(t, ctx, `document.activeElement.blur(); window.dispatchEvent(new Event('resize'))`, nil)
	if !pollJS(ctx, `getComputedStyle(document.querySelector('`+panel+`')).visibility === 'hidden'`) {
		t.Fatal("the panel stayed drawn though its trigger's zero-width clipping box shows none of it")
	}
}

// A headless disclosure the kit does not style stays in its flow: its
// host's own CSS places it.
func TestBareDismissDisclosureStaysInPlace(t *testing.T) {
	ctx := popupPage(t, true)
	evalJS(t, ctx, `document.querySelector('#bare > summary').click()`, nil)
	if !pollJS(ctx, `document.getElementById('bare').open`) {
		t.Fatal("the bare disclosure did not open")
	}
	settle()
	var has bool
	evalJS(t, ctx, `document.querySelector('#bare > :not(summary)').hasAttribute('popover')`, &has)
	if has {
		t.Fatal("a disclosure the kit does not anchor was made a popover")
	}
}

// A dropdown rendered open is raised when the module arrives, with no
// toggle for it to hear, and stays raised when the module scans again.
func TestDropdownRenderedOpenIsRaisedOnArrival(t *testing.T) {
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	dd := ui.Dropdown(ui.DropdownConfig{ID: "dd", Label: "Filters", Open: true,
		Content: render.HTML(`<div style="height: 160px">Filter fields</div>`)})
	srv := themeTestPageWithHead(t, kitHead(t, true), `<div style="overflow: hidden; height: 60px; width: 300px; margin: 20px">`+string(dd)+`</div>`)
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(900, 600))
	if !pollJS(ctx, moduleLoaded("headless-disclosure")) {
		t.Fatal("headless-disclosure did not load")
	}
	const panel = `#dd > .fui-dropmenu__panel`
	if !pollJS(ctx, `document.querySelector('`+panel+`').matches(':popover-open')`) {
		t.Fatal("a dropdown rendered open was not raised when the module arrived")
	}
	evalJS(t, ctx, `window.__gofastr._moduleScanners['headless-disclosure'](document)`, nil)
	settle()
	if !lifted(t, ctx, panel) {
		t.Fatal("a second scan took the open panel out of the top layer")
	}
}

// A panel the browser refuses to raise (showPopover throws) drops the
// popover attribute and falls back to the measured placement: the
// dropdown's clipping box makes that the float out of it.
func TestPopupPanelTheBrowserWillNotRaiseStillDraws(t *testing.T) {
	ctx := popupPage(t, true)
	const panel = `#dd > .fui-dropmenu__panel`
	var anchored string
	evalJS(t, ctx, `(() => { const p = document.querySelector('`+panel+`'); p.setAttribute('popover', 'manual'); const a = getComputedStyle(p).positionAnchor; p.removeAttribute('popover'); return a; })()`, &anchored)
	if anchored != "--hui-disclosure" {
		t.Fatalf("the panel's position-anchor is %q; the test needs one the module lifts", anchored)
	}
	evalJS(t, ctx, `HTMLElement.prototype.showPopover = function () { throw new DOMException('refused', 'InvalidStateError'); }`, nil)
	evalJS(t, ctx, `document.querySelector('#dd > summary').click()`, nil)
	if !pollJS(ctx, `document.getElementById('dd').open`) {
		t.Fatal("the dropdown did not open")
	}
	settle()
	var shown string
	evalJS(t, ctx, `(() => { const p = document.querySelector('`+panel+`'); return p.hasAttribute('popover') ? 'kept the popover attribute' : getComputedStyle(p).display === 'none' ? 'not drawn' : p.style.position !== 'fixed' ? 'not floated out of its clipping box' : 'drawn'; })()`, &shown)
	if shown != "drawn" {
		t.Fatalf("a panel whose showPopover threw is %s, want it drawn and floated as without the top layer", shown)
	}
}

// A dropdown or menu opened in the same task as a scroll hangs from its
// trigger at once. A panel the sheet anchored in its flow took that
// flow's scroll offset into the top layer, and until the next frame it
// sat where the trigger had been before the scroll: a click aimed at it
// in between hit the page under it and closed the popup (the icon

// A dropdown or menu hangs from its trigger as soon as the click that
// opens it returns, even in the task of a scroll. Placed on the toggle
// event, a task later, the panel was drawn in its flow in between; and
// anchored by the sheet in its flow, it carried that flow's scroll offset
// into the top layer and sat where the trigger had been before the
// scroll until the next frame. Either way a click aimed at it hit the
// page under it and closed the popup (the icon catalog's filter toolbar,
// #994).
func TestPopupHangsFromItsTriggerAsSoonAsItOpens(t *testing.T) {
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	popups := map[string]struct {
		html           render.HTML
		details, panel string
	}{
		"dropdown": {ui.Dropdown(ui.DropdownConfig{ID: "dd", Label: "Filters", Content: render.HTML(`<div style="height: 160px">Filter fields</div>`)}),
			`#dd`, `.fui-dropmenu__panel`},
		"menu": {ui.Menu(ui.MenuConfig{ID: "mm", Label: "Actions", Items: popupItems()}),
			`[data-hui-menu="mm"]`, `.fui-menu__panel`},
	}
	for name, c := range popups {
		t.Run(name, func(t *testing.T) {
			// No open animation: its transform moves the panel off the
			// spot the test reads.
			body := `<style>` + c.panel + ` { animation: none !important }</style>` +
				`<div style="height: 400px"></div><div style="position: sticky; top: 40px; padding: 8px; background: Canvas">` + string(c.html) + `</div>` +
				`<div style="height: 3000px"></div>`
			srv := themeTestPageWithHead(t, kitHead(t, true), body)
			// In front, so the page draws frames: the stale offset is the
			// one the last frame drew.
			ctx := moduleTestCtxURL(t, srv.URL, page.BringToFront(), chromedp.EmulateViewport(900, 600))
			if !pollJS(ctx, moduleLoaded("headless-disclosure")) {
				t.Fatal("headless-disclosure did not load")
			}
			// The read waits only for the microtasks the click queued, so
			// it runs before the toggle event; reading the panel's size
			// first lays it out in its flow, as any script reading the
			// opened panel does.
			evalJS(t, ctx, `requestAnimationFrame(() => requestAnimationFrame(() => {
				const d = document.querySelector('`+c.details+`');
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
			if !pollJS(ctx, `!!window.__opened`) {
				t.Fatal("the popup did not open")
			}
			var got struct {
				Top, Left, TriggerBottom, TriggerLeft float64
				Raised, Toggled                       bool
			}
			evalJS(t, ctx, `window.__opened`, &got)
			if got.Toggled {
				t.Fatal("the toggle event came before the read; the test needs the moment between them")
			}
			if !got.Raised {
				t.Fatal("the popup's panel was not raised into the top layer when the click returned")
			}
			if !near(got.Top, got.TriggerBottom+4) || !near(got.Left, got.TriggerLeft) {
				t.Fatalf("right after opening the panel's corner is at (%v, %v), want it 4px under the trigger at (%v, %v)", got.Left, got.Top, got.TriggerLeft, got.TriggerBottom)
			}
		})
	}
}

// A dropdown already open in its flow when the module raises it (it
// arrived rendered open, before the module loaded) hangs from its
// trigger as soon as it is raised on a scrolled page. Anchored by the
// sheet in its flow, it carried its flow's scroll offset into the top
// layer and sat away from its trigger until the next frame.
func TestPopupOpenInItsFlowHangsFromItsTriggerWhenRaised(t *testing.T) {
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	dd := ui.Dropdown(ui.DropdownConfig{ID: "dd", Label: "Filters", Open: true,
		Content: render.HTML(`<div style="height: 160px">Filter fields</div>`)})
	body := `<style>.fui-dropmenu__panel { animation: none !important }</style>` +
		`<div style="height: 1000px"></div>` + string(dd) + `<div style="height: 3000px"></div>`
	srv := themeTestPageWithHead(t, kitHead(t, true), body)
	ctx := moduleTestCtxURL(t, srv.URL, page.BringToFront(), chromedp.EmulateViewport(900, 600))
	const panel = `#dd > .fui-dropmenu__panel`
	if !pollJS(ctx, moduleLoaded("headless-disclosure")) || !pollJS(ctx, `document.querySelector('`+panel+`').matches(':popover-open')`) {
		t.Fatal("headless-disclosure did not raise the dropdown rendered open")
	}
	// Back in its flow, still open, for two frames on the scrolled page:
	// the state the module finds a dropdown rendered open in.
	evalJS(t, ctx, `(() => {
		const d = document.getElementById('dd'), p = d.querySelector(':scope > .fui-dropmenu__panel'), s = d.querySelector(':scope > summary');
		window.scrollTo(0, 900);
		p.hidePopover();
		p.removeAttribute('popover');
		requestAnimationFrame(() => requestAnimationFrame(() => {
			window.__gofastr._moduleScanners['headless-disclosure'](document);
			const r = p.getBoundingClientRect(), a = s.getBoundingClientRect();
			window.__raised = {Top: r.top, Left: r.left, TriggerBottom: a.bottom, TriggerLeft: a.left, Raised: p.matches(':popover-open')};
		}));
	})()`, nil)
	if !pollJS(ctx, `!!window.__raised`) {
		t.Fatal("the rescan did not run")
	}
	var got struct {
		Top, Left, TriggerBottom, TriggerLeft float64
		Raised                                bool
	}
	evalJS(t, ctx, `window.__raised`, &got)
	if !got.Raised {
		t.Fatal("the rescan did not raise the open dropdown")
	}
	if !near(got.Top, got.TriggerBottom+4) || !near(got.Left, got.TriggerLeft) {
		t.Fatalf("right after it was raised the panel's corner is at (%v, %v), want it 4px under the trigger at (%v, %v)", got.Left, got.Top, got.TriggerLeft, got.TriggerBottom)
	}
}
