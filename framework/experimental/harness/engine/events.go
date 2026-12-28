package engine

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
)

// Bus is one session's in-memory event bus: it numbers events, fans them out to subscribers and keeps a bounded replay window.
type Bus struct {
	session                          ids.SessionID
	nextID                           atomic.Uint64
	parent                           *Bus
	subAgent                         string
	mu                               sync.RWMutex
	subscribers                      map[*subscription]struct{}
	closed                           bool
	closing                          chan struct{}
	closeOnce                        sync.Once
	histMu                           sync.Mutex
	hist                             []control.EventEnvelope
	histBytes, histMax, histMaxBytes int
	evicted                          uint64
	log                              EventLog
}

// EventLog is the read side of the durable session log; session.Store satisfies it.
type EventLog interface {
	EventsSince(ctx context.Context, session ids.SessionID, since uint64, limit int) ([]control.EventEnvelope, error)
}

const (
	defaultHistMax      = 1024
	defaultHistMaxBytes = 8 << 20
	logPage             = 1000
)

type subscription struct {
	ch     chan control.EventEnvelope
	ctx    context.Context
	cancel context.CancelFunc
	all    bool
}

// NewBus returns a new Bus for the given session.
func NewBus(session ids.SessionID) *Bus {
	return &Bus{session: session, subscribers: map[*subscription]struct{}{}, closing: make(chan struct{}), histMax: defaultHistMax, histMaxBytes: defaultHistMaxBytes}
}

// NewSubBus returns a sub-agent's private bus whose events take ids from the root bus and reach the parent's SubscribeAll subscribers.
func NewSubBus(parent *Bus, subAgent string) *Bus {
	b := NewBus(parent.session)
	b.parent, b.subAgent, b.histMax = parent, subAgent, 0
	return b
}

// Session returns the SessionID this bus is bound to.
func (b *Bus) Session() ids.SessionID { return b.session }

// SetLog sets the durable log SubscribeSince and Backlog read events older than the replay window from.
func (b *Bus) SetLog(l EventLog) { b.mu.Lock(); b.log = l; b.mu.Unlock() }

// Subscribe returns this bus's own events, dropping any a slow reader has no room for; the channel closes with ctx or the bus.
func (b *Bus) Subscribe(ctx context.Context) <-chan control.EventEnvelope {
	return b.addSub(ctx, &subscription{ch: make(chan control.EventEnvelope, 256)}, nil)
}

// SubscribeAll is a lossless Subscribe that also carries every sub-agent bus's events.
func (b *Bus) SubscribeAll(ctx context.Context) <-chan control.EventEnvelope {
	return b.addSub(ctx, &subscription{ch: make(chan control.EventEnvelope, 256), all: true}, nil)
}

func (b *Bus) addSub(ctx context.Context, sub *subscription, snapshot func()) <-chan control.EventEnvelope {
	sub.ctx, sub.cancel = context.WithCancel(ctx)
	b.mu.Lock()
	if snapshot != nil {
		snapshot()
	}
	if b.closed {
		b.mu.Unlock()
		close(sub.ch)
		return sub.ch
	}
	b.subscribers[sub] = struct{}{}
	b.mu.Unlock()
	go func() {
		<-sub.ctx.Done()
		b.mu.Lock()
		delete(b.subscribers, sub)
		close(sub.ch)
		b.mu.Unlock()
	}()
	return sub.ch
}

// SubscribeSince replays every event after id since, with a StreamGap for a range nothing holds, then follows the live stream.
func (b *Bus) SubscribeSince(ctx context.Context, since uint64) <-chan control.EventEnvelope {
	var window []control.EventEnvelope
	var evicted uint64
	live := b.addSub(ctx, &subscription{ch: make(chan control.EventEnvelope, 256)}, func() { window, evicted = b.windowSince(since) })
	out := make(chan control.EventEnvelope, 256)
	go func() {
		defer close(out)
		send := func(env control.EventEnvelope) bool {
			select {
			case out <- env:
				return true
			case <-ctx.Done():
				return false
			}
		}
		if !b.replayHistory(ctx, since, evicted, window, send) {
			return
		}
		for env := range live {
			if env.ID > since && !send(env) {
				return
			}
		}
	}()
	return out
}

// Backlog returns up to limit events after id since, from the log and the replay window, with a StreamGap for a range neither holds; limit 0 means no limit.
func (b *Bus) Backlog(ctx context.Context, since uint64, limit int) []control.EventEnvelope {
	b.mu.Lock()
	window, evicted := b.windowSince(since)
	b.mu.Unlock()
	var out []control.EventEnvelope
	b.replayHistory(ctx, since, evicted, window, func(env control.EventEnvelope) bool {
		if limit > 0 && len(out) >= limit {
			return false
		}
		out = append(out, env)
		return limit <= 0 || len(out) < limit
	})
	return out
}

