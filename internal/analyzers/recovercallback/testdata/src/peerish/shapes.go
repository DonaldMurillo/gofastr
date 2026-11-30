package peerish

import "context"

type canceller struct {
	cancelFn func(error)
	hooks    map[string]func()
}

func pick[T any]() T {
	var zero T
	return zero
}

func (c *canceller) loop(in <-chan string) {
	for name := range in {
		c.cancelFn(nil)             // quiet: a cancel-named slot is context plumbing
		c.hooks[name]()             // want `recovercallback: c\.hooks\[name\] is invoked with no recover in scope`
		_ = pick[context.Context]() // quiet: an instantiation, not a map lookup
	}
}
