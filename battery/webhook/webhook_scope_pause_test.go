package webhook

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func TestScopeAdmits(t *testing.T) {
	for _, c := range []struct {
		sub, ev Scope
		want    bool
	}{
		{Scope{}, Scope{}, true}, {Scope{}, Scope{Owner: "a", Tenant: "t1"}, true},
		{Scope{Tenant: "t1"}, Scope{Tenant: "t1"}, true}, {Scope{Tenant: "t1"}, Scope{Owner: "a", Tenant: "t1"}, true},
		{Scope{Tenant: "t1"}, Scope{Tenant: "t2"}, false}, {Scope{Tenant: "t1"}, Scope{Owner: "a"}, false},
		{Scope{Tenant: "t1"}, Scope{}, false}, {Scope{Owner: "a"}, Scope{Owner: "a"}, true},
		{Scope{Owner: "a"}, Scope{Owner: "a", Tenant: "t1"}, false}, {Scope{Owner: "a"}, Scope{Owner: "b"}, false},
		{Scope{Owner: "a"}, Scope{}, false}, {Scope{Owner: "a"}, Scope{Tenant: "t1"}, false},
		{Scope{Owner: "a", Tenant: "t1"}, Scope{Owner: "a", Tenant: "t1"}, true}, {Scope{Owner: "a", Tenant: "t1"}, Scope{Owner: "a", Tenant: "t2"}, false},
		{Scope{Owner: "a", Tenant: "t1"}, Scope{Owner: "a"}, false}, {Scope{Owner: "a", Tenant: "t1"}, Scope{Tenant: "t1"}, false},
	} {
		if got := c.sub.Admits(c.ev); got != c.want {
			t.Errorf("%+v.Admits(%+v) = %v, want %v", c.sub, c.ev, got, c.want)
		}
	}
}

func expectedAdmittingIDs(ev Scope) []string {
	var want []string
	for i, sc := range scopeMatrix {
		if sc.Admits(ev) {
			want = append(want, string(rune('a'+i)))
		}
	}
	return want
}

func checkScopedQueriesMatchAdmits(t *testing.T, s ScopedStore) {
	t.Helper()
	ctx := context.Background()
	for i, sc := range scopeMatrix {
		mustOK(t, s.AddSubscriber(ctx, Subscriber{ID: string(rune('a' + i)), URL: "https://example.com/h", Secret: "x", Events: []string{"*"}, Active: true, Owner: sc.Owner, Tenant: sc.Tenant}))
	}
	for _, ev := range scopeMatrix {
		want := expectedAdmittingIDs(ev)
		if got, err := s.SubscribersAdmitting(ctx, ev); err != nil || !slices.Equal(subscriberIDs(got), want) {
			t.Errorf("SubscribersAdmitting(%+v) = %v, %v; want %v", ev, subscriberIDs(got), err, want)
		}
	}
	for i, sc := range scopeMatrix {
		if got, err := s.SubscribersIn(ctx, sc); err != nil || !slices.Equal(subscriberIDs(got), []string{string(rune('a' + i))}) || got[0].Scope() != sc {
			t.Errorf("SubscribersIn(%+v) = %+v, %v", sc, got, err)
		}
	}
}

func TestScopedQueriesMatchAdmitsOnEveryStore(t *testing.T) {
	eachScopedStore(t, checkScopedQueriesMatchAdmits)
}

func TestSubscriberNeverChangesScopeOnEveryStore(t *testing.T) {
	eachScopedStore(t, func(t *testing.T, s ScopedStore) {
		ctx := context.Background()
		orig := Subscriber{ID: "s1", URL: "https://a.example/h", Secret: "x", Events: []string{"*"}, Active: true, Owner: "a"}
		mustOK(t, s.AddSubscriber(ctx, orig))
		for _, other := range []Scope{{}, {Owner: "b"}, {Owner: "a", Tenant: "t1"}, {Tenant: "t1"}} {
			hijack := orig
			hijack.URL, hijack.Owner, hijack.Tenant = "https://evil.example/h", other.Owner, other.Tenant
			if err := s.AddSubscriber(ctx, hijack); !errors.Is(err, ErrScopeChange) {
				t.Errorf("AddSubscriber as %+v = %v, want ErrScopeChange", other, err)
			}
		}
		if got, err := s.GetSubscriber(ctx, "s1"); err != nil || got == nil || got.URL != orig.URL || got.Scope() != orig.Scope() {
			t.Fatalf("stored = %+v, %v", got, err)
		}
		same := orig
		same.URL = "https://a.example/new"
		mustOK(t, s.AddSubscriber(ctx, same))
	})
}

func TestScopingIsOffByDefault(t *testing.T) {
	ctx := context.Background()
	m := New(NewMemoryStore(), Options{})
	if _, err := m.Subscribe(ctx, Subscriber{URL: "https://example.com/h", Secret: "x", Owner: "a"}); !errors.Is(err, errScopingOff) {
		t.Errorf("Subscribe Owner = %v", err)
	}
	if _, err := m.Subscribe(ctx, Subscriber{URL: "https://example.com/h", Secret: "x", Tenant: "t"}); !errors.Is(err, errScopingOff) {
		t.Errorf("Subscribe Tenant = %v", err)
	}
	if _, err := m.SubscribersIn(ctx, Scope{Owner: "a"}); !errors.Is(err, errScopingOff) {
		t.Errorf("SubscribersIn = %v", err)
	}
	if _, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, Subscriber{URL: "https://example.com/h", Secret: "x"}); !errors.Is(err, errScopingOff) {
		t.Errorf("SubscribeIn = %v", err)
	}
	db, s := openSQLStore(t)
	if has, err := hasScopeColumns(ctx, db, "webhook_subscribers"); s.ScopingEnabled() || has || err != nil {
		t.Error("default SQLStore added scope columns")
	}
	defer func() {
		if recover() == nil {
			t.Error("New(Scoped) over unscoped SQLStore did not panic")
		}
	}()
	New(s, Options{Scoped: true})
}

