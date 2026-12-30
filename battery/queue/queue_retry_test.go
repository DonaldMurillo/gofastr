package queue

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/deploy/deploytest"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/cron"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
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
	live := len(r.lists["test:delayed"]) + len(r.lists["test"]) + len(r.hashes["test:popped"])
	if live != 1 {
		t.Fatalf("stores hold %d copies of the job after the crash, want 1", live)
	}
	reclaimer := NewRedisQueue(r, "test")
	t.Cleanup(func() { _ = reclaimer.Close() })
	reclaimer.now = func() time.Time { return clock.Add(time.Hour) }
	if _, err := reclaimer.Reclaim(ctx); err != nil {
		t.Fatalf("Reclaim after promote crash: %v", err)
	}
	wantEq(t, len(r.lists["test:delayed"])+len(r.lists["test"]), 1)
}

type recordQueue struct {
	mu   sync.Mutex
	jobs []Job
}

func (r *recordQueue) Enqueue(_ context.Context, j Job) error {
	r.mu.Lock()
	r.jobs = append(r.jobs, j)
	r.mu.Unlock()
	return nil
}
func (r *recordQueue) Dequeue(_ context.Context, _ ...string) (Job, error) { return Job{}, ErrNoJob }
func (r *recordQueue) Ack(_ context.Context, _ Job) error                  { return nil }
func (r *recordQueue) Nack(_ context.Context, _ Job) error                 { return nil }
func (r *recordQueue) Close() error                                        { return nil }
func (r *recordQueue) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.jobs)
}
func (r *recordQueue) capturedJobs() []Job {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.jobs)
}

type timedQueue struct {
	recordQueue
	at []time.Time
}

func (q *timedQueue) Enqueue(ctx context.Context, j Job) error {
	q.mu.Lock()
	q.at = append(q.at, time.Now())
	q.mu.Unlock()
	return q.recordQueue.Enqueue(ctx, j)
}

type editingQueue struct{ Queue }

func (editingQueue) Enqueue(_ context.Context, job Job) error { job.Payload[0] = '!'; return nil }

func newTestSched(t *testing.T, qs ...Queue) *Scheduler {
	t.Helper()
	s := NewScheduler(qs...)
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func readScheduleOptions(t *testing.T, db *sql.DB, q *DBQueue, id string) (lane string, priority, maxAttempts int) {
	t.Helper()
	mustf(t, db.QueryRow("SELECT lane, priority, max_attempts FROM "+q.schedulerSchedulesTable()+" WHERE id=$1", id).Scan(&lane, &priority, &maxAttempts), "read schedule %q", id)
	return
}

func scheduleTableColumns(t *testing.T, db *sql.DB, q *DBQueue) map[string]struct{} {
	t.Helper()
	rows := mustVal(db.Query("PRAGMA table_info(" + q.schedulerSchedulesTable() + ")"))(t)
	defer rows.Close()
	out := map[string]struct{}{}
	for rows.Next() {
		var cid, notNull, pk int
		var name, typ string
		var dflt any
		must(t, rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk))
		out[name] = struct{}{}
	}
	must(t, rows.Err())
	return out
}

func TestCatchUpKeepsOnlyLimitTicks(t *testing.T) {
	parsed := mustVal(cron.Parse("* * * * *"))(t)
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	for _, limit := range []int{1, 3, 5} {
		ticks := mustVal(firesInRange(parsed, time.UTC, now.Add(-10*24*time.Hour), now, limit))(t)
		wantEq(t, len(ticks), limit, "ticks len")
		wantTrue(t, cap(ticks) <= limit, "cap=%d > limit=%d", cap(ticks), limit)
		for i, tk := range ticks {
			wantTrue(t, tk.Equal(now.Add(-time.Duration(limit-1-i)*time.Minute)), "tick %d = %v", i, tk)
		}
	}
	ticks := mustVal(firesInRange(parsed, time.UTC, now.Add(-2*time.Minute), now, 5))(t)
	wantTrue(t, len(ticks) == 3 && ticks[0].Equal(now.Add(-2*time.Minute)) && ticks[2].Equal(now), "short range: %v", ticks)
}

func TestWildcardCronRunsThroughDST(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skipf("zone: %v", err)
	}
	utc := func(mo time.Month, d, h, m int) time.Time { return time.Date(2026, mo, d, h, m, 0, 0, time.UTC) }
	for _, c := range []struct {
		spec     string
		from, to time.Time
		want     []time.Time
	}{
		{"*/30 * * * *", utc(11, 1, 4, 0), utc(11, 1, 7, 30), []time.Time{utc(11, 1, 4, 0), utc(11, 1, 4, 30), utc(11, 1, 5, 0), utc(11, 1, 5, 30), utc(11, 1, 6, 0), utc(11, 1, 6, 30), utc(11, 1, 7, 0), utc(11, 1, 7, 30)}},
		{"*/30 1 * * *", utc(11, 1, 4, 0), utc(11, 1, 7, 30), []time.Time{utc(11, 1, 5, 0), utc(11, 1, 5, 30), utc(11, 1, 6, 0), utc(11, 1, 6, 30)}},
		{"15 * * * *", utc(3, 8, 6, 0), utc(3, 8, 8, 0), []time.Time{utc(3, 8, 6, 15), utc(3, 8, 7, 15)}},
	} {
		parsed := mustVal(cron.Parse(c.spec))(t)
		got := mustVal(firesInRange(parsed, loc, c.from, c.to, 100))(t)
		checkTrue(t, slices.EqualFunc(got, c.want, time.Time.Equal), "%q fires %v, want %v", c.spec, got, c.want)
	}
}

func TestDurableCronRareSpecRegisters(t *testing.T) {
	s := dstScheduler(t, "rare")
	must(t, s.Cron("leap-sunday", "0 0 29 2 */7").Job("job", nil).RegisterAt(time.Date(2026, 10, 30, 0, 0, 0, 0, time.UTC)))
	var next time.Time
	must(t, s.queue.db.QueryRow("SELECT next_run FROM "+s.queue.schedulerSchedulesTable()).Scan(&next))
	wantTrue(t, next.Equal(time.Date(2032, 2, 29, 0, 0, 0, 0, time.UTC)), "next_run=%s", next)
}

func TestSchedulerCronFiresAtNextTick(t *testing.T) {
	rq := &recordQueue{}
	sched := newTestSched(t, rq)
	must(t, sched.Cron("0 2 * * *").Job("nightly", nil).RegisterAt(time.Date(2026, 6, 8, 1, 30, 0, 0, time.UTC)))
	for _, step := range []struct {
		at   time.Time
		want int
	}{
		{time.Date(2026, 6, 8, 1, 59, 0, 0, time.UTC), 0},
		{time.Date(2026, 6, 8, 2, 0, 0, 0, time.UTC), 1},
		{time.Date(2026, 6, 8, 23, 0, 0, 0, time.UTC), 1},
		{time.Date(2026, 6, 9, 2, 0, 0, 0, time.UTC), 2},
	} {
		sched.dispatchDue(context.Background(), step.at)
		wantEq(t, rq.count(), step.want, step.at.String())
	}
}

func TestSchedulerCronRejectsBadSpec(t *testing.T) {
	wantTrue(t, newTestSched(t, &recordQueue{}).Cron("not a cron").Job("x", nil).Register() != nil, "expected error")
}

func TestSchedulerEveryStillWorks(t *testing.T) {
	rq := &recordQueue{}
	sched := newTestSched(t, rq)
	must(t, sched.Every(time.Hour).Job("hourly", nil).Register())
	sched.dispatchDue(context.Background(), time.Now().Add(2*time.Hour))
	wantEq(t, rq.count(), 1)
}

func TestCronThatNeverFiresIsRefused(t *testing.T) {
	rq := &recordQueue{}
	sched := newTestSched(t, rq)
	wantTrue(t, sched.Cron("0 0 30 2 *").Job("never", nil).Register() != nil, "accepted never-firing spec")
	sched.dispatchDue(context.Background(), time.Now())
	wantEq(t, rq.count(), 0)
}

func TestDurableCronNeverFiringRefused(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q := newDurableTestQueue(t, db)
	s := mustVal(NewDurableScheduler(q, DurableSchedulerConfig{OwnerID: "never"}))(t)
	wantTrue(t, s.Cron("never", "0 0 30 2 *").Job("email", nil).RegisterAt(time.Date(2026, 7, 28, 12, 0, 0, 0, time.UTC)) != nil, "accepted never-firing spec")
	var count int
	must(t, db.QueryRow("SELECT COUNT(*) FROM "+q.schedulerSchedulesTable()).Scan(&count))
	wantEq(t, count, 0)
}

func TestCronLongGapKeepsNextRun(t *testing.T) {
	rq := &recordQueue{}
	sched := newTestSched(t, rq)
	must(t, sched.Cron("0 0 29 2 *").Job("leap", nil).RegisterAt(time.Date(2096, 1, 1, 0, 0, 0, 0, time.UTC)))
	fire := time.Date(2096, 2, 29, 0, 0, 0, 0, time.UTC)
	sched.dispatchDue(context.Background(), fire)
	sched.dispatchDue(context.Background(), fire.Add(time.Minute))
	wantEq(t, rq.count(), 1)
	sched.mu.Lock()
	next := sched.schedules[0].NextRun
	sched.mu.Unlock()
	wantTrue(t, next.Equal(time.Date(2104, 2, 29, 0, 0, 0, 0, time.UTC)), "NextRun=%s", next)
}

