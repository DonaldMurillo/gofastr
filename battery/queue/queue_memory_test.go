package queue

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/core/deploy/deploytest"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/testkit/temporal"
	"github.com/DonaldMurillo/gofastr/internal/reexectest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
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

func (m *mockRedis) LRange(_ context.Context, key string, start, stop int64) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	l := m.lists[key]
	n := int64(len(l))
	if n == 0 {
		return []string{}, nil
	}
	if start < 0 {
		start += n
	}
	if stop < 0 {
		stop += n
	}
	start, stop = max(start, 0), min(stop, n-1)
	if start > stop {
		return []string{}, nil
	}
	return append([]string(nil), l[start:stop+1]...), nil
}

func (m *mockRedis) LRem(_ context.Context, key string, count int64, value any) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var target string
	switch v := value.(type) {
	case string:
		target = v
	case []byte:
		target = string(v)
	default:
		return 0, nil
	}
	l := m.lists[key]
	out := make([]string, 0, len(l))
	var removed int64
	for _, item := range l {
		if item == target && (count <= 0 || removed < count) {
			removed++
			continue
		}
		out = append(out, item)
	}
	m.lists[key] = out
	return removed, nil
}

func newTestRedis(t *testing.T, c RedisClient, name string) *RedisQueue {
	t.Helper()
	q := NewRedisQueue(c, name)
	t.Cleanup(func() { _ = q.Close() })
	return q
}

func newClockRedis(t *testing.T, c RedisClient, name string) (*RedisQueue, *time.Time) {
	t.Helper()
	q := newTestRedis(t, c, name)
	now := time.Now()
	q.now = func() time.Time { return now }
	q.SetVisibilityTimeout(time.Minute)
	return q, &now
}

func redisListLen(r *mockRedis, key string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.lists[key])
}

func redisHashLen(r *mockRedis, key string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.hashes[key])
}

func redisHolds(r *mockRedis, s string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for key, l := range r.lists {
		for _, v := range l {
			if strings.Contains(v, s) {
				out = append(out, key)
			}
		}
	}
	for key, h := range r.hashes {
		for _, v := range h {
			if strings.Contains(v, s) {
				out = append(out, key)
			}
		}
	}
	return out
}

func eraseQueueApp(t *testing.T) *framework.App {
	t.Helper()
	return framework.NewApp(framework.WithDB(sqltest.OpenMemory(t)))
}

func storeResult(rep framework.EraseReport, name string) (framework.EraseTableResult, bool) {
	for _, r := range rep.Stores {
		if r.Name == name {
			return r, true
		}
	}
	return framework.EraseTableResult{}, false
}

func storeRegistered(name string) bool {
	return slices.ContainsFunc(datexport.AllStoreErasers(), func(e datexport.StoreEraser) bool { return e.Name == name })
}

func secretJob(id, user string) Job { return userJob(id, user) }

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	return mustVal(json.Marshal(v))(t)
}

func mustEnqueueRedis(t *testing.T, q *RedisQueue, jobs ...Job) {
	t.Helper()
	for _, j := range jobs {
		must(t, q.Enqueue(context.Background(), j))
	}
}

func mustDequeueID(t *testing.T, q *RedisQueue, want string, types ...string) {
	t.Helper()
	wantEq(t, mustVal(q.Dequeue(context.Background(), types...))(t).ID, want)
}

func mustBeEmpty(t *testing.T, q *RedisQueue, types ...string) {
	t.Helper()
	wantErrIs(t, err2(q.Dequeue(context.Background(), types...)), ErrNoJob)
}

// --- Start & Auto-reclaim ---

func TestRedisStart_AutoReclaimStranded(t *testing.T) {
	q := newTestRedis(t, newMockRedis(), "autoreclaim")
	q.SetVisibilityTimeout(30 * time.Millisecond)
	ctx := t.Context()
	must(t, q.Enqueue(ctx, Job{ID: "stranded", Type: "x"}))
	wantEq(t, mustVal(q.Dequeue(ctx))(t).ID, "stranded")
	q.Start(ctx, 20*time.Millisecond)
	waitFor(t, func() bool { got, err := q.Dequeue(ctx); return err == nil && got.ID == "stranded" }, 5*time.Second, "stranded job not auto-reclaimed")
}

func TestRedisStart_StopsOnContextCancel(t *testing.T) {
	q := newTestRedis(t, newMockRedis(), "stoptest")
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { q.Start(ctx, 20*time.Millisecond); close(stopped) }()
	cancel()
	select {
	case <-stopped:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("Start goroutine did not exit")
	}
}

// --- Panic containment ---

type panicRedis struct {
	*mockRedis
	panicPush, panicHGetAll string
}

func (p panicRedis) LPush(ctx context.Context, key string, values ...any) error {
	if p.panicPush != "" {
		panic(p.panicPush)
	}
	return p.mockRedis.LPush(ctx, key, values...)
}

func (p panicRedis) HGetAll(ctx context.Context, key string) (map[string]string, error) {
	if p.panicHGetAll != "" {
		panic(p.panicHGetAll)
	}
	return p.mockRedis.HGetAll(ctx, key)
}

func TestEnqueuePanicErrorIsScrubbed(t *testing.T) {
	q := newTestRedis(t, panicRedis{mockRedis: newMockRedis(), panicPush: "redis\nforged\x1b\u202e"}, "panic-enqueue")
	for _, scheduled := range []time.Time{{}, time.Now().Add(time.Hour)} {
		err := q.Enqueue(t.Context(), Job{Type: "work", ScheduledAt: scheduled})
		wantTrue(t, err != nil && strings.Contains(err.Error(), "enqueue panicked: redis") && !strings.ContainsAny(err.Error(), "\n\x1b\u202e"), "unsafe err: %v", err)
	}
}