func TestScopedTableStaysScopedWithoutTheOption(t *testing.T) {
	ctx := context.Background()
	db := sqltest.OpenMemory(t)
	first, err := NewSQLStore(db, WithSQLAllowPlaintext(), WithSQLScoping())
	mustOK(t, err)
	mustOK(t, first.AddSubscriber(ctx, Subscriber{ID: "u", URL: "https://example.com/h", Secret: "x", Events: []string{"*"}, Active: true, Owner: "a"}))
	m := New(openPlaintext(t, db), Options{})
	if n, err := m.Publish(ctx, "order.created", []byte(`{}`)); err != nil || n != 0 {
		t.Errorf("unscoped Publish = %d, %v", n, err)
	}
	if n, err := m.PublishFor(ctx, "a", "order.created", []byte(`{}`)); err != nil || n != 1 {
		t.Errorf("PublishFor = %d, %v", n, err)
	}
}

func TestPublishScopedReachesOnlyAdmittedSubscribers(t *testing.T) {
	eachScopedStore(t, func(t *testing.T, s ScopedStore) {
		ctx := context.Background()
		m := New(s, Options{Scoped: true})
		for i, sc := range scopeMatrix {
			_, err := m.Subscribe(ctx, Subscriber{ID: string(rune('a' + i)), URL: "https://example.com/h", Secret: "x", Owner: sc.Owner, Tenant: sc.Tenant})
			mustOK(t, err)
		}
		_, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, Subscriber{ID: "paused", URL: "https://example.com/h", Secret: "x", Paused: true})
		mustOK(t, err)
		for _, ev := range scopeMatrix {
			checkPublishScopedEvent(t, ctx, s, m, ev)
		}
		if ds, _ := s.ListDeliveries(ctx, "paused", 0); len(ds) != 0 {
			t.Errorf("paused got %d deliveries", len(ds))
		}
	})
}

