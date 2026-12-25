package entityui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

// --- Shared Related, Picker, Search & Reachability Helpers ---

var relOpen = regexp.MustCompile(`<a aria-label="Open Customer" [^>]*href="(/rec/customers/[^"]*)"`)

func pickPost(t *testing.T, x *testUI, field, body string, mut func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/invoices/_pick?field="+field, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(x.userCtx("/api/invoices/_pick?field="+field, "", "u1"))
	if mut != nil {
		mut(req)
	}
	rec := httptest.NewRecorder()
	x.ui.PickerHandler("invoices").ServeHTTP(rec, req)
	return rec
}

func pickAs(t *testing.T, x *testUI, ctx context.Context) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/invoices/_pick?field=customer_id", strings.NewReader(`{"q":""}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	x.ui.PickerHandler("invoices").ServeHTTP(rec, req.WithContext(ctx))
	return rec
}

func manyCustomers(n int) map[string][]map[string]any {
	rows := invoiceRows()
	for i := range n {
		rows["customers"] = append(rows["customers"], map[string]any{"id": fmt.Sprintf("cus-%03d", i+100), "name": fmt.Sprintf("Customer %03d", i)})
	}
	return rows
}

func searchableInvoices() map[string]entity.EntityConfig {
	ents := invoiceEntities()
	c := ents["customers"]
	c.SearchFields = []string{"name"}
	ents["customers"] = c
	return ents
}

func postsWithGatedAuthor(t *testing.T, locked bool) *testUI {
	t.Helper()
	posts := entity.EntityConfig{
		Fields:   fields(schema.Field{Name: "title", Type: schema.String}, schema.Field{Name: "author_id", Type: schema.Relation, To: "users"}),
		Exposure: &entity.ExposureConfig{Public: true},
	}
	if locked {
		posts.Display = &entity.DisplayConfig{Fields: map[string]entity.FieldDisplay{"author_id": {Locked: true}}}
	}
	return newTestUI(t,
		map[string]entity.EntityConfig{"users": {Fields: fields(schema.Field{Name: "name", Type: schema.String})}, "posts": posts},
		map[string][]map[string]any{"users": {{"id": "usr-9q", "name": "Jane Author"}}, "posts": {{"id": "p1", "title": "Hello", "author_id": "usr-9q"}}},
		withAPI(map[string]string{"posts": "/api/posts", "users": "/api/users"}),
	)
}

func relatedTab(x *testUI, name, id, related string) string {
	return string(x.ui.Record(name, id).Base("/rec/" + name).Related(related).
		RenderCtx(x.userCtx("/rec/"+name+"/"+id, "?tab=related", "u1")))
}

type relatedMetadataFailureHost struct{ Host }

func (host relatedMetadataFailureHost) Crud(ent *entity.Entity) (*crud.CrudHandler, error) {
	if ent.GetName() == "payments" {
		return nil, errors.New("related metadata unavailable")
	}
	return host.Host.Crud(ent)
}

func customersCRUDOff(t *testing.T) *testUI {
	t.Helper()
	ents := invoiceEntities()
	c := ents["customers"]
	off := false
	c.Exposure = &entity.ExposureConfig{CRUD: &off}
	ents["customers"] = c
	return newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
}

func invoicesOnlyToken(x *testUI) context.Context {
	return access.WithHeldScopes(x.userCtx("/api/invoices/_pick", "", "u1"), []string{"invoices:read", "invoices:write"})
}

func readGated(t *testing.T) (*testUI, context.Context) {
	t.Helper()
	ents := invoiceEntities()
	for name, perm := range map[string]string{"invoices": "invoices:read", "customers": "customers:read"} {
		e := ents[name]
		e.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: perm}}
		ents[name] = e
	}
	x := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices", "customers": "/api/customers"}))
	policy := access.NewRolePolicy()
	grant(t, policy, "reader", "invoices:read", "customers:read")
	return x, bulkCtx("u1", policy, "reader")
}

func denyRow(perm access.Permission, id string) access.Decider {
	return func(_ context.Context, _ []string, p access.Permission, r access.Ref) access.Decision {
		if p == perm && r.ID == id {
			return access.DecisionDeny
		}
		return access.DecisionAbstain
	}
}

// --- Related Sections ---

func TestRelatedAtEmptyBaseDrawsNoLinks(t *testing.T) {
	rows := invoiceRows()
	rows["payments"] = []map[string]any{{"id": "pay-1", "invoice_id": "inv-1", "amount": "40.00"}}
	x := newTestUI(t, invoiceEntities(), rows, withAPI(map[string]string{"invoices": "/api/invoices", "payments": "/api/payments", "customers": "/api/customers"}))
	body := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").RelatedAt("payments", "").RenderCtx(x.userCtx("/rec/invoices/inv-1", "?tab=related", "u1")))
	if !strings.Contains(body, `id="eui-related-payments"`) || !strings.Contains(body, "40.00") {
		t.Fatal("payments section missing")
	}
	section := body[strings.Index(body, `id="eui-related-payments"`):]
	for _, bad := range []string{"/pay-1", "/create", "fui-menu", "fui-copy"} {
		if strings.Contains(section, bad) {
			t.Errorf("no-link section drew %q", bad)
		}
	}
	if strings.Count(section, "<th ") != 1 {
		t.Errorf("want 1 header cell")
	}
}

