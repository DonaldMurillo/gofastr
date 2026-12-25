package entityui

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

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
	"github.com/DonaldMurillo/gofastr/internal/clientip"
	"github.com/DonaldMurillo/gofastr/internal/fieldtext"
	"github.com/DonaldMurillo/gofastr/internal/teststorage"
)

// --- FormData Simulator & Shared Security Helpers ---

var (
	formTagRe       = regexp.MustCompile(`(?s)<(/?)(form|input|select|textarea|option)\b([^>]*)>`)
	attrRe          = regexp.MustCompile(`([a-zA-Z_:-]+)(?:="([^"]*)")?`)
	simpleColorRe   = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	localDateTimeRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(:\d{2}(\.\d{1,3})?)?$`)
)

func sanitizedValue(typ, v string) string {
	switch typ {
	case "color":
		if simpleColorRe.MatchString(v) {
			return strings.ToLower(v)
		}
		return "#000000"
	case "datetime-local":
		if !localDateTimeRe.MatchString(v) {
			return ""
		}
	}
	return v
}

type selectAcc struct {
	name, owner, picked, first  string
	marked, pickedOff, hasFirst bool
}

func (s *selectAcc) finish(formID string, out map[string]string) {
	if s.name != "" && s.owner == formID {
		if s.marked && !s.pickedOff {
			out[s.name] = s.picked
		} else if !s.marked && s.hasFirst {
			out[s.name] = s.first
		}
	}
	s.name = ""
}

func (s *selectAcc) addOption(formID string, attrs map[string]string, disabled bool) {
	if s.name == "" || s.owner != formID {
		return
	}
	if _, on := attrs["selected"]; on {
		s.picked, s.pickedOff, s.marked = attrs["value"], disabled, true
	}
	if !disabled && !s.hasFirst {
		s.first, s.hasFirst = attrs["value"], true
	}
}

func parseTagAttrs(raw string) map[string]string {
	attrs := map[string]string{}
	for _, a := range attrRe.FindAllStringSubmatch(raw, -1) {
		attrs[a[1]] = html.UnescapeString(a[2])
	}
	return attrs
}

func recordInputControl(attrs map[string]string, out map[string]string) {
	if t := attrs["type"]; t == "checkbox" || t == "radio" {
		if _, on := attrs["checked"]; !on {
			return
		}
	}
	out[attrs["name"]] = sanitizedValue(attrs["type"], attrs["value"])
}

func recordFormControl(body, formID, tag, owner string, attrs map[string]string, matches [][]int, i int, sel *selectAcc, out map[string]string) {
	_, disabled := attrs["disabled"]
	if tag == "option" {
		sel.addOption(formID, attrs, disabled)
		return
	}
	if tag == "select" {
		*sel = selectAcc{}
		if attrs["name"] != "" && !disabled {
			sel.name, sel.owner = attrs["name"], owner
		}
		return
	}
	if attrs["name"] == "" || disabled || owner != formID {
		return
	}
	if tag == "input" {
		recordInputControl(attrs, out)
		return
	}
	end := len(body)
	if i+1 < len(matches) {
		end = matches[i+1][0]
	}
	out[attrs["name"]] = html.UnescapeString(body[matches[i][1]:end])
}

func formFields(body, formID string) map[string]string {
	out := map[string]string{}
	current := ""
	var sel selectAcc
	matches := formTagRe.FindAllStringSubmatchIndex(body, -1)
	for i, m := range matches {
		closing, tag, attrs := body[m[2]:m[3]], body[m[4]:m[5]], parseTagAttrs(body[m[6]:m[7]])
		if tag == "form" {
			current = ""
			if closing == "" {
				current = attrs["id"]
			}
			continue
		}
		if closing != "" {
			if tag == "select" {
				sel.finish(formID, out)
			}
			continue
		}
		owner := current
		if f, ok := attrs["form"]; ok {
			owner = f
		}
		recordFormControl(body, formID, tag, owner, attrs, matches, i, &sel, out)
	}
	return out
}

func maskToken(t *testing.T, x *testUI) { t.Helper(); maskInvoiceField(t, x, "token") }

func maskInvoiceField(t *testing.T, x *testUI, field string) {
	t.Helper()
	ch, err := x.host.Crud(mustEntity(t, x, "invoices"))
	if err != nil {
		t.Fatal(err)
	}
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterGet, func(_ context.Context, data any) error {
		if p, ok := data.(*hook.GetPayload); ok && p.Result != nil {
			p.Result[field] = "****"
		}
		return nil
	})
}

func putInvoice(t *testing.T, x *testUI, vals map[string]string) int {
	t.Helper()
	ch, err := x.host.Crud(mustEntity(t, x, "invoices"))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(vals)
	req := httptest.NewRequest(http.MethodPut, "/api/invoices/inv-1", strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", "inv-1")
	rec := httptest.NewRecorder()
	ch.Update().ServeHTTP(rec, req.WithContext(asUser(req.Context(), "u1")))
	return rec.Code
}

func storedToken(t *testing.T, x *testUI) string {
	t.Helper()
	ch, err := x.host.Crud(mustEntity(t, x, "invoices"))
	if err != nil {
		t.Fatal(err)
	}
	row, err := ch.GetOne(asUser(context.Background(), "u1"), "inv-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	return fieldtext.Cell((&meta{}).rowValue(row, "token"))
}

type fakeAudit struct {
	entries []AuditEntry
	err     error
}

func (f fakeAudit) Trail(context.Context, string, string, int) ([]AuditEntry, error) {
	return f.entries, f.err
}

type nullAudit struct{}

func (nullAudit) Trail(context.Context, string, string, int) ([]AuditEntry, error) { return nil, nil }

func pageCtx(path string, policy *access.RolePolicy, u string, roles ...string) context.Context {
	return app.WithRequest(bulkCtx(u, policy, roles...), httptest.NewRequest(http.MethodGet, path, nil))
}

func readGatedInvoices(t *testing.T, ext Extensions) (*testUI, *access.RolePolicy) {
	t.Helper()
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: "invoices:read", Update: "invoices:update"}}
	ents["invoices"] = inv
	x := newTestUIExt(t, ents, invoiceRows(), ext, withAPI(map[string]string{"invoices": "/api/invoices"}))
	policy := access.NewRolePolicy()
	policy.Register("invoices:read", "invoices:update")
	return x, policy
}

func elevatedClerk(x *testUI, policy *access.RolePolicy, path, query string) context.Context {
	return crud.WithElevation(access.WithRoles(access.WithPolicy(x.userCtx(path, query, "u1"), policy), []string{"clerk"}), "invoices")
}

// --- Masked Fields & Activity Mask Security ---

func TestMaskedTextSurvivesUnrelatedSave(t *testing.T) {
	x := newInvoiceUI(t)
	maskToken(t, x)
	body := renderRecord(t, x, "inv-1", nil)
	vals := formFields(body, "eui-invoices-form")
	if strings.Contains(body, "tok-secret") || vals["number"] == "" || vals["token"] != "" || !strings.Contains(body, i18nui.EntitySet.English()) {
		t.Fatalf("masked field render/form wrong")
	}
	if _, ok := vals["token"]; ok {
		t.Fatal("SECURITY: form submits masked token")
	}
	vals["number"] = "INV-1b"
	if putInvoice(t, x, vals) != http.StatusOK || storedToken(t, x) != "tok-secret" {
		t.Fatal("SECURITY: unrelated save altered token")
	}
}

func TestDeclaredMaskIsWriteOnly(t *testing.T) {
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Fields = slices.Clone(inv.Fields)
	for i := range inv.Fields {
		if inv.Fields[i].Name == "token" {
			inv.Fields[i].Mask = func(context.Context, any) any { return "****" }
		}
	}
	ents["invoices"] = inv
	x := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices", "payments": "/api/payments", "customers": "/api/customers"}))
	body := renderRecord(t, x, "inv-1", nil)
	vals := formFields(body, "eui-invoices-form")
	if _, ok := vals["token"]; ok || strings.Contains(body, "tok-secret") {
		t.Fatal("SECURITY: declared Mask leaked or submitted")
	}
	vals["number"] = "INV-1b"
	if putInvoice(t, x, vals) != http.StatusOK || storedToken(t, x) != "tok-secret" {
		t.Fatal("SECURITY: save rewrote declared-mask token")
	}
}

func TestMaskedTextReplaceForm(t *testing.T) {
	x := newInvoiceUI(t)
	maskToken(t, x)
	body := renderRecord(t, x, "inv-1", nil)
	const id = "eui-invoices-replace-token"
	if !strings.Contains(body, `id="`+id+`"`) || !strings.Contains(body, `data-cui-rpc-method="PUT"`) {
		t.Fatal("Replace form missing")
	}
	vals := formFields(body, id)
	delete(vals, "_csrf")
	if v, ok := vals["token"]; len(vals) != 1 || !ok || v != "" {
		t.Fatalf("Replace fields = %v", vals)
	}
	if !regexp.MustCompile(`<input[^>]*name="token"[^>]*required|<input[^>]*required[^>]*name="token"`).MatchString(body) {
		t.Fatal("Replace input not required")
	}
	vals["token"] = "tok-new"
	if putInvoice(t, x, vals) != http.StatusOK || storedToken(t, x) != "tok-new" {
		t.Fatal("Replace did not store new token")
	}
}

func TestMaskedNumberReplaceTakesFractions(t *testing.T) {
	mask := func(context.Context, any) any { return "****" }
	staff := entity.EntityConfig{Table: "staff", Fields: []schema.Field{
		{Name: "id", Type: schema.String}, {Name: "salary", Type: schema.Decimal, Mask: mask},
		{Name: "rate", Type: schema.Float, Mask: mask}, {Name: "grade", Type: schema.Int, Mask: mask},
	}}
	x := newTestUI(t, map[string]entity.EntityConfig{"staff": staff.WithTimestamps(false)},
		map[string][]map[string]any{"staff": {{"id": "s1", "salary": "1234.567891", "rate": 0.5, "grade": 3}}},
		withAPI(map[string]string{"staff": "/api/staff"}))
	h := string(x.ui.Record("staff", "s1").Base("/rec/staff").RenderCtx(x.userCtx("/rec/staff/s1", "", "u1")))
	for name, step := range map[string]string{"salary": "0.0001", "rate": "0.000000001", "grade": "1"} {
		if !strings.Contains(tagFor(t, h, name), `step="`+step+`"`) {
			t.Errorf("%s missing step %s", name, step)
		}
	}
}

func TestActivityHidesHookMaskedField(t *testing.T) {
	for _, locked := range []bool{false, true} {
		ents := invoiceEntities()
		if locked {
			inv := ents["invoices"]
			d := *inv.Display
			d.Fields = map[string]entity.FieldDisplay{"memo": {Locked: true}}
			inv.Display = &d
			ents["invoices"] = inv
		}
		x := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices", "payments": "/api/payments", "customers": "/api/customers"}),
			withAudit(fakeAudit{entries: []AuditEntry{{At: time.Now(), Actor: "u1", Operation: "update",
				Before: map[string]any{"memo": "old-secret-memo", "issuedOn": "2026-01-05"},
				After:  map[string]any{"memo": "new-secret-memo", "issuedOn": "2026-02-09"}}}}))
		maskInvoiceField(t, x, "memo")
		body := activityBody(t, x)
		if strings.Contains(body, "secret-memo") || !strings.Contains(body, `data-cui-internal="">Issued On</span>`) {
			t.Fatalf("locked=%v activity mask wrong", locked)
		}
	}
}

func TestActivityHidesMaskOfNonEmptyOnly(t *testing.T) {
	x := invoiceUIWithChanges(t, map[string]any{"memo": "old-secret-memo", "issuedOn": "2026-01-05"}, map[string]any{"memo": "", "issuedOn": "2026-02-09"})
	if _, err := x.db.Exec(`UPDATE invoices SET memo = '' WHERE id = 'inv-1'`); err != nil {
		t.Fatal(err)
	}
	ch, err := x.host.Crud(mustEntity(t, x, "invoices"))
	if err != nil {
		t.Fatal(err)
	}
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterGet, func(_ context.Context, data any) error {
		if p, ok := data.(*hook.GetPayload); ok && p.Result != nil {
			if s, _ := p.Result["memo"].(string); s != "" {
				p.Result["memo"] = "****"
			}
		}
		return nil
	})
	if body := activityBody(t, x); strings.Contains(body, "secret-memo") || !strings.Contains(body, `data-cui-internal="">Issued On</span>`) {
		t.Fatal("non-empty mask probe failed")
	}
}

func TestActivityProbeFailureHidesProbed(t *testing.T) {
	x := invoiceUIWithChanges(t, map[string]any{"memo": "old-secret-memo"}, map[string]any{"memo": ""})
	if _, err := x.db.Exec(`UPDATE invoices SET memo = '' WHERE id = 'inv-1'`); err != nil {
		t.Fatal(err)
	}
	ch, err := x.host.Crud(mustEntity(t, x, "invoices"))
	if err != nil {
		t.Fatal(err)
	}
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterGet, func(_ context.Context, data any) error {
		if p, ok := data.(*hook.GetPayload); ok && p.Result != nil {
			if s, _ := p.Result["memo"].(string); strings.HasPrefix(s, "entityui-probe") {
				panic("unexpected value")
			}
		}
		return nil
	})
	if strings.Contains(activityBody(t, x), "secret-memo") {
		t.Fatal("SECURITY: failed probe leaked field")
	}
}

// --- Override & Override Security ---

type overrideWorld struct {
	x    *testUI
	ops  []string
	why  []string
	from []map[string]any
}

func newOverrideWorld(t *testing.T, tune func(map[string]entity.EntityConfig)) *overrideWorld {
	t.Helper()
	ents := invoiceEntities()
	if tune != nil {
		tune(ents)
	}
	w := &overrideWorld{}
	w.x = newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}), withAudit(nullAudit{}))
	inv := mustEntity(t, w.x, "invoices")
	inv.MarkAudited()
	ch, err := w.x.host.Crud(inv)
	if err != nil {
		t.Fatal(err)
	}
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterUpdate, func(ctx context.Context, data any) error {
		row, ok := data.(map[string]any)
		if !ok {
			t.Errorf("AfterUpdate payload %T", data)
			return nil
		}
		w.from = append(w.from, row)
		w.ops = append(w.ops, crud.AuditOperationFor(ctx, "invoices", "inv-1"))
		w.why = append(w.why, crud.StateOverrideReason(ctx))
		return nil
	})
	return w
}

func overrideCtx(policy *access.RolePolicy, roles ...string) context.Context {
	return bulkCtx("u1", policy, roles...)
}

func overridePolicy(t *testing.T, grants ...access.Permission) *access.RolePolicy {
	t.Helper()
	policy := access.NewRolePolicy()
	policy.Register(grants...)
	grant(t, policy, "boss", grants...)
	return policy
}

func postOverride(t *testing.T, w *overrideWorld, ctx context.Context, contentType, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/invoices/inv-1/_override", strings.NewReader(body)).WithContext(ctx)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	w.x.ui.OverrideHandler("invoices").ServeHTTP(rec, req)
	return rec
}

func assertInvoiceUntouched(t *testing.T, w *overrideWorld) {
	t.Helper()
	if s := invoiceStatus(t, w.x, "inv-1"); s != "draft" || len(w.ops) != 0 {
		t.Fatalf("record mutated or audited: status=%q ops=%v", s, w.ops)
	}
}

func noCapCtx() context.Context {
	policy := access.NewRolePolicy()
	policy.Register("invoices:read", "invoices:update")
	return bulkCtx("u1", policy, "clerk")
}

func TestOverrideFormDrawnForCapableCaller(t *testing.T) {
	w := newOverrideWorld(t, nil)
	if strings.Contains(renderRecord(t, w.x, "inv-1", nil), "Override status") || strings.Contains(renderRecord(t, w.x, "inv-1", func(b *RecordBuilder) { b.Override() }), "Override status") {
		t.Fatal("override form drawn unexpectedly")
	}
	body := string(w.x.ui.Record("invoices", "inv-1").Base("/rec/invoices").Override().RenderCtx(overrideCtx(overridePolicy(t, "invoices:override_state"), "boss")))
	for _, want := range []string{"<details", "Override status", `action="/api/invoices/inv-1/_override"`, `name="state"`, `value="draft"`, `value="open"`, `value="paid"`, `name="reason"`, "required", "data-cui-confirm"} {
		if !strings.Contains(body, want) {
			t.Errorf("override form missing %q", want)
		}
	}
	if !strings.Contains(body, `selected="" value="draft"`) && !strings.Contains(body, `value="draft" selected`) {
		t.Error("current state not selected")
	}
}

func TestOverrideFormNeedsStatesAndAudit(t *testing.T) {
	statesless := newTestUI(t, map[string]entity.EntityConfig{"customers": invoiceEntities()["customers"]},
		map[string][]map[string]any{"customers": invoiceRows()["customers"]}, withAPI(map[string]string{"customers": "/api/customers"}), withAudit(nullAudit{}))
	if strings.Contains(string(statesless.ui.Record("customers", "cus-1").Base("/rec/customers").Override().RenderCtx(overrideCtx(overridePolicy(t, "customers:override_state"), "boss"))), "Override status") {
		t.Fatal("statesless entity drew override")
	}
	noAudit := newTestUI(t, invoiceEntities(), invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
	if strings.Contains(string(noAudit.ui.Record("invoices", "inv-1").Base("/rec/invoices").Override().RenderCtx(overrideCtx(overridePolicy(t, "invoices:override_state"), "boss"))), "Override status") {
		t.Fatal("no-audit app drew override")
	}
}

func TestOverrideJSONAnswer(t *testing.T) {
	w := newOverrideWorld(t, nil)
	rec := postOverride(t, w, overrideCtx(overridePolicy(t, "invoices:override_state"), "boss"), "application/json", `{"state":"paid","reason":"customer paid by phone"}`)
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("X-Gofastr-Toast") == "" ||
		invoiceStatus(t, w.x, "inv-1") != "paid" || !slices.Equal(w.ops, []string{"state_override"}) || !slices.Equal(w.why, []string{"customer paid by phone"}) {
		t.Fatalf("JSON override failed: %d ops=%v why=%v", rec.Code, w.ops, w.why)
	}
}

func TestOverridePlainPostRedirects(t *testing.T) {
	w := newOverrideWorld(t, nil)
	form := url.Values{"state": {"open"}, "reason": {"data repair"}, "back": {"/invoices/inv-1"}}
	rec := postOverride(t, w, overrideCtx(overridePolicy(t, "invoices:override_state"), "boss"), "application/x-www-form-urlencoded", form.Encode())
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/invoices/inv-1" || invoiceStatus(t, w.x, "inv-1") != "open" {
		t.Fatalf("plain override = %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestOverrideReasonCapIsCharacters(t *testing.T) {
	w := newOverrideWorld(t, nil)
	ctx := overrideCtx(overridePolicy(t, "invoices:override_state"), "boss")
	for _, tc := range []struct {
		n, want int
	}{{500, http.StatusOK}, {501, http.StatusBadRequest}} {
		raw, _ := json.Marshal(map[string]string{"state": "open", "reason": strings.Repeat("é", tc.n)})
		if rec := postOverride(t, w, ctx, "application/json", string(raw)); rec.Code != tc.want {
			t.Errorf("%d chars = %d, want %d", tc.n, rec.Code, tc.want)
		}
	}
}

func TestOverrideRefusesForeignBack(t *testing.T) {
	w := newOverrideWorld(t, nil)
	ctx := overrideCtx(overridePolicy(t, "invoices:override_state"), "boss")
	for _, back := range []string{"https://evil.example/", "//evil.example/", `/\evil.example/`, ""} {
		if rec := postOverride(t, w, ctx, "application/x-www-form-urlencoded", url.Values{"state": {"open"}, "reason": {"data repair"}, "back": {back}}.Encode()); rec.Code != http.StatusBadRequest {
			t.Errorf("back=%q: %d, want 400", back, rec.Code)
		}
	}
	assertInvoiceUntouched(t, w)
}

func TestOverrideRefusesOtherContentTypes(t *testing.T) {
	w := newOverrideWorld(t, nil)
	ctx := overrideCtx(overridePolicy(t, "invoices:override_state"), "boss")
	for _, ct := range []string{"text/plain", "multipart/form-data", ""} {
		if rec := postOverride(t, w, ctx, ct, `{"state":"paid","reason":"x"}`); rec.Code != http.StatusUnsupportedMediaType {
			t.Errorf("%q: %d, want 415", ct, rec.Code)
		}
	}
	assertInvoiceUntouched(t, w)
}

func TestOverrideNoCapabilityRefused(t *testing.T) {
	w := newOverrideWorld(t, nil)
	if postOverride(t, w, noCapCtx(), "application/json", `{"state":"paid","reason":"nope"}`).Code != http.StatusForbidden {
		t.Fatal("want 403")
	}
	assertInvoiceUntouched(t, w)
}

func TestOverrideWildcardRefused(t *testing.T) {
	w := newOverrideWorld(t, nil)
	policy := access.NewRolePolicy()
	policy.Register("invoices:override_state")
	grant(t, policy, "root", access.Wildcard)
	if postOverride(t, w, bulkCtx("u1", policy, "root"), "application/json", `{"state":"paid","reason":"nope"}`).Code != http.StatusForbidden {
		t.Fatal("want 403")
	}
	assertInvoiceUntouched(t, w)
}

func TestOverrideElevationIsNotCapability(t *testing.T) {
	w := newOverrideWorld(t, nil)
	if postOverride(t, w, crud.WithElevation(noCapCtx(), "invoices"), "application/json", `{"state":"paid","reason":"nope"}`).Code != http.StatusForbidden {
		t.Fatal("want 403")
	}
	assertInvoiceUntouched(t, w)
}

func TestOverrideOtherOwnerNotFound(t *testing.T) {
	installOwnerExtractor(t)
	w := newOverrideWorld(t, func(ents map[string]entity.EntityConfig) {
		inv := ents["invoices"]
		inv.Fields = append(inv.Fields, schema.Field{Name: "owner_id", Type: schema.String, Hidden: true})
		inv.Scope = &entity.ScopeConfig{OwnerField: "owner_id"}
		ents["invoices"] = inv
	})
	if _, err := w.x.db.Exec(`UPDATE invoices SET owner_id = 'u2' WHERE id = 'inv-1'`); err != nil {
		t.Fatal(err)
	}
	if postOverride(t, w, overrideCtx(overridePolicy(t, "invoices:override_state"), "boss"), "application/json", `{"state":"paid","reason":"nope"}`).Code != http.StatusNotFound {
		t.Fatal("want 404")
	}
	assertInvoiceUntouched(t, w)
}

func TestOverrideBlankReasonRefused(t *testing.T) {
	w := newOverrideWorld(t, nil)
	ctx := overrideCtx(overridePolicy(t, "invoices:override_state"), "boss")
	for _, reason := range []string{"", "   ", "\t\n"} {
		raw, _ := json.Marshal(map[string]string{"state": "paid", "reason": reason})
		if postOverride(t, w, ctx, "application/json", string(raw)).Code != http.StatusBadRequest {
			t.Fatalf("reason %q accepted", reason)
		}
	}
	assertInvoiceUntouched(t, w)
}

func TestOverrideReasonTooLongRefused(t *testing.T) {
	w := newOverrideWorld(t, nil)
	if postOverride(t, w, overrideCtx(overridePolicy(t, "invoices:override_state"), "boss"), "application/json", `{"state":"paid","reason":"`+strings.Repeat("x", 501)+`"}`).Code != http.StatusBadRequest {
		t.Fatal("want 400")
	}
	assertInvoiceUntouched(t, w)
}

func TestOverrideUnknownStateRefused(t *testing.T) {
	w := newOverrideWorld(t, nil)
	ctx := overrideCtx(overridePolicy(t, "invoices:override_state"), "boss")
	for _, state := range []string{"archived", "", "DRAFT"} {
		if postOverride(t, w, ctx, "application/json", `{"state":"`+state+`","reason":"why"}`).Code != http.StatusBadRequest {
			t.Fatalf("state %q accepted", state)
		}
	}
	assertInvoiceUntouched(t, w)
}

func TestOverrideNoAuditLogRefused(t *testing.T) {
	w := newOverrideWorld(t, nil)
	e := mustEntity(t, w.x, "invoices")
	fresh := entity.Define(e.GetName(), e.Config)
	fresh.SetDB(w.x.db)
	w.x.host.reg.ents["invoices"] = fresh
	w.x.host.cruds = map[string]*crud.CrudHandler{}
	if postOverride(t, w, overrideCtx(overridePolicy(t, "invoices:override_state"), "boss"), "application/json", `{"state":"paid","reason":"why"}`).Code != http.StatusConflict {
		t.Fatal("want 409")
	}
	assertInvoiceUntouched(t, w)
}

func TestOverrideCrossSiteRefused(t *testing.T) {
	w := newOverrideWorld(t, nil)
	req := httptest.NewRequest(http.MethodPost, "/api/invoices/inv-1/_override", strings.NewReader(`{"state":"paid","reason":"nope"}`)).
		WithContext(overrideCtx(overridePolicy(t, "invoices:override_state"), "boss"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()
	w.x.ui.OverrideHandler("invoices").ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("got %d, want 403", rec.Code)
	}
	assertInvoiceUntouched(t, w)
}

func TestOverrideBodyCapped(t *testing.T) {
	w := newOverrideWorld(t, nil)
	if postOverride(t, w, overrideCtx(overridePolicy(t, "invoices:override_state"), "boss"), "application/json", `{"state":"paid","reason":"`+strings.Repeat("y", 1<<20)+`"}`).Code != http.StatusRequestEntityTooLarge {
		t.Fatal("want 413")
	}
	assertInvoiceUntouched(t, w)
}

func TestOverridePOSTOnly(t *testing.T) {
	w := newOverrideWorld(t, nil)
	ctx := overrideCtx(overridePolicy(t, "invoices:override_state"), "boss")
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		rec := httptest.NewRecorder()
		w.x.ui.OverrideHandler("invoices").ServeHTTP(rec, httptest.NewRequest(method, "/api/invoices/inv-1/_override", nil).WithContext(ctx))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s = %d, want 405", method, rec.Code)
		}
	}
	assertInvoiceUntouched(t, w)
}

func TestOverrideSuccessOneAuditRow(t *testing.T) {
	w := newOverrideWorld(t, nil)
	rec := postOverride(t, w, overrideCtx(overridePolicy(t, "invoices:override_state"), "boss"), "application/json", `{"state":"paid","reason":"caller paid by wire"}`)
	if rec.Code != http.StatusOK || invoiceStatus(t, w.x, "inv-1") != "paid" ||
		!slices.Equal(w.ops, []string{"state_override"}) || !slices.Equal(w.why, []string{"caller paid by wire"}) || len(w.from) != 1 || w.from[0]["status"] != "paid" {
		t.Fatalf("override audit wrong: %d ops=%v why=%v", rec.Code, w.ops, w.why)
	}
}

func TestOverrideWriteRefusalStatus(t *testing.T) {
	w := newOverrideWorld(t, func(ents map[string]entity.EntityConfig) {
		inv := ents["invoices"]
		inv.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: "invoices:read", Update: "invoices:update"}}
		ents["invoices"] = inv
	})
	policy := overridePolicy(t, "invoices:override_state", "invoices:read")
	policy.Register("invoices:update")
	if postOverride(t, w, overrideCtx(policy, "boss"), "application/json", `{"state":"paid","reason":"no update"}`).Code != http.StatusForbidden {
		t.Fatal("SECURITY: no update grant not 403")
	}
	assertInvoiceUntouched(t, w)
	if strings.Contains(string(w.x.ui.Record("invoices", "inv-1").Base("/rec/invoices").Override().RenderCtx(overrideCtx(policy, "boss"))), "Override status") {
		t.Fatal("override form drawn without update perm")
	}
	for want, refusal := range map[int]error{http.StatusBadRequest: errors.New("closed period"), http.StatusForbidden: handler.Errorf(http.StatusForbidden, "closed period")} {
		w = newOverrideWorld(t, nil)
		ch, _ := w.x.host.Crud(mustEntity(t, w.x, "invoices"))
		ch.Hooks.RegisterHook(hook.BeforeUpdate, func(context.Context, any) error { return refusal })
		if got := postOverride(t, w, overrideCtx(overridePolicy(t, "invoices:override_state"), "boss"), "application/json", `{"state":"paid","reason":"hook"}`).Code; got != want {
			t.Fatalf("hook refusal = %d, want %d", got, want)
		}
		assertInvoiceUntouched(t, w)
	}
}

func TestOverrideWriteRunsBeforeGet(t *testing.T) {
	w := newOverrideWorld(t, nil)
	ch, _ := w.x.host.Crud(mustEntity(t, w.x, "invoices"))
	calls := 0
	ch.Hooks.RegisterHook(hook.BeforeGet, func(_ context.Context, data any) error {
		calls++
		if calls > 1 {
			data.(*hook.GetPayload).AddWhere("id <> $1", "inv-1")
		}
		return nil
	})
	if postOverride(t, w, overrideCtx(overridePolicy(t, "invoices:override_state"), "boss"), "application/json", `{"state":"paid","reason":"hidden"}`).Code != http.StatusNotFound {
		t.Fatal("SECURITY: hidden at write not 404")
	}
	assertInvoiceUntouched(t, w)
}

// --- Record Security, Elevation, Changes, Fail-Closed, CopyLink, Refusals, CrossOwner, Kind Redaction, Write Gate, Trash ---

func TestRecordPanickingTabFailsTabOnly(t *testing.T) {
	x := newTestUIExt(t, invoiceEntities(), invoiceRows(), Extensions{Entities: map[string]Extension{
		"invoices": {Tabs: []Tab{{Key: "boom", Build: func(TabContext) (component.Component, error) { panic("kaboom") }}}},
	}}, withAPI(map[string]string{"invoices": "/api/invoices"}))
	body := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").RenderCtx(x.userCtx("/rec/invoices/inv-1", "?tab=boom", "u1")))
	want := strings.ReplaceAll(i18nui.EntitySlotFailed.English(), "'", "&#39;")
	if !strings.Contains(body, want) || !strings.Contains(body, "INV-1") || strings.Contains(body, "kaboom") {
		t.Fatal("tab panic handling wrong")
	}
}

func TestRecordTabsAreQueryLinks(t *testing.T) {
	x := newInvoiceUI(t, withAudit(fakeAudit{}))
	render := func(tab string) string {
		return string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").Related("payments").Activity().RenderCtx(x.userCtx("/rec/invoices/inv-1", "?tab="+tab, "u1")))
	}
	body := render("")
	for _, want := range []string{`href="/rec/invoices/inv-1?tab=edit"`, `href="/rec/invoices/inv-1?tab=related"`, `href="/rec/invoices/inv-1?tab=activity"`,
		`aria-current="page" class="fui-tab-nav__link" data-cui-internal="" href="/rec/invoices/inv-1?tab=edit"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %s", want)
		}
	}
	if strings.Contains(body, "data-cui-signal-set") || strings.Count(body, `aria-current="page"`) != 1 {
		t.Fatal("tab nav wiring wrong")
	}
	if unknown := render("nonsense"); strings.Contains(unknown, i18nui.EntitySlotFailed.English()) && strings.Contains(unknown, `?tab=nonsense`) {
		t.Fatal("unknown tab failed")
	}
}

