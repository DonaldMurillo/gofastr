package framework

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/moduleproto"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

func checkDescErr(t *testing.T, err error, fieldPrefix, rule string) {
	t.Helper()
	var dv *DescriptorValidationError
	if !errors.As(err, &dv) {
		t.Errorf("want *DescriptorValidationError, got %T(%v)", err, err)
		return
	}
	if fieldPrefix != "" {
		checkTruef(t, strings.HasPrefix(dv.Field, fieldPrefix), "field = %q, want prefix %q", dv.Field, fieldPrefix)
	}
	if rule != "" {
		checkEq(t, dv.Rule, rule)
	}
}

func checkMutatedDescErr(t *testing.T, mod func(*ProcessModuleDescriptor)) {
	t.Helper()
	d := validDescriptor()
	mod(&d)
	checkErr(t, err2(ValidateProcessModuleDescriptor(d, nil)))
}

func installedDemoStore(t *testing.T, grants ...access.Permission) *SQLProcessModuleStore {
	t.Helper()
	store := newTestStore(t)
	mustf(t, store.Install(pmBgCtx, DesiredState{Module: "demo", ArtifactSHA256: hex256("aa"), EffectiveGrants: grants}), "install")
	return store
}

func TestValidateDescriptor_ok(t *testing.T) {
	eff, err := ValidateProcessModuleDescriptor(validDescriptor(), ApprovedGrants{"articles:read", "articles:write", "extra:thing"})
	mustf(t, err, "validate")
	checkEq(t, len(eff), 2)
}

func TestValidateDescriptor_rejectsNonGrantable(t *testing.T) {
	for _, g := range []access.Permission{"CrossOwnerRead", "*:*", "*", "*:read"} {
		d := validDescriptor()
		d.RequestedGrants = []access.Permission{"articles:read", g}
		checkDescErr(t, err2(ValidateProcessModuleDescriptor(d, ApprovedGrants{"articles:read", g})), "", "non_grantable")
	}
}

func TestValidateDescriptor_allowsResourceWildcard(t *testing.T) {
	// Resource-scoped wildcards are grantable: they cannot subsume a cross-owner verb (design §5).
	d := validDescriptor()
	d.RequestedGrants = []access.Permission{"articles:*"}
	eff, err := ValidateProcessModuleDescriptor(d, ApprovedGrants{"articles:*"})
	mustf(t, err, "resource wildcard")
	pmCheckSliceEq(t, eff, []access.Permission{"articles:*"})
}

func TestValidateDescriptor_rejectsBadScope(t *testing.T) {
	d := validDescriptor()
	d.RequestedGrants = []access.Permission{"no-colon"}
	wantErr(t, err2(ValidateProcessModuleDescriptor(d, ApprovedGrants{"no-colon"})))
}

func TestValidateDescriptor_rejectsGrantCap(t *testing.T) {
	distinct, repeated := make([]access.Permission, maxModuleGrants+1), make([]access.Permission, maxModuleGrants+1)
	for i := range distinct {
		distinct[i], repeated[i] = access.Permission(fmt.Sprintf("r%d:read", i)), "x:read"
	}
	for _, grants := range [][]access.Permission{distinct, repeated} {
		d := validDescriptor()
		d.RequestedGrants = grants
		checkDescErr(t, err2(ValidateProcessModuleDescriptor(d, nil)), "", "cap")
	}
}

func TestValidateDescriptor_rejectsDigestShape(t *testing.T) {
	for _, c := range []struct {
		field string
		mod   func(*ProcessModuleDescriptor)
	}{
		{"artifact_sha256", func(d *ProcessModuleDescriptor) { d.ArtifactSHA256 = "deadbeef" }},
		{"surface_sha256", func(d *ProcessModuleDescriptor) { d.SurfaceSHA256 = "" }},
		{"artifact_sha256", func(d *ProcessModuleDescriptor) { d.ArtifactSHA256 = "zz" + strings.Repeat("0", 62) }},
	} {
		d := validDescriptor()
		c.mod(&d)
		checkDescErr(t, err2(ValidateProcessModuleDescriptor(d, nil)), c.field, "")
	}
}

