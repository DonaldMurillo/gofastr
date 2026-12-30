package entityui

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	stdhtml "html"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/upload"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/dsl"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/internal/ownertest"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
	"github.com/chromedp/chromedp"
)

// The list tests stand up a real SQLite database, real entities and real
// CRUD handlers, the shape framework/crud's own tests use: the guards
// under test are about what reaches SQL, so the data source cannot be a
// stub. newTestUI is shared with the record tests; keep it general.

// testUser is the minimal user shape handler.SetUser carries.
type testUser struct{ id string }

func (u *testUser) GetID() string { return u.id }

// testRegistry is the entity.Registry the Host sees.
type testRegistry struct{ ents map[string]*entity.Entity }

func (r *testRegistry) All() map[string]*entity.Entity { return r.ents }

func (r *testRegistry) AllSorted() []*entity.Entity {
	names := make([]string, 0, len(r.ents))
	for n := range r.ents {
		names = append(names, n)
	}
	slices.Sort(names)
	out := make([]*entity.Entity, 0, len(names))
	for _, n := range names {
		out = append(out, r.ents[n])
	}
	return out
}

func (r *testRegistry) Get(name string) (*entity.Entity, error) {
	e, ok := r.ents[name]
	if !ok {
		return nil, fmt.Errorf("entity: %q is not registered", name)
	}
	return e, nil
}

// testHost is entityui.Host over the test registry and database.
type testHost struct {
	reg   *testRegistry
	db    *sql.DB
	cruds map[string]*crud.CrudHandler
	apis  map[string]string
	tr    *i18n.Translator
	audit AuditReader
	store upload.Storage
}

func (h *testHost) Registry() entity.Registry { return h.reg }

func (h *testHost) Crud(e *entity.Entity) (*crud.CrudHandler, error) {
	if ch, ok := h.cruds[e.GetName()]; ok {
		return ch, nil
	}
	ch := crud.NewCrudHandler(e, h.db).WithJSONCase(crud.CaseSnake)
	ch.Storage = h.store
	h.cruds[e.GetName()] = ch
	return ch, nil
}

func (h *testHost) APIPath(e *entity.Entity) (string, bool) {
	p, ok := h.apis[e.GetName()]
	return p, ok && p != ""
}

func (h *testHost) Translator() *i18n.Translator { return h.tr }

func (h *testHost) Audit() AuditReader { return h.audit }

// testUI is one test's app: its entities, database and entityui.UI.
type testUI struct {
	tb   testing.TB
	ui   *UI
	host *testHost
	db   *sql.DB
}

type testUIOption func(*testUI)

// withAPI mounts REST write routes for the named entities, the shape
// App.APIPath reports: an entity with none renders read-only.
func withAPI(paths map[string]string) testUIOption {
	return func(x *testUI) {
		for k, v := range paths {
			x.host.apis[k] = v
		}
	}
}

// withStorage gives every CRUD handler a file store, as
// framework.WithFileStorage does.
func withStorage(st upload.Storage) testUIOption {
	return func(x *testUI) { x.host.store = st }
}

// withTranslator installs a catalog-backed translator.
func withTranslator(tr *i18n.Translator) testUIOption {
	return func(x *testUI) { x.host.tr = tr }
}

// withAudit installs an audit reader.
func withAudit(a AuditReader) testUIOption {
	return func(x *testUI) { x.host.audit = a }
}

// newTestUI registers the entities over one in-memory SQLite database,
// migrates every table, seeds rows inserted as raw column maps, and
// builds the UI with no extensions.
func newTestUI(t testing.TB, ents map[string]entity.EntityConfig, rows map[string][]map[string]any, opts ...testUIOption) *testUI {
	t.Helper()
	return newTestUIExt(t, ents, rows, Extensions{}, opts...)
}

// newTestUIExt is newTestUI with the Extensions New checks.
func newTestUIExt(t testing.TB, ents map[string]entity.EntityConfig, rows map[string][]map[string]any, ext Extensions, opts ...testUIOption) *testUI {
	t.Helper()
	x := newTestHost(t, ents, rows, opts...)
	ui, err := New(x.host, ext)
	if err != nil {
		t.Fatalf("entityui.New: %v", err)
	}
	x.ui = ui
	return x
}

// newTestHost builds the host half: database, entities, rows, options.
func newTestHost(t testing.TB, ents map[string]entity.EntityConfig, rows map[string][]map[string]any, opts ...testUIOption) *testUI {
	t.Helper()
	db := sqltest.OpenMemory(t)
	// Every :memory: connection is its own empty database: a second
	// pooled connection reported "no such table".
	reg := &testRegistry{ents: map[string]*entity.Entity{}}
	for name, cfg := range ents {
		cfg.Name = name
		e := entity.Define(name, cfg)
		e.SetDB(db)
		if err := e.Validate(); err != nil {
			t.Fatalf("entity %s: %v", name, err)
		}
		reg.ents[name] = e
	}
	if err := migrate.AutoMigrate(db, reg); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	x := &testUI{
		tb: t,
		host: &testHost{
			reg:   reg,
			db:    db,
			cruds: map[string]*crud.CrudHandler{},
			apis:  map[string]string{},
		},
		db: db,
	}
	for _, o := range opts {
		o(x)
	}
	// Seed in dependency order: a relation's target table fills before
	// the table that points at it, so foreign keys hold.
	names := make([]string, 0, len(rows))
	for name := range rows {
		names = append(names, name)
	}
	slices.SortFunc(names, func(a, b string) int {
		if d := relationDepth(reg.ents[a], reg, 0) - relationDepth(reg.ents[b], reg, 0); d != 0 {
			return d
		}
		return strings.Compare(a, b)
	})
	for _, name := range names {
		e := reg.ents[name]
		for _, row := range rows[name] {
			insertRow(t, db, e.GetTable(), row)
		}
	}
	return x
}

// relationDepth is how deep an entity's chain of relation targets nests.
func relationDepth(e *entity.Entity, reg *testRegistry, seen int) int {
	if seen > 8 {
		return seen
	}
	depth := 0
	for _, f := range e.GetFields() {
		if f.Type != schema.Relation || f.To == "" || f.To == e.GetName() {
			continue
		}
		if target, ok := reg.ents[f.To]; ok {
			if d := relationDepth(target, reg, seen+1) + 1; d > depth {
				depth = d
			}
		}
	}
	return depth
}

// insertRow writes one row by its column map.
func insertRow(t testing.TB, db *sql.DB, table string, row map[string]any) {
	t.Helper()
	cols := make([]string, 0, len(row))
	for c := range row {
		cols = append(cols, c)
	}
	slices.Sort(cols)
	ph := make([]string, len(cols))
	vals := make([]any, len(cols))
	for i, c := range cols {
		ph[i] = "?"
		vals[i] = row[c]
	}
	q := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", query.QuoteIdent(table), strings.Join(cols, ","), strings.Join(ph, ","))
	if _, err := db.Exec(q, vals...); err != nil {
		t.Fatalf("seed %s: %v", table, err)
	}
}

// ctx builds a request context for path+query the way the UI host does.
func (x *testUI) ctx(path, query string) context.Context {
	req := httptest.NewRequest(http.MethodGet, path+query, nil)
	return app.WithRequest(context.Background(), req)
}

// userCtx is ctx with a signed-in user (and an owner, once the owner
// extractor below is installed).
func (x *testUI) userCtx(path, query, userID string) context.Context {
	req := httptest.NewRequest(http.MethodGet, path+query, nil)
	return handler.SetUser(app.WithRequest(context.Background(), req), &testUser{id: userID})
}

// installOwnerExtractor wires framework/owner against testUser, the way
// auth middleware would.
var installOwnerExtractor = ownertest.Install[*testUser]

// listHTML renders one builder for a context and returns its HTML.
func listHTML(t testing.TB, b *ListBuilder, ctx context.Context) string {
	t.Helper()
	return string(b.RenderCtx(ctx))
}

// A visible-fields shorthand for the entity configs in the tests.
func fields(fs ...schema.Field) []schema.Field { return fs }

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

