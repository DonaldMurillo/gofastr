package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Switch(name, label string, checked bool) render.HTML {
	return ui.Switch(ui.ToggleConfig{
		Name:    name,
		Label:   label,
		Checked: checked,
	})
}
