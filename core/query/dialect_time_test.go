package query

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func TestParseDBTimeAcceptsDriverShapes(t *testing.T) {
	want := time.Date(2026, 7, 20, 23, 59, 59, 0, time.UTC)
	for _, c := range []struct {
		name string
		src  any
	}{
		{"time.Time", want},
		{"*time.Time", &want},
		{"rfc3339", "2026-07-20T23:59:59Z"},
		{"rfc3339nano", "2026-07-20T23:59:59.000000000Z"},
		{"space offset", "2026-07-20 23:59:59+00:00"},
		{"space bare", "2026-07-20 23:59:59"},
		{"bytes", []byte("2026-07-20T23:59:59Z")},
	} {
		got, err := ParseDBTime(c.src)
		if err != nil || !got.Equal(want) {
			t.Fatalf("%s: got %v, err %v", c.name, got, err)
		}
	}
}

func TestParseDBTimeRejectsUnsupported(t *testing.T) {
	var nilTime *time.Time
	for _, src := range []any{nil, nilTime, 42, "not-a-time", []byte("still not")} {
		if _, err := ParseDBTime(src); err == nil {
			t.Errorf("ParseDBTime(%#v) accepted", src)
		}
	}
	if _, err := ParseDBTimeString("2026/07/20"); err == nil {
		t.Error("ParseDBTimeString accepted slash date")
	}
}

func TestProbeSQLiteBindLayout(t *testing.T) {
	db := sqltest.OpenMemory(t)
	layout := ProbeSQLiteBindLayout(context.Background(), db)
	ref := time.Date(2001, 2, 3, 4, 5, 6, 789012345, time.UTC)
	var got string
	if err := db.QueryRow(`SELECT CAST($1 AS TEXT)`, ref).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if ref.Format(layout) != got {
		t.Fatalf("layout %q renders %q, driver bound %q", layout, ref.Format(layout), got)
	}
	closed, _ := sql.Open("sqlite3", ":memory:")
	closed.Close()
	if got := ProbeSQLiteBindLayout(context.Background(), closed); got != time.RFC3339Nano {
		t.Fatalf("closed db: got %q, want RFC3339Nano", got)
	}
}

func TestIsPostgres(t *testing.T) {
	if IsPostgres(sqltest.OpenMemory(t)) {
		t.Fatal("sqlite reported as Postgres")
	}
	pg, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close()
	mock.ExpectQuery("SELECT version").WillReturnRows(sqlmock.NewRows([]string{"version"}).AddRow("PostgreSQL 16.2 on aarch64"))
	if !IsPostgres(pg) {
		t.Fatal("PostgreSQL banner not recognised")
	}
	mock.ExpectQuery("SELECT version").WillReturnError(sql.ErrConnDone)
	if IsPostgres(pg) {
		t.Fatal("failed probe must report not-Postgres")
	}
}

func TestSafeTableName(t *testing.T) {
	for _, ok := range []string{"jobs", "_gofastr_queue", "Events2", "a", strings.Repeat("a", MaxIdentBytes)} {
		if !SafeTableName(ok) {
			t.Errorf("SafeTableName(%q) = false", ok)
		}
	}
	for _, bad := range []string{"", "1tbl", "public.jobs", "jobs;", "jo bs", "select", "USERS", "Sessions", strings.Repeat("a", MaxIdentBytes+1)} {
		if SafeTableName(bad) {
			t.Errorf("SafeTableName(%q) = true", bad)
		}
	}
	if !ReservedIdent("DROP") || ReservedIdent("dropped") || ReservedIdent("u\u017fers") {
		t.Error("ReservedIdent must match whole words ASCII case-insensitively")
	}
}

func TestSanitizeDirectionASCIIOnly(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"asc", "ASC"}, {" DESC ", "DESC"}, {"de\u017fc", ""}, {"a\u017fc", ""}, {"sideways", ""},
	} {
		if got := sanitizeDirection(tc.in); got != tc.want {
			t.Errorf("sanitizeDirection(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSQLiteTimeFixes(t *testing.T) {
	at := time.Date(2026, 7, 20, 23, 59, 59, 0, time.UTC)
	canonical := at.Format(time.RFC3339Nano)
	legacy := at.Format("2006-01-02 15:04:05")
	fixes, err := SQLiteTimeFixes(time.RFC3339Nano, []StoredTime{
		{Col: "a", Raw: nil}, {Col: "b", Raw: canonical}, {Col: "c", Raw: legacy}, {Col: "d", Raw: []byte(legacy)},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []TimeFix{{Col: "c", Read: legacy, At: at}, {Col: "d", Read: legacy, At: at}}
	if len(fixes) != len(want) {
		t.Fatalf("fixes = %v, want %v", fixes, want)
	}
	for i := range want {
		if fixes[i].Col != want[i].Col || fixes[i].Read != want[i].Read || !fixes[i].At.Equal(want[i].At) {
			t.Fatalf("fix %d = %+v, want %+v", i, fixes[i], want[i])
		}
	}
	if _, err := SQLiteTimeFixes(time.RFC3339Nano, []StoredTime{{Col: "e", Raw: int64(5)}}); err == nil {
		t.Fatal("non-text accepted")
	}
	if _, err := SQLiteTimeFixes(time.RFC3339Nano, []StoredTime{{Col: "f", Raw: "not a time"}}); err == nil {
		t.Fatal("unparseable value accepted")
	}
}

type probeStep struct {
	banner string
	err    error
	delay  time.Duration
}

type probeConnector struct {
	steps []probeStep
	calls atomic.Int32
}

type probeConn struct{ c *probeConnector }
type singleRow struct {
	val  string
	done bool
}

func (c *probeConnector) Connect(context.Context) (driver.Conn, error) { return &probeConn{c: c}, nil }
func (c *probeConnector) Driver() driver.Driver                        { return nil }
func (*probeConn) Prepare(string) (driver.Stmt, error)                 { return nil, errors.New("unused") }
func (*probeConn) Close() error                                        { return nil }
func (*probeConn) Begin() (driver.Tx, error)                           { return nil, errors.New("unused") }
func (*singleRow) Columns() []string                                   { return []string{"version"} }
func (*singleRow) Close() error                                        { return nil }
func (r *singleRow) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	dest[0] = r.val
	return nil
}

func (p *probeConn) QueryContext(ctx context.Context, _ string, _ []driver.NamedValue) (driver.Rows, error) {
	idx := int(p.c.calls.Add(1)) - 1
	if idx >= len(p.c.steps) {
		return nil, errors.New("unexpected extra probe call")
	}
	step := p.c.steps[idx]
	if step.delay > 0 {
		tm := time.NewTimer(step.delay)
		select {
		case <-ctx.Done():
			tm.Stop()
			return nil, ctx.Err()
		case <-tm.C:
		}
	}
	if step.err != nil {
		return nil, step.err
	}
	return &singleRow{val: step.banner}, nil
}

func openProbeDB(t *testing.T, steps ...probeStep) (*sql.DB, *probeConnector) {
	t.Helper()
	conn := &probeConnector{steps: steps}
	db := sql.OpenDB(conn)
	t.Cleanup(func() { _ = db.Close() })
	return db, conn
}

func TestProbePostgresStrict(t *testing.T) {
	t.Run("postgres banner", testProbePostgresBanner)
	t.Run("deterministic sqlite error returns false without retry", testProbeDeterministicSQLite)
	t.Run("transient failure recovers on retry", testProbeTransientRecovery)
	t.Run("persistent transient failure fails closed and redacts dsn", testProbeTransientRedactsDSN)
	t.Run("quoted deterministic phrase is treated as transient", testProbeQuotedPhraseTransient)
	t.Run("respects caller deadline", testProbeRespectsDeadline)
}

func testProbePostgresBanner(t *testing.T) {
	db, conn := openProbeDB(t, probeStep{banner: "PostgreSQL 16.4"})
	if pg, err := ProbePostgresStrict(t.Context(), db); err != nil || !pg || conn.calls.Load() != 1 {
		t.Fatalf("got (%v, %v, calls=%d)", pg, err, conn.calls.Load())
	}
}

func testProbeDeterministicSQLite(t *testing.T) {
	for _, msg := range []string{"SQL logic error: no such function: version", "unknown function: version", `near "version": syntax error`} {
		db, conn := openProbeDB(t, probeStep{err: errors.New(msg)})
		if pg, err := ProbePostgresStrict(t.Context(), db); err != nil || pg || conn.calls.Load() != 1 {
			t.Fatalf("%q: got (%v, %v, calls=%d)", msg, pg, err, conn.calls.Load())
		}
	}
}

func testProbeTransientRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, conn := openProbeDB(t, probeStep{err: errors.New("connection reset by peer")}, probeStep{banner: "PostgreSQL 16.4"})
		if pg, err := ProbePostgresStrict(t.Context(), db); err != nil || !pg || conn.calls.Load() != 2 {
			t.Fatalf("got (%v, %v, calls=%d)", pg, err, conn.calls.Load())
		}
	})
}

func testProbeTransientRedactsDSN(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		secretErr := errors.New(`parse "postgres://admin:supersecret@db.internal:5432/app": invalid host`)
		db, conn := openProbeDB(t, probeStep{err: secretErr}, probeStep{err: secretErr}, probeStep{err: secretErr})
		pg, err := ProbePostgresStrict(t.Context(), db)
		if err == nil || pg || strings.Contains(err.Error(), "supersecret") || conn.calls.Load() != 3 {
			t.Fatalf("got (%v, %v, calls=%d)", pg, err, conn.calls.Load())
		}
	})
}

func testProbeQuotedPhraseTransient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		quoted := errors.New(`pq: role "no such function" does not exist`)
		db, conn := openProbeDB(t, probeStep{err: quoted}, probeStep{err: quoted}, probeStep{err: quoted})
		if _, err := ProbePostgresStrict(t.Context(), db); err == nil || conn.calls.Load() != 3 {
			t.Fatalf("got err=%v calls=%d", err, conn.calls.Load())
		}
	})
}

func testProbeRespectsDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, _ := openProbeDB(t, probeStep{err: errors.New("connection refused")}, probeStep{delay: 5 * time.Second, err: errors.New("connection refused")})
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()
		if _, err := ProbePostgresStrict(ctx, db); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want DeadlineExceeded", err)
		}
	})
}

