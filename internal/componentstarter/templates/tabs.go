package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Tabs(ctx context.Context, signalName string, tabs ...ui.TabItem) render.HTML {
	return ui.Tabs(ui.TabsConfig{
		Ctx:        ctx,
		SignalName: signalName,
		StateAttrs: true,
		Tabs:       tabs,
	})
}
