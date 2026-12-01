package ui

import (
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// placeholderImage renders the low-fidelity image that sits behind a real
// one while it loads, or "" when durl is not a usable inline image.
func placeholderImage(durl string) render.HTML {
	if !urlsafe.InlineRaster(durl) {
		return ""
	}
	return html.Image(html.ImageConfig{
		Src:   durl,
		Alt:   "", // decorative: html.Image adds role="presentation"
		Class: "fui-image__lqip",
		ExtraAttrs: html.Attrs{
			"aria-hidden": "true",
			"decoding":    "sync",
		},
	})
}
