package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func RPCFormSignal(ctx context.Context, endpoint, signal, fieldName, fieldLabel, submitLabel string) render.HTML {
	form := ui.Form(ui.FormConfig{
		Action:      endpoint,
		SubmitLabel: submitLabel,
		Ctx:         ctx,
		ExtraAttrs: interactive.Post(endpoint).
			OnSuccess(
				interactive.SetSignal(signal),
				interactive.ResetForm(),
			).
			Attrs(),
	},
		ui.TextField(ui.TextFieldConfig{
			Ctx:      ctx,
			Name:     fieldName,
			Label:    fieldLabel,
			Required: true,
		}),
	)
	status := interactive.BindText(
		html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"role": "status"}}),
		signal,
	)
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD}, form, status)
}
