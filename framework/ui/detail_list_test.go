package ui

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// TestDetailListClassBuiltWithoutLeadingSpace pins the class attribute's
// shape: a lone Class used to produce class=" custom" (leading space)
// because the string was appended after the Inline branch left it empty.
func TestDetailListClassBuiltWithoutLeadingSpace(t *testing.T) {
	t.Parallel()
	h := string(DetailList(DetailListConfig{
		Class: "custom",
		Items: []DetailItem{{Label: "L", Value: render.Text("V")}},
	}))
	root := h[:strings.Index(h, ">")+1]
	if !strings.Contains(root, `class="fui-detail-list custom"`) {
		t.Fatalf("plain Class should render one clean class list, got:\n%s", root)
	}
	h = string(DetailList(DetailListConfig{
		Inline: true,
		Class:  "custom",
		Items:  []DetailItem{{Label: "L", Value: render.Text("V")}},
	}))
	root = h[:strings.Index(h, ">")+1]
	if !strings.Contains(root, `class="fui-detail-list fui-detail-list--inline custom"`) {
		t.Fatalf("Inline+Class should render both variants space-separated, got:\n%s", root)
	}
	if strings.Contains(root, `"  `) || strings.Contains(root, `class=" `) {
		t.Fatalf("class attribute carries stray spacing:\n%s", root)
	}
}

// Stacked names its variant class and refuses Inline beside it.
func TestDetailListStackedVariant(t *testing.T) {
	t.Parallel()
	h := string(DetailList(DetailListConfig{Stacked: true, Items: []DetailItem{{Label: "L", Value: render.Text("V")}}}))
	if !strings.Contains(h, `class="fui-detail-list fui-detail-list--stacked"`) {
		t.Fatalf("Stacked lacks its class:\n%s", h)
	}
	defer func() {
		if recover() == nil {
			t.Error("Inline beside Stacked did not panic")
		}
	}()
	DetailList(DetailListConfig{Inline: true, Stacked: true, Items: []DetailItem{{Label: "L"}}})
}

// Spread names its variant class and refuses Inline or Stacked beside it.
func TestDetailListSpreadVariant(t *testing.T) {
	t.Parallel()
	h := string(DetailList(DetailListConfig{Spread: true, Items: []DetailItem{{Label: "L", Value: render.Text("V")}}}))
	if !strings.Contains(h, `class="fui-detail-list fui-detail-list--spread"`) {
		t.Fatalf("Spread lacks its class:\n%s", h)
	}
	for _, cfg := range []DetailListConfig{{Spread: true, Inline: true}, {Spread: true, Stacked: true}} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%+v did not panic", cfg)
				}
			}()
			cfg.Items = []DetailItem{{Label: "L"}}
			DetailList(cfg)
		}()
	}
}

// DetailList's label column reads the --ui-detail-list-label-track
// knob and keeps the page default without it.
func TestDetailListLabelTrackKnob(t *testing.T) {
	t.Parallel()
	if !strings.Contains(detailListCSS(style.Theme{}), "grid-template-columns: var(--ui-detail-list-label-track, minmax(7rem, 13rem)) minmax(0, 1fr);") {
		t.Error("detail list label column does not read the knob with the old default")
	}
}

func TestDetailListSpreadValueDoesNotClipFocusOutline(t *testing.T) {
	t.Parallel()
	css := detailListCSS(style.Theme{})
	marker := `[data-cui-comp="ui-detail-list"].fui-detail-list--spread .fui-detail-list__value {`
	idx := strings.Index(css, marker)
	if idx < 0 {
		t.Fatalf("missing spread value rule in CSS:\n%s", css)
	}
	block := css[idx:]
	if end := strings.Index(block, "}"); end > 0 {
		block = block[:end]
	}
	if strings.Contains(block, "overflow: hidden") {
		t.Fatalf("spread value container must not clip child focus outlines:\n%s", block)
	}
}
