package queue

import (
	"context"
	"errors"
	"os"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/core/deploy/deploytest"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/reexectest"
)

func TestMemoryQueueDeployShape(t *testing.T) {
	deploytest.Run(t, NewMemoryQueue(1), deploytest.Grid(
		[]string{deploytest.Warn},
		[]string{deploytest.Refuse},
		[]string{deploytest.Refuse, deploytest.Warn},
	))
}

func TestMemoryNonPositiveHandlerTimeoutKeepsDefault(t *testing.T) {
	for _, d := range []time.Duration{0, -time.Second} {
		q := newTestMemQueue(t, 0, WithHandlerTimeout(d))
		checkEq(t, q.handlerTimeout, defaultHandlerTimeout, "handlerTimeout")
		release, done := make(chan struct{}), make(chan error, 1)
		go func() {
			done <- q.awaitHandler(context.Background(), func(ctx context.Context, _ Job) error {
				<-release
				return ctx.Err()
			}, Job{Type: "t"})
		}()
		close(release)
		checkEq(t, <-done, nil, "handler err")
	}
}

func TestEraseRemovesMemoryJobs(t *testing.T) {
	ctx := context.Background()
	q := newTestMemQueue(t, 0)
	dead := userJob("d1", "u1")
	dead.MaxAttempts = 1
	must(t, q.Enqueue(ctx, dead))
	must(t, q.Nack(ctx, mustVal(q.Dequeue(ctx))(t)))
	must(t, q.Enqueue(ctx, userJob("i1", "u1")))
	_ = mustVal(q.Dequeue(ctx))(t)
	later, keyed := userJob("l1", "u1"), userJob("k1", "u1")
	later.ScheduledAt, keyed.UniqueKey = time.Now().Add(time.Hour), "digest-u1"
	for _, j := range []Job{userJob("p1", "u1"), userJob("p2", "u2"), later, keyed} {
		must(t, q.Enqueue(ctx, j))
	}
	wantEq(t, len(memHolds(q, "u1-secret")), 5, "setup u1 holds")
	app := eraseQueueApp(t)
	dry := mustVal(app.EraseUserData(ctx, "u1", framework.WithEraseDryRun()))(t)
	wantEq(t, len(memHolds(q, "u1-secret")), 5, "dry run kept u1")
	rep := mustVal(app.EraseUserData(ctx, "u1"))(t)
	checkEq(t, len(memHolds(q, "u1-secret")), 0, "u1 erased")
	u2 := memHolds(q, "u2-secret")
	checkTrue(t, len(u2) == 1 && u2[0] == "pending", "u2 kept pending: %v", u2)
	again := userJob("k2", "u1")
	again.UniqueKey = "digest-u1"
	checkTrue(t, !errors.Is(q.Enqueue(ctx, again), ErrDuplicateJob), "unique key freed")
	got, ok := storeResult(rep, q.eraserName())
	want, _ := storeResult(dry, q.eraserName())
	checkTrue(t, ok && got.RowsAffected == 5 && want.RowsAffected == 5, "stores=%+v dry=%+v", rep.Stores, dry.Stores)
}

func TestEraseDropsInMemorySchedules(t *testing.T) {
	ctx, rq := context.Background(), &recordQueue{}
	sched := NewScheduler(rq)
	t.Cleanup(func() { _ = sched.Close() })
	base := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	for _, u := range []string{"u1", "u2"} {
		must(t, sched.Every(time.Minute).Job("digest", map[string]string{"to": u}).UserID(u).RegisterAt(base))
	}
	_ = mustVal(eraseQueueApp(t).EraseUserData(ctx, "u1"))(t)
	sched.dispatchDue(ctx, base.Add(time.Minute))
	jobs := rq.capturedJobs()
	wantTrue(t, len(jobs) == 1 && jobs[0].UserID == "u2", "fired=%+v", jobs)
}

