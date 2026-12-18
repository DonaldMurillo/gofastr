package livehub

import (
	"slices"
	"sync"
	"time"
)

// Bounds of the periodic recheck's join budget, per window on one
// replica. A reset check spends it too.
const (
	tickWindow           = 60 * time.Second
	tickBudgetMax        = 256  // joins for one tenant's streams
	tickPrincipalShare   = 128  // of those, joins for one signed-in user's streams
	tickAnonShare        = 64   // of those, joins for every anonymous stream of the tenant together
	tickTenantsMax       = 256  // tenants with a share of their own; the rest share one more
	tickPrincipalsMax    = 4096 // users with a share of their own; the rest share one more
	tickWaitMax          = 1024 // streams waiting to go first in the next window
	tickWaitPerPrincipal = 2    // of those, the streams of one user or one tenant's anonymous streams
)

// tickPrincipal is one signed-in user of a tenant, or, with user "",
// every anonymous stream of the tenant.
type tickPrincipal struct{ tenant, user string }

// tickBudget is the periodic recheck's join budget on one replica: a
// share per tenant and, inside it, per principal. A stream it puts off
// waits its turn, and the next window grants the waiting streams their
// joins, in the order they were put off, before anyone else's. It shares
// no join answer between streams.
type tickBudget struct {
	mu         sync.Mutex
	start      time.Time
	tenants    tickCounts[string]
	principals tickCounts[tickPrincipal]
	waiting    []*tickWait
}

// tickWait is a stream the budget put off and the joins it asked for.
// granted marks the joins the window set aside for it.
type tickWait struct {
	s       *stream
	need    int
	granted bool
}

// tickCounts is what each key spent in the window, for at most max keys;
// the keys past that spend one shared count.
type tickCounts[K comparable] struct {
	spent map[K]int
	over  int
}

func (c *tickCounts[K]) own(k K, max int) bool {
	_, ok := c.spent[k]
	return ok || len(c.spent) < max
}

func (c *tickCounts[K]) get(k K, max int) int {
	if c.own(k, max) {
		return c.spent[k]
	}
	return c.over
}

func (c *tickCounts[K]) add(k K, n, max int) {
	if !c.own(k, max) {
		c.over += n
		return
	}
	if c.spent == nil {
		c.spent = map[K]int{}
	}
	c.spent[k] += n
}

func principalOf(s *stream) (tickPrincipal, int) {
	if s.user == "" {
		return tickPrincipal{s.tenant, ""}, tickAnonShare
	}
	return tickPrincipal{s.tenant, s.user}, tickPrincipalShare
}

// take spends n joins of s's shares, false when they hold fewer: s then
// waits its turn. A stream the window granted its turn spends the joins
// set aside for it.
func (b *tickBudget) take(now time.Time, s *stream, n int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rollLocked(now)
	if w := b.waitOf(s); w != nil && w.granted {
		// Give the grant back: n no larger than it fits below.
		b.spendLocked(s, -w.need)
		w.granted = false
	}
	if b.fitsLocked(s, n) {
		b.spendLocked(s, n)
		b.leaveLocked(s)
		return true
	}
	b.waitLocked(s, n)
	return false
}

// drop forgets s, a closed stream, and gives back a grant it held.
func (b *tickBudget) drop(s *stream) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if w := b.waitOf(s); w != nil && w.granted {
		b.spendLocked(s, -w.need)
	}
	b.leaveLocked(s)
}

// rollLocked starts a new window when the last one is over: the waiting
// streams are granted their joins first, in order, while the shares hold
// them; a grant the last window made and its stream never spent lapses.
func (b *tickBudget) rollLocked(now time.Time) {
	if now.Sub(b.start) < tickWindow && !now.Before(b.start) {
		return
	}
	b.start = now
	b.tenants, b.principals = tickCounts[string]{}, tickCounts[tickPrincipal]{}
	b.waiting = slices.DeleteFunc(b.waiting, func(w *tickWait) bool { return w.granted })
	for _, w := range b.waiting {
		if w.granted = b.fitsLocked(w.s, w.need); w.granted {
			b.spendLocked(w.s, w.need)
		}
	}
}

func (b *tickBudget) fitsLocked(s *stream, n int) bool {
	p, share := principalOf(s)
	return b.tenants.get(s.tenant, tickTenantsMax)+n <= tickBudgetMax &&
		b.principals.get(p, tickPrincipalsMax)+n <= share
}

func (b *tickBudget) spendLocked(s *stream, n int) {
	p, _ := principalOf(s)
	b.tenants.add(s.tenant, n, tickTenantsMax)
	b.principals.add(p, n, tickPrincipalsMax)
}

func (b *tickBudget) waitOf(s *stream) *tickWait {
	for _, w := range b.waiting {
		if w.s == s {
			return w
		}
	}
	return nil
}

// waitLocked puts s in line for n joins, unless the line is full or holds
// as many streams of its principal as one may have waiting; s then asks
// again like any other stream.
func (b *tickBudget) waitLocked(s *stream, n int) {
	if w := b.waitOf(s); w != nil {
		w.need = n
		return
	}
	p, _ := principalOf(s)
	same := 0
	for _, w := range b.waiting {
		if q, _ := principalOf(w.s); q == p {
			same++
		}
	}
	if len(b.waiting) >= tickWaitMax || same >= tickWaitPerPrincipal {
		return
	}
	b.waiting = append(b.waiting, &tickWait{s: s, need: n})
}

func (b *tickBudget) leaveLocked(s *stream) {
	b.waiting = slices.DeleteFunc(b.waiting, func(w *tickWait) bool { return w.s == s })
}
