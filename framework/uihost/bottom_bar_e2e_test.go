package uihost

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

type barPage struct{}

func (barPage) Render() render.HTML {
	return render.HTML(`<button id="first">First</button><div id="tall">` + strings.Repeat("<p>line</p>", 80) + `</div><button id="last">Last</button>` + strings.Repeat("<p>line</p>", 80))
}

// Tabbing to a control below the fold stops it above a bar fixed to the bottom.
func TestFocusedControlClearsABottomBar(t *testing.T) {
	site := app.NewApp("bar")
	site.RegisterScreen(app.NewScreen("/", barPage{}).WithTitle("Bar"), nil)
	srv := httptest.NewServer(New(site))
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t)
	gap := `Math.round(innerHeight - document.getElementById('last').getBoundingClientRect().bottom)`
	var plain, lifted int
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`first`)),
		chromedp.Focus(chromedp.ID(`first`)), chromedp.KeyEvent(kb.Tab), chromedptest.EvalInto(gap, &plain),
		chromedp.Evaluate[chromedp.Void](`document.documentElement.style.setProperty('--size-widget-bottom', '400px'); scrollTo(0, 0)`),
		chromedp.Focus(chromedp.ID(`first`)), chromedp.KeyEvent(kb.Tab), chromedptest.EvalInto(gap, &lifted))
	if lifted < 400 || plain >= 400 {
		t.Errorf("the focused button stops %dpx above the edge with a 400px bar, %dpx without one", lifted, plain)
	}
}
