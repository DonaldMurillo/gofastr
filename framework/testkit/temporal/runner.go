package temporal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
)

const defaultMaxSteps = 200

// Driver executes actions against a system under test and observes its state.
type Driver[S, A any] interface {
	Init(ctx context.Context) (S, error)
	Apply(ctx context.Context, action A) (S, error)
	Close() error
}

// Step records one state observation along with the action that led to it.
type Step[S, A any] struct {
	Index      int           `json:"index"`
	Elapsed    time.Duration `json:"elapsed"`
	Action     *A            `json:"action,omitempty"`
	State      S             `json:"state"`
	Violations []Violation   `json:"violations,omitempty"`
}

// Trace is a serializable record of a temporal property run.
type Trace[S, A any] struct {
	Seed  int64        `json:"seed"`
	Steps []Step[S, A] `json:"steps"`
}

// Actions returns the sequence of applied actions in tr (excluding initial state 0).
func (tr Trace[S, A]) Actions() []A {
	out := make([]A, 0, len(tr.Steps))
	for _, s := range tr.Steps {
		if s.Action != nil {
			out = append(out, *s.Action)
		}
	}
	return out
}

// Config configures one autonomous exploration run.
type Config[S, A any] struct {
	Driver     Driver[S, A]
	Properties []Property[S]
	Actions    Generator[S, A]
	Seed       int64
	MaxSteps   int
	// TimeLimit bounds the exploration loop between observations. To also bound
	// cooperative Driver.Init or Driver.Apply calls, set a deadline on ctx.
	TimeLimit       time.Duration
	ExitOnViolation bool
	OnStep          func(Step[S, A])
	Now             func() time.Time
}

// Result summarizes a completed [Run] or [Replay].
type Result[S, A any] struct {
	Seed       int64
	Steps      int
	Violations []Violation
	Trace      Trace[S, A]
	StopReason string
}

