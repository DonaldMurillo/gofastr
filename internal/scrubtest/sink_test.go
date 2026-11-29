package scrubtest

import (
	"log/slog"
	"testing"
)

func TestSinkKeepsValuesVerbatim(t *testing.T) {
	var sink Sink
	InstallDefault(t, &sink)
	slog.Info("m", "panic", "a\x1b[31mb\nc")
	if got := sink.Get("panic"); got != "a\x1b[31mb\nc" {
		t.Fatalf("Get = %q, want the raw value", got)
	}
	sink.Reset()
	if got := sink.Attrs(); len(got) != 0 {
		t.Fatalf("Attrs after Reset = %v", got)
	}
}
