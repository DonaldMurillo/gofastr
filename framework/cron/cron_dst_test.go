package cron

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/reexectest"
	"github.com/lib/pq"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func mustZone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Skipf("tzdata for %s unavailable: %v", name, err)
	}
	return loc
}

func fireTimes(t *testing.T, spec string, loc *time.Location, start, end time.Time, le LeaderElection, replicas int) []time.Time {
	t.Helper()
	var runs atomic.Int32
	schedulers := make([]*Scheduler, 0, max(replicas, 1))
	for range max(replicas, 1) {
		s := NewScheduler()
		if le != nil {
			s.WithLeaderElection(le)
		}
		registerCounter(t, s, "j", spec, &runs)
		schedulers = append(schedulers, s)
	}
	ctx := context.Background()
	var fired []time.Time
	for tick := start; tick.Before(end); tick = tick.Add(time.Minute) {
		for _, s := range schedulers {
			before := runs.Load()
			s.runTick(ctx, tick.In(loc).Add(5*time.Millisecond))
			s.inflight.Wait()
			if runs.Load() != before {
				fired = append(fired, tick.In(loc))
			}
		}
	}
	return fired
}

func wantFires(t *testing.T, label string, got []time.Time, want ...time.Time) {
	t.Helper()
	ok := len(got) == len(want)
	for i := 0; ok && i < len(want); i++ {
		ok = got[i].Equal(want[i])
	}
	if !ok {
		t.Errorf("%s: fired at %v, want %v", label, got, want)
	}
}

type fakeClock struct {
	mu  atomic.Value
	set atomic.Bool
}

func (c *fakeClock) Set(t time.Time) { c.mu.Store(t); c.set.Store(true) }
func (c *fakeClock) Now() time.Time {
	if !c.set.Load() {
		return time.Now()
	}
	return c.mu.Load().(time.Time)
}

func startLateScheduler(t *testing.T, at time.Time, jump time.Duration, spec string) (chan struct{}, func()) {
	t.Helper()
	s, clock, armed := NewScheduler(), &fakeClock{}, make(chan struct{})
	clock.Set(at.Add(-100 * time.Millisecond))
	var clockCalls atomic.Int32
	s.clock = func() time.Time {
		if clockCalls.Add(1) == 3 {
			close(armed)
		}
		return clock.Now()
	}
	fired := make(chan struct{}, 32)
	mustRegister(t, s, "job", spec, func(context.Context) error { fired <- struct{}{}; return nil })
	ctx, cancel := context.WithCancel(context.Background())
	s.Start(ctx)
	select {
	case <-armed:
	case <-time.After(5 * time.Second):
		cancel()
		s.Stop()
		t.Fatal("tick timer was not armed")
	}
	clock.Set(at.Add(jump))
	return fired, func() { cancel(); s.Stop() }
}

func waitForFires(t *testing.T, fired chan struct{}, n int, d time.Duration) {
	t.Helper()
	deadline := time.After(d)
	for range n {
		select {
		case <-fired:
		case <-deadline:
			t.Fatalf("timed out waiting for %d fires", n)
		}
	}
}

func countingJobs(t *testing.T, s *Scheduler, specs ...string) map[string]*atomic.Int32 {
	t.Helper()
	counts := make(map[string]*atomic.Int32, len(specs))
	for _, spec := range specs {
		n := &atomic.Int32{}
		counts[spec] = n
		registerCounter(t, s, spec, spec, n)
	}
	return counts
}

func assertFires(t *testing.T, counts map[string]*atomic.Int32, want map[string]int32) {
	t.Helper()
	for spec, w := range want {
		if got := counts[spec].Load(); got != w {
			t.Errorf("%q fired %d times, want %d", spec, got, w)
		}
	}
}

type recordingTickLease struct{ ticks *[]time.Time }

func (l *recordingTickLease) Acquire(context.Context) (bool, func(), error) {
	return false, func() {}, nil
}
func (l *recordingTickLease) AcquireTick(_ context.Context, tick time.Time) (bool, func(), error) {
	*l.ticks = append(*l.ticks, tick)
	return false, func() {}, nil
}

