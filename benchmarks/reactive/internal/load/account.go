package load

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/procstat"
	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/wire"
)

// Result is one scenario's record.
type Result struct {
	Scenario Scenario `json:"scenario"`
	Label    string   `json:"label"`
	Delivery string   `json:"delivery"`
	Status   string   `json:"status"` // ok, failed, pending
	Errors   []string `json:"errors,omitempty"`
	// Violations are correctness failures: any one fails the scenario.
	Violations []string `json:"violations,omitempty"`
	// Warnings are findings that do not fail it on their own.
	Warnings     []string        `json:"warnings,omitempty"`
	Notes        []string        `json:"notes,omitempty"`
	Limits       Limits          `json:"limits"`
	Window       float64         `json:"window_seconds"`
	DrainSeconds float64         `json:"drain_seconds"`
	Server       Server          `json:"server"`
	DB           DBResult        `json:"db"`
	Push         PushResult      `json:"push"`
	Wire         Wire            `json:"wire"`
	Latency      map[string]Dist `json:"latency_ms"`
	Deliveries   Deliveries      `json:"deliveries"`
	Mutations    Mutations       `json:"mutations"`
	Queries      QueryResult     `json:"queries"`
	Convergence  Convergence     `json:"convergence"`
	Loadgen      Loadgen         `json:"loadgen"`
	Ops          []OpCost        `json:"ops,omitempty"`
	PerSecond    []sample        `json:"per_second,omitempty"`
	ClientErrors []string        `json:"client_errors,omitempty"`
}

// Dist is a latency distribution in milliseconds.
type Dist struct {
	N    int     `json:"n"`
	Mean float64 `json:"mean"`
	P50  float64 `json:"p50"`
	P95  float64 `json:"p95"`
	P99  float64 `json:"p99"`
	Max  float64 `json:"max"`
}

func dist(ds []time.Duration) Dist {
	if len(ds) == 0 {
		return Dist{}
	}
	s := slices.Clone(ds)
	slices.Sort(s)
	ms := func(d time.Duration) float64 { return math.Round(float64(d)/1e3) / 1e3 }
	pct := func(p int) float64 { return ms(s[(len(s)*p-1)/100]) }
	var sum time.Duration
	for _, d := range s {
		sum += d
	}
	return Dist{N: len(s), Mean: ms(sum / time.Duration(len(s))), P50: pct(50), P95: pct(95), P99: pct(99), Max: ms(s[len(s)-1])}
}

// Server is the SUT's resource use over the steady window.
type Server struct {
	GOMAXPROCS      int     `json:"gomaxprocs"`
	GOMEMLIMIT      int64   `json:"gomemlimit"`
	CPUCoresAvg     float64 `json:"cpu_cores_avg"`
	CPUCoresMax     float64 `json:"cpu_cores_max"`
	PeakRSS         uint64  `json:"peak_rss"`
	PeakPrivate     uint64  `json:"peak_private"`
	RSSEnd          uint64  `json:"rss_end"`
	HeapEnd         uint64  `json:"heap_end"`
	GoroutinesStart int     `json:"goroutines_start"`
	GoroutinesEnd   int     `json:"goroutines_end"`
	AllocBytesPerS  float64 `json:"alloc_bytes_per_s"`
	MallocsPerS     float64 `json:"mallocs_per_s"`
	GCCount         uint32  `json:"gc_count"`
	GCPauseTotalMs  float64 `json:"gc_pause_total_ms"`
	GCPauseP50Us    float64 `json:"gc_pause_p50_us"`
	GCPauseP99Us    float64 `json:"gc_pause_p99_us"`
	GCPauseMaxUs    float64 `json:"gc_pause_max_us"`
}

// DBResult counts statements from the start of the steady window to the
// end of the drain, so the window's writes are counted whole.
type DBResult struct {
	Queries            uint64  `json:"queries"`
	Execs              uint64  `json:"execs"`
	Prepares           uint64  `json:"prepares"`
	Begins             uint64  `json:"begins"`
	Commits            uint64  `json:"commits"`
	Rollbacks          uint64  `json:"rollbacks"`
	StatementsPerS     float64 `json:"statements_per_s"`
	StatementsPerWrite float64 `json:"statements_per_write"`
	PreparesPerWrite   float64 `json:"prepares_per_write"`
}

type PushResult struct {
	Events          uint64  `json:"events"`
	Pushes          uint64  `json:"pushes"`
	PushBytes       uint64  `json:"push_bytes"`
	Dropped         int64   `json:"dropped"`
	AudienceQueries uint64  `json:"audience_queries"`
	PushesPerWrite  float64 `json:"pushes_per_write"`
	// Syncs are live data syncs (POST /__gofastr/live) and the bytes they
	// answered; zero on a path that pushes rows instead.
	Syncs         uint64  `json:"live_syncs"`
	SyncBytes     uint64  `json:"live_sync_bytes"`
	SyncsPerWrite float64 `json:"live_syncs_per_write"`
	// SyncMillis is the mean wall time the SUT spent answering one sync.
	SyncMillis float64 `json:"live_sync_ms"`
}

