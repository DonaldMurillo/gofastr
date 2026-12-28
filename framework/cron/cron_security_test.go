package cron_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/cron"
)

func runPanickingJob(t *testing.T, name string, payload any) error {
	t.Helper()
	s := cron.NewScheduler()
	var mu sync.Mutex
	var caught error
	s.OnError = func(_ string, err error) { mu.Lock(); caught = err; mu.Unlock() }
	if err := s.Register(cron.CronJob{Name: name, Spec: "* * * * *", Run: func(context.Context) error { panic(payload) }}); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("RunOnce propagated panic: %v", r)
			}
			close(done)
		}()
		s.RunOnce(context.Background(), time.Now())
	}()
	<-done
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		mu.Lock()
		got := caught
		mu.Unlock()
		if got != nil {
			return got
		}
	}
	t.Fatal("panic was not surfaced via OnError")
	return nil
}

func TestCron_EmptyJobName(t *testing.T) {
	if err := cron.NewScheduler().Register(cron.CronJob{Name: "", Spec: "* * * * *", Run: func(context.Context) error { return nil }}); !errors.Is(err, cron.ErrInvalidJobName) {
		t.Fatalf("err = %v, want ErrInvalidJobName", err)
	}
}

func TestCron_VeryLongJobName(t *testing.T) {
	if err := cron.NewScheduler().Register(cron.CronJob{Name: strings.Repeat("a", cron.MaxJobNameBytes+1), Spec: "* * * * *", Run: func(context.Context) error { return nil }}); err == nil {
		t.Fatal("oversize job name accepted")
	}
}

func TestCron_NilJobFunc(t *testing.T) {
	if err := cron.NewScheduler().Register(cron.CronJob{Name: "job", Spec: "* * * * *"}); !errors.Is(err, cron.ErrNilJobRun) {
		t.Fatalf("err = %v, want ErrNilJobRun", err)
	}
}

func TestScheduler_JobPanicRecovered(t *testing.T) {
	if got := runPanickingJob(t, "boom", "boom"); !strings.Contains(got.Error(), "panic") {
		t.Errorf("OnError got non-panic: %v", got)
	}
}

func TestScheduler_JobPanicScrubbed(t *testing.T) {
	msg := runPanickingJob(t, "forge", "boom\r\nforged-log-line").Error()
	if strings.Contains(msg, "\r") || strings.Contains(msg, "\nforged-log-line") || strings.HasPrefix(msg, "forged-log-line") || !strings.Contains(msg, "boom") {
		t.Errorf("bad scrubbed panic: %q", msg)
	}
}

func TestScheduler_StopBeforeStart(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(*cron.Scheduler)
	}{
		{"never started", func(s *cron.Scheduler) { s.Stop() }},
		{"never started, double stop", func(s *cron.Scheduler) { s.Stop(); s.Stop() }},
		{"started then stopped", func(s *cron.Scheduler) { s.Start(context.Background()); s.Stop() }},
		{"stop after stop on started", func(s *cron.Scheduler) { s.Start(context.Background()); s.Stop(); s.Stop() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, done := cron.NewScheduler(), make(chan struct{})
			go func() { tc.run(s); close(done) }()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatalf("Stop() deadlocked (%s)", tc.name)
			}
		})
	}
}

func checkMalformedSpec(t *testing.T, spec string) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("Parse(%q) panicked: %v", spec, r)
		}
	}()
	if _, err := cron.Parse(spec); err == nil {
		t.Errorf("Parse(%q) accepted malformed spec", spec)
	}
	s, fired := cron.NewScheduler(), false
	if err := s.Register(cron.CronJob{Name: "j", Spec: spec, Run: func(context.Context) error { fired = true; return nil }}); err == nil {
		t.Errorf("Register accepted %q", spec)
	}
	s.RunOnce(context.Background(), time.Now())
	if fired {
		t.Errorf("malformed spec %q fired", spec)
	}
}

func TestCron_MalformedSpecRejectedAtParse(t *testing.T) {
	for _, tc := range []struct{ name, spec string }{
		{"wrong field count", "* * * *"}, {"minute out of range", "60 * * * *"}, {"reversed range", "0 0 5-1 * *"},
		{"non-positive step", "*/0 * * * *"}, {"garbage token", "abc * * * *"}, {"chained range", "1-2-3 * * * *"}, {"unknown macro", "@sometimes"},
	} {
		t.Run(tc.name, func(t *testing.T) { checkMalformedSpec(t, tc.spec) })
	}
}