func TestFixedTimeJobAcrossDST(t *testing.T) {
	ny, lh := mustZone(t, "America/New_York"), mustZone(t, "Australia/Lord_Howe")
	edt, est := time.FixedZone("EDT", -4*3600), time.FixedZone("EST", -5*3600)
	lhdt, lhst := time.FixedZone("+11", 11*3600), time.FixedZone("+1030", 10*3600+1800)
	for _, c := range []struct {
		name, spec string
		loc        *time.Location
		start, end time.Time
		want       []time.Time
	}{
		{"NY fall-back, time in the repeated hour", "30 1 * * *", ny,
			time.Date(2026, 11, 1, 0, 0, 0, 0, edt), time.Date(2026, 11, 1, 4, 0, 0, 0, est),
			[]time.Time{time.Date(2026, 11, 1, 1, 30, 0, 0, edt)}},
		{"NY spring-forward, time in the gap", "30 2 * * *", ny,
			time.Date(2026, 3, 8, 0, 0, 0, 0, est), time.Date(2026, 3, 8, 5, 0, 0, 0, edt),
			[]time.Time{time.Date(2026, 3, 8, 3, 0, 0, 0, edt)}},
		{"NY spring-forward, time just after the gap", "0 3 * * *", ny,
			time.Date(2026, 3, 8, 0, 0, 0, 0, est), time.Date(2026, 3, 8, 5, 0, 0, 0, edt),
			[]time.Time{time.Date(2026, 3, 8, 3, 0, 0, 0, edt)}},
		{"Lord Howe fall-back (30 minutes), time in the repeat", "45 1 * * *", lh,
			time.Date(2026, 4, 5, 0, 0, 0, 0, lhdt), time.Date(2026, 4, 5, 4, 0, 0, 0, lhst),
			[]time.Time{time.Date(2026, 4, 5, 1, 45, 0, 0, lhdt)}},
		{"Lord Howe spring-forward (30 minutes), time in the gap", "15 2 * * *", lh,
			time.Date(2026, 10, 4, 0, 0, 0, 0, lhst), time.Date(2026, 10, 4, 4, 0, 0, 0, lhdt),
			[]time.Time{time.Date(2026, 10, 4, 2, 30, 0, 0, lhdt)}},
		{"UTC", "30 1 * * *", time.UTC,
			time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC),
			[]time.Time{time.Date(2026, 11, 1, 1, 30, 0, 0, time.UTC)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if s, _ := c.start.In(c.loc).ZoneBounds(); c.loc != time.UTC && !s.Before(c.end) {
				t.Fatalf("no zone transition inside window")
			}
			wantFires(t, c.spec, fireTimes(t, c.spec, c.loc, c.start, c.end, nil, 1), c.want...)
		})
	}
}

func checkWildcardWindow(t *testing.T, loc, lh *time.Location, start, end time.Time) {
	t.Helper()
	hours := int(end.Sub(start) / time.Hour)
	got := fireTimes(t, "*/15 * * * *", loc, start, end, nil, 1)
	if len(got) != 4*hours {
		t.Errorf("*/15 fired %d times in %dh, want %d", len(got), hours, 4*hours)
	}
	for i := 1; i < len(got); i++ {
		if d := got[i].Sub(got[i-1]); d != 15*time.Minute {
			t.Errorf("*/15 gap %s != 15m", d)
		}
	}
	if loc != lh {
		if got := fireTimes(t, "0 * * * *", loc, start, end, nil, 1); len(got) != hours {
			t.Errorf("0 * * * * fired %d times in %dh", len(got), hours)
		}
	}
}

func TestWildcardJobKeepsRealTimeAcrossDST(t *testing.T) {
	ny, lh := mustZone(t, "America/New_York"), mustZone(t, "Australia/Lord_Howe")
	for _, w := range []struct {
		name       string
		loc        *time.Location
		start, end time.Time
	}{
		{"NY fall-back", ny, time.Date(2026, 11, 1, 4, 0, 0, 0, time.UTC), time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)},
		{"NY spring-forward", ny, time.Date(2026, 3, 8, 5, 0, 0, 0, time.UTC), time.Date(2026, 3, 8, 9, 0, 0, 0, time.UTC)},
		{"Lord Howe fall-back", lh, time.Date(2026, 4, 4, 13, 0, 0, 0, time.UTC), time.Date(2026, 4, 4, 17, 0, 0, 0, time.UTC)},
		{"Lord Howe spring-forward", lh, time.Date(2026, 10, 3, 14, 0, 0, 0, time.UTC), time.Date(2026, 10, 3, 18, 0, 0, 0, time.UTC)},
		{"UTC", time.UTC, time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 1, 4, 0, 0, 0, time.UTC)},
	} {
		t.Run(w.name, func(t *testing.T) { checkWildcardWindow(t, w.loc, lh, w.start, w.end) })
	}
}

