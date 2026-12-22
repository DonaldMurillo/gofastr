package ui

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

// ConsentCategory is one row of a consent form: a cookie or script
// category the visitor can grant.
type ConsentCategory struct {
	// Name is the field suffix: the box posts grant.<Name>=1.
	Name, Label, Help string
	Checked           bool
	// Locked renders the box checked and disabled, for strictly
	// necessary cookies that need no consent.
	Locked bool
}

// ConsentBannerConfig configures ConsentBanner and ConsentSettings.
type ConsentBannerConfig struct {
	// Ctx carries the request's CSRF token and locale.
	Ctx         context.Context
	Title, Body string
	// PolicyHref is the cookie policy page; PolicyLabel words its link.
	PolicyHref, PolicyLabel string
	// Action is the POST target; Return is the same-origin path its
	// answer redirects to.
	Action, Return string
	// From names the saved choice the form shows, posted as "from", so
	// the endpoint can tell a save made from an outdated form. Optional.
	From string
	// Policy names the policy version the form shows, posted as "policy",
	// so the endpoint can refuse a grant made for another. Optional.
	Policy     string
	Categories []ConsentCategory
	// Notice renders one acknowledging button and no categories.
	Notice bool
	// ExtraAttrs reach the root element;
	// class, id, style and data-cui-* are dropped.
	ExtraAttrs html.Attrs
}

// ConsentBanner renders a cookie banner. In consent mode it is a region
// named by its title with Reject all and Accept all side by side and a
// Choose cookies disclosure; in notice mode it is a strip Banner with
// one OK button. Nothing takes focus and nothing traps it.
func ConsentBanner(cfg ConsentBannerConfig) render.HTML {
	ctx := consentCheck("ConsentBanner", &cfg)
	if cfg.Notice {
		ack := consentForm(ctx, cfg, consentButton(ctx, i18nui.ConsentOK.Text(ctx), "ack", ButtonSecondary))
		return Banner(BannerConfig{
			Ctx:    ctx,
			Title:  cfg.Title,
			Body:   cfg.Body,
			Strip:  true,
			Action: render.Join(headless.Own(consentPolicyLink(ctx, cfg)), ack),

			ExtraAttrs: html.SafeExtraAttrs(cfg.ExtraAttrs, "style"),
		})
	}
	boxes := consentBoxes(cfg)
	boxes = append(boxes, consentButton(ctx, i18nui.ConsentSave.Text(ctx), "save", ButtonSecondary))
	// The boxes have a form of their own: Enter in a form presses its first
	// button, which must be Save choices there, not Reject all.
	return consentCard(ctx, cfg, render.Join(
		consentForm(ctx, cfg, consentChoiceRow(ctx)),
		Collapsible(CollapsibleConfig{Summary: i18nui.ConsentChoose.Text(ctx)},
			consentForm(ctx, cfg, Stack(StackConfig{Gap: GapSM}, boxes...))),
	))
}

// ConsentSettings renders the settings form a cookie policy page holds:
// every category open and ticked as chosen, Save choices first, so Enter
// saves what is ticked, then Reject all and Accept all. It has no notice
// mode: there is nothing to choose.
func ConsentSettings(cfg ConsentBannerConfig) render.HTML {
	ctx := consentCheck("ConsentSettings", &cfg)
	if cfg.Notice {
		panic("ui: ConsentSettings has no notice mode; a notice offers no choice to change")
	}
	boxes := consentBoxes(cfg)
	form := consentForm(ctx, cfg,
		Stack(StackConfig{Gap: GapSM}, boxes...),
		Cluster(ClusterConfig{Gap: GapMD},
			consentButton(ctx, i18nui.ConsentSave.Text(ctx), "save", ButtonPrimary),
			consentButton(ctx, i18nui.ConsentReject.Text(ctx), "reject", ButtonSecondary),
			consentButton(ctx, i18nui.ConsentAccept.Text(ctx), "accept", ButtonSecondary),
		),
	)
	return consentRoot(cfg, Section(SectionConfig{Ctx: ctx, Heading: cfg.Title, Description: cfg.Body, Compact: true}, form))
}

