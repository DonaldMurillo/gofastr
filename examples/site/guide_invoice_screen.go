package main

import (
	"context"
	_ "embed"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/examples/site/docpage"
	"github.com/DonaldMurillo/gofastr/framework/gallery"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/componentstarter/templates"
)

//go:embed guide_invoices.go
var invoiceSource string

func basicInvoices(items []invoice) render.HTML {
	rows := make([]components.InvoiceRow, len(items))
	for index, item := range items {
		rows[index] = components.InvoiceRow{Customer: item.customer, Amount: invoiceAmount(item.cents)}
	}
	return components.DataTable(rows)
}

func invoiceExample(start, end string) render.HTML {
	source := invoiceSource
	if start != "" {
		source = source[strings.Index(source, "func "+start+"("):]
	}
	if end != "" {
		source, _, _ = strings.Cut(source, "\nfunc "+end+"(")
	}
	return ui.CodeBlock(ui.CodeBlockConfig{
		Filename: "invoices.go", ShowCopy: true, Wrap: true, Scroll: true,
		Lines: ui.HighlightLines(strings.TrimSpace(source), "go"),
	})
}

func invoiceGuide(ctx context.Context) render.HTML {
	guide := tableGuides["datatable"]
	var topics []render.HTML
	for _, topic := range []struct{ title, start, end string }{
		{"Sample data and formatting", "", "invoiceColumns"},
		{"Columns and phone rows", "invoiceColumns", "invoiceFilters"},
		{"Search, status and sort order", "invoiceFilters", "invoiceTable"},
		{"Sorting and pagination", "invoiceTable", "invoiceSelection"},
		{"Row links and bulk actions", "invoiceSelection", "emptyInvoices"},
	} {
		topics = append(topics, ui.Collapsible(ui.CollapsibleConfig{Summary: topic.title}, invoiceExample(topic.start, topic.end)))
	}
	const docs = "https://pkg.go.dev/github.com/DonaldMurillo/gofastr/framework/ui#"
	var links []render.HTML
	for _, name := range []string{"DataTable", "DataTableConfig", "TextColumn", "HTMLColumn", "Column", "ColumnOf", "PhoneSlot", "DataTableRows", "Row"} {
		links = append(links, ui.Link(ui.LinkConfig{Text: "ui." + name, Href: docs + name}))
	}
	var related []render.HTML
	for _, slug := range guide.Related {
		if entry, ok := gallery.Lookup(slug); ok {
			related = append(related, tourLink(entry.Name, "/components/"+slug))
		}
	}
	return ui.Stack(ui.StackConfig{Gap: ui.Gap2XL, Class: docpage.Style.Catalog()},
		ui.Stack(ui.StackConfig{Gap: ui.GapLG},
			ui.PageHeader(ui.PageHeaderConfig{Title: "DataTable", Subtitle: guide.Use}),
			invoiceTable(app.QueryFromContext(ctx))),
		componentCLI("datatable"),
		ui.Section(ui.SectionConfig{Heading: "Basic table", ID: "example", Compact: true,
			Description: "TextColumn escapes the value you return. Use HTMLColumn for a link, checkbox or badge."},
			ui.Stack(ui.StackConfig{Gap: ui.GapMD}, basicInvoices(invoices()[:3]), componentSource("datatable"))),
		ui.Section(ui.SectionConfig{Heading: "Building the invoice list", ID: "phone", Compact: true, Description: guide.Notes},
			ui.Stack(ui.StackConfig{Gap: ui.GapSM}, topics...)),
		ui.Section(ui.SectionConfig{Heading: "Table states", ID: "states", Compact: true,
			Description: "An empty search needs a way to clear filters. A failed request needs a retry."},
			ui.Stack(ui.StackConfig{Gap: ui.GapMD}, invoiceStates(),
				ui.Collapsible(ui.CollapsibleConfig{Summary: "View Go code"}, invoiceExample("emptyInvoices", "")))),
		ui.Section(ui.SectionConfig{Heading: "API reference", ID: "reference", Compact: true,
			Description: "Use DataTable for a slice of Go records. If the columns come from a schema or you need explicit row IDs, pass columns and rows to DataTableRows."},
			ui.Cluster(ui.ClusterConfig{}, links...)),
		ui.Section(ui.SectionConfig{Heading: "Related", ID: "related", Compact: true}, ui.Cluster(ui.ClusterConfig{}, related...)),
	)
}
