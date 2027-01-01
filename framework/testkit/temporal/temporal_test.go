package temporal_test

import (
	"context"
	"errors"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/testkit/temporal"
)

type counterState struct {
	Value  int
	Locked bool
	Last   string
}

type counterDriver struct {
	bugThreshold int
	st           counterState
}

func (d *counterDriver) Init(context.Context) (counterState, error) {
	d.st = counterState{}
	return d.st, nil
}

func (d *counterDriver) Apply(_ context.Context, act string) (counterState, error) {
	d.st.Last = act
	switch act {
	case "inc":
		if !d.st.Locked {
			d.st.Value++
		}
	case "dec":
		if !d.st.Locked && d.st.Value > 0 {
			d.st.Value--
		}
	case "lock":
		d.st.Locked = true
	case "unlock":
		d.st.Locked = false
	case "spike":
		if d.bugThreshold > 0 && d.st.Value >= d.bugThreshold {
			d.st.Value = -1
		}
	}
	return d.st, nil
}

func (d *counterDriver) Close() error { return nil }

func evalTrace(props []temporal.Property[int], states []int, stepDur time.Duration) []temporal.Violation {
	mon := temporal.NewMonitor(props...)
	base := time.Unix(1_700_000_000, 0)
	var viols []temporal.Violation
	for i, s := range states {
		viols = append(viols, mon.Step(i, base.Add(time.Duration(i)*stepDur), s)...)
	}
	viols = append(viols, mon.Finish(max(0, len(states)-1), base.Add(time.Duration(len(states))*stepDur))...)
	return viols
}

func TestFormulaOperatorsAndEquivalences(t *testing.T) {
	pos := temporal.Now("positive", func(v int) bool { return v > 0 })
	zero := temporal.Now("zero", func(v int) bool { return v == 0 })
	big := temporal.Now("big", func(v int) bool { return v >= 5 })
	evBig := temporal.Eventually(big)

	cases := []struct {
		name     string
		formula  temporal.Formula[int]
		trace    []int
		stepDur  time.Duration
		wantFail bool
	}{
		{"always_holds", temporal.Always(pos), []int{1, 2, 3}, time.Second, false},
		{"always_fails", temporal.Always(pos), []int{1, 0, 3}, time.Second, true},
		{"eventually_holds", temporal.Eventually(big), []int{1, 2, 5}, time.Second, false},
		{"eventually_fails_at_end", temporal.Eventually(big), []int{1, 2, 3}, time.Second, true},
		{"within_eventually_ok", temporal.Within(temporal.Eventually(big), 2*time.Second), []int{1, 2, 5}, time.Second, false},
		{"within_eventually_late", temporal.Within(temporal.Eventually(big), time.Second), []int{1, 2, 5}, time.Second, true},
		{"within_eventually_zero_bound_fails", temporal.Within(temporal.Eventually(big), 0), []int{1, 5}, time.Second, true},
		{"within_eventually_zero_bound_immediate_ok", temporal.Within(temporal.Eventually(big), 0), []int{5}, time.Second, false},
		{"within_dedup_or_keeps_longer_bound", temporal.Or(temporal.Within(evBig, time.Second), temporal.Within(evBig, 3*time.Second)), []int{1, 2, 5}, time.Second, false},
		{"within_dedup_and_keeps_tighter_bound", temporal.And(temporal.Within(evBig, 5*time.Second), temporal.Within(evBig, time.Second)), []int{1, 2, 5}, time.Second, true},
		{"within_always_ok", temporal.Within(temporal.Always(pos), time.Second), []int{1, 2, 0}, time.Second, false},
		{"within_always_boundary_fail", temporal.Within(temporal.Always(pos), time.Second), []int{1, 0, 2}, time.Second, true},
		{"until_holds", temporal.Until(pos, zero), []int{1, 2, 0, -1}, time.Second, false},
		{"until_lhs_breaks", temporal.Until(pos, big), []int{1, -1, 5}, time.Second, true},
		{"until_never_reaches_goal", temporal.Until(pos, big), []int{1, 2, 3}, time.Second, true},
		{"until_pending_goal_survives_false_lhs", temporal.Until(temporal.False[int]("lhs false"), temporal.Next(temporal.True[int]())), []int{0, 1}, time.Second, false},
		{"implies_triggers_next_ok", temporal.Always(temporal.Implies(zero, temporal.Next(pos))), []int{0, 1, 0, 2}, time.Second, false},
		{"implies_triggers_next_fail", temporal.Always(temporal.Implies(zero, temporal.Next(pos))), []int{0, 0, 1}, time.Second, true},
		{"weak_next_at_trace_end", temporal.Always(temporal.Implies(zero, temporal.Next(pos))), []int{1, 0}, time.Second, false},
		{"weak_next_false_one_state", temporal.Next(temporal.False[int]("boom")), []int{0}, time.Second, false},
		{"weak_next_eventually_one_state", temporal.Next(temporal.Eventually(big)), []int{0}, time.Second, false},
		{"weak_next_false_two_states_fails", temporal.Next(temporal.False[int]("boom")), []int{0, 1}, time.Second, true},
		{"observe_monotonic_ok", temporal.Always(temporal.Observe(func(prev int) temporal.Formula[int] {
			return temporal.Next(temporal.Now("monotonic", func(cur int) bool { return cur >= prev }))
		})), []int{1, 1, 2, 5}, time.Second, false},
		{"observe_monotonic_fail", temporal.Always(temporal.Observe(func(prev int) temporal.Formula[int] {
			return temporal.Next(temporal.Now("monotonic", func(cur int) bool { return cur >= prev }))
		})), []int{1, 3, 2}, time.Second, true},
		{"duality_always_not_holds", temporal.Not(temporal.Eventually(zero)), []int{1, 2, 3}, time.Second, false},
		{"duality_always_not_fails", temporal.Not(temporal.Eventually(zero)), []int{1, 0, 3}, time.Second, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			viols := evalTrace([]temporal.Property[int]{{Name: tc.name, Formula: tc.formula}}, tc.trace, tc.stepDur)
			if got := len(viols) > 0; got != tc.wantFail {
				t.Fatalf("got violations=%v (wantFail=%v)", viols, tc.wantFail)
			}
		})
	}
}

