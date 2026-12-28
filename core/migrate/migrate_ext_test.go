package migrate_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	migrate "github.com/DonaldMurillo/gofastr/core/migrate"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func typoFile(downDirective string) string {
	return "-- +migrate Version 2\n-- +migrate Name seed_admin\n-- +migrate Up\n" +
		"INSERT INTO settings (k, v) VALUES ('admin', 'on');\n" +
		downDirective + "\nDELETE FROM settings;\n"
}

func settingsMigrator(t *testing.T, db *sql.DB, d migrate.Dialect) *migrate.Migrator {
	t.Helper()
	m := migrate.New(db, migrate.WithDialect(d))
	if err := m.Register(migrate.Migration{Version: 1, Name: "settings",
		Up:   "CREATE TABLE settings (k TEXT PRIMARY KEY, v TEXT); INSERT INTO settings (k, v) VALUES ('site', 'up')",
		Down: "DROP TABLE settings"}); err != nil {
		t.Fatal(err)
	}
	return m
}

func assertTypoRefused(t *testing.T, db *sql.DB, d migrate.Dialect, typo string) {
	t.Helper()
	m := settingsMigrator(t, db, d)
	if regErr := m.RegisterFromReader(strings.NewReader(typoFile(typo))); regErr != nil {
		if !strings.Contains(regErr.Error(), "directive") {
			t.Fatalf("refusal does not name directive: %v", regErr)
		}
		return
	}
	if err := m.Up(context.Background()); err != nil {
		t.Fatalf("Up: %v", err)
	}
	var n int
	_ = db.QueryRow("SELECT COUNT(*) FROM settings").Scan(&n)
	t.Fatalf("%q was not refused; settings rows=%d", typo, n)
}

func TestMisspelledDirectiveRefused(t *testing.T) {
	dbs := map[string]func(t *testing.T) (*sql.DB, migrate.Dialect){
		"sqlite":   func(t *testing.T) (*sql.DB, migrate.Dialect) { return sqltest.OpenMemory(t), migrate.DialectSQLite },
		"postgres": func(t *testing.T) (*sql.DB, migrate.Dialect) { return pgtest.DB(t), migrate.DialectPostgres },
	}
	for _, typo := range []string{"-- +migrate down", "-- +migrate DOWN", "--+migrate Down", "-- +Migrate Down", "--  +migrate Down", "-- +migrate Rollback"} {
		for engine, open := range dbs {
			t.Run(engine+"/"+typo, func(t *testing.T) {
				db, d := open(t)
				assertTypoRefused(t, db, d, typo)
			})
		}
	}
}

func TestKnownDirectivesStillParse(t *testing.T) {
	file := "-- +migrate Version 3\n-- +migrate Name   ok\n-- +migrate NoTransaction\n  -- +migrate Up  \nCREATE INDEX x ON t (a);\n-- +migrate   Down\nDROP INDEX x;\n"
	if err := migrate.New(nil, migrate.WithDialect(migrate.DialectSQLite)).RegisterFromReader(strings.NewReader(file)); err != nil {
		t.Fatalf("valid directives refused: %v", err)
	}
}

func TestPG_LockReleasedAfterAbortedNoTxMigration(t *testing.T) {
	db := pgtest.DB(t)
	m := pgMigrator(t, db)
	if err := m.Register(migrate.Migration{Version: 1, Name: "aborts", NoTransaction: true,
		Up: "BEGIN; SELECT 1/0; COMMIT", Down: "SELECT 1"}); err != nil {
		t.Fatal(err)
	}
	if m.Up(context.Background()) == nil {
		t.Fatal("failing migration applied")
	}
	other := pgtest.DB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := migrate.WithAdvisoryLock(ctx, other, migrate.DialectPostgres, func(*sql.Conn) error { return nil }); err != nil {
		t.Fatalf("another replica could not take lock: %v", err)
	}
	if err := m.Up(context.Background()); !errors.Is(err, migrate.ErrDirty) {
		t.Fatalf("second run = %v, want ErrDirty", err)
	}
}

func pgPKColumns(t *testing.T, db *sql.DB, tableName string) []string {
	t.Helper()
	q := `SELECT a.attname FROM pg_index i
		JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = ANY(i.indkey)
		WHERE i.indrelid = $1::regclass AND i.indisprimary
		ORDER BY array_position(i.indkey, a.attnum)`
	rows, err := db.Query(q, `"`+tableName+`"`)
	if err != nil {
		t.Fatalf("pg PK columns: %v", err)
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatalf("scan: %v", err)
		}
		cols = append(cols, c)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate rows: %v", err)
	}
	return cols
}

// TestPG_GroupsApplySelectively proves groups apply in (version, group) order
// and that selecting a single group leaves the others pending.
func TestPG_GroupsApplySelectively(t *testing.T) {
	db := pgtest.DB(t)
	ctx := context.Background()
	m := pgMigrator(t, db)
	if err := m.Register(migrate.Migration{Version: 1, Name: "core", Up: "CREATE TABLE pg_core (id INT)", Down: "DROP TABLE pg_core"}); err != nil {
		t.Fatal(err)
	}
	if err := m.Register(migrate.Migration{Group: "knowledge", Version: 1, Name: "kb", Up: "CREATE TABLE pg_kb (id INT)", Down: "DROP TABLE pg_kb"}); err != nil {
		t.Fatal(err)
	}

	// Apply only knowledge → core stays pending.
	if err := m.Up(ctx, "knowledge"); err != nil {
		t.Fatalf("Up(knowledge): %v", err)
	}
	if !tableExists(t, db, "pg_kb") {
		t.Fatal("knowledge table not created")
	}
	if tableExists(t, db, "pg_core") {
		t.Fatal("core table should NOT exist when only knowledge was selected")
	}
	st, _ := m.Status(ctx)
	if len(st.Applied) != 1 || st.Applied[0].Group != "knowledge" {
		t.Fatalf("expected only knowledge applied, got %+v", st.Applied)
	}

	// Now apply everything → core runs too.
	if err := m.Up(ctx); err != nil {
		t.Fatalf("Up all: %v", err)
	}
	if !tableExists(t, db, "pg_core") {
		t.Fatal("core table not created after full Up")
	}
}

