package cron

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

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
