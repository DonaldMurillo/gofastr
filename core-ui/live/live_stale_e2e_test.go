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

// A region that comes in while the address it follows is stale, as a
// delayed region swap brings it, carries data-cui-live-stale at once.
func TestLiveRegionAddedWhileStaleIsMarked(t *testing.T) {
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
		window.__gofastr._moduleScanners.live(c, true);
	})()`)
	until(t, a, `document.getElementById('list2').hasAttribute('data-cui-live-stale')`)
}
