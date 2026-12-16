package live_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// hashFake is a fake whose versions are content hashes with no order:
// each later version sorts lower as a string, the case a row without
// updated_at hits.
func hashFake(t *testing.T, body func(f *fakeLive) string) *fakeLive {
	f := newFake(t, body)
	f.hash = true
	return f
}

func TestLiveHashVersionsMoveFields(t *testing.T) {
	f := hashFake(t, listPage)
	a := open(t, f)
	f.set("42", "priority", "urgent", true)
	until(t, a, texts("42", "priority")+` === 'urgent,urgent' && `+attr("42", "priority", "data-cui-live-version")+` === '`+f.ver(4)+`'`)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-low")))
	until(t, a, texts("42", "priority")+` === 'low,low' && `+attr("42", "priority", "data-cui-live-version")+` === '`+f.ver(5)+`' && `+attr("42", "priority", "data-state")+` === null`)
	if m := f.mutations(); len(m) != 1 || m[0].V != f.ver(4) || m[0].Status != 200 {
		t.Fatalf("write = %+v, want it based on %s, the version the sync brought", m, f.ver(4))
	}
}

// With unordered versions an older sync answer that lands after an ack
// cannot be told apart from a newer one; the reread every write starts
// puts the field back on the server's value.
func TestLiveHashVersionLateSyncIsCorrected(t *testing.T) {
	f := hashFake(t, listPage)
	a := open(t, f)
	gate := make(chan struct{})
	held := f.syncCount()
	f.mu.Lock()
	f.syncHook = func(i int) chan struct{} {
		if i == held {
			return gate
		}
		return nil
	}
	f.mu.Unlock()
	f.set("42", "status", "done", true)
	waitFor(t, "the held sync", func() bool { return f.syncCount() > held })
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	until(t, a, attr("42", "priority", "data-cui-live-version")+` === '`+f.ver(5)+`' && `+attr("42", "priority", "data-state")+` === null`)
	close(gate)
	until(t, a, texts("42", "status")+` === 'done'`)
	until(t, a, texts("42", "priority")+` === 'urgent,urgent' && `+attr("42", "priority", "data-cui-live-version")+` === '`+f.ver(5)+`'`)
	time.Sleep(500 * time.Millisecond)
	if got := eval[string](t, a, texts("42", "priority")); got != "urgent,urgent" {
		t.Fatalf("priority after the late sync = %q, want urgent", got)
	}
}

