package migrate

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func seqOrder(t *testing.T, db *sql.DB) []string {
	t.Helper()
	return sqltest.Column(t, db, "SELECT who FROM seq ORDER BY id")
}

func pkColumns(t *testing.T, db *sql.DB) []string {
	t.Helper()
	return sqltest.Column(t, db, "SELECT name FROM pragma_table_info('_migrations') WHERE pk > 0 ORDER BY pk")
}

func forceGroups(group bool, g string) []string {
	if group {
		return []string{g}
	}
	return nil
}

func expectCreateTableGA(mock sqlmock.Sqlmock) {
	mock.ExpectExec("CREATE TABLE IF NOT EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`ADD COLUMN IF NOT EXISTS "checksum"`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`ADD COLUMN IF NOT EXISTS "dirty"`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`ADD COLUMN IF NOT EXISTS "group_name"`).WillReturnResult(sqlmock.NewResult(0, 0))
}

func expectPKComposite(mock sqlmock.Sqlmock) {
	mock.ExpectQuery("pg_index").WillReturnRows(sqlmock.NewRows([]string{"attname"}).AddRow("group_name").AddRow("version"))
}

func expectAppliedGA(mock sqlmock.Sqlmock, rows *sqlmock.Rows) {
	if rows == nil {
		rows = sqlmock.NewRows([]string{"version", "name", "applied_at", "checksum", "dirty", "group_name"})
	}
	mock.ExpectQuery("checksum, dirty, group_name").WillReturnRows(rows)
}

func expectMigrationUpGA(mock sqlmock.Sqlmock, group string, version uint64, upSQL string) {
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta(upSQL)).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("group_name, version, name, applied_at, checksum, dirty").
		WithArgs(group, version, sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
}

func gaAppliedRow(v uint64, name, group string) *sqlmock.Rows {
	return sqlmock.NewRows([]string{"version", "name", "applied_at", "checksum", "dirty", "group_name"}).
		AddRow(v, name, time.Now().UTC(), "", false, group)
}

func expectCreateTableGASQLite(mock sqlmock.Sqlmock) {
	mock.ExpectExec("CREATE TABLE IF NOT EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`ADD COLUMN "checksum"`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`ADD COLUMN "dirty"`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`ADD COLUMN "group_name"`).WillReturnResult(sqlmock.NewResult(0, 0))
}

func gaSQLiteRebuildPreamble(mock sqlmock.Sqlmock) {
	expectCreateTableGASQLite(mock)
	mock.ExpectQuery("pragma_table_info").WillReturnRows(sqlmock.NewRows([]string{"name"}).AddRow("version"))
}

func TestChecksum_DriftDetected(t *testing.T) {
	m1, db := newSQLiteMigrator(t)
	ctx := context.Background()
	m1.Register(Migration{Version: 1, Name: "create", Up: "CREATE TABLE t1 (id INTEGER)", Down: "DROP TABLE t1"})
	if err := m1.Up(ctx); err != nil {
		t.Fatal(err)
	}
	m2 := New(db, WithDialect(DialectSQLite))
	m2.Register(Migration{Version: 1, Name: "create", Up: "CREATE TABLE t1 (id INTEGER, extra INTEGER)", Down: "DROP TABLE t1"})
	var cm *ChecksumMismatchError
	if err := m2.Up(ctx); !errors.As(err, &cm) || cm.Version != 1 {
		t.Fatalf("got %v", err)
	}
}

func TestChecksum_NoFalsePositiveOnLegacyRow(t *testing.T) {
	m, db := newSQLiteMigrator(t)
	ctx := context.Background()
	if err := m.CreateMigrationsTable(ctx); err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `INSERT INTO _migrations (version, name, checksum) VALUES (1, 'legacy', '')`)
	m.Register(Migration{Version: 1, Name: "legacy", Up: "SELECT 1"})
	if err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestNoTransaction_Success(t *testing.T) {
	m, db := newSQLiteMigrator(t)
	m.Register(Migration{Version: 1, Name: "nt", Up: "CREATE TABLE nt (id INTEGER)", Down: "DROP TABLE nt", NoTransaction: true})
	if err := m.Up(context.Background()); err != nil || !tableExists(t, db, "nt") {
		t.Fatalf("Up: %v", err)
	}
	var dirty bool
	if err := db.QueryRow("SELECT dirty FROM _migrations WHERE version = 1").Scan(&dirty); err != nil || dirty {
		t.Fatalf("dirty=%v err=%v", dirty, err)
	}
}

func TestNoTransaction_FailureLeavesDirtyAndBlocks(t *testing.T) {
	m, db := newSQLiteMigrator(t)
	ctx := context.Background()
	m.Register(Migration{Version: 1, Name: "halfway", Up: "CREATE TABLE half (id INTEGER); INSERT INTO does_not_exist VALUES (1)", Down: "DROP TABLE half", NoTransaction: true})
	if m.Up(ctx) == nil {
		t.Fatal("expected failure")
	}
	var dirty bool
	if err := db.QueryRow("SELECT dirty FROM _migrations WHERE version = 1").Scan(&dirty); err != nil || !dirty {
		t.Fatalf("dirty=%v err=%v", dirty, err)
	}
	if !errors.Is(m.Up(ctx), ErrDirty) || !errors.Is(m.Down(ctx, 1), ErrDirty) {
		t.Fatal("expected ErrDirty on Up and Down")
	}
	if err := m.Force(ctx, 1, true); err != nil {
		t.Fatal(err)
	}
	if err := m.Up(ctx); err != nil {
		t.Fatalf("Up after Force: %v", err)
	}
}

func TestForce_Baseline(t *testing.T) {
	m, db := newSQLiteMigrator(t)
	ctx := context.Background()
	m.Register(Migration{Version: 1, Name: "create_z", Up: "CREATE TABLE z (id INTEGER)", Down: "DROP TABLE z"})
	if err := m.Force(ctx, 1, true); err != nil || tableExists(t, db, "z") {
		t.Fatalf("Force baseline failed: %v", err)
	}
	if st, err := m.Status(ctx); err != nil || len(st.Applied) != 1 || st.Applied[0].Version != 1 || len(st.Pending) != 0 {
		t.Fatalf("st=%+v err=%v", st, err)
	}
	if err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestForce_NotAppliedRemovesRow(t *testing.T) {
	m, _ := newSQLiteMigrator(t)
	ctx := context.Background()
	m.Register(Migration{Version: 1, Name: "create_q", Up: "CREATE TABLE q (id INTEGER)", Down: "DROP TABLE q"})
	if err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	if err := m.Force(ctx, 1, false); err != nil {
		t.Fatal(err)
	}
	if st, err := m.Status(ctx); err != nil || len(st.Applied) != 0 || len(st.Pending) != 1 {
		t.Fatalf("st=%+v err=%v", st, err)
	}
}

func TestBackfillTrackingColumns(t *testing.T) {
	m, db := newSQLiteMigrator(t)
	mustExec(t, db, `CREATE TABLE _migrations (version BIGINT NOT NULL PRIMARY KEY, name TEXT NOT NULL DEFAULT '', applied_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP)`)
	m.Register(Migration{Version: 1, Name: "c", Up: "CREATE TABLE c (id INTEGER)", Down: "DROP TABLE c"})
	if err := m.Up(context.Background()); err != nil {
		t.Fatal(err)
	}
	var checksum string
	var dirty bool
	if err := db.QueryRow("SELECT checksum, dirty FROM _migrations WHERE version = 1").Scan(&checksum, &dirty); err != nil || checksum == "" || dirty {
		t.Fatalf("checksum=%q dirty=%v err=%v", checksum, dirty, err)
	}
}

func TestParseNoTransactionDirective(t *testing.T) {
	m, _ := newSQLiteMigrator(t)
	src := "-- +migrate Version 5\n-- +migrate Name concurrent_index\n-- +migrate NoTransaction\n-- +migrate Up\nCREATE INDEX CONCURRENTLY idx_x ON t (x);\n-- +migrate Down\nDROP INDEX idx_x;"
	if err := m.RegisterFromReader(strings.NewReader(src)); err != nil || len(m.migrations) != 1 || !m.migrations[0].NoTransaction {
		t.Fatalf("parse failed: %v %+v", err, m.migrations)
	}
}

func TestParseGroupDirective(t *testing.T) {
	m, _ := newSQLiteMigrator(t)
	if err := m.RegisterFromReader(strings.NewReader("-- +migrate Version 1\n-- +migrate Name kb\n-- +migrate Group knowledge\n-- +migrate Up\nCREATE TABLE kb (id INTEGER);")); err != nil || m.migrations[0].Group != "knowledge" {
		t.Fatalf("got %v %+v", err, m.migrations)
	}
}

func TestParseInvalidGroupName(t *testing.T) {
	m, _ := newSQLiteMigrator(t)
	if m.RegisterFromReader(strings.NewReader("-- +migrate Version 1\n-- +migrate Group bad name!\n-- +migrate Up\nSELECT 1;")) == nil {
		t.Fatal("expected error")
	}
}

func TestParseNoGroupIsDefault(t *testing.T) {
	m, _ := newSQLiteMigrator(t)
	if err := m.RegisterFromReader(strings.NewReader("-- +migrate Version 1\n-- +migrate Name plain\n-- +migrate Up\nSELECT 1;")); err != nil || m.migrations[0].Group != "" {
		t.Fatalf("got %v %+v", err, m.migrations)
	}
}

func TestRegisterDupGroupVerRejected(t *testing.T) {
	m, _ := newSQLiteMigrator(t)
	mustReg(t, m, Migration{Group: "knowledge", Version: 1, Name: "a", Up: "SELECT 1"})
	if m.Register(Migration{Group: "knowledge", Version: 1, Name: "b", Up: "SELECT 2"}) == nil {
		t.Fatal("expected duplicate error")
	}
}

func TestRegisterSameVerTwoGroups(t *testing.T) {
	m, _ := newSQLiteMigrator(t)
	mustReg(t, m, Migration{Group: "knowledge", Version: 1, Name: "kb", Up: "SELECT 1"})
	mustReg(t, m, Migration{Group: "search", Version: 1, Name: "srch", Up: "SELECT 1"})
	if len(m.migrations) != 2 {
		t.Fatalf("got %d", len(m.migrations))
	}
}

func TestRegisterInvalidGroup(t *testing.T) {
	m, _ := newSQLiteMigrator(t)
	if m.Register(Migration{Group: "bad name", Version: 1, Up: "SELECT 1"}) == nil {
		t.Fatal("expected error")
	}
}

func TestGroupUpOrdersByVersionThenGroup(t *testing.T) {
	m, db := newSQLiteMigrator(t)
	mustReg(t, m, Migration{Group: "a", Version: 1, Name: "create", Up: "CREATE TABLE seq (id INTEGER PRIMARY KEY AUTOINCREMENT, who TEXT)"})
	mustReg(t, m, Migration{Group: "b", Version: 1, Name: "b1", Up: "INSERT INTO seq (who) VALUES ('b1')"})
	mustReg(t, m, Migration{Group: "a", Version: 2, Name: "a2", Up: "INSERT INTO seq (who) VALUES ('a2')"})
	mustReg(t, m, Migration{Group: "b", Version: 2, Name: "b2", Up: "INSERT INTO seq (who) VALUES ('b2')"})
	if err := m.Up(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := seqOrder(t, db); !slices.Equal(got, []string{"b1", "a2", "b2"}) {
		t.Fatalf("seq=%v", got)
	}
}

func TestGroupUpSingleGroupLeavesOthers(t *testing.T) {
	m, _ := newSQLiteMigrator(t)
	ctx := context.Background()
	mustReg(t, m, Migration{Version: 1, Name: "core", Up: "CREATE TABLE core (id INTEGER)", Down: "DROP TABLE core"})
	mustReg(t, m, Migration{Group: "knowledge", Version: 1, Name: "kb", Up: "CREATE TABLE kb (id INTEGER)", Down: "DROP TABLE kb"})
	if err := m.Up(ctx, "knowledge"); err != nil {
		t.Fatal(err)
	}
	if st, err := m.Status(ctx); err != nil || len(st.Applied) != 1 || st.Applied[0].Group != "knowledge" || len(st.Pending) != 1 || st.Pending[0].Group != "" {
		t.Fatalf("st=%+v err=%v", st, err)
	}
}

func TestGroupUpEnableLaterAppliesPending(t *testing.T) {
	m, db := newSQLiteMigrator(t)
	ctx := context.Background()
	mustReg(t, m, Migration{Version: 1, Name: "core", Up: "CREATE TABLE core (id INTEGER)", Down: "DROP TABLE core"})
	if err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	m2 := New(db, WithDialect(DialectSQLite))
	mustReg(t, m2, Migration{Version: 1, Name: "core", Up: "CREATE TABLE core (id INTEGER)", Down: "DROP TABLE core"})
	mustReg(t, m2, Migration{Group: "knowledge", Version: 1, Name: "kb", Up: "CREATE TABLE kb (id INTEGER)", Down: "DROP TABLE kb"})
	if err := m2.Up(ctx, "knowledge"); err != nil {
		t.Fatal(err)
	}
	if st, _ := m2.Status(ctx); len(st.Applied) != 2 || len(st.Pending) != 0 {
		t.Fatalf("st=%+v", st)
	}
}

func TestGroupDownScopedToSelected(t *testing.T) {
	m, _ := newSQLiteMigrator(t)
	ctx := context.Background()
	mustReg(t, m, Migration{Version: 1, Name: "core", Up: "CREATE TABLE core (id INTEGER)", Down: "DROP TABLE core"})
	mustReg(t, m, Migration{Group: "knowledge", Version: 1, Name: "kb", Up: "CREATE TABLE kb (id INTEGER)", Down: "DROP TABLE kb"})
	mustReg(t, m, Migration{Group: "knowledge", Version: 2, Name: "kb2", Up: "CREATE TABLE kb2 (id INTEGER)", Down: "DROP TABLE kb2"})
	if err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	if err := m.Down(ctx, 1, "knowledge"); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	st, _ := m.Status(ctx)
	for _, rec := range st.Applied {
		counts[rec.Group]++
	}
	if counts[""] != 1 || counts["knowledge"] != 1 {
		t.Fatalf("counts=%v", counts)
	}
}

func TestGroupStatusScoped(t *testing.T) {
	m, _ := newSQLiteMigrator(t)
	ctx := context.Background()
	mustReg(t, m, Migration{Version: 1, Name: "core", Up: "CREATE TABLE core (id INTEGER)", Down: "DROP TABLE core"})
	mustReg(t, m, Migration{Group: "knowledge", Version: 1, Name: "kb", Up: "CREATE TABLE kb (id INTEGER)", Down: "DROP TABLE kb"})
	if err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	if st, err := m.Status(ctx, "knowledge"); err != nil || len(st.Applied) != 1 || st.Applied[0].Group != "knowledge" || len(st.Pending) != 0 {
		t.Fatalf("st=%+v err=%v", st, err)
	}
}

func TestForceZeroArgsTargetsDefault(t *testing.T) {
	m, _ := newSQLiteMigrator(t)
	ctx := context.Background()
	mustReg(t, m, Migration{Version: 1, Name: "core", Up: "CREATE TABLE core (id INTEGER)", Down: "DROP TABLE core"})
	mustReg(t, m, Migration{Group: "knowledge", Version: 1, Name: "kb", Up: "CREATE TABLE kb (id INTEGER)", Down: "DROP TABLE kb"})
	if err := m.Force(ctx, 1, true); err != nil {
		t.Fatal(err)
	}
	st, _ := m.Status(ctx)
	if len(st.Applied) != 1 || st.Applied[0].Group != "" || len(st.Pending) != 1 || st.Pending[0].Group != "knowledge" {
		t.Fatalf("st=%+v", st)
	}
}

func TestForceOneArgTargetsGroup(t *testing.T) {
	m, _ := newSQLiteMigrator(t)
	ctx := context.Background()
	mustReg(t, m, Migration{Group: "knowledge", Version: 1, Name: "kb", Up: "CREATE TABLE kb (id INTEGER)", Down: "DROP TABLE kb"})
	if err := m.Force(ctx, 1, true, "knowledge"); err != nil {
		t.Fatal(err)
	}
	if st, _ := m.Status(ctx); len(st.Applied) != 1 || st.Applied[0].Group != "knowledge" {
		t.Fatalf("st=%+v", st)
	}
}

func TestForceTwoArgsErrors(t *testing.T) {
	m, _ := newSQLiteMigrator(t)
	if m.Force(context.Background(), 1, true, "a", "b") == nil {
		t.Fatal("expected error for 2 group args")
	}
}

func TestGroupChecksumDriftDetected(t *testing.T) {
	m, db := newSQLiteMigrator(t)
	ctx := context.Background()
	mustReg(t, m, Migration{Group: "knowledge", Version: 1, Name: "kb", Up: "CREATE TABLE kb (id INTEGER)", Down: "DROP TABLE kb"})
	if err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	m2 := New(db, WithDialect(DialectSQLite))
	mustReg(t, m2, Migration{Group: "knowledge", Version: 1, Name: "kb", Up: "CREATE TABLE kb (id INTEGER, extra INTEGER)", Down: "DROP TABLE kb"})
	var cm *ChecksumMismatchError
	if err := m2.Up(ctx); !errors.As(err, &cm) || cm.Version != 1 {
		t.Fatalf("got %v", err)
	}
}

func TestGroupDirtyBlocksAndNamesGroup(t *testing.T) {
	m, _ := newSQLiteMigrator(t)
	ctx := context.Background()
	mustReg(t, m, Migration{Group: "knowledge", Version: 1, Name: "halfbad", Up: "CREATE TABLE half (id INT); SELECT this_is_not_valid_sql;", Down: "DROP TABLE IF EXISTS half", NoTransaction: true})
	if m.Up(ctx) == nil {
		t.Fatal("expected failure")
	}
	m2 := New(m.db, WithDialect(DialectSQLite))
	mustReg(t, m2, Migration{Group: "knowledge", Version: 1, Name: "halfbad", Up: "SELECT 1", Down: "SELECT 1", NoTransaction: true})
	if err := m2.Up(ctx); !errors.Is(err, ErrDirty) || !strings.Contains(err.Error(), "knowledge") {
		t.Fatalf("got %v", err)
	}
}

func TestLegacyTableUpgradedToGroups(t *testing.T) {
	m, db := newSQLiteMigrator(t)
	ctx := context.Background()
	mustReg(t, m, Migration{Version: 1, Name: "core", Up: "CREATE TABLE core (id INTEGER)", Down: "DROP TABLE core"})
	if err := m.Up(ctx); err != nil || !slices.Equal(pkColumns(t, db), []string{"version"}) {
		t.Fatalf("legacy up failed: %v", err)
	}
	mustReg(t, m, Migration{Group: "knowledge", Version: 1, Name: "kb", Up: "CREATE TABLE kb (id INTEGER)", Down: "DROP TABLE kb"})
	if err := m.Up(ctx); err != nil || !slices.Equal(pkColumns(t, db), []string{"group_name", "version"}) {
		t.Fatalf("upgrade failed: %v", err)
	}
	if st, _ := m.Status(ctx); len(st.Applied) != 2 {
		t.Fatalf("applied=%d", len(st.Applied))
	}
}

func TestLegacyTableCollisionAllowedAfterUpgrade(t *testing.T) {
	m, db := newSQLiteMigrator(t)
	ctx := context.Background()
	mustReg(t, m, Migration{Version: 1, Name: "core", Up: "CREATE TABLE core (id INTEGER)", Down: "DROP TABLE core"})
	if err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	mustReg(t, m, Migration{Group: "knowledge", Version: 1, Name: "kb", Up: "CREATE TABLE kb (id INTEGER)", Down: "DROP TABLE kb"})
	if err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM _migrations WHERE version = 1").Scan(&n); err != nil || n != 2 {
		t.Fatalf("n=%d err=%v", n, err)
	}
}

func TestDeregisteredGroupDoesNotBrickUp(t *testing.T) {
	m1, db := newSQLiteMigrator(t)
	ctx := context.Background()
	mustReg(t, m1, Migration{Version: 1, Name: "core", Up: "CREATE TABLE f1a (id INT)", Down: "DROP TABLE f1a"})
	mustReg(t, m1, Migration{Group: "knowledge", Version: 1, Name: "kb", Up: "CREATE TABLE f1b (id INT)", Down: "DROP TABLE f1b"})
	if err := m1.Up(ctx); err != nil {
		t.Fatal(err)
	}
	m2 := New(db, WithDialect(DialectSQLite))
	mustReg(t, m2, Migration{Version: 1, Name: "core", Up: "CREATE TABLE f1a (id INT)", Down: "DROP TABLE f1a"})
	st, err := m2.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(st.Applied, func(r MigrationRecord) bool { return r.Group == "knowledge" }) {
		t.Fatalf("knowledge row lost: %+v", st.Applied)
	}
	if err := m2.Up(ctx); err != nil {
		t.Fatalf("Up after de-register: %v", err)
	}
}

func TestDeregisteredGroupDoesNotShadowNewDefaultVersion(t *testing.T) {
	m1, db := newSQLiteMigrator(t)
	ctx := context.Background()
	mustReg(t, m1, Migration{Version: 1, Name: "core", Up: "CREATE TABLE f1c (id INT)", Down: "DROP TABLE f1c"})
	mustReg(t, m1, Migration{Group: "knowledge", Version: 2, Name: "kb2", Up: "CREATE TABLE f1d (id INT)", Down: "DROP TABLE f1d"})
	if err := m1.Up(ctx); err != nil {
		t.Fatal(err)
	}
	m2 := New(db, WithDialect(DialectSQLite))
	mustReg(t, m2, Migration{Version: 1, Name: "core", Up: "CREATE TABLE f1c (id INT)", Down: "DROP TABLE f1c"})
	mustReg(t, m2, Migration{Version: 2, Name: "core2", Up: "CREATE TABLE f1e (id INT)", Down: "DROP TABLE f1e"})
	if st, err := m2.Status(ctx); err != nil || len(st.Pending) != 1 || st.Pending[0].Version != 2 {
		t.Fatalf("st=%+v err=%v", st, err)
	}
	if err := m2.Up(ctx); err != nil || !tableExists(t, db, "f1e") {
		t.Fatalf("Up: %v", err)
	}
}

func TestStatusDoesNotUpgradePK(t *testing.T) {
	m, db := newSQLiteMigrator(t)
	ctx := context.Background()
	mustReg(t, m, Migration{Version: 1, Name: "core", Up: "CREATE TABLE f4a (id INT)", Down: "DROP TABLE f4a"})
	if err := m.Up(ctx); err != nil || !slices.Equal(pkColumns(t, db), []string{"version"}) {
		t.Fatalf("up failed: %v", err)
	}
	mustReg(t, m, Migration{Group: "knowledge", Version: 1, Name: "kb", Up: "CREATE TABLE f4b (id INT)", Down: "DROP TABLE f4b"})
	if _, err := m.Status(ctx); err != nil || !slices.Equal(pkColumns(t, db), []string{"version"}) {
		t.Fatalf("Status altered PK: %v", err)
	}
}

func TestRebuildSQLitePreservesGroupName(t *testing.T) {
	m, db := newSQLiteMigrator(t)
	ctx := context.Background()
	mustReg(t, m, Migration{Version: 1, Name: "core", Up: "CREATE TABLE f4c (id INT)", Down: "DROP TABLE f4c"})
	if err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `ALTER TABLE _migrations ADD COLUMN "group_name" TEXT NOT NULL DEFAULT ''`)
	mustExec(t, db, `INSERT INTO _migrations (group_name, version, name, checksum, dirty) VALUES ('custom', 2, 'manual', '', 0)`)
	mustReg(t, m, Migration{Group: "knowledge", Version: 1, Name: "kb", Up: "CREATE TABLE f4d (id INT)", Down: "DROP TABLE f4d"})
	if err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	var group string
	if err := db.QueryRow("SELECT group_name FROM _migrations WHERE name = 'manual'").Scan(&group); err != nil || group != "custom" {
		t.Fatalf("group=%q err=%v", group, err)
	}
}

func TestUpUnknownGroupErrors(t *testing.T) {
	m, _ := newSQLiteMigrator(t)
	mustReg(t, m, Migration{Version: 1, Name: "core", Up: "CREATE TABLE f5a (id INT)", Down: "DROP TABLE f5a"})
	mustReg(t, m, Migration{Group: "knowledge", Version: 1, Name: "kb", Up: "CREATE TABLE f5b (id INT)", Down: "DROP TABLE f5b"})
	if err := m.Up(context.Background(), "knowldge"); err == nil || !strings.Contains(err.Error(), "knowldge") || !strings.Contains(err.Error(), "knowledge") {
		t.Fatalf("err=%v", err)
	}
}

func TestDownUnknownGroupErrors(t *testing.T) {
	m, _ := newSQLiteMigrator(t)
	mustReg(t, m, Migration{Version: 1, Name: "core", Up: "CREATE TABLE f5c (id INT)", Down: "DROP TABLE f5c"})
	if m.Down(context.Background(), 1, "nonexistent") == nil {
		t.Fatal("expected error")
	}
}

func TestStatusUnknownGroupEmptyNotError(t *testing.T) {
	m, _ := newSQLiteMigrator(t)
	ctx := context.Background()
	mustReg(t, m, Migration{Version: 1, Name: "core", Up: "CREATE TABLE f5d (id INT)", Down: "DROP TABLE f5d"})
	if st, err := m.Status(ctx, "nope"); err != nil || len(st.Applied) != 0 || len(st.Pending) != 0 {
		t.Fatalf("st=%+v err=%v", st, err)
	}
	if _, err := m.Status(ctx, "bad name!"); err == nil {
		t.Fatal("expected syntax error")
	}
}

func TestDownNotBrickedByUnregisteredDirty(t *testing.T) {
	m, db := newSQLiteMigrator(t)
	ctx := context.Background()
	mustReg(t, m, Migration{Version: 1, Name: "core", Up: "CREATE TABLE dnb (id INT)", Down: "DROP TABLE dnb"})
	mustReg(t, m, Migration{Group: "knowledge", Version: 1, Name: "kb", Up: "CREATE TABLE dnb_kb (id INT)", Down: "DROP TABLE dnb_kb"})
	if err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `UPDATE _migrations SET dirty = 1 WHERE group_name = 'knowledge'`)
	m2 := New(db, WithDialect(DialectSQLite))
	mustReg(t, m2, Migration{Version: 1, Name: "core", Up: "CREATE TABLE dnb (id INT)", Down: "DROP TABLE dnb"})
	if err := m2.Down(ctx, 1); err != nil || tableExists(t, db, "dnb") {
		t.Fatalf("down failed: %v", err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM _migrations WHERE group_name = 'knowledge'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("knowledge rows=%d err=%v", n, err)
	}
	m3 := New(db, WithDialect(DialectSQLite))
	mustReg(t, m3, Migration{Group: "knowledge", Version: 1, Name: "kb", Up: "CREATE TABLE dnb_kb (id INT)", Down: "DROP TABLE dnb_kb"})
	if m3.Down(ctx, 1) == nil {
		t.Fatal("registered dirty group should block")
	}
}

func TestStatusNeverAddsGroupColumn(t *testing.T) {
	m, db := newSQLiteMigrator(t)
	ctx := context.Background()
	mustReg(t, m, Migration{Version: 1, Name: "core", Up: "CREATE TABLE snad (id INT)", Down: "DROP TABLE snad"})
	if err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	mustReg(t, m, Migration{Group: "knowledge", Version: 1, Name: "kb", Up: "CREATE TABLE snad_kb (id INT)", Down: "DROP TABLE snad_kb"})
	if _, err := m.Status(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('_migrations') WHERE name = 'group_name'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("group_name count=%d err=%v", n, err)
	}
}

func TestDefaultAliasSelectsDefaultGroup(t *testing.T) {
	m, db := newSQLiteMigrator(t)
	mustReg(t, m, Migration{Version: 1, Name: "core", Up: "CREATE TABLE dal (id INT)", Down: "DROP TABLE dal"})
	mustReg(t, m, Migration{Group: "knowledge", Version: 1, Name: "kb", Up: "CREATE TABLE dal_kb (id INT)", Down: "DROP TABLE dal_kb"})
	if err := m.Up(context.Background(), "default"); err != nil || !tableExists(t, db, "dal") || tableExists(t, db, "dal_kb") {
		t.Fatalf("default alias failed: %v", err)
	}
	if m.Register(Migration{Group: "default", Version: 9, Name: "bad", Up: "SELECT 1"}) == nil {
		t.Fatal(`"default" should be reserved`)
	}
}

func TestQualifiedSQLiteTrackingTableGroups(t *testing.T) {
	dir := t.TempDir()
	db := openSQLiteFile(t, filepath.Join(dir, "main.db"))
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`ATTACH DATABASE ? AS aux`, filepath.Join(dir, "attached.db")); err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `CREATE TABLE _migrations (group_name TEXT NOT NULL DEFAULT '', version BIGINT NOT NULL, PRIMARY KEY (group_name, version))`)
	ctx := context.Background()
	m := New(db, WithDialect(DialectSQLite), WithTableName("aux._migrations"))
	mustReg(t, m, Migration{Version: 1, Name: "core", Up: "CREATE TABLE core (id INTEGER)", Down: "DROP TABLE core"})
	if err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	mustReg(t, m, Migration{Group: "knowledge", Version: 1, Name: "kb", Up: "CREATE TABLE kb (id INTEGER)", Down: "DROP TABLE kb"})
	if err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	cols := sqltest.Column(t, db, `SELECT name FROM pragma_table_info('_migrations', 'aux') WHERE pk > 0 ORDER BY pk`)
	if !slices.Equal(cols, []string{"group_name", "version"}) {
		t.Fatalf("aux PK = %v", cols)
	}
	if st, err := m.Status(ctx); err != nil || len(st.Applied) != 2 {
		t.Fatalf("st=%+v err=%v", st, err)
	}
}

