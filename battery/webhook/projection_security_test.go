package webhook

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

// projectionApp is an app with an owner-scoped orders entity holding a
// Hidden and a Mask field, bridged to a scoped Manager with one global and
// one owner subscriber.
type projectionApp struct {
	app              *framework.App
	store            *MemoryStore
	global, aliceSub Subscriber
}

func newProjectionApp(t *testing.T, opts ...BridgeOption) projectionApp {
	t.Helper()
	db := eraseTestDB(t)
	owner.SetExtractor(func(ctx context.Context) (any, bool) { return handler.GetUser(ctx) })
	t.Cleanup(func() { owner.SetExtractor(nil) })
	app := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware())
	app.Entity("orders", entity.EntityConfig{
		Table: "orders",
		Fields: []schema.Field{
			{Name: "title", Type: schema.String},
			{Name: "internal_note", Type: schema.String, Hidden: true},
			{Name: "card", Type: schema.String, Mask: func(context.Context, any) any { return "****" }},
			{Name: "user_id", Type: schema.String},
		},
		Scope: &entity.ScopeConfig{OwnerField: "user_id"},
	})
	if err := framework.AutoMigrate(db, app.Registry); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	store := NewMemoryStore()
	m := New(store, Options{Scoped: true, Logger: func(string, ...any) {}})
	global, err := m.Subscribe(ctx, Subscriber{URL: "https://example.com/app", Secret: "x"})
	if err != nil {
		t.Fatal(err)
	}
	aliceSub, err := m.SubscribeIn(ctx, Scope{Owner: "alice"}, Subscriber{URL: "https://example.com/alice", Secret: "x"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(BridgeWithOptions(app.Events(), m, nil, opts...))
	return projectionApp{app: app, store: store, global: global, aliceSub: aliceSub}
}

func (p projectionApp) createAsAlice(t *testing.T) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/orders",
		strings.NewReader(`{"title":"t","internal_note":"SECRET-NOTE","card":"4111111111111111"}`))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(handler.SetUser(req.Context(), "alice"))
	rec := httptest.NewRecorder()
	p.app.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body.String())
	}
}

// settle waits until the global subscriber holds want deliveries: the bus
// emits CRUD events asynchronously. The publish queues the global delivery
// first and a scoped one right after, so a test expecting one waits for it
// with waitFor.
func (p projectionApp) settle(t *testing.T, want int) {
	t.Helper()
	p.waitFor(t, p.global, want)
	if got := len(p.payloads(t, p.global)); got != want {
		t.Fatalf("the global subscriber got %d deliveries, want %d", got, want)
	}
}

func (p projectionApp) waitFor(t *testing.T, sub Subscriber, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for len(p.payloads(t, sub)) < want && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
}

