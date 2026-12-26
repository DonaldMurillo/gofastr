package migrate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/lib/pq"

	"github.com/DonaldMurillo/gofastr/internal/pgtest"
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
		"host=h user=u password='a dbname=old b' dbname=app", `host=h user=u password='it\'s dbname=old' dbname=app`,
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