func TestEraseRunsSchedulerBeforeQueue(t *testing.T) {
	ctx := context.Background()
	q := newTestMemQueue(t, 0)
	sched := NewScheduler(q)
	t.Cleanup(func() { _ = sched.Close() })
	base := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	must(t, sched.Every(time.Minute).Job("digest", map[string]string{"to": "u1-secret"}).UserID("u1").RegisterAt(base))
	_, unregister := datexport.RegisterStoreEraser(datexport.StoreEraser{
		Name: "queue_n_tick", Source: "test",
		Erase: func(ctx context.Context, _ string, _ bool) (int, error) {
			sched.dispatchDue(ctx, base.Add(time.Minute))
			return 0, nil
		},
	})
	t.Cleanup(unregister)
	_ = mustVal(eraseQueueApp(t).EraseUserData(ctx, "u1"))(t)
	checkEq(t, len(memHolds(q, "u1-secret")), 0, "u1 erased despite mid-tick")
}

func TestSameNameRedisQueuesBothErased(t *testing.T) {
	ctx := context.Background()
	r1, r2 := newMockRedis(), newMockRedis()
	q1, q2 := NewRedisQueue(r1, "twin-q"), NewRedisQueue(r2, "twin-q")
	t.Cleanup(func() { _ = q1.Close(); _ = q2.Close() })
	for _, q := range []*RedisQueue{q1, q2} {
		must(t, q.Enqueue(ctx, userJob("j", "u1")))
	}
	_ = mustVal(eraseQueueApp(t).EraseUserData(ctx, "u1"))(t)
	for i, r := range []*mockRedis{r1, r2} {
		checkEq(t, len(redisHolds(r, "u1-secret")), 0, "server "+strconv.Itoa(i+1))
	}
}

func TestCloseUnregistersMemoryStores(t *testing.T) {
	q := NewMemoryQueue(0)
	s := NewScheduler(q)
	names := []string{q.eraserName(), s.eraserName()}
	for _, n := range names {
		wantTrue(t, storeRegistered(n), "%s not registered", n)
	}
	must(t, s.Close())
	must(t, q.Close())
	for _, n := range names {
		checkTrue(t, !storeRegistered(n), "%s still registered", n)
	}
}

func TestEraseHoldsMemoryQueueStill(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name     string
		attempts int
		setup    func(*MemoryQueue) Job
		move     func(*MemoryQueue, Job) error
	}{
		{"nack", 3, func(q *MemoryQueue) Job { j, _ := q.Dequeue(ctx); return j }, func(q *MemoryQueue, j Job) error { return q.Nack(ctx, j) }},
		{"replay", 1, func(q *MemoryQueue) Job { j, _ := q.Dequeue(ctx); _ = q.Nack(ctx, j); return j }, func(q *MemoryQueue, j Job) error { return q.Replay(ctx, j.ID) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q := newTestMemQueue(t, 0)
			victim := userJob("v1", "u1")
			victim.MaxAttempts = tc.attempts
			must(t, q.Enqueue(ctx, victim))
			j, moved := tc.setup(q), make(chan error, 1)
			q.eraseScanned = func() {
				go func() { moved <- tc.move(q, j) }()
				if err, ok := awaitErr(t, moved, 200*time.Millisecond); ok {
					moved <- err
				}
			}
			_ = mustVal(q.eraseUser(ctx, "u1", false))(t)
			mustf(t, <-moved, "%s", tc.name)
			checkEq(t, len(memHolds(q, "u1-secret")), 0, tc.name+" survived")
		})
	}
}

