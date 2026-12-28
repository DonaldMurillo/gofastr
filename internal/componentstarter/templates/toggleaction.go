package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func ToggleAction(endpoint, untoggleEndpoint, idleLabel, committedLabel string, committed bool) render.HTML {
	return ui.ToggleAction(ui.ToggleActionConfig{
		Endpoint:         endpoint,
		UntoggleEndpoint: untoggleEndpoint,
		IdleLabel:        idleLabel,
		CommittedLabel:   committedLabel,
		Committed:        committed,
		Variant:          ui.ButtonSecondary,
	})
}
