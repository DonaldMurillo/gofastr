package webhook

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

// eachScopedStore runs body against the memory, sqlite and postgres stores,
// the SQL ones opened WithSQLScoping.
func eachScopedStore(t *testing.T, body func(t *testing.T, s ScopedStore)) {
	t.Helper()
	stores := []struct {
		name string
		open func(t *testing.T) ScopedStore
	}{
		{"memory", func(*testing.T) ScopedStore { return NewMemoryStore() }},
		{"sqlite", func(t *testing.T) ScopedStore { return openScopedSQLite(t) }},
		{"postgres", func(t *testing.T) ScopedStore {
			s, err := NewSQLStore(pgtest.DB(t), WithSQLAllowPlaintext(), WithSQLScoping())
			if err != nil {
				t.Fatalf("NewSQLStore: %v", err)
			}
			return s
		}},
	}
	for _, tc := range stores {
		t.Run(tc.name, func(t *testing.T) { body(t, tc.open(t)) })
	}
}

func openScopedSQLite(t *testing.T) *SQLStore {
	t.Helper()
	db := scopeTestDB(t)
	s, err := NewSQLStore(db, WithSQLAllowPlaintext(), WithSQLScoping())
	if err != nil {
		t.Fatalf("NewSQLStore: %v", err)
	}
	return s
}

func scopeTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

var scopeMatrix = []Scope{
	{},
	{Owner: "a"},
	{Owner: "b"},
	{Tenant: "t1"},
	{Tenant: "t2"},
	{Owner: "a", Tenant: "t1"},
	{Owner: "a", Tenant: "t2"},
	{Owner: "b", Tenant: "t1"},
}

func TestScopeAdmits(t *testing.T) {
	cases := []struct {
		sub, ev Scope
		want    bool
	}{
		{Scope{}, Scope{}, true},
		{Scope{}, Scope{Owner: "a", Tenant: "t1"}, true},
		{Scope{Tenant: "t1"}, Scope{Tenant: "t1"}, true},
		{Scope{Tenant: "t1"}, Scope{Owner: "a", Tenant: "t1"}, true},
		{Scope{Tenant: "t1"}, Scope{Tenant: "t2"}, false},
		{Scope{Tenant: "t1"}, Scope{Owner: "a"}, false},
		{Scope{Tenant: "t1"}, Scope{}, false},
		{Scope{Owner: "a"}, Scope{Owner: "a"}, true},
		{Scope{Owner: "a"}, Scope{Owner: "a", Tenant: "t1"}, true},
		{Scope{Owner: "a"}, Scope{Owner: "b"}, false},
		{Scope{Owner: "a"}, Scope{}, false},
		{Scope{Owner: "a"}, Scope{Tenant: "t1"}, false},
		{Scope{Owner: "a", Tenant: "t1"}, Scope{Owner: "a", Tenant: "t1"}, true},
		{Scope{Owner: "a", Tenant: "t1"}, Scope{Owner: "a", Tenant: "t2"}, false},
		{Scope{Owner: "a", Tenant: "t1"}, Scope{Owner: "a"}, false},
		{Scope{Owner: "a", Tenant: "t1"}, Scope{Tenant: "t1"}, false},
	}
	for _, c := range cases {
		if got := c.sub.Admits(c.ev); got != c.want {
			t.Errorf("%+v.Admits(%+v) = %v, want %v", c.sub, c.ev, got, c.want)
		}
	}
}

// Every store answers SubscribersAdmitting and SubscribersIn with exactly
// the subscribers Scope.Admits and scope equality pick, so the SQL predicate
// and the Go rule never drift.
func TestScopedQueriesMatchAdmitsOnEveryStore(t *testing.T) {
	eachScopedStore(t, func(t *testing.T, s ScopedStore) {
		ctx := context.Background()
		for i, sc := range scopeMatrix {
			sub := Subscriber{ID: string(rune('a' + i)), URL: "https://example.com/h", Secret: "x",
				Events: []string{"*"}, Active: true, Owner: sc.Owner, Tenant: sc.Tenant}
			if err := s.AddSubscriber(ctx, sub); err != nil {
				t.Fatalf("AddSubscriber %+v: %v", sc, err)
			}
		}
		for _, ev := range scopeMatrix {
			var want []string
			for i, sc := range scopeMatrix {
				if sc.Admits(ev) {
					want = append(want, string(rune('a'+i)))
				}
			}
			got, err := s.SubscribersAdmitting(ctx, ev)
			if err != nil {
				t.Fatal(err)
			}
			if ids := subscriberIDs(got); !slices.Equal(ids, want) {
				t.Errorf("SubscribersAdmitting(%+v) = %v, want %v", ev, ids, want)
			}
		}
		for i, sc := range scopeMatrix {
			got, err := s.SubscribersIn(ctx, sc)
			if err != nil {
				t.Fatal(err)
			}
			if ids := subscriberIDs(got); !slices.Equal(ids, []string{string(rune('a' + i))}) {
				t.Errorf("SubscribersIn(%+v) = %v", sc, ids)
			}
			if got[0].Scope() != sc {
				t.Errorf("SubscribersIn(%+v) read back scope %+v", sc, got[0].Scope())
			}
		}
	})
}