func TestRecordRelatedTabNewLink(t *testing.T) {
	body := relatedTab(newInvoiceUI(t), "invoices", "inv-1", "payments")
	if !strings.Contains(body, `href="/rec/payments/create?prefill_invoice_id=inv-1"`) || !strings.Contains(body, ">Payments<") {
		t.Fatal("Related New link missing")
	}
}

func TestRecordActivityHidesMaskedAndHidden(t *testing.T) {
	body := activityBody(t, invoiceUIWithChanges(t,
		map[string]any{"number": "INV-1", "token": "tok-secret", "user_hash": "h"},
		map[string]any{"number": "INV-2", "token": "tok-secret2", "user_hash": "h2"}))
	if !strings.Contains(body, `fui-change-list__label" data-cui-internal="">Number</span>`) || !strings.Contains(body, `from </span>INV-1</del>`) || !strings.Contains(body, `to </span>INV-2</ins>`) ||
		strings.Contains(body, "tok-secret") || strings.Contains(body, "user_hash") {
		t.Fatal("Activity hidden/masked diff wrong")
	}
}

func TestRecord422FieldNamesMatchControls(t *testing.T) {
	x := newInvoiceUI(t)
	ch, _ := x.host.Crud(mustEntity(t, x, "invoices"))
	req := httptest.NewRequest(http.MethodPost, "/api/invoices", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	ch.Create().ServeHTTP(rec, req.WithContext(asUser(req.Context(), "u1")))
	if rec.Code != http.StatusUnprocessableEntity && rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d", rec.Code)
	}
	var env struct {
		Fields map[string][]string `json:"fields"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || len(env.Fields) == 0 {
		t.Fatalf("bad 422 envelope: %v", err)
	}
	body := renderRecord(t, x, "inv-1", nil)
	for name := range env.Fields {
		if !strings.Contains(body, `name="`+name+`"`) {
			t.Fatalf("422 field %q not in form", name)
		}
	}
}

func TestRecordChromeComesFromTranslator(t *testing.T) {
	cat := i18n.NewMapCatalog()
	mapped := map[i18n.Phrase]string{
		i18nui.EntityTabEdit: "BEARBEITEN", i18nui.EntitySave: "SPEICHERN", i18nui.EntitySaved: "GESPEICHERT",
		i18nui.EntityDetails: "ANGABEN", i18nui.EntityLeaveGuard: "UNGESPEICHERTE ÄNDERUNGEN",
		i18nui.EntityLeaveGuardTitle: "ÄNDERUNGEN VERWERFEN?", i18nui.EntityLeaveGuardAccept: "VERWERFEN",
		i18nui.EntityNotFound: "NICHT GEFUNDEN",
	}
	for k, v := range mapped {
		cat.Set("de", k.Key(), i18n.Message{Text: v})
	}
	x := newInvoiceUI(t, withTranslator(i18n.NewTranslator(cat, "en")))
	deCtx := func(path string) context.Context {
		return i18n.WithContext(x.userCtx(path, "", "u1"), i18n.Locale{Tag: "de"})
	}
	body := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").RenderCtx(deCtx("/rec/invoices/inv-1")))
	for _, want := range []string{"BEARBEITEN", "SPEICHERN", "GESPEICHERT", "ANGABEN",
		`data-hui-leave-guard-message="UNGESPEICHERTE ÄNDERUNGEN"`, `data-hui-leave-guard-title="ÄNDERUNGEN VERWERFEN?"`, `data-hui-leave-guard-accept="VERWERFEN"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing translated %q", want)
		}
	}
	if !strings.Contains(string(x.ui.Record("invoices", "no-such-id").Base("/rec/invoices").RenderCtx(deCtx("/rec/invoices/none"))), "NICHT GEFUNDEN") {
		t.Fatal("not-found not translated")
	}
}

