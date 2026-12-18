package components

import (
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func RPCOpenWidget(endpoint, widgetName, label string) render.HTML {
	return ui.Button(ui.ButtonConfig{
		Label:   label,
		Variant: ui.ButtonPrimary,
		ExtraAttrs: interactive.Post(endpoint).
			OnSuccess(interactive.OpenWidget(widgetName)).
			OnErrorToast("Action failed").
			Attrs(),
	})
}