func TestIndexOn(t *testing.T) {
	for _, tt := range []struct {
		sqlite            bool
		name, table, want string
	}{
		{false, `"x_idx"`, `"events"`, `"x_idx" ON "events"`},
		{true, `"x_idx"`, `"events"`, `"x_idx" ON "events"`},
		{false, `"x_idx"`, `"main"."events"`, `"x_idx" ON "main"."events"`},
		{true, `"x_idx"`, `"main"."events"`, `"main"."x_idx" ON "events"`},
		{false, "x_idx", "app.events", "x_idx ON app.events"},
		{true, "x_idx", "app.events", "app.x_idx ON events"},
	} {
		if got := IndexOn(tt.sqlite, tt.name, tt.table); got != tt.want {
			t.Errorf("IndexOn(%v, %q, %q) = %q, want %q", tt.sqlite, tt.name, tt.table, got, tt.want)
		}
	}
}

func TestSQLitePragma(t *testing.T) {
	for _, tt := range []struct{ table, want string }{
		{`"events"`, `PRAGMA table_info("events")`},
		{`"main"."events"`, `PRAGMA "main".table_info("events")`},
		{"main.events", "PRAGMA main.table_info(events)"},
	} {
		if got := SQLitePragma("table_info", tt.table); got != tt.want {
			t.Errorf("SQLitePragma(%q) = %q, want %q", tt.table, got, tt.want)
		}
	}
}

