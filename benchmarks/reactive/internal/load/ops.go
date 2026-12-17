package load

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/fixture"
	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/procstat"
	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/wire"
)

// OpCost is what one operation costs the server when it runs alone, with
// the 100 clients connected and idle (so a write still fans out to its
// audience). The first call is reported apart from the rest.
type OpCost struct {
	Name               string  `json:"name"`
	N                  int     `json:"n"`
	Failed             int     `json:"failed"`
	StatementsFirst    uint64  `json:"statements_first_call"`
	StatementsPerOp    float64 `json:"statements_per_op"`
	QueriesPerOp       float64 `json:"queries_per_op"`
	ExecsPerOp         float64 `json:"execs_per_op"`
	PreparesPerOp      float64 `json:"prepares_per_op"`
	TransactionsPerOp  float64 `json:"transactions_per_op"`
	AudienceQueriesOp  float64 `json:"audience_queries_per_op"`
	PushesPerOp        float64 `json:"pushes_per_op"`
	PushBytesPerOp     float64 `json:"push_bytes_per_op"`
	SyncsPerOp         float64 `json:"live_syncs_per_op"`
	SyncBytesPerOp     float64 `json:"live_sync_bytes_per_op"`
	AllocBytesPerOp    float64 `json:"alloc_bytes_per_op"`
	MallocsPerOp       float64 `json:"mallocs_per_op"`
	ResponseBytesPerOp float64 `json:"response_bytes_per_op"`
	LatencyFirstMs     float64 `json:"latency_first_ms"`
	Latency            Dist    `json:"latency_ms"`
}

// op is one operation; fn returns the status and the response size.
type op struct {
	name string
	fn   func(i int) (int, int, error)
}

// opClient runs every operation as one user.
type opClient struct {
	ctx    context.Context
	c      *client
	issue  int
	docRev int
}

func (o *opClient) call(method, path string, body any) (int, int, error) {
	code, b, err := o.c.call(o.ctx, method, path, body)
	return code, len(b), err
}

func (o *opClient) get(path string) func(int) (int, int, error) {
	return func(int) (int, int, error) { return o.call("GET", path, nil) }
}

// mutate changes one field of the user's issue at the version it shows,
// and shows the row the server answers with.
func (o *opClient) mutate(field, value string) (int, int, error) {
	o.c.mu.Lock()
	version := o.c.rows[o.issue].Version
	o.c.mu.Unlock()
	code, b, err := o.c.call(o.ctx, "POST", "/api/issues/"+strconv.Itoa(o.issue), map[string]any{"field": field, "value": value, "version": version})
	var resp struct{ HTML string }
	if json.Unmarshal(b, &resp) == nil {
		o.c.mu.Lock()
		o.c.applyRow(wire.Attrs(resp.HTML))
		o.c.mu.Unlock()
	}
	return code, len(b), err
}

func (o *opClient) saveDoc(int) (int, int, error) {
	doc := o.c.doc
	code, b, err := o.c.call(o.ctx, "POST", "/api/documents/"+strconv.Itoa(doc), map[string]any{"body": fixture.DocBody(doc, o.docRev+1), "revision": o.docRev})
	if code == http.StatusOK {
		o.docRev++
	}
	return code, len(b), err
}

func (o *opClient) loadPage(int) (int, int, error) {
	if err := o.c.loadPage(o.ctx); err != nil {
		return 0, 0, err
	}
	return http.StatusOK, 0, nil
}

func (o *opClient) ops() []op {
	list := "/api/issues?project=" + strconv.Itoa(o.c.project) + "&view="
	return []op{
		{"stats", o.get("/__bench/stats")},
		{"page_load", o.loadPage},
		{"mutate_priority", func(i int) (int, int, error) { return o.mutate("priority", fixture.Priorities[i%4]) }},
		// Every call flips the blocker between open and done, so its
		// dependents' rows change and are pushed too.
		{"mutate_status_with_dependents", func(i int) (int, int, error) { return o.mutate("status", []string{"done", "todo"}[i%2]) }},
		{"list_query_blocked", o.get(list + "blocked")},
		{"list_query_priority", o.get(list + "priority")},
		{"list_query_open", o.get(list + "open")},
		{"list_query_mine", o.get(list + "mine")},
		{"doc_read", o.get("/api/documents/" + strconv.Itoa(o.c.doc))},
		{"doc_save", o.saveDoc},
		{"cursor", func(i int) (int, int, error) {
			return o.call("POST", "/api/cursor", map[string]int{"doc": o.c.doc, "pos": i, "seq": i + 1})
		}},
	}
}