func TestUIOptionsIgnoreNilAndListBuilderOptionsApply(t *testing.T) {
	if _, err := New(nil, Extensions{}); err == nil || !strings.Contains(err.Error(), "New needs a Host") {
		t.Errorf("New(nil) err = %v", err)
	}
	x := ordersUI(t, withAPI(map[string]string{"orders": "/api/orders"}))
	u := x.ui
	if u.WithRecordPath(nil) != u || u.WithCreatePath(nil) != u || u.WithSavedViews(nil) != u || u.WithActorName(nil) != u {
		t.Error("a nil option returned a different UI")
	}
	if p, ok := u.WritePath(mustEntity(t, x, "orders")); !ok || p != "/api/orders" {
		t.Errorf("WritePath = %q %v", p, ok)
	}
	if p, ok := u.WritePath(nil); ok || p != "" {
		t.Errorf("WritePath(nil) = %q %v", p, ok)
	}
	plain := listHTML(t, u.List("orders"), x.ctx("/orders", ""))
	assertNotContains(t, plain, "fui-data-table--flush", "probe-action")
	tuned := listHTML(t, u.List("orders").Flush().Actions(render.HTML(`<a id="probe-action">Import</a>`)), x.ctx("/orders", ""))
	assertContains(t, tuned, "fui-data-table--flush", `<a id="probe-action">Import</a><a class="fui-button fui-button--primary" href="/orders/create"`)
	empty := newTestUI(t, map[string]entity.EntityConfig{"orders": ordersConfig()}, nil)
	assertContains(t, listHTML(t, empty.ui.List("orders").Empty("Nothing booked yet"), empty.ctx("/orders", "")),
		`<p class="fui-empty-state__description" data-cui-internal="">Nothing booked yet</p>`)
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

// QueryBox, filter rows/chips/quoting, empty states, tab counts, list security, sweep list, and deleted/trash views.

func notesConfig() entity.EntityConfig {
	return entity.EntityConfig{
		Fields: fields(
			schema.Field{Name: "name", Type: schema.String, Required: true},
			schema.Field{Name: "status", Type: schema.Enum, Values: []string{"open", "paid"}},
		),
		Exposure: &entity.ExposureConfig{Public: true},
		Scope:    &entity.ScopeConfig{SoftDelete: true},
	}
}

func notesRows() []map[string]any {
	return []map[string]any{
		{"id": "n1", "name": "live one", "status": "open", "deleted_at": nil},
		{"id": "n2", "name": "dead one", "status": "paid", "deleted_at": "2026-01-01T00:00:00Z"},
	}
}

func withSingleConn() testUIOption { return func(x *testUI) { x.db.SetMaxOpenConns(1) } }

func deletedUI(t *testing.T) *testUI {
	t.Helper()
	return newTestUI(t, map[string]entity.EntityConfig{"notes": notesConfig()}, map[string][]map[string]any{"notes": notesRows()},
		withAPI(map[string]string{"notes": "/api/notes"}), withSingleConn())
}

func deletedWriteMux(x *testUI) *http.ServeMux {
	mux := http.NewServeMux()
	mux.Handle("POST /api/notes/{id}/_restore", x.ui.RestoreHandler("notes"))
	mux.Handle("POST /api/notes/{id}/_purge", x.ui.PurgeHandler("notes"))
	return mux
}

func withUserRequest(r *http.Request, id string) *http.Request {
	return r.WithContext(handler.SetUser(r.Context(), &testUser{id: id}))
}

func postDeletedWrite(t *testing.T, x *testUI, path, back string) *httptest.ResponseRecorder {
	t.Helper()
	return postDeletedWriteAs(x, path, back, "u1", nil)
}

func postDeletedWriteAs(x *testUI, path, back, user string, policy *access.RolePolicy, roles ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(url.Values{"back": {back}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if user != "" {
		r = withUserRequest(r, user)
	}
	if policy != nil {
		r = r.WithContext(access.WithRoles(access.WithPolicy(r.Context(), policy), roles))
	}
	w := httptest.NewRecorder()
	deletedWriteMux(x).ServeHTTP(w, r)
	return w
}

func ownerNotesUI(t *testing.T) (*testUI, *access.RolePolicy) {
	t.Helper()
	installOwnerExtractor(t)
	cfg := notesConfig()
	cfg.Scope = &entity.ScopeConfig{SoftDelete: true, OwnerField: "user_id"}
	cfg.Fields = fields(
		schema.Field{Name: "user_id", Type: schema.String, Required: true},
		schema.Field{Name: "name", Type: schema.String, Required: true},
		schema.Field{Name: "status", Type: schema.Enum, Values: []string{"open", "paid"}},
	)
	cfg.Exposure = &entity.ExposureConfig{Public: true, Access: entity.AccessControl{Update: "notes:update", Delete: "notes:delete"}}
	x := newTestUI(t, map[string]entity.EntityConfig{"notes": cfg}, map[string][]map[string]any{"notes": {
		{"id": "u1-dead", "user_id": "u1", "name": "u1 trashed", "status": "open", "deleted_at": "2026-01-01T00:00:00Z"},
		{"id": "u2-dead", "user_id": "u2", "name": "u2 trashed", "status": "open", "deleted_at": "2026-01-01T00:00:00Z"},
	}}, withAPI(map[string]string{"notes": "/api/notes"}), withSingleConn())
	policy := access.NewRolePolicy()
	policy.Register("notes:update", "notes:delete")
	grant(t, policy, "editor", "notes:update", "notes:delete")
	return x, policy
}

func countedInvoices(t *testing.T, tweak ...func(*entity.DisplayConfig)) *testUI {
	t.Helper()
	installOwnerExtractor(t)
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Fields = append(inv.Fields, schema.Field{Name: "owner_id", Type: schema.String, Hidden: true})
	inv.Scope = &entity.ScopeConfig{OwnerField: "owner_id"}
	inv.SearchFields = []string{"number"}
	d := *inv.Display
	d.Description = "Every invoice issued."
	d.Views = []entity.ListView{{Key: "drafts", Label: "Drafts", Where: `status = "draft"`}}
	for _, f := range tweak {
		f(&d)
	}
	inv.Display = &d
	ents["invoices"] = inv
	rows := invoiceRows()
	rows["invoices"] = []map[string]any{
		{"id": "a1", "number": "A-1", "status": "draft", "owner_id": "u1"},
		{"id": "a2", "number": "A-2", "status": "paid", "owner_id": "u1"},
		{"id": "b1", "number": "B-1", "status": "draft", "owner_id": "u2"},
		{"id": "b2", "number": "B-2", "status": "draft", "owner_id": "u2"},
	}
	return newTestUIExt(t, ents, rows, Extensions{}, withAPI(map[string]string{"invoices": "/api/invoices"}))
}

func tabBadges(html string) map[string]string {
	out := map[string]string{}
	re := regexp.MustCompile(`<a [^>]*class="fui-tab-nav__link"[^>]*>([^<]+)(?:<span [^>]*class="fui-tab-nav__badge"[^>]*>([^<]*)</span>)?</a>`)
	for _, m := range re.FindAllStringSubmatch(html, -1) {
		out[m[1]] = m[2]
	}
	return out
}

func emptyRegion(t *testing.T, html string) string {
	t.Helper()
	i := strings.Index(html, `data-cui-comp="ui-empty-state"`)
	if i < 0 {
		t.Fatalf("no empty state:\n%s", html)
	}
	return html[i:]
}

type staticComp string

func (c staticComp) Render() render.HTML                   { return render.HTML(c) }
func (c staticComp) RenderCtx(context.Context) render.HTML { return render.HTML(c) }

func submitQueryBox(h string) url.Values {
	q := url.Values{}
	for _, m := range regexp.MustCompile(`(?s)<select[^>]*name="(rf|ro)"[^>]*>(.*?)</select>`).FindAllStringSubmatch(h, -1) {
		opts := regexp.MustCompile(`<option[^>]*>`).FindAllString(m[2], -1)
		i := max(slices.IndexFunc(opts, func(o string) bool { return strings.Contains(o, " selected") }), 0)
		q.Add(m[1], tagValue(opts[i]))
	}
	for _, m := range regexp.MustCompile(`<input[^>]*name="(rv|filter)"[^>]*>`).FindAllStringSubmatch(h, -1) {
		q.Add(m[1], tagValue(m[0]))
	}
	return q
}

func tagValue(tag string) string {
	if m := regexp.MustCompile(` value="([^"]*)"`).FindStringSubmatch(tag); m != nil {
		return stdhtml.UnescapeString(m[1])
	}
	return ""
}

// QueryBox, filter rows, chips, and quoting tests.

func TestQueryBoxFiltersAndRoundTrips(t *testing.T) {
	x := ordersUI(t)
	b := x.ui.List("orders").QueryBox()
	html := listHTML(t, b, x.ctx("/orders", ""))
	assertContains(t, html, `name="filter"`, "Filter",
		`>name</code> <code class="fui-code" data-cui-comp="ui-code">status</code> <code class="fui-code" data-cui-comp="ui-code">amount</code>`)
	assertNotContains(t, html, "memo")
	filtered := listHTML(t, b, x.ctx("/orders", "?filter=status+%3D+%22open%22"))
	assertContains(t, filtered, "alpha", `value="open"`, `status = &quot;open&quot;`)
	assertNotContains(t, filtered, "zeta")
	assertContains(t, listHTML(t, b, x.ctx("/orders", "?filter="+url.QueryEscape(`status = "open" or name = "zeta"`))),
		`value="status = &quot;open&quot; or name = &quot;zeta&quot;"`)
}

func TestQueryBoxExplainsSyntax(t *testing.T) {
	x := ordersUI(t)
	b := x.ui.List("orders").QueryBox()
	const example = `status = "open" and amount > 100`
	assertContains(t, stdhtml.UnescapeString(listHTML(t, b, x.ctx("/orders", ""))),
		`placeholder="`+example+`"`, "Quote text", ">"+example+"</code>", ">!=</code>", ">>=</code>", ">contains</code>", ">in [a, b]</code>", ">and</code>", ">or</code>", ">( )</code>")
	assertNotContains(t, listHTML(t, b, x.ctx("/orders", "?filter="+url.QueryEscape(example))), "Filter not applied")

	notes := newTestUI(t, map[string]entity.EntityConfig{"notes": {
		Fields: fields(schema.Field{Name: "id", Type: schema.String}, schema.Field{Name: "title", Type: schema.String}), Exposure: &entity.ExposureConfig{Public: true},
	}}, map[string][]map[string]any{"notes": {{"id": "n1", "title": "a note"}}})
	nb := notes.ui.List("notes").QueryBox()
	const plain = `title contains "a"`
	assertContains(t, stdhtml.UnescapeString(listHTML(t, nb, notes.ctx("/notes", ""))), `placeholder="`+plain+`"`)
	got := listHTML(t, nb, notes.ctx("/notes", "?filter="+url.QueryEscape(plain)))
	assertContains(t, got, "a note")
	assertNotContains(t, got, "Filter not applied")
}

func TestQueryExampleSkipsUnquotable(t *testing.T) {
	if got := queryExample([]schema.Field{{Name: "kind", Type: schema.Enum, Values: []string{`say "hi"`, "plain"}}, {Name: "owner_id", Type: schema.Relation}, {Name: "active", Type: schema.Bool}}); got != "active = true" {
		t.Errorf("queryExample = %q", got)
	}
	if got := queryExample([]schema.Field{{Name: "due", Type: schema.Date}}); got != "" {
		t.Errorf("date-only example = %q", got)
	}
}

func TestQueryBoxKeyedUsesNamespacedParam(t *testing.T) {
	x := ordersUI(t)
	assertContains(t, listHTML(t, x.ui.List("orders").Key("due").QueryBox(), x.ctx("/orders", "")), `name="due_filter"`)
}

func TestQueryBoxBadTextWarnsNotFails(t *testing.T) {
	x := ordersUI(t)
	assertContains(t, listHTML(t, x.ui.List("orders").QueryBox(), x.ctx("/orders", "?filter=status+%3D")), "Filter not applied", "alpha", "zeta")
}

func TestListToolsShareOneRow(t *testing.T) {
	x := ordersUI(t)
	html := listHTML(t, x.ui.List("orders").QueryBox().ColumnsMenu(), x.ctx("/orders", "?filter=status+%3D+%22open%22"))
	form := regexp.MustCompile(`(?s)<form[^>]*id="eui-orders-toolbar".*?</form>`).FindString(html)
	assertContains(t, form, `name="filter"`, "fui-colpick", `class="fui-dropmenu__count`)
	if strings.Count(form, `name="filter"`) != 1 || strings.Count(html, "fui-filter-toolbar__apply") != 1 || strings.Count(html, "<form") != 1 {
		t.Errorf("toolbar form invariant broken:\n%s", html)
	}
	assertNotContains(t, html, "fui-collapsible")
}

func TestQueryBoxOffByDefault(t *testing.T) {
	x := ordersUI(t)
	assertNotContains(t, listHTML(t, x.ui.List("orders"), x.ctx("/orders", "")), `name="filter"`)
}

func TestListWarnsUndecodableQuery(t *testing.T) {
	x := ordersUI(t)
	b := x.ui.List("orders").QueryBox()
	for _, q := range []string{"?filter=status%ZZ", "?filter=a;b=c", "?q=%"} {
		assertContains(t, listHTML(t, b, x.ctx("/orders", q)), "Filter not applied")
	}
	assertNotContains(t, listHTML(t, b, x.ctx("/orders", "?filter="+url.QueryEscape(`status = "paid"`))), "Filter not applied")
}

func TestUndecodablePairWarnsItsOwnList(t *testing.T) {
	x := ordersUI(t)
	a, b := x.ui.List("orders").Key("a"), x.ui.List("orders").Key("b")
	for _, q := range []string{"?a_sort=name&b_q=%ZZ", "?b_filter=a;b", "?b_f_status=paid%ZZ", "?other=%ZZ"} {
		assertNotContains(t, listHTML(t, a, x.ctx("/page", q)), "Filter not applied")
	}
	for _, q := range []string{"?b_q=%ZZ", "?b_filter=a;b", "?b_f_status=paid%ZZ"} {
		assertContains(t, listHTML(t, b, x.ctx("/page", q)), "Filter not applied")
	}
	assertContains(t, listHTML(t, a, x.ctx("/page", "?b_q%ZZ=x")), "Filter not applied")
}

func TestUndecodableLookParamNoWarning(t *testing.T) {
	noSearch := ordersConfig()
	noSearch.SearchFields = nil
	x := newTestUI(t, map[string]entity.EntityConfig{"orders": ordersConfig(), "plain": noSearch},
		map[string][]map[string]any{"orders": ordersRows(), "plain": ordersRows()})
	for _, q := range []string{"?sort=%ZZ", "?page=%ZZ", "?as=%ZZ", "?cols=a;b", "?per=%"} {
		assertNotContains(t, listHTML(t, x.ui.List("orders"), x.ctx("/orders", q)), "Filter not applied")
	}
	assertNotContains(t, listHTML(t, x.ui.List("plain"), x.ctx("/plain", "?q=%ZZ")), "Filter not applied")
	assertContains(t, listHTML(t, x.ui.List("orders"), x.ctx("/orders", "?saved=%ZZ")), "Filter not applied")
}

func TestFilterRowsBindUnspacedOr(t *testing.T) {
	x := ordersUI(t)
	b := x.ui.List("orders").QueryBox()
	h := listHTML(t, b, x.ctx("/orders", "?"+url.Values{"rf": {"status"}, "ro": {"!="}, "rv": {"open"}, "filter": {`name = "zeta"or(name = "alpha")`}}.Encode()))
	assertContains(t, h, "zeta")
	assertNotContains(t, h, ">alpha<")
	assertContains(t, listHTML(t, b, x.ctx("/orders", "?"+url.Values{"rf": {"status"}, "ro": {"="}, "rv": {""}, "filter": {`status =`}}.Encode())), `value="status ="`)
}

func TestFilterRowsKeepUnrowableTerms(t *testing.T) {
	x := ordersUI(t)
	b := x.ui.List("orders").QueryBox()
	for _, v := range []string{"", " zeta ", strings.Repeat("z", maxFilterRowValue+1)} {
		text := `name = "` + v + `"`
		h := listHTML(t, b, x.ctx("/orders", "?filter="+url.QueryEscape(text)))
		assertContains(t, h, `value="`+strings.ReplaceAll(text, `"`, "&quot;")+`"`)
		assertNotContains(t, h, `value="`+v+`"`, `value="`+strings.TrimSpace(v)+`"`)
	}
	assertContains(t, listHTML(t, b, x.ctx("/orders", "?filter="+url.QueryEscape(`name = "zeta"`))), `value="zeta"`)
}

func TestFilterRowsKeepTermsPastTheCap(t *testing.T) {
	x := ordersUI(t)
	b := x.ui.List("orders").QueryBox()
	var terms []string
	for i := range maxFilterRows {
		terms = append(terms, `name != "x`+strconv.Itoa(i)+`"`)
	}
	h := listHTML(t, b, x.ctx("/orders", "?"+url.Values{"filter": {strings.Join(append(terms, `name != "alpha"`), " and ")}}.Encode()))
	assertContains(t, h, "zeta")
	assertNotContains(t, h, ">alpha<")
	h = listHTML(t, b, x.ctx("/orders", "?"+submitQueryBox(h).Encode()))
	assertNotContains(t, h, ">alpha<")
	for i := range 10 {
		q := submitQueryBox(h)
		last := len(q["rv"]) - 1
		q["rf"][last], q["ro"][last], q["rv"][last] = "name", "!=", "y"+strconv.Itoa(i)
		h = listHTML(t, b, x.ctx("/orders", "?"+q.Encode()))
		assertContains(t, h, "y"+strconv.Itoa(i))
		assertNotContains(t, h, ">alpha<", i18nui.EntityFilterInvalidTitle.English())
	}
}

func TestFilterRowsKeepAFilterAtTheLimit(t *testing.T) {
	x := ordersUI(t)
	b := x.ui.List("orders").QueryBox()
	differ := func(prefix string, n int) []string {
		out := make([]string, n)
		for i := range n {
			out[i] = `name != "` + prefix + strconv.Itoa(i) + `"`
		}
		return out
	}
	terms := append(differ("x", maxFilterRows-1), `name != "alpha"`, "("+strings.Join(differ("g", 52), " or ")+")")
	h := listHTML(t, b, x.ctx("/orders", "?"+url.Values{"filter": {strings.Join(terms, " and ")}}.Encode()))
	for range 2 {
		assertContains(t, h, "zeta")
		assertNotContains(t, h, ">alpha<")
		h = listHTML(t, b, x.ctx("/orders", "?"+submitQueryBox(h).Encode()))
	}
}

func TestFilterRowsWriteTheFilter(t *testing.T) {
	x := ordersUI(t)
	b := x.ui.List("orders").QueryBox()
	empty := listHTML(t, b, x.ctx("/orders", ""))
	assertContains(t, empty, `name="rf"`, `name="ro"`, `name="rv"`, `value="status">Status</option>`, `value="contains">contains</option>`)
	assertNotContains(t, empty, `value="memo"`)
	if i, j := strings.Index(empty, `value="name">Name`), strings.Index(empty, `value="id">Id`); i < 0 || j < i {
		t.Error("system fields do not come last")
	}
	h := listHTML(t, b, x.ctx("/orders", "?"+url.Values{"rf": {"status", ""}, "ro": {"=", "="}, "rv": {"paid", ""}}.Encode()))
	assertContains(t, h, "zeta", `status = &quot;paid&quot;`, "filter=status")
	assertNotContains(t, h, ">alpha<", "rf=", "rv=")
	bad := listHTML(t, b, x.ctx("/orders", "?"+url.Values{"rf": {"nope", "memo", "status"}, "ro": {"=", "=", "drop table"}, "rv": {"x", "m1", "paid"}}.Encode()))
	assertContains(t, bad, "alpha", "zeta")
	assertNotContains(t, bad, i18nui.EntityFilterInvalidTitle.English())
	both := listHTML(t, b, x.ctx("/orders", "?"+url.Values{"rf": {"status"}, "ro": {"!="}, "rv": {"open"}, "filter": {`name = "zeta" or name = "beta"`}}.Encode()))
	assertContains(t, both, "zeta")
	assertNotContains(t, both, ">alpha<")
}

func assertChipRemovalText(t *testing.T, fields []schema.Field, text string) {
	t.Helper()
	parse := func(s string) *filter.Predicate {
		p, err := dsl.ParsePredicate(s, fields)
		if err != nil {
			t.Fatalf("parse %q: %v", s, err)
		}
		return p
	}
	orig := parse(text)
	terms := topLevelTerms(orig)
	if len(terms) != len(orig.Children) {
		t.Fatalf("%q: %d chips for %d terms", text, len(terms), len(orig.Children))
	}
	for i := range terms {
		var kept []string
		var want []filter.Predicate
		for j := range terms {
			if j != i {
				kept, want = append(kept, terms[j]), append(want, orig.Children[j])
			}
		}
		exp := &filter.Predicate{Children: want}
		if len(want) == 1 {
			exp = &want[0]
		}
		if got := parse(strings.Join(kept, " and ")); !reflect.DeepEqual(got, exp) {
			t.Fatalf("%q without chip %d mismatch", text, i)
		}
	}
}

func TestChipRemovalKeepsGrouping(t *testing.T) {
	fs := ordersConfig().Fields
	for _, text := range []string{
		`(status = "open" or status = "paid") and amount > "100" and name = "x"`,
		`name = "y" and (status = "open" or (amount > "100" and (name = "x" or name = "z")))`,
	} {
		assertChipRemovalText(t, fs, text)
	}
	if p, err := dsl.ParsePredicate(`status = "open" or amount > "100"`, fs); err != nil || len(topLevelTerms(p)) != 1 {
		t.Fatalf("top-level or chips = %v, %v", p, err)
	}
}

func TestQueryBoxKeepsGroupParens(t *testing.T) {
	x := ordersUI(t)
	text := `(status = "open" or name = "zeta") and status in ["open", "paid"]`
	assertContains(t, listHTML(t, x.ui.List("orders").QueryBox(), x.ctx("/orders", "?filter="+url.QueryEscape(text))),
		`value="(status = &quot;open&quot; or name = &quot;zeta&quot;) and status in [&quot;open&quot;, &quot;paid&quot;]"`)
}

func TestFilterTextKeepsBackslash(t *testing.T) {
	fs := []schema.Field{{Name: "path", Type: schema.String}}
	m := &meta{byName: map[string]schema.Field{"path": fs[0]}}
	for _, v := range []string{`C:\reports`, `a"b`, `ends\`, `\"`, `x\\y`} {
		row := rowTerms(m, []string{"path"}, []string{"="}, []string{v})
		if len(row) != 1 {
			t.Fatalf("rowTerms dropped %q", v)
		}
		for name, text := range map[string]string{"row": row[0], "term": predicateText(&filter.Predicate{Field: "path", Op: filter.OpEq, Value: v})} {
			if p, err := dsl.ParsePredicate(text, fs); err != nil || p.Value != v {
				t.Errorf("%s %q -> %q (%v)", name, v, text, err)
			}
		}
	}
}

// Empty states & Tab counts.

func TestEmptySearchOffersClear(t *testing.T) {
	x := countedInvoices(t)
	html := listHTML(t, x.ui.List("invoices"), x.userCtx("/invoices", `?q=ZZZ&sort=number`, "u1"))
	empty := emptyRegion(t, html)
	assertContains(t, empty, "No invoices match", `href="/invoices"`, "Clear search and filters")
	assertNotContains(t, empty, "/create")
	assertNotContains(t, html, "No invoices yet")
}

func TestEmptyFilterClearKeepsView(t *testing.T) {
	x := countedInvoices(t)
	assertContains(t, emptyRegion(t, listHTML(t, x.ui.List("invoices"), x.userCtx("/invoices", `?view=drafts&filter=number+%3D+%22A-2%22`, "u1"))),
		"No invoices match", `href="/invoices?view=drafts"`)
}

func TestEmptyFacetOffersClear(t *testing.T) {
	x := countedInvoices(t, func(d *entity.DisplayConfig) { d.Facets = []string{"status"} })
	assertContains(t, emptyRegion(t, listHTML(t, x.ui.List("invoices"), x.userCtx("/invoices", `?f_status=open`, "u1"))), "No invoices match", `href="/invoices"`)
}

func TestEmptySavedViewClears(t *testing.T) {
	x := countedInvoices(t)
	store := newMemSavedViews()
	x.ui = x.ui.WithSavedViews(store)
	store.put("u1", SavedView{ID: "sv-open", Entity: "invoices", Name: "Open", Filter: `status = "open"`})
	assertContains(t, emptyRegion(t, listHTML(t, x.ui.List("invoices").SavedViews(), x.userCtx("/invoices", `?saved=sv-open`, "u1"))), "No invoices match", `href="/invoices"`)
}

func TestEmptyViewNamesTheView(t *testing.T) {
	x := countedInvoices(t)
	empty := emptyRegion(t, listHTML(t, x.ui.List("invoices"), x.userCtx("/invoices", `?view=drafts`, "u3")))
	assertContains(t, empty, "No invoices in this view")
	assertNotContains(t, empty, "/create")
}

func TestEmptyListOffersNew(t *testing.T) {
	x := countedInvoices(t)
	assertContains(t, emptyRegion(t, listHTML(t, x.ui.List("invoices"), x.userCtx("/invoices", "", "u3"))), "No invoices yet", "/create")
}

func TestTabCountsStayInScope(t *testing.T) {
	x := countedInvoices(t)
	html := listHTML(t, x.ui.List("invoices").TabCounts(), x.userCtx("/invoices", "", "u1"))
	if got := tabBadges(html); got["All"] != "2" || got["Drafts"] != "1" {
		t.Fatalf("tab counts = %v", got)
	}
	assertContains(t, html, "Every invoice issued.")
	assertNotContains(t, html, "2 invoices")
}

func TestTabCountsKeepTheFilter(t *testing.T) {
	x := countedInvoices(t)
	if got := tabBadges(listHTML(t, x.ui.List("invoices").TabCounts(), x.userCtx("/invoices", `?view=drafts&filter=number+%3D+%22A-2%22`, "u1"))); got["All"] != "1" || got["Drafts"] != "0" {
		t.Fatalf("tab counts = %v", got)
	}
}

func TestTabCountsFollowFilterRowLinks(t *testing.T) {
	x := countedInvoices(t)
	store := newMemSavedViews()
	x.ui = x.ui.WithSavedViews(store)
	store.put("u1", SavedView{ID: "sv-paid", Entity: "invoices", Name: "Paid", Filter: `status = "paid"`})
	for _, tc := range []struct{ name, query, filter, all, drafts string }{
		{"row filter", "?rf=number&ro=%3D&rv=A-2", `number = "A-2"`, "1", "0"},
		{"row filter on saved tab", "?saved=sv-paid&rf=number&ro=%3D&rv=A-2", `number = "A-2"`, "1", "0"},
		{"inherited saved filter", "?saved=sv-paid", "", "2", "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			html := listHTML(t, x.ui.List("invoices").QueryBox().TabCounts().SavedViews(), x.userCtx("/invoices", tc.query, "u1"))
			if got := tabBadges(html); got["All"] != tc.all || got["Drafts"] != tc.drafts {
				t.Errorf("badges = %v", got)
			}
			if link := hrefWith(t, html, func(q url.Values) bool { return q.Get("view") == "drafts" }); link == nil || link.Get("filter") != tc.filter {
				t.Errorf("Drafts link = %v, want filter %q", link, tc.filter)
			}
		})
	}
}

func TestTabCountsKeepTheSearch(t *testing.T) {
	x := countedInvoices(t)
	if got := tabBadges(listHTML(t, x.ui.List("invoices").TabCounts(), x.userCtx("/invoices", `?view=drafts&q=A-2`, "u1"))); got["All"] != "1" || got["Drafts"] != "0" {
		t.Fatalf("tab counts = %v", got)
	}
}

func TestTabCountsHonorBeforeListScope(t *testing.T) {
	x := countedInvoices(t)
	ch, err := x.host.Crud(mustEntity(t, x, "invoices"))
	if err != nil {
		t.Fatal(err)
	}
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeList, func(_ context.Context, data any) error {
		data.(*hook.ListPayload).AddWhere("status = $1", "draft")
		return nil
	})
	if got := tabBadges(listHTML(t, x.ui.List("invoices").TabCounts(), x.userCtx("/invoices", `?view=drafts`, "u1"))); got["All"] != "1" {
		t.Fatalf("SECURITY: tab counts = %v", got)
	}
}

func TestTabCountsSavedViewFilter(t *testing.T) {
	x := countedInvoices(t)
	store := newMemSavedViews()
	x.ui = x.ui.WithSavedViews(store)
	store.put("u1", SavedView{Entity: "invoices", Name: "Paid", Filter: `status = "paid"`})
	if got := tabBadges(listHTML(t, x.ui.List("invoices").TabCounts().SavedViews(), x.userCtx("/invoices", `?filter=number+%3D+%22A-9%22`, "u1"))); got["Paid"] != "1" || got["All"] != "0" {
		t.Fatalf("tab counts = %v", got)
	}
}

func TestTabCountsOffByDefault(t *testing.T) {
	x := countedInvoices(t)
	html := listHTML(t, x.ui.List("invoices"), x.userCtx("/invoices", "", "u1"))
	assertContains(t, html, "2 invoices")
	assertNotContains(t, html, "fui-tab-nav__badge")
}

// List security & sweep tests.

func TestListRefusesAnonymousDefaultPosture(t *testing.T) {
	x := newTestUI(t, map[string]entity.EntityConfig{"notes": {Fields: fields(schema.Field{Name: "title", Type: schema.String})}},
		map[string][]map[string]any{"notes": {{"id": "n1", "title": "classified note"}}})
	html := listHTML(t, x.ui.List("notes"), x.ctx("/notes", ""))
	assertNotContains(t, html, "classified note")
	assertContains(t, html, AccessDeniedTitle.English())
}

func TestUnknownViewParamShowsAll(t *testing.T) {
	cfg := ordersConfig()
	cfg.Display = &entity.DisplayConfig{Views: []entity.ListView{{Key: "open", Where: `status = "open"`}}}
	x := newTestUI(t, map[string]entity.EntityConfig{"orders": cfg}, map[string][]map[string]any{"orders": {{"id": "o1", "name": "paid one", "status": "paid"}}})
	html := listHTML(t, x.ui.List("orders"), x.ctx("/orders", "?view=nope"))
	assertContains(t, html, "paid one")
	assertNotContains(t, html, `aria-current="page" href="/orders?view=open"`)
}

func TestHiddenDefaultViewFallsBackToAll(t *testing.T) {
	ext := Extensions{Entities: map[string]Extension{"orders": {Views: map[string]ViewFunc{"open": {
		Filter: sweepOpenOnly, Show: func(context.Context) bool { return false },
	}}}}}
	cfg := ordersConfig()
	cfg.Display = &entity.DisplayConfig{Views: []entity.ListView{{Key: "open", Default: true}}}
	x := newTestUIExt(t, map[string]entity.EntityConfig{"orders": cfg}, map[string][]map[string]any{"orders": {{"id": "o1", "name": "paid one", "status": "paid"}}}, ext)
	assertContains(t, listHTML(t, x.ui.List("orders"), x.ctx("/orders", "")), "paid one")
}

func TestViewFuncPredicateCheckedBeforeSQL(t *testing.T) {
	ext := Extensions{Entities: map[string]Extension{"orders": {Views: map[string]ViewFunc{"weird": {
		Filter: func(context.Context) (*filter.Predicate, error) {
			return &filter.Predicate{Field: "not_a_field", Op: filter.OpEq, Value: "x"}, nil
		},
	}}}}}
	x := newTestUIExt(t, map[string]entity.EntityConfig{"orders": {
		Fields:   fields(schema.Field{Name: "name", Type: schema.String}, schema.Field{Name: "secret", Type: schema.String, Hidden: true}, schema.Field{Name: "memo", Type: schema.String, NoQuery: true}),
		Exposure: &entity.ExposureConfig{Public: true}, Display: &entity.DisplayConfig{Views: []entity.ListView{{Key: "weird"}}},
	}}, map[string][]map[string]any{"orders": {{"id": "o1", "name": "visible row", "secret": "s3cret", "memo": "m"}}}, ext)
	html := listHTML(t, x.ui.List("orders").View("weird"), x.ctx("/orders", ""))
	assertContains(t, html, "Couldn&#39;t load this section")
	assertNotContains(t, html, "visible row", "s3cret")
}

func publicPostsPrivateUsersUI(t *testing.T, facet bool) *testUI {
	t.Helper()
	posts := entity.EntityConfig{
		Fields:   fields(schema.Field{Name: "title", Type: schema.String}, schema.Field{Name: "author_id", Type: schema.Relation, To: "users"}),
		Exposure: &entity.ExposureConfig{Public: true},
	}
	if facet {
		posts.Display = &entity.DisplayConfig{Facets: []string{"author_id"}}
	}
	return newTestUI(t, map[string]entity.EntityConfig{
		"users": {Fields: fields(schema.Field{Name: "name", Type: schema.String})}, "posts": posts,
	}, map[string][]map[string]any{
		"users": {{"id": "u1", "name": "Jane Author"}}, "posts": {{"id": "p1", "title": "Hello", "author_id": "u1"}},
	})
}

func TestRelationCellMutedWhenRefused(t *testing.T) {
	x := publicPostsPrivateUsersUI(t, false)
	html := listHTML(t, x.ui.List("posts"), x.ctx("/posts", ""))
	assertContains(t, html, "Hello")
	assertNotContains(t, html, "Jane Author", ">u1<")
}

func TestRelationFacetRefusedShowsNoOptions(t *testing.T) {
	x := publicPostsPrivateUsersUI(t, true)
	assertNotContains(t, listHTML(t, x.ui.List("posts"), x.ctx("/posts", "")), `name="f_author_id"`, "Jane Author")
}

func TestBuilderWhereKeepsOwnerScope(t *testing.T) {
	installOwnerExtractor(t)
	x := newTestUI(t, map[string]entity.EntityConfig{"logs": entity.EntityConfig{
		Fields: fields(schema.Field{Name: "user_id", Type: schema.String, Required: true}, schema.Field{Name: "note", Type: schema.String}),
		Scope:  &entity.ScopeConfig{OwnerField: "user_id"},
	}.WithTimestamps(false)}, map[string][]map[string]any{"logs": {
		{"id": "a1", "user_id": "alice", "note": "shared text"}, {"id": "b1", "user_id": "bob", "note": "shared text"},
	}})
	html := listHTML(t, x.ui.List("logs").Where("note", "shared text"), x.userCtx("/logs", "", "alice"))
	assertContains(t, html, "a1")
	assertNotContains(t, html, "b1")
}

func TestBadFilterWarnsAndStillLists(t *testing.T) {
	x := ordersUI(t)
	assertContains(t, listHTML(t, x.ui.List("orders"), x.ctx("/orders", "?filter=nope+%3D")), "alpha", "Filter not applied")
}

func TestDuplicateListKeyFailsSecondSlot(t *testing.T) {
	x := ordersUI(t)
	ctx := x.ctx("/page", "")
	assertContains(t, listHTML(t, x.ui.List("orders"), ctx), "alpha")
	assertContains(t, listHTML(t, x.ui.List("orders"), ctx), "Couldn&#39;t load this section")
	assertContains(t, listHTML(t, x.ui.List("orders").Key("due"), ctx), "alpha")
	assertContains(t, listHTML(t, x.ui.List("orders").Key("due"), ctx), "Couldn&#39;t load this section")
}

func TestExtensionListReplacesBody(t *testing.T) {
	ext := Extensions{Entities: map[string]Extension{"notes": {List: func(ListContext) (component.Component, error) { return staticComp("<p>app list body</p>"), nil }}}}
	x := newTestUIExt(t, map[string]entity.EntityConfig{"notes": {Fields: fields(schema.Field{Name: "title", Type: schema.String})}}, map[string][]map[string]any{"notes": {{"id": "n1", "title": "row"}}}, ext)
	assertContains(t, listHTML(t, x.ui.List("notes"), x.ctx("/notes", "")), AccessDeniedTitle.English())
	x2 := newTestUIExt(t, map[string]entity.EntityConfig{"notes": {Fields: fields(schema.Field{Name: "title", Type: schema.String}), Exposure: &entity.ExposureConfig{Public: true}}}, map[string][]map[string]any{"notes": {{"id": "n1", "title": "row"}}}, ext)
	assertContains(t, listHTML(t, x2.ui.List("notes"), x2.ctx("/notes", "")), "app list body")
}

func TestListSortAndColsStayInShownSet(t *testing.T) {
	cfg := ordersConfig()
	cfg.Fields = append(cfg.Fields, schema.Field{Name: "rank", Type: schema.Int}, schema.Field{Name: "meta", Type: schema.JSON})
	cfg.Display = &entity.DisplayConfig{Fields: map[string]entity.FieldDisplay{"rank": {Omit: true}}}
	rows := []map[string]any{
		{"id": "o1", "name": "alpha", "status": "open", "amount": "10", "memo": "m1", "rank": 1, "meta": `{"a":1}`},
		{"id": "o2", "name": "zeta", "status": "paid", "amount": "20", "memo": "m2", "rank": 2, "meta": `{"a":2}`},
	}
	x := newTestUI(t, map[string]entity.EntityConfig{"orders": cfg}, map[string][]map[string]any{"orders": rows})
	for name, q := range map[string]string{"unshown": "?sort=amount&dir=desc", "omitted": "?sort=rank&dir=desc", "json": "?sort=meta&dir=desc"} {
		html := listHTML(t, x.ui.List("orders").Columns("name", "status"), x.ctx("/orders", q))
		if ia, iz := strings.Index(html, ">alpha<"), strings.Index(html, ">zeta<"); ia < 0 || iz < 0 || ia > iz {
			t.Errorf("%s reordered rows", name)
		}
	}
	assertNotContains(t, listHTML(t, x.ui.List("orders").Columns("status", "amount").ColumnsMenu(), x.ctx("/orders", "?cols=status")), ">alpha<", ">Name<")
	cfg.Fields[0].Required = false
	cfg.Display.Fields["name"] = entity.FieldDisplay{Omit: true}
	y := newTestUI(t, map[string]entity.EntityConfig{"orders": cfg}, map[string][]map[string]any{"orders": rows})
	if m, err := y.ui.meta("orders"); err != nil || m.titleField() == "name" {
		t.Errorf("omitted name became titleField: %q %v", m.titleField(), err)
	}
}

func TestSweepListPageSizeCappedByMaxListLimit(t *testing.T) {
	cfg := ordersConfig()
	cfg.Pagination = &entity.PaginationConfig{MaxListLimit: 1}
	x := newTestUI(t, map[string]entity.EntityConfig{"orders": cfg}, map[string][]map[string]any{"orders": ordersRows()})
	if html := listHTML(t, x.ui.List("orders").PageSize(5), x.ctx("/orders", "")); strings.Contains(html, "alpha") == strings.Contains(html, "zeta") {
		t.Fatalf("MaxListLimit 1 failed:\n%s", html)
	}
}

func TestSweepListKeyRegistryDrains(t *testing.T) {
	x := ordersUI(t)
	for range 20 {
		_ = listHTML(t, x.ui.List("orders"), x.ctx("/orders", ""))
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		runtime.GC()
		listKeyRegMu.Lock()
		n := len(listKeyReg)
		listKeyRegMu.Unlock()
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d request entries still held", n)
		}
	}
}

