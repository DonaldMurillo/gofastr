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

// tier is where queued work stands with the stream's checks. An address
// queues at most one item per tier, in this order, so the work a check
// reviewed goes out when it ends while work that came during it waits
// for the next check.
type tier uint8

const (
	tierFree   tier = iota // waits only for the window
	tierReview             // the running check reviews it
	tierWait               // waits for a check that has not started
)

// liveItem is the work pending for one address in one tier.
type liveItem struct {
	gen      uint64
	tier     tier
	bumped   bool     // a plain bump is pending
	commits  []string // of the plain bumps; nil with commitsOver
	over     bool     // more commits than maxCommitsPerKey
	tags     []string
	unkeyed  bool // a plain bump named no record
	quiet    bool // every plain bump stands for a value patch a put-off check held back
	patches  []patchRef
	byteSize int
}

type patchRef struct {
	commit, prev, rev string
	raw               []byte
}

// liveCheck is a recheck the stream was asked for.
type liveCheck struct {
	all      bool
	addrs    map[string]bool
	then     liveseam.Then // the strongest frame asked for
	recheck  bool          // a recheck frame was asked for, even if a reset was too
	tick     bool          // only the periodic recheck or a reset asked: it spends the join budget
	periodic bool          // it is the periodic check, whose end schedules the next
	gated    bool          // a reset the budget put off sent its frame; work of its addresses goes ahead of this check (aheadOf)
}

func (c *liveCheck) empty() bool {
	return !c.all && len(c.addrs) == 0 && c.then == liveseam.ThenNothing
}

func (c *liveCheck) covers(addr string) bool { return c.all || c.addrs[addr] }

