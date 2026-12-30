package ui

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

func TestAnimatedCounterSSRRendersFinalValue(t *testing.T) {
	mustContain(t, AnimatedCounter(AnimatedCounterConfig{To: 1234}), ">1,234<", `data-hui-counter-to="1234"`)
}

func TestAnimatedCounterHasNoStepButtons(t *testing.T) {
	mustNotContain(t, AnimatedCounter(AnimatedCounterConfig{To: 12483}), "<button", "data-cui-signal-inc", `role="group"`, "aria-live", "aria-label")
}

func TestAnimatedCounterEmitsRuntimeMarkers(t *testing.T) {
	mustContain(t, AnimatedCounter(AnimatedCounterConfig{To: 99, From: 10, DurationMs: 800}), `data-hui-counter-animate=""`, `data-hui-counter-from="10"`, `data-hui-counter-ms="800"`)
}

func TestAnimatedCounterDurationDefaults(t *testing.T) {
	mustContain(t, AnimatedCounter(AnimatedCounterConfig{To: 1}), `data-hui-counter-ms="1200"`)
}

func TestAnimatedCounterPrefixSuffix(t *testing.T) {
	mustContain(t, AnimatedCounter(AnimatedCounterConfig{To: 100, Prefix: "$", Suffix: "+"}), "fui-animated-counter__prefix", "$", "fui-animated-counter__suffix", "+")
}

func TestAnimatedCounterExtraAttrsCannotOverrideOwned(t *testing.T) {
	h := AnimatedCounter(AnimatedCounterConfig{To: 42, ExtraAttrs: map[string]string{"data-test": "hook", "data-hui-counter-from": "999", "Class": "evil"}})
	root := string(h)
	mustContainS(t, root, `data-test="hook"`, `data-hui-counter-from="0"`)
	mustNotContainS(t, root, "999", "evil")
}

func TestChipsKeepTheirWidth(t *testing.T) {
	t.Parallel()
	thm := style.DefaultTheme()
	for _, name := range []string{"ui-tag", "ui-badge"} {
		var css string
		for _, e := range registry.All() {
			if e.Name == name {
				css = e.CSSFor(thm)
			}
		}
		root := `[data-cui-comp="` + name + `"] {`
		i := strings.Index(css, root)
		fatalIf(t, i < 0, "%s: no root rule", name)
		rule := css[i : i+strings.Index(css[i:], "}")]
		mustContainS(t, rule, "inline-size: fit-content")
	}
}

func chain(depth int) []Comment {
	var c *Comment
	for i := depth; i >= 1; i-- {
		n := Comment{ID: "c" + strings.Repeat("x", i), Byline: render.Text("level"), Body: render.HTML("<p>body</p>")}
		if c != nil {
			n.Replies = []Comment{*c}
		}
		c = &n
	}
	return []Comment{*c}
}

func TestCommentThreadNestsReplies(t *testing.T) {
	t.Parallel()
	h := string(CommentThread(CommentThreadConfig{Label: "Comments", Comments: chain(6)}))
	if !strings.HasPrefix(h, `<ul `) || !strings.Contains(h, `aria-label="Comments"`) {
		t.Fatalf("root is not a labelled list:\n%s", h)
	}
	mustCount(t, h, `class="fui-comment-thread__replies"`, 5)
	mustCount(t, h, "<article", 6)
	deep := strings.Index(h, `id="cxxxxxx"`)
	if deep < 0 || strings.Count(h[:deep], `<ul `) != 6 {
		t.Errorf("deepest comment is not nested six lists deep:\n%s", h)
	}
}

func TestCommentThreadKeepsCallerMarkup(t *testing.T) {
	t.Parallel()
	h := string(CommentThread(CommentThreadConfig{Label: "Comments", Comments: []Comment{{ID: "c1", Byline: render.HTML(`<a href="/user/ada">ada</a>`), Body: render.HTML(`<p>one</p><p>two</p>`)}}}))
	mustContainS(t, h, `id="c1"`, `<a href="/user/ada">ada</a>`, `<p>one</p><p>two</p>`)
	mustNotContainS(t, h, "fui-comment-thread__replies")
}

func TestCommentThreadRequiresLabel(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { CommentThread(CommentThreadConfig{Comments: chain(1)}) })
}

func TestCommentThreadSheetUsesTokens(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&commentThreadStyle)
	mustContainS(t, css, "--ui-comment-thread-indent", "var(--color-border", "@container", "overflow-wrap: anywhere")
}

func TestCommentThreadKeepsListRole(t *testing.T) {
	t.Parallel()
	h := string(CommentThread(CommentThreadConfig{Label: "Comments", Comments: chain(3)}))
	mustCount(t, h, `role="list"`, 3)
	h = string(CommentThread(CommentThreadConfig{Label: "Comments", Comments: chain(1), ExtraAttrs: html.Attrs{"role": "feed"}}))
	mustContainS(t, h, `role="feed"`)
}

func TestCounterBasic(t *testing.T) {
	t.Parallel()
	result := Counter(CounterConfig{SignalName: "qty"})
	s := string(result)
	mustContainS(t, s, `data-cui-signal-inc="qty"`, `data-cui-signal-inc="qty:-1"`, `data-cui-signal="qty"`)
}

func TestCounterWithStep(t *testing.T) {
	t.Parallel()
	result := Counter(CounterConfig{SignalName: "score", Step: 5})
	s := string(result)
	mustContainS(t, s, `data-cui-signal-inc="score:5"`, `data-cui-signal-inc="score:-5"`)
}

func TestCounterRendersInitialZero(t *testing.T) {
	t.Parallel()
	result := Counter(CounterConfig{SignalName: "count"})
	s := string(result)
	mustContainS(t, s, ">0<")
}

func TestCounterMissingSignalName(t *testing.T) {
	t.Parallel()
	defer func() {
		r := recover()
		fatalIf(t, r == nil, "expected panic for empty SignalName")
		mustContainS(t, strconv.Quote(string(resultFromPanic(r))), "SignalName")
	}()
	Counter(CounterConfig{})
}

func TestCounterRegistersCSS(t *testing.T) {
	t.Parallel()
	css := counterStyle.Entry().CSSFor(style.Theme{})
	mustContainS(t, css, `[data-cui-comp="fui-counter"]`, ".fui-counter__btn", ".fui-counter__value")
}

func TestCounterCarriesCompMarker(t *testing.T) {
	t.Parallel()
	mustContain(t, Counter(CounterConfig{SignalName: "qty"}), `data-cui-comp="fui-counter"`)
}

func resultFromPanic(r any) string {
	if s, ok := r.(string); ok {
		return s
	}
	return ""
}

func TestCounterExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := Counter(CounterConfig{SignalName: "qty", ExtraAttrs: map[string]string{"data-test": "hook"}})
	wantRootHook(t, string(h), "root")
}

func TestCounterLabel(t *testing.T) {
	t.Parallel()
	mustContain(t, Counter(CounterConfig{SignalName: "seats", Label: "Seat count"}), `aria-label="Seat count"`)
}

func TestEmptyTableDrawsNoSelectAll(t *testing.T) {
	t.Parallel()
	cols := []Column{{Key: "pick", SelectAll: "ids", Fit: true}, {Key: "name", Header: "Name"}}
	empty := string(DataTableRows(DataTableConfig{}, cols, nil))
	mustNotContainS(t, empty, "data-hui-table-select-all")
	mustContain(t, DataTableRows(DataTableConfig{}, cols, []Row{{ID: "1", Cells: map[string]render.HTML{"name": "Ada"}}}), `data-hui-table-select-all="ids"`)
}

func TestDataTableMatchesPrebuiltRows(t *testing.T) {
	t.Parallel()
	type invoice struct{ customer, amount string }
	items := []invoice{{"North & Pier", "$85"}, {"<Juniper>", "$500"}}
	cfg := DataTableConfig{
		ID: "invoices", Caption: "Invoices", CaptionHidden: true, Responsive: ResponsiveRows,
		Path: "/invoices", Query: url.Values{"status": {"paid"}}, SortBy: "amount", SortDir: SortDesc,
		Pagination: &PaginationConfig{Page: 1, Pages: 2, Path: "/invoices"},
	}
	customer := Column{Header: "Customer", RowHeader: true, Phone: PhoneTitle}
	amount := Column{Key: "amount", Header: "Amount", Align: "end", Sortable: true, Phone: PhoneEnd}
	columns := []ColumnOf[invoice]{
		TextColumn(customer, func(item invoice) string { return item.customer }),
		HTMLColumn(amount, func(item invoice) render.HTML { return render.Tag("strong", nil, render.Text(item.amount)) }),
	}
	var rows []Row
	customer.Key = "customer"
	definitions := []Column{customer, amount}
	for count := range len(items) + 1 {
		if count > 0 {
			item := items[count-1]
			rows = append(rows, Row{Cells: map[string]render.HTML{"customer": render.Text(item.customer), "amount": render.Tag("strong", nil, render.Text(item.amount))}})
		}
		if got, want := DataTable(cfg, items[:count], columns...), DataTableRows(cfg, definitions, rows); got != want {
			t.Fatalf("%d invoices: got %s, want %s", count, got, want)
		}
	}
}

func TestDataTableReservesExplicitKeys(t *testing.T) {
	t.Parallel()
	text := func(value string) string { return value }
	columns := []ColumnOf[string]{
		TextColumn(Column{Header: "Name"}, text),
		TextColumn(Column{Header: "Name"}, text),
		TextColumn(Column{Header: "Customer", Key: "column-1", Sortable: true}, text),
	}
	got := DataTable(DataTableConfig{SortBy: "column-2"}, []string{"North"}, columns...)
	fatalIf(t, !strings.Contains(string(got), "Sorted by column-2") || strings.Count(string(got), ">North<") != 3, "implicit keys must not shadow sort state or explicit keys: %s", got)
}

func TestDataTableChecksColumnsBeforeFirstRow(t *testing.T) {
	t.Parallel()
	var empty []string
	text := func(value string) string { return value }
	wantPanicNaming(t, "Key", func() {
		DataTable(DataTableConfig{}, empty, TextColumn(Column{Sortable: true}, text))
	})
	wantPanicNaming(t, "TextColumn", func() { TextColumn[string](Column{}, nil) })
	wantPanicNaming(t, "HTMLColumn", func() { HTMLColumn[string](Column{}, nil) })
	wantPanicNaming(t, "ColumnOf", func() { DataTable(DataTableConfig{}, empty, ColumnOf[string]{}) })
	wantPanicNaming(t, "Column", func() { DataTable(DataTableConfig{}, empty) })
}

func TestDataTableRequiresColumns(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { DataTableRows(DataTableConfig{}, nil, []Row{{}}) })
}

func TestDataTableColumnRequiresKey(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { DataTableRows(DataTableConfig{}, []Column{{Header: "x"}}, nil) })
}

func TestSortableEmptyHeaderAriaLabel(t *testing.T) {
	t.Parallel()
	h := string(DataTableRows(DataTableConfig{}, []Column{{Key: "price", Header: "", Sortable: true}}, []Row{{Cells: map[string]render.HTML{"price": render.Text("9")}}}))
	mustContainS(t, h, `aria-label="Sort by price"`)
}

func TestDataTableActionsColumnEmptyHeaderOK(t *testing.T) {
	t.Parallel()
	h := string(DataTableRows(DataTableConfig{}, []Column{{Key: "name", Header: "Name"}, {Key: "actions", Header: "", Align: "end"}}, []Row{{Cells: map[string]render.HTML{"name": render.Text("Alice"), "actions": render.Text("✎")}}}))
	mustContainS(t, h, "Alice")
}

func TestDataTableRowHeader(t *testing.T) {
	t.Parallel()
	h := string(DataTableRows(DataTableConfig{}, []Column{{Key: "name", Header: "Name", RowHeader: true}, {Key: "price", Header: "Price"}}, []Row{{Cells: map[string]render.HTML{"name": render.Text("Ada"), "price": render.Text("9")}}}))
	mustContainS(t, h, `role="columnheader" scope="col"`, `<th data-label="Name" role="rowheader" scope="row">Ada</th>`, `<td data-label="Price" role="cell">9</td>`)
}

func TestDataTableSortableDefaultsSortParams(t *testing.T) {
	t.Parallel()
	h := string(DataTableRows(DataTableConfig{}, []Column{{Key: "name", Header: "Name", Sortable: true}}, []Row{{Cells: map[string]render.HTML{"name": render.Text("Alice")}}}))
	q := sortAnchorQuery(t, h)
	mustEq(t, q.Get("sort"), "name")
	mustEq(t, q.Get("dir"), "asc")
}

func TestDataTableEmptyStateRenders(t *testing.T) {
	t.Parallel()
	h := string(DataTableRows(DataTableConfig{}, []Column{{Key: "name", Header: "Name"}}, nil))
	mustContainS(t, h, `class="fui-data-table is-empty"`, "<table", "<thead", ">Name<", `"fui-empty-state`, "No results")
}

func TestDataTableEmptyStateUsesProvidedConfig(t *testing.T) {
	t.Parallel()
	h := string(DataTableRows(DataTableConfig{Empty: EmptyStateConfig{Title: "No customers yet", Description: "Try inviting one."}}, []Column{{Key: "name", Header: "Name"}}, nil))
	mustContainS(t, h, "No customers yet", "Try inviting one.")
}

func TestDataTableRendersHeadersAndRows(t *testing.T) {
	t.Parallel()
	h := string(DataTableRows(DataTableConfig{}, []Column{{Key: "name", Header: "Name"}, {Key: "email", Header: "Email"}}, []Row{
		{Cells: map[string]render.HTML{"name": render.Text("Alice"), "email": render.Text("a@x.com")}},
		{Cells: map[string]render.HTML{"name": render.Text("Bob"), "email": render.Text("b@x.com")}},
	}))
	mustContainS(t, h, `role="table"`, `role="rowgroup"`, `role="row"`, `role="cell"`, `scope="col"`, `>Name<`, `>Email<`, `>Alice<`, `>b@x.com<`)
	mustNotContainS(t, h, `data-hui-table-row-click`)
}

