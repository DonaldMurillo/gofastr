package ui_test

import (
	"strings"
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func TestLeafContainersKeepIntrinsicWidth(t *testing.T) {
	t.Parallel()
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
	var widths []float64
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`Array.from(document.querySelectorAll('.fit > [data-cui-comp]'),
		(el) => el.getBoundingClientRect().width)`, &widths)); err != nil {
		t.Fatal(err)
	}
	if len(widths) != 8 {
		t.Fatalf("expected both layout contexts for four components, got %v", widths)
	}
	for i, width := range widths {
		if width < 180 {
			t.Errorf("%s is squeezed to %.0fpx in %s", []string{"StatStrip", "Banner", "Hero", "HeroSplit"}[i/2], width, []string{"inline-block", "auto grid track"}[i%2])
		}
	}
}

func TestCompactTrailSharesWrappingToolbar(t *testing.T) {
	t.Parallel()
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
			if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
				const trail = document.querySelector('.fui-breadcrumbs').getBoundingClientRect();
				const toolbar = document.querySelector('.fui-cluster').getBoundingClientRect();
				const items = Array.from(document.querySelectorAll('.fui-breadcrumbs__item'));
				const buttons = Array.from(document.querySelectorAll('.fui-button'), el => el.getBoundingClientRect());
				return { Visible: items.filter(item => item.getClientRects().length > 0).length,
					OneLine: buttons.every(button => button.top < trail.bottom && button.left >= trail.right),
					AtEnd: trail.left > toolbar.left && Math.abs(buttons.at(-1).right - toolbar.right) < 1 };
			})()`, &got)); err != nil {
				t.Fatal(err)
			}
			if got.Visible != 3 || !got.OneLine || (tc.justify == ui.JustifyEnd && !got.AtEnd) {
				t.Errorf("900px toolbar state = %+v, want all three crumbs, all actions on one line, justify = %q", got, tc.justify)
			}
		})
	}
}