func TestSweepListOneSizeOffersNoMenu(t *testing.T) {
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Pagination = &entity.PaginationConfig{MaxListLimit: 30}
	ents["invoices"] = inv
	rows := invoiceRows()
	rows["invoices"] = nil
	for i := 1; i <= 40; i++ {
		rows["invoices"] = append(rows["invoices"], map[string]any{"id": fmt.Sprintf("inv-%02d", i), "number": fmt.Sprintf("INV-%02d", i), "status": "draft", "customer_id": "cus-1"})
	}
	x := newTestUI(t, ents, rows, withAPI(map[string]string{"invoices": "/api/invoices"}))
	h := listHTML(t, x.ui.List("invoices"), x.userCtx("/invoices", "", "u1"))
	assertContains(t, h, "1–25 of 40")
	assertNotContains(t, h, "Rows per page")
}

func TestSweepListClearSearchDropsPage(t *testing.T) {
	x := ordersUI(t)
	assertContains(t, listHTML(t, x.ui.List("orders"), x.ctx("/orders", "?q=nomatch&page=2&other=1")), `href="/orders?other=1"`)
}

func TestSweepListResetHiddenUnderForeignParams(t *testing.T) {
	cfg := ordersConfig()
	cfg.Display = &entity.DisplayConfig{Facets: []string{"status"}}
	x := newTestUI(t, map[string]entity.EntityConfig{"orders": cfg}, map[string][]map[string]any{"orders": ordersRows()})
	reset := ">" + i18nui.FilterReset.Text(context.Background()) + "<"
	assertContains(t, listHTML(t, x.ui.List("orders"), x.ctx("/orders", "?f_status=open")), reset)
	assertNotContains(t, listHTML(t, x.ui.List("orders"), x.ctx("/orders", "?f_status=open&due_page=2")), reset)
}