func TestIntervalAtZeroTimeStillFires(t *testing.T) {
	rq := &recordQueue{}
	sched := newTestSched(t, rq)
	must(t, sched.Every(0).Job("tick", nil).RegisterAt(time.Time{}))
	sched.dispatchDue(context.Background(), time.Now())
	wantEq(t, rq.count(), 1)
}

func TestSchedulerDeployShape(t *testing.T) {
	deploytest.Run(t, NewScheduler(), deploytest.Grid(
		[]string{deploytest.Refuse},
		[]string{deploytest.Warn},
		[]string{deploytest.Refuse, deploytest.Warn},
	))
}

func TestSchedulerAsksItsQueues(t *testing.T) {
	q := newTestMemQueue(t, 1)
	deploytest.Run(t, NewScheduler(q), []deploytest.Case{
		{Shape: deploy.Shape{Replicas: 1, ScaleToZero: true}, Want: []string{deploytest.Warn, deploytest.Refuse}},
		{Shape: deploy.Shape{Replicas: 1, Disk: deploy.Persistent}, Want: nil},
	})
}

func TestInMemorySchedulerCronAcrossDST(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skipf("tzdata unavailable: %v", err)
	}
	lh, err := time.LoadLocation("Australia/Lord_Howe")
	if err != nil {
		t.Skipf("tzdata unavailable: %v", err)
	}
	utc := func(mo time.Month, d, h, m int) time.Time { return time.Date(2026, mo, d, h, m, 0, 0, time.UTC) }
	for _, c := range []struct {
		name, spec string
		loc        *time.Location
		start, end time.Time
		want       []time.Time
	}{
		{"NY fall-back", "30 1 * * *", ny, utc(11, 1, 4, 0), utc(11, 1, 9, 0), []time.Time{utc(11, 1, 5, 30)}},
		{"NY spring-forward", "30 2 * * *", ny, utc(3, 8, 5, 0), utc(3, 8, 9, 0), []time.Time{utc(3, 8, 7, 0)}},
		{"Lord Howe fall-back", "45 1 * * *", lh, utc(4, 4, 13, 0), utc(4, 4, 17, 0), []time.Time{utc(4, 4, 14, 45)}},
		{"Lord Howe spring-forward", "15 2 * * *", lh, utc(10, 3, 14, 0), utc(10, 3, 17, 0), []time.Time{utc(10, 3, 15, 30)}},
		{"UTC", "30 1 * * *", time.UTC, utc(11, 1, 0, 0), utc(11, 2, 0, 0), []time.Time{utc(11, 1, 1, 30)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			rq := &recordQueue{}
			s := newTestSched(t, rq)
			must(t, s.Cron(c.spec).Job("j", nil).RegisterAt(c.start.In(c.loc)))
			var fired []time.Time
			for now := c.start; now.Before(c.end); now = now.Add(time.Minute) {
				before := rq.count()
				s.dispatchDue(context.Background(), now.In(c.loc))
				if rq.count() != before {
					fired = append(fired, now)
				}
			}
			checkTrue(t, slices.EqualFunc(fired, c.want, time.Time.Equal), "%s fired %v, want %v", c.spec, fired, c.want)
		})
	}
}

type eraseParitySite struct {
	register  func(id, user string, base time.Time) error
	tick      func(now time.Time) error
	schedules func() []string
}

func openEraseParitySite(t *testing.T, name string, q *DBQueue) eraseParitySite {
	if name == "memory" {
		s := newTestSched(t, q)
		return eraseParitySite{
			register: func(_, user string, base time.Time) error {
				return s.Every(time.Minute).Job("digest", map[string]string{"to": user}).UserID(user).RegisterAt(base)
			},
			tick: func(now time.Time) error { s.dispatchDue(context.Background(), now); return nil },
			schedules: func() []string {
				s.mu.Lock()
				defer s.mu.Unlock()
				var users []string
				for _, sch := range s.schedules {
					users = append(users, sch.UserID)
				}
				slices.Sort(users)
				return users
			},
		}
	}
	s := mustVal(NewDurableScheduler(q, DurableSchedulerConfig{OwnerID: "erase-parity"}))(t)
	return eraseParitySite{
		register: func(id, user string, base time.Time) error {
			return s.Every(id, time.Minute).Job("digest", map[string]string{"to": user}).UserID(user).RegisterAt(base)
		},
		tick: func(now time.Time) error { return s.RunOnce(context.Background(), now) },
		schedules: func() []string {
			return sqltest.Column(t, q.db, "SELECT user_id FROM "+q.schedulerSchedulesTable()+" ORDER BY user_id")
		},
	}
}

func TestSchedulerEraseParity(t *testing.T) {
	base := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	for _, name := range []string{"memory", "durable"} {
		t.Run(name, func(t *testing.T) {
			db := openDurableSchedulerDB(t)
			q := newDurableTestQueue(t, db)
			site := openEraseParitySite(t, name, q)
			owners := func() []string { return sqltest.Column(t, db, "SELECT user_id FROM "+q.qt()+" ORDER BY user_id") }
			for _, user := range []string{"u1", "u2"} {
				must(t, site.register("digest-"+user, user, base))
			}
			must(t, site.tick(base.Add(time.Minute)))
			wantTrue(t, slices.Equal(owners(), []string{"u1", "u2"}), "owners=%v", owners())
			_ = mustVal(framework.NewApp(framework.WithDB(db)).EraseUserData(context.Background(), "u1"))(t)
			checkTrue(t, slices.Equal(owners(), []string{"u2"}), "owners=%v", owners())
			checkTrue(t, slices.Equal(site.schedules(), []string{"u2"}), "schedules=%v", site.schedules())
			must(t, site.tick(base.Add(2*time.Minute)))
			got := owners()
			checkTrue(t, !slices.Contains(got, "u1") && slices.Contains(got, "u2"), "owners=%v", got)
		})
	}
}

func TestSchedulesExportPayload(t *testing.T) {
	for _, table := range []string{"queue_jobs", "export_jobs"} {
		t.Run(table, func(t *testing.T) {
			_, q := openDBQueueOpts(t, WithWorkers(0), WithTable(table))
			s := mustVal(NewDurableScheduler(q, DurableSchedulerConfig{}))(t)
			must(t, s.Every("mail", time.Hour).Job("mail", map[string]any{"email": "person@example.com"}).UserID("alice").Register())
			dir := t.TempDir()
			must(t, framework.NewApp(framework.WithDB(q.db)).ExportData(context.Background(), dir))
			name := datexport.ScopedName("queue_scheduler_schedules", q.schedulerName("_scheduler_schedules"))
			data := string(mustVal(os.ReadFile(filepath.Join(dir, name+".ndjson")))(t))
			wantContains(t, data, "person@example.com")
			wantContains(t, data, "alice")
		})
	}
}

func TestSchedulerRefusesSubMillisecondInterval(t *testing.T) {
	for _, d := range []time.Duration{time.Nanosecond, 5, time.Microsecond, time.Millisecond - 1, -time.Second} {
		rq := &recordQueue{}
		s := newTestSched(t, rq)
		checkTrue(t, s.Every(d).Job("tick", nil).Register() != nil, "Every(%s) registered", d)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		s.Start(ctx)
		cancel()
		checkEq(t, rq.count(), 0, d.String())
	}
	s := newTestSched(t, &recordQueue{})
	for _, d := range []time.Duration{0, time.Millisecond, time.Second} {
		checkEq(t, s.Every(d).Job("ok", nil).Register(), nil, d.String())
	}
}

func TestSchedulerFiresEveryIntervalOnTime(t *testing.T) {
	for _, tc := range []struct {
		name      string
		intervals []time.Duration
		span      time.Duration
	}{
		{"90s alone", []time.Duration{90 * time.Second}, 30 * time.Minute},
		{"61s alone", []time.Duration{61 * time.Second}, 61 * time.Minute},
		{"60s beside 45s", []time.Duration{time.Minute, 45 * time.Second}, 30 * time.Minute},
		{"5m alone", []time.Duration{5 * time.Minute}, time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rq := &timedQueue{}
				s := newTestSched(t, rq)
				start, types := time.Now(), []string{"watched", "other"}
				for i, iv := range tc.intervals {
					must(t, s.Every(iv).Job(types[i], nil).Register())
				}
				go s.Start(t.Context())
				time.Sleep(tc.span + time.Second)
				synctest.Wait()
				got := 0
				rq.mu.Lock()
				for i, j := range rq.jobs {
					if j.Type == "watched" {
						got++
						checkEq(t, rq.at[i].Sub(start), time.Duration(got)*tc.intervals[0], "fire time")
					}
				}
				rq.mu.Unlock()
				wantEq(t, got, int(tc.span/tc.intervals[0]), "fire count")
			})
		})
	}
}

func TestNextIntervalRunSkipsMissedRuns(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range [][2]time.Duration{{0, 90 * time.Second}, {time.Second, 90 * time.Second}, {90 * time.Second, 180 * time.Second}, {200 * time.Second, 270 * time.Second}} {
		checkEq(t, nextIntervalRun(base, 90*time.Second, base.Add(tc[0])).Sub(base), tc[1])
	}
	now := base.Add(time.Hour)
	checkTrue(t, nextIntervalRun(base, 0, now).Equal(now), "zero interval")
}

