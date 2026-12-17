package live_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// regions renders n regions, numbered from base.
func regions(f *fakeLive, base, n int) string {
	var b strings.Builder
	for i := range n {
		b.WriteString(f.region(fmt.Sprintf("r%d", base+i), fmt.Sprintf("count-%d", base+i)))
	}
	return b.String()
}

// Drops that piled up while a sync failed go at most 256 to a sync, the
// server's bound, and the rest go in the next one.
func TestLiveDropsPastTheBoundWaitForTheNextSync(t *testing.T) {
	f := newFake(t, func(f *fakeLive) string {
		return f.field("42", "priority") + `<main id="main">` + regions(f, 0, 256) + `</main>`
	})
	a := open(t, f)
	gate := make(chan struct{})
	f.mu.Lock()
	n := len(f.syncs)
	f.syncHook = func(i int) chan struct{} {
		if i == n {
			return gate
		}
		return nil
	}
	f.refuse = func(req syncReq) bool { return len(req.Subs) == 0 && len(req.Drop) == 256 }
	f.mu.Unlock()
	// Every region leaves (the field keeps the stream open); the sync
	// naming them is held, then refused.
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('main').replaceChildren(); window.__gofastr._liveW.scan(document)`))
	waitFor(t, "the held sync", func() bool { return f.syncCount() > n })
	// While it waits, 256 more regions come and go.
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`(() => {
		const m = document.getElementById('main');
		m.insertAdjacentHTML('beforeend', `+js(regions(f, 1000, 256))+`);
		window.__gofastr._liveW.scan(m);
		m.replaceChildren();
		window.__gofastr._liveW.scan(document);
	})()`))
	until(t, a, `window.__gofastr._liveW.subs.size === 0`)
	f.mu.Lock()
	f.refuse = nil
	f.syncHook = nil
	f.mu.Unlock()
	close(gate)
	// A stale frame starts the next sync.
	f.set("42", "priority", "urgent", true)
	waitFor(t, "all 512 drops", func() bool {
		got := 0
		for i := n + 1; i < f.syncCount(); i++ {
			got += len(f.syncAt(i).Drop)
		}
		return got >= 512
	})
	for i := n; i < f.syncCount(); i++ {
		if d := len(f.syncAt(i).Drop); d > 256 {
			t.Fatalf("sync %d named %d drops, past the server's 256", i, d)
		}
	}
}

// longID is a record id near the server's 256-byte bound.
func longID(i int) string { return fmt.Sprintf("%0200d", i) }

// A page holding more record bytes than a sync body may carry sends the
// records that fit and keeps its regions: no body reaches the server's
// 64 KiB, and no region is given up.
func TestLiveRecordBytesStayUnderTheBodyBound(t *testing.T) {
	f := newFake(t, func(f *fakeLive) string {
		var b strings.Builder
		b.WriteString(f.region("ra", "count-a") + f.region("rb", "count-b"))
		// 256 records in each of four entities: every per-entity bound
		// holds, and together they pass 64 KiB.
		for i := range 1024 {
			fmt.Fprintf(&b, `<span data-cui-live-field="e%d.priority" data-cui-live-id="%s" data-cui-live-version="v3">high</span>`, i/256, longID(i))
		}
		return b.String()
	})
	ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	waitFor(t, "a sync the server read", func() bool { return f.syncCount() > 0 })
	s := f.syncAt(0)
	if len(s.Subs) != 2 {
		t.Fatalf("first sync sent %d regions, want both beside the records that fit", len(s.Subs))
	}
	held := 0
	for e, ids := range s.Recs {
		if len(ids) == 0 {
			t.Errorf("entity %q sent with no records", e)
		}
		held += len(ids)
	}
	if held == 0 || held >= 1024 {
		t.Errorf("first sync held %d records, want the ones that fit", held)
	}
	f.mu.Lock()
	over := f.over
	f.mu.Unlock()
	if over != 0 {
		t.Fatalf("%d sync bodies went past 64 KiB", over)
	}
	if n := eval[int](t, ctx, `window.__gofastr._liveW.subs.size`); n != 2 {
		t.Fatalf("%d regions kept, want both", n)
	}
}

// A new connection syncs at once, whatever the old one's failed syncs
// backed off to.
func TestLiveReconnectSyncsWithoutTheOldBackoff(t *testing.T) {
	f := newFake(t, listPage)
	a := open(t, f)
	f.mu.Lock()
	f.status = func(req syncReq) int {
		if req.C == "k1" {
			return 503
		}
		return 0
	}
	f.mu.Unlock()
	n := f.syncCount()
	f.set("42", "priority", "urgent", true)
	// After waits of 250, 500, 1000, 2000 and 4000 ms, the next waits 8 s.
	waitFor(t, "six failed syncs", func() bool { return f.syncCount() >= n+6 })
	f.eachConn(func(c *fakeConn) { close(c.done) })
	waitFor(t, "the new connection", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.conns["k2"] != nil
	})
	at := time.Now()
	waitFor(t, "the new connection's sync", func() bool {
		for i := 0; i < f.syncCount(); i++ {
			if f.syncAt(i).C == "k2" {
				return true
			}
		}
		return false
	})
	if d := time.Since(at); d > 1500*time.Millisecond {
		t.Fatalf("the new connection synced after %v, want at once", d)
	}
	until(t, a, texts("42", "priority")+` === 'urgent,urgent'`)
}

// Frames queued by a stream that has closed since are not replayed: a
// live module that loads later neither syncs nor writes on the dead
// connection.
func TestLiveClosedStreamsFramesAreNotReplayed(t *testing.T) {
	f := newFake(t, func(f *fakeLive) string {
		return `<div id="push" data-cui-push data-island="x"></div><div id="spot"></div>`
	})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	// Poll fails on undefined, so each condition is a boolean even before
	// sse.js has loaded.
	until(t, ctx, `!!(window.__gofastr?.sseStatus?.connected && window.__gofastr._liveq?.length)`)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('push').remove()`))
	until(t, ctx, `window.__gofastr?.sseStatus?.connected === false`)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('spot').innerHTML = `+js(f.option("42", "priority", "urgent"))+`; window.__gofastr.loadModule('live-write')`))
	until(t, ctx, `!!window.__gofastr.loadedModules?.['live-write']`)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	waitFor(t, "the write", func() bool { return len(f.mutations()) == 1 })
	if m := f.mutations()[0]; m.Conn != "" {
		t.Errorf("the write named connection %q, which had closed", m.Conn)
	}
	if n := f.syncCount(); n != 0 {
		t.Errorf("%d syncs on a closed connection (first: %+v)", n, f.syncAt(0))
	}
}

// After a slow sync the next one waits as long as it took, but never
// more than 100 ms: one slow answer does not stall the page.
func TestLiveSyncGapAfterASlowSyncIsCapped(t *testing.T) {
	f := newFake(t, listPage)
	a := open(t, f)
	f.mu.Lock()
	n := len(f.syncs)
	f.syncHook = func(i int) chan struct{} {
		if i != n {
			return nil
		}
		g := make(chan struct{})
		time.AfterFunc(600*time.Millisecond, func() { close(g) })
		return g
	}
	f.mu.Unlock()
	f.set("42", "priority", "urgent", true)
	waitFor(t, "the slow sync", func() bool { return f.syncCount() > n })
	// A change while it is in flight needs one more sync after it.
	f.set("43", "status", "done", true)
	waitFor(t, "the next sync", func() bool { return f.syncCount() > n+1 })
	next, slow := f.times(n+1, n)
	if gap := next.Sub(slow); gap > 300*time.Millisecond || gap < 50*time.Millisecond {
		t.Fatalf("the sync after a 600 ms one came %v after it, want about 100 ms", gap)
	}
	until(t, a, texts("43", "status")+` === 'done,done'`)
}
