package live_test

// Browser tests of the one stream the tabs of a viewer share.

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

const updated = `document.getElementById('sum')?.textContent === 'urgent: %d'`

// tabFake serves pages whose tabs may share a stream.
func tabFake(t *testing.T, body func(f *fakeLive) string) *fakeLive {
	f := newFake(t, body)
	f.tabs = "viewer1"
	return f
}

// tab opens the page in one more tab of ctx's browser, which notes the
// streams it opens.
func tab(t *testing.T, ctx context.Context, f *fakeLive) (context.Context, context.CancelFunc) {
	t.Helper()
	next, cancel := chromedp.NewContext(ctx)
	t.Cleanup(cancel)
	chromedptest.MustDo(t, next, chromedptest.Send(page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
		Source: `window.streams = []; window.EventSource = class extends EventSource { constructor(u) { super(u); window.streams.push(this); } }`}))
	visit(t, next, f)
	return next, cancel
}

// openTabs opens the page in n tabs and returns the one holding their stream
// first. A later tab may hold it: it claims the stream when the holder takes
// more than 50 ms to answer, as on a busy machine.
func openTabs(t *testing.T, f *fakeLive, n int) []context.Context {
	t.Helper()
	root := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
	chromedptest.MustDo(t, root, chromedp.Navigate("about:blank"))
	tabs := make([]context.Context, n)
	for i := range tabs {
		tabs[i], _ = tab(t, root, f)
	}
	oneStream(t, f)
	i := slices.IndexFunc(tabs, func(ctx context.Context) bool {
		return eval[bool](t, ctx, `window.streams.some((s) => s.readyState !== EventSource.CLOSED)`)
	})
	if i < 0 {
		t.Fatal("no tab holds the stream")
	}
	tabs[0], tabs[i] = tabs[i], tabs[0]
	return tabs
}

// oneStream waits until a single stream is open, and stays so.
func oneStream(t *testing.T, f *fakeLive) {
	t.Helper()
	waitFor(t, "one open stream", func() bool { return f.openStreams() == 1 })
	time.Sleep(400 * time.Millisecond)
	if n := f.openStreams(); n != 1 {
		t.Fatalf("%d streams open, want 1", n)
	}
}

// Eight tabs are more than the six connections a browser opens to a host
// over HTTP/1.1. All of them stay live, on one.
func TestLiveTabsShareOneStream(t *testing.T) {
	t.Parallel()
	f := tabFake(t, listPage)
	tabs := []context.Context{open(t, f)}
	for range 7 {
		next, _ := tab(t, tabs[0], f)
		tabs = append(tabs, next)
	}
	oneStream(t, f)
	f.set("42", "priority", "urgent", true)
	for i, ctx := range tabs {
		if err := chromedptest.Poll(ctx, fmt.Sprintf(updated, 1), 15*time.Second); err != nil {
			t.Fatalf("tab %d did not hear the change: %v", i, err)
		}
	}
}

// The tab holding the stream closes, and a change lands before another
// tab has taken over: the others still show it.
func TestLiveTabsOutliveTheOneHoldingTheStream(t *testing.T) {
	t.Parallel()
	f := tabFake(t, listPage)
	tabs := openTabs(t, f, 3)
	holder, a, b := tabs[0], tabs[1], tabs[2]
	n := f.streams()
	if err := chromedp.Cancel(holder); err != nil {
		t.Fatal(err)
	}
	f.set("42", "priority", "urgent", true)
	// Sooner than a tab would find out by asking (every 10 seconds).
	if err := chromedptest.Poll(a, fmt.Sprintf(updated, 1), 5*time.Second); err != nil {
		t.Fatal(err)
	}
	until(t, b, fmt.Sprintf(updated, 1))
	oneStream(t, f)
	if f.streams() == n {
		t.Fatal("no other tab opened a stream")
	}
	f.set("43", "priority", "urgent", true)
	until(t, a, fmt.Sprintf(updated, 2))
	until(t, b, fmt.Sprintf(updated, 2))
}

