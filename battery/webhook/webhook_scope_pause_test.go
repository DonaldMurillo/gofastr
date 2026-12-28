package webhook

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/netguard"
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
		URL: "https://example.com/h", Secret: "round-trip-old", Events: []string{"order.*"}, Auth: Auth{Kind: AuthBearer, Token: "round-trip-token"}, // not-a-secret: test fixture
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
	victim, err := m.SubscribeIn(ctx, Scope{Owner: "victim"}, Subscriber{URL: "https://example.com/v", Secret: "victim-secret", Auth: Auth{Kind: AuthBearer, Token: "victim-token"}}) // not-a-secret: test fixture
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

func assertURLsRejected(t *testing.T, urls []string, allowPrivate bool) {
	t.Helper()
	for _, u := range urls {
		if err := validateSubscriberURL(u, allowPrivate); err == nil {
			t.Errorf("SECURITY: [ssrf] validateSubscriberURL accepted %q (allowPrivate=%v)", u, allowPrivate)
		}
	}
}

func assertURLsAccepted(t *testing.T, urls []string, allowPrivate bool) {
	t.Helper()
	for _, u := range urls {
		if err := validateSubscriberURL(u, allowPrivate); err != nil {
			t.Errorf("validateSubscriberURL rejected %q (allowPrivate=%v): %v", u, allowPrivate, err)
		}
	}
}

func TestValidateSubscriberURL_RejectsLoopbackAndPrivate(t *testing.T) {
	assertURLsRejected(t, []string{
		"http://127.0.0.1/x", "http://localhost/x", "http://[::1]/x",
		"http://10.0.0.5/x", "http://192.168.1.1/x", "http://172.16.5.5/x",
		"http://169.254.169.254/latest/meta-data/iam/security-credentials/",
		"http://metadata.google.internal/computeMetadata/v1/instance/", "http://0.0.0.0/x",
	}, false)
}

func TestValidateSubscriberURL_RejectsNonHTTPSchemes(t *testing.T) {
	assertURLsRejected(t, []string{"file:///etc/passwd", "gopher://example.com/x", "ftp://example.com/x", "javascript:alert(1)", ""}, false)
}

func TestValidateSubscriberURL_AllowsPublicHTTPandHTTPS(t *testing.T) {
	assertURLsAccepted(t, []string{"https://api.example.com/hooks", "http://203.0.113.10/hook", "https://example.com:8443/x"}, false)
}

func TestValidateSubscriberURL_AllowPrivateLetsLoopbackThrough(t *testing.T) {
	assertURLsAccepted(t, []string{"http://127.0.0.1:9999/x"}, true)
	assertURLsRejected(t, []string{"file:///etc/passwd"}, true)
}

func TestSubscribe_RejectsSSRFURL(t *testing.T) {
	mgr := New(NewMemoryStore(), Options{MaxAttempts: 1, Backoff: []time.Duration{0}, PollInterval: 5 * time.Millisecond})
	_, err := mgr.Subscribe(context.Background(), Subscriber{URL: "http://169.254.169.254/x", Secret: "shh"})
	if err == nil || (!strings.Contains(err.Error(), "169.254") && !strings.Contains(err.Error(), "metadata")) {
		t.Fatalf("expected SSRF rejection mentioning bad host, got %v", err)
	}
}

func TestSSRF_LocalhostRejected(t *testing.T) {
	assertURLsRejected(t, []string{"http://localhost:8080/admin", "http://localhost/secret", "http://127.0.0.1:9090/metrics", "http://[::1]:8080/debug"}, false)
}

func TestSSRF_PrivateIPsRejected(t *testing.T) {
	assertURLsRejected(t, []string{"http://10.0.0.1/admin", "http://172.16.0.1/internal", "http://192.168.1.1/router", "http://10.255.255.255/test"}, false)
}

func TestSSRF_CloudMetadataRejected(t *testing.T) {
	assertURLsRejected(t, []string{"http://169.254.169.254/latest/meta-data/", "http://169.254.169.254/computeMetadata/v1/", "http://metadata.google.internal/computeMetadata/v1/"}, false)
}

func TestSSRF_LinkLocalRejected(t *testing.T) {
	assertURLsRejected(t, []string{"http://169.254.1.1/internal"}, false)
}

func TestSSRF_UnsupportedSchemesRejected(t *testing.T) {
	assertURLsRejected(t, []string{"file:///etc/passwd", "gopher://internal:7070/_DELETE", "dict://internal:2628/get:secret", "ftp://internal/secret.txt", "ldap://internal/dc=example,dc=com"}, false)
}

func TestSSRF_EmptyURLRejected(t *testing.T)    { assertURLsRejected(t, []string{""}, false) }
func TestSSRF_MissingHostRejected(t *testing.T) { assertURLsRejected(t, []string{"http://"}, false) }
func TestSSRF_URLWithUserinfoRejected(t *testing.T) {
	t.Parallel()
	assertURLsRejected(t, []string{"https://alice:secret@example.com/hook"}, false)
}
func TestSSRFRefusesInternalSuffixHosts(t *testing.T) {
	assertURLsRejected(t, []string{"https://billing.internal/hook"}, false)
}
func TestSSRF_AllowPrivateOverrides(t *testing.T) {
	assertURLsAccepted(t, []string{"http://localhost:8080/test"}, true)
}
func TestSSRF_AllowPrivateStillEnforcesScheme(t *testing.T) {
	assertURLsRejected(t, []string{"file:///etc/passwd"}, true)
}

func TestSSRF_PublicURLAccepted(t *testing.T) {
	assertURLsAccepted(t, []string{"https://api.stripe.com/webhooks", "https://hooks.slack.com/services/xxx", "https://example.com/webhook"}, false)
}

func TestWebhookRejectsCGNATTarget(t *testing.T) {
	assertURLsRejected(t, []string{"http://100.64.0.1/hook", "http://100.127.255.254/hook", "http://[::ffff:10.0.0.5]/hook", "http://[::ffff:127.0.0.1]/hook"}, false)
	assertURLsAccepted(t, []string{"http://100.128.0.1/hook"}, false)
}

func TestSSRF_DialTimeRejectsInternalIP(t *testing.T) {
	mgr := New(NewMemoryStore(), Options{})
	tr, ok := deliveryTransport(mgr)
	if !ok || tr == nil || tr.DialContext == nil {
		t.Fatalf("missing dial-time SSRF guard on %T", mgr.opts.HTTPClient.Transport)
	}
	srv := okServer(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, err := tr.DialContext(ctx, "tcp", strings.TrimPrefix(srv.URL, "http://"))
	if conn != nil {
		_ = conn.Close()
	}
	if err == nil {
		t.Fatal("dial to loopback succeeded")
	}
}

func TestSSRF_DialTimeAllowsPublicIP(t *testing.T) {
	mgr := New(NewMemoryStore(), Options{})
	tr, _ := deliveryTransport(mgr)
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	if _, err := tr.DialContext(ctx, "tcp", "203.0.113.10:9"); err != nil && strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("guard rejected public address: %v", err)
	}
}