func checkCreatePrefillSkipsMedia(t *testing.T, withStore bool) {
	t.Helper()
	opts := []testUIOption{withAPI(map[string]string{"products": "/api/products"})}
	if withStore {
		opts = append(opts, withStorage(teststorage.New(t, t.TempDir())))
	}
	x := newTestUIExt(t, map[string]entity.EntityConfig{"products": {Fields: fields(
		schema.Field{Name: "name", Type: schema.String, Required: true},
		schema.Field{Name: "photo", Type: schema.Image, Required: true},
		schema.Field{Name: "manual", Type: schema.File, Required: true},
	), Exposure: &entity.ExposureConfig{Public: true}}}, nil, Extensions{FilesURL: "/uploads/"}, opts...)
	q := "?prefill_name=Wrench&prefill_manual=https://evil.example/payload.exe&prefill_photo=https://evil.example/pixel.png"
	body := string(x.ui.Create("products").Base("/products").RenderCtx(x.ctx("/products/create", q)))
	if !strings.Contains(body, `value="Wrench"`) || strings.Contains(body, "evil.example") {
		t.Fatal("media prefill leaked or name lost")
	}
	if !withStore {
		return
	}
	for _, tag := range regexp.MustCompile(`<input[^>]*type="file"[^>]*>`).FindAllString(body, -1) {
		if !strings.Contains(tag, "required") {
			t.Fatalf("prefill stripped required: %s", tag)
		}
	}
}

