package telemetry

import (
	"bytes"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// File name parts. A day's files are <kind>-YYYYMMDD.jsonl, UTC.
const (
	KindLogs   = "logs"
	KindTraces = "traces"
	// KindStats is the per-minute request counts, one line per route.
	KindStats = "stats"
	// KindHost is the machine's readings, one line a minute.
	KindHost  = "host"
	dayLayout = "20060102"
	fileExt   = ".jsonl"
)

// FileName returns the file that holds kind's lines for t's UTC day.
func FileName(kind string, t time.Time) string {
	return kind + "-" + t.UTC().Format(dayLayout) + fileExt
}

// Attr is one span attribute. A slice of these, not a map, keeps the
// written bytes in the order the caller gave.
type Attr struct{ Key, Value string }

// Span is one span of a trace, timed relative to the trace's start.
type Span struct {
	SpanID   string
	ParentID string
	Name     string
	Offset   time.Duration
	Dur      time.Duration
	// Error marks a span that failed. It is written only when true.
	Error bool
	Attrs []Attr
}

// Trace is one complete trace. Time is when its root span ended, which
// is when the line is written, so a trace file is ordered by Time.
type Trace struct {
	Time    time.Time
	TraceID string
	Route   string
	// Path is the request's own path ("/orders/42") where Route is the
	// pattern it matched. Empty for work that is not a request.
	Path   string
	Status int
	Dur    time.Duration
	// Error marks work that failed as a whole: its root span did (a
	// 500, a panic, a job that returned an error).
	Error bool
	// FailedSteps counts the spans under the root that failed, whether
	// or not the whole did: a query whose error the handler dealt with.
	FailedSteps int
	// Err is what went wrong, from whoever says it best: the first
	// failed step's error, else the first error the app logged for the
	// request, else the whole's own status text or panic. It is what
	// failures are grouped by.
	Err   string
	Spans []Span
	// Stack is where the trace failed, when a span knew: the stack of a
	// panic, from the function that panicked on. Written after the
	// spans, and only when there is one.
	Stack string
}

// LogWindow is where a request's own log lines are looked for: its
// span, and a second of margin either side.
func (tr Trace) LogWindow() (from, to time.Time) {
	return tr.Time.Add(-tr.Dur).Add(-time.Second), tr.Time.Add(time.Second)
}

// StepAttrs are the span attributes worth a line under a step's name,
// first match wins: what was run, or what was called.
var StepAttrs = []string{"db.query.text", "db.statement", "http.url", "url.full", "http.target", "messaging.destination.name"}

// Step is one of a trace's spans in Steps' order: its depth under the
// root, and the first of StepAttrs it carries as its Detail.
type Step struct {
	Span
	Depth int
	// Detail is the value of the span's first attribute of StepAttrs.
	Detail string
	// HasDetail reports whether an attribute matched, even if its value is empty.
	HasDetail bool
}

// Steps orders a trace's spans as a tree, each under its parent and
// siblings by start. A span whose parent is not in the trace hangs
// from the top; a parent loop is drawn once, where it is reached.
func Steps(tr Trace) []Step {
	known := map[string]bool{}
	for _, sp := range tr.Spans {
		known[sp.SpanID] = true
	}
	children := map[string][]int{}
	var roots []int
	for i, sp := range tr.Spans {
		if sp.ParentID != "" && sp.ParentID != sp.SpanID && known[sp.ParentID] {
			children[sp.ParentID] = append(children[sp.ParentID], i)
		} else {
			roots = append(roots, i)
		}
	}
	out := make([]Step, 0, len(tr.Spans))
	seen := make([]bool, len(tr.Spans))
	var walk func(idx []int, depth int)
	walk = func(idx []int, depth int) {
		slices.SortStableFunc(idx, func(a, b int) int { return int(tr.Spans[a].Offset - tr.Spans[b].Offset) })
		for _, i := range idx {
			if seen[i] {
				continue
			}
			seen[i] = true
			sp := tr.Spans[i]
			step := Step{Span: sp, Depth: depth}
			for _, key := range StepAttrs {
				if j := slices.IndexFunc(sp.Attrs, func(a Attr) bool { return a.Key == key }); j >= 0 {
					step.Detail = sp.Attrs[j].Value
					step.HasDetail = true
					break
				}
			}
			out = append(out, step)
			walk(children[sp.SpanID], depth+1)
		}
	}
	walk(roots, 0)
	for i := range tr.Spans {
		walk([]int{i}, 0)
	}
	return out
}

// traceHead bounds the bytes a query reads to learn a trace's summary:
// AppendTrace writes time, trace_id, route, path, status, dur_us, error,
// failed_steps and err before the spans, and a route, a path and an
// error are cut to fit as written (summaryText).
const (
	traceHead   = 1024
	maxRouteLen = 256
	maxPathLen  = 256
	maxErrLen   = 200
)

// summaryText fits s into limit bytes as the file will hold it, which
// is what traceHead counts: a quote or a backslash is written as two
// bytes, the two Unicode line separators as six, and a control
// character would be six, so those are dropped (a path of 256 of them
// was 1.5 KB on disk, and pushed the status and the error flag past
// what a query reads: the request left the failed list). Bytes that
// are not UTF-8 are dropped too, and the cut falls between characters.
func summaryText(s string, limit int) string {
	var b strings.Builder
	used := 0
	for _, r := range s {
		cost := utf8.RuneLen(r)
		switch {
		case r == utf8.RuneError || r < 0x20 || r == 0x7f:
			continue
		case r == '"' || r == '\\':
			cost = 2
		case r == '\u2028' || r == '\u2029':
			cost = 6
		}
		if used+cost > limit {
			break
		}
		used += cost
		b.WriteRune(r)
	}
	return b.String()
}

// AppendTrace appends t as one JSON line, newline included. The summary
// fields come first and in a fixed order: the readers depend on both.
func AppendTrace(dst []byte, t Trace) []byte {
	route := summaryText(t.Route, maxRouteLen)
	dst = append(dst, `{"time":"`...)
	dst = t.Time.UTC().AppendFormat(dst, time.RFC3339Nano)
	dst = append(dst, `","trace_id":`...)
	dst = appendJSONString(dst, t.TraceID)
	dst = append(dst, `,"route":`...)
	dst = appendJSONString(dst, route)
	if t.Path != "" {
		dst = append(dst, `,"path":`...)
		dst = appendJSONString(dst, summaryText(t.Path, maxPathLen))
	}
	dst = append(dst, `,"status":`...)
	dst = strconv.AppendInt(dst, int64(t.Status), 10)
	dst = append(dst, `,"dur_us":`...)
	dst = strconv.AppendInt(dst, t.Dur.Microseconds(), 10)
	dst = append(dst, `,"error":`...)
	dst = strconv.AppendBool(dst, t.Error)
	if t.FailedSteps > 0 {
		dst = append(dst, `,"failed_steps":`...)
		dst = strconv.AppendInt(dst, int64(t.FailedSteps), 10)
	}
	if t.Err != "" {
		dst = append(dst, `,"err":`...)
		dst = appendJSONString(dst, summaryText(t.Err, maxErrLen))
	}
	dst = append(dst, `,"spans":[`...)
	for i, s := range t.Spans {
		if i > 0 {
			dst = append(dst, ',')
		}
		dst = append(dst, `{"span_id":`...)
		dst = appendJSONString(dst, s.SpanID)
		dst = append(dst, `,"parent_id":`...)
		dst = appendJSONString(dst, s.ParentID)
		dst = append(dst, `,"name":`...)
		dst = appendJSONString(dst, s.Name)
		dst = append(dst, `,"start_us":`...)
		dst = strconv.AppendInt(dst, s.Offset.Microseconds(), 10)
		dst = append(dst, `,"dur_us":`...)
		dst = strconv.AppendInt(dst, s.Dur.Microseconds(), 10)
		if s.Error {
			dst = append(dst, `,"error":true`...)
		}
		if len(s.Attrs) > 0 {
			dst = append(dst, `,"attrs":{`...)
			for j, a := range s.Attrs {
				if j > 0 {
					dst = append(dst, ',')
				}
				dst = appendJSONString(dst, a.Key)
				dst = append(dst, ':')
				dst = appendJSONString(dst, a.Value)
			}
			dst = append(dst, '}')
		}
		dst = append(dst, '}')
	}
	dst = append(dst, ']')
	// After the spans, so a summary, which ends where they start,
	// never carries it.
	if t.Stack != "" {
		dst = append(dst, `,"stack":`...)
		dst = appendJSONString(dst, t.Stack)
	}
	return append(dst, "}\n"...)
}

// appendJSONString appends s as a JSON string the way slog's JSON
// handler spells it: no HTML escaping. Needles built with it match the
// bytes on disk in both file kinds.
func appendJSONString(dst []byte, s string) []byte {
	plain := true
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 || c >= 0x7f || c == '"' || c == '\\' {
			plain = false
			break
		}
	}
	if plain {
		dst = append(dst, '"')
		dst = append(dst, s...)
		return append(dst, '"')
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		// A string always encodes; keep the line valid if that changes.
		return append(dst, `""`...)
	}
	return append(dst, bytes.TrimSuffix(buf.Bytes(), []byte{'\n'})...)
}