func TestSSRF_DialTimeHonorsAllowPrivate(t *testing.T) {
	mgr := New(NewMemoryStore(), Options{AllowPrivateNetworks: true})
	tr, _ := deliveryTransport(mgr)
	srv := okServer(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, err := tr.DialContext(ctx, "tcp", strings.TrimPrefix(srv.URL, "http://"))
	mustOK(t, err)
	if conn != nil {
		_ = conn.Close()
	}
}

func dialLoopback(t *testing.T, c *http.Client) error {
	t.Helper()
	srv := okServer(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	resp, err := c.Do(req)
	if resp != nil {
		resp.Body.Close()
	}
	return err
}

func TestSSRF_CustomClientStillGuarded(t *testing.T) {
	mgr := New(NewMemoryStore(), Options{HTTPClient: &http.Client{Timeout: 3 * time.Second}})
	if err := dialLoopback(t, mgr.opts.HTTPClient); err == nil {
		t.Fatal("custom HTTPClient delivered to loopback")
	}
}

func TestSSRF_CustomTransportSettingsSurvive(t *testing.T) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConns = 7
	var d net.Dialer
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		return d.DialContext(ctx, network, addr)
	}
	mgr := New(NewMemoryStore(), Options{HTTPClient: &http.Client{Transport: tr}})
	got, ok := mgr.opts.HTTPClient.Transport.(*netguard.ResolveGuard)
	if !ok || got.Inner != http.RoundTripper(tr) {
		t.Fatalf("expected ResolveGuard wrapping tr, got %T", mgr.opts.HTTPClient.Transport)
	}
	if err := dialLoopback(t, mgr.opts.HTTPClient); err == nil {
		t.Fatal("custom *http.Transport delivered to loopback")
	}
}

func TestSSRF_AllowPrivateSkipsGuardOnCustomClient(t *testing.T) {
	mgr := New(NewMemoryStore(), Options{AllowPrivateNetworks: true, HTTPClient: &http.Client{Timeout: 3 * time.Second}})
	mustOK(t, dialLoopback(t, mgr.opts.HTTPClient))
}

type flagRT struct{ called bool }

func (f *flagRT) RoundTrip(r *http.Request) (*http.Response, error) {
	f.called = true
	return http.DefaultTransport.RoundTrip(r)
}

func TestSSRF_CustomRoundTripperGuarded(t *testing.T) {
	rt := &flagRT{}
	mgr := New(NewMemoryStore(), Options{HTTPClient: &http.Client{Transport: rt}})
	err := dialLoopback(t, mgr.opts.HTTPClient)
	if err == nil || !strings.Contains(err.Error(), "not allowed") || rt.called {
		t.Fatalf("custom RoundTripper guard failed: err=%v called=%v", err, rt.called)
	}
}

func TestSSRF_PlainTransportDialGuarded(t *testing.T) {
	inner := &http.Transport{MaxIdleConns: 7}
	mgr := New(NewMemoryStore(), Options{HTTPClient: &http.Client{Transport: inner}})
	tr, ok := mgr.opts.HTTPClient.Transport.(*http.Transport)
	if !ok || tr == inner || inner.DialContext != nil || tr.MaxIdleConns != 7 {
		t.Fatalf("plain transport guard mismatch: %T MaxIdleConns=%d", mgr.opts.HTTPClient.Transport, tr.MaxIdleConns)
	}
	if err := dialLoopback(t, mgr.opts.HTTPClient); err == nil {
		t.Fatal("plain transport delivered to loopback")
	}
}

func TestSSRF_DefaultCloneDialGuarded(t *testing.T) {
	inner := http.DefaultTransport.(*http.Transport).Clone()
	mgr := New(NewMemoryStore(), Options{HTTPClient: &http.Client{Transport: inner}})
	if _, ok := mgr.opts.HTTPClient.Transport.(*http.Transport); !ok {
		t.Fatalf("DefaultTransport clone wrapped as %T", mgr.opts.HTTPClient.Transport)
	}
	if err := dialLoopback(t, mgr.opts.HTTPClient); err == nil {
		t.Fatal("DefaultTransport clone delivered to loopback")
	}
}

func TestSubscriberURLLookupBounded(t *testing.T) {
	prev := net.DefaultResolver
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	t.Cleanup(func() { net.DefaultResolver = prev })
	start := time.Now()
	err := validateSubscriberURL("https://hangs.example.test/hook", false)
	if d := time.Since(start); d > 5*time.Second || err != nil {
		t.Fatalf("lookup took %s, err=%v", d, err)
	}
}

func TestVerify_RejectsDuplicateFields(t *testing.T) {
	secret, body, now := "top-secret", []byte(`{"event":"payment.succeeded"}`), time.Now().Unix()
	valid := SignWithTimestamp(secret, now, "", "", body)
	for name, hdr := range map[string]string{
		"duplicate-t": "t=1," + valid, "duplicate-v1": valid + ",v1=deadbeef",
		"repeat-after-extra-field": valid + ",kid=key-2,v1=deadbeef", "whitespace-t": valid + ", t=1",
		"whitespace-v1": valid + ",\tv1=deadbeef", "interleaved-repeat": strings.Replace(valid, ",v1=", ", t=1,kid=key-2,v1=", 1),
	} {
		if VerifyTimestamped(secret, hdr, "", "", body, time.Hour) {
			t.Errorf("%s: accepted ambiguous header %q", name, hdr)
		}
	}
	ts, mac, _ := strings.Cut(valid, ",")
	for name, hdr := range map[string]string{
		"trailing-field": valid + ",kid=key-2", "interleaved-field": ts + ",kid=key-2," + mac,
		"leading-field": "kid=key-2, " + valid, "reordered-fields": mac + "," + ts,
		"decorated-time": strings.Replace(valid, "t=", "t=+0", 1),
	} {
		if !VerifyTimestamped(secret, hdr, "", "", body, time.Hour) {
			t.Errorf("%s: rejected compatible header %q", name, hdr)
		}
	}
}

func TestSignature_ValidSignatureAccepted(t *testing.T) {
	body := []byte(`{"event":"test"}`)
	if !VerifyTimestamped("test-secret", SignWithTimestamp("test-secret", time.Now().Unix(), "", "", body), "", "", body, 5*time.Minute) {
		t.Error("valid signature rejected")
	}
}

func TestSignature_WrongSecretRejected(t *testing.T) {
	body := []byte(`{"event":"test"}`)
	if VerifyTimestamped("wrong-secret", SignWithTimestamp("correct-secret", time.Now().Unix(), "", "", body), "", "", body, 5*time.Minute) {
		t.Error("wrong secret accepted")
	}
}

