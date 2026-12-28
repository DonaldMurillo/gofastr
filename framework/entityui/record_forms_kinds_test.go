package entityui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/DonaldMurillo/gofastr/internal/fieldtext"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	"github.com/DonaldMurillo/gofastr/internal/teststorage"
	"github.com/chromedp/chromedp"
)

// --- Shared Form, Kind & Control Helpers ---

func fptr(f float64) *float64 { return &f }

func openTagWithID(t *testing.T, body, id string) string {
	t.Helper()
	i := strings.Index(body, `id="`+id+`"`)
	if i < 0 {
		t.Fatalf("no element with id %q", id)
	}
	start := strings.LastIndex(body[:i], "<")
	return body[start : i+strings.Index(body[i:], ">")+1]
}

func tagFor(t *testing.T, body, name string) string {
	t.Helper()
	m := regexp.MustCompile(`<(?:input|textarea|select)\b[^>]*\bname="` + name + `"[^>]*>`).FindString(body)
	if m == "" {
		t.Fatalf("no control named %q:\n%s", name, body)
	}
	return m
}

func dealsConfig() entity.EntityConfig {
	return entity.EntityConfig{
		Fields: fields(
			schema.Field{Name: "name", Type: schema.String, Required: true},
			schema.Field{Name: "amount", Type: schema.Decimal, Required: true, Min: fptr(0)},
			schema.Field{Name: "fee", Type: schema.Decimal},
		),
		Exposure: &entity.ExposureConfig{Public: true},
		Display: &entity.DisplayConfig{
			TitleFields: []string{"name"},
			Fields: map[string]entity.FieldDisplay{
				"amount": {Input: "money", Label: "Deal value", Help: "Before tax"},
				"fee":    {Input: "money", Locked: true},
			},
		},
	}
}

func newDealsUI(t *testing.T, opts ...testUIOption) *testUI {
	t.Helper()
	return newTestUI(t, map[string]entity.EntityConfig{"deals": dealsConfig()},
		map[string][]map[string]any{"deals": {{"id": "d1", "name": "alpha", "amount": "1234.5", "fee": "-5"}}},
		append([]testUIOption{withAPI(map[string]string{"deals": "/api/deals"})}, opts...)...)
}

func uploadsUI(t *testing.T, store bool, more ...testUIOption) *testUI {
	opts := append([]testUIOption{withAPI(map[string]string{"products": "/api/products"})}, more...)
	if store {
		opts = append(opts, withStorage(teststorage.New(t, t.TempDir())))
	}
	return newTestUIExt(t,
		map[string]entity.EntityConfig{"products": {Fields: fields(
			schema.Field{Name: "name", Type: schema.String, Required: true},
			schema.Field{Name: "photo", Type: schema.Image},
			schema.Field{Name: "manual", Type: schema.File},
		), Exposure: &entity.ExposureConfig{Public: true}}},
		map[string][]map[string]any{"products": {{"id": "p1", "name": "Drill", "photo": "uploads/products/photo/drill.png", "manual": "uploads/products/manual/drill guide.pdf"}}},
		Extensions{FilesURL: "/uploads/"}, opts...)
}

func putRecord(t *testing.T, x *testUI, entName, id string, vals map[string]string) {
	t.Helper()
	ch, err := x.host.Crud(mustEntity(t, x, entName))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(vals)
	req := httptest.NewRequest(http.MethodPut, "/api/"+entName+"/"+id, strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", id)
	rec := httptest.NewRecorder()
	ch.Update().ServeHTTP(rec, req.WithContext(asUser(req.Context(), "u1")))
	if rec.Code != http.StatusOK {
		t.Fatalf("save %v = %d: %s", vals, rec.Code, rec.Body.String())
	}
}

// --- Form Layout, ShowWhen, Omit, Scope Columns & Multipart ---

func TestRecordFormLayoutPlacesFields(t *testing.T) {
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Display.Form = &entity.EntityForm{
		Main: []entity.FormItem{
			{Row: []string{"number", "memo"}},
			{Section: "dates", Items: []entity.FormItem{{Field: "issued_on"}}},
			{Section: "notes", Collapsed: true, Items: []entity.FormItem{{Field: "token"}}},
		},
		Side: []entity.FormItem{{Field: "customer_id"}},
	}
	inv.Display.Fields["amount"] = entity.FieldDisplay{Omit: true}
	ents["invoices"] = inv
	x := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
	body := renderRecord(t, x, "inv-1", nil)
	if !strings.Contains(body, ">Dates<") || !strings.Contains(body, ">Notes<") || !strings.Contains(body, `<details class="fui-collapsible"`) ||
		strings.Contains(body, "120.00") || strings.Contains(body, "amount") || strings.Count(body, `name="customer_id"`) != 1 {
		t.Fatalf("form layout failed:\n%s", body)
	}
}

func TestRecordFormLeftoverAppends(t *testing.T) {
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Display.Form = &entity.EntityForm{Main: []entity.FormItem{{Field: "number"}}}
	ents["invoices"] = inv
	x := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
	body := renderRecord(t, x, "inv-1", nil)
	for _, name := range []string{"memo", "customer_id", "token"} {
		if !strings.Contains(body, `name="`+name+`"`) {
			t.Fatalf("leftover %s missing", name)
		}
	}
}

func TestRecordFormRowKeepsPriorFields(t *testing.T) {
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Display.Form = &entity.EntityForm{Main: []entity.FormItem{{Field: "number"}, {Row: []string{"memo", "token"}}}}
	ents["invoices"] = inv
	x := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
	body := renderRecord(t, x, "inv-1", nil)
	for _, name := range []string{"number", "memo", "token"} {
		if n := strings.Count(body, `name="`+name+`"`); n != 1 {
			t.Fatalf("field %s rendered %d times", name, n)
		}
	}
}

func TestRecordFormShowWhen(t *testing.T) {
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Display.Fields["memo"] = entity.FieldDisplay{ShowWhen: `customer_id != ""`}
	inv.Display.Fields["token"] = entity.FieldDisplay{ShowWhen: `status = "paid"`}
	ents["invoices"] = inv
	x := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
	if strings.Contains(renderRecord(t, x, "inv-1", nil), `name="token"`) {
		t.Fatal("false state-field ShowWhen rendered field")
	}
}

func checkCreateShowWhenState(t *testing.T, defaultValue any, showsMemo bool) {
	t.Helper()
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.States.Initial = []string{"draft", "open"}
	for i, f := range inv.Fields {
		if f.Name == "status" {
			inv.Fields[i].Default = defaultValue
		}
	}
	inv.Display.Fields["memo"] = entity.FieldDisplay{ShowWhen: `status = "draft"`}
	inv.Display.Fields["token"] = entity.FieldDisplay{ShowWhen: `status = "open"`}
	ents["invoices"] = inv
	x := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
	create := string(x.ui.Create("invoices").Base("/invoices").RenderCtx(x.userCtx("/invoices/create", "?prefill_status=paid", "u1")))
	if strings.Contains(create, `name="memo"`) != showsMemo || strings.Contains(create, `name="token"`) == showsMemo || strings.Contains(create, `name="status"`) {
		t.Errorf("create ShowWhen mismatch")
	}
	edit := renderRecord(t, x, "inv-1", nil)
	if !strings.Contains(edit, `name="memo"`) || strings.Contains(edit, `name="token"`) {
		t.Error("edit did not use stored draft state")
	}
}

func TestCreateShowWhenUsesStateDefault(t *testing.T) {
	t.Run("first initial state", func(t *testing.T) { checkCreateShowWhenState(t, nil, true) })
	t.Run("explicit default", func(t *testing.T) { checkCreateShowWhenState(t, "open", false) })
}

func TestRecordFormBadBuilderFormFailsSlot(t *testing.T) {
	x := newInvoiceUI(t)
	want := strings.ReplaceAll("Couldn't load this section", "'", "&#39;")
	for name, form := range map[string]*entity.EntityForm{
		"unknown":  {Main: []entity.FormItem{{Field: "ghost"}}},
		"repeat":   {Main: []entity.FormItem{{Field: "number"}, {Field: "number"}}},
		"wide row": {Main: []entity.FormItem{{Row: []string{"number", "memo", "token", "status"}}}},
	} {
		if body := renderRecord(t, x, "inv-1", func(b *RecordBuilder) { b.Form(form) }); !strings.Contains(body, want) {
			t.Fatalf("%s did not fail slot", name)
		}
	}
}

func TestRecordOmitKeepsFieldOutOfForm(t *testing.T) {
	for _, placed := range []bool{false, true} {
		ents := invoiceEntities()
		if placed {
			inv := ents["invoices"]
			inv.Display.Form = &entity.EntityForm{Main: []entity.FormItem{{Field: "memo"}}}
			ents["invoices"] = inv
		}
		x := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
		if strings.Contains(renderRecord(t, x, "inv-1", func(b *RecordBuilder) { b.Omit("memo") }), `name="memo"`) {
			t.Fatalf("placed=%v: Omit left memo", placed)
		}
	}
}

func TestShowWhenWithoutStates(t *testing.T) {
	ents := invoiceEntities()
	cus := ents["customers"]
	cus.Fields = append(cus.Fields, schema.Field{Name: "enabled", Type: schema.Bool}, schema.Field{Name: "note", Type: schema.String})
	cus.Display = &entity.DisplayConfig{Fields: map[string]entity.FieldDisplay{"note": {ShowWhen: "enabled = true"}}}
	ents["customers"] = cus
	x := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"customers": "/api/customers"}))
	failed := strings.ReplaceAll("Couldn't load this section", "'", "&#39;")
	for name, body := range map[string]string{
		"edit":   string(x.ui.Record("customers", "cus-1").Base("/rec/customers").RenderCtx(x.userCtx("/rec/customers/cus-1", "", "u1"))),
		"create": string(x.ui.Create("customers").Base("/rec/customers").RenderCtx(x.userCtx("/rec/customers/create", "", "u1"))),
	} {
		if strings.Contains(body, failed) || !strings.Contains(body, `name="note"`) || !strings.Contains(body, `data-hui-when="enabled"`) {
			t.Fatalf("%s failed", name)
		}
	}
}

func TestScopeColumnsNotEditable(t *testing.T) {
	installOwnerExtractor(t)
	for _, c := range []struct {
		name, col string
		scope     entity.ScopeConfig
	}{
		{"owner", "owner_id", entity.ScopeConfig{OwnerField: "owner_id"}},
		{"tenant", "tenant_id", entity.ScopeConfig{MultiTenant: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ents := invoiceEntities()
			inv := ents["invoices"]
			inv.Fields = append(inv.Fields, schema.Field{Name: c.col, Type: schema.String})
			inv.Scope = &c.scope
			ents["invoices"] = inv
			rows := invoiceRows()
			rows["invoices"][0][c.col] = "u1"
			x := newTestUI(t, ents, rows, withAPI(map[string]string{"invoices": "/api/invoices"}))
			ctx := tenant.SetTenantID(bulkCtx("u1", nil), "u1")
			for name, body := range map[string]string{
				"create": string(x.ui.Create("invoices").Base("/rec/invoices").RenderCtx(app.WithRequest(ctx, httptest.NewRequest(http.MethodGet, "/rec/invoices/create", nil)))),
				"edit":   string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").RenderCtx(app.WithRequest(ctx, httptest.NewRequest(http.MethodGet, "/rec/invoices/inv-1", nil)))),
			} {
				if !strings.Contains(body, `name="number"`) || strings.Contains(body, `name="`+c.col+`"`) {
					t.Errorf("%s scope column %s editable", name, c.col)
				}
			}
		})
	}
}

func TestRecordFormIsMultipart(t *testing.T) {
	x := uploadsUI(t, false)
	for name, body := range map[string]string{
		"edit":   string(x.ui.Record("products", "p1").RenderCtx(x.userCtx("/products/p1", "", "u1"))),
		"create": string(x.ui.Create("products").RenderCtx(x.userCtx("/products/create", "", "u1"))),
	} {
		if !strings.Contains(openTagWithID(t, body, "eui-products-form"), `enctype="multipart/form-data"`) {
			t.Errorf("%s not multipart", name)
		}
	}
	ch, err := x.host.Crud(x.host.reg.ents["products"])
	if err != nil {
		t.Fatal(err)
	}
	post := func(ct string, body *bytes.Buffer) int {
		r := httptest.NewRequest(http.MethodPost, "/api/products", body)
		r.Header.Set("Content-Type", ct)
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		w := httptest.NewRecorder()
		ch.Create()(w, r.WithContext(handler.SetUser(r.Context(), &testUser{id: "u1"})))
		return w.Code
	}
	var mp bytes.Buffer
	mw := multipart.NewWriter(&mp)
	_ = mw.WriteField("name", "Saw")
	_ = mw.Close()
	if post(mw.FormDataContentType(), &mp) != http.StatusCreated {
		t.Error("multipart create failed")
	}
	if post("application/x-www-form-urlencoded", bytes.NewBufferString(url.Values{"name": {"Saw"}}.Encode())) != http.StatusUnsupportedMediaType {
		t.Error("urlencoded create not 415")
	}
}

// --- Untouched Saves, Stored Shapes, Values, Enums, Mono ---

func itemUI(t *testing.T) *testUI {
	t.Helper()
	items := entity.EntityConfig{
		Table: "items",
		Fields: []schema.Field{
			{Name: "name", Type: schema.String, Required: true}, {Name: "qty", Type: schema.Int}, {Name: "count", Type: schema.Int},
			{Name: "due", Type: schema.Date}, {Name: "at", Type: schema.Timestamp},
			{Name: "kind", Type: schema.Enum, Values: []string{"a", "b", "c"}},
			{Name: "tier", Type: schema.Enum, Values: []string{"x", "y"}},
			{Name: "grade", Type: schema.Enum, Values: []string{"p", "q"}},
			{Name: "price", Type: schema.Decimal},
			{Name: "client", Type: schema.Relation, To: "customers"},
			{Name: "patron", Type: schema.Relation, To: "customers"},
		},
		Relations: []entity.Relation{entity.BelongsTo("clientRef", "customers", "client"), entity.BelongsTo("patronRef", "customers", "patron")},
	}
	customers := entity.EntityConfig{Table: "customers", Fields: []schema.Field{{Name: "name", Type: schema.String}}}
	x := newTestUI(t, map[string]entity.EntityConfig{"items": items.WithTimestamps(false), "customers": customers.WithTimestamps(false)},
		map[string][]map[string]any{
			"customers": {{"id": "cus-1", "name": "Acme"}, {"id": "cus-2", "name": "Bolt"}},
			"items":     {{"id": "it-1", "name": "Item", "qty": 7, "due": "2026-10-27", "at": "2026-10-27T10:00:30.000000Z", "kind": "b", "price": "12.50", "client": "cus-1", "patron": "cus-2", "grade": "old"}},
		}, withAPI(map[string]string{"items": "/api/items", "customers": "/api/customers"}))
	ch, err := x.host.Crud(mustEntity(t, x, "items"))
	if err != nil {
		t.Fatal(err)
	}
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterGet, func(_ context.Context, data any) error {
		if p, ok := data.(*hook.GetPayload); ok && p.Result != nil {
			p.Result["patron"] = nil
		}
		return nil
	})
	return x
}