// TestPG_LegacyTableUpgradedToGroups proves a Postgres tracking table created
// with the legacy single-column (version) PK is upgraded to the composite
// (group_name, version) key when groups come into play, and that existing
// default-group rows survive the upgrade.
func TestPG_LegacyTableUpgradedToGroups(t *testing.T) {
	db := pgtest.DB(t)
	ctx := context.Background()
	m := pgMigrator(t, db)
	if err := m.Register(migrate.Migration{Version: 1, Name: "core", Up: "CREATE TABLE ltu_core (id INT)", Down: "DROP TABLE ltu_core"}); err != nil {
		t.Fatal(err)
	}
	if err := m.Up(ctx); err != nil {
		t.Fatalf("legacy Up: %v", err)
	}
	cols := pgPKColumns(t, db, "_migrations")
	if len(cols) != 1 || cols[0] != "version" {
		t.Fatalf("legacy PK = %v, want [version]", cols)
	}

	// Add a group and Up → ALTER upgrades the PK.
	if err := m.Register(migrate.Migration{Group: "knowledge", Version: 1, Name: "kb", Up: "CREATE TABLE ltu_kb (id INT)", Down: "DROP TABLE ltu_kb"}); err != nil {
		t.Fatal(err)
	}
	if err := m.Up(ctx); err != nil {
		t.Fatalf("Up with groups after legacy: %v", err)
	}
	cols = pgPKColumns(t, db, "_migrations")
	if len(cols) != 2 || cols[0] != "group_name" || cols[1] != "version" {
		t.Fatalf("upgraded PK = %v, want [group_name version]", cols)
	}
	st, _ := m.Status(ctx)
	if len(st.Applied) != 2 {
		t.Fatalf("expected 2 applied after upgrade, got %d", len(st.Applied))
	}
}

// TestPG_CollisionAllowedAfterUpgrade proves the uniqueness property the
// composite key exists for: after the upgrade, two groups each own a version 1
// in the same tracking table without corruption.
func TestPG_CollisionAllowedAfterUpgrade(t *testing.T) {
	db := pgtest.DB(t)
	ctx := context.Background()
	m := pgMigrator(t, db)
	if err := m.Register(migrate.Migration{Version: 1, Name: "core", Up: "CREATE TABLE coll_core (id INT)", Down: "DROP TABLE coll_core"}); err != nil {
		t.Fatal(err)
	}
	if err := m.Up(ctx); err != nil {
		t.Fatalf("Up default: %v", err)
	}
	if err := m.Register(migrate.Migration{Group: "knowledge", Version: 1, Name: "kb", Up: "CREATE TABLE coll_kb (id INT)", Down: "DROP TABLE coll_kb"}); err != nil {
		t.Fatal(err)
	}
	if err := m.Up(ctx); err != nil {
		t.Fatalf("Up with colliding version: %v", err)
	}
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM _migrations WHERE version = 1").Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 2 {
		t.Fatalf("expected 2 rows with version=1 (different groups), got %d", n)
	}
}

// TestPG_GroupConcurrentBoot models two rolling-deploy replicas that each carry
// default + knowledge groups racing to migrate the same fresh database. The
// advisory lock must serialize them so migrations apply exactly once.
func TestPG_GroupConcurrentBoot(t *testing.T) {
	dsn := pgtest.FreshDatabaseDSN(t)
	open := func() *sql.DB {
		d, err := sql.Open("postgres", dsn)
		if err != nil {
			t.Fatal(err)
		}
		d.SetMaxOpenConns(1)
		return d
	}
	dbA, dbB := open(), open()
	defer dbA.Close()
	defer dbB.Close()

	migs := []migrate.Migration{
		{Version: 1, Name: "core", Up: "CREATE TABLE gc_core (id INT)", Down: "DROP TABLE gc_core"},
		{Group: "knowledge", Version: 1, Name: "kb", Up: "CREATE TABLE gc_kb (id INT)", Down: "DROP TABLE gc_kb"},
		{Group: "knowledge", Version: 2, Name: "kb2", Up: "CREATE TABLE gc_kb2 (id INT)", Down: "DROP TABLE gc_kb2"},
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, d := range []*sql.DB{dbA, dbB} {
		wg.Add(1)
		go func(i int, d *sql.DB) {
			defer wg.Done()
			m := migrate.New(d, migrate.WithDialect(migrate.DialectPostgres))
			for _, mg := range migs {
				if err := m.Register(mg); err != nil {
					errs[i] = err
					return
				}
			}
			errs[i] = m.Up(context.Background())
		}(i, d)
	}
	wg.Wait()
	for i, e := range errs {
		if e != nil {
			t.Fatalf("deployer %d: %v", i, e)
		}
	}
	var n int
	if err := dbA.QueryRow("SELECT COUNT(*) FROM _migrations").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("_migrations has %d rows, want exactly 3 (each migration applied once)", n)
	}
}

// TestPG_MixedCaseTableNameWithGroups proves F2's fix: a mixed-case
// WithTableName works when the PK upgrade queries the table via $1::regclass.
// Before the fix the raw (unquoted) table name was passed, regclass folded it
// to lowercase, and Postgres reported "relation ... does not exist".
func TestPG_MixedCaseTableNameWithGroups(t *testing.T) {
	db := pgtest.DB(t)
	ctx := context.Background()
	m := migrate.New(db, migrate.WithDialect(migrate.DialectPostgres), migrate.WithTableName("MyMigrations"))
	if err := m.Register(migrate.Migration{Version: 1, Name: "core", Up: "CREATE TABLE mc_core (id INT)", Down: "DROP TABLE mc_core"}); err != nil {
		t.Fatal(err)
	}
	// Apply default only. Creates the legacy-shaped table, folded to
	// mymigrations.
	if err := m.Up(ctx); err != nil {
		t.Fatalf("Up default: %v", err)
	}

	// Add a group → triggers ensureCompositeKey → primaryKeyColumns → $1::regclass.
	if err := m.Register(migrate.Migration{Group: "knowledge", Version: 1, Name: "kb", Up: "CREATE TABLE mc_kb (id INT)", Down: "DROP TABLE mc_kb"}); err != nil {
		t.Fatal(err)
	}
	if err := m.Up(ctx); err != nil {
		t.Fatalf("Up with groups on mixed-case table: %v", err)
	}

	// Verify the PK was upgraded to composite.
	cols := pgPKColumns(t, db, "mymigrations")
	if len(cols) != 2 || cols[0] != "group_name" || cols[1] != "version" {
		t.Fatalf("PK = %v, want [group_name version]", cols)
	}
}

