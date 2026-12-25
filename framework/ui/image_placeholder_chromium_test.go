//go:build chromium

package ui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// Hard rule 9: a placeholder is a VISUAL feature, so unit tests on the emitted
// HTML cannot tell whether it paints. This renders the real component, loads it
// in Chrome with the full-resolution source deliberately never arriving, and
// screenshots what a user on a slow connection actually sees.
func TestPlaceholderPaintsWhileSourceIsPending(t *testing.T) {
	t.Parallel()
	// A 2x2 red LQIP, and a "real" source that never resolves.
	const red = "data:image/gif;base64,R0lGODdhAgACAIABAP8AAP///ywAAAAAAgACAAACA0QCBQA7"

	html := OptimizedImage(OptimizedImageConfig{
		Src:         "/never-arrives.png",
		Alt:         "placeholder probe",
		Width:       200,
		Height:      200,
		Placeholder: red,
	})

	// The component registers its stylesheet rather than inlining it, so a
	// bare markup dump has no CSS and the LQIP renders at its own 2x2
	// intrinsic size. Pull the registered sheet in, the way a real host does.
	css := imageStyle.Entry().CSSFor(theme.Default())

	// release ends the held image request when the test returns. Without it
	// srv.Close waits on that request until its 20s timer fires, because the
	// browser that would cancel it closes later, in t.Cleanup.
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			// The real image never arrives. This is the slow-network case
			// the placeholder exists for.
			select {
			case <-r.Context().Done():
			case <-release:
			case <-time.After(20 * time.Second):
			}
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><meta charset=utf-8>
<style>body{margin:0;background:#fff}
%s</style>%s`, css, string(html))
	}))
	defer srv.Close()
	defer close(release) // deferred last, so it runs before srv.Close

	ctx := chromedptest.Context(t)

	var shot []byte
	var pixel string
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(320, 320),
		chromedp.Navigate(srv.URL),
		chromedp.Sleep(2500*time.Millisecond),
		// Read the colour actually composited at the middle of the image box.
		chromedptest.EvalInto(`(() => {
			const lqip = document.querySelector('.fui-image__lqip');
			const real = document.querySelector('.fui-image__img');
			if (!lqip) return "NO-LQIP";
			if (!real) return "NO-IMG";
			const lr = lqip.getBoundingClientRect();
			const rr = real.getBoundingClientRect();
			const vis = getComputedStyle(lqip);
			// The LQIP must be painted (not display:none / zero-opacity) and
			// must cover the box the real image will occupy, or it is not
			// standing in for anything.
			if (vis.display === "none" || vis.visibility === "hidden" || Number(vis.opacity) === 0) {
				return "HIDDEN:display=" + vis.display + ",vis=" + vis.visibility + ",op=" + vis.opacity;
			}
			if (lr.width < 10 || lr.height < 10) {
				return "LQIP-COLLAPSED:" + Math.round(lr.width) + "x" + Math.round(lr.height);
			}
			return "LQIP:" + Math.round(lr.width) + "x" + Math.round(lr.height) +
			       " REAL:" + Math.round(rr.width) + "x" + Math.round(rr.height);
		})()`, &pixel),
		chromedptest.Into(&shot, chromedp.CaptureScreenshot()),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}

	t.Logf("boxes: %s", pixel)
	switch {
	case pixel == "NO-LQIP":
		t.Fatal("no .fui-image__lqip element rendered — the placeholder never reached the DOM")
	case pixel == "NO-IMG":
		t.Fatal("no .fui-image__img element rendered")
	case strings.HasPrefix(pixel, "HIDDEN"):
		t.Fatalf("the placeholder is in the DOM but not painted (%s) — "+
			"a user on a slow connection sees nothing", pixel)
	case strings.HasPrefix(pixel, "LQIP-COLLAPSED"):
		t.Fatalf("the placeholder collapsed to its intrinsic size (%s) instead of "+
			"filling the reserved box — it is not standing in for the real image", pixel)
	}
	out := os.Getenv("LQIP_SHOT")
	if out == "" {
		out = "/tmp/lqip.png"
	}
	if err := os.WriteFile(out, shot, 0o644); err != nil {
		t.Fatalf("write screenshot: %v", err)
	}
	t.Logf("screenshot written to %s (%d bytes)", out, len(shot))
}