func storedRowMap(t *testing.T, x *testUI, query string) map[string]string {
	t.Helper()
	rows, err := x.db.Query(query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	if !rows.Next() {
		t.Fatal("no row")
	}
	vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := rows.Scan(ptrs...); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for i, c := range cols {
		if b, ok := vals[i].([]byte); ok {
			vals[i] = string(b)
		}
		out[c] = fmt.Sprint(vals[i])
	}
	return out
}

func renderItem(t *testing.T, x *testUI) string {
	t.Helper()
	return string(x.ui.Record("items", "it-1").Base("/rec/items").RenderCtx(x.userCtx("/rec/items/it-1", "", "u1")))
}

func TestUntouchedEditSaveKeepsValues(t *testing.T) {
	x := itemUI(t)
	before := storedRowMap(t, x, `SELECT * FROM items WHERE id = 'it-1'`)
	body := renderItem(t, x)
	vals := formFields(body, "eui-items-form")
	if _, ok := vals["patron"]; ok {
		t.Fatalf("record form submits masked relation")
	}
	if !regexp.MustCompile(`<input[^>]*name="at"[^>]*step="1"|<input[^>]*step="1"[^>]*name="at"`).MatchString(body) {
		t.Error("timestamp missing step=1")
	}
	putRecord(t, x, "items", "it-1", vals)
	if after := storedRowMap(t, x, `SELECT * FROM items WHERE id = 'it-1'`); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatalf("untouched save changed row\nbefore %v\nafter  %v", before, after)
	}
}

func TestOptionalEnumClears(t *testing.T) {
	x := itemUI(t)
	body := renderItem(t, x)
	sel := regexp.MustCompile(`(?s)<select[^>]*name="kind".*?</select>`).FindString(body)
	if empty := regexp.MustCompile(`<option[^>]*value=""[^>]*>`).FindString(sel); empty == "" || strings.Contains(empty, "disabled") {
		t.Fatalf("optional enum missing selectable empty choice:\n%s", sel)
	}
	vals := formFields(body, "eui-items-form")
	vals["kind"] = ""
	putRecord(t, x, "items", "it-1", vals)
	if got := storedRowMap(t, x, `SELECT * FROM items WHERE id = 'it-1'`)["kind"]; got != "<nil>" {
		t.Fatalf("kind = %q, want NULL", got)
	}
}

func TestMaskedRelationReplaceForm(t *testing.T) {
	x := itemUI(t)
	body := renderItem(t, x)
	const id = "eui-items-replace-patron"
	if !strings.Contains(body, `id="`+id+`"`) {
		t.Fatal("missing Replace form")
	}
	vals := formFields(body, id)
	delete(vals, "_csrf")
	if v, ok := vals["patron"]; len(vals) != 1 || !ok || v != "" {
		t.Fatalf("Replace form = %v", vals)
	}
	vals["patron"] = "cus-1"
	putRecord(t, x, "items", "it-1", vals)
	if got := storedRowMap(t, x, `SELECT * FROM items WHERE id = 'it-1'`)["patron"]; got != "cus-1" {
		t.Fatalf("patron = %q, want cus-1", got)
	}
}

func gadgetUI(t *testing.T) *testUI {
	t.Helper()
	cfg := entity.EntityConfig{
		Table: "gadgets",
		Fields: []schema.Field{
			{Name: "name", Type: schema.String, Required: true}, {Name: "flag", Type: schema.Bool}, {Name: "live", Type: schema.Bool},
			{Name: "hue", Type: schema.String}, {Name: "tint", Type: schema.String}, {Name: "shade", Type: schema.String}, {Name: "paint", Type: schema.String},
			{Name: "at", Type: schema.Timestamp}, {Name: "sec", Type: schema.Timestamp},
		},
		Display: &entity.DisplayConfig{Fields: map[string]entity.FieldDisplay{"hue": {Input: "color"}, "tint": {Input: "color"}, "shade": {Input: "color"}, "paint": {Input: "color"}}},
	}
	return newTestUI(t, map[string]entity.EntityConfig{"gadgets": cfg.WithTimestamps(false)},
		map[string][]map[string]any{"gadgets": {{"id": "g-1", "name": "Gadget", "live": true, "tint": "brand-red", "shade": "#A1B2C3", "paint": "#a1b2c3", "at": "2026-10-27T10:00:00.531000Z", "sec": "2026-10-27T10:00:30.000000Z"}}},
		withAPI(map[string]string{"gadgets": "/api/gadgets"}))
}

func renderGadget(t *testing.T, x *testUI) string {
	t.Helper()
	return string(x.ui.Record("gadgets", "g-1").Base("/rec/gadgets").RenderCtx(x.userCtx("/rec/gadgets/g-1", "", "u1")))
}

func TestCreateRendersTypedJSONDefaults(t *testing.T) {
	cfg := entity.EntityConfig{Fields: []schema.Field{
		{Name: "metadata", Type: schema.JSON, Default: map[string]string{"theme": "light"}},
		{Name: "themes", Type: schema.JSON, Default: []string{"light", "dark"}},
	}}.WithTimestamps(false)
	x := newTestUI(t, map[string]entity.EntityConfig{"gadgets": cfg}, nil, withAPI(map[string]string{"gadgets": "/api/gadgets"}))
	got := formFields(string(x.ui.Create("gadgets").Base("/gadgets").RenderCtx(x.userCtx("/gadgets/create", "", "u1"))), "eui-gadgets-form")
	if got["metadata"] != `{"theme":"light"}` || got["themes"] != `["light","dark"]` {
		t.Errorf("JSON defaults = %v", got)
	}
}

func TestUntouchedSaveKeepsStoredShapes(t *testing.T) {
	x := gadgetUI(t)
	before := storedRowMap(t, x, `SELECT * FROM gadgets WHERE id = 'g-1'`)
	vals := formFields(renderGadget(t, x), "eui-gadgets-form")
	putRecord(t, x, "gadgets", "g-1", vals)
	after := storedRowMap(t, x, `SELECT * FROM gadgets WHERE id = 'g-1'`)
	for _, c := range []string{"flag", "live", "tint", "shade", "paint", "at", "sec"} {
		if after[c] != before[c] {
			t.Errorf("%s = %q, want %q", c, after[c], before[c])
		}
	}
	if after["hue"] == "#000000" {
		t.Error("unset color saved as black")
	}
}

func TestNullBoolDrawsUnsetChoice(t *testing.T) {
	x := gadgetUI(t)
	body := renderGadget(t, x)
	sel := regexp.MustCompile(`(?s)<select[^>]*name="flag".*?</select>`).FindString(body)
	opt := regexp.MustCompile(`<option[^>]*value=""[^>]*>`).FindString(sel)
	if !strings.Contains(sel, `value="true"`) || !strings.Contains(sel, `value="false"`) || opt == "" || !strings.Contains(opt, "selected") || strings.Contains(opt, "disabled") {
		t.Fatalf("unset bool select wrong:\n%s", sel)
	}
	if !regexp.MustCompile(`<input[^>]*name="live"[^>]*type="checkbox"|<input[^>]*type="checkbox"[^>]*name="live"`).MatchString(body) {
		t.Fatal("set bool lost switch")
	}
	vals := formFields(body, "eui-gadgets-form")
	vals["flag"] = "true"
	putRecord(t, x, "gadgets", "g-1", vals)
	if got := storedRowMap(t, x, `SELECT * FROM gadgets WHERE id = 'g-1'`)["flag"]; got != "1" && got != "true" {
		t.Fatalf("flag = %q", got)
	}
}

func TestColorPickerOnlyForSimpleColor(t *testing.T) {
	x := gadgetUI(t)
	body := renderGadget(t, x)
	if !strings.Contains(tagFor(t, body, "paint"), `type="color"`) {
		t.Error("paint lost color picker")
	}
	for _, name := range []string{"hue", "tint", "shade"} {
		if strings.Contains(tagFor(t, body, name), `type="color"`) {
			t.Errorf("%s drew color picker", name)
		}
	}
	for s, want := range map[string]bool{"#a1b2c3": true, "#09afaf": true, "xa1b2c3": false, "#A1B2C3": false, "#a1b2c": false, "#a1b2c3d": false, "#a1b2cg": false, "": false} {
		if simpleColor(s) != want {
			t.Errorf("simpleColor(%q) != %v", s, want)
		}
	}
	create := string(x.ui.Create("gadgets").Base("/rec/gadgets").RenderCtx(x.userCtx("/rec/gadgets/create", "", "u1")))
	if got := formFields(create, "eui-gadgets-form")["hue"]; got != "" {
		t.Errorf("empty color = %q", got)
	}
}

func TestTimestampKeepsMilliseconds(t *testing.T) {
	x := gadgetUI(t)
	body := renderGadget(t, x)
	if at := tagFor(t, body, "at"); !strings.Contains(at, `value="2026-10-27T10:00:00.531"`) || !strings.Contains(at, `step="0.001"`) {
		t.Errorf("at = %s", at)
	}
	if sec := tagFor(t, body, "sec"); !strings.Contains(sec, `value="2026-10-27T10:00:30"`) || !strings.Contains(sec, `step="1"`) {
		t.Errorf("sec = %s", sec)
	}
	f := schema.Field{Name: "at", Type: schema.Timestamp}
	for in, want := range map[string]string{
		"2026-10-27T10:00:00.531250Z": "2026-10-27T10:00:00.531",
		"2026-10-27T10:00:00.000250Z": "2026-10-27T10:00",
		"2026-10-27T10:00:07.500000Z": "2026-10-27T10:00:07.500",
	} {
		if got := fieldtext.TimestampInput(fieldtext.Form(f, in)); got != want {
			t.Errorf("%s = %q, want %q", in, got, want)
		}
	}
}

func storedValuesUI(t *testing.T, row map[string]any) *testUI {
	t.Helper()
	docs := entity.EntityConfig{Table: "docs", Fields: []schema.Field{{Name: "id", Type: schema.String}, {Name: "meta", Type: schema.JSON}, {Name: "price", Type: schema.Decimal}}}
	return newTestUI(t, map[string]entity.EntityConfig{"docs": docs.WithTimestamps(false)},
		map[string][]map[string]any{"docs": {row}}, withAPI(map[string]string{"docs": "/api/docs"}))
}

func TestEditFormShowsStoredJSON(t *testing.T) {
	x := storedValuesUI(t, map[string]any{"id": "d1", "meta": `{"plan":"pro","n":[1,2]}`})
	h := string(x.ui.Record("docs", "d1").Base("/rec/docs").RenderCtx(x.userCtx("/rec/docs/d1", "", "u1")))
	m := regexp.MustCompile(`(?s)<textarea[^>]*name="meta"[^>]*>(.*?)</textarea>`).FindStringSubmatch(h)
	if m == nil {
		t.Fatal("no meta textarea")
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(html.UnescapeString(m[1]))), &got); err != nil || got["plan"] != "pro" || strings.Contains(h, "map[") {
		t.Fatalf("meta JSON wrong: %q", m[1])
	}
}

func TestDecimalStepAdmitsStoredValue(t *testing.T) {
	x := storedValuesUI(t, map[string]any{"id": "d1", "price": "19.995"})
	m := tagFor(t, string(x.ui.Record("docs", "d1").Base("/rec/docs").RenderCtx(x.userCtx("/rec/docs/d1", "", "u1"))), "price")
	if !strings.Contains(m, `value="19.995"`) || !strings.Contains(m, `step="0.0001"`) {
		t.Errorf("price = %s", m)
	}
}

func TestDecimalStepFollowsFinerValue(t *testing.T) {
	for val, want := range map[string]float64{"19.995": 1e-4, "3.14159": 1e-5, "7": 1e-4, "1.23456e3": 1e-4, "0.1234567890123456": 1e-4} {
		if got := numberStep(schema.Field{Type: schema.Decimal}, val); got != want {
			t.Errorf("numberStep(%q) = %g, want %g", val, got, want)
		}
	}
	x := storedValuesUI(t, map[string]any{"id": "d1", "price": "3.14159"})
	m := tagFor(t, string(x.ui.Record("docs", "d1").Base("/rec/docs").RenderCtx(x.userCtx("/rec/docs/d1", "", "u1"))), "price")
	if !strings.Contains(m, `value="3.14159"`) || !strings.Contains(m, `step="0.00001"`) {
		t.Errorf("price = %s", m)
	}
}

func checkSingleEnumSelect(t *testing.T, screen, selectHTML string, required bool) {
	t.Helper()
	var values []string
	for _, option := range regexp.MustCompile(`<option[^>]*value="([^"]*)"`).FindAllStringSubmatch(selectHTML, -1) {
		values = append(values, option[1])
	}
	want := "only"
	if !required {
		want = ",only"
	}
	if got := strings.Join(values, ","); got != want {
		t.Errorf("%s: options = %q, want %q", screen, got, want)
	}
	if opening := regexp.MustCompile(`<select[^>]*>`).FindString(selectHTML); strings.Contains(opening, "required") != required {
		t.Errorf("%s: select required mismatch: %s", screen, opening)
	}
}

func checkSingleEnumScreen(t *testing.T, screen, body, control string, required bool) {
	t.Helper()
	if strings.Contains(body, "fui-callout--danger") || !strings.Contains(body, `name="title"`) {
		t.Fatalf("%s failed", screen)
	}
	sel := regexp.MustCompile(`(?s)<select[^>]*name="stage"[^>]*>.*?</select>`).FindString(body)
	seg := strings.Contains(body, "fui-segmented")
	switch control {
	case "select":
		if sel == "" || seg {
			t.Fatalf("%s: want select without segmented", screen)
		}
		checkSingleEnumSelect(t, screen, sel, required)
	case "segmented":
		if !seg || sel != "" || !strings.Contains(body, `name="stage"`) {
			t.Errorf("%s: want segmented", screen)
		}
	case "none":
		if strings.Contains(body, `name="stage"`) {
			t.Errorf("%s: locked stage drew input", screen)
		}
	}
}

func checkSingleEnumCase(t *testing.T, name string, required bool, values []string, def any, readOnly bool, control string) {
	t.Helper()
	cfg := entity.EntityConfig{
		Table: name,
		Fields: []schema.Field{
			{Name: "title", Type: schema.String, Required: true},
			{Name: "stage", Type: schema.Enum, Required: required, Values: values, Default: def, ReadOnly: readOnly},
		},
	}.WithTimestamps(false)
	x := newTestUI(t, map[string]entity.EntityConfig{name: cfg},
		map[string][]map[string]any{name: {{"id": "row1", "title": "Example", "stage": "only"}}},
		withAPI(map[string]string{name: "/api/" + name}))
	for screen, id := range map[string]string{"record": "row1", "create": ""} {
		body := string(x.ui.Record(name, id).Base("/records").RenderCtx(x.userCtx("/records/"+screen, "", "user1")))
		checkSingleEnumScreen(t, screen, body, control, required)
	}
}

func TestSingleValueEnumFormsRender(t *testing.T) {
	for _, tc := range []struct {
		name         string
		required     bool
		values       []string
		defaultValue any
		readOnly     bool
		control      string
	}{
		{"required_default", true, []string{"only"}, "only", false, "select"},
		{"required_no_default", true, []string{"only"}, nil, false, "select"},
		{"optional", false, []string{"only"}, nil, false, "select"},
		{"two_required", true, []string{"only", "other"}, "only", false, "segmented"},
		{"locked", true, []string{"only"}, "only", true, "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkSingleEnumCase(t, tc.name, tc.required, tc.values, tc.defaultValue, tc.readOnly, tc.control)
		})
	}
}

