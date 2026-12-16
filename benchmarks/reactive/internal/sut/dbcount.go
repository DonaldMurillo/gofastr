package sut

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"sync/atomic"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/wire"
)

// dbCounters counts statements at the driver boundary, under everything
// the framework and the app run. It adds two atomic increments per call
// and no allocation beyond the wrappers.
type dbCounters struct {
	queries, execs, prepares, begins, commits, rollbacks, conns atomic.Uint64
}

func (c *dbCounters) snapshot() wire.DBStats {
	return wire.DBStats{
		Queries: c.queries.Load(), Execs: c.execs.Load(), Prepares: c.prepares.Load(),
		Begins: c.begins.Load(), Commits: c.commits.Load(), Rollbacks: c.rollbacks.Load(), Conns: c.conns.Load(),
	}
}

// openCounted opens dsn with driverName behind a counting connector.
func openCounted(driverName, dsn string, c *dbCounters) (*sql.DB, error) {
	probe, err := sql.Open(driverName, dsn)
	if err != nil {
		return nil, err
	}
	d := probe.Driver()
	_ = probe.Close()
	var inner driver.Connector
	if dc, ok := d.(driver.DriverContext); ok {
		if inner, err = dc.OpenConnector(dsn); err != nil {
			return nil, err
		}
	} else {
		inner = dsnConnector{dsn, d}
	}
	return sql.OpenDB(&countingConnector{inner, c}), nil
}

type dsnConnector struct {
	dsn string
	d   driver.Driver
}

func (c dsnConnector) Connect(context.Context) (driver.Conn, error) { return c.d.Open(c.dsn) }
func (c dsnConnector) Driver() driver.Driver                        { return c.d }

type countingConnector struct {
	inner driver.Connector
	c     *dbCounters
}

func (k *countingConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := k.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	k.c.conns.Add(1)
	return &countingConn{conn, k.c}, nil
}

func (k *countingConnector) Driver() driver.Driver { return k.inner.Driver() }

type countingConn struct {
	inner driver.Conn
	c     *dbCounters
}

func (k *countingConn) Prepare(query string) (driver.Stmt, error) {
	return k.PrepareContext(context.Background(), query)
}

func (k *countingConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	k.c.prepares.Add(1)
	var s driver.Stmt
	var err error
	if p, ok := k.inner.(driver.ConnPrepareContext); ok {
		s, err = p.PrepareContext(ctx, query)
	} else {
		s, err = k.inner.Prepare(query)
	}
	if err != nil {
		return nil, err
	}
	return &countingStmt{s, k.c}, nil
}

func (k *countingConn) Close() error { return k.inner.Close() }

func (k *countingConn) Begin() (driver.Tx, error) {
	return k.BeginTx(context.Background(), driver.TxOptions{})
}

func (k *countingConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	k.c.begins.Add(1)
	var tx driver.Tx
	var err error
	if b, ok := k.inner.(driver.ConnBeginTx); ok {
		tx, err = b.BeginTx(ctx, opts)
	} else {
		//lint:ignore SA1019 the fallback for a driver without BeginTx
		tx, err = k.inner.Begin() //nolint:staticcheck
	}
	if err != nil {
		return nil, err
	}
	return &countingTx{tx, k.c}, nil
}

func (k *countingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	e, ok := k.inner.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	k.c.execs.Add(1)
	return e.ExecContext(ctx, query, args)
}

func (k *countingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	q, ok := k.inner.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	k.c.queries.Add(1)
	return q.QueryContext(ctx, query, args)
}

func (k *countingConn) Ping(ctx context.Context) error {
	if p, ok := k.inner.(driver.Pinger); ok {
		return p.Ping(ctx)
	}
	return nil
}

func (k *countingConn) ResetSession(ctx context.Context) error {
	if r, ok := k.inner.(driver.SessionResetter); ok {
		return r.ResetSession(ctx)
	}
	return nil
}

func (k *countingConn) IsValid() bool {
	if v, ok := k.inner.(driver.Validator); ok {
		return v.IsValid()
	}
	return true
}

func (k *countingConn) CheckNamedValue(nv *driver.NamedValue) error {
	if c, ok := k.inner.(driver.NamedValueChecker); ok {
		return c.CheckNamedValue(nv)
	}
	return driver.ErrSkip
}

type countingTx struct {
	inner driver.Tx
	c     *dbCounters
}

func (t *countingTx) Commit() error {
	t.c.commits.Add(1)
	return t.inner.Commit()
}

func (t *countingTx) Rollback() error {
	t.c.rollbacks.Add(1)
	return t.inner.Rollback()
}

type countingStmt struct {
	inner driver.Stmt
	c     *dbCounters
}

func (s *countingStmt) Close() error  { return s.inner.Close() }
func (s *countingStmt) NumInput() int { return s.inner.NumInput() }

func (s *countingStmt) Exec(args []driver.Value) (driver.Result, error) {
	s.c.execs.Add(1)
	//lint:ignore SA1019 the legacy path for a driver without contexts
	return s.inner.Exec(args) //nolint:staticcheck
}

func (s *countingStmt) Query(args []driver.Value) (driver.Rows, error) {
	s.c.queries.Add(1)
	//lint:ignore SA1019 the legacy path for a driver without contexts
	return s.inner.Query(args) //nolint:staticcheck
}

func (s *countingStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	e, ok := s.inner.(driver.StmtExecContext)
	if !ok {
		vals, err := namedValues(args)
		if err != nil {
			return nil, err
		}
		return s.Exec(vals)
	}
	s.c.execs.Add(1)
	return e.ExecContext(ctx, args)
}

func (s *countingStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	q, ok := s.inner.(driver.StmtQueryContext)
	if !ok {
		vals, err := namedValues(args)
		if err != nil {
			return nil, err
		}
		return s.Query(vals)
	}
	s.c.queries.Add(1)
	return q.QueryContext(ctx, args)
}

func (s *countingStmt) CheckNamedValue(nv *driver.NamedValue) error {
	if c, ok := s.inner.(driver.NamedValueChecker); ok {
		return c.CheckNamedValue(nv)
	}
	return driver.ErrSkip
}

func namedValues(named []driver.NamedValue) ([]driver.Value, error) {
	out := make([]driver.Value, len(named))
	for i, nv := range named {
		if nv.Name != "" {
			return nil, driver.ErrSkip
		}
		out[i] = nv.Value
	}
	return out, nil
}