// A field element the page renders with a different unordered version
// is painted over with the confirmed value, and a sync asks the server.
func TestLiveOlderHashElementIsPaintedOver(t *testing.T) {
	f := hashFake(t, listPage)
	a := open(t, f)
	f.set("42", "priority", "urgent", true)
	until(t, a, texts("42", "priority")+` === 'urgent,urgent'`)
	n := f.syncCount()
	stale := fmt.Sprintf(`<span id="late" data-cui-live-field="issues.priority" data-cui-live-id="42" data-cui-live-version="%s">high</span>`, f.ver(3))
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('aside').insertAdjacentHTML('beforeend', `+js(stale)+`); window.__gofastr._liveW.scan(document.getElementById('aside'))`))
	until(t, a, texts("42", "priority")+` === 'urgent,urgent,urgent'`)
	waitFor(t, "the sync the unordered element asked for", func() bool { return f.syncCount() > n })
}

func TestLiveFailedWriteIsAnnounced(t *testing.T) {
	f := newFake(t, listPage)
	f.mutHook = func(i int, _ mutReq) (chan struct{}, int) {
		if i == 0 {
			return nil, 422
		}
		return nil, 0
	}
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-low")))
	// The server's words are read out when it sends some.
	until(t, a, `document.getElementById('cui-live-status')?.textContent === 'refused'`)
	if got := eval[string](t, a, `(() => { const n = document.getElementById('cui-live-status'); return [n.getAttribute('role'), n.getAttribute('aria-live'), n.className].join() })()`); got != "status,polite,cui-visually-hidden" {
		t.Errorf("status region = %s, want a hidden polite status", got)
	}
	// Another session moved the field: the 409 says so.
	f.set("42", "priority", "medium", false)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	until(t, a, `document.getElementById('cui-live-status').textContent === 'Updated elsewhere'`)
	if n := eval[int](t, a, `document.querySelectorAll('#cui-live-status').length`); n != 1 {
		t.Errorf("%d status regions, want one reused", n)
	}
}

func TestLiveTooManyRegionsSyncInSmallerBatches(t *testing.T) {
	f := newFake(t, func(f *fakeLive) string {
		b := ""
		for i := range 6 {
			b += f.region(fmt.Sprintf("count%d", i), fmt.Sprintf("count-%d", i))
		}
		return b
	})
	f.maxSubs = 2
	a := open(t, f)
	registered := func() int {
		n := 0
		f.eachConn(func(c *fakeConn) { n += len(c.subs) })
		return n
	}
	waitFor(t, "every region to register", func() bool { return registered() == 6 })
	f.remove("43")
	until(t, a, `[...document.querySelectorAll('.count')].map(e => e.textContent).join() === '1,1,1,1,1,1'`)
	// 6 answered 413, then 3 did, then one region at a time.
	if got := []int{len(f.syncAt(0).Subs), len(f.syncAt(1).Subs), len(f.syncAt(2).Subs)}; got[0] != 6 || got[1] != 3 || got[2] != 1 {
		t.Fatalf("regions per sync = %v, want 6, 3, 1", got)
	}
}

func TestLiveLateAnswerAfterReconnectIsDropped(t *testing.T) {
	f := newFake(t, func(f *fakeLive) string { return f.region("list", "list") })
	a := open(t, f)
	gate := make(chan struct{})
	held := f.syncCount()
	f.mu.Lock()
	f.bodyHook = func(i int) chan struct{} {
		if i == held {
			return gate
		}
		return nil
	}
	other := f.region("x", "count-a")
	f.mu.Unlock()
	// The sync this starts answers region 1 with the list, headers first.
	f.set("42", "priority", "urgent", true)
	waitFor(t, "the held sync", func() bool { return f.syncCount() > held })
	// Region 1 leaves, another region arrives, and the stream reconnects:
	// the new region is number 1 on the new connection.
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('list').remove(); document.querySelector('main').insertAdjacentHTML('afterbegin', `+js(other)+`)`))
	f.eachConn(func(c *fakeConn) {
		if c.id == "k1" {
			close(c.done)
		}
	})
	until(t, a, `window.__gofastr._liveW.subs.get(1)?.el.id === 'x'`)
	// Every content the new region shows from here on.
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`window.__x = []; const x = document.getElementById('x'); new MutationObserver(() => window.__x.push(x.innerHTML)).observe(x, {childList: true, subtree: true})`))
	close(gate)
	waitFor(t, "a sync on the new connection", func() bool { return f.syncAt(f.syncCount()-1).C == "k2" })
	time.Sleep(500 * time.Millisecond)
	for _, h := range eval[[]string](t, a, `window.__x`) {
		if h != `<span class="count">2</span>` {
			t.Fatalf("new region 1 showed %q: the old connection's answer for its region 1 landed on it", h)
		}
	}
}

func TestLiveDeferredRegionSettlesOnTheRevertedContent(t *testing.T) {
	f := newFake(t, func(f *fakeLive) string { return f.region("summary", "sum") })
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Click(chromedp.ID(`note`)))
	n := f.syncCount()
	f.set("42", "priority", "urgent", true)
	waitFor(t, "the sync", func() bool { return f.syncCount() > n })
	time.Sleep(300 * time.Millisecond)
	if got := eval[string](t, a, `document.getElementById('sum').textContent`); got != "urgent: 0" {
		t.Fatalf("region swapped under a focused input: %q", got)
	}
	// The change is undone while the edit still holds the region.
	n = f.syncCount()
	f.set("42", "priority", "high", true)
	waitFor(t, "the sync", func() bool { return f.syncCount() > n })
	time.Sleep(300 * time.Millisecond)
	chromedptest.MustDo(t, a, chromedp.Click(chromedp.ID(`ready`)))
	time.Sleep(500 * time.Millisecond)
	if got := eval[string](t, a, `document.getElementById('sum').textContent`); got != "urgent: 0" {
		t.Fatalf("after the edit ended the region shows %q, want the reverted urgent: 0", got)
	}
}