// An older build tracked WithTableName("MyMigrations") in a case-kept
// "MyMigrations". This build names mymigrations; booting on would find no
// applied versions and run every migration again, so Up refuses and prints
// the rename.
func TestPG_CaseKeptTrackingTableRefused(t *testing.T) {
	db := pgtest.DB(t)
	ctx := context.Background()
	if _, err := db.Exec(`CREATE TABLE "MyMigrations" (version BIGINT PRIMARY KEY, name TEXT NOT NULL DEFAULT '')`); err != nil {
		t.Fatalf("create the older table: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO "MyMigrations" (version, name) VALUES (1, 'core')`); err != nil {
		t.Fatalf("seed the older table: %v", err)
	}
	m := migrate.New(db, migrate.WithDialect(migrate.DialectPostgres), migrate.WithTableName("MyMigrations"))
	if err := m.Register(migrate.Migration{Version: 1, Name: "core", Up: "CREATE TABLE ck_core (id INT)", Down: "DROP TABLE ck_core"}); err != nil {
		t.Fatal(err)
	}
	err := m.Up(ctx)
	if err == nil || !strings.Contains(err.Error(), `ALTER TABLE "MyMigrations" RENAME TO "mymigrations"`) {
		t.Fatalf("Up over the older table: err = %v, want the rename advice", err)
	}
	var reran bool
	if err := db.QueryRow(`SELECT to_regclass('ck_core') IS NOT NULL`).Scan(&reran); err != nil {
		t.Fatal(err)
	}
	if reran {
		t.Error("Up ran migration 1 again after refusing")
	}
}

func TestPG_SiblingSchemaDoesNotFalsePositive(t *testing.T) {
	// hasGroupColumn must resolve the tracking table via the search_path
	// (::regclass), NOT information_schema.columns across all schemas: a
	// sibling schema's group-aware "_migrations" of the same name would
	// otherwise flip a plain legacy app onto the group-aware read path and
	// hard-fail it with `column "group_name" does not exist`.
	db := pgtest.DB(t)
	ctx := context.Background()

	// CREATE SCHEMA is database-scoped, not scoped to the per-test schema
	// pgtest.DB hands back, so a fixed name leaks into the shared server and
	// collides with the next run. That was invisible while every test process
	// got its own ephemeral container; against one long-lived Postgres, the
	// CI service or a local `make postgres-up`, the second run fails with
	// `schema "zz_sibling" already exists`. CI's coverage-floors step re-runs
	// this package in the same job, so the collision is guaranteed, not racy.
	sibling := fmt.Sprintf("zz_sibling_%d", os.Getpid())
	if _, err := db.Exec(`CREATE SCHEMA ` + sibling); err != nil {
		t.Fatalf("create sibling schema: %v", err)
	}
	t.Cleanup(func() {
		// Bounded and reported, not best-effort. A silently failed DROP leaks
		// the schema, and a leaked schema is exactly the collision this whole
		// change fixes. It would come back on the next run with no clue where
		// it came from. An unbounded Exec could also block on lock contention
		// and hang the suite, which matters now that every test process shares
		// one server. Same shape as testdb.Open's own schema cleanup.
		//
		// The identifier is interpolated because Postgres does not accept a
		// placeholder for a DDL object name; the value is this process's own
		// pid, not input.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := db.ExecContext(ctx, `DROP SCHEMA IF EXISTS `+sibling+` CASCADE`); err != nil {
			t.Errorf("drop sibling schema %s: %v — it will collide with the next run", sibling, err)
		}
	})
	if _, err := db.Exec(`CREATE TABLE ` + sibling + `._migrations (
		group_name TEXT NOT NULL DEFAULT '',
		version    BIGINT NOT NULL,
		name       TEXT NOT NULL DEFAULT '',
		applied_at TIMESTAMP NOT NULL DEFAULT NOW(),
		checksum   TEXT NOT NULL DEFAULT '',
		dirty      BOOLEAN NOT NULL DEFAULT FALSE,
		PRIMARY KEY (group_name, version)
	)`); err != nil {
		t.Fatalf("create sibling table: %v", err)
	}

	// Plain legacy usage in the test's own schema: no groups anywhere.
	m := pgMigrator(t, db)
	if err := m.Register(migrate.Migration{Version: 1, Name: "core", Up: "CREATE TABLE zz_sib_core (id INT)", Down: "DROP TABLE zz_sib_core"}); err != nil {
		t.Fatal(err)
	}
	if err := m.Up(ctx); err != nil {
		t.Fatalf("legacy Up with a group-aware sibling-schema table: %v", err)
	}
	st, err := m.Status(ctx)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if len(st.Applied) != 1 {
		t.Fatalf("applied = %d, want 1", len(st.Applied))
	}
}

// newTableMigration returns a migration that creates and drops one table.
func newTableMigration(group, table string) migrate.Migration {
	return migrate.Migration{Group: group, Version: 1, Name: table, Up: "CREATE TABLE " + table + " (id INT)", Down: "DROP TABLE " + table}
}

func must(t *testing.T, step string, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", step, err)
	}
}

