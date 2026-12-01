package webhook

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Every store extends an active subscriber's run on a dead delivery, zeroes
// it on a success, reports the pause to exactly one call, and leaves a
// paused subscriber's run where it stopped, through a dead delivery or a
// success.
func TestRecordOutcomeOnEveryStore(t *testing.T) {
	eachScopedStore(t, func(t *testing.T, s ScopedStore) {
		fc, ok := s.(FailureCounter)
		if !ok {
			t.Fatalf("%T is not a FailureCounter", s)
		}
		ctx := context.Background()
		if err := s.AddSubscriber(ctx, Subscriber{ID: "f1", URL: "https://example.com/h", Secret: "x", Events: []string{"*"}, Active: true}); err != nil {
			t.Fatal(err)
		}
		read := func() Subscriber {
			got, err := s.GetSubscriber(ctx, "f1")
			if err != nil || got == nil {
				t.Fatalf("GetSubscriber = %v, %v", got, err)
			}
			return *got
		}
		step := func(dead, wantPaused bool, wantRun int) {
			t.Helper()
			paused, err := fc.RecordOutcome(ctx, "f1", dead, 3)
			if err != nil || paused != wantPaused {
				t.Fatalf("RecordOutcome(dead=%v) = %v, %v; want paused %v", dead, paused, err, wantPaused)
			}
			if got := read().ConsecutiveFailures; got != wantRun {
				t.Fatalf("run = %d, want %d", got, wantRun)
			}
		}
		step(true, false, 1)
		step(true, false, 2)
		step(false, false, 0)
		step(true, false, 1)
		step(true, false, 2)
		step(true, true, 3)
		if got := read(); got.Active || !got.Paused {
			t.Errorf("subscriber after the pause = active %v paused %v", got.Active, got.Paused)
		}
		step(true, false, 3)
		step(false, false, 3)
		if paused, _ := fc.RecordOutcome(ctx, "missing", true, 3); paused {
			t.Error("an unknown id reported a pause")
		}
	})
}

