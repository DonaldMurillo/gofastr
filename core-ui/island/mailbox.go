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
	maxEphemeral     = 64      // distinct ephemeral keys; the oldest goes first
	maxOrdered       = 64      // ordered frames pending; overflow clears them and sends resync
	maxPendingBytes  = 1 << 20 // island, ordered and ephemeral payload bytes pending
	ephemeralTTL     = 5 * time.Second
	liveEvent        = "live"
	islandEvent      = "island"
	defaultFlushMin  = 100 * time.Millisecond
	defaultFlushMax  = 400 * time.Millisecond
	flushGrowPerByte = 16 << 10 // each 16 KiB flushed adds flushGrowStep to the next window
	flushGrowStep    = 25 * time.Millisecond
)

type eventFrame struct {
	event, data string
}

type ephemeralFrame struct {
	eventFrame
	at time.Time
}

// mailbox is one SSE connection's pending frames, one store per delivery
// class: island HTML keeps the latest per island id, stale keeps a set of
// subscription numbers, ephemeral keeps the latest per key and expires,
// ordered keeps a FIFO. The connection's writer drains it whole.
type mailbox struct {
	mu   sync.Mutex
	wake chan struct{} // capacity 1; the writer waits on it
	now  func() time.Time

	islands     map[string]string
	islandOrder []string

	stale  map[int]struct{}
	resync bool

	ephemeral      map[string]ephemeralFrame
	ephemeralOrder []string

	ordered []eventFrame

	bytes    int // pending island, ordered and ephemeral payload bytes
	flushNow bool
	pace     pacer

	dropped *atomic.Int64 // the manager's DroppedUpdates counter
}

