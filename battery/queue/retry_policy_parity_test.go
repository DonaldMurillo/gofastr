package queue

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"
)

type failureCase struct {
	name        string
	reason      error
	maxAttempts int
	age, maxAge time.Duration
	dead        bool
	delayed     bool
}

var failureCases = []failureCase{
	{name: "budget spent", reason: errors.New("boom"), maxAttempts: 1, dead: true},
	{name: "budget left", reason: errors.New("boom"), maxAttempts: 3},
	{name: "past max age", reason: errors.New("boom"), maxAttempts: 3, age: 2 * time.Hour, maxAge: time.Hour, dead: true},
	{name: "permanent", reason: Permanent(errors.New("404")), maxAttempts: 3, dead: true},
	{name: "retry after", reason: RetryAfter(time.Hour, errors.New("429")), maxAttempts: 3, delayed: true},
	{name: "retry after past max age", reason: RetryAfter(time.Hour, errors.New("429")), maxAttempts: 3, maxAge: 30 * time.Minute, dead: true},
}

func (c failureCase) job() Job {
	j := Job{ID: "j", Type: "x", MaxAttempts: c.maxAttempts, MaxAge: c.maxAge}
	if c.age > 0 {
		j.CreatedAt = time.Now().Add(-c.age)
	}
	return j
}

func (c failureCase) nackOnly() bool {
	var ra *RetryAfterError
	return !errors.Is(c.reason, ErrPermanent) && !errors.As(c.reason, &ra)
}

// outcome reads where job j ended up: dead-lettered, or pending and whether its next attempt is at least half an hour away.
func outcome(t *testing.T, q Browsable, pending func() (Job, bool)) (dead, delayed bool) {
	t.Helper()
	failed, err := q.ListJobs(context.Background(), "failed", 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(failed) == 1 && failed[0].ID == "j" {
		return true, false
	}
	job, ok := pending()
	if !ok {
		t.Fatal("job j is neither dead-lettered nor pending")
	}
	return false, job.ScheduledAt.After(time.Now().Add(30 * time.Minute))
}

func TestRetryPolicyParity(t *testing.T) {
	for _, c := range failureCases {
		t.Run(c.name, func(t *testing.T) {
			check := func(site string, dead, delayed bool) {
				t.Helper()
				if dead != c.dead || delayed != c.delayed {
					t.Errorf("%s: dead %v delayed %v, want dead %v delayed %v", site, dead, delayed, c.dead, c.delayed)
				}
			}
			ctx := context.Background()
			forBackendQueues(t, nil, func(t *testing.T, _ *sql.DB, q *DBQueue) {
				if err := q.Enqueue(ctx, c.job()); err != nil {
					t.Fatal(err)
				}
				job, err := q.Dequeue(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := q.settleFailure(ctx, job, c.reason); err != nil {
					t.Fatal(err)
				}
				dead, delayed := outcome(t, q, func() (Job, bool) {
					jobs, _ := q.ListJobs(ctx, "pending", 10, 0)
					return firstJob(jobs)
				})
				check("DBQueue.settleFailure", dead, delayed)
			})
			t.Run("memory worker", func(t *testing.T) {
				q := NewMemoryQueue(1)
				t.Cleanup(func() { _ = q.Close() })
				var mu sync.Mutex
				runs := 0
				q.RegisterHandler("x", func(context.Context, Job) error {
					mu.Lock()
					defer mu.Unlock()
					runs++
					if runs == 1 {
						return c.reason
					}
					return nil
				})
				q.Start()
				if err := q.Enqueue(ctx, c.job()); err != nil {
					t.Fatal(err)
				}
				waitFor(t, func() bool {
					mu.Lock()
					defer mu.Unlock()
					failed, _ := q.ListJobs(ctx, "failed", 10, 0)
					_, waiting := memoryPending(q)
					return runs > 1 || len(failed) == 1 || runs == 1 && waiting
				}, 5*time.Second, "the first failure settled")
				mu.Lock()
				again := runs > 1
				mu.Unlock()
				if again {
					check("MemoryQueue worker", false, false)
					return
				}
				dead, delayed := outcome(t, q, func() (Job, bool) { return memoryPending(q) })
				check("MemoryQueue worker", dead, delayed)
			})
			if !c.nackOnly() {
				return
			}
			nack := func(site string, q interface {
				Queue
				Browsable
			}, pending func() (Job, bool)) {
				if err := q.Enqueue(ctx, c.job()); err != nil {
					t.Fatal(err)
				}
				job, err := q.Dequeue(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if err := q.Nack(ctx, job); err != nil {
					t.Fatal(err)
				}
				dead, delayed := outcome(t, q, pending)
				check(site, dead, delayed)
			}
			mq := NewMemoryQueue(0)
			t.Cleanup(func() { _ = mq.Close() })
			nack("MemoryQueue.Nack", mq, func() (Job, bool) { return memoryPending(mq) })
			rq := NewRedisQueue(newMockRedis(), "parity")
			nack("RedisQueue.Nack", rq, func() (Job, bool) {
				n, err := rq.pendingDepth(ctx)
				return Job{}, err == nil && n == 1
			})
		})
	}
}

func firstJob(jobs []Job) (Job, bool) {
	if len(jobs) == 0 {
		return Job{}, false
	}
	return jobs[0], true
}

func memoryPending(q *MemoryQueue) (Job, bool) {
	q.pmu.Lock()
	defer q.pmu.Unlock()
	for _, pj := range q.pending.items {
		if pj.job.ID == "j" {
			return pj.job, true
		}
	}
	return Job{}, false
}

func TestMemoryNackNegativeBudgetDeadLetters(t *testing.T) {
	q := NewMemoryQueue(0)
	t.Cleanup(func() { _ = q.Close() })
	ctx := context.Background()
	if err := q.Enqueue(ctx, Job{ID: "j", Type: "x", MaxAttempts: -1}); err != nil {
		t.Fatal(err)
	}
	job, err := q.Dequeue(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Nack(ctx, job); err != nil {
		t.Fatal(err)
	}
	if failed, _ := q.ListJobs(ctx, "failed", 10, 0); len(failed) != 1 {
		t.Fatal("a job with a negative attempt budget was requeued by Nack; the worker path dead-letters it")
	}
}
