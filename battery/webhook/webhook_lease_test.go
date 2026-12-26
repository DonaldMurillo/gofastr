package webhook

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestClaimConsumesAttemptCrashLoop(t *testing.T) {
	_, sqlStore := openSQLStore(t)
	for name, store := range map[string]LeasedStore{"sqlstore": sqlStore, "memorystore": NewMemoryStore()} {
		t.Run(name, func(t *testing.T) {
			ctx, now, lease := context.Background(), time.Now().UTC(), 30*time.Second
			addPendingAt(t, store, "d-crashloop", now)
			for i := range 3 {
				due, err := store.ClaimDueDeliveries(ctx, now.Add(time.Duration(i)*(lease+time.Second)), 10, lease)
				if err != nil || len(due) != 1 || due[0].ID != "d-crashloop" {
					t.Fatalf("claim %d: %v (%d)", i+1, err, len(due))
				}
			}
			got, err := listDelivery(store, "d-crashloop")
			mustOK(t, err)
			if got.Attempts != 3 {
				t.Fatalf("stored attempts = %d, want 3", got.Attempts)
			}
		})
	}
}

func TestSettleAttemptsCountEveryPost(t *testing.T) {
	var posts atomic.Int32
	firstArrived, releaseFirst := make(chan struct{}), make(chan struct{})
	var once, releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseFirst) }) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if posts.Add(1) == 1 {
			once.Do(func() { close(firstArrived) })
			<-releaseFirst
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	defer release()

	store := NewMemoryStore()
	mgr := New(store, Options{MaxAttempts: 6, Backoff: []time.Duration{time.Hour}, AllowPrivateNetworks: true})
	ctx := context.Background()
	_, err := mgr.Subscribe(ctx, Subscriber{ID: "sub1", URL: srv.URL, Secret: "s", Events: []string{"*"}})
	mustOK(t, err)
	_, err = mgr.Publish(ctx, "evt", []byte(`{}`))
	mustOK(t, err)

	now := time.Now().UTC()
	due1 := claimOne(t, store, now)
	w1Done := make(chan struct{})
	go func() { defer close(w1Done); mgr.attempt(ctx, due1) }()
	select {
	case <-firstArrived:
	case <-time.After(5 * time.Second):
		t.Fatal("W1 POST never arrived")
	}
	due2 := claimOne(t, store, now.Add(time.Minute+time.Second))
	mgr.attempt(ctx, due2)
	release()
	select {
	case <-w1Done:
	case <-time.After(5 * time.Second):
		t.Fatal("W1 never finished")
	}
	got, err := listDelivery(store, due1.ID)
	mustOK(t, err)
	if posts.Load() != 2 || got.Attempts != 2 {
		t.Fatalf("posts=%d attempts=%d, want 2/2", posts.Load(), got.Attempts)
	}
}

func TestInboundAttemptsCountEveryPass(t *testing.T) {
	_, sqlStore := openInboundSQLStore(t)
	for name, store := range map[string]InboundStore{"sqlstore": sqlStore, "memorystore": NewMemoryInboundStore()} {
		t.Run(name, func(t *testing.T) {
			ctx, now := context.Background(), time.Now().UTC()
			env := InboundEnvelope{ID: "env-attempts", Source: "github", DedupeKey: "del-1", Payload: []byte(`{}`), Status: InboundStatusReceived, ReceivedAt: now, UpdatedAt: now}
			mustOK(t, store.AddEnvelope(ctx, env))
			for range 2 {
				_, err := store.(envelopeProcessingClaimer).MarkEnvelopeProcessing(ctx, env.ID)
				mustOK(t, err)
			}
			stale, err := store.GetEnvelope(ctx, env.ID)
			if err != nil || stale == nil {
				t.Fatalf("reload: %v %v", stale, err)
			}
			stale.Status, stale.Attempts, stale.LastError = InboundStatusFailed, 0, "late runner failure"
			mustOK(t, store.UpdateEnvelope(ctx, *stale))
			got, err := store.GetEnvelope(ctx, env.ID)
			if err != nil || got == nil || got.Attempts != 2 || got.Status != InboundStatusFailed || got.LastError != "late runner failure" {
				t.Fatalf("read back = %+v, %v", got, err)
			}
		})
	}
}

func TestStopDuringAuthorizeRefundsTheDelivery(t *testing.T) {
	entered := make(chan struct{}, 1)
	m := New(NewMemoryStore(), Options{Scoped: true, PollInterval: 5 * time.Millisecond, Logger: func(string, ...any) {}})
	ctx := context.Background()
	sub, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, Subscriber{URL: "https://example.com/h", Secret: "x"})
	mustOK(t, err)
	_, err = m.PublishScoped(ctx, Scope{Owner: "a"}, "order.paid", []byte(`{}`))
	mustOK(t, err)
	m.opts.AuthorizeScoped = func(ctx context.Context, _ Subscriber, _ string) bool {
		entered <- struct{}{}
		<-ctx.Done()
		return false
	}
	m.Start()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("worker never asked AuthorizeScoped")
	}
	stopCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	mustOK(t, m.Stop(stopCtx))
	ds, _ := m.store.ListDeliveries(ctx, sub.ID, 0)
	if len(ds) != 1 || ds[0].Status != StatusPending || ds[0].Attempts != 0 {
		t.Errorf("after Stop during hook = %+v, want pending with attempt refunded", ds)
	}
}

func TestAuthorizeThatOutlivesTheLeaseReleasesTheClaim(t *testing.T) {
	var hits atomic.Int32
	srv := okServer(t, &hits)
	start := time.Now()
	var now atomic.Int64
	now.Store(start.UnixNano())
	m := New(NewMemoryStore(), Options{Scoped: true, AllowPrivateNetworks: true, LeasePeriod: time.Minute, Logger: func(string, ...any) {}})
	m.nowFn = func() time.Time { return time.Unix(0, now.Load()) }
	loopbackScoped(m)
	ctx := context.Background()
	sub := storeScoped(t, m, Scope{Owner: "a"}, Subscriber{URL: srv.URL, Secret: "x"})
	_, err := m.PublishScoped(ctx, Scope{Owner: "a"}, "order.paid", []byte(`{}`))
	mustOK(t, err)
	m.opts.AuthorizeScoped = func(context.Context, Subscriber, string) bool {
		now.Store(start.Add(59 * time.Second).UnixNano())
		return true
	}
	m.tick(ctx)
	ds, _ := m.store.ListDeliveries(ctx, sub.ID, 0)
	if hits.Load() != 0 || len(ds) != 1 || ds[0].Status != StatusPending || ds[0].Attempts != 0 {
		t.Errorf("hits=%d deliveries=%+v, want 0 hits and pending/0", hits.Load(), ds)
	}
}

