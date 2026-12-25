package entityui

import (
	"bytes"
	"context"
	"encoding/json"
	"html"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// --- Shared Record Fixtures & Helpers ---

var (
	_ = crud.CaseSnake
	_ = app.RequestFromContext
)

func asUser(ctx context.Context, id string) context.Context {
	return handler.SetUser(ctx, &testUser{id: id})
}

func invoiceEntities() map[string]entity.EntityConfig {
	invoices := entity.EntityConfig{
		Table: "invoices",
		Fields: []schema.Field{
			{Name: "number", Type: schema.String, Required: true, Unique: true},
			{Name: "amount", Type: schema.Decimal},
			{Name: "memo", Type: schema.Text},
			{Name: "token", Type: schema.String, NoQuery: true},
			{Name: "status", Type: schema.Enum, Values: []string{"draft", "open", "paid"}, Default: "draft"},
			{Name: "issued_on", Type: schema.Date},
			{Name: "customer_id", Type: schema.Relation, To: "customers"},
		},
		Relations: []entity.Relation{entity.BelongsTo("customer", "customers", "customer_id")},
		States: &entity.StatesConfig{
			Field:   "status",
			Initial: []string{"draft"},
			Transitions: []entity.Transition{
				{Key: "send", From: []string{"draft"}, To: "open", Stamp: "issued_on"},
				{Key: "mark_paid", From: []string{"open"}, To: "paid", Variant: "primary"},
				{Key: "sweep", From: []string{"draft"}, To: "paid", System: true},
			},
		},
		Display: &entity.DisplayConfig{
			Singular: "Invoice", Plural: "Invoices", TitleFields: []string{"number"},
			Fields: map[string]entity.FieldDisplay{"amount": {Locked: true}, "memo": {Help: "Shown to the customer"}},
		},
	}
	payments := entity.EntityConfig{
		Table:     "payments",
		Fields:    []schema.Field{{Name: "invoice_id", Type: schema.Relation, To: "invoices"}, {Name: "amount", Type: schema.Decimal}},
		Relations: []entity.Relation{entity.BelongsTo("invoice", "invoices", "invoice_id")},
	}
	customers := entity.EntityConfig{Table: "customers", Fields: []schema.Field{{Name: "name", Type: schema.String}}}
	return map[string]entity.EntityConfig{
		"customers": customers.WithTimestamps(false),
		"payments":  payments.WithTimestamps(false),
		"invoices":  invoices.WithTimestamps(false),
	}
}

func invoiceRows() map[string][]map[string]any {
	return map[string][]map[string]any{
		"customers": {{"id": "cus-1", "name": "Acme"}},
		"invoices":  {{"id": "inv-1", "number": "INV-1", "amount": "120.00", "memo": "first note", "token": "tok-secret", "status": "draft", "customer_id": "cus-1"}},
	}
}

func newInvoiceUI(t *testing.T, opts ...testUIOption) *testUI {
	t.Helper()
	return newTestUI(t, invoiceEntities(), invoiceRows(),
		append([]testUIOption{withAPI(map[string]string{
			"invoices": "/api/invoices", "payments": "/api/payments", "customers": "/api/customers",
		})}, opts...)...)
}

func renderRecord(t *testing.T, x *testUI, id string, tune func(*RecordBuilder)) string {
	t.Helper()
	b := x.ui.Record("invoices", id).Base("/rec/invoices")
	if tune != nil {
		tune(b)
	}
	return string(b.RenderCtx(x.userCtx("/rec/invoices/"+id, "", "u1")))
}

func mustEntity(t *testing.T, x *testUI, name string) *entity.Entity {
	t.Helper()
	e, err := x.host.reg.Get(name)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func hasSubmittableControl(body, name string) bool {
	return regexp.MustCompile(`<(?:input|select|textarea)[^>]*name="` + regexp.QuoteMeta(name) + `"[^>]*>`).MatchString(body)
}

func attrValue(body, name, attr string) string {
	tag := regexp.MustCompile(`<(?:input|textarea)[^>]*name="` + regexp.QuoteMeta(name) + `"[^>]*>`).FindString(body)
	if tag == "" {
		return ""
	}
	m := regexp.MustCompile(regexp.QuoteMeta(attr) + `="([^"]*)"`).FindStringSubmatch(tag)
	if m == nil {
		return ""
	}
	return m[1]
}

func recordForm(t *testing.T, body string) string {
	t.Helper()
	i := strings.Index(body, `id="eui-invoices-form"`)
	if i < 0 {
		t.Fatalf("no record form:\n%s", body)
	}
	i = strings.LastIndex(body[:i+1], "<form")
	return body[i : i+strings.Index(body[i:], "</form>")]
}

func buttonTag(t *testing.T, body, marker string) string {
	t.Helper()
	i := strings.Index(body, marker)
	if i < 0 {
		t.Fatalf("no %s:\n%s", marker, body)
	}
	i = strings.LastIndex(body[:i], "<button")
	return body[i : i+strings.Index(body[i:], ">")]
}

func labelButton(t *testing.T, body, label string) string {
	t.Helper()
	return buttonTag(t, body, ">"+label+"<")
}

var (
	rpcButtonRe     = regexp.MustCompile(`<button[^>]*>`)
	tagRe           = regexp.MustCompile(`<(?:button|a)[^>]*>`)
	successActionRe = regexp.MustCompile(`data-cui-rpc-success-action="([^"]*)"`)
	actionRe        = regexp.MustCompile(`action="([^"]*)"`)
	stepCtlRe       = regexp.MustCompile(`<(?:a|button)[^>]*aria-label="(Previous|Next) record"[^>]*>`)
	stepHrefRe      = regexp.MustCompile(`href="([^"]*)"`)
)

func tagPosting(page, path string) (string, int) {
	for _, loc := range tagRe.FindAllStringIndex(page, -1) {
		if tag := page[loc[0]:loc[1]]; strings.Contains(tag, path) {
			return html.UnescapeString(tag), loc[0]
		}
	}
	return "", -1
}

func recordActionBody(t *testing.T, body, label string) (map[string]any, string, string) {
	t.Helper()
	for _, tag := range rpcButtonRe.FindAllString(body, -1) {
		i := strings.Index(body, tag)
		if !strings.Contains(body[i:min(len(body), i+len(tag)+400)], ">"+label+"<") {
			continue
		}
		attr := func(name string) string {
			if m := regexp.MustCompile(name + `="([^"]*)"`).FindStringSubmatch(tag); m != nil {
				return html.UnescapeString(m[1])
			}
			return ""
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(attr("data-cui-rpc-body")), &out); err != nil {
			t.Fatalf("button %q posts no JSON body: %v\n%s", label, err, tag)
		}
		return out, attr("data-cui-rpc"), tag
	}
	return nil, "", ""
}

func resendExt(perm string, variant ui.ButtonVariant, ran *[]ActionContext, runErr error) Extensions {
	return Extensions{Entities: map[string]Extension{"invoices": {Actions: []Action{{
		Key: "resend", Label: testPhrase("Resend receipt"), Variant: variant, Permission: perm,
		Run: func(_ context.Context, ac ActionContext) error {
			*ran = append(*ran, ac)
			return runErr
		},
	}}}}}
}

func tabBadge(t *testing.T, body, key string) string {
	t.Helper()
	m := regexp.MustCompile(`\?tab=` + key + `"[^>]*>[^<]*(?:<span [^>]*class="fui-tab-nav__badge"[^>]*>([^<]*)</span>)?`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no %s tab:\n%s", key, body)
	}
	return m[1]
}

func formAction(t *testing.T, body, id string) string {
	t.Helper()
	m := actionRe.FindStringSubmatch(openTagWithID(t, body, id))
	if m == nil {
		t.Fatalf("form %q has no action", id)
	}
	return html.UnescapeString(m[1])
}

func postNative(t *testing.T, x *testUI, action string, vals map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	return sendNativeSave(t, x, action, vals, nil)
}

func sendNativeSave(t *testing.T, x *testUI, action string, vals map[string]string, tune func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for k, v := range vals {
		_ = mw.WriteField(k, v)
	}
	_ = mw.Close()
	r := httptest.NewRequest(http.MethodPost, action, &body)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	if tune != nil {
		tune(r)
	}
	r = withUserRequest(r, "u1")
	mux := http.NewServeMux()
	mux.Handle("POST /api/invoices/{id}/_save", x.ui.SaveHandler("invoices"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

func activityBody(t *testing.T, x *testUI) string {
	t.Helper()
	return string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").Activity().
		RenderCtx(x.userCtx("/rec/invoices/inv-1", "?tab=activity", "u1")))
}

func invoiceUIWithChanges(t *testing.T, before, after map[string]any) *testUI {
	t.Helper()
	return newInvoiceUI(t, withAudit(fakeAudit{entries: []AuditEntry{{
		At: time.Now(), Actor: "u1", Operation: "update", Before: before, After: after,
	}}}))
}

func wantActivityForChange(t *testing.T, before, after map[string]any, want string, notWant ...string) {
	t.Helper()
	body := activityBody(t, invoiceUIWithChanges(t, before, after))
	if !strings.Contains(body, want) {
		t.Fatalf("activity lacks %s:\n%s", want, body)
	}
	for _, bad := range notWant {
		if strings.Contains(body, bad) {
			t.Fatalf("activity carries %s:\n%s", bad, body)
		}
	}
}

// --- Record Core ---

func TestRecordAnonymousRefusedDefaultPosture(t *testing.T) {
	x := newInvoiceUI(t)
	body := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").RenderCtx(x.ctx("/rec/invoices/inv-1", "")))
	if !strings.Contains(body, AccessDeniedTitle.English()) || strings.Contains(body, "INV-1") {
		t.Fatalf("anonymous refusal failed:\n%s", body)
	}
}

func TestRecordOtherOwnerNotFoundIdentical(t *testing.T) {
	installOwnerExtractor(t)
	entities := invoiceEntities()
	cfg := entities["invoices"]
	cfg.Scope = &entity.ScopeConfig{OwnerField: "user_id"}
	cfg.Fields = append(cfg.Fields, schema.Field{Name: "user_id", Type: schema.String, Hidden: true})
	entities["invoices"] = cfg
	x := newTestUI(t, entities, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
	render := func(rid string) string {
		return string(x.ui.Record("invoices", rid).Base("/rec/invoices").RenderCtx(x.userCtx("/rec/invoices/x", "", "u2")))
	}
	other, missing := render("inv-1"), render("no-such-id")
	if other != missing || !strings.Contains(other, i18nui.EntityNotFound.English()) || strings.Contains(other, "INV-1") {
		t.Fatalf("other owner vs missing mismatch:\nother:\n%s\nmissing:\n%s", other, missing)
	}
}

func TestRecordEditPrefillSkipsReadHooks(t *testing.T) {
	x := newInvoiceUI(t)
	ch, err := x.host.Crud(mustEntity(t, x, "invoices"))
	if err != nil {
		t.Fatal(err)
	}
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterGet, func(_ context.Context, data any) error {
		if p, ok := data.(*hook.GetPayload); ok && p.Result != nil {
			p.Result["memo"] = "MASKED"
			p.Result["amount"] = "999.99"
		}
		return nil
	})
	body := renderRecord(t, x, "inv-1", nil)
	if attrValue(body, "number", "value") != "INV-1" || strings.Contains(body, "MASKED") || attrValue(body, "memo", "value") != "" {
		t.Fatalf("hooked prefill wrong:\n%s", body)
	}
	if !strings.Contains(body, "999.99") || strings.Contains(body, "120.00") {
		t.Fatalf("locked field did not show hooked value:\n%s", body)
	}
}

func TestRecordLockedStateStampSubmitNothing(t *testing.T) {
	body := renderRecord(t, newInvoiceUI(t), "inv-1", nil)
	for _, name := range []string{"amount", "status", "issued_on", "id"} {
		if hasSubmittableControl(body, name) {
			t.Fatalf("field %q rendered submittable control", name)
		}
	}
	locked := regexp.MustCompile(`<dl class="fui-detail-list fui-detail-list--stacked"[^>]*>\s*<div[^>]*>\s*<dt[^>]*>Amount</dt>`)
	if !strings.Contains(body, "120.00") || !locked.MatchString(body) {
		t.Fatalf("locked amount missing or not stacked:\n%s", body)
	}
}

func TestRecordDeciderDeniedRowNotFoundIdentical(t *testing.T) {
	entities := invoiceEntities()
	inv := entities["invoices"]
	inv.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: "invoices:read"}}
	entities["invoices"] = inv
	x := newTestUI(t, entities, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
	policy := access.NewRolePolicy()
	if err := policy.Grant("reader", access.Permission("invoices:read")); err != nil {
		t.Fatal(err)
	}
	base := access.WithRoles(access.WithPolicy(context.Background(), policy), []string{"reader"})
	denied := access.WithDecider(base, func(_ context.Context, _ []string, _ access.Permission, ref access.Ref) access.Decision {
		if ref.Type == "invoices" && ref.ID == "inv-1" {
			return access.DecisionDeny
		}
		return access.DecisionAbstain
	})
	render := func(id string) string {
		return string(x.ui.Record("invoices", id).Base("/rec/invoices").RenderCtx(denied))
	}
	refused, missing := render("inv-1"), render("no-such-id")
	if refused != missing || strings.Contains(refused, "INV-1") {
		t.Fatalf("denied vs missing mismatch")
	}
}

func TestRecordNotFoundSets404(t *testing.T) {
	installOwnerExtractor(t)
	entities := invoiceEntities()
	cfg := entities["invoices"]
	cfg.Scope = &entity.ScopeConfig{OwnerField: "user_id"}
	cfg.Fields = append(cfg.Fields, schema.Field{Name: "user_id", Type: schema.String, Hidden: true})
	entities["invoices"] = cfg
	rows := invoiceRows()
	rows["invoices"][0]["user_id"] = "u1"
	x := newTestUI(t, entities, rows, withAPI(map[string]string{"invoices": "/api/invoices"}))
	for _, tc := range []struct {
		name  string
		c     component.ContextComponent
		query string
		user  string
		want  int
	}{
		{"own record", x.ui.Record("invoices", "inv-1").Base("/rec/invoices"), "", "u1", 0},
		{"missing id", x.ui.Record("invoices", "no-such-id").Base("/rec/invoices"), "", "u1", http.StatusNotFound},
		{"other owner", x.ui.Record("invoices", "inv-1").Base("/rec/invoices"), "", "u2", http.StatusNotFound},
		{"duplicate of missing", x.ui.Create("invoices").Base("/rec/invoices"), "?duplicate=no-such-id", "u1", http.StatusNotFound},
		{"duplicate of own", x.ui.Create("invoices").Base("/rec/invoices"), "?duplicate=inv-1", "u1", 0},
	} {
		ctx, recorded := app.TrackStatus(x.userCtx("/rec/invoices/x", tc.query, tc.user))
		tc.c.RenderCtx(ctx)
		if got := recorded(); got != tc.want {
			t.Errorf("%s: status %d, want %d", tc.name, got, tc.want)
		}
	}
}

// --- Record Header, Drawer & Panel ---

func TestRecordSaveSitsInHeader(t *testing.T) {
	body := renderRecord(t, newInvoiceUI(t), "inv-1", nil)
	for _, want := range []string{`id="eui-invoices-save"`, `form="eui-invoices-form"`, `type="submit"`, `aria-keyshortcuts="Meta+S Control+S"`, ">Save<"} {
		if !strings.Contains(body, want) {
			t.Errorf("header Save lacks %s", want)
		}
	}
	if strings.Contains(recordForm(t, body), `type="submit"`) {
		t.Error("form drew its own submit")
	}
	if !strings.Contains(buttonTag(t, body, `id="eui-invoices-save"`), "fui-button--until-dirty") {
		t.Error("Save missing until-dirty class")
	}
}

func TestRecordSaveIsTheOnePrimary(t *testing.T) {
	var ran []ActionContext
	ents, rows := invoiceEntities(), invoiceRows()
	rows["invoices"][0]["status"] = "open"
	x := newTestUIExt(t, ents, rows, resendExt("", ui.ButtonPrimary, &ran, nil), withAPI(map[string]string{"invoices": "/api/invoices"}))
	edit := renderRecord(t, x, "inv-1", nil)
	related := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").Related("payments").
		RenderCtx(x.userCtx("/rec/invoices/inv-1", "?tab=related", "u1")))
	for _, label := range []string{"Mark paid", "Resend receipt"} {
		if !strings.Contains(labelButton(t, edit, label), "fui-button--secondary") {
			t.Errorf("beside Save, %s is not secondary", label)
		}
		if !strings.Contains(labelButton(t, related, label), "fui-button--primary") {
			t.Errorf("without Save, %s lost primary", label)
		}
	}
}

func TestRecordRelatedTabHasNoSave(t *testing.T) {
	x := newInvoiceUI(t)
	body := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").Related("payments").
		RenderCtx(x.userCtx("/rec/invoices/inv-1", "?tab=related", "u1")))
	if strings.Contains(body, "eui-invoices-save") {
		t.Error("Related tab draws Save")
	}
}

func TestRecordStateIsTheBadge(t *testing.T) {
	body := renderRecord(t, newInvoiceUI(t), "inv-1", nil)
	form := recordForm(t, body)
	detailsIdx := strings.Index(form, ">Details<")
	details := form[detailsIdx:]
	for _, gone := range []string{`name="status"`, ">Status<"} {
		if strings.Contains(form, gone) {
			t.Errorf("form still draws %s", gone)
		}
	}
	if strings.Contains(form[:detailsIdx], ">Issued On<") {
		t.Error("stamp drawn among fields")
	}
	for _, want := range []string{">Issued On<", `id="eui-invoices-id" title="inv-1">inv-1<`, ">ID<"} {
		if !strings.Contains(details, want) {
			t.Errorf("Details lacks %s", want)
		}
	}
	if !strings.Contains(body, ">Draft<") || !strings.Contains(form, "fui-form-frame--side-panel") {
		t.Error("badge or side-panel missing")
	}
}

func TestRecordStampLine(t *testing.T) {
	ents := invoiceEntities()
	ents["invoices"] = ents["invoices"].WithTimestamps(true)
	rows := invoiceRows()
	rows["invoices"][0]["created_at"] = "2026-08-02T10:00:00Z"
	rows["invoices"][0]["updated_at"] = "2026-09-02T10:00:00Z"
	x := newTestUI(t, ents, rows, withAPI(map[string]string{"invoices": "/api/invoices"}))
	if body := renderRecord(t, x, "inv-1", nil); !strings.Contains(body, "Created Aug 2, 2026 · Updated Sep 2, 2026") {
		t.Errorf("missing stamp line:\n%s", body)
	}
	if body := renderRecord(t, newInvoiceUI(t), "inv-1", nil); strings.Contains(body, "Created ") {
		t.Error("unexpected stamp line without timestamps")
	}
}

type fnScreen struct {
	component.ContextOnly
	render func(context.Context, map[string]string) render.HTML
	params map[string]string
}

func (s *fnScreen) SetParams(p map[string]string)             { s.params = p }
func (s *fnScreen) RenderCtx(ctx context.Context) render.HTML { return s.render(ctx, s.params) }

func registerRecordOverlayApp(x *testUI, tune func(*RecordBuilder)) *app.App {
	a := app.NewApp("rec")
	scr := &fnScreen{render: func(ctx context.Context, _ map[string]string) render.HTML {
		b := x.ui.Record("invoices", "inv-1").Base("/rec/invoices")
		if tune != nil {
			tune(b)
		}
		return b.RenderCtx(ctx)
	}}
	a.Register("/rec/invoices", scr, nil)
	a.Register("/rec/invoices/:id", scr, nil, app.InterceptFrom("/rec/invoices", app.ScreenDrawer))
	return a
}

func TestRecordDrawerBar(t *testing.T) {
	x := newInvoiceUI(t)
	a := registerRecordOverlayApp(x, func(b *RecordBuilder) { b.Duplicate() })
	ctx := x.userCtx("/rec/invoices/inv-1", "", "u1")
	drawer, err := a.RenderOverlayResult(ctx, "/rec/invoices/inv-1", "", app.ScreenDrawer)
	if err != nil {
		t.Fatal(err)
	}
	page, err := a.RenderPartialResult(ctx, "/rec/invoices/inv-1")
	if err != nil {
		t.Fatal(err)
	}
	d, p := string(drawer.HTML), string(page.HTML)
	for _, want := range []string{`data-cui-comp="ui-drawer-bar"`, `data-cui-intercept-close`, `>/rec/invoices/inv-1<`, `http://example.com/rec/invoices/inv-1`, `data-cui-intercept-page="" href="/rec/invoices/inv-1"`, `aria-label="Open as page"`} {
		if !strings.Contains(d, want) {
			t.Errorf("drawer lacks %s", want)
		}
	}
	if strings.Contains(d, ">Copy link<") || strings.Contains(p, "ui-drawer-bar") || strings.Contains(p, "data-cui-intercept-close") || strings.Contains(p, "data-cui-intercept-page") || !strings.Contains(p, ">Copy link<") {
		t.Errorf("drawer/page copy-link or bar mismatch")
	}
}

func TestRecordPanelPage(t *testing.T) {
	x := newInvoiceUI(t)
	a := registerRecordOverlayApp(x, func(b *RecordBuilder) { b.Panel() })
	ctx := x.userCtx("/rec/invoices/inv-1", "", "u1")
	page, err := a.RenderPartialResult(ctx, "/rec/invoices/inv-1")
	if err != nil {
		t.Fatal(err)
	}
	p := string(page.HTML)
	for _, want := range []string{`data-cui-intercept-panel="/rec/invoices/inv-1"`, `href="/rec/invoices"`, `>Open in panel<`, `data-cui-comp="ui-copy-btn"`, `http://example.com/rec/invoices/inv-1`} {
		if !strings.Contains(p, want) {
			t.Errorf("page lacks %s", want)
		}
	}
	if n := strings.Count(p, ">Copy link<"); n != 1 {
		t.Errorf("Copy link drawn %d times, want 1", n)
	}
	drawer, err := a.RenderOverlayResult(ctx, "/rec/invoices/inv-1", "", app.ScreenDrawer)
	if err != nil {
		t.Fatal(err)
	}
	if d := string(drawer.HTML); strings.Contains(d, "data-cui-intercept-panel") || strings.Contains(d, "Open in panel") {
		t.Error("drawer drew Open in panel")
	}
}

// --- Record API Tab ---

func TestAPITabOffByDefault(t *testing.T) {
	x := newInvoiceUI(t)
	if strings.Contains(renderRecord(t, x, "inv-1", nil), "?tab=api") {
		t.Fatal("API tab link drawn without API()")
	}
	tabbed := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").RenderCtx(x.userCtx("/rec/invoices/inv-1", "?tab=api", "u1")))
	if strings.Contains(tabbed, "&#34;id&#34;:") {
		t.Fatal("?tab=api drew JSON with tab off")
	}
}

func TestAPITabShowsRecordAsTheGETReturnsIt(t *testing.T) {
	x := newInvoiceUI(t)
	flat := html.UnescapeString(string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").API().RenderCtx(x.userCtx("/rec/invoices/inv-1", "?tab=api", "u1"))))
	for _, want := range []string{`"id": "inv-1"`, `"number": "INV-1"`, `"token": "tok-secret"`, `"status": "draft"`} {
		if !strings.Contains(flat, want) {
			t.Errorf("API JSON missing %s", want)
		}
	}
	if i, j := strings.Index(flat, `"amount"`), strings.Index(flat, `"customer_id"`); i < 0 || j < 0 || i > j {
		t.Errorf("JSON keys unsorted")
	}
	ch, err := x.host.Crud(mustEntity(t, x, "invoices"))
	if err != nil {
		t.Fatal(err)
	}
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterGet, func(_ context.Context, data any) error {
		if p, ok := data.(*hook.GetPayload); ok && p.Result != nil {
			p.Result["memo"] = "MASKED"
		}
		return nil
	})
	masked := html.UnescapeString(string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").API().RenderCtx(x.userCtx("/rec/invoices/inv-1", "?tab=api", "u1"))))
	if !strings.Contains(masked, `"memo": "MASKED"`) || strings.Contains(masked, "first note") {
		t.Errorf("SECURITY: API JSON mask failed:\n%s", masked)
	}
}

func TestAPITabHidesHiddenColumns(t *testing.T) {
	installOwnerExtractor(t)
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Fields = append(inv.Fields, schema.Field{Name: "user_id", Type: schema.String, Hidden: true})
	inv.Scope = &entity.ScopeConfig{OwnerField: "user_id"}
	ents["invoices"] = inv
	rows := invoiceRows()
	rows["invoices"][0]["user_id"] = "u1"
	x := newTestUI(t, ents, rows, withAPI(map[string]string{"invoices": "/api/invoices"}))
	body := html.UnescapeString(string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").API().RenderCtx(x.userCtx("/rec/invoices/inv-1", "?tab=api", "u1"))))
	if strings.Contains(body, `"user_id"`) || strings.Contains(body, `"u1"`) || !strings.Contains(body, `"number": "INV-1"`) {
		t.Fatalf("SECURITY: API tab hidden column leak or missing field")
	}
}

func TestAPITabNamesRestBaseAndMethods(t *testing.T) {
	x := newInvoiceUI(t)
	body := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").API().RenderCtx(x.userCtx("/rec/invoices/inv-1", "?tab=api", "u1")))
	for _, want := range []string{"/api/invoices", "GET", "POST", "PUT", "PATCH", "DELETE"} {
		if !strings.Contains(body, want) {
			t.Errorf("REST section missing %q", want)
		}
	}
	admin := x.ui.WithAPIPath(func(e *entity.Entity) (string, bool) { return "/wr/" + e.GetName(), true })
	if derived := string(admin.Record("invoices", "inv-1").Base("/rec/invoices").API().RenderCtx(x.userCtx("/rec/invoices/inv-1", "?tab=api", "u1"))); !strings.Contains(derived, "/api/invoices") {
		t.Error("API tab used swapped write base instead of REST base")
	}
}

func TestAPITabRestOffNotice(t *testing.T) {
	x := newTestUI(t, invoiceEntities(), invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
	body := string(x.ui.Record("customers", "cus-1").Base("/rec/customers").API().RenderCtx(x.userCtx("/rec/customers/cus-1", "?tab=api", "u1")))
	if !strings.Contains(body, "This entity is not exposed over REST.") || strings.Contains(body, "/api/customers") {
		t.Fatalf("REST-off notice wrong:\n%s", body)
	}
}

func TestAPITabNamesMCPTools(t *testing.T) {
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Exposure = &entity.ExposureConfig{MCP: true}
	ents["invoices"] = inv
	x := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
	body := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").API().RenderCtx(x.userCtx("/rec/invoices/inv-1", "?tab=api", "u1")))
	for _, want := range []string{"invoices_list", "invoices_get", "invoices_create", "invoices_update", "invoices_delete", "invoices_send", "invoices_mark_paid"} {
		if !strings.Contains(body, want) {
			t.Errorf("MCP section missing %q", want)
		}
	}
	if strings.Contains(body, "invoices_sweep") {
		t.Error("System move leaked into MCP tools")
	}
	off := newInvoiceUI(t)
	offBody := string(off.ui.Record("invoices", "inv-1").Base("/rec/invoices").API().RenderCtx(off.userCtx("/rec/invoices/inv-1", "?tab=api", "u1")))
	if !strings.Contains(offBody, "This entity is not exposed over MCP.") || strings.Contains(offBody, "invoices_list") {
		t.Fatal("MCP-off notice wrong")
	}
}

func TestAPITabLinksLLMIndex(t *testing.T) {
	x := newInvoiceUI(t)
	if body := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").API().RenderCtx(x.userCtx("/rec/invoices/inv-1", "?tab=api", "u1"))); !strings.Contains(body, `href="/api/llm.md"`) {
		t.Fatal("missing /api/llm.md link")
	}
}

func TestAPITabRefusesAnonymous(t *testing.T) {
	x := newInvoiceUI(t)
	body := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").API().RenderCtx(x.ctx("/rec/invoices/inv-1", "?tab=api")))
	if !strings.Contains(body, AccessDeniedTitle.English()) || strings.Contains(body, "tok-secret") || strings.Contains(body, "INV-1") {
		t.Fatalf("SECURITY: anonymous API tab leak")
	}
}

func TestAPITabLinkShape(t *testing.T) {
	x := newInvoiceUI(t)
	if body := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").API().RenderCtx(x.userCtx("/rec/invoices/inv-1", "?tab=api", "u1"))); !strings.Contains(body, `href="/rec/invoices/inv-1?tab=api"`) {
		t.Fatal("missing ?tab=api link")
	}
}

// --- Record Actions, Danger & Header Menu ---

func TestRecordActionRendersAndRuns(t *testing.T) {
	var ran []ActionContext
	x := newTestUIExt(t, invoiceEntities(), invoiceRows(), resendExt("", ui.ButtonGhost, &ran, nil), withAPI(map[string]string{"invoices": "/api/invoices"}))
	body, path, tag := recordActionBody(t, renderRecord(t, x, "inv-1", nil), "Resend receipt")
	if body == nil || path != "/api/invoices/_bulk" || !strings.Contains(tag, "fui-button--ghost") || body["scope"] != "record" || body["ids"] != "inv-1" || body["action"] != "run:resend" {
		t.Fatalf("bad action button: body=%v path=%q tag=%s", body, path, tag)
	}
	if strings.Contains(listHTML(t, x.ui.List("invoices").Bulk(), x.userCtx("/invoices", "", "u1")), "Resend receipt") {
		t.Fatal("record-only action offered on list")
	}
	if code, out := postBulk(t, x, bulkCtx("u1", nil), body); code != http.StatusOK || len(ran) != 1 || !slices.Equal(ran[0].IDs, []string{"inv-1"}) || ran[0].Run == "" {
		t.Fatalf("status %d %v ran=%+v", code, out, ran)
	}
}

func TestRecordScopeRefusals(t *testing.T) {
	var ran []ActionContext
	x := ownedInvoices(t, resendExt("", "", &ran, nil))
	ctx := bulkCtx("u1", nil)
	for name, tc := range map[string]struct {
		body map[string]any
		code int
	}{
		"built-in":      {map[string]any{"action": "delete", "scope": "record", "ids": "a1"}, http.StatusForbidden},
		"two ids":       {map[string]any{"action": "run:resend", "scope": "record", "ids": []string{"a1", "a2"}}, http.StatusUnprocessableEntity},
		"foreign":       {map[string]any{"action": "run:resend", "scope": "record", "ids": "b1"}, http.StatusUnprocessableEntity},
		"list selected": {map[string]any{"action": "run:resend", "scope": "selected", "ids": "a1"}, http.StatusForbidden},
	} {
		if code, out := postBulk(t, x, ctx, tc.body); code != tc.code {
			t.Errorf("%s: status %d %v, want %d", name, code, out, tc.code)
		}
	}
	if len(ran) != 0 || len(invoiceIDs(t, x)) != 4 {
		t.Fatalf("refused request mutated state: ran=%d rows=%d", len(ran), len(invoiceIDs(t, x)))
	}
}

func TestRecordActionPermissionAndFailure(t *testing.T) {
	var ran []ActionContext
	x := newTestUIExt(t, invoiceEntities(), invoiceRows(), resendExt("invoices:resend", "", &ran, context.Canceled), withAPI(map[string]string{"invoices": "/api/invoices"}))
	policy := access.NewRolePolicy()
	grant(t, policy, "root", access.Wildcard)
	grant(t, policy, "clerk", "invoices:resend")
	as := func(role string) context.Context {
		return access.WithRoles(access.WithPolicy(x.userCtx("/rec/invoices/inv-1", "", "u1"), policy), []string{role})
	}
	if strings.Contains(string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").RenderCtx(as("root"))), "Resend receipt") {
		t.Fatal("Wildcard offered named-permission action")
	}
	body := map[string]any{"action": "run:resend", "scope": "record", "ids": "inv-1"}
	if code, _ := postBulk(t, x, bulkCtx("u1", policy, "root"), body); code != http.StatusForbidden || len(ran) != 0 {
		t.Fatalf("Wildcard post = %d ran=%d", code, len(ran))
	}
	if b, _, _ := recordActionBody(t, string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").RenderCtx(as("clerk"))), "Resend receipt"); b == nil {
		t.Fatal("clerk not offered action")
	}
	if code, _ := postBulk(t, x, bulkCtx("u1", policy, "clerk"), body); code != http.StatusInternalServerError || len(ran) != 1 {
		t.Fatalf("failing Run = %d ran=%d", code, len(ran))
	}
}

func TestRecordActionWithBulkOff(t *testing.T) {
	var ran []ActionContext
	ents := invoiceEntities()
	inv := ents["invoices"]
	d := *inv.Display
	d.NoBulk = true
	inv.Display = &d
	ents["invoices"] = inv
	x := newTestUIExt(t, ents, invoiceRows(), resendExt("", "", &ran, nil), withAPI(map[string]string{"invoices": "/api/invoices"}))
	if code, out := postBulk(t, x, bulkCtx("u1", nil), map[string]any{"action": "run:resend", "scope": "record", "ids": "inv-1"}); code != http.StatusOK || len(ran) != 1 {
		t.Fatalf("status %d %v ran=%d", code, out, len(ran))
	}
	if code, _ := postBulk(t, x, bulkCtx("u1", nil), map[string]any{"action": "delete", "scope": "selected", "ids": "inv-1"}); code != http.StatusNotFound {
		t.Fatalf("bulk-off selected = %d, want 404", code)
	}
}

func TestActionVariantChecked(t *testing.T) {
	x := newTestHost(t, invoiceEntities(), invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
	var ran []ActionContext
	if _, err := New(x.host, resendExt("", ui.ButtonVariant("loud"), &ran, nil)); err == nil || !strings.Contains(err.Error(), `"resend"`) {
		t.Fatalf("New = %v, want bad variant error", err)
	}
}

func TestRecordHeaderMenu(t *testing.T) {
	page := renderRecord(t, newInvoiceUI(t), "inv-1", func(b *RecordBuilder) { b.Duplicate().Delete() })
	trigger := strings.Index(page, "fui-menu__trigger--icon")
	if trigger < 0 || !strings.Contains(page, "Actions for INV-1") {
		t.Fatal("missing actions menu")
	}
	for _, want := range []string{`data-hui-copy-target="eui-rec-link"`, `href="/rec/invoices/create?duplicate=inv-1"`, `data-cui-rpc-method="DELETE"`} {
		if strings.Index(page, want) < trigger {
			t.Errorf("%s not in header menu", want)
		}
	}
	for _, tag := range rpcButtonRe.FindAllString(page, -1) {
		if strings.Contains(tag, `data-cui-rpc-method="DELETE"`) && strings.Contains(tag, "fui-button") {
			t.Errorf("Delete still a header button: %s", tag)
		}
	}
	if move := strings.Index(page, "/transitions/send"); move < 0 || move > trigger {
		t.Error("move not before menu")
	}
}

func TestDangerMoveConfirmsFromMenu(t *testing.T) {
	ents := invoiceEntities()
	inv := ents["invoices"]
	st := *inv.States
	st.Transitions = append(append([]entity.Transition(nil), st.Transitions...),
		entity.Transition{Key: "void", Label: "Void", From: []string{"draft"}, To: "paid", Variant: "danger"})
	inv.States = &st
	ents["invoices"] = inv
	x := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
	page := renderRecord(t, x, "inv-1", func(b *RecordBuilder) { b.Delete() })
	trigger := strings.Index(page, "fui-menu__trigger--icon")
	tag, at := tagPosting(page, "/transitions/void")
	if at < 0 || strings.Contains(tag, "fui-button") || at < trigger {
		t.Fatalf("danger move not a menu item: %s", tag)
	}
	for _, want := range []string{`data-cui-confirm-title="Void this invoice?"`, `data-cui-confirm="It moves from Draft to Paid."`, `data-cui-confirm-accept="Void invoice"`, `data-cui-confirm-tone="danger"`, "danger"} {
		if !strings.Contains(tag, want) {
			t.Errorf("danger move missing %s", want)
		}
	}
	if _, del := tagPosting(page, `data-cui-rpc-method="DELETE"`); del < at {
		t.Error("danger move not above Delete")
	}
	if send, _ := tagPosting(page, "/transitions/send"); !strings.Contains(send, "fui-button") {
		t.Error("plain move left header")
	}
}

func TestDangerActionConfirmsFromMenu(t *testing.T) {
	var ran []ActionContext
	x := newTestUIExt(t, invoiceEntities(), invoiceRows(), resendExt("", ui.ButtonDanger, &ran, nil), withAPI(map[string]string{"invoices": "/api/invoices"}))
	page := renderRecord(t, x, "inv-1", nil)
	trigger := strings.Index(page, "fui-menu__trigger--icon")
	tag, at := tagPosting(page, "/api/invoices/_bulk")
	if at < 0 || strings.Contains(tag, "fui-button") || at < trigger {
		t.Fatalf("danger action not menu item: %s", tag)
	}
	for _, want := range []string{`data-cui-confirm-title="Resend receipt?"`, `data-cui-confirm="It runs on INV-1."`, `data-cui-confirm-tone="danger"`} {
		if !strings.Contains(tag, want) {
			t.Errorf("danger action missing %s", want)
		}
	}
}

// --- Drawer Steps ---

type stepScreen struct {
	component.ContextOnly
	x    *testUI
	id   string
	list func(u *UI) *ListBuilder
}

func (s *stepScreen) SetParams(p map[string]string) { s.id = p["id"] }

func (s *stepScreen) RenderCtx(ctx context.Context) render.HTML {
	b := s.x.ui.Record("invoices", s.id).Base("/rec/invoices")
	if s.list != nil {
		b.Steps(s.list(s.x.ui))
	}
	return b.RenderCtx(ctx)
}

func plainList(u *UI) *ListBuilder { return u.List("invoices") }

func stepWorld(t *testing.T, list func(u *UI) *ListBuilder) (*testUI, *app.App) {
	t.Helper()
	installOwnerExtractor(t)
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Fields = append(inv.Fields, schema.Field{Name: "owner_id", Type: schema.String, Hidden: true})
	inv.Scope = &entity.ScopeConfig{OwnerField: "owner_id"}
	inv.Display.Views = []entity.ListView{{Key: "drafts", Where: `status = "draft"`}}
	inv.Display.Facets = []string{"status"}
	ents["invoices"] = inv
	rows := invoiceRows()
	rows["invoices"] = []map[string]any{
		{"id": "a1", "number": "A-1", "token": "z", "status": "draft", "owner_id": "u1"},
		{"id": "a2", "number": "A-2", "token": "m", "status": "open", "owner_id": "u1"},
		{"id": "a3", "number": "A-3", "token": "a", "status": "draft", "owner_id": "u1"},
		{"id": "b1", "number": "B-1", "token": "b", "status": "draft", "owner_id": "u2"},
	}
	x := newTestUIExt(t, ents, rows, Extensions{}, withAPI(map[string]string{"invoices": "/api/invoices"}))
	a := app.NewApp("rec")
	a.Register("/rec/invoices", &stepScreen{x: x, list: list}, nil)
	a.Register("/rec/invoices/:id", &stepScreen{x: x, list: list}, nil, app.InterceptFrom("/rec/invoices", app.ScreenDrawer))
	return x, a
}

func drawerSteps(t *testing.T, x *testUI, a *app.App, id, origin string) (prev, next string, ok bool) {
	t.Helper()
	res, err := a.RenderOverlayResult(x.userCtx("/rec/invoices/"+id, "", "u1"), "/rec/invoices/"+id, origin, app.ScreenDrawer)
	if err != nil {
		t.Fatal(err)
	}
	ctls := stepCtlRe.FindAllStringSubmatch(string(res.HTML), -1)
	if len(ctls) == 0 {
		return "", "", false
	}
	if len(ctls) != 2 {
		t.Fatalf("want 2 step controls, got %d", len(ctls))
	}
	href := func(tag string) string {
		if m := stepHrefRe.FindStringSubmatch(tag); m != nil {
			return m[1]
		}
		return ""
	}
	return href(ctls[0][0]), href(ctls[1][0]), true
}

func TestDrawerStepsFollowTheList(t *testing.T) {
	x, a := stepWorld(t, plainList)
	for _, tc := range []struct{ name, id, origin, prev, next string }{
		{"ascending", "a2", "/rec/invoices?sort=number", "/rec/invoices/a1", "/rec/invoices/a3"},
		{"descending", "a2", "/rec/invoices?sort=number&dir=desc", "/rec/invoices/a3", "/rec/invoices/a1"},
		{"first", "a1", "/rec/invoices?sort=number", "", "/rec/invoices/a2"},
		{"last, before a foreign row", "a3", "/rec/invoices?sort=number", "/rec/invoices/a2", ""},
		{"masked sort refused", "a2", "/rec/invoices?sort=token", "/rec/invoices/a1", "/rec/invoices/a3"},
	} {
		prev, next, ok := drawerSteps(t, x, a, tc.id, tc.origin)
		if !ok || prev != tc.prev || next != tc.next {
			t.Errorf("%s: got %q, %q (%v), want %q, %q", tc.name, prev, next, ok, tc.prev, tc.next)
		}
	}
}

func TestDrawerStepsOnlyOverTheList(t *testing.T) {
	x, a := stepWorld(t, plainList)
	if _, _, ok := drawerSteps(t, x, a, "a2", "/rec/customers/cus-1?sort=number"); ok {
		t.Error("steps drawn over another page")
	}
	page, err := a.RenderPartialResult(x.userCtx("/rec/invoices/a2", "", "u1"), "/rec/invoices/a2")
	if err != nil {
		t.Fatal(err)
	}
	if stepCtlRe.MatchString(string(page.HTML)) {
		t.Error("steps drawn on full page")
	}
	for _, listFn := range []func(*UI) *ListBuilder{
		nil,
		func(u *UI) *ListBuilder { return u.List("customers") },
		func(u *UI) *ListBuilder { return u.List("invoices").Key("Inv") },
	} {
		x, a = stepWorld(t, listFn)
		if _, _, ok := drawerSteps(t, x, a, "a2", "/rec/invoices"); ok {
			t.Error("steps drawn for mismatched/invalid list")
		}
	}
}

func TestDrawerStepsKeepListConfig(t *testing.T) {
	for _, tc := range []struct {
		name, origin string
		list         func(u *UI) *ListBuilder
	}{
		{"keyed view", "/rec/invoices?inv_sort=number&inv_dir=desc", func(u *UI) *ListBuilder { return u.List("invoices").Key("inv").View("drafts") }},
		{"pinned", "/rec/invoices?sort=number&dir=desc", func(u *UI) *ListBuilder { return u.List("invoices").Where("status", "draft") }},
		{"pinned, facet on pin", "/rec/invoices?sort=number&dir=desc&f_status=open", func(u *UI) *ListBuilder { return u.List("invoices").Where("status", "draft") }},
	} {
		x, a := stepWorld(t, tc.list)
		if prev, next, ok := drawerSteps(t, x, a, "a3", tc.origin); !ok || prev != "" || next != "/rec/invoices/a1" {
			t.Errorf("%s: got %q, %q (%v)", tc.name, prev, next, ok)
		}
	}
}

func checkDrawerStepsQuery(t *testing.T, query string) {
	t.Helper()
	columnsList := func(u *UI) *ListBuilder { return u.List("invoices").Base("/rec/invoices").ColumnsMenu() }
	rowRe := regexp.MustCompile(`href="(/rec/invoices/a\d)"`)
	x, a := stepWorld(t, columnsList)
	rows := []string{""}
	for _, m := range rowRe.FindAllStringSubmatch(listHTML(t, columnsList(x.ui), x.userCtx("/rec/invoices", query, "u1")), -1) {
		rows = append(rows, m[1])
	}
	rows = append(slices.Compact(rows), "")
	if len(rows) != 5 {
		t.Fatalf("%s: list shows %q, want 3 rows", query, rows)
	}
	for i, row := range rows[1:4] {
		if prev, next, ok := drawerSteps(t, x, a, strings.TrimPrefix(row, "/rec/invoices/"), "/rec/invoices"+query); !ok || prev != rows[i] || next != rows[i+2] {
			t.Errorf("%s: %s steps = %q, %q (%v), want %q, %q", query, row, prev, next, ok, rows[i], rows[i+2])
		}
	}
}

func TestDrawerStepsFollowTheColumnsMenu(t *testing.T) {
	checkDrawerStepsQuery(t, "?sort=status&dir=desc")
	checkDrawerStepsQuery(t, "?sort=status&dir=desc&cols=number")
}

// --- Delete Undo & Scriptless Save ---

type undoAction struct {
	Label string            `json:"label"`
	Attrs map[string]string `json:"attrs"`
}

func undoOf(t *testing.T, page string) *undoAction {
	t.Helper()
	tag, at := tagPosting(page, `data-cui-rpc-method="DELETE"`)
	if at < 0 {
		t.Fatalf("no Delete renders:\n%s", page)
	}
	raw := page[at : at+strings.Index(page[at:], ">")]
	m := successActionRe.FindStringSubmatch(raw)
	if m == nil {
		return nil
	}
	var a undoAction
	if err := json.Unmarshal([]byte(html.UnescapeString(m[1])), &a); err != nil {
		t.Fatalf("bad success action JSON: %v\n%s", err, tag)
	}
	return &a
}

func notesRecord(x *testUI, ctx context.Context, tune func(*RecordBuilder)) string {
	b := x.ui.Record("notes", "n1").Base("/notes").Delete()
	if tune != nil {
		tune(b)
	}
	return string(b.RenderCtx(ctx))
}

func notesList(x *testUI, ctx context.Context, tune func(*ListBuilder)) string {
	b := x.ui.List("notes").Delete()
	if tune != nil {
		tune(b)
	}
	return string(b.RenderCtx(ctx))
}

func TestDeleteToastCarriesUndo(t *testing.T) {
	x := deletedUI(t)
	for name, page := range map[string]string{
		"record": notesRecord(x, x.userCtx("/notes/n1", "", "u1"), func(b *RecordBuilder) { b.Undo() }),
		"row":    notesList(x, x.userCtx("/notes", "", "u1"), func(b *ListBuilder) { b.Undo() }),
	} {
		a := undoOf(t, page)
		if a == nil || a.Label != "Undo" || a.Attrs["data-cui-rpc"] != "/api/notes/n1/_restore" || a.Attrs["data-cui-rpc-method"] != "POST" {
			t.Fatalf("%s: bad Undo action %+v", name, a)
		}
		tag, _ := tagPosting(page, `data-cui-rpc-method="DELETE"`)
		if !strings.Contains(tag, `data-cui-confirm="It can be restored afterwards."`) || !strings.Contains(tag, `data-cui-rpc-success-toast="Note deleted"`) {
			t.Errorf("%s: bad delete attrs: %s", name, tag)
		}
	}
}

func TestDeleteUndoOffByDefault(t *testing.T) {
	x := deletedUI(t)
	if undoOf(t, notesRecord(x, x.userCtx("/notes/n1", "", "u1"), nil)) != nil || undoOf(t, notesList(x, x.userCtx("/notes", "", "u1"), nil)) != nil {
		t.Error("Undo present without opting in")
	}
}

func TestHardDeleteHasNoUndo(t *testing.T) {
	cfg := notesConfig()
	cfg.Scope = nil
	x := newTestUI(t, map[string]entity.EntityConfig{"notes": cfg}, map[string][]map[string]any{"notes": {{"id": "n1", "name": "live one", "status": "open"}}}, withAPI(map[string]string{"notes": "/api/notes"}))
	page := notesRecord(x, x.userCtx("/notes/n1", "", "u1"), func(b *RecordBuilder) { b.Undo() })
	if undoOf(t, page) != nil {
		t.Error("hard delete offers Undo")
	}
	if tag, _ := tagPosting(page, `data-cui-rpc-method="DELETE"`); !strings.Contains(tag, `data-cui-confirm="This cannot be undone."`) {
		t.Errorf("hard delete confirm wrong: %s", tag)
	}
}

func TestUndoNeedsUpdatePermission(t *testing.T) {
	cfg := notesConfig()
	cfg.Exposure = &entity.ExposureConfig{Public: true, Access: entity.AccessControl{Update: "notes:update", Delete: "notes:delete"}}
	x := newTestUI(t, map[string]entity.EntityConfig{"notes": cfg}, map[string][]map[string]any{"notes": notesRows()}, withAPI(map[string]string{"notes": "/api/notes"}))
	policy := access.NewRolePolicy()
	policy.Register("notes:update", "notes:delete")
	grant(t, policy, "deleter", "notes:delete")
	grant(t, policy, "editor", "notes:update", "notes:delete")
	as := func(path, role string) context.Context {
		return access.WithRoles(access.WithPolicy(x.userCtx(path, "", "u1"), policy), []string{role})
	}
	if undoOf(t, notesRecord(x, as("/notes/n1", "deleter"), func(b *RecordBuilder) { b.Undo() })) != nil {
		t.Error("SECURITY: deleter offered restore on record")
	}
	if undoOf(t, notesList(x, as("/notes", "deleter"), func(b *ListBuilder) { b.Undo() })) != nil {
		t.Error("SECURITY: deleter offered restore on row")
	}
	if undoOf(t, notesRecord(x, as("/notes/n1", "editor"), func(b *RecordBuilder) { b.Undo() })) == nil {
		t.Error("editor lost Undo")
	}
}

func TestScriptlessEditSavesAndRedirects(t *testing.T) {
	x := newInvoiceUI(t)
	maskToken(t, x)
	x.ui = x.ui.WithScriptlessEdits()
	body := renderRecord(t, x, "inv-1", nil)
	action := formAction(t, body, "eui-invoices-form")
	if action != "/api/invoices/inv-1/_save?back=%2Frec%2Finvoices%2Finv-1" {
		t.Fatalf("action = %q", action)
	}
	if !strings.Contains(openTagWithID(t, body, "eui-invoices-form"), `data-cui-rpc="/api/invoices/inv-1"`) {
		t.Fatal("runtime lost CRUD route")
	}
	vals := formFields(body, "eui-invoices-form")
	vals["number"] = "INV-1b"
	w := postNative(t, x, action, vals)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/rec/invoices/inv-1" || !strings.Contains(renderRecord(t, x, "inv-1", nil), "INV-1b") {
		t.Fatalf("scriptless save failed: %d %q", w.Code, w.Header().Get("Location"))
	}
	if formAction(t, body, "eui-invoices-replace-token") != action {
		t.Fatal("Replace form action mismatch")
	}
	if w = postNative(t, x, action, map[string]string{"token": "tok-new"}); w.Code != http.StatusSeeOther || storedToken(t, x) != "tok-new" {
		t.Fatalf("scriptless Replace failed: %d %q", w.Code, storedToken(t, x))
	}
}

func TestScriptlessSaveRefusals(t *testing.T) {
	x := newInvoiceUI(t)
	x.ui = x.ui.WithScriptlessEdits()
	vals := map[string]string{"number": "INV-evil"}
	for name, tc := range map[string]struct {
		action string
		tune   func(*http.Request)
		want   int
	}{
		"cross-site":    {"/api/invoices/inv-1/_save?back=%2Frec", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }, http.StatusForbidden},
		"absolute back": {"/api/invoices/inv-1/_save?back=https%3A%2F%2Fevil.example%2F", nil, http.StatusBadRequest},
		"no back":       {"/api/invoices/inv-1/_save", nil, http.StatusBadRequest},
		"urlencoded":    {"/api/invoices/inv-1/_save?back=%2Frec", func(r *http.Request) { r.Header.Set("Content-Type", "application/x-www-form-urlencoded") }, http.StatusUnsupportedMediaType},
		"unknown id":    {"/api/invoices/nope/_save?back=%2Frec", nil, http.StatusNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			if w := sendNativeSave(t, x, tc.action, vals, tc.tune); w.Code != tc.want {
				t.Fatalf("answered %d (%s), want %d", w.Code, w.Body, tc.want)
			}
		})
	}
	if strings.Contains(renderRecord(t, x, "inv-1", nil), "INV-evil") {
		t.Fatal("refused save wrote record")
	}
}