func checkForceRefreshesDriftedChecksum(t *testing.T, group bool) {
	t.Helper()
	ctx := context.Background()
	m1, db := newSQLiteMigrator(t)
	g := ""
	if group {
		g = "knowledge"
	}
	mustReg(t, m1, Migration{Group: g, Version: 1, Name: "one", Up: "CREATE TABLE fr1 (id INTEGER)", Down: "DROP TABLE fr1"})
	if err := m1.Up(ctx); err != nil {
		t.Fatal(err)
	}
	m2 := New(db, WithDialect(DialectSQLite))
	mustReg(t, m2, Migration{Group: g, Version: 1, Name: "one", Up: "CREATE TABLE fr1 (id INTEGER); ALTER TABLE fr1 ADD COLUMN note TEXT", Down: "DROP TABLE fr1"})
	if _, ok := m2.Up(ctx).(*ChecksumMismatchError); !ok {
		t.Fatal("expected ChecksumMismatchError")
	}
	force := func() error { return m2.Force(ctx, 1, true, forceGroups(group, g)...) }
	if err := force(); err != nil {
		t.Fatal(err)
	}
	if err := m2.Up(ctx); err != nil {
		t.Errorf("Up refused after Force: %v", err)
	}
	if group {
		_, _ = db.Exec("DELETE FROM _migrations WHERE group_name = ? AND version = 1", g)
	} else {
		_, _ = db.Exec("DELETE FROM _migrations WHERE version = 1")
	}
	if err := force(); err != nil {
		t.Fatal(err)
	}
	if err := m2.Up(ctx); err != nil {
		t.Errorf("Up after baseline Force: %v", err)
	}
}