func TestRelatedAtBaseOverridesDerived(t *testing.T) {
	x := newInvoiceUI(t)
	body := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").RelatedAt("payments", "/money/payments").RenderCtx(x.userCtx("/rec/invoices/inv-1", "?tab=related", "u1")))
	if !strings.Contains(body, `href="/money/payments/create?prefill_invoice_id=inv-1"`) || strings.Contains(body, "/rec/payments") {
		t.Fatal("RelatedAt base override failed")
	}
}

func TestRelatedNamesEachEntityOnce(t *testing.T) {
	for name, build := range map[string]func(*RecordBuilder) *RecordBuilder{
		"Related then RelatedAt": func(b *RecordBuilder) *RecordBuilder {
			return b.Related("payments").RelatedAt("payments", "/money/payments")
		},
		"RelatedAt then Related": func(b *RecordBuilder) *RecordBuilder {
			return b.RelatedAt("payments", "/money/payments").Related("payments", "payments")
		},
	} {
		x := newInvoiceUI(t)
		body := string(build(x.ui.Record("invoices", "inv-1").Base("/rec/invoices")).RenderCtx(x.userCtx("/rec/invoices/inv-1", "?tab=related", "u1")))
		if strings.Count(body, `id="eui-related-payments"`) != 1 || !strings.Contains(body, "/money/payments/create") || strings.Contains(body, "/rec/payments") {
			t.Errorf("%s failed", name)
		}
	}
}

func TestRelatedListsKeepOneH1(t *testing.T) {
	if n := strings.Count(relatedTab(newInvoiceUI(t), "invoices", "inv-1", "payments"), "<h1"); n != 1 {
		t.Fatalf("got %d <h1>, want 1", n)
	}
}

func checkRelatedRefusedMode(t *testing.T, mode string) {
	t.Helper()
	ents := invoiceEntities()
	pay := ents["payments"]
	switch mode {
	case "read grant":
		pay.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: "payments:read"}}
	case "crud off":
		off := false
		pay.Exposure = &entity.ExposureConfig{CRUD: &off}
	}
	ents["payments"] = pay
	rows := invoiceRows()
	rows["payments"] = []map[string]any{{"id": "pay-secret", "invoice_id": "inv-1", "amount": "913.27"}}
	x := newTestUI(t, ents, rows)
	ctx := x.userCtx("/rec/invoices/inv-1", "?tab=related", "u1")
	if mode == "token" {
		ctx = access.WithHeldScopes(ctx, []string{"invoices:read"})
	} else if mode == "read grant" {
		ctx = access.WithRoles(access.WithPolicy(ctx, access.NewRolePolicy()), []string{"reader"})
	}
	rec := x.ui.Record("invoices", "inv-1").Base("/rec/invoices").Related("payments")
	body := string(rec.RenderCtx(ctx))
	if !strings.Contains(body, "INV-1") {
		t.Fatal("parent record missing")
	}
	for _, bad := range []string{"?tab=related", "eui-related-payments", "913.27", render.Escape(i18nui.EntitySlotFailed.English()), i18nui.EntitySlotFailedBody.English()} {
		if strings.Contains(body, bad) {
			t.Errorf("disclosed %q", bad)
		}
	}
	m, err := x.ui.meta("invoices")
	if err != nil {
		t.Fatal(err)
	}
	if count := rec.relatedCount(ctx, m, "/rec/invoices"); count != "" {
		t.Errorf("count = %q", count)
	}
}

func TestRelatedRefusedSectionsAreOmitted(t *testing.T) {
	for _, mode := range []string{"token", "read grant", "crud off"} {
		t.Run(mode, func(t *testing.T) { checkRelatedRefusedMode(t, mode) })
	}
}

func TestRelatedMixedAccessKeepsReadableSections(t *testing.T) {
	ents := invoiceEntities()
	adj := ents["payments"]
	adj.Table = "adjustments"
	ents["adjustments"] = adj
	rows := invoiceRows()
	rows["payments"] = []map[string]any{{"id": "pay-secret", "invoice_id": "inv-1", "amount": "913.27"}}
	rows["adjustments"] = []map[string]any{{"id": "adj-1", "invoice_id": "inv-1", "amount": "77.25"}}
	x := newTestUI(t, ents, rows)
	ctx := access.WithHeldScopes(x.userCtx("/rec/invoices/inv-1", "?tab=related", "u1"), []string{"invoices:read", "adjustments:read"})
	rec := x.ui.Record("invoices", "inv-1").Base("/rec/invoices").Related("payments", "adjustments")
	body := string(rec.RenderCtx(ctx))
	if !strings.Contains(body, "?tab=related") || !strings.Contains(body, `id="eui-related-adjustments"`) || !strings.Contains(body, "77.25") ||
		strings.Contains(body, "eui-related-payments") || strings.Contains(body, "913.27") || strings.Contains(body, render.Escape(i18nui.EntitySlotFailed.English())) {
		t.Fatal("mixed related section wrong")
	}
	m, err := x.ui.meta("invoices")
	if err != nil || rec.relatedCount(ctx, m, "/rec/invoices") != "1" {
		t.Errorf("count != 1 (%v)", err)
	}
}

