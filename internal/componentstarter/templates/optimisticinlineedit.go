package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func OptimisticInlineEdit(ctx context.Context, endpoint, signal, name, label, value string) render.HTML {
	form := ui.Form(ui.FormConfig{
		Action:      endpoint,
		SubmitLabel: "Save",
		Ctx:         ctx,
		ExtraAttrs: interactive.Patch(endpoint).
			OnSuccess(interactive.SetSignal(signal)).
			OnSuccessToast("Saved").
			Attrs(),
	},
		ui.TextField(ui.TextFieldConfig{
			Ctx:      ctx,
			Name:     name,
			Label:    label,
			Value:    value,
			Required: true,
		}),
	)
	current := interactive.BindText(
		html.Strong(html.TextConfig{ExtraAttrs: html.Attrs{"role": "status"}}, render.Text(value)),
		signal,
	)
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM}, form, current)
}
