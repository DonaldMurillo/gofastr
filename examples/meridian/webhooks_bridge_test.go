package main

// Pins Meridian's webhook wiring (webhooks.go), built from the same
// webhookOptions and webhookBridgeOptions setupWebhooks uses: a bridged
// event reaches its owner's webhook as the owner's GET shows the record,
// Mask fields masked, reaches no other user's, and stops once the
// owner's account is gone.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/battery/webhook"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/examples/meridian/entities"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

type fakeUsers map[string]auth.User

func (f fakeUsers) FindByID(_ context.Context, id string) (auth.User, error) {
	if u, ok := f[id]; ok {
		return u, nil
	}
	return nil, auth.ErrUserNotFound
}

func TestBridgedEventsReachOnlyTheirOwnersWebhook(t *testing.T) {
	t.Parallel()
	db := sqltest.OpenMemory(t)
	app := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware())
	entities.RegisterAll(app)
	customers, err := app.Registry.Get("customers")
	if err != nil {
		t.Fatal(err)
	}
	for i, f := range customers.Config.Fields {
		if f.Name == "mrr" {
			customers.Config.Fields[i].Mask = func(context.Context, any) any { return "hidden" }
		}
	}
	if err := framework.AutoMigrate(db, app.Registry); err != nil {
		t.Fatal(err)
	}
	users := fakeUsers{
		"alice": &auth.BasicUser{ID: "alice", Email: "alice@example.io"},
		"bob":   &auth.BasicUser{ID: "bob", Email: "bob@example.io"},
	}
	finder := func() userFinder { return users }
	store := webhook.NewMemoryStore()
	opts := webhookOptions(finder)
	opts.Logger = func(string, ...any) {}
	mgr := webhook.New(store, opts)
	ctx := context.Background()
	subOf := func(owner string) webhook.Subscriber {
		sub, err := mgr.SubscribeIn(ctx, webhook.Scope{Owner: owner}, webhook.Subscriber{URL: "https://example.com/" + owner, Secret: "x"})
		if err != nil {
			t.Fatal(err)
		}
		return sub
	}
	aliceHook, bobHook := subOf("alice"), subOf("bob")
	t.Cleanup(webhook.BridgeWithOptions(app.Events(), mgr, nil, webhookBridgeOptions(app, finder)...))

	// Longer than any run of digits a record's id or timestamps hold by chance.
	mrr := "42424242424"
	asAlice := handler.SetUser(ctx, users["alice"])
	if _, err := entities.NewCustomersRepo(app).Create(asAlice, entities.CustomersInput{Name: "Acme", Email: "acme@example.io", Mrr: &mrr}); err != nil {
		t.Fatal(err)
	}
	payloads := func(sub webhook.Subscriber) []string {
		ds, _ := store.ListDeliveries(ctx, sub.ID, 0)
		out := []string{}
		for _, d := range ds {
			out = append(out, string(d.Payload))
		}
		return out
	}
	deadline := time.Now().Add(3 * time.Second)
	for len(payloads(aliceHook)) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	got := payloads(aliceHook)
	if len(got) != 1 || !strings.Contains(got[0], `"Acme"`) {
		t.Fatalf("alice's webhook got %v, want her new customer", got)
	}
	if strings.Contains(got[0], mrr) || !strings.Contains(got[0], `"hidden"`) {
		t.Errorf("alice's webhook got the stored mrr, not the masked one: %s", got[0])
	}
	if b := payloads(bobHook); len(b) != 0 {
		t.Errorf("SECURITY: bob's webhook got alice's customer: %v", b)
	}

	if n, err := mgr.PublishScoped(ctx, webhook.Scope{Owner: "alice"}, "entity.created", []byte(`{}`)); err != nil || n != 1 {
		t.Fatalf("a publish about alice while her account exists queued %d, %v; want 1", n, err)
	}
	delete(users, "alice")
	if n, err := mgr.PublishScoped(ctx, webhook.Scope{Owner: "alice"}, "entity.created", []byte(`{}`)); err != nil || n != 0 {
		t.Errorf("a publish about alice after her account is gone queued %d, %v; want 0", n, err)
	}
}

// A tenant webhook has no owner: it is re-checked against the account
// that made it.
func TestTenantWebhookIsRecheckedByItsCreator(t *testing.T) {
	t.Parallel()
	users := fakeUsers{"carol": &auth.BasicUser{ID: "carol"}}
	live := webhookAccountLive(func() userFinder { return users })
	ctx := context.Background()
	if !live(ctx, webhook.Subscriber{Tenant: "t1", CreatedBy: "carol"}, "entity.created") {
		t.Error("a tenant webhook made by a live account was refused")
	}
	for _, by := range []string{"gone", ""} {
		if live(ctx, webhook.Subscriber{Tenant: "t1", CreatedBy: by}, "entity.created") {
			t.Errorf("a tenant webhook made by %q was allowed", by)
		}
	}
}

// A script-off create refused for no one field (a store failure) shows the
// refusal as the form's summary; one about a field shows it on the field.
func TestRefusedCreateFormShowsEveryRefusal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	general := string(refusedCreateForm("https://example.com/h", nil, "", "STORE-DOWN-MESSAGE").RenderCtx(ctx))
	if !strings.Contains(general, "STORE-DOWN-MESSAGE") {
		t.Error("a refusal with no field was dropped from the re-rendered form")
	}
	field := string(refusedCreateForm("https://example.com/h", nil, "url", "URL-MESSAGE").RenderCtx(ctx))
	if !strings.Contains(field, "URL-MESSAGE") || !strings.Contains(field, "https://example.com/h") {
		t.Error("a field refusal or the reader's input is missing from the re-rendered form")
	}
}
