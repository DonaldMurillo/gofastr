package telemetry

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// LogEntry is one log line. Line is the JSON object as written.
type LogEntry struct {
	Time  time.Time
	Level slog.Level
	Line  json.RawMessage
}

// TraceSummary is what a trace list shows; TraceByID returns the rest.
type TraceSummary struct {
	Time    time.Time
	TraceID string
	Route   string
	Path    string
	Status  int
	Dur     time.Duration
	Error   bool
	// FailedSteps counts the failed spans under the root.
	FailedSteps int
	// Err is what went wrong, when something did.
	Err string
}

// RequestRow is one kept request as telemetry_requests and `gofastr
// telemetry requests --json` print it.
func RequestRow(s TraceSummary) map[string]any {
	return map[string]any{
		"time": s.Time.UTC().Format(time.RFC3339Nano), "trace_id": s.TraceID, "route": s.Route, "path": s.Path,
		"status": s.Status, "dur_us": s.Dur.Microseconds(), "error": s.Error, "failed_steps": s.FailedSteps,
	}
}

// ErrBadTraceID is returned for a trace ID that is not 32 hex digits.
var ErrBadTraceID = errors.New("telemetry: trace ID must be 32 hex digits")

// TailLogs returns the newest n lines at minLevel or above, oldest
// first.
func (s *Store) TailLogs(n int, minLevel slog.Level) ([]LogEntry, error) {
	var out []LogEntry
	err := s.logsBackward(time.Time{}, time.Time{}, n, func(line []byte) (LogEntry, bool) {
		e, ok := entry(line)
		return e, ok && e.Level >= minLevel
	}, &out)
	slices.Reverse(out)
	return out, err
}

func wordMatcher(text string) func(line []byte) bool {
	includes, excludes := parseWordTerms(text)
	if len(includes) == 0 && len(excludes) == 0 {
		return func([]byte) bool { return true }
	}
	var low []byte
	return func(line []byte) bool {
		low = lowerASCII(append(low[:0], line...))
		return matchWordTerms(low, includes, excludes)
	}
}

func parseWordTerms(text string) (includes, excludes [][]byte) {
	words, quoted := splitWordQuery(text)
	for _, w := range words {
		if !quoted && len(w) > 1 && w[0] == '-' {
			excludes = append(excludes, lowerJSONTerm(w[1:]))
			continue
		}
		includes = append(includes, lowerJSONTerm(w))
	}
	return includes, excludes
}

func splitWordQuery(text string) ([]string, bool) {
	if t := strings.TrimSpace(text); len(t) > 2 && t[0] == '"' && t[len(t)-1] == '"' {
		return []string{t[1 : len(t)-1]}, true
	}
	words := strings.FieldsFunc(text, func(r rune) bool {
		return r == '=' || r == '→' || unicode.IsSpace(r)
	})
	return words, false
}

func lowerJSONTerm(w string) []byte {
	n := appendJSONString(nil, w)
	return lowerASCII(n[1 : len(n)-1])
}

func matchWordTerms(low []byte, includes, excludes [][]byte) bool {
	for _, n := range includes {
		if !bytes.Contains(low, n) {
			return false
		}
	}
	for _, n := range excludes {
		if bytes.Contains(low, n) {
			return false
		}
	}
	return true
}

func lowerASCII(b []byte) []byte {
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return b
}

// SearchLogs returns up to limit lines stamped in [from, to] that hold
// every word of text, newest first.
func (s *Store) SearchLogs(text string, from, to time.Time, limit int) ([]LogEntry, error) {
	has := wordMatcher(text)
	var out []LogEntry
	err := s.logsBackward(from, to, limit, func(line []byte) (LogEntry, bool) {
		if !has(line) {
			return LogEntry{}, false
		}
		e, ok := entry(line)
		return e, ok && inWindow(e.Time, from, to)
	}, &out)
	return out, err
}

// LogsForTrace returns the lines stamped in [from, to] that carry
// traceID, oldest first.
func (s *Store) LogsForTrace(traceID string, from, to time.Time) ([]LogEntry, error) {
	needle, err := traceNeedle(traceID)
	if err != nil {
		return nil, err
	}
	var out []LogEntry
	err = s.scan(KindLogs, from, to, false, false, func(line []byte) bool {
		if bytes.Contains(line, needle) {
			if e, ok := entry(line); ok && inWindow(e.Time, from, to) {
				e.Line = bytes.Clone(e.Line)
				out = append(out, e)
			}
		}
		return true
	})
	return out, err
}