func TestBudgetExhaustedDeliveryCountsTowardTheRun(t *testing.T) {
	m := New(NewMemoryStore(), Options{MaxAttempts: 1, AutoPauseAfter: 5, Logger: func(string, ...any) {}})
	ctx := context.Background()
	sub, err := m.Subscribe(ctx, Subscriber{URL: "https://example.com/h", Secret: "x"})
	mustOK(t, err)
	d := Delivery{ID: "spent", SubscriberID: sub.ID, Event: "order.paid", Payload: []byte(`{}`), Status: StatusPending, Attempts: 2, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	mustOK(t, m.store.AddDelivery(ctx, d))
	m.attempt(ctx, d)
	if got, _ := m.store.GetSubscriber(ctx, sub.ID); got.ConsecutiveFailures != 1 {
		t.Errorf("run after budget-exhausted = %d, want 1", got.ConsecutiveFailures)
	}
	d.ID, d.Event = "spent-test", TestEvent
	_ = m.store.AddDelivery(ctx, d)
	m.attempt(ctx, d)
	if got, _ := m.store.GetSubscriber(ctx, sub.ID); got.ConsecutiveFailures != 1 {
		t.Errorf("run after budget-exhausted test = %d, want 1", got.ConsecutiveFailures)
	}
}

func TestAuthorizeDeadlineFitsTheLease(t *testing.T) {
	var left atomic.Int64
	m := New(NewMemoryStore(), Options{Scoped: true, LeasePeriod: 3 * time.Second, HTTPClient: &http.Client{Timeout: 2 * time.Second}, Logger: func(string, ...any) {}})
	ctx := context.Background()
	_, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, Subscriber{URL: "https://example.com/h", Secret: "x"})
	mustOK(t, err)
	_, err = m.PublishScoped(ctx, Scope{Owner: "a"}, "order.paid", []byte(`{}`))
	mustOK(t, err)
	m.opts.AuthorizeScoped = func(ctx context.Context, _ Subscriber, _ string) bool {
		if dl, ok := ctx.Deadline(); ok {
			left.Store(int64(time.Until(dl)))
		}
		return false
	}
	m.tick(ctx)
	if got := time.Duration(left.Load()); got <= 0 || got > time.Second+100*time.Millisecond {
		t.Errorf("hook deadline = %s, want <= 1s", got)
	}
}

func TestNewSizesTheLeaseForAuthorize(t *testing.T) {
	hook := func(context.Context, Subscriber, string) bool { return true }
	for _, c := range []struct {
		name           string
		store          Store
		hook           func(context.Context, Subscriber, string) bool
		lease, timeout time.Duration
		want           time.Duration
		logged         bool
	}{
		{"short-lease", NewMemoryStore(), hook, 2 * time.Second, time.Second, 8 * time.Second, true},
		{"lease-at-the-client-timeout", NewMemoryStore(), hook, time.Second, time.Second, 8 * time.Second, true},
		{"no-client-timeout", NewMemoryStore(), hook, 8 * time.Second, 0, 14 * time.Second, true},
		{"long-client-timeout", NewMemoryStore(), hook, 12 * time.Second, 10 * time.Second, 18 * time.Second, true},
		{"no-slack", NewMemoryStore(), hook, 15 * time.Second, 10 * time.Second, 18 * time.Second, true},
		{"just-fits", NewMemoryStore(), hook, 18 * time.Second, 10 * time.Second, 18 * time.Second, false},
		{"slack-a-fifth", NewMemoryStore(), hook, 70 * time.Second, 60 * time.Second, 78 * time.Second, true},
		{"fits", NewMemoryStore(), hook, 30 * time.Second, 10 * time.Second, 30 * time.Second, false},
		{"no-hook", NewMemoryStore(), nil, 2 * time.Second, time.Second, 2 * time.Second, false},
		{"unleased-store", unleasedStore{}, hook, 2 * time.Second, time.Second, 2 * time.Second, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var logs safeLogBuf
			m := New(c.store, Options{AuthorizeScoped: c.hook, LeasePeriod: c.lease, HTTPClient: &http.Client{Timeout: c.timeout}, Logger: logs.logf})
			if m.opts.LeasePeriod != c.want {
				t.Errorf("LeasePeriod = %s, want %s", m.opts.LeasePeriod, c.want)
			}
			if raised := strings.Contains(logs.String(), "AuthorizeScoped"); raised != c.logged {
				t.Errorf("logged = %v, want %v (%q)", raised, c.logged, logs.String())
			}
		})
	}
}

func TestSlowAuthorizeOnAShortLeaseStillSends(t *testing.T) {
	var hits, asked atomic.Int32
	srv := okServer(t, &hits)
	m := New(NewMemoryStore(), Options{
		Scoped: true, AllowPrivateNetworks: true, LeasePeriod: 2 * time.Second,
		HTTPClient: &http.Client{Timeout: time.Second}, Logger: func(string, ...any) {},
		AuthorizeScoped: func(context.Context, Subscriber, string) bool {
			if asked.Add(1) > 1 {
				time.Sleep(1500 * time.Millisecond)
			}
			return true
		},
	})
	loopbackScoped(m)
	ctx := context.Background()
	sub := storeScoped(t, m, Scope{Owner: "a"}, Subscriber{URL: srv.URL, Secret: "x"})
	_, err := m.PublishScoped(ctx, Scope{Owner: "a"}, "order.paid", []byte(`{}`))
	mustOK(t, err)
	for range 3 {
		m.tick(ctx)
		if hits.Load() > 0 {
			break
		}
	}
	ds, _ := m.store.ListDeliveries(ctx, sub.ID, 0)
	if hits.Load() != 1 || len(ds) != 1 || ds[0].Status != StatusSuccess {
		t.Fatalf("hits=%d deliveries=%+v, want 1 success", hits.Load(), ds)
	}
}

func runAuthorizeTimeoutCase(t *testing.T, atNew bool, wantHit int32) {
	t.Helper()
	const timeout, hookTook = 10 * time.Second, 4900 * time.Millisecond
	start := time.Now()
	var now, leftAtSend atomic.Int64
	var hits, asked atomic.Int32
	now.Store(start.UnixNano())
	var m *Manager
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		hits.Add(1)
		leftAtSend.Store(int64(start.Add(m.opts.LeasePeriod).Sub(m.nowFn())))
	}))
	t.Cleanup(srv.Close)
	hook := func(context.Context, Subscriber, string) bool {
		if asked.Add(1) > 1 {
			now.Add(int64(hookTook))
		}
		return true
	}
	opts := Options{Scoped: true, AllowPrivateNetworks: true, LeasePeriod: 12 * time.Second, HTTPClient: &http.Client{Timeout: timeout}, Logger: func(string, ...any) {}}
	if atNew {
		opts.AuthorizeScoped = hook
	}
	m = New(NewMemoryStore(), opts)
	m.opts.AuthorizeScoped = hook
	m.nowFn = func() time.Time { return time.Unix(0, now.Load()) }
	loopbackScoped(m)
	ctx := context.Background()
	sub := storeScoped(t, m, Scope{Owner: "a"}, Subscriber{URL: srv.URL, Secret: "x"})
	_, err := m.PublishScoped(ctx, Scope{Owner: "a"}, "order.paid", []byte(`{}`))
	mustOK(t, err)
	m.tick(ctx)
	if hits.Load() != wantHit {
		t.Fatalf("hits = %d, want %d", hits.Load(), wantHit)
	}
	if wantHit == 0 {
		if ds, _ := m.store.ListDeliveries(ctx, sub.ID, 0); len(ds) != 1 || ds[0].Status != StatusPending || ds[0].Attempts != 0 {
			t.Errorf("delivery = %+v, want pending/0", ds)
		}
		return
	}
	if left := time.Duration(leftAtSend.Load()); left < timeout {
		t.Errorf("send started with %s left, want >= %s", left, timeout)
	}
}