// fieldPage is record 42's priority and one write trigger, no region:
// the writing page gets no stale frame for its own write.
func fieldPage(f *fakeLive) string {
	return `<p>` + f.field("42", "priority") + `</p>` + f.option("42", "priority", "urgent") + f.option("42", "priority", "low")
}

// openFields loads a page without regions and waits for its first sync.
func openFields(t *testing.T, f *fakeLive) context.Context {
	t.Helper()
	ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	waitFor(t, "the first sync", func() bool { return f.syncCount() > 0 })
	until(t, ctx, `!!window.__gofastr?.loadedModules?.['live-write']`)
	return ctx
}

func TestLiveWriteWithoutAnAnswerRereads(t *testing.T) {
	f := newFake(t, fieldPage)
	f.mutHook = func(int, mutReq) (chan struct{}, int) { return nil, statusAbort }
	a := openFields(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	waitFor(t, "the write", func() bool { m := f.mutations(); return len(m) > 0 && m[0].Status == statusAbort })
	until(t, a, `document.getElementById('cui-live-status')?.textContent === 'Could not save that change.'`)
	// It committed; no answer and no stale mark came, so only a reread shows it.
	until(t, a, texts("42", "priority")+` === 'urgent' && `+attr("42", "priority", "data-cui-live-version")+` === 'v4' && `+attr("42", "priority", "data-state")+` === null`)
}

func TestLiveAckWithoutTheRecordRereads(t *testing.T) {
	f := newFake(t, fieldPage)
	f.bare = true
	a := openFields(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	until(t, a, texts("42", "priority")+` === 'urgent' && `+attr("42", "priority", "data-cui-live-version")+` === 'v4' && `+attr("42", "priority", "data-state")+` === null`)
}

// A write that leaves the version where it was still shows its value.
func TestLiveAckAtTheSameVersionApplies(t *testing.T) {
	f := newFake(t, fieldPage)
	f.keep = true
	a := openFields(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	waitFor(t, "the write", func() bool { m := f.mutations(); return len(m) == 1 && m[0].Status == 200 })
	until(t, a, attr("42", "priority", "data-state")+` === null`)
	time.Sleep(300 * time.Millisecond)
	if got := eval[string](t, a, texts("42", "priority")); got != "urgent" {
		t.Fatalf("after an ack at the same version the field shows %q, want urgent", got)
	}
}

// A sync that brings this page's own write before its answer does is
// not another session's change: the waiting write goes on the new
// version and succeeds.
func TestLiveOwnWriteSeenBySyncFirstIsNotRemote(t *testing.T) {
	f := newFake(t, listPage)
	gate := make(chan struct{})
	f.ackHook = func(i int) chan struct{} {
		if i == 0 {
			return gate
		}
		return nil
	}
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-low")+`; `+click("priority-42-urgent")))
	// The write committed and marked this page's region; its sync reads v4.
	until(t, a, attr("42", "priority", "data-cui-live-version")+` === 'v4'`)
	close(gate)
	waitFor(t, "the waiting write", func() bool { m := f.mutations(); return len(m) == 2 && m[1].Status != 0 })
	if m := f.mutations(); m[1].V != "v4" || m[1].Status != 200 {
		t.Fatalf("waiting write = %+v, want it on v4, this page's own write, and accepted", m[1])
	}
	until(t, a, texts("42", "priority")+` === 'urgent,urgent' && `+attr("42", "priority", "data-cui-live-version")+` === 'v5'`)
}

func TestLiveAckKeepsAnotherSessionsChangeApart(t *testing.T) {
	f := newFake(t, listPage)
	gate := make(chan struct{})
	f.mutHook = func(i int, _ mutReq) (chan struct{}, int) {
		if i == 0 {
			return gate, 0
		}
		return nil, 0
	}
	// Between the first write's commit and its answer, another session
	// sets the field; this page hears of it only through cur.
	f.mutAfter = func(i int) {
		if i == 0 {
			f.setLocked("42", "priority", "medium", false)
		}
	}
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-low")+`; `+click("priority-42-urgent")))
	waitFor(t, "the first write", func() bool { return len(f.mutations()) == 1 })
	close(gate)
	waitFor(t, "the waiting write", func() bool { m := f.mutations(); return len(m) == 2 && m[1].Status != 0 })
	m := f.mutations()
	if m[0].Status != 200 || m[1].V != "v3" || m[1].Status != 409 {
		t.Fatalf("writes = %+v: the waiting write was clicked before the other session's change, so it keeps its base v3 and conflicts", m)
	}
	until(t, a, texts("42", "priority")+` === 'medium,medium' && `+attr("42", "priority", "data-cui-live-version")+` === 'v5'`)
}

// js is s as a JavaScript string literal.
func js(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// A region swap waits while a drag is under way and the region holds a
// sortable list, an empty one included; a pointer drag that loses its
// capture, or a key that drops a grabbed row, lets it in.
func TestLiveSortableDropsLetAWaitingRegionIn(t *testing.T) {
	f := newFake(t, listPage)
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('list').insertAdjacentHTML('beforeend', '<ol data-hui-sortable></ol>');
document.querySelector('main').insertAdjacentHTML('beforeend', '<ol data-hui-sortable><li data-hui-sortable-item id="card" class="is-dragging">card</li></ol>')`))
	n := f.syncCount()
	f.set("42", "priority", "urgent", true)
	waitFor(t, "the sync", func() bool { return f.syncCount() > n })
	time.Sleep(400 * time.Millisecond)
	if got := eval[string](t, a, `document.getElementById('sum').textContent`); got != "urgent: 0" {
		t.Fatalf("a region holding an empty sortable list swapped during a drag: %q", got)
	}
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('card').classList.remove('is-dragging'); document.dispatchEvent(new PointerEvent('lostpointercapture'))`))
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 1'`)

	// A keyboard grab ends with Space and no focus change.
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('list').insertAdjacentHTML('beforeend', '<ol data-hui-sortable></ol>'); document.getElementById('card').classList.add('is-grabbed')`))
	n = f.syncCount()
	f.set("43", "priority", "urgent", true)
	waitFor(t, "the sync", func() bool { return f.syncCount() > n })
	time.Sleep(400 * time.Millisecond)
	if got := eval[string](t, a, `document.getElementById('sum').textContent`); got != "urgent: 1" {
		t.Fatalf("region swapped while a row was grabbed: %q", got)
	}
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('card').classList.remove('is-grabbed'); document.dispatchEvent(new KeyboardEvent('keyup', {key: ' '}))`))
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 2'`)
}

