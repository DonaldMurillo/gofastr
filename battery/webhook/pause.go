package webhook

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

// FailureCounter is the Store upgrade Options.AutoPauseAfter needs.
type FailureCounter interface {
	// RecordOutcome resets subscriber id's run of dead deliveries on a
	// success, or extends it on a dead one and, once the run reaches pauseAt,
	// pauses an active subscriber. It reports true only to the call that
	// paused it, so the pause is announced once across replicas.
	RecordOutcome(ctx context.Context, id string, dead bool, pauseAt int) (paused bool, err error)
}

func (m *Manager) recordOutcome(ctx context.Context, sub Subscriber, dead bool) {
	if m.opts.AutoPauseAfter <= 0 {
		return
	}
	fc, ok := m.store.(FailureCounter)
	if !ok {
		return
	}
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
	defer cancel()
	paused, err := fc.RecordOutcome(recordCtx, sub.ID, dead, m.opts.AutoPauseAfter)
	if err != nil {
		m.logf("webhook: subscriber %s: record delivery outcome failed: %v", sub.ID, err)
		return
	}
	if !paused {
		return
	}
	m.logf("webhook: subscriber %s paused after %d dead deliveries in a row", sub.ID, m.opts.AutoPauseAfter)
	if m.opts.OnAutoPause == nil {
		return
	}
	defer func() {
		if v := recover(); v != nil {
			m.logf("webhook: OnAutoPause panicked: %s", textsafe.Recovered(v))
		}
	}()
	if fresh, err := m.store.GetSubscriber(ctx, sub.ID); err == nil && fresh != nil {
		sub = *fresh
	}
	m.opts.OnAutoPause(ctx, sub)
}

// authorized asks Options.AuthorizeScoped about an owner or tenant
// subscriber; a global one, or no hook, is always authorized.
func (m *Manager) authorized(ctx context.Context, sub Subscriber, event string) (ok bool) {
	if m.opts.AuthorizeScoped == nil || sub.Scope().IsGlobal() {
		return true
	}
	defer func() {
		if v := recover(); v != nil {
			m.logf("webhook: AuthorizeScoped panicked (subscriber %s refused): %s", sub.ID, textsafe.Recovered(v))
			ok = false
		}
	}()
	return m.opts.AuthorizeScoped(ctx, sub, event)
}

// RecordOutcome implements FailureCounter under the store's lock.
func (m *MemoryStore) RecordOutcome(_ context.Context, id string, dead bool, pauseAt int) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.subscribers[id]
	if !ok {
		return false, nil
	}
	if !dead {
		if s.ConsecutiveFailures != 0 {
			s.ConsecutiveFailures = 0
			s.Revision++
			m.subscribers[id] = s
		}
		return false, nil
	}
	s.ConsecutiveFailures++
	s.Revision++
	paused := pauseAt > 0 && s.Active && s.ConsecutiveFailures >= pauseAt
	if paused {
		s.Active, s.Paused = false, true
	}
	m.subscribers[id] = s
	return paused, nil
}