func TestAuthorizeLeavesTheSendItsFullTimeout(t *testing.T) {
	t.Run("hook-after-new", func(t *testing.T) { runAuthorizeTimeoutCase(t, false, 0) })
	t.Run("hook-at-new", func(t *testing.T) { runAuthorizeTimeoutCase(t, true, 1) })
}

func TestAuthorizeOutOfItsOwnDeadlineIsRefused(t *testing.T) {
	var asked atomic.Int32
	m := New(NewMemoryStore(), Options{
		Scoped: true, Logger: func(string, ...any) {}, HTTPClient: &http.Client{Timeout: time.Second},
		AuthorizeScoped: func(ctx context.Context, _ Subscriber, _ string) bool {
			if asked.Add(1) > 1 {
				<-ctx.Done()
			}
			return true
		},
	})
	m.authorizeTimeout = 50 * time.Millisecond
	ctx := context.Background()
	sub, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, Subscriber{URL: "https://example.com/h", Secret: "x"})
	mustOK(t, err)
	_, err = m.PublishScoped(ctx, Scope{Owner: "a"}, "order.paid", []byte(`{}`))
	mustOK(t, err)
	m.tick(ctx)
	ds, _ := m.store.ListDeliveries(ctx, sub.ID, 0)
	if len(ds) != 1 || ds[0].Status != StatusDead || ds[0].LastError != "subscriber no longer authorized" {
		t.Errorf("delivery = %+v, want dead as refused", ds)
	}
}

type slowLookupStore struct {
	*MemoryStore
	lookup func()
}

func (s slowLookupStore) GetSubscriber(ctx context.Context, id string) (*Subscriber, error) {
	s.lookup()
	return s.MemoryStore.GetSubscriber(ctx, id)
}

func TestAuthorizeNearItsDeadlineEventuallySends(t *testing.T) {
	const deadline, timeout, hookTook = time.Second, 200 * time.Millisecond, 900 * time.Millisecond
	lease := leaseForAuthorize(timeout, deadline)
	var offset atomic.Int64
	var lookups, hits atomic.Int32
	store := slowLookupStore{MemoryStore: NewMemoryStore(), lookup: func() {
		if lookups.Add(1) == 1 {
			offset.Add(int64(lease - timeout - 100*time.Millisecond))
			return
		}
		offset.Add(int64(deadline))
	}}
	srv := okServer(t, &hits)
	m := New(store, Options{Scoped: true, AllowPrivateNetworks: true, LeasePeriod: lease, HTTPClient: &http.Client{Timeout: timeout}, Logger: func(string, ...any) {}})
	m.authorizeTimeout = deadline
	start := time.Now()
	m.nowFn = func() time.Time { return start.Add(time.Duration(offset.Load())) }
	loopbackScoped(m)
	ctx := context.Background()
	sub := storeScoped(t, m, Scope{Owner: "a"}, Subscriber{URL: srv.URL, Secret: "x"})
	_, err := m.PublishScoped(ctx, Scope{Owner: "a"}, "order.paid", []byte(`{}`))
	mustOK(t, err)
	m.opts.AuthorizeScoped = func(context.Context, Subscriber, string) bool { time.Sleep(hookTook); return true }
	m.tick(ctx)
	if ds, _ := m.store.ListDeliveries(ctx, sub.ID, 0); hits.Load() != 0 || len(ds) != 1 || ds[0].Status != StatusPending || ds[0].Attempts != 0 {
		t.Fatalf("after short claim: hits=%d delivery=%+v", hits.Load(), ds)
	}
	for range 3 {
		m.tick(ctx)
		if hits.Load() > 0 {
			break
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1", hits.Load())
	}
}

func TestAuthorizeAnswerAfterTheDeadlineIsRefused(t *testing.T) {
	late := make(chan struct{}, 1)
	m := New(NewMemoryStore(), Options{
		Scoped: true, Logger: func(string, ...any) {},
		AuthorizeScoped: func(ctx context.Context, _ Subscriber, _ string) bool {
			<-ctx.Done()
			late <- struct{}{}
			return true
		},
	})
	m.beforeAuthorizeWait = func() { <-late; time.Sleep(5 * time.Millisecond) }
	sub := Subscriber{ID: "s", Owner: "a"}
	for i := range 64 {
		if ok, answered := m.askAuthorize(context.Background(), sub, "order.paid", time.Millisecond); ok || answered {
			t.Fatalf("run %d: (%v, %v), want refusal", i, ok, answered)
		}
	}
}

func TestTickStartBarFollowsClientTimeout(t *testing.T) {
	for _, tc := range []struct {
		name    string
		timeout time.Duration
		want    int
	}{
		{"10s timeout, 30s lease", 10 * time.Second, 3},
		{"25s timeout, 30s lease", 25 * time.Second, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, clock := context.Background(), time.Now().UTC().Truncate(time.Second)
			rt := &slowReceiverRT{clock: &clock, step: 8 * time.Second, byID: map[string]int{}}
			mgr := New(NewMemoryStore(), Options{
				LeasePeriod: 30 * time.Second, PollInterval: time.Hour, AllowPrivateNetworks: true,
				HTTPClient: &http.Client{Timeout: tc.timeout, Transport: rt},
			})
			mgr.nowFn = rt.now
			_, err := mgr.Subscribe(ctx, Subscriber{ID: "sub1", URL: "https://receiver.example/hook", Secret: "s", Events: []string{"*"}})
			mustOK(t, err)
			for range 5 {
				_, err = mgr.Publish(ctx, "evt", []byte(`{}`))
				mustOK(t, err)
			}
			mgr.tick(ctx)
			if rt.n != tc.want {
				t.Fatalf("first tick POSTed %d, want %d", rt.n, tc.want)
			}
		})
	}
}

func TestStaleReleaseKeepsNewClaim(t *testing.T) {
	eachLeasedStore(t, func(t *testing.T, s LeasedStore) {
		ctx, now := context.Background(), time.Now().UTC().Truncate(time.Second)
		addPendingAt(t, s, "d1", now)
		a := claimOne(t, s, now)
		b := claimOne(t, s, now.Add(2*time.Minute))
		mustOK(t, s.(claimReleaser).releaseClaim(ctx, a, now.Add(2*time.Minute)))
		got, err := listDelivery(s, "d1")
		mustOK(t, err)
		if got.Attempts != 2 || !got.NextAttemptAt.Equal(b.NextAttemptAt) {
			t.Fatalf("after stale release: attempts=%d next=%v, want 2/%v", got.Attempts, got.NextAttemptAt, b.NextAttemptAt)
		}
	})
}

