package load

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/wire"
)

// The headless copy of the browser's live data client (core-ui/live/live.js
// and liveregion.js), for SUTs whose screens are live regions. It keeps the
// rules that decide what a tab ends up showing:
//
//   - the stream joins the channel addresses the page follows
//     (data-cui-live-ch), at most liveJoinMax of them in liveJoinBytes;
//   - its ready frame, a rejoin's beside a running stream included,
//     reconciles every region, empties what follows a refused address at
//     once, and drops the answer of a sync read before it; a rejoin's first
//     live frame retires the old stream;
//   - a batch frame {"b":[...]} marks the regions following each address,
//     a row region only when the entry's record tags name it, and each
//     effect of a commit (its bump of one address, or its patch to one
//     revision) applies once, on the stream or in a write's receipt;
//   - a clear frame empties the regions following its addresses at once,
//     and a sync in flight when it came puts nothing back in them;
//   - {"r":1}, a skipped event id or a recheck rereads every region and
//     joins the refused addresses again on a new stream;
//   - one sync is in flight at a time, the next waits liveWindow after the
//     last one ended, and bumps that land meanwhile ride the next sync;
//   - regions of one name and params go in a sync once, the content tag
//     left out when they show different content, and the answer reaches
//     each region with the descriptor sent; a copy signed apart goes in
//     a later sync;
//   - a 5xx or 429 retries with a backoff from 250 ms to 10 s, the failed
//     regions after the rest; a 413 or 503 sends half as many regions,
//     or, with one region and records, the two apart.
//
// It sends the CSRF header when the page carries a csrf-token meta, and
// the page's addresses in X-Gofastr-Live-Want on every write, as the
// browser does. What it leaves out is what a headless tab has no use for:
// focus, deferring a swap while an edit is open, and the byte budget,
// which one region per screen never approaches.
const (
	liveWindow    = 100 * time.Millisecond // WIN in live.js
	liveMaxSubs   = 256                    // MAX in live.js and the server's bound
	liveJoinMax   = 64                     // JN in live.js
	liveJoinBytes = 4096                   // JB in live.js
	liveSeenMax   = 1024                   // XS in live.js
	liveSeenFor   = 60 * time.Second       // XT in live.js
	liveRetryMax  = 10 * time.Second
	flightGap     = 20 * time.Millisecond

	liveWantHeader    = "X-Gofastr-Live-Want"
	liveChangesHeader = "X-Gofastr-Live-Changes"
)

var (
	liveRegionRe = regexp.MustCompile(`<div [^>]*data-cui-live="[^"]*"[^>]*>`)
	liveAttrRe   = regexp.MustCompile(`data-cui-live(-tag|-ch|-rt)?="([^"]*)"`)
	liveChRe     = regexp.MustCompile(`data-cui-live-ch="([^"]*)"`)
	csrfMeta     = regexp.MustCompile(`<meta name="csrf-token" content="([^"]+)"`)
)

// liveRegion is one [data-cui-live] element of the page. A child sits
// inside the screen's region (a row region), and issue is the row it
// shows.
type liveRegion struct {
	desc, tag string
	chs       []string // the addresses it follows
	rt        string   // the record tag of the one record it shows, if any
	child     bool
	issue     int
}

func (r *liveRegion) follows(a string) bool { return slices.Contains(r.chs, a) }