func checkPublishScopedEvent(t *testing.T, ctx context.Context, s ScopedStore, m *Manager, ev Scope) {
	t.Helper()
	seen := make(map[string]map[string]bool, len(scopeMatrix))
	for i := range scopeMatrix {
		id := string(rune('a' + i))
		ds, _ := s.ListDeliveries(ctx, id, 0)
		mset := make(map[string]bool, len(ds))
		for _, d := range ds {
			mset[d.ID] = true
		}
		seen[id] = mset
	}
	n, err := m.PublishScoped(ctx, ev, "order.created", []byte(`{}`))
	mustOK(t, err)
	want := 0
	for i, sc := range scopeMatrix {
		id := string(rune('a' + i))
		added := addedDeliveries(ctx, s, id, seen[id])
		if sc.Admits(ev) {
			want++
			if len(added) != 1 || added[0].Owner != ev.Owner {
				t.Errorf("event %+v sub %+v added=%+v", ev, sc, added)
			}
		} else if len(added) != 0 {
			t.Errorf("event %+v leaked to %+v", ev, sc)
		}
	}
	if n != want {
		t.Errorf("PublishScoped(%+v) = %d, want %d", ev, n, want)
	}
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

func TestBridgeRecordsEventTenant(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	mgr := New(store, Options{Scoped: true})
	global, err := mgr.Subscribe(ctx, Subscriber{URL: "https://example.com/h", Secret: "s"})
	mustOK(t, err)
	tenantSub, err := mgr.SubscribeIn(ctx, Scope{Tenant: "t1"}, Subscriber{URL: "https://example.com/h", Secret: "s"})
	mustOK(t, err)
	ownerSub, err := mgr.SubscribeIn(ctx, Scope{Owner: "u1", Tenant: "t1"}, Subscriber{URL: "https://example.com/h", Secret: "s"})
	mustOK(t, err)
	emit := func(bus *event.EventBus) {
		_ = bus.Emit(ctx, event.Event{Type: event.EntityCreated, Data: map[string]any{
			event.DataKeyOwnerID: "u1", event.DataKeyTenantID: "t1", "record": map[string]any{"id": 1, "secretNote": "x"},
		}})
	}
	plain := event.NewEventBus()
	defer Bridge(plain, mgr)()
	emit(plain)
	if ds, _ := store.ListDeliveries(ctx, global.ID, 0); len(ds) != 1 || ds[0].Owner != "u1" {
		t.Errorf("global = %+v", ds)
	}
	for _, sub := range []Subscriber{tenantSub, ownerSub} {
		if ds, _ := store.ListDeliveries(ctx, sub.ID, 0); len(ds) != 0 {
			t.Errorf("unprojected scoped %+v received delivery", sub.Scope())
		}
	}
	projected := event.NewEventBus()
	defer BridgeWithOptions(projected, mgr, nil, WithBridgeProjector(func(_ context.Context, ev event.Event) (event.Event, bool) { return ev, true }))()
	emit(projected)
	for _, sub := range []Subscriber{tenantSub, ownerSub} {
		if ds, _ := store.ListDeliveries(ctx, sub.ID, 0); len(ds) != 1 || ds[0].Owner != "u1" {
			t.Errorf("projected scoped %+v = %+v", sub.Scope(), ds)
		}
	}
}

func assertScopedFuncDeliveries(t *testing.T, store Store, scopes map[string]Scope, want map[string]string) {
	t.Helper()
	ctx := context.Background()
	for name := range scopes {
		ds, _ := store.ListDeliveries(ctx, name, 0)
		body, ok := want[name]
		if ok && (len(ds) != 1 || string(ds[0].Payload) != body) {
			t.Errorf("%s deliveries = %+v", name, ds)
		}
		if !ok && len(ds) != 0 {
			t.Errorf("%s should be skipped", name)
		}
	}
}

func TestPublishScopedFuncSkipsOnlyTheRefusedSubscriber(t *testing.T) {
	ctx, store := context.Background(), NewMemoryStore()
	m := New(store, Options{Scoped: true})
	ev := Scope{Owner: "a", Tenant: "t1"}
	scopes := map[string]Scope{"global": {}, "tenant": {Tenant: "t1"}, "refused": ev, "notjson": ev, "huge": ev}
	for name, sc := range scopes {
		_, err := m.Subscribe(ctx, Subscriber{ID: name, URL: "https://example.com/h", Secret: "x", Owner: sc.Owner, Tenant: sc.Tenant})
		mustOK(t, err)
	}
	huge := []byte(`"` + strings.Repeat("x", MaxPayloadBytes) + `"`)
	payloads := map[string][]byte{"tenant": []byte(`{"view":"tenant"}`), "notjson": []byte(`{`), "huge": huge}
	n, err := m.PublishScopedFunc(ctx, ev, "order.created", []byte(`{"app":1}`), func(s Subscriber) ([]byte, bool) {
		if ds, _ := store.ListDeliveries(ctx, "global", 0); len(ds) != 0 {
			t.Error("queued before all scoped payloads settled")
		}
		body, ok := payloads[s.ID]
		return body, ok
	})
	if err != nil || n != 2 {
		t.Fatalf("PublishScopedFunc = %d, %v", n, err)
	}
	assertScopedFuncDeliveries(t, store, scopes, map[string]string{"global": `{"app":1}`, "tenant": `{"view":"tenant"}`})
	if n, err := m.PublishScoped(ctx, ev, "order.created", nil); err != nil || n != 5 {
		t.Errorf("nil payload = %d, %v", n, err)
	}
}

func assertUnstorableScopeRefused(t *testing.T, m *Manager, bad Scope) {
	t.Helper()
	ctx := context.Background()
	if _, err := OwnerScope(bad.Owner+"x", bad.Tenant); bad.Tenant != "" && err == nil {
		t.Errorf("OwnerScope accepted %q", bad.Tenant)
	}
	if _, err := m.SubscribeIn(ctx, bad, Subscriber{URL: "https://example.com/h", Secret: "x"}); err == nil {
		t.Errorf("SubscribeIn accepted %+v", bad)
	}
	if _, err := m.Subscribe(ctx, Subscriber{URL: "https://example.com/h", Secret: "x", Owner: bad.Owner, Tenant: bad.Tenant}); err == nil {
		t.Errorf("Subscribe accepted %+v", bad)
	}
	if _, err := m.PublishScoped(ctx, bad, "order.created", []byte(`{}`)); err == nil {
		t.Errorf("PublishScoped accepted %+v", bad)
	}
}

func TestScopeConstructorsAndValidation(t *testing.T) {
	if _, err := OwnerScope("", "t1"); !errors.Is(err, ErrGlobalScope) {
		t.Errorf("OwnerScope('') = %v", err)
	}
	if _, err := TenantScope(""); !errors.Is(err, ErrGlobalScope) {
		t.Errorf("TenantScope('') = %v", err)
	}
	if s, err := OwnerScope("u", "t"); err != nil || s != (Scope{Owner: "u", Tenant: "t"}) {
		t.Errorf("OwnerScope = %+v, %v", s, err)
	}
	if s, err := TenantScope("t"); err != nil || s != (Scope{Tenant: "t"}) {
		t.Errorf("TenantScope = %+v, %v", s, err)
	}
	m := New(NewMemoryStore(), Options{Scoped: true})
	for _, bad := range []Scope{{Owner: "a\x00"}, {Owner: "a", Tenant: "t\x00"}, {Tenant: "\xff"}} {
		assertUnstorableScopeRefused(t, m, bad)
	}
	if subs, _ := m.Subscribers(context.Background()); len(subs) != 0 {
		t.Errorf("stored %d unstorable subscribers", len(subs))
	}
}

func TestUnscopedSQLStoreRefusesScopedSubscriber(t *testing.T) {
	ctx := context.Background()
	_, s := openSQLStore(t)
	for _, sc := range []Scope{{Owner: "a"}, {Tenant: "t1"}} {
		sub := Subscriber{ID: "s-" + sc.Owner + sc.Tenant, URL: "https://example.com/h", Secret: "x", Events: []string{"*"}, Active: true, Owner: sc.Owner, Tenant: sc.Tenant}
		if err := s.AddSubscriber(ctx, sub); !errors.Is(err, errScopingOff) {
			t.Errorf("AddSubscriber %+v = %v", sc, err)
		}
		if got, _ := s.GetSubscriber(ctx, sub.ID); got != nil {
			t.Errorf("wrote unscoped row for %+v", sc)
		}
	}
}

func TestScopeColumnProbeFailsClosed(t *testing.T) {
	db, _ := openSQLStore(t)
	if has, err := hasScopeColumns(context.Background(), db, "webhook_subscribers"); has || err != nil {
		t.Fatalf("probe = %v, %v", has, err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := hasScopeColumns(cancelled, db, "webhook_subscribers"); err == nil {
		t.Error("cancelled probe succeeded")
	}
	_ = db.Close()
	if _, err := hasScopeColumns(context.Background(), db, "webhook_subscribers"); err == nil {
		t.Error("closed DB probe succeeded")
	}
}

func TestScopedSubscriberExportImportRoundTrip(t *testing.T) {
	ctx, codec, src := context.Background(), testCodec(t), sqltest.OpenMemory(t)
	store, err := NewSQLStore(src, WithSQLSecretCodec(codec), WithSQLScoping())
	mustOK(t, err)
	m := New(store, Options{Scoped: true})
	sub, err := m.SubscribeIn(ctx, Scope{Owner: "u1", Tenant: "t1"}, Subscriber{
		URL: "https://example.com/h", Secret: "round-trip-old", Events: []string{"order.*"}, Auth: Auth{Kind: AuthBearer, Token: "round-trip-token"},
	})
	mustOK(t, err)
	sub, err = m.RotateSecret(ctx, sub.ID, "round-trip-secret", time.Hour)
	mustOK(t, err)
	dir := t.TempDir()
	mustOK(t, framework.NewApp(framework.WithDB(src)).ExportData(ctx, dir))
	raw, err := os.ReadFile(filepath.Join(dir, "webhook_subscribers.ndjson"))
	mustOK(t, err)
	for _, clear := range []string{"round-trip-secret", "round-trip-token", "round-trip-old"} {
		if strings.Contains(string(raw), clear) {
			t.Errorf("export carries %q in clear", clear)
		}
	}
	dst := sqltest.OpenMemory(t)
	fresh, err := NewSQLStore(dst, WithSQLSecretCodec(codec), WithSQLScoping())
	mustOK(t, err)
	mustOK(t, framework.NewApp(framework.WithDB(dst)).ImportData(ctx, dir))
	got, err := fresh.GetSubscriber(ctx, sub.ID)
	if err != nil || got == nil || got.Secret != "round-trip-secret" || got.Auth.Token != "round-trip-token" ||
		got.PreviousSecret != "round-trip-old" || got.PreviousSecretUntil.Sub(sub.PreviousSecretUntil).Abs() > time.Second ||
		got.Revision != 2 || got.Scope() != sub.Scope() || got.URL != sub.URL || !got.Active {
		t.Errorf("imported = %+v, %v", got, err)
	}
}

func runScopedSSRFGuardCase(t *testing.T, srvURL string, hits *atomic.Int32, client *http.Client) {
	t.Helper()
	hits.Store(0)
	ctx, store := context.Background(), NewMemoryStore()
	m := New(store, Options{Scoped: true, AllowPrivateNetworks: true, AllowPlaintextAuth: true, HTTPClient: client, Logger: func(string, ...any) {}})
	user := Scope{Owner: "u1"}
	if _, err := m.SubscribeIn(ctx, user, Subscriber{URL: srvURL, Secret: "x"}); err == nil {
		t.Error("SubscribeIn accepted loopback")
	}
	_, err := m.Subscribe(ctx, Subscriber{ID: "app", URL: srvURL, Secret: "x"})
	mustOK(t, err)
	mustOK(t, store.AddSubscriber(ctx, Subscriber{ID: "user", URL: srvURL, Secret: "x", Events: []string{"*"}, Active: true, Owner: user.Owner}))
	mustOK(t, store.AddSubscriber(ctx, Subscriber{ID: "user-cred", URL: srvURL, Secret: "x", Events: []string{"*"}, Active: true, Owner: user.Owner, Auth: Auth{Kind: AuthBearer, Token: "t"}}))
	if n, err := m.PublishScoped(ctx, user, "order.created", []byte(`{}`)); err != nil || n != 3 {
		t.Fatalf("PublishScoped = %d, %v", n, err)
	}
	for _, id := range []string{"app", "user", "user-cred"} {
		ds, _ := store.ListDeliveries(ctx, id, 0)
		m.attempt(ctx, ds[0])
	}
	if hits.Load() != 1 {
		t.Errorf("hits = %d, want 1", hits.Load())
	}
	for _, id := range []string{"user", "user-cred"} {
		if ds, _ := store.ListDeliveries(ctx, id, 0); ds[0].Status == StatusSuccess {
			t.Errorf("%s reached loopback", id)
		}
	}
	if ds, _ := store.ListDeliveries(ctx, "app", 0); ds[0].Status != StatusSuccess {
		t.Errorf("app delivery = %s (%s)", ds[0].Status, ds[0].LastError)
	}
}

func TestScopedSubscribersKeepSSRFGuard(t *testing.T) {
	var hits atomic.Int32
	srv := okServer(t, &hits)
	t.Run("default-client", func(t *testing.T) { runScopedSSRFGuardCase(t, srv.URL, &hits, nil) })
	t.Run("custom-client", func(t *testing.T) { runScopedSSRFGuardCase(t, srv.URL, &hits, &http.Client{}) })
}

func TestDialRefusalHidesTheAddress(t *testing.T) {
	srv := okServer(t, nil)
	for _, custom := range []bool{false, true} {
		t.Run(map[bool]string{false: "default-client", true: "custom-client"}[custom], func(t *testing.T) {
			ctx, store := context.Background(), NewMemoryStore()
			opts := Options{Scoped: true, Logger: func(string, ...any) {}}
			if custom {
				opts.HTTPClient = &http.Client{}
			}
			m := New(store, opts)
			mustOK(t, store.AddSubscriber(ctx, Subscriber{ID: "user", URL: srv.URL, Secret: "x", Events: []string{"*"}, Active: true, Owner: "u1"}))
			_, err := m.PublishScoped(ctx, Scope{Owner: "u1"}, "order.created", []byte(`{}`))
			mustOK(t, err)
			ds, _ := store.ListDeliveries(ctx, "user", 0)
			m.attempt(ctx, ds[0])
			ds, _ = store.ListDeliveries(ctx, "user", 0)
			if ds[0].Status == StatusSuccess || ds[0].LastError != internalTargetRefusal || strings.Contains(ds[0].LastError, "127.0.0.1") {
				t.Fatalf("unexpected delivery state: %+v", ds[0])
			}
		})
	}
}

func TestOutboundMemoryStoreOwnsRecords(t *testing.T) {
	ctx, m := context.Background(), NewMemoryStore()
	events := []string{"a"}
	_ = m.AddSubscriber(ctx, Subscriber{ID: "s", Events: events})
	events[0] = "b"
	s, _ := m.GetSubscriber(ctx, "s")
	if s.Events[0] != "a" {
		t.Error("input aliases Events")
	}
	s.Events[0] = "c"
	if s, _ = m.GetSubscriber(ctx, "s"); s.Events[0] != "a" {
		t.Error("output aliases Events")
	}
	p := []byte("ok")
	_ = m.AddDelivery(ctx, Delivery{ID: "d", Payload: p})
	p[0] = 'X'
	ds, _ := m.ListDeliveries(ctx, "", 1)
	if string(ds[0].Payload) != "ok" {
		t.Error("input aliases Payload")
	}
	ds[0].Payload[0] = 'Y'
	if ds, _ = m.ListDeliveries(ctx, "", 1); string(ds[0].Payload) != "ok" {
		t.Error("output aliases Payload")
	}
}

func TestScopedMethodsRefuseOtherScopes(t *testing.T) {
	eachScopedStore(t, func(t *testing.T, s ScopedStore) {
		ctx := context.Background()
		m := New(s, Options{Scoped: true})
		alice := Scope{Owner: "alice", Tenant: "t1"}
		sub, err := m.SubscribeIn(ctx, alice, Subscriber{URL: "https://example.com/h", Secret: "x"})
		mustOK(t, err)
		_, err = m.PublishScoped(ctx, alice, "order.created", []byte(`{}`))
		mustOK(t, err)
		ds, err := m.DeliveriesIn(ctx, alice, sub.ID, 0)
		if err != nil || len(ds) != 1 {
			t.Fatalf("own DeliveriesIn = %v, %v", ds, err)
		}
		checkScopeRefusals(t, ctx, m, s, alice, sub, ds[0].ID)
	})
}

func checkScopeRefusals(t *testing.T, ctx context.Context, m *Manager, s ScopedStore, alice Scope, sub Subscriber, dID string) {
	t.Helper()
	for _, other := range []Scope{{Owner: "bob", Tenant: "t1"}, {Owner: "alice"}, {Tenant: "t1"}, {Owner: "alice", Tenant: "t2"}} {
		assertScopeDenied(t, ctx, m, other, sub, dID, ErrNotFound)
		if list, err := m.SubscribersIn(ctx, other); err != nil || len(list) != 0 {
			t.Errorf("SubscribersIn(%+v) = %v, %v", other, list, err)
		}
	}
	assertScopeDenied(t, ctx, m, Scope{}, sub, dID, ErrGlobalScope)
	if _, err := m.SubscribersIn(ctx, Scope{}); !errors.Is(err, ErrGlobalScope) {
		t.Errorf("global SubscribersIn = %v", err)
	}
	if _, err := m.SubscribeIn(ctx, Scope{}, Subscriber{ID: "app-hook", URL: "https://example.com/h", Secret: "x"}); !errors.Is(err, ErrGlobalScope) {
		t.Errorf("global SubscribeIn = %v", err)
	}
	if got, _ := s.GetSubscriber(ctx, "app-hook"); got != nil {
		t.Error("global SubscribeIn stored subscriber")
	}
	for _, id := range []string{"x\x00y", sub.ID + "\x00"} {
		if _, err := m.SubscriberIn(ctx, alice, id); !errors.Is(err, ErrNotFound) {
			t.Errorf("SubscriberIn(%q) = %v", id, err)
		}
		if _, err := m.DeliveryIn(ctx, alice, id); !errors.Is(err, ErrNotFound) {
			t.Errorf("DeliveryIn(%q) = %v", id, err)
		}
	}
	if got, err := m.SubscriberIn(ctx, alice, sub.ID); err != nil || got.URL != "https://example.com/h" {
		t.Errorf("alice subscriber changed: %+v, %v", got, err)
	}
	mustOK(t, m.UnsubscribeIn(ctx, alice, sub.ID))
}

func assertScopeDenied(t *testing.T, ctx context.Context, m *Manager, sc Scope, sub Subscriber, dID string, want error) {
	t.Helper()
	hijack := sub
	hijack.URL = "https://evil.example/h"
	checks := map[string]error{}
	_, checks["SubscriberIn"] = m.SubscriberIn(ctx, sc, sub.ID)
	_, checks["DeliveriesIn"] = m.DeliveriesIn(ctx, sc, sub.ID, 0)
	_, checks["DeliveryIn"] = m.DeliveryIn(ctx, sc, dID)
	checks["ReplayIn"] = m.ReplayIn(ctx, sc, dID)
	checks["UnsubscribeIn"] = m.UnsubscribeIn(ctx, sc, sub.ID)
	_, checks["SubscribeIn"] = m.SubscribeIn(ctx, sc, hijack)
	for op, err := range checks {
		if !errors.Is(err, want) {
			t.Errorf("%s(%+v) = %v, want %v", op, sc, err, want)
		}
	}
}

func TestEraseRemovesOwnedSubscribers(t *testing.T) {
	db := sqltest.OpenMemory(t)
	store, err := NewSQLStore(db, WithSQLSecretCodec(testCodec(t)), WithSQLScoping(), WithSQLSubscribersTable("hooks"))
	mustOK(t, err)
	ctx := context.Background()
	m := New(store, Options{Scoped: true})
	victim, err := m.SubscribeIn(ctx, Scope{Owner: "victim"}, Subscriber{URL: "https://example.com/v", Secret: "victim-secret", Auth: Auth{Kind: AuthBearer, Token: "victim-token"}})
	mustOK(t, err)
	bystander, err := m.SubscribeIn(ctx, Scope{Owner: "bystander"}, Subscriber{URL: "https://example.com/b", Secret: "x"})
	mustOK(t, err)
	app := framework.NewApp(framework.WithDB(db))
	if n := exportLines(t, app, "webhook_subscribers-hooks"); n != 2 {
		t.Errorf("export holds %d, want 2", n)
	}
	dir := t.TempDir()
	mustOK(t, app.ExportData(ctx, dir))
	raw, err := os.ReadFile(filepath.Join(dir, "webhook_subscribers-hooks.ndjson"))
	mustOK(t, err)
	for _, secret := range []string{"victim-secret", "victim-token"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("export carries %q", secret)
		}
	}
	_, err = app.EraseUserData(ctx, "victim")
	mustOK(t, err)
	if got, _ := store.GetSubscriber(ctx, victim.ID); got != nil {
		t.Error("victim survived erasure")
	}
	if got, _ := store.GetSubscriber(ctx, bystander.ID); got == nil {
		t.Error("bystander erased")
	}
}

func TestRecordOutcomeOnEveryStore(t *testing.T) {
	eachScopedStore(t, func(t *testing.T, s ScopedStore) {
		fc := s.(FailureCounter)
		ctx := context.Background()
		mustOK(t, s.AddSubscriber(ctx, Subscriber{ID: "f1", URL: "https://example.com/h", Secret: "x", Events: []string{"*"}, Active: true}))
		step := func(dead, wantPaused bool, wantRun int) {
			t.Helper()
			paused, err := fc.RecordOutcome(ctx, "f1", dead, 3)
			got, _ := s.GetSubscriber(ctx, "f1")
			if err != nil || paused != wantPaused || got.ConsecutiveFailures != wantRun {
				t.Fatalf("RecordOutcome(%v) = paused=%v run=%d err=%v, want %v/%d", dead, paused, got.ConsecutiveFailures, err, wantPaused, wantRun)
			}
		}
		step(true, false, 1)
		step(true, false, 2)
		step(false, false, 0)
		step(true, false, 1)
		step(true, false, 2)
		step(true, true, 3)
		if got, _ := s.GetSubscriber(ctx, "f1"); got.Active || !got.Paused {
			t.Errorf("after pause = %+v", got)
		}
		step(true, false, 3)
		step(false, false, 3)
		if paused, _ := fc.RecordOutcome(ctx, "missing", true, 3); paused {
			t.Error("unknown id paused")
		}
	})
}

func TestAutoPauseAfterDeadDeliveries(t *testing.T) {
	var hits atomic.Int32
	srv := statusServer(t, http.StatusInternalServerError, &hits)
	var mu sync.Mutex
	var announced []Subscriber
	m := New(NewMemoryStore(), Options{
		AllowPrivateNetworks: true, MaxAttempts: 1, AutoPauseAfter: 2, Logger: func(string, ...any) {},
		OnAutoPause: func(_ context.Context, s Subscriber) { mu.Lock(); announced = append(announced, s); mu.Unlock() },
	})
	ctx := context.Background()
	sub, err := m.Subscribe(ctx, Subscriber{URL: srv.URL, Secret: "x"})
	mustOK(t, err)
	for range 3 {
		_, err = m.Publish(ctx, "order.paid", []byte(`{}`))
		mustOK(t, err)
		m.tick(ctx)
	}
	if got, _ := m.store.GetSubscriber(ctx, sub.ID); got.Active || got.ConsecutiveFailures != 2 || hits.Load() != 2 {
		t.Errorf("got active=%v run=%d hits=%d", got.Active, got.ConsecutiveFailures, hits.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(announced) != 1 || announced[0].ID != sub.ID || announced[0].Active {
		t.Errorf("OnAutoPause = %+v", announced)
	}
}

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
	mustOK(t, err)
	for _, f := range []bool{true, false, true} {
		fail.Store(f)
		_, _ = m.Publish(ctx, "order.paid", []byte(`{}`))
		m.tick(ctx)
	}
	if got, _ := m.store.GetSubscriber(ctx, sub.ID); !got.Active || got.ConsecutiveFailures != 1 {
		t.Errorf("got active=%v run=%d", got.Active, got.ConsecutiveFailures)
	}
}

func TestAuthorizeScoped(t *testing.T) {
	var hits atomic.Int32
	srv := okServer(t, &hits)
	var allowed, askedGlobal atomic.Bool
	allowed.Store(true)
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
		t.Errorf("panics publish = %d, want 1", n)
	}
	if n, _ := m.PublishScoped(ctx, Scope{Owner: "alice"}, "order.paid", []byte(`{}`)); n != 2 {
		t.Fatalf("alice publish = %d, want 2", n)
	}
	allowed.Store(false)
	if n, _ := m.PublishScoped(ctx, Scope{Owner: "alice"}, "order.paid", []byte(`{}`)); n != 1 {
		t.Errorf("refused publish = %d, want 1", n)
	}
	m.tick(ctx)
	if ds, _ := m.store.ListDeliveries(ctx, user.ID, 0); len(ds) != 1 || ds[0].Status != StatusDead {
		t.Fatalf("alice delivery = %+v", ds)
	}
	if gds, _ := m.store.ListDeliveries(ctx, global.ID, 0); hits.Load() != 3 || len(gds) != 3 || askedGlobal.Load() {
		t.Errorf("hits=%d global=%d askedGlobal=%v", hits.Load(), len(gds), askedGlobal.Load())
	}
}

func TestAutoPauseNeedsAFailureCounter(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("expected panic")
		}
	}()
	New(storeOnly{NewMemoryStore()}, Options{AutoPauseAfter: 3})
}

