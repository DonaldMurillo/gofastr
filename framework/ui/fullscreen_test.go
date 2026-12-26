package ui

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

func TestFullscreenStructureAndOptions(t *testing.T) {
	t.Parallel()
	h := string(Fullscreen(FullscreenConfig{
		ID:           "fs-demo",
		Title:        "Workbench studio",
		TriggerLabel: "Launch fullscreen",
		CloseLabel:   "Close preview",
		Padded:       true,
		Class:        "extra-cls",
		ExtraAttrs:   html.Attrs{"data-test": "ok", "id": "spoof", "class": "spoof"},
	}, render.Text("Live app shell")))

	for _, want := range []string{
		`data-cui-comp="ui-fullscreen"`,
		`class="fui-fullscreen fui-fullscreen--padded extra-cls"`,
		`id="fs-demo"`,
		`data-test="ok"`,
		`data-hui-fullscreen=""`,
		`data-hui-fullscreen-trigger=""`,
		`Launch fullscreen`,
		`data-hui-fullscreen-slot=""`,
		`data-hui-fullscreen-content=""`,
		`Live app shell`,
		`<dialog`,
		`data-hui-fullscreen-dialog=""`,
		`aria-label="Workbench studio"`,
		`data-hui-fullscreen-close=""`,
		`Close preview`,
		`data-hui-fullscreen-body=""`,
		`<svg`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("Fullscreen output missing %q:\n%s", want, h)
		}
	}
	if strings.Contains(h, "spoof") {
		t.Errorf("ExtraAttrs overrode owned attributes:\n%s", h)
	}
	css := fullscreenCSS(style.DefaultTheme())
	for _, want := range []string{
		`.fui-fullscreen__dialog[open]`,
		`100dvw`,
		`100dvh`,
		`.fui-box--bounded) > [data-cui-comp="ui-workbench"]`,
		`@media (pointer: coarse)`,
	} {
		if !strings.Contains(css, want) {
			t.Errorf("fullscreenCSS missing %q", want)
		}
	}
}

func TestFullscreenTriggerOnlyHidesInlineSlot(t *testing.T) {
	t.Parallel()
	h := string(Fullscreen(FullscreenConfig{
		Title:       "Launch shell",
		TriggerOnly: true,
	}, render.Text("Inside dialog")))
	if !strings.Contains(h, `fui-fullscreen--trigger-only`) {
		t.Errorf("missing trigger-only class:\n%s", h)
	}
	if !strings.Contains(h, `data-hui-fullscreen-slot=""`) || !strings.Contains(h, `hidden=""`) {
		t.Errorf("TriggerOnly should hide inline slot:\n%s", h)
	}
}
