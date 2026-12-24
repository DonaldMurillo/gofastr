package entityui

import (
	"errors"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

// RelatedAt with an empty base draws the related list with no record
// links, no row menu and no New: the entity has no screen to link to.
func TestRelatedAtEmptyBaseDrawsNoLinks(t *testing.T) {
	rows := invoiceRows()
	rows["payments"] = []map[string]any{{"id": "pay-1", "invoice_id": "inv-1", "amount": "40.00"}}
	x := newTestUI(t, invoiceEntities(), rows, withAPI(map[string]string{
		"invoices": "/api/invoices", "payments": "/api/payments", "customers": "/api/customers",
	}))
	body := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").RelatedAt("payments", "").
		RenderCtx(x.userCtx("/rec/invoices/inv-1", "?tab=related", "u1")))
	if !strings.Contains(body, `id="eui-related-payments"`) || !strings.Contains(body, "40.00") {
		t.Fatalf("the payments section or its row is missing:\n%s", body)
	}
	section := body[strings.Index(body, `id="eui-related-payments"`):]
	for _, bad := range []string{"/pay-1", "/create", "fui-menu", "fui-copy"} {
		if strings.Contains(section, bad) {
			t.Errorf("a no-link related list drew %q:\n%s", bad, section)
		}
	}
	// One data column (the pinned invoice_id drops out) and no actions column.
	if n := strings.Count(section, "<th "); n != 1 {
		t.Errorf("no-link related list has %d header cells, want 1:\n%s", n, section)
	}
}

// RelatedAt with a base hangs the list's links off it rather than the
// derived sibling path.
func TestRelatedAtBaseOverridesDerived(t *testing.T) {
	x := newInvoiceUI(t)
	body := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").RelatedAt("payments", "/money/payments").
		RenderCtx(x.userCtx("/rec/invoices/inv-1", "?tab=related", "u1")))
	if !strings.Contains(body, `href="/money/payments/create?prefill_invoice_id=inv-1"`) {
		t.Fatalf("New does not hang off the given base:\n%s", body)
	}
	if strings.Contains(body, "/rec/payments") {
		t.Fatalf("the derived base leaked past RelatedAt:\n%s", body)
	}
}

// TestRelatedNamesEachEntityOnce: naming an entity to Related and giving
// its base to RelatedAt drew its list twice, under one id, and counted its
// rows twice on the tab.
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
		body := string(build(x.ui.Record("invoices", "inv-1").Base("/rec/invoices")).
			RenderCtx(x.userCtx("/rec/invoices/inv-1", "?tab=related", "u1")))
		if n := strings.Count(body, `id="eui-related-payments"`); n != 1 {
			t.Errorf("%s: the payments list is drawn %d times, want once", name, n)
		}
		if !strings.Contains(body, "/money/payments/create") || strings.Contains(body, "/rec/payments") {
			t.Errorf("%s: the list does not hang off the base RelatedAt gave", name)
		}
	}
}

// The record keeps one <h1>: a related list is a section of the record,
// so its heading sits below the record's title.
func TestRelatedListsKeepOneH1(t *testing.T) {
	x := newInvoiceUI(t)
	body := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").Related("payments").
		RenderCtx(x.userCtx("/rec/invoices/inv-1", "?tab=related", "u1")))
	if n := strings.Count(body, "<h1"); n != 1 {
		t.Fatalf("record with a related list has %d <h1>, want 1:\n%s", n, body)
	}
}

func TestRelatedRefusedSectionsAreOmitted(t *testing.T) {
	for _, mode := range []string{"token", "read grant", "crud off"} {
		t.Run(mode, func(t *testing.T) {
			entities := invoiceEntities()
			payments := entities["payments"]
			switch mode {
			case "read grant":
				payments.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: "payments:read"}}
			case "crud off":
				off := false
				payments.Exposure = &entity.ExposureConfig{CRUD: &off}
			}
			entities["payments"] = payments
			rows := invoiceRows()
			rows["payments"] = []map[string]any{{"id": "pay-secret", "invoice_id": "inv-1", "amount": "913.27"}}
			fixture := newTestUI(t, entities, rows)
			ctx := fixture.userCtx("/rec/invoices/inv-1", "?tab=related", "u1")
			if mode == "token" {
				ctx = access.WithHeldScopes(ctx, []string{"invoices:read"})
			} else if mode == "read grant" {
				ctx = access.WithRoles(access.WithPolicy(ctx, access.NewRolePolicy()), []string{"reader"})
			}
			record := fixture.ui.Record("invoices", "inv-1").Base("/rec/invoices").Related("payments")
			body := string(record.RenderCtx(ctx))
			if !strings.Contains(body, "INV-1") {
				t.Fatal("parent record was not rendered")
			}
			for _, forbidden := range []string{"?tab=related", "eui-related-payments", "913.27", render.Escape(i18nui.EntitySlotFailed.English()), i18nui.EntitySlotFailedBody.English()} {
				if strings.Contains(body, forbidden) {
					t.Errorf("refused related list disclosed %q", forbidden)
				}
			}
			metadata, err := fixture.ui.meta("invoices")
			if err != nil {
				t.Fatal(err)
			}
			if count := record.relatedCount(ctx, metadata, "/rec/invoices"); count != "" {
				t.Errorf("refused related count = %q", count)
			}
		})
	}
}

