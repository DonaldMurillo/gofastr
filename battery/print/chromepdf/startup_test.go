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

// TestSlowStartWithinTimeout: Options.Timeout bounds the render, Chrome's
// start included, so no shorter start wait of chromedp's (once 20s for the
// DevTools URL and 10s for the websocket dial) may fail a start that fits
// inside it. A wrapper stands in for a slow Chrome: it waits 21s before it
// hands the inherited DevTools pipes to the real Chrome, and the render
// must still succeed inside a 40s Timeout.
func TestSlowStartWithinTimeout(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out a 21s start")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the slow Chrome is a shell script")
	}
	real := ""
	for _, name := range []string{"chrome", "chromium", "chromium-browser", "google-chrome", "google-chrome-stable"} {
		if p, err := exec.LookPath(name); err == nil {
			real = p
			break
		}
	}
	if real == "" {
		t.Skip("no Chrome or Chromium on PATH")
	}
	doc := "<p>x</p>"
	page := print.A4Portrait(print.MM(10))
	if _, err := New(Options{ExecPath: real, Timeout: 20 * time.Second}).RenderPDF(context.Background(), doc, page, ""); err != nil {
		t.Skipf("no usable Chromium for headless PDF (%v)", err)
	}

	slow := filepath.Join(t.TempDir(), "chrome")
	script := fmt.Sprintf("#!/bin/sh\nsleep 21\nexec %q \"$@\"\n", real)
	if err := os.WriteFile(slow, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	r := New(Options{ExecPath: slow, Timeout: 40 * time.Second})
	start := time.Now()
	if _, err := r.RenderPDF(context.Background(), doc, page, ""); err != nil {
		t.Fatalf("render gave up after %v (%v): the start must get the whole 40s Timeout", time.Since(start).Round(time.Second), err)
	}
}
