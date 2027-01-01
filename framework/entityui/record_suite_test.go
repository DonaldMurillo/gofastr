package entityui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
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

type memSavedViews struct {
	mu    sync.Mutex
	next  int
	views map[string]memSavedView
}

type memSavedView struct {
	owner string
	v     SavedView
}

func newMemSavedViews() *memSavedViews { return &memSavedViews{views: map[string]memSavedView{}} }

func ownerOf(ctx context.Context) (string, error) {
	u, ok := handler.GetUser(ctx)
	if !ok || u == nil {
		return "", errors.New("no user")
	}
	id, ok := u.(interface{ GetID() string })
	if !ok {
		return "", errors.New("no user id")
	}
	return id.GetID(), nil
}

func (m *memSavedViews) List(ctx context.Context, entityName string) ([]SavedView, error) {
	owner, err := ownerOf(ctx)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []SavedView
	for _, mv := range m.views {
		if mv.owner == owner && mv.v.Entity == entityName {
			out = append(out, mv.v)
		}
	}
	slices.SortFunc(out, func(a, b SavedView) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func (m *memSavedViews) Get(ctx context.Context, entityName, id string) (SavedView, error) {
	owner, err := ownerOf(ctx)
	if err != nil {
		return SavedView{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	mv, ok := m.views[id]
	if !ok || mv.owner != owner || mv.v.Entity != entityName {
		return SavedView{}, ErrSavedViewNotFound
	}
	return mv.v, nil
}

func (m *memSavedViews) Create(ctx context.Context, v SavedView) (SavedView, error) {
	owner, err := ownerOf(ctx)
	if err != nil {
		return SavedView{}, err
	}
	if strings.TrimSpace(v.Name) == "" {
		return SavedView{}, ErrSavedViewBlank
	}
	if len(v.Name) > SavedViewNameMax || len(v.Filter) > SavedViewFilterMax || len(v.Columns) > SavedViewColumnsMax {
		return SavedView{}, ErrSavedViewTooLong
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, mv := range m.views {
		if mv.owner != owner || mv.v.Entity != v.Entity {
			continue
		}
		if mv.v.Name == v.Name {
			return SavedView{}, ErrSavedViewExists
		}
		n++
	}
	if n >= SavedViewCap {
		return SavedView{}, ErrSavedViewCap
	}
	m.next++
	v.ID = fmt.Sprintf("sv-%d", m.next)
	m.views[v.ID] = memSavedView{owner: owner, v: v}
	return v, nil
}

func (m *memSavedViews) Delete(ctx context.Context, entityName, id string) error {
	owner, err := ownerOf(ctx)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	mv, ok := m.views[id]
	if !ok || mv.owner != owner || mv.v.Entity != entityName {
		return ErrSavedViewNotFound
	}
	delete(m.views, id)
	return nil
}

func (m *memSavedViews) put(owner string, v SavedView) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.next++
	if v.ID == "" {
		v.ID = fmt.Sprintf("sv-%d", m.next)
	}
	m.views[v.ID] = memSavedView{owner: owner, v: v}
}

func savedUI(t *testing.T) (*testUI, *memSavedViews) {
	t.Helper()
	x := newTestUI(t,
		map[string]entity.EntityConfig{"orders": ordersConfig()},
		map[string][]map[string]any{"orders": ordersRows()},
		withAPI(map[string]string{"orders": "/api/orders"}),
	)
	store := newMemSavedViews()
	installOwnerExtractor(t)
	x.ui = x.ui.WithSavedViews(store)
	return x, store
}

func mustCreateView(t *testing.T, x *testUI, store *memSavedViews, user string, v SavedView) SavedView {
	t.Helper()
	saved, err := store.Create(asUser(x.ctx("/orders", ""), user), v)
	if err != nil {
		t.Fatal(err)
	}
	return saved
}

func savedViewsMux(x *testUI) *http.ServeMux {
	mux := http.NewServeMux()
	mux.Handle("POST /api/orders/_views", x.ui.SavedViewsHandler("orders"))
	mux.Handle("POST /api/orders/_views/_delete", x.ui.SavedViewsHandler("orders"))
	return mux
}

func postSavedViews(t *testing.T, x *testUI, user, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	return sendSavedViews(t, x, user, path, "application/x-www-form-urlencoded", form.Encode(), nil)
}

func sendSavedViews(t *testing.T, x *testUI, user, path, ctype, body string, mutate func(*http.Request) *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Content-Type", ctype)
	r = withUserRequest(r, user)
	if mutate != nil {
		r = mutate(r)
	}
	w := httptest.NewRecorder()
	savedViewsMux(x).ServeHTTP(w, r)
	return w
}

func TestSavedViewOpensAndNarrows(t *testing.T) {
	x, store := savedUI(t)
	saved := mustCreateView(t, x, store, "u1", SavedView{Entity: "orders", Name: "Open only", Filter: `status = "open"`})
	html := listHTML(t, x.ui.List("orders").SavedViews(), x.userCtx("/orders", "?saved="+saved.ID, "u1"))
	if strings.Contains(html, "zeta") || !strings.Contains(html, "alpha") {
		t.Errorf("saved view did not narrow properly:\n%s", html)
	}
	if !regexp.MustCompile(`<a[^>]*aria-current="page"[^>]*>Open only`).MatchString(html) || !strings.Contains(html, `status = &quot;open&quot;`) {
		t.Errorf("saved view tab/chips missing:\n%s", html)
	}
	if !strings.Contains(html, `action="/api/orders/_views/_delete?id=`+saved.ID+`"`) || strings.Contains(html, `action="/api/orders/_views"`) {
		t.Errorf("unexpected save/delete forms:\n%s", html)
	}
	delForm := regexp.MustCompile(`<form[^>]*_views/_delete[^>]*>`).FindString(html)
	if strings.Contains(delForm, "data-cui-rpc-success-toast") || !strings.Contains(delForm, `data-cui-rpc-navigate="/orders"`) {
		t.Errorf("bad delete form attributes: %s", delForm)
	}
	html = listHTML(t, x.ui.List("orders").SavedViews(), x.userCtx("/orders", "?saved="+saved.ID+"&filter=name+%3D+%22alpha%22", "u1"))
	if !strings.Contains(html, `action="/api/orders/_views"`) {
		t.Errorf("changed saved view does not offer save form:\n%s", html)
	}
}

func TestSavedViewHiddenOnInvalidFilter(t *testing.T) {
	x, _ := savedUI(t)
	badHTML := listHTML(t, x.ui.List("orders").SavedViews().Bulk(), x.userCtx("/orders", "?filter=not+a+valid+filter", "u1"))
	if strings.Contains(badHTML, `action="/api/orders/_views"`) {
		t.Errorf("invalid filter must not offer a save-view form that POST /_views rejects:\n%s", badHTML)
	}
	if strings.Contains(badHTML, `href="/api/orders/_export.csv`) {
		t.Errorf("invalid filter must not offer Export CSV:\n%s", badHTML)
	}
	undecodableHTML := listHTML(t, x.ui.List("orders").SavedViews().Bulk(), x.userCtx("/orders", "?filter=%ZZ", "u1"))
	if strings.Contains(undecodableHTML, `href="/api/orders/_export.csv`) {
		t.Errorf("undecodable filter must not offer unfiltered Export CSV:\n%s", undecodableHTML)
	}
	okHTML := listHTML(t, x.ui.List("orders").SavedViews().Bulk(), x.userCtx("/orders", "?filter=status+%3D+%22open%22", "u1"))
	if !strings.Contains(okHTML, `action="/api/orders/_views"`) {
		t.Errorf("valid filter did not offer save-view form:\n%s", okHTML)
	}
	if !strings.Contains(okHTML, `href="/api/orders/_export.csv?filter=status+%3D+%22open%22"`) {
		t.Errorf("valid filter did not offer Export CSV:\n%s", okHTML)
	}
}

func TestSavedViewColumnsApply(t *testing.T) {
	x, store := savedUI(t)
	saved := mustCreateView(t, x, store, "u1", SavedView{Entity: "orders", Name: "Two cols", Columns: []string{"status", "name"}})
	html := listHTML(t, x.ui.List("orders").SavedViews(), x.userCtx("/orders", "?saved="+saved.ID, "u1"))
	if colOrder(html, "Status", "Name") < 0 || colOrder(html, "Amount") >= 0 {
		t.Errorf("saved view columns did not apply:\n%s", html)
	}
}

func TestSavedViewExplicitParamsWin(t *testing.T) {
	x, store := savedUI(t)
	saved := mustCreateView(t, x, store, "u1", SavedView{Entity: "orders", Name: "Open only", Filter: `status = "open"`})
	html := listHTML(t, x.ui.List("orders").SavedViews(), x.userCtx("/orders", "?saved="+saved.ID+"&filter=status+%3D+%22paid%22", "u1"))
	if strings.Contains(html, "alpha") || !strings.Contains(html, "zeta") {
		t.Errorf("explicit filter did not win over saved one:\n%s", html)
	}
}

func checkHrefFilterParam(t *testing.T, html string, re *regexp.Regexp, savedID string, requireEmpty bool) {
	t.Helper()
	links := re.FindAllStringSubmatch(html, -1)
	if len(links) == 0 {
		t.Fatalf("no links matched %s in:\n%s", re, html)
	}
	for _, l := range links {
		q, err := url.ParseQuery(strings.TrimPrefix(strings.TrimPrefix(strings.ReplaceAll(l[1], "&amp;", "&"), "/orders"), "?"))
		if err != nil {
			t.Fatal(err)
		}
		if q.Get("saved") != savedID {
			continue
		}
		if !q.Has("filter") || (requireEmpty && q.Get("filter") != "") {
			t.Errorf("link %s dropped cleared filter", l[1])
		}
	}
}

func TestSavedViewClearedFilterStays(t *testing.T) {
	x, store := savedUI(t)
	saved := mustCreateView(t, x, store, "u1", SavedView{Entity: "orders", Name: "Open only", Filter: `status = "open"`})
	html := listHTML(t, x.ui.List("orders").SavedViews(), x.userCtx("/orders", "?saved="+saved.ID+"&filter=", "u1"))
	if !strings.Contains(html, "zeta") {
		t.Fatalf("cleared filter still narrows:\n%s", html)
	}
	checkHrefFilterParam(t, html, regexp.MustCompile(`href="(/orders\?[^"]*sort=[^"]*)"`), saved.ID, true)
	html = listHTML(t, x.ui.List("orders").SavedViews(), x.userCtx("/orders", "?saved="+saved.ID+"&filter=status+%3D+%22paid%22", "u1"))
	checkHrefFilterParam(t, html, regexp.MustCompile(`<a aria-label="Remove[^>]*href="(/orders[^"]*)"`), saved.ID, false)
}

func assertStaleViewCallout(t *testing.T, html string) {
	t.Helper()
	if !strings.Contains(html, "This view no longer applies") {
		t.Errorf("expected stale view callout:\n%s", html)
	}
	if !strings.Contains(html, "alpha") || !strings.Contains(html, "zeta") {
		t.Errorf("stale view altered rows:\n%s", html)
	}
}

func TestSavedViewUnknownIDShowsCallout(t *testing.T) {
	x, _ := savedUI(t)
	assertStaleViewCallout(t, listHTML(t, x.ui.List("orders").SavedViews(), x.userCtx("/orders", "?saved=nope", "u1")))
}

func TestSavedViewStaleFilterShowsCallout(t *testing.T) {
	x, store := savedUI(t)
	store.put("u1", SavedView{Entity: "orders", Name: "Stale", Filter: "nosuchfield = 1"})
	html := listHTML(t, x.ui.List("orders").SavedViews(), x.userCtx("/orders", "?saved=sv-1", "u1"))
	assertStaleViewCallout(t, html)
	if strings.Contains(html, `aria-current="true"`) {
		t.Errorf("stale view marked current:\n%s", html)
	}
}

func TestSavedViewBadColumnShowsCallout(t *testing.T) {
	x, store := savedUI(t)
	store.put("u1", SavedView{Entity: "orders", Name: "Bad cols", Columns: []string{"name", "nosuchfield"}})
	html := listHTML(t, x.ui.List("orders").SavedViews(), x.userCtx("/orders", "?saved=sv-1", "u1"))
	if !strings.Contains(html, "This view no longer applies") || colOrder(html, "Name", "Status", "Amount") < 0 {
		t.Errorf("stale columns did not fall back with callout:\n%s", html)
	}
}

func TestSavedViewColumnsStayInOfferedSet(t *testing.T) {
	x, store := savedUI(t)
	wide := mustCreateView(t, x, store, "u1", SavedView{Entity: "orders", Name: "Wide", Columns: []string{"status", "memo", "name"}})
	html := listHTML(t, x.ui.List("orders").Columns("name", "status").SavedViews(), x.userCtx("/orders", "?saved="+wide.ID, "u1"))
	if colOrder(html, "Memo") >= 0 || colOrder(html, "Status", "Name") < 0 || strings.Contains(html, "This view no longer applies") {
		t.Errorf("wide saved view did not narrow cleanly:\n%s", html)
	}
	memoOnly := mustCreateView(t, x, store, "u1", SavedView{Entity: "orders", Name: "Memo only", Columns: []string{"memo"}})
	html = listHTML(t, x.ui.List("orders").Columns("name", "status").SavedViews(), x.userCtx("/orders", "?saved="+memoOnly.ID, "u1"))
	if colOrder(html, "Name", "Status") < 0 || colOrder(html, "Memo") >= 0 {
		t.Errorf("unoffered-only view did not preserve list columns:\n%s", html)
	}
}

func TestSavedViewsNoopWithoutStore(t *testing.T) {
	x := newTestUI(t,
		map[string]entity.EntityConfig{"orders": ordersConfig()},
		map[string][]map[string]any{"orders": ordersRows()},
		withAPI(map[string]string{"orders": "/api/orders"}),
	)
	installOwnerExtractor(t)
	html := listHTML(t, x.ui.List("orders").SavedViews(), x.userCtx("/orders", "?saved=any", "u1"))
	if strings.Contains(html, "Save view") || strings.Contains(html, "This view no longer applies") {
		t.Errorf("saved views acted without a store:\n%s", html)
	}
}

func TestSaveViewStoresAndRedirects(t *testing.T) {
	x, store := savedUI(t)
	w := postSavedViews(t, x, "u1", "/api/orders/_views", url.Values{
		"name": {"Open only"}, "filter": {`status = "open"`}, "cols": {"name,status"}, "back": {"/orders"}, "key": {""},
	})
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "/orders?saved=") {
		t.Fatalf("save = %d %q (%s)", w.Code, w.Header().Get("Location"), w.Body.String())
	}
	views, err := store.List(asUser(context.Background(), "u1"), "orders")
	if err != nil || len(views) != 1 || views[0].Filter != `status = "open"` || strings.Join(views[0].Columns, ",") != "name,status" {
		t.Fatalf("stored views = %+v (%v)", views, err)
	}
	loc := w.Header().Get("Location")
	html := listHTML(t, x.ui.List("orders").SavedViews(), x.userCtx("/orders", "?"+strings.TrimPrefix(loc, "/orders?"), "u1"))
	if strings.Contains(html, "zeta") || !regexp.MustCompile(`<a[^>]*aria-current="page"[^>]*>Open only`).MatchString(html) {
		t.Errorf("redirect did not open saved view:\n%s", html)
	}
}

func TestSavedViewLongRedirectFallsBack(t *testing.T) {
	x, store := savedUI(t)
	ctx := asUser(context.Background(), "u1")
	back := "/orders?q=" + strings.Repeat("x", 2048-len("/orders?q="))
	w := postSavedViews(t, x, "u1", "/api/orders/_views", url.Values{"name": {"Long return"}, "back": {back}})
	views, err := store.List(ctx, "orders")
	if err != nil || len(views) != 1 || w.Code != http.StatusSeeOther || w.Header().Get("Location") != back {
		t.Fatalf("long save = %d loc=%q views=%+v err=%v", w.Code, w.Header().Get("Location"), views, err)
	}
	back = "/orders?q=" + strings.Repeat(":", 800)
	w = postSavedViews(t, x, "u1", "/api/orders/_views/_delete?id="+views[0].ID, url.Values{"back": {back}})
	if _, err := store.Get(ctx, "orders", views[0].ID); !errors.Is(err, ErrSavedViewNotFound) {
		t.Fatalf("deleted view lookup = %v, want not found", err)
	}
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != back {
		t.Errorf("long delete = %d loc=%q, want 303 to back", w.Code, w.Header().Get("Location"))
	}
}

func assertSaveViewRefused(t *testing.T, x *testUI, store *memSavedViews, form url.Values, desc string) {
	t.Helper()
	if w := postSavedViews(t, x, "u1", "/api/orders/_views", form); w.Code != http.StatusBadRequest {
		t.Fatalf("%s answered %d, want 400", desc, w.Code)
	}
	if views, _ := store.List(asUser(context.Background(), "u1"), "orders"); len(views) != 0 {
		t.Errorf("%s was stored: %+v", desc, views)
	}
}

func TestSaveViewRefusesInvalidFilter(t *testing.T) {
	x, store := savedUI(t)
	assertSaveViewRefused(t, x, store, url.Values{"name": {"Bad"}, "filter": {"status ="}, "back": {"/orders"}}, "invalid filter")
}

func TestSaveViewRefusesInvalidColumns(t *testing.T) {
	x, store := savedUI(t)
	assertSaveViewRefused(t, x, store, url.Values{"name": {"Bad cols"}, "cols": {"name,nosuchfield"}, "back": {"/orders"}}, "invalid columns")
}

func TestSaveViewMapsStoreRefusals(t *testing.T) {
	x, _ := savedUI(t)
	base := url.Values{"name": {"Mine"}, "filter": {`status = "open"`}, "back": {"/orders"}}
	for _, tc := range []struct {
		name string
		form url.Values
		want int
	}{
		{"blank", url.Values{"name": {"  "}, "back": {"/orders"}}, http.StatusBadRequest},
		{"first", base, http.StatusSeeOther},
		{"dupe", base, http.StatusConflict},
		{"long", url.Values{"name": {strings.Repeat("x", SavedViewNameMax+1)}, "back": {"/orders"}}, http.StatusBadRequest},
	} {
		if w := postSavedViews(t, x, "u1", "/api/orders/_views", tc.form); w.Code != tc.want {
			t.Errorf("%s answered %d, want %d", tc.name, w.Code, tc.want)
		}
	}
}

func TestDeleteViewRemovesAndRedirects(t *testing.T) {
	x, store := savedUI(t)
	saved := mustCreateView(t, x, store, "u1", SavedView{Entity: "orders", Name: "Mine", Filter: `status = "open"`})
	w := postSavedViews(t, x, "u1", "/api/orders/_views/_delete?id="+saved.ID, url.Values{"back": {"/orders?saved=" + saved.ID}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/orders" {
		t.Fatalf("delete = %d loc=%q (%s)", w.Code, w.Header().Get("Location"), w.Body.String())
	}
	if _, err := store.Get(asUser(context.Background(), "u1"), "orders", saved.ID); !errors.Is(err, ErrSavedViewNotFound) {
		t.Errorf("view survived delete: %v", err)
	}
	if w := postSavedViews(t, x, "u1", "/api/orders/_views/_delete?id="+saved.ID, url.Values{"back": {"/orders"}}); w.Code != http.StatusNotFound {
		t.Errorf("second delete = %d, want 404", w.Code)
	}
}

func TestSavedViewErrorsAndJSONDeleteAnswers(t *testing.T) {
	for _, tc := range []struct {
		err    error
		code   int
		reason i18n.Phrase
	}{
		{ErrSavedViewBlank, http.StatusBadRequest, reasonViewNameRequired},
		{ErrSavedViewExists, http.StatusConflict, reasonViewNameTaken},
		{ErrSavedViewCap, http.StatusConflict, reasonTooManySavedViews},
		{ErrSavedViewTooLong, http.StatusBadRequest, reasonViewTooLong},
		{fmt.Errorf("lookup: %w", ErrSavedViewNotFound), http.StatusNotFound, i18n.StatusPhrase(http.StatusNotFound)},
		{errors.New("pq: connection refused"), http.StatusInternalServerError, reasonSaveFailed},
	} {
		rec := httptest.NewRecorder()
		writeSavedViewError(rec, httptest.NewRequest(http.MethodPost, "/api/orders/_views", nil), tc.err)
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != tc.code || out["reason"] != tc.reason.Code() || out["error"] != tc.reason.English() {
			t.Errorf("%v: status %d body %v (%v), want %d %s", tc.err, rec.Code, out, err, tc.code, tc.reason.Code())
		}
	}
	x, store := savedUI(t)
	saved := mustCreateView(t, x, store, "u1", SavedView{Entity: "orders", Name: "Mine", Filter: `status = "open"`})
	w := sendSavedViews(t, x, "u1", "/api/orders/_views/_delete?id="+saved.ID, "application/json", `{}`, nil)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"ok":true}` || !strings.Contains(w.Header().Get("X-Gofastr-Toast"), i18nui.EntitySavedDeleted.English()) {
		t.Errorf("JSON delete = %d %s toast=%q", w.Code, w.Body.String(), w.Header().Get("X-Gofastr-Toast"))
	}
	if _, err := store.Get(asUser(context.Background(), "u1"), "orders", saved.ID); !errors.Is(err, ErrSavedViewNotFound) {
		t.Errorf("view survived a JSON delete: %v", err)
	}
	if w := sendSavedViews(t, x, "u1", "/api/orders/_views", "application/json", `{"name":`, nil); w.Code != http.StatusBadRequest {
		t.Errorf("truncated JSON body answered %d", w.Code)
	}
}

func TestSavedViewJSONAnswer(t *testing.T) {
	x, store := savedUI(t)
	w := sendSavedViews(t, x, "u1", "/api/orders/_views", "application/json", `{"name":"Open only","filter":"status = \"open\""}`, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"id":"sv-`) {
		t.Fatalf("JSON save = %d %s", w.Code, w.Body.String())
	}
	if views, _ := store.List(asUser(context.Background(), "u1"), "orders"); len(views) != 1 {
		t.Errorf("JSON save did not store: %+v", views)
	}
}

func TestSaveViewBodyCapped(t *testing.T) {
	x, store := savedUI(t)
	w := postSavedViews(t, x, "u1", "/api/orders/_views", url.Values{
		"name": {"Mine"}, "filter": {`status = "open"`}, "back": {"/orders?x=" + strings.Repeat("a", 64<<10)},
	})
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body = %d, want 413", w.Code)
	}
	if views, _ := store.List(asUser(context.Background(), "u1"), "orders"); len(views) != 0 {
		t.Errorf("oversized body saved: %+v", views)
	}
}

func checkSavedViewCreateRedirect(t *testing.T, back string, wantFn func(string) string) {
	t.Helper()
	x, store := savedUI(t)
	w := postSavedViews(t, x, "u1", "/api/orders/_views", url.Values{"name": {"Open only"}, "filter": {`status = "open"`}, "back": {back}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("save = %d (%s), want 303", w.Code, w.Body.String())
	}
	views, err := store.List(asUser(context.Background(), "u1"), "orders")
	if err != nil || len(views) != 1 {
		t.Fatalf("views = %+v (%v)", views, err)
	}
	if got, want := w.Header().Get("Location"), wantFn(views[0].ID); got != want {
		t.Errorf("save Location = %q, want %q", got, want)
	}
}

func checkSavedViewDeleteRedirect(t *testing.T, backFn func(string) string, want string) {
	t.Helper()
	x, store := savedUI(t)
	saved := mustCreateView(t, x, store, "u1", SavedView{Entity: "orders", Name: "Mine", Filter: `status = "open"`})
	w := postSavedViews(t, x, "u1", "/api/orders/_views/_delete?id="+saved.ID, url.Values{"back": {backFn(saved.ID)}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != want {
		t.Errorf("delete = %d loc=%q, want 303 %q", w.Code, w.Header().Get("Location"), want)
	}
}

func TestSavedViewRedirectKeepsQueryBeforeFragment(t *testing.T) {
	for _, tc := range []struct {
		name, back string
		want       func(string) string
	}{
		{"fragment only", "/orders#list", func(id string) string { return "/orders?saved=" + id + "#list" }},
		{"query and fragment", "/orders?sort=name#list", func(id string) string { return "/orders?saved=" + id + "&sort=name#list" }},
		{"question mark inside fragment", "/orders#list?sort=name", func(id string) string { return "/orders?saved=" + id + "#list?sort=name" }},
	} {
		t.Run("create/"+tc.name, func(t *testing.T) { checkSavedViewCreateRedirect(t, tc.back, tc.want) })
	}
	for _, tc := range []struct {
		name string
		back func(string) string
		want string
	}{
		{"saved param and fragment", func(id string) string { return "/orders?saved=" + id + "#list" }, "/orders#list"},
		{"saved param, sort and fragment", func(id string) string { return "/orders?saved=" + id + "&sort=name#list" }, "/orders?sort=name#list"},
	} {
		t.Run("delete/"+tc.name, func(t *testing.T) { checkSavedViewDeleteRedirect(t, tc.back, tc.want) })
	}
}

// --- Saved Views Security ---

func TestSavedViewForeignIDDoesNotApply(t *testing.T) {
	x, store := savedUI(t)
	saved := mustCreateView(t, x, store, "u1", SavedView{Entity: "orders", Name: "u1 secret open", Filter: `status = "open"`})
	html := listHTML(t, x.ui.List("orders").SavedViews(), x.userCtx("/orders", "?saved="+saved.ID, "u2"))
	if !strings.Contains(html, "This view no longer applies") || !strings.Contains(html, "zeta") || strings.Contains(html, "u1 secret open") {
		t.Errorf("SECURITY: foreign saved id leaked or applied:\n%s", html)
	}
}

func TestSavedViewDeleteForeignRefused(t *testing.T) {
	x, store := savedUI(t)
	saved := mustCreateView(t, x, store, "u1", SavedView{Entity: "orders", Name: "u1 mine", Filter: `status = "open"`})
	if w := postSavedViews(t, x, "u2", "/api/orders/_views/_delete?id="+saved.ID, url.Values{"back": {"/orders"}}); w.Code != http.StatusNotFound {
		t.Fatalf("SECURITY: u2 deleting u1 view = %d, want 404", w.Code)
	}
	if _, err := store.Get(asUser(context.Background(), "u1"), "orders", saved.ID); err != nil {
		t.Errorf("SECURITY: u2 refused delete removed u1 view: %v", err)
	}
}

func TestSavedViewHiddenFieldRefusedAtSaveAndGoneAtOpen(t *testing.T) {
	x, store := savedUI(t)
	assertSaveViewRefused(t, x, store, url.Values{"name": {"Nope"}, "filter": {"nosuchfield = 1"}, "back": {"/orders"}}, "unknown field filter")
	store.put("u1", SavedView{Entity: "orders", Name: "Old", Filter: "nosuchfield = 1"})
	html := listHTML(t, x.ui.List("orders").SavedViews(), x.userCtx("/orders", "?saved=sv-1", "u1"))
	if !strings.Contains(html, "This view no longer applies") || !strings.Contains(html, "zeta") {
		t.Errorf("store-side stale filter did not fail closed:\n%s", html)
	}
}

func TestSavedViewAnonymousCallerNoViews(t *testing.T) {
	x, _ := savedUI(t)
	if html := listHTML(t, x.ui.List("orders").SavedViews(), x.ctx("/orders", "")); strings.Contains(html, "Save view") {
		t.Errorf("anonymous caller drew save form:\n%s", html)
	}
}

func TestSavedViewsNeedTheReadGate(t *testing.T) {
	cfg := ordersConfig()
	cfg.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: "orders:read"}}
	x := newTestUI(t, map[string]entity.EntityConfig{"orders": cfg}, map[string][]map[string]any{"orders": ordersRows()},
		withAPI(map[string]string{"orders": "/api/orders"}))
	store := newMemSavedViews()
	installOwnerExtractor(t)
	x.ui = x.ui.WithSavedViews(store)
	policy := access.NewRolePolicy()
	policy.Register("orders:read")
	w := sendSavedViews(t, x, "u1", "/api/orders/_views", "application/x-www-form-urlencoded",
		url.Values{"name": {"Peek"}, "filter": {`status = "open"`}, "back": {"/orders"}}.Encode(),
		func(r *http.Request) *http.Request {
			return r.WithContext(access.WithRoles(access.WithPolicy(r.Context(), policy), []string{"clerk"}))
		})
	if w.Code != http.StatusForbidden {
		t.Fatalf("SECURITY: caller without orders:read saved a view: %d %s", w.Code, w.Body.String())
	}
	if views, _ := store.List(asUser(context.Background(), "u1"), "orders"); len(views) != 0 {
		t.Fatalf("SECURITY: store holds %v", views)
	}
}

func assertCrossSiteRefused(t *testing.T, x *testUI, ctype, body string) {
	t.Helper()
	w := sendSavedViews(t, x, "u1", "/api/orders/_views", ctype, body, func(r *http.Request) *http.Request {
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		return r
	})
	want := `{"code":403,"error":"forbidden","reason":"forbidden","success":false}`
	if w.Code != http.StatusForbidden || strings.TrimSpace(w.Body.String()) != want {
		t.Fatalf("cross-site %s = %d %s, want 403 %s", ctype, w.Code, w.Body.String(), want)
	}
}

func TestSavedViewsCrossSiteRefused(t *testing.T) {
	x, _ := savedUI(t)
	assertCrossSiteRefused(t, x, "application/x-www-form-urlencoded",
		url.Values{"name": {"Evil"}, "filter": {`status = "open"`}, "back": {"/orders"}}.Encode())
}

func TestSavedViewsCrossSiteJSONRefused(t *testing.T) {
	x, store := savedUI(t)
	assertCrossSiteRefused(t, x, "application/json", `{"name":"Evil","filter":"status = \"open\"","back":"/orders"}`)
	if views, _ := store.List(asUser(context.Background(), "u1"), "orders"); len(views) != 0 {
		t.Fatalf("cross-site JSON save stored %v", views)
	}
}

func TestSavedViewOffersNoExportOrEveryMatch(t *testing.T) {
	x, store := savedUI(t)
	saved := mustCreateView(t, x, store, "u1", SavedView{Entity: "orders", Name: "Any amount", Filter: "amount > 0"})
	list := func() *ListBuilder { return x.ui.List("orders").SavedViews().Bulk().PageSize(1) }
	plain := listHTML(t, list(), x.userCtx("/orders", "", "u1"))
	if !strings.Contains(plain, "_export.csv") || !strings.Contains(plain, `value="every"`) {
		t.Fatalf("plain list missing export or every-match:\n%s", plain)
	}
	open := listHTML(t, list(), x.userCtx("/orders", "?saved="+saved.ID, "u1"))
	if strings.Contains(open, "_export.csv") || strings.Contains(open, `value="every"`) {
		t.Errorf("SECURITY: open saved view drew export or every-match:\n%s", open)
	}
}

func gatedSavedViewWorld(t *testing.T) (*testUI, *memSavedViews, *access.RolePolicy) {
	t.Helper()
	installOwnerExtractor(t)
	posts := entity.EntityConfig{
		Fields: fields(
			schema.Field{Name: "title", Type: schema.String},
			schema.Field{Name: "author_id", Type: schema.Relation, To: "users"},
		),
		Relations: []entity.Relation{entity.BelongsTo("author", "users", "author_id")},
		Exposure:  &entity.ExposureConfig{Access: entity.AccessControl{Read: "posts:read"}},
	}.WithTimestamps(false)
	users := entity.EntityConfig{
		Fields:   fields(schema.Field{Name: "name", Type: schema.String}),
		Exposure: &entity.ExposureConfig{Access: entity.AccessControl{Read: "users:read"}},
	}.WithTimestamps(false)
	x := newTestUI(t,
		map[string]entity.EntityConfig{"users": users, "posts": posts},
		map[string][]map[string]any{
			"users": {{"id": "usr-a", "name": "Alice"}, {"id": "usr-z", "name": "Zed"}},
			"posts": {{"id": "p1", "title": "FirstPost", "author_id": "usr-a"}, {"id": "p2", "title": "SecondPost", "author_id": "usr-z"}},
		},
		withAPI(map[string]string{"posts": "/api/posts", "users": "/api/users"}),
	)
	store := newMemSavedViews()
	x.ui = x.ui.WithSavedViews(store)
	policy := access.NewRolePolicy()
	policy.Register("posts:read", "users:read")
	if err := policy.Grant("posts_only", "posts:read"); err != nil {
		t.Fatal(err)
	}
	if err := policy.Grant("both", "posts:read", "users:read"); err != nil {
		t.Fatal(err)
	}
	return x, store, policy
}

func TestSavedViewsRefuseGatedRelation(t *testing.T) {
	x, store, policy := gatedSavedViewWorld(t)
	roleCtx := func(path, q, role string) context.Context {
		return access.WithRoles(access.WithPolicy(x.userCtx(path, q, "u1"), policy), []string{role})
	}
	mux := http.NewServeMux()
	mux.Handle("POST /api/posts/_views", x.ui.SavedViewsHandler("posts"))
	req := httptest.NewRequest(http.MethodPost, "/api/posts/_views", strings.NewReader(`{"name":"Probe","filter":"author_id < \"usr-m\""}`))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(roleCtx("/api/posts/_views", "", "posts_only"))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("createSavedView accepted refused-relation filter: %d %s", rec.Code, rec.Body.String())
	}
	saved, err := store.Create(roleCtx("/posts", "", "both"), SavedView{Entity: "posts", Name: "ProbeTab", Filter: `author_id < "usr-m"`})
	if err != nil {
		t.Fatal(err)
	}
	openHTML := listHTML(t, x.ui.List("posts").SavedViews(), roleCtx("/posts", "?saved="+saved.ID, "posts_only"))
	if !strings.Contains(openHTML, "This view no longer applies") || !strings.Contains(openHTML, "SecondPost") {
		t.Errorf("openSaved did not refuse gated relation:\n%s", openHTML)
	}
	tabsHTML := listHTML(t, x.ui.List("posts").SavedViews().TabCounts(), roleCtx("/posts", "", "posts_only"))
	if badges := tabBadges(tabsHTML); badges["ProbeTab"] != "" {
		t.Errorf("viewTabs leaked tab count %q for refused relation", badges["ProbeTab"])
	}
	okHTML := listHTML(t, x.ui.List("posts").SavedViews().TabCounts(), roleCtx("/posts", "?saved="+saved.ID, "both"))
	if badges := tabBadges(okHTML); badges["ProbeTab"] != "1" || !strings.Contains(okHTML, "FirstPost") || strings.Contains(okHTML, "SecondPost") {
		t.Errorf("allowed reader lost saved-view tab/filter: badges=%v", badges)
	}
}

type pgTextViews struct{ *memSavedViews }

var errPG22021 = errors.New("pq: invalid byte sequence for encoding \"UTF8\" (22021)")

func unstorable(s string) bool { return !utf8.ValidString(s) || strings.IndexByte(s, 0) >= 0 }

func (p pgTextViews) Create(ctx context.Context, v SavedView) (SavedView, error) {
	if unstorable(v.Name) || unstorable(v.Filter) {
		return SavedView{}, errPG22021
	}
	return p.memSavedViews.Create(ctx, v)
}

func (p pgTextViews) Delete(ctx context.Context, entity, id string) error {
	if unstorable(id) {
		return errPG22021
	}
	return p.memSavedViews.Delete(ctx, entity, id)
}

func TestSavedViewUnstorableTextIs400(t *testing.T) {
	x, store := savedUI(t)
	x.ui = x.ui.WithSavedViews(pgTextViews{store})
	for _, form := range []url.Values{
		{"name": {"a\x00b"}, "back": {"/orders"}},
		{"name": {"bad \xff"}, "back": {"/orders"}},
		{"name": {"ok"}, "filter": {"status = \"a\x00b\""}, "back": {"/orders"}},
	} {
		if w := postSavedViews(t, x, "u1", "/api/orders/_views", form); w.Code != http.StatusBadRequest {
			t.Errorf("save %q = %d, want 400", form.Encode(), w.Code)
		}
	}
	if w := postSavedViews(t, x, "u1", "/api/orders/_views/_delete?id=a%00b", url.Values{"back": {"/orders"}}); w.Code != http.StatusNotFound {
		t.Errorf("delete unstorable id = %d, want 404", w.Code)
	}
}

// --- Stats, Charts & LastUpdated ---

func seedInvoiceRows(t *testing.T, x *testUI, prefix string, n int, amount string) {
	t.Helper()
	stmt := fmt.Sprintf(`WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x < %d)
		INSERT INTO invoices (id, number, amount, status) SELECT ? || x, ? || x, ?, 'open' FROM c`, n)
	if _, err := x.db.Exec(stmt, prefix, prefix, amount); err != nil {
		t.Fatal(err)
	}
}

func TestStatSumIsWholeAndExact(t *testing.T) {
	x := newInvoiceUI(t)
	seedInvoiceRows(t, x, "g", 100005, "0.10")
	ctx := x.userCtx("/dash", "", "u1")
	for _, tc := range [][5]string{
		{"sum", "amount", "", "money", "$10,120.50"},
		{"sum", "amount", `status = "draft"`, "", "120"},
		{"sum", "amount", `status = "draft"`, "money", "$120.00"},
		{"count", "", "", "", "100,006"},
	} {
		if got := x.ui.StatValue(ctx, "invoices", tc[0], tc[1], tc[2], tc[3]); got != tc[4] {
			t.Fatalf("StatValue(%v) = %q, want %q", tc[:4], got, tc[4])
		}
	}
}

func TestStatUnknownAggIsRefused(t *testing.T) {
	x := newInvoiceUI(t)
	ctx := x.userCtx("/dash", "", "u1")
	for _, agg := range []string{"SUM", "avg", " sum"} {
		if got := x.ui.StatValue(ctx, "invoices", agg, "amount", "", ""); got != "—" {
			t.Errorf("agg %q = %q, want —", agg, got)
		}
	}
	if got := x.ui.StatValue(ctx, "invoices", "", "", "", ""); got != "1" {
		t.Errorf("empty agg = %q, want 1", got)
	}
	if got := x.ui.StatValue(ctx, "invoices", "sum", "memo", "", ""); got != "—" {
		t.Errorf("sum of text = %q, want —", got)
	}
}

func TestCheckStatRefusesWhatCannotCompute(t *testing.T) {
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Fields = append(slices.Clone(inv.Fields), schema.Field{Name: "cost", Type: schema.Decimal, NoQuery: true})
	ents["invoices"] = inv
	x := newTestUI(t, ents, invoiceRows())
	for _, ok := range [][5]string{
		{"invoices", "", "", "", ""},
		{"invoices", "count", "", `status = "draft"`, ""},
		{"invoices", "sum", "amount", `status = "draft"`, "money"},
		{"invoices", "count", "", `status in ["open", "paid"]`, ""},
		{"invoices", "count", "", `status != "draft"`, ""},
		{"invoices", "count", "", `status contains "ai"`, ""},
	} {
		if err := x.ui.CheckStat(ok[0], ok[1], ok[2], ok[3], ok[4]); err != nil {
			t.Errorf("CheckStat%q: %v", ok, err)
		}
	}
	for name, bad := range map[string][5]string{
		"unknown entity":     {"ghosts", "count", "", "", ""},
		"unknown agg":        {"invoices", "avg", "amount", "", ""},
		"sum with no field":  {"invoices", "sum", "", "", ""},
		"sum of text":        {"invoices", "sum", "memo", "", ""},
		"sum of no field":    {"invoices", "sum", "nope", "", ""},
		"sum of no-query":    {"invoices", "sum", "cost", "", ""},
		"count with a field": {"invoices", "count", "amount", "", ""},
		"bad filter":         {"invoices", "count", "", `nope = 1`, ""},
		"enum value":         {"invoices", "count", "", `status = "closed"`, ""},
		"enum not-equal":     {"invoices", "count", "", `status != "closed"`, ""},
		"enum in list":       {"invoices", "count", "", `status in ["open", "closed"]`, ""},
		"enum in a group":    {"invoices", "count", "", `memo = "x" or status = "closed"`, ""},
		"unknown format":     {"invoices", "sum", "amount", "", "euros"},
		"money on a count":   {"invoices", "count", "", "", "money"},
	} {
		if err := x.ui.CheckStat(bad[0], bad[1], bad[2], bad[3], bad[4]); err == nil {
			t.Errorf("%s: CheckStat%q passed", name, bad)
		}
	}
}

func TestCheckChartRefusesWhatCannotGroup(t *testing.T) {
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Fields = append(slices.Clone(inv.Fields),
		schema.Field{Name: "secret", Type: schema.String, Hidden: true},
		schema.Field{Name: "meta", Type: schema.JSON},
	)
	ents["invoices"] = inv
	x := newTestUI(t, ents, invoiceRows())
	ctx := x.userCtx("/dash", "", "u1")
	for _, ok := range []string{"status", "number", "issued_on", "customer_id"} {
		if err := x.ui.CheckChart("invoices", ok); err != nil {
			t.Errorf("CheckChart(invoices, %q): %v", ok, err)
		}
	}
	for name, bad := range map[string][2]string{
		"unknown entity": {"ghosts", "status"},
		"no group_by":    {"invoices", ""},
		"unknown field":  {"invoices", "nope"},
		"hidden field":   {"invoices", "secret"},
		"no-query field": {"invoices", "token"},
		"json field":     {"invoices", "meta"},
	} {
		if err := x.ui.CheckChart(bad[0], bad[1]); err == nil {
			t.Errorf("%s: CheckChart%q passed", name, bad)
		} else if name != "no-query field" {
			if bars := x.ui.GroupBars(ctx, bad[0], bad[1]); len(bars) != 0 {
				t.Errorf("%s: GroupBars drew %v", name, bars)
			}
		}
	}
}

func TestCountReportsWhatItCannotRead(t *testing.T) {
	x := newInvoiceUI(t)
	seedInvoiceRows(t, x, "c", 1233, "1.00")
	if got, ok := x.ui.Count(x.userCtx("/dash", "", "u1"), "invoices", ""); !ok || got != "1,234" {
		t.Fatalf("count = %q %v, want 1,234", got, ok)
	}
	if got, ok := x.ui.Count(x.userCtx("/dash", "", "u1"), "invoices", `status = "draft"`); !ok || got != "1" {
		t.Fatalf("draft count = %q %v, want 1", got, ok)
	}
	if got, ok := x.ui.Count(x.userCtx("/dash", "", "u1"), "invoices", `nope = 1`); ok {
		t.Fatalf("bad filter counted %q", got)
	}
	if got, ok := x.ui.Count(x.ctx("/dash", ""), "invoices", ""); ok {
		t.Fatalf("SECURITY: anonymous count = %q", got)
	}
}

func TestCountIntMatchesCount(t *testing.T) {
	x := newInvoiceUI(t)
	seedInvoiceRows(t, x, "n", 1233, "1.00")
	if n, ok := x.ui.CountInt(x.userCtx("/dash", "", "u1"), "invoices", ""); !ok || n != 1234 {
		t.Fatalf("count = %d %v, want 1234", n, ok)
	}
	if n, ok := x.ui.CountInt(x.userCtx("/dash", "", "u1"), "invoices", `nope = 1`); ok {
		t.Fatalf("bad filter counted %d", n)
	}
	if n, ok := x.ui.CountInt(x.ctx("/dash", ""), "invoices", ""); ok {
		t.Fatalf("SECURITY: anonymous count = %d", n)
	}
}

func TestRecordActivityNamesEachOperation(t *testing.T) {
	x := newInvoiceUI(t, withAudit(fakeAudit{entries: []AuditEntry{
		{Operation: "delete"}, {Actor: "u9", Operation: "restore"}, {Operation: "state_override", Reason: "customer asked"},
		{Operation: "transition:send"}, {Operation: "export"},
	}}))
	assertContains(t, activityBody(t, x),
		`fui-timeline__dot--danger"`, `<strong>System</strong> deleted this invoice`,
		`fui-timeline__dot--success"`, `<strong>u9</strong> restored this invoice`,
		`fui-timeline__dot--warn"`, `<strong>System</strong> overrode the status`, `<p>Reason: customer asked</p>`,
		`fui-timeline__dot--info"`, `<strong>System</strong> ran Send`,
		`<span aria-hidden="true" class="fui-timeline__dot">`, `<strong>System</strong>: export`)

	failed := activityBody(t, newInvoiceUI(t, withAudit(fakeAudit{err: errors.New("audit store down")})))
	assertContains(t, failed, render.Escape(i18nui.EntitySlotFailed.English()))
	assertNotContains(t, failed, "audit store down", "fui-timeline")
	if badge, shown := tabBadges(failed)["Activity"]; !shown || badge != "" {
		t.Errorf("a failed trail read shows the count %q (tab shown: %v)", badge, shown)
	}
	assertContains(t, activityBody(t, newInvoiceUI(t, withAudit(nullAudit{}))), i18nui.EntityNoActivity.English())
	full := activityBody(t, newInvoiceUI(t, withAudit(fakeAudit{entries: make([]AuditEntry, activityCap+1)})))
	if got := tabBadges(full)["Activity"]; got != "50+" {
		t.Errorf("badge past the cap = %q", got)
	}
}

func TestCountViewCountsADeclaredViewOnly(t *testing.T) {
	ents := invoiceEntities()
	ents["invoices"].Display.Views = []entity.ListView{{Key: "drafts", Where: `status = "draft"`}, {Key: "hidden", Where: `status = "open"`}}
	ext := Extensions{Entities: map[string]Extension{"invoices": {Views: map[string]ViewFunc{"hidden": {Show: func(context.Context) bool { return false }}}}}}
	x := newTestUIExt(t, ents, invoiceRows(), ext, withAPI(map[string]string{"invoices": "/api/invoices"}))
	seedInvoiceRows(t, x, "n", 3, "1.00")
	ctx := x.userCtx("/dash", "", "u1")
	var drafts int
	if err := x.db.QueryRow(`SELECT COUNT(*) FROM invoices WHERE status = 'draft'`).Scan(&drafts); err != nil || drafts == 0 {
		t.Fatalf("premise: drafts = %d, %v", drafts, err)
	}
	if n, ok, err := x.ui.CountView(ctx, "invoices", "drafts"); err != nil || !ok || n != drafts {
		t.Errorf("CountView(drafts) = %d %v %v, want %d", n, ok, err, drafts)
	}
	for _, view := range []string{"", "ghost", "hidden"} {
		if n, ok, err := x.ui.CountView(ctx, "invoices", view); ok || n != 0 || err != nil {
			t.Errorf("CountView(%q) = %d %v %v", view, n, ok, err)
		}
	}
	if n, ok, _ := x.ui.CountView(x.ctx("/dash", ""), "invoices", "drafts"); ok || n != 0 {
		t.Errorf("SECURITY: anonymous view count = %d", n)
	}
}

func TestRecordBuilderRefusalsNameTheMistake(t *testing.T) {
	build := func(TabContext) (component.Component, error) { return staticComp("<p>extra-tab-body</p>"), nil }
	form := func(main ...entity.FormItem) func(*RecordBuilder) {
		return func(b *RecordBuilder) { b.Form(&entity.EntityForm{Main: main}) }
	}
	nested := entity.FormItem{Section: "a", Items: []entity.FormItem{{Section: "b", Items: []entity.FormItem{{Section: "c"}}}}}
	x := newTestUIExt(t, invoiceEntities(), invoiceRows(), Extensions{Entities: map[string]Extension{"invoices": {Tabs: []Tab{{Key: "notes", Build: build}}}}},
		withAPI(map[string]string{"invoices": "/api/invoices"}))
	cases := map[string]func(*RecordBuilder){
		`Omit names unknown field \"ghost\"`:               func(b *RecordBuilder) { b.Omit("ghost") },
		`tab key \"Bad Key\" is not a key`:                 func(b *RecordBuilder) { b.Tab("Bad Key", build) },
		`tab key \"activity\" is built in`:                 func(b *RecordBuilder) { b.Tab("activity", build) },
		`tab key \"extra\" repeats`:                        func(b *RecordBuilder) { b.Tab("extra", build).Tab("extra", build) },
		`tab key \"notes\" collides with an extension tab`: func(b *RecordBuilder) { b.Tab("notes", build) },
		`row repeats field \"memo\"`:                       form(entity.FormItem{Row: []string{"memo", "memo"}}),
		`row holds 4 fields, at most 3`:                    form(entity.FormItem{Row: []string{"memo", "number", "amount", "status"}}),
		`row names unknown or Hidden field \"ghost\"`:      form(entity.FormItem{Row: []string{"ghost"}}),
		`field \"memo\" appears twice`:                     form(entity.FormItem{Field: "memo"}, entity.FormItem{Row: []string{"memo"}}),
		`section \"c\" nests past two deep`:                form(nested),
		`section key \"Bad Key\" is not a key`:             form(entity.FormItem{Section: "Bad Key"}),
		`an item sets none of Field, Row or Section`:       form(entity.FormItem{Help: "orphan help"}),
		`field ghost names unknown or Hidden field \"ghost\"`: func(b *RecordBuilder) {
			b.Form(&entity.EntityForm{Side: []entity.FormItem{{Field: "ghost"}}})
		},
	}
	for _, want := range slices.Sorted(maps.Keys(cases)) {
		logs := captureLogs(t, slog.LevelError)
		body := renderRecord(t, x, "inv-1", cases[want])
		if !strings.Contains(body, render.Escape(i18nui.EntitySlotFailed.English())) || strings.Contains(body, "INV-1") || !strings.Contains(logs.String(), want) {
			t.Errorf("want log %q, got %q with body:\n%s", want, logs.String(), body)
		}
	}
	shown := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").Tab("extra", build).RenderCtx(x.userCtx("/rec/invoices/inv-1", "?tab=extra", "u1")))
	assertContains(t, shown, "<p>extra-tab-body</p>", `href="/rec/invoices/inv-1?tab=extra"`)
}

func TestStatSumPassesAfterListHooks(t *testing.T) {
	x := newInvoiceUI(t)
	seedInvoiceRows(t, x, "g", 3, "50.00")
	ch, err := x.host.Crud(mustEntity(t, x, "invoices"))
	if err != nil {
		t.Fatal(err)
	}
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterList, func(_ context.Context, data any) error {
		for _, r := range data.(*hook.ListPayload).Results {
			if r["id"] == "inv-1" {
				r["amount"] = "****"
			}
		}
		return nil
	})
	ctx := x.userCtx("/dash", "", "u1")
	if got := x.ui.StatValue(ctx, "invoices", "sum", "amount", "", ""); got != "150" {
		t.Fatalf("SECURITY: sum under AfterList mask = %q, want 150", got)
	}
	if bars := x.ui.GroupBars(ctx, "invoices", "status"); len(bars) != 2 {
		t.Fatalf("groups under AfterList = %v, want 2", bars)
	}
	seedInvoiceRows(t, x, "h", statRowCap, "1")
	if got := x.ui.StatValue(ctx, "invoices", "sum", "amount", "", ""); got != "—" {
		t.Fatalf("masked sum past row cap = %q, want —", got)
	}
}

func TestStatGroupsOrderAndCap(t *testing.T) {
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Fields = slices.Clone(inv.Fields)
	for i := range inv.Fields {
		if inv.Fields[i].Name == "status" {
			inv.Fields[i].Values = []string{"open", "draft", "paid"}
		}
	}
	ents["invoices"] = inv
	x := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
	if _, err := x.db.Exec(`INSERT INTO invoices (id, number, amount, status) VALUES ('p1', 'P-1', '1', 'paid'), ('o1', 'O-1', '1', 'open'), ('o2', 'O-2', '1', 'open')`); err != nil {
		t.Fatal(err)
	}
	ctx := x.userCtx("/dash", "", "u1")
	var got []string
	for _, b := range x.ui.GroupBars(ctx, "invoices", "status") {
		got = append(got, fmt.Sprintf("%s=%v", b.Label, b.Value))
	}
	if fmt.Sprint(got) != "[Open=2 Draft=1 Paid=1]" {
		t.Fatalf("bars = %v, want enum declared order", got)
	}
	seedInvoiceRows(t, x, "g", statGroupCap, "1")
	if bars := x.ui.GroupBars(ctx, "invoices", "number"); len(bars) != 0 {
		t.Fatalf("field with %d+ values drew %d bars", statGroupCap, len(bars))
	}
}

func TestCountUpTo(t *testing.T) {
	x := newTestUI(t, map[string]entity.EntityConfig{"orders": ordersConfig()}, map[string][]map[string]any{"orders": ordersRows()})
	ctx := x.ctx("/", "")
	if n, more, ok := x.ui.CountUpTo(ctx, "orders", "", 5); !ok || more || n != 2 {
		t.Errorf("CountUpTo(5) = %d, %v, %v", n, more, ok)
	}
	if n, more, ok := x.ui.CountUpTo(ctx, "orders", "", 1); !ok || !more || n != 1 {
		t.Errorf("CountUpTo(1) = %d, %v, %v", n, more, ok)
	}
	if _, _, ok := x.ui.CountUpTo(ctx, "nope", "", 5); ok {
		t.Errorf("unknown entity counted")
	}
}

func TestStatsRefuseNoQueryAndGatedRel(t *testing.T) {
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Fields = append(inv.Fields, schema.Field{Name: "secret_cost", Type: schema.Decimal, NoQuery: true})
	ents["invoices"] = inv
	rows := invoiceRows()
	rows["invoices"][0]["secret_cost"] = "99.50"
	x := newTestUI(t, ents, rows, withAPI(map[string]string{"invoices": "/api/invoices"}))
	ctx := x.userCtx("/dash", "", "u1")
	if got := x.ui.StatValue(ctx, "invoices", "sum", "secret_cost", "", ""); got != "—" {
		t.Errorf("StatValue(NoQuery) = %q, want —", got)
	}
	if len(x.ui.GroupBars(ctx, "invoices", "token")) != 0 || len(x.ui.GroupSlices(ctx, "invoices", "token")) != 0 {
		t.Errorf("GroupBars/Slices leaked NoQuery token")
	}
	y := usersPostsWorld(t, []map[string]any{{"id": "usr-7k2", "name": "Jane Author"}})
	anon := y.ctx("/dash", "")
	if len(y.ui.GroupBars(anon, "posts", "author_id")) != 0 {
		t.Errorf("GroupBars leaked refused relation")
	}
	if _, ok := y.ui.Count(anon, "posts", `author_id = "usr-7k2"`); ok {
		t.Errorf("Count allowed probing refused relation")
	}
	if _, _, ok := y.ui.CountUpTo(anon, "posts", `author_id = "usr-7k2"`, 5); ok {
		t.Errorf("CountUpTo allowed probing refused relation")
	}
	if bars := y.ui.GroupBars(y.userCtx("/dash", "", "u1"), "posts", "author_id"); len(bars) != 1 {
		t.Errorf("allowed reader lost GroupBars: %+v", bars)
	}
}

func ownedCustomersUI(t *testing.T) *testUI {
	t.Helper()
	installOwnerExtractor(t)
	customers := entity.EntityConfig{
		Fields: fields(schema.Field{Name: "name", Type: schema.String}, schema.Field{Name: "owner_id", Type: schema.String}),
		Scope:  &entity.ScopeConfig{OwnerField: "owner_id"},
	}.WithTimestamps(false)
	orders := entity.EntityConfig{
		Fields:    fields(schema.Field{Name: "customer_id", Type: schema.Relation, To: "customers"}),
		Relations: []entity.Relation{entity.BelongsTo("customer", "customers", "customer_id")},
		Exposure:  &entity.ExposureConfig{Public: true},
	}.WithTimestamps(false)
	return newTestUI(t,
		map[string]entity.EntityConfig{"customers": customers, "orders": orders},
		map[string][]map[string]any{
			"customers": {{"id": "cus-1", "name": "Acme_Ltd", "owner_id": "u1"}, {"id": "cus-2", "name": "Rival plc", "owner_id": "u2"}},
			"orders": {
				{"id": "o1", "customer_id": "cus-1"}, {"id": "o2", "customer_id": "cus-1"},
				{"id": "o3", "customer_id": "cus-2"}, {"id": "o4", "customer_id": nil},
			},
		},
	)
}

func barLabels(ctx context.Context, x *testUI, name, groupBy string) []string {
	var out []string
	for _, b := range x.ui.GroupBars(ctx, name, groupBy) {
		out = append(out, b.Label)
	}
	slices.Sort(out)
	return out
}

func TestRelationChartsShowTitles(t *testing.T) {
	x := ownedCustomersUI(t)
	ctx := x.userCtx("/dash", "", "u1")
	want := []string{"Acme_Ltd", "cus-2", "—"}
	if got := barLabels(ctx, x, "orders", "customer_id"); !slices.Equal(got, want) {
		t.Errorf("bars = %q, want %q", got, want)
	}
	var slicesGot []string
	for _, s := range x.ui.GroupSlices(ctx, "orders", "customer_id") {
		slicesGot = append(slicesGot, s.Label)
	}
	if slices.Sort(slicesGot); !slices.Equal(slicesGot, want) {
		t.Errorf("slices = %q, want %q", slicesGot, want)
	}
	if line := string(x.ui.LineChart(ctx, "orders", "customer_id")); !strings.Contains(line, "Acme_Ltd") || strings.Contains(line, "Rival") {
		t.Errorf("line chart leaked or dropped title:\n%s", line)
	}
}

func TestRelationChartsKeepMaskedTitles(t *testing.T) {
	x := ownedCustomersUI(t)
	ch, err := x.host.Crud(mustEntity(t, x, "customers"))
	if err != nil {
		t.Fatal(err)
	}
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterList, func(_ context.Context, data any) error {
		for _, r := range data.(*hook.ListPayload).Results {
			r["name"] = "****"
		}
		return nil
	})
	want := []string{"****", "cus-2", "—"}
	if got := barLabels(x.userCtx("/dash", "", "u1"), x, "orders", "customer_id"); !slices.Equal(got, want) {
		t.Errorf("bars = %q, want %q", got, want)
	}
}

