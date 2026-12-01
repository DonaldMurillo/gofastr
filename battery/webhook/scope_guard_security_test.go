package webhook

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework"
)

func testCodec(t *testing.T) SecretCodec {
	t.Helper()
	c, err := NewAESGCMSecretCodec([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// OwnerScope and TenantScope refuse a scope that would be global, and every
// scope refuses an owner or tenant that is not storable text.
func TestScopeConstructorsAndValidation(t *testing.T) {
	if _, err := OwnerScope("", "t1"); !errors.Is(err, ErrGlobalScope) {
		t.Errorf("OwnerScope with no owner = %v, want ErrGlobalScope", err)
	}
	if _, err := TenantScope(""); !errors.Is(err, ErrGlobalScope) {
		t.Errorf("TenantScope with no tenant = %v, want ErrGlobalScope", err)
	}
	if s, err := OwnerScope("u", "t"); err != nil || s != (Scope{Owner: "u", Tenant: "t"}) {
		t.Errorf("OwnerScope(u, t) = %+v, %v", s, err)
	}
	if s, err := TenantScope("t"); err != nil || s != (Scope{Tenant: "t"}) {
		t.Errorf("TenantScope(t) = %+v, %v", s, err)
	}
	ctx := context.Background()
	m := New(NewMemoryStore(), Options{Scoped: true})
	for _, bad := range []Scope{{Owner: "a\x00"}, {Owner: "a", Tenant: "t\x00"}, {Tenant: "\xff"}} {
		if _, err := OwnerScope(bad.Owner+"x", bad.Tenant); bad.Tenant != "" && err == nil {
			t.Errorf("OwnerScope accepted tenant %q", bad.Tenant)
		}
		if _, err := m.SubscribeIn(ctx, bad, Subscriber{URL: "https://example.com/h", Secret: "x"}); err == nil {
			t.Errorf("SubscribeIn(%+v) stored an unstorable scope", bad)
		}
		if _, err := m.Subscribe(ctx, Subscriber{URL: "https://example.com/h", Secret: "x", Owner: bad.Owner, Tenant: bad.Tenant}); err == nil {
			t.Errorf("Subscribe with scope %+v stored an unstorable scope", bad)
		}
		if _, err := m.PublishScoped(ctx, bad, "order.created", []byte(`{}`)); err == nil {
			t.Errorf("PublishScoped(%+v) accepted an unstorable scope", bad)
		}
	}
	if subs, _ := m.Subscribers(ctx); len(subs) != 0 {
		t.Errorf("unstorable scopes stored %d subscribers", len(subs))
	}
}

// A SQLStore without the scope columns refuses to store an owner or tenant
// subscriber and writes nothing, even when asked below the Manager.
func TestUnscopedSQLStoreRefusesScopedSubscriber(t *testing.T) {
	ctx := context.Background()
	s, err := NewSQLStore(scopeTestDB(t), WithSQLAllowPlaintext())
	if err != nil {
		t.Fatal(err)
	}
	for _, sc := range []Scope{{Owner: "a"}, {Tenant: "t1"}} {
		sub := Subscriber{ID: "s-" + sc.Owner + sc.Tenant, URL: "https://example.com/h", Secret: "x",
			Events: []string{"*"}, Active: true, Owner: sc.Owner, Tenant: sc.Tenant}
		if err := s.AddSubscriber(ctx, sub); !errors.Is(err, errScopingOff) {
			t.Errorf("AddSubscriber %+v = %v, want errScopingOff", sc, err)
		}
		if got, _ := s.GetSubscriber(ctx, sub.ID); got != nil {
			t.Errorf("AddSubscriber %+v wrote a row that reads back global", sc)
		}
	}
}

// Only an undefined-column answer reads a table as unscoped; any other
// probe failure is an error, never a quiet downgrade to global.
func TestScopeColumnProbeFailsClosed(t *testing.T) {
	db := scopeTestDB(t)
	if _, err := NewSQLStore(db, WithSQLAllowPlaintext()); err != nil {
		t.Fatal(err)
	}
	if has, err := hasScopeColumns(context.Background(), db, "webhook_subscribers"); has || err != nil {
		t.Fatalf("probe of an unscoped table = %v, %v; want false, nil", has, err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := hasScopeColumns(cancelled, db, "webhook_subscribers"); err == nil {
		t.Error("a cancelled probe read the table as unscoped instead of failing")
	}
	_ = db.Close()
	if _, err := hasScopeColumns(context.Background(), db, "webhook_subscribers"); err == nil {
		t.Error("a probe on a closed database read the table as unscoped instead of failing")
	}
}

// A scoped subscriber table survives ExportData and ImportData into a fresh
// database: the sealed secret and credential travel sealed, never in clear,
// and the imported subscriber reads back whole.
func TestScopedSubscriberExportImportRoundTrip(t *testing.T) {
	ctx := context.Background()
	codec := testCodec(t)
	src := eraseTestDB(t)
	store, err := NewSQLStore(src, WithSQLSecretCodec(codec), WithSQLScoping())
	if err != nil {
		t.Fatal(err)
	}
	m := New(store, Options{Scoped: true})
	sub, err := m.SubscribeIn(ctx, Scope{Owner: "u1", Tenant: "t1"}, Subscriber{URL: "https://example.com/h",
		Secret: "round-trip-old", Events: []string{"order.*"}, Auth: Auth{Kind: AuthBearer, Token: "round-trip-token"}})
	if err != nil {
		t.Fatal(err)
	}
	if sub, err = m.RotateSecret(ctx, sub.ID, "round-trip-secret", time.Hour); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := framework.NewApp(framework.WithDB(src)).ExportData(ctx, dir); err != nil {
		t.Fatalf("ExportData: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "webhook_subscribers.ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	for _, clear := range []string{"round-trip-secret", "round-trip-token", "round-trip-old"} {
		if strings.Contains(string(raw), clear) {
			t.Errorf("the export carries %q in clear", clear)
		}
	}
	dst := eraseTestDB(t)
	fresh, err := NewSQLStore(dst, WithSQLSecretCodec(codec), WithSQLScoping())
	if err != nil {
		t.Fatal(err)
	}
	if err := framework.NewApp(framework.WithDB(dst)).ImportData(ctx, dir); err != nil {
		t.Fatalf("ImportData: %v", err)
	}
	got, err := fresh.GetSubscriber(ctx, sub.ID)
	if err != nil || got == nil {
		t.Fatalf("imported subscriber = %v, %v", got, err)
	}
	if got.Secret != "round-trip-secret" || got.Auth.Token != "round-trip-token" ||
		got.PreviousSecret != "round-trip-old" || got.PreviousSecretUntil.Sub(sub.PreviousSecretUntil).Abs() > time.Second ||
		got.Revision != 2 || got.Scope() != sub.Scope() || got.URL != sub.URL || !got.Active {
		t.Errorf("imported subscriber = %+v, want %+v", got, sub)
	}
}

// Owner and tenant subscribers keep the SSRF guard with AllowPrivateNetworks
// on, at Subscribe and at dial time, with and without a credential (a
// subscriber with Auth goes through the scoped credential client); global
// subscribers are the app's own and may reach a private address.
func TestScopedSubscribersKeepSSRFGuard(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	for _, custom := range []bool{false, true} {
		t.Run(map[bool]string{false: "default-client", true: "custom-client"}[custom], func(t *testing.T) {
			hits.Store(0)
			ctx := context.Background()
			store := NewMemoryStore()
			opts := Options{Scoped: true, AllowPrivateNetworks: true, AllowPlaintextAuth: true, Logger: func(string, ...any) {}}
			if custom {
				opts.HTTPClient = &http.Client{}
			}
			m := New(store, opts)
			user := Scope{Owner: "u1"}
			if _, err := m.SubscribeIn(ctx, user, Subscriber{URL: srv.URL, Secret: "x"}); err == nil {
				t.Error("SubscribeIn accepted a loopback URL for a user subscriber")
			}
			if _, err := m.Subscribe(ctx, Subscriber{ID: "app", URL: srv.URL, Secret: "x"}); err != nil {
				t.Fatalf("Subscribe of the app's own loopback receiver = %v", err)
			}
			if err := store.AddSubscriber(ctx, Subscriber{ID: "user", URL: srv.URL, Secret: "x", Events: []string{"*"},
				Active: true, Owner: user.Owner}); err != nil {
				t.Fatal(err)
			}
			if err := store.AddSubscriber(ctx, Subscriber{ID: "user-cred", URL: srv.URL, Secret: "x", Events: []string{"*"},
				Active: true, Owner: user.Owner, Auth: Auth{Kind: AuthBearer, Token: "t"}}); err != nil {
				t.Fatal(err)
			}
			if n, err := m.PublishScoped(ctx, user, "order.created", []byte(`{}`)); err != nil || n != 3 {
				t.Fatalf("PublishScoped = %d, %v", n, err)
			}
			for _, id := range []string{"app", "user", "user-cred"} {
				ds, _ := store.ListDeliveries(ctx, id, 0)
				m.attempt(ctx, ds[0])
			}
			if hits.Load() != 1 {
				t.Errorf("the loopback receiver got %d requests, want 1 (the app's own)", hits.Load())
			}
			for _, id := range []string{"user", "user-cred"} {
				ds, _ := store.ListDeliveries(ctx, id, 0)
				if ds[0].Status == StatusSuccess {
					t.Errorf("the %s subscriber's delivery reached a loopback address", id)
				}
			}
			ds, _ := store.ListDeliveries(ctx, "app", 0)
			if ds[0].Status != StatusSuccess {
				t.Errorf("the app's delivery = %s (%s), want success", ds[0].Status, ds[0].LastError)
			}
		})
	}
}

// A delivery the dial-time guard refuses stores a fixed LastError, never the
// address the host resolved to: the subscriber's owner reads it.
func TestDialRefusalHidesTheAddress(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	for _, custom := range []bool{false, true} {
		t.Run(map[bool]string{false: "default-client", true: "custom-client"}[custom], func(t *testing.T) {
			ctx := context.Background()
			store := NewMemoryStore()
			opts := Options{Scoped: true, Logger: func(string, ...any) {}}
			if custom {
				opts.HTTPClient = &http.Client{}
			}
			m := New(store, opts)
			user := Scope{Owner: "u1"}
			if err := store.AddSubscriber(ctx, Subscriber{ID: "user", URL: srv.URL, Secret: "x", Events: []string{"*"},
				Active: true, Owner: user.Owner}); err != nil {
				t.Fatal(err)
			}
			if _, err := m.PublishScoped(ctx, user, "order.created", []byte(`{}`)); err != nil {
				t.Fatal(err)
			}
			ds, _ := store.ListDeliveries(ctx, "user", 0)
			m.attempt(ctx, ds[0])
			ds, _ = store.ListDeliveries(ctx, "user", 0)
			if ds[0].Status == StatusSuccess {
				t.Fatal("the delivery reached a loopback address")
			}
			if ds[0].LastError != internalTargetRefusal {
				t.Errorf("LastError = %q, want %q", ds[0].LastError, internalTargetRefusal)
			}
			if strings.Contains(ds[0].LastError, "127.0.0.1") {
				t.Errorf("LastError names the resolved address: %q", ds[0].LastError)
			}
		})
	}
}
