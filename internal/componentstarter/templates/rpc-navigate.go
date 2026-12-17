package components

import (
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func RPCNavigate(endpoint, destination, label, successToast string) render.HTML {
	action := interactive.Post(endpoint).
		OnSuccess(interactive.Navigate(destination)).
		OnErrorToast("Action failed")
	if successToast != "" {
		action = action.OnSuccessToast(successToast)
	}
	return ui.Button(ui.ButtonConfig{
		Label:      label,
		Variant:    ui.ButtonPrimary,
		ExtraAttrs: action.Attrs(),
	})
}