func TestChartLabelsReadLikeTheList(t *testing.T) {
	x := newTestUI(t,
		map[string]entity.EntityConfig{"things": {
			Fields: fields(
				schema.Field{Name: "stage", Type: schema.Enum, Values: []string{"past_due"}},
				schema.Field{Name: "ok", Type: schema.Bool},
				schema.Field{Name: "day", Type: schema.Date},
				schema.Field{Name: "n", Type: schema.Int},
				schema.Field{Name: "price", Type: schema.Decimal},
			),
			Exposure: &entity.ExposureConfig{Public: true},
			Display:  &entity.DisplayConfig{Fields: map[string]entity.FieldDisplay{"price": {Input: "money"}}},
		}},
		map[string][]map[string]any{"things": {{"id": "t1", "stage": "past_due", "ok": true, "day": "2026-01-02", "n": -3, "price": "-5"}}})
	ctx := x.userCtx("/dash", "", "u1")
	list := listHTML(t, x.ui.List("things"), ctx)
	for field, want := range map[string]string{"stage": "Past due", "ok": "Yes", "day": "Jan 2, 2026", "n": "-3", "price": "-$5.00"} {
		if !strings.Contains(list, want) {
			t.Fatalf("list missing %s=%q:\n%s", field, want, list)
		}
		if got := barLabels(ctx, x, "things", field); !slices.Equal(got, []string{want}) {
			t.Errorf("bars by %s = %q, want %q", field, got, want)
		}
	}
}