func TestEditFormActionUnchangedWithoutOptIn(t *testing.T) {
	x := newInvoiceUI(t)
	maskToken(t, x)
	body := renderRecord(t, x, "inv-1", nil)
	for _, id := range []string{"eui-invoices-form", "eui-invoices-replace-token"} {
		if got := formAction(t, body, id); got != "/api/invoices/inv-1" {
			t.Errorf("%s action = %q", id, got)
		}
	}
	if x.ui.ScriptlessEdits() {
		t.Error("ScriptlessEdits true without opt-in")
	}
}

// --- Tab Counts, Screen Check, Activity, Side Panels, Title, Misc ---

func TestRecordTabsCountTheirRows(t *testing.T) {
	rows := invoiceRows()
	rows["invoices"] = append(rows["invoices"], map[string]any{"id": "inv-2", "number": "INV-2", "amount": "5.00", "status": "draft", "customer_id": "cus-1"})
	rows["payments"] = []map[string]any{
		{"id": "p1", "invoice_id": "inv-1", "amount": "10.00"},
		{"id": "p2", "invoice_id": "inv-1", "amount": "20.00"},
		{"id": "p3", "invoice_id": "inv-2", "amount": "30.00"},
	}
	x := newTestUI(t, invoiceEntities(), rows, withAPI(map[string]string{"invoices": "/api/invoices", "payments": "/api/payments"}),
		withAudit(fakeAudit{entries: []AuditEntry{{Operation: "create"}, {Operation: "update"}, {Operation: "update"}}}))
	body := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").Related("payments").Activity().RenderCtx(x.userCtx("/rec/invoices/inv-1", "", "u1")))
	if tabBadge(t, body, "related") != "2" || tabBadge(t, body, "activity") != "3" || tabBadge(t, body, "edit") != "" {
		t.Errorf("tab badges wrong")
	}
}