// TraceByID returns the trace's line, or false when no file holds it.
func (s *Store) TraceByID(traceID string) (json.RawMessage, bool, error) {
	needle, err := traceNeedle(traceID)
	if err != nil {
		return nil, false, err
	}
	days, err := s.days(KindTraces, time.Time{}, time.Time{})
	if err != nil {
		return nil, false, err
	}
	for _, d := range days {
		found, err := s.traceInDay(d, traceID, needle)
		if err != nil || found != nil {
			return found, found != nil, err
		}
	}
	return nil, false, nil
}

func (s *Store) traceInDay(d dayRef, traceID string, needle []byte) (found []byte, err error) {
	err = readDay(d,
		func() error {
			return s.scanPlain(d, time.Time{}, time.Time{}, false, func(line []byte) bool {
				if bytes.Contains(head(line), needle) {
					found = bytes.Clone(line)
					return false
				}
				return true
			})
		},
		func() (err error) {
			found, err = s.findSealed(d, traceID, needle)
			return err
		})
	return found, err
}

// SlowestTraces returns the n longest traces that ended in [from, to],
// longest first. An empty route means every route.
func (s *Store) SlowestTraces(route string, from, to time.Time, n int) ([]TraceSummary, error) {
	if n <= 0 {
		return nil, nil
	}
	var needle []byte
	if route != "" {
		needle = appendJSONString([]byte(`"route":`), route)
	}
	var out []TraceSummary
	trim := func() {
		sort.Slice(out, func(i, j int) bool {
			return (func(a, b TraceSummary) int {
				return cmp.Or(cmp.Compare(b.Dur, a.Dur), b.Time.Compare(a.Time))
			})(out[i], out[j]) < 0
		})
		out = out[:min(len(out), n)]
	}
	err := s.scan(KindTraces, from, to, false, true, func(line []byte) bool {
		if needle != nil && !bytes.Contains(head(line), needle) {
			return true
		}
		if sum, ok := summary(line); ok && inWindow(sum.Time, from, to) {
			if out = append(out, sum); len(out) >= 4*n+64 {
				trim()
			}
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	trim()
	return out, nil
}

// LogQuery narrows a log listing. The zero value lists everything.
type LogQuery struct {
	// Text, when set, names words the line must hold, as SearchLogs
	// matches them.
	Text string
	// MinLevel is the lowest level listed.
	MinLevel slog.Level
	// From and To bound the line's time, inclusive; zero leaves a side
	// open.
	From, To time.Time
	// SkipPaths leaves out access lines for these paths and the ones
	// below them.
	SkipPaths []string
	// OldestFirst takes the limit from the old end of the window; the
	// result is still newest first.
	OldestFirst bool
}

// Logs returns up to limit lines matching q, newest first.
func (s *Store) Logs(q LogQuery, limit int) ([]LogEntry, error) {
	out, _, err := s.LogsWithin(q, limit, 0)
	return out, err
}

const budgetEvery = 1024

// Under reports whether a nonempty path matches a prefix exactly or falls
// below it at a path segment boundary.
func Under(path, prefix string) bool {
	return path != "" && (path == prefix || strings.HasPrefix(path, descendantPrefix(prefix))) //gofastr:allow(GOFASTR1006) descendantPrefix always returns a slash-terminated prefix, so the match includes the segment boundary.
}

func descendantPrefix(prefix string) string {
	return strings.TrimSuffix(prefix, "/") + "/"
}

// UnderNeedles builds the encoded path matches for Under so Logs can
// filter stored lines without decoding them.
func UnderNeedles(prefix string) [][]byte {
	below := appendJSONString([]byte(`"path":`), descendantPrefix(prefix))
	below = below[:len(below)-1]
	if prefix == "" {
		return [][]byte{below}
	}
	return [][]byte{appendJSONString([]byte(`"path":`), prefix), below}
}

// LogsWithin is Logs that gives up after budget (zero for no limit). When
// it gives up it returns what it found and the time it had read to, where
// the same query bounded there carries on; a zero stopped means the whole
// window was read.
func (s *Store) LogsWithin(q LogQuery, limit int, budget time.Duration) (out []LogEntry, stopped time.Time, err error) {
	has := wordMatcher(q.Text)
	skips := make([][]byte, 0, 2*len(q.SkipPaths))
	for _, p := range q.SkipPaths {
		skips = append(skips, UnderNeedles(p)...)
	}
	pick := func(line []byte) (LogEntry, bool) {
		if !has(line) {
			return LogEntry{}, false
		}
		for _, skip := range skips {
			if bytes.Contains(line, skip) {
				return LogEntry{}, false
			}
		}
		e, ok := entry(line)
		return e, ok && e.Level >= q.MinLevel && inWindow(e.Time, q.From, q.To)
	}
	if limit <= 0 {
		return nil, time.Time{}, nil
	}
	start, seen := time.Now(), 0
	pg := pageOf[LogEntry]{limit: limit, newestFirst: !q.OldestFirst, at: func(e LogEntry) time.Time { return e.Time }}
	err = s.scan(KindLogs, q.From, q.To, !q.OldestFirst, false, func(line []byte) bool {
		if budget > 0 {
			if t, ok := lineTime(line); ok && inWindow(t, q.From, q.To) && !t.Equal(q.To) && !t.Equal(q.From) {
				if seen++; seen%budgetEvery == 0 && time.Since(start) > budget {
					stopped = t
					return false
				}
			}
		}
		if e, ok := pick(line); ok {
			e.Line = bytes.Clone(e.Line)
			pg.add(e)
		}
		return pg.more(line)
	})
	out = pg.rows()
	if q.OldestFirst {
		slices.Reverse(out)
	}
	return out, stopped, err
}

// TraceQuery narrows a trace listing. The zero value lists everything.
type TraceQuery struct {
	// Route, when set, is the exact route listed.
	Route string
	// Search, when set, matches route, path, or error text (case-insensitive).
	Search string
	// StatusClass, when set ("2xx", "3xx", "4xx", "5xx"), filters by HTTP status class.
	StatusClass string
	// Failed lists only traces with a failed span.
	Failed bool
	// MinDur lists only traces that took at least this long.
	MinDur time.Duration
	// MaxDur, when positive, lists only traces shorter than this duration.
	MaxDur time.Duration
	// From and To bound when the trace ended, inclusive; zero leaves a
	// side open.
	From, To time.Time
	// Issue, when set, lists only the failed traces of that Issue ID.
	Issue string
	// OldestFirst takes the limit from the old end of the window; the
	// result is still newest first.
	OldestFirst bool
}

func matchesStatusClass(status int, class string) bool {
	switch class {
	case "":
		return true
	case "2xx":
		return status >= 200 && status < 300
	case "3xx":
		return status >= 300 && status < 400
	case "4xx":
		return status >= 400 && status < 500
	case "5xx":
		return status >= 500 && status < 600
	default:
		return true
	}
}

type traceFilter struct {
	routeNeedle []byte
	searchLow   string
	failed      bool
	statusClass string
	issue       string
	minDur      time.Duration
	maxDur      time.Duration
}

func newTraceFilter(q TraceQuery) traceFilter {
	var needle []byte
	if q.Route != "" {
		needle = appendJSONString([]byte(`"route":`), q.Route)
	}
	return traceFilter{
		routeNeedle: needle,
		searchLow:   strings.ToLower(strings.TrimSpace(q.Search)),
		failed:      q.Failed,
		statusClass: q.StatusClass,
		issue:       q.Issue,
		minDur:      q.MinDur,
		maxDur:      q.MaxDur,
	}
}

func (f traceFilter) parseLine(line []byte) (TraceSummary, bool) {
	if f.routeNeedle != nil && !bytes.Contains(head(line), f.routeNeedle) {
		return TraceSummary{}, false
	}
	return summary(line)
}

func (f traceFilter) matchesAttrs(sum TraceSummary) bool {
	if (f.failed && !sum.Error) || !matchesStatusClass(sum.Status, f.statusClass) {
		return false
	}
	if sum.Dur < f.minDur || (f.maxDur > 0 && sum.Dur >= f.maxDur) {
		return false
	}
	if f.searchLow != "" && !matchesTraceSearch(sum, f.searchLow) {
		return false
	}
	return f.issue == "" || (sum.Error && IssueID(sum) == f.issue)
}

func (f traceFilter) matchesQuery(line []byte, q TraceQuery) (TraceSummary, bool) {
	sum, ok := f.parseLine(line)
	if !ok || !inWindow(sum.Time, q.From, q.To) {
		return sum, false
	}
	return sum, f.matchesAttrs(sum)
}

func matchesTraceSearch(sum TraceSummary, searchLow string) bool {
	return strings.Contains(strings.ToLower(sum.Route), searchLow) ||
		strings.Contains(strings.ToLower(sum.Path), searchLow) ||
		strings.Contains(strings.ToLower(sum.Err), searchLow)
}

type scanBudget struct {
	start  time.Time
	budget time.Duration
	seen   int
}

func newScanBudget(budget time.Duration) scanBudget {
	return scanBudget{start: time.Now(), budget: budget}
}

func (b *scanBudget) exceeded() bool {
	if b.budget <= 0 {
		return false
	}
	b.seen++
	return b.seen%budgetEvery == 0 && time.Since(b.start) > b.budget
}

func sliceStep(from, to time.Time, count int) time.Duration {
	step := to.Sub(from) / time.Duration(count)
	if step <= 0 {
		return time.Second
	}
	return step
}

// Traces returns up to limit trace summaries matching q, newest first.
func (s *Store) Traces(q TraceQuery, limit int) ([]TraceSummary, error) {
	if limit <= 0 {
		return nil, nil
	}
	filter := newTraceFilter(q)
	pg := pageOf[TraceSummary]{limit: limit, newestFirst: !q.OldestFirst, at: func(t TraceSummary) time.Time { return t.Time }}
	err := s.scan(KindTraces, q.From, q.To, !q.OldestFirst, true, func(line []byte) bool {
		if sum, ok := filter.matchesQuery(line, q); ok {
			pg.add(sum)
		}
		return pg.more(line)
	})
	out := pg.rows()
	if q.OldestFirst {
		slices.Reverse(out)
	}
	return out, err
}

// LatencyBand defines one row of the latency distribution heatmap.
type LatencyBand struct {
	Label string
	Min   time.Duration
	Max   time.Duration // 0 means unbounded
}

// HeatmapBands are the latency bands drawn from slowest (top) to fastest (bottom).
var HeatmapBands = []LatencyBand{
	{Label: "> 2 s", Min: 2 * time.Second},
	{Label: "500 ms–2 s", Min: 500 * time.Millisecond, Max: 2 * time.Second},
	{Label: "200–500 ms", Min: 200 * time.Millisecond, Max: 500 * time.Millisecond},
	{Label: "50–200 ms", Min: 50 * time.Millisecond, Max: 200 * time.Millisecond},
	{Label: "< 50 ms", Min: 0, Max: 50 * time.Millisecond},
}

// TraceHeatmap counts traces across (latency band × time slice) within budget.
func (s *Store) TraceHeatmap(q TraceQuery, from, to time.Time, cols int, budget time.Duration) ([][]float64, time.Duration, error) {
	if cols <= 0 || !to.After(from) {
		return nil, 0, nil
	}
	step := sliceStep(from, to, cols)
	grid := make([][]float64, len(HeatmapBands))
	for r := range grid {
		grid[r] = make([]float64, cols)
	}
	filter := newTraceFilter(q)
	clock := newScanBudget(budget)
	err := s.scan(KindTraces, from, to, true, true, func(line []byte) bool {
		if clock.exceeded() {
			return false
		}
		sum, ok := filter.parseLine(line)
		if !ok || sum.Time.Before(from) || !sum.Time.Before(to) || !filter.matchesAttrs(sum) {
			return true
		}
		recordHeatmapCell(grid, cols, from, step, sum)
		return true
	})
	return grid, step, err
}

func recordHeatmapCell(grid [][]float64, cols int, from time.Time, step time.Duration, sum TraceSummary) {
	c := int(sum.Time.Sub(from) / step)
	if c < 0 {
		c = 0
	} else if c >= cols {
		c = cols - 1
	}
	for r, b := range HeatmapBands {
		if sum.Dur >= b.Min && (b.Max == 0 || sum.Dur < b.Max) {
			grid[r][c]++
			return
		}
	}
}

// LogBucket holds severity counts for one time slice of the log histogram.
type LogBucket struct {
	Time   time.Time
	Total  int
	Errors int
	Warns  int
}

// LogHistogram counts matching log lines per time slice within budget.
func (s *Store) LogHistogram(q LogQuery, from, to time.Time, buckets int, budget time.Duration) ([]LogBucket, error) {
	if buckets <= 0 || !to.After(from) {
		return nil, nil
	}
	step := sliceStep(from, to, buckets)
	out := make([]LogBucket, buckets)
	for i := range out {
		out[i].Time = from.Add(time.Duration(i) * step)
	}
	has := wordMatcher(q.Text)
	skips := skipPathNeedles(q.SkipPaths)
	clock := newScanBudget(budget)
	err := s.scan(KindLogs, from, to, true, false, func(line []byte) bool {
		if clock.exceeded() {
			return false
		}
		if !has(line) || matchesAnyNeedle(line, skips) {
			return true
		}
		e, ok := entry(line)
		if !ok || e.Level < q.MinLevel || e.Time.Before(from) || !e.Time.Before(to) {
			return true
		}
		recordLogBucket(out, from, step, e)
		return true
	})
	return out, err
}

func skipPathNeedles(paths []string) [][]byte {
	skips := make([][]byte, 0, 2*len(paths))
	for _, p := range paths {
		skips = append(skips, UnderNeedles(p)...)
	}
	return skips
}

func matchesAnyNeedle(line []byte, needles [][]byte) bool {
	for _, n := range needles {
		if bytes.Contains(line, n) {
			return true
		}
	}
	return false
}

func recordLogBucket(out []LogBucket, from time.Time, step time.Duration, e LogEntry) {
	i := int(e.Time.Sub(from) / step)
	if i < 0 {
		return
	}
	if i >= len(out) {
		i = len(out) - 1
	}
	out[i].Total++
	if e.Level >= slog.LevelError {
		out[i].Errors++
	} else if e.Level >= slog.LevelWarn {
		out[i].Warns++
	}
}

type pageOf[T any] struct {
	limit       int
	newestFirst bool
	at          func(T) time.Time
	got         []T
	full        bool
	edge        time.Time
}

func (p *pageOf[T]) add(row T) {
	p.got = append(p.got, row)
	if p.full || len(p.got) < p.limit {
		return
	}
	p.full = true
	p.edge = p.at(p.got[0])
	for _, r := range p.got[1:] {
		if t := p.at(r); t.Before(p.edge) == p.newestFirst {
			p.edge = t
		}
	}
}

func (p *pageOf[T]) more(line []byte) bool {
	if !p.full {
		return true
	}
	t, ok := lineTime(line)
	if !ok {
		return true
	}
	if p.newestFirst {
		return !t.Before(p.edge.Add(-timeSlop))
	}
	return !t.After(p.edge.Add(timeSlop))
}

func (p *pageOf[T]) rows() []T {
	sort.SliceStable(p.got, func(i, j int) bool {
		return (func(a, b T) int {
			if p.newestFirst {
				return p.at(b).Compare(p.at(a))
			}
			return p.at(a).Compare(p.at(b))
		})(p.got[i], p.got[j]) < 0
	})
	return p.got[:min(len(p.got), p.limit)]
}

const maxMicros = int64(math.MaxInt64 / int64(time.Microsecond))

func micros(n int64) time.Duration {
	if n < 0 {
		return 0
	}
	if n > maxMicros {
		n = maxMicros
	}
	return time.Duration(n) * time.Microsecond
}

// ParseTrace decodes a trace line, as TraceByID returns it.
func ParseTrace(line []byte) (Trace, error) {
	var wire struct {
		Time    time.Time `json:"time"`
		TraceID string    `json:"trace_id"`
		Route   string    `json:"route"`
		Path    string    `json:"path"`
		Status  int       `json:"status"`
		DurUS   int64     `json:"dur_us"`
		Error   bool      `json:"error"`
		Failed  int       `json:"failed_steps"`
		Err     string    `json:"err"`
		Spans   []struct {
			SpanID   string            `json:"span_id"`
			ParentID string            `json:"parent_id"`
			Name     string            `json:"name"`
			StartUS  int64             `json:"start_us"`
			DurUS    int64             `json:"dur_us"`
			Error    bool              `json:"error"`
			Attrs    map[string]string `json:"attrs"`
		} `json:"spans"`
		Stack string `json:"stack"`
	}
	if err := json.Unmarshal(line, &wire); err != nil {
		return Trace{}, fmt.Errorf("telemetry: trace line: %w", err)
	}
	t := Trace{Time: wire.Time, TraceID: wire.TraceID, Route: wire.Route, Path: wire.Path, Status: wire.Status,
		Dur: micros(wire.DurUS), Error: wire.Error, FailedSteps: wire.Failed, Err: wire.Err, Stack: wire.Stack, Spans: make([]Span, len(wire.Spans))}
	for i, ws := range wire.Spans {
		sp := Span{SpanID: ws.SpanID, ParentID: ws.ParentID, Name: ws.Name,
			Offset: micros(ws.StartUS), Dur: micros(ws.DurUS), Error: ws.Error}
		for _, k := range slices.Sorted(maps.Keys(ws.Attrs)) {
			sp.Attrs = append(sp.Attrs, Attr{Key: k, Value: ws.Attrs[k]})
		}
		t.Spans[i] = sp
	}
	return t, nil
}

func (s *Store) logsBackward(from, to time.Time, limit int, pick func([]byte) (LogEntry, bool), out *[]LogEntry) error {
	if limit <= 0 {
		return nil
	}
	pg := pageOf[LogEntry]{limit: limit, newestFirst: true, at: func(e LogEntry) time.Time { return e.Time }}
	err := s.scan(KindLogs, from, to, true, false, func(line []byte) bool {
		if e, ok := pick(line); ok {
			e.Line = bytes.Clone(e.Line)
			pg.add(e)
		}
		return pg.more(line)
	})
	*out = append(*out, pg.rows()...)
	return err
}

func inWindow(t, from, to time.Time) bool {
	return (from.IsZero() || !t.Before(from)) && (to.IsZero() || !t.After(to))
}

func entry(line []byte) (LogEntry, bool) {
	t, ok := lineTime(line)
	if !ok {
		return LogEntry{}, false
	}
	e := LogEntry{Time: t, Line: line}
	if lv, ok := stringField(line, `"level":`); ok {
		_ = e.Level.UnmarshalText([]byte(lv))
	}
	return e, true
}

func summary(line []byte) (TraceSummary, bool) {
	t, ok := lineTime(line)
	if !ok {
		return TraceSummary{}, false
	}
	h := head(line)
	sum := TraceSummary{Time: t}
	if sum.TraceID, ok = stringField(h, `"trace_id":`); !ok {
		return TraceSummary{}, false
	}
	sum.Route, _ = stringField(h, `"route":`)
	sum.Path, _ = stringField(h, `"path":`)
	status, _ := intField(h, `"status":`)
	sum.Status = int(status)
	us, _ := intField(h, `"dur_us":`)
	sum.Dur = micros(us)
	sum.Error = bytes.Contains(h, []byte(`"error":true`))
	failed, _ := intField(h, `"failed_steps":`)
	sum.FailedSteps = int(failed)
	sum.Err, _ = stringField(h, `"err":`)
	return sum, true
}

func head(line []byte) []byte {
	h := line[:min(len(line), traceHead)]
	if i := bytes.Index(h, []byte(`,"spans":[`)); i >= 0 {
		h = h[:i]
	}
	return h
}

func traceNeedle(traceID string) ([]byte, error) {
	if len(traceID) != 32 {
		return nil, ErrBadTraceID
	}
	for i := 0; i < len(traceID); i++ {
		c := traceID[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return nil, ErrBadTraceID
		}
	}
	return []byte(`"trace_id":"` + traceID + `"`), nil
}

func stringField(b []byte, key string) (string, bool) {
	i := bytes.Index(b, []byte(key))
	if i < 0 {
		return "", false
	}
	rest := b[i+len(key):]
	if len(rest) == 0 || rest[0] != '"' {
		return "", false
	}
	for j := 1; j < len(rest); j++ {
		switch rest[j] {
		case '\\':
			j++
		case '"':
			var s string
			if json.Unmarshal(rest[:j+1], &s) != nil {
				return "", false
			}
			return s, true
		}
	}
	return "", false
}

func intField(b []byte, key string) (int64, bool) {
	i := bytes.Index(b, []byte(key))
	if i < 0 {
		return 0, false
	}
	rest := b[i+len(key):]
	j := 0
	for j < len(rest) && (rest[j] == '-' || (rest[j] >= '0' && rest[j] <= '9')) {
		j++
	}
	v, err := strconv.ParseInt(string(rest[:j]), 10, 64)
	return v, err == nil
}
