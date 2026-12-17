package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Notification(title, body string, variant ui.StatusVariant) render.HTML {
	return ui.Notification(ui.NotificationConfig{
		Title:   title,
		Body:    body,
		Variant: variant,
	})
}
