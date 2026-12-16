package tracing

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"testing"
)

// legacyConn is a driver with only the pre-context methods.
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
func (c *legacyConn) Query(string, []driver.Value) (driver.Rows, error) {
	c.calls++
	return nil, nil
}

type legacyTx struct{ c *legacyConn }

func (legacyTx) Commit() error { return nil }
func (tx legacyTx) Rollback() error {
	tx.c.rolledBack = true
	return tx.c.rollbackErr
}

type legacyStmt struct{ c *legacyConn }

func (s *legacyStmt) Close() error {
	s.c.stmtClosed = true
	return nil
}
func (s *legacyStmt) NumInput() int { return -1 }
func (s *legacyStmt) Exec([]driver.Value) (driver.Result, error) {
	s.c.calls++
	return driver.RowsAffected(1), nil
}
func (s *legacyStmt) Query([]driver.Value) (driver.Rows, error) {
	s.c.calls++
	return nil, nil
}

type cancelingDriver struct {
	legacyConn
	cancel context.CancelFunc
}

func (d *cancelingDriver) Open(string) (driver.Conn, error) { return d, nil }

func (d *cancelingDriver) Prepare(query string) (driver.Stmt, error) {
	d.cancel()
	return d.legacyConn.Prepare(query)
}

func (d *cancelingDriver) Begin() (driver.Tx, error) {
	d.cancel()
	return d.legacyConn.Begin()
}

func TestLegacyDriverCanceledDuringPrepareAndBegin(t *testing.T) {
	rec := recordSpans(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	d := &cancelingDriver{cancel: cancel}
	db := sql.OpenDB(WrapConnector(dsnConnector{driver: d}, "legacy"))
	defer db.Close()

	stmt, err := db.PrepareContext(ctx, "SELECT 1")
	if stmt != nil || !errors.Is(err, context.Canceled) || !d.stmtClosed {
		t.Errorf("PrepareContext returned a statement=%t, err=%v, closed=%t, want only context.Canceled and a closed statement", stmt != nil, err, d.stmtClosed)
	}

	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	d.cancel = cancel
	tx, err := db.BeginTx(ctx, nil)
	if tx != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("BeginTx returned a transaction=%t, err=%v, want context.Canceled", tx != nil, err)
	}
	if !d.rolledBack {
		t.Error("driver transaction was not rolled back")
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
		t.Errorf("conn exec: err = %v, want context.Canceled", err)
	}
	if _, err := c.QueryContext(ctx, "SELECT 1", nil); !errors.Is(err, context.Canceled) {
		t.Errorf("conn query: err = %v, want context.Canceled", err)
	}
	st, err := c.Prepare("UPDATE t SET a = 1")
	if err != nil {
		t.Fatal(err)
	}
	ts := st.(*tracedStmt)
	if _, err := ts.ExecContext(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("stmt exec: err = %v, want context.Canceled", err)
	}
	if _, err := ts.QueryContext(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("stmt query: err = %v, want context.Canceled", err)
	}
	if inner.calls != 0 {
		t.Errorf("the driver ran %d statements after cancellation", inner.calls)
	}
}

// convStmt is a statement that converts its own arguments.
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

// A legacy driver's Begin takes no options, so BeginTx refuses the ones it
// would silently drop, and still opens a plain transaction.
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