func TestValidateDescriptor_rejectsRaisedLimits(t *testing.T) {
	checkMutatedDescErr(t, func(d *ProcessModuleDescriptor) { d.Limits.Deadline = maxModuleCallDeadline + 1 })
	checkMutatedDescErr(t, func(d *ProcessModuleDescriptor) { d.Limits.FrameBytes = moduleproto.DefaultMaxFrameBytes + 1 })
	checkMutatedDescErr(t, func(d *ProcessModuleDescriptor) { d.Limits.Inflight = moduleproto.DefaultMaxInflight + 1 })
}

func TestValidateDescriptor_rejectsDuplicateRouteID(t *testing.T) {
	d := validDescriptor()
	d.Routes = []RouteDeclaration{{ID: "dup", Method: "GET", Path: "/a"}, {ID: "dup", Method: "GET", Path: "/b"}}
	wantErr(t, err2(ValidateProcessModuleDescriptor(d, nil)))
}

func TestComputeSurfaceSHA256_stable(t *testing.T) {
	d := validDescriptor()
	h1, err := ComputeSurfaceSHA256(d)
	must(t, err)
	h2, err := ComputeSurfaceSHA256(d)
	must(t, err)
	checkEq(t, h1, h2)
	checkEq(t, len(h1), hexSHA256Len)
	d.Version = "2.0.0"
	h3, _ := ComputeSurfaceSHA256(d)
	checkFalse(t, h3 == h1, "surface SHA should change when version changes")
}

func TestNopBroker_deniesReverseCalls(t *testing.T) {
	host, child, cleanup := newModuleProtoPipe(t)
	defer cleanup()
	(NopBroker{}).InstallHandlers(host, ModuleGrantView{Name: "demo", Grants: []access.Permission{"articles:read"}, Generation: 1})
	pmWantProtoCode(t, err2(child.Call(pmTestCtx(t, 2*time.Second), moduleproto.MethodHostEntityQuery, moduleproto.EntityQueryParams{Entity: "articles"})), moduleproto.CodeInternalError)
}

func TestProcessModuleStore_installGetBump(t *testing.T) {
	store := newTestStore(t)
	d := DesiredState{Module: "demo", DesiredGeneration: 1, ArtifactSHA256: hex256("aa"), EffectiveGrants: []access.Permission{"articles:read"}}
	mustf(t, store.Install(pmBgCtx, d), "install")
	wantErrIs(t, store.Install(pmBgCtx, d), ErrModuleInstalled)
	got, err := store.GetDesired(pmBgCtx, "demo")
	mustf(t, err, "get")
	checkEq(t, got.DesiredGeneration, uint64(1))
	checkFalse(t, got.Enabled)
	pmCheckSliceEq(t, got.EffectiveGrants, []access.Permission{"articles:read"})
	checkErrIs(t, err2(store.GetDesired(pmBgCtx, "nope")), ErrNoDesiredRow)
	gen, err := store.BumpGeneration(pmBgCtx, "demo")
	mustf(t, err, "bump")
	checkEq(t, gen, uint64(2))
	got, _ = store.GetDesired(pmBgCtx, "demo")
	checkEq(t, got.DesiredGeneration, uint64(2))
}

func TestProcessModuleStore_setEnabledNoBump(t *testing.T) {
	store := installedDemoStore(t)
	mustf(t, store.SetEnabled(pmBgCtx, "demo", true), "setEnabled")
	got, _ := store.GetDesired(pmBgCtx, "demo")
	checkTrue(t, got.Enabled)
	checkEq(t, got.DesiredGeneration, uint64(1))
}