func assertAllSucceededOnce(t *testing.T, store Store, byID map[string]int, wantN int) {
	t.Helper()
	all, err := store.ListDeliveries(context.Background(), "", 10)
	if err != nil || len(all) != wantN {
		t.Fatalf("list: %v (n=%d)", err, len(all))
	}
	for _, d := range all {
		if byID[d.ID] != 1 || d.Status != StatusSuccess || d.Attempts != 1 {
			t.Errorf("delivery %s: POSTs=%d status=%q attempts=%d", d.ID, byID[d.ID], d.Status, d.Attempts)
		}
	}
}

func TestTickReleasesClaimsItCannotRun(t *testing.T) {
	eachLeasedStore(t, func(t *testing.T, store LeasedStore) {
		ctx, clock := context.Background(), time.Now().UTC().Truncate(time.Second)
		rt := &slowReceiverRT{clock: &clock, step: 8 * time.Second, byID: map[string]int{}}
		opts := Options{MaxAttempts: 5, LeasePeriod: 30 * time.Second, PollInterval: time.Hour, AllowPrivateNetworks: true, HTTPClient: &http.Client{Timeout: 10 * time.Second, Transport: rt}}
		first, second := New(store, opts), New(store, opts)
		first.nowFn, second.nowFn = rt.now, rt.now
		rt.hookAt, rt.hook = 4, func() { second.tick(ctx) }
		_, err := first.Subscribe(ctx, Subscriber{ID: "sub1", URL: "https://receiver.example/hook", Secret: "s", Events: []string{"*"}})
		mustOK(t, err)
		for range 5 {
			_, err = first.Publish(ctx, "evt", []byte(`{}`))
			mustOK(t, err)
		}
		for range 4 {
			first.tick(ctx)
			rt.mu.Lock()
			clock = clock.Add(time.Second)
			rt.mu.Unlock()
		}
		assertAllSucceededOnce(t, store, rt.byID, 5)
	})
}

type cancelOnPostRT struct {
	cancel context.CancelFunc
	byID   map[string]int
}

func (rt *cancelOnPostRT) RoundTrip(req *http.Request) (*http.Response, error) {
	rt.byID[req.Header.Get(DeliveryIDHeader)]++
	rt.cancel()
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: req}, nil
}

func TestShutdownTickRefundsUnstarted(t *testing.T) {
	eachLeasedStore(t, func(t *testing.T, store LeasedStore) {
		ctx := context.Background()
		tickCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		rt := &cancelOnPostRT{cancel: cancel, byID: map[string]int{}}
		mgr := New(store, Options{MaxAttempts: 1, LeasePeriod: time.Minute, PollInterval: time.Hour, AllowPrivateNetworks: true, HTTPClient: &http.Client{Timeout: 10 * time.Second, Transport: rt}})
		_, err := mgr.Subscribe(ctx, Subscriber{ID: "sub1", URL: "https://receiver.example/hook", Secret: "s", Events: []string{"*"}})
		mustOK(t, err)
		for range 4 {
			_, err = mgr.Publish(ctx, "evt", []byte(`{}`))
			mustOK(t, err)
		}
		mgr.tick(tickCtx)
		if len(rt.byID) != 1 {
			t.Fatalf("cancelled tick POSTed %d, want 1", len(rt.byID))
		}
		mgr.tick(ctx)
		assertAllSucceededOnce(t, store, rt.byID, 4)
	})
}

func TestClaimSettlesRetrySQLiteBusy(t *testing.T) {
	for _, arm := range []string{"success", "retry", "dead", "release"} {
		t.Run(arm, func(t *testing.T) {
			ctx, db := context.Background(), openBusySQLite(t)
			store := openPlaintext(t, db)
			now := time.Now().UTC()
			mustOK(t, store.AddSubscriber(ctx, Subscriber{ID: "sub", URL: "https://example.com/hook", Secret: "secret", Active: true, Created: now}))
			mustOK(t, store.AddDelivery(ctx, Delivery{ID: "delivery", SubscriberID: "sub", Event: "t", Payload: []byte("{}"), Status: StatusPending, CreatedAt: now, UpdatedAt: now}))
			claim := claimOne(t, store, now)
			unlocked := holdBusyLock(t, ctx, db)
			var err error
			if arm == "release" {
				err = store.releaseClaim(ctx, claim, now)
			} else {
				claim.Status = map[string]DeliveryStatus{"success": StatusSuccess, "retry": StatusPending, "dead": StatusDead}[arm]
				claim.NextAttemptAt = now.Add(time.Second)
				err = store.UpdateDelivery(ctx, claim)
			}
			mustOK(t, <-unlocked)
			mustOK(t, err)
			rows, err := store.ListDeliveries(ctx, "sub", 10)
			if err != nil || len(rows) != 1 || rows[0].NextAttemptAt.Equal(claim.claimedUntil) {
				t.Fatalf("deliveries=%+v err=%v", rows, err)
			}
		})
	}
}

func TestExpiredClaimPastBudgetIsDead(t *testing.T) {
	eachLeasedStore(t, func(t *testing.T, store LeasedStore) {
		var posts atomic.Int32
		srv := okServer(t, &posts)
		const lease = 30 * time.Second
		mgr := New(store, Options{MaxAttempts: 1, LeasePeriod: lease, AllowPrivateNetworks: true})
		clock := time.Now().UTC().Truncate(time.Second)
		mgr.nowFn = func() time.Time { return clock }
		ctx := context.Background()
		_, err := mgr.Subscribe(ctx, Subscriber{ID: "sub1", URL: srv.URL, Secret: "s", Events: []string{"*"}})
		mustOK(t, err)
		_, err = mgr.Publish(ctx, "evt", []byte(`{}`))
		mustOK(t, err)
		claimed, err := store.ClaimDueDeliveries(ctx, clock, 10, lease)
		if err != nil || len(claimed) != 1 {
			t.Fatalf("crashed claim: %v (%d)", err, len(claimed))
		}
		clock = clock.Add(lease + time.Second)
		mgr.tick(ctx)
		if mgr.deliveriesTotal.Load() != 1 || mgr.failuresTotal.Load() != 1 || posts.Load() != 0 {
			t.Fatalf("metrics=%d/%d posts=%d", mgr.deliveriesTotal.Load(), mgr.failuresTotal.Load(), posts.Load())
		}
		got, err := listDelivery(store, claimed[0].ID)
		mustOK(t, err)
		if got.Status != StatusDead {
			t.Fatalf("status=%q attempts=%d, want dead", got.Status, got.Attempts)
		}
	})
}

func TestClaimSqliteLogsFailedRollback(t *testing.T) {
	db, mock, err := sqlmock.New()
	mustOK(t, err)
	defer db.Close()
	s := &SQLStore{db: db, subTable: "webhook_subscribers", delTable: "webhook_deliveries", dialect: "sqlite", codec: NoopSecretCodec{}}
	var logs strings.Builder
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	mock.ExpectExec("BEGIN IMMEDIATE").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("SELECT .* FROM webhook_deliveries").WillReturnError(errors.New("claim read failed"))
	mock.ExpectExec("ROLLBACK").WillReturnError(errors.New("rollback failed"))

	if _, err := s.ClaimDueDeliveries(context.Background(), time.Now(), 1, time.Second); err == nil {
		t.Fatal("failed claim read was not returned")
	}
	mustOK(t, mock.ExpectationsWereMet())
	if !strings.Contains(logs.String(), "rolling back an abandoned claim") {
		t.Fatalf("failed rollback was swallowed: %q", logs.String())
	}
}

