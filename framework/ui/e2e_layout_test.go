package ui_test

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func TestStatusBadgeDotDrawsCircle(t *testing.T) {
	chromedptest.Parallel(t)
	body := `<p>` + string(ui.StatusBadge(ui.StatusBadgeConfig{Label: "Paid", Variant: ui.StatusSuccess, Dot: true, ID: "dot"})) +
		` ` + string(ui.StatusBadge(ui.StatusBadgeConfig{Label: "Paid", Variant: ui.StatusSuccess, ID: "plain"})) + `</p>`
	ctx := openKitPage(t, body, 600, 300)
	var got map[string]any
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`		(() => { const dot = document.querySelector("#dot"), plain = document.querySelector("#plain"); const b = getComputedStyle(dot, "::before");
		return {w: b.width, h: b.height, radius: b.borderTopLeftRadius, bg: b.backgroundColor, color: getComputedStyle(dot).color, plain: getComputedStyle(plain, "::before").content, wider: dot.getBoundingClientRect().width > plain.getBoundingClientRect().width};
		})()`, &got))
	failIf(t, got["w"] != "6px" || got["h"] != "6px" || got["radius"] != "50%" || got["bg"] != got["color"] || got["wider"] != true, "a Dot badge drew no circle in its tone: %v", got)
	mustTrue(t, got["plain"] == "none", "a plain badge drew a dot: %v", got)
}

func TestCompactTrailStaysOneLine(t *testing.T) {
	chromedptest.Parallel(t)
	trail := ui.Breadcrumbs(ui.BreadcrumbsConfig{CompactMobile: true},
		ui.Crumb{Text: "Meridian", Href: "/admin"},
		ui.Crumb{Text: "Customers with a long plural name", Href: "/admin/customers"},
		ui.Crumb{Text: "New Customer With A Long Title", Current: true})
	toolbar := ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter, NoWrap: true},
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter, NoWrap: true, Shrink: true},
			render.HTML(`<span id="menu">Open menu</span>`),
			render.HTML(`<div id="area">`)+trail+render.HTML(`</div>`)),
		render.HTML(`<button id="end" type="button">Search and more</button>`))
	body := `<div style="padding: 16px">` + string(toolbar) + `</div>`
	ctx := openKitPage(t, body, 390, 700)
	var got map[string]float64
	probe := `		(() => { const r = s => document.querySelector(s).getBoundingClientRect();
		return { trailH: r("[data-cui-comp=ui-breadcrumbs]").height, trailW: r("[data-cui-comp=ui-breadcrumbs]").width, currentW: r("[aria-current=page]").width, lineH: parseFloat(getComputedStyle(document.querySelector(".fui-breadcrumbs__list")).fontSize) * 2, menuH: r("#menu").height, endRight: r("#end").right, W: document.documentElement.clientWidth, pageScroll: document.documentElement.scrollWidth, };
		})()`
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(probe, &got))
	mustTrue(t, got["trailH"] < got["lineH"], "the trail wraps: %vpx tall at a %vpx line pair", got["trailH"], got["lineH"])
	failIf(t, got["trailW"] < 24 || got["currentW"] < 16, "the toolbar collapses the trail or its current crumb: %v", got)
	mustTrue(t, got["menuH"] < got["lineH"], "the lead control was squeezed onto two lines: %vpx tall", got["menuH"])
	failIf(t, got["endRight"] > got["W"] || got["pageScroll"] > got["W"], "the row overflows the phone: %v", got)
	var visible int
	chromedptest.MustDo(t, ctx, chromedp.EmulateViewport(1200, 800), chromedptest.EvalInto(`		Array.from(document.querySelectorAll('.fui-breadcrumbs__item'))
		.filter(item => getComputedStyle(item).display !== 'none').length`, &visible))
	mustTrue(t, visible == 3, "wide toolbar shows %d crumbs, want all three", visible)
}

func TestCompactTrailDropsTheLeadingSeparator(t *testing.T) {
	chromedptest.Parallel(t)
	trail := ui.Breadcrumbs(ui.BreadcrumbsConfig{CompactMobile: true},
		ui.Crumb{Text: "Home", Href: "/"},
		ui.Crumb{Text: "Projects", Href: "/projects"},
		ui.Crumb{Text: "Billing", Href: "/projects/billing"},
		ui.Crumb{Text: "Issue 42", Current: true})
	ctx := openKitPage(t, string(trail), 390, 700)
	const seps = `		Array.from(document.querySelectorAll('.fui-breadcrumbs__item'))
		.filter(item => getComputedStyle(item).display !== 'none')
		.map(item => { const c = getComputedStyle(item, '::before').content; return c === 'none' || c === 'normal' ? 'none' : c; })`
	phone := evalInto[[]string](t, ctx, seps)
	fatalIf(t, len(phone) != 2, "phone trail shows %d crumbs (%v), want the last two", len(phone), phone)
	mustTrue(t, phone[0] == "none", "the first crumb a phone trail shows draws a separator: %s", phone[0])
	mustContainS(t, phone[1], "/")
	var wide []string
	chromedptest.MustDo(t, ctx, chromedp.EmulateViewport(1200, 800), chromedptest.EvalInto(seps, &wide))
	fatalIf(t, len(wide) != 4 || wide[0] != "none", "wide trail separators = %v, want four crumbs with none before the first", wide)
	for _, s := range wide[1:] {
		mustContainS(t, s, "/")
	}
}

func TestCardActionSitsBesideHeading(t *testing.T) {
	chromedptest.Parallel(t)
	card := ui.Card(ui.CardConfig{
		Heading: "Recent activity", Description: "The newest changes across every entity.",
		Action: ui.Link(ui.LinkConfig{Href: "/audit", Text: "Audit log"}),
	}, render.Text("Ada created INV-1."))
	body := `<div style="width: 480px; padding: 16px">` + string(card) + `</div>`
	ctx := openKitPage(t, body, 800, 600)
	var got map[string]float64
	probe := `(() => { const r = s => document.querySelector(s).getBoundingClientRect(); const h = r(".fui-card__heading"), a = r(".fui-card__action"), d = r(".fui-card__description"), hd = r(".fui-card__header"); return {hTop: h.top, aTop: a.top, aBottom: a.bottom, hBottom: h.bottom, hRight: h.right, aLeft: a.left, aRight: a.right, hdRight: hd.right, dTop: d.top}; })()`
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(probe, &got))
	failIf(t, got["aTop"] >= got["hBottom"] || got["aBottom"] <= got["hTop"], "the action is not level with the heading: %v", got)
	mustTrue(t, got["aLeft"] >= got["hRight"], "the action overlaps the heading: %v", got)
	if diff := got["hdRight"] - got["aRight"]; diff < 20 || diff > 28 {
		t.Errorf("the action does not end at the header's inset (%vpx from its edge): %v", diff, got)
	}
	mustTrue(t, got["dTop"] >= got["hBottom"], "the description left the heading's column: %v", got)
}

func TestCardActionWithHrefPanics(t *testing.T) {
	t.Parallel()
	mustPanic(t, "expected panic", func() {
		ui.Card(ui.CardConfig{Heading: "Blog", Href: "/apps/blog", Action: ui.Link(ui.LinkConfig{Href: "/x", Text: "x"})})
	})
}

func TestCardHeadingHrefCoversTheCardButNotItsControls(t *testing.T) {
	chromedptest.Parallel(t)
	card := ui.Card(ui.CardConfig{
		Heading: "Release 0.98", Description: "Nov 23", HeadingHref: "/blog/0-98", Article: true,
		Footer: render.HTML(`<button id="share" type="button">Share</button>`),
	}, render.HTML(`<p id="body">Breadcrumbs, copy and cards.</p>`+
		`<p><span id="rb" role="button" tabindex="0">Pick</span> <span id="ce" contenteditable="true">Edit me</span> <span id="ti" tabindex="0">Focusable</span></p>`))
	body := `<div style="width: 480px; padding: 16px">` + string(card) + `</div>`
	ctx := openKitPage(t, body, 800, 600)
	var got map[string]string
	probe := `		(() => { const at = el => { const r = el.getBoundingClientRect(); const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2); return hit ? (hit.id || hit.className || hit.tagName) : 'none'; };
		const share = document.getElementById('share');
		return {body: at(document.getElementById('body')), share: at(share), rb: at(document.getElementById('rb')), ce: at(document.getElementById('ce')), ti: at(document.getElementById('ti'))}; })()`
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(probe, &got))
	mustTrue(t, got["body"] == "fui-card__heading-link", "a click on the card's body reaches %q, not the heading's link", got["body"])
	mustTrue(t, got["share"] == "share", "a click on the footer button reaches %q, not the button", got["share"])
	for _, id := range []string{"rb", "ce", "ti"} {
		mustTrue(t, got[id] == id, "a click on the body's #%s reaches %q, not the control", id, got[id])
	}
}

func TestCardHeadingHrefNestedCardKeepsItsOwnLink(t *testing.T) {
	chromedptest.Parallel(t)
	inner := ui.Card(ui.CardConfig{Heading: "Inner", HeadingHref: "/inner"}, render.HTML(`<p id="inner-body">Inner body text that is long enough to click.</p>`))
	outer := ui.Card(ui.CardConfig{Heading: "Outer", HeadingHref: "/outer"}, render.HTML(`<p id="outer-body">Outer body.</p>`), inner)
	ctx := openKitPage(t, `<div style="width: 480px; padding: 16px">`+string(outer)+`</div>`, 800, 600)
	got := evalInto[map[string]string](t, ctx, `(() => { const at = id => { const r = document.getElementById(id).getBoundingClientRect(); const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2); const a = hit && hit.closest('a'); return a ? a.getAttribute('href') : (hit ? hit.tagName : 'none'); }; return {inner: at('inner-body'), outer: at('outer-body')}; })()`)
	failIf(t, got["inner"] != "/inner" || got["outer"] != "/outer", "clicks on the two bodies reach %v, want inner /inner and outer /outer", got)
}

func TestCardHeadingHrefKeepsImageMapRegions(t *testing.T) {
	chromedptest.Parallel(t)
	pixel := "data:image/gif;base64,R0lGODlhAQABAAAAACw="
	card := ui.Card(ui.CardConfig{Heading: "Mapped", HeadingHref: "/card"},
		render.HTML(`<p id="text">Plain text.</p>`+
			`<img id="map-img" src="`+pixel+`" alt="choices" width="120" height="60" usemap="#choices">`+
			`<map name="choices"><area shape="rect" coords="0,0,120,60" href="/region" alt="Region"></map>`))
	ctx := openKitPage(t, `<div style="width: 480px; padding: 16px">`+string(card)+`</div>`, 800, 600)
	got := evalInto[map[string]string](t, ctx, `(() => { const at = id => { const r = document.getElementById(id).getBoundingClientRect(); const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2); const a = hit && hit.closest('a, area'); if (a) return a.getAttribute('href'); return hit ? (hit.id || hit.tagName) : 'none'; }; return {text: at('text'), map: at('map-img')}; })()`)
	mustTrue(t, got["text"] == "/card", "a click on the body text reaches %q, want the heading link /card", got["text"])
	mustTrue(t, got["map"] == "/region", "a click on the image map reaches %q, want its region's link /region", got["map"])
}

func TestPageContainerUsesPageGutter(t *testing.T) {
	chromedptest.Parallel(t)
	widths := map[string]ui.ContainerWidth{"default": "", "narrow": ui.ContainerNarrow, "wide": ui.ContainerWide, "page": ui.ContainerPage}
	var body strings.Builder
	for id, w := range widths {
		body.WriteString(string(ui.Container(ui.ContainerConfig{Width: w, Pad: ui.ContainerPadPage, ID: id}, render.Text("x"))))
	}
	body.WriteString(string(ui.Container(ui.ContainerConfig{Width: ui.ContainerWide, Pad: ui.ContainerPadEnd, ID: "end"}, render.Text("x"))))
	body.WriteString(string(ui.Container(ui.ContainerConfig{Width: ui.ContainerNarrow, Pad: ui.ContainerPadPage, Start: true, ID: "start"}, render.Text("x"))))
	body.WriteString(string(ui.ContentRow(ui.ContentRowConfig{Sidebar: render.Text("nav")},
		render.Tag("div", map[string]string{"class": "layout-content"},
			ui.Container(ui.ContainerConfig{Width: ui.ContainerWide, Pad: ui.ContainerPadPage, ID: "framed"}, render.Text("x")),
			ui.Container(ui.ContainerConfig{Width: ui.ContainerPage, Pad: ui.ContainerPadPage, ID: "framedpage"}, render.Text("x"))))))
	for _, vw := range []int{390, 800, 1440} {
		ctx := openKitPageCSS(t, "body{margin:0}", body.String(), int64(vw), 800)
		var got map[string]float64
		probe := `		(() => { const out = {}; for (const el of document.querySelectorAll('[data-cui-comp="ui-container"]')) { out[el.id] = parseFloat(getComputedStyle(el).paddingLeft);
		} out.framedpageMax = parseFloat(getComputedStyle(document.getElementById('framedpage')).maxWidth); const g = document.createElement('div'); g.style.width = 'var(--size-page-gutter, clamp(20px, 5vw, 32px))';
		document.body.appendChild(g); out.gutter = g.getBoundingClientRect().width; const m = document.createElement('div'); m.style.width = 'var(--size-page-width, 66rem)'; document.body.appendChild(m);
		out.measure = m.getBoundingClientRect().width; return out; })()`
		chromedptest.MustDof(t, ctx, "probe", chromedptest.EvalInto(probe, &got))
		checkPageGutters(t, vw, got)
	}
}

func checkPageGutters(t *testing.T, vw int, got map[string]float64) {
	t.Helper()
	for _, id := range []string{"default", "narrow", "wide", "page", "end"} {
		mustTrue(t, got[id] == got["gutter"], "%dpx: %s page container pads %vpx inline; the page gutter is %vpx", vw, id, got[id], got["gutter"])
	}
	mustTrue(t, got["start"] == 0, "%dpx: a Start page container pads %vpx inline; want 0", vw, got["start"])
	for _, id := range []string{"framed", "framedpage"} {
		mustTrue(t, got[id] == 0, "%dpx: %s page container inside an app frame pads %vpx inline on top of the frame's padding; want 0", vw, id, got[id])
	}
	mustTrue(t, got["framedpageMax"] == got["measure"], "%dpx: a page-width container inside an app frame caps at %vpx; want the page measure %vpx", vw, got["framedpageMax"], got["measure"])
}

func TestContainerStartPinsToFrameEdge(t *testing.T) {
	chromedptest.Parallel(t)
	body := `<div id="frame" style="padding: 24px">` +
		`<p id="sibling">Header</p>` +
		string(ui.Container(ui.ContainerConfig{Width: ui.ContainerNarrow, Start: true, ID: "start"}, render.Text("x"))) +
		string(ui.Container(ui.ContainerConfig{Width: ui.ContainerNarrow, ID: "centered"}, render.Text("x"))) +
		`</div>`
	for _, width := range []int{390, 800, 1440} {
		ctx := openKitPage(t, body, int64(width), 800)
		var got map[string]float64
		probe := `(() => { const r = id => document.getElementById(id).getBoundingClientRect(); const pad = id => parseFloat(getComputedStyle(document.getElementById(id)).paddingLeft); return {sibling: r("sibling").left, start: r("start").left, startPad: pad("start"), centered: r("centered").left, centeredRight: innerWidth - r("centered").right}; })()`
		chromedptest.MustDo(t, ctx, chromedptest.EvalInto(probe, &got))
		failIf(t, got["start"] != got["sibling"] || got["startPad"] != 0, "%dpx: the Start container sits at %v with %vpx gutter; its sibling's text starts at %v", width, got["start"], got["startPad"], got["sibling"])
		failIf(t, width == 1440 && got["centered"] <= got["sibling"], "%dpx: the default container no longer centers: %v", width, got)
	}
}

