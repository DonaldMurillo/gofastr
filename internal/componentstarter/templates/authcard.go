package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func AuthCard(title string, alert, body, footer render.HTML) render.HTML {
	return ui.AuthCard(ui.AuthCardConfig{
		Title:  title,
		Alert:  alert,
		Body:   body,
		Footer: footer,
	})
}
