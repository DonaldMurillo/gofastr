package components

import (
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func ConfirmAction(name, triggerLabel, title, body, rpcPath string) (render.HTML, *widget.Builder) {
	return ui.ConfirmAction(ui.ConfirmActionConfig{
		Name:         name,
		TriggerLabel: triggerLabel,
		Title:        title,
		Body:         body,
		RPCPath:      rpcPath,
	})
}