func TestRecordRelatedCountIsScoped(t *testing.T) {
	installOwnerExtractor(t)
	ents := invoiceEntities()
	pay := ents["payments"]
	pay.Fields = append(pay.Fields, schema.Field{Name: "user_id", Type: schema.String, Hidden: true})
	pay.Scope = &entity.ScopeConfig{OwnerField: "user_id"}
	ents["payments"] = pay
	rows := invoiceRows()
	rows["payments"] = []map[string]any{
		{"id": "p1", "invoice_id": "inv-1", "amount": "10.00", "user_id": "u1"},
		{"id": "p2", "invoice_id": "inv-1", "amount": "20.00", "user_id": "u2"},
		{"id": "p3", "invoice_id": "inv-1", "amount": "30.00", "user_id": "u2"},
	}
	x := newTestUI(t, ents, rows, withAPI(map[string]string{"invoices": "/api/invoices", "payments": "/api/payments"}))
	body := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").Related("payments").RenderCtx(x.userCtx("/rec/invoices/inv-1", "", "u1")))
	if got := tabBadge(t, body, "related"); got != "1" {
		t.Errorf("SECURITY: Related counts %q, want 1", got)
	}
}

func TestRecordRelatedCountHonorsBeforeList(t *testing.T) {
	rows := invoiceRows()
	rows["payments"] = []map[string]any{{"id": "p1", "invoice_id": "inv-1", "amount": "10.00"}, {"id": "p2", "invoice_id": "inv-1", "amount": "20.00"}}
	x := newTestUI(t, invoiceEntities(), rows, withAPI(map[string]string{"invoices": "/api/invoices", "payments": "/api/payments"}))
	ch, err := x.host.Crud(mustEntity(t, x, "payments"))
	if err != nil {
		t.Fatal(err)
	}
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeList, func(_ context.Context, data any) error {
		data.(*hook.ListPayload).AddWhere("amount < $1", "15")
		return nil
	})
	body := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").Related("payments").RenderCtx(x.userCtx("/rec/invoices/inv-1", "", "u1")))
	if got := tabBadge(t, body, "related"); got != "1" {
		t.Errorf("SECURITY: Related counts %q past BeforeList, want 1", got)
	}
}

