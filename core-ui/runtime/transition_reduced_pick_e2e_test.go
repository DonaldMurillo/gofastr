package runtime

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
)

func TestReducedMotionRetainsCachedTransitionPick(t *testing.T) {
	chromedptest.Parallel(t)
	for _, envelope := range []bool{false, true} {
		t.Run(map[bool]string{false: "plain", true: "envelope"}[envelope], func(t *testing.T) {
			site := newResolveSite(t, envelope)
			site.pickOf["/a"] = "slide"
			site.pickOf["/b"] = "fade"
			ctx := chromedptest.Context(t, chromedptest.Reusable())
			chromedptest.MustDo(t, ctx,
				chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: "reduce"}}}),
				chromedp.Navigate(site.srv.URL),
				chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.transition`),
			)
			readTypes := captureTypes(ctx)
			for _, destination := range []struct{ selector, text, pick string }{
				{"#goA", "A", "slide"}, {"#goB", "B", "fade"},
			} {
				chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(destination.selector)))
				waitTextContent(t, ctx, "#main", destination.text)
				var pick string
				chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`history.state.vt || ''`, &pick))
				if pick != destination.pick {
					t.Errorf("reduced-motion history pick = %q, want %q", pick, destination.pick)
				}
			}
			if types := readTypes(); len(types) != 0 {
				t.Fatalf("reduced motion animated: %v", types)
			}
			var cached bool
			chromedptest.MustDo(t, ctx,
				chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: "no-preference"}}}),
				chromedp.Evaluate[chromedp.Void](`addEventListener('gofastr:navigate', event => window.__replayed = event.detail.cached)`),
				chromedp.Click(chromedp.CSS("#goA")),
				chromedp.WaitVisible(chromedp.ID("page-a")),
				chromedp.Poll[chromedp.Void](`!document.documentElement.hasAttribute('aria-busy')`),
				chromedptest.EvalInto(`window.__replayed`, &cached),
			)
			if types := readTypes(); !cached || len(types) != 1 || strings.Join(types[0], ",") != "forward,slide" {
				t.Fatalf("cached=%v transition types=%v, want cached forward,slide", cached, types)
			}
		})
	}
}