// liveState is a client's live data state, guarded by client.mu.
type liveState struct {
	on      bool
	csrf    string
	regions []*liveRegion
	// addrs are the addresses the page itself names outside its regions
	// (a feed, a field), in page order.
	addrs []string
	// ready: a stream was admitted and syncs may run. pj: what the newest
	// stream asked to join; denied: refused or cleared. gen counts the
	// streams admitted.
	ready     bool
	pj        []string
	denied    map[string]bool
	gen       int
	rejoining bool
	last      uint64 // last SSE event id of the current stream
	// cg counts clears; cut is the clear count at which each address was
	// last cleared, so an answer sent before it applies nothing there.
	cg         int
	cut        map[string]int
	seen       map[string]time.Time // commit ids applied, for liveSeenFor
	seenOrder  []string
	dirty      map[*liveRegion]bool
	all, need  bool
	busy       bool
	end        time.Time
	retry      time.Duration
	lim        int
	wake       chan struct{}
	started    bool
	docNoticed int
	recs       map[string]*liveRec
	options    []liveOption
	docDue     bool // a newer revision arrived; the snapshot is read after the sync
	// marks are when bumps and resyncs arrived, to split time to visible
	// into its parts.
	marks []time.Time
	gap   time.Duration // the wait after a sync; 0 is liveWindow
	// rule replaces the fixed gap: "adaptive" waits as long as the last
	// sync took, at most liveWindow; "flight" waits flightGap, or
	// liveWindow when a bump arrived while the last sync was in flight.
	rule             string
	took             time.Duration
	flight, inFlight bool
	// shows records each sync answer that showed rows: when it was sent
	// and when it arrived, for the revocation check.
	shows []show
	syncs []span
	// later holds the regions whose sync failed, which the next sync
	// reads after the rest. solo, once a sync of one region and records
	// failed, sends regions (odd) and records (even) in turn until the
	// next stream.
	later map[*liveRegion]bool
	solo  int
}

type show struct {
	sent, at time.Time
	rows     int
}

// parseRegions reads the live regions of markup in page order. On a page
// the first is the screen's region and the rest sit inside it (the SUT
// nests only row regions); in a region's content every one is a child.
func parseRegions(markup string, page bool) []*liveRegion {
	var out []*liveRegion
	at := liveRegionRe.FindAllStringIndex(markup, -1)
	for i, span := range at {
		r := &liveRegion{child: !page || i > 0}
		regionAttrs(r, markup[span[0]:span[1]])
		if r.child {
			end := len(markup)
			if i+1 < len(at) {
				end = at[i+1][0]
			}
			if rows := wire.Elements(markup[span[1]:end], "issue"); len(rows) > 0 {
				r.issue = wire.Int(rows[0], "issue")
			}
		}
		out = append(out, r)
	}
	return out
}

// regionAttrs reads a region wrapper's descriptor, content tag, addresses
// and record tag.
func regionAttrs(r *liveRegion, tag string) {
	for _, m := range liveAttrRe.FindAllStringSubmatch(tag, -1) {
		v := html.UnescapeString(m[2])
		switch m[1] {
		case "":
			r.desc = v
		case "-tag":
			r.tag = v
		case "-ch":
			r.chs = strings.Fields(v)
		case "-rt":
			r.rt = v
		}
	}
}

// pageAddrs lists every address markup names, in order, each once.
func pageAddrs(markup string) []string {
	var out []string
	for _, m := range liveChRe.FindAllStringSubmatch(markup, -1) {
		for _, a := range strings.Fields(html.UnescapeString(m[1])) {
			if !slices.Contains(out, a) {
				out = append(out, a)
			}
		}
	}
	return out
}

// here is every address the page follows, in page order. Called with
// c.mu held.
func (l *liveState) here() []string {
	out := slices.Clone(l.addrs)
	for _, r := range l.regions {
		for _, a := range r.chs {
			if !slices.Contains(out, a) {
				out = append(out, a)
			}
		}
	}
	return out
}

// encodeJoin is the j parameter for addrs: base64url of their JSON array.
func encodeJoin(addrs []string) string {
	b, _ := json.Marshal(addrs)
	return base64.RawURLEncoding.EncodeToString(b)
}

// fitJoin keeps the first liveJoinMax addresses whose encoding fits
// liveJoinBytes, and returns them with their encoding.
func fitJoin(addrs []string) ([]string, string) {
	var j []string
	enc := ""
	for _, a := range addrs[:min(len(addrs), liveJoinMax)] {
		t := encodeJoin(append(slices.Clone(j), a))
		if len(t) > liveJoinBytes {
			break
		}
		j, enc = append(j, a), t
	}
	return j, enc
}

// joinParam is the query a new stream adds to the bus URL, and notes what
// it asks for. Called with c.mu held.
func (c *client) joinParam() string {
	l := &c.live
	j, enc := fitJoin(l.here())
	l.pj = j
	if enc == "" {
		return ""
	}
	return "&j=" + enc
}

