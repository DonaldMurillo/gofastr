package entityui

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// Core list rendering, columns, UX, bulk chrome, embedded/top, inline edit, relations, footer, menus, and e2e bools.

func ordersConfig() entity.EntityConfig {
	return entity.EntityConfig{
		Fields: fields(
			schema.Field{Name: "name", Type: schema.String, Required: true},
			schema.Field{Name: "status", Type: schema.Enum, Values: []string{"open", "paid"}, Default: "open"},
			schema.Field{Name: "amount", Type: schema.Decimal},
			schema.Field{Name: "memo", Type: schema.String, NoQuery: true},
		),
		SearchFields: []string{"name"},
		Exposure:     &entity.ExposureConfig{Public: true},
	}
}

func ordersRows() []map[string]any {
	return []map[string]any{
		{"id": "o1", "name": "alpha", "status": "open", "amount": "10.5", "memo": "m1"},
		{"id": "o2", "name": "zeta", "status": "paid", "amount": "20", "memo": "m2"},
	}
}

func ordersUI(t *testing.T, opts ...testUIOption) *testUI {
	t.Helper()
	return newTestUI(t, map[string]entity.EntityConfig{"orders": ordersConfig()}, map[string][]map[string]any{"orders": ordersRows()}, opts...)
}

func columnsUI(t *testing.T) *testUI {
	t.Helper()
	return ordersUI(t)
}

func assertContains(t *testing.T, html string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(html, w) {
			t.Errorf("HTML missing %q:\n%s", w, html)
		}
	}
}

func assertNotContains(t *testing.T, html string, bads ...string) {
	t.Helper()
	for _, b := range bads {
		if strings.Contains(html, b) {
			t.Errorf("HTML unexpectedly contains %q:\n%s", b, html)
		}
	}
}

func colOrder(html string, want ...string) int {
	start, end := strings.Index(html, "<table"), strings.Index(html, "</table>")
	if start < 0 || end < start {
		return -1
	}
	table, pos := html[start:end], 0
	for _, w := range want {
		i := strings.Index(table[pos:], ">"+w+"<")
		if i < 0 {
			return -1
		}
		pos += i + 1
	}
	return pos
}

func listResetHref(html string) string {
	i := strings.Index(html, ">Reset<")
	if i < 0 {
		return ""
	}
	j := strings.LastIndex(html[:i], `href="`)
	if j < 0 {
		return ""
	}
	rest := html[j+len(`href="`):]
	if k := strings.Index(rest, `"`); k >= 0 {
		return rest[:k]
	}
	return ""
}

func recPath(e *entity.Entity) (string, bool) { return "/rec/" + e.GetName(), true }

func manyInvoices(t *testing.T, n int) *testUI {
	t.Helper()
	rows := invoiceRows()
	rows["invoices"] = nil
	for i := 1; i <= n; i++ {
		rows["invoices"] = append(rows["invoices"], map[string]any{
			"id": fmt.Sprintf("inv-%02d", i), "number": fmt.Sprintf("INV-%02d", i), "status": "draft", "customer_id": "cus-1",
		})
	}
	return newTestUI(t, invoiceEntities(), rows, withAPI(map[string]string{"invoices": "/api/invoices"}))
}

func paymentsWithViews() map[string]entity.EntityConfig {
	ents := invoiceEntities()
	pay := ents["payments"]
	pay.Fields = append(pay.Fields, schema.Field{Name: "method", Type: schema.String})
	pay.SearchFields = []string{"method"}
	pay.Display = &entity.DisplayConfig{Views: []entity.ListView{{Key: "card", Label: "Card", Where: `method = "card"`}}}
	ents["payments"] = pay
	return ents
}

func relatedTabHTML(t *testing.T, x *testUI) string {
	t.Helper()
	return string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").Related("payments").
		RenderCtx(x.userCtx("/rec/invoices/inv-1", "?tab=related", "u1")))
}

func TestListRendersHeaderRowsAndNew(t *testing.T) {
	x := ordersUI(t, withAPI(map[string]string{"orders": "/api/orders"}))
	assertContains(t, listHTML(t, x.ui.List("orders"), x.ctx("/orders", "")),
		"Orders", "2 orders", "alpha", "zeta",
		`class="fui-link fui-link--title" href="/orders/o1"`, `href="/orders/create"`, "New Order", `data-cui-comp="ui-data-table"`)
	x2 := ordersUI(t)
	assertNotContains(t, listHTML(t, x2.ui.List("orders"), x2.ctx("/orders", "")), "/orders/create")
}

func TestKeyedListsReadOwnParams(t *testing.T) {
	x := ordersUI(t)
	ctx := x.ctx("/page", "?a_sort=name&b_sort=name&b_dir=desc")
	a, b := listHTML(t, x.ui.List("orders").Key("a"), ctx), listHTML(t, x.ui.List("orders").Key("b"), ctx)
	if ia, iz := strings.Index(a, "alpha"), strings.Index(a, "zeta"); ia < 0 || iz < 0 || ia > iz {
		t.Errorf("list a sort failed:\n%s", a)
	}
	if ib, iz := strings.Index(b, "alpha"), strings.Index(b, "zeta"); ib < 0 || iz < 0 || ib < iz {
		t.Errorf("list b desc failed:\n%s", b)
	}
}

func TestUnkeyedListKeepsFPrefixedKey(t *testing.T) {
	x := ordersUI(t)
	assertContains(t, listHTML(t, x.ui.List("orders"), x.ctx("/page", "?f_x_q=alpha&f_status=open")), "f_x_q=alpha")
}

