package tracing

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/DonaldMurillo/gofastr/internal/sqlredact"
)

func recordSpans(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	prev := otel.GetTracerProvider()
	sr := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr)))
	t.Cleanup(func() { otel.SetTracerProvider(prev) })
	return sr
}

func spanAttr(s sdktrace.ReadOnlySpan, key string) string {
	for _, kv := range s.Attributes() {
		if string(kv.Key) == key {
			return kv.Value.Emit()
		}
	}
	return ""
}

func onlySpan(t *testing.T, rec *tracetest.SpanRecorder) sdktrace.ReadOnlySpan {
	t.Helper()
	if n := len(rec.Ended()); n != 1 {
		t.Fatalf("%d spans ended, want 1", n)
	}
	return rec.Ended()[0]
}

//go:noinline
func jobThatPanics(context.Context) error { panic("nightly export: nil ledger") }

func TestJobIsATraceOfItsOwn(t *testing.T) {
	assertJobSuccessSpan(t)
	assertJobErrorSpan(t)
	assertJobPanicSpan(t)
}

func assertJobSuccessSpan(t *testing.T) {
	t.Helper()
	sr := recordSpans(t)
	outer, parent := otel.Tracer("test").Start(context.Background(), "a request")
	var inside trace.SpanContext
	if err := Job(outer, "cron nightly\x1b[2J", func(ctx context.Context) error {
		inside = trace.SpanContextFromContext(ctx)
		_, step := otel.Tracer("test").Start(ctx, "SELECT")
		step.End()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	parent.End()
	spans := sr.Ended()
	if len(spans) != 3 {
		t.Fatalf("%d spans", len(spans))
	}
	step, job := spans[0], spans[1]
	if strings.Contains(job.Name(), "\x1b") || !strings.HasPrefix(job.Name(), "cron nightly") {
		t.Fatalf("the name kept a control byte: %q", job.Name())
	}
	if job.Parent().IsValid() || job.SpanContext().TraceID() == parent.SpanContext().TraceID() {
		t.Fatal("the job is a step of the trace it was started from")
	}
	if step.Parent().SpanID() != job.SpanContext().SpanID() || inside.SpanID() != job.SpanContext().SpanID() {
		t.Fatal("the work's own step is not under the job")
	}
	if job.SpanKind() != trace.SpanKindInternal || job.Status().Code == codes.Error {
		t.Fatalf("kind %v, status %v", job.SpanKind(), job.Status())
	}
}

func assertJobErrorSpan(t *testing.T) {
	t.Helper()
	sr := recordSpans(t)
	want := errors.New("ledger closed\x07" + strings.Repeat("x", 2000))
	if err := Job(context.Background(), "cron close", func(context.Context) error { return want }); err != want {
		t.Fatalf("returned %v", err)
	}
	if st := onlySpan(t, sr).Status(); st.Code != codes.Error || st.Description != "" {
		t.Fatalf("a failed job's status = %+v, want Error with empty description", st)
	}
}

func assertJobPanicSpan(t *testing.T) {
	t.Helper()
	sr := recordSpans(t)
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_ = Job(context.Background(), "cron export", jobThatPanics)
	}()
	if recovered != "nightly export: nil ledger" {
		t.Fatalf("the caller recovered %v", recovered)
	}
	sp := onlySpan(t, sr)
	stack := spanAttr(sp, "exception.stacktrace")
	if sp.Status().Code != codes.Error || sp.Status().Description != "" ||
		!strings.HasPrefix(stack, "github.com/DonaldMurillo/gofastr/core/tracing.jobThatPanics(") {
		t.Fatalf("a panicked job: status %+v, stack:\n%s", sp.Status(), stack)
	}
}

func TestJobWithNoTracerIsACall(t *testing.T) {
	ran := false
	if err := Job(context.Background(), "cron x", func(context.Context) error { ran = true; return nil }); err != nil || !ran {
		t.Fatalf("ran=%v, %v", ran, err)
	}
}

type jobLedgerError struct{}

func (jobLedgerError) Error() string { return "ledger closed" }

func TestJobSpanCarriesErrorType(t *testing.T) {
	sr := recordSpans(t)
	_ = Job(context.Background(), "cron close", func(context.Context) error {
		return fmt.Errorf("close: %w", jobLedgerError{})
	})
	if got := spanAttr(onlySpan(t, sr), "error.type"); got != "tracing.jobLedgerError" {
		t.Errorf("failed job error.type = %q, want %q", got, "tracing.jobLedgerError")
	}

	sr = recordSpans(t)
	func() {
		defer func() { _ = recover() }()
		_ = Job(context.Background(), "cron export", jobThatPanics)
	}()
	if got := spanAttr(onlySpan(t, sr), "error.type"); got != ErrorTypePanic {
		t.Errorf("panicked job error.type = %q, want %q", got, ErrorTypePanic)
	}

	sr = recordSpans(t)
	_ = Job(context.Background(), "cron ok", func(context.Context) error { return nil })
	if got := spanAttr(onlySpan(t, sr), "error.type"); got != "" {
		t.Errorf("succeeded job error.type = %q", got)
	}
}

type legacyConn struct {
	calls                  int
	stmtClosed, rolledBack bool
	rollbackErr            error
}

func (c *legacyConn) Prepare(string) (driver.Stmt, error) { return &legacyStmt{c}, nil }
func (c *legacyConn) Close() error                        { return nil }
func (c *legacyConn) Begin() (driver.Tx, error)           { return legacyTx{c}, nil }
func (c *legacyConn) Exec(string, []driver.Value) (driver.Result, error) {
	c.calls++
	return driver.RowsAffected(1), nil
}
func (c *legacyConn) Query(string, []driver.Value) (driver.Rows, error) { c.calls++; return nil, nil }

type legacyTx struct{ c *legacyConn }

func (legacyTx) Commit() error      { return nil }
func (tx legacyTx) Rollback() error { tx.c.rolledBack = true; return tx.c.rollbackErr }

type legacyStmt struct{ c *legacyConn }

func (s *legacyStmt) Close() error  { s.c.stmtClosed = true; return nil }
func (s *legacyStmt) NumInput() int { return -1 }
func (s *legacyStmt) Exec([]driver.Value) (driver.Result, error) {
	s.c.calls++
	return driver.RowsAffected(1), nil
}
func (s *legacyStmt) Query([]driver.Value) (driver.Rows, error) { s.c.calls++; return nil, nil }

type cancelingDriver struct {
	legacyConn
	cancel context.CancelFunc
}

func (d *cancelingDriver) Open(string) (driver.Conn, error) { return d, nil }
func (d *cancelingDriver) Prepare(q string) (driver.Stmt, error) {
	d.cancel()
	return d.legacyConn.Prepare(q)
}
func (d *cancelingDriver) Begin() (driver.Tx, error) { d.cancel(); return d.legacyConn.Begin() }

func TestLegacyDriverCanceledDuringPrepareAndBegin(t *testing.T) {
	rec := recordSpans(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	d := &cancelingDriver{cancel: cancel}
	db := sql.OpenDB(WrapConnector(dsnConnector{driver: d}, "legacy"))
	defer db.Close()

	if stmt, err := db.PrepareContext(ctx, "SELECT 1"); stmt != nil || !errors.Is(err, context.Canceled) || !d.stmtClosed {
		t.Errorf("PrepareContext stmt=%t err=%v closed=%t", stmt != nil, err, d.stmtClosed)
	}

	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	d.cancel = cancel
	if tx, err := db.BeginTx(ctx, nil); tx != nil || !errors.Is(err, context.Canceled) || !d.rolledBack {
		t.Fatalf("BeginTx tx=%t err=%v rolledBack=%t", tx != nil, err, d.rolledBack)
	}
	if spans := rec.Ended(); len(spans) != 2 || spans[0].Name() != "BEGIN" || spans[1].Name() != "ROLLBACK" {
		t.Error("expected BEGIN and ROLLBACK spans for the canceled transaction")
	}
}

func TestLegacyCanceledBeginDiscardsFailedRollback(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	d := &cancelingDriver{cancel: cancel}
	d.rollbackErr = driver.ErrBadConn
	db := sql.OpenDB(WrapConnector(dsnConnector{driver: d}, "legacy"))
	defer db.Close()
	if _, err := db.BeginTx(ctx, nil); !errors.Is(err, context.Canceled) || !d.rolledBack {
		t.Fatalf("BeginTx = %v, rolled back = %t", err, d.rolledBack)
	}
	if n := db.Stats().OpenConnections; n != 0 {
		t.Errorf("pool retained %d connections after the failed rollback", n)
	}
}

func TestLegacyDriverHonorsCanceledCtx(t *testing.T) {
	inner := &legacyConn{}
	c := &tracedConn{inner: inner}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := c.ExecContext(ctx, "UPDATE t SET a = 1", nil); !errors.Is(err, context.Canceled) {
		t.Errorf("conn exec: %v", err)
	}
	if _, err := c.QueryContext(ctx, "SELECT 1", nil); !errors.Is(err, context.Canceled) {
		t.Errorf("conn query: %v", err)
	}
	st, err := c.Prepare("UPDATE t SET a = 1")
	if err != nil {
		t.Fatal(err)
	}
	ts := st.(*tracedStmt)
	if _, err := ts.ExecContext(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("stmt exec: %v", err)
	}
	if _, err := ts.QueryContext(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("stmt query: %v", err)
	}
	if inner.calls != 0 {
		t.Errorf("the driver ran %d statements after cancellation", inner.calls)
	}
}

type convStmt struct{ legacyStmt }

func (convStmt) ColumnConverter(int) driver.ValueConverter { return driver.DefaultParameterConverter }

type convConn struct{ legacyConn }

func (c *convConn) Prepare(string) (driver.Stmt, error) {
	return &convStmt{legacyStmt{&c.legacyConn}}, nil
}

func TestColumnConverterForwarded(t *testing.T) {
	plain, err := (&tracedConn{inner: &legacyConn{}}).Prepare("SELECT 1")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := plain.(driver.ColumnConverter); ok {
		t.Error("a statement without ColumnConverter gained one")
	}
	conv, err := (&tracedConn{inner: &convConn{}}).Prepare("SELECT 1")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := conv.(driver.ColumnConverter); !ok {
		t.Error("the statement's ColumnConverter was hidden")
	}
}

func TestLegacyDriverRejectsTxOptions(t *testing.T) {
	c := &tracedConn{inner: &legacyConn{}}
	for _, opts := range []driver.TxOptions{
		{Isolation: driver.IsolationLevel(sql.LevelSerializable)},
		{ReadOnly: true},
	} {
		if _, err := c.BeginTx(context.Background(), opts); err == nil {
			t.Errorf("BeginTx(%+v) on a legacy driver succeeded", opts)
		}
	}
	if _, err := c.BeginTx(context.Background(), driver.TxOptions{}); err != nil {
		t.Errorf("BeginTx with default options: %v", err)
	}
}

func TestQueryTextStripsLiterals(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{`SELECT * FROM t WHERE a = $1 AND b = ?2 AND c = :name`, `SELECT * FROM t WHERE a = $1 AND b = ?2 AND c = :name`},
		{`SELECT * FROM t WHERE x = 'a''b' AND y = 3.5e+2`, `SELECT * FROM t WHERE x = ? AND y = ?`},
		{`SELECT $$secret$$, $tag$more$tag$ FROM t`, `SELECT ?, ? FROM t`},
		{"SELECT a -- 'secret'\nFROM t /* 99 */ WHERE b = -1", `SELECT a FROM t WHERE b = -?`},
		{`SELECT "col 42", t1.c2 FROM t1 LIMIT 10 OFFSET 0x1F`, `SELECT "col 42", t1.c2 FROM t1 LIMIT ? OFFSET ?`},
		{"INSERT INTO t\n\t(a)\n VALUES ('unterminated", `INSERT INTO t (a) VALUES (?`},
		{"SELECT 'a\x1b[2J'", `SELECT ?`},
		{"SELECT \"a\x1b\"", `SELECT "a%1b"`},
	} {
		if got := queryText(tc.in, sqlredact.Postgres); got != tc.want {
			t.Errorf("queryText(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestQueryTextPerSystemQuoting(t *testing.T) {
	for _, tc := range []struct{ in, system, want string }{
		{`SELECT E'prefix\'TOPSECRET' FROM t`, "postgresql", `SELECT E? FROM t`},
		{`SELECT e'a\\' , 'b' FROM t`, "postgresql", `SELECT e? , ? FROM t`},
		{`SELECT 'C:\' FROM t WHERE x LIKE'y'`, "postgresql", `SELECT ? FROM t WHERE x LIKE?`},
		{`SELECT "col" FROM t`, "postgresql", `SELECT "col" FROM t`},
		{`SELECT 'a\'TOPSECRET' FROM t`, "mysql", `SELECT ? FROM t`},
		{`SELECT "TOPSECRET", 'b' FROM t`, "mysql", `SELECT ?, ? FROM t`},
		{`SELECT * FROM t WHERE email = "a@b.c"`, "sqlite", `SELECT * FROM t WHERE email = ?`},
		{`SELECT 'C:\' FROM t WHERE x LIKE'y'`, "sqlite", `SELECT ? FROM t WHERE x LIKE?`},
		{`/* a /* b */ it's */ SELECT 'TOPSECRET'`, "postgresql", `SELECT ?`},
		{"SELECT 1 # it's\nFROM t WHERE a = 'TOPSECRET'", "mysql", `SELECT ? FROM t WHERE a = ?`},
		{`SELECT "TOPSECRET", 'a\'TOPSECRET' FROM t`, "sqlserver", `SELECT ?, ?`},
	} {
		if got := queryText(tc.in, sqlredact.ForSystem(tc.system)); got != tc.want {
			t.Errorf("queryText(%q) on %s = %q, want %q", tc.in, tc.system, got, tc.want)
		}
	}
}

func TestQueryTextCapsLength(t *testing.T) {
	q := "INSERT INTO t (a) VALUES " + strings.Repeat("(?), ", 5000)
	if got := queryText(q, sqlredact.Postgres); len(got) > maxQueryText {
		t.Errorf("len = %d, want at most %d", len(got), maxQueryText)
	}
}

func TestSpanNameIsFirstKeyword(t *testing.T) {
	for in, want := range map[string]string{
		"select 1": "SELECT", "  /* app:x */ -- note\n with q": "WITH",
		"(SELECT 1)": "SQL", "": "SQL", "PRAGMA foreign_keys=on": "PRAGMA",
	} {
		if got := spanName(in); got != want {
			t.Errorf("spanName(%q) = %q, want %q", in, got, want)
		}
	}
}

type customErr struct{}

func (*customErr) Error() string { return "boom" }

func TestErrorTypeSeesThroughWrapping(t *testing.T) {
	multi := fmt.Errorf("begin: %w (attempt %w)", &customErr{}, context.Canceled)
	for _, tc := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("outer: %w", fmt.Errorf("inner: %w", &customErr{})), "*tracing.customErr"},
		{errors.New("plain"), "*errors.errorString"},
		{fmt.Errorf("outer: %w", multi), "*tracing.customErr"},
		{nil, "<nil>"},
	} {
		if got := ErrorType(tc.err); got != tc.want {
			t.Errorf("ErrorType(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}

func TestErrorTypeUnwrapsOnlyFmt(t *testing.T) {
	sentinel := errors.New("sentinel")
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"join", errors.Join(&customErr{}, sentinel), "*errors.joinError"},
		{"wrapped-join", fmt.Errorf("outer: %w", errors.Join(&customErr{}, sentinel)), "*errors.joinError"},
		{"wrapped-sentinel", fmt.Errorf("outer: %w", sentinel), "*errors.errorString"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ErrorType(tc.err); got != tc.want {
				t.Errorf("ErrorType = %q, want %q", got, tc.want)
			}
		})
	}
}

type stubRT struct{ status, closed int }

func (s *stubRT) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: s.status, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
}
func (s *stubRT) CloseIdleConnections() { s.closed++ }

func TestSweepTracingProviderInstalledAfterWrap(t *testing.T) {
	recordSpans(t)
	rt := Transport(&stubRT{status: 200})
	rec := recordSpans(t)
	req, _ := http.NewRequest(http.MethodGet, "http://example.test/", nil)
	if _, err := rt.RoundTrip(req); err != nil {
		t.Fatal(err)
	}
	onlySpan(t, rec)
}

func TestSweepTracingErrorTypeNotMessage(t *testing.T) {
	rec := recordSpans(t)
	(&tracedConn{}).end(context.Background(), "SELECT 1", time.Now(), errors.New("duplicate key value 'alice@example.com'"))
	s := onlySpan(t, rec)
	if s.Status().Code != codes.Error || s.Status().Description != "" || spanAttr(s, "error.type") != "*errors.errorString" {
		t.Fatalf("status=%+v error.type=%q", s.Status(), spanAttr(s, "error.type"))
	}
}

func TestSweepTracingURLDropsSecretParts(t *testing.T) {
	rec := recordSpans(t)
	u, _ := url.Parse("http://user:pw@example.test/hook?token=s3cret#frag")
	if _, err := Transport(&stubRT{status: 200}).RoundTrip(&http.Request{Method: http.MethodGet, URL: u, Header: http.Header{}}); err != nil {
		t.Fatal(err)
	}
	if got := spanAttr(onlySpan(t, rec), "url.full"); got != "http://example.test/hook" {
		t.Fatalf("url.full = %q", got)
	}
}

func TestSweepTracingStatusMarksError(t *testing.T) {
	for _, tc := range []struct {
		status int
		failed bool
	}{{200, false}, {399, false}, {400, true}, {404, true}, {503, true}} {
		rec := recordSpans(t)
		req, _ := http.NewRequest(http.MethodGet, "http://example.test/", nil)
		if _, err := Transport(&stubRT{status: tc.status}).RoundTrip(req); err != nil {
			t.Fatal(err)
		}
		span := onlySpan(t, rec)
		want := ""
		if tc.failed {
			want = strconv.Itoa(tc.status)
		}
		if (span.Status().Code == codes.Error) != tc.failed || spanAttr(span, "error.type") != want || span.Status().Description != "" {
			t.Errorf("status %d: code=%v errType=%q desc=%q", tc.status, span.Status().Code, spanAttr(span, "error.type"), span.Status().Description)
		}
	}
}

type headerRT struct{ got http.Header }

func (h *headerRT) RoundTrip(r *http.Request) (*http.Response, error) {
	h.got = r.Header.Clone()
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
}

func TestSweepTracingCallerTraceparentForwardedUnchanged(t *testing.T) {
	recordSpans(t)
	const caller = "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"
	base := &headerRT{}
	ctx, parent := otel.Tracer("test").Start(context.Background(), "request")
	defer parent.End()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.test/", nil)
	req.Header.Set("traceparent", caller)
	if _, err := Transport(base).RoundTrip(req); err != nil {
		t.Fatal(err)
	}
	if got := base.got.Get("traceparent"); got != caller {
		t.Fatalf("traceparent = %q, want %q", got, caller)
	}
}

func TestSweepTracingCloseIdleConnectionsForwards(t *testing.T) {
	base := &stubRT{status: 200}
	(&http.Client{Transport: Transport(base)}).CloseIdleConnections()
	if base.closed != 1 {
		t.Fatalf("base saw %d CloseIdleConnections calls", base.closed)
	}
}

type skipConn struct{ legacyConn }

func (skipConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return nil, driver.ErrSkip
}

func TestSweepTracingErrSkipRecordsNoSpan(t *testing.T) {
	rec := recordSpans(t)
	if _, err := (&tracedConn{inner: &skipConn{}}).ExecContext(context.Background(), "UPDATE t SET a = 1", nil); !errors.Is(err, driver.ErrSkip) {
		t.Fatalf("err = %v, want driver.ErrSkip", err)
	}
	if n := len(rec.Ended()); n != 0 {
		t.Fatalf("%d spans for an ErrSkip answer", n)
	}
}

func TestSweepTracingCommitUnderBeginContext(t *testing.T) {
	rec := recordSpans(t)
	ctx, parent := otel.Tracer("test").Start(context.Background(), "request")
	tx, err := (&tracedConn{inner: &legacyConn{}}).BeginTx(ctx, driver.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	parent.End()
	commits := 0
	for _, s := range rec.Ended() {
		if s.Name() == "COMMIT" {
			commits++
			if s.Parent().SpanID() != parent.SpanContext().SpanID() {
				t.Fatal("COMMIT is not under the context BeginTx was given")
			}
		}
	}
	if commits != 1 {
		t.Fatalf("%d COMMIT spans, want 1", commits)
	}
}

func TestSweepTracingLegacyDriverRefusesNamedArgs(t *testing.T) {
	inner := &legacyConn{}
	_, err := (&tracedConn{inner: inner}).ExecContext(context.Background(), "UPDATE t SET a = :a", []driver.NamedValue{{Name: "a", Ordinal: 1, Value: 1}})
	if err == nil || inner.calls != 0 {
		t.Fatalf("err = %v, calls = %d; a named argument reached a legacy driver", err, inner.calls)
	}
}

func TestSweepTracingQueryTextCapIs4KiB(t *testing.T) {
	q := "INSERT INTO t (a) VALUES " + strings.Repeat("(?), ", 5000)
	if got := len(queryText(q, sqlredact.Postgres)); got > 4096 || got < 4000 {
		t.Fatalf("len(db.query.text) = %d, want the first 4 KiB", got)
	}
}

func TestSweepTracingDriverNameToSystem(t *testing.T) {
	for in, want := range map[string]string{
		"sqlite3": "sqlite", "sqlite": "sqlite", "postgres": "postgresql", "pgx": "postgresql",
		"pgx/v5": "postgresql", "mysql": "mysql", "clickhouse": "clickhouse",
	} {
		if got := dbSystem(in); got != want {
			t.Errorf("dbSystem(%q) = %q, want %q", in, got, want)
		}
	}
}

type checkingConn struct {
	legacyConn
	pingErr error
}

func (c *checkingConn) Ping(context.Context) error { return c.pingErr }
func (c *checkingConn) CheckNamedValue(nv *driver.NamedValue) error {
	nv.Value = "checked"
	return nil
}

func TestLegacyStatementsRunThroughTheTracedWrappers(t *testing.T) {
	rec := recordSpans(t)
	inner := &legacyConn{}
	c := &tracedConn{inner: inner}
	st, err := c.Prepare("UPDATE t SET a = ?")
	if err != nil {
		t.Fatal(err)
	}
	ts := st.(*tracedStmt)
	if res, err := ts.Exec([]driver.Value{int64(1)}); err != nil || res != driver.RowsAffected(1) {
		t.Fatalf("Exec = %v, %v", res, err)
	}
	if _, err := ts.Query(nil); err != nil || inner.calls != 2 {
		t.Fatalf("Query err=%v, driver calls=%d, want 2", err, inner.calls)
	}
	named := []driver.NamedValue{{Name: "a", Ordinal: 1, Value: int64(1)}}
	if _, err := ts.ExecContext(t.Context(), named); err == nil || !strings.Contains(err.Error(), "named parameters") || inner.calls != 2 {
		t.Fatalf("a named parameter reached a positional-only driver: err=%v calls=%d", err, inner.calls)
	}
	spans := rec.Ended()
	if len(spans) != 3 || spans[0].Name() != "UPDATE" || spans[1].Status().Code == codes.Error || spans[2].Status().Code != codes.Error {
		t.Fatalf("want three UPDATE spans with only the refused one in error, got %d", len(spans))
	}
	tx, err := c.Begin()
	if err != nil || tx.Rollback() != nil || !inner.rolledBack {
		t.Fatalf("Begin/Rollback err=%v rolledBack=%t", err, inner.rolledBack)
	}
}

func TestOptionalDriverInterfacesAreForwarded(t *testing.T) {
	plain := &tracedConn{inner: &legacyConn{}}
	nv := driver.NamedValue{Value: "raw"}
	if plain.Ping(t.Context()) != nil || plain.CheckNamedValue(&nv) != driver.ErrSkip || nv.Value != "raw" {
		t.Error("a driver without Pinger or NamedValueChecker must answer nil and ErrSkip")
	}
	down := errors.New("db down")
	checking := &tracedConn{inner: &checkingConn{pingErr: down}}
	st, err := checking.Prepare("SELECT 1")
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(checking.Ping(t.Context()), down) || st.(*tracedStmt).CheckNamedValue(&nv) != nil || nv.Value != "checked" {
		t.Errorf("Ping or CheckNamedValue did not reach the driver: nv=%v", nv.Value)
	}
	conv, err := (&tracedConn{inner: &convConn{}}).Prepare("SELECT 1")
	if err != nil || conv.(driver.ColumnConverter).ColumnConverter(0) != driver.DefaultParameterConverter {
		t.Errorf("ColumnConverter was not the statement's own (err=%v)", err)
	}
	d := &cancelingDriver{}
	wrapped := WrapConnector(dsnConnector{driver: d}, "legacy")
	if wrapped.Driver() != driver.Driver(d) || wrapped.(io.Closer).Close() != nil {
		t.Error("the wrapped connector must report its driver and close cleanly without a Closer")
	}
	base := &stubRT{status: 200}
	if got := Transport(base).(interface{ Unwrap() http.RoundTripper }).Unwrap(); got != http.RoundTripper(base) {
		t.Errorf("Unwrap = %v, want the base transport", got)
	}
	if db, err := OpenDB("gofastr-no-such-driver", "postgres://u:hunter2@db/app"); db != nil || err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("OpenDB(unknown driver) = %v, %v", db, err)
	}
}
