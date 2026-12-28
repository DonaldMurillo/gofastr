package access_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"

	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func newGrantDB(t *testing.T) *sql.DB {
	t.Helper()
	return sqltest.OpenMemory(t)
}

func newEnsuredStore(t *testing.T, db *sql.DB, policy *access.RolePolicy, opts ...access.GrantStoreOption) *access.GrantStore {
	t.Helper()
	s := access.NewGrantStore(db, policy, opts...)
	if err := s.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	return s
}

func attachFanout(t *testing.T, f fanout.Fanout, stores ...*access.GrantStore) {
	t.Helper()
	for _, s := range stores {
		stop, err := s.SetFanout(f)
		if err != nil {
			t.Fatalf("SetFanout: %v", err)
		}
		t.Cleanup(stop)
	}
}

func grantRows(t *testing.T, db *sql.DB, role string) []string {
	t.Helper()
	rows, err := db.Query(`SELECT permission FROM access_grants WHERE role = $1 ORDER BY permission`, role)
	if err != nil {
		t.Fatalf("query grants: %v", err)
	}
	defer rows.Close()
	var permissions []string
	for rows.Next() {
		var permission string
		if err := rows.Scan(&permission); err != nil {
			t.Fatalf("scan grant: %v", err)
		}
		permissions = append(permissions, permission)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate grants: %v", err)
	}
	return permissions
}

