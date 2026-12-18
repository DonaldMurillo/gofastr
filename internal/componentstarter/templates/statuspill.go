package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func StatusPill(label string, tone ui.StatusPillTone) render.HTML {
	return ui.StatusPill(ui.StatusPillConfig{
		Label: label,
		Tone:  tone,
		Dot:   true,
	})
}
