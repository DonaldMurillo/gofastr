// Package sqlcount wraps a database/sql driver to count statement compiles,
// for tests and benchmarks that measure prepared statement reuse.
package sqlcount

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"sync"
	"sync/atomic"
)

// Counter counts how often the driver compiled SQL: a Prepare, or a direct
// Query or Exec that compiles and discards its statement.
type Counter struct {
	compiles atomic.Int64
	mu       sync.Mutex
	seen     []Statement
	record   bool
}

// Statement is one recorded compile: its SQL, and its arguments when the
// driver ran it directly.
type Statement struct {
	SQL  string
	Args []any
	Exec bool
}

// Compiles returns the number of compiles so far.
func (c *Counter) Compiles() int64 { return c.compiles.Load() }

// Record starts keeping each compiled statement, in order, for Seen.
func (c *Counter) Record() {
	c.mu.Lock()
	c.record = true
	c.seen = nil
	c.mu.Unlock()
}

// Seen returns the statements compiled since Record and stops recording.
func (c *Counter) Seen() []Statement {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.record = false
	return c.seen
}

func (c *Counter) note(query string, args []driver.NamedValue, exec bool) {
	c.compiles.Add(1)
	c.mu.Lock()
	if c.record {
		st := Statement{SQL: query, Exec: exec}
		for _, a := range args {
			st.Args = append(st.Args, a.Value)
		}
		c.seen = append(c.seen, st)
	}
	c.mu.Unlock()
}

// Open opens dsn on the registered driver name and counts its compiles.
func Open(driverName, dsn string) (*sql.DB, *Counter, error) {
	probe, err := sql.Open(driverName, dsn)
	if err != nil {
		return nil, nil, err
	}
	d := probe.Driver()
	_ = probe.Close()
	dc, ok := d.(driver.DriverContext)
	if !ok {
		return nil, nil, errors.New("sqlcount: driver has no OpenConnector")
	}
	inner, err := dc.OpenConnector(dsn)
	if err != nil {
		return nil, nil, err
	}
	c := &Counter{}
	return sql.OpenDB(connector{inner: inner, c: c}), c, nil
}

type connector struct {
	inner driver.Connector
	c     *Counter
}

func (k connector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := k.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &countingConn{Conn: conn, c: k.c}, nil
}

func (k connector) Driver() driver.Driver { return k.inner.Driver() }

type countingConn struct {
	driver.Conn
	c *Counter
}

func (w *countingConn) Prepare(query string) (driver.Stmt, error) {
	return w.PrepareContext(context.Background(), query)
}

func (w *countingConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	w.c.note(query, nil, false)
	if p, ok := w.Conn.(driver.ConnPrepareContext); ok {
		return p.PrepareContext(ctx, query)
	}
	return w.Conn.Prepare(query)
}

func (w *countingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	q, ok := w.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	w.c.note(query, args, false)
	return q.QueryContext(ctx, query, args)
}

func (w *countingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	e, ok := w.Conn.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	w.c.note(query, args, true)
	return e.ExecContext(ctx, query, args)
}

func (w *countingConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if b, ok := w.Conn.(driver.ConnBeginTx); ok {
		return b.BeginTx(ctx, opts)
	}
	return nil, errors.New("sqlcount: driver has no BeginTx")
}

func (w *countingConn) ResetSession(ctx context.Context) error {
	if r, ok := w.Conn.(driver.SessionResetter); ok {
		return r.ResetSession(ctx)
	}
	return nil
}

func (w *countingConn) IsValid() bool {
	if v, ok := w.Conn.(driver.Validator); ok {
		return v.IsValid()
	}
	return true
}

func (w *countingConn) CheckNamedValue(nv *driver.NamedValue) error {
	if c, ok := w.Conn.(driver.NamedValueChecker); ok {
		return c.CheckNamedValue(nv)
	}
	return driver.ErrSkip
}
