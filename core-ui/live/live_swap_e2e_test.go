package live_test

// Browser tests of what a region swap brings when a bump, a patch or a
// clear passed its content on the way: the page reads it again.

import (
	"context"
	"strconv"
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// nestPage is a region of nested regions that follows an address of its
// own, so a bump of a record reaches only what is nested. The page also
// follows doc/1, whose feed comes in with a swap; doc/2's loads the
// live-value module first, which reads everything as it loads.
func nestPage(f *fakeLive) string {
	return f.region("nest", "nest") + `<i data-cui-live-ch="doc/1"></i>` + f.feed("doc/2", "title", "bench.other")
}

// holdSync holds sync i's answer once it is computed.
func (f *fakeLive) holdSync(i int) (release func()) {
	gate := make(chan struct{})
	f.mu.Lock()
	defer f.mu.Unlock()
	f.syncHook = func(n int) chan struct{} {
		if n == i {
			return gate
		}
		return nil
	}
	return func() { close(gate) }
}

// addRec adds record 44, whose nested content the page does not hold yet.
func (f *fakeLive) addRec() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recs["44"] = &fakeRec{id: "44", v: 3, f: map[string]string{"priority": "low", "status": "open"}, changed: map[string]int{}}
	f.order = append(f.order, "44")
	f.vals["doc/1"] = &fakeVal{rev: 1, obj: map[string]any{"title": "one"}}
}

// hear gives the page entries through a receipt, and waits until they
// applied.
func hear(t *testing.T, c context.Context, entries ...map[string]any) {
	t.Helper()
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](`window.__heard = 0; `+echo(frame(entries...))+`.then(() => { window.__heard = 1; }); true`))
	until(t, c, `window.__heard === 1`)
}

// urgent moves a record and tells the page of it.
func urgent(t *testing.T, c context.Context, f *fakeLive, id string) {
	t.Helper()
	f.set(id, "priority", "urgent", false)
	hear(t, c, entry(issues, "u"+id, []string{tag(id)}))
}

func TestLiveSwapReadsAgainWhatABumpPassed(t *testing.T) {
	t.Parallel()
	f := newFake(t, nestPage)
	c := open(t, f)
	until(t, c, `!!window.__gofastr.loadedModules['live-value']`)
	settled(t, f)
	release := f.holdSync(f.syncCount())
	n := f.syncCount()
	f.addRec()
	f.bump("nest")
	waitFor(t, "the held sync", func() bool { return f.syncCount() > n })
	// The answer is on its way with 42 at high, 44 at low and doc/1 at one.
	urgent(t, c, f, "42")
	urgent(t, c, f, "44")
	f.mu.Lock()
	f.vals["doc/1"] = &fakeVal{rev: 2, obj: map[string]any{"title": "two"}}
	f.mu.Unlock()
	hear(t, c, patch("doc/1", "p2", 1, 2, map[string]any{"title": "two"}))
	release()
	until(t, c, card("b42")+` === 'urgent'`)
	until(t, c, card("b44")+` === 'urgent'`)
	until(t, c, texts("44", "priority")+` === 'urgent'`)
	until(t, c, `window.__gofastr.getSignal('bench.title') === 'two'`)
	// Nothing passed what these reads brought, so the page goes idle.
	settled(t, f)
}

func TestLiveSwapHeldByAnEditReadsAgainWhatABumpPassed(t *testing.T) {
	t.Parallel()
	t.Run("few bumps", func(t *testing.T) { heldSwap(t, 0) })
	// More tags than the page remembers push the record's own out.
	t.Run("past the bound", func(t *testing.T) { heldSwap(t, 5000) })
}

func heldSwap(t *testing.T, others int) {
	f := newFake(t, nestPage)
	c := open(t, f)
	chromedptest.MustDo(t, c, chromedp.Click(chromedp.ID(`note`)))
	settled(t, f)
	n := f.syncCount()
	f.addRec()
	f.bump("nest")
	waitFor(t, "the parent's sync", func() bool { return f.syncCount() > n })
	settled(t, f)
	urgent(t, c, f, "42")
	urgent(t, c, f, "44")
	until(t, c, card("b42")+` === 'urgent'`)
	if others > 0 {
		tags := make([]string, others)
		for i := range tags {
			tags[i] = "o" + strconv.Itoa(i)
		}
		f.bump(issues, tags...)
	}
	settled(t, f)
	if eval[bool](t, c, `!!document.getElementById('b44')`) {
		t.Fatal("the region swapped under a focused input")
	}
	chromedptest.MustDo(t, c, chromedp.Click(chromedp.ID(`ready`)))
	until(t, c, card("b44")+` === 'urgent'`)
	until(t, c, card("b42")+` === 'urgent'`)
	until(t, c, texts("44", "priority")+` === 'urgent'`)
}

func TestLiveSwapDoesNotBringBackWhatAClearEmptied(t *testing.T) {
	t.Parallel()
	f := newFake(t, nestPage)
	c := open(t, f)
	settled(t, f)
	release := f.holdSync(f.syncCount())
	n := f.syncCount()
	f.addRec()
	f.bump("nest")
	waitFor(t, "the held sync", func() bool { return f.syncCount() > n })
	f.clearAddr(issues)
	until(t, c, `document.getElementById('b42').childElementCount === 0`)
	release()
	until(t, c, `document.getElementById('b44')?.childElementCount === 0 && document.getElementById('b42').childElementCount === 0`)
}
