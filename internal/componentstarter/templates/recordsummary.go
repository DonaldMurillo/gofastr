package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func RecordSummary(eyebrow, title, description string, status, metrics, actions render.HTML) render.HTML {
	return ui.RecordSummary(ui.RecordSummaryConfig{
		HeadingLevel: 2,
		Eyebrow:      eyebrow,
		Title:        title,
		Description:  description,
		Status:       status,
		Metrics:      metrics,
		Actions:      actions,
	})
}
