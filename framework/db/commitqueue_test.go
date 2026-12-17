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
// to the parent: Add, AddOnce, OnRelease and Slot all act as the parent
// would. A rolled-back savepoint's queue runs nothing staged on it later.
func TestReleasedSavepointQueueActsAsItsParent(t *testing.T) {
	_, tx := savepointTx(t)
	ctx, queue := WithTxQueue(context.Background(), tx)
	parentSlot := seam(t, ctx).Slot(&testOwner, func() any { return new(int) })
	released := leftoverQueue(t, ctx, tx, nil)
	rolledBack := leftoverQueue(t, ctx, tx, errors.New("undo"))
	ran := map[string]bool{}
	released.Add(func() { ran["add"] = true })
	seam(t, released.ctx).AddOnce(key("late"), 8, func() { ran["once"] = true })
	if seam(t, released.ctx).OnRelease(func(txqueue.Queue) {}) {
		t.Error("a queue released into the outermost one accepted a release hook")
	}
	if seam(t, released.ctx).Slot(&testOwner, nil) != parentSlot {
		t.Error("a released queue kept its own slot")
	}
	rolledBack.Add(func() { ran["rolled back"] = true })
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	queue.RunAfterCommit()
	if !ran["add"] || !ran["once"] || ran["rolled back"] {
		t.Fatalf("ran %v, want the released queue's late work and not the rolled-back one's", ran)
	}
}

type leftover struct {
	*CommitQueue
	ctx context.Context
}

// leftoverQueue runs a savepoint that ends with err and returns its queue
// and context for use after it has ended.
func leftoverQueue(t *testing.T, ctx context.Context, tx *sql.Tx, err error) leftover {
	t.Helper()
	var out leftover
	_ = InSavepoint(ctx, tx, func(ctx context.Context, _ *sql.Tx) error {
		q, _ := CommitQueueFromContext(ctx)
		out = leftover{q, ctx}
		return err
	})
	return out
}
