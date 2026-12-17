package db

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/internal/txqueue"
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
