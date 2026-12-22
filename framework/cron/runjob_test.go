package cron

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestRunJobRunsOneJobNowWhateverItsSchedule(t *testing.T) {
	s := NewScheduler()
	s.SetGate(func(string) bool { return false })
	var reported []string
	s.OnError = func(name string, err error) { reported = append(reported, name+": "+err.Error()) }
	ran := map[string]int{}
	fail := errors.New("no disk")
	for name, run := range map[string]func(context.Context) error{
		"ok":     func(context.Context) error { return nil },
		"fails":  func(context.Context) error { return fail },
		"panics": func(context.Context) error { panic("boom") },
	} {
		if err := s.Register(CronJob{Name: name, Spec: "0 3 1 1 *", Run: func(ctx context.Context) error { ran[name]++; return run(ctx) }}); err != nil {
			t.Fatal(err)
		}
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
	if len(reported) != 2 || reported[0] != "fails: no disk" || !strings.HasPrefix(reported[1], "panics: panic: boom\n") {
		t.Errorf("reported = %q", reported)
	}
	if err := s.RunJob(t.Context(), "missing"); !errors.Is(err, ErrUnknownJob) {
		t.Errorf("missing: %v", err)
	}
	if ran["ok"] != 1 || ran["fails"] != 1 || ran["panics"] != 1 {
		t.Errorf("runs = %v", ran)
	}
}

func TestJobsListsEachJobWithItsNextRun(t *testing.T) {
	s := NewScheduler()
	s.clock = func() time.Time { return time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC) }
	for _, j := range [][2]string{{"b", "0 3 * * *"}, {"a", "0 0 30 2 *"}} {
		if err := s.Register(CronJob{Name: j[0], Spec: j[1], Run: func(context.Context) error { return nil }}); err != nil {
			t.Fatal(err)
		}
	}
	jobs := s.Jobs()
	if len(jobs) != 2 || jobs[0].Name != "b" || jobs[0].Spec != "0 3 * * *" || !jobs[0].Next.Equal(time.Date(2026, 5, 2, 3, 0, 0, 0, time.UTC)) {
		t.Errorf("jobs = %+v", jobs)
	}
	if len(jobs) == 2 && !jobs[1].Next.IsZero() {
		t.Errorf("30 February is next due %v", jobs[1].Next)
	}
}