func TestCreatePrefillSkipsMediaFields(t *testing.T) {
	t.Run("with-store", func(t *testing.T) { checkCreatePrefillSkipsMedia(t, true) })
	t.Run("no-store", func(t *testing.T) { checkCreatePrefillSkipsMedia(t, false) })
}

type peek struct {
	ui     *UI
	drawn  *bool
	titled *bool
}

func (p peek) Render() render.HTML { return "" }
func (p peek) RenderCtx(ctx context.Context) render.HTML {
	*p.drawn = true
	_, *p.titled = p.ui.RecordTitle(ctx, "invoices", "inv-1")
	return ""
}

type buildFunc func(ui *UI, ctx context.Context) (component.Component, error)

func assertBuildRunsAsCaller(t *testing.T, what, query string, mount func(buildFunc) Extensions) {
	t.Helper()
	titled, ran, drawn, drawTitled := true, false, false, false
	x, policy := readGatedInvoices(t, mount(func(u *UI, ctx context.Context) (component.Component, error) {
		ran = true
		_, titled = u.RecordTitle(ctx, "invoices", "inv-1")
		return peek{u, &drawn, &drawTitled}, nil
	}))
	x.ui.Record("invoices", "inv-1").Base("/rec/invoices").RenderCtx(elevatedClerk(x, policy, "/rec/invoices/inv-1", query))
	if !ran || !drawn || titled || drawTitled {
		t.Fatalf("SECURITY %s: ran=%v drawn=%v titled=%v drawTitled=%v", what, ran, drawn, titled, drawTitled)
	}
}

