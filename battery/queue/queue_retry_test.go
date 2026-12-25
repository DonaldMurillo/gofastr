package queue

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{t: time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func openSQLiteDB(t *testing.T) *sql.DB { t.Helper(); return sqltest.OpenMemory(t) }

func openDBQueueOpts(t *testing.T, opts ...DBQueueOption) (*sql.DB, *DBQueue) {
	t.Helper()
	db := openMemQueueDB(t)
	return db, mustVal(NewDBQueue(db, opts...))(t)
}

func openPolicyQueue(t *testing.T, opts ...DBQueueOption) (*DBQueue, *fakeClock) {
	t.Helper()
	q := mustVal(NewDBQueue(openSQLiteDB(t), opts...))(t)
	clock := newFakeClock()
	q.now = clock.Now
	return q, clock
}

func stored(t *testing.T, q *DBQueue, id string) Job {
	t.Helper()
	for _, j := range mustVal(q.ListJobs(context.Background(), "all", 1000, 0))(t) {
		if j.ID == id {
			return j
		}
	}
	t.Fatalf("job %s not stored", id)
	return Job{}
}

func claimAndFail(t *testing.T, q *DBQueue, handlerErr error) Job {
	t.Helper()
	ctx := context.Background()
	job := mustVal(q.Dequeue(ctx))(t)
	_ = mustVal(q.settleFailure(ctx, job, handlerErr))(t)
	return job
}

func TestRetryAfterSetsNextAttempt(t *testing.T) {
	q, clock := openPolicyQueue(t, WithBackoff(time.Second, time.Minute))
	must(t, q.Enqueue(context.Background(), Job{ID: "j1", Type: "deliver", MaxAttempts: 5}))
	claimAndFail(t, q, RetryAfter(90*time.Second, errors.New("503")))
	got := stored(t, q, "j1")
	wantEq(t, got.Status, "pending")
	wantTrue(t, got.ScheduledAt.Equal(clock.Now().Add(90*time.Second)), "scheduled_at=%v", got.ScheduledAt)
}

func TestRetryAfterNegativeIsNow(t *testing.T) {
	q, clock := openPolicyQueue(t, WithBackoff(time.Minute, time.Hour))
	must(t, q.Enqueue(context.Background(), Job{ID: "j1", Type: "deliver", MaxAttempts: 5}))
	claimAndFail(t, q, RetryAfter(-time.Hour, errors.New("503")))
	wantTrue(t, stored(t, q, "j1").ScheduledAt.Equal(clock.Now()), "scheduled_at != now")
}

func TestRetryScheduleFollowsSteps(t *testing.T) {
	steps := []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute}
	q, clock := openPolicyQueue(t, WithRetrySchedule(steps...))
	must(t, q.Enqueue(context.Background(), Job{ID: "j1", Type: "deliver", MaxAttempts: 10}))
	for _, want := range append(steps, 10*time.Minute) {
		claimAndFail(t, q, errors.New("boom"))
		wantEq(t, stored(t, q, "j1").ScheduledAt.Sub(clock.Now()), want)
		clock.Advance(want)
	}
}

func TestRetryJitterBounds(t *testing.T) {
	for _, tc := range []struct {
		r    float64
		want time.Duration
	}{{0, 80 * time.Second}, {0.5, 100 * time.Second}, {0.75, 110 * time.Second}} {
		q, clock := openPolicyQueue(t, WithRetrySchedule(100*time.Second), WithRetryJitter(0.2))
		q.jitterRand = func() float64 { return tc.r }
		must(t, q.Enqueue(context.Background(), Job{ID: "j1", Type: "deliver", MaxAttempts: 5}))
		claimAndFail(t, q, errors.New("boom"))
		wantEq(t, stored(t, q, "j1").ScheduledAt.Sub(clock.Now()), tc.want)
	}
}

func TestRetryJitterSkipsRetryAfter(t *testing.T) {
	q, clock := openPolicyQueue(t, WithRetrySchedule(time.Minute), WithRetryJitter(0.5))
	q.jitterRand = func() float64 { return 0 }
	must(t, q.Enqueue(context.Background(), Job{ID: "j1", Type: "deliver", MaxAttempts: 5}))
	claimAndFail(t, q, RetryAfter(40*time.Second, errors.New("429")))
	wantEq(t, stored(t, q, "j1").ScheduledAt.Sub(clock.Now()), 40*time.Second)
}

func TestRetryPolicyOptionsRefused(t *testing.T) {
	for name, opts := range map[string][]DBQueueOption{
		"schedule+backoff": {WithRetrySchedule(time.Second), WithBackoff(time.Second, time.Minute)},
		"negative step":    {WithRetrySchedule(time.Second, -time.Second)},
		"empty schedule":   {WithRetrySchedule()},
		"jitter NaN":       {WithRetryJitter(math.NaN())},
		"jitter negative":  {WithRetryJitter(-0.1)},
		"jitter over one":  {WithRetryJitter(1.5)},
		"jitter infinite":  {WithRetryJitter(math.Inf(1))},
	} {
		t.Run(name, func(t *testing.T) {
			wantTrue(t, err2(NewDBQueue(openSQLiteDB(t), opts...)) != nil, "accepted invalid options")
		})
	}
}