func newPGTestUI(t *testing.T, ents map[string]entity.EntityConfig, stmts []string) *testUI {
	t.Helper()
	db := pgtest.DB(t)
	reg := &testRegistry{ents: map[string]*entity.Entity{}}
	for name, cfg := range ents {
		cfg.Name = name
		e := entity.Define(name, cfg)
		e.SetDB(db)
		if err := e.Validate(); err != nil {
			t.Fatal(err)
		}
		reg.ents[name] = e
	}
	if err := migrate.AutoMigrate(db, reg); err != nil {
		t.Fatal(err)
	}
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	x := &testUI{tb: t, db: db, host: &testHost{reg: reg, db: db, cruds: map[string]*crud.CrudHandler{}, apis: map[string]string{}}}
	ui, err := New(x.host, Extensions{})
	if err != nil {
		t.Fatal(err)
	}
	x.ui = ui
	return x
}

func TestChartLabelsOnPostgres(t *testing.T) {
	public := &entity.ExposureConfig{Public: true}
	x := newPGTestUI(t, map[string]entity.EntityConfig{
		"teams": entity.EntityConfig{Fields: fields(schema.Field{Name: "name", Type: schema.String}), Exposure: public}.WithTimestamps(false),
		"tasks": entity.EntityConfig{Exposure: public, Fields: fields(
			schema.Field{Name: "team_id", Type: schema.Relation, To: "teams"},
			schema.Field{Name: "ok", Type: schema.Bool},
			schema.Field{Name: "day", Type: schema.Date},
			schema.Field{Name: "cost", Type: schema.Decimal},
		)}.WithTimestamps(false),
	}, []string{
		`INSERT INTO teams (id, name) VALUES ('t1', 'Core_team')`,
		`INSERT INTO tasks (id, team_id, ok, day, cost) VALUES ('k1', 't1', true, '2026-01-02', -1.5)`,
	})
	for field, want := range map[string]string{"team_id": "Core_team", "ok": "Yes", "day": "Jan 2, 2026", "cost": "-1.50"} {
		if got := barLabels(x.userCtx("/dash", "", "u1"), x, "tasks", field); !slices.Equal(got, []string{want}) {
			t.Errorf("bars by %s = %q, want %q", field, got, want)
		}
	}
}

