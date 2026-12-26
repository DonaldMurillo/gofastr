package runtime

import (
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestPopoverClosesWithoutTrigger(t *testing.T) {
	chromedptest.Parallel(t)
	for _, phase := range []string{"anchor", "scroll"} {
		for _, change := range []string{"remove", "hide"} {
			t.Run(phase+"/"+change, func(t *testing.T) { popoverClosesWithoutTrigger(t, phase, change) })
		}
	}
}

// popoverClosesWithoutTrigger removes or hides (change) an open row
// popover's trigger, then anchors or scrolls (phase), and checks the
// popover closed and cleared its trigger.
func popoverClosesWithoutTrigger(t *testing.T, phase, change string) {
	url := ctxSwitchServer(t, "")
	ctx := chromedptest.Context(t, chromedptest.Timeout(30*time.Second), chromedptest.Reusable())
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(url),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Click(chromedp.ID(`a`)),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr._widgets?.row`),
		chromedp.Evaluate[chromedp.Void](`window.__trigger = document.getElementById('a'); window.__gofastr.loadModule('popover')`, chromedp.EvalAsValue),
		chromedp.Poll[chromedp.Void](`typeof window.__gofastr._anchorPopover === 'function'`),
	)
	anchor := `window.__gofastr._anchorPopover('row', window.__trigger, 'bottom')`
	if phase == "scroll" {
		chromedptest.MustDo(t, ctx,
			chromedp.Evaluate[chromedp.Void](anchor, chromedp.EvalAsValue),
			chromedp.Poll[chromedp.Void](`!!window.__gofastr._widgets.row.anchorTrigger`),
		)
	}
	mutation := `window.__trigger.remove();`
	if change == "hide" {
		mutation = `window.__trigger.hidden = true;`
	}
	if phase == "anchor" {
		mutation += anchor
	} else {
		mutation += `window.dispatchEvent(new Event('scroll'));`
	}
	var state string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](mutation, chromedp.EvalAsValue),
		chromedp.Sleep(100*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify({open: !!window.__gofastr._widgets.row, active: window.__trigger.classList.contains('is-popover-trigger-active'), mark: window.__trigger.hasAttribute('data-cui-popover-trigger')})`, &state),
	)
	want := `{"open":false,"active":false,"mark":false}`
	if state != want {
		t.Fatalf("lost trigger: %s, want %s", state, want)
	}
}

func TestPopoverIgnoresStalePlacement(t *testing.T) {
	chromedptest.Parallel(t)
	for _, action := range []string{"reopen", "reanchor"} {
		t.Run(action, func(t *testing.T) {
			url := ctxSwitchServer(t, "")
			ctx := chromedptest.Context(t, chromedptest.Timeout(30*time.Second), chromedptest.Reusable())
			chromedptest.MustDo(t, ctx,
				chromedp.Navigate(url),
				chromedp.WaitVisible(chromedp.ID(`ready`)),
				chromedp.Click(chromedp.ID(`a`)),
				chromedp.Poll[chromedp.Void](`!!window.__gofastr._widgets?.row`),
				chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('popover')`, chromedp.EvalAsValue),
				chromedp.Poll[chromedp.Void](`typeof window.__gofastr._anchorPopover === 'function'`),
				chromedp.Evaluate[chromedp.Void](`window.__oldTrigger = document.getElementById('a'); window.__gofastr._anchorPopover('row', window.__oldTrigger, 'bottom')`, chromedp.EvalAsValue),
				chromedp.Poll[chromedp.Void](`!!window.__gofastr._widgets.row.anchorTrigger`),
				chromedp.Evaluate[chromedp.Void](`window.__capturePlacement = () => {
  const raf = window.requestAnimationFrame;
  let queued;
  window.requestAnimationFrame = callback => { queued = callback; return 1 };
  window.__gofastr._widgets.row.anchorPlace();
  window.requestAnimationFrame = raf;
  if (queued) window.__place = queued;
  return !!queued;
}`),
				chromedp.Poll[chromedp.Void](`window.__capturePlacement()`),
			)
			if action == "reopen" {
				chromedptest.MustDo(t, ctx,
					chromedp.Evaluate[chromedp.Void](`window.__gofastr.closeWidget('row')`),
					chromedp.Click(chromedp.ID(`b`)),
					chromedp.Poll[chromedp.Void](`!!window.__gofastr._widgets?.row`),
				)
			}
			var open bool
			chromedptest.MustDo(t, ctx,
				chromedp.Evaluate[chromedp.Void](`window.__gofastr._anchorPopover('row', document.getElementById('b'), 'bottom')`, chromedp.EvalAsValue),
				chromedp.Poll[chromedp.Void](`window.__gofastr._widgets?.row?.anchorTrigger?.id === 'b'`),
				chromedptest.EvalInto(`window.__oldTrigger.remove(); window.__place(); !!window.__gofastr._widgets.row`, &open),
			)
			if !open {
				t.Fatal("stale placement closed the current popover")
			}
		})
	}
}