func sweepOpenOnly(context.Context) (*filter.Predicate, error) {
	return &filter.Predicate{Field: "status", Op: filter.OpEq, Value: "open"}, nil
}

func TestSweepListURLHiddenViewShowsAll(t *testing.T) {
	ext := Extensions{Entities: map[string]Extension{"orders": {Views: map[string]ViewFunc{"open": {Filter: sweepOpenOnly, Show: func(context.Context) bool { return false }}}}}}
	cfg := ordersConfig()
	cfg.Display = &entity.DisplayConfig{Views: []entity.ListView{{Key: "open"}}}
	x := newTestUIExt(t, map[string]entity.EntityConfig{"orders": cfg}, map[string][]map[string]any{"orders": ordersRows()}, ext)
	assertContains(t, listHTML(t, x.ui.List("orders"), x.ctx("/orders", "?view=open")), "zeta")
}

func TestSweepListBuilderUnknownViewFailsSlot(t *testing.T) {
	x := ordersUI(t)
	html := listHTML(t, x.ui.List("orders").View("nope"), x.ctx("/orders", ""))
	assertContains(t, html, i18nui.EntitySlotFailedBody.Text(context.Background()))
	assertNotContains(t, html, "alpha")
}

func TestSweepListViewFilterIsNotElevated(t *testing.T) {
	ran, leaked := false, false
	var x *testUI
	ext := Extensions{Entities: map[string]Extension{"invoices": {Views: map[string]ViewFunc{"mine": {Filter: func(ctx context.Context) (*filter.Predicate, error) {
		ran = true
		if _, ok := x.ui.Count(ctx, "invoices", ""); ok {
			leaked = true
		}
		return nil, nil
	}}}}}}
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: "invoices:read"}}
	inv.Display.Views = []entity.ListView{{Key: "mine"}}
	ents["invoices"] = inv
	x = newTestUIExt(t, ents, invoiceRows(), ext, withAPI(map[string]string{"invoices": "/api/invoices"}))
	policy := access.NewRolePolicy()
	policy.Register("invoices:read")
	x.ui.List("invoices").Base("/invoices").RenderCtx(elevatedClerk(x, policy, "/invoices", "?view=mine"))
	if !ran || leaked {
		t.Fatalf("ran=%v leaked=%v", ran, leaked)
	}
}