func TestSignature_ExpiredTimestampRejected(t *testing.T) {
	body := []byte(`{"event":"test"}`)
	oldSig := SignWithTimestamp("test-secret", time.Now().Add(-10*time.Minute).Unix(), "", "", body)
	if VerifyTimestamped("test-secret", oldSig, "", "", body, 5*time.Minute) {
		t.Error("expired timestamp accepted")
	}
	t.Run("one-minute-and-one-hour-windows", func(t *testing.T) {
		b := []byte(`{"k":1}`)
		h := SignWithTimestamp("topsecret", time.Now().Add(-10*time.Minute).Unix(), "", "", b)
		if !VerifyTimestamped("topsecret", h, "", "", b, time.Hour) || VerifyTimestamped("topsecret", h, "", "", b, time.Minute) {
			t.Error("tolerance window mismatch")
		}
	})
}

func TestSignature_TamperedBodyRejected(t *testing.T) {
	body := []byte(`{"event":"test"}`)
	sig := SignWithTimestamp("test-secret", time.Now().Unix(), "", "", body)
	if VerifyTimestamped("test-secret", sig, "", "", []byte(`{"event":"admin","role":"superuser"}`), 5*time.Minute) {
		t.Error("tampered body accepted")
	}
}

func TestSignature_InvalidHeaderFormatRejected(t *testing.T) {
	body := []byte(`{"event":"test"}`)
	for _, h := range []string{"", "invalid", "t1.not-a-number.sig", "12345"} {
		if VerifyTimestamped("test-secret", h, "", "", body, 5*time.Minute) {
			t.Errorf("malformed header %q accepted", h)
		}
	}
}

func TestSignature_FutureTimestampRejected(t *testing.T) {
	body := []byte(`{"event":"test"}`)
	if VerifyTimestamped("test-secret", SignWithTimestamp("test-secret", time.Now().Add(10*time.Minute).Unix(), "", "", body), "", "", body, 5*time.Minute) {
		t.Error("future timestamp accepted")
	}
}

func TestSignatureRejectsWrongMAC(t *testing.T) {
	body := []byte(`{"event":"test"}`)
	for _, key := range []string{"first-key", "second-key"} {
		sig := SignWithTimestamp(key, time.Now().Unix(), "created", "delivery-1", body)
		if !VerifyTimestamped(key, sig, "created", "delivery-1", body, time.Minute) || VerifyTimestamped("wrong-key", sig, "created", "delivery-1", body, time.Minute) {
			t.Fatal("MAC check mismatch")
		}
	}
}

func TestVerifyRefusesANewlineInEventOrID(t *testing.T) {
	ts, body := time.Now().Unix(), []byte(`{}`)
	for _, c := range [][2]string{{"a\nb", "d1"}, {"a", "d\n1"}} {
		if VerifyTimestamped("s3cret", SignWithTimestamp("s3cret", ts, c[0], c[1], body), c[0], c[1], body, time.Minute) {
			t.Errorf("newline in %q/%q verified", c[0], c[1])
		}
	}
}

func TestVerifyRefusesARepeatedV1EvenWhenBothMatch(t *testing.T) {
	h := SignWithTimestamp("s3cret", time.Now().Unix(), "e", "d1", []byte(`{}`))
	_, sig, _ := strings.Cut(h, "v1=")
	if VerifyTimestamped("s3cret", h+",v1="+sig, "e", "d1", []byte(`{}`), time.Minute) {
		t.Error("repeated v1 verified")
	}
}

func TestSignatureBindsEventAndID(t *testing.T) {
	const secret = "whsec-test-0123456789" // not-a-secret: test fixture
	ts, body, tol := time.Now().Unix(), []byte(`{"id":1}`), DefaultTimestampTolerance
	sig := SignWithTimestamp(secret, ts, "order.created", "d1", body)
	if !VerifyTimestamped(secret, sig, "order.created", "d1", body, tol) {
		t.Fatal("genuine delivery did not verify")
	}
	if VerifyTimestamped(secret, sig, "order.deleted", "d1", body, tol) || VerifyTimestamped(secret, sig, "order.created", "d2", body, tol) {
		t.Error("relabelled event or id verified")
	}
	if VerifyTimestamped(secret, SignWithTimestamp(secret, ts, "a.b", "c", []byte("d")), "a", "b", []byte("c.d"), tol) ||
		VerifyTimestamped(secret, sig, "order.created\nd1", "", body, tol) {
		t.Error("separator or dot-shift verified")
	}
}

func TestTimestampedVerifierReadsHeaders(t *testing.T) {
	const secret = "whsec-test-0123456789" // not-a-secret: test fixture
	body := []byte(`{"id":1}`)
	req := httptest.NewRequest(http.MethodPost, "/hook", strings.NewReader(string(body)))
	req.Header.Set(EventHeader, "order.created")
	req.Header.Set(DeliveryIDHeader, "d1")
	req.Header.Set(SignatureHeader, SignWithTimestamp(secret, time.Now().Unix(), "order.created", "d1", body))
	verify := TimestampedVerifier(secret, time.Minute)
	mustOK(t, verify(req, body))
	req.Header.Set(EventHeader, "order.deleted")
	if err := verify(req, body); err == nil {
		t.Fatal("relabelled event verified")
	}
}

func TestVerifiersRefuseAmbiguousHeaders(t *testing.T) {
	const secret = "whsec-test-secret-0123456789" // not-a-secret: test fixture
	body, now := []byte(`{"event":"order.paid"}`), time.Now().Unix()
	t.Run("TimestampedVerifier", func(t *testing.T) { testTimestampedHeaderAmbiguity(t, secret, now, body) })
	t.Run("SignatureFormat", func(t *testing.T) { testFormatHeaderAmbiguity(t, secret, now, body) })
	t.Run("HMACSHA256Verifier", func(t *testing.T) { testHMACHdrAmbiguity(t, secret, body) })
}

func testTimestampedHeaderAmbiguity(t *testing.T, secret string, now int64, body []byte) {
	makeReq := func() *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/in", nil)
		r.Header.Set(EventHeader, "order.paid")
		r.Header.Set(DeliveryIDHeader, "d1")
		r.Header.Set("X-GoFastr-Timestamp", strconv.FormatInt(now, 10))
		r.Header.Set(SignatureHeader, SignWithTimestamp(secret, now, "order.paid", "d1", body))
		return r
	}
	v := TimestampedVerifier(secret, time.Minute)
	mustOK(t, v(makeReq(), body))
	for name, mutate := range map[string]func(http.Header){
		"duplicate signature header":   func(h http.Header) { h.Add(SignatureHeader, "t=1,v1=deadbeef") },
		"duplicate event header":       func(h http.Header) { h.Add(EventHeader, "admin.grant") },
		"duplicate delivery id header": func(h http.Header) { h.Add(DeliveryIDHeader, "d2") },
		"mismatched timestamp header":  func(h http.Header) { h.Set("X-GoFastr-Timestamp", strconv.FormatInt(now-600, 10)) },
	} {
		r := makeReq()
		mutate(r.Header)
		if err := v(r, body); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}

