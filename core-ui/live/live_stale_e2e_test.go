package live_test

import (
	"testing"
)

// staleOf reports the list region's data-cui-live-stale and the page's
// liveStatus as one string, for polling.
const staleOf = `[document.getElementById('list').hasAttribute('data-cui-live-stale'), window.__gofastr.liveStatus.stale, window.__gofastr.liveStatus.addresses.join(), window.__gofastr.liveStatus.syncFailing, window.__gofastr._staleEvents || 0].join()`

const countStaleEvents = `document.addEventListener('gofastr:live-status', () => { window.__gofastr._staleEvents = (window.__gofastr._staleEvents || 0) + 1 })`

// A stale frame marks the regions following the addresses it names and
// publishes them on liveStatus; fresh clears both. Each change fires
// gofastr:live-status once.
func TestLiveStaleFrameMarksTheRegion(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	addr := regionAddr("list")
	eval[any](t, a, countStaleEvents)
	until(t, a, staleOf+` === 'false,false,,false,0'`)
	f.mu.Lock()
	f.live("", map[string]any{"stale": []string{addr}})
	f.mu.Unlock()
	until(t, a, staleOf+` === 'true,true,`+addr+`,false,1'`)
	f.mu.Lock()
	f.live("", map[string]any{"fresh": 1})
	f.mu.Unlock()
	until(t, a, staleOf+` === 'false,false,,false,2'`)
}

// A sync that fails marks the regions it carried and sets syncFailing;
// the next sync that gets an answer clears them, and the region shows
// the change it was waiting for.
func TestLiveFailedSyncMarksTheRegionUntilOneAnswers(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	f.mu.Lock()
	failing := true
	f.status = func(syncReq) int {
		if failing {
			return 500
		}
		return 0
	}
	f.mu.Unlock()
	f.set("42", "priority", "urgent", true)
	until(t, a, `document.getElementById('list').hasAttribute('data-cui-live-stale') && window.__gofastr.liveStatus.syncFailing && window.__gofastr.liveStatus.stale`)
	f.mu.Lock()
	failing = false
	f.mu.Unlock()
	until(t, a, `!document.getElementById('list').hasAttribute('data-cui-live-stale') && !window.__gofastr.liveStatus.stale && document.getElementById('sum').textContent === 'urgent: 1'`)
}

// A sync the server refuses for good (a 4xx other than 429, or a
// redirect) is not retried, but what it carried is still stale.
func TestLiveTerminalSyncFailureMarksTheRegion(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	f.mu.Lock()
	f.status = func(syncReq) int { return 403 }
	f.mu.Unlock()
	f.set("42", "priority", "urgent", true)
	until(t, a, `document.getElementById('list').hasAttribute('data-cui-live-stale') && window.__gofastr.liveStatus.syncFailing`)
}

// A clear of a region whose sync failed settles it: the emptied region
// is no longer stale, and once no failed work is left syncFailing goes
// false.
func TestLiveClearSettlesAFailedSync(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	f.mu.Lock()
	f.status = func(r syncReq) int {
		if len(r.Regions) > 0 {
			return 500
		}
		return 0
	}
	f.mu.Unlock()
	f.set("42", "priority", "urgent", true)
	until(t, a, `document.getElementById('list').hasAttribute('data-cui-live-stale') && window.__gofastr.liveStatus.syncFailing`)
	f.clearAddr(regionAddr("list"))
	until(t, a, `!document.getElementById('list').hasAttribute('data-cui-live-stale') && !window.__gofastr.liveStatus.syncFailing`)
}

func TestLiveClearSettlesAFailedValue(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return f.region("list", "count-x") + f.feed("doc/1", "title", "s.title")
	})
	f.vals["doc/1"] = &fakeVal{rev: 1, obj: map[string]any{"title": "old"}}
	a := open(t, f)
	settled(t, f)
	f.mu.Lock()
	f.status = func(syncReq) int { return 403 }
	f.mu.Unlock()
	f.bump("doc/1")
	until(t, a, `window.__gofastr.liveStatus.syncFailing && window.__gofastr.getSignal('s.title') === 'old'`)
	f.clearAddr("doc/1")
	until(t, a, `window.__gofastr.getSignal('s.title') === null`)
	if eval[bool](t, a, `window.__gofastr.liveStatus.stale`) {
		t.Fatal("the cleared feed still counts as stale")
	}
}

// A region that comes in while the address it follows is stale, as a
// delayed region swap brings it, carries data-cui-live-stale at once.
func TestLiveRegionAddedWhileStaleIsMarked(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	f.mu.Lock()
	f.live("", map[string]any{"stale": []string{regionAddr("list")}})
	f.mu.Unlock()
	until(t, a, `document.getElementById('list').hasAttribute('data-cui-live-stale')`)
	eval[any](t, a, `(() => {
		const c = document.getElementById('list').cloneNode(true);
		c.id = 'list2';
		c.removeAttribute('data-cui-live-stale');
		document.body.append(c);
		window.__gofastr._moduleScanners.live(c, () => true);
	})()`)
	until(t, a, `document.getElementById('list2').hasAttribute('data-cui-live-stale')`)
}

