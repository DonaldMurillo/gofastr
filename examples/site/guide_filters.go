package main

import (
	"context"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

const (
	filterToolbarPath = "/components/filtertoolbar"
	filterChipPath    = "/components/filterchipbar"
	filterRowsPath    = "/components/filterrows"
	filterChipSignal  = "invoice-filter-chips"
)

var filterSorts = []ui.SortOption{
	{Label: "Newest first", Value: "number-desc"},
	{Label: "Highest amount", Value: "amount-desc"},
	{Label: "Lowest amount", Value: "amount-asc"},
	{Label: "Due soonest", Value: "due-asc"},
	{Label: "Customer A–Z", Value: "customer-asc"},
}

func guideFilterToolbar(ctx context.Context) render.HTML {
	items, query := filterInvoiceResults(app.QueryFromContext(ctx))
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		filterInvoiceToolbar("filter-toolbar-demo", filterToolbarPath, query),
		ui.DetailList(ui.DetailListConfig{Inline: true, Items: []ui.DetailItem{
			{Label: "q", Value: filterQueryValue(query, "q")},
			{Label: "status", Value: filterQueryValue(query, "status")},
			{Label: "order", Value: filterQueryValue(query, "order")},
		}}),
		filterInvoiceList("filter-toolbar-results", items, filterToolbarPath),
	)
}

func guideFilterChipBar(ctx context.Context) render.HTML {
	parts := filterChipParts(filterChipResults(app.QueryFromContext(ctx)))
	return interactive.BindHTML(ui.Stack(ui.StackConfig{Gap: ui.GapMD}, parts...), filterChipSignal)
}

func guideFilterRows(ctx context.Context) render.HTML {
	conditions := filterInvoiceConditions(app.QueryFromContext(ctx))
	var rows []ui.FilterRow
	items := invoices()
	for _, condition := range conditions {
		rows = append(rows, condition.row)
		if condition.match != nil {
			items = slices.DeleteFunc(items, func(item invoice) bool { return !condition.match(item) })
		}
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		ui.FilterToolbar(ui.FilterToolbarConfig{
			ID: "filter-rows-toolbar", Action: filterRowsPath, Label: "Invoice conditions", ClientNavigation: true,
			ApplyLabel: "Apply conditions", Extra: []render.HTML{filterRowsControl(rows)},
		}),
		filterConditionTable(conditions),
		filterInvoiceList("filter-rows-results", items, filterRowsPath+"?field="),
	)
}

func registerGuideFilters(site *framework.App) {
	site.Router().Post(filterChipPath, http.HandlerFunc(serveFilterChips))
}

func serveFilterChips(writer http.ResponseWriter, req *http.Request) {
	items, query := filterChipResults(req.URL.Query())
	writer.Header().Set("X-Gofastr-Push-State", filterChipURL(query))
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	writer.Write([]byte(render.Join(filterChipParts(items, query)...)))
}

func filterInvoiceResults(input url.Values) ([]invoice, url.Values) {
	query := url.Values{}
	if order := input.Get("order"); order != filterSorts[0].Value && filterSortLabel(order) != "" {
		query.Set("order", order)
	}
	items, normal := invoiceResults(url.Values{"q": input["q"], "status": input["status"], "order": query["order"]})
	for _, key := range []string{"q", "status"} {
		if normal.Has(key) {
			query.Set(key, normal.Get(key))
		}
	}
	return items, query
}

func filterSortLabel(value string) string {
	for _, option := range filterSorts {
		if option.Value == value {
			return option.Label
		}
	}
	return ""
}

func filterInvoiceToolbar(id, path string, query url.Values) render.HTML {
	return ui.FilterToolbar(ui.FilterToolbarConfig{
		ID: id, Action: path, Label: "Invoice filters", ClientNavigation: true,
		Search: &ui.FilterSearch{Name: "q", Value: query.Get("q"), Label: "Search invoices", Placeholder: "Customer or number"},
		Facets: []ui.Facet{{Name: "status", Label: "Status", Kind: ui.FacetPills, AllLabel: "All", Value: query.Get("status"),
			Options: []ui.FacetOption{{Label: "Open", Value: "Open"}, {Label: "Paid", Value: "Paid"}, {Label: "Overdue", Value: "Overdue"}}}},
		SortName: "order", SortLabel: "Sort", SortValue: query.Get("order"), Sort: filterSorts,
	})
}