func TestRelatedCountUsesListView(t *testing.T) {
	ents := invoiceEntities()
	pay := ents["payments"]
	pay.Fields = append(pay.Fields, schema.Field{Name: "kind", Type: schema.String})
	pay.Display = &entity.DisplayConfig{Views: []entity.ListView{{Key: "card", Where: `kind = "card"`, Default: true}}}
	ents["payments"] = pay
	rows := invoiceRows()
	rows["payments"] = []map[string]any{
		{"id": "p1", "invoice_id": "inv-1", "amount": "10.00", "kind": "card"},
		{"id": "p2", "invoice_id": "inv-1", "amount": "20.00", "kind": "cash"},
		{"id": "p3", "invoice_id": "inv-1", "amount": "30.00", "kind": "card"},
	}
	x := newTestUI(t, ents, rows, withAPI(map[string]string{"invoices": "/api/invoices", "payments": "/api/payments"}))
	rec := func(q string) string {
		return string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").Related("payments").RenderCtx(x.userCtx("/rec/invoices/inv-1", q, "u1")))
	}
	if got := tabBadge(t, rec(""), "related"); got != "2" {
		t.Errorf("Related counts %q, want 2", got)
	}
	if got := tabBadge(t, rec(`?payments_filter=amount+%3E%3D+%2225%22`), "related"); got != "1" {
		t.Errorf("Related counts %q, want 1", got)
	}
}