// CreateMigrationsTable takes no lock, so like Status it leaves an existing
// plain table's group column and key to Up, Down and Force. Adding only the
// column gave a table that Force could not write to.
func TestRT_CreateTableLeavesPlainTableAlone(t *testing.T) {
	forEachRealDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		ctx := context.Background()
		plain, grouped := mig(t, db, d), mig(t, db, d)
		must(t, "register plain", plain.Register(newTableMigration("", "cpt_core")))
		must(t, "register grouped", grouped.Register(newTableMigration("kb", "cpt_kb")))

		must(t, "plain Up", plain.Up(ctx))
		must(t, "grouped CreateMigrationsTable", grouped.CreateMigrationsTable(ctx))
		must(t, "plain Force after grouped CreateMigrationsTable", plain.Force(ctx, 1, true))
		if _, err := db.Exec("SELECT group_name FROM _migrations"); err == nil {
			t.Fatal("CreateMigrationsTable added group_name to an existing plain table")
		}

		must(t, "grouped Up", grouped.Up(ctx))
		st, err := grouped.Status(ctx)
		must(t, "Status", err)
		if len(st.Applied) != 2 {
			t.Fatalf("applied = %+v, want the core and kb version 1", st.Applied)
		}
	})
}

// CreateMigrationsTable on an older build, or an upgrade cut off half way,
// left the group_name column on a table still keyed on the version alone. A
// runner with no groups must not change that key, and its Force has to work
// on it: it is the way out of a dirty migration.
func TestRT_ForceOnHalfUpgradedTable(t *testing.T) {
	forEachRealDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		ctx := context.Background()
		plain := mig(t, db, d)
		must(t, "register", plain.Register(newTableMigration("", "fhu_core")))
		must(t, "Up", plain.Up(ctx))
		for _, stmt := range []string{
			"ALTER TABLE _migrations ADD COLUMN group_name TEXT NOT NULL DEFAULT ''",
			"UPDATE _migrations SET dirty = TRUE",
		} {
			_, err := db.Exec(stmt)
			must(t, stmt, err)
		}

		must(t, "Force of the dirty version", plain.Force(ctx, 1, true))
		must(t, "Force of a new version", plain.Force(ctx, 2, true))
		must(t, "Up after Force", plain.Up(ctx))
		st, err := plain.Status(ctx)
		must(t, "Status", err)
		if len(st.Applied) != 2 || st.Applied[0].Dirty || st.Applied[1].Name != "forced" {
			t.Fatalf("applied = %+v, want a clean version 1 and a forced version 2", st.Applied)
		}
		if _, err := db.Exec("INSERT INTO _migrations (group_name, version) VALUES ('kb', 1)"); err == nil {
			t.Fatal("Force changed the key of the table")
		}
	})
}

func pgMigrator(t *testing.T, db *sql.DB) *migrate.Migrator {
	t.Helper()
	return migrate.New(db, migrate.WithDialect(migrate.DialectPostgres))
}

func tableExists(t *testing.T, db *sql.DB, name string) bool {
	t.Helper()
	var reg sql.NullString
	if err := db.QueryRow("SELECT to_regclass($1)", name).Scan(&reg); err != nil {
		t.Fatalf("to_regclass(%s): %v", name, err)
	}
	return reg.Valid
}