func TestRequiredEnumKeepsStaleValue(t *testing.T) {
	cfg := entity.EntityConfig{Table: "tasks", Fields: []schema.Field{
		{Name: "status", Type: schema.Enum, Required: true, Values: []string{"a", "b", "c"}},
		{Name: "level", Type: schema.Enum, Required: true, Values: []string{"l1", "l2", "l3", "l4", "l5"}},
	}}
	x := newTestUI(t, map[string]entity.EntityConfig{"tasks": cfg.WithTimestamps(false)},
		map[string][]map[string]any{"tasks": {{"id": "t1", "status": "old", "level": "old"}}},
		withAPI(map[string]string{"tasks": "/api/tasks"}))
	body := string(x.ui.Record("tasks", "t1").Base("/tasks").RenderCtx(x.userCtx("/tasks/t1", "", "u1")))
	for _, name := range []string{"status", "level"} {
		sel := regexp.MustCompile(`(?s)<select[^>]*name="` + name + `"[^>]*>.*?</select>`).FindString(body)
		opts := regexp.MustCompile(`<option[^>]*>`).FindAllString(sel, -1)
		if len(opts) == 0 || !strings.Contains(opts[0], "disabled") || !strings.Contains(opts[0], `value=""`) {
			t.Fatalf("%s: missing disabled empty placeholder", name)
		}
		for _, o := range opts[1:] {
			if strings.Contains(o, "selected") {
				t.Errorf("%s: option selected: %s", name, o)
			}
		}
	}
}

func TestJSONAndCodeInputsAreMono(t *testing.T) {
	docs := entity.EntityConfig{
		Table:   "docs",
		Fields:  []schema.Field{{Name: "body", Type: schema.Text}, {Name: "meta", Type: schema.JSON}, {Name: "src", Type: schema.Text}},
		Display: &entity.DisplayConfig{Fields: map[string]entity.FieldDisplay{"src": {Input: "code"}}},
	}
	x := newTestUI(t, map[string]entity.EntityConfig{"docs": docs.WithTimestamps(false)}, nil, withAPI(map[string]string{"docs": "/api/docs"}))
	h := string(x.ui.Create("docs").Base("/rec/docs").RenderCtx(x.userCtx("/rec/docs/create", "", "u1")))
	if strings.Count(h, "fui-textarea--mono") != 2 || strings.Count(h, `data-hui-json="Enter valid JSON"`) != 1 {
		t.Fatalf("mono/json textarea count wrong")
	}
}

// --- Money, Decimal Step, Timestamp, Uploads, Images, Kind Text ---

func TestMoneyInputHasSymbolAndStep(t *testing.T) {
	body := string(newDealsUI(t).ui.Create("deals").Base("/deals").RenderCtx(newDealsUI(t).userCtx("/deals/create", "", "u1")))
	group := regexp.MustCompile(`(?s)<div[^>]*fui-input-group[^>]*>.*?</div>`).FindString(body)
	if !regexp.MustCompile(`fui-input-group__prepend[^>]*>\$</span>`).MatchString(group) {
		t.Fatal("missing $ prefix")
	}
	tag := tagFor(t, body, "amount")
	for _, want := range []string{`type="number"`, `step="0.01"`, `min="0"`, `required`} {
		if !strings.Contains(tag, want) {
			t.Errorf("amount lacks %s", want)
		}
	}
}

func TestMoneyStepAdmitsStoredValue(t *testing.T) {
	x := newTestUI(t, map[string]entity.EntityConfig{"deals": dealsConfig()},
		map[string][]map[string]any{"deals": {{"id": "d1", "name": "alpha", "amount": "19.995", "fee": "-5"}}},
		withAPI(map[string]string{"deals": "/api/deals"}))
	tag := tagFor(t, string(x.ui.Record("deals", "d1").Base("/deals").RenderCtx(x.userCtx("/deals/d1", "", "u1"))), "amount")
	if !strings.Contains(tag, `value="19.995"`) || !strings.Contains(tag, `step="0.001"`) {
		t.Errorf("amount = %s", tag)
	}
}

func TestMoneyCellPrintsAmount(t *testing.T) {
	x := newDealsUI(t)
	h := listHTML(t, x.ui.List("deals"), x.userCtx("/deals", "", "u1"))
	if !strings.Contains(h, "$1,234.50") || !strings.Contains(h, "-$5.00") {
		t.Errorf("money cells missing")
	}
}

func TestMoneyLockedFieldKeepsLabel(t *testing.T) {
	x := newDealsUI(t)
	row := regexp.MustCompile(`(?s)<dl[^>]*fui-detail-list--stacked.*?</dl>`).FindString(string(x.ui.Record("deals", "d1").Base("/deals").RenderCtx(x.userCtx("/deals/d1", "", "u1"))))
	if !strings.Contains(row, ">Fee<") || !strings.Contains(row, "-$5.00") {
		t.Fatalf("locked fee wrong: %s", row)
	}
}

func TestMoneySymbolFromCatalog(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("en", "ui.entity.currency", i18n.Message{Text: "€"})
	x := newDealsUI(t, withTranslator(i18n.NewTranslator(cat, "en")))
	if h := listHTML(t, x.ui.List("deals"), x.userCtx("/deals", "", "u1")); !strings.Contains(h, "€1,234.50") || strings.Contains(h, "$1,234.50") {
		t.Error("currency symbol override failed")
	}
}