// livePage takes the regions of a freshly read page. Called with c.mu held.
func (c *client) livePage(page string) {
	regions := parseRegions(page, true)
	l := &c.live
	c.liveFields(page)
	l.on = l.on || len(regions) > 0 || len(l.recs) > 0
	if !l.on {
		return
	}
	if l.dirty == nil {
		l.dirty, l.denied, l.cut, l.lim = map[*liveRegion]bool{}, map[string]bool{}, map[string]int{}, liveMaxSubs
		l.later = map[*liveRegion]bool{}
	}
	if m := csrfMeta.FindStringSubmatch(page); m != nil {
		l.csrf = html.UnescapeString(m[1])
	}
	clear(l.dirty)
	clear(l.later)
	l.regions, l.addrs = regions, pageAddrs(page)
	c.setChangeLocked()
}

// setChangeLocked rejoins when the page follows an address the stream
// did not ask for. A set that only shrank keeps its stream, as live.js's
// does until the 2 s timer, which a headless tab never needs.
func (c *client) setChangeLocked() {
	l := &c.live
	if !l.ready {
		return
	}
	want, _ := fitJoin(l.here())
	for _, a := range want {
		if !slices.Contains(l.pj, a) {
			c.rejoinLocked()
			return
		}
	}
}

// liveFrame handles one live event of stream gen with SSE id id. Called
// from the stream reader.
func (c *client) liveFrame(ctx context.Context, data string, id uint64, gen int) {
	var m struct {
		Ready   int         `json:"ready"`
		Denied  []string    `json:"denied"`
		B       []liveEntry `json:"b"`
		Clear   []string    `json:"clear"`
		Recheck int         `json:"recheck"`
		R       int         `json:"r"`
	}
	if err := json.Unmarshal([]byte(data), &m); err != nil {
		c.fail("bad live frame %q: %v", data, err)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	l := &c.live
	c.adoptNextLocked(gen)
	if gen != c.streamGen {
		return
	}
	c.lastEvent = time.Now()
	if l.last > 0 && id > l.last+1 {
		c.redoLocked()
	}
	if id > 0 {
		l.last = id
	}
	if m.Clear != nil {
		c.clearLocked(m.Clear)
	}
	if m.Ready != 0 {
		c.readyLocked(ctx, m.Denied)
	}
	if m.R != 0 {
		l.noteMark(c.lastEvent)
	}
	if m.B != nil {
		l.noteMark(c.lastEvent)
		c.batchLocked(m.B)
	}
	if m.R != 0 || m.Recheck != 0 {
		c.redoLocked()
	}
	c.kickLocked()
}

// redoLocked rereads every region and record and joins the refused
// addresses again: a lost frame or a reset may have hidden a grant.
func (c *client) redoLocked() {
	c.rereadAllLocked()
	if len(c.live.denied) > 0 {
		c.rejoinLocked()
	}
}

// adoptNextLocked lets a rejoined stream's first frame retire the one it replaces.
func (c *client) adoptNextLocked(gen int) {
	if gen != c.nextGen || c.next == nil {
		return
	}
	if c.stream != nil {
		c.stream.Close()
	}
	c.stream, c.streamGen, c.next, c.nextGen = c.next, gen, nil, 0
	c.live.last = 0
}

// liveEntry is one entry of a batch frame or a receipt. P and V are a
// Send's patch and the revision it makes.
type liveEntry struct {
	K string          `json:"k"`
	X json.RawMessage `json:"x"`
	R *[]string       `json:"r"`
	P json.RawMessage `json:"p"`
	V string          `json:"v"`
}

// effects names what the entry applies, once per commit: the commit's
// bump of the address, or its patch to one revision there.
func (e liveEntry) effects() []string {
	x := e.commits()
	for i, id := range x {
		x[i] = id + " " + e.K
		if len(e.P) > 0 && string(e.P) != "null" {
			x[i] += " " + e.V
		}
	}
	return x
}

// commits reads an entry's commit ids: one id or a list.
func (e liveEntry) commits() []string {
	var one string
	if json.Unmarshal(e.X, &one) == nil {
		if one == "" {
			return nil
		}
		return []string{one}
	}
	var many []string
	if json.Unmarshal(e.X, &many) != nil {
		return nil
	}
	return many
}

// readyLocked starts a stream, a rejoin beside a running one included:
// the old stream may have held a bump it never sent, and the viewer may
// have changed, so the tab rereads everything at once, whatever failed
// syncs backed off to, and a sync read before it applies nothing. What
// the stream refused empties at once.
func (c *client) readyLocked(ctx context.Context, denied []string) {
	l := &c.live
	l.gen++
	l.denied = map[string]bool{}
	c.clearLocked(denied)
	l.ready = true
	if !l.started {
		l.started = true
		l.wake = make(chan struct{}, 1)
		go c.syncLoop(ctx)
	}
	l.retry, l.solo = 0, 0
	c.rereadAllLocked()
}

// rereadAllLocked reconciles every region and record the page shows.
func (c *client) rereadAllLocked() {
	l := &c.live
	l.all, l.need = true, true
	for _, r := range l.recs {
		r.hit = true
	}
}

// hitLocked marks what a bump on address k rereads: every region that
// follows k, unless it shows one record whose tag tags leaves out, and
// the records tags names, every one when tags is nil (an unkeyed bump).
func (c *client) hitLocked(k string, tags *[]string) {
	l := &c.live
	for _, r := range l.regions {
		if r.follows(k) && (tags == nil || r.rt == "" || slices.Contains(*tags, r.rt)) {
			l.dirty[r] = true
		}
	}
	for _, r := range l.recs {
		if tags == nil || r.rt == "" || slices.Contains(*tags, r.rt) {
			r.hit = true
		}
	}
	l.need = true
}

// batchLocked applies a batch frame's entries, or a write's receipt. An
// entry whose effects all applied already (through the other path) is
// skipped.
func (c *client) batchLocked(list []liveEntry) {
	l := &c.live
	now := time.Now()
	if l.seen == nil {
		l.seen = map[string]time.Time{}
	}
	for len(l.seenOrder) > 0 && now.Sub(l.seen[l.seenOrder[0]]) > liveSeenFor {
		delete(l.seen, l.seenOrder[0])
		l.seenOrder = l.seenOrder[1:]
	}
	for _, e := range list {
		x := e.effects()
		if len(x) > 0 && !slices.ContainsFunc(x, func(id string) bool { _, ok := l.seen[id]; return !ok }) {
			continue
		}
		for _, id := range x {
			if _, ok := l.seen[id]; ok {
				continue
			}
			l.seen[id] = now
			l.seenOrder = append(l.seenOrder, id)
			if len(l.seenOrder) > liveSeenMax {
				delete(l.seen, l.seenOrder[0])
				l.seenOrder = l.seenOrder[1:]
			}
		}
		c.hitLocked(e.K, e.R)
	}
}

// clearLocked empties, at once, everything that follows an address the
// viewer lost.
func (c *client) clearLocked(addrs []string) {
	l := &c.live
	l.cg++
	now := time.Now()
	for _, a := range addrs {
		l.denied[a] = true
		l.cut[a] = l.cg
		for _, r := range l.regions {
			if r.follows(a) {
				delete(l.dirty, r)
				c.emptyRegion(r, now, now)
			}
		}
	}
}

// emptyRegion clears a region: a row region loses its row, the screen's
// region shows the screen revoked. Called with c.mu held.
func (c *client) emptyRegion(r *liveRegion, sent, at time.Time) {
	r.tag = ""
	if r.child {
		delete(c.rows, r.issue)
		return
	}
	c.showRegion(RegionContent{State: wire.ScreenRevoked}, sent, at)
}

// liveReceipt applies a write's X-Gofastr-Live-Changes header.
func (c *client) liveReceipt(h string) {
	if h == "" {
		return
	}
	var d struct {
		B []liveEntry `json:"b"`
		R int         `json:"r"`
	}
	if json.Unmarshal([]byte(h), &d) != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if d.R != 0 {
		c.rereadAllLocked()
	}
	c.batchLocked(d.B)
	c.kickLocked()
}

// liveWant is the X-Gofastr-Live-Want header a write carries, "" for a
// page without live data. Called with c.mu held.
func (c *client) liveWant() string {
	if !c.live.on {
		return ""
	}
	_, enc := fitJoin(c.live.here())
	return enc
}

// liveIDFrame notes the SSE id of a frame that is not a live frame, so a
// skipped id still counts as a lost frame.
func (c *client) liveIDFrame(id uint64, gen int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	l := &c.live
	if !l.on || id == 0 || gen != c.streamGen {
		return
	}
	if l.last > 0 && id > l.last+1 {
		c.redoLocked()
		c.kickLocked()
	}
	l.last = id
}

func (c *client) kickLocked() {
	if c.live.wake == nil {
		return
	}
	select {
	case c.live.wake <- struct{}{}:
	default:
	}
}

// noteMark records a bump's arrival, and whether it came while a sync
// was in flight.
func (l *liveState) noteMark(at time.Time) {
	l.marks = append(l.marks, at)
	l.inFlight = l.inFlight || l.busy
}

// syncGap is the wait after a sync: the browser's, unless a what-if run
// set another.
func (l *liveState) syncGap() time.Duration {
	switch l.rule {
	case "adaptive":
		return min(l.took, liveWindow)
	case "flight":
		if l.flight {
			return liveWindow
		}
		return flightGap
	}
	if l.gap > 0 {
		return l.gap
	}
	return liveWindow
}

// liveBusy reports a sync in flight or owed. Called with c.mu held.
func (c *client) liveBusy() bool { return c.live.on && (c.live.busy || c.live.need) }

// syncLoop runs one sync at a time for as long as the client lives.
func (c *client) syncLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.live.wake:
		}
		for {
			c.mu.Lock()
			l := &c.live
			if !l.need || !l.ready {
				c.mu.Unlock()
				break
			}
			wait := max(l.retry, time.Until(l.end.Add(l.syncGap())))
			c.mu.Unlock()
			if wait > 0 && !sleepUntil(ctx, time.Now().Add(wait)) {
				return
			}
			c.sync(ctx)
		}
	}
}

