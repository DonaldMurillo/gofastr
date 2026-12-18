package load

import (
	"fmt"
	"maps"
	"math"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/fixture"
	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/wire"
)

// tally turns one run's ledger, receipts and counters into its Result.
type tally struct {
	r           *run
	res         *Result
	steady, end time.Time
	window      float64

	writes  []*write
	docs    []*docWrite
	queries []*query
	lags    []time.Duration
	busy    int
	churn   map[int][]revocation
	cursors map[[2]int]*action

	byKey    map[[2]int]*write // successful writes by (issue, version)
	churned  map[int]bool
	okWrites int
	lat      map[string][]time.Duration
}

type receiptKey struct {
	island string
	id, v  int
}

func (r *run) account(s0, s1, s2 wire.Stats) {
	t := &tally{r: r, res: r.result, steady: r.steady, end: r.end, window: max(r.result.Window, 0),
		byKey: map[[2]int]*write{}, churned: map[int]bool{}, lat: map[string][]time.Duration{}}
	if t.window == 0 {
		t.window = 1
	}
	for _, u := range r.sc.Churn {
		t.churned[u] = true
	}
	r.book.mu.Lock()
	t.writes, t.docs, t.queries = slices.Clone(r.book.writes), slices.Clone(r.book.docs), slices.Clone(r.book.queries)
	t.lags, t.busy = slices.Clone(r.book.lags), r.book.busy
	t.churn, t.cursors = maps.Clone(r.book.churn), maps.Clone(r.book.cursors)
	r.book.mu.Unlock()

	lg := t.resources(s0, s1)
	t.mutations()
	t.counters(s0, s1, s2)
	for _, c := range r.clients {
		t.client(c)
	}
	t.listQueries()
	t.res.Latency = map[string]Dist{}
	for name, ds := range t.lat {
		if len(ds) > 0 {
			t.res.Latency[name] = dist(ds)
		}
	}
	t.loadgen(lg)
}

func (t *tally) in(at time.Time) bool { return !at.Before(t.steady) && at.Before(t.end) }

func (t *tally) add(name string, d time.Duration) { t.lat[name] = append(t.lat[name], d) }

func (t *tally) resources(s0, s1 wire.Stats) Loadgen {
	t.r.samplesMu.Lock()
	samples := slices.Clone(t.r.samples)
	t.r.samplesMu.Unlock()
	var sv Server
	var lg Loadgen
	for i := range samples {
		s := &samples[i]
		s.T = math.Round(s.At.Sub(t.steady).Seconds()*1000) / 1000
		sv.PeakRSS = max(sv.PeakRSS, s.SUT.PeakRSS, s.SUT.RSS)
		sv.PeakPrivate = max(sv.PeakPrivate, s.SUT.Private)
		lg.PeakRSS = max(lg.PeakRSS, s.Loadgen.PeakRSS, s.Loadgen.RSS)
		if i > 0 {
			t.cpuPeak(&samples[i-1], s, &sv, &lg)
		}
	}
	if first, last := t.windowEnds(samples); first != nil && last != nil && last.At.After(first.At) {
		dt := last.At.Sub(first.At).Seconds()
		sv.CPUCoresAvg = (last.SUT.CPUSeconds - first.SUT.CPUSeconds) / dt
		lg.CPUCoresAvg = (last.Loadgen.CPUSeconds - first.Loadgen.CPUSeconds) / dt
		sv.RSSEnd = last.SUT.RSS
		if last.Host.TotalSeconds > first.Host.TotalSeconds {
			lg.HostBusyCoresAvg = (last.Host.BusySeconds - first.Host.BusySeconds) / dt
			lg.OtherCoresAvg = max(lg.HostBusyCoresAvg-sv.CPUCoresAvg-lg.CPUCoresAvg, 0)
		}
	}
	t.res.PerSecond = samples
	sv.GOMAXPROCS, sv.GOMEMLIMIT = s1.GOMAXPROCS, s1.GOMEMLIMIT
	sv.HeapEnd, sv.GoroutinesStart, sv.GoroutinesEnd = s1.HeapAlloc, s0.Goroutines, s1.Goroutines
	sv.AllocBytesPerS = float64(diff(s0.TotalAlloc, s1.TotalAlloc)) / t.window
	sv.MallocsPerS = float64(diff(s0.Mallocs, s1.Mallocs)) / t.window
	sv.GCCount = s1.NumGC - s0.NumGC
	sv.GCPauseTotalMs = float64(diff(s0.PauseTotalNs, s1.PauseTotalNs)) / 1e6
	sv.GCPauseP50Us, sv.GCPauseP99Us, sv.GCPauseMaxUs = pauseQuantiles(s0.GCPauses, s1.GCPauses)
	t.res.Server = sv
	return lg
}