// The tab holding the stream goes to another page. A browser may cut its
// stream just before it hides the page, and the others still take that for
// a hand-over, not for an outage.
func TestLiveTabsOutliveAHolderChangingPage(t *testing.T) {
	t.Parallel()
	f := tabFake(t, listPage)
	tabs := openTabs(t, f, 2)
	holder, a := tabs[0], tabs[1]
	eval[any](t, a, `window.downs = 0; document.addEventListener('gofastr:sse-status', (e) => { if (!e.detail.connected) window.downs++; })`)
	n := f.streams()
	eval[any](t, holder, `for (const es of window.streams) es.dispatchEvent(new Event('error'));
		dispatchEvent(new PageTransitionEvent('pagehide')); location.href = '/other'`)
	waitFor(t, "a stream after the page change", func() bool { return f.streams() > n })
	oneStream(t, f)
	if n := eval[int](t, a, `window.downs`); n != 0 {
		t.Fatalf("the other tab reported %d outages", n)
	}
	f.set("42", "priority", "urgent", true)
	until(t, a, fmt.Sprintf(updated, 1))
	until(t, holder, fmt.Sprintf(updated, 1))
}

// A browser freezes tabs it thinks nobody needs. One that held the stream
// answers nothing, so a tab in sight takes over; woken, it gives way.
func TestLiveTabTakesOverFromAFrozenOne(t *testing.T) {
	t.Parallel()
	f := tabFake(t, listPage)
	tabs := openTabs(t, f, 2)
	holder, a := tabs[0], tabs[1]
	n := f.streams()
	eval[any](t, holder, `setTimeout(() => { for (const end = Date.now() + 6000; Date.now() < end;); }, 50)`)
	time.Sleep(200 * time.Millisecond)
	eval[any](t, a, `document.dispatchEvent(new Event('visibilitychange'))`)
	waitFor(t, "a stream of the tab in sight", func() bool { return f.streams() > n })
	f.set("42", "priority", "urgent", true)
	until(t, a, fmt.Sprintf(updated, 1))
	until(t, holder, fmt.Sprintf(updated, 1))
	oneStream(t, f)
}

// A page the browser really froze still hears the channel, while its
// stream and its timers stand still. It gives the stream up as it freezes,
// or, when it had no word of that, answers no ping.
func TestLiveTabTakesOverFromOneTheBrowserFroze(t *testing.T) {
	t.Parallel()
	for name, unaware := range map[string]bool{"told": false, "untold": true} {
		t.Run(name, func(t *testing.T) {
			f := tabFake(t, listPage)
			tabs := openTabs(t, f, 2)
			holder, a := tabs[0], tabs[1]
			n := f.streams()
			if unaware {
				eval[any](t, holder, `window.addEventListener('freeze', (e) => e.stopImmediatePropagation(), true)`)
			}
			lifecycle := func(s page.SetWebLifecycleStateState) {
				chromedptest.MustDo(t, holder, chromedptest.Send(page.SetWebLifecycleState, page.SetWebLifecycleStateParams{State: s}))
			}
			froze := time.Now()
			lifecycle(page.SetWebLifecycleStateStateFrozen)
			if unaware {
				eval[any](t, a, `document.dispatchEvent(new Event('visibilitychange'))`)
			}
			waitFor(t, "a stream of the tab in sight", func() bool { return f.streams() > n })
			if took := time.Since(froze); !unaware && took > 2*time.Second {
				t.Fatalf("the next tab took over after %v, so nobody told it", took)
			}
			f.set("42", "priority", "urgent", true)
			until(t, a, fmt.Sprintf(updated, 1))
			b, _ := tab(t, a, f)
			f.set("43", "priority", "urgent", true)
			until(t, a, fmt.Sprintf(updated, 2))
			until(t, b, fmt.Sprintf(updated, 2))
			lifecycle(page.SetWebLifecycleStateStateActive)
			// It reads once somebody looks at it.
			eval[any](t, holder, `Object.defineProperty(document, 'hidden', { configurable: true, get: () => false });
				document.dispatchEvent(new Event('visibilitychange'))`)
			until(t, holder, fmt.Sprintf(updated, 2))
			oneStream(t, f)
		})
	}
}