func checkRelatedResolutionFailure(t *testing.T, name string) {
	t.Helper()
	x := newInvoiceUI(t)
	if name == "payments" {
		x.ui.host = relatedMetadataFailureHost{Host: x.ui.host}
	}
	rec := x.ui.Record("invoices", "inv-1").Base("/rec/invoices").Related(name)
	ctx := x.userCtx("/rec/invoices/inv-1", "?tab=related", "u1")
	m, err := x.ui.meta("invoices")
	if err != nil {
		t.Fatal(err)
	}
	tabbed, active, err := rec.tabbedBody(ctx, m, nil, nil, nil, "/rec/invoices")
	if err != nil || active != "related" || !strings.Contains(string(tabbed), "?tab=related") {
		t.Fatalf("active=%q err=%v", active, err)
	}
	wantA, wantB := render.Escape(i18nui.EntitySlotFailed.English()), i18nui.EntitySlotFailedBody.English()
	for _, body := range []string{string(rec.RenderCtx(ctx)), string(tabbed)} {
		if !strings.Contains(body, wantA) || !strings.Contains(body, wantB) {
			t.Error("resolution failure lost slot message")
		}
	}
}

func TestRelatedResolutionFailuresRemainVisible(t *testing.T) {
	for _, name := range []string{"missing", "customers", "payments"} {
		t.Run(name, func(t *testing.T) { checkRelatedResolutionFailure(t, name) })
	}
}

func TestRelatedPinsTheBelongsToKey(t *testing.T) {
	ents := invoiceEntities()
	cus := ents["customers"]
	cus.Fields = append(cus.Fields, schema.Field{Name: "latest_id", Type: schema.Relation, To: "invoices"})
	cus.Relations = []entity.Relation{entity.HasMany("invoices", "invoices", "customer_id")}
	ents["customers"] = cus
	x := newTestUI(t, ents, nil)
	insertRow(t, x.db, "customers", map[string]any{"id": "cus-1", "name": "Acme"})
	insertRow(t, x.db, "customers", map[string]any{"id": "cus-2", "name": "Globex"})
	insertRow(t, x.db, "invoices", map[string]any{"id": "inv-1", "number": "INV-1", "status": "draft", "customer_id": "cus-1"})
	if _, err := x.db.Exec("UPDATE customers SET latest_id = 'inv-1' WHERE id = 'cus-1'"); err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(relatedTab(x, "invoices", "inv-1", "customers"), `id="eui-related-customers"`)
	if !ok || !strings.Contains(section, "Acme") || strings.Contains(section, "Globex") {
		t.Fatal("BelongsTo pin failed")
	}
}

func TestRelatedPinsTheKeyAListCanFilterOn(t *testing.T) {
	ents := invoiceEntities()
	pay := ents["payments"]
	pay.Fields[0].NoQuery = true
	pay.Fields = append(pay.Fields, schema.Field{Name: "refund_invoice_id", Type: schema.Relation, To: "invoices"})
	ents["payments"] = pay
	rows := invoiceRows()
	rows["payments"] = []map[string]any{{"id": "pay-1", "invoice_id": "inv-1", "amount": "913.27"}, {"id": "pay-2", "refund_invoice_id": "inv-1", "amount": "77.25"}}
	x := newTestUI(t, ents, rows, withAPI(map[string]string{"payments": "/api/payments"}))
	_, section, ok := strings.Cut(relatedTab(x, "invoices", "inv-1", "payments"), `id="eui-related-payments"`)
	if !ok || !strings.Contains(section, "77.25") || strings.Contains(section, "913.27") || !strings.Contains(section, "?prefill_refund_invoice_id=inv-1") {
		t.Fatal("filterable FK pin failed")
	}
}

func TestRelatedThroughHasManyFailsOnlyItsSection(t *testing.T) {
	ents := invoiceEntities()
	cus := ents["customers"]
	cus.Relations = []entity.Relation{entity.HasMany("invoices", "invoices", "customer_id")}
	ents["customers"] = cus
	body := relatedTab(newTestUI(t, ents, invoiceRows()), "invoices", "inv-1", "customers")
	if !strings.Contains(body, "INV-1") || !strings.Contains(body, i18nui.EntitySlotFailedBody.English()) {
		t.Error("has_many failure broke record")
	}
}

func TestRelatedChildrenThroughSelfHasMany(t *testing.T) {
	x := newTestUI(t, map[string]entity.EntityConfig{"folders": entity.EntityConfig{
		Table: "folders", Fields: []schema.Field{{Name: "name", Type: schema.String}, {Name: "parent", Type: schema.String}},
		Relations: []entity.Relation{entity.HasMany("children", "folders", "parent")},
	}.WithTimestamps(false)}, map[string][]map[string]any{
		"folders": {{"id": "f1", "name": "Top"}, {"id": "f2", "name": "Inner", "parent": "f1"}, {"id": "f3", "name": "Elsewhere"}},
	})
	_, section, ok := strings.Cut(relatedTab(x, "folders", "f1", "folders"), `id="eui-related-folders"`)
	if !ok || !strings.Contains(section, "Inner") || strings.Contains(section, "Elsewhere") {
		t.Error("self has_many children failed")
	}
}

// --- Picker, RelOpen, Relation Gate & Search ---

func TestRecordRelationIsAPicker(t *testing.T) {
	body := renderRecord(t, newInvoiceUI(t), "inv-1", nil)
	for _, want := range []string{`data-hui-combobox-pick=""`, `name="customer_id" type="hidden" value="cus-1"`, `value="Acme"`, `data-cui-rpc="/api/invoices/_pick?field=customer_id"`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(body, `<select id="eui-f-customer_id"`) {
		t.Error("still a select")
	}
}

func TestPickerHandlerSearches(t *testing.T) {
	x := newTestUI(t, searchableInvoices(), manyCustomers(3), withAPI(map[string]string{"invoices": "/api/invoices", "customers": "/api/customers"}))
	rec := pickPost(t, x, "customer_id", `{"q":"acm"}`, nil)
	h := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(h, `data-value="cus-1"`) || !strings.Contains(h, `data-label="Acme"`) ||
		strings.Contains(h, "Customer 000") || !strings.Contains(h, `id="eui-f-customer_id-listbox-opt-0"`) || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("picker search failed: %d %s", rec.Code, h)
	}
}