func (t *tally) cpuPeak(p, s *sample, sv *Server, lg *Loadgen) {
	dt := s.At.Sub(p.At).Seconds()
	if dt <= 0 || s.At.Before(t.steady) || p.At.After(t.end) {
		return
	}
	sv.CPUCoresMax = max(sv.CPUCoresMax, (s.SUT.CPUSeconds-p.SUT.CPUSeconds)/dt)
	lg.CPUCoresMax = max(lg.CPUCoresMax, (s.Loadgen.CPUSeconds-p.Loadgen.CPUSeconds)/dt)
}

func (t *tally) windowEnds(samples []sample) (first, last *sample) {
	for i := range samples {
		s := &samples[i]
		if first == nil && !s.At.Before(t.steady) {
			first = s
		}
		if !s.At.After(t.end.Add(500 * time.Millisecond)) {
			last = s
		}
	}
	return first, last
}

func (t *tally) mutations() {
	m := Mutations{Busy: t.busy}
	for _, wr := range t.writes {
		if wr.status == http.StatusOK {
			t.byKey[[2]int{wr.issue, wr.version}] = wr
		}
		if t.in(wr.due) {
			t.count(&m, wr.action, "mutation")
		}
	}
	for _, d := range t.docs {
		if t.in(d.due) {
			t.count(&m, d.action, "doc_save")
		}
	}
	for _, a := range t.cursors {
		switch {
		case !t.in(a.due):
		case a.status == http.StatusNoContent:
			t.add("cursor_post", a.end.Sub(a.start))
		default:
			m.CursorFailed++
		}
	}
	t.res.Mutations = m
}

func (t *tally) count(m *Mutations, a action, latency string) {
	m.Attempted++
	switch a.status {
	case http.StatusOK:
		m.OK++
		t.okWrites++
		t.add(latency, a.end.Sub(a.start))
	case http.StatusConflict:
		m.Conflicts++
	default:
		m.Failed++
	}
}

// counters run from the window's start to the drain's end, so every
// write in it is whole.
func (t *tally) counters(s0, s1, s2 wire.Stats) {
	db := DBResult{
		Queries: diff(s0.DB.Queries, s2.DB.Queries), Execs: diff(s0.DB.Execs, s2.DB.Execs),
		Prepares: diff(s0.DB.Prepares, s2.DB.Prepares), Begins: diff(s0.DB.Begins, s2.DB.Begins),
		Commits: diff(s0.DB.Commits, s2.DB.Commits), Rollbacks: diff(s0.DB.Rollbacks, s2.DB.Rollbacks),
	}
	db.StatementsPerS = float64(diff(s0.DB.Queries+s0.DB.Execs, s1.DB.Queries+s1.DB.Execs)) / t.window
	push := PushResult{
		Events: diff(s0.Push.Events, s2.Push.Events), Pushes: diff(s0.Push.Pushes, s2.Push.Pushes),
		PushBytes: diff(s0.Push.PushBytes, s2.Push.PushBytes), Dropped: s2.Push.Dropped - s0.Push.Dropped,
		AudienceQueries: diff(s0.Push.AudienceQueries, s2.Push.AudienceQueries),
		Syncs:           diff(s0.HTTP.LiveSyncs, s2.HTTP.LiveSyncs), SyncBytes: diff(s0.HTTP.LiveSyncBytes, s2.HTTP.LiveSyncBytes),
	}
	if push.Syncs > 0 {
		push.SyncMillis = float64(diff(s0.HTTP.LiveSyncNanos, s2.HTTP.LiveSyncNanos)) / float64(push.Syncs) / 1e6
	}
	if t.okWrites > 0 {
		db.StatementsPerWrite = float64(db.Queries+db.Execs) / float64(t.okWrites)
		db.PreparesPerWrite = float64(db.Prepares) / float64(t.okWrites)
		push.PushesPerWrite = float64(push.Pushes) / float64(t.okWrites)
		push.SyncsPerWrite = float64(push.Syncs) / float64(t.okWrites)
	}
	t.res.DB, t.res.Push = db, push
}

