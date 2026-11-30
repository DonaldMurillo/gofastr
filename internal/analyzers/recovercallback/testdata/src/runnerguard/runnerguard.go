// Package runnerguard pins the runner leg: a literal passed to a
// package-local function that defers a recover and calls the literal
// directly runs under that recover.
package runnerguard

import (
	"bufio"
	"context"
)

type Tool struct {
	Gate func(ctx context.Context) error
}

type S struct{ tools map[string]Tool }

func (s *S) Serve(in *bufio.Reader) {
	scanner := bufio.NewScanner(in)
	for scanner.Scan() {
		s.Handle(scanner.Bytes())
	}
}

func (s *S) Handle(line []byte) {
	t := s.tools[string(line)]
	ctx := context.Background()
	var err error
	guarded("gate", func() { err = t.Gate(ctx) })
	unguarded(func() { err = t.Gate(ctx) }) // want `recovercallback: t\.Gate is invoked with no recover in scope`
	launches(func() { err = t.Gate(ctx) })  // want `recovercallback: t\.Gate is invoked with no recover in scope`
	keeps(func() { err = t.Gate(ctx) })     // want `recovercallback: t\.Gate is invoked with no recover in scope`
	guarded("gate", nil)
	_ = err
}

// guarded recovers on its own frame and calls fn there: quiet.
func guarded(_ string, fn func()) (panicked bool) {
	defer func() {
		if r := recover(); r != nil {
			panicked = true
		}
	}()
	fn()
	return false
}

// unguarded calls fn with no recover anywhere.
func unguarded(fn func()) { fn() }

// launches recovers, but fn runs on another goroutine.
func launches(fn func()) {
	defer func() { _ = recover() }()
	go fn()
}

var kept func()

// keeps recovers, but only stores fn for a later caller.
func keeps(fn func()) {
	defer func() { _ = recover() }()
	kept = fn
}