func TestSchedulerFiresJobsRegisteredAfterStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := &recordQueue{}
		sched := newTestSched(t, q)
		go sched.Start(t.Context())
		time.Sleep(30 * time.Millisecond)
		must(t, sched.Every(20*time.Millisecond).Job("late", nil).Register())
		for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if q.count() > 0 {
				return
			}
		}
		t.Fatal("job registered after Start never fired")
	})
}

func TestSchedulerNextWakeBounds(t *testing.T) {
	sched := newTestSched(t, &recordQueue{})
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	wantEq(t, sched.nextWake(now), time.Minute)
	must(t, sched.Every(24*time.Hour).Job("slow", nil).RegisterAt(now))
	wantEq(t, sched.nextWake(now), time.Minute)
	must(t, sched.Every(5*time.Second).Job("fast", nil).RegisterAt(now))
	wantEq(t, sched.nextWake(now), 5*time.Second)
	wantEq(t, sched.nextWake(now.Add(time.Hour)), minSchedulerWake)
	sched2 := newTestSched(t, &recordQueue{})
	must(t, sched2.Every(0).Job("each-pass", nil).RegisterAt(now))
	wantEq(t, sched2.nextWake(now), time.Minute)
}

func TestSchedulePayloadMarshalError(t *testing.T) {
	for name, payload := range map[string]any{"nan": map[string]float64{"ratio": math.NaN()}, "channel": make(chan int)} {
		t.Run(name, func(t *testing.T) {
			s := NewScheduler()
			wantTrue(t, s.Every(time.Minute).Job("report", payload).Register() != nil, "accepted unmarshalable payload")
			wantEq(t, len(s.schedules), 0)
		})
	}
	must(t, NewScheduler().Every(time.Minute).Job("report", math.NaN()).Job("report", map[string]int{"n": 1}).Register())
}

func TestSecondJobCallWithNilPayloadClearsTheFirst(t *testing.T) {
	s := NewScheduler()
	must(t, s.Every(time.Minute).Job("report", map[string]int{"n": 1}).Job("cleanup", nil).RegisterAt(time.Now()))
	wantEq(t, len(s.schedules), 1)
	wantEq(t, len(s.schedules[0].Payload), 0)
}

func TestScheduledPayloadIsIndependentAcrossQueuesAndRuns(t *testing.T) {
	rec := &recordQueue{}
	s := newTestSched(t, editingQueue{}, rec)
	base := time.Now()
	must(t, s.Every(time.Second).Job("mail", `"queued"`).RegisterAt(base))
	s.dispatchDue(t.Context(), base.Add(time.Second))
	s.dispatchDue(t.Context(), base.Add(2*time.Second))
	wantEq(t, len(rec.jobs), 2)
	for _, j := range rec.jobs {
		wantEq(t, string(j.Payload), `"queued"`)
	}
}

func TestSchedulerCopiesPayloadOnRegister(t *testing.T) {
	const want = `{"value":"original"}`
	for _, name := range []string{"bytes", "raw-message"} {
		t.Run(name, func(t *testing.T) {
			buf := []byte(want)
			var payload any = buf
			if name == "raw-message" {
				payload = json.RawMessage(buf)
			}
			q := &recordQueue{}
			s := newTestSched(t, q)
			must(t, s.Every(time.Minute).Job("email", payload).Register())
			copy(buf, `{"value":"modified"}`)
			s.dispatchDue(context.Background(), time.Now().Add(time.Minute))
			wantEq(t, len(q.jobs), 1)
			wantEq(t, string(q.jobs[0].Payload), want)
		})
	}
}

func TestSchedulerAcceptsEmptyAndNonJSONPayloads(t *testing.T) {
	base := time.Date(2026, 7, 28, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		payload any
		want    json.RawMessage
	}{
		{name: "nil"},
		{name: "nil-bytes", payload: []byte(nil)},
		{name: "nil-raw-message", payload: json.RawMessage(nil)},
		{name: "empty-bytes", payload: []byte{}, want: json.RawMessage{}},
		{name: "empty-raw-message", payload: json.RawMessage{}, want: json.RawMessage{}},
		{name: "empty-string", payload: "", want: json.RawMessage{}},
		{name: "non-json-bytes", payload: []byte("not JSON"), want: json.RawMessage("not JSON")},
		{name: "non-json-raw-message", payload: json.RawMessage("not JSON"), want: json.RawMessage("not JSON")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := &recordQueue{}
			s := newTestSched(t, q)
			must(t, s.Every(time.Minute).Job("email", tc.payload).RegisterAt(base))
			s.dispatchDue(context.Background(), base.Add(time.Minute))
			wantEq(t, len(q.jobs), 1)
			got := q.jobs[0].Payload
			wantTrue(t, string(got) == string(tc.want) && (got == nil) == (tc.want == nil), "got=%#v want=%#v", got, tc.want)
		})
	}
}

func TestEmptyPayloadMeansNull(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload any
	}{{"nil-bytes", []byte(nil)}, {"empty-bytes", []byte{}}, {"empty-string", ""}} {
		t.Run(tc.name, func(t *testing.T) {
			db := openDurableSchedulerDB(t)
			q := newDurableTestQueue(t, db)
			s := mustVal(NewDurableScheduler(q, DurableSchedulerConfig{OwnerID: "empty-payload"}))(t)
			must(t, s.Every("empty-payload", time.Minute).Job("email", tc.payload).RegisterAt(time.Date(2026, 7, 28, 12, 0, 0, 0, time.UTC)))
			var payload string
			must(t, db.QueryRow("SELECT payload FROM "+q.schedulerSchedulesTable()+" WHERE id=$1", "empty-payload").Scan(&payload))
			wantEq(t, payload, "null")
		})
	}
}

func TestSchedulerDispatchOwnsPayload(t *testing.T) {
	first, second := &recordQueue{}, &recordQueue{}
	s := newTestSched(t, first, second)
	const want = `{"v":"A"}`
	base := time.Date(2026, 7, 28, 12, 0, 0, 0, time.UTC)
	must(t, s.Every(time.Minute).Job("email", want).RegisterAt(base))
	s.dispatchDue(t.Context(), base.Add(time.Minute))
	wantTrue(t, len(first.jobs) == 1 && len(second.jobs) == 1, "first=%d second=%d", len(first.jobs), len(second.jobs))
	first.jobs[0].Payload[6] = 'Z'
	t.Run("other-queue", func(t *testing.T) { wantEq(t, string(second.jobs[0].Payload), want) })
	t.Run("next-tick", func(t *testing.T) {
		s.dispatchDue(t.Context(), base.Add(2*time.Minute))
		wantEq(t, len(first.jobs), 2)
		wantEq(t, string(first.jobs[1].Payload), want)
	})
}

func TestInMemorySchedulerCarriesOptionsToJob(t *testing.T) {
	rq := &recordQueue{}
	base := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	s := newTestSched(t, rq)
	must(t, s.Every(time.Minute).Job("digest", nil).Lane("bulk").Priority(7).MaxAttempts(5).RegisterAt(base))
	s.dispatchDue(context.Background(), base.Add(time.Minute))
	jobs := rq.capturedJobs()
	wantEq(t, len(jobs), 1)
	checkEq(t, jobs[0].Lane, "bulk")
	checkEq(t, jobs[0].Priority, 7)
	checkEq(t, jobs[0].MaxAttempts, 5)
}

func TestInMemorySchedulerOmittedOptionsDefault(t *testing.T) {
	rq := &recordQueue{}
	base := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	s := newTestSched(t, rq)
	must(t, s.Every(time.Minute).Job("digest", nil).RegisterAt(base))
	s.dispatchDue(context.Background(), base.Add(time.Minute))
	jobs := rq.capturedJobs()
	wantEq(t, len(jobs), 1)
	checkEq(t, jobs[0].Lane, "")
	checkEq(t, jobs[0].Priority, 0)
	checkEq(t, jobs[0].MaxAttempts, 3)
}

func TestDurableSchedulerCarriesOptionsToJob(t *testing.T) {
	db := sqltest.OpenMemory(t)
	q := mustVal(NewDBQueue(db))(t)
	base := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	s := mustVal(NewDurableScheduler(q, DurableSchedulerConfig{OwnerID: "opts", LeaseDuration: time.Minute}))(t)
	must(t, s.Every("digest", time.Minute).Job("send-digest", nil).Lane("bulk").Priority(9).MaxAttempts(2).RegisterAt(base))
	must(t, s.RunOnce(context.Background(), base.Add(time.Minute)))
	jobs := pendingJobs(t, q)
	wantEq(t, len(jobs), 1)
	checkEq(t, jobs[0].Lane, "bulk")
	checkEq(t, jobs[0].Priority, 9)
	checkEq(t, jobs[0].MaxAttempts, 2)
	lane, pri, maxA := readScheduleOptions(t, db, q, "digest")
	checkTrue(t, lane == "bulk" && pri == 9 && maxA == 2, "persisted=%s/%d/%d", lane, pri, maxA)
}

