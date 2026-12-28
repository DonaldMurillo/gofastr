package telemetry

import (
	"container/list"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/panicstack"
)

const (
	maxSpansPerTrace = 512
	maxAttrsPerSpan  = 32
	maxAttrValue     = 1024
	maxStackLen      = 8 << 10
	maxSpanName      = 256
	maxOpenAge       = 10 * time.Minute
)

// SpanEnd is one finished span handed to a Collector.
type SpanEnd struct {
	TraceID string
	// Span's Offset is ignored; Start places the span.
	Span  Span
	Start time.Time
	// Root marks the span whose end completes the trace in this
	// process: one with no parent, or a parent in another process.
	Root bool
	// Error marks a span that failed. Only a failed root keeps the trace.
	Error bool
	// Err is what a failed span says went wrong.
	Err string
	// Route, Path and Status describe the trace; they are read from the
	// root.
	Route  string
	Path   string
	Status int
	// Job marks a root that is background work: a queue job, a
	// scheduled run.
	Job bool
	// Stack is where a failed span failed, when it knows.
	Stack string
	// Stray marks a root that is one outgoing call with nothing around
	// it. It is kept only when it was slow.
	Stray bool
	// Quiet marks a request for the framework's own assets. It is kept
	// when it failed or was slow, never as part of the sample.
	Quiet bool
}

// Collector buffers finished spans by trace and, when a trace's root
// ends, decides whether to keep it.
type Collector struct {
	cfg  Config
	sink func(Trace) error
	now  func() time.Time

	mu    sync.Mutex
	open  map[string]*openTrace
	order *list.List
	bytes int64
	// live holds, for each span that has started and not ended, the root
	// it runs under, up to maxLiveSpans spans.
	live map[liveSpan]string

	kept, sampledOut, dropped, spansDropped, writeErrs atomic.Int64

	alerts  *Alerts
	rollup  *Rollup
	onIssue func(at time.Time, traceID, spanID, issueID string)
}

// WatchAlerts has the collector count every finished request against a.
// Call it before the collector sees a span.
func (c *Collector) WatchAlerts(a *Alerts) { c.alerts = a }

// WatchStats has the collector count every finished request into r,
// leaving out the quiet paths. Call it before the collector sees a span.
func (c *Collector) WatchStats(r *Rollup) { c.rollup = r }

// WatchIssues notifies fn with the finalized issue ID whenever a root trace
// finishes (or empty issueID when a root succeeds, is sampled out, or is
// dropped unfinished). Call it before the collector sees a span.
func (c *Collector) WatchIssues(fn func(at time.Time, traceID, spanID, issueID string)) {
	c.onIssue = fn
}

// CollectorStats counts what a Collector has decided.
type CollectorStats struct {
	// Kept and SampledOut are finished traces written and not written.
	Kept, SampledOut int64
	// Dropped is the traces given up unfinished.
	Dropped int64
	// SpansDropped is the spans past a trace's span limit.
	SpansDropped int64
	// WriteErrors is the kept traces the sink refused.
	WriteErrors int64
	// OpenTraces and BufferedBytes describe the buffer now.
	OpenTraces    int
	BufferedBytes int64
}

type bufferedSpan struct {
	span  Span
	owner string // the root it started under, "" when not known
	start time.Time
	cost  int64
	err   string
	stack string
}

const (
	maxOverflowErrors = 64
	maxLogErrors      = 32
	maxDroppedParents = 4096
	maxLiveSpans      = 1 << 16
)

type overflowErrItem struct {
	spanID   string
	parentID string
	err      string
	stack    string
	cost     int64
}

type logErrItem struct {
	spanID string
	err    string
	stack  string
	cost   int64
}

type openTrace struct {
	id             string
	first          time.Time
	items          []bufferedSpan
	overflow       []overflowErrItem
	logErrs        []logErrItem
	droppedParents map[string]string
	droppedFailed  map[string]int
	bytes          int64
	multiRoot      bool
	elem           *list.Element
}