// A frozen tab with no other to take its stream asks for one as it wakes.
func TestLiveTabAloneAsksAgainAfterAFreeze(t *testing.T) {
	t.Parallel()
	f := tabFake(t, listPage)
	a := open(t, f)
	oneStream(t, f)
	n := f.streams()
	lifecycle := func(s page.SetWebLifecycleStateState) {
		chromedptest.MustDo(t, a, chromedptest.Send(page.SetWebLifecycleState, page.SetWebLifecycleStateParams{State: s}))
	}
	lifecycle(page.SetWebLifecycleStateStateFrozen)
	time.Sleep(300 * time.Millisecond)
	f.set("42", "priority", "urgent", true)
	lifecycle(page.SetWebLifecycleStateStateActive)
	waitFor(t, "a stream after the freeze", func() bool { return f.streams() > n })
	// It reads once somebody looks at it.
	eval[any](t, a, `Object.defineProperty(document, 'hidden', { configurable: true, get: () => false });
		document.dispatchEvent(new Event('visibilitychange'))`)
	until(t, a, fmt.Sprintf(updated, 1))
	oneStream(t, f)
}

// A tab asks again for an address it was refused, and that request fails
// once: the tab hears of it and tries again.
func TestLiveTabTriesAgainAfterAFailedRequest(t *testing.T) {
	t.Parallel()
	f := tabFake(t, listPage)
	f.deny = func(_, addr string) bool { return addr == issues }
	a := open(t, f)
	oneStream(t, f)
	f.mu.Lock()
	f.deny = nil
	f.busy = 1
	f.mu.Unlock()
	b, _ := chromedp.NewContext(a)
	chromedptest.MustDo(t, b, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	waitFor(t, "the refusal", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.busy == 0 })
	waitFor(t, "a stream that joins it", func() bool { return slices.Contains(f.joinedBy(f.streams()-1), issues) })
	f.set("42", "priority", "urgent", true)
	until(t, b, fmt.Sprintf(updated, 1))
	oneStream(t, f)
}

// Tabs that follow different addresses share a stream joining both, and
// each hears only of its own: its refusals, and its values.
func TestLiveTabsHearOnlyWhatTheyFollow(t *testing.T) {
	t.Parallel()
	const mine, theirs = "chat:mine", "chat:theirs"
	f := tabFake(t, func(f *fakeLive) string { return f.feed(mine, "", "a.n") + f.region("list", "list") })
	f.vals[mine] = &fakeVal{rev: 1, obj: map[string]any{"text": "one"}}
	f.vals[theirs] = &fakeVal{rev: 1, obj: map[string]any{"text": "two"}}
	f.deny = func(_, addr string) bool { return addr == theirs }
	log := `window.heard = []; const L = window.__gofastr, was = L._live; L._live = (e, es) => { window.heard.push(e.data); was(e, es); };`
	a := open(t, f)
	eval[any](t, a, log)
	f.mu.Lock()
	f.body = func(f *fakeLive) string { return f.feed(theirs, "", "b.n") + f.region("list", "list") }
	f.mu.Unlock()
	tab(t, a, f)
	oneStream(t, f)
	waitFor(t, "a stream joining what both follow", func() bool {
		j := f.joinedBy(f.streams() - 1)
		return slices.Contains(j, mine) && slices.Contains(j, issues)
	})
	f.mu.Lock()
	f.deny = nil
	f.mu.Unlock()
	f.eachConn(func(c *fakeConn) {
		if !c.ended {
			c.send("live", `{"b":[{"k":"`+theirs+`","p":{"text":"secret"},"pv":"1","v":"2"},{"k":"`+issues+`"}],"stale":["`+theirs+`","`+mine+`"],"clear":["`+theirs+`"]}`, 0)
		}
	})
	until(t, a, `window.heard.some((d) => d.includes('"b"'))`)
	if got := eval[string](t, a, `window.heard.join('\n')`); strings.Contains(got, theirs) || strings.Contains(got, "secret") || strings.Contains(got, `"clear"`) || !strings.Contains(got, issues) || !strings.Contains(got, `"stale":["`+mine) {
		t.Fatalf("a tab heard what only the other follows:\n%s", got)
	}
}