func TestClaimLeaseNegativeRejected(t *testing.T) {
	now, ctx := time.Now().UTC(), context.Background()
	_, sqls := openSQLStore(t)
	for name, s := range map[string]LeasedStore{"memory": NewMemoryStore(), "sql": sqls} {
		addPendingAt(t, s, "d-negdur", now.Add(-time.Minute))
		if _, err := s.ClaimDueDeliveries(ctx, now, 1, -time.Second); err == nil || !strings.Contains(err.Error(), "leasePeriod") {
			t.Fatalf("%s: err = %v, want leasePeriod error", name, err)
		}
	}
}

func TestClaimLeaseZeroKeepsDefault(t *testing.T) {
	now, ctx := time.Now().UTC(), context.Background()
	want := now.Add(30 * time.Second)
	_, sqls := openSQLStore(t)
	for name, s := range map[string]LeasedStore{"memory": NewMemoryStore(), "sql": sqls} {
		addPendingAt(t, s, "d-negdur", now.Add(-time.Minute))
		got, err := s.ClaimDueDeliveries(ctx, now, 1, 0)
		if err != nil || len(got) != 1 || !got[0].NextAttemptAt.Equal(want) {
			t.Fatalf("%s: got=%+v err=%v want %v", name, got, err, want)
		}
	}
}

func assertDeliveryStatus(t *testing.T, s Store, subID string, want DeliveryStatus, wantErr string) {
	t.Helper()
	list, err := s.ListDeliveries(context.Background(), subID, 10)
	if err != nil || len(list) != 1 || list[0].Status != want || (wantErr != "*" && list[0].LastError != wantErr) {
		t.Errorf("sub %s = %+v, %v; want status=%s err=%q", subID, list, err, want, wantErr)
	}
}

func TestDeadNeverOverwritesSuccess(t *testing.T) {
	eachLeasedStore(t, func(t *testing.T, s LeasedStore) {
		ctx, now := context.Background(), time.Now().Truncate(time.Second)
		d := pendingDelivery("d1", now)
		mustOK(t, s.AddDelivery(ctx, d))
		d.Status, d.NextAttemptAt = StatusSuccess, time.Time{}
		mustOK(t, s.UpdateDelivery(ctx, d))
		d.Status, d.LastError = StatusDead, "attempt budget exhausted"
		mustOK(t, s.UpdateDelivery(ctx, d))
		assertDeliveryStatus(t, s, "s", StatusSuccess, "")

		d.SubscriberID, d.ID, d.Status = "s2", "d2", StatusPending
		mustOK(t, s.AddDelivery(ctx, d))
		d.Status = StatusDead
		mustOK(t, s.UpdateDelivery(ctx, d))
		d.Status, d.LastError = StatusSuccess, ""
		mustOK(t, s.UpdateDelivery(ctx, d))
		assertDeliveryStatus(t, s, "s2", StatusSuccess, "*")

		d.SubscriberID, d.ID, d.Status = "s3", "d3", StatusPending
		mustOK(t, s.AddDelivery(ctx, d))
		d.Status, d.LastError = StatusDead, "attempt budget exhausted"
		mustOK(t, s.UpdateDelivery(ctx, d))
		for _, late := range []DeliveryStatus{StatusPending, StatusFailed} {
			d.Status, d.LastError = late, "stale retry"
			mustOK(t, s.UpdateDelivery(ctx, d))
			assertDeliveryStatus(t, s, "s3", StatusDead, "*")
		}
	})
}

func TestFallbackTickReachesMaxAttempts(t *testing.T) {
	eachLeasedStore(t, func(t *testing.T, inner LeasedStore) {
		var posts atomic.Int32
		srv := statusServer(t, http.StatusInternalServerError, &posts)
		const maxAttempts = 3
		mgr := New(storeOnly{inner}, Options{MaxAttempts: maxAttempts, Backoff: []time.Duration{0}, PollInterval: time.Hour, AllowPrivateNetworks: true})
		clock := time.Now().UTC().Truncate(time.Second)
		mgr.nowFn = func() time.Time { return clock }
		ctx := context.Background()
		_, err := mgr.Subscribe(ctx, Subscriber{ID: "sub1", URL: srv.URL, Secret: "s", Events: []string{"*"}})
		mustOK(t, err)
		if ids, err := mgr.Publish(ctx, "evt", []byte(`{}`)); err != nil || ids != 1 {
			t.Fatalf("publish: %v (%d)", err, ids)
		}
		for range 2 * maxAttempts {
			clock = clock.Add(time.Second)
			mgr.tick(ctx)
		}
		all, err := inner.ListDeliveries(ctx, "", 10)
		if err != nil || len(all) != 1 || posts.Load() != maxAttempts || all[0].Status != StatusDead || all[0].Attempts != maxAttempts {
			t.Fatalf("posts=%d deliveries=%+v err=%v", posts.Load(), all, err)
		}
	})
}

func TestSQLStore_ClaimDueDeliveriesIsExclusive(t *testing.T) {
	_, store := openSQLStore(t)
	ctx, now := context.Background(), time.Now()
	addPendingAt(t, store, "d1", now.Add(-time.Second))
	a, err := store.ClaimDueDeliveries(ctx, now, 10, 30*time.Second)
	mustOK(t, err)
	b, err := store.ClaimDueDeliveries(ctx, now, 10, 30*time.Second)
	mustOK(t, err)
	if len(a)+len(b) != 1 {
		t.Fatalf("exclusive claim broken: A=%d B=%d", len(a), len(b))
	}
}

func TestSQLStore_LeasedRowBecomesClaimableAgainAfterLeaseExpires(t *testing.T) {
	_, store := openSQLStore(t)
	ctx, now := context.Background(), time.Now()
	addPendingAt(t, store, "d2", now.Add(-time.Second))
	if got, err := store.ClaimDueDeliveries(ctx, now, 10, 100*time.Millisecond); err != nil || len(got) != 1 {
		t.Fatalf("first claim: %v %d", err, len(got))
	}
	if got2, _ := store.ClaimDueDeliveries(ctx, now, 10, 100*time.Millisecond); len(got2) != 0 {
		t.Fatalf("second claim inside lease got %d", len(got2))
	}
	if got3, err := store.ClaimDueDeliveries(ctx, now.Add(500*time.Millisecond), 10, 30*time.Second); err != nil || len(got3) != 1 {
		t.Fatalf("post-expiry claim: %v %d", err, len(got3))
	}
}