func TestSweepListPurgeNeedsDeleteToDraw(t *testing.T) {
	x, policy := ownerNotesUI(t)
	grant(t, policy, "updater", "notes:update")
	html := listHTML(t, x.ui.List("notes").Deleted(), access.WithRoles(access.WithPolicy(x.userCtx("/notes", "?view=deleted", "u1"), policy), []string{"updater"}))
	assertContains(t, html, "_restore")
	assertNotContains(t, html, "_purge")
}

func TestSweepListTrashWriteNeedsRead(t *testing.T) {
	cfg := notesConfig()
	cfg.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: "notes:read", Update: "notes:update", Delete: "notes:delete"}}
	x := newTestUI(t, map[string]entity.EntityConfig{"notes": cfg},
		map[string][]map[string]any{"notes": {{"id": "n1", "name": "trashed", "status": "open", "deleted_at": "2026-01-01T00:00:00Z"}}},
		withAPI(map[string]string{"notes": "/api/notes"}), withSingleConn())
	policy := access.NewRolePolicy()
	policy.Register("notes:read", "notes:update", "notes:delete")
	grant(t, policy, "writer", "notes:update", "notes:delete")
	for _, op := range []string{"_restore", "_purge"} {
		if w := postDeletedWriteAs(x, "/api/notes/n1/"+op, "/notes?view=deleted", "u1", policy, "writer"); w.Code != http.StatusForbidden {
			t.Errorf("%s without read = %d, want 403", op, w.Code)
		}
	}
	assertNoteTrashedCount(t, x, "n1", 1)
}