func TestLastUpdatedStaysInScope(t *testing.T) {
	installOwnerExtractor(t)
	x := newTestUI(t, map[string]entity.EntityConfig{
		"notes": {
			Table:  "notes",
			Fields: []schema.Field{{Name: "title", Type: schema.String}, {Name: "user_id", Type: schema.String, Hidden: true}},
			Scope:  &entity.ScopeConfig{OwnerField: "user_id"},
		},
		"tags":   entity.EntityConfig{Table: "tags", Fields: []schema.Field{{Name: "name", Type: schema.String}}}.WithTimestamps(false),
		"drafts": {Table: "drafts", Fields: []schema.Field{{Name: "name", Type: schema.String}}},
	}, map[string][]map[string]any{
		"notes": {
			{"id": "n1", "title": "mine", "user_id": "u1", "updated_at": "2026-01-02 10:00:00"},
			{"id": "n2", "title": "older", "user_id": "u1", "updated_at": "2025-12-01 10:00:00"},
			{"id": "n3", "title": "theirs", "user_id": "u2", "updated_at": "2026-06-01 10:00:00"},
		},
		"tags": {{"id": "t1", "name": "a"}},
	})
	got, ok := x.ui.LastUpdated(x.userCtx("/dash", "", "u1"), "notes")
	if want := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC); !ok || !got.Equal(want) {
		t.Fatalf("SECURITY: u1 last update = %v %v, want %v", got, ok, want)
	}
	if _, ok := x.ui.LastUpdated(x.ctx("/dash", ""), "notes"); ok {
		t.Fatal("SECURITY: anonymous caller read last update")
	}
	if _, ok := x.ui.LastUpdated(x.userCtx("/dash", "", "u1"), "tags"); ok {
		t.Fatal("entity without timestamps reported last update")
	}
	if _, ok := x.ui.LastUpdated(x.userCtx("/dash", "", "u1"), "drafts"); ok {
		t.Fatal("empty entity reported last update")
	}
}

func TestSweepPGLastUpdatedSkipsNullTimestamps(t *testing.T) {
	x := newPGTestUI(t, map[string]entity.EntityConfig{
		"notes": {Table: "notes", Fields: []schema.Field{{Name: "title", Type: schema.String}}},
	}, []string{
		`ALTER TABLE notes ALTER COLUMN updated_at DROP NOT NULL`,
		`INSERT INTO notes (id, title, updated_at) VALUES ('n1', 'dated', '2026-01-02 10:00:00')`,
		`INSERT INTO notes (id, title, updated_at) VALUES ('n2', 'undated', NULL)`,
	})
	got, ok := x.ui.LastUpdated(x.userCtx("/dash", "", "u1"), "notes")
	if want := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC); !ok || !got.Equal(want) {
		t.Fatalf("last update = %v %v, want %v", got, ok, want)
	}
}
