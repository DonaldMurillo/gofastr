package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func OptimisticAction(endpoint, idleLabel, successLabel string) render.HTML {
	return ui.OptimisticAction(ui.OptimisticActionConfig{
		Endpoint:     endpoint,
		IdleLabel:    idleLabel,
		SuccessLabel: successLabel,
		Variant:      ui.ButtonPrimary,
	})
}