func TestLeaderElectedFallBackRunsOnce(t *testing.T) {
	ny := mustZone(t, "America/New_York")
	start, end := time.Date(2026, 11, 1, 4, 0, 0, 0, time.UTC), time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)
	want := time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC)
	t.Run("fake", func(t *testing.T) {
		wantFires(t, "fake lease", fireTimes(t, "30 1 * * *", ny, start, end, fakeTickLease{&tickBook{}}, 2), want)
	})
	t.Run("postgres", func(t *testing.T) {
		wantFires(t, "postgres lease", fireTimes(t, "30 1 * * *", ny, start, end, NewPostgresAdvisoryLease(pgtest.DB(t), 4242), 2), want)
	})
}

func TestSpringForwardGapScanIsBounded(t *testing.T) {
	loc := mustZone(t, "Antarctica/Casey")
	s := mustParse(t, "30 2 * * *")
	prev := time.Date(2020, 10, 4, 0, 0, 0, 0, loc)
	after := prev.Add(time.Minute)
	if _, off := after.Zone(); off != 11*3600 {
		t.Skipf("tzdata has no three-hour jump (offset %d)", off)
	}
	if s.FiresAt(prev, after) {
		t.Fatal("time 3h inside gap fired")
	}
}

func TestTickLoopCatchesUpAcrossFallBack(t *testing.T) {
	loc := mustZone(t, "America/New_York")
	start := time.Date(2026, 11, 1, 1, 30, 0, 0, loc)
	if _, off := start.Zone(); off != -4*3600 {
		t.Fatalf("%s is not EDT (%d)", start, off)
	}
	fired, stop := startLateScheduler(t, start, 85*time.Minute, "45 1 1 11 *")
	defer stop()
	waitForFires(t, fired, 1, 5*time.Second)
	time.Sleep(300 * time.Millisecond)
	select {
	case <-fired:
		t.Fatal("job fired twice across fall-back")
	default:
	}
}

func TestTickLoopCatchesUpAcrossSpringForward(t *testing.T) {
	loc := mustZone(t, "America/New_York")
	start := time.Date(2027, 3, 14, 1, 45, 0, 0, loc)
	if _, off := start.Zone(); off != -5*3600 {
		t.Fatalf("%s is not EST (%d)", start, off)
	}
	fired, stop := startLateScheduler(t, start, 100*time.Minute, "30 2 14 3 *")
	defer stop()
	waitForFires(t, fired, 1, 5*time.Second)
	select {
	case <-fired:
		t.Fatal("skipped-minute job fired twice")
	default:
	}
}

func TestCatchUpRunsWildcardJobsOnce(t *testing.T) {
	s := NewScheduler()
	counts := countingJobs(t, s, "* * * * *", "*/5 * * * *", "15 12 * * *")
	last := time.Date(2027, 3, 14, 12, 0, 0, 0, time.UTC)
	now := last.Add(90 * time.Minute)
	if got := s.catchUp(context.Background(), last, last.Add(time.Minute), now); !got.Equal(now) {
		t.Fatalf("last boundary = %v, want %v", got, now)
	}
	s.inflight.Wait()
	assertFires(t, counts, map[string]int32{"* * * * *": 1, "*/5 * * * *": 1, "15 12 * * *": 1})
}

func TestTickCatchUpIsBounded(t *testing.T) {
	s := NewScheduler()
	counts := countingJobs(t, s, "30 12 * * *", "30 13 * * *", "* * * * *")
	last := time.Date(2027, 3, 14, 12, 0, 0, 0, time.UTC)
	s.catchUp(context.Background(), last, last, last.Add(3*time.Hour))
	s.inflight.Wait()
	assertFires(t, counts, map[string]int32{"30 12 * * *": 0, "30 13 * * *": 1, "* * * * *": 1})
}

func TestTickCatchUpFiresEachMinuteOnce(t *testing.T) {
	s := NewScheduler()
	counts := countingJobs(t, s, "1 12 * * *", "2 12 * * *", "* * * * *")
	last := time.Date(2027, 3, 14, 12, 0, 0, 0, time.UTC)
	tick := last.Add(time.Minute)
	s.catchUp(context.Background(), last, tick, tick.Add(90*time.Second))
	s.inflight.Wait()
	assertFires(t, counts, map[string]int32{"1 12 * * *": 1, "2 12 * * *": 1, "* * * * *": 1})
}