func TestMoneyFormatsText(t *testing.T) {
	ctx := context.Background()
	for in, want := range map[string]string{"0": "$0.00", "-1234": "-$1,234.00", "1.00": "$1.00", "n/a": "n/a", "--5": "--5", "-+5": "-+5"} {
		if got := money(ctx, in); got != want {
			t.Errorf("money(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFormatsFollowLocale(t *testing.T) {
	fr := i18n.WithContext(context.Background(), i18n.Locale{Tag: "fr"})
	en := context.Background()
	at := time.Date(2026, 3, 5, 14, 5, 0, 0, time.UTC)
	for _, tc := range []struct{ got, want string }{
		{decimal(fr, schema.Field{Type: schema.Decimal}, "1234.5"), "1\u202f234,50"},
		{decimal(en, schema.Field{Type: schema.Decimal}, "12345678901234567.891"), "12,345,678,901,234,567.891"},
		{money(fr, "-1234"), "-$1\u202f234,00"},
		{formatDate(en, at, false), "Mar 5, 2026"},
		{formatDate(fr, at, false), "5 mars 2026"},
		{formatDate(fr, "2026-03-05 14:05:00", true), "5 mars 2026, 14:05"},
		{formatDate(en, "not a date", true), "not a date"},
	} {
		if tc.got != tc.want {
			t.Errorf("got %q want %q", tc.got, tc.want)
		}
	}
}

func TestBuiltinKindRefusesWrongType(t *testing.T) {
	for kind, typ := range map[string]schema.FieldType{"money": schema.String, "email": schema.Int} {
		cfg := entity.EntityConfig{Fields: fields(schema.Field{Name: "v", Type: typ}), Exposure: &entity.ExposureConfig{Public: true}, Display: &entity.DisplayConfig{Fields: map[string]entity.FieldDisplay{"v": {Input: kind}}}}
		if _, err := New(newTestHost(t, map[string]entity.EntityConfig{"things": cfg}, nil).host, Extensions{}); err == nil || !strings.Contains(err.Error(), "does not fit") {
			t.Errorf("%s on %v: err = %v", kind, typ, err)
		}
	}
	cfg := entity.EntityConfig{Fields: fields(schema.Field{Name: "v", Type: schema.String}), Exposure: &entity.ExposureConfig{Public: true}, Display: &entity.DisplayConfig{Fields: map[string]entity.FieldDisplay{"v": {Input: "money"}}}}
	if _, err := New(newTestHost(t, map[string]entity.EntityConfig{"things": cfg}, nil).host, Extensions{Kinds: map[string]Kind{"money": {Input: func(InputContext) render.HTML { return "" }}}}); err != nil {
		t.Errorf("app money kind refused: %v", err)
	}
}

func TestKindUsesDisplayLabel(t *testing.T) {
	x := newDealsUI(t)
	body := string(x.ui.Create("deals").Base("/deals").RenderCtx(x.userCtx("/deals/create", "", "u1")))
	label := regexp.MustCompile(`<label[^>]*\bfor="eui-f-amount"[^>]*>[^<]*`).FindString(body)
	if !strings.HasSuffix(label, ">Deal value") || !strings.Contains(body, "Before tax") {
		t.Errorf("kind label/help wrong: %q", label)
	}
}

func priceUI(t *testing.T, raw, kind, stored string) *testUI {
	t.Helper()
	return newTestUI(t, map[string]entity.EntityConfig{"coins": {
		Fields:   fields(schema.Field{Name: "price", Type: schema.Decimal, RawType: raw}),
		Display:  &entity.DisplayConfig{Fields: map[string]entity.FieldDisplay{"price": {Input: kind}}},
		Exposure: &entity.ExposureConfig{Public: true},
	}}, map[string][]map[string]any{"coins": {{"id": "c1", "price": stored}}}, withAPI(map[string]string{"coins": "/api/coins"}))
}

func priceStep(t *testing.T, body string) string {
	t.Helper()
	_, rest, ok := strings.Cut(inputTag(t, body, "price"), `step="`)
	if !ok {
		t.Fatalf("no step attr")
	}
	step, _, _ := strings.Cut(rest, `"`)
	return step
}

func checkDecimalStepCase(t *testing.T, raw, kind, step, finer string) {
	t.Helper()
	x := priceUI(t, raw, kind, "7")
	ctx := x.userCtx("/coins/create", "", "u1")
	if priceStep(t, string(x.ui.Create("coins").RenderCtx(ctx))) != step || priceStep(t, string(x.ui.Record("coins", "c1").RenderCtx(ctx))) != step {
		t.Errorf("column %q kind %q: step != %s", raw, kind, step)
	}
	if w := createMultipart(t, x, "coins", map[string]string{"price": step}); w.Code != http.StatusCreated {
		t.Errorf("column %q refused %s: %d", raw, step, w.Code)
	}
	if finer != "" && createMultipart(t, x, "coins", map[string]string{"price": finer}).Code != http.StatusBadRequest {
		t.Errorf("column %q accepted finer %s", raw, finer)
	}
}

func TestDecimalStepIsTheColumnScale(t *testing.T) {
	for _, tc := range []struct{ raw, kind, step, finer string }{
		{"", "", "0.0001", "0.00001"}, {"NUMERIC(20,8)", "", "0.00000001", "0.000000001"},
		{"NUMERIC(10,2)", "", "0.01", "0.001"}, {"decimal( 12 , 0 )", "", "1", "0.1"},
		{"NUMERIC(10)", "", "1", "0.1"}, {"NUMERIC(30,18)", "", "0.000000000000000001", ""},
		{"NUMERIC", "", "0.000000001", ""}, {"NUMERIC(12,0)", "money", "1", "0.01"}, {"NUMERIC(20,8)", "money", "0.01", ""},
	} {
		checkDecimalStepCase(t, tc.raw, tc.kind, tc.step, tc.finer)
	}
}

func TestDecimalStepReachesTheColumnFromMin(t *testing.T) {
	if got := numberStep(schema.Field{Name: "price", Type: schema.Decimal, RawType: "NUMERIC(10,2)", Min: fptr(0.005)}, "7.25"); got != 0.001 {
		t.Errorf("step = %g, want 0.001", got)
	}
	if got := numberStep(schema.Field{Type: schema.Decimal, RawType: "NUMERIC(1000,400)"}, ""); got <= 0 {
		t.Errorf("400-digit scale step = %g", got)
	}
}

func TestDecimalShowsEveryDigitTheColumnHolds(t *testing.T) {
	for column, small := range map[string]string{"NUMERIC(30,18)": "0.000000000000000001", "NUMERIC(3,5)": "0.00123"} {
		x := priceUI(t, column, "", small)
		if !strings.Contains(listHTML(t, x.ui.List("coins"), x.userCtx("/coins", "", "u1")), small) {
			t.Errorf("%s rounded %s", column, small)
		}
	}
}

func TestTimestampInputIsUTC(t *testing.T) {
	f := schema.Field{Name: "at", Type: schema.Timestamp}
	plus2 := time.FixedZone("plus2", 2*3600)
	for _, tc := range []struct {
		in   any
		want string
	}{
		{time.Date(2026, 10, 27, 12, 0, 0, 0, plus2), "2026-10-27T10:00"},
		{time.Date(2026, 10, 27, 12, 0, 30, 0, plus2), "2026-10-27T10:00:30"},
		{"2026-10-27T12:00:00+02:00", "2026-10-27T10:00"},
		{"2026-10-27T10:00:00.000000Z", "2026-10-27T10:00"},
		{"2026-10-27T10:00:30.000000Z", "2026-10-27T10:00:30"},
		{"2026-10-27T10:00", "2026-10-27T10:00"},
		{"not a time", ""},
	} {
		if got := fieldtext.TimestampInput(fieldtext.Form(f, tc.in)); got != tc.want {
			t.Errorf("%v = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestPGTimestampFormRoundTrip(t *testing.T) {
	db := pgtest.DB(t)
	for _, q := range []string{`SET TIME ZONE 'Asia/Kolkata'`, `CREATE TABLE things (id SERIAL PRIMARY KEY, occurred_at TIMESTAMPTZ)`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	f := schema.Field{Name: "occurred_at", Type: schema.Timestamp}
	ent := entity.Define("things", entity.EntityConfig{
		Table: "things", Fields: []schema.Field{{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement}, f}, Exposure: &entity.ExposureConfig{Public: true},
	}.WithTimestamps(false))
	ent.SetDB(db)
	ch := crud.NewCrudHandler(ent, db)
	ctx := asUser(context.Background(), "u1")
	row, err := ch.CreateOne(ctx, map[string]any{"occurred_at": "2026-10-27T10:00"})
	if err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprint(row["id"])
	for range 2 {
		got, err := ch.GetOne(ctx, id, nil)
		if err != nil {
			t.Fatal(err)
		}
		shown := fieldtext.TimestampInput(fieldtext.Form(f, (&meta{}).rowValue(got, "occurred_at")))
		if shown != "2026-10-27T10:00" {
			t.Fatalf("shown = %q", shown)
		}
		if _, err := ch.UpdateOne(ctx, id, map[string]any{"occurred_at": shown}); err != nil {
			t.Fatal(err)
		}
	}
	var stored time.Time
	if err := db.QueryRow(`SELECT occurred_at FROM things WHERE id = $1`, id).Scan(&stored); err != nil || !stored.Equal(time.Date(2026, 10, 27, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("stored = %s (%v)", stored, err)
	}
}

func TestUploadFieldsWithStorage(t *testing.T) {
	x := uploadsUI(t, true)
	body := string(x.ui.Record("products", "p1").RenderCtx(x.ctx("/products/p1", "")))
	for _, want := range []string{`type="file"`, `name="photo"`, `accept="image/png,image/jpeg,image/gif,image/webp"`, `name="manual"`, `src="/uploads/uploads/products/photo/drill.png"`, `href="/uploads/uploads/products/manual/drill%20guide.pdf"`} {
		if !strings.Contains(body, want) {
			t.Errorf("record missing %q", want)
		}
	}
	if strings.Contains(body, `value="uploads/products/photo/drill.png"`) || !strings.Contains(listHTML(t, x.ui.List("products"), x.ctx("/products", "")), `src="/uploads/uploads/products/photo/drill.png"`) {
		t.Error("upload field or list thumbnail wrong")
	}
}

func TestUploadFieldsWithoutStorage(t *testing.T) {
	x := uploadsUI(t, false)
	if strings.Contains(string(x.ui.Record("products", "p1").RenderCtx(x.ctx("/products/p1", ""))), `type="file"`) {
		t.Error("drew file input without storage")
	}
}

func TestUploadFileHrefRefusesEscapes(t *testing.T) {
	x := uploadsUI(t, true)
	for _, key := range []string{"../etc/passwd", "javascript:alert(1)", "a/../../b"} {
		if got := x.ui.fileHref(key); got != "" {
			t.Errorf("fileHref(%q) = %q", key, got)
		}
	}
	if got := x.ui.fileHref("https://cdn.example.com/a.png"); got != "https://cdn.example.com/a.png" {
		t.Errorf("absolute URL = %q", got)
	}
}

func TestUploadFieldTranslated(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("de", i18nui.FileUploadDropSingle.Key(), i18n.Message{Text: "DATEI HIER ABLEGEN"})
	x := uploadsUI(t, true, withTranslator(i18n.NewTranslator(cat, "en")))
	if body := string(x.ui.Record("products", "p1").RenderCtx(i18n.WithContext(x.ctx("/products/p1", ""), i18n.Locale{Tag: "de"}))); !strings.Contains(body, "DATEI HIER ABLEGEN") {
		t.Fatal("upload prompt not translated")
	}
}

func photosUI(t *testing.T) *testUI {
	return newTestUI(t,
		map[string]entity.EntityConfig{"products": {Fields: fields(schema.Field{Name: "name", Type: schema.String, Required: true}, schema.Field{Name: "photo", Type: schema.Image}), Exposure: &entity.ExposureConfig{Public: true}}},
		map[string][]map[string]any{"products": {{"id": "p1", "name": "Drill", "photo": "/img/drill.png"}, {"id": "p2", "name": "Saw", "photo": "javascript:alert(1)"}}},
		withAPI(map[string]string{"products": "/api/products"}))
}

func TestImageFieldDrawsAThumbnail(t *testing.T) {
	x := photosUI(t)
	list := listHTML(t, x.ui.List("products"), x.ctx("/products", ""))
	if !strings.Contains(list, `data-cui-comp="ui-thumbnail"`) || !strings.Contains(list, `src="/img/drill.png"`) || strings.Contains(list, ">/img/drill.png<") {
		t.Fatal("list thumbnail wrong")
	}
	if record := string(x.ui.Record("products", "p1").RenderCtx(x.ctx("/products/p1", ""))); !strings.Contains(record, "fui-thumbnail--lg") || !strings.Contains(record, `name="photo"`) {
		t.Error("record image preview missing")
	}
}

func TestCreateStartsAtDefaults(t *testing.T) {
	x := newTestUI(t, map[string]entity.EntityConfig{"products": {Fields: fields(
		schema.Field{Name: "name", Type: schema.String, Required: true},
		schema.Field{Name: "category", Type: schema.Enum, Values: []string{"tools", "parts", "spares"}, Default: "parts"},
		schema.Field{Name: "qty", Type: schema.Int, Default: 3},
	), Exposure: &entity.ExposureConfig{Public: true}}}, nil, withAPI(map[string]string{"products": "/api/products"}))
	if body := string(x.ui.Create("products").RenderCtx(x.ctx("/products/create", ""))); !strings.Contains(body, `selected="" value="parts"`) || !strings.Contains(body, `value="3"`) {
		t.Fatal("defaults ignored")
	}
	if body := string(x.ui.Create("products").RenderCtx(x.ctx("/products/create", "?prefill_category=spares"))); !strings.Contains(body, `selected="" value="spares"`) {
		t.Fatal("prefill lost to default")
	}
}

func TestImageFieldRefusesUnsafeURL(t *testing.T) {
	x := photosUI(t)
	if strings.Contains(listHTML(t, x.ui.List("products"), x.ctx("/products", "")), "javascript:") || strings.Contains(string(x.ui.Record("products", "p2").RenderCtx(x.ctx("/products/p2", ""))), `src="javascript:`) {
		t.Fatal("SECURITY: javascript: image URL rendered")
	}
}

func TestKindTextInTextSlots(t *testing.T) {
	shout := func(cc CellContext) render.HTML {
		return render.HTML("<strong>" + fieldtext.Cell(cc.Value) + "</strong>")
	}
	for _, c := range []struct {
		name, title, want string
		kind              Kind
	}{
		{"kind with Text", "name", ">Deal alpha<", Kind{Cell: shout, Text: func(cc CellContext) string { return "Deal " + fieldtext.Cell(cc.Value) }}},
		{"kind without Text", "name", ">alpha<", Kind{Cell: shout}},
		{"built-in money", "amount", ">$1,234.50<", Kind{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := dealsConfig()
			cfg.Display.TitleFields = []string{c.title}
			ext := Extensions{}
			if c.kind.Cell != nil {
				cfg.Display.Fields["name"] = entity.FieldDisplay{Input: "shout"}
				ext.Kinds = map[string]Kind{"shout": c.kind}
			}
			x := newTestUIExt(t, map[string]entity.EntityConfig{"deals": cfg},
				map[string][]map[string]any{"deals": {{"id": "d1", "name": "alpha", "amount": "1234.5", "fee": "-5"}}},
				ext, withAPI(map[string]string{"deals": "/api/deals"}))
			for _, as := range []string{"table", "cards"} {
				body := string(x.ui.List("deals").Key(as).Base("/deals").Columns(c.title).As(as).RenderCtx(x.userCtx("/deals", "", "u1")))
				if strings.Contains(body, "&lt;") || !strings.Contains(body, c.want) {
					t.Errorf("%s failed", as)
				}
			}
		})
	}
}

func TestEmptyLinkLabelDraws(t *testing.T) {
	for _, title := range []string{"name", "amount"} {
		t.Run(title, func(t *testing.T) {
			cfg := dealsConfig()
			cfg.Display.TitleFields = []string{title}
			x := newTestUIExt(t, map[string]entity.EntityConfig{"deals": cfg},
				map[string][]map[string]any{"deals": {{"id": "d1", "name": "", "amount": "", "fee": "-5"}}},
				Extensions{}, withAPI(map[string]string{"deals": "/api/deals"}))
			if !strings.Contains(string(x.ui.List("deals").Base("/deals").Columns(title, "fee").RenderCtx(x.userCtx("/deals", "", "u1"))), `href="/deals/d1"`) {
				t.Errorf("empty %s drew no record link", title)
			}
		})
	}
}

// --- Validation, Wire Names & Browser E2E ---

func assertTagContains(t *testing.T, body, name string, wants ...string) {
	t.Helper()
	tag := tagFor(t, body, name)
	for _, w := range wants {
		if !strings.Contains(tag, w) {
			t.Errorf("%s lacks %s: %s", name, w, tag)
		}
	}
}

func TestExactKindsCarryAutocomplete(t *testing.T) {
	cfg := entity.EntityConfig{
		Table:  "people",
		Fields: []schema.Field{{Name: "mail", Type: schema.String}, {Name: "phone", Type: schema.String}, {Name: "home", Type: schema.String}, {Name: "tint", Type: schema.String}},
		Display: &entity.DisplayConfig{Singular: "Person", Plural: "People", TitleFields: []string{"mail"}, Fields: map[string]entity.FieldDisplay{
			"mail": {Input: "email"}, "phone": {Input: "tel"}, "home": {Input: "url"}, "tint": {Input: "color"},
		}},
	}
	x := newTestUI(t, map[string]entity.EntityConfig{"people": cfg.WithTimestamps(false)}, nil, withAPI(map[string]string{"people": "/api/people"}))
	body := string(x.ui.Create("people").Base("/rec/people").RenderCtx(x.userCtx("/rec/people/create", "", "u1")))
	for name, kind := range map[string]string{"mail": "email", "phone": "tel", "home": "url"} {
		assertTagContains(t, body, name, `type="`+kind+`"`, `autocomplete="`+kind+`"`, `spellcheck="false"`, `autocapitalize="off"`)
	}
	if tag := tagFor(t, body, "tint"); strings.Contains(tag, "autocomplete=") || strings.Contains(tag, "spellcheck=") {
		t.Errorf("color has autocomplete/spellcheck: %s", tag)
	}
}

func TestRecordFormCarriesSchemaValidation(t *testing.T) {
	contacts := entity.EntityConfig{
		Table: "contacts",
		Fields: []schema.Field{
			{Name: "code", Type: schema.String, Required: true, Min: fptr(2), Max: fptr(10), Pattern: "[A-Z]{2}"},
			{Name: "bio", Type: schema.Text, Min: fptr(10.5), Max: fptr(500)},
			{Name: "email", Type: schema.String, Required: true, Max: fptr(120)},
			{Name: "site", Type: schema.String, Pattern: "(?i)^https"},
			{Name: "age", Type: schema.Int, Min: fptr(0), Max: fptr(130)},
		},
		Display: &entity.DisplayConfig{Singular: "Contact", Plural: "Contacts", TitleFields: []string{"code"}, Fields: map[string]entity.FieldDisplay{"email": {Input: "email"}}},
	}
	x := newTestUI(t, map[string]entity.EntityConfig{"contacts": contacts.WithTimestamps(false)}, nil, withAPI(map[string]string{"contacts": "/api/contacts"}))
	body := string(x.ui.Create("contacts").Base("/rec/contacts").RenderCtx(x.userCtx("/rec/contacts/create", "", "u1")))
	assertTagContains(t, body, "code", `required`, `pattern="[\s\S]*(?:[A-Z]{2})[\s\S]*"`)
	assertTagContains(t, body, "email", `type="email"`, `required`)
	assertTagContains(t, body, "age", `min="0"`, `max="130"`)
	for _, name := range []string{"code", "bio", "email"} {
		if tag := tagFor(t, body, name); strings.Contains(tag, "minlength=") || strings.Contains(tag, "maxlength=") {
			t.Errorf("%s carries UTF-16 length limits", name)
		}
	}
	if strings.Contains(tagFor(t, body, "site"), "pattern=") {
		t.Error("Go-only pattern reached browser")
	}
	if !strings.Contains(regexp.MustCompile(`<label[^>]*\bfor="eui-f-email"[^>]*>`).FindString(body), "data-required") {
		t.Error("email label missing data-required")
	}
}

func jsString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s) + `"`
}

func TestPatternAttrMatchesLikeTheServer(t *testing.T) {
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	const pattern = `[A-Z]{2}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!doctype html><input id="f" pattern="` + patternAttr(pattern)["pattern"] + `">`))
	}))
	defer srv.Close()
	ctx := chromedptest.Context(t)
	if err := chromedp.Do(ctx, chromedp.Navigate(srv.URL)); err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(pattern)
	for _, v := range []string{"AB", "xxABxx", "ab", "A", "a\nAB", ""} {
		var ok bool
		js := `(() => { const f = document.getElementById("f"); f.value = ` + jsString(v) + `; return f.validity.valid; })()`
		if err := chromedp.Do(ctx, chromedptest.EvalInto(js, &ok)); err != nil {
			t.Fatal(err)
		}
		if want := v == "" || re.MatchString(v); ok != want {
			t.Errorf("%q: browser valid=%v, server=%v", v, ok, want)
		}
	}
}

func recordWireErrorURL(t *testing.T, field schema.Field, jsonCase crud.JSONCase) string {
	t.Helper()
	cfg := entity.EntityConfig{Table: "authors", Fields: []schema.Field{field}}.WithTimestamps(false)
	x := newTestUI(t, map[string]entity.EntityConfig{"authors": cfg}, nil, withAPI(map[string]string{"authors": "/api/authors"}))
	ch, err := x.host.Crud(x.host.reg.ents["authors"])
	if err != nil {
		t.Fatal(err)
	}
	ch.WithJSONCase(jsonCase)
	body := x.ui.Create("authors").Base("/authors").RenderCtx(x.userCtx("/authors/create", "", "user"))
	js, err := runtime.RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/authors", func(w http.ResponseWriter, r *http.Request) {
		ch.Create().ServeHTTP(w, r.WithContext(asUser(r.Context(), "user")))
	})
	mux.HandleFunc("/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, js)
	})
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		mod, ok := runtime.Module(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, mod)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<!doctype html><body>"+string(body)+`<script src="/runtime.js"></script>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestRecordWireErrorsReachControls(t *testing.T) {
	for _, sc := range []struct {
		name     string
		field    schema.Field
		jsonCase crud.JSONCase
		wire     string
	}{
		{"explicit", schema.Field{Name: "author_name", WireName: "author", Type: schema.String, Min: fptr(2)}, crud.CaseCamel, "author"},
		{"camel_digits", schema.Field{Name: "address_line_1", Type: schema.String, Min: fptr(2)}, crud.CaseCamel, "addressLine1"},
		{"snake_digits", schema.Field{Name: "address_line_1", Type: schema.String, Min: fptr(2)}, crud.CaseSnake, "address_line_1"},
		{"explicit_column", schema.Field{Name: "address_line_1", WireName: "address_line_1", Type: schema.String, Min: fptr(2)}, crud.CaseCamel, "address_line_1"},
	} {
		t.Run(sc.name, func(t *testing.T) {
			var state struct {
				Name    string `json:"name"`
				Invalid string `json:"invalid"`
				Message string `json:"message"`
			}
			id := "eui-f-" + sc.field.Name
			if err := chromedp.Do(chromedptest.Context(t), chromedp.Navigate(recordWireErrorURL(t, sc.field, sc.jsonCase)),
				chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`const input = document.getElementById(%q); input.value = 'x'; const form = input.form; form.noValidate = true; form.requestSubmit();`, id)),
				chromedp.Poll[chromedp.Void](`!!window.__gofastr.loadedModules.formerrors`),
				chromedptest.EvalInto(fmt.Sprintf(`(() => { const input = document.getElementById(%q); return {name: input.name, invalid: input.getAttribute('aria-invalid') || '', message: input.closest('[data-hui-field]').querySelector('[data-hui-field-error]')?.textContent || ''}; })()`, id), &state),
			); err != nil {
				t.Fatal(err)
			}
			if state.Name != sc.wire || state.Invalid != "true" || state.Message == "" {
				t.Fatalf("got %+v, want name=%q invalid=true", state, sc.wire)
			}
		})
	}
}

func TestRecordWireConditionalNames(t *testing.T) {
	for _, sc := range []struct {
		name, wireName, wantName string
		jsonCase                 crud.JSONCase
	}{
		{"explicit", "active", "active", crud.CaseCamel},
		{"camel_digits", "", "isEnabled1", crud.CaseCamel},
		{"snake_digits", "", "is_enabled_1", crud.CaseSnake},
	} {
		t.Run(sc.name, func(t *testing.T) {
			cfg := entity.EntityConfig{
				Table:   "authors",
				Fields:  []schema.Field{{Name: "is_enabled_1", WireName: sc.wireName, Type: schema.Bool}, {Name: "author_name", WireName: "author", Type: schema.String}},
				Display: &entity.DisplayConfig{Fields: map[string]entity.FieldDisplay{"author_name": {ShowWhen: "is_enabled_1 = true"}}},
			}.WithTimestamps(false)
			x := newTestUI(t, map[string]entity.EntityConfig{"authors": cfg}, nil, withAPI(map[string]string{"authors": "/api/authors"}))
			ch, err := x.host.Crud(x.host.reg.ents["authors"])
			if err != nil {
				t.Fatal(err)
			}
			ch.WithJSONCase(sc.jsonCase)
			body := string(x.ui.Create("authors").Base("/authors").RenderCtx(x.userCtx("/authors/create", "", "user")))
			for _, attr := range []string{`name="` + sc.wantName + `"`, `name="author"`, `data-hui-when="` + sc.wantName + `"`, `id="eui-f-is_enabled_1"`} {
				if !strings.Contains(body, attr) {
					t.Errorf("missing %s", attr)
				}
			}
		})
	}
}