// Run executes a seeded exploration loop against cfg.Driver until a stopping
// condition (MaxSteps, TimeLimit, ExitOnViolation, AllDefinite, no actions, or
// context cancellation) is reached.
func Run[S, A any](ctx context.Context, cfg Config[S, A]) (Result[S, A], error) {
	if cfg.Driver == nil {
		return Result[S, A]{}, errors.New("temporal: Driver is required")
	}
	if cfg.Actions == nil {
		return Result[S, A]{}, errors.New("temporal: Actions generator is required")
	}
	seed := cfg.Seed
	if seed == 0 {
		seed = time.Now().UnixNano()
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	maxSteps := cfg.MaxSteps
	if maxSteps <= 0 && cfg.TimeLimit <= 0 {
		maxSteps = defaultMaxSteps
	}
	rng := rand.New(rand.NewSource(seed))
	mon := NewMonitor(cfg.Properties...)
	res := Result[S, A]{Seed: seed, Trace: Trace[S, A]{Seed: seed}}
	if ctx.Err() != nil {
		return finalizeRun(&res, mon, nowFn(), "canceled"), nil
	}

	st, err := cfg.Driver.Init(ctx)
	if err != nil {
		if ctx.Err() != nil && isContextErr(err) {
			return finalizeRun(&res, mon, nowFn(), "canceled"), nil
		}
		return res, fmt.Errorf("temporal: init: %w", err)
	}
	obsAt := nowFn()
	start := obsAt
	var deadline time.Time
	if cfg.TimeLimit > 0 {
		deadline = start.Add(cfg.TimeLimit)
	}
	recordStep(&res, mon, 0, start, obsAt, nil, st, cfg.OnStep)
	if stop := shouldStop(ctx, mon, &res, cfg.ExitOnViolation, 0, maxSteps, deadline, obsAt); stop != "" {
		return finalizeRun(&res, mon, obsAt, stop), nil
	}

	return exploreLoop(ctx, cfg, rng, mon, &res, st, start, obsAt, maxSteps, deadline, nowFn)
}

func isContextErr(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func exploreLoop[S, A any](
	ctx context.Context,
	cfg Config[S, A],
	rng *rand.Rand,
	mon *Monitor[S],
	res *Result[S, A],
	st S,
	start, lastAt time.Time,
	maxSteps int,
	deadline time.Time,
	nowFn func() time.Time,
) (Result[S, A], error) {
	for stepIdx := 1; ; stepIdx++ {
		act, ok := cfg.Actions(st).Pick(rng)
		if !ok {
			return finalizeRun(res, mon, lastAt, "no_actions"), nil
		}
		nextState, err := cfg.Driver.Apply(ctx, act)
		if err != nil {
			if ctx.Err() != nil && isContextErr(err) {
				return finalizeRun(res, mon, lastAt, "canceled"), nil
			}
			return *res, fmt.Errorf("temporal: step %d: %w", stepIdx, err)
		}
		st = nextState
		actCopy := act
		lastAt = nowFn()
		recordStep(res, mon, stepIdx, start, lastAt, &actCopy, st, cfg.OnStep)
		if stop := shouldStop(ctx, mon, res, cfg.ExitOnViolation, stepIdx, maxSteps, deadline, lastAt); stop != "" {
			return finalizeRun(res, mon, lastAt, stop), nil
		}
	}
}

func recordStep[S, A any](
	res *Result[S, A],
	mon *Monitor[S],
	idx int,
	start, at time.Time,
	act *A,
	st S,
	onStep func(Step[S, A]),
) {
	viols := mon.Step(idx, at, st)
	step := Step[S, A]{
		Index:      idx,
		Elapsed:    at.Sub(start),
		Action:     act,
		State:      st,
		Violations: viols,
	}
	res.Steps = idx + 1
	res.Violations = append(res.Violations, viols...)
	res.Trace.Steps = append(res.Trace.Steps, step)
	if onStep != nil {
		onStep(step)
	}
}

func shouldStop[S, A any](
	ctx context.Context,
	mon *Monitor[S],
	res *Result[S, A],
	exitOnViol bool,
	stepIdx, maxSteps int,
	deadline time.Time,
	now time.Time,
) string {
	if exitOnViol && len(res.Violations) > 0 {
		return "violation"
	}
	if mon.AllDefinite() {
		return "all_definite"
	}
	if ctx.Err() != nil {
		return "canceled"
	}
	if maxSteps > 0 && stepIdx >= maxSteps {
		return "max_steps"
	}
	if !deadline.IsZero() && !now.Before(deadline) {
		return "time_limit"
	}
	return ""
}

func finalizeRun[S, A any](res *Result[S, A], mon *Monitor[S], at time.Time, reason string) Result[S, A] {
	if reason != "canceled" {
		lastIdx := max(0, res.Steps-1)
		if trailing := mon.Finish(lastIdx, at); len(trailing) > 0 {
			res.Violations = append(res.Violations, trailing...)
			if n := len(res.Trace.Steps); n > 0 {
				res.Trace.Steps[n-1].Violations = slices.Concat(res.Trace.Steps[n-1].Violations, trailing)
			}
		}
	}
	res.StopReason = reason
	return *res
}

// Replay deterministically applies a recorded sequence of actions against drv
// and evaluates props on every observed state.
func Replay[S, A any](
	ctx context.Context,
	drv Driver[S, A],
	props []Property[S],
	actions []A,
) (Result[S, A], error) {
	return ReplayWithClock(ctx, drv, props, actions, nil)
}

// ReplayWithClock is like [Replay] but uses now for observation timestamps so
// time-bounded formulas ([Within]) reproduce deterministically under a custom clock.
func ReplayWithClock[S, A any](
	ctx context.Context,
	drv Driver[S, A],
	props []Property[S],
	actions []A,
	now func() time.Time,
) (Result[S, A], error) {
	if drv == nil {
		return Result[S, A]{}, errors.New("temporal: Driver is required")
	}
	if now == nil {
		now = time.Now
	}
	mon := NewMonitor(props...)
	res := Result[S, A]{}
	if ctx.Err() != nil {
		return finalizeRun(&res, mon, now(), "canceled"), nil
	}
	st, err := drv.Init(ctx)
	if err != nil {
		if ctx.Err() != nil && isContextErr(err) {
			return finalizeRun(&res, mon, now(), "canceled"), nil
		}
		return res, fmt.Errorf("temporal: replay init: %w", err)
	}
	lastAt := now()
	start := lastAt
	recordStep(&res, mon, 0, start, lastAt, nil, st, nil)
	if ctx.Err() != nil {
		return finalizeRun(&res, mon, lastAt, "canceled"), nil
	}
	return replayActions(ctx, drv, mon, &res, actions, start, lastAt, now)
}

func replayActions[S, A any](
	ctx context.Context,
	drv Driver[S, A],
	mon *Monitor[S],
	res *Result[S, A],
	actions []A,
	start, lastAt time.Time,
	now func() time.Time,
) (Result[S, A], error) {
	for i, act := range actions {
		if ctx.Err() != nil {
			return finalizeRun(res, mon, lastAt, "canceled"), nil
		}
		st, err := drv.Apply(ctx, act)
		if err != nil {
			if ctx.Err() != nil && isContextErr(err) {
				return finalizeRun(res, mon, lastAt, "canceled"), nil
			}
			return *res, fmt.Errorf("temporal: replay step %d: %w", i+1, err)
		}
		actCopy := act
		lastAt = now()
		recordStep(res, mon, i+1, start, lastAt, &actCopy, st, nil)
	}
	return finalizeRun(res, mon, lastAt, "replayed"), nil
}

// SaveTrace atomically writes tr as JSON to path.
func SaveTrace[S, A any](path string, tr Trace[S, A]) error {
	data, err := json.MarshalIndent(tr, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".temporal-trace-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	committed = true
	return nil
}

// LoadTrace reads a JSON trace written by [SaveTrace].
func LoadTrace[S, A any](path string) (Trace[S, A], error) {
	var tr Trace[S, A]
	data, err := os.ReadFile(path)
	if err != nil {
		return tr, err
	}
	if err := jsonexact.Unmarshal(data, &tr); err != nil {
		return tr, err
	}
	return tr, nil
}

// FormatViolations returns a concise diagnostic summary of violations.
func FormatViolations(viols []Violation) string {
	var b strings.Builder
	for i, v := range viols {
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "- %s violated at step %d (+%s): %s", v.Property, v.Step, v.Elapsed.Round(time.Millisecond), v.Reason)
	}
	return b.String()
}

// Check runs [Run] inside a Go test and fails t if an error, cancellation, or
// property violation occurs.
func Check[S, A any](t testing.TB, ctx context.Context, cfg Config[S, A]) Result[S, A] {
	t.Helper()
	res, err := Run(ctx, cfg)
	if err != nil {
		t.Fatalf("temporal run failed (seed=%d): %v", res.Seed, err)
	}
	if len(res.Violations) > 0 {
		t.Fatalf("temporal property violation (seed=%d, steps=%d):\n%s",
			res.Seed, res.Steps, FormatViolations(res.Violations))
	}
	if res.StopReason == "canceled" {
		t.Fatalf("temporal run canceled before completion (seed=%d, steps=%d)", res.Seed, res.Steps)
	}
	return res
}
