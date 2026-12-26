package ui

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui/icons"
)

func TestResizableStructureAndPresets(t *testing.T) {
	t.Parallel()
	h := string(Resizable(ResizableConfig{
		ID:       "stage-1",
		Min:      240,
		Max:      800,
		Initial:  480,
		ShowSize: true,
		Presets: []ResizablePreset{
			{Label: "Phone", Width: 320},
			{Label: "Compact", Width: 480},
			{Width: 0},
		},
		Class:      "custom-stage",
		ExtraAttrs: html.Attrs{"data-test": "ok", "id": "spoof", "class": "spoof"},
	}, render.Text("Inside")))

	for _, want := range []string{
		`data-cui-comp="ui-resizable"`,
		`class="fui-resizable custom-stage"`,
		`id="stage-1"`,
		`data-test="ok"`,
		`data-hui-resizable=""`,
		`data-hui-resizable-axis="horizontal"`,
		`data-hui-resizable-min="240"`,
		`data-hui-resizable-max="800"`,
		`data-hui-resizable-initial="480"`,
		`data-hui-resizable-pane=""`,
		`data-hui-resizable-handle=""`,
		`role="separator"`,
		`aria-orientation="vertical"`,
		`tabindex="0"`,
		`data-hui-resizable-preset="320"`,
		`data-hui-resizable-preset="480"`,
		`aria-pressed="true"`,
		`data-hui-resizable-preset="0"`,
		`>Full</button>`,
		`data-hui-resizable-size=""`,
		`>480px</span>`,
		`Inside`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("Resizable output missing %q:\n%s", want, h)
		}
	}
	if strings.Contains(h, "spoof") {
		t.Errorf("ExtraAttrs overrode owned attributes:\n%s", h)
	}
	css := resizableCSS(style.DefaultTheme())
	for _, want := range []string{
		`container-type: inline-size;`,
		`min(var(--hui-resizable-size, 100%), 100%)`,
		`touch-action: none;`,
		`.fui-resizable__handle:not(:empty)::before`,
		`@media (pointer: coarse)`,
		`@media (forced-colors: active)`,
	} {
		if !strings.Contains(css, want) {
			t.Errorf("resizableCSS missing %q", want)
		}
	}
}

func TestResizableVerticalSplitAndCustomHandle(t *testing.T) {
	t.Parallel()
	v := string(Resizable(ResizableConfig{
		Axis:       ResizableVertical,
		Min:        120,
		Initial:    200,
		HandleIcon: icons.MoreHorizontal,
		ShowSize:   true,
	}, render.Text("Top")))
	for _, want := range []string{
		`fui-resizable--vertical`,
		`data-hui-resizable-axis="vertical"`,
		`aria-orientation="horizontal"`,
		`aria-label="Resize height"`,
		`<svg`,
	} {
		if !strings.Contains(v, want) {
			t.Errorf("vertical Resizable missing %q:\n%s", want, v)
		}
	}

	split := string(Resizable(ResizableConfig{
		Min:          150,
		MinSecondary: 160,
		Secondary:    render.Text("Right pane"),
		Handle:       render.HTML(`<span>drag</span>`),
	}, render.Text("Left pane")))
	for _, want := range []string{
		`fui-resizable--split`,
		`data-hui-resizable-split=""`,
		`data-hui-resizable-min-secondary="160"`,
		`data-hui-resizable-secondary=""`,
		`fui-resizable__secondary`,
		`<span>drag</span>`,
		`Left pane`,
		`Right pane`,
	} {
		if !strings.Contains(split, want) {
			t.Errorf("split Resizable missing %q:\n%s", want, split)
		}
	}
}

func TestResizableWithoutBar(t *testing.T) {
	t.Parallel()
	h := string(Resizable(ResizableConfig{}, render.Text("Bare")))
	if strings.Contains(h, "fui-resizable__bar") {
		t.Errorf("Resizable without Presets/ShowSize should omit bar:\n%s", h)
	}
	if !strings.Contains(h, `data-hui-resizable-handle=""`) {
		t.Errorf("Resizable should still render drag handle:\n%s", h)
	}
}
