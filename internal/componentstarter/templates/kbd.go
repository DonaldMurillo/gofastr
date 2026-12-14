package components

import (
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

func Kbd(key string) render.HTML {
	return html.Kbd(html.TextConfig{}, render.Text(key))
}
