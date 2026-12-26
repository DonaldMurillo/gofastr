package cron

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/reexectest"
	"github.com/lib/pq"
)

type stubLease struct {
	held     bool
	released chan struct{}
}

func newStubLease(held bool) *stubLease { return &stubLease{held: held, released: make(chan struct{})} }
func (l *stubLease) Acquire(context.Context) (bool, func(), error) {
	if !l.held {
		return false, nil, nil
	}
	return true, func() {
		select {
		case <-l.released:
		default:
			close(l.released)
		}
	}, nil
}

type funcLease func(context.Context) (bool, func(), error)

func (f funcLease) Acquire(ctx context.Context) (bool, func(), error) { return f(ctx) }

type tickBook struct {
	mu   sync.Mutex
	last time.Time
}

type fakeTickLease struct{ book *tickBook }

func (l fakeTickLease) Acquire(context.Context) (bool, func(), error) { return true, func() {}, nil }
func (l fakeTickLease) AcquireTick(_ context.Context, tick time.Time) (bool, func(), error) {
	l.book.mu.Lock()
	defer l.book.mu.Unlock()
	if !tick.After(l.book.last) {
		return false, nil, nil
	}
	l.book.last = tick
	return true, func() {}, nil
}

type releaseLog struct {
	mu       sync.Mutex
	n        int
	released map[int]chan struct{}
}

func newReleaseLog() *releaseLog { return &releaseLog{released: map[int]chan struct{}{}} }
func (l *releaseLog) Acquire(context.Context) (bool, func(), error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.n++
	ch := make(chan struct{})
	l.released[l.n] = ch
	var once sync.Once
	return true, func() { once.Do(func() { close(ch) }) }, nil
}
func (l *releaseLog) done(i int) <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.released[i]
}

type tickReleaseLog struct{ *releaseLog }

func (l tickReleaseLog) AcquireTick(ctx context.Context, _ time.Time) (bool, func(), error) {
	return l.Acquire(ctx)
}

type mutexLease struct {
	held     atomic.Bool
	refusals atomic.Int32
}

func (l *mutexLease) Acquire(context.Context) (bool, func(), error) {
	if !l.held.CompareAndSwap(false, true) {
		l.refusals.Add(1)
		return false, nil, nil
	}
	return true, func() { l.held.Store(false) }, nil
}

type flakyLease struct {
	mutexLease
	calls atomic.Int32
}

func (l *flakyLease) Acquire(ctx context.Context) (bool, func(), error) {
	if l.calls.Add(1) == 1 {
		return false, nil, errors.New("lease store reconnecting")
	}
	return l.mutexLease.Acquire(ctx)
}

type sessionTickLease struct {
	mu       sync.Mutex
	locked   bool
	last     time.Time
	claimed  []time.Time
	refusals int
	unlock   func()
}

func (l *sessionTickLease) Acquire(ctx context.Context) (bool, func(), error) {
	return l.AcquireTick(ctx, time.Time{})
}
func (l *sessionTickLease) AcquireTick(_ context.Context, tick time.Time) (bool, func(), error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.locked {
		l.refusals++
		return false, nil, nil
	}
	if !tick.After(l.last) {
		return false, nil, nil
	}
	l.locked, l.last = true, tick
	l.claimed = append(l.claimed, tick)
	return true, func() {
		if l.unlock != nil {
			l.unlock()
		}
		l.mu.Lock()
		l.locked = false
		l.mu.Unlock()
	}, nil
}
func (l *sessionTickLease) claims() int { l.mu.Lock(); defer l.mu.Unlock(); return len(l.claimed) }

type panicStringer struct{}

func (panicStringer) String() string { panic("stringer exploded") }

type panicValueTickLease struct{ val any }

func (l panicValueTickLease) Acquire(context.Context) (bool, func(), error) { return false, nil, nil }
func (l panicValueTickLease) AcquireTick(context.Context, time.Time) (bool, func(), error) {
	panic(l.val)
}

type slowLease struct {
	mu   sync.Mutex
	asks []time.Time
}

func (l *slowLease) Acquire(context.Context) (bool, func(), error) {
	l.mu.Lock()
	l.asks = append(l.asks, time.Now())
	l.mu.Unlock()
	time.Sleep(40 * time.Millisecond)
	return false, nil, nil
}

