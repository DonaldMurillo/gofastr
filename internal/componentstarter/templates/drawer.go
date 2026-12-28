package components

import (
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/icons"
)

func Drawer(name, title string, body component.Component) *widget.Builder {
	titleID := name + "-title"
	return preset.Drawer(name).
		Mount(widget.EdgeRight).
		Hidden().
		LabelledBy(titleID).
		Slot("header", app.NewStaticComponent(
			ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD},
				ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter, Justify: ui.JustifyBetween},
					html.Heading(html.HeadingConfig{Level: 3, ID: titleID}, render.Text(title)),
					ui.Button(ui.ButtonConfig{
						Label:      "Close",
						Icon:       icons.Close,
						IconOnly:   true,
						Variant:    ui.ButtonGhost,
						ExtraAttrs: html.Attrs{"data-cui-action": "close"},
					}),
				),
			),
		)).
		Slot("body", body)
}
