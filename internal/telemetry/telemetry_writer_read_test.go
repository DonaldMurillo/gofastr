package telemetry

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) set(t time.Time) {
	c.mu.Lock()
	c.t = t
	c.mu.Unlock()
}

var day0 = time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)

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

func expect(t testing.TB, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Errorf(format, args...)
	}
}

func logLine(t time.Time, msg string) []byte {
	return []byte(`{"time":"` + t.UTC().Format(time.RFC3339Nano) + `","level":"INFO","msg":"` + msg + `"}`)
}

func mustWriteFile(t testing.TB, path string, data []byte) {
	t.Helper()
	noErr(t, os.WriteFile(path, data, 0o600))
}

func mustSeal(t testing.TB, dir, kind string, day time.Time) {
	t.Helper()
	noErr(t, SealDay(dir, kind, day))
}

func mustOpen(t testing.TB, dir string) *Store {
	t.Helper()
	s := must(Open(Config{Dir: dir}))(t)
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func mustWriter(t testing.TB, cfg Config, now func() time.Time, seal bool) *Writer {
	t.Helper()
	w := must(newWriter(cfg, now, seal))(t)
	t.Cleanup(func() { _ = w.Close() })
	return w
}

func mustCollector(t testing.TB, cfg Config, sink func(Trace) error) *Collector {
	t.Helper()
	if cfg.Dir == "" {
		cfg.Dir = "unused"
	}
	if sink == nil {
		sink = func(Trace) error { return nil }
	}
	return must(NewCollector(cfg, sink))(t)
}

func dayFiles(t *testing.T, dir string) []string {
	t.Helper()
	paths := must(filepath.Glob(filepath.Join(dir, "*.jsonl")))(t)
	for i := range paths {
		paths[i] = filepath.Base(paths[i])
	}
	slices.Sort(paths)
	return paths
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries := must(os.ReadDir(dir))(t)
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.Name()
	}
	return out
}

func seed(t *testing.T, dir string, day time.Time, size int) {
	t.Helper()
	for _, kind := range []string{KindLogs, KindTraces} {
		mustWriteFile(t, filepath.Join(dir, FileName(kind, day)), make([]byte, size))
	}
}

func writeKindDay(t *testing.T, dir, kind string, day time.Time, lines [][]byte) {
	t.Helper()
	var b []byte
	for _, l := range lines {
		b = append(append(b, l...), '\n')
	}
	mustWriteFile(t, filepath.Join(dir, FileName(kind, day)), b)
}

func writeLogDay(t *testing.T, dir string, day time.Time, n int) {
	t.Helper()
	lines := make([][]byte, n)
	for i := range n {
		lines[i] = logLine(day.Add(time.Duration(i)*time.Second), "line")
	}
	writeKindDay(t, dir, KindLogs, day, lines)
}

func dayOfLines(t *testing.T, dir string, day time.Time, n int) (logs, traces []byte) {
	t.Helper()
	pad := strings.Repeat("x", 180)
	for i := range n {
		at := day.Add(time.Duration(i) * time.Second)
		logs = append(logs, fmt.Sprintf(`{"time":%q,"level":"INFO","msg":"line-%05d","pad":%q}`+"\n", at.Format(time.RFC3339Nano), i, pad)...)
		traces = AppendTrace(traces, Trace{Time: at, TraceID: fmt.Sprintf("%016x%016x", i*7919+1, i), Route: "GET /r", Status: 200,
			Dur: time.Duration(i%900) * time.Millisecond, Spans: []Span{{SpanID: "01", Name: "root", Attrs: []Attr{{Key: "pad", Value: pad}}}}})
	}
	mustWriteFile(t, filepath.Join(dir, FileName(KindLogs, day)), logs)
	mustWriteFile(t, filepath.Join(dir, FileName(KindTraces, day)), traces)
	return logs, traces
}

func gunzipAll(t *testing.T, path string) []byte {
	t.Helper()
	f := must(os.Open(path))(t)
	defer f.Close()
	return must(io.ReadAll(must(gzip.NewReader(f))(t)))(t)
}

func readIndexBytes(t *testing.T, path string) (*sealedIndex, error) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readIndex(f)
}

func assertOwnerOnly(t *testing.T, path string) {
	t.Helper()
	info := must(os.Stat(path))(t)
	assert(t, runtime.GOOS == "windows" || info.Mode().Perm()&0o077 == 0, "%s mode %v: want owner-only", filepath.Base(path), info.Mode())
}

func TestWriterWritesDayFilesTheStoreReads(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "telemetry")
	ck := &clock{t: day0.Add(23*time.Hour + 59*time.Minute)}
	w := mustWriter(t, Config{Dir: dir}, ck.now, false)
	id := strings.Repeat("ab", 16)
	noErr(t, w.WriteLog(logLine(ck.now(), "before midnight")))
	ck.set(day0.Add(24*time.Hour + time.Second))
	noErr(t, w.WriteLog(logLine(ck.now(), "after midnight")))
	noErr(t, w.WriteTrace(Trace{Time: ck.now(), TraceID: id, Route: "GET /x", Status: 200, Dur: time.Millisecond,
		Spans: []Span{{SpanID: "0000000000000001", Name: "HTTP GET /x", Dur: time.Millisecond}}}))
	wantFiles := []string{"logs-20261110.jsonl", "logs-20261111.jsonl", "traces-20261111.jsonl"}
	assert(t, slices.Equal(dayFiles(t, dir), wantFiles), "files %v, want %v", dayFiles(t, dir), wantFiles)
	assertOwnerOnly(t, dir)
	assertOwnerOnly(t, filepath.Join(dir, "logs-20261110.jsonl"))
	s := mustOpen(t, dir)
	tail := must(s.TailLogs(10, slog.LevelDebug))(t)
	assert(t, len(tail) == 2 && strings.Contains(string(tail[0].Line), "before midnight") && strings.Contains(string(tail[1].Line), "after midnight"), "tail = %v", tail)
	line, ok, err := s.TraceByID(id)
	assert(t, err == nil && ok && json.Valid(line), "TraceByID: %s, %v, %v", line, ok, err)
	st := w.Stats()
	assert(t, st.LogLines == 2 && st.Traces == 1 && st.Dropped == 0 && st.LogBytes > 0 && st.TraceBytes == int64(len(line))+1, "stats %+v", st)
	noErr(t, w.Close())
	assert(t, errors.Is(w.WriteLog(logLine(ck.now(), "late")), ErrClosed), "write after Close did not return ErrClosed")
}

func TestWriterRemovesFilesPastRetention(t *testing.T) {
	dir := t.TempDir()
	for d := range 5 {
		seed(t, dir, day0.Add(time.Duration(d)*24*time.Hour), 10)
	}
	other := filepath.Join(dir, "notes.txt")
	mustWriteFile(t, other, []byte("x"))
	w := mustWriter(t, Config{Dir: dir, Retention: 48 * time.Hour}, (&clock{t: day0.Add(4*24*time.Hour + 12*time.Hour)}).now, false)
	want := []string{"logs-20261112.jsonl", "logs-20261113.jsonl", "logs-20261114.jsonl",
		"traces-20261112.jsonl", "traces-20261113.jsonl", "traces-20261114.jsonl"}
	assert(t, slices.Equal(dayFiles(t, dir), want), "files %v, want %v", dayFiles(t, dir), want)
	_, err := os.Stat(other)
	noErr(t, err)
	assert(t, w.Stats().FilesRemoved == 4, "FilesRemoved = %d, want 4", w.Stats().FilesRemoved)
}