func TestRedisReclaimClientPanicContained(t *testing.T) {
	q := newTestRedis(t, panicRedis{mockRedis: newMockRedis(), panicHGetAll: "host redis client exploded"}, "reclaimpanic")
	err := err2(q.Reclaim(t.Context()))
	wantTrue(t, err != nil && strings.Contains(err.Error(), "panicked"), "err = %v", err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	q.Start(ctx, 5*time.Millisecond)
	time.Sleep(60 * time.Millisecond)
}

// --- Replay (basic) ---

func TestRedisReplayMovesDLQJobToQueue(t *testing.T) {
	r, ctx := newMockRedis(), context.Background()
	q := newTestRedis(t, r, "test")
	must(t, q.Enqueue(ctx, Job{ID: "dead1", Type: "email", MaxAttempts: 1}))
	must(t, q.Nack(ctx, mustVal(q.Dequeue(ctx))(t)))
	wantEq(t, redisListLen(r, "test:dead"), 1)
	must(t, q.Replay(ctx, "dead1"))
	wantEq(t, redisListLen(r, "test:dead"), 0)
	replayed := mustVal(q.Dequeue(ctx))(t)
	checkEq(t, replayed.ID, "dead1")
	checkEq(t, replayed.Attempts, 1)
	checkEq(t, replayed.Type, "email")
}

func TestRedisReplayUnknownIsNoop(t *testing.T) {
	r, ctx := newMockRedis(), context.Background()
	q := newTestRedis(t, r, "test")
	must(t, r.LPush(ctx, "test:dead", mustJSON(t, Job{ID: "stays", Type: "email", MaxAttempts: 3, Attempts: 3})))
	must(t, q.Replay(ctx, "unknown-id"))
	checkEq(t, redisListLen(r, "test:dead"), 1)
	checkEq(t, redisListLen(r, "test"), 0)
}

// --- Fencing, stale claims, CAS interleaving ---

type casOnlyClient interface {
	RedisClient
	CompareAndDeleter
}

type casHookRedis struct {
	casOnlyClient
	onLPush, onDel func()
}

func fireOnce(fn *func()) {
	if *fn != nil {
		h := *fn
		*fn = nil
		h()
	}
}

func (f *casHookRedis) LPush(ctx context.Context, key string, values ...any) error {
	h := f.onLPush
	f.onLPush = nil
	if err := f.casOnlyClient.LPush(ctx, key, values...); err != nil {
		return err
	}
	if h != nil {
		h()
	}
	return nil
}

func (f *casHookRedis) HDel(ctx context.Context, key string, fields ...string) error {
	fireOnce(&f.onDel)
	return f.casOnlyClient.HDel(ctx, key, fields...)
}

func (f *casHookRedis) HDelIfEqual(ctx context.Context, key, field, expect string) (bool, error) {
	fireOnce(&f.onDel)
	return f.casOnlyClient.HDelIfEqual(ctx, key, field, expect)
}

func readProcessingJob(t *testing.T, r *mockRedis, jobID string) Job {
	t.Helper()
	raw := mustVal(r.HGet(context.Background(), "jobs:processing", jobID))(t)
	var entry processingEntry
	must(t, json.Unmarshal([]byte(raw), &entry))
	var cur Job
	must(t, json.Unmarshal([]byte(entry.Job), &cur))
	return cur
}

func assertNewerClaimSurvives(t *testing.T, r *mockRedis, jobID string, newer *Job) {
	t.Helper()
	wantTrue(t, newer.ClaimToken != "", "interleave never ran")
	wantEq(t, readProcessingJob(t, r, jobID).ClaimToken, newer.ClaimToken)
}

func claimByTwoWorkers(t *testing.T, q *RedisQueue, now *time.Time) (Job, Job) {
	t.Helper()
	ctx := context.Background()
	must(t, q.Enqueue(ctx, Job{ID: "pay", Type: "x", MaxAttempts: 3}))
	w1 := mustVal(q.Dequeue(ctx))(t)
	wantTrue(t, w1.ClaimToken != "", "no ClaimToken")
	*now = now.Add(2 * time.Minute)
	_ = mustVal(q.Reclaim(ctx))(t)
	w2 := mustVal(q.Dequeue(ctx))(t)
	wantEq(t, w2.ID, w1.ID)
	wantTrue(t, w2.ClaimToken != "" && w2.ClaimToken != w1.ClaimToken, "token reused")
	return w1, w2
}

func TestRedisStaleAckCannotDeleteReclaimant(t *testing.T) {
	r, ctx := newMockRedis(), context.Background()
	q, now := newClockRedis(t, r, "jobs")
	w1, _ := claimByTwoWorkers(t, q, now)
	must(t, q.Ack(ctx, w1))
	_ = mustVal(r.HGet(ctx, "jobs:processing", w1.ID))(t)
	wantEq(t, q.StaleClaimCount(), int64(1))
	*now = now.Add(2 * time.Minute)
	wantEq(t, mustVal(q.Reclaim(ctx))(t), 1)
	wantEq(t, mustVal(q.Dequeue(ctx))(t).ID, "pay")
}

func TestRedisStaleNackCannotTouchReclaimant(t *testing.T) {
	r, ctx := newMockRedis(), context.Background()
	q, now := newClockRedis(t, r, "jobs")
	w1, w2 := claimByTwoWorkers(t, q, now)
	must(t, q.Nack(ctx, w1))
	wantEq(t, len(mustVal(r.LRange(ctx, "jobs", 0, -1))(t)), 0)
	_ = mustVal(r.HGet(ctx, "jobs:processing", w1.ID))(t)
	wantEq(t, q.StaleClaimCount(), int64(1))
	must(t, q.Nack(ctx, w2))
	wantErrIs(t, err2(r.HGet(ctx, "jobs:processing", w2.ID)), ErrRedisEmpty)
	retry := mustVal(q.Dequeue(ctx))(t)
	wantTrue(t, retry.ID == "pay" && retry.Attempts == 3, "got %+v", retry)
}

func TestRedisCurrentClaimAckStillWorks(t *testing.T) {
	r, ctx := newMockRedis(), context.Background()
	q, _ := newClockRedis(t, r, "jobs")
	must(t, q.Enqueue(ctx, Job{ID: "happy", Type: "x"}))
	job := mustVal(q.Dequeue(ctx))(t)
	must(t, q.Ack(ctx, job))
	wantErrIs(t, err2(r.HGet(ctx, "jobs:processing", "happy")), ErrRedisEmpty)
	must(t, q.Ack(ctx, job))
	wantEq(t, q.StaleClaimCount(), int64(0))
}

type hgetFailingRedis struct{ *mockRedis }

func (hgetFailingRedis) HGet(context.Context, string, string) (string, error) {
	return "", errors.New("connection refused")
}

func TestRedisSettleOfUnclaimedJobIsANoOp(t *testing.T) {
	ctx := context.Background()
	gone := Job{ID: "gone", Type: "t", ClaimToken: "tok", MaxAttempts: 3}
	q := newTestRedis(t, newMockRedis(), "jobs")
	checkTrue(t, q.Ack(ctx, gone) == nil, "Ack unclaimed")
	checkTrue(t, q.Nack(ctx, gone) == nil, "Nack unclaimed")
	broken := newTestRedis(t, hgetFailingRedis{newMockRedis()}, "jobs")
	checkTrue(t, broken.Ack(ctx, gone) != nil, "Ack hid error")
	checkTrue(t, broken.Nack(ctx, gone) != nil, "Nack hid error")
}

func testCompletionKeepsNewerClaim(t *testing.T, complete func(context.Context, *RedisQueue, Job) error, verifyDequeue bool) {
	t.Helper()
	r, ctx := newMockRedis(), context.Background()
	gate := &casHookRedis{casOnlyClient: r}
	q, now := newClockRedis(t, gate, "jobs")
	must(t, q.Enqueue(ctx, Job{ID: "pay", Type: "x", MaxAttempts: 3}))
	w1 := mustVal(q.Dequeue(ctx))(t)
	w2 := &Job{}
	gate.onDel = func() {
		*now = now.Add(2 * time.Minute)
		_ = mustVal(q.Reclaim(ctx))(t)
		*w2 = mustVal(q.Dequeue(ctx))(t)
	}
	must(t, complete(ctx, q, w1))
	assertNewerClaimSurvives(t, r, "pay", w2)
	*now = now.Add(2 * time.Minute)
	wantEq(t, mustVal(q.Reclaim(ctx))(t), 1)
	if verifyDequeue {
		wantEq(t, mustVal(q.Dequeue(ctx))(t).ID, "pay")
	}
}

func TestAckDoesNotDeleteNewerClaimEntry(t *testing.T) {
	testCompletionKeepsNewerClaim(t, func(ctx context.Context, q *RedisQueue, j Job) error { return q.Ack(ctx, j) }, true)
}

func TestNackDoesNotDeleteNewerClaimEntry(t *testing.T) {
	testCompletionKeepsNewerClaim(t, func(ctx context.Context, q *RedisQueue, j Job) error { return q.Nack(ctx, j) }, false)
}

func TestReclaimKeepsCorruptEntryObservable(t *testing.T) {
	r, ctx := newMockRedis(), context.Background()
	q := newTestRedis(t, r, "jobs")
	const raw = `{"job":"pay","expiresAt":`
	must(t, r.HSet(ctx, q.processingQueue, "pay", raw))
	_ = mustVal(q.Reclaim(ctx))(t)
	r.mu.Lock()
	_, tracked := r.hashes[q.processingQueue]["pay"]
	quarantined := slices.Contains(r.lists[q.deadLetterQueue], raw)
	r.mu.Unlock()
	wantTrue(t, tracked || quarantined, "corrupt entry silently deleted")
}

func TestReclaimRedDoesNotDeleteNewerClaim(t *testing.T) {
	r, ctx := newMockRedis(), context.Background()
	gate := &casHookRedis{casOnlyClient: r}
	q, now := newClockRedis(t, gate, "jobs")
	must(t, q.Enqueue(ctx, Job{ID: "j", MaxAttempts: 5}))
	w1 := mustVal(q.Dequeue(ctx))(t)
	*now = now.Add(2 * time.Minute)
	w2 := &Job{}
	gate.onLPush = func() { *w2 = mustVal(q.Dequeue(ctx))(t) }
	_ = mustVal(q.Reclaim(ctx))(t)
	wantTrue(t, w2.ClaimToken != "" && w2.ClaimToken != w1.ClaimToken, "reclaim interleave failed")
	assertNewerClaimSurvives(t, r, "j", w2)
	*now = now.Add(2 * time.Minute)
	checkEq(t, mustVal(q.Reclaim(ctx))(t), 1)
}

type interleavePush struct {
	*mockRedis
	before func()
}

func (f *interleavePush) LPush(ctx context.Context, key string, values ...any) error {
	if key == "jobs" || key == "jobs:dead" {
		fireOnce(&f.before)
	}
	return f.mockRedis.LPush(ctx, key, values...)
}

func (f *interleavePush) MoveIfEqual(ctx context.Context, key, field, expect, list, value string) (bool, error) {
	fireOnce(&f.before)
	return f.mockRedis.MoveIfEqual(ctx, key, field, expect, list, value)
}

func newInterleavePushQueue(t *testing.T) (*RedisQueue, *interleavePush, *time.Time, Job) {
	t.Helper()
	gate := &interleavePush{mockRedis: newMockRedis()}
	q, now := newClockRedis(t, gate, "jobs")
	must(t, q.Enqueue(context.Background(), Job{ID: "pay", Type: "x", MaxAttempts: 2}))
	return q, gate, now, mustVal(q.Dequeue(context.Background()))(t)
}

func assertOneLiveCopy(t *testing.T, q *RedisQueue, gate *interleavePush, newer *Job) {
	t.Helper()
	mustBeEmpty(t, q)
	assertNewerClaimSurvives(t, gate.mockRedis, "pay", newer)
}

func TestStaleNackPushesNoSecondCopy(t *testing.T) {
	q, gate, now, w1 := newInterleavePushQueue(t)
	ctx, w2 := context.Background(), &Job{}
	gate.before = func() {
		*now = now.Add(2 * time.Minute)
		_ = mustVal(q.Reclaim(ctx))(t)
		*w2 = mustVal(q.Dequeue(ctx))(t)
	}
	must(t, q.Nack(ctx, w1))
	assertOneLiveCopy(t, q, gate, w2)
}

func TestStaleReclaimPushesNoSecondCopy(t *testing.T) {
	q, gate, now, w1 := newInterleavePushQueue(t)
	ctx, w2 := context.Background(), &Job{}
	*now = now.Add(2 * time.Minute)
	gate.before = func() {
		must(t, q.Nack(ctx, w1))
		*w2 = mustVal(q.Dequeue(ctx))(t)
	}
	_ = mustVal(q.Reclaim(ctx))(t)
	assertOneLiveCopy(t, q, gate, w2)
}

// --- Safety, DLQ, restore order, timeouts ---

type opFaultRedis struct {
	RedisClient
	rpopErr, hsetErr, lpushErr error
	lpushKeySuffix             string
	checkCtx                   bool
	cancelAfterPop             context.CancelFunc
	popDelay                   time.Duration
	hangDead                   bool
	mainPushes                 int
	pushFn                     func(int) error
	pushes                     int
	poppedDels                 int
}

func (f *opFaultRedis) RPop(ctx context.Context, key string) (string, error) {
	if f.rpopErr != nil {
		return "", f.rpopErr
	}
	data, err := f.RedisClient.RPop(ctx, key)
	if err == nil {
		if f.cancelAfterPop != nil {
			f.cancelAfterPop()
		}
		if f.popDelay > 0 {
			time.Sleep(f.popDelay)
		}
	}
	return data, err
}

func (f *opFaultRedis) HSet(ctx context.Context, key string, values ...any) error {
	if f.hsetErr != nil {
		return f.hsetErr
	}
	if f.checkCtx && ctx.Err() != nil {
		return ctx.Err()
	}
	return f.RedisClient.HSet(ctx, key, values...)
}

func (f *opFaultRedis) LPush(ctx context.Context, key string, values ...any) error {
	f.pushes++
	if key == "test" {
		f.mainPushes++
	}
	if f.pushFn != nil {
		if err := f.pushFn(f.pushes); err != nil {
			return err
		}
	}
	if f.hangDead && strings.HasSuffix(key, ":dead") {
		<-ctx.Done()
		return ctx.Err()
	}
	if f.lpushErr != nil && (f.lpushKeySuffix == "" || strings.HasSuffix(key, f.lpushKeySuffix)) {
		return f.lpushErr
	}
	if f.checkCtx && ctx.Err() != nil {
		return ctx.Err()
	}
	return f.RedisClient.LPush(ctx, key, values...)
}

func (f *opFaultRedis) HDel(ctx context.Context, key string, fields ...string) error {
	if key == "test:popped" {
		f.poppedDels++
	}
	return f.RedisClient.HDel(ctx, key, fields...)
}

func shrinkRecoveryTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	prev := redisRecoveryTimeout
	redisRecoveryTimeout = d
	t.Cleanup(func() { redisRecoveryTimeout = prev })
}

func TestRedisDequeueRestoresJobOnHSetFailure(t *testing.T) {
	r, ctx := newMockRedis(), context.Background()
	must(t, r.LPush(ctx, "test", mustJSON(t, Job{ID: "precious", Type: "x", MaxAttempts: 3})))
	fail := &opFaultRedis{RedisClient: r, hsetErr: errors.New("hset down")}
	q := newTestRedis(t, fail, "test")
	wantTrue(t, err2(q.Dequeue(ctx)) != nil, "expected error")
	wantEq(t, redisListLen(r, "test"), 1)
	wantEq(t, redisHashLen(r, "test:processing"), 0)
	wantEq(t, mustVal(newTestRedis(t, r, "test").Dequeue(ctx))(t).ID, "precious")
}

func TestRedisClaimCrashLoopRespectsMaxAttempts(t *testing.T) {
	r, ctx := newMockRedis(), context.Background()
	q, now := newClockRedis(t, r, "test")
	must(t, q.Enqueue(ctx, Job{ID: "poison", Type: "x", MaxAttempts: 3}))
	claims := 0
	for range 30 {
		job, err := q.Dequeue(ctx)
		if !errors.Is(err, ErrNoJob) {
			must(t, err)
			wantEq(t, job.ID, "poison")
			claims++
		}
		*now = now.Add(2 * time.Minute)
		_, _ = q.Reclaim(ctx)
	}
	wantTrue(t, claims <= 3, "poison claimed %d times", claims)
	r.mu.Lock()
	found := slices.ContainsFunc(r.lists["test:dead"], func(raw string) bool {
		var j Job
		return json.Unmarshal([]byte(raw), &j) == nil && j.ID == "poison"
	})
	r.mu.Unlock()
	wantTrue(t, found, "poison never dead-lettered")
}

func TestRedisDequeueSurfacesBackendError(t *testing.T) {
	q := newTestRedis(t, &opFaultRedis{RedisClient: newMockRedis(), rpopErr: errors.New("connection lost")}, "test")
	err := err2(q.Dequeue(context.Background()))
	wantTrue(t, err != nil && !errors.Is(err, ErrNoJob) && strings.Contains(err.Error(), "connection lost"), "got %v", err)
}

func TestRedisVisTimeoutVsDequeueNoRace(t *testing.T) {
	q, ctx := newTestRedis(t, newMockRedis(), "race"), context.Background()
	for range 200 {
		_ = q.Enqueue(ctx, Job{ID: "j", Type: "x"})
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range 2000 {
			q.SetVisibilityTimeout(time.Duration(i+1) * time.Millisecond)
		}
	})
	wg.Go(func() {
		for range 2000 {
			_, _ = q.Dequeue(ctx)
			_ = q.Enqueue(ctx, Job{ID: "j", Type: "x"})
		}
	})
	wg.Wait()
}

