package headless

import (
	"html"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// The browser proof: the runtime's own decodeURIComponent reads back
// every value the server meant.
func TestE2E_GalleryDeeplinkRoundTripsThroughDecodeURIComponent(t *testing.T) {
	const src = "/img/p.jpg?w=1200&fmt=webp"
	const alt = "Tom & Jerry = friends + foes"
	raw := galleryDeeplink(t, GalleryItem{Src: src, Alt: alt})
	b := startBehaviorServer(t, `<span id="dl">`+html.EscapeString(raw)+`</span>`)
	ctx := behaviorPage(t, b)
	var got map[string]string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
		const out = {};
		for (const pair of document.getElementById('dl').textContent.split('&')) {
			const eq = pair.indexOf('=');
			if (eq < 0) continue;
			out[decodeURIComponent(pair.slice(0, eq))] = decodeURIComponent(pair.slice(eq + 1));
		}
		return out;
	})()`, &got)); err != nil {
		t.Fatal(err)
	}
	if got["src"] != src || got["alt"] != alt {
		t.Fatalf("decodeURIComponent reads %v from %q; want src=%q alt=%q", got, raw, src, alt)
	}
}