// Regions that left free their slots before new ones are counted, so a
// page that replaced a full set of regions still syncs its new one and
// tells the server which left.
func TestLiveNewRegionAfterAFullSetLeavesSyncs(t *testing.T) {
	f := newFake(t, func(f *fakeLive) string {
		b := `<div id="old">`
		for i := range 256 {
			b += f.region(fmt.Sprintf("count%d", i), fmt.Sprintf("count-%d", i))
		}
		return b + `</div>`
	})
	a := open(t, f)
	f.mu.Lock()
	fresh := f.region("fresh", "count-new")
	f.mu.Unlock()
	n := f.syncCount()
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('old').remove(); document.querySelector('main').insertAdjacentHTML('afterbegin', `+js(fresh)+`); window.__gofastr._liveW.scan(document.getElementById('fresh'))`))
	waitFor(t, "the sync for the new region", func() bool {
		for i := n; i < f.syncCount(); i++ {
			if s := f.syncAt(i); len(s.Subs) == 1 && s.Subs[0].D == "count-new" && len(s.Drop) == 256 {
				return true
			}
		}
		return false
	})
}

// A lone region the server refuses stays as rendered, and the regions
// that left before it are still named in the next sync.
func TestLiveRefusedSyncKeepsItsDrops(t *testing.T) {
	f := newFake(t, func(f *fakeLive) string { return f.region("a", "count-a") + f.region("b", "count-b") })
	a := open(t, f)
	f.mu.Lock()
	f.refuse = func(req syncReq) bool { return len(req.Drop) > 0 && len(req.Subs) > 0 }
	f.mu.Unlock()
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('a').remove()`))
	n := f.syncCount()
	f.set("42", "priority", "urgent", true)
	waitFor(t, "the refused sync", func() bool {
		for i := n; i < f.syncCount(); i++ {
			if len(f.syncAt(i).Drop) > 0 {
				return true
			}
		}
		return false
	})
	until(t, a, `!window.__gofastr._liveW.subs.size`)
	f.mu.Lock()
	f.refuse = nil
	f.mu.Unlock()
	n = f.syncCount()
	f.set("42", "priority", "low", true)
	waitFor(t, "the drop resent", func() bool {
		for i := n; i < f.syncCount(); i++ {
			if s := f.syncAt(i); len(s.Drop) == 1 && s.Drop[0] == 1 {
				return true
			}
		}
		return false
	})
}