func TestTickCatchUpAfterClockMovesBack(t *testing.T) {
	s := NewScheduler()
	counts := countingJobs(t, s, "0 12 * * *", "1 12 * * *")
	noon := time.Date(2027, 3, 14, 12, 0, 0, 0, time.UTC)
	next := noon.Add(time.Minute)
	last := s.catchUp(t.Context(), noon, next, noon.Add(-2*time.Minute))
	s.inflight.Wait()
	assertFires(t, counts, map[string]int32{"1 12 * * *": 0})
	for tick := noon.Add(-time.Minute); !tick.After(next); tick = tick.Add(time.Minute) {
		last = s.catchUp(t.Context(), last, tick, tick)
	}
	s.inflight.Wait()
	assertFires(t, counts, map[string]int32{"0 12 * * *": 0, "1 12 * * *": 1})
}

func TestTickCatchUpIncludesCurrentBoundary(t *testing.T) {
	s := NewScheduler()
	var ticks []time.Time
	s.WithLeaderElection(&recordingTickLease{ticks: &ticks})
	last := time.Date(2027, 3, 14, 12, 0, 0, 0, time.UTC)
	tick, now := last.Add(time.Minute), last.Add(2*time.Minute)
	if got := s.catchUp(context.Background(), last, tick, now); !got.Equal(now) {
		t.Fatalf("last boundary = %v, want %v", got, now)
	}
	if len(ticks) != 2 || !ticks[0].Equal(tick) || !ticks[1].Equal(now) {
		t.Fatalf("claimed minutes = %v, want [%v %v]", ticks, tick, now)
	}
}

func TestTickCatchUpStopsWhenCancelled(t *testing.T) {
	s := NewScheduler()
	var ticks []time.Time
	s.WithLeaderElection(&recordingTickLease{ticks: &ticks})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	last := time.Date(2027, 3, 14, 12, 0, 0, 0, time.UTC)
	s.catchUp(ctx, last, last.Add(time.Minute), last.Add(time.Hour))
	if len(ticks) != 0 {
		t.Fatalf("cancelled catch-up claimed %d minutes", len(ticks))
	}
}

func TestCatchUpClaimsCurrentBoundaryOnce(t *testing.T) {
	last := time.Date(2027, 3, 14, 12, 0, 0, 0, time.UTC)
	now := last.Add(90 * time.Minute)
	var lateOnly atomic.Int32
	a := countingScheduler(t, fakeTickLease{&tickBook{}}, &lateOnly)
	a.catchUp(context.Background(), last, last.Add(time.Minute), now)
	a.inflight.Wait()
	if got := lateOnly.Load(); got != 1 {
		t.Fatalf("late replica ran %d times, want 1", got)
	}
	book := &tickBook{}
	var fired atomic.Int32
	peer, late := countingScheduler(t, fakeTickLease{book}, &fired), countingScheduler(t, fakeTickLease{book}, &fired)
	if !peer.runTick(context.Background(), now) {
		t.Fatal("peer did not fire current minute")
	}
	peer.inflight.Wait()
	late.catchUp(context.Background(), last, last.Add(time.Minute), now)
	late.inflight.Wait()
	if got := fired.Load(); got != 1 {
		t.Fatalf("current minute ran %d times across replicas, want 1", got)
	}
}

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

func mustRegister(t *testing.T, s *Scheduler, name, spec string, run func(context.Context) error) {
	t.Helper()
	if err := s.Register(CronJob{Name: name, Spec: spec, Run: run}); err != nil {
		t.Fatal(err)
	}
}

func registerCounter(t *testing.T, s *Scheduler, name, spec string, n *atomic.Int32) {
	t.Helper()
	mustRegister(t, s, name, spec, func(context.Context) error { n.Add(1); return nil })
}

func countingScheduler(t *testing.T, le LeaderElection, fired *atomic.Int32) *Scheduler {
	t.Helper()
	s := NewScheduler()
	if le != nil {
		s.WithLeaderElection(le)
	}
	registerCounter(t, s, "j", "* * * * *", fired)
	return s
}

func waitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal(what)
	}
}