func TestProcessModuleStore_setEffectiveGrantsBumps(t *testing.T) {
	store := installedDemoStore(t)
	gen, err := store.SetEffectiveGrants(pmBgCtx, "demo", []access.Permission{"x:read"})
	mustf(t, err, "setEffectiveGrants")
	checkEq(t, gen, uint64(2))
	got, _ := store.GetDesired(pmBgCtx, "demo")
	pmCheckSliceEq(t, got.EffectiveGrants, []access.Permission{"x:read"})
}

func TestProcessModuleStore_heartbeatsTTL(t *testing.T) {
	store := installedDemoStore(t)
	mustf(t, store.RecordHeartbeat(pmBgCtx, "demo", "rep1", 1, "Ready"), "rep1")
	mustf(t, store.RecordHeartbeat(pmBgCtx, "demo", "rep2", 1, "Ready"), "rep2")
	live, err := store.LiveReplicas(pmBgCtx, "demo", 10*time.Second)
	mustf(t, err, "live")
	wantEq(t, len(live), 2)
	live, _ = store.LiveReplicas(pmBgCtx, "demo", -time.Second)
	checkEq(t, len(live), 0)
	_ = store.DeleteHeartbeat(pmBgCtx, "demo", "rep1")
	live, _ = store.LiveReplicas(pmBgCtx, "demo", 10*time.Second)
	checkFalsef(t, len(live) != 1 || live[0].ReplicaID != "rep2", "after delete: live = %v", live)
}

func TestNewSQLStore_nilDBErrors(t *testing.T) { checkErr(t, err2(NewSQLProcessModuleStore(nil))) }
func TestStore_DialectSQLite(t *testing.T) {
	checkEq(t, newTestStore(t).Dialect(), migrate.DialectSQLite)
}

func TestListDesired_emptyReturnsNil(t *testing.T) {
	got, err := newTestStore(t).ListDesired(pmBgCtx)
	mustf(t, err, "ListDesired")
	checkEq(t, len(got), 0)
}

func TestListDesired_ordersByModule(t *testing.T) {
	store := newTestStore(t)
	for _, name := range []string{"zeta", "alpha", "mike"} {
		mustf(t, store.Install(pmBgCtx, DesiredState{Module: name, ArtifactSHA256: hex256(name[:2])}), "install %s", name)
	}
	got, err := store.ListDesired(pmBgCtx)
	mustf(t, err, "ListDesired")
	wantEq(t, len(got), 3)
	pmCheckSliceEq(t, []string{got[0].Module, got[1].Module, got[2].Module}, []string{"alpha", "mike", "zeta"})
}

func TestAssertRow_zeroRowsIsErrNoDesired(t *testing.T) {
	checkErrIs(t, AssertRow(fakeSQLResult{rows: 0}, "demo"), ErrNoDesiredRow)
}
func TestAssertRow_positiveRowsOK(t *testing.T) {
	wantNoErr(t, AssertRow(fakeSQLResult{rows: 1}, "demo"))
}
func TestAssertRow_scanErrorPropagates(t *testing.T) {
	checkErrContains(t, AssertRow(fakeSQLResult{err: errors.New("driver: rows affected unavailable")}, "demo"), "rows affected")
}

func TestEnabledBool_allShapes(t *testing.T) {
	for _, c := range []struct {
		in   any
		want bool
	}{
		{true, true}, {false, false}, {int64(1), true}, {int64(0), false}, {int(1), true}, {int(0), false},
		{[]byte{'1'}, true}, {[]byte{'t'}, true}, {[]byte{'T'}, true}, {[]byte{'0'}, false}, {[]byte{}, false},
		{"t", true}, {"true", true}, {"1", true}, {"f", false}, {nil, false}, {3.14, false},
	} {
		checkEq(t, enabledBool(c.in), c.want, fmt.Sprintf("%v(%T)", c.in, c.in))
	}
}

func TestMarshalGrants_nilAndValues(t *testing.T) {
	b, err := marshalGrants(nil)
	must(t, err)
	checkEq(t, string(b), "[]")
	b, err = marshalGrants([]access.Permission{"a:read", "b:write"})
	wantNoErr(t, err)
	checkEq(t, string(b), `["a:read","b:write"]`)
}

