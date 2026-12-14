package main

import (
	"cmp"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

const (
	invoicePath = "/components/datatable"
	bulkForm    = "invoice-bulk"
	selectedIDs = "selected"
)

type invoice struct {
	number, customer, due, status string
	cents                         int
}

func invoices() []invoice {
	return []invoice{
		{"1048", "North Pier", "Dec 22", "Open", 125000},
		{"1047", "Juniper Co.", "Dec 18", "Paid", 47500},
		{"1046", "Studio K", "Dec 08", "Overdue", 238050},
		{"1045", "Marble Press", "Dec 16", "Open", 84500},
		{"1044", "Cedar Mill", "Dec 11", "Paid", 32000},
		{"1043", "Larch Works", "Dec 20", "Open", 179900},
		{"1042", "Atlas Coffee", "Dec 02", "Overdue", 19000},
		{"1041", "Cedar Mill", "Dec 06", "Paid", 93000},
		{"1040", "Marble Press", "Dec 15", "Paid", 8500},
		{"1039", "North Pier", "Dec 04", "Paid", 115000},
		{"1038", "Studio K", "Dec 01", "Overdue", 59500},
		{"1037", "Rowan Labs", "Dec 03", "Paid", 72050},
	}
}

func invoiceAmount(cents int) string {
	dollars := strconv.Itoa(cents / 100)
	for pos := len(dollars) - 3; pos > 0; pos -= 3 {
		dollars = dollars[:pos] + "," + dollars[pos:]
	}
	return fmt.Sprintf("$%s.%02d", dollars, cents%100)
}

func invoiceColumns(query url.Values) []ui.ColumnOf[invoice] {
	detail := invoicePath + "?" + query.Encode() + "&invoice="
	return []ui.ColumnOf[invoice]{
		ui.HTMLColumn(ui.Column{Header: "Select this page", SelectAll: selectedIDs, Fit: true, Phone: ui.PhoneLead},
			func(item invoice) render.HTML {
				return ui.Checkbox(ui.ToggleConfig{
					Name: selectedIDs, Value: item.number, ID: "invoice-pick-" + item.number,
					Label: "Select invoice #" + item.number, LabelHidden: true,
					ExtraAttrs: html.Attrs{"form": bulkForm},
				})
			}),
		ui.HTMLColumn(ui.Column{Key: "customer", Header: "Customer", RowHeader: true, Sortable: true, Phone: ui.PhoneTitle},
			func(item invoice) render.HTML {
				return ui.Link(ui.LinkConfig{
					Text: item.customer, Variant: ui.LinkTitle, Href: detail + item.number,
					ExtraAttrs: html.Attrs{"aria-label": item.customer + ", view invoice #" + item.number},
				})
			}),
		ui.TextColumn(ui.Column{Key: "number", Header: "Invoice", Sortable: true, Phone: ui.PhoneSubtitle},
			func(item invoice) string { return "#" + item.number }),
		ui.TextColumn(ui.Column{Key: "due", Header: "Due date", Sortable: true},
			func(item invoice) string { return item.due }),
		ui.HTMLColumn(ui.Column{Key: "amount", Header: "Amount", Align: "end", Sortable: true, Phone: ui.PhoneEnd}, invoiceBalance),
	}
}

func invoiceBalance(item invoice) render.HTML {
	return ui.Stack(ui.StackConfig{Align: ui.AlignEnd, Gap: ui.GapXS},
		html.Strong(html.TextConfig{}, render.Text(invoiceAmount(item.cents))),
		invoiceStatus(item.status))
}

func invoiceStatus(status string) render.HTML {
	tones := map[string]ui.StatusVariant{"Paid": ui.StatusSuccess, "Open": ui.StatusInfo, "Overdue": ui.StatusDanger}
	return ui.StatusBadge(ui.StatusBadgeConfig{Label: status, Variant: tones[status]})
}

func invoiceFilters(query url.Values) render.HTML {
	return ui.FilterToolbar(ui.FilterToolbarConfig{
		ID: "invoice-filters", Action: invoicePath, Label: "Filters",
		ClientNavigation: true, Compact: true, Dropdown: true,
		Search: &ui.FilterSearch{Name: "q", Value: query.Get("q"), Label: "Search invoices", Placeholder: "Search"},
		Facets: []ui.Facet{{Name: "status", Label: "Status", Value: query.Get("status"), Options: []ui.FacetOption{
			{Label: "All statuses"}, {Label: "Paid", Value: "Paid"}, {Label: "Open", Value: "Open"}, {Label: "Overdue", Value: "Overdue"},
		}}},
		SortName: "order", SortValue: query.Get("sort") + "-" + query.Get("dir"),
		Sort: []ui.SortOption{
			{Label: "Newest first", Value: "number-desc"}, {Label: "Oldest first", Value: "number-asc"},
			{Label: "Highest amount", Value: "amount-desc"}, {Label: "Lowest amount", Value: "amount-asc"},
			{Label: "Due soonest", Value: "due-asc"}, {Label: "Due latest", Value: "due-desc"},
			{Label: "Customer A–Z", Value: "customer-asc"}, {Label: "Customer Z–A", Value: "customer-desc"},
		},
	})
}

func invoiceResults(input url.Values) ([]invoice, url.Values) {
	key, direction := input.Get("sort"), input.Get("dir")
	if order := input.Get("order"); order != "" {
		key, direction, _ = strings.Cut(order, "-")
	}
	if !slices.Contains([]string{"amount", "customer", "due", "number"}, key) {
		key, direction = "number", "desc"
	}
	if direction != "desc" {
		direction = "asc"
	}
	query := url.Values{"sort": {key}, "dir": {direction}}
	status := input.Get("status")
	if slices.Contains([]string{"Open", "Paid", "Overdue"}, status) {
		query.Set("status", status)
	}
	search := strings.TrimSpace(input.Get("q"))
	if search != "" {
		query.Set("q", search)
	}
	items := slices.DeleteFunc(invoices(), func(item invoice) bool {
		return query.Has("status") && item.status != status ||
			!strings.Contains(strings.ToLower(item.customer+" #"+item.number), strings.ToLower(search))
	})
	slices.SortStableFunc(items, func(left, right invoice) int {
		if direction == "desc" {
			left, right = right, left
		}
		switch key {
		case "amount":
			return cmp.Compare(left.cents, right.cents)
		case "customer":
			return cmp.Compare(left.customer, right.customer)
		case "due":
			return cmp.Compare(left.due, right.due)
		default:
			return cmp.Compare(left.number, right.number)
		}
	})
	return items, query
}

func invoiceTable(input url.Values) render.HTML {
	const size = 5
	items, query := invoiceResults(input)
	pages := max(1, (len(items)+size-1)/size)
	page, _ := strconv.Atoi(input.Get("p"))
	page = min(pages, max(1, page))
	start := (page - 1) * size
	end := min(start+size, len(items))
	window := items[start:end]
	current := maps.Clone(query)
	current.Set("p", strconv.Itoa(page))
	if review := invoiceReview(window, input, current); review != "" {
		return review
	}
	config := ui.DataTableConfig{
		ID: "invoice-table", Caption: "Invoices", CaptionHidden: true,
		Responsive: ui.ResponsiveRows,
		Path:       invoicePath, Query: query, SortBy: query.Get("sort"), SortDir: ui.SortDir(query.Get("dir")),
		Empty: emptyInvoices(),
	}
	if len(window) > 0 {
		config.Summary = fmt.Sprintf("%d–%d of %d", start+1, end, len(items))
	}
	if pages > 1 {
		config.Pagination = &ui.PaginationConfig{Page: page, Pages: pages, Path: invoicePath, Query: query, AriaLabel: "Invoice pages", PrevLabel: "Prev"}
	}
	table := ui.DataTable(config, window, invoiceColumns(current)...)
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG}, invoiceFilters(query), invoiceSelection(table, current))
}

