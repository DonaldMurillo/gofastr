package main

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

const (
	pagerPath = "/components/pagination"
	pagerSize = 4
)

const paidPath = "/components/selection"

const (
	columnsPath = "/components/columnpicker"
	columnField = "col"
)

func guidePagination(ctx context.Context) render.HTML {
	query := app.QueryFromContext(ctx)
	items, filters := invoiceResults(url.Values{"status": query["status"]})
	filters.Del("sort")
	filters.Del("dir")
	pages := max(1, (len(items)+pagerSize-1)/pagerSize)
	page, _ := strconv.Atoi(query.Get("page"))
	page = min(pages, max(1, page))
	start := (page - 1) * pagerSize
	end := min(start+pagerSize, len(items))
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		pagerStatusLinks(filters.Get("status")),
		ui.DataTable(ui.DataTableConfig{
			ID: "pager-invoices", Caption: "Invoices", CaptionHidden: true, Responsive: ui.ResponsiveRows,
			Summary: fmt.Sprintf("%d–%d of %d", start+1, end, len(items)),
			Pagination: &ui.PaginationConfig{
				Page: page, Pages: pages, PageParam: "page", Query: filters,
				AriaLabel: "Invoice pages", PrevLabel: "Prev",
			},
		}, items[start:end], ledgerColumns("customer", "number", "balance")...),
	)
}

func pagerStatusLinks(current string) render.HTML {
	var links []ui.SegmentLink
	for _, status := range []string{"", "Open", "Paid", "Overdue"} {
		link := ui.SegmentLink{Text: status, Href: pagerPath + "?status=" + status, Current: status == current}
		if status == "" {
			link.Text, link.Href = "All", pagerPath
		}
		links = append(links, link)
	}
	return ui.SegmentedLinks(ui.SegmentedLinksConfig{Label: "Invoice status", Items: links})
}

func guideSelection(ctx context.Context) render.HTML {
	sel := ui.SelectionConfig{ID: "paid-selection", Form: "mark-paid", Name: "paid", Floating: true, Ctx: ctx}
	paid := paidNumbers(app.QueryFromContext(ctx)[sel.Name])
	unpaid := slices.DeleteFunc(invoices(), func(item invoice) bool {
		return item.status == "Paid" || slices.Contains(paid, item.number)
	})
	columns := append([]ui.ColumnOf[invoice]{
		ui.HTMLColumn(sel.SelectAll("Select all unpaid invoices"), func(item invoice) render.HTML {
			return sel.RowCheckbox(item.number, "Select invoice #"+item.number)
		}),
	}, ledgerColumns("customer", "number", "balance")...)
	sel.Bar = paidBar(sel, paid)
	sel.Body = ui.DataTable(ui.DataTableConfig{
		ID: "paid-invoices", Caption: "Unpaid invoices", CaptionHidden: true, Responsive: ui.ResponsiveRows,
		Empty: ui.EmptyStateConfig{Title: "Every invoice is paid", HeadingLevel: 3, Action: paidRestore()},
	}, unpaid, columns...)
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD}, paidReceipt(paid), ui.Selection(sel))
}

func paidNumbers(submitted []string) []string {
	var paid []string
	for _, item := range invoices() {
		if item.status != "Paid" && slices.Contains(submitted, item.number) {
			paid = append(paid, item.number)
		}
	}
	return paid
}

func paidBar(sel ui.SelectionConfig, paid []string) render.HTML {
	var fields []render.HTML
	for _, number := range paid {
		fields = append(fields, html.Input(html.InputConfig{Type: "hidden", Name: sel.Name, Value: number}))
	}
	fields = append(fields, ui.Button(ui.ButtonConfig{Type: "submit", Label: "Mark paid", Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall}))
	return html.Form(html.FormConfig{ID: sel.Form, Method: "GET", Action: paidPath + "#example", ExtraAttrs: html.Attrs{"data-cui-spa": ""}}, fields...)
}