func TestWriterHoldsTheDiskCap(t *testing.T) {
	dir := t.TempDir()
	for d := range 3 {
		seed(t, dir, day0.Add(time.Duration(d)*24*time.Hour), 1000)
	}
	ck := &clock{t: day0.Add(3*24*time.Hour + time.Hour)}
	w := mustWriter(t, Config{Dir: dir, MaxDiskBytes: 4500}, ck.now, false)
	got := dayFiles(t, dir)
	assert(t, len(got) == 4 && got[0] == "logs-20261111.jsonl", "after open: %v", got)
	big := logLine(ck.now(), strings.Repeat("x", 1<<20))
	var refused int
	for range 40 {
		if err := w.WriteLog(slices.Clone(big)); errors.Is(err, ErrDiskFull) {
			refused++
		} else {
			noErr(t, err)
		}
	}
	assert(t, slices.Equal(dayFiles(t, dir), []string{"logs-20261113.jsonl"}), "files %v", dayFiles(t, dir))
	info := must(os.Stat(filepath.Join(dir, "logs-20261113.jsonl")))(t)
	assert(t, refused > 0 && info.Size() <= 4500+pruneEvery+int64(len(big)), "refused=%d size=%d", refused, info.Size())
	assert(t, w.Stats().Dropped == int64(refused), "Dropped=%d refused=%d", w.Stats().Dropped, refused)
	ck.set(day0.Add(4*24*time.Hour + time.Minute))
	for i := range 2 {
		noErr(t, w.WriteLog(logLine(ck.now(), fmt.Sprint("new day ", i))))
	}
	assert(t, slices.Equal(dayFiles(t, dir), []string{"logs-20261114.jsonl"}), "files %v", dayFiles(t, dir))
}

type collectorCase struct {
	name                             string
	cfg                              Config
	id                               string
	dur                              time.Duration
	fails, keep, rootFails, stray, q bool
}

func checkCollectorCase(t *testing.T, start time.Time, tc collectorCase) {
	t.Helper()
	var got []Trace
	c := mustCollector(t, tc.cfg, func(tr Trace) error { got = append(got, tr); return nil })
	c.SpanEnded(SpanEnd{TraceID: tc.id, Start: start.Add(2 * time.Millisecond), Error: tc.fails,
		Span: Span{SpanID: "000000000000000c", ParentID: "000000000000000a", Name: "db.query", Dur: time.Millisecond}})
	c.SpanEnded(SpanEnd{TraceID: tc.id, Start: start, Root: true, Route: "GET /x", Status: 200,
		Error: tc.rootFails, Stray: tc.stray, Quiet: tc.q,
		Span: Span{SpanID: "000000000000000a", Name: "HTTP GET /x", Dur: tc.dur}})
	st := c.Stats()
	if (len(got) == 1) != tc.keep || st.Kept+st.SampledOut != 1 || (st.Kept == 1) != tc.keep || st.OpenTraces != 0 || st.BufferedBytes != 0 {
		t.Errorf("%s: wrote %d traces, stats %+v", tc.name, len(got), st)
		return
	}
	if !tc.keep {
		return
	}
	tr, wantFailSteps := got[0], 0
	if tc.fails {
		wantFailSteps = 1
	}
	expect(t, tr.TraceID == tc.id && tr.Route == "GET /x" && tr.Status == 200 && tr.Dur == tc.dur && tr.Error == tc.rootFails &&
		tr.FailedSteps == wantFailSteps && tr.Time.Equal(start.Add(tc.dur)) && len(tr.Spans) == 2 &&
		tr.Spans[0].Name == "HTTP GET /x" && tr.Spans[0].Offset == 0 && tr.Spans[1].Offset == 2*time.Millisecond &&
		tr.Spans[0].Error == tc.rootFails && tr.Spans[1].Error == tc.fails, "%s: trace %+v", tc.name, tr)
}

func TestCollectorKeepsErrorsSlowAndTheSampledShare(t *testing.T) {
	start, low, high := day0.Add(time.Hour), "00"+strings.Repeat("1", 30), "ff"+strings.Repeat("1", 30)
	for _, tc := range []collectorCase{
		{name: "ordinary, rate 1", cfg: Config{SampleRate: 1}, id: high, dur: time.Millisecond, keep: true},
		{name: "ordinary, keep none", cfg: Config{KeepNoOrdinary: true}, id: low, dur: time.Millisecond},
		{name: "ordinary, in sampled share", cfg: Config{SampleRate: 0.01}, id: low, dur: time.Millisecond, keep: true},
		{name: "ordinary, outside share", cfg: Config{SampleRate: 0.01}, id: high, dur: time.Millisecond},
		{name: "slow", cfg: Config{KeepNoOrdinary: true, SlowThreshold: time.Second}, id: high, dur: time.Second, keep: true},
		{name: "just under slow", cfg: Config{KeepNoOrdinary: true, SlowThreshold: time.Second}, id: high, dur: time.Second - 1},
		{name: "step failed, whole did not", cfg: Config{KeepNoOrdinary: true}, id: high, dur: time.Millisecond, fails: true},
		{name: "step failed, sampled in", cfg: Config{SampleRate: 1}, id: high, dur: time.Millisecond, fails: true, keep: true},
		{name: "stray call, sampled in", cfg: Config{SampleRate: 1}, id: low, dur: time.Millisecond, stray: true},
		{name: "stray call failed", cfg: Config{SampleRate: 1}, id: low, dur: time.Millisecond, rootFails: true, stray: true},
		{name: "stray call slow", cfg: Config{KeepNoOrdinary: true, SlowThreshold: time.Second}, id: high, dur: time.Second, keep: true, stray: true},
		{name: "quiet request", cfg: Config{SampleRate: 1}, id: low, dur: time.Millisecond, q: true},
		{name: "quiet request failed", cfg: Config{KeepNoOrdinary: true}, id: high, dur: time.Millisecond, keep: true, rootFails: true, q: true},
		{name: "whole failed", cfg: Config{KeepNoOrdinary: true}, id: high, dur: time.Millisecond, keep: true, rootFails: true},
	} {
		checkCollectorCase(t, start, tc)
	}
}

func TestCollectorBufferIsBounded(t *testing.T) {
	ck, written := &clock{t: day0}, 0
	c := mustCollector(t, Config{MaxMemoryBytes: 64 << 10, SampleRate: 1}, func(Trace) error { written++; return nil })
	c.now = ck.now
	span := func(i int, root bool) SpanEnd {
		return SpanEnd{TraceID: fmt.Sprintf("%032x", i), Start: day0, Root: root,
			Span: Span{SpanID: "000000000000000a", Name: "work", Attrs: []Attr{{"k", strings.Repeat("v", 5000)}}}}
	}
	for i := range 2000 {
		c.SpanEnded(span(i, false))
		assert(t, c.Stats().BufferedBytes <= 64<<10, "after %d spans buffer=%d > 64 KiB", i+1, c.Stats().BufferedBytes)
	}
	st := c.Stats()
	assert(t, st.Dropped > 0 && st.OpenTraces > 0 && int64(st.OpenTraces)+st.Dropped == 2000, "stats %+v", st)
	assert(t, st.BufferedBytes/int64(st.OpenTraces) <= maxAttrValue+512, "per trace = %d", st.BufferedBytes/int64(st.OpenTraces))
	c.SpanEnded(span(1999, true))
	assert(t, written == 1, "newest waiting trace not written")
	ck.set(day0.Add(maxOpenAge))
	c.SpanEnded(span(5000, true))
	assert(t, c.Stats().OpenTraces == 0 && c.Stats().BufferedBytes == 0, "stale buffered: %+v", c.Stats())
}