func TestBoolCardsUseLocale(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("fr", i18nui.EntityYes.Key(), i18n.Message{Text: "Oui"})
	cat.Set("fr", i18nui.EntityNo.Key(), i18n.Message{Text: "Non"})
	tr := i18n.NewTranslator(cat, "en")
	cfg := entity.EntityConfig{
		Fields:   []schema.Field{{Name: "name", Type: schema.String}, {Name: "active", Type: schema.Bool}},
		Exposure: &entity.ExposureConfig{Public: true},
		Display:  &entity.DisplayConfig{Card: &entity.CardFields{Title: "name", Subtitle: "active", Meta: []string{"active"}}},
	}.WithTimestamps(false)
	x := newTestUI(t, map[string]entity.EntityConfig{"flags": cfg}, map[string][]map[string]any{"flags": {
		{"id": "unset", "name": "Unset"}, {"id": "off", "name": "Off", "active": false}, {"id": "on", "name": "On", "active": true},
	}}, withTranslator(tr))
	ctx := i18n.WithTranslator(i18n.WithContext(x.ctx("/flags", ""), i18n.Locale{Tag: "fr"}), tr)
	body := listHTML(t, x.ui.List("flags").Base("/flags").As("cards"), ctx)
	m, err := x.ui.meta("flags")
	if err != nil {
		t.Fatal(err)
	}
	for _, sc := range []struct {
		v    any
		want string
	}{{nil, ""}, {false, "Non"}, {true, "Oui"}, {"0", "Non"}, {"1", "Oui"}} {
		if got := x.ui.plainText(ctx, &listState{m: m}, labelResolver{}, schema.Field{Type: schema.Bool, Name: "active"}, map[string]any{"active": sc.v}, "active"); got != sc.want {
			t.Errorf("%v = %q, want %q", sc.v, got, sc.want)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, "<!doctype html><body>"+body)
	}))
	t.Cleanup(srv.Close)
	var text string
	if err := chromedp.Do(chromedptest.Context(t), chromedp.Navigate(srv.URL), chromedptest.Into(&text, chromedp.Text("body"))); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "Active: Oui") || !strings.Contains(text, "Active: Non") || strings.Contains(text, "true") || strings.Contains(text, "false") {
		t.Fatalf("card text not localized: %s", text)
	}
}

func TestRecordInputsKeepRuneSizedText(t *testing.T) {
	cfg := entity.EntityConfig{
		Table: "texts",
		Fields: []schema.Field{
			{Name: "title", Type: schema.String, Min: fptr(2), Max: fptr(2)},
			{Name: "body", Type: schema.Text, Min: fptr(2), Max: fptr(2)},
			{Name: "markdown", Type: schema.Text, Min: fptr(2), Max: fptr(2)},
			{Name: "code", Type: schema.Text, Min: fptr(2), Max: fptr(2)},
		},
		Display: &entity.DisplayConfig{Fields: map[string]entity.FieldDisplay{"markdown": {Input: "markdown"}, "code": {Input: "code"}}},
	}
	x := newTestUI(t, map[string]entity.EntityConfig{"texts": cfg.WithTimestamps(false)}, nil, withAPI(map[string]string{"texts": "/api/texts"}))
	body := x.ui.Create("texts").Base("/texts").RenderCtx(x.userCtx("/texts/create", "", "user"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<!doctype html><body>"+string(body))
	}))
	defer srv.Close()
	ctx := chromedptest.Context(t)
	if err := chromedp.Do(ctx, chromedp.Navigate(srv.URL)); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"title", "body", "markdown", "code"} {
		var val string
		if err := chromedp.Do(ctx, chromedp.SendKeys(chromedp.CSS(`[name="`+name+`"]`), "🙂🙂"), chromedptest.EvalInto(`document.querySelector('[name="`+name+`"]').value`, &val)); err != nil || val != "🙂🙂" {
			t.Errorf("%s = %q (%v)", name, val, err)
		}
	}
}

// --- Shared Composite Key, Duplicate & Sweep Helpers ---

func enrollmentsUI(t *testing.T) *testUI {
	t.Helper()
	installOwnerExtractor(t)
	return newTestUI(t,
		map[string]entity.EntityConfig{"enrollments": {
			PrimaryKey: []string{"student_id", "course_id"},
			Fields: fields(
				schema.Field{Name: "student_id", Type: schema.String, Required: true},
				schema.Field{Name: "course_id", Type: schema.String, Required: true},
				schema.Field{Name: "grade", Type: schema.String},
			),
			Exposure: &entity.ExposureConfig{Public: true},
		}},
		map[string][]map[string]any{"enrollments": {
			{"student_id": "s1", "course_id": "c1", "grade": "A"},
			{"student_id": "s1", "course_id": "c2", "grade": "B"},
			{"student_id": "a/b", "course_id": "c1", "grade": "C"},
		}},
		withAPI(map[string]string{"enrollments": "/api/enrollments"}),
		withSingleConn(),
	)
}

func postBulkTo(t *testing.T, x *testUI, name string, ctx context.Context, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/"+name+"/_bulk", strings.NewReader(string(raw))).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	x.ui.BulkHandler(name).ServeHTTP(rec, req)
	return rec
}

func getExportOf(t *testing.T, x *testUI, name string, ctx context.Context, query string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/"+name+"/_export.csv?"+query, nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	x.ui.ExportHandler(name).ServeHTTP(rec, req)
	return rec
}

func withDDL(stmts ...string) testUIOption {
	return func(x *testUI) {
		for _, s := range stmts {
			if _, err := x.db.Exec(s); err != nil {
				x.tb.Fatalf("ddl %q: %v", s, err)
			}
		}
	}
}

func duplicateForm(x *testUI, name, id string) string {
	return string(x.ui.Create(name).RenderCtx(x.userCtx("/"+name+"/create", "?duplicate="+id, "u1")))
}

func inputTag(t *testing.T, body, name string) string {
	t.Helper()
	tag := regexp.MustCompile(`<(?:input|textarea)[^>]*name="` + name + `"[^>]*>[^<]*`).FindString(body)
	if tag == "" {
		t.Fatalf("no control named %s:\n%s", name, body)
	}
	return tag
}

func createMultipart(t *testing.T, x *testUI, name string, values map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	ch, err := x.host.Crud(x.host.reg.ents[name])
	if err != nil {
		t.Fatal(err)
	}
	var mp bytes.Buffer
	mw := multipart.NewWriter(&mp)
	for k, v := range values {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/"+name, &mp)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	w := httptest.NewRecorder()
	ch.Create()(w, r.WithContext(handler.SetUser(r.Context(), &testUser{id: "u1"})))
	return w
}

func memoMaskedWhenUndated(t *testing.T, x *testUI) {
	t.Helper()
	ch, err := x.host.Crud(mustEntity(t, x, "invoices"))
	if err != nil {
		t.Fatal(err)
	}
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterGet, func(_ context.Context, data any) error {
		if p, ok := data.(*hook.GetPayload); ok && p.Result != nil &&
			fieldtext.Cell(p.Result["issued_on"]) == "" && fieldtext.Cell(p.Result["issuedOn"]) == "" {
			p.Result["memo"] = "****"
		}
		return nil
	})
}

// --- Composite Keys & Foreign Keys ---

func TestCompositeListLinksKeyTuple(t *testing.T) {
	x := enrollmentsUI(t)
	html := listHTML(t, x.ui.List("enrollments").Base("/enrollments"), x.userCtx("/enrollments", "", "u1"))
	for _, want := range []string{`href="/enrollments/s1/c1"`, `href="/enrollments/s1/c2"`, `href="/enrollments/a%2Fb/c1"`} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %s", want)
		}
	}
}

func TestCompositeRecordReadsByTuple(t *testing.T) {
	x := enrollmentsUI(t)
	id := entity.JoinKey([]string{"a/b", "c1"})
	html := string(x.ui.Record("enrollments", id).Base("/enrollments").RenderCtx(x.userCtx("/enrollments/a%2Fb/c1", "", "u1")))
	if (!strings.Contains(html, `value="C"`) && !strings.Contains(html, ">C<")) ||
		strings.Contains(html, `name="student_id"`) || strings.Contains(html, `name="course_id"`) ||
		!strings.Contains(html, "/api/enrollments/a%2Fb/c1") {
		t.Errorf("composite record read/form wrong:\n%s", html)
	}
}

func TestCompositeRecordDefaultBase(t *testing.T) {
	x := enrollmentsUI(t)
	id := entity.JoinKey([]string{"s1", "c1"})
	var want string
	for _, p := range []string{"/enrollments/s1/c1", "/enrollments/s1/c1/"} {
		got := string(x.ui.Record("enrollments", id).Delete().Duplicate().RenderCtx(x.userCtx(p, "", "u1")))
		want = string(x.ui.Record("enrollments", id).Delete().Duplicate().Base("/enrollments").RenderCtx(x.userCtx(p, "", "u1")))
		if got != want {
			t.Errorf("%s default base differs", p)
		}
	}
	if !strings.Contains(want, `"/enrollments/create?`) {
		t.Error("missing base-derived create link")
	}
}

func TestRootBaseLinksOneSlash(t *testing.T) {
	x := enrollmentsUI(t)
	list := listHTML(t, x.ui.List("enrollments").Base("/"), x.userCtx("/", "", "u1"))
	id := entity.JoinKey([]string{"s1", "c1"})
	ctx := x.userCtx("/s1/c1", "", "u1")
	for name, html := range map[string]string{
		"list":         list,
		"record":       string(x.ui.Record("enrollments", id).Delete().Duplicate().Base("/").RenderCtx(ctx)),
		"default base": string(x.ui.Record("enrollments", id).Delete().Duplicate().RenderCtx(ctx)),
	} {
		if strings.Contains(html, `"//`) {
			t.Errorf("%s linked doubled slash", name)
		}
	}
	if !strings.Contains(list, `href="/s1/c1"`) {
		t.Error("root list missing /s1/c1")
	}
}

func TestCompositeCreateSetsKeyColumns(t *testing.T) {
	x := enrollmentsUI(t)
	html := string(x.ui.Create("enrollments").Base("/enrollments").RenderCtx(x.userCtx("/enrollments/create", "", "u1")))
	for _, want := range []string{`name="student_id"`, `name="course_id"`, `name="grade"`} {
		if !strings.Contains(html, want) {
			t.Errorf("create missing %s", want)
		}
	}
}

func TestCompositeCreatePrefillsKey(t *testing.T) {
	x := enrollmentsUI(t)
	if html := string(x.ui.Create("enrollments").Base("/enrollments").RenderCtx(x.userCtx("/enrollments/create", "?prefill_student_id=s9", "u1"))); !strings.Contains(html, `value="s9"`) {
		t.Error("create dropped key prefill")
	}
}

func TestCompositeDuplicateBlanksKey(t *testing.T) {
	x := enrollmentsUI(t)
	html := string(x.ui.Create("enrollments").Base("/enrollments").RenderCtx(x.userCtx("/enrollments/create", "?duplicate=s1%2Fc2", "u1")))
	if !strings.Contains(html, `value="B"`) || strings.Contains(html, `value="s1"`) || strings.Contains(html, `value="c2"`) {
		t.Error("composite duplicate copied key or lost grade")
	}
}

func TestCompositeBulkDeleteByTuple(t *testing.T) {
	x := enrollmentsUI(t)
	ids := []string{entity.JoinKey([]string{"s1", "c2"}), entity.JoinKey([]string{"a/b", "c1"})}
	if rec := postBulkTo(t, x, "enrollments", bulkCtx("u1", nil), map[string]any{"action": "delete", "scope": "selected", "ids": ids}); rec.Code != http.StatusOK {
		t.Fatalf("bulk delete = %d %s", rec.Code, rec.Body.String())
	}
	got := sqltest.Column(t, x.db, `SELECT student_id || '|' || course_id FROM enrollments ORDER BY student_id, course_id`)
	if !slices.Equal(got, []string{"s1|c1"}) {
		t.Fatalf("rows left = %v, want [s1|c1]", got)
	}
}

func TestCompositeExportCarriesKeys(t *testing.T) {
	x := enrollmentsUI(t)
	rec := getExportOf(t, x, "enrollments", bulkCtx("u1", nil), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("export = %d %s", rec.Code, rec.Body.String())
	}
	lines := strings.Split(strings.TrimSpace(rec.Body.String()), "\n")
	if len(lines) != 4 || lines[0] != "student_id,course_id,Grade,Created At,Updated At" || !strings.Contains(rec.Body.String(), "a/b,c1,C") {
		t.Fatalf("export output wrong:\n%s", rec.Body.String())
	}
}

func TestExportRefusesIntKeyAlias(t *testing.T) {
	installOwnerExtractor(t)
	x := newTestUI(t,
		map[string]entity.EntityConfig{
			"seats": {
				PrimaryKey: []string{"room_no", "seat_no"},
				Fields:     fields(schema.Field{Name: "room_no", Type: schema.Int, Required: true}, schema.Field{Name: "seat_no", Type: schema.Int, Required: true}, schema.Field{Name: "label", Type: schema.String}),
				Exposure:   &entity.ExposureConfig{Public: true},
			},
			"rooms": {
				Fields:   fields(schema.Field{Name: "id", Type: schema.Int, Required: true}, schema.Field{Name: "label", Type: schema.String}),
				Exposure: &entity.ExposureConfig{Public: true},
			},
		},
		map[string][]map[string]any{
			"seats": {{"room_no": 1, "seat_no": 2, "label": "window"}},
			"rooms": {{"id": 7, "label": "hall"}},
		},
		withAPI(map[string]string{"seats": "/api/seats", "rooms": "/api/rooms"}), withSingleConn(),
	)
	for _, c := range []struct{ name, alias, canon, label string }{
		{"seats", "_id=01%2F2&_id=1%2F%2B2&_id=1%2F2.0", "_id=1%2F2", "window"},
		{"rooms", "_id=07&_id=%2B7&_id=7.0", "_id=7", "hall"},
	} {
		if !strings.Contains(getExportOf(t, x, c.name, bulkCtx("u1", nil), c.canon).Body.String(), c.label) {
			t.Fatalf("%s: canonical export empty", c.name)
		}
		if rec := getExportOf(t, x, c.name, bulkCtx("u1", nil), c.alias); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), c.label) {
			t.Errorf("%s: alias exported row (%d)", c.name, rec.Code)
		}
	}
}

func TestExportRefusesCollationAlias(t *testing.T) {
	installOwnerExtractor(t)
	x := newTestUI(t,
		map[string]entity.EntityConfig{"tags": entity.EntityConfig{
			PrimaryKey: []string{"code", "scope"},
			Fields:     fields(schema.Field{Name: "code", Type: schema.String, Required: true}, schema.Field{Name: "scope", Type: schema.String, Required: true}, schema.Field{Name: "label", Type: schema.String}),
			Unmanaged:  true, Exposure: &entity.ExposureConfig{Public: true},
		}.WithTimestamps(false)},
		map[string][]map[string]any{"tags": {{"code": "abc", "scope": "s", "label": "kept"}}},
		withDDL(`CREATE TABLE tags (code TEXT COLLATE NOCASE, scope TEXT, label TEXT, PRIMARY KEY (code, scope))`),
		withAPI(map[string]string{"tags": "/api/tags"}), withSingleConn(),
	)
	if !strings.Contains(getExportOf(t, x, "tags", bulkCtx("u1", nil), "_id=abc%2Fs").Body.String(), "kept") {
		t.Fatal("exact id exported nothing")
	}
	if strings.Contains(getExportOf(t, x, "tags", bulkCtx("u1", nil), "_id=ABC%2Fs").Body.String(), "kept") {
		t.Error("collation alias exported row")
	}
	var b strings.Builder
	b.WriteString("_id=abc%2Fs")
	for i := range 21 {
		fmt.Fprintf(&b, "&_id=n%d%%2Fs", i)
	}
	b.WriteString("&_id=ABC%2Fs")
	if n := strings.Count(getExportOf(t, x, "tags", bulkCtx("u1", nil), b.String()).Body.String(), "kept"); n != 1 {
		t.Errorf("exported %d times, want 1", n)
	}
}

