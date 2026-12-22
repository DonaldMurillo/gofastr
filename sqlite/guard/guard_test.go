package guard_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/DonaldMurillo/gofastr/sqlite/guard"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

var errNo = errors.New("no")

func open(t *testing.T) *sql.DB {
	t.Helper()
	probe, err := sql.Open("sqlite3", "")
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	d := guard.Driver(probe.Driver().(driver.DriverContext))
	c, err := d.(driver.DriverContext).OpenConnector(filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Driver() != d {
		t.Error("the connector names a driver without the guard")
	}
	db := sql.OpenDB(c)
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE t (n INTEGER)`); err != nil {
		t.Fatal(err)
	}
	return db
}

func count(t *testing.T, db *sql.DB) (n int) {
	t.Helper()
	if err := db.QueryRow(`SELECT COUNT(*) FROM t`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

const add = `INSERT INTO t (n) VALUES (1)`

// ways is each way to run a statement with a context of its own.
func ways(t *testing.T, db *sql.DB) map[string]func(context.Context) error {
	t.Helper()
	exec := func(_ sql.Result, err error) error { return err }
	read := func(rows *sql.Rows, err error) error {
		if err != nil {
			return err
		}
		for rows.Next() {
		}
		return errors.Join(rows.Err(), rows.Close())
	}
	stmt, err := db.Prepare(add + ` RETURNING n`)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stmt.Close() })
	return map[string]func(context.Context) error{
		"exec":  func(ctx context.Context) error { return exec(db.ExecContext(ctx, add)) },
		"query": func(ctx context.Context) error { return read(db.QueryContext(ctx, add+` RETURNING n`)) },
		"row": func(ctx context.Context) error {
			var n int
			return db.QueryRowContext(ctx, add+` RETURNING n`).Scan(&n)
		},
		"prepared exec":  func(ctx context.Context) error { return exec(stmt.ExecContext(ctx)) },
		"prepared query": func(ctx context.Context) error { return read(stmt.QueryContext(ctx)) },
		"a connection": func(ctx context.Context) error {
			c, err := db.Conn(context.Background())
			if err != nil {
				return err
			}
			defer c.Close()
			return exec(c.ExecContext(ctx, add))
		},
		"a transaction": func(ctx context.Context) error {
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			defer tx.Rollback()
			if err := exec(tx.ExecContext(context.Background(), add)); err != nil {
				return err
			}
			return tx.Commit()
		},
		"in a transaction": func(ctx context.Context) error {
			tx, err := db.Begin()
			if err != nil {
				return err
			}
			defer tx.Rollback()
			if err := exec(tx.ExecContext(ctx, add)); err != nil {
				return err
			}
			return tx.Commit()
		},
	}
}

func TestEveryStatementAsksFirst(t *testing.T) {
	db := open(t)
	for name, run := range ways(t, db) {
		t.Run(name, func(t *testing.T) {
			var asked []bool
			var refused error
			left := 0
			ctx := guard.With(t.Context(), func(ctx context.Context, inTx bool) (func(), error) {
				if ctx.Value(t) != "made from it" {
					t.Error("asked with another context")
				}
				asked = append(asked, inTx)
				return func() { left++ }, refused
			})
			ctx = context.WithoutCancel(context.WithValue(ctx, t, "made from it"))
			want := []bool{name == "in a transaction"}

			check := func(what string, ctx context.Context, wantErr error, wantRows, wantLeft int, wantAsked []bool) {
				t.Helper()
				asked, left = nil, 0
				before := count(t, db)
				err := run(ctx)
				if rows := count(t, db) - before; !errors.Is(err, wantErr) || rows != wantRows || left != wantLeft || !slices.Equal(asked, wantAsked) {
					t.Errorf("%s: %v, %d rows, asked %v, left %d times", what, err, rows, asked, left)
				}
			}
			check("allowed", ctx, nil, 1, 1, want)
			refused = errNo
			check("refused", ctx, errNo, 0, 0, want)
			check("without a guard", t.Context(), nil, 1, 0, nil)
		})
	}
}

// asker is a guard that counts.
type asker struct {
	asked  []bool
	left   int
	refuse error
}

func (a *asker) with(t *testing.T) context.Context {
	return guard.With(t.Context(), func(_ context.Context, inTx bool) (func(), error) {
		a.asked = append(a.asked, inTx)
		return func() { a.left++ }, a.refuse
	})
}

func (a *asker) want(t *testing.T, what string, asked []bool, left int) {
	t.Helper()
	if !slices.Equal(a.asked, asked) || a.left != left {
		t.Errorf("%s: asked %v, left %d times; want %v, %d", what, a.asked, a.left, asked, left)
	}
}

// begins is each way to begin a transaction, and what ends it.
func begins(t *testing.T, db *sql.DB) map[string]func(context.Context) (exec func(context.Context) error, end func() error) {
	raw := func(begin, end string) func(context.Context) (func(context.Context) error, func() error) {
		return func(ctx context.Context) (func(context.Context) error, func() error) {
			c, err := db.Conn(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.ExecContext(ctx, begin); err != nil {
				t.Fatal(err)
			}
			exec := func(ctx context.Context) error { _, err := c.ExecContext(ctx, add); return err }
			return exec, func() error {
				stmt, err := c.PrepareContext(ctx, end)
				if err != nil {
					return err
				}
				_, err = stmt.ExecContext(ctx)
				return errors.Join(err, stmt.Close(), c.Close())
			}
		}
	}
	usual := func(end func(*sql.Tx) error) func(context.Context) (func(context.Context) error, func() error) {
		return func(ctx context.Context) (func(context.Context) error, func() error) {
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			return func(ctx context.Context) error { _, err := tx.ExecContext(ctx, add); return err }, func() error { return end(tx) }
		}
	}
	return map[string]func(context.Context) (func(context.Context) error, func() error){
		"Commit": usual((*sql.Tx).Commit), "Rollback": usual((*sql.Tx).Rollback),
		"COMMIT": raw("BEGIN", "COMMIT"), "END": raw("begin immediate transaction;", "END TRANSACTION"),
		"ROLLBACK": raw("BEGIN EXCLUSIVE", " rollback ;\n"),
	}
}

func TestATransactionAsksOnceAndLeavesWhenItIsOver(t *testing.T) {
	db := open(t)
	db.SetMaxOpenConns(1)
	for name, begin := range begins(t, db) {
		t.Run(name, func(t *testing.T) {
			own, other := &asker{}, &asker{}
			ctx, others := own.with(t), other.with(t)
			exec, end := begin(ctx)
			for _, ctx := range []context.Context{ctx, others, others, t.Context(), guard.With(ctx, nil)} {
				if err := exec(ctx); err != nil {
					t.Fatal(err)
				}
			}
			own.want(t, "who began it, while it is open", []bool{false}, 0)
			other.want(t, "another, while it is open", []bool{true}, 0)
			own.refuse = errNo
			if err := end(); err != nil {
				t.Errorf("the end was refused: %v", err)
			}
			own.want(t, "who began it", []bool{false}, 1)
			other.want(t, "another", []bool{true}, 1)

			own.refuse = nil
			if _, err := db.ExecContext(ctx, add); err != nil {
				t.Fatal(err)
			}
			own.want(t, "after it", []bool{false, false}, 2)
		})
	}
}

// SQLite can end a transaction by itself, and a connection can close in one.
func TestATransactionThatEndsOtherwiseLeaves(t *testing.T) {
	db := open(t)
	for name, end := range map[string]func(ctx context.Context, c *sql.Conn){
		"rolled back by a constraint": func(ctx context.Context, c *sql.Conn) {
			if _, err := c.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS u (n INTEGER UNIQUE)`); err != nil {
				t.Fatal(err)
			}
			if _, err := c.ExecContext(ctx, `INSERT OR ROLLBACK INTO u (n) VALUES (1), (1)`); err == nil {
				t.Error("a value was taken twice")
			}
			if _, err := c.ExecContext(ctx, `ROLLBACK`); err == nil {
				t.Error("there was a transaction to roll back")
			}
		},
		"closed": func(_ context.Context, c *sql.Conn) {
			if err := c.Raw(func(any) error { return driver.ErrBadConn }); !errors.Is(err, driver.ErrBadConn) {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := &asker{}
			ctx := a.with(t)
			c, err := db.Conn(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if _, err := c.ExecContext(ctx, `BEGIN`); err != nil {
				t.Fatal(err)
			}
			a.want(t, "while it is open", []bool{false}, 0)
			end(ctx, c)
			a.want(t, "after it", []bool{false}, 1)
		})
	}
}