func TestContentRowDenseOnFinePointer(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	th := theme.Default()
	var css strings.Builder
	for _, e := range registry.All() {
		css.WriteString(e.ServedCSSFor(th))
		css.WriteString("\n")
	}
	head := "<style>" + th.CSSCustomProperties() + "\n" + css.String() + "</style>"
	page := func(dense bool) string {
		tbl := ui.DataTableRows(ui.DataTableConfig{Path: "/x"}, []ui.Column{{Key: "pick", SelectAll: "ids", Fit: true}, {Key: "name", Header: "Name", Sortable: true}}, []ui.Row{{ID: "r1", Cells: map[string]render.HTML{
			"pick": ui.Checkbox(ui.ToggleConfig{Name: "ids", Value: "1", ID: "sel", Label: "Select", LabelHidden: true}),
			"name": render.Text("INV-1010"),
		}}})
		btn := ui.Button(ui.ButtonConfig{Label: "New"})
		search := ui.SearchInput(ui.SearchInputConfig{Name: "q", ID: "q"})
		row := ui.ContentRow(ui.ContentRowConfig{Dense: dense}, `<main><p>`+btn+`</p>`+search+tbl+`</main>`)
		overlay := `<div id="overlay">` + string(ui.Button(ui.ButtonConfig{Label: "Save"})) + `</div>`
		compact := `<div id="compact" style="--fui-density-control-h: 36px">` + string(ui.DataTableRows(ui.DataTableConfig{Path: "/x"}, []ui.Column{{Key: "name", Header: "Name", Sortable: true}}, []ui.Row{{ID: "r1", Cells: map[string]render.HTML{"name": render.Text("INV-1010")}}})) + `</div>`
		return `<div id="row">` + string(row) + `</div>` + overlay + compact
	}
	dense := themeTestPageWithHead(t, head, page(true))
	plain := themeTestPageWithHead(t, head, page(false))
	probe := `		(() => { const h = (sel) => Math.floor(document.querySelector(sel).getBoundingClientRect().height); return { fine: matchMedia("(pointer: fine)").matches,
		row: h("#row tbody td"), head: h("#row thead th"), button: h("#row .fui-button"), search: h("#row .fui-search"), overlay: h("#overlay .fui-button"),
		compactRow: h("#compact tbody td"), compactHead: h("#compact thead th"), }; })()`
	type sizes struct {
		Fine                               bool
		Row, Head, Button, Search, Overlay float64
		CompactRow, CompactHead            float64
	}
	mouseBrowser := []chromedptest.Option{chromedptest.AllocatorOptions(chromedp.Flag("blink-settings", "primaryPointerType=4,availablePointerTypes=4,primaryHoverType=2,availableHoverTypes=2"))}
	measure := func(url string, browser []chromedptest.Option, opts ...chromedp.Action[chromedp.Void]) sizes {
		t.Helper()
		var got sizes
		ctx := chromedptest.Context(t, browser...)
		acts := append(append([]chromedp.Action[chromedp.Void]{}, opts...),
			chromedp.Navigate(url), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedptest.EvalInto(probe, &got))
		chromedptest.MustDo(t, ctx, acts...)
		return got
	}
	mouse := chromedp.EmulateViewport(1000, 600)
	got := measure(dense.URL, mouseBrowser, mouse)
	fatalIf(t, !got.Fine, "the desktop context reports no fine pointer, so the check proves nothing: %+v", got)
	if want := (sizes{Fine: true, Row: 44, Head: 36, Button: 36, Search: 36, Overlay: 36, CompactRow: 44, CompactHead: 36}); got != want {
		t.Errorf("a dense page on a mouse = %+v, want rows 44 and 36px controls, outside the row too", got)
	}
	got = measure(plain.URL, mouseBrowser, mouse)
	if want := (sizes{Fine: true, Row: 52, Head: 44, Button: 44, Search: 44, Overlay: 44, CompactRow: 44, CompactHead: 36}); got != want {
		t.Errorf("a plain page = %+v, want rows 52 and 44px controls, and the compact frame at its own height", got)
	}
	got = measure(dense.URL, nil, chromedp.EmulateViewport(390, 800), chromedptest.Send(emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: true, MaxTouchPoints: 5}))
	fatalIf(t, got.Fine, "touch emulation still reports a fine pointer: %+v", got)
	failIf(t, got.Row != 52 || got.Button != 44 || got.Search != 44 || got.Overlay != 44, "a dense page on a touch screen = %+v, want the 44px targets", got)
}

func TestCopyButtonKeepsItsWidthWhenCopied(t *testing.T) {
	chromedptest.Parallel(t)
	body := string(ui.CopyButton(ui.CopyButtonConfig{ID: "shorter", Target: "ready", Label: "Copy link", Icon: "link", Ghost: true})) +
		string(ui.CopyButton(ui.CopyButtonConfig{ID: "longer", Target: "ready", Label: "Copy"})) +
		string(ui.CopyButton(ui.CopyButtonConfig{ID: "icon", Target: "ready", IconOnly: true, Inline: true}))
	ctx := openKitPage(t, body, 400, 300)
	var got map[string]map[string]float64
	var shown map[string]string
	var apart map[string]float64
	chromedptest.MustDo(t, ctx,
		chromedptest.EvalInto(`(() => { const out = {}; for (const id of ['shorter', 'longer', 'icon']) { const b = document.getElementById(id), w = b.closest('[data-hui-copy]'); const idle = b.getBoundingClientRect().width; w.setAttribute('data-hui-copy-state', 'done'); out[id] = {idle, done: b.getBoundingClientRect().width}; w.removeAttribute('data-hui-copy-state'); } return out; })()`, &got),
		chromedptest.EvalInto(`		(() => { const b = document.getElementById('longer'), w = b.closest('[data-hui-copy]'); const seen = () => [...b.querySelectorAll('span')].filter(s => { const c = getComputedStyle(s);
		return c.display !== 'none' && c.visibility !== 'hidden' && c.opacity !== '0' && c.clipPath === 'none'; }).map(s => s.textContent).join(','); const out = {idle: seen()};
		for (const s of ['done', 'failed']) { w.setAttribute('data-hui-copy-state', s); out[s] = seen(); } return out; })()`, &shown),
		chromedptest.EvalInto(`		(() => { const out = {}; for (const id of ['shorter', 'longer']) { const b = document.getElementById(id), w = b.closest('[data-hui-copy]');
		const mid = (part) => { const r = b.querySelector('.fui-copy-btn__' + part).getBoundingClientRect(); return [r.x + r.width / 2, r.y + r.height / 2]; };
		for (const [state, part] of [['done', 'copied'], ['failed', 'failed']]) { w.setAttribute('data-hui-copy-state', state); const [x, y] = mid('label'), [px, py] = mid(part); out[id + ' ' + part] = Math.hypot(px - x, py - y);
		} } return out; })()`, &apart),
	)
	for id, w := range got {
		failIf(t, w["idle"] == 0 || math.Abs(w["idle"]-w["done"]) > 0.5, "%s: %.1fpx idle, %.1fpx copied; the button must keep its width", id, w["idle"], w["done"])
	}
	mustTrue(t, len(apart) == 4, "measured %v, want two words on two buttons", apart)
	for word, d := range apart {
		mustTrue(t, d <= 1, "%s: the word sits %.1fpx from the label it replaces, want the same place", word, d)
	}
	failIf(t, shown["idle"] != "Copy" || shown["done"] != "Copied" || shown["failed"] != "Not copied", "words on screen by state: %v", shown)
}

func TestChoiceMessageSitsUnderItsLabel(t *testing.T) {
	chromedptest.Parallel(t)
	body := string(ui.Radio(ui.ToggleConfig{ID: "hinted", Name: "d", Value: "a", Label: "Rolling", Help: "One at a time."})) +
		string(ui.Radio(ui.ToggleConfig{ID: "errored", Name: "d", Value: "b", Label: "Canary", Error: "Needs a probe."})) +
		string(ui.Switch(ui.ToggleConfig{ID: "sw", Name: "s", Label: "Alerts", Help: "Email only."}))
	ctx := openKitPage(t, `<div style="display:grid;width:340px">`+body+`</div>`, 400, 400)
	var got map[string]float64
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`		(() => { const text = (el) => { const r = document.createRange(); r.selectNodeContents(el.firstChild); return r.getBoundingClientRect(); }; const label = (id) => text(document.getElementById(id).nextElementSibling);
		const hint = text(document.querySelector('.fui-choice__hint')); const err = text(document.getElementById('errored-error')), sw = text(document.getElementById('sw-hint'));
		return { hintX: hint.x - label('hinted').x, errX: err.x - label('errored').x, swX: sw.x - label('sw').x, hintGap: hint.top - label('hinted').bottom, errGap: err.top - label('errored').bottom, target: document.getElementById('errored').closest('label').getBoundingClientRect().height, };
		})()`, &got))
	for _, k := range []string{"hintX", "errX", "swX"} {
		mustTrue(t, math.Abs(got[k]) <= 1, "%s: the message starts %.1fpx from its label's text, want 0", k, got[k])
	}
	mustTrue(t, got["errGap"]-got["hintGap"] <= 6, "the error sits %.1fpx under its label, a hint %.1fpx", got["errGap"], got["hintGap"])
	mustTrue(t, got["target"] >= 44, "the errored row is %.1fpx tall, under the 44px touch target", got["target"])
}

func TestGroupErrorKeepsItsLastOptionInLine(t *testing.T) {
	chromedptest.Parallel(t)
	body := string(ui.CheckboxGroup(ui.CheckboxGroupConfig{Name: "ev", Legend: "Events", Options: []ui.CheckboxGroupOption{{Value: "a", Label: "Alpha"}, {Value: "b", Label: "Beta"}}}))
	ctx := openKitPage(t, body, 400, 400)
	pads := evalInto[[]string](t, ctx, `(() => { const rows = [...document.querySelectorAll('.fui-choice-group .fui-choice')]; const p = document.createElement('p'); p.setAttribute('data-hui-field-error', 'live'); p.textContent = 'Pick one.'; rows.at(-1).after(p); return rows.map((r) => getComputedStyle(r).paddingTop); })()`)
	failIf(t, len(pads) != 2 || pads[0] != pads[1], "padding above the options = %v, want two equal values", pads)
}

func TestDataTableCardsCellsFitContent(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	th := theme.Default()
	css := allKitCSS(th)
	head := `<meta name="viewport" content="width=device-width, initial-scale=1">` +
		"<style>" + th.CSSCustomProperties() + "\n" + css + "</style>"
	cols := []ui.Column{{Key: "a", Header: "Invoice"}, {Key: "b", Header: "Amount"}}
	empty := ui.DataTableRows(ui.DataTableConfig{
		Responsive: ui.ResponsiveCards,
		Empty:      ui.EmptyStateConfig{Title: "No payments yet", Description: "They will appear here once created."},
	}, cols, nil)
	tall := ui.DataTableRows(ui.DataTableConfig{Responsive: ui.ResponsiveCards}, cols, []ui.Row{{Cells: map[string]render.HTML{"a": render.Text(strings.Repeat("a long wrapping value ", 8)), "b": render.Text("1.00")}}})
	mixed := ui.DataTableRows(ui.DataTableConfig{Responsive: ui.ResponsiveCards}, []ui.Column{{Key: "a", Header: "Record"}, {Key: "b"}}, []ui.Row{{Cells: map[string]render.HTML{
		"a": render.HTML(`<span id="p1">Role · </span><b id="p2">billing</b>`), "b": render.HTML(`<a id="c1" href="/a">Edit</a><a id="c2" href="/b">View</a>`),
	}}})
	body := `<div id="empty">` + string(empty) + `</div><div id="tall">` + string(tall) + `</div><div id="mixed">` + string(mixed) + `</div>`
	srv := themeTestPageWithHead(t, head, body)
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(390, 844), prefersScheme("light"))
	var png []byte
	if err := chromedp.Do(ctx, chromedptest.Into(&png, chromedp.FullScreenshot(100))); err == nil {
		_ = os.WriteFile(filepath.Join(t.ArtifactDir(), "cards.png"), png, 0o600)
	}
	var got map[string]any
	geom := `		(() => { const out = {}; for (const id of ["empty", "tall"]) { const sc = document.querySelector("#" + id + " .fui-data-table__scroll"); const thead = document.querySelector("#" + id + " thead");
		out[id + "Cards"] = getComputedStyle(thead).position === "absolute"; out[id + "Clipped"] = sc.scrollHeight - sc.clientHeight; out[id + "Wide"] = sc.scrollWidth - sc.clientWidth;
		} const td = document.querySelector("#empty tbody td"); const es = document.querySelector("#empty .fui-empty-state");
		const pad = parseFloat(getComputedStyle(td).paddingInlineStart) + parseFloat(getComputedStyle(td).paddingInlineEnd); out.emptyGap = td.clientWidth - pad - es.getBoundingClientRect().width;
		const r = id => document.getElementById(id).getBoundingClientRect(); out.partGap = r("p2").left - r("p1").right; out.partEnd = r("p2").right;
		out.cellEnd = document.querySelector("#mixed tbody td").getBoundingClientRect().right; out.controlGap = r("c2").left - r("c1").right; return out; })()`
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(geom, &got))
	for _, id := range []string{"empty", "tall"} {
		fatalIf(t, got[id+"Cards"] != true, "%s table is not in cards mode at 390px: %v", id, got)
		if px, _ := got[id+"Clipped"].(float64); px > 1 {
			t.Errorf("%s table clips %vpx of its cards", id, px)
		}
		if px, _ := got[id+"Wide"].(float64); px > 1 {
			t.Errorf("%s table's cards run %vpx past the phone", id, px)
		}
	}
	if px, _ := got["emptyGap"].(float64); px > 1 {
		t.Errorf("empty state is %vpx narrower than its card", px)
	}
	if px, _ := got["partGap"].(float64); px > 1 {
		t.Errorf("a value's parts sit %vpx apart; they read as one run", px)
	}
	if end, cell := got["partEnd"].(float64), got["cellEnd"].(float64); cell-end > 1 {
		t.Errorf("a value ends %vpx short of its card line's end", cell-end)
	}
	if px, _ := got["controlGap"].(float64); px < 4 {
		t.Errorf("a label-less cell's controls sit %vpx apart; they need their gap", px)
	}
}

func TestDataTableFitAndHeaderAlignment(t *testing.T) {
	chromedptest.Parallel(t)
	box := func(v string) render.HTML {
		return ui.Checkbox(ui.ToggleConfig{Name: "ids", Value: v, ID: "sel-" + v, Label: "Select " + v, LabelHidden: true})
	}
	tbl := ui.DataTableRows(ui.DataTableConfig{Path: "/x"}, []ui.Column{
		{Key: "pick", SelectAll: "ids", Fit: true},
		{Key: "name", Header: "Name", Sortable: true},
		{Key: "amount", Header: "Amount", Sortable: true, Align: "end"},
		{Key: "menu", Fit: true, Align: "end"},
	}, []ui.Row{
		{ID: "r1", Cells: map[string]render.HTML{"pick": box("1"), "name": render.Text("INV-1010"), "amount": render.Text("$99.00"), "menu": render.Text("…")}},
		{ID: "r2", Cells: map[string]render.HTML{"pick": box("2"), "name": render.Text("INV-1011"), "amount": render.Text("$299.00"), "menu": render.Text("…")}},
	})
	body := `<div style="width: 900px; padding: 16px">` + string(tbl) + `</div>`
	ctx := openKitPage(t, body, 1000, 600)
	var got map[string]any
	probe := `		(() => { const r = e => e.getBoundingClientRect(); const text = el => { const g = document.createRange(); g.selectNodeContents(el); return g.getBoundingClientRect(); };
		const ths = document.querySelectorAll("thead th"), tds = document.querySelectorAll("tbody tr:first-child td"); const all = document.querySelector("[data-hui-table-select-all]");
		const row = document.querySelector("#sel-1"); const a = ths[2].querySelector("a");
		return { pickW: r(ths[0]).width, nameW: r(ths[1]).width, nameHead: text(ths[1].querySelector("a")).left, nameCell: text(tds[1]).left, amountHead: r(a).right - parseFloat(getComputedStyle(a).paddingRight), amountCell: text(tds[2]).right, allW: r(all).width, rowW: r(row).width, allRadius: getComputedStyle(all).borderTopLeftRadius, rowRadius: getComputedStyle(row).borderTopLeftRadius, mixed: getComputedStyle(all).backgroundImage, mixedBorder: getComputedStyle(all).borderTopColor, checkedBorder: getComputedStyle(document.querySelector("#sel-2")).borderTopColor, unchecked: getComputedStyle(row).backgroundImage, uncheckedBorder: getComputedStyle(row).borderTopColor, };
		})()`
	set := `document.querySelector("[data-hui-table-select-all]").indeterminate = true; document.querySelector("#sel-2").checked = true`
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](set), chromedp.Sleep(400*time.Millisecond), chromedptest.EvalInto(probe, &got))
	f := func(k string) float64 { v, _ := got[k].(float64); return v }
	mustTrue(t, f("pickW") <= 60, "the fitted select column took spare width: %v", got)
	mustTrue(t, math.Abs(f("nameHead")-f("nameCell")) <= 1, "a start-aligned sort label sits off its values: %v", got)
	mustTrue(t, math.Abs(f("amountHead")-f("amountCell")) <= 1, "an end-aligned sort control sits off its values' end: %v", got)
	failIf(t, f("allW") != f("rowW") || got["allRadius"] != got["rowRadius"], "the select-all box is not the rows' checkbox: %v", got)
	failIf(t, !strings.Contains(fmt.Sprint(got["mixed"]), "linear-gradient") || got["unchecked"] != "none" || got["mixedBorder"] != got["checkedBorder"] || got["mixedBorder"] == got["uncheckedBorder"], "a mixed select-all is not filled: %v", got)
}

func TestDataTableRefusesFitWithWrap(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), "Fit and Wrap") {
			t.Fatalf("a column with Fit and Wrap rendered: %v", r)
		}
	}()
	ui.DataTableRows(ui.DataTableConfig{}, []ui.Column{{Key: "note", Header: "Note", Fit: true, Wrap: true}}, nil)
}

