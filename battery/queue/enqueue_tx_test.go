package queue

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

func TestEnqueueTxFollowsItsTransaction(t *testing.T) {
	forBackendQueues(t, nil, func(t *testing.T, db *sql.DB, q *DBQueue) {
		wantEnqueueTx(t, db, q, (*sql.Tx).Rollback, nil, 0)
		wantEnqueueTx(t, db, q, (*sql.Tx).Commit, nil, 1)
		wantEnqueueTx(t, db, q, (*sql.Tx).Commit, ErrDuplicateJob, 1)
	})
}

// wantEnqueueTx enqueues one keyed job in a transaction, ends it, and checks the answer and the
// jobs left pending.
func wantEnqueueTx(t *testing.T, db *sql.DB, q *DBQueue, end func(*sql.Tx) error, want error, pending int64) {
	t.Helper()
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	enqueued := q.EnqueueTx(ctx, tx, Job{Type: "receipt", UniqueKey: "order-1"})
	if err := end(tx); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(enqueued, want) {
		t.Fatalf("EnqueueTx = %v, want %v", enqueued, want)
	}
	stats, err := q.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := int64(stats["pending"]); got != pending {
		t.Fatalf("pending jobs = %d, want %d", got, pending)
	}
}
