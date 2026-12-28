// Package guard has the SQL run with a context ask first, so that who made the
// context can refuse what still uses it later. The SQLite of an app compiled to
// WebAssembly is guarded.
//
// EXPERIMENTAL: the API may change in any release; pin a version.
package guard

import (
	"context"
	"database/sql/driver"
	"errors"
	"slices"
	"sync"
)

// Enter is asked before a statement runs, or a transaction begins, with a
// context made by With. An error refuses it, and leave, never nil without one,
// is called once the statement ran. Rows are read after that. In a transaction
// each With is asked once, and leave is called when the transaction is over.
// Until then what the With runs on other connections is let in with it.
// inTx says that somebody else began it, so that waiting may keep others from
// the database.
type Enter func(ctx context.Context, inTx bool) (leave func(), err error)

type key struct{}

// With is ctx whose statements, and those of every context made from it, ask
// enter. With nil they ask nobody.
func With(ctx context.Context, enter Enter) context.Context {
	if enter == nil {
		return context.WithValue(ctx, key{}, (*with)(nil))
	}
	return context.WithValue(ctx, key{}, &with{enter: enter})
}

type with struct {
	enter Enter
	mu    sync.Mutex
	open  []*pass // of the transactions that are open
}

// pass is what Enter let in: one connection, and those that came while it had a
// transaction open.
type pass struct {
	leave      func()
	conns, txs int
}

func (w *with) ask(ctx context.Context, inTx bool) (*pass, error) {
	if p := w.beside(); p != nil {
		return p, nil
	}
	leave, err := w.enter(ctx, inTx)
	if err == nil {
		return &pass{leave: leave, conns: 1}, nil
	}
	if p := w.beside(); p != nil { // began while enter waited
		return p, nil
	}
	return nil, err
}

func (w *with) beside() *pass {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.open) == 0 {
		return nil
	}
	w.open[0].conns++
	return w.open[0]
}

func (w *with) began(p *pass) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if p.txs++; p.txs == 1 {
		w.open = append(w.open, p) //gofastr:allow(growmap) one for each open transaction, dropped when it ends
	}
}

func (w *with) left(p *pass, inTx bool) {
	w.mu.Lock()
	if inTx {
		if p.txs--; p.txs == 0 {
			w.open = slices.DeleteFunc(w.open, func(o *pass) bool { return o == p })
		}
	}
	p.conns--
	last := p.conns == 0
	w.mu.Unlock()
	if last {
		p.leave()
	}
}

// Conn is what the connections of a guarded driver have to be.
type Conn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
	driver.SessionResetter
	driver.Validator
	// InTransaction asks SQLite whether a transaction is open, whatever began it.
	InTransaction() bool
}

// Driver is d, whose connections are a Conn, with guarded ones. A type
// assertion does not reach d's own.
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
	in, ok := opened.(Conn)
	if !ok {
		return nil, errors.Join(errors.New("sqlite/guard: the driver's connections are not a guard.Conn"), opened.Close())
	}
	return &conn{Conn: in, let: map[*with]*let{}}, nil
}

type conn struct {
	Conn
	let   map[*with]*let // what runs now, or since a transaction began
	asked bool           // since then
}

type let struct {
	pass *pass
	inTx bool
}

func (c *conn) enter(ctx context.Context) error {
	w, _ := ctx.Value(key{}).(*with)
	if w == nil || c.let[w] != nil {
		return nil
	}
	c.asked = true
	p, err := w.ask(ctx, c.InTransaction())
	if err != nil {
		return err
	}
	c.let[w] = &let{pass: p} //gofastr:allow(growmap) one for each With of the open transaction, cleared when it ends
	return nil
}

// ran is called after what may have begun or ended a transaction.
func (c *conn) ran() {
	if !c.asked {
		return
	}
	if !c.InTransaction() {
		c.leave()
		return
	}
	for w, l := range c.let {
		if !l.inTx {
			l.inTx = true
			w.began(l.pass)
		}
	}
}

func (c *conn) leave() {
	c.asked = false
	for w, l := range c.let {
		w.left(l.pass, l.inTx)
	}
	clear(c.let)
}

func run[T any](ctx context.Context, c *conn, do func() (T, error)) (out T, err error) {
	defer c.ran()
	if err := c.enter(ctx); err != nil {
		return out, err
	}
	return do()
}

// IsValid is called as the connection goes back to the pool, where a
// transaction that nobody ended would come to others.
func (c *conn) IsValid() bool {
	if c.asked {
		if _, err := c.Conn.ExecContext(context.Background(), "ROLLBACK", nil); err != nil {
			return false
		}
		c.ran()
	}
	return c.Conn.IsValid()
}

func (c *conn) Close() error {
	defer c.leave()
	return c.Conn.Close()
}

func (c *conn) Prepare(query string) (driver.Stmt, error) {
	return c.PrepareContext(context.Background(), query)
}

func (c *conn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	s, err := c.Conn.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	in, ok := s.(innerStmt)
	if !ok {
		return nil, errors.Join(errors.New("sqlite/guard: the driver's statements take no context"), s.Close())
	}
	return &stmt{in, c}, nil
}

func (c *conn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	t, err := run(ctx, c, func() (driver.Tx, error) { return c.Conn.BeginTx(ctx, opts) })
	if err != nil {
		return nil, err
	}
	return &tx{t, c}, nil
}

func (c *conn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	return run(ctx, c, func() (driver.Result, error) { return c.Conn.ExecContext(ctx, query, args) })
}

func (c *conn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	return run(ctx, c, func() (driver.Rows, error) { return c.Conn.QueryContext(ctx, query, args) })
}

type tx struct {
	driver.Tx
	c *conn
}

func (t *tx) Commit() error {
	defer t.c.ran()
	return t.Tx.Commit()
}

func (t *tx) Rollback() error {
	defer t.c.ran()
	return t.Tx.Rollback()
}

type innerStmt interface {
	driver.Stmt
	driver.StmtExecContext
	driver.StmtQueryContext
}

type stmt struct {
	innerStmt
	c *conn
}

func (s *stmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	return run(ctx, s.c, func() (driver.Result, error) { return s.innerStmt.ExecContext(ctx, args) })
}

func (s *stmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	return run(ctx, s.c, func() (driver.Rows, error) { return s.innerStmt.QueryContext(ctx, args) })
}