func TestMemoryStore_ClaimDueDeliveriesIsExclusive(t *testing.T) {
	store, ctx, now := NewMemoryStore(), context.Background(), time.Now()
	addPendingAt(t, store, "d", now.Add(-time.Second))
	a, _ := store.ClaimDueDeliveries(ctx, now, 10, 30*time.Second)
	b, _ := store.ClaimDueDeliveries(ctx, now, 10, 30*time.Second)
	if len(a)+len(b) != 1 {
		t.Fatalf("exclusive claim broken: A=%d B=%d", len(a), len(b))
	}
}

func TestLeaseOutlivesClientTimeout(t *testing.T) {
	eachLeasedStore(t, func(t *testing.T, store LeasedStore) {
		ctx, clock := context.Background(), time.Now().UTC().Truncate(time.Second)
		rt := &slowReceiverRT{clock: &clock, step: 20 * time.Second, byID: map[string]int{}}
		var logs safeLogBuf
		opts := Options{
			LeasePeriod: 10 * time.Second, PollInterval: time.Hour, AllowPrivateNetworks: true,
			HTTPClient: &http.Client{Timeout: 30 * time.Second, Transport: rt}, Logger: logs.logf,
		}
		first, second := New(store, opts), New(store, opts)
		first.nowFn, second.nowFn = rt.now, rt.now
		rt.hookAt, rt.hook = 1, func() { second.tick(ctx) }
		_, err := first.Subscribe(ctx, Subscriber{ID: "sub1", URL: "https://receiver.example/hook", Secret: "s", Events: []string{"*"}})
		mustOK(t, err)
		_, err = first.Publish(ctx, "evt", []byte(`{}`))
		mustOK(t, err)
		first.tick(ctx)
		if rt.n != 1 || first.opts.LeasePeriod != time.Minute || !strings.Contains(logs.String(), "LeasePeriod") {
			t.Errorf("n=%d lease=%s logs=%q", rt.n, first.opts.LeasePeriod, logs.String())
		}
	})
}

func TestLeaseLongerThanClientTimeoutKept(t *testing.T) {
	for _, tc := range []struct {
		name           string
		lease, timeout time.Duration
	}{
		{"lease past the timeout", 15 * time.Second, 10 * time.Second},
		{"no client timeout", 5 * time.Second, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logged bool
			m := New(NewMemoryStore(), Options{
				LeasePeriod: tc.lease, AllowPrivateNetworks: true, HTTPClient: &http.Client{Timeout: tc.timeout},
				Logger: func(string, ...any) { logged = true },
			})
			if m.opts.LeasePeriod != tc.lease || logged {
				t.Errorf("LeasePeriod = %s (logged %v), want %s untouched", m.opts.LeasePeriod, logged, tc.lease)
			}
		})
	}
	for _, lease := range []time.Duration{5 * time.Second, 10 * time.Second} {
		if m := New(NewMemoryStore(), Options{LeasePeriod: lease, Logger: func(string, ...any) {}}); m.opts.LeasePeriod != 20*time.Second {
			t.Errorf("lease %s under default 10s client timeout = %s, want 20s", lease, m.opts.LeasePeriod)
		}
	}
}

func TestNewRaisesShortLeaseOnlyForLeasedStore(t *testing.T) {
	client := &http.Client{Timeout: 10 * time.Second}
	var leasedLogs, plainLogs safeLogBuf
	m := New(NewMemoryStore(), Options{LeasePeriod: 5 * time.Second, HTTPClient: client, Logger: leasedLogs.logf})
	if m.opts.LeasePeriod <= client.Timeout || !strings.Contains(leasedLogs.String(), "raised") {
		t.Fatalf("LeasedStore: lease=%s logs=%q", m.opts.LeasePeriod, leasedLogs.String())
	}
	m2 := New(unleasedStore{}, Options{LeasePeriod: 5 * time.Second, HTTPClient: client, Logger: plainLogs.logf})
	if m2.opts.LeasePeriod != 5*time.Second || plainLogs.String() != "" {
		t.Fatalf("plain store: lease=%s logs=%q", m2.opts.LeasePeriod, plainLogs.String())
	}
}

func TestUnknownLeaseIsNotTooShort(t *testing.T) {
	m := New(NewMemoryStore(), Options{LeasePeriod: time.Minute})
	if m.leaseTooShort(Delivery{}) {
		t.Fatal("claim with no lease refused as too short")
	}
	if !m.leaseTooShort(Delivery{claimedUntil: time.Now().Add(time.Second)}) {
		t.Fatal("lease 1s from expiry was started")
	}
}

type deadlineStore struct {
	*MemoryStore
	mu    sync.Mutex
	calls map[string]bool
}

func (s *deadlineStore) note(name string, ctx context.Context) {
	_, ok := ctx.Deadline()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls[name] = ok
}
func (s *deadlineStore) UpdateDelivery(ctx context.Context, d Delivery) error {
	s.note("update", ctx)
	return s.MemoryStore.UpdateDelivery(ctx, d)
}
func (s *deadlineStore) releaseClaim(ctx context.Context, d Delivery, now time.Time) error {
	s.note("release", ctx)
	return s.MemoryStore.releaseClaim(ctx, d, now)
}

func TestSettleWritesAreBounded(t *testing.T) {
	store := &deadlineStore{MemoryStore: NewMemoryStore(), calls: map[string]bool{}}
	m := New(store, Options{})
	m.saveDelivery(Delivery{ID: "d1", Status: StatusSuccess})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m.releaseClaims(ctx, store, []Delivery{{ID: "d2"}})
	for _, name := range []string{"update", "release"} {
		if bounded, ran := store.calls[name]; !ran || !bounded {
			t.Errorf("%s: ran=%v bounded=%v", name, ran, bounded)
		}
	}
}

func TestStaleRetryKeepsLiveLease(t *testing.T) {
	eachLeasedStore(t, func(t *testing.T, s LeasedStore) {
		ctx, now := context.Background(), time.Now().UTC().Truncate(time.Second)
		addPendingAt(t, s, "d1", now)
		a := claimOne(t, s, now)
		b := claimOne(t, s, now.Add(2*time.Minute))
		a.Status, a.LastError, a.NextAttemptAt, a.UpdatedAt = StatusPending, "http 500", now.Add(2*time.Minute+10*time.Second), now.Add(2*time.Minute)
		mustOK(t, s.UpdateDelivery(ctx, a))
		got, err := s.ClaimDueDeliveries(ctx, now.Add(2*time.Minute+20*time.Second), 10, time.Minute)
		if err != nil || len(got) != 0 {
			t.Fatalf("third worker claimed inside B's lease: %+v, %v", got, err)
		}
		b.Status, b.LastError, b.NextAttemptAt = StatusPending, "http 502", now.Add(4*time.Minute)
		mustOK(t, s.UpdateDelivery(ctx, b))
		list, err := s.ListDeliveries(ctx, "s", 10)
		if err != nil || len(list) != 1 || list[0].LastError != "http 502" || !list[0].NextAttemptAt.Equal(now.Add(4*time.Minute)) {
			t.Fatalf("live claimant retry = %+v, %v", list, err)
		}
	})
}