func TestRedisExhaustedJobSurvivesDLQFailure(t *testing.T) {
	r, ctx := newMockRedis(), context.Background()
	must(t, r.LPush(ctx, "test", mustJSON(t, Job{ID: "poison", Type: "x", MaxAttempts: 3, Attempts: 3})))
	fail := &opFaultRedis{RedisClient: r, lpushErr: errors.New("dlq down"), lpushKeySuffix: ":dead"}
	q := newTestRedis(t, fail, "test")
	err := err2(q.Dequeue(ctx))
	wantTrue(t, err != nil && !errors.Is(err, ErrNoJob), "got %v", err)
	wantEq(t, redisListLen(r, "test:dead"), 0)
	wantEq(t, redisListLen(r, "test"), 1)
	fail.lpushErr = nil
	wantErrIs(t, err2(q.Dequeue(ctx)), ErrNoJob)
	wantEq(t, redisListLen(r, "test:dead"), 1)
}

func TestRedisMalformedJobSurvivesDLQFailure(t *testing.T) {
	r, ctx := newMockRedis(), context.Background()
	must(t, r.LPush(ctx, "test", "{malformed"))
	fail := &opFaultRedis{RedisClient: r, lpushErr: errors.New("dlq down"), lpushKeySuffix: ":dead"}
	q := newTestRedis(t, fail, "test")
	err := err2(q.Dequeue(ctx))
	wantTrue(t, err != nil && !errors.Is(err, ErrNoJob), "got %v", err)
	wantEq(t, redisListLen(r, "test:dead"), 0)
	wantEq(t, redisListLen(r, "test"), 1)
	fail.lpushErr = nil
	wantTrue(t, err2(q.Dequeue(ctx)) != nil, "expected malformed JSON error")
	wantEq(t, redisListLen(r, "test:dead"), 1)
	wantEq(t, redisListLen(r, "test"), 0)
}

func TestRedisCanceledDequeueRestoresPoppedJob(t *testing.T) {
	r := newMockRedis()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	must(t, r.LPush(context.Background(), "test", mustJSON(t, Job{ID: "claimed", Type: "email", MaxAttempts: 3})))
	q := newTestRedis(t, &opFaultRedis{RedisClient: r, cancelAfterPop: cancel, checkCtx: true}, "test")
	wantTrue(t, err2(q.Dequeue(ctx)) != nil, "expected error")
	wantEq(t, redisListLen(r, "test"), 1)
	wantEq(t, redisHashLen(r, "test:processing"), 0)
}

func TestRedisNackKeepsJobWhenPushFails(t *testing.T) {
	for _, tc := range []struct {
		name     string
		attempts int
	}{{"retry push fails", 1}, {"dead-letter push fails", 2}} {
		t.Run(tc.name, func(t *testing.T) {
			r, ctx := newMockRedis(), context.Background()
			must(t, r.LPush(ctx, "test", mustJSON(t, Job{ID: "j1", Type: "x", MaxAttempts: 3, Attempts: tc.attempts})))
			claimed := mustVal(newTestRedis(t, r, "test").Dequeue(ctx))(t)
			failing := newTestRedis(t, &opFaultRedis{RedisClient: r, lpushErr: errors.New("redis down")}, "test")
			wantTrue(t, failing.Nack(ctx, claimed) != nil, "expected Nack error")
			wantTrue(t, redisListLen(r, "test")+redisListLen(r, "test:dead")+redisHashLen(r, "test:processing") > 0, "job lost")
		})
	}
}

func TestRedisSkippedJobLossIsReported(t *testing.T) {
	r, ctx := newMockRedis(), context.Background()
	must(t, r.LPush(ctx, "test", mustJSON(t, Job{ID: "a1", Type: "type-a", MaxAttempts: 3})))
	q := newTestRedis(t, &opFaultRedis{RedisClient: r, lpushErr: errors.New("redis down")}, "test")
	err := err2(q.Dequeue(ctx, "type-b"))
	wantTrue(t, err != nil && !errors.Is(err, ErrNoJob), "got %v", err)
	wantContains(t, err.Error(), "restore skipped job")
}

func TestRedisSlowPopStillRestoresJob(t *testing.T) {
	shrinkRecoveryTimeout(t, 50*time.Millisecond)
	r := newMockRedis()
	must(t, r.LPush(context.Background(), "test", mustJSON(t, Job{ID: "slow", Type: "email", MaxAttempts: 3})))
	q := newTestRedis(t, &opFaultRedis{RedisClient: r, popDelay: 100 * time.Millisecond, hsetErr: errors.New("processing write failed"), checkCtx: true}, "test")
	err := err2(q.Dequeue(context.Background()))
	wantTrue(t, err != nil && !strings.Contains(err.Error(), "restore popped job"), "got %v", err)
	wantEq(t, redisListLen(r, "test"), 1)
}

func TestRedisHungQuarantineStillRestoresJob(t *testing.T) {
	shrinkRecoveryTimeout(t, 50*time.Millisecond)
	r := newMockRedis()
	must(t, r.LPush(context.Background(), "test", "{malformed"))
	q := newTestRedis(t, &opFaultRedis{RedisClient: r, hangDead: true, checkCtx: true}, "test")
	err := err2(q.Dequeue(context.Background()))
	wantTrue(t, err != nil && !strings.Contains(err.Error(), "restore malformed job"), "got %v", err)
	wantEq(t, redisListLen(r, "test"), 1)
}

func TestRedisSkippedJobsRestoredInOneBatch(t *testing.T) {
	r, ctx := newMockRedis(), context.Background()
	for _, id := range []string{"s1", "s2", "s3"} {
		must(t, r.LPush(ctx, "test", mustJSON(t, Job{ID: id, Type: "other", MaxAttempts: 3})))
	}
	before := mustVal(r.LRange(ctx, "test", 0, -1))(t)
	client := &opFaultRedis{RedisClient: r}
	wantErrIs(t, err2(newTestRedis(t, client, "test").Dequeue(ctx, "wanted")), ErrNoJob)
	wantEq(t, client.mainPushes, 1)
	after := mustVal(r.LRange(ctx, "test", 0, -1))(t)
	wantEq(t, strings.Join(after, "\n"), strings.Join(before, "\n"))
}

func TestRedisRequeuesSkippedAfterRestoreFail(t *testing.T) {
	const restoreErr = "unmarshal job: invalid character 'm' looking for beginning of object key string\nquarantine malformed job: quarantine down\nrestore malformed job: restore down"
	for _, tc := range []struct {
		name       string
		skippedErr error
		want       string
	}{
		{"skipped job is requeued", nil, restoreErr},
		{"skipped error follows restore error", errors.New("requeue down"), restoreErr + "\nrestore skipped jobs: requeue down"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, ctx := newMockRedis(), context.Background()
			skipped := string(mustJSON(t, Job{ID: "skipped", Type: "other", MaxAttempts: 3}))
			must(t, r.LPush(ctx, "test", skipped, "{malformed"))
			backend := &opFaultRedis{RedisClient: r, pushFn: func(n int) error {
				switch n {
				case 1:
					return errors.New("quarantine down")
				case 2:
					return errors.New("restore down")
				case 3:
					return tc.skippedErr
				}
				return nil
			}}
			err := err2(newTestRedis(t, backend, "test").Dequeue(ctx, "wanted"))
			checkTrue(t, err != nil && err.Error() == tc.want, "err = %q, want %q", err, tc.want)
			checkEq(t, backend.pushes, 3)
			if tc.skippedErr == nil {
				checkEq(t, mustVal(r.RPop(ctx, "test"))(t), skipped)
			}
		})
	}
}

// --- Pop crash recovery ---

type crashAt struct {
	*mockRedis
	noScripts
	step  string
	pops  int
	fired bool
}

type crashScripts struct{ *crashAt }

func (c crashScripts) Eval(ctx context.Context, script string, keys []string, args ...any) (any, error) {
	if len(keys) > 1 {
		c.die("Eval " + keys[1])
	}
	return c.mockRedis.Eval(ctx, script, keys, args...)
}

func (c *crashAt) client(scripts bool) RedisClient {
	if scripts {
		return crashScripts{c}
	}
	return c
}

func (c *crashAt) die(step string) {
	if !c.fired && c.step == step {
		c.fired = true
		runtime.Goexit()
	}
}

func (c *crashAt) pop() { c.pops++; c.die("pop#" + strconv.Itoa(c.pops)) }

func (c *crashAt) RPop(ctx context.Context, key string) (string, error) {
	c.pop()
	return c.mockRedis.RPop(ctx, key)
}

func (c *crashAt) RPopHSet(ctx context.Context, list, hash, field string) (string, error) {
	c.pop()
	return c.mockRedis.RPopHSet(ctx, list, hash, field)
}

func (c *crashAt) HSet(ctx context.Context, key string, values ...any) error {
	c.die("HSet " + key)
	return c.mockRedis.HSet(ctx, key, values...)
}

func (c *crashAt) HDel(ctx context.Context, key string, fields ...string) error {
	c.die("HDel " + key)
	return c.mockRedis.HDel(ctx, key, fields...)
}

func dieInDequeue(t *testing.T, c *crashAt, q *RedisQueue, types ...string) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); _, _ = q.Dequeue(context.Background(), types...) }()
	<-done
	wantTrue(t, c.fired, "never died at %s", c.step)
}

func restarted(t *testing.T, r *mockRedis, now *time.Time) *RedisQueue {
	t.Helper()
	q := newTestRedis(t, r, "test")
	q.SetVisibilityTimeout(time.Minute)
	q.now = func() time.Time { return *now }
	return q
}

func TestNoScriptsHidesEval(t *testing.T) {
	for _, c := range []RedisClient{&crashAt{}, &failingWrites{}, lostPromoteRedis{}, mainPushFaultRedis{}, &replayHookRedis{}} {
		_, ok := c.(ScriptRunner)
		checkTrue(t, !ok, "%T runs scripts", c)
	}
	for _, c := range []RedisClient{crashScripts{&crashAt{}}, &failingScripts{&failingWrites{}}} {
		_, ok := c.(ScriptRunner)
		checkTrue(t, ok, "%T does not run scripts", c)
	}
}

func TestDeathAfterPopKeepsJob(t *testing.T) {
	for _, tc := range []struct {
		name    string
		scripts bool
		step    string
	}{{"plain", false, "HSet test:processing"}, {"scripts", true, "Eval test:processing"}} {
		t.Run(tc.name, func(t *testing.T) {
			r, now, ctx := newMockRedis(), time.Now(), context.Background()
			c := &crashAt{mockRedis: r, step: tc.step}
			q := restarted(t, r, &now)
			q.client = c.client(tc.scripts)
			must(t, q.Enqueue(ctx, Job{ID: "j", Type: "x"}))
			dieInDequeue(t, c, q)
			q2 := restarted(t, r, &now)
			wantEq(t, mustVal(q2.Reclaim(ctx))(t), 0)
			mustBeEmpty(t, q2)
			now = now.Add(2 * time.Minute)
			wantEq(t, mustVal(q2.Reclaim(ctx))(t), 1)
			mustDequeueID(t, q2, "j")
			mustBeEmpty(t, q2)
		})
	}
}

func TestDeathWhileSkippingKeepsJob(t *testing.T) {
	for _, scripts := range []bool{false, true} {
		name := "plain"
		if scripts {
			name = "scripts"
		}
		t.Run(name, func(t *testing.T) {
			r, now, ctx := newMockRedis(), time.Now(), context.Background()
			c := &crashAt{mockRedis: r, step: "pop#2"}
			q := restarted(t, r, &now)
			q.client = c.client(scripts)
			mustEnqueueRedis(t, q, Job{ID: "a", Type: "a"}, Job{ID: "b", Type: "b"})
			dieInDequeue(t, c, q, "b")
			q2 := restarted(t, r, &now)
			now = now.Add(2 * time.Minute)
			_ = mustVal(q2.Reclaim(ctx))(t)
			mustDequeueID(t, q2, "a", "a")
			mustDequeueID(t, q2, "b", "b")
			mustBeEmpty(t, q2)
		})
	}
}

