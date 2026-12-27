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

func TestDetailListLongValueWraps(t *testing.T) {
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
	head := `<meta name="viewport" content="width=device-width, initial-scale=1">` +
		"<style>" + th.CSSCustomProperties() + "\n" + css.String() + "</style>"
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
