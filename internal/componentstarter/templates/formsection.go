package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func FormSection(heading, description string, fields ...render.HTML) render.HTML {
	return ui.FormSection(ui.FormSectionConfig{
		Heading:     heading,
		Description: description,
	}, fields...)
}