type syncRegion struct {
	I   int    `json:"i"`
	D   string `json:"d"`
	Tag string `json:"tag"`
}

type syncBody struct {
	Regions []syncRegion                 `json:"regions"`
	Recs    map[string]map[string]string `json:"recs"`
	Fields  map[string][]string          `json:"fields"`
	Values  []string                     `json:"values"`
}

type syncAnswer struct {
	Regions map[string]struct {
		Tag  string `json:"tag"`
		HTML string `json:"html"`
	} `json:"regions"`
	Gone []int                                   `json:"gone"`
	Recs map[string]map[string]liveRecordVersion `json:"recs"`
	Lost map[string][]string                     `json:"lost"`
}

// sentSync is one sync as it went out, to apply its answer or send it
// again.
type sentSync struct {
	cg   int             // the clear count when it went out
	gen  int             // the streams admitted when it went out
	sent [][]*liveRegion // per entry, the page's regions of its name and params
	recs []*liveRec
	body syncBody
	csrf string
}

// nextSync takes what is stale into one sync body: at most lim regions,
// the rest wait for the next. In solo turns it takes the regions or the
// records. Called with c.mu held.
func (c *client) nextSync() sentSync {
	l := &c.live
	want := l.wanted()
	p := sentSync{cg: l.cg, gen: l.gen, csrf: l.csrf}
	l.all, l.busy = false, true
	clear(l.dirty)
	for _, r := range want {
		l.dirty[r] = true
	}
	regions, records := true, true
	if l.solo > 0 {
		regions, records = l.solo%2 == 1, l.solo%2 == 0
		l.solo++
	}
	if groups := byDesc(want, l.regions); regions {
		p.sent = groups[:min(len(groups), l.lim)]
	}
	// What the sync does not send stays dirty: the groups past lim and
	// the copies signed apart.
	for _, r := range slices.Concat(p.sent...) {
		delete(l.dirty, r)
	}
	l.need = len(l.dirty) > 0
	p.body = syncBody{Regions: make([]syncRegion, 0, len(p.sent)), Values: []string{}}
	for i, g := range p.sent {
		p.body.Regions = append(p.body.Regions, syncRegion{I: i, D: g[0].desc, Tag: sameTag(g)})
	}
	if records {
		p.body.Recs, p.body.Fields, p.recs = c.heldRecords()
		return p
	}
	for _, r := range l.recs {
		l.need = l.need || r.hit
	}
	return p
}

