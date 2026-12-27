package ui_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// A phone band has two columns, and the right one ends at the band's edge
// with no border, at any width of the box around it.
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
