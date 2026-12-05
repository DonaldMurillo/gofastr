package outputtest

import (
	"os"
	"strings"
	"testing"
)

func TestCaptureReadsTheStreamAndRestoresIt(t *testing.T) {
	stdout, stderr := os.Stdout, os.Stderr
	if got := Stdout(t, func() { os.Stdout.WriteString("out") }); got != "out" {
		t.Fatalf("Stdout = %q, want %q", got, "out")
	}
	// More than a pipe buffer holds, so a capture that blocked on a reader
	// would hang here.
	big := strings.Repeat("x", 1<<20)
	if got := Stderr(t, func() { os.Stderr.WriteString(big) }); got != big {
		t.Fatalf("Stderr read %d bytes, want %d", len(got), len(big))
	}
	func() {
		defer func() { _ = recover() }()
		Stderr(t, func() { panic("boom") })
	}()
	if os.Stdout != stdout || os.Stderr != stderr {
		t.Fatal("a capture left a stream redirected")
	}
}