type tablePanelCase struct {
	name, id, pad, wrap string
	above               bool
}

func TestDataTablePanelsEscapeTheScrollBox(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	head := `<meta name="viewport" content="width=device-width, initial-scale=1">` + kitHead(t, true)
	menu := ui.Menu(ui.MenuConfig{
		ID: "rowmenu", Label: "Row actions", IconOnly: true, Position: ui.MenuBottomEnd,
		Items: []ui.MenuItem{{Label: "View", Href: "#v"}, {Label: "Copy link", Href: "#c"}, {Label: "Duplicate", Href: "#d"}, {Label: "Delete", Href: "#x"}},
	})
	drop := ui.Dropdown(ui.DropdownConfig{ID: "rowdrop", Label: "Edit", Align: ui.DropdownEnd, Content: render.HTML(`<p>one</p><p>two</p><p>three</p><p>four</p><p>five</p>`)})
	table := ui.DataTableRows(ui.DataTableConfig{}, []ui.Column{{Key: "name", Header: "Name"}, {Key: "act", Header: "Actions", Align: "end"}}, []ui.Row{{Cells: map[string]render.HTML{"name": "First", "act": drop}}, {Cells: map[string]render.HTML{"name": "Last", "act": menu}}})
	for _, tc := range []tablePanelCase{
		{"menu below", "rowmenu", "", "", false},
		{"dropdown below", "rowdrop", "", "", false},
		{"menu flips up", "rowmenu", `<div style="block-size: 640px"></div>`, "", true},
		{"inside a transform", "rowmenu", "", "transform: translateX(40px);", false},
	} {
		t.Run(tc.name, func(t *testing.T) { dataTablePanelEscapes(t, head, table, tc) })
	}
}

func dataTablePanelEscapes(t *testing.T, head string, table render.HTML, tc tablePanelCase) {
	srv := themeTestPageWithHead(t, head, tc.pad+`<div style="padding: 32px;`+tc.wrap+`">`+string(table)+`</div>`)
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(1024, 768), prefersScheme("light"))
	mustPollJS(t, ctx, moduleLoaded("headless-disclosure"), "headless-disclosure never loaded")
	open := `(() => { const d = (document.getElementById("` + tc.id + `") || document.getElementById("` + tc.id + `-panel")).closest("details"); d.scrollIntoView({block: "nearest"}); d.querySelector(":scope > summary").click(); return true; })()`
	mustExecJS(t, ctx, open)
	settled := `(() => { const d = (document.getElementById("` + tc.id + `") || document.getElementById("` + tc.id + `-panel")).closest("details");
		const p = d.querySelector(":scope > :not(summary)");
		const box = d.closest(".fui-data-table__scroll");
		const r = p.getBoundingClientRect(), b = box.getBoundingClientRect(), s = d.querySelector(":scope > summary").getBoundingClientRect();
		if (!d.open || r.height === 0) return "";
		const hit = document.elementFromPoint(r.left + r.width / 2, r.bottom - 4);
		return JSON.stringify({
			shown: !!hit && p.contains(hit),
			boxScrolled: box.scrollTop,
			boxGrew: box.scrollHeight - box.clientHeight,
			above: r.bottom <= s.top + 1,
			below: r.top >= s.bottom - 1,
			inView: r.top >= 0 && r.bottom <= window.innerHeight && r.left >= 0 && r.right <= document.documentElement.clientWidth,
			endAligned: Math.abs(r.right - s.right) <= 1,
			pastBox: r.bottom > b.bottom || r.top < b.top,
		});
	})()`
	var got string
	mustPollJS(t, ctx, settled+` !== ""`, "the panel never opened")
	chromedptest.MustDo(t, ctx, chromedp.Sleep(300*time.Millisecond))
	got = evalString(ctx, settled)
	mustContainS(t, got, `"shown":true`, `"boxScrolled":0`, `"boxGrew":0`, `"inView":true`, `"endAligned":true`)
	side := `"below":true`
	if tc.above {
		side = `"above":true`
	}
	mustContainS(t, got, side)
	if tc.above {
		checkPanelKeepsItsPlaceOnScroll(t, ctx, tc.id)
	}
	closeJS := `(() => { const d = (document.getElementById("` + tc.id + `") || document.getElementById("` + tc.id + `-panel")).closest("details");
		d.querySelector(":scope > summary").click();
		return true;
	})()`
	mustExecJS(t, ctx, closeJS)
	cleared := `(() => { const d = (document.getElementById("` + tc.id + `") || document.getElementById("` + tc.id + `-panel")).closest("details");
		return !d.open && d.querySelector(":scope > :not(summary)").style.position === "";
	})()`
	mustTrue(t, pollJS(ctx, cleared), "the closed panel kept its floating styles")
}

func checkPanelKeepsItsPlaceOnScroll(t *testing.T, ctx context.Context, id string) {
	t.Helper()
	gap := `(() => { const d = (document.getElementById("` + id + `") || document.getElementById("` + id + `-panel")).closest("details");
		return d.querySelector(":scope > summary").getBoundingClientRect().top - d.querySelector(":scope > :not(summary)").getBoundingClientRect().bottom;
	})()`
	before := evalString(ctx, `String(`+gap+`)`)
	moved := evalString(ctx, `(() => { const y = window.scrollY; window.scrollBy(0, -40); return String(y - window.scrollY); })()`)
	fatalIf(t, moved == "0", "the page did not scroll")
	if !pollJS(ctx, `String(`+gap+`) === "`+before+`"`) {
		t.Errorf("the panel left its trigger on scroll: gap %s, was %s", evalString(ctx, `String(`+gap+`)`), before)
	}
}

func TestDataTablePhoneHeaderShownWhileFocused(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	th := theme.Default()
	css := allKitCSS(th)
	head := `<meta name="viewport" content="width=device-width, initial-scale=1">` +
		"<style>" + th.CSSCustomProperties() + "\n" + css + "</style>"
	for _, mode := range []ui.ResponsiveMode{ui.ResponsiveCards, ui.ResponsiveRows} {
		t.Run(string(mode), func(t *testing.T) {
			table := ui.DataTableRows(ui.DataTableConfig{Responsive: mode}, []ui.Column{
				{Key: "name", Header: "Name", Sortable: true, Phone: ui.PhoneTitle},
				{Key: "mrr", Header: "MRR", Sortable: true, Align: "end", Phone: ui.PhoneDetail},
			}, []ui.Row{{Cells: map[string]render.HTML{"name": render.Text("Ada"), "mrr": render.Text("$99.00")}}})
			body := `<button id="before">before</button>` + string(table)
			srv := themeTestPageWithHead(t, head, body)
			ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(375, 812))
			probe := `		(() => { const a = document.activeElement; if (!a || !a.classList.contains("fui-data-table__sort")) return "focus is on " + (a && a.outerHTML); const r = a.getBoundingClientRect();
		const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2); return hit && a.contains(hit) ? "" : "the focused sort link is not drawn: " + JSON.stringify(r); })()`
			var got, hidden string
			chromedptest.MustDo(t, ctx,
				chromedp.Focus(chromedp.CSS("#before")), chromedp.KeyEvent(kb.Tab), chromedp.KeyEvent(kb.Tab), chromedptest.EvalInto(probe, &got),
				chromedp.Focus(chromedp.CSS("#before")),
				chromedptest.EvalInto(`(() => { const a = document.querySelector(".fui-data-table__sort"), r = a.getBoundingClientRect(); const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2); return hit && a.contains(hit) ? "the unfocused header is drawn on a phone" : ""; })()`, &hidden),
			)
			if got != "" {
				t.Error(got)
			}
			if hidden != "" {
				t.Error(hidden)
			}
		})
	}
}

func TestDataTableRowsOnPhone(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	th := theme.Default()
	css := allKitCSS(th)
	head := `<meta name="viewport" content="width=device-width, initial-scale=1">` +
		"<style>" + th.CSSCustomProperties() + "\n" + css + "</style>"
	table := ui.DataTableRows(ui.DataTableConfig{Responsive: ui.ResponsiveRows}, []ui.Column{
		{Key: "s", Fit: true, Phone: ui.PhoneLead},
		{Key: "name", Header: "Name", Phone: ui.PhoneTitle},
		{Key: "email", Header: "Email", Phone: ui.PhoneSubtitle},
		{Key: "company", Header: "Company"},
		{Key: "notes", Header: "Notes", Wrap: true},
		{Key: "status", Header: "Status", Phone: ui.PhoneMeta},
		{Key: "mrr", Header: "MRR", Align: "end", Phone: ui.PhoneDetail},
		{Key: "a", Fit: true, Align: "end", Phone: ui.PhoneEnd},
	}, []ui.Row{{Cells: map[string]render.HTML{
		"s":     ui.Checkbox(ui.ToggleConfig{Name: "ids", ID: "sel", Value: "1", Label: "Select Ada", LabelHidden: true}),
		"name":  render.HTML(`<a id="title" href="/c/1">Ada Lovelace of the Analytical Engine Company</a>`),
		"email": render.HTML(`<span id="sub">ada@analytical-engine.example</span>`), "company": render.HTML(`<span id="co">Babbage Ltd</span>`),
		"notes":  render.Text(strings.Repeat("a long note ", 20)),
		"status": render.HTML(`<span id="meta">active</span>`), "mrr": render.HTML(`<span id="detail">$99.00</span>`),
		"a": render.HTML(`<button id="menu">…</button>`),
	}}})
	body := `<div id="t">` + string(table) + `</div>`
	srv := themeTestPageWithHead(t, head, body)
	geom := `		(() => { const r = id => { const e = document.getElementById(id); return (e.closest("td") || e).getBoundingClientRect(); }; const sc = document.querySelector("#t .fui-data-table__scroll");
		return { wide: sc.scrollWidth - sc.clientWidth, coShown: r("co").width > 0, titleBottom: r("title").bottom, subTop: r("sub").top, titleLeft: r("title").left, subLeft: r("sub").left, selRight: r("sel").right, metaLeft: r("meta").left, selWidth: document.getElementById("sel").getBoundingClientRect().width, selClipped: (() => { const b = document.getElementById("sel").getBoundingClientRect(), c = document.getElementById("sel").closest("td").getBoundingClientRect();
		return b.left < c.left - 0.5 || b.right > c.right + 0.5;
		})(), titleRight: r("title").right, metaBottom: r("meta").bottom, detailTop: r("detail").top, menuLeft: r("menu").left, detailRight: r("detail").right, theadHidden: getComputedStyle(document.querySelector("#t thead")).position === "absolute", };
		})()`
	phone := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(375, 812), prefersScheme("light"))
	var png []byte
	if err := chromedp.Do(phone, chromedptest.Into(&png, chromedp.FullScreenshot(100))); err == nil {
		_ = os.WriteFile(filepath.Join(t.ArtifactDir(), "rows.png"), png, 0o600)
	}
	var got map[string]any
	chromedptest.MustDof(t, phone, "geometry", chromedptest.EvalInto(geom, &got))
	checkPhoneRows(t, got)
	desk := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(1280, 800), prefersScheme("light"))
	chromedptest.MustDof(t, desk, "geometry", chromedptest.EvalInto(geom, &got))
	failIf(t, got["theadHidden"] == true || got["coShown"] != true, "a wide rows-mode table is not a table: %v", got)
}

func TestDataTableTruncatedColumn(t *testing.T) {
	chromedptest.Parallel(t)
	table := ui.DataTableRows(ui.DataTableConfig{}, []ui.Column{{Key: "a", Header: "Job"}, {Key: "e", Header: "Last error", Truncate: true}}, []ui.Row{{Cells: map[string]render.HTML{
		"a": render.Text("j1"),
		"e": ui.InlineCodeDanger("webhook: 502 Bad Gateway from " + strings.Repeat("https://hooks.example.com/billing/", 6)),
	}}})
	ctx := openKitPage(t, `<div id="t" style="inline-size: 900px">`+string(table)+`</div>`, 1280, 800, prefersScheme("light"))
	got := evalInto[map[string]any](t, ctx, `(() => { const td = document.querySelector("#t td.is-truncate"); const sc = document.querySelector("#t .fui-data-table__scroll"); return {w: td.getBoundingClientRect().width, cut: td.scrollWidth > td.clientWidth, h: td.getBoundingClientRect().height, wide: sc.scrollWidth - sc.clientWidth}; })()`)
	mustTrue(t, got["cut"] == true, "the value was not cut: %v", got)
	if wide, _ := got["wide"].(float64); wide > 1 {
		t.Errorf("the table scrolls %vpx sideways", wide)
	}
}

func TestDataTableRowsNarrowKeepTitle(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	th := theme.Default()
	th.Spacing.SM = style.Spacing{Name: "sm", Value: 8}
	th.Spacing.MD = style.Spacing{Name: "md", Value: 12}
	css := allKitCSS(th)
	head := `<meta name="viewport" content="width=device-width, initial-scale=1">` +
		"<style>" + th.CSSCustomProperties() + "\n" + css + "</style>"
	table := ui.DataTableRows(ui.DataTableConfig{Responsive: ui.ResponsiveRows}, []ui.Column{
		{Key: "s", Fit: true, Phone: ui.PhoneLead},
		{Key: "name", Header: "Name", Phone: ui.PhoneTitle},
		{Key: "stock", Header: "In stock", Phone: ui.PhoneSubtitle},
		{Key: "category", Header: "Category", Phone: ui.PhoneMeta},
		{Key: "price", Header: "Price", Align: "end", Phone: ui.PhoneDetail},
		{Key: "a", Fit: true, Align: "end", Phone: ui.PhoneEnd},
	}, []ui.Row{{Cells: map[string]render.HTML{
		"s":        ui.Checkbox(ui.ToggleConfig{Name: "ids", ID: "sel", Value: "1", Label: "Select", LabelHidden: true}),
		"name":     render.HTML(`<a id="title" href="/p/1">Cordless Drill</a>`),
		"stock":    ui.StatusBadge(ui.StatusBadgeConfig{Label: "Yes", ID: "sub"}),
		"category": ui.StatusBadge(ui.StatusBadgeConfig{Label: "Accessories", Dot: true, ID: "meta"}),
		"price":    render.HTML(`<span id="detail">129.00</span>`), "a": render.HTML(`<button id="menu" style="inline-size: 36px">…</button>`),
	}}})
	srv := themeTestPageWithHead(t, head, `<div id="t" style="padding-inline: 24px">`+string(table)+`</div>`)
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(320, 720), prefersScheme("light"))
	var got map[string]any
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`		(() => { const cell = id => document.getElementById(id).closest("td"); const box = id => document.getElementById(id).getBoundingClientRect(); const sc = document.querySelector("#t .fui-data-table__scroll");
		const t = cell("title"), m = cell("meta");
		return { titleCut: t.scrollWidth > t.clientWidth + 0.5, titleW: t.clientWidth, metaCut: m.scrollWidth > m.clientWidth + 0.5 || box("meta").right > m.getBoundingClientRect().right + 0.5, overlap: (() => { const a = box("meta"), b = box("detail");
		return a.left < b.right && b.left < a.right && a.top < b.bottom && b.top < a.bottom;
		})(), wide: sc.scrollWidth - sc.clientWidth, menuLeft: box("menu").left, detailRight: box("detail").right, metaRight: box("meta").right, }; })()`, &got))
	f := func(k string) float64 { v, _ := got[k].(float64); return v }
	mustTrue(t, got["titleCut"] != true, "the title is cut to %.0fpx at 320px: %v", f("titleW"), got)
	mustTrue(t, got["metaCut"] != true, "the meta badge is cut at 320px: %v", got)
	mustTrue(t, got["overlap"] != true, "the meta badge runs over the detail: %v", got)
	mustTrue(t, f("wide") <= 1, "the rows scroll %vpx sideways", f("wide"))
	failIf(t, f("menuLeft") < f("detailRight") || f("menuLeft") < f("metaRight"), "the row menu overlaps the meta or detail: %v", got)
}

func TestDataTableRowsFitCellsKeepTheirContent(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	th := theme.Default()
	css := allKitCSS(th)
	head := `<meta name="viewport" content="width=device-width, initial-scale=1">` +
		"<style>" + th.CSSCustomProperties() + "\n" + css + "</style>"
	table := ui.DataTableRows(ui.DataTableConfig{Responsive: ui.ResponsiveRows}, []ui.Column{
		{Key: "event", Header: "Event", Phone: ui.PhoneTitle},
		{Key: "status", Header: "Status", Fit: true, Phone: ui.PhoneMeta},
		{Key: "code", Header: "Response", Fit: true, Phone: ui.PhoneDetail},
		{Key: "when", Header: "When", Fit: true, Phone: ui.PhoneSubtitle},
	}, []ui.Row{{Cells: map[string]render.HTML{
		"event":  render.HTML(`<span id="title">webhook.test</span>`),
		"status": ui.StatusBadge(ui.StatusBadgeConfig{Label: "Retrying", ID: "meta"}),
		"code":   render.HTML(`<span id="detail">502</span>`), "when": render.HTML(`<span id="sub">just now</span>`),
	}}})
	for _, width := range []int64{375, 320} {
		srv := themeTestPageWithHead(t, head, `<div id="t">`+string(table)+`</div>`)
		ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(width, 720), prefersScheme("light"))
		var cut []string
		chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`["meta", "detail", "sub"].filter(id => {
			const e = document.getElementById(id), td = e.closest("td");
			return td.scrollWidth > td.clientWidth + 0.5 || td.getBoundingClientRect().width < e.scrollWidth - 0.5;
		})`, &cut))
		mustTrue(t, len(cut) <= 0, "at %dpx these Fit cells are cut: %v", width, cut)
	}
}

