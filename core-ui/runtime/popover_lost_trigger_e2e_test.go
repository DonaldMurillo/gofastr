package runtime

import (
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestPopoverClosesWithoutTrigger(t *testing.T) {
	for _, phase := range []string{"anchor", "scroll"} {
		for _, change := range []string{"remove", "hide"} {
			t.Run(phase+"/"+change, func(t *testing.T) {
				url := ctxSwitchServer(t, "")
				ctx := chromedptest.Context(t, chromedptest.Timeout(30*time.Second))
				if err := chromedp.Do(ctx,
					chromedp.Navigate(url),
					chromedp.WaitVisible(chromedp.ID(`ready`)),
					chromedp.Click(chromedp.ID(`a`)),
					chromedp.Poll[chromedp.Void](`!!window.__gofastr._widgets?.row`),
					chromedp.Evaluate[chromedp.Void](`window.__trigger = document.getElementById('a'); window.__gofastr.loadModule('popover')`, chromedp.EvalAsValue),
					chromedp.Poll[chromedp.Void](`typeof window.__gofastr._anchorPopover === 'function'`),
				); err != nil {
					t.Fatal(err)
				}
				anchor := `window.__gofastr._anchorPopover('row', window.__trigger, 'bottom')`
				if phase == "scroll" {
					if err := chromedp.Do(ctx,
						chromedp.Evaluate[chromedp.Void](anchor, chromedp.EvalAsValue),
						chromedp.Poll[chromedp.Void](`!!window.__gofastr._widgets.row.anchorTrigger`),
					); err != nil {
						t.Fatal(err)
					}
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
				if err := chromedp.Do(ctx,
					chromedp.Evaluate[chromedp.Void](mutation, chromedp.EvalAsValue),
					chromedp.Sleep(100*time.Millisecond),
					chromedptest.EvalInto(`JSON.stringify({open: !!window.__gofastr._widgets.row, active: window.__trigger.classList.contains('is-popover-trigger-active'), mark: window.__trigger.hasAttribute('data-cui-popover-trigger')})`, &state),
				); err != nil {
					t.Fatal(err)
				}
				want := `{"open":false,"active":false,"mark":false}`
				if state != want {
					t.Fatalf("lost trigger: %s, want %s", state, want)
				}
			})
		}
	}
}

func TestPopoverIgnoresStalePlacement(t *testing.T) {
	for _, action := range []string{"reopen", "reanchor"} {
		t.Run(action, func(t *testing.T) {
			url := ctxSwitchServer(t, "")
			ctx := chromedptest.Context(t, chromedptest.Timeout(30*time.Second))
			if err := chromedp.Do(ctx,
				chromedp.Navigate(url),
				chromedp.WaitVisible(chromedp.ID(`ready`)),
				chromedp.Click(chromedp.ID(`a`)),
				chromedp.Poll[chromedp.Void](`!!window.__gofastr._widgets?.row`),
				chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('popover')`, chromedp.EvalAsValue),
				chromedp.Poll[chromedp.Void](`typeof window.__gofastr._anchorPopover === 'function'`),
				chromedp.Evaluate[chromedp.Void](`window.__oldTrigger = document.getElementById('a'); window.__gofastr._anchorPopover('row', window.__oldTrigger, 'bottom')`, chromedp.EvalAsValue),
				chromedp.Poll[chromedp.Void](`!!window.__gofastr._widgets.row.anchorTrigger`),
				chromedp.Evaluate[chromedp.Void](`window.__raf = window.requestAnimationFrame; window.requestAnimationFrame = callback => { window.__place = callback; return 1 }; window.__oldTrigger.remove(); window.dispatchEvent(new Event('scroll')); window.requestAnimationFrame = window.__raf`),
			); err != nil {
				t.Fatal(err)
			}
			if action == "reopen" {
				if err := chromedp.Do(ctx,
					chromedp.Evaluate[chromedp.Void](`window.__gofastr.closeWidget('row')`),
					chromedp.Click(chromedp.ID(`b`)),
					chromedp.Poll[chromedp.Void](`!!window.__gofastr._widgets?.row`),
				); err != nil {
					t.Fatal(err)
				}
			}
			var open bool
			if err := chromedp.Do(ctx,
				chromedp.Evaluate[chromedp.Void](`window.__gofastr._anchorPopover('row', document.getElementById('b'), 'bottom')`, chromedp.EvalAsValue),
				chromedp.Poll[chromedp.Void](`window.__gofastr._widgets?.row?.anchorTrigger?.id === 'b'`),
				chromedptest.EvalInto(`window.__place(); !!window.__gofastr._widgets.row`, &open),
			); err != nil {
				t.Fatal(err)
			}
			if !open {
				t.Fatal("stale placement closed the current popover")
			}
		})
	}
}
