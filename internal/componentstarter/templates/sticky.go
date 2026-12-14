package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Sticky(children ...render.HTML) render.HTML {
	return ui.Sticky(ui.StickyConfig{
		Edge:   ui.StickyTop,
		Offset: ui.StickyOffsetNone,
	}, children...)
}