func TestNoQuerySortIgnored(t *testing.T) {
	x := ordersUI(t)
	html := listHTML(t, x.ui.List("orders"), x.ctx("/orders", "?sort=memo&dir=desc"))
	assertNotContains(t, html, `sort=memo`)
	if ia, iz := strings.Index(html, "alpha"), strings.Index(html, "zeta"); ia < 0 || iz < 0 || ia > iz {
		t.Errorf("NoQuery sort reordered rows:\n%s", html)
	}
	sorted := listHTML(t, x.ui.List("orders"), x.ctx("/orders", "?sort=name&dir=desc"))
	if ia, iz := strings.Index(sorted, "alpha"), strings.Index(sorted, "zeta"); ia < 0 || iz < 0 || ia < iz {
		t.Errorf("name desc failed:\n%s", sorted)
	}
}

func TestPageClampsToLast(t *testing.T) {
	x := ordersUI(t)
	html := listHTML(t, x.ui.List("orders").PageSize(1), x.ctx("/orders", "?page=99"))
	assertContains(t, html, "zeta", `aria-current="page" href="/orders?page=2`)
	assertNotContains(t, html, "alpha")
}

func TestPagesForLargeCount(t *testing.T) {
	if got, want := pagesFor(math.MaxInt, 2), math.MaxInt/2+1; got != want || pagesFor(0, 2) != 1 {
		t.Fatalf("pagesFor mismatch: max=%d zero=%d", got, pagesFor(0, 2))
	}
}

func TestClampPageKeepsPageWhenCountUnknown(t *testing.T) {
	if clampPage(7, 0, 10, false) != 7 || clampPage(7, 15, 10, true) != 2 || clampPage(1, 0, 10, true) != 1 {
		t.Error("clampPage mismatch")
	}
}

func TestBoolFacetBindsRealBool(t *testing.T) {
	cfg := ordersConfig()
	cfg.Fields = append(cfg.Fields, schema.Field{Name: "active", Type: schema.Bool})
	cfg.Display = &entity.DisplayConfig{Facets: []string{"active"}}
	x := newTestUI(t, map[string]entity.EntityConfig{"orders": cfg}, map[string][]map[string]any{"orders": {
		{"id": "o1", "name": "alpha", "active": true}, {"id": "o2", "name": "zeta", "active": false},
	}})
	html := listHTML(t, x.ui.List("orders"), x.ctx("/orders", "?f_active=true"))
	assertContains(t, html, "alpha")
	assertNotContains(t, html, "zeta")
}

func TestViewPredicateNarrows(t *testing.T) {
	cfg := ordersConfig()
	cfg.Display = &entity.DisplayConfig{Views: []entity.ListView{{Key: "open", Where: `status = "open"`}}}
	x := newTestUI(t, map[string]entity.EntityConfig{"orders": cfg}, map[string][]map[string]any{"orders": ordersRows()})
	html := listHTML(t, x.ui.List("orders"), x.ctx("/orders", "?view=open"))
	assertContains(t, html, "alpha", `<a aria-current="page" class="fui-tab-nav__link" data-cui-internal="" href="/orders?view=open"`)
	assertNotContains(t, html, "zeta")
}

func TestFilterChipsWithRemoveLink(t *testing.T) {
	x := ordersUI(t)
	html := listHTML(t, x.ui.List("orders"), x.ctx("/orders", "?filter=status+%3D+%22open%22+and+name+%3D+%22alpha%22"))
	assertContains(t, html, `status = &quot;open&quot;`, `name = &quot;alpha&quot;`, `/orders?filter=name+%3D+%22alpha%22"`)
	assertNotContains(t, html, "zeta")
}

func TestSearchNarrows(t *testing.T) {
	x := ordersUI(t)
	html := listHTML(t, x.ui.List("orders"), x.ctx("/orders", "?q=zeta"))
	assertContains(t, html, "zeta")
	assertNotContains(t, html, ">alpha<")
}

func TestListLongTextColumnWraps(t *testing.T) {
	cfg := ordersConfig()
	x := newTestUI(t, map[string]entity.EntityConfig{"orders": cfg}, map[string][]map[string]any{"orders": ordersRows()})
	assertNotContains(t, listHTML(t, x.ui.List("orders"), x.ctx("/orders", "")), "is-wrap")
	for i, f := range cfg.Fields {
		if f.Name == "memo" {
			cfg.Fields[i].Type = schema.Text
		}
	}
	x = newTestUI(t, map[string]entity.EntityConfig{"orders": cfg}, map[string][]map[string]any{"orders": ordersRows()})
	if n := strings.Count(listHTML(t, x.ui.List("orders"), x.ctx("/orders", "")), "is-wrap"); n != 2 {
		t.Errorf("is-wrap count = %d, want 2", n)
	}
}

func TestCardsPresentation(t *testing.T) {
	x := ordersUI(t)
	html := listHTML(t, x.ui.List("orders").As("cards"), x.ctx("/orders", ""))
	assertContains(t, html, `data-cui-comp="ui-card"`, `class="fui-link fui-link--title" href="/orders/o1"`, "alpha")
	assertNotContains(t, html, `data-cui-comp="ui-data-table"`)
}

func TestCardsReadNonColumnFields(t *testing.T) {
	cfg := ordersConfig()
	cfg.Display = &entity.DisplayConfig{Columns: []string{"name", "status"}, Card: &entity.CardFields{Title: "memo", Meta: []string{"amount"}}}
	x := newTestUI(t, map[string]entity.EntityConfig{"orders": cfg}, map[string][]map[string]any{"orders": ordersRows()})
	assertContains(t, listHTML(t, x.ui.List("orders").As("cards"), x.ctx("/orders", "")), "Amount: 10.5", `href="/orders/o1" data-cui-comp="ui-link">m1<`)
}

