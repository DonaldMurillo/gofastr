package runtime

import (
	"context"
	"testing"
	"time"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func TestVisiblePreloadDropsDetachedLinks(t *testing.T) {
	t.Parallel()
	server, _ := newPreloadSite(t)
	ctx := chromedptest.Context(t)
	if err := chromedp.Do(ctx,
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			_, err := chromedp.Call(ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: `
window.__observedLinks = new Set();
window.IntersectionObserver = class {
  observe(target) { window.__observedLinks.add(target); }
  unobserve(target) { window.__observedLinks.delete(target); }
  disconnect() { window.__observedLinks.clear(); }
};`})
			return err
		}),
		chromedp.Navigate(server.URL+"/hub"),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.preload`),
		chromedp.Evaluate[chromedp.Void](`(() => {
  window.__gofastr_routes.push({path:'/unseen', preload:'visible'});
  for (const name of ['first', 'second']) {
    const link = document.createElement('a');
    link.href = '/unseen'; link.id = name;
    document.querySelector('main').appendChild(link);
  }
  window.dispatchEvent(new CustomEvent('gofastr:navigate'));
})()`),
		chromedp.Poll[chromedp.Void](`window.__observedLinks.size === 2`),
		chromedp.Click(chromedp.ID(`to-detail`)),
		chromedp.Poll[chromedp.Void](`document.getElementById('detail-screen') !== null`),
		chromedp.Poll[chromedp.Void](`window.__observedLinks.size === 0`, chromedp.WithPollingTimeout(time.Second)),
	); err != nil {
		t.Fatalf("visible preloads retained links from the previous page: %v", err)
	}
}
