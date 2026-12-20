package island

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/liveseam"
)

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

type tier uint8

const (
	tierFree   tier = iota // waits only for the window
	tierReview             // the running check reviews it
	tierWait               // waits for a check that has not started
)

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

type liveCheck struct {
	all      bool
	addrs    map[string]bool
	then     liveseam.Then // the strongest frame asked for
	recheck  bool          // a recheck frame was asked for, even if a reset was too
	tick     bool          // only the periodic recheck or a reset asked: it spends the join budget
	periodic bool          // it is the periodic check, whose end schedules the next
	gated    bool          // a reset the budget put off sent its frame; work of its addresses goes ahead of this check (aheadOf)
	retry    bool          // its answer settles held stale work
	backoff  uint8         // number of consecutive explicit retries that failed, capped at four
}

func (c *liveCheck) empty() bool {
	return !c.all && len(c.addrs) == 0 && c.then == liveseam.ThenNothing
}

func (c *liveCheck) covers(addr string) bool { return c.all || c.addrs[addr] }

// A deferred check keeps its own budget class until it runs. A ready
// check waits for the current check to finish, without joining its work.
type deferredCheck struct {
	liveCheck
	ready bool
}

func (d *deferredCheck) take() liveCheck {
	c := d.liveCheck
	*d = deferredCheck{}
	return c
}

// merge combines coverage within one budget class. The original check
// already sent any requested reset and recheck frames.
func (c *liveCheck) merge(o *liveCheck) {
	c.all = c.all || o.all
	for a := range o.addrs {
		if c.addrs == nil {
			c.addrs = map[string]bool{}
		}
		c.addrs[a] = true
	}
	c.tick = o.tick
	c.backoff = max(c.backoff, o.backoff)
	c.periodic = c.periodic || o.periodic
	c.gated = c.gated || o.gated
	c.retry = c.retry || o.retry
}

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
	// stale holds the addresses whose work waits for a check that got no
	// answer; staleOwed and freshOwed are the {"stale":[...]} and
	// {"fresh":1} frames owed.
	stale     map[string]bool
	staleOwed bool
	freshOwed bool
	want      liveCheck
	checking  *liveCheck    // the check under way, nil when none
	explicit  deferredCheck // unanswered explicit checks
	budget    deferredCheck // periodic checks and put-off resets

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

func (mb *mailbox) Join(gens map[string]uint64) {
	mb.mu.Lock()
	for a, g := range gens {
		mb.gens[a] = g
	}
	mb.mu.Unlock()
}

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

func itemHeader(addr string) int { return len(addr) + 16 }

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

func (mb *mailbox) arrivalTierLocked(b liveseam.Bump) (t tier, ahead bool) {
	a := b.Addr
	switch {
	case b.Check:
		return tierWait, false
	case mb.gatedLocked(a):
		return tierFree, true
	case mb.want.covers(a), mb.explicit.ready && mb.explicit.covers(a), mb.budget.ready && mb.budget.covers(a):
		return tierWait, false
	case mb.checking != nil && mb.checking.covers(a):
		return tierReview, false
	case mb.stale[a]:
		// An explicit check of a got no answer: until one does, its later
		// work goes out naming no record and carrying no patch data.
		return tierFree, true
	}
	return tierFree, false
}

func (mb *mailbox) gatedLocked(a string) bool {
	if mb.explicit.ready && mb.explicit.covers(a) {
		return false
	}
	gated := false
	for _, c := range []*liveCheck{&mb.want, mb.checking} {
		if c != nil && c.covers(a) {
			if !c.gated || !c.tick {
				return false
			}
			gated = true
		}
	}
	return gated || mb.budget.gated && mb.budget.covers(a) || mb.explicit.gated && mb.explicit.covers(a)
}

func aheadOf(b liveseam.Bump) (_ liveseam.Bump, quiet bool) {
	if b.Patch == nil {
		b.Tags = nil
		return b, false
	}
	return liveseam.Bump{Addr: b.Addr, Gen: b.Gen, Commit: b.Commit, Tags: []string{}}, true
}

func (it *liveItem) quietBump(b liveseam.Bump) int {
	quiet := !it.bumped || it.quiet
	grow := it.bump(b)
	it.quiet = quiet
	return grow
}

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

// move must keep the tier order.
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
		if mb.stale[a] {
			delete(mb.stale, a)
			mb.freshOwed = mb.freshOwed || len(mb.stale) == 0
		}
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

func (mb *mailbox) tickCheck() {
	mb.mu.Lock()
	mb.budget.all, mb.budget.tick = true, true
	mb.budget.periodic, mb.budget.ready = true, true
	mb.mu.Unlock()
	mb.signal()
}

func (mb *mailbox) retryCheck() { mb.resume(&mb.explicit) }

func (mb *mailbox) retryBudget() { mb.resume(&mb.budget) }