// syncFailingOf is the list region's stale mark and syncFailing, for polling.
const syncFailingOf = `[document.getElementById('list').hasAttribute('data-cui-live-stale'), window.__gofastr.liveStatus.syncFailing].join()`

// holdSyncPair holds the next answer and the one after it separately.
// Callers hold f.mu. The fake releases both on shutdown.
func (f *fakeLive) holdSyncPair() (int, chan struct{}, chan struct{}) {
	n := len(f.syncs)
	first, next := make(chan struct{}), make(chan struct{})
	f.syncHook = func(i int) chan struct{} {
		if i == n {
			return first
		}
		if i == n+1 {
			return next
		}
		return nil
	}
	return n, first, next
}

// An answer a new stream made moot settles nothing: the regions and
// records whose sync failed stay stale until the new stream's read
// answers.
func TestLiveDiscardedSyncKeepsTheFailure(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	f.mu.Lock()
	failing := true
	f.status = func(syncReq) int {
		if failing {
			return 500
		}
		return 0
	}
	f.mu.Unlock()
	f.set("42", "priority", "urgent", true)
	until(t, a, syncFailingOf+` === 'true,true'`)
	f.mu.Lock()
	failing = false
	held, first, rest := f.holdSyncPair()
	f.mu.Unlock()
	t.Cleanup(func() { close(rest) })
	waitFor(t, "the retry", func() bool { return f.syncCount() > held })
	eval[any](t, a, `window.oldStream = window.__gofastr._liveW.rd()`)
	f.mu.Lock()
	f.live("", map[string]any{"ready": 1}) // a new stream: the held answer is moot
	f.mu.Unlock()
	until(t, a, `window.__gofastr._liveW.rd() > window.oldStream`)
	close(first)
	waitFor(t, "the new stream's read", func() bool { return f.syncCount() > held+1 })
	if got := eval[string](t, a, syncFailingOf); got != "true,true" {
		t.Fatalf("after a moot answer the page shows %s, want the failure kept", got)
	}
}

func TestLiveReplacedStreamCannotFailAChannelFreeRegion(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return f.region("other", "count-y") + `<section id="list" data-cui-live="count-x"></section>`
	})
	a := open(t, f)
	settled(t, f)
	eval[any](t, a, `window.oldStream = window.__gofastr._liveW.rd()`)
	f.mu.Lock()
	held, first, next := f.holdSyncPair()
	f.status = func(syncReq) int { return 500 }
	f.live("", map[string]any{"r": 1})
	f.mu.Unlock()
	waitFor(t, "the old stream's read", func() bool { return f.syncCount() > held })
	f.mu.Lock()
	f.status = nil
	f.live("", map[string]any{"ready": 1})
	f.mu.Unlock()
	until(t, a, `window.__gofastr._liveW.rd() > window.oldStream`)
	close(first)
	waitFor(t, "the new stream's read", func() bool { return f.syncCount() > held+1 })
	if got := eval[string](t, a, syncFailingOf); got != "false,false" {
		t.Fatalf("a replaced stream marked a channel-free region as failing: %s", got)
	}
	if got := len(f.syncAt(held + 1).Regions); got != 2 {
		t.Fatalf("a replaced stream shrank the new read to %d regions, want 2", got)
	}
	close(next)
}

func TestLiveRecordFailureSurvivesClearDuringRetry(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return fieldPage(f) + f.region("card", "card-43")
	})
	a := open(t, f)
	settled(t, f)
	f.mu.Lock()
	f.status = func(syncReq) int { return 403 }
	f.mu.Unlock()
	f.set("42", "priority", "urgent", true)
	until(t, a, `window.__gofastr.liveStatus.syncFailing`)
	f.mu.Lock()
	f.status = nil
	held, first, next := f.holdSyncPair()
	f.mu.Unlock()
	f.bump(issues, tag("42"))
	waitFor(t, "record 42's retry", func() bool { return f.syncCount() > held })
	f.clearAddr("card/43")
	until(t, a, `!document.getElementById('card').childElementCount`)
	close(first)
	waitFor(t, "the read after the clear", func() bool { return f.syncCount() > held+1 })
	if !eval[bool](t, a, `window.__gofastr.liveStatus.syncFailing && `+texts("42", "priority")+` === 'high'`) {
		t.Fatal("the discarded answer settled record 42 before the reread")
	}
	close(next)
	until(t, a, `!window.__gofastr.liveStatus.syncFailing && `+texts("42", "priority")+` === 'urgent'`)
}

