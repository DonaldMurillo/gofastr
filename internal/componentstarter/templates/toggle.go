package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Toggle(signalName, label string) render.HTML {
	return ui.SignalToggle(ui.SignalToggleConfig{
		SignalName: signalName,
		Label:      label,
	})
}