// merge adds what o asks for to c, all but tick.
func (c *liveCheck) merge(o *liveCheck) {
	c.all = c.all || o.all
	for a := range o.addrs {
		if c.addrs == nil {
			c.addrs = map[string]bool{}
		}
		c.addrs[a] = true
	}
	c.then = max(c.then, o.then)
	c.recheck = c.recheck || o.recheck
	c.periodic = c.periodic || o.periodic
	c.gated = c.gated || o.gated
}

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

	gens      map[string]uint64      // the addresses the stream holds, at their membership generation
	items     map[string][]*liveItem // per address, one item per tier in tier order; never empty
	order     []string
	liveBytes int
	patches   int
	clears    []string
	reset     bool
	recheck   bool // a {"recheck":1} frame is owed
	want      liveCheck
	checking  *liveCheck // the check under way, nil when none
	deferred  *liveCheck // a check the join budget put off until the retry timer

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
		items:   make(map[string][]*liveItem),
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
	t, ahead := mb.arrivalTierLocked(b)
	quiet := false
	if ahead {
		b, quiet = aheadOf(b)
	}
	it := mb.itemLocked(b, t)
	if it == nil {
		mb.resetLocked()
		return
	}
	grow := 0
	if quiet {
		grow += it.quietBump(b)
	} else if b.Patch != nil {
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

// itemHeader is the bytes an item of addr counts before any work.
func itemHeader(addr string) int { return len(addr) + 16 }

// itemLocked is the item b's work in tier t joins: free work joins the
// address's free item, other work its newest item when that is in t or
// a later tier, else a new item goes in tier order; nil when b would be
// past maxLiveAddrs. Work of an older generation is dropped.
func (mb *mailbox) itemLocked(b liveseam.Bump, t tier) *liveItem {
	q := mb.items[b.Addr]
	if len(q) > 0 && q[0].gen != b.Gen {
		mb.dropItemLocked(b.Addr)
		q = nil
	}
	n := len(q)
	switch {
	case n > 0 && t == tierFree && q[0].tier == tierFree:
		return q[0]
	case n > 0 && t != tierFree && q[n-1].tier >= t:
		return q[n-1]
	case n == 0 && len(mb.items) >= maxLiveAddrs:
		return nil
	case n == 0:
		mb.order = append(mb.order, b.Addr)
	}
	it := &liveItem{gen: b.Gen, tier: t, byteSize: itemHeader(b.Addr)}
	if t == tierFree {
		mb.items[b.Addr] = append([]*liveItem{it}, q...)
	} else {
		mb.items[b.Addr] = append(q, it)
	}
	mb.liveBytes += it.byteSize
	return it
}

// arrivalTierLocked is the tier new work for b's address lands in: wait
// when a check that has not started must see it first, review when the
// running check covers the address, else free. Where only a reset check
// the budget put off covers the address, the work goes ahead, free (see
// aheadOf).
func (mb *mailbox) arrivalTierLocked(b liveseam.Bump) (t tier, ahead bool) {
	a := b.Addr
	switch {
	case b.Check:
		return tierWait, false
	case mb.gatedLocked(a):
		return tierFree, true
	case mb.want.covers(a):
		return tierWait, false
	case mb.checking != nil && mb.checking.covers(a):
		return tierReview, false
	}
	return tierFree, false
}

// gatedLocked reports whether a's only checks are a reset check the
// budget put off, waiting for its retry, asked for again or running
// again, with at most the periodic check merged in: no explicit check
// covers a.
func (mb *mailbox) gatedLocked(a string) bool {
	gated := false
	for _, c := range []*liveCheck{&mb.want, mb.checking} {
		if c != nil && c.covers(a) {
			if !c.gated || !c.tick {
				return false
			}
			gated = true
		}
	}
	d := mb.deferred
	return gated || d != nil && d.gated && d.covers(a)
}

// aheadOf is b as it goes ahead of a put-off check: a plain bump names
// no record, and a value patch becomes a quiet bump that carries none of
// its data and names no record, so the page reads the value again
// through the sync, whose joins gate it, and counts no bump.
func aheadOf(b liveseam.Bump) (_ liveseam.Bump, quiet bool) {
	if b.Patch == nil {
		b.Tags = nil
		return b, false
	}
	return liveseam.Bump{Addr: b.Addr, Gen: b.Gen, Commit: b.Commit, Tags: []string{}}, true
}

// quietBump folds the quiet bump of b into it and returns the bytes it
// added. The entry stays quiet only while every bump in it is.
func (it *liveItem) quietBump(b liveseam.Bump) int {
	quiet := !it.bumped || it.quiet
	grow := it.bump(b)
	it.quiet = quiet
	return grow
}

// bump folds a plain bump into it and returns the bytes it added.
func (it *liveItem) bump(b liveseam.Bump) int {
	it.bumped, it.quiet = true, false
	grow := 0
	if b.Commit == "" {
		it.over, it.commits = true, nil
	} else {
		grow += it.addCommit(b.Commit)
	}
	if b.Tags == nil {
		it.unkeyed, it.tags = true, nil
	} else {
		grow += it.addTags(b.Tags)
	}
	return grow
}

// addCommit names commit unless the item names none, and past
// maxCommitsPerKey makes it name none. It returns the bytes it added.
func (it *liveItem) addCommit(commit string) int {
	switch {
	case it.over || slices.Contains(it.commits, commit):
		return 0
	case len(it.commits) >= maxCommitsPerKey:
		it.over, it.commits = true, nil
		return 0
	}
	it.commits = append(it.commits, commit)
	return len(commit) + 3
}

// addTags names tags unless the item names no record, and past
// maxTagsPerKey makes it name none. It returns the bytes it added.
func (it *liveItem) addTags(tags []string) int {
	if it.unkeyed {
		return 0
	}
	if len(it.tags)+len(tags) > maxTagsPerKey {
		it.unkeyed, it.tags = true, nil
		return 0
	}
	grow := 0
	for _, t := range tags {
		if !slices.Contains(it.tags, t) {
			it.tags = append(it.tags, t)
			grow += len(t) + 3
		}
	}
	return grow
}

// absorb folds o, which came after it, into it.
func (it *liveItem) absorb(o *liveItem) {
	it.patches = append(it.patches, o.patches...)
	switch {
	case !o.bumped:
	case !it.bumped:
		it.bumped, it.commits, it.over, it.tags, it.unkeyed, it.quiet = true, o.commits, o.over, o.tags, o.unkeyed, o.quiet
	default:
		it.quiet = it.quiet && o.quiet
		for _, c := range o.commits {
			it.addCommit(c)
		}
		if o.over {
			it.over, it.commits = true, nil
		}
		if o.unkeyed {
			it.unkeyed, it.tags = true, nil
		} else {
			it.addTags(o.tags)
		}
	}
}

// moveLocked moves the items of every address covers names to the tier
// move gives, merging neighbours that end in one tier. move must keep
// the tier order.
func (mb *mailbox) moveLocked(covers func(string) bool, move func(tier) tier) {
	for a, q := range mb.items {
		if !covers(a) {
			continue
		}
		for _, it := range q {
			it.tier = move(it.tier)
		}
		mb.items[a] = mb.settledLocked(a, q)
	}
}

// settledLocked merges each item of a's queue q into the one before it
// when both are in one tier.
func (mb *mailbox) settledLocked(a string, q []*liveItem) []*liveItem {
	out := q[:1]
	for _, it := range q[1:] {
		last := out[len(out)-1]
		if last.tier != it.tier {
			out = append(out, it)
			continue
		}
		last.absorb(it)
		last.byteSize += it.byteSize - itemHeader(a)
		mb.liveBytes -= itemHeader(a)
	}
	clear(q[len(out):])
	return out
}

func toWait(tier) tier { return tierWait }

func reviewWaiting(t tier) tier {
	if t == tierWait {
		return tierReview
	}
	return t
}

func freeReviewed(t tier) tier {
	if t == tierReview {
		return tierFree
	}
	return t
}

func holdReviewed(t tier) tier {
	if t == tierReview {
		return tierWait
	}
	return t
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
	if _, ok := mb.items[a]; !ok {
		return
	}
	mb.forgetLocked(a)
	mb.order = slices.DeleteFunc(mb.order, func(x string) bool { return x == a })
}

// forgetLocked drops a's queued work but leaves mb.order to the caller.
func (mb *mailbox) forgetLocked(a string) {
	for _, it := range mb.items[a] {
		mb.liveBytes -= it.byteSize
		mb.patches -= len(it.patches)
	}
	delete(mb.items, a)
}

// Check asks for a recheck of addrs, nil meaning all, then a frame. A
// reset check spends the replica's join budget like the periodic one, so
// a gap that reaches every stream is staggered. It is an explicit check,
// such as a revocation: work of those addresses a check already reviewed
// waits for it again.
func (mb *mailbox) Check(addrs []string, then liveseam.Then) {
	mb.mu.Lock()
	tick := then == liveseam.ThenReset && (mb.want.empty() || mb.want.tick)
	covers := func(a string) bool { return slices.Contains(addrs, a) }
	if addrs == nil {
		mb.want.all = true
		mb.want.tick = false
		covers = func(string) bool { return true }
	}
	mb.wantLocked(addrs, then, false)
	if tick {
		mb.want.tick = true
	}
	mb.moveLocked(covers, toWait)
	mb.mu.Unlock()
	mb.signal()
}

// tickCheck asks for the periodic recheck of every address, and takes
// back a check the join budget put off.
func (mb *mailbox) tickCheck() { mb.fullCheck(true) }

// retryCheck takes back a check the join budget put off, to spend the
// budget again.
func (mb *mailbox) retryCheck() { mb.fullCheck(false) }

func (mb *mailbox) fullCheck(periodic bool) {
	mb.mu.Lock()
	if d := mb.deferred; periodic || d != nil {
		if mb.want.empty() {
			mb.want.tick = true
		}
		mb.want.all = true
		mb.want.periodic = mb.want.periodic || periodic
		if d != nil {
			mb.deferred = nil
			mb.want.merge(d)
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
	if then == liveseam.ThenRecheck {
		mb.want.recheck = true
	}
	if then != liveseam.ThenNothing {
		mb.want.tick = false
	}
}

// startCheck takes the check the stream owes, nil when none is owed or
// one is under way. The work waiting on the addresses it covers is what
// it reviews; work that comes while it runs waits for the next check.
func (mb *mailbox) startCheck() *liveCheck {
	mb.mu.Lock()
	defer mb.mu.Unlock()
	if mb.checking != nil || mb.want.empty() {
		return nil
	}
	c := mb.want
	mb.want = liveCheck{}
	mb.checking = &c
	mb.moveLocked(c.covers, reviewWaiting)
	return &c
}

// checked ends the check under way: the work it reviewed may go and the
// frames it owes are queued. It reports whether it was the periodic
// check, done, so the next one is due, and whether the join budget put
// it off (done false), so it runs again after the short wait. A reset
// check put off sends its reset frame now; until the check runs, the
// work of its addresses goes ahead of it (aheadOf).
func (mb *mailbox) checked(done bool) (periodic, putOff bool) {
	mb.mu.Lock()
	if c := mb.checking; c != nil {
		mb.checking = nil
		periodic, putOff = mb.endCheckLocked(c, done)
	}
	mb.mu.Unlock()
	mb.signal()
	return periodic, putOff
}

func (mb *mailbox) endCheckLocked(c *liveCheck, done bool) (periodic, putOff bool) {
	if !done {
		mb.putOffLocked(c)
		return false, true
	}
	mb.moveLocked(c.covers, freeReviewed)
	if c.recheck {
		mb.recheck = true
	}
	if c.then == liveseam.ThenReset {
		mb.resetLocked()
	}
	return c.periodic, false
}

// putOffLocked keeps c, which the join budget put off, for the retry. A
// reset c owes its frame now, and the page rereads through the sync,
// whose joins gate what it returns; the retry then owes no second reset.
// Until a check of c's addresses runs, their work goes ahead (aheadOf).
func (mb *mailbox) putOffLocked(c *liveCheck) {
	if mb.deferred == nil {
		mb.deferred = &liveCheck{}
	}
	d := mb.deferred
	d.merge(c)
	switch {
	case c.then == liveseam.ThenReset:
		d.then, d.gated = liveseam.ThenNothing, true
		if d.recheck {
			d.then = liveseam.ThenRecheck
		}
		mb.resetLocked()
	case c.gated:
		mb.moveLocked(c.covers, holdReviewed)
	default:
		mb.moveLocked(c.covers, freeReviewed)
	}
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
		if q := mb.items[a]; len(q) > 0 && q[0].tier == tierFree {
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
		it, stays := mb.takeFreeLocked(a)
		if stays {
			kept = append(kept, a)
		}
		if it == nil {
			continue
		}
		if n == 0 {
			b.WriteString(`{"b":[`)
		}
		n++
		writeItem(&b, a, it, n > 1)
	}
	clear(mb.order[len(kept):])
	mb.order = kept
	if n == 0 {
		return "", 0
	}
	b.WriteString(`]}`)
	return b.String(), n
}

// takeFreeLocked removes and returns a's free item, nil when it has none,
// and reports whether a still has work queued. Work of a generation the
// stream moved past is dropped. It leaves mb.order to the caller.
func (mb *mailbox) takeFreeLocked(a string) (*liveItem, bool) {
	q := mb.items[a]
	switch {
	case len(q) == 0:
		return nil, false
	case q[0].gen != mb.gens[a]:
		mb.forgetLocked(a)
		return nil, false
	case q[0].tier != tierFree:
		return nil, true
	}
	it := q[0]
	mb.liveBytes -= it.byteSize
	mb.patches -= len(it.patches)
	if len(q) == 1 {
		delete(mb.items, a)
		return it, false
	}
	mb.items[a] = q[1:]
	return it, true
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
		if it.quiet {
			b.WriteString(`,"q":1`)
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