func checkPhoneRows(t *testing.T, got map[string]any) {
	t.Helper()
	f := func(k string) float64 { v, _ := got[k].(float64); return v }
	fatalIf(t, got["theadHidden"] != true, "the header row shows on a phone: %v", got)
	mustTrue(t, f("wide") <= 1, "the phone rows scroll %vpx sideways", f("wide"))
	mustTrue(t, got["coShown"] != true, "an unslotted column is drawn on a phone")
	failIf(t, f("subTop") < f("titleBottom")-1 || f("subLeft")-f("titleLeft") > 1 || f("titleLeft")-f("subLeft") > 1, "the subtitle is not under the title: %v", got)
	failIf(t, f("selWidth") < 12 || got["selClipped"] == true, "the selection box is clipped on a phone: %v", got)
	mustTrue(t, f("titleLeft") >= f("selRight"), "the selection box is not before the title: %v", got)
	mustTrue(t, f("metaLeft") >= f("titleRight"), "the meta is not after the title: %v", got)
	mustTrue(t, f("detailTop") >= f("metaBottom")-1, "the detail is not under the meta: %v", got)
	mustTrue(t, f("menuLeft") >= f("detailRight"), "the row menu is not at the end: %v", got)
}

func TestDataTableScrollKeepsPageWidth(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	th := theme.Default()
	css := allKitCSS(th)
	head := `<meta name="viewport" content="width=device-width, initial-scale=1">` +
		"<style>" + th.CSSCustomProperties() + "\n" + css + "</style>"
	var cols []ui.Column
	cells := map[string]render.HTML{}
	for _, k := range []string{"a", "b", "c", "d", "e", "f"} {
		cols = append(cols, ui.Column{Key: k, Header: "Column " + k})
		cells[k] = render.HTML(`<span style="white-space: nowrap">a value wide enough</span>` + `<span class="fui-visually-hidden">hidden label</span>`)
	}
	table := ui.DataTableRows(ui.DataTableConfig{}, cols, []ui.Row{{Cells: cells}})
	srv := themeTestPageWithHead(t, head, string(table))
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(390, 844), prefersScheme("light"))
	var got map[string]float64
	geom := `(() => ({ page: document.documentElement.scrollWidth, view: document.documentElement.clientWidth, table: document.querySelector(".fui-data-table__scroll").scrollWidth, }))()`
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(geom, &got))
	fatalIf(t, got["table"] <= got["view"], "the fixture table does not overflow the phone: %v", got)
	mustTrue(t, got["page"] <= got["view"]+1, "the page scrolls sideways: document %vpx in a %vpx viewport", got["page"], got["view"])
}

func TestDataTableCellsHoldOneLine(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	th := theme.Default()
	css := allKitCSS(th)
	head := `<meta name="viewport" content="width=device-width, initial-scale=1">` +
		"<style>" + th.CSSCustomProperties() + "\n" + css + "</style>"
	table := ui.DataTableRows(ui.DataTableConfig{}, []ui.Column{
		{Key: "time", Header: "Time"},
		{Key: "amount", Header: "Amount", Align: "end"},
		{Key: "note", Header: "Note", Wrap: true},
		{Key: "record", Header: "Record"},
		{Key: "actor", Header: "Actor"},
	}, []ui.Row{{Cells: map[string]render.HTML{
		"time":   render.HTML(`<span id="time">2026-10-07 08:10 UTC</span>`),
		"amount": render.HTML(`<span id="amount">1,299.00 USD</span>`),
		"note":   render.HTML(`<span id="note">A customer asked for the invoice to be split across two cost centres next quarter</span>`),
		"record": render.HTML(`d6e20896-980b-4eac-9c98-3858d6b8e36f`), "actor": render.HTML(`admin@meridian.dev`),
	}}})
	srv := themeTestPageWithHead(t, head, string(table))
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(390, 844), prefersScheme("light"))
	var got map[string]float64
	geom := `(() => { const lines = id => document.getElementById(id).getClientRects().length; return {time: lines("time"), amount: lines("amount"), note: lines("note"), page: document.documentElement.scrollWidth, view: document.documentElement.clientWidth, end: getComputedStyle(document.getElementById("amount").closest("td")).textAlign === "end" ? 1 : 0}; })()`
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(geom, &got))
	failIf(t, got["time"] != 1 || got["amount"] != 1, "a cell wrapped: time %v lines, amount %v lines", got["time"], got["amount"])
	mustTrue(t, got["note"] >= 2, "the Wrap column did not wrap: %v lines", got["note"])
	mustTrue(t, got["end"] == 1, "an end-aligned column lost its alignment")
	mustTrue(t, got["page"] <= got["view"]+1, "the page scrolls sideways: %v in %v", got["page"], got["view"])
}

func TestDetailListStackedLinesUpWithFields(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	th := theme.Default()
	css := allKitCSS(th)
	head := `<meta name="viewport" content="width=device-width, initial-scale=1">` +
		"<style>" + th.CSSCustomProperties() + "\n" + css + "</style>"
	body := ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		ui.TextField(ui.TextFieldConfig{Name: "number", Label: "Number", ID: "number", Value: "INV-1010"}),
		ui.DetailList(ui.DetailListConfig{Stacked: true, ExtraAttrs: map[string]string{"data-test": "ro"}, Items: []ui.DetailItem{{Label: "Status", Value: render.Text("Open")}}}),
	)
	for _, width := range []int64{1280, 390} {
		srv := themeTestPageWithHead(t, head, `<div style="padding: 24px; max-inline-size: 40rem">`+string(body)+`</div>`)
		ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(width, 800), prefersScheme("light"))
		var got map[string]float64
		geom := `		(() => { const input = document.getElementById("number").getBoundingClientRect(); const label = document.querySelector('label[for="number"]'); const lr = label.getBoundingClientRect();
		const ro = document.querySelector('[data-test="ro"]'); const term = ro.querySelector("dt"), val = ro.querySelector("dd"); const tr = term.getBoundingClientRect(), vr = val.getBoundingClientRect();
		const w = el => getComputedStyle(el).fontWeight;
		return { valueLeft: vr.left - input.left, valueRight: vr.right - input.right, valueHeight: vr.height - input.height, labelLeft: tr.left - lr.left, labelGap: (vr.top - tr.bottom) - (input.top - lr.bottom), sameWeight: w(term) === w(label) ? 1 : 0, sameColor: getComputedStyle(term).color === getComputedStyle(label).color ? 1 : 0, };
		})()`
		chromedptest.MustDo(t, ctx, chromedptest.EvalInto(geom, &got))
		for _, k := range []string{"valueLeft", "valueRight", "valueHeight", "labelLeft", "labelGap"} {
			failIf(t, got[k] > 1 || got[k] < -1, "at %dpx the read-only %s is off by %vpx: %v", width, k, got[k], got)
		}
		failIf(t, got["sameWeight"] != 1 || got["sameColor"] != 1, "at %dpx the read-only label does not read like a field label: %v", width, got)
	}
}

func TestDiffCRLFMatchesLF(t *testing.T) {
	chromedptest.Parallel(t)
	patch := "--- a/file\n+++ b/file\n@@ -1,2 +1,2 @@\n keep\n-old\n+new\n"
	for _, mode := range []ui.DiffMode{ui.DiffUnified, ui.DiffSplit} {
		config := ui.DiffViewerConfig{Patch: patch, Mode: mode}
		lf := ui.DiffViewer(config)
		config.Patch = strings.ReplaceAll(patch, "\n", "\r\n")
		crlf := ui.DiffViewer(config)
		mustTrue(t, lf == crlf, "mode %q: CRLF changes rendered line bodies", mode)
		server := themeTestPageWithHead(t, "", string(crlf))
		ctx := moduleTestCtxURL(t, server.URL)
		bodies := evalInto[[]string](t, ctx, `[...document.querySelectorAll('.fui-diff-viewer__code')].map(node => node.textContent)`)
		for _, body := range bodies {
			fatalIf(t, strings.ContainsAny(body, "\r\n"), "mode %q: a line ending became visible preformatted content: %q", mode, bodies)
		}
	}
}

func TestDiffHeadersStayOutsideHunks(t *testing.T) {
	chromedptest.Parallel(t)
	patch := "--- a/first.sql\n+++ b/first.sql\n@@ -1,2 +1,2 @@\n--- SQL comment\n---- separator\n+++ increment\n++++ expression\n--- a/second.txt\n+++ b/second.txt\n@@ -1 +1 @@\n--- another removal\n+++ another addition"
	for _, mode := range []ui.DiffMode{ui.DiffUnified, ui.DiffSplit} {
		t.Run(string(mode), func(t *testing.T) {
			server := themeTestPageWithHead(t, "", string(ui.DiffViewer(ui.DiffViewerConfig{Patch: patch, Mode: mode})))
			ctx := moduleTestCtxURL(t, server.URL)
			var files int
			var code []string
			chromedptest.MustDo(t, ctx,
				chromedptest.EvalInto(`document.querySelectorAll('.fui-diff-viewer__file').length`, &files),
				chromedptest.EvalInto(`[...document.querySelectorAll('.fui-diff-viewer__code')].map(node => node.textContent)`, &code),
			)
			fatalIf(t, files != 4 || len(code) != 6, "file rows = %d, code rows = %q; want four headers and six changed lines", files, code)
			for _, want := range []string{"-- SQL comment", "--- separator", "++ increment", "+++ expression", "-- another removal", "++ another addition"} {
				mustTrue(t, slices.Contains(code, want), "missing changed code %q", want)
			}
		})
	}
}

func TestDiffLabelsFollowReader(t *testing.T) {
	chromedptest.Parallel(t)
	catalog := i18n.NewMapCatalog()
	catalog.Set("fr", "ui.diff.old", i18n.Message{Text: "Ancien"})
	catalog.Set("fr", "ui.diff.new", i18n.Message{Text: "Nouveau"})
	french := i18n.WithTranslator(i18n.WithContext(context.Background(), i18n.Locale{Tag: "fr"}), i18n.NewTranslator(catalog, "en"))
	for _, test := range []struct {
		name  string
		ctx   context.Context
		left  string
		right string
		want  []string
	}{
		{"default", nil, "", "", []string{"Old", "New"}},
		{"french", french, "", "", []string{"Ancien", "Nouveau"}},
		{"overrides", french, "Avant <", "Après >", []string{"Avant <", "Après >"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := ui.DiffViewerConfig{Patch: "-before\n+after\n", Mode: ui.DiffSplit, LeftLabel: test.left, RightLabel: test.right}
			if test.ctx != nil {
				field := reflect.ValueOf(&config).Elem().FieldByName("Ctx")
				fatalIf(t, !field.IsValid(), "DiffViewer cannot receive the reader's locale")
				field.Set(reflect.ValueOf(test.ctx))
			}
			server := themeTestPageWithHead(t, "", string(ui.DiffViewer(config)))
			ctx := moduleTestCtxURL(t, server.URL)
			labels := evalInto[[]string](t, ctx, `[...document.querySelectorAll('.fui-diff-viewer__header-cell')].map(node => node.textContent)`)
			fatalIf(t, !slices.Equal(labels, test.want), "labels = %q, want %q", labels, test.want)
		})
	}
}

func TestDiffFinalNewlineAddsNoRow(t *testing.T) {
	chromedptest.Parallel(t)
	for _, mode := range []ui.DiffMode{ui.DiffUnified, ui.DiffSplit} {
		for _, patch := range []string{"@@ -1 +1 @@\n-old\n+new", "@@ -1,2 +1,2 @@\n-old\n+new\n "} {
			config := ui.DiffViewerConfig{Patch: patch, Mode: mode}
			plain := ui.DiffViewer(config)
			config.Patch += "\n"
			terminated := ui.DiffViewer(config)
			mustTrue(t, plain == terminated, "mode %q: a line terminator adds a phantom row", mode)
		}
	}
	server := themeTestPageWithHead(t, "", string(ui.DiffViewer(ui.DiffViewerConfig{Patch: "@@ -1 +1 @@\n-old\n+new\n"})))
	ctx := moduleTestCtxURL(t, server.URL)
	bodies := evalInto[[]string](t, ctx, `[...document.querySelectorAll('.fui-diff-viewer__code')].map(node => node.textContent)`)
	fatalIf(t, strings.Join(bodies, "|") != "old|new", "visible code lines = %q, want old and new only", bodies)
}

func kitSheets() string {
	th := theme.Default()
	var css strings.Builder
	for _, e := range registry.All() {
		css.WriteString(e.CSSFor(th) + "\n")
	}
	return "<style>" + th.CSSCustomProperties() + "\n" + css.String() + "</style>"
}

func TestDiffScrollsAsOneRegion(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	head := kitSheets()
	long := strings.Repeat("wide ", 200)
	for _, mode := range []ui.DiffMode{ui.DiffUnified, ui.DiffSplit} {
		server := themeTestPageWithHead(t, head, string(ui.DiffViewer(ui.DiffViewerConfig{Mode: mode, Patch: "--- a\n+++ b\n@@ -1,2 +1,2 @@\n-old\n+" + long + "\n same"})))
		var got struct {
			Stops, Scrollers int
			Name             string
			Wide, Even, Page bool
		}
		chromedptest.MustDo(t, moduleTestCtxURL(t, server.URL), chromedptest.EvalInto(`		(() => { const root = document.querySelector('.fui-diff-viewer'), all = [root, ...root.querySelectorAll('*')];
		const rows = [...root.querySelectorAll('.fui-diff-viewer__line,.fui-diff-viewer__row')].map(r => r.getBoundingClientRect().width);
		return { Stops: all.filter(e => e.tabIndex >= 0).length, Scrollers: all.filter(e => /auto|scroll/.test(getComputedStyle(e).overflowX)).length, Name: root.getAttribute('aria-label'), Wide: root.scrollWidth > root.clientWidth, Even: rows.length > 1 && rows.every(w => Math.abs(w - rows[0]) < 1 && w >= root.scrollWidth - 1), Page: document.documentElement.scrollWidth <= innerWidth, };
		})()`, &got))
		failIf(t, got.Stops != 1 || got.Scrollers != 1 || got.Name != "Code changes" || !got.Wide || !got.Even || !got.Page, "mode %q: %+v, want one named Tab stop that scrolls rows of one width inside the page", mode, got)
	}
}

func TestFixedKitControlsRespectSafeArea(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	body := render.Join(
		ui.SkipLink(ui.SkipLinkConfig{ID: "skip"}),
		ui.Notification(ui.NotificationConfig{
			ID: "notice", Title: "Ready", Position: ui.NotificationTopRight,
			Body: "The status update is ready. Open the order to review its details and share them with your team.",
		}),
		ui.BackToTop(ui.BackToTopConfig{ID: "up", Offset: ui.BackToTopOffsetNone}),
	)
	th := theme.Default()
	head := "<style>" + th.CSSCustomProperties() + ui.ComponentCSS(body, th) + `
		* { box-sizing: border-box; }
		html { --fui-safe-inline-start: 32px; --fui-safe-inline-end: 24px;
			--fui-safe-block-start: 44px; --fui-safe-block-end: 34px; }
	</style>`
	srv := themeTestPageWithHead(t, head, string(body))
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(390, 844),
		chromedptest.Send(emulation.SetFocusEmulationEnabled, emulation.SetFocusEmulationEnabledParams{Enabled: true}))
	var got struct {
		Offsets    [3][2]float64
		NoticeLeft float64
		Focused    bool
	}
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.ID("skip")), chromedptest.EvalInto(`		(() => { const offsets = [['#skip', 'top', 'left'], ['#notice', 'top', 'right'], ['#up', 'bottom', 'right']].map(([id, a, b]) => { const css = getComputedStyle(document.querySelector(id));
		return [parseFloat(css[a]), parseFloat(css[b])]; }); return {Offsets: offsets, NoticeLeft: document.querySelector('#notice').getBoundingClientRect().left, Focused: document.querySelector('#skip').matches(':focus')}; })()`, &got))
	fatalIf(t, !got.Focused, "the skip link did not receive focus")
	if want := [3][2]float64{{48, 36}, {60, 40}, {34, 24}}; got.Offsets != want {
		t.Errorf("skip, notice, and back-to-top offsets = %v, want %v", got.Offsets, want)
	}
	mustTrue(t, got.NoticeLeft >= 48, "wide notice covers the opposite safe-area inset: left = %.1f, want at least 48px", got.NoticeLeft)
}