func TestDataTableRowClick(t *testing.T) {
	t.Parallel()
	h := string(DataTableRows(DataTableConfig{RowClick: true}, []Column{{Key: "name", Header: "Name", RowHeader: true}}, []Row{
		{Cells: map[string]render.HTML{"name": Link(LinkConfig{Href: "/p/1", Text: "Harbor"})}},
	}))
	mustContainS(t, h, `data-hui-table-row-click`)
	mustContainS(t, dataTableStyle.Entry().CSSFor(style.DefaultTheme()), `[data-hui-table-row-click] > .fui-data-table__scroll > .fui-data-table__table > tbody > tr:has(> :is(th[scope="row"], td) > a[href], > :is(th[scope="row"], td) > :not(table, [data-hui-table]) a[href])`)
}

func TestDataTableSortableColumnRendersClickableLink(t *testing.T) {
	t.Parallel()
	h := string(DataTableRows(DataTableConfig{}, []Column{{Key: "name", Header: "Name", Sortable: true}}, []Row{{Cells: map[string]render.HTML{"name": render.Text("Alice")}}}))
	mustContainS(t, h, `<a class="fui-data-table__sort"`)
	q := sortAnchorQuery(t, h)
	failIf(t, q.Get("sort") != "name" || q.Get("dir") != "asc", "expected default-asc sort=name&dir=asc, got %+v", q)
	mustNotContainS(t, h, `aria-sort`)
}

func TestDataTableActiveSortFlipsDirection(t *testing.T) {
	t.Parallel()
	hAsc := string(DataTableRows(DataTableConfig{SortBy: "name", SortDir: SortAsc}, []Column{{Key: "name", Header: "Name", Sortable: true}}, []Row{{Cells: map[string]render.HTML{"name": render.Text("a")}}}))
	mustContainS(t, hAsc, `aria-sort="ascending"`)
	if q := sortAnchorQuery(t, hAsc); q.Get("dir") != "desc" {
		t.Errorf("expected next click flips to desc, got: %s", hAsc)
	}
	hDesc := string(DataTableRows(DataTableConfig{SortBy: "name", SortDir: SortDesc}, []Column{{Key: "name", Header: "Name", Sortable: true}}, []Row{{Cells: map[string]render.HTML{"name": render.Text("a")}}}))
	mustContainS(t, hDesc, `aria-sort="descending"`)
	if q := sortAnchorQuery(t, hDesc); q.Get("dir") != "asc" {
		t.Errorf("expected next click flips to asc, got: %s", hDesc)
	}
	for _, h := range []string{hAsc, hDesc} {
		mustNotClass(t, h, "fui-data-table__sort-indicator")
		start := strings.Index(h, ">Name<")
		fatalIf(t, start < 0, "header text not found: %s", h)
		anchorText := h[:start]
		if anchor := anchorText[strings.LastIndex(anchorText, "<a"):]; strings.ContainsAny(anchor, "↑↓") {
			t.Errorf("no glyph may travel in the sort anchor markup: %s", anchor)
		}
	}
}

func TestDataTablePaginationFooterRenders(t *testing.T) {
	t.Parallel()
	h := string(DataTableRows(DataTableConfig{Pagination: &PaginationConfig{Pages: 5, Page: 2}}, []Column{{Key: "name", Header: "Name"}}, []Row{{Cells: map[string]render.HTML{"name": render.Text("a")}}}))
	mustClass(t, h, "fui-data-table__footer")
	mustContainS(t, h, `aria-label="Pagination"`, `href="?p=3"`)
	mustCount(t, h, `aria-current="page"`, 1)
	tableEnd := strings.Index(h, "</table>")
	footerAt := strings.Index(h, `class="fui-data-table__footer"`)
	failIf(t, tableEnd < 0 || footerAt < 0 || footerAt < tableEnd, "footer must render after the table (tableEnd=%d footerAt=%d):\n%s", tableEnd, footerAt, h)
}

func TestDataTableMissingCellRendersEmpty(t *testing.T) {
	t.Parallel()
	h := string(DataTableRows(DataTableConfig{}, []Column{{Key: "name", Header: "Name"}, {Key: "email", Header: "Email"}}, []Row{{Cells: map[string]render.HTML{"name": render.Text("Alice")}}}))
	mustCount(t, h, "<td", 2)
}

func TestDataTableAlignmentClassesRender(t *testing.T) {
	t.Parallel()
	h := string(DataTableRows(DataTableConfig{}, []Column{{Key: "amt", Header: "Amount", Align: "end"}}, []Row{{Cells: map[string]render.HTML{"amt": render.Text("$5")}}}))
	thAt := strings.Index(h, "<th")
	tdAt := strings.Index(h, "<td")
	failIf(t, thAt < 0 || !strings.Contains(h[thAt:tdAt], "is-align-end"), "expected is-align-end on the header, got: %s", h)
	mustContainS(t, h[tdAt:], "is-align-end")
}

func TestDataTableCaptionRenders(t *testing.T) {
	t.Parallel()
	h := string(DataTableRows(DataTableConfig{Caption: "Recent customers"}, []Column{{Key: "name", Header: "Name"}}, []Row{{Cells: map[string]render.HTML{"name": render.Text("a")}}}))
	mustContainS(t, h, "<caption", "Recent customers")
	if capAt := strings.Index(h, "<caption"); capAt < 0 || classTokenPresent(h[capAt:strings.Index(h, "</caption>")], "fui-visually-hidden") {
		t.Errorf("visible caption must not carry the hidden class: %s", h)
	}
}

func TestDataTableCaptionHidden(t *testing.T) {
	t.Parallel()
	h := string(DataTableRows(DataTableConfig{Caption: "Invoices", CaptionHidden: true}, []Column{{Key: "name", Header: "Name"}}, []Row{{Cells: map[string]render.HTML{"name": render.Text("a")}}}))
	capAt := strings.Index(h, "<caption")
	fatalIf(t, capAt < 0, "hidden caption must still render: %s", h)
	capTag := h[capAt : strings.Index(h[capAt:], ">")+capAt+1]
	mustContainS(t, capTag, `class="fui-data-table__caption fui-visually-hidden"`)
	mustContainS(t, h, ">Invoices<")
	idStart := strings.Index(capTag, `id="`) + len(`id="`)
	capID := capTag[idStart : strings.Index(capTag[idStart:], `"`)+idStart]
	scrollAt := strings.Index(h, `<div aria-labelledby=`)
	fatalIf(t, scrollAt < 0, "no labelled scroll region in: %s", h)
	scrollTag := h[scrollAt:]
	scrollTag = scrollTag[:strings.Index(scrollTag, ">")+1]
	mustContainS(t, scrollTag, `aria-labelledby="`+capID+`"`)
}

func TestDataTableCaptionHiddenRequiresCaption(t *testing.T) {
	t.Parallel()
	defer func() { recover() }()
	DataTableRows(DataTableConfig{CaptionHidden: true}, []Column{{Key: "name", Header: "Name"}}, nil)
	t.Fatal("expected panic on CaptionHidden without Caption")
}

func TestDataTable_ResponsiveCards_AddsModifierClass(t *testing.T) {
	t.Parallel()
	h := string(DataTableRows(DataTableConfig{Responsive: ResponsiveCards}, []Column{{Key: "name", Header: "Name"}}, []Row{{Cells: map[string]render.HTML{"name": render.Text("Ada")}}}))
	mustClass(t, h, "fui-data-table--responsive-cards")
}

func TestDataTable_ResponsiveCards_AddsDataLabelOnCells(t *testing.T) {
	t.Parallel()
	h := string(DataTableRows(DataTableConfig{Responsive: ResponsiveCards}, []Column{{Key: "name", Header: "Name"}, {Key: "email", Header: "Email"}}, []Row{{Cells: map[string]render.HTML{"name": render.Text("Ada"), "email": render.Text("ada@x.com")}}}))
	mustContainS(t, h, `data-label="Name"`, `data-label="Email"`)
}

func TestDataTable_ResponsiveScrollAddsDataLabel(t *testing.T) {
	t.Parallel()
	h := string(DataTableRows(DataTableConfig{}, []Column{{Key: "name", Header: "Name"}}, []Row{{Cells: map[string]render.HTML{"name": render.Text("Ada")}}}))
	mustContainS(t, h, `data-label="Name"`)
	mustNotClass(t, h, "fui-data-table--responsive-cards")
}

func TestDataTable_ResponsiveCards_EmptyHeaderHasNoDataLabel(t *testing.T) {
	t.Parallel()
	h := string(DataTableRows(DataTableConfig{Responsive: ResponsiveCards}, []Column{{Key: "name", Header: "Name"}, {Key: "actions", Header: ""}}, []Row{{Cells: map[string]render.HTML{"name": render.Text("Ada"), "actions": render.HTML("<a href=\"/x\">edit</a>")}}}))
	mustNotContainS(t, h, `data-label=""`)
}

func TestDataTableExtraAttrsOnEveryRootShape(t *testing.T) {
	t.Parallel()
	extra := map[string]string{"data-test": "hook"}
	for _, h := range map[string]render.HTML{
		"populated": DataTableRows(DataTableConfig{ExtraAttrs: extra}, []Column{{Key: "id", Header: "ID"}}, []Row{{Cells: map[string]render.HTML{"id": render.Text("1")}}}),
		"empty":     DataTableRows(DataTableConfig{ExtraAttrs: extra}, []Column{{Key: "id", Header: "ID"}}, nil),
	} {
		root := string(h)[:strings.Index(string(h), ">")+1]
		mustContainS(t, root, `data-test="hook"`)
	}
}

func TestDataTableIslandSortAnchorCarriesContract(t *testing.T) {
	t.Parallel()
	h := string(DataTableRows(DataTableConfig{Query: url.Values{"q": {"z"}}, Island: headless.Island{Endpoint: "/island/tbl", Signal: "tbl"}}, []Column{{Key: "name", Header: "Name", Sortable: true}}, []Row{{Cells: map[string]render.HTML{"name": render.Text("x")}}}))
	mustContainS(t, h, `<a class="fui-data-table__sort"`)
	mustNotContainS(t, h, "<button")
	anchor := h[strings.Index(h, "<a class"):strings.Index(h, "</a>")]
	mustContainS(t, anchor, `href="?dir=asc&amp;q=z&amp;sort=name"`, `data-cui-rpc="/island/tbl?dir=asc&amp;q=z&amp;sort=name"`, `data-cui-rpc-method="GET"`, `data-cui-rpc-signal="tbl"`, `data-cui-push-state="?dir=asc&amp;q=z&amp;sort=name"`)
}

func sortAnchorHref(t *testing.T, h string) string {
	t.Helper()
	const needle = `<a class="fui-data-table__sort" href="`
	i := strings.Index(h, needle)
	fatalIf(t, i < 0, "no sort anchor in:\n%s", h)
	rest := h[i+len(needle):]
	end := strings.IndexByte(rest, '"')
	fatalIf(t, end < 0, "unterminated href in:\n%s", h)
	return rest[:end]
}

func sortAnchorQuery(t *testing.T, h string) url.Values {
	t.Helper()
	href := strings.ReplaceAll(sortAnchorHref(t, h), "&amp;", "&")
	q, err := url.ParseQuery(strings.TrimPrefix(href, "?"))
	fatalIf(t, err != nil, "sort href %q does not parse: %v", href, err)
	return q
}

func TestDataTable_ResponsiveRows_SlotsCells(t *testing.T) {
	t.Parallel()
	h := string(DataTableRows(DataTableConfig{Responsive: ResponsiveRows}, []Column{
		{Key: "name", Header: "Name", Phone: PhoneTitle},
		{Key: "email", Header: "Email", Phone: PhoneSubtitle},
		{Key: "status", Header: "Status", Phone: PhoneMeta},
		{Key: "mrr", Header: "MRR", Phone: PhoneDetail, Align: "end"},
		{Key: "owner", Header: "Owner"},
	}, []Row{{Cells: map[string]render.HTML{
		"name": render.Text("Ada"), "email": render.Text("ada@x.com"),
		"status": render.Text("active"), "mrr": render.Text("$99"), "owner": render.Text("Sam"),
	}}}))
	mustClass(t, h, "fui-data-table--responsive-rows")
	for _, slot := range []string{"title", "subtitle", "meta", "detail"} {
		mustClass(t, h, "is-phone-"+slot)
	}
	mustContainS(t, h, `class="is-align-end is-phone-detail"`)
	mustCount(t, h, "is-phone-", 4)
}

func TestDataTable_PhoneSlotNeedsRowsMode(t *testing.T) {
	t.Parallel()
	h := string(DataTableRows(DataTableConfig{}, []Column{{Key: "name", Header: "Name", Phone: PhoneTitle}}, []Row{{Cells: map[string]render.HTML{"name": render.Text("Ada")}}}))
	mustNotContainS(t, h, "is-phone-", "responsive-rows")
}

func TestDataTable_ResponsiveRowsNeedsTitle(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() {
		DataTableRows(DataTableConfig{Responsive: ResponsiveRows}, []Column{{Key: "name", Header: "Name"}}, nil)
	})
}

func TestDataTableFlush(t *testing.T) {
	t.Parallel()
	cfg := DataTableConfig{}
	columns := []Column{{Key: "a", Header: "A"}}
	rows := []Row{{ID: "1", Cells: map[string]render.HTML{"a": "x"}}}
	mustNotContainS(t, string(DataTableRows(cfg, columns, rows)), "fui-data-table--flush")
	cfg.Flush = true
	mustContainS(t, string(DataTableRows(cfg, columns, rows)), "fui-data-table--flush")
	css := dataTableStyle.Entry().CSSFor(style.DefaultTheme())
	at := strings.Index(css, ".fui-data-table--flush .fui-data-table__scroll")
	failIf(t, at < 0 || !strings.Contains(css[at:at+200], "border: 0"), "the flush rule does not drop the frame:\n%s", css)
}

func TestDataTableFooterSummaryAndTools(t *testing.T) {
	t.Parallel()
	cfg := DataTableConfig{}
	columns := []Column{{Key: "a", Header: "A"}}
	rows := []Row{{ID: "1", Cells: map[string]render.HTML{"a": "x"}}}
	mustNotContainS(t, string(DataTableRows(cfg, columns, rows)), "fui-data-table__footer")
	cfg.Summary = "1–1 of 1"
	cfg.FooterTools = render.HTML(`<a href="/x?per=50">50</a>`)
	h := string(DataTableRows(cfg, columns, rows))
	sum, tools := strings.Index(h, "1–1 of 1"), strings.Index(h, `href="/x?per=50"`)
	failIf(t, sum < 0 || tools < sum, "summary then tools, in the footer:\n%s", h)
	cfg.Note = "Select a value."
	mustContainS(t, string(DataTableRows(cfg, columns, rows)), `<p class="fui-data-table__note" data-cui-internal="">Select a value.</p>`)
}

