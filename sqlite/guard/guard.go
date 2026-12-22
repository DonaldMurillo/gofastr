// Package guard has the SQL run with a context ask first, so that who made the
// context can refuse what still uses it later. The SQLite of an app compiled to
// WebAssembly is guarded.
package guard

import (
	"context"
	"database/sql/driver"
	"errors"
	"strings"
)

// Enter is asked before a statement runs, or a transaction begins, with a
// context made by With. An error refuses it, and leave, never nil without one,
// is called once the statement ran. Rows are read after that. In a transaction
// each With is asked once, and leave is called when the transaction is over.
// inTx says that somebody else began it, so that waiting may keep others from
// the database.
type Enter func(ctx context.Context, inTx bool) (leave func(), err error)

type key struct{}

// With is ctx whose statements, and those of every context made from it, ask
// enter. With nil they ask nobody.
func With(ctx context.Context, enter Enter) context.Context {
	return context.WithValue(ctx, key{}, &enter)
}

// Driver is d with guarded connections. They need the context forms of
// driver.Conn, and a type assertion does not reach d's own.
func Driver(d driver.DriverContext) driver.Driver { return guarded{d} }

type guarded struct{ driver.DriverContext }

func (g guarded) Open(dsn string) (driver.Conn, error) {
	c, err := g.OpenConnector(dsn)
	if err != nil {
		return nil, err
	}
	return c.Connect(context.Background())
}

func (g guarded) OpenConnector(dsn string) (driver.Connector, error) {
	c, err := g.DriverContext.OpenConnector(dsn)
	if err != nil {
		return nil, err
	}
	return connector{c, g}, nil
}

type connector struct {
	driver.Connector
	g guarded
}

func (c connector) Driver() driver.Driver { return c.g }

func (c connector) Connect(ctx context.Context) (driver.Conn, error) {
	opened, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	in, ok := opened.(inner)
	if !ok {
		return nil, errors.Join(errors.New("sqlite/guard: the driver's connections take no context"), opened.Close())
	}
	return &conn{inner: in}, nil
}

type inner interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
	driver.SessionResetter
	driver.Validator
}

type conn struct {
	inner
	inTx bool
	let  map[*Enter]func() // who let what runs now in, and its leave
}

func (c *conn) enter(ctx context.Context) error {
	e, _ := ctx.Value(key{}).(*Enter)
	if e == nil || *e == nil || c.let[e] != nil {
		return nil
	}
	leave, err := (*e)(ctx, c.inTx)
	if err != nil {
		return err
	}
	if c.let == nil {
		c.let = map[*Enter]func(){}
	}
	c.let[e] = leave //gofastr:allow(growmap) one for each With of the open transaction, cleared when it ends
	return nil
}

// ran notes that a statement ran, after which a transaction may be open.
func (c *conn) ran(inTx bool) {
	c.inTx = inTx
	if inTx {
		return
	}
	for _, leave := range c.let {
		leave()
	}
	clear(c.let)
}

func run[T any](ctx context.Context, c *conn, query string, do func() (T, error)) (out T, err error) {
	begins, ends := control(query)
	// Refused, the end of a transaction would leave it open on a connection that others get.
	if !ends {
		if err := c.enter(ctx); err != nil {
			return out, err
		}
	}
	inTx := c.inTx
	defer func() { c.ran(inTx) }()
	out, err = do()
	switch {
	case begins && err == nil:
		inTx = true
	case ends && (err == nil || strings.Contains(err.Error(), "no transaction is active")):
		inTx = false
	}
	return out, err
}

// control says whether query is the BEGIN or the end of a transaction, alone.
func control(query string) (begins, ends bool) {
	if len(query) > 64 {
		return false, false
	}
	words := strings.Fields(strings.ToUpper(strings.TrimRight(query, "; \t\r\n")))
	if n := len(words); n > 1 && words[n-1] == "TRANSACTION" {
		words = words[:n-1]
	}
	switch strings.Join(words, " ") {
	case "BEGIN", "BEGIN DEFERRED", "BEGIN IMMEDIATE", "BEGIN EXCLUSIVE":
		return true, false
	case "COMMIT", "END", "ROLLBACK":
		return false, true
	}
	return false, false
}

func (c *conn) Close() error {
	defer c.ran(false)
	return c.inner.Close()
}

func (c *conn) Prepare(query string) (driver.Stmt, error) {
	return c.PrepareContext(context.Background(), query)
}

func (c *conn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	s, err := c.inner.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	in, ok := s.(innerStmt)
	if !ok {
		return nil, errors.Join(errors.New("sqlite/guard: the driver's statements take no context"), s.Close())
	}
	return &stmt{in, c, query}, nil
}

func (c *conn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	t, err := run(ctx, c, "BEGIN", func() (driver.Tx, error) { return c.inner.BeginTx(ctx, opts) })
	if err != nil {
		return nil, err
	}
	return &tx{t, c}, nil
}

func (c *conn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	return run(ctx, c, query, func() (driver.Result, error) { return c.inner.ExecContext(ctx, query, args) })
}

func (c *conn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	return run(ctx, c, query, func() (driver.Rows, error) { return c.inner.QueryContext(ctx, query, args) })
}

type tx struct {
	driver.Tx
	c *conn
}

func (t *tx) Commit() error {
	defer t.c.ran(false)
	return t.Tx.Commit()
}

func (t *tx) Rollback() error {
	defer t.c.ran(false)
	return t.Tx.Rollback()
}

type innerStmt interface {
	driver.Stmt
	driver.StmtExecContext
	driver.StmtQueryContext
}

type stmt struct {
	innerStmt
	c     *conn
	query string
}

func (s *stmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	return run(ctx, s.c, s.query, func() (driver.Result, error) { return s.innerStmt.ExecContext(ctx, args) })
}

func (s *stmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	return run(ctx, s.c, s.query, func() (driver.Rows, error) { return s.innerStmt.QueryContext(ctx, args) })
}