type extractedTrace struct {
	spans  []Span
	starts []time.Time
	failed int
	err    string
	logErr string
	stack  string
}

// NewCollector returns a collector that hands kept traces to sink,
// usually a Writer's WriteTrace.
func NewCollector(cfg Config, sink func(Trace) error) (*Collector, error) {
	cfg, err := cfg.Resolve()
	if err != nil {
		return nil, err
	}
	return &Collector{cfg: cfg, sink: sink, now: time.Now, open: map[string]*openTrace{}, order: list.New()}, nil
}

// Stats returns the counters and the buffer's current size.
func (c *Collector) Stats() CollectorStats {
	c.mu.Lock()
	open, buffered := len(c.open), c.bytes
	c.mu.Unlock()
	return CollectorStats{
		Kept: c.kept.Load(), SampledOut: c.sampledOut.Load(), Dropped: c.dropped.Load(),
		SpansDropped: c.spansDropped.Load(), WriteErrors: c.writeErrs.Load(),
		OpenTraces: open, BufferedBytes: buffered,
	}
}

func cut(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func spanCost(s Span) int64 {
	n := 160 + len(s.SpanID) + len(s.ParentID) + len(s.Name)
	for _, a := range s.Attrs {
		n += 32 + len(a.Key) + len(a.Value)
	}
	return int64(n)
}

type liveSpan struct{ trace, span string }

// SpanStarted notes which root a span runs under: itself when it is a root,
// else its parent's. A root that ends takes the spans that started under it,
// also those under a span of its own that is still open, and no span of
// another root of its trace. A span whose start was not seen, or whose
// parent's was not, goes by its chain of finished parents.
func (c *Collector) SpanStarted(traceID, spanID, parentID string, root bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	owner := spanID
	if !root {
		if owner = c.live[liveSpan{traceID, parentID}]; owner == "" {
			return
		}
	}
	if len(c.live) >= maxLiveSpans {
		return
	}
	if c.live == nil {
		c.live = map[liveSpan]string{}
	}
	c.live[liveSpan{traceID, spanID}] = owner
}

// endedOwnerLocked returns the root a span that just ended started under,
// "" when its start was not seen.
func (c *Collector) endedOwnerLocked(traceID, spanID string) string {
	k := liveSpan{traceID, spanID}
	owner := c.live[k]
	delete(c.live, k)
	return owner
}

// SpanEnded records one finished span.
func (c *Collector) SpanEnded(e SpanEnd) {
	s := trimSpan(e)
	ext, dropped := c.recordSpan(e, s, spanCost(s), c.now())
	if c.onIssue != nil {
		for _, id := range dropped {
			c.onIssue(time.Time{}, id, "", "")
		}
	}
	if !e.Root {
		return
	}
	c.observeRoot(e, s.Dur)
	if !c.shouldKeep(e, s.Dur) {
		if c.onIssue != nil {
			c.onIssue(e.Start, e.TraceID, s.SpanID, "")
		}
		c.sampledOut.Add(1)
		return
	}
	tr := buildTrace(e, s.Dur, ext)
	if c.onIssue != nil {
		id := ""
		if tr.Error {
			id = IssueID(TraceSummary{
				Route:  summaryText(tr.Route, maxRouteLen),
				Status: tr.Status,
				Err:    summaryText(tr.Err, maxErrLen),
			})
		}
		c.onIssue(tr.Time, tr.TraceID, s.SpanID, id)
	}
	if err := c.sink(tr); err != nil {
		c.writeErrs.Add(1)
		return
	}
	c.kept.Add(1)
}

func trimSpan(e SpanEnd) Span {
	s := e.Span
	s.Error = e.Error
	s.Name = cut(s.Name, maxSpanName)
	if len(s.Attrs) > maxAttrsPerSpan {
		s.Attrs = s.Attrs[:maxAttrsPerSpan]
	}
	for i := range s.Attrs {
		s.Attrs[i].Value = cut(s.Attrs[i].Value, maxAttrValue)
	}
	return s
}

func (c *Collector) recordSpan(e SpanEnd, s Span, cost int64, now time.Time) (*extractedTrace, []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ot := c.open[e.TraceID]
	if ot == nil {
		ot = &openTrace{id: e.TraceID, first: now}
		ot.elem = c.order.PushBack(ot)
		c.open[e.TraceID] = ot
	}
	owner := c.endedOwnerLocked(e.TraceID, s.SpanID)
	if e.Root {
		ext := c.extractRootLocked(ot, e, s)
		return ext, c.makeRoom(now)
	}
	c.bufferChildLocked(ot, e, s, cost, owner)
	return nil, c.makeRoom(now)
}

func trimStack(stack string) string {
	if stack == "" {
		return ""
	}
	return strings.ToValidUTF8(stack[:min(len(stack), maxStackLen)], "")
}

func (c *Collector) bufferChildLocked(ot *openTrace, e SpanEnd, s Span, cost int64, owner string) {
	var errText, stack string
	if e.Error {
		errText = summaryText(e.Err, maxErrLen)
		stack = trimStack(e.Stack)
	}
	if len(ot.items) < maxSpansPerTrace {
		itemCost := cost + int64(len(errText)+len(stack))
		ot.items = append(ot.items, bufferedSpan{span: s, owner: owner, start: e.Start, cost: itemCost, err: errText, stack: stack})
		ot.bytes += itemCost
		c.bytes += itemCost
		return
	}
	c.spansDropped.Add(1)
	if !e.Error {
		c.recordDroppedParentLocked(ot, s.SpanID, s.ParentID)
		return
	}
	if len(ot.overflow) >= maxOverflowErrors {
		c.recordDroppedParentLocked(ot, s.SpanID, s.ParentID)
		c.recordDroppedFailureLocked(ot, s.ParentID)
		return
	}
	var itemCost int64 = 64 + int64(len(s.SpanID)+len(s.ParentID)+len(errText)+len(stack))
	ot.overflow = append(ot.overflow, overflowErrItem{
		spanID: s.SpanID, parentID: s.ParentID, err: errText, stack: stack, cost: itemCost,
	})
	ot.bytes += itemCost
	c.bytes += itemCost
}

func (c *Collector) recordDroppedParentLocked(ot *openTrace, spanID, parentID string) {
	if spanID == "" {
		return
	}
	if ot.droppedParents == nil {
		ot.droppedParents = map[string]string{}
	}
	if _, exists := ot.droppedParents[spanID]; exists || len(ot.droppedParents) >= maxDroppedParents {
		return
	}
	ot.droppedParents[spanID] = parentID
	cost := int64(32 + len(spanID) + len(parentID))
	ot.bytes += cost
	c.bytes += cost
}

func (c *Collector) recordDroppedFailureLocked(ot *openTrace, parentID string) {
	if ot.droppedFailed == nil {
		ot.droppedFailed = map[string]int{}
	}
	if _, exists := ot.droppedFailed[parentID]; !exists {
		if len(ot.droppedFailed) >= maxDroppedParents {
			return
		}
		cost := int64(32 + len(parentID))
		ot.bytes += cost
		c.bytes += cost
	}
	ot.droppedFailed[parentID]++
}

func ownedSpanSet(ot *openTrace, rootID string) map[string]bool {
	owned := map[string]bool{rootID: true}
	for _, it := range ot.items {
		if it.owner == rootID && it.span.SpanID != "" {
			owned[it.span.SpanID] = true
		}
	}
	for growOwnedSpans(ot, owned) {
	}
	return owned
}

func growOwnedSpans(ot *openTrace, owned map[string]bool) bool {
	changed := false
	for _, it := range ot.items {
		if it.owner == "" && addOwnedSpan(owned, it.span.SpanID, it.span.ParentID) {
			changed = true
		}
	}
	for _, ov := range ot.overflow {
		if addOwnedSpan(owned, ov.spanID, ov.parentID) {
			changed = true
		}
	}
	for sid, pid := range ot.droppedParents {
		if addOwnedSpan(owned, sid, pid) {
			changed = true
		}
	}
	return changed
}

func addOwnedSpan(owned map[string]bool, spanID, parentID string) bool {
	if spanID == "" || owned[spanID] {
		return false
	}
	if parentID != "" && !owned[parentID] {
		return false
	}
	owned[spanID] = true
	return true
}

// belongsTo goes by the root the span started under when that is known.
func (it bufferedSpan) belongsTo(rootID string, owned map[string]bool) bool {
	if it.owner != "" && rootID != "" {
		return it.owner == rootID
	}
	return belongsToRoot(it.span, rootID, owned)
}

func belongsToRoot(sp Span, rootID string, owned map[string]bool) bool {
	if rootID == "" || sp.ParentID == "" {
		return true
	}
	return owned[sp.ParentID]
}

func (c *Collector) extractRootLocked(ot *openTrace, e SpanEnd, root Span) *extractedTrace {
	rootID := root.SpanID
	owned := ownedSpanSet(ot, rootID)
	ext := &extractedTrace{
		spans:  make([]Span, 1, len(ot.items)+1),
		starts: make([]time.Time, 1, len(ot.items)+1),
	}
	ext.spans[0], ext.starts[0] = root, e.Start
	rest, extractedBytes := partitionOwnedSpans(ot.items, rootID, owned, ext)
	restOv, ovBytes := partitionOwnedOverflow(ot.overflow, rootID, owned, ext)
	dfCount, dfBytes := consumeOwnedDroppedFailures(ot.droppedFailed, rootID, owned)
	ext.failed += dfCount
	dpBytes := pruneOwnedDroppedParents(ot.droppedParents, rootID, owned)
	hasOther := ot.multiRoot || len(rest) > 0 || len(restOv) > 0 || len(ot.droppedParents) > 0 || len(ot.droppedFailed) > 0
	restLogs, logBytes := partitionOwnedLogs(ot.logErrs, rootID, owned, hasOther, ext)
	extractedBytes += ovBytes + logBytes + dpBytes + dfBytes
	if len(rest) == 0 && len(restOv) == 0 && len(restLogs) == 0 && len(ot.droppedParents) == 0 && len(ot.droppedFailed) == 0 {
		c.remove(ot)
	} else {
		ot.multiRoot = true
		ot.items = rest
		ot.overflow = restOv
		ot.logErrs = restLogs
		ot.bytes = max(ot.bytes-extractedBytes, 0)
		c.bytes = max(c.bytes-extractedBytes, 0)
	}
	if e.Error && ext.stack == "" {
		ext.stack = trimStack(e.Stack)
	}
	return ext
}

func consumeOwnedDroppedFailures(df map[string]int, rootID string, owned map[string]bool) (int, int64) {
	if len(df) == 0 {
		return 0, 0
	}
	var count int
	var freed int64
	for pid, n := range df {
		if rootID == "" || pid == "" || owned[pid] {
			count += n
			freed += int64(32 + len(pid))
			delete(df, pid)
		}
	}
	return count, freed
}

func pruneOwnedDroppedParents(dp map[string]string, rootID string, owned map[string]bool) int64 {
	if len(dp) == 0 {
		return 0
	}
	var freed int64
	for sid, pid := range dp {
		if rootID == "" || owned[sid] {
			freed += int64(32 + len(sid) + len(pid))
			delete(dp, sid)
		}
	}
	return freed
}

func partitionOwnedLogs(items []logErrItem, rootID string, owned map[string]bool, hasOther bool, ext *extractedTrace) ([]logErrItem, int64) {
	if len(items) == 0 {
		return nil, 0
	}
	var rest []logErrItem
	var extractedBytes int64
	for _, li := range items {
		mine := (li.spanID == "" && !hasOther) || (li.spanID != "" && (rootID == "" || li.spanID == rootID || owned[li.spanID]))
		if !mine {
			rest = append(rest, li)
			continue
		}
		extractedBytes += li.cost
		if ext.logErr == "" && li.err != "" {
			ext.logErr = li.err
		}
		if ext.stack == "" && li.stack != "" {
			ext.stack = li.stack
		}
	}
	return rest, extractedBytes
}

func partitionOwnedSpans(items []bufferedSpan, rootID string, owned map[string]bool, ext *extractedTrace) ([]bufferedSpan, int64) {
	var rest []bufferedSpan
	var extractedBytes int64
	for _, it := range items {
		if !it.belongsTo(rootID, owned) {
			rest = append(rest, it)
			continue
		}
		extractedBytes += it.cost
		ext.spans = append(ext.spans, it.span)
		ext.starts = append(ext.starts, it.start)
		foldExtractedSpanError(it, ext)
	}
	return rest, extractedBytes
}

func partitionOwnedOverflow(items []overflowErrItem, rootID string, owned map[string]bool, ext *extractedTrace) ([]overflowErrItem, int64) {
	if len(items) == 0 {
		return nil, 0
	}
	var rest []overflowErrItem
	var extractedBytes int64
	for _, ov := range items {
		if !belongsToRoot(Span{SpanID: ov.spanID, ParentID: ov.parentID}, rootID, owned) {
			rest = append(rest, ov)
			continue
		}
		extractedBytes += ov.cost
		ext.failed++
		if ext.err == "" {
			ext.err = ov.err
		}
		if ext.stack == "" {
			ext.stack = ov.stack
		}
	}
	return rest, extractedBytes
}

func foldExtractedSpanError(it bufferedSpan, ext *extractedTrace) {
	if !it.span.Error {
		return
	}
	ext.failed++
	if ext.err == "" {
		ext.err = it.err
	}
	if ext.stack == "" {
		ext.stack = it.stack
	}
}

func (c *Collector) observeRoot(e SpanEnd, dur time.Duration) {
	if e.Stray {
		return
	}
	end := e.Start.Add(dur)
	slow := dur >= c.cfg.SlowThreshold
	if c.alerts != nil {
		c.alerts.Observe(end, e.Route, e.Error, slow)
	}
	if c.rollup == nil || e.Quiet {
		return
	}
	if e.Job {
		c.rollup.ObserveJob(end, e.Route, dur, e.Error)
	} else {
		c.rollup.ObserveStatus(end, e.Route, e.Status, dur, e.Error, slow)
	}
}

func (c *Collector) shouldKeep(e SpanEnd, dur time.Duration) bool {
	if dur >= c.cfg.SlowThreshold {
		return true
	}
	if e.Stray {
		return false
	}
	return e.Error || (!e.Quiet && sampled(e.TraceID, c.cfg.SampleRate))
}

func buildTrace(e SpanEnd, dur time.Duration, ext *extractedTrace) Trace {
	for i := range ext.spans {
		ext.spans[i].Offset = ext.starts[i].Sub(e.Start)
	}
	errText := ext.err
	if errText == "" && (e.Error || ext.failed > 0) {
		errText = ext.logErr
	}
	if errText == "" && e.Error {
		errText = e.Err
	}
	t := Trace{
		Time: e.Start.Add(dur), TraceID: e.TraceID, Route: e.Route, Path: e.Path, Status: e.Status,
		Dur: dur, Error: e.Error, FailedSteps: ext.failed, Err: errText, Spans: ext.spans,
	}
	if e.Error || ext.failed > 0 {
		t.Stack = ext.stack
	}
	return t
}

// NoteError records declared failure metadata (code or Go type) and the
// origin stack from a log line inside a trace; the trace keeps the first of each.
func (c *Collector) NoteError(traceID, text, stack string) {
	c.NoteSpanError(traceID, "", text, stack)
}

// NoteSpanError records declared failure metadata and origin stack from a log
// line scoped to spanID inside traceID, preventing sibling roots sharing a
// trace ID from inheriting each other's logged errors.
func (c *Collector) NoteSpanError(traceID, spanID, text, stack string) {
	if text == "" && stack == "" {
		return
	}
	text = summaryText(text, maxErrLen)
	stack = trimStack(stack)
	c.mu.Lock()
	defer c.mu.Unlock()
	ot := c.open[traceID]
	var cost int64
	if ot == nil {
		ot = &openTrace{id: traceID, first: c.now()}
		ot.elem = c.order.PushBack(ot)
		c.open[traceID] = ot
		cost += 160
	}
	if len(ot.logErrs) < maxLogErrors {
		itemCost := int64(48 + len(spanID) + len(text) + len(stack))
		ot.logErrs = append(ot.logErrs, logErrItem{spanID: spanID, err: text, stack: stack, cost: itemCost})
		cost += itemCost
	}
	if cost > 0 {
		ot.bytes += cost
		c.bytes += cost
		c.makeRoom(ot.first)
	}
}

// LoggedError reads a log entry at ERROR or above inside a trace for declared
// failure metadata ("error_code", "error.code", "panic_type", "error_type",
// "error.type", or a "panic" marker as the constant "panic" — never arbitrary
// error or panic message text) and the origin of its "stack".
func LoggedError(entry []byte) (traceID, text, stack string, ok bool) {
	traceID, _, text, stack, ok = LoggedSpanError(entry)
	return traceID, text, stack, ok
}

// LoggedSpanError reads a log entry at ERROR or above inside a trace for
// trace_id, optional span_id, declared failure metadata, and origin stack.
func LoggedSpanError(entry []byte) (traceID, spanID, text, stack string, ok bool) {
	lv, found := stringField(entry, `"level":`)
	if !found || len(lv) < 5 || lv[:5] != "ERROR" {
		return "", "", "", "", false
	}
	if traceID, found = stringField(entry, `"trace_id":`); !found || len(traceID) != 32 {
		return "", "", "", "", false
	}
	if sid, has := stringField(entry, `"span_id":`); has && len(sid) == 16 {
		spanID = sid
	}
	if st, has := stringField(entry, `"stack":`); has && st != "" {
		stack = panicstack.Origin(st)
	}
	for _, key := range []string{`"error_code":`, `"error.code":`, `"panic_type":`, `"error_type":`, `"error.type":`} {
		if val, has := stringField(entry, key); has && val != "" {
			return traceID, spanID, val, stack, true
		}
	}
	if val, has := stringField(entry, `"panic":`); has && val != "" {
		return traceID, spanID, "panic", stack, true
	}
	if stack != "" {
		return traceID, spanID, "", stack, true
	}
	return "", "", "", "", false
}

func (c *Collector) makeRoom(now time.Time) []string {
	var dropped []string
	for front := c.order.Front(); front != nil; front = c.order.Front() {
		old := front.Value.(*openTrace)
		if c.bytes <= c.cfg.MaxMemoryBytes && now.Sub(old.first) < maxOpenAge {
			break
		}
		c.remove(old)
		c.dropped.Add(1)
		dropped = append(dropped, old.id)
	}
	return dropped
}

func (c *Collector) remove(ot *openTrace) {
	c.order.Remove(ot.elem)
	delete(c.open, ot.id)
	c.bytes -= ot.bytes
}

func sampled(traceID string, rate float64) bool {
	if len(traceID) < 16 {
		return false
	}
	v, err := strconv.ParseUint(traceID[:16], 16, 64)
	if err != nil {
		return false
	}
	return float64(v>>11)/(1<<53) < rate
}