func waitCond(t *testing.T, d time.Duration, fn func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !fn() {
		if time.Now().After(deadline) {
			t.Fatal(msg)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func withSlogBuf(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func mustParse(t *testing.T, spec string) Schedule {
	t.Helper()
	s, err := Parse(spec)
	if err != nil {
		t.Fatalf("Parse(%q): %v", spec, err)
	}
	return s
}

func TestCron_Parse_StandardAndShortcuts(t *testing.T) {
	for _, spec := range []string{
		"* * * * *", "0 * * * *", "30 4 * * *", "*/5 * * * *", "0 0 1 1 *",
		"15,45 * * * *", "0 9-17 * * 1-5", "@hourly", "@daily", "@weekly", "@monthly", "@yearly",
	} {
		if _, err := ParseCron(spec); err != nil {
			t.Errorf("ParseCron(%q): %v", spec, err)
		}
	}
}

func TestCron_Parse_RejectsBadInput(t *testing.T) {
	for _, spec := range []string{
		"", "* * * *", "* * * * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * * 13 *", "* * * * 7", "a * * * *", "*/0 * * * *",
	} {
		if _, err := ParseCron(spec); err == nil {
			t.Errorf("ParseCron(%q): expected error", spec)
		}
	}
}

func TestShortcutsExpandToTheirSpecs(t *testing.T) {
	for short, spec := range map[string]string{
		"@hourly": "0 * * * *", "@daily": "0 0 * * *", "@midnight": "0 0 * * *",
		"@weekly": "0 0 * * 0", "@monthly": "0 0 1 * *", "@yearly": "0 0 1 1 *", "@annually": "0 0 1 1 *",
	} {
		got, err := ParseCron(short)
		if err != nil {
			t.Fatal(err)
		}
		if want, _ := ParseCron(spec); got != want {
			t.Errorf("%s = %+v, want %s (%+v)", short, got, spec, want)
		}
	}
}

func TestCronStartingValueStep(t *testing.T) {
	e, err := ParseCron("5/10 * * * *")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []int{5, 15, 25, 35, 45, 55} {
		if !e.matches(time.Date(2026, 1, 1, 0, m, 0, 0, time.UTC)) {
			t.Fatalf("missing minute %d", m)
		}
	}
}

func TestFieldStepLargerThanRangeDoesNotOverflow(t *testing.T) {
	if strconv.IntSize < 64 {
		t.Skip("requires 64-bit int")
	}
	mask, err := parseFieldPart("59-59/9223372036854775807", 1, 59)
	if err != nil || mask != uint64(1)<<59 {
		t.Fatalf("mask=%#x err=%v, want %#x", mask, err, uint64(1)<<59)
	}
}

func TestCron_Matches(t *testing.T) {
	tue := time.Date(2025, 4, 8, 9, 30, 0, 0, time.UTC)
	for _, c := range []struct {
		spec  string
		match bool
	}{
		{"* * * * *", true}, {"30 9 * * *", true}, {"30 9 8 4 2", true}, {"30 9 7 4 2", true},
		{"30 9 8 4 1", true}, {"30 9 7 4 1", false}, {"0 9 * * *", false}, {"30 9 * * 1", false}, {"*/15 * * * *", true},
	} {
		e, err := ParseCron(c.spec)
		if err != nil {
			t.Fatalf("parse %q: %v", c.spec, err)
		}
		if got := e.matches(tue); got != c.match {
			t.Errorf("%q.matches: got %v want %v", c.spec, got, c.match)
		}
	}
}

func TestCron_Next(t *testing.T) {
	for _, c := range []struct {
		name, expr string
		base, want time.Time
	}{
		{"daily", "0 2 * * *", time.Date(2026, 6, 8, 1, 30, 0, 0, time.UTC), time.Date(2026, 6, 8, 2, 0, 0, 0, time.UTC)},
		{"rolls to tomorrow", "0 2 * * *", time.Date(2026, 6, 8, 3, 0, 0, 0, time.UTC), time.Date(2026, 6, 9, 2, 0, 0, 0, time.UTC)},
		{"strictly after", "*/15 * * * *", time.Date(2026, 6, 8, 10, 0, 0, 0, time.UTC), time.Date(2026, 6, 8, 10, 15, 0, 0, time.UTC)},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := mustParse(t, c.expr).Next(c.base); !got.Equal(c.want) {
				t.Errorf("Next(%v) = %v, want %v", c.base, got, c.want)
			}
		})
	}
}

func TestScheduleNextAlignsWithLocalMinute(t *testing.T) {
	local := time.FixedZone("offset with seconds", 25)
	after := time.Date(2026, 11, 26, 11, 59, 50, 0, local)
	want := time.Date(2026, 11, 26, 12, 0, 0, 0, local)
	if got := mustParse(t, "0 12 * * *").Next(after); !got.Equal(want) {
		t.Fatalf("Next(%s) = %s, want %s", after, got, want)
	}
}

func TestScheduleNextWhenFallBackReturnsToSaturday(t *testing.T) {
	loc := mustZone(t, "America/St_Johns")
	after := time.Date(2010, 11, 7, 2, 29, 0, 0, time.UTC).In(loc)
	want := time.Date(2010, 11, 7, 2, 45, 0, 0, time.UTC).In(loc)
	if got := mustParse(t, "*/15 23 * * 6").Next(after); !got.Equal(want) {
		t.Fatalf("Next(%s) = %s, want %s", after, got, want)
	}
}

func TestNextFindsRareSpec(t *testing.T) {
	s := mustParse(t, "0 0 29 2 */7")
	for _, c := range []struct{ after, want time.Time }{
		{time.Date(2026, 10, 30, 0, 0, 0, 0, time.UTC), time.Date(2032, 2, 29, 0, 0, 0, 0, time.UTC)},
		{time.Date(2088, 3, 1, 0, 0, 0, 0, time.UTC), time.Date(2128, 2, 29, 0, 0, 0, 0, time.UTC)},
	} {
		if got := s.Next(c.after); !got.Equal(c.want) {
			t.Errorf("Next(%s) = %s, want %s", c.after, got, c.want)
		}
	}
}

func TestSatisfiableFromFields(t *testing.T) {
	for spec, want := range map[string]bool{
		"0 0 30 2 *": false, "0 0 31 4,6 *": false, "0 0 31 4,6 1": true,
		"0 0 29 2 */7": true, "0 0 31 * *": true, "*/5 * * * *": true, "0 0 30 2 *\t ": false,
	} {
		if got := mustParse(t, spec).Satisfiable(); got != want {
			t.Errorf("%q Satisfiable = %v, want %v", spec, got, want)
		}
	}
}

func TestFixedTimeFromFields(t *testing.T) {
	for spec, want := range map[string]bool{
		"30 1 * * *": true, "0,30 1-3 * * *": true, "*/30 1 * * *": false,
		"15 * * * *": false, "* * * * *": false, "@hourly": false, "@daily": true,
	} {
		if got := mustParse(t, spec).FixedTime(); got != want {
			t.Errorf("%q FixedTime = %v, want %v", spec, got, want)
		}
	}
}

func checkSkipDayZone(t *testing.T, z string, loc *time.Location, specs []string) {
	t.Helper()
	for _, spec := range specs {
		s := mustParse(t, spec)
		from := time.Date(2026, 1, 1, 0, 0, 0, 0, loc)
		slow, fast := from, from
		for slow.Before(from.AddDate(1, 0, 0)) {
			slow = minuteWalk(s, slow)
			fast = s.Next(fast)
			if !slow.Equal(fast) {
				t.Fatalf("%s %q: Next=%s minuteWalk=%s", z, spec, fast, slow)
			}
		}
	}
}

func TestSkipDayMatchesMinuteWalk(t *testing.T) {
	specs := []string{"30 0 * * *", "0 23 * * 1", "15 0 1 * *", "*/20 0-1 8-14 3 0", "0 0 * * 0", "30 0 * * 0", "30 23 * * 6"}
	for _, z := range []string{"America/New_York", "America/Santiago", "America/Havana", "Australia/Lord_Howe", "Asia/Tehran"} {
		loc, err := time.LoadLocation(z)
		if err != nil {
			t.Skipf("zone %s: %v", z, err)
		}
		checkSkipDayZone(t, z, loc, specs)
	}
}

func minuteWalk(s Schedule, after time.Time) time.Time {
	tm := after.Truncate(time.Minute).Add(time.Minute)
	for !s.Matches(tm) {
		tm = tm.Add(time.Minute)
	}
	return tm
}

func TestCron_RunOnceDispatchesMatchingJobs(t *testing.T) {
	s := NewScheduler()
	var fired atomic.Int32
	registerCounter(t, s, "every-minute", "* * * * *", &fired)
	registerCounter(t, s, "midnight-only", "0 0 * * *", &fired)
	s.RunOnce(context.Background(), time.Date(2025, 4, 8, 12, 0, 0, 0, time.UTC))
	s.inflight.Wait()
	if got := fired.Load(); got != 1 {
		t.Fatalf("expected 1 firing at noon, got %d", got)
	}
}

func TestCron_OnErrorForwarded(t *testing.T) {
	s := NewScheduler()
	captured := make(chan string, 1)
	s.OnError = func(name string, err error) { captured <- fmt.Sprintf("%s: %v", name, err) }
	mustRegister(t, s, "failing", "* * * * *", func(context.Context) error { return errors.New("kaboom") })
	s.RunOnce(context.Background(), time.Now())
	select {
	case msg := <-captured:
		if msg != "failing: kaboom" {
			t.Fatalf("OnError got %q", msg)
		}
	case <-time.After(time.Second):
		t.Fatal("OnError not invoked within 1s")
	}
}

func TestCron_RegisterRejectsBadSpec(t *testing.T) {
	s := NewScheduler()
	if err := s.Register(CronJob{Name: "garbage", Spec: "not a cron", Run: func(context.Context) error { return nil }}); err == nil {
		t.Fatal("expected error on bad spec")
	}
}

func TestCron_StopIdempotent(t *testing.T) {
	s := NewScheduler()
	s.Start(context.Background())
	s.Stop()
	s.Stop()
}

func TestCronStartIdempotent(t *testing.T) {
	s := NewScheduler()
	s.Start(context.Background())
	s.Start(context.Background())
	done := make(chan struct{})
	go func() {
		defer func() { _ = recover(); close(done) }()
		s.Stop()
		time.Sleep(50 * time.Millisecond)
	}()
	waitClosed(t, done, "Stop hung")
}

func TestStopWaitsForInflightJobs(t *testing.T) {
	s := NewScheduler()
	var finished atomic.Bool
	mustRegister(t, s, "slow", "* * * * *", func(context.Context) error {
		time.Sleep(150 * time.Millisecond)
		finished.Store(true)
		return nil
	})
	s.RunOnce(context.Background(), time.Now())
	s.Stop()
	if !finished.Load() {
		t.Fatal("Stop returned while a job was still in flight")
	}
}

func TestStopContextAbandonsHungJob(t *testing.T) {
	s := NewScheduler()
	hang := make(chan struct{})
	defer close(hang)
	mustRegister(t, s, "hung", "* * * * *", func(context.Context) error { <-hang; return nil })
	s.RunOnce(context.Background(), time.Now())
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := s.StopContext(ctx); err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("StopContext err=%v elapsed=%v", err, time.Since(start))
	}
}

func TestConcurrentStopsDontPanic(t *testing.T) {
	s := NewScheduler()
	s.Start(context.Background())
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { s.Stop() })
	}
	wg.Wait()
}

