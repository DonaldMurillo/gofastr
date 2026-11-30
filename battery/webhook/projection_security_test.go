package webhook

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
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
// emits CRUD events asynchronously.
func (p projectionApp) settle(t *testing.T, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for len(p.payloads(t, p.global)) < want && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := len(p.payloads(t, p.global)); got != want {
		t.Fatalf("the global subscriber got %d deliveries, want %d", got, want)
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

// An owner subscriber gets the record as a GET shows it: a Mask field is
// masked and a Hidden field absent. Without the projector the raw card
// number reached the user's endpoint.
func TestScopedBridgeDeliversTheReadShape(t *testing.T) {
	var p projectionApp
	p = newProjectionApp(t, WithBridgeProjector(func(ctx context.Context, ev event.Event) (event.Event, bool) {
		return p.app.ProjectEvent(ctx, ev)
	}))
	p.createAsAlice(t)
	p.settle(t, 1)
	got := p.payloads(t, p.aliceSub)
	if len(got) != 1 {
		t.Fatalf("alice's subscriber got %d deliveries, want 1", len(got))
	}
	if strings.Contains(got[0], "4111111111111111") || !strings.Contains(got[0], `"card":"****"`) {
		t.Errorf("alice's payload carries the unmasked card: %s", got[0])
	}
	if strings.Contains(got[0], "SECRET-NOTE") {
		t.Errorf("alice's payload carries the hidden field: %s", got[0])
	}
	if app := p.payloads(t, p.global); len(app) != 1 || !strings.Contains(app[0], "4111111111111111") {
		t.Errorf("the app's own subscriber should still get the stored record: %v", app)
	}
}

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

// A row the entity's BeforeGet hook hides from an anonymous reader reaches
// no owner or tenant subscriber.
func TestScopedBridgeHonoursReadHooks(t *testing.T) {
	var p projectionApp
	p = newProjectionApp(t, WithBridgeProjector(func(ctx context.Context, ev event.Event) (event.Event, bool) {
		return p.app.ProjectEvent(ctx, ev)
	}))
	p.app.HookRegistry("orders").RegisterHook(hook.BeforeGet, func(ctx context.Context, _ any) error {
		if _, ok := handler.GetUser(ctx); !ok {
			return errors.New("anonymous readers see nothing")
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
