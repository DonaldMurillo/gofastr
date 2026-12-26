package ui_test

import (
	"strings"
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// On a phone a compact trail in a toolbar stays on one line: the lead
// Shrink cluster keeps its menu control whole and gives the trail what
// is left, and the crumbs ellipsize instead of stacking over two lines
// ("Customers / New Customer" did in the admin). The trailing controls
// keep their place on the row.
func TestCompactTrailStaysOneLine(t *testing.T) {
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
	srv := themeTestPageWithHead(t, head, body)
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(390, 700))
	var got map[string]float64
	probe := `(() => {
		const r = s => document.querySelector(s).getBoundingClientRect();
		return {
			trailH: r("[data-cui-comp=ui-breadcrumbs]").height,
			trailW: r("[data-cui-comp=ui-breadcrumbs]").width,
			currentW: r("[aria-current=page]").width,
			lineH: parseFloat(getComputedStyle(document.querySelector(".fui-breadcrumbs__list")).fontSize) * 2,
			menuH: r("#menu").height,
			endRight: r("#end").right, W: document.documentElement.clientWidth,
			pageScroll: document.documentElement.scrollWidth,
		};
	})()`
	if err := chromedp.Do(ctx, chromedptest.EvalInto(probe, &got)); err != nil {
		t.Fatalf("probe: %v", err)
	}
	if got["trailH"] >= got["lineH"] {
		t.Errorf("the trail wraps: %vpx tall at a %vpx line pair", got["trailH"], got["lineH"])
	}
	if got["trailW"] < 24 || got["currentW"] < 16 {
		t.Errorf("the toolbar collapses the trail or its current crumb: %v", got)
	}
	if got["menuH"] >= got["lineH"] {
		t.Errorf("the lead control was squeezed onto two lines: %vpx tall", got["menuH"])
	}
	if got["endRight"] > got["W"] || got["pageScroll"] > got["W"] {
		t.Errorf("the row overflows the phone: %v", got)
	}
	var visible int
	if err := chromedp.Do(ctx, chromedp.EmulateViewport(1200, 800), chromedptest.EvalInto(`
		Array.from(document.querySelectorAll('.fui-breadcrumbs__item'))
			.filter(item => getComputedStyle(item).display !== 'none').length`, &visible)); err != nil {
		t.Fatal(err)
	}
	if visible != 3 {
		t.Errorf("wide toolbar shows %d crumbs, want all three", visible)
	}
}

// A compact phone trail hides its leading crumbs and their separators
// with them: the first crumb it shows starts the trail with no "/",
// and the crumb after it keeps its "/". At desktop width the full trail
// draws a separator before every crumb but the first.
func TestCompactTrailDropsTheLeadingSeparator(t *testing.T) {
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
	trail := ui.Breadcrumbs(ui.BreadcrumbsConfig{CompactMobile: true},
		ui.Crumb{Text: "Home", Href: "/"},
		ui.Crumb{Text: "Projects", Href: "/projects"},
		ui.Crumb{Text: "Billing", Href: "/projects/billing"},
		ui.Crumb{Text: "Issue 42", Current: true})
	srv := themeTestPageWithHead(t, head, string(trail))
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(390, 700))
	// seps lists the ::before content of every crumb the trail shows,
	// "none" for a crumb with no separator.
	const seps = `Array.from(document.querySelectorAll('.fui-breadcrumbs__item'))
		.filter(item => getComputedStyle(item).display !== 'none')
		.map(item => {
			const c = getComputedStyle(item, '::before').content;
			return c === 'none' || c === 'normal' ? 'none' : c;
		})`
	var phone []string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(seps, &phone)); err != nil {
		t.Fatalf("phone probe: %v", err)
	}
	if len(phone) != 2 {
		t.Fatalf("phone trail shows %d crumbs (%v), want the last two", len(phone), phone)
	}
	if phone[0] != "none" {
		t.Errorf("the first crumb a phone trail shows draws a separator: %s", phone[0])
	}
	if !strings.Contains(phone[1], "/") {
		t.Errorf("the phone trail's second crumb lost its separator: %s", phone[1])
	}
	var wide []string
	if err := chromedp.Do(ctx, chromedp.EmulateViewport(1200, 800), chromedptest.EvalInto(seps, &wide)); err != nil {
		t.Fatalf("wide probe: %v", err)
	}
	if len(wide) != 4 || wide[0] != "none" {
		t.Fatalf("wide trail separators = %v, want four crumbs with none before the first", wide)
	}
	for i, s := range wide[1:] {
		if !strings.Contains(s, "/") {
			t.Errorf("wide crumb %d draws no separator: %s", i+2, s)
		}
	}
}
