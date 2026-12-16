package island

import (
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Bounds on what one connection's mailbox holds between flushes.
const (
	maxIslandSlots   = 64      // distinct island ids pending; a further id is dropped and counted
	maxStaleSubs     = 257     // distinct stale subscription numbers (256 regions plus held records) before collapsing to resync
	maxPendingBytes  = 1 << 20 // island payload bytes pending
	liveEvent        = "live"
	islandEvent      = "island"
	defaultFlushMin  = 25 * time.Millisecond // live/live-window-is-25-to-200ms
	defaultFlushMax  = 200 * time.Millisecond
	flushGrowPerSubs = 32 // each 32 stale numbers flushed adds flushGrowStep to the next window
	flushGrowStep    = 25 * time.Millisecond
)

type eventFrame struct {
	event, data string
}

// mailbox is one SSE connection's pending frames: island HTML keeps the
// latest per island id and goes out at once; live stale marks keep a set
// of subscription numbers and go out on the adaptive window. The
// connection's writer drains it whole.
type mailbox struct {
	mu   sync.Mutex
	wake chan struct{} // capacity 1; the writer waits on it
	now  func() time.Time

	islands     map[string]string
	islandOrder []string
	bytes       int // pending island payload bytes

	stale  map[int]struct{}
	resync bool

	pace pacer

	dropped *atomic.Int64 // the manager's DroppedUpdates counter
}

func newMailbox(now func() time.Time, minWindow, maxWindow time.Duration, dropped *atomic.Int64) *mailbox {
	if now == nil {
		now = time.Now
	}
	return &mailbox{
		wake:    make(chan struct{}, 1),
		now:     now,
		islands: make(map[string]string),
		stale:   make(map[int]struct{}),
		pace:    pacer{min: minWindow, max: maxWindow},
		dropped: dropped,
	}
}

func (mb *mailbox) signal() {
	select {
	case mb.wake <- struct{}{}:
	default:
	}
}

func (mb *mailbox) countDrop() {
	if mb.dropped != nil {
		mb.dropped.Add(1)
	}
}

// island keeps html as the latest content of island id. A new id past the
// slot or byte bound is dropped and counted.
func (mb *mailbox) island(id, html string) {
	mb.mu.Lock()
	old, held := mb.islands[id]
	grow := len(html) - len(old)
	if !held {
		grow += len(id)
	}
	if (!held && len(mb.islands) >= maxIslandSlots) || mb.bytes+grow > maxPendingBytes {
		mb.mu.Unlock()
		mb.countDrop()
		return
	}
	mb.bytes += grow
	if !held {
		mb.islandOrder = append(mb.islandOrder, id)
	}
	mb.islands[id] = html
	mb.mu.Unlock()
	mb.signal()
}

// markStale adds subscription numbers to the stale set, collapsing to a
// resync when the set would pass its bound.
func (mb *mailbox) markStale(subs []int) {
	if len(subs) == 0 {
		return
	}
	mb.mu.Lock()
	if !mb.resync {
		for _, s := range subs {
			if _, ok := mb.stale[s]; ok {
				continue
			}
			if len(mb.stale) >= maxStaleSubs {
				mb.resyncLocked()
				break
			}
			mb.stale[s] = struct{}{}
		}
	}
	mb.mu.Unlock()
	mb.signal()
}

// markResync replaces any pending stale set with one resync frame.
func (mb *mailbox) markResync() {
	mb.mu.Lock()
	mb.resyncLocked()
	mb.mu.Unlock()
	mb.signal()
}

func (mb *mailbox) resyncLocked() {
	mb.resync = true
	clear(mb.stale)
}

// delay is how long the writer waits before draining, zero to drain now:
// island HTML goes at once, a live mark alone waits out the window.
func (mb *mailbox) delay() time.Duration {
	mb.mu.Lock()
	defer mb.mu.Unlock()
	if len(mb.islandOrder) > 0 {
		return 0
	}
	return mb.pace.wait(mb.now())
}

// drain takes every pending frame in send order: the live frame, then
// island HTML in first-arrival order.
func (mb *mailbox) drain() []eventFrame {
	mb.mu.Lock()
	defer mb.mu.Unlock()
	now := mb.now()
	out := make([]eventFrame, 0, 1+len(mb.islandOrder))
	switch {
	case mb.resync:
		out = append(out, eventFrame{liveEvent, `{"r":1}`})
		mb.pace.flushed(now, maxStaleSubs)
	case len(mb.stale) > 0:
		out = append(out, eventFrame{liveEvent, staleJSON(mb.stale)})
		mb.pace.flushed(now, len(mb.stale))
	}
	for _, id := range mb.islandOrder {
		out = append(out, eventFrame{islandEvent, islandJSON(id, mb.islands[id])})
	}
	mb.resync = false
	clear(mb.stale)
	clear(mb.islands)
	mb.islandOrder = mb.islandOrder[:0]
	mb.bytes = 0
	return out
}

func staleJSON(set map[int]struct{}) string {
	nums := make([]int, 0, len(set))
	for n := range set {
		nums = append(nums, n)
	}
	slices.Sort(nums)
	var b strings.Builder
	b.WriteString(`{"s":[`)
	for i, n := range nums {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.Itoa(n))
	}
	b.WriteString(`]}`)
	return b.String()
}

// pacer decides when a connection's writer drains: at once after an idle
// period, then after a window that grows from min to max while frames keep
// coming and shrinks when they slow down.
type pacer struct {
	min, max time.Duration
	window   time.Duration
	last     time.Time
}

func (p *pacer) wait(now time.Time) time.Duration {
	if p.last.IsZero() {
		return 0
	}
	if due := p.last.Add(p.window); now.Before(due) {
		return due.Sub(now)
	}
	return 0
}

// flushed sizes the next window after a live frame carrying subs marks:
// back to the minimum after an idle gap of twice the maximum, halved when
// marks came slower than the window, otherwise grown by half plus a step
// per batch of coalesced marks.
func (p *pacer) flushed(now time.Time, subs int) {
	gap := now.Sub(p.last)
	switch {
	case p.last.IsZero() || gap >= 2*p.max:
		p.window = p.min
	case gap > p.window+p.window/2:
		p.window = max(p.min, p.window/2)
	default:
		step := p.window/2 + time.Duration(subs/flushGrowPerSubs)*flushGrowStep
		p.window = min(p.max, p.window+step)
	}
	p.last = now
}