func TestUnmarshalGrants_emptyAndValues(t *testing.T) {
	checkEq(t, len(unmarshalGrants("")), 0)
	checkEq(t, len(unmarshalGrants("not-json")), 0)
	pmCheckSliceEq(t, unmarshalGrants(`["a:read","b:write"]`), []access.Permission{"a:read", "b:write"})
}

func TestPlace_dialectSpecific(t *testing.T) {
	checkEq(t, place(migrate.DialectPostgres, 3), "$3")
	checkEq(t, place(migrate.DialectSQLite, 3), "?")
}

func TestBoolToInt_mapping(t *testing.T) {
	checkEq(t, boolToInt(true), 1)
	checkEq(t, boolToInt(false), 0)
}

func TestTimeToMillis_nilAndValue(t *testing.T) {
	checkAnyEq(t, timeToMillis(nil), nil)
	now := time.UnixMilli(1_700_000_000_000)
	checkAnyEq(t, timeToMillis(&now), now.UnixMilli())
}

func TestSetMigrationsAppliedAt_setAndClear(t *testing.T) {
	store, stamp := installedDemoStore(t), time.UnixMilli(1_700_000_000_000)
	mustf(t, store.SetMigrationsAppliedAt(pmBgCtx, "demo", &stamp), "set")
	got, err := store.GetDesired(pmBgCtx, "demo")
	mustf(t, err, "get")
	checkFalsef(t, got.MigrationsAppliedAt == nil || !got.MigrationsAppliedAt.Equal(stamp), "after set = %v", got.MigrationsAppliedAt)
	mustf(t, store.SetMigrationsAppliedAt(pmBgCtx, "demo", nil), "clear")
	got, _ = store.GetDesired(pmBgCtx, "demo")
	checkTrue(t, got.MigrationsAppliedAt == nil)
}

func TestScanDesired_roundTripsEnabledAndGrants(t *testing.T) {
	store := newTestStore(t)
	mustf(t, store.Install(pmBgCtx, DesiredState{Module: "demo", ArtifactSHA256: hex256("aa"), Enabled: true, EffectiveGrants: []access.Permission{"a:read"}}), "install")
	got, err := store.GetDesired(pmBgCtx, "demo")
	mustf(t, err, "get")
	checkTrue(t, got.Enabled)
	pmCheckSliceEq(t, got.EffectiveGrants, []access.Permission{"a:read"})
}

func TestSetEnabled_unknownModuleErrors(t *testing.T) {
	checkErrIs(t, newTestStore(t).SetEnabled(pmBgCtx, "ghost", true), ErrNoDesiredRow)
}
func TestSetMigrationsAppliedAt_unknownModuleErrors(t *testing.T) {
	checkErrIs(t, newTestStore(t).SetMigrationsAppliedAt(pmBgCtx, "ghost", nil), ErrNoDesiredRow)
}

func TestRecordHeartbeat_emptyNameErrors(t *testing.T) {
	store := newTestStore(t)
	checkErr(t, store.RecordHeartbeat(pmBgCtx, "", "rep1", 1, "Ready"))
	checkErr(t, store.RecordHeartbeat(pmBgCtx, "demo", "", 1, "Ready"))
}

func TestDescriptorValidationError_methods(t *testing.T) {
	pmCheckFieldRuleError(t, func(f, r, m string) error { return descErr(f, r, m) }, (*DescriptorValidationError)(nil))
}

func TestMatchIdent_validatesNames(t *testing.T) {
	for _, s := range []string{"a", "Demo", "my-mod", "my_mod", "Mod1", "A1-2_3"} {
		checkTruef(t, matchIdent(s), "matchIdent(%q) = false", s)
	}
	for _, s := range []string{"", "1leading-digit", "-leading-hyphen", "_leading-underscore", "has space", "has/slash", "has:colon"} {
		checkFalsef(t, matchIdent(s), "matchIdent(%q) = true", s)
	}
}