func (p projectionApp) payloads(t *testing.T, sub Subscriber) []string {
	t.Helper()
	ds, err := p.store.ListDeliveries(context.Background(), sub.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, d := range ds {
		out = append(out, string(d.Payload))
	}
	return out
}

// signInOwner is the viewer an app gives the bridge: the subscriber's owner
// signed in.
func signInOwner(ctx context.Context, s Scope) context.Context {
	if s.Owner == "" {
		return ctx
	}
	return handler.SetUser(ctx, s.Owner)
}

// An owner subscriber gets the record as a GET by its owner shows it: a
// Mask field is masked and AfterGet has run as that owner. Without the
// projector the raw card number reached the user's endpoint.
func TestScopedBridgeDeliversTheReadShape(t *testing.T) {
	var p projectionApp
	p = newProjectionApp(t, WithBridgeViewer(signInOwner), WithBridgeProjector(func(ctx context.Context, ev event.Event) (event.Event, bool) {
		return p.app.ProjectEvent(ctx, ev)
	}))
	p.app.HookRegistry("orders").RegisterHook(hook.AfterGet, func(ctx context.Context, data any) error {
		if gp, ok := data.(*hook.GetPayload); ok && gp.Result != nil {
			who, _ := handler.GetUser(ctx)
			gp.Result["read_by"] = who
		}
		return nil
	})
	p.createAsAlice(t)
	p.settle(t, 1)
	p.waitFor(t, p.aliceSub, 1)
	got := p.payloads(t, p.aliceSub)
	if len(got) != 1 {
		t.Fatalf("alice's subscriber got %d deliveries, want 1", len(got))
	}
	if strings.Contains(got[0], "4111111111111111") || !strings.Contains(got[0], `"card":"****"`) {
		t.Errorf("alice's payload carries the unmasked card: %s", got[0])
	}
	if !strings.Contains(got[0], `"read_by":"alice"`) {
		t.Errorf("alice's payload did not go through AfterGet as alice: %s", got[0])
	}
	if app := p.payloads(t, p.global); len(app) != 1 || !strings.Contains(app[0], "4111111111111111") || strings.Contains(app[0], "read_by") {
		t.Errorf("the app's own subscriber should still get the stored record: %v", app)
	}
}

// With no viewer the bridge reads as an anonymous caller, so an owner-scoped
// entity's record reaches no owner subscriber: the read gates refuse it.
func TestScopedBridgeWithoutViewerFailsClosed(t *testing.T) {
	var p projectionApp
	p = newProjectionApp(t, WithBridgeProjector(func(ctx context.Context, ev event.Event) (event.Event, bool) {
		return p.app.ProjectEvent(ctx, ev)
	}))
	p.createAsAlice(t)
	p.settle(t, 1)
	if got := p.payloads(t, p.aliceSub); len(got) != 0 {
		t.Errorf("an anonymous reader's projection reached alice's subscriber: %v", got)
	}
}

// A redactor runs on the projected view too, after the projector, so a
// field it removes reaches no subscriber.
func TestScopedBridgeRedactsAfterProjecting(t *testing.T) {
	var p projectionApp
	p = newProjectionApp(t, WithBridgeViewer(signInOwner),
		WithBridgeProjector(func(ctx context.Context, ev event.Event) (event.Event, bool) {
			return p.app.ProjectEvent(ctx, ev)
		}),
		WithBridgeRedactor(func(_ string, ev event.Event) event.Event {
			data := map[string]any{}
			for k, v := range ev.Data.(map[string]any) {
				data[k] = v
			}
			rec := map[string]any{}
			for k, v := range data["record"].(map[string]any) {
				if k != "title" {
					rec[k] = v
				}
			}
			data["record"] = rec
			ev.Data = data
			return ev
		}))
	p.createAsAlice(t)
	p.settle(t, 1)
	p.waitFor(t, p.aliceSub, 1)
	got := p.payloads(t, p.aliceSub)
	if len(got) != 1 || strings.Contains(got[0], `"title"`) || !strings.Contains(got[0], `"card":"****"`) {
		t.Errorf("alice's payload = %v, want the projected record without the redacted title", got)
	}
}

// The viewer gets a context carrying the subscriber's tenant, the projector
// runs once per distinct subscriber scope and only when a scoped subscriber
// is admitted, and a refused or unmarshalable view skips only its own
// subscribers.
func TestScopedBridgeProjectsLazilyPerScope(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	m := New(store, Options{Scoped: true, Logger: func(string, ...any) {}})
	global, _ := m.Subscribe(ctx, Subscriber{URL: "https://example.com/app", Secret: "x"})
	var subs []Subscriber
	for _, sc := range []Scope{{Tenant: "t1"}, {Tenant: "t1"}, {Owner: "u1", Tenant: "t1"}, {Owner: "u2", Tenant: "t1"}} {
		sub, err := m.Subscribe(ctx, Subscriber{URL: "https://example.com/h", Secret: "x", Owner: sc.Owner, Tenant: sc.Tenant})
		if err != nil {
			t.Fatal(err)
		}
		subs = append(subs, sub)
	}
	var viewed []Scope
	var tenants []string
	bus := event.NewEventBus()
	defer BridgeWithOptions(bus, m, []string{event.EntityCreated},
		WithBridgeViewer(func(ctx context.Context, s Scope) context.Context {
			tenants = append(tenants, tenant.GetTenantID(ctx))
			return context.WithValue(ctx, viewerKey{}, s)
		}),
		WithBridgeProjector(func(ctx context.Context, ev event.Event) (event.Event, bool) {
			s := ctx.Value(viewerKey{}).(Scope)
			viewed = append(viewed, s)
			if s.Owner == "u1" {
				ev.Data = map[string]any{"unmarshalable": make(chan int)}
			}
			return ev, s.Tenant == "t1" && s.Owner != "u2"
		}))()
	emit := func(owner, tnt string) {
		_ = bus.Emit(ctx, event.Event{Type: event.EntityCreated, Data: map[string]any{
			event.DataKeyOwnerID: owner, event.DataKeyTenantID: tnt, "record": map[string]any{"id": 1}}})
	}
	emit("u9", "t2")
	if len(viewed) != 0 {
		t.Errorf("an event no scoped subscriber admits was projected %d times", len(viewed))
	}
	emit("u1", "t1")
	if len(viewed) != 2 || !slices.Contains(viewed, Scope{Tenant: "t1"}) || !slices.Contains(viewed, Scope{Owner: "u1", Tenant: "t1"}) {
		t.Errorf("projected for %v, want once for the tenant scope and once for u1", viewed)
	}
	for _, tn := range tenants {
		if tn != "t1" {
			t.Errorf("the viewer's context carried tenant %q, want t1", tn)
		}
	}
	emit("u2", "t1")
	count := func(s Subscriber) int {
		ds, _ := store.ListDeliveries(ctx, s.ID, 0)
		return len(ds)
	}
	if n := count(global); n != 3 {
		t.Errorf("the global subscriber got %d deliveries, want 3", n)
	}
	if count(subs[0]) != 2 || count(subs[1]) != 2 {
		t.Errorf("the tenant subscribers got %d and %d deliveries, want 2 each", count(subs[0]), count(subs[1]))
	}
	if count(subs[2]) != 0 {
		t.Error("u1's subscriber got a view that does not marshal")
	}
	if count(subs[3]) != 0 {
		t.Error("u2's subscriber got a view the projector refused")
	}
}

type viewerKey struct{}

// Without a projector owner and tenant subscribers get no bridged event,
// rather than the raw record.
func TestScopedBridgeWithoutProjectorSkipsScoped(t *testing.T) {
	p := newProjectionApp(t)
	p.createAsAlice(t)
	p.settle(t, 1)
	if got := p.payloads(t, p.aliceSub); len(got) != 0 {
		t.Errorf("alice's subscriber got %d deliveries with no projector: %v", len(got), got)
	}
}

// A row the entity's BeforeGet hook hides from the subscriber's reader
// reaches no owner or tenant subscriber.
func TestScopedBridgeHonoursReadHooks(t *testing.T) {
	var p projectionApp
	p = newProjectionApp(t, WithBridgeViewer(signInOwner), WithBridgeProjector(func(ctx context.Context, ev event.Event) (event.Event, bool) {
		return p.app.ProjectEvent(ctx, ev)
	}))
	p.app.HookRegistry("orders").RegisterHook(hook.BeforeGet, func(ctx context.Context, _ any) error {
		if who, _ := handler.GetUser(ctx); who != "auditor" {
			return errors.New("only the auditor reads orders")
		}
		return nil
	})
	p.createAsAlice(t)
	p.settle(t, 1)
	if got := p.payloads(t, p.aliceSub); len(got) != 0 {
		t.Errorf("a row the BeforeGet hook hides reached alice's subscriber: %v", got)
	}
}

// App.ProjectEvent refuses an entity event for an unregistered entity and
// passes any other event unchanged.
func TestProjectEventRefusesUnknownEntity(t *testing.T) {
	app := framework.NewApp(framework.WithDB(eraseTestDB(t)), framework.WithoutDefaultMiddleware())
	ctx := context.Background()
	if _, ok := app.ProjectEvent(ctx, event.Event{Type: event.EntityCreated, Data: map[string]any{event.DataKeyEntity: "nope"}}); ok {
		t.Error("an event for an unregistered entity was shown")
	}
	if _, ok := app.ProjectEvent(ctx, event.Event{Type: event.EntityCreated, Data: map[string]any{}}); ok {
		t.Error("an entity event naming no entity was shown")
	}
	custom := event.Event{Type: "order.paid", Data: map[string]any{"total": 3}}
	if got, ok := app.ProjectEvent(ctx, custom); !ok || got.Type != "order.paid" {
		t.Errorf("a custom event = %+v, %v; want it unchanged", got, ok)
	}
}
