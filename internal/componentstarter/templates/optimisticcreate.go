package components

import (
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func OptimisticCreate(endpoint, signal, label string, initial render.HTML) render.HTML {
	add := ui.Button(ui.ButtonConfig{
		Label:   label,
		Variant: ui.ButtonPrimary,
		ExtraAttrs: interactive.Post(endpoint).
			OnSuccess(interactive.SetSignal(signal)).
			OnErrorToast("Could not create item").
			Attrs(),
	})
	region := interactive.BindHTML(
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true}, initial),
		signal,
	)
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD}, add, region)
}