func TestDataTableEveryAlignAndWidthVariantIsDressed(t *testing.T) {
	t.Parallel()
	widths := map[string]func(*Column){
		"":         func(*Column) {},
		"wrap":     func(c *Column) { c.Wrap = true },
		"fit":      func(c *Column) { c.Fit = true },
		"truncate": func(c *Column) { c.Truncate = true },
	}
	for _, align := range []string{"", "start", "center", "end"} {
		for width, set := range widths {
			checkAlignWidthVariant(t, align, width, set)
		}
	}
}

func checkAlignWidthVariant(t *testing.T, align, width string, set func(*Column)) {
	t.Helper()
	col := Column{Key: "v", Header: "Value", Align: align}
	set(&col)
	h := string(DataTableRows(DataTableConfig{}, []Column{col}, []Row{{Cells: map[string]render.HTML{"v": "x"}}}))
	th := openingTag(h, "<th ")
	td := openingTag(h, "<td ")
	if align == "center" || align == "end" {
		for _, tag := range map[string]string{"header": th, "cell": td} {
			mustContainS(t, tag, "is-align-"+align)
		}
	}
	failIf(t, width != "" && !strings.Contains(td, "is-"+width), "align %q width %q: the cell does not carry is-%s: %s", align, width, width, td)
}

func openingTag(h, start string) string {
	tag := h[strings.Index(h, start):]
	return tag[:strings.Index(tag, ">")]
}

func TestDetailListClassBuiltWithoutLeadingSpace(t *testing.T) {
	t.Parallel()
	h := string(DetailList(DetailListConfig{Class: "custom", Items: []DetailItem{{Label: "L", Value: render.Text("V")}}}))
	root := h[:strings.Index(h, ">")+1]
	if !strings.Contains(root, `class="fui-detail-list custom"`) {
		t.Fatalf("plain Class should render one clean class list, got:\n%s", root)
	}
	h = string(DetailList(DetailListConfig{Inline: true, Class: "custom", Items: []DetailItem{{Label: "L", Value: render.Text("V")}}}))
	root = h[:strings.Index(h, ">")+1]
	mustContainS(t, root, `class="fui-detail-list fui-detail-list--inline custom"`)
	if strings.Contains(root, `"  `) || strings.Contains(root, `class=" `) {
		t.Fatalf("class attribute carries stray spacing:\n%s", root)
	}
}

func TestDetailListStackedVariant(t *testing.T) {
	t.Parallel()
	h := string(DetailList(DetailListConfig{Stacked: true, Items: []DetailItem{{Label: "L", Value: render.Text("V")}}}))
	if !strings.Contains(h, `class="fui-detail-list fui-detail-list--stacked"`) {
		t.Fatalf("Stacked lacks its class:\n%s", h)
	}
	defer func() {
		mustTrue(t, recover() != nil, "Inline beside Stacked did not panic")
	}()
	DetailList(DetailListConfig{Inline: true, Stacked: true, Items: []DetailItem{{Label: "L"}}})
}

func TestDetailListSpreadVariant(t *testing.T) {
	t.Parallel()
	h := string(DetailList(DetailListConfig{Spread: true, Items: []DetailItem{{Label: "L", Value: render.Text("V")}}}))
	if !strings.Contains(h, `class="fui-detail-list fui-detail-list--spread"`) {
		t.Fatalf("Spread lacks its class:\n%s", h)
	}
	for _, cfg := range []DetailListConfig{{Spread: true, Inline: true}, {Spread: true, Stacked: true}} {
		func() {
			defer func() {
				mustTrue(t, recover() != nil, "%+v did not panic", cfg)
			}()
			cfg.Items = []DetailItem{{Label: "L"}}
			DetailList(cfg)
		}()
	}
}

func TestDetailListLabelTrackKnob(t *testing.T) {
	t.Parallel()
	mustContainS(t, sheetCSS(&detailListStyle), "grid-template-columns: var(--ui-detail-list-label-track, minmax(7rem, 13rem)) minmax(0, 1fr);")
}

const samplePatch = `--- a/foo.go
+++ b/foo.go
@@ -1,3 +1,4 @@
 package main
-import "fmt"
+import "log"
+import "os"
 func main() {}
`

func TestDiffViewerRequiresPatch(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { DiffViewer(DiffViewerConfig{}) })
}

func TestDiffViewerRejectsUnknownMode(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { DiffViewer(DiffViewerConfig{Patch: "x", Mode: DiffMode("rainbow")}) })
}

func TestDiffViewerUnifiedHasAddAndRemoveLines(t *testing.T) {
	t.Parallel()
	mustClass(t, string(DiffViewer(DiffViewerConfig{Patch: samplePatch})), "fui-diff-viewer__line--add", "fui-diff-viewer__line--remove", "fui-diff-viewer__line--context")
}

func TestDiffViewerSplitEmitsHeaderRow(t *testing.T) {
	t.Parallel()
	h := string(DiffViewer(DiffViewerConfig{Patch: samplePatch, Mode: DiffSplit, LeftLabel: "Before", RightLabel: "After"}))
	mustClass(t, h, "fui-diff-viewer__header")
	mustContainS(t, h, "Before", "After")
}

func TestDiffViewerSplitEmitsRowsWithBothCells(t *testing.T) {
	t.Parallel()
	mustClass(t, string(DiffViewer(DiffViewerConfig{Patch: samplePatch, Mode: DiffSplit})), "fui-diff-viewer__row", "fui-diff-viewer__cell--add", "fui-diff-viewer__cell--remove")
}

func TestDiffViewerHunkHeaderRendersAsHunk(t *testing.T) {
	t.Parallel()
	mustClass(t, string(DiffViewer(DiffViewerConfig{Patch: samplePatch})), "fui-diff-viewer__hunk")
}

func TestDiffViewerFileHeaderRenders(t *testing.T) {
	t.Parallel()
	mustClass(t, string(DiffViewer(DiffViewerConfig{Patch: samplePatch})), "fui-diff-viewer__file")
}

func TestDiffViewerExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := DiffViewer(DiffViewerConfig{Patch: "+hello", ExtraAttrs: map[string]string{"data-test": "hook", "ROLE": "none", "TabIndex": "-1", "ARIA-LABEL": "Other"}})
	wantRootHook(t, string(h), "root")
	if root, _, _ := strings.Cut(string(h), ">"); strings.Contains(root, "none") || strings.Contains(root, "-1") || strings.Contains(root, "Other") {
		t.Errorf("an extra attribute replaced one the viewer owns: %s", root)
	}
}

func TestEntryListRanksFromStart(t *testing.T) {
	t.Parallel()
	h := string(EntryList(EntryListConfig{
		Label: "Top stories", Ranked: true, Start: 31,
		Entries: []Entry{{Title: "First", Href: "https://example.com/a", Source: "example.com"}, {Title: "Second", Href: "/item/2"}},
	}))
	mustContainS(t, h, `<ol `, `aria-label="Top stories"`, `start="31"`, `href="https://example.com/a"`, `>First</a>`, `>example.com</span>`, `href="/item/2"`)
	mustCount(t, h, `<li `, 2)
}

func TestEntryListUnrankedIsAPlainList(t *testing.T) {
	t.Parallel()
	h := string(EntryList(EntryListConfig{Label: "Saved", Entries: []Entry{{Title: "One", Href: "/1"}}}))
	if !strings.HasPrefix(h, `<ul `) || strings.Contains(h, `start=`) {
		t.Errorf("unranked list should be a <ul> with no start:\n%s", h)
	}
}

func TestEntryListMetaIsCallerMarkup(t *testing.T) {
	t.Parallel()
	h := string(EntryList(EntryListConfig{Label: "Top", Entries: []Entry{{Title: "T", Href: "/t", ID: "e1", Meta: render.HTML(`12 points by <a href="/user/ada">ada</a>`)}}}))
	mustContainS(t, h, `<a href="/user/ada">ada</a>`, `id="e1"`)
}

func TestEntryListEscapesTitleAndScheme(t *testing.T) {
	t.Parallel()
	mustNotContain(t, EntryList(EntryListConfig{Label: "Top", Entries: []Entry{{Title: `<b>x</b>`, Href: "javascript:alert(1)"}}}), "<b>x</b>", "javascript:")
}

func TestEntryListRequiresLabel(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { EntryList(EntryListConfig{Entries: []Entry{{Title: "x", Href: "/x"}}}) })
}

func TestEntryListSheetUsesTokens(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&entryListStyle)
	mustContainS(t, css, "::marker", "var(--color-text-muted", "--ui-entry-list-rank-width")
	item := css[strings.Index(css, ".fui-entry-list__item {"):]
	item = item[:strings.Index(item, "}")]
	mustNotContainS(t, item, "display:")
}

func TestEntryListKeepsListRole(t *testing.T) {
	t.Parallel()
	entries := []Entry{{Title: "a", Href: "/a"}}
	mustContainS(t, string(EntryList(EntryListConfig{Label: "L", Entries: entries})), `role="list"`)
	mustNotContainS(t, string(EntryList(EntryListConfig{Label: "L", Entries: entries, Ranked: true})), `role="list"`)
	for _, ranked := range []bool{false, true} {
		h := string(EntryList(EntryListConfig{Label: "L", Entries: entries, Ranked: ranked, ExtraAttrs: html.Attrs{"role": "feed"}}))
		mustContainS(t, h, `role="feed"`)
	}
}

func TestFactBoxLabelFirstDefaultsToLabelThenValueInSource(t *testing.T) {
	t.Parallel()
	h := string(FactBox(FactBoxConfig{Label: "Prereqs", Value: "Go 1.26+, git"}))
	mustContainS(t, h, `data-cui-comp="ui-fact-box"`, `class="fui-fact-box__label"`, `>Prereqs<`, `class="fui-fact-box__value"`, `Go 1.26+, git`)
	labelIdx := strings.Index(h, "fui-fact-box__label")
	valueIdx := strings.Index(h, "fui-fact-box__value")
	failIf(t, labelIdx == -1 || valueIdx == -1 || labelIdx > valueIdx, "LabelFirst (default) Style must put label before value in source order:\n%s", h)
	mustNotContainS(t, h, "fui-fact-box--value-first")
}

func TestFactBoxValueFirstReversesSourceOrderAndAddsModifier(t *testing.T) {
	t.Parallel()
	h := string(FactBox(FactBoxConfig{Label: "docs", Value: "53", Style: FactStyleValueFirst}))
	mustContainS(t, h, "fui-fact-box--value-first")
	labelIdx := strings.Index(h, "fui-fact-box__label")
	valueIdx := strings.Index(h, "fui-fact-box__value")
	failIf(t, labelIdx == -1 || valueIdx == -1 || valueIdx > labelIdx, "ValueFirst Style must put value BEFORE label in source order:\n%s", h)
}

func TestFactBoxFullWidthFlag(t *testing.T) {
	t.Parallel()
	mustContain(t, FactBox(FactBoxConfig{Label: "x", Value: "y", FullWidth: true}), "fui-fact-box--full")
}

func TestFactBoxValueHTMLOverridesValue(t *testing.T) {
	t.Parallel()
	mustContain(t, FactBox(FactBoxConfig{Label: "Or", ValueHTML: render.Raw(`<code>kiln serve</code>`)}), "<code>kiln serve</code>")
}

func TestFactBoxRequiresLabel(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("FactBox with empty Label should panic")
		}
	}()
	FactBox(FactBoxConfig{Value: "x"})
}

func TestFactBoxRequiresValueOrValueHTML(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("FactBox with empty Value AND empty ValueHTML should panic")
		}
	}()
	FactBox(FactBoxConfig{Label: "x"})
}

func TestFactBoxRejectsUnknownStyle(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("FactBox with unknown Style should panic")
		}
	}()
	FactBox(FactBoxConfig{Label: "x", Value: "y", Style: "huge"})
}

func TestFactBoxExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := FactBox(FactBoxConfig{Label: "Prereqs", Value: "Go", ExtraAttrs: map[string]string{"data-test": "hook"}})
	wantRootHook(t, string(h), "fact box root")
}

func TestFilterChipBarRendersChips(t *testing.T) {
	t.Parallel()
	out := string(FilterChipBar(FilterChipBarConfig{
		Filters: []FilterChip{
			{Label: "Status: Active", DismissPath: "/filters/status/clear"},
			{Label: "Tag: urgent", DismissPath: "/filters/tag/urgent/clear", Variant: StatusWarning},
		},
	}))
	wants := []string{
		`role="group"`, `aria-label="Active filters"`, `Status: Active`, `Tag: urgent`, `data-cui-rpc="/filters/status/clear"`,
		`data-cui-rpc="/filters/tag/urgent/clear"`, `aria-label="Remove filter Status: Active"`, `aria-label="Remove filter Tag: urgent"`, `ui-tag--warning`,
	}
	for _, w := range wants {
		mustContainS(t, out, w)
	}
	mustCount(t, out, `data-cui-rpc-signal="filter-bar"`, 2)
}

func TestFilterChipBarEmpty(t *testing.T) {
	t.Parallel()
	out := string(FilterChipBar(FilterChipBarConfig{}))
	mustContainS(t, out, `role="group"`, `aria-label="Active filters"`)
	mustNotContainS(t, out, "fui-tag")
}

func TestFilterChipBarClearAll(t *testing.T) {
	t.Parallel()
	out := string(FilterChipBar(FilterChipBarConfig{Filters: []FilterChip{{Label: "x", DismissPath: "/x/clear"}}, ClearAllPath: "/filters/clear-all", ClearAllLabel: "Reset filters"}))
	wants := []string{`data-cui-rpc="/filters/clear-all"`, `>Reset filters</a>`, `fui-filter-bar__clear`}
	for _, w := range wants {
		mustContainS(t, out, w)
	}
}

func TestFilterChipBarClearAllOmittedWhenEmpty(t *testing.T) {
	t.Parallel()
	mustNotContain(t, FilterChipBar(FilterChipBarConfig{ClearAllPath: "/filters/clear-all"}), "/filters/clear-all")
}

