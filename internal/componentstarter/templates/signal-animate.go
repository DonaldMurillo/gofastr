package components

import (
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func SignalAnimate(signal, label, cssClass string, content render.HTML) render.HTML {
	toggle := ui.SignalToggle(ui.SignalToggleConfig{
		SignalName: signal,
		Label:      label,
	})
	target := interactive.AnimateOnSignal(
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true}, content),
		signal,
		cssClass,
	)
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD}, toggle, target)
}
