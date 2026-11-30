// Package shapes holds the quiet and firing shapes the other fixtures
// leave out.
package shapes

import (
	"sync"
	"time"
)

type step struct{ run func() }

type config struct{ Steps []step }

type Runner struct {
	mu    sync.Mutex
	cfg   config
	now   func() time.Time
	hooks map[string]func()
	other *Runner
}

// ownBatch: a range over the receiver's own configured batch under a
// deferred release runs to completion by design: quiet.
func (r *Runner) ownBatch() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.cfg.Steps {
		s.run()
	}
}

// mapLoop: a range over a map is a registry walk, deferred release or
// not.
func (r *Runner) mapLoop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, h := range r.hooks {
		h() // want `callbackunderlock: h is called while r\.mu is held`
	}
}

// loopOnOwnRoot: a callback on the mutex's own object, but called in a
// loop that is not the receiver's batch.
func (r *Runner) loopOnOwnRoot(n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := 0; i < n; i++ {
		r.cfg.Steps[0].run() // want `callbackunderlock: r\.cfg\.Steps\[0\]\.run is called while r\.mu is held`
	}
}

// clock: an injected time source is no callback.
func (r *Runner) clock() time.Time {
	r.mu.Lock()
	t := r.now()
	r.mu.Unlock()
	return t
}

// closure: a literal launched under the lock runs outside the region.
func (r *Runner) closure() {
	r.mu.Lock()
	go func() { r.other.hooks["x"]() }()
	r.mu.Unlock()
}

// twoLocksOneReport: a call that breaks two held locks reports once.
func (r *Runner) twoLocksOneReport() {
	r.mu.Lock()
	r.other.mu.Lock()
	r.hooks["x"]() // want `callbackunderlock: r\.hooks\["x"\] is called while r\.mu is held`
	r.other.mu.Unlock()
	r.mu.Unlock()
}

type fakeMu struct{}

func (fakeMu) Lock()   {}
func (fakeMu) Unlock() {}

type wrapped struct {
	mu fakeMu
	cb func()
}

// wrapper: a type's own Lock method opens no region.
func (w *wrapped) wrapper() {
	w.mu.Lock()
	w.cb()
	w.mu.Unlock()
}

func pick[T any](v T) T { return v }

// generic: an index over a generic function is an instantiation.
func (r *Runner) generic() {
	r.mu.Lock()
	_ = pick[int](1)
	r.mu.Unlock()
}
