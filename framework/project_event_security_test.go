package framework

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
)

// A write through a versioned entity's route stamps that version on its
// event, and App.ProjectEvent reads the record with that version's config.
// Projected with the unversioned config, POST /v2/orders leaked the Mask
// field only /v2 declares.
func TestProjectEventUsesTheEventsEntityVersion(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	app := NewApp(WithDB(db), WithoutDefaultMiddleware())
	base := []schema.Field{{Name: "title", Type: schema.String}, {Name: "card", Type: schema.String}}
	app.Entity("orders", entity.EntityConfig{Table: "orders", Exposure: &entity.ExposureConfig{Public: true}, Fields: base})
	masked := []schema.Field{{Name: "title", Type: schema.String},
		{Name: "card", Type: schema.String, Mask: func(context.Context, any) any { return "****" }}}
	app.GroupEntity(app.Group("/v2"), "orders", entity.EntityConfig{Table: "orders",
		Exposure: &entity.ExposureConfig{Public: true}, Fields: masked})
	if err := AutoMigrate(db, app.Registry); err != nil {
		t.Fatal(err)
	}
	got := make(chan event.Event, 4)
	app.Events().Subscribe(event.EntityCreated, func(_ context.Context, ev event.Event) error {
		got <- ev
		return nil
	})
	req := httptest.NewRequest(http.MethodPost, "/v2/orders", strings.NewReader(`{"title":"t","card":"4111111111111111"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	app.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /v2/orders = %d %s", rec.Code, rec.Body.String())
	}
	var ev event.Event
	select {
	case ev = <-got:
	case <-time.After(3 * time.Second):
		t.Fatal("no created event")
	}
	data := ev.Data.(map[string]any)
	if data[event.DataKeyVersion] != "/v2" {
		t.Fatalf("the event's entity version = %v, want /v2", data[event.DataKeyVersion])
	}
	viewed, ok := app.ProjectEvent(context.Background(), ev)
	if !ok {
		t.Fatal("the projection refused a public record")
	}
	if rec := viewed.Data.(map[string]any)["record"].(map[string]any); rec["card"] != "****" {
		t.Errorf("projected card = %v, want the /v2 mask", rec["card"])
	}
	for _, v := range []string{"/v9", ""} {
		other := map[string]any{}
		for k, val := range data {
			other[k] = val
		}
		other[event.DataKeyVersion] = v
		if v == "" {
			delete(other, event.DataKeyVersion)
			app2 := NewApp(WithDB(db), WithoutDefaultMiddleware())
			app2.GroupEntity(app2.Group("/v2"), "orders", entity.EntityConfig{Table: "orders",
				Exposure: &entity.ExposureConfig{Public: true}, Fields: masked})
			if _, ok := app2.ProjectEvent(context.Background(), event.Event{Type: ev.Type, Data: other}); ok {
				t.Error("an unversioned event was projected through the only, versioned registration")
			}
			continue
		}
		if _, ok := app.ProjectEvent(context.Background(), event.Event{Type: ev.Type, Data: other}); ok {
			t.Errorf("an event naming version %q, which is not registered, was projected", v)
		}
	}
}

// App.ProjectEvent refuses an entity with no mounted CRUD routes: one with
// Exposure.CRUD off, and every entity of an app with no database. A probe
// delivered an internal field written through an in-process create.
func TestProjectEventRefusesAnEntityWithNoReadRoute(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	off := false
	fields := []schema.Field{{Name: "title", Type: schema.String}}
	ev := func(name string) event.Event {
		return event.Event{Type: event.EntityCreated, Data: map[string]any{
			event.DataKeyEntity: name, "record": map[string]any{"id": "1", "title": "internal"}}}
	}
	app := NewApp(WithDB(db), WithoutDefaultMiddleware())
	app.Entity("ledger", entity.EntityConfig{Table: "ledger", Fields: fields,
		Exposure: &entity.ExposureConfig{Public: true, CRUD: &off}})
	app.Entity("notes", entity.EntityConfig{Table: "notes", Fields: fields, Exposure: &entity.ExposureConfig{Public: true}})
	if _, ok := app.ProjectEvent(context.Background(), ev("ledger")); ok {
		t.Error("an entity with CRUD off was projected")
	}
	if _, ok := app.ProjectEvent(context.Background(), ev("notes")); !ok {
		t.Error("a public entity with routes was refused")
	}
	noDB := NewApp(WithoutDefaultMiddleware())
	noDB.Entity("notes", entity.EntityConfig{Table: "notes", Fields: fields, Exposure: &entity.ExposureConfig{Public: true}})
	if _, ok := noDB.ProjectEvent(context.Background(), ev("notes")); ok {
		t.Error("an app with no database projected an entity it mounts no routes for")
	}
}