func TestRelatedMixedAccessKeepsReadableSections(t *testing.T) {
	entities := invoiceEntities()
	adjustments := entities["payments"]
	adjustments.Table = "adjustments"
	entities["adjustments"] = adjustments
	rows := invoiceRows()
	rows["payments"] = []map[string]any{{"id": "pay-secret", "invoice_id": "inv-1", "amount": "913.27"}}
	rows["adjustments"] = []map[string]any{{"id": "adj-1", "invoice_id": "inv-1", "amount": "77.25"}}
	fixture := newTestUI(t, entities, rows)
	ctx := access.WithHeldScopes(fixture.userCtx("/rec/invoices/inv-1", "?tab=related", "u1"), []string{"invoices:read", "adjustments:read"})
	record := fixture.ui.Record("invoices", "inv-1").Base("/rec/invoices").Related("payments", "adjustments")
	body := string(record.RenderCtx(ctx))
	for _, required := range []string{"?tab=related", `id="eui-related-adjustments"`, "77.25"} {
		if !strings.Contains(body, required) {
			t.Errorf("readable related section lost %q", required)
		}
	}
	for _, forbidden := range []string{"eui-related-payments", "913.27", render.Escape(i18nui.EntitySlotFailed.English())} {
		if strings.Contains(body, forbidden) {
			t.Errorf("mixed related lists disclosed %q", forbidden)
		}
	}
	metadata, err := fixture.ui.meta("invoices")
	if err != nil {
		t.Fatal(err)
	}
	if count := record.relatedCount(ctx, metadata, "/rec/invoices"); count != "1" {
		t.Errorf("readable related count = %q, want 1", count)
	}
}

func TestRelatedResolutionFailuresRemainVisible(t *testing.T) {
	for _, name := range []string{"missing", "customers", "payments"} {
		t.Run(name, func(t *testing.T) {
			fixture := newInvoiceUI(t)
			if name == "payments" {
				fixture.ui.host = relatedMetadataFailureHost{Host: fixture.ui.host}
			}
			record := fixture.ui.Record("invoices", "inv-1").Base("/rec/invoices").Related(name)
			ctx := fixture.userCtx("/rec/invoices/inv-1", "?tab=related", "u1")
			metadata, err := fixture.ui.meta("invoices")
			if err != nil {
				t.Fatal(err)
			}
			tabbed, active, err := record.tabbedBody(ctx, metadata, nil, nil, nil, "/rec/invoices")
			if err != nil || active != "related" || !strings.Contains(string(tabbed), "?tab=related") {
				t.Fatalf("resolution failure hid the Related tab: active=%q, error=%v", active, err)
			}
			for _, body := range []string{string(record.RenderCtx(ctx)), string(tabbed)} {
				for _, required := range []string{render.Escape(i18nui.EntitySlotFailed.English()), i18nui.EntitySlotFailedBody.English()} {
					if !strings.Contains(body, required) {
						t.Errorf("resolution failure lost %q", required)
					}
				}
			}
		})
	}
}