func (t *tally) client(c *client) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t.receipts(c)
	if c.kind == "list" && !t.churned[c.user] {
		t.issueDeliveries(c)
	}
	if c.kind == "doc" {
		t.docDeliveries(c)
		t.cursorDeliveries(c)
	}
	if c.live.on && t.churned[c.user] {
		t.res.Deliveries.Unauthorized += t.shownWhileRevoked(c)
	}
	for _, s := range c.docReads {
		if t.in(s.start) {
			t.add("doc_read", s.end.Sub(s.start))
		}
	}
	for _, s := range c.pageReads {
		if t.in(s.start) {
			t.add("page_read", s.end.Sub(s.start))
		}
	}
	for _, rv := range t.churn[c.user] {
		t.membershipLatencies(c, rv)
	}
	if c.streamErr != nil {
		t.res.ClientErrors = append(t.res.ClientErrors, fmt.Sprintf("user %d stream: %v", c.user, c.streamErr))
	}
	for _, e := range c.errs {
		t.res.ClientErrors = append(t.res.ClientErrors, fmt.Sprintf("user %d: %s", c.user, e))
	}
}

func (t *tally) receipts(c *client) {
	dl := &t.res.Deliveries
	got := map[receiptKey]int{}
	for _, rc := range c.receipts {
		t.classify(c, rc)
		if rc.dependent {
			continue
		}
		got[receiptKey{rc.island, rc.causeID, rc.causeV}]++
	}
	for k, n := range got {
		if n > 1 && k.island != wire.ScreenIsland {
			dl.Duplicates += n - 1
		}
	}
}

func (t *tally) classify(c *client, rc receipt) {
	dl := &t.res.Deliveries
	switch {
	case strings.HasPrefix(rc.island, wire.IssueIsland):
		issue := wire.Int(rc.attrs, "issue")
		if c.kind != "list" || fixture.ProjectOfIssue(issue) != c.project {
			dl.Misrouted++
		}
		if rc.causeID != issue || rc.dependent {
			dl.DependentRows++
		}
		dl.Unauthorized += t.unauthorized(c, rc)
	case strings.HasPrefix(rc.island, wire.DocIsland), strings.HasPrefix(rc.island, wire.CursorIsland):
		if c.kind != "doc" {
			dl.Misrouted++
		}
	}
}

// unauthorized counts sends decided after a revoke's ack and before the
// grant went out.
func (t *tally) unauthorized(c *client, rc receipt) int {
	wr := t.byKey[[2]int{rc.causeID, rc.causeV}]
	if wr == nil || !t.churned[c.user] {
		return 0
	}
	n := 0
	for _, rv := range t.churn[c.user] {
		if wr.start.After(rv.ack) && rc.at.Before(rv.grantStart) {
			n++
		}
	}
	return n
}

func (t *tally) issueDeliveries(c *client) {
	dl := &t.res.Deliveries
	for _, wr := range t.writes {
		if wr.status != http.StatusOK || wr.project != c.project || wr.writer == c.user {
			continue
		}
		dl.Expected++
		rc, seen := c.arrival(wire.IssueIsland+itoa(wr.issue), wr.version)
		switch {
		case rc != nil:
			dl.Delivered++
			if !seen {
				dl.Superseded++
			}
			t.visible(c, wr, rc.at)
			if c.live.on && !c.slow && t.in(wr.due) {
				t.liveParts(c, wr, rc)
			}
		case c.inGap(wr.start):
			dl.MissedGap++
		case c.slow:
			dl.MissedSlow++
		default:
			dl.Missed++
		}
	}
}

func (t *tally) visible(c *client, wr *write, at time.Time) {
	switch {
	case !t.in(wr.due):
	case c.slow:
		t.add("time_to_visible_issue_slow_clients", at.Sub(wr.start))
	default:
		t.add("time_to_visible_issue", at.Sub(wr.start))
	}
}

// arrival is the first fragment showing island at v or later; a reader
// may skip a version, as every delivery coalesces.
func (c *client) arrival(island string, v int) (first *receipt, seen bool) {
	for i := range c.receipts {
		rc := &c.receipts[i]
		if rc.island != island || rc.version < v {
			continue
		}
		if first == nil {
			first = rc
		}
		if rc.version == v {
			return first, true
		}
	}
	return first, false
}

// liveParts splits a live delivery's time to visible into write, mark,
// queue and sync parts.
func (t *tally) liveParts(c *client, wr *write, rc *receipt) {
	i, _ := slices.BinarySearchFunc(c.live.marks, wr.end, func(m, end time.Time) int { return m.Compare(end) })
	mark := rc.sent
	if i < len(c.live.marks) && c.live.marks[i].Before(rc.sent) {
		mark = c.live.marks[i]
	}
	t.add("live_part_write", wr.end.Sub(wr.start))
	t.add("live_part_mark", max(0, mark.Sub(wr.end)))
	t.add("live_part_queue", max(0, rc.sent.Sub(mark)))
	t.add("live_part_sync", rc.at.Sub(rc.sent))
}