func TestWeightedActionTrees(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	gen := temporal.Weighted(
		temporal.WeightedEntry[int, string]{Weight: 9, Generator: func(int) temporal.Tree[string] { return temporal.Leaf("heavy") }},
		temporal.WeightedEntry[int, string]{Weight: 1, Generator: func(int) temporal.Tree[string] { return temporal.Leaf("light") }},
		temporal.WeightedEntry[int, string]{Weight: 50, Generator: temporal.When(func(v int) bool { return v > 10 }, func(int) temporal.Tree[string] {
			return temporal.Leaf("disabled")
		})},
	)
	filtered := temporal.FilterGenerator(gen, func(a string) bool { return a != "disabled" })

	counts := map[string]int{}
	for range 1000 {
		act, ok := filtered(0).Pick(rng)
		if !ok {
			t.Fatal("expected action pick")
		}
		counts[act]++
	}
	if counts["disabled"] != 0 {
		t.Fatalf("disabled branch picked %d times", counts["disabled"])
	}
	if counts["heavy"] < 800 || counts["light"] < 50 {
		t.Fatalf("unexpected weight distribution: %v", counts)
	}

	mapped := temporal.MapTree(temporal.Leaves("a", "b"), strings.ToUpper)
	got, ok := mapped.Pick(rng)
	if !ok || (got != "A" && got != "B") {
		t.Fatalf("unexpected mapped pick: %q ok=%v", got, ok)
	}
}

func counterProps() (temporal.Property[counterState], temporal.Property[counterState]) {
	nonNeg := temporal.Property[counterState]{
		Name:    "non-negative",
		Formula: temporal.AlwaysPred("value >= 0", func(s counterState) bool { return s.Value >= 0 }),
	}
	lockedImmutable := temporal.Property[counterState]{
		Name: "locked-immutable",
		Formula: temporal.Always(temporal.Observe(func(prev counterState) temporal.Formula[counterState] {
			if !prev.Locked {
				return temporal.True[counterState]()
			}
			return temporal.Next(temporal.Now("locked value unchanged", func(cur counterState) bool {
				return cur.Last == "unlock" || cur.Value == prev.Value
			}))
		})),
	}
	return nonNeg, lockedImmutable
}