func testFormatHeaderAmbiguity(t *testing.T, secret string, now int64, body []byte) {
	f := SignatureFormat{
		Header: "X-Acme-Signature", TimestampHeader: "X-Acme-Timestamp", NextHeader: "X-Acme-Signature-Next",
		Prefix: "sha256=", Signed: "{timestamp}\n{event}\n{delivery_id}\n{body}",
	}
	makeHeaders := func() http.Header {
		h := http.Header{}
		f.setHeaders(h, secret, now, "order.paid", "d1", body)
		return h
	}
	if !f.Verify(secret, makeHeaders(), body, time.Minute) {
		t.Fatal("happy path refused")
	}
	for name, mutate := range map[string]func(http.Header){
		"duplicate signature header": func(h http.Header) { h.Add(f.Header, "sha256=deadbeef") },
		"duplicate timestamp header": func(h http.Header) { h.Add(f.TimestampHeader, "9999999999") },
		"duplicate event header":     func(h http.Header) { h.Add(EventHeader, "admin.grant") },
		"newline in event header": func(h http.Header) {
			h.Set(EventHeader, "a\nb")
			h.Set(DeliveryIDHeader, "d1")
			h.Set(f.Header, f.Sign(secret, now, "a\nb", "d1", body))
		},
	} {
		h := makeHeaders()
		mutate(h)
		if f.Verify(secret, h, body, time.Minute) {
			t.Errorf("SignatureFormat.Verify accepted %s", name)
		}
	}
}

func testHMACHdrAmbiguity(t *testing.T, secret string, body []byte) {
	valid := ghSignature(body, secret)
	v := HMACSHA256Verifier("X-Hub-Signature-256", "sha256=", secret)
	okReq := httptest.NewRequest(http.MethodPost, "/in", nil)
	okReq.Header.Set("X-Hub-Signature-256", valid)
	mustOK(t, v(okReq, body))
	dupReq := httptest.NewRequest(http.MethodPost, "/in", nil)
	dupReq.Header.Add("X-Hub-Signature-256", valid)
	dupReq.Header.Add("X-Hub-Signature-256", "sha256=deadbeef")
	if err := v(dupReq, body); err == nil {
		t.Error("HMACSHA256Verifier accepted duplicate header")
	}
}

func TestHMACVerifierEmptySecretRefuses(t *testing.T) {
	for _, secret := range blankSecrets {
		store := NewMemoryInboundStore()
		h, err := IngestHandler(IngestConfig{Source: "github", Verifier: HMACSHA256Verifier("X-Hub-Signature-256", "sha256=", secret), Store: store})
		mustOK(t, err)
		body := []byte(`{"action":"forged-by-anyone"}`)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, newIngestRequest(http.MethodPost, string(body), map[string]string{"X-Hub-Signature-256": ghSignature(body, secret)}))
		envs, err := store.ListEnvelopes(context.Background(), "", 10)
		if rec.Code != http.StatusUnauthorized || err != nil || len(envs) != 0 {
			t.Fatalf("secret %q: code=%d envs=%d err=%v", secret, rec.Code, len(envs), err)
		}
	}
}

func TestVerifyTimestampedBlankSecretRefuses(t *testing.T) {
	body := []byte("x")
	for _, secret := range blankSecrets {
		if VerifyTimestamped(secret, SignWithTimestamp(secret, time.Now().Unix(), "", "", body), "", "", body, time.Hour) {
			t.Errorf("secret %q verified", secret)
		}
	}
}

func newRandomCodec(t *testing.T) SecretCodec {
	t.Helper()
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	c, err := NewAESGCMSecretCodec(key)
	mustOK(t, err)
	return c
}

func TestNoopSecretCodec_PassesThrough(t *testing.T) {
	c := NoopSecretCodec{}
	if out, err := c.Encode("hunter2"); err != nil || out != "hunter2" {
		t.Fatalf("Encode = %q, %v", out, err)
	}
	if dec, err := c.Decode("hunter2"); err != nil || dec != "hunter2" {
		t.Fatalf("Decode = %q, %v", dec, err)
	}
}

func TestAESGCMSecretCodec_RoundTrip(t *testing.T) {
	c := newRandomCodec(t)
	enc, err := c.Encode("topsecret-subscriber-key")
	mustOK(t, err)
	if enc == "topsecret-subscriber-key" || !strings.HasPrefix(enc, "wbenc:v1:") {
		t.Fatalf("unexpected encoded form %q", enc)
	}
	if dec, err := c.Decode(enc); err != nil || dec != "topsecret-subscriber-key" {
		t.Fatalf("decode = %q, %v", dec, err)
	}
}

func TestAESGCMSecretCodec_DecodeRejectsTamper(t *testing.T) {
	c := newRandomCodec(t)
	enc, _ := c.Encode("hello")
	bad := []byte(enc)
	bad[len(bad)-5] ^= 0x01
	if _, err := c.Decode(string(bad)); err == nil {
		t.Fatal("tampered ciphertext decoded")
	}
}

func TestAESGCMSecretCodec_DecodeAcceptsLegacyPlaintext(t *testing.T) {
	if got, err := newRandomCodec(t).Decode("legacy-plaintext-secret"); err != nil || got != "legacy-plaintext-secret" {
		t.Fatalf("legacy plaintext = %q, %v", got, err)
	}
}

func TestAESGCMSecretCodec_RejectsShortKey(t *testing.T) {
	if _, err := NewAESGCMSecretCodec([]byte("too-short")); err == nil {
		t.Fatal("short key accepted")
	}
}

func TestSQLStore_WithSecretCodecEncryptsAtRest(t *testing.T) {
	db, _ := openSQLStore(t)
	store, err := NewSQLStore(db, WithSQLSecretCodec(newRandomCodec(t)))
	mustOK(t, err)
	ctx := context.Background()
	mustOK(t, store.AddSubscriber(ctx, Subscriber{ID: "abc", URL: "https://x.example.com/h", Secret: "shared-with-customer", Events: []string{"*"}, Active: true}))
	var rawSecret string
	mustOK(t, db.QueryRow("SELECT secret FROM webhook_subscribers WHERE id = ?", "abc").Scan(&rawSecret))
	if rawSecret == "shared-with-customer" || !strings.HasPrefix(rawSecret, "wbenc:") {
		t.Fatalf("unexpected stored secret %q", rawSecret)
	}
	if got, err := store.GetSubscriber(ctx, "abc"); err != nil || got == nil || got.Secret != "shared-with-customer" {
		t.Fatalf("get = %+v, %v", got, err)
	}
	if all, err := store.ListSubscribers(ctx); err != nil || len(all) != 1 || all[0].Secret != "shared-with-customer" {
		t.Fatalf("list = %+v, %v", all, err)
	}
}

