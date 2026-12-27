package runtime

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestPanelFetchFailureOpensPage(t *testing.T) {
	chromedptest.Parallel(t)
	server := startInterceptStackServer(t)
	server.overlayMiss.Store("drop")
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	if err := chromedp.Do(ctx, chromedp.Navigate(server.srv.URL+"/rec/a"), chromedp.WaitVisible(chromedp.ID(`to-panel`))); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `!!window.__gofastr?.loadedModules?.intercept`) {
		t.Fatal("intercept did not load")
	}
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID(`to-panel`))); err != nil {
		t.Fatal(err)
	}
	if !interceptWait(ctx, `location.pathname === '/rec/a' && !document.getElementById('cui-intercept') && !!document.querySelector('#full-main, #plain-screen')`) {
		t.Fatal("failed panel fetch left the user on the list")
	}
}
