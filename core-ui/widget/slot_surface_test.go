package widget_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/router"
)

// fetchWidgetCSS mounts a widget and returns its served stylesheet.
func fetchWidgetCSS(t *testing.T, def *widget.Definition) string {
	t.Helper()
	r := router.New()
	widget.Mount(r, def)
	srv := httptest.NewServer(r)
	defer srv.Close()
	resp, err := http.Get(srv.URL + def.StylePath)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("style status: %v code=%d", err, resp.StatusCode)
	}
	return readAll(t, resp)
}

// ruleBlock extracts the declaration block of the first rule whose
// selector contains sel. Empty string when no rule matches.
func ruleBlock(css, sel string) string {
	i := strings.Index(css, sel)
	if i < 0 {
		return ""
	}
	open := strings.Index(css[i:], "{")
	close := strings.Index(css[i:], "}")
	if open < 0 || close < 0 || close < open {
		return ""
	}
	return css[i+open : i+close]
}

// A centered widget using header/body/footer slots must read as ONE
// dialog: defaultSkeleton wraps all slots in a single .cui-panel and
// the CSS paints that panel, three separately-painted sibling cards
// is the defect this guards against.
func TestCenterMultiSlotOnePanel(t *testing.T) {
	def := preset.Modal("multi-slot-probe").
		Slot("header", stubComponent{`<h2 id="t">t</h2>`}).
		Slot("body", stubComponent{`<p>b</p>`}).
		Slot("footer", stubComponent{`<button>ok</button>`}).
		Build()

	chrome := widget.RenderChrome(&def)
	if got := strings.Count(chrome, `class="cui-panel"`); got != 1 {
		t.Fatalf("want exactly 1 .cui-panel wrapper, got %d:\n%s", got, chrome)
	}
	// All three slots live inside the panel (the panel div closes just
	// before the widget root's closing tag).
	panel := chrome[strings.Index(chrome, `class="cui-panel"`):]
	for _, slot := range []string{"cui-slot-header", "cui-slot-body", "cui-slot-footer"} {
		if !strings.Contains(panel, slot) {
			t.Errorf("slot %s not inside the panel:\n%s", slot, chrome)
		}
	}

	css := fetchWidgetCSS(t, &def)
	if ruleBlock(css, ".cui-pos-center > .cui-panel") == "" {
		t.Fatalf("no `.cui-pos-center > .cui-panel` paint rule:\n%s", css)
	}
}

// A plain preset.Modal must paint a panel around its slots: surface
// background, padding, radius, shadow, size caps + scroll. Without
// it, slot content floats bare on the dimmed backdrop.
func TestCenterPanelPaintsSurface(t *testing.T) {
	def := preset.Modal("slot-surface-probe").
		Slot("body", stubComponent{`<p>hello</p>`}).
		Build()
	css := fetchWidgetCSS(t, &def)

	block := ruleBlock(css, ".cui-pos-center > .cui-panel")
	if block == "" {
		t.Fatalf("no `.cui-pos-center > .cui-panel` rule in widget CSS:\n%s", css)
	}
	for _, want := range []string{
		minify.ServedCSS("background: var(--color-surface)"),
		"border-radius:",
		"padding:",
		"box-shadow:",
		"max-inline-size:",
		"max-block-size:",
		minify.ServedCSS("overflow: auto"),
	} {
		if !strings.Contains(block, want) {
			t.Errorf("center slot panel rule missing %q:\n%s", want, block)
		}
	}
}

// A preset.BottomSheet's root must paint the sheet panel: surface
// background, shadow, rounded top corners, height cap + scroll,
// same disease as the centered modal, fixed on the container like
// drawers.
func TestBottomSheetPaintsPanel(t *testing.T) {
	def := preset.BottomSheet("sheet-surface-probe").
		Slot("body", stubComponent{`<p>hello</p>`}).
		Build()
	css := fetchWidgetCSS(t, &def)

	block := ruleBlock(css, minify.ServedCSS(".cui-pos-bottom {"))
	if !strings.Contains(block, minify.ServedCSS("background: var(--color-surface)")) {
		// The position loop emits a bare placement rule first; find
		// the surface rule among all .cui-pos-bottom blocks.
		rest := css
		found := false
		for {
			i := strings.Index(rest, minify.ServedCSS(".cui-pos-bottom {"))
			if i < 0 {
				break
			}
			b := ruleBlock(rest[i:], minify.ServedCSS(".cui-pos-bottom {"))
			if strings.Contains(b, minify.ServedCSS("background: var(--color-surface)")) {
				block = b
				found = true
				break
			}
			rest = rest[i+len(minify.ServedCSS(".cui-pos-bottom {")):]
		}
		if !found {
			t.Fatalf("no .cui-pos-bottom rule paints a surface:\n%s", css)
		}
	}
	for _, want := range []string{
		minify.ServedCSS("background: var(--color-surface)"),
		"box-shadow:",
		"border-radius:",
		"max-block-size:",
		minify.ServedCSS("overflow: auto"),
	} {
		if !strings.Contains(block, want) {
			t.Errorf("bottom-sheet panel rule missing %q:\n%s", want, block)
		}
	}
}