func TestIndexOnSQLiteQualifiedRuns(t *testing.T) {
	db := sqltest.OpenMemory(t)
	if _, err := db.Exec(`CREATE TABLE "main"."events" (a TEXT)`); err != nil {
		t.Fatal(err)
	}
	for _, ix := range []struct{ kind, name string }{{"", "main.events_a_idx"}, {"UNIQUE ", "main.events_a_key"}} {
		stmt := "CREATE " + ix.kind + "INDEX IF NOT EXISTS " + IndexOn(true, QuoteIndexName(ix.name), QuoteFolded("main.events")) + " (a)"
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND tbl_name = 'events'`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("indexes = %d, err = %v, want 2", n, err)
	}
}

func postsDB(t *testing.T) *sql.DB {
	t.Helper()
	db := sqltest.OpenMemory(t)
	if _, err := db.Exec(`CREATE TABLE posts (id TEXT, tenant_id TEXT, status TEXT, name TEXT);
INSERT INTO posts VALUES
  ('a1','A','draft','x'),
  ('b1','B','draft','y'),
  ('b2','B','pub','a%b');`); err != nil {
		t.Fatal(err)
	}
	return db
}

func queryIDs(t *testing.T, db *sql.DB, q string, args []any) []string {
	t.Helper()
	rows, err := db.Query(q, args...)
	if err != nil {
		t.Fatalf("query failed\n  sql:  %q\n  args: %v\n  err:  %v", q, args, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

func first(sql string, _ []any) string { return sql }

func assertSQLContains(t *testing.T, sql string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(sql, w) {
			t.Errorf("SQL = %q, want to contain %q", sql, w)
		}
	}
}

func assertExactSQLArgs(t *testing.T, gotSQL string, gotArgs []any, wantSQL string, wantArgs []any) {
	t.Helper()
	if gotSQL != wantSQL {
		t.Errorf("SQL = %q, want %q", gotSQL, wantSQL)
	}
	if !reflect.DeepEqual(gotArgs, wantArgs) {
		t.Errorf("args = %#v, want %#v", gotArgs, wantArgs)
	}
}

func TestSelectWithWhere(t *testing.T) {
	sql, args := Select("id", "name").From("users").Where("age > $1", 21).Build()
	assertExactSQLArgs(t, sql, args, "SELECT id, name FROM users WHERE (age > $1)", []any{21})
}

func TestMultipleWhere(t *testing.T) {
	sql, args := Select("*").From("users").Where("age > $1", 21).Where("status = $1", "active").Build()
	assertSQLContains(t, sql, "WHERE", "AND", "$1", "$2")
	if !reflect.DeepEqual(args, []any{21, "active"}) {
		t.Errorf("args = %v, want [21 active]", args)
	}
}

func TestOrWhere(t *testing.T) {
	sql, args := Select("*").From("users").Where("role = $1", "admin").OrWhere("role = $1", "superadmin").Build()
	assertSQLContains(t, sql, "OR")
	if len(args) != 2 {
		t.Errorf("args = %v, want 2 args", args)
	}
}

func TestJoin(t *testing.T) {
	sql, args := Select("users.id", "orders.total").From("users").Join("orders", "orders.user_id = users.id").Where("users.active = $1", true).Build()
	assertSQLContains(t, sql, "JOIN orders ON orders.user_id = users.id")
	if !reflect.DeepEqual(args, []any{true}) {
		t.Errorf("args = %v, want [true]", args)
	}
}

func TestLeftJoin(t *testing.T) {
	sql, _ := Select("users.name", "profiles.bio").From("users").LeftJoin("profiles", "profiles.user_id = users.id").Build()
	assertSQLContains(t, sql, "LEFT JOIN profiles ON profiles.user_id = users.id")
}

func TestOrderLimitOffset(t *testing.T) {
	sql, args := Select("*").From("users").Order("name", "ASC").Limit(10).Offset(20).Build()
	assertSQLContains(t, sql, "ORDER BY name ASC", "LIMIT $1", "OFFSET $2")
	if !reflect.DeepEqual(args, []any{10, 20}) {
		t.Errorf("args = %v, want [10 20]", args)
	}
}

func TestCursorForward(t *testing.T) {
	sql, args := Select("*").From("users").Cursor("id", 42, "forward").Limit(10).Build()
	assertSQLContains(t, sql, "id > $1", "ORDER BY id")
	if len(args) != 2 {
		t.Errorf("args = %v, want 2 args", args)
	}
}

func TestCursorBackward(t *testing.T) {
	sql, args := Select("*").From("users").Cursor("id", 100, "backward").Limit(10).Build()
	assertSQLContains(t, sql, "id < $1")
	if args[0].(int) != 100 {
		t.Errorf("args[0] = %v, want 100", args[0])
	}
}

func TestInsertWithReturning(t *testing.T) {
	sql, args := Insert("users").Columns("name", "email", "age").Values("Alice", "alice@example.com", 30).Returning("id", "created_at").Build()
	assertExactSQLArgs(t, sql, args, "INSERT INTO users (name, email, age) VALUES ($1, $2, $3) RETURNING id, created_at", []any{"Alice", "alice@example.com", 30})
}

func TestUpdateWithSetAndWhere(t *testing.T) {
	sql, args := Update("users").Set("name", "Bob").Set("age", 25).Where("id = $1", 1).Returning("id", "updated_at").Build()
	assertSQLContains(t, sql, "UPDATE users", "SET name = $1, age = $2", "WHERE (id = $3)", "RETURNING id, updated_at")
	if !reflect.DeepEqual(args, []any{"Bob", 25, 1}) {
		t.Errorf("args = %v", args)
	}
}

func TestDeleteWithWhere(t *testing.T) {
	sql, args := Delete("users").Where("id = $1", 5).Build()
	assertExactSQLArgs(t, sql, args, "DELETE FROM users WHERE (id = $1)", []any{5})
}

func TestDeleteReturning(t *testing.T) {
	sql, _ := Delete("users").Where("id = $1", 5).Returning("id", "name").Build()
	if want := "DELETE FROM users WHERE (id = $1) RETURNING id, name"; sql != want {
		t.Errorf("SQL = %q, want %q", sql, want)
	}
}

func TestUpdateOwnsWhereArguments(t *testing.T) {
	binds := []any{5}
	update := Update("users").Where("id = $9", binds...).Set("name", "new")
	binds[0] = 7
	sql, args := update.Build()
	assertExactSQLArgs(t, sql, args, "UPDATE users SET name = $1 WHERE (id = $2)", []any{"new", 5})
	sql, args = update.Matching("id")
	assertExactSQLArgs(t, sql, args, "SELECT id FROM users WHERE (id = $1)", []any{5})
}

func TestWriteMatching(t *testing.T) {
	sql, args := Delete("users").Where("id = $1", 5).Where("deleted_at IS NULL").Matching("id", "name")
	assertExactSQLArgs(t, sql, args, "SELECT id, name FROM users WHERE (id = $1) AND (deleted_at IS NULL)", []any{5})
	sql, args = Update("users").Set("name", "x").Where("id = $1", 5).Where("org = $1", 7).Matching("id")
	assertExactSQLArgs(t, sql, args, "SELECT id FROM users WHERE (id = $1) AND (org = $2)", []any{5, 7})
}

func TestDeleteMultipleWhere(t *testing.T) {
	sql, args := Delete("users").Where("id = $1", 5).Where("status = $1", "inactive").Build()
	assertSQLContains(t, sql, "AND", "$1", "$2")
	if len(args) != 2 {
		t.Errorf("args = %v", args)
	}
}

func TestCount(t *testing.T) {
	sql, args := Count("users").Where("active = $1", true).Build()
	assertExactSQLArgs(t, sql, args, "SELECT COUNT(*) FROM users WHERE (active = $1)", []any{true})
}

func TestCountMultipleWhere(t *testing.T) {
	sql, args := Count("orders").Where("status = $1", "pending").Where("total > $1", 100.0).Build()
	assertSQLContains(t, sql, "SELECT COUNT(*) FROM orders", "AND")
	if len(args) != 2 {
		t.Errorf("args = %v", args)
	}
}

func TestSelectNoClauses(t *testing.T) {
	sql, args := Select("id", "name").From("users").Build()
	if sql != "SELECT id, name FROM users" || len(args) != 0 {
		t.Errorf("got %q %v", sql, args)
	}
}

func TestSelectAllColumns(t *testing.T) {
	sql, _ := Select("*").From("users").Build()
	assertSQLContains(t, sql, "SELECT *")
}

func TestComplexQuery(t *testing.T) {
	sql, args := Select("u.id", "u.name", "p.title").
		From("users u").LeftJoin("posts p", "p.author_id = u.id").
		Where("u.active = $1", true).Where("u.role = $1", "admin").
		Order("u.name", "ASC").Limit(10).Offset(0).Build()
	assertSQLContains(t, sql, "LEFT JOIN posts p ON p.author_id = u.id", "WHERE", "AND", "ORDER BY u.name ASC")
	if len(args) != 4 {
		t.Errorf("args = %v, want 4", args)
	}
}

func TestBuildIdempotent(t *testing.T) {
	qb := Select("id").From("users").Where("active = $1", true).Limit(10).Offset(5)
	sql1, args1 := qb.Build()
	sql2, args2 := qb.Build()
	if sql1 != sql2 || len(args1) != len(args2) {
		t.Errorf("Build not idempotent: %q %v vs %q %v", sql1, args1, sql2, args2)
	}
}

func TestCursorThenWherePlaceholderOrdering(t *testing.T) {
	sql, args := Select("id", "name").From("posts").Cursor("id", 100, "forward").Where("status = $1", "published").Build()
	if strings.Count(sql, "$1") != 1 || strings.Count(sql, "$2") != 1 || len(args) != 2 || args[0].(int) != 100 {
		t.Fatalf("got %q %v", sql, args)
	}
}

func TestMultipleCursorsPlaceholderOrdering(t *testing.T) {
	sql, args := Select("id").From("posts").Cursor("id", 50, "forward").Cursor("created_at", "2024-01-01", "forward").Build()
	if strings.Count(sql, "$1") != 1 || strings.Count(sql, "$2") != 1 || len(args) != 2 {
		t.Errorf("got %q %v", sql, args)
	}
}

func TestCursorAddsNoSecondOrderKeyForOrderedColumn(t *testing.T) {
	sql, args := Select("*").From("posts").Order("id", "ASC").Cursor("id", 7, "forward").Limit(5).Build()
	if strings.Count(sql, "id ASC") != 1 || !strings.Contains(sql, "id > $1") || len(args) != 2 {
		t.Fatalf("SQL = %q args = %v", sql, args)
	}
	other, _ := Select("*").From("posts").Order("seq", "ASC").Cursor("id", 7, "forward").Build()
	assertSQLContains(t, other, "ORDER BY seq ASC, id ASC")
}

func TestCursorReusesQualifiedKeywordOrder(t *testing.T) {
	db := postsDB(t)
	if _, err := db.Exec(`ALTER TABLE posts ADD COLUMN "order" TEXT; UPDATE posts SET "order" = id`); err != nil {
		t.Fatal(err)
	}
	for _, column := range []string{QuoteKeyword("posts.order"), "POSTS.order", `"posts"."order"`} {
		q, args := Select("id").From("posts").Order(column, "ASC").Cursor("posts.order", "b2", "backward").Limit(1).Build()
		if ids := queryIDs(t, db, q, args); !slices.Equal(ids, []string{"b1"}) {
			t.Errorf("got %v, want [b1] (%s)", ids, q)
		}
	}
	q, _ := Select("id").From("posts").Order(`"Posts"."order"`, "ASC").Cursor("posts.order", "b2", "backward").Build()
	assertSQLContains(t, q, `ORDER BY "Posts"."order" ASC, posts."order" DESC`)
}

func TestCursorReturnsAdjacentRowWithExistingOrder(t *testing.T) {
	db := postsDB(t)
	for _, tc := range []struct{ column, order, cursor, direction string }{
		{"id", "ASC", "b2", "backward"},
		{"id", "DESC", "a1", "forward"},
		{"ID", "ASC", "b2", "backward"},
	} {
		q, args := Select("id").From("posts").Order(tc.column, tc.order).Cursor("id", tc.cursor, tc.direction).Limit(1).Build()
		if ids := queryIDs(t, db, q, args); !slices.Equal(ids, []string{"b1"}) {
			t.Errorf("%s from %s = %v, want [b1] (%s)", tc.direction, tc.cursor, ids, q)
		}
	}
}

func TestEveryBuilderRendersColumnsAlike(t *testing.T) {
	cols := []string{"id", "Order", "t.user", "a b", "x;--y", "*"}
	const want = `id, "order", t."user", !, !, *`
	sel, _ := Select(cols...).From("t").Build()
	ins, _ := Insert("t").Columns("id", "Order", "a b", "x;--y").Values(1, 2, 3, 4).Returning(cols...).Build()
	upd, _ := Update("t").Set("n", 1).Returning(cols...).Build()
	updMatch, _ := Update("t").Matching(cols...)
	del, _ := Delete("t").Returning(cols...).Build()
	delMatch, _ := Delete("t").Matching(cols...)
	for _, c := range []struct{ site, sql, prefix, suffix string }{
		{"select", sel, "SELECT ", " FROM"},
		{"insert returning", ins, " RETURNING ", ""},
		{"update returning", upd, " RETURNING ", ""},
		{"update matching", updMatch, "SELECT ", " FROM"},
		{"delete returning", del, " RETURNING ", ""},
		{"delete matching", delMatch, "SELECT ", " FROM"},
	} {
		if !strings.Contains(c.sql, c.prefix+want+c.suffix) {
			t.Errorf("%s: %q missing %q", c.site, c.sql, c.prefix+want+c.suffix)
		}
	}
	if !strings.Contains(ins, `(id, "order", !, !) VALUES`) {
		t.Errorf("insert columns: %q does not hold single-ident column list", ins)
	}
}

func TestTransactionRollsBackOnPanic(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectBegin()
	mock.ExpectRollback()
	func() {
		defer func() {
			if recover() != "callback failed" {
				t.Error("callback panic was not preserved")
			}
		}()
		_ = Transaction(context.Background(), db, func(_ *sql.Tx) error { panic("callback failed") })
	}()
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestRenumberPreservesQuotedIdentifiers(t *testing.T) {
	if got, want := renumberPlaceholders(`"column$7" = $1 AND "escaped""$8" = $2`, 3), `"column$7" = $3 AND "escaped""$8" = $4`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestInsertDefaultValues(t *testing.T) {
	got, args := Insert("records").Returning("id").Build()
	if !strings.Contains(got, " DEFAULT VALUES RETURNING id") || len(args) != 0 {
		t.Fatalf("default insert = %s %v", got, args)
	}
}

func assertBuildPanics(t *testing.T, fn func(), want string) {
	t.Helper()
	defer func() {
		if got := recover(); got != want {
			t.Fatalf("Build panic = %#v, want %q", got, want)
		}
	}()
	fn()
}

func TestUpdateWithoutAssignmentsPanics(t *testing.T) {
	for _, tc := range []struct {
		name    string
		builder *UpdateBuilder
		want    string
	}{
		{"bare", Update("records"), "query: UPDATE records has no Set assignments"},
		{"with clauses", Update("notes").Where("id = $1", 42).Returning("id"), "query: UPDATE notes has no Set assignments"},
	} {
		t.Run(tc.name, func(t *testing.T) { assertBuildPanics(t, func() { tc.builder.Build() }, tc.want) })
	}
}

func TestInsertMismatchedCountsPanics(t *testing.T) {
	for _, tc := range []struct {
		name    string
		builder *InsertBuilder
		want    string
	}{
		{"columns only", Insert("users").Columns("a"), "query: INSERT users has mismatched Columns and Values counts (1 columns, 0 values)"},
		{"values only", Insert("users").Values(1), "query: INSERT users has mismatched Columns and Values counts (0 columns, 1 values)"},
		{"fewer values", Insert("users").Columns("a", "b").Values(1), "query: INSERT users has mismatched Columns and Values counts (2 columns, 1 values)"},
		{"more values", Insert("users").Columns("a").Values(1, 2).Returning("id"), "query: INSERT users has mismatched Columns and Values counts (1 columns, 2 values)"},
	} {
		t.Run(tc.name, func(t *testing.T) { assertBuildPanics(t, func() { tc.builder.Build() }, tc.want) })
	}
}

func TestOffsetWithoutLimitRunsOnSQLite(t *testing.T) {
	db := sqltest.OpenMemory(t)
	if _, err := db.Exec(`CREATE TABLE items (id INTEGER PRIMARY KEY); INSERT INTO items (id) VALUES (1), (2), (3)`); err != nil {
		t.Fatal(err)
	}
	q, args := Select("id").From("items").Order("id", "ASC").Offset(1).Build()
	if got := queryIDs(t, db, q, args); !slices.Equal(got, []string{"2", "3"}) {
		t.Fatalf("offset 1 = %v, want [2 3]", got)
	}
}

func TestOrderTermPinsPostgresNullPosition(t *testing.T) {
	for _, c := range []struct {
		column, dir string
		pin         bool
		want        string
	}{
		{"views", "ASC", false, "views ASC"},
		{"views", "DESC", false, "views DESC"},
		{"views", "", false, "views"},
		{"views", "ASC", true, "views ASC NULLS LAST"},
		{"views", "asc", true, "views ASC NULLS LAST"},
		{"views", "", true, "views NULLS LAST"},
		{"views", "DESC", true, "views DESC NULLS FIRST"},
		{"order", "DESC", true, `"order" DESC NULLS FIRST`},
		{`"views"`, "", true, `"views" NULLS LAST`},
		{"views", "DESC; DROP TABLE t", true, "views NULLS LAST"},
	} {
		if got := OrderTerm(c.column, c.dir, c.pin); got != c.want {
			t.Errorf("OrderTerm(%q, %q, %v) = %q, want %q", c.column, c.dir, c.pin, got, c.want)
		}
	}
	if sql, _ := Select("id").From("posts").OrderPinNulls("views", "DESC").Order("id", "ASC").Build(); sql != "SELECT id FROM posts ORDER BY views DESC NULLS FIRST, id ASC" {
		t.Errorf("Build = %q", sql)
	}
}

func TestScopeAfterOrWhereBindsToTheWholePredicate(t *testing.T) {
	db := postsDB(t)
	qb := Select("id").From("posts").Where("status = $1", "draft").OrWhere("status = $1", "pub")
	qb.Where("tenant_id = $1", "A")
	q, args := qb.Build()
	if got := queryIDs(t, db, q, args); !slices.Equal(got, []string{"a1"}) {
		t.Fatalf("tenant-A scope = %v, want [a1] (%s)", got, q)
	}
	q, args = Select("id").From("posts").Where("status = $1", "draft").OrWhere("status = $1", "pub").Cursor("id", "b1", "forward").Build()
	if got := queryIDs(t, db, q, args); !slices.Equal(got, []string{"b2"}) {
		t.Fatalf("cursor after OrWhere = %v, want [b2] (%s)", got, q)
	}
}

func TestWhereConnectorsFoldLeftToRight(t *testing.T) {
	build := func(conns ...string) string {
		qb := Select("*").From("t")
		for i, c := range conns {
			cond := fmt.Sprintf("c%d = $1", i)
			if c == "OR" {
				qb.OrWhere(cond, i)
			} else {
				qb.Where(cond, i)
			}
		}
		q, _ := qb.Build()
		return strings.TrimPrefix(q, "SELECT * FROM t WHERE ")
	}
	for _, tc := range []struct {
		conns []string
		want  string
	}{
		{[]string{"AND", "AND", "AND"}, "(c0 = $1) AND (c1 = $2) AND (c2 = $3)"},
		{[]string{"AND", "AND", "OR"}, "(c0 = $1) AND (c1 = $2) OR (c2 = $3)"},
		{[]string{"AND", "OR", "AND"}, "((c0 = $1) OR (c1 = $2)) AND (c2 = $3)"},
		{[]string{"AND", "OR", "OR", "AND", "AND"}, "((c0 = $1) OR (c1 = $2) OR (c2 = $3)) AND (c3 = $4) AND (c4 = $5)"},
		{[]string{"AND", "OR", "AND", "OR", "AND"}, "(((c0 = $1) OR (c1 = $2)) AND (c2 = $3) OR (c3 = $4)) AND (c4 = $5)"},
		{[]string{"OR", "AND"}, "(c0 = $1) AND (c1 = $2)"},
	} {
		if got := build(tc.conns...); got != tc.want {
			t.Errorf("%v = %s, want %s", tc.conns, got, tc.want)
		}
	}
}

func evalLeftFold(row, n int, conns []string) bool {
	acc := row&1 == 1
	for k := 1; k < n; k++ {
		bit := row>>k&1 == 1
		if conns[k-1] == "OR" {
			acc = acc || bit
		} else {
			acc = acc && bit
		}
	}
	return acc
}

func buildBitChain(n, mask int) (*QueryBuilder, []string) {
	qb := Select("id").From("bits").Where("b0 = $1", 1)
	conns := make([]string, 0, n-1)
	for k := 1; k < n; k++ {
		cond := fmt.Sprintf("b%d = $1", k)
		if mask>>(k-1)&1 == 1 {
			qb.OrWhere(cond, 1)
			conns = append(conns, "OR")
		} else {
			qb.Where(cond, 1)
			conns = append(conns, "AND")
		}
	}
	return qb, conns
}

func TestWhereChainsMatchALeftFoldOnSQLite(t *testing.T) {
	db := postsDB(t)
	if _, err := db.Exec(`CREATE TABLE bits (id TEXT, b0 INT, b1 INT, b2 INT, b3 INT, b4 INT)`); err != nil {
		t.Fatal(err)
	}
	const n = 5
	for row := range 1 << n {
		if _, err := db.Exec(`INSERT INTO bits VALUES (?, ?, ?, ?, ?, ?)`, fmt.Sprint(row), row&1, row>>1&1, row>>2&1, row>>3&1, row>>4&1); err != nil {
			t.Fatal(err)
		}
	}
	for mask := range 1 << (n - 1) {
		qb, conns := buildBitChain(n, mask)
		var want []string
		for row := range 1 << n {
			if evalLeftFold(row, n, conns) {
				want = append(want, fmt.Sprint(row))
			}
		}
		slices.Sort(want)
		q, args := qb.Build()
		if got := queryIDs(t, db, q, args); !slices.Equal(got, want) {
			t.Errorf("connectors %v sql=%s got=%v want=%v", conns, q, got, want)
		}
	}
}

func TestWhere_PlaceholdersAreRenumberedPositionally(t *testing.T) {
	q, args := Select("*").From("t").Where("a = $1 OR b = $1", "x", "y").Build()
	assertExactSQLArgs(t, q, args, "SELECT * FROM t WHERE (a = $1 OR b = $2)", []any{"x", "y"})
}

func TestWhere_QuotedLiteralNotRenumbered(t *testing.T) {
	q, args := Select("*").From("t").Where("label = '$5 off' AND x = $1", "v").Build()
	assertExactSQLArgs(t, q, args, "SELECT * FROM t WHERE (label = '$5 off' AND x = $1)", []any{"v"})
}

func TestWhere_EscapedQuoteInLiteral(t *testing.T) {
	q, args := Select("*").From("t").Where("m = 'it''s $9 here' AND y = $1", "v").Build()
	assertExactSQLArgs(t, q, args, "SELECT * FROM t WHERE (m = 'it''s $9 here' AND y = $1)", []any{"v"})
}

func TestWhere_RenumberStartsFromBuilderOffset(t *testing.T) {
	q, args := Select("*").From("t").Where("a = $1", "x").Where("b = $1 OR c = $1", "y", "z").Build()
	assertExactSQLArgs(t, q, args, "SELECT * FROM t WHERE (a = $1) AND (b = $2 OR c = $3)", []any{"x", "y", "z"})
}

func TestRenumberLeavesLiteralsAlone(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"single-quoted literal", `note = '$5 off' AND id = $1`, `note = '$5 off' AND id = $1`},
		{"doubled quote inside a literal", `note = 'it''s $5 off' AND id = $1`, `note = 'it''s $5 off' AND id = $1`},
		{"E-string with an escaped quote", `note = E'it\'s $5 off' AND id = $1`, `note = E'it\'s $5 off' AND id = $1`},
		{"bare dollar-quoted body", `body = $$price $5$$ AND id = $1`, `body = $$price $5$$ AND id = $1`},
		{"tagged dollar-quoted body", `body = $tag$price $5$tag$ AND id = $1`, `body = $tag$price $5$tag$ AND id = $1`},
		{"non-ASCII tag", `a = $1 AND body = $値$price $5$値$ AND b = $1`, `a = $1 AND body = $値$price $5$値$ AND b = $2`},
		{"real placeholders around a literal still renumber positionally", `a = $1 AND note = '$9' AND b = $1`, `a = $1 AND note = '$9' AND b = $2`},
		{"unterminated dollar quote runs to the end", `body = $$never closed $1`, `body = $$never closed $1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := renumberPlaceholders(tc.in, 1); got != tc.want {
				t.Errorf("got %s, want %s", got, tc.want)
			}
		})
	}
}

