package middleware

import (
	"bytes"
	"cmp"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

// Metrics holds per-(method, route, status) request counters, per-route latency histograms and subsystem collectors, served by MetricsHandler.
type Metrics struct {
	snap       atomic.Pointer[metricsSnap]
	mu         sync.Mutex
	collectors map[string]CollectorFunc
}

type metricsSnap struct {
	counters  map[metricKey]*atomic.Uint64
	durations map[string]*latencyHistogram
}

type metricKey struct {
	Method, Route string
	Status        int
}

type latencyHistogram struct {
	count   atomic.Uint64
	sumUS   atomic.Int64
	buckets [9]atomic.Uint64
}

var histogramBoundsMS = [...]float64{1, 5, 10, 50, 100, 250, 500, 1000}
var histogramBoundsUS = [...]int64{1_000, 5_000, 10_000, 50_000, 100_000, 250_000, 500_000, 1_000_000}

// NewMetrics returns an empty Metrics store.
func NewMetrics() *Metrics {
	m := &Metrics{
		collectors: map[string]CollectorFunc{},
	}
	m.snap.Store(&metricsSnap{
		counters:  map[metricKey]*atomic.Uint64{},
		durations: map[string]*latencyHistogram{},
	})
	return m
}

// CollectorFunc writes Prometheus text lines for a subsystem into w once per scrape; it must be cheap and safe for concurrent calls.
type CollectorFunc func(w io.Writer)

// RegisterCollector adds or replaces a named collector on the /metrics output; a nil fn removes it.
func (m *Metrics) RegisterCollector(name string, fn CollectorFunc) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if fn == nil {
		delete(m.collectors, name)
		return
	}
	m.collectors[name] = fn
}

// MetricsMiddleware returns middleware that counts every request and records its latency, labelled by r.Pattern or "unmatched".
func MetricsMiddleware(m *Metrics) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start, ww := time.Now(), newStatusWriter(w)
			record := func(status int) {
				m.record(boundMethod(r.Method), cmp.Or(r.Pattern, "unmatched"), status, time.Since(start))
			}
			defer func() {
				if v := recover(); v != nil {
					record(panickedStatus(w, ww.wroteHeader, ww.status))
					panic(v)
				}
			}()
			next.ServeHTTP(ww, r)
			record(ww.status)
		})
	}
}

func panickedStatus(w http.ResponseWriter, committed bool, status int) int {
	for cur := w; cur != nil; {
		if rw, ok := cur.(*recoveryWriter); ok {
			if !rw.started() {
				return http.StatusInternalServerError
			}
			if rw.wroteHeader {
				return rw.status
			}
			break
		}
		u, ok := cur.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			break
		}
		cur = u.Unwrap()
	}
	if committed {
		return status
	}
	return http.StatusInternalServerError
}

func boundMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace:
		return method
	}
	return "other"
}

func (m *Metrics) record(method, route string, status int, dur time.Duration) {
	key := metricKey{method, route, status}
	c, h := m.loadCounters(key, route)
	c.Add(1)
	h.observe(dur.Microseconds())
}

func (m *Metrics) loadCounters(key metricKey, route string) (*atomic.Uint64, *latencyHistogram) {
	if snap := m.snap.Load(); snap != nil {
		if c, h := snap.counters[key], snap.durations[route]; c != nil && h != nil {
			return c, h
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	snap := m.snap.Load()
	var oldCounters map[metricKey]*atomic.Uint64
	var oldDurations map[string]*latencyHistogram
	if snap != nil {
		oldCounters, oldDurations = snap.counters, snap.durations
	}
	c, h := oldCounters[key], oldDurations[route]
	if c != nil && h != nil {
		return c, h
	}
	nextCounters := maps.Clone(oldCounters)
	if nextCounters == nil {
		nextCounters = make(map[metricKey]*atomic.Uint64, 1)
	}
	if c == nil {
		c = new(atomic.Uint64)
		nextCounters[key] = c
	}
	nextDurations := maps.Clone(oldDurations)
	if nextDurations == nil {
		nextDurations = make(map[string]*latencyHistogram, 1)
	}
	if h == nil {
		h = &latencyHistogram{}
		nextDurations[route] = h
	}
	m.snap.Store(&metricsSnap{counters: nextCounters, durations: nextDurations})
	return c, h
}

func (h *latencyHistogram) observe(us int64) {
	h.count.Add(1)
	h.sumUS.Add(us)
	for i, b := range histogramBoundsUS {
		if us <= b {
			h.buckets[i].Add(1)
			return
		}
	}
	h.buckets[len(h.buckets)-1].Add(1)
}

type namedCollector struct {
	name string
	fn   CollectorFunc
}

func (m *Metrics) snapshotCollectorsLocked() []namedCollector {
	names := slices.Sorted(maps.Keys(m.collectors))
	out := make([]namedCollector, len(names))
	for i, name := range names {
		out[i] = namedCollector{name, m.collectors[name]}
	}
	return out
}

func writeMetricsSnap(sb *strings.Builder, snap *metricsSnap) {
	sb.WriteString("# HELP http_requests_total Number of HTTP requests served.\n# TYPE http_requests_total counter\n")
	if snap != nil {
		keys := slices.SortedFunc(maps.Keys(snap.counters), func(a, b metricKey) int {
			return cmp.Or(cmp.Compare(a.Method, b.Method), cmp.Compare(a.Route, b.Route), cmp.Compare(a.Status, b.Status))
		})
		for _, k := range keys {
			fmt.Fprintf(sb, "http_requests_total{method=%q,route=%q,status=\"%d\"} %d\n", k.Method, k.Route, k.Status, snap.counters[k].Load())
		}
	}
	sb.WriteString("# HELP http_request_duration_ms Request latency in ms.\n# TYPE http_request_duration_ms histogram\n")
	if snap != nil {
		for _, r := range slices.Sorted(maps.Keys(snap.durations)) {
			snap.durations[r].writePrometheus(sb, r)
		}
	}
}

func (h *latencyHistogram) writePrometheus(sb *strings.Builder, route string) {
	var cumulative uint64
	for i, b := range histogramBoundsMS {
		cumulative += h.buckets[i].Load()
		fmt.Fprintf(sb, "http_request_duration_ms_bucket{route=%q,le=\"%g\"} %d\n", route, b, cumulative)
	}
	cumulative += h.buckets[len(h.buckets)-1].Load()
	fmt.Fprintf(sb, "http_request_duration_ms_bucket{route=%q,le=\"+Inf\"} %d\n", route, cumulative)
	fmt.Fprintf(sb, "http_request_duration_ms_sum{route=%q} %g\n", route, float64(h.sumUS.Load())/1000.0)
	fmt.Fprintf(sb, "http_request_duration_ms_count{route=%q} %d\n", route, h.count.Load())
}

// MetricsHandler serves m in Prometheus text exposition format.
func MetricsHandler(m *Metrics) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		var sb strings.Builder
		writeMetricsSnap(&sb, m.snap.Load())
		m.mu.Lock()
		snapshot := m.snapshotCollectorsLocked()
		m.mu.Unlock()
		for _, c := range snapshot {
			if out := runCollectorSafely(c.name, c.fn); out != nil {
				sb.Write(out)
			}
		}
		w.Write([]byte(sb.String()))
	})
}

func runCollectorSafely(name string, fn CollectorFunc) (out []byte) {
	defer func() {
		if r := recover(); r != nil {
			out = nil
			slog.Error("metrics collector panic isolated", "collector", name, "error", textsafe.Recovered(r))
		}
	}()
	var buf bytes.Buffer
	fn(&buf)
	return buf.Bytes()
}
