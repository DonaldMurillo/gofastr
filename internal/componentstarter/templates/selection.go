package components

import (
	"context"
	"strconv"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Selection(ctx context.Context, action, actionLabel string, items []ui.SelectOption) render.HTML {
	const formID = "bulk-selection-form"
	rows := make([]render.HTML, 0, len(items))
	for index, item := range items {
		rows = append(rows, ui.Checkbox(ui.ToggleConfig{
			Ctx:        ctx,
			ID:         "selection-" + strconv.Itoa(index),
			Name:       "ids",
			Value:      item.Value,
			Label:      item.Text,
			ExtraAttrs: html.Attrs{"form": formID},
		}))
	}
	return ui.Selection(ui.SelectionConfig{
		Ctx:      ctx,
		Floating: true,
		Form:     formID,
		Bar: ui.Form(ui.FormConfig{
			Ctx:        ctx,
			ID:         formID,
			Action:     action,
			HideSubmit: true,
		}, ui.Button(ui.ButtonConfig{
			Ctx:     ctx,
			Label:   actionLabel,
			Variant: ui.ButtonPrimary,
			Size:    ui.ButtonSizeSmall,
			Type:    "submit",
		})),
		Body: ui.Stack(ui.StackConfig{Gap: ui.GapXS}, rows...),
	})
}