func TestFilterChipBarRPCSignal(t *testing.T) {
	t.Parallel()
	out := string(FilterChipBar(FilterChipBarConfig{Filters: []FilterChip{{Label: "x", DismissPath: "/x/clear"}}, RPCSignal: "outer-filters", SignalName: "chips", ClearAllPath: "/clear"}))
	mustContainS(t, out, `data-cui-signal="chips"`, `data-cui-signal-mode="html"`)
	mustCount(t, out, `data-cui-rpc-signal="outer-filters"`, 2)
}

func TestFilterChipBarPanicsOnInvalidChip(t *testing.T) {
	t.Parallel()
	cases := []FilterChip{{Label: "", DismissPath: "/x"}, {Label: "x", DismissPath: ""}}
	for i, c := range cases {
		t.Run("case-"+strconv.Itoa(i), func(t *testing.T) {
			defer func() {
				mustTrue(t, recover() != nil, "expected panic for invalid chip")
			}()
			FilterChipBar(FilterChipBarConfig{Filters: []FilterChip{c}})
		})
	}
}

func TestFilterChipBarCustomLabel(t *testing.T) {
	t.Parallel()
	mustContain(t, FilterChipBar(FilterChipBarConfig{Filters: []FilterChip{{Label: "x", DismissPath: "/x"}}, Label: "Search filters"}), `aria-label="Search filters"`)
}

func TestFilterChipBarExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := FilterChipBar(FilterChipBarConfig{
		Filters:    []FilterChip{{Label: "Status: Active", DismissPath: "/filters/status/clear"}},
		ExtraAttrs: map[string]string{"data-test": "hook"},
	})
	wantRootHook(t, string(h), "filter bar root")
}

func TestFilterChipBarIslandSwapContract(t *testing.T) {
	t.Parallel()
	h := string(FilterChipBar(FilterChipBarConfig{
		Label: "Filters", SignalName: "chips", ClearAllPath: "/filters/clear",
		Filters: []FilterChip{{Label: "Open", DismissPath: "/filters/open"}},
	}))
	mustContainS(t, h, `data-cui-signal="chips"`, `data-cui-signal-mode="html"`)
	for _, path := range []string{"/filters/open", "/filters/clear"} {
		action := `data-cui-rpc="` + path + `"`
		_, rest, found := strings.Cut(h, action)
		attrs, _, _ := strings.Cut(rest, ">")
		if !found || !strings.Contains(attrs, `data-cui-rpc-method="POST"`) ||
			!strings.Contains(attrs, `data-cui-rpc-signal="chips"`) {
			t.Errorf("%s must POST and target the bound chips signal:\n%s", path, h)
		}
	}
	mustNotContainS(t, h, "onclick=", "<script", "EventSource")
}

func TestFilterChipDismissPostsBody(t *testing.T) {
	t.Parallel()
	h := string(FilterChipBar(FilterChipBarConfig{Filters: []FilterChip{{Label: "Tag: urgent", DismissPath: "/filters/remove", DismissBody: `{"tag":"urgent"}`}}}))
	start := strings.Index(h, `data-cui-rpc="/filters/remove"`)
	fatalIf(t, start < 0, "no dismiss control for the chip:\n%s", h)
	open := strings.LastIndex(h[:start], "<a")
	el := h[open : start+strings.Index(h[start:], ">")+1]
	mustContainS(t, el, `data-cui-rpc-method="POST"`, `data-cui-rpc-body="{&quot;tag&quot;:&quot;urgent&quot;}"`)
	mustNotContainS(t, el, "data-cui-push-state")
}

func TestFilterRowsValueInputLoadsFieldSheet(t *testing.T) {
	t.Parallel()
	out := string(FilterRows(FilterRowsConfig{
		ID: "f", FieldName: "f", OpName: "op", ValueName: "v",
		Legend: "Filters", FieldLabel: "Field", OpLabel: "Operator", ValueLabel: "Value",
		Fields:    []SelectOption{{Value: "status", Text: "Status"}},
		Operators: []SelectOption{{Value: "eq", Text: "is"}},
		Rows:      []FilterRow{{Field: "status", Op: "eq", Value: "open"}},
	}))
	i := strings.Index(out, `id="f-1-v"`)
	fatalIf(t, i < 0, "no value input:\n%s", out)
	start := strings.LastIndex(out[:i], "<input")
	tag := out[start : strings.Index(out[start:], ">")+start]
	mustContainS(t, tag, `data-cui-comp="ui-form-field"`)
}

func TestFilterRowsKeepUnlistedChoices(t *testing.T) {
	t.Parallel()
	out := string(FilterRows(FilterRowsConfig{
		ID: "f", FieldName: "f", OpName: "op", ValueName: "v",
		Legend: "Filters", FieldLabel: "Field", OpLabel: "Operator", ValueLabel: "Value",
		Fields:    []SelectOption{{Value: "status", Text: "Status"}},
		Operators: []SelectOption{{Value: "eq", Text: "is"}},
		Rows:      []FilterRow{{Field: "gone", Op: "near", Value: "x"}},
	}))
	for _, v := range []string{"gone", "near"} {
		if tag := optionTagFor(out, v); !strings.Contains(tag, "selected") || !strings.Contains(out, ">"+v+"<") {
			t.Errorf("the unlisted %q is not kept and chosen (%q):\n%s", v, tag, out)
		}
	}
}

func dropdownToolbar(extra ...func(*FilterToolbarConfig)) string {
	cfg := FilterToolbarConfig{
		Action: "/invoices", Dropdown: true,
		Search:  &FilterSearch{Name: "q", Value: "acme"},
		Facets:  []Facet{{Name: "status", Label: "Status", Value: "paid", Options: []FacetOption{{Label: "Paid", Value: "paid"}, {Label: "Open", Value: "open"}}}},
		Extra:   []render.HTML{render.HTML(`<input name="filter" aria-label="Filter">`)},
		Applied: 1,
		Tools:   []render.HTML{render.HTML(`<a href="/invoices?cols=amount">Columns</a>`)},
	}
	for _, f := range extra {
		f(&cfg)
	}
	return string(FilterToolbar(cfg))
}

func TestFilterToolbarDropdownLayout(t *testing.T) {
	t.Parallel()
	out := dropdownToolbar()
	if strings.Contains(out, `data-cui-spa`) || !strings.Contains(out, `method="GET"`) {
		t.Fatal("default filter form must preserve native GET navigation")
	}
	fatalIf(t, strings.Count(out, "<form") != 1, "want one form:\n%s", out)
	panel := strings.Index(out, `class="fui-filter-toolbar__panel"`)
	fatalIf(t, panel < 0, "no Filters panel:\n%s", out)
	for _, inside := range []string{`name="status"`, `name="filter"`, "fui-filter-toolbar__apply", "fui-filter-toolbar__reset"} {
		if i := strings.Index(out, inside); i < panel {
			t.Errorf("%q is not inside the Filters panel:\n%s", inside, out)
		}
	}
	search := strings.Index(out, `name="q"`)
	failIf(t, search < 0 || search > strings.Index(out, "fui-filter-toolbar__filters"), "the search is not in the row before the Filters button:\n%s", out)
	mustCount(t, out, "fui-filter-toolbar__apply", 1)
	mustContainS(t, out, `<span class="fui-dropmenu__count" data-cui-internal="">2</span>`)
	if t2 := strings.Index(out, "fui-filter-toolbar__tools"); t2 < strings.Index(out, "fui-filter-toolbar__filters") {
		t.Errorf("the tools are not after the Filters button:\n%s", out)
	}
}

func TestFilterToolbarClientNavigationIsOptIn(t *testing.T) {
	t.Parallel()
	out := dropdownToolbar(func(cfg *FilterToolbarConfig) { cfg.ClientNavigation = true })
	if !strings.Contains(out, `data-cui-spa=""`) || !strings.Contains(out, `method="GET"`) {
		t.Fatal("explicit client navigation lost its progressive GET contract")
	}
}

func TestFilterToolbarResetFollowsClientNavigation(t *testing.T) {
	t.Parallel()
	reset := func(out string) string {
		i := strings.Index(out, "fui-filter-toolbar__reset")
		fatalIf(t, i < 0, "no Reset link:\n%s", out)
		start := strings.LastIndex(out[:i], "<a ")
		end := strings.Index(out[i:], ">")
		return out[start : i+end+1]
	}
	mustContainS(t, reset(dropdownToolbar(func(*FilterToolbarConfig) {})), `data-cui-nav="off"`)
	mustNotContainS(t, reset(dropdownToolbar(func(c *FilterToolbarConfig) { c.ClientNavigation = true })), "data-cui-nav")
}

func TestFilterToolbarDropdownSearchOnly(t *testing.T) {
	t.Parallel()
	out := dropdownToolbar(func(c *FilterToolbarConfig) {
		c.Facets, c.Extra, c.Applied = nil, nil, 0
	})
	mustNotContainS(t, out, "fui-filter-toolbar__filters", "fui-filter-toolbar__apply")
	mustContainS(t, out, `name="q"`)
}

func TestFilterToolbarToolsRefuseAForm(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() {
		dropdownToolbar(func(c *FilterToolbarConfig) {
			c.Tools = []render.HTML{render.HTML(`<FORM method="post"></FORM>`)}
		})
	})
}

func TestFilterToolbarBasic(t *testing.T) {
	t.Parallel()
	out := string(FilterToolbar(FilterToolbarConfig{
		Action: "/customers",
		Facets: []Facet{{Name: "status", Label: "Status", Value: "open", Options: []FacetOption{{Label: "Open", Value: "open"}, {Label: "Closed", Value: "closed"}}}},
	}))
	wants := []string{
		`data-cui-comp="ui-filter-toolbar"`, `<form`, `method="GET"`, `action="/customers"`, `role="search"`, `aria-label="Filters"`,
		`data-cui-comp="ui-select"`, `name="status"`,
		`>Status<`,     // label text
		`>Open<`,       // option
		`>All Status<`, // auto-prepended clear option
		`type="submit"`, `>Apply<`, `>Reset<`,
		`href="/customers"`, // Reset clears all params
	}
	for _, w := range wants {
		mustContainS(t, out, w)
	}
}

func TestFilterToolbarSelectSelected(t *testing.T) {
	t.Parallel()
	out := string(FilterToolbar(FilterToolbarConfig{
		Action: "/tickets",
		Facets: []Facet{{Name: "priority", Label: "Priority", Value: "high", Options: []FacetOption{{Label: "Low", Value: "low"}, {Label: "High", Value: "high"}}}},
	}))
	highOpt := optionTagFor(out, "high")
	mustContainS(t, highOpt, "selected")
	mustNotContainS(t, optionTagFor(out, "low"), "selected")
}

func facetTagFor(kind FacetKind, out, val string) string {
	if kind == FacetPills {
		return inputTagFor(out, val)
	}
	return optionTagFor(out, val)
}

func checkUnlistedFacet(t *testing.T, kind FacetKind) {
	t.Helper()
	out := string(FilterToolbar(FilterToolbarConfig{
		Action: "/tickets",
		Facets: []Facet{{Name: "priority", Label: "Priority", Kind: kind, Value: "urgent",
			Options: []FacetOption{{Label: "Low", Value: "low"}, {Label: "High", Value: "high"}}}},
	}))
	if tag := facetTagFor(kind, out, "urgent"); !strings.Contains(tag, "selected") && !strings.Contains(tag, "checked") {
		t.Errorf("kind %v: unlisted value not chosen (%q)", kind, tag)
	}
	mustContainS(t, out, ">urgent<")
	for _, other := range []string{"", "low", "high"} {
		if o := facetTagFor(kind, out, other); strings.Contains(o, "selected") || strings.Contains(o, "checked") {
			t.Errorf("kind %v: %q chosen beside unlisted value: %s", kind, other, o)
		}
	}
}

func TestFacetKeepsUnlistedValue(t *testing.T) {
	for _, kind := range []FacetKind{FacetSelect, FacetPills} {
		checkUnlistedFacet(t, kind)
		out := string(FilterToolbar(FilterToolbarConfig{
			Action: "/tickets",
			Facets: []Facet{{Name: "priority", Label: "Priority", Kind: kind, Value: "high",
				Options: []FacetOption{{Label: "Low", Value: "low"}, {Label: "High", Value: "high"}}}},
		}))
		mustCount(t, out, `value="high"`, 1)
	}
}

func TestSortKeepsUnlistedValue(t *testing.T) {
	t.Parallel()
	sorts := []SortOption{{Label: "Newest", Value: "-created"}, {Label: "Name", Value: "name"}}
	out := string(FilterToolbar(FilterToolbarConfig{Action: "/tickets", Sort: sorts, SortValue: "-priority"}))
	mustContainS(t, optionTagFor(out, "-priority"), "selected")
	mustContainS(t, out, ">-priority<")
	for _, other := range []string{"-created", "name"} {
		mustNotContainS(t, optionTagFor(out, other), "selected")
	}
	for _, v := range []string{"", "name"} {
		out := string(FilterToolbar(FilterToolbarConfig{Action: "/tickets", Sort: sorts, SortValue: v}))
		mustCount(t, out, "<option", 2)
	}
}

func optionTagFor(html, val string) string {
	for seg := range strings.SplitSeq(html, "<option") {
		if !strings.Contains(seg, `value="`+val+`"`) {
			continue
		}
		if before, _, ok := strings.Cut(seg, ">"); ok {
			return before
		}
	}
	return ""
}

func TestFilterToolbarPills(t *testing.T) {
	t.Parallel()
	out := string(FilterToolbar(FilterToolbarConfig{
		Action: "/tickets",
		Facets: []Facet{{
			Name: "state", Label: "State", Kind: FacetPills, Value: "waiting",
			Options: []FacetOption{{Label: "Open", Value: "open"}, {Label: "Waiting On Customer", Value: "waiting"}},
		}},
	}))
	wants := []string{
		`<fieldset`, `<legend`, `>State<`, `type="radio"`, `name="state"`, `value="waiting"`, `Waiting On Customer`, `fui-filter-toolbar__pill`,
		`>All<`, // auto-prepended clear pill
	}
	for _, w := range wants {
		mustContainS(t, out, w)
	}
	waitingTag := inputTagFor(out, "waiting")
	mustContainS(t, waitingTag, "checked")
	mustNotContainS(t, inputTagFor(out, "open"), "checked")
}