func TestDeathAfterClaimDeliversOnce(t *testing.T) {
	r, now, ctx := newMockRedis(), time.Now(), context.Background()
	c := &crashAt{mockRedis: r, step: "HDel test:popped"}
	q := restarted(t, r, &now)
	q.client = c
	must(t, q.Enqueue(ctx, Job{ID: "j", Type: "x"}))
	dieInDequeue(t, c, q)
	q2 := restarted(t, r, &now)
	now = now.Add(2 * time.Minute)
	wantEq(t, mustVal(q2.Reclaim(ctx))(t), 1)
	mustDequeueID(t, q2, "j")
	mustBeEmpty(t, q2)
	wantEq(t, redisHashLen(r, "test:popped"), 0)
}

func TestClaimLeavesNoPopRecord(t *testing.T) {
	r := newMockRedis()
	q := newTestRedis(t, r, "test")
	mustEnqueueRedis(t, q, Job{ID: "a", Type: "a"}, Job{ID: "b", Type: "b"}, Job{ID: "c", Type: "c"})
	mustDequeueID(t, q, "c", "c")
	wantEq(t, redisHashLen(r, "test:popped"), 0)
	wantEq(t, redisListLen(r, "test"), 2)
}

type failingWrites struct {
	*mockRedis
	noScripts
	hsetFail bool
	pushFail string
}

type failingScripts struct{ *failingWrites }

func (f *failingScripts) Eval(ctx context.Context, script string, keys []string, args ...any) (any, error) {
	if script == moveScript && ((f.hsetFail && keys[1] == "test:processing") || keys[1] == f.pushFail) {
		return nil, errors.New("script down")
	}
	return f.mockRedis.Eval(ctx, script, keys, args...)
}

func (f *failingWrites) HSet(ctx context.Context, key string, values ...any) error {
	if f.hsetFail && key == "test:processing" {
		return errors.New("hset down")
	}
	return f.mockRedis.HSet(ctx, key, values...)
}

func (f *failingWrites) LPush(ctx context.Context, key string, values ...any) error {
	if key == f.pushFail {
		return errors.New("push down")
	}
	return f.mockRedis.LPush(ctx, key, values...)
}

func (f *failingWrites) HDel(ctx context.Context, key string, fields ...string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return f.mockRedis.HDel(ctx, key, fields...)
}

func runHomedEntry(t *testing.T, job *Job, fw failingWrites, cancelled, scripts bool, wantMain, wantDead int) {
	r := newMockRedis()
	fw.mockRedis = r
	var c RedisClient = &fw
	if scripts {
		c = &failingScripts{&fw}
	}
	q := newTestRedis(t, c, "test")
	if job != nil {
		must(t, q.Enqueue(context.Background(), *job))
	} else {
		_ = r.LPush(context.Background(), "test", "{not json")
	}
	ctx, cancel := context.WithCancel(context.Background())
	if cancelled {
		cancel()
	}
	defer cancel()
	_, _ = q.Dequeue(ctx)
	wantEq(t, redisHashLen(r, "test:popped"), 0)
	wantEq(t, redisListLen(r, "test"), wantMain)
	wantEq(t, redisListLen(r, "test:dead"), wantDead)
}

func TestHomedEntryLeavesNoPopRecord(t *testing.T) {
	exhausted := Job{ID: "j", Type: "x", Attempts: 3, MaxAttempts: 3}
	cases := []struct {
		name       string
		job        *Job
		f          failingWrites
		cancelled  bool
		main, dead int
	}{
		{name: "claimed", job: &Job{ID: "j", Type: "x"}},
		{name: "claimed, caller cancelled", job: &Job{ID: "j", Type: "x"}, cancelled: true},
		{name: "processing write failed", job: &Job{ID: "j", Type: "x"}, f: failingWrites{hsetFail: true}, main: 1},
		{name: "dead-lettered", job: &exhausted, dead: 1},
		{name: "dead-letter push failed", job: &exhausted, f: failingWrites{pushFail: "test:dead"}, main: 1},
		{name: "malformed", dead: 1},
		{name: "quarantine failed", f: failingWrites{pushFail: "test:dead"}, main: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { runHomedEntry(t, tc.job, tc.f, tc.cancelled, false, tc.main, tc.dead) })
		t.Run(tc.name+", scripts", func(t *testing.T) { runHomedEntry(t, tc.job, tc.f, tc.cancelled, true, tc.main, tc.dead) })
	}
}

func TestBadPopFieldGoesBack(t *testing.T) {
	r := newMockRedis()
	q := newTestRedis(t, r, "test")
	_ = r.HSet(context.Background(), "test:popped", "junk", `{"id":"j","type":"x","max_attempts":3}`)
	wantEq(t, mustVal(q.Reclaim(context.Background()))(t), 1)
	mustDequeueID(t, q, "j")
}

func TestCorruptClaimDoesNotStopReclaim(t *testing.T) {
	r, ctx := newMockRedis(), context.Background()
	q := newTestRedis(t, r, "test")
	_ = r.HSet(ctx, "test:popped", "junk", `{"id":"j","type":"x","max_attempts":3}`)
	_ = r.HSet(ctx, "test:processing", "j", "{corrupt")
	_ = mustVal(q.Reclaim(ctx))(t)
	wantEq(t, mustVal(q.Reclaim(ctx))(t), 1)
	wantEq(t, redisListLen(r, "test:dead"), 1)
}

func TestBareClientSendsNoRecordDelete(t *testing.T) {
	b := &opFaultRedis{RedisClient: newMockRedis()}
	q := newTestRedis(t, b, "test")
	mustEnqueueRedis(t, q, Job{ID: "a", Type: "a"}, Job{ID: "b", Type: "b"})
	mustDequeueID(t, q, "b", "b")
	wantEq(t, b.poppedDels, 0)
}

// --- Erase (mock, atomic, mid-move) ---

type plainRedis struct{ RedisClient }

type chaseRedis struct {
	*mockRedis
	queue, job string
}

func (r *chaseRedis) moveInto(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, l := range r.lists {
		r.lists[k] = slices.DeleteFunc(l, func(s string) bool { return s == r.job })
	}
	for _, h := range r.hashes {
		for f, v := range h {
			if strings.Contains(v, "u1-secret") {
				delete(h, f)
			}
		}
	}
	switch key {
	case r.queue + ":processing":
		r.hashes[key] = map[string]string{"v1": string(mustMarshal(processingEntry{Job: r.job}))}
	case r.queue + ":popped":
		r.hashes[key] = map[string]string{"1:tok": r.job}
	default:
		r.lists[key] = append([]string{r.job}, r.lists[key]...)
	}
}

func mustMarshal(v any) []byte { b, _ := json.Marshal(v); return b }

func (r *chaseRedis) LRange(ctx context.Context, key string, start, stop int64) ([]string, error) {
	out, err := r.mockRedis.LRange(ctx, key, start, stop)
	r.moveInto(key)
	return out, err
}

func (r *chaseRedis) HGetAll(ctx context.Context, key string) (map[string]string, error) {
	out, err := r.mockRedis.HGetAll(ctx, key)
	r.moveInto(key)
	return out, err
}

func seedFiveRedisStates(t *testing.T, q *RedisQueue, c RedisClient, name string, mk func(id, user string) Job) {
	t.Helper()
	ctx := context.Background()
	dead := mk("d1", "u1")
	dead.MaxAttempts = 1
	mustEnqueueRedis(t, q, dead)
	must(t, q.Nack(ctx, mustVal(q.Dequeue(ctx))(t)))
	mustEnqueueRedis(t, q, mk("p1", "u1"))
	_ = mustVal(q.Dequeue(ctx))(t)
	later := mk("l1", "u1")
	later.ScheduledAt = time.Now().Add(time.Hour)
	mustEnqueueRedis(t, q, mk("m1", "u1"), mk("m2", "u2"), later)
	must(t, c.HSet(ctx, name+":popped", "1:tok", string(mustJSON(t, mk("o1", "u1")))))
}

func TestEraseRemovesRedisJobs(t *testing.T) {
	r, ctx := newMockRedis(), context.Background()
	q := newTestRedis(t, r, "erase-q")
	seedFiveRedisStates(t, q, r, "erase-q", secretJob)
	must(t, r.LPush(ctx, "erase-q", "not json"))
	app := eraseQueueApp(t)
	dry := mustVal(app.EraseUserData(ctx, "u1", framework.WithEraseDryRun()))(t)
	wantEq(t, len(redisHolds(r, "u1-secret")), 5)
	rep := mustVal(app.EraseUserData(ctx, "u1"))(t)
	checkEq(t, len(redisHolds(r, "u1-secret")), 0)
	checkTrue(t, slices.Equal(redisHolds(r, "u2-secret"), []string{"erase-q"}), "u2 in %v", redisHolds(r, "u2-secret"))
	checkEq(t, len(redisHolds(r, "not json")), 1)
	got, ok := storeResult(rep, "queue_redis:erase-q")
	want, _ := storeResult(dry, "queue_redis:erase-q")
	checkTrue(t, ok && got.RowsAffected == 5 && want.RowsAffected == 5, "rep=%+v dry=%+v", rep.Stores, dry.Stores)
	checkTrue(t, q.Ack(ctx, Job{ID: "p1"}) == nil, "Ack erased claim")
}

func TestClosedRedisQueueLeavesErasure(t *testing.T) {
	q := NewRedisQueue(newMockRedis(), "closed-q")
	wantTrue(t, storeRegistered("queue_redis:closed-q"), "not registered")
	must(t, q.Close())
	checkTrue(t, !storeRegistered("queue_redis:closed-q"), "still registered")
}

func TestEraseSweepIsOneAtomicStep(t *testing.T) {
	r := &chaseRedis{mockRedis: newMockRedis(), queue: "chase-q", job: string(mustJSON(t, secretJob("v1", "u1")))}
	q := newTestRedis(t, r, "chase-q")
	r.moveInto("chase-q")
	n := mustVal(q.eraseUser(context.Background(), "u1", false))(t)
	checkTrue(t, len(redisHolds(r.mockRedis, "u1-secret")) == 0 && n == 1, "n=%d left=%v", n, redisHolds(r.mockRedis, "u1-secret"))
}

type hgetSwapRedis struct {
	*mockRedis
	swap func()
}

func (r *hgetSwapRedis) HGet(ctx context.Context, key, field string) (string, error) {
	v, err := r.mockRedis.HGet(ctx, key, field)
	fireOnce(&r.swap)
	return v, err
}

func TestEraseRefusesWithoutScripts(t *testing.T) {
	ctx := context.Background()
	r := &hgetSwapRedis{mockRedis: newMockRedis()}
	q := newTestRedis(t, plainRedis{r}, "plain-q")
	must(t, q.Enqueue(ctx, secretJob("x", "u1")))
	_ = mustVal(q.Dequeue(ctx))(t)
	bystander := string(mustMarshal(processingEntry{Job: string(mustJSON(t, secretJob("x", "u2")))}))
	r.swap = func() { r.mu.Lock(); r.hashes["plain-q:processing"]["x"] = bystander; r.mu.Unlock() }
	err := err2(q.eraseUser(ctx, "u1", false))
	r.mu.Lock()
	_, held := r.hashes["plain-q:processing"]["x"]
	r.mu.Unlock()
	checkTrue(t, held, "bystander deleted")
	checkTrue(t, err != nil && strings.Contains(err.Error(), "ScriptRunner"), "err=%v", err)
	checkTrue(t, err2(q.eraseUser(ctx, "u1", true)) != nil, "dry run allowed")
}