func paidReceipt(paid []string) render.HTML {
	if len(paid) == 0 {
		return ""
	}
	total := 0
	for _, item := range invoices() {
		if slices.Contains(paid, item.number) {
			total += item.cents
		}
	}
	title := "1 invoice marked paid"
	if len(paid) > 1 {
		title = fmt.Sprintf("%d invoices marked paid", len(paid))
	}
	return ui.Callout(ui.CalloutConfig{ID: "paid-receipt", Title: title, Variant: ui.StatusSuccess},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			render.Text(invoiceAmount(total)+" collected"),
			ui.Cluster(ui.ClusterConfig{}, paidRestore())))
}

func paidRestore() render.HTML {
	return ui.LinkButton(ui.LinkButtonConfig{Label: "Restore invoices", Href: paidPath, Variant: ui.ButtonSecondary})
}

func customSelectionBar() render.HTML {
	sel := ui.SelectionConfig{
		ID: "custom-selection", Form: "custom-export", Name: "report",
		Floating: true, CustomBar: true, SignalName: "custom-selection-count",
	}
	count := interactive.BindText(html.Strong(html.TextConfig{}, render.Text("0")), sel.SignalName)
	sel.Bar = html.Form(html.FormConfig{ID: sel.Form, Method: "GET"},
		ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter, Justify: ui.JustifyBetween, Gap: ui.GapMD},
			html.Span(html.TextConfig{}, count, render.Text(" ready to share")),
			ui.Button(ui.ButtonConfig{Label: "Clear picks", Type: "reset", Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall}),
		),
	)
	sel.Body = ui.Stack(ui.StackConfig{Gap: ui.GapXS},
		sel.Checkbox("q4-ledger", "Q4 ledger summary"),
		sel.Checkbox("aging-report", "Overdue aging report"),
		sel.Checkbox("tax-pack", "Year-end tax pack"),
	)
	status := html.Paragraph(html.TextConfig{},
		render.Text("Live signal count outside the bar: "),
		interactive.BindText(html.Strong(html.TextConfig{ID: "custom-selection-readout"}, render.Text("0")), sel.SignalName),
	)
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD}, status, ui.Selection(sel))
}

func avatarSelection() render.HTML {
	sel := ui.SelectionConfig{
		ID: "avatar-selection", Form: "avatar-invite", Name: "member",
		Floating: true, CustomBar: true, SignalName: "avatar-selection-count",
	}
	count := interactive.BindText(html.Strong(html.TextConfig{}, render.Text("0")), sel.SignalName)
	sel.Bar = html.Form(html.FormConfig{ID: sel.Form, Method: "GET"},
		ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter, Justify: ui.JustifyBetween, Gap: ui.GapMD},
			html.Span(html.TextConfig{}, count, render.Text(" reviewers selected")),
			ui.Button(ui.ButtonConfig{Label: "Clear", Type: "reset", Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall}),
		),
	)
	members := []struct{ id, name string }{
		{"ada", "Ada Lovelace"},
		{"grace", "Grace Hopper"},
		{"alan", "Alan Turing"},
		{"katherine", "Katherine Johnson"},
	}
	picks := make([]render.HTML, 0, len(members))
	for _, m := range members {
		picks = append(picks, sel.Item(m.id, "Select "+m.name, ui.Avatar(ui.AvatarConfig{Name: m.name, Size: ui.AvatarLg})))
	}
	sel.Body = ui.Cluster(ui.ClusterConfig{Gap: ui.GapMD}, picks...)
	return ui.Selection(sel)
}

func guideColumnPicker(ctx context.Context) render.HTML {
	shown := shownColumns(app.QueryFromContext(ctx))
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyEnd}, columnMenu(shown)),
		ui.DataTable(ui.DataTableConfig{
			ID: "column-invoices", Caption: "Invoices", CaptionHidden: true, Responsive: ui.ResponsiveRows,
		}, invoices()[:4], ledgerColumns(append([]string{"customer"}, shown...)...)...),
	)
}

