package main

import (
	"context"
	"strings"

	"github.com/DonaldMurillo/gofastr/battery/sitesearch"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/examples/site/docpage"
	"github.com/DonaldMurillo/gofastr/framework/gallery"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func (guide componentGuide) published() bool {
	return len(guide.Examples) > 0 && len(guide.Examples[0].Source) > 0
}

func (guide componentGuide) outline(slug, name string) render.HTML {
	var items []ui.TOCItem
	for index, example := range guide.Examples {
		items = append(items, ui.TOCItem{ID: example.ID, Label: example.Title})
		if index == 0 {
			items = append(items, ui.TOCItem{ID: "generate", Label: "Generate with the CLI"})
		}
	}
	if len(headlessSpecsFor(slug, name)) > 0 {
		items = append(items, ui.TOCItem{ID: "headless", Label: "Headless primitive"})
	}
	return contentsRail(append(items, ui.TOCItem{ID: "reference", Label: "API reference"}, ui.TOCItem{ID: "related", Label: "Related"}))
}

func (guide componentGuide) render(ctx context.Context, screen *ComponentShowcaseScreen) render.HTML {
	entry := screen.Entry
	blocks := []render.HTML{ui.PageHeader(ui.PageHeaderConfig{Title: entry.Name, Subtitle: guide.Use})}
	for index, example := range guide.Examples {
		blocks = append(blocks, example.section(ctx, index == 0))
		if index == 0 && !sitesearch.Indexing(ctx) {
			blocks = append(blocks, componentCLI(entry.Slug))
		}
	}
	if entry.Slug == "button" {
		blocks = append(blocks, screen.registeredBehaviorSection())
	}
	if hs := headlessSection(entry.Slug, entry.Name); hs != "" {
		blocks = append(blocks, hs)
	}
	symbols := guide.Symbols
	if len(symbols) == 0 {
		symbols = []string{entry.Name, entry.Name + "Config"}
	}
	blocks = append(blocks, guideReference(guide.Notes, symbols...), guide.related())
	return ui.Stack(ui.StackConfig{Gap: ui.Gap2XL, Class: docpage.Style.Catalog()}, blocks...)
}

func (example componentExample) section(ctx context.Context, first bool) render.HTML {
	if sitesearch.Indexing(ctx) {
		return ui.Section(ui.SectionConfig{ID: example.ID, Heading: example.Title, Description: example.Description, Compact: true})
	}
	var preview render.HTML
	if example.RenderCtx != nil {
		preview = example.RenderCtx(ctx)
	} else {
		preview = ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true}, example.Demo())
	}
	if example.Fullscreen {
		preview = ui.Fullscreen(ui.FullscreenConfig{
			Title:  example.Title,
			Padded: example.FullscreenPadded,
			Ctx:    ctx,
		}, preview)
	}
	code := guideCode(example.Source...)
	if !first {
		code = ui.Collapsible(ui.CollapsibleConfig{Summary: "View Go code"}, code)
	}
	parts := []render.HTML{preview, code}
	if len(example.Setup) != 0 {
		setup := guideCode(example.Setup...)
		if example.SetupLink.Href != "" {
			setup = ui.Stack(ui.StackConfig{Gap: ui.GapSM}, ui.Link(example.SetupLink), setup)
		}
		parts = append(parts, ui.Collapsible(ui.CollapsibleConfig{Summary: "Setup and supporting Go"}, setup))
	}
	return ui.Section(ui.SectionConfig{ID: example.ID, Heading: example.Title, Description: example.Description, Compact: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD, ExtraAttrs: html.Attrs{sitesearch.IgnoreAttr: "true"}}, parts...))
}

func guideReference(description string, symbols ...string) render.HTML {
	const base = "https://pkg.go.dev/github.com/DonaldMurillo/gofastr/"
	pkgPaths := map[string]string{
		"html":        "core-ui/html",
		"interactive": "core-ui/interactive",
		"preset":      "core-ui/widget/preset",
		"store":       "core-ui/store",
		"widget":      "core-ui/widget",
		"ui":          "framework/ui",
	}
	var links []render.HTML
	for _, name := range symbols {
		pkg, sym, qualified := strings.Cut(name, ".")
		if !qualified {
			pkg, sym = "ui", name
		}
		path, ok := pkgPaths[pkg]
		if !ok {
			path = "framework/ui"
		}
		links = append(links, ui.Link(ui.LinkConfig{Text: pkg + "." + sym, Href: base + path + "#" + sym}))
	}
	return ui.Section(ui.SectionConfig{Heading: "API reference", ID: "reference", Description: description, Compact: true},
		ui.Cluster(ui.ClusterConfig{}, links...))
}

func (guide componentGuide) related() render.HTML {
	var links []render.HTML
	for _, slug := range guide.Related {
		if entry, ok := gallery.Lookup(slug); ok {
			links = append(links, tourLink(entry.Name, "/components/"+slug))
		}
	}
	return ui.Section(ui.SectionConfig{Heading: "Related", ID: "related", Compact: true}, ui.Cluster(ui.ClusterConfig{}, links...))
}
