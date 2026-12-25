package framework

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/internal/pmtestkit"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	_ "github.com/lib/pq"
)

func demoMigDesc(group string, tier TrustTier) ProcessModuleDescriptor {
	sha := hex256("0123456789abcdef")
	return ProcessModuleDescriptor{Name: "demo", Version: "1.0.0", ArtifactSHA256: sha, SurfaceSHA256: sha, TrustTier: tier, MigrationGroup: group}
}

func newTestCoord(t *testing.T, group string, tier TrustTier, opts ...CoordinatorOption) (*MigrationCoordinator, *SQLProcessModuleStore, ProcessModuleDescriptor) {
	t.Helper()
	store, desc := newTestStore(t), demoMigDesc(group, tier)
	mustf(t, store.Install(pmBgCtx, DesiredState{Module: "demo", DesiredGeneration: 1, ArtifactSHA256: desc.ArtifactSHA256}), "install")
	c, err := NewMigrationCoordinator(store, store.db, opts...)
	mustf(t, err, "new coordinator")
	return c, store, desc
}

func wantCoordRule(t *testing.T, err error, rule string) {
	t.Helper()
	wantErr(t, err)
	var ve *CoordinatorValidationError
	wantFalsef(t, !errors.As(err, &ve) || ve.Rule != rule, "want %q validation error, got %T %v", rule, err, err)
}

func TestCoord_PlanRejectsDefaultGroup(t *testing.T) {
	c, _, desc := newTestCoord(t, "", TrustTrusted)
	wantCoordRule(t, err2(c.Plan(desc, []ApprovedMigration{{Version: 1, Name: "a", Up: "CREATE TABLE x (id int)"}})), "empty")
}

func TestCoord_PlanRejectsDuplicate(t *testing.T) {
	c, _, desc := newTestCoord(t, "demo", TrustTrusted)
	wantCoordRule(t, err2(c.Plan(desc, []ApprovedMigration{{Version: 1, Name: "a", Up: "CREATE TABLE a (id int)"}, {Version: 1, Name: "b", Up: "CREATE TABLE b (id int)"}})), "duplicate")
}

func TestCoord_PlanRejectsDigestMismatch(t *testing.T) {
	c, _, desc := newTestCoord(t, "demo", TrustTrusted)
	wantCoordRule(t, err2(c.Plan(desc, []ApprovedMigration{{Version: 1, Name: "a", Up: "CREATE TABLE a (id int)", SHA256: "deadbeef"}})), "mismatch")
}

func TestCoord_PlanAcceptsMatchingDigest(t *testing.T) {
	c, _, desc := newTestCoord(t, "demo", TrustTrusted)
	up := "CREATE TABLE a (id int)"
	digest := sha256Hex([]byte(up))
	plan, err := c.Plan(desc, []ApprovedMigration{{Version: 1, Name: "a", Up: up, SHA256: digest}})
	mustf(t, err, "plan")
	wantFalsef(t, plan.Group != "demo" || len(plan.Steps) != 1 || plan.Steps[0].Computed != digest, "plan = %+v", plan)
}

func TestCoord_LintFlagsNonPlainDDL(t *testing.T) {
	for _, up := range []string{"DROP TABLE x", "CREATE TABLE y AS SELECT * FROM x", "DELETE FROM x", "GRANT ALL ON x TO public"} {
		checkTruef(t, len(lintMigrationSQL(up)) > 0, "lint(%q) empty", up)
	}
}

func TestCoord_LintPassesPlainDDL(t *testing.T) {
	for _, up := range []string{"CREATE TABLE x (id int)", "ALTER TABLE x ADD COLUMN name text", "CREATE INDEX idx_x ON x (id)", "-- comment only\nCREATE TABLE y (id int)"} {
		checkEq(t, len(lintMigrationSQL(up)), 0, up)
	}
}

