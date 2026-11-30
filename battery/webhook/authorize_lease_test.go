package webhook

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A write read between RecordOutcome's run increment and its pause holds
// a revision the pause moves past, so it cannot write the subscriber back
// to active.
func TestReadBetweenRunAndPauseCannotUnpause(t *testing.T) {
	eachScopedStore(t, func(t *testing.T, s ScopedStore) {
		sq, ok := s.(*SQLStore)
		if !ok {
			t.Skip("MemoryStore extends the run and pauses under one lock")
		}
		ctx := context.Background()
		m := New(s, Options{Scoped: true, AutoPauseAfter: 1})
		sub, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, Subscriber{URL: "https://example.com/h", Secret: "x"})
		if err != nil {
			t.Fatal(err)
		}
		var between Subscriber
		sq.betweenRunAndPause = func() {
			got, _ := s.GetSubscriber(ctx, sub.ID)
			between = *got
		}
		if paused, err := sq.RecordOutcome(ctx, sub.ID, true, 1); err != nil || !paused {
			t.Fatalf("RecordOutcome = %v, %v", paused, err)
		}
		between.Events = []string{"order.paid"}
		if _, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, between); !errors.Is(err, ErrConflict) {
			t.Errorf("a write read between the run and the pause = %v, want ErrConflict", err)
		}
		if got, _ := s.GetSubscriber(ctx, sub.ID); got.Active {
			t.Error("a write read before the pause resumed the subscriber")
		}
	})
}