func TestSweepListAnonymousGetsNoSaveForm(t *testing.T) {
	x, _ := savedUI(t)
	q := "?" + url.Values{"filter": {`status = "open"`}}.Encode()
	assertContains(t, listHTML(t, x.ui.List("orders").SavedViews(), x.userCtx("/orders", q, "u1")), "Save view")
	assertNotContains(t, listHTML(t, x.ui.List("orders").SavedViews(), x.ctx("/orders", q)), "Save view")
}

func TestSweepListAnonymousSaveRefused(t *testing.T) {
	x, store := savedUI(t)
	r := httptest.NewRequest(http.MethodPost, "/api/orders/_views", strings.NewReader(url.Values{"name": {"v"}, "back": {"/orders"}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	savedViewsMux(x).ServeHTTP(w, r)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), reasonViewSignIn.Code()) {
		t.Fatalf("anon save = %d %s", w.Code, w.Body)
	}
	if views, _ := store.List(x.userCtx("/orders", "", "u1"), "orders"); len(views) != 0 {
		t.Fatalf("anon save stored %v", views)
	}
}

func TestSweepListFilterRowsCapped(t *testing.T) {
	x := ordersUI(t)
	q := url.Values{}
	for range maxFilterRows {
		q.Add("rf", "name")
		q.Add("ro", "!=")
		q.Add("rv", "nobody")
	}
	q.Add("rf", "name")
	q.Add("ro", "=")
	q.Add("rv", "nobody")
	assertContains(t, listHTML(t, x.ui.List("orders"), x.ctx("/orders", "?"+q.Encode())), "alpha")
}

func TestSweepListDeletedViewHasNoBulkBar(t *testing.T) {
	x := deletedUI(t)
	assertNotContains(t, listHTML(t, x.ui.List("notes").Deleted().Bulk(), x.userCtx("/notes", "?view=deleted", "u1")), "/_bulk")
}

func TestSweepListForeignFacetPairNoWarning(t *testing.T) {
	x := ordersUI(t)
	assertNotContains(t, listHTML(t, x.ui.List("orders").QueryBox(), x.ctx("/orders", "?f_nofield=%ZZ")), "Filter not applied")
}

func TestSweepListBackPathRefusesControlBytes(t *testing.T) {
	for _, bad := range []string{"/notes\x01", "/notes\x7f", "/notes?\x1bx"} {
		if _, ok := scrubBackPath(bad); ok {
			t.Errorf("accepted %q", bad)
		}
	}
	if _, ok := scrubBackPath("/notes?view=deleted"); !ok {
		t.Fatal("refused valid path")
	}
}

// Deleted / Trash view & security tests.

func assertNoteTrashedCount(t *testing.T, x *testUI, id string, want int) {
	t.Helper()
	var n int
	if err := x.db.QueryRow(`SELECT COUNT(*) FROM notes WHERE id = ? AND deleted_at IS NOT NULL`, id).Scan(&n); err != nil || n != want {
		t.Fatalf("notes[%s] trashed count=%d err=%v, want %d", id, n, err, want)
	}
}

func TestDeletedViewListsTrashedRows(t *testing.T) {
	x := deletedUI(t)
	html := listHTML(t, x.ui.List("notes").Deleted(), x.userCtx("/notes", "?view=deleted", "u1"))
	assertContains(t, html, "dead one", ">Deleted<", "/api/notes/n2/_restore", "/api/notes/n2/_purge", "Delete permanently",
		`data-cui-confirm="It leaves the trash and cannot be restored."`,
		`data-cui-confirm-title="Delete this note permanently?"`,
		`data-cui-confirm-accept="Delete permanently"`, `data-cui-confirm-tone="danger"`)
	assertNotContains(t, html, "live one", `href="/notes/n2"`, "/notes/create")
}

func TestDeletedViewFiltersWithinTrash(t *testing.T) {
	x := deletedUI(t)
	html := listHTML(t, x.ui.List("notes").Deleted(), x.userCtx("/notes", "?view=deleted&filter=status+%3D+%22open%22", "u1"))
	assertNotContains(t, html, "dead one")
	assertContains(t, html, "No deleted notes yet")
}

func TestDeletedViewNeedsSoftDelete(t *testing.T) {
	x := ordersUI(t, withAPI(map[string]string{"orders": "/api/orders"}))
	html := listHTML(t, x.ui.List("orders").Deleted(), x.ctx("/orders", "?view=deleted"))
	assertNotContains(t, html, ">Deleted<")
	assertContains(t, html, "alpha")
}

func TestDeletedOffByDefault(t *testing.T) {
	x := deletedUI(t)
	html := listHTML(t, x.ui.List("notes"), x.ctx("/notes", "?view=deleted"))
	assertNotContains(t, html, ">Deleted<")
	assertContains(t, html, "live one")
}

func TestRestorePlainPostRestoresAndRedirects(t *testing.T) {
	x := deletedUI(t)
	installOwnerExtractor(t)
	w := postDeletedWrite(t, x, "/api/notes/n2/_restore", "/notes?view=deleted")
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/notes?view=deleted" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("restore = %d loc=%q cc=%q", w.Code, w.Header().Get("Location"), w.Header().Get("Cache-Control"))
	}
	assertContains(t, listHTML(t, x.ui.List("notes").Deleted(), x.userCtx("/notes", "", "u1")), "dead one")
}