func blockingScheduler(t *testing.T, le LeaderElection) (*Scheduler, chan struct{}, <-chan struct{}) {
	t.Helper()
	gate, started := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	s := NewScheduler()
	if le != nil {
		s.WithLeaderElection(le)
	}
	mustRegister(t, s, "j", "* * * * *", func(context.Context) error {
		if calls.Add(1) == 1 {
			close(started)
			<-gate
		}
		return nil
	})
	t.Cleanup(func() {
		select {
		case <-gate:
		default:
			close(gate)
		}
		s.inflight.Wait()
	})
	return s, gate, started
}

func TestRunTick_SkipsWhenNotLeader(t *testing.T) {
	var fired atomic.Int32
	s := countingScheduler(t, newStubLease(false), &fired)
	if s.runTick(context.Background(), time.Now()) || fired.Load() != 0 {
		t.Errorf("non-leader fired=%d", fired.Load())
	}
}

func TestRunTick_FiresWhenLeader(t *testing.T) {
	var fired atomic.Int32
	lease := newStubLease(true)
	s := countingScheduler(t, lease, &fired)
	if !s.runTick(context.Background(), time.Now()) {
		t.Error("leader did not fire")
	}
	s.inflight.Wait()
	<-lease.released
	if fired.Load() != 1 {
		t.Errorf("leader fired %d jobs, want 1", fired.Load())
	}
}

func TestRunTick_NoLeaderFiresAlways(t *testing.T) {
	var fired atomic.Int32
	s := countingScheduler(t, nil, &fired)
	if !s.runTick(context.Background(), time.Now()) {
		t.Error("no-leader should fire")
	}
	s.inflight.Wait()
	if fired.Load() != 1 {
		t.Errorf("fired %d, want 1", fired.Load())
	}
}

func TestRunTick_DoesNotBlockOnInflightJobs(t *testing.T) {
	s, _, started := blockingScheduler(t, nil)
	done := make(chan struct{}, 1)
	go func() { s.runTick(context.Background(), time.Now()); close(done) }()
	<-started
	waitClosed(t, done, "runTick blocked while job still running")
}

func TestRunTick_ReleasesLeaseAfterGatePanic(t *testing.T) {
	lease := newStubLease(true)
	s := NewScheduler()
	s.WithLeaderElection(lease)
	s.SetGate(func(string) bool { panic("gate boom") })
	var gateErr error
	s.OnError = func(_ string, err error) { gateErr = err }
	mustRegister(t, s, "j", "* * * * *", func(context.Context) error { return nil })
	s.runTick(context.Background(), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))
	if gateErr == nil {
		t.Fatal("gate panic did not reach OnError")
	}
	waitClosed(t, lease.released, "lease not released after gate panic")
}

func TestPlainLeaseTickReturnsWhileItsJobRuns(t *testing.T) {
	lease := newStubLease(true)
	s, release, started := blockingScheduler(t, lease)
	done := make(chan struct{})
	go func() { s.runTick(context.Background(), time.Now()); close(done) }()
	waitClosed(t, started, "job never started")
	waitClosed(t, done, "runTick waited for job before returning")
	select {
	case <-lease.released:
		t.Fatal("plain lease released while job still runs")
	default:
	}
	close(release)
	waitClosed(t, lease.released, "plain lease not released after job ended")
}

func TestTickReadsLeaderUnderLock(t *testing.T) {
	s := NewScheduler()
	s.WithLeaderElection(funcLease(func(context.Context) (bool, func(), error) { return false, nil, nil }))
	s.mu.Lock()
	done := make(chan struct{})
	go func() { s.runTick(context.Background(), time.Now()); close(done) }()
	select {
	case <-done:
		s.mu.Unlock()
		t.Fatal("runTick read leader without s.mu")
	case <-time.After(50 * time.Millisecond):
	}
	s.mu.Unlock()
	waitClosed(t, done, "runTick never finished after unlock")
}

func TestLeaderReplacementConcurrent(t *testing.T) {
	s := NewScheduler()
	le := funcLease(func(context.Context) (bool, func(), error) { return false, nil, nil })
	s.WithLeaderElection(le)
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 500 {
			s.WithLeaderElection(le)
		}
	})
	wg.Go(func() {
		for range 500 {
			s.runTick(context.Background(), time.Now())
		}
	})
	wg.Wait()
}