func TestCollectorCapsSpansPerTrace(t *testing.T) {
	var got Trace
	c := mustCollector(t, Config{SampleRate: 1}, func(tr Trace) error { got = tr; return nil })
	id := strings.Repeat("1", 32)
	for range maxSpansPerTrace + 10 {
		c.SpanEnded(SpanEnd{TraceID: id, Start: day0, Span: Span{Name: "child"}})
	}
	c.SpanEnded(SpanEnd{TraceID: id, Start: day0, Root: true, Span: Span{Name: "root"}})
	assert(t, len(got.Spans) == maxSpansPerTrace+1 && got.Spans[0].Name == "root" && c.Stats().SpansDropped == 10, "spans=%d dropped=%d", len(got.Spans), c.Stats().SpansDropped)
	assert(t, len(AppendTrace(nil, got)) <= maxLine, "full trace exceeds maxLine")
}

func verifyTrimmedTrace(t *testing.T, s *Store, id string, wantSpans int, wantAttrs bool) {
	t.Helper()
	line, ok, err := s.TraceByID(id)
	if err != nil || !ok {
		t.Errorf("%s: not found (ok %v, err %v)", id[:4], ok, err)
		return
	}
	expect(t, len(line) <= maxLine, "%s: line %d bytes", id[:4], len(line))
	tr := must(ParseTrace(line))(t)
	expect(t, len(tr.Spans) == wantSpans && (len(tr.Spans[0].Attrs) > 0) == wantAttrs, "%s: spans=%d attrs=%v", id[:4], len(tr.Spans), len(tr.Spans[0].Attrs) > 0)
}

func TestOversizedTraceIsTrimmedToWhatAReaderReturns(t *testing.T) {
	dir, now := t.TempDir(), time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)
	w := mustWriter(t, Config{Dir: dir}, func() time.Time { return now }, false)
	big := Trace{Time: now, TraceID: strings.Repeat("a", 32), Route: "GET /report", Status: 500, Error: true, Dur: time.Second}
	for i := range 400 {
		big.Spans = append(big.Spans, Span{SpanID: "s" + strings.Repeat("0", 8), Name: "SELECT", Dur: time.Millisecond, Offset: time.Duration(i) * time.Millisecond,
			Attrs: []Attr{{"db.statement", strings.Repeat("x", 1000)}, {"a", strings.Repeat("y", 1000)}, {"b", strings.Repeat("z", 1000)}}})
	}
	wide := Trace{Time: now, TraceID: strings.Repeat("b", 32), Route: "GET /wide", Status: 200, Dur: time.Second}
	for range 500 {
		wide.Spans = append(wide.Spans, Span{SpanID: strings.Repeat("9", 4000), Name: "step", Dur: time.Millisecond})
	}
	small := Trace{Time: now, TraceID: strings.Repeat("c", 32), Route: "GET /", Status: 200, Dur: time.Millisecond,
		Spans: []Span{{SpanID: "s1", Name: "x", Dur: time.Millisecond, Attrs: []Attr{{"k", "v"}}}}}
	for _, tr := range []Trace{big, wide, small} {
		noErr(t, w.WriteTrace(tr))
	}
	expect(t, len(big.Spans) == 400 && len(big.Spans[0].Attrs) == 3 && len(wide.Spans) == 500, "caller spans mutated")
	expect(t, w.Stats().Trimmed == 2, "Trimmed = %d, want 2", w.Stats().Trimmed)
	s := mustOpen(t, dir)
	verifyTrimmedTrace(t, s, big.TraceID, 400, false)
	verifyTrimmedTrace(t, s, wide.TraceID, 250, false)
	verifyTrimmedTrace(t, s, small.TraceID, 1, true)
	listed := must(s.Traces(TraceQuery{Failed: true}, 10))(t)
	expect(t, len(listed) == 1 && listed[0].TraceID == big.TraceID, "failed list = %v", listed)
}

func TestLateWriteDoesNotReopenAFinishedDay(t *testing.T) {
	dir := t.TempDir()
	ck := &clock{t: time.Date(2026, 11, 13, 23, 59, 0, 0, time.UTC)}
	w := mustWriter(t, Config{Dir: dir}, ck.now, false)
	write := func(at time.Time, msg string) { ck.set(at); noErr(t, w.WriteLog(logLine(at, msg))) }
	write(ck.now(), "before")
	write(time.Date(2026, 11, 14, 0, 0, 1, 0, time.UTC), "after")
	write(time.Date(2026, 11, 13, 23, 59, 59, 999e6, time.UTC), "straggler")
	read := func(day int) string {
		b, _ := os.ReadFile(filepath.Join(dir, FileName(KindLogs, time.Date(2026, 11, day, 0, 0, 0, 0, time.UTC))))
		return string(b)
	}
	expect(t, !strings.Contains(read(13), "straggler") && strings.Contains(read(13), "before"), "day 13: %s", read(13))
	expect(t, strings.Contains(read(14), "straggler") && strings.Contains(read(14), "after"), "day 14: %s", read(14))
}

func checkDayWritersClosed(t *testing.T, w *Writer, msg string) {
	t.Helper()
	for _, d := range []*dayFileWriter{&w.logs, &w.traces, &w.stats, &w.host} {
		d.mu.Lock()
		open := d.f != nil
		d.mu.Unlock()
		assert(t, !open, "%s: %s", d.kind, msg)
	}
}

func runCloseRaceWorker(t *testing.T, w *Writer, ck *clock, start <-chan struct{}, flipDay bool) {
	<-start
	for i := range 50 {
		if i == 10 && flipDay {
			ck.set(time.Date(2026, 11, 14, 0, 0, 1, 0, time.UTC))
		}
		if err := w.WriteLog([]byte(`{"time":"2026-11-13T23:59:59Z","msg":"x"}`)); err != nil && !errors.Is(err, ErrClosed) {
			t.Errorf("write: %v", err)
		}
	}
}

func runCloseRaceOnce(t *testing.T) {
	t.Helper()
	ck := &clock{t: time.Date(2026, 11, 13, 23, 59, 59, 0, time.UTC)}
	w := must(newWriter(Config{Dir: t.TempDir()}, ck.now, true))(t)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for g := range 4 {
		wg.Add(1)
		go func() { defer wg.Done(); runCloseRaceWorker(t, w, ck, start, g == 0) }()
	}
	close(start)
	noErr(t, w.Close())
	checkDayWritersClosed(t, w, "day file still open after Close")
	wg.Wait()
	checkDayWritersClosed(t, w, "write after Close reopened day file")
	assert(t, errors.Is(w.WriteLog([]byte(`{"time":"2026-11-14T00:00:02Z"}`)), ErrClosed), "write after Close not ErrClosed")
}

