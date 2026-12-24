package log

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRingSinkAppendsUnderCap(t *testing.T) {
	r := NewRingSink(3)
	for i := byte('A'); i <= byte('C'); i++ {
		if err := r.Write([]byte{i}); err != nil {
			t.Fatal(err)
		}
	}
	got := r.Snapshot()
	if len(got) != 3 {
		t.Fatalf("len = %d, want 3", len(got))
	}
	for i, want := range []byte{'A', 'B', 'C'} {
		if got[i][0] != want {
			t.Errorf("got[%d]=%q want %q", i, got[i], want)
		}
	}
}

func TestRingSinkWrapsAtCap(t *testing.T) {
	r := NewRingSink(3)
	for i := byte('A'); i <= byte('E'); i++ {
		_ = r.Write([]byte{i})
	}
	got := r.Snapshot()
	if len(got) != 3 {
		t.Fatalf("len = %d, want 3 (oldest dropped on wrap)", len(got))
	}
	// After A,B,C,D,E with cap=3, we should see C,D,E.
	for i, want := range []byte{'C', 'D', 'E'} {
		if got[i][0] != want {
			t.Errorf("got[%d]=%q want %q (chronological after wrap)", i, got[i], want)
		}
	}
}

func TestRingSinkWriteAfterClose(t *testing.T) {
	r := NewRingSink(2)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r.Write([]byte("x")); err != ErrSinkClosed {
		t.Fatalf("Write after Close = %v, want ErrSinkClosed", err)
	}
	if err := r.Close(); err != nil {
		t.Fatal("Close not idempotent")
	}
}

func TestRingSinkSnapshotDecoded(t *testing.T) {
	r := NewRingSink(4)
	_ = r.Write([]byte(`{"msg":"a","level":"INFO"}`))
	_ = r.Write([]byte(`{"msg":"b","level":"ERROR"}`))
	_ = r.Write([]byte(`not json`))
	_ = r.Write([]byte(`{"msg":"c","level":"INFO"}`))

	got := r.SnapshotDecoded()
	if len(got) != 3 {
		t.Fatalf("len = %d, want 3 (non-JSON entry skipped)", len(got))
	}
	if got[0]["msg"] != "a" || got[2]["msg"] != "c" {
		t.Errorf("decoded entries out of order: %v", got)
	}
}

// TestLogToolsKeepBigIntegers pins that log_recent and the historical
// file tail hand back a logged integer past 2^53 with its digits: both
// decoded entries through json.Unmarshal into map[string]any, which
// rounded 9007199254740993 to 9007199254740992.
func TestLogToolsKeepBigIntegers(t *testing.T) {
	_, p := newLogMCPApp(t)
	p.logger.Info("big.entry", "user_id", int64(9007199254740993))
	res, err := p.toolRecent(context.Background(), map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"user_id":9007199254740993`) {
		t.Errorf("log_recent = %s, want user_id 9007199254740993", b)
	}

	path := filepath.Join(t.TempDir(), "app.log")
	line := `{"msg":"big.entry","user_id":9007199254740993,"status":200}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, _, err := tailFile(t.Context(), path, 10, 1<<20, keepAll)
	if err != nil || len(entries) != 1 {
		t.Fatalf("tailFile = %v, %v", entries, err)
	}
	if b, _ := json.Marshal(entries[0]); !strings.Contains(string(b), `"user_id":9007199254740993`) {
		t.Errorf("tailed entry = %s, want user_id 9007199254740993", b)
	}
	if s := entries[0]["status"]; s != float64(200) {
		t.Errorf("ordinary number decodes as %T %v, want float64 200", s, s)
	}
}

func TestDecodedEntryKeepsTheRecordsOwnFields(t *testing.T) {
	for _, addSource := range []bool{false, true} {
		ring := NewRingSink(4)
		logger := slog.New(slog.NewJSONHandler(sinkWriter{ring}, &slog.HandlerOptions{AddSource: addSource}))
		logger.Info("booked", "time", "tomorrow", "level", 3, "msg", map[string]any{"a": 1}, "source", "phone", "room", "b")
		logger.WithGroup("order").Warn("late", "time", "noon")
		got := ring.SnapshotDecoded()
		if len(got) != 2 {
			t.Fatalf("AddSource %v: %d entries, want 2", addSource, len(got))
		}
		if _, err := time.Parse(time.RFC3339, fmt.Sprint(got[0]["time"])); err != nil || got[0]["level"] != "INFO" || got[0]["msg"] != "booked" {
			t.Errorf("AddSource %v: attributes replaced the record's own fields: %v", addSource, got[0])
		}
		source := "source"
		if addSource {
			source = "attr.source"
		}
		if got[0]["attr.time"] != "tomorrow" || fmt.Sprint(got[0]["attr.level"]) != "3" || got[0]["attr.msg"] == nil || got[0][source] != "phone" || got[0]["room"] != "b" {
			t.Errorf("AddSource %v: an attribute was lost: %v", addSource, got[0])
		}
		if _, renamed := got[1]["attr.time"]; renamed || got[1]["msg"] != "late" {
			t.Errorf("AddSource %v: a grouped attribute counts as the record's: %v", addSource, got[1])
		}
	}
}

func TestDecodedEntryLosesNoAttribute(t *testing.T) {
	const line = `{"time":"T","level":"INFO","msg":"same","msg":"same","level":9007199254740993,"attr.time":"explicit","time":"mine"}`
	got := decodeLogEntry([]byte(line))
	want := map[string]string{"time": "T", "level": "INFO", "msg": "same", "attr.msg": "same", "attr.level": "9007199254740993", "attr.time": "explicit", "attr.attr.time": "mine"}
	for name, value := range want {
		if fmt.Sprint(got[name]) != value {
			t.Errorf("%s = %v, want %s", name, got[name], value)
		}
	}
	if len(got) != len(want) {
		t.Errorf("decoded %v", got)
	}
	for _, line := range []string{`{"msg":"a",}`, `{"msg":"a"} {}`, `{"time":"T","msg":"cut`, `null`, `[]`, `"msg"`} {
		if got := decodeLogEntry([]byte(line)); got != nil {
			t.Errorf("%s decoded as %v", line, got)
		}
	}
	if got := decodeLogEntry([]byte(` { "time" : "T" , "time" : "mine" , "user" : 1 } `)); got["time"] != "T" || got["attr.time"] != "mine" || len(got) != 3 {
		t.Errorf("a line without msg decoded as %v", got)
	}
}

type sinkWriter struct{ sink Sink }

func (w sinkWriter) Write(p []byte) (int, error) { return len(p), w.sink.Write(p) }