func filterQueryValue(query url.Values, key string) render.HTML {
	if !query.Has(key) {
		return ""
	}
	return ui.InlineCode(query.Get(key))
}

func filterInvoiceList(id string, items []invoice, reset string) render.HTML {
	return ui.DataTable(ui.DataTableConfig{
		ID: id, Caption: "Matching invoices", CaptionHidden: true, Responsive: ui.ResponsiveRows,
		Summary: fmt.Sprintf("%d of %d invoices", len(items), len(invoices())),
		Empty: ui.EmptyStateConfig{Title: "No matching invoices", Compact: true,
			Action: ui.LinkButton(ui.LinkButtonConfig{Label: "Clear filters", Href: reset, Variant: ui.ButtonSecondary})},
	}, items,
		ui.TextColumn(ui.Column{Key: "customer", Header: "Customer", RowHeader: true, Phone: ui.PhoneTitle},
			func(item invoice) string { return item.customer }),
		ui.TextColumn(ui.Column{Key: "number", Header: "Invoice", Phone: ui.PhoneSubtitle},
			func(item invoice) string { return "#" + item.number + " · due " + item.due }),
		ui.HTMLColumn(ui.Column{Key: "amount", Header: "Amount", Align: "end", Phone: ui.PhoneEnd}, invoiceBalance),
	)
}

func filterChipResults(input url.Values) ([]invoice, url.Values) {
	if len(input) == 0 {
		input = url.Values{"status": {"Overdue"}, "order": {"amount-desc"}}
	}
	return filterInvoiceResults(input)
}

func filterChipParts(items []invoice, query url.Values) []render.HTML {
	return []render.HTML{
		ui.FilterChipBar(ui.FilterChipBarConfig{
			ID: "filter-chip-bar", Label: "Active invoice filters", Filters: filterInvoiceChips(query),
			ClearAllPath: filterChipURL(nil), RPCSignal: filterChipSignal,
		}),
		filterInvoiceToolbar("filter-chip-toolbar", filterChipPath, query),
		filterInvoiceList("filter-chip-results", items, filterChipURL(nil)),
	}
}

func filterInvoiceChips(query url.Values) []ui.FilterChip {
	var chips []ui.FilterChip
	for _, chip := range []struct{ key, label string }{
		{"q", "Search: " + query.Get("q")},
		{"status", "Status: " + query.Get("status")},
		{"order", "Sort: " + filterSortLabel(query.Get("order"))},
	} {
		if query.Has(chip.key) {
			rest := maps.Clone(query)
			rest.Del(chip.key)
			chips = append(chips, ui.FilterChip{Label: chip.label, DismissPath: filterChipURL(rest)})
		}
	}
	return chips
}

func filterChipURL(query url.Values) string {
	if len(query) == 0 {
		return filterChipPath + "?q="
	}
	return filterChipPath + "?" + query.Encode()
}

var (
	filterFields = []ui.SelectOption{
		{Value: "", Text: "Field"}, {Value: "customer", Text: "Customer"},
		{Value: "status", Text: "Status"}, {Value: "amount", Text: "Amount"},
	}
	filterOperators = []ui.SelectOption{
		{Value: "is", Text: "is"}, {Value: "not", Text: "is not"}, {Value: "contains", Text: "contains"},
		{Value: "over", Text: "is over"}, {Value: "under", Text: "is under"},
	}
)

type filterCondition struct {
	row     ui.FilterRow
	match   func(invoice) bool
	problem string
}

func filterRowsControl(rows []ui.FilterRow) render.HTML {
	return ui.FilterRows(ui.FilterRowsConfig{
		ID: "invoice-conditions", FieldName: "field", OpName: "op", ValueName: "value",
		Legend: "Show invoices where", FieldLabel: "Field", OpLabel: "Operator", ValueLabel: "Value",
		Fields: filterFields, Operators: filterOperators, Rows: rows,
	})
}

