package telemetry

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestStrayCallCountsTowardNoAlert(t *testing.T) {
	c, err := NewCollector(Config{Dir: "unused", SampleRate: 1}, func(Trace) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewAlerts([]AlertRule{{Name: "fails", Kind: AlertFailed, AtLeast: 1}, {Name: "slow", Kind: AlertSlow, AtLeast: 1}})
	if err != nil {
		t.Fatal(err)
	}
	c.WatchAlerts(a)
	c.SpanEnded(SpanEnd{TraceID: strings.Repeat("e", 32), Start: day0, Root: true, Stray: true, Error: true,
		Span: Span{SpanID: "01", Name: "SELECT version()", Dur: time.Minute}})
	if ev := a.Check(day0.Add(time.Minute)); len(ev) != 0 {
		t.Fatalf("a failed, slow lone call fired %v", ev)
	}
}

func TestLoggedErrorsAreHeldToTheBufferCap(t *testing.T) {
	c, err := NewCollector(Config{Dir: "unused", MaxMemoryBytes: 64 << 10}, func(Trace) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2000 {
		c.NoteError(fmt.Sprintf("%032x", i), strings.Repeat("e", 150), "")
		if held := c.Stats().BufferedBytes; held > 64<<10 {
			t.Fatalf("after %d logged errors the buffer holds %d bytes, over the 64 KiB cap", i+1, held)
		}
	}
	if st := c.Stats(); st.Dropped == 0 {
		t.Fatalf("nothing was dropped: %+v", st)
	}
}

func TestSpanIsCutToItsLimits(t *testing.T) {
	var got Trace
	c, err := NewCollector(Config{Dir: "unused", SampleRate: 1}, func(tr Trace) error { got = tr; return nil })
	if err != nil {
		t.Fatal(err)
	}
	attrs := make([]Attr, maxAttrsPerSpan+8)
	for i := range attrs {
		attrs[i] = Attr{Key: fmt.Sprintf("k%d", i), Value: "v"}
	}
	c.SpanEnded(SpanEnd{TraceID: strings.Repeat("f", 32), Start: day0, Root: true,
		Span: Span{SpanID: "01", Name: strings.Repeat("n", 3*maxSpanName), Attrs: attrs}})
	if len(got.Spans) != 1 || len(got.Spans[0].Attrs) != maxAttrsPerSpan || len(got.Spans[0].Name) != maxSpanName {
		t.Fatalf("span kept with %d attributes and a %d-byte name", len(got.Spans[0].Attrs), len(got.Spans[0].Name))
	}
}

func TestSinkRunsOutsideTheLock(t *testing.T) {
	var c *Collector
	c, err := NewCollector(Config{Dir: "unused", SampleRate: 1}, func(Trace) error { _ = c.Stats(); return nil })
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		c.SpanEnded(SpanEnd{TraceID: strings.Repeat("d", 32), Start: day0, Root: true, Span: Span{SpanID: "01", Name: "root"}})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("SpanEnded is still waiting on a sink that read the collector's stats")
	}
}

func TestIssueAttributionNormalizesLongMetadataAndBoundsChildErr(t *testing.T) {
	var emitted Trace
	c, err := NewCollector(Config{Dir: "unused", SampleRate: 1, MaxMemoryBytes: 64 << 10}, func(tr Trace) error {
		emitted = tr
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var gotIssueID string
	c.WatchIssues(func(_ time.Time, _, _, issueID string) { gotIssueID = issueID })

	tid := strings.Repeat("a", 32)
	longErr := strings.Repeat("z", maxErrLen+50)
	c.SpanEnded(SpanEnd{
		TraceID: tid, Start: day0, Error: true, Err: longErr,
		Span: Span{SpanID: "02", ParentID: "01", Name: "child", Dur: time.Millisecond},
	})
	if held := c.Stats().BufferedBytes; held == 0 || held > int64(maxErrLen)+1024 {
		t.Fatalf("buffered bytes = %d, expected bounded child err cost", held)
	}
	c.SpanEnded(SpanEnd{
		TraceID: tid, Start: day0, Root: true, Route: "GET /long", Status: 500, Error: true, Err: longErr,
		Span: Span{SpanID: "01", Name: "GET /long", Dur: 2 * time.Millisecond},
	})
	if held := c.Stats().BufferedBytes; held != 0 {
		t.Fatalf("buffered bytes after root extract = %d, want 0", held)
	}
	line := AppendTrace(nil, emitted)
	sum, ok := summary(line)
	if !ok {
		t.Fatal("failed to parse persisted trace summary")
	}
	wantID := IssueID(sum)
	if gotIssueID != wantID {
		t.Fatalf("onIssue ID = %q, persisted IssueID = %q", gotIssueID, wantID)
	}
}
