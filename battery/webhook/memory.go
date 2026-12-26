package webhook

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/deploy"
)

// MemoryStore is the in-process Store, for single-instance apps and tests.
type MemoryStore struct {
	storeClock
	mu          sync.RWMutex
	subscribers map[string]Subscriber
	deliveries  map[string]Delivery
}

// NewMemoryStore creates an empty store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		subscribers: map[string]Subscriber{},
		deliveries:  map[string]Delivery{},
	}
}

// AddSubscriber stores s, replacing any existing record with the same ID and
// scope; an ID another scope holds is ErrScopeChange. A non-zero Revision
// writes only over the record at that revision, ErrConflict otherwise.
func (m *MemoryStore) AddSubscriber(ctx context.Context, s Subscriber) error {
	_, err := m.addSubscriber(ctx, s)
	return err
}

func (m *MemoryStore) addSubscriber(_ context.Context, s Subscriber) (Subscriber, error) {
	return m.addSubscriberCapped(s, 0)
}

// AddSubscriberCapped stores s atomically under the store's lock, returning
// ErrScopeLimit if adding a new subscriber would exceed limit for s.Scope().
func (m *MemoryStore) AddSubscriberCapped(_ context.Context, s Subscriber, limit int) (Subscriber, error) {
	return m.addSubscriberCapped(s, limit)
}

func (m *MemoryStore) addSubscriberCapped(s Subscriber, limit int) (Subscriber, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.subscribers[s.ID]
	if ok && cur.Scope() != s.Scope() {
		return Subscriber{}, ErrScopeChange
	}
	if s.Revision != 0 && (!ok || cur.Revision != s.Revision) {
		return Subscriber{}, ErrConflict
	}
	if !ok && limit > 0 && m.scopeCountLocked(s.Scope()) >= limit {
		return Subscriber{}, ErrScopeLimit
	}
	s.Revision = cur.Revision + 1
	if ok {
		s.Created, s.CreatedBy = cur.Created, cur.CreatedBy
	}
	stored := s
	stored.Events = slices.Clone(s.Events)
	m.subscribers[s.ID] = stored
	return s, nil
}

func (m *MemoryStore) scopeCountLocked(sc Scope) int {
	n := 0
	for _, existing := range m.subscribers {
		if existing.Scope() == sc {
			n++
		}
	}
	return n
}

// ScopingEnabled implements ScopedStore; MemoryStore always keeps the scope.
func (m *MemoryStore) ScopingEnabled() bool { return true }

// SubscribersAdmitting implements ScopedStore.
func (m *MemoryStore) SubscribersAdmitting(_ context.Context, ev Scope) ([]Subscriber, error) {
	return m.subscribersWhere(func(s Subscriber) bool { return s.Scope().Admits(ev) }), nil
}

// SubscribersIn implements ScopedStore.
func (m *MemoryStore) SubscribersIn(_ context.Context, sc Scope) ([]Subscriber, error) {
	return m.subscribersWhere(func(s Subscriber) bool { return s.Scope() == sc }), nil
}

// GetDelivery implements ScopedStore.
func (m *MemoryStore) GetDelivery(_ context.Context, id string) (*Delivery, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	d, ok := m.deliveries[id]
	if !ok {
		return nil, nil
	}
	d.Payload = cloneBytes(d.Payload)
	d.claimedUntil = time.Time{}
	return &d, nil
}

// GetSubscriber returns (nil, nil) when the ID is unknown.
func (m *MemoryStore) GetSubscriber(_ context.Context, id string) (*Subscriber, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.subscribers[id]
	if !ok {
		return nil, nil
	}
	s.Events = slices.Clone(s.Events)
	dropEndedOverlap(&s, m.now())
	return &s, nil
}

func (m *MemoryStore) ListSubscribers(_ context.Context) ([]Subscriber, error) {
	return m.subscribersWhere(func(Subscriber) bool { return true }), nil
}