func TestReadBeforeThePauseCannotUnpause(t *testing.T) {
	eachScopedStore(t, func(t *testing.T, s ScopedStore) {
		ctx := context.Background()
		m := New(s, Options{Scoped: true, AutoPauseAfter: 1})
		sub, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, Subscriber{URL: "https://example.com/h", Secret: "x"})
		mustOK(t, err)
		stale, _ := s.GetSubscriber(ctx, sub.ID)
		if paused, err := s.(FailureCounter).RecordOutcome(ctx, sub.ID, true, 1); err != nil || !paused {
			t.Fatalf("RecordOutcome = %v, %v", paused, err)
		}
		stale.Events = []string{"order.paid"}
		if _, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, *stale); !errors.Is(err, ErrConflict) {
			t.Errorf("stale write = %v, want ErrConflict", err)
		}
		if got, _ := s.GetSubscriber(ctx, sub.ID); got.Active {
			t.Error("stale write resumed subscriber")
		}
	})
}

func TestRacingOutcomesStillPause(t *testing.T) {
	eachScopedStore(t, func(t *testing.T, s ScopedStore) {
		ctx, fc := context.Background(), s.(FailureCounter)
		for i := range 400 {
			id := fmt.Sprintf("race%d", i)
			mustOK(t, s.AddSubscriber(ctx, Subscriber{ID: id, URL: "https://example.com/h", Secret: "x", Events: []string{"*"}, Active: true}))
			var wg sync.WaitGroup
			for _, dead := range []bool{true, false} {
				wg.Go(func() {
					if _, err := fc.RecordOutcome(ctx, id, dead, 1); err != nil {
						t.Error(err)
					}
				})
			}
			wg.Wait()
			if got, _ := s.GetSubscriber(ctx, id); got.Active {
				t.Fatalf("run %d left active", i)
			}
		}
	})
}