func filterInvoiceConditions(input url.Values) []filterCondition {
	if !input.Has("field") {
		input = url.Values{"field": {"status", "amount"}, "op": {"not", "over"}, "value": {"Paid", "500"}}
	}
	fields, ops, values := input["field"], input["op"], input["value"]
	var conditions []filterCondition
	for index := range min(len(fields), len(ops), len(values), 6) {
		row := ui.FilterRow{Field: fields[index], Op: ops[index], Value: strings.TrimSpace(values[index])}
		if row.Field != "" && row.Value != "" {
			match, problem := filterInvoiceMatch(row)
			conditions = append(conditions, filterCondition{row: row, match: match, problem: problem})
		}
	}
	return conditions
}

func filterInvoiceMatch(row ui.FilterRow) (func(invoice) bool, string) {
	if row.Field == "amount" {
		dollars, err := strconv.ParseFloat(strings.TrimPrefix(strings.ReplaceAll(row.Value, ",", ""), "$"), 64)
		if err != nil || !(dollars >= 0 && dollars < 1e9) {
			return nil, "Enter an amount such as 500"
		}
		cents := int(math.Round(dollars * 100))
		compare := map[string]func(int) bool{
			"is": func(have int) bool { return have == cents }, "not": func(have int) bool { return have != cents },
			"over": func(have int) bool { return have > cents }, "under": func(have int) bool { return have < cents },
		}[row.Op]
		if compare == nil {
			return nil, "Amounts use is, is not, is over or is under"
		}
		return func(item invoice) bool { return compare(item.cents) }, ""
	}
	field := map[string]func(invoice) string{
		"customer": func(item invoice) string { return item.customer },
		"status":   func(item invoice) string { return item.status },
	}[row.Field]
	if field == nil {
		return nil, "Unknown field"
	}
	want := strings.ToLower(row.Value)
	compare := map[string]func(string) bool{
		"is": func(have string) bool { return have == want }, "not": func(have string) bool { return have != want },
		"contains": func(have string) bool { return strings.Contains(have, want) },
	}[row.Op]
	if compare == nil {
		return nil, "Text uses is, is not or contains"
	}
	return func(item invoice) bool { return compare(strings.ToLower(field(item))) }, ""
}

func filterOptionText(options []ui.SelectOption, value string) string {
	for _, option := range options {
		if option.Value == value && value != "" {
			return option.Text
		}
	}
	return value
}

func filterConditionTable(conditions []filterCondition) render.HTML {
	return ui.DataTable(ui.DataTableConfig{
		ID: "filter-rows-parsed", Caption: "Conditions the server read", Responsive: ui.ResponsiveRows,
		Empty: ui.EmptyStateConfig{Title: "No conditions", Description: "Every invoice matches.", Compact: true},
	}, conditions,
		ui.TextColumn(ui.Column{Key: "condition", Header: "Condition", RowHeader: true, Phone: ui.PhoneTitle},
			func(condition filterCondition) string {
				return filterOptionText(filterFields, condition.row.Field) + " " + filterOptionText(filterOperators, condition.row.Op) + " " + condition.row.Value
			}),
		ui.TextColumn(ui.Column{Key: "params", Header: "Query values", Wrap: true, Phone: ui.PhoneSubtitle},
			func(condition filterCondition) string {
				return "field=" + condition.row.Field + " op=" + condition.row.Op + " value=" + condition.row.Value
			}),
		ui.TextColumn(ui.Column{Key: "problem", Header: "Why skipped", Wrap: true, Phone: ui.PhoneDetail},
			func(condition filterCondition) string { return condition.problem }),
		ui.HTMLColumn(ui.Column{Key: "result", Header: "Result", Align: "end", Fit: true, Phone: ui.PhoneEnd},
			func(condition filterCondition) render.HTML {
				if condition.match != nil {
					return ui.StatusBadge(ui.StatusBadgeConfig{Label: "Applied", Variant: ui.StatusSuccess})
				}
				return ui.StatusBadge(ui.StatusBadgeConfig{Label: "Skipped", Variant: ui.StatusWarning})
			}),
	)
}
