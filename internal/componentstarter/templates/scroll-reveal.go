package components

import (
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
)

func ScrollReveal(animation string, content render.HTML) render.HTML {
	return interactive.Reveal(
		html.Div(html.DivConfig{}, content),
		animation,
	)
}
