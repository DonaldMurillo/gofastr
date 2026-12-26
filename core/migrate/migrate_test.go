package migrate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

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
