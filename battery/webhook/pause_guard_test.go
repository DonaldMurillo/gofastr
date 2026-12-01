package webhook

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// An auto-pause bumps the revision, so a Subscribe of a value read before
// it cannot quietly resume the subscriber; so does an active subscriber's
// run reset.
func TestStaleWriteCannotUnpauseOnEveryStore(t *testing.T) {
	eachScopedStore(t, func(t *testing.T, s ScopedStore) {
		ctx := context.Background()
		m := New(s, Options{Scoped: true, AutoPauseAfter: 1})
		sub, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, Subscriber{URL: "https://example.com/h", Secret: "x"})
		if err != nil {
			t.Fatal(err)
		}
		stale, _ := m.SubscriberIn(ctx, Scope{Owner: "a"}, sub.ID)
		if paused, err := s.(FailureCounter).RecordOutcome(ctx, sub.ID, true, 1); err != nil || !paused {
			t.Fatalf("RecordOutcome = %v, %v", paused, err)
		}
		stale.Events = []string{"order.paid"}
		if _, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, stale); !errors.Is(err, ErrConflict) {
			t.Errorf("a Subscribe read before the pause = %v, want ErrConflict", err)
		}
		if got, _ := s.GetSubscriber(ctx, sub.ID); got.Active {
			t.Error("a stale write resumed the auto-paused subscriber")
		}
		live, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, Subscriber{URL: "https://example.com/h2", Secret: "x"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.(FailureCounter).RecordOutcome(ctx, live.ID, true, 5); err != nil {
			t.Fatal(err)
		}
		before, _ := m.SubscriberIn(ctx, Scope{Owner: "a"}, live.ID)
		if _, err := s.(FailureCounter).RecordOutcome(ctx, live.ID, false, 5); err != nil {
			t.Fatal(err)
		}
		if _, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, before); !errors.Is(err, ErrConflict) {
			t.Errorf("a Subscribe read before the run reset = %v, want ErrConflict", err)
		}
	})
}

// CreatedBy is stored with the first write and kept by every later one.
func TestCreatedByIsKeptOnEveryStore(t *testing.T) {
	eachScopedStore(t, func(t *testing.T, s ScopedStore) {
		ctx := context.Background()
		m := New(s, Options{Scoped: true})
		sub, err := m.SubscribeIn(ctx, Scope{Tenant: "t1"}, Subscriber{URL: "https://example.com/h", Secret: "x", CreatedBy: "admin1"})
		if err != nil {
			t.Fatal(err)
		}
		read, _ := m.SubscriberIn(ctx, Scope{Tenant: "t1"}, sub.ID)
		if read.CreatedBy != "admin1" {
			t.Fatalf("CreatedBy read back = %q", read.CreatedBy)
		}
		read.CreatedBy = "someone-else"
		if _, err := m.SubscribeIn(ctx, Scope{Tenant: "t1"}, read); err != nil {
			t.Fatal(err)
		}
		blind := sub
		blind.CreatedBy, blind.Revision = "", 0
		if _, err := m.SubscribeIn(ctx, Scope{Tenant: "t1"}, blind); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.GetSubscriber(ctx, sub.ID); got.CreatedBy != "admin1" {
			t.Errorf("CreatedBy after later writes = %q, want admin1", got.CreatedBy)
		}
	})
}

// A tenant subscriber is re-checked with its creator: refused at publish it
// gets nothing, refused at send its delivery dies unsent with a lastError
// that names no option.
func TestAuthorizeScopedRechecksATenantSubscriber(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	t.Cleanup(srv.Close)
	var demoted atomic.Bool
	var askedAbout atomic.Value
	m := New(NewMemoryStore(), Options{Scoped: true, AllowPrivateNetworks: true, Logger: func(string, ...any) {},
		AuthorizeScoped: func(_ context.Context, s Subscriber, _ string) bool {
			askedAbout.Store(s.CreatedBy)
			return !(demoted.Load() && s.CreatedBy == "carol")
		}})
	loopbackScoped(m)
	ctx := context.Background()
	team := storeScoped(t, m, Scope{Tenant: "t1"}, Subscriber{URL: srv.URL, Secret: "x", CreatedBy: "carol"})
	if n, _ := m.PublishScoped(ctx, Scope{Owner: "u1", Tenant: "t1"}, "order.paid", []byte(`{}`)); n != 1 {
		t.Fatalf("publish while carol is an admin queued %d, want 1", n)
	}
	if askedAbout.Load() != "carol" {
		t.Errorf("AuthorizeScoped was asked about %v, want the creator carol", askedAbout.Load())
	}
	demoted.Store(true)
	if n, _ := m.PublishScoped(ctx, Scope{Owner: "u1", Tenant: "t1"}, "order.paid", []byte(`{}`)); n != 0 {
		t.Errorf("publish after carol's demotion queued %d, want 0", n)
	}
	m.tick(ctx)
	ds, _ := m.store.ListDeliveries(ctx, team.ID, 0)
	if len(ds) != 1 || ds[0].Status != StatusDead || ds[0].LastError != "subscriber no longer authorized" {
		t.Fatalf("the queued delivery after the demotion = %+v", ds)
	}
	if hits.Load() != 0 {
		t.Errorf("the receiver was hit %d times after the demotion", hits.Load())
	}
}

