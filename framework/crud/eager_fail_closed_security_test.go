package crud

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func TestEagerScopeFiltersFailClosedNeverBindEmptyString(t *testing.T) {
	tenantEnt := gateEntity(t, "items", entity.EntityConfig{
		Scope: &entity.ScopeConfig{MultiTenant: true},
	})
	ownerEnt := gateEntity(t, "notes", entity.EntityConfig{
		Scope: &entity.ScopeConfig{OwnerField: "owner_id"},
	})

	for _, tc := range []struct {
		name string
		ent  *entity.Entity
	}{
		{"empty-tenant", tenantEnt},
		{"missing-owner", ownerEnt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			preds := eagerScopeFilters(context.Background(), tc.ent)
			if len(preds) != 1 {
				t.Fatalf("got %d predicates, want 1", len(preds))
			}
			fc, fargs := filterClause(preds, 1)
			if len(fargs) != 0 || !strings.Contains(fc, "IS NULL AND 1 = 0") {
				t.Fatalf("filterClause = (%q, %#v), want IS NULL AND 1 = 0 with no bound empty string", fc, fargs)
			}
			rc, rargs := renderReadScope(preds, "sub", 1)
			if len(rargs) != 0 || !strings.Contains(rc, "IS NULL AND 1 = 0") {
				t.Fatalf("renderReadScope = (%q, %#v), want IS NULL AND 1 = 0 with no bound empty string", rc, rargs)
			}
		})
	}
}

func TestEagerLoadDoesNotMatchEmptyTenantOrOwnerRows(t *testing.T) {
	db := sqltest.OpenMemory(t)
	if _, err := db.Exec(`
		CREATE TABLE parents (id TEXT PRIMARY KEY, name TEXT);
		CREATE TABLE children (id TEXT PRIMARY KEY, parent_id TEXT, tenant_id TEXT, owner_id TEXT, title TEXT);
		INSERT INTO parents (id, name) VALUES ('p1', 'Parent');
		INSERT INTO children (id, parent_id, tenant_id, owner_id, title) VALUES ('c1', 'p1', '', '', 'Leaked');
	`); err != nil {
		t.Fatal(err)
	}

	childEnt := entity.Define("children", entity.EntityConfig{
		Table: "children",
		Scope: &entity.ScopeConfig{MultiTenant: true, OwnerField: "owner_id"},
		Fields: []schema.Field{
			{Name: "id", Type: schema.String},
			{Name: "parent_id", Type: schema.String},
			{Name: "tenant_id", Type: schema.String},
			{Name: "owner_id", Type: schema.String},
			{Name: "title", Type: schema.String},
		},
	}.WithTimestamps(false))
	rel := entity.Relation{
		Name:       "children",
		Type:       entity.RelHasMany,
		Entity:     "children",
		ForeignKey: []string{"parent_id"},
	}
	parentEnt := entity.Define("parents", entity.EntityConfig{
		Table: "parents",
		Fields: []schema.Field{
			{Name: "id", Type: schema.String},
			{Name: "name", Type: schema.String},
		},
		Relations: []entity.Relation{rel},
	}.WithTimestamps(false))

	reg := &stubRegistry{byName: map[string]*entity.Entity{"parents": parentEnt, "children": childEnt}}
	loaded, err := EagerLoad(context.Background(), db, parentEnt, []entity.Relation{rel}, []string{"p1"}, reg)
	if err != nil {
		t.Fatalf("EagerLoad: %v", err)
	}
	kids, _ := loaded["p1"]["children"].([]map[string]any)
	if len(kids) != 0 {
		t.Fatalf("empty tenant/owner context matched %d empty-string child row(s): %#v", len(kids), kids)
	}

	sqlStr, args := scopedTargetQuery(context.Background(), childEnt, "children", "id", []string{"id = $1"}, []any{"c1"}, reg)
	var gotID string
	if err := db.QueryRow(sqlStr, args...).Scan(&gotID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("scopedTargetQuery = (id=%q, err=%v), want sql.ErrNoRows", gotID, err)
	}
}
