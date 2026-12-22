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

func TestOneTimeCodeStaysOnOneLine(t *testing.T) {
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	th := theme.Default()
	var css strings.Builder
	for _, e := range registry.All() {
		css.WriteString(e.CSSFor(th) + "\n")
	}
	field := ui.FormField(ui.FormFieldConfig{Label: "Code", For: "code", Input: func(f headless.FieldControl) render.HTML {
		return ui.OneTimeCode(ui.OneTimeCodeConfig{Field: f, Name: "code", Digits: 8, GroupSize: 4})
	}})
	server := themeTestPageWithHead(t, "<style>"+th.CSSCustomProperties()+"\n"+css.String()+"</style>", `<div id="narrow" style="width:288px">`+string(field)+`</div>`)
	var got struct {
		Cells, Lines int
		Fits         bool
	}
	if err := chromedp.Do(moduleTestCtxURL(t, server.URL), chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-hui-otp-ready]')`),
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
