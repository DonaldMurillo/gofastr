package widget_test

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
)

func fetchWidgetCSS(t *testing.T, def *widget.Definition) string {
	t.Helper()
	_, css := httpGetOK(t, mountAndServe(t, false, def).URL+def.StylePath)
	return css
}

func ruleBlock(css, sel string) string {
	i := strings.Index(css, sel)
	if i < 0 {
		return ""
	}
	open := strings.Index(css[i:], "{")
	close := strings.Index(css[i:], "}")
	if open < 0 || close < open {
		return ""
	}
	return css[i+open : i+close]
}

func findRuleBlockContaining(css, sel, needle string) string {
	for rest := css; ; {
		i := strings.Index(rest, sel)
		if i < 0 {
			return ""
		}
		if b := ruleBlock(rest[i:], sel); strings.Contains(b, needle) {
			return b
		}
		rest = rest[i+len(sel):]
	}
}

func TestCenterMultiSlotOnePanel(t *testing.T) {
	def := preset.Modal("multi-slot-probe").
		Slot("header", stubComponent{`<h2 id="t">t</h2>`}).
		Slot("body", stubComponent{`<p>b</p>`}).
		Slot("footer", stubComponent{`<button>ok</button>`}).Build()
	chrome := widget.RenderChrome(&def)
	if got := strings.Count(chrome, `class="cui-panel"`); got != 1 {
		t.Fatalf("want 1 .cui-panel, got %d:\n%s", got, chrome)
	}
	assertContainsAll(t, "panel", chrome[strings.Index(chrome, `class="cui-panel"`):], "cui-slot-header", "cui-slot-body", "cui-slot-footer")
	if ruleBlock(fetchWidgetCSS(t, &def), ".cui-pos-center > .cui-panel") == "" {
		t.Fatal("missing .cui-pos-center > .cui-panel paint rule")
	}
}

func TestCenterPanelPaintsSurface(t *testing.T) {
	def := preset.Modal("slot-surface-probe").Slot("body", stubComponent{`<p>hello</p>`}).Build()
	block := ruleBlock(fetchWidgetCSS(t, &def), ".cui-pos-center > .cui-panel")
	assertContainsAll(t, "center panel", block,
		minify.ServedCSS("background: var(--color-surface)"), "border-radius:", "padding:",
		"box-shadow:", "max-inline-size:", "max-block-size:", minify.ServedCSS("overflow: auto"))
}

func TestBottomSheetPaintsPanel(t *testing.T) {
	def := preset.BottomSheet("sheet-surface-probe").Slot("body", stubComponent{`<p>hello</p>`}).Build()
	block := findRuleBlockContaining(fetchWidgetCSS(t, &def), minify.ServedCSS(".cui-pos-bottom {"), minify.ServedCSS("background: var(--color-surface)"))
	if block == "" {
		t.Fatal("no .cui-pos-bottom rule paints a surface")
	}
	assertContainsAll(t, "bottom sheet", block,
		minify.ServedCSS("background: var(--color-surface)"), "box-shadow:", "border-radius:",
		"max-block-size:", minify.ServedCSS("overflow: auto"))
}

func TestCenterPanelBareOptOut(t *testing.T) {
	def := preset.Modal("slot-bare-probe").Slot("body", stubComponent{`<p>hello</p>`}).Build()
	css := fetchWidgetCSS(t, &def)
	_, rest, ok := strings.Cut(css, ".cui-pos-center > .cui-panel:not(:has(")
	if !ok {
		t.Fatal("center panel rule missing :not(:has(...)) opt-out")
	}
	sel, _, _ := strings.Cut(rest, "{")
	if !strings.Contains(sel, "> .cui-slot > .cui-slot-bare") {
		t.Errorf("opt-out selector missing .cui-slot-bare: %s", sel)
	}
	for _, gone := range []string{"data-fui-lightbox", "ui-cmd-palette"} {
		if strings.Contains(sel, gone) {
			t.Errorf("opt-out selector still names %q: %s", gone, sel)
		}
	}
}

func TestEdgeDrawerDefaultSlotPadding(t *testing.T) {
	def := preset.Drawer("drawer-pad-probe").Slot("body", stubComponent{`<p>filters</p>`}).Build()
	assertContainsAll(t, "drawer padding", fetchWidgetCSS(t, &def),
		".cui-pos-edge-left > .cui-slot:not(:has(> .cui-slot-bare))",
		".cui-pos-edge-right > .cui-slot:not(:has(> .cui-slot-bare))",
		minify.ServedCSS("padding: var(--spacing-lg)"))
}

func TestCornerPanelsPaintSurface(t *testing.T) {
	for _, tc := range []struct {
		name  string
		def   widget.Definition
		paint bool
	}{
		{"popover", preset.Popover("corner-pop").Slot("body", stubComponent{`<p>hi</p>`}).Build(), true},
		{"floating-panel", preset.FloatingPanel("corner-panel").Slot("body", stubComponent{`<p>hi</p>`}).Build(), true},
		{"toast-stack", preset.ToastStack("corner-toasts").Build(), false},
		{"center-ignores", widget.New("corner-center").Mount(widget.Center).Surface().Slot("body", stubComponent{`<p>hi</p>`}).Build(), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := strings.Contains(widget.RenderChrome(&tc.def), "cui-surface"); got != tc.paint {
				t.Fatalf("cui-surface=%v want %v", got, tc.paint)
			}
			assertContainsAll(t, "surface rule", ruleBlock(fetchWidgetCSS(t, &tc.def), ".cui-widget.cui-surface"),
				minify.ServedCSS("background: var(--color-surface)"), "border:", "border-radius:", "box-shadow:", "max-block-size:")
		})
	}
}

func TestPopoverResetAndSlotPadding(t *testing.T) {
	def := preset.Popover("safari-pop-probe").Slot("body", stubComponent{`<p>hello</p>`}).Build()
	css := fetchWidgetCSS(t, &def)
	assertContainsAll(t, "popover reset", ruleBlock(css, ":where(.cui-widget[popover])"),
		minify.ServedCSS("inline-size: auto"), minify.ServedCSS("block-size: auto"))
	slotRule := ruleBlock(css, "[data-cui-widget][data-cui-popover-side] > .cui-slot")
	if !strings.Contains(slotRule, minify.ServedCSS("flex: 0 1 auto")) || strings.Contains(slotRule, "max-block-size:") {
		t.Errorf("popover .cui-slot rule broken:\n%s", slotRule)
	}
	assertContainsAll(t, "popover slot padding", css,
		"[data-cui-widget][data-cui-popover-side] > .cui-slot:not(:has(> .cui-slot-bare))",
		".cui-widget.cui-surface > .cui-slot:not(:has(> .cui-slot-bare))",
		minify.ServedCSS("padding: var(--spacing-lg)"))
}
