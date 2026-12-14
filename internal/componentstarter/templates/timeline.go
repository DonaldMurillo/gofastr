package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Timeline(events []ui.TimelineEvent) render.HTML {
	return ui.Timeline(ui.TimelineConfig{
		Events: events,
	})
}
