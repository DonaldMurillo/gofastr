package stdlib

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// The tests of this file run against both drivers: here against modernc's,
// and in TestDriverInWebAssembly against the one an app compiled to
// WebAssembly has.

func openFile(t *testing.T, params string) *sql.DB {
	t.Helper()
	return openAt(t, filepath.Join(t.TempDir(), "app.db")+params)
}

func openAt(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	return db
}

func mustExec(t *testing.T, db *sql.DB, query string, args ...any) sql.Result {
	t.Helper()
	r, err := db.Exec(query, args...)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return r
}

func TestDriverRoundTripsEveryType(t *testing.T) {
	db := openFile(t, "")
	when := time.Date(2026, 12, 22, 9, 30, 1, 500, time.FixedZone("", 3600))
	for _, c := range []struct{ in, want any }{
		{nil, nil},
		{int64(-1 << 63), int64(-1 << 63)},
		{int64(1<<63 - 1), int64(1<<63 - 1)},
		{1.5e300, 1.5e300},
		{true, int64(1)},
		{"", ""},
		{"snow ☃ \x00 after", "snow ☃ \x00 after"},
		{[]byte{0, 255, 1}, []byte{0, 255, 1}},
		{[]byte(nil), nil},
		{strings.Repeat("x", 1<<20), strings.Repeat("x", 1<<20)},
	} {
		var got any
		if err := db.QueryRow("SELECT ?", c.in).Scan(&got); err != nil {
			t.Fatalf("%.40v: %v", c.in, err)
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("SELECT %.40v = %.40v (%T), want %.40v", c.in, got, got, c.want)
		}
	}
	mustExec(t, db, "CREATE TABLE t (at DATETIME, note TEXT)")
	mustExec(t, db, "INSERT INTO t VALUES (?, ?)", when, when)
	var at time.Time
	var note any
	if err := db.QueryRow("SELECT at, note FROM t").Scan(&at, &note); err != nil {
		t.Fatal(err)
	}
	if !at.Equal(when) || note != "2026-12-22 09:30:01.0000005+01:00" {
		t.Errorf("a time came back as %v and %v", at, note)
	}
}

func TestDriverBindsArgumentsByPlaceAndName(t *testing.T) {
	db := openFile(t, "")
	for _, c := range []struct {
		query string
		args  []any
		want  string
	}{
		{"SELECT ? || ?", []any{"a", "b"}, "ab"},
		{"SELECT ?2 || ?1", []any{"a", "b"}, "ba"},
		{"SELECT $2 || $1 || $2", []any{"a", "b"}, "bab"},
		{"SELECT :x || @y", []any{sql.Named("y", "2"), sql.Named("x", "1")}, "12"},
	} {
		var got string
		if err := db.QueryRow(c.query, c.args...).Scan(&got); err != nil || got != c.want {
			t.Errorf("%s = %q, %v, want %q", c.query, got, err, c.want)
		}
	}
	if _, err := db.Exec("SELECT ?, ?", 1); err == nil {
		t.Error("a query with an argument missing ran")
	}
}

func TestDriverRunsScripts(t *testing.T) {
	db := openFile(t, "")
	mustExec(t, db, "CREATE TABLE t (n INTEGER PRIMARY KEY, s TEXT); -- a comment; with a semicolon\nINSERT INTO t (s) VALUES ('a;b'), ('c');\n/* done */")
	r := mustExec(t, db, "UPDATE t SET s = s || '!'")
	if n, _ := r.RowsAffected(); n != 2 {
		t.Errorf("RowsAffected = %d, want 2", n)
	}
	r = mustExec(t, db, "INSERT INTO t (s) VALUES ('d')")
	if id, _ := r.LastInsertId(); id != 3 {
		t.Errorf("LastInsertId = %d, want 3", id)
	}
	var s string
	if err := db.QueryRow("DELETE FROM t WHERE n = 1 RETURNING s").Scan(&s); err != nil || s != "a;b!" {
		t.Errorf("RETURNING gave %q, %v", s, err)
	}
	var n int
	if err := db.QueryRow("SELECT count(*) FROM t").Scan(&n); err != nil || n != 2 {
		t.Errorf("%d rows left, %v, want 2", n, err)
	}
}