func TestStaleDeadSettleKeepsReplay(t *testing.T) {
	eachLeasedStore(t, func(t *testing.T, s LeasedStore) {
		ctx, now := context.Background(), time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
		addPendingAt(t, s, "d1", now)
		a := claimOne(t, s, now)
		b := claimOne(t, s, now.Add(2*time.Minute))
		b.Status, b.LastError = StatusDead, "attempt budget exhausted"
		mustOK(t, s.UpdateDelivery(ctx, b))
		assertDeliveryStatus(t, s, "s", StatusDead, "*")
		mustOK(t, s.(ReplayableStore).ResetDelivery(ctx, "d1"))
		a.Status, a.LastError = StatusDead, "http 500"
		mustOK(t, s.UpdateDelivery(ctx, a))
		if list, err := s.ListDeliveries(ctx, "s", 10); err != nil || len(list) != 1 || list[0].Status != StatusPending || list[0].LastError != "" || list[0].Attempts != 0 {
			t.Fatalf("replayed delivery = %+v, %v", list, err)
		}
	})
}

func TestStaleSuccessLandsOverDeadLetter(t *testing.T) {
	eachLeasedStore(t, func(t *testing.T, s LeasedStore) {
		ctx, now := context.Background(), time.Now().UTC().Truncate(time.Second)
		addPendingAt(t, s, "d1", now)
		a := claimOne(t, s, now)
		b := claimOne(t, s, now.Add(2*time.Minute))
		b.Status, b.LastError = StatusDead, "attempt budget exhausted"
		mustOK(t, s.UpdateDelivery(ctx, b))
		a.Status, a.LastError, a.NextAttemptAt = StatusSuccess, "", time.Time{}
		mustOK(t, s.UpdateDelivery(ctx, a))
		assertDeliveryStatus(t, s, "s", StatusSuccess, "*")
	})
}

func TestStaleSettleRecreatesNoReapedRow(t *testing.T) {
	eachLeasedStore(t, func(t *testing.T, s LeasedStore) {
		ctx, now := context.Background(), time.Now().UTC().Truncate(time.Second)
		addPendingAt(t, s, "d1", now)
		a := claimOne(t, s, now)
		done := a
		done.Status, done.NextAttemptAt = StatusSuccess, time.Time{}
		mustOK(t, s.UpdateDelivery(ctx, done))
		if n, err := s.(RetentionSweeper).ReapTerminalBefore(ctx, now.Add(time.Hour)); err != nil || n != 1 {
			t.Fatalf("reap = %d, %v", n, err)
		}
		for _, st := range []DeliveryStatus{StatusPending, StatusDead} {
			stale := a
			stale.Status, stale.LastError, stale.NextAttemptAt = st, "http 500", now.Add(time.Minute)
			mustOK(t, s.UpdateDelivery(ctx, stale))
			if list, err := s.ListDeliveries(ctx, "", 10); err != nil || len(list) != 0 {
				t.Fatalf("stale %s recreated reaped row: %+v, %v", st, list, err)
			}
		}
	})
}

func TestResetAndReapTouchOnlyTheirRowsOnEveryStore(t *testing.T) {
	eachLeasedStore(t, func(t *testing.T, s LeasedStore) {
		ctx, old := context.Background(), time.Now().UTC().Add(-time.Hour)
		for id, st := range map[string]DeliveryStatus{"live": StatusPending, "sent": StatusSuccess, "dead": StatusDead} {
			mustOK(t, s.AddDelivery(ctx, Delivery{
				ID: id, SubscriberID: "s", Event: "e", Payload: []byte(`{}`), Status: st, Attempts: 2,
				NextAttemptAt: old.Add(24 * time.Hour), CreatedAt: old, UpdatedAt: old,
			}))
		}
		mustOK(t, s.(ReplayableStore).ResetDelivery(ctx, "live"))
		if got, _ := listDelivery(s, "live"); got.ID == "" || got.Attempts != 2 {
			t.Errorf("ResetDelivery changed pending row: %+v", got)
		}
		_, err := s.(RetentionSweeper).ReapTerminalBefore(ctx, time.Now())
		mustOK(t, err)
		if dead, _ := listDelivery(s, "dead"); dead.ID == "" {
			t.Error("retention reaped dead delivery")
		}
		if sent, _ := listDelivery(s, "sent"); sent.ID != "" {
			t.Error("retention kept old success delivery")
		}
	})
}

func TestClaimConsumesOneAttemptOnEveryStore(t *testing.T) {
	eachLeasedStore(t, func(t *testing.T, s LeasedStore) {
		ctx, now := context.Background(), time.Now().UTC()
		addPendingAt(t, s, "d1", now.Add(-time.Second))
		claimed, err := s.ClaimDueDeliveries(ctx, now, 10, time.Minute)
		if err != nil || len(claimed) != 1 || claimed[0].Attempts != 1 {
			t.Fatalf("claim = %+v, %v", claimed, err)
		}
		if ds, _ := s.ListDeliveries(ctx, "s", 10); len(ds) != 1 || ds[0].Attempts != 1 {
			t.Errorf("stored row did not record attempt: %+v", ds)
		}
	})
}

func TestStopMidPOSTRefundsTheAttempt(t *testing.T) {
	started, release := make(chan struct{}, 1), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)

	store := NewMemoryStore()
	mgr := New(store, Options{MaxAttempts: 1, Backoff: []time.Duration{0}, PollInterval: 5 * time.Millisecond, HTTPClient: &http.Client{Timeout: 30 * time.Second}, AllowPrivateNetworks: true})
	ctx := context.Background()
	sub, err := mgr.Subscribe(ctx, Subscriber{URL: srv.URL, Secret: "x"})
	mustOK(t, err)
	_, err = mgr.Publish(ctx, "x", []byte("{}"))
	mustOK(t, err)
	mgr.Start()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("delivery never sent")
	}
	mustOK(t, mgr.Stop(ctx))
	ds, err := store.ListDeliveries(ctx, sub.ID, 10)
	if err != nil || len(ds) != 1 || ds[0].Status != StatusPending || ds[0].Attempts != 0 || mgr.FailuresTotal() != 0 {
		t.Fatalf("after stop: deliveries=%+v err=%v failures=%d", ds, err, mgr.FailuresTotal())
	}
}

func runClaimWorker(ctx context.Context, s *SQLStore, now time.Time, start <-chan struct{}) (ids, errs []string) {
	<-start
	for empty := 0; empty < 2; {
		if ctx.Err() != nil {
			return ids, append(errs, ctx.Err().Error())
		}
		batch, err := s.ClaimDueDeliveries(ctx, now, 5, time.Minute)
		switch {
		case err != nil:
			errs = append(errs, err.Error())
			time.Sleep(2 * time.Millisecond)
		case len(batch) == 0:
			empty++
		default:
			empty = 0
			ids = append(ids, deliveryIDs(batch)...)
		}
	}
	return ids, errs
}

