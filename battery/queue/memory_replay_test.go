package queue

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

// driveToFailure enqueues a job with MaxAttempts=1, dequeues it (so it is
// tracked in the in-flight set), then Nacks it, exhausting its single attempt
// and pushing it into the terminal dead-letter store. Returns the job ID.
func driveToFailure(t *testing.T, q Queue) string {
	t.Helper()
	ctx := context.Background()
	if err := q.Enqueue(ctx, Job{Type: "x", Payload: json.RawMessage(`{}`), MaxAttempts: 1}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	job, err := q.Dequeue(ctx)
	if err != nil {
		t.Fatalf("dequeue: %v", err)
	}
	if err := q.Nack(ctx, job); err != nil { // attempts -> 1 >= max -> terminal
		t.Fatalf("nack: %v", err)
	}
	return job.ID
}

func TestMemoryReplayWhileFirstReplayIsReturning(t *testing.T) {
	q := NewMemoryQueue(0)
	defer q.Close()
	ctx := t.Context()
	id := driveToFailure(t, q)
	q.replayEnqueued = func() {
		q.replayEnqueued = nil
		if ok, err := q.ReplayJob(ctx, id); ok || err != nil {
			t.Errorf("overlapping replay = %v, %v, want false, nil", ok, err)
		}
	}
	if ok, err := q.ReplayJob(ctx, id); !ok || err != nil {
		t.Fatalf("first replay = %v, %v, want true, nil", ok, err)
	}
	if q.replayEnqueued != nil {
		t.Fatal("overlapping replay never ran")
	}
	if n, err := q.pendingDepth(ctx); n != 1 || err != nil {
		t.Fatalf("pending jobs after replay = %d, %v, want one", n, err)
	}
}

func TestMemoryCancelledReplayCanBeRetried(t *testing.T) {
	q := NewMemoryQueue(0)
	defer q.Close()
	id := driveToFailure(t, q)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if ok, err := q.ReplayJob(ctx, id); ok || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled replay = %v, %v", ok, err)
	}
	if ok, err := q.ReplayJob(t.Context(), id); !ok || err != nil {
		t.Fatalf("replay after cancellation = %v, %v", ok, err)
	}
}

// TestMemoryQueue_DeadJobRetained pins the fix: a job that exhausts its
// attempts must be retained as 'failed' (inspectable) rather than silently
// dropped.
func TestMemoryQueue_DeadJobRetained(t *testing.T) {
	q := NewMemoryQueue(1)
	defer q.Close()
	ctx := context.Background()

	id := driveToFailure(t, q)

	failed, err := q.ListJobs(ctx, "failed", 10, 0)
	if err != nil {
		t.Fatalf("listjobs: %v", err)
	}
	if len(failed) != 1 || failed[0].ID != id {
		t.Fatalf("expected dead job %s retained, got %+v", id, failed)
	}

	stats, err := q.Stats(ctx)
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if stats["failed"] != 1 {
		t.Fatalf("expected failed count 1, got %d (%+v)", stats["failed"], stats)
	}
}

// TestMemoryQueue_ReplayRequeues confirms a retained failed job can be replayed
// back onto the pending set and dequeued again with attempts reset.
func TestMemoryQueue_ReplayRequeues(t *testing.T) {
	q := NewMemoryQueue(1)
	defer q.Close()
	ctx := context.Background()

	id := driveToFailure(t, q)

	if err := q.Replay(ctx, id); err != nil {
		t.Fatalf("replay: %v", err)
	}

	// The job is gone from the dead-letter store after replay.
	failed, err := q.ListJobs(ctx, "failed", 10, 0)
	if err != nil {
		t.Fatalf("listjobs after replay: %v", err)
	}
	if len(failed) != 0 {
		t.Fatalf("expected no failed jobs after replay, got %+v", failed)
	}

	got, err := q.Dequeue(ctx)
	if err != nil {
		t.Fatalf("dequeue after replay: %v", err)
	}
	if got.ID != id {
		t.Fatalf("dequeued %s, want replayed %s", got.ID, id)
	}
	if got.Attempts != 0 {
		t.Fatalf("expected attempts reset to 0, got %d", got.Attempts)
	}
}

// TestMemoryQueue_ReplayUnknownIsNoop confirms Replay is idempotent/safe on an
// id that isn't a retained failed job.
func TestMemoryQueue_ReplayUnknownIsNoop(t *testing.T) {
	q := NewMemoryQueue(1)
	defer q.Close()
	ctx := context.Background()

	if err := q.Replay(ctx, "does-not-exist"); err != nil {
		t.Fatalf("replay unknown id should be a no-op, got %v", err)
	}
	// And it must not have invented a pending job.
	if _, err := q.Dequeue(ctx); !errors.Is(err, ErrNoJob) {
		t.Fatalf("expected no job after replaying unknown id, got %v", err)
	}
}