func TestStopDeadlineBoundsLoopJoin(t *testing.T) {
	s := NewScheduler()
	s.started = true
	done := make(chan error, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	go func() { done <- s.StopContext(ctx) }()
	select {
	case e := <-done:
		if e == nil {
			t.Error("expected deadline error")
		}
	case <-time.After(100 * time.Millisecond):
		t.Error("StopContext ignored deadline waiting for loop")
	}
	close(s.stopped)
	<-s.stop
}

func runGatedOnce(t *testing.T, name string, gate func(string) bool, fn func(context.Context) error) {
	t.Helper()
	s := NewScheduler()
	s.SetGate(gate)
	mustRegister(t, s, name, "* * * * *", fn)
	s.RunOnce(context.Background(), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))
	s.Stop()
}

func TestSetGateSkipsDisabledJob(t *testing.T) {
	ran := false
	runGatedOnce(t, "gated", func(n string) bool { return n != "gated" }, func(context.Context) error { ran = true; return nil })
	if ran {
		t.Fatal("gated job ran despite gate returning false")
	}
}

func TestSetGateAllowsEnabledJob(t *testing.T) {
	ran := false
	runGatedOnce(t, "open", func(string) bool { return true }, func(context.Context) error { ran = true; return nil })
	if !ran {
		t.Fatal("open job did not run")
	}
}

