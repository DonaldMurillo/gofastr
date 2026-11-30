package webhook

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// A write read before the pause holds a revision the pause moves past, so
// it cannot write the subscriber back to active.
func TestReadBeforeThePauseCannotUnpause(t *testing.T) {
	eachScopedStore(t, func(t *testing.T, s ScopedStore) {
		ctx := context.Background()
		m := New(s, Options{Scoped: true, AutoPauseAfter: 1})
		sub, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, Subscriber{URL: "https://example.com/h", Secret: "x"})
		if err != nil {
			t.Fatal(err)
		}
		stale, _ := s.GetSubscriber(ctx, sub.ID)
		if paused, err := s.(FailureCounter).RecordOutcome(ctx, sub.ID, true, 1); err != nil || !paused {
			t.Fatalf("RecordOutcome = %v, %v", paused, err)
		}
		stale.Events = []string{"order.paid"}
		if _, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, *stale); !errors.Is(err, ErrConflict) {
			t.Errorf("a write read before the pause = %v, want ErrConflict", err)
		}
		if got, _ := s.GetSubscriber(ctx, sub.ID); got.Active {
			t.Error("a write read before the pause resumed the subscriber")
		}
	})
}

// A dead delivery and a success racing on a subscriber with AutoPauseAfter
// 1 always leave it paused, as either serial order does: no success lands
// between the run's increment and the pause.
func TestRacingOutcomesStillPause(t *testing.T) {
	eachScopedStore(t, func(t *testing.T, s ScopedStore) {
		ctx := context.Background()
		fc := s.(FailureCounter)
		for i := range 400 {
			id := fmt.Sprintf("race%d", i)
			if err := s.AddSubscriber(ctx, Subscriber{ID: id, URL: "https://example.com/h", Secret: "x", Events: []string{"*"}, Active: true}); err != nil {
				t.Fatal(err)
			}
			var wg sync.WaitGroup
			for _, dead := range []bool{true, false} {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if _, err := fc.RecordOutcome(ctx, id, dead, 1); err != nil {
						t.Error(err)
					}
				}()
			}
			wg.Wait()
			if got, _ := s.GetSubscriber(ctx, id); got.Active {
				t.Fatalf("run %d: a dead delivery at AutoPauseAfter 1 left the subscriber active", i)
			}
		}
	})
}

// failingSettleStore fails every delivery write.
type failingSettleStore struct{ *MemoryStore }

func (failingSettleStore) UpdateDeliveryApplied(context.Context, Delivery) (bool, error) {
	return false, errors.New("disk full")
}

// A dead delivery counts toward the run only when its dead write lands: a
// write fenced as stale, one the store failed, and one for a paused
// subscriber leave the run alone.
func TestOnlyALandedDeadWriteCounts(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	setup := func(t *testing.T, s Store, rowStatus DeliveryStatus, active bool) (*Manager, Subscriber) {
		t.Helper()
		m := New(s, Options{MaxAttempts: 1, AutoPauseAfter: 1, Logger: func(string, ...any) {}})
		sub := Subscriber{ID: "s1", URL: "https://example.com/h", Secret: "x", Events: []string{"*"}, Active: active, Paused: !active}
		if err := s.AddSubscriber(ctx, sub); err != nil {
			t.Fatal(err)
		}
		if err := s.AddDelivery(ctx, Delivery{ID: "d1", SubscriberID: "s1", Event: "order.paid", Payload: []byte(`{}`),
			Status: rowStatus, Attempts: 1, CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
		return m, sub
	}
	runOf := func(t *testing.T, s Store) Subscriber {
		t.Helper()
		got, err := s.GetSubscriber(ctx, "s1")
		if err != nil || got == nil {
			t.Fatalf("GetSubscriber = %v, %v", got, err)
		}
		return *got
	}
	failed := Delivery{ID: "d1", SubscriberID: "s1", Event: "order.paid", Payload: []byte(`{}`), Status: StatusFailed, Attempts: 1}
	exhausted := Delivery{ID: "d1", SubscriberID: "s1", Event: "order.paid", Payload: []byte(`{}`), Status: StatusPending, Attempts: 2}

	t.Run("landed write counts", func(t *testing.T) {
		s := NewMemoryStore()
		m, sub := setup(t, s, StatusPending, true)
		d := failed
		m.settleFailure(ctx, sub, &d)
		if got := runOf(t, s); got.ConsecutiveFailures != 1 || got.Active {
			t.Errorf("after a landed dead write: run %d active %v, want 1 and paused", got.ConsecutiveFailures, got.Active)
		}
	})
	for name, tc := range map[string]struct {
		store     Store
		rowStatus DeliveryStatus
		active    bool
		d         Delivery
	}{
		"settle fenced by a success":    {NewMemoryStore(), StatusSuccess, true, failed},
		"exhausted fenced by a success": {NewMemoryStore(), StatusSuccess, true, exhausted},
		"settle the store failed":       {failingSettleStore{NewMemoryStore()}, StatusPending, true, failed},
		"exhausted the store failed":    {failingSettleStore{NewMemoryStore()}, StatusPending, true, exhausted},
		"exhausted on a paused sub":     {NewMemoryStore(), StatusPending, false, exhausted},
	} {
		t.Run(name, func(t *testing.T) {
			m, sub := setup(t, tc.store, tc.rowStatus, tc.active)
			d := tc.d
			if d.Attempts > m.opts.MaxAttempts {
				m.attempt(ctx, d)
			} else {
				m.settleFailure(ctx, sub, &d)
			}
			if got := runOf(t, tc.store); got.ConsecutiveFailures != 0 || got.Active != tc.active {
				t.Errorf("run %d active %v, want 0 and active %v", got.ConsecutiveFailures, got.Active, tc.active)
			}
		})
	}
}
