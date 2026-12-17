package island

import (
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/liveseam"
)

// Bounds on what one connection's mailbox holds between flushes.
const (
	maxIslandSlots   = 64      // distinct island ids pending; a further id is dropped and counted
	maxPendingBytes  = 1 << 20 // island payload bytes pending
	maxLiveAddrs     = 256     // distinct channel addresses with live work pending
	maxLivePatches   = 64      // value patches pending across addresses
	maxLiveBytes     = 16 << 10
	maxCommitsPerKey = 8  // commit ids one address carries in a flush; past it none
	maxTagsPerKey    = 32 // record tags one address carries in a flush; past it the bump names none
	liveEvent        = "live"
	islandEvent      = "island"
	defaultFlushMin  = 25 * time.Millisecond // live/live-window-is-25-to-200ms
	defaultFlushMax  = 200 * time.Millisecond
	flushGrowPerKeys = 32 // each 32 addresses flushed adds flushGrowStep to the next window
	flushGrowStep    = 25 * time.Millisecond
)

type eventFrame struct {
	event, data string
}

// liveItem is the work pending for one address.
type liveItem struct {
	gen      uint64
	bumped   bool     // a plain bump is pending
	commits  []string // of the plain bumps; nil with commitsOver
	over     bool     // more commits than maxCommitsPerKey
	tags     []string
	unkeyed  bool // a plain bump named no record
	patches  []patchRef
	byteSize int
}

type patchRef struct {
	commit, prev, rev string
	raw               []byte
}

// liveCheck is a recheck the stream was asked for.
type liveCheck struct {
	all   bool
	addrs map[string]bool
	then  liveseam.Then
	tick  bool // only the periodic recheck asked
}

func (c *liveCheck) empty() bool {
	return !c.all && len(c.addrs) == 0 && c.then == liveseam.ThenNothing
}

func (c *liveCheck) covers(addr string) bool { return c.all || c.addrs[addr] }