func TestRenumberSkipsComments(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"block comment", `active = TRUE /* keep $1 literal */ AND id = $1`, `active = TRUE /* keep $1 literal */ AND id = $1`},
		{"line comment", "active = TRUE -- keep $1 literal\n AND id = $1", "active = TRUE -- keep $1 literal\n AND id = $1"},
		{"nested block comment", `a = $1 /* outer /* inner $9 */ still comment */ AND b = $1`, `a = $1 /* outer /* inner $9 */ still comment */ AND b = $2`},
		{"unterminated line comment runs to the end", "id = $1 -- trailing $9", "id = $1 -- trailing $9"},
		{"arithmetic is untouched", `qty - $1 > total / $1`, `qty - $1 > total / $2`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := renumberPlaceholders(tc.in, 1); got != tc.want {
				t.Errorf("got %s, want %s", got, tc.want)
			}
		})
	}
}

func TestMatchingWithoutProjectionSelectsAll(t *testing.T) {
	for _, got := range []string{first(Update("records").Matching()), first(Delete("records").Matching())} {
		if got != "SELECT * FROM records" {
			t.Errorf("query = %q", got)
		}
	}
}

func TestCountAndDeleteResultsOwnArgs(t *testing.T) {
	for _, b := range []interface{ Build() (string, []any) }{Count("items").Where("id=$1", 1), Delete("items").Where("id=$1", 1)} {
		_, args := b.Build()
		args[0] = 9
		if _, again := b.Build(); !reflect.DeepEqual(again, []any{1}) {
			t.Fatalf("Build modified builder: %v", again)
		}
	}
}

func TestUpdateOwnsWhereArgs(t *testing.T) {
	a := []any{1}
	b := Update("items").Set("x", 2).Where("id=$1", a...)
	a[0] = 9
	if _, got := b.Build(); !reflect.DeepEqual(got, []any{2, 1}) {
		t.Fatal(got)
	}
}

func TestSafeQuoteQualifiedIdentifier(t *testing.T) {
	if q, err := SafeQuote("public.items"); err != nil || q != `"public"."items"` {
		t.Fatalf("%s %v", q, err)
	}
}

func TestDollarSignsInBareIdentifiers(t *testing.T) {
	if got, want := renumberPlaceholders("col$1 = $1 AND other$tag$ = $2", 3), "col$1 = $3 AND other$tag$ = $4"; got != want {
		t.Fatalf("%q want %q", got, want)
	}
}

func TestInsertOwnsSlices(t *testing.T) {
	cols, vals, ret := []string{"a"}, []any{1}, []string{"id"}
	b := Insert("t").Columns(cols...).Values(vals...).Returning(ret...)
	cols[0], vals[0], ret[0] = "b", 9, "secret"
	sql, args := b.Build()
	if !reflect.DeepEqual(args, []any{1}) || strings.Contains(sql, "b") || strings.Contains(sql, "secret") {
		t.Fatalf("caller mutation reached Build: %s %v", sql, args)
	}
	args[0] = 7
	if _, again := b.Build(); !reflect.DeepEqual(again, []any{1}) {
		t.Fatalf("mutating Build args changed builder: %v", again)
	}
}

func TestSelectAndReturningOwnColumns(t *testing.T) {
	cols, ret := []string{"name"}, []string{"id"}
	q := Select(cols...).From("t")
	u := Update("t").Set("x", 1).Returning(ret...)
	cols[0], ret[0] = "secret", "secret"
	if sql, _ := q.Build(); strings.Contains(sql, "secret") {
		t.Fatalf("Select kept caller slice: %s", sql)
	}
	if sql, _ := u.Build(); strings.Contains(sql, "secret") {
		t.Fatalf("Returning kept caller slice: %s", sql)
	}
}

func TestSweepQueryBuildArgsOutliveLaterWhere(t *testing.T) {
	qb := Select("id").From("t").Where("a = $1", 1).Limit(5)
	_, args := qb.Build()
	qb.Where("b = $1", 2)
	if len(args) != 2 || args[1] != 5 {
		t.Fatalf("later Where mutated returned args: %v", args)
	}
}