func TestFilterToolbarSearchAndSort(t *testing.T) {
	t.Parallel()
	out := string(FilterToolbar(FilterToolbarConfig{
		Action:    "/customers",
		Facets:    []Facet{{Name: "plan", Label: "Plan", Options: []FacetOption{{Label: "Pro", Value: "pro"}}}},
		Search:    &FilterSearch{Name: "q", Value: "acme", Placeholder: "Search customers…"},
		Sort:      []SortOption{{Label: "Newest", Value: "created_desc"}, {Label: "Name A–Z", Value: "name_asc"}},
		SortValue: "name_asc",
	}))
	wants := []string{
		`name="q"`, `value="acme"`, `Search customers…`,
		`name="sort"`, // default sort field name
		`>Sort by<`,   // default sort label
		`>Newest<`, `>Name A–Z<`,
	}
	for _, w := range wants {
		mustContainS(t, out, w)
	}
	mustContainS(t, optionTagFor(out, "name_asc"), "selected")
}

func TestFilterToolbarHideReset(t *testing.T) {
	t.Parallel()
	out := string(FilterToolbar(FilterToolbarConfig{Action: "/x", HideReset: true, Facets: []Facet{{Name: "a", Label: "A", Options: []FacetOption{{Label: "One", Value: "1"}}}}}))
	mustNotContainS(t, out, ">Reset<")
}

func TestFilterToolbarCustomLabels(t *testing.T) {
	t.Parallel()
	out := string(FilterToolbar(FilterToolbarConfig{
		Action: "/x", Label: "Refine results", ApplyLabel: "Filter", ResetLabel: "Clear",
		Facets: []Facet{{Name: "a", Label: "A", Options: []FacetOption{{Label: "One", Value: "1"}}}},
	}))
	mustContainS(t, out, `aria-label="Refine results"`, `>Filter<`, `>Clear<`)
}

func TestFilterToolbarPanics(t *testing.T) {
	t.Parallel()
	cases := []func(){
		func() { // no Action
			FilterToolbar(FilterToolbarConfig{Facets: []Facet{{Name: "a", Label: "A", Options: []FacetOption{{Label: "x", Value: "x"}}}}})
		},
		func() { // no facets, no search, no sort → empty toolbar is useless
			FilterToolbar(FilterToolbarConfig{Action: "/x"})
		},
		func() { // facet without Name
			FilterToolbar(FilterToolbarConfig{Action: "/x", Facets: []Facet{{Label: "A", Options: []FacetOption{{Label: "x", Value: "x"}}}}})
		},
		func() { // facet without options
			FilterToolbar(FilterToolbarConfig{Action: "/x", Facets: []Facet{{Name: "a", Label: "A"}}})
		},
	}
	for i, fn := range cases {
		t.Run("case-"+strconv.Itoa(i), func(t *testing.T) {
			mustPanic(t, func() { fn() })
		})
	}
}

func TestFilterToolbarSearchOnly(t *testing.T) {
	t.Parallel()
	mustContain(t, FilterToolbar(FilterToolbarConfig{Action: "/q", Search: &FilterSearch{Name: "q"}}), `name="q"`)
}

