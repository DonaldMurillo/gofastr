package ui

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

// PricingCardConfig configures one plan card.
type PricingCardConfig struct {
	Name        string   // plan name, e.g. "Pro"
	Price       string   // headline price, e.g. "$99"
	Period      string   // optional period suffix, e.g. "/mo"
	Description string   // optional one-line pitch under the name
	Features    []string // checked feature list
	CTALabel    string   // CTA button label (defaults to "Choose <Name>" in the reader's language)
	CTAHref     string   // CTA target
	Featured    bool     // highlight as the recommended plan
	ID          string
	// HeadingLevel is the plan-name heading level, 1 to 6 (default 3).
	HeadingLevel int
	Class        string
	// ExtraAttrs lands on the root; class, id and data-cui-* are dropped.
	ExtraAttrs html.Attrs
	// Ctx is the request context the badge and default CTA label are said in.
	Ctx context.Context
}

// PricingCard renders a single plan card. In a ui.Grid that holds only
// plans, the cards of a row align their prices, features and buttons.
func PricingCard(cfg PricingCardConfig) render.HTML {
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	cls := "fui-pricing-card"
	if cfg.Featured {
		cls += " fui-pricing-card--featured"
	}
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}

	level := cfg.HeadingLevel
	if level < 1 || level > 6 {
		level = 3
	}
	head := []render.HTML{
		html.Heading(html.HeadingConfig{Level: level, Class: "fui-pricing-card__name"}, render.Text(cfg.Name)),
	}
	if cfg.Featured {
		head = append([]render.HTML{html.Span(html.TextConfig{Class: "fui-pricing-card__badge"}, render.Text(i18nui.PricingRecommended.Text(ctx)))}, head...)
	}
	if cfg.Description != "" {
		head = append(head, html.Paragraph(html.TextConfig{Class: "fui-pricing-card__desc"}, render.Text(cfg.Description)))
	}

	price := []render.HTML{html.Span(html.TextConfig{Class: "fui-pricing-card__amount"}, render.Text(cfg.Price))}
	if cfg.Period != "" {
		price = append(price, html.Span(html.TextConfig{Class: "fui-pricing-card__period"}, render.Text(cfg.Period)))
	}

	items := make([]render.HTML, 0, len(cfg.Features))
	for _, f := range cfg.Features {
		items = append(items, html.ListItem(html.ListItemConfig{Class: "fui-pricing-card__feature"}, render.Text(f)))
	}

	out := []render.HTML{
		html.Div(html.DivConfig{Class: "fui-pricing-card__head", ExtraAttrs: html.Attrs{"data-cui-internal": ""}}, head...),
		html.Div(html.DivConfig{Class: "fui-pricing-card__price", ExtraAttrs: html.Attrs{"data-cui-internal": ""}}, price...),
	}
	if len(items) > 0 {
		out = append(out, html.UnorderedList(html.ListConfig{Class: "fui-pricing-card__features"}, items...))
	}
	if cfg.CTALabel != "" || cfg.CTAHref != "" {
		label := cfg.CTALabel
		if label == "" {
			label = i18nui.PricingChoose.Text(ctx, map[string]any{"plan": cfg.Name})
		}
		variant := ButtonSecondary
		if cfg.Featured {
			variant = ButtonPrimary
		}
		out = append(out, headless.Own(LinkButton(LinkButtonConfig{Label: label, Href: cfg.CTAHref, Variant: variant, Class: "fui-pricing-card__cta"})))
	}

	return pricingCardStyle.WrapHTML(html.Div(html.DivConfig{
		Class:      cls,
		ID:         cfg.ID,
		ExtraAttrs: html.SafeExtraAttrs(cfg.ExtraAttrs),
	}, out...))
}

var pricingCardStyle = registry.LazyStyle{Name: "ui-pricing-card", CSS: pricingCardCSS}

func pricingCardCSS(_ style.Theme) string {
	return staticCSS("pricingCard.css")
}
