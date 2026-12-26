package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

// Scope names who a subscriber belongs to, or whose record an event is about.
// The zero Scope is global: an app-owned subscriber, or an event about no one.
type Scope struct {
	Owner  string
	Tenant string
}

// IsGlobal reports whether s names neither an owner nor a tenant.
func (s Scope) IsGlobal() bool { return s.Owner == "" && s.Tenant == "" }

// Scope returns the scope the subscriber belongs to.
func (s Subscriber) Scope() Scope { return Scope{Owner: s.Owner, Tenant: s.Tenant} }

// Admits reports whether a subscriber in scope sub may receive an event about
// scope ev. A global subscriber takes every event; a tenant subscriber only
// events in its tenant; an owner subscriber only events about its owner in
// exactly its own tenant, none when it has none. An event about no one
// reaches only global subscribers.
func (sub Scope) Admits(ev Scope) bool {
	switch {
	case sub.IsGlobal():
		return true
	case sub.Owner == "":
		return ev.Tenant == sub.Tenant
	default:
		return ev.Owner == sub.Owner && ev.Tenant == sub.Tenant
	}
}

// OwnerScope is the scope of one user's subscribers, in tenant when the app
// is multi-tenant; it refuses an empty owner.
func OwnerScope(owner, tenant string) (Scope, error) {
	if owner == "" {
		return Scope{}, ErrGlobalScope
	}
	s := Scope{Owner: owner, Tenant: tenant}
	return s, s.validate()
}

// TenantScope is the scope of a tenant's subscribers, which receive every
// owner's records in the tenant; it refuses an empty tenant.
func TenantScope(tenant string) (Scope, error) {
	if tenant == "" {
		return Scope{}, ErrGlobalScope
	}
	s := Scope{Tenant: tenant}
	return s, s.validate()
}

func (s Scope) validate() error {
	if !textsafe.Storable(s.Owner) || !textsafe.Storable(s.Tenant) {
		return errors.New("webhook: scope Owner and Tenant must be valid UTF-8 without NUL")
	}
	return nil
}

// ErrNotFound is returned by the scoped Manager methods for an id that does
// not exist or belongs to another scope; the two are not told apart.
var ErrNotFound = errors.New("webhook: not found")

// ErrScopeChange is returned by a store asked to store a subscriber under an
// id another scope already holds.
var ErrScopeChange = errors.New("webhook: subscriber id belongs to another scope")

var errScopingOff = errors.New("webhook: owner and tenant subscribers need Options.Scoped")

// ErrGlobalScope is returned by the scoped Manager methods, OwnerScope and
// TenantScope for a scope with neither an owner nor a tenant: the global
// scope is the app's own, never a caller's.
var ErrGlobalScope = errors.New("webhook: a scoped method needs an owner or a tenant")

// ScopedStore is the Store upgrade Options.Scoped needs: it keeps a
// subscriber's Owner and Tenant, refuses to move a subscriber to another
// scope, and answers the scoped queries in the store.
type ScopedStore interface {
	Store
	// ScopingEnabled reports whether the store keeps Owner and Tenant.
	ScopingEnabled() bool
	// SubscribersAdmitting returns every subscriber whose scope admits an
	// event about ev, active or not, ordered by id.
	SubscribersAdmitting(ctx context.Context, ev Scope) ([]Subscriber, error)
	// SubscribersIn returns the subscribers whose scope equals s, ordered by id.
	SubscribersIn(ctx context.Context, s Scope) ([]Subscriber, error)
	// GetDelivery returns (nil, nil) for an unknown id.
	GetDelivery(ctx context.Context, id string) (*Delivery, error)
}

// Scoped reports whether the Manager was built with Options.Scoped.
func (m *Manager) Scoped() bool { return m.opts.Scoped }

// scopedStore is the gate every scoped method passes: scoping on, and a
// caller scope that names an owner or a tenant.
func (m *Manager) scopedStore(s Scope) (ScopedStore, error) {
	if !m.opts.Scoped {
		return nil, errScopingOff
	}
	if s.IsGlobal() {
		return nil, ErrGlobalScope
	}
	return m.store.(ScopedStore), nil
}