func TestCardGroupsKeepTheirColumns(t *testing.T) {
	chromedptest.Parallel(t)
	wrap := func(c ui.StatCardConfig) render.HTML { return html.Div(html.DivConfig{}, ui.StatCard(c)) }
	row := ui.Grid(ui.GridConfig{Min: "14rem", Fill: true},
		ui.StatCard(ui.StatCardConfig{Label: "Customers", Value: "11", Trend: "Updated 6h ago"}),
		ui.StatCard(ui.StatCardConfig{Label: "Payments", Value: "0"}),
	)
	wrapped := ui.Grid(ui.GridConfig{Min: "14rem"},
		wrap(ui.StatCardConfig{Label: "Customers", Value: "11", Trend: "Updated 6h ago"}),
		wrap(ui.StatCardConfig{Label: "Payments", Value: "0"}),
	)
	lone := ui.Section(ui.SectionConfig{Heading: "Catalog", Overline: true},
		ui.Grid(ui.GridConfig{Min: "14rem", Fill: true, ID: "lone"}, ui.StatCard(ui.StatCardConfig{Label: "Plans", Value: "3"})))
	plain := ui.Section(ui.SectionConfig{Heading: "Billing"}, row)
	body := `<div style="width: 1000px; padding: 16px">` + string(plain) + `<div id="wrapped">` + string(wrapped) + `</div>` + string(lone) + `</div>`
	ctx := openKitPage(t, body, 1100, 900)
	var got map[string]any
	probe := `		(() => { const heads = document.querySelectorAll(".fui-section__heading"); const plain = getComputedStyle(heads[0]), over = getComputedStyle(heads[1]);
		const lone = document.querySelector("#lone [data-cui-comp=ui-stat-card]").getBoundingClientRect(); const grid = document.querySelector("#lone").getBoundingClientRect();
		const w = [...document.querySelectorAll("#wrapped [data-cui-comp=ui-stat-card]")].map(e => e.getBoundingClientRect().height);
		const cell = document.querySelector("#wrapped [data-cui-comp=ui-stat-card]").parentElement.getBoundingClientRect().height;
		return { overCase: over.textTransform, overSize: parseFloat(over.fontSize), plainSize: parseFloat(plain.fontSize), overColor: over.color, plainColor: plain.color, plainCase: plain.textTransform, loneW: lone.width, gridW: grid.width, h0: w[0], h1: w[1], cell: cell, };
		})()`
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(probe, &got))
	f := func(k string) float64 { v, _ := got[k].(float64); return v }
	failIf(t, got["overCase"] != "uppercase" || got["plainCase"] == "uppercase" || f("overSize") >= f("plainSize") || got["overColor"] == got["plainColor"], "the overline heading is not a small muted upper-case label beside a plain one: %v", got)
	mustTrue(t, f("loneW") <= f("gridW")/2, "a lone card in a Fill grid stretched across the row: %v", got)
	failIf(t, f("h0") < 1 || math.Abs(f("h0")-f("h1")) > 0.5 || math.Abs(f("h0")-f("cell")) > 0.5, "wrapped stat cards in one row differ in height or overflow their cell: %v", got)
}

func TestJSONViewerEllipsizesRootAndMemberStrings(t *testing.T) {
	chromedptest.Parallel(t)
	long := strings.Repeat("a long value ", 20)
	body := `<div id="root" style="width: 160px">` + string(ui.JSONViewer(ui.JSONViewerConfig{Value: long, EllipsizeStrings: true})) + `</div>` +
		`<div id="member" style="width: 160px">` + string(ui.JSONViewer(ui.JSONViewerConfig{Value: map[string]any{"k": long}, EllipsizeStrings: true})) + `</div>`
	ctx := openKitPage(t, body, 800, 600)
	var got map[string]bool
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`		(() => { const cut = sel => { const s = document.querySelector(sel + ' .fui-json-viewer__str'); const cs = getComputedStyle(s);
		return cs.textOverflow === 'ellipsis' && cs.whiteSpace === 'nowrap' && cs.overflowX === 'hidden' &&
		s.scrollWidth > s.clientWidth && s.getClientRects().length === 1; }; return {root: cut('#root'), member: cut('#member')}; })()`, &got))
	failIf(t, !got["root"] || !got["member"], "a long string was not cut to one line: %v", got)
}

func TestLeafContainersKeepIntrinsicWidth(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	stat := ui.StatStrip(ui.StatStripConfig{Cells: []render.HTML{render.Text("Revenue $230"), render.Text("Orders 18")}})
	banner := ui.Banner(ui.BannerConfig{Title: "Scheduled maintenance", Body: "The service will be back at 8 PM."})
	hero := ui.Hero(ui.HeroConfig{Title: "Orders and invoices", Media: render.Text("Activity")})
	split := ui.HeroSplit(ui.HeroSplitConfig{Copy: render.Text("Copy describing orders"), Media: render.Text("Orders overview")})
	var body strings.Builder
	for _, leaf := range []render.HTML{stat, banner, hero, split} {
		body.WriteString(`<div class="fit" style="display:inline-block">` + string(leaf) + `</div><br>`)
		body.WriteString(`<div class="fit" style="display:grid;grid-template-columns:auto 1fr">` + string(leaf) + `<span></span></div>`)
	}
	doc := render.Raw(body.String())
	th := theme.Default()
	head := "<style>" + th.CSSCustomProperties() + ui.ComponentCSS(doc, th) + "</style>"
	srv := themeTestPageWithHead(t, head, string(doc))
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(1200, 900))
	widths := evalInto[[]float64](t, ctx, `Array.from(document.querySelectorAll('.fit > [data-cui-comp]'), (el) => el.getBoundingClientRect().width)`)
	fatalIf(t, len(widths) != 8, "expected both layout contexts for four components, got %v", widths)
	for i, width := range widths {
		mustTrue(t, width >= 180, "%s is squeezed to %.0fpx in %s", []string{"StatStrip", "Banner", "Hero", "HeroSplit"}[i/2], width, []string{"inline-block", "auto grid track"}[i%2])
	}
}

func TestCompactTrailSharesWrappingToolbar(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	trail := ui.Breadcrumbs(ui.BreadcrumbsConfig{CompactMobile: true},
		ui.Crumb{Text: "Home", Href: "/"}, ui.Crumb{Text: "Orders", Href: "/orders"},
		ui.Crumb{Text: "Order 42", Current: true})
	cases := []struct {
		name    string
		justify ui.Justify
		buttons []string
	}{
		{name: "one action", buttons: []string{"Open the order activity and account information"}},
		{name: "four actions", buttons: []string{"Export orders as CSV", "Print packing slips", "New order for customer", "Archive"}},
		{name: "end justified", justify: ui.JustifyEnd, buttons: []string{"Archive"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			children := []render.HTML{trail}
			for _, label := range tc.buttons {
				children = append(children, ui.Button(ui.ButtonConfig{Label: label}))
			}
			toolbar := ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter, Justify: tc.justify}, children...)
			th := theme.Default()
			head := "<style>" + th.CSSCustomProperties() + ui.ComponentCSS(toolbar, th) + "</style>"
			srv := themeTestPageWithHead(t, head, `<div style="inline-size:900px">`+string(toolbar)+`</div>`)
			ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(1200, 900))
			var got struct {
				Visible        int
				OneLine, AtEnd bool
			}
			chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`		(() => { const trail = document.querySelector('.fui-breadcrumbs').getBoundingClientRect(); const toolbar = document.querySelector('.fui-cluster').getBoundingClientRect();
		const items = Array.from(document.querySelectorAll('.fui-breadcrumbs__item')); const buttons = Array.from(document.querySelectorAll('.fui-button'), el => el.getBoundingClientRect());
		return { Visible: items.filter(item => item.getClientRects().length > 0).length, OneLine: buttons.every(button => button.top < trail.bottom && button.left >= trail.right), AtEnd: trail.left > toolbar.left && Math.abs(buttons.at(-1).right - toolbar.right) < 1 };
		})()`, &got))
			failIf(t, got.Visible != 3 || !got.OneLine || (tc.justify == ui.JustifyEnd && !got.AtEnd), "900px toolbar state = %+v, want all three crumbs, all actions on one line, justify = %q", got, tc.justify)
		})
	}
}

func TestE2E_LinkTitleReadsAsAName(t *testing.T) {
	chromedptest.Parallel(t)
	body := string(ui.Link(ui.LinkConfig{ID: "title", Href: "/r/1", Text: "INV-1010", Variant: ui.LinkTitle})) +
		string(ui.Link(ui.LinkConfig{ID: "inline", Href: "/r/2", Text: "Read more"}))
	srv := menuTriggerAxeServer(t, body)
	browser := axetest.NewBrowser(t)
	ctx, cancel := axetest.NewTab(t, browser)
	defer cancel()
	var got struct{ Deco, InlineDeco, Weight, Color, Text, InlineColor, Primary string }
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Poll[chromedp.Void](`!!document.querySelector('style[data-cui-style="ui-link"], link[data-cui-style="ui-link"]')`,
			chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.EvalInto(`(()=>{
const s=id=>getComputedStyle(document.getElementById(id));
const probe=document.createElement('span');document.body.append(probe);
probe.style.color='var(--color-text)';const text=getComputedStyle(probe).color;
probe.style.color='var(--color-primary)';const primary=getComputedStyle(probe).color;
return {Deco:s('title').textDecorationLine, InlineDeco:s('inline').textDecorationLine,
  Weight:s('title').fontWeight, Color:s('title').color, Text:text,
  InlineColor:s('inline').color, Primary:primary};
})()`, &got),
	)
	mustTrue(t, got.Deco == "none", "title link underlined at rest: %q", got.Deco)
	mustTrue(t, got.Color == got.Text, "title link colour %s, want the text colour %s", got.Color, got.Text)
	mustTrue(t, got.Weight == "600", "title link weight %s, want 600", got.Weight)
	failIf(t, got.InlineDeco != "underline" || got.InlineColor != got.Primary, "inline link lost its underline or colour: %q %s (primary %s)", got.InlineDeco, got.InlineColor, got.Primary)
}

func TestMenuTriggerFillsWhileOpen(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	th := theme.Default()
	var css strings.Builder
	for _, e := range registry.All() {
		css.WriteString(e.ServedCSSFor(th))
		css.WriteString("\n")
	}
	head := "<style>" + th.CSSCustomProperties() + "\n" + css.String() + "</style>"
	items := []ui.MenuItem{{Label: "View", Href: "/v"}}
	body := `<div id="m">` + string(ui.Menu(ui.MenuConfig{ID: "m1", Label: "Actions", Items: items})) + `</div>` +
		`<div id="i">` + string(ui.Menu(ui.MenuConfig{ID: "m2", Label: "Row actions", IconOnly: true, Items: items})) + `</div>` +
		`<div id="a">` + string(ui.Menu(ui.MenuConfig{ID: "m3", Label: "Account", Avatar: &ui.AvatarConfig{Name: "Ada Lovelace"}, Items: items})) + `</div>` +
		`<div id="d">` + string(ui.Dropdown(ui.DropdownConfig{Label: "Filters", Content: render.Text("panel")})) + `</div>`
	srv := themeTestPageWithHead(t, head, body)
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(1000, 600), prefersScheme("light"))
	const bg = `(sel) => getComputedStyle(document.querySelector(sel)).backgroundColor`
	var closed, open, iconOpen, avatarOpen, dropOpen string
	chromedptest.MustDo(t, ctx,
		chromedptest.EvalInto(`(`+bg+`)('#m summary')`, &closed),
		chromedp.Evaluate[chromedp.Void](`document.querySelectorAll('details').forEach(d => d.open = true)`), chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(`(`+bg+`)('#m summary')`, &open), chromedptest.EvalInto(`(`+bg+`)('#i summary')`, &iconOpen),
		chromedptest.EvalInto(`(`+bg+`)('#a summary')`, &avatarOpen), chromedptest.EvalInto(`(`+bg+`)('#d summary')`, &dropOpen),
	)
	mustTrue(t, open != closed, "an open menu's trigger keeps its closed background %s", open)
	failIf(t, open != dropOpen || iconOpen != dropOpen, "open menu triggers (%s, icon %s) differ from an open dropdown's %s", open, iconOpen, dropOpen)
	mustTrue(t, avatarOpen == "rgba(0, 0, 0, 0)", "an open avatar menu took a fill %s; its ring is its only chrome", avatarOpen)
}

func TestE2E_ComponentsFitAPhone(t *testing.T) {
	chromedptest.Parallel(t)
	long := "/tenants/acme/projects/web/environments/production/deployments/42/artifacts/7"
	var css strings.Builder
	for _, e := range registry.All() {
		css.WriteString(e.CSSFor(theme.Default()))
	}
	body := `<style>body{margin:0;font-family:sans-serif}` + css.String() + `</style><div id="page" style="padding:20px">` +
		string(ui.PageHeader(ui.PageHeaderConfig{Title: "GET " + strings.ReplaceAll(long, "acme", "{tenant}"), Subtitle: long,
			Actions: ui.LinkButton(ui.LinkButtonConfig{Label: "All requests", Href: "/x", Variant: ui.ButtonSecondary})})) +
		string(ui.SegmentedLinks(ui.SegmentedLinksConfig{Label: "Level", Items: []ui.SegmentLink{
			{Text: "All", Href: "?"}, {Text: "Info and up", Href: "?l=i"}, {Text: "Warnings and up", Href: "?l=w"}, {Text: "Errors", Href: "?l=e", Current: true}}})) +
		`<div style="inline-size:180px">` + string(ui.FilterToolbar(ui.FilterToolbarConfig{Action: "/x", Label: "Filters", HideReset: true,
		Search: &ui.FilterSearch{Name: "q", Value: "artifact", Placeholder: "Message, request ID or any text"}})) + `</div>` +
		`<div id="idbox">` + string(ui.ShortID(ui.ShortIDConfig{Value: "7e22a54e248aba13f8000d30851799ba", Length: 32})) + `</div>` +
		string(ui.DataTableRows(ui.DataTableConfig{Caption: "Log", CaptionHidden: true, Responsive: ui.ResponsiveRows}, []ui.Column{{Key: "msg", Header: "Message", Phone: ui.PhoneTitle, Wrap: true}, {Key: "t", Header: "Time", Phone: ui.PhoneMeta}}, []ui.Row{{ID: "r1", Cells: map[string]render.HTML{"msg": render.Text("payment declined by the issuer after three attempts and a timeout on the fourth"), "t": render.Text("1:15 AM")}}})) +
		`<div id="cards">` + string(ui.DataTableRows(ui.DataTableConfig{Caption: "Routes", Responsive: ui.ResponsiveCards}, []ui.Column{{Key: "route", Header: "Route", Wrap: true}, {Key: "n", Header: "Requests", Align: "end"}}, []ui.Row{{ID: "c1", Cells: map[string]render.HTML{"route": render.Text("GET " + strings.ReplaceAll(long, "acme", "{tenant}")), "n": render.Text("127")}}})) + `</div>` +
		`<div id="chart">` + string(ui.BarChart(ui.BarChartConfig{Width: 340, Height: 160, ShowAxis: true, HideValues: true,
		Bars: []ui.BarChartBar{{Label: "a", Value: 1200000}, {Label: "b", Value: 48000000}}})) + `</div>` +
		`<div id="trunc">` + string(ui.DataTableRows(ui.DataTableConfig{Caption: "Jobs"}, []ui.Column{{Key: "err", Header: "Error", Truncate: true}, {Key: "act", Header: "Actions", Truncate: true}}, []ui.Row{{ID: "t1", Cells: map[string]render.HTML{
		"err": ui.InlineCode(strings.Repeat("dial tcp 10.0.0.1:5432: connect: connection refused ", 6)),
		"act": render.HTML(`<span hidden id="gone">secret</span>` + string(ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM}, render.HTML(`<b id="in-cluster">a</b>`), render.HTML(`<b>b</b>`))))}}})) + `</div>` +
		string(ui.Waterfall(ui.WaterfallConfig{Label: "steps", Steps: []ui.WaterfallStep{{Label: "SELECT", Detail: "SELECT sum(total) FROM orders WHERE month = 11", Dur: time.Second}}})) +
		`</div>`
	ctx := moduleTestCtx(t, body, chromedp.EmulateViewport(320, 568))
	mustPollJS(t, ctx, moduleLoaded("searchinput"), "the page's modules never loaded")
	if got := evalString(ctx, `getComputedStyle(document.querySelector('.fui-seglinks')).display`); got != "inline-flex" {
		t.Fatalf("the components are not styled (strip display %q): the checks would pass on anything", got)
	}
	for name, js := range map[string]string{
		"the page's content runs past the screen": `		(function(){
		var w=[...document.querySelectorAll('#page *')].filter(function(e){var r=e.getBoundingClientRect(); return r.width > 1 && r.right > innerWidth+1 && getComputedStyle(e).position !== 'absolute' && !e.closest('svg,pre,.fui-data-table__scroll');}).map(function(e){return e.tagName+'.'+e.className+' to '+Math.round(e.getBoundingClientRect().right);});
		for (const e of document.querySelectorAll('.fui-page-header__title, .fui-page-header__subtitle')) if (e.scrollWidth > e.clientWidth + 1) w.push(e.className+' text spills '+(e.scrollWidth-e.clientWidth)+'px');
		return w.slice(0,4).join(', ');})()`,
		"the segmented strip hides a choice": `		(function(){var s=document.querySelector('.fui-seglinks'), r=s.getBoundingClientRect(), bad=''; if (s.scrollWidth > s.clientWidth + 1) bad='scrolls by '+(s.scrollWidth-s.clientWidth)+'px';
		for (const a of s.querySelectorAll('a')) { var b=a.getBoundingClientRect(); if (b.right > r.right + 1) bad += ' '+a.textContent+' ends at '+b.right+' past '+r.right; } return bad;})()`,
		"the search field's clear button is outside its frame": `		(function(){var f=document.querySelector('.fui-search').getBoundingClientRect(), c=document.querySelector('.fui-search__clear').getBoundingClientRect();
		return c.width > 0 && c.right <= f.right + 0.5 && c.left >= f.left ? '' : 'button '+c.left+'-'+c.right+' frame '+f.left+'-'+f.right;})()`,
		"the id's copy button is outside its box": `		(function(){var f=document.getElementById('idbox').getBoundingClientRect(), c=document.querySelector('#idbox button').getBoundingClientRect();
		return c.width > 0 && c.right <= f.right + 0.5 ? '' : 'button ends at '+c.right+', box at '+f.right;})()`,
		"the phone row cuts a wrapping column to one line": `		(function(){var td=document.querySelector('td.is-phone-title');
		return td.scrollWidth <= td.clientWidth + 1 && td.getBoundingClientRect().height > 30 ? '' : 'scrollWidth '+td.scrollWidth+' clientWidth '+td.clientWidth+' height '+td.getBoundingClientRect().height;})()`,
		"a long route makes the card list scroll sideways": `(function(){var sc=document.querySelector('#cards .fui-data-table__scroll'); return sc.scrollWidth <= sc.clientWidth + 1 ? '' : 'scrollWidth '+sc.scrollWidth+' clientWidth '+sc.clientWidth;})()`,
		"the chart's axis numbers are too small or cut": `		(function(){var svg=document.querySelector('#chart svg'), s=svg.getBoundingClientRect(), k=s.width/340, bad='';
		for (const t of svg.querySelectorAll('.fui-bar-chart__axis-label')) { var px=parseFloat(getComputedStyle(t).fontSize)*k, r=t.getBoundingClientRect();
		if (px < 10) bad='drawn at '+px.toFixed(1)+'px'; if (r.left < s.left - 0.5) bad += ' "'+t.textContent+'" starts '+(s.left-r.left).toFixed(1)+'px outside'; }
		return k < 1 ? bad : 'the chart was not scaled down (k='+k+'): nothing tested';})()`,
		"a truncated cell mistreats its children": `		(function(){var bad='', code=document.querySelector('#trunc td.is-truncate code'), td=code.closest('td');
		if (code.getBoundingClientRect().right > td.getBoundingClientRect().right + 0.5) bad += 'the code box runs past its cell; ';
		if (getComputedStyle(document.getElementById('gone')).display !== 'none') bad += 'a hidden child is drawn; ';
		if (getComputedStyle(document.getElementById('in-cluster').parentElement).display !== 'flex') bad += 'a row of controls is no longer a flex row'; return bad;})()`,
		"the step's detail is cut": `(function(){var d=document.querySelector('.fui-waterfall__detail'); return d.scrollWidth <= d.clientWidth + 1 ? '' : 'scrollWidth '+d.scrollWidth+' clientWidth '+d.clientWidth;})()`,
	} {
		bad := evalString(ctx, js)
		failIf(t, bad != "", "%s: %s", name, bad)
	}
}