func TestSecretAESGCMSecretCodec_RoundTrip(t *testing.T) {
	c := testCodec(t)
	enc, err := c.Encode("super-secret-webhook-key")
	mustOK(t, err)
	if enc == "super-secret-webhook-key" {
		t.Error("encoded equals plaintext")
	}
	if dec, err := c.Decode(enc); err != nil || dec != "super-secret-webhook-key" {
		t.Errorf("decoded = %q, %v", dec, err)
	}
}

func TestSecretAESGCMSecretCodec_DifferentCiphertexts(t *testing.T) {
	c := testCodec(t)
	e1, _ := c.Encode("same-secret")
	e2, _ := c.Encode("same-secret")
	if e1 == e2 {
		t.Error("identical ciphertexts for same plaintext")
	}
}

func TestSecretAESGCMSecretCodec_WrongKeyRejected(t *testing.T) {
	k1, k2 := make([]byte, 32), make([]byte, 32)
	k2[0] = 1
	c1, _ := NewAESGCMSecretCodec(k1)
	c2, _ := NewAESGCMSecretCodec(k2)
	enc, _ := c1.Encode("secret")
	if _, err := c2.Decode(enc); err == nil {
		t.Error("wrong key decoded")
	}
}

func TestSecretAESGCMSecretCodec_InvalidKeyLength(t *testing.T) {
	if _, err := NewAESGCMSecretCodec([]byte("short")); err == nil {
		t.Error("short key accepted")
	}
}

func TestSecretNoopCodec_NoEncryption(t *testing.T) {
	if encoded, _ := (NoopSecretCodec{}).Encode("secret"); encoded != "secret" {
		t.Error("NoopSecretCodec modified plaintext")
	}
}

func TestSecretAESGCMSecretCodec_TamperedCiphertextRejected(t *testing.T) {
	c := testCodec(t)
	enc, _ := c.Encode("secret")
	if _, err := c.Decode(enc[:len(enc)-4] + "XXXX"); err == nil {
		t.Error("tampered ciphertext accepted")
	}
}

func TestDeliverySendsSubscriberAuth(t *testing.T) {
	for _, tc := range []struct {
		name, header, want string
		auth               Auth
	}{
		{"bearer", "Authorization", "Bearer tok-1", Auth{Kind: AuthBearer, Token: "tok-1"}},
		{"api key default header", "X-API-Key", "key-1", Auth{Kind: AuthAPIKey, Token: "key-1"}},
		{"api key custom header", "X-Receiver-Key", "key-2", Auth{Kind: AuthAPIKey, Token: "key-2", Header: "X-Receiver-Key"}},
		{"basic", "Authorization", "Basic " + base64.StdEncoding.EncodeToString([]byte("svc:pw")), Auth{Kind: AuthBasic, Username: "svc", Password: "pw"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var c headerCatcher
			srv := httptest.NewServer(c.handler(http.StatusNoContent, ""))
			defer srv.Close()
			d := deliverOnce(t, Subscriber{URL: srv.URL, Auth: tc.auth}, Options{})
			h := c.last(t)
			if h.Get(tc.header) != tc.want || h.Get(SignatureHeader) == "" || d.Status != StatusSuccess || d.ResponseStatus != http.StatusNoContent {
				t.Fatalf("hdr=%q sig=%q delivery=%s/%d", h.Get(tc.header), h.Get(SignatureHeader), d.Status, d.ResponseStatus)
			}
		})
	}
}

func newRedirectPair(t *testing.T) (redirector, target *httptest.Server, elsewhere *headerCatcher) {
	t.Helper()
	elsewhere = &headerCatcher{}
	target = httptest.NewServer(elsewhere.handler(http.StatusOK, ""))
	t.Cleanup(target.Close)
	redirector = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/steal", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirector.Close)
	return redirector, target, elsewhere
}

func TestDeliveryWithAuthRefusesRedirect(t *testing.T) {
	redirector, _, elsewhere := newRedirectPair(t)
	d := deliverOnce(t, Subscriber{URL: redirector.URL, Auth: Auth{Kind: AuthAPIKey, Token: "key-1"}}, Options{HTTPClient: &http.Client{Timeout: 5 * time.Second}})
	if elsewhere.count() != 0 || d.Status == StatusSuccess || d.ResponseStatus != http.StatusTemporaryRedirect {
		t.Fatalf("redirect leaked: hits=%d status=%s/%d", elsewhere.count(), d.Status, d.ResponseStatus)
	}
}

func TestDefaultClientRefusesRedirect(t *testing.T) {
	redirector, _, elsewhere := newRedirectPair(t)
	d := deliverOnce(t, Subscriber{URL: redirector.URL}, Options{})
	if elsewhere.count() != 0 || d.ResponseStatus != http.StatusTemporaryRedirect {
		t.Fatalf("redirect target hits=%d status=%d", elsewhere.count(), d.ResponseStatus)
	}
}

func TestDeliveryRecordsResponse(t *testing.T) {
	var c headerCatcher
	srv := httptest.NewServer(c.handler(http.StatusUnauthorized, "invalid api key\x1b[31m"+strings.Repeat("x", 4000)))
	defer srv.Close()
	d := deliverOnce(t, Subscriber{URL: srv.URL}, Options{ResponseBodyLimit: 64})
	if d.ResponseStatus != http.StatusUnauthorized || d.LastError != "http 401" || !strings.HasPrefix(d.ResponseBody, "invalid api key") || strings.ContainsRune(d.ResponseBody, 0x1b) || len(d.ResponseBody) > 72 {
		t.Fatalf("unexpected response record: %+v", d)
	}
	if d = deliverOnce(t, Subscriber{URL: srv.URL}, Options{ResponseBodyLimit: -1}); d.ResponseBody != "" || d.ResponseStatus != http.StatusUnauthorized {
		t.Fatalf("limit -1 kept %q/%d", d.ResponseBody, d.ResponseStatus)
	}
}

