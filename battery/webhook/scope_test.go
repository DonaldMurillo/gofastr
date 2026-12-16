package webhook

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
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
	return sqltest.OpenMemory(t)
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
		{Scope{Owner: "a"}, Scope{Owner: "a", Tenant: "t1"}, false},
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
	if has, err := hasScopeColumns(ctx, db, "webhook_subscribers"); s.ScopingEnabled() || has || err != nil {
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
			if _, err := m.Subscribe(ctx, Subscriber{ID: string(rune('a' + i)), URL: "https://example.com/h", Secret: "x",
				Owner: sc.Owner, Tenant: sc.Tenant}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, Subscriber{ID: "paused", URL: "https://example.com/h", Secret: "x", Paused: true}); err != nil {
			t.Fatal(err)
		}
		for _, ev := range scopeMatrix {
			checkPublishScopedEvent(t, ctx, s, m, ev)
		}
		if ds, _ := s.ListDeliveries(ctx, "paused", 0); len(ds) != 0 {
			t.Errorf("paused subscriber got %d deliveries", len(ds))
		}
	})
}

func checkPublishScopedEvent(t *testing.T, ctx context.Context, s ScopedStore, m *Manager, ev Scope) {
	t.Helper()
	seen := make(map[string]map[string]bool, len(scopeMatrix))
	for i := range scopeMatrix {
		id := string(rune('a' + i))
		seen[id] = deliveryIDSet(ctx, s, id)
	}
	n, err := m.PublishScoped(ctx, ev, "order.created", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	want := 0
	for i, sc := range scopeMatrix {
		id := string(rune('a' + i))
		added := addedDeliveries(ctx, s, id, seen[id])
		if sc.Admits(ev) {
			want++
			assertAdmittedDelivery(t, ev, sc, added)
		} else if len(added) != 0 {
			t.Errorf("event %+v leaked to subscriber %+v", ev, sc)
		}
	}
	if n != want {
		t.Errorf("PublishScoped(%+v) = %d, want %d", ev, n, want)
	}
}

func deliveryIDSet(ctx context.Context, s ScopedStore, id string) map[string]bool {
	ds, _ := s.ListDeliveries(ctx, id, 0)
	ids := make(map[string]bool, len(ds))
	for _, d := range ds {
		ids[d.ID] = true
	}
	return ids
}

func addedDeliveries(ctx context.Context, s ScopedStore, id string, seen map[string]bool) []Delivery {
	ds, _ := s.ListDeliveries(ctx, id, 0)
	var added []Delivery
	for _, d := range ds {
		if !seen[d.ID] {
			added = append(added, d)
		}
	}
	return added
}

func assertAdmittedDelivery(t *testing.T, ev, sc Scope, added []Delivery) {
	t.Helper()
	if len(added) != 1 {
		t.Errorf("event %+v: subscriber %+v got %d deliveries, want 1", ev, sc, len(added))
		return
	}
	if added[0].Owner != ev.Owner {
		t.Errorf("event %+v: delivery owner %q", ev, added[0].Owner)
	}
}

// The bridge publishes a CRUD event under the owner and tenant it stamps,
// and to owner and tenant subscribers only through a projector: the stored
// record it carries holds fields a user may not read.
func TestBridgeRecordsEventTenant(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	mgr := New(store, Options{Scoped: true})
	global, err := mgr.Subscribe(ctx, Subscriber{URL: "https://example.com/h", Secret: "s"})
	if err != nil {
		t.Fatal(err)
	}
	tenantSub, err := mgr.SubscribeIn(ctx, Scope{Tenant: "t1"}, Subscriber{URL: "https://example.com/h", Secret: "s"})
	if err != nil {
		t.Fatal(err)
	}
	ownerSub, err := mgr.SubscribeIn(ctx, Scope{Owner: "u1", Tenant: "t1"}, Subscriber{URL: "https://example.com/h", Secret: "s"})
	if err != nil {
		t.Fatal(err)
	}
	emit := func(bus *event.EventBus) {
		_ = bus.Emit(ctx, event.Event{Type: event.EntityCreated, Data: map[string]any{
			event.DataKeyOwnerID: "u1", event.DataKeyTenantID: "t1", "record": map[string]any{"id": 1, "secretNote": "x"},
		}})
	}
	plain := event.NewEventBus()
	defer Bridge(plain, mgr)()
	emit(plain)
	if ds, _ := store.ListDeliveries(ctx, global.ID, 0); len(ds) != 1 || ds[0].Owner != "u1" {
		t.Errorf("global subscriber deliveries = %+v, want one owned by u1", ds)
	}
	for _, sub := range []Subscriber{tenantSub, ownerSub} {
		if ds, _ := store.ListDeliveries(ctx, sub.ID, 0); len(ds) != 0 {
			t.Errorf("scoped subscriber %+v got the stored record through a bridge with no projector", sub.Scope())
		}
	}
	projected := event.NewEventBus()
	defer BridgeWithOptions(projected, mgr, nil, WithBridgeProjector(func(_ context.Context, ev event.Event) (event.Event, bool) {
		return ev, true
	}))()
	emit(projected)
	for _, sub := range []Subscriber{tenantSub, ownerSub} {
		if ds, _ := store.ListDeliveries(ctx, sub.ID, 0); len(ds) != 1 || ds[0].Owner != "u1" {
			t.Errorf("scoped subscriber %+v deliveries = %+v, want one owned by u1", sub.Scope(), ds)
		}
	}
}

// PublishScopedFunc gives each owner or tenant subscriber the payload its
// function answers, skips one it refuses or answers with a payload that is
// not JSON or too large, and still delivers to the rest; it asks for every
// payload before it queues the first delivery.
func TestPublishScopedFuncSkipsOnlyTheRefusedSubscriber(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	m := New(store, Options{Scoped: true})
	ev := Scope{Owner: "a", Tenant: "t1"}
	ids := map[string]string{}
	for _, name := range []string{"global", "tenant", "refused", "notjson", "huge"} {
		sc := ev
		switch name {
		case "global":
			sc = Scope{}
		case "tenant":
			sc = Scope{Tenant: "t1"}
		}
		sub, err := m.Subscribe(ctx, Subscriber{ID: name, URL: "https://example.com/h", Secret: "x", Owner: sc.Owner, Tenant: sc.Tenant})
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = sub.ID
	}
	huge := []byte(`"` + strings.Repeat("x", MaxPayloadBytes) + `"`)
	n, err := m.PublishScopedFunc(ctx, ev, "order.created", []byte(`{"app":1}`), func(s Subscriber) ([]byte, bool) {
		if ds, _ := store.ListDeliveries(ctx, "global", 0); len(ds) != 0 {
			t.Error("a delivery was queued before every scoped payload was settled")
		}
		switch s.ID {
		case "tenant":
			return []byte(`{"view":"tenant"}`), true
		case "notjson":
			return []byte(`{`), true
		case "huge":
			return huge, true
		}
		return nil, false
	})
	if err != nil || n != 2 {
		t.Fatalf("PublishScopedFunc = %d, %v; want 2 deliveries", n, err)
	}
	want := map[string]string{"global": `{"app":1}`, "tenant": `{"view":"tenant"}`}
	for name, id := range ids {
		ds, _ := store.ListDeliveries(ctx, id, 0)
		switch body, ok := want[name]; {
		case ok && (len(ds) != 1 || string(ds[0].Payload) != body):
			t.Errorf("%s deliveries = %+v, want one carrying %s", name, ds, body)
		case !ok && len(ds) != 0:
			t.Errorf("%s got a delivery it should have been skipped for", name)
		}
	}
	if n, err := m.PublishScoped(ctx, ev, "order.created", nil); err != nil || n != 5 {
		t.Errorf("PublishScoped with a nil payload = %d, %v; want every admitted subscriber (5)", n, err)
	}
}