func subscriberIDs(subs []Subscriber) []string {
	out := []string{}
	for _, s := range subs {
		out = append(out, s.ID)
	}
	return out
}

// A stored subscriber keeps its scope: storing another scope under its id is
// ErrScopeChange on every store and leaves the row as it was.
func TestSubscriberNeverChangesScopeOnEveryStore(t *testing.T) {
	eachScopedStore(t, func(t *testing.T, s ScopedStore) {
		ctx := context.Background()
		orig := Subscriber{ID: "s1", URL: "https://a.example/h", Secret: "x", Events: []string{"*"}, Active: true, Owner: "a"}
		if err := s.AddSubscriber(ctx, orig); err != nil {
			t.Fatal(err)
		}
		for _, other := range []Scope{{}, {Owner: "b"}, {Owner: "a", Tenant: "t1"}, {Tenant: "t1"}} {
			hijack := orig
			hijack.URL = "https://evil.example/h"
			hijack.Owner, hijack.Tenant = other.Owner, other.Tenant
			if err := s.AddSubscriber(ctx, hijack); !errors.Is(err, ErrScopeChange) {
				t.Errorf("AddSubscriber as %+v = %v, want ErrScopeChange", other, err)
			}
		}
		got, err := s.GetSubscriber(ctx, "s1")
		if err != nil || got == nil {
			t.Fatalf("GetSubscriber = %v, %v", got, err)
		}
		if got.URL != orig.URL || got.Scope() != orig.Scope() {
			t.Errorf("stored subscriber = %+v, want the original", got)
		}
		same := orig
		same.URL = "https://a.example/new"
		if err := s.AddSubscriber(ctx, same); err != nil {
			t.Errorf("same-scope update = %v", err)
		}
	})
}

// Scoping is opt-in: a default Manager refuses scoped subscribers and the
// scoped methods, and a default SQLStore adds no scope columns.
func TestScopingIsOffByDefault(t *testing.T) {
	ctx := context.Background()
	m := New(NewMemoryStore(), Options{})
	if _, err := m.Subscribe(ctx, Subscriber{URL: "https://example.com/h", Secret: "x", Owner: "a"}); !errors.Is(err, errScopingOff) {
		t.Errorf("Subscribe with Owner = %v, want errScopingOff", err)
	}
	if _, err := m.Subscribe(ctx, Subscriber{URL: "https://example.com/h", Secret: "x", Tenant: "t"}); !errors.Is(err, errScopingOff) {
		t.Errorf("Subscribe with Tenant = %v, want errScopingOff", err)
	}
	if _, err := m.SubscribersIn(ctx, Scope{Owner: "a"}); !errors.Is(err, errScopingOff) {
		t.Errorf("SubscribersIn = %v, want errScopingOff", err)
	}
	if _, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, Subscriber{URL: "https://example.com/h", Secret: "x"}); !errors.Is(err, errScopingOff) {
		t.Errorf("SubscribeIn = %v, want errScopingOff", err)
	}

	db := scopeTestDB(t)
	s, err := NewSQLStore(db, WithSQLAllowPlaintext())
	if err != nil {
		t.Fatal(err)
	}
	if s.ScopingEnabled() || hasScopeColumns(db, "webhook_subscribers") {
		t.Error("a default SQLStore added the scope columns")
	}
	defer func() {
		if recover() == nil {
			t.Error("New with Scoped over an unscoped SQLStore did not panic")
		}
	}()
	New(s, Options{Scoped: true})
}