type failingSettleStore struct{ *MemoryStore }

func (failingSettleStore) UpdateDeliveryApplied(context.Context, Delivery) (bool, error) {
	return false, errors.New("disk full")
}

func TestOnlyALandedDeadWriteCounts(t *testing.T) {
	ctx, now := context.Background(), time.Now()
	setup := func(t *testing.T, s Store, rowStatus DeliveryStatus, active bool) (*Manager, Subscriber) {
		t.Helper()
		m := New(s, Options{MaxAttempts: 1, AutoPauseAfter: 1, Logger: func(string, ...any) {}})
		sub := Subscriber{ID: "s1", URL: "https://example.com/h", Secret: "x", Events: []string{"*"}, Active: active, Paused: !active}
		mustOK(t, s.AddSubscriber(ctx, sub))
		mustOK(t, s.AddDelivery(ctx, Delivery{ID: "d1", SubscriberID: "s1", Event: "order.paid", Payload: []byte(`{}`), Status: rowStatus, Attempts: 1, CreatedAt: now, UpdatedAt: now}))
		return m, sub
	}
	failed := Delivery{ID: "d1", SubscriberID: "s1", Event: "order.paid", Payload: []byte(`{}`), Status: StatusFailed, Attempts: 1}
	exhausted := Delivery{ID: "d1", SubscriberID: "s1", Event: "order.paid", Payload: []byte(`{}`), Status: StatusPending, Attempts: 2}
	t.Run("landed write counts", func(t *testing.T) {
		s := NewMemoryStore()
		m, sub := setup(t, s, StatusPending, true)
		d := failed
		m.settleFailure(ctx, sub, &d)
		if got, _ := s.GetSubscriber(ctx, "s1"); got.ConsecutiveFailures != 1 || got.Active {
			t.Errorf("got run=%d active=%v", got.ConsecutiveFailures, got.Active)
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
			if got, _ := tc.store.GetSubscriber(ctx, "s1"); got.ConsecutiveFailures != 0 || got.Active != tc.active {
				t.Errorf("run=%d active=%v, want 0/%v", got.ConsecutiveFailures, got.Active, tc.active)
			}
		})
	}
}

