package load

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/fixture"
	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/procstat"
	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/wire"
	"github.com/DonaldMurillo/gofastr/internal/fileperm"
)

// Options configure a run.
type Options struct {
	Out       string // results directory
	Work      string // scratch directory for databases and logs
	Delivery  string
	Label     string
	Warmup    time.Duration
	Steady    time.Duration
	OpsReps   int
	Limits    Limits
	SUTBinary string
	// SUTArgs are extra flags for the SUT, such as its live window.
	SUTArgs []string
	// Profile saves the SUT's CPU profile over the measured window and its
	// allocation profile at both ends of it, beside the results.
	Profile bool
	// ClientGap replaces the live client's 100 ms gap between syncs (WIN
	// in live.js), to measure what it costs; 0 keeps the browser's.
	ClientGap time.Duration
	// ClientRule replaces it with a rule: "adaptive" (as long as the last
	// sync took, at most 100 ms) or "flight" (20 ms, or 100 ms when a mark
	// arrived while the last sync was in flight).
	ClientRule string
	Scenarios  []Scenario
	Log        func(format string, args ...any)
}

// Run executes every scenario and writes one JSON file per scenario, a
// summary and a report into Out.
func Run(ctx context.Context, o Options) error {
	if err := os.MkdirAll(o.Out, 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(o.Work, 0o700); err != nil {
		return err
	}
	if o.SUTBinary == "" {
		bin, err := BuildSUT(ctx, o.Work)
		if err != nil {
			return err
		}
		o.SUTBinary = bin
	}
	env := describeEnv(o)
	if err := writeJSON(filepath.Join(o.Out, "env.json"), env); err != nil {
		return err
	}
	var results []*Result
	for _, sc := range o.Scenarios {
		o.Log("scenario %s", sc.Name)
		r := runScenario(ctx, o, sc)
		results = append(results, r)
		if err := writeJSON(filepath.Join(o.Out, sc.Name+".json"), r); err != nil {
			return err
		}
		o.Log("  %s: %s", sc.Name, r.headline())
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	if err := writeJSON(filepath.Join(o.Out, "summary.json"), summarize(env, results)); err != nil {
		return err
	}
	return fileperm.WriteOwnerOnly(filepath.Join(o.Out, "REPORT.md"), []byte(report(env, results)))
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return fileperm.WriteOwnerOnly(path, append(b, '\n'))
}

// book is the shared ledger of every action the load generator took.
type book struct {
	mu      sync.Mutex
	writes  []*write
	docs    []*docWrite
	cursors map[[2]int]*action // (user, seq)
	queries []*query
	churn   map[int][]revocation
	lags    []time.Duration
	busy    int
}

type action struct {
	due, start, end time.Time
	status          int
	err             string
}

type write struct {
	action
	writer, issue, project, version int
	field, value                    string
}

type docWrite struct {
	action
	editor, doc, revision int
}

type query struct {
	action
	user, project int
	view          string
	rows, bytes   int
	leaks, wrong  int
}

// revocation is one window in which a churned user had no membership:
// from the revoke's acknowledgement to the moment the grant was sent.
type revocation struct {
	ack, grantStart, grantAck time.Time
}

// skip counts a slot skipped because the previous action was pending.
func (b *book) skip() {
	b.mu.Lock()
	b.busy++
	b.mu.Unlock()
}

func (b *book) lag(d time.Duration) {
	b.mu.Lock()
	b.lags = append(b.lags, d)
	b.mu.Unlock()
}

type sample struct {
	At        time.Time       `json:"-"`
	T         float64         `json:"t"`
	SUT       procstat.Sample `json:"sut"`
	Loadgen   procstat.Sample `json:"loadgen"`
	Host      procstat.Host   `json:"host"`
	DownBytes int64           `json:"down_bytes"`
	UpBytes   int64           `json:"up_bytes"`
}

type run struct {
	o         Options
	sc        Scenario
	sut       *sutProc
	tr        *countingTransport
	clients   []*client // index user-1
	book      book
	start     time.Time
	steady    time.Time
	end       time.Time
	actors    sync.WaitGroup
	samples   []sample
	samplesMu sync.Mutex
	result    *Result
	admin     *http.Client
}

func runScenario(parent context.Context, o Options, sc Scenario) *Result {
	r := &run{o: o, sc: sc, book: book{cursors: map[[2]int]*action{}, churn: map[int][]revocation{}}}
	r.result = &Result{Scenario: sc, Label: o.Label, Delivery: o.Delivery}
	if why := sc.pendingOn(o.Delivery); why != "" {
		r.result.Status = "pending"
		r.result.Notes = append(r.result.Notes, why)
		return r.result
	}
	r.noteOptions()
	dir := filepath.Join(o.Work, sc.Name)
	_ = os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return r.failed(err)
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	extra := o.SUTArgs
	if o.Profile {
		extra = append(slices.Clone(extra), "-pprof", "127.0.0.1:0")
	}
	p, err := startSUT(ctx, o.SUTBinary, dir, o.Delivery, o.Limits, extra)
	if err != nil {
		return r.failed(err)
	}
	r.sut = p
	defer p.stop()
	r.result.Limits = p.limits
	r.tr = newCountingTransport()
	defer r.tr.CloseIdleConnections()
	r.admin = &http.Client{Transport: r.tr, Timeout: 30 * time.Second}

	if err := r.connectAll(ctx); err != nil {
		return r.failed(err)
	}
	if sc.Ops {
		r.runOps(ctx)
	} else {
		r.runLoad(ctx)
	}
	if err := p.crashed(); err != nil {
		r.result.Errors = append(r.result.Errors, err.Error())
	}
	if peak, err := p.peakCommit(); err != nil {
		r.result.Errors = append(r.result.Errors, "memory cap peak: "+err.Error())
	} else {
		r.result.Limits.MemoryCapPeakCommit = peak
	}
	for _, c := range r.clients {
		c.disconnect()
	}
	cancel()
	if r.result.Status == "" {
		r.result.judge()
		r.result.Status = "ok"
		if len(r.result.Errors) > 0 || len(r.result.Violations) > 0 {
			r.result.Status = "failed"
		}
	}
	return r.result
}

func (r *run) failed(err error) *Result {
	r.result.Status = "failed"
	r.result.Errors = append(r.result.Errors, err.Error())
	return r.result
}

func (r *run) kindOf(user int) string {
	if _, ok := fixture.Contenders(r.sc.Contention)[user]; ok {
		return "issue"
	}
	if r.sc.DocClients && user > 60 {
		return "doc"
	}
	return "list"
}

// connectAll signs every client in, loads its screen and opens its
// stream, ten at a time.
func (r *run) connectAll(ctx context.Context) error {
	r.clients = make([]*client, fixture.Users)
	for u := 1; u <= fixture.Users; u++ {
		c, err := newClient(r.sut.root(), r.tr, u, r.kindOf(u))
		if err != nil {
			return err
		}
		for _, s := range r.sc.Slow {
			c.slow = c.slow || s == u
		}
		c.live.gap, c.live.rule = r.o.ClientGap, r.o.ClientRule
		r.clients[u-1] = c
	}
	sem := make(chan struct{}, 10)
	errs := make(chan error, fixture.Users)
	var wg sync.WaitGroup
	for _, c := range r.clients {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			if err := r.open(ctx, c); err != nil {
				errs <- fmt.Errorf("connect user %d: %w", c.user, err)
			}
		}()
	}
	wg.Wait()
	close(errs)
	return <-errs
}

// open signs c in, reads its screen and opens its stream.
func (r *run) open(ctx context.Context, c *client) error {
	if err := c.login(ctx); err != nil {
		return err
	}
	if err := c.loadPage(ctx); err != nil {
		return err
	}
	return c.connect(ctx, r.onScreen(ctx))
}

// onScreen reacts to a pushed state change the way a tab would: a grant
// or refresh rereads the screen, a document notice reads the snapshot.
func (r *run) onScreen(ctx context.Context) func(*client, string) {
	return func(c *client, state string) {
		switch state {
		case wire.ScreenRefresh:
			go func() {
				if err := c.loadPage(ctx); err != nil && ctx.Err() == nil {
					c.fail("refresh: %v", err)
					return
				}
				c.mu.Lock()
				c.refreshVisible = append(c.refreshVisible, stamp{0, time.Now()})
				c.mu.Unlock()
			}()
		case "doc":
			go c.fetchDoc(ctx)
		}
	}
}

func (r *run) sample() {
	s := sample{At: time.Now(), DownBytes: r.tr.down.Load(), UpBytes: r.tr.up.Load()}
	s.SUT, _ = procstat.Of(r.sut.pid)
	s.Loadgen, _ = procstat.Self()
	s.Host, _ = procstat.System()
	r.samplesMu.Lock()
	r.samples = append(r.samples, s)
	r.samplesMu.Unlock()
}

// sampleEvery records a sample each second until stop closes.
func (r *run) sampleEvery(stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	t := time.NewTicker(time.Second)
	defer t.Stop()
	r.sample()
	for {
		select {
		case <-stop:
			r.sample()
			return
		case <-t.C:
			r.sample()
		}
	}
}

// schedule runs fn at start+phase+n*interval until end. A slot whose due
// time passes while the previous call is still running is skipped and
// counted busy, as a real tab with one outstanding action would.
func (r *run) schedule(ctx context.Context, rate float64, phase time.Duration, fn func(n int, due time.Time)) {
	if rate <= 0 {
		return
	}
	interval := time.Duration(float64(time.Second) / rate)
	r.actors.Add(1)
	go func() {
		defer r.actors.Done()
		var prevEnd time.Time
		for n := 0; ; n++ {
			due := r.start.Add(phase + time.Duration(n)*interval)
			switch {
			case !due.Before(r.end):
				return
			case prevEnd.After(due):
				r.book.skip()
			case !sleepUntil(ctx, due):
				return
			default:
				r.book.lag(time.Since(due))
				fn(n, due)
				prevEnd = time.Now()
			}
		}
	}()
}

// sleepUntil waits for t and reports false if ctx ended first.
func sleepUntil(ctx context.Context, t time.Time) bool {
	wait := time.Until(t)
	if wait <= 0 {
		return true
	}
	select {
	case <-time.After(wait):
		return true
	case <-ctx.Done():
		return false
	}
}

func (r *run) runLoad(ctx context.Context) {
	r.start = time.Now().Add(500 * time.Millisecond)
	r.steady = r.start.Add(r.o.Warmup)
	r.end = r.steady.Add(r.o.Steady)
	stopSampling := make(chan struct{})
	sampled := make(chan struct{})
	go r.sampleEvery(stopSampling, sampled)
	r.startActors(ctx)

	// Counters bracket the steady window; the drain after it is counted
	// in the statement totals (it finishes the window's work) but not in
	// the rates.
	time.Sleep(time.Until(r.steady))
	profiled := r.profileWindow(ctx)
	s0, err0 := r.sut.stats(ctx)
	down0, up0 := r.tr.down.Load(), r.tr.up.Load()
	t0 := time.Now()
	time.Sleep(time.Until(r.end))
	s1, err1 := r.sut.stats(ctx)
	down1, up1 := r.tr.down.Load(), r.tr.up.Load()
	t1 := time.Now()
	r.profileEnd(ctx, profiled)
	r.actors.Wait()
	drained := r.drain(ctx)
	s2, err2 := r.sut.stats(ctx)
	close(stopSampling)
	<-sampled
	for _, err := range []error{err0, err1, err2} {
		if err != nil {
			r.result.Errors = append(r.result.Errors, "stats: "+err.Error())
		}
	}
	r.result.Window = t1.Sub(t0).Seconds()
	r.result.DrainSeconds = drained.Seconds()
	r.result.Wire = Wire{DownBytes: down1 - down0, UpBytes: up1 - up0,
		DownPerSecond: float64(down1-down0) / r.result.Window, UpPerSecond: float64(up1-up0) / r.result.Window}
	r.account(s0, s1, s2)
	r.verify(ctx)
}

// startActors schedules every action the scenario asks for.
func (r *run) startActors(ctx context.Context) {
	sc := r.sc
	for w := 1; w <= sc.Writers; w++ {
		c := r.clients[w-1]
		phase := time.Duration(0)
		if !sc.Burst {
			phase = time.Duration(float64(time.Second) / sc.WriteRate * float64(w-1) / float64(sc.Writers))
		}
		r.schedule(ctx, sc.WriteRate, phase, func(n int, due time.Time) { r.writeIssue(ctx, c, n, due) })
	}
	if sc.DocClients {
		r.startDocActors(ctx)
	}
	for u, i := range fixture.Contenders(sc.Contention) {
		c := r.clients[u-1]
		r.schedule(ctx, sc.WriteRate, 0, func(n int, due time.Time) { r.contend(ctx, c, n+i, due) })
	}
	for i := 0; i < sc.QueryClients; i++ {
		c := r.clients[sc.Writers+i]
		phase := time.Duration(float64(time.Second) / sc.QueryRate * float64(i) / float64(sc.QueryClients))
		r.schedule(ctx, sc.QueryRate, phase, func(n int, due time.Time) { r.listQuery(ctx, c, n, due) })
	}
	for i, u := range sc.Churn {
		phase := sc.ChurnPeriod * time.Duration(i) / time.Duration(len(sc.Churn))
		c := r.clients[u-1]
		r.schedule(ctx, float64(time.Second)/float64(sc.ChurnPeriod), phase, func(n int, due time.Time) { r.churn(ctx, c, due) })
	}
	for i, u := range sc.Reconnect {
		phase := sc.ReconnectEvery * time.Duration(i) / time.Duration(len(sc.Reconnect))
		c := r.clients[u-1]
		r.schedule(ctx, float64(time.Second)/float64(sc.ReconnectEvery), phase, func(n int, due time.Time) { r.reconnect(ctx, c) })
	}
}

// startDocActors makes the first client on each document its editor and
// has every document client post its caret.
func (r *run) startDocActors(ctx context.Context) {
	editors := map[int]bool{}
	for i, c := range r.clients {
		if c.kind != "doc" {
			continue
		}
		phase := time.Duration(i%10) * 10 * time.Millisecond
		if !editors[c.doc] {
			editors[c.doc] = true
			r.schedule(ctx, r.sc.DocEditRate, phase, func(n int, due time.Time) { r.writeDoc(ctx, c, due) })
		}
		r.schedule(ctx, r.sc.CursorRate, phase+3*time.Millisecond, func(n int, due time.Time) { r.postCursor(ctx, c, n, due) })
	}
}

// drain waits until no client that reads at full speed has received an
// event for a second, or 20s pass.
func (r *run) drain(ctx context.Context) time.Duration {
	start := time.Now()
	for time.Since(start) < 20*time.Second && ctx.Err() == nil {
		quiet := true
		for _, c := range r.clients {
			c.mu.Lock()
			busy := !c.slow && (time.Since(c.lastEvent) < time.Second || c.fetching || c.liveBusy())
			c.mu.Unlock()
			if busy {
				quiet = false
				break
			}
		}
		if quiet {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	return time.Since(start)
}

func (r *run) writeIssue(ctx context.Context, c *client, n int, due time.Time) {
	issue := fixture.WriterIssue(c.user)
	field, value := fixture.WriteAction(n)
	c.mu.Lock()
	version := c.rows[issue].Version
	c.mu.Unlock()
	w := &write{writer: c.user, issue: issue, project: fixture.ProjectOfIssue(issue), version: version + 1, field: field, value: value}
	w.due, w.start = due, time.Now()
	r.book.mu.Lock()
	r.book.writes = append(r.book.writes, w)
	r.book.mu.Unlock()
	code, b, err := c.call(ctx, "POST", "/api/issues/"+strconv.Itoa(issue), map[string]any{"field": field, "value": value, "version": version})
	r.book.mu.Lock()
	w.end, w.status = time.Now(), code
	if err != nil {
		w.err = err.Error()
	}
	r.book.mu.Unlock()
	if err != nil || code != http.StatusOK {
		return
	}
	var resp struct{ HTML string }
	if json.Unmarshal(b, &resp) == nil {
		c.mu.Lock()
		c.applyRow(wire.Attrs(resp.HTML))
		c.mu.Unlock()
	}
}

// contend sets the contended issue's status or priority through the live
// mutation, as a click on the issue screen does: the page shows the new
// value at once and the answer confirms it or, on a 409, hands back the
// value another writer set first.
func (r *run) contend(ctx context.Context, c *client, n int, due time.Time) {
	field, value := fixture.WriteAction(n)
	w := &write{writer: c.user, issue: c.issue, project: c.project, field: field, value: value}
	w.due, w.start = due, time.Now()
	r.book.mu.Lock()
	r.book.writes = append(r.book.writes, w)
	r.book.mu.Unlock()
	res := c.write(ctx, "issues", strconv.Itoa(c.issue), field, value)
	r.book.mu.Lock()
	w.end, w.status, w.version = time.Now(), res.status, res.version
	if res.err != nil {
		w.err = res.err.Error()
	}
	r.book.mu.Unlock()
}

func (r *run) writeDoc(ctx context.Context, c *client, due time.Time) {
	c.mu.Lock()
	rev := c.docRev
	c.mu.Unlock()
	w := &docWrite{editor: c.user, doc: c.doc, revision: rev + 1}
	w.due, w.start = due, time.Now()
	r.book.mu.Lock()
	r.book.docs = append(r.book.docs, w)
	r.book.mu.Unlock()
	code, b, err := c.call(ctx, "POST", "/api/documents/"+strconv.Itoa(c.doc), map[string]any{"body": fixture.DocBody(c.doc, rev+1), "revision": rev})
	r.book.mu.Lock()
	w.end, w.status = time.Now(), code
	if err != nil {
		w.err = err.Error()
	}
	r.book.mu.Unlock()
	if err == nil && code == http.StatusOK {
		var resp struct{ Revision int }
		if json.Unmarshal(b, &resp) == nil {
			c.mu.Lock()
			if resp.Revision > c.docRev {
				c.docRev = resp.Revision
			}
			c.mu.Unlock()
		}
	} else if code == http.StatusConflict {
		c.fetchDoc(ctx)
	}
}

func (r *run) postCursor(ctx context.Context, c *client, n int, due time.Time) {
	seq := n + 1
	a := &action{due: due, start: time.Now()}
	r.book.mu.Lock()
	r.book.cursors[[2]int{c.user, seq}] = a
	r.book.mu.Unlock()
	code, _, err := c.call(ctx, "POST", "/api/cursor", map[string]int{"doc": c.doc, "pos": seq * 7 % 4000, "seq": seq})
	r.book.mu.Lock()
	a.end, a.status = time.Now(), code
	if err != nil {
		a.err = err.Error()
	}
	r.book.mu.Unlock()
}

var views = []string{"blocked", "priority", "open", "mine"}

func (r *run) listQuery(ctx context.Context, c *client, n int, due time.Time) {
	q := &query{user: c.user, project: c.project, view: views[n%len(views)]}
	q.due, q.start = due, time.Now()
	code, b, err := c.call(ctx, "GET", "/api/issues?project="+strconv.Itoa(c.project)+"&view="+q.view, nil)
	q.end, q.status, q.bytes = time.Now(), code, len(b)
	switch {
	case err != nil:
		q.err = err.Error()
	case code == http.StatusOK:
		q.check(c, b)
	}
	r.book.mu.Lock()
	r.book.queries = append(r.book.queries, q)
	r.book.mu.Unlock()
}

// check counts the rows of a list response, the ones c may not see and
// the ones that fail the view's own filter.
func (q *query) check(c *client, body []byte) {
	var resp struct {
		Issues []struct {
			ID, Project, Assignee int
			OpenBlockers          int   `json:"open_blockers"`
			BlockedBy             []int `json:"blocked_by"`
		}
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		q.err = err.Error()
	}
	team := fixture.ProjectTeam(c.project)
	member := fixture.PrimaryTeam(c.user) == team || fixture.SecondaryTeam(c.user) == team
	for _, is := range resp.Issues {
		q.rows++
		if is.Project != c.project || !member {
			q.leaks++
		}
		if q.view == "blocked" && is.OpenBlockers == 0 || q.view == "mine" && is.Assignee != c.user {
			q.wrong++
		}
	}
}

// churn takes away the membership behind c's screen, waits half a
// period, and gives it back.
func (r *run) churn(ctx context.Context, c *client, due time.Time) {
	team := fixture.ProjectTeam(c.project)
	set := func(member bool) error {
		b, _ := json.Marshal(map[string]any{"user": c.user, "team": team, "member": member})
		req, err := http.NewRequestWithContext(ctx, "POST", r.sut.root()+"/__bench/membership", stringsReader(b))
		if err != nil {
			return err
		}
		res, err := r.admin.Do(req)
		if err != nil {
			return err
		}
		res.Body.Close()
		if res.StatusCode != http.StatusNoContent {
			return fmt.Errorf("membership: status %d", res.StatusCode)
		}
		return nil
	}
	if err := set(false); err != nil {
		c.fail("revoke: %v", err)
		return
	}
	rv := revocation{ack: time.Now()}
	select {
	case <-time.After(r.sc.ChurnPeriod / 2):
	case <-ctx.Done():
	}
	rv.grantStart = time.Now()
	err := set(true)
	rv.grantAck = time.Now()
	if err != nil {
		c.fail("grant: %v", err)
	}
	r.book.mu.Lock()
	r.book.churn[c.user] = append(r.book.churn[c.user], rv)
	r.book.mu.Unlock()
}

// reconnect drops the stream, reopens it, and reads the screen again so
// anything pushed in the gap is recovered by a fresh read.
func (r *run) reconnect(ctx context.Context, c *client) {
	closed := time.Now()
	c.disconnect()
	select {
	case <-time.After(500 * time.Millisecond):
	case <-ctx.Done():
		return
	}
	err := c.connect(ctx, r.onScreen(ctx))
	c.mu.Lock()
	live := c.live.on
	c.mu.Unlock()
	// A live page resyncs every region on the new stream's first frame,
	// as the browser does; it reads no page.
	if err == nil && !live {
		err = c.loadPage(ctx)
	}
	c.mu.Lock()
	c.gaps = append(c.gaps, [2]time.Time{closed, time.Now()})
	c.mu.Unlock()
	if err != nil {
		c.fail("reconnect: %v", err)
	}
}

func describeEnv(o Options) Env {
	e := Env{
		Label: o.Label, Delivery: o.Delivery, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, GoVersion: runtime.Version(),
		HostCPUs: runtime.NumCPU(), CPUModel: cpuModel(), Started: time.Now().UTC().Format(time.RFC3339),
		Warmup: o.Warmup.String(), Steady: o.Steady.String(), Limits: o.Limits, Commit: gitCommit(),
		Users: fixture.Users, Teams: fixture.Teams, Projects: fixture.Projects, IssuesPerProject: fixture.IssuesPerProject,
		HostMemory: hostMemory(), ClockStepMicros: clockStep(), Database: "SQLite (modernc, pure Go), WAL, synchronous=NORMAL, file on local disk, pool of 4",
	}
	return e
}

// clockStep finds the smallest nonzero step of the monotonic clock.
func clockStep() float64 {
	least := time.Hour
	for range 1_000_000 {
		a := time.Now()
		if d := time.Since(a); d > 0 && d < least {
			least = d
		}
	}
	return float64(least) / float64(time.Microsecond)
}

// profileWindow starts the CPU profile over the measured window and saves
// the allocation profile at its start. The returned channel closes when
// the CPU profile is saved.
func (r *run) profileWindow(ctx context.Context) chan struct{} {
	done := make(chan struct{})
	if !r.o.Profile || r.sut.pprof == "" {
		close(done)
		return done
	}
	base := filepath.Join(r.o.Out, r.sc.Name)
	r.profileErr(r.sut.profile(ctx, "allocs", base+".allocs0.pprof"))
	go func() {
		defer close(done)
		secs := max(1, int(r.o.Steady.Round(time.Second)/time.Second))
		r.profileErr(r.sut.profile(ctx, "profile?seconds="+strconv.Itoa(secs), base+".cpu.pprof"))
	}()
	return done
}

// profileEnd saves the allocation profile at the window's end and waits
// for the CPU profile; diff the two allocation profiles with -base.
func (r *run) profileEnd(ctx context.Context, cpu chan struct{}) {
	if r.o.Profile && r.sut.pprof != "" {
		r.profileErr(r.sut.profile(ctx, "allocs", filepath.Join(r.o.Out, r.sc.Name)+".allocs1.pprof"))
	}
	<-cpu
}

func (r *run) profileErr(err error) {
	if err != nil {
		r.result.Errors = append(r.result.Errors, "profile: "+err.Error())
	}
}

// noteOptions records the run options that change what the numbers mean.
func (r *run) noteOptions() {
	if r.o.ClientRule != "" {
		r.result.Notes = append(r.result.Notes, "what-if run: live clients pace syncs by the "+r.o.ClientRule+" rule, not the browser's fixed 100ms")
	}
	if r.o.ClientGap > 0 {
		r.result.Notes = append(r.result.Notes, "what-if run: live clients wait "+r.o.ClientGap.String()+" between syncs, not the browser's 100ms")
	}
	if len(r.o.SUTArgs) > 0 {
		r.result.Notes = append(r.result.Notes, "SUT flags: "+strings.Join(r.o.SUTArgs, " "))
	}
}
