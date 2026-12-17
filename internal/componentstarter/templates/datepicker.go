package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func DatePicker(name, label, value, endpoint, pagePath string) render.HTML {
	return ui.DatePicker(ui.DatePickerConfig{
		ID:       name,
		Name:     name,
		Label:    label,
		Value:    value,
		Endpoint: endpoint,
		Path:     pagePath,
	})
}
