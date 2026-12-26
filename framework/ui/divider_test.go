package ui

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
)

func TestDividerPlainEmitsHR(t *testing.T) {
	t.Parallel()
	h := Divider(DividerConfig{})
	mustContain(t, h, "<hr")
	mustContain(t, h, `data-cui-comp="ui-divider"`)
	if strings.Contains(string(h), `role="separator"`) {
		t.Fatalf("plain horizontal divider should not need role=separator (native <hr>):\n%s", h)
	}
}

func TestDividerLabelledRendersDivWithRole(t *testing.T) {
	t.Parallel()
	h := Divider(DividerConfig{Label: "OR"})
	mustContain(t, h, `role="separator"`)
	mustContain(t, h, "OR")
	mustContain(t, h, "fui-divider--labelled")
	mustContain(t, h, "fui-divider__label")
}

// A vertical break renders an <hr aria-orientation="vertical">: the
// element is already the separator, so the role is implied rather
// than claimed on a div beside it.
func TestDividerVerticalIsAnOrientedHr(t *testing.T) {
	t.Parallel()
	h := Divider(DividerConfig{Orientation: DividerVertical})
	mustContain(t, h, "<hr")
	mustContain(t, h, `aria-orientation="vertical"`)
	mustContain(t, h, "fui-divider--vertical")
	if strings.Contains(string(h), `role="separator"`) {
		t.Fatalf("an hr is already a separator; a role on it is said twice:\n%s", h)
	}
}

func TestDividerExtraAttrsOnEveryRootShape(t *testing.T) {
	t.Parallel()
	extra := map[string]string{"data-test": "hook"}
	for name, h := range map[string]render.HTML{
		"hr":       Divider(DividerConfig{ExtraAttrs: extra}),
		"vertical": Divider(DividerConfig{Orientation: DividerVertical, ExtraAttrs: extra}),
		"labelled": Divider(DividerConfig{Label: "OR", ExtraAttrs: extra}),
	} {
		root := string(h)[:strings.Index(string(h), ">")+1]
		if !strings.Contains(root, `data-test="hook"`) {
			t.Errorf("%s root missing data-test:\n%s", name, root)
		}
	}
}