func TestPickerHandlerSaysWhenCutOff(t *testing.T) {
	x := newTestUI(t, searchableInvoices(), manyCustomers(pickerRows+5), withAPI(map[string]string{"invoices": "/api/invoices", "customers": "/api/customers"}))
	h := pickPost(t, x, "customer_id", `{"q":""}`, nil).Body.String()
	if strings.Count(h, `role="option"`) != pickerRows+1 || !strings.Contains(h, `aria-disabled="true"`) || !strings.Contains(h, "Type to find others") {
		t.Error("cut-off note missing")
	}
	if strings.Contains(pickPost(t, x, "customer_id", `{"q":"Customer 00"}`, nil).Body.String(), "Type to find others") {
		t.Error("short answer has cut-off note")
	}
}

func TestPickerHandlerMatchesTitlesWithoutSearchFields(t *testing.T) {
	x := newTestUI(t, invoiceEntities(), manyCustomers(3), withAPI(map[string]string{"invoices": "/api/invoices", "customers": "/api/customers"}))
	if h := pickPost(t, x, "customer_id", `{"q":"customer 001"}`, nil).Body.String(); !strings.Contains(h, `data-label="Customer 001"`) || strings.Contains(h, "Acme") {
		t.Errorf("title fallback failed:\n%s", h)
	}
}

func TestPickerHandlerRefusals(t *testing.T) {
	x := newInvoiceUI(t)
	for name, c := range map[string]struct {
		field, body string
		mut         func(*http.Request)
		want        int
	}{
		"get":          {"customer_id", `{}`, func(r *http.Request) { r.Method = http.MethodGet }, http.StatusMethodNotAllowed},
		"cross-site":   {"customer_id", `{}`, func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }, http.StatusForbidden},
		"not relation": {"number", `{}`, nil, http.StatusNotFound},
		"unknown":      {"nope", `{}`, nil, http.StatusNotFound},
		"too big":      {"customer_id", `{"q":"` + strings.Repeat("a", 8<<10) + `"}`, nil, http.StatusRequestEntityTooLarge},
		"bad json":     {"customer_id", `{`, nil, http.StatusBadRequest},
	} {
		if got := pickPost(t, x, c.field, c.body, c.mut).Code; got != c.want {
			t.Errorf("%s: got %d, want %d", name, got, c.want)
		}
	}
}

func postAnonPick(x *testUI, ent, field string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/"+ent+"/_pick?field="+field, strings.NewReader(`{"q":""}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	x.ui.PickerHandler(ent).ServeHTTP(rec, req.WithContext(x.ctx("/api/"+ent+"/_pick?field="+field, "")))
	return rec
}

func TestPickerHandlerReadGates(t *testing.T) {
	if rec := postAnonPick(postsWithGatedAuthor(t, false), "posts", "author_id"); rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "Jane") {
		t.Fatalf("SECURITY: gated relation = %d", rec.Code)
	}
	if rec := postAnonPick(newInvoiceUI(t), "invoices", "customer_id"); rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), "Acme") {
		t.Fatalf("SECURITY: anon picker = %d", rec.Code)
	}
}

func TestPickerHandlerHostGate(t *testing.T) {
	x := newTestUI(t,
		map[string]entity.EntityConfig{
			"users": {Fields: fields(schema.Field{Name: "name", Type: schema.String}), Exposure: &entity.ExposureConfig{Public: true}},
			"posts": {Fields: fields(schema.Field{Name: "title", Type: schema.String}, schema.Field{Name: "author_id", Type: schema.Relation, To: "users"})},
		},
		map[string][]map[string]any{"users": {{"id": "usr-1", "name": "Jane Author"}}},
		withAPI(map[string]string{"posts": "/api/posts", "users": "/api/users"}))
	if rec := postAnonPick(x, "posts", "author_id"); rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), "Jane") {
		t.Fatalf("SECURITY: refused host = %d", rec.Code)
	}
}

func TestRecordRefusedRelationIsMuted(t *testing.T) {
	for _, locked := range []bool{false, true} {
		x := postsWithGatedAuthor(t, locked)
		h := string(x.ui.Record("posts", "p1").RenderCtx(x.ctx("/posts/p1", "")))
		if strings.Contains(h, "Jane Author") || strings.Contains(h, ">usr-9q<") {
			t.Fatalf("locked=%v leaked label", locked)
		}
		if !locked && (!strings.Contains(h, `name="author_id" type="hidden" value="usr-9q"`) || !strings.Contains(h, `value="—"`)) {
			t.Fatal("picker lost hidden id or muted label")
		}
	}
}

func TestRelationPickerOpensRecord(t *testing.T) {
	x := newInvoiceUI(t)
	x.ui = x.ui.WithRecordPath(recPath)
	body := renderRecord(t, x, "inv-1", nil)
	if m := relOpen.FindStringSubmatch(body); m == nil || m[1] != "/rec/customers/cus-1" || !strings.Contains(body, `class="fui-picker"`) {
		t.Fatal("open link missing")
	}
}