func TestEraseWaitsForMoveInTransit(t *testing.T) {
	for _, name := range []string{"nack", "replay"} {
		t.Run(name, func(t *testing.T) {
			q := newTestMemQueue(t, 0)
			victim := userJob("v1", "u1")
			victim.MaxAttempts = 3
			if name == "replay" {
				victim.MaxAttempts = 1
			}
			must(t, q.Enqueue(context.Background(), victim))
			j := mustVal(q.Dequeue(context.Background()))(t)
			if name == "replay" {
				_ = q.Nack(context.Background(), j)
			}
			pctx := &pauseCtx{Context: context.Background(), arrived: make(chan struct{}), release: make(chan struct{})}
			moved, erased := make(chan error, 1), make(chan error, 1)
			go func() {
				if name == "replay" {
					moved <- q.Replay(pctx, j.ID)
				} else {
					moved <- q.Nack(pctx, j)
				}
			}()
			<-pctx.arrived
			go func() { _, err := q.eraseUser(context.Background(), "u1", false); erased <- err }()
			if err, ok := awaitErr(t, erased, 200*time.Millisecond); ok {
				erased <- err
			}
			close(pctx.release)
			mustf(t, <-moved, "%s", name)
			must(t, <-erased)
			checkEq(t, len(memHolds(q, "u1-secret")), 0, name+" survived")
		})
	}
}

func TestErasureWaitsForCheckedSettle(t *testing.T) {
	for _, dst := range []string{"pending", "dead"} {
		t.Run(dst, func(t *testing.T) {
			q := NewMemoryQueue(0)
			job := Job{ID: "job", Type: "work", UserID: "user"}
			running := &runningJob{job: job}
			q.running = append(q.running, running)
			checked, resume, settled := make(chan struct{}), make(chan struct{}), make(chan struct{})
			go func() {
				defer close(settled)
				q.settleRunning(running, func() {
					close(checked)
					<-resume
					if dst == "dead" {
						q.retainDead(job)
					} else {
						q.pmu.Lock()
						q.pushLocked(job)
						q.pmu.Unlock()
					}
				})
			}()
			<-checked
			started, erased := make(chan struct{}), make(chan error, 1)
			go func() { close(started); _, err := q.eraseUser(context.Background(), job.UserID, false); erased <- err }()
			<-started
			err, early := awaitErr(t, erased, 100*time.Millisecond)
			if early && err != nil {
				t.Error(err)
			}
			close(resume)
			<-settled
			if !early {
				must(t, <-erased)
			}
			wantTrue(t, !early && len(q.pending.items) == 0 && len(q.dead) == 0 && len(q.running) == 0,
				"early=%v pending=%d dead=%d running=%d", early, len(q.pending.items), len(q.dead), len(q.running))
		})
	}
}

func TestSettleCannotRunUnderAnErasure(t *testing.T) {
	q := NewMemoryQueue(0)
	job := Job{ID: "job-1", Type: "work", UserID: "u1"}
	rj := &runningJob{job: job}
	q.inflightMu.Lock()
	q.inflight[job.ID] = job
	q.running = append(q.running, rj)
	q.inflightMu.Unlock()
	q.moveMu.Lock()
	started, entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		close(started)
		q.settleRunning(rj, func() {
			close(entered)
			<-release
			q.pmu.Lock()
			q.pushLocked(job)
			q.pmu.Unlock()
		})
	}()
	<-started
	select {
	case <-entered:
		t.Fatal("settle ran while erasure held moveMu")
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	q.moveMu.Unlock()
	<-done
	q.pmu.Lock()
	defer q.pmu.Unlock()
	wantTrue(t, slices.ContainsFunc(q.pending.items, func(pj pendingJob) bool { return pj.job.ID == job.ID }), "settle never re-added job")
}