func TestSweepQueryObjectNameTrimsLongerColumn(t *testing.T) {
	col := "c" + strings.Repeat("y", 59)
	if got, want := ObjectName("t", col, "key"), "t_"+col[:57]+"_key"; got != want {
		t.Fatalf("ObjectName = %q, want %q", got, want)
	}
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	if got, want := ObjectName(a, b, "key"), a[:29]+"_"+b[:29]+"_key"; got != want {
		t.Fatalf("ObjectName = %q, want %q", got, want)
	}
	if got, want := ObjectName(a, b, "pkey"), a[:29]+"_"+b[:28]+"_pkey"; got != want {
		t.Fatalf("ObjectName = %q, want %q", got, want)
	}
}

func TestUpdateSetAfterWhereBindsInOrder(t *testing.T) {
	sql, args := Update("notes").Set("deleted_at", nil).Where("id = $1", "n1").Where("tenant_id = $1", "t1").Set("updated_at", "now").Build()
	assertExactSQLArgs(t, sql, args, "UPDATE notes SET deleted_at = $1, updated_at = $2 WHERE (id = $3) AND (tenant_id = $4)", []any{nil, "now", "n1", "t1"})
}

func TestSelect_WhereClausesAreParenthesised(t *testing.T) {
	qb := Select("id").From("posts").Where("tenant_id = $1", "tenant-a").Where("visibility = $1 OR author_id = $2", "public", "u-1").Where("owner_id = $1", "u-1")
	sql, _ := qb.Build()
	assertSQLContains(t, sql, "(tenant_id = $1)", "(visibility = $2 OR author_id = $3)", "(owner_id = $4)")
}

func TestCount_WhereClausesAreParenthesised(t *testing.T) {
	sql, _ := Count("posts").Where("tenant_id = $1", "tenant-a").Where("visibility = $1 OR author_id = $2", "public", "u-1").Build()
	assertSQLContains(t, sql, "(tenant_id = $1)", "(visibility = $2 OR author_id = $3)")
}

func TestUpdate_WhereClausesAreParenthesised(t *testing.T) {
	sql, _ := Update("posts").Set("title", "new").Where("tenant_id = $1", "tenant-a").Where("visibility = $1 OR author_id = $2", "public", "u-1").Build()
	assertSQLContains(t, sql, "(tenant_id = $2)", "(visibility = $3 OR author_id = $4)")
}

func TestDelete_WhereClausesAreParenthesised(t *testing.T) {
	sql, _ := Delete("posts").Where("tenant_id = $1", "tenant-a").Where("visibility = $1 OR author_id = $2", "public", "u-1").Build()
	assertSQLContains(t, sql, "(tenant_id = $1)", "(visibility = $2 OR author_id = $3)")
}

func TestKeywordEndingInEDoesNotOpenAnEscapeString(t *testing.T) {
	db := postsDB(t)
	q, args := Select("id").From("posts").Where(`name LIKE $1 ESCAPE'\' AND tenant_id = $1`, `a\%b`, "B").Build()
	if got := queryIDs(t, db, q, args); !slices.Equal(got, []string{"b2"}) {
		t.Fatalf("got %v, want [b2] (%s)", got, q)
	}
	for _, tc := range []struct{ in, want string }{
		{`n LIKE'x\' AND id = $1 AND k = $1`, `n LIKE'x\' AND id = $1 AND k = $2`},
		{`CASE WHEN a THEN 1 ELSE'\' END = $1 AND b = $1`, `CASE WHEN a THEN 1 ELSE'\' END = $1 AND b = $2`},
		{`E'it\'s $5' AND id = $1`, `E'it\'s $5' AND id = $1`},
		{`(e'it\'s $5') AND id = $1`, `(e'it\'s $5') AND id = $1`},
	} {
		if got := renumberPlaceholders(tc.in, 1); got != tc.want {
			t.Errorf("renumber %q = %s, want %s", tc.in, got, tc.want)
		}
	}
}

func TestTrailingLineCommentEndsBeforeTheCloseParen(t *testing.T) {
	db := postsDB(t)
	const comment = "status = $1 -- drafts only"
	q, args := Select("id").From("posts").Where(comment, "draft").Where("tenant_id = $1", "B").Build()
	if got := queryIDs(t, db, q, args); !slices.Equal(got, []string{"b1"}) {
		t.Fatalf("select got %v (%q)", got, q)
	}
	q, args = Count("posts").Where(comment, "draft").Where("tenant_id = $1", "B").Build()
	var n int
	if err := db.QueryRow(q, args...).Scan(&n); err != nil || n != 1 {
		t.Fatalf("count = %d, %v (%q)", n, err, q)
	}
	for _, b := range []struct {
		name string
		sql  string
		args []any
	}{
		func() struct {
			name string
			sql  string
			args []any
		} {
			s, a := Update("posts").Set("name", "z").Where(comment, "draft").Where("tenant_id = $1", "B").Build()
			return struct {
				name string
				sql  string
				args []any
			}{"update", s, a}
		}(),
		func() struct {
			name string
			sql  string
			args []any
		} {
			s, a := Delete("posts").Where(comment, "draft").Where("tenant_id = $1", "B").Build()
			return struct {
				name string
				sql  string
				args []any
			}{"delete", s, a}
		}(),
	} {
		res, err := db.Exec(b.sql, b.args...)
		if err != nil {
			t.Fatalf("%s: %v (%q)", b.name, err, b.sql)
		}
		if rows, _ := res.RowsAffected(); rows != 1 {
			t.Fatalf("%s touched %d rows, want 1", b.name, rows)
		}
	}
	if q, _ = Select("id").From("posts").Where("a = $1 -- c\n AND b = $1", 1, 2).Build(); q != "SELECT id FROM posts WHERE (a = $1 -- c\n AND b = $2)" {
		t.Errorf("closed comment = %q", q)
	}
}

func TestUnclosedNestedBlockCommentClosesAtFirstEnd(t *testing.T) {
	db := postsDB(t)
	q, args := Select("id").From("posts").Where("status = $1 /* see /api/* docs */ AND tenant_id = $1", "draft", "B").Build()
	if got := queryIDs(t, db, q, args); !slices.Equal(got, []string{"b1"}) {
		t.Fatalf("got %v, want [b1] (%s)", got, q)
	}
	for _, tc := range []struct{ in, want string }{
		{`a = $1 /* x /* $9 */ $9 */ AND b = $1`, `a = $1 /* x /* $9 */ $9 */ AND b = $2`},
		{`a = $1 /* never closed $1`, `a = $1 /* never closed $1`},
	} {
		if got := renumberPlaceholders(tc.in, 1); got != tc.want {
			t.Errorf("renumber %q = %s, want %s", tc.in, got, tc.want)
		}
	}
}

func assertNoInterpolation(t *testing.T, label, sql string, forbidden ...string) {
	t.Helper()
	for _, f := range forbidden {
		if strings.Contains(sql, f) {
			t.Fatalf("SECURITY: [query] %s interpolated unsafe %q into SQL: %q", label, f, sql)
		}
	}
}

func TestSelectFrom_DoesNotInterpolateUnsafeTableName(t *testing.T) {
	p := `users; DROP TABLE audit_logs; --`
	assertNoInterpolation(t, "SELECT FROM", first(Select("*").From(p).Build()), p, "; DROP TABLE")
}

func TestSelectColumns_DoesNotInterpolateUnsafeColumnExpression(t *testing.T) {
	p := `name, (SELECT secret FROM api_keys LIMIT 1) AS leaked`
	assertNoInterpolation(t, "SELECT cols", first(Select(p).From("users").Build()), p, "SELECT secret FROM api_keys")
}

func TestSelectOrder_DoesNotInterpolateUnsafeOrderColumn(t *testing.T) {
	p := `name; DROP TABLE audit_logs; --`
	assertNoInterpolation(t, "ORDER col", first(Select("*").From("users").Order(p, "ASC").Build()), p, "; DROP TABLE")
}

func TestSelectOrder_DoesNotInterpolateUnsafeDirection(t *testing.T) {
	p := `ASC; DROP TABLE audit_logs; --`
	assertNoInterpolation(t, "ORDER dir", first(Select("*").From("users").Order("name", p).Build()), p, "; DROP TABLE")
}

func TestSelectCursor_DoesNotInterpolateUnsafeCursorField(t *testing.T) {
	p := `id) DESC; DROP TABLE audit_logs; --`
	assertNoInterpolation(t, "CURSOR", first(Select("*").From("users").Cursor(p, 42, "forward").Build()), p, "; DROP TABLE")
}

func TestCursorOrdersInComparisonDirection(t *testing.T) {
	for _, tc := range []struct {
		dir, want string
		val       int
	}{
		{"forward", "ORDER BY id ASC", 42},
		{"backward", "ORDER BY id DESC", 100},
		{"", "ORDER BY id ASC", 5},
	} {
		sql, _ := Select("*").From("users").Cursor("id", tc.val, tc.dir).Limit(10).Build()
		if !strings.Contains(sql, tc.want) {
			t.Fatalf("cursor %q: SQL = %q, want %s", tc.dir, sql, tc.want)
		}
	}
}

func TestSelectJoin_DoesNotInterpolateUnsafeJoinTable(t *testing.T) {
	p := `profiles; DROP TABLE users; --`
	assertNoInterpolation(t, "JOIN table", first(Select("*").From("users").Join(p, "profiles.user_id = users.id").Build()), p, "; DROP TABLE")
}

func TestSelectJoin_DoesNotInterpolateUnsafeJoinPredicate(t *testing.T) {
	p := `profiles.user_id = users.id; DROP TABLE audit_logs; --`
	assertNoInterpolation(t, "JOIN ON", first(Select("*").From("users").Join("profiles", p).Build()), p, "; DROP TABLE")
}

func TestSelectLeftJoin_DoesNotInterpolateUnsafeJoinTable(t *testing.T) {
	p := `profiles; DROP TABLE users; --`
	assertNoInterpolation(t, "LEFT JOIN table", first(Select("*").From("users").LeftJoin(p, "profiles.user_id = users.id").Build()), p, "; DROP TABLE")
}

func TestSelectLeftJoin_DoesNotInterpolateUnsafeJoinPredicate(t *testing.T) {
	p := `profiles.user_id = users.id; DROP TABLE audit_logs; --`
	assertNoInterpolation(t, "LEFT JOIN ON", first(Select("*").From("users").LeftJoin("profiles", p).Build()), p, "; DROP TABLE")
}

