package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Selection(ctx context.Context, action, actionLabel string, items []ui.SelectOption) render.HTML {
	sel := ui.SelectionConfig{
		Ctx:      ctx,
		Floating: true,
		Form:     "bulk-selection-form",
		Name:     "ids",
	}
	rows := make([]render.HTML, 0, len(items))
	for _, item := range items {
		rows = append(rows, sel.Checkbox(item.Value, item.Text))
	}
	sel.Bar = ui.Form(ui.FormConfig{
		Ctx:        ctx,
		ID:         sel.Form,
		Action:     action,
		HideSubmit: true,
	}, ui.Button(ui.ButtonConfig{
		Ctx:     ctx,
		Label:   actionLabel,
		Variant: ui.ButtonPrimary,
		Size:    ui.ButtonSizeSmall,
		Type:    "submit",
	}))
	sel.Body = ui.Stack(ui.StackConfig{Gap: ui.GapXS}, rows...)
	return ui.Selection(sel)
}