// A customer has many invoices and names one of them as its latest, so the
// customers of an invoice are the ones whose latest_id it is. The has_many
// declared first keeps its column on the invoice, where no customer has it.
func TestRelatedPinsTheBelongsToKey(t *testing.T) {
	entities := invoiceEntities()
	customers := entities["customers"]
	customers.Fields = append(customers.Fields, schema.Field{Name: "latest_id", Type: schema.Relation, To: "invoices"})
	customers.Relations = []entity.Relation{entity.HasMany("invoices", "invoices", "customer_id")}
	entities["customers"] = customers
	fixture := newTestUI(t, entities, nil)
	insertRow(t, fixture.db, "customers", map[string]any{"id": "cus-1", "name": "Acme"})
	insertRow(t, fixture.db, "customers", map[string]any{"id": "cus-2", "name": "Globex"})
	insertRow(t, fixture.db, "invoices", map[string]any{"id": "inv-1", "number": "INV-1", "status": "draft", "customer_id": "cus-1"})
	if _, err := fixture.db.Exec("UPDATE customers SET latest_id = 'inv-1' WHERE id = 'cus-1'"); err != nil {
		t.Fatal(err)
	}
	body := relatedTab(fixture, "invoices", "inv-1", "customers")
	_, section, ok := strings.Cut(body, `id="eui-related-customers"`)
	if !ok || !strings.Contains(section, "Acme") {
		t.Fatalf("the related customers are missing:\n%s", body)
	}
	if strings.Contains(section, "Globex") {
		t.Errorf("a customer that does not name the invoice is listed:\n%s", section)
	}
}

// An entity that points at the record twice, first through a column no list
// can filter on, is listed by the other one, and its New prefills that one.
func TestRelatedPinsTheKeyAListCanFilterOn(t *testing.T) {
	entities := invoiceEntities()
	payments := entities["payments"]
	payments.Fields[0].NoQuery = true
	payments.Fields = append(payments.Fields, schema.Field{Name: "refund_invoice_id", Type: schema.Relation, To: "invoices"})
	entities["payments"] = payments
	rows := invoiceRows()
	rows["payments"] = []map[string]any{
		{"id": "pay-1", "invoice_id": "inv-1", "amount": "913.27"},
		{"id": "pay-2", "refund_invoice_id": "inv-1", "amount": "77.25"},
	}
	x := newTestUI(t, entities, rows, withAPI(map[string]string{"payments": "/api/payments"}))
	_, section, ok := strings.Cut(relatedTab(x, "invoices", "inv-1", "payments"), `id="eui-related-payments"`)
	if !ok || !strings.Contains(section, "77.25") || strings.Contains(section, "913.27") {
		t.Errorf("the payments that refund the invoice are not the ones listed:\n%s", section)
	}
	if !strings.Contains(section, "?prefill_refund_invoice_id=inv-1") {
		t.Errorf("New does not prefill the key the list is pinned by:\n%s", section)
	}
}

func relatedTab(x *testUI, name, id, related string) string {
	return string(x.ui.Record(name, id).Base("/rec/" + name).Related(related).
		RenderCtx(x.userCtx("/rec/"+name+"/"+id, "?tab=related", "u1")))
}

// A has_many alone leaves the related entity no column to list by: its
// section fails and the record still shows.
func TestRelatedThroughHasManyFailsOnlyItsSection(t *testing.T) {
	entities := invoiceEntities()
	customers := entities["customers"]
	customers.Relations = []entity.Relation{entity.HasMany("invoices", "invoices", "customer_id")}
	entities["customers"] = customers
	body := relatedTab(newTestUI(t, entities, invoiceRows()), "invoices", "inv-1", "customers")
	if !strings.Contains(body, "INV-1") || !strings.Contains(body, i18nui.EntitySlotFailedBody.English()) {
		t.Errorf("want the record with a failed related section:\n%s", body)
	}
}

// A has_many from an entity to itself names a column of its own table.
func TestRelatedChildrenThroughSelfHasMany(t *testing.T) {
	x := newTestUI(t, map[string]entity.EntityConfig{"folders": entity.EntityConfig{
		Table:     "folders",
		Fields:    []schema.Field{{Name: "name", Type: schema.String}, {Name: "parent", Type: schema.String}},
		Relations: []entity.Relation{entity.HasMany("children", "folders", "parent")},
	}.WithTimestamps(false)}, map[string][]map[string]any{
		"folders": {{"id": "f1", "name": "Top"}, {"id": "f2", "name": "Inner", "parent": "f1"}, {"id": "f3", "name": "Elsewhere"}},
	})
	_, section, ok := strings.Cut(relatedTab(x, "folders", "f1", "folders"), `id="eui-related-folders"`)
	if !ok || !strings.Contains(section, "Inner") || strings.Contains(section, "Elsewhere") {
		t.Errorf("a folder does not list its children:\n%s", section)
	}
}

type relatedMetadataFailureHost struct{ Host }

func (host relatedMetadataFailureHost) Crud(ent *entity.Entity) (*crud.CrudHandler, error) {
	if ent.GetName() == "payments" {
		return nil, errors.New("related metadata unavailable")
	}
	return host.Host.Crud(ent)
}