func TestActionRunIsNotElevated(t *testing.T) {
	readable, ran := true, false
	x, policy := readGatedInvoices(t, Extensions{Entities: map[string]Extension{"invoices": {Actions: []Action{{
		Key: "peek", Label: testPhrase("Peek"), Bulk: true,
		Run: func(ctx context.Context, ac ActionContext) error {
			ran = true
			readable = ac.Crud.CanReadRecordScoped(ctx, ac.IDs[0])
			return nil
		},
	}}}}})
	if code, _ := postBulk(t, x, crud.WithElevation(bulkCtx("u1", policy, "clerk"), "invoices"), map[string]any{"action": "run:peek", "scope": "selected", "ids": []string{"inv-1"}}); code != http.StatusOK || !ran || readable {
		t.Fatalf("SECURITY: code=%d ran=%v readable=%v", code, ran, readable)
	}
}

func TestTabBuildIsNotElevated(t *testing.T) {
	assertBuildRunsAsCaller(t, "tab", "?tab=peek", func(build buildFunc) Extensions {
		return Extensions{Entities: map[string]Extension{"invoices": {Tabs: []Tab{{Key: "peek", Label: testPhrase("Peek"), Build: func(tc TabContext) (component.Component, error) { return build(tc.UI, tc.Ctx) }}}}}}
	})
}

func TestSidePanelBuildIsNotElevated(t *testing.T) {
	assertBuildRunsAsCaller(t, "side panel", "", func(build buildFunc) Extensions {
		return Extensions{Entities: map[string]Extension{"invoices": {Side: []SidePanel{{Key: "peek", Title: testPhrase("Peek"), Build: func(rc RecordContext) (component.Component, error) { return build(rc.UI, rc.Ctx) }}}}}}
	})
}

func TestReplacedBodiesAreNotElevated(t *testing.T) {
	var recDrawn, recTitled, listDrawn, listTitled bool
	x, policy := readGatedInvoices(t, Extensions{Entities: map[string]Extension{"invoices": {
		Record: func(rc RecordContext) (component.Component, error) { return peek{rc.UI, &recDrawn, &recTitled}, nil },
		List:   func(lc ListContext) (component.Component, error) { return peek{lc.UI, &listDrawn, &listTitled}, nil },
	}}})
	x.ui.Record("invoices", "inv-1").Base("/rec/invoices").RenderCtx(elevatedClerk(x, policy, "/rec/invoices/inv-1", ""))
	x.ui.List("invoices").RenderCtx(elevatedClerk(x, policy, "/rec/invoices", ""))
	if !recDrawn || !listDrawn || recTitled || listTitled {
		t.Fatalf("SECURITY: rec=(%v,%v) list=(%v,%v)", recDrawn, recTitled, listDrawn, listTitled)
	}
}