func TestValidateHexSHA256_branches(t *testing.T) {
	for _, bad := range []string{"", "tooshort", strings.Repeat("z", 64)} {
		checkErr(t, validateHexSHA256("f", bad), bad)
	}
	wantNoErr(t, validateHexSHA256("f", strings.Repeat("a", 64)))
}

func TestNonGrantableReason_carveOuts(t *testing.T) {
	for _, p := range []access.Permission{"CrossOwnerRead", "*", "*:*", "*:read"} {
		checkFalsef(t, nonGrantableReason(p) == "", "nonGrantableReason(%q) empty", p)
	}
	for _, p := range []access.Permission{"articles:*", "articles:read", "tickets:read:all", "garbage"} {
		checkEq(t, nonGrantableReason(p), "", string(p))
	}
}

func TestSplitScope(t *testing.T) {
	for _, c := range []struct {
		in, res, verb string
		ok            bool
	}{
		{"articles:read", "articles", "read", true}, {"tickets:read:all", "tickets", "read:all", true},
		{"no-colon", "", "", false}, {":verb", "", "", false}, {"resource:", "", "", false},
	} {
		res, verb, ok := access.SplitScope(c.in)
		checkFalsef(t, res != c.res || verb != c.verb || ok != c.ok, "SplitScope(%q) = %q,%q,%t", c.in, res, verb, ok)
	}
}

func TestIntersectGrants_emptyInputs(t *testing.T) {
	checkTrue(t, intersectGrants(nil, ApprovedGrants{"a:read"}) == nil)
	checkTrue(t, intersectGrants([]access.Permission{"a:read"}, nil) == nil)
}

func TestIntersectGrants_preservesOrderDropsDups(t *testing.T) {
	got := intersectGrants([]access.Permission{"a:read", "b:read", "a:read", "c:read"}, ApprovedGrants{"a:*", "b:read", "c:write"})
	pmCheckSliceEq(t, got, []access.Permission{"a:read", "b:read"})
}

func TestComputeSurfaceSHA256_changesWithRoutes(t *testing.T) {
	d := validDescriptor()
	a, err := ComputeSurfaceSHA256(d)
	mustf(t, err, "compute")
	d.Routes = append(d.Routes, RouteDeclaration{ID: "new", Method: "POST", Path: "/new"})
	c, _ := ComputeSurfaceSHA256(d)
	checkFalse(t, c == a, "adding route did not change surface digest")
}

func TestComputeSurfaceSHA256_omitsToolsWhenEmpty(t *testing.T) {
	d := validDescriptor()
	d.Tools = nil
	raw, err := surfaceCanonical(d)
	mustf(t, err, "surfaceCanonical")
	checkNotContains(t, string(raw), `"tools"`)
}

func TestValidate_rejectsBadRouteMethodAndPath(t *testing.T) {
	checkMutatedDescErr(t, func(d *ProcessModuleDescriptor) { d.Routes = []RouteDeclaration{{ID: "r", Method: "get", Path: "/r"}} })
	checkMutatedDescErr(t, func(d *ProcessModuleDescriptor) {
		d.Routes = []RouteDeclaration{{ID: "r", Method: "GET", Path: "no-slash"}}
	})
	// Protocol-relative route paths must be refused at registration, naming the module and route.
	for _, path := range []string{"//evil.example/x", `/\evil.example/x`} {
		d := validDescriptor()
		d.Routes = []RouteDeclaration{{ID: "r", Method: "GET", Path: path}}
		_, err := ValidateProcessModuleDescriptor(d, nil)
		checkErr(t, err, path)
		if err != nil {
			for _, want := range []string{`"demo"`, `"r"`, fmt.Sprintf("%q", path)} {
				checkContains(t, err.Error(), want, path)
			}
		}
	}
}

func TestValidate_rejectsDuplicateToolID(t *testing.T) {
	checkMutatedDescErr(t, func(d *ProcessModuleDescriptor) {
		d.Tools = []ToolDigest{{ID: "t", SHA256: strings.Repeat("a", 64)}, {ID: "t", SHA256: strings.Repeat("b", 64)}}
	})
}