func TestCardDrawsSubtitle(t *testing.T) {
	cfg := ordersConfig()
	cfg.Display = &entity.DisplayConfig{Columns: []string{"name", "status"}, Card: &entity.CardFields{Title: "name", Subtitle: "memo"}}
	x := newTestUI(t, map[string]entity.EntityConfig{"orders": cfg}, map[string][]map[string]any{"orders": ordersRows()})
	assertContains(t, listHTML(t, x.ui.List("orders").As("cards"), x.ctx("/orders", "")), `data-cui-comp="ui-muted">m1<`)
}

func TestEmptyStateOffersNew(t *testing.T) {
	x := newTestUI(t, map[string]entity.EntityConfig{"orders": ordersConfig()}, nil, withAPI(map[string]string{"orders": "/api/orders"}))
	assertContains(t, listHTML(t, x.ui.List("orders"), x.ctx("/orders", "")), "No orders yet", `href="/orders/create"`, "<h2")
}

func TestChromeComesFromTranslator(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("en", "ui.entity.count", i18n.Message{Text: "TOTAL {{count}}"})
	cat.Set("en", "entity.orders.plural", i18n.Message{Text: "Ordres"})
	x := ordersUI(t, withTranslator(i18n.NewTranslator(cat, "en")))
	assertContains(t, listHTML(t, x.ui.List("orders"), x.ctx("/orders", "")), "TOTAL 2", "Ordres")
}

func TestHeadingLevelOutOfRangeFailsSlot(t *testing.T) {
	x := ordersUI(t)
	assertContains(t, listHTML(t, x.ui.List("orders").Heading("Orders", 9), x.ctx("/orders", "")), "Couldn&#39;t load this section")
}

func TestBadBuilderNamesFailSlot(t *testing.T) {
	x := ordersUI(t)
	ctx := x.ctx("/orders", "")
	for name, b := range map[string]*ListBuilder{
		"unknown entity": x.ui.List("nope"), "bad as": x.ui.List("orders").As("board"),
		"bad key": x.ui.List("orders").Key("Due"), "unknown column": x.ui.List("orders").Columns("wat"),
	} {
		if html := listHTML(t, b, ctx); !strings.Contains(html, "Couldn&#39;t load this section") {
			t.Errorf("%s did not fail slot:\n%s", name, html)
		}
	}
}

// Columns menu tests.

func TestColsParamReordersAndHides(t *testing.T) {
	x := columnsUI(t)
	if colOrder(listHTML(t, x.ui.List("orders").ColumnsMenu(), x.ctx("/orders", "")), "Name", "Status", "Amount") < 0 {
		t.Error("default column order mismatch")
	}
	html := listHTML(t, x.ui.List("orders").ColumnsMenu(), x.ctx("/orders", "?cols=status,name"))
	if colOrder(html, "Status", "Name") < 0 || colOrder(html, "Amount") >= 0 {
		t.Errorf("?cols=status,name mismatch:\n%s", html)
	}
	if colOrder(listHTML(t, x.ui.List("orders").ColumnsMenu(), x.ctx("/orders", "?cols=status&cols=name")), "Status", "Name") < 0 {
		t.Error("repeated cols params failed")
	}
}

func TestColsParamKeepsTitleFirst(t *testing.T) {
	x := columnsUI(t)
	html := listHTML(t, x.ui.List("orders").ColumnsMenu(), x.ctx("/orders", "?cols=status"))
	if colOrder(html, "Name", "Status") < 0 {
		t.Errorf("title not kept first:\n%s", html)
	}
	assertContains(t, html, `href="/orders/o1"`)
}

func TestColsParamRefusedValuesIgnored(t *testing.T) {
	x := columnsUI(t)
	for _, q := range []string{"?cols=notafield", "?cols=notafield,name", "?cols=name,name", "?cols="} {
		html := listHTML(t, x.ui.List("orders").ColumnsMenu(), x.ctx("/orders", q))
		if colOrder(html, "Name", "Status", "Amount", "Memo") < 0 || strings.Contains(html, "Filter not applied") {
			t.Errorf("%s mishandled:\n%s", q, html)
		}
	}
}

func TestColsParamHiddenColumnRefused(t *testing.T) {
	x := newTestUI(t, map[string]entity.EntityConfig{"orders": {
		Fields:   fields(schema.Field{Name: "name", Type: schema.String, Required: true}, schema.Field{Name: "secret", Type: schema.String, Hidden: true}),
		Exposure: &entity.ExposureConfig{Public: true},
	}}, map[string][]map[string]any{"orders": {{"id": "o1", "name": "alpha"}, {"id": "o2", "name": "zeta"}}})
	html := listHTML(t, x.ui.List("orders").ColumnsMenu(), x.ctx("/orders", "?cols=secret,name"))
	assertContains(t, html, ">Name<")
	assertNotContains(t, html, ">Secret<")
}

func TestColsParamStaysInOfferedSet(t *testing.T) {
	x := columnsUI(t)
	list := func() *ListBuilder { return x.ui.List("orders").Columns("name", "status").ColumnsMenu() }
	html := listHTML(t, list(), x.ctx("/orders", "?cols=name,memo"))
	if colOrder(html, "Memo") >= 0 || colOrder(html, "Name", "Status") < 0 {
		t.Errorf("unoffered cols applied:\n%s", html)
	}
	if colOrder(listHTML(t, list(), x.ctx("/orders", "?cols=status,name")), "Status", "Name") < 0 {
		t.Error("offered cols did not apply")
	}
}

