package queue

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

func TestEnqueueTxFollowsItsTransaction(t *testing.T) {
	forBackendQueues(t, nil, func(t *testing.T, db *sql.DB, q *DBQueue) {
		ctx := context.Background()
		insert := func(end func(*sql.Tx) error) error {
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			enqueued := q.EnqueueTx(ctx, tx, Job{Type: "receipt", UniqueKey: "order-1"})
			if err := end(tx); err != nil {
				t.Fatal(err)
			}
			return enqueued
		}
		pending := func(want int64) {
			t.Helper()
			stats, err := q.Stats(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if got := int64(stats["pending"]); got != want {
				t.Fatalf("pending jobs = %d, want %d", got, want)
			}
		}
		if err := insert((*sql.Tx).Rollback); err != nil {
			t.Fatal(err)
		}
		pending(0)
		if err := insert((*sql.Tx).Commit); err != nil {
			t.Fatal(err)
		}
		pending(1)
		if err := insert((*sql.Tx).Commit); !errors.Is(err, ErrDuplicateJob) {
			t.Fatalf("second live job with one key: %v, want ErrDuplicateJob", err)
		}
		pending(1)
	})
}