func TestDurableSchedulerOmittedOptionsDefault(t *testing.T) {
	db := sqltest.OpenMemory(t)
	q := mustVal(NewDBQueue(db))(t)
	base := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	s := mustVal(NewDurableScheduler(q, DurableSchedulerConfig{OwnerID: "default-opts", LeaseDuration: time.Minute}))(t)
	must(t, s.Every("digest", time.Minute).Job("send-digest", nil).RegisterAt(base))
	must(t, s.RunOnce(context.Background(), base.Add(time.Minute)))
	jobs := pendingJobs(t, q)
	wantEq(t, len(jobs), 1)
	checkEq(t, jobs[0].Lane, "")
	checkEq(t, jobs[0].Priority, 0)
	checkEq(t, jobs[0].MaxAttempts, 3)
}

func TestDurableSchedulerReregisterUpdatesOptionsKeepsWatermark(t *testing.T) {
	db := sqltest.OpenMemory(t)
	q := mustVal(NewDBQueue(db))(t)
	base := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	s := mustVal(NewDurableScheduler(q, DurableSchedulerConfig{OwnerID: "rereg", LeaseDuration: time.Minute}))(t)
	must(t, s.Every("digest", time.Minute).Job("send-digest", nil).Lane("bulk").Priority(1).MaxAttempts(2).RegisterAt(base))
	must(t, s.Every("digest", time.Minute).Job("send-digest", nil).Lane("urgent").Priority(8).MaxAttempts(6).RegisterAt(base.Add(2*time.Hour)))
	lane, pri, maxA := readScheduleOptions(t, db, q, "digest")
	wantTrue(t, lane == "urgent" && pri == 8 && maxA == 6, "got=%s/%d/%d", lane, pri, maxA)
	var nextRaw any
	must(t, db.QueryRow("SELECT next_run FROM "+q.schedulerSchedulesTable()+" WHERE id=$1", "digest").Scan(&nextRaw))
	nextRun := mustVal(query.ParseDBTime(nextRaw))(t)
	wantTrue(t, nextRun.UTC().Equal(base.Add(time.Minute).UTC()), "next_run=%s", nextRun)
	must(t, s.RunOnce(context.Background(), base.Add(time.Minute)))
	jobs := pendingJobs(t, q)
	wantEq(t, len(jobs), 1)
	checkTrue(t, jobs[0].Lane == "urgent" && jobs[0].Priority == 8 && jobs[0].MaxAttempts == 6, "job=%+v", jobs[0])
}

func TestDurableSchedulerMigratesScheduleOptionsColumns(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q := newDurableTestQueue(t, db)
	must(t, err2(db.Exec(`CREATE TABLE queue_scheduler_schedules (
		id TEXT PRIMARY KEY, job_type TEXT NOT NULL, payload TEXT NOT NULL,
		interval_ns BIGINT NOT NULL DEFAULT 0, cron_spec TEXT NOT NULL DEFAULT '',
		next_run DATETIME NOT NULL, updated_at DATETIME NOT NULL, version BIGINT NOT NULL DEFAULT 0)`)))
	_ = mustVal(NewDurableScheduler(q, DurableSchedulerConfig{}))(t)
	cols := scheduleTableColumns(t, db, q)
	for _, want := range []string{"lane", "priority", "max_attempts"} {
		_, ok := cols[want]
		checkTrue(t, ok, "missing column %q", want)
	}
	_ = mustVal(NewDurableScheduler(q, DurableSchedulerConfig{}))(t)
}

func runScheduledBulkLaneCase(t *testing.T, workerLane, ownerID string, window time.Duration) (int32, *DBQueue) {
	t.Helper()
	db := openDurableSchedulerDB(t)
	q := mustVal(NewDBQueue(db, WithWorkers(0), WithDBLaneWorkers(workerLane, 1)))(t)
	ctx, cancel := context.WithTimeout(context.Background(), window)
	defer cancel()
	var ran atomic.Int32
	q.RegisterHandler("reindex", func(context.Context, Job) error { ran.Add(1); return nil })
	q.Start(ctx)
	s := mustVal(NewDurableScheduler(q, DurableSchedulerConfig{OwnerID: ownerID, LeaseDuration: time.Minute}))(t)
	now := time.Now().UTC()
	must(t, s.Every("bulk-reindex", time.Minute).Job("reindex", nil).Lane("bulk").RegisterAt(now.Add(-time.Hour)))
	must(t, s.RunOnce(ctx, now))
	if workerLane == "bulk" {
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && ran.Load() == 0; time.Sleep(20 * time.Millisecond) {
		}
	} else {
		<-ctx.Done()
	}
	q.Close()
	return ran.Load(), q
}

func TestScheduledBulkLaneJobClaimedByBulkWorker(t *testing.T) {
	ran, _ := runScheduledBulkLaneCase(t, "bulk", "bulk-lane", 10*time.Second)
	wantEq(t, ran, int32(1), "bulk worker runs")
}

func TestScheduledBulkLaneJobNotClaimableByOtherLaneWorker(t *testing.T) {
	ran, q := runScheduledBulkLaneCase(t, "urgent", "no-bulk", 3*time.Second)
	wantEq(t, ran, int32(0), "urgent worker runs")
	stats := mustVal(q.Stats(context.Background()))(t)
	wantTrue(t, stats["pending"] >= 1, "pending=%d", stats["pending"])
}

func TestScheduleUserIDReachesErasure(t *testing.T) {
	ctx := context.Background()
	db := openDurableSchedulerDB(t)
	q := newDurableTestQueue(t, db)
	s := mustVal(NewDurableScheduler(q, DurableSchedulerConfig{OwnerID: "erase"}))(t)
	base := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	for _, u := range []string{"u1", "u2"} {
		must(t, s.Every("digest-"+u, time.Minute).Job("digest", map[string]string{"to": u + "@example.com"}).UserID(u).RegisterAt(base))
	}
	must(t, s.RunOnce(ctx, base.Add(time.Minute)))
	wantTrue(t, slices.Equal(sqltest.Column(t, db, "SELECT user_id FROM "+q.qt()+" ORDER BY user_id"), []string{"u1", "u2"}), "setup owners")
	_ = mustVal(framework.NewApp(framework.WithDB(db)).EraseUserData(ctx, "u1"))(t)
	checkTrue(t, slices.Equal(sqltest.Column(t, db, "SELECT user_id FROM "+q.qt()), []string{"u2"}), "remaining jobs")
	checkTrue(t, slices.Equal(sqltest.Column(t, db, "SELECT id FROM "+q.schedulerSchedulesTable()), []string{"digest-u2"}), "remaining schedules")
}

func TestOldScheduleTableGainsUserID(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q := newDurableTestQueue(t, db)
	must(t, err2(db.Exec(`CREATE TABLE `+q.schedulerSchedulesTable()+` (
		id TEXT PRIMARY KEY, job_type TEXT NOT NULL, payload TEXT NOT NULL,
		interval_ns BIGINT NOT NULL DEFAULT 0, cron_spec TEXT NOT NULL DEFAULT '',
		next_run DATETIME NOT NULL, updated_at DATETIME NOT NULL)`)))
	s := mustVal(NewDurableScheduler(q, DurableSchedulerConfig{}))(t)
	must(t, s.Every("digest", time.Minute).Job("digest", nil).UserID("u1").RegisterAt(time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)))
	checkTrue(t, slices.Equal(sqltest.Column(t, db, "SELECT user_id FROM "+q.schedulerSchedulesTable()), []string{"u1"}), "user_id")
}

func TestInMemoryScheduleCarriesUserID(t *testing.T) {
	rq := &recordQueue{}
	s := newTestSched(t, rq)
	base := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	must(t, s.Every(time.Minute).Job("digest", nil).UserID("u1").RegisterAt(base))
	s.dispatchDue(context.Background(), base.Add(time.Minute))
	jobs := rq.capturedJobs()
	wantTrue(t, len(jobs) == 1 && jobs[0].UserID == "u1", "jobs=%+v", jobs)
}

func TestSchedulerEraseSweepsFedDBQueue(t *testing.T) {
	ctx := context.Background()
	db, q := openDBQueue(t, 0)
	s := newTestSched(t, q)
	base := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	for _, u := range []string{"u1", "u2"} {
		must(t, s.Every(time.Minute).Job("digest", map[string]string{"to": u}).UserID(u).RegisterAt(base))
	}
	s.dispatchDue(ctx, base.Add(time.Minute))
	_ = mustVal(s.eraseUser(ctx, "u1", false))(t)
	var u1, u2 int
	must(t, db.QueryRow(`SELECT COALESCE(SUM(CASE WHEN user_id='u1' THEN 1 ELSE 0 END),0), COALESCE(SUM(CASE WHEN user_id='u2' THEN 1 ELSE 0 END),0) FROM queue_jobs`).Scan(&u1, &u2))
	wantTrue(t, u1 == 0 && u2 == 1, "u1=%d u2=%d", u1, u2)
}

func TestRedisStartNegativeIntervalPanics(t *testing.T) {
	defer func() { wantTrue(t, recover() != nil, "expected panic for negative interval") }()
	(&RedisQueue{}).Start(context.Background(), -time.Second)
}