func TestUpdateDeliveryAppliedOnEveryStore(t *testing.T) {
	eachScopedStore(t, func(t *testing.T, s ScopedStore) {
		ctx, fc, ls := context.Background(), s.(FailureCounter), s.(LeasedStore)
		now := time.Now().UTC().Truncate(time.Second)
		later := now.Add(24 * time.Hour)
		mustOK(t, s.AddSubscriber(ctx, Subscriber{ID: "s1", URL: "https://example.com/h", Secret: "x", Events: []string{"*"}, Active: true}))
		add := func(id string, st DeliveryStatus, next time.Time) Delivery {
			d := Delivery{ID: id, SubscriberID: "s1", Event: "order.paid", Payload: []byte(`{}`), Status: st, NextAttemptAt: next, CreatedAt: now, UpdatedAt: now}
			mustOK(t, s.AddDelivery(ctx, d))
			return d
		}
		settle := func(name string, d Delivery, st DeliveryStatus, want bool) {
			t.Helper()
			d.Status, d.UpdatedAt, d.NextAttemptAt = st, now, time.Time{}
			if st == StatusPending {
				d.NextAttemptAt = later
			}
			if got, err := fc.UpdateDeliveryApplied(ctx, d); err != nil || got != want {
				t.Errorf("%s: got %v, %v; want %v", name, got, err, want)
			}
		}
		delivered := add("delivered", StatusSuccess, time.Time{})
		settle("dead onto delivered", delivered, StatusDead, false)
		settle("retry onto delivered", delivered, StatusPending, false)
		settle("dead onto pending", add("pending", StatusPending, later), StatusDead, true)
		add("claimed", StatusPending, now.Add(-time.Second))
		first := claimOne(t, ls, now)
		second := claimOne(t, ls, now.Add(2*time.Minute))
		settle("dead from lost claim", first, StatusDead, false)
		settle("dead from live claim", second, StatusDead, true)
	})
}