func TestPermanentDeadLettersAtOnce(t *testing.T) {
	q, _ := openPolicyQueue(t)
	must(t, q.Enqueue(context.Background(), Job{ID: "j1", Type: "deliver", MaxAttempts: 25}))
	claimAndFail(t, q, fmt.Errorf("receiver answered 404: %w", ErrPermanent))
	got := stored(t, q, "j1")
	wantTrue(t, got.Status == "failed" && got.Attempts == 1, "status=%q attempts=%d", got.Status, got.Attempts)
	wantContains(t, got.LastError, "404")
}

func TestPermanentWrapperIsPermanent(t *testing.T) {
	err := Permanent(errors.New("bad request"))
	wantErrIs(t, err, ErrPermanent)
	wantContains(t, err.Error(), "bad request")
	q, _ := openPolicyQueue(t)
	must(t, q.Enqueue(context.Background(), Job{ID: "j1", Type: "deliver", MaxAttempts: 5}))
	claimAndFail(t, q, Permanent(RetryAfter(time.Minute, errors.New("gone"))))
	wantEq(t, stored(t, q, "j1").Status, "failed")
}

func TestMaxAgeGivesUp(t *testing.T) {
	q, clock := openPolicyQueue(t, WithRetrySchedule(time.Hour))
	must(t, q.Enqueue(context.Background(), Job{ID: "j1", Type: "deliver", MaxAttempts: 25, MaxAge: 90 * time.Minute}))
	claimAndFail(t, q, errors.New("boom"))
	wantEq(t, stored(t, q, "j1").Status, "pending")
	clock.Advance(time.Hour)
	claimAndFail(t, q, errors.New("boom"))
	got := stored(t, q, "j1")
	wantEq(t, got.Status, "failed")
	wantContains(t, got.LastError, "boom")
}

func TestMaxAgeBoundsRetryAfter(t *testing.T) {
	q, _ := openPolicyQueue(t, WithRetrySchedule(time.Second))
	must(t, q.Enqueue(context.Background(), Job{ID: "j1", Type: "deliver", MaxAttempts: 25, MaxAge: time.Hour}))
	claimAndFail(t, q, RetryAfter(2*time.Hour, errors.New("429")))
	got := stored(t, q, "j1")
	wantEq(t, got.Status, "failed")
	wantContains(t, got.LastError, "429")
}

func TestSettleStaleClaimIsNoop(t *testing.T) {
	q, _ := openPolicyQueue(t)
	ctx := context.Background()
	must(t, q.Enqueue(ctx, Job{ID: "j1", Type: "deliver", MaxAttempts: 1}))
	job := mustVal(q.Dequeue(ctx))(t)
	before := stored(t, q, "j1")
	stale := job
	stale.ClaimToken += "-stale"
	dead, err := q.settleFailure(ctx, stale, errors.New("boom"))
	wantTrue(t, err == nil && !dead, "settle=(%v,%v)", dead, err)
	got := stored(t, q, "j1")
	wantTrue(t, got.Status == "claimed" && got.Attempts == before.Attempts && got.LastError == before.LastError, "got=%+v", got)
}

func TestMaxAgeRoundTrips(t *testing.T) {
	q, _ := openPolicyQueue(t)
	ctx := context.Background()
	must(t, q.Enqueue(ctx, Job{ID: "j1", Type: "deliver", MaxAge: 96 * time.Hour, SequenceKey: "order-7"}))
	got := stored(t, q, "j1")
	wantTrue(t, got.MaxAge == 96*time.Hour && got.SequenceKey == "order-7", "listed=%+v", got)
	job := mustVal(q.Dequeue(ctx))(t)
	wantTrue(t, job.MaxAge == 96*time.Hour && job.SequenceKey == "order-7", "claimed=%+v", job)
}

func TestMaxAgeNegativeRefused(t *testing.T) {
	q, _ := openPolicyQueue(t)
	wantTrue(t, q.Enqueue(context.Background(), Job{Type: "deliver", MaxAge: -time.Second}) != nil, "accepted negative MaxAge")
}

func enqueueSeqPair(t *testing.T, q *DBQueue, clock *fakeClock, seq string, ids ...string) {
	t.Helper()
	for _, id := range ids {
		must(t, q.Enqueue(context.Background(), Job{ID: id, Type: "deliver", SequenceKey: seq, MaxAttempts: 3}))
		clock.Advance(time.Millisecond)
	}
}