func TestEraseDropsJobAWorkerIsRunning(t *testing.T) {
	for _, maxAttempts := range []int{3, 1} {
		q := newTestMemQueue(t, 1, WithHandlerTimeout(time.Minute))
		running, finish := make(chan struct{}), make(chan struct{})
		release := sync.OnceFunc(func() { close(finish) })
		t.Cleanup(release)
		var runs atomic.Int32
		q.RegisterHandler("mail", func(context.Context, Job) error {
			if runs.Add(1) == 1 {
				close(running)
				<-finish
			}
			return errors.New("smtp down")
		})
		q.Start()
		job := userJob("w1", "u1")
		job.MaxAttempts, job.UniqueKey = maxAttempts, "digest-u1"
		must(t, q.Enqueue(context.Background(), job))
		<-running
		dry, err := q.eraseUser(context.Background(), "u1", true)
		checkTrue(t, err == nil && dry == 1, "dry=%d err=%v", dry, err)
		n, err := q.eraseUser(context.Background(), "u1", false)
		checkTrue(t, err == nil && n == 1, "erase=%d err=%v", n, err)
		release()
		_ = q.Close()
		checkEq(t, len(memHolds(q, "u1-secret")), 0, "erased job survived")
		checkEq(t, runs.Load(), int32(1), "runs")
	}
}

func TestMemoryReplayAfterRetryAfterPastMaxAgeIsDue(t *testing.T) {
	q := newTestMemQueue(t, 1)
	var runs atomic.Int32
	q.RegisterHandler("deliver", func(context.Context, Job) error {
		runs.Add(1)
		return RetryAfter(2*time.Hour, errors.New("429"))
	})
	q.Start()
	ctx := context.Background()
	must(t, q.Enqueue(ctx, Job{ID: "j1", Type: "deliver", MaxAttempts: 25, MaxAge: time.Hour}))
	var dead []Job
	waitFor(t, func() bool { dead, _ = q.ListJobs(ctx, "failed", 10, 0); return len(dead) == 1 }, 5*time.Second, "j1 dead-lettered")
	wantEq(t, runs.Load(), int32(1), "runs")
	wantTrue(t, !dead[0].ScheduledAt.After(time.Now()), "dead job scheduled ahead: %v", dead[0].ScheduledAt)
	must(t, q.Replay(ctx, "j1"))
	waitFor(t, func() bool { return runs.Load() == 2 }, 3*time.Second, "replayed job runs")
}

func TestMemoryReplaySchedulesNow(t *testing.T) {
	q := newTestMemQueue(t, 1)
	ran := make(chan struct{}, 1)
	q.RegisterHandler("deliver", func(context.Context, Job) error { ran <- struct{}{}; return nil })
	q.Start()
	q.retainDead(Job{ID: "j1", Type: "deliver", MaxAttempts: 3, Attempts: 3, CreatedAt: time.Now(), ScheduledAt: time.Now().Add(2 * time.Hour)})
	must(t, q.Replay(context.Background(), "j1"))
	select {
	case <-ran:
	case <-time.After(3 * time.Second):
		t.Fatal("replayed job kept future ScheduledAt")
	}
}

func TestMemoryReplayWhileFirstReplayIsReturning(t *testing.T) {
	q := newTestMemQueue(t, 0)
	ctx := t.Context()
	id := driveToFailure(t, q)
	q.replayEnqueued = func() {
		q.replayEnqueued = nil
		ok, err := q.ReplayJob(ctx, id)
		checkTrue(t, !ok && err == nil, "overlapping replay = %v, %v", ok, err)
	}
	ok, err := q.ReplayJob(ctx, id)
	wantTrue(t, ok && err == nil, "first replay = %v, %v", ok, err)
	wantTrue(t, q.replayEnqueued == nil, "overlapping replay never ran")
	wantEq(t, mustVal(q.pendingDepth(ctx))(t), 1, "pending depth")
}

func TestMemoryCancelledReplayCanBeRetried(t *testing.T) {
	q := newTestMemQueue(t, 0)
	id := driveToFailure(t, q)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	ok, err := q.ReplayJob(ctx, id)
	wantTrue(t, !ok && errors.Is(err, context.Canceled), "cancelled=%v,%v", ok, err)
	ok, err = q.ReplayJob(t.Context(), id)
	wantTrue(t, ok && err == nil, "retry=%v,%v", ok, err)
}