func TestCloseAgainstWritesInFlight(t *testing.T) {
	for range 300 {
		runCloseRaceOnce(t)
	}
}

func TestRefusedStatsAreKept(t *testing.T) {
	dir := t.TempDir()
	ck := &clock{t: time.Date(2026, 11, 13, 10, 0, 30, 0, time.UTC)}
	logPath := filepath.Join(dir, FileName(KindLogs, ck.now()))
	mustWriteFile(t, logPath, bytes.Repeat([]byte("x"), 4096))
	w := mustWriter(t, Config{Dir: dir, MaxDiskBytes: 1024}, ck.now, false)
	assert(t, w.full.Load(), "directory is not over cap")
	r := NewRollup()
	r.Observe(ck.now().Add(-2*time.Minute), "GET /a", time.Millisecond, false, false)
	assert(t, errors.Is(w.FlushStats(r, false), ErrDiskFull) && len(r.cells) == 1, "FlushStats full: cells=%d", len(r.cells))
	noErr(t, os.Remove(logPath))
	ck.set(ck.now().Add(61 * time.Second))
	noErr(t, w.FlushStats(r, false))
	stats, _ := os.ReadFile(filepath.Join(dir, FileName(KindStats, ck.now())))
	expect(t, len(r.cells) == 0 && bytes.Contains(stats, []byte(`"route":"GET /a"`)), "kept minute not written: %s", stats)
	w.full.Store(true)
	w.lastPrune.Store(ck.now().Unix())
	r.Observe(ck.now().Add(-90*time.Minute), "GET /old", time.Millisecond, false, false)
	r.Observe(ck.now().Add(-5*time.Minute), "GET /recent", time.Millisecond, false, false)
	before := w.Stats().Dropped
	expect(t, errors.Is(w.FlushStats(r, false), ErrDiskFull) && len(r.cells) == 1 && w.Stats().Dropped == before+1, "after hour full: cells=%d dropped=%d", len(r.cells), w.Stats().Dropped-before)
	noErr(t, w.Close())
	expect(t, errors.Is(w.FlushStats(r, true), ErrClosed) && len(r.cells) == 1, "FlushStats closed")
}

func TestFilesBeingPackedDoNotCountTowardTheCap(t *testing.T) {
	dir, now := t.TempDir(), time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	plain := filepath.Join(dir, FileName(KindLogs, now.Add(-24*time.Hour)))
	mustWriteFile(t, plain, bytes.Repeat([]byte("x"), 3000))
	mustWriteFile(t, strings.TrimSuffix(plain, extPlain)+extData+extTmp, bytes.Repeat([]byte("y"), 3000))
	w := mustWriter(t, Config{Dir: dir, MaxDiskBytes: 4000}, func() time.Time { return now }, false)
	_, err := os.Stat(plain)
	expect(t, err == nil && !w.full.Load(), "stat=%v full=%v", err, w.full.Load())
}

