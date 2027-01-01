package chromepdf

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/print"
)

// testFlags lets Chrome run where the host gives it no sandbox, such as a
// container or an Ubuntu that keeps user namespaces from unpackaged builds.
var testFlags = []string{"no-sandbox"}

// firstStart bounds a render that may be Chrome's first on the machine, which
// reads the whole browser from disk: a busy CI runner took over 20s.
const firstStart = 90 * time.Second

// installedChrome is the browser on PATH. Only its absence skips a test: a
// browser that is there and renders nothing is a failure.
func installedChrome(t *testing.T) string {
	t.Helper()
	for _, name := range []string{"chrome", "chromium", "chromium-browser", "google-chrome", "google-chrome-stable"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	t.Skip("no Chrome or Chromium on PATH")
	return ""
}

// TestSlowStartWithinTimeout: Options.Timeout bounds the render, Chrome's
// start included, so no shorter start wait of chromedp's (once 20s for the
// DevTools URL and 10s for the websocket dial, and since v0.24.8 a 30s cap
// on the pipe's first answer) may fail a start that fits inside it. A
// wrapper stands in for a slow Chrome: it waits 31s before it hands the
// inherited DevTools pipes to the real Chrome, and the render must still
// succeed inside a 60s Timeout.
func TestSlowStartWithinTimeout(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out a 31s start")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the slow Chrome is a shell script")
	}
	real := installedChrome(t)
	doc := "<p>x</p>"
	page := print.A4Portrait(print.MM(10))
	if _, err := New(Options{ExecPath: real, Timeout: firstStart, ExtraFlags: testFlags}).RenderPDF(context.Background(), doc, page, ""); err != nil {
		t.Fatalf("%s is installed but renders no PDF: %v", real, err)
	}

	slow := filepath.Join(t.TempDir(), "chrome")
	script := fmt.Sprintf("#!/bin/sh\nsleep 31\nexec %q \"$@\"\n", real)
	if err := os.WriteFile(slow, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	r := New(Options{ExecPath: slow, Timeout: 60 * time.Second, ExtraFlags: testFlags})
	start := time.Now()
	if _, err := r.RenderPDF(context.Background(), doc, page, ""); err != nil {
		t.Fatalf("render gave up after %v (%v): the start must get the whole 60s Timeout", time.Since(start).Round(time.Second), err)
	}
}
