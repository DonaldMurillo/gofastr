package main

import (
	"github.com/DonaldMurillo/gofastr/battery/sitesearch"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/componentstarter"
)

func componentSource(slug string) render.HTML {
	source, ok := componentstarter.Source(slug, "main")
	if !ok {
		panic("missing component starter: " + slug)
	}
	return ui.CodeBlock(ui.CodeBlockConfig{
		Label: componentstarter.Filename(slug), Language: "go", Lines: ui.HighlightLines(source, "go"),
		ShowCopy: true, Scroll: true, Wrap: true,
	})
}

func componentCLI(slug string) render.HTML {
	description := "Run this in your Go package to create " + componentstarter.Filename(slug) + "."
	blocks := []render.HTML{ui.CodeBlock(ui.CodeBlockConfig{
		Code: "gofastr new component " + slug, Language: "shell", Filename: "terminal", Label: "Generate " + slug, ShowCopy: true, Wrap: true,
	})}
	if slug == "datatable" {
		description += " It includes the basic table below, without the filters or bulk actions."
	} else {
		blocks = append(blocks, ui.Collapsible(ui.CollapsibleConfig{Summary: "Preview generated Go"}, componentSource(slug)))
	}
	return ui.Section(ui.SectionConfig{Heading: "Generate with the CLI", ID: "generate", Compact: true, Description: description, ExtraAttrs: html.Attrs{sitesearch.IgnoreAttr: "true"}},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM}, blocks...))
}