func TestCloseWaitsForAPassThatIsStarting(t *testing.T) {
	w := mustWriter(t, Config{Dir: t.TempDir()}, time.Now, true)
	w.bg.Wait()
	w.bgMu.Lock()
	closed := make(chan error, 1)
	go func() { closed <- w.Close() }()
	select {
	case <-closed:
		t.Fatal("Close returned while pass held bgMu")
	case <-time.After(100 * time.Millisecond):
	}
	w.bgMu.Unlock()
	select {
	case err := <-closed:
		noErr(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Close never returned")
	}
}

func traceIDsFromQuery(t *testing.T, s *Store, q TraceQuery, limit int) []string {
	t.Helper()
	got := must(s.Traces(q, limit))(t)
	out := make([]string, len(got))
	for i, g := range got {
		out[i] = g.TraceID
	}
	return out
}

func TestWindowEndKeepsTheNewestLongLines(t *testing.T) {
	dir, base := t.TempDir(), time.Date(2026, 11, 12, 1, 0, 0, 0, time.UTC)
	now := base
	w := mustWriter(t, Config{Dir: dir}, func() time.Time { return now }, false)
	id := func(i int) string { return fmt.Sprintf("%032x", i) }
	for i := range 3000 {
		now = base.Add(time.Duration(i) * time.Second)
		noErr(t, w.WriteTrace(Trace{Time: now, TraceID: id(i), Route: "GET /small", Status: 200, Dur: time.Millisecond,
			Spans: []Span{{SpanID: "s", Name: "x", Dur: time.Millisecond}}}))
	}
	longSpans := make([]Span, 500)
	for j := range longSpans {
		longSpans[j] = Span{SpanID: "s", Name: strings.Repeat("n", 200), Dur: time.Millisecond, Attrs: []Attr{{"q", strings.Repeat("v", 200)}}}
	}
	var want []string
	for i := 3000; i < 3006; i++ {
		now = base.Add(time.Duration(i) * time.Second)
		noErr(t, w.WriteTrace(Trace{Time: now, TraceID: id(i), Route: "GET /long", Status: 200, Dur: time.Second, Spans: longSpans}))
		want = append([]string{id(i)}, want...)
	}
	noErr(t, w.Close())
	s := mustOpen(t, dir)
	expect(t, slices.Equal(traceIDsFromQuery(t, s, TraceQuery{To: now.Add(10 * time.Second)}, 6), want), "window ending after newest")
	expect(t, slices.Equal(traceIDsFromQuery(t, s, TraceQuery{From: base.Add(3000 * time.Second), To: now.Add(10 * time.Second), OldestFirst: true}, 6), want), "oldest-first window")
	got := traceIDsFromQuery(t, s, TraceQuery{To: base.Add(2990 * time.Second)}, 6)
	expect(t, len(got) == 6 && got[0] == id(2990), "window ending at 2990 = %v", got)
}

func TestQuerySurvivesADayPackedOrRemovedUnderIt(t *testing.T) {
	dir := t.TempDir()
	writeLogDay(t, dir, day0, 5)
	s := mustOpen(t, dir)
	count := func(d dayRef, sealed bool) (int, error) {
		n := 0
		each := func([]byte) bool { n++; return true }
		if sealed {
			err := s.scanSealed(d, false, time.Time{}, time.Time{}, true, each)
			return n, err
		}
		err := s.scanPlain(d, time.Time{}, time.Time{}, true, each)
		return n, err
	}
	mustSeal(t, dir, KindLogs, day0)
	stale := dayRef{base: dayBase(KindLogs, day0), day: day0}
	_, err := count(stale, false)
	assert(t, errors.Is(err, errDayMoved), "moved plain day = %v", err)
	assert(t, len(must(s.TailLogs(10, -100))(t)) == 5, "packed day line count != 5")
	for _, ext := range []string{extData, extIndex} {
		noErr(t, os.Remove(filepath.Join(dir, stale.base+ext)))
	}
	_, err = count(stale, true)
	assert(t, errors.Is(err, os.ErrNotExist), "removed sealed day = %v", err)
}

func TestScanPassesOverWhatItsListingLost(t *testing.T) {
	dir := t.TempDir()
	writeLogDay(t, dir, day0, 3)
	writeLogDay(t, dir, day0.Add(24*time.Hour), 4)
	s := mustOpen(t, dir)
	scanWithHook := func(hook func()) int {
		n, first := 0, true
		noErr(t, s.scan(KindLogs, time.Time{}, time.Time{}, true, false, func([]byte) bool {
			if first {
				first = false
				hook()
			}
			n++
			return true
		}))
		return n
	}
	expect(t, scanWithHook(func() { mustSeal(t, dir, KindLogs, day0) }) == 7, "scan during seal != 7")
	expect(t, scanWithHook(func() {
		base := dayBase(KindLogs, day0)
		_ = os.Remove(filepath.Join(dir, base+extData))
		_ = os.Remove(filepath.Join(dir, base+extIndex))
	}) == 4, "scan during remove != 4")
}

func TestDayPackedDuringItsListingIsListed(t *testing.T) {
	dir := t.TempDir()
	missed := []time.Time{day0, day0.Add(24 * time.Hour)}
	for _, day := range missed {
		dayOfLines(t, dir, day, 20)
	}
	calls := 0
	list := func() ([]fs.DirEntry, error) {
		day := missed[calls]
		calls++
		if err := SealDay(dir, KindTraces, day); err != nil {
			return nil, err
		}
		entries, err := os.ReadDir(dir)
		return slices.DeleteFunc(entries, func(e fs.DirEntry) bool { return strings.HasPrefix(e.Name(), dayBase(KindTraces, day)) }), err
	}
	assert(t, len(must(listDays(list, KindTraces, time.Time{}, time.Time{}))(t)) == 2, "want 2 days")
}

func TestTraceByIDPassesOverWhatItsListingLost(t *testing.T) {
	dir := t.TempDir()
	dayOfLines(t, dir, day0, 20)
	s := mustOpen(t, dir)
	id := fmt.Sprintf("%016x%016x", 7*7919+1, 7)
	needle := must(traceNeedle(id))(t)
	listed := must(s.days(KindTraces, time.Time{}, time.Time{}))(t)
	assert(t, len(listed) == 1 && !listed[0].sealed, "want 1 plain day: %+v", listed)
	mustSeal(t, dir, KindTraces, day0)
	assert(t, bytes.Contains(must(s.traceInDay(listed[0], id, needle))(t), needle), "packed since listing missed trace")
	listed = must(s.days(KindTraces, time.Time{}, time.Time{}))(t)
	assert(t, len(listed) == 1 && listed[0].sealed, "want 1 sealed day: %+v", listed)
	for _, ext := range []string{extData, extHeads, extIndex} {
		noErr(t, os.Remove(filepath.Join(dir, listed[0].base+ext)))
	}
	assert(t, must(s.traceInDay(listed[0], id, needle))(t) == nil, "removed day returned data")
}

func TestDamagedBlockIsNotServed(t *testing.T) {
	dir := t.TempDir()
	writeLogDay(t, dir, day0, 50)
	mustSeal(t, dir, KindLogs, day0)
	s := mustOpen(t, dir)
	assert(t, len(must(s.TailLogs(100, -100))(t)) == 50, "setup tail != 50")
	name := filepath.Join(dir, dayBase(KindLogs, day0)+extData)
	b := must(os.ReadFile(name))(t)
	b[len(b)-8] ^= 0xff
	mustWriteFile(t, name, b)
	_, err := s.TailLogs(100, -100)
	expect(t, err != nil, "corrupt block served without error")
}

func TestQuantileSurvivesAnyCount(t *testing.T) {
	for _, n := range []int64{1, 9e8, 4e12, 1 << 50} {
		h := [statBuckets]int64{len(statBounds) - 1: n}
		for _, pct := range []int64{50, 95} {
			got := quantile(&h, pct)
			expect(t, got >= statBounds[len(statBounds)-2] && got <= statBounds[len(statBounds)-1], "p%d of %d = %v", pct, n, got)
		}
	}
	huge := [statBuckets]int64{0: 1 << 61, 1: 1 << 50}
	expect(t, quantile(&huge, 95) == 0, "overflow quantile != 0")
	one := [statBuckets]int64{3: 1}
	expect(t, quantile(&one, 50) == (statBounds[2]+statBounds[3])/2, "one request quantile = %v", quantile(&one, 50))
}

func TestDiskRuleResolvesAtAnyLine(t *testing.T) {
	now := time.Unix(1700000000, 0)
	for atLeast, resolveAt := range map[int]int{90: 85, 6: 1, 5: 4, 3: 2, 1: 0} {
		a := mustAlerts(t, AlertRule{Name: "disk", Kind: AlertDisk, AtLeast: atLeast})
		a.SetDisk(atLeast)
		ev := a.Check(now)
		assert(t, len(ev) == 1 && ev[0].Firing, "%d%% did not fire: %v", atLeast, ev)
		a.SetDisk(resolveAt + 1)
		expect(t, len(a.Check(now)) == 0, "%d%% fired/resolved above resolve line %d%%", atLeast, resolveAt)
		a.SetDisk(resolveAt)
		ev = a.Check(now)
		expect(t, len(ev) == 1 && !ev[0].Firing, "%d%% did not resolve at %d%%: %v", atLeast, resolveAt, ev)
	}
}

func checkSeenOnce(t *testing.T, what string, total int, seen []string) {
	t.Helper()
	expect(t, len(seen) == total, "%s: %d rows, want %d", what, len(seen), total)
	count := map[string]int{}
	for _, v := range seen {
		count[v]++
	}
	for i := range total {
		expect(t, count[fmt.Sprintf("%032x", i)] == 1, "%s: row %d listed %d times", what, i, count[fmt.Sprintf("%032x", i)])
	}
}

func walkTracePagesOlder(t *testing.T, s *Store, total, size int) []string {
	var seen []string
	for to := (time.Time{}); len(seen) < total+1; {
		page := must(s.Traces(TraceQuery{To: to}, size))(t)
		if len(page) == 0 {
			break
		}
		for i, tr := range page {
			assert(t, i == 0 || !tr.Time.After(page[i-1].Time), "page not newest first")
			seen = append(seen, tr.TraceID)
		}
		to = page[len(page)-1].Time.Add(-time.Nanosecond)
	}
	return seen
}

func walkTracePagesNewer(t *testing.T, s *Store, base time.Time, total, size int) []string {
	var seen []string
	for from := base.Add(-time.Second); len(seen) < total+1; {
		page := must(s.Traces(TraceQuery{From: from, OldestFirst: true}, size))(t)
		if len(page) == 0 {
			break
		}
		for _, tr := range page {
			seen = append(seen, tr.TraceID)
		}
		from = page[0].Time.Add(time.Nanosecond)
	}
	return seen
}

func walkLogPagesOlder(t *testing.T, s *Store, total, size int) []string {
	var seen []string
	for to := (time.Time{}); len(seen) < total+1; {
		page := must(s.Logs(LogQuery{To: to, MinLevel: -100}, size))(t)
		if len(page) == 0 {
			break
		}
		for _, e := range page {
			msg, _ := stringField(e.Line, `"msg":`)
			seen = append(seen, msg)
		}
		to = page[len(page)-1].Time.Add(-time.Nanosecond)
	}
	return seen
}

func TestPagingListsOutOfOrderRowsOnce(t *testing.T) {
	dir, base := t.TempDir(), time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)
	const total = 60
	order := make([]int, total)
	for i := range order {
		order[i] = i
	}
	for n, i := 0, 4; i+2 < total; n, i = n+1, i+6 {
		if n%2 == 0 {
			order[i], order[i+1], order[i+2] = order[i+2], order[i], order[i+1]
		} else {
			order[i], order[i+1], order[i+2] = order[i+1], order[i+2], order[i]
		}
	}
	var traces, logs []byte
	for _, i := range order {
		at, id := base.Add(time.Duration(i)*time.Second), fmt.Sprintf("%032x", i)
		traces = AppendTrace(traces, Trace{Time: at, TraceID: id, Route: "GET /a", Status: 200, Dur: time.Millisecond,
			Spans: []Span{{SpanID: "s", Name: "x", Dur: time.Millisecond}}})
		logs = append(append(logs, logLine(at, id)...), '\n')
	}
	mustWriteFile(t, filepath.Join(dir, FileName(KindTraces, base)), traces)
	mustWriteFile(t, filepath.Join(dir, FileName(KindLogs, base)), logs)
	s := mustOpen(t, dir)
	for _, size := range []int{6, 5, 1} {
		checkSeenOnce(t, "traces, walking older", total, walkTracePagesOlder(t, s, total, size))
		checkSeenOnce(t, "traces, walking newer", total, walkTracePagesNewer(t, s, base, total, size))
		checkSeenOnce(t, "logs, walking older", total, walkLogPagesOlder(t, s, total, size))
	}
}

