package telemetry

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func writeKindDay(t *testing.T, dir, kind string, day time.Time, lines [][]byte) {
	t.Helper()
	var b []byte
	for _, l := range lines {
		b = append(append(b, l...), '\n')
	}
	if err := os.WriteFile(filepath.Join(dir, FileName(kind, day)), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestWindowedReadKeepsLinesNearItsEdge(t *testing.T) {
	dir := t.TempDir()
	var lines [][]byte
	for i := range 2000 {
		lines = append(lines, logLine(day0.Add(time.Duration(i)*10*time.Millisecond), fmt.Sprintf("n%04d", i)))
	}
	writeKindDay(t, dir, KindLogs, day0, lines)
	s := statsStore(t, dir)
	from := day0.Add(960 * 10 * time.Millisecond)
	got, err := s.Logs(LogQuery{From: from, MinLevel: slog.LevelDebug}, 1<<20)
	if err != nil || len(got) != 1040 {
		t.Fatalf("read %d lines from the window's edge (err %v), want 1040", len(got), err)
	}
}

func TestResumedSearchMovesOn(t *testing.T) {
	dir := t.TempDir()
	var lines [][]byte
	for i := range 6000 {
		lines = append(lines, logLine(day0.Add(time.Duration(i)*time.Millisecond), "quiet"))
	}
	writeKindDay(t, dir, KindLogs, day0, lines)
	s := statsStore(t, dir)
	q := LogQuery{Text: "absent"}
	_, first, err := s.LogsWithin(q, 10, time.Nanosecond)
	if err != nil || first.IsZero() {
		t.Fatalf("the first search did not stop: %v, %v", first, err)
	}
	q.To = first
	_, second, err := s.LogsWithin(q, 10, time.Nanosecond)
	if err != nil || second.IsZero() || !second.Before(first.Add(-time.Duration(budgetEvery-1)*time.Millisecond)) {
		t.Fatalf("resumed at %v, it stopped at %v: not a stride further on (%v)", first, second, err)
	}
}

func TestParseTraceSortsAttributesByKey(t *testing.T) {
	var attrs []Attr
	for _, k := range []string{"m", "c", "x", "a", "q", "e", "z", "b", "k", "h"} {
		attrs = append(attrs, Attr{Key: k, Value: k})
	}
	tr, err := ParseTrace(AppendTrace(nil, Trace{Time: day0, TraceID: strings.Repeat("a", 32), Spans: []Span{{SpanID: "01", Attrs: attrs}}}))
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, a := range tr.Spans[0].Attrs {
		keys = append(keys, a.Key)
	}
	if !slices.IsSorted(keys) || len(keys) != len(attrs) {
		t.Fatalf("attributes came back as %v", keys)
	}
}

func TestIndexBlockOutOfRangeIsPassedOver(t *testing.T) {
	dir := t.TempDir()
	dayOfLines(t, dir, day0, 50)
	if err := SealDay(dir, KindTraces, day0); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, dayBase(KindTraces, day0)+extIndex)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	idx, err := readIndexBytes(t, path)
	if err != nil {
		t.Fatal(err)
	}
	for i := range idx.ids {
		binary.LittleEndian.PutUint32(b[idx.idsOff+int64(i)*idRecSize+8:], 9999)
	}
	binary.LittleEndian.PutUint32(b[len(b)-4:], crc32.ChecksumIEEE(b[:len(b)-4]))
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	_, ok, err := statsStore(t, dir).TraceByID(fmt.Sprintf("%016x%016x", 7*7919+1, 7))
	if ok || err != nil {
		t.Fatalf("a lookup through a block that is not there: found %v, %v", ok, err)
	}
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

// slog writes < and & unescaped, so the needles must too.
func TestSearchFindsAWordSlogLeftUnescaped(t *testing.T) {
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("café <b> & co")
	if !wordMatcher("café <b>")(buf.Bytes()) || !wordMatcher(`"café <b> &"`)(buf.Bytes()) {
		t.Fatalf("no match in %s", buf.Bytes())
	}
}

func TestBackwardReadSkipsAnOverlongLine(t *testing.T) {
	dir := t.TempDir()
	long := []byte(`{"time":"` + day0.Add(time.Second).Format(time.RFC3339Nano) + `","level":"INFO","msg":"` + strings.Repeat("x", maxLine+maxLine/2) + `"}`)
	writeKindDay(t, dir, KindLogs, day0, [][]byte{logLine(day0, "before"), long, logLine(day0.Add(2*time.Second), "after")})
	got, err := statsStore(t, dir).TailLogs(10, slog.LevelDebug)
	if err != nil || len(got) != 2 || !bytes.Contains(got[0].Line, []byte("before")) || !bytes.Contains(got[1].Line, []byte("after")) {
		t.Fatalf("tail read %d lines (err %v), want the two around the long one", len(got), err)
	}
}

func TestIssueExampleIsTheLatestFailure(t *testing.T) {
	dir := t.TempDir()
	newer := Trace{Time: day0.Add(time.Second), TraceID: strings.Repeat("b", 32), Route: "GET /a", Status: 500, Error: true, Err: "timeout after 2s"}
	older := Trace{Time: day0, TraceID: strings.Repeat("a", 32), Route: "GET /a", Status: 500, Error: true, Err: "timeout after 1s"}
	writeKindDay(t, dir, KindTraces, day0, [][]byte{bytes.TrimSuffix(AppendTrace(nil, newer), []byte{'\n'}), bytes.TrimSuffix(AppendTrace(nil, older), []byte{'\n'})})
	issues, _, err := statsStore(t, dir).Issues(time.Time{}, time.Time{}, 10)
	if err != nil || len(issues) != 1 {
		t.Fatalf("%d issues, %v", len(issues), err)
	}
	if is := issues[0]; is.LastTraceID != newer.TraceID || is.Example != newer.Err || !is.Last.Equal(newer.Time) || !is.First.Equal(older.Time) || is.Count != 2 {
		t.Fatalf("issue %+v", is)
	}
}

func TestStatsBoundRoutesInAWindow(t *testing.T) {
	dir := t.TempDir()
	var lines [][]byte
	for i := range maxStatsRoutes + 50 {
		at := day0.Add(time.Duration(i/maxStatRoutes) * time.Minute)
		lines = append(lines, bytes.TrimSuffix(appendStat(nil, at, fmt.Sprintf("GET /r%d", i), false, &statCell{n: 1, h: [statBuckets]int64{1}}), []byte{'\n'}))
	}
	writeKindDay(t, dir, KindStats, day0, lines)
	got, err := statsStore(t, dir).Stats(StatsQuery{From: day0, To: day0.Add(time.Hour), Step: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Routes) != maxStatsRoutes+1 || got.Total.N != maxStatsRoutes+50 {
		t.Fatalf("%d routes, %d requests", len(got.Routes), got.Total.N)
	}
	for _, r := range got.Routes {
		if r.Route == OtherRoute && r.N != 50 {
			t.Fatalf("%s holds %d, want 50", OtherRoute, r.N)
		}
	}
}

func TestStatsBucketCountStopsGrowing(t *testing.T) {
	dir := t.TempDir()
	at := day0.Format(time.RFC3339)
	writeKindDay(t, dir, KindStats, day0, [][]byte{[]byte(`{"time":"` + at + `","route":"GET /a","n":1,"failed":0,"slow":0,"sum_us":1,"h":[0,0,0,99999999999999999999]}`)})
	got, err := statsStore(t, dir).Stats(StatsQuery{From: day0, To: day0.Add(time.Hour), Step: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if p := got.Total.P50; p <= statBounds[2] || p > statBounds[3] {
		t.Fatalf("p50 %v, want inside the bucket the count is in", p)
	}
}

func TestRollupCountsANegativeDurationAsNone(t *testing.T) {
	r := NewRollup()
	r.Observe(day0, "GET /a", -5*time.Second, false, false)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName(KindStats, day0)), r.Take(day0.Add(time.Hour), true), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := statsStore(t, dir).Stats(StatsQuery{From: day0, To: day0.Add(time.Hour), Step: time.Hour})
	if err != nil || got.Total.N != 1 || got.Total.Mean != 0 {
		t.Fatalf("total %+v, %v", got.Total, err)
	}
}

func TestTimeProbeTakesNoFragmentForALine(t *testing.T) {
	first := `{"time":"2026-11-10T00:00:00Z","msg":"a","x":`
	file := first + `{"time":"2026-11-10T09:00:00Z"}}` + "\n" + `{"time":"2026-11-10T01:00:00Z","msg":"b"}` + "\n"
	start, at, ok, err := firstTimedLine(strings.NewReader(file), int64(len(first)), int64(len(file)))
	if err != nil || !ok || start != int64(strings.Index(file, "\n")+1) || at.Hour() != 1 {
		t.Fatalf("probe from mid-line found a line at %d stamped %v (%v, %v)", start, at, ok, err)
	}
}

func TestWriterRefusesAPlantedSymlink(t *testing.T) {
	dir, outside := t.TempDir(), filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(outside, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, FileName(KindLogs, day0))); err != nil {
		t.Skip(err)
	}
	w, err := newWriter(Config{Dir: dir}, func() time.Time { return day0 }, false)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if err := w.WriteLog(logLine(day0, "escape")); err == nil {
		t.Fatal("a write through a symlink out of the directory succeeded")
	}
	if b, _ := os.ReadFile(outside); len(b) != 0 {
		t.Fatalf("the file outside the directory holds %q", b)
	}
}