func TestPG_UpAppliesAndStatus(t *testing.T) {
	db := pgtest.DB(t)
	m := pgMigrator(t, db)
	m.Register(migrate.Migration{Version: 1, Name: "users", Up: "CREATE TABLE users (id BIGSERIAL PRIMARY KEY, name TEXT)", Down: "DROP TABLE users"})
	m.Register(migrate.Migration{Version: 2, Name: "email", Up: "ALTER TABLE users ADD COLUMN email TEXT", Down: "ALTER TABLE users DROP COLUMN email"})

	if err := m.Up(context.Background()); err != nil {
		t.Fatalf("Up: %v", err)
	}
	if !tableExists(t, db, "users") {
		t.Fatal("users table not created on real PG")
	}
	var hasEmail bool
	if err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name='users' AND column_name='email')`).Scan(&hasEmail); err != nil {
		t.Fatal(err)
	}
	if !hasEmail {
		t.Fatal("email column not added")
	}
	st, err := m.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if len(st.Applied) != 2 || len(st.Pending) != 0 {
		t.Fatalf("status: applied=%d pending=%d, want 2/0", len(st.Applied), len(st.Pending))
	}
}

func TestPG_UpIsIdempotent(t *testing.T) {
	db := pgtest.DB(t)
	m := pgMigrator(t, db)
	m.Register(migrate.Migration{Version: 1, Name: "t1", Up: "CREATE TABLE t1 (id INT)", Down: "DROP TABLE t1"})
	ctx := context.Background()
	if err := m.Up(ctx); err != nil {
		t.Fatalf("Up #1: %v", err)
	}
	if err := m.Up(ctx); err != nil {
		t.Fatalf("Up #2 (should be no-op): %v", err)
	}
	st, _ := m.Status(ctx)
	if len(st.Applied) != 1 {
		t.Fatalf("applied=%d, want 1 after idempotent up", len(st.Applied))
	}
}

func TestPG_DownRollsBack(t *testing.T) {
	db := pgtest.DB(t)
	m := pgMigrator(t, db)
	m.Register(migrate.Migration{Version: 1, Name: "a", Up: "CREATE TABLE a (id INT)", Down: "DROP TABLE a"})
	m.Register(migrate.Migration{Version: 2, Name: "b", Up: "CREATE TABLE b (id INT)", Down: "DROP TABLE b"})
	ctx := context.Background()
	if err := m.Up(ctx); err != nil {
		t.Fatalf("Up: %v", err)
	}
	if err := m.Down(ctx, 1); err != nil {
		t.Fatalf("Down 1: %v", err)
	}
	if tableExists(t, db, "b") {
		t.Fatal("table b should have been rolled back")
	}
	if !tableExists(t, db, "a") {
		t.Fatal("table a should remain after rolling back only the last migration")
	}
	st, _ := m.Status(ctx)
	if len(st.Applied) != 1 || len(st.Pending) != 1 {
		t.Fatalf("status after down: applied=%d pending=%d, want 1/1", len(st.Applied), len(st.Pending))
	}
	// Roll back the rest.
	if err := m.Down(ctx, 5); err != nil { // clamps to applied count
		t.Fatalf("Down all: %v", err)
	}
	if tableExists(t, db, "a") {
		t.Fatal("table a should be gone after full rollback")
	}
}

func TestPG_ChecksumDriftBlocks(t *testing.T) {
	db := pgtest.DB(t)
	ctx := context.Background()
	m1 := pgMigrator(t, db)
	m1.Register(migrate.Migration{Version: 1, Name: "c", Up: "CREATE TABLE c (id INT)", Down: "DROP TABLE c"})
	if err := m1.Up(ctx); err != nil {
		t.Fatalf("initial Up: %v", err)
	}
	// A fresh migrator with the SAME version but MUTATED Up SQL. An
	// already-applied migration was edited. The runner must refuse.
	m2 := pgMigrator(t, db)
	m2.Register(migrate.Migration{Version: 1, Name: "c", Up: "CREATE TABLE c (id BIGINT, extra TEXT)", Down: "DROP TABLE c"})
	err := m2.Up(ctx)
	var mism *migrate.ChecksumMismatchError
	if !errors.As(err, &mism) {
		t.Fatalf("expected ChecksumMismatchError on drift, got %v", err)
	}
	if mism.Version != 1 {
		t.Fatalf("drift reported version %d, want 1", mism.Version)
	}
}

func TestPG_DirtyStateBlocksUntilForce(t *testing.T) {
	db := pgtest.DB(t)
	ctx := context.Background()
	m := pgMigrator(t, db)
	// NoTransaction: the runner marks the row dirty BEFORE running and only
	// clears it on success. A statement that fails mid-way (after a partial
	// effect, since there's no surrounding tx) leaves the DB dirty, exactly
	// the hazard NoTransaction documents.
	m.Register(migrate.Migration{
		Version:       1,
		Name:          "halfbad",
		Up:            "CREATE TABLE half (id INT); SELECT this_is_not_valid_sql;",
		Down:          "DROP TABLE IF EXISTS half",
		NoTransaction: true,
	})
	if err := m.Up(ctx); err == nil {
		t.Fatal("expected the failing NoTransaction migration to error")
	}
	// A subsequent run refuses to proceed until reconciled.
	m2 := pgMigrator(t, db)
	m2.Register(migrate.Migration{Version: 1, Name: "halfbad", Up: "SELECT 1", Down: "SELECT 1", NoTransaction: true})
	if err := m2.Up(ctx); !errors.Is(err, migrate.ErrDirty) {
		t.Fatalf("expected ErrDirty before Force, got %v", err)
	}
	// Operator reconciles and Forces the version off, clearing the dirty block.
	if err := m2.Force(ctx, 1, false); err != nil {
		t.Fatalf("Force off: %v", err)
	}
	st, err := m2.Status(ctx)
	if err != nil {
		t.Fatalf("Status after Force: %v", err)
	}
	if len(st.Applied) != 0 {
		t.Fatalf("expected 0 applied after Force-off, got %d", len(st.Applied))
	}
	// And now a clean re-apply works.
	if err := m2.Up(ctx); err != nil {
		t.Fatalf("re-Up after reconcile: %v", err)
	}
}

func TestPG_NoTransactionConcurrentIndex(t *testing.T) {
	db := pgtest.DB(t)
	ctx := context.Background()
	m := pgMigrator(t, db)
	m.Register(migrate.Migration{Version: 1, Name: "tbl", Up: "CREATE TABLE widgets (id INT, name TEXT)", Down: "DROP TABLE widgets"})
	// CREATE INDEX CONCURRENTLY cannot run inside a transaction block; it only
	// succeeds because NoTransaction runs it on a bare connection. This is the
	// canonical proof that the escape hatch actually escapes the tx.
	m.Register(migrate.Migration{
		Version:       2,
		Name:          "idx",
		Up:            "CREATE INDEX CONCURRENTLY widgets_name_idx ON widgets (name)",
		Down:          "DROP INDEX CONCURRENTLY widgets_name_idx",
		NoTransaction: true,
	})
	if err := m.Up(ctx); err != nil {
		t.Fatalf("Up with CONCURRENTLY index (NoTransaction): %v", err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pg_indexes WHERE indexname='widgets_name_idx'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("CONCURRENTLY index not created via NoTransaction path")
	}
}

// Two statements sent in one Exec reach Postgres as one simple-query
// message, which it runs as one implicit transaction: the second CREATE
// INDEX CONCURRENTLY failed with "cannot run inside a transaction block"
// and left the migration dirty (2026-10-27 M10). Each statement runs on
// its own now, Up and Down.
func TestPG_NoTxRunsEachStatement(t *testing.T) {
	db := pgtest.DB(t)
	ctx := context.Background()
	m := pgMigrator(t, db)
	m.Register(migrate.Migration{Version: 1, Name: "tbl", Up: "CREATE TABLE widgets (id INT, name TEXT, code TEXT)", Down: "DROP TABLE widgets"})
	m.Register(migrate.Migration{
		Version: 2,
		Name:    "idx",
		Up: `-- two indexes; a ; in a comment is no boundary
CREATE INDEX CONCURRENTLY widgets_name_idx ON widgets (name);
CREATE INDEX CONCURRENTLY widgets_code_idx ON widgets (code) WHERE code <> ';';`,
		Down:          "DROP INDEX CONCURRENTLY widgets_name_idx; DROP INDEX CONCURRENTLY widgets_code_idx;",
		NoTransaction: true,
	})
	if err := m.Up(ctx); err != nil {
		t.Fatalf("Up: %v", err)
	}
	count := func() int {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM pg_indexes WHERE indexname IN ('widgets_name_idx', 'widgets_code_idx')`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(); n != 2 {
		t.Fatalf("%d of 2 indexes created", n)
	}
	if err := m.Down(ctx, 1); err != nil {
		t.Fatalf("Down: %v", err)
	}
	if n := count(); n != 0 {
		t.Fatalf("%d indexes left after Down", n)
	}
}