func TestValidate_rejectsInvalidUnapprovedGrants(t *testing.T) {
	for _, tc := range []struct {
		grant access.Permission
		rule  string
	}{{"", "empty"}, {"nocolon", "scope"}, {"CrossOwnerRead", "non_grantable"}} {
		d := validDescriptor()
		d.RequestedGrants = []access.Permission{tc.grant}
		checkDescErr(t, err2(ValidateProcessModuleDescriptor(d, nil)), "", tc.rule)
	}
}

func TestValidate_rejectsBadLimits(t *testing.T) {
	checkMutatedDescErr(t, func(d *ProcessModuleDescriptor) { d.Limits.Deadline = -1 })
	checkMutatedDescErr(t, func(d *ProcessModuleDescriptor) { d.Limits.FrameBytes = -1 })
	checkMutatedDescErr(t, func(d *ProcessModuleDescriptor) { d.Limits.Inflight = -1 })
}

func TestValidate_rejectsBadMigrationGroup(t *testing.T) {
	checkMutatedDescErr(t, func(d *ProcessModuleDescriptor) { d.MigrationGroup = "1bad" })
}

func TestValidate_acceptsValidWithEffectiveGrants(t *testing.T) {
	eff, err := ValidateProcessModuleDescriptor(validDescriptor(), ApprovedGrants{"articles:*"})
	mustf(t, err, "validate")
	checkEq(t, len(eff), 2)
}

// On Postgres a boot's InstallOrUpdate locks the row it reconciles so a
// concurrent revoke is observed, not overwritten (#614).
func TestInstallWaitsForRevoke(t *testing.T) {
	db, err := sql.Open("postgres", pgtest.FreshDatabaseDSN(t))
	must(t, err)
	t.Cleanup(func() { _ = db.Close() })
	store, err := NewSQLProcessModuleStore(db)
	must(t, err)
	must(t, store.EnsureSchema(pmBgCtx))
	readWrite := []access.Permission{"articles:read", "articles:create"}
	boot := DesiredState{Module: "m", Enabled: true, ArtifactSHA256: strings.Repeat("ab", 32), EffectiveGrants: readWrite}
	must(t, err2(store.InstallOrUpdate(pmBgCtx, boot)))
	holder, err := db.BeginTx(pmBgCtx, nil)
	must(t, err)
	defer holder.Rollback()
	must(t, err2(holder.ExecContext(pmBgCtx, `SELECT module FROM gofastr_process_modules WHERE module = $1 FOR UPDATE`, "m")))
	done := make(chan error, 1)
	widened := boot
	widened.EffectiveGrants = append(slices.Clone(readWrite), "articles:update")
	go func() { done <- err2(store.InstallOrUpdate(pmBgCtx, widened)) }()
	wantTrue(t, pmPollUntil(10*time.Second, 5*time.Millisecond, func() bool {
		return queryInt(t, db, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) > 0
	}), "boot never waited on row lock")
	must(t, err2(holder.ExecContext(pmBgCtx, `UPDATE gofastr_process_modules SET effective_grants = $1, revoked_grants = $2, desired_generation = desired_generation + 1 WHERE module = $3`, `["articles:read"]`, `["articles:create"]`, "m")))
	must(t, holder.Commit())
	mustf(t, <-done, "boot")
	row, err := store.GetDesired(pmBgCtx, "m")
	must(t, err)
	checkFalsef(t, slices.Contains(row.EffectiveGrants, "articles:create"), "SECURITY: boot wrote back revoked grant: effective=%v revoked=%v", row.EffectiveGrants, row.RevokedGrants)
}

