package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Hero(title, subtitle, ctaLabel, ctaHref string, media render.HTML) render.HTML {
	var actions []render.HTML
	if ctaLabel != "" && ctaHref != "" {
		actions = []render.HTML{
			ui.LinkButton(ui.LinkButtonConfig{
				Label:   ctaLabel,
				Href:    ctaHref,
				Variant: ui.ButtonPrimary,
			}),
		}
	}
	return ui.Hero(ui.HeroConfig{
		Title:    title,
		Subtitle: subtitle,
		Actions:  actions,
		Media:    media,
	})
}