func TestFilterToolbarExtraAttrsCannotOverrideOwned(t *testing.T) {
	t.Parallel()
	h := FilterToolbar(FilterToolbarConfig{
		Action:     "/list",
		Sort:       []SortOption{{Value: "x", Label: "X"}},
		ExtraAttrs: map[string]string{"data-test": "hook", "action": "javascript:alert(1)", "method": "evil", "Class": "evil"},
	})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`, `action="/list"`, `method="GET"`)
	mustNotContainS(t, root, "evil", "javascript:")
}

func TestFilterToolbarHiddenCarriesRequestState(t *testing.T) {
	t.Parallel()
	out := string(FilterToolbar(FilterToolbarConfig{
		Action: "/orders",
		Search: &FilterSearch{Name: "q"},
		Hidden: []HiddenField{{Name: "view", Value: "open"}, {Name: "tab", Value: "due_sort=amount"}},
	}))
	mustContainS(t, out, `<input data-cui-internal="" name="view" type="hidden" value="open">`, `name="tab"`)
	defer func() {
		mustTrue(t, recover() != nil, "a Hidden name colliding with a control must panic")
	}()
	FilterToolbar(FilterToolbarConfig{Action: "/orders", Search: &FilterSearch{Name: "q"}, Hidden: []HiddenField{{Name: "q", Value: "stale"}}})
}

func TestFilterHiddenRefusesDefaultSortName(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() {
		FilterToolbar(FilterToolbarConfig{Action: "/orders", Sort: []SortOption{{Label: "Newest", Value: "new"}}, Hidden: []HiddenField{{Name: "sort", Value: "old"}}})
	})
}

func TestFilterSearchShortcut(t *testing.T) {
	t.Parallel()
	h := string(FilterToolbar(FilterToolbarConfig{Action: "/orders", Search: &FilterSearch{Name: "q", Shortcut: "/"}}))
	mustContainS(t, h, `data-hui-shortcut-focus="/"`, `data-hui-shortcut-target="#filter-search-q"`, `data-cui-comp="ui-shortcut-hint"`)
	mustNotContain(t, FilterToolbar(FilterToolbarConfig{Action: "/orders", Search: &FilterSearch{Name: "q"}}), "data-hui-shortcut")
}

func TestJSONViewerRendersPrimitives(t *testing.T) {
	t.Parallel()
	h := string(JSONViewer(JSONViewerConfig{Value: "hello"}))
	mustContainS(t, h, "&quot;hello&quot;")
	n := string(JSONViewer(JSONViewerConfig{Value: 42}))
	mustContainS(t, n, "42")
	b := string(JSONViewer(JSONViewerConfig{Value: true}))
	mustContainS(t, b, "true")
	mustContain(t, JSONViewer(JSONViewerConfig{Value: nil}), "null")
}

func TestJSONViewerRendersObjectAsDetails(t *testing.T) {
	t.Parallel()
	h := string(JSONViewer(JSONViewerConfig{Value: map[string]any{"a": 1, "b": "two"}}))
	mustContainS(t, h, "<details ")
	mustClass(t, h, "fui-json-viewer__key")
}

func TestJSONViewerRendersArrayAsDetails(t *testing.T) {
	t.Parallel()
	mustContain(t, JSONViewer(JSONViewerConfig{Value: []any{1, 2, 3}}), "<details ", ">0</span>", ">2</span>")
}

func TestJSONViewerEmptyContainersInline(t *testing.T) {
	t.Parallel()
	h := string(JSONViewer(JSONViewerConfig{Value: []any{}}))
	mustContainS(t, h, "[]")
	mustNotContainS(t, h, "<details ")
}

func TestJSONViewerOpenDepthControlsOpen(t *testing.T) {
	t.Parallel()
	deep := map[string]any{"outer": map[string]any{"inner": "x"}}
	closed := string(JSONViewer(JSONViewerConfig{Value: deep, OpenDepth: 0}))
	mustCount(t, closed, `open=""`, 1)
	openAll := string(JSONViewer(JSONViewerConfig{Value: deep, OpenDepth: -1}))
	mustTrue(t, strings.Count(openAll, `open=""`) >= 2, "OpenDepth=-1 should open every node:\n%s", openAll)
}

func TestJSONViewerMaxStringLenTruncates(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", 200)
	mustContain(t, JSONViewer(JSONViewerConfig{Value: long, MaxStringLen: 10}), "…")
}

func TestJSONViewerExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := JSONViewer(JSONViewerConfig{Value: map[string]any{"k": 1}, ExtraAttrs: map[string]string{"data-test": "hook"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
}

func TestJSONViewerScalarAndColonPartsCarryClasses(t *testing.T) {
	t.Parallel()
	h := string(JSONViewer(JSONViewerConfig{Value: map[string]any{"s": "text", "n": 1, "b": true, "nil": nil, "e": map[string]any{}}}))
	mustContainS(t, h, `fui-json-viewer__str`, `fui-json-viewer__num`, `fui-json-viewer__bool`, `fui-json-viewer__null`, `fui-json-viewer__empty`, `fui-json-viewer__colon`, `fui-json-viewer__type`, `fui-json-viewer__count`)
}

func TestJSONViewerCSSColoursStringsAndSpacesColons(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&jsonViewerStyle)
	mustContainS(t, css, `.fui-json-viewer__str { color:`, ".fui-json-viewer__colon {", "margin-inline-end")
}

func TestJSONViewerEllipsizeStringsKeepsTheFullValue(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("abcdefghij", 30)
	h := string(JSONViewer(JSONViewerConfig{Value: map[string]any{"token": long}, EllipsizeStrings: true}))
	mustContainS(t, h, "fui-json-viewer--ellipsis", "&quot;"+long+"&quot;")
	mustNotContainS(t, string(JSONViewer(JSONViewerConfig{Value: "x"})), "fui-json-viewer--ellipsis")
	css := sheetCSS(&jsonViewerStyle)
	at := strings.Index(css, `.fui-json-viewer--ellipsis .fui-json-viewer__item > .fui-json-viewer__str {`)
	fatalIf(t, at < 0, "no ellipsis rule for the string span:\n%s", css)
	rule := css[at : at+strings.IndexByte(css[at:], '}')]
	mustContainS(t, rule, "text-overflow: ellipsis", "white-space: nowrap", "min-inline-size: 0")
}

func TestRecordSummaryRendersBoundedCompositionSlots(t *testing.T) {
	t.Parallel()
	h := string(RecordSummary(RecordSummaryConfig{
		Title: "API latency regression", Eyebrow: "INC-2841 · Payments", Description: "Elevated latency is affecting card authorizations.",
		Status: render.Raw(`<span>SEV-1 active</span>`), Highlight: render.Raw(`<aside>Next decision at 14:30</aside>`),
		Metrics: render.Raw(`<dl>signals</dl>`), Aside: render.Raw(`<div>Bridge roster</div>`),
		Footer: render.Raw(`<span>Commander: Mina</span>`), Actions: render.Raw(`<a href="/incident">Open incident</a>`),
		Tone: RecordSummaryToneDanger, HeadingLevel: 2, ID: "incident-summary", Class: "extra",
	}))
	mustContainS(t, h, `data-cui-comp="ui-record-summary"`, `class="fui-record-summary fui-record-summary--danger extra"`, `id="incident-summary"`, `<h2 class="fui-record-summary__title"`, `>API latency regression</h2>`, `fui-record-summary__status`, `Next decision at 14:30`, `fui-record-summary__metrics`, `fui-record-summary__aside`, `Bridge roster`, `fui-record-summary__lead--with-support`, `Commander: Mina`, `fui-record-summary__actions`, `Open incident`)
}

func TestRecordSummaryDefaultsToH1AndNeutralTone(t *testing.T) {
	t.Parallel()
	h := string(RecordSummary(RecordSummaryConfig{Title: "Overview"}))
	if !strings.Contains(h, `<h1 class="fui-record-summary__title"`) || !strings.Contains(h, `>Overview</h1>`) {
		t.Fatalf("default heading must be h1:\n%s", h)
	}
	fatalIf(t, classTokenPrefixPresent(h, "fui-record-summary--"), "neutral summary must not add a tone variant:\n%s", h)
}

func TestRecordSummaryCSSControlsMobileScaleAndActionWidth(t *testing.T) {
	t.Parallel()
	css := recordSummaryCSS(style.Theme{})
	mustContainS(t, css, `[data-cui-comp="ui-record-summary"]`, `border: var(--stroke-thin, 1px) solid color-mix(in oklab, var(--ui-record-summary-accent,`, `inline-size: fit-content`, `grid-template-columns: minmax(0, 1fr) minmax(15rem, 0.55fr)`, `border-inline-start: var(--stroke-thin, 1px) solid var(--color-border, #e4e4e7)`, `@media (max-width: 720px)`, `container-type: inline-size`, `@container (max-width: 36rem)`, `overflow-wrap: anywhere`, `font-size: var(--ui-record-summary-title-size-mobile, var(--text-2xl, 1.5rem))`, `order: -1`)
	mbCSS := metricBandCSS(style.Theme{})
	mustContainS(t, mbCSS, `@container (max-width: 32rem)`)
	mustNotContainS(t, mbCSS, `container-type: inline-size`)
	mustNotContainS(t, css, "4px solid")
}

func TestRecordSummaryAsideFillsSupportColumn(t *testing.T) {
	t.Parallel()
	css := recordSummaryCSS(style.Theme{})
	want := `[data-cui-comp="ui-record-summary"] .fui-record-summary__aside {`
	idx := strings.Index(css, want)
	fatalIf(t, idx < 0, "RecordSummary CSS missing aside rule:\n%s", css)
	block := css[idx:]
	if end := strings.Index(block, "}"); end > 0 {
		block = block[:end]
	}
	body := block[len(want):]
	found := false
	for _, decl := range strings.Split(body, ";") {
		if strings.TrimSpace(decl) == "inline-size: 100%" {
			found = true
			break
		}
	}
	fatalIf(t, !found, "fui-record-summary__aside must set inline-size: 100%%:\n%s", block)
}

func TestRecordSummaryRejectsInvalidConfig(t *testing.T) {
	t.Parallel()
	for name, fn := range map[string]func(){
		"missing title": func() { RecordSummary(RecordSummaryConfig{}) },
		"bad tone":      func() { RecordSummary(RecordSummaryConfig{Title: "x", Tone: "loud"}) },
		"bad heading":   func() { RecordSummary(RecordSummaryConfig{Title: "x", HeadingLevel: 7}) },
	} {
		t.Run(name, func(t *testing.T) { assertUIPanics(t, fn) })
	}
}

func TestMetricBandRendersSemanticSignals(t *testing.T) {
	t.Parallel()
	h := string(MetricBand(MetricBandConfig{
		Label: "Incident signals",
		Items: []MetricBandItem{{Label: "Impact", Value: "32%", Hint: "checkout requests"}, {Label: "Started", Value: "13:42 UTC"}, {Label: "Owner", Value: "Payments"}},
	}))
	mustContainS(t, h, `data-cui-comp="ui-metric-band"`, `class="fui-metric-band fui-metric-band--3"`, `aria-label="Incident signals"`, `<dt class="fui-metric-band__label">Impact</dt>`, `<dd class="fui-metric-band__value">32%</dd>`, `<dd class="fui-metric-band__hint">checkout requests</dd>`)
}

func TestMetricBandCSSIsFlatWideAndTwoColumnMobile(t *testing.T) {
	t.Parallel()
	css := metricBandCSS(style.Theme{})
	mustContainS(t, css, `grid-template-columns: repeat(4, minmax(0, 1fr))`, `@media (max-width: 720px)`, `grid-template-columns: repeat(2, minmax(0, 1fr))`, `.fui-metric-band--3 .fui-metric-band__item:last-child`, `.fui-metric-band--5 .fui-metric-band__item:last-child`, `grid-column: 1 / -1`, `text-align: center`, `font-variant-numeric: tabular-nums`, `:not(.fui-metric-band--1) .fui-metric-band__item:nth-child(odd)`)
}

func TestMetricBandRejectsInvalidItems(t *testing.T) {
	t.Parallel()
	tooMany := make([]MetricBandItem, 7)
	for i := range tooMany {
		tooMany[i] = MetricBandItem{Label: "x", Value: "y"}
	}
	for name, fn := range map[string]func(){
		"empty":         func() { MetricBand(MetricBandConfig{}) },
		"too many":      func() { MetricBand(MetricBandConfig{Items: tooMany}) },
		"missing label": func() { MetricBand(MetricBandConfig{Items: []MetricBandItem{{Value: "x"}}}) },
		"missing value": func() { MetricBand(MetricBandConfig{Items: []MetricBandItem{{Label: "x"}}}) },
	} {
		t.Run(name, func(t *testing.T) { assertUIPanics(t, fn) })
	}
}

func assertUIPanics(t *testing.T, fn func()) {
	t.Helper()
	mustPanic(t, func() { fn() })
}

func TestRecordSummaryExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := RecordSummary(RecordSummaryConfig{Title: "Deploy", ExtraAttrs: map[string]string{"data-test": "hook"}})
	wantRootHook(t, string(h), "article")
}

func TestMetricBandExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := MetricBand(MetricBandConfig{Items: []MetricBandItem{{Label: "L", Value: "V"}}, ExtraAttrs: map[string]string{"data-test": "hook", "aria-label": "evil"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
	mustNotContainS(t, root, "evil")
}

func TestSelectionWrapsBarAndBody(t *testing.T) {
	t.Parallel()
	out := string(Selection(SelectionConfig{ID: "s", Bar: render.HTML(`<form id="bulk"></form>`), Body: render.HTML(`<table id="rows"></table>`)}))
	mustContainS(t, out, `<div class="fui-selection" id="s" data-cui-comp="ui-selection">`, `<div class="fui-selection__bar"><form id="bulk"></form></div>`, `<div class="fui-selection__body"><table id="rows"></table></div>`)
	mustTrue(t, strings.Index(out, "__bar") <= strings.Index(out, "__body"), "the bar is not before the body:\n%s", out)
}

func TestSelectionRefusals(t *testing.T) {
	t.Parallel()
	for name, cfg := range map[string]SelectionConfig{"no bar": {Body: render.Text("x")}, "no body": {Bar: render.Text("x")}} {
		t.Run(name, func(t *testing.T) {
			mustPanic(t, func() { Selection(cfg) })
		})
	}
}

func TestSelectionHidesOnlyWhereHasWorks(t *testing.T) {
	t.Parallel()
	css := selectionStyle.Entry().CSSFor(style.DefaultTheme())
	at := strings.Index(css, "@supports selector(:has(*))")
	hide := strings.Index(css, "display: none")
	failIf(t, at < 0 || hide < at, "the bar's hide rule is not inside @supports selector(:has(*)):\n%s", css)
}

func TestSelectionFloating(t *testing.T) {
	t.Parallel()
	out := string(Selection(SelectionConfig{ID: "s", Floating: true, Form: "bulk", Bar: render.HTML(`<form id="bulk"></form>`), Body: render.HTML(`<table id="rows"></table>`)}))
	mustTrue(t, strings.Index(out, "__body") <= strings.Index(out, "__bar"), "a floating bar is not after the body:\n%s", out)
	mustContainS(t, out, `fui-selection--floating`, `<span class="fui-selection__count" data-cui-internal=""><span data-hui-selection-count="">0</span> selected</span>`, `data-hui-selection=""`, `<button aria-label="Clear selection" class="fui-selection__clear" data-cui-internal="" form="bulk" type="reset">`)
	mustNotContain(t, Selection(SelectionConfig{Floating: true, Bar: render.HTML(`<p>bar</p>`), Body: render.HTML(`<p>body</p>`)}), `type="reset"`)
}

func TestSelectionIgnoresSelectAll(t *testing.T) {
	t.Parallel()
	css := selectionStyle.Entry().CSSFor(style.DefaultTheme())
	mustContainS(t, css, `:not([data-hui-table-select-all]):not(.fui-selection__body form input):checked`)
}

func TestSelectionControlHelpersBindFormAndName(t *testing.T) {
	t.Parallel()
	ctx := render.WithIDScope(context.Background())
	sel := SelectionConfig{Ctx: ctx, Form: "bulk-pay", Name: "paid", Floating: true}

	col := sel.SelectAll("Select all unpaid")
	failIf(t, col.Header != "Select all unpaid" || col.SelectAll != "paid" || !col.Fit || col.Phone != PhoneLead, "unexpected SelectAll column: %+v", col)
	visible := string(sel.Checkbox("1048", "Invoice #1048"))
	mustContainS(t, visible, `id="bulk-pay-paid-1048"`, `name="paid"`, `value="1048"`, `form="bulk-pay"`, "Invoice #1048")
	mustNotContainS(t, visible, "fui-visually-hidden")

	row := string(sel.RowCheckbox("1046", "Select invoice #1046"))
	mustContainS(t, row, `id="bulk-pay-paid-1046"`, `name="paid"`, `value="1046"`, `form="bulk-pay"`, "fui-visually-hidden")

	first := string(sel.RowCheckbox("a/b", "First"))
	second := string(sel.RowCheckbox("a b", "Second"))
	if !strings.Contains(first, `id="bulk-pay-paid-a-b"`) || !strings.Contains(second, `id="bulk-pay-paid-a-b-2"`) {
		t.Errorf("colliding slugs should get unique scoped IDs:\nfirst=%s\nsecond=%s", first, second)
	}
}

func TestSelectionControlHelpersRefuseIncompleteConfig(t *testing.T) {
	t.Parallel()
	cases := map[string]func(){
		"selectAll no name": func() { SelectionConfig{Form: "f"}.SelectAll("All") },
		"checkbox no form":  func() { SelectionConfig{Name: "ids"}.Checkbox("1", "One") },
		"checkbox no name":  func() { SelectionConfig{Form: "f"}.Checkbox("1", "One") },
		"checkbox no value": func() { SelectionConfig{Form: "f", Name: "ids"}.Checkbox("", "One") },
		"checkbox no label": func() { SelectionConfig{Form: "f", Name: "ids"}.Checkbox("1", "") },
		"row no form":       func() { SelectionConfig{Name: "ids"}.RowCheckbox("1", "One") },
	}
	for name, fn := range cases {
		t.Run(name, func(t *testing.T) {
			mustPanic(t, func() { fn() })
		})
	}
}

func TestSelectionCustomBarAndSignal(t *testing.T) {
	t.Parallel()
	custom := string(Selection(SelectionConfig{
		ID: "s", Floating: true, CustomBar: true, Form: "bulk", SignalName: "picked", Copy: "/export.csv",
		Bar: render.HTML(`<form id="bulk"><button type="reset">Clear</button></form>`), Body: render.HTML(`<p>rows</p>`),
	}))
	mustContainS(t, custom, `fui-selection--floating`, `fui-selection--custom-bar`, `data-hui-selection=""`, `data-hui-selection-signal="picked"`)
	mustNotContainS(t, custom, `fui-selection__count`, `fui-selection__clear`, `data-hui-selection-copy`)
	above := string(Selection(SelectionConfig{SignalName: "picked", Bar: render.HTML(`<p>bar</p>`), Body: render.HTML(`<p>body</p>`)}))
	mustContainS(t, above, `data-hui-selection=""`, `data-hui-selection-signal="picked"`)

	for _, bad := range []string{"__proto__", "constructor", "prototype"} {
		t.Run("reserved-"+bad, func(t *testing.T) {
			defer func() {
				fatalIf(t, recover() == nil, "expected panic for reserved signal %q", bad)
			}()
			Selection(SelectionConfig{SignalName: bad, Bar: render.Text("b"), Body: render.Text("r")})
		})
	}
}

func TestSelectionItemBindsCustomContent(t *testing.T) {
	t.Parallel()
	ctx := render.WithIDScope(context.Background())
	sel := SelectionConfig{Ctx: ctx, Form: "avatar-invite", Name: "member"}
	got := string(sel.Item("ada", "Select Ada Lovelace", Avatar(AvatarConfig{Name: "Ada Lovelace"})))
	mustContainS(t, got, `class="fui-selection__item"`, `class="fui-selection__item-input"`, `type="checkbox"`, `name="member"`, `value="ada"`, `form="avatar-invite"`, `id="avatar-invite-member-item-ada"`, `aria-label="Select Ada Lovelace"`, `class="fui-selection__item-content"`, `AL`)
}

func TestSelectionIDsWithoutScope(t *testing.T) {
	t.Parallel()
	sel := SelectionConfig{Form: "bulk", Name: "rows"}
	other := SelectionConfig{Form: "bulk", Name: "groups"}
	team := SelectionConfig{Form: "bulk", Name: "rows-team"}
	itemName := SelectionConfig{Form: "bulk", Name: "rows-item"}
	items := []render.HTML{
		sel.Checkbox("Sales/A", "First"),
		sel.RowCheckbox("sales-a", "Second"),
		sel.Item("sales a", "Third", render.Text("Tile")),
		sel.Checkbox("42", "Fourth"),
		sel.RowCheckbox("42", "Fourth row"),
		sel.Item("42", "Fifth", render.Text("Tile")),
		sel.Checkbox("item-42", "Item-42 checkbox"),
		itemName.Checkbox("42", "Rows-item checkbox"),
		sel.RowCheckbox("team-a", "Rows team-a"),
		team.RowCheckbox("a", "Rows-team a"),
		other.RowCheckbox("42", "Sixth"),
	}
	seen := map[string]bool{}
	for _, item := range items {
		_, tail, _ := strings.Cut(string(item), ` id="`)
		id, _, ok := strings.Cut(tail, `"`)
		failIf(t, !ok || id == "" || seen[id], "missing or duplicate id %q: %s", id, item)
		seen[id] = true
	}
}

var cssRule = regexp.MustCompile(`(?s)([^{}]+)\{([^{}]*)\}`)

func TestSortableListGripAloneTakesTheTouch(t *testing.T) {
	t.Parallel()
	css := sortablelistCSS(style.Theme{})
	var touch []string
	for _, m := range cssRule.FindAllStringSubmatch(css, -1) {
		if strings.Contains(m[2], "touch-action") {
			touch = append(touch, strings.TrimSpace(m[1]))
		}
	}
	fatalIf(t, len(touch) != 1 || !strings.HasSuffix(touch[0], ".fui-sortablelist__grip") || !strings.Contains(css, "touch-action: none"), "touch-action must sit on the grip rule alone, found it on %q", touch)
	mustContainS(t, css, ".is-drop-before", ".is-drop-after", "].is-drop-target")
	for _, m := range cssRule.FindAllStringSubmatch(css, -1) {
		failIf(t, strings.Contains(m[1], "is-drop") && strings.Contains(m[2], "background"), "a landing mark is drawn with a background, which forced colours drop: %s", strings.TrimSpace(m[1]))
	}
}

func TestStatStrip(t *testing.T) {
	t.Parallel()
	out := string(StatStrip(StatStripConfig{Label: "Figures", Cells: []render.HTML{StatCard(StatCardConfig{Label: "MRR", Value: "$1", Plain: true}), StatCard(StatCardConfig{Label: "Due", Value: "3", Plain: true})}}))
	mustContainS(t, out, `class="fui-stat-strip fui-stat-strip--2"`, `role="group"`, `aria-label="Figures"`, `<div class="fui-stat-strip__cell"><div class="fui-stat-card fui-stat-card--plain"`)
	for name, cells := range map[string][]render.HTML{"none": nil, "seven": make([]render.HTML, 7)} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				fatalIf(t, recover() == nil, "expected a panic")
			}()
			StatStrip(StatStripConfig{Cells: cells})
		})
	}
}

func TestStatCardPlainDropsItsFrame(t *testing.T) {
	t.Parallel()
	css := statCardStyle.Entry().CSSFor(style.DefaultTheme())
	at := strings.Index(css, `.fui-stat-card--plain`)
	failIf(t, at < 0 || !strings.Contains(css[at:], "border: 0") || !strings.Contains(css[at:], "box-shadow: none"), "no plain variant that drops the card's frame:\n%s", css)
	mustNotContainS(t, string(StatCard(StatCardConfig{Label: "a", Value: "1"})), "--plain")
}

func TestStatCardTile(t *testing.T) {
	t.Parallel()
	mustContainS(t, string(StatCard(StatCardConfig{Label: "a", Value: "1", Icon: "users", Tile: true})), "fui-stat-card--tile")
	css := statCardStyle.Entry().CSSFor(style.DefaultTheme())
	mustContainS(t, css, `grid-template-areas: "icon . action" "label label label"`)
}

func sweepDataPanics(t *testing.T, want string, fn func()) {
	t.Helper()
	defer func() {
		t.Helper()
		r := recover()
		fatalIf(t, r == nil || !strings.Contains(fmt.Sprint(r), want), "want a panic holding %q, got %v", want, r)
	}()
	fn()
}

func TestSweepDataCardsWrapEachCellInOneValue(t *testing.T) {
	t.Parallel()
	h := string(DataTableRows(DataTableConfig{Responsive: ResponsiveCards}, []Column{{Key: "role", Header: "Role"}}, []Row{{Cells: map[string]render.HTML{"role": `Role <b>·</b> billing`}}}))
	mustContainS(t, h, `<span class="fui-data-table__value">Role <b>·</b> billing</span>`)
	h = string(DataTableRows(DataTableConfig{}, []Column{{Key: "role", Header: "Role"}}, []Row{{Cells: map[string]render.HTML{"role": "x"}}}))
	mustNotContainS(t, h, "fui-data-table__value")
}

func TestSweepDataTruncateExcludesWrapAndFit(t *testing.T) {
	t.Parallel()
	for name, col := range map[string]Column{"wrap": {Key: "v", Truncate: true, Wrap: true}, "fit": {Key: "v", Truncate: true, Fit: true}} {
		t.Run(name, func(t *testing.T) {
			sweepDataPanics(t, "Truncate with Wrap or Fit", func() {
				DataTableRows(DataTableConfig{}, []Column{col}, nil)
			})
		})
	}
}

func TestSweepDataTableStatusIsVisuallyHidden(t *testing.T) {
	t.Parallel()
	h := string(DataTableRows(DataTableConfig{}, []Column{{Key: "a", Header: "A", Sortable: true}}, []Row{{Cells: map[string]render.HTML{"a": "x"}}}))
	at := strings.Index(h, `role="status"`)
	fatalIf(t, at < 0, "no status span:\n%s", h)
	tag := h[strings.LastIndex(h[:at], "<"):at]
	mustContainS(t, tag, "fui-visually-hidden")
}

func TestSweepDataPillIDsStayDistinct(t *testing.T) {
	t.Parallel()
	h := string(FilterToolbar(FilterToolbarConfig{Action: "/x", Facets: []Facet{{Name: "car", Label: "Car", Kind: FacetPills, Options: []FacetOption{{Label: "Red Car", Value: "red car"}, {Label: "red car", Value: "Red Car"}}}}}))
	ids := map[string]int{}
	for _, part := range strings.Split(h, `id="`)[1:] {
		ids[part[:strings.Index(part, `"`)]]++
	}
	for id, n := range ids {
		mustTrue(t, n <= 1, "id %q is drawn %d times:\n%s", id, n, h)
	}
	if strings.Count(h, `type="radio"`) != 3 {
		t.Fatalf("no pills:\n%s", h)
	}
}

func TestSweepDataFilterToolbarRefusesNegativeApplied(t *testing.T) {
	t.Parallel()
	sweepDataPanics(t, "Applied must not be negative", func() {
		FilterToolbar(FilterToolbarConfig{Action: "/x", Search: &FilterSearch{Name: "q"}, Applied: -1})
	})
}

func TestSweepDataChangeListNamesBothSides(t *testing.T) {
	t.Parallel()
	h := string(ChangeList(ChangeListConfig{Changes: []Change{{Label: "Plan", From: "Free", To: ""}}}))
	del := h[strings.Index(h, "<del"):strings.Index(h, "</del>")]
	ins := h[strings.Index(h, "<ins"):strings.Index(h, "</ins>")]
	if !strings.Contains(del, `<span class="fui-visually-hidden"`) || !strings.Contains(del, ">from <") || !strings.Contains(del, "Free") {
		t.Errorf("the old value is not led by a hidden from: %s", del)
	}
	mustContainS(t, ins, ">to <", "—")
	sweepDataPanics(t, "requires at least one Change", func() { ChangeList(ChangeListConfig{}) })
}

func TestSweepDataEntryListItemsKeepTheirMarker(t *testing.T) {
	t.Parallel()
	css := entryListStyle.Entry().CSSFor(style.DefaultTheme())
	at := strings.Index(css, ".fui-entry-list__item {")
	fatalIf(t, at < 0, "no item rule:\n%s", css)
	rule := css[at : at+strings.Index(css[at:], "}")]
	mustNotContainS(t, rule, "display")
}

func TestSweepDataSortableListItemsIsBareRows(t *testing.T) {
	t.Parallel()
	h := string(SortableListItems(SortableListConfig{Label: "Todo", Items: []SortableItem{{Key: "a", Label: "A"}}}))
	mustNotContainS(t, h, "data-cui-comp", "<ol")
	failIf(t, !strings.HasPrefix(strings.TrimSpace(h), "<li"), "the fragment does not start with a row:\n%s", h)
}

func TestSweepDataFilterRowsBlankRowTakesFirstOperator(t *testing.T) {
	t.Parallel()
	h := string(FilterRows(FilterRowsConfig{
		ID: "fr", FieldName: "f", OpName: "o", ValueName: "v",
		Legend: "Filters", FieldLabel: "Field", OpLabel: "Op", ValueLabel: "Value",
		Operators: []SelectOption{{Value: "eq", Text: "is"}, {Value: "ne", Text: "is not"}},
		Rows:      []FilterRow{{Field: "a", Op: "ne", Value: "x"}},
	}))
	blank := h[strings.Index(h, `id="fr-2-o"`):]
	blank = blank[:strings.Index(blank, "</select>")]
	if !strings.Contains(blank, `value="eq" selected`) && !strings.Contains(blank, `selected="" value="eq"`) {
		t.Errorf("the blank row's operator is not the first one:\n%s", blank)
	}
	if !strings.Contains(h, `id="fr-2-v"`) || strings.Contains(h, `id="fr-3-v"`) {
		t.Errorf("want the one row then exactly one blank row:\n%s", h)
	}
}

func TestSweepDataColumnPickerMovesOnlyShownColumns(t *testing.T) {
	t.Parallel()
	h := string(ColumnPicker(ColumnPickerConfig{ID: "cols", Label: "Columns", Columns: []ColumnChoice{
		{Label: "Name", Shown: true, ToggleHref: "/l?hide=name", UpHref: "", DownHref: "/l?down=name"},
		{Label: "Email", ToggleHref: "/l?show=email", UpHref: "/l?up=email", DownHref: "/l?down=email"},
	}}))
	mustCount(t, h, "fui-colpick__move", 2)
	mustNotContainS(t, h, "up=email", "down=email")
	if !strings.Contains(h, `<span aria-disabled="true"`) && !strings.Contains(h, `aria-disabled="true" class="fui-colpick__move"`) {
		t.Errorf("an empty UpHref did not draw a disabled control:\n%s", h)
	}
}

func TestSweepDataSelectionCopyNeedsFloating(t *testing.T) {
	t.Parallel()
	cfg := SelectionConfig{Copy: "/export", Bar: render.HTML(`<p>bar</p>`), Body: render.HTML(`<p>body</p>`)}
	mustNotContainS(t, string(Selection(cfg)), "fui-selection__copy")
	cfg.Floating = true
	mustContainS(t, string(Selection(cfg)), "fui-selection__copy")
}

func TestTagRequiresLabel(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { Tag(TagConfig{}) })
}

func TestTagDefaultVariantIsNeutral(t *testing.T) {
	t.Parallel()
	h := Tag(TagConfig{Label: "design"})
	mustContain(t, h, `data-cui-comp="ui-tag"`, "fui-tag--neutral", "design")
}

func TestTagVariantsEmitClasses(t *testing.T) {
	t.Parallel()
	for _, v := range []StatusVariant{StatusSuccess, StatusWarning, StatusDanger, StatusInfo} {
		h := Tag(TagConfig{Label: "x", Variant: v})
		mustContain(t, h, "fui-tag--"+string(v))
	}
}

func TestTagUnknownVariantPanics(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { Tag(TagConfig{Label: "x", Variant: "purple"}) })
}