type screensHost struct {
	*testHost
	screens map[string]bool
}

func (h screensHost) HasScreen(path string) (bool, bool) { return h.screens[path], true }

type countingHost struct {
	*testHost
	calls *int
}

func (h countingHost) HasScreen(string) (bool, bool) { *h.calls++; return false, true }

func TestListWarnsWhenRecordScreenMissing(t *testing.T) {
	x := newTestHost(t, map[string]entity.EntityConfig{"orders": ordersConfig()}, map[string][]map[string]any{"orders": ordersRows()})
	const warning = "no screen serves"
	logs := captureLogs(t, slog.LevelWarn)
	u, err := New(screensHost{x.host, map[string]bool{}}, Extensions{})
	if err != nil {
		t.Fatal(err)
	}
	listHTML(t, u.List("orders"), x.ctx("/orders", ""))
	listHTML(t, u.List("orders"), x.ctx("/orders", "?orders_page=1"))
	if strings.Count(logs.String(), warning) != 1 || !strings.Contains(logs.String(), "/orders/:id") {
		t.Fatalf("bad warning log:\n%s", logs)
	}
	logs.Reset()
	listHTML(t, u.WithAPIPath(func(*entity.Entity) (string, bool) { return "", false }).List("orders").Base("/desk/orders"), x.ctx("/desk", ""))
	if !strings.Contains(logs.String(), warning) {
		t.Error("WithAPIPath lost warning")
	}
	logs.Reset()
	served, err := New(screensHost{x.host, map[string]bool{"/orders/o1": true, "/orders/o2": true}}, Extensions{})
	if err != nil {
		t.Fatal(err)
	}
	listHTML(t, served.List("orders"), x.ctx("/orders", ""))
	plain, err := New(x.host, Extensions{})
	if err != nil {
		t.Fatal(err)
	}
	listHTML(t, plain.List("orders"), x.ctx("/orders", ""))
	if logs.Len() != 0 {
		t.Errorf("unexpected warning:\n%s", logs)
	}
}

