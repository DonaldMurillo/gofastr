package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func SortableList(ctx context.Context, name, label string, items []ui.SortableItem) render.HTML {
	return ui.SortableList(ui.SortableListConfig{
		Ctx:   ctx,
		Name:  name,
		Label: label,
		Items: items,
	})
}