func TestDriverReadsManyRows(t *testing.T) {
	db := openFile(t, "")
	mustExec(t, db, "CREATE TABLE t (n INTEGER, s TEXT)")
	mustExec(t, db, "WITH RECURSIVE c(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM c WHERE n < 5000) INSERT INTO t SELECT n, printf('%0200d', n) FROM c")
	rows, err := db.Query("SELECT n, s FROM t ORDER BY n")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	want := 0
	for rows.Next() {
		want++
		var n int
		var s string
		if err := rows.Scan(&n, &s); err != nil {
			t.Fatal(err)
		}
		if n != want || s != fmt.Sprintf("%0200d", want) {
			t.Fatalf("row %d is %d, %s", want, n, s)
		}
	}
	if err := rows.Err(); err != nil || want != 5000 {
		t.Fatalf("read %d rows, %v", want, err)
	}
}

func TestDriverErrorsNameTheProblem(t *testing.T) {
	db := openFile(t, "")
	mustExec(t, db, "CREATE TABLE t (n INTEGER PRIMARY KEY, s TEXT UNIQUE NOT NULL)")
	mustExec(t, db, "INSERT INTO t VALUES (1, 'a')")
	for query, want := range map[string]string{
		"INSERT INTO t VALUES (2, 'a')":  "UNIQUE constraint failed: t.s",
		"INSERT INTO t VALUES (2, NULL)": "NOT NULL constraint failed: t.s",
		"SELECT * FROM missing":          "no such table: missing",
		"SELEC 1":                        `near "SELEC": syntax error`,
	} {
		_, err := db.Exec(query)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want it to say %s", query, err, want)
		}
		var coded interface{ Code() int }
		if !errors.As(err, &coded) || coded.Code() == 0 {
			t.Errorf("%s: %T has no SQLite code", query, err)
		}
	}
}