func TestStrayCallCountsTowardNoAlert(t *testing.T) {
	c := mustCollector(t, Config{SampleRate: 1}, nil)
	a := mustAlerts(t, AlertRule{Name: "fails", Kind: AlertFailed, AtLeast: 1}, AlertRule{Name: "slow", Kind: AlertSlow, AtLeast: 1})
	c.WatchAlerts(a)
	c.SpanEnded(SpanEnd{TraceID: strings.Repeat("e", 32), Start: day0, Root: true, Stray: true, Error: true,
		Span: Span{SpanID: "01", Name: "SELECT version()", Dur: time.Minute}})
	assert(t, len(a.Check(day0.Add(time.Minute))) == 0, "stray call fired alert")
}

func TestLoggedErrorsAreHeldToTheBufferCap(t *testing.T) {
	c := mustCollector(t, Config{MaxMemoryBytes: 64 << 10}, nil)
	for i := range 2000 {
		c.NoteError(fmt.Sprintf("%032x", i), strings.Repeat("e", 150), "")
		assert(t, c.Stats().BufferedBytes <= 64<<10, "buffer over 64 KiB at %d", i+1)
	}
	assert(t, c.Stats().Dropped > 0, "nothing dropped: %+v", c.Stats())
}

func TestSpanIsCutToItsLimits(t *testing.T) {
	var got Trace
	c := mustCollector(t, Config{SampleRate: 1}, func(tr Trace) error { got = tr; return nil })
	attrs := make([]Attr, maxAttrsPerSpan+8)
	for i := range attrs {
		attrs[i] = Attr{Key: fmt.Sprintf("k%d", i), Value: "v"}
	}
	c.SpanEnded(SpanEnd{TraceID: strings.Repeat("f", 32), Start: day0, Root: true,
		Span: Span{SpanID: "01", Name: strings.Repeat("n", 3*maxSpanName), Attrs: attrs}})
	assert(t, len(got.Spans) == 1 && len(got.Spans[0].Attrs) == maxAttrsPerSpan && len(got.Spans[0].Name) == maxSpanName, "span not cut")
}

func TestSinkRunsOutsideTheLock(t *testing.T) {
	var c *Collector
	c = mustCollector(t, Config{SampleRate: 1}, func(Trace) error { _ = c.Stats(); return nil })
	done := make(chan struct{})
	go func() {
		c.SpanEnded(SpanEnd{TraceID: strings.Repeat("d", 32), Start: day0, Root: true, Span: Span{SpanID: "01", Name: "root"}})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("SpanEnded deadlocked on sink calling Stats")
	}
}

func TestIssueAttributionNormalizesLongMetadataAndBoundsChildErr(t *testing.T) {
	var emitted Trace
	c := mustCollector(t, Config{SampleRate: 1, MaxMemoryBytes: 64 << 10}, func(tr Trace) error { emitted = tr; return nil })
	var gotIssueID string
	c.WatchIssues(func(_ time.Time, _, _, issueID string) { gotIssueID = issueID })
	tid1 := strings.Repeat("a", 32)
	childEnd := SpanEnd{TraceID: tid1, Start: day0, Error: true, Err: strings.Repeat("z", 2048),
		Span: Span{SpanID: "02", ParentID: "01", Name: "child", Dur: time.Millisecond}}
	c.SpanEnded(childEnd)
	assert(t, c.Stats().BufferedBytes == spanCost(trimSpan(childEnd))+int64(maxErrLen), "buffered=%d", c.Stats().BufferedBytes)
	c.SpanEnded(SpanEnd{TraceID: tid1, Start: day0, Root: true, Route: "GET /child", Status: 500, Error: true,
		Span: Span{SpanID: "01", Name: "GET /child", Dur: 2 * time.Millisecond}})
	assert(t, c.Stats().BufferedBytes == 0 && len(emitted.Err) == maxErrLen, "buffered=%d errLen=%d", c.Stats().BufferedBytes, len(emitted.Err))
	for i, tc := range []struct{ name, route, err string }{
		{"long-route", "GET /" + strings.Repeat("r", maxRouteLen+20), "short_err"},
		{"long-err", "GET /short", strings.Repeat("e", maxErrLen+20)},
	} {
		gotIssueID = ""
		c.SpanEnded(SpanEnd{TraceID: fmt.Sprintf("%032x", i+2), Start: day0, Root: true, Route: tc.route, Status: 500, Error: true, Err: tc.err,
			Span: Span{SpanID: "01", Name: tc.route, Dur: time.Millisecond}})
		sum, ok := summary(AppendTrace(nil, emitted))
		assert(t, ok && gotIssueID == IssueID(sum), "%s: ok=%v got=%q want=%q", tc.name, ok, gotIssueID, IssueID(sum))
	}
}

func TestWindowedReadKeepsLinesNearItsEdge(t *testing.T) {
	dir, lines := t.TempDir(), make([][]byte, 2000)
	for i := range lines {
		lines[i] = logLine(day0.Add(time.Duration(i)*10*time.Millisecond), fmt.Sprintf("n%04d", i))
	}
	writeKindDay(t, dir, KindLogs, day0, lines)
	assert(t, len(must(mustOpen(t, dir).Logs(LogQuery{From: day0.Add(960 * 10 * time.Millisecond), MinLevel: slog.LevelDebug}, 1<<20))(t)) == 1040, "want 1040 lines")
}