func TestCompositeOverrideByTuple(t *testing.T) {
	x := newTestUI(t,
		map[string]entity.EntityConfig{"steps": entity.EntityConfig{
			PrimaryKey: []string{"flow", "step"},
			Fields: fields(
				schema.Field{Name: "flow", Type: schema.String, Required: true},
				schema.Field{Name: "step", Type: schema.String, Required: true},
				schema.Field{Name: "status", Type: schema.Enum, Default: "draft", Values: []string{"draft", "live"}},
			),
			States: &entity.StatesConfig{Field: "status", Initial: []string{"draft"}, Transitions: []entity.Transition{{Key: "publish", From: []string{"draft"}, To: "live"}}},
		}.WithTimestamps(false)},
		map[string][]map[string]any{"steps": {{"flow": "f1", "step": "a", "status": "draft"}, {"flow": "f1", "step": "b", "status": "draft"}}},
		withAPI(map[string]string{"steps": "/api/steps"}), withAudit(nullAudit{}), withSingleConn(),
	)
	mustEntity(t, x, "steps").MarkAudited()
	mux := http.NewServeMux()
	mux.Handle("POST /api/steps/{flow}/{step}/_override", x.ui.OverrideHandler("steps"))
	req := httptest.NewRequest(http.MethodPost, "/api/steps/f1/b/_override", strings.NewReader(`{"state":"live","reason":"fix"}`))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(overrideCtx(overridePolicy(t, "steps:override_state"), "boss"))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("override = %d %s", rec.Code, rec.Body.String())
	}
	got := sqltest.Column(t, x.db, `SELECT step || '=' || status FROM steps ORDER BY step`)
	if !slices.Equal(got, []string{"a=draft", "b=live"}) {
		t.Errorf("statuses = %v", got)
	}
}

func TestCompositeKeyWireName(t *testing.T) {
	x := newTestUI(t,
		map[string]entity.EntityConfig{"seats": {
			PrimaryKey: []string{"room_id", "seat_no"},
			Fields: fields(
				schema.Field{Name: "room_id", Type: schema.String, Required: true, WireName: "room"},
				schema.Field{Name: "seat_no", Type: schema.String, Required: true},
				schema.Field{Name: "holder_name", Type: schema.String, WireName: "holder"},
			),
			Exposure: &entity.ExposureConfig{Public: true},
		}},
		map[string][]map[string]any{"seats": {{"room_id": "r1", "seat_no": "7", "holder_name": "Quinn"}}},
		withAPI(map[string]string{"seats": "/api/seats"}),
	)
	html := listHTML(t, x.ui.List("seats").Base("/seats"), x.userCtx("/seats", "", "u1"))
	if !strings.Contains(html, `href="/seats/r1/7"`) || !strings.Contains(html, "Quinn") {
		t.Errorf("wire-named composite key failed:\n%s", html)
	}
}

func TestRelatedByCompositeForeignKey(t *testing.T) {
	x := newTestUI(t,
		map[string]entity.EntityConfig{
			"carts": {PrimaryKey: []string{"store", "no"}, Fields: fields(schema.Field{Name: "store", Type: schema.String, Required: true}, schema.Field{Name: "no", Type: schema.Int, Required: true}), Exposure: &entity.ExposureConfig{Public: true}},
			"items": {Fields: fields(schema.Field{Name: "order_store", Type: schema.String}, schema.Field{Name: "order_no", Type: schema.Int}, schema.Field{Name: "sku", Type: schema.String}), Relations: []entity.Relation{entity.BelongsTo("cart", "carts", "order_store", "order_no")}, Exposure: &entity.ExposureConfig{Public: true}},
		},
		map[string][]map[string]any{
			"carts": {{"store": "s1", "no": 7}, {"store": "s1", "no": 8}, {"store": "s2", "no": 7}},
			"items": {{"id": "l1", "order_store": "s1", "order_no": 7, "sku": "sku-a"}, {"id": "l2", "order_store": "s1", "order_no": 7, "sku": "sku-b"}, {"id": "l3", "order_store": "s1", "order_no": 8, "sku": "sku-c"}, {"id": "l4", "order_store": "s2", "order_no": 7, "sku": "sku-d"}},
		},
		withAPI(map[string]string{"carts": "/api/carts", "items": "/api/items"}),
	)
	body := string(x.ui.Record("carts", entity.JoinKey([]string{"s1", "7"})).Base("/rec/carts").Related("items").
		RenderCtx(x.userCtx("/rec/carts/s1/7", "?tab=related", "u1")))
	if tabBadge(t, body, "related") != "2" || !strings.Contains(body, "sku-a") || !strings.Contains(body, "sku-b") || strings.Contains(body, "sku-c") || strings.Contains(body, "sku-d") ||
		!strings.Contains(body, "prefill_order_store=s1") || !strings.Contains(body, "prefill_order_no=7") {
		t.Errorf("composite FK related tab mismatch")
	}
}

// --- Hand Keys, Duplicates, API/Create Paths, Many IDs ---

func plansUI(t *testing.T, codeField schema.Field) *testUI {
	t.Helper()
	installOwnerExtractor(t)
	return newTestUI(t,
		map[string]entity.EntityConfig{"plans": {
			PrimaryKey: []string{"code"},
			Fields:     fields(codeField, schema.Field{Name: "title", Type: schema.String}),
			Exposure:   &entity.ExposureConfig{Public: true},
		}},
		map[string][]map[string]any{"plans": {{"code": "basic", "title": "Basic"}}},
		withAPI(map[string]string{"plans": "/api/plans"}), withSingleConn(),
	)
}

func TestHandKeySetOnCreate(t *testing.T) {
	x := plansUI(t, schema.Field{Name: "code", Type: schema.String, Required: true})
	if !strings.Contains(string(x.ui.Create("plans").Base("/plans").RenderCtx(x.userCtx("/plans/create", "", "u1"))), `name="code"`) {
		t.Fatal("create missing required key")
	}
	edit := string(x.ui.Record("plans", "basic").Base("/plans").RenderCtx(x.userCtx("/plans/basic", "", "u1")))
	if !strings.Contains(edit, `value="Basic"`) || strings.Contains(edit, `name="code"`) {
		t.Fatal("edit key handling wrong")
	}
	dup := string(x.ui.Create("plans").Base("/plans").RenderCtx(x.userCtx("/plans/create", "?duplicate=basic", "u1")))
	if !strings.Contains(dup, `value="Basic"`) || strings.Contains(dup, `value="basic"`) {
		t.Fatal("duplicate did not blank hand key")
	}
}

func TestOptionalHandKeyStaysOff(t *testing.T) {
	x := plansUI(t, schema.Field{Name: "code", Type: schema.String})
	create := string(x.ui.Create("plans").Base("/plans").RenderCtx(x.userCtx("/plans/create", "", "u1")))
	if !strings.Contains(create, `name="title"`) || strings.Contains(create, `name="code"`) {
		t.Fatal("optional hand key shown on create")
	}
}

func TestServerOwnedFieldsStayOff(t *testing.T) {
	installOwnerExtractor(t)
	x := newTestUI(t,
		map[string]entity.EntityConfig{"tickets": {
			PrimaryKey: []string{"ref"},
			Fields: fields(
				schema.Field{Name: "ref", Type: schema.UUID, Required: true, AutoGenerate: schema.AutoUUID},
				schema.Field{Name: "score", Type: schema.Int, ReadOnly: true},
				schema.Field{Name: "title", Type: schema.String},
			),
			Exposure: &entity.ExposureConfig{Public: true},
		}},
		map[string][]map[string]any{"tickets": {}},
		withAPI(map[string]string{"tickets": "/api/tickets"}), withSingleConn(),
	)
	create := string(x.ui.Create("tickets").Base("/tickets").RenderCtx(x.userCtx("/tickets/create", "", "u1")))
	if !strings.Contains(create, `name="title"`) || strings.Contains(create, `name="ref"`) || strings.Contains(create, `name="score"`) {
		t.Fatal("server-owned field rendered on create")
	}
}

func TestDuplicateKeepsEmptyTextEmpty(t *testing.T) {
	x := newTestUI(t,
		map[string]entity.EntityConfig{"orders": {Fields: fields(
			schema.Field{Name: "ref", Type: schema.String, Required: true},
			schema.Field{Name: "coupon", Type: schema.String, Default: "WELCOME10"},
			schema.Field{Name: "terms", Type: schema.Text, Default: "Net 30"},
			schema.Field{Name: "code", Type: schema.String, Unique: true, Default: "MAIN"},
			schema.Field{Name: "qty", Type: schema.Int, Default: 3},
		), Exposure: &entity.ExposureConfig{Public: true}}},
		map[string][]map[string]any{"orders": {{"id": "o1", "ref": "A", "coupon": "", "terms": nil, "code": "MAIN", "qty": nil}}},
		withAPI(map[string]string{"orders": "/api/orders"}),
	)
	body := duplicateForm(x, "orders", "o1")
	if strings.Contains(inputTag(t, body, "coupon"), "WELCOME10") || strings.Contains(inputTag(t, body, "terms"), "Net 30") ||
		strings.Contains(inputTag(t, body, "code"), "MAIN") || !strings.Contains(inputTag(t, body, "qty"), `value="3"`) {
		t.Fatalf("duplicate defaults wrong:\n%s", body)
	}
	if w := createMultipart(t, x, "orders", map[string]string{"ref": "A", "coupon": "", "terms": "", "code": "B", "qty": ""}); w.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", w.Code, w.Body.String())
	}
	if got := sqltest.Column(t, x.db, `SELECT coupon || '|' || terms || '|' || qty FROM orders WHERE id <> 'o1'`); !slices.Equal(got, []string{"||3"}) {
		t.Errorf("stored %q, want ||3", got)
	}
	if !strings.Contains(inputTag(t, string(x.ui.Create("orders").RenderCtx(x.userCtx("/orders/create", "", "u1"))), "coupon"), "WELCOME10") {
		t.Error("plain create lost Default")
	}
	if !strings.Contains(inputTag(t, string(x.ui.Create("orders").RenderCtx(x.userCtx("/orders/create", "?duplicate=o1&prefill_coupon=VIP", "u1"))), "coupon"), "VIP") {
		t.Error("duplicate cleared prefill")
	}
}

func requiredPhotoUI(t *testing.T, photo string, opts ...testUIOption) *testUI {
	t.Helper()
	return newTestUIExt(t,
		map[string]entity.EntityConfig{"products": {Fields: fields(
			schema.Field{Name: "name", Type: schema.String, Required: true},
			schema.Field{Name: "photo", Type: schema.Image, Required: true},
		), Exposure: &entity.ExposureConfig{Public: true}}},
		map[string][]map[string]any{"products": {{"id": "p1", "name": "Drill", "photo": photo}}},
		Extensions{FilesURL: "/uploads/"},
		append(opts, withAPI(map[string]string{"products": "/api/products"}))...,
	)
}

func TestDuplicateAsksForTheFileAgain(t *testing.T) {
	for _, photo := range []string{"uploads/products/photo/drill.png", "https://cdn.example.com/drill.png"} {
		x := requiredPhotoUI(t, photo, withStorage(teststorage.New(t, t.TempDir())))
		body := duplicateForm(x, "products", "p1")
		if strings.Contains(body, "drill.png") || !strings.Contains(inputTag(t, body, "photo"), "required") {
			t.Errorf("%s: copy photo input wrong", photo)
		}
		if w := createMultipart(t, x, "products", map[string]string{"name": "Drill", "photo": ""}); w.Code != http.StatusBadRequest {
			t.Errorf("blank photo create = %d, want 400", w.Code)
		}
		edit := string(x.ui.Record("products", "p1").RenderCtx(x.userCtx("/products/p1", "", "u1")))
		if strings.Contains(inputTag(t, edit, "photo"), "required") || !strings.Contains(edit, "drill.png") {
			t.Errorf("%s: edit form photo wrong", photo)
		}
	}
}

func TestDuplicateCopiesOnlyFileURLsACreateTakes(t *testing.T) {
	for _, tc := range []struct {
		photo string
		code  int
	}{
		{"https://cdn.example.com/drill.png", http.StatusCreated},
		{"/img/drill.png", http.StatusBadRequest},
		{"uploads/products/photo/drill.png", http.StatusBadRequest},
	} {
		x := requiredPhotoUI(t, tc.photo)
		if w := createMultipart(t, x, "products", map[string]string{"name": "Drill", "photo": tc.photo}); w.Code != tc.code {
			t.Fatalf("create %s = %d, want %d", tc.photo, w.Code, tc.code)
		}
		if strings.Contains(duplicateForm(x, "products", "p1"), "drill.png") != (tc.code == http.StatusCreated) {
			t.Errorf("copy mismatch for %s", tc.photo)
		}
	}
}

func TestCreateShowsADefaultFileOnlyWhereItIsSaved(t *testing.T) {
	const def = "https://cdn.example.com/blank.png"
	for _, required := range []bool{false, true} {
		x := newTestUI(t,
			map[string]entity.EntityConfig{"products": {Fields: fields(schema.Field{Name: "photo", Type: schema.Image, Required: required, Default: def}), Exposure: &entity.ExposureConfig{Public: true}}},
			nil, withAPI(map[string]string{"products": "/api/products"}), withStorage(teststorage.New(t, t.TempDir())))
		saved := createMultipart(t, x, "products", map[string]string{"photo": ""}).Code == http.StatusCreated
		body := string(x.ui.Create("products").RenderCtx(x.userCtx("/products/create", "", "u1")))
		if saved == required || strings.Contains(body, def) != saved || strings.Contains(inputTag(t, body, "photo"), "required") != required {
			t.Errorf("required=%v saved=%v mismatch", required, saved)
		}
	}
}

func derivedPhotoUI(t *testing.T, photo, variants string, opts ...testUIOption) *testUI {
	t.Helper()
	return newTestUI(t,
		map[string]entity.EntityConfig{"products": {Fields: fields(
			schema.Field{Name: "photo_variants", Type: schema.JSON},
			schema.Field{Name: "name", Type: schema.String, Required: true},
			schema.Field{Name: "photo", Type: schema.Image},
			schema.Field{Name: "photo_blurhash", Type: schema.String},
			schema.Field{Name: "photo_placeholder", Type: schema.String},
			schema.Field{Name: "name_placeholder", Type: schema.String},
		), Exposure: &entity.ExposureConfig{Public: true}}},
		map[string][]map[string]any{"products": {{"id": "p1", "name": "Drill", "photo": photo, "photo_variants": variants, "photo_blurhash": "LEHV6nWB2yk8", "photo_placeholder": "data:image/jpeg;base64,AAAA", "name_placeholder": "e.g. Drill"}}},
		append(opts, withAPI(map[string]string{"products": "/api/products"}))...,
	)
}

func drawnValue(t *testing.T, body, name string) string {
	t.Helper()
	tag := inputTag(t, body, name)
	if strings.HasPrefix(tag, "<textarea") {
		_, text, _ := strings.Cut(tag, ">")
		return strings.TrimSpace(html.UnescapeString(text))
	}
	_, rest, _ := strings.Cut(tag, `value="`)
	val, _, _ := strings.Cut(rest, `"`)
	return html.UnescapeString(val)
}

