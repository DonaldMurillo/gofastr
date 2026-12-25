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
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/internal/fieldtext"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	"github.com/DonaldMurillo/gofastr/internal/teststorage"
)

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