func TestColumnsMenuRendersControls(t *testing.T) {
	x := columnsUI(t)
	b := x.ui.List("orders").ColumnsMenu()
	html := listHTML(t, b, x.ctx("/orders", "?filter=status+%3D+%22open%22&sort=name&cols=name,status"))
	assertContains(t, html, "Columns", `aria-disabled="true" class="fui-colpick__toggle"`,
		`aria-label="Hide Status" class="fui-colpick__toggle" href="/orders?cols=name&amp;filter=status+%3D+%22open%22&amp;sort=name"`,
		`aria-label="Show Amount" class="fui-colpick__toggle" href="/orders?cols=name%2Cstatus%2Camount&amp;filter=status+%3D+%22open%22&amp;sort=name"`,
		`aria-label="Move Status earlier" class="fui-colpick__move" href="/orders?cols=status%2Cname&amp;filter=status+%3D+%22open%22&amp;sort=name"`,
		`aria-label="Move Name later" class="fui-colpick__move" href="/orders?cols=status%2Cname&amp;filter=status+%3D+%22open%22&amp;sort=name"`,
		`aria-disabled="true" aria-label="Move Name earlier"`, `aria-disabled="true" aria-label="Move Status later"`)
	if reset := listResetHref(html); reset == "" || strings.Contains(reset, "cols=") || !strings.Contains(reset, "sort=name") || !strings.Contains(reset, "filter=") {
		t.Errorf("reset href = %q", reset)
	}
	if colOrder(listHTML(t, b, x.ctx("/orders", "?cols=status,name")), "Status", "Name") < 0 {
		t.Error("moved order did not draw")
	}
}

func TestColumnsMenuOffByDefault(t *testing.T) {
	x := columnsUI(t)
	html := listHTML(t, x.ui.List("orders"), x.ctx("/orders", "?cols=status"))
	assertNotContains(t, html, "Columns")
	if colOrder(html, "Name", "Status", "Amount") < 0 {
		t.Error("?cols applied without ColumnsMenu()")
	}
}

func TestColumnsMenuReachesTitleOnly(t *testing.T) {
	x := columnsUI(t)
	assertContains(t, listHTML(t, x.ui.List("orders").ColumnsMenu(), x.ctx("/orders", "?cols=name,status")),
		`class="fui-colpick__toggle" href="/orders?cols=name"`)
	html := listHTML(t, x.ui.List("orders").ColumnsMenu(), x.ctx("/orders", "?cols=name"))
	if colOrder(html, "Name") < 0 || colOrder(html, "Status") >= 0 || colOrder(html, "Amount") >= 0 {
		t.Errorf("cols=name mismatch:\n%s", html)
	}
}

func TestFilterFormCarriesRepeatedParams(t *testing.T) {
	x := columnsUI(t)
	assertContains(t, listHTML(t, x.ui.List("orders").ColumnsMenu(), x.ctx("/orders", "?tag=a&tag=b")),
		`<input data-cui-internal="" name="tag" type="hidden" value="a">`,
		`<input data-cui-internal="" name="tag" type="hidden" value="b">`)
}

// UX, row menu, responsive rows, labels, pins, layout switch, caption, menus, footer, no-fields.

func TestListRowMenu(t *testing.T) {
	x := ordersUI(t, withAPI(map[string]string{"orders": "/api/orders"}))
	h := listHTML(t, x.ui.List("orders").Delete().Duplicate(), x.ctx("/orders", ""))
	assertContains(t, h, `fui-menu__trigger--icon`, `Actions for alpha`, `id="eui-url-orders-0"`,
		`data-hui-copy-target="eui-url-orders-0"`, `href="/orders/create?duplicate=o1"`,
		`data-cui-rpc="/api/orders/o1"`, `data-cui-rpc-method="DELETE"`, `data-cui-rpc-navigate="/orders"`)
	if strings.Count(h, `fui-menu__trigger--icon`) != 2 {
		t.Error("expected 2 row menus")
	}
	assertNotContains(t, listHTML(t, x.ui.List("orders"), x.ctx("/orders", "")), `data-cui-rpc-method="DELETE"`, "duplicate=")
}

func TestListRowsOnPhones(t *testing.T) {
	x := ordersUI(t, withAPI(map[string]string{"orders": "/api/orders"}))
	assertContains(t, listHTML(t, x.ui.List("orders").Delete().Bulk(), x.ctx("/orders", "")),
		"fui-data-table--responsive-rows", "is-phone-lead", "is-phone-title", "is-phone-meta", "is-phone-subtitle", "is-phone-end")
}

func TestRelationFieldLabel(t *testing.T) {
	x := newInvoiceUI(t)
	for _, h := range []string{
		listHTML(t, x.ui.List("invoices"), x.userCtx("/invoices", "", "u1")),
		string(x.ui.Create("invoices").Base("/rec/invoices").RenderCtx(x.userCtx("/rec/invoices/create", "", "u1"))),
	} {
		assertContains(t, h, ">Customer<")
		assertNotContains(t, h, "Customer Id")
	}
}