func TestSequenceKeyRunsInOrder(t *testing.T) {
	q, clock := openPolicyQueue(t)
	ctx := context.Background()
	for _, j := range []Job{
		{ID: "a1", Type: "deliver", SequenceKey: "a"},
		{ID: "a2", Type: "deliver", SequenceKey: "a"},
		{ID: "b1", Type: "deliver", SequenceKey: "b"},
		{ID: "free", Type: "deliver"},
	} {
		must(t, q.Enqueue(ctx, j))
		clock.Advance(time.Millisecond)
	}
	var claimed []Job
	var ids []string
	for {
		job, err := q.Dequeue(ctx)
		if errors.Is(err, ErrNoJob) {
			break
		}
		must(t, err)
		claimed = append(claimed, job)
		ids = append(ids, job.ID)
	}
	wantEq(t, strings.Join(ids, ","), "a1,b1,free")
	must(t, q.Ack(ctx, claimed[0]))
	wantEq(t, mustVal(q.Dequeue(ctx))(t).ID, "a2")
}

func TestSequenceKeyWaitsOnRetry(t *testing.T) {
	q, clock := openPolicyQueue(t, WithRetrySchedule(time.Minute))
	enqueueSeqPair(t, q, clock, "a", "a1", "a2")
	claimAndFail(t, q, errors.New("boom"))
	wantErrIs(t, err2(q.Dequeue(context.Background())), ErrNoJob)
	clock.Advance(time.Minute)
	wantEq(t, mustVal(q.Dequeue(context.Background()))(t).ID, "a1")
}

func TestSequenceKeyDeadLetterFreesKey(t *testing.T) {
	q, clock := openPolicyQueue(t)
	enqueueSeqPair(t, q, clock, "a", "a1", "a2")
	claimAndFail(t, q, Permanent(errors.New("410")))
	wantEq(t, mustVal(q.Dequeue(context.Background()))(t).ID, "a2")
}

func TestSequenceKeyReplayWaitsForRunning(t *testing.T) {
	q, clock := openPolicyQueue(t)
	ctx := context.Background()
	enqueueSeqPair(t, q, clock, "a", "a1", "a2")
	claimAndFail(t, q, Permanent(errors.New("410")))
	wantEq(t, mustVal(q.Dequeue(ctx))(t).ID, "a2")
	must(t, q.Replay(ctx, "a1"))
	wantErrIs(t, err2(q.Dequeue(ctx)), ErrNoJob)
}

func runShutdownHandlerCase(t *testing.T, maxAttempts int, onCancel func(context.Context) error) Job {
	t.Helper()
	q := mustVal(NewDBQueue(openSQLiteDB(t)))(t)
	started := make(chan struct{})
	q.RegisterHandler("deliver", func(ctx context.Context, _ Job) error {
		close(started)
		<-ctx.Done()
		return onCancel(ctx)
	})
	must(t, q.Enqueue(context.Background(), Job{ID: "j1", Type: "deliver", MaxAttempts: maxAttempts}))
	ctx, cancel := context.WithCancel(context.Background())
	q.Start(ctx)
	<-started
	cancel()
	must(t, q.Close())
	return stored(t, q, "j1")
}

func TestShutdownMidHandlerRefunds(t *testing.T) {
	got := runShutdownHandlerCase(t, 1, func(ctx context.Context) error { return ctx.Err() })
	wantTrue(t, got.Status == "pending" && got.Attempts == 0, "status=%q attempts=%d", got.Status, got.Attempts)
}

func TestShutdownKeepsPermanentFailure(t *testing.T) {
	got := runShutdownHandlerCase(t, 3, func(context.Context) error { return Permanent(errors.New("410 gone")) })
	wantEq(t, got.Status, "failed")
}

func TestWorkerLoopHonorsPolicyErrors(t *testing.T) {
	q := mustVal(NewDBQueue(openSQLiteDB(t)))(t)
	var mu sync.Mutex
	ran := map[string]int{}
	q.RegisterHandler("deliver", func(_ context.Context, job Job) error {
		mu.Lock()
		ran[job.ID]++
		mu.Unlock()
		if job.ID == "perm" {
			return Permanent(errors.New("404"))
		}
		return RetryAfter(time.Hour, errors.New("429"))
	})
	ctx := context.Background()
	for _, id := range []string{"perm", "later"} {
		must(t, q.Enqueue(ctx, Job{ID: id, Type: "deliver", MaxAttempts: 5}))
	}
	q.Start(ctx)
	t.Cleanup(func() { q.Close() })
	waitFor(t, func() bool {
		later := stored(t, q, "later")
		return stored(t, q, "perm").Status == "failed" && later.Status == "pending" && later.Attempts == 1
	}, 5*time.Second, "perm dead-lettered and later rescheduled")
	wantTrue(t, time.Until(stored(t, q, "later").ScheduledAt) >= 50*time.Minute, "later not delayed")
	mu.Lock()
	defer mu.Unlock()
	wantTrue(t, ran["perm"] == 1 && ran["later"] == 1, "runs=%v", ran)
}

func TestSequenceReplayCrashRecovers(t *testing.T) {
	q, clock := openPolicyQueue(t, WithLeaseTimeout(time.Second))
	ctx := context.Background()
	enqueueSeqPair(t, q, clock, "record", "older", "newer")
	claimAndFail(t, q, Permanent(errors.New("410")))
	wantEq(t, mustVal(q.Dequeue(ctx))(t).ID, "newer")
	must(t, q.Replay(ctx, "older"))
	clock.Advance(2 * time.Second)
	re := mustVal(q.Dequeue(ctx))(t)
	wantEq(t, re.ID, "newer")
	wantErrIs(t, err2(q.Dequeue(ctx)), ErrNoJob)
	must(t, q.Ack(ctx, re))
	wantEq(t, mustVal(q.Dequeue(ctx))(t).ID, "older")
}

