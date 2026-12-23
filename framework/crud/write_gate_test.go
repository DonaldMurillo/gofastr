package crud

import (
	"context"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func writeGateHandler(t *testing.T, cfg entity.EntityConfig) *CrudHandler {
	t.Helper()
	db := sqltest.OpenMemory(t)
	ent := entity.Define("projects", cfg.WithTimestamps(false))
	ent.SetDB(db)
	return NewCrudHandler(ent, db)
}

type writeGateOwnerKey struct{}

// The update and delete gates ask the Decider about the record, the way
// PUT and DELETE /projects/{id} do, and each asks its own permission.
func TestWriteGatesAskDeciderPerRecord(t *testing.T) {
	ch := writeGateHandler(t, entity.EntityConfig{
		Fields: []schema.Field{{Name: "name", Type: schema.String}},
		Exposure: &entity.ExposureConfig{Access: entity.AccessControl{
			Read: "projects:read", Update: "projects:update", Delete: "projects:delete",
		}},
	})
	policy := access.NewRolePolicy()
	if err := policy.Grant("member", "projects:read", "projects:update", "projects:delete"); err != nil {
		t.Fatal(err)
	}
	if err := policy.Grant("editor", "projects:read", "projects:update"); err != nil {
		t.Fatal(err)
	}
	deny := func(_ context.Context, _ []string, _ access.Permission, ref access.Ref) access.Decision {
		if ref.ID == "denied" {
			return access.DecisionDeny
		}
		return access.DecisionAbstain
	}
	member := access.WithDecider(access.WithRoles(access.WithPolicy(context.Background(), policy), []string{"member"}), deny)
	if !ch.CanUpdateRecordScoped(member, "ok") || !ch.CanDeleteRecordScoped(member, "ok") {
		t.Fatal("member refused a record the decider abstains on")
	}
	if ch.CanUpdateRecordScoped(member, "denied") {
		t.Error("update allowed on a record the decider denies")
	}
	if ch.CanDeleteRecordScoped(member, "denied") {
		t.Error("delete allowed on a record the decider denies")
	}
	editor := access.WithRoles(access.WithPolicy(context.Background(), policy), []string{"editor"})
	if !ch.CanUpdateRecordScoped(editor, "ok") {
		t.Error("editor refused an update it holds")
	}
	if ch.CanDeleteRecordScoped(editor, "ok") {
		t.Error("editor allowed a delete it does not hold")
	}
}

// The create gate asks the create permission and the Decider about the
// collection, the way POST /projects does.
func TestCreateGateAsksCreate(t *testing.T) {
	ch := writeGateHandler(t, entity.EntityConfig{
		Fields:   []schema.Field{{Name: "name", Type: schema.String}},
		Exposure: &entity.ExposureConfig{Access: entity.AccessControl{Create: "projects:create", Update: "projects:update"}},
	})
	policy := access.NewRolePolicy()
	if err := policy.Grant("maker", "projects:create"); err != nil {
		t.Fatal(err)
	}
	if err := policy.Grant("editor", "projects:update"); err != nil {
		t.Fatal(err)
	}
	maker := access.WithRoles(access.WithPolicy(context.Background(), policy), []string{"maker"})
	if !ch.CanCreateScoped(maker) {
		t.Fatal("maker refused a create it holds")
	}
	if ch.CanCreateScoped(access.WithRoles(access.WithPolicy(context.Background(), policy), []string{"editor"})) {
		t.Error("editor allowed a create it does not hold")
	}
	deny := func(context.Context, []string, access.Permission, access.Ref) access.Decision {
		return access.DecisionDeny
	}
	if ch.CanCreateScoped(access.WithDecider(maker, deny)) {
		t.Error("create allowed under a denying decider")
	}
}

// Owner, tenant and the default session posture refuse the same way the
// routes' requireScope does.
func TestWriteGatesRequireScope(t *testing.T) {
	owned := writeGateHandler(t, entity.EntityConfig{
		Fields: []schema.Field{{Name: "name", Type: schema.String}, {Name: "owner_id", Type: schema.String}},
		Scope:  &entity.ScopeConfig{OwnerField: "owner_id"},
	})
	if owned.CanUpdateRecordScoped(context.Background(), "x") || owned.CanDeleteRecordScoped(context.Background(), "x") {
		t.Error("an owner-scoped entity allowed a write with no owner on ctx")
	}
	prev := owner.GetExtractor()
	owner.SetExtractor(func(ctx context.Context) (any, bool) {
		v, ok := ctx.Value(writeGateOwnerKey{}).(string)
		return v, ok
	})
	t.Cleanup(func() { owner.SetExtractor(prev) })
	if !owned.CanDeleteRecordScoped(context.WithValue(context.Background(), writeGateOwnerKey{}, "u1"), "x") {
		t.Error("an owner-scoped entity refused a write with an owner on ctx")
	}

	tenanted := writeGateHandler(t, entity.EntityConfig{
		Fields:   []schema.Field{{Name: "name", Type: schema.String}},
		Scope:    &entity.ScopeConfig{MultiTenant: true},
		Exposure: &entity.ExposureConfig{Public: true},
	})
	if tenanted.CanUpdateRecordScoped(context.Background(), "x") {
		t.Error("a multi-tenant entity allowed a write with no tenant on ctx")
	}
	if !tenanted.CanUpdateRecordScoped(tenant.SetTenantID(context.Background(), "t1"), "x") {
		t.Error("a multi-tenant entity refused a write with a tenant on ctx")
	}

	plain := writeGateHandler(t, entity.EntityConfig{Fields: []schema.Field{{Name: "name", Type: schema.String}}})
	if plain.CanUpdateRecordScoped(context.Background(), "x") {
		t.Error("a default-posture entity allowed an anonymous write")
	}
}

// UpdateTarget finds the rows UpdateOne would write, and only those, as they
// are stored.
func TestUpdateTargetIsTheRowAnUpdateWrites(t *testing.T) {
	ch := writeGateHandler(t, entity.EntityConfig{
		Scope: &entity.ScopeConfig{OwnerField: "user_id", CrossOwnerRead: "projects:all", MultiTenant: true, SoftDelete: true},
		Fields: []schema.Field{{Name: "user_id", Type: schema.String}, {Name: "tenant_id", Type: schema.String},
			{Name: "name", Type: schema.String}, {Name: "deleted_at", Type: schema.Timestamp}},
		Exposure: &entity.ExposureConfig{ReadScope: &entity.ReadScopeConfig{Unrestricted: "projects:hidden", Filter: []entity.RowPredicate{{Field: "name", Value: "shown"}}}},
	})
	for _, q := range []string{
		`CREATE TABLE projects (id TEXT PRIMARY KEY, user_id TEXT, tenant_id TEXT, name TEXT, deleted_at TEXT)`,
		`INSERT INTO projects VALUES ('shown', 'ana', 'acme', 'shown', NULL), ('hidden', 'ana', 'acme', 'hidden', NULL), ('ben', 'ben', 'acme', 'shown', NULL),
			('globex', 'ana', 'globex', 'shown', NULL), ('deleted', 'ana', 'acme', 'shown', '2026-01-01T00:00:00Z')`,
	} {
		if _, err := ch.DB.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	policy := access.NewRolePolicy()
	if err := policy.Grant("reader", "projects:all"); err != nil {
		t.Fatal(err)
	}
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterGet, func(_ context.Context, data any) error {
		data.(*hook.GetPayload).Result["name"] = "of a hook"
		return nil
	})
	prev := owner.GetExtractor()
	owner.SetExtractor(func(ctx context.Context) (any, bool) {
		v, ok := ctx.Value(writeGateOwnerKey{}).(string)
		return v, ok
	})
	t.Cleanup(func() { owner.SetExtractor(prev) })
	owned := context.WithValue(access.WithRoles(access.WithPolicy(t.Context(), policy), []string{"reader"}), writeGateOwnerKey{}, "ana")
	ctx := WithReadHooks(tenant.SetTenantID(owned, "acme"))
	for id, name := range map[string]string{"shown": "shown", "hidden": "hidden", "ben": "", "globex": "", "deleted": "", "none": ""} {
		row, err := ch.UpdateTarget(ctx, id)
		_, updateErr := ch.UpdateOne(ctx, id, map[string]any{"name": name})
		if IsNotFound(err) != IsNotFound(updateErr) || (err == nil) != (name != "") {
			t.Errorf("%s: %v, and UpdateOne says %v", id, err, updateErr)
		}
		if err == nil && row["name"] != name {
			t.Errorf("%s has the name %v, want %q", id, row["name"], name)
		}
	}
	for what, ctx := range map[string]context.Context{"no owner": tenant.SetTenantID(t.Context(), "acme"), "no tenant": owned} {
		if _, err := ch.UpdateTarget(ctx, "shown"); err == nil || IsNotFound(err) {
			t.Errorf("%s: %v, want a refusal", what, err)
		}
	}
}