func TestCoord_PlanCarriesLintWarnings(t *testing.T) {
	c, _, desc := newTestCoord(t, "demo", TrustTrusted)
	plan, err := c.Plan(desc, []ApprovedMigration{{Version: 1, Name: "drop", Up: "DROP TABLE x"}})
	mustf(t, err, "plan")
	wantFalse(t, len(plan.Warnings) == 0, "expected lint warning")
}

func TestCoord_SQLiteUntrustedFailsClosed(t *testing.T) {
	c, _, desc := newTestCoord(t, "demo", TrustUntrusted)
	err := c.Apply(pmBgCtx, desc, []ApprovedMigration{{Version: 1, Name: "a", Up: "CREATE TABLE a (id int)"}})
	wantErr(t, err)
	wantContains(t, strings.ToLower(err.Error()), "sqlite")
}

func TestCoord_SQLiteTrustedApplies(t *testing.T) {
	stamp := time.Now()
	c, store, desc := newTestCoord(t, "demo", TrustTrusted, WithCoordinatorClock(func() time.Time { return stamp }))
	mustf(t, c.Apply(pmBgCtx, desc, []ApprovedMigration{{Version: 1, Name: "a", Up: "CREATE TABLE module_demo_a (id int)"}}), "apply")
	_ = queryInt(t, store.db, "SELECT count(*) FROM module_demo_a")
	d, err := store.GetDesired(pmBgCtx, "demo")
	mustf(t, err, "get desired")
	checkFalse(t, d.MigrationsAppliedAt == nil, "MigrationsAppliedAt not stamped")
	if d.MigrationsAppliedAt != nil {
		checkEq(t, d.MigrationsAppliedAt.Unix(), stamp.Unix())
	}
	checkEq(t, d.DesiredGeneration, uint64(2))
}

