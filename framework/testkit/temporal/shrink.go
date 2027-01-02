package temporal

import (
	"context"
	"errors"
	"slices"
	"time"
)

// ShrinkConfig configures delta-debugging trace minimization.
type ShrinkConfig[S, A any] struct {
	NewDriver      func() Driver[S, A]
	Properties     []Property[S]
	TargetProperty string
	MaxAttempts    int
	// NewClock optionally constructs a fresh clock for each candidate replay
	// so time-bounded properties (Within) reproduce identically to Run.
	NewClock func() func() time.Time
}

// ShrinkResult holds the minimized action sequence returned by [Shrink].
type ShrinkResult[A any] struct {
	OriginalLen int
	ShrunkLen   int
	Actions     []A
	Attempts    int
	Reproduced  bool
}

// Shrink reduces actions to a shorter subsequence that still violates
// cfg.TargetProperty (or any property when TargetProperty is empty) using
// delta debugging (ddmin).
func Shrink[S, A any](ctx context.Context, cfg ShrinkConfig[S, A], actions []A) (ShrinkResult[A], error) {
	if cfg.NewDriver == nil {
		return ShrinkResult[A]{}, errors.New("temporal: ShrinkConfig.NewDriver is required")
	}
	maxAttempts := cfg.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 128
	}
	best := slices.Clone(actions)
	res := ShrinkResult[A]{OriginalLen: len(actions), ShrunkLen: len(actions), Actions: best}
	attempts := 0
	if err := ctx.Err(); err != nil {
		return res, err
	}

	attempts++
	ok, err := reproducesViolation(ctx, cfg, best)
	if err != nil {
		res.Attempts = attempts
		return res, err
	}
	if !ok {
		res.Attempts = attempts
		return res, nil
	}
	res.Reproduced = true

	stop := func() bool {
		return attempts >= maxAttempts || ctx.Err() != nil
	}
	testCandidate := func(cand []A) bool {
		if stop() {
			return false
		}
		attempts++
		ok, err := reproducesViolation(ctx, cfg, cand)
		return err == nil && ok
	}

	best = ddmin(best, stop, testCandidate)
	res.Actions = best
	res.ShrunkLen = len(best)
	res.Attempts = attempts
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	return res, nil
}

func ddmin[A any](cur []A, stop func() bool, check func([]A) bool) []A {
	if len(cur) == 0 || stop() {
		return cur
	}
	if check(nil) {
		return nil
	}
	granularity := 2
	for len(cur) >= 2 && !stop() {
		next, reduced, fromChunk := shrinkPass(cur, granularity, stop, check)
		if reduced {
			cur = next
			if fromChunk {
				granularity = 2
			} else {
				granularity = min(len(cur), max(2, granularity-1))
			}
			continue
		}
		if stop() || granularity >= len(cur) {
			break
		}
		granularity = min(len(cur), granularity*2)
	}
	return cur
}

func shrinkPass[A any](cur []A, n int, stop func() bool, check func([]A) bool) ([]A, bool, bool) {
	if n <= 0 || len(cur) == 0 {
		return cur, false, false
	}
	chunkSize := (len(cur) + n - 1) / n
	numChunks := (len(cur) + chunkSize - 1) / chunkSize
	for i := 0; i < len(cur); i += chunkSize {
		if stop() {
			return cur, false, false
		}
		end := min(len(cur), i+chunkSize)
		complement := make([]A, 0, len(cur)-(end-i))
		complement = append(complement, cur[:i]...)
		complement = append(complement, cur[end:]...)
		if check(complement) {
			return complement, true, false
		}
	}
	if numChunks <= 2 {
		return cur, false, false
	}
	for i := 0; i < len(cur); i += chunkSize {
		if stop() {
			return cur, false, false
		}
		end := min(len(cur), i+chunkSize)
		chunk := slices.Clone(cur[i:end])
		if len(chunk) < len(cur) && check(chunk) {
			return chunk, true, true
		}
	}
	return cur, false, false
}

func reproducesViolation[S, A any](ctx context.Context, cfg ShrinkConfig[S, A], actions []A) (bool, error) {
	drv := cfg.NewDriver()
	if drv == nil {
		return false, errors.New("temporal: ShrinkConfig.NewDriver returned nil")
	}
	defer func() { _ = drv.Close() }()
	var nowFn func() time.Time
	if cfg.NewClock != nil {
		nowFn = cfg.NewClock()
	}
	res, err := ReplayWithClock(ctx, drv, cfg.Properties, actions, nowFn)
	if err != nil {
		return false, err
	}
	if res.StopReason == "canceled" || ctx.Err() != nil {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		return false, context.Canceled
	}
	for _, v := range res.Violations {
		if cfg.TargetProperty == "" || v.Property == cfg.TargetProperty {
			return true, nil
		}
	}
	return false, nil
}
