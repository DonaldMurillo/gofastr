package entityui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/DonaldMurillo/gofastr/internal/fieldtext"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/teststorage"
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