func TestPieOverflowShowsEmptyState(t *testing.T) {
	chromedptest.Parallel(t)
	for _, values := range [][]float64{{1e308, 1e308}, {math.MaxFloat64, math.MaxFloat64 / 2}, {6e307, 6e307, 6e307}} {
		var slices []ui.PieSlice
		for _, value := range values {
			slices = append(slices, ui.PieSlice{Label: "Share", Value: value})
		}
		markup := string(ui.PieChart(ui.PieChartConfig{Slices: slices, ID: "overflow-pie", LabelledBy: "chart-title", Class: "report-chart", ExtraAttrs: html.Attrs{"data-report": "revenue"}}))
		mustContainS(t, markup, `data-cui-comp="ui-chart-empty"`)
		server := themeTestPageWithHead(t, "", `<h2 id="chart-title">Revenue</h2>`+markup)
		ctx := moduleTestCtxURL(t, server.URL)
		valid := evalBool(t, ctx, `(() => { const chart = document.getElementById('overflow-pie'); return chart.matches('[data-cui-comp="ui-chart-empty"].report-chart') && chart.getAttribute('role') === 'img' && chart.getAttribute('aria-labelledby') === 'chart-title' && chart.dataset.report === 'revenue' && chart.textContent.trim().length > 0 && !chart.querySelector('svg'); })()`)
		fatalIf(t, !valid, "empty-state content, identity or accessible name was lost")
	}
	markup := string(ui.PieChart(ui.PieChartConfig{Slices: []ui.PieSlice{{Label: "Large", Value: 8e307}, {Label: "Small", Value: 4e307}}}))
	if strings.Contains(markup, `data-cui-comp="ui-chart-empty"`) || !strings.Contains(markup, "<path") {
		t.Fatal("a large finite total must still draw slices")
	}
}

func TestBandHeadingSkipsNestedSection(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	head := kitStyleTag("body{margin:0}")
	nested := func(id string) render.HTML { return ui.Section(ui.SectionConfig{Heading: id}, render.Text("x")) }
	body := string(ui.Section(ui.SectionConfig{Heading: "plain"}, render.Text("x"))) +
		string(ui.Section(ui.SectionConfig{Heading: "band", Band: true}, nested("in-band"))) +
		string(ui.Section(ui.SectionConfig{Heading: "brow", Eyebrow: "01"}, nested("in-brow"))) +
		string(ui.Section(ui.SectionConfig{Heading: "over", Overline: true}, nested("in-over")))
	srv := themeTestPageWithHead(t, head, body)
	ctx := moduleTestCtxURL(t, srv.URL)
	var got map[string]float64
	probe := `(() => { const out = {}; for (const h of document.querySelectorAll('.fui-section__heading')) out[h.id] = parseFloat(getComputedStyle(h).fontSize); return out; })()`
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(probe, &got))
	for _, id := range []string{"band-title", "brow-title"} {
		mustTrue(t, got[id] > got["plain-title"], "%s heading is %vpx; want display size above the plain %vpx", id, got[id], got["plain-title"])
	}
	mustTrue(t, got["over-title"] < got["plain-title"], "overline heading is %vpx; want the small label below the plain %vpx", got["over-title"], got["plain-title"])
	for _, id := range []string{"in-band-title", "in-brow-title", "in-over-title"} {
		mustTrue(t, got[id] == got["plain-title"], "%s heading is %vpx inside a band; want the plain section's %vpx", id, got[id], got["plain-title"])
	}
}

type railPrepend struct{ html render.HTML }

func (p railPrepend) Render() render.HTML { return p.html }

func TestCollapsedRailKeepsBrandTile(t *testing.T) {
	chromedptest.Parallel(t)
	rail := func(id string, prepend render.HTML) string {
		return `<div id="` + id + `">` + string(component.RenderComponent(ui.Sidebar(ui.SidebarConfig{
			NavLabel: "Main", Variant: ui.SidebarCollapsible, Collapse: ui.SidebarCollapseCollapsed,
			Prepend: railPrepend{prepend},
			Items: []ui.SidebarItem{
				{Label: "Dashboard", Href: "/", Icon: ui.Icon("home", ui.IconConfig{})},
				{Label: "Billing", Open: true, Children: []ui.SidebarItem{{Label: "Invoices", Href: "/invoices", Icon: ui.Icon("file", ui.IconConfig{})}}},
			},
		}))) + `</div>`
	}
	body := rail("brand", ui.SidebarBrand(ui.SidebarBrandConfig{Name: "Meridian", Sub: "Back office"})) +
		rail("other", render.HTML(`<p class="other">Workspace switcher</p>`))
	ctx := openKitPageCSS(t, "body{margin:0}", body, 1280, 800)
	var got map[string]any
	probe := `		(() => { const q = s => document.querySelector(s); const tile = q("#brand .fui-sidebar__inline .fui-sidebar-brand__tile").getBoundingClientRect(); const col = q("#brand .fui-sidebar__inline").getBoundingClientRect();
		const group = q("#brand .fui-sidebar__inline .fui-sidebar__group").closest(".fui-sidebar__item");
		return { tileW: tile.width, tileIn: tile.left >= col.left && tile.right <= col.right, textShown: q("#brand .fui-sidebar__inline .fui-sidebar-brand__text").getBoundingClientRect().width > 1, otherShown: q("#other .fui-sidebar__inline .other").checkVisibility(), rule: parseFloat(getComputedStyle(group).borderTopWidth), };
		})()`
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(probe, &got))
	if w, _ := got["tileW"].(float64); w < 20 || got["tileIn"] != true {
		t.Errorf("the brand tile is not drawn inside the rail: %v", got)
	}
	mustTrue(t, got["textShown"] != true, "the brand's name squeezes into the rail: %v", got)
	mustTrue(t, got["otherShown"] != true, "a Prepend that is not a brand stays in the rail: %v", got)
	if r, _ := got["rule"].(float64); r < 1 {
		t.Errorf("a nav group opens without a rule in the rail: %v", got)
	}
}

func TestSkeletonSheetHidesAnnouncements(t *testing.T) {
	chromedptest.Parallel(t)
	entry, ok := registry.Lookup("ui-skeleton-presets")
	fatalIf(t, !ok, "preset stylesheet not registered")
	body := render.Join(ui.SkeletonCard(ui.SkeletonCardConfig{}), ui.SkeletonRow(ui.SkeletonRowConfig{}), ui.SkeletonAvatar(ui.SkeletonAvatarConfig{}), ui.SkeletonTimeline(ui.SkeletonTimelineConfig{Rows: 2}), ui.SkeletonLine(ui.SkeletonLineConfig{}))
	server := themeTestPageWithHead(t, "<style>"+entry.CSSFor(theme.Default())+"</style>", string(body))
	ctx := moduleTestCtxURL(t, server.URL)
	var problems []string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`		(() => { const roots = [...document.querySelectorAll('[data-cui-comp="ui-skeleton-presets"]')]; const problems = []; if (roots.length !== 5) problems.push('missing preset');
		for (const root of roots) { const announcements = root.querySelectorAll('.fui-visually-hidden');
		if (announcements.length !== 1 || root.getAttribute('role') !== 'status' || root.hasAttribute('aria-hidden')) { problems.push('lost accessible announcement'); continue; } const announcement = announcements[0];
		const style = getComputedStyle(announcement); const box = announcement.getBoundingClientRect();
		if (style.position !== 'absolute' || box.width > 1 || box.height > 1 || style.display === 'none' || style.visibility === 'hidden' || announcement.hasAttribute('aria-hidden') || !announcement.textContent.trim()) problems.push(root.className + ': visible or inaccessible announcement');
		} return problems; })()`, &problems))
	fatalIf(t, len(problems) != 0, "standalone stylesheet: %v", problems)
}

func TestStatCardLongValueStaysInCard(t *testing.T) {
	chromedptest.Parallel(t)
	const big = "$1,000,000,001,193.00"
	card := ui.StatCard(ui.StatCardConfig{Label: "MRR", Value: big, ID: "solo"})
	strip := ui.StatStrip(ui.StatStripConfig{Label: "Key figures", Cells: []render.HTML{
		ui.StatCard(ui.StatCardConfig{Label: "MRR", Value: big, Plain: true, ID: "cell"}),
		ui.StatCard(ui.StatCardConfig{Label: "Active customers", Value: "7", Plain: true}),
	}})
	body := `<div style="padding: 0 24px">` + string(card) + string(strip) + `</div>`
	ctx := openKitPage(t, body, 320, 640)
	var got map[string]float64
	probe := `		(() => { const r = s => document.querySelector(s).getBoundingClientRect(); const text = s => { const g = document.createRange(); g.selectNodeContents(document.querySelector(s)); return g.getBoundingClientRect(); };
		const sv = text("#solo .fui-stat-card__value"), sc = r("#solo"); const cv = text("#cell .fui-stat-card__value"), cc = r("#cell");
		return {soloValueRight: sv.right, soloCardRight: sc.right, cellValueRight: cv.right, cellRight: cc.right, pageWidth: document.documentElement.scrollWidth, viewport: document.documentElement.clientWidth}; })()`
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(probe, &got))
	mustTrue(t, got["soloValueRight"] <= got["soloCardRight"], "the value runs out of its card: %v", got)
	mustTrue(t, got["cellValueRight"] <= got["cellRight"], "the strip cell's value runs into its neighbour: %v", got)
	mustTrue(t, got["pageWidth"] <= got["viewport"], "the value widens the page into a horizontal scroll: %v", got)
}

func stickyFocusPage(t *testing.T, frame func(fields render.HTML) render.HTML) context.Context {
	t.Helper()
	head := kitStyleTag("</style><style>body{margin:0}")
	var fields strings.Builder
	for i := range 30 {
		fmt.Fprintf(&fields, `<p><label>Field %d <input id="f%d"></label></p>`, i, i)
	}
	srv := themeTestPageWithHead(t, head, string(frame(render.HTML(fields.String()))))
	return moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(390, 700))
}

func stickyHeader() render.HTML {
	return render.HTML(`<header style="block-size:var(--size-header-height);background:var(--color-surface)"><a id="home" href="#">App</a></header>`)
}

func shiftTabBehindBars(t *testing.T, ctx context.Context, at int) float64 {
	t.Helper()
	var res map[string]float64
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`(() => { const f = document.getElementById('f10'); window.scrollTo(0, f.getBoundingClientRect().top + window.scrollY -`+fmt.Sprint(at)+`);
			document.getElementById('f11').focus({preventScroll: true});
			return true;
		})()`),
		chromedp.KeyEvent(kb.Tab, chromedp.KeyModifiers(chromedp.ModifierShift)),
		chromedptest.EvalInto(`({top: document.activeElement.getBoundingClientRect().top, idx: Number(document.activeElement.id.slice(1))})`, &res),
	)
	fatalIf(t, res["idx"] != 10, "focus landed on field %v, want 10", res["idx"])
	return res["top"]
}

func barBottom(t *testing.T, ctx context.Context, sel string) float64 {
	t.Helper()
	b := evalInto[float64](t, ctx, `document.querySelector(`+"`"+sel+"`"+`).getBoundingClientRect().bottom`)
	return b
}

func TestStickyBarsClearFocusedControl(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	t.Run("header and toolbar", func(t *testing.T) {
		ctx := stickyFocusPage(t, func(f render.HTML) render.HTML {
			return ui.Stack(ui.StackConfig{StickyHeader: true}, stickyHeader(),
				ui.ContentRow(ui.ContentRowConfig{Sticky: true, Toolbar: render.HTML(`<button id="tb">Filter</button>`)}, f))
		})
		top := shiftTabBehindBars(t, ctx, 70)
		if bar := barBottom(t, ctx, ".fui-content-row__toolbar"); top < bar {
			t.Errorf("focused field top %.1f is under the sticky toolbar ending at %.1f", top, bar)
		}
	})
	t.Run("toolbar only", func(t *testing.T) {
		ctx := stickyFocusPage(t, func(f render.HTML) render.HTML {
			return ui.ContentRow(ui.ContentRowConfig{Sticky: true, Toolbar: render.HTML(`<button id="tb">Filter</button>`)}, f)
		})
		top := shiftTabBehindBars(t, ctx, 20)
		if bar := barBottom(t, ctx, ".fui-content-row__toolbar"); top < bar {
			t.Errorf("focused field top %.1f is under the sticky toolbar ending at %.1f", top, bar)
		}
	})
	t.Run("header only", func(t *testing.T) {
		ctx := stickyFocusPage(t, func(f render.HTML) render.HTML {
			return ui.Stack(ui.StackConfig{StickyHeader: true}, stickyHeader(), ui.Box(ui.BoxConfig{}, f))
		})
		top := shiftTabBehindBars(t, ctx, 20)
		if bar := barBottom(t, ctx, "header"); top < bar {
			t.Errorf("focused field top %.1f is under the sticky header ending at %.1f", top, bar)
		}
	})
}

