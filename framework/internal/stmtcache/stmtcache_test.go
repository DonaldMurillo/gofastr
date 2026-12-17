package stmtcache

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/internal/sqlcount"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

// openCountedSQLite opens a file database with conns connections and a
// table t(id, name) holding three rows.
func openCountedSQLite(t *testing.T, conns int) (*sql.DB, *sqlcount.Counter) {
	t.Helper()
	dsn := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "c.db")) + "?_pragma=journal_mode(WAL)"
	pool, counter, err := sqlcount.Open("sqlite3", dsn)
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(conns)
	t.Cleanup(func() { pool.Close() })
	for _, q := range []string{
		"CREATE TABLE t (id INTEGER PRIMARY KEY, name TEXT)",
		"INSERT INTO t (id, name) VALUES (1, 'a'), (2, 'b'), (3, 'c')",
	} {
		if _, err := pool.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return pool, counter
}

func nameOf(t *testing.T, ex db.Executor, id int) string {
	t.Helper()
	return nameIn(t, context.Background(), ex, id)
}

// nameIn is nameOf with ctx, which carries a transaction's commit queue.
func nameIn(t *testing.T, ctx context.Context, ex db.Executor, id int) string {
	t.Helper()
	var name string
	if err := ex.QueryRowContext(ctx, "SELECT name FROM t WHERE id = ?", id).Scan(&name); err != nil {
		t.Fatalf("select %d: %v", id, err)
	}
	return name
}

func TestStmtCacheReusesOneCompileAcrossArguments(t *testing.T) {
	pool, counter := openCountedSQLite(t, 1)
	c := New(pool, 8)
	defer c.Close()
	start := counter.Compiles()
	want := map[int]string{1: "a", 2: "b", 3: "c"}
	for i := range 9 {
		id := i%3 + 1
		if got := nameOf(t, c.On(pool), id); got != want[id] {
			t.Fatalf("id %d: got %q want %q", id, got, want[id])
		}
	}
	if n := counter.Compiles() - start; n != 1 {
		t.Fatalf("compiles = %d, want 1", n)
	}
	st := c.Stats()
	if st.Hits != 8 || st.Misses != 1 || st.Prepares != 1 || st.Len != 1 {
		t.Fatalf("stats = %+v", st)
	}
}

