package migrate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
	"github.com/lib/pq"
)

func shortPing(t *testing.T) {
	t.Helper()
	pa, pd := ensurePingAttempts, ensurePingDelay
	ensurePingAttempts, ensurePingDelay = 2, 0
	t.Cleanup(func() { ensurePingAttempts, ensurePingDelay = pa, pd })
}

func ensureOver(t *testing.T, driver, dsn string) (admin, create string, err error) {
	t.Helper()
	db, mock, merr := sqlmock.New(sqlmock.MonitorPingsOption(true), sqlmock.QueryMatcherOption(
		sqlmock.QueryMatcherFunc(func(_, actual string) error {
			if strings.HasPrefix(actual, "CREATE") {
				create = actual
			}
			return nil
		})))
	if merr != nil {
		t.Fatal(merr)
	}
	mock.ExpectPing()
	mock.ExpectQuery("").WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
	mock.ExpectExec("").WillReturnResult(sqlmock.NewResult(0, 0))
	orig := sqlOpen
	sqlOpen = func(_, dsn string) (*sql.DB, error) { admin = dsn; return db, nil }
	defer func() { sqlOpen = orig }()
	_, err = EnsureDatabase(driver, dsn)
	return admin, create, err
}

func TestEnsureDatabase_SQLiteNoop(t *testing.T) {
	if created, err := EnsureDatabase("sqlite3", "file:/tmp/whatever.db"); err != nil || created {
		t.Fatalf("created=%v err=%v", created, err)
	}
}

func TestPostgresAdminDSN_URLForm(t *testing.T) {
	if name, admin, err := postgresAdminDSN("postgres", "postgres://user:pass@localhost:5432/myapp?sslmode=disable"); err != nil || name != "myapp" || admin != "postgres://user:pass@localhost:5432/postgres?sslmode=disable" {
		t.Fatalf("got %q %q %v", name, admin, err)
	}
}

func TestPostgresAdminDSN_KeywordForm(t *testing.T) {
	if name, admin, err := postgresAdminDSN("postgres", "host=localhost user=u password=p dbname=myapp sslmode=disable"); err != nil || name != "myapp" || admin != "host=localhost user=u password=p dbname=postgres sslmode=disable" {
		t.Fatalf("got %q %q %v", name, admin, err)
	}
}

func TestPostgresAdminDSN_NoDatabaseName(t *testing.T) {
	if _, _, err := postgresAdminDSN("postgres", "postgres://user@localhost:5432/"); err == nil {
		t.Error("expected URL error")
	}
	if _, _, err := postgresAdminDSN("postgres", "host=localhost user=u"); err == nil {
		t.Error("expected keyword error")
	}
}

func TestIsPostgresTarget(t *testing.T) {
	for _, c := range []struct {
		driver, dsn string
		want        bool
	}{
		{"postgres", "anything", true}, {"pgx", "anything", true},
		{"sqlite3", "postgres://x/y", true}, {"sqlite3", "file:app.db", false}, {"", "postgresql://x/y", true},
	} {
		if got := isPostgresTarget(c.driver, c.dsn); got != c.want {
			t.Errorf("(%q,%q)=%v want %v", c.driver, c.dsn, got, c.want)
		}
	}
}

func TestPG_EnsureDatabaseAcceptsExistingName(t *testing.T) {
	base := pgtest.BaseDSN(t)
	name := fmt.Sprintf("ensure-%d-app", os.Getpid())
	target, err := pgtest.RewriteDBName(base, name)
	if err != nil {
		t.Fatal(err)
	}
	if created, err := EnsureDatabase("postgres", target); err == nil || created {
		t.Fatalf("missing %s: created=%v err=%v", name, created, err)
	}
	admin, err := sql.Open("postgres", base)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if _, err := admin.Exec(`CREATE DATABASE "` + name + `"`); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec(`DROP DATABASE IF EXISTS "` + name + `" WITH (FORCE)`)
	if created, err := EnsureDatabase("postgres", target); err != nil || created {
		t.Fatalf("existing %s: created=%v err=%v", name, created, err)
	}
}

func TestEnsureDatabaseWaitsForExistingName(t *testing.T) {
	shortPing(t)
	db, mock, _ := sqlmock.New(sqlmock.MonitorPingsOption(true))
	mock.ExpectPing().WillReturnError(errors.New("connection refused"))
	mock.ExpectPing()
	mock.ExpectQuery("pg_database").WithArgs("my-app").WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
	orig := sqlOpen
	sqlOpen = func(string, string) (*sql.DB, error) { return db, nil }
	defer func() { sqlOpen = orig }()
	if created, err := EnsureDatabase("postgres", "postgres://h:1/my-app"); err != nil || created {
		t.Fatalf("created=%v err=%v", created, err)
	}
}

func checkEnsureDriverName(t *testing.T, dsn string) {
	t.Helper()
	want, err := pq.NewConfig(dsn)
	if err != nil {
		t.Fatalf("lib/pq refuses %q: %v", dsn, err)
	}
	admin, create, err := ensureOver(t, "postgres", dsn)
	if err != nil {
		t.Errorf("EnsureDatabase(%q): %v", dsn, err)
		return
	}
	if create != `CREATE DATABASE "`+want.Database+`"` {
		t.Errorf("EnsureDatabase(%q) ran %q, want %q", dsn, create, want.Database)
	}
	if got, err := pq.NewConfig(admin); err != nil || got.Database != "postgres" || got.Host != want.Host || got.User != want.User || got.Password != want.Password || got.SSLMode != want.SSLMode {
		t.Errorf("admin DSN %q = %+v %v", admin, got, err)
	}
}

func TestEnsureDatabaseReadsTheNameAsTheDriver(t *testing.T) {
	for _, dsn := range []string{
		"host=h user=u dbname='app'", "host=h user=u dbname = app", "dbname= app host=h user=u",
		`host=h user=u dbname=a\pp`, "host=h user=u dbname=old dbname=app", "host=h user=u dbname=old database=app",
		"host=h user=u password='a dbname=old b' dbname=app", `host=h user=u password='it\'s dbname=old' dbname=app`, // not-a-secret: test fixture
		"postgres://u:p@h?dbname=app", "postgres://u:p@h/?dbname=app&sslmode=disable",
		"postgres://u:p@h/old?dbname=zapp", "postgres://u:p@h/zapp?dbname=old",
		"postgres://u:p@h/zapp?database=app", "postgres://u:p@h/app?dbname=", "postgres://u:p@h/%61pp",
	} {
		checkEnsureDriverName(t, dsn)
	}
}

func TestEnsureDatabaseURLQueryWinsForPgx(t *testing.T) {
	if _, create, err := ensureOver(t, "pgx", "postgres://u@h/zapp?dbname=app"); err != nil || create != `CREATE DATABASE "app"` {
		t.Errorf("ran %q, %v", create, err)
	}
}

func TestEnsureDatabaseRefusesNamesInEveryForm(t *testing.T) {
	for _, dsn := range []string{
		`host=h dbname='app"; DROP DATABASE other; --'`, `host=h dbname=app\"x`,
		"host=h dbname='app", "host=h dbname=''", "host=h dbname",
		"postgres://h?dbname=app%22%3B+DROP+DATABASE+other", "postgres://h/app%22x",
	} {
		if _, create, err := ensureOver(t, "postgres", dsn); err == nil || create != "" {
			t.Errorf("EnsureDatabase(%q) ran %q, %v", dsn, create, err)
		}
	}
}