func TestStickyBarControlsDoNotScroll(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	ctx := stickyFocusPage(t, func(f render.HTML) render.HTML {
		return ui.Stack(ui.StackConfig{StickyHeader: true}, stickyHeader(),
			ui.ContentRow(ui.ContentRowConfig{Sticky: true, Toolbar: render.HTML(`<button id="tb">Filter</button>`)}, f))
	})
	for _, id := range []string{"home", "tb"} {
		var before, after float64
		chromedptest.MustDo(t, ctx,
			chromedptest.EvalInto(`window.scrollTo(0, 600); window.scrollY`, &before),
			chromedptest.EvalInto(`document.getElementById('`+id+`').focus(); window.scrollY`, &after),
		)
		mustTrue(t, before == after, "focusing #%s scrolled the page from %v to %v", id, before, after)
	}
}

func TestStackStickyHeaderOffsetsStickyParts(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	th := theme.Default()
	css := allKitCSS(th)
	head := "<style>body{margin:0}" + th.CSSCustomProperties() + "\n" + css +
		"\n.bar{block-size:var(--size-header-height);background:#fff}</style>"
	paras := make([]render.HTML, 120)
	for i := range paras {
		paras[i] = html.Paragraph(html.TextConfig{}, render.Text(fmt.Sprintf("Paragraph %d", i)))
	}
	rail := ui.StepRail(ui.StepRailConfig{Items: []ui.StepRailItem{{Number: "01", Anchor: "a", Label: "A"}}, ActiveIndex: -1})
	knob := render.Tag("div", map[string]string{"id": "knob", "style": "--ui-step-rail-top: 4px"}, rail)
	menu := interactive.SectionMenu(interactive.SectionMenuConfig{Groups: []interactive.SectionGroup{{Label: "All", Items: []interactive.SectionItem{{Label: "One", Href: "#one"}}}}})
	wrap := func(id string, h render.HTML) render.HTML { return render.Tag("div", map[string]string{"id": id}, h) }
	parts := []render.HTML{
		wrap("plain", rail), knob, menu,
		wrap("toc", ui.TableOfContents(ui.TOCConfig{Sticky: true, Items: []ui.TOCItem{{ID: "a", Label: "A"}}})),
		wrap("anchored", ui.AnchoredRail(ui.AnchoredRailConfig{Label: "Rail", Items: []ui.RailItem{{Anchor: "a", Text: "A"}}})),
		wrap("search", ui.GlobalSearch(ui.GlobalSearchConfig{ID: "gs", Name: "q", Label: "Search", RPCPath: "/search", SignalName: "results", NoScriptAction: "/search", Sticky: true})),
		wrap("retry", ui.NetworkRetryBanner(ui.NetworkRetryBannerConfig{HealthEndpoint: "/health"})),
		wrap("sticky", ui.Sticky(ui.StickyConfig{}, render.Text("Pinned"))),
		wrap("stickylg", ui.Sticky(ui.StickyConfig{Offset: ui.StickyOffsetLg}, render.Text("Pinned lg"))),
		wrap("bounded", ui.Box(ui.BoxConfig{Bounded: true}, render.Text("Window"))),
		ui.Stack(ui.StackConfig{}, paras...),
	}
	page := ui.Stack(ui.StackConfig{Screen: true, StickyHeader: true, Gap: ui.GapNone},
		render.Tag("div", map[string]string{"id": "strip"}, render.Text("Announcement")),
		html.Header(html.HeaderConfig{Banner: true, Class: "bar"}, render.Text("Header")),
		ui.ContentRow(ui.ContentRowConfig{Sticky: true, Sidebar: render.Text("Nav"), Toolbar: render.Text("Trail")},
			html.Main(html.MainConfig{}, ui.Grid(ui.GridConfig{Min: "4rem"}, parts...))))
	srv := themeTestPageWithHead(t, head, string(page))
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(1280, 800))
	var result string
	probe := `		(() => { const q = s => document.querySelector(s), top = e => Math.round(e.getBoundingClientRect().top);
		const px = v => { const d = document.createElement('div'); d.style.height = v; document.body.appendChild(d); const h = d.getBoundingClientRect().height; d.remove(); return Math.round(h); };
		const hh = px('var(--size-header-height)'), gap = px('var(--spacing-xl)'); q('#retry [data-cui-comp="ui-network-retry-banner"]').hidden = false; scrollTo(0, 2000); if (scrollY < 1000) return 'the window did not scroll';
		if (top(q('#strip')) >= 0) return 'the strip above the header did not scroll away'; const bar = Math.round(q('.fui-content-row__toolbar').getBoundingClientRect().bottom); const want = { 'header': [q('header'), 0],
		'nav column': [q('.fui-content-row__nav'), hh], 'toolbar': [q('.fui-content-row__toolbar'), hh], 'step rail': [q('#plain [data-cui-comp="ui-step-rail"]'), bar + gap],
		'step rail with its knob': [q('#knob [data-cui-comp="ui-step-rail"]'), bar + 4], 'section menu rail': [q('.cui-section-menu__rail'), bar + 16], 'table of contents': [q('#toc nav'), bar + px('var(--spacing-lg)')],
		'anchored rail': [q('#anchored [data-cui-comp="ui-anchored-rail"]'), bar + px('var(--spacing-lg)')], 'global search': [q('#search [data-cui-comp="ui-global-search"]'), bar + px('var(--spacing-md)')],
		'network retry banner': [q('#retry [data-cui-comp="ui-network-retry-banner"]'), bar], 'sticky': [q('#sticky [data-cui-comp="ui-sticky"]'), bar],
		'sticky with an offset': [q('#stickylg [data-cui-comp="ui-sticky"]'), bar + px('var(--spacing-lg)')], }; for (const [name, [el, at]] of Object.entries(want)) {
		if (top(el) !== at) return name + ' sticks at ' + top(el) + 'px; want ' + at + 'px under the ' + hh + 'px header'; }
		for (const [name, el] of [['bounded box', q('#bounded [data-cui-comp="ui-layout"]')], ['pinned nav column', q('.fui-content-row__nav')]]) { const v = getComputedStyle(el).getPropertyValue('--ui-sticky-top').trim();
		if (v !== '0px') return name + ' passes --ui-sticky-top ' + v + ' to its sticky parts; want 0px'; } return ''; })()`
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(probe, &result))
	if result != "" {
		t.Error(result)
	}
}

func TestTimelineIconMarker(t *testing.T) {
	chromedptest.Parallel(t)
	tl := ui.Timeline(ui.TimelineConfig{Events: []ui.TimelineEvent{
		{Title: "Ada created INV-1", Meta: "2h ago", Icon: "plus", Variant: ui.TimelineSuccess},
		{Title: "Ada deleted INV-2", Meta: "3h ago", Icon: "trash", Variant: ui.TimelineDanger},
		{Title: "Ada edited INV-3", Meta: "4h ago", Icon: "pencil"},
	}})
	body := `<div style="width: 480px; padding: 16px">` + string(tl) + `</div>`
	ctx := openKitPage(t, body, 800, 600)
	var got map[string]any
	probe := `		(() => { const item = document.querySelector(".fui-timeline__item"); const dot = item.querySelector(".fui-timeline__dot").getBoundingClientRect();
		const icon = item.querySelector(".fui-timeline__dot .fui-icon").getBoundingClientRect(); const title = item.querySelector(".fui-timeline__title").getBoundingClientRect(); const ir = item.getBoundingClientRect();
		const rail = getComputedStyle(item, "::before"); const railMid = ir.left + parseFloat(rail.left) + parseFloat(rail.width) / 2; const ds = getComputedStyle(item.querySelector(".fui-timeline__dot"));
		const danger = getComputedStyle(document.querySelectorAll(".fui-timeline__dot")[1]); const plain = getComputedStyle(document.querySelectorAll(".fui-timeline__dot")[2]); const probe = document.createElement("span");
		probe.style.color = "var(--color-border)"; document.body.append(probe); const borderToken = getComputedStyle(probe).color;
		return { dotW: dot.width, dotH: dot.height, iconMidX: icon.left + icon.width / 2, iconMidY: icon.top + icon.height / 2, dotMidX: dot.left + dot.width / 2, dotMidY: dot.top + dot.height / 2, railMid: railMid, titleLeft: title.left, dotRight: dot.right, border: parseFloat(ds.borderTopWidth), bg: ds.backgroundColor, fg: ds.color, dangerBg: danger.backgroundColor, dangerFg: danger.color, plainFg: plain.color, borderColor: ds.borderTopColor, borderToken: borderToken, };
		})()`
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(probe, &got))
	f := func(k string) float64 { v, _ := got[k].(float64); return v }
	failIf(t, f("dotW") < 24 || math.Abs(f("dotW")-f("dotH")) > 0.5 || f("border") < 1, "the marker is not a bordered circle: %v", got)
	failIf(t, math.Abs(f("iconMidX")-f("dotMidX")) > 1 || math.Abs(f("iconMidY")-f("dotMidY")) > 1, "the icon is off the marker's centre: %v", got)
	mustTrue(t, math.Abs(f("railMid")-f("dotMidX")) <= 1, "the rail misses the marker's centre: %v", got)
	mustTrue(t, f("titleLeft") > f("dotRight"), "the title overlaps the marker: %v", got)
	mustTrue(t, got["borderColor"] == got["borderToken"], "the circle's border is not the border token: %v", got)
	failIf(t, got["dangerBg"] != got["bg"] || got["dangerFg"] == got["plainFg"], "the variant fills the circle instead of tinting the icon: %v", got)
}

func timelineTime(t *testing.T, display, machine string) ui.TimelineEvent {
	t.Helper()
	event := ui.TimelineEvent{Title: "Published", Meta: "by editor"}
	value := reflect.ValueOf(&event).Elem()
	for name, text := range map[string]string{"When": display, "Machine": machine} {
		field := value.FieldByName(name)
		fatalIf(t, !field.IsValid() || field.Kind() != reflect.String, "TimelineEvent cannot carry %s to its timestamp primitive", name)
		field.SetString(text)
	}
	return event
}