func invoiceSelection(table render.HTML, query url.Values) render.HTML {
	var fields []render.HTML
	for _, key := range []string{"q", "status", "sort", "dir", "p"} {
		if query.Has(key) {
			fields = append(fields, html.Input(html.InputConfig{Type: "hidden", Name: key, Value: query.Get(key)}))
		}
	}
	fields = append(fields, ui.Button(ui.ButtonConfig{Type: "submit", Label: "Total selected", Size: ui.ButtonSizeSmall}))
	return ui.Selection(ui.SelectionConfig{
		Body: table, Form: bulkForm, Floating: true,
		Bar: html.Form(html.FormConfig{ID: bulkForm, Method: "GET", Action: invoicePath, ExtraAttrs: html.Attrs{"data-cui-spa": ""}}, fields...),
	})
}

func invoiceReview(window []invoice, input, current url.Values) render.HTML {
	back := ui.LinkButton(ui.LinkButtonConfig{Label: "Back to invoices", Href: invoicePath + "?" + current.Encode(), Variant: ui.ButtonSecondary})
	var selected []invoice
	total := 0
	for _, item := range window {
		if input.Get("invoice") == item.number {
			return ui.RecordSummary(ui.RecordSummaryConfig{
				ID: "invoice-detail", HeadingLevel: 2, Title: item.customer,
				Eyebrow: "Invoice #" + item.number, Description: "Due " + item.due + ", 2026",
				Status: invoiceStatus(item.status), Highlight: html.Strong(html.TextConfig{}, render.Text(invoiceAmount(item.cents))), Footer: back,
			})
		}
		if slices.Contains(input[selectedIDs], item.number) {
			selected = append(selected, item)
			total += item.cents
		}
	}
	if len(selected) == 0 {
		return ""
	}
	label := "1 invoice"
	if len(selected) > 1 {
		label = fmt.Sprintf("%d invoices", len(selected))
	}
	return ui.Section(ui.SectionConfig{ID: "invoice-review", Heading: label + " · " + invoiceAmount(total), Compact: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapLG}, basicInvoices(selected), ui.Cluster(ui.ClusterConfig{}, back)))
}

func emptyInvoices() ui.EmptyStateConfig {
	return ui.EmptyStateConfig{
		Title: "No matching invoices", HeadingLevel: 2,
		Action: ui.LinkButton(ui.LinkButtonConfig{Href: invoicePath, Label: "Clear filters", Variant: ui.ButtonSecondary}),
	}
}

func invoiceStates() render.HTML {
	empty := emptyInvoices()
	empty.HeadingLevel = 3
	return ui.Tabs(ui.TabsConfig{SignalName: "invoice-states", Tabs: []ui.TabItem{
		{Label: "Empty", Content: ui.EmptyState(empty)},
		{Label: "Loading", Content: ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter},
			ui.Spinner(ui.SpinnerConfig{Inline: true, Size: ui.SpinnerSm}), render.Text("Loading invoices…"))},
		{Label: "Error", Content: ui.Callout(ui.CalloutConfig{
			Title: "Couldn’t load invoices", Variant: ui.StatusDanger, Standing: true,
		}, ui.LinkButton(ui.LinkButtonConfig{Label: "Try again", Href: invoicePath + "?p=1", Variant: ui.ButtonSecondary}))},
	}})
}