func TestOnlyALandedSuccessResetsTheRun(t *testing.T) {
	srv := okServer(t, nil)
	ctx := context.Background()
	for name, tc := range map[string]struct {
		wrap    func(*MemoryStore) Store
		wantRun int
	}{
		"landed success zeroes the run": {func(m *MemoryStore) Store { return m }, 0},
		"failed success write keeps it": {func(m *MemoryStore) Store { return failingSettleStore{m} }, 1},
	} {
		t.Run(name, func(t *testing.T) {
			mem := NewMemoryStore()
			m := New(tc.wrap(mem), Options{AllowPrivateNetworks: true, AutoPauseAfter: 5, Logger: func(string, ...any) {}})
			sub, err := m.Subscribe(ctx, Subscriber{URL: srv.URL, Secret: "x"})
			mustOK(t, err)
			_, err = mem.RecordOutcome(ctx, sub.ID, true, 5)
			mustOK(t, err)
			_, err = m.Publish(ctx, "order.paid", []byte(`{}`))
			mustOK(t, err)
			m.tick(ctx)
			if got, _ := mem.GetSubscriber(ctx, sub.ID); m.DeliveriesTotal() != 1 || got.ConsecutiveFailures != tc.wantRun {
				t.Errorf("total=%d run=%d, want 1/%d", m.DeliveriesTotal(), got.ConsecutiveFailures, tc.wantRun)
			}
		})
	}
}

func TestStaleWriteCannotUnpauseOnEveryStore(t *testing.T) {
	eachScopedStore(t, func(t *testing.T, s ScopedStore) {
		ctx, fc := context.Background(), s.(FailureCounter)
		m := New(s, Options{Scoped: true, AutoPauseAfter: 1})
		sub, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, Subscriber{URL: "https://example.com/h", Secret: "x"})
		mustOK(t, err)
		stale, _ := m.SubscriberIn(ctx, Scope{Owner: "a"}, sub.ID)
		if paused, err := fc.RecordOutcome(ctx, sub.ID, true, 1); err != nil || !paused {
			t.Fatalf("RecordOutcome = %v, %v", paused, err)
		}
		stale.Events = []string{"order.paid"}
		if _, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, stale); !errors.Is(err, ErrConflict) {
			t.Errorf("stale subscribe = %v", err)
		}
		if got, _ := s.GetSubscriber(ctx, sub.ID); got.Active {
			t.Error("stale write resumed subscriber")
		}
		live, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, Subscriber{URL: "https://example.com/h2", Secret: "x"})
		mustOK(t, err)
		_, err = fc.RecordOutcome(ctx, live.ID, true, 5)
		mustOK(t, err)
		before, _ := m.SubscriberIn(ctx, Scope{Owner: "a"}, live.ID)
		_, err = fc.RecordOutcome(ctx, live.ID, false, 5)
		mustOK(t, err)
		if _, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, before); !errors.Is(err, ErrConflict) {
			t.Errorf("stale subscribe before run reset = %v", err)
		}
	})
}

func TestCreatedByIsKeptOnEveryStore(t *testing.T) {
	eachScopedStore(t, func(t *testing.T, s ScopedStore) {
		ctx := context.Background()
		m := New(s, Options{Scoped: true})
		sub, err := m.SubscribeIn(ctx, Scope{Tenant: "t1"}, Subscriber{URL: "https://example.com/h", Secret: "x", CreatedBy: "admin1"})
		mustOK(t, err)
		read, _ := m.SubscriberIn(ctx, Scope{Tenant: "t1"}, sub.ID)
		if read.CreatedBy != "admin1" {
			t.Fatalf("CreatedBy = %q", read.CreatedBy)
		}
		read.CreatedBy = "someone-else"
		_, err = m.SubscribeIn(ctx, Scope{Tenant: "t1"}, read)
		mustOK(t, err)
		blind := sub
		blind.CreatedBy, blind.Revision = "", 0
		_, err = m.SubscribeIn(ctx, Scope{Tenant: "t1"}, blind)
		mustOK(t, err)
		if got, _ := s.GetSubscriber(ctx, sub.ID); got.CreatedBy != "admin1" {
			t.Errorf("CreatedBy = %q, want admin1", got.CreatedBy)
		}
	})
}

