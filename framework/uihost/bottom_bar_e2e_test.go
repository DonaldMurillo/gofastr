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

// Tabbing to a control below the fold stops it above a bar fixed to the
// bottom, and a failed navigation speaks above it, in an app that sets the
// bar's height and in no other.
func TestFocusedControlClearsABottomBar(t *testing.T) {
	ctx := chromedptest.Context(t)
	stop := func(css string) (gap, toast int) {
		site := app.NewApp("bar")
		site.RegisterScreen(app.NewScreen("/", barPage{}).WithTitle("Bar"), nil)
		srv := httptest.NewServer(New(site, WithCustomCSS(css)))
		t.Cleanup(srv.Close)
		chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`first`)),
			chromedp.Focus(chromedp.ID(`first`)), chromedp.KeyEvent(kb.Tab),
			chromedptest.EvalInto(`Math.round(innerHeight - document.getElementById('last').getBoundingClientRect().bottom)`, &gap),
			chromedptest.EvalInto(`(() => { const t = document.body.appendChild(document.createElement('div')); t.className = 'cui-nav-toast'; return Math.round(innerHeight - t.offsetTop - t.offsetHeight); })()`, &toast))
		return gap, toast
	}
	if gap, toast := stop(""); gap >= 400 || toast >= 400 {
		t.Errorf("with no bar the focused button stops %dpx above the edge and the toast %dpx", gap, toast)
	}
	for _, css := range []string{
		":root { --size-widget-bottom: 400px; }",
		`@property --size-widget-bottom { syntax: "<length>"; inherits: true; initial-value: 400px; }`,
	} {
		if gap, toast := stop(css); gap < 400 || toast < 400 {
			t.Errorf("%s: the focused button stops %dpx above the edge and the toast %dpx, under the bar", css, gap, toast)
		}
	}
}