func TestTimelinePreservesTimestamps(t *testing.T) {
	chromedptest.Parallel(t)
	for _, machine := range []string{"2026-11-05T10:22:00Z", "2026-04-02T15:42:10-04:00", ""} {
		markup := ui.Timeline(ui.TimelineConfig{Events: []ui.TimelineEvent{timelineTime(t, "3 hours ago", machine)}})
		server := themeTestPageWithHead(t, "", string(markup))
		ctx := moduleTestCtxURL(t, server.URL)
		var result struct {
			Tag     string `json:"tag"`
			Text    string `json:"text"`
			Machine string `json:"machine"`
			Meta    string `json:"meta"`
		}
		chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(() => { const item = document.querySelector('.fui-timeline__content'); const stamp = item.firstElementChild; return {tag:stamp.tagName, text:stamp.textContent, machine:stamp.getAttribute('datetime') || '', meta:item.querySelector('.fui-timeline__header .fui-timeline__meta').textContent}; })()`, &result))
		expectedTag := "TIME"
		if machine == "" {
			expectedTag = "SPAN"
		}
		fatalIf(t, result.Tag != expectedTag || result.Text != "3 hours ago" || result.Machine != machine || result.Meta != "by editor", "timestamp or independent caption changed: %+v", result)
	}
	t.Run("invalid machine", func(t *testing.T) {
		event := timelineTime(t, "Yesterday", "not-a-timestamp")
		defer func() {
			mustTrue(t, recover() != nil, "invalid machine timestamp must be refused")
		}()
		ui.Timeline(ui.TimelineConfig{Events: []ui.TimelineEvent{event}})
	})
}

func TestCardPreservesIntrinsicWidthInClusterAndStack(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	th := theme.Default()
	var css strings.Builder
	for _, e := range registry.All() {
		css.WriteString(e.CSSFor(th))
		css.WriteString("\n")
	}
	head := "<style>" + th.CSSCustomProperties() + "\n" + css.String() + "</style>"
	cluster := ui.Cluster(ui.ClusterConfig{}, ui.Card(ui.CardConfig{
		ID:      "cluster-card",
		Heading: "Billing overview",
	}, render.Text("Manage invoices and payment methods.")))
	stack := ui.Stack(ui.StackConfig{Align: ui.AlignStart}, ui.Card(ui.CardConfig{
		ID:      "stack-card",
		Heading: "Team seats",
	}, render.Text("Invite collaborators to this workspace.")))
	body := string(cluster) + string(stack)
	srv := themeTestPageWithHead(t, head, body)
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(800, 600))
	var got map[string]float64
	probe := `(() => {
		const cw = document.getElementById("cluster-card").getBoundingClientRect().width;
		const sw = document.getElementById("stack-card").getBoundingClientRect().width;
		return {clusterWidth: cw, stackWidth: sw};
	})()`
	if err := chromedp.Do(ctx, chromedptest.EvalInto(probe, &got)); err != nil {
		t.Fatalf("probe: %v", err)
	}
	if got["clusterWidth"] < 150 {
		t.Errorf("card inside ui.Cluster collapsed to %.1fpx; expected intrinsic content width", got["clusterWidth"])
	}
	if got["stackWidth"] < 150 {
		t.Errorf("card inside AlignStart ui.Stack collapsed to %.1fpx; expected intrinsic content width", got["stackWidth"])
	}
}

func TestMetricBandPhoneEdgeHasNoBorder(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	th := theme.Default()
	var css strings.Builder
	for _, e := range registry.All() {
		css.WriteString(e.CSSFor(th) + "\n")
	}
	var body strings.Builder
	for _, n := range []int{5, 6} {
		items := make([]ui.MetricBandItem, n)
		for i := range items {
			items[i] = ui.MetricBandItem{Label: fmt.Sprintf("Label %d", i+1), Value: "9"}
		}
		body.WriteString(string(ui.MetricBand(ui.MetricBandConfig{Label: "Signals", Items: items})))
	}
	head := "<style>" + th.CSSCustomProperties() + "\n" + css.String() + "</style>"
	srv := themeTestPageWithHead(t, head, `<div style="container-type:inline-size;inline-size:600px">`+body.String()+`</div>`)
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(700, 700))
	var got []string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`[...document.querySelectorAll(".fui-metric-band")].map(band =>
		getComputedStyle(band).gridTemplateColumns.split(" ").length + ":" +
		[...band.querySelectorAll(".fui-metric-band__item")].map(i => parseFloat(getComputedStyle(i).borderInlineEndWidth) > 0 ? "|" : ".").join(""))`, &got)); err != nil {
		t.Fatalf("probe: %v", err)
	}
	if want := []string{"2:|.|..", "2:|.|.|."}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("columns and end borders = %v, want %v", got, want)
	}
}

func TestCommentThreadNarrowIndentVisible(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	head := phoneKitHead("")
	body := ui.CommentThread(ui.CommentThreadConfig{
		ID:    "ct",
		Label: "Discussion",
		Comments: []ui.Comment{{
			ID:     "c0",
			Byline: render.Text("mina"),
			Body:   html.Paragraph(html.TextConfig{}, render.Text("Root comment text.")),
			Replies: []ui.Comment{{
				ID:     "c1",
				Byline: render.Text("devon"),
				Body:   html.Paragraph(html.TextConfig{}, render.Text("First reply level.")),
				Replies: []ui.Comment{{
					ID:     "c2",
					Byline: render.Text("aiko"),
					Body:   html.Paragraph(html.TextConfig{}, render.Text("Second reply level with https://example.com/very/long/path/segment.")),
				}},
			}},
		}},
	})
	for _, width := range []int64{320, 360} {
		srv := themeTestPageWithHead(t, head, `<div style="padding: 16px; box-sizing: border-box; inline-size: 100%">`+string(body)+`</div>`)
		ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(width, 800), prefersScheme("dark"))
		var got struct {
			ContainerType string  `json:"containerType"`
			Step1         float64 `json:"step1"`
			Step2         float64 `json:"step2"`
			BorderWidth   float64 `json:"borderWidth"`
			OverflowX     bool    `json:"overflowX"`
		}
		geom := `(() => {
			const root = document.getElementById('ct');
			const c0 = document.getElementById('c0').getBoundingClientRect().left;
			const c1 = document.getElementById('c1').getBoundingClientRect().left;
			const c2 = document.getElementById('c2').getBoundingClientRect().left;
			const replies = root.querySelector('.fui-comment-thread__replies');
			return {
				containerType: getComputedStyle(root).containerType,
				step1: c1 - c0,
				step2: c2 - c1,
				borderWidth: parseFloat(getComputedStyle(replies).borderInlineStartWidth) || 0,
				overflowX: document.documentElement.scrollWidth > document.documentElement.clientWidth + 1,
			};
		})()`
		if err := chromedp.Do(ctx, chromedptest.EvalInto(geom, &got)); err != nil {
			t.Fatalf("width %d: geometry: %v", width, err)
		}
		if got.ContainerType != "inline-size" {
			t.Fatalf("width %d: containerType = %q, want inline-size (sheet not applied)", width, got.ContainerType)
		}
		if got.Step1 < 10 || got.Step2 < 10 {
			t.Errorf("width %d: nested reply indent too narrow: step1=%.1f step2=%.1f (want >= 10px)", width, got.Step1, got.Step2)
		}
		if got.BorderWidth < 2 {
			t.Errorf("width %d: thread line width = %.1fpx, want >= 2px", width, got.BorderWidth)
		}
		if got.OverflowX {
			t.Errorf("width %d: nested thread overflows viewport horizontally", width)
		}
	}
}

func TestDetailListLongValueWraps(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	head := phoneKitHead("")
	body := ui.DetailList(ui.DetailListConfig{
		ExtraAttrs: map[string]string{"data-test": "dl"},
		Items: []ui.DetailItem{
			{Label: "Webhook endpoint", Value: render.Text("https://hooks.payments.internal.example.com/v2/events/invoices-and-settlements")},
			{Label: "Notes", Value: render.Text(strings.Repeat("a", 120))},
		},
	})
	for _, width := range []int64{360, 768} {
		srv := themeTestPageWithHead(t, head, `<div id="wrap" style="padding: 16px; box-sizing: border-box; inline-size: 100%">`+string(body)+`</div>`)
		ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(width, 800), prefersScheme("light"))
		var got struct {
			RowDisplay  string  `json:"rowDisplay"`
			WrapRight   float64 `json:"wrapRight"`
			DLRight     float64 `json:"dlRight"`
			MaxValRight float64 `json:"maxValRight"`
			Overflow    bool    `json:"overflow"`
		}
		geom := `(() => {
			const wrap = document.getElementById('wrap');
			const dl = document.querySelector('[data-test="dl"]');
			const row = dl.querySelector('.fui-detail-list__row');
			const dds = Array.from(dl.querySelectorAll('dd'));
			const wrapRight = wrap.getBoundingClientRect().right;
			const dlRight = dl.getBoundingClientRect().right;
			let maxValRight = 0;
			let overflow = false;
			for (const dd of dds) {
				const r = dd.getBoundingClientRect().right;
				if (r > maxValRight) maxValRight = r;
				if (r > dlRight + 1 || r > wrapRight + 1 || dd.scrollWidth > dd.clientWidth + 1) overflow = true;
			}
			return {
				rowDisplay: getComputedStyle(row).display,
				wrapRight,
				dlRight,
				maxValRight,
				overflow,
			};
		})()`
		if err := chromedp.Do(ctx, chromedptest.EvalInto(geom, &got)); err != nil {
			t.Fatalf("width %d: geometry: %v", width, err)
		}
		if got.RowDisplay != "grid" {
			t.Fatalf("width %d: row display = %q, want grid (sheet not applied)", width, got.RowDisplay)
		}
		if got.Overflow || got.DLRight > got.WrapRight+1 {
			t.Errorf("width %d: long value overflows container: %+v", width, got)
		}
	}
}

type gaugeOverlapResult struct {
	ID         string  `json:"id"`
	HasText    bool    `json:"hasText"`
	HasReading bool    `json:"hasReading"`
	MaxDist    float64 `json:"maxDist"`
	RInner     float64 `json:"rInner"`
	ReadingGap float64 `json:"readingGap"`
	Overflow   bool    `json:"overflow"`
	StrokeCap  string  `json:"strokeCap"`
}

func assertGaugeClear(t *testing.T, width int64, res gaugeOverlapResult) {
	t.Helper()
	if res.StrokeCap != "round" {
		t.Fatalf("width %d %s: stroke-linecap = %q, want round (sheet not applied)", width, res.ID, res.StrokeCap)
	}
	if !res.HasText && !res.HasReading {
		t.Errorf("width %d %s: neither SVG text nor below-arc reading rendered", width, res.ID)
	}
	if res.HasText && res.MaxDist >= res.RInner-2 {
		t.Errorf("width %d %s: SVG text overlaps or touches arc (max corner dist %.1f >= inner radius %.1f - 2)", width, res.ID, res.MaxDist, res.RInner)
	}
	if res.HasReading && res.ReadingGap < -1 {
		t.Errorf("width %d %s: below-arc reading overlaps SVG (gap %.1fpx)", width, res.ID, res.ReadingGap)
	}
	if res.Overflow {
		t.Errorf("width %d %s: gauge overflows its container", width, res.ID)
	}
}

func TestGaugeTextNeverOverlapsArc(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	head := phoneKitHead("body{font-family:var(--font-body,sans-serif)}")
	bands := []ui.GaugeBand{
		{From: 0, Tone: ui.GaugeSuccess},
		{From: 70, Tone: ui.GaugeWarning},
		{From: 90, Tone: ui.GaugeDanger},
	}
	body := ui.Cluster(ui.ClusterConfig{Gap: ui.GapLG, Align: ui.AlignCenter},
		ui.Gauge(ui.GaugeConfig{ID: "g-short", Label: "CPU", Value: 42, ValueText: "42%", Bands: bands}),
		ui.Gauge(ui.GaugeConfig{ID: "g-healthy", Label: "Worker pool", Value: 38, ValueText: "38% · Healthy", Bands: bands, Size: 180}),
		ui.Gauge(ui.GaugeConfig{ID: "g-elevated", Label: "Queue depth", Value: 76, ValueText: "76% · Elevated", Bands: bands, Size: 180}),
		ui.Gauge(ui.GaugeConfig{ID: "g-critical", Label: "Disk quota", Value: 94, ValueText: "94% · Critical", Bands: bands, Size: 180}),
		ui.Gauge(ui.GaugeConfig{ID: "g-long", Label: "Cluster capacity", Value: 94, ValueText: "94% · Critical disk quota threshold exceeded", Bands: bands, Size: 180}),
		ui.Gauge(ui.GaugeConfig{ID: "g-small", Label: "Small", Value: 76, ValueText: "76% · Elevated", Bands: bands, Size: 110}),
	)

	const measure = `(() => {
		const wrap = document.getElementById('wrap');
		const wrapRight = wrap.getBoundingClientRect().right;
		return Array.from(document.querySelectorAll('[data-cui-comp="ui-gauge"]')).map(el => {
			const svg = el.querySelector('svg');
			const track = svg.querySelector('.fui-gauge__track');
			const vb = svg.viewBox.baseVal;
			const s = vb.width;
			const stroke = parseFloat(track.getAttribute('stroke-width'));
			const r = s / 2 - stroke / 2 - 1;
			const cx = s / 2;
			const cy = stroke / 2 + 1 + r;
			const rInner = r - stroke / 2;
			const txt = svg.querySelector('.fui-gauge__text');
			const reading = el.querySelector('.fui-gauge__reading');
			let maxDist = 0;
			if (txt) {
				const b = txt.getBBox();
				const pts = [
					[b.x, b.y],
					[b.x + b.width, b.y],
					[b.x, b.y + b.height],
					[b.x + b.width, b.y + b.height],
				];
				for (const [px, py] of pts) {
					const dy = Math.max(0, cy - py);
					const d = Math.hypot(px - cx, dy);
					if (d > maxDist) maxDist = d;
				}
			}
			const readingGap = reading ? reading.getBoundingClientRect().top - svg.getBoundingClientRect().bottom : 0;
			const rBox = el.getBoundingClientRect();
			const overflow = rBox.right > wrapRight + 1 || (reading ? reading.scrollWidth > reading.clientWidth + 1 : false);
			return {
				id: el.id,
				hasText: !!txt,
				hasReading: !!reading,
				maxDist,
				rInner,
				readingGap,
				overflow,
				strokeCap: getComputedStyle(track).strokeLinecap,
			};
		});
	})()`

	for _, width := range []int64{240, 360, 768, 1280} {
		srv := themeTestPageWithHead(t, head, `<div id="wrap" style="padding: 16px; box-sizing: border-box; inline-size: 100%">`+string(body)+`</div>`)
		ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(width, 900), prefersScheme("light"))
		var got []gaugeOverlapResult
		if err := chromedp.Do(ctx, chromedptest.EvalInto(measure, &got)); err != nil {
			t.Fatalf("width %d: measure: %v", width, err)
		}
		for _, res := range got {
			assertGaugeClear(t, width, res)
		}
	}
}

type tagMetrics struct {
	Display   string    `json:"display"`
	Coarse    bool      `json:"coarse"`
	Heights   []float64 `json:"heights"`
	LabelTops []float64 `json:"labelTops"`
	LabelBtm  []float64 `json:"labelBtm"`
	FontSizes []string  `json:"fontSizes"`
	HitW      float64   `json:"hitW"`
	HitH      float64   `json:"hitH"`
	OverflowX bool      `json:"overflowX"`
}

func assertTagMetrics(t *testing.T, name string, coarse bool, got tagMetrics) {
	t.Helper()
	if got.Display != "flex" && got.Display != "inline-flex" {
		t.Fatalf("%s: display = %q, want flex/inline-flex (sheet not applied)", name, got.Display)
	}
	if coarse && !got.Coarse {
		t.Fatalf("%s: expected (pointer: coarse) media match", name)
	}
	assertFloatsClose(t, name+" heights", got.Heights)
	assertFloatsClose(t, name+" label baselines", got.LabelBtm)
	for i := 1; i < len(got.FontSizes); i++ {
		if got.FontSizes[i] != got.FontSizes[0] {
			t.Errorf("%s: tag font sizes differ: %v", name, got.FontSizes)
			break
		}
	}
	if coarse && (got.HitW < 44 || got.HitH < 44) {
		t.Errorf("%s: dismiss touch target = %.1fx%.1f, want >= 44x44", name, got.HitW, got.HitH)
	}
	if got.OverflowX {
		t.Errorf("%s: tags cause horizontal overflow", name)
	}
}

func assertFloatsClose(t *testing.T, label string, vals []float64) {
	t.Helper()
	for i := 1; i < len(vals); i++ {
		if diff := vals[i] - vals[0]; diff > 1 || diff < -1 {
			t.Errorf("%s differ: %v", label, vals)
			return
		}
	}
}

func phoneKitHead(extraCSS string) string {
	return `<meta name="viewport" content="width=device-width, initial-scale=1">` + kitStyleTag(extraCSS)
}

func touchPointer() []chromedp.Action[chromedp.Void] {
	return []chromedp.Action[chromedp.Void]{
		chromedptest.Send(emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: true, MaxTouchPoints: 5}),
		chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
			Features: []*emulation.MediaFeature{{Name: "pointer", Value: "coarse"}},
		}),
	}
}

func TestTagUniformHeightAndBaseline(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	head := phoneKitHead("")
	island := headless.Island{Endpoint: "/tags", Signal: "tags"}
	body := ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
		ui.Tag(ui.TagConfig{ID: "t-icon", Label: "go", Icon: ui.Icon("tag", ui.IconConfig{Size: "14"})}),
		ui.Tag(ui.TagConfig{ID: "t-link", Label: "filter: ssr", Variant: ui.StatusInfo, Href: "/?filter=ssr"}),
		ui.Tag(ui.TagConfig{ID: "t-plain", Label: "deprecated", Variant: ui.StatusWarning}),
		ui.Tag(ui.TagConfig{ID: "t-dismiss", Label: "beta", Variant: ui.StatusInfo, Dismiss: "/?dismiss=beta", Island: island}),
	)

	const geom = `(() => {
		const ids = ['t-icon', 't-link', 't-plain', 't-dismiss'];
		const els = ids.map(id => document.getElementById(id));
		const heights = els.map(el => el.getBoundingClientRect().height);
		const labels = els.map(el => el.querySelector('.fui-tag__label').getBoundingClientRect());
		const fontSizes = els.map(el => getComputedStyle(el).fontSize);
		const dismiss = document.querySelector('#t-dismiss .fui-tag__dismiss');
		const after = getComputedStyle(dismiss, '::after');
		const parsePx = v => parseFloat(v) || 0;
		return {
			display: getComputedStyle(els[0]).display,
			coarse: matchMedia('(pointer: coarse)').matches,
			heights,
			labelTops: labels.map(r => r.top),
			labelBtm: labels.map(r => r.bottom),
			fontSizes,
			hitW: Math.max(dismiss.getBoundingClientRect().width, parsePx(after.width)),
			hitH: Math.max(dismiss.getBoundingClientRect().height, parsePx(after.height)),
			overflowX: document.documentElement.scrollWidth > document.documentElement.clientWidth + 1,
		};
	})()`

	cases := []struct {
		name   string
		width  int64
		coarse bool
	}{
		{name: "desktop-fine", width: 1280, coarse: false},
		{name: "phone-coarse", width: 360, coarse: true},
		{name: "tablet-coarse", width: 1280, coarse: true},
	}
	for _, tc := range cases {
		srv := themeTestPageWithHead(t, head, `<div style="padding: 16px">`+string(body)+`</div>`)
		pre := []chromedp.Action[chromedp.Void]{chromedp.EmulateViewport(tc.width, 800), prefersScheme("light")}
		if tc.coarse {
			pre = append(pre, touchPointer()...)
		}
		ctx := moduleTestCtxURL(t, srv.URL, pre...)
		var got tagMetrics
		if err := chromedp.Do(ctx, chromedptest.EvalInto(geom, &got)); err != nil {
			t.Fatalf("%s: geometry: %v", tc.name, err)
		}
		assertTagMetrics(t, tc.name, tc.coarse, got)
	}
}

// A dismiss's touch target reaches past its chip, so on a wrapped row it must
// not cover the chip above, below or beside it: a tap there would remove the
// wrong filter.
func TestTagTouchTargetsStayApart(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	const probe = `(() => {
		const bad = [];
		const owner = (x, y, sel) => document.elementFromPoint(x, y)?.closest(sel);
		const rows = new Set();
		for (const chip of document.querySelectorAll('[data-cui-comp="ui-tag"]')) {
			const r = chip.getBoundingClientRect(), name = chip.textContent.trim();
			rows.add(Math.round(r.top));
			for (const fx of [0.05, 0.5, 0.95]) for (const fy of [0.1, 0.5, 0.9]) {
				const hit = owner(r.left + r.width * fx, r.top + r.height * fy, '[data-cui-comp="ui-tag"]');
				if (hit !== chip) bad.push(name + ' at ' + fx + ',' + fy + ' hits ' + (hit?.textContent.trim() || 'nothing'));
			}
			const x = chip.querySelector('.fui-tag__dismiss');
			if (!x) continue;
			const rtl = getComputedStyle(chip).direction === 'rtl';
			const mid = r.top + r.height / 2;
			const into = d => rtl ? r.left + d : r.right - d;
			for (const [px, py] of [[into(1), mid - 21], [into(1), mid + 21], [into(43), mid - 21], [into(43), mid + 21]])
				if (owner(px, py, '.fui-tag__dismiss') !== x) bad.push(name + ' target misses ' + Math.round(px - r.left) + ',' + Math.round(py - mid));
		}
		if (!matchMedia('(pointer: coarse)').matches) bad.push('not a coarse pointer');
		if (rows.size < 2) bad.push('the chips did not wrap');
		return bad;
	})()`
	chips := []ui.FilterChip{}
	for _, l := range []string{"Status: open", "i", "Owner: mina", "Region: us-east-1", "Plan: team", "Tag: beta", "Year: 2026"} {
		chips = append(chips, ui.FilterChip{Label: l, DismissPath: "/filters"})
	}
	links := ui.Cluster(ui.ClusterConfig{Gap: ui.GapXS},
		ui.Tag(ui.TagConfig{Label: "beta", Dismiss: "/?d=1", Island: headless.Island{Endpoint: "/tags", Signal: "tags"}}),
		ui.Tag(ui.TagConfig{Label: "filter: ssr", Href: "/?filter=ssr"}),
		ui.Tag(ui.TagConfig{Label: "deprecated"}),
	)
	column := ui.Stack(ui.StackConfig{Gap: ui.GapXS, TrimMargins: true},
		ui.Tag(ui.TagConfig{Label: "first row", Dismiss: "/?d=1", Island: headless.Island{Endpoint: "/tags", Signal: "tags"}}),
		ui.Tag(ui.TagConfig{Label: "second row", Dismiss: "/?d=2", Island: headless.Island{Endpoint: "/tags", Signal: "tags"}}),
	)
	bar := ui.FilterChipBar(ui.FilterChipBarConfig{ID: "bar", Label: "Filters", Filters: chips})
	for _, dir := range []string{"ltr", "rtl"} {
		srv := themeTestPageWithHead(t, phoneKitHead(""), `<div dir="`+dir+`" style="padding: 24px">`+string(bar)+string(links)+string(column)+`</div>`)
		pre := append([]chromedp.Action[chromedp.Void]{chromedp.EmulateViewport(360, 800)}, touchPointer()...)
		ctx := moduleTestCtxURL(t, srv.URL, pre...)
		var bad []string
		if err := chromedp.Do(ctx, chromedptest.EvalInto(probe, &bad)); err != nil {
			t.Fatal(err)
		}
		for _, b := range bad {
			t.Errorf("%s: %s", dir, b)
		}
	}
}
