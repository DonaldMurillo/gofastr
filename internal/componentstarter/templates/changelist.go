package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func ChangeList(ctx context.Context, changes []ui.Change) render.HTML {
	return ui.ChangeList(ui.ChangeListConfig{
		Ctx:     ctx,
		Changes: changes,
	})
}