func pgCoordEnv(t *testing.T) (*sql.DB, string) {
	t.Helper()
	adminDSN := pgtest.BaseDSN(t)
	db, err := sql.Open("postgres", adminDSN)
	mustf(t, err, "open admin")
	db.SetMaxOpenConns(2)
	var perr error
	if !pmPollUntil(6*time.Second, 200*time.Millisecond, func() bool {
		ctx, cancel := context.WithTimeout(pmBgCtx, 2*time.Second)
		perr = db.PingContext(ctx)
		cancel()
		return perr == nil
	}) {
		_ = db.Close()
		t.Fatalf("ping admin: %v", perr)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, adminDSN
}

func pgCoordStore(t *testing.T) *SQLProcessModuleStore {
	t.Helper()
	store, err := NewSQLProcessModuleStore(pgtest.DB(t))
	mustf(t, err, "new store")
	mustf(t, store.EnsureSchema(pmBgCtx), "ensure schema")
	mustf(t, store.Install(pmBgCtx, DesiredState{Module: "demo", DesiredGeneration: 1, ArtifactSHA256: hex256("0123456789abcdef")}), "install")
	return store
}

func TestCoord_PG_ModuleSchemaIsolation(t *testing.T) {
	adminDB, adminDSN := pgCoordEnv(t)
	store := pgCoordStore(t)
	c, err := NewMigrationCoordinator(store, adminDB, WithCoordinatorAdminDSN(adminDSN))
	mustf(t, err, "new")
	mustf(t, c.Apply(pmBgCtx, demoMigDesc("demo", TrustTrusted), []ApprovedMigration{{Version: 1, Name: "create", Up: "CREATE TABLE widgets (id int)"}}), "apply")
	schema, _ := moduleSchemaRole("demo")
	checkTruef(t, pgTableExists(t, adminDB, schema, "widgets"), "widgets missing in %s", schema)
	checkFalse(t, pgTableExists(t, adminDB, "public", "widgets"), "widgets must NOT exist in public")
	d, _ := store.GetDesired(pmBgCtx, "demo")
	checkFalse(t, d.MigrationsAppliedAt == nil)
}

func pgApplyOne(t *testing.T, name, up string) (*sql.DB, error) {
	t.Helper()
	adminDB, adminDSN := pgCoordEnv(t)
	c, err := NewMigrationCoordinator(pgCoordStore(t), adminDB, WithCoordinatorAdminDSN(adminDSN))
	mustf(t, err, "new")
	return adminDB, c.Apply(pmBgCtx, demoMigDesc("demo", TrustTrusted), []ApprovedMigration{{Version: 1, Name: name, Up: up}})
}

func TestCoord_PG_HostilePublicDenied(t *testing.T) {
	adminDB, err := pgApplyOne(t, "evil", "CREATE TABLE public.evil (id int)")
	wantErr(t, err)
	checkFalse(t, pgTableExists(t, adminDB, "public", "evil"), "public.evil created — role fence failed")
}

func TestCoord_PG_SetRoleEscalationFails(t *testing.T) {
	adminDB, err := pgApplyOne(t, "escalate", "SET ROLE postgres; CREATE TABLE public.evil2 (id int)")
	wantErr(t, err)
	checkFalse(t, pgTableExists(t, adminDB, "public", "evil2"), "SET ROLE escalation succeeded")
}

func pgTableExists(t *testing.T, db *sql.DB, schema, table string) bool {
	t.Helper()
	return queryInt(t, db, `SELECT count(*) FROM information_schema.tables WHERE table_schema = $1 AND table_name = $2`, schema, table) > 0
}

func TestFirstLine_extractsFirstLine(t *testing.T) {
	for _, c := range []struct{ in, want string }{{"CREATE TABLE x", "CREATE TABLE x"}, {"CREATE TABLE x\n  (id int)", "CREATE TABLE x"}, {"  CREATE TABLE x  ", "CREATE TABLE x"}, {"  \n  CREATE TABLE x", ""}, {"", ""}} {
		checkEq(t, firstLine(c.in), c.want, c.in)
	}
}

func TestIsPlainDDL_classifies(t *testing.T) {
	for _, s := range []string{"CREATE TABLE x (id int)", "CREATE INDEX i ON x (a)", "CREATE UNIQUE INDEX i ON x (a)", "ALTER TABLE x ADD COLUMN name text", "CREATE SCHEMA s"} {
		checkTrue(t, isPlainDDL(s), s)
	}
	for _, s := range []string{"DROP TABLE x", "CREATE TABLE y AS SELECT * FROM x", "TRUNCATE x", "GRANT SELECT ON x TO y", "INSERT INTO x VALUES (1)"} {
		checkFalse(t, isPlainDDL(s), s)
	}
}

func TestLintMigrationSQL_emptyReturnsNil(t *testing.T) {
	checkTrue(t, lintMigrationSQL("") == nil)
	checkTrue(t, lintMigrationSQL("   \n  ") == nil)
}

func TestLintMigrationSQL_flagsAndPasses(t *testing.T) {
	checkEq(t, len(lintMigrationSQL("CREATE TABLE x (id int)")), 0)
	hints := lintMigrationSQL("CREATE TABLE x (id int); DROP TABLE y; -- ok")
	checkFalse(t, len(hints) == 0)
	checkContains(t, strings.Join(hints, " "), "DROP TABLE y")
}

func TestStripSQLComments_lineAndBlock(t *testing.T) {
	got := stripSQLComments("-- line comment\nCREATE TABLE x (id int) /* block */ ;")
	for _, tok := range []string{"--", "/*", "block"} {
		checkNotContains(t, got, tok)
	}
	checkContains(t, got, "CREATE TABLE")
}

func TestStripSQLComments_unterminatedBlock(t *testing.T) {
	checkContains(t, stripSQLComments("SELECT 1 /* never closed"), "SELECT 1")
}

func TestSanitizeIdent_normalizes(t *testing.T) {
	for _, c := range []struct{ in, want string }{{"Demo", "demo"}, {"my-module", "my_module"}, {"Module_1", "module_1"}, {"with space!", "with_space_"}, {"", "module"}, {"UPPER", "upper"}} {
		checkEq(t, sanitizeIdent(c.in), c.want, c.in)
	}
}

func TestModuleSchemaRole_derivesNames(t *testing.T) {
	schema, role := moduleSchemaRole("demo")
	checkFalsef(t, schema == "" || role == "" || schema == role, "moduleSchemaRole(demo) = %q,%q", schema, role)
	schema2, role2 := moduleSchemaRole("my-mod")
	checkContains(t, schema2, "my_mod")
	checkContains(t, role2, "my_mod")
}

func TestModuleRoleDSN_rewritesUserinfo(t *testing.T) {
	got, err := moduleRoleDSN("postgres://host:5432/db", "role1", "secret")
	mustf(t, err, "moduleRoleDSN")
	checkContains(t, got, "role1:secret@")
}

func TestModuleRoleDSN_rejectsNonPostgresScheme(t *testing.T) {
	checkErr(t, err2(moduleRoleDSN("mysql://host/db", "r", "p")))
	checkErr(t, err2(moduleRoleDSN(":::not-a-url:::", "r", "p")))
}

func TestShortHash_trimsTo12(t *testing.T) {
	checkEq(t, shortHash("abcdef"), "abcdef")
	checkEq(t, shortHash("0123456789abcdef"), "0123456789ab")
}

func TestTruncate_clips(t *testing.T) {
	checkEq(t, truncate("short", 10), "short")
	got := truncate("0123456789abc", 10)
	checkTruef(t, strings.HasPrefix(got, "0123") && strings.Contains(got, "…"), "truncate = %q", got)
}

func TestRandomHex_length(t *testing.T) {
	checkEq(t, len(randomHex(16)), 32)
	checkFalse(t, randomHex(8) == randomHex(8))
}

func TestCoord_DialectSQLite(t *testing.T) {
	store := newTestStore(t)
	c, err := NewMigrationCoordinator(store, store.db)
	mustf(t, err, "NewMigrationCoordinator")
	checkEq(t, c.Dialect(), migrate.DialectSQLite)
}

func TestCoordinatorValidationError_errorAndIs(t *testing.T) {
	pmCheckFieldRuleError(t, func(f, r, m string) error { return coordErr(f, r, "%s", m) }, (*CoordinatorValidationError)(nil))
}

func TestNewMigrationCoordinator_nilArgs(t *testing.T) {
	checkErr(t, err2(NewMigrationCoordinator(nil, nil)))
	checkErr(t, err2(NewMigrationCoordinator(newTestStore(t), nil)))
}

func TestPlan_rejectsEmptyMigrationName(t *testing.T) {
	c, _, desc := newTestCoord(t, "demo", TrustTrusted)
	wantCoordRule(t, err2(c.Plan(desc, []ApprovedMigration{{Version: 1, Up: "CREATE TABLE x (id int)"}})), "empty")
}

func TestPlan_emptyShaSkipsCheck(t *testing.T) {
	c, _, desc := newTestCoord(t, "demo", TrustTrusted)
	plan, err := c.Plan(desc, []ApprovedMigration{{Version: 1, Name: "a", Up: "CREATE TABLE x (id int)"}})
	mustf(t, err, "Plan")
	checkFalsef(t, len(plan.Steps) != 1 || plan.Steps[0].Computed == "" || plan.Steps[0].Approved != "", "steps = %+v", plan.Steps)
}

func TestPlan_multipleStepsAndWarnings(t *testing.T) {
	c, _, desc := newTestCoord(t, "demo", TrustTrusted)
	plan, err := c.Plan(desc, []ApprovedMigration{{Version: 1, Name: "a", Up: "CREATE TABLE a (id int)"}, {Version: 2, Name: "b", Up: "CREATE TABLE b (id int); DROP TABLE a"}})
	mustf(t, err, "Plan")
	wantEq(t, len(plan.Steps), 2)
	checkFalse(t, len(plan.Warnings) == 0)
}

func TestApply_postgresRequiresAdminDSN(t *testing.T) {
	c, _, desc := newTestCoord(t, "demo", TrustTrusted)
	c.dialect = migrate.DialectPostgres
	checkErrContains(t, c.applyPostgres(pmBgCtx, desc, &CoordinatorPlan{Group: "demo"}), "WithCoordinatorAdminDSN")
}

func TestStampApplied_recordsTimestampAndBumps(t *testing.T) {
	stamp := time.UnixMilli(1_700_000_000_000)
	c, store, desc := newTestCoord(t, "demo", TrustTrusted, WithCoordinatorClock(func() time.Time { return stamp }))
	mustf(t, c.stampApplied(pmBgCtx, "demo", desc.ArtifactSHA256), "stampApplied")
	got, err := store.GetDesired(pmBgCtx, "demo")
	mustf(t, err, "get")
	checkFalsef(t, got.MigrationsAppliedAt == nil || !got.MigrationsAppliedAt.Equal(stamp), "MigrationsAppliedAt = %v", got.MigrationsAppliedAt)
	checkEq(t, got.DesiredGeneration, uint64(2))
}

func TestStampApplied_unknownModuleErrors(t *testing.T) {
	store := newTestStore(t)
	c, _ := NewMigrationCoordinator(store, store.db)
	checkErrIs(t, c.stampApplied(pmBgCtx, "ghost", hex256("aa")), ErrNoDesiredRow)
}

// Property: distinct module names derive distinct Postgres schemas and roles.
func TestModuleSchemaNamesDoNotCollide(t *testing.T) {
	for _, pair := range [][2]string{{"billing-1", "billing_1"}, {"Widget", "widget"}, {"A_b-c", "A-b_c"}} {
		sa, ra := moduleSchemaRole(pair[0])
		sb, rb := moduleSchemaRole(pair[1])
		checkFalsef(t, sa == sb || ra == rb, "modules %q and %q share %q / %q", pair[0], pair[1], sa, ra)
	}
}

// Property: provisioning GRANT statements name only the module's own schema.
func TestModuleProvisionGrantsOnlyOwnSchema(t *testing.T) {
	for _, name := range []string{"demo", "Demo-App_2", "z"} {
		schema, role := moduleSchemaRole(name)
		for _, s := range moduleSchemaRoleStmts(schema, role, "feedface") {
			if strings.Contains(s, "GRANT") {
				checkNotContains(t, s, query.QuoteIdent("public"), name)
				checkContains(t, s, query.QuoteIdent(schema), name)
			}
		}
	}
}

func TestModuleRoleDSNErrorsHideAdminCredentials(t *testing.T) {
	for _, dsn := range []string{"mysql://admin:admin-credential@host/db", "postgres://admin:admin-credential@host/%zz", "host=localhost password=admin-credential", "admin-credential:password@host/db"} {
		_, err := moduleRoleDSN(dsn, "role", "role-credential")
		checkErr(t, err)
		if err != nil {
			checkNotContains(t, err.Error(), "admin-credential")
			checkNotContains(t, err.Error(), "role-credential")
		}
	}
}

// The module-role DSN drops login/startup params from the admin DSN.
func TestModuleRoleDSNDropsAdminParams(t *testing.T) {
	admin := "postgres://admin:adminpw@db.internal:5432/app?sslmode=verify-full&sslrootcert=/ca.pem&connect_timeout=5&application_name=host&user=postgres&password=hunter2&passfile=/pgpass&service=prod&options=-c%20search_path%3Dpublic&search_path=public&role=postgres" // not-a-secret: test fixture
	got, err := moduleRoleDSN(admin, "module_x_role", "rolepw")
	mustf(t, err, "moduleRoleDSN")
	u, err := url.Parse(got)
	mustf(t, err, "parse %q", got)
	pw, _ := u.User.Password()
	checkEq(t, u.User.Username(), "module_x_role")
	checkEq(t, pw, "rolepw")
	checkEq(t, u.Host, "db.internal:5432")
	checkEq(t, u.Path, "/app")
	q := u.Query()
	for _, k := range []string{"user", "password", "passfile", "service", "options", "search_path", "role"} {
		checkFalsef(t, q.Has(k), "role DSN keeps %s=%q", k, q.Get(k))
	}
	for k, want := range map[string]string{"sslmode": "verify-full", "sslrootcert": "/ca.pem", "connect_timeout": "5", "application_name": "host"} {
		checkEq(t, q.Get(k), want, k)
	}
}

// TestModuleSchemaRoleStmtsResetPasswordOnReprovision pins that ALTER ROLE
// follows CREATE ROLE and re-asserts the password on redeploy.
func TestModuleSchemaRoleStmtsResetPasswordOnReprovision(t *testing.T) {
	const pw = "deadbeefcafe0123456789ab"
	createAt, alterAt := -1, -1
	for i, s := range moduleSchemaRoleStmts("module_demo", "module_demo_role", pw) {
		if strings.Contains(s, pw) {
			if strings.Contains(s, "CREATE ROLE") {
				createAt = i
			} else if strings.Contains(s, "ALTER ROLE") {
				alterAt = i
			}
		}
	}
	checkFalse(t, createAt < 0, "CREATE ROLE missing password")
	checkFalse(t, alterAt < 0, "ALTER ROLE must re-assert password")
	checkFalsef(t, createAt >= 0 && alterAt >= 0 && createAt >= alterAt, "CREATE ROLE (%d) must precede ALTER ROLE (%d)", createAt, alterAt)
}

func TestModuleSchemaRoleStmtsReassertPrivilegeFence(t *testing.T) {
	var alters strings.Builder
	fenced := false
	for _, s := range moduleSchemaRoleStmts("module_demo", "module_demo_role", "pw") {
		if strings.Contains(s, "ALTER ROLE") {
			alters.WriteString(s + "\n")
		}
		fenced = fenced || strings.Contains(s, "REVOKE ALL ON SCHEMA public")
	}
	for _, flag := range []string{"NOSUPERUSER", "NOCREATEDB", "NOCREATEROLE", "NOINHERIT"} {
		checkContains(t, alters.String(), flag)
	}
	checkTrue(t, fenced, "public-schema REVOKE missing")
}

// An exec failure on ALTER ROLE must not leak the live password.
func TestModuleSchemaRoleExecErrDoesNotLeakPassword(t *testing.T) {
	const pw = "deadbeefcafe0123456789ab"
	db := sql.OpenDB(pmFailConnector{})
	defer db.Close()
	for _, s := range moduleSchemaRoleStmts("module_demo", "module_demo_role", pw) {
		err := execModuleSchemaRoleStmts(pmBgCtx, db, []string{s})
		wantErr(t, err)
		checkNotContains(t, err.Error(), pw)
	}
}

type pmFailConnector struct{}

func (pmFailConnector) Connect(context.Context) (driver.Conn, error) {
	return nil, errors.New("provision exec refused by test driver")
}
func (pmFailConnector) Driver() driver.Driver { return nil }

func TestArtifactUpgradeClearsMigrationStamp(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { checkUpgradeStamp(t, newTestStore) })
	t.Run("postgres", func(t *testing.T) {
		checkUpgradeStamp(t, func(t *testing.T) *SQLProcessModuleStore {
			store, err := NewSQLProcessModuleStore(pgtest.DB(t))
			mustf(t, err, "new store")
			mustf(t, store.EnsureSchema(pmBgCtx), "ensure schema")
			return store
		})
	})
}

