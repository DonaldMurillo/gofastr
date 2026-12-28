package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Segmented(name, label, selected string, options []ui.SegmentedOption) render.HTML {
	return ui.SegmentedControl(ui.SegmentedControlConfig{
		Name:     name,
		Label:    label,
		Selected: selected,
		Options:  options,
	})
}
