package ui

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

func TestSegmentedLinks(t *testing.T) {
	t.Parallel()
	h := string(SegmentedLinks(SegmentedLinksConfig{Label: "Layout", IconOnly: true, Items: []SegmentLink{
		{Text: "Table", Icon: "list", Href: "/x?as=table", Current: true},
		{Text: "Cards", Icon: "grid", Href: "/x?as=cards"},
	}}))
	for _, want := range []string{`role="group"`, `aria-label="Layout"`, `aria-current="true"`, `aria-label="Cards"`, `href="/x?as=cards"`} {
		if !strings.Contains(h, want) {
			t.Errorf("missing %q: %s", want, h)
		}
	}
	if strings.Count(h, "aria-current") != 1 {
		t.Errorf("want one current segment: %s", h)
	}
}

func TestSegmentedLinksCSSFocusHoverDisabledAndTouchTargets(t *testing.T) {
	t.Parallel()
	css := segmentedLinksCSS(style.Theme{})
	for _, want := range []string{
		`@media (hover: hover)`,
		`a.fui-seglinks__item:not([aria-disabled="true"]):hover`,
		`.fui-seglinks__item:focus-visible`,
		`.fui-seglinks__item[aria-disabled="true"]`,
		`@media (pointer: coarse)`,
		`min-block-size: var(--spacing-touch-target, 44px);`,
		`min-inline-size: var(--spacing-touch-target, 44px);`,
	} {
		if !strings.Contains(css, want) {
			t.Errorf("segmentedLinksCSS missing %q:\n%s", want, css)
		}
	}
}