// wanted is the regions a sync reads, in page order, those whose last
// sync failed after the rest, so one that keeps failing holds up none
// of the others.
func (l *liveState) wanted() []*liveRegion {
	var want, slow []*liveRegion
	for _, r := range l.regions {
		switch {
		case !l.all && !l.dirty[r]:
		case l.later[r]:
			slow = append(slow, r)
		default:
			want = append(want, r)
		}
	}
	clear(l.later)
	return append(want, slow...)
}

// byDesc groups want by descriptor: one group per descriptor, holding
// every region of page with it, and one descriptor per name and params
// (a descriptor up to its signature), as the server refuses a sync
// listing one twice. A region of want signed apart from the first of its
// name and params is in no group: it waits for a later sync, so a
// signature that no longer verifies empties only its own copies.
func byDesc(want, page []*liveRegion) [][]*liveRegion {
	at, keys := map[string]int{}, map[string]bool{}
	var out [][]*liveRegion
	for _, r := range want {
		if keys[descKey(r.desc)] {
			continue
		}
		keys[descKey(r.desc)] = true
		at[r.desc] = len(out)
		out = append(out, nil)
	}
	for _, r := range page {
		if i, ok := at[r.desc]; ok {
			out[i] = append(out[i], r)
		}
	}
	return out
}