func postDuplicate(t *testing.T, x *testUI, id string) (map[string]string, int, string) {
	t.Helper()
	body := duplicateForm(x, "products", id)
	values := map[string]string{}
	for _, name := range []string{"name", "photo", "photo_variants", "photo_blurhash", "photo_placeholder", "name_placeholder"} {
		values[name] = drawnValue(t, body, name)
	}
	w := createMultipart(t, x, "products", values)
	return values, w.Code, w.Body.String()
}

func TestDuplicateLeavesDerivedImageColumnsBlank(t *testing.T) {
	variants := `[{"storage_ref":"uploads/products/photo/drill-480.webp","mime":"image/webp","width":480,"height":320}]`
	for name, x := range map[string]*testUI{
		"storage":           derivedPhotoUI(t, "uploads/products/photo/drill.png", variants, withStorage(teststorage.New(t, t.TempDir()))),
		"no storage":        derivedPhotoUI(t, "uploads/products/photo/drill.png", variants),
		"url under storage": derivedPhotoUI(t, "https://cdn.example.com/drill.png", `[]`, withStorage(teststorage.New(t, t.TempDir()))),
	} {
		values, code, answer := postDuplicate(t, x, "p1")
		if code != http.StatusCreated || values["photo_variants"] != "" || values["photo_blurhash"] != "" || values["photo_placeholder"] != "" || values["name_placeholder"] != "e.g. Drill" {
			t.Errorf("%s: code=%d answer=%s values=%v", name, code, answer, values)
		}
	}
}

func TestDuplicateKeepsDerivedColumnsOfACopiedURL(t *testing.T) {
	x := derivedPhotoUI(t, "https://cdn.example.com/drill.png", `[{"storage_ref":"https://cdn.example.com/drill-480.webp","mime":"image/webp","width":480,"height":320}]`)
	values, code, answer := postDuplicate(t, x, "p1")
	if code != http.StatusCreated || values["photo"] != "https://cdn.example.com/drill.png" || values["photo_blurhash"] != "LEHV6nWB2yk8" || !strings.Contains(values["photo_variants"], "drill-480.webp") {
		t.Fatalf("code=%d answer=%s values=%v", code, answer, values)
	}
}

func TestDuplicateBlanksUniqueIndex(t *testing.T) {
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Fields[0].Unique = false
	inv.Indices = []entity.Index{{Columns: []string{"customer_id", "number"}, Unique: true}}
	ents["invoices"] = inv
	x := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
	body := string(x.ui.Create("invoices").Base("/rec/invoices").RenderCtx(x.userCtx("/rec/invoices/create", "?duplicate=inv-1", "u1")))
	if regexp.MustCompile(`name="number"[^>]*value="INV-1"|value="INV-1"[^>]*name="number"`).MatchString(body) ||
		!strings.Contains(body, `name="customer_id" type="hidden" value="cus-1"`) ||
		!regexp.MustCompile(`name="memo"[^>]*>first note<`).MatchString(body) {
		t.Errorf("unique index duplicate wrong:\n%s", body)
	}
}

func TestDuplicateBlanksRelationIndex(t *testing.T) {
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Indices = []entity.Index{{Columns: []string{"customer_id"}, Unique: true}}
	ents["invoices"] = inv
	x := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
	body := string(x.ui.Create("invoices").Base("/rec/invoices").RenderCtx(x.userCtx("/rec/invoices/create", "?duplicate=inv-1", "u1")))
	if strings.Contains(body, `name="customer_id" type="hidden" value="cus-1"`) {
		t.Error("duplicate kept unique-indexed relation")
	}
}

func TestRecordMenuCreateAnotherAndAPIURL(t *testing.T) {
	x := newInvoiceUI(t)
	body := renderRecord(t, x, "inv-1", func(b *RecordBuilder) { b.Duplicate() })
	for _, want := range []string{`href="/rec/invoices/create"`, ">Create another<", ">Copy API URL<", `id="eui-rec-api"`, `http://example.com/api/invoices/inv-1`} {
		if !strings.Contains(body, want) {
			t.Errorf("record menu missing %q", want)
		}
	}
	if strings.Contains(string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").Duplicate().RenderCtx(x.ctx("/rec/invoices/inv-1", ""))), ">Create another<") {
		t.Error("anon got Create another")
	}
}

func TestWithAPIPathMovesWrites(t *testing.T) {
	x := newTestUI(t, invoiceEntities(), invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
	admin := x.ui.WithAPIPath(func(e *entity.Entity) (string, bool) { return "/admin/api/" + e.GetName(), e.GetName() == "invoices" })
	list := listHTML(t, admin.List("invoices").Bulk().Delete(), x.userCtx("/invoices", "", "u1"))
	rec := string(admin.Record("invoices", "inv-1").Delete().RenderCtx(x.userCtx("/invoices/inv-1", "", "u1")))
	for _, want := range []string{`data-cui-rpc="/admin/api/invoices/_bulk"`, `/admin/api/invoices/_export.csv`, `data-cui-rpc="/admin/api/invoices/inv-1"`} {
		if !strings.Contains(list, want) {
			t.Errorf("list missing %s", want)
		}
	}
	for _, want := range []string{`action="/admin/api/invoices/inv-1"`, `/admin/api/invoices/inv-1/transitions/send`} {
		if !strings.Contains(rec, want) {
			t.Errorf("record missing %s", want)
		}
	}
	for name, h := range map[string]string{"list": list, "record": rec} {
		h = strings.ReplaceAll(strings.ReplaceAll(h, "http://example.com/api/invoices/inv-1", ""), "/admin/api/", "")
		if strings.Contains(h, "/api/invoices") {
			t.Errorf("%s still points a write at REST", name)
		}
	}
	if !strings.Contains(listHTML(t, x.ui.List("invoices").Bulk(), x.userCtx("/invoices", "", "u1")), `data-cui-rpc="/api/invoices/_bulk"`) {
		t.Error("original UI lost REST routes")
	}
	ro := x.ui.WithAPIPath(func(*entity.Entity) (string, bool) { return "", false })
	if strings.Contains(string(ro.Record("invoices", "inv-1").RenderCtx(x.userCtx("/invoices/inv-1", "", "u1"))), "<form") {
		t.Error("read-only UI drew form")
	}
}

func TestWithAPIPathKeepsBulkHost(t *testing.T) {
	x := newTestHost(t, invoiceEntities(), invoiceRows())
	mb := newMemBulk()
	u, err := New(bulkTestHost{x.host, mb}, Extensions{Jobs: mb})
	if err != nil {
		t.Fatal(err)
	}
	d := u.WithAPIPath(func(*entity.Entity) (string, bool) { return "/admin/api/invoices", true })
	if bh := d.bulkHost(); bh == nil || bh.BulkStore() != BulkStore(mb) {
		t.Fatalf("derived bulk host = %v", bh)
	}
	if p, _ := d.host.APIPath(nil); p != "/admin/api/invoices" {
		t.Fatalf("APIPath = %q", p)
	}
	if _, err := d.PruneBulkJobs(context.Background(), BulkRetention); err != nil {
		t.Fatal(err)
	}
}

func TestCreatePathLinks(t *testing.T) {
	x := newInvoiceUI(t)
	custom := x.ui.WithCreatePath(func(e *entity.Entity) (string, bool) { return "/forms/" + e.GetName() + "/new", true }).
		WithRecordPath(recPath).WithAPIPath(func(e *entity.Entity) (string, bool) { return "/writes/" + e.GetName(), true })
	list := listHTML(t, custom.List("invoices").Base("/rec/invoices").Duplicate(), x.userCtx("/rec/invoices", "", "u1"))
	record := string(custom.Record("invoices", "inv-1").Base("/rec/invoices").Duplicate().Related("payments").RenderCtx(x.userCtx("/rec/invoices/inv-1", "", "u1")))
	related := string(custom.Record("invoices", "inv-1").Base("/rec/invoices").Related("payments").RenderCtx(x.userCtx("/rec/invoices/inv-1", "?tab=related", "u1")))
	empty := listHTML(t, custom.List("payments").Base("/rec/payments"), x.userCtx("/rec/payments", "", "u1"))
	for _, c := range []struct{ name, body, href string }{
		{"list New", list, "/forms/invoices/new"},
		{"list Duplicate", list, "/forms/invoices/new?duplicate=inv-1"},
		{"record Duplicate", record, "/forms/invoices/new?duplicate=inv-1"},
		{"Create another", record, "/forms/invoices/new"},
		{"picker New", record, "/forms/customers/new"},
		{"related Add", related, "/forms/payments/new?prefill_invoice_id=inv-1"},
		{"empty New", emptyRegion(t, empty), "/forms/payments/new"},
	} {
		if !strings.Contains(c.body, `href="`+c.href+`"`) {
			t.Errorf("%s missed %s", c.name, c.href)
		}
	}
	if strings.Contains(list+record+related+empty, "/create") || !strings.Contains(renderRecord(t, x, "inv-1", func(b *RecordBuilder) { b.Duplicate() }), `href="/rec/invoices/create"`) || custom.WithCreatePath(nil) != custom {
		t.Error("WithCreatePath suffix or immutability failed")
	}
}

func checkCreatePathHidden(t *testing.T, ok bool) {
	t.Helper()
	x := newInvoiceUI(t)
	u := x.ui.WithRecordPath(recPath).WithCreatePath(func(*entity.Entity) (string, bool) { return "", ok })
	all := listHTML(t, u.List("invoices").Duplicate(), x.userCtx("/invoices", "", "u1")) +
		string(u.Record("invoices", "inv-1").Duplicate().Related("payments").RenderCtx(x.userCtx("/invoices/inv-1", "", "u1"))) +
		listHTML(t, u.List("payments"), x.userCtx("/payments", "", "u1"))
	for _, label := range []string{"New Invoice", "New Customer", "New Payment", "Add payment", "Create another", "Duplicate"} {
		if strings.Contains(all, label) {
			t.Errorf("unavailable create still offers %s", label)
		}
	}
	if !strings.Contains(all, `href="/rec/customers/cus-1"`) {
		t.Error("lost existing relation Open link")
	}
}

func TestCreatePathUnavailableHidesLinks(t *testing.T) {
	t.Run("no_screen", func(t *testing.T) { checkCreatePathHidden(t, false) })
	t.Run("empty_path", func(t *testing.T) { checkCreatePathHidden(t, true) })
}

func TestBulkSelectionPastTheInListCap(t *testing.T) {
	const n = filter.MaxINListEntries + 5
	x, mb, policy := newQueuedUI(t, n)
	mb.principal = func(BulkJob) (context.Context, error) { return bulkCtx("u1", policy, "clerk"), nil }
	ids := slices.DeleteFunc(invoiceIDs(t, x), func(id string) bool { return id == "inv-1" })
	if len(ids) != n {
		t.Fatalf("seeded %d, want %d", len(ids), n)
	}
	if code, out := postBulk(t, x, bulkCtx("u1", policy, "clerk"), map[string]any{"action": "delete", "scope": "selected", "ids": ids}); code != http.StatusAccepted || len(mb.queued) != 1 || mb.queued[0].Count != n {
		t.Fatalf("postBulk = %d %v queued=%+v", code, out, mb.queued)
	}
	if err := x.ui.RunBulkJob(context.Background(), mb.queued[0].ID); err != nil {
		t.Fatal(err)
	}
	if got := invoiceIDs(t, x); !slices.Equal(got, []string{"inv-1"}) {
		t.Fatalf("%d rows left, want [inv-1]", len(got))
	}
}

func checkRelationLabelsPastCap(t *testing.T, userIdx func(int) int) {
	t.Helper()
	const n = filter.MaxINListEntries + 5
	public := &entity.ExposureConfig{Public: true}
	ents := map[string]entity.EntityConfig{
		"users": {Fields: fields(schema.Field{Name: "name", Type: schema.String}), Exposure: public},
		"posts": {Fields: fields(schema.Field{Name: "title", Type: schema.String}, schema.Field{Name: "author_id", Type: schema.Relation, To: "users"}), Exposure: public},
	}
	rows := map[string][]map[string]any{}
	for i := range n {
		rows["users"] = append(rows["users"], map[string]any{"id": fmt.Sprintf("usr-%d", i), "name": fmt.Sprintf("Author %d.", i)})
		rows["posts"] = append(rows["posts"], map[string]any{"id": fmt.Sprintf("p%d", i), "title": "Post", "author_id": fmt.Sprintf("usr-%d", userIdx(i))})
	}
	x := newTestUI(t, ents, rows)
	body := listHTML(t, x.ui.List("posts").PageSize(2*n), x.userCtx("/posts", "", "u1"))
	for _, i := range []int{0, n - 1} {
		if want := fmt.Sprintf("Author %d.", userIdx(i)); !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestRelationLabelsPastTheInListCap(t *testing.T) {
	t.Run("many records", func(t *testing.T) { checkRelationLabelsPastCap(t, func(i int) int { return i }) })
	t.Run("one record", func(t *testing.T) { checkRelationLabelsPastCap(t, func(int) int { return 0 }) })
}

// --- Record Security & Edge Sweep ---

func TestSweepRecordDuplicateLeavesMaskedFieldBlank(t *testing.T) {
	x := newInvoiceUI(t)
	maskInvoiceField(t, x, "memo")
	body := string(x.ui.Create("invoices").Base("/rec/invoices").RenderCtx(x.userCtx("/rec/invoices/create", "?duplicate=inv-1", "u1")))
	if strings.Contains(body, "first note") || !strings.Contains(body, `value="cus-1"`) {
		t.Fatal("masked duplicate field leaked or unmasked dropped")
	}
}

func TestSweepRecordDuplicateBehindRecordGate(t *testing.T) {
	entities := invoiceEntities()
	inv := entities["invoices"]
	inv.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: "invoices:read", Create: "invoices:create"}}
	entities["invoices"] = inv
	x := newTestUI(t, entities, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
	policy := access.NewRolePolicy()
	grant(t, policy, "clerk", "invoices:read", "invoices:create")
	ctx := access.WithRoles(access.WithPolicy(x.userCtx("/rec/invoices/create", "?duplicate=inv-1", "u1"), policy), []string{"clerk"})
	if !strings.Contains(string(x.ui.Create("invoices").Base("/rec/invoices").RenderCtx(ctx)), "first note") {
		t.Fatal("readable duplicate did not prefill")
	}
	denied := access.WithDecider(ctx, func(_ context.Context, _ []string, _ access.Permission, ref access.Ref) access.Decision {
		if ref.ID == "inv-1" {
			return access.DecisionDeny
		}
		return access.DecisionAbstain
	})
	if strings.Contains(string(x.ui.Create("invoices").Base("/rec/invoices").RenderCtx(denied)), "first note") {
		t.Fatal("SECURITY: denied duplicate leaked values")
	}
}

func TestSweepRecordKindInputIsNotElevated(t *testing.T) {
	var xu *UI
	ran, titled := false, true
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: "invoices:read", Update: "invoices:update"}}
	inv.Display.Fields["memo"] = entity.FieldDisplay{Input: "peek"}
	ents["invoices"] = inv
	x := newTestUIExt(t, ents, invoiceRows(), Extensions{Kinds: map[string]Kind{"peek": {Input: func(ic InputContext) render.HTML {
		ran = true
		_, titled = xu.RecordTitle(ic.Ctx, "invoices", "inv-1")
		return ""
	}}}}, withAPI(map[string]string{"invoices": "/api/invoices"}))
	xu = x.ui
	policy := access.NewRolePolicy()
	policy.Register("invoices:read", "invoices:update")
	x.ui.Record("invoices", "inv-1").Base("/rec/invoices").RenderCtx(elevatedClerk(x, policy, "/rec/invoices/inv-1", ""))
	if !ran || titled {
		t.Fatalf("ran=%v titled=%v", ran, titled)
	}
}

