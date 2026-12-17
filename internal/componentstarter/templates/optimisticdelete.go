package components

import (
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func OptimisticDelete(endpoint, signal, itemLabel string, initial render.HTML) render.HTML {
	del := ui.Button(ui.ButtonConfig{
		Label:   "Delete " + itemLabel,
		Variant: ui.ButtonDanger,
		ExtraAttrs: interactive.Delete(endpoint).
			WithConfirmDialog(interactive.Confirm{
				Title:   "Delete " + itemLabel + "?",
				Message: "This permanently removes " + itemLabel + ".",
				Accept:  "Delete",
				Danger:  true,
			}).
			OnSuccess(interactive.SetSignal(signal)).
			OnSuccessToast("Deleted").
			OnErrorToast("Delete failed").
			Attrs(),
	})
	region := interactive.BindHTML(
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true}, initial),
		signal,
	)
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD}, del, region)
}