// AuthorizeScoped runs under a deadline; one that does not answer in time
// is a refusal.
func TestAuthorizeScopedTimeoutRefuses(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	m := New(NewMemoryStore(), Options{Scoped: true, Logger: func(string, ...any) {},
		AuthorizeScoped: func(context.Context, Subscriber, string) bool {
			<-release
			return true
		}})
	m.authorizeTimeout = 20 * time.Millisecond
	ctx := context.Background()
	if _, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, Subscriber{URL: "https://example.com/h", Secret: "x"}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if n, _ := m.PublishScoped(ctx, Scope{Owner: "a"}, "order.paid", []byte(`{}`)); n != 0 {
		t.Errorf("a hook that never answers let %d deliveries through", n)
	}
	if time.Since(start) > 2*time.Second {
		t.Errorf("publish waited %s on the hook", time.Since(start))
	}
}

// A panic in OnAutoPause is recovered where it runs: the worker logs it as
// the hook's, never as an attempt that panicked.
func TestOnAutoPausePanicIsRecovered(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
	t.Cleanup(srv.Close)
	var mu sync.Mutex
	var logs []string
	m := New(NewMemoryStore(), Options{AllowPrivateNetworks: true, MaxAttempts: 1, AutoPauseAfter: 1,
		OnAutoPause: func(context.Context, Subscriber) { panic("notify is down") },
		Logger: func(format string, args ...any) {
			mu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			mu.Unlock()
		}})
	ctx := context.Background()
	if _, err := m.Subscribe(ctx, Subscriber{URL: srv.URL, Secret: "x"}); err != nil {
		t.Fatal(err)
	}
	_, _ = m.Publish(ctx, "order.paid", []byte(`{}`))
	m.tick(ctx)
	mu.Lock()
	defer mu.Unlock()
	all := strings.Join(logs, "\n")
	if !strings.Contains(all, "OnAutoPause panicked") || strings.Contains(all, "attempt panicked") {
		t.Errorf("logs = %s", all)
	}
}

// A test send neither extends nor resets the run, and a delivery that dies
// before it is sent (a credential refused for plain http) counts toward it.
func TestAutoPauseRunIgnoresTestsAndCountsUnsentDeaths(t *testing.T) {
	var fail atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if fail.Load() {
			w.WriteHeader(500)
		}
	}))
	t.Cleanup(srv.Close)
	m := New(NewMemoryStore(), Options{Scoped: true, AllowPrivateNetworks: true, MaxAttempts: 1, AutoPauseAfter: 5,
		Logger: func(string, ...any) {}})
	loopbackScoped(m)
	ctx := context.Background()
	sub := storeScoped(t, m, Scope{Owner: "a"}, Subscriber{URL: srv.URL, Secret: "x"})
	run := func() int {
		got, _ := m.store.GetSubscriber(ctx, sub.ID)
		return got.ConsecutiveFailures
	}
	fail.Store(true)
	_, _ = m.PublishScoped(ctx, Scope{Owner: "a"}, "order.paid", []byte(`{}`))
	m.tick(ctx)
	if run() != 1 {
		t.Fatalf("run after a dead delivery = %d, want 1", run())
	}
	if _, err := m.TestIn(ctx, Scope{Owner: "a"}, sub.ID); err != nil {
		t.Fatal(err)
	}
	m.tick(ctx)
	if run() != 1 {
		t.Errorf("run after a dead test = %d, want 1", run())
	}
	fail.Store(false)
	m.nowFn = func() time.Time { return time.Now().Add(TestCooldown) }
	if _, err := m.TestIn(ctx, Scope{Owner: "a"}, sub.ID); err != nil {
		t.Fatal(err)
	}
	m.tick(ctx)
	if run() != 1 {
		t.Errorf("run after a successful test = %d, want 1 (a test does not reset it)", run())
	}
	plain := storeScoped(t, m, Scope{Owner: "b"}, Subscriber{URL: srv.URL, Secret: "x", Auth: Auth{Kind: AuthBearer, Token: "t"}})
	_, _ = m.PublishScoped(ctx, Scope{Owner: "b"}, "order.paid", []byte(`{}`))
	m.tick(ctx)
	if got, _ := m.store.GetSubscriber(ctx, plain.ID); got.ConsecutiveFailures != 1 {
		t.Errorf("run after a delivery that died unsent = %d, want 1", got.ConsecutiveFailures)
	}
}

// Subscribe refuses a negative failure run and an unstorable creator.
func TestSubscribeRefusesBadPauseState(t *testing.T) {
	m := New(NewMemoryStore(), Options{})
	for name, sub := range map[string]Subscriber{
		"negative run": {ConsecutiveFailures: -1},
		"nul creator":  {CreatedBy: "a\x00"},
	} {
		sub.URL, sub.Secret = "https://example.com/h", "x"
		if _, err := m.Subscribe(context.Background(), sub); !errors.Is(err, ErrRefused) {
			t.Errorf("%s: Subscribe = %v, want ErrRefused", name, err)
		}
	}
}
