package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func ActionList(label string, items []ui.ActionListItem) render.HTML {
	return ui.ActionList(ui.ActionListConfig{
		Label: label,
		Items: items,
	})
}