func TestPG_ForceBaseline(t *testing.T) {
	db := pgtest.DB(t)
	ctx := context.Background()
	m := pgMigrator(t, db)
	m.Register(migrate.Migration{Version: 1, Name: "legacy", Up: "CREATE TABLE legacy (id INT)", Down: "DROP TABLE legacy"})
	// Baseline: mark applied WITHOUT running (the table already exists in a
	// legacy DB we're adopting).
	if err := m.Force(ctx, 1, true); err != nil {
		t.Fatalf("Force baseline: %v", err)
	}
	if tableExists(t, db, "legacy") {
		t.Fatal("Force(applied=true) must NOT execute the migration SQL")
	}
	st, _ := m.Status(ctx)
	if len(st.Applied) != 1 || len(st.Pending) != 0 {
		t.Fatalf("status after baseline: applied=%d pending=%d, want 1/0", len(st.Applied), len(st.Pending))
	}
}

func TestPG_AdvisoryLockSerializesDeployers(t *testing.T) {
	// Two independent connections to the SAME Postgres database (advisory locks
	// are database-global, not schema-scoped) model two rolling-deploy replicas
	// racing to migrate. WithAdvisoryLock must serialize them.
	dbA := pgtest.DB(t)
	dbB := pgtest.DB(t)
	ctx := context.Background()

	var mu sync.Mutex
	var inside int32
	var maxConcurrent int32
	crit := func(_ *sql.Conn) error {
		mu.Lock()
		inside++
		if inside > maxConcurrent {
			maxConcurrent = inside
		}
		mu.Unlock()
		time.Sleep(120 * time.Millisecond)
		mu.Lock()
		inside--
		mu.Unlock()
		return nil
	}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, d := range []*sql.DB{dbA, dbB} {
		wg.Add(1)
		go func(i int, d *sql.DB) {
			defer wg.Done()
			errs[i] = migrate.WithAdvisoryLock(ctx, d, migrate.DialectPostgres, crit)
		}(i, d)
	}
	wg.Wait()
	for i, e := range errs {
		if e != nil {
			t.Fatalf("deployer %d: %v", i, e)
		}
	}
	if maxConcurrent != 1 {
		t.Fatalf("advisory lock did not serialize: max concurrent critical sections = %d, want 1", maxConcurrent)
	}
}

func pgConnFactory(t *testing.T, dsn string) func() *sql.DB {
	return func() *sql.DB {
		d, err := sql.Open("postgres", dsn)
		if err != nil {
			t.Fatal(err)
		}
		d.SetMaxOpenConns(1)
		return d
	}
}