func TestTagInteractiveBecomesAnchor(t *testing.T) {
	t.Parallel()
	h := Tag(TagConfig{Label: "design", Href: "/?tag=design"})
	mustContain(t, h, "fui-tag--interactive", `href="/?tag=design"`)
}

func TestTagDismissAddsRPCButton(t *testing.T) {
	t.Parallel()
	h := Tag(TagConfig{Label: "design", Dismiss: "/filters/remove", Island: headless.Island{Endpoint: "/filters/remove", Signal: "filters"}})
	mustContain(t, h, `href="/filters/remove"`, `data-cui-rpc="/filters/remove"`, `aria-label="Remove design"`, "fui-tag__dismiss")
}

func TestTagCustomDismissLabel(t *testing.T) {
	t.Parallel()
	h := Tag(TagConfig{Label: "x", Dismiss: "/x", DismissLabel: "Clear filter", Island: headless.Island{Endpoint: "/x", Signal: "tags"}})
	mustContain(t, h, `aria-label="Clear filter"`)
}

func TestTagNoDismissOmitsButton(t *testing.T) {
	t.Parallel()
	h := Tag(TagConfig{Label: "x"})
	mustNotContain(t, h, "fui-tag__dismiss")
}

func TestTagExtraAttrsOnEveryRootShape(t *testing.T) {
	t.Parallel()
	extra := map[string]string{"data-test": "hook"}
	for _, h := range map[string]render.HTML{"span": Tag(TagConfig{Label: "x", ExtraAttrs: extra}), "link": Tag(TagConfig{Label: "x", Href: "/f", ExtraAttrs: extra})} {
		root := string(h)[:strings.Index(string(h), ">")+1]
		mustContainS(t, root, `data-test="hook"`)
	}
}

func TestTagLabelOccursExactlyOnce(t *testing.T) {
	t.Parallel()
	count := func(h string, label string) int {
		return strings.Count(h, ">"+label+"<") + strings.Count(h, label+"×")
	}
	dismissable := string(Tag(TagConfig{Label: "beta", Dismiss: "/d", Island: headless.Island{Endpoint: "/d", Signal: "s"}}))
	mustEq(t, count(dismissable, "beta"), 1)
	linked := string(Tag(TagConfig{Label: "filter", Href: "/f"}))
	mustEq(t, count(linked, "filter"), 1)
}

func TestTagDismissAttrsOnDismiss(t *testing.T) {
	t.Parallel()
	out := string(Tag(TagConfig{Label: "x", Dismiss: "/x",
		Island:       headless.Island{Endpoint: "/x", Signal: "tags"},
		DismissAttrs: html.Attrs{"data-test": "keep", "href": "/evil", "data-cui-rpc": "/evil"}}))
	i := strings.Index(out, "fui-tag__dismiss")
	fatalIf(t, i < 0, "no dismiss control:\n%s", out)
	start := strings.LastIndex(out[:i], "<")
	dismiss := out[start : i+strings.Index(out[i:], ">")+1]
	mustContainS(t, dismiss, `data-test="keep"`)
	mustNotContainS(t, out, "/evil")
}

func TestTagDismissAttrsNoDismissInert(t *testing.T) {
	t.Parallel()
	mustNotContain(t, Tag(TagConfig{Label: "x", DismissAttrs: html.Attrs{"data-test": "keep"}}), "data-test", "fui-tag__dismiss")
}

func TestTimelineRequiresAtLeastOneEvent(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { Timeline(TimelineConfig{}) })
}

func TestTimelineEventRequiresTitle(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { Timeline(TimelineConfig{Events: []TimelineEvent{{Title: ""}}}) })
}

func TestTimelineRendersAsOrderedList(t *testing.T) {
	t.Parallel()
	h := string(Timeline(TimelineConfig{Events: []TimelineEvent{{Title: "First"}, {Title: "Second"}}}))
	mustContainS(t, h, "<ol")
	mustCount(t, h, "fui-timeline__item", 2)
}

func TestTimelineVariantsEmitClass(t *testing.T) {
	t.Parallel()
	h := string(Timeline(TimelineConfig{Events: []TimelineEvent{{Title: "ok", Variant: TimelineSuccess}, {Title: "broken", Variant: TimelineDanger}}}))
	mustContainS(t, h, "fui-timeline__dot--success", "fui-timeline__dot--danger")
}

func TestTimelineRejectsUnknownVariant(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() {
		Timeline(TimelineConfig{Events: []TimelineEvent{{Title: "x", Variant: TimelineEventVariant("bogus")}}})
	})
}

func TestTimelineVariantDotsKeepTheBaseDotClass(t *testing.T) {
	t.Parallel()
	mustContain(t, Timeline(TimelineConfig{Events: []TimelineEvent{{Title: "ok", Variant: TimelineSuccess}}}), `class="fui-timeline__dot fui-timeline__dot--success"`)
}

func TestTimelineTitleKeepsItsOwnRuleWithoutMeta(t *testing.T) {
	t.Parallel()
	h := string(Timeline(TimelineConfig{Events: []TimelineEvent{{Title: "Deployed"}}}))
	mustContainS(t, h, `class="fui-timeline__title"`)
	css := sheetCSS(&timelineStyle)
	mustNotContainS(t, css, "> p")
	mustContainS(t, css, ".fui-timeline__detail")
}

func TestTimelineBodyRidesInTheBodyWrapper(t *testing.T) {
	t.Parallel()
	h := string(Timeline(TimelineConfig{Events: []TimelineEvent{{Title: "Deployed", Body: render.HTML("<p>Exit 0.</p>")}}}))
	mustContainS(t, h, `<div class="fui-timeline__body"><p>Exit 0.</p></div>`)
	mustContainS(t, sheetCSS(&timelineStyle), ".fui-timeline__body")
}

func TestTimelineExtraAttrsCannotOverrideOwned(t *testing.T) {
	t.Parallel()
	h := string(Timeline(TimelineConfig{
		Class:      "mine",
		Events:     []TimelineEvent{{Title: "First"}},
		ExtraAttrs: map[string]string{"data-test": "hook", "Class": "evil", "data-cui-comp": "spoof"},
	}))
	root := h[:strings.Index(h, ">")+1]
	mustNotContainS(t, root, "evil", "spoof")
	mustContainS(t, root, `data-test="hook"`, `class="fui-timeline mine"`)
}

func TestTimelineVariantDotRulesAreScoped(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&timelineStyle)
	for _, v := range []string{"success", "warn", "danger", "info"} {
		mustContainS(t, css, `[data-cui-comp="ui-timeline"] .fui-timeline__dot--`+v)
	}
}

func TestTimelineIDLandsOnTheRoot(t *testing.T) {
	t.Parallel()
	h := string(Timeline(TimelineConfig{ID: "deploy-log", Events: []TimelineEvent{{Title: "Built", Meta: "2h ago"}}}))
	root := h[:strings.Index(h, ">")+1]
	mustContainS(t, root, `id="deploy-log"`)
}

