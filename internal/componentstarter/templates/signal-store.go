package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func SignalStore(ctx context.Context, slice *store.Slice[string], choices []string) render.HTML {
	buttons := make([]render.HTML, 0, len(choices)+1)
	for _, choice := range choices {
		buttons = append(buttons, interactive.SetLocal(
			ui.Button(ui.ButtonConfig{Label: choice, Variant: ui.ButtonSecondary}),
			slice.Name(),
			choice,
		))
	}
	buttons = append(buttons, interactive.SetLocal(
		ui.Button(ui.ButtonConfig{Label: "Reset", Variant: ui.ButtonGhost}),
		slice.Name(),
		slice.Default(),
	))
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Cluster(ui.ClusterConfig{}, buttons...),
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true},
			html.Paragraph(html.TextConfig{}, render.Text("Selected: "), slice.Bind(ctx, "strong", nil)),
		),
	)
}