// Stopping the Manager while AuthorizeScoped runs hands the claimed
// delivery back with its attempt refunded; it is not dead-lettered.
func TestStopDuringAuthorizeRefundsTheDelivery(t *testing.T) {
	entered := make(chan struct{}, 1)
	m := New(NewMemoryStore(), Options{Scoped: true, PollInterval: 5 * time.Millisecond, Logger: func(string, ...any) {}})
	ctx := context.Background()
	sub, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, Subscriber{URL: "https://example.com/h", Secret: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.PublishScoped(ctx, Scope{Owner: "a"}, "order.paid", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	// Set after the publish, so only the worker's check before the send
	// asks it.
	m.opts.AuthorizeScoped = func(ctx context.Context, _ Subscriber, _ string) bool {
		entered <- struct{}{}
		<-ctx.Done()
		return false
	}
	m.Start()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("the worker never asked AuthorizeScoped")
	}
	stopCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := m.Stop(stopCtx); err != nil {
		t.Fatal(err)
	}
	ds, _ := m.store.ListDeliveries(ctx, sub.ID, 0)
	if len(ds) != 1 || ds[0].Status != StatusPending || ds[0].Attempts != 0 {
		t.Errorf("the delivery after a Stop during the hook = %+v, want pending with its attempt refunded", ds)
	}
}

// A hook that runs past what the claim can spare hands the claim back
// unsent instead of sending on a lease another replica may take.
func TestAuthorizeThatOutlivesTheLeaseReleasesTheClaim(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	t.Cleanup(srv.Close)
	start := time.Now()
	var now atomic.Int64
	now.Store(start.UnixNano())
	m := New(NewMemoryStore(), Options{Scoped: true, AllowPrivateNetworks: true, LeasePeriod: time.Minute,
		Logger: func(string, ...any) {}})
	m.nowFn = func() time.Time { return time.Unix(0, now.Load()) }
	loopbackScoped(m)
	ctx := context.Background()
	sub := storeScoped(t, m, Scope{Owner: "a"}, Subscriber{URL: srv.URL, Secret: "x"})
	if _, err := m.PublishScoped(ctx, Scope{Owner: "a"}, "order.paid", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	// The hook answers yes, but only once the clock is a second short of
	// the 60s lease's end.
	m.opts.AuthorizeScoped = func(context.Context, Subscriber, string) bool {
		now.Store(start.Add(59 * time.Second).UnixNano())
		return true
	}
	m.tick(ctx)
	if hits.Load() != 0 {
		t.Error("the delivery was sent on a lease the hook used up")
	}
	ds, _ := m.store.ListDeliveries(ctx, sub.ID, 0)
	if len(ds) != 1 || ds[0].Status != StatusPending || ds[0].Attempts != 0 {
		t.Errorf("the delivery after the hook outlived the lease = %+v, want pending with its attempt refunded", ds)
	}
}

// A delivery dead-lettered because its attempt budget ran out counts toward
// the subscriber's run like any other dead delivery.
func TestBudgetExhaustedDeliveryCountsTowardTheRun(t *testing.T) {
	m := New(NewMemoryStore(), Options{MaxAttempts: 1, AutoPauseAfter: 5, Logger: func(string, ...any) {}})
	ctx := context.Background()
	sub, err := m.Subscribe(ctx, Subscriber{URL: "https://example.com/h", Secret: "x"})
	if err != nil {
		t.Fatal(err)
	}
	d := Delivery{ID: "spent", SubscriberID: sub.ID, Event: "order.paid", Payload: []byte(`{}`), Status: StatusPending,
		Attempts: 2, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := m.store.AddDelivery(ctx, d); err != nil {
		t.Fatal(err)
	}
	m.attempt(ctx, d)
	if got, _ := m.store.GetSubscriber(ctx, sub.ID); got.ConsecutiveFailures != 1 {
		t.Errorf("run after a budget-exhausted delivery = %d, want 1", got.ConsecutiveFailures)
	}
	test := d
	test.ID, test.Event = "spent-test", TestEvent
	_ = m.store.AddDelivery(ctx, test)
	m.attempt(ctx, test)
	if got, _ := m.store.GetSubscriber(ctx, sub.ID); got.ConsecutiveFailures != 1 {
		t.Errorf("run after a budget-exhausted test = %d, want 1", got.ConsecutiveFailures)
	}
}

// The hook's deadline before a send is cut to what the claim can spare
// after the send's own budget, never the full authorize deadline.
func TestAuthorizeDeadlineFitsTheLease(t *testing.T) {
	var left atomic.Int64
	m := New(NewMemoryStore(), Options{Scoped: true, LeasePeriod: 3 * time.Second,
		HTTPClient: &http.Client{Timeout: time.Second}, Logger: func(string, ...any) {}})
	ctx := context.Background()
	if _, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, Subscriber{URL: "https://example.com/h", Secret: "x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.PublishScoped(ctx, Scope{Owner: "a"}, "order.paid", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	m.opts.AuthorizeScoped = func(ctx context.Context, _ Subscriber, _ string) bool {
		if dl, ok := ctx.Deadline(); ok {
			left.Store(int64(time.Until(dl)))
		}
		return false
	}
	m.tick(ctx)
	if got := time.Duration(left.Load()); got <= 0 || got > 2*time.Second+100*time.Millisecond {
		t.Errorf("the hook's deadline before a send = %s, want at most the 3s lease less the 1s send budget", got)
	}
}

// With AuthorizeScoped set, New sizes a LeasedStore's lease for the hook's
// full deadline plus the send, and logs the raise; a lease that already
// fits, a store without leases and a Manager without the hook keep theirs.
func TestNewSizesTheLeaseForAuthorize(t *testing.T) {
	hook := func(context.Context, Subscriber, string) bool { return true }
	for _, c := range []struct {
		name    string
		store   Store
		hook    func(context.Context, Subscriber, string) bool
		lease   time.Duration
		timeout time.Duration
		want    time.Duration
		logged  bool
	}{
		{"short-lease", NewMemoryStore(), hook, 2 * time.Second, time.Second, 6 * time.Second, true},
		{"lease-at-the-client-timeout", NewMemoryStore(), hook, time.Second, time.Second, 6 * time.Second, true},
		{"no-client-timeout", NewMemoryStore(), hook, 8 * time.Second, 0, 10 * time.Second, true},
		{"long-client-timeout", NewMemoryStore(), hook, 12 * time.Second, 10 * time.Second, 12 * time.Second, false},
		{"fits", NewMemoryStore(), hook, 30 * time.Second, 10 * time.Second, 30 * time.Second, false},
		{"no-hook", NewMemoryStore(), nil, 2 * time.Second, time.Second, 2 * time.Second, false},
		{"unleased-store", unleasedStore{}, hook, 2 * time.Second, time.Second, 2 * time.Second, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var logs strings.Builder
			m := New(c.store, Options{AuthorizeScoped: c.hook, LeasePeriod: c.lease,
				HTTPClient: &http.Client{Timeout: c.timeout},
				Logger:     func(format string, _ ...any) { logs.WriteString(format + "\n") }})
			if m.opts.LeasePeriod != c.want {
				t.Errorf("LeasePeriod = %s, want %s", m.opts.LeasePeriod, c.want)
			}
			if raised := strings.Contains(logs.String(), "AuthorizeScoped"); raised != c.logged {
				t.Errorf("logged the authorize raise = %v: %q", raised, logs.String())
			}
		})
	}
}

// A hook slower than what a short lease once left it (lease 2s, client
// timeout 1s: about 1s) but inside its 5s deadline is waited for, and the
// delivery is sent instead of handed back on every tick.
func TestSlowAuthorizeOnAShortLeaseStillSends(t *testing.T) {
	var hits, asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	t.Cleanup(srv.Close)
	m := New(NewMemoryStore(), Options{Scoped: true, AllowPrivateNetworks: true, LeasePeriod: 2 * time.Second,
		HTTPClient: &http.Client{Timeout: time.Second}, Logger: func(string, ...any) {},
		AuthorizeScoped: func(context.Context, Subscriber, string) bool {
			if asked.Add(1) > 1 {
				time.Sleep(1500 * time.Millisecond)
			}
			return true
		}})
	loopbackScoped(m)
	ctx := context.Background()
	sub := storeScoped(t, m, Scope{Owner: "a"}, Subscriber{URL: srv.URL, Secret: "x"})
	if _, err := m.PublishScoped(ctx, Scope{Owner: "a"}, "order.paid", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		m.tick(ctx)
		if hits.Load() > 0 {
			break
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("the receiver got %d requests after three ticks, want 1: a slow hook released the claim every time", hits.Load())
	}
	ds, _ := m.store.ListDeliveries(ctx, sub.ID, 0)
	if len(ds) != 1 || ds[0].Status != StatusSuccess {
		t.Errorf("the delivery = %+v, want success", ds)
	}
}