func TestTickLeaseFreedBeforeJobEnds(t *testing.T) {
	lease := tickReleaseLog{newReleaseLog()}
	s, _, _ := blockingScheduler(t, lease)
	if !s.runTick(context.Background(), time.Now()) {
		t.Fatal("leader did not fire")
	}
	waitClosed(t, lease.done(1), "tick lease still held while job runs")
}

func TestPlainLeaseSkipsOtherTicksJobs(t *testing.T) {
	lease := newReleaseLog()
	s, _, started := blockingScheduler(t, lease)
	minute := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	if !s.runTick(context.Background(), minute) {
		t.Fatal("first tick did not fire")
	}
	waitClosed(t, started, "first tick's job never started")
	if !s.runTick(context.Background(), minute.Add(time.Minute)) {
		t.Fatal("second tick did not fire")
	}
	waitClosed(t, lease.done(2), "second tick's lease waited on first tick's job")
	select {
	case <-lease.done(1):
		t.Fatal("plain lease released while its own tick's job still runs")
	default:
	}
}

func TestTickClaimFiresOncePerMinute(t *testing.T) {
	book := &tickBook{}
	var fired atomic.Int32
	a, b := countingScheduler(t, fakeTickLease{book}, &fired), countingScheduler(t, fakeTickLease{book}, &fired)
	minute := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()
	if !a.runTick(ctx, minute.Add(3*time.Millisecond)) {
		t.Fatal("replica A did not fire first tick")
	}
	a.inflight.Wait()
	if b.runTick(ctx, minute.Add(40*time.Millisecond)) {
		t.Error("replica B fired claimed minute")
	}
	b.inflight.Wait()
	if fired.Load() != 1 {
		t.Fatalf("fired=%d, want 1", fired.Load())
	}
	if !b.runTick(ctx, minute.Add(time.Minute)) {
		t.Fatal("replica B did not fire next minute")
	}
	b.inflight.Wait()
	if fired.Load() != 2 {
		t.Fatalf("fired=%d, want 2", fired.Load())
	}
}

func TestTickTimeDoesNotDrift(t *testing.T) {
	lease := &slowLease{}
	s := NewScheduler()
	s.tickEv = 100 * time.Millisecond
	s.WithLeaderElection(lease)
	s.Start(context.Background())
	time.Sleep(650 * time.Millisecond)
	s.Stop()
	lease.mu.Lock()
	defer lease.mu.Unlock()
	if len(lease.asks) < 4 {
		t.Fatalf("%d ticks in 650ms, want >= 4", len(lease.asks))
	}
	for i, at := range lease.asks {
		if off := at.Sub(at.Truncate(s.tickEv)); off > 30*time.Millisecond {
			t.Errorf("tick %d fired %v past boundary", i, off)
		}
	}
}

func TestCatchUpPlainLeaseRunsCurrentMinute(t *testing.T) {
	s, lease, releaseFixed := NewScheduler(), &mutexLease{}, make(chan struct{})
	s.WithLeaderElection(lease)
	var fixedRuns, wildcardRuns atomic.Int32
	mustRegister(t, s, "fixed", "1 12 * * *", func(context.Context) error { fixedRuns.Add(1); <-releaseFixed; return nil })
	registerCounter(t, s, "wild", "* * * * *", &wildcardRuns)
	last := time.Date(2027, 3, 14, 12, 0, 0, 0, time.UTC)
	s.catchUp(context.Background(), last, last.Add(time.Minute), last.Add(3*time.Minute))
	waitCond(t, 2*time.Second, func() bool { return wildcardRuns.Load() > 0 }, "wildcard never ran")
	if lease.refusals.Load() != 0 {
		t.Errorf("walk refused its own lease %d times", lease.refusals.Load())
	}
	if held, _, _ := lease.Acquire(context.Background()); held {
		t.Fatal("plain lease released while gap job still runs")
	}
	close(releaseFixed)
	s.inflight.Wait()
	if fixedRuns.Load() != 1 || wildcardRuns.Load() != 1 {
		t.Fatalf("fixed=%d wild=%d, want 1/1", fixedRuns.Load(), wildcardRuns.Load())
	}
	waitCond(t, 2*time.Second, func() bool { return !lease.held.Load() }, "plain lease never released")
}

