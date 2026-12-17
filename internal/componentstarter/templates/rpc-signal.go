package components

import (
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func RPCSignal(endpoint, signal, label, initial string) render.HTML {
	trigger := ui.Button(ui.ButtonConfig{
		Label:   label,
		Variant: ui.ButtonPrimary,
		ExtraAttrs: interactive.Post(endpoint).
			OnSuccess(interactive.SetSignal(signal)).
			OnErrorToast("Request failed").
			Attrs(),
	})
	output := interactive.BindText(
		html.Strong(html.TextConfig{ExtraAttrs: html.Attrs{"role": "status"}}, render.Text(initial)),
		signal,
	)
	return ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter}, trigger, output)
}