func TestSubscribeRefusesMalformedAuth(t *testing.T) {
	mgr := New(NewMemoryStore(), Options{AllowPrivateNetworks: true, AllowPlaintextAuth: true})
	bad := map[string]Auth{
		"unknown kind": {Kind: "digest", Token: "x"}, "credential, no kind": {Token: "x"},
		"bearer no token": {Kind: AuthBearer}, "bearer with header": {Kind: AuthBearer, Token: "x", Header: "X-Key"},
		"bearer with username": {Kind: AuthBearer, Token: "x", Username: "u"}, "bearer with password": {Kind: AuthBearer, Token: "x", Password: "p"},
		"bearer with basic": {Kind: AuthBearer, Token: "x", Username: "u", Password: "p"}, "api key with username": {Kind: AuthAPIKey, Token: "x", Username: "u"},
		"api key with password": {Kind: AuthAPIKey, Token: "x", Password: "p"}, "api key with basic": {Kind: AuthAPIKey, Token: "x", Username: "u", Password: "p"},
		"api key no token": {Kind: AuthAPIKey}, "crlf in token": {Kind: AuthBearer, Token: "x\r\nX-Evil: 1"}, // not-a-secret: test fixture credential
		"bad header name": {Kind: AuthAPIKey, Token: "x", Header: "X Key"}, "host header": {Kind: AuthAPIKey, Token: "x", Header: "Host"},
		"content-type": {Kind: AuthAPIKey, Token: "x", Header: "content-type"}, "gofastr header": {Kind: AuthAPIKey, Token: "x", Header: "X-GoFastr-Event"},
		"signature header": {Kind: AuthAPIKey, Token: "x", Header: SignatureHeader}, "basic no user": {Kind: AuthBasic, Password: "p"},
		"basic colon user": {Kind: AuthBasic, Username: "a:b", Password: "p"}, "basic with token": {Kind: AuthBasic, Username: "a", Password: "p", Token: "x"},
		"basic with header": {Kind: AuthBasic, Username: "a", Password: "p", Header: "X-Key"}, "no kind, header": {Header: "X-Key"},
		"no kind, username": {Username: "a"}, "no kind, password": {Password: "p"},
		"crlf in username": {Kind: AuthBasic, Username: "a\r\nX-Evil", Password: "p"}, "crlf in password": {Kind: AuthBasic, Username: "a", Password: "p\r\nX-Evil: 1"}, // not-a-secret: test fixture credential
	}
	for name, a := range bad {
		_, err := mgr.Subscribe(context.Background(), Subscriber{URL: "http://127.0.0.1:1/", Secret: "s", Auth: a})
		if err == nil || (a.Token != "" && strings.Contains(err.Error(), a.Token)) {
			t.Errorf("%s: bad error %v", name, err)
		}
	}
}

func TestSQLStoreSealsAuth(t *testing.T) {
	db := sqltest.OpenMemory(t)
	s, err := NewSQLStore(db, WithSQLSecretCodec(testCodec(t)))
	mustOK(t, err)
	ctx := context.Background()
	want := Auth{Kind: AuthAPIKey, Token: "very-secret-key", Header: "X-Receiver-Key"} // not-a-secret: test fixture credential
	mustOK(t, s.AddSubscriber(ctx, Subscriber{ID: "s1", URL: "https://example.com/h", Secret: "shh", Events: []string{"*"}, Active: true, Created: time.Now(), Auth: want}))
	var raw string
	mustOK(t, db.QueryRow("SELECT auth FROM webhook_subscribers WHERE id = 's1'").Scan(&raw))
	if raw == "" || strings.Contains(raw, "very-secret-key") || strings.Contains(raw, "X-Receiver-Key") {
		t.Fatalf("auth not sealed: %q", raw)
	}
	if got, err := s.GetSubscriber(ctx, "s1"); err != nil || got == nil || got.Auth != want {
		t.Fatalf("get auth = %+v, %v", got, err)
	}
	if all, err := s.ListSubscribers(ctx); err != nil || len(all) != 1 || all[0].Auth != want {
		t.Fatalf("list auth = %+v, %v", all, err)
	}
	mustOK(t, s.AddSubscriber(ctx, Subscriber{ID: "s2", URL: "https://example.com/h", Secret: "shh", Events: []string{"*"}, Active: true, Created: time.Now()}))
	if got, err := s.GetSubscriber(ctx, "s2"); err != nil || got.Auth != (Auth{}) {
		t.Fatalf("no-auth read back %+v, %v", got, err)
	}
}

func TestSQLStoreUpgradesOldTables(t *testing.T) {
	db := sqltest.OpenMemory(t)
	execAll(t, db, []string{
		`CREATE TABLE webhook_subscribers (id TEXT PRIMARY KEY, url TEXT NOT NULL, secret TEXT NOT NULL, events TEXT NOT NULL, active INTEGER NOT NULL, created DATETIME NOT NULL)`,
		`CREATE TABLE webhook_deliveries (id TEXT PRIMARY KEY, subscriber_id TEXT NOT NULL, event TEXT NOT NULL, payload BLOB NOT NULL, attempts INTEGER NOT NULL, status TEXT NOT NULL, last_error TEXT NOT NULL, next_attempt_at DATETIME, created_at DATETIME NOT NULL, updated_at DATETIME NOT NULL)`,
		`INSERT INTO webhook_subscribers VALUES ('old', 'https://example.com', 'shh', '["*"]', 1, '2026-01-01 00:00:00')`,
	})
	s := openPlaintext(t, db)
	ctx := context.Background()
	if got, err := s.GetSubscriber(ctx, "old"); err != nil || got == nil || got.Auth != (Auth{}) {
		t.Fatalf("old subscriber = %+v, %v", got, err)
	}
	mustOK(t, s.AddDelivery(ctx, Delivery{ID: "d1", SubscriberID: "old", Event: "e", Payload: []byte("{}"), Status: StatusFailed, ResponseStatus: 503, ResponseBody: "busy", CreatedAt: time.Now(), UpdatedAt: time.Now()}))
	if ds, err := s.ListDeliveries(ctx, "old", 0); err != nil || len(ds) != 1 || ds[0].ResponseStatus != 503 || ds[0].ResponseBody != "busy" {
		t.Fatalf("delivery = %+v, %v", ds, err)
	}
}

func TestCredentialClientWithoutNew(t *testing.T) {
	for _, m := range []*Manager{{}, {opts: Options{HTTPClient: &http.Client{}}}} {
		if c := m.credentialClient(); c == nil || c.CheckRedirect == nil {
			t.Fatalf("credentialClient = %+v", c)
		}
	}
}

func TestPlaintextAuthRefused(t *testing.T) {
	ctx := context.Background()
	strict := New(NewMemoryStore(), Options{AllowPrivateNetworks: true})
	if _, err := strict.Subscribe(ctx, Subscriber{URL: "http://127.0.0.1:1/h", Secret: "s", Auth: Auth{Kind: AuthBearer, Token: "tok-secret"}}); err == nil || strings.Contains(err.Error(), "tok-secret") { // not-a-secret: test fixture credential
		t.Fatalf("Subscribe(http+Auth) = %v", err)
	}
	_, err := strict.Subscribe(ctx, Subscriber{URL: "https://93.184.216.34/h", Secret: "s", Auth: Auth{Kind: AuthBearer, Token: "x"}})
	mustOK(t, err)
	_, err = strict.Subscribe(ctx, Subscriber{URL: "http://127.0.0.1:1/h", Secret: "s"})
	mustOK(t, err)
	_, err = New(NewMemoryStore(), Options{AllowPrivateNetworks: true, AllowPlaintextAuth: true}).Subscribe(ctx, Subscriber{URL: "http://127.0.0.1:1/h", Secret: "s", Auth: Auth{Kind: AuthBearer, Token: "x"}})
	mustOK(t, err)

	var c headerCatcher
	srv := httptest.NewServer(c.handler(http.StatusOK, ""))
	defer srv.Close()
	store := NewMemoryStore()
	mustOK(t, store.AddSubscriber(ctx, Subscriber{ID: "direct", URL: srv.URL, Secret: "s", Events: []string{"*"}, Active: true, Created: time.Now(), Auth: Auth{Kind: AuthAPIKey, Token: "key-secret"}})) // not-a-secret: test fixture credential
	mgr := New(store, Options{AllowPrivateNetworks: true, MaxAttempts: 3, Backoff: []time.Duration{time.Hour}})
	_, err = mgr.Publish(ctx, "orders.created", []byte("{}"))
	mustOK(t, err)
	mgr.tick(ctx)
	ds, _ := store.ListDeliveries(ctx, "direct", 0)
	if c.count() != 0 || len(ds) != 1 || ds[0].Status == StatusSuccess || ds[0].LastError != errPlaintextAuth.Error() {
		t.Fatalf("direct plain auth hits=%d ds=%+v", c.count(), ds)
	}
}

