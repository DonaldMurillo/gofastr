package runtime

import (
	"net/http"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// A save that comes back to the page it was on, under any query, leaves the
// reader where they were. One that goes to another page starts at its top.
func TestSPAFormBackToItsPageKeepsTheReadersPlace(t *testing.T) {
	chromedptest.Parallel(t)
	for name, c := range map[string]struct {
		back string
		want float64
	}{
		"same page, new query": {"/?notice=saved", 1500},
		"same address":         {"/", 1500},
		"another page":         {"/other", 0},
	} {
		t.Run(name, func(t *testing.T) {
			url := plainFormPage(t, "", `<div style="height:1700px"></div>
<form id="f" action="/submit" method="POST" data-cui-spa><button id="go" type="submit">Save</button></form>
<div style="height:3000px"></div>`,
				http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, c.back, http.StatusSeeOther) }), nil)
			ctx := chromedptest.Context(t, chromedptest.Reusable())
			chromedptest.MustDo(t, ctx,
				chromedp.Navigate(url+"/"),
				chromedp.Poll[chromedp.Void](`typeof __gofastr.loadModule === 'function'`),
				chromedp.Evaluate[chromedp.Void](`window.__first = true; window.scrollTo(0, 1500); document.getElementById('go').click()`))
			// The first polls can meet the page as it leaves.
			back := false
			for end := time.Now().Add(8 * time.Second); !back && time.Now().Before(end); {
				back = chromedp.Do(ctx, chromedp.Poll[chromedp.Void](`!window.__first && document.readyState === 'complete' && location.pathname + location.search === '`+c.back+`'`, chromedp.WithPollingTimeout(time.Second))) == nil
			}
			if !back {
				t.Fatal("the save did not land")
			}
			var y float64
			chromedptest.MustDo(t, ctx, chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(`window.scrollY`, &y))
			if y != c.want {
				t.Errorf("after the save the page is at %v, want %v", y, c.want)
			}
		})
	}
}