func TestRelationOpenNeedsPathAndValue(t *testing.T) {
	x := newInvoiceUI(t)
	if strings.Contains(renderRecord(t, x, "inv-1", nil), "/customers/cus-1") {
		t.Fatal("open link drawn without RecordPath")
	}
	x.ui = x.ui.WithRecordPath(recPath)
	if relOpen.MatchString(string(x.ui.Create("invoices").Base("/rec/invoices").RenderCtx(x.userCtx("/rec/invoices/new", "", "u1")))) {
		t.Fatal("open link drawn on create")
	}
}

func TestRelationOpenDeniedRow(t *testing.T) {
	ents := invoiceEntities()
	cus := ents["customers"]
	cus.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: "customers:read"}}
	ents["customers"] = cus
	x := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices", "customers": "/api/customers"}))
	x.ui = x.ui.WithRecordPath(recPath)
	policy := access.NewRolePolicy()
	grant(t, policy, "reader", "customers:read")
	reader := access.WithRoles(access.WithPolicy(x.userCtx("/rec/invoices/inv-1", "", "u1"), policy), []string{"reader"})
	b := x.ui.Record("invoices", "inv-1").Base("/rec/invoices")
	if !relOpen.MatchString(string(b.RenderCtx(reader))) {
		t.Fatal("reader lost open link")
	}
	if strings.Contains(string(b.RenderCtx(access.WithDecider(reader, denyRow("customers:read", "cus-1")))), `href="/rec/customers/cus-1"`) {
		t.Fatal("SECURITY: denied customer got open link")
	}
}

func TestRelationOpenRefusedRecord(t *testing.T) {
	installOwnerExtractor(t)
	ents := invoiceEntities()
	cus := ents["customers"]
	cus.Fields = append(cus.Fields, schema.Field{Name: "user_id", Type: schema.String, Hidden: true})
	cus.Scope = &entity.ScopeConfig{OwnerField: "user_id"}
	ents["customers"] = cus
	rows := invoiceRows()
	rows["customers"] = []map[string]any{{"id": "cus-1", "name": "Acme", "user_id": "u2"}}
	x := newTestUI(t, ents, rows, withAPI(map[string]string{"invoices": "/api/invoices", "customers": "/api/customers"}))
	x.ui = x.ui.WithRecordPath(recPath)
	if strings.Contains(renderRecord(t, x, "inv-1", nil), `href="/rec/customers/cus-1"`) {
		t.Fatal("SECURITY: unreadable customer got open link")
	}
}

func TestRelationPickerOffersNew(t *testing.T) {
	x := newInvoiceUI(t)
	x.ui = x.ui.WithRecordPath(recPath)
	if body := renderRecord(t, x, "inv-1", nil); !strings.Contains(body, `href="/rec/customers/create"`) || !strings.Contains(body, `aria-label="New Customer"`) {
		t.Fatal("missing picker New link")
	}
	if strings.Contains(string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").RenderCtx(x.ctx("/rec/invoices/inv-1", ""))), `href="/rec/customers/create"`) {
		t.Fatal("SECURITY: anon got picker New")
	}
}

func searchUI(t *testing.T, cfg entity.EntityConfig) *testUI {
	t.Helper()
	return newTestUI(t, map[string]entity.EntityConfig{"orders": cfg}, map[string][]map[string]any{"orders": ordersRows()})
}

func TestSearchRecordsFindsByTitle(t *testing.T) {
	x := searchUI(t, ordersConfig())
	if got := x.ui.SearchRecords(context.Background(), "orders", "alp", 5); len(got) != 1 || got[0].ID != "o1" || got[0].Title != "alpha" {
		t.Fatalf("got %+v", got)
	}
	for _, q := range []string{"", "   "} {
		if len(x.ui.SearchRecords(context.Background(), "orders", q, 5)) != 0 {
			t.Errorf("blank q matched")
		}
	}
	if len(x.ui.SearchRecords(context.Background(), "nope", "alp", 5)) != 0 {
		t.Error("unknown entity matched")
	}
}

func TestSearchRecordsNeedsSearchFields(t *testing.T) {
	cfg := ordersConfig()
	cfg.SearchFields = nil
	if len(searchUI(t, cfg).ui.SearchRecords(context.Background(), "orders", "alp", 5)) != 0 {
		t.Fatal("matched without SearchFields")
	}
}

func TestSearchRecordsPassesReadGates(t *testing.T) {
	cfg := ordersConfig()
	cfg.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: "orders:read"}}
	x := searchUI(t, cfg)
	policy := access.NewRolePolicy()
	grant(t, policy, "reader", "orders:read")
	signedIn := access.WithPolicy(asUser(context.Background(), "u1"), policy)
	if len(x.ui.SearchRecords(signedIn, "orders", "a", 5)) != 0 {
		t.Fatal("unprivileged caller matched")
	}
	reader := access.WithRoles(signedIn, []string{"reader"})
	if len(x.ui.SearchRecords(reader, "orders", "a", 5)) != 2 {
		t.Fatal("reader did not get both rows")
	}
	if got := x.ui.SearchRecords(access.WithDecider(reader, denyRow("orders:read", "o1")), "orders", "a", 5); len(got) != 1 || got[0].ID != "o2" {
		t.Fatalf("denied row matched: %+v", got)
	}
}