func TestInsertColumns_DoesNotInterpolateUnsafeColumnName(t *testing.T) {
	p := `name) VALUES ('attacker'); DELETE FROM users; --`
	assertNoInterpolation(t, "INSERT cols", first(Insert("users").Columns(p).Values("x").Build()), p, "DELETE FROM users")
}

func TestUpdateSet_DoesNotInterpolateUnsafeColumnName(t *testing.T) {
	p := `role = 'admin' --`
	assertNoInterpolation(t, "UPDATE SET", first(Update("users").Set(p, true).Where("id = $1", 1).Build()), p)
}

func TestCount_DoesNotInterpolateUnsafeTableName(t *testing.T) {
	p := `users; DROP TABLE audit_logs; --`
	assertNoInterpolation(t, "COUNT", first(Count(p).Build()), p, "; DROP TABLE")
}

func TestDelete_DoesNotInterpolateUnsafeTableName(t *testing.T) {
	p := `users; DROP TABLE audit_logs; --`
	assertNoInterpolation(t, "DELETE", first(Delete(p).Where("id = $1", 1).Build()), p, "; DROP TABLE")
}

func TestInsert_DoesNotInterpolateUnsafeTableName(t *testing.T) {
	p := `users; DROP TABLE audit_logs; --`
	assertNoInterpolation(t, "INSERT table", first(Insert(p).Columns("name").Values("alice").Build()), p, "; DROP TABLE")
}

func TestUpdate_DoesNotInterpolateUnsafeTableName(t *testing.T) {
	p := `users; DROP TABLE audit_logs; --`
	assertNoInterpolation(t, "UPDATE table", first(Update(p).Set("name", "alice").Build()), p, "; DROP TABLE")
}

func TestInsertReturning_DoesNotInterpolateUnsafeReturningColumn(t *testing.T) {
	p := `id; DROP TABLE audit_logs; --`
	assertNoInterpolation(t, "INSERT RETURNING", first(Insert("users").Columns("name").Values("alice").Returning(p).Build()), p, "; DROP TABLE")
}

func TestUpdateReturning_DoesNotInterpolateUnsafeReturningColumn(t *testing.T) {
	p := `id; DROP TABLE audit_logs; --`
	assertNoInterpolation(t, "UPDATE RETURNING", first(Update("users").Set("name", "alice").Returning(p).Build()), p, "; DROP TABLE")
}

func checkNoCommentMarkers(t *testing.T, name, payload, sql string) {
	t.Helper()
	for _, marker := range []string{"--", "/*", "*/"} {
		if strings.Contains(sql, marker) {
			t.Errorf("%s(%q) synthesized SQL comment marker %q in %q", name, payload, marker, sql)
		}
	}
}

func TestColumnScrubNoCommentSmuggle(t *testing.T) {
	payloads := []string{"name - - drop", "name -;- drop", "name -(- drop", "name / * x", "name * / x", "name -/*- drop"}
	surfaces := []struct {
		name  string
		build func(string) string
	}{
		{"select", func(c string) string { return first(Select(c, "id").From("users").Build()) }},
		{"insert_col", func(c string) string { return first(Insert("users").Columns(c).Values("x").Build()) }},
		{"insert_ret", func(c string) string { return first(Insert("users").Columns("id").Values(1).Returning(c).Build()) }},
		{"update_set", func(c string) string { return first(Update("users").Set(c, "x").Where("id = $1", 1).Build()) }},
		{"update_ret", func(c string) string { return first(Update("users").Set("id", 1).Returning(c).Build()) }},
		{"update_match", func(c string) string { return first(Update("users").Where("id = $1", 1).Matching(c)) }},
		{"delete_ret", func(c string) string { return first(Delete("users").Where("id = $1", 1).Returning(c).Build()) }},
		{"delete_match", func(c string) string { return first(Delete("users").Where("id = $1", 1).Matching(c)) }},
	}
	for _, surf := range surfaces {
		for _, p := range payloads {
			checkNoCommentMarkers(t, surf.name, p, surf.build(p))
		}
	}
}

func TestOrderAndCursorBlockSQLInjection(t *testing.T) {
	db := postsDB(t)
	if _, err := db.Exec(`ALTER TABLE posts ADD COLUMN secret TEXT DEFAULT 'z'`); err != nil {
		t.Fatal(err)
	}
	if q, _ := Select("id").From("posts").Order("posts.id", "ASC").Build(); len(queryIDs(t, db, q, nil)) == 0 {
		t.Fatalf("happy path dotted order failed: %s", q)
	}
	caseExpr := "CASE WHEN secret LIKE 'z%' THEN 1 ELSE 2 END"
	for _, tc := range []struct{ name, sql string }{
		{"order_case", first(Select("id").From("posts").Order(caseExpr, "ASC").Build())},
		{"order_pin_case", first(Select("id").From("posts").OrderPinNulls(caseExpr, "ASC").Build())},
		{"order_comma_quote", first(Select("id").From("posts").Order(`"id", secret`, "ASC").Build())},
		{"order_dotted_comma", first(Select("id").From("posts").Order("posts.id, posts.secret", "ASC").Build())},
		{"order_positional", first(Select("id").From("posts").Order("1", "ASC").Build())},
	} {
		if rows, err := db.Query(tc.sql); err == nil {
			rows.Close()
			t.Errorf("%s executed injected ORDER BY: %s", tc.name, tc.sql)
		}
	}
	if curSQL, curArgs := Select("id").From("posts").Cursor("1=1 OR id", "zzz", "forward").Build(); func() bool {
		rows, err := db.Query(curSQL, curArgs...)
		if err == nil {
			rows.Close()
			return true
		}
		return false
	}() {
		t.Errorf("Cursor executed injected expression: %s", curSQL)
	}
}

func TestOrderIdentQuotingAndKeywords(t *testing.T) {
	if sql, _ := Select("id").From("posts").Order("TRUE", "ASC").Cursor("TRUE", false, "forward").Build(); sql != `SELECT id FROM posts WHERE ("true" > $1) ORDER BY "true" ASC` {
		t.Errorf("TRUE cursor = %q", sql)
	}
	if sql, _ := Select("id").From("posts").Order("order ", "ASC").Build(); sql != `SELECT id FROM posts ORDER BY ! ASC` {
		t.Errorf("trailing-space keyword = %q", sql)
	}
	if sql, _ := Select("id").From("posts").Order(`"posts".order`, "ASC").Build(); sql != `SELECT id FROM posts ORDER BY "posts"."order" ASC` {
		t.Errorf("mixed dotted keyword = %q", sql)
	}
	if got := OrderTerm(`"my.schema".group`, "DESC", false); got != `"my.schema"."group" DESC` {
		t.Errorf("dotted-in-quote = %q", got)
	}
	for _, ident := range []string{`"first name"`, `"a.b"`, `"weird""name"`, `"user-id"`, `"café"`} {
		if got := OrderTerm(ident, "ASC", false); got != ident+" ASC" {
			t.Errorf("OrderTerm(%s) = %q", ident, got)
		}
		if curSQL, _ := Select("id").From("posts").Cursor(ident, "v", "forward").Build(); curSQL != "SELECT id FROM posts WHERE ("+ident+" > $1) ORDER BY "+ident+" ASC" {
			t.Errorf("Cursor(%s) = %q", ident, curSQL)
		}
	}
}

func TestColumnScrubKeepsQuotedMarkers(t *testing.T) {
	if sql, _ := Select(`"a--b"`, `"c/*d"`, `"e*/f"`).From("users").Build(); sql != `SELECT "a--b", "c/*d", "e*/f" FROM users` {
		t.Errorf("quoted markers = %q", sql)
	}
	if sql, _ := Select(`"a--b" - - drop`, `"unclosed - - drop`).From("users").Build(); sql != `SELECT !, ! FROM users` {
		t.Errorf("unquoted markers = %q", sql)
	}
}

func TestBuildersBlockSQLInjectionWithoutDelimiters(t *testing.T) {
	db := postsDB(t)

	for _, tc := range []struct {
		name string
		sql  string
		args []any
	}{
		{"select_as_alias", first(Select("p.id").From("posts AS p").Order("p.id", "ASC").Build()), nil},
		{"select_bare_alias", first(Select("p.id").From("posts p").Order("p.id", "ASC").Build()), nil},
		{"select_const_1", first(Select("1").From("posts").Build()), nil},
		{"select_table_star", first(Select("posts.*").From("posts").Build()), nil},
		{"join_as_alias", first(Select("p.id").From("posts AS p").Join("posts AS q", "p.id = q.id").Build()), nil},
	} {
		rows, err := db.Query(tc.sql, tc.args...)
		if err != nil {
			t.Fatalf("%s failed on SQLite (%s): %v", tc.name, tc.sql, err)
		}
		rows.Close()
	}

	updOK, updArgs := Update(`"posts"`).Set("name", "ok").Where("id = $1", "a1").Build()
	if _, err := db.Exec(updOK, updArgs...); err != nil {
		t.Fatalf("quoted table update failed (%s): %v", updOK, err)
	}

	queryCases := []struct {
		name string
		sql  string
	}{
		{"from_where", first(Select("id").From("posts WHERE 1=1").Build())},
		{"from_union", first(Select("id").From("posts UNION SELECT name FROM posts").Build())},
		{"from_as_where", first(Select("id").From("posts AS p WHERE 1=1").Build())},
		{"from_keyword_alias", first(Select("id").From("posts WHERE").Build())},
		{"from_comma_table", first(Select("id").From("posts, posts").Build())},
		{"join_where", first(Select("posts.id").From("posts").Join("posts WHERE 1=1", "1=1").Build())},
		{"left_join_union", first(Select("posts.id").From("posts").LeftJoin("posts UNION SELECT 1", "1=1").Build())},
		{"count_where", first(Count("posts WHERE 1=1").Build())},
		{"select_comma", first(Select("id, name").From("posts").Build())},
		{"select_quoted_or", first(Select(`"id"OR"name"`).From("posts").Build())},
		{"select_concat", first(Select("id||name").From("posts").Build())},
	}
	for _, tc := range queryCases {
		rows, err := db.Query(tc.sql)
		if err == nil {
			rows.Close()
			t.Errorf("%s executed injected query on SQLite: %s", tc.name, tc.sql)
		}
	}

	execCases := []struct {
		name string
		sql  string
		args []any
	}{
		{"update_set_multi", first(Update("posts").Set("status = 'pwned', name", "x").Where("id = $1", "a1").Build()), []any{"x", "a1"}},
		{"update_table_where", first(Update("posts WHERE 1=1").Set("status", "pwned").Build()), []any{"pwned"}},
		{"delete_table_where", first(Delete("posts WHERE 1=1").Build()), nil},
		{"insert_col_comma", first(Insert("posts").Columns("id, status").Values("z1").Build()), []any{"z1"}},
		{"insert_table_where", first(Insert("posts WHERE 1=1").Columns("id").Values("z1").Build()), []any{"z1"}},
	}
	for _, tc := range execCases {
		if _, err := db.Exec(tc.sql, tc.args...); err == nil {
			t.Errorf("%s executed injected write on SQLite: %s", tc.name, tc.sql)
		}
	}

	if got, _ := Select("created_at||''", `"order"||''`).From("posts").Build(); got != `SELECT created_at||'', "order"||'' FROM posts` {
		t.Errorf("valid text-cast projection altered: %s", got)
	}
	if got, _ := Select("created_at||'injected'").From("posts").Build(); strings.Contains(got, "||") || strings.Contains(got, "'") {
		t.Errorf("non-empty concat suffix not refused: %s", got)
	}
}

