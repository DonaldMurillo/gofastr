package cron

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// The live tick loop fires the minute of each tick with a one-minute
// look-back. A tick that arrives minutes late (sleep, GC) skipped every
// minute in between, so a fixed-time job whose minute fell inside the
// gap never fired at all — most visibly across a DST transition, where
// the gap swallows the repeated or skipped hour (#656). The loop now
// walks each missed minute, oldest first, bounded to two hours, and
// replays only fixed-time jobs: every other job runs once, at the
// current minute.

// fakeClock is the loop's injectable clock.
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

// startLateScheduler registers a fixed-time job, starts the scheduler
// under clock c set to 100ms before at, then jumps the clock to
// at+jump. The first tick fires within ~100ms of real time, lands
// `jump` late, and must catch up every minute the jump skipped.
func startLateScheduler(t *testing.T, at time.Time, jump time.Duration, spec string) (*Scheduler, *fakeClock, chan struct{}, func()) {
	t.Helper()
	s := NewScheduler()
	clock := &fakeClock{}
	clock.Set(at.Add(-100 * time.Millisecond))
	armed := make(chan struct{})
	var clockCalls atomic.Int32
	s.clock = func() time.Time {
		now := clock.Now()
		if clockCalls.Add(1) == 3 {
			close(armed)
		}
		return now
	}
	fired := make(chan struct{}, 32)
	if err := s.Register(CronJob{Name: "job", Spec: spec, Run: func(context.Context) error {
		fired <- struct{}{}
		return nil
	}}); err != nil {
		t.Fatal(err)
	}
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
	return s, clock, fired, func() { cancel(); s.Stop() }
}

// waitForFires collects n fires or fails after d.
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

// A fixed-time job at 01:45 fires once across a late tick that spans
// the whole repeated hour: once in the first pass, suppressed in the
// second.
func TestTickLoopCatchesUpAcrossFallBack(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skipf("no tzdata for America/New_York: %v", err)
	}
	// 2026-11-01: 02:00 EDT falls back to 01:00 EST.
	start := time.Date(2026, 11, 1, 1, 30, 0, 0, loc)
	if _, off := start.Zone(); off != -4*3600 {
		t.Fatalf("test premise: %s is not EDT (offset %d)", start, off)
	}
	_, _, fired, stop := startLateScheduler(t, start, 85*time.Minute, "45 1 1 11 *")
	defer stop()

	// The walk covers 01:31–01:59 EDT (first pass) and 01:00–01:55 EST
	// (second pass): 01:45 fires exactly once.
	waitForFires(t, fired, 1, 5*time.Second)
	time.Sleep(300 * time.Millisecond)
	select {
	case <-fired:
		t.Fatal("the job fired twice; the second pass must be suppressed")
	default:
	}
}

// A fixed-time job at 02:30, in the hour a spring-forward skipped,
// fires once when the late tick lands five minutes past the jump.
func TestTickLoopCatchesUpAcrossSpringForward(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skipf("no tzdata for America/New_York: %v", err)
	}
	// 2027-03-14: 02:00 EST springs forward to 03:00 EDT.
	start := time.Date(2027, 3, 14, 1, 45, 0, 0, loc)
	if _, off := start.Zone(); off != -5*3600 {
		t.Fatalf("test premise: %s is not EST (offset %d)", start, off)
	}
	_, _, fired, stop := startLateScheduler(t, start, 100*time.Minute, "30 2 14 3 *")
	defer stop()

	// 01:45 EST + 100min = 04:25 EDT, well past the jump. With
	// only the one-minute look-back the gap is invisible and the 02:30
	// job never fires; the walk's 03:00 boundary sees it.
	waitForFires(t, fired, 1, 5*time.Second)
	select {
	case <-fired:
		t.Fatal("the skipped-minute job fired twice")
	default:
	}
}

// countingJobs registers one job per spec and returns each job's fire
// count, keyed by spec.
func countingJobs(t *testing.T, s *Scheduler, specs ...string) map[string]*atomic.Int32 {
	t.Helper()
	counts := make(map[string]*atomic.Int32, len(specs))
	for _, spec := range specs {
		n := &atomic.Int32{}
		counts[spec] = n
		if err := s.Register(CronJob{Name: spec, Spec: spec, Run: func(context.Context) error {
			n.Add(1)
			return nil
		}}); err != nil {
			t.Fatal(err)
		}
	}
	return counts
}

// assertFires checks each spec fired exactly want[spec] times.
func assertFires(t *testing.T, counts map[string]*atomic.Int32, want map[string]int32) {
	t.Helper()
	for spec, w := range want {
		if got := counts[spec].Load(); got != w {
			t.Errorf("%q fired %d times, want %d", spec, got, w)
		}
	}
}