func TestSearchRecordsReadsPastRefusedRows(t *testing.T) {
	var rows []map[string]any
	for i := 1; i <= 9; i++ {
		n := strconv.Itoa(i)
		rows = append(rows, map[string]any{"id": "o" + n, "name": "a" + n, "status": "open", "amount": "1", "memo": "m"})
	}
	cfg := ordersConfig()
	cfg.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: "orders:read"}}
	x := newTestUI(t, map[string]entity.EntityConfig{"orders": cfg}, map[string][]map[string]any{"orders": rows})
	policy := access.NewRolePolicy()
	grant(t, policy, "reader", "orders:read")
	reader := access.WithRoles(access.WithPolicy(asUser(context.Background(), "u1"), policy), []string{"reader"})
	allow := func(ids ...string) context.Context {
		return access.WithDecider(reader, func(_ context.Context, _ []string, _ access.Permission, ref access.Ref) access.Decision {
			if ref.ID == "" || slices.Contains(ids, ref.ID) {
				return access.DecisionAbstain
			}
			return access.DecisionDeny
		})
	}
	if got := x.ui.SearchRecords(allow("o3"), "orders", "a", 1); len(got) != 1 || got[0].ID != "o3" {
		t.Fatalf("limit 1 = %+v", got)
	}
	if got := x.ui.SearchRecords(allow("o2", "o4", "o6"), "orders", "a", 2); len(got) != 2 || got[0].ID != "o2" || got[1].ID != "o4" {
		t.Fatalf("limit 2 = %+v", got)
	}
	if got := x.ui.SearchRecords(allow("o"+strconv.Itoa(searchPages+1)), "orders", "a", 1); len(got) != 0 {
		t.Fatalf("exceeded searchPages cap: %+v", got)
	}
}

func TestSearchRecordsCapsMatches(t *testing.T) {
	x := searchUI(t, ordersConfig())
	if len(x.ui.SearchRecords(context.Background(), "orders", "a", 1)) != 1 || len(x.ui.SearchRecords(context.Background(), "orders", "a", 0)) != 1 {
		t.Fatal("limit cap/floor failed")
	}
}

// --- Relation Reachability, Search Hooks & Picker Failure Security ---

func checkRelatedUnreachable(t *testing.T, mode string) {
	t.Helper()
	ents := invoiceEntities()
	if mode == "crud_off" {
		pay := ents["payments"]
		off := false
		pay.Exposure = &entity.ExposureConfig{CRUD: &off}
		ents["payments"] = pay
	}
	rows := invoiceRows()
	rows["payments"] = []map[string]any{{"id": "pay-secret", "invoice_id": "inv-1", "amount": "913.27"}}
	x := newTestUI(t, ents, rows)
	ctx := x.userCtx("/rec/invoices/inv-1", "?tab=related", "u1")
	if mode == "token" {
		ctx = access.WithHeldScopes(ctx, []string{"invoices:read"})
	}
	rec := x.ui.Record("invoices", "inv-1").Base("/rec/invoices").Related("payments")
	body := string(rec.RenderCtx(ctx))
	m, err := x.ui.meta("invoices")
	if err != nil {
		t.Fatal(err)
	}
	count := rec.relatedCount(ctx, m, "/rec/invoices")
	if mode == "allowed" {
		if !strings.Contains(body, "913.27") || count != "1" {
			t.Fatalf("allowed child missing: count=%q", count)
		}
		return
	}
	if strings.Contains(body, "913.27") || count != "" {
		t.Errorf("unreachable child disclosed: count=%q", count)
	}
}

func TestRelatedRefusesUnreachable(t *testing.T) {
	for _, mode := range []string{"crud_off", "token", "allowed"} {
		t.Run(mode, func(t *testing.T) { checkRelatedUnreachable(t, mode) })
	}
}

func checkLockedRelationUnreachable(t *testing.T, mode string) {
	t.Helper()
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Display.Fields["customer_id"] = entity.FieldDisplay{Locked: true}
	if mode == "crud_off" {
		c := ents["customers"]
		off := false
		c.Exposure = &entity.ExposureConfig{CRUD: &off}
		ents["customers"] = c
	}
	x := newTestUI(t, ents, invoiceRows())
	ctx := x.userCtx("/rec/invoices/inv-1", "", "u1")
	if mode == "token" {
		ctx = access.WithHeldScopes(ctx, []string{"invoices:read"})
	}
	body := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").RenderCtx(ctx))
	if mode == "allowed" {
		if !strings.Contains(body, "Acme") {
			t.Fatal("lost locked relation title")
		}
		return
	}
	if strings.Contains(body, "Acme") || strings.Contains(body, "cus-1") {
		t.Error("disclosed unreachable locked relation")
	}
}

func TestLockedRelationRefusesUnreachable(t *testing.T) {
	for _, mode := range []string{"crud_off", "token", "allowed"} {
		t.Run(mode, func(t *testing.T) { checkLockedRelationUnreachable(t, mode) })
	}
}

func TestPickerRefusesCRUDOffTarget(t *testing.T) {
	x := customersCRUDOff(t)
	if rec := pickAs(t, x, x.userCtx("/api/invoices/_pick", "", "u1")); rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "Acme") {
		t.Fatalf("SECURITY: CRUD-off picker = %d", rec.Code)
	}
}

func TestPickerRefusesTokenWithoutScope(t *testing.T) {
	x := newInvoiceUI(t)
	if rec := pickAs(t, x, invoicesOnlyToken(x)); rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "Acme") {
		t.Fatalf("SECURITY: unscoped token = %d", rec.Code)
	}
	scoped := access.WithHeldScopes(x.userCtx("/api/invoices/_pick", "", "u1"), []string{"invoices:read", "invoices:write", "customers:read"})
	if rec := pickAs(t, x, scoped); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Acme") {
		t.Fatalf("scoped token = %d", rec.Code)
	}
}