func TestDeliveryRedactsEchoedCredential(t *testing.T) {
	echo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("bad key " + r.Header.Get("X-API-Key") + " / " + r.Header.Get("Authorization")))
	}))
	defer echo.Close()
	basic := base64.StdEncoding.EncodeToString([]byte("svc:pw-very-secret"))
	for name, a := range map[string]Auth{
		"api key": {Kind: AuthAPIKey, Token: "key-very-secret"},                   // not-a-secret: test fixture credential
		"bearer":  {Kind: AuthBearer, Token: "tok-very-secret"},                   // not-a-secret: test fixture credential
		"basic":   {Kind: AuthBasic, Username: "svc", Password: "pw-very-secret"}, // not-a-secret: test fixture credential
	} {
		d := deliverOnce(t, Subscriber{URL: echo.URL, Auth: a}, Options{})
		if strings.Contains(d.ResponseBody, "very-secret") || strings.Contains(d.ResponseBody, basic) || !strings.Contains(d.ResponseBody, redactedCredential) {
			t.Errorf("%s: ResponseBody = %q", name, d.ResponseBody)
		}
	}
}

func TestCustomClientRefusesRedirects(t *testing.T) {
	redirector, _, target := newRedirectPair(t)
	allowAny := func(*http.Request, []*http.Request) error { return nil }
	for _, tc := range []struct {
		name   string
		client *http.Client
		scoped bool
	}{
		{"global custom timeout", &http.Client{Timeout: 5 * time.Second}, false},
		{"scoped custom timeout", &http.Client{Timeout: 5 * time.Second}, true},
		{"scoped permissive CheckRedirect", &http.Client{Timeout: 5 * time.Second, CheckRedirect: allowAny}, true},
	} {
		t.Run(tc.name, func(t *testing.T) { runRedirectRefusalCase(t, redirector.URL, target, tc.client, tc.scoped) })
	}
	okSrv := okServer(t, nil)
	if d := deliverOnce(t, Subscriber{URL: okSrv.URL}, Options{HTTPClient: &http.Client{Timeout: 5 * time.Second}}); d.Status != StatusSuccess || d.ResponseStatus != http.StatusOK {
		t.Errorf("happy path = %s/%d", d.Status, d.ResponseStatus)
	}
}

func runRedirectRefusalCase(t *testing.T, url string, target *headerCatcher, client *http.Client, scoped bool) {
	t.Helper()
	target.mu.Lock()
	target.seen = nil
	target.mu.Unlock()
	store := NewMemoryStore()
	mgr := New(store, Options{AllowPrivateNetworks: true, MaxAttempts: 2, Backoff: []time.Duration{time.Hour}, HTTPClient: client, Scoped: scoped})
	ctx := context.Background()
	var subID string
	if scoped {
		cp := *mgr.scopedClient
		cp.Transport = mgr.opts.HTTPClient.Transport
		mgr.scopedClient = &cp
		subID = storeScoped(t, mgr, Scope{Owner: "alice", Tenant: "t1"}, Subscriber{URL: url, Secret: "shh"}).ID
		if n, err := mgr.PublishScoped(ctx, Scope{Owner: "alice", Tenant: "t1"}, "orders.created", []byte(`{"id":1}`)); err != nil || n != 1 {
			t.Fatalf("PublishScoped = %d, %v", n, err)
		}
	} else {
		sub, err := mgr.Subscribe(ctx, Subscriber{URL: url, Secret: "shh"})
		mustOK(t, err)
		subID = sub.ID
		if n, err := mgr.Publish(ctx, "orders.created", []byte(`{"id":1}`)); err != nil || n != 1 {
			t.Fatalf("Publish = %d, %v", n, err)
		}
	}
	mgr.tick(ctx)
	ds, err := store.ListDeliveries(ctx, subID, 0)
	if target.count() != 0 || err != nil || len(ds) != 1 || ds[0].Status == StatusSuccess || ds[0].ResponseStatus != http.StatusTemporaryRedirect {
		t.Errorf("hits=%d ds=%+v err=%v", target.count(), ds, err)
	}
}

type errRoundTripper struct{ err error }

func (e errRoundTripper) RoundTrip(*http.Request) (*http.Response, error) { return nil, e.err }

func TestTransportErrorScrubsControlBytes(t *testing.T) {
	srv, pool := tlsServerWithCraftedSAN(t, "evil\x1b[31m\r\n\x00.example")
	defer srv.Close()
	tlsClient := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: "other.example"}}}
	d := deliverOnce(t, Subscriber{URL: srv.URL}, Options{HTTPClient: tlsClient})
	if d.LastError == "" || strings.ContainsAny(d.LastError, "\x1b\r\n\x00") {
		t.Errorf("bad TLS LastError: %q", d.LastError)
	}
	const token = "tok-super-secret-value" // not-a-secret: test fixture credential
	d2 := deliverOnce(t, Subscriber{URL: srv.URL, Auth: Auth{Kind: AuthBearer, Token: token}},
		Options{HTTPClient: &http.Client{Timeout: 5 * time.Second, Transport: errRoundTripper{errors.New("upstream refused " + token + "\x1b[31m")}}})
	if strings.Contains(d2.LastError, token) || strings.ContainsAny(d2.LastError, "\x1b\x00") {
		t.Errorf("LastError leaked token/control: %q", d2.LastError)
	}
}