func TestCron_AcceptedSpecsMatchOnlyInMinute(t *testing.T) {
	for _, tc := range []struct {
		spec        string
		match, skip time.Time
	}{
		{"@hourly", time.Date(2026, 9, 1, 7, 0, 0, 0, time.UTC), time.Date(2026, 9, 1, 7, 1, 0, 0, time.UTC)},
		{"@daily", time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)},
		{"@weekly", time.Date(2026, 8, 30, 0, 0, 0, 0, time.UTC), time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)},
		{"@monthly", time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 9, 2, 0, 0, 0, 0, time.UTC)},
		{"*/15 * * * *", time.Date(2026, 9, 1, 7, 45, 0, 0, time.UTC), time.Date(2026, 9, 1, 7, 50, 0, 0, time.UTC)},
		{"0 9-17 * * 1-5", time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC), time.Date(2026, 9, 1, 12, 1, 0, 0, time.UTC)},
	} {
		t.Run(tc.spec, func(t *testing.T) {
			sc, err := cron.Parse(tc.spec)
			if err != nil || !sc.Matches(tc.match) || sc.Matches(tc.skip) {
				t.Errorf("%q: err=%v match=%v skip=%v", tc.spec, err, sc.Matches(tc.match), sc.Matches(tc.skip))
			}
		})
	}
}

func checkNextNoSkips(t *testing.T, spec string) {
	t.Helper()
	sc, err := cron.Parse(spec)
	if err != nil {
		t.Fatalf("Parse(%q): %v", spec, err)
	}
	const maxScan = 366 * 24 * 60
	cursor := time.Date(2026, 9, 1, 0, 0, 17, 0, time.UTC)
	for range 3 {
		next := sc.Next(cursor)
		if next.IsZero() || !next.After(cursor) || !sc.Matches(next) {
			t.Fatalf("Next(%v) = %v invalid for %q", cursor, next, spec)
		}
		for m := cursor.Truncate(time.Minute).Add(time.Minute); m.Before(next); m = m.Add(time.Minute) {
			if sc.Matches(m) || m.Sub(cursor) > maxScan*time.Minute {
				t.Fatalf("skipped match %v before Next(%v)=%v", m, cursor, next)
			}
		}
		cursor = next
	}
}

func TestCron_NextIsEarliestMatchNoSkips(t *testing.T) {
	for _, spec := range []string{"5,35 * * * *", "*/20 8-18 * * *", "0 0 * * 6,0", "30 4 1 * *"} {
		t.Run(spec, func(t *testing.T) { checkNextNoSkips(t, spec) })
	}
}

func TestCron_NextUnsatisfiableReturnsZero(t *testing.T) {
	sc, err := cron.Parse("0 0 30 2 *")
	if err != nil {
		t.Fatal(err)
	}
	if got := sc.Next(time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)); !got.IsZero() {
		t.Errorf("Next for Feb-30 = %v, want zero", got)
	}
}

const cronOnErrorChildEnv = "GOFASTR_TEST_CRON_ONERROR_PANIC_CHILD"

func TestOnErrorPanicNotReentered(t *testing.T) {
	if os.Getenv(cronOnErrorChildEnv) == "1" {
		cronOnErrorChild()
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run", "^TestOnErrorPanicNotReentered$", "-test.count=1")
	cmd.Env = append(os.Environ(), cronOnErrorChildEnv+"=1")
	if out, err := cmd.CombinedOutput(); err != nil || strings.Contains(string(out), "panic:") {
		t.Errorf("OnError panic escaped or reported panic: err=%v\n%s", err, out)
	}
}

func cronOnErrorChild() {
	s, healthy := cron.NewScheduler(), make(chan struct{})
	var onErrCalls atomic.Int32
	s.OnError = func(string, error) { onErrCalls.Add(1); panic("onerror boom") }
	if err := s.Register(cron.CronJob{Name: "fails", Spec: "* * * * *", Run: func(context.Context) error { return errors.New("job failed") }}); err != nil {
		os.Exit(10)
	}
	if err := s.Register(cron.CronJob{Name: "healthy", Spec: "* * * * *", Run: func(context.Context) error { close(healthy); return nil }}); err != nil {
		os.Exit(11)
	}
	s.RunOnce(context.Background(), time.Date(2026, 9, 2, 0, 0, 0, 0, time.UTC))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := s.StopContext(ctx); err != nil {
		os.Exit(12)
	}
	time.Sleep(300 * time.Millisecond)
	select {
	case <-healthy:
	default:
		os.Exit(13)
	}
	if onErrCalls.Load() < 1 {
		os.Exit(14)
	}
	os.Exit(0)
}
