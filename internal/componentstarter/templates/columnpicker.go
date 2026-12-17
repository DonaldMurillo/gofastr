package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func ColumnPicker(ctx context.Context, resetHref string, columns []ui.ColumnChoice) render.HTML {
	return ui.ColumnPicker(ui.ColumnPickerConfig{
		Ctx:        ctx,
		ID:         "column-picker",
		Label:      "Columns",
		ResetHref:  resetHref,
		ResetLabel: "Reset",
		Columns:    columns,
	})
}