func TestPurgePlainPostDeletesAndRedirects(t *testing.T) {
	x := deletedUI(t)
	installOwnerExtractor(t)
	if w := postDeletedWrite(t, x, "/api/notes/n2/_purge", "/notes?view=deleted"); w.Code != http.StatusSeeOther {
		t.Fatalf("purge = %d", w.Code)
	}
	for _, q := range []string{"", "?view=deleted"} {
		assertNotContains(t, listHTML(t, x.ui.List("notes").Deleted(), x.userCtx("/notes", q, "u1")), "dead one")
	}
}

func TestPurgeLiveRowRefused(t *testing.T) {
	x := deletedUI(t)
	installOwnerExtractor(t)
	if w := postDeletedWrite(t, x, "/api/notes/n1/_purge", "/notes?view=deleted"); w.Code != http.StatusConflict {
		t.Fatalf("purge live = %d, want 409", w.Code)
	}
	assertContains(t, listHTML(t, x.ui.List("notes"), x.ctx("/notes", "")), "live one")
}

func TestTrashWriteRefusesAbsoluteBack(t *testing.T) {
	x := deletedUI(t)
	installOwnerExtractor(t)
	for _, back := range []string{"https://evil.example/notes", "//evil.example/notes", "notes/relative", `/\evil.example/notes`, "/%2Fevil.example/notes"} {
		if w := postDeletedWrite(t, x, "/api/notes/n2/_restore", back); w.Code != http.StatusBadRequest {
			t.Errorf("back=%q -> %d, want 400", back, w.Code)
		}
	}
	assertContains(t, listHTML(t, x.ui.List("notes").Deleted(), x.userCtx("/notes", "?view=deleted", "u1")), "dead one")
}

func TestTrashWriteJSONAnswersStatus(t *testing.T) {
	x := deletedUI(t)
	installOwnerExtractor(t)
	r := withUserRequest(httptest.NewRequest(http.MethodPost, "/api/notes/n2/_restore", strings.NewReader(`{}`)), "u1")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	deletedWriteMux(x).ServeHTTP(w, r)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ok":true`) || !strings.Contains(w.Header().Get("X-Gofastr-Toast"), "Note restored") {
		t.Fatalf("JSON restore = %d %s toast=%q", w.Code, w.Body, w.Header().Get("X-Gofastr-Toast"))
	}
}

func TestTrashWriteAnswersTheHooksStatus(t *testing.T) {
	installOwnerExtractor(t)
	for want, refusal := range map[int]error{http.StatusBadRequest: errors.New("closed period"), http.StatusConflict: handler.Errorf(http.StatusConflict, "closed period")} {
		x := deletedUI(t)
		ch, err := x.host.Crud(mustEntity(t, x, "notes"))
		if err != nil {
			t.Fatal(err)
		}
		ch.Hooks = hook.NewHookRegistry()
		for _, ht := range []hook.HookType{hook.BeforeUpdate, hook.BeforeDelete} {
			ch.Hooks.RegisterHook(ht, func(context.Context, any) error { return refusal })
		}
		for _, op := range []string{"_restore", "_purge"} {
			if w := postDeletedWrite(t, x, "/api/notes/n2/"+op, "/notes?view=deleted"); w.Code != want {
				t.Errorf("%s = %d, want %d", op, w.Code, want)
			}
		}
	}
}