func newMailbox(now func() time.Time, minWindow, maxWindow time.Duration, dropped *atomic.Int64) *mailbox {
	if now == nil {
		now = time.Now
	}
	return &mailbox{
		wake:      make(chan struct{}, 1),
		now:       now,
		islands:   make(map[string]string),
		stale:     make(map[int]struct{}),
		ephemeral: make(map[string]ephemeralFrame),
		pace:      pacer{min: minWindow, max: maxWindow},
		dropped:   dropped,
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

// island keeps html as the latest content of island id.
func (mb *mailbox) island(id, html string) {
	mb.mu.Lock()
	old, held := mb.islands[id]
	if !held && len(mb.islands) >= maxIslandSlots {
		mb.mu.Unlock()
		mb.countDrop()
		return
	}
	mb.bytes += len(html) - len(old)
	if !held {
		mb.bytes += len(id)
	}
	if mb.bytes > maxPendingBytes {
		mb.shedEphemeralLocked()
	}
	if mb.bytes > maxPendingBytes {
		mb.bytes -= len(html) - len(old)
		if !held {
			mb.bytes -= len(id)
		}
		mb.mu.Unlock()
		mb.countDrop()
		return
	}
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

// putEphemeral keeps the latest frame per key for ephemeralTTL; it is the
// first thing shed under pressure.
func (mb *mailbox) putEphemeral(key, event, data string) {
	mb.mu.Lock()
	old, held := mb.ephemeral[key]
	if held {
		mb.bytes -= len(old.data)
		mb.ephemeralOrder = slices.DeleteFunc(mb.ephemeralOrder, func(k string) bool { return k == key })
	} else if len(mb.ephemeral) >= maxEphemeral {
		mb.dropOldestEphemeralLocked()
	}
	if mb.bytes+len(data) > maxPendingBytes {
		mb.mu.Unlock()
		mb.countDrop()
		return
	}
	mb.ephemeral[key] = ephemeralFrame{eventFrame{event, data}, mb.now()}
	mb.ephemeralOrder = append(mb.ephemeralOrder, key)
	mb.bytes += len(data)
	mb.mu.Unlock()
	mb.signal()
}

func (mb *mailbox) dropOldestEphemeralLocked() {
	if len(mb.ephemeralOrder) == 0 {
		return
	}
	key := mb.ephemeralOrder[0]
	mb.ephemeralOrder = mb.ephemeralOrder[1:]
	mb.bytes -= len(mb.ephemeral[key].data)
	delete(mb.ephemeral, key)
	mb.countDrop()
}

func (mb *mailbox) shedEphemeralLocked() {
	for len(mb.ephemeralOrder) > 0 && mb.bytes > maxPendingBytes {
		mb.dropOldestEphemeralLocked()
	}
}

// putOrdered appends a frame that must arrive in order. Overflow never
// drops silently: the pending ordered frames are cleared and the client
// is told to resync.
func (mb *mailbox) putOrdered(event, data string) {
	mb.mu.Lock()
	if mb.bytes+len(data) > maxPendingBytes {
		mb.shedEphemeralLocked()
	}
	if len(mb.ordered) >= maxOrdered || mb.bytes+len(data) > maxPendingBytes {
		for _, f := range mb.ordered {
			mb.bytes -= len(f.data)
		}
		mb.ordered = nil
		mb.resyncLocked()
		mb.mu.Unlock()
		mb.countDrop()
		mb.signal()
		return
	}
	mb.ordered = append(mb.ordered, eventFrame{event, data})
	mb.bytes += len(data)
	mb.mu.Unlock()
	mb.signal()
}

// flush asks the writer to send what is pending without waiting out the
// coalescing window.
func (mb *mailbox) flush() {
	mb.mu.Lock()
	mb.flushNow = true
	mb.mu.Unlock()
	mb.signal()
}

// delay is how long the writer waits before draining, zero to drain now.
func (mb *mailbox) delay() time.Duration {
	mb.mu.Lock()
	defer mb.mu.Unlock()
	if mb.flushNow {
		return 0
	}
	return mb.pace.wait(mb.now())
}

// drain takes every pending frame in send order: the live frame, island
// HTML in first-arrival order, ordered frames, then unexpired ephemerals.
func (mb *mailbox) drain() []eventFrame {
	mb.mu.Lock()
	defer mb.mu.Unlock()
	now := mb.now()
	out := make([]eventFrame, 0, 1+len(mb.islandOrder)+len(mb.ordered)+len(mb.ephemeralOrder))
	switch {
	case mb.resync:
		out = append(out, eventFrame{liveEvent, `{"r":1}`})
	case len(mb.stale) > 0:
		out = append(out, eventFrame{liveEvent, staleJSON(mb.stale)})
	}
	for _, id := range mb.islandOrder {
		out = append(out, eventFrame{islandEvent, islandJSON(id, mb.islands[id])})
	}
	out = append(out, mb.ordered...)
	for _, key := range mb.ephemeralOrder {
		f := mb.ephemeral[key]
		if now.Sub(f.at) < ephemeralTTL {
			out = append(out, f.eventFrame)
		}
	}
	bytes := mb.bytes
	mb.resync = false
	clear(mb.stale)
	clear(mb.islands)
	mb.islandOrder = mb.islandOrder[:0]
	mb.ordered = nil
	clear(mb.ephemeral)
	mb.ephemeralOrder = mb.ephemeralOrder[:0]
	mb.bytes = 0
	if len(out) > 0 {
		mb.pace.flushed(now, len(out), bytes)
	}
	mb.flushNow = false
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

// flushed sizes the next window: back to the minimum after an idle gap of
// twice the maximum, halved when frames came slower than the window,
// otherwise grown by half plus a step for coalesced frames and bytes.
func (p *pacer) flushed(now time.Time, frames, bytes int) {
	gap := now.Sub(p.last)
	switch {
	case p.last.IsZero() || gap >= 2*p.max:
		p.window = p.min
	case gap > p.window+p.window/2:
		p.window = max(p.min, p.window/2)
	default:
		step := p.window / 2
		if frames > 1 {
			step += flushGrowStep
		}
		step += time.Duration(bytes/flushGrowPerByte) * flushGrowStep
		p.window = min(p.max, p.window+step)
	}
	p.last = now
}