func TestTimelineLeadReplacesTitle(t *testing.T) {
	t.Parallel()
	h := string(Timeline(TimelineConfig{Events: []TimelineEvent{{Lead: render.HTML(`<strong>dom</strong> edited <a href="/r/1">INV-1</a>`), Meta: "2h ago"}}}))
	mustContainS(t, h, `<p class="fui-timeline__title" data-lead=""><strong>dom</strong> edited <a href="/r/1">INV-1</a></p>`)
	mustContainS(t, flatCSS(sheetCSS(&timelineStyle)), ".fui-timeline__title[data-lead] { font-weight: var(--font-weight-normal, 400);")
	defer func() {
		fatalIf(t, recover() == nil, "an event with both Title and Lead should panic")
	}()
	Timeline(TimelineConfig{Events: []TimelineEvent{{Title: "x", Lead: "<b>y</b>"}}})
}

func TestDetailListSpreadValueDoesNotClipFocusOutline(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&detailListStyle)
	marker := `[data-cui-comp="ui-detail-list"].fui-detail-list--spread .fui-detail-list__value {`
	idx := strings.Index(css, marker)
	if idx < 0 {
		t.Fatalf("missing spread value rule in CSS:\n%s", css)
	}
	block := css[idx:]
	if end := strings.Index(block, "}"); end > 0 {
		block = block[:end]
	}
	if strings.Contains(block, "overflow: hidden") {
		t.Fatalf("spread value container must not clip child focus outlines:\n%s", block)
	}
}

func TestComponentsRefuseAnIncompleteConfigByName(t *testing.T) {
	t.Parallel()
	sel := SelectionConfig{Form: "bulk", Name: "ids"}
	shot := []GalleryItem{{Src: "/a.png", Alt: "a"}}
	toolbar := func(mut func(*FilterToolbarConfig)) func() {
		cfg := FilterToolbarConfig{Action: "/orders"}
		mut(&cfg)
		return func() { FilterToolbar(cfg) }
	}
	for _, tc := range []struct {
		want string
		fn   func()
	}{
		{"ui: ActionList requires Items", func() { ActionList(ActionListConfig{}) }},
		{"ui: ColumnPicker requires ID and Label", func() { ColumnPicker(ColumnPickerConfig{ID: "cols"}) }},
		{"ui.CommandPaletteFunc: build is nil", func() { CommandPaletteFunc(nil) }},
		{"ui.ShortcutSheetFunc: build is nil", func() { ShortcutSheetFunc(nil) }},
		{"ui: FormField requires For", func() { FormField(FormFieldConfig{Label: "Name"}) }},
		{"ui: Button requires Label", func() { Button(ButtonConfig{}) }},
		{"ui: Button requires Label", func() { ButtonNode(ButtonConfig{}) }},
		{"ui: LinkButton requires Label", func() { LinkButton(LinkButtonConfig{Href: "/x"}) }},
		{"ui: StatCard requires Label", func() { StatCard(StatCardConfig{Value: "1"}) }},
		{"ui: StatCard requires Label", func() { StatCardNode(StatCardConfig{Value: "1"}) }},
		{"ui: StatCard requires Value", func() { StatCardNode(StatCardConfig{Label: "Orders"}) }},
		{"ui: StatusBadge requires Label", func() { StatusBadgeNode(StatusBadgeConfig{}) }},
		{"ui: Avatar requires Name", func() { Avatar(AvatarConfig{}) }},
		{"ui: SidebarBrand requires Name", func() { SidebarBrand(SidebarBrandConfig{}) }},
		{"ui: ConsentSettings has no notice mode", func() {
			ConsentSettings(ConsentBannerConfig{Title: "Cookies", Action: "/consent", PolicyHref: "/policy", Notice: true})
		}},
		{"ui: DatePicker requires ID and Label", func() { DatePicker(DatePickerConfig{ID: "due"}) }},
		{"ui: FilterRows requires ID, FieldName, OpName and ValueName", func() { FilterRows(FilterRowsConfig{ID: "f"}) }},
		{"ui: FilterRows requires Legend", func() { FilterRows(FilterRowsConfig{ID: "f", FieldName: "a", OpName: "b", ValueName: "c"}) }},
		{"ui: FilterToolbar Search requires Name", toolbar(func(c *FilterToolbarConfig) { c.Search = &FilterSearch{} })},
		{"ui: FilterToolbar Facet requires Label", toolbar(func(c *FilterToolbarConfig) { c.Facets = []Facet{{Name: "status"}} })},
		{"ui: FilterToolbar FacetOption requires Label", toolbar(func(c *FilterToolbarConfig) {
			c.Facets = []Facet{{Name: "status", Label: "Status", Kind: FacetPills, Options: []FacetOption{{Value: "open"}}}}
		})},
		{"ui: FilterToolbar HiddenField requires Name", toolbar(func(c *FilterToolbarConfig) {
			c.Search, c.Hidden = &FilterSearch{Name: "q"}, []HiddenField{{Value: "1"}}
		})},
		{"ui: FilterToolbar SortOption requires Label and Value", toolbar(func(c *FilterToolbarConfig) { c.Sort = []SortOption{{Label: "Newest"}} })},
		{"ui: Gallery unknown CaptionMode sideways", func() { Gallery(GalleryConfig{Items: shot, CaptionMode: "sideways"}) }},
		{"ui: Gallery unknown Gap huge", func() { Gallery(GalleryConfig{Items: shot, Gap: "huge"}) }},
		{"ui: InlineEdit requires Display, Label and Control", func() { InlineEdit(InlineEditConfig{Label: "Name"}) }},
		{"ui: ToggleAction requires Endpoint", func() { ToggleActionNode(ToggleActionConfig{}) }},
		{"ui: ToggleAction requires IdleLabel", func() { ToggleActionNode(ToggleActionConfig{Endpoint: "/follow"}) }},
		{"ui: ToggleAction requires CommittedLabel", func() { ToggleActionNode(ToggleActionConfig{Endpoint: "/follow", IdleLabel: "Follow"}) }},
		{"ui: DataTable requires at least one Column", func() { DataTableNode(DataTableNodeConfig{}) }},
		{"ui: DataTableNode row has more cells than declared columns", func() {
			render.Render(DataTableNode(DataTableNodeConfig{Columns: []Column{{Key: "a", Header: "A"}},
				Rows: []NodeRow{{Cells: []render.Node{render.Text("1"), render.Text("2")}}}}))
		}},
		{"ui: Picker requires Name, Label and Endpoint", func() { Picker(PickerConfig{Name: "owner"}) }},
		{"ui: ProgressSteps step requires Label", func() { ProgressSteps(ProgressStepsConfig{Steps: []ProgressStep{{}}}) }},
		{"ui: ProgressSteps unknown Orientation diagonal", func() {
			ProgressSteps(ProgressStepsConfig{Steps: []ProgressStep{{Label: "Cart"}}, Orientation: "diagonal"})
		}},
		{"ui: Rating Max must be at least 1", func() { Rating(RatingDisplayConfig{Max: -1}) }},
		{"ui: Rating unknown Shape blob", func() { Rating(RatingDisplayConfig{Shape: "blob"}) }},
		{"ui: Rating unknown Size huge", func() { Rating(RatingDisplayConfig{Size: "huge"}) }},
		{"ui: Resizable cannot set both HandleIcon and Handle", func() { Resizable(ResizableConfig{HandleIcon: "grip", Handle: "x"}) }},
		{"ui: Resizable unknown Axis diagonal", func() { Resizable(ResizableConfig{Axis: "diagonal"}) }},
		{"ui: SegmentedLinks requires Label and Items", func() { SegmentedLinks(SegmentedLinksConfig{Label: "View"}) }},
		{"ui: SegmentedLinks item requires Text and Href", func() {
			SegmentedLinks(SegmentedLinksConfig{Label: "View", Items: []SegmentLink{{Text: "Table"}}})
		}},
		{"ui: Select requires Name", func() { Select(SelectConfig{}) }},
		{"ui: Select requires Label", func() { Select(SelectConfig{Name: "plan"}) }},
		{"ui: Switch requires Name", func() { Switch(ToggleConfig{}) }},
		{"ui: Switch requires Label", func() { Switch(ToggleConfig{Name: "beta"}) }},
		{"ui: RadioGroup requires Name", func() { RadioGroup(RadioGroupConfig{}) }},
		{"ui: CheckboxGroup requires Legend", func() { CheckboxGroup(CheckboxGroupConfig{Name: "tags"}) }},
		{"ui: SelectionConfig.Item requires Form", func() { SelectionConfig{Name: "ids"}.Item("1", "One", "<b>1</b>") }},
		{"ui: SelectionConfig.Item requires Name", func() { SelectionConfig{Form: "bulk"}.Item("1", "One", "<b>1</b>") }},
		{"ui: SelectionConfig.Item requires value", func() { sel.Item("", "One", "<b>1</b>") }},
		{"ui: SelectionConfig.Item requires label", func() { sel.Item("1", "", "<b>1</b>") }},
		{"ui: SelectionConfig.Item requires content", func() { sel.Item("1", "One", " \n") }},
		{"ui: ShortcutHint Chord parsed to zero parts: +", func() { ShortcutHint(ShortcutHintConfig{Chord: "+"}) }},
		{"ui: Sparkline unknown Shape blob", func() { Sparkline(SparklineConfig{Values: []float64{1, 2, 3}, Shape: "blob"}) }},
	} {
		mustPanicSub(t, tc.want, tc.fn)
	}
}

func TestAgoStepsFromMinutesToADate(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		back time.Duration
		want string
	}{
		{-time.Hour, "just now"}, {59 * time.Second, "just now"},
		{time.Minute, "1m ago"}, {59 * time.Minute, "59m ago"},
		{time.Hour, "1h ago"}, {23 * time.Hour, "23h ago"},
		{24 * time.Hour, "1d ago"}, {29 * 24 * time.Hour, "29d ago"},
		{30 * 24 * time.Hour, "Feb 8, 2026"},
	} {
		if got := Ago(context.Background(), now, now.Add(-tc.back)); got != tc.want {
			t.Errorf("Ago of %v back = %q, want %q", tc.back, got, tc.want)
		}
	}
}

func TestSmallVariantsRenderTheirOwnMarkup(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ chord, key, said string }{
		{"Mod+Space", ">Space</kbd>", "Shortcut: Mod-Space"}, {"Shift+Down", ">↓</kbd>", "Shortcut: Shift-Down"},
		{"Alt+Left", ">←</kbd>", "Shortcut: Alt-Left"}, {"Right", ">→</kbd>", "Shortcut: Right"},
		{"Up", ">↑</kbd>", "Shortcut: Up"}, {"Enter", ">↵</kbd>", "Shortcut: Enter"}, {"Mod++k", ">K</kbd>", "Shortcut: Mod-K"},
	} {
		mustContain(t, ShortcutHint(ShortcutHintConfig{Chord: tc.chord}), tc.key, tc.said)
	}
	for shape, glyph := range map[RatingShape]string{
		RatingShapeFire: `<path d="M13.5.67s`, RatingShapeDiamond: `<path d="M19 3H5L2 9l10 12L22 9l-3-6z`,
		RatingShapeCircle: `<circle cx="12" cy="12" r="9"/>`, RatingShapeSquare: `<rect x="3" y="3" width="18" height="18" rx="2"/>`,
	} {
		h := string(Rating(RatingDisplayConfig{Value: 2, Max: 3, Shape: shape, Size: RatingSizeSmall}))
		mustContainS(t, h, `class="fui-rating-display fui-rating--`+string(shape)+` fui-rating-display--small"`, `aria-label="2 out of 3"`)
		fatalIf(t, strings.Count(h, glyph) != 3 || strings.Count(h, "is-on") != 2, "%s rating drew %d glyphs, %d on: %s", shape, strings.Count(h, glyph), strings.Count(h, "is-on"), h)
	}
	disabled := string(RatingInput(RatingConfig{Name: "r", Label: "Rate", Disabled: true}))
	mustContainS(t, disabled, `class="fui-rating is-disabled"`)
	fatalIf(t, strings.Count(disabled, `disabled=""`) != 5, "disabled rating left a choice enabled: %s", disabled)

	mustContain(t, BackToTop(BackToTopConfig{Size: BackToTopLG, Variant: BackToTopGhost}), `class="fui-back-to-top fui-back-to-top--br fui-back-to-top--lg fui-back-to-top--ghost"`)
	mustContain(t, PricingCard(PricingCardConfig{Name: "Pro", Price: "$9", Featured: true, CTAHref: "/buy"}),
		`class="fui-pricing-card fui-pricing-card--featured"`, `<span class="fui-pricing-card__badge">Recommended</span><h3`, `class="fui-button fui-button--primary fui-pricing-card__cta" href="/buy"`, ">Choose Pro</a>")
	mustNotContain(t, PricingCard(PricingCardConfig{Name: "Free", Price: "$0", CTAHref: "/buy"}), "featured", "Recommended", "fui-button--primary")
	mustContain(t, Icon("check", IconConfig{ID: "ok", AriaLabel: "Done"}), `aria-label="Done"`, `id="ok"`, `role="img"`)
	mustNotContain(t, Icon("check", IconConfig{ID: "ok", AriaLabel: "Done"}), "aria-hidden")
	mustContain(t, SegmentedLinks(SegmentedLinksConfig{Label: "View", FullWidth: true, ExtraAttrs: map[string]string{"data-test": "seg", "role": "tablist"},
		Items: []SegmentLink{{Text: "Table", Href: "/t"}}}), `<div aria-label="View" class="fui-seglinks fui-seglinks--full" data-test="seg" role="group"`)
	fatalIf(t, DetailList(DetailListConfig{}) != "", "an empty DetailList rendered markup")

	for in, want := range map[string]string{
		"/a b,c\td\ne\rf.webp":          "/a%20b%2Cc%09d%0Ae%0Df.webp",
		"data:image/png;base64,AA,B C":  "data:image/png;base64,AA%2CB%20C",
		"/plain.webp":                   "/plain.webp",
		"DATA:image/gif;base64,R0lGOD ": "DATA:image/gif;base64,R0lGOD%20",
	} {
		fatalIf(t, encodeSrcsetURL(in) != want, "encodeSrcsetURL(%q) = %q, want %q", in, encodeSrcsetURL(in), want)
	}
	fatalIf(t, resolveBuiltinTemplate("no-such-template"), "an unknown template name was claimed as built in")
}