func TestDriverTransactions(t *testing.T) {
	db := openFile(t, "?_pragma=journal_mode(WAL)")
	mustExec(t, db, "CREATE TABLE t (n INTEGER)")
	count := func(q interface {
		QueryRow(string, ...any) *sql.Row
	}) (n int) {
		t.Helper()
		if err := q.QueryRow("SELECT count(*) FROM t").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("INSERT INTO t VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	if in, out := count(tx), count(db); in != 1 || out != 0 {
		t.Errorf("before the commit the transaction sees %d rows and another connection %d, want 1 and 0", in, out)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if tx, err = db.Begin(); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("DELETE FROM t"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if n := count(db); n != 1 {
		t.Errorf("%d rows after a commit and a rollback, want 1", n)
	}
}

func TestDriverWritersWaitForEachOther(t *testing.T) {
	db := openFile(t, "?_pragma=journal_mode(WAL)")
	mustExec(t, db, "CREATE TABLE t (n INTEGER)")
	mustExec(t, db, "INSERT INTO t VALUES (0)")
	const writers, each = 6, 20
	var wg sync.WaitGroup
	for range writers {
		wg.Go(func() {
			for range each {
				if err := addOne(db); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
	var n int
	if err := db.QueryRow("SELECT n FROM t").Scan(&n); err != nil || n != writers*each {
		t.Errorf("the counter is %d, %v, want %d", n, err, writers*each)
	}
}

// addOne reads the counter of t and writes the next number in one transaction.
func addOne(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var n int
	if err := tx.QueryRow("SELECT n FROM t").Scan(&n); err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE t SET n = ?", n+1); err != nil {
		return err
	}
	return tx.Commit()
}

func TestDriverRefusesALockedWriteAfterTheTimeout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.db")
	holder, waiter := openAt(t, path), openAt(t, path+"?_pragma=busy_timeout(50)")
	mustExec(t, holder, "CREATE TABLE t (n INTEGER)")
	tx, err := holder.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	start := time.Now()
	_, err = waiter.Exec("INSERT INTO t VALUES (1)")
	if err == nil || !strings.Contains(err.Error(), "database is locked") {
		t.Fatalf("a write beside a held lock: %v", err)
	}
	if waited := time.Since(start); waited < 40*time.Millisecond || waited > 3*time.Second {
		t.Errorf("it waited %v, want about 50ms", waited)
	}
}

// TestDriverWaitsForALockWithoutStoppingTheApp has a goroutine give the lock
// back, which it can only do if the one that waits lets it run.
func TestDriverWaitsForALockWithoutStoppingTheApp(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.db")
	holder, waiter := openAt(t, path), openAt(t, path+"?_pragma=busy_timeout(5000)")
	mustExec(t, holder, "CREATE TABLE t (n INTEGER)")
	mustExec(t, waiter, "PRAGMA busy_timeout = 6000")
	tx, err := holder.Begin()
	if err != nil {
		t.Fatal(err)
	}
	released := make(chan error, 1)
	go func() {
		time.Sleep(100 * time.Millisecond)
		released <- tx.Rollback()
	}()
	start := time.Now()
	mustExec(t, waiter, "INSERT INTO t VALUES (1)")
	if waited := time.Since(start); waited > 3*time.Second {
		t.Errorf("it waited %v for a lock held for 100ms", waited)
	}
	if err := <-released; err != nil {
		t.Error(err)
	}
}

func TestDriverRefusesAtOnceWhereWaitingCannotHelp(t *testing.T) {
	db := openFile(t, "?_txlock=deferred&_pragma=busy_timeout(5000)")
	mustExec(t, db, "CREATE TABLE t (n INTEGER)")
	reader, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Rollback() }()
	var n int
	if err := reader.QueryRow("SELECT count(*) FROM t").Scan(&n); err != nil {
		t.Fatal(err)
	}
	writer, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback() }()
	if _, err := writer.Exec("INSERT INTO t VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err = reader.Exec("INSERT INTO t VALUES (2)")
	if err == nil || !strings.Contains(err.Error(), "database is locked") || time.Since(start) > 3*time.Second {
		t.Errorf("a reader that writes beside a writer gave %v after %v", err, time.Since(start))
	}
}

func TestDriverStopsForACancelledContext(t *testing.T) {
	db := openFile(t, "")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	rows, err := db.QueryContext(ctx, "WITH RECURSIVE c(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM c) SELECT n FROM c")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	read := 0
	for rows.Next() {
		if read++; read == 10 {
			cancel()
		}
	}
	if !errors.Is(rows.Err(), context.Canceled) {
		t.Errorf("an endless query ended after %d rows with %v", read, rows.Err())
	}
	mustExec(t, db, "SELECT 1")
}

func TestDriverReportsAFailureAfterTheFirstRow(t *testing.T) {
	db := openFile(t, "")
	mustExec(t, db, "CREATE TABLE parent (id INTEGER PRIMARY KEY)")
	mustExec(t, db, "CREATE TABLE child (parent INTEGER REFERENCES parent(id) DEFERRABLE INITIALLY DEFERRED)")
	for _, rows := range []int{1, 5000} {
		var n int
		err := db.QueryRow("WITH RECURSIVE c(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM c WHERE n < ?) INSERT INTO child SELECT n FROM c RETURNING parent", rows).Scan(&n)
		if err == nil || !strings.Contains(err.Error(), "FOREIGN KEY constraint failed") {
			t.Errorf("%d rows whose commit fails gave %d, %v", rows, n, err)
		}
	}
	var n int
	if err := db.QueryRow("SELECT CASE n WHEN 1 THEN 1 ELSE abs(-9223372036854775807 - 1) END FROM (SELECT 1 AS n UNION ALL SELECT 2)").Scan(&n); err != nil || n != 1 {
		t.Errorf("a failure in a row nobody read gave %d, %v", n, err)
	}
	if err := db.QueryRow("SELECT count(*) FROM child").Scan(&n); err != nil || n != 0 {
		t.Errorf("%d rows were kept, %v", n, err)
	}
}

func TestDriverKeepsWhatItCommitted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kept.db")
	for _, params := range []string{"?_pragma=journal_mode(WAL)", "?_pragma=journal_mode(DELETE)"} {
		db, err := sql.Open("sqlite3", path+params)
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, db, "CREATE TABLE IF NOT EXISTS t (n INTEGER)")
		mustExec(t, db, "INSERT INTO t VALUES (1)")
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	var ok string
	if err := openAt(t, path).QueryRow("SELECT count(*), (SELECT * FROM pragma_integrity_check) FROM t").Scan(&n, &ok); err != nil || n != 2 || ok != "ok" {
		t.Errorf("reopened: %d rows, integrity %q, %v", n, ok, err)
	}
}

func TestDriverSharesANamedMemoryDatabase(t *testing.T) {
	dsn := "file:shared_by_two?mode=memory&cache=shared"
	one, other := openAt(t, dsn), openAt(t, dsn)
	mustExec(t, one, "CREATE TABLE t (n INTEGER)")
	mustExec(t, one, "INSERT INTO t VALUES (7)")
	var n int
	if err := other.QueryRow("SELECT n FROM t").Scan(&n); err != nil || n != 7 {
		t.Errorf("the second handle read %d, %v", n, err)
	}
}

// TestDriverReadsTheDSNInOneOrder has settings that contradict or depend on
// each other, and values that are not one of a parameter's.
func TestDriverReadsTheDSNInOneOrder(t *testing.T) {
	for _, c := range []struct{ params, pragma, want string }{
		{"_foreign_keys=on&_pragma=foreign_keys(0)", "foreign_keys", "1"},
		{"_pragma=journal_mode(WAL)&_pragma=auto_vacuum(FULL)", "auto_vacuum", "1"},
		{"_pragma=auto_vacuum(FULL)&_auto_vacuum=Incremental&_journal=Wal", "auto_vacuum", "1"},
		{"_journal_mode=wal&_journal=", "journal_mode", "delete"},
		{"_synchronous=off&_sync=extra", "synchronous", "3"},
		{"_query_only=YES&_auto_vacuum=2", "query_only", "1"},
	} {
		db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "a.db")+"?"+c.params)
		if err != nil {
			t.Fatal(err)
		}
		var got string
		if err := db.QueryRow("PRAGMA " + c.pragma).Scan(&got); err != nil || got != c.want {
			t.Errorf("%s: %s is %q, %v, want %s", c.params, c.pragma, got, err, c.want)
		}
		_ = db.Close()
	}
	for _, params := range []string{"_foreign_keys=tru", "_vacuum=3", "_journal=wa", "_sync=5", "_query_only=2", "_busy_timeout=soon"} {
		path := filepath.Join(t.TempDir(), "a.db")
		db, err := sql.Open("sqlite3", path+"?_auto_vacuum=1&_pragma=user_version(1)&"+params)
		if err == nil {
			err = db.Ping()
			_ = db.Close()
		}
		if err == nil {
			t.Errorf("%s was accepted", params)
		}
		if info, err := os.Stat(path); err == nil && info.Size() > 0 {
			t.Errorf("%s: the refused connection wrote the database", params)
		}
	}
}

func TestDriverHasTheFeaturesTheFrameworkUses(t *testing.T) {
	db := openFile(t, "")
	mustExec(t, db, "CREATE VIRTUAL TABLE docs USING fts5(body)")
	mustExec(t, db, "INSERT INTO docs VALUES ('a quick fox'), ('a slow dog')")
	mustExec(t, db, `CREATE TABLE kinds (kind TEXT CHECK (kind IN ("a", "b")))`)
	mustExec(t, db, `INSERT INTO kinds VALUES ("b")`)
	for query, want := range map[string]string{
		"SELECT body FROM docs WHERE docs MATCH 'quick'":                "a quick fox",
		`SELECT json_extract('{"a":{"b":"c"}}', '$.a.b')`:               "c",
		"SELECT CAST(sum(n) OVER () AS TEXT) FROM (SELECT 1 n) LIMIT 1": "1",
		"SELECT strftime('%Y', '2026-12-22')":                           "2026",
		"SELECT name FROM pragma_table_info('docs')":                    "body",
		`SELECT "no column" FROM kinds WHERE kind = "b"`:                "no column",
	} {
		var got string
		if err := db.QueryRow(query).Scan(&got); err != nil || got != want {
			t.Errorf("%s = %q, %v, want %q", query, got, err, want)
		}
	}
}