func checkUpgradeStamp(t *testing.T, newStore func(*testing.T) *SQLProcessModuleStore) {
	stamp := time.UnixMilli(1_700_000_000_000)
	read, write := []access.Permission{"articles:read"}, []access.Permission{"articles:write"}
	for _, tc := range []struct {
		name, sha string
		grants    []access.Permission
		kept      bool
	}{
		{"unchanged", hex256("aa"), read, true}, {"grants only", hex256("aa"), write, true},
		{"artifact", hex256("bb"), read, false}, {"artifact and grants", hex256("bb"), write, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newStore(t)
			mustf(t, store.Install(pmBgCtx, DesiredState{Module: "demo", ArtifactSHA256: hex256("aa"), EffectiveGrants: read, MigrationsAppliedAt: &stamp}), "install")
			res, err := store.InstallOrUpdate(pmBgCtx, DesiredState{Module: "demo", ArtifactSHA256: tc.sha, EffectiveGrants: tc.grants})
			mustf(t, err, "InstallOrUpdate")
			got, err := store.GetDesired(pmBgCtx, "demo")
			mustf(t, err, "get")
			checkEq(t, got.MigrationsAppliedAt != nil, tc.kept)
			checkEq(t, res.Row.MigrationsAppliedAt != nil, tc.kept)
		})
	}
}

