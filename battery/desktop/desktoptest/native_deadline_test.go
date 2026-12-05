package desktoptest

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/internal/outputtest"
)

func TestNativeReadinessDeadlineFails(t *testing.T) {
	harness := &NativeHarness{
		Battery: desktop.New(desktop.Config{ID: "test.native.deadline"}),
		Shell:   NewShell(),
		ready:   make(chan struct{}),
		runDone: make(chan struct{}),
	}
	message := outputtest.Stderr(t, harness.watchReady)
	if !harness.timedOut.Load() {
		t.Error("readiness deadline did not fail the native run")
	}
	if !strings.Contains(message, "page readiness") {
		t.Errorf("readiness deadline was silent: %q", message)
	}
}
