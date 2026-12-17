package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func NotificationBell(ctx context.Context, name, label, href string, unread int, items []ui.NotificationItem) (render.HTML, *widget.Builder) {
	return ui.NotificationBell(ui.NotificationBellConfig{
		Ctx:         ctx,
		Name:        name,
		Label:       label,
		Href:        href,
		UnreadCount: unread,
		Items:       items,
	})
}
