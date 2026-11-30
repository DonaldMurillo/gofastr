package webhook

import (
	"context"
	"time"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

// FailureCounter is the Store upgrade Options.AutoPauseAfter needs.
type FailureCounter interface {
	// RecordOutcome resets subscriber id's run of dead deliveries on a
	// success, or extends an active subscriber's run on a dead one and,
	// once the run reaches pauseAt, pauses it in the same write. It reports
	// true only to the call that paused it, so the pause is announced once
	// across replicas.
	RecordOutcome(ctx context.Context, id string, dead bool, pauseAt int) (paused bool, err error)
	// UpdateDeliveryApplied is UpdateDelivery that also reports whether the
	// write landed, false when it was fenced as a stale settle, so a
	// delivery counts toward the run only once. With AutoPauseAfter set the
	// Manager writes delivery state through it in place of UpdateDelivery.
	UpdateDeliveryApplied(ctx context.Context, d Delivery) (applied bool, err error)
}

// recordOutcome counts a dead delivery toward sub's run, or resets the run
// on a success; a test send does neither.
func (m *Manager) recordOutcome(ctx context.Context, sub Subscriber, event string, dead bool) {
	if m.opts.AutoPauseAfter <= 0 || event == TestEvent {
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

const defaultAuthorizeTimeout = 5 * time.Second

// AuthorizesScoped reports whether the Manager was built with
// Options.AuthorizeScoped.
func (m *Manager) AuthorizesScoped() bool { return m.opts.AuthorizeScoped != nil }

// asksAuthorization reports whether sub is one AuthorizeScoped is asked
// about: an owner or tenant subscriber, with the hook set.
func (m *Manager) asksAuthorization(sub Subscriber) bool {
	return m.opts.AuthorizeScoped != nil && !sub.Scope().IsGlobal()
}

// authorized asks Options.AuthorizeScoped about an owner or tenant
// subscriber at publish, under the authorize deadline.
func (m *Manager) authorized(ctx context.Context, sub Subscriber, event string) bool {
	return m.authorizedWithin(ctx, sub, event, m.authorizeTimeout)
}

// authorizeBudget is how long the hook may take before a send of claimed
// delivery d: the authorize deadline, cut so the claim still leaves the
// send its full budget. Zero or less means the claim cannot fit the hook.
func (m *Manager) authorizeBudget(d Delivery) time.Duration {
	if d.claimedUntil.IsZero() {
		return m.authorizeTimeout
	}
	return min(m.authorizeTimeout, d.claimedUntil.Sub(m.nowFn())-m.authorizedSendBudget())
}

// authorizedWithin is authorized with its own deadline; a global
// subscriber, or no hook, is always authorized, and a timeout or a panic
// is a refusal.
func (m *Manager) authorizedWithin(ctx context.Context, sub Subscriber, event string, timeout time.Duration) bool {
	ok, answered := m.askAuthorize(ctx, sub, event, timeout)
	if !answered {
		m.logf("webhook: AuthorizeScoped did not answer within %s (subscriber %s refused)", timeout, sub.ID)
	}
	return ok
}

// askAuthorize is authorizedWithin that also reports whether the hook
// answered before its deadline or ctx ended.
func (m *Manager) askAuthorize(ctx context.Context, sub Subscriber, event string, timeout time.Duration) (ok, answered bool) {
	if !m.asksAuthorization(sub) {
		return true, true
	}
	actx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	answer := make(chan bool, 1)
	go func() {
		ok := false
		defer func() {
			if v := recover(); v != nil {
				m.logf("webhook: AuthorizeScoped panicked (subscriber %s refused): %s", sub.ID, textsafe.Recovered(v))
			}
			answer <- ok
		}()
		ok = m.opts.AuthorizeScoped(actx, sub, event)
	}()
	if m.beforeAuthorizeWait != nil {
		m.beforeAuthorizeWait()
	}
	select {
	case ok := <-answer:
		if actx.Err() != nil {
			return false, false
		}
		return ok, true
	case <-actx.Done():
		return false, false
	}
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
	if !s.Active {
		return false, nil
	}
	s.ConsecutiveFailures++
	s.Revision++
	paused := pauseAt > 0 && s.ConsecutiveFailures >= pauseAt
	if paused {
		s.Active, s.Paused = false, true
	}
	m.subscribers[id] = s
	return paused, nil
}