// The browser's viewer changed since these tabs were rendered: none is
// fed by another's stream.
func TestLiveTabsPartWhenTheViewerMoved(t *testing.T) {
	t.Parallel()
	f := tabFake(t, listPage)
	a := open(t, f)
	b, _ := tab(t, a, f)
	oneStream(t, f)
	f.mu.Lock()
	f.moved = true
	for _, c := range f.conns {
		if !c.ended {
			close(c.done)
		}
	}
	f.mu.Unlock()
	waitFor(t, "a stream of each tab", func() bool { return f.openStreams() == 2 })
	f.set("42", "priority", "urgent", true)
	until(t, a, fmt.Sprintf(updated, 1))
	until(t, b, fmt.Sprintf(updated, 1))
	if n := f.openStreams(); n != 2 {
		t.Fatalf("%d streams open, want one a tab", n)
	}
}

// The page has learnt that its viewer is another, and its stream is about
// to change: what still arrives for the one before is not for it.
func TestLiveTabDropsFramesForTheViewerBefore(t *testing.T) {
	t.Parallel()
	f := tabFake(t, listPage)
	a := open(t, f)
	b, _ := tab(t, a, f)
	oneStream(t, f)
	eval[any](t, b, `window.heard = []; const L = window.__gofastr, was = L._live; L._live = (e, es) => { window.heard.push(e.data); was(e, es); };
		const m = document.querySelector('meta[name="gofastr-sse"]'); m.content = m.content.replace('viewer1', 'viewer2')`)
	f.set("42", "priority", "urgent", true)
	until(t, a, fmt.Sprintf(updated, 1))
	time.Sleep(300 * time.Millisecond)
	if got := eval[string](t, b, `window.heard.join()`); got != "" {
		t.Fatalf("SECURITY: a tab of another viewer heard %s", got)
	}
}

// One stream joins 64 addresses. A tab whose own do not fit beside the
// others' holds its own stream, and the rest go on sharing.
func TestLiveTabPastTheJoinBoundHoldsItsOwnStream(t *testing.T) {
	t.Parallel()
	many := func(name string) func(f *fakeLive) string {
		return func(f *fakeLive) string {
			var b strings.Builder
			for i := range 40 {
				fmt.Fprintf(&b, `<i data-cui-live-ch="%s:%d"></i>`, name, i)
			}
			return b.String() + listPage(f)
		}
	}
	f := tabFake(t, many("a"))
	a := open(t, f)
	tab(t, a, f)
	oneStream(t, f)
	f.mu.Lock()
	f.body = many("b")
	f.mu.Unlock()
	c, _ := tab(t, a, f)
	waitFor(t, "a second stream", func() bool { return f.openStreams() == 2 })
	f.set("42", "priority", "urgent", true)
	until(t, a, fmt.Sprintf(updated, 1))
	until(t, c, fmt.Sprintf(updated, 1))
}

// A pushed island cannot be read again after a change of holder, so its
// page holds its own stream, and shares again once the island left.
func TestLiveTabWithAPushedIslandHoldsItsOwnStream(t *testing.T) {
	t.Parallel()
	f := tabFake(t, listPage)
	a := open(t, f)
	b, _ := tab(t, a, f)
	oneStream(t, f)
	eval[any](t, b, `document.body.insertAdjacentHTML('beforeend', '<div id="push" data-island="i" data-cui-push></div>')`)
	waitFor(t, "a stream for the island", func() bool { return f.openStreams() == 2 })
	f.eachConn(func(c *fakeConn) {
		if !c.ended {
			c.send("island", `{"island":"i","html":"pushed"}`, 0)
		}
	})
	until(t, b, `document.getElementById('push').textContent === 'pushed'`)
	eval[any](t, b, `document.getElementById('push').remove()`)
	oneStream(t, f)
}

// A tab nobody looks at stays live.
func TestLiveTabOutOfSightKeepsTheStream(t *testing.T) {
	t.Parallel()
	f := tabFake(t, listPage)
	ctx := open(t, f)
	oneStream(t, f)
	n := f.streams()
	eval[any](t, ctx, `Object.defineProperty(document, 'hidden', { configurable: true, get: () => true });
		document.dispatchEvent(new Event('visibilitychange'))`)
	oneStream(t, f)
	if f.streams() != n {
		t.Fatal("a tab out of sight opened its stream again")
	}
}