func (t *tally) shownWhileRevoked(c *client) int {
	n := 0
	for _, s := range c.live.shows {
		for _, rv := range t.churn[c.user] {
			if s.rows > 0 && s.sent.After(rv.ack) && s.at.Before(rv.grantStart) {
				n += s.rows
			}
		}
	}
	return n
}

// inGap: a push queued just before the drop dies with the stream.
func (c *client) inGap(at time.Time) bool {
	for _, g := range c.gaps {
		if !at.Before(g[0].Add(-2*time.Second)) && at.Before(g[1]) {
			return true
		}
	}
	return false
}

func (t *tally) docDeliveries(c *client) {
	dl := &t.res.Deliveries
	for _, d := range t.docs {
		if d.status != http.StatusOK || d.doc != c.doc || d.editor == c.user {
			continue
		}
		dl.DocExpected++
		rc, seen := c.arrival(wire.DocIsland+itoa(d.doc), d.revision)
		if rc != nil {
			dl.DocDelivered++
			if !seen {
				dl.DocSuperseded++
			}
		}
		if !t.in(d.due) {
			continue
		}
		if rc != nil {
			t.add("time_to_doc_notice", rc.at.Sub(d.start))
		}
		if at, ok := c.firstDocVisible(d.revision, d.start); ok {
			t.add("time_to_visible_doc", at.Sub(d.start))
		}
	}
}

func (c *client) firstDocVisible(rev int, start time.Time) (time.Time, bool) {
	for _, v := range c.docVisible {
		if v.id >= rev && v.at.After(start) {
			return v.at, true
		}
	}
	return time.Time{}, false
}

func (t *tally) cursorDeliveries(c *client) {
	dl := &t.res.Deliveries
	for k, a := range t.cursors {
		peer := t.r.clients[k[0]-1]
		if a.status != http.StatusNoContent || peer.kind != "doc" || peer.doc != c.doc || peer.user == c.user {
			continue
		}
		dl.CursorExpected++
		rc, seen := c.arrival(wire.CursorIsland+itoa(k[0]), k[1])
		if rc == nil {
			continue
		}
		dl.CursorDelivered++
		if !seen {
			dl.CursorSuperseded++
		}
		if t.in(a.due) {
			t.add("time_to_visible_cursor", rc.at.Sub(a.start))
		}
	}
}

func (t *tally) membershipLatencies(c *client, rv revocation) {
	for _, v := range c.revokeVisible {
		if !v.at.Before(rv.ack.Add(-time.Second)) && v.at.Before(rv.grantStart) {
			t.add("revoke_visible", v.at.Sub(rv.ack))
			break
		}
	}
	for _, v := range c.refreshVisible {
		if v.at.After(rv.grantStart) {
			t.add("grant_visible", v.at.Sub(rv.grantStart))
			break
		}
	}
}

func (t *tally) listQueries() {
	var q QueryResult
	bytesTotal, n := 0, 0
	for _, x := range t.queries {
		if !t.in(x.due) {
			continue
		}
		q.Attempted++
		if x.status != http.StatusOK || x.err != "" {
			q.Failed++
			continue
		}
		q.Rows += x.rows
		q.Leaks += x.leaks
		q.Wrong += x.wrong
		bytesTotal += x.bytes
		n++
		t.add("list_query", x.end.Sub(x.start))
	}
	if n > 0 {
		q.BytesAvg = bytesTotal / n
	}
	t.res.Queries = q
}

func (t *tally) loadgen(lg Loadgen) {
	lg.HostCPUs = runtime.NumCPU()
	lg.ScheduleLag = dist(t.lags)
	spare := lg.HostCPUs - t.res.Server.GOMAXPROCS
	switch {
	case lg.CPUCoresMax > 0.85*float64(max(spare, 1)):
		lg.Saturated = true
		lg.SaturationNote = fmt.Sprintf("load generator peaked at %.2f cores of the %d not given to the SUT", lg.CPUCoresMax, spare)
	case lg.ScheduleLag.P99 > 50:
		lg.Saturated = true
		lg.SaturationNote = fmt.Sprintf("schedule lag p99 %.1fms: actions left late", lg.ScheduleLag.P99)
	}
	t.res.Loadgen = lg
}