func ownerMaskHook(t *testing.T, x *testUI, owners map[string]string) func() map[string]int {
	t.Helper()
	ch, err := x.host.Crud(mustEntity(t, x, "invoices"))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	calls := map[string]int{}
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterGet, func(_ context.Context, data any) error {
		p, ok := data.(*hook.GetPayload)
		if !ok || p.Result == nil {
			return nil
		}
		mu.Lock()
		calls[p.ID]++
		mu.Unlock()
		own, known := owners[p.ID]
		if !known {
			return errors.New("no such invoice")
		}
		if own != "u1" {
			p.Result["memo"] = "****"
		}
		return nil
	})
	return func() map[string]int {
		mu.Lock()
		defer mu.Unlock()
		out := map[string]int{}
		for k, v := range calls {
			out[k] = v
		}
		return out
	}
}

func changeEntry(id string) (map[string]any, map[string]any) {
	return map[string]any{"id": id, "memo": "old-secret-memo", "issuedOn": "2026-01-05"},
		map[string]any{"id": id, "memo": "new-secret-memo", "issuedOn": "2026-02-09"}
}

func TestChangesAsksHooksAboutTheRealRecord(t *testing.T) {
	x := newInvoiceUI(t)
	ownerMaskHook(t, x, map[string]string{"inv-1": "someone-else"})
	before, after := changeEntry("inv-1")
	body := string(x.ui.Changes(x.userCtx("/admin/audit", "", "u1"), "invoices", before, after))
	if strings.Contains(body, "secret-memo") || !strings.Contains(body, `data-cui-internal="">Issued On</span>`) {
		t.Fatal("real-record hook mask failed")
	}
	x = newInvoiceUI(t)
	ownerMaskHook(t, x, map[string]string{})
	if x.ui.Changes(x.userCtx("/admin/audit", "", "u1"), "invoices", before, after) != "" {
		t.Fatal("SECURITY: refused record drew changes")
	}
}

func TestChangesRunsHooksOncePerRecord(t *testing.T) {
	x := newInvoiceUI(t)
	calls := ownerMaskHook(t, x, map[string]string{"inv-1": "someone-else"})
	ctx := WithChangeCache(x.userCtx("/admin/audit", "", "u1"))
	before, after := changeEntry("inv-1")
	if x.ui.Changes(ctx, "invoices", before, after) == "" {
		t.Fatal("first entry empty")
	}
	first := calls()["inv-1"]
	for range 4 {
		if x.ui.Changes(ctx, "invoices", before, after) == "" {
			t.Fatal("cached entry empty")
		}
	}
	if got := calls(); first == 0 || got["inv-1"] != first || got[""] != 0 {
		t.Fatalf("calls = %v, want inv-1=%d", got, first)
	}
}

func TestChangesDeletedRecordFallsBackToProbe(t *testing.T) {
	x := newInvoiceUI(t)
	maskInvoiceField(t, x, "memo")
	before, after := changeEntry("inv-gone")
	if body := string(x.ui.Changes(x.userCtx("/admin/audit", "", "u1"), "invoices", before, after)); strings.Contains(body, "secret-memo") || !strings.Contains(body, `data-cui-internal="">Issued On</span>`) {
		t.Fatal("deleted-record fallback mask failed")
	}
	x = newInvoiceUI(t)
	calls := ownerMaskHook(t, x, map[string]string{"inv-1": "someone-else"})
	if x.ui.Changes(x.userCtx("/admin/audit", "", "u1"), "invoices", before, after) != "" || calls()[""] == 0 {
		t.Fatal("deleted-record probe refusal failed")
	}
}

func TestDuplicateFailsClosedOnHook(t *testing.T) {
	for name, h := range map[string]hook.HookFunc{
		"error": func(context.Context, any) error { return errors.New("redactor down") },
		"nil":   func(_ context.Context, data any) error { data.(*hook.GetPayload).Result = nil; return nil },
	} {
		t.Run(name, func(t *testing.T) {
			x := newInvoiceUI(t)
			ch, _ := x.host.Crud(mustEntity(t, x, "invoices"))
			ch.Hooks = hook.NewHookRegistry()
			ch.Hooks.RegisterHook(hook.AfterGet, h)
			body := string(x.ui.Create("invoices").Base("/rec/invoices").RenderCtx(x.userCtx("/rec/invoices/create", "?duplicate=inv-1", "u1")))
			if strings.Contains(body, "tok-secret") || strings.Contains(body, "first note") {
				t.Fatal("SECURITY: duplicate leaked past failed hook")
			}
		})
	}
}

func TestRecordDeniedRunsNoHook(t *testing.T) {
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: "invoices:read"}}
	ents["invoices"] = inv
	x := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
	ch, _ := x.host.Crud(mustEntity(t, x, "invoices"))
	ran := 0
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterGet, func(context.Context, any) error { ran++; return nil })
	policy := access.NewRolePolicy()
	grant(t, policy, "reader", "invoices:read")
	denied := access.WithDecider(access.WithRoles(access.WithPolicy(context.Background(), policy), []string{"reader"}), denyRow("invoices:read", "inv-1"))
	x.ui.Record("invoices", "inv-1").Base("/rec/invoices").RenderCtx(denied)
	if ran != 0 {
		t.Fatalf("AfterGet ran %d times", ran)
	}
}

func TestListHonorsBeforeListScope(t *testing.T) {
	x := newInvoiceUI(t)
	ch, _ := x.host.Crud(mustEntity(t, x, "invoices"))
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeList, func(_ context.Context, data any) error {
		data.(*hook.ListPayload).AddWhere("status = $1", "paid")
		return nil
	})
	ctx := x.userCtx("/rec/invoices", "", "u1")
	if strings.Contains(string(x.ui.List("invoices").Base("/rec/invoices").RenderCtx(ctx)), "INV-1") || x.ui.StatValue(ctx, "invoices", "count", "", "", "") != "0" {
		t.Fatal("SECURITY: BeforeList scope bypassed")
	}
}

func TestRecordHiddenHonorsListAndGetHooks(t *testing.T) {
	t.Run("BeforeList hides live row", func(t *testing.T) {
		rows := invoiceRows()
		rows["invoices"] = append(rows["invoices"], map[string]any{"id": "inv-2", "number": "INV-2", "status": "paid"})
		x := newTestUI(t, invoiceEntities(), rows, withAPI(map[string]string{"invoices": "/api/invoices"}))
		ch, _ := x.host.Crud(mustEntity(t, x, "invoices"))
		ch.Hooks = hook.NewHookRegistry()
		ch.Hooks.RegisterHook(hook.BeforeList, func(_ context.Context, data any) error {
			data.(*hook.ListPayload).AddWhere("status = $1", "paid")
			return nil
		})
		ctx := asUser(context.Background(), "u1")
		if !x.ui.RecordHidden(ctx, "invoices", "inv-1") || x.ui.RecordHidden(ctx, "invoices", "inv-2") {
			t.Fatal("BeforeList RecordHidden wrong")
		}
	})
	t.Run("BeforeGet hides trashed row", func(t *testing.T) {
		x := deletedUI(t)
		ch, _ := x.host.Crud(mustEntity(t, x, "notes"))
		ch.Hooks = hook.NewHookRegistry()
		ch.Hooks.RegisterHook(hook.BeforeGet, func(_ context.Context, data any) error {
			data.(*hook.GetPayload).AddWhere("status = $1", "open")
			return nil
		})
		if !x.ui.RecordHidden(asUser(context.Background(), "u1"), "notes", "n2") {
			t.Fatal("BeforeGet RecordHidden wrong")
		}
	})
}

const trustedPeer = "10.1.2.3:4444"

func copyLinkPage(t *testing.T, x *testUI, trusted []string, remote, proto string) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/rec/invoices/inv-1", nil)
	req.RemoteAddr = remote
	req.Header.Set("X-Forwarded-Proto", proto)
	ctx := clientip.WithTrusted(context.Background(), clientip.ParseProxies(trusted))
	req = req.WithContext(ctx)
	return string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").RenderCtx(handler.SetUser(app.WithRequest(ctx, req), &testUser{id: "u1"})))
}

func TestCopyLinkRefusesForgedScheme(t *testing.T) {
	x := newInvoiceUI(t)
	for _, proto := range []string{"https://evil.example/p", "https,http", "javascript"} {
		body := copyLinkPage(t, x, []string{"10.0.0.0/8"}, trustedPeer, proto)
		if strings.Contains(body, "evil.example") || strings.Contains(body, proto+"://") || !strings.Contains(body, ">http://example.com/rec/invoices/inv-1<") {
			t.Fatalf("forged proto %q accepted", proto)
		}
	}
}