func TestForceDoesNotRefreshDriftedChecksum(t *testing.T) {
	for _, s := range []struct {
		name  string
		group bool
	}{{"legacy table", false}, {"group-aware table", true}} {
		t.Run(s.name, func(t *testing.T) { checkForceRefreshesDriftedChecksum(t, s.group) })
	}
}

func TestForeignGroupDirtyDoesNotBlock(t *testing.T) {
	ctx := context.Background()
	m1, db := newSQLiteMigrator(t)
	mustReg(t, m1, Migration{Group: "gone", Version: 1, Name: "g1", NoTransaction: true, Up: "CREATE TABLE gone_t (id INTEGER); NOT VALID SQL"})
	if m1.Up(ctx) == nil {
		t.Fatal("expected failure")
	}
	m2 := New(db, WithDialect(DialectSQLite))
	mustReg(t, m2, Migration{Version: 1, Name: "core", Up: "CREATE TABLE fresh_t (id INTEGER)", Down: "DROP TABLE fresh_t"})
	if err := m2.Up(ctx); err != nil {
		t.Errorf("Up blocked: %v", err)
	}
	if err := m2.Down(ctx, 1); err != nil {
		t.Errorf("Down blocked: %v", err)
	}
	m3 := New(db, WithDialect(DialectSQLite))
	mustReg(t, m3, Migration{Group: "gone", Version: 1, Name: "g1", Up: "SELECT 1", Down: "SELECT 1"})
	if err := m3.Up(ctx); !errors.Is(err, ErrDirty) {
		t.Errorf("owner must stay blocked, got %v", err)
	}
}