func TestTitleFieldFallback(t *testing.T) {
	tickets := entity.EntityConfig{
		Table: "tickets",
		Fields: []schema.Field{
			{Name: "secret", Type: schema.String, NoQuery: true},
			{Name: "status", Type: schema.Enum, Values: []string{"open"}},
			{Name: "internal", Type: schema.String},
			{Name: "code", Type: schema.String},
		},
		Display: &entity.DisplayConfig{Fields: map[string]entity.FieldDisplay{"internal": {Omit: true}}},
	}
	counts := entity.EntityConfig{Table: "counts", Fields: []schema.Field{{Name: "n", Type: schema.Int}}}
	x := newTestUI(t, map[string]entity.EntityConfig{"tickets": tickets.WithTimestamps(false), "counts": counts.WithTimestamps(false)},
		map[string][]map[string]any{"tickets": {{"id": "t1", "secret": "s3", "status": "open", "internal": "x", "code": "TK-9"}}},
		withAPI(map[string]string{"tickets": "/api/tickets"}))
	if m, err := x.ui.meta("tickets"); err != nil || m.titleField() != "code" {
		t.Fatalf("tickets titleField = %q, %v", m.titleField(), err)
	}
	assertContains(t, listHTML(t, x.ui.List("tickets").Delete(), x.userCtx("/tickets", "", "u1")), "Actions for TK-9")
	if c, err := x.ui.meta("counts"); err != nil || c.titleField() != "" {
		t.Fatalf("counts titleField = %q, %v", c.titleField(), err)
	}
}

func TestWherePinPrefillsAndHides(t *testing.T) {
	ents := invoiceEntities()
	ents["invoices"].Display.Facets = []string{"customer_id", "status"}
	x := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices", "payments": "/api/payments", "customers": "/api/customers"}))
	ctx := x.userCtx("/rec/customers/cus-1", "", "u1")
	h := listHTML(t, x.ui.List("invoices").Where("customer_id", "cus-1").Base("/rec/invoices"), ctx)
	assertContains(t, h, `href="/rec/invoices/create?prefill_customer_id=cus-1"`, `name="f_status"`)
	assertNotContains(t, h, `data-label="Customer"`, `name="f_customer_id"`)
	unpinned := listHTML(t, x.ui.List("invoices").Key("u"), ctx)
	assertContains(t, unpinned, `value="">All</option>`)
	assertNotContains(t, unpinned, ">All Customer<")
	assertContains(t, listHTML(t, x.ui.List("invoices").Key("n").Where("customer_id", "cus-1").Columns("number", "customer_id"), ctx), `data-label="Customer"`)
}

func TestRecordReadOnlyDateMatchesList(t *testing.T) {
	rows := invoiceRows()
	rows["invoices"][0]["issued_on"] = "2026-05-06"
	x := newTestUI(t, invoiceEntities(), rows, withAPI(map[string]string{"invoices": "/api/invoices", "payments": "/api/payments", "customers": "/api/customers"}))
	body := renderRecord(t, x, "inv-1", nil)
	assertContains(t, body, "May 6, 2026")
	assertNotContains(t, body, ">2026-05-06<")
}

func TestRelatedTabOneNew(t *testing.T) {
	x := newInvoiceUI(t)
	body := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").Related("payments").RenderCtx(x.userCtx("/rec/invoices/inv-1", "?tab=related", "u1")))
	sec := body[strings.Index(body, `id="eui-related-payments"`):]
	if strings.Count(sec, "/rec/payments/create") != 1 || strings.Count(sec, `/rec/payments/create?prefill_invoice_id=inv-1"`) != 1 {
		t.Errorf("prefilled create link count mismatch:\n%s", sec)
	}
}

func TestListSearchTakesSlash(t *testing.T) {
	x := ordersUI(t)
	assertContains(t, listHTML(t, x.ui.List("orders"), x.ctx("/orders", "")), `data-hui-shortcut-focus="/"`)
	assertNotContains(t, listHTML(t, x.ui.List("orders").Key("o"), x.ctx("/orders", "")), `data-hui-shortcut-focus`)
}

func TestListLayoutSwitch(t *testing.T) {
	x := ordersUI(t)
	b := x.ui.List("orders").LayoutSwitch()
	assertContains(t, listHTML(t, b, x.ctx("/orders", "")), `aria-label="Layout"`, `href="/orders?as=cards"`, "fui-data-table")
	cards := listHTML(t, b, x.ctx("/orders", "?as=cards"))
	assertContains(t, cards, `href="/orders?as=table"`, `data-cui-comp="ui-badge"`)
	assertNotContains(t, cards, "fui-data-table__table")
	assertContains(t, listHTML(t, b, x.ctx("/orders", "?as=board")), "fui-data-table__table")
	plain := listHTML(t, x.ui.List("orders"), x.ctx("/orders", "?as=cards"))
	assertContains(t, plain, "fui-data-table__table")
	assertNotContains(t, plain, `aria-label="Layout"`)
}

func TestListFooterRangeAndPerPage(t *testing.T) {
	x := manyInvoices(t, 30)
	assertContains(t, listHTML(t, x.ui.List("invoices"), x.userCtx("/invoices", "?sort=number&page=2", "u1")),
		"26–30 of 30", "Rows per page", `href="/invoices?per=50&amp;sort=number"`)
	assertContains(t, listHTML(t, x.ui.List("invoices"), x.userCtx("/invoices", "?per=50", "u1")), "1–30 of 30", "INV-30")
	assertContains(t, listHTML(t, x.ui.List("invoices"), x.userCtx("/invoices", "?per=7", "u1")), "1–25 of 30")
	fixed := listHTML(t, x.ui.List("invoices").PageSize(10), x.userCtx("/invoices", "?per=50", "u1"))
	assertContains(t, fixed, "1–10 of 30")
	assertNotContains(t, fixed, "Rows per page")
	few := listHTML(t, manyInvoices(t, 3).ui.List("invoices"), x.userCtx("/invoices", "", "u1"))
	assertContains(t, few, "1–3 of 3")
	assertNotContains(t, few, "Rows per page")
}

