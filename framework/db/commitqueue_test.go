package db

import (
	"context"
	"database/sql"
	"errors"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/DonaldMurillo/gofastr/framework/internal/txqueue"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

var testOwner txqueue.Owner

func key(text string) txqueue.Key { return txqueue.Key{Owner: &testOwner, Text: text} }

func TestAddOnceDedupesAndBounds(t *testing.T) {
	q := &CommitQueue{}
	ran := 0
	for _, k := range []string{"a", "a", "b", "c"} {
		q.addOnce(key(k), 2, func() { ran++ })
	}
	q.RunAfterCommit()
	if ran != 2 {
		t.Fatalf("ran %d, want 2: one per distinct key, at most the bound", ran)
	}
}

// Released savepoints each queue their own keys; merging them into the
// outer queue dedupes against it and keeps its bound.
func TestReleasedSavepointsMergeKeyedWorkOnce(t *testing.T) {
	_, tx := savepointTx(t)
	ctx, queue := WithTxQueue(context.Background(), tx)
	ran := map[string]int{}
	for i := range 20 {
		text := []string{"SELECT 0", "SELECT 1"}[i%2]
		if err := InSavepoint(ctx, tx, func(ctx context.Context, _ *sql.Tx) error {
			q, _ := CommitQueueFromContext(ctx)
			q.addOnce(key(text), 1, func() { ran[text]++ })
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	queue.RunAfterCommit()
	if n := ran["SELECT 0"] + ran["SELECT 1"]; n != 1 {
		t.Fatalf("ran %v, want one warm-up under a bound of one", ran)
	}
}

// A rolled-back savepoint's keys never reach the outer queue.
func TestRolledBackSavepointKeysDoNotReachTheOuterQueue(t *testing.T) {
	_, tx := savepointTx(t)
	defer tx.Rollback()
	ctx, queue := WithTxQueue(context.Background(), tx)
	_ = InSavepoint(ctx, tx, func(ctx context.Context, _ *sql.Tx) error {
		q, _ := CommitQueueFromContext(ctx)
		q.addOnce(key("a"), 1, func() {})
		return errors.New("undo")
	})
	if !queue.addOnce(key("a"), 1, func() {}) {
		t.Fatal("the outer queue refused a key only a rolled-back savepoint held")
	}
}

func seam(t *testing.T, ctx context.Context) txqueue.Queue {
	t.Helper()
	q, _ := CommitQueueFromContext(ctx)
	sq, ok := txqueue.Of(q)
	if !ok {
		t.Fatal("no commit queue behind the bridge")
	}
	return sq
}

// TxSlot is one value for the whole transaction; Slot is each queue's own.
func TestTxSlotIsSharedAcrossSavepointsAndSlotIsNot(t *testing.T) {
	_, tx := savepointTx(t)
	defer tx.Rollback()
	ctx, _ := WithTxQueue(context.Background(), tx)
	mk := func() any { return new(int) }
	outerTx, outerOwn := seam(t, ctx).TxSlot(&testOwner, mk), seam(t, ctx).Slot(&testOwner, mk)
	if err := InSavepoint(ctx, tx, func(ctx context.Context, _ *sql.Tx) error {
		if seam(t, ctx).TxSlot(&testOwner, mk) != outerTx {
			t.Error("a savepoint got its own transaction slot")
		}
		if seam(t, ctx).Slot(&testOwner, mk) == outerOwn {
			t.Error("a savepoint shares its parent's own slot")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// OnRelease runs with the parent on release, never on rollback, and
// refuses an outermost queue.
func TestOnReleaseRunsOnlyWhenASavepointIsReleased(t *testing.T) {
	_, tx := savepointTx(t)
	defer tx.Rollback()
	ctx, _ := WithTxQueue(context.Background(), tx)
	if seam(t, ctx).OnRelease(func(txqueue.Queue) {}) {
		t.Fatal("an outermost queue accepted a release hook")
	}
	outer := seam(t, ctx).Slot(&testOwner, func() any { return new(int) })
	released := savepointHookRuns(t, ctx, tx, outer, nil)
	rolledBack := savepointHookRuns(t, ctx, tx, outer, errors.New("undo"))
	if released != 1 || rolledBack != 0 {
		t.Fatalf("hooks ran %d times on release and %d on rollback, want 1 and 0", released, rolledBack)
	}
}

// savepointHookRuns registers a release hook in a savepoint that ends with
// err and counts how often it ran with the parent queue.
func savepointHookRuns(t *testing.T, ctx context.Context, tx *sql.Tx, parentSlot any, err error) int {
	t.Helper()
	runs := 0
	_ = InSavepoint(ctx, tx, func(ctx context.Context, _ *sql.Tx) error {
		seam(t, ctx).OnRelease(func(parent txqueue.Queue) {
			if parent.Slot(&testOwner, nil) != parentSlot {
				t.Error("the hook did not get the parent queue")
			}
			runs++
		})
		return err
	})
	return runs
}

// Work staged on a savepoint's queue after the savepoint was released goes
// to the parent: Add and AddOnce queue there, and a release hook added late
// runs at once with the parent. The queue keeps its own Slot, so a value
// taken before the release is the one a late hook merges. A rolled-back
// savepoint's queue runs nothing staged on it later.
func TestReleasedSavepointQueueActsAsItsParent(t *testing.T) {
	_, tx := savepointTx(t)
	ctx, queue := WithTxQueue(context.Background(), tx)
	parentSlot := seam(t, ctx).Slot(&testOwner, func() any { return new(int) })
	var own any
	released := leftoverQueue(t, ctx, tx, nil, func(ctx context.Context) {
		own = seam(t, ctx).Slot(&testOwner, func() any { return new(int) })
	})
	rolledBack := leftoverQueue(t, ctx, tx, errors.New("undo"), nil)
	ran := map[string]bool{}
	released.Add(func() { ran["add"] = true })
	seam(t, released.ctx).AddOnce(key("late"), 8, func() { ran["once"] = true })
	if seam(t, released.ctx).Slot(&testOwner, nil) != own {
		t.Error("a released queue lost the slot it made before the release")
	}
	if !lateHookSeesParent(t, released.ctx, parentSlot) {
		t.Error("a release hook added after the release did not run at once with the parent")
	}
	rolledBack.Add(func() { ran["rolled back"] = true })
	if lateHookSeesParent(t, rolledBack.ctx, parentSlot) {
		t.Error("a rolled-back queue ran a release hook")
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	queue.RunAfterCommit()
	if !ran["add"] || !ran["once"] || ran["rolled back"] {
		t.Fatalf("ran %v, want the released queue's late work and not the rolled-back one's", ran)
	}
}

// lateHookSeesParent adds a release hook on ctx's queue and reports whether
// it ran before OnRelease returned, with the queue holding parentSlot.
func lateHookSeesParent(t *testing.T, ctx context.Context, parentSlot any) bool {
	t.Helper()
	sawParent := false
	seam(t, ctx).OnRelease(func(parent txqueue.Queue) {
		sawParent = parent.Slot(&testOwner, nil) == parentSlot
	})
	return sawParent
}

type leftover struct {
	*CommitQueue
	ctx context.Context
}

// leftoverQueue runs a savepoint that calls fn, when set, and ends with
// err; it returns the savepoint's queue and context for use after it ended.
func leftoverQueue(t *testing.T, ctx context.Context, tx *sql.Tx, err error, fn func(context.Context)) leftover {
	t.Helper()
	var out leftover
	_ = InSavepoint(ctx, tx, func(ctx context.Context, _ *sql.Tx) error {
		if fn != nil {
			fn(ctx)
		}
		q, _ := CommitQueueFromContext(ctx)
		out = leftover{q, ctx}
		return err
	})
	return out
}

func TestCommitQueueDrainsInAddOrder(t *testing.T) {
	var q CommitQueue
	var got []int
	for i := 0; i < 3; i++ {
		i := i
		q.Add(func() { got = append(got, i) })
	}
	if len(got) != 0 {
		t.Fatalf("queued work ran before drain: %v", got)
	}
	q.RunAfterCommit()
	if len(got) != 3 || got[0] != 0 || got[1] != 1 || got[2] != 2 {
		t.Fatalf("drain ran %v, want [0 1 2] in Add order", got)
	}
}

func TestCommitQueueSecondDrainIsANoOp(t *testing.T) {
	var q CommitQueue
	runs := 0
	q.Add(func() { runs++ })
	q.RunAfterCommit()
	q.RunAfterCommit()
	if runs != 1 {
		t.Fatalf("work ran %d times across two drains, want exactly 1", runs)
	}
}

func failingCommitCallback() { panic("callback failed") }

func TestCommitQueuePanicDoesNotDropCommittedWork(t *testing.T) {
	_, tx := savepointTx(t)
	ctx, queue := WithTxQueue(t.Context(), tx)
	var ran []string
	err := InSavepoint(ctx, tx, func(ctx context.Context, tx *sql.Tx) error {
		inner, _ := CommitQueueFromContext(ctx)
		inner.Add(failingCommitCallback)
		inner.Add(func() { ran = append(ran, "inner") })
		return insert("saved")(ctx, tx)
	})
	if err != nil {
		t.Fatal(err)
	}
	queue.Add(func() { panic("later failure") })
	queue.Add(func() { ran = append(ran, "outer") })
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	var recovered any
	var stack string
	func() {
		defer func() {
			recovered = recover()
			stack = string(debug.Stack())
		}()
		queue.RunAfterCommit()
	}()
	if recovered != "callback failed" {
		t.Fatalf("panic = %v, want the callback panic", recovered)
	}
	if !strings.Contains(stack, "failingCommitCallback") {
		t.Errorf("panic lost the failing callback's stack: %s", stack)
	}
	queue.RunAfterCommit()
	if !slices.Equal(ran, []string{"inner", "outer"}) {
		t.Fatalf("callbacks after panic = %v, want [inner outer] exactly once", ran)
	}
}

// A late Add — the owner committed and drained while another goroutine was
// still finishing a CRUD call — must not park work on a list nothing reads
// again. The commit already succeeded, so the work runs immediately.
func TestCommitQueueLateAddRunsImmediately(t *testing.T) {
	var q CommitQueue
	q.RunAfterCommit()
	ran := false
	q.Add(func() { ran = true })
	if !ran {
		t.Fatal("Add after drain neither queued-and-ran nor ran immediately — the emission is silently lost")
	}
}

// A dropped queue (rollback path: the owner never drains) must never run
// its work — that is the phantom-event guarantee.
func TestCommitQueueUndrainedNeverRuns(t *testing.T) {
	var q CommitQueue
	ran := false
	q.Add(func() { ran = true })
	if ran {
		t.Fatal("queued work ran without a drain")
	}
}

// Adds racing the drain: whichever side of the transition each Add lands
// on, its callback must run exactly once — queued-and-drained or run
// immediately, never lost, never doubled. Meaningful under -race.
func TestCommitQueueConcurrentAddsRunExactlyOnce(t *testing.T) {
	const adders = 16
	var q CommitQueue
	var runs [adders]atomic.Int32

	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < adders; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			q.Add(func() { runs[i].Add(1) })
		}(i)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		q.RunAfterCommit()
	}()
	close(start)
	wg.Wait()
	// Callbacks queued before the drain ran inside RunAfterCommit; any
	// that arrived after ran inline in their Add. Either way: exactly one
	// run each, once all goroutines have joined.
	q.RunAfterCommit() // second drain is a no-op; must not re-run anything
	for i := 0; i < adders; i++ {
		if n := runs[i].Load(); n != 1 {
			t.Fatalf("callback %d ran %d times, want exactly 1", i, n)
		}
	}
}

func TestWithoutTxMasksTxAndQueue(t *testing.T) {
	type otherKey struct{}
	base := context.WithValue(context.Background(), otherKey{}, "kept")
	ctx, _ := WithTxQueue(base, nil)

	masked := WithoutTx(ctx)
	if _, ok := TxFromContext(masked); ok {
		t.Fatal("WithoutTx left the transaction visible")
	}
	if _, ok := CommitQueueFromContext(masked); ok {
		t.Fatal("WithoutTx left the commit queue visible")
	}
	if masked.Value(otherKey{}) != "kept" {
		t.Fatal("WithoutTx dropped an unrelated context value")
	}
}

func TestWithTxQueueRoundTrip(t *testing.T) {
	tx := new(sql.Tx)
	ctx, q := WithTxQueue(context.Background(), tx)
	got, ok := CommitQueueFromContext(ctx)
	if !ok || got != q {
		t.Fatalf("CommitQueueFromContext = %v, %v; want the queue WithTxQueue attached", got, ok)
	}
	if _, ok := CommitQueueFromContext(context.Background()); ok {
		t.Fatal("bare context reported a commit queue")
	}
	if got, ok := TxFromContext(ctx); !ok || got != tx {
		t.Fatal("WithTxQueue did not also attach the tx")
	}
}

func TestWithTxDoesNotReuseQueueForAnotherTransaction(t *testing.T) {
	outer := new(sql.Tx)
	ctx, queue := WithTxQueue(context.Background(), outer)
	if inherited, ok := CommitQueueFromContext(WithTx(ctx, outer)); !ok || inherited != queue {
		t.Fatal("the same transaction lost its queue")
	}

	inner := new(sql.Tx)
	ctx = WithTx(ctx, inner)
	if got, ok := TxFromContext(ctx); !ok || got != inner {
		t.Fatal("the replacement transaction was not attached")
	}
	if _, ok := CommitQueueFromContext(ctx); ok {
		t.Fatal("the replacement transaction inherited the outer commit queue")
	}
}

func TestInSavepointAttachesExplicitTransaction(t *testing.T) {
	conn, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	mock.ExpectBegin()
	tx, err := conn.Begin()
	if err != nil {
		t.Fatal(err)
	}
	mock.ExpectExec(`^SAVEPOINT gofastr_sp_[0-9]+$`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`^RELEASE SAVEPOINT gofastr_sp_[0-9]+$`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectRollback()
	err = InSavepoint(context.Background(), tx, func(ctx context.Context, arg *sql.Tx) error {
		if got, ok := TxFromContext(ctx); !ok || got != arg {
			t.Error("the savepoint callback context does not carry its transaction")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestWithNilTxMasksAmbientTransaction(t *testing.T) {
	ctx, _ := WithTxQueue(t.Context(), new(sql.Tx))
	ctx = WithTx(ctx, nil)
	if tx, ok := TxFromContext(ctx); ok || tx != nil {
		t.Fatalf("nil transaction reported present: %v, %v", tx, ok)
	}
}

func savepointTx(t *testing.T) (*sql.DB, *sql.Tx) {
	t.Helper()
	conn := sqltest.OpenMemory(t)
	if _, err := conn.Exec("CREATE TABLE t (v TEXT)"); err != nil {
		t.Fatal(err)
	}
	tx, err := conn.Begin()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	return conn, tx
}

func rowsIn(t *testing.T, tx *sql.Tx) []string {
	t.Helper()
	rows, err := tx.Query("SELECT v FROM t ORDER BY v")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func insert(v string) func(context.Context, *sql.Tx) error {
	return func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO t VALUES (?)", v)
		return err
	}
}

func TestInSavepointUndoesOnlyItsOwnWritesOnError(t *testing.T) {
	_, tx := savepointTx(t)
	boom := errors.New("boom")
	err := InSavepoint(context.Background(), tx, func(ctx context.Context, tx *sql.Tx) error {
		if err := insert("outer")(ctx, tx); err != nil {
			return err
		}
		inner := InSavepoint(ctx, tx, func(ctx context.Context, tx *sql.Tx) error {
			if err := insert("inner")(ctx, tx); err != nil {
				t.Fatal(err)
			}
			return boom
		})
		if !errors.Is(inner, boom) {
			t.Fatalf("inner err = %v, want boom", inner)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := rowsIn(t, tx); len(got) != 1 || got[0] != "outer" {
		t.Fatalf("rows = %v, want [outer]", got)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit after a rolled-back savepoint: %v", err)
	}
}

func TestRolledBackSavepointLeavesTheStack(t *testing.T) {
	_, tx := savepointTx(t)
	_ = InSavepoint(context.Background(), tx, func(context.Context, *sql.Tx) error { return errors.New("no") })
	name := "gofastr_sp_" + strconv.FormatUint(savepointSeq.Load(), 10)
	if _, err := tx.Exec("RELEASE SAVEPOINT " + name); err == nil {
		t.Fatalf("savepoint %s is still on the transaction after its rollback", name)
	}
}

func TestInSavepointUndoesWritesOnPanic(t *testing.T) {
	_, tx := savepointTx(t)
	func() {
		defer func() { _ = recover() }()
		_ = InSavepoint(context.Background(), tx, func(ctx context.Context, tx *sql.Tx) error {
			if err := insert("x")(ctx, tx); err != nil {
				t.Fatal(err)
			}
			panic("hook fault")
		})
	}()
	if got := rowsIn(t, tx); len(got) != 0 {
		t.Fatalf("rows after a panicking savepoint = %v, want none", got)
	}
}

func TestInSavepointRollsBackDespiteACancelledContext(t *testing.T) {
	for _, failing := range []bool{true, false} {
		_, tx := savepointTx(t)
		ctx, cancel := context.WithCancel(context.Background())
		err := InSavepoint(ctx, tx, func(ctx context.Context, tx *sql.Tx) error {
			if err := insert("x")(ctx, tx); err != nil {
				t.Fatal(err)
			}
			cancel()
			if failing {
				return errors.New("fn failed")
			}
			return nil
		})
		if err == nil {
			t.Fatalf("failing=%v: want an error once ctx is cancelled", failing)
		}
		if got := rowsIn(t, tx); len(got) != 0 {
			t.Fatalf("failing=%v: rows = %v, want the savepoint's writes undone", failing, got)
		}
	}
}

func TestInSavepointStagesWorkOnTheOuterQueue(t *testing.T) {
	_, tx := savepointTx(t)
	ctx, outer := WithTxQueue(context.Background(), tx)
	var ran []string
	_ = InSavepoint(ctx, tx, func(ctx context.Context, _ *sql.Tx) error {
		q, _ := CommitQueueFromContext(ctx)
		q.Add(func() { ran = append(ran, "kept") })
		return nil
	})
	_ = InSavepoint(ctx, tx, func(ctx context.Context, _ *sql.Tx) error {
		q, _ := CommitQueueFromContext(ctx)
		q.Add(func() { ran = append(ran, "dropped") })
		return errors.New("rolled back")
	})
	if len(ran) != 0 {
		t.Fatalf("staged work ran before the outer commit: %v", ran)
	}
	outer.RunAfterCommit()
	if len(ran) != 1 || ran[0] != "kept" {
		t.Fatalf("after the outer drain ran = %v, want [kept]", ran)
	}
}
