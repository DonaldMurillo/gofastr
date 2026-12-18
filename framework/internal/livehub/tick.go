package livehub

import (
	"slices"
	"sync"
	"time"
)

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

type tickPrincipal struct{ tenant, user string }

type tickBudget struct {
	mu         sync.Mutex
	start      time.Time
	tenants    tickCounts[string]
	principals tickCounts[tickPrincipal]
	waiting    []*tickWait
}

type tickWait struct {
	s       *stream
	need    int
	granted bool
}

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

func (b *tickBudget) take(now time.Time, s *stream, n int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rollLocked(now)
	if w := b.waitOf(s); w != nil && w.granted {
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

func (b *tickBudget) drop(s *stream) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if w := b.waitOf(s); w != nil && w.granted {
		b.spendLocked(s, -w.need)
	}
	b.leaveLocked(s)
}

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
