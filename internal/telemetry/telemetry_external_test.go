package telemetry_test

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/importcheck"
	"github.com/DonaldMurillo/gofastr/internal/telemetry"
	"github.com/DonaldMurillo/gofastr/internal/telemetry/telemetrygen"
)

func noErr(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func must[T any](v T, err error) func(testing.TB) T {
	return func(t testing.TB) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func assert(t testing.TB, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

type refLog struct {
	Time    time.Time  `json:"time"`
	Level   slog.Level `json:"level"`
	TraceID string     `json:"trace_id"`
	raw     string
}

type refTrace struct {
	Time    time.Time `json:"time"`
	TraceID string    `json:"trace_id"`
	Route   string    `json:"route"`
	Status  int       `json:"status"`
	DurUS   int64     `json:"dur_us"`
	Error   bool      `json:"error"`
	Err     string    `json:"err"`
	raw     string
}

type fixture struct {
	store  *telemetry.Store
	stats  telemetrygen.Stats
	logs   []refLog
	traces []refTrace
}

func readLines(t testing.TB, dir, kind string, each func(line []byte)) {
	t.Helper()
	names := must(filepath.Glob(filepath.Join(dir, kind+"-*.jsonl")))(t)
	slices.Sort(names)
	for _, name := range names {
		f := must(os.Open(name))(t)
		sc := bufio.NewScanner(f)
		sc.Buffer(nil, 4<<20)
		for sc.Scan() {
			each(sc.Bytes())
		}
		noErr(t, sc.Err())
		f.Close()
	}
}

func newFixtureSealed(t *testing.T, seal int) *fixture {
	t.Helper()
	cfg := telemetry.Config{Dir: t.TempDir()}
	stats := must(telemetrygen.Generate(cfg, telemetrygen.Load{
		RPS: 0.1, Days: 3, End: time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC), Seed: 7,
	}))(t)
	store := must(telemetry.Open(cfg))(t)
	t.Cleanup(func() { store.Close() })
	fx := &fixture{store: store, stats: stats}
	readLines(t, cfg.Dir, telemetry.KindLogs, func(line []byte) {
		var l refLog
		noErr(t, json.Unmarshal(line, &l))
		l.raw = string(line)
		fx.logs = append(fx.logs, l)
	})
	readLines(t, cfg.Dir, telemetry.KindTraces, func(line []byte) {
		var tr refTrace
		noErr(t, json.Unmarshal(line, &tr))
		tr.raw = string(line)
		fx.traces = append(fx.traces, tr)
	})
	assert(t, int64(len(fx.logs)) == stats.LogLines && int64(len(fx.traces)) == stats.Traces && len(fx.traces) > 0, "fixture counts mismatch")
	for d := range seal {
		day := stats.First.Add(time.Duration(d) * 24 * time.Hour)
		for _, kind := range []string{telemetry.KindLogs, telemetry.KindTraces} {
			noErr(t, telemetry.SealDay(cfg.Dir, kind, day))
			_, err := os.Stat(filepath.Join(cfg.Dir, telemetry.FileName(kind, day)))
			assert(t, os.IsNotExist(err), "plain %s remained after seal: %v", kind, err)
		}
	}
	return fx
}

func raws(es []telemetry.LogEntry) []string {
	out := make([]string, len(es))
	for i, e := range es {
		out[i] = string(e.Line)
	}
	return out
}

func traceIDs(ts []telemetry.TraceSummary) []string {
	out := make([]string, len(ts))
	for i, g := range ts {
		out[i] = g.TraceID
	}
	return out
}

func equal(t *testing.T, what string, got, want []string) {
	t.Helper()
	assert(t, len(want) > 0, "%s: empty reference", what)
	assert(t, slices.Equal(got, want), "%s: got %d lines, want %d\nfirst got:  %.200s\nfirst want: %.200s",
		what, len(got), len(want), strings.Join(got[:min(1, len(got))], ""), want[0])
}

func TestQueriesMatchFullRead(t *testing.T) {
	for sealed, name := range map[int]string{0: "plain", 2: "older days sealed", 3: "all sealed"} {
		t.Run(name, func(t *testing.T) {
			fx := newFixtureSealed(t, sealed)
			from, to := fx.stats.First.Add(19*time.Hour+7*time.Minute), fx.stats.First.Add(31*time.Hour+3*time.Second)
			t.Run("tail", func(t *testing.T) { checkTailQuery(t, fx) })
			t.Run("search", func(t *testing.T) { checkSearchQuery(t, fx, from, to) })
			t.Run("logs for trace", func(t *testing.T) { checkLogsForTrace(t, fx, from, to) })
			t.Run("trace by id", func(t *testing.T) { checkTraceByID(t, fx) })
			t.Run("logs", func(t *testing.T) { checkLogsQueries(t, fx, from, to) })
			t.Run("traces", func(t *testing.T) { checkTracesQueries(t, fx, from, to) })
			t.Run("traces oldest first", func(t *testing.T) { checkTracesOldestFirst(t, fx, from, to) })
			t.Run("issues", func(t *testing.T) { checkIssuesQuery(t, fx, from, to) })
			t.Run("parse trace", func(t *testing.T) { checkParseTrace(t, from) })
			t.Run("slowest", func(t *testing.T) { checkSlowestQuery(t, fx, from, to) })
		})
	}
}

func checkTailQuery(t *testing.T, fx *fixture) {
	got := must(fx.store.TailLogs(40, slog.LevelWarn))(t)
	var want []string
	for _, l := range slices.Backward(fx.logs) {
		if l.Level >= slog.LevelWarn && len(want) < 40 {
			want = append(want, l.raw)
		}
	}
	slices.Reverse(want)
	equal(t, "tail", raws(got), want)
	assert(t, got[0].Level >= slog.LevelWarn && !got[0].Time.IsZero(), "entry fields empty: %+v", got[0])
}

func checkSearchQuery(t *testing.T, fx *fixture, from, to time.Time) {
	for _, c := range []struct {
		text  string
		limit int
	}{{`"cache miss"`, 1 << 30}, {`"cache miss"`, 5}, {"/customers", 1 << 30}} {
		got := must(fx.store.SearchLogs(c.text, from, to, c.limit))(t)
		var want []string
		for _, l := range slices.Backward(fx.logs) {
			if strings.Contains(l.raw, strings.Trim(c.text, `"`)) && !l.Time.Before(from) && !l.Time.After(to) && len(want) < c.limit {
				want = append(want, l.raw)
			}
		}
		equal(t, "search "+c.text, raws(got), want)
	}
}

func checkLogsForTrace(t *testing.T, fx *fixture, from, to time.Time) {
	for _, s := range fx.stats.Samples {
		got := must(fx.store.LogsForTrace(s.TraceID, s.Start, s.End))(t)
		var want []string
		for _, l := range fx.logs {
			if l.TraceID == s.TraceID {
				want = append(want, l.raw)
			}
		}
		equal(t, "logs for trace", raws(got), want)
	}
	for _, bad := range []string{`x","level":"`, strings.Repeat("a", 31), strings.Repeat("a", 33), strings.Repeat("A", 32)} {
		_, err := fx.store.LogsForTrace(bad, from, to)
		assert(t, err == telemetry.ErrBadTraceID, "trace ID %q: err = %v", bad, err)
	}
}

func checkTraceByID(t *testing.T, fx *fixture) {
	for _, want := range []refTrace{fx.traces[0], fx.traces[len(fx.traces)/2], fx.traces[len(fx.traces)-1]} {
		got, ok, err := fx.store.TraceByID(want.TraceID)
		assert(t, err == nil && ok && string(got) == want.raw, "TraceByID(%s) mismatch", want.TraceID)
	}
	_, ok, err := fx.store.TraceByID(strings.Repeat("0", 32))
	assert(t, !ok && err == nil, "unknown ID: ok=%v err=%v", ok, err)
}

func checkLogsQueries(t *testing.T, fx *fixture, from, to time.Time) {
	for _, q := range []telemetry.LogQuery{
		{}, {MinLevel: slog.LevelError},
		{Text: `"cache miss"`, MinLevel: slog.LevelInfo, From: from, To: to}, {From: from, To: to},
	} {
		for _, limit := range []int{7, 1 << 30} {
			if limit > 7 && q.From.IsZero() {
				continue
			}
			equal(t, fmt.Sprintf("logs %+v limit %d", q, limit), raws(must(fx.store.Logs(q, limit))(t)), refFilterLogs(fx.logs, q, limit))
		}
	}
	checkLogsBudgetAndSkip(t, fx, from, to)
	checkLogsPaging(t, fx, from, to)
}

func refFilterLogs(logs []refLog, q telemetry.LogQuery, limit int) []string {
	var want []string
	for _, l := range slices.Backward(logs) {
		if l.Level >= q.MinLevel && strings.Contains(l.raw, strings.Trim(q.Text, `"`)) &&
			(q.From.IsZero() || !l.Time.Before(q.From)) && (q.To.IsZero() || !l.Time.After(q.To)) && len(want) < limit {
			want = append(want, l.raw)
		}
	}
	return want
}

func checkLogsBudgetAndSkip(t *testing.T, fx *fixture, from, to time.Time) {
	t.Helper()
	whole := must(fx.store.Logs(telemetry.LogQuery{Text: "export", MinLevel: slog.LevelDebug}, 1<<30))(t)
	first, stopped, err := fx.store.LogsWithin(telemetry.LogQuery{Text: "export", MinLevel: slog.LevelDebug}, 1<<30, time.Nanosecond)
	assert(t, err == nil && !stopped.IsZero() && len(first) < len(whole), "budgeted search: %d/%d", len(first), len(whole))
	rest, again, err := fx.store.LogsWithin(telemetry.LogQuery{Text: "export", MinLevel: slog.LevelDebug, To: stopped}, 1<<30, 0)
	assert(t, err == nil && again.IsZero(), "rest of search: %v %v", again, err)
	joined := raws(first)
	for _, r := range raws(rest) {
		if !slices.Contains(joined, r) {
			joined = append(joined, r)
		}
	}
	equal(t, "search in two goes", joined, raws(whole))
	_, stopped, _ = fx.store.LogsWithin(telemetry.LogQuery{Text: "export"}, 1<<30, time.Hour)
	assert(t, stopped.IsZero(), "ample budget stopped")
	skipped := must(fx.store.Logs(telemetry.LogQuery{MinLevel: slog.LevelDebug, From: from, To: to, SkipPaths: []string{"/orders", "/customers/"}}, 1<<30))(t)
	var kept []string
	for _, l := range slices.Backward(fx.logs) {
		if !l.Time.Before(from) && !l.Time.After(to) && !strings.Contains(l.raw, `"path":"/orders"`) && !strings.Contains(l.raw, `"path":"/orders/`) && !strings.Contains(l.raw, `"path":"/customers/`) {
			kept = append(kept, l.raw)
		}
	}
	assert(t, len(kept) != len(fx.logs), "reference skipped nothing")
	equal(t, "logs with skipped paths", raws(skipped), kept)
}

func checkLogsPaging(t *testing.T, fx *fixture, from, to time.Time) {
	t.Helper()
	for _, q := range []telemetry.LogQuery{{OldestFirst: true, From: from, To: to}, {OldestFirst: true, MinLevel: slog.LevelWarn, From: from}} {
		got := must(fx.store.Logs(q, 9))(t)
		var want []string
		for _, l := range fx.logs {
			if l.Level >= q.MinLevel && !l.Time.Before(q.From) && (q.To.IsZero() || !l.Time.After(q.To)) && len(want) < 9 {
				want = append(want, l.raw)
			}
		}
		slices.Reverse(want)
		equal(t, fmt.Sprintf("oldest-first logs %+v", q), raws(got), want)
	}
	top := must(fx.store.Logs(telemetry.LogQuery{}, 5))(t)
	older := must(fx.store.Logs(telemetry.LogQuery{To: top[4].Time.Add(-time.Nanosecond)}, 5))(t)
	back := must(fx.store.Logs(telemetry.LogQuery{From: older[0].Time.Add(time.Nanosecond), OldestFirst: true}, 5))(t)
	assert(t, slices.Equal(raws(back), raws(top)), "older then newer mismatch")
	page1 := must(fx.store.Logs(telemetry.LogQuery{MinLevel: slog.LevelWarn}, 5))(t)
	second := must(fx.store.Logs(telemetry.LogQuery{MinLevel: slog.LevelWarn, To: page1[4].Time.Add(-time.Nanosecond)}, 5))(t)
	assert(t, len(second) == 5 && second[0].Time.Before(page1[4].Time), "second page wrong")
}

func matchRefTrace(tr refTrace, q telemetry.TraceQuery) bool {
	return (q.Route == "" || tr.Route == q.Route) && (!q.Failed || tr.Error) && tr.DurUS >= q.MinDur.Microseconds() &&
		(q.From.IsZero() || !tr.Time.Before(q.From)) && (q.To.IsZero() || !tr.Time.After(q.To))
}

func checkTracesQueries(t *testing.T, fx *fixture, from, to time.Time) {
	for _, q := range []telemetry.TraceQuery{
		{}, {Failed: true}, {MinDur: 100 * time.Millisecond},
		{Route: "GET /orders", From: from, To: to}, {Route: "GET /", Failed: true, From: from, To: to},
	} {
		var want []string
		for _, tr := range slices.Backward(fx.traces) {
			if matchRefTrace(tr, q) && len(want) < 25 {
				want = append(want, tr.TraceID)
			}
		}
		equal(t, fmt.Sprintf("traces %+v", q), traceIDs(must(fx.store.Traces(q, 25))(t)), want)
	}
}

func checkTracesOldestFirst(t *testing.T, fx *fixture, from, to time.Time) {
	for _, q := range []telemetry.TraceQuery{{OldestFirst: true}, {OldestFirst: true, Failed: true, From: from, To: to}} {
		var want []string
		for _, tr := range fx.traces {
			if matchRefTrace(tr, q) && len(want) < 7 {
				want = append(want, tr.TraceID)
			}
		}
		slices.Reverse(want)
		equal(t, fmt.Sprintf("oldest-first traces %+v", q), traceIDs(must(fx.store.Traces(q, 7))(t)), want)
	}
}

func refIssueKind(t *testing.T, err string) string {
	t.Helper()
	for _, k := range []string{"upstream timed out", "dial tcp", "pq: deadlock"} {
		if strings.HasPrefix(err, k) {
			return k
		}
	}
	t.Fatalf("unknown failure kind: %q", err)
	return ""
}

type refIssueGroup struct {
	count       int
	first, last time.Time
	lastID      string
}

func buildRefIssues(t *testing.T, traces []refTrace, from, to time.Time) map[string]*refIssueGroup {
	t.Helper()
	want := map[string]*refIssueGroup{}
	for _, tr := range traces {
		if !tr.Error || tr.Time.Before(from) || tr.Time.After(to) {
			continue
		}
		k := fmt.Sprintf("%s|%d|%s", tr.Route, tr.Status, refIssueKind(t, tr.Err))
		g := want[k]
		if g == nil {
			g = &refIssueGroup{first: tr.Time}
			want[k] = g
		}
		g.count++
		g.last, g.lastID = tr.Time, tr.TraceID
	}
	return want
}

func checkIssuesQuery(t *testing.T, fx *fixture, from, to time.Time) {
	want := buildRefIssues(t, fx.traces, from, to)
	got, leftOut, err := fx.store.Issues(from, to, 1<<30)
	assert(t, err == nil && leftOut == 0 && len(got) == len(want) && len(got) >= 10, "%d issues (leftOut=%d err=%v), want %d", len(got), leftOut, err, len(want))
	for i, is := range got {
		w := want[fmt.Sprintf("%s|%d|%s", is.Route, is.Status, refIssueKind(t, is.Example))]
		assert(t, w != nil && is.Count == w.count && is.First.Equal(w.first) && is.Last.Equal(w.last) && is.LastTraceID == w.lastID && (i == 0 || !is.Last.After(got[i-1].Last)), "issue %d mismatch", i)
		if strings.ContainsAny(is.Err, "0123456789") && !strings.Contains(is.Err, "tcp") {
			t.Errorf("grouped error still holds digits: %q", is.Err)
		}
	}
	few, _, _ := fx.store.Issues(from, to, 3)
	assert(t, len(few) == 3 && few[0].ID == got[0].ID, "limit 3")
	pick := got[len(got)/2]
	of := must(fx.store.Traces(telemetry.TraceQuery{Issue: pick.ID, From: from, To: to}, 1<<30))(t)
	assert(t, len(of) == pick.Count && of[0].TraceID == pick.LastTraceID, "issue %s traces", pick.ID)
	for _, sum := range of {
		assert(t, sum.Error && sum.Route == pick.Route && telemetry.IssueID(sum) == pick.ID, "wrong trace %+v", sum)
	}
	assert(t, len(must(fx.store.Traces(telemetry.TraceQuery{Issue: strings.Repeat("0", 16)}, 10))(t)) == 0, "unknown issue listed rows")
}

func checkParseTrace(t *testing.T, from time.Time) {
	want := telemetry.Trace{Time: from, TraceID: strings.Repeat("ab", 16), Route: `GET /a "b"`, Path: "/a/é", Status: 503, Dur: 1500 * time.Microsecond, Error: true, FailedSteps: 1, Err: `dial tcp 10.0.0.7:5432: "refused"`,
		Spans: []telemetry.Span{
			{SpanID: "01", Name: "root", Dur: 1500 * time.Microsecond, Attrs: []telemetry.Attr{{Key: "a", Value: "1"}, {Key: "b", Value: "x\ny"}}},
			{SpanID: "02", ParentID: "01", Name: "child", Offset: 200 * time.Microsecond, Dur: 300 * time.Microsecond, Error: true},
		}}
	assert(t, reflect.DeepEqual(must(telemetry.ParseTrace(telemetry.AppendTrace(nil, want)))(t), want), "round-trip mismatch")
	fine := telemetry.Trace{Time: from, TraceID: strings.Repeat("cd", 16), Route: "GET /x", Status: 200, Dur: 9 * time.Millisecond, FailedSteps: 1,
		Spans: []telemetry.Span{{SpanID: "01", Name: "root", Dur: 9 * time.Millisecond}, {SpanID: "02", ParentID: "01", Name: "q", Dur: 3 * time.Millisecond, Error: true}}}
	dir := t.TempDir()
	noErr(t, os.WriteFile(filepath.Join(dir, telemetry.FileName(telemetry.KindTraces, from)), telemetry.AppendTrace(nil, fine), 0o600))
	st := must(telemetry.Open(telemetry.Config{Dir: dir}))(t)
	defer st.Close()
	sums := must(st.Traces(telemetry.TraceQuery{}, 5))(t)
	assert(t, len(sums) == 1 && !sums[0].Error && sums[0].FailedSteps == 1 && sums[0].Dur == 9*time.Millisecond && sums[0].Status == 200, "fine summary: %+v", sums)
	huge := must(telemetry.ParseTrace([]byte(`{"time":"2026-11-13T00:00:00Z","trace_id":"x","dur_us":9223372036854775807,"spans":[{"start_us":-5,"dur_us":9223372036854775807}]}`)))(t)
	assert(t, huge.Dur >= 290*365*24*time.Hour && huge.Spans[0].Dur == huge.Dur && huge.Spans[0].Offset == 0, "huge dur: %+v", huge)
	_, err := telemetry.ParseTrace([]byte("{not json"))
	assert(t, err != nil, "broken line parsed")
}

func checkSlowestRoute(t *testing.T, fx *fixture, route string, from, to time.Time) {
	t.Helper()
	got := must(fx.store.SlowestTraces(route, from, to, 10))(t)
	var ref []refTrace
	for _, tr := range fx.traces {
		if (route == "" || tr.Route == route) && !tr.Time.Before(from) && !tr.Time.After(to) {
			ref = append(ref, tr)
		}
	}
	slices.SortFunc(ref, func(a, b refTrace) int { return cmp.Or(cmp.Compare(b.DurUS, a.DurUS), b.Time.Compare(a.Time)) })
	ref = ref[:min(len(ref), 10)]
	assert(t, len(ref) >= 10 && len(got) == len(ref), "route %q: got %d want %d", route, len(got), len(ref))
	for i, w := range ref {
		g := got[i]
		assert(t, g.TraceID == w.TraceID && g.Route == w.Route && g.Status == w.Status && g.Error == w.Error &&
			g.Dur == time.Duration(w.DurUS)*time.Microsecond && g.Time.Equal(w.Time), "route %q #%d mismatch", route, i)
	}
}

func checkSlowestQuery(t *testing.T, fx *fixture, from, to time.Time) {
	for _, route := range []string{"GET /", ""} {
		checkSlowestRoute(t, fx, route, from, to)
	}
}

func TestReadersSkipTornAndOversizedLines(t *testing.T) {
	dir, day, tid := t.TempDir(), time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC), strings.Repeat("ab", 16)
	line := func(sec int, msg string) string {
		return `{"time":"` + day.Add(time.Duration(sec)*time.Second).Format(time.RFC3339Nano) + `","trace_id":"` + tid + `","level":"INFO","msg":"` + msg + `"}` + "\n"
	}
	var b bytes.Buffer
	b.WriteString(line(1, "first") + "not json at all\n" + line(2, strings.Repeat("x", 3<<20)) + line(3, "third") + strings.TrimSuffix(line(4, "torn"), "}\n"))
	noErr(t, os.WriteFile(filepath.Join(dir, telemetry.FileName(telemetry.KindLogs, day)), b.Bytes(), 0o600))
	store := must(telemetry.Open(telemetry.Config{Dir: dir}))(t)
	defer store.Close()
	want := []string{strings.TrimSpace(line(1, "first")), strings.TrimSpace(line(3, "third"))}
	equal(t, "tail", raws(must(store.TailLogs(10, slog.LevelDebug))(t)), want)
	slices.Reverse(want)
	equal(t, "search", raws(must(store.SearchLogs("msg", day, day.Add(time.Hour), 10))(t)), want)
	slices.Reverse(want)
	equal(t, "logs for trace", raws(must(store.LogsForTrace(tid, day, day.Add(time.Hour)))(t)), want)
}

func TestConfigResolve(t *testing.T) {
	want := telemetry.Config{Dir: "x", Retention: telemetry.DefaultRetention, MaxDiskBytes: telemetry.DefaultMaxDiskBytes,
		SampleRate: telemetry.DefaultSampleRate, SlowThreshold: telemetry.DefaultSlowThreshold, MaxMemoryBytes: telemetry.DefaultMaxMemoryBytes}
	assert(t, must((telemetry.Config{Dir: "x"}).Resolve())(t) == want, "defaults mismatch")
	set := telemetry.Config{Dir: "x", Retention: time.Hour, MaxDiskBytes: 1, SampleRate: 1, SlowThreshold: time.Second, MaxMemoryBytes: 2}
	assert(t, must(set.Resolve())(t) == set, "explicit settings changed")
	assert(t, must((telemetry.Config{Dir: "x", SampleRate: 0.5, KeepNoOrdinary: true}).Resolve())(t).SampleRate == 0, "KeepNoOrdinary")
	nan := 0.0
	nan /= nan
	for name, bad := range map[string]telemetry.Config{
		"no dir": {}, "retention": {Dir: "x", Retention: -1}, "disk": {Dir: "x", MaxDiskBytes: -1},
		"rate low": {Dir: "x", SampleRate: -0.1}, "rate high": {Dir: "x", SampleRate: 1.1},
		"rate nan": {Dir: "x", SampleRate: nan}, "slow": {Dir: "x", SlowThreshold: -1}, "memory": {Dir: "x", MaxMemoryBytes: -1},
	} {
		if _, err := bad.Resolve(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestUnderStopsAtAPathSegment(t *testing.T) {
	for _, c := range []struct {
		path, prefix string
		want         bool
	}{
		{"/assets/app.js", "/assets/", true}, {"/assets/", "/assets/", true}, {"/assets", "/assets/", false}, {"/assets2/app.js", "/assets/", false},
		{"/healthz", "/healthz", true}, {"/healthz/db", "/healthz", true}, {"/healthz2", "/healthz", false}, {"/health", "/healthz", false},
	} {
		if got := telemetry.Under(c.path, c.prefix); got != c.want {
			t.Errorf("Under(%q, %q) = %v, want %v", c.path, c.prefix, got, c.want)
		}
	}
}

func TestStepsOrdersTheTreeAndPicksTheDetail(t *testing.T) {
	tr := telemetry.Trace{Spans: []telemetry.Span{
		{SpanID: "b", ParentID: "a", Name: "later child", Offset: 5, Attrs: []telemetry.Attr{{Key: "db.statement", Value: "INSERT"}}},
		{SpanID: "c", ParentID: "a", Name: "earlier child", Offset: 1, Attrs: []telemetry.Attr{{Key: "http.target", Value: "/v1"}, {Key: "db.query.text", Value: "SELECT"}}},
		{SpanID: "a", Name: "root", Attrs: []telemetry.Attr{{Key: "messaging.destination.name", Value: "topic"}}},
		{SpanID: "d", ParentID: "gone", Name: "orphan", Offset: 9},
	}}
	var got strings.Builder
	for _, s := range telemetry.Steps(tr) {
		fmt.Fprintf(&got, "%d %s %s; ", s.Depth, s.Name, s.Detail)
	}
	assert(t, got.String() == "0 root topic; 1 earlier child SELECT; 1 later child INSERT; 0 orphan ; ", "Steps = %q", got.String())
}

func assertStepNames(t *testing.T, tr telemetry.Trace, want []string) {
	t.Helper()
	var got []string
	for _, s := range telemetry.Steps(tr) {
		got = append(got, fmt.Sprintf("%d %s", s.Depth, s.Name))
	}
	assert(t, slices.Equal(got, want), "Steps = %q, want %q", got, want)
}

func TestStepsDrawsEverySpanOnce(t *testing.T) {
	assertStepNames(t, telemetry.Trace{Spans: []telemetry.Span{
		{SpanID: "a", Name: "root"},
		{SpanID: "x", ParentID: "y", Name: "loop one", Offset: 1}, {SpanID: "y", ParentID: "x", Name: "loop two", Offset: 2},
		{SpanID: "d", ParentID: "a", Name: "twin one", Offset: 3}, {SpanID: "d", ParentID: "a", Name: "twin two", Offset: 4},
	}}, []string{"0 root", "1 twin one", "1 twin two", "0 loop one", "1 loop two"})
}

func TestStepsDrawsEachLoopFromItsEarliestSpan(t *testing.T) {
	assertStepNames(t, telemetry.Trace{Spans: []telemetry.Span{
		{SpanID: "a", Name: "root", Offset: 9},
		{SpanID: "p", ParentID: "q", Name: "late loop, late", Offset: 8}, {SpanID: "q", ParentID: "p", Name: "late loop, early", Offset: 7},
		{SpanID: "x", ParentID: "y", Name: "early loop, late", Offset: 2}, {SpanID: "y", ParentID: "x", Name: "early loop, early", Offset: 1},
	}}, []string{"0 root", "0 early loop, early", "1 early loop, late", "0 late loop, early", "1 late loop, late"})
}

func TestStoreDoesNotLinkTheOTelSDK(t *testing.T) {
	importcheck.Run(t, importcheck.Ban{
		Deny: "go.opentelemetry.io/otel/sdk/trace", Primitive: "telemetry.collector",
		Why:     "An app that sends its spans elsewhere links the file store without the OpenTelemetry SDK.",
		Instead: "Read the SDK's spans in internal/telemetry/otelspan.",
	})
}

var bench struct {
	once  sync.Once
	store *telemetry.Store
	stats telemetrygen.Stats
	err   error
}

func envFloat(name string, def float64) float64 {
	if v, err := strconv.ParseFloat(os.Getenv(name), 64); err == nil && v > 0 && v <= 1e5 {
		return v
	}
	return def
}

func sealBenchDays(b *testing.B, dir string, days int) error {
	start := time.Now()
	for d := range days - 1 {
		day := bench.stats.First.Add(time.Duration(d) * 24 * time.Hour)
		for _, kind := range []string{telemetry.KindLogs, telemetry.KindTraces} {
			if err := telemetry.SealDay(dir, kind, day); err != nil {
				return err
			}
		}
	}
	var total int64
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if info, err := e.Info(); err == nil {
				total += info.Size()
			}
		}
	}
	b.Logf("sealed %d days in %s; directory is now %d MB", days-1, time.Since(start).Round(time.Second), total>>20)
	return nil
}

func initBenchStore(b *testing.B) {
	dir := os.Getenv("TELEMETRY_BENCH_DIR")
	if dir == "" {
		if dir, bench.err = os.MkdirTemp("", "telemetry-bench-"); bench.err != nil {
			return
		}
	}
	cfg := telemetry.Config{Dir: dir}
	load := telemetrygen.Load{
		RPS: envFloat("TELEMETRY_BENCH_RPS", 1), Days: int(envFloat("TELEMETRY_BENCH_DAYS", 1)),
		End: time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC), Seed: 1,
	}
	if existing, ok := telemetrygen.Existing(dir, load); ok {
		bench.stats = existing
	} else {
		start := time.Now()
		if bench.stats, bench.err = telemetrygen.Generate(cfg, load); bench.err != nil {
			return
		}
		b.Logf("generated in %s", time.Since(start).Round(time.Second))
	}
	if os.Getenv("TELEMETRY_BENCH_SEAL") == "1" {
		if bench.err = sealBenchDays(b, dir, load.Days); bench.err != nil {
			return
		}
	}
	bench.store, bench.err = telemetry.Open(cfg)
	st := bench.stats
	b.Logf("data: %g req/s for %d days in %s: %d log lines (%d MB), %d traces (%d MB)",
		st.RPS, st.Days, dir, st.LogLines, st.LogBytes>>20, st.Traces, st.TraceBytes>>20)
}

func benchStore(b *testing.B) (*telemetry.Store, telemetrygen.Stats) {
	b.Helper()
	bench.once.Do(func() { initBenchStore(b) })
	noErr(b, bench.err)
	return bench.store, bench.stats
}

func TestMain(m *testing.M) {
	code := m.Run()
	if bench.store != nil && os.Getenv("TELEMETRY_BENCH_DIR") == "" {
		_ = os.RemoveAll(bench.store.Dir())
	}
	os.Exit(code)
}

func run(b *testing.B, wantAtLeast int, query func() (int, error)) {
	b.Helper()
	b.ReportAllocs()
	for b.Loop() {
		assert(b, must(query())(b) >= wantAtLeast, "too few results")
	}
}

func benchTraceByID(b *testing.B, pick func(telemetrygen.Stats) string) {
	s, st := benchStore(b)
	id := pick(st)
	run(b, 1, func() (int, error) {
		_, ok, err := s.TraceByID(id)
		if !ok {
			return 0, err
		}
		return 1, err
	})
}

func BenchmarkTail100Warn(b *testing.B) {
	s, _ := benchStore(b)
	run(b, 100, func() (int, error) { es, err := s.TailLogs(100, slog.LevelWarn); return len(es), err })
}

func BenchmarkLogsForTrace(b *testing.B) {
	s, st := benchStore(b)
	sm := st.Samples[len(st.Samples)/2]
	run(b, 3, func() (int, error) { es, err := s.LogsForTrace(sm.TraceID, sm.Start, sm.End); return len(es), err })
}

func BenchmarkTraceByIDOldestDay(b *testing.B) {
	benchTraceByID(b, func(st telemetrygen.Stats) string { return st.Samples[0].TraceID })
}

func BenchmarkTraceByIDNewestDay(b *testing.B) {
	benchTraceByID(b, func(st telemetrygen.Stats) string { return st.Samples[len(st.Samples)-1].TraceID })
}

func BenchmarkSlowest50Route24h(b *testing.B) {
	s, st := benchStore(b)
	run(b, 50, func() (int, error) {
		ts, err := s.SlowestTraces("GET /orders", st.Last.Add(-24*time.Hour), st.Last, 50)
		return len(ts), err
	})
}

func BenchmarkSearchRare24h(b *testing.B) {
	s, st := benchStore(b)
	run(b, 1, func() (int, error) {
		es, err := s.SearchLogs(telemetrygen.Needle, st.Last.Add(-24*time.Hour), st.Last, 100000)
		return len(es), err
	})
}

func BenchmarkSearchRareAllDays(b *testing.B) {
	s, st := benchStore(b)
	run(b, 1, func() (int, error) {
		es, err := s.SearchLogs(telemetrygen.Needle, st.First, st.Last, 100000)
		return len(es), err
	})
}

func BenchmarkSearchFirstPage(b *testing.B) {
	s, st := benchStore(b)
	run(b, 50, func() (int, error) {
		es, err := s.SearchLogs("cache miss", st.First, st.Last, 50)
		return len(es), err
	})
}

func refCountLogs(logs []refLog, inRange func(time.Time) (int, bool), want []telemetry.LogBucket) {
	for _, l := range logs {
		i, ok := inRange(l.Time)
		if !ok || l.Level < slog.LevelInfo {
			continue
		}
		want[i].Total++
		if l.Level >= slog.LevelError {
			want[i].Errors++
		} else if l.Level >= slog.LevelWarn {
			want[i].Warns++
		}
	}
}

func TestHistogramAndHeatmapMatchTheReferenceCounts(t *testing.T) {
	fx := newFixtureSealed(t, 1)
	const cols = 6
	from, to := fx.stats.First.Add(time.Hour), fx.stats.Last.Add(-time.Hour)
	step := to.Sub(from) / cols
	inRange := func(at time.Time) (int, bool) { return int(at.Sub(from) / step), !at.Before(from) && at.Before(to) }

	wantLogs := make([]telemetry.LogBucket, cols)
	for i := range wantLogs {
		wantLogs[i].Time = from.Add(time.Duration(i) * step)
	}
	refCountLogs(fx.logs, inRange, wantLogs)
	gotLogs := must(fx.store.LogHistogram(telemetry.LogQuery{MinLevel: slog.LevelInfo}, from, to, cols, 0))(t)
	assert(t, slices.Equal(gotLogs, wantLogs) && wantLogs[0].Total > 0 && wantLogs[cols-1].Total > 0, "histogram\n got %+v\nwant %+v", gotLogs, wantLogs)

	wantGrid := make([][]float64, len(telemetry.HeatmapBands))
	for r := range wantGrid {
		wantGrid[r] = make([]float64, cols)
	}
	for _, tr := range fx.traces {
		c, ok := inRange(tr.Time)
		if !ok {
			continue
		}
		dur := time.Duration(tr.DurUS) * time.Microsecond
		r := slices.IndexFunc(telemetry.HeatmapBands, func(b telemetry.LatencyBand) bool { return dur >= b.Min && (b.Max == 0 || dur < b.Max) })
		wantGrid[r][c]++
	}
	gotGrid, gotStep, err := fx.store.TraceHeatmap(telemetry.TraceQuery{}, from, to, cols, 0)
	noErr(t, err)
	assert(t, gotStep == step && fmt.Sprint(gotGrid) == fmt.Sprint(wantGrid), "heatmap step %v\n got %v\nwant %v", gotStep, gotGrid, wantGrid)

	none, _ := fx.store.LogHistogram(telemetry.LogQuery{}, to, from, cols, 0)
	grid, _, _ := fx.store.TraceHeatmap(telemetry.TraceQuery{}, from, to, 0, 0)
	assert(t, none == nil && grid == nil, "an empty range or no columns must yield no buckets")
	skipped := must(fx.store.LogHistogram(telemetry.LogQuery{Text: "no-line-holds-this-word"}, from, to, cols, 0))(t)
	assert(t, len(skipped) == cols && !slices.ContainsFunc(skipped, func(b telemetry.LogBucket) bool { return b.Total > 0 }), "a word no line holds still counted lines")
}
