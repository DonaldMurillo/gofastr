package localfirst

import (
	"context"
	"errors"
	"sync"
	"time"
)

const (
	gateGrace = 2 * time.Second // for requests to end by themselves
	gateLimit = 5 * time.Second // and then for those that were cancelled
)

var errBusy = errors.New("localfirst: a request of the person who leaves would not end")

// gate counts the requests this copy answers, so that none of one person's is
// still writing when the rows become another's.
type gate struct {
	mu      sync.Mutex
	visits  map[*visit]bool
	reopens chan struct{} // nil while open
}

type visit struct {
	cancel context.CancelFunc
	done   chan struct{}
}

type visitKey struct{}

// visiting reports whether ctx is of a request that is still being answered.
func visiting(ctx context.Context) bool {
	v, ok := ctx.Value(visitKey{}).(*visit)
	if !ok {
		return false
	}
	select {
	case <-v.done:
		return false
	default:
		return true
	}
}

// enter waits until the gate is open. leave may be called twice.
func (g *gate) enter(ctx context.Context) (_ context.Context, leave func(), err error) {
	for {
		g.mu.Lock()
		wait := g.reopens
		if wait == nil {
			break
		}
		g.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return ctx, nil, ctx.Err()
		}
	}
	defer g.mu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	v := &visit{cancel: cancel, done: make(chan struct{})}
	if g.visits == nil {
		g.visits = map[*visit]bool{}
	}
	g.visits[v] = true //gofastr:allow(growmap) one for each request being answered, deleted when it ends
	leave = sync.OnceFunc(func() {
		g.mu.Lock()
		delete(g.visits, v)
		g.mu.Unlock()
		cancel()
		close(v.done)
	})
	return context.WithValue(ctx, visitKey{}, v), leave, nil
}

// shut holds new requests until reopen and waits for the others to end, but
// for the one ctx is of, whose handler is what waits here.
func (g *gate) shut(ctx context.Context, grace, limit time.Duration) (reopen func(), err error) {
	own, _ := ctx.Value(visitKey{}).(*visit)
	g.mu.Lock()
	reopens := make(chan struct{})
	g.reopens = reopens
	var others []*visit
	for v := range g.visits {
		if v != own {
			others = append(others, v)
		}
	}
	g.mu.Unlock()
	reopen = func() {
		g.mu.Lock()
		g.reopens = nil
		g.mu.Unlock()
		close(reopens)
	}
	if ended(ctx, others, grace) {
		return reopen, nil
	}
	for _, v := range others {
		v.cancel()
	}
	if ended(ctx, others, limit) {
		return reopen, nil
	}
	reopen()
	return nil, errors.Join(errBusy, ctx.Err())
}

func ended(ctx context.Context, visits []*visit, within time.Duration) bool {
	timer := time.NewTimer(within)
	defer timer.Stop()
	for _, v := range visits {
		select {
		case <-v.done:
		case <-timer.C:
			return false
		case <-ctx.Done():
			return false
		}
	}
	return true
}

// endOwn cancels the request ctx is of. A context the app made from that one
// may hear of it a moment later.
func endOwn(ctx context.Context) {
	v, ok := ctx.Value(visitKey{}).(*visit)
	if !ok {
		return
	}
	v.cancel()
	select {
	case <-ctx.Done():
	case <-time.After(settleDelay):
	}
}