func TestSQLiteClaimConcurrentNoBusy(t *testing.T) {
	dsn := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "webhook.db")) + "?_busy_timeout=5000&_journal_mode=WAL&_txlock=deferred"
	db, err := sql.Open("sqlite3", dsn)
	mustOK(t, err)
	db.SetMaxOpenConns(8)
	t.Cleanup(func() { _ = db.Close() })
	s := openPlaintext(t, db)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	now := time.Now().UTC().Truncate(time.Second)
	const rows, workers = 200, 4
	for i := range rows {
		addPendingAt(t, s, fmt.Sprintf("d%03d", i), now)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	claims, errs := make([][]string, workers), make([][]string, workers)
	for w := range workers {
		wg.Add(1)
		go func() { defer wg.Done(); claims[w], errs[w] = runClaimWorker(ctx, s, now, start) }()
	}
	close(start)
	wg.Wait()

	var failures []string
	seen := map[string]int{}
	for w := range workers {
		failures = append(failures, errs[w]...)
		for _, id := range claims[w] {
			seen[id]++
		}
	}
	if len(failures) > 0 {
		t.Errorf("%d claim errors from concurrent workers: %q", len(failures), failures[:min(len(failures), 5)])
	}
	if len(seen) != rows {
		t.Errorf("claimed %d distinct deliveries, want %d", len(seen), rows)
	}
	for id, n := range seen {
		if n != 1 {
			t.Errorf("delivery %s claimed %d times, want 1", id, n)
		}
	}
}

type plainFlakyStore struct {
	Store
	fails atomic.Int32
}

func (s *plainFlakyStore) GetSubscriber(ctx context.Context, id string) (*Subscriber, error) {
	if s.fails.Add(1) == 1 {
		return nil, errors.New("transient lookup failure")
	}
	return s.Store.GetSubscriber(ctx, id)
}

type leasedFlakyStore struct {
	*MemoryStore
	fails atomic.Int32
}

func (s *leasedFlakyStore) GetSubscriber(ctx context.Context, id string) (*Subscriber, error) {
	if s.fails.Add(1) == 1 {
		return nil, errors.New("transient lookup failure")
	}
	return s.MemoryStore.GetSubscriber(ctx, id)
}

type cancelRT struct{ fails atomic.Int32 }

func (c *cancelRT) RoundTrip(r *http.Request) (*http.Response, error) {
	if c.fails.Add(1) == 1 {
		return nil, context.Canceled
	}
	return http.DefaultTransport.RoundTrip(r)
}

func TestTransientLookupKeepsDeliveryRetryable(t *testing.T) {
	for _, tc := range []struct {
		name   string
		store  Store
		client *http.Client
	}{
		{"plain tick path", &plainFlakyStore{Store: storeOnly{NewMemoryStore()}}, nil},
		{"leased claim path", &leasedFlakyStore{MemoryStore: NewMemoryStore()}, nil},
		{"cancel during HTTP attempt", NewMemoryStore(), &http.Client{Transport: &cancelRT{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			srv := okServer(t, &hits)
			mgr := New(tc.store, Options{MaxAttempts: 5, Backoff: []time.Duration{0}, PollInterval: time.Hour, AllowPrivateNetworks: true, HTTPClient: tc.client})
			ctx := context.Background()
			_, err := mgr.Subscribe(ctx, Subscriber{URL: srv.URL, Secret: "testsecret", Events: []string{"**"}})
			mustOK(t, err)
			_, err = mgr.Publish(ctx, "order.created", []byte(`{"id":1}`))
			mustOK(t, err)
			mgr.tick(ctx)
			due, err := tc.store.ListDeliveries(ctx, "", 10)
			if err != nil || len(due) != 1 || due[0].Status == StatusDead {
				t.Fatalf("first tick = %+v, %v; must stay retryable", due, err)
			}
			mgr.tick(ctx)
			after, err := tc.store.ListDeliveries(ctx, "", 10)
			if err != nil || len(after) != 1 || hits.Load() != 1 || after[0].Status != StatusSuccess {
				t.Fatalf("recovery tick = hits:%d deliveries:%+v err:%v", hits.Load(), after, err)
			}
		})
	}
}

func TestStaleSettleCannotResurrectDelivered(t *testing.T) {
	ctx, lease := context.Background(), 50*time.Millisecond
	_, sqls := openSQLStore(t)
	for name, store := range map[string]LeasedStore{"SQLStore": sqls, "MemoryStore": NewMemoryStore()} {
		t.Run(name, func(t *testing.T) {
			now := time.Now().UTC()
			addPendingAt(t, store, "d1", now.Add(-time.Second))
			a, err := store.ClaimDueDeliveries(ctx, now, 1, lease)
			if err != nil || len(a) != 1 {
				t.Fatalf("claim A: %v (%d)", err, len(a))
			}
			b, err := store.ClaimDueDeliveries(ctx, now.Add(2*lease), 1, lease)
			if err != nil || len(b) != 1 || b[0].ID != a[0].ID {
				t.Fatalf("claim B: %v (%d)", err, len(b))
			}
			delivered := b[0]
			delivered.Attempts++
			delivered.Status, delivered.NextAttemptAt = StatusSuccess, time.Time{}
			mustOK(t, store.UpdateDelivery(ctx, delivered))
			stale := a[0]
			stale.Attempts++
			stale.Status, stale.LastError, stale.NextAttemptAt = StatusPending, "stale worker failure", time.Now().Add(time.Minute)
			mustOK(t, store.UpdateDelivery(ctx, stale))
			assertDeliveryStatus(t, store, "s", StatusSuccess, "*")
		})
	}
}

func TestDeliveryLookupErrorPrivacy(t *testing.T) {
	store := &leasedFlakyStore{MemoryStore: NewMemoryStore()}
	mgr := New(store, Options{AllowPrivateNetworks: true})
	ctx := t.Context()
	sub, err := mgr.Subscribe(ctx, Subscriber{URL: "https://receiver.example", Secret: "fixture"})
	mustOK(t, err)
	_, err = mgr.Publish(ctx, "orders.created", []byte("{}"))
	mustOK(t, err)
	mgr.tick(ctx)
	assertDeliveryStatus(t, store, sub.ID, StatusPending, "subscriber lookup failed")
}

func TestInvalidStoredRequestClearsPreviousResponse(t *testing.T) {
	ctx, store := t.Context(), NewMemoryStore()
	mgr := New(store, Options{MaxAttempts: 3})
	mustOK(t, store.AddSubscriber(ctx, Subscriber{ID: "sub", Active: true, URL: "https://receiver.example/%zz"}))
	mustOK(t, store.AddDelivery(ctx, Delivery{
		ID: "delivery", SubscriberID: "sub", Status: StatusPending, Attempts: 1,
		ResponseStatus: http.StatusBadGateway, ResponseBody: "previous response",
	}))
	mgr.tick(ctx)
	got, err := store.GetDelivery(ctx, "delivery")
	if err != nil || got == nil || got.LastError != "invalid webhook request" || got.ResponseStatus != 0 || got.ResponseBody != "" {
		t.Fatalf("unexpected request failure: %+v, %v", got, err)
	}
	if got.Status != StatusPending || got.Attempts != 2 || got.NextAttemptAt.IsZero() {
		t.Errorf("expected scheduled retry: %+v", got)
	}
}
