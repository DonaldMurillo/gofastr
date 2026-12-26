package runtime

import (
	"fmt"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// TestLightbox_MultiInstanceNoCrossTalk pins fix #6: two Lightbox
// widgets on one page must not cross-talk. The module used a single
// module-scoped `state` plus a first-match findViewer(), so the Prev/Next
// buttons of the SECOND lightbox resolved to the FIRST viewer in DOM
// order, and if that one was closed, recordOpen() set state=null and
// the click was a silent no-op (B's nav was dead whenever A preceded it
// in the DOM).
//
// Setup: lightbox A (closed) precedes lightbox B (open) in the DOM. B
// belongs to a 2-image group and is on the first image. Clicking B's
// Next MUST step B (openWidget called with B's widget name + the second
// image), not A.
func TestLightbox_MultiInstanceNoCrossTalk(t *testing.T) {
	chromedptest.Parallel(t)
	// The behaviour is a registered module now (framework/ui's); the
	// kernel learns its marker from the behaviours block, so the page
	// carries the block built from the real registration.
	registerFrameworkLightbox(t)
	block := inlineBehaviorsBlock(t)
	// A is CLOSED (hidden) and first in DOM order, exactly the case
	// where the old first-match findViewer() picked the wrong viewer.
	// B is OPEN and carries the Prev/Next buttons.
	page := fmt.Sprintf(`<!doctype html><html><head>%s</head><body>
<div id="lbA" data-cui-widget="lbA" hidden>
  <div data-cui-comp="ui-lightbox" data-fui-lightbox="lbA" data-fui-lightbox-nav="true">
    <button data-fui-lightbox-prev>A-prev</button><button data-fui-lightbox-next>A-next</button>
  </div>
</div>
<div id="lbB" data-cui-widget="lbB">
  <div data-cui-comp="ui-lightbox" data-fui-lightbox="lbB" data-fui-lightbox-nav="true">
    <button data-fui-lightbox-prev>B-prev</button><button id="bNext" data-fui-lightbox-next>B-next</button>
  </div>
</div>
<a data-fui-lightbox-group="grpB" data-cui-deeplink="src=img1.jpg&group=grpB">1</a>
<a data-fui-lightbox-group="grpB" data-cui-deeplink="src=img2.jpg&group=grpB">2</a>
<span id="ready">ready</span>
<script src="/__gofastr/runtime.js"></script>
</body></html>`, block)
	base := startPollServer(t, page, nil)

	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var lbCall string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		// Seed the signal store recordOpen() reads (group + current src).
		chromedp.Evaluate[chromedp.Void](`window.__gofastr._signals=window.__gofastr._signals||{}; window.__gofastr._signals.group={value:'grpB'}; window.__gofastr._signals.src={value:'img1.jpg'};`),
		// Ensure the lightbox module is loaded so scan() watched both modals.
		chromedp.Poll[chromedp.Void](`!!(window.__gofastr&&window.__gofastr.lightbox&&window.__gofastr.lightbox.rescan)`, chromedp.WithPollingTimeout(10*time.Second), chromedp.WithPollingInterval(100*time.Millisecond)),
		// The widgets module self-registers openWidget when it loads, and it
		// is idle-scheduled off the [data-cui-widget] marker this fixture
		// carries. Installing the spy first is a race: if widgets lands
		// afterwards it overwrites the spy, step() calls the real
		// openWidget, and __lbCall stays "", which is exactly the ~8%
		// flake this test had. Wait for it, THEN spy.
		chromedp.Poll[chromedp.Void](`!!(window.__gofastr&&window.__gofastr.loadedModules&&window.__gofastr.loadedModules.widgets)`, chromedp.WithPollingTimeout(10*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)),
		// Spy on openWidget, step() calls it with the widget name + parsed params.
		chromedp.Evaluate[chromedp.Void](`window.__lbCall='';window.__gofastr.openWidget=function(name,opts){window.__lbCall=name+':'+(((opts&&opts.params)||{}).src||'');};`),
		chromedp.Click(chromedp.ID(`bNext`)),
		chromedp.Sleep(500*time.Millisecond),
		chromedptest.EvalInto(`window.__lbCall`, &lbCall),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if lbCall != "lbB:img2.jpg" {
		t.Errorf("lightbox cross-talk: clicking B's Next produced openWidget(%q), want \"lbB:img2.jpg\" — the click resolved to the wrong lightbox (single module-scoped state + first-match findViewer picked lightbox A, leaving B's nav dead)", lbCall)
	}

	var insertedWatched bool
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.body.insertAdjacentHTML('beforeend', '<div id="lbC" data-cui-widget="lbC" hidden><div data-cui-comp="ui-lightbox" data-fui-lightbox="lbC"></div></div>')`),
		chromedptest.PollInto(`document.getElementById('lbC').dataset.cuiLightboxWatched === '1'`, &insertedWatched,
			chromedp.WithPollingTimeout(5*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)),
	); err != nil {
		t.Fatalf("chromedp dynamic lightbox scan: %v", err)
	}
	if !insertedWatched {
		t.Fatalf("dynamically inserted lightbox was not rescanned")
	}
}
