package a

import "strconv"

type mixed struct{}

func (mixed) lookup() (int, error, string) { return 0, nil, "" }

// An error that is not the last result is not the refusal back-channel.
func middleError(m mixed) {
	n, _, s := m.lookup()
	println(n, s)
}

// A package function's dropped error is not this rule's.
func packageFunc() {
	n, _ := strconv.Atoi("1")
	println(n)
}

// A closure is checked once.
func inClosure(m *Manager) {
	f := func() {
		ch, cancel, _ := m.subscribeImpl("s") // want `assignment discards the error from subscribeImpl`
		cancel()
		<-ch
	}
	f()
}