// An end nobody refuses is one of the connection, which others get next.
func TestTheEndOfATransactionIsNotRefused(t *testing.T) {
	db := open(t)
	c, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	a := &asker{refuse: errNo}
	for _, text := range []string{"BEGIN", add} {
		if _, err := c.ExecContext(t.Context(), text); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.ExecContext(a.with(t), "COMMIT"); err != nil {
		t.Errorf("the end was refused: %v", err)
	}
	a.want(t, "of somebody else's transaction", nil, 0)
}

// Only a BEGIN that worked opens a transaction, and only an end that worked closes it.
func TestABeginOrEndThatFailsChangesNothing(t *testing.T) {
	db := open(t)
	if _, err := db.Exec(`CREATE TABLE p (id INTEGER PRIMARY KEY); CREATE TABLE c (p INTEGER REFERENCES p DEFERRABLE INITIALLY DEFERRED)`); err != nil {
		t.Fatal(err)
	}
	c, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	a := &asker{}
	ctx := a.with(t)
	step := func(ctx context.Context, text string, works bool, asked []bool, left int) {
		t.Helper()
		if _, err := c.ExecContext(ctx, text); (err == nil) != works {
			t.Fatalf("%s: %v", text, err)
		}
		a.want(t, text, asked, left)
	}
	step(t.Context(), "PRAGMA foreign_keys = ON", true, nil, 0)
	step(ctx, "BEGIN", true, []bool{false}, 0)
	step(ctx, "INSERT INTO c (p) VALUES (1)", true, []bool{false}, 0)
	step(ctx, "COMMIT", false, []bool{false}, 0)
	step(ctx, "ROLLBACK", true, []bool{false}, 1)

	held, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if _, err := held.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	step(t.Context(), "PRAGMA busy_timeout = 0", true, []bool{false}, 1)
	step(ctx, "BEGIN IMMEDIATE", false, []bool{false, false}, 2)
}

type sqliteConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
	driver.SessionResetter
	driver.Validator
}