func TestNoLinksListDoesNotWarn(t *testing.T) {
	x := newTestHost(t, map[string]entity.EntityConfig{"orders": ordersConfig()}, map[string][]map[string]any{"orders": ordersRows()})
	logs := captureLogs(t, slog.LevelWarn)
	u, err := New(screensHost{x.host, map[string]bool{}}, Extensions{})
	if err != nil {
		t.Fatal(err)
	}
	listHTML(t, u.List("orders").NoLinks(), x.ctx("/orders", ""))
	if logs.Len() != 0 {
		t.Errorf("NoLinks warned:\n%s", logs)
	}
}

func TestRecordScreenCheckIsBounded(t *testing.T) {
	x := newTestHost(t, map[string]entity.EntityConfig{"orders": ordersConfig()}, map[string][]map[string]any{"orders": ordersRows()})
	logs := captureLogs(t, slog.LevelWarn)
	calls := 0
	u, err := New(countingHost{x.host, &calls}, Extensions{})
	if err != nil {
		t.Fatal(err)
	}
	listHTML(t, u.List("orders"), x.ctx("/orders", ""))
	listHTML(t, u.List("orders"), x.ctx("/orders", "?orders_page=1"))
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
	for i := range maxCheckedBases + 50 {
		u.checkRecordScreen(x.ctx("/", ""), "orders", "/u/"+strconv.Itoa(i)+"/orders", "o1")
	}
	if calls > maxCheckedBases || strings.Count(logs.String(), "no screen serves") > maxCheckedBases {
		t.Errorf("unbounded screen checks: calls=%d", calls)
	}
}

