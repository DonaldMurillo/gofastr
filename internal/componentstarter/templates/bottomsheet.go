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
)

func BottomSheet(name, title string, body component.Component) *widget.Builder {
	titleID := name + "-title"
	return preset.BottomSheet(name).
		Hidden().
		LabelledBy(titleID).
		Slot("body", app.NewContextComponent(func(ctx context.Context) render.HTML {
			content, _ := component.SafeRenderCtx(ctx, body)
			return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
				html.Heading(html.HeadingConfig{Level: 3, ID: titleID}, render.Text(title)),
				content,
				ui.Button(ui.ButtonConfig{
					Ctx:        ctx,
					Label:      "Close",
					Variant:    ui.ButtonSecondary,
					ExtraAttrs: html.Attrs{"data-cui-action": "close"},
				}),
			)
		}))
}