// A subscriber whose deliveries keep dying is paused after AutoPauseAfter
// in a row, OnAutoPause runs once, and its later deliveries are not sent.
func TestAutoPauseAfterDeadDeliveries(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	var mu sync.Mutex
	var announced []Subscriber
	m := New(NewMemoryStore(), Options{
		AllowPrivateNetworks: true, MaxAttempts: 1, AutoPauseAfter: 2,
		OnAutoPause: func(_ context.Context, s Subscriber) {
			mu.Lock()
			announced = append(announced, s)
			mu.Unlock()
		},
		Logger: func(string, ...any) {},
	})
	ctx := context.Background()
	sub, err := m.Subscribe(ctx, Subscriber{URL: srv.URL, Secret: "x"})
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, err := m.Publish(ctx, "order.paid", []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
		m.tick(ctx)
	}
	got, _ := m.store.GetSubscriber(ctx, sub.ID)
	if got.Active || got.ConsecutiveFailures != 2 {
		t.Errorf("subscriber = active %v run %d; want paused after 2", got.Active, got.ConsecutiveFailures)
	}
	if hits.Load() != 2 {
		t.Errorf("receiver hit %d times, want 2: a paused subscriber was still sent to", hits.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(announced) != 1 || announced[0].ID != sub.ID || announced[0].Active {
		t.Errorf("OnAutoPause calls = %+v, want one with the paused subscriber", announced)
	}
}

// A success between failures restarts the run.
func TestAutoPauseRunResetsOnSuccess(t *testing.T) {
	var fail atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if fail.Load() {
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	t.Cleanup(srv.Close)
	m := New(NewMemoryStore(), Options{AllowPrivateNetworks: true, MaxAttempts: 1, AutoPauseAfter: 2, Logger: func(string, ...any) {}})
	ctx := context.Background()
	sub, err := m.Subscribe(ctx, Subscriber{URL: srv.URL, Secret: "x"})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []bool{true, false, true} {
		fail.Store(f)
		_, _ = m.Publish(ctx, "order.paid", []byte(`{}`))
		m.tick(ctx)
	}
	if got, _ := m.store.GetSubscriber(ctx, sub.ID); !got.Active || got.ConsecutiveFailures != 1 {
		t.Errorf("subscriber = active %v run %d; want active with a run of 1", got.Active, got.ConsecutiveFailures)
	}
}

// AuthorizeScoped skips a refused scoped subscriber at publish, dead-letters
// an already queued delivery unsent once refused, treats a panic as a
// refusal, and never asks about a global subscriber.
func TestAuthorizeScoped(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	t.Cleanup(srv.Close)
	var allowed atomic.Bool
	allowed.Store(true)
	var askedGlobal atomic.Bool
	m := New(NewMemoryStore(), Options{
		AllowPrivateNetworks: true, Scoped: true, Logger: func(string, ...any) {},
		AuthorizeScoped: func(_ context.Context, s Subscriber, _ string) bool {
			if s.Scope().IsGlobal() {
				askedGlobal.Store(true)
			}
			if s.Owner == "panics" {
				panic("boom")
			}
			return allowed.Load()
		},
	})
	loopbackScoped(m)
	ctx := context.Background()
	global, _ := m.Subscribe(ctx, Subscriber{URL: srv.URL, Secret: "x"})
	user := storeScoped(t, m, Scope{Owner: "alice"}, Subscriber{URL: srv.URL, Secret: "x"})
	storeScoped(t, m, Scope{Owner: "panics"}, Subscriber{URL: srv.URL, Secret: "x"})
	if n, _ := m.PublishScoped(ctx, Scope{Owner: "panics"}, "order.paid", []byte(`{}`)); n != 1 {
		t.Errorf("publish about a panicking owner queued %d, want only the global one", n)
	}
	if n, _ := m.PublishScoped(ctx, Scope{Owner: "alice"}, "order.paid", []byte(`{}`)); n != 2 {
		t.Fatalf("authorized publish queued %d, want 2", n)
	}
	allowed.Store(false)
	if n, _ := m.PublishScoped(ctx, Scope{Owner: "alice"}, "order.paid", []byte(`{}`)); n != 1 {
		t.Errorf("refused publish queued %d, want only the global one", n)
	}
	m.tick(ctx)
	ds, _ := m.store.ListDeliveries(ctx, user.ID, 0)
	if len(ds) != 1 || ds[0].Status != StatusDead {
		t.Fatalf("alice's delivery after the refusal = %+v, want one dead", ds)
	}
	if hits.Load() != 3 {
		t.Errorf("receiver hit %d times, want the 3 global deliveries only", hits.Load())
	}
	if gds, _ := m.store.ListDeliveries(ctx, global.ID, 0); len(gds) != 3 {
		t.Errorf("global deliveries = %d", len(gds))
	}
	if askedGlobal.Load() {
		t.Error("AuthorizeScoped was asked about a global subscriber")
	}
}

func TestAutoPauseNeedsAFailureCounter(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("New with AutoPauseAfter over a store with no FailureCounter did not panic")
		}
	}()
	New(plainStore{NewMemoryStore()}, Options{AutoPauseAfter: 3})
}

// plainStore hides every optional interface of the store it wraps.
type plainStore struct{ s *MemoryStore }

func (p plainStore) AddSubscriber(ctx context.Context, s Subscriber) error {
	return p.s.AddSubscriber(ctx, s)
}
func (p plainStore) GetSubscriber(ctx context.Context, id string) (*Subscriber, error) {
	return p.s.GetSubscriber(ctx, id)
}
func (p plainStore) ListSubscribers(ctx context.Context) ([]Subscriber, error) {
	return p.s.ListSubscribers(ctx)
}
func (p plainStore) DeleteSubscriber(ctx context.Context, id string) error {
	return p.s.DeleteSubscriber(ctx, id)
}
func (p plainStore) AddDelivery(ctx context.Context, d Delivery) error {
	return p.s.AddDelivery(ctx, d)
}
func (p plainStore) UpdateDelivery(ctx context.Context, d Delivery) error {
	return p.s.UpdateDelivery(ctx, d)
}
func (p plainStore) ListDeliveries(ctx context.Context, id string, limit int) ([]Delivery, error) {
	return p.s.ListDeliveries(ctx, id, limit)
}
func (p plainStore) DueDeliveries(ctx context.Context, now time.Time, limit int) ([]Delivery, error) {
	return p.s.DueDeliveries(ctx, now, limit)
}
