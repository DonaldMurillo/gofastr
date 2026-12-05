package access

import (
	"context"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func TestRevokeSurvivesReload(t *testing.T) {
	ctx := context.Background()
	db := sqltest.OpenMemory(t)

	policy := NewRolePolicy()
	store := NewGrantStore(db, policy)
	if err := store.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	if err := policy.Grant("admin", Permission("users:delete"), Permission("users:read")); err != nil {
		t.Fatalf("policy.Grant: %v", err)
	}
	if err := store.LoadInto(ctx, policy); err != nil {
		t.Fatalf("LoadInto: %v", err)
	}

	if err := store.Revoke(ctx, "admin", Permission("users:delete")); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	// A peer refresh must not restore a code-seeded grant revoked locally.
	if err := store.reloadRole(ctx, "admin"); err != nil {
		t.Fatalf("reloadRole after revoke: %v", err)
	}
	if hasPerm(policy.PermissionsOf("admin"), "users:delete") {
		t.Fatalf("revoked grant restored after reload: %v", policy.PermissionsOf("admin"))
	}
	if !hasPerm(policy.PermissionsOf("admin"), "users:read") {
		t.Fatalf("unrevoked baseline grant lost after reload: %v", policy.PermissionsOf("admin"))
	}

	if err := store.Grant(ctx, "admin", Permission("users:delete")); err != nil {
		t.Fatalf("regrant: %v", err)
	}
	if err := store.reloadRole(ctx, "admin"); err != nil {
		t.Fatalf("reloadRole after regrant: %v", err)
	}
	if !hasPerm(policy.PermissionsOf("admin"), "users:delete") {
		t.Fatalf("regranted permission lost after reload: %v", policy.PermissionsOf("admin"))
	}
}

func hasPerm(perms []Permission, want string) bool {
	for _, p := range perms {
		if string(p) == want {
			return true
		}
	}
	return false
}
