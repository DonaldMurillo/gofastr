package queue

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

// A handler error that quotes bytes Postgres refuses in a TEXT column still
// settles its job: the worker retries it, then dead-letters it, and the
// stored error is text every backend keeps.
func TestFailureWithUnstorableErrorIsSettled(t *testing.T) {
	forBackendQueues(t, []DBQueueOption{WithWorkers(1)}, func(t *testing.T, _ *sql.DB, q *DBQueue) {
		attempts := make(chan int, 10)
		q.RegisterHandler("mail", func(_ context.Context, job Job) error {
			attempts <- job.Attempts
			return errors.New("provider answered \x00\xff")
		})
		if err := q.Enqueue(t.Context(), Job{ID: "j1", Type: "mail", MaxAttempts: 2}); err != nil {
			t.Fatal(err)
		}
		q.Start(t.Context())
		t.Cleanup(func() { _ = q.Close() })
		for want := 1; want <= 2; want++ {
			select {
			case got := <-attempts:
				if got != want {
					t.Fatalf("attempt %d ran, want %d", got, want)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("attempt %d never ran; job is %+v", want, onlyJob(t, q, ""))
			}
		}
		job := onlyJobOnceFailed(t, q)
		if job.LastError == "" || !textsafe.Storable(job.LastError) {
			t.Fatalf("last error = %q, want storable text", job.LastError)
		}
	})
}

// onlyJobOnceFailed waits for the queue's one job to be dead-lettered.
func onlyJobOnceFailed(t *testing.T, q *DBQueue) Job {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		job := onlyJob(t, q, "")
		if job.Status == "failed" {
			return job
		}
		if time.Now().After(deadline) {
			t.Fatalf("job is %q after its last attempt, want failed: %+v", job.Status, job)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