func TestMaxAgeAppliesWhenLeaseExpires(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		assertMaxAgeOnLeaseExpiry(t, func(t *testing.T, opts ...DBQueueOption) *DBQueue {
			_, q := openDBQueueOpts(t, opts...)
			return q
		})
	})
	t.Run("postgres", func(t *testing.T) {
		pgtest.BaseDSN(t)
		assertMaxAgeOnLeaseExpiry(t, func(t *testing.T, opts ...DBQueueOption) *DBQueue {
			return mustVal(NewDBQueue(pgtest.DB(t), opts...))(t)
		})
	})
}

func assertMaxAgeOnLeaseExpiry(t *testing.T, open func(*testing.T, ...DBQueueOption) *DBQueue) {
	ctx := context.Background()
	start := func(t *testing.T, lease, maxAge time.Duration) (*DBQueue, *fakeClock, Job) {
		t.Helper()
		q := open(t, WithWorkers(0), WithLeaseTimeout(lease))
		clock := newFakeClock()
		q.now = clock.Now
		must(t, q.Enqueue(ctx, Job{ID: "otp", Type: "send-code", MaxAttempts: 25, MaxAge: maxAge}))
		return q, clock, mustVal(q.Dequeue(ctx))(t)
	}
	t.Run("lost worker past the age", func(t *testing.T) {
		q, clock, _ := start(t, 2*time.Minute, time.Minute)
		clock.Advance(5 * time.Minute)
		wantErrIs(t, err2(q.Dequeue(ctx)), ErrNoJob)
		got := stored(t, q, "otp")
		wantTrue(t, got.Status == "failed" && got.Attempts == 1, "got=%+v", got)
		wantContains(t, got.LastError, "lease expired past MaxAge")
		checkTrue(t, got.UpdatedAt.Equal(clock.Now()), "updated_at=%v", got.UpdatedAt)
	})
	t.Run("nack past the age", func(t *testing.T) {
		q, clock, claimed := start(t, 10*time.Minute, time.Minute)
		clock.Advance(5 * time.Minute)
		must(t, q.Nack(ctx, claimed))
		wantEq(t, stored(t, q, "otp").Status, "failed")
	})
	t.Run("lost worker inside the age is re-delivered", func(t *testing.T) {
		q, clock, _ := start(t, 2*time.Minute, time.Hour)
		clock.Advance(5 * time.Minute)
		wantEq(t, mustVal(q.Dequeue(ctx))(t).ID, "otp")
	})
	t.Run("a live claim past the age is left alone", func(t *testing.T) {
		q, clock, _ := start(t, 10*time.Minute, time.Minute)
		clock.Advance(5 * time.Minute)
		wantErrIs(t, err2(q.Dequeue(ctx)), ErrNoJob)
		wantEq(t, stored(t, q, "otp").Status, "claimed")
	})
}

func TestMaxAgeLeaseExpiresBetweenSweepAndClaim(t *testing.T) {
	forBackendQueues(t, []DBQueueOption{WithLeaseTimeout(2 * time.Minute)}, func(t *testing.T, _ *sql.DB, q *DBQueue) {
		ctx, clock := t.Context(), newFakeClock()
		q.now = clock.Now
		must(t, q.Enqueue(ctx, Job{ID: "otp", Type: "send-code", MaxAge: time.Minute}))
		_ = mustVal(q.Dequeue(ctx))(t)
		clock.Advance(2*time.Minute - time.Millisecond)
		q.now = func() time.Time { now := clock.Now(); clock.Advance(2 * time.Millisecond); return now }
		wantErrIs(t, err2(q.Dequeue(ctx)), ErrNoJob)
		wantErrIs(t, err2(q.Dequeue(ctx)), ErrNoJob)
		got := stored(t, q, "otp")
		wantTrue(t, got.Status == "failed" && got.Attempts == 1, "got=%+v", got)
	})
}

func TestReplayJobReportsWhetherItQueued(t *testing.T) {
	_, db := openDBQueue(t, 0)
	mem := newTestMemQueue(t, 0)
	rq := NewRedisQueue(newMockRedis(), "jobs")
	t.Cleanup(func() { _ = rq.Close() })
	backends := map[string]interface {
		Queue
		ReplayReporter
	}{"db": db, "memory": mem, "redis": rq}
	for name, q := range backends {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			must(t, q.Enqueue(ctx, Job{Type: "x", MaxAttempts: 1}))
			job := mustVal(q.Dequeue(ctx))(t)
			wantEq(t, mustVal(q.ReplayJob(ctx, job.ID))(t), false, "claimed")
			must(t, q.Nack(ctx, job))
			wantEq(t, mustVal(q.ReplayJob(ctx, "no-such-job"))(t), false, "unknown")
			wantEq(t, mustVal(q.ReplayJob(ctx, job.ID))(t), true, "failed")
			wantEq(t, mustVal(q.ReplayJob(ctx, job.ID))(t), false, "second")
			wantEq(t, mustVal(q.Dequeue(ctx))(t).ID, job.ID)
		})
	}
}