func TestActivityListsWireNamedFields(t *testing.T) {
	wantActivityForChange(t,
		map[string]any{"issuedOn": "2026-01-05", "customerId": "c1", "memo": "same"},
		map[string]any{"issuedOn": "2026-02-09", "customerId": "c1", "memo": "same"},
		`data-cui-internal="">Issued On</span>`,
		`data-cui-internal="">Customer</span>`, `data-cui-internal="">Memo</span>`)
}

func TestActivityActorName(t *testing.T) {
	trail := withAudit(fakeAudit{entries: []AuditEntry{{At: time.Now(), Actor: "u1", Operation: "create"}}})
	x := newInvoiceUI(t, trail)
	x.ui = x.ui.WithActorName(func(_ context.Context, id string) string { return "<b>ana</b>@" + id })
	if body := activityBody(t, x); !strings.Contains(body, "&lt;b&gt;ana&lt;/b&gt;@u1") || strings.Contains(body, "<b>ana</b>") {
		t.Fatalf("actor name unescaped:\n%s", body)
	}
	x = newInvoiceUI(t, trail)
	x.ui = x.ui.WithActorName(func(context.Context, string) string { panic("account store down: secret-dsn") })
	if body := activityBody(t, x); !strings.Contains(body, "<strong>u1</strong>") || strings.Contains(body, "secret-dsn") {
		t.Fatalf("panicking actor resolver failed:\n%s", body)
	}
}

func TestSnapshotTitle(t *testing.T) {
	x := newInvoiceUI(t)
	ctx := x.userCtx("/rec/invoices", "", "u1")
	if got, ok := x.ui.SnapshotTitle(ctx, "invoices", map[string]any{"number": "INV-9"}); !ok || got != "INV-9" {
		t.Fatalf("SnapshotTitle = %q, %v", got, ok)
	}
	if _, ok := x.ui.SnapshotTitle(ctx, "no_such_entity", map[string]any{}); ok {
		t.Fatal("unknown entity returned true")
	}
	ents := invoiceEntities()
	cfg := ents["invoices"]
	d := *cfg.Display
	d.TitleFields = []string{"token"}
	cfg.Display = &d
	ents["invoices"] = cfg
	x = newTestUI(t, ents, invoiceRows())
	if got, ok := x.ui.SnapshotTitle(ctx, "invoices", map[string]any{"token": "tok-secret"}); !ok || got != "Invoice" {
		t.Fatalf("masked title = %q, %v; want Invoice", got, ok)
	}
}

func TestActivityEmptyUpdateReadsAsSave(t *testing.T) {
	wantActivityForChange(t,
		map[string]any{"number": "INV-1", "token": "a", "updatedAt": "2026-01-01T00:00:00Z"},
		map[string]any{"number": "INV-1", "token": "b", "updatedAt": "2026-01-02T00:00:00Z"},
		"<strong>u1</strong> saved this invoice", "made changes", "fui-change-list")
}

func sidePanel(seen *Record) SidePanel {
	return SidePanel{Key: "billing", Title: testPhrase("Billing contact"), Build: func(rc RecordContext) (component.Component, error) {
		*seen = rc.Record
		return staticComp("<p>panel for " + rc.Record.ID + "</p>"), nil
	}}
}

