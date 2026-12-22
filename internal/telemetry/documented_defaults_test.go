package telemetry

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The numbers in this file are telemetry.md's, written out.

// daysLeft opens the default writer on a directory with one log file for
// each size, the last of them yesterday's, and answers how many it kept.
func daysLeft(t *testing.T, sizes ...int64) int {
	t.Helper()
	dir, now := t.TempDir(), time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	for i, size := range sizes {
		name := filepath.Join(dir, "logs-"+now.AddDate(0, 0, i-len(sizes)).Format("20060102")+".jsonl")
		if err := os.WriteFile(name, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(name, size); err != nil { // a hole: it takes no disk
			t.Fatal(err)
		}
	}
	w, err := newWriter(Config{Dir: dir}, func() time.Time { return now }, false)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	files, err := filepath.Glob(filepath.Join(dir, "logs-*"))
	if err != nil {
		t.Fatal(err)
	}
	return len(files)
}

func TestDefaultRetentionIs14Days(t *testing.T) {
	if got := daysLeft(t, make([]int64, 20)...); got != 14 {
		t.Errorf("%d of 20 past days kept, want 14", got)
	}
}

func TestDefaultDiskCapIs5GiB(t *testing.T) {
	if got := daysLeft(t, 1<<30, 4<<30); got != 2 {
		t.Errorf("%d days kept of two that take 5 GiB, want both", got)
	}
	if got := daysLeft(t, 1<<30, 4<<30+1); got != 1 {
		t.Errorf("%d days kept of two that take 5 GiB and a byte, want the later one", got)
	}
}

func TestDefaultSampleRateIs5Percent(t *testing.T) {
	c, err := NewCollector(Config{Dir: "unused"}, func(Trace) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	for i := range uint64(10_000) { // ids spread evenly over the range
		id := fmt.Sprintf("%016x%016x", (2*i+1)*(math.MaxUint64/20_000), i)
		c.SpanEnded(SpanEnd{TraceID: id, Start: time.Now(), Root: true, Span: Span{SpanID: "01", Name: "GET /", Dur: time.Millisecond}})
	}
	if got := c.Stats().Kept; got != 500 {
		t.Errorf("%d of 10,000 ordinary traces kept, want 500", got)
	}
}

func TestDefaultMemoryCapIs32MiB(t *testing.T) {
	c, err := NewCollector(Config{Dir: "unused"}, func(Trace) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	most := int64(0)
	for i := 0; c.Stats().Dropped == 0 && i < 1_000_000; i++ {
		c.NoteError(fmt.Sprintf("%032x", i), strings.Repeat("e", 150), "")
		most = max(most, c.Stats().BufferedBytes)
	}
	if most > 32<<20 || most < 32<<20-1024 {
		t.Errorf("unfinished traces took up to %d bytes before one was dropped, want 32 MiB", most)
	}
}
