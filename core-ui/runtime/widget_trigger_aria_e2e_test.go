package runtime

import (
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestWidgetLifecycleUpdatesTriggerARIA(t *testing.T) {
	chromedptest.Parallel(t)
	site := startWidgetLifecycleServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		chromedp.Navigate(site.srv.URL+"/one/a"),
		chromedp.Click(chromedp.ID(`open-drawer`)),
		chromedp.Poll[chromedp.Void](`document.getElementById('open-drawer').getAttribute('aria-expanded') === 'true' && document.getElementById('open-drawer').getAttribute('aria-controls') === 'drawer-root'`, widgetPollOpts),
		chromedp.Click(`[data-cui-widget="appwide-drawer"] [data-cui-action="close"]`),
		chromedp.Poll[chromedp.Void](`document.getElementById('open-drawer').getAttribute('aria-expanded') === 'false'`, widgetPollOpts),
	); err != nil {
		t.Fatal(err)
	}
}