func TestCatchUpPlainLeaseIdleGapRunsCurrentMinute(t *testing.T) {
	lost := 0
	for range 50 {
		s := NewScheduler()
		s.WithLeaderElection(&mutexLease{})
		var wild atomic.Int32
		registerCounter(t, s, "wild", "* * * * *", &wild)
		last := time.Date(2027, 3, 14, 12, 0, 0, 0, time.UTC)
		s.catchUp(context.Background(), last, last.Add(time.Minute), last.Add(2*time.Minute))
		s.inflight.Wait()
		if wild.Load() != 1 {
			lost++
		}
	}
	if lost > 0 {
		t.Fatalf("lost current minute in %d/50 rounds", lost)
	}
}

func TestCatchUpTickLeaseClaimsEveryMinute(t *testing.T) {
	skipped, lost := 0, 0
	for range 50 {
		s, lease := NewScheduler(), &sessionTickLease{}
		s.WithLeaderElection(lease)
		var wild atomic.Int32
		registerCounter(t, s, "wild", "* * * * *", &wild)
		last := time.Date(2027, 3, 14, 12, 0, 0, 0, time.UTC)
		s.catchUp(context.Background(), last, last.Add(time.Minute), last.Add(5*time.Minute))
		s.inflight.Wait()
		if lease.claims() != 5 {
			skipped++
		}
		if wild.Load() != 1 {
			lost++
		}
	}
	if skipped > 0 || lost > 0 {
		t.Fatalf("skipped=%d lost=%d of 50", skipped, lost)
	}
}

func TestBackToBackTicksWaitForHandBack(t *testing.T) {
	minute := time.Date(2027, 3, 14, 12, 0, 0, 0, time.UTC)
	for name, lease := range map[string]LeaderElection{
		"plain lease, no job running": &mutexLease{},
		"tick lease":                  &sessionTickLease{},
	} {
		for round := range 50 {
			s := NewScheduler()
			s.WithLeaderElection(lease)
			at := minute.Add(time.Duration(2*round) * time.Minute)
			if !s.runTick(context.Background(), at) || !s.runTick(context.Background(), at.Add(time.Minute)) || !s.awaitHandBack(context.Background()) {
				t.Fatalf("%s round %d failed back-to-back ticks", name, round)
			}
		}
	}
}

func checkHandBackStop(t *testing.T, name string, end func(*Scheduler, context.CancelFunc)) {
	t.Helper()
	last := time.Date(2027, 3, 14, 12, 0, 0, 0, time.UTC)
	s, unblock, walked := NewScheduler(), make(chan struct{}), make(chan struct{})
	lease := &sessionTickLease{unlock: func() { <-unblock }}
	s.WithLeaderElection(lease)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { defer close(walked); s.catchUp(ctx, last, last.Add(time.Minute), last.Add(3*time.Minute)) }()
	waitCond(t, 2*time.Second, func() bool { return lease.claims() > 0 }, name+": no claim")
	select {
	case <-walked:
		t.Fatalf("%s: walked past unreleased lease", name)
	case <-time.After(20 * time.Millisecond):
	}
	end(s, cancel)
	waitClosed(t, walked, name+": walk pinned on hung release")
	if got := lease.claims(); got != 1 {
		t.Errorf("%s: claimed %d, want 1", name, got)
	}
	close(unblock)
	cancel()
}

func TestCatchUpWaitingOnHandBackHonoursStop(t *testing.T) {
	checkHandBackStop(t, "stop", func(s *Scheduler, _ context.CancelFunc) { close(s.stop) })
	checkHandBackStop(t, "cancel", func(_ *Scheduler, cancel context.CancelFunc) { cancel() })
}

func TestCatchUpRetriesLeaseAfterError(t *testing.T) {
	s, lease := NewScheduler(), &flakyLease{}
	s.WithLeaderElection(lease)
	var errs, fixedRuns, wildcardRuns atomic.Int32
	s.OnError = func(string, error) { errs.Add(1) }
	registerCounter(t, s, "fixed", "5 10 * * *", &fixedRuns)
	registerCounter(t, s, "wild", "* * * * *", &wildcardRuns)
	last := time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)
	s.catchUp(context.Background(), last, last.Add(time.Minute), last.Add(6*time.Minute))
	s.inflight.Wait()
	if fixedRuns.Load() != 1 || wildcardRuns.Load() != 1 || lease.calls.Load() != 2 || errs.Load() != 1 {
		t.Errorf("fixed=%d wild=%d calls=%d errs=%d", fixedRuns.Load(), wildcardRuns.Load(), lease.calls.Load(), errs.Load())
	}
}