func TestBlankChecksumSkipsDriftInGroup(t *testing.T) {
	ctx := context.Background()
	m1, db := newSQLiteMigrator(t)
	mustReg(t, m1, Migration{Group: "knowledge", Version: 1, Name: "kb", Up: "CREATE TABLE kb_blank (id INTEGER)", Down: "DROP TABLE kb_blank"})
	if err := m1.Up(ctx); err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, "UPDATE _migrations SET checksum = '' WHERE group_name = 'knowledge'")
	m2 := New(db, WithDialect(DialectSQLite))
	mustReg(t, m2, Migration{Group: "knowledge", Version: 1, Name: "kb", Up: "CREATE TABLE kb_blank_v2 (id INTEGER)", Down: "DROP TABLE kb_blank_v2"})
	if err := m2.Up(ctx); err != nil || tableExists(t, db, "kb_blank_v2") {
		t.Fatalf("blank amnesty failed: %v", err)
	}
	if st, err := m2.Status(ctx); err != nil || len(st.Pending) != 0 {
		t.Fatalf("st=%+v err=%v", st, err)
	}
}

func checkForceClearsDirty(t *testing.T, group bool) {
	t.Helper()
	ctx := context.Background()
	m1, db := newSQLiteMigrator(t)
	g := ""
	if group {
		g = "mods"
	}
	mustReg(t, m1, Migration{Group: g, Version: 1, Name: "nt", NoTransaction: true, Up: "CREATE TABLE dirty_t (id INTEGER); NOT VALID SQL"})
	if m1.Up(ctx) == nil {
		t.Fatal("expected failure")
	}
	m2 := New(db, WithDialect(DialectSQLite))
	mustReg(t, m2, Migration{Group: g, Version: 1, Name: "nt", Up: "CREATE TABLE dirty_t (id INTEGER); NOT VALID SQL", Down: "DROP TABLE dirty_t"})
	if !errors.Is(m2.Up(ctx), ErrDirty) {
		t.Fatal("expected ErrDirty")
	}
	if err := m2.Force(ctx, 1, true, forceGroups(group, g)...); err != nil {
		t.Fatal(err)
	}
	if err := m2.Up(ctx); err != nil {
		t.Fatalf("Up after Force: %v", err)
	}
	st, err := m2.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range st.Applied {
		if rec.Version == 1 && rec.Group == g && rec.Dirty {
			t.Error("row still dirty")
		}
	}
}