func descKey(d string) string {
	k, _, _ := strings.Cut(d, ".")
	return k
}

// sameTag is the content tag the regions of g show, or none when they
// differ, so the answer brings the content.
func sameTag(g []*liveRegion) string {
	for _, r := range g[1:] {
		if r.tag != g[0].tag {
			return ""
		}
	}
	return g[0].tag
}

// sync posts one sync and applies its answer. A sync with nothing to
// read is not sent, as live.js skips it.
func (c *client) sync(ctx context.Context) {
	c.mu.Lock()
	p := c.nextSync()
	if len(p.sent) == 0 && len(p.recs) == 0 {
		c.live.busy = false
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()

	start := time.Now()
	status, ans, err := c.postSync(ctx, p.body, p.csrf)
	at := time.Now()

	c.mu.Lock()
	l := &c.live
	l.busy, l.end, l.took, c.lastEvent = false, at, at.Sub(start), at
	l.flight, l.inFlight = l.inFlight, false
	if (err == nil || ctx.Err() == nil) && c.syncAnswered(p, status, err) {
		l.retry = 0
		l.syncs = append(l.syncs, span{start, at})
		// A stream admitted since may have another viewer; its own
		// reread brings what this one would have.
		if p.gen == l.gen {
			c.takeAnswer(ans, p, start, at)
		}
	}
	c.kickLocked()
	doc, onScreen := l.docDue, c.onScreen
	l.docDue = false
	c.mu.Unlock()
	// A newer revision: the tab reads the snapshot, as after the
	// baseline's notice.
	if doc && onScreen != nil {
		c.showDocSnapshot(onScreen)
	}
}

// showDocSnapshot runs the run's screen callback under a recover: sync runs
// on its own goroutine, so a panic there would end the whole load run.
func (c *client) showDocSnapshot(onScreen func(*client, string)) {
	defer func() {
		if p := recover(); p != nil {
			c.fail("doc screen: %v", p)
		}
	}()
	onScreen(c, "doc")
}

// syncAnswered reports a 200. A transport error, a 5xx or a 429 sends the
// sync again after a backoff, its regions after the rest; a 413 or 503
// sends half as many regions, or, with one region and records, the two
// apart; any other status is an error the run reports. Called with c.mu
// held.
func (c *client) syncAnswered(p sentSync, status int, err error) bool {
	l := &c.live
	refused := status == http.StatusRequestEntityTooLarge || status == http.StatusServiceUnavailable
	switch {
	case refused && len(p.sent) > 1:
		l.lim = len(p.sent) / 2
	case refused && len(p.sent) == 1 && len(p.recs) > 0:
		l.solo = 1
	case err != nil, status >= 500, status == http.StatusTooManyRequests:
	case status == http.StatusOK:
		return true
	default:
		if len(c.errs) < 20 {
			c.errs = append(c.errs, "live sync: status "+strconv.Itoa(status))
		}
		return false
	}
	for _, r := range slices.Concat(p.sent...) {
		l.dirty[r], l.later[r] = true, true
	}
	for _, r := range p.recs {
		r.hit = true
	}
	l.need = true
	l.retry = min(liveRetryMax, max(2*l.retry, 250*time.Millisecond))
	return false
}

func (c *client) postSync(ctx context.Context, body syncBody, csrf string) (int, syncAnswer, error) {
	var ans syncAnswer
	b, err := json.Marshal(body)
	if err != nil {
		return 0, ans, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", c.root+"/__gofastr/live", bytes.NewReader(b))
	if err != nil {
		return 0, ans, err
	}
	req.Header.Set("Content-Type", "application/json")
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	c.authorize(req)
	res, err := c.http.Do(req)
	if err != nil {
		return 0, ans, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	if err != nil || res.StatusCode != http.StatusOK {
		return res.StatusCode, ans, err
	}
	return res.StatusCode, ans, json.Unmarshal(raw, &ans)
}

// takeAnswer applies a sync's answer to the regions it sent: a gone
// region is emptied, new region content replaces what the region showed.
// An address cleared while the sync ran takes nothing from it. Called
// with c.mu held.
func (c *client) takeAnswer(ans syncAnswer, p sentSync, sent, at time.Time) {
	l := &c.live
	for _, r := range p.entries(ans.Gone) {
		if l.takes(r, p.cg) {
			c.emptyRegion(r, sent, at)
		}
	}
	// The screen's region first: new content replaces the row regions in
	// it, and an answer for a row region that left is not applied.
	var got []*liveRegion
	parts := map[*liveRegion]int{}
	for k := range ans.Regions {
		n, err := strconv.Atoi(k)
		if err != nil {
			continue
		}
		for _, r := range p.entries([]int{n}) {
			got = append(got, r)
			parts[r] = n
		}
	}
	slices.SortFunc(got, compareChild)
	for _, r := range got {
		if !l.takes(r, p.cg) {
			continue
		}
		a := ans.Regions[strconv.Itoa(parts[r])]
		r.tag = a.Tag
		if r.child {
			c.showRowRegion(r, a.HTML, sent, at)
			continue
		}
		c.showRegion(parseRegionContent(a.HTML), sent, at)
		c.replaceChildren(a.HTML)
	}
	c.takeRecords(ans, at)
}

// entries is every region the sync's entries ns name; an index it did not
// send names none.
func (p sentSync) entries(ns []int) []*liveRegion {
	var out []*liveRegion
	for _, n := range ns {
		if n >= 0 && n < len(p.sent) {
			out = append(out, p.sent[n]...)
		}
	}
	return out
}

// takes reports whether region r, sent at clear count cg, may take an answer.
func (l *liveState) takes(r *liveRegion, cg int) bool {
	for _, a := range r.chs {
		if l.cut[a] > cg {
			return false
		}
	}
	return slices.Contains(l.regions, r)
}

// compareChild orders the screen's region before row regions.
func compareChild(a, b *liveRegion) int {
	ac, bc := a != nil && a.child, b != nil && b.child
	switch {
	case ac == bc:
		return 0
	case bc:
		return -1
	}
	return 1
}

// replaceChildren swaps the row regions for those in the screen region's
// new content, as an innerHTML swap does; they arrive rendered, so none
// syncs. Called with c.mu held.
func (c *client) replaceChildren(markup string) {
	l := &c.live
	kept := l.regions[:0]
	for _, r := range l.regions {
		if !r.child {
			kept = append(kept, r)
			continue
		}
		delete(l.dirty, r)
	}
	l.regions = append(kept, parseRegions(markup, false)...)
	c.setChangeLocked()
}

// showRowRegion applies a row region's content: its row, or nothing when
// the viewer can no longer read it. Rows wait while the screen is not
// shown. Called with c.mu held.
func (c *client) showRowRegion(r *liveRegion, markup string, sent, at time.Time) {
	if c.state != wire.ScreenOK {
		return
	}
	rows := wire.Elements(markup, "issue")
	if len(rows) == 0 {
		delete(c.rows, r.issue)
	}
	for _, a := range rows {
		r.issue = c.showRow(a, false, sent, at)
	}
	c.live.shows = append(c.live.shows, show{sent: sent, at: at, rows: len(rows)})
}

// RegionContent is what a project or document region shows.
type RegionContent struct {
	State string
	Rows  []map[string]string
	Doc   map[string]string
}

func parseRegionContent(markup string) RegionContent {
	var rc RegionContent
	if st := wire.Elements(markup, "screen"); len(st) > 0 {
		rc.State = st[0]["state"]
	}
	rc.Rows = wire.Elements(markup, "issue")
	if d := wire.Elements(markup, "rev"); len(d) > 0 {
		rc.Doc = d[0]
	}
	return rc
}

// showRegion applies a region's new content the way the tab shows it.
// Rows that moved to a newer version are receipts timed at the answer; a
// row whose version stayed but whose blocker count moved is a dependent
// receipt. Rows coming back with the screen after a grant are a fresh
// read, as the baseline's page read is, not receipts.
func (c *client) showRegion(rc RegionContent, sent, at time.Time) {
	prev := c.state
	if rc.State != wire.ScreenOK {
		if prev == wire.ScreenOK {
			c.revokeVisible = append(c.revokeVisible, stamp{0, at})
		}
		c.state = rc.State
		clear(c.rows)
		return
	}
	c.state = wire.ScreenOK
	if c.kind == "doc" {
		c.showDoc(rc.Doc, at)
		return
	}
	fresh := prev != wire.ScreenOK
	if fresh && prev != "" {
		c.refreshVisible = append(c.refreshVisible, stamp{0, at})
	}
	seen := make(map[int]bool, len(rc.Rows))
	for _, a := range rc.Rows {
		seen[c.showRow(a, fresh, sent, at)] = true
	}
	for id := range c.rows {
		if !seen[id] {
			delete(c.rows, id)
		}
	}
	c.live.shows = append(c.live.shows, show{sent: sent, at: at, rows: len(rc.Rows)})
}

// showRow applies one row of a region and returns its id. A row at a
// newer version is a receipt; one at the same version whose content moved
// is a dependent receipt; a fresh screen's rows are neither.
func (c *client) showRow(a map[string]string, fresh bool, sent, at time.Time) int {
	id := wire.Int(a, "issue")
	next := rowView{Version: wire.Int(a, "v"), Blocked: wire.Int(a, "blocked"), Assignee: wire.Int(a, "assignee"),
		Status: a["status"], Priority: a["priority"]}
	cur, had := c.rows[id]
	if had && next.Version < cur.Version {
		return id // the writer's own answer already showed a newer version
	}
	c.rows[id] = next
	if fresh || had && next == cur {
		return id
	}
	c.receipts = append(c.receipts, receipt{at: at, sent: sent, island: wire.IssueIsland + itoa(id), causeID: id, causeV: next.Version, version: next.Version,
		attrs: a, dependent: had && next.Version == cur.Version})
	return id
}

// showDoc notes a newer revision, which the sync then reads.
func (c *client) showDoc(d map[string]string, at time.Time) {
	rev := wire.Int(d, "rev")
	if d == nil || rev <= c.live.docNoticed || rev <= c.docRev {
		return
	}
	c.live.docNoticed = rev
	c.receipts = append(c.receipts, receipt{at: at, island: wire.DocIsland + itoa(c.doc), causeID: c.doc, causeV: rev, version: rev, attrs: d})
	c.live.docDue = true
}
