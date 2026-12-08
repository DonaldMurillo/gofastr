package widget

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// bareStub is a minimal Component whose rendered HTML is the slot's
// root element, used to plant .cui-slot-bare / data-cui-comp markers
// on the body root for the panel opt-out rendered-DOM tests.
type bareStub struct{ html string }

func (s bareStub) Render() render.HTML { return render.HTML(s.html) }

// A distinctive surface color so a computed rgb() match is unambiguous:
// the test page defines --color-surface as this, and the panel rule
// sets background: var(--color-surface), so a painted panel resolves to
// exactly this rgb() and an opted-out panel does not.
const bareProbeSurface = "rgb(123, 45, 6)"

// mountBarePage builds a centered Modal whose body root is bodyHTML,
// generates its resolved stylesheet via widgetCSS, renders the chrome,
// and serves a page that assigns --color-surface a sentinel color and
// embeds the chrome. The .cui-panel computed background reports whether
// the :not(:has(...)) opt-out selector matched.
func mountBarePage(t *testing.T, bodyHTML string) string {
	t.Helper()
	def := New("bare-dom-probe").
		Mount(Center).
		Slot("body", bareStub{html: bodyHTML}).
		Build()
	css := widgetCSS(def)
	chrome := RenderChrome(&def)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html><head><style>
:root{--color-surface:%s;--color-border:#000}
%s
</style></head><body>%s<span id="r">r</span></body></html>`,
			bareProbeSurface, css, chrome)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func barePanelBackgroundRGB(t *testing.T, ctx context.Context, url string) string {
	t.Helper()
	var bg string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(url),
		chromedp.WaitVisible(chromedp.ID(`r`)),
		chromedptest.EvalInto(`getComputedStyle(document.querySelector('.cui-panel')).backgroundColor`, &bg),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	return bg
}

// TestCenterPanelBareOptOutRendered: the .cui-slot-bare opt-out is
// only string-matched in slot_surface_test.go; this renders real DOM
// and reads the panel's computed background to prove the :has()
// selector ACTUALLY matches (not just that the selector text exists).
func TestCenterPanelBareOptOutRendered(t *testing.T) {
	ctx := chromedptest.Context(t)

	// Sanity: a plain body DOES paint the surface, proves the CSS
	// loaded and the panel rule applies, so the opt-out assertions
	// below are meaningful (not vacuously passing on missing CSS).
	if bg := barePanelBackgroundRGB(t, ctx, mountBarePage(t, `<div>plain</div>`)); bg != bareProbeSurface {
		t.Fatalf("plain body panel background = %q, want %q — CSS not applied; opt-out assertions below would be vacuous", bg, bareProbeSurface)
	}

	// (a) .cui-slot-bare on the body's ROOT element suppresses the
	// panel surface, bare means the body owns every pixel.
	if bg := barePanelBackgroundRGB(t, ctx, mountBarePage(t, `<div class="cui-slot-bare">bare</div>`)); bg == bareProbeSurface {
		t.Errorf("bare-root panel painted the surface %q — .cui-slot-bare must opt the panel out of its background", bg)
	}

	// The bare marker must be the DIRECT child of .cui-slot. A wrapper
	// <div> around it defeats the :has(> .cui-slot > .cui-slot-bare)
	// selector, so the panel re-paints, pins the single-root rule
	// the docs state.
	if bg := barePanelBackgroundRGB(t, ctx, mountBarePage(t, `<div><div class="cui-slot-bare">bare</div></div>`)); bg != bareProbeSurface {
		t.Errorf("wrapped .cui-slot-bare panel did NOT paint %q — a wrapper div must defeat the opt-out (marker not a direct child of .cui-slot); got %q", bareProbeSurface, bg)
	}
}

// TestCenterPanelNamesNoComponentMarker: the opt-out selector is the
// generic .cui-slot-bare case alone, so a component marker on the
// body root without the class must PAINT — the shrunk selector names
// no framework/ui component, and the real palette opts out through
// the class its own root carries (asserted in framework/ui).
func TestCenterPanelNamesNoComponentMarker(t *testing.T) {
	ctx := chromedptest.Context(t)

	if bg := barePanelBackgroundRGB(t, ctx, mountBarePage(t, `<div>plain</div>`)); bg != bareProbeSurface {
		t.Fatalf("plain body panel background = %q, want %q — CSS not applied", bg, bareProbeSurface)
	}
	// A palette-marked root without .cui-slot-bare paints: the marker
	// is no longer an opt-out.
	if bg := barePanelBackgroundRGB(t, ctx, mountBarePage(t, `<div data-cui-comp="ui-cmd-palette">palette</div>`)); bg != bareProbeSurface {
		t.Errorf("cmd-palette-marked panel background = %q, want %q — a component marker must not opt the panel out; only .cui-slot-bare does", bg, bareProbeSurface)
	}
}

func TestBottomSheetDragHandleCursor(t *testing.T) {
	def := New("drag-cursor").Mount(Bottom).DragDismiss().Build()
	js, ok := runtime.Module("dragdismiss")
	if !ok {
		t.Fatal("dragdismiss module not embedded")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><style>%s</style>%s<script>%s</script>`, widgetCSS(def), RenderChrome(&def), js)
	}))
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t)
	const selector = `[data-cui-drag-handle]`
	const cursor = `getComputedStyle(document.querySelector('[data-cui-drag-handle]')).cursor`
	var at struct{ X, Y float64 }
	var before, during, after string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL),
		chromedp.WaitVisible(chromedp.CSS(selector)),
		chromedptest.EvalInto(`(() => {
			const r = document.querySelector('[data-cui-drag-handle]').getBoundingClientRect();
			return {X: r.left + r.width / 2, Y: r.top + r.height / 2};
		})()`, &at),
		chromedptest.EvalInto(cursor, &before),
	); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Do(ctx,
		chromedp.MouseEvent("mousePressed", at.X, at.Y, chromedp.ButtonLeft, chromedp.ClickCount(1)),
		chromedptest.EvalInto(cursor, &during),
		chromedp.MouseEvent("mouseReleased", at.X, at.Y, chromedp.ButtonLeft, chromedp.ClickCount(1)),
		chromedptest.EvalInto(cursor, &after),
	); err != nil {
		t.Fatal(err)
	}
	if before != "grab" || during != "grabbing" || after != "grab" {
		t.Errorf("handle cursor before, during, after drag = %q, %q, %q; want grab, grabbing, grab", before, during, after)
	}
}