func TestCopyLinkForwardedProtoTrust(t *testing.T) {
	x := newInvoiceUI(t)
	for _, tc := range []struct {
		name, remote, scheme string
		trusted              []string
	}{
		{"untrusted peer", "203.0.113.9:4444", "http", []string{"10.0.0.0/8"}},
		{"no proxies configured", trustedPeer, "http", nil},
		{"trusted proxy", trustedPeer, "https", []string{"10.0.0.0/8"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := copyLinkPage(t, x, tc.trusted, tc.remote, "https")
			if !strings.Contains(body, ">"+tc.scheme+"://example.com/rec/invoices/inv-1<") || !strings.Contains(body, ">"+tc.scheme+"://example.com/api/invoices/inv-1<") {
				t.Errorf("want %s origin", tc.scheme)
			}
		})
	}
}

func TestCopyLinkHonorsHostTrustedProxyOnCtx(t *testing.T) {
	x := newInvoiceUI(t)
	req := httptest.NewRequest(http.MethodGet, "/rec/invoices/inv-1", nil)
	req.RemoteAddr = trustedPeer
	req.Header.Set("X-Forwarded-Proto", "https")
	ctx := handler.SetUser(app.WithRequest(clientip.WithTrusted(context.Background(), clientip.ParseProxies([]string{"10.0.0.0/8"})), req), &testUser{id: "u1"})
	if body := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").RenderCtx(ctx)); !strings.Contains(body, ">https://example.com/rec/invoices/inv-1<") || !strings.Contains(body, ">https://example.com/api/invoices/inv-1<") {
		t.Error("host ctx proxy ignored")
	}
	reqWithApp := req.WithContext(clientip.WithTrusted(req.Context(), clientip.ParseProxies([]string{"10.0.0.0/8"})))
	otherCtx := handler.SetUser(app.WithRequest(clientip.WithTrusted(reqWithApp.Context(), clientip.ParseProxies([]string{"192.168.0.0/16"})), reqWithApp), &testUser{id: "u1"})
	if body := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").RenderCtx(otherCtx)); !strings.Contains(body, ">http://example.com/rec/invoices/inv-1<") || !strings.Contains(body, ">http://example.com/api/invoices/inv-1<") {
		t.Error("host override proxy ignored")
	}
}

func TestPostOnlyHandlersAnswer405WithAllowPost(t *testing.T) {
	x := newInvoiceUI(t)
	for name, h := range map[string]http.Handler{
		"save": x.ui.SaveHandler("invoices"), "saved-views": x.ui.SavedViewsHandler("invoices"),
		"restore": x.ui.RestoreHandler("invoices"), "purge": x.ui.PurgeHandler("invoices"),
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/invoices/inv-1/_save", nil))
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodPost {
			t.Errorf("%s: code=%d Allow=%q", name, rec.Code, rec.Header().Get("Allow"))
		}
	}
}

func assertJSONMediaType415(t *testing.T, rec *httptest.ResponseRecorder, surface string) {
	t.Helper()
	var body struct {
		Error  string `json:"error"`
		Reason string `json:"reason"`
	}
	if rec.Code != http.StatusUnsupportedMediaType || json.Unmarshal(rec.Body.Bytes(), &body) != nil ||
		body.Reason != "json_media_type" || body.Error != "unsupported media type: expected application/json or a +json type" {
		t.Fatalf("%s: 415 mismatch: %d %s", surface, rec.Code, rec.Body.String())
	}
}

func TestJSONSurfaces415NameTheJSONMediaType(t *testing.T) {
	x := newInvoiceUI(t)
	bulk := httptest.NewRequest(http.MethodPost, "/api/invoices/_bulk", strings.NewReader(`{}`)).WithContext(x.userCtx("/api/invoices/_bulk", "", "u1"))
	bulk.Header.Set("Content-Type", "text/plain")
	rec := httptest.NewRecorder()
	x.ui.BulkHandler("invoices").ServeHTTP(rec, bulk)
	assertJSONMediaType415(t, rec, "bulk")
	assertJSONMediaType415(t, pickPost(t, x, "customer_id", `{"q":""}`, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }), "picker")
	w := newOverrideWorld(t, nil)
	assertJSONMediaType415(t, postOverride(t, w, overrideCtx(overridePolicy(t, "invoices:read", "invoices:update", "invoices:override_state"), "boss"), "text/plain", ""), "override")
}

func TestBulkBodyReadFailureNamesTheUnreadableBody(t *testing.T) {
	x := newInvoiceUI(t)
	req := httptest.NewRequest(http.MethodPost, "/api/invoices/_bulk", iotest.ErrReader(errors.New("connection reset"))).WithContext(x.userCtx("/api/invoices/_bulk", "", "u1"))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	x.ui.BulkHandler("invoices").ServeHTTP(rec, req)
	var body struct {
		Error  string `json:"error"`
		Reason string `json:"reason"`
	}
	if rec.Code != http.StatusBadRequest || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body.Reason != "body_unreadable" || body.Error != "failed to read request body" {
		t.Fatalf("body_unreadable mismatch: %d %s", rec.Code, rec.Body.String())
	}
}

type cancelRefusedRunner struct {
	JobRunner
	cancel context.CancelFunc
}

func (r cancelRefusedRunner) Enqueue(context.Context, BulkJob) error {
	r.cancel()
	return errors.New("queue refused")
}

type cancelAwareBulkStore struct {
	BulkStore
	bounded []bool
	owners  []string
}

func (s *cancelAwareBulkStore) check(ctx context.Context) error {
	_, bounded := ctx.Deadline()
	s.bounded = append(s.bounded, bounded)
	s.owners = append(s.owners, access.UserID(ctx))
	return ctx.Err()
}
func (s *cancelAwareBulkStore) Claim(ctx context.Context, id, runner string, now, until time.Time) (bool, error) {
	if err := s.check(ctx); err != nil {
		return false, err
	}
	return s.BulkStore.Claim(ctx, id, runner, now, until)
}
func (s *cancelAwareBulkStore) Finish(ctx context.Context, id, runner, status string, at time.Time) error {
	if err := s.check(ctx); err != nil {
		return err
	}
	return s.BulkStore.Finish(ctx, id, runner, status, at)
}

type cancelAwareBulkHost struct {
	Host
	BulkHost
	store BulkStore
}

func (h cancelAwareBulkHost) BulkStore() BulkStore { return h.store }

func TestRefusedJobSurvivesDisconnect(t *testing.T) {
	fix := newRemindJob(t)
	ctx, cancel := context.WithCancel(bulkCtx("u1", nil))
	defer cancel()
	store := &cancelAwareBulkStore{BulkStore: fix.mb}
	fix.x.ui.host = cancelAwareBulkHost{fix.x.ui.host, fix.x.ui.bulkHost(), store}
	fix.x.ui.ext.Jobs = cancelRefusedRunner{fix.mb, cancel}
	if code, _ := postBulk(t, fix.x, ctx, map[string]any{"action": "run:remind", "scope": "every", "match": matchDigest(invoiceIDs(t, fix.x))}); code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", code)
	}
	fix.x.ui.ext.Jobs = fix.mb
	if count, err := fix.x.ui.ResumeBulkJobs(context.Background(), 0); err != nil || count != 0 {
		t.Fatalf("resumed = %d (%v)", count, err)
	}
	if len(store.bounded) != 2 || !store.bounded[0] || !store.bounded[1] || store.owners[0] != "u1" || store.owners[1] != "u1" {
		t.Fatalf("settlement = %v %v", store.bounded, store.owners)
	}
}

