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

	// 1. Child span error is bounded to maxErrLen and charged exactly in BufferedBytes.
	tid1 := strings.Repeat("a", 32)
	hugeErr := strings.Repeat("z", 2048)
	childEnd := SpanEnd{
		TraceID: tid1, Start: day0, Error: true, Err: hugeErr,
		Span: Span{SpanID: "02", ParentID: "01", Name: "child", Dur: time.Millisecond},
	}
	c.SpanEnded(childEnd)
	wantHeld := spanCost(trimSpan(childEnd)) + int64(maxErrLen)
	if held := c.Stats().BufferedBytes; held != wantHeld {
		t.Fatalf("buffered bytes = %d, want exact %d (spanCost + maxErrLen)", held, wantHeld)
	}
	c.SpanEnded(SpanEnd{
		TraceID: tid1, Start: day0, Root: true, Route: "GET /child", Status: 500, Error: true,
		Span: Span{SpanID: "01", Name: "GET /child", Dur: 2 * time.Millisecond},
	})
	if held := c.Stats().BufferedBytes; held != 0 {
		t.Fatalf("buffered bytes after root extract = %d, want 0", held)
	}
	if len(emitted.Err) != maxErrLen {
		t.Fatalf("emitted child Err len = %d, want %d", len(emitted.Err), maxErrLen)
	}

	// 2. Root-only failed spans with over-limit Route and Err normalize identically to AppendTrace/Store.Issues.
	cases := []struct {
		name  string
		route string
		err   string
	}{
		{"long-route", "GET /" + strings.Repeat("r", maxRouteLen+20), "short_err"},
		{"long-err", "GET /short", strings.Repeat("e", maxErrLen+20)},
	}
	for i, tc := range cases {
		gotIssueID = ""
		c.SpanEnded(SpanEnd{
			TraceID: fmt.Sprintf("%032x", i+2), Start: day0, Root: true,
			Route: tc.route, Status: 500, Error: true, Err: tc.err,
			Span: Span{SpanID: "01", Name: tc.route, Dur: time.Millisecond},
		})
		sum, ok := summary(AppendTrace(nil, emitted))
		if !ok {
			t.Fatalf("%s: failed to parse persisted trace summary", tc.name)
		}
		if wantID := IssueID(sum); gotIssueID != wantID {
			t.Fatalf("%s: onIssue ID = %q, persisted IssueID = %q", tc.name, gotIssueID, wantID)
		}
	}
}
