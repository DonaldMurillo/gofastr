package stdlib

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall/js"
	"testing"

	"github.com/DonaldMurillo/gofastr/sqlite/guard"
)

func execOnly(db *sql.DB, query string) error {
	_, err := db.Exec(query)
	return err
}

func readAll(db *sql.DB, query string) error {
	_, err := numbers(db, query)
	return err
}

func readOne(db *sql.DB, query string) error {
	var n int
	return db.QueryRow(query).Scan(&n)
}

func execInTx(db *sql.DB, query string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(query); err != nil {
		return err
	}
	return tx.Commit()
}

func numbers(db *sql.DB, query string) (got []int, err error) {
	rows, err := db.Query(query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var n int
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		got = append(got, n)
	}
	return got, rows.Err()
}

func TestDriverAsksTheGuard(t *testing.T) {
	db := openFile(t, "")
	mustExec(t, db, "CREATE TABLE t (n INTEGER)")
	refusal := errors.New("no")
	ctx := guard.With(t.Context(), func(context.Context, bool) (func(), error) { return nil, refusal })
	left := 0
	first := guard.With(t.Context(), func(context.Context, bool) (func(), error) { return func() { left++ }, nil })
	c, err := db.Conn(first)
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"SAVEPOINT s", "SELECT n FROM t"} {
		if _, err := c.ExecContext(first, text); err != nil || left != 0 {
			t.Errorf("%s: %v, and %d left while the transaction is open", text, err, left)
		}
	}
	if err := c.Close(); err != nil || left != 1 {
		t.Errorf("a connection given back with its transaction open: %v, and %d left", err, left)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO t VALUES (1)"); !errors.Is(err, refusal) {
		t.Errorf("a refused statement: %v", err)
	}
	if got, err := numbers(db, "SELECT COUNT(*) FROM t"); err != nil || !slices.Equal(got, []int{0}) {
		t.Errorf("rows after it: %v, %v", got, err)
	}
}

// TestDriverReturnsOnceItsChangeIsStored asks the disk after each call whether
// something is still unsaved. OR FAIL keeps the rows before the one it fails on.
func TestDriverReturnsOnceItsChangeIsStored(t *testing.T) {
	unsaved := js.Global().Get("gofastrTestUnsaved")
	if unsaved.Type() != js.TypeFunction {
		t.Skip("SQLite's files are real ones here")
	}
	db := openFile(t, "")
	for _, c := range []struct {
		query string
		run   func(*sql.DB, string) error
		fails bool
	}{
		{"CREATE TABLE t (n INTEGER UNIQUE)", execOnly, false},
		{"INSERT INTO t VALUES (1)", execInTx, false},
		{"INSERT INTO t VALUES (2) RETURNING n", readAll, false},
		{"WITH RECURSIVE c(n) AS (SELECT 3 UNION ALL SELECT n + 1 FROM c WHERE n < 5000) INSERT INTO t SELECT n FROM c RETURNING n", readOne, false},
		{"DELETE FROM t WHERE n > 4", execOnly, false},
		{"INSERT OR FAIL INTO t VALUES (5), (5)", execOnly, true},
		{"INSERT OR FAIL INTO t VALUES (6), (6) RETURNING n", readAll, true},
		{"UPDATE OR FAIL t SET n = 7", execOnly, true},
	} {
		if err := c.run(db, c.query); (err != nil) != c.fails {
			t.Errorf("%s: %v", c.query, err)
		}
		if unsaved.Invoke().Bool() {
			t.Errorf("%s returned before what it wrote was stored", c.query)
		}
	}
	if got, err := numbers(db, "SELECT n FROM t ORDER BY n"); err != nil || !slices.Equal(got, []int{2, 3, 4, 5, 6, 7}) {
		t.Errorf("the table holds %v, %v", got, err)
	}

	logged, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "log.db")+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, logged, "CREATE TABLE t (n INTEGER)")
	if err := logged.Close(); err != nil || unsaved.Invoke().Bool() {
		t.Errorf("Close returned before the log it moved into the database was stored, %v", err)
	}
}

// TestDriverKnowsTheHostsTimeZone needs the TZ TestDriverInWebAssembly sets.
func TestDriverKnowsTheHostsTimeZone(t *testing.T) {
	if os.Getenv("TZ") != "America/New_York" {
		t.Skip("TZ is not America/New_York")
	}
	db := openFile(t, "")
	for utc, want := range map[string]string{
		"2024-01-01 02:00": "2023-12-31 21:00 365",
		"2024-07-01 12:00": "2024-07-01 08:00 183",
		"2024-12-31 12:00": "2024-12-31 07:00 366",
		"0050-03-01 12:00": "0050-03-01 07:00 060",
	} {
		var got string
		if err := db.QueryRow("SELECT strftime('%Y-%m-%d %H:%M %j', ?, 'localtime')", utc).Scan(&got); err != nil || got != want {
			t.Errorf("%s is %q, %v, want %q", utc, got, err, want)
		}
	}
}

// TestDriverRunsAStatementAgainWhileItsRowsAreRead covers what modernc refuses
// with an error.
func TestDriverRunsAStatementAgainWhileItsRowsAreRead(t *testing.T) {
	db := openFile(t, "")
	mustExec(t, db, "CREATE TABLE t (n INTEGER)")
	mustExec(t, db, "WITH RECURSIVE c(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM c WHERE n < 1000) INSERT INTO t SELECT n FROM c")
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	st, err := conn.PrepareContext(t.Context(), "SELECT n FROM t WHERE n >= ?")
	if err != nil {
		t.Fatal(err)
	}
	outer, err := st.Query(1)
	if err != nil {
		t.Fatal(err)
	}
	defer outer.Close()
	read := 0
	for outer.Next() {
		if read++; read != 10 {
			continue
		}
		var n int
		if err := st.QueryRow(900).Scan(&n); err != nil || n != 900 {
			t.Errorf("the second run gave %d, %v", n, err)
		}
	}
	if outer.Err() != nil || read != 1000 {
		t.Errorf("the first run gave %d rows, %v", read, outer.Err())
	}
}
