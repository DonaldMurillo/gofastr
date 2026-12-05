package queue

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

// A shutdown that lands while a handler finishes must not drop the
// outcome: the Ack ran on the worker's own context, failed once it was
// cancelled, and the finished job ran again after the lease expired
// (2026-10-27 bug bash, settlectx). The same goes for the Nack.
func TestSettleSurvivesShutdown(t *testing.T) {
	for name, outcome := range map[string]error{"ack": nil, "nack": errors.New("boom")} {
		t.Run(name, func(t *testing.T) {
			db, q := runShutdownDuringHandler(t, outcome)

			var claimed int
			row := db.QueryRow(fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE status = 'claimed'`, q.qt()))
			if err := row.Scan(&claimed); err != nil {
				t.Fatalf("count: %v", err)
			}
			if claimed != 0 {
				t.Fatalf("job left claimed after shutdown: the %s was dropped and the work will run again", name)
			}
		})
	}
}

// runShutdownDuringHandler runs one job on a one-worker queue whose
// handler cancels the worker context as it returns outcome, and waits
// until every worker has stopped.
func runShutdownDuringHandler(t *testing.T, outcome error) (*sql.DB, *DBQueue) {
	t.Helper()
	db := sqltest.OpenMemory(t)

	q, err := NewDBQueue(db, WithWorkers(1))
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ran := make(chan struct{})
	q.RegisterHandler("work", func(context.Context, Job) error {
		cancel() // shutdown arrives as the work finishes
		close(ran)
		return outcome
	})
	if err := q.Enqueue(context.Background(), Job{Type: "work", Payload: json.RawMessage(`{}`), MaxAttempts: 3}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	q.Start(ctx)
	select {
	case <-ran:
	case <-time.After(5 * time.Second):
		t.Fatal("handler never ran")
	}
	select {
	case <-q.stopped: // every worker has returned
	case <-time.After(5 * time.Second):
		t.Fatal("workers never stopped")
	}
	return db, q
}
