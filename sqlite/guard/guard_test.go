package guard_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	"github.com/DonaldMurillo/gofastr/sqlite/guard"
)

var errNo = errors.New("no")

func open(t *testing.T) *sql.DB {
	t.Helper()
	d := sqltest.GuardedSQLite()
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
		"ROLLBACK":      raw("BEGIN EXCLUSIVE", " rollback ;\n"),
		"with comments": raw("/* the app */ BEGIN -- a transaction", "/* the app */ COMMIT"),
		"savepoint":     raw("SAVEPOINT s", "RELEASE s"), "script": raw(add+"; SAVEPOINT s; "+add, "ROLLBACK TO s; RELEASE s"),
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

// Work with a transaction open is let in on its other connections too, for who
// holds the transaction may need that to end it.
func TestWhatRunsBesideATransactionIsLetInWithIt(t *testing.T) {
	db := open(t)
	a, other := &asker{}, &asker{}
	ctx, others := a.with(t), other.with(t)
	begin := func(ctx context.Context) func(string) {
		c, err := db.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		run := func(text string) {
			t.Helper()
			if _, err := c.ExecContext(ctx, text); err != nil {
				t.Fatalf("%s: %v", text, err)
			}
		}
		run("BEGIN")
		return run
	}
	read := func(ctx context.Context) error {
		var n int
		return db.QueryRowContext(ctx, `SELECT COUNT(*) FROM t`).Scan(&n)
	}
	steps := func(what string, asked, left int) {
		t.Helper()
		if err := read(ctx); err != nil {
			t.Errorf("%s: %v", what, err)
		}
		a.want(t, what, make([]bool, asked), left)
	}
	first := begin(ctx)
	a.refuse = errNo
	steps("beside one", 1, 0)
	second := begin(ctx)
	first("COMMIT")
	steps("beside the second, which came with the first", 1, 0)
	if err := read(others); err != nil {
		t.Fatal(err)
	}
	other.want(t, "somebody else's read beside it", []bool{false}, 1)
	second("ROLLBACK")
	a.want(t, "after both", []bool{false}, 1)
	if err := read(ctx); !errors.Is(err, errNo) {
		t.Errorf("a read after both: %v, want %v", err, errNo)
	}
}

// A statement that was refused only after its context began a transaction is
// let in with it.
func TestAStatementThatWaitsIsLetInWithATransaction(t *testing.T) {
	db := open(t)
	var tx *sql.Tx
	var ctx context.Context
	asked, left := 0, 0
	ctx = guard.With(t.Context(), func(context.Context, bool) (func(), error) {
		if asked++; asked == 1 {
			var err error
			if tx, err = db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true}); err != nil {
				t.Fatal(err)
			}
			return nil, errNo
		}
		return func() { left++ }, nil
	})
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM t`).Scan(new(int)); err != nil {
		t.Errorf("a read beside the transaction: %v", err)
	}
	if left != 0 {
		t.Error("left before the transaction was over")
	}
	if err := tx.Rollback(); err != nil || left != 1 {
		t.Errorf("left %d times after it, want 1: %v", left, err)
	}
}

// Of two transactions that asked at the same time, each lets work in beside it.
func TestTheEndOfOneTransactionLeavesTheOther(t *testing.T) {
	db := open(t)
	var both sync.WaitGroup
	both.Add(2)
	asked := atomic.Int32{}
	ctx := guard.With(t.Context(), func(context.Context, bool) (func(), error) {
		if asked.Add(1) > 2 {
			return nil, errNo
		}
		both.Done()
		both.Wait()
		return func() {}, nil
	})
	var txs [2]*sql.Tx
	var begun sync.WaitGroup
	for i := range txs {
		begun.Go(func() {
			var err error
			if txs[i], err = db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true}); err != nil {
				t.Error(err)
			}
		})
	}
	begun.Wait()
	for i, tx := range txs {
		if tx == nil {
			t.FailNow()
		}
		var n int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM t`).Scan(&n); err != nil {
			t.Errorf("beside %d of them: %v", len(txs)-i, err)
		}
		_ = tx.Rollback()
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
		},
		"ended by a text the driver does not know of": func(ctx context.Context, c *sql.Conn) {
			if _, err := c.ExecContext(ctx, "COMMIT -- "+strings.Repeat("a long remark ", 10)); err != nil {
				t.Fatal(err)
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

// Who has the connection to themselves may keep it after a transaction.
func TestATransactionLeavesBeforeItsConnectionGoesBack(t *testing.T) {
	db := open(t)
	for name, end := range map[string]func(*sql.Tx) error{"Commit": (*sql.Tx).Commit, "Rollback": (*sql.Tx).Rollback} {
		c, err := db.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		a := &asker{}
		tx, err := c.BeginTx(a.with(t), nil)
		if err != nil {
			t.Fatal(err)
		}
		a.want(t, name+", before", []bool{false}, 0)
		if err := end(tx); err != nil {
			t.Fatal(err)
		}
		a.want(t, name, []bool{false}, 1)
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// A connection goes back to the pool without the transaction somebody left open.
func TestATransactionNobodyEndsIsRolledBack(t *testing.T) {
	db := open(t)
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TEMP TABLE kept (n INTEGER)`); err != nil {
		t.Fatal(err)
	}
	in, out := &asker{}, &asker{refuse: errNo}
	for name, c := range map[string]struct {
		began, ended context.Context
		begin, end   string
		wantLeft     int
	}{
		"of who was let in":            {began: in.with(t), begin: "SAVEPOINT s", ended: in.with(t), end: add, wantLeft: 2},
		"whose end is refused":         {began: in.with(t), begin: "BEGIN", ended: out.with(t), end: "COMMIT", wantLeft: 1},
		"of nobody, whose end is that": {began: t.Context(), begin: "BEGIN", ended: out.with(t), end: "COMMIT"},
	} {
		t.Run(name, func(t *testing.T) {
			in.left = 0
			abandon(t, db, c.began, c.begin, c.ended, c.end)
			if in.left != c.wantLeft {
				t.Errorf("left %d times, want %d", in.left, c.wantLeft)
			}
			tx, err := db.Begin()
			if err != nil {
				t.Fatalf("the next transaction: %v", err)
			}
			_ = tx.Rollback()
			if n := count(t, db); n != 0 {
				t.Errorf("%d rows were kept", n)
			}
			if _, err := db.Exec(`SELECT n FROM kept`); err != nil {
				t.Errorf("the pool has another connection: %v", err)
			}
		})
	}
}

// abandon gives a connection back after three statements, of which the last may be refused.
func abandon(t *testing.T, db *sql.DB, began context.Context, begin string, ended context.Context, end string) {
	t.Helper()
	c, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, text := range []string{begin, add} {
		if _, err := c.ExecContext(began, text); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.ExecContext(ended, end); err != nil && !errors.Is(err, errNo) {
		t.Fatal(err)
	}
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

// fake is a driver whose connections are what it returns.
type fake func() guard.Conn

func (f fake) OpenConnector(string) (driver.Connector, error) { return f, nil }
func (f fake) Open(string) (driver.Conn, error)               { return f(), nil }
func (f fake) Driver() driver.Driver                          { return f }
func (f fake) Connect(context.Context) (driver.Conn, error)   { return f(), nil }

func openFake(t *testing.T, f fake) *sql.DB {
	t.Helper()
	c, err := guard.Driver(f).(driver.DriverContext).OpenConnector("")
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(c)
	t.Cleanup(func() { db.Close() })
	return db
}

// stuck is a connection whose transaction does not end.
type stuck struct{ guard.Conn }

func (stuck) InTransaction() bool                { return true }
func (stuck) IsValid() bool                      { return true }
func (stuck) ResetSession(context.Context) error { return nil }
func (stuck) Close() error                       { return nil }

func (stuck) ExecContext(_ context.Context, text string, _ []driver.NamedValue) (driver.Result, error) {
	if text == "ROLLBACK" {
		return nil, errNo
	}
	return driver.RowsAffected(0), nil
}

func TestATransactionThatCannotEndTakesItsConnectionAlong(t *testing.T) {
	opened, a := 0, &asker{}
	db := openFake(t, func() guard.Conn { opened++; return stuck{} })
	for range 2 {
		if _, err := db.ExecContext(a.with(t), "BEGIN"); err != nil {
			t.Fatal(err)
		}
	}
	if opened != 2 || a.left != 2 {
		t.Errorf("%d connections, left %d times; want 2 and 2", opened, a.left)
	}
}

type panicking struct{ guard.Conn }

func (panicking) InTransaction() bool { return false }

func (panicking) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	panic("the driver")
}

func TestAStatementThatPanicsLeaves(t *testing.T) {
	db, a := openFake(t, func() guard.Conn { return panicking{} }), &asker{}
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

type broken struct {
	open, connect error
	conn          driver.Conn
}

func (b broken) OpenConnector(string) (driver.Connector, error) { return b, b.open }
func (b broken) Connect(context.Context) (driver.Conn, error)   { return b.conn, b.connect }
func (b broken) Driver() driver.Driver                          { return nil }

type closing struct {
	driver.Conn
	driver.Stmt
	closed *int
}

func (c closing) Close() error { *c.closed++; return nil }

type bareStatements struct {
	guard.Conn
	stmt driver.Stmt
}

func (b bareStatements) PrepareContext(context.Context, string) (driver.Stmt, error) {
	return b.stmt, nil
}

func TestOpenRefusesADriverItCannotGuard(t *testing.T) {
	closed := 0
	const unguarded = "sqlite/guard: the driver's connections are not a guard.Conn"
	for _, tc := range []struct {
		d    broken
		want string
	}{{broken{open: errNo}, "no"}, {broken{connect: errNo}, "no"}, {broken{conn: closing{closed: &closed}}, unguarded}} {
		if c, err := guard.Driver(tc.d).Open(""); c != nil || err == nil || err.Error() != tc.want {
			t.Errorf("Open = %v, %v; want %q", c, err, tc.want)
		}
	}
	if closed != 1 {
		t.Errorf("the connection that could not be guarded was closed %d times, want once", closed)
	}
	c, err := guard.Driver(fake(func() guard.Conn { return bareStatements{stmt: closing{closed: &closed}} })).Open("")
	if err != nil {
		t.Fatal(err)
	}
	if s, err := c.(driver.Conn).Prepare("SELECT 1"); s != nil || err == nil || err.Error() != "sqlite/guard: the driver's statements take no context" || closed != 2 {
		t.Errorf("Prepare = %v, %v with %d closed; want the refusal and the statement closed", s, err, closed)
	}
}

func TestOpenAndPrepareReachTheDatabase(t *testing.T) {
	c, err := sqltest.GuardedSQLite().Open(filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Prepare("SELECT nothing FROM"); err == nil {
		t.Error("a statement SQLite cannot parse was prepared")
	}
	s, err := c.Prepare("SELECT 41 + 1")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rows, err := s.(driver.StmtQueryContext).QueryContext(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := make([]driver.Value, 1)
	if err := rows.Next(got); err != nil || got[0] != int64(42) {
		t.Errorf("row = %v, %v; want 42", got, err)
	}
}