func assertCounterTraceRoundTrip(t *testing.T, tr temporal.Trace[counterState, string], want int) {
	t.Helper()
	tracePath := filepath.Join(t.TempDir(), "trace.json")
	if err := temporal.SaveTrace(tracePath, tr); err != nil {
		t.Fatalf("SaveTrace: %v", err)
	}
	loaded, err := temporal.LoadTrace[counterState, string](tracePath)
	if err != nil {
		t.Fatalf("LoadTrace: %v", err)
	}
	if len(loaded.Actions()) != want {
		t.Fatalf("loaded actions=%d want %d", len(loaded.Actions()), want)
	}
}

func assertCounterBugShrinks(t *testing.T, nonNeg temporal.Property[counterState], gen temporal.Generator[counterState, string]) {
	t.Helper()
	failRes, err := temporal.Run(context.Background(), temporal.Config[counterState, string]{
		Driver:          &counterDriver{bugThreshold: 2},
		Properties:      []temporal.Property[counterState]{nonNeg},
		Actions:         gen,
		Seed:            99,
		MaxSteps:        200,
		ExitOnViolation: true,
	})
	if err != nil || len(failRes.Violations) == 0 || failRes.Violations[0].Property != "non-negative" {
		t.Fatalf("expected non-negative violation, err=%v viols=%v", err, failRes.Violations)
	}
	repRes, err := temporal.Replay(context.Background(), &counterDriver{bugThreshold: 2}, []temporal.Property[counterState]{nonNeg}, failRes.Trace.Actions())
	if err != nil || len(repRes.Violations) == 0 {
		t.Fatalf("Replay did not reproduce: err=%v viols=%v", err, repRes.Violations)
	}
	noisy := append(
		[]string{"lock", "inc", "unlock", "dec", "inc", "dec", "inc", "lock", "unlock", "inc", "dec", "inc", "spike", "inc", "lock"},
		failRes.Trace.Actions()...,
	)
	shrunk, err := temporal.Shrink(context.Background(), temporal.ShrinkConfig[counterState, string]{
		NewDriver:      func() temporal.Driver[counterState, string] { return &counterDriver{bugThreshold: 2} },
		Properties:     []temporal.Property[counterState]{nonNeg},
		TargetProperty: "non-negative",
	}, noisy)
	if err != nil || !shrunk.Reproduced || strings.Join(shrunk.Actions, ",") != "inc,inc,spike" {
		t.Fatalf("unexpected shrink result: err=%v res=%+v", err, shrunk)
	}
}

func TestRunReplaySaveAndShrink(t *testing.T) {
	nonNeg, lockedImmutable := counterProps()
	gen := func(counterState) temporal.Tree[string] {
		return temporal.Leaves("inc", "dec", "lock", "unlock", "spike")
	}

	res := temporal.Check(t, context.Background(), temporal.Config[counterState, string]{
		Driver:     &counterDriver{bugThreshold: 0},
		Properties: []temporal.Property[counterState]{nonNeg, lockedImmutable},
		Actions:    gen,
		Seed:       7,
		MaxSteps:   100,
	})
	if res.Steps != 101 || len(res.Violations) != 0 {
		t.Fatalf("unexpected clean result: steps=%d viols=%v", res.Steps, res.Violations)
	}
	assertCounterTraceRoundTrip(t, res.Trace, 100)
	assertCounterBugShrinks(t, nonNeg, gen)
}

func TestStressTenThousandStepsBoundedFormula(t *testing.T) {
	const steps = 10_000
	hit := temporal.Now("hit-every-500", func(v int) bool { return v%500 == 0 && v > 0 })
	alwaysEventually := temporal.Property[int]{
		Name:    "always-eventually-hit",
		Formula: temporal.Always(temporal.Eventually(hit)),
	}
	bounded := temporal.Property[int]{
		Name: "within-500ms",
		Formula: temporal.Always(temporal.Implies(
			temporal.Now("start", func(v int) bool { return v%500 == 1 }),
			temporal.Within(temporal.Eventually(hit), 500*time.Millisecond),
		)),
	}
	mon := temporal.NewMonitor(alwaysEventually, bounded)
	base := time.Unix(1_700_000_000, 0)
	start := time.Now()
	for i := 0; i <= steps; i++ {
		if viols := mon.Step(i, base.Add(time.Duration(i)*time.Millisecond), i); len(viols) > 0 {
			t.Fatalf("unexpected violation at step %d: %v", i, viols)
		}
	}
	if viols := mon.Finish(steps, base.Add(time.Duration(steps)*time.Millisecond)); len(viols) > 0 {
		t.Fatalf("unexpected finish violation: %v", viols)
	}
	if dur := time.Since(start); dur > 2*time.Second {
		t.Fatalf("10k-step LTL evaluation took %v (expected O(1) per step)", dur)
	}
}