func TestRedisStartZeroIntervalDoesNotPanic(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	(&RedisQueue{}).Start(ctx, 0)
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mustf(t testing.TB, err error, format string, args ...any) {
	t.Helper()
	if err != nil {
		t.Fatalf(format+": %v", append(args, err)...)
	}
}

func mustVal[T any](v T, err error) func(testing.TB) T {
	return func(t testing.TB) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func err2[T any](_ T, err error) error { return err }

func wantEq[T comparable](t testing.TB, got, want T, label ...string) {
	t.Helper()
	if got != want {
		if len(label) > 0 {
			t.Fatalf("%s = %v, want %v", label[0], got, want)
		}
		t.Fatalf("got %v, want %v", got, want)
	}
}

func checkEq[T comparable](t testing.TB, got, want T, label ...string) {
	t.Helper()
	if got != want {
		if len(label) > 0 {
			t.Errorf("%s = %v, want %v", label[0], got, want)
		} else {
			t.Errorf("got %v, want %v", got, want)
		}
	}
}

func wantErrIs(t testing.TB, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("err = %v, want %v", err, target)
	}
}

func wantTrue(t testing.TB, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

func checkTrue(t testing.TB, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Errorf(format, args...)
	}
}

func wantContains(t testing.TB, s, sub string) {
	t.Helper()
	if !strings.Contains(s, sub) {
		t.Fatalf("got %q, want substring %q", s, sub)
	}
}

func openMemQueueDB(t *testing.T) *sql.DB {
	t.Helper()
	return sqltest.OpenMemory(t)
}

func openQueueFileDB(t *testing.T, file string, busyTimeoutMS, maxConns int) *sql.DB {
	t.Helper()
	dsn := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), file)) +
		fmt.Sprintf("?_busy_timeout=%d&_journal_mode=WAL", busyTimeoutMS)
	db := mustVal(sql.Open("sqlite3", dsn))(t)
	db.SetMaxOpenConns(maxConns)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func newTestMemQueue(t *testing.T, workers int, opts ...MemoryQueueOption) *MemoryQueue {
	t.Helper()
	q := NewMemoryQueue(workers, opts...)
	t.Cleanup(func() { _ = q.Close() })
	return q
}

func userJob(id, user string) Job {
	return Job{ID: id, Type: "mail", UserID: user, Payload: json.RawMessage(`{"to":"` + user + `-secret"}`)}
}

func memHolds(q *MemoryQueue, s string) []string {
	var out []string
	q.pmu.Lock()
	for _, pj := range q.pending.items {
		if strings.Contains(string(pj.job.Payload), s) {
			out = append(out, "pending")
		}
	}
	q.pmu.Unlock()
	q.inflightMu.Lock()
	for _, j := range q.inflight {
		if strings.Contains(string(j.Payload), s) {
			out = append(out, "inflight")
		}
	}
	q.inflightMu.Unlock()
	q.deadMu.Lock()
	for _, d := range q.dead {
		if strings.Contains(string(d.job.Payload), s) {
			out = append(out, "dead")
		}
	}
	q.deadMu.Unlock()
	return out
}

type pauseCtx struct {
	context.Context
	arrived, release chan struct{}
	once             sync.Once
}

func (c *pauseCtx) Done() <-chan struct{} {
	c.once.Do(func() { close(c.arrived); <-c.release })
	return nil
}

func driveToFailure(t *testing.T, q Queue) string {
	t.Helper()
	ctx := context.Background()
	mustf(t, q.Enqueue(ctx, Job{Type: "x", Payload: json.RawMessage(`{}`), MaxAttempts: 1}), "enqueue")
	job := mustVal(q.Dequeue(ctx))(t)
	mustf(t, q.Nack(ctx, job), "nack")
	return job.ID
}

func awaitErr(t *testing.T, ch <-chan error, d time.Duration) (error, bool) {
	t.Helper()
	select {
	case err := <-ch:
		return err, true
	case <-time.After(d):
		return nil, false
	}
}

// A schema-qualified queue whose scheduler tables an earlier release named
// by cutting the whole schema.table+suffix string keeps using them after the
// upgrade, so its schedules still fire from the same rows.
func TestPG_SchedulerKeepsLegacySchemaQualifiedTables(t *testing.T) {
	t.Run("old name kept the schema", func(t *testing.T) { assertSchedulerKeepsLegacyTables(t, "lgy%09d") })
	// 40 bytes of schema push the old cut to a hash fallback with no dot in it,
	// so the old release created its tables through the search path.
	t.Run("old name lost the schema", func(t *testing.T) { assertSchedulerKeepsLegacyTables(t, "lgy%037d") })
}

func assertSchedulerKeepsLegacyTables(t *testing.T, schemaFormat string) {
	t.Helper()
	db := pgtest.DB(t)
	schema := fmt.Sprintf(schemaFormat, time.Now().UnixNano()%1_000_000_000)
	if _, err := db.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Exec("DROP SCHEMA " + schema + " CASCADE") })
	table := schema + "." + strings.Repeat("q", 45)
	cfg := DurableSchedulerConfig{OwnerID: "legacy", LeaseDuration: time.Minute}

	old, err := NewDBQueue(db, WithTable(table))
	if err != nil {
		t.Fatal(err)
	}
	if old.legacySchedulerName("_scheduler_schedules") == old.schedulerName("_scheduler_schedules") {
		t.Fatal("fixture does not reach a renamed scheduler table")
	}
	old.schedulerLegacy = allLegacySchedulerNames() // the names an earlier release created
	oldSched, err := NewDurableScheduler(old, cfg)
	if err != nil {
		t.Fatalf("old scheduler: %v", err)
	}
	base := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	if err := oldSched.Every("digest", time.Minute).Job("digest", nil).RegisterAt(base); err != nil {
		t.Fatalf("register: %v", err)
	}

	upgraded, err := NewDBQueue(db, WithTable(table))
	if err != nil {
		t.Fatal(err)
	}
	sched, err := NewDurableScheduler(upgraded, cfg)
	if err != nil {
		t.Fatalf("upgraded scheduler: %v", err)
	}
	if !upgraded.schedulerLegacy["_scheduler_schedules"] {
		t.Fatal("upgraded queue ignored the scheduler tables it already had")
	}
	if err := sched.RunOnce(context.Background(), base.Add(time.Minute+time.Microsecond)); err != nil {
		t.Fatalf("run: %v", err)
	}
	if jobs := pendingJobs(t, upgraded); len(jobs) != 1 {
		t.Fatalf("pending jobs = %d, want the schedule registered before the upgrade to fire once", len(jobs))
	}
}

func allLegacySchedulerNames() map[string]bool {
	m := map[string]bool{}
	for _, s := range schedulerSuffixes {
		m[s] = true
	}
	return m
}

// A schema-qualified queue short enough that its scheduler tables keep their
// names, but whose longer occurrence index names an earlier release cut from
// the whole schema.table+suffix string, keeps those indexes after the upgrade
// instead of building a second pair on the occurrence table.
func TestPG_SchedulerKeepsLegacyIndexNamesWhenTablesMatch(t *testing.T) {
	t.Run("old name kept the schema", func(t *testing.T) { assertSchedulerCopiesNoIndex(t, "lgy%09d") })
	t.Run("old name lost the schema", func(t *testing.T) { assertSchedulerCopiesNoIndex(t, "lgy%017d") })
}