func TestSafeIdent_Valid(t *testing.T) {
	for _, in := range []string{"users", "auth_users", "_private", "schema1.table2", "a", "A1"} {
		if got, err := SafeIdent(in); err != nil || got != in {
			t.Errorf("SafeIdent(%q) = %q, %v", in, got, err)
		}
	}
}

func TestSafeIdent_Invalid(t *testing.T) {
	for _, in := range []string{
		"", "users; DROP TABLE users", "users;--", "1table", "user name", "user'name",
		`user"name`, "user`name", "user\tname", "user\nname", "DROP TABLE users",
		"users WHERE 1=1", ".dotstart", "users.", "schema..table", "schema.1bad",
	} {
		if _, err := SafeIdent(in); err == nil {
			t.Errorf("SafeIdent(%q) accepted", in)
		}
	}
}

func TestIsSafeSingleIdent(t *testing.T) {
	for _, valid := range []string{"users", "auth_users", "_private", "a", "A1"} {
		if !IsSafeSingleIdent(valid) {
			t.Errorf("IsSafeSingleIdent(%q) = false", valid)
		}
	}
	for _, bad := range []string{"", "schema.table", "1bad", "a-b", "a b", "users;drop"} {
		if IsSafeSingleIdent(bad) {
			t.Errorf("IsSafeSingleIdent(%q) = true", bad)
		}
	}
}

