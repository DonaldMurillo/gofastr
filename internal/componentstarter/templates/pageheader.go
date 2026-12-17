package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func PageHeader(title, subtitle string, actions render.HTML) render.HTML {
	return ui.PageHeader(ui.PageHeaderConfig{
		Title:    title,
		Subtitle: subtitle,
		Actions:  actions,
	})
}