func TestRecordSidePanelDraws(t *testing.T) {
	var seen Record
	x := newTestUIExt(t, invoiceEntities(), invoiceRows(), Extensions{Entities: map[string]Extension{
		"invoices": {Side: []SidePanel{sidePanel(&seen)}, Tabs: []Tab{{Key: "notes", Build: func(TabContext) (component.Component, error) {
			return staticComp("<p>notes</p>"), nil
		}}}},
	}}, withAPI(map[string]string{"invoices": "/api/invoices"}))
	body := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").RenderCtx(x.userCtx("/rec/invoices/inv-1", "", "u1")))
	if !strings.Contains(body, "<p>panel for inv-1</p>") || !strings.Contains(body, "Billing contact") || seen.ID != "inv-1" || seen.Values == nil {
		t.Fatalf("side panel not drawn properly: seen=%+v", seen)
	}
	if side := body[strings.Index(body, i18nui.EntityDetails.English()):]; !strings.Contains(side, "panel for inv-1") {
		t.Fatal("side panel not after Details")
	}
	other := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").RenderCtx(x.userCtx("/rec/invoices/inv-1", "?tab=notes", "u1")))
	if !strings.Contains(other, "<p>notes</p>") || strings.Contains(other, "panel for inv-1") {
		t.Fatal("side panel drew outside Edit")
	}
}

func TestRecordSidePanelNotOnCreate(t *testing.T) {
	var seen Record
	x := newTestUIExt(t, invoiceEntities(), invoiceRows(), Extensions{Entities: map[string]Extension{
		"invoices": {Side: []SidePanel{sidePanel(&seen)}},
	}}, withAPI(map[string]string{"invoices": "/api/invoices"}))
	if body := string(x.ui.Create("invoices").Base("/rec/invoices").RenderCtx(x.userCtx("/rec/invoices/create", "", "u1"))); strings.Contains(body, "panel for") || seen.ID != "" {
		t.Fatal("create form drew side panel")
	}
}

func TestRecordPanickingSidePanelFailsPanelOnly(t *testing.T) {
	x := newTestUIExt(t, invoiceEntities(), invoiceRows(), Extensions{Entities: map[string]Extension{
		"invoices": {Side: []SidePanel{{Key: "boom", Title: testPhrase("Boom"), Build: func(RecordContext) (component.Component, error) { panic("kaboom") }}}},
	}}, withAPI(map[string]string{"invoices": "/api/invoices"}))
	body := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").RenderCtx(x.userCtx("/rec/invoices/inv-1", "", "u1")))
	want := strings.ReplaceAll(i18nui.EntitySlotFailed.English(), "'", "&#39;")
	if !strings.Contains(body, want) || strings.Contains(body, "kaboom") || !strings.Contains(body, `name="number"`) {
		t.Fatalf("side panel panic handling failed:\n%s", body)
	}
}

func TestSidePanelChecks(t *testing.T) {
	build := func(RecordContext) (component.Component, error) { return staticComp(""), nil }
	for name, panels := range map[string][]SidePanel{
		"bad key":   {{Key: "Bad Key", Build: build}},
		"duplicate": {{Key: "a", Build: build}, {Key: "a", Build: build}},
		"no build":  {{Key: "a"}},
	} {
		t.Run(name, func(t *testing.T) {
			x := newTestHost(t, invoiceEntities(), invoiceRows())
			if _, err := New(x.host, Extensions{Entities: map[string]Extension{"invoices": {Side: panels}}}); err == nil {
				t.Fatal("New accepted bad panel")
			}
		})
	}
}

func TestRecordTitleNamesReadableRecord(t *testing.T) {
	x := newInvoiceUI(t)
	ctx := asUser(context.Background(), "u1")
	if got, ok := x.ui.RecordTitle(ctx, "invoices", "inv-1"); !ok || got != "INV-1" {
		t.Fatalf("RecordTitle = %q, %v", got, ok)
	}
	if _, ok := x.ui.RecordTitle(ctx, "invoices", "no-such-id"); ok {
		t.Fatal("missing id named title")
	}
	if _, ok := x.ui.RecordTitle(ctx, "nope", "inv-1"); ok {
		t.Fatal("unknown entity named title")
	}
}

func TestRecordTitleRefusesDeniedRow(t *testing.T) {
	entities := invoiceEntities()
	inv := entities["invoices"]
	inv.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: "invoices:read"}}
	entities["invoices"] = inv
	x := newTestUI(t, entities, invoiceRows())
	policy := access.NewRolePolicy()
	grant(t, policy, "reader", "invoices:read")
	base := access.WithRoles(access.WithPolicy(asUser(context.Background(), "u1"), policy), []string{"reader"})
	if _, ok := x.ui.RecordTitle(base, "invoices", "inv-1"); !ok {
		t.Fatal("reader got no title")
	}
	denied := access.WithDecider(base, func(_ context.Context, _ []string, _ access.Permission, ref access.Ref) access.Decision {
		if ref.ID == "inv-1" {
			return access.DecisionDeny
		}
		return access.DecisionAbstain
	})
	if got, ok := x.ui.RecordTitle(denied, "invoices", "inv-1"); ok {
		t.Fatalf("denied row named %q", got)
	}
	if got, ok := x.ui.RecordTitle(access.WithPolicy(asUser(context.Background(), "u1"), policy), "invoices", "inv-1"); ok {
		t.Fatalf("unprivileged caller got %q", got)
	}
}

func TestCreateReturnsToItsOrigin(t *testing.T) {
	x := newInvoiceUI(t)
	a := app.NewApp("rec")
	scr := &fnScreen{render: func(ctx context.Context, _ map[string]string) render.HTML {
		return x.ui.Create("invoices").Base("/rec/invoices").RenderCtx(ctx)
	}}
	a.Register("/rec/invoices/create", scr, nil, app.InterceptFrom("/rec/invoices", app.ScreenDrawer))
	ctx := x.userCtx("/rec/invoices/create", "prefill_customer_id=c-1", "u1")
	drawer, err := a.RenderOverlayResult(ctx, "/rec/invoices/create", "/rec/customers/c-1?tab=related", app.ScreenDrawer)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(drawer.HTML), `data-cui-rpc-navigate="/rec/customers/c-1"`) {
		t.Error("drawer create does not return to origin")
	}
	page, err := a.RenderPartialResult(ctx, "/rec/invoices/create")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(page.HTML), `data-cui-rpc-navigate="/rec/invoices"`) {
		t.Error("page create does not land on list")
	}
}

func TestRefusedScreenKeepsItsHeading(t *testing.T) {
	x := newTestUI(t, map[string]entity.EntityConfig{"notes": {Fields: fields(schema.Field{Name: "title", Type: schema.String})}},
		map[string][]map[string]any{"notes": {{"id": "n1", "title": "classified note"}}})
	list := listHTML(t, x.ui.List("notes"), x.ctx("/notes", ""))
	if !strings.Contains(list, "<h1") || !strings.Contains(list, AccessDeniedTitle.English()) {
		t.Error("refused list missing h1/notice")
	}
	sub := listHTML(t, x.ui.List("notes").Heading("Notes", 2), x.ctx("/notes", ""))
	if strings.Contains(sub, "<h1") || !strings.Contains(sub, "<h2") {
		t.Error("refused level-2 list heading wrong")
	}
	inv := newInvoiceUI(t)
	rec := string(inv.ui.Record("invoices", "inv-1").Base("/rec/invoices").RenderCtx(inv.ctx("/rec/invoices/inv-1", "")))
	if !strings.Contains(rec, "<h1") || !strings.Contains(rec, AccessDeniedTitle.English()) || strings.Contains(rec, "inv-1") {
		t.Error("refused record heading or id leak")
	}
}

func TestRecordBoolTextMatchesList(t *testing.T) {
	cfg := entity.EntityConfig{
		Fields:   []schema.Field{{Name: "name", Type: schema.String}, {Name: "active", Type: schema.Bool}},
		Exposure: &entity.ExposureConfig{Public: true},
	}.WithTimestamps(false)
	x := newTestUI(t, map[string]entity.EntityConfig{"flags": cfg}, nil)
	ctx := x.ctx("/flags", "")
	m, err := x.ui.meta("flags")
	if err != nil {
		t.Fatal(err)
	}
	field := schema.Field{Type: schema.Bool, Name: "active"}
	fb := &formBuilder{m: m}
	for _, value := range []any{nil, "", false, true, "0", "1", int64(0), int64(1)} {
		row := map[string]any{"active": value}
		list := x.ui.plainText(ctx, &listState{m: m}, labelResolver{}, field, row, "active")
		if list == "" {
			list = string(muted())
		}
		if record := string(fb.display(ctx, field, row)); record != list {
			t.Errorf("record text for %#v = %q, list = %q", value, record, list)
		}
	}
}

func TestNoLinksListKeepsNew(t *testing.T) {
	x := newInvoiceUI(t)
	body := string(x.ui.List("invoices").Base("/rec/invoices").NoLinks().RenderCtx(x.userCtx("/rec/invoices", "", "u1")))
	if !strings.Contains(body, `href="/rec/invoices/create"`) || strings.Contains(body, `href="/rec/invoices/inv-1"`) || strings.Contains(body, "fui-menu") {
		t.Errorf("NoLinks list mismatch:\n%s", body)
	}
}