func TestEraseRefusesInvalidUTF8ID(t *testing.T) {
	ctx, q := context.Background(), newTestRedis(t, newMockRedis(), "utf8-q")
	must(t, q.Enqueue(ctx, secretJob("x", "\xfe")))
	n, err := q.eraseUser(ctx, "\xff", false)
	checkTrue(t, err != nil && n == 0, "n=%d err=%v", n, err)
	checkTrue(t, err2(q.eraseUser(ctx, "\xfe", true)) != nil, "dry run allowed")
}

type scriptClient interface {
	RedisClient
	PopRecorder
	ScriptRunner
}

type eraseMid struct {
	RedisClient
	c     scriptClient
	hooks map[string]func()
	fail  map[string]bool
}

func newEraseMid(c scriptClient) *eraseMid {
	return &eraseMid{RedisClient: c, c: c, hooks: map[string]func(){}, fail: map[string]bool{}}
}

func (e *eraseMid) after(op string) {
	if h := e.hooks[op]; h != nil {
		delete(e.hooks, op)
		h()
	}
}

func (e *eraseMid) RPopHSet(ctx context.Context, list, hash, field string) (string, error) {
	v, err := e.c.RPopHSet(ctx, list, hash, field)
	e.after("RPopHSet")
	return v, err
}

func (e *eraseMid) Eval(ctx context.Context, script string, keys []string, args ...any) (any, error) {
	if script != eraseScript && len(keys) > 1 && e.fail["Eval "+keys[1]] {
		return nil, errors.New("eval down")
	}
	return e.c.Eval(ctx, script, keys, args...)
}

func (e *eraseMid) HSet(ctx context.Context, key string, values ...any) error {
	if e.fail["HSet "+key] {
		return errors.New("hset down")
	}
	return e.c.HSet(ctx, key, values...)
}

func (e *eraseMid) LRange(ctx context.Context, key string, start, stop int64) ([]string, error) {
	v, err := e.c.LRange(ctx, key, start, stop)
	e.after("LRange " + key)
	return v, err
}

func (e *eraseMid) HGet(ctx context.Context, key, field string) (string, error) {
	v, err := e.c.HGet(ctx, key, field)
	e.after("HGet " + key)
	return v, err
}

func (e *eraseMid) HGetAll(ctx context.Context, key string) (map[string]string, error) {
	v, err := e.c.HGetAll(ctx, key)
	e.after("HGetAll " + key)
	return v, err
}

func (e *eraseMid) LPush(ctx context.Context, key string, values ...any) error {
	err := e.c.LPush(ctx, key, values...)
	e.after("LPush " + key)
	return err
}

func midQueue(t *testing.T, e *eraseMid, name string) (*RedisQueue, *time.Time) {
	t.Helper()
	q, now := newClockRedis(t, e, name)
	t.Cleanup(func() {
		_ = e.c.Del(context.Background(), name, name+":processing", name+":dead", name+":delayed", name+":popped")
	})
	return q, now
}

func eraseU1(t *testing.T, q *RedisQueue) func() {
	return func() {
		if _, err := q.eraseUser(context.Background(), "u1", false); err != nil {
			t.Errorf("erase: %v", err)
		}
	}
}

var eraseMidCases = []struct {
	name string
	run  func(t *testing.T, e *eraseMid, q *RedisQueue, now *time.Time, name string)
}{
	{"claim", func(t *testing.T, e *eraseMid, q *RedisQueue, _ *time.Time, _ string) {
		mustEnqueueRedis(t, q, secretJob("a", "u1"), secretJob("b", "u2"))
		e.hooks["RPopHSet"] = eraseU1(t, q)
		mustDequeueID(t, q, "b")
	}},
	{"skip requeue", func(t *testing.T, e *eraseMid, q *RedisQueue, _ *time.Time, _ string) {
		mustEnqueueRedis(t, q, secretJob("a", "u1"))
		e.hooks["RPopHSet"] = eraseU1(t, q)
		mustBeEmpty(t, q, "other")
	}},
	{"dead letter", func(t *testing.T, e *eraseMid, q *RedisQueue, _ *time.Time, _ string) {
		j := secretJob("a", "u1")
		j.Attempts, j.MaxAttempts = 3, 3
		mustEnqueueRedis(t, q, j)
		e.hooks["RPopHSet"] = eraseU1(t, q)
		mustBeEmpty(t, q)
	}},
	{"failed claim restore", func(t *testing.T, e *eraseMid, q *RedisQueue, _ *time.Time, name string) {
		mustEnqueueRedis(t, q, secretJob("a", "u1"))
		e.fail["HSet "+name+":processing"], e.fail["Eval "+name+":processing"] = true, true
		e.hooks["RPopHSet"] = eraseU1(t, q)
		wantTrue(t, err2(q.Dequeue(context.Background())) != nil, "hid failed processing write")
	}},
	{"nack", func(t *testing.T, e *eraseMid, q *RedisQueue, _ *time.Time, name string) {
		mustEnqueueRedis(t, q, secretJob("a", "u1"))
		claimed := mustVal(q.Dequeue(context.Background()))(t)
		e.hooks["HGet "+name+":processing"] = eraseU1(t, q)
		must(t, q.Nack(context.Background(), claimed))
	}},
	{"reclaim", func(t *testing.T, e *eraseMid, q *RedisQueue, now *time.Time, name string) {
		mustEnqueueRedis(t, q, secretJob("a", "u1"))
		_ = mustVal(q.Dequeue(context.Background()))(t)
		*now = now.Add(time.Hour)
		e.hooks["HGetAll "+name+":processing"] = eraseU1(t, q)
		_ = mustVal(q.Reclaim(context.Background()))(t)
	}},
	{"pop put-back", func(t *testing.T, e *eraseMid, q *RedisQueue, now *time.Time, name string) {
		must(t, e.c.HSet(context.Background(), name+":popped", "1:tok", string(mustJSON(t, secretJob("a", "u1")))))
		*now = now.Add(time.Hour)
		e.hooks["HGetAll "+name+":popped"] = eraseU1(t, q)
		_ = mustVal(q.Reclaim(context.Background()))(t)
	}},
	{"replay", func(t *testing.T, e *eraseMid, q *RedisQueue, _ *time.Time, name string) {
		j := secretJob("a", "u1")
		j.MaxAttempts = 1
		mustEnqueueRedis(t, q, j)
		must(t, q.Nack(context.Background(), mustVal(q.Dequeue(context.Background()))(t)))
		e.hooks["LRange "+name+":dead"] = eraseU1(t, q)
		must(t, q.Replay(context.Background(), "a"))
	}},
	{"promote", func(t *testing.T, e *eraseMid, q *RedisQueue, now *time.Time, name string) {
		j := secretJob("a", "u1")
		j.ScheduledAt = now.Add(time.Minute)
		mustEnqueueRedis(t, q, j)
		*now = now.Add(time.Hour)
		e.hooks["LRange "+name+":delayed"] = eraseU1(t, q)
		e.hooks["LPush "+name] = func() { _, _ = q.Dequeue(context.Background()) }
		mustBeEmpty(t, q)
	}},
}

func runEraseMid(t *testing.T, c func(*testing.T) scriptClient) {
	for _, tc := range eraseMidCases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEraseMid(c(t))
			name := "mid-" + randomID()
			q, now := midQueue(t, e, name)
			tc.run(t, e, q, now, name)
			n, err := q.eraseUser(context.Background(), "u1", true)
			checkTrue(t, err == nil && n == 0, "u1 back: %d, %v", n, err)
		})
	}
}

func TestEraseMidMoveDropsJob(t *testing.T) {
	runEraseMid(t, func(*testing.T) scriptClient { return newMockRedis() })
}

func TestEraseMidMoveOnLiveRedis(t *testing.T) {
	runEraseMid(t, func(t *testing.T) scriptClient { return dialLiveRedis(t) })
}

func TestScriptPromoteFailKeepsJob(t *testing.T) {
	m := newMockRedis()
	e := newEraseMid(m)
	q, now := midQueue(t, e, "test")
	j := secretJob("a", "u1")
	j.ScheduledAt = now.Add(time.Minute)
	mustEnqueueRedis(t, q, j)
	*now = now.Add(time.Hour)
	e.fail["Eval test"] = true
	wantTrue(t, err2(q.Dequeue(context.Background())) != nil, "hid failed promote")
	wantEq(t, redisListLen(m, "test:delayed"), 1)
	wantEq(t, redisListLen(m, "test"), 0)
}

// --- Plain (scriptless) Redis replay ---

type replayHookRedis struct {
	*mockRedis
	noScripts
	before              func(op string) error
	twice, lost, resent string
}