func (mb *mailbox) resume(d *deferredCheck) {
	mb.mu.Lock()
	d.ready = !d.empty()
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

func (mb *mailbox) startCheck() *liveCheck {
	mb.mu.Lock()
	defer mb.mu.Unlock()
	if mb.checking != nil {
		return nil
	}
	var c liveCheck
	switch {
	case mb.explicit.ready:
		c = mb.explicit.take()
	case mb.budget.ready:
		c = mb.budget.take()
	case !mb.want.empty():
		c, mb.want = mb.want, liveCheck{}
	default:
		return nil
	}
	mb.checking = &c
	// An older retry cannot release work awaiting a newer explicit check.
	mb.moveLocked(func(a string) bool { return c.covers(a) && !mb.want.covers(a) }, reviewWaiting)
	return &c
}

func (mb *mailbox) checked(done bool) (periodic bool, arm *liveCheck) {
	mb.mu.Lock()
	if c := mb.checking; c != nil {
		mb.checking = nil
		mb.recheck = mb.recheck || c.recheck
		if done {
			mb.answeredLocked(c)
			periodic = c.periodic
		} else if mb.putOffLocked(c) {
			arm = c
		}
	}
	mb.mu.Unlock()
	mb.signal()
	return periodic, arm
}

func (mb *mailbox) answeredLocked(c *liveCheck) {
	mb.moveLocked(c.covers, freeReviewed)
	if len(mb.stale) > 0 {
		maps.DeleteFunc(mb.stale, func(a string, _ bool) bool {
			return c.covers(a) && !mb.waitingForAnswerLocked(a)
		})
		mb.freshOwed = len(mb.stale) == 0
	}
	if c.then == liveseam.ThenReset {
		mb.resetLocked()
	}
}

func (mb *mailbox) waitingForAnswerLocked(a string) bool {
	return !mb.want.tick && mb.want.covers(a) ||
		mb.explicit.retry && mb.explicit.covers(a) ||
		mb.budget.retry && mb.budget.covers(a)
}

// A new address can bring a backed-off retry forward. Another failure
// for an address already waiting keeps the original backoff.
func (mb *mailbox) needsTimerLocked(d *deferredCheck, c *liveCheck) bool {
	if d.empty() {
		return true
	}
	if d.ready || d.all || d.backoff <= c.backoff {
		return false
	}
	for a := range mb.gens {
		if c.covers(a) && !d.covers(a) {
			return true
		}
	}
	return false
}

func (mb *mailbox) putOffLocked(c *liveCheck) bool {
	d := &mb.explicit
	if c.tick {
		d = &mb.budget
	} else if c.retry {
		c.backoff = min(c.backoff+1, 4)
	}
	arm := mb.needsTimerLocked(d, c)
	d.merge(c)
	switch {
	case c.then == liveseam.ThenReset:
		d.gated = true
		mb.resetLocked()
	case c.gated || !c.tick:
		mb.moveLocked(c.covers, holdReviewed)
		mb.markStaleLocked(c)
		d.retry = true
	default:
		mb.moveLocked(func(a string) bool { return c.covers(a) && mb.stale[a] }, holdReviewed)
		mb.moveLocked(c.covers, freeReviewed)
	}
	return arm
}

// markStaleLocked records that the work c reviewed waits for an answer,
// so the page learns which addresses it shows may be out of date.
func (mb *mailbox) markStaleLocked(c *liveCheck) {
	if mb.stale == nil {
		mb.stale = map[string]bool{}
	}
	for a := range mb.gens {
		if c.covers(a) && !mb.stale[a] {
			mb.stale[a], mb.staleOwed = true, true
		}
	}
}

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

func (mb *mailbox) delay() time.Duration {
	mb.mu.Lock()
	defer mb.mu.Unlock()
	if len(mb.islandOrder) > 0 || len(mb.clears) > 0 || mb.reset || mb.recheck || mb.staleOwed || mb.freshOwed {
		return 0
	}
	if !mb.readyLocked() {
		return time.Hour
	}
	return mb.pace.wait(mb.now())
}

func (mb *mailbox) readyLocked() bool {
	for _, a := range mb.order {
		if q := mb.items[a]; len(q) > 0 && q[0].tier == tierFree {
			return true
		}
	}
	return false
}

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
	out = mb.staleFrameLocked(out)
	for _, id := range mb.islandOrder {
		out = append(out, eventFrame{islandEvent, islandJSON(id, mb.islands[id])})
	}
	clear(mb.islands)
	mb.islandOrder = mb.islandOrder[:0]
	mb.bytes = 0
	return out
}

// staleFrameLocked appends the owed stale or fresh frame: stale names
// every address still waiting, and fresh goes out only once none is.
func (mb *mailbox) staleFrameLocked(out []eventFrame) []eventFrame {
	switch {
	case len(mb.stale) > 0 && mb.staleOwed:
		out = append(out, eventFrame{liveEvent, `{"stale":` + jsonStrings(slices.Sorted(maps.Keys(mb.stale))) + `}`})
	case len(mb.stale) == 0 && mb.freshOwed:
		out = append(out, eventFrame{liveEvent, `{"fresh":1}`})
	}
	mb.staleOwed, mb.freshOwed = false, false
	return out
}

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

// takeFreeLocked leaves mb.order to the caller.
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

// strconv.Quote would write invalid UTF-8 as \x escapes JSON cannot read.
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