func TestAuthorizeScopedRechecksATenantSubscriber(t *testing.T) {
	var hits atomic.Int32
	srv := okServer(t, &hits)
	var demoted atomic.Bool
	var askedAbout atomic.Value
	m := New(NewMemoryStore(), Options{
		Scoped: true, AllowPrivateNetworks: true, Logger: func(string, ...any) {},
		AuthorizeScoped: func(_ context.Context, s Subscriber, _ string) bool {
			askedAbout.Store(s.CreatedBy)
			return !(demoted.Load() && s.CreatedBy == "carol")
		},
	})
	loopbackScoped(m)
	ctx := context.Background()
	team := storeScoped(t, m, Scope{Tenant: "t1"}, Subscriber{URL: srv.URL, Secret: "x", CreatedBy: "carol"})
	if n, _ := m.PublishScoped(ctx, Scope{Owner: "u1", Tenant: "t1"}, "order.paid", []byte(`{}`)); n != 1 || askedAbout.Load() != "carol" {
		t.Fatalf("publish = %d asked=%v", n, askedAbout.Load())
	}
	demoted.Store(true)
	if n, _ := m.PublishScoped(ctx, Scope{Owner: "u1", Tenant: "t1"}, "order.paid", []byte(`{}`)); n != 0 {
		t.Errorf("publish after demotion = %d", n)
	}
	m.tick(ctx)
	if ds, _ := m.store.ListDeliveries(ctx, team.ID, 0); len(ds) != 1 || ds[0].Status != StatusDead || ds[0].LastError != "subscriber no longer authorized" || hits.Load() != 0 {
		t.Fatalf("after demotion: ds=%+v hits=%d", ds, hits.Load())
	}
}

func TestAuthorizeScopedTimeoutRefuses(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	m := New(NewMemoryStore(), Options{Scoped: true, Logger: func(string, ...any) {}, AuthorizeScoped: func(context.Context, Subscriber, string) bool { <-release; return true }})
	m.authorizeTimeout = 20 * time.Millisecond
	ctx := context.Background()
	_, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, Subscriber{URL: "https://example.com/h", Secret: "x"})
	mustOK(t, err)
	start := time.Now()
	if n, _ := m.PublishScoped(ctx, Scope{Owner: "a"}, "order.paid", []byte(`{}`)); n != 0 || time.Since(start) > 2*time.Second {
		t.Errorf("publish = %d took %s", n, time.Since(start))
	}
}

func TestOnAutoPausePanicIsRecovered(t *testing.T) {
	srv := statusServer(t, 500, nil)
	var log safeLogBuf
	m := New(NewMemoryStore(), Options{
		AllowPrivateNetworks: true, MaxAttempts: 1, AutoPauseAfter: 1,
		OnAutoPause: func(context.Context, Subscriber) { panic("notify is down") }, Logger: log.logf,
	})
	ctx := context.Background()
	_, err := m.Subscribe(ctx, Subscriber{URL: srv.URL, Secret: "x"})
	mustOK(t, err)
	_, _ = m.Publish(ctx, "order.paid", []byte(`{}`))
	m.tick(ctx)
	if all := log.String(); !strings.Contains(all, "OnAutoPause panicked") || strings.Contains(all, "attempt panicked") {
		t.Errorf("logs = %s", all)
	}
}

func TestAutoPauseRunIgnoresTestsAndCountsUnsentDeaths(t *testing.T) {
	var fail atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if fail.Load() {
			w.WriteHeader(500)
		}
	}))
	t.Cleanup(srv.Close)
	m := New(NewMemoryStore(), Options{Scoped: true, AllowPrivateNetworks: true, MaxAttempts: 1, AutoPauseAfter: 5, Logger: func(string, ...any) {}})
	loopbackScoped(m)
	ctx := context.Background()
	sub := storeScoped(t, m, Scope{Owner: "a"}, Subscriber{URL: srv.URL, Secret: "x"})
	run := func() int { got, _ := m.store.GetSubscriber(ctx, sub.ID); return got.ConsecutiveFailures }
	fail.Store(true)
	_, _ = m.PublishScoped(ctx, Scope{Owner: "a"}, "order.paid", []byte(`{}`))
	m.tick(ctx)
	if run() != 1 {
		t.Fatalf("run = %d, want 1", run())
	}
	_, err := m.TestIn(ctx, Scope{Owner: "a"}, sub.ID)
	mustOK(t, err)
	m.tick(ctx)
	if run() != 1 {
		t.Errorf("run after dead test = %d", run())
	}
	fail.Store(false)
	m.nowFn = func() time.Time { return time.Now().Add(TestCooldown) }
	_, err = m.TestIn(ctx, Scope{Owner: "a"}, sub.ID)
	mustOK(t, err)
	m.tick(ctx)
	if run() != 1 {
		t.Errorf("run after ok test = %d", run())
	}
	plain := storeScoped(t, m, Scope{Owner: "b"}, Subscriber{URL: srv.URL, Secret: "x", Auth: Auth{Kind: AuthBearer, Token: "t"}})
	_, _ = m.PublishScoped(ctx, Scope{Owner: "b"}, "order.paid", []byte(`{}`))
	m.tick(ctx)
	if got, _ := m.store.GetSubscriber(ctx, plain.ID); got.ConsecutiveFailures != 1 {
		t.Errorf("unsent death run = %d", got.ConsecutiveFailures)
	}
}

func TestSubscribeRefusesBadPauseState(t *testing.T) {
	m := New(NewMemoryStore(), Options{})
	for name, sub := range map[string]Subscriber{
		"negative run": {ConsecutiveFailures: -1}, "nul creator": {CreatedBy: "a\x00"},
	} {
		sub.URL, sub.Secret = "https://example.com/h", "x"
		if _, err := m.Subscribe(context.Background(), sub); !errors.Is(err, ErrRefused) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}