// SetEffectiveGrants is a replacement: a dropped grant is remembered as revoked.
func TestSetGrantsTracksRevokes(t *testing.T) {
	store := newTestStore(t)
	bootRow(t, store, "x:read", "x:write")
	must(t, err2(store.RemoveEffectiveGrants(pmBgCtx, "demo", []access.Permission{"x:write"})))
	must(t, err2(store.SetEffectiveGrants(pmBgCtx, "demo", []access.Permission{"x:read", "x:write"})))
	checkEq(t, bootRow(t, store, "x:read", "x:write").Outcome, InstallUnchanged)
	must(t, err2(store.SetEffectiveGrants(pmBgCtx, "demo", []access.Permission{"x:write"})))
	res := bootRow(t, store, "x:read", "x:write")
	checkEq(t, res.Outcome, InstallUnchanged)
	pmCheckSliceEq(t, res.Row.EffectiveGrants, []access.Permission{"x:write"})
}

// A give-back narrower than its revoke survives a reboot.
func TestNarrowGiveBackSurvivesBoot(t *testing.T) {
	store := newTestStore(t)
	bootRow(t, store, "orders:*")
	must(t, err2(store.RemoveEffectiveGrants(pmBgCtx, "demo", []access.Permission{"orders:*"})))
	must(t, err2(store.SetEffectiveGrants(pmBgCtx, "demo", []access.Permission{"orders:read"})))
	res := bootRow(t, store, "orders:*")
	checkEq(t, res.Outcome, InstallUnchanged)
	pmCheckSliceEq(t, res.Row.EffectiveGrants, []access.Permission{"orders:read"})
	res = bootRow(t, store, "invoices:read")
	checkFalsef(t, slices.Contains(res.Row.EffectiveGrants, "orders:read"), "SECURITY: dropped grant survived boot: %v", res.Row.EffectiveGrants)
}

func TestSetGrantsUnknownModule(t *testing.T) {
	checkErr(t, err2(newTestStore(t).SetEffectiveGrants(pmBgCtx, "nope", []access.Permission{"x:read"})))
}

// EnsureSchema adds revoked_grants to tables created by older builds.
func TestEnsureSchemaAddsRevokedColumn(t *testing.T) {
	db := newStoreDB(t)
	t.Cleanup(func() { _ = db.Close() })
	execSQL(t, db, `CREATE TABLE gofastr_process_modules (module TEXT PRIMARY KEY, desired_generation INTEGER NOT NULL DEFAULT 1, enabled INTEGER NOT NULL DEFAULT 0, artifact_sha256 TEXT NOT NULL, effective_grants TEXT NOT NULL DEFAULT '[]', migrations_applied_at INTEGER NULL)`)
	must(t, err2(db.Exec(`INSERT INTO gofastr_process_modules (module, artifact_sha256, effective_grants) VALUES ('demo', ?, '["x:read","x:write"]')`, hex256("aa"))))
	store, err := NewSQLProcessModuleStore(db)
	must(t, err)
	for range 2 {
		mustf(t, store.EnsureSchema(pmBgCtx), "ensure schema on old table")
	}
	must(t, err2(store.RemoveEffectiveGrants(pmBgCtx, "demo", []access.Permission{"x:write"})))
	pmCheckSliceEq(t, bootRow(t, store, "x:read", "x:write").Row.EffectiveGrants, []access.Permission{"x:read"})
}

func TestRevokeKeepsOtherGrants(t *testing.T) {
	store := installedDemoStore(t, "x:read", "x:write", "y:read")
	gen, err := store.RemoveEffectiveGrants(pmBgCtx, "demo", []access.Permission{"x:write"})
	must(t, err)
	got, _ := store.GetDesired(pmBgCtx, "demo")
	pmCheckSliceEq(t, got.EffectiveGrants, []access.Permission{"x:read", "y:read"})
	checkEq(t, gen, uint64(2))
	checkEq(t, got.DesiredGeneration, uint64(2))
}

func TestRevokeKeepsConcurrentRevoke(t *testing.T) {
	store := installedDemoStore(t, "x:read", "x:write", "y:read")
	raced := false
	store.afterGrantsRead = func() {
		if !raced {
			raced = true
			must(t, err2(store.SetEffectiveGrants(pmBgCtx, "demo", []access.Permission{"x:write", "y:read"})))
		}
	}
	must(t, err2(store.RemoveEffectiveGrants(pmBgCtx, "demo", []access.Permission{"x:write"})))
	got, _ := store.GetDesired(pmBgCtx, "demo")
	pmCheckSliceEq(t, got.EffectiveGrants, []access.Permission{"y:read"})
}

