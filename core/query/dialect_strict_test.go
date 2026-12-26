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
)

type probeStep struct {
	banner string
	err    error
	delay  time.Duration
}

type probeConnector struct {
	steps []probeStep
	calls atomic.Int32
}

func (c *probeConnector) Connect(context.Context) (driver.Conn, error) {
	return &probeConn{c: c}, nil
}

func (c *probeConnector) Driver() driver.Driver { return nil }

type probeConn struct{ c *probeConnector }

func (*probeConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (*probeConn) Close() error                        { return nil }
func (*probeConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }

func (p *probeConn) QueryContext(ctx context.Context, _ string, _ []driver.NamedValue) (driver.Rows, error) {
	idx := int(p.c.calls.Add(1)) - 1
	if idx >= len(p.c.steps) {
		return nil, errors.New("unexpected extra probe call")
	}
	step := p.c.steps[idx]
	if step.delay > 0 {
		t := time.NewTimer(step.delay)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		case <-t.C:
		}
	}
	if step.err != nil {
		return nil, step.err
	}
	return &singleRow{val: step.banner}, nil
}

type singleRow struct {
	val  string
	done bool
}

func (*singleRow) Columns() []string { return []string{"version"} }
func (*singleRow) Close() error      { return nil }
func (r *singleRow) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	dest[0] = r.val
	return nil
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
	pg, err := ProbePostgresStrict(t.Context(), db)
	if err != nil || !pg {
		t.Fatalf("ProbePostgresStrict = (%v, %v), want (true, nil)", pg, err)
	}
	if got := conn.calls.Load(); got != 1 {
		t.Fatalf("calls = %d, want 1", got)
	}
}

func testProbeDeterministicSQLite(t *testing.T) {
	for _, msg := range []string{
		"SQL logic error: no such function: version",
		"unknown function: version",
		`near "version": syntax error`,
	} {
		db, conn := openProbeDB(t, probeStep{err: errors.New(msg)})
		pg, err := ProbePostgresStrict(t.Context(), db)
		if err != nil || pg {
			t.Fatalf("%q: ProbePostgresStrict = (%v, %v), want (false, nil)", msg, pg, err)
		}
		if got := conn.calls.Load(); got != 1 {
			t.Fatalf("%q: calls = %d, want 1 (no retries)", msg, got)
		}
	}
}

func testProbeTransientRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, conn := openProbeDB(t,
			probeStep{err: errors.New("connection reset by peer")},
			probeStep{banner: "PostgreSQL 16.4"},
		)
		pg, err := ProbePostgresStrict(t.Context(), db)
		if err != nil || !pg {
			t.Fatalf("ProbePostgresStrict = (%v, %v), want (true, nil)", pg, err)
		}
		if got := conn.calls.Load(); got != 2 {
			t.Fatalf("calls = %d, want 2", got)
		}
	})
}

func testProbeTransientRedactsDSN(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		secretErr := errors.New(`parse "postgres://admin:supersecret@db.internal:5432/app": invalid host`)
		db, conn := openProbeDB(t,
			probeStep{err: secretErr},
			probeStep{err: secretErr},
			probeStep{err: secretErr},
		)
		pg, err := ProbePostgresStrict(t.Context(), db)
		if err == nil || pg {
			t.Fatalf("ProbePostgresStrict = (%v, %v), want (false, error)", pg, err)
		}
		if strings.Contains(err.Error(), "supersecret") {
			t.Fatalf("error leaked DSN secret: %v", err)
		}
		if got := conn.calls.Load(); got != 3 {
			t.Fatalf("calls = %d, want 3", got)
		}
	})
}

func testProbeQuotedPhraseTransient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		quoted := errors.New(`pq: role "no such function" does not exist`)
		db, conn := openProbeDB(t,
			probeStep{err: quoted},
			probeStep{err: quoted},
			probeStep{err: quoted},
		)
		if _, err := ProbePostgresStrict(t.Context(), db); err == nil {
			t.Fatal("expected error for quoted phrase, got nil")
		}
		if got := conn.calls.Load(); got != 3 {
			t.Fatalf("calls = %d, want 3", got)
		}
	})
}

func testProbeRespectsDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, _ := openProbeDB(t,
			probeStep{err: errors.New("connection refused")},
			probeStep{delay: 5 * time.Second, err: errors.New("connection refused")},
		)
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()
		if _, err := ProbePostgresStrict(ctx, db); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded", err)
		}
	})
}