func TestForceClearsDirtyOnBothShapes(t *testing.T) {
	for _, s := range []struct {
		name  string
		group bool
	}{{"legacy table", false}, {"group-aware table", true}} {
		t.Run(s.name, func(t *testing.T) { checkForceClearsDirty(t, s.group) })
	}
}

func TestUpRejectsUnknownGroupLoudly(t *testing.T) {
	ctx := context.Background()
	m, _ := newSQLiteMigrator(t)
	mustReg(t, m, Migration{Group: "alpha", Version: 1, Name: "a", Up: "CREATE TABLE typo_t (id INTEGER)", Down: "DROP TABLE typo_t"})
	for name, err := range map[string]error{"up": m.Up(ctx, "alpah"), "down": m.Down(ctx, 1, "alpah")} {
		if err == nil || !strings.Contains(err.Error(), "alpah") || !strings.Contains(err.Error(), "alpha") {
			t.Errorf("%s err=%v", name, err)
		}
	}
}

func TestValidateGroupName_Exported(t *testing.T) {
	if ValidateGroupName("") != nil || ValidateGroupName("knowledge") != nil || ValidateGroupName("default") == nil || ValidateGroupName("bad name!") == nil {
		t.Fatal("ValidateGroupName mismatch")
	}
}

func TestGroupAware_GroupArgAndRegistered(t *testing.T) {
	m, _ := newTestMigrator(t)
	if !m.groupAware([]string{"x"}) || m.groupAware(nil) || m.groupAware([]string{""}) {
		t.Fatal("groupAware arg check failed")
	}
	m2, _ := newTestMigrator(t)
	m2.Register(Migration{Version: 1, Name: "k", Group: "knowledge", Up: "SELECT 1"})
	if !m2.groupAware(nil) {
		t.Error("groupAware registered check failed")
	}
}

func TestGroupAwarePGUp_Transactional(t *testing.T) {
	m, mock := newTestMigrator(t)
	mustReg(t, m, Migration{Version: 1, Name: "k1", Group: "knowledge", Up: "CREATE TABLE k (id int)", Down: "DROP TABLE k"})
	expectLock(mock)
	expectCreateTableGA(mock)
	expectPKComposite(mock)
	expectAppliedGA(mock, nil)
	expectMigrationUpGA(mock, "knowledge", 1, "CREATE TABLE k (id int)")
	expectUnlock(mock)
	if err := m.Up(context.Background()); err != nil {
		t.Fatal(err)
	}
	mustMockMet(t, mock)
}