func TestPG_EnsureDatabaseReadsDBNameSelector(t *testing.T) {
	base := pgtest.BaseDSN(t)
	name := fmt.Sprintf("ensure_selector_%d", os.Getpid())
	bare, err := pgtest.RewriteDBName(base, "")
	if err != nil {
		t.Fatal(err)
	}
	sep := "?"
	if strings.Contains(bare, "?") {
		sep = "&"
	}
	target := bare + sep + "dbname=" + name
	admin, err := sql.Open("postgres", base)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	defer admin.Exec(`DROP DATABASE IF EXISTS ` + name + ` WITH (FORCE)`)
	if created, err := EnsureDatabase("postgres", target); err != nil || !created {
		t.Fatalf("created=%v err=%v", created, err)
	}
	db, err := sql.Open("postgres", target)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Ping(); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureDatabaseErrorHidesTheAddress(t *testing.T) {
	for _, dsn := range pgtest.UnreadableDSNs {
		if !strings.HasPrefix(dsn, "postgres://") {
			continue
		}
		_, err := EnsureDatabase("postgres", dsn)
		if err == nil {
			t.Fatalf("%s: no error", dsn)
		}
		pgtest.HidesUnreadableDSN(t, dsn, err.Error())
	}
}

func TestCreateDatabaseRaceSucceeds(t *testing.T) {
	for _, createErr := range []error{&pq.Error{Code: "42P04"}, fmt.Errorf("wrapped: %w", &pq.Error{Code: "42P04"}), &pq.Error{Code: "42501"}, errors.New("database already exists")} {
		t.Run(createErr.Error(), func(t *testing.T) {
			db, mock, _ := sqlmock.New(sqlmock.MonitorPingsOption(true))
			defer db.Close()
			mock.ExpectPing()
			mock.ExpectQuery("SELECT EXISTS").WithArgs("other_app").WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
			mock.ExpectExec(`CREATE DATABASE "other_app"`).WillReturnError(createErr)
			created, err := ensureDatabaseOn(context.Background(), db, "other_app", "other_app")
			var pgErr *pq.Error
			dup := errors.As(createErr, &pgErr) && pgErr.Code == "42P04"
			if created || (err == nil) != dup {
				t.Fatalf("created=%v err=%v dup=%v", created, err, dup)
			}
			mustMockMet(t, mock)
		})
	}
}

func TestCreateDatabaseUniqueRace(t *testing.T) {
	for _, existsAfter := range []bool{true, false} {
		t.Run(fmt.Sprint(existsAfter), func(t *testing.T) {
			db, mock, _ := sqlmock.New(sqlmock.MonitorPingsOption(true))
			defer db.Close()
			mock.ExpectPing()
			mock.ExpectQuery("SELECT EXISTS").WithArgs("other_app").WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
			mock.ExpectExec(`CREATE DATABASE "other_app"`).WillReturnError(&pq.Error{Code: "23505"})
			mock.ExpectQuery("SELECT EXISTS").WithArgs("other_app").WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(existsAfter))
			if created, err := ensureDatabaseOn(context.Background(), db, "other_app", "other_app"); created || (err == nil) != existsAfter {
				t.Fatalf("created=%v err=%v", created, err)
			}
			mustMockMet(t, mock)
		})
	}
}

func TestEnsureDatabaseOn_PingFails(t *testing.T) {
	shortPing(t)
	db, mock, _ := sqlmock.New(sqlmock.MonitorPingsOption(true))
	defer db.Close()
	mock.ExpectPing().WillReturnError(errors.New("starting up"))
	mock.ExpectPing().WillReturnError(errors.New("starting up"))
	if _, err := ensureDatabaseOn(context.Background(), db, "app", "app"); err == nil {
		t.Fatal("expected ping error")
	}
}

func TestEnsureDatabaseOn_AlreadyExists(t *testing.T) {
	shortPing(t)
	db, mock, _ := sqlmock.New(sqlmock.MonitorPingsOption(true))
	defer db.Close()
	mock.ExpectPing()
	mock.ExpectQuery("pg_database").WithArgs("app").WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
	if created, err := ensureDatabaseOn(context.Background(), db, "app", "app"); err != nil || created {
		t.Fatalf("created=%v err=%v", created, err)
	}
}

func TestEnsureDatabaseOn_Creates(t *testing.T) {
	shortPing(t)
	db, mock, _ := sqlmock.New(sqlmock.MonitorPingsOption(true))
	defer db.Close()
	mock.ExpectPing()
	mock.ExpectQuery("pg_database").WithArgs("app").WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
	mock.ExpectExec(regexp.QuoteMeta(`CREATE DATABASE "app"`)).WillReturnResult(sqlmock.NewResult(0, 0))
	if created, err := ensureDatabaseOn(context.Background(), db, "app", "app"); err != nil || !created {
		t.Fatalf("created=%v err=%v", created, err)
	}
}

