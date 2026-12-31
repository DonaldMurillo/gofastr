package sqlcount

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"reflect"
	"testing"

	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func mustExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(), query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func countTwicePrepared(t *testing.T, db *sql.DB) {
	t.Helper()
	stmt, err := db.PrepareContext(context.Background(), "SELECT count(*) FROM t")
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	defer stmt.Close()
	var n int
	for range 2 {
		if err := stmt.QueryRowContext(context.Background()).Scan(&n); err != nil || n != 1 {
			t.Fatalf("prepared count = %d, %v; want 1", n, err)
		}
	}
}

func TestOpenCountsAndRecordsEachCompile(t *testing.T) {
	db, c, err := Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	ctx := context.Background()

	mustExec(t, db, "CREATE TABLE t (id INTEGER PRIMARY KEY, name TEXT)")
	if got := c.Compiles(); got != 1 {
		t.Fatalf("Compiles after one direct exec = %d, want 1", got)
	}
	if seen := c.Seen(); seen != nil {
		t.Fatalf("Seen before Record = %v, want nil", seen)
	}

	c.Record()
	mustExec(t, db, "INSERT INTO t (id, name) VALUES (?, ?)", int64(7), "ada")
	var name string
	if err := db.QueryRowContext(ctx, "SELECT name FROM t WHERE id = ?", int64(7)).Scan(&name); err != nil || name != "ada" {
		t.Fatalf("select = %q, %v; want ada", name, err)
	}
	countTwicePrepared(t, db)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx through the counting conn: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback: %v", err)
	}

	want := []Statement{
		{SQL: "INSERT INTO t (id, name) VALUES (?, ?)", Args: []any{int64(7), "ada"}, Exec: true},
		{SQL: "SELECT name FROM t WHERE id = ?", Args: []any{int64(7)}},
		{SQL: "SELECT count(*) FROM t"},
	}
	if got := c.Seen(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Seen = %#v\nwant  %#v", got, want)
	}
	if got := c.Compiles(); got != 4 {
		t.Fatalf("Compiles = %d, want 4 (a prepared statement run twice compiles once)", got)
	}
	mustExec(t, db, "DELETE FROM t")
	if got := c.Seen(); len(got) != 3 {
		t.Fatalf("Seen after recording stopped holds %d statements, want the same 3", len(got))
	}
}

type bareDriver struct{}

func (bareDriver) Open(string) (driver.Conn, error) { return &bareConn{}, nil }

type secondOpenFails struct {
	bareDriver
	calls int
}

var errConnector = errors.New("no connector for this dsn")

func (d *secondOpenFails) OpenConnector(string) (driver.Connector, error) {
	d.calls++
	if d.calls%2 == 0 {
		return nil, errConnector
	}
	return refusingConnector{d: d}, nil
}

type bareConn struct{ prepared []string }

func (c *bareConn) Prepare(q string) (driver.Stmt, error) {
	c.prepared = append(c.prepared, q)
	return nil, errConnector
}
func (*bareConn) Close() error              { return nil }
func (*bareConn) Begin() (driver.Tx, error) { return nil, errConnector }

type refusingConnector struct{ d driver.Driver }

func (refusingConnector) Connect(context.Context) (driver.Conn, error) { return nil, errConnector }
func (k refusingConnector) Driver() driver.Driver                      { return k.d }

func init() {
	sql.Register("sqlcount-bare", bareDriver{})
	sql.Register("sqlcount-failing", &secondOpenFails{})
}

func TestOpenErrors(t *testing.T) {
	cases := []struct {
		driver string
		want   func(error) bool
	}{
		{"sqlcount-unregistered", func(err error) bool { return err != nil }},
		{"sqlcount-bare", func(err error) bool {
			return err != nil && err.Error() == "sqlcount: driver has no OpenConnector"
		}},
		{"sqlcount-failing", func(err error) bool { return errors.Is(err, errConnector) }},
	}
	for _, tc := range cases {
		db, c, err := Open(tc.driver, "dsn")
		if !tc.want(err) || db != nil || c != nil {
			t.Errorf("Open(%q) = %v, %v, %v; want only the expected error", tc.driver, db, c, err)
		}
	}
}

func TestConnectorPassesTheDriverAndConnectErrorThrough(t *testing.T) {
	k := connector{inner: refusingConnector{d: bareDriver{}}, c: &Counter{}}
	if conn, err := k.Connect(context.Background()); conn != nil || !errors.Is(err, errConnector) {
		t.Fatalf("Connect = %v, %v; want the inner connector's error", conn, err)
	}
	if _, ok := k.Driver().(bareDriver); !ok {
		t.Fatalf("Driver = %T, want the inner connector's driver", k.Driver())
	}
}

func TestCountingConnOverADriverWithNoOptionalInterfaces(t *testing.T) {
	inner := &bareConn{}
	c := &Counter{}
	w := &countingConn{Conn: inner, c: c}
	ctx := context.Background()

	if _, err := w.QueryContext(ctx, "SELECT 1", nil); !errors.Is(err, driver.ErrSkip) {
		t.Errorf("QueryContext err = %v, want driver.ErrSkip", err)
	}
	if _, err := w.ExecContext(ctx, "DELETE FROM t", nil); !errors.Is(err, driver.ErrSkip) {
		t.Errorf("ExecContext err = %v, want driver.ErrSkip", err)
	}
	if got := c.Compiles(); got != 0 {
		t.Errorf("Compiles after two skipped direct runs = %d, want 0", got)
	}
	if _, err := w.BeginTx(ctx, driver.TxOptions{}); err == nil || err.Error() != "sqlcount: driver has no BeginTx" {
		t.Errorf("BeginTx err = %v, want the no-BeginTx error", err)
	}
	if err := w.ResetSession(ctx); err != nil {
		t.Errorf("ResetSession = %v, want nil", err)
	}
	if !w.IsValid() {
		t.Error("IsValid = false, want true for a conn with no Validator")
	}
	if err := w.CheckNamedValue(&driver.NamedValue{Value: 1}); !errors.Is(err, driver.ErrSkip) {
		t.Errorf("CheckNamedValue err = %v, want driver.ErrSkip", err)
	}
	if _, err := w.Prepare("SELECT 2"); !errors.Is(err, errConnector) {
		t.Errorf("Prepare err = %v, want the inner conn's error", err)
	}
	if !reflect.DeepEqual(inner.prepared, []string{"SELECT 2"}) || c.Compiles() != 1 {
		t.Errorf("inner prepared %v with %d compiles, want [SELECT 2] and 1", inner.prepared, c.Compiles())
	}
}
