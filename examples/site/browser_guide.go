package main

import (
	"context"
	_ "embed"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

//go:embed behavior_browser_guide.js
var browserGuideJS string

var _ = registry.RegisterBehavior("site-browser-guide", browserGuideJS, registry.Markers("[data-site-browser-guide]"))

func browserGuide(source string) render.HTML {
	return browserGuideCtx(context.Background(), source)
}

func browserGuideCtx(ctx context.Context, source string) render.HTML {
	intro, rest, inspector := strings.Cut(source, "<!-- browser-inspector -->")
	concepts, rest, capture := strings.Cut(rest, "<!-- browser-response -->")
	response, rest, example := strings.Cut(rest, "<!-- browser-example -->")
	layout, updates, tail := strings.Cut(rest, "<!-- browser-updates -->")
	markdown := func(text string) render.HTML {
		return ui.Markdown(ui.MarkdownConfig{Ctx: ctx, Source: strings.TrimSpace(text)})
	}
	if !inspector || !capture || !example || !tail {
		return markdown(source)
	}
	disclosure := func(id, text string) render.HTML {
		title, body, _ := strings.Cut(strings.TrimSpace(text), "\n")
		return ui.Collapsible(ui.CollapsibleConfig{ID: id, Summary: strings.TrimPrefix(title, "### ")}, markdown(body))
	}
	return ui.Stack(ui.StackConfig{ID: "browser-guide", Gap: ui.GapLG},
		markdown(intro),
		ui.Callout(ui.CalloutConfig{Title: "In this tab", Variant: ui.StatusNeutral},
			html.Span(html.TextConfig{ExtraAttrs: html.Attrs{
				"role": "status", "data-site-browser-guide": headless.DatePickerBehaviorName,
				"data-site-browser-guide-rail": siteRailID,
			}}, render.Text("Enable JavaScript to inspect module requests."))),
		markdown(concepts),
		ui.Stack(ui.StackConfig{Gap: ui.GapNone},
			disclosure("inspect-the-response", response),
			disclosure("try-a-shared-layout", layout)),
		markdown(updates),
	)
}