func TestLiveRemovingLastFailedFieldSettlesWithoutAnotherSync(t *testing.T) {
	t.Parallel()
	f := newFake(t, fieldPage)
	a := openFields(t, f)
	settled(t, f)
	f.mu.Lock()
	f.status = func(syncReq) int { return 403 }
	f.mu.Unlock()
	f.set("42", "priority", "urgent", true)
	until(t, a, `window.__gofastr.liveStatus.syncFailing`)
	n := f.syncCount()
	eval[any](t, a, countStaleEvents+`; document.querySelector('.fld').remove()`)
	until(t, a, `!window.__gofastr.liveStatus.stale && window.__gofastr._staleEvents === 1`)
	if got := f.syncCount(); got != n {
		t.Fatalf("the page took %d more syncs to forget the removed field", got-n)
	}
}

// A sync split by kind settles only the kind it carried: regions that
// answer leave syncFailing set while failed records still wait.
func TestLiveSplitSyncKeepsAnotherKindFailing(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	never := make(chan struct{})
	t.Cleanup(func() { close(never) })
	f.mu.Lock()
	tries := 0
	f.status = func(r syncReq) int {
		if len(r.Recs) > 0 && tries == 0 {
			tries++
			return 503 // split the sync by kind
		}
		return 0
	}
	f.syncHook = func(i int) chan struct{} {
		f.mu.Lock()
		defer f.mu.Unlock()
		if tries > 0 && len(f.syncs[i].Recs) > 0 && len(f.syncs[i].Regions) == 0 {
			return never // the records, alone, wait
		}
		return nil
	}
	f.mu.Unlock()
	f.set("42", "priority", "urgent", true)
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 1'`)
	if got := eval[string](t, a, syncFailingOf); got != "false,true" {
		t.Fatalf("after the regions answered alone the page shows %s, want the records still failing", got)
	}
}

// A sync refused after a clear emptied its region does not mark that
// region again: the clear settled it.
func TestLiveFailureAfterAClearMarksNothing(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	gate, arrived := make(chan struct{}), make(chan struct{}, 4)
	f.mu.Lock()
	held := len(f.syncs)
	f.status = func(syncReq) int { return 403 }
	f.syncHook = func(i int) chan struct{} {
		if i != held {
			return nil
		}
		arrived <- struct{}{}
		return gate
	}
	f.mu.Unlock()
	f.set("42", "priority", "urgent", true)
	<-arrived
	f.clearAddr(regionAddr("list"))
	until(t, a, `document.getElementById('list').children.length === 0 || document.getElementById('list').textContent.trim() === ''`)
	close(gate)
	// The refused answer has landed once record 42, which no clear
	// touched, counts as failing.
	until(t, a, `window.__gofastr.liveStatus.syncFailing`)
	if got := eval[string](t, a, `String(document.getElementById('list').hasAttribute('data-cui-live-stale'))`); got != "false" {
		t.Fatal("a refusal after the clear marked the emptied region stale")
	}
}

// A record whose sync was refused for good stays failing until a sync
// reads it: a later sync of another record leaves syncFailing set.
func TestLiveRefusedRecordStaysFailing(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	f.mu.Lock()
	refuse := true
	f.status = func(r syncReq) int {
		if refuse && len(r.Recs) > 0 {
			return 403
		}
		return 0
	}
	f.mu.Unlock()
	f.set("42", "priority", "urgent", true)
	until(t, a, `window.__gofastr.liveStatus.syncFailing`)
	f.mu.Lock()
	refuse = false
	f.mu.Unlock()
	f.set("43", "status", "done", true)
	until(t, a, `document.getElementById('aside').textContent.includes('done')`)
	if got := eval[bool](t, a, `window.__gofastr.liveStatus.syncFailing`); !got {
		t.Fatal("a sync of record 43 cleared the failure of record 42, which no sync read")
	}
}

// A failed record that leaves the page stops counting: once the regions
// sync again without it, syncFailing goes false though no sync read it.
func TestLiveDepartedFailureStopsCounting(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	f.mu.Lock()
	refuse := true
	f.status = func(syncReq) int {
		if refuse {
			return 403
		}
		return 0
	}
	f.mu.Unlock()
	f.set("42", "priority", "urgent", true)
	until(t, a, `window.__gofastr.liveStatus.syncFailing`)
	eval[any](t, a, `document.getElementById('aside').remove()`)
	f.mu.Lock()
	refuse = false
	delete(f.recs, "42") // the list drops its row: record 42 leaves the page
	f.mu.Unlock()
	f.set("43", "status", "done", true)
	until(t, a, `!document.getElementById('row-42')`)
	until(t, a, `!window.__gofastr.liveStatus.syncFailing && !document.getElementById('list').hasAttribute('data-cui-live-stale')`)
}
