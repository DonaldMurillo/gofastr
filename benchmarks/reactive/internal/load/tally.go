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

// receiptKey names one pushed fragment by its island and the write that
// caused it.
type receiptKey struct {
	island string
	id, v  int
}

// account fills r.result from the ledger, the clients' receipts and the
// SUT's counters at the start of the window (s0), its end (s1) and after
// the drain (s2).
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

// resources fills the SUT's resource use over the steady window and
// returns the load generator's, to finish once its lag is known.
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

// cpuPeak raises the peak CPU rates with the interval from p to s when it
// overlaps the steady window.
func (t *tally) cpuPeak(p, s *sample, sv *Server, lg *Loadgen) {
	dt := s.At.Sub(p.At).Seconds()
	if dt <= 0 || s.At.Before(t.steady) || p.At.After(t.end) {
		return
	}
	sv.CPUCoresMax = max(sv.CPUCoresMax, (s.SUT.CPUSeconds-p.SUT.CPUSeconds)/dt)
	lg.CPUCoresMax = max(lg.CPUCoresMax, (s.Loadgen.CPUSeconds-p.Loadgen.CPUSeconds)/dt)
}

// windowEnds is the first sample in the steady window and the last one
// taken by half a second after it.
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

// counters fills the database and push numbers, counted from the start of
// the window to the end of the drain so every write in it is whole.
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

// client checks everything c received against what it should have.
func (t *tally) client(c *client) {
	c.mu.Lock()
	defer c.mu.Unlock()
	got := t.receipts(c)
	if c.kind == "list" && !t.churned[c.user] {
		t.issueDeliveries(c, got)
	}
	if c.kind == "doc" {
		t.docDeliveries(c, got)
		t.cursorDeliveries(c, got)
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

// receipts indexes what c received, counting fragments that arrived twice
// or reached a screen they do not belong to.
func (t *tally) receipts(c *client) map[receiptKey][]time.Time {
	dl := &t.res.Deliveries
	got := map[receiptKey][]time.Time{}
	for _, rc := range c.receipts {
		t.classify(c, rc)
		if rc.dependent {
			continue
		}
		k := receiptKey{rc.island, rc.causeID, rc.causeV}
		got[k] = append(got[k], rc.at)
	}
	for k, ts := range got {
		if len(ts) > 1 && k.island != wire.ScreenIsland {
			dl.Duplicates += len(ts) - 1
		}
	}
	return got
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

// unauthorized counts the revocations rc broke. The server decided to send
// the row between the write's start and its arrival. When that whole span
// falls after the revoke was acknowledged and before the grant was even
// sent, the user had no access when the decision was made.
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

// issueDeliveries checks that every successful write to c's project by
// someone else reached c.
func (t *tally) issueDeliveries(c *client, got map[receiptKey][]time.Time) {
	dl := &t.res.Deliveries
	for _, wr := range t.writes {
		if wr.status != http.StatusOK || wr.project != c.project || wr.writer == c.user {
			continue
		}
		dl.Expected++
		ts := got[receiptKey{wire.IssueIsland + itoa(wr.issue), wr.issue, wr.version}]
		var rc *receipt
		if c.live.on {
			rc = c.firstLiveAtLeast(wire.IssueIsland+itoa(wr.issue), wr.version)
			ts = nil
			if rc != nil {
				ts = []time.Time{rc.at}
			}
		}
		switch {
		case len(ts) > 0:
			dl.Delivered++
			t.visible(c, wr, ts[0])
			if rc != nil && !c.slow && t.in(wr.due) {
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

// firstAtLeast is when a live client first showed island at version v or
// later. A live sync reads the newest row, so a reader that was marked
// stale by two quick writes shows the second and never the first: the
// first counts as delivered when the second arrived.
func (c *client) firstAtLeast(island string, v int) []time.Time {
	if rc := c.firstLiveAtLeast(island, v); rc != nil {
		return []time.Time{rc.at}
	}
	return nil
}

func (c *client) firstLiveAtLeast(island string, v int) *receipt {
	for i := range c.receipts {
		rc := &c.receipts[i]
		if !rc.dependent && rc.island == island && rc.causeV >= v {
			return rc
		}
	}
	return nil
}

// liveParts splits a live delivery's time to visible: the write until its
// answer (live_part_write), the answer until the first stale mark after
// it (live_part_mark: the bus and the stale window), that mark until the
// sync that showed the row left (live_part_queue: the client's gap and a
// sync already in flight), and that sync's round trip (live_part_sync).
// A sync that left before the mark counts as no wait.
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

// shownWhileRevoked counts the rows a live client was shown by a sync that
// started after its membership was revoked and answered before the grant
// was sent. Such a sync read after the revoke committed, so it must show
// none.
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

// inGap reports whether a push at at fell while c had no stream. A push
// queued just before the drop dies with the stream.
func (c *client) inGap(at time.Time) bool {
	for _, g := range c.gaps {
		if !at.Before(g[0].Add(-2*time.Second)) && at.Before(g[1]) {
			return true
		}
	}
	return false
}

func (t *tally) docDeliveries(c *client, got map[receiptKey][]time.Time) {
	dl := &t.res.Deliveries
	for _, d := range t.docs {
		if d.status != http.StatusOK || d.doc != c.doc || d.editor == c.user {
			continue
		}
		dl.DocExpected++
		ts := got[receiptKey{wire.DocIsland + itoa(d.doc), d.doc, d.revision}]
		if c.live.on {
			ts = c.firstAtLeast(wire.DocIsland+itoa(d.doc), d.revision)
		}
		if len(ts) > 0 {
			dl.DocDelivered++
		}
		if !t.in(d.due) {
			continue
		}
		if len(ts) > 0 {
			t.add("time_to_doc_notice", ts[0].Sub(d.start))
		}
		if at, ok := c.firstDocVisible(d.revision, d.start); ok {
			t.add("time_to_visible_doc", at.Sub(d.start))
		}
	}
}

// firstDocVisible is when c first showed revision rev or a later one
// after start.
func (c *client) firstDocVisible(rev int, start time.Time) (time.Time, bool) {
	for _, v := range c.docVisible {
		if v.id >= rev && v.at.After(start) {
			return v.at, true
		}
	}
	return time.Time{}, false
}

func (t *tally) cursorDeliveries(c *client, got map[receiptKey][]time.Time) {
	dl := &t.res.Deliveries
	for k, a := range t.cursors {
		peer := t.r.clients[k[0]-1]
		if a.status != http.StatusNoContent || peer.kind != "doc" || peer.doc != c.doc || peer.user == c.user {
			continue
		}
		dl.CursorExpected++
		ts := got[receiptKey{wire.CursorIsland + itoa(k[0]), k[0], k[1]}]
		if len(ts) == 0 {
			continue
		}
		dl.CursorDelivered++
		if t.in(a.due) {
			t.add("time_to_visible_cursor", ts[0].Sub(a.start))
		}
	}
}

// membershipLatencies records how long c took to show the revoke and the
// grant of one revocation.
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

// loadgen finishes the load generator's record and flags it when it may
// have run short of CPU or fallen behind its schedule.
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