func TestSetGateNilIsNoop(t *testing.T) {
	ran := false
	runGatedOnce(t, "test", nil, func(context.Context) error { ran = true; return nil })
	if !ran {
		t.Fatal("job did not run when gate is nil")
	}
}

func TestGatePanicLoggedWithoutOnError(t *testing.T) {
	buf := withSlogBuf(t)
	ran := false
	runGatedOnce(t, "j", func(string) bool { panic("gate boom") }, func(context.Context) error { ran = true; return nil })
	if ran || !strings.Contains(buf.String(), "gate boom") {
		t.Fatalf("ran=%v log=%q", ran, buf.String())
	}
}

func TestJobErrorLoggedWithoutOnError(t *testing.T) {
	buf := withSlogBuf(t)
	runGatedOnce(t, "failing", nil, func(context.Context) error { return errors.New("kaboom") })
	if !strings.Contains(buf.String(), "kaboom") {
		t.Fatalf("job error dropped; log=%q", buf.String())
	}
}

func TestRunJobRunsOneJobNowWhateverItsSchedule(t *testing.T) {
	s := NewScheduler()
	s.SetGate(func(string) bool { return false })
	var reported []string
	s.OnError = func(name string, err error) { reported = append(reported, name+": "+err.Error()) }
	ran, fail := map[string]int{}, errors.New("no disk")
	for name, run := range map[string]func(context.Context) error{
		"ok":     func(context.Context) error { return nil },
		"fails":  func(context.Context) error { return fail },
		"panics": func(context.Context) error { panic("boom") },
	} {
		mustRegister(t, s, name, "0 3 1 1 *", func(ctx context.Context) error { ran[name]++; return run(ctx) })
	}
	if err := s.RunJob(t.Context(), "ok"); err != nil {
		t.Errorf("ok: %v", err)
	}
	if err := s.RunJob(t.Context(), "fails"); !errors.Is(err, fail) {
		t.Errorf("fails: %v", err)
	}
	if err := s.RunJob(t.Context(), "panics"); err == nil || strings.Contains(err.Error(), "boom") || !strings.Contains(err.Error(), "string") {
		t.Errorf("panics: %v", err)
	}
	if err := s.RunJob(t.Context(), "missing"); !errors.Is(err, ErrUnknownJob) {
		t.Errorf("missing: %v", err)
	}
	if len(reported) != 2 || reported[0] != "fails: no disk" || !strings.HasPrefix(reported[1], "panics: panic: boom\n") {
		t.Errorf("reported = %q", reported)
	}
	if ran["ok"] != 1 || ran["fails"] != 1 || ran["panics"] != 1 {
		t.Errorf("runs = %v", ran)
	}
}

