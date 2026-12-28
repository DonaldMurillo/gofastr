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

// The headless copy of core-ui/live's live.js and liveregion.js; a change
// to their sync, frames or retries changes it in the same commit.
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

// liveRegion is one [data-cui-live] element; a row region shows issue.
type liveRegion struct {
	desc, tag string
	chs       []string // the addresses it follows
	rt        string   // the record tag of the one record it shows, if any
	child     bool
	issue     int
}

func (r *liveRegion) follows(a string) bool { return slices.Contains(r.chs, a) }

// hears reports whether a bump on k naming tags, nil for an unkeyed one, rereads r.
func (r *liveRegion) hears(k string, tags *[]string) bool {
	return r.follows(k) && (tags == nil || r.rt == "" || slices.Contains(*tags, r.rt))
}

type liveState struct {
	on      bool
	csrf    string
	regions []*liveRegion
	addrs   []string
	// pj: what the newest stream asked to join; denied: refused or cleared.
	ready     bool
	pj        []string
	denied    map[string]bool
	gen       int
	rejoining bool
	last      uint64 // last SSE event id of the current stream
	// cut is the clear count at which each address was last cleared.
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
	marks      []time.Time
	gap        time.Duration // the wait after a sync; 0 is liveWindow
	// rule replaces the fixed gap: "adaptive" or "flight" (see syncGap).
	rule             string
	took             time.Duration
	flight, inFlight bool
	shows            []show
	syncs            []span
	waiting          []*liveRegion // unsent regions in order, ahead of retries
	passed           []liveEntry   // bumps and clears heard since the last sync went out
	solo             int           // after a mixed sync fails, send each kind in turn
}

type show struct {
	sent, at time.Time
	rows     int
}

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

func encodeJoin(addrs []string) string {
	b, _ := json.Marshal(addrs)
	return base64.RawURLEncoding.EncodeToString(b)
}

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

func (c *client) joinParam() string {
	l := &c.live
	j, enc := fitJoin(l.here())
	l.pj = j
	if enc == "" {
		return ""
	}
	return "&j=" + enc
}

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
	}
	if m := csrfMeta.FindStringSubmatch(page); m != nil {
		l.csrf = html.UnescapeString(m[1])
	}
	clear(l.dirty)
	l.waiting = nil
	l.regions, l.addrs = regions, pageAddrs(page)
	c.setChangeLocked()
}

// A set that only shrank keeps its stream, as live.js's does.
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

func (c *client) redoLocked() {
	c.rereadAllLocked()
	if len(c.live.denied) > 0 {
		c.rejoinLocked()
	}
}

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

type liveEntry struct {
	K string          `json:"k"`
	X json.RawMessage `json:"x"`
	R *[]string       `json:"r"`
	P json.RawMessage `json:"p"`
	V string          `json:"v"`
}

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

// readyLocked starts a stream: every region rereads and a sync read
// before it applies nothing.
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
	l.retry, l.solo, l.lim = 0, 0, liveMaxSubs
	c.rereadAllLocked()
}

func (c *client) rereadAllLocked() {
	l := &c.live
	l.all, l.need = true, true
	for _, r := range l.recs {
		r.hit = true
	}
}

