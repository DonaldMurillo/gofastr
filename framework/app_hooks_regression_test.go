package framework

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/live"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func assertRegistryWiredHandler(t *testing.T, app *App, ent *entity.Entity) *crud.CrudHandler {
	t.Helper()
	ch, err := app.Registry.CrudHandlerFor(ent)
	if err != nil {
		t.Fatalf("CrudHandlerFor(%s): %v", ent.Config.Name, err)
	}
	if ch == nil || ch.Hooks != app.HookRegistry(ent.Config.Name) {
		t.Fatalf("CrudHandlerFor(%s) did not return app-wired handler: %+v", ent.Config.Name, ch)
	}
	return ch
}

func TestEntityPathsWireRegistryCrudHandlerWithoutWithDB(t *testing.T) {
	t.Run("Entity", testEntityWiresRegistryHandler)
	t.Run("GroupEntity", testGroupEntityWiresRegistryHandler)
	t.Run("View", testViewWiresRegistryHandler)
}

func testEntityWiresRegistryHandler(t *testing.T) {
	db := sqltest.OpenMemory(t)
	app := NewApp(WithConfig(AppConfig{JSONCase: crud.CaseSnake}))
	app.DB = db
	app.Registry.SetDB(db)
	app.Entity("items", entity.EntityConfig{
		Table:  "items",
		Fields: []schema.Field{{Name: "title", Type: schema.String}},
	})
	ent, err := app.Registry.Get("items")
	if err != nil {
		t.Fatal(err)
	}
	assertRegistryWiredHandler(t, app, ent)
}

func testGroupEntityWiresRegistryHandler(t *testing.T) {
	db := sqltest.OpenMemory(t)
	app := NewApp()
	app.DB = db
	app.Registry.SetDB(db)
	g := app.Group("/v1")
	app.GroupEntity(g, "orders", entity.EntityConfig{
		Table:  "orders",
		Fields: []schema.Field{{Name: "total", Type: schema.Int}},
	})
	ent, err := app.Registry.GetVersioned("orders", "/v1")
	if err != nil {
		t.Fatal(err)
	}
	ch := assertRegistryWiredHandler(t, app, ent)
	if ch.BasePath != "/v1" {
		t.Fatalf("CrudHandlerFor(orders) BasePath = %q, want /v1", ch.BasePath)
	}
}

func testViewWiresRegistryHandler(t *testing.T) {
	db := sqltest.OpenMemory(t)
	app := NewApp()
	app.DB = db
	app.Registry.SetDB(db)
	app.View(migrate.View{
		Name:   "item_totals",
		Select: "SELECT 1 AS id, 'a' AS label",
		Columns: []migrate.Column{
			{Name: "id", Type: schema.Int, PrimaryKey: true},
			{Name: "label", Type: schema.String},
		},
	})
	ent, err := app.Registry.Get("item_totals")
	if err != nil {
		t.Fatal(err)
	}
	assertRegistryWiredHandler(t, app, ent)
}

func TestWithConfigPublicOpenAPIMountsRoutesWithoutWithDB(t *testing.T) {
	app := NewApp(WithConfig(AppConfig{Name: "cfg-openapi", PublicOpenAPI: true}))
	ent := entity.Define("widgets", entity.EntityConfig{
		Table:  "widgets",
		Fields: []schema.Field{{Name: "name", Type: schema.String}},
	}.WithTimestamps(false))
	if err := app.Registry.Register(ent); err != nil {
		t.Fatal(err)
	}
	if _, _, err := app.finalizeRoutes(); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	app.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /openapi.json = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
}

type trackingFanout struct {
	livePublishes atomic.Int32
}

func (f *trackingFanout) Publish(_ context.Context, topic string, _ []byte) error {
	if topic == "gofastr.live" {
		f.livePublishes.Add(1)
	}
	return nil
}

func (f *trackingFanout) Subscribe(string, func([]byte)) (func(), error) {
	return func() {}, nil
}

func (f *trackingFanout) Close() error { return nil }

var _ fanout.Fanout = (*trackingFanout)(nil)

func registerLiveItemsChannel(l *live.Live) {
	l.Channel("items", func(context.Context, live.Params) (live.Audience, error) {
		return "all", nil
	}).From("items")
}

func TestBuildLiveDuringShutdownStopsFanoutImmediately(t *testing.T) {
	stoppedFO := &trackingFanout{}
	stoppedApp := NewApp(WithFanout(stoppedFO))
	if err := stoppedApp.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	registerLiveItemsChannel(stoppedApp.Live())
	afterLive := stoppedFO.livePublishes.Load()
	if afterLive != 1 {
		t.Fatalf("live fanout publishes during shutdown Live() = %d, want 1 (immediate stop lastBeat)", afterLive)
	}
	stoppedApp.live.hub.Changed(context.Background(), "items", "1", nil)
	time.Sleep(25 * time.Millisecond)
	if afterChanged := stoppedFO.livePublishes.Load(); afterChanged != afterLive {
		t.Fatalf("stopped app Live() hub published %d additional messages after stop, want 0", afterChanged-afterLive)
	}
}

func TestPrepareA2AFnReturnsUntypedNilOnError(t *testing.T) {
	app := NewApp(WithA2A(A2AConfig{DisableEntitySkills: true}))
	srv, _, err := app.prepareA2AFn()
	if err == nil {
		t.Fatal("expected prepareA2AFn error with no skills")
	}
	if srv != nil {
		t.Fatalf("prepareA2AFn returned non-nil any (%T) on error", srv)
	}
}