var menuPanelIDRe = regexp.MustCompile(`aria-controls="([^"]+)"`)

func TestRowMenusSameTitleOwnIDs(t *testing.T) {
	rows := []map[string]any{
		{"id": "o1", "name": "alpha", "status": "open", "amount": "10.5", "memo": "m1"},
		{"id": "o2", "name": "alpha", "status": "open", "amount": "10.5", "memo": "m1"},
	}
	x := newTestUI(t, map[string]entity.EntityConfig{"orders": ordersConfig()}, map[string][]map[string]any{"orders": rows}, withAPI(map[string]string{"orders": "/api/orders"}))
	h := listHTML(t, x.ui.List("orders"), x.ctx("/orders", ""))
	if strings.Count(h, "Actions for alpha") < 2 {
		t.Fatalf("missing alpha menus:\n%s", h)
	}
	seen := map[string]bool{}
	for _, m := range menuPanelIDRe.FindAllStringSubmatch(h, -1) {
		if seen[m[1]] {
			t.Fatalf("duplicate menu panel %q", m[1])
		}
		seen[m[1]] = true
	}
	if !seen["eui-orders-actions-0-panel"] || !seen["eui-orders-actions-1-panel"] {
		t.Errorf("missing expected panels: %v", seen)
	}
}

func TestListEntityWithNoFields(t *testing.T) {
	x := newTestUI(t, map[string]entity.EntityConfig{"tags": {Table: "tags"}}, map[string][]map[string]any{"tags": {{"id": "tag-1"}, {"id": "tag-2"}}}, withAPI(map[string]string{"tags": "/api/tags"}))
	ctx := x.userCtx("/rec/tags", "", "u1")
	for _, as := range []string{"table", "cards"} {
		assertContains(t, string(x.ui.List("tags").Key(as).Base("/rec/tags").As(as).RenderCtx(ctx)), `href="/rec/tags/tag-1"`, `href="/rec/tags/tag-2"`)
	}
}

func TestListTableNamedByHeading(t *testing.T) {
	x := newInvoiceUI(t)
	for heading, b := range map[string]*ListBuilder{"Overdue invoices": x.ui.List("invoices").Heading("Overdue invoices", 3), "Invoices": x.ui.List("invoices")} {
		assertContains(t, listHTML(t, b, x.userCtx("/invoices", "", "u1")), ">"+heading+"</caption>", `<div aria-labelledby=`)
	}
}

// Bulk chrome on lists.

func TestBulkListDrawsBarAndSelect(t *testing.T) {
	x := ownedInvoices(t, Extensions{})
	html := listHTML(t, x.ui.List("invoices").Bulk(), x.userCtx("/invoices", "", "u1"))
	assertContains(t, html, `action="/api/invoices/_bulk"`, `data-cui-rpc="/api/invoices/_bulk"`, `id="eui-invoices-bulk"`,
		`form="eui-invoices-bulk"`, `name="ids"`, `data-hui-table-select-all="ids"`, `value="a1"`, "Select A-1", `name="page"`,
		`value="delete">Delete</option>`, `value="selected">Selected rows</option>`, `href="/api/invoices/_export.csv"`, "download", "Export CSV")
	assertNotContains(t, html, `value="b1"`, `value="every"`)
}

func TestBulkListOffUnlessAsked(t *testing.T) {
	x := ownedInvoices(t, Extensions{})
	assertNotContains(t, listHTML(t, x.ui.List("invoices"), x.userCtx("/invoices", "", "u1")), "_bulk", "_export.csv", `name="ids"`)
	ents := invoiceEntities()
	y := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
	assertContains(t, listHTML(t, y.ui.List("invoices").Bulk(), y.userCtx("/invoices", "", "u1")), `data-cui-rpc="/api/invoices/_bulk"`)
	inv := ents["invoices"]
	d := *inv.Display
	d.NoBulk = true
	inv.Display = &d
	ents["invoices"] = inv
	y = newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
	assertNotContains(t, listHTML(t, y.ui.List("invoices").Bulk(), y.userCtx("/invoices", "", "u1")), "_bulk", "_export.csv")
}

func TestBulkEveryMatchPastOnePage(t *testing.T) {
	x := ownedInvoices(t, Extensions{})
	assertContains(t, listHTML(t, x.ui.List("invoices").Bulk().PageSize(1), x.userCtx("/invoices", "", "u1")), `value="every">Every match (2)</option>`)
	assertNotContains(t, listHTML(t, x.ui.List("invoices").Bulk().PageSize(1).Where("status", "draft"), x.userCtx("/invoices", "", "u1")), `value="every"`)
}

func TestBulkCardsHaveNoSelectedScope(t *testing.T) {
	x := ownedInvoices(t, Extensions{})
	html := listHTML(t, x.ui.List("invoices").Bulk().As("cards"), x.userCtx("/invoices", "", "u1"))
	assertContains(t, html, `value="page">This page (2)</option>`)
	assertNotContains(t, html, `value="selected"`, `name="ids"`, `data-cui-comp="ui-selection"`)
}

