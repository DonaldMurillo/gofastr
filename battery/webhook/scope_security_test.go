package webhook

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework"
)

// The scoped Manager methods answer ErrNotFound for a subscriber or delivery
// of another scope and change nothing, on every store.
func TestScopedMethodsRefuseOtherScopes(t *testing.T) {
	eachScopedStore(t, func(t *testing.T, s ScopedStore) {
		ctx := context.Background()
		m := New(s, Options{Scoped: true})
		alice := Scope{Owner: "alice", Tenant: "t1"}
		sub, err := m.SubscribeIn(ctx, alice, Subscriber{URL: "https://example.com/h", Secret: "x"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.PublishScoped(ctx, alice, "order.created", []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
		ds, err := m.DeliveriesIn(ctx, alice, sub.ID, 0)
		if err != nil || len(ds) != 1 {
			t.Fatalf("own DeliveriesIn = %v, %v", ds, err)
		}
		dID := ds[0].ID
		for _, other := range []Scope{{}, {Owner: "bob", Tenant: "t1"}, {Owner: "alice"}, {Tenant: "t1"}, {Owner: "alice", Tenant: "t2"}} {
			if _, err := m.SubscriberIn(ctx, other, sub.ID); !errors.Is(err, ErrNotFound) {
				t.Errorf("SubscriberIn as %+v = %v", other, err)
			}
			if _, err := m.DeliveriesIn(ctx, other, sub.ID, 0); !errors.Is(err, ErrNotFound) {
				t.Errorf("DeliveriesIn as %+v = %v", other, err)
			}
			if _, err := m.DeliveryIn(ctx, other, dID); !errors.Is(err, ErrNotFound) {
				t.Errorf("DeliveryIn as %+v = %v", other, err)
			}
			if err := m.ReplayIn(ctx, other, dID); !errors.Is(err, ErrNotFound) {
				t.Errorf("ReplayIn as %+v = %v", other, err)
			}
			if err := m.UnsubscribeIn(ctx, other, sub.ID); !errors.Is(err, ErrNotFound) {
				t.Errorf("UnsubscribeIn as %+v = %v", other, err)
			}
			hijack := sub
			hijack.URL = "https://evil.example/h"
			if _, err := m.SubscribeIn(ctx, other, hijack); !errors.Is(err, ErrNotFound) {
				t.Errorf("SubscribeIn over alice's id as %+v = %v", other, err)
			}
			if list, err := m.SubscribersIn(ctx, other); err != nil || len(list) != 0 {
				t.Errorf("SubscribersIn(%+v) = %v, %v; want none", other, list, err)
			}
		}
		got, err := m.SubscriberIn(ctx, alice, sub.ID)
		if err != nil || got.URL != "https://example.com/h" {
			t.Errorf("alice's subscriber after the attempts = %+v, %v", got, err)
		}
		if err := m.UnsubscribeIn(ctx, alice, sub.ID); err != nil {
			t.Errorf("own UnsubscribeIn = %v", err)
		}
	})
}

// Erasing a user deletes their scoped subscribers with their deliveries, and
// a data export never carries a subscriber's secret or credential.
func TestEraseRemovesOwnedSubscribers(t *testing.T) {
	db := eraseTestDB(t)
	store, err := NewSQLStore(db, WithSQLAllowPlaintext(), WithSQLScoping(), WithSQLSubscribersTable("hooks"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	m := New(store, Options{Scoped: true})
	victim, err := m.SubscribeIn(ctx, Scope{Owner: "victim"}, Subscriber{URL: "https://example.com/v", Secret: "victim-secret",
		Auth: Auth{Kind: AuthBearer, Token: "victim-token"}})
	if err != nil {
		t.Fatal(err)
	}
	bystander, err := m.SubscribeIn(ctx, Scope{Owner: "bystander"}, Subscriber{URL: "https://example.com/b", Secret: "x"})
	if err != nil {
		t.Fatal(err)
	}
	app := framework.NewApp(framework.WithDB(db))
	if n := exportLines(t, app, "webhook_subscribers-hooks"); n != 2 {
		t.Errorf("export holds %d subscribers, want 2", n)
	}
	dir := t.TempDir()
	if err := app.ExportData(ctx, dir); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "webhook_subscribers-hooks.ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	raw := string(b)
	for _, secret := range []string{"victim-secret", "victim-token"} {
		if strings.Contains(raw, secret) {
			t.Errorf("the subscriber export carries %q", secret)
		}
	}
	if _, err := app.EraseUserData(ctx, "victim"); err != nil {
		t.Fatalf("EraseUserData: %v", err)
	}
	if got, _ := store.GetSubscriber(ctx, victim.ID); got != nil {
		t.Error("the victim's subscriber survived erasure")
	}
	if got, _ := store.GetSubscriber(ctx, bystander.ID); got == nil {
		t.Error("erasure removed the bystander's subscriber")
	}
}