func TestGroupAwarePGUp_LegacyTableUpgrade(t *testing.T) {
	m, mock := newTestMigrator(t)
	mustReg(t, m, Migration{Version: 1, Name: "k1", Group: "knowledge", Up: "CREATE TABLE k (id int)", Down: "DROP TABLE k"})
	expectLock(mock)
	expectCreateTableGA(mock)
	mock.ExpectQuery("pg_index").WillReturnRows(sqlmock.NewRows([]string{"attname"}).AddRow("version"))
	mock.ExpectQuery("pg_constraint").WillReturnRows(sqlmock.NewRows([]string{"conname"}).AddRow("_migrations_pkey"))
	mock.ExpectExec("DROP CONSTRAINT").WillReturnResult(sqlmock.NewResult(0, 0))
	expectAppliedGA(mock, nil)
	expectMigrationUpGA(mock, "knowledge", 1, "CREATE TABLE k (id int)")
	expectUnlock(mock)
	if err := m.Up(context.Background()); err != nil {
		t.Fatal(err)
	}
	mustMockMet(t, mock)
}

func TestGroupAwarePGUp_NoTransaction(t *testing.T) {
	m, mock := newTestMigrator(t)
	upSQL := "CREATE INDEX CONCURRENTLY k_idx"
	mustReg(t, m, Migration{Version: 1, Name: "k1", Group: "knowledge", Up: upSQL, Down: "DROP INDEX k_idx", NoTransaction: true})
	expectLock(mock)
	expectCreateTableGA(mock)
	expectPKComposite(mock)
	expectAppliedGA(mock, nil)
	mock.ExpectExec("group_name, version, name, applied_at, checksum, dirty").WithArgs("knowledge", uint64(1), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(upSQL).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("UPDATE").WithArgs("knowledge", uint64(1)).WillReturnResult(sqlmock.NewResult(0, 1))
	expectUnlock(mock)
	if err := m.Up(context.Background()); err != nil {
		t.Fatal(err)
	}
	mustMockMet(t, mock)
}

func TestGroupAwarePGDown_Transactional(t *testing.T) {
	m, mock := newTestMigrator(t)
	mustReg(t, m, Migration{Version: 1, Name: "k1", Group: "knowledge", Up: "CREATE TABLE k (id int)", Down: "DROP TABLE k"})
	expectLock(mock)
	expectCreateTableGA(mock)
	expectPKComposite(mock)
	expectAppliedGA(mock, gaAppliedRow(1, "k1", "knowledge"))
	mock.ExpectBegin()
	mock.ExpectExec("DROP TABLE k").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("DELETE FROM").WithArgs("knowledge", uint64(1)).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	expectUnlock(mock)
	if err := m.Down(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	mustMockMet(t, mock)
}

func TestGroupAwarePGDown_NoTransaction(t *testing.T) {
	m, mock := newTestMigrator(t)
	downSQL := "DROP INDEX CONCURRENTLY k_idx"
	mustReg(t, m, Migration{Version: 1, Name: "k1", Group: "knowledge", Up: "CREATE INDEX CONCURRENTLY k_idx", Down: downSQL, NoTransaction: true})
	expectLock(mock)
	expectCreateTableGA(mock)
	expectPKComposite(mock)
	expectAppliedGA(mock, gaAppliedRow(1, "k1", "knowledge"))
	mock.ExpectExec("UPDATE").WithArgs("knowledge", uint64(1)).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(downSQL).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("DELETE FROM").WithArgs("knowledge", uint64(1)).WillReturnResult(sqlmock.NewResult(0, 1))
	expectUnlock(mock)
	if err := m.Down(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	mustMockMet(t, mock)
}

func TestGroupAwarePGDown_GroupTiebreak(t *testing.T) {
	m, mock := newTestMigrator(t)
	mustReg(t, m, Migration{Version: 1, Name: "k1", Group: "knowledge", Up: "UK", Down: "DK"})
	mustReg(t, m, Migration{Version: 1, Name: "s1", Group: "search", Up: "US", Down: "DS"})
	applied := gaAppliedRow(1, "k1", "knowledge").AddRow(uint64(1), "s1", time.Now().UTC(), "", false, "search")
	expectLock(mock)
	expectCreateTableGA(mock)
	expectPKComposite(mock)
	expectAppliedGA(mock, applied)
	for _, step := range [][2]string{{"DS", "search"}, {"DK", "knowledge"}} {
		mock.ExpectBegin()
		mock.ExpectExec(step[0]).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec("DELETE FROM").WithArgs(step[1], uint64(1)).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectCommit()
	}
	expectUnlock(mock)
	if err := m.Down(context.Background(), 2); err != nil {
		t.Fatal(err)
	}
	mustMockMet(t, mock)
}

func TestUpgradePKPostgres_Branches(t *testing.T) {
	preamble := func(mock sqlmock.Sqlmock) {
		expectLock(mock)
		expectCreateTableGA(mock)
		mock.ExpectQuery("pg_index").WillReturnRows(sqlmock.NewRows([]string{"attname"}).AddRow("version"))
	}
	for _, c := range []struct {
		name   string
		setUp  func(sqlmock.Sqlmock)
		wantOK bool
	}{
		{"no_pk_constraint_is_noop", func(mock sqlmock.Sqlmock) {
			preamble(mock)
			mock.ExpectQuery("pg_constraint").WillReturnError(sql.ErrNoRows)
			expectAppliedGA(mock, nil)
			expectMigrationUpGA(mock, "knowledge", 1, "U")
			expectUnlock(mock)
		}, true},
		{"constraint_query_error", func(mock sqlmock.Sqlmock) {
			preamble(mock)
			mock.ExpectQuery("pg_constraint").WillReturnError(errors.New("pg down"))
			expectUnlock(mock)
		}, false},
		{"constraint_name_unsafe", func(mock sqlmock.Sqlmock) {
			preamble(mock)
			mock.ExpectQuery("pg_constraint").WillReturnRows(sqlmock.NewRows([]string{"conname"}).AddRow("bad name;"))
			expectUnlock(mock)
		}, false},
		{"alter_error", func(mock sqlmock.Sqlmock) {
			preamble(mock)
			mock.ExpectQuery("pg_constraint").WillReturnRows(sqlmock.NewRows([]string{"conname"}).AddRow("_migrations_pkey"))
			mock.ExpectExec("DROP CONSTRAINT").WillReturnError(errors.New("alter fail"))
			expectUnlock(mock)
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, mock := newTestMigrator(t)
			mustReg(t, m, Migration{Version: 1, Name: "k1", Group: "knowledge", Up: "U", Down: "D"})
			c.setUp(mock)
			if err := m.Up(context.Background()); (err == nil) != c.wantOK {
				t.Fatalf("err=%v wantOK=%v", err, c.wantOK)
			}
		})
	}
}

func TestPrimaryKeyColumns_PGErrors(t *testing.T) {
	for _, setUp := range []func(sqlmock.Sqlmock){
		func(mock sqlmock.Sqlmock) { mock.ExpectQuery("pg_index").WillReturnError(errors.New("catalog down")) },
		func(mock sqlmock.Sqlmock) {
			mock.ExpectQuery("pg_index").WillReturnRows(sqlmock.NewRows([]string{"attname", "extra"}).AddRow("version", "x"))
		},
	} {
		m, mock := newTestMigrator(t)
		mustReg(t, m, Migration{Version: 1, Name: "k1", Group: "knowledge", Up: "U", Down: "D"})
		expectLock(mock)
		expectCreateTableGA(mock)
		setUp(mock)
		expectUnlock(mock)
		if m.Up(context.Background()) == nil {
			t.Fatal("expected primaryKeyColumns error")
		}
	}
}

func TestRebuildTableSQLite_ErrorBranches(t *testing.T) {
	ok := sqlmock.NewResult(0, 0)
	for _, c := range []struct {
		name  string
		setUp func(sqlmock.Sqlmock)
	}{
		{"begin_error", func(mock sqlmock.Sqlmock) { mock.ExpectBegin().WillReturnError(errors.New("no tx")) }},
		{"create_temp_error", func(mock sqlmock.Sqlmock) {
			mock.ExpectBegin()
			mock.ExpectExec("_grp_upg").WillReturnError(errors.New("create fail"))
			mock.ExpectRollback()
		}},
		{"copy_error", func(mock sqlmock.Sqlmock) {
			mock.ExpectBegin()
			mock.ExpectExec("_grp_upg").WillReturnResult(ok)
			mock.ExpectExec("_grp_upg").WillReturnError(errors.New("copy fail"))
			mock.ExpectRollback()
		}},
		{"drop_error", func(mock sqlmock.Sqlmock) {
			mock.ExpectBegin()
			mock.ExpectExec("_grp_upg").WillReturnResult(ok)
			mock.ExpectExec("_grp_upg").WillReturnResult(ok)
			mock.ExpectExec("DROP TABLE").WillReturnError(errors.New("drop fail"))
			mock.ExpectRollback()
		}},
		{"rename_error", func(mock sqlmock.Sqlmock) {
			mock.ExpectBegin()
			mock.ExpectExec("_grp_upg").WillReturnResult(ok)
			mock.ExpectExec("_grp_upg").WillReturnResult(ok)
			mock.ExpectExec("DROP TABLE").WillReturnResult(ok)
			mock.ExpectExec("RENAME TO").WillReturnError(errors.New("rename fail"))
			mock.ExpectRollback()
		}},
		{"commit_error", func(mock sqlmock.Sqlmock) {
			mock.ExpectBegin()
			mock.ExpectExec("_grp_upg").WillReturnResult(ok)
			mock.ExpectExec("_grp_upg").WillReturnResult(ok)
			mock.ExpectExec("DROP TABLE").WillReturnResult(ok)
			mock.ExpectExec("RENAME TO").WillReturnResult(ok)
			mock.ExpectCommit().WillReturnError(errors.New("commit fail"))
			mock.ExpectRollback()
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, mock := newTestMigratorWithDialect(t, DialectSQLite)
			mustReg(t, m, Migration{Version: 1, Name: "k1", Group: "knowledge", Up: "U", Down: "D"})
			expectSQLiteLease(mock)
			gaSQLiteRebuildPreamble(mock)
			c.setUp(mock)
			expectSQLiteLeaseRelease(mock)
			if m.Up(context.Background()) == nil {
				t.Fatal("expected rebuildTableSQLite error")
			}
		})
	}
}

func TestHasGroupColumn_SQLiteBranch(t *testing.T) {
	expectBase := func(mock sqlmock.Sqlmock) {
		mock.ExpectExec("CREATE TABLE IF NOT EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec(`ADD COLUMN "checksum"`).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec(`ADD COLUMN "dirty"`).WillReturnResult(sqlmock.NewResult(0, 0))
	}
	m, mock := newTestMigratorWithDialect(t, DialectSQLite)
	expectBase(mock)
	mock.ExpectQuery("pragma_table_info").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
	mock.ExpectQuery("SELECT version, name, applied_at, checksum, dirty FROM").WillReturnRows(sqlmock.NewRows([]string{"version", "name", "applied_at", "checksum", "dirty"}))
	if st, err := m.Status(context.Background()); err != nil || len(st.Applied) != 0 || len(st.Pending) != 0 {
		t.Fatalf("st=%+v err=%v", st, err)
	}
	mustMockMet(t, mock)

	m2, mock2 := newTestMigratorWithDialect(t, DialectSQLite)
	expectBase(mock2)
	mock2.ExpectQuery("pragma_table_info").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow("not-a-number"))
	if _, err := m2.Status(context.Background()); err == nil {
		t.Fatal("expected scan error")
	}
}

func TestAppliedVersions_QueryAndScanErrors(t *testing.T) {
	ctx, queryErr := context.Background(), errors.New("rows fail")
	m, mock := newTestMigrator(t)
	mustReg(t, m, Migration{Version: 1, Name: "x", Up: "U", Down: "D"})
	expectLock(mock)
	expectCreateTable(mock)
	mock.ExpectQuery("pg_attribute").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
	mock.ExpectQuery("SELECT version, name, applied_at, checksum, dirty FROM").WillReturnError(queryErr)
	expectUnlock(mock)
	if err := m.Up(ctx); !errors.Is(err, queryErr) {
		t.Fatalf("got %v", err)
	}
	mustMockMet(t, mock)

	m2, mock2 := newTestMigrator(t)
	mustReg(t, m2, Migration{Version: 1, Name: "k1", Group: "knowledge", Up: "U", Down: "D"})
	expectLock(mock2)
	expectCreateTableGA(mock2)
	expectPKComposite(mock2)
	expectAppliedGA(mock2, sqlmock.NewRows([]string{"version"}).AddRow("bogus"))
	expectUnlock(mock2)
	if m2.Up(ctx) == nil {
		t.Fatal("expected ga scan error")
	}

	m3, mock3 := newTestMigrator(t)
	mustReg(t, m3, Migration{Version: 1, Name: "x", Up: "U", Down: "D"})
	expectLock(mock3)
	expectCreateTable(mock3)
	mock3.ExpectQuery("pg_attribute").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
	mock3.ExpectQuery("SELECT version, name, applied_at, checksum, dirty FROM").WillReturnRows(sqlmock.NewRows([]string{"version"}).AddRow("not-a-number"))
	expectUnlock(mock3)
	if m3.Up(ctx) == nil {
		t.Fatal("expected legacy scan error")
	}
}

func TestDown_Status_AppliedVersionsErrors(t *testing.T) {
	ctx, queryErr := context.Background(), errors.New("rows fail")
	m, mock := newTestMigrator(t)
	mustReg(t, m, Migration{Version: 1, Name: "x", Up: "U", Down: "D"})
	expectLock(mock)
	expectCreateTable(mock)
	mock.ExpectQuery("pg_attribute").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
	mock.ExpectQuery("SELECT version, name, applied_at, checksum, dirty FROM").WillReturnError(queryErr)
	expectUnlock(mock)
	if err := m.Down(ctx, 1); !errors.Is(err, queryErr) {
		t.Fatalf("Down=%v", err)
	}
	mustMockMet(t, mock)

	m2, mock2 := newTestMigrator(t)
	expectCreateTable(mock2)
	mock2.ExpectQuery("pg_attribute").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
	mock2.ExpectQuery("SELECT version, name, applied_at, checksum, dirty FROM").WillReturnError(queryErr)
	if _, err := m2.Status(ctx); !errors.Is(err, queryErr) {
		t.Fatalf("Status=%v", err)
	}
	mustMockMet(t, mock2)
}

func TestForce_GroupBranches(t *testing.T) {
	ctx := context.Background()
	m0, _ := newTestMigrator(t)
	if m0.Force(ctx, 1, true, "bad name;") == nil {
		t.Fatal("expected invalid group name error")
	}
	m1, mock1 := newTestMigrator(t)
	mustReg(t, m1, Migration{Version: 1, Name: "k1", Group: "knowledge", Up: "U", Down: "D"})
	expectLock(mock1)
	expectCreateTableGA(mock1)
	expectPKComposite(mock1)
	expectPKComposite(mock1)
	mock1.ExpectExec("DO UPDATE SET dirty").WithArgs("knowledge", uint64(1), "k1", sqlmock.AnyArg(), sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 1))
	expectUnlock(mock1)
	if err := m1.Force(ctx, 1, true, "knowledge"); err != nil {
		t.Fatal(err)
	}
	mustMockMet(t, mock1)

	m2, mock2 := newTestMigrator(t)
	mustReg(t, m2, Migration{Version: 1, Name: "k1", Group: "knowledge", Up: "U", Down: "D"})
	expectLock(mock2)
	expectCreateTableGA(mock2)
	expectPKComposite(mock2)
	mock2.ExpectExec("DELETE FROM").WithArgs("knowledge", uint64(1)).WillReturnResult(sqlmock.NewResult(0, 1))
	expectUnlock(mock2)
	if err := m2.Force(ctx, 1, false, "knowledge"); err != nil {
		t.Fatal(err)
	}
	mustMockMet(t, mock2)

	m3, mock3 := newTestMigrator(t)
	mustReg(t, m3, Migration{Version: 1, Name: "x", Up: "U", Down: "D"})
	expectLock(mock3)
	expectCreateTable(mock3)
	mock3.ExpectQuery("pg_attribute").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
	mock3.ExpectExec("DELETE FROM").WithArgs("", uint64(1)).WillReturnResult(sqlmock.NewResult(0, 1))
	expectUnlock(mock3)
	if err := m3.Force(ctx, 1, false); err != nil {
		t.Fatal(err)
	}
	mustMockMet(t, mock3)

	m4, mock4 := newTestMigrator(t)
	mustReg(t, m4, Migration{Version: 1, Name: "k1", Group: "knowledge", Up: "U", Down: "D"})
	expectLock(mock4)
	expectCreateTableGA(mock4)
	mock4.ExpectQuery("pg_index").WillReturnError(errors.New("catalog down"))
	expectUnlock(mock4)
	if m4.Force(ctx, 1, true, "knowledge") == nil {
		t.Fatal("expected ensureCompositeKey error")
	}
}

func TestStatus_GroupAwareRead(t *testing.T) {
	m, mock := newTestMigrator(t)
	mustReg(t, m, Migration{Version: 1, Name: "d1", Up: "U", Down: "D"})
	mustReg(t, m, Migration{Version: 2, Name: "k2", Group: "knowledge", Up: "U", Down: "D"})
	expectCreateTable(mock)
	mock.ExpectQuery("pg_attribute").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
	expectAppliedGA(mock, gaAppliedRow(2, "k2", "knowledge"))
	st, err := m.Status(context.Background())
	if err != nil || len(st.Applied) != 1 || st.Applied[0].Group != "knowledge" || len(st.Pending) != 1 || st.Pending[0].Version != 1 {
		t.Fatalf("st=%+v err=%v", st, err)
	}
	mustMockMet(t, mock)
}

func TestRunMigrationUp_GAInsertError(t *testing.T) {
	m, mock := newTestMigrator(t)
	mustReg(t, m, Migration{Version: 1, Name: "k1", Group: "knowledge", Up: "CREATE TABLE k (id int)", Down: "D"})
	expectLock(mock)
	expectCreateTableGA(mock)
	expectPKComposite(mock)
	expectAppliedGA(mock, nil)
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("CREATE TABLE k (id int)")).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("group_name, version, name, applied_at, checksum, dirty").WithArgs("knowledge", uint64(1), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg()).WillReturnError(errors.New("insert fail"))
	mock.ExpectRollback()
	expectUnlock(mock)
	if m.Up(context.Background()) == nil {
		t.Fatal("expected insert error")
	}
}

func TestRunMigrationUpNoTx_GAErrors(t *testing.T) {
	upSQL := "CREATE INDEX CONCURRENTLY k_idx"
	for _, clearFail := range []bool{false, true} {
		m, mock := newTestMigrator(t)
		mustReg(t, m, Migration{Version: 1, Name: "k1", Group: "knowledge", Up: upSQL, Down: "D", NoTransaction: true})
		expectLock(mock)
		expectCreateTableGA(mock)
		expectPKComposite(mock)
		expectAppliedGA(mock, nil)
		ins := mock.ExpectExec("group_name, version, name, applied_at, checksum, dirty").WithArgs("knowledge", uint64(1), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg())
		if !clearFail {
			ins.WillReturnError(errors.New("dirty insert fail"))
		} else {
			ins.WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectExec(regexp.QuoteMeta(upSQL)).WillReturnResult(sqlmock.NewResult(0, 0))
			mock.ExpectExec("UPDATE").WithArgs("knowledge", uint64(1)).WillReturnError(errors.New("clear fail"))
		}
		expectUnlock(mock)
		if m.Up(context.Background()) == nil {
			t.Fatalf("clearFail=%v: expected error", clearFail)
		}
	}
}

func TestRunMigrationDown_GADeleteError(t *testing.T) {
	m, mock := newTestMigrator(t)
	mustReg(t, m, Migration{Version: 1, Name: "k1", Group: "knowledge", Up: "U", Down: "DROP TABLE k"})
	expectLock(mock)
	expectCreateTableGA(mock)
	expectPKComposite(mock)
	expectAppliedGA(mock, gaAppliedRow(1, "k1", "knowledge"))
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("DROP TABLE k")).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("DELETE FROM").WithArgs("knowledge", uint64(1)).WillReturnError(errors.New("delete fail"))
	mock.ExpectRollback()
	expectUnlock(mock)
	if m.Down(context.Background(), 1) == nil {
		t.Fatal("expected delete error")
	}
}