func TestDBQueue_ReplayFailedJob(t *testing.T) {
	_, q := openDBQueue(t, 0)
	ctx := context.Background()
	id := driveToFailure(t, q)
	wantErrIs(t, err2(q.Dequeue(ctx)), ErrNoJob)
	must(t, q.Replay(ctx, id))
	wantEq(t, mustVal(q.Dequeue(ctx))(t).ID, id)
}

func TestDBQueue_ReplayUnknownIsNoop(t *testing.T) {
	_, q := openDBQueue(t, 0)
	must(t, q.Replay(context.Background(), "does-not-exist"))
}

func TestDBQueue_ReplayPendingIsNoop(t *testing.T) {
	_, q := openDBQueue(t, 0)
	ctx := context.Background()
	must(t, q.Enqueue(ctx, Job{Type: "x", Payload: json.RawMessage(`{}`), MaxAttempts: 3}))
	jobs := mustVal(q.ListJobs(ctx, "pending", 10, 0))(t)
	wantEq(t, len(jobs), 1)
	must(t, q.Replay(ctx, jobs[0].ID))
	_ = mustVal(q.Dequeue(ctx))(t)
}

func TestDBQueue_NackBackoffDelaysRetry(t *testing.T) {
	db, q := openDBQueueOpts(t, WithWorkers(0), WithBackoff(time.Minute, time.Hour))
	ctx := context.Background()
	must(t, q.Enqueue(ctx, Job{Type: "x", MaxAttempts: 3}))
	job := mustVal(q.Dequeue(ctx))(t)
	before := time.Now().UTC()
	must(t, q.Nack(ctx, job))
	var sched time.Time
	must(t, db.QueryRow("SELECT scheduled_at FROM queue_jobs WHERE id = ?", job.ID).Scan(&sched))
	wantTrue(t, sched.After(before.Add(30*time.Second)), "sched=%v before=%v", sched, before)
	wantErrIs(t, err2(q.Dequeue(ctx)), ErrNoJob)
}

func TestDBQueue_NackBackoffCapped(t *testing.T) {
	db, q := openDBQueueOpts(t, WithWorkers(0), WithBackoff(time.Second, 2*time.Second))
	ctx := context.Background()
	must(t, q.Enqueue(ctx, Job{Type: "x", Attempts: 20, MaxAttempts: 100}))
	job := mustVal(q.Dequeue(ctx))(t)
	before := time.Now().UTC()
	must(t, q.Nack(ctx, job))
	var sched time.Time
	must(t, db.QueryRow("SELECT scheduled_at FROM queue_jobs WHERE id = ?", job.ID).Scan(&sched))
	wantTrue(t, !sched.UTC().After(before.Add(10*time.Second)), "uncapped sched=%v", sched)
}

func TestDBQueue_NackNoBackoffByDefault(t *testing.T) {
	_, q := openDBQueueOpts(t, WithWorkers(0))
	ctx := context.Background()
	must(t, q.Enqueue(ctx, Job{Type: "x", MaxAttempts: 3}))
	j1 := mustVal(q.Dequeue(ctx))(t)
	must(t, q.Nack(ctx, j1))
	wantEq(t, mustVal(q.Dequeue(ctx))(t).ID, j1.ID)
}

func TestMemoryQueue_NackReEnqueues(t *testing.T) {
	q := newTestMemQueue(t, 0)
	ctx := context.Background()
	must(t, q.Enqueue(ctx, Job{ID: "j1", Type: "t", MaxAttempts: 3}))
	must(t, q.Nack(ctx, mustVal(q.Dequeue(ctx))(t)))
	got := mustVal(q.Dequeue(ctx))(t)
	wantEq(t, got.ID, "j1")
	wantEq(t, got.Attempts, 1)
}

func TestMemoryQueue_NackExhaustedDropsJob(t *testing.T) {
	q := newTestMemQueue(t, 0)
	ctx := context.Background()
	must(t, q.Enqueue(ctx, Job{ID: "j1", Type: "t", Attempts: 2, MaxAttempts: 3}))
	must(t, q.Nack(ctx, mustVal(q.Dequeue(ctx))(t)))
	wantErrIs(t, err2(q.Dequeue(ctx)), ErrNoJob)
}

func TestDBQueue_RegisterHandlerNoRaceWithWorker(t *testing.T) {
	_, q := openDBQueueOpts(t, WithWorkers(2))
	ctx := t.Context()
	q.RegisterHandler("seed", func(context.Context, Job) error { return nil })
	q.Start(ctx)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for j := range 50 {
				q.RegisterHandler("t", func(context.Context, Job) error { return nil })
				q.SetLeaseTimeout(time.Duration(j+1) * time.Second)
				_ = q.Enqueue(ctx, Job{Type: "t"})
			}
		})
	}
	wg.Wait()
	q.Close()
}

