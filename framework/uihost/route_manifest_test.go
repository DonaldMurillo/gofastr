package uihost

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// TestRouteManifestOmitsLayoutFieldsWhenEmpty pins the Opt-in
// decision's manifest arm: every field the layout work added (layer
// keys, deferred outlets, per-route loading) is omitted when empty
// (docs/DESIGN-layout-outlets.md "### Opt-in": "manifest fields are
// omitted when empty"). A plain site's route table carries no layout
// bytes at all.
func TestRouteManifestOmitsLayoutFieldsWhenEmpty(t *testing.T) {
	a := app.NewApp("M")
	a.RegisterScreen(app.NewScreen("/", &plainSiteComp{marker: "H"}).WithTitle("Home"), nil)
	h := New(a)
	s := h.buildRouteScriptUncached(context.Background())
	for _, field := range []string{"layouts", "deferred", "loading", "loadingAfter", "loadingMin", "docScripts", "preload", "noCache"} {
		if strings.Contains(s, `"`+field+`"`) {
			t.Errorf("plain route's manifest carries %q: %s", field, s)
		}
	}
}

type countingComp struct {
	hits   *atomic.Int32
	prefix string
	linkID string
	href   string
}

func (c *countingComp) Render() render.HTML { return c.RenderCtx(context.Background()) }
func (c *countingComp) RenderCtx(context.Context) render.HTML {
	n := c.hits.Add(1)
	return render.Raw(fmt.Sprintf(`<h1 id="v">%s-%d</h1><a id="%s" href="%s">%s</a>`, c.prefix, n, c.linkID, c.href, c.href))
}

func TestRouteManifestEmitsNoCacheEndToEnd(t *testing.T) {
	var liveHits, cachedHits atomic.Int32
	a := app.NewApp("M")
	a.RegisterScreen(app.NewScreen("/live", &countingComp{hits: &liveHits, prefix: "live", linkID: "to-cached", href: "/cached"}).WithTitle("Live").WithNoScreenCache(), nil)
	a.RegisterScreen(app.NewScreen("/cached", &countingComp{hits: &cachedHits, prefix: "cached", linkID: "to-live", href: "/live"}).WithTitle("Cached"), nil)

	h := New(a)
	manifest := h.buildRouteScriptUncached(context.Background())
	if !strings.Contains(manifest, `{"path":"/live","noCache":true}`) {
		t.Fatalf("route manifest missing noCache for /live: %s", manifest)
	}
	if strings.Contains(manifest, `{"path":"/cached","noCache":true}`) {
		t.Fatalf("route manifest unexpectedly set noCache on /cached: %s", manifest)
	}

	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	waitText := func(want string) chromedp.Action[chromedp.Void] {
		return chromedp.Poll[chromedp.Void](fmt.Sprintf(`document.querySelector('#v')?.textContent === %q`, want),
			chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(50*time.Millisecond))
	}
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second))
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/live"),
		waitText("live-1"),
		chromedp.Poll[chromedp.Void](`window.__gofastr && typeof window.__gofastr.navigate === 'function'`, chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)),
		chromedp.Click(chromedp.ID("to-cached")),
		waitText("cached-1"),
		chromedp.Click(chromedp.ID("to-live")),
		waitText("live-2"),
		chromedp.Click(chromedp.ID("to-cached")),
		waitText("cached-1"),
	); err != nil {
		t.Fatalf("uihost noCache end-to-end navigation: %v", err)
	}
}
