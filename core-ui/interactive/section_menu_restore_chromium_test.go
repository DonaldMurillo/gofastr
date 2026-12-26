//go:build chromium

package interactive

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	uiruntime "github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// restoreMenuSite serves /top and /deep as whole documents, each with
// the long rail marking its own page current, the runtime and the
// sectionmenu behaviour. The rail body carries data-cui-scroll-persist,
// so both pages share one keyed scroll container.
func restoreMenuSite(t *testing.T) string {
	t.Helper()
	activeLink, ok := uiruntime.Module("activelink")
	if !ok {
		t.Fatal("activelink module not embedded")
	}
	css := kitCSS(&sectionMenuStyle)
	page := func(path string) string {
		cfg := longMenu()
		cfg.FillColumn = true
		cfg.Groups[0].Items[0].Href = "/top"
		cfg.Groups[2].Items[12].Href = "/deep"
		if path == "/top" {
			cfg.Groups[0].Items[0].Active = true
		} else {
			cfg.Groups[2].Items[12].Active = true
		}
		return fmt.Sprintf(`<!doctype html><meta charset=utf-8>
<style>body{margin:0;font-family:sans-serif}</style><style>%s</style>
<div style="width:240px;height:260px;display:flex;flex-direction:column">%s</div>
<script src="/__menu-runtime.js"></script><script>%s</script><script>%s</script>`, css, SectionMenu(cfg), activeLink, sectionMenuJS)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/__menu-runtime.js" {
			w.Header().Set("Content-Type", "application/javascript")
			fmt.Fprint(w, uiruntime.MustRuntimeJS())
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, page(r.URL.Path))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// railState reads the rail body's offset, whether the runtime restored
// it, and whether the current page's link sits inside the visible rail.
const railState = `(() => {
	const body = document.querySelector('.cui-section-menu__rail > .cui-section-menu__body');
	const a = body.querySelector('a[aria-current="page"]');
	const b = body.getBoundingClientRect(), r = a.getBoundingClientRect();
	return { scrollTop: body.scrollTop, restored: !!body._cuiScrollRestored, inView: r.top >= b.top && r.bottom <= b.bottom };
})()`

type railRead struct {
	ScrollTop float64 `json:"scrollTop"`
	Restored  bool    `json:"restored"`
	InView    bool    `json:"inView"`
}

// A fresh document load of a page whose current link sits far down the
// rail brings that link into view: the offset the last page left in the
// shared rail is the last page's, not this one's. A reload keeps the
// reader's own offset, even one that leaves the current link out of
// view, and does not jump.
func TestSectionMenuFreshLoadRevealsReloadKeeps(t *testing.T) {
	url := restoreMenuSite(t)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
	const rail = `.cui-section-menu__rail > .cui-section-menu__body`
	var top, fresh, reloaded railRead
	if err := chromedp.Do(ctx,
		chromedp.Navigate(url+"/top"),
		chromedp.WaitVisible(chromedp.CSS(rail)),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(railState, &top),
		// A typed URL: a fresh document, a new history entry.
		chromedp.Navigate(url+"/deep"),
		chromedp.WaitVisible(chromedp.CSS(rail)),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(railState, &fresh),
		// The reader scrolls the rail back to the top, leaving /deep out
		// of view, and reloads.
		chromedp.Evaluate[chromedp.Void](`document.querySelector('`+rail+`').scrollTop = 0`),
		chromedp.Sleep(300*time.Millisecond),
		chromedp.Reload(),
		chromedp.WaitVisible(chromedp.CSS(rail)),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(railState, &reloaded),
	); err != nil {
		t.Fatal(err)
	}
	if top.ScrollTop != 0 || !top.InView {
		t.Fatalf("on /top the rail should start at 0 with its link in view: %+v", top)
	}
	if fresh.Restored || !fresh.InView || fresh.ScrollTop <= 0 {
		t.Errorf("a fresh load of /deep kept the stale rail offset instead of revealing its link: %+v", fresh)
	}
	if !reloaded.Restored || reloaded.ScrollTop != 0 || reloaded.InView {
		t.Errorf("a reload of /deep did not keep the reader's rail offset 0 (link out of view): %+v", reloaded)
	}
}