func assertSchedulerCopiesNoIndex(t *testing.T, schemaFormat string) {
	t.Helper()
	db := pgtest.DB(t)
	schema := fmt.Sprintf(schemaFormat, time.Now().UnixNano()%1_000_000_000)
	if _, err := db.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Exec("DROP SCHEMA " + schema + " CASCADE") })
	table := schema + ".jobs" + strings.Repeat("j", 16)
	cfg := DurableSchedulerConfig{OwnerID: "legacy", LeaseDuration: time.Minute}

	old, err := NewDBQueue(db, WithTable(table))
	if err != nil {
		t.Fatal(err)
	}
	if old.legacySchedulerName("_scheduler_occurrences") != old.schedulerName("_scheduler_occurrences") ||
		old.legacySchedulerName("_scheduler_occurrences_schedule_job_idx") == old.schedulerName("_scheduler_occurrences_schedule_job_idx") {
		t.Fatal("fixture must keep the occurrence table name and rename its index")
	}
	old.schedulerLegacy = allLegacySchedulerNames()
	if _, err := NewDurableScheduler(old, cfg); err != nil {
		t.Fatalf("old scheduler: %v", err)
	}
	occurrences := strings.TrimPrefix(old.schedulerName("_scheduler_occurrences"), schema+".")
	count := func() int {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM pg_indexes WHERE schemaname = $1 AND tablename = $2`, schema, occurrences).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := count()

	upgraded, err := NewDBQueue(db, WithTable(table))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewDurableScheduler(upgraded, cfg); err != nil {
		t.Fatalf("upgraded scheduler: %v", err)
	}
	if after := count(); after != before {
		t.Fatalf("occurrence table indexes went from %d to %d after the upgrade, want no copies", before, after)
	}
}

// A schema-qualified queue whose indexes an earlier release named from the
// whole schema.table+suffix string keeps them after the upgrade instead of
// building a second copy of each.
func TestPG_QueueKeepsLegacySchemaQualifiedIndexes(t *testing.T) {
	db := pgtest.DB(t)
	schema := fmt.Sprintf("lgy%09d", time.Now().UnixNano()%1_000_000_000)
	if _, err := db.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Exec("DROP SCHEMA " + schema + " CASCADE") })
	base := strings.Repeat("q", 45)
	table := schema + "." + base
	old, err := NewDBQueue(db, WithTable(table))
	if err != nil {
		t.Fatal(err)
	}
	countIndexes := func() int {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM pg_indexes WHERE schemaname = $1 AND tablename = $2`, schema, base).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := countIndexes()
	for _, suffix := range []string{"_dequeue_idx", "_lane_idx", "_sequence_idx", "_unique_idx", "_sequence_claim_idx"} {
		cur, legacy := query.QuoteIndexName(old.indexName(suffix)), query.QuoteIndexName(legacyIndexName(table, suffix))
		if cur == legacy {
			t.Fatalf("fixture does not reach a renamed index for %s", suffix)
		}
		if _, err := db.Exec(fmt.Sprintf("ALTER INDEX %s.%s RENAME TO %s", query.QuoteFolded(schema), cur, legacy)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := NewDBQueue(db, WithTable(table)); err != nil {
		t.Fatal(err)
	}
	if after := countIndexes(); after != before {
		t.Fatalf("indexes on the queue table went from %d to %d after the upgrade, want no copies", before, after)
	}
}

// A queue with no schema, or one whose names fit, has one naming, so the
// legacy probe never applies.
func TestLegacySchedulerNameMatchesWhenUnqualified(t *testing.T) {
	for _, table := range []string{strings.Repeat("q", 45), strings.Repeat("q", 63), "s.short"} {
		q := &DBQueue{table: table, dialect: dialectPostgres}
		for _, suffix := range schedulerSuffixes {
			if got, legacy := q.schedulerName(suffix), q.legacySchedulerName(suffix); got != legacy {
				t.Errorf("table %q suffix %s: schedulerName %q != legacy %q", table, suffix, got, legacy)
			}
		}
	}
}

// resumingPromoter lets a stalled promoter resume once, right before Reclaim
// moves the promote record.
type resumingPromoter struct {
	*mockRedis
	noScripts
	resume func()
}

func (r *resumingPromoter) MoveIfEqual(ctx context.Context, key, field, expect, list, value string) (bool, error) {
	r.wake()
	return r.mockRedis.MoveIfEqual(ctx, key, field, expect, list, value)
}

func (r *resumingPromoter) wake() {
	if resume := r.resume; resume != nil {
		r.resume = nil
		resume()
	}
}

// resumingAfterScan resumes it earlier, once Reclaim has read the record.
type resumingAfterScan struct{ *resumingPromoter }

func (r resumingAfterScan) LRange(ctx context.Context, key string, start, stop int64) ([]string, error) {
	if key == "jobs" {
		r.wake()
	}
	return r.resumingPromoter.LRange(ctx, key, start, stop)
}

const stalledRec, stalledJob = "1:promote:stalled", `{"id":"d1","type":"send"}`

func reclaimWithStalledPromoter(t *testing.T, r *mockRedis, client RedisClient) {
	t.Helper()
	ctx := context.Background()
	if err := r.HSet(ctx, "jobs:popped", stalledRec, stalledJob); err != nil {
		t.Fatal(err)
	}
	q := NewRedisQueue(client, "jobs")
	q.SetVisibilityTimeout(time.Minute)
	t.Cleanup(func() { _ = q.Close() })
	if _, err := q.Reclaim(ctx); err != nil {
		t.Fatalf("Reclaim: %v", err)
	}
	if len(r.lists["jobs"])+len(r.lists["jobs:delayed"])+len(r.hashes["jobs:popped"]) == 0 {
		t.Fatal("Reclaim and the promoter left no copy of the job")
	}
}

func TestRedisReclaimKeepsAJobItsPromoterClaimsLate(t *testing.T) {
	ctx := context.Background()
	r := newMockRedis()
	if err := r.LPush(ctx, "jobs:delayed", stalledJob); err != nil {
		t.Fatal(err)
	}
	client := &resumingPromoter{mockRedis: r}
	client.resume = func() {
		if n, _ := r.LRem(ctx, "jobs:delayed", 1, stalledJob); n == 1 {
			_ = r.LPush(ctx, "jobs", stalledJob)
		}
		_ = r.HDel(ctx, "jobs:popped", stalledRec)
	}
	reclaimWithStalledPromoter(t, r, client)
}

func TestRedisReclaimKeepsAJobItsPromoterPutBack(t *testing.T) {
	ctx := context.Background()
	r := newMockRedis()
	promoter := NewRedisQueue(&resumingPromoter{mockRedis: r}, "jobs")
	t.Cleanup(func() { _ = promoter.Close() })
	client := resumingAfterScan{&resumingPromoter{mockRedis: r}}
	client.resume = func() {
		_ = promoter.rollbackDelayedPromote(ctx, stalledRec, stalledJob, errors.New("push failed"))
	}
	reclaimWithStalledPromoter(t, r, client)
}

func TestRedisReclaimDeadLettersExhausted(t *testing.T) {
	ctx := context.Background()
	r := newMockRedis()
	clock := newFakeClock()
	q := NewRedisQueue(r, "jobs")
	q.SetVisibilityTimeout(time.Minute)
	q.now = clock.Now
	t.Cleanup(func() { _ = q.Close() })

	if err := q.Enqueue(ctx, Job{ID: "final", Type: "send", MaxAttempts: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Dequeue(ctx); err != nil {
		t.Fatal(err)
	}
	clock.Advance(2 * time.Minute)
	n, err := q.Reclaim(ctx)
	if err != nil || n != 1 {
		t.Fatalf("Reclaim = %d, %v; want 1, nil", n, err)
	}
	if _, err := q.Dequeue(ctx); !errors.Is(err, ErrNoJob) {
		t.Fatalf("exhausted job was re-delivered after Reclaim: %v", err)
	}
	assertDeadLetterID(t, q, "final")
}

func TestRedisReclaimDeadLettersPastMaxAge(t *testing.T) {
	ctx := context.Background()
	r := newMockRedis()
	clock := newFakeClock()
	q := NewRedisQueue(r, "jobs")
	q.SetVisibilityTimeout(2 * time.Minute)
	q.now = clock.Now
	t.Cleanup(func() { _ = q.Close() })

	if err := q.Enqueue(ctx, Job{ID: "otp", Type: "send", MaxAttempts: 10, MaxAge: time.Minute}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Dequeue(ctx); err != nil {
		t.Fatal(err)
	}
	clock.Advance(5 * time.Minute)
	n, err := q.Reclaim(ctx)
	if err != nil || n != 1 {
		t.Fatalf("Reclaim = %d, %v; want 1, nil", n, err)
	}
	if _, err := q.Dequeue(ctx); !errors.Is(err, ErrNoJob) {
		t.Fatalf("MaxAge-expired job was re-delivered after Reclaim: %v", err)
	}
	assertDeadLetterID(t, q, "otp")
}

func assertDeadLetterID(t *testing.T, q *RedisQueue, wantID string) {
	t.Helper()
	dead, err := q.ListJobs(context.Background(), "failed", 10, 0)
	if err != nil || len(dead) != 1 || dead[0].ID != wantID {
		t.Fatalf("dead-letter jobs = %+v, %v; want [%s]", dead, err, wantID)
	}
}

type failOnceHSetRedis struct {
	RedisClient
	failed bool
}

func (f *failOnceHSetRedis) HSet(ctx context.Context, key string, values ...any) error {
	if !f.failed {
		f.failed = true
		return errors.New("hset transient failure")
	}
	return f.RedisClient.HSet(ctx, key, values...)
}

func TestRedisDequeueDeadLettersRetryPastMaxAge(t *testing.T) {
	ctx := context.Background()
	r := newMockRedis()
	clock := newFakeClock()
	q := NewRedisQueue(r, "jobs")
	q.now = clock.Now
	t.Cleanup(func() { _ = q.Close() })

	raw, err := json.Marshal(Job{
		ID: "stale-retry", Type: "send", Attempts: 1, MaxAttempts: 5,
		MaxAge: time.Minute, CreatedAt: clock.Now().Add(-5 * time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.LPush(ctx, "jobs", string(raw)); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Dequeue(ctx); !errors.Is(err, ErrNoJob) {
		t.Fatalf("Dequeue = %v, want ErrNoJob", err)
	}
	assertDeadLetterID(t, q, "stale-retry")
}

func TestRedisDequeueFailedHSetRestoresUnbumpedJob(t *testing.T) {
	ctx := context.Background()
	r := newMockRedis()
	backend := &failOnceHSetRedis{RedisClient: r}
	q := NewRedisQueue(backend, "jobs")
	t.Cleanup(func() { _ = q.Close() })

	if err := q.Enqueue(ctx, Job{ID: "j1", Type: "send", MaxAttempts: 2}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Dequeue(ctx); err == nil {
		t.Fatal("first Dequeue should fail on transient HSet error")
	}
	got, err := q.Dequeue(ctx)
	if err != nil {
		t.Fatalf("second Dequeue failed: %v", err)
	}
	if got.Attempts != 1 {
		t.Fatalf("restored job burned an attempt: Attempts = %d, want 1", got.Attempts)
	}
}

type scriptlessRacePromoteRedis struct {
	*mockRedis
	noScripts
	lpushBeforeLRem bool
	sawLRem         bool
}

func (s *scriptlessRacePromoteRedis) LRem(ctx context.Context, key string, count int64, value any) (int64, error) {
	s.sawLRem = true
	return s.mockRedis.LRem(ctx, key, count, value)
}

func (s *scriptlessRacePromoteRedis) LPush(ctx context.Context, key string, values ...any) error {
	if key == "jobs" && !s.sawLRem {
		s.lpushBeforeLRem = true
	}
	return s.mockRedis.LPush(ctx, key, values...)
}

func TestRedisPromoteDueScriptlessClaimsBeforePush(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock()
	r := &scriptlessRacePromoteRedis{mockRedis: newMockRedis()}
	q := NewRedisQueue(r, "jobs")
	q.now = clock.Now
	t.Cleanup(func() { _ = q.Close() })

	if err := q.Enqueue(ctx, Job{ID: "delayed-1", Type: "send", ScheduledAt: clock.Now().Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	clock.Advance(2 * time.Minute)
	got, err := q.Dequeue(ctx)
	if err != nil {
		t.Fatalf("Dequeue: %v", err)
	}
	if got.ID != "delayed-1" {
		t.Fatalf("got job %q, want delayed-1", got.ID)
	}
	if r.lpushBeforeLRem {
		t.Fatal("scriptless promoteDue called LPush before claiming via LRem")
	}
}

func TestPostgresSchemaQualifiedQueueNamesStayInSchema(t *testing.T) {
	schema := "tenant_alpha_workspace"
	for _, baseLen := range []int{10, 45, 63} {
		table := schema + "." + strings.Repeat("q", baseLen)
		q := &DBQueue{table: table, dialect: dialectPostgres}
		seen := map[string]bool{}
		for _, suffix := range append([]string{"_dequeue_idx", "_unique_idx"}, schedulerSuffixes...) {
			got := q.schedulerName(suffix)
			if !strings.HasPrefix(got, schema+".") {
				t.Fatalf("len=%d suffix=%s: %q lost schema prefix %q", baseLen, suffix, got, schema)
			}
			base := strings.TrimPrefix(got, schema+".")
			if len(base) > maxIdentLen {
				t.Errorf("len=%d suffix=%s: base %q exceeds %d bytes", baseLen, suffix, base, maxIdentLen)
			}
			if seen[base] {
				t.Errorf("len=%d suffix=%s: duplicate base %q", baseLen, suffix, base)
			}
			seen[base] = true
		}
		if idx := q.indexName("_dequeue_idx"); !strings.HasPrefix(idx, schema+".") || len(strings.TrimPrefix(idx, schema+".")) > maxIdentLen {
			t.Errorf("len=%d indexName = %q, want schema prefix and base <= %d", baseLen, idx, maxIdentLen)
		}
	}
}

type lostRaceTrackPopRedis struct {
	*mockRedis
	noScripts
	pushedMain bool
}

func (r *lostRaceTrackPopRedis) LRem(ctx context.Context, key string, count int64, value any) (int64, error) {
	if key == "jobs:delayed" {
		return 0, nil
	}
	return r.mockRedis.LRem(ctx, key, count, value)
}

func (r *lostRaceTrackPopRedis) LPush(ctx context.Context, key string, values ...any) error {
	if key == "jobs" {
		r.pushedMain = true
	}
	return r.mockRedis.LPush(ctx, key, values...)
}

func TestRedisPromoteDueScriptlessLostRaceCleansOwnPopRecord(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock()
	r := &lostRaceTrackPopRedis{mockRedis: newMockRedis()}
	q := NewRedisQueue(r, "jobs")
	q.now = clock.Now
	t.Cleanup(func() { _ = q.Close() })

	// Pre-existing winner's pop record must stay untouched when a losing racer clears its own.
	if err := r.HSet(ctx, "jobs:popped", "winner:promote:keep", "winner-raw"); err != nil {
		t.Fatal(err)
	}
	if err := q.Enqueue(ctx, Job{ID: "d1", Type: "send", ScheduledAt: clock.Now().Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	clock.Advance(2 * time.Minute)
	if _, err := q.Dequeue(ctx); !errors.Is(err, ErrNoJob) {
		t.Fatalf("Dequeue = %v, want ErrNoJob", err)
	}
	if r.pushedMain {
		t.Fatal("lost race pushed duplicate onto main queue")
	}
	if len(r.hashes["jobs:popped"]) != 1 || r.hashes["jobs:popped"]["winner:promote:keep"] != "winner-raw" {
		t.Fatalf("poppedQueue = %v, want only winner record kept", r.hashes["jobs:popped"])
	}
}

type crashBeforeLRemRedis struct {
	*mockRedis
	noScripts
}

func (r *crashBeforeLRemRedis) LRem(ctx context.Context, key string, count int64, value any) (int64, error) {
	if key == "jobs:delayed" {
		panic("process died before LRem")
	}
	return r.mockRedis.LRem(ctx, key, count, value)
}

func TestRedisPromoteCrashBeforeLRemReclaimDeduplicatesDelayed(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock()
	r := newMockRedis()
	q := NewRedisQueue(&crashBeforeLRemRedis{mockRedis: r}, "jobs")
	q.SetVisibilityTimeout(time.Minute)
	q.now = clock.Now
	t.Cleanup(func() { _ = q.Close() })

	if err := q.Enqueue(ctx, Job{ID: "pre-lrem", Type: "send", ScheduledAt: clock.Now().Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	clock.Advance(2 * time.Minute)
	func() {
		defer func() { _ = recover() }()
		_ = q.promoteDue(ctx)
	}()
	if len(r.lists["jobs:delayed"]) != 1 || len(r.hashes["jobs:popped"]) != 1 {
		t.Fatalf("after crash before LRem: delayed=%d popped=%d, want 1 and 1",
			len(r.lists["jobs:delayed"]), len(r.hashes["jobs:popped"]))
	}
	reclaimer := NewRedisQueue(r, "jobs")
	reclaimer.SetVisibilityTimeout(time.Minute)
	reclaimer.now = func() time.Time { return clock.Now().Add(5 * time.Minute) }
	t.Cleanup(func() { _ = reclaimer.Close() })
	n, err := reclaimer.Reclaim(ctx)
	if err != nil || n != 1 {
		t.Fatalf("Reclaim = %d, %v; want 1, nil", n, err)
	}
	if len(r.lists["jobs:delayed"]) != 0 || len(r.lists["jobs"]) != 1 || len(r.hashes["jobs:popped"]) != 0 {
		t.Fatalf("after Reclaim: delayed=%d main=%d popped=%d; want 0, 1, 0",
			len(r.lists["jobs:delayed"]), len(r.lists["jobs"]), len(r.hashes["jobs:popped"]))
	}
}

type appliedThenCanceledLRemRedis struct {
	*mockRedis
	noScripts
}

func (r *appliedThenCanceledLRemRedis) LRem(ctx context.Context, key string, count int64, value any) (int64, error) {
	if key == "jobs:delayed" {
		_, _ = r.mockRedis.LRem(ctx, key, count, value)
		return 0, context.Canceled
	}
	return r.mockRedis.LRem(ctx, key, count, value)
}

func TestRedisPromoteCanceledAfterLRemAppliedIsRecovered(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock()
	r := newMockRedis()
	q := NewRedisQueue(&appliedThenCanceledLRemRedis{mockRedis: r}, "jobs")
	q.SetVisibilityTimeout(time.Minute)
	q.now = clock.Now
	t.Cleanup(func() { _ = q.Close() })

	if err := q.Enqueue(ctx, Job{ID: "after-lrem", Type: "send", ScheduledAt: clock.Now().Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	clock.Advance(2 * time.Minute)
	if err := q.promoteDue(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("promoteDue = %v, want context.Canceled", err)
	}
	if len(r.lists["jobs:delayed"]) != 0 || len(r.hashes["jobs:popped"]) != 1 {
		t.Fatalf("after applied-then-canceled LRem: delayed=%d popped=%d, want 0 and 1",
			len(r.lists["jobs:delayed"]), len(r.hashes["jobs:popped"]))
	}
	reclaimer := NewRedisQueue(r, "jobs")
	reclaimer.SetVisibilityTimeout(time.Minute)
	reclaimer.now = func() time.Time { return clock.Now().Add(5 * time.Minute) }
	t.Cleanup(func() { _ = reclaimer.Close() })
	if n, err := reclaimer.Reclaim(ctx); err != nil || n != 1 {
		t.Fatalf("Reclaim = %d, %v; want 1, nil", n, err)
	}
	got, err := reclaimer.Dequeue(ctx)
	if err != nil || got.ID != "after-lrem" {
		t.Fatalf("recovered job = %q, %v; want after-lrem", got.ID, err)
	}
}

type cancelAfterPushPromoteRedis struct {
	*mockRedis
	noScripts
	cancel context.CancelFunc
}

func (r *cancelAfterPushPromoteRedis) LPush(ctx context.Context, key string, values ...any) error {
	err := r.mockRedis.LPush(ctx, key, values...)
	if err == nil && key == "jobs" && r.cancel != nil {
		r.cancel()
	}
	return err
}

func (r *cancelAfterPushPromoteRedis) HDel(ctx context.Context, key string, fields ...string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return r.mockRedis.HDel(ctx, key, fields...)
}

func TestRedisPromoteDueScriptlessCanceledCtxStillSettlesPopped(t *testing.T) {
	clock := newFakeClock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := &cancelAfterPushPromoteRedis{mockRedis: newMockRedis(), cancel: cancel}
	q := NewRedisQueue(r, "jobs")
	q.SetVisibilityTimeout(time.Minute)
	q.now = clock.Now
	t.Cleanup(func() { _ = q.Close() })

	if err := q.Enqueue(context.Background(), Job{ID: "d2", Type: "send", ScheduledAt: clock.Now().Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	clock.Advance(2 * time.Minute)
	if err := q.promoteDue(ctx); err != nil {
		t.Fatalf("promoteDue with ctx canceled after LPush = %v, want nil", err)
	}
	if len(r.hashes["jobs:popped"]) != 0 {
		t.Fatalf("poppedQueue retained %d entries after canceled-ctx settle, want 0", len(r.hashes["jobs:popped"]))
	}
	clock.Advance(5 * time.Minute)
	n, err := q.Reclaim(context.Background())
	if err != nil || n != 0 {
		t.Fatalf("Reclaim = %d, %v; want 0, nil (no duplicate)", n, err)
	}
}

type failOncePoppedHDelRedis struct {
	*mockRedis
	noScripts
	failed bool
}

func (r *failOncePoppedHDelRedis) HDel(ctx context.Context, key string, fields ...string) error {
	if key == "jobs:popped" && !r.failed {
		r.failed = true
		return errors.New("hdel failed")
	}
	return r.mockRedis.HDel(ctx, key, fields...)
}

func TestRedisPromoteDueScriptlessSurfacesHDelErrorAndReclaimSkipsClaimed(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock()
	r := &failOncePoppedHDelRedis{mockRedis: newMockRedis()}
	q := NewRedisQueue(r, "jobs")
	q.SetVisibilityTimeout(time.Hour)
	q.now = clock.Now
	t.Cleanup(func() { _ = q.Close() })

	if err := q.Enqueue(ctx, Job{ID: "d3", Type: "send", ScheduledAt: clock.Now().Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	clock.Advance(2 * time.Minute)
	if err := q.promoteDue(ctx); err == nil {
		t.Fatal("promoteDue silently ignored HDel failure")
	}
	// Another worker dequeues the already-pushed job before the stale promote record ages out.
	clock.Advance(30 * time.Minute)
	if _, err := q.Dequeue(ctx); err != nil {
		t.Fatalf("Dequeue promoted job: %v", err)
	}
	// Promote record is now past visibility timeout while processing entry is still live.
	clock.Advance(45 * time.Minute)
	n, err := q.Reclaim(ctx)
	if err != nil || n != 0 {
		t.Fatalf("Reclaim = %d, %v; want 0 (already in processingQueue)", n, err)
	}
	if len(r.hashes["jobs:popped"]) != 0 || len(r.lists["jobs"]) != 0 {
		t.Fatalf("stale promote record not cleaned cleanly: popped=%d main=%d",
			len(r.hashes["jobs:popped"]), len(r.lists["jobs"]))
	}
}

func TestRedisReclaimSkipsPromoteRecordAlreadyWaitingInMainQueue(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock()
	r := &failOncePoppedHDelRedis{mockRedis: newMockRedis()}
	q := NewRedisQueue(r, "jobs")
	q.SetVisibilityTimeout(time.Minute)
	q.now = clock.Now
	t.Cleanup(func() { _ = q.Close() })

	if err := q.Enqueue(ctx, Job{ID: "waiting-main", Type: "send", ScheduledAt: clock.Now().Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	clock.Advance(2 * time.Minute)
	if err := q.promoteDue(ctx); err == nil {
		t.Fatal("promoteDue silently ignored HDel failure")
	}
	// Job is now sitting in main queue (not yet dequeued), with stale :promote: record in poppedQueue.
	if len(r.lists["jobs"]) != 1 || len(r.hashes["jobs:popped"]) != 1 {
		t.Fatalf("before Reclaim: main=%d popped=%d, want 1 and 1", len(r.lists["jobs"]), len(r.hashes["jobs:popped"]))
	}
	clock.Advance(5 * time.Minute)
	n, err := q.Reclaim(ctx)
	if err != nil || n != 0 {
		t.Fatalf("Reclaim = %d, %v; want 0, nil (must not duplicate queued job)", n, err)
	}
	if len(r.lists["jobs"]) != 1 || len(r.hashes["jobs:popped"]) != 0 || len(r.lists["jobs:delayed"]) != 0 {
		t.Fatalf("after Reclaim: main=%d popped=%d delayed=%d; want 1, 0, 0",
			len(r.lists["jobs"]), len(r.hashes["jobs:popped"]), len(r.lists["jobs:delayed"]))
	}
}

func TestRedisReclaimDropQueuedPromotePreservesSecondDelayedCopy(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock()
	r := newMockRedis()
	q := NewRedisQueue(r, "jobs")
	q.SetVisibilityTimeout(time.Minute)
	q.now = clock.Now
	t.Cleanup(func() { _ = q.Close() })

	raw, err := json.Marshal(Job{ID: "dup-delayed", Type: "send", MaxAttempts: 3, ScheduledAt: clock.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	// One copy already promoted onto queueName with a stale :promote: record,
	// plus a second identical copy still scheduled in delayedQueue.
	if err := r.LPush(ctx, "jobs", string(raw)); err != nil {
		t.Fatal(err)
	}
	if err := r.LPush(ctx, "jobs:delayed", string(raw)); err != nil {
		t.Fatal(err)
	}
	staleRec := strconv.FormatInt(clock.Now().Add(-5*time.Minute).UnixNano(), 10) + ":promote:stale"
	if err := r.HSet(ctx, "jobs:popped", staleRec, string(raw)); err != nil {
		t.Fatal(err)
	}

	n, err := q.Reclaim(ctx)
	if err != nil || n != 0 {
		t.Fatalf("Reclaim = %d, %v; want 0, nil", n, err)
	}
	if len(r.hashes["jobs:popped"]) != 0 || len(r.lists["jobs"]) != 1 || len(r.lists["jobs:delayed"]) != 1 {
		t.Fatalf("after Reclaim: popped=%d main=%d delayed=%d; want 0, 1, 1",
			len(r.hashes["jobs:popped"]), len(r.lists["jobs"]), len(r.lists["jobs:delayed"]))
	}
}

func TestSQLiteQueueKeepsReleasedIndexNames(t *testing.T) {
	db := sqltest.OpenMemory(t)
	base := strings.Repeat("q", 45)
	if _, err := NewDBQueue(db, WithTable("main."+base)); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name = $1 AND sql IS NOT NULL ORDER BY name`, base)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		got = append(got, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{
		base[:30] + "_ca59986d_sequence_claim_idx", // cut and hashed over "main."+base
		base + "_dequeue_idx",
		base + "_lane_idx",
		base + "_sequence_idx",
		base + "_unique_idx",
	}
	if !slices.Equal(got, want) {
		t.Errorf("index names = %q, want the ones earlier releases created, %q", got, want)
	}
}

func TestQueueOptionsAndErrorsAnswerTheirEdges(t *testing.T) {
	wantTrue(t, Permanent(nil) == ErrPermanent, "Permanent(nil) is not ErrPermanent itself")
	wantEq(t, (&RetryAfterError{Delay: 90 * time.Second}).Error(), "queue: retry after 1m30s")
	wantEq(t, scrubErr(nil), "")
	scrubbed := scrubErr(errors.New("lost\x1b[2Jline"))
	wantTrue(t, !strings.Contains(scrubbed, "\x1b") && strings.HasPrefix(scrubbed, "lost") && strings.HasSuffix(scrubbed, "line"), "scrubErr = %q", scrubbed)
	wantEq(t, mustVal(intReply(int64(3)))(t)+mustVal(intReply(4))(t), 7)
	wantContains(t, err2(intReply("3")).Error(), "replied string, want an integer")
	early, late := time.Unix(100, 0), time.Unix(200, 0)
	wantTrue(t, earliestTime(early, late).Equal(early) && earliestTime(late, early).Equal(early), "earliestTime did not pick %v", early)
	wantTrue(t, !isDuplicateColumnErr(nil) && isDuplicateColumnErr(errors.New("Duplicate column name: lane")), "isDuplicateColumnErr misread nil or a duplicate")

	for name, option := range map[string]func(){
		"memory lane with no workers": func() { WithLaneWorkers("high", 0) },
		"memory lane with no name":    func() { WithLaneWorkers("", 1) },
		"db lane with no workers":     func() { WithDBLaneWorkers("high", 0) },
		"db lane with no name":        func() { WithDBLaneWorkers("", 1) },
	} {
		func() {
			defer func() { wantTrue(t, recover() != nil, "%s did not panic", name) }()
			option()
		}()
	}

	mem := NewMemoryQueue(0, WithLogger(nil))
	wantTrue(t, mem.logger == slog.Default(), "WithLogger(nil) left the memory queue without the default logger")
	db := mustVal(NewDBQueue(sqltest.OpenMemory(t), WithWorkers(0), WithDBLogger(nil)))(t)
	wantTrue(t, db.logger == slog.Default(), "WithDBLogger(nil) left the DB queue without the default logger")
	quiet := NewSchedulerWithLogger(mem, nil)
	plain := NewInMemoryScheduler(mem, db)
	wantTrue(t, quiet.logger == slog.Default() && len(quiet.queues) == 1 && len(plain.queues) == 2, "schedulers hold %d and %d queues", len(quiet.queues), len(plain.queues))
	must(t, errors.Join(quiet.Close(), plain.Close(), db.Close(), mem.Close()))
}
