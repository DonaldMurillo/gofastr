package openapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

// Property: an entity the caller cannot read stays out of their view of
// the document entirely, its name included (EntityOpenAPIFor's
// RequestView contract). A readable entity's relation field named it
// anyway: core/openapi stamps x-relation with the target's name, and the
// include read view described "the related <target> record".
// Surfaces: typeRelationKey's x-relation, readSchema's descriptions.
func TestRequestViewDoesNotNameUnreadableRelationTargets(t *testing.T) {
	ledger := entity.Define("ledger_entries", entity.EntityConfig{
		Table:    "ledger_entries",
		Exposure: &entity.ExposureConfig{Public: true},
		Fields:   []schema.Field{{Name: "amount", Type: schema.Int}},
	})
	notes := entity.Define("notes", entity.EntityConfig{
		Table:    "notes",
		Exposure: &entity.ExposureConfig{Public: true},
		Fields: []schema.Field{
			{Name: "body", Type: schema.String},
			{Name: "entry_id", Type: schema.Relation, To: "ledger_entries"},
		},
		Relations: []entity.Relation{entity.HasMany("audits", "ledger_entries", "note_id")},
	})
	s := EntityOpenAPI(reg(ledger, notes), "Test", "1.0.0", nil)
	req := httptest.NewRequest("GET", "/openapi.json", nil)
	scoped := req.WithContext(access.WithHeldScopes(req.Context(), []string{"notes:read"}))
	raw, err := json.Marshal(s.RequestView(scoped).Build())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"entryId"`) {
		t.Fatalf("the fixture's readable entity is missing from the view: %s", raw)
	}
	if strings.Contains(string(raw), "ledger_entries") {
		t.Errorf("a notes:read token's view names the unreadable ledger_entries entity: %s", raw)
	}

	// The full document still says where the relation points.
	full, _ := json.Marshal(s.Build())
	if !strings.Contains(string(full), `"x-relation":"ledger_entries"`) {
		t.Errorf("the unfiltered document lost the relation's target: %s", full)
	}
}

// Property: when RequestView hides an unreadable target entity (by RBAC or
// held token scopes), relations targeting it are omitted from the readable
// entity's ?include= parameter descriptions and readSchema properties.
func TestRequestViewHidesUnreadableRelations(t *testing.T) {
	ledger := entity.Define("ledger_entries", entity.EntityConfig{
		Table:    "ledger_entries",
		Exposure: &entity.ExposureConfig{Access: entity.AccessControl{Read: "admin:read"}},
		Fields:   []schema.Field{{Name: "amount", Type: schema.Int}},
	}.WithTimestamps(false))
	tags := entity.Define("tags", entity.EntityConfig{
		Table:    "tags",
		Exposure: &entity.ExposureConfig{Public: true},
		Fields:   []schema.Field{{Name: "label", Type: schema.String}},
	}.WithTimestamps(false))
	notes := entity.Define("notes", entity.EntityConfig{
		Table:    "notes",
		Exposure: &entity.ExposureConfig{Public: true},
		Fields: []schema.Field{
			{Name: "body", Type: schema.String},
			{Name: "entry_id", Type: schema.Relation, To: "ledger_entries"},
		},
		Relations: []entity.Relation{
			entity.HasMany("ledger_entries", "ledger_entries", "note_id"),
			entity.HasMany("tags", "tags", "note_id"),
		},
	}.WithTimestamps(false))

	s := EntityOpenAPI(reg(ledger, tags, notes), "Test", "1.0.0", nil)

	rbacReq := httptest.NewRequest(http.MethodGet, "/openapi.json", nil)
	rbacCtx := access.WithRoles(access.WithPolicy(handler.SetUser(rbacReq.Context(), "u1"), access.NewRolePolicy()), []string{"member"})
	rbacReq = rbacReq.WithContext(rbacCtx)

	scopeReq := httptest.NewRequest(http.MethodGet, "/openapi.json", nil)
	scopeReq = scopeReq.WithContext(access.WithHeldScopes(scopeReq.Context(), []string{"notes:read", "tags:read"}))

	for _, tc := range []struct {
		name string
		req  *http.Request
	}{
		{"rbac-denied", rbacReq},
		{"scope-denied", scopeReq},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertUnreadableRelationHidden(t, tc.name, s.RequestView(tc.req).Build())
		})
	}

	fullRaw, _ := json.Marshal(s.Build())
	if !strings.Contains(string(fullRaw), "ledger_entries") {
		t.Errorf("unfiltered spec dropped ledger_entries")
	}
}

func assertUnreadableRelationHidden(t *testing.T, label string, doc map[string]any) {
	t.Helper()
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	if strings.Contains(body, "ledger_entries") || strings.Contains(body, "ledgerEntries") {
		t.Errorf("SECURITY: [openapi-rel-view] %s view leaked unreadable relation/target ledger_entries: %s", label, body)
	}
	paths := getMap(t, doc, "paths")
	for _, p := range []string{"/notes", "/notes/{id}"} {
		op := getMap(t, getMap(t, paths, p), "get")
		inc := findParam(op["parameters"], "include")
		desc, _ := inc["description"].(string)
		if !strings.Contains(desc, "tags") {
			t.Errorf("%s %s include desc dropped readable relation tags: %s", label, p, desc)
		}
		if strings.Contains(desc, "entry_id") || strings.Contains(desc, "ledger_entries") {
			t.Errorf("SECURITY: [openapi-rel-view] %s %s include desc advertised unreadable relation: %s", label, p, desc)
		}
	}
	noteSchema := getMap(t, getMap(t, getMap(t, doc, "components"), "schemas"), "notes")
	props := getMap(t, noteSchema, "properties")
	if _, ok := props["entryId"]; !ok {
		t.Errorf("%s dropped readable entity's own column entryId", label)
	}
	if _, ok := props["tags"]; !ok {
		t.Errorf("%s dropped readable relation tags from schema", label)
	}
}