var columnLabels = map[string]string{"number": "Invoice", "due": "Due date", "status": "Status", "amount": "Amount"}

func shownColumns(query url.Values) []string {
	if !query.Has(columnField) {
		return []string{"number", "due", "amount"}
	}
	var shown []string
	for _, key := range query[columnField] {
		if columnLabels[key] != "" && !slices.Contains(shown, key) {
			shown = append(shown, key)
		}
	}
	return shown
}

func columnMenu(shown []string) render.HTML {
	choices := []ui.ColumnChoice{{Label: "Customer", Shown: true, Locked: true}}
	for at, key := range shown {
		choice := ui.ColumnChoice{Label: columnLabels[key], Shown: true, ToggleHref: columnsHref(slices.Delete(slices.Clone(shown), at, at+1))}
		if at > 0 {
			choice.UpHref = columnsHref(columnSwap(shown, at, at-1))
		}
		if at < len(shown)-1 {
			choice.DownHref = columnsHref(columnSwap(shown, at, at+1))
		}
		choices = append(choices, choice)
	}
	for _, key := range []string{"number", "due", "status", "amount"} {
		if !slices.Contains(shown, key) {
			choices = append(choices, ui.ColumnChoice{Label: columnLabels[key], ToggleHref: columnsHref(append(slices.Clone(shown), key))})
		}
	}
	return ui.ColumnPicker(ui.ColumnPickerConfig{
		ID: "invoice-columns", Label: "Columns", Columns: choices,
		ResetHref: columnsPath, ResetLabel: "Reset columns",
	})
}

func columnSwap(shown []string, from, to int) []string {
	order := slices.Clone(shown)
	order[from], order[to] = order[to], order[from]
	return order
}

func columnsHref(order []string) string {
	if len(order) == 0 {
		return columnsPath + "?" + columnField + "="
	}
	return columnsPath + "?" + url.Values{columnField: order}.Encode()
}

func ledgerColumns(keys ...string) []ui.ColumnOf[invoice] {
	numberSlot, dueSlot := ui.PhoneSubtitle, ui.PhoneDetail
	if slices.Contains(keys, "status") {
		dueSlot = ui.PhoneSubtitle
		if slices.Contains(keys, "due") {
			numberSlot = ui.PhoneLead
		}
	}
	all := map[string]ui.ColumnOf[invoice]{
		"customer": ui.TextColumn(ui.Column{Key: "customer", Header: "Customer", RowHeader: true, Phone: ui.PhoneTitle},
			func(item invoice) string { return item.customer }),
		"number": ui.TextColumn(ui.Column{Key: "number", Header: "Invoice", Phone: numberSlot},
			func(item invoice) string { return "#" + item.number }),
		"due": ui.TextColumn(ui.Column{Key: "due", Header: "Due date", Phone: dueSlot},
			func(item invoice) string { return "Due " + item.due }),
		"status": ui.HTMLColumn(ui.Column{Key: "status", Header: "Status", Align: "end", Phone: ui.PhoneDetail},
			func(item invoice) render.HTML { return invoiceStatus(item.status) }),
		"amount": ui.HTMLColumn(ui.Column{Key: "amount", Header: "Amount", Align: "end", Phone: ui.PhoneMeta},
			func(item invoice) render.HTML {
				return html.Strong(html.TextConfig{}, render.Text(invoiceAmount(item.cents)))
			}),
		"balance": ui.HTMLColumn(ui.Column{Key: "amount", Header: "Amount", Align: "end", Phone: ui.PhoneEnd}, invoiceBalance),
	}
	columns := make([]ui.ColumnOf[invoice], len(keys))
	for index, key := range keys {
		columns[index] = all[key]
	}
	return columns
}
