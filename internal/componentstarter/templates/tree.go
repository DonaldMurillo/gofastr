package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Tree(id, label string, items ...ui.TreeItem) render.HTML {
	return ui.Tree(ui.TreeConfig{
		ID:    id,
		Label: label,
		Items: items,
	})
}