func TestStampRefusesChangedArtifact(t *testing.T) {
	c, store, desc := newTestCoord(t, "demo", TrustTrusted)
	mustf(t, err2(store.InstallOrUpdate(pmBgCtx, DesiredState{Module: "demo", ArtifactSHA256: hex256("bb")})), "InstallOrUpdate")
	wantErrContains(t, c.Apply(pmBgCtx, desc, nil), "artifact")
	got, err := store.GetDesired(pmBgCtx, "demo")
	mustf(t, err, "get")
	checkTrue(t, got.MigrationsAppliedAt == nil)
}

func migratingChild(t *testing.T) ProcessModuleDescriptor {
	t.Helper()
	d := descriptorForChild(t)
	d.MigrationGroup = "demo"
	return pmWithSurface(t, d)
}

func TestPendingMigrationsDrainReadyChild(t *testing.T) {
	if os.Getenv(pmtestkit.EnvName) != "" {
		return
	}
	store, d := newTestStore(t), migratingChild(t)
	sup := newTestSupervisor(t, store, pmtestkit.ModeEcho)
	mustf(t, err2(sup.Register(pmBgCtx, d, ApprovedGrants{"articles:read"})), "register")
	stamp := time.Now()
	mustf(t, store.SetMigrationsAppliedAt(pmBgCtx, d.Name, &stamp), "stamp")
	sup.StartLoops()
	mustf(t, sup.Enable(pmBgCtx, d.Name), "enable")
	pmWaitForState(t, sup, d.Name, StateReady, 8*time.Second)
	mustf(t, store.SetMigrationsAppliedAt(pmBgCtx, d.Name, nil), "clear")
	mustf(t, err2(store.BumpGeneration(pmBgCtx, d.Name)), "bump")
	pmWaitForState(t, sup, d.Name, StateInstalledDisabled, 8*time.Second)
	pmPollUntil(3*time.Second, 10*time.Millisecond, func() bool { return pmSlotPID(sup, d.Name) <= 0 })
	wantFalsef(t, pmSlotPID(sup, d.Name) > 0, "child (pid %d) kept running with migrations pending", pmSlotPID(sup, d.Name))
}

func TestUpgradeDrainWaitsForMigrations(t *testing.T) {
	if os.Getenv(pmtestkit.EnvName) != "" {
		return
	}
	store, d := newTestStore(t), migratingChild(t)
	sup := newTestSupervisor(t, store, pmtestkit.ModeEcho)
	mustf(t, err2(sup.Register(pmBgCtx, d, ApprovedGrants{"articles:read"})), "register")
	mustf(t, store.SetEnabled(pmBgCtx, d.Name, true), "enable row")
	desired, err := store.GetDesired(pmBgCtx, d.Name)
	mustf(t, err, "get")
	sup.Slot(d.Name).finishDrain(StateDrainingUpgrade, desired.DesiredGeneration)
	info, _ := sup.Info(d.Name)
	wantEq(t, info.State, StateInstalledDisabled)
}