func TestStmtCacheEvictsLeastRecentlyUsedAtTheBound(t *testing.T) {
	pool, _ := openCountedSQLite(t, 1)
	c := New(pool, 2)
	defer c.Close()
	ctx := context.Background()
	run := func(q string) {
		t.Helper()
		var n int
		if err := c.On(pool).QueryRowContext(ctx, q).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	run("SELECT 1")
	run("SELECT 2")
	run("SELECT 1") // 1 is now most recent
	run("SELECT 3") // evicts 2
	if st := c.Stats(); st.Len != 2 || st.Evictions != 1 {
		t.Fatalf("stats = %+v", st)
	}
	before := c.Stats().Misses
	run("SELECT 1")
	if c.Stats().Misses != before {
		t.Fatal("SELECT 1 was evicted; want the least recently used, SELECT 2")
	}
	run("SELECT 2")
	if c.Stats().Misses != before+1 {
		t.Fatal("SELECT 2 should have been evicted")
	}
}

func TestStmtCacheEvictedStatementLeavesOpenRowsReadable(t *testing.T) {
	pool, _ := openCountedSQLite(t, 4)
	c := New(pool, 1)
	defer c.Close()
	ctx := context.Background()
	rows, err := c.On(pool).QueryContext(ctx, "SELECT id FROM t ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatal("no first row")
	}
	// A second statement evicts the first while its rows are open.
	if got := nameOf(t, c.On(pool), 2); got != "b" {
		t.Fatalf("got %q", got)
	}
	if st := c.Stats(); st.Evictions != 1 {
		t.Fatalf("stats = %+v, want one eviction", st)
	}
	var ids []int
	for {
		var id int
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
		if !rows.Next() {
			break
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows after eviction: %v", err)
	}
	if fmt.Sprint(ids) != "[1 2 3]" {
		t.Fatalf("ids = %v", ids)
	}
}

func TestStmtCacheRunsOnTheTransaction(t *testing.T) {
	pool, _ := openCountedSQLite(t, 1)
	c := New(pool, 8)
	defer c.Close()
	// A deadline turns a miss that waits on the pool into a failure, not a hang.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	nameOf(t, c.On(pool), 1) // cache the select on the pool

	tx, err := pool.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	txCtx, _ := db.WithTxQueue(ctx, tx)
	if _, err := c.On(tx).ExecContext(txCtx, "UPDATE t SET name = ? WHERE id = ?", "inside", 1); err != nil {
		t.Fatal(err)
	}
	hits := c.Stats().Hits
	if got := nameIn(t, txCtx, c.On(tx), 1); got != "inside" {
		t.Fatalf("tx read %q, want its own write", got)
	}
	if c.Stats().Hits != hits+1 {
		t.Fatal("the cached select did not run as a hit inside the transaction")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if got := nameOf(t, c.On(pool), 1); got != "a" {
		t.Fatalf("after rollback read %q, want a", got)
	}
}

// With one connection the transaction holds the only one, so a miss
// inside it must not wait on the pool; the prepare runs after commit.
func TestStmtCacheMissInTransactionOnPoolOfOne(t *testing.T) {
	pool, _ := openCountedSQLite(t, 1)
	c := New(pool, 8)
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := pool.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	txCtx, queue := db.WithTxQueue(ctx, tx)
	const upd = "UPDATE t SET name = ? WHERE id = ?"
	for range 3 {
		if _, err := c.On(tx).ExecContext(txCtx, upd, "x", 2); err != nil {
			t.Fatalf("exec in tx: %v", err)
		}
	}
	if st := c.Stats(); st.Len != 0 || st.Prepares != 0 {
		t.Fatalf("prepared inside the transaction: %+v", st)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	queue.RunAfterCommit()
	if st := c.Stats(); st.Len != 1 || st.Prepares != 1 {
		t.Fatalf("after commit stats = %+v, want the update prepared once", st)
	}
	tx2, err := pool.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx2.Rollback()
	hits := c.Stats().Hits
	if _, err := c.On(tx2).ExecContext(ctx, upd, "y", 2); err != nil {
		t.Fatal(err)
	}
	if c.Stats().Hits != hits+1 {
		t.Fatal("second transaction missed the warmed statement")
	}
}

// A warm-up queued by a transaction that rolls back, whole or to a
// savepoint, must not hold a slot: later committed transactions warm and hit.
func TestStmtCacheRolledBackWarmUpFreesItsSlot(t *testing.T) {
	undo := map[string]func(*testing.T, context.Context, *Cache, *sql.DB){
		"rollback":           warmThenRollBack,
		"savepoint rollback": warmThenRollBackSavepoint,
	}
	for name, rollBack := range undo {
		t.Run(name, func(t *testing.T) {
			pool, _ := openCountedSQLite(t, 1)
			c := New(pool, 1)
			defer c.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			rollBack(t, ctx, c, pool)
			for range 2 {
				inTx(t, ctx, pool, func(txCtx context.Context, tx *sql.Tx) { queryOnce(t, txCtx, c.On(tx)) })
			}
			if st := c.Stats(); st.Prepares != 1 || st.Hits != 1 {
				t.Fatalf("stats = %+v, want the second commit to warm and the third to hit", st)
			}
		})
	}
}

const warmSel = "SELECT name FROM t WHERE id = ?"

func queryOnce(t *testing.T, ctx context.Context, ex db.Executor) {
	t.Helper()
	rows, err := ex.QueryContext(ctx, warmSel, 1)
	if err != nil {
		t.Fatal(err)
	}
	rows.Close()
}

func warmThenRollBack(t *testing.T, ctx context.Context, c *Cache, pool *sql.DB) {
	tx, err := pool.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	txCtx, _ := db.WithTxQueue(ctx, tx)
	queryOnce(t, txCtx, c.On(tx))
	_ = tx.Rollback()
}

func warmThenRollBackSavepoint(t *testing.T, ctx context.Context, c *Cache, pool *sql.DB) {
	inTx(t, ctx, pool, func(txCtx context.Context, tx *sql.Tx) {
		_ = db.InSavepoint(txCtx, tx, func(spCtx context.Context, tx *sql.Tx) error {
			queryOnce(t, spCtx, c.On(tx))
			return errors.New("undo")
		})
	})
}

// inTx runs fn in a committed transaction and drains its queue.
func inTx(t *testing.T, ctx context.Context, pool *sql.DB, fn func(context.Context, *sql.Tx)) {
	t.Helper()
	tx, err := pool.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	txCtx, queue := db.WithTxQueue(ctx, tx)
	fn(txCtx, tx)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	queue.RunAfterCommit()
}

func TestStmtCacheResetDropsEveryStatement(t *testing.T) {
	pool, counter := openCountedSQLite(t, 1)
	c := New(pool, 8)
	defer c.Close()
	nameOf(t, c.On(pool), 1)
	c.Reset()
	if st := c.Stats(); st.Len != 0 {
		t.Fatalf("len after reset = %d", st.Len)
	}
	start := counter.Compiles()
	nameOf(t, c.On(pool), 1)
	if counter.Compiles()-start != 1 {
		t.Fatal("statement was not prepared again after Reset")
	}
}

// SQLite re-prepares a statement whose schema changed underneath it, so
// DDL run outside migrate still reads the new shape.
func TestStmtCacheSeesSchemaChangedOutsideMigrate(t *testing.T) {
	pool, _ := openCountedSQLite(t, 1)
	c := New(pool, 8)
	defer c.Close()
	ctx := context.Background()
	cols := func() []string {
		rows, err := c.On(pool).QueryContext(ctx, "SELECT * FROM t WHERE id = ?", 1)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		names, _ := rows.Columns()
		return names
	}
	if got := fmt.Sprint(cols()); got != "[id name]" {
		t.Fatalf("columns %s", got)
	}
	if _, err := pool.Exec("ALTER TABLE t ADD COLUMN extra TEXT"); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(cols()); got != "[id name extra]" {
		t.Fatalf("columns after ALTER %s", got)
	}
}

func TestStmtCacheCloseDropsStatementsAndRunsDirect(t *testing.T) {
	pool, _ := openCountedSQLite(t, 1)
	c := New(pool, 8)
	nameOf(t, c.On(pool), 1)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if got := nameOf(t, c.On(pool), 3); got != "c" {
		t.Fatalf("after close got %q", got)
	}
	if st := c.Stats(); st.Len != 0 {
		t.Fatalf("closed cache holds %d statements", st.Len)
	}
}

func TestStmtCacheNilAndForeignExecutorsPassThrough(t *testing.T) {
	pool, _ := openCountedSQLite(t, 1)
	var none *Cache
	if none.On(pool) != db.Executor(pool) {
		t.Fatal("nil cache wrapped the pool")
	}
	none.Reset()
	if err := none.Close(); err != nil || none.Stats() != (Stats{}) {
		t.Fatal("nil cache methods are not no-ops")
	}
	if New(pool, 0) != nil || New(nil, 8) != nil {
		t.Fatal("size 0 or nil pool must return a nil cache")
	}
	other, _ := openCountedSQLite(t, 1)
	c := New(pool, 8)
	defer c.Close()
	if c.On(other) != db.Executor(other) {
		t.Fatal("a cache wrapped another pool")
	}
}

// A text the driver refuses to prepare but runs directly is remembered, so
// later calls skip the prepare.
func TestStmtCacheRefusedTextThatRunsIsRemembered(t *testing.T) {
	pool, mock := newMock(t)
	c := New(pool, 8)
	defer c.Close()
	const q = "SELECT 1; SELECT 2"
	mock.ExpectPrepare(q).WillReturnError(errors.New("pq: cannot insert multiple commands into a prepared statement"))
	mock.ExpectExec(q).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(q).WillReturnResult(sqlmock.NewResult(0, 0))
	for range 2 {
		if _, err := c.On(pool).ExecContext(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	if st := c.Stats(); st.Prepares != 1 || st.Len != 1 {
		t.Fatalf("stats = %+v, want one refused prepare remembered", st)
	}
}

// A prepare that fails for a reason that can clear is not remembered: a
// busy database, or a table the app creates later.
func TestStmtCacheFailureThatCanClearIsNotRemembered(t *testing.T) {
	t.Run("busy", busyPrepareIsNotRemembered)
	t.Run("table created later", missingTableIsNotRemembered)
}

func busyPrepareIsNotRemembered(t *testing.T) {
	pool, mock := newMock(t)
	c := New(pool, 8)
	defer c.Close()
	const q = "UPDATE t SET n = 1"
	mock.ExpectPrepare(q).WillReturnError(errors.New("database is locked (5) (SQLITE_BUSY)"))
	mock.ExpectExec(q).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectPrepare(q).ExpectExec().WillReturnResult(sqlmock.NewResult(0, 1))
	for range 2 {
		if _, err := c.On(pool).ExecContext(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func missingTableIsNotRemembered(t *testing.T) {
	pool, _ := openCountedSQLite(t, 1)
	c := New(pool, 8)
	defer c.Close()
	ctx := context.Background()
	const q = "SELECT v FROM later"
	if _, err := c.On(pool).QueryContext(ctx, q); err == nil {
		t.Fatal("query on a missing table succeeded")
	}
	if _, err := pool.Exec("CREATE TABLE later (v TEXT)"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		rows, err := c.On(pool).QueryContext(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		rows.Close()
	}
	if st := c.Stats(); st.Hits != 1 || st.Len != 1 {
		t.Fatalf("stats = %+v, want the text cached once the table exists", st)
	}
}

// A handler's cache used with another pool's transaction runs the text on
// that transaction directly.
func TestStmtCacheForeignTransactionRunsDirect(t *testing.T) {
	poolA, _ := openCountedSQLite(t, 1)
	poolB, _ := openCountedSQLite(t, 1)
	if _, err := poolB.Exec("UPDATE t SET name = 'B' WHERE id = 1"); err != nil {
		t.Fatal(err)
	}
	c := New(poolA, 8)
	defer c.Close()
	nameOf(t, c.On(poolA), 1)
	tx, err := poolB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	txCtx, _ := db.WithTxQueue(context.Background(), tx)
	if got := nameIn(t, txCtx, c.On(tx), 1); got != "B" {
		t.Fatalf("got %q from the foreign transaction, want B", got)
	}
}

// A prepare queued after commit gives up after warmTimeout instead of
// holding the committed request.
func TestStmtCacheWarmUpAfterCommitIsBounded(t *testing.T) {
	defer func(d time.Duration) { warmTimeout = d }(warmTimeout)
	warmTimeout = 50 * time.Millisecond
	pool, mock := newMock(t)
	c := New(pool, 8)
	defer c.Close()
	const q = "UPDATE t SET n = 1"
	mock.ExpectBegin()
	mock.ExpectExec(q).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	mock.ExpectPrepare(q).WillDelayFor(time.Minute)
	tx, err := pool.Begin()
	if err != nil {
		t.Fatal(err)
	}
	ctx, queue := db.WithTxQueue(context.Background(), tx)
	if _, err := c.On(tx).ExecContext(ctx, q); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	queue.RunAfterCommit()
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("warm-up held the committed request for %v", d)
	}
	if st := c.Stats(); st.Len != 0 {
		t.Fatalf("stats = %+v, want the timed-out prepare uncached", st)
	}
}

func newMock(t *testing.T) (*sql.DB, sqlmock.Sqlmock) {
	t.Helper()
	pool, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	return pool, mock
}

const stalePlanMsg = "pq: cached plan must not change result type"

func TestStmtCacheStalePlanIsEvictedAndRetriedOnceOutsideATransaction(t *testing.T) {
	pool, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	c := New(pool, 8)
	defer c.Close()
	const q = "SELECT n FROM t"
	mock.ExpectPrepare(q).WillBeClosed().ExpectQuery().WillReturnError(errors.New(stalePlanMsg))
	mock.ExpectPrepare(q).ExpectQuery().WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(7))
	var n int
	if err := c.On(pool).QueryRowContext(context.Background(), q).Scan(&n); err != nil || n != 7 {
		t.Fatalf("n=%d err=%v, want 7 after one retry", n, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	if st := c.Stats(); st.Evictions != 1 || st.Prepares != 2 {
		t.Fatalf("stats = %+v", st)
	}
}

func TestStmtCacheStalePlanInATransactionIsEvictedNotRetried(t *testing.T) {
	pool, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	c := New(pool, 8)
	defer c.Close()
	const q = "UPDATE t SET n = $1"
	mock.ExpectPrepare(q).WillBeClosed().ExpectExec().WithArgs(1).WillReturnResult(sqlmock.NewResult(0, 1))
	if _, err := c.On(pool).ExecContext(context.Background(), q, 1); err != nil {
		t.Fatal(err)
	}
	mock.ExpectBegin()
	mock.ExpectExec(q).WithArgs(2).WillReturnError(errors.New(stalePlanMsg))
	mock.ExpectRollback()
	tx, err := pool.Begin()
	if err != nil {
		t.Fatal(err)
	}
	txCtx, _ := db.WithTxQueue(context.Background(), tx)
	_, err = c.On(tx).ExecContext(txCtx, q, 2)
	if err == nil || err.Error() != stalePlanMsg {
		t.Fatalf("err = %v, want the stale plan error unretried", err)
	}
	_ = tx.Rollback()
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	if st := c.Stats(); st.Len != 0 || st.Evictions != 1 {
		t.Fatalf("stats = %+v, want the statement evicted", st)
	}
}

// Run with -race: readers, eviction and Reset at once.
func TestStmtCacheConcurrentUseWithEviction(t *testing.T) {
	pool, _ := openCountedSQLite(t, 4)
	c := New(pool, 4)
	defer c.Close()
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for g := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := stressCache(c, pool, g); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if st := c.Stats(); st.Len > 4 || st.Evictions == 0 {
		t.Fatalf("stats = %+v, want at most 4 entries and some evictions", st)
	}
}

// stressCache runs twelve texts over the cache's four slots, checking each
// answer; goroutine 0 also resets the cache now and then.
func stressCache(c *Cache, pool *sql.DB, g int) error {
	ctx := context.Background()
	for i := range 200 {
		k := (g + i) % 12
		q := fmt.Sprintf("SELECT name, %d FROM t WHERE id = ?", k)
		var name string
		var got int
		if err := c.On(pool).QueryRowContext(ctx, q, k%3+1).Scan(&name, &got); err != nil {
			return err
		}
		if got != k || name != string(rune('a'+k%3)) {
			return fmt.Errorf("query %d got (%q, %d)", k, name, got)
		}
		if g == 0 && i%50 == 0 {
			c.Reset()
		}
	}
	return nil
}

// Astra round 3, finding 4: a transaction binding whose prepare failed is
// dropped, so a retry in the same transaction prepares again. A dropped
// binding still counts against the transaction's budget of the cache's
// size, and past it the text runs directly.
func TestStmtCacheFailedTransactionBindingIsRetried(t *testing.T) {
	pool, mock := newMock(t)
	c := New(pool, 2)
	defer c.Close()
	const q = "SELECT 1"
	one := func() *sqlmock.Rows { return sqlmock.NewRows([]string{"n"}).AddRow(1) }
	mock.ExpectBegin()
	tx, err := pool.Begin() // holds a connection, so the warm-up prepares on another
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	mock.ExpectPrepare(q).ExpectQuery().WillReturnRows(one())
	var n int
	if err := c.On(pool).QueryRowContext(context.Background(), q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	ctx, _ := db.WithTxQueue(context.Background(), tx)
	mock.ExpectPrepare(q).WillReturnError(errors.New("database is locked"))
	if err := c.On(tx).QueryRowContext(ctx, q).Scan(&n); err == nil {
		t.Fatal("a failed bind returned no error")
	}
	mock.ExpectPrepare(q).ExpectQuery().WillReturnRows(one())
	if err := c.On(tx).QueryRowContext(ctx, q).Scan(&n); err != nil {
		t.Fatalf("the retry after a failed bind: %v", err)
	}
	mock.ExpectQuery(q).WillReturnError(errors.New("boom"))
	mock.ExpectQuery(q).WillReturnRows(one()) // direct: two bindings made, the budget is spent
	for range 2 {
		_ = c.On(tx).QueryRowContext(ctx, q).Scan(&n)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	if n := boundStatements(tx); n != 1 {
		t.Fatalf("the transaction holds %d bound statements, want the one good binding", n)
	}
}

// A transaction reuses one bound statement per cached statement, however
// often it runs it, and once it holds the cache's size it runs further hits
// directly; database/sql keeps every bound statement until the transaction
// ends. A second connection churns the cache meanwhile, so each pass meets
// a freshly prepared statement.
func TestStmtCacheTransactionBindsAtMostTheCacheSize(t *testing.T) {
	pool, _ := openCountedSQLite(t, 2)
	c := New(pool, 2)
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	texts := []string{"SELECT name FROM t WHERE id = ?", "SELECT id FROM t WHERE id = ?", "SELECT name || '' FROM t WHERE id = ?"}
	tx, err := pool.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	txCtx, _ := db.WithTxQueue(ctx, tx)
	for i := range 1000 {
		q := texts[i%len(texts)]
		warm(t, c, pool, q) // the pool's other connection; size 2 evicts as it cycles
		var v any
		if err := c.On(tx).QueryRowContext(txCtx, q, 1).Scan(&v); err != nil {
			t.Fatal(err)
		}
	}
	if n := boundStatements(tx); n > 2 {
		t.Fatalf("the transaction holds %d bound statements after 1000 calls, want at most the cache's size of 2", n)
	}
	if c.Stats().Hits < 1000 {
		t.Fatalf("stats = %+v, want every call in the transaction to hit", c.Stats())
	}
}

func warm(t *testing.T, c *Cache, pool *sql.DB, q string) {
	t.Helper()
	var v any
	if err := c.On(pool).QueryRowContext(context.Background(), q, 1).Scan(&v); err != nil {
		t.Fatal(err)
	}
}

// boundStatements counts the statements database/sql keeps for tx until it
// ends.
func boundStatements(tx *sql.Tx) int {
	v := reflect.ValueOf(tx).Elem().FieldByName("stmts").FieldByName("v")
	if !v.IsValid() {
		panic("database/sql.Tx has no stmts.v; update boundStatements for this Go version")
	}
	return v.Len()
}

// One warm text run a thousand times in one transaction binds once and
// compiles nothing more.
func TestStmtCacheTransactionReusesItsBoundStatement(t *testing.T) {
	pool, counter := openCountedSQLite(t, 1)
	c := New(pool, 8)
	defer c.Close()
	const q = "SELECT name FROM t WHERE id = ?"
	warm(t, c, pool, q)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := pool.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	txCtx, _ := db.WithTxQueue(ctx, tx)
	start := counter.Compiles()
	for range 1000 {
		if got := nameIn(t, txCtx, c.On(tx), 2); got != "b" {
			t.Fatalf("got %q", got)
		}
	}
	if n, compiles := boundStatements(tx), counter.Compiles()-start; n != 1 || compiles != 0 {
		t.Fatalf("%d bound statements and %d compiles after 1000 calls, want 1 and 0", n, compiles)
	}
}