func TestEnsureDatabaseKeepsNameCase(t *testing.T) {
	shortPing(t)
	db, mock, _ := sqlmock.New(sqlmock.MonitorPingsOption(true))
	defer db.Close()
	mock.ExpectPing()
	mock.ExpectQuery("pg_database").WithArgs("MyApp").WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
	mock.ExpectExec(regexp.QuoteMeta(`CREATE DATABASE "MyApp"`)).WillReturnResult(sqlmock.NewResult(0, 0))
	if _, err := ensureDatabaseOn(context.Background(), db, "MyApp", "MyApp"); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureDatabaseOn_ProbeError(t *testing.T) {
	shortPing(t)
	db, mock, _ := sqlmock.New(sqlmock.MonitorPingsOption(true))
	defer db.Close()
	mock.ExpectPing()
	mock.ExpectQuery("pg_database").WillReturnError(errors.New("boom"))
	if _, err := ensureDatabaseOn(context.Background(), db, "app", "app"); err == nil {
		t.Fatal("expected probe error")
	}
}

func TestEnsureDatabaseOn_CreateError(t *testing.T) {
	shortPing(t)
	db, mock, _ := sqlmock.New(sqlmock.MonitorPingsOption(true))
	defer db.Close()
	mock.ExpectPing()
	mock.ExpectQuery("pg_database").WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
	mock.ExpectExec("CREATE DATABASE").WillReturnError(errors.New("denied"))
	if _, err := ensureDatabaseOn(context.Background(), db, "app", "app"); err == nil {
		t.Fatal("expected create error")
	}
}

func TestEnsureDatabase_SeamSuccess(t *testing.T) {
	shortPing(t)
	db, mock, _ := sqlmock.New(sqlmock.MonitorPingsOption(true))
	mock.ExpectPing()
	mock.ExpectQuery("pg_database").WithArgs("newdb").WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
	mock.ExpectExec(regexp.QuoteMeta(`CREATE DATABASE "newdb"`)).WillReturnResult(sqlmock.NewResult(0, 0))
	orig := sqlOpen
	sqlOpen = func(string, string) (*sql.DB, error) { return db, nil }
	defer func() { sqlOpen = orig }()
	if created, err := EnsureDatabase("postgres", "postgres://h:1/newdb"); err != nil || !created {
		t.Fatalf("created=%v err=%v", created, err)
	}
}

func TestEnsureDatabase_OpenError(t *testing.T) {
	orig := sqlOpen
	sqlOpen = func(string, string) (*sql.DB, error) { return nil, errors.New("no driver") }
	defer func() { sqlOpen = orig }()
	if _, err := EnsureDatabase("postgres", "postgres://h/db"); err == nil {
		t.Fatal("expected open error")
	}
}

func TestEnsureDatabase_BadDSNAndName(t *testing.T) {
	if _, err := EnsureDatabase("postgres", "postgres://h/"); err == nil {
		t.Error("expected missing name error")
	}
	if _, err := EnsureDatabase("postgres", "postgres://h/bad-name"); err == nil {
		t.Error("expected invalid name error")
	}
}

func TestPostgresAdminDSN_BadURL(t *testing.T) {
	if _, _, err := postgresAdminDSN("postgres", "postgres://%zz"); err == nil {
		t.Error("expected url.Parse error")
	}
}

func TestRunMigrationUp_BeginError(t *testing.T) {
	m, mock := newTestMigrator(t)
	m.Register(Migration{Version: 1, Name: "x", Up: "SELECT 1"})
	expectLock(mock)
	expectCreateTable(mock)
	expectSelectApplied(mock, nil)
	mock.ExpectBegin().WillReturnError(errors.New("no tx"))
	expectUnlock(mock)
	if m.Up(context.Background()) == nil {
		t.Fatal("expected begin error")
	}
}

func TestRunMigrationUp_InsertError(t *testing.T) {
	m, mock := newTestMigrator(t)
	m.Register(Migration{Version: 1, Name: "x", Up: "CREATE TABLE t (id int)"})
	expectLock(mock)
	expectCreateTable(mock)
	expectSelectApplied(mock, nil)
	mock.ExpectBegin()
	mock.ExpectExec("CREATE TABLE t").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("INSERT INTO").WillReturnError(errors.New("dup"))
	mock.ExpectRollback()
	expectUnlock(mock)
	if m.Up(context.Background()) == nil {
		t.Fatal("expected insert error")
	}
}

func TestRunMigrationDown_BeginAndDeleteErrors(t *testing.T) {
	m, mock := newTestMigrator(t)
	m.Register(Migration{Version: 1, Name: "x", Up: "U", Down: "D"})
	expectLock(mock)
	expectCreateTable(mock)
	expectSelectApplied(mock, []uint64{1})
	mock.ExpectBegin().WillReturnError(errors.New("no tx"))
	expectUnlock(mock)
	if m.Down(context.Background(), 1) == nil {
		t.Fatal("expected begin error")
	}
	m2, mock2 := newTestMigrator(t)
	m2.Register(Migration{Version: 1, Name: "x", Up: "U", Down: "DROP TABLE t"})
	expectLock(mock2)
	expectCreateTable(mock2)
	expectSelectApplied(mock2, []uint64{1})
	mock2.ExpectBegin()
	mock2.ExpectExec("DROP TABLE t").WillReturnResult(sqlmock.NewResult(0, 0))
	mock2.ExpectExec("DELETE FROM").WillReturnError(errors.New("fail"))
	mock2.ExpectRollback()
	expectUnlock(mock2)
	if m2.Down(context.Background(), 1) == nil {
		t.Fatal("expected delete error")
	}
}

func TestRunMigrationUpNoTx_InsertAndClearErrors(t *testing.T) {
	for _, clearFail := range []bool{false, true} {
		m, mock := newTestMigrator(t)
		m.Register(Migration{Version: 1, Name: "x", Up: "CREATE INDEX i", NoTransaction: true})
		expectLock(mock)
		expectCreateTable(mock)
		expectSelectApplied(mock, nil)
		ins := mock.ExpectExec("INSERT INTO")
		if !clearFail {
			ins.WillReturnError(errors.New("fail"))
		} else {
			ins.WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectExec("CREATE INDEX i").WillReturnResult(sqlmock.NewResult(0, 0))
			mock.ExpectExec("UPDATE").WillReturnError(errors.New("fail"))
		}
		expectUnlock(mock)
		if m.Up(context.Background()) == nil {
			t.Fatalf("clearFail=%v: expected error", clearFail)
		}
	}
}

func TestRunMigrationDownNoTx_Protocol(t *testing.T) {
	m, mock := newTestMigrator(t)
	m.Register(Migration{Version: 1, Name: "x", Up: "U", Down: "DROP INDEX CONCURRENTLY i", NoTransaction: true})
	expectLock(mock)
	expectCreateTable(mock)
	expectSelectApplied(mock, []uint64{1})
	mock.ExpectExec("UPDATE").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("DROP INDEX CONCURRENTLY i").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("DELETE FROM").WillReturnResult(sqlmock.NewResult(0, 1))
	expectUnlock(mock)
	if err := m.Down(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	mustMockMet(t, mock)
}

func TestRunMigrationDownNoTx_FailureLeavesDirty(t *testing.T) {
	for _, step := range []int{0, 1, 2} {
		m, mock := newTestMigrator(t)
		m.Register(Migration{Version: 1, Name: "x", Up: "SELECT 1", Down: "DOWN_SQL", NoTransaction: true})
		expectLock(mock)
		expectCreateTable(mock)
		expectSelectApplied(mock, []uint64{1})
		if step == 0 {
			mock.ExpectExec("UPDATE").WillReturnError(errors.New("fail"))
		} else {
			mock.ExpectExec("UPDATE").WillReturnResult(sqlmock.NewResult(0, 1))
			if step == 1 {
				mock.ExpectExec("DOWN_SQL").WillReturnError(errors.New("concurrent fail"))
			} else {
				mock.ExpectExec("DOWN_SQL").WillReturnResult(sqlmock.NewResult(0, 0))
				mock.ExpectExec("DELETE FROM").WillReturnError(errors.New("fail"))
			}
		}
		expectUnlock(mock)
		if m.Down(context.Background(), 1) == nil {
			t.Fatalf("step %d: expected error", step)
		}
	}
}

func TestStatus_ScanError(t *testing.T) {
	m, mock := newTestMigrator(t)
	expectCreateTable(mock)
	mock.ExpectQuery("pg_attribute").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
	mock.ExpectQuery("SELECT version, name, applied_at, checksum, dirty FROM").
		WillReturnRows(sqlmock.NewRows([]string{"version", "name", "applied_at", "checksum", "dirty"}).AddRow("not-a-number", "x", nil, "", false))
	if _, err := m.Status(context.Background()); err == nil || !strings.Contains(err.Error(), `Scan error on column index 0, name "version"`) {
		t.Fatalf("err=%v", err)
	}
	mustMockMet(t, mock)
}

func TestUpDown_HasGroupColumnError(t *testing.T) {
	probeErr := errors.New("probe fail")
	for _, tt := range []struct {
		name string
		run  func(*Migrator, context.Context) error
	}{
		{"up", func(m *Migrator, ctx context.Context) error { return m.Up(ctx) }},
		{"down", func(m *Migrator, ctx context.Context) error { return m.Down(ctx, 1) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, mock := newTestMigrator(t)
			mustReg(t, m, Migration{Version: 1, Name: "x", Up: "U", Down: "D"})
			expectLock(mock)
			expectCreateTable(mock)
			mock.ExpectQuery("pg_attribute").WillReturnError(probeErr)
			expectUnlock(mock)
			if err := tt.run(m, context.Background()); !errors.Is(err, probeErr) {
				t.Fatalf("err=%v", err)
			}
			mustMockMet(t, mock)
		})
	}
}

func TestCreateMigrationsTable_CaseKeptLookupError(t *testing.T) {
	db, mock, _ := sqlmock.New()
	defer db.Close()
	m, lookupErr := New(db, WithTableName("MyMigrations")), errors.New("catalog lookup failed")
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT to_regclass($1) IS NOT NULL, to_regclass($2) IS NOT NULL`)).
		WithArgs(`"MyMigrations"`, `"mymigrations"`).WillReturnError(lookupErr)
	if err := m.CreateMigrationsTable(context.Background()); !errors.Is(err, lookupErr) {
		t.Fatalf("err=%v", err)
	}
	mustMockMet(t, mock)
}

func TestCreateMigrationsTable_ExecAndAlterErrors(t *testing.T) {
	m, mock := newTestMigrator(t)
	mock.ExpectExec("CREATE TABLE IF NOT EXISTS").WillReturnError(errors.New("fail"))
	if m.CreateMigrationsTable(context.Background()) == nil {
		t.Fatal("expected create error")
	}
	m2, mock2 := newTestMigrator(t)
	mock2.ExpectExec("CREATE TABLE IF NOT EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	mock2.ExpectExec(`ADD COLUMN IF NOT EXISTS "checksum"`).WillReturnError(errors.New("fail"))
	if m2.CreateMigrationsTable(context.Background()) == nil {
		t.Fatal("expected alter error")
	}
}

func TestEnsureTrackingColumns_SQLiteIgnoresDupButFailsOther(t *testing.T) {
	m, mock := newTestMigratorWithDialect(t, DialectSQLite)
	mock.ExpectExec("CREATE TABLE IF NOT EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`ADD COLUMN "checksum"`).WillReturnError(errors.New("duplicate column name: checksum"))
	mock.ExpectExec(`ADD COLUMN "dirty"`).WillReturnError(errors.New("disk full"))
	if m.CreateMigrationsTable(context.Background()) == nil {
		t.Fatal("expected disk full error")
	}
}

func TestForce_CreateTableError(t *testing.T) {
	m, mock := newTestMigrator(t)
	expectLock(mock)
	mock.ExpectExec("CREATE TABLE IF NOT EXISTS").WillReturnError(errors.New("fail"))
	expectUnlock(mock)
	if m.Force(context.Background(), 1, true) == nil {
		t.Fatal("expected create-table error")
	}
}

func TestForce_UpsertAndDeleteErrors(t *testing.T) {
	for _, applied := range []bool{true, false} {
		m, mock := newTestMigrator(t)
		expectLock(mock)
		expectCreateTable(mock)
		if applied {
			mock.ExpectExec("INSERT INTO").WillReturnError(errors.New("fail"))
		} else {
			mock.ExpectExec("DELETE FROM").WillReturnError(errors.New("fail"))
		}
		expectUnlock(mock)
		if m.Force(context.Background(), 1, applied) == nil {
			t.Fatalf("applied=%v: expected error", applied)
		}
	}
}

func TestDownInvalidTableNameAndStatus(t *testing.T) {
	_, db := newSQLiteMigrator(t)
	m := New(db, WithDialect(DialectSQLite), WithTableName("bad name;"))
	if m.Down(context.Background(), 1) == nil {
		t.Error("expected Down error")
	}
	if _, err := m.Status(context.Background()); err == nil {
		t.Error("expected Status error")
	}
}

func TestWithAdvisoryLock_ConnError(t *testing.T) {
	db, _, _ := sqlmock.New()
	db.Close()
	if WithAdvisoryLock(context.Background(), db, DialectPostgres, func(_ *sql.Conn) error { return nil }) == nil {
		t.Fatal("expected conn error")
	}
}

func TestRegisterFromReaderPropagatesReadError(t *testing.T) {
	m, _ := newTestMigrator(t)
	r := io.MultiReader(strings.NewReader("-- +migrate Version 1\n-- +migrate Up\nSELECT 1;\n"), iotest.ErrReader(io.ErrUnexpectedEOF))
	if err := m.RegisterFromReader(r); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("err=%v", err)
	}
}

func TestUpDownStatus_CreateTableError(t *testing.T) {
	m, mock := newTestMigrator(t)
	m.Register(Migration{Version: 1, Name: "x", Up: "U"})
	expectLock(mock)
	mock.ExpectExec("CREATE TABLE IF NOT EXISTS").WillReturnError(errors.New("fail"))
	expectUnlock(mock)
	if m.Up(context.Background()) == nil {
		t.Fatal("expected up error")
	}
	m2, mock2 := newTestMigrator(t)
	m2.Register(Migration{Version: 1, Name: "x", Up: "U", Down: "D"})
	expectLock(mock2)
	mock2.ExpectExec("CREATE TABLE IF NOT EXISTS").WillReturnError(errors.New("fail"))
	expectUnlock(mock2)
	if m2.Down(context.Background(), 1) == nil {
		t.Fatal("expected down error")
	}
	m3, mock3 := newTestMigrator(t)
	mock3.ExpectExec("CREATE TABLE IF NOT EXISTS").WillReturnError(errors.New("fail"))
	if _, err := m3.Status(context.Background()); err == nil {
		t.Fatal("expected status error")
	}
}

func TestParseMigration_MultiLineSections(t *testing.T) {
	m, _ := newTestMigrator(t)
	content := "-- +migrate Version 1\n-- +migrate Name multi\n-- +migrate Up\nCREATE TABLE a (id int);\nCREATE TABLE b (id int);\n-- +migrate Down\nDROP TABLE b;\nDROP TABLE a;"
	if err := m.RegisterFromReader(strings.NewReader(content)); err != nil {
		t.Fatal(err)
	}
	if mig := m.migrations[0]; !strings.Contains(mig.Up, "CREATE TABLE a") || !strings.Contains(mig.Up, "CREATE TABLE b") || !strings.Contains(mig.Down, "DROP TABLE b") || !strings.Contains(mig.Down, "DROP TABLE a") {
		t.Fatalf("mig=%+v", mig)
	}
}

func TestDown_AppliedButNotRegistered(t *testing.T) {
	m, _ := newSQLiteMigrator(t)
	ctx := context.Background()
	m.Register(Migration{Version: 1, Name: "x", Up: "CREATE TABLE t (id int)", Down: "DROP TABLE t"})
	if err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	m.migrations = nil
	if err := m.Down(ctx, 1); err == nil || !strings.Contains(err.Error(), "not registered") {
		t.Fatalf("err=%v", err)
	}
}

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

func newTestMigrator(t *testing.T) (*Migrator, sqlmock.Sqlmock) {
	t.Helper()
	return newTestMigratorWithDialect(t, DialectPostgres)
}

func newTestMigratorWithDialect(t *testing.T, d Dialect) (*Migrator, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	return New(db, WithDialect(d)), mock
}

func newSQLiteMigrator(t *testing.T) (*Migrator, *sql.DB) {
	t.Helper()
	db := sqltest.OpenMemory(t)
	return New(db, WithDialect(DialectSQLite)), db
}

func mustReg(t *testing.T, m *Migrator, mig Migration) {
	t.Helper()
	if err := m.Register(mig); err != nil {
		t.Fatalf("Register %d/%q: %v", mig.Version, mig.Group, err)
	}
}

func tableExists(t *testing.T, db *sql.DB, name string) bool {
	t.Helper()
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?", name).Scan(&n); err != nil {
		t.Fatalf("tableExists(%s): %v", name, err)
	}
	return n > 0
}

func upRowRecorded(t *testing.T, m *Migrator, version uint64) bool {
	t.Helper()
	var n int
	if err := m.db.QueryRow("SELECT COUNT(*) FROM _migrations WHERE version = ?", version).Scan(&n); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	return n > 0
}

func expectLock(mock sqlmock.Sqlmock) {
	mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_try_advisory_lock($1)")).
		WithArgs(AdvisoryLockKey).WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(true))
}

func expectUnlock(mock sqlmock.Sqlmock) {
	mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_advisory_unlock($1)")).
		WithArgs(AdvisoryLockKey).WillReturnRows(sqlmock.NewRows([]string{"pg_advisory_unlock"}).AddRow(true))
}

func expectCreateTable(mock sqlmock.Sqlmock) {
	mock.ExpectExec(regexp.QuoteMeta(
		`CREATE TABLE IF NOT EXISTS "_migrations" (
		version BIGINT NOT NULL PRIMARY KEY,
		name    TEXT    NOT NULL DEFAULT '',
		applied_at TIMESTAMP NOT NULL DEFAULT NOW(),
		checksum TEXT NOT NULL DEFAULT '',
		dirty BOOLEAN NOT NULL DEFAULT FALSE
	)`,
	)).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta(`ALTER TABLE "_migrations" ADD COLUMN IF NOT EXISTS "checksum" TEXT NOT NULL DEFAULT ''`)).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta(`ALTER TABLE "_migrations" ADD COLUMN IF NOT EXISTS "dirty" BOOLEAN NOT NULL DEFAULT FALSE`)).WillReturnResult(sqlmock.NewResult(0, 0))
}

func expectSelectApplied(mock sqlmock.Sqlmock, versions []uint64) {
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT COUNT(*) FROM pg_attribute WHERE attrelid = $1::regclass AND attname = 'group_name' AND NOT attisdropped`)).
		WithArgs(`"_migrations"`).WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
	rows := sqlmock.NewRows([]string{"version", "name", "applied_at", "checksum", "dirty"})
	for _, v := range versions {
		rows.AddRow(v, fmt.Sprintf("migration_%d", v), time.Now().UTC(), "", false)
	}
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT version, name, applied_at, checksum, dirty FROM "_migrations" ORDER BY version`)).WillReturnRows(rows)
}

func expectMigrationUp(mock sqlmock.Sqlmock, version uint64, upSQL string) {
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta(upSQL)).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta(`INSERT INTO "_migrations" (version, name, applied_at, checksum, dirty) VALUES ($1, $2, $3, $4, FALSE)`)).
		WithArgs(version, sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
}

func expectMigrationDown(mock sqlmock.Sqlmock, downSQL string, version uint64) {
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta(downSQL)).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta(`DELETE FROM "_migrations" WHERE version = $1`)).WithArgs(version).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
}

func mustMockMet(t *testing.T, mock sqlmock.Sqlmock) {
	t.Helper()
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet expectations: %v", err)
	}
}

func TestRegisterSortsMigrations(t *testing.T) {
	m, _ := newTestMigrator(t)
	m.Register(Migration{Version: 3, Name: "third", Up: "SELECT 3"})
	m.Register(Migration{Version: 1, Name: "first", Up: "SELECT 1"})
	m.Register(Migration{Version: 2, Name: "second", Up: "SELECT 2"})
	if len(m.migrations) != 3 || m.migrations[0].Version != 1 || m.migrations[1].Version != 2 || m.migrations[2].Version != 3 {
		t.Fatalf("migrations=%+v", m.migrations)
	}
}

func TestUpRunsPendingMigrations(t *testing.T) {
	m, mock := newTestMigrator(t)
	up1, up2 := "CREATE TABLE users (id BIGSERIAL PRIMARY KEY, name TEXT)", "ALTER TABLE users ADD COLUMN email TEXT"
	m.Register(Migration{Version: 1, Name: "create_users", Up: up1, Down: "DROP TABLE users"})
	m.Register(Migration{Version: 2, Name: "add_email", Up: up2, Down: "ALTER TABLE users DROP COLUMN email"})
	expectLock(mock)
	expectCreateTable(mock)
	expectSelectApplied(mock, nil)
	expectMigrationUp(mock, 1, up1)
	expectMigrationUp(mock, 2, up2)
	expectUnlock(mock)
	if err := m.Up(context.Background()); err != nil {
		t.Fatalf("Up: %v", err)
	}
	mustMockMet(t, mock)
}

func TestUpIsIdempotent(t *testing.T) {
	m, mock := newTestMigrator(t)
	up1 := "CREATE TABLE items (id BIGSERIAL PRIMARY KEY)"
	m.Register(Migration{Version: 1, Name: "create_items", Up: up1, Down: "DROP TABLE items"})
	expectLock(mock)
	expectCreateTable(mock)
	expectSelectApplied(mock, nil)
	expectMigrationUp(mock, 1, up1)
	expectUnlock(mock)
	if err := m.Up(context.Background()); err != nil {
		t.Fatalf("first Up: %v", err)
	}
	expectLock(mock)
	expectCreateTable(mock)
	expectSelectApplied(mock, []uint64{1})
	expectUnlock(mock)
	if err := m.Up(context.Background()); err != nil {
		t.Fatalf("second Up: %v", err)
	}
	mustMockMet(t, mock)
}

func TestUpSkipsAlreadyApplied(t *testing.T) {
	m, mock := newTestMigrator(t)
	up1, up2, up3 := "CREATE TABLE users (id BIGSERIAL PRIMARY KEY)", "ALTER TABLE users ADD COLUMN age INT", "ALTER TABLE users ADD COLUMN active BOOLEAN"
	m.Register(Migration{Version: 1, Name: "create_users", Up: up1, Down: "DROP TABLE users"})
	m.Register(Migration{Version: 2, Name: "add_age", Up: up2, Down: "ALTER TABLE users DROP COLUMN age"})
	m.Register(Migration{Version: 3, Name: "add_active", Up: up3, Down: "ALTER TABLE users DROP COLUMN active"})
	expectLock(mock)
	expectCreateTable(mock)
	expectSelectApplied(mock, []uint64{1})
	expectMigrationUp(mock, 2, up2)
	expectMigrationUp(mock, 3, up3)
	expectUnlock(mock)
	if err := m.Up(context.Background()); err != nil {
		t.Fatalf("Up: %v", err)
	}
	mustMockMet(t, mock)
}

func TestDownRollsBackLastN(t *testing.T) {
	m, mock := newTestMigrator(t)
	down1, down2 := "DROP TABLE users", "ALTER TABLE users DROP COLUMN email"
	m.Register(Migration{Version: 1, Name: "create_users", Up: "CREATE TABLE users (id BIGSERIAL PRIMARY KEY)", Down: down1})
	m.Register(Migration{Version: 2, Name: "add_email", Up: "ALTER TABLE users ADD COLUMN email TEXT", Down: down2})
	expectLock(mock)
	expectCreateTable(mock)
	expectSelectApplied(mock, []uint64{1, 2})
	expectMigrationDown(mock, down2, 2)
	expectMigrationDown(mock, down1, 1)
	expectUnlock(mock)
	if err := m.Down(context.Background(), 2); err != nil {
		t.Fatalf("Down: %v", err)
	}
	mustMockMet(t, mock)
}

func TestDownRollsBackOne(t *testing.T) {
	m, mock := newTestMigrator(t)
	down2 := "ALTER TABLE users DROP COLUMN email"
	m.Register(Migration{Version: 1, Name: "create_users", Up: "CREATE TABLE users (id BIGSERIAL PRIMARY KEY)", Down: "DROP TABLE users"})
	m.Register(Migration{Version: 2, Name: "add_email", Up: "ALTER TABLE users ADD COLUMN email TEXT", Down: down2})
	expectLock(mock)
	expectCreateTable(mock)
	expectSelectApplied(mock, []uint64{1, 2})
	expectMigrationDown(mock, down2, 2)
	expectUnlock(mock)
	if err := m.Down(context.Background(), 1); err != nil {
		t.Fatalf("Down: %v", err)
	}
	mustMockMet(t, mock)
}

func TestStatus(t *testing.T) {
	m, mock := newTestMigrator(t)
	m.Register(Migration{Version: 1, Name: "create_users", Up: "CREATE TABLE users", Down: "DROP TABLE users"})
	m.Register(Migration{Version: 2, Name: "add_email", Up: "ALTER TABLE users ADD COLUMN email", Down: "ALTER TABLE users DROP COLUMN email"})
	m.Register(Migration{Version: 3, Name: "add_age", Up: "ALTER TABLE users ADD COLUMN age", Down: "ALTER TABLE users DROP COLUMN age"})
	expectCreateTable(mock)
	expectSelectApplied(mock, []uint64{1})
	st, err := m.Status(context.Background())
	if err != nil || len(st.Applied) != 1 || st.Applied[0].Version != 1 || len(st.Pending) != 2 || st.Pending[0].Version != 2 || st.Pending[1].Version != 3 {
		t.Fatalf("st=%+v err=%v", st, err)
	}
	mustMockMet(t, mock)
}

func TestStatusAllApplied(t *testing.T) {
	m, mock := newTestMigrator(t)
	m.Register(Migration{Version: 1, Name: "create_users", Up: "CREATE TABLE users", Down: "DROP TABLE users"})
	expectCreateTable(mock)
	expectSelectApplied(mock, []uint64{1})
	if st, err := m.Status(context.Background()); err != nil || len(st.Applied) != 1 || len(st.Pending) != 0 {
		t.Fatalf("st=%+v err=%v", st, err)
	}
}

func TestCreateMigrationsTable(t *testing.T) {
	m, mock := newTestMigrator(t)
	expectCreateTable(mock)
	if err := m.CreateMigrationsTable(context.Background()); err != nil {
		t.Fatalf("CreateMigrationsTable: %v", err)
	}
	mustMockMet(t, mock)
}

func TestRegisterFromReader(t *testing.T) {
	m, _ := newTestMigrator(t)
	content := "-- +migrate Version 1\n-- +migrate Name create_users\n-- +migrate Up\nCREATE TABLE users (id BIGSERIAL PRIMARY KEY, name TEXT);\n-- +migrate Down\nDROP TABLE users;"
	if err := m.RegisterFromReader(strings.NewReader(content)); err != nil {
		t.Fatalf("RegisterFromReader: %v", err)
	}
	if len(m.migrations) != 1 || m.migrations[0].Version != 1 || m.migrations[0].Name != "create_users" ||
		!strings.Contains(m.migrations[0].Up, "CREATE TABLE users") || !strings.Contains(m.migrations[0].Down, "DROP TABLE users") {
		t.Fatalf("mig=%+v", m.migrations)
	}
}

func TestRegisterFromReaderLineEndings(t *testing.T) {
	for _, tc := range []struct{ name, content, wantUp, wantDown string }{
		{"CRLF becomes LF", "-- +migrate Version 1\r\n-- +migrate Up\r\nCREATE TABLE a (id int);\r\nCREATE TABLE b (id int);\r\n-- +migrate Down\r\nDROP TABLE b;\r\n",
			"CREATE TABLE a (id int);\nCREATE TABLE b (id int);", "DROP TABLE b;"},
		{"last line without a newline is kept", "-- +migrate Version 1\n-- +migrate Up\nCREATE TABLE a (id int);\n-- +migrate Down\nDROP TABLE a;",
			"CREATE TABLE a (id int);", "DROP TABLE a;"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := newTestMigrator(t)
			if err := m.RegisterFromReader(strings.NewReader(tc.content)); err != nil {
				t.Fatal(err)
			}
			if mig := m.migrations[0]; mig.Up != tc.wantUp || mig.Down != tc.wantDown {
				t.Errorf("got Up=%q Down=%q", mig.Up, mig.Down)
			}
		})
	}
}

func TestRegisterFromReaderMissingVersion(t *testing.T) {
	m, _ := newTestMigrator(t)
	if err := m.RegisterFromReader(strings.NewReader("-- +migrate Up\nCREATE TABLE foo (id INT);\n-- +migrate Down\nDROP TABLE foo;")); err == nil {
		t.Fatal("expected error for missing version")
	}
}

func TestParseMigrationIgnoresBOM(t *testing.T) {
	src := "-- +migrate Version 7\n-- +migrate Name add_widgets\n-- +migrate Up\nCREATE TABLE widgets (id int);\n-- +migrate Down\nDROP TABLE widgets;\n"
	plain, err := parseMigration(strings.NewReader(src), DialectPostgres)
	if err != nil {
		t.Fatal(err)
	}
	marked, err := parseMigration(strings.NewReader("\xEF\xBB\xBF"+src), DialectPostgres)
	if err != nil || marked.Version != plain.Version || marked.Name != plain.Name || marked.Up != plain.Up {
		t.Fatalf("plain=%+v marked=%+v err=%v", plain, marked, err)
	}
}

func TestDownWithNoApplied(t *testing.T) {
	m, mock := newTestMigrator(t)
	m.Register(Migration{Version: 1, Name: "create_users", Up: "CREATE TABLE users", Down: "DROP TABLE users"})
	expectLock(mock)
	expectCreateTable(mock)
	expectSelectApplied(mock, nil)
	expectUnlock(mock)
	if err := m.Down(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	mustMockMet(t, mock)
}

func TestDownClampsToAppliedCount(t *testing.T) {
	m, mock := newTestMigrator(t)
	m.Register(Migration{Version: 1, Name: "create_users", Up: "CREATE TABLE users", Down: "DROP TABLE users"})
	expectLock(mock)
	expectCreateTable(mock)
	expectSelectApplied(mock, []uint64{1})
	expectMigrationDown(mock, "DROP TABLE users", 1)
	expectUnlock(mock)
	if err := m.Down(context.Background(), 5); err != nil {
		t.Fatal(err)
	}
	mustMockMet(t, mock)
}

func TestDefaultDialectIsPostgres(t *testing.T) {
	db, _, _ := sqlmock.New()
	if m := New(db); m.dialect != DialectPostgres {
		t.Errorf("default dialect = %q", m.dialect)
	}
}

func TestPlaceholder(t *testing.T) {
	db, _, _ := sqlmock.New()
	pg, sqlite := New(db, WithDialect(DialectPostgres)), New(db, WithDialect(DialectSQLite))
	if pg.placeholder(1) != "$1" || pg.placeholder(3) != "$3" || sqlite.placeholder(1) != "?" || sqlite.placeholder(3) != "?" {
		t.Fatal("placeholder mismatch")
	}
}

func TestNowFunc(t *testing.T) {
	db, _, _ := sqlmock.New()
	if New(db, WithDialect(DialectPostgres)).nowFunc() != "NOW()" || New(db, WithDialect(DialectSQLite)).nowFunc() != "CURRENT_TIMESTAMP" {
		t.Fatal("nowFunc mismatch")
	}
}

func assertColumnSet(t *testing.T, columns []string, want ...string) {
	t.Helper()
	expectedCols := map[string]bool{}
	for _, col := range want {
		expectedCols[col] = true
	}
	for _, col := range columns {
		if !expectedCols[col] {
			t.Errorf("unexpected column %q", col)
		}
		delete(expectedCols, col)
	}
	if len(expectedCols) > 0 {
		t.Errorf("missing columns: %v", expectedCols)
	}
}

func TestSQLiteIntegration(t *testing.T) {
	m, db := newSQLiteMigrator(t)
	ctx := context.Background()
	m.Register(Migration{Version: 1, Name: "create_users", Up: "CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT)", Down: "DROP TABLE IF EXISTS users"})
	m.Register(Migration{Version: 2, Name: "add_email", Up: "ALTER TABLE users ADD COLUMN email TEXT", Down: "ALTER TABLE users DROP COLUMN email"})
	if err := m.Up(ctx); err != nil {
		t.Fatalf("Up: %v", err)
	}
	var count int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM _migrations").Scan(&count); err != nil || count != 2 {
		t.Fatalf("count=%d err=%v", count, err)
	}
	assertColumnSet(t, sqltest.Column(t, db, "SELECT name FROM pragma_table_info('users') ORDER BY cid"), "id", "name", "email")
	if st, err := m.Status(ctx); err != nil || len(st.Applied) != 2 || len(st.Pending) != 0 {
		t.Fatalf("st=%+v err=%v", st, err)
	}
	if err := m.Down(ctx, 1); err != nil {
		t.Fatalf("Down(1): %v", err)
	}
	if st, err := m.Status(ctx); err != nil || len(st.Applied) != 1 || st.Applied[0].Version != 1 {
		t.Fatalf("after down: %+v %v", st, err)
	}
	if err := m.Up(ctx); err != nil {
		t.Fatalf("second Up: %v", err)
	}
	if st, err := m.Status(ctx); err != nil || len(st.Applied) != 2 {
		t.Fatalf("after re-up: %+v %v", st, err)
	}
}

func TestSQLiteCreateMigrationsTable(t *testing.T) {
	m, db := newSQLiteMigrator(t)
	ctx := context.Background()
	if err := m.CreateMigrationsTable(ctx); err != nil {
		t.Fatal(err)
	}
	var ddl string
	if err := db.QueryRowContext(ctx, "SELECT sql FROM sqlite_master WHERE type='table' AND name='_migrations'").Scan(&ddl); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ddl, "CURRENT_TIMESTAMP") || strings.Contains(ddl, "NOW()") {
		t.Errorf("unexpected DDL: %s", ddl)
	}
}

func TestStatusReportsModifiedAndUnregistered(t *testing.T) {
	m1, db := newSQLiteMigrator(t)
	ctx := context.Background()
	m1.Register(Migration{Version: 1, Name: "a", Up: "CREATE TABLE a (id INTEGER)", Down: "DROP TABLE a"})
	m1.Register(Migration{Version: 2, Name: "b", Up: "CREATE TABLE b (id INTEGER)", Down: "DROP TABLE b"})
	m1.Register(Migration{Version: 3, Name: "c", Up: "CREATE TABLE c (id INTEGER)", Down: "DROP TABLE c"})
	m1.Register(Migration{Version: 1, Name: "k", Group: "knowledge", Up: "CREATE TABLE k (id INTEGER)", Down: "DROP TABLE k"})
	if err := m1.Up(ctx); err != nil {
		t.Fatal(err)
	}
	m2 := New(db, WithDialect(DialectSQLite))
	m2.Register(Migration{Version: 1, Name: "a", Up: "CREATE TABLE a (id INTEGER, extra INTEGER)", Down: "DROP TABLE a"})
	m2.Register(Migration{Version: 2, Name: "b", Up: "CREATE TABLE b (id INTEGER)", Down: "DROP TABLE b"})
	st, err := m2.Status(ctx)
	if err != nil || len(st.Modified) != 1 || st.Modified[0].Version != 1 || len(st.Unregistered) != 1 || st.Unregistered[0].Version != 3 || len(st.Applied) != 4 {
		t.Fatalf("drift status=%+v err=%v", st, err)
	}
	if st, err := m1.Status(ctx); err != nil || len(st.Modified) != 0 || len(st.Unregistered) != 0 {
		t.Fatalf("clean status=%+v err=%v", st, err)
	}
}

func TestSplitStatementsKeepsQuotedSemis(t *testing.T) {
	for _, c := range []struct {
		name, body string
		want       []string
	}{
		{"plain", "SELECT 1; SELECT 2;", []string{"SELECT 1", "SELECT 2"}},
		{"no trailing semicolon", "SELECT 1;\nSELECT 2", []string{"SELECT 1", "SELECT 2"}},
		{"string", "SELECT ';'; SELECT 'it''s; here'", []string{"SELECT ';'", "SELECT 'it''s; here'"}},
		{"escape string", `SELECT E'a\';b'; SELECT 2`, []string{`SELECT E'a\';b'`, "SELECT 2"}},
		{"identifier", `SELECT 1 AS "a;b"; SELECT 2`, []string{`SELECT 1 AS "a;b"`, "SELECT 2"}},
		{"dollar body", "CREATE FUNCTION f() RETURNS int AS $$ SELECT 1; $$ LANGUAGE sql; SELECT 2",
			[]string{"CREATE FUNCTION f() RETURNS int AS $$ SELECT 1; $$ LANGUAGE sql", "SELECT 2"}},
		{"tagged dollar body", "DO $x$ BEGIN PERFORM 1; END $x$; SELECT 2", []string{"DO $x$ BEGIN PERFORM 1; END $x$", "SELECT 2"}},
		{"parameter is no tag", "SELECT $1; SELECT 2", []string{"SELECT $1", "SELECT 2"}},
		{"line comment", "-- a; b\nSELECT 1; -- c;\nSELECT 2", []string{"-- a; b\nSELECT 1", "-- c;\nSELECT 2"}},
		{"block comment", "/* a; /* nested; */ b; */ SELECT 1; SELECT 2", []string{"/* a; /* nested; */ b; */ SELECT 1", "SELECT 2"}},
		{"comment only piece", "SELECT 1; -- trailing note", []string{"SELECT 1"}},
		{"empty pieces", ";; SELECT 1;;", []string{"SELECT 1"}},
		{"begin atomic", "CREATE FUNCTION f() RETURNS int BEGIN ATOMIC SELECT CASE WHEN true THEN 1 END; SELECT 2; END; SELECT 3",
			[]string{"CREATE FUNCTION f() RETURNS int BEGIN ATOMIC SELECT CASE WHEN true THEN 1 END; SELECT 2; END", "SELECT 3"}},
		{"empty", "  \n", nil},
		{"unterminated string", "SELECT 1; SELECT 'a; b", []string{"SELECT 1", "SELECT 'a; b"}},
		{"unterminated dollar body", "SELECT 1; DO $$ x; y", []string{"SELECT 1", "DO $$ x; y"}},
		{"dollar opener at the end", "SELECT 1; SELECT $tag", []string{"SELECT 1", "SELECT $tag"}},
	} {
		if got := splitStatements(c.body); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}

func TestSplitStatementsKeepsRuleBody(t *testing.T) {
	body := "CREATE RULE r AS ON INSERT TO t DO INSTEAD (INSERT INTO a VALUES (1); INSERT INTO b VALUES (2)); SELECT 2"
	if got := splitStatements(body); !slices.Equal(got, []string{"CREATE RULE r AS ON INSERT TO t DO INSTEAD (INSERT INTO a VALUES (1); INSERT INTO b VALUES (2))", "SELECT 2"}) {
		t.Errorf("got %q", got)
	}
	if got := splitStatements("SELECT 1); SELECT 2"); !slices.Equal(got, []string{"SELECT 1)", "SELECT 2"}) {
		t.Errorf("got %q", got)
	}
}

func TestSplitStatementsSeparatesBeginAndAtomicIdentifiers(t *testing.T) {
	if got := splitStatements("SELECT begin, atomic FROM flags; SELECT 2"); !slices.Equal(got, []string{"SELECT begin, atomic FROM flags", "SELECT 2"}) {
		t.Errorf("got %q", got)
	}
}

func TestSplitStatementsEndsLineCommentAtCR(t *testing.T) {
	if got := splitStatements("-- comment\rSELECT 1; SELECT 2"); !slices.Equal(got, []string{"-- comment\rSELECT 1", "SELECT 2"}) {
		t.Errorf("got %q", got)
	}
}

func TestChecksumMismatchError_Message(t *testing.T) {
	msg := (&ChecksumMismatchError{Version: 7, Name: "add_index", Recorded: "abcdef0123456789abcdef", Current: "0011223344556677889900"}).Error()
	for _, want := range []string{"7", "add_index", "abcdef012345", "001122334455", "modified after"} {
		if !strings.Contains(msg, want) {
			t.Errorf("missing %q in %s", want, msg)
		}
	}
	if got := short("abc"); got != "abc" {
		t.Errorf("short(abc) = %q", got)
	}
}

func TestParseMigration_BadVersion(t *testing.T) {
	m, _ := newSQLiteMigrator(t)
	if err := m.RegisterFromReader(strings.NewReader("-- +migrate Version notanumber\n-- +migrate Up\nSELECT 1;")); err == nil {
		t.Fatal("expected error parsing non-numeric version")
	}
}

func TestUp_BadUpSQLErrors(t *testing.T) {
	m, db := newSQLiteMigrator(t)
	m.Register(Migration{Version: 1, Name: "bad", Up: "THIS IS NOT SQL"})
	if err := m.Up(context.Background()); err == nil {
		t.Fatal("expected Up to fail")
	}
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM _migrations").Scan(&n); err != nil || n != 0 {
		t.Fatalf("n=%d err=%v", n, err)
	}
}

func TestDown_BadDownSQLErrors(t *testing.T) {
	m, _ := newSQLiteMigrator(t)
	ctx := context.Background()
	m.Register(Migration{Version: 1, Name: "ok", Up: "CREATE TABLE d1 (id INTEGER)", Down: "NOT VALID SQL"})
	if err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	if err := m.Down(ctx, 1); err == nil {
		t.Fatal("expected Down to fail")
	}
	if st, err := m.Status(ctx); err != nil || len(st.Applied) != 1 {
		t.Fatalf("st=%+v err=%v", st, err)
	}
}

func TestInvalidTableName(t *testing.T) {
	_, db := newSQLiteMigrator(t)
	ctx := context.Background()
	m := New(db, WithDialect(DialectSQLite), WithTableName("bad name; DROP TABLE x"))
	if m.CreateMigrationsTable(ctx) == nil || m.Up(ctx) == nil || m.Force(ctx, 1, true) == nil {
		t.Fatal("expected invalid table name errors")
	}
}

func TestMissingUpDirectiveFailsLoud(t *testing.T) {
	for name, file := range map[string]string{
		"no up directive": "-- +migrate Version 1\n-- +migrate Name ghost\nCREATE TABLE ghost (id INTEGER);\n",
		"lower-case up":   "-- +migrate Version 1\n-- +migrate Name ghost\n-- +migrate up\nCREATE TABLE ghost (id INTEGER);\n-- +migrate Down\nDROP TABLE ghost;\n",
		"sql before up":   "-- +migrate Version 1\n-- +migrate Name ghost\nCREATE TABLE ghost (id INTEGER);\n-- +migrate Up\n-- +migrate Down\nDROP TABLE ghost;\n",
	} {
		t.Run(name, func(t *testing.T) {
			m, db := newSQLiteMigrator(t)
			if err := m.RegisterFromReader(strings.NewReader(file)); err != nil {
				return
			}
			if m.Up(context.Background()) == nil && upRowRecorded(t, m, 1) {
				t.Fatalf("SECURITY: [migrate] %q applied empty Up (ghost=%v)", name, tableExists(t, db, "ghost"))
			}
		})
	}
	t.Run("register empty up", func(t *testing.T) {
		m, _ := newSQLiteMigrator(t)
		if m.Register(Migration{Version: 1, Name: "ghost", Down: "DROP TABLE ghost;"}) == nil {
			t.Fatal("SECURITY: Register accepted empty Up")
		}
	})
}

func TestMigrationRefusesUnsectionedSQL(t *testing.T) {
	for _, tc := range []struct{ name, prefix string }{
		{"before Up", "CREATE TABLE a (id INTEGER);\n"},
		{"before Down", "-- +migrate NoTransaction\n/* header */ CREATE TABLE a (id INTEGER);\n-- +migrate Down\nDROP TABLE b;\n"},
		{"after SQLite comment", "/* /* */ CREATE TABLE a (id INTEGER);\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, db := newSQLiteMigrator(t)
			file := "-- +migrate Version 1\n-- +migrate Name example\n" + tc.prefix + "-- +migrate Up\nCREATE TABLE b (id INTEGER);\n"
			regErr := m.RegisterFromReader(strings.NewReader(file))
			if err := m.Up(context.Background()); err != nil {
				t.Fatal(err)
			}
			if regErr == nil || !strings.Contains(regErr.Error(), "outside any section") ||
				!strings.Contains(regErr.Error(), "if not yet applied, move it below -- +migrate Up (or into Down for rollback SQL)") ||
				!strings.Contains(regErr.Error(), "if already applied, remove it from this file and put it in a new migration") ||
				tableExists(t, db, "a") || tableExists(t, db, "b") || upRowRecorded(t, m, 1) {
				t.Fatalf("regErr=%v", regErr)
			}
		})
	}
}

func TestMigrationAcceptsNestedPGComment(t *testing.T) {
	m := New(nil, WithDialect(DialectPostgres))
	if err := m.RegisterFromReader(strings.NewReader("-- +migrate Version 1\n/* /* */ text still inside the outer comment */\n-- +migrate Up\nCREATE TABLE b (id INTEGER);\n")); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationAcceptsCommentPreamble(t *testing.T) {
	m, db := newSQLiteMigrator(t)
	file := " \t\n-- heading\n-- +migrate Version 1\n/* multi-line\n   comment with SQL: CREATE TABLE ignored (id INTEGER);\n*/ -- trailing comment\n-- +migrate Down\nDROP TABLE b;\n-- +migrate Up\nCREATE TABLE b (id INTEGER);\n"
	if err := m.RegisterFromReader(strings.NewReader(file)); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := m.Up(ctx); err != nil || !tableExists(t, db, "b") || !upRowRecorded(t, m, 1) {
		t.Fatalf("Up failed: %v", err)
	}
	if err := m.Down(ctx, 1); err != nil || tableExists(t, db, "b") || upRowRecorded(t, m, 1) {
		t.Fatalf("Down failed: %v", err)
	}
}

func TestDownChecksEveryTargetBeforeRollback(t *testing.T) {
	for _, tc := range []struct{ name, down string }{
		{"comment only", "-- irreversible\n/* DROP TABLE posts; */"},
		{"SQLite line comment with CR", "-- comment\rDROP TABLE posts;"},
		{"SQLite BOM before comment", "\ufeff-- comment"},
		{"unregistered", "DROP TABLE posts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, db := newSQLiteMigrator(t)
			latest := Migration{Version: 2, Up: "CREATE TABLE tags (id INTEGER)", Down: "DROP TABLE tags"}
			mustReg(t, m, Migration{Version: 1, Up: "CREATE TABLE posts (id INTEGER)", Down: tc.down})
			mustReg(t, m, latest)
			if err := m.Up(t.Context()); err != nil {
				t.Fatal(err)
			}
			want := ErrNoDown.Error()
			if tc.name == "unregistered" {
				want = "not registered"
				m = New(db, WithDialect(DialectSQLite))
				mustReg(t, m, latest)
			}
			if err := m.Down(t.Context(), 2); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("Down(2) = %v, want %q", err, want)
			}
			if !upRowRecorded(t, m, 1) || !upRowRecorded(t, m, 2) || !tableExists(t, db, "tags") {
				t.Error("Down changed state before refusing")
			}
		})
	}
}

type noDownCase struct {
	name, down, group, want string
	noTx, latest            bool
}

func checkDownRefusesWithoutDown(t *testing.T, c noDownCase) {
	t.Helper()
	m, db := newSQLiteMigrator(t)
	ctx := context.Background()
	blank := Migration{Version: 2, Name: "add_b", Group: c.group, Up: "CREATE TABLE b (id INTEGER);", Down: c.down, NoTransaction: c.noTx}
	other := Migration{Version: 1, Name: "add_a", Group: c.group, Up: "CREATE TABLE a (id INTEGER);", Down: "DROP TABLE a;"}
	if !c.latest {
		blank.Version, other.Version = 1, 2
	}
	mustReg(t, m, other)
	mustReg(t, m, blank)
	if err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	want := c.want
	if want == "" {
		want = fmt.Sprintf("migration %d (add_b): ", blank.Version)
	}
	if err := m.Down(ctx, 2); !errors.Is(err, ErrNoDown) || !strings.Contains(err.Error(), want) {
		t.Fatalf("Down = %v, want ErrNoDown naming %q", err, want)
	}
	var dirty int
	_ = db.QueryRow("SELECT COUNT(*) FROM _migrations WHERE dirty").Scan(&dirty)
	if !upRowRecorded(t, m, 1) || !upRowRecorded(t, m, 2) || dirty != 0 || !tableExists(t, db, "a") || !tableExists(t, db, "b") {
		t.Fatalf("state altered after refused Down (dirty=%d)", dirty)
	}
	if err := m.Up(ctx); err != nil {
		t.Errorf("Up after refusal: %v", err)
	}
	if !c.latest {
		if err := m.Down(ctx, 1); err != nil || upRowRecorded(t, m, 2) || tableExists(t, db, "a") {
			t.Fatalf("Down(1) failed: %v", err)
		}
	}
}

func TestDownRefusesMigrationWithoutDown(t *testing.T) {
	for _, c := range []noDownCase{
		{name: "no down, newest", down: "", latest: true},
		{name: "whitespace down, newest", down: " \n\t", latest: true},
		{name: "no down, no transaction", down: "", noTx: true, latest: true},
		{name: "no down, behind one that has one", down: ""},
		{name: "no down, in a group", down: "", latest: true, group: "knowledge", want: `(add_b) in group "knowledge"`},
	} {
		t.Run(c.name, func(t *testing.T) { checkDownRefusesWithoutDown(t, c) })
	}
}

func TestSweepMigrateGroupNameIsAtMost64(t *testing.T) {
	if ValidateGroupName(strings.Repeat("g", 64)) != nil || ValidateGroupName(strings.Repeat("g", 65)) == nil {
		t.Fatal("group name 64-byte bound broken")
	}
}

func TestSweepMigratePendingTiesBreakByGroup(t *testing.T) {
	m := New(nil)
	for _, g := range []string{"b", "a", ""} {
		mustReg(t, m, Migration{Version: 1, Group: g, Up: "SELECT 1"})
	}
	var got []string
	for _, mig := range pendingMigrations(m.selectedMigrations(nil), nil) {
		got = append(got, mig.Group)
	}
	if strings.Join(got, ",") != ",a,b" {
		t.Fatalf("order=%q", got)
	}
}

func TestSweepMigrateLockKeysAreFrozen(t *testing.T) {
	if AdvisoryLockKey != 6724469554113028193 || SeedAdvisoryLockKey != 7583194026157293042 {
		t.Fatalf("lock keys changed: %d %d", AdvisoryLockKey, SeedAdvisoryLockKey)
	}
}

func TestSweepMigrateHeartbeatOutlivesTheLease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lease.db")
	holder, other := openSQLiteFile(t, path), openSQLiteFile(t, path)
	release, err := AcquireSQLiteLease(context.Background(), holder, "_sweep_lock", 2*time.Second, "sweep")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	time.Sleep(3500 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if rel, err := AcquireSQLiteLease(ctx, other, "_sweep_lock", 2*time.Second, "sweep"); err == nil {
		rel()
		t.Fatal("contender stole renewed lease")
	} else if ctx.Err() == nil {
		t.Fatalf("contender failed before ctx: %v", err)
	}
}

func TestSweepMigrateStatusBackfillsIntegrityColumnsOnly(t *testing.T) {
	m, db := newSQLiteMigrator(t)
	mustExec(t, db, `CREATE TABLE _migrations (version BIGINT NOT NULL PRIMARY KEY, name TEXT NOT NULL DEFAULT '', applied_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP)`)
	mustReg(t, m, Migration{Group: "kb", Version: 1, Up: "CREATE TABLE sbi (id INT)"})
	if _, err := m.Status(context.Background()); err != nil {
		t.Fatal(err)
	}
	for col, want := range map[string]int{"checksum": 1, "dirty": 1, "group_name": 0} {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('_migrations') WHERE name = ?`, col).Scan(&n); err != nil || n != want {
			t.Errorf("col %s: %d want %d (%v)", col, n, want, err)
		}
	}
}

