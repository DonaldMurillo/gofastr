package tracing

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestRecorderCapturesSpanTree(t *testing.T) {
	r := NewRecorder(t.TempDir(), ids.NewSessionID())
	root := r.Start(SpanID{}, "turn", map[string]any{"turn": 1})
	for _, s := range []struct {
		name  string
		attrs map[string]any
	}{{"request-middleware-chain", nil}, {"provider.chat", map[string]any{"model": "fake"}}} {
		sp := r.Start(root, s.name, s.attrs)
		time.Sleep(5 * time.Millisecond)
		r.End(sp, "ok", map[string]any{"done": true})
	}
	r.End(root, "ok", nil)
	path, err := r.Done()
	must(t, err)
	data, err := os.ReadFile(path)
	must(t, err)
	var tr Trace
	if err := json.Unmarshal(data, &tr); err != nil || len(tr.Spans) != 3 {
		t.Fatalf("trace err=%v spans=%d", err, len(tr.Spans))
	}
	children := 0
	for _, s := range tr.Spans {
		if s.DurationNS <= 0 {
			t.Errorf("span %q duration = %d", s.Name, s.DurationNS)
		}
		if s.ParentID != "" {
			children++
		}
	}
	if children != 2 {
		t.Errorf("children = %d, want 2", children)
	}
}

func TestTraceContextHeader(t *testing.T) {
	if h, parts := TraceContextHeader(NewTraceID(), NewSpanID()), strings.Split(TraceContextHeader(NewTraceID(), NewSpanID()), "-"); len(parts) != 4 || parts[0] != "00" || len(parts[1]) != 32 || len(parts[2]) != 16 || parts[3] != "01" {
		t.Errorf("traceparent shape wrong: %q", h)
	}
}

func TestDoneWritesToSessionDir(t *testing.T) {
	dir, sess := t.TempDir(), ids.NewSessionID()
	r := NewRecorder(dir, sess)
	r.End(r.Start(SpanID{}, "turn", nil), "ok", nil)
	if path, err := r.Done(); err != nil || !strings.HasPrefix(path, filepath.Join(dir, string(sess))) {
		t.Errorf("path=%q err=%v", path, err)
	}
}

func TestDoneTightensAPreExistingTraceFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits")
	}
	dir, sess := t.TempDir(), ids.NewSessionID()
	r := NewRecorder(dir, sess)
	path := filepath.Join(dir, string(sess), r.TraceID().String()+".json")
	must(t, os.MkdirAll(filepath.Dir(path), 0o700))
	must(t, os.WriteFile(path, []byte("{}"), 0o644))
	must(t, os.Chmod(path, 0o644))
	_, err := r.Done()
	must(t, err)
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("trace file stat=%v err=%v, want mode 600", fi, err)
	}
}
