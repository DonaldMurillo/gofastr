package webhook

import (
	"context"
	"errors"
	"testing"
	"time"
)

func cappedTestSubscriber(id, url string) Subscriber {
	return Subscriber{ID: id, URL: url, Secret: "s", Events: []string{"*"}, Active: true,
		Owner: "a", Tenant: "t1", Created: time.Now().UTC()}
}

// The cap refuses new subscribers only: one already stored can be saved again
// even when its scope holds more than the limit.
func TestCappedSubscribeUpdatesExistingOverCap(t *testing.T) {
	eachScopedStore(t, func(t *testing.T, s ScopedStore) {
		ctx := context.Background()
		for _, id := range []string{"one", "two"} {
			if err := s.AddSubscriber(ctx, cappedTestSubscriber(id, "https://example.com/v1")); err != nil {
				t.Fatal(err)
			}
		}
		capped := s.(cappedSubscriberAdder)
		if _, err := capped.AddSubscriberCapped(ctx, cappedTestSubscriber("one", "https://example.com/v2"), 1); err != nil {
			t.Fatalf("update over the cap: %v", err)
		}
		if _, err := capped.AddSubscriberCapped(ctx, cappedTestSubscriber("three", "https://example.com/v1"), 2); !errors.Is(err, ErrScopeLimit) {
			t.Fatalf("new subscriber at the cap = %v, want ErrScopeLimit", err)
		}
	})
}

// scopedOnlyStore hides AddSubscriberCapped, as a custom store would.
type scopedOnlyStore struct{ ScopedStore }

func TestSubscribeInCappedFallbackUpdatesAtCap(t *testing.T) {
	ctx := context.Background()
	m := New(scopedOnlyStore{NewMemoryStore()}, Options{AllowPrivateNetworks: true, Scoped: true})
	scope := Scope{Owner: "a", Tenant: "t1"}
	sub, err := m.SubscribeInCapped(ctx, scope, cappedTestSubscriber("one", "https://example.com/v1"), 1)
	if err != nil {
		t.Fatal(err)
	}
	sub.URL = "https://example.com/v2"
	if _, err := m.SubscribeInCapped(ctx, scope, sub, 1); err != nil {
		t.Fatalf("update at the cap: %v", err)
	}
	if _, err := m.SubscribeInCapped(ctx, scope, cappedTestSubscriber("two", "https://example.com/v1"), 1); !errors.Is(err, ErrScopeLimit) {
		t.Fatalf("new subscriber at the cap = %v, want ErrScopeLimit", err)
	}
}