func TestRunMigrationDownNoTx_GAErrors(t *testing.T) {
	downSQL := "DROP INDEX CONCURRENTLY k_idx"
	for _, delFail := range []bool{false, true} {
		m, mock := newTestMigrator(t)
		mustReg(t, m, Migration{Version: 1, Name: "k1", Group: "knowledge", Up: "U", Down: downSQL, NoTransaction: true})
		expectLock(mock)
		expectCreateTableGA(mock)
		expectPKComposite(mock)
		expectAppliedGA(mock, gaAppliedRow(1, "k1", "knowledge"))
		upd := mock.ExpectExec("UPDATE").WithArgs("knowledge", uint64(1))
		if !delFail {
			upd.WillReturnError(errors.New("mark fail"))
		} else {
			upd.WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectExec(regexp.QuoteMeta(downSQL)).WillReturnResult(sqlmock.NewResult(0, 0))
			mock.ExpectExec("DELETE FROM").WithArgs("knowledge", uint64(1)).WillReturnError(errors.New("delete fail"))
		}
		expectUnlock(mock)
		if m.Down(context.Background(), 1) == nil {
			t.Fatalf("delFail=%v: expected error", delFail)
		}
	}
}

func TestDown_GroupAwareEnsureCompositeKeyError(t *testing.T) {
	m, mock := newTestMigrator(t)
	mustReg(t, m, Migration{Version: 1, Name: "k1", Group: "knowledge", Up: "U", Down: "D"})
	expectLock(mock)
	expectCreateTableGA(mock)
	mock.ExpectQuery("pg_index").WillReturnError(errors.New("catalog down"))
	expectUnlock(mock)
	if m.Down(context.Background(), 1) == nil {
		t.Fatal("expected ensureCompositeKey error")
	}
}

func TestUpStopsWhenTheGroupColumnCannotBeAdded(t *testing.T) {
	m, mock := newTestMigrator(t)
	mustReg(t, m, Migration{Version: 1, Name: "k1", Group: "knowledge", Up: "U", Down: "D"})
	fail := errors.New("permission denied")
	expectLock(mock)
	mock.ExpectExec("CREATE TABLE IF NOT EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`"checksum"`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`"dirty"`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`"group_name"`).WillReturnError(fail)
	expectUnlock(mock)
	if err := m.Up(context.Background()); !errors.Is(err, fail) {
		t.Errorf("Up = %v", err)
	}
}

func TestForceStopsWhenTheKeyCannotBeRead(t *testing.T) {
	m, mock := newTestMigrator(t)
	fail := errors.New("catalog down")
	expectLock(mock)
	expectCreateTableGA(mock)
	expectPKComposite(mock)
	mock.ExpectQuery("pg_index").WillReturnError(fail)
	expectUnlock(mock)
	if err := m.Force(context.Background(), 1, true, "knowledge"); !errors.Is(err, fail) {
		t.Errorf("Force = %v", err)
	}
}