func TestRelationLabelSkipsUnreachable(t *testing.T) {
	if strings.Contains(renderRecord(t, customersCRUDOff(t), "inv-1", nil), "Acme") {
		t.Error("SECURITY: CRUD-off label shown")
	}
	y := newInvoiceUI(t)
	if strings.Contains(string(y.ui.Record("invoices", "inv-1").Base("/rec/invoices").RenderCtx(invoicesOnlyToken(y))), "Acme") {
		t.Error("SECURITY: token without scope read label")
	}
	if !strings.Contains(renderRecord(t, y, "inv-1", nil), "Acme") {
		t.Error("session caller lost label")
	}
}

func TestListRelationLabelSkipsUnreachable(t *testing.T) {
	faceted := func(ents map[string]entity.EntityConfig) map[string]entity.EntityConfig {
		inv := ents["invoices"]
		d := *inv.Display
		d.Facets = []string{"customer_id"}
		inv.Display = &d
		ents["invoices"] = inv
		return ents
	}
	open := newTestUI(t, faceted(invoiceEntities()), invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
	if strings.Count(listHTML(t, open.ui.List("invoices"), open.userCtx("/invoices", "", "u1")), "Acme") < 2 {
		t.Fatal("session caller lost label/facet")
	}
	if strings.Contains(listHTML(t, open.ui.List("invoices"), invoicesOnlyToken(open)), "Acme") {
		t.Error("SECURITY: unscoped token read label")
	}
	ents := faceted(invoiceEntities())
	c := ents["customers"]
	off := false
	c.Exposure = &entity.ExposureConfig{CRUD: &off}
	ents["customers"] = c
	shut := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
	if strings.Contains(listHTML(t, shut.ui.List("invoices"), shut.userCtx("/invoices", "", "u1")), "Acme") {
		t.Error("SECURITY: CRUD-off label shown on list")
	}
}

func TestListRelationLabelSkipsRefusedRow(t *testing.T) {
	x, ctx := readGated(t)
	if !strings.Contains(listHTML(t, x.ui.List("invoices"), ctx), "Acme") {
		t.Fatal("allowed reader lost label")
	}
	if strings.Contains(listHTML(t, x.ui.List("invoices"), access.WithDecider(ctx, denyRow("customers:read", "cus-1"))), "Acme") {
		t.Error("SECURITY: refused row label shown")
	}
}

func TestNamedExportSkipsRefusedRow(t *testing.T) {
	x, ctx := readGated(t)
	if rec, _ := getExport(t, x, access.WithDecider(ctx, denyRow("invoices:read", "inv-1")), "_id=inv-1"); strings.Contains(rec.Body.String(), "INV-1") {
		t.Fatal("SECURITY: refused row exported")
	}
	if _, rows := getExport(t, x, ctx, "_id=inv-1"); len(rows) != 2 {
		t.Fatalf("allowed export = %d lines", len(rows))
	}
}

func TestRelationLabelSkipsRefusedRow(t *testing.T) {
	x, ctx := readGated(t)
	rec := x.ui.Record("invoices", "inv-1").Base("/rec/invoices")
	if strings.Contains(string(rec.RenderCtx(access.WithDecider(ctx, denyRow("customers:read", "cus-1")))), "Acme") {
		t.Error("SECURITY: refused row label on record")
	}
	if !strings.Contains(string(rec.RenderCtx(ctx)), "Acme") {
		t.Error("allowed reader lost label")
	}
}

func TestRefusedRelationBlocksQueryOracles(t *testing.T) {
	posts := entity.EntityConfig{
		Fields:    fields(schema.Field{Name: "title", Type: schema.String}, schema.Field{Name: "author_id", Type: schema.Relation, To: "users"}),
		Relations: []entity.Relation{entity.BelongsTo("author", "users", "author_id")},
		Exposure:  &entity.ExposureConfig{Public: true}, Display: &entity.DisplayConfig{Facets: []string{"author_id"}},
	}.WithTimestamps(false)
	users := entity.EntityConfig{Fields: fields(schema.Field{Name: "name", Type: schema.String})}.WithTimestamps(false)
	x := newTestUI(t, map[string]entity.EntityConfig{"users": users, "posts": posts}, map[string][]map[string]any{
		"users": {{"id": "usr-a", "name": "Alice"}, {"id": "usr-z", "name": "Zed"}},
		"posts": {{"id": "p1", "title": "FirstPost", "author_id": "usr-a"}, {"id": "p2", "title": "SecondPost", "author_id": "usr-z"}},
	})
	for name, q := range map[string]string{
		"facet": "?f_author_id=usr-a", "dsl_filter": "?filter=" + url.QueryEscape(`author_id < "usr-m"`), "filter_row": "?rf=author_id&ro=%3D&rv=usr-a",
	} {
		if !strings.Contains(listHTML(t, x.ui.List("posts").QueryBox(), x.ctx("/posts", q)), "SecondPost") {
			t.Errorf("%s probed refused relation", name)
		}
	}
	sorted := listHTML(t, x.ui.List("posts"), x.ctx("/posts", "?sort=author_id&dir=desc"))
	if i1, i2 := strings.Index(sorted, "FirstPost"), strings.Index(sorted, "SecondPost"); i1 < 0 || i2 < 0 || i1 > i2 {
		t.Errorf("sort probed refused relation")
	}
	if ok := listHTML(t, x.ui.List("posts").QueryBox(), x.userCtx("/posts", "?f_author_id=usr-a", "u1")); !strings.Contains(ok, "FirstPost") || strings.Contains(ok, "SecondPost") {
		t.Error("allowed reader lost facet")
	}
}

func checkSearchAndPickerHooks(t *testing.T, useSearchFields bool) {
	t.Helper()
	ents := searchableInvoices()
	if !useSearchFields {
		c := ents["customers"]
		c.SearchFields = nil
		ents["customers"] = c
	}
	rows := invoiceRows()
	rows["customers"] = append(rows["customers"], map[string]any{"id": "cus-2", "name": "Acme Support"})
	x := newTestUI(t, ents, rows, withAPI(map[string]string{"invoices": "/api/invoices", "customers": "/api/customers"}))
	ch, err := x.host.Crud(mustEntity(t, x, "customers"))
	if err != nil {
		t.Fatal(err)
	}
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeGet, func(_ context.Context, data any) error {
		data.(*hook.GetPayload).AddWhere("id <> $1", "cus-1")
		return nil
	})
	ch.Hooks.RegisterHook(hook.AfterGet, func(_ context.Context, data any) error {
		data.(*hook.GetPayload).Result["name"] = "Acme (masked)"
		return nil
	})
	ctx := x.userCtx("/customers", "", "u1")
	if _, ok := x.ui.RecordTitle(ctx, "customers", "cus-1"); ok {
		t.Fatal("hidden customer exposed")
	}
	if title, ok := x.ui.RecordTitle(ctx, "customers", "cus-2"); !ok || title != "Acme (masked)" {
		t.Fatalf("title = %q, %t", title, ok)
	}
	if useSearchFields && !slices.Equal(x.ui.SearchRecords(ctx, "customers", "Acme", 1), []RecordMatch{{ID: "cus-2", Title: "Acme (masked)"}}) {
		t.Error("SearchRecords mismatch")
	}
	for _, query := range []string{`{"q":""}`, `{"q":"Acme"}`} {
		rec := pickPost(t, x, "customer_id", query, nil)
		body := rec.Body.String()
		if rec.Code != http.StatusOK || strings.Contains(body, `data-value="cus-1"`) || !strings.Contains(body, `data-value="cus-2"`) || !strings.Contains(body, `data-label="Acme (masked)"`) {
			t.Errorf("picker %s wrong: %d %s", query, rec.Code, body)
		}
	}
}