const cronReleaseChildEnv = "GOFASTR_TEST_CRON_RELEASE_PANIC_CHILD"

func TestSchedulerAcquirePanicIsolated(t *testing.T) {
	s, routed := NewScheduler(), make(chan error, 1)
	s.OnError = func(_ string, err error) { routed <- err }
	s.WithLeaderElection(funcLease(func(context.Context) (bool, func(), error) { panic("acquire boom") }))
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("Acquire panic escaped: %v", r)
		}
	}()
	s.runTick(context.Background(), time.Date(2026, 9, 2, 0, 0, 0, 0, time.UTC))
	select {
	case err := <-routed:
		if err == nil {
			t.Error("OnError routed nil error")
		}
	case <-time.After(2 * time.Second):
		t.Error("Acquire panic not routed to OnError")
	}
}

func TestSchedulerReleasePanicIsolated(t *testing.T) {
	if os.Getenv(cronReleaseChildEnv) == "1" {
		cronReleaseChild()
		return
	}
	reexectest.RunChild(t, "TestSchedulerReleasePanicIsolated", cronReleaseChildEnv,
		"[cron-release]", "[cron-release] release panic escaped the untracked goroutine and killed the process")
}

func cronReleaseChild() {
	s, routed, entered := NewScheduler(), make(chan error, 1), make(chan struct{})
	s.OnError = func(_ string, err error) { routed <- err }
	var once sync.Once
	s.WithLeaderElection(funcLease(func(context.Context) (bool, func(), error) {
		return true, func() { once.Do(func() { close(entered) }); panic("release boom") }, nil
	}))
	if err := s.Register(CronJob{Name: "tick", Spec: "* * * * *", Run: func(context.Context) error { return nil }}); err != nil {
		os.Exit(10)
	}
	if !s.runTick(context.Background(), time.Date(2026, 9, 2, 0, 0, 0, 0, time.UTC)) {
		os.Exit(11)
	}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		os.Exit(12)
	}
	time.Sleep(300 * time.Millisecond)
	select {
	case err := <-routed:
		if err == nil {
			os.Exit(13)
		}
	case <-time.After(2 * time.Second):
		os.Exit(14)
	}
	os.Exit(0)
}

func assertAcquirePanicScrubbed(t *testing.T, name string, lease func(any) LeaderElection, now time.Time) {
	t.Helper()
	s, routed := NewScheduler(), make(chan error, 1)
	s.OnError = func(_ string, err error) { routed <- err }
	s.WithLeaderElection(lease("boom\r\nforged-log-line\x1b[2J\u202e"))
	s.runTick(context.Background(), now)
	select {
	case err := <-routed:
		msg := err.Error()
		if strings.ContainsAny(msg, "\r\x1b\u202e") || strings.Contains(msg, "\nforged-log-line") || !strings.Contains(msg, "boom") {
			t.Errorf("%s bad scrubbed panic: %q", name, msg)
		}
	default:
		t.Fatalf("%s panic not routed", name)
	}
	s.WithLeaderElection(lease(panicStringer{}))
	s.runTick(context.Background(), now)
	select {
	case err := <-routed:
		if err == nil {
			t.Fatalf("%s nil error for Stringer", name)
		}
	default:
		t.Fatalf("%s Stringer panic not routed", name)
	}
}

func TestAcquirePanicScrubbedAndSafe(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 2, 0, 0, 0, 0, time.UTC)
	for _, surf := range []struct {
		name  string
		lease func(any) LeaderElection
	}{
		{"Acquire", func(v any) LeaderElection { return funcLease(func(context.Context) (bool, func(), error) { panic(v) }) }},
		{"AcquireTick", func(v any) LeaderElection { return panicValueTickLease{val: v} }},
	} {
		t.Run(surf.name, func(t *testing.T) { assertAcquirePanicScrubbed(t, surf.name, surf.lease, now) })
	}
}