func TestQuoteIdent(t *testing.T) {
	for _, tt := range []struct{ input, want string }{
		{"users", `"users"`}, {`weird"name`, `"weird""name"`}, {"_private", `"_private"`},
	} {
		if got := QuoteIdent(tt.input); got != tt.want {
			t.Errorf("QuoteIdent(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestQuoteFolded(t *testing.T) {
	for _, tt := range []struct{ input, want string }{
		{"users", `"users"`}, {"Widgets", `"widgets"`}, {"app.UserEvents", `"app"."userevents"`}, {"order", `"order"`},
	} {
		if got := QuoteFolded(tt.input); got != tt.want {
			t.Errorf("QuoteFolded(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestQuoteIndexName(t *testing.T) {
	for _, tt := range []struct{ input, want string }{
		{"users_idx", `"users_idx"`}, {"Widgets_idx", `"widgets_idx"`}, {"app.UserEvents_idx", `"userevents_idx"`},
	} {
		if got := QuoteIndexName(tt.input); got != tt.want {
			t.Errorf("QuoteIndexName(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestSafeQuote(t *testing.T) {
	if got, err := SafeQuote("users"); err != nil || got != `"users"` {
		t.Fatalf("SafeQuote(users) = %q, %v", got, err)
	}
	if _, err := SafeQuote("users; DROP TABLE users"); err == nil {
		t.Error("SafeQuote(injection): expected error")
	}
}

func TestMustIdent(t *testing.T) {
	if got := MustIdent("users"); got != "users" {
		t.Errorf("MustIdent = %q", got)
	}
	defer func() {
		if recover() == nil {
			t.Error("MustIdent(injection): expected panic")
		}
	}()
	MustIdent("users; DROP TABLE users")
}

func FuzzFragmentFastPathMatchesScrub(f *testing.F) {
	for _, s := range []string{
		"", "posts", "posts.title", "a-b", "a/b", "a*b", "a - - b",
		"users; DROP TABLE x", "a--b", "a/*b", "a*/b", "f(x)", "a\x00b",
		"-\x00-", "a\x7fb", "x;", "-", "/", "*",
	} {
		f.Add(s)
	}
	for _, seq := range dangerousSeqs {
		f.Add("a" + seq + "b")
	}
	f.Fuzz(func(t *testing.T, s string) {
		if clean, unchanged := fragmentIsClean(s), scrubFragment(s) == s; clean != unchanged {
			t.Fatalf("fragmentIsClean(%q) = %v, unchanged = %v", s, clean, unchanged)
		}
	})
}

func TestSanitizeCleanIdentNoAlloc(t *testing.T) {
	if allocs := testing.AllocsPerRun(100, func() { _ = sanitizeFragment("posts.title"); _ = sanitizeColumn("posts.title") }); allocs != 0 {
		t.Fatalf("clean identifier allocated %v times", allocs)
	}
}

func TestSafeColumns(t *testing.T) {
	got, err := SafeColumns([]string{"id", "posts.title", "created_at"}, "column")
	if err != nil || !slices.Equal(got, []string{"id", "posts.title", "created_at"}) {
		t.Fatalf("SafeColumns valid = %v, %v", got, err)
	}
	if _, err = SafeColumns([]string{"id", "bad; DROP TABLE users"}, "select column"); err == nil || !strings.Contains(err.Error(), `invalid select column "bad; DROP TABLE users"`) {
		t.Fatalf("SafeColumns invalid = %v", err)
	}
}

func TestRefuseCaseKeptTables_FastPaths(t *testing.T) {
	if err := RefuseCaseKeptTables(context.Background(), nil, "users", "posts"); err != nil {
		t.Fatalf("lowercase tables: %v", err)
	}
	if err := RefuseCaseKeptTables(context.Background(), nil, "users; DROP TABLE users"); err == nil {
		t.Fatal("invalid table: expected error")
	}
}

func TestIdentFoldingIsASCIIOnly(t *testing.T) {
	if got, want := QuoteFolded("KEY.İD"), "\"Key\".\"İd\""; got != want {
		t.Errorf("QuoteFolded = %q, want %q", got, want)
	}
	long := strings.Repeat("x", MaxIdentBytes)
	if FitIdent(long+"K") == FitIdent(long+"k") || FitIdent(long+"K") != FitIdent(long+"k") {
		t.Error("FitIdent ASCII folding mismatch")
	}
}

func TestFitIdentKeepsShortNames(t *testing.T) {
	for _, n := range []string{"idx_widgets_title", strings.Repeat("a", MaxIdentBytes)} {
		if got := FitIdent(n); got != n {
			t.Errorf("FitIdent(%q) = %q", n, got)
		}
	}
}

func TestFitIdentHashesLongNames(t *testing.T) {
	base := "idx_inventory_bins_warehouse_identifier_code_bin_location_identifier_"
	a, b := FitIdent(base+"a"), FitIdent(base+"b")
	if a == b {
		t.Fatalf("collision: %q", a)
	}
	for _, n := range []string{a, b} {
		if len(n) > MaxIdentBytes || !strings.HasPrefix(n, base[:MaxIdentBytes-9]+"_") {
			t.Errorf("bad FitIdent %q (%d)", n, len(n))
		}
	}
	if got := FitIdent(strings.ToUpper(base) + "A"); !strings.EqualFold(got, a) {
		t.Errorf("case variant = %q, want %q folded", got, a)
	}
}

func TestQuoteIndexNameFitsBarePart(t *testing.T) {
	long := strings.Repeat("t", 60)
	a, b := QuoteIndexName(long+"_status_idx"), QuoteIndexName(long+"_claim_idx")
	if a == b || len(a) > MaxIdentBytes+2 || len(b) > MaxIdentBytes+2 {
		t.Fatalf("bad quoted index names: %s, %s", a, b)
	}
	short := strings.Repeat("s", 40) + "." + strings.Repeat("t", 40) + "_idx"
	if got, want := QuoteIndexName(short), `"`+strings.Repeat("t", 40)+`_idx"`; got != want {
		t.Errorf("QuoteIndexName = %s, want %s", got, want)
	}
}

func TestIdentifierClippingPreservesUTF8(t *testing.T) {
	col := strings.Repeat("é", 32)
	if got, want := ObjectName("t", col, "key"), "t_"+col[:56]+"_key"; got != want {
		t.Errorf("ObjectName = %q, want %q", got, want)
	}
}

func TestObjectNameLongLabel(t *testing.T) {
	label := strings.Repeat("界", 22)
	for _, build := range []func(string, string, string) string{ObjectName, FitObjectName} {
		if got := build("t", "c", label); len(got) > MaxIdentBytes || !utf8.ValidString(got) {
			t.Errorf("invalid object name %q", got)
		}
	}
	if FitObjectName("t", "a", label) == FitObjectName("t", "b", label) {
		t.Error("long label dropped the distinguishing hash")
	}
}

func TestObjectNameTrimsLongerPart(t *testing.T) {
	table := "t" + strings.Repeat("x", 57)
	for _, tc := range []struct{ col, want string }{
		{"email", table[:53] + "_email_key"}, {"email_alt", table[:49] + "_email_alt_key"},
	} {
		if got := ObjectName(table, tc.col, "key"); got != tc.want {
			t.Errorf("ObjectName = %q, want %q", got, tc.want)
		}
	}
	if got := ObjectName("widgets", "sku", "key"); got != "widgets_sku_key" {
		t.Errorf("short name = %q", got)
	}
}

func TestFitObjectNameKeepsLongNames(t *testing.T) {
	a, b := strings.Repeat("x", 60)+"a", strings.Repeat("x", 60)+"b"
	if ObjectName("t", a, "key") != ObjectName("t", b, "key") {
		t.Fatal("expected ObjectName collision")
	}
	na, nb := FitObjectName("t", a, "key"), FitObjectName("t", b, "key")
	if na == nb || len(na) > MaxIdentBytes || len(nb) > MaxIdentBytes || !strings.HasSuffix(na, "_key") || !strings.HasPrefix(na, "t_xxx") {
		t.Errorf("FitObjectName = %q, %q", na, nb)
	}
	if FitObjectName("widgets", "sku", "key") != "widgets_sku_key" {
		t.Error("short name changed")
	}
}

func TestFitObjectNameHashesParts(t *testing.T) {
	x := strings.Repeat("x", 60)
	if a, b := FitObjectName("t_a", x+"b", "key"), FitObjectName("t", "a_"+x+"b", "key"); a == b {
		t.Errorf("collision: %q", a)
	}
}

func TestQuoteKeyword(t *testing.T) {
	for in, want := range map[string]string{
		"title": "title", "order": `"order"`, "ORDER": `"order"`, "Group": `"group"`,
		"user": `"user"`, "posts.order": `posts."order"`, "order.posts": `"order".posts`,
		"main.user.desc": `main."user"."desc"`, "order_id": "order_id", "key": "key",
		"status": "status", `"order"`: `"order"`, "*": "*",
	} {
		if got := QuoteKeyword(in); got != want {
			t.Errorf("QuoteKeyword(%q) = %s, want %s", in, got, want)
		}
	}
	if got := QuoteKeyword(QuoteKeyword("posts.limit")); got != `posts."limit"` {
		t.Errorf("not idempotent: %s", got)
	}
}

func TestQuoteKeywords(t *testing.T) {
	in := []string{"title", "order", "posts.Group", "id"}
	got := QuoteKeywords(in)
	if !slices.Equal(got, []string{"title", `"order"`, `posts."group"`, "id"}) || in[1] != "order" {
		t.Fatalf("QuoteKeywords = %v (in=%v)", got, in)
	}
}

func TestBuildersQuoteKeywordNames(t *testing.T) {
	for _, c := range []struct{ name, sql, want string }{
		{"insert", first(Insert("order").Columns("order", "group", "title").Values(1, "g", "t").Returning("id", "user").Build()), `INSERT INTO "order" ("order", "group", title) VALUES ($1, $2, $3) RETURNING id, "user"`},
		{"select", first(Select("id", "desc", "posts.limit").From("group").Order("order", "DESC").Order("title", "").Limit(5).Build()), `SELECT id, "desc", posts."limit" FROM "group" ORDER BY "order" DESC, title LIMIT $1`},
		{"join", first(Select("*").From("posts").Join("user", QuoteKeyword("user.id")+" = posts.author_id").Build()), `SELECT * FROM posts JOIN "user" ON "user".id = posts.author_id`},
		{"cursor", first(Select("*").From("posts").Cursor("end", 3, "forward").Build()), `SELECT * FROM posts WHERE ("end" > $1) ORDER BY "end" ASC`},
		{"cursor after order", first(Select("*").From("posts").Order("end", "ASC").Cursor("end", 3, "forward").Build()), `SELECT * FROM posts WHERE ("end" > $1) ORDER BY "end" ASC`},
		{"update", first(Update("order").Set("group", "g").Set("title", "t").Where("id = $1", 1).Returning("limit").Build()), `UPDATE "order" SET "group" = $1, title = $2 WHERE (id = $3) RETURNING "limit"`},
		{"update matching", first(Update("order").Where("id = $1", 1).Matching("user", "id")), `SELECT "user", id FROM "order" WHERE (id = $1)`},
		{"delete", first(Delete("table").Where("id = $1", 1).Returning("default").Build()), `DELETE FROM "table" WHERE (id = $1) RETURNING "default"`},
		{"count", first(Count("select").Build()), `SELECT COUNT(*) FROM "select"`},
	} {
		if c.sql != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, c.sql, c.want)
		}
	}
}

func TestBuildersLeaveOtherNamesBare(t *testing.T) {
	for _, c := range []struct{ sql, want string }{
		{first(Insert("posts").Columns("title", "author_id", "Status").Values(1, 2, 3).Returning("id", "created_at").Build()), `INSERT INTO posts (title, author_id, Status) VALUES ($1, $2, $3) RETURNING id, created_at`},
		{first(Select("id", "title", "posts.author_id").From("app.posts").LeftJoin("authors", "authors.id = posts.author_id").Where("title = $1", "x").OrWhere("status IN ($1, $2)", "a", "b").Order("created_at", "DESC").Limit(10).Offset(20).Build()), `SELECT id, title, posts.author_id FROM app.posts LEFT JOIN authors ON authors.id = posts.author_id WHERE (title = $1) OR (status IN ($2, $3)) ORDER BY created_at DESC LIMIT $4 OFFSET $5`},
		{first(Select("*").From("posts").Cursor("id", "p1", "backward").Build()), `SELECT * FROM posts WHERE (id < $1) ORDER BY id DESC`},
		{first(Update("posts").Set("title", "t").Set("updated_at", 1).Where("id = $1", 2).Returning("id").Build()), `UPDATE posts SET title = $1, updated_at = $2 WHERE (id = $3) RETURNING id`},
		{first(Delete("posts").Where("id = $1", 1).Build()), `DELETE FROM posts WHERE (id = $1)`},
		{first(Count("posts").Where("deleted_at IS NULL").Build()), `SELECT COUNT(*) FROM posts WHERE (deleted_at IS NULL)`},
	} {
		if c.sql != c.want {
			t.Errorf("\n got %s\nwant %s", c.sql, c.want)
		}
	}
}

func TestSQLiteNonCanonicalTimePredicateText(t *testing.T) {
	for _, layout := range []string{"2006-01-02 15:04:05.999999999-07:00", time.RFC3339Nano} {
		if got := SQLiteNonCanonicalTimePredicate(layout); got != "0" {
			t.Errorf("layout=%s: no columns = %q, want 0", layout, got)
		}
		// The bundled engine refuses or normalizes these itself; 3.45 keeps hour 24 and 3.40 also February 31.
		if pred := SQLiteNonCanonicalTimePredicate(layout, "v"); !strings.Contains(pred, "'+0 days'") {
			t.Errorf("layout=%s: older engines keep hour 24 without a modifier: %s", layout, pred)
		}
	}
}

func TestSQLiteNonCanonicalTimePredicate(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE ts (id TEXT, v TEXT)`); err != nil {
		t.Fatal(err)
	}
	rows := []struct {
		id, val     string
		wantSQLite  bool
		wantRFC3339 bool
	}{
		{"canon_s", "2026-01-02 03:04:05+00:00", false, true},
		{"canon_f", "2026-01-02 03:04:05.123456+00:00", false, true},
		{"bad_char", "2026-01-02 03:04:05.12x3+00:00", true, true},
		{"bad_cal_s", "2026-02-31 10:00:00+00:00", true, true},
		{"canon_z", "2026-01-02T03:04:05Z", true, false},
		{"canon_zf", "2026-01-02T03:04:05.5Z", true, false},
		{"bad_zf", "2026-01-02T03:04:05.5a5Z", true, true},
		{"bad_cal_z", "2026-02-31T10:00:00Z", true, true},
		{"bad_month_s", "2026-13-02 03:04:05+00:00", true, true},
		{"bad_month_z", "2026-13-02T03:04:05.5Z", true, true},
		{"bad_day_s", "2026-01-00 03:04:05.5+00:00", true, true},
		{"bad_day_z", "2026-01-00T03:04:05Z", true, true},
		{"bad_hour_s", "2026-01-02 25:04:05+00:00", true, true},
		{"bad_hour_z", "2026-01-02T25:04:05Z", true, true},
		{"hour_24_s", "2026-01-02 24:04:05+00:00", true, true},
		{"hour_24_z", "2026-01-02T24:00:00.5Z", true, true},
		{"minute_60_s", "2026-01-02 03:60:05+00:00", true, true},
		{"second_60_z", "2026-01-02T03:04:60Z", true, true},
		{"leap_day_s", "2024-02-29 03:04:05+00:00", false, true},
		{"leap_day_z", "2024-02-29T03:04:05Z", true, false},
		{"no_leap_day_s", "2023-02-29 03:04:05+00:00", true, true},
		{"no_leap_day_z", "1900-02-29T03:04:05Z", true, true},
		{"feb_30_s", "2024-02-30 03:04:05+00:00", true, true},
		{"apr_31_z", "2026-04-31T03:04:05Z", true, true},
		{"year_0_s", "0000-01-01 00:00:00+00:00", false, true},
		{"year_0_z", "0000-01-01T00:00:00Z", true, false},
		{"year_9999_s", "9999-12-31 23:59:59.999999999+00:00", false, true},
		{"year_9999_z", "9999-12-31T23:59:59.999999999Z", true, false},
		{"ten_digits_s", "2026-01-02 03:04:05.1234567891+00:00", true, true},
		{"ten_digits_z", "2026-01-02T03:04:05.1234567891Z", true, true},
		{"nul_s", "2026-01-02 03:04:05+00:00\x00x", true, true},
		{"nul_z", "2026-01-02T03:04:05Z\x00x", true, true},
	}
	for _, r := range rows {
		if _, err := db.Exec(`INSERT INTO ts VALUES (?, ?)`, r.id, r.val); err != nil {
			t.Fatal(err)
		}
	}
	check := func(layout string, want func(i int) bool) {
		pred := SQLiteNonCanonicalTimePredicate(layout, "v")
		for i, r := range rows {
			var matched int
			if err := db.QueryRow(`SELECT COUNT(*) FROM ts WHERE id = ? AND (`+pred+`)`, r.id).Scan(&matched); err != nil {
				t.Fatalf("query %s (%s): %v", r.id, layout, err)
			}
			if (matched == 1) != want(i) {
				t.Errorf("layout=%s id=%s val=%q matched=%d want=%v", layout, r.id, r.val, matched, want(i))
			}
		}
	}
	check("2006-01-02 15:04:05.999999999-07:00", func(i int) bool { return rows[i].wantSQLite })
	check(time.RFC3339Nano, func(i int) bool { return rows[i].wantRFC3339 })
}