func TestSearchAndPickerHonorGetHooks(t *testing.T) {
	t.Run("search fields", func(t *testing.T) { checkSearchAndPickerHooks(t, true) })
	t.Run("title fallback", func(t *testing.T) { checkSearchAndPickerHooks(t, false) })
}

func TestLookupHookErrorHidesOneRecord(t *testing.T) {
	rows := invoiceRows()
	rows["customers"] = append(rows["customers"], map[string]any{"id": "cus-2", "name": "Acme Support"})
	x := newTestUI(t, searchableInvoices(), rows, withAPI(map[string]string{"invoices": "/api/invoices", "customers": "/api/customers"}))
	ch, err := x.host.Crud(mustEntity(t, x, "customers"))
	if err != nil {
		t.Fatal(err)
	}
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeGet, func(_ context.Context, data any) error {
		if data.(*hook.GetPayload).ID == "cus-1" {
			return errors.New("restricted")
		}
		return nil
	})
	if got := x.ui.SearchRecords(x.userCtx("/customers", "", "u1"), "customers", "Acme", 5); len(got) != 1 || got[0].ID != "cus-2" {
		t.Errorf("SearchRecords = %+v", got)
	}
	rec := pickPost(t, x, "customer_id", `{"q":"Acme"}`, nil)
	if body := rec.Body.String(); rec.Code != http.StatusOK || strings.Contains(body, `data-value="cus-1"`) || !strings.Contains(body, `data-value="cus-2"`) {
		t.Errorf("picker = %d %s", rec.Code, body)
	}
}

func checkPickerReadFailure(t *testing.T, breakStore bool) {
	t.Helper()
	x := newInvoiceUI(t)
	ch, err := x.host.Crud(mustEntity(t, x, "customers"))
	if err != nil {
		t.Fatal(err)
	}
	if breakStore {
		if err := x.db.Close(); err != nil {
			t.Fatal(err)
		}
	} else {
		ch.Hooks = hook.NewHookRegistry()
		ch.Hooks.RegisterHook(hook.BeforeList, func(context.Context, any) error { return errors.New("private database address") })
	}
	for _, query := range []string{"", "Acme", "another customer"} {
		rec := pickPost(t, x, "customer_id", `{"q":"`+query+`"}`, nil)
		if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), `"error"`) ||
			strings.Contains(rec.Body.String(), "private database address") || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("query %q failed: %d %s", query, rec.Code, rec.Body)
		}
	}
	if !breakStore {
		body := string(x.ui.Create("invoices").Base("/rec/invoices").RenderCtx(x.userCtx("/rec/invoices/create", "", "u1")))
		if !strings.Contains(body, render.Escape(i18nui.EntitySlotFailed.English())) {
			t.Error("initial picker silently empty on read failure")
		}
	}
}

func TestPickerReportsReadFailures(t *testing.T) {
	t.Run("store", func(t *testing.T) { checkPickerReadFailure(t, true) })
	t.Run("hook", func(t *testing.T) { checkPickerReadFailure(t, false) })
}