// runOps measures each operation in turn. The stats read between calls
// allocates on the server too; its cost (one call, measured first as
// "stats") is in every other line's allocation figure.
func (r *run) runOps(ctx context.Context) {
	reps := max(r.o.OpsReps, 2)
	o := &opClient{ctx: ctx, c: r.clients[0], issue: fixture.WriterIssue(r.clients[0].user), docRev: 1}
	for _, op := range o.ops() {
		cost, err := r.measureOp(ctx, op, reps)
		if err != nil {
			r.result.Errors = append(r.result.Errors, "ops stats: "+err.Error())
			return
		}
		r.result.Ops = append(r.result.Ops, cost)
	}
	if s, err := r.sut.stats(ctx); err == nil {
		r.result.Server.GOMAXPROCS, r.result.Server.GOMEMLIMIT = s.GOMAXPROCS, s.GOMEMLIMIT
		r.result.Server.HeapEnd, r.result.Server.GoroutinesEnd = s.HeapAlloc, s.Goroutines
	}
	if p, err := procstat.Of(r.sut.pid); err == nil {
		r.result.Server.PeakRSS, r.result.Server.PeakPrivate, r.result.Server.RSSEnd = p.PeakRSS, p.Private, p.RSS
	}
	r.result.Notes = append(r.result.Notes,
		fmt.Sprintf("user %d, issue %d, document %d; %d calls per operation, the first reported apart", o.c.user, o.issue, o.c.doc, reps),
		"statements count database/sql driver calls (Query + Exec, prepared or not); prepares count driver-level statement prepares")
}

// measureOp calls op reps times. The first call is counted on its own; the
// rest are averaged between two stats reads.
func (r *run) measureOp(ctx context.Context, op op, reps int) (OpCost, error) {
	cost := OpCost{Name: op.name, N: reps}
	before, err := r.sut.stats(ctx)
	if err != nil {
		return cost, err
	}
	var lat []time.Duration
	bytes := 0
	for i := range reps {
		start := time.Now()
		code, n, err := op.fn(i)
		d := time.Since(start)
		if err != nil || code >= 400 {
			cost.Failed++
			r.opError(op.name, code, err)
		}
		bytes += n
		if i > 0 {
			lat = append(lat, d)
			continue
		}
		cost.LatencyFirstMs = float64(d.Microseconds()) / 1e3
		// The stats read itself is one request with no statements.
		s, err := r.sut.stats(ctx)
		if err != nil {
			return cost, err
		}
		cost.StatementsFirst = diff(before.DB.Queries+before.DB.Execs, s.DB.Queries+s.DB.Execs)
		before = s
	}
	// Let the last write's fan-out finish before reading counters: a live
	// bump can wait out a 400 ms batch window before its readers sync.
	time.Sleep(800 * time.Millisecond)
	after, err := r.sut.stats(ctx)
	if err != nil {
		return cost, err
	}
	cost.perOp(before, after, reps-1)
	cost.ResponseBytesPerOp = float64(bytes) / float64(reps)
	cost.Latency = dist(lat)
	return cost, nil
}

func (r *run) opError(name string, code int, err error) {
	if len(r.result.Errors) < 20 {
		r.result.Errors = append(r.result.Errors, fmt.Sprintf("op %s: status %d err %v", name, code, err))
	}
}

// perOp fills the averages over n calls from the counters before and
// after them.
func (cost *OpCost) perOp(before, after wire.Stats, n int) {
	per := func(a, b uint64) float64 { return float64(diff(a, b)) / float64(n) }
	cost.StatementsPerOp = per(before.DB.Queries+before.DB.Execs, after.DB.Queries+after.DB.Execs)
	cost.QueriesPerOp = per(before.DB.Queries, after.DB.Queries)
	cost.ExecsPerOp = per(before.DB.Execs, after.DB.Execs)
	cost.PreparesPerOp = per(before.DB.Prepares, after.DB.Prepares)
	cost.TransactionsPerOp = per(before.DB.Begins, after.DB.Begins)
	cost.AudienceQueriesOp = per(before.Push.AudienceQueries, after.Push.AudienceQueries)
	cost.PushesPerOp = per(before.Push.Pushes, after.Push.Pushes)
	cost.PushBytesPerOp = per(before.Push.PushBytes, after.Push.PushBytes)
	cost.SyncsPerOp = per(before.HTTP.LiveSyncs, after.HTTP.LiveSyncs)
	cost.SyncBytesPerOp = per(before.HTTP.LiveSyncBytes, after.HTTP.LiveSyncBytes)
	cost.AllocBytesPerOp = per(before.TotalAlloc, after.TotalAlloc)
	cost.MallocsPerOp = per(before.Mallocs, after.Mallocs)
}