type Wire struct {
	DownBytes     int64   `json:"down_bytes"`
	UpBytes       int64   `json:"up_bytes"`
	DownPerSecond float64 `json:"down_bytes_per_s"`
	UpPerSecond   float64 `json:"up_bytes_per_s"`
}

// Deliveries checks every pushed issue row against the writes that caused
// it. Expected counts each (write, client allowed to see it) pair.
type Deliveries struct {
	Expected      int `json:"expected"`
	Delivered     int `json:"delivered"`
	Missed        int `json:"missed"`
	MissedGap     int `json:"missed_in_reconnect_gap"`
	MissedSlow    int `json:"missed_slow_client"`
	Duplicates    int `json:"duplicates"`
	Unauthorized  int `json:"unauthorized"`
	Misrouted     int `json:"misrouted"`
	DependentRows int `json:"dependent_rows"`
	// Superseded counts the delivered writes the client never saw at
	// their own version: a later version of the same row arrived first and
	// stood in for them, timed at its arrival.
	Superseded int `json:"superseded"`
	// Doc notices and cursors.
	DocExpected      int `json:"doc_expected"`
	DocDelivered     int `json:"doc_delivered"`
	DocSuperseded    int `json:"doc_superseded"`
	CursorExpected   int `json:"cursor_expected"`
	CursorDelivered  int `json:"cursor_delivered"`
	CursorSuperseded int `json:"cursor_superseded"`
}

type Mutations struct {
	Attempted    int `json:"attempted"`
	OK           int `json:"ok"`
	Failed       int `json:"failed"`
	Conflicts    int `json:"conflicts"`
	Busy         int `json:"skipped_busy"`
	CursorFailed int `json:"cursor_failed"`
}

type QueryResult struct {
	Attempted int `json:"attempted"`
	Failed    int `json:"failed"`
	Rows      int `json:"rows"`
	Leaks     int `json:"rows_outside_scope"`
	Wrong     int `json:"rows_failing_view_filter"`
	BytesAvg  int `json:"bytes_avg"`
}

type Convergence struct {
	Clients          int      `json:"clients"`
	Converged        int      `json:"converged"`
	NotConverged     int      `json:"not_converged"`
	NotConvergedSlow int      `json:"not_converged_slow"`
	MismatchedRows   int      `json:"mismatched_rows"`
	Examples         []string `json:"examples,omitempty"`
}

// Loadgen is the load generator's own saturation, kept apart from the
// server's.
type Loadgen struct {
	HostCPUs       int     `json:"host_cpus"`
	CPUCoresAvg    float64 `json:"cpu_cores_avg"`
	CPUCoresMax    float64 `json:"cpu_cores_max"`
	PeakRSS        uint64  `json:"peak_rss"`
	ScheduleLag    Dist    `json:"schedule_lag_ms"`
	Saturated      bool    `json:"saturated"`
	SaturationNote string  `json:"saturation_note,omitempty"`
	// HostBusyCoresAvg is the whole machine's CPU use over the window;
	// OtherCoresAvg is the part neither the SUT nor the load generator used.
	HostBusyCoresAvg float64 `json:"host_busy_cores_avg"`
	OtherCoresAvg    float64 `json:"other_processes_cores_avg"`
}

func diff(a, b uint64) uint64 {
	if b < a {
		return 0
	}
	return b - a
}

func pauseQuantiles(a, b wire.Histogram) (p50, p99, max float64) {
	if len(a.Counts) != len(b.Counts) || len(b.Buckets) != len(b.Counts)+1 {
		return 0, 0, 0
	}
	counts := make([]uint64, len(b.Counts))
	var total uint64
	for i := range counts {
		counts[i] = diff(a.Counts[i], b.Counts[i])
		total += counts[i]
	}
	if total == 0 {
		return 0, 0, 0
	}
	q := func(p float64) float64 {
		target := uint64(math.Ceil(p * float64(total)))
		var acc uint64
		for i, n := range counts {
			acc += n
			if acc >= target {
				return b.Buckets[i+1] * 1e6
			}
		}
		return 0
	}
	for i := len(counts) - 1; i >= 0; i-- {
		if counts[i] > 0 {
			max = b.Buckets[i+1] * 1e6
			break
		}
	}
	return q(0.5), q(0.99), max
}