func TestMemoryQueue_DeadJobRetained(t *testing.T) {
	q := newTestMemQueue(t, 1)
	ctx := context.Background()
	id := driveToFailure(t, q)
	failed := mustVal(q.ListJobs(ctx, "failed", 10, 0))(t)
	wantTrue(t, len(failed) == 1 && failed[0].ID == id, "failed=%+v", failed)
	stats := mustVal(q.Stats(ctx))(t)
	wantEq(t, stats["failed"], 1, "failed stat")
}

func TestMemoryQueue_ReplayRequeues(t *testing.T) {
	q := newTestMemQueue(t, 1)
	ctx := context.Background()
	id := driveToFailure(t, q)
	must(t, q.Replay(ctx, id))
	wantEq(t, len(mustVal(q.ListJobs(ctx, "failed", 10, 0))(t)), 0, "failed after replay")
	got := mustVal(q.Dequeue(ctx))(t)
	wantEq(t, got.ID, id, "replayed ID")
	wantEq(t, got.Attempts, 0, "attempts reset")
}

func TestMemoryQueue_ReplayUnknownIsNoop(t *testing.T) {
	q := newTestMemQueue(t, 1)
	ctx := context.Background()
	must(t, q.Replay(ctx, "does-not-exist"))
	wantErrIs(t, err2(q.Dequeue(ctx)), ErrNoJob)
}

func TestReplayKeepsJobWhenEnqueueFails(t *testing.T) {
	assertRetained := func(t *testing.T, q *MemoryQueue, id string) {
		t.Helper()
		dead := mustVal(q.ListJobs(context.Background(), "failed", 0, 0))(t)
		wantTrue(t, len(dead) == 1 && dead[0].ID == id, "dead=%v", dead)
	}
	t.Run("cancelled context", func(t *testing.T) {
		q := NewMemoryQueue(0)
		q.retainDead(Job{ID: "dead-1", Type: "x", MaxAttempts: 1})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		wantErrIs(t, q.Replay(ctx, "dead-1"), context.Canceled)
		assertRetained(t, q, "dead-1")
	})
	t.Run("closed queue", func(t *testing.T) {
		q := NewMemoryQueue(0)
		q.retainDead(Job{ID: "dead-2", Type: "x", MaxAttempts: 1})
		must(t, q.Close())
		wantErrIs(t, q.Replay(context.Background(), "dead-2"), ErrQueueClosed)
		assertRetained(t, q, "dead-2")
	})
}

const queueGatePanicChildEnv = "GOFASTR_TEST_QUEUE_GATE_PANIC_CHILD"

func TestMemoryQueueGatePanicIsolated(t *testing.T) {
	if os.Getenv(queueGatePanicChildEnv) == "1" {
		queueGatePanicChild()
		return
	}
	reexectest.RunChild(t, "TestMemoryQueueGatePanicIsolated", queueGatePanicChildEnv,
		"[gate-panic-isolation]", "[gate-panic-isolation] a panicking SetGate callback killed the process")
}

func queueGatePanicChild() {
	q := NewMemoryQueue(1)
	healthy := make(chan struct{})
	q.RegisterHandler("gatepanics.healthy", func(context.Context, Job) error { close(healthy); return nil })
	q.RegisterHandler("gatepanics.poison", func(context.Context, Job) error { return nil })
	q.SetGate(func(jobType string) bool {
		if jobType == "gatepanics.poison" {
			panic("gate boom")
		}
		return true
	})
	q.Start()
	ctx := context.Background()
	if q.Enqueue(ctx, Job{Type: "gatepanics.poison"}) != nil {
		os.Exit(12)
	}
	if q.Enqueue(ctx, Job{Type: "gatepanics.healthy"}) != nil {
		os.Exit(13)
	}
	select {
	case <-healthy:
	case <-time.After(3 * time.Second):
		os.Exit(14)
	}
	_ = q.Close()
	os.Exit(0)
}

