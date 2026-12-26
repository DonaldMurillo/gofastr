package ui_test

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// narrowColumn serves body in a 288px column, #narrow, with every kit sheet.
func narrowColumn(t *testing.T, body render.HTML) string {
	t.Helper()
	th := theme.Default()
	var css strings.Builder
	for _, e := range registry.All() {
		css.WriteString(e.CSSFor(th) + "\n")
	}
	return themeTestPageWithHead(t, "<style>"+th.CSSCustomProperties()+"\n"+css.String()+"</style>", `<div id="narrow" style="width:288px">`+string(body)+`</div>`).URL
}

func TestSearchInputSizeStaysInsideItsColumn(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	page := narrowColumn(t, ui.SearchInput(ui.SearchInputConfig{ID: "q", Name: "q", Label: "Search", Action: "/search", ExtraAttrs: map[string]string{"size": "64"}}))
	var got float64
	if err := chromedp.Do(moduleTestCtxURL(t, page), chromedptest.EvalInto(`document.querySelector('.fui-search').getBoundingClientRect().width`, &got)); err != nil {
		t.Fatal(err)
	}
	if got != 288 {
		t.Errorf("a 64-character search box is %vpx wide in a 288px column, want 288", got)
	}
}

func TestOneTimeCodeStaysOnOneLine(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	field := ui.FormField(ui.FormFieldConfig{Label: "Code", For: "code", Input: func(f headless.FieldControl) render.HTML {
		return ui.OneTimeCode(ui.OneTimeCodeConfig{Field: f, Name: "code", Digits: 8, GroupSize: 4})
	}})
	var got struct {
		Cells, Lines int
		Fits         bool
	}
	if err := chromedp.Do(moduleTestCtxURL(t, narrowColumn(t, field)), chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-hui-otp-ready]')`),
		chromedptest.EvalInto(`(() => {
			const cells = [...document.querySelectorAll('.fui-otp__cell')].map(c => c.getBoundingClientRect()), box = document.querySelector('#narrow').getBoundingClientRect();
			return { Cells: cells.length, Lines: new Set(cells.map(c => Math.round(c.top))).size, Fits: cells.every(c => c.right <= box.right + 1 && c.width >= 24) };
		})()`, &got)); err != nil {
		t.Fatal(err)
	}
	if got.Cells != 8 || got.Lines != 1 || !got.Fits {
		t.Errorf("%+v, want eight cells on one line inside a 288px column", got)
	}
}
