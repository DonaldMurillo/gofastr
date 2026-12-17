package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Checkbox(name, label string, checked bool) render.HTML {
	return ui.Checkbox(ui.ToggleConfig{
		Name:    name,
		Label:   label,
		Checked: checked,
	})
}
