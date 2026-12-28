// Package logfield pins the printf-logger posture (review finding B3):
// a func(format string, args ...any)-shaped field is logging plumbing,
// not an app callback — the sibling analyzer recovercallback already
// classifies those fields as infrastructure — so progress-logging
// inside a locked walk is quiet. A func field of any other shape under
// the lock still fires.
package logfield

import (
	"fmt"
	"sync"
	"time"
)

type Reg struct {
	mu      sync.Mutex
	entries map[string]int
	logf    func(format string, args ...any)
	gate    func(name string) error
}

// flushed is the standard idiom: log each entry while walking the
// registry under its lock. Quiet.
func (r *Reg) flushed() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for name := range r.entries {
		r.logf("flushing %s", name)
	}
}

// gated: a non-printf func field invoked under the lock. Fires.
func (r *Reg) gated(name string) error {
	r.mu.Lock()
	err := r.gate(name) // want `callbackunderlock: r\.gate is called while r\.mu is held`
	r.mu.Unlock()
	return err
}

// Near shapes: each misses one part of the printf or clock shape, so each
// is an app callback and fires under the lock.
type Near struct {
	mu        sync.Mutex
	errf      func(format string, args ...any) error
	intf      func(code int, args ...any)
	slicef    func(format string, args []any)
	stringsf  func(format string, args ...string)
	stringerf func(format string, args ...fmt.Stringer)
	threef    func(format string, args []any, extra ...any)
	clockArg  func(zone int) time.Time
	clockErr  func() (time.Time, error)
	clockInt  func() int
}

func (n *Near) called() {
	n.mu.Lock()
	_ = n.errf("x")     // want `callbackunderlock: n\.errf is called while n\.mu is held`
	n.intf(1)           // want `callbackunderlock: n\.intf is called while n\.mu is held`
	n.slicef("x", nil)  // want `callbackunderlock: n\.slicef is called while n\.mu is held`
	n.stringerf("x")    // want `callbackunderlock: n\.stringerf is called while n\.mu is held`
	n.stringsf("x")     // want `callbackunderlock: n\.stringsf is called while n\.mu is held`
	n.threef("x", nil)  // want `callbackunderlock: n\.threef is called while n\.mu is held`
	_ = n.clockArg(0)   // want `callbackunderlock: n\.clockArg is called while n\.mu is held`
	_, _ = n.clockErr() // want `callbackunderlock: n\.clockErr is called while n\.mu is held`
	_ = n.clockInt()    // want `callbackunderlock: n\.clockInt is called while n\.mu is held`
	n.mu.Unlock()
}
