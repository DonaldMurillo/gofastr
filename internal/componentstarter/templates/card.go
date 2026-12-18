package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Card(heading, description string, body ...render.HTML) render.HTML {
	return ui.Card(ui.CardConfig{
		Heading:     heading,
		Description: description,
		Variant:     ui.CardOutlined,
	}, body...)
}
