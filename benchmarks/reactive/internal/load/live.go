package load

import (
	"bytes"
	"context"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/wire"
)

// The headless copy of the browser's live data client (core-ui/live/live.js
// and liveregion.js), for SUTs whose screens are live regions. It keeps the
// rules that decide what a tab ends up showing:
//
//   - the stream's first live frame names the connection; regions are
//     numbered afresh on it and all of them sync;
//   - a frame {"s":[...]} marks those subscriptions stale, {"r":1} or a
//     skipped event id marks every one;
//   - one sync is in flight at a time, the next waits liveWindow after the
//     last one ended, and marks that land meanwhile ride the next sync;
//   - a 5xx or 429 retries with a backoff from 250 ms to 10 s; a 413
//     sends half as many regions;
//   - an answer for a connection that is no longer current is dropped.
//
// It sends the CSRF header when the page carries a csrf-token meta, and the
// connection id in X-Gofastr-Live, as the browser does. What it leaves out
// is what a headless tab has no use for: focus, deferring a swap while an
// edit is open, and the byte budget, which one region per screen never
// approaches.
const (
	liveWindow   = 100 * time.Millisecond // WIN in live.js
	liveMaxSubs  = 256                    // MAX in live.js and the server's bound
	liveRetryMax = 10 * time.Second
	flightGap    = 20 * time.Millisecond
)

var (
	liveRegionRe = regexp.MustCompile(`<div [^>]*data-cui-live="[^"]*"[^>]*>`)
	liveAttrRe   = regexp.MustCompile(`data-cui-live(-tag)?="([^"]*)"`)
	csrfMeta     = regexp.MustCompile(`<meta name="csrf-token" content="([^"]+)"`)
)

// liveRegion is one [data-cui-live] element of the page. A child sits
// inside the screen's region (a row region), and issue is the row it
// shows.
type liveRegion struct {
	num       int // subscription number on the current connection, 0 before one
	desc, tag string
	child     bool
	issue     int
}