func TestMemoryPermanentDeadLettersAtOnce(t *testing.T) {
	q := newTestMemQueue(t, 1)
	var runs atomic.Int32
	q.RegisterHandler("deliver", func(context.Context, Job) error { runs.Add(1); return Permanent(errors.New("404")) })
	q.Start()
	must(t, q.Enqueue(context.Background(), Job{ID: "j1", Type: "deliver", MaxAttempts: 5}))
	waitFor(t, func() bool { dead, _ := q.ListJobs(context.Background(), "failed", 10, 0); return len(dead) == 1 }, 5*time.Second, "j1 dead-lettered")
	wantEq(t, runs.Load(), int32(1))
}

func TestMemoryRetryAfterWaits(t *testing.T) {
	q := newTestMemQueue(t, 1)
	var mu sync.Mutex
	var at []time.Time
	q.RegisterHandler("deliver", func(context.Context, Job) error {
		mu.Lock()
		defer mu.Unlock()
		at = append(at, time.Now())
		if len(at) == 1 {
			return RetryAfter(300*time.Millisecond, errors.New("429"))
		}
		return nil
	})
	q.Start()
	must(t, q.Enqueue(context.Background(), Job{ID: "j1", Type: "deliver", MaxAttempts: 5}))
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(at) == 2 }, 5*time.Second, "j1 retried")
	mu.Lock()
	defer mu.Unlock()
	wantTrue(t, at[1].Sub(at[0]) >= 300*time.Millisecond, "gap=%v", at[1].Sub(at[0]))
}

func TestMemoryMaxAgeGivesUp(t *testing.T) {
	q := newTestMemQueue(t, 1)
	q.RegisterHandler("deliver", func(context.Context, Job) error { return errors.New("boom") })
	q.Start()
	must(t, q.Enqueue(context.Background(), Job{ID: "j1", Type: "deliver", MaxAttempts: 25, CreatedAt: time.Now().Add(-2 * time.Hour), MaxAge: time.Hour}))
	waitFor(t, func() bool {
		dead, _ := q.ListJobs(context.Background(), "failed", 10, 0)
		return len(dead) == 1 && dead[0].Attempts == 1
	}, 5*time.Second, "j1 dead-lettered")
}

func TestMemoryNackMaxAgeGivesUp(t *testing.T) {
	q := newTestMemQueue(t, 0)
	ctx := context.Background()
	must(t, q.Enqueue(ctx, Job{ID: "j1", Type: "deliver", MaxAttempts: 25, CreatedAt: time.Now().Add(-2 * time.Hour), MaxAge: time.Hour}))
	must(t, q.Nack(ctx, mustVal(q.Dequeue(ctx))(t)))
	wantEq(t, len(mustVal(q.ListJobs(ctx, "failed", 10, 0))(t)), 1)
}

func TestSequenceKeyRefusedUnsupported(t *testing.T) {
	ctx := context.Background()
	mq := newTestMemQueue(t, 0)
	wantErrIs(t, mq.Enqueue(ctx, Job{Type: "deliver", SequenceKey: "a"}), ErrSequenceUnsupported)
	rq := NewRedisQueue(newMockRedis(), "seq-q")
	t.Cleanup(func() { _ = rq.Close() })
	wantErrIs(t, rq.Enqueue(ctx, Job{Type: "deliver", SequenceKey: "a"}), ErrSequenceUnsupported)
}

func TestMaxAgeNegativeRefusedEverywhere(t *testing.T) {
	ctx := context.Background()
	mq := newTestMemQueue(t, 0)
	wantTrue(t, mq.Enqueue(ctx, Job{Type: "deliver", MaxAge: -time.Second}) != nil, "MemoryQueue accepted negative MaxAge")
	rq := NewRedisQueue(newMockRedis(), "age-q")
	t.Cleanup(func() { _ = rq.Close() })
	wantTrue(t, rq.Enqueue(ctx, Job{Type: "deliver", MaxAge: -time.Second}) != nil, "RedisQueue accepted negative MaxAge")
}

func TestRedisNackMaxAgeGivesUp(t *testing.T) {
	ctx := context.Background()
	q := NewRedisQueue(newMockRedis(), "age-q")
	t.Cleanup(func() { _ = q.Close() })
	must(t, q.Enqueue(ctx, Job{ID: "j1", Type: "deliver", MaxAttempts: 25, CreatedAt: time.Now().Add(-2 * time.Hour), MaxAge: time.Hour}))
	must(t, q.Nack(ctx, mustVal(q.Dequeue(ctx))(t)))
	dead := mustVal(q.ListJobs(ctx, "failed", 10, 0))(t)
	wantTrue(t, len(dead) == 1 && dead[0].ID == "j1", "dead=%v", dead)
}