func TestJobsListsEachJobWithItsNextRun(t *testing.T) {
	s := NewScheduler()
	s.clock = func() time.Time { return time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC) }
	for _, j := range [][2]string{{"b", "0 3 * * *"}, {"a", "0 0 30 2 *"}} {
		mustRegister(t, s, j[0], j[1], func(context.Context) error { return nil })
	}
	jobs := s.Jobs()
	if len(jobs) != 2 || jobs[0].Name != "b" || jobs[0].Spec != "0 3 * * *" || !jobs[0].Next.Equal(time.Date(2026, 5, 2, 3, 0, 0, 0, time.UTC)) || !jobs[1].Next.IsZero() {
		t.Errorf("jobs = %+v", jobs)
	}
}

func TestEachRunIsATrace(t *testing.T) {
	prev, sr := otel.GetTracerProvider(), tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr)))
	t.Cleanup(func() { otel.SetTracerProvider(prev) })
	s := NewScheduler()
	var mu sync.Mutex
	reported := map[string]string{}
	s.OnError = func(job string, err error) { mu.Lock(); reported[job] = err.Error(); mu.Unlock() }
	for name, run := range map[string]func(context.Context) error{
		"cleanup": func(context.Context) error { return nil },
		"export":  func(context.Context) error { return errors.New("bucket unreachable") },
		"rollup":  func(context.Context) error { panic("nil ledger") },
	} {
		mustRegister(t, s, name, "* * * * *", run)
	}
	s.RunOnce(context.Background(), time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC))
	waitCond(t, 5*time.Second, func() bool { return len(sr.Ended()) >= 3 }, "spans did not end")
	got := map[string]codes.Code{}
	for _, sp := range sr.Ended() {
		got[sp.Name()] = sp.Status().Code
		if sp.Parent().IsValid() {
			t.Errorf("%s is a step of another trace", sp.Name())
		}
	}
	if len(got) != 3 || got["cron cleanup"] == codes.Error || got["cron export"] != codes.Error || got["cron rollup"] != codes.Error {
		t.Fatalf("spans: %v", got)
	}
	waitCond(t, 5*time.Second, func() bool { mu.Lock(); defer mu.Unlock(); return len(reported) == 2 }, "errors not reported")
	mu.Lock()
	defer mu.Unlock()
	if reported["export"] != "bucket unreachable" || len(reported["rollup"]) < len("panic: nil ledger") || reported["cleanup"] != "" {
		t.Fatalf("reported: %v", reported)
	}
}