func TestSweepMigrateEnsureRidesOutAStartingServer(t *testing.T) {
	shortPing(t)
	db, mock, _ := sqlmock.New(sqlmock.MonitorPingsOption(true))
	defer db.Close()
	mock.ExpectPing().WillReturnError(errors.New("starting up"))
	mock.ExpectPing()
	mock.ExpectQuery("pg_database").WithArgs("app").WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
	if _, err := ensureDatabaseOn(context.Background(), db, "app", "app"); err != nil {
		t.Fatal(err)
	}
}

func TestSweepMigrateSQLiteNoTxTriggerIsOneExec(t *testing.T) {
	m := New(openSQLiteFile(t, filepath.Join(t.TempDir(), "trg.db")), WithDialect(DialectSQLite))
	mustReg(t, m, Migration{Version: 1, NoTransaction: true, Up: "CREATE TABLE a (x INT); CREATE TABLE b (x INT);\nCREATE TRIGGER t AFTER INSERT ON a BEGIN INSERT INTO b VALUES (1); INSERT INTO b VALUES (2); END;"})
	if err := m.Up(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestSweepMigrateEditedDownIsNotDrift(t *testing.T) {
	db := openSQLiteFile(t, filepath.Join(t.TempDir(), "down.db"))
	mk := func(down string) *Migrator {
		m := New(db, WithDialect(DialectSQLite))
		mustReg(t, m, Migration{Version: 1, Up: "CREATE TABLE a (x INT)", Down: down})
		return m
	}
	if err := mk("DROP TABLE a").Up(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := mk("DROP TABLE IF EXISTS a").Up(context.Background()); err != nil {
		t.Fatalf("edited Down tripped drift: %v", err)
	}
}