type failureCase struct {
	name          string
	reason        error
	maxAttempts   int
	age, maxAge   time.Duration
	dead, delayed bool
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

func outcome(t *testing.T, q Browsable, pending func() (Job, bool)) (dead, delayed bool) {
	t.Helper()
	if failed := mustVal(q.ListJobs(context.Background(), "failed", 10, 0))(t); len(failed) == 1 && failed[0].ID == "j" {
		return true, false
	}
	job, ok := pending()
	wantTrue(t, ok, "job j neither failed nor pending")
	return false, job.ScheduledAt.After(time.Now().Add(30 * time.Minute))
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

func checkParityOutcome(t *testing.T, site string, c failureCase, dead, delayed bool) {
	t.Helper()
	checkTrue(t, dead == c.dead && delayed == c.delayed, "%s: dead=%v delayed=%v, want %v/%v", site, dead, delayed, c.dead, c.delayed)
}

func checkMemoryWorkerParity(t *testing.T, c failureCase) {
	t.Helper()
	q := newTestMemQueue(t, 1)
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
	must(t, q.Enqueue(context.Background(), c.job()))
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		failed, _ := q.ListJobs(context.Background(), "failed", 10, 0)
		_, waiting := memoryPending(q)
		return runs > 1 || len(failed) == 1 || (runs == 1 && waiting)
	}, 5*time.Second, "first failure settled")
	mu.Lock()
	again := runs > 1
	mu.Unlock()
	if again {
		checkParityOutcome(t, "MemoryQueue worker", c, false, false)
		return
	}
	dead, delayed := outcome(t, q, func() (Job, bool) { return memoryPending(q) })
	checkParityOutcome(t, "MemoryQueue worker", c, dead, delayed)
}

func TestRetryPolicyParity(t *testing.T) {
	ctx := context.Background()
	for _, c := range failureCases {
		t.Run(c.name, func(t *testing.T) {
			forBackendQueues(t, nil, func(t *testing.T, _ *sql.DB, q *DBQueue) {
				must(t, q.Enqueue(ctx, c.job()))
				_ = mustVal(q.settleFailure(ctx, mustVal(q.Dequeue(ctx))(t), c.reason))(t)
				dead, delayed := outcome(t, q, func() (Job, bool) { jobs, _ := q.ListJobs(ctx, "pending", 10, 0); return firstJob(jobs) })
				checkParityOutcome(t, "DBQueue.settleFailure", c, dead, delayed)
			})
			t.Run("memory worker", func(t *testing.T) { checkMemoryWorkerParity(t, c) })
			if !c.nackOnly() {
				return
			}
			nackCheck := func(site string, q interface {
				Queue
				Browsable
			}, pending func() (Job, bool)) {
				must(t, q.Enqueue(ctx, c.job()))
				must(t, q.Nack(ctx, mustVal(q.Dequeue(ctx))(t)))
				dead, delayed := outcome(t, q, pending)
				checkParityOutcome(t, site, c, dead, delayed)
			}
			mq := newTestMemQueue(t, 0)
			nackCheck("MemoryQueue.Nack", mq, func() (Job, bool) { return memoryPending(mq) })
			rq := NewRedisQueue(newMockRedis(), "parity")
			t.Cleanup(func() { _ = rq.Close() })
			nackCheck("RedisQueue.Nack", rq, func() (Job, bool) { n, err := rq.pendingDepth(ctx); return Job{}, err == nil && n == 1 })
		})
	}
}

func TestMemoryNackNegativeBudgetDeadLetters(t *testing.T) {
	q := newTestMemQueue(t, 0)
	ctx := context.Background()
	must(t, q.Enqueue(ctx, Job{ID: "j", Type: "x", MaxAttempts: -1}))
	must(t, q.Nack(ctx, mustVal(q.Dequeue(ctx))(t)))
	wantEq(t, len(mustVal(q.ListJobs(ctx, "failed", 10, 0))(t)), 1)
}

func TestDequeueHoldsFutureJobs(t *testing.T) {
	backends := []struct {
		name string
		make func(func() time.Time) Queue
	}{
		{"memory", func(now func() time.Time) Queue { q := newTestMemQueue(t, 0); q.now = now; return q }},
		{"redis", func(now func() time.Time) Queue {
			q := NewRedisQueue(newMockRedis(), "test")
			t.Cleanup(func() { _ = q.Close() })
			q.now = now
			return q
		}},
	}
	for _, b := range backends {
		t.Run(b.name, func(t *testing.T) {
			ctx := context.Background()
			clock := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
			q := b.make(func() time.Time { return clock })
			must(t, q.Enqueue(ctx, Job{ID: "later", Type: "t", Priority: 10, ScheduledAt: clock.Add(time.Hour)}))
			wantErrIs(t, err2(q.Dequeue(ctx)), ErrNoJob)
			must(t, q.Enqueue(ctx, Job{ID: "now", Type: "t"}))
			got := mustVal(q.Dequeue(ctx))(t)
			wantEq(t, got.ID, "now")
			must(t, q.Ack(ctx, got))
			wantErrIs(t, err2(q.Dequeue(ctx)), ErrNoJob)
			clock = clock.Add(time.Hour)
			wantEq(t, mustVal(q.Dequeue(ctx))(t).ID, "later")
			wantErrIs(t, err2(q.Dequeue(ctx)), ErrNoJob)
		})
	}
}