// Full-bleed bodies opt out of the default panel through the one
// generic escape hatch: a slot root element carrying .cui-slot-bare
// (Lightbox viewers and the command palette put it on their roots).
// The opt-out marker sits on the slot's root child, one level under
// the painted panel, and the always-shipped selector names no
// framework/ui component.
func TestCenterPanelBareOptOut(t *testing.T) {
	def := preset.Modal("slot-bare-probe").
		Slot("body", stubComponent{`<p>hello</p>`}).
		Build()
	css := fetchWidgetCSS(t, &def)

	i := strings.Index(css, ".cui-pos-center > .cui-panel:not(:has(")
	if i < 0 {
		t.Fatalf("center panel rule has no :not(:has(…)) opt-out:\n%s", css)
	}
	sel := css[i : strings.Index(css[i:], "{")+i]
	for _, want := range []string{"> .cui-slot > .cui-slot-bare"} {
		if !strings.Contains(sel, want) {
			t.Errorf("panel opt-out selector missing %q: %s", want, sel)
		}
	}
	for _, gone := range []string{"data-fui-lightbox", "ui-cmd-palette"} {
		if strings.Contains(sel, gone) {
			t.Errorf("panel opt-out selector still names %q — the shrunk selector must not name a framework/ui component: %s", gone, sel)
		}
	}
}

// Edge drawers pad their slots by default so callers don't get text flush
// against the panel edges, while full-bleed drawer bodies (like MountSidebar)
// opt out with .cui-slot-bare.
func TestEdgeDrawerDefaultSlotPadding(t *testing.T) {
	def := preset.Drawer("drawer-pad-probe").
		Slot("body", stubComponent{`<p>filters</p>`}).
		Build()
	css := fetchWidgetCSS(t, &def)
	for _, want := range []string{
		".cui-pos-edge-left > .cui-slot:not(:has(> .cui-slot-bare))",
		".cui-pos-edge-right > .cui-slot:not(:has(> .cui-slot-bare))",
		minify.ServedCSS("padding: var(--spacing-lg)"),
	} {
		if !strings.Contains(css, want) {
			t.Errorf("drawer slot padding rule missing %q:\n%s", want, css)
		}
	}
}

// A corner-mounted preset.Popover (no anchor attribute on its trigger)
// and a preset.FloatingPanel paint the same surface an anchored popover
// does. The surface rule keyed only on data-cui-popover-side, which the
// runtime sets only when it anchors, so both floated their slot text
// bare over the page. A toast stack shares the corner positions and
// stays unpainted: its items are the cards.
func TestCornerPanelsPaintSurface(t *testing.T) {
	for _, tc := range []struct {
		name  string
		def   widget.Definition
		paint bool
	}{
		{"popover", preset.Popover("corner-pop").Slot("body", stubComponent{`<p>hi</p>`}).Build(), true},
		{"floating-panel", preset.FloatingPanel("corner-panel").Slot("body", stubComponent{`<p>hi</p>`}).Build(), true},
		{"toast-stack", preset.ToastStack("corner-toasts").Build(), false},
		// The centered root is the whole viewport: Surface must not paint it.
		{"center-ignores", widget.New("corner-center").Mount(widget.Center).Surface().Slot("body", stubComponent{`<p>hi</p>`}).Build(), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chrome := widget.RenderChrome(&tc.def)
			if got := strings.Contains(chrome, "cui-surface"); got != tc.paint {
				t.Fatalf("chrome carries cui-surface = %v, want %v:\n%s", got, tc.paint, chrome)
			}
			css := fetchWidgetCSS(t, &tc.def)
			block := ruleBlock(css, ".cui-widget.cui-surface")
			for _, want := range []string{
				minify.ServedCSS("background: var(--color-surface)"),
				"border:",
				"border-radius:",
				"box-shadow:",
				"max-block-size:",
			} {
				if !strings.Contains(block, want) {
					t.Errorf("surface rule missing %q:\n%s", want, block)
				}
			}
		})
	}
}

// WebKit's UA [popover] stylesheet sets width/height: fit-content; combined
// with a flex-column child using max-block-size: 100% + overflow-y: auto,
// Safari collapses anchored popovers to ~0px height. Reset inline/block-size
// on :where(.cui-widget[popover]), keep .cui-slot on flex: 0 1 auto without
// max-block-size: 100%, and give surface/popover slots default padding with
// the standard .cui-slot-bare opt-out.
func TestPopoverResetAndSlotPadding(t *testing.T) {
	def := preset.Popover("safari-pop-probe").
		Slot("body", stubComponent{`<p>hello</p>`}).
		Build()
	css := fetchWidgetCSS(t, &def)

	reset := ruleBlock(css, ":where(.cui-widget[popover])")
	for _, want := range []string{
		minify.ServedCSS("inline-size: auto"),
		minify.ServedCSS("block-size: auto"),
	} {
		if !strings.Contains(reset, want) {
			t.Errorf(":where(.cui-widget[popover]) missing %q:\n%s", want, reset)
		}
	}

	slotRule := ruleBlock(css, "[data-cui-widget][data-cui-popover-side] > .cui-slot")
	if !strings.Contains(slotRule, minify.ServedCSS("flex: 0 1 auto")) {
		t.Errorf("popover .cui-slot rule missing flex: 0 1 auto:\n%s", slotRule)
	}
	if strings.Contains(slotRule, "max-block-size:") {
		t.Errorf("popover .cui-slot rule must not set max-block-size (collapses in WebKit):\n%s", slotRule)
	}

	for _, want := range []string{
		"[data-cui-widget][data-cui-popover-side] > .cui-slot:not(:has(> .cui-slot-bare))",
		".cui-widget.cui-surface > .cui-slot:not(:has(> .cui-slot-bare))",
		minify.ServedCSS("padding: var(--spacing-lg)"),
	} {
		if !strings.Contains(css, want) {
			t.Errorf("popover slot padding rule missing %q:\n%s", want, css)
		}
	}
}