// liveState is a client's live data state, guarded by client.mu.
type liveState struct {
	on         bool
	csrf       string
	regions    []*liveRegion
	conn       string
	seq        int
	last       uint64 // last SSE event id
	dirty      map[int]bool
	drop       []int
	gen        int // numbers this page's syncs from 1, never reset, as live.js does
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
	// marks are when stale marks and resyncs arrived, to split time to
	// visible into its parts.
	marks []time.Time
	gap   time.Duration // the wait after a sync; 0 is liveWindow
	// rule replaces the fixed gap: "adaptive" waits as long as the last
	// sync took, at most liveWindow; "flight" waits flightGap, or
	// liveWindow when a mark arrived while the last sync was in flight.
	rule             string
	took             time.Duration
	flight, inFlight bool
	// shows records each sync answer that showed rows: when it was sent
	// and when it arrived, for the revocation check.
	shows []show
	syncs []span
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
		r.desc, r.tag = regionAttrs(markup[span[0]:span[1]])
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

// regionAttrs reads a region wrapper's descriptor and content tag.
func regionAttrs(tag string) (desc, contentTag string) {
	for _, m := range liveAttrRe.FindAllStringSubmatch(tag, -1) {
		if m[1] == "" {
			desc = html.UnescapeString(m[2])
		} else {
			contentTag = html.UnescapeString(m[2])
		}
	}
	return desc, contentTag
}

// livePage takes the regions of a freshly read page. Called with c.mu held.
// The regions it replaces leave: their numbers go in the next sync's drop.
func (c *client) livePage(page string) {
	regions := parseRegions(page, true)
	l := &c.live
	l.on = l.on || len(regions) > 0
	c.liveFields(page)
	if !l.on {
		return
	}
	if m := csrfMeta.FindStringSubmatch(page); m != nil {
		l.csrf = html.UnescapeString(m[1])
	}
	for _, r := range l.regions {
		if r.num > 0 {
			delete(l.dirty, r.num)
			if len(l.drop) < liveMaxSubs {
				l.drop = append(l.drop, r.num)
			}
		}
	}
	l.regions = regions
	if l.conn != "" {
		for _, r := range regions {
			l.seq++
			r.num = l.seq
			l.dirty[r.num] = true
		}
		l.need = true
		c.kickLocked()
	}
}

// liveFrame handles one live event of the stream with SSE id id. Called
// from the stream reader.
func (c *client) liveFrame(ctx context.Context, data string, id uint64) {
	var m struct {
		C string `json:"c"`
		S []int  `json:"s"`
		R int    `json:"r"`
	}
	if err := json.Unmarshal([]byte(data), &m); err != nil {
		c.fail("bad live frame %q: %v", data, err)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	l := &c.live
	c.lastEvent = time.Now()
	if l.last > 0 && id > l.last+1 {
		l.all, l.need = true, true
	}
	if id > 0 {
		l.last = id
	}
	switch {
	case m.C != "":
		// A new connection: its subscriptions are numbered afresh and
		// sync at once, whatever the old one backed off to.
		l.conn, l.last = m.C, id
		l.dirty, l.drop, l.seq, l.lim, l.retry, l.all = map[int]bool{}, nil, 0, liveMaxSubs, 0, false
		for _, r := range l.regions {
			l.seq++
			r.num = l.seq
			l.dirty[r.num] = true
		}
		l.need = true
		if !l.started {
			l.started = true
			l.wake = make(chan struct{}, 1)
			go c.syncLoop(ctx)
		}
	case m.R != 0:
		l.all, l.need = true, true
		l.noteMark(c.lastEvent)
	default:
		l.noteMark(c.lastEvent)
		for _, n := range m.S {
			if c.region(n) != nil {
				l.dirty[n] = true
			}
			l.need = true
		}
	}
	c.kickLocked()
}

// liveIDFrame notes the SSE id of a frame that is not a live frame, so a
// skipped id still counts as a lost frame.
func (c *client) liveIDFrame(id uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	l := &c.live
	if !l.on || id == 0 {
		return
	}
	if l.last > 0 && id > l.last+1 {
		l.all, l.need = true, true
		c.kickLocked()
	}
	l.last = id
}

func (c *client) region(n int) *liveRegion {
	for _, r := range c.live.regions {
		if r.num == n {
			return r
		}
	}
	return nil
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

// noteMark records a stale mark's arrival, and whether it came while a
// sync was in flight.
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
			if !l.need || l.conn == "" {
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

type syncSub struct {
	I   int    `json:"i"`
	D   string `json:"d"`
	Tag string `json:"tag"`
}

type syncBody struct {
	C      string                       `json:"c"`
	G      int                          `json:"g"`
	Subs   []syncSub                    `json:"subs"`
	Recs   map[string]map[string]string `json:"recs"`
	Fields map[string][]string          `json:"fields"`
	Drop   []int                        `json:"drop,omitempty"`
}

type syncAnswer struct {
	Subs map[string]struct {
		Tag  string `json:"tag"`
		HTML string `json:"html"`
	} `json:"subs"`
	Gone []int                                   `json:"gone"`
	Recs map[string]map[string]liveRecordVersion `json:"recs"`
	Lost map[string][]string                     `json:"lost"`
}

// sentSync is one sync as it went out, to apply its answer or send it
// again.
type sentSync struct {
	conn       string
	all        bool // it was a full resync
	sent, left []int
	body       syncBody
	csrf       string
}

// staleRegions lists the regions the next sync names. Called with c.mu
// held.
func (c *client) staleRegions() []int {
	l := &c.live
	var want []int
	for _, r := range l.regions {
		if r.num > 0 && (l.all || l.dirty[r.num]) {
			want = append(want, r.num)
		}
	}
	return want
}

// nextSync takes what is stale into one sync body: at most lim regions
// and liveMaxSubs drops, the rest wait for the next. Called with c.mu
// held.
func (c *client) nextSync() sentSync {
	l := &c.live
	want := c.staleRegions()
	p := sentSync{conn: l.conn, all: l.all, csrf: l.csrf}
	l.all, l.need, l.busy = false, false, true
	clear(l.dirty)
	p.left = slices.Clone(l.drop[:min(len(l.drop), liveMaxSubs)])
	l.drop = slices.Clone(l.drop[len(p.left):])
	p.sent = want[:min(len(want), l.lim)]
	for _, n := range want[len(p.sent):] {
		l.dirty[n] = true
	}
	l.need = len(want) > len(p.sent) || len(l.drop) > 0
	l.gen++
	p.body = syncBody{C: p.conn, G: l.gen, Subs: make([]syncSub, 0, len(p.sent)), Drop: p.left}
	for _, n := range p.sent {
		r := c.region(n)
		p.body.Subs = append(p.body.Subs, syncSub{I: n, D: r.desc, Tag: r.tag})
	}
	p.body.Recs, p.body.Fields = c.heldRecords()
	return p
}

// sync posts one sync and applies its answer.
func (c *client) sync(ctx context.Context) {
	c.mu.Lock()
	p := c.nextSync()
	c.mu.Unlock()

	start := time.Now()
	status, ans, err := c.postSync(ctx, p.body, p.conn, p.csrf)
	at := time.Now()

	c.mu.Lock()
	l := &c.live
	l.busy, l.end, l.took, c.lastEvent = false, at, at.Sub(start), at
	l.flight, l.inFlight = l.inFlight, false
	// An answer for a connection that is gone is never applied.
	if p.conn == l.conn && (err == nil || ctx.Err() == nil) && c.syncAnswered(p, status, err) {
		l.retry = 0
		l.syncs = append(l.syncs, span{start, at})
		c.takeAnswer(ans, start, at)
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
// sync again after a backoff; a 413 sends half as many regions; any other
// status is an error the run reports. Called with c.mu held.
func (c *client) syncAnswered(p sentSync, status int, err error) bool {
	l := &c.live
	switch {
	case err != nil, status >= 500, status == http.StatusTooManyRequests:
	case status == http.StatusRequestEntityTooLarge && len(p.sent) > 1:
		l.lim = len(p.sent) / 2
	case status == http.StatusOK:
		return true
	default:
		if len(c.errs) < 20 {
			c.errs = append(c.errs, "live sync: status "+strconv.Itoa(status))
		}
		return false
	}
	l.all = l.all || p.all
	for _, n := range p.sent {
		l.dirty[n] = true
	}
	l.drop = append(p.left, l.drop...)
	l.need = true
	l.retry = min(liveRetryMax, max(2*l.retry, 250*time.Millisecond))
	return false
}

func (c *client) postSync(ctx context.Context, body syncBody, conn, csrf string) (int, syncAnswer, error) {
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
	req.Header.Set("X-Gofastr-Live", conn)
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

// takeAnswer applies a sync's answer: a gone region is emptied and
// forgotten, new region content replaces what the region showed. Called
// with c.mu held.
func (c *client) takeAnswer(ans syncAnswer, sent, at time.Time) {
	l := &c.live
	for _, n := range ans.Gone {
		if i := slices.IndexFunc(l.regions, func(r *liveRegion) bool { return r.num == n }); i >= 0 {
			r := l.regions[i]
			l.regions = slices.Delete(l.regions, i, i+1)
			if r.child {
				delete(c.rows, r.issue)
				continue
			}
			c.showRegion(RegionContent{State: wire.ScreenRevoked}, sent, at)
		}
	}
	// The screen's region first: new content replaces the row regions in
	// it, and an answer for a row region that left is not applied.
	nums := make([]int, 0, len(ans.Subs))
	for k := range ans.Subs {
		n, _ := strconv.Atoi(k)
		nums = append(nums, n)
	}
	slices.SortFunc(nums, func(a, b int) int { return compareChild(c.region(a), c.region(b)) })
	for _, n := range nums {
		r := c.region(n)
		if r == nil {
			continue
		}
		p := ans.Subs[strconv.Itoa(n)]
		r.tag = p.Tag
		if r.child {
			c.showRowRegion(r, p.HTML, sent, at)
			continue
		}
		c.showRegion(parseRegionContent(p.HTML), sent, at)
		c.replaceChildren(p.HTML)
	}
	c.takeRecords(ans, at)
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
// new content: the old ones leave (their numbers go in the next drop) and
// the new ones subscribe in the next sync, as live.js's scan does. Called
// with c.mu held.
func (c *client) replaceChildren(markup string) {
	l := &c.live
	kept := l.regions[:0]
	for _, r := range l.regions {
		if !r.child {
			kept = append(kept, r)
			continue
		}
		if r.num > 0 {
			delete(l.dirty, r.num)
			if len(l.drop) < liveMaxSubs {
				l.drop = append(l.drop, r.num)
			}
		}
	}
	l.regions = kept
	for _, r := range parseRegions(markup, false) {
		l.regions = append(l.regions, r)
		if l.conn != "" {
			l.seq++
			r.num = l.seq
			l.dirty[r.num] = true
			l.need = true
		}
	}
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