func pollUntil(timeout time.Duration, fn func() bool) bool {
	deadline := time.Now().Add(timeout)
	for {
		if fn() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestGrantStore_EnsureSchemaIdempotent(t *testing.T) {
	store := newEnsuredStore(t, newGrantDB(t), access.NewRolePolicy())
	if err := store.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("second EnsureSchema: %v", err)
	}
}

func TestGrantStore_LoadIntoHydratesPolicy(t *testing.T) {
	db, ctx := newGrantDB(t), context.Background()
	store := newEnsuredStore(t, db, access.NewRolePolicy())
	if err := store.Grant(ctx, "admin", "posts:read", "posts:write"); err != nil {
		t.Fatal(err)
	}
	if err := store.Grant(ctx, "editor", "posts:read"); err != nil {
		t.Fatal(err)
	}
	fresh := access.NewRolePolicy()
	if err := access.NewGrantStore(db, fresh).LoadInto(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	if roles := fresh.Roles(); len(roles) != 2 || roles[0] != "admin" || roles[1] != "editor" || len(fresh.PermissionsOf("admin")) != 2 {
		t.Fatalf("roles=%v admin=%v", roles, fresh.PermissionsOf("admin"))
	}
}

func TestGrantStore_GrantUpdatesLivePolicy(t *testing.T) {
	policy := access.NewRolePolicy()
	store := newEnsuredStore(t, newGrantDB(t), policy)
	c := ctxFor(policy, "editor")
	if access.Can(c, "posts:read") {
		t.Fatal("expected Can=false before grant")
	}
	if err := store.Grant(context.Background(), "editor", "posts:read"); err != nil || !access.Can(c, "posts:read") {
		t.Fatalf("Grant err=%v Can=%v", err, access.Can(c, "posts:read"))
	}
}

func TestGrantStore_RevokeRemovesFromBoth(t *testing.T) {
	db, ctx := newGrantDB(t), context.Background()
	policy := access.NewRolePolicy()
	policy.Grant("editor", "posts:read", "posts:write")
	store := newEnsuredStore(t, db, policy)
	if err := store.Grant(ctx, "editor", "posts:read", "posts:write"); err != nil {
		t.Fatal(err)
	}
	c := ctxFor(policy, "editor")
	if !access.Can(c, "posts:write") {
		t.Fatal("expected Can=true before revoke")
	}
	if err := store.Revoke(ctx, "editor", "posts:write"); err != nil {
		t.Fatal(err)
	}
	if access.Can(c, "posts:write") || !access.Can(c, "posts:read") {
		t.Fatal("live policy after revoke mismatch")
	}
	fresh := access.NewRolePolicy()
	if err := access.NewGrantStore(db, fresh).LoadInto(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	if perms := fresh.PermissionsOf("editor"); len(perms) != 1 || perms[0] != "posts:read" {
		t.Fatalf("DB perms = %v, want [posts:read]", perms)
	}
}

func TestGrantStore_GrantIdempotent(t *testing.T) {
	ctx := context.Background()
	policy := access.NewRolePolicy()
	store := newEnsuredStore(t, newGrantDB(t), policy)
	if err := store.Grant(ctx, "admin", "posts:read"); err != nil {
		t.Fatal(err)
	}
	if err := store.Grant(ctx, "admin", "posts:read"); err != nil {
		t.Fatal(err)
	}
	if perms := policy.PermissionsOf("admin"); len(perms) != 1 {
		t.Fatalf("perms = %v, want 1", perms)
	}
}

func TestGrantStore_SQLInjectionLiteral(t *testing.T) {
	db, ctx := newGrantDB(t), context.Background()
	policy := access.NewRolePolicy()
	store := newEnsuredStore(t, db, policy)
	evil := "x'; DROP TABLE access_grants; --"
	if err := store.Grant(ctx, evil, "perm:test"); err != nil {
		t.Fatal(err)
	}
	if perms := policy.PermissionsOf(evil); len(perms) != 1 || perms[0] != "perm:test" {
		t.Fatalf("evil role perms = %v", perms)
	}
	fresh := access.NewRolePolicy()
	if err := access.NewGrantStore(db, fresh).LoadInto(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	if perms := fresh.PermissionsOf(evil); len(perms) != 1 || perms[0] != "perm:test" {
		t.Fatalf("DB round-trip perms = %v", perms)
	}
	var n int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM access_grants").Scan(&n); err != nil || n < 1 {
		t.Fatalf("table query n=%d err=%v", n, err)
	}
}

func TestRolePolicy_RolesSorted(t *testing.T) {
	rp := access.NewRolePolicy()
	rp.Grant("zebra", "a:read")
	rp.Grant("alpha", "a:read")
	rp.Grant("monkey", "a:read")
	if roles := rp.Roles(); len(roles) != 3 || roles[0] != "alpha" || roles[1] != "monkey" || roles[2] != "zebra" {
		t.Fatalf("roles = %v", roles)
	}
}

func TestRolePolicy_PermissionsOfReturnsCopy(t *testing.T) {
	rp := access.NewRolePolicy()
	rp.Grant("admin", "a:read", "a:write")
	perms := rp.PermissionsOf("admin")
	if len(perms) != 2 {
		t.Fatalf("perms = %v", perms)
	}
	perms[0] = "tampered"
	if again := rp.PermissionsOf("admin"); again[0] != "a:read" {
		t.Fatalf("policy mutated via slice: %v", again)
	}
}

func TestRolePolicy_RolesEmptyWhenNoGrants(t *testing.T) {
	if roles := access.NewRolePolicy().Roles(); len(roles) != 0 {
		t.Fatalf("expected empty roles, got %v", roles)
	}
}

func TestStoreGrantExpandsWildcard(t *testing.T) {
	db, ctx := newGrantDB(t), context.Background()
	policy := access.NewRolePolicy()
	policy.Register("teams:write", "posts:read", "teams:read")
	store := newEnsuredStore(t, db, policy)
	if err := store.Grant(ctx, "editor", "teams:*"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(grantRows(t, db, "editor"), ","); got != "teams:read,teams:write" {
		t.Fatalf("persisted grants = %q", got)
	}
	if got := policy.PermissionsOf("editor"); len(got) != 2 || got[0] != "teams:read" || got[1] != "teams:write" {
		t.Fatalf("policy grants = %v", got)
	}
}

func TestStoreLoadExpandsWildcard(t *testing.T) {
	db, ctx := newGrantDB(t), context.Background()
	newEnsuredStore(t, db, access.NewRolePolicy())
	if _, err := db.ExecContext(ctx, `INSERT INTO access_grants (role, permission) VALUES ($1, $2)`, "editor", "teams:*"); err != nil {
		t.Fatal(err)
	}
	policy := access.NewRolePolicy()
	policy.Register("teams:write", "posts:read", "teams:read")
	if err := access.NewGrantStore(db, policy).LoadInto(ctx, policy); err != nil {
		t.Fatal(err)
	}
	if got := policy.PermissionsOf("editor"); len(got) != 2 || got[0] != "teams:read" || got[1] != "teams:write" {
		t.Fatalf("policy grants = %v", got)
	}
}

func TestStoreStrictRejectsUnknown(t *testing.T) {
	db, ctx := newGrantDB(t), context.Background()
	policy := access.NewRolePolicy().StrictCapabilities()
	policy.Register("teams:read")
	store := newEnsuredStore(t, db, policy)
	if err := store.Grant(ctx, "editor", "temas:read"); err == nil {
		t.Fatal("Grant returned nil for unknown strict capability")
	}
	if got := grantRows(t, db, "editor"); len(got) != 0 {
		t.Fatalf("strict rejection persisted rows: %v", got)
	}
}

func TestStoreLoadRejectsUnknown(t *testing.T) {
	db, ctx := newGrantDB(t), context.Background()
	newEnsuredStore(t, db, access.NewRolePolicy())
	if _, err := db.ExecContext(ctx, `INSERT INTO access_grants (role, permission) VALUES ($1, $2)`, "editor", "temas:read"); err != nil {
		t.Fatal(err)
	}
	policy := access.NewRolePolicy().StrictCapabilities()
	policy.Register("teams:read")
	if err := access.NewGrantStore(db, policy).LoadInto(ctx, policy); err == nil {
		t.Fatal("LoadInto returned nil for unknown strict capability")
	}
	if got := policy.PermissionsOf("editor"); len(got) != 0 {
		t.Fatalf("strict load retained rejected capability: %v", got)
	}
}

func TestGrantStore_FanoutPropagatesGrantAndRevoke(t *testing.T) {
	db, ctx := newGrantDB(t), context.Background()
	policyB := access.NewRolePolicy()
	storeA := newEnsuredStore(t, db, access.NewRolePolicy())
	storeB := newEnsuredStore(t, db, policyB)
	attachFanout(t, fanout.NewInProcess(), storeA, storeB)
	cB := ctxFor(policyB, "editor")
	if access.Can(cB, "posts:read") {
		t.Fatal("expected Can=false before grant")
	}
	if err := storeA.Grant(ctx, "editor", "posts:read"); err != nil {
		t.Fatal(err)
	}
	if !pollUntil(2*time.Second, func() bool { return access.Can(cB, "posts:read") }) {
		t.Fatal("B: grant did not propagate")
	}
	if err := storeA.Revoke(ctx, "editor", "posts:read"); err != nil {
		t.Fatal(err)
	}
	if !pollUntil(2*time.Second, func() bool { return !access.Can(cB, "posts:read") }) {
		t.Fatal("B: revoke did not propagate")
	}
}

func TestGrantStore_FanoutOwnNodeEchoDropped(t *testing.T) {
	policyA := access.NewRolePolicy()
	storeA := newEnsuredStore(t, newGrantDB(t), policyA)
	attachFanout(t, fanout.NewInProcess(), storeA)
	if err := storeA.Grant(context.Background(), "editor", "posts:read"); err != nil {
		t.Fatal(err)
	}
	if perms := policyA.PermissionsOf("editor"); len(perms) != 1 || perms[0] != "posts:read" {
		t.Fatalf("perms = %v", perms)
	}
}

func TestGrantStore_FanoutIdempotentDuplicateDelivery(t *testing.T) {
	db, ctx := newGrantDB(t), context.Background()
	policyB := access.NewRolePolicy()
	storeA := newEnsuredStore(t, db, access.NewRolePolicy())
	storeB := newEnsuredStore(t, db, policyB)
	attachFanout(t, fanout.NewInProcess(), storeA, storeB)
	if err := storeA.Grant(ctx, "editor", "posts:read"); err != nil {
		t.Fatal(err)
	}
	cB := ctxFor(policyB, "editor")
	if !pollUntil(2*time.Second, func() bool { return access.Can(cB, "posts:read") }) {
		t.Fatal("initial grant did not propagate")
	}
	for range 3 {
		if err := storeA.Grant(ctx, "editor", "posts:read"); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(100 * time.Millisecond)
	if perms := policyB.PermissionsOf("editor"); len(perms) != 1 || perms[0] != "posts:read" {
		t.Fatalf("duplicate delivery produced %v", perms)
	}
}

func TestGrantStore_SetFanoutNilIsNoOp(t *testing.T) {
	store := newEnsuredStore(t, newGrantDB(t), access.NewRolePolicy())
	stop, err := store.SetFanout(nil)
	if err != nil || stop == nil {
		t.Fatalf("SetFanout(nil) stopNil=%v err=%v", stop == nil, err)
	}
	stop()
}

func TestRolePolicy_ReplaceRole(t *testing.T) {
	rp := access.NewRolePolicy()
	ctx := ctxFor(rp, "editor")
	if err := rp.Grant("editor", "posts:read", "posts:write"); err != nil {
		t.Fatal(err)
	}
	if err := rp.ReplaceRole("editor", "posts:read"); err != nil {
		t.Fatal(err)
	}
	if !access.Can(ctx, "posts:read") || access.Can(ctx, "posts:write") {
		t.Fatal("ReplaceRole mismatch")
	}
	if err := rp.ReplaceRole("editor"); err != nil || access.Can(ctx, "posts:read") || len(rp.PermissionsOf("editor")) != 0 {
		t.Fatalf("empty ReplaceRole err=%v perms=%v", err, rp.PermissionsOf("editor"))
	}
}

func TestRolePolicy_ReplaceRoleDedupes(t *testing.T) {
	rp := access.NewRolePolicy()
	if err := rp.ReplaceRole("editor", "posts:read", "posts:read", "posts:write", "posts:write"); err != nil {
		t.Fatal(err)
	}
	if got := rp.PermissionsOf("editor"); len(got) != 2 {
		t.Fatalf("perms = %v, want 2", got)
	}
}

func TestRolePolicy_ReplaceRoleStrictRejectsUnknown(t *testing.T) {
	rp := access.NewRolePolicy().StrictCapabilities()
	rp.Register("posts:read", "posts:write")
	if err := rp.Grant("editor", "posts:read"); err != nil {
		t.Fatal(err)
	}
	if err := rp.ReplaceRole("editor", "posts:read", "postz:write"); err == nil {
		t.Fatal("expected strict ReplaceRole to reject unknown capability")
	}
	if got := rp.PermissionsOf("editor"); len(got) != 1 || got[0] != "posts:read" {
		t.Fatalf("perms = %v", got)
	}
}

func TestGrantStore_FanoutMergesCodeBaseline(t *testing.T) {
	db, ctx := newGrantDB(t), context.Background()
	storeA := newEnsuredStore(t, db, access.NewRolePolicy())
	policyB := access.NewRolePolicy()
	if err := policyB.Grant("admin", "sys:all"); err != nil {
		t.Fatal(err)
	}
	storeB := newEnsuredStore(t, db, policyB)
	if err := storeB.LoadInto(ctx, policyB); err != nil {
		t.Fatal(err)
	}
	attachFanout(t, fanout.NewInProcess(), storeA, storeB)
	cB := ctxFor(policyB, "admin")
	if err := storeA.Grant(ctx, "admin", "posts:read"); err != nil {
		t.Fatal(err)
	}
	if !pollUntil(2*time.Second, func() bool { return access.Can(cB, "posts:read") }) {
		t.Fatal("DB grant did not propagate")
	}
	if !access.Can(cB, "sys:all") {
		t.Fatal("reload wiped code-defined baseline")
	}
}

func TestGrantStore_RejectsEmptyRole(t *testing.T) {
	ctx := context.Background()
	store := newEnsuredStore(t, newGrantDB(t), access.NewRolePolicy())
	if err := store.Grant(ctx, "", "posts:read"); err == nil {
		t.Fatal("Grant with empty role should be rejected")
	}
	if err := store.Revoke(ctx, "", "posts:read"); err == nil {
		t.Fatal("Revoke with empty role should be rejected")
	}
}

func TestGrantStoreFailedWriteLeavesTablesUnchanged(t *testing.T) {
	for name, open := range map[string]func(*testing.T) *sql.DB{"sqlite": newGrantDB, "postgres": pgtest.DB} {
		t.Run(name, func(t *testing.T) {
			ctx, db := context.Background(), open(t)
			store := newEnsuredStore(t, db, access.NewRolePolicy())
			if err := store.Grant(ctx, "editor", "posts:write"); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, `DROP TABLE access_grants_revoked`); err != nil {
				t.Fatal(err)
			}
			if err := store.Revoke(ctx, "editor", "posts:write"); err == nil {
				t.Fatal("Revoke succeeded with no tombstone table")
			}
			if got := grantRows(t, db, "editor"); len(got) != 1 {
				t.Fatalf("failed Revoke deleted grant row: %v", got)
			}
		})
	}
}

func TestGrantStoreSQLiteLifecycle(t *testing.T) {
	db, ctx := newGrantDB(t), context.Background()
	store := newEnsuredStore(t, db, access.NewRolePolicy())
	if err := store.Grant(ctx, "editor", "posts:read"); err != nil {
		t.Fatal(err)
	}
	if err := store.Grant(ctx, "editor", "posts:read"); err != nil {
		t.Fatal(err)
	}
	fresh := access.NewRolePolicy()
	if err := access.NewGrantStore(db, fresh).LoadInto(ctx, fresh); err != nil || len(fresh.Roles()) != 1 || fresh.Roles()[0] != "editor" {
		t.Fatalf("fresh roles=%v err=%v", fresh.Roles(), err)
	}
	if err := store.Revoke(ctx, "editor", "posts:read"); err != nil {
		t.Fatal(err)
	}
	reloaded := access.NewRolePolicy()
	if err := access.NewGrantStore(db, reloaded).LoadInto(ctx, reloaded); err != nil || len(reloaded.PermissionsOf("editor")) != 0 {
		t.Fatalf("reloaded perms=%v err=%v", reloaded.PermissionsOf("editor"), err)
	}
}

func TestGrantRefreshDownDBStops(t *testing.T) {
	ctx := context.Background()
	dbA, dbB := newGrantDB(t), newGrantDB(t)
	storeA := newEnsuredStore(t, dbA, access.NewRolePolicy())
	storeB := newEnsuredStore(t, dbB, access.NewRolePolicy())
	f := fanout.NewInProcess()
	attachFanout(t, f, storeA)
	stopB, err := storeB.SetFanout(f)
	if err != nil {
		t.Fatal(err)
	}
	_ = dbB.Close()
	if err := storeA.Grant(ctx, "editor", "posts:read"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	stopped := make(chan struct{})
	go func() { stopB(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("fanout stop never returned while refresh kept failing")
	}
}

func TestGrantStoreReconcileHealsMissedRevoke(t *testing.T) {
	db, ctx := newGrantDB(t), context.Background()
	storeA := newEnsuredStore(t, db, access.NewRolePolicy())
	if err := storeA.Grant(ctx, "editor", "posts:write"); err != nil {
		t.Fatal(err)
	}
	policyB := access.NewRolePolicy()
	storeB := access.NewGrantStore(db, policyB, access.WithReconcileInterval(20*time.Millisecond))
	if err := storeB.LoadInto(ctx, nil); err != nil {
		t.Fatal(err)
	}
	attachFanout(t, fanout.NewInProcess(), storeB)
	cB := ctxFor(policyB, "editor")
	if !access.Can(cB, "posts:write") {
		t.Fatal("B did not load grant at boot")
	}
	if err := storeA.Revoke(ctx, "editor", "posts:write"); err != nil {
		t.Fatal(err)
	}
	if !pollUntil(2*time.Second, func() bool { return !access.Can(cB, "posts:write") }) {
		t.Fatal("B still grants posts:write after missed revoke")
	}
}

func TestGrantStoreReconcileZeroDisables(t *testing.T) {
	db, ctx := newGrantDB(t), context.Background()
	storeA := newEnsuredStore(t, db, access.NewRolePolicy())
	if err := storeA.Grant(ctx, "editor", "posts:write"); err != nil {
		t.Fatal(err)
	}
	policyB := access.NewRolePolicy()
	storeB := access.NewGrantStore(db, policyB, access.WithReconcileInterval(0))
	if err := storeB.LoadInto(ctx, nil); err != nil {
		t.Fatal(err)
	}
	attachFanout(t, fanout.NewInProcess(), storeB)
	if err := storeA.Revoke(ctx, "editor", "posts:write"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if !access.Can(ctxFor(policyB, "editor"), "posts:write") {
		t.Fatal("disabled reconcile reloaded B anyway")
	}
}

func runStrictReplicaRevokeTest(t *testing.T, db *sql.DB) {
	ctx := context.Background()
	policyA := access.NewRolePolicy().StrictCapabilities()
	policyA.Register("posts:read", "posts:write", "reports:export")
	storeA := newEnsuredStore(t, db, policyA)
	if err := storeA.LoadInto(ctx, policyA); err != nil {
		t.Fatal(err)
	}
	policyB := access.NewRolePolicy().StrictCapabilities()
	policyB.Register("posts:read", "posts:write")
	storeB := access.NewGrantStore(db, policyB)
	if err := storeB.LoadInto(ctx, policyB); err != nil {
		t.Fatal(err)
	}
	attachFanout(t, fanout.NewInProcess(), storeA, storeB)
	cB := ctxFor(policyB, "editor")
	if err := storeA.Grant(ctx, "editor", "posts:read", "posts:write"); err != nil {
		t.Fatal(err)
	}
	if !pollUntil(2*time.Second, func() bool { return access.Can(cB, "posts:write") }) {
		t.Fatal("B: grant did not propagate")
	}
	if err := storeA.Grant(ctx, "editor", "reports:export"); err != nil {
		t.Fatal(err)
	}
	if err := storeA.Revoke(ctx, "editor", "posts:write"); err != nil {
		t.Fatal(err)
	}
	if !pollUntil(2*time.Second, func() bool { return !access.Can(cB, "posts:write") }) {
		t.Fatal("B: still grants posts:write after A revoked it")
	}
	if !access.Can(cB, "posts:read") || access.Can(cB, "reports:export") {
		t.Fatal("B: unexpected permissions after strict reload")
	}
}

func TestGrantStoreStrictReplicaAppliesRevokeAcrossUnknownCapability(t *testing.T) {
	for name, open := range map[string]func(*testing.T) *sql.DB{"sqlite": newGrantDB, "postgres": pgtest.DB} {
		t.Run(name, func(t *testing.T) { runStrictReplicaRevokeTest(t, open(t)) })
	}
}