func TestMemoryWorkerWaitsForScheduledAt(t *testing.T) {
	q := newTestMemQueue(t, 1)
	ran := make(chan time.Time, 2)
	q.RegisterHandler("t", func(context.Context, Job) error { ran <- time.Now(); return nil })
	q.Start()
	ctx := context.Background()
	must(t, q.Enqueue(ctx, Job{Type: "t", ScheduledAt: time.Now().Add(time.Hour)}))
	waitFor(t, func() bool { q.pmu.Lock(); defer q.pmu.Unlock(); return !q.wakeAt.IsZero() }, 5*time.Second, "wake timer armed")
	due := time.Now().Add(150 * time.Millisecond)
	must(t, q.Enqueue(ctx, Job{Type: "t", ScheduledAt: due}))
	select {
	case at := <-ran:
		wantTrue(t, !at.Before(due), "ran %s early", due.Sub(at))
	case <-time.After(5 * time.Second):
		t.Fatal("worker never ran delayed job")
	}
}

func TestMemoryCloseSkipsFutureJobs(t *testing.T) {
	q := NewMemoryQueue(1)
	var runs atomic.Int32
	q.RegisterHandler("t", func(context.Context, Job) error { runs.Add(1); return nil })
	q.Start()
	must(t, q.Enqueue(context.Background(), Job{Type: "t", ScheduledAt: time.Now().Add(time.Hour)}))
	done := make(chan struct{})
	go func() { _ = q.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close blocked on future job")
	}
	wantEq(t, runs.Load(), int32(0))
}

func TestRedisPromotesPastFirstPage(t *testing.T) {
	ctx := context.Background()
	clock := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	q := NewRedisQueue(newMockRedis(), "test")
	t.Cleanup(func() { _ = q.Close() })
	q.now = func() time.Time { return clock }
	for range maxSkipDrain + 10 {
		must(t, q.Enqueue(ctx, Job{Type: "t", ScheduledAt: clock.Add(time.Hour)}))
	}
	must(t, q.Enqueue(ctx, Job{ID: "soon", Type: "t", ScheduledAt: clock.Add(time.Minute)}))
	clock = clock.Add(2 * time.Minute)
	wantEq(t, mustVal(q.Dequeue(ctx))(t).ID, "soon")
}

type lostPromoteRedis struct {
	*mockRedis
	noScripts
}

func (f lostPromoteRedis) LRem(ctx context.Context, key string, count int64, value any) (int64, error) {
	if key == "test:delayed" {
		return 0, nil
	}
	return f.mockRedis.LRem(ctx, key, count, value)
}

func TestRedisLostPromoteRaceSkips(t *testing.T) {
	ctx, clock := context.Background(), time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	q := NewRedisQueue(lostPromoteRedis{mockRedis: newMockRedis()}, "test")
	t.Cleanup(func() { _ = q.Close() })
	q.now = func() time.Time { return clock }
	must(t, q.Enqueue(ctx, Job{Type: "t", ScheduledAt: clock.Add(time.Minute)}))
	clock = clock.Add(time.Hour)
	wantErrIs(t, err2(q.Dequeue(ctx)), ErrNoJob)
}

type mainPushFaultRedis struct {
	*mockRedis
	noScripts
	onPush func() error
}

func (f mainPushFaultRedis) LPush(ctx context.Context, key string, values ...any) error {
	if key == "test" {
		return f.onPush()
	}
	return f.mockRedis.LPush(ctx, key, values...)
}

func TestRedisFailedPromoteRestores(t *testing.T) {
	ctx, clock, r := context.Background(), time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC), newMockRedis()
	q := NewRedisQueue(mainPushFaultRedis{mockRedis: r, onPush: func() error { return errors.New("redis down") }}, "test")
	t.Cleanup(func() { _ = q.Close() })
	q.now = func() time.Time { return clock }
	must(t, q.Enqueue(ctx, Job{Type: "t", ScheduledAt: clock.Add(time.Minute)}))
	clock = clock.Add(time.Hour)
	wantTrue(t, err2(q.Dequeue(ctx)) != nil, "Dequeue hid failed promote")
	wantEq(t, len(r.lists["test:delayed"]), 1)
}

func TestRedisPromoteCrashKeepsJob(t *testing.T) {
	ctx, clock, r := context.Background(), time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC), newMockRedis()
	q := NewRedisQueue(mainPushFaultRedis{mockRedis: r, onPush: func() error { panic("process died") }}, "test")
	t.Cleanup(func() { _ = q.Close() })
	q.now = func() time.Time { return clock }
	must(t, q.Enqueue(ctx, Job{Type: "t", ScheduledAt: clock.Add(time.Minute)}))
	clock = clock.Add(time.Hour)
	func() { defer func() { _ = recover() }(); _, _ = q.Dequeue(ctx) }()
	wantEq(t, len(r.lists["test:delayed"])+len(r.lists["test"]), 1)
}
