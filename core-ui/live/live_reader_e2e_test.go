package live_test

// Browser tests of what a swap says to the reader, and where it leaves them.

import (
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func sayPage(f *fakeLive) string {
	return `<div id="cui-route-announce" role="status" aria-live="polite"></div>` + f.region("say", "say")
}

func TestLiveSwapSpeaksWhatChanged(t *testing.T) {
	t.Parallel()
	f := newFake(t, sayPage)
	c := open(t, f)
	settled(t, f)
	const spoken = `document.getElementById('cui-route-announce').textContent`
	if got := eval[string](t, c, spoken); got != "" {
		t.Fatalf("the page speaks before anything changed: %q", got)
	}
	f.set("42", "priority", "urgent", true)
	until(t, c, spoken+` === '1 urgent'`)
	// A change that leaves the words alone is not spoken.
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](spoken+` = ''`))
	n := f.syncCount()
	f.set("43", "status", "done", true)
	waitFor(t, "the sync", func() bool { return f.syncCount() > n })
	settled(t, f)
	time.Sleep(150 * time.Millisecond)
	if got := eval[string](t, c, spoken); got != "" {
		t.Fatalf("a swap without news spoke %q", got)
	}
}

func TestLiveHeldRegionSaysSo(t *testing.T) {
	t.Parallel()
	f := newFake(t, sayPage)
	c := open(t, f)
	settled(t, f)
	chromedptest.MustDo(t, c, chromedp.Click(chromedp.ID(`note`)))
	if !eval[bool](t, c, `document.getElementById('held').hidden`) {
		t.Fatal("the region says it waits with nothing waiting")
	}
	f.set("42", "priority", "urgent", true)
	until(t, c, `!document.getElementById('held').hidden && document.getElementById('held').textContent === '1 urgent waits.'`)
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](`document.activeElement.blur()`))
	until(t, c, `document.getElementById('sum').textContent === 'urgent: 1' && document.getElementById('held').hidden`)
}

func TestLiveResetFormLetsItsRegionIn(t *testing.T) {
	t.Parallel()
	f := newFake(t, sayPage)
	c := open(t, f)
	settled(t, f)
	chromedptest.MustDo(t, c, chromedp.Click(chromedp.ID(`note`)))
	f.set("42", "priority", "urgent", true)
	until(t, c, `!document.getElementById('held').hidden`)
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](`document.getElementById('add').reset()`))
	until(t, c, `document.getElementById('sum').textContent === 'urgent: 1'`)
	// The emptied field keeps focus, and another change still comes in.
	f.set("43", "priority", "urgent", true)
	until(t, c, `document.getElementById('sum').textContent === 'urgent: 2' && document.activeElement.id === 'note'`)
	// Typing again holds it.
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](`document.activeElement.value = 'x'; document.activeElement.dispatchEvent(new Event('input', {bubbles: true}))`))
	f.set("42", "priority", "low", true)
	until(t, c, `!document.getElementById('held').hidden`)
}

func TestLiveSwapKeepsTheReadersPlaceOnThePage(t *testing.T) {
	t.Parallel()
	f := newFake(t, sayPage)
	c := open(t, f)
	settled(t, f)
	const line = `[...document.querySelectorAll('p')].find((p) => p.textContent === 'Line 30')`
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](`for (const p of document.querySelectorAll('p')) p.dataset.x = 1; `+line+`.scrollIntoView(); window.__top = `+line+`.getBoundingClientRect().top; true`))
	f.set("42", "priority", "urgent", true)
	until(t, c, `document.getElementById('sum').textContent === 'urgent: 1'`)
	if off := eval[float64](t, c, line+`.getBoundingClientRect().top - window.__top`); off > 2 || off < -2 {
		t.Errorf("the line being read moved %v px", off)
	}
}