func TestRevokeNamingNothingRefused(t *testing.T) {
	checkErr(t, err2(installedDemoStore(t, "x:read").RemoveEffectiveGrants(pmBgCtx, "demo", nil)))
}

func TestPatternRevokeRemovesHeldGrants(t *testing.T) {
	store := newTestStore(t)
	initial := DesiredState{Module: "demo", ArtifactSHA256: hex256("aa"), EffectiveGrants: []access.Permission{"orders:read", "orders:write", "users:read"}}
	must(t, store.Install(pmBgCtx, initial))
	must(t, err2(store.RemoveEffectiveGrants(pmBgCtx, "demo", []access.Permission{"orders:*"})))
	got, err := store.GetDesired(pmBgCtx, "demo")
	wantNoErr(t, err)
	pmCheckSliceEq(t, got.EffectiveGrants, []access.Permission{"users:read"})
	must(t, err2(store.InstallOrUpdate(pmBgCtx, initial)))
	got, err = store.GetDesired(pmBgCtx, "demo")
	wantNoErr(t, err)
	pmCheckSliceEq(t, got.EffectiveGrants, []access.Permission{"users:read"})
}

func TestIneffectiveRevokeRefused(t *testing.T) {
	for name, grants := range map[string][]access.Permission{"absent": {"users:read"}, "wildcard": {"orders:*"}, "overlap": {"orders:read", "orders:*"}, "crossed": {"*:read"}} {
		t.Run(name, func(t *testing.T) {
			store := installedDemoStore(t, grants...)
			before, err := store.GetDesired(pmBgCtx, "demo")
			must(t, err)
			revoke := access.Permission("orders:read")
			if name == "crossed" {
				revoke = "orders:*"
			}
			checkErr(t, err2(store.RemoveEffectiveGrants(pmBgCtx, "demo", []access.Permission{revoke})))
			after, err := store.GetDesired(pmBgCtx, "demo")
			pmCheckDesiredUnchanged(t, before, after, err)
		})
	}
}

func TestRunnerAcceptsHexDigestCase(t *testing.T) {
	d := descriptorForChild(t)
	d.ArtifactSHA256 = strings.ToUpper(d.ArtifactSHA256)
	child, err := (&TrustedProcessRunner{}).Start(pmBgCtx, ChildSpec{Descriptor: d, ScratchDir: t.TempDir()})
	mustf(t, err, "uppercase artifact pin refused")
	_ = child.Kill()
	_ = child.Wait()
}

func TestDigestCaseKeepsMigrationStamp(t *testing.T) {
	for _, grants := range [][]access.Permission{{"articles:read"}, {"articles:write"}} {
		store, stamp := newTestStore(t), time.UnixMilli(1_700_000_000_000)
		must(t, store.Install(pmBgCtx, DesiredState{Module: "demo", ArtifactSHA256: hex256("aa"), EffectiveGrants: []access.Permission{"articles:read"}, MigrationsAppliedAt: &stamp}))
		result, err := store.InstallOrUpdate(pmBgCtx, DesiredState{Module: "demo", ArtifactSHA256: strings.ToUpper(hex256("aa")), EffectiveGrants: grants})
		wantFalsef(t, err != nil || result.Row.MigrationsAppliedAt == nil, "case-only digest change lost approval: %+v %v", result, err)
		if grants[0] == "articles:read" {
			wantEq(t, result.Outcome, InstallUnchanged)
		}
		stamped, err := store.setMigrationsAppliedFor(pmBgCtx, "demo", strings.ToUpper(hex256("aa")), stamp)
		wantFalsef(t, err != nil || !stamped, "case-only stamp pin refused: %v %v", stamped, err)
	}
}