func consentCheck(fn string, cfg *ConsentBannerConfig) context.Context {
	switch {
	case cfg.Title == "":
		panic("ui: " + fn + " requires Title")
	case cfg.Action == "":
		panic("ui: " + fn + " requires Action, the POST target")
	case cfg.PolicyHref == "":
		panic("ui: " + fn + " requires PolicyHref; a cookie banner links its policy")
	case cfg.Notice && len(cfg.Categories) > 0:
		panic("ui: " + fn + " with Notice takes no Categories; a notice offers no choice")
	}
	if cfg.Ctx == nil {
		cfg.Ctx = context.Background()
	}
	return cfg.Ctx
}

// consentCard keeps the policy link in the sentence it belongs to.
func consentCard(ctx context.Context, cfg ConsentBannerConfig, form render.HTML) render.HTML {
	about := consentPolicyLink(ctx, cfg)
	if cfg.Body != "" {
		about = render.Join(render.Text(cfg.Body+" "), about)
	}
	return consentRoot(cfg, Card(CardConfig{Variant: CardOutlined},
		Section(SectionConfig{Ctx: ctx, Heading: cfg.Title, DescriptionHTML: about, Compact: true}, form)))
}

// consentRoot is the element an owner places; all of inner is the
// component's own markup.
func consentRoot(cfg ConsentBannerConfig, inner render.HTML) render.HTML {
	return html.Div(html.DivConfig{ExtraAttrs: html.SafeExtraAttrs(cfg.ExtraAttrs, "style")}, headless.Own(inner))
}

func consentPolicyLink(ctx context.Context, cfg ConsentBannerConfig) render.HTML {
	label := cfg.PolicyLabel
	if label == "" {
		label = i18nui.ConsentPolicy.Text(ctx)
	}
	return Link(LinkConfig{Href: cfg.PolicyHref, Text: label})
}

// consentChoiceRow is Reject all then Accept all, one variant and size,
// so refusing is as easy to find and press as accepting.
func consentChoiceRow(ctx context.Context) render.HTML {
	return Cluster(ClusterConfig{Gap: GapMD},
		consentButton(ctx, i18nui.ConsentReject.Text(ctx), "reject", ButtonSecondary),
		consentButton(ctx, i18nui.ConsentAccept.Text(ctx), "accept", ButtonSecondary),
	)
}

func consentButton(ctx context.Context, label, value string, v ButtonVariant) render.HTML {
	return Button(ButtonConfig{Ctx: ctx, Label: label, Type: "submit", Variant: v,
		ExtraAttrs: html.Attrs{"name": "choice", "value": value}})
}

func consentBoxes(cfg ConsentBannerConfig) []render.HTML {
	out := make([]render.HTML, 0, len(cfg.Categories)+1)
	for _, c := range cfg.Categories {
		out = append(out, Checkbox(ToggleConfig{
			Ctx:      cfg.Ctx,
			Name:     "grant." + c.Name,
			Label:    c.Label,
			Value:    "1",
			Help:     c.Help,
			Checked:  c.Checked || c.Locked,
			Disabled: c.Locked,
		}))
	}
	return out
}

// consentForm posts as a document, never through the runtime: a queued
// request can lose a later Reject to an earlier Accept.
func consentForm(ctx context.Context, cfg ConsentBannerConfig, body ...render.HTML) render.HTML {
	fields := []render.HTML{html.Input(html.InputConfig{Type: "hidden", Name: "return", Value: cfg.Return})}
	for _, f := range [][2]string{{"from", cfg.From}, {"policy", cfg.Policy}} {
		if f[1] != "" {
			fields = append(fields, html.Input(html.InputConfig{Type: "hidden", Name: f[0], Value: f[1]}))
		}
	}
	return headless.Own(Form(FormConfig{Ctx: ctx, Action: cfg.Action, HideSubmit: true}, append(fields, body...)...))
}