func TestResumedSearchMovesOn(t *testing.T) {
	dir, lines := t.TempDir(), make([][]byte, 6000)
	for i := range lines {
		lines[i] = logLine(day0.Add(time.Duration(i)*time.Millisecond), "quiet")
	}
	writeKindDay(t, dir, KindLogs, day0, lines)
	s, q := mustOpen(t, dir), LogQuery{Text: "absent"}
	_, first, err := s.LogsWithin(q, 10, time.Nanosecond)
	assert(t, err == nil && !first.IsZero(), "first search did not stop: %v, %v", first, err)
	q.To = first
	_, second, err := s.LogsWithin(q, 10, time.Nanosecond)
	assert(t, err == nil && !second.IsZero() && second.Before(first.Add(-time.Duration(budgetEvery-1)*time.Millisecond)), "resumed at %v stopped at %v (%v)", first, second, err)
}

func TestParseTraceSortsAttributesByKey(t *testing.T) {
	var attrs []Attr
	for _, k := range []string{"m", "c", "x", "a", "q", "e", "z", "b", "k", "h"} {
		attrs = append(attrs, Attr{Key: k, Value: k})
	}
	tr := must(ParseTrace(AppendTrace(nil, Trace{Time: day0, TraceID: strings.Repeat("a", 32), Spans: []Span{{SpanID: "01", Attrs: attrs}}})))(t)
	keys := make([]string, len(tr.Spans[0].Attrs))
	for i, a := range tr.Spans[0].Attrs {
		keys[i] = a.Key
	}
	assert(t, slices.IsSorted(keys) && len(keys) == len(attrs), "attributes = %v", keys)
}

func TestIndexBlockOutOfRangeIsPassedOver(t *testing.T) {
	dir := t.TempDir()
	dayOfLines(t, dir, day0, 50)
	mustSeal(t, dir, KindTraces, day0)
	path := filepath.Join(dir, dayBase(KindTraces, day0)+extIndex)
	b, idx := must(os.ReadFile(path))(t), must(readIndexBytes(t, path))(t)
	for i := range idx.ids {
		binary.LittleEndian.PutUint32(b[idx.idsOff+int64(i)*idRecSize+8:], 9999)
	}
	binary.LittleEndian.PutUint32(b[len(b)-4:], crc32.ChecksumIEEE(b[:len(b)-4]))
	mustWriteFile(t, path, b)
	_, ok, err := mustOpen(t, dir).TraceByID(fmt.Sprintf("%016x%016x", 7*7919+1, 7))
	assert(t, !ok && err == nil, "out-of-range block: ok=%v err=%v", ok, err)
}

func TestSearchFindsAWordSlogLeftUnescaped(t *testing.T) {
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("café <b> & co")
	assert(t, wordMatcher("café <b>")(buf.Bytes()) && wordMatcher(`"café <b> &"`)(buf.Bytes()), "no match in %s", buf.Bytes())
}

func TestBackwardReadSkipsAnOverlongLine(t *testing.T) {
	dir := t.TempDir()
	long := []byte(`{"time":"` + day0.Add(time.Second).Format(time.RFC3339Nano) + `","level":"INFO","msg":"` + strings.Repeat("x", maxLine+maxLine/2) + `"}`)
	writeKindDay(t, dir, KindLogs, day0, [][]byte{logLine(day0, "before"), long, logLine(day0.Add(2*time.Second), "after")})
	got := must(mustOpen(t, dir).TailLogs(10, slog.LevelDebug))(t)
	assert(t, len(got) == 2 && bytes.Contains(got[0].Line, []byte("before")) && bytes.Contains(got[1].Line, []byte("after")), "tail = %d lines", len(got))
}

func TestIssueExampleIsTheLatestFailure(t *testing.T) {
	dir := t.TempDir()
	newer := Trace{Time: day0.Add(time.Second), TraceID: strings.Repeat("b", 32), Route: "GET /a", Status: 500, Error: true, Err: "timeout after 2s"}
	older := Trace{Time: day0, TraceID: strings.Repeat("a", 32), Route: "GET /a", Status: 500, Error: true, Err: "timeout after 1s"}
	writeKindDay(t, dir, KindTraces, day0, [][]byte{bytes.TrimSuffix(AppendTrace(nil, newer), []byte{'\n'}), bytes.TrimSuffix(AppendTrace(nil, older), []byte{'\n'})})
	issues, _, err := mustOpen(t, dir).Issues(time.Time{}, time.Time{}, 10)
	assert(t, err == nil && len(issues) == 1, "%d issues, %v", len(issues), err)
	is := issues[0]
	assert(t, is.LastTraceID == newer.TraceID && is.Example == newer.Err && is.Last.Equal(newer.Time) && is.First.Equal(older.Time) && is.Count == 2, "issue %+v", is)
}

func TestStatsBoundRoutesInAWindow(t *testing.T) {
	dir, lines := t.TempDir(), make([][]byte, maxStatsRoutes+50)
	for i := range lines {
		at := day0.Add(time.Duration(i/maxStatRoutes) * time.Minute)
		lines[i] = bytes.TrimSuffix(appendStat(nil, at, fmt.Sprintf("GET /r%d", i), false, &statCell{n: 1, h: [statBuckets]int64{1}}), []byte{'\n'})
	}
	writeKindDay(t, dir, KindStats, day0, lines)
	got := must(mustOpen(t, dir).Stats(StatsQuery{From: day0, To: day0.Add(time.Hour), Step: time.Hour}))(t)
	assert(t, len(got.Routes) == maxStatsRoutes+1 && got.Total.N == maxStatsRoutes+50, "routes=%d total=%d", len(got.Routes), got.Total.N)
	for _, r := range got.Routes {
		assert(t, r.Route != OtherRoute || r.N == 50, "%s holds %d, want 50", OtherRoute, r.N)
	}
}

func TestStatsBucketCountStopsGrowing(t *testing.T) {
	dir := t.TempDir()
	writeKindDay(t, dir, KindStats, day0, [][]byte{[]byte(`{"time":"` + day0.Format(time.RFC3339) + `","route":"GET /a","n":1,"failed":0,"slow":0,"sum_us":1,"h":[0,0,0,99999999999999999999]}`)})
	got := must(mustOpen(t, dir).Stats(StatsQuery{From: day0, To: day0.Add(time.Hour), Step: time.Hour}))(t)
	assert(t, got.Total.P50 > statBounds[2] && got.Total.P50 <= statBounds[3], "p50=%v", got.Total.P50)
}

func TestRollupCountsANegativeDurationAsNone(t *testing.T) {
	r, dir := NewRollup(), t.TempDir()
	r.Observe(day0, "GET /a", -5*time.Second, false, false)
	mustWriteFile(t, filepath.Join(dir, FileName(KindStats, day0)), r.Take(day0.Add(time.Hour), true))
	got := must(mustOpen(t, dir).Stats(StatsQuery{From: day0, To: day0.Add(time.Hour), Step: time.Hour}))(t)
	assert(t, got.Total.N == 1 && got.Total.Mean == 0, "total %+v", got.Total)
}

func TestTimeProbeTakesNoFragmentForALine(t *testing.T) {
	first := `{"time":"2026-11-10T00:00:00Z","msg":"a","x":`
	file := first + `{"time":"2026-11-10T09:00:00Z"}}` + "\n" + `{"time":"2026-11-10T01:00:00Z","msg":"b"}` + "\n"
	start, at, ok, err := firstTimedLine(strings.NewReader(file), int64(len(first)), int64(len(file)))
	assert(t, err == nil && ok && start == int64(strings.Index(file, "\n")+1) && at.Hour() == 1, "probe %d %v (%v, %v)", start, at, ok, err)
}