func TestSweepRecordDateInputValueIsDateOnly(t *testing.T) {
	d := time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC)
	f := schema.Field{Name: "issued_on", Type: schema.Date}
	if fieldtext.Form(f, d) != "2026-03-04" || fieldtext.Form(f, &d) != "2026-03-04" {
		t.Fatal("Date input value not date-only")
	}
}

func TestCreateFormPrefillsARequiredIntAndReadOnlyEntitiesGetANotice(t *testing.T) {
	low, high := 1.0, 9.0
	ents := map[string]entity.EntityConfig{"gadgets": {Fields: fields(
		schema.Field{Name: "qty", Type: schema.Int, Required: true, Min: &low, Max: &high},
		schema.Field{Name: "label", Type: schema.String},
	), Exposure: &entity.ExposureConfig{Public: true}}}
	x := newTestUI(t, ents, nil, withAPI(map[string]string{"gadgets": "/api/gadgets"}))
	ctx := x.userCtx("/gadgets/create", "", "u1")
	form := string(x.ui.Create("gadgets").Base("/gadgets").Prefill(map[string]string{"qty": " 4 ", "label": "boxed"}).RenderCtx(ctx))
	assertContains(t, form, `max="9" min="1" name="qty" required="" step="1" type="number" value="4"`, `name="label" type="text" value="boxed"`)

	readOnly := newTestUI(t, ents, nil)
	notice := string(readOnly.ui.Create("gadgets").Base("/gadgets").RenderCtx(ctx))
	assertContains(t, notice, "New Gadget", i18nui.EntityReadOnly.Text(ctx, map[string]any{"entity": "Gadget"}))
	assertNotContains(t, notice, "<form", `name="qty"`)

	for typ, want := range map[schema.FieldType]string{schema.Date: "date", schema.Timestamp: "datetime-local", schema.Decimal: "number", schema.String: "text"} {
		if got := inputType(schema.Field{Type: typ}); got != want {
			t.Errorf("inputType(%v) = %q, want %q", typ, got, want)
		}
	}
	for typ, want := range map[schema.FieldType]any{schema.Int: int64(1), schema.Float: float64(1), schema.Bool: true, schema.String: probeText} {
		if got := probeValue(schema.Field{Type: typ}); got != want {
			t.Errorf("probeValue(%v) = %#v, want %#v", typ, got, want)
		}
	}
}

func TestSweepRecordActivityHidesFieldMaskedOnlyOnThisRecord(t *testing.T) {
	x := newInvoiceUI(t, withAudit(fakeAudit{entries: []AuditEntry{{
		At: time.Now(), Actor: "u1", Operation: "update",
		Before: map[string]any{"memo": "old-secret-memo"}, After: map[string]any{"memo": "new-secret-memo"},
	}}}))
	memoMaskedWhenUndated(t, x)
	if strings.Contains(activityBody(t, x), "secret-memo") {
		t.Fatal("SECURITY: Activity leaked record-masked value")
	}
}

func TestSweepRecordDuplicateRefusedOnFailedHookedRead(t *testing.T) {
	x := newInvoiceUI(t)
	ch, err := x.host.Crud(mustEntity(t, x, "invoices"))
	if err != nil {
		t.Fatal(err)
	}
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterGet, func(context.Context, any) error { return errors.New("redactor down") })
	body := string(x.ui.Create("invoices").Base("/rec/invoices").RenderCtx(x.userCtx("/rec/invoices/create", "?duplicate=inv-1", "u1")))
	if !strings.Contains(body, "Not found") || strings.Contains(body, "<form") {
		t.Fatal("failed hooked read did not fail closed")
	}
}

func TestSweepRecordMoveNeedsItsExactPermission(t *testing.T) {
	x, _, policy := guardedInvoices(t, entity.AccessControl{Update: "invoices:update"}, 0, Extensions{},
		func(ents map[string]entity.EntityConfig, _ map[string][]map[string]any) {
			inv := ents["invoices"]
			st := *inv.States
			st.Transitions = append([]entity.Transition(nil), st.Transitions...)
			st.Transitions[0].Permission = "invoices:send"
			inv.States = &st
			ents["invoices"] = inv
		})
	grant(t, policy, "writer", "invoices:update")
	grant(t, policy, "sender", "invoices:update", "invoices:send")
	grant(t, policy, "root", access.Wildcard)
	draw := func(role string) string {
		return string(x.ui.Record("invoices", "inv-1").RenderCtx(pageCtx("/invoices/inv-1", policy, "u1", role)))
	}
	if strings.Contains(draw("writer"), "/transitions/send") || strings.Contains(draw("root"), "/transitions/send") || !strings.Contains(draw("sender"), "/transitions/send") {
		t.Fatal("transition permission check wrong")
	}
}

func TestSweepRecordHeaderSaveNeedsUpdate(t *testing.T) {
	x, _, policy := guardedInvoices(t, entity.AccessControl{Update: "invoices:update"}, 0, Extensions{}, nil)
	grant(t, policy, "writer", "invoices:update")
	policy.Register("viewer")
	draw := func(role string) string {
		return string(x.ui.Record("invoices", "inv-1").RenderCtx(pageCtx("/invoices/inv-1", policy, "u1", role)))
	}
	if strings.Contains(draw("viewer"), `id="eui-invoices-save"`) || !strings.Contains(draw("writer"), `id="eui-invoices-save"`) {
		t.Fatal("header Save permission check wrong")
	}
}

func TestSweepRecordChangesHideFieldMaskedOnlyOnThisRecord(t *testing.T) {
	x := newInvoiceUI(t)
	memoMaskedWhenUndated(t, x)
	before := map[string]any{"id": "inv-1", "memo": "old-secret-memo", "amount": "1"}
	after := map[string]any{"id": "inv-1", "memo": "new-secret-memo", "amount": "2"}
	if strings.Contains(string(x.ui.Changes(x.userCtx("/admin/audit", "", "u1"), "invoices", before, after)), "secret-memo") {
		t.Fatal("SECURITY: Changes leaked record-masked value")
	}
}

func TestSweepRecordHookProbeRunsAsCaller(t *testing.T) {
	x, policy := readGatedInvoices(t, Extensions{})
	ch, err := x.host.Crud(mustEntity(t, x, "invoices"))
	if err != nil {
		t.Fatal(err)
	}
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterGet, func(ctx context.Context, data any) error {
		if p, ok := data.(*hook.GetPayload); ok && p.Result != nil && !ch.CanReadRecordScoped(ctx, "inv-1") {
			p.Result["memo"] = "****"
		}
		return nil
	})
	m, err := x.ui.meta("invoices")
	if err != nil {
		t.Fatal(err)
	}
	if !hookMaskedFields(elevatedClerk(x, policy, "/rec/invoices/inv-1", ""), m, "inv-1", map[string]any{"memo": "first note"})["memo"] {
		t.Fatal("SECURITY: hook probe ran elevated")
	}
}

func TestSweepRecordCopyAPIURLIsThePublicREST(t *testing.T) {
	x := newTestUI(t, invoiceEntities(), invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
	admin := x.ui.WithAPIPath(func(e *entity.Entity) (string, bool) { return "/admin/api/" + e.GetName(), true })
	rec := string(admin.Record("invoices", "inv-1").RenderCtx(x.userCtx("/invoices/inv-1", "", "u1")))
	if !strings.Contains(rec, "http://example.com/api/invoices/inv-1") || strings.Contains(rec, "http://example.com/admin/api/") {
		t.Fatal("Copy API URL wrong")
	}
}

func TestSweepRecordOverrideNeedsEnforcedStates(t *testing.T) {
	w := newOverrideWorld(t, func(ents map[string]entity.EntityConfig) {
		inv := ents["invoices"]
		st := *inv.States
		st.Advisory = true
		inv.States = &st
		ents["invoices"] = inv
	})
	ctx := overrideCtx(overridePolicy(t, "invoices:override_state"), "boss")
	if strings.Contains(string(w.x.ui.Record("invoices", "inv-1").Base("/rec/invoices").Override().RenderCtx(ctx)), "_override") {
		t.Fatal("advisory state drew override")
	}
	if rec := postOverride(t, w, ctx, "application/json", `{"state":"paid","reason":"why"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("advisory override = %d, want 404", rec.Code)
	}
}

func TestSweepRecordOverrideNeedsRead(t *testing.T) {
	w := newOverrideWorld(t, func(ents map[string]entity.EntityConfig) {
		inv := ents["invoices"]
		inv.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: "invoices:read"}}
		ents["invoices"] = inv
	})
	policy := overridePolicy(t, "invoices:override_state")
	policy.Register("invoices:read")
	if rec := postOverride(t, w, overrideCtx(policy, "boss"), "application/json", `{"state":"paid","reason":"why"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("SECURITY: override without read = %d, want 404", rec.Code)
	}
	assertInvoiceUntouched(t, w)
}

func TestSweepRecordMaskedRequiredRelationIsNotRequired(t *testing.T) {
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Fields[6].Required = true
	ents["invoices"] = inv
	x := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices", "customers": "/api/customers"}))
	maskInvoiceField(t, x, "customer_id")
	for _, tag := range regexp.MustCompile(`<[^>]*customer_id[^>]*>`).FindAllString(renderRecord(t, x, "inv-1", nil), -1) {
		if strings.Contains(tag, "required") {
			t.Fatalf("masked relation Replace picker marked required: %s", tag)
		}
	}
}

func TestSweepRecordPickerSkipsRowTheGateDenies(t *testing.T) {
	ents := invoiceEntities()
	c := ents["customers"]
	c.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: "customers:read"}}
	ents["customers"] = c
	rows := invoiceRows()
	rows["customers"] = append(rows["customers"], map[string]any{"id": "cus-2", "name": "Globex"})
	x := newTestUI(t, ents, rows, withAPI(map[string]string{"invoices": "/api/invoices", "customers": "/api/customers"}))
	policy := access.NewRolePolicy()
	grant(t, policy, "clerk", "customers:read")
	rec := pickPost(t, x, "customer_id", `{"q":""}`, func(r *http.Request) {
		ctx := access.WithRoles(access.WithPolicy(r.Context(), policy), []string{"clerk"})
		ctx = access.WithDecider(ctx, func(_ context.Context, _ []string, _ access.Permission, ref access.Ref) access.Decision {
			if ref.ID == "cus-1" {
				return access.DecisionDeny
			}
			return access.DecisionAbstain
		})
		*r = *r.WithContext(ctx)
	})
	if body := rec.Body.String(); rec.Code != http.StatusOK || strings.Contains(body, "Acme") || !strings.Contains(body, "Globex") {
		t.Fatalf("SECURITY: picker leaked denied row: %d %s", rec.Code, body)
	}
}

func TestSweepRecordPickerRefusesLockedRelation(t *testing.T) {
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Display.Fields["customer_id"] = entity.FieldDisplay{Locked: true}
	ents["invoices"] = inv
	x := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices", "customers": "/api/customers"}))
	if got := pickPost(t, x, "customer_id", `{"q":""}`, nil).Code; got != http.StatusNotFound {
		t.Fatalf("locked relation picker = %d, want 404", got)
	}
}

func TestSweepRecordHiddenFailsClosedOnReadError(t *testing.T) {
	x := newInvoiceUI(t)
	ch, err := x.host.Crud(mustEntity(t, x, "invoices"))
	if err != nil {
		t.Fatal(err)
	}
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeGet, func(context.Context, any) error { return nil })
	ctx := asUser(context.Background(), "u1")
	if x.ui.RecordHidden(ctx, "invoices", "inv-1") {
		t.Fatal("readable record reported hidden")
	}
	if err := x.db.Close(); err != nil {
		t.Fatal(err)
	}
	if !x.ui.RecordHidden(ctx, "invoices", "inv-1") {
		t.Fatal("SECURITY: read error did not fail closed")
	}
}

func TestSweepRecordFileHrefRefusesProtocolRelative(t *testing.T) {
	if got := uploadsUI(t, true).ui.fileHref("//evil.example/a.png"); got != "" {
		t.Fatalf("fileHref = %q, want empty", got)
	}
}

func TestSweepRecordOverrideFormNeedsExactCapability(t *testing.T) {
	w := newOverrideWorld(t, nil)
	policy := access.NewRolePolicy()
	policy.Register("invoices:override_state")
	grant(t, policy, "root", access.Wildcard)
	if strings.Contains(string(w.x.ui.Record("invoices", "inv-1").Base("/rec/invoices").Override().RenderCtx(overrideCtx(policy, "root"))), "_override") {
		t.Fatal("SECURITY: Wildcard saw override form")
	}
}

func TestSweepRecordShowWhenParsesOneTerm(t *testing.T) {
	draw := func(cond string) string {
		ents := invoiceEntities()
		inv := ents["invoices"]
		inv.Display.Fields["memo"] = entity.FieldDisplay{ShowWhen: cond}
		ents["invoices"] = inv
		x := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
		return renderRecord(t, x, "inv-1", nil)
	}
	if !strings.Contains(draw(`token = "x"`), "fui-when") {
		t.Fatal("ShowWhen on NoQuery controller not conditioned")
	}
	if body := draw(`customer_id != ""`); !strings.Contains(body, `name="memo"`) || strings.Contains(body, "fui-when") {
		t.Fatal("unsupported ShowWhen operator not drawn unconditioned")
	}
}

func TestSweepRecordFloatAndStoredUUIDInputs(t *testing.T) {
	const ref = "0b0c6a52-3c39-4f41-9c8a-4a1d4f9d6a11"
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Fields = append(inv.Fields, schema.Field{Name: "rate", Type: schema.Float}, schema.Field{Name: "ref", Type: schema.UUID})
	ents["invoices"] = inv
	rows := invoiceRows()
	rows["invoices"][0]["rate"] = 0.5
	rows["invoices"][0]["ref"] = ref
	x := newTestUI(t, ents, rows, withAPI(map[string]string{"invoices": "/api/invoices"}))
	body := renderRecord(t, x, "inv-1", nil)
	if !regexp.MustCompile(`name="rate" step="0\.000000001"`).MatchString(body) || strings.Contains(body, `name="ref"`) || !strings.Contains(body, ref) {
		t.Fatal("Float step or read-only UUID failed")
	}
}

func TestSweepRecordRelationNewNeedsCreate(t *testing.T) {
	ents := invoiceEntities()
	c := ents["customers"]
	c.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Create: "customers:create"}}
	ents["customers"] = c
	x := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices", "customers": "/api/customers"}))
	x.ui = x.ui.WithRecordPath(recPath)
	body := renderRecord(t, x, "inv-1", nil)
	if !strings.Contains(body, `name="customer_id"`) || strings.Contains(body, `href="/rec/customers/create"`) {
		t.Fatal("SECURITY: relation New shown without create perm")
	}
}

func TestSweepRecordUploadRequiredOnlyWhenEmpty(t *testing.T) {
	x := requiredPhotoUI(t, "uploads/products/photo/drill.png", withStorage(teststorage.New(t, t.TempDir())))
	body := string(x.ui.Record("products", "p1").RenderCtx(x.ctx("/products/p1", "")))
	for _, tag := range regexp.MustCompile(`<input[^>]*type="file"[^>]*>`).FindAllString(body, -1) {
		if strings.Contains(tag, "required") {
			t.Fatalf("required upload with stored file still required: %s", tag)
		}
	}
}

func TestSweepRecordPickerRefusesNonJSON(t *testing.T) {
	x := newInvoiceUI(t)
	if rec := pickPost(t, x, "customer_id", `q=a`, func(r *http.Request) { r.Header.Set("Content-Type", "application/x-www-form-urlencoded") }); rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("non-JSON picker = %d, want 415", rec.Code)
	}
}