func TestStressLargeTraceShrink(t *testing.T) {
	nonNeg, _ := counterProps()
	rng := rand.New(rand.NewSource(12345))
	noise := []string{"lock", "unlock", "dec", "inc"}
	trace := make([]string, 0, 250)
	for range 120 {
		trace = append(trace, noise[rng.Intn(len(noise))])
	}
	trace = append(trace, "unlock", "inc", "inc", "inc", "spike")
	for range 120 {
		trace = append(trace, noise[rng.Intn(len(noise))])
	}

	shrunk, err := temporal.Shrink(context.Background(), temporal.ShrinkConfig[counterState, string]{
		NewDriver:      func() temporal.Driver[counterState, string] { return &counterDriver{bugThreshold: 3} },
		Properties:     []temporal.Property[counterState]{nonNeg},
		TargetProperty: "non-negative",
		MaxAttempts:    256,
	}, trace)
	if err != nil {
		t.Fatalf("Shrink: %v", err)
	}
	if !shrunk.Reproduced || strings.Join(shrunk.Actions, ",") != "inc,inc,inc,spike" {
		t.Fatalf("expected 4-action witness [inc inc inc spike], got len=%d actions=%v attempts=%d",
			shrunk.ShrunkLen, shrunk.Actions, shrunk.Attempts)
	}
}

func FuzzFormulaDuality(f *testing.F) {
	f.Add([]byte{0, 1, 0, 1, 1})
	f.Add([]byte{1, 1, 1, 1})
	f.Add([]byte{0, 0, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 || len(data) > 64 {
			return
		}
		trace := make([]int, len(data))
		for i, b := range data {
			trace[i] = int(b & 3)
		}
		p := temporal.Now("bit0", func(v int) bool { return v&1 == 1 })
		q := temporal.Now("bit1", func(v int) bool { return v&2 == 2 })

		checkEq := func(name string, a, b temporal.Formula[int]) {
			va := len(evalTrace([]temporal.Property[int]{{Name: "a", Formula: a}}, trace, time.Millisecond)) == 0
			vb := len(evalTrace([]temporal.Property[int]{{Name: "b", Formula: b}}, trace, time.Millisecond)) == 0
			if va != vb {
				t.Fatalf("%s mismatch on trace=%v: lhs=%v rhs=%v", name, trace, va, vb)
			}
		}
		checkEq("G(!p)==!F(p)", temporal.Always(temporal.Not(p)), temporal.Not(temporal.Eventually(p)))
		checkEq("F(!p)==!G(p)", temporal.Eventually(temporal.Not(p)), temporal.Not(temporal.Always(p)))
		checkEq("deMorgan", temporal.And(p, q), temporal.Not(temporal.Or(temporal.Not(p), temporal.Not(q))))
	})
}

