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

// TestSlowStartWithinStartTimeout: a Chrome that answers late still
// starts inside the StartTimeout, past both of chromedp's own start
// waits: the old 10s dial, which once failed core-ui-runtime-hosts on main
// with "could not dial …: context deadline exceeded" inside a 90s
// StartTimeout, and the 30s first-answer cap the pipe transport has had
// since chromedp v0.24.8, which killed slow CI Chromes with "the browser
// did not answer in time after it started". A wrapper that waits 31s
// before it hands the inherited pipes to the real Chrome must start.
func TestSlowStartWithinStartTimeout(t *testing.T) {
	if testing.Short() {
		t.Skip("holds the start for 31s")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the slow Chrome is a shell script")
	}
	real := BrowserPath(t)
	slow := filepath.Join(t.TempDir(), "chrome")
	script := fmt.Sprintf("#!/bin/sh\nsleep 31\nexec %q \"$@\"\n", real)
	if err := os.WriteFile(slow, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	cfg := newConfig(StartTimeout(60*time.Second), AllocatorOptions(chromedp.ExecPath(slow)))
	start := time.Now()
	b, err := launch(cfg, "slow-start-test", false)
	if err != nil {
		t.Fatalf("launch gave up after %v: %v; the start must wait out the 60s start allowance", time.Since(start).Round(time.Second), err)
	}
	b.close()
}