// judge lists what failed and what deserves a note.
func (r *Result) judge() {
	v := func(cond bool, format string, args ...any) {
		if cond {
			r.Violations = append(r.Violations, fmt.Sprintf(format, args...))
		}
	}
	w := func(cond bool, format string, args ...any) {
		if cond {
			r.Warnings = append(r.Warnings, fmt.Sprintf(format, args...))
		}
	}
	d := r.Deliveries
	v(d.Missed > 0, "%d issue rows never reached a client that reads at full speed", d.Missed)
	v(d.Unauthorized > 0, "%d issue rows reached a user after the membership behind them was revoked", d.Unauthorized)
	v(d.Misrouted > 0, "%d fragments reached a screen they do not belong to", d.Misrouted)
	v(d.Duplicates > 0, "%d fragments arrived twice", d.Duplicates)
	v(d.DocDelivered < d.DocExpected, "%d document notices lost", d.DocExpected-d.DocDelivered)
	v(r.Mutations.Failed > 0, "%d mutations failed", r.Mutations.Failed)
	v(r.Mutations.Conflicts > 0 && r.Scenario.Contention == 0, "%d mutations hit a version conflict, but every writer owns its own row", r.Mutations.Conflicts)
	if m := r.Mutations; r.Scenario.Contention > 0 && m.Attempted > 0 {
		r.Notes = append(r.Notes, fmt.Sprintf("%d of %d contended writes got a 409 because another write moved the version first (%.0f%%)", m.Conflicts, m.Attempted, 100*float64(m.Conflicts)/float64(m.Attempted)))
	}
	v(r.Queries.Failed > 0, "%d list queries failed", r.Queries.Failed)
	v(r.Queries.Leaks > 0, "%d list rows outside the caller's scope", r.Queries.Leaks)
	v(r.Queries.Wrong > 0, "%d list rows that fail the view's own filter", r.Queries.Wrong)
	v(r.Convergence.NotConverged > 0, "%d clients reading at full speed do not match the database after the drain", r.Convergence.NotConverged)
	w(d.MissedSlow > 0, "%d rows had not reached the slow clients when the run ended", d.MissedSlow)
	w(r.Convergence.NotConvergedSlow > 0, "%d slow clients still showed stale rows after the drain; nothing told them they were behind", r.Convergence.NotConvergedSlow)
	w(d.MissedGap > 0, "%d rows were pushed while a client was reconnecting; it recovered them by reading its screen again", d.MissedGap)
	w(d.CursorDelivered < d.CursorExpected, "%d of %d cursor positions lost (ephemeral)", d.CursorExpected-d.CursorDelivered, d.CursorExpected)
	w(r.Mutations.CursorFailed > 0, "%d cursor posts refused", r.Mutations.CursorFailed)
	w(r.Mutations.Busy > 0, "%d scheduled actions skipped because the previous one was still pending", r.Mutations.Busy)
	w(r.Push.Dropped > 0, "the bus dropped %d updates on full session queues", r.Push.Dropped)
	w(r.Loadgen.Saturated, "load generator: %s", r.Loadgen.SaturationNote)
	w(r.Loadgen.OtherCoresAvg > 0.25*float64(r.Loadgen.HostCPUs), "other processes on the host used %.1f of %d cores on average during the window, so the SUT and the load generator shared the machine", r.Loadgen.OtherCoresAvg, r.Loadgen.HostCPUs)
	w(len(r.ClientErrors) > 0, "%d client errors", len(r.ClientErrors))
}

func itoa(n int) string { return fmt.Sprint(n) }

func stringsReader(b []byte) io.Reader { return bytes.NewReader(b) }

func gitCommit() string {
	out, err := exec.Command("git", "rev-parse", "HEAD").Output()
	if err != nil {
		return "unknown"
	}
	commit := strings.TrimSpace(string(out))
	// The run writes its own results while it goes, so they do not count.
	if st, err := exec.Command("git", "status", "--porcelain", "--", ":(top,exclude)benchmarks/reactive/results").Output(); err == nil && len(bytes.TrimSpace(st)) > 0 {
		commit += "-dirty"
	}
	return commit
}

func cpuModel() string { return procstat.CPUModel() }

func (r *Result) headline() string {
	if r.Status == "pending" {
		return "pending"
	}
	t := r.Latency["time_to_visible_issue"]
	mu := r.Latency["mutation"]
	return fmt.Sprintf("%s; cpu %.2f cores, peak rss %.1f MiB, mutation p95 %.1fms, ttv p95 %.1fms p99 %.1fms, missed %d, dropped %d, unauthorized %d, converged %d/%d, errors %d",
		r.Status, r.Server.CPUCoresAvg, float64(r.Server.PeakRSS)/(1<<20), mu.P95, t.P95, t.P99,
		r.Deliveries.Missed, r.Push.Dropped, r.Deliveries.Unauthorized, r.Convergence.Converged, r.Convergence.Clients, len(r.Errors))
}