func TestTrashWriteToastsOnce(t *testing.T) {
	x := deletedUI(t)
	page := listHTML(t, x.ui.List("notes").Deleted(), x.userCtx("/notes", "?view=deleted", "u1"))
	for _, path := range []string{"/api/notes/n2/_restore", "/api/notes/n2/_purge"} {
		tag := regexp.MustCompile(`<form[^>]*data-cui-rpc="` + regexp.QuoteMeta(path) + `"[^>]*>`).FindString(page)
		if tag == "" || strings.Contains(tag, "data-cui-rpc-success-toast") {
			t.Errorf("%s bad form tag: %q", path, tag)
		}
	}
	undo := undoOf(t, notesRecord(x, x.userCtx("/notes/n1", "", "u1"), func(b *RecordBuilder) { b.Undo() }))
	if undo == nil || undo.Attrs["data-cui-rpc-success-toast"] != "" {
		t.Fatalf("Undo toast mismatch: %+v", undo)
	}
}

func assertCrossSitePurgeRefused(t *testing.T, ct, body string) {
	t.Helper()
	x := deletedUI(t)
	installOwnerExtractor(t)
	r := withUserRequest(httptest.NewRequest(http.MethodPost, "/api/notes/n2/_purge", strings.NewReader(body)), "u1")
	r.Header.Set("Content-Type", ct)
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	w := httptest.NewRecorder()
	deletedWriteMux(x).ServeHTTP(w, r)
	if w.Code != http.StatusForbidden || strings.TrimSpace(w.Body.String()) != `{"code":403,"error":"forbidden","reason":"forbidden","success":false}` {
		t.Fatalf("cross-site purge = %d %s", w.Code, w.Body)
	}
	assertContains(t, listHTML(t, x.ui.List("notes").Deleted(), x.userCtx("/notes", "?view=deleted", "u1")), "dead one")
}

func TestTrashWriteCrossSiteRefused(t *testing.T) {
	assertCrossSitePurgeRefused(t, "application/x-www-form-urlencoded", url.Values{"back": {"/notes?view=deleted"}}.Encode())
}

func TestTrashWriteCrossSiteJSONRefused(t *testing.T) {
	assertCrossSitePurgeRefused(t, "application/json", `{"back":"/notes?view=deleted"}`)
}

func TestTrashWriteUnknownEntityNotFound(t *testing.T) {
	x := deletedUI(t)
	installOwnerExtractor(t)
	_ = postDeletedWrite(t, x, "/api/notes/n2/_restore", "/notes?view=deleted")
	y := ordersUI(t, withAPI(map[string]string{"orders": "/api/orders"}))
	r := withUserRequest(httptest.NewRequest(http.MethodPost, "/api/orders/o1/_restore", strings.NewReader(url.Values{"back": {"/orders"}}.Encode())), "u1")
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	m := http.NewServeMux()
	m.Handle("POST /api/orders/{id}/_restore", y.ui.RestoreHandler("orders"))
	m.ServeHTTP(w, r)
	if w.Code != http.StatusNotFound {
		t.Fatalf("hard-delete restore = %d, want 404", w.Code)
	}
}

func TestTrashWriteBodyCapped(t *testing.T) {
	x := deletedUI(t)
	installOwnerExtractor(t)
	if w := postDeletedWrite(t, x, "/api/notes/n2/_restore", "/notes?x="+strings.Repeat("a", 64<<10)); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body = %d, want 413", w.Code)
	}
	assertContains(t, listHTML(t, x.ui.List("notes").Deleted(), x.userCtx("/notes", "?view=deleted", "u1")), "dead one")
}

func TestDeletedListHidesOtherOwnersTrash(t *testing.T) {
	x, policy := ownerNotesUI(t)
	html := listHTML(t, x.ui.List("notes").Deleted(), access.WithRoles(access.WithPolicy(x.userCtx("/notes", "?view=deleted", "u2"), policy), []string{"editor"}))
	assertContains(t, html, "u2 trashed")
	assertNotContains(t, html, "u1 trashed")
}

func TestRestoreOtherOwnersRowRefused(t *testing.T) {
	x, policy := ownerNotesUI(t)
	if w := postDeletedWriteAs(x, "/api/notes/u1-dead/_restore", "/notes?view=deleted", "u2", policy, "editor"); w.Code != http.StatusNotFound {
		t.Fatalf("SECURITY: u2 restore u1 = %d", w.Code)
	}
	assertContains(t, listHTML(t, x.ui.List("notes").Deleted(), access.WithRoles(access.WithPolicy(x.userCtx("/notes", "?view=deleted", "u1"), policy), []string{"editor"})), "u1 trashed")
}

func TestPurgeOtherOwnersRowRefused(t *testing.T) {
	x, policy := ownerNotesUI(t)
	if w := postDeletedWriteAs(x, "/api/notes/u1-dead/_purge", "/notes?view=deleted", "u2", policy, "editor"); w.Code != http.StatusNotFound {
		t.Fatalf("SECURITY: u2 purge u1 = %d", w.Code)
	}
	assertNoteTrashedCount(t, x, "u1-dead", 1)
}

func TestRestoreNeedsUpdatePermission(t *testing.T) {
	x, policy := ownerNotesUI(t)
	grant(t, policy, "deleter", "notes:delete")
	ctx := access.WithRoles(access.WithPolicy(x.userCtx("/notes", "?view=deleted", "u1"), policy), []string{"deleter"})
	assertNotContains(t, listHTML(t, x.ui.List("notes").Deleted(), ctx), "_restore")
	if w := postDeletedWriteAs(x, "/api/notes/u1-dead/_restore", "/notes?view=deleted", "u1", policy, "deleter"); w.Code != http.StatusForbidden {
		t.Fatalf("restore without update = %d", w.Code)
	}
	assertContains(t, listHTML(t, x.ui.List("notes").Deleted(), access.WithRoles(access.WithPolicy(x.userCtx("/notes", "?view=deleted", "u1"), policy), []string{"deleter"})), "u1 trashed")
}

func TestPurgeNeedsDeletePermission(t *testing.T) {
	x, policy := ownerNotesUI(t)
	grant(t, policy, "updater", "notes:update")
	if w := postDeletedWriteAs(x, "/api/notes/u1-dead/_purge", "/notes?view=deleted", "u1", policy, "updater"); w.Code != http.StatusForbidden {
		t.Fatalf("purge without delete = %d", w.Code)
	}
	assertNoteTrashedCount(t, x, "u1-dead", 1)
}

func TestPurgeLiveRowAnswers409AndKeepsRow(t *testing.T) {
	x, policy := ownerNotesUI(t)
	if _, err := x.db.Exec(`INSERT INTO notes (id, user_id, name, status, deleted_at) VALUES ('u1-live', 'u1', 'u1 live', 'open', NULL)`); err != nil {
		t.Fatal(err)
	}
	if w := postDeletedWriteAs(x, "/api/notes/u1-live/_purge", "/notes?view=deleted", "u1", policy, "editor"); w.Code != http.StatusConflict {
		t.Fatalf("purge live = %d, want 409", w.Code)
	}
	var n int
	if err := x.db.QueryRow(`SELECT COUNT(*) FROM notes WHERE id = 'u1-live'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("SECURITY: live row count=%d err=%v", n, err)
	}
}

func TestTrashWritesHonorBeforeListScope(t *testing.T) {
	for _, op := range []string{"_restore", "_purge"} {
		x := deletedUI(t)
		ch, err := x.host.Crud(mustEntity(t, x, "notes"))
		if err != nil {
			t.Fatal(err)
		}
		ch.Hooks = hook.NewHookRegistry()
		ch.Hooks.RegisterHook(hook.BeforeList, func(_ context.Context, data any) error {
			data.(*hook.ListPayload).AddWhere("status = $1", "open")
			return nil
		})
		assertNotContains(t, listHTML(t, x.ui.List("notes").Deleted(), x.userCtx("/notes", "?view=deleted", "u1")), "dead one")
		if w := postDeletedWrite(t, x, "/api/notes/n2/"+op, "/notes?view=deleted"); w.Code != http.StatusNotFound {
			t.Errorf("SECURITY: %s hidden = %d, want 404", op, w.Code)
		}
		assertNoteTrashedCount(t, x, "n2", 1)
	}
}

func TestAnonymousCannotReadOrWriteTrash(t *testing.T) {
	x := deletedUI(t)
	assertNotContains(t, listHTML(t, x.ui.List("notes").Deleted().TabCounts(), x.ctx("/notes", "?view=deleted")), "dead one", ">Deleted<")
	assertContains(t, listHTML(t, x.ui.List("notes").Deleted().TabCounts(), x.userCtx("/notes", "?view=deleted", "u1")), "dead one")
	for _, op := range []string{"_restore", "_purge"} {
		y := deletedUI(t)
		r := httptest.NewRequest(http.MethodPost, "/api/notes/n2/"+op, strings.NewReader(`{}`))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		deletedWriteMux(y).ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("anon %s = %d, want 401", op, w.Code)
		}
		assertNoteTrashedCount(t, y, "n2", 1)
	}
}