func TestWriterRefusesAPlantedSymlink(t *testing.T) {
	dir, outside := t.TempDir(), filepath.Join(t.TempDir(), "target")
	mustWriteFile(t, outside, nil)
	if err := os.Symlink(outside, filepath.Join(dir, FileName(KindLogs, day0))); err != nil {
		t.Skip(err)
	}
	w := mustWriter(t, Config{Dir: dir}, func() time.Time { return day0 }, false)
	assert(t, w.WriteLog(logLine(day0, "escape")) != nil, "write through symlink succeeded")
	b, _ := os.ReadFile(outside)
	assert(t, len(b) == 0, "outside holds %q", b)
}

func TestSearchFindsWhatTheScreenShows(t *testing.T) {
	line := []byte(`{"time":"2026-11-14T01:00:00Z","level":"INFO","msg":"http.request","method":"GET","path":"/search","status":200,"dur_ms":52,"note":"Mailbox busy, say \"later\""}`)
	for text, want := range map[string]bool{
		"": true, "GET /search → 200": true, "get /SEARCH": true, "dur_ms=52": true, "dur_ms=53": false,
		"GET /orders": false, "busy mailbox": true, `"busy mailbox"`: false, `"mailbox BUSY"`: true,
		`say "later"`: true, `"`: true, "status": true, "   ": true, "ünï": false, "search\x00": false,
	} {
		expect(t, wordMatcher(text)(line) == want, "wordMatcher(%q) != %v", text, want)
	}
	has := wordMatcher("mailbox")
	expect(t, has(line) && !has([]byte(`{"msg":"x"}`)), "scratch buffer leaked match")
}

func TestLogsSkipPathsStopAtAPathSegment(t *testing.T) {
	dir := t.TempDir()
	w := must(NewWriter(Config{Dir: dir}))(t)
	at := time.Now().UTC().Truncate(time.Second)
	for i, path := range []string{"/healthz", "/healthz/db", "/healthz2", "/assets/app.js", "/assets", "/assets2/app.js"} {
		noErr(t, w.WriteLog([]byte(`{"time":"`+at.Add(time.Duration(i)*time.Millisecond).Format(time.RFC3339Nano)+`","level":"INFO","msg":"http.request","path":"`+path+`"}`)))
	}
	noErr(t, w.Close())
	got := must(mustOpen(t, dir).Logs(LogQuery{MinLevel: slog.LevelDebug, SkipPaths: []string{"/healthz", "/assets/"}}, 100))(t)
	paths := make([]string, len(got))
	for i, e := range got {
		var line struct{ Path string }
		noErr(t, json.Unmarshal(e.Line, &line))
		paths[i] = line.Path
	}
	slices.Sort(paths)
	want := []string{"/assets", "/assets2/app.js", "/healthz2"}
	assert(t, slices.Equal(paths, want), "paths = %v, want %v", paths, want)
}

func TestTraceSummaryStaysInsideItsHead(t *testing.T) {
	for name, fill := range map[string]string{
		"control": "\x01", "quote": `"`, "backslash": `\`, "separator": " ", "wide": "日", "del": "\x7f", "bad utf-8": "\xff", "plain": "a",
	} {
		long := strings.Repeat(fill, 400)
		line := AppendTrace(nil, Trace{Time: time.Unix(1700000000, 0), TraceID: strings.Repeat("a", 32),
			Route: "GET /" + long, Path: "/" + long, Err: "boom " + long,
			Status: 500, Dur: 2 * time.Second, Error: true, FailedSteps: 3,
			Spans: []Span{{SpanID: "s", Name: "x", Dur: time.Second, Error: true}}})
		expect(t, utf8.Valid(line) && !bytes.ContainsAny(line[:len(line)-1], "\x00\x01\x7f\n"), "%s: bad UTF-8", name)
		at := bytes.Index(line, []byte(`,"spans":[`))
		expect(t, at >= 0 && at < traceHead, "%s: summary ends at %d >= %d", name, at, traceHead)
		sum, ok := summary(line)
		expect(t, ok && sum.Status == 500 && sum.Error && sum.Dur == 2*time.Second && sum.FailedSteps == 3 && strings.HasPrefix(sum.Err, "boom"), "%s: summary %+v", name, sum)
		full, err := ParseTrace(line)
		expect(t, err == nil && full.Status == 500, "%s: parse err=%v", name, err)
	}
}

func TestSummaryText(t *testing.T) {
	for _, c := range []struct {
		in    string
		limit int
		want  string
	}{
		{"GET /orders/{id}", 256, "GET /orders/{id}"}, {"abcdef", 4, "abcd"}, {"日本語", 7, "日本"},
		{`a"b"c`, 5, `a"b`}, {`\\\`, 4, `\\`}, {"a\x00b\tc\nd\x7fe", 10, "abcde"},
		{"a\xffb", 10, "ab"}, {"x y", 6, "x"}, {"x y", 8, "x y"}, {"", 10, ""}, {"abc", 0, ""},
	} {
		expect(t, summaryText(c.in, c.limit) == c.want, "summaryText(%q, %d) = %q, want %q", c.in, c.limit, summaryText(c.in, c.limit), c.want)
	}
}

func daysLeft(t *testing.T, sizes ...int64) int {
	t.Helper()
	dir, now := t.TempDir(), time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	for i, size := range sizes {
		name := filepath.Join(dir, "logs-"+now.AddDate(0, 0, i-len(sizes)).Format("20060102")+".jsonl")
		mustWriteFile(t, name, nil)
		noErr(t, os.Truncate(name, size))
	}
	mustWriter(t, Config{Dir: dir}, func() time.Time { return now }, false)
	return len(must(filepath.Glob(filepath.Join(dir, "logs-*")))(t))
}

func TestDefaultRetentionIs14Days(t *testing.T) {
	expect(t, daysLeft(t, make([]int64, 20)...) == 14, "want 14 past days kept")
}

func TestDefaultDiskCapIs5GiB(t *testing.T) {
	expect(t, daysLeft(t, 1<<30, 4<<30) == 2, "want 2 days for 5 GiB")
	expect(t, daysLeft(t, 1<<30, 4<<30+1) == 1, "want 1 day for 5 GiB+1")
}

func TestDefaultSampleRateIs5Percent(t *testing.T) {
	c := mustCollector(t, Config{}, nil)
	for i := range uint64(10_000) {
		c.SpanEnded(SpanEnd{TraceID: fmt.Sprintf("%016x%016x", (2*i+1)*(math.MaxUint64/20_000), i), Start: time.Now(), Root: true, Span: Span{SpanID: "01", Name: "GET /", Dur: time.Millisecond}})
	}
	expect(t, c.Stats().Kept == 500, "kept = %d, want 500", c.Stats().Kept)
}

func TestDefaultMemoryCapIs32MiB(t *testing.T) {
	c := mustCollector(t, Config{}, nil)
	var most int64
	for i := 0; c.Stats().Dropped == 0 && i < 1_000_000; i++ {
		c.NoteError(fmt.Sprintf("%032x", i), strings.Repeat("e", 150), "")
		most = max(most, c.Stats().BufferedBytes)
	}
	expect(t, most <= 32<<20 && most >= 32<<20-1024, "peak buffered = %d, want ~32 MiB", most)
}