func (b *Bus) replayHistory(ctx context.Context, since, evicted uint64, window []control.EventEnvelope, emit func(control.EventEnvelope) bool) bool {
	if !b.fromLog(ctx, since, evicted, emit) {
		return false
	}
	for _, env := range window {
		if !emit(env) {
			return false
		}
	}
	return true
}

func (b *Bus) windowSince(since uint64) ([]control.EventEnvelope, uint64) {
	b.histMu.Lock()
	defer b.histMu.Unlock()
	var out []control.EventEnvelope
	for _, env := range b.hist {
		if env.ID > since {
			out = append(out, env)
		}
	}
	return out, b.evicted
}

func (b *Bus) fromLog(ctx context.Context, since, upto uint64, emit func(control.EventEnvelope) bool) bool {
	if since >= upto {
		return true
	}
	b.mu.RLock()
	log := b.log
	b.mu.RUnlock()
	last := since
	for log != nil && last < upto && ctx.Err() == nil {
		page, err := b.readLog(ctx, log, last)
		if err != nil || len(page) == 0 {
			break
		}
		var progressed, ok bool
		if last, progressed, ok = b.emitLogPage(page, last, upto, emit); !ok {
			return false
		}
		if !progressed {
			break
		}
	}
	return ctx.Err() == nil && (last >= upto || emit(b.gap(last+1, upto)))
}

func (b *Bus) emitLogPage(page []control.EventEnvelope, last, upto uint64, emit func(control.EventEnvelope) bool) (uint64, bool, bool) {
	progressed := false
	for _, env := range page {
		if env.ID <= last {
			continue
		}
		if env.ID > upto {
			return upto, progressed, true
		}
		if env.ID > last+1 && !emit(b.gap(last+1, env.ID-1)) {
			return last, progressed, false
		}
		last, progressed = env.ID, true
		if env.SubAgent == "" && !emit(env) {
			return last, progressed, false
		}
	}
	return last, progressed, true
}

func (b *Bus) readLog(ctx context.Context, log EventLog, since uint64) (page []control.EventEnvelope, err error) {
	defer func() {
		if r := recover(); r != nil {
			page, err = nil, fmt.Errorf("engine: session log read panicked: %s", textsafe.Recovered(r))
		}
	}()
	return log.EventsSince(ctx, b.session, since, logPage)
}

func (b *Bus) gap(from, to uint64) control.EventEnvelope {
	env, _ := control.EncodeEvent(0, control.StreamGap{From: from, To: to, Reason: "unavailable"}, b.session, "", time.Now().UTC())
	return env
}

// Publish assigns e the next id, broadcasts it and returns the envelope.
func (b *Bus) Publish(e control.Event, originator ids.ClientID) (control.EventEnvelope, error) {
	env, err := control.EncodeEvent(b.root().nextID.Add(1), e, b.session, originator, time.Now().UTC())
	if err != nil {
		return control.EventEnvelope{}, err
	}
	env.SubAgent = b.subAgent
	b.mu.RLock()
	b.remember(env)
	for s := range b.subscribers {
		b.deliver(s, env)
	}
	b.mu.RUnlock()
	for p := b.parent; p != nil; p = p.parent {
		p.mu.RLock()
		for s := range p.subscribers {
			if s.all {
				p.deliver(s, env)
			}
		}
		p.mu.RUnlock()
	}
	return env, nil
}

func (b *Bus) root() *Bus {
	for b.parent != nil {
		b = b.parent
	}
	return b
}

// NextID returns the id the next Publish will assign.
func (b *Bus) NextID() uint64 { return b.root().nextID.Load() + 1 }

// Close terminates the bus and all subscriptions.
func (b *Bus) Close() {
	b.closeOnce.Do(func() { close(b.closing) })
	b.mu.Lock()
	subs := b.subscribers
	b.closed, b.subscribers = true, nil
	b.mu.Unlock()
	for sub := range subs {
		sub.cancel()
	}
}

func (b *Bus) deliver(s *subscription, env control.EventEnvelope) {
	select {
	case s.ch <- env:
	default:
		if s.all {
			select {
			case s.ch <- env:
			case <-s.ctx.Done():
			case <-b.closing:
			}
		}
	}
}

func (b *Bus) remember(env control.EventEnvelope) {
	if b.histMax <= 0 {
		return
	}
	b.histMu.Lock()
	defer b.histMu.Unlock()
	b.hist = append(b.hist, env)
	b.histBytes += len(env.Payload)
	for len(b.hist) > b.histMax || (b.histBytes > b.histMaxBytes && len(b.hist) > 1) {
		old := b.hist[0]
		b.hist[0], b.hist = control.EventEnvelope{}, b.hist[1:]
		b.histBytes -= len(old.Payload)
		b.evicted = max(b.evicted, old.ID)
	}
}
