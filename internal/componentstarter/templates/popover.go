package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/icons"
)

func Popover(name, title string, body component.Component) *widget.Builder {
	titleID := name + "-title"
	return preset.Popover(name).
		Hidden().
		LabelledBy(titleID).
		Slot("body", app.NewContextComponent(func(ctx context.Context) render.HTML {
			var bodyHTML render.HTML
			if cc, ok := body.(component.ContextComponent); ok {
				bodyHTML = cc.RenderCtx(ctx)
			} else if body != nil {
				bodyHTML = body.Render()
			}
			return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
				ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter, Justify: ui.JustifyBetween, NoWrap: true},
					html.Heading(html.HeadingConfig{Level: 3, ID: titleID}, render.Text(title)),
					ui.Button(ui.ButtonConfig{
						Ctx:        ctx,
						Label:      "Close",
						Icon:       icons.Close,
						IconOnly:   true,
						Variant:    ui.ButtonGhost,
						ExtraAttrs: html.Attrs{"data-cui-action": "close"},
					}),
				),
				bodyHTML,
			)
		}))
}

func PopoverTrigger(label, name, anchor string) render.HTML {
	if anchor == "" {
		anchor = "bottom"
	}
	return ui.Button(ui.ButtonConfig{
		Label:   label,
		Variant: ui.ButtonSecondary,
		ExtraAttrs: html.Attrs{
			"data-cui-open":           name,
			"data-cui-popover-anchor": anchor,
		},
	})
}
