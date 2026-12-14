package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func EmptyState(title, description string, action render.HTML) render.HTML {
	return ui.EmptyState(ui.EmptyStateConfig{
		Title:        title,
		Description:  description,
		HeadingLevel: 3,
		Action:       action,
	})
}
