package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Link(href, text string) render.HTML {
	return ui.Link(ui.LinkConfig{
		Href: href,
		Text: text,
	})
}