// mailbox is one SSE connection's pending frames: island HTML keeps the
// latest per island id and goes out at once; live work keeps, per channel
// address, the bumps and value patches it owes and goes out on the
// adaptive window. The connection's writer drains it.
type mailbox struct {
	mu   sync.Mutex
	wake chan struct{} // capacity 1; the writer waits on it
	now  func() time.Time

	islands     map[string]string
	islandOrder []string
	bytes       int // pending island payload bytes

	gens      map[string]uint64 // the addresses the stream holds, at their membership generation
	items     map[string]*liveItem
	order     []string
	liveBytes int
	patches   int
	clears    []string
	reset     bool
	recheck   bool // a {"recheck":1} frame is owed
	want      liveCheck
	checking  *liveCheck // the check under way, nil when none
	deferred  *liveCheck // a reset check the join budget put off until the recheck timer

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
		gens:    make(map[string]uint64),
		items:   make(map[string]*liveItem),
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

// Join makes the mailbox accept work for each address at its generation.
func (mb *mailbox) Join(gens map[string]uint64) {
	mb.mu.Lock()
	for a, g := range gens {
		mb.gens[a] = g
	}
	mb.mu.Unlock()
}

// Bump queues b when its address is held at its generation.
func (mb *mailbox) Bump(b liveseam.Bump) {
	mb.mu.Lock()
	defer mb.signal()
	defer mb.mu.Unlock()
	if g, ok := mb.gens[b.Addr]; !ok || g != b.Gen || mb.reset {
		return
	}
	it := mb.items[b.Addr]
	if it == nil {
		if len(mb.items) >= maxLiveAddrs {
			mb.resetLocked()
			return
		}
		it = &liveItem{gen: b.Gen, byteSize: len(b.Addr) + 16}
		mb.items[b.Addr] = it
		mb.order = append(mb.order, b.Addr)
		mb.liveBytes += it.byteSize
	}
	grow := 0
	if b.Patch != nil {
		if mb.patches >= maxLivePatches {
			mb.resetLocked()
			return
		}
		mb.patches++
		it.patches = append(it.patches, patchRef{b.Commit, b.Prev, b.Rev, b.Patch})
		grow += len(b.Patch) + len(b.Commit) + len(b.Prev) + len(b.Rev) + 24
	} else {
		grow += it.bump(b)
	}
	it.byteSize += grow
	if mb.liveBytes += grow; mb.liveBytes > maxLiveBytes {
		mb.resetLocked()
		return
	}
	if b.Check {
		mb.wantLocked([]string{b.Addr}, liveseam.ThenNothing, false)
	}
}

// bump folds a plain bump into it and returns the bytes it added.
func (it *liveItem) bump(b liveseam.Bump) int {
	grow := 0
	it.bumped = true
	switch {
	case it.over:
	case b.Commit == "":
		it.over, it.commits = true, nil
	case !slices.Contains(it.commits, b.Commit):
		if len(it.commits) >= maxCommitsPerKey {
			it.over, it.commits = true, nil
		} else {
			it.commits = append(it.commits, b.Commit)
			grow += len(b.Commit) + 3
		}
	}
	switch {
	case it.unkeyed:
	case b.Tags == nil || len(it.tags)+len(b.Tags) > maxTagsPerKey:
		it.unkeyed, it.tags = true, nil
	default:
		for _, t := range b.Tags {
			if !slices.Contains(it.tags, t) {
				it.tags = append(it.tags, t)
				grow += len(t) + 3
			}
		}
	}
	return grow
}

// Clear forgets addrs, drops their work and owes a clear frame.
func (mb *mailbox) Clear(addrs []string) {
	if len(addrs) == 0 {
		return
	}
	mb.mu.Lock()
	for _, a := range addrs {
		if _, ok := mb.gens[a]; !ok {
			continue
		}
		delete(mb.gens, a)
		mb.dropItemLocked(a)
		mb.clears = append(mb.clears, a)
	}
	mb.mu.Unlock()
	mb.signal()
}

func (mb *mailbox) dropItemLocked(a string) {
	it := mb.items[a]
	if it == nil {
		return
	}
	mb.liveBytes -= it.byteSize
	mb.patches -= len(it.patches)
	delete(mb.items, a)
	mb.order = slices.DeleteFunc(mb.order, func(x string) bool { return x == a })
}

// Check asks for a recheck of addrs, nil meaning all, then a frame. A
// reset check spends the replica's join budget like the periodic one, so
// a gap that reaches every stream is staggered.
func (mb *mailbox) Check(addrs []string, then liveseam.Then) {
	mb.mu.Lock()
	tick := then == liveseam.ThenReset && (mb.want.empty() || mb.want.tick)
	if addrs == nil {
		mb.want.all = true
		mb.want.tick = false
	}
	mb.wantLocked(addrs, then, false)
	if tick {
		mb.want.tick = true
	}
	mb.mu.Unlock()
	mb.signal()
}

// tickCheck asks for the periodic recheck of every address, and takes
// back a reset check the join budget put off.
func (mb *mailbox) tickCheck() {
	mb.mu.Lock()
	if mb.want.empty() {
		mb.want.tick = true
	}
	mb.want.all = true
	if d := mb.deferred; d != nil {
		mb.deferred = nil
		if d.then > mb.want.then {
			mb.want.then = d.then
		}
	}
	mb.mu.Unlock()
	mb.signal()
}

func (mb *mailbox) wantLocked(addrs []string, then liveseam.Then, tick bool) {
	if len(addrs) > 0 {
		if mb.want.addrs == nil {
			mb.want.addrs = map[string]bool{}
		}
		for _, a := range addrs {
			mb.want.addrs[a] = true
		}
		mb.want.tick = mb.want.tick && tick
	}
	if then > mb.want.then {
		mb.want.then = then
	}
	if then != liveseam.ThenNothing {
		mb.want.tick = false
	}
}

// startCheck takes the check the stream owes, nil when none is owed or
// one is under way.
func (mb *mailbox) startCheck() *liveCheck {
	mb.mu.Lock()
	defer mb.mu.Unlock()
	if mb.checking != nil || mb.want.empty() {
		return nil
	}
	c := mb.want
	mb.want = liveCheck{}
	mb.checking = &c
	return &c
}

// checked ends the check under way: its addresses' work may go and the
// frame it owes is queued. A reset check the join budget put off (done
// false) keeps holding its work until the recheck timer takes it back.
func (mb *mailbox) checked(done bool) {
	mb.mu.Lock()
	if c := mb.checking; c != nil {
		switch {
		case !done && c.then == liveseam.ThenReset:
			mb.deferred = c
		case c.then == liveseam.ThenRecheck:
			mb.recheck = true
		case c.then == liveseam.ThenReset:
			mb.resetLocked()
		}
	}
	mb.checking = nil
	mb.mu.Unlock()
	mb.signal()
}

// Reset drops every queued item and owes one reset frame.
func (mb *mailbox) Reset() {
	mb.mu.Lock()
	mb.resetLocked()
	mb.mu.Unlock()
	mb.signal()
}

func (mb *mailbox) resetLocked() {
	mb.reset = true
	clear(mb.items)
	mb.order = mb.order[:0]
	mb.liveBytes, mb.patches = 0, 0
}

// held reports whether a's work waits for a check.
func (mb *mailbox) heldLocked(a string) bool {
	return mb.want.covers(a) || mb.checking != nil && mb.checking.covers(a) || mb.deferred != nil && mb.deferred.covers(a)
}

// delay is how long the writer waits before draining, zero to drain now:
// island HTML, clears, resets and recheck frames go at once, live bumps
// wait out the window.
func (mb *mailbox) delay() time.Duration {
	mb.mu.Lock()
	defer mb.mu.Unlock()
	if len(mb.islandOrder) > 0 || len(mb.clears) > 0 || mb.reset || mb.recheck {
		return 0
	}
	if !mb.readyLocked() {
		return time.Hour
	}
	return mb.pace.wait(mb.now())
}

// readyLocked reports whether some live work may go now.
func (mb *mailbox) readyLocked() bool {
	for _, a := range mb.order {
		if !mb.heldLocked(a) {
			return true
		}
	}
	return false
}

// drain takes every frame that may go, in send order: clears, then a
// reset or the batch of bumps, then a recheck, then island HTML in
// first-arrival order. Work for an address a check holds stays.
func (mb *mailbox) drain() []eventFrame {
	mb.mu.Lock()
	defer mb.mu.Unlock()
	now := mb.now()
	out := make([]eventFrame, 0, 3+len(mb.islandOrder))
	if len(mb.clears) > 0 {
		out = append(out, eventFrame{liveEvent, `{"clear":` + jsonStrings(mb.clears) + `}`})
		mb.clears = nil
	}
	switch {
	case mb.reset:
		out = append(out, eventFrame{liveEvent, `{"r":1}`})
		mb.pace.flushed(now, maxLiveAddrs)
		mb.reset = false
	default:
		if batch, n := mb.batchLocked(); n > 0 {
			out = append(out, eventFrame{liveEvent, batch})
			mb.pace.flushed(now, n)
		}
	}
	if mb.recheck {
		out = append(out, eventFrame{liveEvent, `{"recheck":1}`})
		mb.recheck = false
	}
	for _, id := range mb.islandOrder {
		out = append(out, eventFrame{islandEvent, islandJSON(id, mb.islands[id])})
	}
	clear(mb.islands)
	mb.islandOrder = mb.islandOrder[:0]
	mb.bytes = 0
	return out
}

// batchLocked writes the batch frame of every address whose work may go
// and removes that work.
func (mb *mailbox) batchLocked() (string, int) {
	var b strings.Builder
	n := 0
	kept := mb.order[:0]
	for _, a := range mb.order {
		it := mb.items[a]
		if it == nil {
			continue
		}
		if mb.heldLocked(a) || mb.gens[a] != it.gen {
			if mb.gens[a] == it.gen {
				kept = append(kept, a)
			} else {
				mb.dropItemLocked(a)
			}
			continue
		}
		if n == 0 {
			b.WriteString(`{"b":[`)
		}
		n++
		writeItem(&b, a, it, n > 1)
		mb.liveBytes -= it.byteSize
		mb.patches -= len(it.patches)
		delete(mb.items, a)
	}
	clear(mb.order[len(kept):])
	mb.order = kept
	if n == 0 {
		return "", 0
	}
	b.WriteString(`]}`)
	return b.String(), n
}

// writeItem writes one address's entries: the plain bump, then each
// value patch in the order it was sent.
func writeItem(b *strings.Builder, a string, it *liveItem, comma bool) {
	key := jsonQuote(a)
	if it.bumped || len(it.patches) == 0 {
		if comma {
			b.WriteByte(',')
		}
		comma = true
		b.WriteString(`{"k":` + key)
		writeCommits(b, it.commits, it.over)
		if !it.unkeyed {
			b.WriteString(`,"r":` + jsonStrings(it.tags))
		}
		b.WriteByte('}')
	}
	for _, p := range it.patches {
		if comma {
			b.WriteByte(',')
		}
		comma = true
		b.WriteString(`{"k":` + key)
		if p.commit != "" {
			b.WriteString(`,"x":` + jsonQuote(p.commit))
		}
		b.WriteString(`,"r":[],"pv":` + jsonQuote(p.prev) + `,"v":` + jsonQuote(p.rev) + `,"p":`)
		b.Write(p.raw)
		b.WriteByte('}')
	}
}

func writeCommits(b *strings.Builder, commits []string, over bool) {
	switch {
	case over || len(commits) == 0:
	case len(commits) == 1:
		b.WriteString(`,"x":` + jsonQuote(commits[0]))
	default:
		b.WriteString(`,"x":` + jsonStrings(commits))
	}
}

// jsonQuote is s as a JSON string. strconv.Quote is not: it writes
// invalid UTF-8 as \x escapes JSON has no reading for.
func jsonQuote(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}

func jsonStrings(s []string) string {
	var b strings.Builder
	b.WriteByte('[')
	for i, v := range s {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(jsonQuote(v))
	}
	b.WriteByte(']')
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

// flushed sizes the next window after a live frame carrying keys
// addresses: back to the minimum after an idle gap of twice the maximum,
// halved when frames came slower than the window, otherwise grown by
// half plus a step per batch of coalesced addresses.
func (p *pacer) flushed(now time.Time, keys int) {
	gap := now.Sub(p.last)
	switch {
	case p.last.IsZero() || gap >= 2*p.max:
		p.window = p.min
	case gap > p.window+p.window/2:
		p.window = max(p.min, p.window/2)
	default:
		step := p.window/2 + time.Duration(keys/flushGrowPerKeys)*flushGrowStep
		p.window = min(p.max, p.window+step)
	}
	p.last = now
}
