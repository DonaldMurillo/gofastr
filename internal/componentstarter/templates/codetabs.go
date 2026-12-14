package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func CodeTabs(ctx context.Context, name, label string, samples ...ui.CodeSample) render.HTML {
	return ui.CodeTabs(ui.CodeTabsConfig{
		Ctx:         ctx,
		Name:        name,
		Label:       label,
		LineNumbers: true,
	}, samples...)
}