func TestBulkBarWaitsForASelection(t *testing.T) {
	x := ownedInvoices(t, Extensions{})
	html := listHTML(t, x.ui.List("invoices").Bulk(), x.userCtx("/invoices", "", "u1"))
	sel, body, rows, bar := strings.Index(html, `fui-selection--floating`), strings.Index(html, `class="fui-selection__body"`), strings.Index(html, `form="eui-invoices-bulk"`), strings.Index(html, `id="eui-invoices-bulk"`)
	if sel < 0 || body < sel || rows < body || bar < rows {
		t.Errorf("selection order broken:\n%s", html)
	}
	assertContains(t, html, `form="eui-invoices-bulk" type="reset"`)
}

func TestBulkExportCarriesKey(t *testing.T) {
	x := ownedInvoices(t, Extensions{})
	assertContains(t, listHTML(t, x.ui.List("invoices").Bulk().Key("inv"), x.userCtx("/invoices", "?inv_filter=status+%3D+%22draft%22", "u1")),
		`href="/api/invoices/_export.csv?_list=inv&amp;inv_filter=status+%3D+%22draft%22"`, `id="eui-inv-bulk"`)
}

// Embedded / Top, InlineEdit, Relation links, AfterList guard, E2E NullBool.

func TestRelatedListIsEmbedded(t *testing.T) {
	rows := invoiceRows()
	rows["payments"] = []map[string]any{
		{"id": "p1", "invoice_id": "inv-1", "amount": "10.00", "method": "card"},
		{"id": "p2", "invoice_id": "inv-1", "amount": "20.00", "method": "cash"},
	}
	x := newTestUI(t, paymentsWithViews(), rows, withAPI(map[string]string{"invoices": "/api/invoices", "payments": "/api/payments"}))
	body := relatedTabHTML(t, x)
	sec := body[strings.Index(body, `id="eui-related-payments"`):]
	assertNotContains(t, sec, "fui-filter-toolbar", "fui-tab-nav", "fui-button--primary", "New Payment")
	i := strings.Index(sec, `href="/rec/payments/create?prefill_invoice_id=inv-1"`)
	if i < 0 {
		t.Fatalf("no Add link:\n%s", sec)
	}
	assertContains(t, sec[strings.LastIndex(sec[:i], "<a "):i], "fui-button--secondary", "fui-button--small")
	assertContains(t, sec, ">Add payment<", `<span class="fui-muted" data-cui-comp="ui-muted">2</span>`, "<table")
}

func TestRelatedListEmptyIsOneLine(t *testing.T) {
	x := newTestUI(t, paymentsWithViews(), invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices", "payments": "/api/payments"}))
	body := relatedTabHTML(t, x)
	sec := body[strings.Index(body, `id="eui-related-payments"`):]
	assertContains(t, sec, "fui-empty-state--compact")
	assertNotContains(t, sec, "<table")
	if strings.Count(sec, "/rec/payments/create") != 1 {
		t.Errorf("expected one Add link:\n%s", sec)
	}
}

func TestPageListIsNotEmbedded(t *testing.T) {
	x := newTestUI(t, paymentsWithViews(), invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices", "payments": "/api/payments"}))
	assertContains(t, listHTML(t, x.ui.List("payments"), x.userCtx("/rec/payments", "", "u1")), "fui-filter-toolbar", "fui-button--primary", "New Payment")
}

func TestTopPreviewsFirstRows(t *testing.T) {
	x := newInvoiceUI(t)
	seedInvoiceRows(t, x, "g", 5, "1.00")
	assertContains(t, listHTML(t, x.ui.List("invoices").Base("/inv").Key("w").Embedded().PageSize(2), x.userCtx("/dash", "", "u1")), "w_page=2", "w_sort=", "Actions for g1")
	top := listHTML(t, x.ui.List("invoices").Base("/inv").Key("w").Embedded().Top(2), x.userCtx("/dash", "?w_page=3&w_sort=number&w_dir=desc", "u1"))
	assertNotContains(t, top, "w_page=", "w_sort=", "Actions for", `href="/inv/inv-1"`)
	assertContains(t, top, `href="/inv/g2"`, `<span class="fui-muted" data-cui-comp="ui-muted">6</span>`)
	if strings.Count(top, "<tr") != 3 {
		t.Errorf("expected 3 tr elements:\n%s", top)
	}
}

func TestListInlineEdit(t *testing.T) {
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Fields = append(inv.Fields, schema.Field{Name: "po", Type: schema.String})
	ents["invoices"] = inv
	rows := invoiceRows()
	rows["invoices"][0]["po"] = "PO-7"
	x := newTestUI(t, ents, rows, withAPI(map[string]string{"invoices": "/api/invoices"}))
	h := listHTML(t, x.ui.List("invoices").InlineEdit().Columns("number", "status", "po", "issued_on", "customer_id", "token"), x.userCtx("/invoices", "?sort=number", "u1"))
	assertContains(t, h, `data-cui-comp="ui-inline-edit"`, `data-cui-rpc="/api/invoices/inv-1"`, `data-cui-rpc-method="PUT"`,
		`data-cui-rpc-navigate="/invoices?sort=number"`, `name="po"`, `value="PO-7"`, `fui-field--label-hidden`, "Select a value to edit it in place.")
	assertNotContains(t, h, `name="number"`, `name="status"`, `name="issued_on"`, `name="customer_id"`, `name="token"`)

	inv.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: "invoices:read", Update: "invoices:write"}}
	ents["invoices"] = inv
	y := newTestUI(t, ents, rows, withAPI(map[string]string{"invoices": "/api/invoices"}))
	policy := access.NewRolePolicy()
	grant(t, policy, "reader", "invoices:read")
	ro := listHTML(t, y.ui.List("invoices").Columns("number", "po").InlineEdit(), access.WithRoles(access.WithPolicy(y.userCtx("/invoices", "", "u1"), policy), []string{"reader"}))
	assertContains(t, ro, "PO-7")
	assertNotContains(t, ro, "ui-inline-edit", "edit it in place")
	assertNotContains(t, listHTML(t, x.ui.List("invoices"), x.userCtx("/invoices", "", "u1")), "ui-inline-edit")
}

