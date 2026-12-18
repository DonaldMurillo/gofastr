package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func StatusBadge(label string, variant ui.StatusVariant) render.HTML {
	return ui.StatusBadge(ui.StatusBadgeConfig{
		Label:   label,
		Variant: variant,
		Dot:     true,
	})
}