// hitLocked marks what a bump on k rereads; nil tags is an unkeyed bump.
func (c *client) hitLocked(k string, tags *[]string) {
	l := &c.live
	l.passed = append(l.passed, liveEntry{K: k, R: tags})
	for _, r := range l.regions {
		if r.hears(k, tags) {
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

func (c *client) clearLocked(addrs []string) {
	l := &c.live
	l.cg++
	now := time.Now()
	for _, a := range addrs {
		l.denied[a] = true
		l.cut[a] = l.cg
		l.passed = append(l.passed, liveEntry{K: a})
		for _, r := range l.regions {
			if r.follows(a) {
				delete(l.dirty, r)
				c.emptyRegion(r, now, now)
			}
		}
	}
}

func (c *client) emptyRegion(r *liveRegion, sent, at time.Time) {
	r.tag = ""
	if r.child {
		delete(c.rows, r.issue)
		return
	}
	c.showRegion(RegionContent{State: wire.ScreenRevoked}, sent, at)
}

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

func (c *client) liveWant() string {
	if !c.live.on {
		return ""
	}
	_, enc := fitJoin(c.live.here())
	return enc
}

// liveIDFrame notes a non-live frame's id, so a skipped id counts as lost.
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

func (l *liveState) noteMark(at time.Time) {
	l.marks = append(l.marks, at)
	l.inFlight = l.inFlight || l.busy
}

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

func (c *client) liveBusy() bool { return c.live.on && (c.live.busy || c.live.need) }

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

type sentSync struct {
	cg   int             // the clear count when it went out
	gen  int             // the streams admitted when it went out
	sent [][]*liveRegion // per entry, the page's regions of its name and params
	recs []*liveRec
	body syncBody
	csrf string
}

func (c *client) nextSync() sentSync {
	l := &c.live
	want := l.wanted()
	p := sentSync{cg: l.cg, gen: l.gen, csrf: l.csrf}
	l.all, l.busy, l.passed = false, true, nil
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
	for _, r := range slices.Concat(p.sent...) {
		delete(l.dirty, r)
	}
	l.need = len(l.dirty) > 0
	l.waiting = nil
	if l.need {
		l.waiting = slices.DeleteFunc(want, func(r *liveRegion) bool { return !l.dirty[r] })
	}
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

func (l *liveState) wanted() []*liveRegion {
	var want []*liveRegion
	if !l.all {
		for _, r := range l.waiting {
			if l.dirty[r] {
				want = append(want, r)
				delete(l.dirty, r)
			}
		}
	}
	for _, r := range l.regions {
		if l.all || l.dirty[r] {
			want = append(want, r)
		}
	}
	return want
}

// byDesc groups want by descriptor, one per name and params; a copy
// signed apart waits for a later sync.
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

func sameTag(g []*liveRegion) string {
	for _, r := range g[1:] {
		if r.tag != g[0].tag {
			return ""
		}
	}
	return g[0].tag
}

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
		// A newer stream rereads for its own viewer.
		if p.gen == l.gen {
			c.takeAnswer(ans, p, start, at)
		}
	}
	c.kickLocked()
	doc, onScreen := l.docDue, c.onScreen
	l.docDue = false
	c.mu.Unlock()
	if doc && onScreen != nil {
		c.showDocSnapshot(onScreen)
	}
}

// showDocSnapshot recovers: a panic on the sync goroutine would end the run.
func (c *client) showDocSnapshot(onScreen func(*client, string)) {
	defer func() {
		if p := recover(); p != nil {
			c.fail("doc screen: %v", p)
		}
	}()
	onScreen(c, "doc")
}

// syncAnswered backs off on 5xx, 429 and transport errors. A 413, 500
// or 503 halves the regions or splits a lone region from records.
func (c *client) syncAnswered(p sentSync, status int, err error) bool {
	l := &c.live
	if p.gen != l.gen {
		return err == nil && status == http.StatusOK
	}
	refused := status == http.StatusRequestEntityTooLarge || status == http.StatusInternalServerError || status == http.StatusServiceUnavailable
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
		l.dirty[r] = true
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

// takeAnswer skips an address cleared while the sync ran.
func (c *client) takeAnswer(ans syncAnswer, p sentSync, sent, at time.Time) {
	l := &c.live
	for _, r := range p.entries(ans.Gone) {
		if l.takes(r, p.cg) {
			c.emptyRegion(r, sent, at)
		}
	}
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

func (p sentSync) entries(ns []int) []*liveRegion {
	var out []*liveRegion
	for _, n := range ns {
		if n >= 0 && n < len(p.sent) {
			out = append(out, p.sent[n]...)
		}
	}
	return out
}

func (l *liveState) takes(r *liveRegion, cg int) bool {
	for _, a := range r.chs {
		if l.cut[a] > cg {
			return false
		}
	}
	return slices.Contains(l.regions, r)
}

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

// replaceChildren takes the rows a sync brought; one a bump passed on
// the way is read again.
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
	fresh := parseRegions(markup, false)
	for _, r := range fresh {
		if slices.ContainsFunc(l.passed, func(e liveEntry) bool { return r.hears(e.K, e.R) }) {
			l.dirty[r], l.need = true, true
		}
	}
	l.regions = append(kept, fresh...)
	c.setChangeLocked()
}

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

// showRow: a newer version is a receipt; same version, moved content is a
// dependent receipt; a fresh screen's rows are neither.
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

func (c *client) showDoc(d map[string]string, at time.Time) {
	rev := wire.Int(d, "rev")
	if d == nil || rev <= c.live.docNoticed || rev <= c.docRev {
		return
	}
	c.live.docNoticed = rev
	c.receipts = append(c.receipts, receipt{at: at, island: wire.DocIsland + itoa(c.doc), causeID: c.doc, causeV: rev, version: rev, attrs: d})
	c.live.docDue = true
}