// Only fixed-time jobs replay past minutes. A wildcard job is judged
// once, at the current boundary, the way vixie cron runs it after a
// clock jump: a 90-minute sleep used to start 90 runs of "* * * * *"
// and 18 of "*/5" at the same moment.
func TestCatchUpRunsWildcardJobsOnce(t *testing.T) {
	s := NewScheduler()
	counts := countingJobs(t, s, "* * * * *", "*/5 * * * *", "15 12 * * *")
	last := time.Date(2027, 3, 14, 12, 0, 0, 0, time.UTC)
	now := last.Add(90 * time.Minute) // 13:30, a */5 boundary
	if got := s.catchUp(context.Background(), last, last.Add(time.Minute), now); !got.Equal(now) {
		t.Fatalf("last boundary = %v, want %v", got, now)
	}
	s.inflight.Wait()
	assertFires(t, counts, map[string]int32{
		"* * * * *":   1,
		"*/5 * * * *": 1,
		"15 12 * * *": 1, // 12:15 fell in the gap and still runs
	})
}

// The walk is bounded to two hours: a fixed-time job whose minute is
// older than the bound is dropped, one inside it fires.
func TestTickCatchUpIsBounded(t *testing.T) {
	s := NewScheduler()
	counts := countingJobs(t, s, "30 12 * * *", "30 13 * * *", "* * * * *")
	last := time.Date(2027, 3, 14, 12, 0, 0, 0, time.UTC)
	now := last.Add(3 * time.Hour)
	s.catchUp(context.Background(), last, last, now)
	s.inflight.Wait()
	assertFires(t, counts, map[string]int32{
		"30 12 * * *": 0, // three hours back, past the bound
		"30 13 * * *": 1,
		"* * * * *":   1,
	})
}

// A tick that arrives between minute boundaries fires each covered
// minute exactly once: an unaligned final stamp would fire the current
// minute again on top of the walked boundary, and without tick-claim
// leader election nothing dedupes it.
func TestTickCatchUpFiresEachMinuteOnce(t *testing.T) {
	s := NewScheduler()
	counts := countingJobs(t, s, "1 12 * * *", "2 12 * * *", "* * * * *")
	last := time.Date(2027, 3, 14, 12, 0, 0, 0, time.UTC)
	tick := last.Add(time.Minute)
	now := tick.Add(90 * time.Second) // 12:02:30, between boundaries
	s.catchUp(context.Background(), last, tick, now)
	s.inflight.Wait()
	assertFires(t, counts, map[string]int32{
		"1 12 * * *": 1,
		"2 12 * * *": 1,
		"* * * * *":  1, // judged at 12:02 only
	})
}

func TestTickCatchUpAfterClockMovesBack(t *testing.T) {
	s := NewScheduler()
	counts := countingJobs(t, s, "0 12 * * *", "1 12 * * *")
	noon := time.Date(2027, 3, 14, 12, 0, 0, 0, time.UTC)
	next := noon.Add(time.Minute)
	// The timer armed for 12:01 expires at 11:58 after a wall clock correction.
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
	tick := last.Add(time.Minute)
	now := tick.Add(time.Minute)
	if got := s.catchUp(context.Background(), last, tick, now); !got.Equal(now) {
		t.Fatalf("last boundary = %v, want %v; claimed %v", got, now, ticks)
	}
	if len(ticks) != 2 || !ticks[0].Equal(tick) || !ticks[1].Equal(now) {
		t.Fatalf("claimed minutes = %v, want %v and %v", ticks, tick, now)
	}
}

type recordingTickLease struct {
	ticks *[]time.Time
}

func (l *recordingTickLease) Acquire(context.Context) (bool, func(), error) {
	return false, func() {}, nil
}

func (l *recordingTickLease) AcquireTick(_ context.Context, tick time.Time) (bool, func(), error) {
	*l.ticks = append(*l.ticks, tick)
	return false, func() {}, nil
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

// Under tick-claim leader election the wildcard job's one run at the
// current boundary is claimed like any minute: a late replica runs it
// once when no peer has claimed that minute, and not at all when a peer
// that kept ticking already did.
func TestCatchUpClaimsCurrentBoundaryOnce(t *testing.T) {
	last := time.Date(2027, 3, 14, 12, 0, 0, 0, time.UTC)
	now := last.Add(90 * time.Minute)

	var lateOnly atomic.Int32
	a := countingScheduler(t, fakeTickLease{&tickBook{}}, &lateOnly)
	a.catchUp(context.Background(), last, last.Add(time.Minute), now)
	a.inflight.Wait()
	if got := lateOnly.Load(); got != 1 {
		t.Fatalf("late replica alone ran the wildcard job %d times, want 1", got)
	}

	book := &tickBook{}
	var fired atomic.Int32
	peer := countingScheduler(t, fakeTickLease{book}, &fired)
	late := countingScheduler(t, fakeTickLease{book}, &fired)
	if !peer.runTick(context.Background(), now) {
		t.Fatal("the peer did not fire the current minute")
	}
	peer.inflight.Wait()
	late.catchUp(context.Background(), last, last.Add(time.Minute), now)
	late.inflight.Wait()
	if got := fired.Load(); got != 1 {
		t.Fatalf("the current minute ran %d times across two replicas, want 1", got)
	}
}
