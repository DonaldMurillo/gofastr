package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func ValidationSummary(ctx context.Context, errs ui.FieldErrors, labels map[string]string) render.HTML {
	return ui.ValidationSummary(ui.ValidationSummaryConfig{
		ID:          "validation-summary",
		Ctx:         ctx,
		Errors:      errs,
		FieldLabels: labels,
	})
}
