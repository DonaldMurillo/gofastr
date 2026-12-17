package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func DetailList(items []ui.DetailItem) render.HTML {
	return ui.DetailList(ui.DetailListConfig{
		Items: items,
	})
}