// subscribersAdmitting is the publish-time candidate list: the store's query
// when it can answer one, every subscriber filtered by Admits otherwise.
func (m *Manager) subscribersAdmitting(ctx context.Context, ev Scope) ([]Subscriber, error) {
	if ss, ok := m.store.(ScopedStore); ok && m.opts.Scoped {
		return ss.SubscribersAdmitting(ctx, ev)
	}
	all, err := m.store.ListSubscribers(ctx)
	if err != nil {
		return nil, err
	}
	out := all[:0]
	for _, s := range all {
		if s.Scope().Admits(ev) {
			out = append(out, s)
		}
	}
	return out, nil
}

// ErrScopeLimit is returned by SubscribeInCapped when the scope already holds
// its maximum allowed number of subscribers.
var ErrScopeLimit = errors.New("webhook: subscriber limit reached for scope")

type cappedSubscriberAdder interface {
	AddSubscriberCapped(ctx context.Context, sub Subscriber, limit int) (Subscriber, error)
}

type eventDeliveryLookup interface {
	LastDeliveryForEvent(ctx context.Context, subscriberID, event string) (*Delivery, error)
}

// SubscribeIn is Subscribe for a subscriber of scope s: it stamps s on the
// subscriber and answers ErrNotFound when its id is held by another scope.
func (m *Manager) SubscribeIn(ctx context.Context, s Scope, sub Subscriber) (Subscriber, error) {
	if _, err := m.scopedStore(s); err != nil {
		return Subscriber{}, err
	}
	if err := s.validate(); err != nil {
		return Subscriber{}, err
	}
	sub.Owner, sub.Tenant = s.Owner, s.Tenant
	out, err := m.Subscribe(ctx, sub)
	if errors.Is(err, ErrScopeChange) {
		return Subscriber{}, ErrNotFound
	}
	return out, err
}

// SubscribeInCapped registers a subscriber in scope s only when the scope
// holds fewer than limit subscribers (for limit > 0), validating the
// subscriber before enforcing the cap and executing the check atomically when
// the store supports it.
func (m *Manager) SubscribeInCapped(ctx context.Context, s Scope, sub Subscriber, limit int) (Subscriber, error) {
	ss, err := m.scopedStore(s)
	if err != nil {
		return Subscriber{}, err
	}
	if err := s.validate(); err != nil {
		return Subscriber{}, err
	}
	sub.Owner, sub.Tenant = s.Owner, s.Tenant
	prepared, err := m.prepareSubscriber(sub)
	if err != nil {
		return Subscriber{}, err
	}
	if capped, ok := m.store.(cappedSubscriberAdder); ok {
		out, err := capped.AddSubscriberCapped(ctx, prepared, limit)
		if errors.Is(err, ErrScopeChange) {
			return Subscriber{}, ErrNotFound
		}
		return out, err
	}
	if limit > 0 {
		have, err := ss.SubscribersIn(ctx, s)
		if err != nil {
			return Subscriber{}, err
		}
		update := slices.ContainsFunc(have, func(h Subscriber) bool { return h.ID == prepared.ID })
		if !update && len(have) >= limit {
			return Subscriber{}, ErrScopeLimit
		}
	}
	out, err := m.addSubscriber(ctx, prepared)
	if errors.Is(err, ErrScopeChange) {
		return Subscriber{}, ErrNotFound
	}
	return out, err
}

// SubscribersIn lists the subscribers of scope s.
func (m *Manager) SubscribersIn(ctx context.Context, s Scope) ([]Subscriber, error) {
	ss, err := m.scopedStore(s)
	if err != nil {
		return nil, err
	}
	return ss.SubscribersIn(ctx, s)
}

// SubscriberIn returns subscriber id when it belongs to scope s, ErrNotFound
// otherwise.
func (m *Manager) SubscriberIn(ctx context.Context, s Scope, id string) (Subscriber, error) {
	if _, err := m.scopedStore(s); err != nil {
		return Subscriber{}, err
	}
	if !textsafe.Storable(id) {
		return Subscriber{}, ErrNotFound
	}
	sub, err := m.store.GetSubscriber(ctx, id)
	if err != nil {
		return Subscriber{}, err
	}
	if sub == nil || sub.Scope() != s {
		return Subscriber{}, ErrNotFound
	}
	return *sub, nil
}

// UnsubscribeIn removes subscriber id when it belongs to scope s, ErrNotFound
// otherwise.
func (m *Manager) UnsubscribeIn(ctx context.Context, s Scope, id string) error {
	if _, err := m.SubscriberIn(ctx, s, id); err != nil {
		return err
	}
	return m.store.DeleteSubscriber(ctx, id)
}

