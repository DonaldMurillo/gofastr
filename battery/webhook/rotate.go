package webhook

import (
	"context"
	"errors"
	"sync/atomic"
	"time"
)

// MaxRotationOverlap caps how long a rotated-out secret keeps signing.
const MaxRotationOverlap = 30 * 24 * time.Hour

// RotateSecret replaces subscriber id's secret with next. For overlap after
// now, deliveries keep signing the format's Header with the old secret and
// sign its NextHeader with next, so the receiver can switch when it is
// ready (VerifyRequest accepts either). A zero overlap, or a format with no
// NextHeader, switches at once. A second rotation inside an overlap drops
// the oldest secret.
func (m *Manager) RotateSecret(ctx context.Context, id, next string, overlap time.Duration) (Subscriber, error) {
	return RetryOnConflict(func() (Subscriber, error) {
		sub, err := m.store.GetSubscriber(ctx, id)
		if err != nil {
			return Subscriber{}, err
		}
		if sub == nil {
			return Subscriber{}, ErrNotFound
		}
		return m.rotate(ctx, *sub, next, overlap)
	})
}

// RotateSecretIn is RotateSecret for a subscriber of scope s; any other id
// is ErrNotFound.
func (m *Manager) RotateSecretIn(ctx context.Context, s Scope, id, next string, overlap time.Duration) (Subscriber, error) {
	return RetryOnConflict(func() (Subscriber, error) {
		sub, err := m.SubscriberIn(ctx, s, id)
		if err != nil {
			return Subscriber{}, err
		}
		return m.rotate(ctx, sub, next, overlap)
	})
}

func (m *Manager) rotate(ctx context.Context, sub Subscriber, next string, overlap time.Duration) (Subscriber, error) {
	if overlap < 0 || overlap > MaxRotationOverlap {
		return Subscriber{}, refusal{errors.New("webhook: rotation overlap must be between zero and MaxRotationOverlap")}
	}
	if next == sub.Secret {
		return Subscriber{}, refusal{errors.New("webhook: the new secret equals the current one")}
	}
	sub.PreviousSecret, sub.PreviousSecretUntil = "", time.Time{}
	if overlap > 0 && m.sig.NextHeader != "" {
		sub.PreviousSecret, sub.PreviousSecretUntil = sub.Secret, m.nowFn().Add(overlap)
	}
	sub.Secret = next
	return m.Subscribe(ctx, sub)
}

// signingSecrets returns the secret the format's Header is signed with and,
// while a rotation overlaps, the one NextHeader is signed with.
func (m *Manager) signingSecrets(sub Subscriber, now time.Time) (primary, next string) {
	if sub.PreviousSecret == "" || m.sig.NextHeader == "" || !now.Before(sub.PreviousSecretUntil) {
		return sub.Secret, ""
	}
	return sub.PreviousSecret, sub.Secret
}

// storeClock is the clock a store judges a rotation's overlap by when it
// reads a subscriber back; New points it at the Manager's, the clock
// signing reads, and it is the wall clock until then.
type storeClock struct {
	fn atomic.Pointer[func() time.Time]
}

func (c *storeClock) now() time.Time {
	if fn := c.fn.Load(); fn != nil {
		return (*fn)()
	}
	return time.Now()
}

func (c *storeClock) useClock(fn func() time.Time) { c.fn.Store(&fn) }

type clockedStore interface{ useClock(func() time.Time) }

// dropEndedOverlap clears sub's previous secret once its overlap has ended
// at now.
func dropEndedOverlap(sub *Subscriber, now time.Time) {
	if sub.PreviousSecret != "" && !now.Before(sub.PreviousSecretUntil) {
		sub.PreviousSecret, sub.PreviousSecretUntil = "", time.Time{}
	}
}
