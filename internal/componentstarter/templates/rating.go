package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Rating(name, label string, value int) render.HTML {
	return ui.RatingInput(ui.RatingConfig{
		Name:  name,
		Label: label,
		Max:   5,
		Value: value,
	})
}
