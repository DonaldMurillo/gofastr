package chromedptest

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// TestSlowStartWithinStartTimeout: a Chrome that takes past chromedp's
// old 10s dial default to answer still starts inside the StartTimeout. A
// cold Chrome on a loaded runner once failed core-ui-runtime-hosts on main
// with "could not dial …: context deadline exceeded" inside a 90s
// StartTimeout. The pipe transport has no dial, so a wrapper that waits
// 11s before it hands the inherited pipes to the real Chrome must start.
func TestSlowStartWithinStartTimeout(t *testing.T) {
	if testing.Short() {
		t.Skip("holds the start for 11s")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the slow Chrome is a shell script")
	}
	real := BrowserPath(t)
	slow := filepath.Join(t.TempDir(), "chrome")
	script := fmt.Sprintf("#!/bin/sh\nsleep 11\nexec %q \"$@\"\n", real)
	if err := os.WriteFile(slow, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	cfg := newConfig(StartTimeout(30*time.Second), AllocatorOptions(chromedp.ExecPath(slow)))
	start := time.Now()
	b, err := launch(cfg, "slow-start-test", false)
	if err != nil {
		t.Fatalf("launch gave up after %v: %v; the start must wait out the 30s start allowance", time.Since(start).Round(time.Second), err)
	}
	b.close()
}