func (f *replayHookRedis) run(ctx context.Context, op string) error {
	if f.before != nil {
		if err := f.before(op); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (f *replayHookRedis) reply(key string) error {
	if key != f.lost {
		return nil
	}
	f.lost = ""
	return errors.New("reply lost")
}

func (f *replayHookRedis) LPush(ctx context.Context, key string, values ...any) error {
	if err := f.run(ctx, "LPush "+key); err != nil {
		return err
	}
	if key == f.twice {
		f.twice = ""
		_ = f.mockRedis.LPush(ctx, key, values...)
	}
	return errors.Join(f.mockRedis.LPush(ctx, key, values...), f.reply(key))
}

func (f *replayHookRedis) LRem(ctx context.Context, key string, count int64, value any) (int64, error) {
	if err := f.run(ctx, "LRem "+key); err != nil {
		return 0, err
	}
	n, err := f.mockRedis.LRem(ctx, key, count, value)
	if key == f.resent {
		f.resent = ""
		n, err = f.mockRedis.LRem(ctx, key, count, value)
	}
	return n, errors.Join(err, f.reply(key))
}

func (f *replayHookRedis) once(at string, fault func() error) {
	f.before = func(op string) error {
		if op != at {
			return nil
		}
		f.before = nil
		return fault()
	}
}

func (f *replayHookRedis) dieAt(at string) {
	dead := false
	f.before = func(op string) error {
		dead = dead || op == at
		if dead {
			return errors.New("the process is gone")
		}
		return nil
	}
}

func plainReplayQueue(t *testing.T) (*replayHookRedis, *RedisQueue, string) {
	t.Helper()
	r := &replayHookRedis{mockRedis: newMockRedis()}
	q := newTestRedis(t, r, "test")
	return r, q, driveToFailure(t, q)
}

func wantFailedJobs(t *testing.T, q *RedisQueue, want ...string) {
	t.Helper()
	got := jobIDs(mustVal(q.ListJobs(t.Context(), "failed", 10, 0))(t))
	wantTrue(t, slices.Equal(got, want), "failed = %v, want %v", got, want)
}

func wantReplayRecords(t *testing.T, r *replayHookRedis, want int) {
	t.Helper()
	wantEq(t, len(r.lists["test:replaying"]), want)
}

func mustReplay(t *testing.T, q *RedisQueue, id string) {
	t.Helper()
	wantTrue(t, mustVal(q.ReplayJob(t.Context(), id))(t), "replay returned false")
}

func wantReplayFails(t *testing.T, q *RedisQueue, id string) {
	t.Helper()
	defer func() { _ = recover() }()
	ok, err := q.ReplayJob(t.Context(), id)
	checkTrue(t, !ok && err != nil, "replay = %v, %v", ok, err)
}

func reclaimAfter(t *testing.T, q *RedisQueue, d time.Duration) {
	t.Helper()
	q.now = func() time.Time { return time.Now().Add(d) }
	defer func() { q.now = time.Now }()
	_ = mustVal(q.Reclaim(t.Context()))(t)
}

func wantReplaysCleanly(t *testing.T, r *replayHookRedis, q *RedisQueue, id string) {
	t.Helper()
	wantFailedJobs(t, q, id)
	mustReplay(t, q, id)
	wantReplayRecords(t, r, 0)
	assertSingleReplay(t, q, id)
	reclaimAfter(t, q, time.Hour)
	wantFailedJobs(t, q)
}

func interruptTwice(t *testing.T, q *RedisQueue, id string) {
	t.Helper()
	raw, job, found, err := q.findDead(t.Context(), func(_ string, j Job) bool { return j.ID == id })
	wantTrue(t, err == nil && found, "findDead = %v, %v", found, err)
	q.now = func() time.Time { return time.Now().Add(-time.Minute) }
	defer func() { q.now = time.Now }()
	for range 2 {
		_ = mustVal(q.recordReplay(t.Context(), raw, job.UserID))(t)
	}
	_ = mustVal(q.client.LRem(t.Context(), q.deadLetterQueue, 1, raw))(t)
}

var replayWrites = []string{"LPush test:replaying", "LRem test:dead", "LPush test", "LRem test:replaying"}

func TestRedisReplayWithoutScriptsQueuesOnce(t *testing.T) {
	for _, at := range replayWrites {
		t.Run(at, func(t *testing.T) {
			r, q, id := plainReplayQueue(t)
			var second bool
			r.once(at, func() (err error) { second, err = q.ReplayJob(t.Context(), id); return err })
			first := mustVal(q.ReplayJob(t.Context(), id))(t)
			checkTrue(t, first != second, "both reported %v", first)
			wantFailedJobs(t, q)
			wantReplayRecords(t, r, 0)
			assertSingleReplay(t, q, id)
		})
	}
}

func TestRedisReplayWithoutScriptsKeepsAFailedReplay(t *testing.T) {
	faults := map[string]func() error{
		"error": func() error { return errors.New("redis down") },
		"panic": func() error { panic("client died") },
	}
	for _, at := range replayWrites[:3] {
		for name, fault := range faults {
			t.Run(at+" "+name, func(t *testing.T) {
				r, q, id := plainReplayQueue(t)
				r.once(at, fault)
				wantReplayFails(t, q, id)
				wantFailedJobs(t, q, id)
				mustReplay(t, q, id)
				assertSingleReplay(t, q, id)
				reclaimAfter(t, q, time.Minute)
				wantFailedJobs(t, q)
			})
		}
	}
}

func TestRedisReplayWithoutScriptsSurvivesACancelledRequest(t *testing.T) {
	for _, at := range replayWrites[1:3] {
		t.Run(at, func(t *testing.T) {
			r, q, id := plainReplayQueue(t)
			ctx, cancel := context.WithCancel(t.Context())
			r.once(at, func() error { cancel(); return nil })
			ok, err := q.ReplayJob(ctx, id)
			wantTrue(t, !ok && errors.Is(err, context.Canceled), "got %v, %v", ok, err)
			wantFailedJobs(t, q, id)
			mustReplay(t, q, id)
			assertSingleReplay(t, q, id)
			reclaimAfter(t, q, time.Minute)
			wantFailedJobs(t, q)
		})
	}
}

func TestRedisStalledReplayTakesBackTheReclaimedCopy(t *testing.T) {
	for name, pushErr := range map[string]error{"push succeeds": nil, "push fails": errors.New("redis down")} {
		t.Run(name, func(t *testing.T) {
			r, q, id := plainReplayQueue(t)
			r.once("LPush test", func() error { reclaimAfter(t, q, time.Minute); wantFailedJobs(t, q, id); return pushErr })
			ok, err := q.ReplayJob(t.Context(), id)
			wantTrue(t, ok == (pushErr == nil) && errors.Is(err, pushErr), "got %v, %v", ok, err)
			if pushErr != nil {
				wantFailedJobs(t, q, id)
				return
			}
			wantFailedJobs(t, q)
			assertSingleReplay(t, q, id)
		})
	}
}

func TestRedisReplayStalledBeforeItsClaimLosesNothing(t *testing.T) {
	faults := map[string]func(*replayHookRedis){
		"push fails":       func(r *replayHookRedis) { r.once("LPush test", func() error { return errors.New("redis down") }) },
		"crash":            func(r *replayHookRedis) { r.dieAt("LPush test") },
		"claim reply lost": func(r *replayHookRedis) { r.lost = "test:dead" },
	}
	for name, fault := range faults {
		t.Run(name, func(t *testing.T) {
			r, q, id := plainReplayQueue(t)
			r.once("LRem test:dead", func() error {
				reclaimAfter(t, q, time.Minute)
				wantReplayRecords(t, r, 1)
				fault(r)
				return nil
			})
			wantReplayFails(t, q, id)
			r.before = nil
			reclaimAfter(t, q, 2*time.Minute)
			wantReplaysCleanly(t, r, q, id)
		})
	}
}

func TestRedisReplayCleansUpOldRecordsFirst(t *testing.T) {
	r, q, id := plainReplayQueue(t)
	r.dieAt("LRem test:dead")
	wantReplayFails(t, q, id)
	q.now = func() time.Time { return time.Now().Add(time.Minute) }
	reclaiming := false
	r.before = func(op string) error {
		if op != "LRem test:replaying" || reclaiming {
			return nil
		}
		reclaiming = true
		defer func() { reclaiming = false }()
		return err2(q.Reclaim(t.Context()))
	}
	mustReplay(t, q, id)
	wantFailedJobs(t, q)
	wantReplayRecords(t, r, 0)
}

func TestRedisReplayRetriesItsCleanup(t *testing.T) {
	r, q, id := plainReplayQueue(t)
	r.once("LRem test:replaying", func() error { return errors.New("redis down") })
	mustReplay(t, q, id)
	wantReplayRecords(t, r, 0)
}

func TestRedisScriptedReplayClearsOldRecords(t *testing.T) {
	r, q, id := plainReplayQueue(t)
	r.dieAt("LRem test:dead")
	wantReplayFails(t, q, id)
	r.before = nil
	scripted := newTestRedis(t, r.mockRedis, "test")
	mustReplay(t, scripted, id)
	wantReplayRecords(t, r, 0)
	assertSingleReplay(t, scripted, id)
}

func TestRedisResentReplayClaimLosesNothing(t *testing.T) {
	r, q, id := plainReplayQueue(t)
	r.resent = "test:dead"
	ok, err := q.ReplayJob(t.Context(), id)
	wantTrue(t, !ok && err == nil, "got %v, %v", ok, err)
	reclaimAfter(t, q, time.Minute)
	wantReplaysCleanly(t, r, q, id)
}

func TestRedisReplayDropsAResentRecord(t *testing.T) {
	r, q, id := plainReplayQueue(t)
	r.twice = "test:replaying"
	mustReplay(t, q, id)
	wantReplayRecords(t, r, 0)
	reclaimAfter(t, q, time.Hour)
	wantFailedJobs(t, q)
}

func TestRedisResentReclaimClaimLosesNothing(t *testing.T) {
	r, q, id := plainReplayQueue(t)
	r.dieAt("LPush test")
	wantReplayFails(t, q, id)
	r.before, r.resent = nil, "test:replaying"
	reclaimAfter(t, q, time.Minute)
	reclaimAfter(t, q, time.Hour)
	wantReplaysCleanly(t, r, q, id)
}

func TestRedisReplayThatLostTheRaceLeavesNoRecord(t *testing.T) {
	for _, at := range []string{"LPush test:replaying", "LRem test:dead"} {
		t.Run(at, func(t *testing.T) {
			r, q, id := plainReplayQueue(t)
			r.once(at, func() error { mustReplay(t, q, id); return nil })
			ok, err := q.ReplayJob(t.Context(), id)
			wantTrue(t, !ok && err == nil, "got %v, %v", ok, err)
			wantReplayRecords(t, r, 0)
			reclaimAfter(t, q, time.Hour)
			wantFailedJobs(t, q)
		})
	}
}

func TestRedisStalledReclaimDoesNotListAReplayedJob(t *testing.T) {
	r, q, id := plainReplayQueue(t)
	r.dieAt("LPush test")
	wantReplayFails(t, q, id)
	r.once("LRem test:replaying", func() error { reclaimAfter(t, q, time.Hour); mustReplay(t, q, id); return nil })
	reclaimAfter(t, q, time.Minute)
	wantFailedJobs(t, q)
}

func TestRedisReplaySweepsARecordWrittenDuringItsCleanup(t *testing.T) {
	r, q, id := plainReplayQueue(t)
	r.dieAt("LRem test:dead")
	wantReplayFails(t, q, id)
	r.before = nil
	other := &replayHookRedis{mockRedis: r.mockRedis}
	reclaimer := newTestRedis(t, other, "test")
	reclaimer.now = func() time.Time { return time.Now().Add(time.Minute) }
	hasRead, sweeping, claiming, swept := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	other.before = func(op string) error {
		if op == "LPush test:replaying" {
			close(hasRead)
			<-sweeping
		} else if op == "LRem test:replaying" {
			close(claiming)
			<-swept
		}
		return nil
	}
	cleanups := 0
	r.before = func(op string) error {
		if op == "LRem test:replaying" {
			if cleanups++; cleanups == 1 {
				close(sweeping)
				<-claiming
			} else if cleanups == 2 {
				close(swept)
			}
		}
		return nil
	}
	reclaimed := make(chan error, 1)
	go func() { reclaimed <- err2(reclaimer.Reclaim(t.Context())) }()
	<-hasRead
	mustReplay(t, q, id)
	must(t, <-reclaimed)
	wantReplayRecords(t, r, 0)
	wantFailedJobs(t, q)
}

func TestRedisReplayLeavesOtherJobsRecordsAlone(t *testing.T) {
	r, q, a := plainReplayQueue(t)
	r.dieAt("LPush test")
	wantReplayFails(t, q, a)
	r.before = nil
	b := driveToFailure(t, q)
	mustReplay(t, q, b)
	reclaimAfter(t, q, time.Minute)
	wantFailedJobs(t, q, a)
}

func TestRedisReplayDropsARecordWhoseReplyWasLost(t *testing.T) {
	r, q, id := plainReplayQueue(t)
	r.lost = "test:replaying"
	wantReplayFails(t, q, id)
	wantReplayRecords(t, r, 0)
	wantFailedJobs(t, q, id)
}

func TestRedisReclaimPutsBackAnInterruptedReplay(t *testing.T) {
	for at, listed := range map[string]int{"LRem test:dead": 1, "LPush test": 0} {
		t.Run(at, func(t *testing.T) {
			r, q, id := plainReplayQueue(t)
			r.dieAt(at)
			wantReplayFails(t, q, id)
			r.before = nil
			reclaimAfter(t, q, 0)
			wantEq(t, len(r.lists["test:dead"]), listed)
			reclaimAfter(t, q, time.Minute)
			mustBeEmpty(t, q)
			wantReplaysCleanly(t, r, q, id)
		})
	}
}

func TestRedisReclaimKeepsBothJobsOfOneID(t *testing.T) {
	r := &replayHookRedis{mockRedis: newMockRedis()}
	q := newTestRedis(t, r, "test")
	for range 2 {
		must(t, q.Enqueue(t.Context(), Job{ID: "x", Type: "t", MaxAttempts: 1, CreatedAt: time.Unix(1, 0).UTC()}))
		must(t, q.Nack(t.Context(), mustVal(q.Dequeue(t.Context()))(t)))
	}
	r.dieAt("LPush test")
	wantReplayFails(t, q, "x")
	r.before = nil
	reclaimAfter(t, q, time.Minute)
	wantFailedJobs(t, q, "x", "x")
}

func testConcurrentReclaimsRestoreOnce(t *testing.T, twoRecords bool) {
	t.Helper()
	for _, at := range []string{"LPush test:replaying", "LRem test:replaying", "LPush test:dead"} {
		t.Run(at, func(t *testing.T) {
			r, q, id := plainReplayQueue(t)
			d := time.Minute
			if twoRecords {
				interruptTwice(t, q, id)
				d = 0
			} else {
				r.dieAt("LPush test")
				wantReplayFails(t, q, id)
			}
			r.once(at, func() error { reclaimAfter(t, q, d); return nil })
			reclaimAfter(t, q, d)
			wantReplayRecords(t, r, 1)
			wantReplaysCleanly(t, r, q, id)
		})
	}
}

func TestRedisConcurrentReclaimsRestoreOnce(t *testing.T) {
	testConcurrentReclaimsRestoreOnce(t, false)
}

func TestRedisConcurrentReclaimsOfTwoRecordsRestoreOnce(t *testing.T) {
	testConcurrentReclaimsRestoreOnce(t, true)
}

func TestRedisLateReclaimLeavesAReplayedJobAlone(t *testing.T) {
	r, q, id := plainReplayQueue(t)
	r.dieAt("LPush test")
	wantReplayFails(t, q, id)
	r.once("LPush test:replaying", func() error { reclaimAfter(t, q, time.Minute); mustReplay(t, q, id); return nil })
	reclaimAfter(t, q, time.Minute)
	wantFailedJobs(t, q)
	assertSingleReplay(t, q, id)
}

func TestEraseReachesAnInterruptedReplay(t *testing.T) {
	r := newMockRedis()
	plain := newTestRedis(t, plainRedis{r}, "test")
	_ = mustVal(plain.recordReplay(t.Context(), string(mustJSON(t, secretJob("a", "u1"))), "u1"))(t)
	wantEq(t, mustVal(newTestRedis(t, r, "test").eraseUser(t.Context(), "u1", false))(t), 1)
	wantEq(t, len(redisHolds(r, "u1-secret")), 0)
}

func TestEraseReachesAReclaimedReplay(t *testing.T) {
	r := &replayHookRedis{mockRedis: newMockRedis()}
	q := newTestRedis(t, r, "test")
	_ = mustVal(q.recordReplay(t.Context(), string(mustJSON(t, secretJob("a", "u1"))), "u1"))(t)
	r.dieAt("LPush test:dead")
	q.now = func() time.Time { return time.Now().Add(time.Minute) }
	wantTrue(t, err2(q.Reclaim(t.Context())) != nil, "hid failed restore")
	wantEq(t, mustVal(newTestRedis(t, r.mockRedis, "test").eraseUser(t.Context(), "u1", false))(t), 1)
}

// --- Live Redis RESP client & tests (skipped unless GOFASTR_TEST_REDIS is set) ---

type liveRedis struct {
	mu   sync.Mutex
	conn net.Conn
	r    *bufio.Reader
}

func dialLiveRedis(t *testing.T) *liveRedis {
	t.Helper()
	addr := os.Getenv("GOFASTR_TEST_REDIS")
	if addr == "" {
		t.Skip("GOFASTR_TEST_REDIS is not set; the live Redis tests need a server")
	}
	conn := mustVal(net.DialTimeout("tcp", addr, 5*time.Second))(t)
	t.Cleanup(func() { _ = conn.Close() })
	return &liveRedis{conn: conn, r: bufio.NewReader(conn)}
}

func (c *liveRedis) do(args ...any) (any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var b strings.Builder
	fmt.Fprintf(&b, "*%d\r\n", len(args))
	for _, a := range args {
		s := fmt.Sprint(a)
		if v, ok := a.([]byte); ok {
			s = string(v)
		}
		fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(s), s)
	}
	if _, err := c.conn.Write([]byte(b.String())); err != nil {
		return nil, err
	}
	return c.read()
}

func (c *liveRedis) readBulk(header string) (any, error) {
	n, err := strconv.Atoi(header)
	if err != nil || n < 0 {
		return nil, err
	}
	buf := make([]byte, n+2)
	if _, err := io.ReadFull(c.r, buf); err != nil {
		return nil, err
	}
	return string(buf[:n]), nil
}

func (c *liveRedis) readArray(header string) (any, error) {
	n, err := strconv.Atoi(header)
	if err != nil || n < 0 {
		return nil, err
	}
	out := make([]any, n)
	for i := range out {
		if out[i], err = c.read(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (c *liveRedis) read() (any, error) {
	line, err := c.r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	line = strings.TrimSuffix(line, "\r\n")
	if line == "" {
		return nil, errors.New("resp: empty line")
	}
	switch line[0] {
	case '+':
		return line[1:], nil
	case '-':
		return nil, errors.New(line[1:])
	case ':':
		return strconv.ParseInt(line[1:], 10, 64)
	case '$':
		return c.readBulk(line[1:])
	case '*':
		return c.readArray(line[1:])
	}
	return nil, fmt.Errorf("resp: unknown reply %q", line)
}

func (c *liveRedis) strs(v any, err error) ([]string, error) {
	if err != nil {
		return nil, err
	}
	arr, _ := v.([]any)
	out := make([]string, len(arr))
	for i, e := range arr {
		out[i] = fmt.Sprint(e)
	}
	return out, nil
}

func (c *liveRedis) optStr(v any, err error) (string, error) {
	if err == nil && v == nil {
		return "", ErrRedisEmpty
	}
	s, _ := v.(string)
	return s, err
}

func (c *liveRedis) LPush(_ context.Context, key string, values ...any) error {
	return err2(c.do(append([]any{"LPUSH", key}, values...)...))
}
func (c *liveRedis) RPop(_ context.Context, key string) (string, error) {
	return c.optStr(c.do("RPOP", key))
}
func (c *liveRedis) HGet(_ context.Context, key, field string) (string, error) {
	return c.optStr(c.do("HGET", key, field))
}
func (c *liveRedis) HSet(_ context.Context, key string, values ...any) error {
	return err2(c.do(append([]any{"HSET", key}, values...)...))
}
func (c *liveRedis) HGetAll(_ context.Context, key string) (map[string]string, error) {
	l, err := c.strs(c.do("HGETALL", key))
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(l)/2)
	for i := 0; i+1 < len(l); i += 2 {
		out[l[i]] = l[i+1]
	}
	return out, nil
}
func (c *liveRedis) HDel(_ context.Context, key string, fields ...string) error {
	args := []any{"HDEL", key}
	for _, f := range fields {
		args = append(args, f)
	}
	return err2(c.do(args...))
}
func (c *liveRedis) Del(_ context.Context, keys ...string) error {
	args := []any{"DEL"}
	for _, k := range keys {
		args = append(args, k)
	}
	return err2(c.do(args...))
}
func (c *liveRedis) LRange(_ context.Context, key string, start, stop int64) ([]string, error) {
	return c.strs(c.do("LRANGE", key, start, stop))
}
func (c *liveRedis) LRem(_ context.Context, key string, count int64, value any) (int64, error) {
	v, err := c.do("LREM", key, count, value)
	n, _ := v.(int64)
	return n, err
}
func (c *liveRedis) LLen(_ context.Context, key string) (int64, error) {
	v, err := c.do("LLEN", key)
	n, _ := v.(int64)
	return n, err
}
func (c *liveRedis) Eval(_ context.Context, script string, keys []string, args ...any) (any, error) {
	all := []any{"EVAL", script, len(keys)}
	for _, k := range keys {
		all = append(all, k)
	}
	return c.do(append(all, args...)...)
}

const livePopScript = `local v = redis.call('RPOP', KEYS[1]); if not v then return false end; redis.call('HSET', KEYS[2], ARGV[1], v); return v`

func (c *liveRedis) RPopHSet(ctx context.Context, list, hash, field string) (string, error) {
	return c.optStr(c.Eval(ctx, livePopScript, []string{list, hash}, field))
}

func newLiveQueue(t *testing.T, prefix string, plain bool) (*liveRedis, *RedisQueue, string) {
	t.Helper()
	c, name := dialLiveRedis(t), prefix+randomID()
	var client RedisClient = c
	if plain {
		client = plainRedis{c}
	}
	q := newTestRedis(t, client, name)
	t.Cleanup(func() {
		_ = c.Del(context.Background(), name, name+":processing", name+":dead", name+":delayed", name+":popped", name+":replaying")
	})
	return c, q, name
}

func liveHolds(t *testing.T, c *liveRedis, name, s string) int {
	t.Helper()
	n, ctx := 0, context.Background()
	for _, k := range []string{name, name + ":dead", name + ":delayed"} {
		for _, v := range mustVal(c.LRange(ctx, k, 0, -1))(t) {
			if strings.Contains(v, s) {
				n++
			}
		}
	}
	for _, k := range []string{name + ":processing", name + ":popped"} {
		for _, v := range mustVal(c.HGetAll(ctx, k))(t) {
			if strings.Contains(v, s) {
				n++
			}
		}
	}
	return n
}

func deepJob(id, user string, depth int) Job {
	j := secretJob(id, user)
	j.Payload = json.RawMessage(`{"to":"` + user + `-secret","deep":` + strings.Repeat("[", depth) + strings.Repeat("]", depth) + `}`)
	return j
}

func TestEraseScriptOnLiveRedis(t *testing.T) {
	ctx := context.Background()
	c, q, name := newLiveQueue(t, "live-erase-", false)
	seedFiveRedisStates(t, q, c, name, secretJob)
	dup := string(mustJSON(t, secretJob("m3", "u1")))
	for _, v := range []string{dup, dup, "not json", `{"user_id":5,"to":"num-secret"}`, `{"user_id":"u1x","to":"uix-secret"}`, `{"user_id":["u1"],"to":"arr-secret"}`} {
		must(t, c.LPush(ctx, name, v))
	}
	must(t, c.HSet(ctx, name+":popped", "2:tok", "{"))
	wantEq(t, liveHolds(t, c, name, "u1-secret"), 7)
	wantEq(t, mustVal(q.eraseUser(ctx, "u1", true))(t), 7)
	wantEq(t, liveHolds(t, c, name, "u1-secret"), 7)
	wantEq(t, mustVal(q.eraseUser(ctx, "u1", false))(t), 7)
	checkEq(t, liveHolds(t, c, name, "u1-secret"), 0)
	for _, s := range []string{"u2-secret", "not json", "num-secret", "uix-secret", "arr-secret"} {
		checkEq(t, liveHolds(t, c, name, s), 1, s)
	}
	h, _ := c.HGetAll(ctx, name+":popped")
	checkEq(t, h["2:tok"], "{")
}

func TestEraseDeepPayloadOnLiveRedis(t *testing.T) {
	ctx := context.Background()
	c, q, name := newLiveQueue(t, "live-deep-", false)
	seedFiveRedisStates(t, q, c, name, func(id, user string) Job { return deepJob(id, user, 1500) })
	nested := secretJob("n1", "u2")
	nested.Payload = json.RawMessage(`{"user_id":"u1","inner":{"user_id":"u1"}}`)
	must(t, q.Enqueue(ctx, nested))
	wantEq(t, mustVal(q.eraseUser(ctx, "u1", true))(t), 5)
	wantEq(t, mustVal(q.eraseUser(ctx, "u1", false))(t), 5)
	checkEq(t, mustVal(q.eraseUser(ctx, "u2", true))(t), 2)
}

func TestEraseScanSkipsStringsOnLiveRedis(t *testing.T) {
	ctx := context.Background()
	c, q, name := newLiveQueue(t, "live-scan-", false)
	tricky := json.RawMessage(`{"s":"\"user_id\":\"u1\" ]}{[,:","k":"\\","t":"}"}`)
	odd := `u"<1\` + "\u2028"
	jobs := []Job{secretJob("a", "u1"), secretJob("b", "u2"), secretJob("c", odd), secretJob("d", "u1x")}
	for i := range jobs {
		jobs[i].Payload = tricky
	}
	mustEnqueueRedis(t, q, append(jobs, Job{ID: "e", Type: "t", Payload: tricky}, Job{ID: "f", Type: "t", Payload: json.RawMessage(`{"user_id":"u1"}`)})...)
	for _, tc := range []struct {
		user string
		want int
	}{{"u1", 1}, {odd, 1}, {"u2", 1}, {"u", 0}, {"", 0}} {
		checkEq(t, mustVal(q.eraseUser(ctx, tc.user, true))(t), tc.want, tc.user)
	}
	wantEq(t, mustVal(q.eraseUser(ctx, odd, false))(t), 1)
	l, _ := c.LRange(ctx, name, 0, -1)
	checkEq(t, len(l), 5)
}

func TestLiveRedisReplayWithoutScriptsQueuesOnce(t *testing.T) {
	_, q, _ := newLiveQueue(t, "plain-replay-", true)
	for range 50 {
		id := driveToFailure(t, q)
		assertConcurrentReplayOnce(t, t.Context(), q, id)
		assertSingleReplay(t, q, id)
	}
}

func TestLiveRedisConcurrentReclaimsRestoreOnce(t *testing.T) {
	c, q, _ := newLiveQueue(t, "plain-replay-", true)
	for range 100 {
		id := driveToFailure(t, q)
		interruptTwice(t, q, id)
		var wg sync.WaitGroup
		for range 3 {
			wg.Go(func() {
				if _, err := q.Reclaim(context.Background()); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		wantFailedJobs(t, q, id)
		must(t, c.Del(t.Context(), q.deadLetterQueue))
	}
}

func TestLiveRedisEraseReachesAnInterruptedReplay(t *testing.T) {
	c, plain, name := newLiveQueue(t, "plain-replay-", true)
	for _, user := range []string{"u1", "u2"} {
		_ = mustVal(plain.recordReplay(t.Context(), string(mustJSON(t, secretJob("a", user))), user))(t)
	}
	q := newTestRedis(t, c, name)
	wantEq(t, mustVal(q.eraseUser(t.Context(), "u1", false))(t), 1)
	wantEq(t, len(mustVal(c.LRange(t.Context(), q.replayingQueue, 0, -1))(t)), 1)
}

type memQueueAction struct {
	Kind string
	ID   string
}

type memQueueState struct {
	Stats         JobStats
	FailedList    []Job
	AllList       []Job
	PendingJobs   []Job
	InflightIDs   []string
	DeadIDs       []string
	ExpectedUsers map[string]string
	LastAction    memQueueAction
	LastReplayed  bool
	LastReplayErr error
}

type memQueueDriver struct {
	q         *MemoryQueue
	nextID    int
	inflight  map[string]Job
	userByJob map[string]string
}

func (d *memQueueDriver) Init(ctx context.Context) (memQueueState, error) {
	if d.q != nil {
		_ = d.q.Close()
	}
	d.q = NewMemoryQueue(0)
	d.nextID = 0
	d.inflight = map[string]Job{}
	d.userByJob = map[string]string{}
	return d.snapshot(ctx, memQueueAction{}, false, nil)
}

func (d *memQueueDriver) Close() error {
	if d.q != nil {
		return d.q.Close()
	}
	return nil
}

func (d *memQueueDriver) Apply(ctx context.Context, a memQueueAction) (memQueueState, error) {
	var replayed bool
	var replayErr error
	var err error
	switch a.Kind {
	case "enqueue":
		err = d.enqueueNext(ctx)
	case "dequeue":
		err = d.dequeueOne(ctx)
	case "ack":
		err = d.finishInflight(ctx, a.ID, d.q.Ack)
	case "nack":
		err = d.finishInflight(ctx, a.ID, d.q.Nack)
	case "replay-dead", "replay-unknown", "replay-inflight":
		replayed, replayErr = d.q.ReplayJob(ctx, a.ID)
	}
	if err != nil {
		return memQueueState{}, err
	}
	return d.snapshot(ctx, a, replayed, replayErr)
}

func (d *memQueueDriver) enqueueNext(ctx context.Context) error {
	d.nextID++
	id := fmt.Sprintf("job-%d", d.nextID)
	uid := fmt.Sprintf("user-%d", (d.nextID%3)+1)
	d.userByJob[id] = uid
	return d.q.Enqueue(ctx, Job{ID: id, Type: "work", MaxAttempts: (d.nextID % 3) + 1, UserID: uid})
}

func (d *memQueueDriver) dequeueOne(ctx context.Context) error {
	job, err := d.q.Dequeue(ctx, "work")
	if errors.Is(err, ErrNoJob) {
		return nil
	}
	if err != nil {
		return err
	}
	d.inflight[job.ID] = job
	return nil
}

func (d *memQueueDriver) finishInflight(ctx context.Context, id string, settle func(context.Context, Job) error) error {
	job, ok := d.inflight[id]
	if !ok {
		return nil
	}
	delete(d.inflight, id)
	return settle(ctx, job)
}

func (d *memQueueDriver) snapshot(ctx context.Context, last memQueueAction, replayed bool, replayErr error) (memQueueState, error) {
	stats, err := d.q.Stats(ctx)
	if err != nil {
		return memQueueState{}, err
	}
	failed, err := d.q.ListJobs(ctx, "failed", 500, 0)
	if err != nil {
		return memQueueState{}, err
	}
	all, err := d.q.ListJobs(ctx, "all", 500, 0)
	if err != nil {
		return memQueueState{}, err
	}
	d.q.pmu.Lock()
	pending := make([]Job, 0, len(d.q.pending.items))
	for _, pj := range d.q.pending.items {
		pending = append(pending, pj.job)
	}
	d.q.pmu.Unlock()
	inflightIDs := make([]string, 0, len(d.inflight))
	for id := range d.inflight {
		inflightIDs = append(inflightIDs, id)
	}
	slices.Sort(inflightIDs)
	deadIDs := make([]string, 0, len(failed))
	for _, j := range failed {
		deadIDs = append(deadIDs, j.ID)
	}
	users := make(map[string]string, len(d.userByJob))
	for k, v := range d.userByJob {
		users[k] = v
	}
	return memQueueState{
		Stats:         stats,
		FailedList:    failed,
		AllList:       all,
		PendingJobs:   pending,
		InflightIDs:   inflightIDs,
		DeadIDs:       deadIDs,
		ExpectedUsers: users,
		LastAction:    last,
		LastReplayed:  replayed,
		LastReplayErr: replayErr,
	}, nil
}

func memQueueActions() temporal.Generator[memQueueState, memQueueAction] {
	return temporal.Weighted(
		temporal.WeightedEntry[memQueueState, memQueueAction]{Weight: 30, Generator: func(memQueueState) temporal.Tree[memQueueAction] {
			return temporal.Leaf(memQueueAction{Kind: "enqueue"})
		}},
		temporal.WeightedEntry[memQueueState, memQueueAction]{Weight: 35, Generator: func(memQueueState) temporal.Tree[memQueueAction] {
			return temporal.Leaf(memQueueAction{Kind: "dequeue"})
		}},
		temporal.WeightedEntry[memQueueState, memQueueAction]{Weight: 15, Generator: func(s memQueueState) temporal.Tree[memQueueAction] {
			return memQueueIDActions("ack", s.InflightIDs)
		}},
		temporal.WeightedEntry[memQueueState, memQueueAction]{Weight: 30, Generator: func(s memQueueState) temporal.Tree[memQueueAction] {
			return memQueueIDActions("nack", s.InflightIDs)
		}},
		temporal.WeightedEntry[memQueueState, memQueueAction]{Weight: 15, Generator: func(s memQueueState) temporal.Tree[memQueueAction] {
			return memQueueIDActions("replay-dead", s.DeadIDs)
		}},
		temporal.WeightedEntry[memQueueState, memQueueAction]{Weight: 5, Generator: func(s memQueueState) temporal.Tree[memQueueAction] {
			return memQueueIDActions("replay-inflight", s.InflightIDs)
		}},
		temporal.WeightedEntry[memQueueState, memQueueAction]{Weight: 5, Generator: func(memQueueState) temporal.Tree[memQueueAction] {
			return temporal.Leaf(memQueueAction{Kind: "replay-unknown", ID: "missing-job"})
		}},
	)
}

func memQueueIDActions(kind string, ids []string) temporal.Tree[memQueueAction] {
	acts := make([]memQueueAction, 0, len(ids))
	for _, id := range ids {
		acts = append(acts, memQueueAction{Kind: kind, ID: id})
	}
	return temporal.Leaves(acts...)
}

func memQueueStatsMatchList(s memQueueState) bool {
	total := 0
	for k, v := range s.Stats {
		if k != "failed" {
			return false
		}
		total += v
	}
	return s.Stats["failed"] == len(s.FailedList) && total == len(s.AllList)
}

func memQueuePreservesUserID(s memQueueState) bool {
	for _, j := range s.FailedList {
		if j.UserID != s.ExpectedUsers[j.ID] {
			return false
		}
	}
	return true
}

func memQueueDeadExhausted(s memQueueState) bool {
	for _, j := range s.FailedList {
		if j.MaxAttempts > 0 && j.Attempts < j.MaxAttempts {
			return false
		}
	}
	return true
}

func memQueueReplayRequeuedOnce(pending []Job, id string) bool {
	hits := 0
	for _, j := range pending {
		if j.ID != id {
			continue
		}
		if j.Attempts != 0 {
			return false
		}
		hits++
	}
	return hits == 1
}

func memQueueReplayTruthful(s memQueueState) bool {
	if s.LastReplayErr != nil {
		return false
	}
	switch s.LastAction.Kind {
	case "replay-dead":
		return s.LastReplayed &&
			!slices.Contains(s.DeadIDs, s.LastAction.ID) &&
			memQueueReplayRequeuedOnce(s.PendingJobs, s.LastAction.ID)
	case "replay-unknown", "replay-inflight":
		return !s.LastReplayed
	default:
		return true
	}
}

func memQueueProperties() []temporal.Property[memQueueState] {
	return []temporal.Property[memQueueState]{
		{Name: "stats-matches-list-jobs", Formula: temporal.AlwaysPred("Stats keys match ListJobs counts", memQueueStatsMatchList)},
		{Name: "list-jobs-preserves-user-id", Formula: temporal.AlwaysPred("every dead job carries its enqueued UserID", memQueuePreservesUserID)},
		{Name: "dead-jobs-exhausted-attempts", Formula: temporal.AlwaysPred("dead jobs reached MaxAttempts", memQueueDeadExhausted)},
		{Name: "replay-reports-truthfully", Formula: temporal.AlwaysPred("ReplayJob returns true iff replaying a dead job", memQueueReplayTruthful)},
	}
}

func TestPropertyMemoryQueueTemporal(t *testing.T) {
	drv := &memQueueDriver{}
	t.Cleanup(func() { _ = drv.Close() })
	res := temporal.Check(t, context.Background(), temporal.Config[memQueueState, memQueueAction]{
		Driver:          drv,
		Properties:      memQueueProperties(),
		Actions:         memQueueActions(),
		Seed:            404,
		MaxSteps:        400,
		ExitOnViolation: true,
	})
	if res.Steps != 401 {
		t.Fatalf("expected 401 steps, got %d", res.Steps)
	}
	deadSeen, replayDead := 0, 0
	for _, s := range res.Trace.Steps {
		if len(s.State.DeadIDs) > 0 {
			deadSeen++
		}
		if s.Action != nil && s.Action.Kind == "replay-dead" {
			replayDead++
		}
	}
	if deadSeen == 0 || replayDead == 0 {
		t.Fatalf("vacuous queue property run: deadSeen=%d replayDead=%d", deadSeen, replayDead)
	}
}