func TestCrossOwnerReadNeverGrantsWrite(t *testing.T) {
	installOwnerExtractor(t)
	var ran []string
	ext := Extensions{Entities: map[string]Extension{"invoices": {Actions: []Action{{
		Key: "charge", Bulk: true, Run: func(_ context.Context, ac ActionContext) error { ran = append(ran, ac.IDs...); return nil },
	}}}}}
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Fields = append(inv.Fields, schema.Field{Name: "owner_id", Type: schema.String, Hidden: true})
	inv.Scope = &entity.ScopeConfig{OwnerField: "owner_id", CrossOwnerRead: "invoices:read_all"}
	ents["invoices"] = inv
	rows := invoiceRows()
	rows["invoices"] = []map[string]any{{"id": "a1", "number": "A-1", "status": "draft", "owner_id": "u1"}, {"id": "b1", "number": "B-1", "status": "draft", "owner_id": "u2"}}
	x := newTestUIExt(t, ents, rows, ext, withAPI(map[string]string{"invoices": "/api/invoices"}), withAudit(fakeAudit{}))
	policy := access.NewRolePolicy()
	grant(t, policy, "auditor", "invoices:read_all", "invoices:override_state")
	ctx := bulkCtx("u1", policy, "auditor")

	if code, _ := postBulk(t, x, ctx, map[string]any{"action": "run:charge", "scope": "selected", "ids": []string{"a1", "b1"}}); code != http.StatusOK || slices.Contains(ran, "b1") || !slices.Contains(ran, "a1") {
		t.Fatalf("bulk ran on foreign b1: %d %v", code, ran)
	}
	ran = nil
	if code, _ := postBulk(t, x, ctx, map[string]any{"action": "run:charge", "scope": "record", "ids": "b1"}); code != http.StatusForbidden || len(ran) != 0 {
		t.Fatalf("record on foreign b1 = %d %v", code, ran)
	}
	own := string(x.ui.Record("invoices", "a1").Base("/rec/invoices").Delete().Override().RenderCtx(app.WithRequest(ctx, httptest.NewRequest(http.MethodGet, "/rec/invoices/a1", nil))))
	foreign := string(x.ui.Record("invoices", "b1").Base("/rec/invoices").Delete().Override().RenderCtx(app.WithRequest(ctx, httptest.NewRequest(http.MethodGet, "/rec/invoices/b1", nil))))
	if !strings.Contains(own, "<form") || !strings.Contains(own, "run:charge") || !strings.Contains(foreign, "B-1") {
		t.Fatal("own/foreign render missing expected controls")
	}
	for _, bad := range []string{"<form", "eui-invoices-save", "run:charge", "/_override", `data-cui-rpc-method="DELETE"`} {
		if strings.Contains(foreign, bad) {
			t.Fatalf("foreign record drew %q", bad)
		}
	}
}

func echoKind() Extensions {
	echo := func(c CellContext) render.HTML {
		return render.Text("[" + fieldtext.Cell(c.Value) + "|" + fieldtext.Cell((&meta{}).rowValue(c.Row, "token")) + "]")
	}
	return Extensions{Kinds: map[string]Kind{"echo": {Cell: echo, Detail: echo}}}
}

func TestKindDetailSeesHookedRow(t *testing.T) {
	ents := invoiceEntities()
	cfg := ents["invoices"]
	d := *cfg.Display
	d.Fields = map[string]entity.FieldDisplay{"memo": {Input: "echo", Locked: true}}
	cfg.Display = &d
	ents["invoices"] = cfg
	x := newTestUIExt(t, ents, invoiceRows(), echoKind(), withAPI(map[string]string{"invoices": "/api/invoices", "payments": "/api/payments", "customers": "/api/customers"}))
	maskToken(t, x)
	if body := renderRecord(t, x, "inv-1", nil); strings.Contains(body, "tok-secret") || !strings.Contains(body, "[first note|****]") {
		t.Fatal("Detail kind leaked raw row")
	}
}

func TestKindRelationRefusedBeforeCallback(t *testing.T) {
	posts := entity.EntityConfig{
		Fields:   fields(schema.Field{Name: "title", Type: schema.String}, schema.Field{Name: "author_id", Type: schema.Relation, To: "users"}),
		Exposure: &entity.ExposureConfig{Public: true}, Display: &entity.DisplayConfig{Fields: map[string]entity.FieldDisplay{"author_id": {Input: "echo", Locked: true}}},
	}
	x := newTestUIExt(t, map[string]entity.EntityConfig{"users": {Fields: fields(schema.Field{Name: "name", Type: schema.String})}, "posts": posts},
		map[string][]map[string]any{"users": {{"id": "usr-9q", "name": "Jane Author"}}, "posts": {{"id": "p1", "title": "Hello", "author_id": "usr-9q"}}},
		echoKind(), withAPI(map[string]string{"posts": "/api/posts", "users": "/api/users"}))
	list := listHTML(t, x.ui.List("posts"), x.ctx("/posts", ""))
	cards := listHTML(t, x.ui.List("posts").As("cards"), x.ctx("/posts", ""))
	rec := string(x.ui.Record("posts", "p1").RenderCtx(x.ctx("/posts/p1", "")))
	if !strings.Contains(list, "Hello") || strings.Contains(list+cards+rec, "usr-9q") {
		t.Fatal("SECURITY: kind received refused FK")
	}
}

func TestWriteControlsFollowWriteAccess(t *testing.T) {
	x, _, policy := guardedInvoices(t, entity.AccessControl{Create: "invoices:create", Update: "invoices:update", Delete: "invoices:delete"}, 0, Extensions{}, nil)
	grant(t, policy, "writer", "invoices:create", "invoices:update", "invoices:delete")
	policy.Register("viewer")
	draw := func(roles ...string) (string, string, string) {
		return listHTML(t, x.ui.List("invoices").Duplicate().Delete(), pageCtx("/invoices", policy, "u1", roles...)),
			string(x.ui.Record("invoices", "inv-1").Duplicate().Delete().RenderCtx(pageCtx("/invoices/inv-1", policy, "u1", roles...))),
			string(x.ui.Create("invoices").RenderCtx(pageCtx("/invoices/create", policy, "u1", roles...)))
	}
	checks := map[string]func(l, r, c string) bool{
		"New":           func(l, _, _ string) bool { return strings.Contains(l, "New Invoice") },
		"row Duplicate": func(l, _, _ string) bool { return strings.Contains(l, "duplicate=inv-1") },
		"row Delete":    func(l, _, _ string) bool { return strings.Contains(l, `data-cui-rpc-method="DELETE"`) },
		"Duplicate":     func(_, r, _ string) bool { return strings.Contains(r, "duplicate=inv-1") },
		"Delete":        func(_, r, _ string) bool { return strings.Contains(r, `data-cui-rpc-method="DELETE"`) },
		"move":          func(_, r, _ string) bool { return strings.Contains(r, "/transitions/send") },
		"edit form":     func(_, r, _ string) bool { return strings.Contains(r, "<form") },
		"create form":   func(_, _, c string) bool { return strings.Contains(c, "<form") },
	}
	l, r, c := draw()
	if !strings.Contains(c, AccessDeniedTitle.English()) {
		t.Error("denied create missing notice")
	}
	wl, wr, wc := draw("writer")
	for name, fn := range checks {
		if fn(l, r, c) {
			t.Errorf("unprivileged saw %s", name)
		}
		if !fn(wl, wr, wc) {
			t.Errorf("writer missed %s", name)
		}
	}
}

func checkTrashWriteBeforeGet(t *testing.T, op string) {
	t.Helper()
	x := deletedUI(t)
	if _, err := x.db.Exec(`INSERT INTO notes (id, name, status, deleted_at) VALUES ('n3', 'visible trash', 'open', CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	ch, _ := x.host.Crud(mustEntity(t, x, "notes"))
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeGet, func(_ context.Context, data any) error {
		data.(*hook.GetPayload).AddWhere("status = $1", "open")
		return nil
	})
	if postDeletedWrite(t, x, "/api/notes/n2/"+op, "/notes?view=deleted").Code != http.StatusNotFound {
		t.Error("hidden trash write not 404")
	}
	var count int
	if err := x.db.QueryRow(`SELECT COUNT(*) FROM notes WHERE id = 'n2' AND deleted_at IS NOT NULL`).Scan(&count); err != nil || count != 1 {
		t.Error("hidden row mutated")
	}
	if postDeletedWrite(t, x, "/api/notes/n3/"+op, "/notes?view=deleted").Code != http.StatusSeeOther {
		t.Error("visible trash write not 303")
	}
	if err := x.db.QueryRow(`SELECT COUNT(*) FROM notes WHERE id = 'n3' AND deleted_at IS NOT NULL`).Scan(&count); err != nil || count != 0 {
		t.Error("visible row still trashed")
	}
}

func TestTrashWritesHonorBeforeGet(t *testing.T) {
	t.Run("_restore", func(t *testing.T) { checkTrashWriteBeforeGet(t, "_restore") })
	t.Run("_purge", func(t *testing.T) { checkTrashWriteBeforeGet(t, "_purge") })
}
