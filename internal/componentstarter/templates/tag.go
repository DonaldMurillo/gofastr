package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Tag(label, href string, variant ui.StatusVariant) render.HTML {
	return ui.Tag(ui.TagConfig{
		Label:   label,
		Href:    href,
		Variant: variant,
	})
}