func (m *MemoryStore) subscribersWhere(keep func(Subscriber) bool) []Subscriber {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Subscriber, 0, len(m.subscribers))
	now := m.now()
	for _, s := range m.subscribers {
		if !keep(s) {
			continue
		}
		s.Events = slices.Clone(s.Events)
		dropEndedOverlap(&s, now)
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (m *MemoryStore) DeleteSubscriber(_ context.Context, id string) error {
	m.mu.Lock()
	delete(m.subscribers, id)
	m.mu.Unlock()
	return nil
}

func (m *MemoryStore) AddDelivery(_ context.Context, d Delivery) error {
	m.mu.Lock()
	d.Payload = cloneBytes(d.Payload)
	m.deliveries[d.ID] = d
	m.mu.Unlock()
	return nil
}

// UpdateDelivery persists a delivery's post-attempt state, keeping the stored
// attempts and fencing a stale settle.
func (m *MemoryStore) UpdateDelivery(ctx context.Context, d Delivery) error {
	_, err := m.UpdateDeliveryApplied(ctx, d)
	return err
}

// UpdateDeliveryApplied implements FailureCounter.
func (m *MemoryStore) UpdateDeliveryApplied(_ context.Context, d Delivery) (bool, error) {
	m.mu.Lock()
	cur, ok := m.deliveries[d.ID]
	if !ok {
		m.mu.Unlock()
		return false, nil
	}
	if slices.Contains(settleFence(d.Status), cur.Status) || claimFenced(d, cur.NextAttemptAt) {
		m.mu.Unlock()
		return false, nil
	}
	d.Attempts = cur.Attempts
	if d.unclaimedAttempt {
		d.Attempts++
		d.unclaimedAttempt = false
	}
	d.claimedUntil = time.Time{}
	d.Payload = cloneBytes(d.Payload)
	m.deliveries[d.ID] = d
	m.mu.Unlock()
	return true, nil
}

func (m *MemoryStore) ListDeliveries(_ context.Context, subscriberID string, limit int) ([]Delivery, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []Delivery{}
	for _, d := range m.deliveries {
		if subscriberID != "" && d.SubscriberID != subscriberID {
			continue
		}
		d.Payload = cloneBytes(d.Payload)
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// LastDeliveryForEvent returns the most recently created delivery for
// subscriberID with the exact event name, or (nil, nil) if none exists.
func (m *MemoryStore) LastDeliveryForEvent(_ context.Context, subscriberID, event string) (*Delivery, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var latest *Delivery
	for _, d := range m.deliveries {
		if d.SubscriberID != subscriberID || d.Event != event {
			continue
		}
		if latest == nil || d.CreatedAt.After(latest.CreatedAt) {
			cp := d
			cp.Payload = cloneBytes(d.Payload)
			latest = &cp
		}
	}
	return latest, nil
}

// ListDeadDeliveries implements ReplayableStore.
func (m *MemoryStore) ListDeadDeliveries(_ context.Context, limit int) ([]Delivery, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []Delivery{}
	for _, d := range m.deliveries {
		if d.Status == StatusDead {
			d.Payload = cloneBytes(d.Payload)
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ResetDelivery implements ReplayableStore.
func (m *MemoryStore) ResetDelivery(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.deliveries[id]
	if !ok || d.Status != StatusDead {
		return nil
	}
	d.Status = StatusPending
	d.Attempts = 0
	d.LastError = ""
	d.NextAttemptAt = time.Now().UTC()
	d.UpdatedAt = d.NextAttemptAt
	m.deliveries[id] = d
	return nil
}

func (m *MemoryStore) DueDeliveries(_ context.Context, now time.Time, limit int) ([]Delivery, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []Delivery{}
	for _, d := range m.deliveries {
		if d.Status != StatusPending {
			continue
		}
		if !d.NextAttemptAt.IsZero() && d.NextAttemptAt.After(now) {
			continue
		}
		d.Payload = cloneBytes(d.Payload)
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return dueDeliveryLess(out[i], out[j]) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func dueDeliveryLess(a, b Delivery) bool {
	if a.NextAttemptAt.IsZero() != b.NextAttemptAt.IsZero() {
		return a.NextAttemptAt.IsZero()
	}
	if a.NextAttemptAt.Equal(b.NextAttemptAt) {
		return a.ID < b.ID
	}
	return a.NextAttemptAt.Before(b.NextAttemptAt)
}

// ClaimDueDeliveries implements LeasedStore under the store's lock.
func (m *MemoryStore) ClaimDueDeliveries(_ context.Context, now time.Time, limit int, leasePeriod time.Duration) ([]Delivery, error) {
	if leasePeriod < 0 {
		return nil, fmt.Errorf("webhook: MemoryStore.ClaimDueDeliveries: leasePeriod must be >= 0 (got %v)", leasePeriod)
	}
	if leasePeriod == 0 {
		leasePeriod = 30 * time.Second
	}
	if limit <= 0 {
		limit = 32
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	candidates := make([]Delivery, 0)
	for _, d := range m.deliveries {
		if d.Status != StatusPending {
			continue
		}
		if !d.NextAttemptAt.IsZero() && d.NextAttemptAt.After(now) {
			continue
		}
		candidates = append(candidates, d)
	}
	sort.Slice(candidates, func(i, j int) bool { return dueDeliveryLess(candidates[i], candidates[j]) })
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}
	leaseUntil := now.Add(leasePeriod)
	for i := range candidates {
		d := &candidates[i]
		d.Attempts++
		d.NextAttemptAt = leaseUntil
		d.UpdatedAt = leaseUntil
		m.deliveries[d.ID] = *d
		d.Payload = cloneBytes(d.Payload)
		d.claimedUntil = leaseUntil
	}
	return candidates, nil
}

func (m *MemoryStore) releaseClaim(_ context.Context, d Delivery, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.deliveries[d.ID]
	if !ok || !cur.NextAttemptAt.Equal(d.claimedUntil) {
		return nil
	}
	cur.Attempts--
	cur.NextAttemptAt = now
	cur.UpdatedAt = now
	m.deliveries[d.ID] = cur
	return nil
}

// ReapTerminalBefore deletes successful deliveries older than cutoff; dead
// ones are kept for Replay.
func (m *MemoryStore) ReapTerminalBefore(_ context.Context, cutoff time.Time) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return reapMatching(m.deliveries, func(d Delivery) bool {
		return d.Status == StatusSuccess && d.UpdatedAt.Before(cutoff)
	}), nil
}

func reapMatching[K comparable, V any](m map[K]V, match func(V) bool) int64 {
	var n int64
	for k, v := range m {
		if match(v) {
			delete(m, k)
			n++
		}
	}
	return n
}

// CheckDeployShape refuses replicas, which each keep their own subscribers
// and deliveries, and a host that stops the app, which loses pending
// retries.
func (m *MemoryStore) CheckDeployShape(shape deploy.Shape) []deploy.Finding {
	var out []deploy.Finding
	if shape.Replicated() {
		out = append(out, deploy.Finding{
			Refuse:  true,
			Problem: "The in-memory webhook store keeps subscribers and deliveries in one process, so a subscriber added on one replica gets no events another replica sends.",
			Fix:     "Use webhook.NewSQLStore.",
		})
	}
	if shape.ScaleToZero {
		out = append(out, deploy.Finding{
			Refuse:  true,
			Problem: "The in-memory webhook store loses every subscriber and pending retry each time the host stops the idle app.",
			Fix:     "Use webhook.NewSQLStore.",
		})
	}
	return out
}