type panicking struct{ sqliteConn }

func (panicking) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	panic("the driver")
}

type panics struct{ sqlite driver.Driver }

func (p panics) OpenConnector(string) (driver.Connector, error) { return p, nil }
func (p panics) Open(string) (driver.Conn, error)               { return p.Connect(context.Background()) }
func (p panics) Driver() driver.Driver                          { return p }
func (p panics) Connect(context.Context) (driver.Conn, error) {
	c, err := p.sqlite.Open(":memory:")
	if err != nil {
		return nil, err
	}
	return panicking{c.(sqliteConn)}, nil
}

func TestAStatementThatPanicsLeaves(t *testing.T) {
	probe, err := sql.Open("sqlite3", "")
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	c, err := guard.Driver(panics{probe.Driver()}).(driver.DriverContext).OpenConnector("")
	if err != nil {
		t.Fatal(err)
	}
	db, a := sql.OpenDB(c), &asker{}
	defer db.Close()
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the driver did not panic")
			}
		}()
		_, _ = db.ExecContext(a.with(t), add)
	}()
	a.want(t, "a statement that panics", []bool{false}, 1)
}

// A statement that only starts like a transaction is one of its own.
func TestATextThatHoldsATransactionLeavesAtItsEnd(t *testing.T) {
	db := open(t)
	a := &asker{}
	ctx := a.with(t)
	for i, text := range []string{"BEGIN; " + add + "; COMMIT", "SAVEPOINT s; RELEASE s", `CREATE TRIGGER r AFTER DELETE ON t BEGIN SELECT 1; END`} {
		if _, err := db.ExecContext(ctx, text); err != nil {
			t.Fatal(err)
		}
		a.want(t, text, make([]bool, i+1), i+1)
	}
	if _, err := db.ExecContext(ctx, `BEGIN x`); err == nil {
		t.Fatal("not a statement, but it ran")
	}
	a.want(t, "one that fails", make([]bool, 4), 4)
}

// Rows are read after the statement ran, when leave has been called.
func TestRowsOutliveTheGuard(t *testing.T) {
	db := open(t)
	for range 3 {
		if _, err := db.Exec(add); err != nil {
			t.Fatal(err)
		}
	}
	left := false
	ctx := guard.With(t.Context(), func(context.Context, bool) (func(), error) { return func() { left = true }, nil })
	rows, err := db.QueryContext(ctx, `SELECT n FROM t`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		n++
	}
	if !left || n != 3 || rows.Err() != nil {
		t.Errorf("left %v, read %d rows, %v", left, n, rows.Err())
	}
}