// DeliveriesIn lists up to limit deliveries of subscriber id, newest first,
// when it belongs to scope s.
func (m *Manager) DeliveriesIn(ctx context.Context, s Scope, id string, limit int) ([]Delivery, error) {
	if _, err := m.SubscriberIn(ctx, s, id); err != nil {
		return nil, err
	}
	return m.store.ListDeliveries(ctx, id, limit)
}

// DeliveryIn returns delivery id when its subscriber belongs to scope s,
// ErrNotFound otherwise.
func (m *Manager) DeliveryIn(ctx context.Context, s Scope, id string) (Delivery, error) {
	ss, err := m.scopedStore(s)
	if err != nil {
		return Delivery{}, err
	}
	if !textsafe.Storable(id) {
		return Delivery{}, ErrNotFound
	}
	d, err := ss.GetDelivery(ctx, id)
	if err != nil {
		return Delivery{}, err
	}
	if d == nil {
		return Delivery{}, ErrNotFound
	}
	if _, err := m.SubscriberIn(ctx, s, d.SubscriberID); err != nil {
		return Delivery{}, err
	}
	return *d, nil
}

// ReplayIn re-queues dead delivery id when its subscriber belongs to scope s.
func (m *Manager) ReplayIn(ctx context.Context, s Scope, id string) error {
	if _, err := m.DeliveryIn(ctx, s, id); err != nil {
		return err
	}
	return m.Replay(ctx, id)
}

// TestEvent is the event name TestIn queues.
const TestEvent = "webhook.test"

// TestCooldown is how soon after one TestIn the same subscriber may be
// tested again.
const TestCooldown = 10 * time.Second

// ErrTooSoon is returned by TestIn inside TestCooldown of the subscriber's
// last test.
var ErrTooSoon = errors.New("webhook: test sent too recently")

// ErrPaused is returned by TestIn for a paused subscriber, which would
// dead-letter the test unsent.
var ErrPaused = errors.New("webhook: subscriber is paused")

// TestIn queues one TestEvent delivery to subscriber id, whatever its event
// patterns, when it belongs to scope s and was not tested in the last
// TestCooldown.
func (m *Manager) TestIn(ctx context.Context, s Scope, id string) (Delivery, error) {
	sub, err := m.SubscriberIn(ctx, s, id)
	if err != nil {
		return Delivery{}, err
	}
	if !sub.Active {
		return Delivery{}, ErrPaused
	}
	now := m.nowFn()
	if err := m.checkTestCooldown(ctx, id, now); err != nil {
		return Delivery{}, err
	}
	payload, err := json.Marshal(map[string]any{"type": TestEvent, "subscriberId": sub.ID, "sentAt": now.UTC()})
	if err != nil {
		return Delivery{}, err
	}
	d := Delivery{
		ID: newID(), SubscriberID: sub.ID, Event: TestEvent, Payload: payload,
		Status: StatusPending, NextAttemptAt: now, CreatedAt: now, UpdatedAt: now, Owner: s.Owner,
	}
	if err := m.store.AddDelivery(ctx, d); err != nil {
		return Delivery{}, err
	}
	return d, nil
}

func (m *Manager) checkTestCooldown(ctx context.Context, id string, now time.Time) error {
	if lookup, ok := m.store.(eventDeliveryLookup); ok {
		last, err := lookup.LastDeliveryForEvent(ctx, id, TestEvent)
		if err != nil {
			return err
		}
		if last != nil && now.Sub(last.CreatedAt) < TestCooldown {
			return ErrTooSoon
		}
		return nil
	}
	all, err := m.store.ListDeliveries(ctx, id, 0)
	if err != nil {
		return err
	}
	for _, d := range all {
		if d.Event == TestEvent && now.Sub(d.CreatedAt) < TestCooldown {
			return ErrTooSoon
		}
	}
	return nil
}

func checkScopedStore(s Store) {
	ss, ok := s.(ScopedStore)
	if !ok || !ss.ScopingEnabled() {
		panic(fmt.Sprintf("webhook: Options.Scoped needs a store that keeps owner and tenant (MemoryStore, or SQLStore with WithSQLScoping); got %T", s))
	}
}
