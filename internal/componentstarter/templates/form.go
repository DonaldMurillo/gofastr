package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Form(ctx context.Context, action string, errs ui.FieldErrors, fields ...render.HTML) render.HTML {
	return ui.Form(ui.FormConfig{
		ID:          "record-form",
		Action:      action,
		Ctx:         ctx,
		Errors:      errs,
		SubmitLabel: "Save",
	}, fields...)
}
