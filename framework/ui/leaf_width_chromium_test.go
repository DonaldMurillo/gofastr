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
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	trail := ui.Breadcrumbs(ui.BreadcrumbsConfig{CompactMobile: true},
		ui.Crumb{Text: "Home", Href: "/"}, ui.Crumb{Text: "Orders", Href: "/orders"},
		ui.Crumb{Text: "Order 42", Current: true})
	toolbar := ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter}, trail,
		ui.Button(ui.ButtonConfig{Label: "Open the order activity and account information"}))
	th := theme.Default()
	head := "<style>" + th.CSSCustomProperties() + ui.ComponentCSS(toolbar, th) + "</style>"
	srv := themeTestPageWithHead(t, head, `<div style="inline-size:900px">`+string(toolbar)+`</div>`)
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(1200, 900))
	var sameLine bool
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
		const trail = document.querySelector('.fui-breadcrumbs').getBoundingClientRect();
		const button = document.querySelector('.fui-button').getBoundingClientRect();
		return trail.width > 0 && button.top < trail.bottom && button.left >= trail.right;
	})()`, &sameLine)); err != nil {
		t.Fatal(err)
	}
	if !sameLine {
		t.Error("short breadcrumbs push the action off the 900px toolbar")
	}
}