// A table once opened WithSQLScoping is read scoped by every later open, so
// dropping the option cannot turn owner subscribers into global ones.
func TestScopedTableStaysScopedWithoutTheOption(t *testing.T) {
	ctx := context.Background()
	db := scopeTestDB(t)
	first, err := NewSQLStore(db, WithSQLAllowPlaintext(), WithSQLScoping())
	if err != nil {
		t.Fatal(err)
	}
	if err := first.AddSubscriber(ctx, Subscriber{ID: "u", URL: "https://example.com/h", Secret: "x",
		Events: []string{"*"}, Active: true, Owner: "a"}); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewSQLStore(db, WithSQLAllowPlaintext())
	if err != nil {
		t.Fatal(err)
	}
	m := New(reopened, Options{})
	if n, err := m.Publish(ctx, "order.created", []byte(`{}`)); err != nil || n != 0 {
		t.Errorf("unscoped Publish over a scoped table queued %d (%v), want 0: the owner subscriber leaked to global", n, err)
	}
	if n, err := m.PublishFor(ctx, "a", "order.created", []byte(`{}`)); err != nil || n != 1 {
		t.Errorf("PublishFor owner a queued %d (%v), want 1", n, err)
	}
}

// PublishScoped queues only for the active subscribers whose scope admits
// the event, and each delivery belongs to the event's owner.
func TestPublishScopedReachesOnlyAdmittedSubscribers(t *testing.T) {
	eachScopedStore(t, func(t *testing.T, s ScopedStore) {
		ctx := context.Background()
		m := New(s, Options{Scoped: true})
		for i, sc := range scopeMatrix {
			if _, err := m.SubscribeIn(ctx, sc, Subscriber{ID: string(rune('a' + i)), URL: "https://example.com/h", Secret: "x"}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, Subscriber{ID: "paused", URL: "https://example.com/h", Secret: "x", Paused: true}); err != nil {
			t.Fatal(err)
		}
		for _, ev := range scopeMatrix {
			before := map[string]int{}
			for i := range scopeMatrix {
				ds, _ := s.ListDeliveries(ctx, string(rune('a'+i)), 0)
				before[string(rune('a'+i))] = len(ds)
			}
			n, err := m.PublishScoped(ctx, ev, "order.created", []byte(`{}`))
			if err != nil {
				t.Fatal(err)
			}
			want := 0
			for i, sc := range scopeMatrix {
				id := string(rune('a' + i))
				ds, _ := s.ListDeliveries(ctx, id, 0)
				got := len(ds) - before[id]
				if sc.Admits(ev) {
					want++
					if got != 1 {
						t.Errorf("event %+v: subscriber %+v got %d deliveries, want 1", ev, sc, got)
					} else if ds[0].Owner != ev.Owner {
						t.Errorf("event %+v: delivery owner %q", ev, ds[0].Owner)
					}
				} else if got != 0 {
					t.Errorf("event %+v leaked to subscriber %+v", ev, sc)
				}
			}
			if n != want {
				t.Errorf("PublishScoped(%+v) = %d, want %d", ev, n, want)
			}
		}
		if ds, _ := s.ListDeliveries(ctx, "paused", 0); len(ds) != 0 {
			t.Errorf("paused subscriber got %d deliveries", len(ds))
		}
	})
}

// The bridge publishes a CRUD event under the owner and tenant it stamps.
func TestBridgeRecordsEventTenant(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	mgr := New(store, Options{Scoped: true})
	tenantSub, err := mgr.SubscribeIn(ctx, Scope{Tenant: "t1"}, Subscriber{URL: "https://example.com/h", Secret: "s"})
	if err != nil {
		t.Fatal(err)
	}
	otherSub, err := mgr.SubscribeIn(ctx, Scope{Tenant: "t2"}, Subscriber{URL: "https://example.com/h", Secret: "s"})
	if err != nil {
		t.Fatal(err)
	}
	bus := event.NewEventBus()
	defer BridgeWithOptions(bus, mgr, nil, WithBridgeProjector(func(_ context.Context, ev event.Event) (event.Event, bool) {
		return ev, true
	}))()
	_ = bus.Emit(ctx, event.Event{Type: event.EntityCreated, Data: map[string]any{
		event.DataKeyOwnerID: "u1", event.DataKeyTenantID: "t1", "record": map[string]any{"id": 1},
	}})
	if ds, _ := store.ListDeliveries(ctx, tenantSub.ID, 0); len(ds) != 1 || ds[0].Owner != "u1" {
		t.Errorf("tenant t1 subscriber deliveries = %+v, want one owned by u1", ds)
	}
	if ds, _ := store.ListDeliveries(ctx, otherSub.ID, 0); len(ds) != 0 {
		t.Errorf("tenant t2 subscriber got tenant t1's event")
	}
}