func TestWeightedOverflowAndTraceCleanup(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	tree := temporal.Branches(
		temporal.Branch[string]{Weight: math.MaxInt, Tree: temporal.Leaf("a")},
		temporal.Branch[string]{Weight: 1, Tree: temporal.Leaf("b")},
	)
	if got, ok := tree.Pick(rng); !ok || (got != "a" && got != "b") {
		t.Fatalf("Pick on MaxInt+1 weights failed: got=%q ok=%v", got, ok)
	}

	parent := t.TempDir()
	targetDir := filepath.Join(parent, "dest")
	if err := os.Mkdir(targetDir, 0o755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	err := temporal.SaveTrace(targetDir, temporal.Trace[int, string]{Seed: 1})
	if err == nil {
		t.Fatal("expected SaveTrace to fail when destination is a directory")
	}
	entries, readErr := os.ReadDir(parent)
	if readErr != nil {
		t.Fatalf("ReadDir: %v", readErr)
	}
	if len(entries) != 1 || entries[0].Name() != "dest" {
		t.Fatalf("expected no leaked temp files in parent dir after rename failure, found %d entries", len(entries))
	}
}

type failingInitDriver struct{ err error }

func (d failingInitDriver) Init(context.Context) (int, error)          { return 0, d.err }
func (d failingInitDriver) Apply(context.Context, string) (int, error) { return 0, nil }
func (d failingInitDriver) Close() error                               { return nil }

type cancelAfterInitDriver struct{ cancel context.CancelFunc }

func (d cancelAfterInitDriver) Init(context.Context) (int, error) {
	d.cancel()
	return 0, nil
}
func (d cancelAfterInitDriver) Apply(context.Context, string) (int, error) { return 1, nil }
func (d cancelAfterInitDriver) Close() error                               { return nil }

func TestShrinkClockErrorAndCancellation(t *testing.T) {
	newAdvancingClock := func() func() time.Time {
		cur := time.Unix(1_700_000_000, 0)
		return func() time.Time {
			out := cur
			cur = cur.Add(2 * time.Second)
			return out
		}
	}
	props := []temporal.Property[counterState]{
		{
			Name: "hit-within-1s",
			Formula: temporal.Within(temporal.Eventually(temporal.Now("v>=2", func(s counterState) bool {
				return s.Value >= 2
			})), time.Second),
		},
	}
	actions := []string{"inc", "inc"}
	replayed, err := temporal.ReplayWithClock(context.Background(), &counterDriver{}, props, actions, newAdvancingClock())
	if err != nil || len(replayed.Violations) == 0 {
		t.Fatalf("ReplayWithClock expected timed violation, err=%v viols=%v", err, replayed.Violations)
	}
	shrunk, err := temporal.Shrink(context.Background(), temporal.ShrinkConfig[counterState, string]{
		NewDriver:      func() temporal.Driver[counterState, string] { return &counterDriver{} },
		Properties:     props,
		TargetProperty: "hit-within-1s",
		NewClock:       newAdvancingClock,
		MaxAttempts:    16,
	}, actions)
	if err != nil || !shrunk.Reproduced {
		t.Fatalf("Shrink with NewClock failed: err=%v res=%+v", err, shrunk)
	}

	initErr := errors.New("offline")
	_, err = temporal.Shrink(context.Background(), temporal.ShrinkConfig[int, string]{
		NewDriver:  func() temporal.Driver[int, string] { return failingInitDriver{err: initErr} },
		Properties: []temporal.Property[int]{{Name: "p", Formula: temporal.True[int]()}},
	}, []string{"a"})
	if !errors.Is(err, initErr) {
		t.Fatalf("expected initial error %v to propagate, got %v", initErr, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	_, err = temporal.Shrink(ctx, temporal.ShrinkConfig[int, string]{
		NewDriver: func() temporal.Driver[int, string] { return cancelAfterInitDriver{cancel: cancel} },
		Properties: []temporal.Property[int]{
			{Name: "ev", Formula: temporal.Eventually(temporal.Now("one", func(v int) bool { return v == 1 }))},
		},
	}, []string{"hit"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled replay to return context.Canceled, got %v", err)
	}
}

func TestBigWeightProportionalAndClockParity(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	tree := temporal.Branches(
		temporal.Branch[string]{Weight: math.MaxInt, Tree: temporal.Leaf("a")},
		temporal.Branch[string]{Weight: math.MaxInt, Tree: temporal.Leaf("b")},
		temporal.Branch[string]{Weight: math.MaxInt, Tree: temporal.Leaf("c")},
		temporal.Branch[string]{Weight: math.MaxInt, Tree: temporal.Leaf("d")},
	)
	counts := map[string]int{}
	for range 400 {
		got, ok := tree.Pick(rng)
		if !ok {
			t.Fatal("Pick failed on 4x MaxInt branches")
		}
		counts[got]++
	}
	for _, k := range []string{"a", "b", "c", "d"} {
		if counts[k] < 50 {
			t.Fatalf("branch %q starved under 4x MaxInt weights: %v", k, counts)
		}
	}

	newOneSecClock := func() func() time.Time {
		cur := time.Unix(1_700_000_000, 0)
		return func() time.Time {
			out := cur
			cur = cur.Add(time.Second)
			return out
		}
	}
	props := []temporal.Property[counterState]{
		{
			Name: "within-1.5s",
			Formula: temporal.Within(temporal.Eventually(temporal.Now("v>=2", func(s counterState) bool {
				return s.Value >= 2
			})), 1500*time.Millisecond),
		},
	}
	runRes, err := temporal.Run(context.Background(), temporal.Config[counterState, string]{
		Driver:     &counterDriver{},
		Properties: props,
		Actions:    func(counterState) temporal.Tree[string] { return temporal.Leaf("inc") },
		Seed:       1,
		MaxSteps:   2,
		Now:        newOneSecClock(),
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	repRes, err := temporal.ReplayWithClock(context.Background(), &counterDriver{}, props, runRes.Trace.Actions(), newOneSecClock())
	if err != nil {
		t.Fatalf("ReplayWithClock: %v", err)
	}
	if (len(runRes.Violations) > 0) != (len(repRes.Violations) > 0) {
		t.Fatalf("Run vs ReplayWithClock verdict mismatch: run=%v replay=%v", runRes.Violations, repRes.Violations)
	}
}

type failCaptureTB struct {
	testing.TB
	failed bool
	msg    string
}

func (f *failCaptureTB) Helper() {}
func (f *failCaptureTB) Fatalf(format string, args ...any) {
	f.failed = true
	f.msg = strings.TrimSpace(format)
}

func TestCheckFailsOnCanceledRun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	spy := &failCaptureTB{TB: t}
	temporal.Check(spy, ctx, temporal.Config[int, string]{
		Driver: cancelAfterInitDriver{cancel: cancel},
		Properties: []temporal.Property[int]{
			{Name: "ev", Formula: temporal.Eventually(temporal.Now("one", func(v int) bool { return v == 1 }))},
		},
		Actions:  func(int) temporal.Tree[string] { return temporal.Leaf("noop") },
		Seed:     1,
		MaxSteps: 5,
	})
	if !spy.failed || !strings.Contains(spy.msg, "canceled") {
		t.Fatalf("expected temporal.Check to report canceled run, got failed=%v msg=%q", spy.failed, spy.msg)
	}
}

func TestAdversarialCoreRegressions(t *testing.T) {
	// 1. Nil driver returned from ShrinkConfig.NewDriver must return an error, not panic.
	_, err := temporal.Shrink(context.Background(), temporal.ShrinkConfig[int, string]{
		NewDriver:  func() temporal.Driver[int, string] { return nil },
		Properties: []temporal.Property[int]{{Name: "p", Formula: temporal.True[int]()}},
	}, []string{"a"})
	if err == nil {
		t.Fatal("expected error when NewDriver returns nil")
	}

	// 2. Within(Always(p), 0) must stay active across equal timestamps at T0 (duality with !Within(Eventually(!p), 0)).
	pos := temporal.Now("pos", func(v int) bool { return v > 0 })
	base := time.Unix(1_700_000_000, 0)
	monA := temporal.NewMonitor(temporal.Property[int]{Name: "a", Formula: temporal.Within(temporal.Always(pos), 0)})
	monB := temporal.NewMonitor(temporal.Property[int]{Name: "b", Formula: temporal.Not(temporal.Within(temporal.Eventually(temporal.Not(pos)), 0))})
	vA := append(monA.Step(0, base, 1), monA.Step(1, base, 0)...)
	vB := append(monB.Step(0, base, 1), monB.Step(1, base, 0)...)
	if len(vA) == 0 || len(vB) == 0 {
		t.Fatalf("expected both Within(Always,0) and its dual to fail on equal-timestamp violation: vA=%v vB=%v", vA, vB)
	}

	// 3. Always(Not(Eventually(...))) deduplicates in O(N) over 10k steps.
	never := temporal.Now("never", func(v int) bool { return v == -99 })
	mon := temporal.NewMonitor(temporal.Property[int]{
		Name:    "always-not-eventually",
		Formula: temporal.Always(temporal.Not(temporal.Eventually(never))),
	})
	for i := range 10000 {
		if viols := mon.Step(i, base.Add(time.Duration(i)*time.Millisecond), i); len(viols) > 0 {
			t.Fatalf("unexpected violation at step %d: %v", i, viols)
		}
	}
	if viols := mon.Finish(9999, base.Add(10*time.Second)); len(viols) > 0 {
		t.Fatalf("unexpected finish violation: %v", viols)
	}
}

func TestAdversarialRound2CoreRegressions(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	// 1. Composite G F G p and Not(Not(Eventually)) stay O(N) over 5k steps.
	pos := temporal.Now("pos", func(v int) bool { return v >= 0 })
	never := temporal.Now("never", func(v int) bool { return v < 0 })
	mon := temporal.NewMonitor(
		temporal.Property[int]{Name: "gfg", Formula: temporal.Always(temporal.Eventually(temporal.Always(pos)))},
		temporal.Property[int]{Name: "notnot", Formula: temporal.Always(temporal.Not(temporal.Not(temporal.Eventually(never))))},
	)
	for i := range 5000 {
		mon.Step(i, base.Add(time.Duration(i)*time.Millisecond), i)
	}

	// 2. 0-step Monitor.Finish makes Implies(Now(true), Eventually(true)) hold vacuously.
	emptyMon := temporal.NewMonitor(temporal.Property[int]{
		Name: "vacuous-implies",
		Formula: temporal.Implies(
			temporal.Now("req", func(int) bool { return true }),
			temporal.Eventually(temporal.Now("resp", func(int) bool { return true })),
		),
	})
	if viols := emptyMon.Finish(0, base); len(viols) > 0 {
		t.Fatalf("expected 0-step Implies(Now, Eventually) to hold vacuously, got %v", viols)
	}

	// 3. Already-canceled ctx never runs Init or passes as all_definite.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	spy := &failCaptureTB{TB: t}
	res := temporal.Check(spy, canceled, temporal.Config[counterState, string]{
		Driver: &counterDriver{},
		Properties: []temporal.Property[counterState]{
			{Name: "init-zero", Formula: temporal.Now("zero", func(s counterState) bool { return s.Value == 0 })},
		},
		Actions: func(counterState) temporal.Tree[string] { return temporal.Leaf("inc") },
		Seed:    1,
	})
	if !spy.failed || res.StopReason != "canceled" || res.Steps != 0 {
		t.Fatalf("expected pre-canceled Check to fail with 0 steps, got failed=%v stop=%q steps=%d", spy.failed, res.StopReason, res.Steps)
	}
	shrunk, err := temporal.Shrink(canceled, temporal.ShrinkConfig[counterState, string]{
		NewDriver:  func() temporal.Driver[counterState, string] { return &counterDriver{} },
		Properties: []temporal.Property[counterState]{{Name: "p", Formula: temporal.True[counterState]()}},
	}, []string{"inc"})
	if !errors.Is(err, context.Canceled) || shrunk.Attempts != 0 {
		t.Fatalf("expected pre-canceled Shrink to return Canceled with 0 attempts, got err=%v attempts=%d", err, shrunk.Attempts)
	}
}

type cancelingInitDriver struct{ cancel context.CancelFunc }

func (d *cancelingInitDriver) Init(ctx context.Context) (int, error) {
	d.cancel()
	return 0, ctx.Err()
}
func (d *cancelingInitDriver) Apply(context.Context, string) (int, error) { return 0, nil }
func (d *cancelingInitDriver) Close() error                               { return nil }

func TestAdversarialRound3CoreRegressions(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	pos := temporal.Now("pos", func(v int) bool { return v >= 0 })
	never := temporal.Now("never", func(v int) bool { return v < 0 })

	mon := temporal.NewMonitor(
		temporal.Property[int]{Name: "until-nested", Formula: temporal.Until(temporal.Always(pos), temporal.Eventually(never))},
		temporal.Property[int]{Name: "always-until-nested", Formula: temporal.Always(temporal.Until(temporal.Always(pos), temporal.Eventually(never)))},
		temporal.Property[int]{Name: "always-within-ev", Formula: temporal.Always(temporal.Within(temporal.Eventually(never), 10*time.Second))},
		temporal.Property[int]{Name: "always-within-always", Formula: temporal.Always(temporal.Within(temporal.Always(pos), 10*time.Second))},
		temporal.Property[int]{Name: "always-ev-within-ev", Formula: temporal.Always(temporal.Eventually(temporal.Within(temporal.Eventually(never), 5*time.Second)))},
	)
	for i := range 5000 {
		mon.Step(i, base.Add(time.Duration(i)*time.Millisecond), i)
	}

	monSub := temporal.NewMonitor(temporal.Property[int]{
		Name:    "within-ev-earliest",
		Formula: temporal.Always(temporal.Within(temporal.Eventually(temporal.Now("hit", func(v int) bool { return v == 100 })), 10*time.Millisecond)),
	})
	var sawViol bool
	for i := range 15 {
		if viols := monSub.Step(i, base.Add(time.Duration(i)*time.Millisecond), i); len(viols) > 0 {
			sawViol = true
			if viols[0].Step != 11 {
				t.Fatalf("expected earliest deadline violation at step 11, got step %d", viols[0].Step)
			}
			break
		}
	}
	if !sawViol {
		t.Fatal("expected Within deadline subsumption to preserve earliest failing deadline")
	}

	ctx, cancel := context.WithCancel(context.Background())
	res, err := temporal.Run(ctx, temporal.Config[int, string]{
		Driver:     &cancelingInitDriver{cancel: cancel},
		Properties: []temporal.Property[int]{{Name: "ok", Formula: temporal.True[int]()}},
		Actions:    func(int) temporal.Tree[string] { return temporal.Leaf("a") },
	})
	if err != nil || res.StopReason != "canceled" {
		t.Fatalf("Run canceled during Init: got stop=%q err=%v", res.StopReason, err)
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	rep, err := temporal.Replay(ctx2, &cancelingInitDriver{cancel: cancel2}, []temporal.Property[int]{{Name: "ok", Formula: temporal.True[int]()}}, []string{"a"})
	if err != nil || rep.StopReason != "canceled" {
		t.Fatalf("Replay canceled during Init: got stop=%q err=%v", rep.StopReason, err)
	}
}

func assertPanics(t *testing.T, name string, fn func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Fatalf("%s: expected panic", name)
		}
	}()
	fn()
}

func TestRefusalAndNilInputGuards(t *testing.T) {
	pos := temporal.Now("pos", func(v int) bool { return v > 0 })
	assertPanics(t, "Within(Now)", func() { temporal.Within(pos, time.Second) })
	assertPanics(t, "Within(negative)", func() { temporal.Within(temporal.Eventually(pos), -time.Nanosecond) })
	_ = temporal.Within(temporal.Eventually(pos), 0)

	assertPanics(t, "Leaf.Pick(nil)", func() { temporal.Leaf("a").Pick(nil) })
	if got, ok := temporal.Leaf("a").Pick(rand.New(rand.NewSource(1))); !ok || got != "a" {
		t.Fatalf("control Leaf.Pick = (%q, %v)", got, ok)
	}

	leaf := temporal.Leaf("a")
	if got, ok := leaf.Filter(nil).Pick(rand.New(rand.NewSource(1))); !ok || got != "a" {
		t.Fatalf("Filter(nil) = (%q, %v)", got, ok)
	}
	if !temporal.MapTree[string, int](leaf, nil).IsEmpty() {
		t.Fatal("MapTree(nil) must return Empty")
	}
	gen := func(int) temporal.Tree[string] { return leaf }
	if !temporal.When[int, string](nil, gen)(0).IsEmpty() || !temporal.When[int, string](func(int) bool { return true }, nil)(0).IsEmpty() {
		t.Fatal("When with nil pred or gen must return Empty")
	}
	if !temporal.FilterGenerator[int, string](nil, func(string) bool { return true })(0).IsEmpty() {
		t.Fatal("FilterGenerator(nil, ...) must return Empty")
	}
	if got, ok := temporal.FilterGenerator(gen, nil)(0).Pick(rand.New(rand.NewSource(1))); !ok || got != "a" {
		t.Fatalf("FilterGenerator(gen, nil) = (%q, %v)", got, ok)
	}

	ctx := context.Background()
	if _, err := temporal.Run(ctx, temporal.Config[counterState, string]{Actions: func(counterState) temporal.Tree[string] { return leaf }}); err == nil {
		t.Fatal("Run without Driver must error")
	}
	if _, err := temporal.Run(ctx, temporal.Config[counterState, string]{Driver: &counterDriver{}}); err == nil {
		t.Fatal("Run without Actions must error")
	}
	if _, err := temporal.Replay[counterState, string](ctx, nil, nil, nil); err == nil {
		t.Fatal("Replay without Driver must error")
	}
	if _, err := temporal.Shrink(ctx, temporal.ShrinkConfig[counterState, string]{}, []string{"inc"}); err == nil {
		t.Fatal("Shrink without NewDriver must error")
	}
}
