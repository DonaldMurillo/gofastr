//go:build chromium

package ui

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// A dark-scheme block for the variants used to sit after the hover rule
// and pin the secondary border to --color-border, so in dark mode a
// hovered secondary button kept its resting border instead of the
// strong one. Hovered under the dark palette, the border is
// --color-border-strong's dark value.
func TestBackToTopDarkHoverBorder(t *testing.T) {
	t.Parallel()
	th := theme.Default()
	css := th.CSSCustomProperties() + backToTopStyle.Entry().CSSFor(th)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html data-color-scheme="dark"><meta charset=utf-8>
<style>%s</style><style>*{transition:none!important}</style><body>%s</body>`,
			css, string(BackToTop(BackToTopConfig{Variant: BackToTopSecondary})))
	}))
	t.Cleanup(srv.Close)

	// Linux headless CI has no physical pointing device and reports
	// (hover: none), so pin a fine hover-capable pointer like the desktop
	// browser under test (Blink pointer type 4 = fine, hover type 2 = hover).
	ctx := chromedptest.Context(t,
		chromedptest.Timeout(60*time.Second),
		chromedptest.AllocatorOptions(chromedp.Flag("blink-settings",
			"primaryPointerType=4,availablePointerTypes=4,primaryHoverType=2,availableHoverTypes=2")),
	)
	var box map[string]float64
	var rest, hover string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL),
		// The navigation runtime writes the visible state; there is no
		// runtime here, so set it.
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-cui-comp="ui-back-to-top"]').setAttribute('data-hui-back-to-top-visible', '')`),
		chromedptest.EvalInto(`(() => { const b = document.querySelector('.fui-back-to-top').getBoundingClientRect(); return {x: b.x + b.width/2, y: b.y + b.height/2}; })()`, &box),
		chromedptest.EvalInto(`getComputedStyle(document.querySelector('.fui-back-to-top')).borderTopColor`, &rest),
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			return chromedp.Do(ctx, chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseMoved, X: box["x"], Y: box["y"]}))
		}),
		chromedptest.EvalInto(`getComputedStyle(document.querySelector('.fui-back-to-top')).borderTopColor`, &hover),
	); err != nil {
		t.Fatal(err)
	}
	if rest != "rgb(39, 39, 42)" {
		t.Fatalf("resting border = %s, want the dark --color-border rgb(39, 39, 42); the dark palette did not apply", rest)
	}
	if hover != "rgb(63, 63, 70)" {
		t.Errorf("hovered border = %s, want the dark --color-border-strong rgb(63, 63, 70)", hover)
	}
}
