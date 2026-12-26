package cron

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/pgtest"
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