func TestMemoryNackKeepsJobWhenEnqueueFails(t *testing.T) {
	q := NewMemoryQueue(0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	must(t, q.Enqueue(ctx, Job{ID: "n1", Type: "work", MaxAttempts: 3}))
	job := mustVal(q.Dequeue(ctx))(t)
	wantEq(t, job.ID, "n1", "dequeued")
	cancel()
	_ = q.Nack(ctx, job)
	dead := mustVal(q.ListJobs(context.Background(), "failed", 10, 0))(t)
	wantTrue(t, slices.ContainsFunc(dead, func(d Job) bool { return d.ID == "n1" }), "n1 lost on failed Nack")
}

func TestMemoryDeadLetterListIsBounded(t *testing.T) {
	q := newTestMemQueue(t, 0)
	for i := range maxDeadJobs + 1 {
		q.retainDead(Job{ID: "j" + strconv.Itoa(i), Type: "t"})
	}
	dead := mustVal(q.ListJobs(context.Background(), "failed", 2*maxDeadJobs, 0))(t)
	wantTrue(t, maxDeadJobs == 1000 && len(dead) == maxDeadJobs, "len=%d", len(dead))
	checkTrue(t, dead[0].ID == "j1000" && dead[len(dead)-1].ID == "j1", "range %s..%s", dead[0].ID, dead[len(dead)-1].ID)
}

func TestMemoryReplayFencesConcurrentCalls(t *testing.T) {
	t.Parallel()
	q := newTestMemQueue(t, 0)
	ctx := context.Background()
	q.retainDead(Job{ID: "pay-1", Type: "charge", MaxAttempts: 1})
	pctx := &pauseCtx{Context: ctx, arrived: make(chan struct{}), release: make(chan struct{})}
	type res struct {
		ok  bool
		err error
	}
	first := make(chan res, 1)
	go func() { ok, err := q.ReplayJob(pctx, "pay-1"); first <- res{ok, err} }()
	<-pctx.arrived
	secondOK, secondErr := q.ReplayJob(ctx, "pay-1")
	close(pctx.release)
	r1 := <-first
	wantTrue(t, r1.err == nil && secondErr == nil && r1.ok != secondOK, "r1=%+v r2=(%v,%v)", r1, secondOK, secondErr)
	wantEq(t, mustVal(q.Dequeue(ctx))(t).ID, "pay-1", "first dequeue")
	wantErrIs(t, err2(q.Dequeue(ctx)), ErrNoJob)

	q.retainDead(Job{ID: "pay-2", Type: "charge", MaxAttempts: 1})
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	ok, err := q.ReplayJob(cctx, "pay-2")
	wantTrue(t, !ok && errors.Is(err, context.Canceled), "cancelled=(%v,%v)", ok, err)
	ok, err = q.ReplayJob(ctx, "pay-2")
	wantTrue(t, ok && err == nil, "retry=(%v,%v)", ok, err)
	assertReplaySurvivesPanic(t, ctx)
}

func assertReplaySurvivesPanic(t *testing.T, ctx context.Context) {
	t.Helper()
	q := newTestMemQueue(t, 0)
	q.retainDead(Job{ID: "pay-panic", Type: "charge", MaxAttempts: 1})
	panicked := false
	func() {
		defer func() { panicked = recover() != nil }()
		var nilCtx context.Context
		_, _ = q.ReplayJob(nilCtx, "pay-panic")
	}()
	wantTrue(t, panicked, "expected nil-ctx ReplayJob to panic")
	ok, err := q.ReplayJob(ctx, "pay-panic")
	wantTrue(t, ok && err == nil, "after panic=(%v,%v)", ok, err)
	ok, err = q.ReplayJob(ctx, "pay-panic")
	wantTrue(t, !ok && err == nil, "second replay=(%v,%v)", ok, err)
	wantEq(t, mustVal(q.Dequeue(ctx))(t).ID, "pay-panic", "dequeue after panic")
	wantErrIs(t, err2(q.Dequeue(ctx)), ErrNoJob)
}
