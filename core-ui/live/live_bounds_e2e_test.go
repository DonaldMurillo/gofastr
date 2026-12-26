package live_test

import (
	"encoding/json"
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

// longID is a record id near the server's 256-byte bound.
func longID(i int) string { return fmt.Sprintf("%0200d", i) }

// recordBytes is what a sync spends on its records.
func recordBytes(t *testing.T, s syncReq) int {
	t.Helper()
	b, err := json.Marshal(map[string]any{"recs": s.Recs, "fields": s.Fields})
	if err != nil {
		t.Fatal(err)
	}
	return len(b)
}

// A page holding more record bytes than a sync body may carry sends the
// records that fit and keeps its regions: no body reaches the server's
// 64 KiB, and no region is given up.
func TestLiveRecordBytesStayUnderTheBodyBound(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		var b strings.Builder
		b.WriteString(f.region("ra", "count-a") + f.region("rb", "count-b"))
		// 256 records in each of four entities: every per-entity bound
		// holds, and together they pass 64 KiB. Batches halve to fit; at this
		// id width 256 records take about 40 KiB, so 128 go.
		for i := range 1024 {
			fmt.Fprintf(&b, `<span data-cui-live-field="e%d.priority" data-cui-live-id="%s" data-cui-live-version="v3">high</span>`, i/256, fmt.Sprintf("%0150d", i))
		}
		return b.String()
	})
	// The stream is ready once both modules hold what the page shows, so the
	// first sync carries regions and records whichever loaded first.
	gate := make(chan struct{})
	f.admitHook = func(int) chan struct{} { return gate }
	ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	until(t, ctx, `['live-region', 'live-field'].every(m => window.__gofastr?.loadedModules?.[m])`)
	close(gate)
	waitFor(t, "a sync the server read", func() bool { return f.syncCount() > 0 })
	s := f.syncAt(0)
	if len(s.Regions) != 2 {
		t.Fatalf("first sync sent %d regions, want both beside the records that fit", len(s.Regions))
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
	if n := recordBytes(t, s); n > 30<<10 {
		t.Errorf("first sync spent %d bytes on records, want at most 30 KiB", n)
	}
	f.mu.Lock()
	over := f.over
	f.mu.Unlock()
	if over != 0 {
		t.Fatalf("%d sync bodies went past 64 KiB", over)
	}
}

// Records take up to 30 KiB of a sync, the number live-data.md gives: 256 of
// them go together just under it, and fewer go just past it.
func TestLiveRecordsTakeUpTo30KiB(t *testing.T) {
	t.Parallel()
	for width, together := range map[int]bool{111: true, 113: false} {
		all := syncReq{Recs: map[string]map[string]string{"e": {}}, Fields: map[string][]string{"e": {"priority"}}}
		f := newFake(t, func(f *fakeLive) string {
			b := strings.Builder{}
			b.WriteString(f.region("ra", "count-a"))
			for i := range 256 {
				id := fmt.Sprintf("%0*d", width, i)
				all.Recs["e"][id] = "v3"
				fmt.Fprintf(&b, `<span data-cui-live-field="e.priority" data-cui-live-id="%s" data-cui-live-version="v3">high</span>`, id)
			}
			return b.String()
		})
		gate := make(chan struct{})
		f.admitHook = func(int) chan struct{} { return gate }
		ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
		chromedptest.MustDo(t, ctx, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
		until(t, ctx, `['live-region', 'live-field'].every(m => window.__gofastr?.loadedModules?.[m])`)
		close(gate)
		waitFor(t, "a sync the server read", func() bool { return f.syncCount() > 0 })
		size := recordBytes(t, all)
		if (size <= 30<<10) != together || size < 30<<10-512 || size > 30<<10+512 {
			t.Fatalf("256 records of %d-byte ids are %d bytes, which does not test the 30 KiB bound", width, size)
		}
		if held := len(f.syncAt(0).Recs["e"]); (held == 256) != together {
			t.Errorf("a sync sent %d of 256 records that take %d bytes together", held, size)
		}
	}
}

// A new stream syncs at once, whatever the old one's failed syncs
// backed off to.
func TestLiveReconnectSyncsWithoutTheOldBackoff(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	f.mu.Lock()
	f.status = func(syncReq) int {
		if f.nconn < 2 {
			return 503
		}
		return 0
	}
	f.mu.Unlock()
	n := f.syncCount()
	f.set("42", "priority", "urgent", true)
	// After waits of 250, 500, 1000, 2000 and 4000 ms, the next waits 8 s.
	waitFor(t, "six failed syncs", func() bool { return f.syncCount() >= n+6 })
	// The next failed sync is 8 s away; the new stream comes sooner, and
	// its sync may land before the wait below sees the stream.
	m := f.syncCount()
	f.eachConn(func(c *fakeConn) { close(c.done) })
	waitFor(t, "the new stream", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.conns["k2"] != nil
	})
	at := time.Now()
	waitFor(t, "the new stream's sync", func() bool { return f.syncCount() > m })
	if d := time.Since(at); d > 1500*time.Millisecond {
		t.Fatalf("the new connection synced after %v, want at once", d)
	}
	until(t, a, texts("42", "priority")+` === 'urgent,urgent'`)
}

// A stream opened for island pushes alone carries no live data: a live
// module that loads later neither syncs nor names addresses on writes.
func TestLivePushOnlyStreamCarriesNoLiveData(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return `<div id="push" data-cui-push data-island="x"></div><div id="spot"></div>`
	})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	// Poll fails on undefined, so each condition is a boolean even before
	// sse.js has loaded.
	until(t, ctx, `!!window.__gofastr?.sseStatus?.connected`)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('push').remove()`))
	until(t, ctx, `window.__gofastr?.sseStatus?.connected === false`)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('spot').innerHTML = `+js(f.option("42", "priority", "urgent"))+`; window.__gofastr.loadModule('live-write')`))
	until(t, ctx, `!!window.__gofastr.loadedModules?.['live-write']`)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	waitFor(t, "the write", func() bool { return len(f.mutations()) == 1 })
	if m := f.mutations()[0]; len(m.Want) != 0 {
		t.Errorf("the write named addresses %v on a page that follows none", m.Want)
	}
	if n := f.syncCount(); n != 0 {
		t.Errorf("%d syncs on a page that follows nothing (first: %+v)", n, f.syncAt(0))
	}
}

// After a slow sync the next one waits as long as it took, but never
// more than 100 ms: one slow answer does not stall the page.
func TestLiveSyncGapAfterASlowSyncIsCapped(t *testing.T) {
	t.Parallel()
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