func TestLiveRecordsPerSyncAreBoundedAcrossEntities(t *testing.T) {
	f := newFake(t, func(*fakeLive) string {
		b := ""
		for e := range 5 {
			for i := range 256 {
				b += fmt.Sprintf(`<span data-cui-live-field="e%d.priority" data-cui-live-id="r%d" data-cui-live-version="v1">x</span>`, e, i)
			}
		}
		return b + `<section data-cui-live="count-a" data-cui-live-tag="x"></section>`
	})
	open(t, f)
	total := 0
	for _, ids := range f.syncAt(0).Recs {
		total += len(ids)
	}
	if total != 1024 {
		t.Fatalf("first sync held %d records, want 1024 across entities", total)
	}
}

func TestLiveTriggerStatesFollowTheirOwnWrites(t *testing.T) {
	f := newFake(t, fieldPage)
	gates := map[int]chan struct{}{0: make(chan struct{}), 1: make(chan struct{})}
	f.mutHook = func(i int, _ mutReq) (chan struct{}, int) { return gates[i], 0 }
	a := openFields(t, f)
	// low, then urgent, then low again: the second low replaces urgent.
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-low")+`; `+click("priority-42-urgent")+`; `+click("priority-42-low")))
	waitFor(t, "the first write", func() bool { return len(f.mutations()) == 1 })
	close(gates[0])
	waitFor(t, "the second write", func() bool { return len(f.mutations()) == 2 })
	if got := eval[string](t, a, `document.getElementById('priority-42-low').getAttribute('data-state')`); got != "pending" {
		t.Fatalf("a trigger whose second write is in flight shows %q, want pending", got)
	}
	close(gates[1])
	until(t, a, `document.getElementById('priority-42-low').getAttribute('data-state') === null`)
}

func TestLiveSuccessClearsASiblingTriggersError(t *testing.T) {
	f := newFake(t, fieldPage)
	f.mutHook = func(i int, _ mutReq) (chan struct{}, int) {
		if i == 0 {
			return nil, 422
		}
		return nil, 0
	}
	a := openFields(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-low")))
	until(t, a, `document.getElementById('priority-42-low').getAttribute('data-state') === 'error'`)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	until(t, a, texts("42", "priority")+` === 'urgent' && `+attr("42", "priority", "data-state")+` === null`)
	if got := eval[bool](t, a, `[...document.querySelectorAll('[data-cui-live-m]')].some(b => b.getAttribute('data-state') === 'error')`); got {
		t.Fatal("a trigger kept its error after a newer write to the same field succeeded")
	}
}
