package ui

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

func TestBackToTopExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := BackToTop(BackToTopConfig{
		ExtraAttrs: map[string]string{"data-test": "hook"},
	})
	root := string(h)[:strings.Index(string(h), ">")+1]
	if !strings.Contains(root, `data-test="hook"`) {
		t.Errorf("button root missing data-test:\n%s", root)
	}
}

// The zero Position is documented as bottom-right, but no corner class
// rode the button, so position: fixed with no offsets left it where it
// fell in the flow: over a section heading mid-page.
func TestBackToTopDefaultsToBottomRight(t *testing.T) {
	t.Parallel()
	out := string(BackToTop(BackToTopConfig{}))
	if !strings.Contains(out, "fui-back-to-top--br") {
		t.Fatalf("zero Position must anchor bottom-right:\n%s", out)
	}
}

func TestBackToTopCSSCoarseTouchAndHoverGuard(t *testing.T) {
	t.Parallel()
	css := backToTopCSS(style.Theme{})
	for _, want := range []string{
		"@media (hover: hover)",
		"@media (pointer: coarse)",
		"min-width: var(--spacing-touch-target, 44px);",
		"min-height: var(--spacing-touch-target, 44px);",
		"var(--ui-sticky-top, var(--fui-safe-block-start, 0px))",
		"@media (scripting: none)",
		"var(--ui-back-to-top-bg,",
		"var(--ui-back-to-top-fg,",
		"var(--ui-back-to-top-radius,",
		"var(--ui-back-to-top-offset,",
		".fui-back-to-top--bc",
		".fui-back-to-top--labelled",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("backToTopCSS missing %q", want)
		}
	}
}

func TestBackToTopBottomCenterShowLabelAndCustomIcon(t *testing.T) {
	t.Parallel()
	customSVG := render.Raw(`<svg viewBox="0 0 24 24" width="18" height="18" aria-hidden="true"><path d="M12 4l6 8h-4v8h-4v-8H6z"/></svg>`)
	out := string(BackToTop(BackToTopConfig{
		Position:  BackToTopBottomCenter,
		ShowLabel: true,
		Label:     "Top",
		Icon:      customSVG,
	}))
	for _, want := range []string{
		"fui-back-to-top--bc",
		"fui-back-to-top--labelled",
		`class="fui-back-to-top__label"`,
		">Top<",
		`d="M12 4l6 8h-4v8h-4v-8H6z"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("BackToTop missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "fui-visually-hidden") {
		t.Errorf("ShowLabel=true should not visually hide label:\n%s", out)
	}
}