func TestPostgresAdvisoryLease_MutualExclusion(t *testing.T) {
	db := pgtest.DB(t)
	db.SetMaxOpenConns(2)
	lease := NewPostgresAdvisoryLease(db, 9876543210)
	held1, rel1, err := lease.Acquire(context.Background())
	if err != nil || !held1 {
		t.Fatalf("first acquire: %v %v", held1, err)
	}
	if held2, _, err := lease.Acquire(context.Background()); err != nil || held2 {
		t.Errorf("second acquire while held: %v %v", held2, err)
	}
	rel1()
	if held3, rel3, err := lease.Acquire(context.Background()); err != nil || !held3 {
		t.Errorf("acquire after release: %v %v", held3, err)
	} else {
		rel3()
	}
}

func waitPGLeaseReleased(t *testing.T, s *Scheduler, probe *PostgresAdvisoryLease) {
	t.Helper()
	s.inflight.Wait()
	waitCond(t, 5*time.Second, func() bool {
		held, rel, err := probe.Acquire(context.Background())
		if err != nil {
			t.Fatalf("probe acquire: %v", err)
		}
		if held {
			rel()
		}
		return held
	}, "lease never released")
}

func TestPGTickClaimFiresOnce(t *testing.T) {
	db := pgtest.DB(t)
	db.SetMaxOpenConns(3)
	const key = 7340021
	var fired atomic.Int32
	a, b, probe := countingScheduler(t, NewPostgresAdvisoryLease(db, key), &fired), countingScheduler(t, NewPostgresAdvisoryLease(db, key), &fired), NewPostgresAdvisoryLease(db, key)
	minute, ctx := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC), context.Background()
	if !a.runTick(ctx, minute.Add(3*time.Millisecond)) {
		t.Fatal("replica A did not fire")
	}
	waitPGLeaseReleased(t, a, probe)
	if b.runTick(ctx, minute.Add(40*time.Millisecond)) {
		t.Error("replica B fired claimed minute")
	}
	waitPGLeaseReleased(t, b, probe)
	if fired.Load() != 1 || !b.runTick(ctx, minute.Add(time.Minute)) {
		t.Fatalf("fired=%d or replica B skipped next minute", fired.Load())
	}
	waitPGLeaseReleased(t, b, probe)
	if fired.Load() != 2 || a.runTick(ctx, minute) {
		t.Fatalf("fired=%d or stale minute fired", fired.Load())
	}
	waitPGLeaseReleased(t, a, probe)
}

func TestPGLongJobKeepsNextTick(t *testing.T) {
	db := pgtest.DB(t)
	db.SetMaxOpenConns(3)
	s, _, _ := blockingScheduler(t, NewPostgresAdvisoryLease(db, 7340023))
	minute, ctx := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC), context.Background()
	if !s.runTick(ctx, minute) {
		t.Fatal("first minute did not fire")
	}
	waitCond(t, 5*time.Second, func() bool { return s.runTick(ctx, minute.Add(time.Minute)) }, "next minute skipped while first job ran")
}

type failUnlockConnector struct {
	dsn  string
	fail *atomic.Bool
}

func (c failUnlockConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := pq.Driver{}.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &failUnlockConn{Conn: conn, fail: c.fail}, nil
}
func (c failUnlockConnector) Driver() driver.Driver { return pq.Driver{} }

type failUnlockConn struct {
	driver.Conn
	fail *atomic.Bool
}

var errUnlockCancelled = errors.New("pq: canceling statement due to user request")

func (c *failUnlockConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if c.fail.Load() && strings.Contains(q, "pg_advisory_unlock") {
		return nil, errUnlockCancelled
	}
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, q, args)
}
func (c *failUnlockConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if c.fail.Load() && strings.Contains(q, "pg_advisory_unlock") {
		return nil, errUnlockCancelled
	}
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, q, args)
}

func TestPostgresAdvisoryLeaseReleasesWhenUnlockFails(t *testing.T) {
	dsn := pgtest.BaseDSN(t)
	var fail atomic.Bool
	db := sql.OpenDB(failUnlockConnector{dsn: dsn, fail: &fail})
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(2)
	const key = 9876543211
	held, release, err := NewPostgresAdvisoryLease(db, key).Acquire(context.Background())
	if err != nil || !held {
		t.Fatalf("acquire: %v %v", held, err)
	}
	fail.Store(true)
	release()
	fail.Store(false)
	other, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { other.Close() })
	got, rel, err := NewPostgresAdvisoryLease(other, key).Acquire(context.Background())
	if err != nil || !got {
		t.Fatalf("other replica acquire after failed unlock: %v %v", got, err)
	}
	rel()
}
