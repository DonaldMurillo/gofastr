package queue

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type browsingQueue interface {
	Queue
	Browsable
	ReplayReporter
}

func TestBrowseAndReplayParityConcurrent(t *testing.T) {
	_, db := openDBQueue(t, 0)
	for name, q := range map[string]browsingQueue{
		"memory":                NewMemoryQueue(0),
		"redis":                 NewRedisQueue(newMockRedis(), "parity"),
		"redis without scripts": NewRedisQueue(plainRedis{newMockRedis()}, "parity"),
		"sqlite":                db,
	} {
		t.Run(name, func(t *testing.T) {
			defer q.Close()
			id := driveToFailure(t, q)
			results := make(chan bool, 2)
			replay := func() {
				ok, err := q.ReplayJob(t.Context(), id)
				if err != nil {
					t.Error(err)
				}
				results <- ok
			}
			go replay()
			replay()
			if <-results == <-results {
				t.Fatal("exactly one caller must replay the failed job")
			}
			assertSingleReplay(t, q, id)
		})
	}
}

func assertSingleReplay(t *testing.T, q Queue, id string) {
	t.Helper()
	job, err := q.Dequeue(t.Context())
	if err != nil || job.ID != id {
		t.Fatalf("dequeue after replay returned %q, %v, want %q", job.ID, err, id)
	}
	if err := q.Ack(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	if extra, err := q.Dequeue(t.Context()); !errors.Is(err, ErrNoJob) {
		t.Fatalf("second dequeue returned %q, %v, want an empty queue", extra.ID, err)
	}
}

func TestBrowseAndReplayParity(t *testing.T) {
	t.Run("memory", func(t *testing.T) {
		q := NewMemoryQueue(0)
		t.Cleanup(func() { _ = q.Close() })
		runBrowseAndReplayScenario(t, q)
	})
	t.Run("redis", func(t *testing.T) { runBrowseAndReplayScenario(t, NewRedisQueue(newMockRedis(), "parity")) })
	t.Run("db", func(t *testing.T) {
		forBackendQueues(t, nil, func(t *testing.T, _ *sql.DB, q *DBQueue) { runBrowseAndReplayScenario(t, q) })
	})
}

func runBrowseAndReplayScenario(t *testing.T, q browsingQueue) {
	ctx := context.Background()
	for _, id := range []string{"a", "b", "c"} {
		if err := q.Enqueue(ctx, Job{ID: id, Type: "x", MaxAttempts: 1}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := q.Enqueue(ctx, Job{ID: "later", Type: "x", MaxAttempts: 1, ScheduledAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	checkBrowseState(t, ctx, q, "enqueued", 4, 0, nil)
	nacked := nackTwoJobs(t, ctx, q)
	checkBrowseState(t, ctx, q, "two failed", 2, 2, nacked)
	if ok, err := q.ReplayJob(ctx, nacked[1]); !ok || err != nil {
		t.Fatalf("replay of a failed job = %v, %v; want true", ok, err)
	}
	checkBrowseState(t, ctx, q, "one replayed", 3, 1, nacked[:1])
	if ok, err := q.ReplayJob(ctx, nacked[1]); ok || err != nil {
		t.Fatalf("second replay = %v, %v; want false", ok, err)
	}
	if ok, err := q.ReplayJob(ctx, "later"); ok || err != nil {
		t.Fatalf("replay of a pending job = %v, %v; want false", ok, err)
	}
	assertConcurrentReplayOnce(t, ctx, q, nacked[0])
}

func nackTwoJobs(t *testing.T, ctx context.Context, q browsingQueue) []string {
	t.Helper()
	var nacked []string
	for range 2 {
		job, err := q.Dequeue(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := q.Nack(ctx, job); err != nil {
			t.Fatal(err)
		}
		nacked = append([]string{job.ID}, nacked...)
		time.Sleep(20 * time.Millisecond)
	}
	return nacked
}

func checkBrowseState(t *testing.T, ctx context.Context, q browsingQueue, step string, depth, dead int, failed []string) {
	t.Helper()
	var buf bytes.Buffer
	MetricsCollector(q, "l")(&buf)
	if !strings.Contains(buf.String(), fmt.Sprintf("queue_depth{lane=\"l\"} %d\n", depth)) || !strings.Contains(buf.String(), fmt.Sprintf("queue_dead_letter_jobs{lane=\"l\"} %d\n", dead)) {
		t.Errorf("%s: metrics\n%s\nwant depth %d and %d dead", step, buf.String(), depth, dead)
	}
	stats, err := q.Stats(ctx)
	if err != nil || stats["failed"] != dead {
		t.Errorf("%s: Stats failed = %d, %v; want %d", step, stats["failed"], err, dead)
	}
	jobs, err := q.ListJobs(ctx, "failed", 10, 0)
	if err != nil || !slices.Equal(jobIDs(jobs), failed) {
		t.Errorf("%s: failed jobs %v, %v; want %v", step, jobIDs(jobs), err, failed)
	}
}

func assertConcurrentReplayOnce(t *testing.T, ctx context.Context, q browsingQueue, jobID string) {
	t.Helper()
	const callers = 4
	start := make(chan struct{})
	results := make(chan bool, callers)
	errs := make(chan error, callers)
	var wg sync.WaitGroup
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			ok, err := q.ReplayJob(ctx, jobID)
			if err != nil {
				errs <- err
				return
			}
			results <- ok
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent ReplayJob(%q): %v", jobID, err)
	}
	replayed := 0
	for ok := range results {
		if ok {
			replayed++
		}
	}
	if replayed != 1 {
		t.Errorf("concurrent ReplayJob(%q) reported true %d times, want 1", jobID, replayed)
	}
}
