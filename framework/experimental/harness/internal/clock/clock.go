// Package clock abstracts the wall clock for deterministic tests.
package clock

import "time"

type (
	// Clock is the time source: System for the wall clock, Fake for tests.
	Clock interface {
		Now() time.Time
		Sleep(d time.Duration)
	}
	systemClock struct{}
	// Fake is a manually-advanced clock for deterministic tests.
	Fake struct{ now time.Time }
)

var _ Clock = (*Fake)(nil)

func System() Clock                       { return systemClock{} }
func (systemClock) Now() time.Time        { return time.Now() }
func (systemClock) Sleep(d time.Duration) { time.Sleep(d) }
func NewFake(start time.Time) *Fake       { return &Fake{now: start} }
func (f *Fake) Now() time.Time            { return f.now }
func (f *Fake) Sleep(d time.Duration)     { f.now = f.now.Add(d) }
func (f *Fake) Advance(d time.Duration)   { f.now = f.now.Add(d) }