func TestListInlineEditSkipsMaskedValues(t *testing.T) {
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Fields = append(inv.Fields, schema.Field{Name: "secret", Type: schema.String}, schema.Field{Name: "po", Type: schema.String})
	ents["invoices"] = inv
	rows := invoiceRows()
	rows["invoices"][0]["secret"], rows["invoices"][0]["po"] = "real-value", "PO-7"
	x := newTestUI(t, ents, rows, withAPI(map[string]string{"invoices": "/api/invoices"}))
	ch, err := x.host.Crud(mustEntity(t, x, "invoices"))
	if err != nil {
		t.Fatal(err)
	}
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterList, func(_ context.Context, data any) error {
		if p, ok := data.(*hook.ListPayload); ok {
			for _, r := range p.Results {
				r["secret"] = "****"
			}
		}
		return nil
	})
	h := listHTML(t, x.ui.List("invoices").Columns("number", "secret", "po").InlineEdit(), x.userCtx("/invoices", "", "u1"))
	assertNotContains(t, h, `name="secret"`)
	assertContains(t, h, `name="po"`)
}

func TestRelationCellLinksToRecord(t *testing.T) {
	x := usersPostsWorld(t, []map[string]any{{"id": "usr-7k2", "name": "Jane Author"}})
	assertContains(t, listHTML(t, x.ui.WithRecordPath(recPath).List("posts"), x.userCtx("/posts", "", "u1")), `href="/rec/users/usr-7k2"`, "fui-tag", "Jane Author")
	plain := listHTML(t, x.ui.List("posts"), x.userCtx("/posts", "", "u1"))
	assertContains(t, plain, "Jane Author")
	assertNotContains(t, plain, "/users/usr-7k2")
	none := x.ui.WithRecordPath(func(*entity.Entity) (string, bool) { return "", false })
	assertNotContains(t, listHTML(t, none.List("posts"), x.userCtx("/posts", "", "u1")), "/users/usr-7k2")
}

func TestRelationLinkRefusedCarriesNoID(t *testing.T) {
	x := usersPostsWorld(t, []map[string]any{{"id": "usr-7k2", "name": "Jane Author"}})
	assertNotContains(t, listHTML(t, x.ui.WithRecordPath(recPath).List("posts"), x.ctx("/posts", "")), "usr-7k2", "Jane Author")
}

func TestRelationLinkNeedsAReadTitle(t *testing.T) {
	x := usersPostsWorld(t, []map[string]any{{"id": "usr-7k2", "name": "Jane Author"}})
	ch, err := x.host.Crud(mustEntity(t, x, "users"))
	if err != nil {
		t.Fatal(err)
	}
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeList, func(_ context.Context, data any) error {
		data.(*hook.ListPayload).AddWhere("name = $1", "nobody")
		return nil
	})
	assertNotContains(t, listHTML(t, x.ui.WithRecordPath(recPath).List("posts"), x.userCtx("/posts", "", "u1")), `href="/rec/users/`)
}

func TestEntityListRejectsRowCountChange(t *testing.T) {
	for _, change := range []string{"drop", "append"} {
		t.Run(change, func(t *testing.T) {
			x := newInvoiceUI(t)
			ch, err := x.host.Crud(mustEntity(t, x, "invoices"))
			if err != nil {
				t.Fatal(err)
			}
			ch.Hooks = hook.NewHookRegistry()
			calls := 0
			ch.Hooks.RegisterHook(hook.AfterList, func(_ context.Context, data any) error {
				calls++
				p := data.(*hook.ListPayload)
				if change == "append" {
					p.Results = append(p.Results, p.Results[0])
				} else {
					p.Results = nil
				}
				return nil
			})
			ctx := x.userCtx("/invoices", "", "u1")
			if body := listHTML(t, x.ui.List("invoices"), ctx); calls != 1 || !strings.Contains(body, i18nui.EntitySlotFailedBody.Text(ctx)) {
				t.Fatalf("list accepted %s results (calls=%d)", change, calls)
			}
		})
	}
}

func TestNullBoolListIsUnset(t *testing.T) {
	cfg := entity.EntityConfig{
		Fields:   []schema.Field{{Name: "name", Type: schema.String}, {Name: "active", Type: schema.Bool}},
		Exposure: &entity.ExposureConfig{Public: true},
	}.WithTimestamps(false)
	x := newTestUI(t, map[string]entity.EntityConfig{"flags": cfg}, map[string][]map[string]any{"flags": {
		{"id": "unset", "name": "Unset"}, {"id": "off", "name": "Disabled", "active": false}, {"id": "on", "name": "Enabled", "active": true},
	}})
	body := listHTML(t, x.ui.List("flags").Base("/flags").Columns("name", "active"), x.ctx("/flags", ""))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, "<!doctype html><body>"+body)
	}))
	t.Cleanup(srv.Close)
	var labels []string
	if err := chromedp.Do(chromedptest.Context(t), chromedp.Navigate(srv.URL),
		chromedptest.EvalInto(`['unset', 'off', 'on'].map(id => document.getElementById(id).querySelectorAll('td')[1].textContent.trim())`, &labels)); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(labels, []string{"—", "No", "Yes"}) {
		t.Fatalf("boolean cells = %q", labels)
	}
}
