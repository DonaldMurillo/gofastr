package query

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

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