// #32: a panic inside the locked fn must still release the advisory lock; a
// subsequent acquire must not hang.
func TestPG_LockReleasedAfterPanic(t *testing.T) {
	db := pgtest.DB(t)
	func() {
		defer func() { _ = recover() }()
		_ = migrate.WithAdvisoryLock(context.Background(), db, migrate.DialectPostgres, func(_ *sql.Conn) error {
			panic("boom in migration")
		})
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ran := false
	err := migrate.WithAdvisoryLock(ctx, db, migrate.DialectPostgres, func(_ *sql.Conn) error { ran = true; return nil })
	if err != nil || !ran {
		t.Fatalf("advisory lock was wedged after a panic: err=%v ran=%v", err, ran)
	}
}

// #32: a waiter actually ACQUIRES the lock once the holder releases (positive
// resolution of contention, not only cancellation).
func TestPG_LockAcquiredAfterHolderReleases(t *testing.T) {
	dbHold := pgtest.DB(t)
	dbWait := pgtest.DB(t)
	holding := make(chan struct{})
	release := make(chan struct{})
	go func() {
		_ = migrate.WithAdvisoryLock(context.Background(), dbHold, migrate.DialectPostgres, func(_ *sql.Conn) error {
			close(holding)
			<-release
			return nil
		})
	}()
	<-holding

	acquired := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		acquired <- migrate.WithAdvisoryLock(ctx, dbWait, migrate.DialectPostgres, func(_ *sql.Conn) error { return nil })
	}()
	time.Sleep(200 * time.Millisecond) // let the waiter start polling
	close(release)
	select {
	case err := <-acquired:
		if err != nil {
			t.Fatalf("waiter failed to acquire after release: %v", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("waiter never acquired after the holder released (poll loop stuck)")
	}
}

// #32: acquiring the lock with an already-cancelled context fails fast and
// does not run the protected fn.
func TestPG_LockAcquireFailsOnCancelledCtx(t *testing.T) {
	db := pgtest.DB(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ran := false
	err := migrate.WithAdvisoryLock(ctx, db, migrate.DialectPostgres, func(_ *sql.Conn) error { ran = true; return nil })
	if err == nil {
		t.Fatal("expected an error acquiring the lock with a cancelled context")
	}
	if ran {
		t.Fatal("protected fn must not run when the lock can't be acquired")
	}
}

// #33: two deployers carrying DIFFERENT migration sets ({1,2,3} and {1,2}),
// the real mixed-code rolling deploy, converge with every migration applied
// exactly once.
func TestPG_ConcurrentMixedVersionSetsUp(t *testing.T) {
	dsn := pgtest.FreshDatabaseDSN(t)
	newDB := pgConnFactory(t, dsn)
	deployer := func(versions ...int) error {
		d := newDB()
		defer d.Close()
		m := migrate.New(d, migrate.WithDialect(migrate.DialectPostgres))
		for _, v := range versions {
			m.Register(migrate.Migration{Version: uint64(v), Name: fmt.Sprintf("m%d", v),
				Up: fmt.Sprintf("CREATE TABLE mv%d (id int)", v), Down: fmt.Sprintf("DROP TABLE mv%d", v)})
		}
		return m.Up(context.Background())
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(2)
	go func() { defer wg.Done(); errs[0] = deployer(1, 2, 3) }()
	go func() { defer wg.Done(); errs[1] = deployer(1, 2) }()
	wg.Wait()
	for i, e := range errs {
		if e != nil {
			t.Fatalf("mixed-set deployer %d: %v", i, e)
		}
	}
	d := newDB()
	defer d.Close()
	var n int
	if err := d.QueryRow("SELECT COUNT(*) FROM _migrations").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("_migrations=%d, want 3 (1,2,3 each applied once)", n)
	}
	for _, v := range []int{1, 2, 3} {
		var reg sql.NullString
		if err := d.QueryRow(fmt.Sprintf("SELECT to_regclass('mv%d')", v)).Scan(&reg); err != nil {
			t.Fatal(err)
		}
		if !reg.Valid {
			t.Fatalf("table mv%d missing after mixed-set deploy", v)
		}
	}
}

// #33: many deployers race; the set is applied exactly once with no deadlock.
func TestPG_ManyConcurrentDeployersExactlyOnce(t *testing.T) {
	dsn := pgtest.FreshDatabaseDSN(t)
	newDB := pgConnFactory(t, dsn)
	const N = 8
	migs := []migrate.Migration{
		{Version: 1, Name: "a", Up: "CREATE TABLE many_a (id int)", Down: "DROP TABLE many_a"},
		{Version: 2, Name: "b", Up: "CREATE TABLE many_b (id int)", Down: "DROP TABLE many_b"},
		{Version: 3, Name: "c", Up: "CREATE TABLE many_c (id int)", Down: "DROP TABLE many_c"},
	}
	var wg sync.WaitGroup
	errs := make([]error, N)
	for i := range N {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			d := newDB()
			defer d.Close()
			m := migrate.New(d, migrate.WithDialect(migrate.DialectPostgres))
			for _, mg := range migs {
				m.Register(mg)
			}
			errs[i] = m.Up(context.Background())
		}(i)
	}
	wg.Wait()
	for i, e := range errs {
		if e != nil {
			t.Fatalf("deployer %d of %d failed: %v", i, N, e)
		}
	}
	d := newDB()
	defer d.Close()
	var n int
	if err := d.QueryRow("SELECT COUNT(*) FROM _migrations").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("_migrations=%d, want 3 after %d concurrent deployers", n, N)
	}
}

// #33: an Up and a Down racing both complete and leave the tracking table
// consistent with the actual tables (every recorded version has its table).
func TestPG_ConcurrentUpAndDownConsistent(t *testing.T) {
	dsn := pgtest.FreshDatabaseDSN(t)
	newDB := pgConnFactory(t, dsn)
	mk := func(v int) migrate.Migration {
		return migrate.Migration{Version: uint64(v), Name: fmt.Sprintf("c%d", v),
			Up: fmt.Sprintf("CREATE TABLE ct%d (id int)", v), Down: fmt.Sprintf("DROP TABLE ct%d", v)}
	}
	// Seed 1,2.
	seed := newDB()
	ms := migrate.New(seed, migrate.WithDialect(migrate.DialectPostgres))
	ms.Register(mk(1))
	ms.Register(mk(2))
	if err := ms.Up(context.Background()); err != nil {
		t.Fatalf("seed: %v", err)
	}
	seed.Close()

	var wg sync.WaitGroup
	wg.Add(2)
	var upErr, downErr error
	go func() {
		defer wg.Done()
		d := newDB()
		defer d.Close()
		m := migrate.New(d, migrate.WithDialect(migrate.DialectPostgres))
		m.Register(mk(1))
		m.Register(mk(2))
		m.Register(mk(3))
		upErr = m.Up(context.Background())
	}()
	go func() {
		defer wg.Done()
		d := newDB()
		defer d.Close()
		m := migrate.New(d, migrate.WithDialect(migrate.DialectPostgres))
		// B knows the full set so it can roll back whatever is currently
		// highest, regardless of who wins the race.
		m.Register(mk(1))
		m.Register(mk(2))
		m.Register(mk(3))
		downErr = m.Down(context.Background(), 1)
	}()
	wg.Wait()
	if upErr != nil || downErr != nil {
		t.Fatalf("concurrent Up/Down errored: up=%v down=%v", upErr, downErr)
	}
	// Invariant: every recorded version's table exists; no orphan tracking rows.
	// Drain the version list FIRST (the pool is MaxOpenConns(1); querying inside
	// an open result set would deadlock on the single connection).
	d := newDB()
	defer d.Close()
	rows, err := d.Query("SELECT version FROM _migrations ORDER BY version")
	if err != nil {
		t.Fatal(err)
	}
	var versions []int
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		versions = append(versions, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate rows: %v", err)
	}
	rows.Close()
	for _, v := range versions {
		var reg sql.NullString
		if err := d.QueryRow(fmt.Sprintf("SELECT to_regclass('ct%d')", v)).Scan(&reg); err != nil {
			t.Fatal(err)
		}
		if !reg.Valid {
			t.Fatalf("INVARIANT VIOLATED: version %d is recorded applied but table ct%d does not exist", v, v)
		}
	}
}

// #34: a NoTransaction CREATE UNIQUE INDEX CONCURRENTLY that fails on duplicate
// data leaves a genuine half-migration (an INVALID index) + a dirty row that
// blocks all further runs, then the operator reconciles and resumes.
func TestPG_NoTxInvalidIndexThenReconcile(t *testing.T) {
	db := pgtest.DB(t)
	ctx := context.Background()
	base := migrate.New(db, migrate.WithDialect(migrate.DialectPostgres))
	base.Register(migrate.Migration{Version: 1, Name: "dups", Up: "CREATE TABLE dups (val int)", Down: "DROP TABLE dups"})
	if err := base.Up(ctx); err != nil {
		t.Fatalf("seed table: %v", err)
	}
	if _, err := db.Exec("INSERT INTO dups (val) VALUES (1),(1)"); err != nil { // duplicate -> unique index will fail
		t.Fatal(err)
	}

	m := migrate.New(db, migrate.WithDialect(migrate.DialectPostgres))
	m.Register(migrate.Migration{Version: 1, Name: "dups", Up: "CREATE TABLE dups (val int)", Down: "DROP TABLE dups"})
	m.Register(migrate.Migration{
		Version: 2, Name: "uidx",
		Up:            "CREATE UNIQUE INDEX CONCURRENTLY dups_val_uidx ON dups (val)",
		Down:          "DROP INDEX CONCURRENTLY IF EXISTS dups_val_uidx",
		NoTransaction: true,
	})
	if err := m.Up(ctx); err == nil {
		t.Fatal("expected the unique CONCURRENTLY index to fail on duplicate data")
	}
	// A genuine half-migration: an INVALID index now exists.
	var invalidExists bool
	if err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM pg_index i JOIN pg_class c ON c.oid=i.indexrelid WHERE c.relname='dups_val_uidx' AND NOT i.indisvalid)`).Scan(&invalidExists); err != nil {
		t.Fatal(err)
	}
	if !invalidExists {
		t.Fatal("expected an INVALID leftover index from the failed CONCURRENTLY build")
	}
	// Dirty blocks further runs.
	if err := m.Up(ctx); !errors.Is(err, migrate.ErrDirty) {
		t.Fatalf("expected ErrDirty after the half-applied NoTransaction migration, got %v", err)
	}
	// Operator reconciles: drop the invalid index, remove the duplicate, force
	// the version off, then re-run cleanly.
	if _, err := db.Exec("DROP INDEX IF EXISTS dups_val_uidx"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DELETE FROM dups WHERE val = 1"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO dups (val) VALUES (1)"); err != nil { // now unique-able
		t.Fatal(err)
	}
	if err := m.Force(ctx, 2, false); err != nil {
		t.Fatalf("force off: %v", err)
	}
	if err := m.Up(ctx); err != nil {
		t.Fatalf("clean re-run after reconcile: %v", err)
	}
	var valid bool
	if err := db.QueryRow(`SELECT i.indisvalid FROM pg_index i JOIN pg_class c ON c.oid=i.indexrelid WHERE c.relname='dups_val_uidx'`).Scan(&valid); err != nil {
		t.Fatalf("index should exist and be valid after reconcile: %v", err)
	}
	if !valid {
		t.Fatal("re-run should have produced a VALID index")
	}
}

// #34: alternative reconcile: the operator decides the half-migrated state is
// acceptable and Force-marks it applied (clearing dirty); the next run no-ops.
func TestPG_NoTxDirtyThenForceApplied(t *testing.T) {
	db := pgtest.DB(t)
	ctx := context.Background()
	m := migrate.New(db, migrate.WithDialect(migrate.DialectPostgres))
	m.Register(migrate.Migration{Version: 1, Name: "wedge", Up: "SELECT nope_no_function()", Down: "SELECT 1", NoTransaction: true})
	if err := m.Up(ctx); err == nil {
		t.Fatal("expected failure")
	}
	if err := m.Force(ctx, 1, true); err != nil {
		t.Fatalf("force applied: %v", err)
	}
	st, _ := m.Status(ctx)
	for _, rec := range st.Applied {
		if rec.Version == 1 && rec.Dirty {
			t.Fatal("Force(applied=true) must clear the dirty flag")
		}
	}
	if err := m.Up(ctx); err != nil {
		t.Fatalf("Up after force-applied should be a clean no-op: %v", err)
	}
}

// #35: a transactional Up cancelled by context rolls back fully: no table, and
// NOT dirty (transactional migrations are atomic).
func TestPG_CtxTimeoutDuringTxUpRollsBackClean(t *testing.T) {
	db := pgtest.DB(t)
	m := migrate.New(db, migrate.WithDialect(migrate.DialectPostgres))
	m.Register(migrate.Migration{Version: 1, Name: "slowtx", Up: "CREATE TABLE slow_tx (id int); SELECT pg_sleep(5)", Down: "DROP TABLE slow_tx"})
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()
	if err := m.Up(ctx); err == nil {
		t.Fatal("expected the Up to be cancelled by the context")
	}
	// The cancelled conn is recycled; search_path survives (set via DSN options),
	// so this resolves in the test schema.
	var reg sql.NullString
	if err := db.QueryRow("SELECT to_regclass('slow_tx')").Scan(&reg); err != nil {
		t.Fatalf("inspect after cancel: %v", err)
	}
	if reg.Valid {
		t.Fatal("transactional Up must roll back its table on context cancellation")
	}
	// And it left nothing applied or dirty (atomic).
	st, err := m.Status(context.Background())
	if err != nil {
		t.Fatalf("status after cancel: %v", err)
	}
	if len(st.Applied) != 0 {
		t.Fatalf("transactional ctx-cancel should leave 0 applied (not dirty), got %d", len(st.Applied))
	}
}

// #35: a NoTransaction Up cancelled by context leaves the migration dirty
// (the dirty row was committed before the DDL, and there is no transaction to
// undo it).
func TestPG_CtxCancelDuringNoTxUpLeavesDirty(t *testing.T) {
	db := pgtest.DB(t)
	m := migrate.New(db, migrate.WithDialect(migrate.DialectPostgres))
	m.Register(migrate.Migration{Version: 1, Name: "slownt", Up: "SELECT pg_sleep(5)", Down: "SELECT 1", NoTransaction: true})
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()
	_ = m.Up(ctx)
	m2 := migrate.New(db, migrate.WithDialect(migrate.DialectPostgres))
	m2.Register(migrate.Migration{Version: 1, Name: "slownt", Up: "SELECT 1", Down: "SELECT 1", NoTransaction: true})
	if err := m2.Up(context.Background()); !errors.Is(err, migrate.ErrDirty) {
		t.Fatalf("a cancelled NoTransaction Up should leave the DB dirty, got %v", err)
	}
}