func tlsServerWithCraftedSAN(t *testing.T, dnsName string) (*httptest.Server, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	mustOK(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "evil"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, DNSNames: []string{dnsName},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	mustOK(t, err)
	cert, err := x509.ParseCertificate(der)
	mustOK(t, err)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	srv.StartTLS()
	return srv, pool
}

func TestDeliveryStoresOnlyTransportErrorCategory(t *testing.T) {
	sub := Subscriber{URL: "https://receiver.example/private-path?token=private-value"}
	for _, tc := range []struct {
		err  error
		want string
	}{
		{context.DeadlineExceeded, "webhook request timed out"},
		{fmt.Errorf("resolve: %w", &net.DNSError{IsTimeout: true}), "webhook request timed out"},
		{errors.Join(errors.New("transport"), context.DeadlineExceeded), "webhook request timed out"},
		{errors.New("private transport detail"), "webhook transport error"},
	} {
		d := deliverOnce(t, sub, Options{HTTPClient: &http.Client{Transport: errRoundTripper{tc.err}}})
		if d.Status != StatusPending || d.Attempts != 1 || d.NextAttemptAt.IsZero() || d.LastError != tc.want {
			t.Errorf("got %s/%d/%q, want retry %q", d.Status, d.Attempts, d.LastError, tc.want)
		}
	}
}

func assertPublishRefused(t *testing.T, event string, payload []byte) {
	t.Helper()
	mgr := New(NewMemoryStore(), Options{AllowPrivateNetworks: true})
	_, err := mgr.Subscribe(context.Background(), Subscriber{URL: "https://example.com/hook", Secret: "x", Events: []string{"*"}})
	mustOK(t, err)
	if queued, err := mgr.Publish(context.Background(), event, payload); err == nil || queued != 0 {
		t.Fatalf("Publish accepted %q: queued=%d err=%v", event, queued, err)
	}
}

func TestPublish_RejectsCRLFEventName(t *testing.T) {
	t.Parallel()
	assertPublishRefused(t, "orders.created\r\nX-Evil: 1", []byte("{}"))
}
func TestPublish_RejectsNULEventName(t *testing.T) {
	t.Parallel()
	assertPublishRefused(t, "orders.created\x00admin", []byte("{}"))
}

func TestSubscribe_RejectsCRLFEventPattern(t *testing.T) {
	t.Parallel()
	mgr := New(NewMemoryStore(), Options{AllowPrivateNetworks: true})
	if _, err := mgr.Subscribe(context.Background(), Subscriber{URL: "https://example.com/hook", Secret: "x", Events: []string{"orders.*\r\nadmin.*"}}); err == nil {
		t.Fatal("Subscribe accepted CRLF pattern")
	}
}

func TestSubscribe_RejectsNULEventPattern(t *testing.T) {
	t.Parallel()
	mgr := New(NewMemoryStore(), Options{AllowPrivateNetworks: true})
	if _, err := mgr.Subscribe(context.Background(), Subscriber{URL: "https://example.com/hook", Secret: "x", Events: []string{"orders.*\x00admin.*"}}); err == nil {
		t.Fatal("Subscribe accepted NUL pattern")
	}
}

func TestEventNameRejectsC1Controls(t *testing.T) {
	for _, name := range []string{"orders.paid\u009b[2J", "orders.paid\u0085", "orders.paid\u009c"} {
		if err := validateEventName(name); err == nil {
			t.Errorf("validateEventName accepted C1 %q", name)
		}
	}
	assertPublishRefused(t, "orders.paid\u009b[2J", []byte(`{}`))
	mgr := New(NewMemoryStore(), Options{AllowPrivateNetworks: true})
	if _, err := mgr.Subscribe(context.Background(), Subscriber{URL: "https://example.com/hook", Secret: "x", Events: []string{"orders.\u009b"}}); err == nil {
		t.Error("Subscribe accepted C1 pattern")
	}
}

func TestPublish_RejectsInvalidJSONPayload(t *testing.T) {
	t.Parallel()
	assertPublishRefused(t, "orders.created", []byte("{not-json"))
}

func TestPublish_RejectsOversizedPayload(t *testing.T) {
	t.Parallel()
	assertPublishRefused(t, "orders.created", []byte(`{"blob":"`+strings.Repeat("a", 10*1024*1024)+`"}`))
}

type panicDiagnosticStore struct{ Store }

func (panicDiagnosticStore) DueDeliveries(context.Context, time.Time, int) ([]Delivery, error) {
	panic("store\nforged\x1b\u202e")
}
func (panicDiagnosticStore) GetSubscriber(context.Context, string) (*Subscriber, error) {
	panic("store\nforged\x1b\u202e")
}
func (panicDiagnosticStore) UpdateDelivery(context.Context, Delivery) error {
	panic("store\nforged\x1b\u202e")
}
func (panicDiagnosticStore) releaseClaim(context.Context, Delivery, time.Time) error {
	panic("store\nforged\x1b\u202e")
}

func TestStorePanicLogsAreScrubbed(t *testing.T) {
	for _, op := range []string{"tick", "release", "attempt", "save"} {
		t.Run(op, func(t *testing.T) {
			var diagnostic string
			store := panicDiagnosticStore{}
			m := New(store, Options{Logger: func(f string, a ...any) { diagnostic = fmt.Sprintf(f, a...) }})
			d := Delivery{ID: "delivery-1", Status: StatusPending}
			switch op {
			case "tick":
				m.tick(t.Context())
			case "release":
				m.releaseClaims(t.Context(), store, []Delivery{d})
			case "attempt":
				m.attempt(t.Context(), d)
			case "save":
				m.saveDelivery(d)
			}
			if !strings.Contains(diagnostic, "store") || (!strings.Contains(diagnostic, "pending") && !strings.Contains(diagnostic, "lease")) || strings.ContainsAny(diagnostic, "\n\x1b\u202e") {
				t.Fatalf("unsafe recovery diagnostic: %q", diagnostic)
			}
		})
	}
}

func TestSubscriberRefusesUnstorableText(t *testing.T) {
	_, store := openSQLStore(t)
	mgr := New(store, Options{AllowPrivateNetworks: true})
	ctx := context.Background()
	for _, invalid := range []string{"bad\x00text", "bad\xfftext", "bad\xe2\x82"} {
		for _, sub := range []Subscriber{
			{ID: "safe", URL: "https://8.8.8.8/hook" + invalid, Secret: "test-signing-key"},
			{ID: "safe", URL: "https://8.8.8.8/hook", Secret: invalid},
			{ID: invalid, URL: "https://8.8.8.8/hook", Secret: "test-signing-key"},
		} {
			if _, err := mgr.Subscribe(ctx, sub); err == nil {
				t.Errorf("accepted unstorable subscriber %+v", sub)
			}
		}
	}
	if subs, err := store.ListSubscribers(ctx); err != nil || len(subs) != 0 {
		t.Fatalf("invalid subscribers persisted: %d %v", len(subs), err)
	}
	_, err := mgr.Subscribe(ctx, Subscriber{ID: "café", URL: "https://8.8.8.8/café", Secret: "clé"})
	mustOK(t, err)
}

func TestUnsubscribeRefusesUnstorableID(t *testing.T) {
	mgr := New(NewMemoryStore(), Options{})
	for _, id := range []string{"bad\x00id", "bad\xffid"} {
		if err := mgr.Unsubscribe(context.Background(), id); err == nil {
			t.Errorf("accepted unstorable id %q", id)
		}
	}
}
