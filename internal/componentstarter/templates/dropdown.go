package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Dropdown(ctx context.Context, label string, content render.HTML) render.HTML {
	return ui.Dropdown(ui.DropdownConfig{
		Ctx:     ctx,
		Label:   label,
		Align:   ui.DropdownStart,
		Content: content,
	})
}
